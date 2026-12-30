package engine

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/Oddsworth/open-supervisor/internal/adapter"
	"github.com/Oddsworth/open-supervisor/internal/core"
	"github.com/Oddsworth/open-supervisor/internal/store"
)

// ---- the scheduled tracker ------------------------------------------------------------------------------
//
// A project can keep its future work (issues opened with a wait or a time) in a second tracker, out of the way
// of its live issues. The supervisor reads that tracker only to track the holds: each open issue there is a
// record keyed scheduled#<key>, held as an issue in the project's own tracker would be, its conditions read
// against the project. When what it waits for comes, the issue is opened in the project's own tracker, with a
// link back and the comments left on it while it waited, and claimed with the usual note; the held issue is
// closed with a link to the new one. Closing a held issue drops its hold, the start-now label wakes it at once
// and a comment with a new hold marker moves it. An issue there with no marker never starts by itself: it keeps
// the hold the supervisor remembers for it, or stays held until someone says what for.

// heldPrefix starts the keys of the records for the scheduled tracker's issues, so they can't clash with the
// project's own.
const heldPrefix = "scheduled#"

// StartNowLabel on a held issue in the scheduled tracker wakes it at once.
const StartNowLabel = "start-now"

func heldKey(key string) string { return heldPrefix + key }

// heldIssue is a scheduled record's key in the scheduled tracker; ok is false for the project's own issues.
func heldIssue(key string) (string, bool) { return strings.CutPrefix(key, heldPrefix) }

// HeldKey is how an issue in a project's scheduled tracker is named, to agents and in waits: scheduled#77, so it
// can't be taken for the project's own #77.
func HeldKey(key string) string { return heldKey(key) }

// TrackerFor is which of a project's trackers holds the issue a key names, with its key there: scheduled#77 is in
// the scheduled one (nil when the project has none), and any other key in its own.
func TrackerFor(tracker, scheduled adapter.Tracker, key string) (adapter.Tracker, string, error) {
	n, held := heldIssue(key)
	switch {
	case !held:
		return tracker, key, nil
	case scheduled == nil:
		return nil, "", fmt.Errorf("%s: the project has no scheduled tracker", key)
	}
	return scheduled, n, nil
}

// trackerFor is the tracker an issue is in, and its key there.
func (p *Project) trackerFor(key string) (adapter.Tracker, string) {
	if k, ok := heldIssue(key); ok && p.Scheduled != nil {
		return p.Scheduled, k
	}
	return p.Tracker, key
}

// openedAsRe finds the note left on a held issue once it has been opened in the project's tracker, so it is
// never opened twice.
var openedAsRe = regexp.MustCompile(`<!--\s*openedAs:\s*(\S+)\s*-->`)

// openedAs is the key a held issue was opened under in the project's tracker, from its comments; "" when it
// hasn't been.
func openedAs(comments []core.Comment) string {
	key := ""
	for _, c := range comments {
		if m := openedAsRe.FindStringSubmatch(c.Body); m != nil {
			key = m[1]
		}
	}
	return key
}

// reconcileScheduled reads the scheduled tracker's open issues: it holds each new one, moves one whose hold
// marker changed, wakes one labelled start-now and drops the hold of one closed by hand.
func (p *Project) reconcileScheduled() {
	if p.Scheduled == nil {
		return
	}
	p.watchMu.Lock()
	defer p.watchMu.Unlock()
	ctx, cancel := ctxTimeout(reconcileTimeout)
	defer cancel()
	open, err := p.Scheduled.Candidates(ctx)
	if err != nil {
		p.callFailed(err, "couldn't read the scheduled issues in %s", p.Scheduled.Describe())
		return
	}
	openKeys := map[string]bool{}
	for _, issue := range open {
		openKeys[heldKey(issue.Key)] = true
	}
	for _, r := range p.Store.All() {
		if _, ok := heldIssue(r.Key); ok && !openKeys[r.Key] && len(r.Queue) == 0 {
			p.dropHeld(r.Key)
		}
	}
	for _, issue := range open {
		p.watchHeld(issue)
	}
	p.hub.schedule()
}

