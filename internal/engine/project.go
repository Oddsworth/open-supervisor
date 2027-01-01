package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Oddsworth/open-supervisor/internal/adapter"
	"github.com/Oddsworth/open-supervisor/internal/ambient"
	"github.com/Oddsworth/open-supervisor/internal/config"
	"github.com/Oddsworth/open-supervisor/internal/core"
	"github.com/Oddsworth/open-supervisor/internal/logx"
	"github.com/Oddsworth/open-supervisor/internal/playbooks"
	"github.com/Oddsworth/open-supervisor/internal/problems"
	"github.com/Oddsworth/open-supervisor/internal/store"
	"github.com/Oddsworth/open-supervisor/internal/worktree"
)

// hub is what a project needs from the supervisor that holds it.
type hub interface {
	settings() config.Settings
	schedule()
	readUsage()
	capture(name string, props map[string]any)
	changed()
	sessionEnv(p *Project, key string) []string
	dataDir() string
	// hostPaths are the paths whose disks need room before a new task starts (see HostPaths).
	hostPaths() []string
	// fact tells every project something happened that an issue may be waiting on.
	fact(f core.Fact)
	// peer is another project under the same supervisor, nil if there is none by the name.
	peer(name string) *Project
	// upstream is the project that is open-supervisor itself, nil if the supervisor doesn't watch it.
	upstream() *Project
	// limit holds every turn on an agent until a time, after one hit the subscription's usage limit; a zero time
	// lifts the hold.
	limit(agent string, until time.Time)
	// share hands a comment read on one of the project's issues to ambient sharing (see Supervisor.share).
	share(p *Project, on string, c core.Comment)
	// jobsChanged rebuilds the hooks after the events or webhooks a project's jobs take changed, and points the
	// project's again.
	jobsChanged(p *Project)
	// JobFirst says why new turns and tasks wait for a job that comes first, or "" when they don't.
	JobFirst() string
}

// Project is one project under the supervisor: it claims the issues its source routes to it, gives each a
// session, queues what happens on the tracker and the code host for the agent, and sets the issue's status labels
// from what each turn reports. Its source hands it the tracker's webhooks and runs the reconcile; the
// supervisor hands it the repo's webhooks and decides when a turn may start (one cap across every project).
type Project struct {
	Name     string
	Spec     *config.Project
	Root     string
	StateDir string
	Tracker  adapter.Tracker
	// Scheduled is the tracker that holds the project's future work, nil when it is kept in Tracker.
	Scheduled adapter.Tracker
	Repo      adapter.Repo
	Agent     adapter.Agent
	AgentName string
	Labels    config.Labels
	Store     *store.Store
	Jobs      *Jobs

	badHolds sync.Map // the unreadable hold markers already logged
	// heldMu keeps two wakes of a scheduled-tracker issue from opening it twice.
	heldMu sync.Mutex
	// watchMu keeps a webhook and the reconcile from bringing the scheduled tracker's issues up to date at once.
	// It is taken before heldMu.
	watchMu sync.Mutex

	// repoConn is the name of the repo's connection, for routing webhooks.
	repoConn    string
	fingerprint string
	branchTmpl  string
	branchRe    *regexp.Regexp
	git         config.Git
	base        string
	hub         hub
	// src is the source that feeds the project; a reload can swap it for an equal one.
	src atomic.Pointer[Source]

	mu            sync.Mutex
	running       map[string]adapter.Turn
	sweep         adapter.Turn
	triage        adapter.Turn
	checkTimers   map[string]*time.Timer
	lastReconcile time.Time
	reconciling   bool
	stopped       bool
	// noRoom is the disk's last refusal of a new worktree, kept while new issues are held for it.
	noRoom *worktree.NoRoom
	// begun: start has run (a reload starts only the projects it built).
	begun bool
	// stopTasks ends the following of the agents' tasks; tasksMu keeps two looks at them from telling an end twice.
	stopTasks context.CancelFunc
	tasksMu   sync.Mutex
}

// source is where the project's issues come from.
func (p *Project) source() *Source { return p.src.Load() }

// Source is where the project's issues come from: its own tracker, or a source with a route to it.
func (p *Project) Source() *Source { return p.source() }

func (p *Project) logf(format string, args ...any) {
	logx.Default.Write(p.Name, filepath.Join(p.StateDir, "log"), format, args...)
}

// callFailed logs a failed call on the tracker or code host, followed by the error, unless the adapter refused
// the call during a rate-limit pause, which it has logged once already.
func (p *Project) callFailed(err error, format string, args ...any) {
	if adapter.IsPaused(err) {
		return
	}
	p.logf(format+": %s", append(args, logx.ErrText(err))...)
}

// BranchFor is the issue's branch.
func (p *Project) BranchFor(key string) string {
	return strings.ReplaceAll(p.branchTmpl, "{key}", key)
}

// issueOfBranch reads the issue key back out of a branch name.
func (p *Project) issueOfBranch(branch string) string {
	if m := p.branchRe.FindStringSubmatch(branch); m != nil {
		return m[1]
	}
	return ""
}

// WorktreePath is where the issue's worktree lives.
func (p *Project) WorktreePath(key string) string {
	return worktree.Dir(p.hub.dataDir(), p.Name, key)
}

// CorrectionsDir is where the agents leave correction notes for the sweep.
func (p *Project) CorrectionsDir() string { return filepath.Join(p.StateDir, "corrections") }

// ProblemsDir is where the agents leave problem notes for the triage.
func (p *Project) ProblemsDir() string { return filepath.Join(p.StateDir, "problems") }

// TriageReport is where the triage writes what it found, when it doesn't open issues.
func (p *Project) TriageReport() string { return filepath.Join(p.StateDir, "triage.md") }

// InflightFile is the courtesy copy of the in-flight list agents can read.
func (p *Project) InflightFile() string { return filepath.Join(p.StateDir, "inflight.md") }

// Running returns the issue's running turn, if any.
func (p *Project) Running(key string) adapter.Turn {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.running[key]
}

// RunningCount is the number of turns this project has going, the sweep and the triage included.
func (p *Project) RunningCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.running)
	if p.sweep != nil {
		n++
	}
	if p.triage != nil {
		n++
	}
	return n
}

// Sweeping reports whether the project's sweep is running.
func (p *Project) Sweeping() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sweep != nil
}

// Triaging reports whether the project's triage is running.
func (p *Project) Triaging() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.triage != nil
}

// Reconciled says when the last reconcile finished and whether one is going.
func (p *Project) Reconciled() (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastReconcile, p.reconciling
}

func (p *Project) start() {
	p.begun = true
	if err := p.Store.Load(); err != nil {
		p.logf("couldn't read the state file: %v", err)
	}
	p.Store.Prune()
	p.recoverInterrupted()
	issues := p.Tracker.Describe()
	if src := p.source(); src != nil && !src.Spec.Implicit() {
		issues += " through " + src.Name
	}
	p.logf("watching %s (issues) and %s (code) from %s with %s", issues, p.Repo.Describe(), p.Root, p.AgentName)
	p.Jobs.start()
	ctx, cancel := context.WithCancel(context.Background())
	p.mu.Lock()
	p.stopTasks = cancel
	p.mu.Unlock()
	go p.followTasks(ctx)
}

func (p *Project) stop() {
	p.mu.Lock()
	p.stopped = true
	for _, t := range p.checkTimers {
		t.Stop()
	}
	chores := []adapter.Turn{p.sweep, p.triage}
	if p.stopTasks != nil {
		p.stopTasks()
	}
	p.mu.Unlock()
	p.Jobs.stop()
	for _, t := range chores {
		if t != nil {
			t.Kill()
		}
	}
}

// recoverInterrupted adopts the turns the last supervisor left running; one with no process to adopt gets a
// note and runs again.
func (p *Project) recoverInterrupted() {
	for _, r := range p.Store.All() {
		switch r.State {
		case store.Running:
			if r.LastTurn != nil && r.LastTurn.Handle != nil && r.LastTurn.Handle.PID > 0 {
				turn := p.Agent.Adopt(*r.LastTurn.Handle, true)
				p.mu.Lock()
				p.running[r.Key] = turn
				p.mu.Unlock()
				p.logf("%s: adopted the running turn (pid %d)", p.ref(r.Key), r.LastTurn.Handle.PID)
				go p.settle(r.Key, r.LastTurn.Events, turn)
				continue
			}
			p.Store.Update(r.Key, func(x *store.Record) {
				x.State = store.Failed
				x.Attempts = 0
				x.RetryAfter = nil
				x.Queue = append([]core.Event{{Type: core.EvNote, Text: "Your previous turn was cut short when the supervisor stopped. Check the issue, the PR and your worktree for where you got to, then carry on.", At: time.Now().UTC()}}, x.Queue...)
			})
		case store.Manual:
			p.Store.Update(r.Key, func(x *store.Record) {
				x.State = x.PreviousState
				if x.State == "" {
					x.State = store.Review
				}
				x.PreviousState = ""
			})
		}
	}
}

