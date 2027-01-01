package engine

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Oddsworth/open-supervisor/internal/adapter"
	"github.com/Oddsworth/open-supervisor/internal/config"
	"github.com/Oddsworth/open-supervisor/internal/core"
	"github.com/Oddsworth/open-supervisor/internal/playbooks"
	"github.com/Oddsworth/open-supervisor/internal/store"
	"github.com/Oddsworth/open-supervisor/internal/worktree"
)

// ---- fakes ------------------------------------------------------------------------------------------------

type fakeHost struct {
	mu       sync.Mutex
	issues   map[string]*core.Issue
	comments map[string][]core.Comment
	prs      map[int]core.PR
	checks   map[string]core.Checks
	required []string
	labelOps []string
	reads    int
	// commentReads and prCommentReads count the comment reads on each issue and PR.
	commentReads   map[string]int
	prCommentReads map[int]int
	// stall holds the issues whose comment reads hang until the caller gives up.
	stall  map[string]bool
	posted []string
	// postedTo and marks are, for each comment posted, the issue it went on and the mark it carried.
	postedTo []string
	marks    []core.AgentMark
	// opened are the issues OpenIssue opened.
	opened []string
	// web is where its issues' pages are, https://fake when empty.
	web string
}

func newHost() *fakeHost {
	return &fakeHost{issues: map[string]*core.Issue{}, comments: map[string][]core.Comment{}, prs: map[int]core.PR{}, checks: map[string]core.Checks{}}
}

func (h *fakeHost) Check(context.Context) (string, error)    { return "fake", nil }
func (h *fakeHost) DetectRepo(string) (adapter.Values, bool) { return nil, false }
func (h *fakeHost) Repo(adapter.Values, adapter.ProjectInfo) (adapter.Repo, error) {
	return h, nil
}
func (h *fakeHost) Tracker(adapter.Values, adapter.ProjectInfo) (adapter.Tracker, error) {
	return h, nil
}
func (h *fakeHost) Describe() string { return "fake" }
func (h *fakeHost) Candidates(context.Context) ([]core.Issue, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads++
	var out []core.Issue
	for _, i := range h.issues {
		if i.Open {
			out = append(out, *i)
		}
	}
	return out, nil
}
func (h *fakeHost) Issue(_ context.Context, key string) (core.Issue, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if i := h.issues[key]; i != nil {
		return *i, nil
	}
	return core.Issue{}, fmt.Errorf("no issue %s", key)
}
func (h *fakeHost) Comments(ctx context.Context, key string, since time.Time) ([]core.Comment, error) {
	h.mu.Lock()
	stall := h.stall[key]
	if h.commentReads == nil {
		h.commentReads = map[string]int{}
	}
	h.commentReads[key]++
	h.mu.Unlock()
	if stall {
		<-ctx.Done()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []core.Comment
	for _, c := range h.comments[key] {
		if c.At.After(since) {
			out = append(out, c)
		}
	}
	return out, nil
}
func (h *fakeHost) ReopenedAt(context.Context, string) (time.Time, error) { return time.Time{}, nil }
func (h *fakeHost) EditLabels(_ context.Context, key string, add, remove []string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	i := h.issues[key]
	for _, a := range add {
		h.labelOps = append(h.labelOps, "+"+a)
		if i != nil && !i.HasLabel(a) {
			i.Labels = append(i.Labels, a)
		}
	}
	for _, r := range remove {
		h.labelOps = append(h.labelOps, "-"+r)
		if i != nil {
			var keep []string
			for _, l := range i.Labels {
				if l != r {
					keep = append(keep, l)
				}
			}
			i.Labels = keep
		}
	}
	return nil
}
func (h *fakeHost) hasLabel(key, label string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.issues[key] != nil && h.issues[key].HasLabel(label)
}
func (h *fakeHost) EnsureLabels(context.Context, []adapter.Label) error { return nil }
func (h *fakeHost) Comment(_ context.Context, key, body string, mark core.AgentMark) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.posted = append(h.posted, body)
	h.postedTo = append(h.postedTo, key)
	h.marks = append(h.marks, mark)
	return fmt.Sprintf("https://fake/issues/%s#issuecomment-%d", key, len(h.posted)), nil
}
func (h *fakeHost) comments_() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.posted...)
}
func (h *fakeHost) IssueURL(key string) string {
	if h.web != "" {
		return h.web + "/issues/" + key
	}
	return "https://fake/issues/" + key
}
func (h *fakeHost) RefsIn(text string) []string {
	var out []string
	for _, f := range strings.Fields(text) {
		if strings.HasPrefix(f, "#") {
			out = append(out, f[1:])
		}
	}
	return out
}
func (h *fakeHost) RefFor(key string, closes bool) string {
	if !closes {
		return "Refs #" + key
	}
	return "Closes #" + key
}
func (h *fakeHost) HoldMarker(hold core.Hold) string {
	return "<!-- " + hold.Spec() + " -->"
}
func (h *fakeHost) OpenIssue(_ context.Context, title, body string, labels []string) (core.Issue, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	key := strconv.Itoa(500 + len(h.issues))
	i := &core.Issue{Key: key, Title: title, Body: body, Labels: labels, Open: true, URL: "https://fake/issues/" + key}
	h.issues[key] = i
	h.opened = append(h.opened, key)
	return *i, nil
}
func (h *fakeHost) CloseIssue(_ context.Context, key string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if i := h.issues[key]; i != nil {
		i.Open = false
	}
	return nil
}
func (h *fakeHost) openedKeys() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.opened...)
}
func (h *fakeHost) WebURL() string                                { return "https://fake" }
func (h *fakeHost) DefaultBranch(context.Context) (string, error) { return "main", nil }
func (h *fakeHost) PRsFor(_ context.Context, branch, ref string) ([]core.PR, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []core.PR
	for _, pr := range h.prs {
		if pr.Branch == branch || strings.Contains(pr.Body, ref) {
			out = append(out, pr)
		}
	}
	return out, nil
}
func (h *fakeHost) PR(_ context.Context, id int) (core.PR, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.prs[id], nil
}
func (h *fakeHost) PRComments(_ context.Context, id int, _ time.Time) ([]core.Comment, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.prCommentReads == nil {
		h.prCommentReads = map[int]int{}
	}
	h.prCommentReads[id]++
	return nil, nil
}
func (h *fakeHost) Checks(_ context.Context, sha string) (core.Checks, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.checks[sha], nil
}
func (h *fakeHost) RequiredChecks(context.Context, string) ([]string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.required, nil
}
func (h *fakeHost) CreatePR(context.Context, adapter.PRRequest) (core.PR, error) {
	return core.PR{}, nil
}
func (h *fakeHost) EditPR(context.Context, int, string, string) (core.PR, error) {
	return core.PR{}, nil
}
func (h *fakeHost) CommentPR(context.Context, int, string, core.AgentMark) (string, error) {
	return "", nil
}
func (h *fakeHost) ReplyInline(context.Context, int, string, string, core.AgentMark) (string, error) {
	return "", nil
}

// fakeAgent runs each turn by calling script with the spec; the turn ends when script returns.
type fakeAgent struct {
	mu     sync.Mutex
	specs  []adapter.TurnSpec
	script func(spec adapter.TurnSpec, t *fakeTurn) core.Outcome
}

func (a *fakeAgent) Check(context.Context) (string, error)            { return "fake agent", nil }
func (a *fakeAgent) Prepare(context.Context, map[string]string) error { return nil }
func (a *fakeAgent) NewSession() string                               { return fmt.Sprintf("s-%d", time.Now().UnixNano()) }
func (a *fakeAgent) SessionExists(cwd, session string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, s := range a.specs {
		if s.Session == session {
			return true
		}
	}
	return false
}
func (a *fakeAgent) RulesFiles() []string                                { return []string{"AGENTS.md"} }
func (a *fakeAgent) AttachCommand(adapter.AttachSpec) (*exec.Cmd, error) { return nil, nil }
func (a *fakeAgent) Adopt(h adapter.TurnHandle, structured bool) adapter.Turn {
	t := &fakeTurn{done: make(chan struct{})}
	t.finish(core.Outcome{Error: "adopted"})
	return t
}
func (a *fakeAgent) Start(_ context.Context, spec adapter.TurnSpec) (adapter.Turn, error) {
	a.mu.Lock()
	a.specs = append(a.specs, spec)
	a.mu.Unlock()
	t := &fakeTurn{done: make(chan struct{}), started: time.Now()}
	go func() { t.finish(a.script(spec, t)) }()
	return t, nil
}
func (a *fakeAgent) turns() []adapter.TurnSpec {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]adapter.TurnSpec(nil), a.specs...)
}

type fakeTurn struct {
	mu      sync.Mutex
	done    chan struct{}
	outcome core.Outcome
	started time.Time
	got     []string
	closed  bool
}

func (t *fakeTurn) Handle() adapter.TurnHandle {
	return adapter.TurnHandle{PID: 1, StartedAt: t.started}
}
func (t *fakeTurn) Send(text string, taken func(bool)) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return false
	}
	t.got = append(t.got, text)
	go taken(true)
	return true
}
func (t *fakeTurn) Kill()                 { t.finish(core.Outcome{Error: "killed"}) }
func (t *fakeTurn) Done() <-chan struct{} { return t.done }
func (t *fakeTurn) Outcome() core.Outcome { t.mu.Lock(); defer t.mu.Unlock(); return t.outcome }
func (t *fakeTurn) received() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.got...)
}
func (t *fakeTurn) finish(o core.Outcome) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.closed = true
	t.outcome = o
	close(t.done)
}

var (
	registerOnce sync.Once
	host         *fakeHost
	agent        *fakeAgent
)