// onScheduledSignal takes the scheduled tracker's signals. Deliveries can arrive late or out of order, so each
// only says which issue to read again. Its events run no jobs. Closing an issue there may mean only that it was
// opened in the project's tracker, so a wait on it is read at the reconcile, not met here.
func (p *Project) onScheduledSignal(sig core.Signal) {
	switch sig.Type {
	case core.SigPing:
		p.logf("webhook: hello from %s", sig.Key)
	case core.SigIssueChanged, core.SigIssueReopened, core.SigIssueClosed, core.SigIssueMoved:
		p.rereadHeld(sig.Key)
	case core.SigIssueComment:
		if sig.Comment == nil {
			return
		}
		if _, ok := core.HoldIn(sig.Comment.Body); ok {
			p.rereadHeld(sig.Key)
		}
	}
}

// rereadHeld reads one of the scheduled tracker's issues and does for it what the reconcile does for them all.
func (p *Project) rereadHeld(n string) {
	if p.Scheduled == nil {
		return
	}
	p.watchMu.Lock()
	defer p.watchMu.Unlock()
	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()
	key := heldKey(n)
	issue, err := p.Scheduled.Issue(ctx, n)
	if err != nil {
		// The reconcile reads it later.
		p.callFailed(err, "%s: couldn't read it", p.ref(key))
		return
	}
	if issue.Open {
		p.watchHeld(issue)
	} else if r := p.Store.Get(key); r != nil && len(r.Queue) == 0 {
		p.dropHeld(key)
	}
	p.hub.schedule()
}

// dropHeld forgets a scheduled-tracker issue that was closed there or moved out of it.
func (p *Project) dropHeld(key string) {
	p.Store.Remove(key)
	p.logf("%s: closed in %s; its hold is dropped", p.ref(key), p.Scheduled.Describe())
	p.hub.changed()
}

// issueMoved takes an issue transferred out of the project's tracker; to is the issue in its new home, nil when
// that isn't known yet. One that hadn't started is forgotten, once its hold is on the issue it became if it went
// to the scheduled tracker. One an agent has worked on is closed as far as the agent is concerned.
func (p *Project) issueMoved(key string, to *core.Issue) {
	if to == nil {
		ctx, cancel := ctxTimeout(time.Minute)
		defer cancel()
		// The tracker follows a transferred issue's old key to where it is now.
		was, err := p.Tracker.Issue(ctx, key)
		if err != nil {
			// The reconcile reads it later.
			p.callFailed(err, "%s: couldn't read where it was transferred to", p.ref(key))
			return
		}
		if was.Open {
			return
		}
		to = &was
	}
	p.watchMu.Lock()
	defer p.watchMu.Unlock()
	r := p.Store.Get(key)
	if r == nil {
		return
	}
	held := p.Scheduled != nil && strings.EqualFold(to.URL, p.Scheduled.IssueURL(to.Key))
	if held {
		p.carryHold(r, *to)
	}
	if r.State == store.Scheduled && r.Turns == 0 {
		p.Store.Remove(key)
		p.logf("%s: transferred to %s before its scheduled start; forgotten here", p.ref(key), to.URL)
		p.hub.changed()
	} else {
		p.logf("%s: transferred to %s", p.ref(key), to.URL)
		p.onSignal(core.Signal{Type: core.SigIssueClosed, Key: key})
	}
	if held {
		// The delivery's copy may be from before the transfer finished.
		ctx, cancel := ctxTimeout(time.Minute)
		defer cancel()
		issue, err := p.Scheduled.Issue(ctx, to.Key)
		if err != nil {
			p.callFailed(err, "%s: couldn't read it", p.ref(heldKey(to.Key)))
			return
		}
		if issue.Open {
			p.watchHeld(issue)
		}
		p.hub.schedule()
	}
}