// ref is how the log names an issue: #12 for numbered trackers, PROJ-12 for keyed ones.
func (p *Project) ref(key string) string { return refOf(key) }

// reconcileTimeout bounds a reconcile's read of the open issues and its pass over them; issueTimeout bounds the
// upkeep of each held issue after it. Variables so tests can shorten them.
var (
	reconcileTimeout = 5 * time.Minute
	issueTimeout     = time.Minute
)

// settleAfter is how long the reconcile keeps reading a closed PR, or a closed issue whose PRs are all closed.
// Webhooks still bring what happens after.
const settleAfter = time.Hour

func ctxTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

// ---- signals from webhooks ------------------------------------------------------------------------------

// onSignal takes the repo's signals, and the tracker's about issues the project holds (its source routes the
// rest).
func (p *Project) onSignal(s core.Signal) {
	switch s.Type {
	case core.SigPing:
		p.logf("webhook: hello from %s", s.Key)
	case core.SigIssueReopened:
		key := s.Key
		if s.Issue != nil {
			key = s.Issue.Key
		}
		if r := p.Store.Get(key); r != nil {
			p.Store.Update(r.Key, func(x *store.Record) { x.IssueClosedReported = false })
			p.enqueue(r.Key, core.Event{Type: core.EvIssue, Action: "reopened", At: time.Now().UTC()})
		}
	case core.SigIssueClosed:
		r := p.Store.Get(s.Key)
		if r != nil && !r.IssueClosedReported && r.State != store.Finished {
			p.Store.Update(r.Key, func(x *store.Record) { x.IssueClosedReported = true })
			p.enqueue(r.Key, core.Event{Type: core.EvIssue, Action: "closed", At: time.Now().UTC()})
		}
	case core.SigIssueMoved:
		p.issueMoved(s.Key, s.Issue)
	case core.SigIssueComment:
		if s.Comment == nil {
			return
		}
		r := p.Store.Get(s.Key)
		if r == nil {
			return
		}
		go p.noteHold(r.Key, s.Comment.ID, s.Comment.Body)
		p.ingest(r, *s.Comment)
	case core.SigPRComment:
		if s.Comment == nil || s.PR == nil {
			return
		}
		r := p.recordForPR(*s.PR)
		if r == nil {
			return
		}
		c := *s.Comment
		c.PR = s.PR.ID
		p.ingest(r, c)
	case core.SigPRChanged:
		if s.PR == nil {
			return
		}
		r := p.recordForPR(*s.PR)
		if r == nil {
			return
		}
		if s.PR.HeadSHA != "" {
			p.Store.Update(r.Key, func(x *store.Record) { x.SetHead(s.PR.ID, s.PR.HeadSHA) })
			p.scheduleChecks(s.PR.HeadSHA)
		}
		key := r.Key
		go p.checkConflict(key, "", conflictTries)
	case core.SigPushed:
		if s.Key != "" {
			p.basePushed(s.Key)
		}
	case core.SigPRClosed:
		if s.PR == nil {
			return
		}
		go p.hub.fact(core.Fact{Kind: core.CondPR, Project: p.Name, Ref: strconv.Itoa(s.PR.ID), On: string(s.PR.State)})
		if r := p.recordForPR(*s.PR); r != nil {
			p.reportPRClosed(r.Key, *s.PR)
		}
	case core.SigChecks:
		if s.SHA != "" {
			p.scheduleChecks(s.SHA)
		}
	}
}

// recordForPR finds the issue a PR belongs to: one already known, its branch, or an issue its body refers to.
func (p *Project) recordForPR(pr core.PR) *store.Record {
	if r := p.Store.ByPR(pr.ID); r != nil {
		return r
	}
	key := p.issueOfPR(pr)
	if key == "" {
		return nil
	}
	return p.Store.Update(key, func(x *store.Record) { x.AddPR(pr.ID) })
}

// issueOfPR is the tracked issue a PR is for, if any.
func (p *Project) issueOfPR(pr core.PR) string {
	if key := p.issueOfBranch(pr.Branch); key != "" && p.Store.Get(key) != nil {
		return key
	}
	for _, key := range p.Tracker.RefsIn(pr.Title + "\n" + pr.Body) {
		if p.Store.Get(key) != nil {
			return key
		}
	}
	return ""
}

// reportPRClosed tells the agent one of its PRs merged or closed, once. One that closed before the issue was
// claimed is only noted: an issue taken up again after its record was dropped has the PRs of its earlier rounds
// on its branch, and they aren't news.
func (p *Project) reportPRClosed(key string, view core.PR) {
	pr := view.ID
	if r := p.Store.Get(key); r == nil || slices.Contains(r.ClosedPRs, pr) {
		return
	}
	already, old := false, false
	p.Store.Update(key, func(x *store.Record) {
		for _, c := range x.ClosedPRs {
			if c == pr {
				already = true
				return
			}
		}
		old = !view.ClosedAt.IsZero() && view.ClosedAt.Before(x.ClaimedAt)
		x.ClosedPRs = append(x.ClosedPRs, pr)
		if x.PRClosedAt == nil {
			x.PRClosedAt = map[int]time.Time{}
		}
		x.PRClosedAt[pr] = time.Now().UTC()
	})
	if already || old {
		return
	}
	action := "closed"
	if view.State == core.PRMerged {
		action = "merged"
	}
	p.enqueue(key, core.Event{Type: core.EvPR, PR: pr, Action: action, At: time.Now().UTC()})
}

// ---- comments -------------------------------------------------------------------------------------------

// ingest hands a comment to the agent unless it is a bot's chatter (see botCounts), the agent's own or
// already seen, and acknowledges it where the service allows.
func (p *Project) ingest(r *store.Record, c core.Comment) bool {
	return p.ingestOpt(r, c, true)
}

// ingestOpt is ingest; schedule false queues the comment without starting a turn, so a batch read in one go
// becomes one turn.
func (p *Project) ingestOpt(r *store.Record, c core.Comment, schedule bool) bool {
	p.hub.share(p, r.Key, c)
	// The mark comes first: agents post through a bot app when one is set up, and another agent's comment
	// still has to reach this one.
	if c.Agent != nil {
		if c.Agent.From == "" || c.Agent.From == r.Key {
			return false
		}
	} else if c.Bot && !p.botCounts(c) {
		return false
	}
	fresh := false
	p.Store.Update(r.Key, func(x *store.Record) {
		if x.HasSeen(c.ID) {
			return
		}
		fresh = true
		x.Seen = append(x.Seen, c.ID)
		if c.At.After(x.Since) {
			x.Since = c.At
		}
	})
	if !fresh {
		return false
	}
	if c.Agent != nil {
		// Comments that reach one agent from another's work, direct or shared, are the coordination
		// experiment's measure of how much agents tell each other.
		p.hub.capture("agent_cross_comment", map[string]any{"project": p.Name, "issue": r.Key, "from": c.Agent.From,
			"shared": ambient.IsShare(c.Body), "coordination": p.hub.settings().Ambient.Mode(), "chars": len(c.Body)})
	}
	cc := c
	p.enqueueOpt(r.Key, core.Event{Type: core.EvComment, Comment: &cc, At: c.At}, schedule)
	if p.hub.settings().DryRun {
		return true
	}
	var reactor adapter.Reactor
	if c.Kind == core.OnIssue {
		reactor, _ = p.Tracker.(adapter.Reactor)
	} else {
		reactor, _ = p.Repo.(adapter.Reactor)
	}
	if reactor != nil {
		go func() {
			ctx, cancel := ctxTimeout(30 * time.Second)
			defer cancel()
			if err := reactor.React(ctx, c); err != nil {
				p.callFailed(err, "%s: couldn't acknowledge %s", p.ref(r.Key), c.URL)
			}
		}()
	}
	return true
}

// enqueue queues an event for the issue's next turn, or hands it to the running turn when it is one people
// said and the turn can take it. Another agent's comment only waits for the next turn: it never starts one.
func (p *Project) enqueue(key string, e core.Event) { p.enqueueOpt(key, e, true) }

func (p *Project) enqueueOpt(key string, e core.Event, schedule bool) {
	r := p.Store.Update(key, func(x *store.Record) { x.Queue = append(x.Queue, e) })
	if r == nil {
		return
	}
	if r.State == store.Running && e.Interjects() && p.interject(key, e) {
		return
	}
	suffix := ""
	switch {
	case !e.Wakes():
		suffix = " (queued for the next turn)"
	case r.State == store.Running:
		suffix = " (queued; a turn is running)"
	case r.State == store.Manual:
		suffix = " (queued; you are attached)"
	}
	p.logf("%s: %s%s", p.ref(key), e.Describe(), suffix)
	if schedule && e.Wakes() {
		p.hub.schedule()
	}
}

