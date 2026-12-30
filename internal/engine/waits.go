package engine

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Oddsworth/open-supervisor/internal/adapter"
	"github.com/Oddsworth/open-supervisor/internal/core"
	"github.com/Oddsworth/open-supervisor/internal/store"
)

// ---- holds ----------------------------------------------------------------------------------------------
//
// An issue is held, in the scheduled state, until a time or until something happens: a PR merging, another
// issue closing or its agent reaching a state, a job's run ending (see core.Hold). The hold is written on the
// issue as a marker, by `agent wait`, `agent schedule` or `agent issue create --wait`, so it survives a restart
// and is there for an issue nobody has claimed yet. Signals, the end of each turn and of each job run meet the
// waits as they happen; the reconcile reads what they may have missed.

type holdMarker struct {
	hold      core.Hold
	commentID string // "" for the issue body
}

// latestHold is the latest hold marker on an issue: its body, then its comments in order. One that cancels the
// hold is returned as it is, so it can be told from no marker at all.
func (p *Project) latestHold(key string) (*holdMarker, error) {
	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()
	tracker, key := p.trackerFor(key)
	issue, err := tracker.Issue(ctx, key)
	if err != nil {
		return nil, err
	}
	var m *holdMarker
	if h, ok := core.HoldIn(issue.Body); ok {
		m = &holdMarker{hold: h}
	}
	comments, err := tracker.Comments(ctx, key, time.Time{})
	if err != nil {
		return nil, err
	}
	for _, c := range comments {
		if h, ok := core.HoldIn(c.Body); ok {
			m = &holdMarker{hold: h, commentID: c.ID}
		}
	}
	return m, nil
}

// waiting reports whether a hold still has something to wait for: a time ahead or a condition.
func waiting(h core.Hold) bool {
	return len(h.Conds) > 0 || h.Until != nil && h.Until.After(time.Now())
}

// setHold puts a hold on the record. Reading the same all-of hold again keeps what has been met of it.
func setHold(x *store.Record, h core.Hold, commentID string) {
	now := time.Now().UTC()
	x.RunAt = nil
	if h.Until != nil {
		t := *h.Until
		x.RunAt = &t
	}
	if h.All && x.WaitAll && x.ScheduledBy == commentID && x.WaitSince != nil {
		var left []core.Cond
		for _, c := range h.Conds {
			if slices.Contains(x.Waits, c) {
				left = append(left, c)
			}
		}
		x.Waits = left
		return
	}
	x.Waits = append([]core.Cond(nil), h.Conds...)
	x.WaitAll = h.All && len(h.Conds) > 1
	x.WaitSince = &now
	x.ScheduledBy = commentID
}

// noteHold: a hold marker in a new issue comment (the agent's or anyone's) holds the issue's next turn until
// then, or drops the hold it had.
func (p *Project) noteHold(key, commentID, body string) {
	p.warnBadHold(key, commentID, body)
	h, ok := core.HoldIn(body)
	r := p.Store.Get(key)
	if !ok || r == nil || commentID == r.ScheduledBy {
		return
	}
	if h.Cancel {
		if r.RunAt == nil && len(r.Waits) == 0 {
			p.Store.Update(key, func(x *store.Record) { x.ScheduledBy = commentID })
			return
		}
		p.logf("%s: wait cancelled", p.ref(key))
		if r.State == store.Scheduled {
			// Someone else dropped the wait of a parked issue: it goes back to the agent.
			p.Store.Update(key, func(x *store.Record) { x.ScheduledBy = commentID })
			p.endHold(key, "The wait was cancelled.", "cancelled", "")
			p.hub.schedule()
			return
		}
		// The agent dropped its own wait in its turn: nothing to tell it.
		p.Store.Update(key, func(x *store.Record) {
			x.RunAt, x.Waits, x.WaitAll, x.WaitSince, x.ScheduledBy = nil, nil, false, nil, commentID
		})
		p.editLabels(key, nil, []string{p.Labels.Scheduled})
		return
	}
	if !waiting(h) {
		// A time already past on a waiting issue wakes it at the next check.
		p.Store.Update(key, func(x *store.Record) {
			if x.State == store.Scheduled {
				t := *h.Until
				x.RunAt = &t
			}
			x.ScheduledBy = commentID
		})
		return
	}
	p.Store.Update(key, func(x *store.Record) { setHold(x, h, commentID) })
	p.logf("%s: waiting for %s", p.ref(key), h.Describe())
	p.warnUnknown(h)
	p.editLabels(key, []string{p.Labels.Scheduled}, nil)
	// A running turn is moved to scheduled when it settles.
	if r.State != store.Running && r.State != store.Manual && !p.reserved(key) {
		p.hold(key)
	}
	if len(h.Conds) > 0 {
		go p.checkWaits(key)
	}
}