// carryHold puts a transferred issue's hold on the record of the issue it became in the scheduled tracker, unless
// that has one of its own. Reading the issue then settles it: a marker there replaces it, and with none it is
// written back.
func (p *Project) carryHold(old *store.Record, to core.Issue) {
	h, ok := recordHold(old)
	if !ok || old.State != store.Scheduled {
		return
	}
	key := heldKey(to.Key)
	r := p.Store.Get(key)
	if r == nil {
		p.Store.Create(key, to.Title, to.URL, p.Agent.NewSession())
	} else if _, has := recordHold(r); has || len(r.Queue) > 0 {
		return
	}
	p.Store.Update(key, func(x *store.Record) {
		x.State = store.Scheduled
		setHold(x, h, "")
	})
	p.logf("%s: transferred from %s, whose hold it keeps", p.ref(key), p.ref(old.Key))
	p.hub.changed()
}

// watchHeld brings one of the scheduled tracker's open issues up to date.
func (p *Project) watchHeld(issue core.Issue) {
	key := heldKey(issue.Key)
	r := p.Store.Get(key)
	if r != nil && len(r.Queue) > 0 {
		// Its wait is over, and opening it in the project's tracker failed: try again.
		p.openHeld(key)
		return
	}
	if r == nil {
		p.Store.Create(key, issue.Title, issue.URL, p.Agent.NewSession())
		p.Store.Update(key, func(x *store.Record) { x.State = store.Scheduled })
	}
	if issue.HasLabel(StartNowLabel) {
		p.endHold(key, "This issue was held in the scheduled tracker, and someone labelled it "+StartNowLabel+" to start it now.", "start-now", "")
		return
	}
	m, err := p.latestHold(key)
	if err != nil {
		p.callFailed(err, "%s: couldn't read its hold", p.ref(key))
		return
	}
	if m == nil {
		// No marker isn't "nothing to wait for": an edit of the body, or a transfer after one, may have lost it.
		if m = p.lostHold(key, issue); m == nil {
			p.askForHold(key)
			return
		}
		if waiting(m.hold) {
			p.restoreHold(key, m.hold)
			if len(m.hold.Conds) > 0 {
				p.checkWaits(key)
			}
			return
		}
	}
	if !waiting(m.hold) {
		why := "This issue was held in the scheduled tracker with nothing left to wait for, so it starts now."
		if m.hold.Until != nil {
			why = fmt.Sprintf("This issue was scheduled to start at %s, and that time has come.", m.hold.Until.UTC().Format(time.RFC3339))
		}
		p.endHold(key, why, "time", "")
		return
	}
	r = p.Store.Get(key)
	if r == nil {
		return
	}
	if r.WaitSince == nil || m.commentID != r.ScheduledBy || m.hold.Spec() != (core.Hold{Conds: r.Waits, All: r.WaitAll, Until: r.RunAt}).Spec() {
		p.Store.Update(key, func(x *store.Record) { setHold(x, m.hold, m.commentID) })
		p.logf("%s: held for %s", p.ref(key), m.hold.Describe())
		p.warnUnknown(m.hold)
		p.hub.changed()
	}
	if len(m.hold.Conds) > 0 {
		p.checkWaits(key)
	}
}

// recordHold is the hold on a record; ok is false when it has none.
func recordHold(r *store.Record) (core.Hold, bool) {
	return core.Hold{Conds: r.Waits, All: r.WaitAll, Until: r.RunAt}, r.RunAt != nil || len(r.Waits) > 0
}