// interject hands a queued event to the running turn. It stays in the queue until the agent takes it in, so
// one the turn ends without seeing (or a supervisor restart) leaves it for the next turn.
func (p *Project) interject(key string, e core.Event) bool {
	turn := p.Running(key)
	if turn == nil {
		return false
	}
	sent := turn.Send(core.RenderInterjection(e), func(taken bool) {
		if !taken {
			p.logf("%s: %s wasn't taken in before the turn ended; queued for the next one", p.ref(key), e.Describe())
			return
		}
		p.Store.Update(key, func(x *store.Record) {
			for i, q := range x.Queue {
				if q.Same(e) {
					x.Queue = append(x.Queue[:i], x.Queue[i+1:]...)
					break
				}
			}
			if x.LastTurn != nil {
				x.LastTurn.Events = append(x.LastTurn.Events, e)
			}
		})
		p.logf("%s: the running turn took in the %s", p.ref(key), e.Describe())
	})
	if sent {
		p.logf("%s: %s (sent to the running turn)", p.ref(key), e.Describe())
	}
	return sent
}

// Message is a message typed into the TUI: into the running turn if there is one, else queued for a turn now.
func (p *Project) Message(key, text string) {
	if p.Store.Get(key) == nil || strings.TrimSpace(text) == "" {
		return
	}
	p.enqueue(key, core.Event{Type: core.EvMessage, Text: text, At: time.Now().UTC()})
}

// ---- claiming -------------------------------------------------------------------------------------------

// maybeClaim claims an open issue nobody has: label it and give it a session. reopened lets a labelled,
// untracked issue through.
func (p *Project) maybeClaim(issue core.Issue, reopened bool) {
	src := p.source()
	src.claimMu.Lock()
	defer src.claimMu.Unlock()
	if !issue.Open || issue.Waiting || src.Holder(issue.Key) != nil {
		return
	}
	if !p.Labels.Admits(issue.HasLabel) {
		return
	}
	if issue.HasLabel(p.Labels.Claimed) && !reopened {
		return
	}
	// A scheduled issue with a hold marker waits for it; one without is a timer issue to run now. An issue
	// whose body carries a marker waits for it too, labelled or not: it may have been written by hand.
	var marker *holdMarker
	labelled := issue.HasLabel(p.Labels.Scheduled)
	if _, inBody := core.HoldIn(issue.Body); labelled || inBody {
		m, err := p.latestHold(issue.Key)
		if err != nil {
			p.callFailed(err, "%s: couldn't read its hold", p.ref(issue.Key))
			return
		}
		marker = m
	}
	if marker != nil && waiting(marker.hold) {
		p.Store.Create(issue.Key, issue.Title, issue.URL, p.Agent.NewSession())
		p.Store.Update(issue.Key, func(x *store.Record) {
			x.State = store.Scheduled
			setHold(x, marker.hold, marker.commentID)
		})
		p.logf("%s: held for %s", p.ref(issue.Key), marker.hold.Describe())
		p.warnUnknown(marker.hold)
		if !labelled {
			p.editLabels(issue.Key, []string{p.Labels.Scheduled}, nil)
		}
		p.hub.changed()
		if len(marker.hold.Conds) > 0 {
			go p.checkWaits(issue.Key)
		}
		return
	}
	if len(p.Store.Active()) >= p.hub.settings().MaxOpen {
		p.logf("%s: holding; %d issues already claimed", p.ref(issue.Key), p.hub.settings().MaxOpen)
		return
	}
	if !p.roomForIssue(issue.Key) {
		return
	}
	note := ""
	if marker != nil && marker.hold.Until != nil {
		note = fmt.Sprintf("This issue was scheduled to start at %s, and that time has come.", marker.hold.Until.Format(time.RFC3339))
	}
	p.claimLocked(issue, note)
	if labelled {
		p.editLabels(issue.Key, nil, []string{p.Labels.Scheduled})
	}
}

// roomForIssue reports whether the disk has room for a new issue's worktree, as its setup would check, so an
// issue isn't claimed only for its agent to fail at the first step. It stays unclaimed, and a later reconcile
// claims it once space frees. The hold is logged when it starts and when it ends, not on every issue.
func (p *Project) roomForIssue(key string) bool {
	path := p.WorktreePath(key)
	if _, err := os.Stat(path); err == nil {
		return true
	}
	_, _, disk := p.hub.settings().Host.Thresholds()
	spec := worktree.Spec{Root: p.Root, Remote: p.git.RemoteName(), Path: path, Disk: disk}
	ref := p.checkoutRef()
	var full *worktree.NoRoom
	errors.As(spec.RoomFor(ref), &full)
	p.mu.Lock()
	was := p.noRoom
	p.mu.Unlock()
	// On the first refusal, clear the worktrees no issue needs any more, as setup would, and look again.
	if full != nil && was == nil {
		_, spare := IssueWorktrees(p.hub.dataDir(), p.StateDir, p.Name, p.Store)
		if RemoveSpare(p.Root, p.git.RemoteName(), spare, p.logf) > 0 {
			full = nil
			errors.As(spec.RoomFor(ref), &full)
		}
	}
	p.mu.Lock()
	p.noRoom = full
	p.mu.Unlock()
	switch {
	case full != nil && was == nil:
		p.logf("holding new issues: the disk has %s free, and a worktree needs about %s on top of the %s kept free (settings.host.disk)",
			worktree.Bytes(full.Free), worktree.Bytes(full.Need), worktree.Bytes(full.Keep))
	case full == nil && was != nil:
		p.logf("the disk has room for new worktrees again; claiming new issues")
	}
	return full == nil
}

// checkoutRef is what a new worktree would check out, for sizing it: the base branch on the remote, else the
// main checkout's HEAD.
func (p *Project) checkoutRef() string {
	if p.base != "" {
		ref := p.git.RemoteName() + "/" + p.base
		if err := exec.Command("git", "-C", p.Root, "rev-parse", "-q", "--verify", ref).Run(); err == nil {
			return ref
		}
	}
	return "HEAD"
}

// claimLocked claims an issue; the caller holds claimMu.
func (p *Project) claimLocked(issue core.Issue, note string) {
	if p.Store.Get(issue.Key) != nil {
		return
	}
	p.Store.Create(issue.Key, issue.Title, issue.URL, p.Agent.NewSession())
	if note != "" {
		p.Store.Update(issue.Key, func(x *store.Record) {
			x.Queue = append(x.Queue, core.Event{Type: core.EvNote, Text: note, At: time.Now().UTC()})
		})
	}
	var remove []string
	if p.Labels.Unrouted != "" && issue.HasLabel(p.Labels.Unrouted) {
		remove = append(remove, p.Labels.Unrouted)
	}
	p.editLabels(issue.Key, []string{p.Labels.Claimed}, remove)
	p.transition(issue.Key, "claimed")
	p.logf("claimed %s %s", p.ref(issue.Key), issue.Title)
	p.hub.schedule()
}

// ClaimNow claims by hand, labels and routes or not: a backlog issue the owner wants done now, or a run of one
// already tracked.
func (p *Project) ClaimNow(key string) error {
	if p.Store.Get(key) != nil {
		p.RunNow(key)
		return nil
	}
	src := p.source()
	if h := src.Holder(key); h != nil {
		return fmt.Errorf("%s has it", h.Name)
	}
	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()
	issue, err := p.Tracker.Issue(ctx, key)
	if err != nil {
		return err
	}
	src.claimMu.Lock()
	defer src.claimMu.Unlock()
	if h := src.Holder(key); h != nil {
		return fmt.Errorf("%s has it", h.Name)
	}
	src.forget(issue.Key)
	p.claimLocked(issue, "")
	return nil
}

func (p *Project) editLabels(key string, add, remove []string) {
	if p.hub.settings().DryRun {
		return
	}
	add, remove = nonEmpty(add), nonEmpty(remove)
	if len(add) == 0 && len(remove) == 0 {
		return
	}
	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()
	if err := p.Tracker.EditLabels(ctx, key, add, remove); err != nil {
		p.callFailed(err, "%s: couldn't change the labels", p.ref(key))
	}
}

func (p *Project) transition(key, state string) {
	t, ok := p.Tracker.(adapter.Transitioner)
	if !ok || p.hub.settings().DryRun {
		return
	}
	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()
	if err := t.Transition(ctx, key, state); err != nil {
		p.callFailed(err, "%s: couldn't move it to its %s status", p.ref(key), state)
	}
}

// setStatus puts the status label for the state on the issue and takes the others off.
func (p *Project) setStatus(key string, state string) {
	want := p.Labels.Status(state)
	var add, remove []string
	for _, l := range p.Labels.Statuses() {
		if l == want {
			add = append(add, l)
		} else {
			remove = append(remove, l)
		}
	}
	p.editLabels(key, add, remove)
}