func setup(t *testing.T, script func(spec adapter.TurnSpec, t *fakeTurn) core.Outcome, tweak ...func(*config.Settings)) (*Supervisor, *Project) {
	t.Helper()
	registerOnce.Do(func() {
		adapter.Register(adapter.Spec{Type: "fake-host", Title: "Fake host", Roles: []adapter.Role{adapter.RoleRepo, adapter.RoleTracker},
			New: func(adapter.Values, adapter.Env) (adapter.Connection, error) { return host, nil }})
		adapter.Register(adapter.Spec{Type: "fake-agent", Title: "Fake agent", Roles: []adapter.Role{adapter.RoleAgent},
			New: func(adapter.Values, adapter.Env) (adapter.Connection, error) { return agent, nil }})
	})
	host = newHost()
	agent = &fakeAgent{script: script}
	dir := t.TempDir()
	t.Setenv("OPEN_SUPERVISOR_STATE", filepath.Join(dir, "state"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	root := filepath.Join(dir, "repo")
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	cfg := config.New(filepath.Join(dir, "config.yaml"))
	cfg.Settings.Agent = "agent"
	cfg.Settings.Port = 0
	cfg.Settings.ChecksDebounceSeconds = 0
	// No disk floor, so a test doesn't hold its issues because the machine running it is short of space.
	cfg.Settings.Host.Disk = 100
	cfg.Connections["agent"] = &config.Connection{Type: "fake-agent", Values: adapter.Values{}}
	cfg.Connections["host"] = &config.Connection{Type: "fake-host", Values: adapter.Values{}}
	cfg.Projects = []*config.Project{{Name: "demo", Root: root, Repo: &config.Binding{Connection: "host", Values: adapter.Values{}}, Tracker: &config.Binding{Connection: "host", Values: adapter.Values{}}}}
	for _, f := range tweak {
		f(&cfg.Settings)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg, Options{NoTunnel: true})
	if err != nil {
		t.Fatal(err)
	}
	p := s.Projects()[0]
	for _, p := range s.Projects() {
		p.start()
	}
	t.Cleanup(func() {
		for _, p := range s.Projects() {
			p.stop()
		}
		time.Sleep(100 * time.Millisecond) // let settling goroutines write their last
	})
	return s, p
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func state(p *Project, key string) store.State {
	if r := p.Store.Get(key); r != nil {
		return r.State
	}
	return ""
}

func review(summary string) core.Outcome {
	return core.Outcome{OK: true, Status: &core.Status{State: core.Review, Summary: summary}}
}

// ---- tests ------------------------------------------------------------------------------------------------

func TestClaimRunAndLabel(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("did it") })
	host.issues["1"] = &core.Issue{Key: "1", Title: "First", Open: true}
	host.issues["2"] = &core.Issue{Key: "2", Title: "Backlog", Open: true, Labels: []string{"backlog"}}
	host.issues["3"] = &core.Issue{Key: "3", Title: "Someone else's", Open: true, Labels: []string{"agent-in-progress"}}
	p.reconcile()
	waitFor(t, "issue 1 in review", func() bool { return state(p, "1") == store.Review && host.hasLabel("1", "ready-for-review") })
	if p.Store.Get("2") != nil || p.Store.Get("3") != nil {
		t.Fatal("claimed a skipped issue")
	}
	if !host.hasLabel("1", "agent-in-progress") || !host.hasLabel("1", "ready-for-review") {
		t.Fatalf("labels: %v", host.labelOps)
	}
	specs := agent.turns()
	if len(specs) != 1 || specs[0].Playbook != "work-issue" || specs[0].Args != "1" || !specs[0].Structured {
		t.Fatalf("turn specs: %+v", specs)
	}
	env := strings.Join(specs[0].Env, "\n")
	for _, want := range []string{"OPEN_SUPERVISOR_PROJECT=demo", "OPEN_SUPERVISOR_ISSUE=1", "OPEN_SUPERVISOR_BRANCH=agent/issue-1"} {
		if !strings.Contains(env, want) {
			t.Fatalf("session env lacks %s", want)
		}
	}
}

// A slow comment read on one issue mustn't use up the time the issues after it have, so their comments are
// still read in the same reconcile.
func TestSlowIssueDoesNotStarveTheOthersComments(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	defer func(r, i time.Duration) { reconcileTimeout, issueTimeout = r, i }(reconcileTimeout, issueTimeout)
	host.issues["1"] = &core.Issue{Key: "1", Title: "One", Open: true}
	p.reconcile()
	waitFor(t, "issue 1's turn", func() bool { return state(p, "1") == store.Review })
	// Issue 1's turn may still be settling its labels on the host.
	host.mu.Lock()
	host.issues["2"] = &core.Issue{Key: "2", Title: "Two", Open: true}
	host.mu.Unlock()
	p.reconcile()
	waitFor(t, "issue 2's turn", func() bool { return state(p, "2") == store.Review })
	time.Sleep(50 * time.Millisecond) // let the turns finish settling

	reconcileTimeout, issueTimeout = 100*time.Millisecond, 300*time.Millisecond
	host.mu.Lock()
	host.stall = map[string]bool{"1": true}
	host.comments["2"] = []core.Comment{{ID: "c1", Kind: core.OnIssue, Author: "owner", Body: "one more thing", At: time.Now().UTC().Add(time.Second)}}
	host.mu.Unlock()
	p.reconcile()
	waitFor(t, "issue 2's comment turn", func() bool { return len(agent.turns()) == 3 })
	if body := agent.turns()[2].Body; agent.turns()[2].Args != "2 events" || !strings.Contains(body, "one more thing") {
		t.Fatalf("third turn %q:\n%s", agent.turns()[2].Args, body)
	}
}

// The reconcile reads open issues and PRs, and closed ones for an hour after they close, not every one the
// project ever held: those reads are what spends the code host's rate limit.
func TestReconcileLeavesWhatClosedOverAnHourAgo(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	host.issues["7"] = &core.Issue{Key: "7", Title: "Seven", Open: true}
	host.issues["8"] = &core.Issue{Key: "8", Title: "Eight", Open: true}
	host.mu.Lock()
	host.prs[70] = core.PR{ID: 70, State: core.PRMerged, Branch: "agent/issue-7"}
	host.prs[80] = core.PR{ID: 80, State: core.PRClosed, Branch: "agent/issue-8"}
	host.prs[81] = core.PR{ID: 81, State: core.PROpen, Branch: "agent/issue-8", HeadSHA: "h81"}
	host.mu.Unlock()
	p.reconcile()
	waitFor(t, "both turns", func() bool { return state(p, "7") == store.Review && state(p, "8") == store.Review })
	host.mu.Lock()
	host.issues["7"].Open = false
	host.mu.Unlock()
	p.reconcile()
	waitFor(t, "issue 7 noted closed", func() bool { r := p.Store.Get("7"); return r != nil && r.ClosedAt != nil })
	waitFor(t, "the turns to end", func() bool {
		r := p.Store.Get("7")
		return p.RunningCount() == 0 && len(r.Queue) == 0 && len(p.Store.Get("8").Queue) == 0
	})
	time.Sleep(50 * time.Millisecond) // let the turns finish settling

	// Within the hour, both are still read.
	reads := func() (int, int, int) {
		host.mu.Lock()
		defer host.mu.Unlock()
		n7, n70, n80 := host.commentReads["7"], host.prCommentReads[70], host.prCommentReads[80]
		host.commentReads, host.prCommentReads = nil, nil
		return n7, n70, n80
	}
	reads()
	updated := p.Store.Get("7").UpdatedAt
	p.reconcile()
	if n7, n70, n80 := reads(); n7 != 1 || n70 != 1 || n80 != 1 {
		t.Fatalf("within the hour: %d reads of issue 7, %d of PR 70, %d of PR 80", n7, n70, n80)
	}
	// A reconcile that finds nothing new doesn't touch the record: a finished one ages out of it, and the
	// store's prune, by when it was last updated.
	if at := p.Store.Get("7").UpdatedAt; !at.Equal(updated) {
		t.Fatalf("a quiet reconcile moved UpdatedAt from %s to %s", updated, at)
	}

	// An hour on, the closed issue and the closed PRs are left alone; the open issue and its open PR aren't.
	ago := time.Now().UTC().Add(-2 * time.Hour)
	for _, key := range []string{"7", "8"} {
		p.Store.Update(key, func(x *store.Record) {
			if x.ClosedAt != nil {
				x.ClosedAt = &ago
			}
			for id := range x.PRClosedAt {
				x.PRClosedAt[id] = ago
			}
		})
	}
	p.reconcile()
	host.mu.Lock()
	n8, n81 := host.commentReads["8"], host.prCommentReads[81]
	host.mu.Unlock()
	n7, n70, n80 := reads()
	if n7 != 0 || n70 != 0 || n80 != 0 {
		t.Fatalf("an hour on: %d reads of issue 7, %d of PR 70, %d of PR 80", n7, n70, n80)
	}
	if n8 != 1 || n81 != 1 {
		t.Fatalf("open issue 8 read %d times, its open PR 81 %d", n8, n81)
	}

	// Reopened, the issue is among the open ones again and is read.
	host.mu.Lock()
	host.issues["7"].Open = true
	host.mu.Unlock()
	p.reconcile()
	if n7, _, _ := reads(); n7 != 1 {
		t.Fatalf("reopened issue 7 read %d times", n7)
	}
	if r := p.Store.Get("7"); r.ClosedAt != nil {
		t.Fatal("a reopened issue kept its closed time")
	}
}

func TestCommentsBecomeTheNextTurnsEvents(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	host.issues["5"] = &core.Issue{Key: "5", Title: "Five", Open: true}
	p.reconcile()
	waitFor(t, "first turn", func() bool { return state(p, "5") == store.Review })
	time.Sleep(50 * time.Millisecond) // let the first turn finish settling
	now := time.Now().UTC().Add(time.Second)
	host.mu.Lock()
	host.comments["5"] = []core.Comment{
		{ID: "c1", Kind: core.OnIssue, Author: "owner", Body: "please change the colour", At: now},
		{ID: "c2", Kind: core.OnIssue, Author: "me", Body: "my own note", At: now, Agent: &core.AgentMark{From: "5"}},
		{ID: "c3", Kind: core.OnIssue, Author: "ci", Body: "beep", At: now, Bot: true},
		// Agents post as the bot app when there is one, so another agent's comment is a bot's too.
		{ID: "c4", Kind: core.OnIssue, Author: "agent-app[bot]", Body: "I'm doing the header", At: now, Bot: true, Agent: &core.AgentMark{From: "9"}},
		// A reviewer app's review and inline comments count; so does any comment from a bot the repo lists.
		{ID: "review-c5", Kind: core.OnReview, Author: "reviewer[bot]", Body: "P1: nil map", At: now, Bot: true, ReviewState: "CHANGES_REQUESTED"},
		{ID: "c6", Kind: core.OnInline, Author: "reviewer[bot]", Body: "this panics", At: now, Bot: true, Path: "a.go", Line: 3},
		{ID: "c7", Kind: core.OnIssue, Author: "Triage[bot]", Body: "needs a repro", At: now, Bot: true},
	}
	host.mu.Unlock()
	if err := os.WriteFile(filepath.Join(p.Root, RepoFile), []byte("bots: [triage]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.reconcile()
	waitFor(t, "second turn", func() bool { return len(agent.turns()) == 2 && state(p, "5") == store.Review })
	body := agent.turns()[1].Body
	if agent.turns()[1].Args != "5 events" || !strings.Contains(body, "please change the colour") || !strings.Contains(body, "I'm doing the header") ||
		!strings.Contains(body, "P1: nil map") || !strings.Contains(body, "this panics") || !strings.Contains(body, "needs a repro") {
		t.Fatalf("second turn body:\n%s", body)
	}
	if strings.Contains(body, "my own note") || strings.Contains(body, "beep") {
		t.Fatalf("handed back an agent's own or a bot's comment:\n%s", body)
	}
	// Reading the same comments again hands nothing over.
	p.reconcile()
	time.Sleep(100 * time.Millisecond)
	if n := len(agent.turns()); n != 2 {
		t.Fatalf("%d turns after a quiet reconcile", n)
	}
}

func TestAgentCommentWaitsForTheNextTurn(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	host.issues["5"] = &core.Issue{Key: "5", Title: "Five", Open: true}
	p.reconcile()
	waitFor(t, "first turn", func() bool { return state(p, "5") == store.Review })
	time.Sleep(50 * time.Millisecond) // let the first turn finish settling
	// Another agent's comment, direct or shared, is queued on the sleeping issue but starts no turn.
	p.ingest(p.Store.Get("5"), core.Comment{ID: "c1", Kind: core.OnIssue, Author: "agent-app[bot]", Bot: true,
		Body: "I'm doing the header", At: time.Now().UTC(), Agent: &core.AgentMark{From: "9"}})
	time.Sleep(100 * time.Millisecond)
	if n := len(agent.turns()); n != 1 || len(p.Store.Get("5").Queue) != 1 || len(p.candidates()) != 0 {
		t.Fatalf("an agent's comment started a turn: %d turns, %d queued", n, len(p.Store.Get("5").Queue))
	}
	// It arrives with the next turn something else starts.
	p.Message("5", "carry on")
	waitFor(t, "second turn", func() bool { return len(agent.turns()) == 2 && state(p, "5") == store.Review })
	if body := agent.turns()[1].Body; !strings.Contains(body, "I'm doing the header") || !strings.Contains(body, "carry on") {
		t.Fatalf("second turn body:\n%s", body)
	}
}

func TestAgentCommentIsNotSentToTheRunningTurn(t *testing.T) {
	release := make(chan struct{})
	running := make(chan *fakeTurn, 1)
	_, p := setup(t, func(spec adapter.TurnSpec, ft *fakeTurn) core.Outcome {
		running <- ft
		<-release
		return review("ok")
	})
	host.issues["7"] = &core.Issue{Key: "7", Title: "Seven", Open: true}
	p.reconcile()
	ft := <-running
	waitFor(t, "running", func() bool { return state(p, "7") == store.Running && p.Running("7") != nil })
	p.ingest(p.Store.Get("7"), core.Comment{ID: "c1", Kind: core.OnIssue, Author: "agent-app[bot]", Bot: true,
		Body: "Shared from #3", At: time.Now().UTC(), Agent: &core.AgentMark{From: "3"}})
	close(release)
	waitFor(t, "review", func() bool { return state(p, "7") == store.Review })
	time.Sleep(100 * time.Millisecond)
	if got := ft.received(); len(got) != 0 {
		t.Fatalf("sent to the running turn: %q", got)
	}
	// Still queued for the next turn, which it doesn't start by itself.
	if n, q := len(agent.turns()), len(p.Store.Get("7").Queue); n != 1 || q != 1 {
		t.Fatalf("%d turns, %d queued", n, q)
	}
}

func TestStatusLabelComesOffWhileATurnRuns(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	n := 0
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
		mu.Lock()
		n++
		first := n == 1
		mu.Unlock()
		if !first {
			<-release
		}
		return review("ok")
	})
	host.issues["8"] = &core.Issue{Key: "8", Title: "Eight", Open: true}
	p.reconcile()
	waitFor(t, "first turn in review", func() bool { return state(p, "8") == store.Review && host.hasLabel("8", "ready-for-review") })
	time.Sleep(50 * time.Millisecond) // let the first turn finish settling
	host.comments["8"] = []core.Comment{{ID: "c1", Kind: core.OnIssue, Author: "owner", Body: "one more thing", At: time.Now().UTC().Add(time.Second)}}
	p.reconcile()
	waitFor(t, "label off while the second turn runs", func() bool {
		return state(p, "8") == store.Running && !host.hasLabel("8", "ready-for-review")
	})
	if !host.hasLabel("8", "agent-in-progress") {
		t.Fatalf("labels: %v", host.labelOps)
	}
	close(release)
	waitFor(t, "back in review", func() bool { return state(p, "8") == store.Review && host.hasLabel("8", "ready-for-review") })
}

func TestInterjectionReachesTheRunningTurn(t *testing.T) {
	release := make(chan struct{})
	running := make(chan *fakeTurn, 1)
	_, p := setup(t, func(spec adapter.TurnSpec, ft *fakeTurn) core.Outcome {
		running <- ft
		<-release
		return review("ok")
	})
	host.issues["7"] = &core.Issue{Key: "7", Title: "Seven", Open: true}
	p.reconcile()
	ft := <-running
	waitFor(t, "running", func() bool { return state(p, "7") == store.Running && p.Running("7") != nil })
	p.Message("7", "use the blue one")
	waitFor(t, "taken in", func() bool {
		got := ft.received()
		return len(got) == 1 && strings.Contains(got[0], "use the blue one")
	})
	waitFor(t, "dequeued", func() bool { r := p.Store.Get("7"); return r != nil && len(r.Queue) == 0 })
	close(release)
	waitFor(t, "review", func() bool { return state(p, "7") == store.Review })
	time.Sleep(50 * time.Millisecond)
	if n := len(agent.turns()); n != 1 {
		t.Fatalf("an interjected message started another turn (%d turns)", n)
	}
}

func TestFailedTurnRetriesLater(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return core.Outcome{Error: "boom"} })
	host.issues["8"] = &core.Issue{Key: "8", Title: "Eight", Open: true}
	p.reconcile()
	waitFor(t, "failed", func() bool { return state(p, "8") == store.Failed })
	r := p.Store.Get("8")
	if r.Attempts != 1 || r.RetryAfter == nil || r.RetryAfter.Before(time.Now().Add(4*time.Minute)) {
		t.Fatalf("retry: attempts %d after %v", r.Attempts, r.RetryAfter)
	}
	if len(p.candidates()) != 0 {
		t.Fatal("a failed turn is runnable before its retry time")
	}
	p.RunNow("8")
	waitFor(t, "rerun", func() bool { return len(agent.turns()) == 2 })
}