// warnBadHold logs each hold marker in a comment that can't be read in full, once.
func (p *Project) warnBadHold(key, commentID, body string) {
	for _, why := range core.HoldProblems(body) {
		if _, seen := p.badHolds.LoadOrStore(key+"\x00"+commentID+"\x00"+why, true); !seen {
			p.logf("%s: %s", p.ref(key), why)
		}
	}
}

// warnUnknown logs the conditions only the time can end: on a project the supervisor doesn't run, or a job
// that project doesn't have.
func (p *Project) warnUnknown(h core.Hold) {
	for _, c := range h.Conds {
		name := c.In(p.Name)
		owner := p
		if name != p.Name {
			if owner = p.hub.peer(name); owner == nil {
				p.logf("waits on %s, but no project here is called %s", c, name)
				continue
			}
		}
		if c.Kind == core.CondJob && !slices.ContainsFunc(JobNames(owner.Spec), func(j string) bool { return strings.EqualFold(j, c.Ref) }) {
			p.logf("waits on %s, but %s has no job called %s", c, name, c.Ref)
		}
	}
}

// hold parks a tracked issue that has something to wait for; status labels come off until it wakes.
func (p *Project) hold(key string) bool {
	r := p.Store.Get(key)
	if r == nil || len(r.Waits) == 0 && (r.RunAt == nil || !r.RunAt.After(time.Now())) {
		return false
	}
	p.Store.Update(key, func(x *store.Record) { x.State = store.Scheduled })
	p.setStatus(key, "")
	p.hub.changed()
	return true
}

// holdText is what a record is held for, for the log.
func holdText(r *store.Record) string {
	return core.Hold{Conds: r.Waits, All: r.WaitAll, Until: r.RunAt}.Describe()
}

// wakeDue wakes every scheduled issue whose time has come.
func (p *Project) wakeDue() {
	for _, r := range p.Store.All() {
		if r.State != store.Scheduled || r.RunAt == nil || r.RunAt.After(time.Now()) {
			continue
		}
		if _, held := heldIssue(r.Key); held && len(r.Queue) > 0 {
			// Its wait is over already; opening it in the project's tracker failed last time.
			p.openHeld(r.Key)
			continue
		}
		if r.Turns == 0 {
			// Not started yet: the owner may have moved the time, or what it waits for, since it was read.
			m, err := p.latestHold(r.Key)
			if err != nil {
				p.callFailed(err, "%s: couldn't read its hold", p.ref(r.Key))
				continue
			}
			if m != nil && waiting(m.hold) && (m.hold.Until == nil || m.hold.Until.After(time.Now())) {
				p.Store.Update(r.Key, func(x *store.Record) { setHold(x, m.hold, m.commentID) })
				continue
			}
		}
		at := r.RunAt.UTC().Format(time.RFC3339)
		var why string
		switch {
		case r.Turns == 0 && len(r.Waits) == 0:
			why = fmt.Sprintf("This issue was scheduled to start at %s, and that time has come.", at)
		case r.Turns == 0 && r.WaitAll:
			why = fmt.Sprintf("This issue was held until several things had all happened, or until %s at the latest. That time has come, and these still haven't: %s.", at, condsText(r.Waits, true))
		case r.Turns == 0:
			why = fmt.Sprintf("This issue was held, waiting for %s, or until %s at the latest. That time has come, and none of the rest has happened.", condsText(r.Waits, false), at)
		case len(r.Waits) == 0:
			why = fmt.Sprintf("It is now past %s, the time this issue was rescheduled for. Pick it up where you left off.", at)
		case r.WaitAll:
			why = fmt.Sprintf("It is now past %s, the latest you said to wait until, and not all of what you waited for has happened; still to come: %s. Check where it has got to, and wait again if it still matters.", at, condsText(r.Waits, true))
		default:
			why = fmt.Sprintf("It is now past %s, the latest you said to wait until, and none of what you waited for has happened: %s. Check where it has got to, and wait again if it still matters.", at, condsText(r.Waits, false))
		}
		p.endHold(r.Key, why, "time", "")
	}
	p.hub.schedule()
}

func condsText(cs []core.Cond, all bool) string { return core.CondsText(cs, all) }

// meet ends the waits a fact meets, on every issue of the project.
func (p *Project) meet(f core.Fact) {
	for _, r := range p.Store.All() {
		for _, c := range r.Waits {
			if c.Meets(f, p.Name) && !f.Before(r.WaitSince) {
				p.met(r, c, f)
				break
			}
			if p.meetsHeld(c, f) {
				// Reading where the held issue is now took a while: the wait may have changed since.
				if now := p.Store.Get(r.Key); now != nil && slices.Contains(now.Waits, c) {
					p.met(now, c, f)
				}
				break
			}
		}
	}
	p.hub.schedule()
}