func nonEmpty(xs []string) []string {
	var out []string
	for _, x := range xs {
		if x != "" {
			out = append(out, x)
		}
	}
	return out
}

// RunNow runs a turn on a tracked issue now, with a note if nothing is queued. It also retries a failed one and
// wakes a scheduled one.
func (p *Project) RunNow(key string) {
	r := p.Store.Get(key)
	if r == nil || r.State == store.Running || r.State == store.Manual {
		return
	}
	if r.State == store.Scheduled {
		go func() {
			p.endHold(key, "The owner asked for a turn now, before what the issue was waiting for. Check where it has got to and carry on, or wait again.", "owner", "")
			p.hub.schedule()
		}()
		return
	}
	// The owner asking for a turn lifts a usage-limit hold too: they may know the limit has gone.
	p.hub.limit(p.AgentName, time.Time{})
	p.Store.Update(key, func(x *store.Record) {
		x.Attempts = 0
		x.RetryAfter = nil
		if x.State == store.Failed {
			if x.Turns > 0 {
				x.State = store.Review
			} else {
				x.State = store.Queued
			}
		}
		if len(x.Queue) == 0 && x.Turns > 0 {
			x.Queue = append(x.Queue, core.Event{Type: core.EvNote, Text: "The owner asked for a turn now. Check the issue and the PR for anything outstanding and carry on.", At: time.Now().UTC()})
		}
	})
	p.hub.schedule()
}

// Drop forgets an issue: kills its turn, drops its record and clears its status labels. The claimed label
// stays, so it isn't claimed again unless reopened or claimed by hand.
func (p *Project) Drop(key string) {
	r := p.Store.Get(key)
	if r == nil {
		return
	}
	if t := p.Running(key); t != nil {
		t.Kill()
	}
	p.Store.Remove(key)
	p.logf("%s: dropped from the list", p.ref(key))
	if _, held := heldIssue(key); held {
		p.hub.changed()
		return
	}
	go p.setStatus(key, "")
	p.hub.changed()
}

// KillTurn stops the issue's running turn; it is marked failed and RunNow reruns it.
func (p *Project) KillTurn(key string) {
	if t := p.Running(key); t != nil {
		p.logf("%s: killing the running turn", p.ref(key))
		t.Kill()
	}
}

// ---- turns ----------------------------------------------------------------------------------------------

func (p *Project) runnable(r *store.Record) bool {
	s := p.hub.settings()
	switch {
	case r.State == store.Running || r.State == store.Manual:
		return false
	case r.State == store.Scheduled && r.Turns == 0:
		return false
	case r.State == store.Failed && r.Attempts >= s.MaxAttempts:
		return false
	case r.State == store.Failed && r.RetryAfter != nil && time.Now().Before(*r.RetryAfter):
		return false
	}
	return r.State == store.Queued || slices.ContainsFunc(r.Queue, core.Event.Wakes)
}

// candidates are the issues with a turn to run: the ones already under way first, then the oldest claim.
func (p *Project) candidates() []*store.Record {
	var out []*store.Record
	for _, r := range p.Store.All() {
		if p.runnable(r) && !p.reserved(r.Key) {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Turns == 0, out[j].Turns == 0
		if a == b {
			return out[i].ClaimedAt.Before(out[j].ClaimedAt)
		}
		return !a
	})
	return out
}

// inflight is the list of the project's other issues in flight, with what each touches.
func (p *Project) inflight(except string) string {
	var all, others []string
	for _, r := range p.Store.Active() {
		touches := r.Touches
		if touches == "" {
			touches = "not reported yet"
		}
		line := fmt.Sprintf("- %s %s: %s", p.ref(r.Key), r.Title, touches)
		all = append(all, line)
		if r.Key != except {
			others = append(others, line)
		}
	}
	_ = os.MkdirAll(p.StateDir, 0o755)
	_ = os.WriteFile(p.InflightFile(), []byte(strings.Join(all, "\n")+"\n"), 0o644)
	return strings.Join(others, "\n")
}

// worktreeGone tells a resumed agent its worktree went since its last turn (cleared as spare, or by hand). It
// promises .local/ back only when it was kept (worktree.Kept): a worktree removed by hand, or before keeping it
// existed, took .local/ with it.
func worktreeGone(kept bool) string {
	const gone = "## Your worktree is gone\n\nThe issue's worktree isn't there any more. `agent worktree setup` makes it again from the branch, with everything committed and pushed"
	if kept {
		return gone + ", and puts back `.local/` as it was. Anything else that wasn't committed is lost."
	}
	return gone + ". Nothing was kept from its `.local/`, so setup makes an empty one: rebuild what you need from there. Anything else that wasn't committed is lost too."
}

func (p *Project) turnBody(r *store.Record, events []core.Event, handoff bool) (args, body string) {
	if handoff {
		return r.Key + " handoff", "## Handoff from your last session\n\n" + strings.TrimSpace(r.Handoff) +
			"\n\n## Since your last turn\n\n" + core.Render(events)
	}
	if r.Turns == 0 {
		var b strings.Builder
		if in := p.inflight(r.Key); in != "" {
			b.WriteString("In flight (other agents' issues; before you build, check whether any overlaps yours):\n" + in)
		}
		if len(events) > 0 {
			if b.Len() > 0 {
				b.WriteString("\n\n")
			}
			b.WriteString("## Already waiting\n\n" + core.Render(events))
		}
		return r.Key, b.String()
	}
	return r.Key + " events", "## Since your last turn\n\n" + core.Render(events)
}

// reserved reports whether the issue has a turn running or about to start.
func (p *Project) reserved(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.running[key]
	return ok
}

// tryStart reserves the issue's slot in the running map so two schedulers never start the same turn.
func (p *Project) tryStart(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return false
	}
	if _, ok := p.running[key]; ok {
		return false
	}
	p.running[key] = nil
	return true
}

// runTurn starts a turn on the issue and waits for it. The caller has reserved the slot with tryStart.
func (p *Project) runTurn(key string) {
	r := p.Store.Get(key)
	if r == nil {
		p.mu.Lock()
		delete(p.running, key)
		p.mu.Unlock()
		return
	}
	// Take the queue only if there is still something to say: the schedule chose the issue from a look at the
	// store, and a turn that settled in between may have taken what it saw.
	var events []core.Event
	idle := false
	p.Store.Update(key, func(x *store.Record) {
		// A first turn, a retry and a turn the owner asked for run on an empty queue; nothing else does.
		if x.State == store.Running || x.State == store.Manual || x.State != store.Queued && x.State != store.Failed && !slices.ContainsFunc(x.Queue, core.Event.Wakes) {
			idle = true
			return
		}
		events = x.Queue
		x.Queue = []core.Event{}
	})
	if idle {
		p.mu.Lock()
		delete(p.running, key)
		p.mu.Unlock()
		return
	}
	kind := "events"
	if r.Turns == 0 {
		kind = "start"
	}
	// A session that has run before is resumed, even when its first turn never ended. A cold one instead hands
	// off to a fresh session that starts from the last turn's note.
	session := r.Session
	resume := p.Agent.SessionExists(p.Root, session)
	handoff := p.handsOff(r, resume)
	if handoff && resume {
		session, resume = p.Agent.NewSession(), false
	}
	// A resumed turn works in the worktree without running its setup again, so bring the copied files (.env)
	// up to date with the main checkout first.
	worktree.Refresh(worktree.Spec{Root: p.Root, Path: p.WorktreePath(key), Copy: p.Spec.Worktree.Copy})
	args, body := p.turnBody(r, events, handoff)
	if r.Turns > 0 && worktree.Gone(p.Root, p.WorktreePath(key), p.BranchFor(key)) {
		body += "\n\n" + worktreeGone(worktree.Kept(p.WorktreePath(key)))
	}
	body = withExtra(body, playbooks.Project(p.Root, "work-issue"))
	ctx := context.Background()
	turn, err := p.Agent.Start(ctx, adapter.TurnSpec{
		Cwd:        p.Root,
		Env:        p.hub.sessionEnv(p, key),
		Dir:        filepath.Join(p.StateDir, "turns", safeName(key)),
		Playbook:   "work-issue",
		Args:       args,
		Body:       body,
		Session:    session,
		Resume:     resume,
		Structured: true,
		DryRun:     p.hub.settings().DryRun,
	})
	if err != nil {
		p.mu.Lock()
		delete(p.running, key)
		p.mu.Unlock()
		p.Store.Update(key, func(x *store.Record) {
			x.Queue = append(events, x.Queue...)
		})
		p.failed(key, events, core.Outcome{Error: "couldn't start the agent: " + err.Error()})
		return
	}
	h := turn.Handle()
	p.Store.Update(key, func(x *store.Record) {
		if session != x.Session {
			x.PastSessions = append(x.PastSessions, x.Session)
			x.Session = session
		}
		x.State = store.Running
		x.LastTurn = &store.Turn{Kind: kind, StartedAt: h.StartedAt, Events: events, Handle: &h, Handoff: handoff}
	})
	p.mu.Lock()
	p.running[key] = turn
	p.mu.Unlock()
	p.hub.changed()
	// The agent is at work again, so nothing waits on the owner until the turn ends.
	if r.State == store.Failed || p.Labels.Status(string(r.State)) != "" {
		p.setStatus(key, "")
	}
	desc := make([]string, len(events))
	for i, e := range events {
		desc[i] = e.Describe()
	}
	detail := kind
	if handoff {
		detail = "handoff to a fresh session"
	}
	if len(desc) > 0 {
		detail += ": " + strings.Join(desc, ", ")
	}
	p.logf("%s: turn %d started (%s)", p.ref(key), r.Turns+1, detail)
	p.settle(key, events, turn)
}