func TestUsageLimitHoldsTurnsUntilItLifts(t *testing.T) {
	resets := time.Now().Add(time.Hour).UTC()
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
		return core.Outcome{Error: "You've hit your session limit", Limited: true, ResetsAt: &resets}
	})
	host.issues["8"] = &core.Issue{Key: "8", Title: "Eight", Open: true}
	p.reconcile()
	waitFor(t, "failed", func() bool { return state(p, "8") == store.Failed })
	r := p.Store.Get("8")
	if r.Attempts != 0 || r.RetryAfter == nil || !r.RetryAfter.Equal(resets.Add(limitGrace)) {
		t.Fatalf("retry: attempts %d after %v, want none after %v", r.Attempts, r.RetryAfter, resets.Add(limitGrace))
	}
	host.issues["9"] = &core.Issue{Key: "9", Title: "Nine", Open: true}
	p.reconcile()
	time.Sleep(100 * time.Millisecond)
	if n := len(agent.turns()); n != 1 {
		t.Fatalf("a turn started while the agent was at its limit (%d turns)", n)
	}
	p.RunNow("8")
	waitFor(t, "rerun once the owner asks", func() bool { return len(agent.turns()) >= 2 })
}

func TestScheduledIssueWaitsForItsTime(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	at := time.Now().Add(time.Hour).UTC().Truncate(time.Minute)
	host.issues["9"] = &core.Issue{Key: "9", Title: "Later", Open: true, Labels: []string{"scheduled"}, Body: "do it then\n<!-- runAt: " + at.Format(time.RFC3339) + " -->"}
	p.reconcile()
	waitFor(t, "scheduled", func() bool { return state(p, "9") == store.Scheduled })
	if len(agent.turns()) != 0 {
		t.Fatal("ran a scheduled issue early")
	}
	// The time comes.
	host.mu.Lock()
	host.issues["9"].Body = "do it now\n[runAt: 2020-01-01T00:00Z]"
	host.mu.Unlock()
	p.Store.Update("9", func(r *store.Record) { past := time.Now().Add(-time.Minute); r.RunAt = &past })
	p.wakeDue()
	waitFor(t, "ran", func() bool { return state(p, "9") == store.Review })
	if !strings.Contains(agent.turns()[0].Body, "scheduled to start") {
		t.Fatalf("first turn lacks the scheduled note:\n%s", agent.turns()[0].Body)
	}
	if host.hasLabel("9", "scheduled") || !host.hasLabel("9", "agent-in-progress") {
		t.Fatalf("labels after waking: %v", host.labelOps)
	}
}

func TestHoldInAnUnlabelledBodyIsKept(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	at := time.Now().Add(time.Hour).UTC().Truncate(time.Minute)
	host.issues["19"] = &core.Issue{Key: "19", Title: "Later", Open: true, Body: "do it then\n\n<!-- runAt: " + at.Format("2006-01-02T15:04Z") + " -->"}
	p.reconcile()
	waitFor(t, "scheduled", func() bool { return state(p, "19") == store.Scheduled })
	if len(agent.turns()) != 0 {
		t.Fatal("ran an issue held by a marker in its body")
	}
	if r := p.Store.Get("19"); r.RunAt == nil || !r.RunAt.Equal(at) {
		t.Fatalf("run at %v, want %v", r.RunAt, at)
	}
	if !host.hasLabel("19", "scheduled") {
		t.Fatalf("the held issue wasn't labelled scheduled: %v", host.labelOps)
	}
}

func TestChecksAndMergeReachTheAgent(t *testing.T) {
	n := 0
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
		n++
		switch n {
		case 1:
			host.mu.Lock()
			host.prs[42] = core.PR{ID: 42, State: core.PROpen, Branch: "agent/issue-4", HeadSHA: "abcdef1234567890"}
			host.checks["abcdef1234567890"] = core.Checks{Complete: true, Any: true, Preview: "https://preview"}
			host.mu.Unlock()
			return core.Outcome{OK: true, Status: &core.Status{State: core.Building, Summary: "pushed", PRs: []int{42}}}
		case 2:
			return review("reported")
		default:
			return core.Outcome{OK: true, Status: &core.Status{State: core.Finished, Summary: "cleaned up"}}
		}
	})
	host.issues["4"] = &core.Issue{Key: "4", Title: "Four", Open: true}
	p.reconcile()
	waitFor(t, "checks turn", func() bool { return len(agent.turns()) >= 2 && state(p, "4") == store.Review })
	if body := agent.turns()[1].Body; !strings.Contains(body, "Checks passed on PR #42") || !strings.Contains(body, "https://preview") {
		t.Fatalf("checks turn:\n%s", body)
	}
	// A Bitbucket-style webhook with the full hash matches the abbreviated head.
	if r := p.Store.BySHA("abcdef1234567890ffff"); r == nil {
		t.Fatal("a longer hash didn't match the head")
	}
	p.onSignal(core.Signal{Type: core.SigPRClosed, PR: &core.PR{ID: 42, State: core.PRMerged, Branch: "agent/issue-4"}})
	waitFor(t, "finished", func() bool { return state(p, "4") == store.Finished })
	if body := agent.turns()[2].Body; !strings.Contains(body, "PR #42 merged") {
		t.Fatalf("merge turn:\n%s", body)
	}
}

