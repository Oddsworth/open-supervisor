package toolbelt

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Oddsworth/open-supervisor/internal/adapter"
	"github.com/Oddsworth/open-supervisor/internal/config"
	"github.com/Oddsworth/open-supervisor/internal/core"
	"github.com/Oddsworth/open-supervisor/internal/engine"
)

func TestUpstreamIssueURL(t *testing.T) {
	long := strings.Repeat("é", 4000) // 8000 bytes, cut mid-character
	u, err := url.Parse(upstreamIssueURL("Set $SUPERVISOR_SCRIPTS", long))
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "github.com" || u.Path != "/Oddsworth/open-supervisor/issues/new" {
		t.Fatalf("link: %s", u)
	}
	q := u.Query()
	if q.Get("title") != "Set $SUPERVISOR_SCRIPTS" {
		t.Fatalf("title: %q", q.Get("title"))
	}
	body := q.Get("body")
	if len(body) > 6100 || !strings.HasSuffix(body, "…") || strings.ContainsRune(body, '�') {
		t.Fatalf("body is %d bytes, ends %q", len(body), body[len(body)-8:])
	}
}

func TestUpstreamIssueIsNeverHeld(t *testing.T) {
	body := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(body, []byte("agent pr list fails"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := Command()
	cmd.SetArgs([]string{"issue", "create", "--upstream", "--title", "pr list fails", "--wait", "pr:1:merged", body})
	cmd.SetOut(new(strings.Builder))
	cmd.SetErr(new(strings.Builder))
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "can't hold the issue") {
		t.Fatalf("err: %v", err)
	}
}

// A held issue's key shares the line with its hold, so `| tail -1` or `| head -1` keeps it for the next --wait.
func TestOpenedLineLeadsWithTheKey(t *testing.T) {
	issue := core.Issue{Key: "2204", URL: "https://github.com/o/r/issues/2204"}
	if got := openedLine(issue, false, core.Hold{}); got != "2204 https://github.com/o/r/issues/2204" {
		t.Errorf("not held: %q", got)
	}
	c, err := core.ParseCond("issue:2193:closed")
	if err != nil {
		t.Fatal(err)
	}
	got := openedLine(issue, true, core.Hold{Conds: []core.Cond{c}})
	if strings.Contains(got, "\n") || !strings.HasPrefix(got, "2204 https://github.com/o/r/issues/2204 (held: it starts once ") {
		t.Errorf("held: %q", got)
	}
}

func TestProblemNeedsAKind(t *testing.T) {
	cmd := Command()
	cmd.SetArgs([]string{"problem", "--kind", "bogus", "-"})
	cmd.SetOut(new(strings.Builder))
	cmd.SetErr(new(strings.Builder))
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--kind must be one of") {
		t.Fatalf("err: %v", err)
	}
}

func TestHoldForChecksBeforeAnyCall(t *testing.T) {
	s := &session{b: &engine.Bound{Spec: &config.Project{Name: "web"}}, cfg: config.New("")}
	ctx := context.Background()
	for _, c := range []struct {
		conds []string
		until string
		want  string
	}{
		{nil, "", "say what to wait for"},
		{nil, "2020-01-01T00:00Z", "already past"},
		{nil, "soon", "isn't a time"},
		{[]string{"pr:abc"}, "", "isn't a PR number"},
		{[]string{"job:backup:ok"}, "", "next run to end"},
		{[]string{"pr:club/12"}, "", "no project here is called club"},
	} {
		if _, err := s.holdFor(ctx, c.conds, false, c.until); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v %q: got %v, want %q", c.conds, c.until, err, c.want)
		}
	}
	h, err := s.holdFor(ctx, nil, false, "2099-01-01T09:00Z")
	if err != nil || h.Until == nil || len(h.Conds) != 0 {
		t.Errorf("a time alone: %+v %v", h, err)
	}
}

func TestWithRef(t *testing.T) {
	for _, c := range []struct {
		name, body, ref, other string
		refers, force          bool
		want                   string
	}{
		{"added", "Rewrites the parser.", "Closes #12", "Refs #12", false, false, "Closes #12\n\nRewrites the parser."},
		{"kept", "Rewrites the parser.\n\nCloses #12", "Closes #12", "Refs #12", true, false, "Rewrites the parser.\n\nCloses #12"},
		// pr edit on a partial PR: the body's Refs line stands rather than gaining a Closes above it.
		{"own word kept", "Refs #12\n\nRewrites the parser.", "Closes #12", "Refs #12", true, false, "Refs #12\n\nRewrites the parser."},
		{"partial added", "Rewrites the parser.", "Refs #12", "Closes #12", false, true, "Refs #12\n\nRewrites the parser."},
		{"made partial", "closes #12\n\nRewrites the parser.", "Refs #12", "Closes #12", true, true, "Refs #12\n\nRewrites the parser."},
		{"closing again", "Refs #12\n\nRewrites the parser.", "Closes #12", "Refs #12", true, true, "Closes #12\n\nRewrites the parser."},
		// A closing word in the prose isn't the link line, so the chosen line goes on top.
		{"prose", "Fixes #12 in part.", "Refs #12", "Closes #12", true, true, "Refs #12\n\nFixes #12 in part."},
		{"one form", "Rewrites the parser.", "PROJ-12", "PROJ-12", false, true, "PROJ-12\n\nRewrites the parser."},
	} {
		if got := withRef(c.body, c.ref, c.other, c.refers, c.force); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestPartialIsForAnIssuesPR(t *testing.T) {
	cmd := Command()
	cmd.SetArgs([]string{"pr", "create", "--title", "t", "--body-file", "-", "--head", "sweep", "--partial"})
	cmd.SetOut(new(strings.Builder))
	cmd.SetErr(new(strings.Builder))
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--partial is for an issue's PR") {
		t.Fatalf("err: %v", err)
	}
}

func TestPREditNeedsAChange(t *testing.T) {
	cmd := Command()
	cmd.SetArgs([]string{"pr", "edit", "7"})
	cmd.SetOut(new(strings.Builder))
	cmd.SetErr(new(strings.Builder))
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--title, --body-file") {
		t.Fatalf("err: %v", err)
	}
}