// meetsHeld reports whether a fact about one of a project's own issues ends a wait on a held one, because the
// held one was opened as that issue.
func (p *Project) meetsHeld(c core.Cond, f core.Fact) bool {
	if _, held := heldIssue(c.Ref); !held || c.Kind != core.CondIssue || f.Kind != core.CondIssue || c.On != f.On || !strings.EqualFold(c.In(p.Name), f.Project) {
		return false
	}
	owner := p.owner(c)
	if owner == nil {
		return false
	}
	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()
	_, key, err := follow(ctx, owner.Tracker, owner.Scheduled, c.Ref)
	if err != nil {
		// The reconcile reads it later.
		p.callFailed(err, "couldn't read where %s is now", c.Ref)
		return false
	}
	return strings.EqualFold(key, f.Ref)
}

// owner is the project a condition is about, nil when the supervisor doesn't run it.
func (p *Project) owner(c core.Cond) *Project {
	if name := c.In(p.Name); name != p.Name {
		return p.hub.peer(name)
	}
	return p
}

// met wakes an issue whose wait on c the fact f has met. On an all-of wait it only crosses c off, until the
// last one is met.
func (p *Project) met(r *store.Record, c core.Cond, f core.Fact) {
	what := f.Describe(c)
	var rest []core.Cond
	for _, o := range r.Waits {
		if o != c {
			rest = append(rest, o)
		}
	}
	var why string
	if r.WaitAll && len(rest) > 0 {
		p.Store.Update(r.Key, func(x *store.Record) { x.Waits = rest })
		p.logf("%s: %s; still waiting for %s", p.ref(r.Key), what, condsText(rest, true))
		p.hub.changed()
		return
	}
	switch {
	case r.WaitAll && r.Turns == 0:
		why = fmt.Sprintf("This issue was held until all of what it waited for had happened. It has; the last of it: %s.", what)
	case r.WaitAll:
		why = fmt.Sprintf("You were waiting for several things to happen. They all have; the last of them: %s.", what)
	case r.Turns == 0:
		why = fmt.Sprintf("This issue was held, waiting for %s. That has happened: %s.", c.Describe(), what)
	default:
		why = fmt.Sprintf("You were waiting for %s. That has happened: %s.", c.Describe(), what)
		if len(rest) > 0 {
			why += fmt.Sprintf(" You were also waiting for %s, which hasn't happened; wait again if you still need it.", condsText(rest, false))
		}
	}
	p.endHold(r.Key, why, "condition", string(c.Kind))
}

// endHold ends an issue's hold: its time came, what it waited for happened (why says which), or the wait was
// cancelled. A held issue's next turn starts: its first, or the one it waited for. A running one hears at its
// next turn.
func (p *Project) endHold(key, why, by, kind string) {
	if _, held := heldIssue(key); held {
		p.wakeHeld(key, why, by, kind)
		return
	}
	r := p.Store.Get(key)
	if r == nil || r.State != store.Scheduled && r.RunAt == nil && len(r.Waits) == 0 {
		return
	}
	held := r.State == store.Scheduled
	first := held && r.Turns == 0
	since := r.WaitSince
	conds := len(r.Waits)
	p.Store.Update(key, func(x *store.Record) {
		if held {
			x.State = store.Queued
			if first {
				x.ClaimedAt = time.Now().UTC()
			}
		}
		x.RunAt = nil
		x.Waits = nil
		x.WaitAll = false
		x.WaitSince = nil
		x.Queue = append(x.Queue, core.Event{Type: core.EvWoke, Text: why, At: time.Now().UTC()})
	})
	p.logf("%s: wait over (%s)", p.ref(key), by)
	switch {
	case first:
		p.editLabels(key, []string{p.Labels.Claimed}, []string{p.Labels.Scheduled})
		p.transition(key, "claimed")
	default:
		p.editLabels(key, nil, []string{p.Labels.Scheduled})
	}
	props := map[string]any{"project": p.Name, "issue": key, "by": by, "conditions": conds, "first": first}
	if kind != "" {
		props["kind"] = kind
	}
	if since != nil {
		props["waited_s"] = int(time.Since(*since).Seconds())
	}
	p.hub.capture("agent_wait_ended", props)
}