// An issue taken up again after its record was dropped has the merged PRs of its earlier rounds on its branch,
// which the reconcile can learn of after the webhook has brought the new one.
func TestEarlierRoundsPRsAreNotNews(t *testing.T) {
	const sha = "328a2d9bf0563271"
	finish := make(chan struct{})
	sup, p := setup(t, func(adapter.TurnSpec, *fakeTurn) core.Outcome {
		<-finish
		return core.Outcome{OK: true, Status: &core.Status{State: core.Building, Summary: "pushed"}}
	})
	host.issues["4"] = &core.Issue{Key: "4", Title: "Four", Open: true}
	p.reconcile()
	waitFor(t, "first turn", func() bool { return len(agent.turns()) == 1 })
	sup.limit(p.AgentName, time.Now().Add(time.Hour)) // no turn starts, so what is queued stays queued

	open := core.PR{ID: 51, State: core.PROpen, Branch: "agent/issue-4", Base: "main", HeadSHA: sha}
	p.onSignal(core.Signal{Type: core.SigPRChanged, PR: &open})
	claimed := p.Store.Get("4").ClaimedAt
	host.mu.Lock()
	host.prs[51] = open
	host.prs[30] = core.PR{ID: 30, State: core.PRMerged, Branch: "agent/issue-4", HeadSHA: "e46e092aaaa", ClosedAt: claimed.Add(-8 * 24 * time.Hour)}
	host.prs[38] = core.PR{ID: 38, State: core.PRClosed, Branch: "agent/issue-4", HeadSHA: "e46e092bbbb", ClosedAt: claimed.Add(-time.Hour)}
	// Opened and merged since the claim, with its webhooks missed: news.
	host.prs[50] = core.PR{ID: 50, State: core.PRMerged, Branch: "agent/issue-4", HeadSHA: "e46e092cccc", ClosedAt: claimed.Add(time.Second)}
	host.mu.Unlock()
	close(finish)
	waitFor(t, "building", func() bool { return state(p, "4") == store.Building })
	host.mu.Lock()
	host.checks[sha] = core.Checks{Any: true, Complete: true, Runs: []core.CheckRun{{Name: "test"}}}
	host.mu.Unlock()
	p.reconcile()

	var merged, checked []int
	waitFor(t, "the checks", func() bool {
		merged, checked = nil, nil
		for _, e := range p.Store.Get("4").Queue {
			switch e.Type {
			case core.EvPR:
				merged = append(merged, e.PR)
			case core.EvChecks:
				checked = append(checked, e.PR)
			}
		}
		return len(checked) > 0
	})
	if !slices.Equal(merged, []int{50}) {
		t.Errorf("told PRs %v closed, want only 50", merged)
	}
	if !slices.Equal(checked, []int{51}) {
		t.Errorf("checks reported on PRs %v, want 51", checked)
	}
	r := p.Store.Get("4")
	if !slices.Equal(r.PRs, []int{30, 38, 50, 51}) || openPR(r) != 51 {
		t.Errorf("PRs %v, closed %v", r.PRs, r.ClosedPRs)
	}
}

// The checks name the PR whose head they ran on, not the issue's newest PR.
func TestChecksNameThePRTheyRanOn(t *testing.T) {
	const sha = "0ddba11c0ffee"
	finish := make(chan struct{})
	sup, p := setup(t, func(adapter.TurnSpec, *fakeTurn) core.Outcome {
		<-finish
		return review("up")
	})
	host.issues["4"] = &core.Issue{Key: "4", Title: "Four", Open: true}
	p.reconcile()
	waitFor(t, "first turn", func() bool { return len(agent.turns()) == 1 })
	sup.limit(p.AgentName, time.Now().Add(time.Hour))
	close(finish)
	waitFor(t, "turn ended", func() bool { return p.Store.Get("4").Turns == 1 })
	host.mu.Lock()
	host.prs[42] = core.PR{ID: 42, State: core.PROpen, Branch: "agent/issue-4", HeadSHA: sha}
	host.prs[43] = core.PR{ID: 43, State: core.PRClosed, Branch: "agent/issue-4", HeadSHA: "beefbeef"}
	host.checks[sha] = core.Checks{Any: true, Complete: true, Failed: []string{"test"}, Runs: []core.CheckRun{{Name: "test"}}}
	host.mu.Unlock()
	p.reconcile()
	for _, e := range p.Store.Get("4").Queue {
		if e.Type == core.EvChecks {
			if e.PR != 42 || e.SHA != sha {
				t.Fatalf("checks on PR #%d at %s, want #42 at %s", e.PR, e.SHA, sha)
			}
			return
		}
	}
	t.Fatalf("no checks reported: %+v", p.Store.Get("4").Queue)
}

func TestMissingRequiredCheckIsNotAPass(t *testing.T) {
	const sha = "995bdda1234567890"
	n := 0
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
		n++
		if n == 1 {
			host.mu.Lock()
			host.prs[42] = core.PR{ID: 42, State: core.PROpen, Branch: "agent/issue-4", Base: "main", HeadSHA: sha}
			host.checks[sha] = core.Checks{Complete: true, Any: true, Runs: []core.CheckRun{{Name: "test", State: "success"}}}
			host.required = []string{"test", "netlify/site/deploy-preview"}
			host.mu.Unlock()
			return core.Outcome{OK: true, Status: &core.Status{State: core.Building, Summary: "pushed", PRs: []int{42}}}
		}
		return review("reported")
	})
	host.issues["4"] = &core.Issue{Key: "4", Title: "Four", Open: true}
	p.reconcile()
	waitFor(t, "building", func() bool { return state(p, "4") == store.Building })
	p.evaluateChecks(sha)
	time.Sleep(100 * time.Millisecond)
	if n := len(agent.turns()); n != 1 {
		t.Fatalf("%d turns: the deploy check hadn't reported yet, so nothing should have woken the agent", n)
	}
	p.Store.Update("4", func(x *store.Record) {
		old := time.Now().Add(-time.Hour)
		x.HeadAt = &old
	})
	p.evaluateChecks(sha)
	waitFor(t, "missing-checks turn", func() bool { return len(agent.turns()) >= 2 })
	body := agent.turns()[1].Body
	if !strings.Contains(body, "Required checks haven't reported on PR #42 at 995bdda: netlify/site/deploy-preview") || strings.Contains(body, "Checks passed") {
		t.Fatalf("checks turn:\n%s", body)
	}
}

// A deploy queued behind an earlier build reports late: the agent told it hadn't reported, which ended its turn
// building, hears when it lands, once.
func TestLateRequiredCheckReachesTheAgent(t *testing.T) {
	const sha = "a1b2c3d1234567890"
	n := 0
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
		n++
		if n == 1 {
			host.mu.Lock()
			host.prs[42] = core.PR{ID: 42, State: core.PROpen, Branch: "agent/issue-4", Base: "main", HeadSHA: sha}
			host.checks[sha] = core.Checks{Complete: true, Any: true, Runs: []core.CheckRun{{Name: "test", State: "success"}}}
			host.required = []string{"test", "netlify/site/deploy-preview"}
			host.mu.Unlock()
		}
		if n <= 2 {
			return core.Outcome{OK: true, Status: &core.Status{State: core.Building, Summary: "waiting on the deploy", PRs: []int{42}}}
		}
		return review("reported")
	})
	host.issues["4"] = &core.Issue{Key: "4", Title: "Four", Open: true}
	p.reconcile()
	waitFor(t, "building on the head", func() bool { r := p.Store.Get("4"); return r.State == store.Building && r.HeadSHA == sha })
	p.Store.Update("4", func(x *store.Record) {
		old := time.Now().Add(-time.Hour)
		x.HeadAt = &old
	})
	p.evaluateChecks(sha)
	waitFor(t, "missing-checks turn", func() bool { return len(agent.turns()) >= 2 })
	waitFor(t, "building again", func() bool {
		r := p.Store.Get("4")
		return r.State == store.Building && r.Turns >= 2 && r.LastTurn != nil && r.LastTurn.EndedAt != nil
	})
	p.evaluateChecks(sha)
	time.Sleep(100 * time.Millisecond)
	if n := len(agent.turns()); n != 2 {
		t.Fatalf("%d turns: the deploy still hadn't reported, so nothing new should have woken the agent", n)
	}
	host.mu.Lock()
	host.checks[sha] = core.Checks{Complete: true, Any: true, Preview: "https://deploy-preview-42.example.app", Runs: []core.CheckRun{{Name: "test", State: "success"}, {Name: "netlify/site/deploy-preview", State: "success"}}}
	host.mu.Unlock()
	p.evaluateChecks(sha)
	waitFor(t, "late checks turn", func() bool { return len(agent.turns()) >= 3 })
	if body := agent.turns()[2].Body; !strings.Contains(body, "Checks passed on PR #42 at a1b2c3d") || !strings.Contains(body, "deploy-preview-42") {
		t.Fatalf("late checks turn:\n%s", body)
	}
	p.evaluateChecks(sha)
	time.Sleep(100 * time.Millisecond)
	if n := len(agent.turns()); n != 3 {
		t.Fatalf("%d turns: the late pass was reported more than once", n)
	}
}