// lostHold is what the supervisor remembers of the hold of a scheduled-tracker issue that has no marker: its own
// record's, or, for an issue transferred here from the project's tracker, that of its record there. That record
// is still held when this runs, as the reconcile reads the scheduled tracker before it forgets the issues that
// left the project's. It is nil when nothing is remembered.
func (p *Project) lostHold(key string, issue core.Issue) *holdMarker {
	r := p.Store.Get(key)
	if r == nil {
		return nil
	}
	if h, ok := recordHold(r); ok {
		return &holdMarker{hold: h}
	}
	if r.HoldAsked || issue.URL == "" {
		return nil
	}
	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()
	for _, old := range p.Store.All() {
		h, ok := recordHold(old)
		if _, here := heldIssue(old.Key); here || !ok || old.State != store.Scheduled {
			continue
		}
		// The tracker follows a transferred issue's old key to where it is now.
		was, err := p.Tracker.Issue(ctx, old.Key)
		if err != nil {
			p.callFailed(err, "%s: couldn't read whether it became %s", p.ref(old.Key), p.ref(key))
			continue
		}
		if !was.Open && strings.EqualFold(was.URL, issue.URL) {
			p.logf("%s: transferred from %s, whose hold it keeps", p.ref(key), p.ref(old.Key))
			return &holdMarker{hold: h}
		}
	}
	return nil
}

// restoreHold holds an issue in the scheduled tracker for a hold it has no marker for, and writes the marker back
// on it as a comment. If that fails, the record keeps the hold and the next reconcile writes it again.
func (p *Project) restoreHold(key string, h core.Hold) {
	if r := p.Store.Get(key); r != nil && r.WaitSince == nil {
		p.Store.Update(key, func(x *store.Record) { setHold(x, h, "") })
		p.warnUnknown(h)
		p.hub.changed()
	}
	p.logf("%s: its hold marker is gone; still held for %s", p.ref(key), h.Describe())
	p.commentHeld(key, fmt.Sprintf("This issue is held for %s, but its text no longer said so. This comment puts that back.\n\n%s", h.Describe(), p.Scheduled.HoldMarker(h)))
}

// askForHold keeps an issue in the scheduled tracker held when nothing says what for, and says so on it, once.
func (p *Project) askForHold(key string) {
	if r := p.Store.Get(key); r == nil || r.HoldAsked {
		return
	}
	p.logf("%s: nothing says what it is held for; it stays held until something does", p.ref(key))
	// The example isn't written as a marker, or it would be read as one.
	if p.commentHeld(key, "This issue is in the scheduled tracker, but nothing on it says what it is waiting for, so it stays held.\n\n"+
		"To set when it starts, comment with a hold marker: an HTML comment holding `runAt: <time>` (such as 2026-10-25T09:00Z) or `waitFor: pr:<number>:merged`. "+
		"To start it now, label it `"+StartNowLabel+"`. To drop it, close it.") {
		p.Store.Update(key, func(x *store.Record) { x.HoldAsked = true })
	}
}

// commentHeld comments on an issue in the scheduled tracker, and reports whether it went up.
func (p *Project) commentHeld(key, body string) bool {
	n, _ := heldIssue(key)
	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()
	if _, err := p.Scheduled.Comment(ctx, n, body, core.AgentMark{From: key}); err != nil {
		p.callFailed(err, "%s: couldn't comment on it", p.ref(key))
		return false
	}
	return true
}

// wakeHeld ends the hold of an issue in the scheduled tracker: why goes with it, as the note its first turn
// starts with, and it is opened in the project's tracker.
func (p *Project) wakeHeld(key, why, by, kind string) {
	r := p.Store.Get(key)
	if r == nil {
		return
	}
	since, conds := r.WaitSince, len(r.Waits)
	now := time.Now().UTC()
	p.Store.Update(key, func(x *store.Record) {
		x.RunAt = &now
		x.Waits, x.WaitAll, x.WaitSince = nil, false, nil
		x.Queue = []core.Event{{Type: core.EvWoke, Text: why, At: now}}
	})
	p.logf("%s: wait over (%s)", p.ref(key), by)
	props := map[string]any{"project": p.Name, "issue": key, "by": by, "conditions": conds, "first": true, "scheduled": true}
	if kind != "" {
		props["kind"] = kind
	}
	if since != nil {
		props["waited_s"] = int(time.Since(*since).Seconds())
	}
	p.hub.capture("agent_wait_ended", props)
	p.openHeld(key)
}