// handsOff reports whether the issue's next turn starts a fresh session from the last turn's handoff note: when
// the session never got as far as being written, or its last turn ended more than handoffMinutes ago, so its
// prompt cache has expired and resuming would rebuild the whole context first.
func (p *Project) handsOff(r *store.Record, resume bool) bool {
	if r.Turns == 0 || strings.TrimSpace(r.Handoff) == "" {
		return false
	}
	if !resume {
		return true
	}
	st := p.hub.settings()
	if st.HandoffMinutes == nil || r.LastTurn == nil || r.LastTurn.EndedAt == nil {
		return false
	}
	return time.Since(*r.LastTurn.EndedAt) > time.Duration(*st.HandoffMinutes)*time.Minute
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func safeName(s string) string { return unsafeName.ReplaceAllString(s, "-") }

// settle waits for a turn and acts on how it ended.
func (p *Project) settle(key string, events []core.Event, turn adapter.Turn) {
	<-turn.Done()
	outcome := turn.Outcome()
	p.mu.Lock()
	delete(p.running, key)
	stopped := p.stopped
	p.mu.Unlock()
	if stopped {
		// A reload replaced this project; the new one adopts the turn's result.
		return
	}
	if !outcome.OK || outcome.Status == nil {
		p.failed(key, events, outcome)
		return
	}
	s := outcome.Status
	now := time.Now().UTC()
	p.Store.Update(key, func(x *store.Record) {
		x.State = store.State(s.State)
		if s.State == core.Finished {
			// Nothing is left to wait for.
			x.RunAt, x.Waits, x.WaitAll, x.WaitSince = nil, nil, false, nil
		}
		x.Turns++
		x.Attempts = 0
		x.RetryAfter = nil
		x.Cost += outcome.Cost
		x.Tokens = x.Tokens.Add(outcome.Tokens)
		if s.Touches != "" {
			x.Touches = s.Touches
		}
		x.Handoff = s.Handoff
		if s.Preview != "" {
			x.Preview = s.Preview
		}
		for _, pr := range s.PRs {
			x.AddPR(pr)
		}
		if x.LastTurn != nil {
			x.LastTurn.EndedAt = &now
			x.LastTurn.Summary = s.Summary
			x.LastTurn.Cost = outcome.Cost
			x.LastTurn.Tokens = outcome.Tokens
			x.LastTurn.Models = outcome.Models
			x.LastTurn.Handle = nil
		}
	})
	p.logf("%s: turn ended %s after %.1f min: %s", p.ref(key), s.State, outcome.Duration.Minutes(), s.Summary)
	p.report(key, outcome)
	state := s.State
	if s.State != core.Finished && p.hold(key) {
		if r := p.Store.Get(key); r != nil {
			p.logf("%s: waiting for %s", p.ref(key), holdText(r))
		}
	} else {
		state = p.applyState(key, s.State)
	}
	go p.hub.fact(core.Fact{Kind: core.CondIssue, Project: p.Name, Ref: key, On: string(state)})
	p.hub.schedule()
}

const (
	// limitGrace is how long after the usage limit lifts a turn it stopped runs again.
	limitGrace = 2 * time.Minute
	// limitWait is how long to wait when claude didn't say when the limit lifts.
	limitWait = 30 * time.Minute
)

func (p *Project) failed(key string, events []core.Event, outcome core.Outcome) {
	now := time.Now().UTC()
	errText := outcome.Error
	if errText == "" {
		errText = "the turn ended without a status"
	}
	// A turn the usage limit stopped isn't the issue's fault: it doesn't count as an attempt, and it runs again
	// shortly after the limit lifts.
	var limitRetry time.Time
	if outcome.Limited {
		limitRetry = now.Add(limitWait)
		if outcome.ResetsAt != nil {
			limitRetry = outcome.ResetsAt.Add(limitGrace)
		}
		// Hold the agent before the record turns Failed, so a schedule in between can't start another turn on it.
		p.hub.limit(p.AgentName, limitRetry)
	}
	r := p.Store.Update(key, func(x *store.Record) {
		x.State = store.Failed
		retry := limitRetry
		if !outcome.Limited {
			x.Attempts++
			retry = now.Add(time.Duration(x.Attempts*5) * time.Minute)
		}
		x.RetryAfter = &retry
		x.Cost += outcome.Cost
		x.Tokens = x.Tokens.Add(outcome.Tokens)
		// Events taken in mid-turn are in LastTurn.Events too.
		back := events
		if x.LastTurn != nil && x.LastTurn.Events != nil {
			back = x.LastTurn.Events
		}
		x.Queue = append(append([]core.Event{}, back...), x.Queue...)
		if x.LastTurn != nil {
			x.LastTurn.EndedAt = &now
			x.LastTurn.Error = errText
			x.LastTurn.Cost = outcome.Cost
			x.LastTurn.Tokens = outcome.Tokens
			x.LastTurn.Models = outcome.Models
			x.LastTurn.Handle = nil
		}
	})
	p.report(key, outcome)
	retry := " (press r to retry)"
	switch {
	case outcome.Limited:
		retry = " (retry at " + core.Clock(limitRetry) + ")"
	case r != nil && r.Attempts < p.hub.settings().MaxAttempts:
		retry = fmt.Sprintf(" (retry in %d min)", r.Attempts*5)
	}
	p.logf("%s: turn failed after %.1f min: %s%s", p.ref(key), outcome.Duration.Minutes(), errText, retry)
	p.hub.schedule()
}

// applyState sets the labels and does the follow-ups for the state a turn ended in, and returns the state it
// settled on: a building turn with nothing to wake it is taken as help.
func (p *Project) applyState(key string, state core.AgentState) core.AgentState {
	building := false
	if state == core.Building {
		// The checks may already have landed while the agent was finishing up.
		if open, ok := p.refreshPRs(key); ok && !open && !p.tasksRunning(key) {
			state = p.nothingToWake(key)
		} else {
			building = true
		}
	}
	p.setStatus(key, string(state))
	p.transition(key, string(state))
	switch {
	case building:
		if r := p.Store.Get(key); r != nil && r.HeadSHA != "" {
			p.evaluateChecks(r.HeadSHA)
		}
	case state == core.Finished:
		path := p.WorktreePath(key)
		if tasks := TasksWithin(p.StateDir, path); len(tasks) > 0 {
			p.logf("%s: keeping the worktree for the tasks that need it (%s)", p.ref(key), TaskNames(tasks))
		} else if _, err := os.Stat(path); err == nil {
			if err := worktree.Retire(worktree.Spec{Root: p.Root, Path: path}); err != nil {
				p.logf("%s: couldn't remove the worktree: %s", p.ref(key), logx.ErrText(err))
			} else {
				p.logf("%s: removed the worktree", p.ref(key))
			}
		}
	}
	return state
}

// nothingToWakeText is what the supervisor says on an issue whose turn ended building with nothing to wake it.
const nothingToWakeText = "The last turn ended as building, but the issue has no open PR, no running `agent task` and " +
	"no wait, so nothing would wake it: any subagents or background commands it left running were stopped " +
	"when the turn ended. It is waiting for you as help: comment, or message the agent, to start it again."

// nothingToWake takes a building turn with no open PR, task or wait as help, since no checks will come to resume
// it, and says why on the issue.
func (p *Project) nothingToWake(key string) core.AgentState {
	p.Store.Update(key, func(x *store.Record) { x.State = store.Help })
	p.logf("%s: ended building with no open PR, task or wait to wake it; taken as help", p.ref(key))
	if !p.hub.settings().DryRun {
		ctx, cancel := ctxTimeout(30 * time.Second)
		defer cancel()
		if _, err := p.Tracker.Comment(ctx, key, nothingToWakeText, core.AgentMark{From: key}); err != nil {
			p.callFailed(err, "%s: couldn't say nothing would wake it", p.ref(key))
		}
	}
	return core.Help
}

// tasksRunning reports whether one of the issue's tasks is going, waiting for the host, or was just saved and is
// about to start: its end wakes the issue.
func (p *Project) tasksRunning(key string) bool {
	for _, t := range Tasks(p.StateDir) {
		if t.Issue != key || t.EndedAt != nil {
			continue
		}
		if t.Live() || t.PID == 0 && time.Since(t.StartedAt) < time.Minute {
			return true
		}
	}
	return false
}

// report sends one telemetry event per turn, then asks for a fresh read of the usage windows.
func (p *Project) report(key string, o core.Outcome) {
	r := p.Store.Get(key)
	props := map[string]any{
		"project":     p.Name,
		"repo":        p.Repo.Describe(),
		"tracker":     p.Tracker.Describe(),
		"source":      p.source().Name,
		"agent":       p.AgentName,
		"issue":       key,
		"ok":          o.OK,
		"error":       o.Error,
		"duration_s":  int(o.Duration.Seconds()),
		"cost_usd":    o.Cost,
		"models":      o.Models,
		"model_calls": o.ModelCalls,
		"tool_calls":  o.ToolCalls,
		// coordination says which arm of the coordination experiment the turn ran under.
		"coordination": p.hub.settings().Ambient.Mode(),
	}
	if o.Status != nil {
		props["state"] = string(o.Status.State)
		if len(o.Status.Shared) > 0 {
			props["shared_used"] = o.Status.Shared
		}
	} else if !o.OK {
		props["state"] = "failed"
	}
	if o.Tokens != nil {
		props["input_tokens"] = o.Tokens.Input
		props["output_tokens"] = o.Tokens.Output
		props["cache_read_tokens"] = o.Tokens.CacheRead
		props["cache_creation_tokens"] = o.Tokens.CacheCreation
	}
	if r != nil {
		props["title"] = r.Title
		props["turn"] = r.Turns
		props["session"] = r.Session
		if r.LastTurn != nil {
			props["kind"] = r.LastTurn.Kind
			props["handoff"] = r.LastTurn.Handoff
			types := make([]string, len(r.LastTurn.Events))
			for i, e := range r.LastTurn.Events {
				types[i] = string(e.Type)
			}
			props["events"] = types
		}
	}
	p.hub.capture("agent_turn", props)
	go p.hub.readUsage()
}

// ---- checks ---------------------------------------------------------------------------------------------

// scheduleChecks judges a commit's checks a little after the last event about it, so one push gives one event.
func (p *Project) scheduleChecks(sha string) {
	if p.Store.BySHA(sha) == nil {
		return
	}
	delay := time.Duration(p.hub.settings().ChecksDebounceSeconds) * time.Second
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return
	}
	if t := p.checkTimers[sha]; t != nil {
		t.Stop()
	}
	p.checkTimers[sha] = time.AfterFunc(delay, func() {
		p.mu.Lock()
		delete(p.checkTimers, sha)
		p.mu.Unlock()
		p.evaluateChecks(sha)
	})
}