// A check can fail while a deploy is still queued. The agent is told it will hear when the deploy reports, so it
// does, once; if it has since moved to review, the failure it already knows about doesn't wake it.
func TestLateRequiredCheckBesideAFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state core.AgentState
		turns int
	}{
		{"building hears the deploy", core.Building, 3},
		{"review isn't woken for a known failure", core.Review, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const sha = "b1b2c3d1234567890"
			failed := core.CheckRun{Name: "banner", State: "failure"}
			n := 0
			_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
				n++
				if n == 1 {
					host.mu.Lock()
					host.prs[42] = core.PR{ID: 42, State: core.PROpen, Branch: "agent/issue-4", Base: "main", HeadSHA: sha}
					host.checks[sha] = core.Checks{Complete: true, Any: true, Failed: []string{"banner"}, Runs: []core.CheckRun{failed}}
					host.required = []string{"netlify/site/deploy-preview"}
					host.mu.Unlock()
					return core.Outcome{OK: true, Status: &core.Status{State: core.Building, Summary: "pushed", PRs: []int{42}}}
				}
				if n == 2 {
					return core.Outcome{OK: true, Status: &core.Status{State: tc.state, Summary: "deploy is queued", PRs: []int{42}}}
				}
				return review("reported")
			})
			host.issues["4"] = &core.Issue{Key: "4", Title: "Four", Open: true}
			p.reconcile()
			// The turn ending building reads the checks itself, so the failed-checks turn may already have run and
			// left the issue in review by the time this looks: wait for the head, not the state.
			waitFor(t, "the head", func() bool { r := p.Store.Get("4"); return r.HeadSHA == sha })
			p.evaluateChecks(sha)
			waitFor(t, "failed-checks turn", func() bool { return len(agent.turns()) >= 2 })
			if body := agent.turns()[1].Body; !strings.Contains(body, "Checks failed on PR #42") || !strings.Contains(body, "haven't reported either: netlify/site/deploy-preview") {
				t.Fatalf("failed-checks turn:\n%s", body)
			}
			waitFor(t, "second turn ended", func() bool {
				r := p.Store.Get("4")
				return r.Turns >= 2 && r.LastTurn != nil && r.LastTurn.EndedAt != nil && string(r.State) == string(tc.state)
			})
			host.mu.Lock()
			host.checks[sha] = core.Checks{Complete: true, Any: true, Failed: []string{"banner"}, Preview: "https://deploy-preview-42.example.app", Runs: []core.CheckRun{failed, {Name: "netlify/site/deploy-preview", State: "success"}}}
			host.mu.Unlock()
			p.evaluateChecks(sha)
			if tc.turns > 2 {
				waitFor(t, "late deploy turn", func() bool { return len(agent.turns()) >= tc.turns })
				if body := agent.turns()[2].Body; !strings.Contains(body, "Checks failed on PR #42") || !strings.Contains(body, "deploy-preview-42") || strings.Contains(body, "haven't reported") {
					t.Fatalf("late deploy turn:\n%s", body)
				}
				waitFor(t, "late turn ended", func() bool { return state(p, "4") == store.Review })
			}
			p.evaluateChecks(sha)
			time.Sleep(100 * time.Millisecond)
			if got := len(agent.turns()); got != tc.turns {
				t.Fatalf("%d turns, want %d", got, tc.turns)
			}
		})
	}
}

func TestFailedChecksReachAnIssueInReview(t *testing.T) {
	const sha = "c0ffee1234567890"
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
		host.mu.Lock()
		host.prs[42] = core.PR{ID: 42, State: core.PROpen, Branch: "agent/issue-4", Base: "main", HeadSHA: sha}
		host.mu.Unlock()
		return core.Outcome{OK: true, Status: &core.Status{State: core.Review, Summary: "reported", PRs: []int{42}}}
	})
	host.issues["4"] = &core.Issue{Key: "4", Title: "Four", Open: true}
	p.reconcile()
	waitFor(t, "review", func() bool { return state(p, "4") == store.Review })
	p.reconcile()
	waitFor(t, "head", func() bool { r := p.Store.Get("4"); return r != nil && r.HeadSHA == sha })

	// A passing run doesn't wake an agent that isn't building.
	host.mu.Lock()
	host.checks[sha] = core.Checks{Complete: true, Any: true, Runs: []core.CheckRun{{Name: "test", State: "success"}}}
	host.mu.Unlock()
	p.evaluateChecks(sha)
	time.Sleep(100 * time.Millisecond)
	if n := len(agent.turns()); n != 1 {
		t.Fatalf("%d turns: a pass shouldn't wake an issue in review", n)
	}

	// A re-run that fails does, and the reconcile finds it without a webhook.
	host.mu.Lock()
	host.checks[sha] = core.Checks{Complete: true, Any: true, Failed: []string{"test"}, Runs: []core.CheckRun{{Name: "test", State: "failure"}}}
	host.mu.Unlock()
	p.reconcile()
	waitFor(t, "failed-checks turn", func() bool { return len(agent.turns()) >= 2 })
	if body := agent.turns()[1].Body; !strings.Contains(body, "PR #42") || strings.Contains(body, "Checks passed") {
		t.Fatalf("checks turn:\n%s", body)
	}
	if r := p.Store.Get("4"); !store.SameSHA(r.ChecksReported, sha) {
		t.Fatalf("ChecksReported = %q, want the head", r.ChecksReported)
	}
	// The next test replaces the host, which this turn reads.
	waitFor(t, "failed-checks turn ended", func() bool {
		r := p.Store.Get("4")
		return r.State == store.Review && r.Turns >= 2 && r.LastTurn != nil && r.LastTurn.EndedAt != nil
	})
}

// An agent told its checks failed runs them again (agent checks rerun) and ends its turn building on the same
// head: it hears how the rerun went once it has finished, and isn't woken again for the failure it already knows.
func TestRerunChecksReachTheAgent(t *testing.T) {
	const sha = "d00d1234567890ab"
	failed := core.Checks{Complete: true, Any: true, Failed: []string{"test"}, Runs: []core.CheckRun{{Name: "test", State: "failure"}}}
	n := 0
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
		n++
		host.mu.Lock()
		defer host.mu.Unlock()
		switch n {
		case 1:
			host.prs[42] = core.PR{ID: 42, State: core.PROpen, Branch: "agent/issue-4", Base: "main", HeadSHA: sha}
			host.checks[sha] = failed
		case 2:
			host.checks[sha] = core.Checks{Any: true, Runs: []core.CheckRun{{Name: "test", State: "pending"}}}
		default:
			return review("reported")
		}
		return core.Outcome{OK: true, Status: &core.Status{State: core.Building, Summary: "pushed", PRs: []int{42}}}
	})
	host.issues["4"] = &core.Issue{Key: "4", Title: "Four", Open: true}
	p.reconcile()
	waitFor(t, "failed-checks turn", func() bool { return len(agent.turns()) >= 2 })
	waitFor(t, "building after the rerun", func() bool {
		r := p.Store.Get("4")
		return r.State == store.Building && r.Turns >= 2 && r.LastTurn != nil && r.LastTurn.EndedAt != nil && r.ChecksReported == ""
	})
	host.mu.Lock()
	host.checks[sha] = core.Checks{Complete: true, Any: true, Runs: []core.CheckRun{{Name: "test", State: "success"}}}
	host.mu.Unlock()
	p.evaluateChecks(sha)
	waitFor(t, "rerun turn", func() bool { return len(agent.turns()) >= 3 })
	if body := agent.turns()[2].Body; !strings.Contains(body, "Checks passed on PR #42") {
		t.Fatalf("rerun turn:\n%s", body)
	}
	waitFor(t, "review", func() bool { return state(p, "4") == store.Review })

	// Building on a head already reported, with nothing run again, wakes no one.
	p.Store.Update("4", func(x *store.Record) { x.State = store.Building })
	host.mu.Lock()
	host.checks[sha] = failed
	host.mu.Unlock()
	p.evaluateChecks(sha)
	time.Sleep(100 * time.Millisecond)
	if got := len(agent.turns()); got != 3 {
		t.Fatalf("%d turns: a finished head already reported shouldn't be reported again", got)
	}
}

// A deploy can start after CI has passed, and with no required checks the pass is reported without it. An agent
// still building hears once the deploy's check finishes, whether or not anything read it while it ran.
func TestCheckThatStartsAfterAPassReachesTheAgent(t *testing.T) {
	ci := core.CheckRun{Name: "test", State: "success"}
	preview := core.CheckRun{Name: "netlify/site/deploy-preview", State: "success"}
	passed := core.Checks{Complete: true, Any: true, Runs: []core.CheckRun{ci}}
	deployed := core.Checks{Complete: true, Any: true, Preview: "https://deploy-preview-42.example.app", Runs: []core.CheckRun{ci, preview}}
	for _, tc := range []struct {
		name string
		// second is the state the turn told of the pass ends in; seen, whether the deploy is read while it runs.
		second core.AgentState
		seen   bool
		// forget drops what the pass was based on, as in a record saved before it was kept.
		forget bool
		turns  int
	}{
		{name: "building, deploy read while it ran", second: core.Building, seen: true, turns: 3},
		{name: "building, deploy only read once finished", second: core.Building, turns: 3},
		{name: "review isn't woken", second: core.Review, turns: 2},
		{name: "a record without the seen checks isn't woken", second: core.Building, forget: true, turns: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const sha = "e1b2c3d1234567890"
			set := func(c core.Checks) {
				host.mu.Lock()
				host.checks[sha] = c
				host.mu.Unlock()
			}
			n := 0
			_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
				n++
				switch n {
				case 1:
					host.mu.Lock()
					host.prs[42] = core.PR{ID: 42, State: core.PROpen, Branch: "agent/issue-4", Base: "main", HeadSHA: sha}
					host.mu.Unlock()
					set(passed)
					return core.Outcome{OK: true, Status: &core.Status{State: core.Building, Summary: "pushed", PRs: []int{42}}}
				case 2:
					return core.Outcome{OK: true, Status: &core.Status{State: tc.second, Summary: "no preview yet", PRs: []int{42}}}
				}
				return core.Outcome{OK: true, Status: &core.Status{State: core.Building, Summary: "still building", PRs: []int{42}}}
			})
			ended := func(turns int, state core.AgentState) func() bool {
				return func() bool {
					r := p.Store.Get("4")
					return r.Turns >= turns && r.LastTurn != nil && r.LastTurn.EndedAt != nil && string(r.State) == string(state)
				}
			}
			host.issues["4"] = &core.Issue{Key: "4", Title: "Four", Open: true}
			p.reconcile()
			waitFor(t, "passed turn ended", ended(2, tc.second))
			if body := agent.turns()[1].Body; !strings.Contains(body, "Checks passed on PR #42") || strings.Contains(body, "Preview:") {
				t.Fatalf("passed turn:\n%s", body)
			}
			p.evaluateChecks(sha)
			time.Sleep(100 * time.Millisecond)
			if got := len(agent.turns()); got != 2 {
				t.Fatalf("%d turns: nothing had changed since the pass was reported", got)
			}
			if tc.forget {
				p.Store.Update("4", func(x *store.Record) { x.ChecksSeen = nil })
			}
			if tc.seen {
				set(core.Checks{Any: true, Runs: []core.CheckRun{ci, {Name: preview.Name, State: "pending"}}})
				p.evaluateChecks(sha)
			}
			set(deployed)
			p.evaluateChecks(sha)
			if tc.turns > 2 {
				waitFor(t, "deploy turn", func() bool { return len(agent.turns()) >= tc.turns })
				if body := agent.turns()[2].Body; !strings.Contains(body, "Checks passed on PR #42") || !strings.Contains(body, "deploy-preview-42") {
					t.Fatalf("deploy turn:\n%s", body)
				}
				waitFor(t, "deploy turn ended", ended(tc.turns, core.Building))
			}
			// Told once: the deploy is among the checks the last report was based on.
			p.evaluateChecks(sha)
			time.Sleep(100 * time.Millisecond)
			if got := len(agent.turns()); got != tc.turns {
				t.Fatalf("%d turns, want %d", got, tc.turns)
			}
		})
	}
}

