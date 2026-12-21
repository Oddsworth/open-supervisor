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
// and a comment with a new hold marker moves it.

// heldPrefix starts the keys of the records for the scheduled tracker's issues, so they can't clash with the
// project's own.
const heldPrefix = "scheduled#"

// StartNowLabel on a held issue in the scheduled tracker wakes it at once.
const StartNowLabel = "start-now"

func heldKey(key string) string { return heldPrefix + key }

// heldIssue is a scheduled record's key in the scheduled tracker; ok is false for the project's own issues.
func heldIssue(key string) (string, bool) { return strings.CutPrefix(key, heldPrefix) }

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

// reconcileScheduled reads the scheduled tracker's open issues: it holds each new one, moves one whose hold
// marker changed, wakes one labelled start-now and drops the hold of one closed by hand.
func (p *Project) reconcileScheduled() {
	if p.Scheduled == nil {
		return
	}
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
			p.Store.Remove(r.Key)
			p.logf("%s: closed in %s; its hold is dropped", p.ref(r.Key), p.Scheduled.Describe())
			p.hub.changed()
		}
	}
	for _, issue := range open {
		p.watchHeld(issue)
	}
	p.hub.schedule()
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
	if m == nil || !waiting(m.hold) {
		why := "This issue was held in the scheduled tracker with nothing left to wait for, so it starts now."
		if m != nil && m.hold.Until != nil {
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
	opened := ""
	for _, c := range comments {
		if m := openedAsRe.FindStringSubmatch(c.Body); m != nil {
			opened = m[1]
		}
	}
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