// evaluateChecks reports a commit's checks to its issue once they have all finished: once per head, and again for
// checks that turn up on it later (a deploy that started after CI had passed) or are run again. A failure is
// reported whatever state the issue is in, since a PR can go red after the agent ended its turn review or done (a
// re-run, a push it made on a later turn); a pass, or checks that never reported, only while it is building, so a
// green re-run doesn't wake an agent for nothing.
func (p *Project) evaluateChecks(sha string) {
	r := p.Store.BySHA(sha)
	if r == nil || r.State == store.Finished {
		return
	}
	// A head already reported is judged again while required checks hadn't reported on it: a deploy queued behind
	// an earlier build reports late, and the agent told it was missing hears when it lands.
	late := store.SameSHA(r.ChecksReported, sha)
	// With none missing, it is judged again only for checks run again or new since the report, and only while the
	// issue is building: one that has moved on isn't waiting on its checks.
	settled := late && len(r.ChecksMissing) == 0
	if settled && r.State != store.Building {
		return
	}
	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()
	result, err := p.Repo.Checks(ctx, sha)
	if err != nil {
		p.callFailed(err, "%s: couldn't read the checks on %s", p.ref(r.Key), sha[:min(7, len(sha))])
		return
	}
	if settled {
		if result.Any && !result.Complete {
			p.rerunning(r, sha)
			return
		}
		if !unseenCheck(r, result) {
			return
		}
	}
	headAt := time.Now()
	if r.HeadAt != nil {
		headAt = *r.HeadAt
	} else {
		p.Store.Update(r.Key, func(x *store.Record) {
			now := time.Now().UTC()
			x.HeadAt = &now
		})
	}
	// On a late look, the failures the agent was already told about aren't news: only a watched check failing is.
	failures := result.Failed
	if late {
		failures = slices.DeleteFunc(slices.Clone(failures), func(name string) bool { return !slices.Contains(r.ChecksMissing, name) })
	}
	if result.Any && !result.Complete || r.State != store.Building && len(failures) == 0 {
		return
	}
	if late && len(result.Missing(r.ChecksMissing)) > 0 {
		return
	}
	pr := headPR(r)
	var view core.PR
	if pr != 0 {
		if view, err = p.Repo.PR(ctx, pr); err != nil {
			p.callFailed(err, "%s: couldn't read PR #%d", p.ref(r.Key), pr)
			return
		}
	}
	required, err := p.requiredChecks(ctx, view)
	if err != nil {
		p.callFailed(err, "%s: couldn't read the checks PR #%d requires", p.ref(r.Key), pr)
		return
	}
	missing := result.Missing(required)
	if late && len(missing) > 0 {
		return
	}
	// A repo with no CI never reports anything, and a required check can be skipped (a deploy's "[skip …]"):
	// after a while, say so rather than wait, or count what never ran as a pass.
	waited := time.Since(headAt) > time.Duration(p.hub.settings().NoChecksMinutes)*time.Minute
	if len(result.Failed) == 0 && (!result.Any || len(missing) > 0) && !waited {
		return
	}
	none := !result.Any && len(missing) == 0
	// A PR that can't merge gets no workflows run: say that's why, rather than leave the agent to guess.
	conflicts := len(result.Failed) == 0 && (none || len(missing) > 0) && view.Mergeable == core.MergeConflicting
	stacked := 0
	if conflicts {
		stacked = p.stackedOn(ctx, r.Key, view)
	}
	sha = r.HeadSHA
	fresh := false
	p.Store.Update(r.Key, func(x *store.Record) {
		// Two looks can overlap (a turn ending, a webhook, the reconcile): only the first to get here reports.
		if x.ChecksReported != r.ChecksReported || !slices.Equal(x.ChecksSeen, r.ChecksSeen) || !slices.Equal(x.ChecksMissing, r.ChecksMissing) {
			return
		}
		if conflicts && stacked == 0 {
			// A conflict event still queued for these heads will say it: leave the checks for a later look. An
			// agent that has heard and is still building on the same head is told once more, as nothing else
			// would wake it.
			if slices.ContainsFunc(x.Queue, func(e core.Event) bool {
				return e.Type == core.EvConflict && e.PR == view.ID && e.SHA == view.HeadSHA && e.BaseSHA == view.BaseSHA
			}) {
				return
			}
			// This event says it; the conflict event would only repeat it. A conflict held for the PR it is built
			// on is left unmarked, to be reported once that PR has settled it if the PR's own commits still conflict.
			x.ConflictReported = fmt.Sprintf("%d %s %s", view.ID, view.HeadSHA, view.BaseSHA)
		}
		fresh = true
		x.ChecksReported = sha
		x.ChecksSeen = make([]string, 0, len(result.Runs))
		for _, run := range result.Runs {
			x.ChecksSeen = append(x.ChecksSeen, run.Name)
		}
		// Watched even beside a failure, since the agent is told it will hear. A conflict's checks start on a new head.
		x.ChecksMissing = nil
		if !conflicts {
			x.ChecksMissing = missing
		}
		if result.Preview != "" {
			x.Preview = result.Preview
		}
	})
	if !fresh {
		return
	}
	p.enqueue(r.Key, core.Event{Type: core.EvChecks, PR: pr, SHA: sha, Passed: len(result.Failed) == 0 && len(missing) == 0 && !conflicts, Failed: result.Failed, Missing: missing, Preview: result.Preview, None: none, Conflicts: conflicts, StackedOn: stacked, Base: view.Base, At: time.Now().UTC()})
}

// headPR is the PR the record's head belongs to: on a record from before that was kept, the open one, else the
// newest; 0 with none.
func headPR(r *store.Record) int {
	if r.HeadPR != 0 {
		return r.HeadPR
	}
	if id := openPR(r); id != 0 || len(r.PRs) == 0 {
		return id
	}
	return r.PRs[len(r.PRs)-1]
}