// openHeld opens a held issue whose wait is over in the project's tracker and claims it there, then closes it
// in the scheduled tracker. A failure leaves the record waiting, for the next check to try again.
func (p *Project) openHeld(key string) {
	p.heldMu.Lock()
	defer p.heldMu.Unlock()
	r := p.Store.Get(key)
	n, ok := heldIssue(key)
	if r == nil || !ok || len(r.Queue) == 0 || p.Scheduled == nil {
		return
	}
	why := r.Queue[len(r.Queue)-1].Text
	opener, ok := p.Tracker.(adapter.IssueOpener)
	if !ok {
		p.logf("%s: %s can't open issues, so the held issue can't start", p.ref(key), p.Tracker.Describe())
		return
	}
	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()
	held, err := p.Scheduled.Issue(ctx, n)
	if err != nil {
		p.callFailed(err, "%s: couldn't read it", p.ref(key))
		return
	}
	comments, err := p.Scheduled.Comments(ctx, n, time.Time{})
	if err != nil {
		p.callFailed(err, "%s: couldn't read its comments", p.ref(key))
		return
	}
	opened := openedAs(comments)
	if !held.Open && opened == "" {
		p.Store.Remove(key)
		p.logf("%s: closed before it started; its hold is dropped", p.ref(key))
		p.hub.changed()
		return
	}
	if opened == "" {
		if p.hub.settings().DryRun {
			p.logf("%s: dry run: would open it in %s", p.ref(key), p.Tracker.Describe())
			p.Store.Remove(key)
			return
		}
		src := p.source()
		src.claimMu.Lock()
		// Opened with the claimed label, so the opening's webhook doesn't claim it a second time.
		issue, err := opener.OpenIssue(ctx, held.Title, heldBody(held, comments), []string{p.Labels.Claimed})
		if err != nil {
			src.claimMu.Unlock()
			p.callFailed(err, "%s: couldn't open it in %s", p.ref(key), p.Tracker.Describe())
			return
		}
		p.claimLocked(issue, why)
		src.claimMu.Unlock()
		opened = issue.Key
		note := fmt.Sprintf("Its wait is over: it has been opened as %s and work on it starts there.\n\n<!-- openedAs: %s -->", p.Tracker.IssueURL(issue.Key), issue.Key)
		if _, err := p.Scheduled.Comment(ctx, n, note, core.AgentMark{From: key}); err != nil {
			p.callFailed(err, "%s: couldn't link it to %s", p.ref(key), p.ref(issue.Key))
		}
		p.logf("%s: opened as %s", p.ref(key), p.ref(issue.Key))
	}
	if held.Open {
		if err := p.Scheduled.(adapter.IssueCloser).CloseIssue(ctx, n); err != nil {
			p.callFailed(err, "%s: couldn't close it after opening it as %s", p.ref(key), p.ref(opened))
			return
		}
	}
	p.Store.Remove(key)
	p.hub.changed()
	p.hub.schedule()
}

// heldBody is the body of the issue opened for a held one: its own, without the hold, a link back, and what
// people said on it while it waited.
func heldBody(held core.Issue, comments []core.Comment) string {
	var b strings.Builder
	if body := core.StripHolds(held.Body); body != "" {
		b.WriteString(body + "\n\n")
	}
	fmt.Fprintf(&b, "---\nHeld until now as %s.", held.URL)
	var said []string
	for _, c := range comments {
		text := core.StripHolds(c.Body)
		if text == "" || c.Agent != nil || openedAsRe.MatchString(c.Body) {
			continue
		}
		said = append(said, fmt.Sprintf("**%s** (%s):\n\n%s", c.Author, c.At.UTC().Format("2 Jan 2006"), quote(text)))
	}
	if len(said) > 0 {
		b.WriteString("\n\nComments left on it while it was held:\n\n" + strings.Join(said, "\n\n"))
	}
	return b.String()
}

func quote(s string) string {
	return "> " + strings.ReplaceAll(s, "\n", "\n> ")
}