// A head reported as having no checks at all, on which one runs after all: an agent still building hears.
func TestCheckThatStartsAfterNoneReachesTheAgent(t *testing.T) {
	const sha = "f1b2c3d1234567890"
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
		host.mu.Lock()
		defer host.mu.Unlock()
		host.prs[42] = core.PR{ID: 42, State: core.PROpen, Branch: "agent/issue-4", Base: "main", HeadSHA: sha}
		return core.Outcome{OK: true, Status: &core.Status{State: core.Building, Summary: "building", PRs: []int{42}}}
	})
	host.issues["4"] = &core.Issue{Key: "4", Title: "Four", Open: true}
	p.reconcile()
	waitFor(t, "building on the head", func() bool { r := p.Store.Get("4"); return r.State == store.Building && r.HeadSHA == sha })
	p.Store.Update("4", func(x *store.Record) {
		old := time.Now().Add(-time.Hour)
		x.HeadAt = &old
	})
	p.evaluateChecks(sha)
	waitFor(t, "no-checks turn ended", func() bool {
		r := p.Store.Get("4")
		return r.State == store.Building && r.Turns >= 2 && r.LastTurn != nil && r.LastTurn.EndedAt != nil
	})
	if body := agent.turns()[1].Body; !strings.Contains(body, "No checks ran on PR #42") {
		t.Fatalf("no-checks turn:\n%s", body)
	}
	host.mu.Lock()
	host.checks[sha] = core.Checks{Complete: true, Any: true, Runs: []core.CheckRun{{Name: "deploy", State: "success"}}}
	host.mu.Unlock()
	p.evaluateChecks(sha)
	waitFor(t, "late check turn", func() bool { return len(agent.turns()) >= 3 })
	if body := agent.turns()[2].Body; !strings.Contains(body, "Checks passed on PR #42") {
		t.Fatalf("late check turn:\n%s", body)
	}
	// The next test replaces the host, which this turn reads.
	waitFor(t, "late check turn ended", func() bool {
		r := p.Store.Get("4")
		return r.State == store.Building && r.Turns >= 3 && r.LastTurn != nil && r.LastTurn.EndedAt != nil
	})
}

// A skipped check says nothing of the commit: a head with only those waits for a real one, and one that turns up
// after the pass isn't news. One that was skipped and then runs is.
func TestSkippedChecksAreNotResults(t *testing.T) {
	const sha = "a7b2c3d1234567890"
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
		host.mu.Lock()
		defer host.mu.Unlock()
		host.prs[42] = core.PR{ID: 42, State: core.PROpen, Branch: "agent/issue-4", Base: "main", HeadSHA: sha}
		return core.Outcome{OK: true, Status: &core.Status{State: core.Building, Summary: "building", PRs: []int{42}}}
	})
	look := func(c core.Checks) {
		host.mu.Lock()
		host.checks[sha] = c
		host.mu.Unlock()
		p.evaluateChecks(sha)
	}
	ended := func(turns int) {
		t.Helper()
		waitFor(t, fmt.Sprintf("turn %d ended", turns), func() bool {
			r := p.Store.Get("4")
			return r.State == store.Building && r.HeadSHA == sha && r.Turns >= turns && r.LastTurn != nil && r.LastTurn.EndedAt != nil
		})
	}
	quiet := func(turns int, why string) {
		t.Helper()
		time.Sleep(100 * time.Millisecond)
		if got := len(agent.turns()); got != turns {
			t.Fatalf("%d turns, want %d: %s", got, turns, why)
		}
	}
	public := core.CheckRun{Name: "public", State: "skipped"}
	test := core.CheckRun{Name: "test", State: "success"}
	proof := core.CheckRun{Name: "Proof", State: "skipped"}
	host.issues["4"] = &core.Issue{Key: "4", Title: "Four", Open: true}
	p.reconcile()
	ended(1)
	look(core.Checks{Runs: []core.CheckRun{public}})
	quiet(1, "only a skipped check has finished")
	look(core.Checks{Complete: true, Any: true, Runs: []core.CheckRun{public, test}})
	ended(2)
	if body := agent.turns()[1].Body; !strings.Contains(body, "Checks passed on PR #42") {
		t.Fatalf("passed turn:\n%s", body)
	}
	look(core.Checks{Complete: true, Any: true, Runs: []core.CheckRun{public, test, proof}})
	quiet(2, "a check skipped after the pass isn't news")
	proof.State = "success"
	look(core.Checks{Complete: true, Any: true, Runs: []core.CheckRun{public, test, proof}})
	ended(3)
	quiet(3, "the check that ran after all is told once")
}

// A head whose every check was skipped is reported once the wait for checks is over, and not as a repo without CI.
func TestOnlySkippedChecksAreReportedAfterTheWait(t *testing.T) {
	const sha = "b7b2c3d1234567890"
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
		host.mu.Lock()
		defer host.mu.Unlock()
		host.prs[42] = core.PR{ID: 42, State: core.PROpen, Branch: "agent/issue-4", Base: "main", HeadSHA: sha}
		host.checks[sha] = core.Checks{Runs: []core.CheckRun{{Name: "test", State: "skipped"}}}
		return core.Outcome{OK: true, Status: &core.Status{State: core.Building, Summary: "building", PRs: []int{42}}}
	})
	host.issues["4"] = &core.Issue{Key: "4", Title: "Four", Open: true}
	p.reconcile()
	ended := func(turns int) func() bool {
		return func() bool {
			r := p.Store.Get("4")
			return r.State == store.Building && r.HeadSHA == sha && r.Turns >= turns && r.LastTurn != nil && r.LastTurn.EndedAt != nil
		}
	}
	waitFor(t, "building on the head", ended(1))
	p.Store.Update("4", func(x *store.Record) {
		old := time.Now().Add(-time.Hour)
		x.HeadAt = &old
	})
	p.evaluateChecks(sha)
	waitFor(t, "skipped turn ended", ended(2))
	if body := agent.turns()[1].Body; !strings.Contains(body, "Every check on it was skipped") || strings.Contains(body, "no CI") {
		t.Fatalf("skipped turn:\n%s", body)
	}
	p.evaluateChecks(sha)
	time.Sleep(100 * time.Millisecond)
	if got := len(agent.turns()); got != 2 {
		t.Fatalf("%d turns: the skipped checks were already reported", got)
	}
}

func TestConcurrencyCap(t *testing.T) {
	release := make(chan struct{})
	s, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
		<-release
		return review("ok")
	}, func(s *config.Settings) { s.MaxTurns = 2 })
	for i := 1; i <= 5; i++ {
		k := fmt.Sprint(i)
		host.issues[k] = &core.Issue{Key: k, Title: "n", Open: true}
	}
	p.reconcile()
	time.Sleep(100 * time.Millisecond)
	if n := s.TurnsRunning(); n != 2 {
		t.Fatalf("%d turns running with a cap of 2", n)
	}
	close(release)
	waitFor(t, "all done", func() bool { return len(agent.turns()) == 5 })
}

func TestDotEnv(t *testing.T) {
	f := filepath.Join(t.TempDir(), ".env")
	_ = os.WriteFile(f, []byte("# c\nA=1\nexport B=\"two\"\nC='3'\nbad\n"), 0o644)
	got := readDotEnv(f)
	if got["A"] != "1" || got["B"] != "two" || got["C"] != "3" || len(got) != 3 {
		t.Fatalf("%v", got)
	}
}

func TestColdSessionHandsOffToAFreshOne(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
		o := review("ok")
		o.Status.Handoff = "waiting on the owner's pick of colour; kept the old one meanwhile"
		return o
	})
	cold := func() {
		p.Store.Update("8", func(x *store.Record) {
			ended := time.Now().UTC().Add(-2 * time.Hour)
			x.LastTurn.EndedAt = &ended
		})
	}
	turn := func(n int, msg string) adapter.TurnSpec {
		t.Helper()
		p.Message("8", msg)
		waitFor(t, msg, func() bool { return len(agent.turns()) == n && state(p, "8") == store.Review })
		time.Sleep(50 * time.Millisecond)
		return agent.turns()[n-1]
	}
	host.issues["8"] = &core.Issue{Key: "8", Title: "Eight", Open: true}
	p.reconcile()
	waitFor(t, "first turn", func() bool { return state(p, "8") == store.Review })
	time.Sleep(50 * time.Millisecond)
	first := p.Store.Get("8").Session
	if p.Store.Get("8").Handoff == "" {
		t.Fatal("the handoff wasn't kept")
	}

	// A warm session resumes.
	if warm := turn(2, "any news?"); warm.Session != first || !warm.Resume || warm.Args != "8 events" {
		t.Fatalf("a warm turn didn't resume: %s %v %s", warm.Session, warm.Resume, warm.Args)
	}

	// A cold one starts afresh from the note and keeps the old session, without asking anything on the issue.
	cold()
	fresh := turn(3, "blue please")
	if fresh.Session == first || fresh.Resume || fresh.Args != "8 handoff" {
		t.Fatalf("a cold turn didn't start a fresh session: %s %v %s", fresh.Session, fresh.Resume, fresh.Args)
	}
	if !strings.Contains(fresh.Body, "kept the old one meanwhile") || !strings.Contains(fresh.Body, "blue please") {
		t.Fatalf("the fresh session lacks the handoff or the events:\n%s", fresh.Body)
	}
	r := p.Store.Get("8")
	if r.Session != fresh.Session || len(r.PastSessions) != 1 || r.PastSessions[0] != first || !r.LastTurn.Handoff {
		t.Fatalf("sessions: %s, earlier %v, handoff %v", r.Session, r.PastSessions, r.LastTurn.Handoff)
	}
	if posted := host.comments_(); len(posted) != 0 {
		t.Fatalf("commented on the issue: %v", posted)
	}

	// After the owner attaches, the next turn resumes even when cold.
	p.Attach("8")
	p.Detach("8")
	cold()
	if after := turn(4, "and the header"); after.Session != fresh.Session || !after.Resume {
		t.Fatalf("a turn after attaching didn't resume: %s %v", after.Session, after.Resume)
	}
}