// rerunning watches a head whose checks were already reported again once they are under way afresh, so an agent
// that ran them again (agent checks rerun) and ended its turn building hears how they went.
func (p *Project) rerunning(r *store.Record, sha string) {
	p.Store.Update(r.Key, func(x *store.Record) {
		if store.SameSHA(x.ChecksReported, sha) && slices.Equal(x.ChecksSeen, r.ChecksSeen) {
			x.ChecksReported = ""
		}
	})
}

// unseenCheck reports whether the head has a check that wasn't there when its checks were last reported. A record
// from before the seen checks were kept has none to compare with, so nothing on it counts as new.
func unseenCheck(r *store.Record, c core.Checks) bool {
	return r.ChecksSeen != nil && slices.ContainsFunc(c.Runs, func(run core.CheckRun) bool { return !slices.Contains(r.ChecksSeen, run.Name) })
}

// requiredChecks are the checks the PR's base branch requires, when the code host has such a thing.
func (p *Project) requiredChecks(ctx context.Context, pr core.PR) ([]string, error) {
	rc, ok := p.Repo.(adapter.RequiredChecker)
	if !ok || pr.Base == "" {
		return nil, nil
	}
	return rc.RequiredChecks(ctx, pr.Base)
}

// refreshPRs learns an issue's PRs and the head of its open one. It reports whether the issue has an open PR, and
// ok is false when the PRs couldn't be read.
func (p *Project) refreshPRs(key string) (open, ok bool) {
	r := p.Store.Get(key)
	if r == nil {
		return false, false
	}
	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()
	found, err := p.Repo.PRsFor(ctx, p.BranchFor(key), p.Tracker.RefFor(key, true))
	if err != nil {
		p.callFailed(err, "%s: couldn't read its PRs", p.ref(key))
		return false, false
	}
	views := map[int]core.PR{}
	for _, pr := range found {
		if p.issueOfBranch(pr.Branch) == key || containsKey(p.Tracker.RefsIn(pr.Title+"\n"+pr.Body), key) {
			views[pr.ID] = pr
		}
	}
	settled := time.Now().Add(-settleAfter)
	for _, id := range r.PRs {
		if _, ok := views[id]; ok || r.PRSettled(id, settled) {
			continue
		}
		pr, err := p.Repo.PR(ctx, id)
		if err != nil {
			p.callFailed(err, "%s: couldn't read PR #%d", p.ref(key), id)
			continue
		}
		views[id] = pr
	}
	ids := make([]int, 0, len(views))
	for id := range views {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	var head *core.PR
	for _, id := range ids {
		if pr := views[id]; pr.State == core.PROpen {
			head = &pr
		}
	}
	// Write only when something changed: every write moves UpdatedAt, and a finished record whose UpdatedAt
	// keeps moving is never left out of the reconcile or pruned.
	changed := head != nil && (r.HeadSHA != head.HeadSHA || r.HeadPR != head.ID)
	for _, id := range ids {
		changed = changed || !r.HasPR(id)
	}
	if changed {
		p.Store.Update(key, func(x *store.Record) {
			for _, id := range ids {
				x.AddPR(id)
			}
			if head != nil {
				x.SetHead(head.ID, head.HeadSHA)
			}
		})
	}
	for _, id := range ids {
		if pr := views[id]; pr.State != core.PROpen {
			p.reportPRClosed(key, pr)
		}
	}
	return head != nil, true
}

func containsKey(keys []string, key string) bool {
	for _, k := range keys {
		if strings.EqualFold(k, key) {
			return true
		}
	}
	return false
}

// ---- reconcile ------------------------------------------------------------------------------------------

// reconcile runs the reconcile of the project's source, which covers the project.
func (p *Project) reconcile() { p.source().reconcile() }

// beginReconcile marks a reconcile going, false when the project is stopped.
func (p *Project) beginReconcile() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.reconciling || p.stopped {
		return false
	}
	p.reconciling = true
	return true
}

func (p *Project) endReconcile() {
	p.mu.Lock()
	p.reconciling = false
	p.mu.Unlock()
	p.hub.changed()
}

// reconcileHeld looks at an open issue the project holds: a finished one reopened since goes back to the agent.
func (p *Project) reconcileHeld(ctx context.Context, issue core.Issue) {
	r := p.Store.Get(issue.Key)
	if r == nil || r.State != store.Finished {
		return
	}
	at, err := p.Tracker.ReopenedAt(ctx, issue.Key)
	if err == nil && !at.IsZero() && at.After(r.UpdatedAt) {
		p.Store.Update(issue.Key, func(x *store.Record) { x.IssueClosedReported = false })
		p.enqueue(issue.Key, core.Event{Type: core.EvIssue, Action: "reopened", At: time.Now().UTC()})
	}
}

// maintain reads, for every issue the project holds, what the webhooks might have missed: PRs, comments, closes
// and checks. openKeys are the tracker's open issues; routed is how many of them are the project's, and before
// how many issues the project held before the reconcile claimed any.
func (p *Project) maintain(openKeys map[string]bool, routed, before int) {
	p.reconcileScheduled()
	recent := time.Now().Add(-3 * 24 * time.Hour)
	settled := time.Now().Add(-settleAfter)
	for _, r := range p.Store.All() {
		if _, held := heldIssue(r.Key); held {
			continue
		}
		if r.State == store.Finished && r.UpdatedAt.Before(recent) {
			continue
		}
		// Closed with all its PRs for over an hour: a webhook still brings a reopen or a late comment, and a
		// reopened issue is among the open ones again.
		if !openKeys[r.Key] && r.ClosedAt != nil && r.ClosedAt.Before(settled) {
			continue
		}
		p.maintainOne(r, openKeys)
	}
	p.mu.Lock()
	p.lastReconcile = time.Now()
	p.mu.Unlock()
	claimed := len(p.Store.All()) - before
	msg := fmt.Sprintf("reconciled: %d open issues, %d tracked", routed, len(p.Store.Active()))
	if claimed > 0 {
		msg += fmt.Sprintf(", %d claimed", claimed)
	}
	p.logf("%s", msg)
}

// maintainOne brings one held issue up to date: its PRs, its comments, its waits, whether it has closed. Each
// issue gets a time budget of its own, so the issues the loop reaches last (the most recently claimed) aren't
// left with whatever the ones before them didn't use, and one slow issue can't stop the rest being read.
func (p *Project) maintainOne(r *store.Record, openKeys map[string]bool) {
	ctx, cancel := ctxTimeout(issueTimeout)
	defer cancel()
	p.refreshPRs(r.Key)
	fresh := p.Store.Get(r.Key)
	if fresh == nil {
		return
	}
	if fresh.State == store.Scheduled && fresh.Turns == 0 && !openKeys[r.Key] && p.closed(ctx, r.Key) {
		p.Store.Remove(r.Key)
		p.logf("%s: closed before its scheduled start; forgotten", p.ref(r.Key))
		return
	}
	p.readComments(ctx, fresh)
	p.checkWaits(r.Key)
	if fresh.State != store.Finished && !fresh.IssueClosedReported && !openKeys[r.Key] && p.closed(ctx, r.Key) {
		p.Store.Update(r.Key, func(x *store.Record) { x.IssueClosedReported = true })
		p.enqueue(r.Key, core.Event{Type: core.EvIssue, Action: "closed", At: time.Now().UTC()})
	}
	if fresh.HeadSHA != "" {
		p.evaluateChecks(fresh.HeadSHA)
	}
	// A push to the base branch can leave the PR conflicting, and a webhook may have missed it.
	p.checkConflict(r.Key, "", conflictTries)
	p.markClosed(r.Key, openKeys[r.Key])
}

// markClosed notes when the issue was first found closed, by the tracker and with all its PRs, so the
// reconcile can stop reading it an hour on; open, or with a PR open, the note goes.
func (p *Project) markClosed(key string, open bool) {
	r := p.Store.Get(key)
	if r == nil {
		return
	}
	closed := !open && (r.State == store.Finished || r.IssueClosedReported) && r.PRsClosed()
	if closed == (r.ClosedAt != nil) {
		return
	}
	p.Store.Update(key, func(x *store.Record) {
		x.ClosedAt = nil
		if closed {
			now := time.Now().UTC()
			x.ClosedAt = &now
		}
	})
}

// closed confirms that an issue missing from the tracker's open issues is closed, not just outside the
// source's filter (moved back to a backlog state, out of the JQL). An issue that can't be read isn't.
func (p *Project) closed(ctx context.Context, key string) bool {
	issue, err := p.Tracker.Issue(ctx, key)
	if err != nil {
		p.callFailed(err, "%s: couldn't read it", p.ref(key))
		return false
	}
	return !issue.Open
}