func TestTaskStartByNameNeedsNow(t *testing.T) {
	cmd := Command()
	cmd.SetArgs([]string{"task", "start", "fill"})
	cmd.SetOut(new(strings.Builder))
	cmd.SetErr(new(strings.Builder))
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--now") {
		t.Fatalf("err: %v", err)
	}
}

func TestTaskHeldBack(t *testing.T) {
	oldFirst, oldBusy := jobFirst, hostBusy
	t.Cleanup(func() { jobFirst, hostBusy = oldFirst, oldBusy })
	first, busy := "", "load 1.6 per CPU, over 1.5"
	jobFirst = func(string) string { return first }
	var paths []string
	hostBusy = func(_ config.Host, ps []string) string { paths = ps; return busy }
	cfg := &config.Config{Projects: []*config.Project{{Name: "web", Root: "/checkouts/web"}}, Settings: config.Settings{Host: config.Host{Disks: []string{"/volumes/db"}}}}
	if f, b := heldBack(false, false, cfg); f != "" || b != busy {
		t.Fatalf("busy host: first %q, busy %q", f, b)
	}
	if want := []string{config.DataDir(), config.StateDir(), "/checkouts/web", "/volumes/db"}; !slices.Equal(paths, want) {
		t.Fatalf("looked at the disks of %q, want %q", paths, want)
	}
	for _, c := range []struct {
		name       string
		now, light bool
	}{{"--now", true, false}, {"--light", false, true}} {
		if f, b := heldBack(c.now, c.light, cfg); f != "" || b != "" {
			t.Errorf("%s on a busy host: first %q, busy %q", c.name, f, b)
		}
	}
	first = "the refresh job (demo) is running"
	if f, b := heldBack(false, false, cfg); f != first || b != "" {
		t.Fatalf("job first: first %q, busy %q", f, b)
	}
	if f, b := heldBack(false, true, cfg); f != "" || b != "" {
		t.Errorf("--light while a job comes first: first %q, busy %q", f, b)
	}
}

func TestPRMergeNeedsAKnownMethod(t *testing.T) {
	cmd := Command()
	cmd.SetArgs([]string{"pr", "merge", "7", "--method", "octopus"})
	cmd.SetOut(new(strings.Builder))
	cmd.SetErr(new(strings.Builder))
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "squash, merge or rebase") {
		t.Fatalf("err: %v", err)
	}
}

func TestMergeableRefusesWhatCantMerge(t *testing.T) {
	for _, c := range []struct {
		pr   core.PR
		want string
	}{
		{core.PR{ID: 7, State: core.PROpen, Mergeable: core.MergeClean}, ""},
		{core.PR{ID: 7, State: core.PROpen}, ""},
		{core.PR{ID: 7, State: core.PRMerged}, "not open"},
		{core.PR{ID: 7, State: core.PROpen, Mergeable: core.MergeConflicting}, "conflicts"},
	} {
		err := mergeable(c.pr)
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%+v: got %v, want %q", c.pr, err, c.want)
		}
	}
}

// checksRepo answers Checks with c and RequiredChecks with required.
type checksRepo struct {
	adapter.Repo
	c        core.Checks
	required []string
}

func (r checksRepo) Checks(context.Context, string) (core.Checks, error) { return r.c, nil }
func (r checksRepo) RequiredChecks(context.Context, string) ([]string, error) {
	return r.required, nil
}

func TestCheckState(t *testing.T) {
	pr := core.PR{ID: 7, HeadSHA: "abc", Base: "main"}
	for _, c := range []struct {
		repo checksRepo
		want string
	}{
		{checksRepo{c: core.Checks{Any: true, Complete: true}}, checksPassed},
		{checksRepo{}, checksNone},
		{checksRepo{c: core.Checks{Any: true, Complete: true, Failed: []string{"test"}}}, checksFailed},
		{checksRepo{c: core.Checks{Any: true}}, checksPending},
		{checksRepo{c: core.Checks{Any: true, Complete: true}, required: []string{"preview"}}, "waiting on required checks"},
	} {
		s := &session{b: &engine.Bound{Repo: c.repo}}
		if _, _, got, err := s.checkState(context.Background(), pr); err != nil || got != c.want {
			t.Errorf("%+v: got %q %v, want %q", c.repo, got, err, c.want)
		}
	}
}

// Agents read a thread and the next command's output as one text, so the thread has to say where it ends.
func TestPrintCommentsMarksTheEnd(t *testing.T) {
	c := core.Comment{ID: "1", Author: "alex", Body: "Looks good.\n"}
	for _, tc := range []struct {
		comments []core.Comment
		end      string
	}{
		{nil, "\n--- end of issue 12 (no comments) ---\n"},
		{[]core.Comment{c}, "Looks good.\n\n--- end of issue 12 (1 comment) ---\n"},
		{[]core.Comment{c, c}, "Looks good.\n\n--- end of issue 12 (2 comments) ---\n"},
	} {
		var out strings.Builder
		printComments(&out, "issue 12", tc.comments)
		if !strings.HasSuffix(out.String(), tc.end) {
			t.Errorf("%d comments: got %q, want it to end %q", len(tc.comments), out.String(), tc.end)
		}
	}
}