func TestHoldsNewIssuesWhileTheDiskHasNoRoom(t *testing.T) {
	old := worktree.MaxReserve
	worktree.MaxReserve = 1 << 62
	t.Cleanup(func() { worktree.MaxReserve = old }) // after the projects stop, which setup's cleanup does
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("did it") },
		func(s *config.Settings) { s.Host.Disk = 0.001 })
	host.issues["1"] = &core.Issue{Key: "1", Title: "First", Open: true}
	p.reconcile()
	time.Sleep(100 * time.Millisecond)
	if p.Store.Get("1") != nil || host.hasLabel("1", "agent-in-progress") {
		t.Fatal("claimed an issue its worktree has no room for")
	}

	worktree.MaxReserve = 0
	p.reconcile()
	waitFor(t, "issue 1 claimed once the disk has room", func() bool { return state(p, "1") == store.Review })
}

func TestOptInClaimingAndTheTurnsGitAndAdditions(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "")
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("did it") }, func(s *config.Settings) {
		s.Labels.Require = []string{"agent"}
		s.Git.Remote = "upstream"
	})
	dir := filepath.Join(p.Root, playbooks.ProjectDir)
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "work-issue.md"), []byte("Run `make lint` before the PR.\n"), 0o644)
	host.issues["1"] = &core.Issue{Key: "1", Title: "Unmarked", Open: true}
	host.issues["2"] = &core.Issue{Key: "2", Title: "Marked", Open: true, Labels: []string{"agent"}}
	p.reconcile()
	waitFor(t, "issue 2 in review", func() bool { return state(p, "2") == store.Review })
	if p.Store.Get("1") != nil {
		t.Fatal("claimed an issue without the required label")
	}
	specs := agent.turns()
	if len(specs) != 1 || !strings.Contains(specs[0].Body, "## This project's additions to the playbook") || !strings.Contains(specs[0].Body, "Run `make lint` before the PR.") {
		t.Fatalf("turn specs: %+v", specs)
	}
	env := strings.Join(specs[0].Env, "\n")
	for _, want := range []string{"OPEN_SUPERVISOR_REMOTE=upstream", "commit.gpgsign", "GIT_CONFIG_VALUE_0=false"} {
		if !strings.Contains(env, want) {
			t.Fatalf("session env lacks %s", want)
		}
	}
}

func TestSigningKeptWhenAskedFor(t *testing.T) {
	// An agent session with signing turned off passes its GIT_CONFIG_* on to the test.
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "GIT_CONFIG_") {
			t.Setenv(k, "")
		}
	}
	s, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") }, func(s *config.Settings) { s.Git.Sign = true })
	if env := strings.Join(s.sessionEnv(p, "1"), "\n"); strings.Contains(env, "gpgsign") {
		t.Fatalf("signing turned off: %s", env)
	}
}

// signingRepo is a repo whose connection can sign git in over HTTPS.
type signingRepo struct{ adapter.Repo }

func (signingRepo) HTTPSFor(remote string) (string, bool) {
	return "https://example.com/demo.git", remote == "git@example.com:demo.git"
}
func (signingRepo) GitCredential(context.Context) (string, string, error) { return "u", "p", nil }

func TestPushesToAnSSHRemoteGoOverHTTPS(t *testing.T) {
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "GIT_CONFIG_") {
			t.Setenv(k, "")
		}
	}
	s, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	p.Repo = signingRepo{p.Repo}
	if env := strings.Join(s.sessionEnv(p, "1"), "\n"); strings.Contains(env, "pushInsteadOf") {
		t.Fatalf("rewrote pushes with no SSH remote: %s", env)
	}
	if out, err := exec.Command("git", "-C", p.Root, "remote", "add", "origin", "git@example.com:demo.git").CombinedOutput(); err != nil {
		t.Fatalf("git remote add: %v %s", err, out)
	}
	env := strings.Join(s.sessionEnv(p, "1"), "\n")
	for _, want := range []string{
		"GIT_CONFIG_KEY_2=url.https://example.com/demo.git.pushInsteadOf\nGIT_CONFIG_VALUE_2=git@example.com:demo.git",
		"GIT_CONFIG_KEY_3=credential.https://example.com/demo.git.helper\nGIT_CONFIG_VALUE_3=\n",
		"GIT_CONFIG_KEY_4=credential.https://example.com/demo.git.helper\nGIT_CONFIG_VALUE_4=!'" + s.exe + "' agent git-credential",
		"GIT_CONFIG_COUNT=5",
	} {
		if !strings.Contains(env, want) {
			t.Fatalf("session env lacks %q:\n%s", want, env)
		}
	}
}

func TestResumedTurnHearsItsWorktreeIsGone(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	host.issues["7"] = &core.Issue{Key: "7", Title: "Seven", Open: true}
	p.reconcile()
	waitFor(t, "first turn", func() bool { return state(p, "7") == store.Review })
	if strings.Contains(agent.turns()[0].Body, "worktree is gone") {
		t.Fatal("the first turn heard its worktree was gone")
	}
	// The branch is there and the worktree isn't, as after a sweep or a removal by hand.
	gitIn(t, p.Root, "commit", "-q", "--allow-empty", "-m", "init")
	gitIn(t, p.Root, "branch", p.BranchFor("7"))
	time.Sleep(50 * time.Millisecond)
	host.comments["7"] = []core.Comment{{ID: "c1", Kind: core.OnIssue, Author: "owner", Body: "one more thing", At: time.Now().UTC().Add(time.Second)}}
	p.reconcile()
	waitFor(t, "second turn", func() bool { return len(agent.turns()) == 2 && state(p, "7") == store.Review })
	body := agent.turns()[1].Body
	if !strings.Contains(body, "Your worktree is gone") {
		t.Fatalf("second turn body lacks the note:\n%s", body)
	}
	// Nothing was kept from .local/, so the note mustn't promise it back.
	if strings.Contains(body, "puts back `.local/`") || !strings.Contains(body, "Nothing was kept from its `.local/`") {
		t.Fatalf("the note promises a .local/ nobody kept:\n%s", body)
	}
	// With .local/ kept, as after an eviction for space, it promises it back.
	shelf := worktree.Shelf(p.WorktreePath("7"))
	if err := os.MkdirAll(shelf, 0o755); err != nil {
		t.Fatal(err)
	}
	host.comments["7"] = append(host.comments["7"], core.Comment{ID: "c2", Kind: core.OnIssue, Author: "owner", Body: "and another", At: time.Now().UTC().Add(2 * time.Second)})
	p.reconcile()
	waitFor(t, "third turn", func() bool { return len(agent.turns()) == 3 && state(p, "7") == store.Review })
	if body := agent.turns()[2].Body; !strings.Contains(body, "puts back `.local/` as it was") {
		t.Fatalf("the note doesn't promise the kept .local/ back:\n%s", body)
	}
}

func TestBuildingWithNothingToWakeIsHelp(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
		return core.Outcome{OK: true, Status: &core.Status{State: core.Building, Summary: "handed the rerun to subagents"}}
	})
	host.issues["4"] = &core.Issue{Key: "4", Title: "Four", Open: true}
	p.reconcile()
	// The state is stored before the labels and the comment go on, so wait for all three.
	said := func() bool {
		for _, c := range host.comments_() {
			if strings.Contains(c, "nothing would wake it") {
				return true
			}
		}
		return false
	}
	waitFor(t, "help, labelled and explained", func() bool {
		return state(p, "4") == store.Help && host.hasLabel("4", p.Labels.Status("help")) && said()
	})
}

func TestBuildingWithATaskStaysBuilding(t *testing.T) {
	var p *Project
	_, p = setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
		task := Task{Name: "backfill", Issue: "4", Dir: p.WorktreePath("4"), PID: os.Getpid(), StartedAt: time.Now().UTC(), Outcome: "running"}
		if err := SaveTask(TaskFile(p.StateDir, "4", "backfill"), task); err != nil {
			t.Error(err)
		}
		return core.Outcome{OK: true, Status: &core.Status{State: core.Building, Summary: "started the backfill"}}
	})
	host.issues["4"] = &core.Issue{Key: "4", Title: "Four", Open: true}
	p.reconcile()
	waitFor(t, "turn ended", func() bool { r := p.Store.Get("4"); return r != nil && r.Turns == 1 })
	time.Sleep(100 * time.Millisecond)
	if s := state(p, "4"); s != store.Building {
		t.Fatalf("state %s, want building while its task runs", s)
	}
	for _, c := range host.comments_() {
		if strings.Contains(c, "nothing would wake it") {
			t.Fatalf("said nothing would wake it while its task runs: %q", c)
		}
	}
}

func TestConflictReachesTheAgentOncePerHeads(t *testing.T) {
	const sha = "c0ffee1234567890"
	n := 0
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
		n++
		if n == 1 {
			host.mu.Lock()
			host.prs[42] = core.PR{ID: 42, State: core.PROpen, Branch: "agent/issue-4", Base: "main", HeadSHA: sha, BaseSHA: "ba5e000111", Mergeable: core.MergeConflicting}
			host.mu.Unlock()
			return core.Outcome{OK: true, Status: &core.Status{State: core.Building, Summary: "pushed", PRs: []int{42}}}
		}
		return review("rebased")
	})
	host.issues["4"] = &core.Issue{Key: "4", Title: "Four", Open: true}
	p.reconcile()
	waitFor(t, "building", func() bool { r := p.Store.Get("4"); return r != nil && r.State == store.Building && r.HeadSHA == sha })
	p.checkConflict("4", "", 1)
	waitFor(t, "conflict turn", func() bool { return len(agent.turns()) >= 2 && state(p, "4") == store.Review })
	if body := agent.turns()[1].Body; !strings.Contains(body, "PR #42 conflicts with main at ba5e000") || !strings.Contains(body, "Rebase the branch onto main") {
		t.Fatalf("conflict turn:\n%s", body)
	}
	p.checkConflict("4", "", 1)
	p.checkConflict("4", "release", 1) // a push to another branch doesn't touch a PR into main
	time.Sleep(100 * time.Millisecond)
	if n := len(agent.turns()); n != 2 {
		t.Fatalf("%d turns: the same conflict was reported again", n)
	}
	// The base moves on and the PR still conflicts: that's news.
	host.mu.Lock()
	pr := host.prs[42]
	pr.BaseSHA = "ba5e000222"
	host.prs[42] = pr
	host.mu.Unlock()
	old := conflictRetry
	conflictRetry = time.Millisecond
	t.Cleanup(func() { conflictRetry = old })
	p.onSignal(core.Signal{Type: core.SigPushed, Key: "main", SHA: "ba5e000222"})
	waitFor(t, "second conflict turn", func() bool { return len(agent.turns()) >= 3 })
	if body := agent.turns()[2].Body; !strings.Contains(body, "conflicts with main at ba5e000") {
		t.Fatalf("second conflict turn:\n%s", body)
	}
}