// readComments ingests the comments on an issue and its PRs since the last one taken.
func (p *Project) readComments(ctx context.Context, r *store.Record) {
	comments, err := p.Tracker.Comments(ctx, r.Key, r.Since)
	if err != nil {
		p.callFailed(err, "%s: couldn't read its comments", p.ref(r.Key))
		return
	}
	settled := time.Now().Add(-settleAfter)
	for _, id := range r.PRs {
		if r.PRSettled(id, settled) {
			continue
		}
		more, err := p.Repo.PRComments(ctx, id, r.Since)
		if err != nil {
			p.callFailed(err, "%s: couldn't read the comments on PR #%d", p.ref(r.Key), id)
			continue
		}
		comments = append(comments, more...)
	}
	sort.SliceStable(comments, func(i, j int) bool { return comments[i].At.Before(comments[j].At) })
	// The agent's own comments don't move Since on, so every read sees the hold markers it has posted since the
	// last comment from anyone else. Only the latest says what the issue waits for now: replaying an older one
	// would put back a condition the agent has since dropped, and one already met would wake it again.
	latest := ""
	for _, c := range comments {
		if c.Kind == core.OnIssue && c.At.After(r.Since) {
			p.warnBadHold(r.Key, c.ID, c.Body)
			if _, ok := core.HoldIn(c.Body); ok {
				latest = c.ID
			}
		}
	}
	for _, c := range comments {
		if !c.At.After(r.Since) {
			continue
		}
		if c.Kind == core.OnIssue && c.ID == latest {
			p.noteHold(r.Key, c.ID, c.Body)
		}
		p.ingestOpt(r, c, false)
	}
	p.hub.schedule()
}

// ---- sweep ----------------------------------------------------------------------------------------------

// Corrections counts the correction notes waiting for the sweep.
func (p *Project) Corrections() int {
	entries, err := os.ReadDir(p.CorrectionsDir())
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".md") {
			n++
		}
	}
	return n
}

// runSweep folds the agents' correction notes into the project's rule files with an agent turn.
func (p *Project) runSweep() {
	if p.Spec.Sweep.Disabled {
		return
	}
	count := p.Corrections()
	if count == 0 {
		p.logf("sweep: no corrections to sweep")
		return
	}
	rules := p.Spec.Sweep.RuleFiles
	if len(rules) == 0 {
		rules = p.Agent.RulesFiles()
	}
	body := fmt.Sprintf("Corrections folder: %s\nRule files: %s", p.CorrectionsDir(), strings.Join(rules, ", "))
	if p.Spec.Sweep.Guide != "" {
		body += "\nGuide: " + p.Spec.Sweep.Guide
	}
	body += p.landing(p.Spec.Sweep.Land)
	p.runChore("sweep", &p.sweep, body, fmt.Sprintf("folding %d correction(s) into the rule files", count))
}

// Problems counts the problem notes waiting for the triage.
func (p *Project) Problems() int { return problems.Count(p.ProblemsDir()) }

// runTriage acts on the problems the agents reported with an agent turn: it fixes what is plainly wrong in the
// project's own files and reports, or files, the rest.
func (p *Project) runTriage() {
	if p.Spec.Triage.Disabled {
		return
	}
	count := p.Problems()
	if count == 0 {
		p.logf("triage: no problems to triage")
		return
	}
	body := fmt.Sprintf("Problems folder: %s\nTracker: %s\nCode: %s %s", p.ProblemsDir(), p.Tracker.Describe(), p.Repo.Describe(), p.Repo.WebURL())
	if p.Spec.Triage.OpenIssues {
		body += "\nCauses: open or update an issue for each"
		if up := p.hub.upstream(); up != nil && up != p {
			body += fmt.Sprintf("\nUpstream: open-supervisor is the project %s here, so open or update its issues with --upstream", up.Name)
		}
	} else {
		body += "\nCauses: write them to the report"
	}
	body += "\nReport: " + p.TriageReport()
	body += p.landing(p.Spec.Triage.Land)
	p.runChore("triage", &p.triage, body, fmt.Sprintf("triaging %d problem(s)", count))
}

// withExtra adds a project's additions to a playbook (see playbooks.Project) to a turn's message.
func withExtra(body, extra string) string {
	if extra == "" {
		return body
	}
	add := "## This project's additions to the playbook\n\nFollow these as well as the playbook. They add to its steps and never replace them.\n\n" + extra
	if body == "" {
		return add
	}
	return body + "\n\n" + add
}

// landing are the lines of a chore's message that say where its commit goes: the main branch, the remote, and
// whether to push it or open a PR.
func (p *Project) landing(land string) string {
	out := ""
	if p.base != "" {
		out += "\nMain branch: " + p.base
	}
	out += "\nRemote: " + p.git.RemoteName()
	if land == config.LandPR {
		return out + "\nLand: open a PR"
	}
	return out + "\nLand: push to the main branch"
}

// runChore runs one of the project's daily maintenance turns (the sweep, the triage) in the main checkout and
// logs the last line of its report. slot holds the turn while it runs.
func (p *Project) runChore(name string, slot *adapter.Turn, body, doing string) {
	p.mu.Lock()
	if *slot != nil || p.stopped {
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()
	p.logf("%s: %s", name, doing)
	turn, err := p.Agent.Start(context.Background(), adapter.TurnSpec{
		Cwd:      p.Root,
		Env:      p.hub.sessionEnv(p, ""),
		Dir:      filepath.Join(p.StateDir, "turns", name),
		Playbook: name,
		Body:     withExtra(body, playbooks.Project(p.Root, name)),
		DryRun:   p.hub.settings().DryRun,
	})
	if err != nil {
		p.logf("%s: couldn't start: %s", name, logx.ErrText(err))
		return
	}
	p.mu.Lock()
	*slot = turn
	p.mu.Unlock()
	p.hub.changed()
	<-turn.Done()
	o := turn.Outcome()
	p.mu.Lock()
	*slot = nil
	p.mu.Unlock()
	if o.OK {
		last := strings.TrimSpace(o.Text)
		if i := strings.LastIndex(last, "\n"); i >= 0 {
			last = last[i+1:]
		}
		if last == "" {
			last = "done"
		}
		p.logf("%s: %s", name, last)
	} else {
		p.logf("%s: failed: %s", name, o.Error)
	}
	p.hub.changed()
}

// ---- attaching ------------------------------------------------------------------------------------------

// Attach marks an issue as in the owner's hands; events queue until Detach.
func (p *Project) Attach(key string) *store.Record {
	r := p.Store.Get(key)
	if r == nil || r.State == store.Running || r.State == store.Manual {
		return nil
	}
	r = p.Store.Update(key, func(x *store.Record) {
		x.PreviousState = x.State
		x.State = store.Manual
	})
	p.logf("%s: attached", p.ref(key))
	return r
}

// Detach hands the issue back to the supervisor.
func (p *Project) Detach(key string) {
	p.Store.Update(key, func(x *store.Record) {
		if x.State == store.Manual {
			x.State = x.PreviousState
			if x.State == "" {
				x.State = store.Review
			}
		}
		x.PreviousState = ""
		// What the owner did in the session isn't in the handoff, so the next turn resumes it.
		x.Handoff = ""
	})
	p.logf("%s: detached", p.ref(key))
	p.hub.schedule()
}

// AttachCommand is the interactive session for the issue, with the session's environment.
func (p *Project) AttachCommand(key string) (*exec.Cmd, error) {
	r := p.Store.Get(key)
	if r == nil {
		return nil, fmt.Errorf("%s isn't tracked", key)
	}
	return p.Agent.AttachCommand(adapter.AttachSpec{Cwd: p.Root, Env: p.hub.sessionEnv(p, key), Session: r.Session})
}

// ---- reading, for the TUI -------------------------------------------------------------------------------

// Transcript is the issue's session as entries, when the agent can show it.
func (p *Project) Transcript(key string) []core.Entry {
	r := p.Store.Get(key)
	t, ok := p.Agent.(adapter.Transcripts)
	if r == nil || !ok {
		return nil
	}
	return t.Transcript(p.Root, r.Session)
}

// Activity is what the issue's agent is doing now, when the agent can say.
func (p *Project) Activity(key string) *core.Activity {
	r := p.Store.Get(key)
	t, ok := p.Agent.(adapter.Transcripts)
	if r == nil || !ok {
		return nil
	}
	return t.Activity(p.Root, r.Session)
}

// TranscriptPath is where the issue's session transcript is, when the agent keeps one.
func (p *Project) TranscriptPath(key string) string {
	r := p.Store.Get(key)
	t, ok := p.Agent.(adapter.Transcripts)
	if r == nil || !ok {
		return ""
	}
	return t.TranscriptPath(p.Root, r.Session)
}

// IssueURL is the issue's page on the tracker.
func (p *Project) IssueURL(key string) string {
	t, k := p.trackerFor(key)
	return t.IssueURL(k)
}

// Ref is how the issue is written: #12, PROJ-12.
func (p *Project) Ref(key string) string { return p.ref(key) }