// checkWaits reads whether any of an issue's waits has been met while nobody was told: at the reconcile, and
// as a wait begins (the PR may have merged already).
func (p *Project) checkWaits(key string) {
	r := p.Store.Get(key)
	if r == nil || len(r.Waits) == 0 {
		return
	}
	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()
	for _, c := range r.Waits {
		if f, ok := p.poll(ctx, r, c); ok {
			p.met(r, c, f)
			p.hub.schedule()
			if !r.WaitAll {
				return
			}
			// Cross it off and read the rest.
			if r = p.Store.Get(key); r == nil || len(r.Waits) == 0 {
				return
			}
		}
	}
}

// poll reads whether one condition has been met, and what met it.
func (p *Project) poll(ctx context.Context, r *store.Record, c core.Cond) (core.Fact, bool) {
	owner := p.owner(c)
	if owner == nil {
		return core.Fact{}, false
	}
	f := core.Fact{Kind: c.Kind, Project: owner.Name, Ref: c.Ref}
	after := func(t *time.Time) bool { return t != nil && (r.WaitSince == nil || t.After(*r.WaitSince)) }
	switch c.Kind {
	case core.CondPR:
		id, _ := strconv.Atoi(c.Ref)
		pr, err := owner.Repo.PR(ctx, id)
		if err != nil {
			p.callFailed(err, "%s: couldn't read PR #%d it waits on", p.ref(r.Key), id)
			return f, false
		}
		f.On = string(pr.State)
		return f, pr.State != core.PROpen
	case core.CondIssue:
		f.On = c.On
		key := c.Ref
		if _, held := heldIssue(c.Ref); held || c.On == "closed" {
			issue, now, err := follow(ctx, owner.Tracker, owner.Scheduled, c.Ref)
			if err != nil {
				p.callFailed(err, "%s: couldn't read %s, which it waits on", p.ref(r.Key), p.ref(c.Ref))
				return f, false
			}
			if held && now != "" {
				f.Ref = now
			}
			if c.On == "closed" {
				return f, over(issue)
			}
			key = now
		}
		o := owner.Store.Get(key)
		return f, o != nil && o.LastTurn != nil && after(o.LastTurn.EndedAt) && string(o.State) == c.On
	case core.CondJob:
		if owner.Jobs == nil {
			return f, false
		}
		// Only a run that started after the wait counts: one already going ran on what came before.
		run, ok := owner.Jobs.endedSince(c.Ref, r.WaitSince)
		if !ok {
			return f, false
		}
		f.On, f.Started = run.Outcome, run.StartedAt
		return f, true
	}
	return f, false
}

// maxMoves bounds how many times follow follows an issue from one tracker to the other.
const maxMoves = 10

// IssueClosed reports whether an issue of a project has closed, as a wait means it: its work is over, wherever
// it is now (see follow). One transferred to a repository the project doesn't use counts as closed when it is
// closed there.
func IssueClosed(ctx context.Context, tracker, scheduled adapter.Tracker, key string) (bool, error) {
	issue, _, err := follow(ctx, tracker, scheduled, key)
	return err == nil && over(issue), err
}

// over reports whether the work on an issue follow found is over.
func over(issue core.Issue) bool {
	if issue.Moved != nil {
		return !issue.Moved.Open
	}
	return !issue.Open
}

// follow finds where an issue of a project is now, and its key there. key can name one in the scheduled tracker
// (scheduled#77; nil when the project has none). An issue transferred between the two trackers is followed, and a
// held one whose hold is over is followed to the issue opened for it in the project's own tracker. One
// transferred to a repository the project doesn't use has no key, and says in Moved where it went.
func follow(ctx context.Context, tracker, scheduled adapter.Tracker, key string) (core.Issue, string, error) {
	for range maxMoves {
		in, n, err := TrackerFor(tracker, scheduled, key)
		if err != nil {
			return core.Issue{}, "", err
		}
		_, held := heldIssue(key)
		issue, err := in.Issue(ctx, n)
		if err != nil {
			return core.Issue{}, "", err
		}
		if m := issue.Moved; m != nil {
			switch {
			case strings.EqualFold(m.URL, tracker.IssueURL(m.Key)):
				key = m.Key
			case scheduled != nil && strings.EqualFold(m.URL, scheduled.IssueURL(m.Key)):
				key = heldKey(m.Key)
			default:
				return issue, "", nil
			}
			continue
		}
		if issue.Open || !held {
			return issue, key, nil
		}
		comments, err := in.Comments(ctx, n, time.Time{})
		if err != nil {
			return core.Issue{}, "", err
		}
		opened := openedAs(comments)
		if opened == "" {
			return issue, key, nil // closed before it started
		}
		key = opened
	}
	return core.Issue{}, "", fmt.Errorf("it has moved more than %d times", maxMoves)
}