func TestConflictInABasePRIsHeldForThePRBuiltOnIt(t *testing.T) {
	// Each PR is opened by its issue's first turn, as an agent would: one already up when the issue is claimed
	// is found by the claim's reconcile, and its conflict comes with the first turn rather than a second.
	var under, over string
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
		key := strings.Fields(spec.Args)[0]
		if key == "3" || !strings.Contains(spec.Args, "events") {
			id := map[string]int{"3": 41, "4": 42}[key]
			if !strings.Contains(spec.Args, "events") {
				host.mu.Lock()
				host.prs[id] = core.PR{ID: id, State: core.PROpen, Branch: "agent/issue-" + key, Base: "main", HeadSHA: map[string]string{"3": under, "4": over}[key], BaseSHA: "ba5e000111", Mergeable: core.MergeConflicting}
				host.mu.Unlock()
			}
			return core.Outcome{OK: true, Status: &core.Status{State: core.Building, Summary: "pushed", PRs: []int{id}}}
		}
		return review("rebased")
	})
	// PR 42's branch is built on PR 41's: 41's head is in its history.
	gitIn(t, p.Root, "commit", "-q", "--allow-empty", "-m", "init")
	gitIn(t, p.Root, "commit", "-q", "--allow-empty", "-m", "base PR")
	under = gitIn(t, p.Root, "rev-parse", "HEAD")
	gitIn(t, p.Root, "commit", "-q", "--allow-empty", "-m", "stacked PR")
	over = gitIn(t, p.Root, "rev-parse", "HEAD")
	// The base PR is up before the one built on it, as it would be: started together, PR 42's conflict could be
	// looked at before issue 3's record has PR 41's head, and nothing would be held.
	host.mu.Lock()
	host.issues["3"] = &core.Issue{Key: "3", Title: "Three", Open: true}
	host.mu.Unlock()
	p.reconcile()
	waitFor(t, "PR #41 pushed", func() bool {
		a := p.Store.Get("3")
		return a != nil && a.HeadSHA == under && a.Turns >= 1
	})
	// The reconcile that claimed the issue may have looked before the PR was up; look again, as the next would.
	p.checkConflict("3", "", 1)
	waitFor(t, "PR #41 building", func() bool {
		a := p.Store.Get("3")
		return a != nil && a.Turns == 2 && a.State == store.Building
	})
	host.mu.Lock()
	host.issues["4"] = &core.Issue{Key: "4", Title: "Four", Open: true}
	host.mu.Unlock()
	p.reconcile()
	waitFor(t, "building", func() bool {
		a, b := p.Store.Get("3"), p.Store.Get("4")
		return b != nil && b.HeadSHA == over && b.Turns == 1 && a.Turns == 2 && b.State == store.Building
	})
	// PR 41's agent heard about its conflict; PR 42's didn't.
	time.Sleep(100 * time.Millisecond)
	turns := len(agent.turns())
	if r := p.Store.Get("4"); r.Turns != 1 || r.ConflictReported != "" {
		t.Fatalf("PR #42 heard about PR #41's conflict: %d turns, reported %q", r.Turns, r.ConflictReported)
	}
	p.checkConflict("4", "", 1)
	time.Sleep(100 * time.Millisecond)
	if n := len(agent.turns()); n != turns {
		t.Fatalf("PR #42 was asked to rebase for a conflict in PR #41's commits:\n%s", agent.turns()[n-1].Body)
	}
	// The checks that never ran say why, and whose conflict it is.
	p.Store.Update("4", func(x *store.Record) {
		old := time.Now().Add(-time.Hour)
		x.HeadAt = &old
	})
	p.evaluateChecks(over)
	waitFor(t, "checks turn", func() bool { return len(agent.turns()) > turns && state(p, "4") == store.Review })
	body := agent.turns()[turns].Body
	if !strings.Contains(body, "built on PR #41") || strings.Contains(body, "Rebase the branch onto main") {
		t.Fatalf("checks turn:\n%s", body)
	}
	// PR 41 settles its conflict; 42's own commits still conflict, so now it hears.
	host.mu.Lock()
	pr := host.prs[41]
	pr.Mergeable = core.MergeClean
	host.prs[41] = pr
	host.mu.Unlock()
	p.checkConflict("4", "", 1)
	waitFor(t, "conflict turn", func() bool { return len(agent.turns()) > turns+1 })
	if body := agent.turns()[turns+1].Body; !strings.Contains(body, "PR #42 conflicts with main") || !strings.Contains(body, "Rebase the branch onto main") {
		t.Fatalf("conflict turn:\n%s", body)
	}
}

func TestChecksThatNeverRanSayThePRConflicts(t *testing.T) {
	const sha = "d1e7d1e71234567890"
	n := 0
	claimed := make(chan struct{})
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
		n++
		if n == 1 {
			// The reconcile that claims the issue looks for a conflict too: the PR goes up once it is over, so
			// the checks are what report it.
			<-claimed
			host.mu.Lock()
			host.prs[42] = core.PR{ID: 42, State: core.PROpen, Branch: "agent/issue-4", Base: "main", HeadSHA: sha, BaseSHA: "ba5e", Mergeable: core.MergeConflicting}
			host.required = []string{"test"}
			host.mu.Unlock()
			return core.Outcome{OK: true, Status: &core.Status{State: core.Building, Summary: "pushed", PRs: []int{42}}}
		}
		return review("rebased")
	})
	host.issues["4"] = &core.Issue{Key: "4", Title: "Four", Open: true}
	p.reconcile()
	close(claimed)
	waitFor(t, "building", func() bool { r := p.Store.Get("4"); return r != nil && r.State == store.Building && r.HeadSHA == sha })
	p.Store.Update("4", func(x *store.Record) {
		old := time.Now().Add(-time.Hour)
		x.HeadAt = &old
	})
	p.evaluateChecks(sha)
	waitFor(t, "missing-checks turn", func() bool { return len(agent.turns()) >= 2 && state(p, "4") == store.Review })
	body := agent.turns()[1].Body
	if !strings.Contains(body, "Required checks never reported on PR #42") || !strings.Contains(body, "conflicts with its base branch") || strings.Contains(body, "[skip") {
		t.Fatalf("checks turn:\n%s", body)
	}
	// The checks event said it; a conflict event for the same heads would only repeat it.
	p.checkConflict("4", "", 1)
	time.Sleep(100 * time.Millisecond)
	if n := len(agent.turns()); n != 2 {
		t.Fatalf("%d turns: the conflict was reported twice", n)
	}
}

func TestOverlappingLooksReportTheChecksOnce(t *testing.T) {
	const sha = "d1e7d1e71234567890"
	finish := make(chan struct{})
	sup, p := setup(t, func(adapter.TurnSpec, *fakeTurn) core.Outcome {
		<-finish
		return review("up")
	})
	host.issues["4"] = &core.Issue{Key: "4", Title: "Four", Open: true}
	p.reconcile()
	waitFor(t, "first turn", func() bool { return len(agent.turns()) == 1 })
	sup.limit(p.AgentName, time.Now().Add(time.Hour)) // no turn starts, so what is queued stays queued
	close(finish)
	waitFor(t, "turn ended", func() bool { r := p.Store.Get("4"); return r != nil && r.Turns == 1 })
	p.Store.Update("4", func(x *store.Record) {
		old := time.Now().Add(-time.Hour)
		x.State, x.HeadSHA, x.HeadAt = store.Building, sha, &old
	})
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() { defer wg.Done(); p.evaluateChecks(sha) }()
	}
	wg.Wait()
	if q := p.Store.Get("4").Queue; len(q) != 1 || q[0].Type != core.EvChecks {
		t.Fatalf("queue %+v, want the checks once", q)
	}
}

func TestConflictStillQueuedIsNotRepeatedByTheChecks(t *testing.T) {
	const sha = "d1e7d1e71234567890"
	claimed := make(chan struct{})
	sup, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome {
		<-claimed
		host.mu.Lock()
		host.prs[42] = core.PR{ID: 42, State: core.PROpen, Branch: "agent/issue-4", Base: "main", HeadSHA: sha, BaseSHA: "ba5e", Mergeable: core.MergeConflicting}
		host.required = []string{"test"}
		host.mu.Unlock()
		return core.Outcome{OK: true, Status: &core.Status{State: core.Building, Summary: "pushed", PRs: []int{42}}}
	})
	host.issues["4"] = &core.Issue{Key: "4", Title: "Four", Open: true}
	p.reconcile()
	waitFor(t, "first turn", func() bool { return len(agent.turns()) == 1 })
	sup.limit(p.AgentName, time.Now().Add(time.Hour)) // no turn starts, so what is queued stays queued
	close(claimed)
	built := func(turns int) func() bool {
		return func() bool {
			r := p.Store.Get("4")
			return r != nil && r.State == store.Building && r.HeadSHA == sha && r.Turns == turns
		}
	}
	waitFor(t, "building", built(1))
	// The conflict was found first, and its event hasn't reached the agent yet.
	p.Store.Update("4", func(x *store.Record) {
		old := time.Now().Add(-time.Hour)
		x.HeadAt = &old
		x.ConflictReported = "42 " + sha + " ba5e"
		x.Queue = append(x.Queue, core.Event{Type: core.EvConflict, PR: 42, SHA: sha, Base: "main", BaseSHA: "ba5e", At: time.Now().UTC()})
	})
	p.evaluateChecks(sha)
	if r := p.Store.Get("4"); r.Turns != 1 || len(r.Queue) != 1 || r.ChecksReported != "" {
		t.Fatalf("the checks repeated a conflict still queued: %d turns, queue %+v, checks reported %q", r.Turns, r.Queue, r.ChecksReported)
	}
	// Once it has heard and ended its turn building on the same head, nothing else would wake it: the look at
	// the checks as that turn ends tells it once more.
	sup.limit(p.AgentName, time.Time{})
	sup.schedule()
	waitFor(t, "checks turn", built(3))
	if body := agent.turns()[1].Body; !strings.Contains(body, "PR #42 conflicts with main") || strings.Contains(body, "never reported") {
		t.Fatalf("conflict turn:\n%s", body)
	}
	if body := agent.turns()[2].Body; !strings.Contains(body, "Required checks never reported on PR #42") {
		t.Fatalf("checks turn:\n%s", body)
	}
	p.evaluateChecks(sha)
	time.Sleep(100 * time.Millisecond)
	if n := len(agent.turns()); n != 3 {
		t.Fatalf("%d turns: the checks were reported twice", n)
	}
}
