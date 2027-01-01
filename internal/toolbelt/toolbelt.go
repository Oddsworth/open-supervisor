// Package toolbelt is `open-supervisor agent …`: the commands an agent runs inside its session to act on the
// issue it works, whatever tracker and code host the project uses. The supervisor puts the project, the issue
// and the config in every session's environment (OPEN_SUPERVISOR_PROJECT, OPEN_SUPERVISOR_ISSUE,
// OPEN_SUPERVISOR_CONFIG), so the commands need no arguments to know where they are; run by hand, they work
// out the project from the current checkout and the issue from the current branch.
package toolbelt

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Oddsworth/open-supervisor/internal/adapter"
	"github.com/Oddsworth/open-supervisor/internal/config"
	"github.com/Oddsworth/open-supervisor/internal/core"
	"github.com/Oddsworth/open-supervisor/internal/engine"
	"github.com/Oddsworth/open-supervisor/internal/host"
	"github.com/Oddsworth/open-supervisor/internal/problems"
	"github.com/Oddsworth/open-supervisor/internal/store"
	"github.com/Oddsworth/open-supervisor/internal/worktree"
)

// session is where an agent command runs: the project bound to its connections, and the issue.
type session struct {
	cfg *config.Config
	b   *engine.Bound
	// key is the issue the command acts on; own is the issue the agent works (its comments carry it).
	key, own string
	dryRun   bool
}

func (s *session) branch() string   { return s.b.BranchFor(s.key) }
func (s *session) worktree() string { return worktree.Dir(config.DataDir(), s.b.Spec.Name, s.key) }

// mark is what the agent's comments carry so its own never come back to it.
func (s *session) mark() core.AgentMark { return core.AgentMark{From: s.own} }

type flags struct {
	config, project, issue string
}

func open(f *flags, needIssue bool) (*session, error) {
	path := f.config
	if path == "" {
		path = config.DefaultPath()
	}
	cfg, err := config.Load(path)
	if err != nil {
		return nil, err
	}
	project := f.project
	if project == "" {
		project = os.Getenv("OPEN_SUPERVISOR_PROJECT")
	}
	var spec *config.Project
	if project != "" {
		if spec = cfg.Project(project); spec == nil {
			return nil, fmt.Errorf("no project named %q in %s", project, cfg.Path)
		}
	} else if spec = projectFromCwd(cfg); spec == nil {
		return nil, errors.New("couldn't tell which project this is: run from its checkout or pass --project")
	}
	b, err := bind(cfg, spec)
	if err != nil {
		return nil, err
	}
	s := &session{cfg: cfg, b: b, own: os.Getenv("OPEN_SUPERVISOR_ISSUE"), dryRun: cfg.Settings.DryRun}
	if s.own == "" {
		s.own = b.IssueOfBranch(currentBranch())
	}
	s.key = f.issue
	if s.key == "" {
		s.key = s.own
	}
	s.key = strings.TrimPrefix(s.key, "#")
	if needIssue && s.key == "" {
		return nil, errors.New("couldn't tell which issue this is: run in its session or on its branch, or pass --issue")
	}
	return s, nil
}

// bind opens a project's connections and binds them to it.
func bind(cfg *config.Config, spec *config.Project) (*engine.Bound, error) {
	env := adapter.Env{
		Log:     func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) },
		Secret:  config.ResolveSecret,
		DryRun:  cfg.Settings.DryRun,
		DataDir: config.DataDir(),
		HTTP:    &http.Client{Timeout: 60 * time.Second},
		Retry:   apiRetries,
	}
	b, err := engine.Bind(cfg, spec, engine.OpenConnections(cfg, env), config.StateDir())
	if err != nil {
		return nil, fmt.Errorf("%s: %w", spec.Name, err)
	}
	return b, nil
}

// upstream is the project in the config that is open-supervisor itself, nil when the supervisor doesn't watch it.
func (s *session) upstream() *engine.Bound {
	if engine.IsUpstream(s.b.Repo) {
		return s.b
	}
	for _, p := range s.cfg.Projects {
		if p == s.b.Spec || p.Disabled {
			continue
		}
		if b, err := bind(s.cfg, p); err == nil && engine.IsUpstream(b.Repo) {
			return b
		}
	}
	return nil
}

// tracker is the tracker an issue command acts on: the project's own, or with --upstream open-supervisor's.
func (s *session) tracker(upstream bool) (adapter.Tracker, error) {
	if !upstream {
		return s.b.Tracker, nil
	}
	if up := s.upstream(); up != nil {
		return up.Tracker, nil
	}
	return nil, errors.New("open-supervisor isn't one of the projects here, so its issues can't be read or commented on from here")
}

// issueIn is the tracker that holds the issue --issue names, with its key there: a bare key is in the project's
// own tracker, scheduled#12 is in its scheduled one, where held issues wait, and a full name (owner/repo#12) or a
// link may be in either. With upstream, the trackers are open-supervisor's.
func (s *session) issueIn(upstream bool) (adapter.Tracker, string, error) {
	own, err := s.tracker(upstream)
	if err != nil {
		return nil, "", err
	}
	trackers := []adapter.Tracker{own}
	if !upstream {
		if t, key, err := engine.TrackerFor(own, s.b.Scheduled, s.key); err != nil || key != s.key {
			return t, key, err
		}
		if s.b.Scheduled != nil {
			trackers = append(trackers, s.b.Scheduled)
		}
	}
	var names []string
	for _, t := range trackers {
		if namer, ok := t.(adapter.IssueNamer); ok {
			if key, ok := namer.KeyIn(s.key); ok {
				return t, key, nil
			}
		}
		names = append(names, t.Describe())
	}
	// No tracker's bare keys have a slash, so this names an issue somewhere else.
	if strings.Contains(s.key, "/") {
		return nil, "", fmt.Errorf("%s isn't an issue in a tracker this command can reach (%s)", s.key, strings.Join(names, ", "))
	}
	return own, s.key, nil
}

// projectFromCwd finds the project whose checkout (or one of whose issue worktrees) holds the current directory.
func projectFromCwd(cfg *config.Config) *config.Project {
	cwd, _ := os.Getwd()
	top := gitTop(cwd)
	for _, p := range cfg.Projects {
		root := config.ExpandHome(p.Root)
		if same(root, top) || same(root, cwd) {
			return p
		}
		wt := filepath.Join(config.DataDir(), "worktrees", p.Name) + string(filepath.Separator)
		if strings.HasPrefix(cwd+string(filepath.Separator), wt) {
			return p
		}
	}
	return nil
}

func same(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	x, err1 := filepath.EvalSymlinks(a)
	y, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && x == y
}

func gitTop(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(strings.TrimSpace(string(out)), string(filepath.Separator)+".git")
}

func currentBranch() string {
	out, err := exec.Command("git", "rev-parse", "--abbrev-ref", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// readBody reads a body from a file, or stdin for "-".
func readBody(arg string) (string, error) {
	var data []byte
	var err error
	if arg == "-" {
		data, err = io.ReadAll(os.Stdin)
	} else {
		data, err = os.ReadFile(arg)
	}
	if err != nil {
		return "", err
	}
	body := strings.TrimSpace(string(data))
	if body == "" {
		return "", errors.New("the body is empty")
	}
	return body, nil
}

// createLookups are the pauses before each look for a PR whose create call failed in a way that may have
// made it anyway; the code host can take a moment to list a PR it has just made.
var createLookups = []time.Duration{0, 2 * time.Second, 5 * time.Second}

// createPR opens req's PR. When the call fails with a 5xx or a timeout, the PR may have been made anyway (GitHub
// often makes it and answers 502), so it looks for an open PR from the same head into the same base and returns
// that, saying so on log, rather than reporting a failure an agent would work round or retry into a duplicate.
func createPR(ctx context.Context, repo adapter.Repo, req adapter.PRRequest, log io.Writer) (core.PR, error) {
	pr, err := repo.CreatePR(ctx, req)
	if err == nil || !adapter.MayHaveLanded(err) {
		return pr, err
	}
	// The call's own context may be what timed out.
	look, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, pause := range createLookups {
		select {
		case <-time.After(pause):
		case <-look.Done():
			return core.PR{}, err
		}
		found, lerr := repo.PRsFor(look, req.Head, "")
		if lerr != nil {
			continue
		}
		for i := len(found) - 1; i >= 0; i-- {
			p := found[i]
			if p.State == core.PROpen && p.Branch == req.Head && (p.Base == "" || req.Base == "" || p.Base == req.Base) {
				fmt.Fprintf(log, "creating the PR failed (%v), but it was made: #%d\n", err, p.ID)
				return p, nil
			}
		}
	}
	return core.PR{}, fmt.Errorf("%w (no open PR from %s was found afterwards; check `agent pr list` before trying again)", err, req.Head)
}

func timeout() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 2*time.Minute)
}

// Command is `open-supervisor agent`.
func Command() *cobra.Command {
	f := &flags{}
	root := &cobra.Command{
		Use:   "agent",
		Short: "Commands for agents working an issue (comments, PRs, worktrees, waiting)",
		Long: "Commands an agent runs inside its session to act on the issue it works, whatever tracker and code host the project uses.\n" +
			"In a session the supervisor started they need no flags; by hand, run them from the project's checkout or an issue worktree.",
		SilenceUsage: true,
	}
	root.PersistentFlags().StringVar(&f.config, "config", "", "config file (default $OPEN_SUPERVISOR_CONFIG or ~/.config/open-supervisor/config.yaml)")
	root.PersistentFlags().StringVar(&f.project, "project", "", "project name (default $OPEN_SUPERVISOR_PROJECT or the current checkout's)")
	root.PersistentFlags().StringVar(&f.issue, "issue", "", "issue key (default $OPEN_SUPERVISOR_ISSUE or the current branch's)")
	root.AddCommand(contextCmd(f), issueCmd(f), prCmd(f), checksCmd(f), attachmentCmd(f), worktreeCmd(f), taskCmd(f), waitCmd(f), scheduleCmd(f), correctionCmd(f), problemCmd(f), inflightCmd(f), gitCredentialCmd(f))
	return root
}

func contextCmd(f *flags) *cobra.Command {
	return &cobra.Command{
		Use:   "context",
		Short: "Print the project, issue, branch, worktree and where things are",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := open(f, false)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "project:   %s (%s)\n", s.b.Spec.Name, s.b.Root)
			fmt.Fprintf(out, "tracker:   %s\n", s.b.Tracker.Describe())
			fmt.Fprintf(out, "code:      %s %s\n", s.b.Repo.Describe(), s.b.Repo.WebURL())
			if s.key != "" {
				fmt.Fprintf(out, "issue:     %s %s\n", s.key, s.b.Tracker.IssueURL(s.key))
				fmt.Fprintf(out, "branch:    %s\n", s.branch())
				fmt.Fprintf(out, "worktree:  %s\n", s.worktree())
			}
			base := s.b.Spec.BaseBranch
			if base == "" {
				ctx, cancel := timeout()
				base, _ = s.b.Repo.DefaultBranch(ctx)
				cancel()
			}
			fmt.Fprintf(out, "base:      %s\n", base)
			fmt.Fprintf(out, "remote:    %s\n", s.b.Git.RemoteName())
			fmt.Fprintf(out, "inflight:  %s\n", filepath.Join(s.b.StateDir, "inflight.md"))
			fmt.Fprintf(out, "rules:     %s\n", strings.Join(s.b.Agent.RulesFiles(), "; "))
			return nil
		},
	}
}

// Agents run several commands at once and read their output as one text, so whatever a command prints
// after a person's words must not read as more of them: an empty result is a bracketed statement about
// the thing asked for, and a thread closes with a line that says it has ended.
const (
	noPRs      = "(this issue has no pull requests)"
	noInflight = "(the supervisor has no other issues in flight)"
)

// printComments prints a thread's comments and closes it with a line naming what ended (an issue or PR).
func printComments(out io.Writer, of string, comments []core.Comment) {
	for _, c := range comments {
		who := c.Author
		if c.Agent != nil {
			who += " (agent"
			if c.Agent.From != "" {
				who += " on " + c.Agent.From
			}
			who += ")"
		} else if c.Bot {
			who += " (bot)"
		}
		where := string(c.Kind)
		if c.Kind == core.OnInline && c.Path != "" {
			where += " " + c.Path
			if c.Line > 0 {
				where += fmt.Sprintf(":%d", c.Line)
			}
		}
		if c.ReviewState != "" {
			where += " " + strings.ToLower(c.ReviewState)
		}
		fmt.Fprintf(out, "\n--- %s · %s · %s · id %s\n%s\n%s\n", who, c.At.Local().Format("2006-01-02 15:04"), where, c.ID, c.URL, strings.TrimSpace(c.Body))
	}
	count := fmt.Sprintf("%d comments", len(comments))
	switch len(comments) {
	case 0:
		count = "no comments"
	case 1:
		count = "1 comment"
	}
	fmt.Fprintf(out, "\n--- end of %s (%s) ---\n", of, count)
}

func issueCmd(f *flags) *cobra.Command {
	cmd := &cobra.Command{Use: "issue", Short: "Read, comment on, list or open issues"}
	var upstream bool
	view := &cobra.Command{
		Use:   "view",
		Short: "Print the issue and every comment on it (with --issue, another's: its key, or its link for a held issue in the scheduled tracker)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := open(f, true)
			if err != nil {
				return err
			}
			ctx, cancel := timeout()
			defer cancel()
			tracker, key, err := s.issueIn(upstream)
			if err != nil {
				return err
			}
			issue, err := tracker.Issue(ctx, key)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			state := "open"
			if !issue.Open {
				state = "closed"
			}
			fmt.Fprintf(out, "%s %s\n%s\nstate: %s · author: %s · labels: %s\n\n%s\n", s.key, issue.Title, issue.URL, state, issue.Author, strings.Join(issue.Labels, ", "), strings.TrimSpace(issue.Body))
			comments, err := tracker.Comments(ctx, key, time.Time{})
			if err != nil {
				return err
			}
			printComments(out, "issue "+s.key, comments)
			return nil
		},
	}
	var editID string
	comment := &cobra.Command{
		Use:   "comment [--edit <comment>] <file|->",
		Short: "Post a comment on the issue (or, with --issue, on another agent's issue; with --upstream, on open-supervisor's); --edit replaces the text of one you posted",
		Long: "Post a comment on the issue, or on another with --issue: its key, or for a held issue the key (scheduled#12) or link issue create printed. " +
			"With --upstream, --issue is one of open-supervisor's. --edit replaces the text of a comment you posted instead.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := open(f, true)
			if err != nil {
				return err
			}
			tracker, key, err := s.issueIn(upstream)
			if err != nil {
				return err
			}
			body, err := readBody(args[0])
			if err != nil {
				return err
			}
			if s.dryRun {
				what := "comment on"
				if editID != "" {
					what = "edit comment " + editID + " on"
				}
				fmt.Fprintln(cmd.OutOrStdout(), "dry run: would", what, s.key)
				return nil
			}
			ctx, cancel := timeout()
			defer cancel()
			s.warnHold(ctx, body, !upstream, cmd.ErrOrStderr())
			if editID != "" {
				editor, ok := tracker.(adapter.CommentEditor)
				if !ok {
					return fmt.Errorf("%s can't edit comments: post a new comment instead", tracker.Describe())
				}
				url, err := editComment(ctx, editID, s.own,
					func(ctx context.Context) ([]core.Comment, error) { return tracker.Comments(ctx, key, time.Time{}) },
					func(ctx context.Context, id string, mark core.AgentMark) (string, error) {
						return editor.EditComment(ctx, key, id, body, mark)
					})
				if err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), url)
				return nil
			}
			url, err := postComment(ctx, body,
				func(ctx context.Context) (string, error) { return tracker.Comment(ctx, key, body, s.mark()) },
				func(ctx context.Context, since time.Time) ([]core.Comment, error) {
					return tracker.Comments(ctx, key, since)
				}, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), url)
			return nil
		},
	}
	list := &cobra.Command{
		Use:   "list",
		Short: "List the tracker's open issues (with --upstream, open-supervisor's), to check for one before opening another",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := open(f, false)
			if err != nil {
				return err
			}
			tracker, err := s.tracker(upstream)
			if err != nil {
				return err
			}
			ctx, cancel := timeout()
			defer cancel()
			issues, err := tracker.Candidates(ctx)
			if err != nil {
				return err
			}
			for _, i := range issues {
				fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\n", i.Key, i.Title, strings.Join(i.Labels, ","))
			}
			return nil
		},
	}
	var title, until string
	var waits []string
	var all bool
	create := &cobra.Command{
		Use:   "create --title <title> [--wait <condition>]... [--all] [--until <time>] <file|->",
		Short: "Open an issue in the project's tracker; --wait and --until hold it until then (with --upstream, open it on open-supervisor's, or print a link that does)",
		Long: "Open an issue in the project's tracker. With --wait or --until it is held, not worked, until any one of the conditions is met or the time comes. " +
			"Several --wait are any of them: add --all to hold it until every one is met. See `agent wait --help` for the conditions.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(title) == "" {
				return errors.New("--title is required")
			}
			body, err := readBody(args[0])
			if err != nil {
				return err
			}
			if all && len(waits) == 0 {
				return errors.New("--all needs the --wait conditions it applies to")
			}
			if upstream && (len(waits) > 0 || until != "") {
				return errors.New("--upstream can't hold the issue: leave out --wait and --until")
			}
			s, err := open(f, false)
			if err != nil {
				return err
			}
			tracker := s.b.Tracker
			if upstream {
				up := s.upstream()
				if up == nil {
					fmt.Fprintln(cmd.OutOrStdout(), upstreamIssueURL(title, body))
					return nil
				}
				tracker = up.Tracker
			}
			opener, ok := tracker.(adapter.IssueOpener)
			if !ok {
				return fmt.Errorf("%s can't open issues from here: report the cause instead", tracker.Describe())
			}
			ctx, cancel := timeout()
			defer cancel()
			var labels []string
			held := len(waits) > 0 || until != ""
			var h core.Hold
			if held {
				if h, err = s.holdFor(ctx, waits, all, until); err != nil {
					return err
				}
				var in adapter.Tracker
				in, labels = s.heldIn()
				opener = in.(adapter.IssueOpener)
				body += "\n\n" + in.HoldMarker(h)
			}
			if s.dryRun {
				fmt.Fprintln(cmd.OutOrStdout(), "dry run: would open", title)
				return nil
			}
			issue, err := opener.OpenIssue(ctx, title, body, labels)
			if err != nil {
				return err
			}
			if held && s.b.Scheduled != nil {
				// Its bare key would name the project's own issue with that number.
				issue.Key = engine.HeldKey(issue.Key)
			}
			line := openedLine(issue, held, h)
			if held && s.b.Scheduled != nil {
				line += "; it waits in " + s.b.Scheduled.Describe() + " and is opened in the project's tracker, with a new key, when it starts (a wait on this one follows it there)"
			}
			fmt.Fprintln(cmd.OutOrStdout(), line)
			return nil
		},
	}
	create.Flags().StringVar(&title, "title", "", "the issue's title")
	create.Flags().StringArrayVar(&waits, "wait", nil, "hold the issue until this happens (repeat for any of several; add --all for every one)")
	create.Flags().BoolVar(&all, "all", false, "hold the issue until every --wait condition is met, not just the first")
	create.Flags().StringVar(&until, "until", "", "hold the issue until this time (an ISO instant), or at most until then with --wait")
	cmd.PersistentFlags().BoolVar(&upstream, "upstream", false, "act on open-supervisor's own tracker; create prints a link that opens the issue when no project here is open-supervisor")
	comment.Flags().StringVar(&editID, "edit", "", "replace the text of a comment you posted on the issue (its id or link, as issue view and issue comment print them) instead of posting a new one; it stays marked as yours")
	cmd.AddCommand(view, comment, list, create)
	return cmd
}

// heldIn is the tracker a held issue is opened in, with the labels it is opened with: the project's scheduled
// tracker, out of the way of the live issues, when it has one, else its own with the scheduled label.
func (s *session) heldIn() (adapter.Tracker, []string) {
	if s.b.Scheduled != nil {
		return s.b.Scheduled, nil
	}
	return s.b.Tracker, []string{s.cfg.LabelsFor(s.b.Spec).Scheduled}
}

// openedLine is what issue create prints: one line that starts with the new issue's key, so a script that keeps
// only the first or last line, or the first field, still has the key to name in another issue's --wait. A held
// issue is opened at once, so it has a key like any other.
func openedLine(issue core.Issue, held bool, h core.Hold) string {
	line := issue.Key + " " + issue.URL
	if held {
		line += " (held: it starts once " + h.Describe() + ")"
	}
	return line
}

// upstreamIssueURL opens a new open-supervisor issue with the title and body filled in. It is a link for the
// owner to follow rather than an issue opened for them, since open-supervisor's tracker is public and the owner
// may not maintain it. When they do (they watch it as one of their projects), --upstream opens the issue there.
func upstreamIssueURL(title, body string) string {
	const limit = 6000 // keep the link under what browsers and GitHub accept
	if len(body) > limit {
		body = strings.ToValidUTF8(body[:limit], "") + "\n\n…"
	}
	q := url.Values{"title": {title}, "body": {body}}
	return "https://github.com/Oddsworth/open-supervisor/issues/new?" + q.Encode()
}

// issuePRs are the PRs that belong to the issue: from its branch, or referring to it.
func (s *session) issuePRs(ctx context.Context) ([]core.PR, error) {
	found, err := s.b.Repo.PRsFor(ctx, s.branch(), s.b.Tracker.RefFor(s.key, true))
	if err != nil {
		return nil, err
	}
	var out []core.PR
	for _, pr := range found {
		if pr.Branch == s.branch() || containsFold(s.b.Tracker.RefsIn(pr.Title+"\n"+pr.Body), s.key) {
			out = append(out, pr)
		}
	}
	return out, nil
}

// pickPR is the PR args name, or with none the issue's open PR.
func (s *session) pickPR(ctx context.Context, args []string) (core.PR, error) {
	if len(args) == 1 {
		id, err := atoi(args[0])
		if err != nil {
			return core.PR{}, err
		}
		return s.b.Repo.PR(ctx, id)
	}
	prs, err := s.issuePRs(ctx)
	if err != nil {
		return core.PR{}, err
	}
	var pr core.PR
	for _, p := range prs {
		if p.State == core.PROpen {
			pr = p
		}
	}
	if pr.ID == 0 {
		return core.PR{}, errors.New("the issue has no open PR")
	}
	return pr, nil
}

// linkIssue is body with the line that links the PR to the issue: one that closes it on merge, or with partial
// one that only refers to it. force says the agent chose which (see withRef).
func (s *session) linkIssue(body string, partial, force bool) string {
	t := s.b.Tracker
	return withRef(body, t.RefFor(s.key, !partial), t.RefFor(s.key, partial), containsFold(t.RefsIn(body), s.key), force)
}

// isPartial is a PR body that links the issue without closing it.
func (s *session) isPartial(body string) bool {
	ref := s.b.Tracker.RefFor(s.key, false)
	return ref != s.b.Tracker.RefFor(s.key, true) && hasLine(body, ref)
}

// withRef puts ref, the line that links a PR to its issue, at the top of body, unless body already refers to
// the issue (refers), keeping the word it uses. With force the agent chose ref's form, so a line of the other
// form gives way to it.
func withRef(body, ref, other string, refers, force bool) string {
	if force && other != ref {
		lines := strings.Split(body, "\n")
		for i, l := range lines {
			if strings.EqualFold(strings.TrimSpace(l), other) {
				lines[i] = ref
			}
		}
		body = strings.Join(lines, "\n")
		refers = hasLine(body, ref)
	}
	if refers {
		return body
	}
	return ref + "\n\n" + body
}

// hasLine is body with line on a line of its own, whatever its case.
func hasLine(body, line string) bool {
	for _, l := range strings.Split(body, "\n") {
		if strings.EqualFold(strings.TrimSpace(l), line) {
			return true
		}
	}
	return false
}

func containsFold(xs []string, x string) bool {
	for _, y := range xs {
		if strings.EqualFold(x, y) {
			return true
		}
	}
	return false
}

func atoi(s string) (int, error) {
	var n int
	_, err := fmt.Sscanf(strings.TrimPrefix(s, "#"), "%d", &n)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%q isn't a PR number", s)
	}
	return n, nil
}

func prCmd(f *flags) *cobra.Command {
	cmd := &cobra.Command{Use: "pr", Short: "Open, read and comment on the issue's PRs"}
	list := &cobra.Command{
		Use:   "list",
		Short: "List the issue's PRs, open or not",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := open(f, true)
			if err != nil {
				return err
			}
			ctx, cancel := timeout()
			defer cancel()
			prs, err := s.issuePRs(ctx)
			if err != nil {
				return err
			}
			if len(prs) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), noPRs)
			}
			for _, pr := range prs {
				fmt.Fprintf(cmd.OutOrStdout(), "#%d\t%s\t%s\t%s\t%s\n", pr.ID, pr.State, pr.Branch, pr.Title, pr.URL)
			}
			return nil
		},
	}
	view := &cobra.Command{
		Use:   "view <pr>",
		Short: "Print a PR and every comment on it",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := open(f, false)
			if err != nil {
				return err
			}
			id, err := atoi(args[0])
			if err != nil {
				return err
			}
			ctx, cancel := timeout()
			defer cancel()
			pr, err := s.b.Repo.PR(ctx, id)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "#%d %s\n%s\nstate: %s%s · %s → %s · head %s\n\n%s\n", pr.ID, pr.Title, pr.URL, pr.State, mergeNote(pr), pr.Branch, pr.Base, pr.HeadSHA, strings.TrimSpace(pr.Body))
			comments, err := s.b.Repo.PRComments(ctx, id, time.Time{})
			if err != nil {
				return err
			}
			printComments(out, fmt.Sprintf("PR #%d", pr.ID), comments)
			return nil
		},
	}
	var title, bodyFile, base, head string
	var draft, partial bool
	create := &cobra.Command{
		Use:   "create --title <title> --body-file <file|-> [--partial]",
		Short: "Open a PR from the issue's branch, or from --head outside an issue",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if partial && head != "" {
				return errors.New("--partial is for an issue's PR, not one from --head")
			}
			s, err := open(f, head == "")
			if err != nil {
				return err
			}
			if title == "" || bodyFile == "" {
				return errors.New("--title and --body-file are required")
			}
			body, err := readBody(bodyFile)
			if err != nil {
				return err
			}
			if head == "" {
				head = s.branch()
				body = s.linkIssue(body, partial, partial)
			}
			ctx, cancel := timeout()
			defer cancel()
			if base == "" {
				base = s.b.Spec.BaseBranch
			}
			if base == "" {
				if base, err = s.b.Repo.DefaultBranch(ctx); err != nil {
					return err
				}
			}
			// A PR outside any issue gets one to own it, so its reviews and checks don't wait on nobody.
			adopt := s.key == ""
			if s.dryRun {
				if adopt {
					fmt.Fprintln(cmd.OutOrStdout(), "dry run: would open an issue to own the PR")
				}
				fmt.Fprintf(cmd.OutOrStdout(), "dry run: would open %s → %s\n", head, base)
				return nil
			}
			if adopt {
				head, body = s.adopt(ctx, title, body, head, cmd.ErrOrStderr())
			}
			pr, err := createPR(ctx, s.b.Repo, adapter.PRRequest{Title: title, Body: body, Head: head, Base: base, Draft: draft}, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "#%d %s\n", pr.ID, pr.URL)
			return nil
		},
	}
	create.Flags().StringVar(&title, "title", "", "the PR's title")
	create.Flags().StringVar(&bodyFile, "body-file", "", "a file with the PR's body, or - for stdin")
	create.Flags().StringVar(&base, "base", "", "the branch to merge into (default the project's base branch)")
	create.Flags().StringVar(&head, "head", "", "the branch to open it from, for a PR outside an issue (a sweep's or triage's); it opens an issue to own the PR and moves the branch to that issue's")
	create.Flags().BoolVar(&draft, "draft", false, "open it as a draft")
	create.Flags().BoolVar(&partial, "partial", false, "the PR does part of the issue: merging it leaves the issue open")
	var editTitle, editBody string
	var editPartial bool
	edit := &cobra.Command{
		Use:   "edit [pr] [--title <title>] [--body-file <file|->] [--partial[=false]]",
		Short: "Change a PR's title or body (default the issue's open PR), keeping its link to the issue",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			choose := cmd.Flags().Changed("partial")
			if editTitle == "" && editBody == "" && !choose {
				return errors.New("give --title, --body-file, --partial or more than one")
			}
			s, err := open(f, len(args) == 0)
			if err != nil {
				return err
			}
			ctx, cancel := timeout()
			defer cancel()
			pr, err := s.pickPR(ctx, args)
			if err != nil {
				return err
			}
			title, body := pr.Title, pr.Body
			if editTitle != "" {
				title = editTitle
			}
			if editBody != "" {
				if body, err = readBody(editBody); err != nil {
					return err
				}
			}
			switch {
			case s.key != "" && (pr.Branch == s.branch() || containsFold(s.b.Tracker.RefsIn(pr.Title+"\n"+pr.Body), s.key)):
				// Without --partial the PR keeps the link it had: one that only referred to the issue still does.
				p := editPartial
				if !choose {
					p = s.isPartial(pr.Body)
				}
				body = s.linkIssue(body, p, choose)
			case choose:
				return fmt.Errorf("PR #%d isn't this issue's, so --partial has no link to change", pr.ID)
			}
			if s.dryRun {
				fmt.Fprintln(cmd.OutOrStdout(), "dry run: would edit PR", pr.ID)
				return nil
			}
			if pr, err = s.b.Repo.EditPR(ctx, pr.ID, title, body); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "#%d %s\n", pr.ID, pr.URL)
			return nil
		},
	}
	edit.Flags().StringVar(&editTitle, "title", "", "the PR's new title")
	edit.Flags().StringVar(&editBody, "body-file", "", "a file with the PR's new body, or - for stdin")
	edit.Flags().BoolVar(&editPartial, "partial", false, "the PR does part of the issue (merging it leaves the issue open); --partial=false to have it close the issue again")
	comment := &cobra.Command{
		Use:   "comment <pr> <file|->",
		Short: "Comment on a PR's conversation",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := open(f, false)
			if err != nil {
				return err
			}
			id, err := atoi(args[0])
			if err != nil {
				return err
			}
			body, err := readBody(args[1])
			if err != nil {
				return err
			}
			if s.dryRun {
				fmt.Fprintln(cmd.OutOrStdout(), "dry run: would comment on PR", id)
				return nil
			}
			ctx, cancel := timeout()
			defer cancel()
			url, err := postComment(ctx, body,
				func(ctx context.Context) (string, error) { return s.b.Repo.CommentPR(ctx, id, body, s.mark()) },
				func(ctx context.Context, since time.Time) ([]core.Comment, error) {
					return s.b.Repo.PRComments(ctx, id, since)
				}, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), url)
			return nil
		},
	}
	reply := &cobra.Command{
		Use:   "reply <pr> <comment-id> <file|->",
		Short: "Reply in an inline review thread",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := open(f, false)
			if err != nil {
				return err
			}
			id, err := atoi(args[0])
			if err != nil {
				return err
			}
			body, err := readBody(args[2])
			if err != nil {
				return err
			}
			if s.dryRun {
				fmt.Fprintln(cmd.OutOrStdout(), "dry run: would reply on PR", id)
				return nil
			}
			ctx, cancel := timeout()
			defer cancel()
			url, err := postComment(ctx, body,
				func(ctx context.Context) (string, error) {
					return s.b.Repo.ReplyInline(ctx, id, args[1], body, s.mark())
				},
				func(ctx context.Context, since time.Time) ([]core.Comment, error) {
					return s.b.Repo.PRComments(ctx, id, since)
				}, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), url)
			return nil
		},
	}
	cmd.AddCommand(list, view, create, edit, comment, reply, mergeCmd(f))
	return cmd
}

// mergeMethods are the ways agent pr merge can merge.
var mergeMethods = []string{"squash", "merge", "rebase"}

func mergeCmd(f *flags) *cobra.Command {
	var method string
	cmd := &cobra.Command{
		Use:   "merge [pr]",
		Short: "Merge a PR (default the issue's open PR), only when the owner has told you to",
		Long: "Merge a PR (default the issue's open PR) through the supervisor's own login. Use it only when the owner " +
			"has told you to merge it. It refuses a PR that isn't open, conflicts with its base branch, or whose checks " +
			"haven't all passed, and it merges only the head the checks ran on. The supervisor resumes you with the merge, " +
			"as when the owner merges: end the turn done.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if method != "" && !slices.Contains(mergeMethods, method) {
				return fmt.Errorf("--method %q: use squash, merge or rebase", method)
			}
			s, err := open(f, len(args) == 0)
			if err != nil {
				return err
			}
			m, ok := s.b.Repo.(adapter.PRMerger)
			if !ok {
				return fmt.Errorf("%s can't merge PRs from here: ask the owner to merge it", s.b.Repo.Describe())
			}
			ctx, cancel := timeout()
			defer cancel()
			pr, err := s.pickPR(ctx, args)
			if err != nil {
				return err
			}
			if len(args) == 0 {
				// A list of PRs doesn't say whether one conflicts; the PR itself does.
				if pr, err = s.b.Repo.PR(ctx, pr.ID); err != nil {
					return err
				}
			}
			if err := mergeable(pr); err != nil {
				return err
			}
			_, _, state, err := s.checkState(ctx, pr)
			if err != nil {
				return err
			}
			if state != checksPassed && state != checksNone {
				return fmt.Errorf("PR #%d at %s: checks %s, so it can't merge yet (agent checks says which)", pr.ID, pr.HeadSHA, state)
			}
			out := cmd.OutOrStdout()
			if s.dryRun {
				fmt.Fprintf(out, "dry run: would merge PR #%d at %s\n", pr.ID, pr.HeadSHA)
				return nil
			}
			if err := m.MergePR(ctx, pr.ID, pr.HeadSHA, method); err != nil {
				return err
			}
			fmt.Fprintf(out, "merged PR #%d at %s: the supervisor resumes you with the merge, so end the turn done\n", pr.ID, pr.HeadSHA)
			return nil
		},
	}
	cmd.Flags().StringVar(&method, "method", "", "squash, merge or rebase (default the repo's own choice)")
	return cmd
}

// mergeable is why pr can't merge as it stands, or nil.
func mergeable(pr core.PR) error {
	switch {
	case pr.State != core.PROpen:
		return fmt.Errorf("PR #%d is %s, not open", pr.ID, pr.State)
	case pr.Mergeable == core.MergeConflicting:
		return fmt.Errorf("PR #%d conflicts with its base branch: rebase it, push and let the checks run first", pr.ID)
	}
	return nil
}

func checksCmd(f *flags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "checks [pr]",
		Short: "Show every check on a PR's head (default the issue's open PR), with links",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := open(f, len(args) == 0)
			if err != nil {
				return err
			}
			ctx, cancel := timeout()
			defer cancel()
			pr, err := s.pickPR(ctx, args)
			if err != nil {
				return err
			}
			if len(args) == 0 {
				// A list of PRs doesn't say whether one conflicts; the PR itself does.
				if pr, err = s.b.Repo.PR(ctx, pr.ID); err != nil {
					return err
				}
			}
			c, missing, state, err := s.checkState(ctx, pr)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if pr.Mergeable == core.MergeConflicting && len(c.Failed) == 0 && state != "passed" {
				state += " (the PR conflicts with its base branch, so its workflows don't run)"
			}
			fmt.Fprintf(out, "PR #%d at %s: %s\n", pr.ID, pr.HeadSHA, state)
			if pr.State == core.PROpen {
				fmt.Fprintf(out, "merge: %s\n", pr.Mergeable.Describe())
			}
			for _, r := range c.Runs {
				fmt.Fprintf(out, "  %-8s %s %s\n", r.State, r.Name, r.URL)
			}
			for _, name := range missing {
				fmt.Fprintf(out, "  %-8s %s (required, not reported)\n", "missing", name)
			}
			if c.Preview != "" {
				fmt.Fprintf(out, "preview: %s\n", c.Preview)
			}
			return nil
		},
	}
	cmd.AddCommand(rerunCmd(f))
	return cmd
}

// Check states checkState gives.
const (
	checksPassed  = "passed"
	checksNone    = "no checks"
	checksFailed  = "failed"
	checksPending = "pending"
)

// checkState reads the checks on pr's head and the required ones that haven't reported, and says where they
// stand: passed, failed, pending, no checks, or waiting on required checks.
func (s *session) checkState(ctx context.Context, pr core.PR) (core.Checks, []string, string, error) {
	c, err := s.b.Repo.Checks(ctx, pr.HeadSHA)
	if err != nil {
		return c, nil, "", err
	}
	var missing []string
	if rc, ok := s.b.Repo.(adapter.RequiredChecker); ok && pr.Base != "" {
		required, err := rc.RequiredChecks(ctx, pr.Base)
		if err != nil {
			return c, nil, "", err
		}
		missing = c.Missing(required)
	}
	state := checksPending
	switch {
	case !c.Any && len(missing) == 0:
		state = checksNone
	case c.Complete && len(c.Failed) == 0 && len(missing) == 0:
		state = checksPassed
	case c.Complete && len(c.Failed) > 0:
		state = checksFailed
	case c.Complete || !c.Any:
		state = "waiting on required checks"
	}
	return c, missing, state, nil
}

func rerunCmd(f *flags) *cobra.Command {
	return &cobra.Command{
		Use:   "rerun [pr]",
		Short: "Run a PR's failed checks again (default the issue's open PR), e.g. to clear a flaky test",
		Long: "Run the failed checks on a PR's head again (default the issue's open PR), through the supervisor's own login. " +
			"The supervisor tells you how they went once they have finished, as it does after a push: end the turn building.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := open(f, len(args) == 0)
			if err != nil {
				return err
			}
			rr, ok := s.b.Repo.(adapter.CheckRerunner)
			if !ok {
				return fmt.Errorf("%s can't run checks again from here: push a new commit to start them", s.b.Repo.Describe())
			}
			ctx, cancel := timeout()
			defer cancel()
			pr, err := s.pickPR(ctx, args)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if s.dryRun {
				fmt.Fprintf(out, "dry run: would rerun the failed checks on PR #%d at %s\n", pr.ID, pr.HeadSHA)
				return nil
			}
			started, err := rr.RerunFailed(ctx, pr.HeadSHA)
			for _, name := range started {
				fmt.Fprintf(out, "rerunning %s\n", name)
			}
			if err != nil {
				return err
			}
			if len(started) == 0 {
				c, err := s.b.Repo.Checks(ctx, pr.HeadSHA)
				if err != nil {
					return err
				}
				if len(c.Failed) == 0 {
					fmt.Fprintf(out, "PR #%d at %s: nothing has failed to run again\n", pr.ID, pr.HeadSHA)
					return nil
				}
				return fmt.Errorf("PR #%d at %s: %s can't be run again from here (only GitHub Actions runs can): push a new commit to start them", pr.ID, pr.HeadSHA, strings.Join(c.Failed, ", "))
			}
			fmt.Fprintf(out, "PR #%d at %s: the supervisor resumes you when they have finished, so end the turn building\n", pr.ID, pr.HeadSHA)
			return nil
		},
	}
}

// mergeNote is whether an open PR conflicts with its base, for the line that gives its state.
func mergeNote(pr core.PR) string {
	if pr.State != core.PROpen {
		return ""
	}
	return " (" + pr.Mergeable.Describe() + ")"
}

// attachers are the project's services that hold files for comments: the tracker first, as comments go there.
func (s *session) attachers() []adapter.Attacher {
	var out []adapter.Attacher
	for _, x := range []any{s.b.Tracker, s.b.Repo} {
		if a, ok := x.(adapter.Attacher); ok {
			out = append(out, a)
		}
	}
	return out
}

func attachmentCmd(f *flags) *cobra.Command {
	cmd := &cobra.Command{Use: "attachment", Short: "Upload a file to link from a comment, or download one a comment links to"}
	upload := &cobra.Command{
		Use:   "upload <file>",
		Short: "Upload a file (an image, a zip, a document) for the issue and print a link to put in a comment",
		Long: "Upload a file for the issue and print a link to it. Put it in a comment as ![what it shows](<link>) for an image, " +
			"or [name](<link>) for anything else.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := open(f, true)
			if err != nil {
				return err
			}
			data, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			as := s.attachers()
			if len(as) == 0 {
				return errors.New("neither the tracker nor the code host here can hold attachments: link the file from somewhere else")
			}
			if s.dryRun {
				fmt.Fprintln(cmd.OutOrStdout(), "dry run: would upload", args[0])
				return nil
			}
			ctx, cancel := timeout()
			defer cancel()
			link, err := as[0].Attach(ctx, s.key, filepath.Base(args[0]), data)
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), link)
			return nil
		},
	}
	get := &cobra.Command{
		Use:   "get <url> <file>",
		Short: "Download a file a comment links to (an image, an attachment) into <file>, signed in as the project's tracker or code host",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := open(f, false)
			if err != nil {
				return err
			}
			ctx, cancel := timeout()
			defer cancel()
			for _, a := range s.attachers() {
				body, ok, err := a.Fetch(ctx, args[0])
				if !ok {
					continue
				}
				if err != nil {
					return err
				}
				defer body.Close()
				if err := writeFile(args[1], body); err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), args[1])
				return nil
			}
			where := s.b.Tracker.Describe()
			if repo := s.b.Repo.Describe(); repo != where {
				where += " or " + repo
			}
			return fmt.Errorf("%s isn't a link to %s: fetch it with curl", args[0], where)
		},
	}
	cmd.AddCommand(upload, get)
	return cmd
}

// writeFile writes r to path, making its folder, and leaves nothing behind when the copy fails.
func writeFile(path string, r io.Reader) error {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	if _, err = io.Copy(out, r); err == nil {
		err = out.Close()
	} else {
		out.Close()
	}
	if err != nil {
		os.Remove(path)
	}
	return err
}

func (s *session) worktreeSpec(log io.Writer) worktree.Spec {
	base := s.b.Spec.BaseBranch
	if base == "" {
		ctx, cancel := timeout()
		base, _ = s.b.Repo.DefaultBranch(ctx)
		cancel()
	}
	w := s.b.Spec.Worktree
	_, _, disk := s.cfg.Settings.Host.Thresholds()
	return worktree.Spec{Root: s.b.Root, Remote: s.b.Git.RemoteName(), Path: s.worktree(), Branch: s.branch(), Base: base, Copy: w.Copy, Setup: w.Setup, SetupWhen: w.SetupWhen, Disk: disk, Log: log}
}

// spare lists the project's issue worktrees, and of those the ones its issues no longer need.
func (s *session) spare() (all []string, spare []engine.SpareWorktree) {
	st := store.New(s.b.StateDir, nil)
	_ = st.Load()
	return engine.IssueWorktrees(config.DataDir(), s.b.StateDir, s.b.Spec.Name, st)
}

// makeRoom removes the spare worktrees that can go without losing work, for a disk too full for another, then
// the parked ones (issues up for review, asking for help, done or waiting, with everything pushed) least
// recently used first while the disk is still too full for this one. When all of them together couldn't free
// enough, it leaves them be. It reports whether it removed any.
func (s *session) makeRoom(noRoom *worktree.NoRoom, log io.Writer) bool {
	logf := func(format string, args ...any) { fmt.Fprintf(log, format+"\n", args...) }
	_, spare := s.spare()
	removed := engine.RemoveSpare(s.b.Root, s.b.Git.RemoteName(), spare, logf)
	full := func() bool {
		d, err := host.DiskAt(noRoom.Path)
		return err == nil && d.Free < noRoom.Need+noRoom.Keep
	}
	if !full() {
		return removed > 0
	}
	st := store.New(s.b.StateDir, nil)
	_ = st.Load()
	parked := engine.ParkedWorktrees(config.DataDir(), s.b.StateDir, s.b.Spec.Name, st)
	// The store is read again before each removal, so an issue whose turn has started since keeps its worktree.
	still := func(key string) bool {
		fresh := store.New(s.b.StateDir, nil)
		if fresh.Load() != nil {
			return false
		}
		r := fresh.Get(key)
		return r != nil && key != s.key && engine.Parked(r.State)
	}
	if d, err := host.DiskAt(noRoom.Path); err == nil && d.Free < noRoom.Need+noRoom.Keep {
		short := noRoom.Need + noRoom.Keep - d.Free
		if !engine.CanFree(s.b.Root, s.b.Git.RemoteName(), parked, still, short) {
			logf("left the parked worktrees alone: removing them all wouldn't free the %s still needed", worktree.Bytes(short))
			return removed > 0
		}
	}
	evicted := engine.EvictParked(s.b.Root, s.b.Git.RemoteName(), parked, still, full, logf)
	if len(evicted) > 0 {
		logf("removed the worktrees of %d parked issue(s) to make room (their branches stay): %s", len(evicted), strings.Join(evicted, ", "))
	}
	return removed > 0 || len(evicted) > 0
}

// crowd says how many issue worktrees the project has and which of them could go, for a disk too full for another,
// and names the scratch folders holding the most.
func (s *session) crowd() string {
	all, spare := s.spare()
	msg := fmt.Sprintf("The project has %d issue worktrees", len(all))
	if len(spare) == 0 {
		msg += ", all for issues still in progress or with work on them that isn't pushed"
	} else {
		msg = fmt.Sprintf("%s; %d are for issues finished, landed or no longer held, but have work on them that isn't pushed or were touched in the last day: %s",
			msg, len(spare), engine.SpareNames(spare))
	}
	if big := engine.BigScratches(all); len(big) > 0 {
		msg += fmt.Sprintf(". These hold over %s each in %s/, which is never removed for space: %s", worktree.Bytes(engine.BigScratch), worktree.Scratch, strings.Join(big, ", "))
	}
	return msg + ". Free space elsewhere, or ask the owner, then run setup again"
}

func worktreeCmd(f *flags) *cobra.Command {
	cmd := &cobra.Command{Use: "worktree", Short: "Set up or remove the issue's worktree"}
	setup := &cobra.Command{
		Use:   "setup",
		Short: "Create or reuse the issue's worktree on its branch; prints its path last",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := open(f, true)
			if err != nil {
				return err
			}
			spec := s.worktreeSpec(cmd.ErrOrStderr())
			path, err := worktree.Setup(spec)
			// A full disk: clear the worktrees no issue needs any more, and try once more before giving up.
			if noRoom := (*worktree.NoRoom)(nil); errors.As(err, &noRoom) && s.makeRoom(noRoom, cmd.ErrOrStderr()) {
				path, err = worktree.Setup(spec)
			}
			if noRoom := (*worktree.NoRoom)(nil); errors.As(err, &noRoom) {
				return fmt.Errorf("%w. %s", err, s.crowd())
			}
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), path)
			return nil
		},
	}
	var force bool
	remove := &cobra.Command{
		Use:   "remove",
		Short: "Stop anything running from the worktree and remove it (the branch stays); refuses while a PR is open, and leaves it to a task running from it",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := open(f, true)
			if err != nil {
				return err
			}
			if !force {
				ctx, cancel := timeout()
				prs, err := s.issuePRs(ctx)
				cancel()
				if err != nil {
					// The PRs can't be read (a rate limit, say): remove it anyway when all its work is pushed, since
					// the branch keeps it, rather than leave the worktree and whatever runs from it behind.
					spec := s.worktreeSpec(cmd.ErrOrStderr())
					lost, gitErr := worktree.Unpushed(spec)
					if gitErr != nil || lost != "" {
						if lost == "" {
							lost = gitErr.Error()
						}
						return fmt.Errorf("%w; leaving the worktree, since %s", err, lost)
					}
					fmt.Fprintf(cmd.ErrOrStderr(), "couldn't check %s's PRs (%v); removing the worktree, since everything on it is pushed\n", s.key, err)
					return worktree.Retire(spec)
				}
				for _, pr := range prs {
					if pr.State == core.PROpen {
						return fmt.Errorf("PR #%d for %s is still open; leaving the worktree (--force removes it anyway)", pr.ID, s.key)
					}
				}
			}
			spec := s.worktreeSpec(cmd.ErrOrStderr())
			if tasks := engine.TasksWithin(s.b.StateDir, spec.Path); len(tasks) > 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "leaving the worktree for the tasks running from it, waiting to start or held (%s); the supervisor removes it once they have ended or been dropped with agent task stop and the issue is finished\n", engine.TaskNames(tasks))
				return nil
			}
			return worktree.Retire(spec)
		},
	}
	remove.Flags().BoolVar(&force, "force", false, "remove it even while a PR is open")
	cmd.AddCommand(setup, remove)
	return cmd
}

func correctionCmd(f *flags) *cobra.Command {
	var area string
	cmd := &cobra.Command{
		Use:   "correction --area <area> <file|->",
		Short: "Log a correction you were given, for the daily sweep to fold into the project's rules",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := open(f, false)
			if err != nil {
				return err
			}
			body, err := readBody(args[0])
			if err != nil {
				return err
			}
			if area == "" {
				area = "workflow"
			}
			dir := filepath.Join(s.b.StateDir, "corrections")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			name := time.Now().UTC().Format("20060102T150405.000Z") + ".md"
			text := fmt.Sprintf("issue: %s\narea: %s\n\n%s\n", s.key, area, body)
			file := filepath.Join(dir, name)
			if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), file)
			return nil
		},
	}
	cmd.Flags().StringVar(&area, "area", "", "writing, design, data, code or workflow")
	return cmd
}

func problemCmd(f *flags) *cobra.Command {
	var kind string
	cmd := &cobra.Command{
		Use:   "problem --kind <kind> <file|->",
		Short: "Log a problem you worked around, for the daily triage to fix or file",
		Long: "Log a problem you worked around rather than doing the task the way your instructions say: an unset variable, a missing command, a moved path, a failing `agent` command, a service that needed a retry.\n" +
			"The file says what you tried to do, what went wrong (the exact error), the workaround and where you think the fix belongs.\n" +
			"Kinds: " + strings.Join(problems.Kinds, ", ") + ".",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !problems.ValidKind(kind) {
				return fmt.Errorf("--kind must be one of %s", strings.Join(problems.Kinds, ", "))
			}
			s, err := open(f, false)
			if err != nil {
				return err
			}
			body, err := readBody(args[0])
			if err != nil {
				return err
			}
			file, err := problems.Write(filepath.Join(s.b.StateDir, "problems"), problems.Note{Issue: s.key, Kind: kind, Body: body})
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), file)
			return nil
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "", strings.Join(problems.Kinds, ", "))
	return cmd
}

func inflightCmd(f *flags) *cobra.Command {
	return &cobra.Command{
		Use:   "inflight",
		Short: "List the project's issues in flight and what each touches",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := open(f, false)
			if err != nil {
				return err
			}
			data, err := os.ReadFile(filepath.Join(s.b.StateDir, "inflight.md"))
			if errors.Is(err, os.ErrNotExist) || len(strings.TrimSpace(string(data))) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), noInflight)
				return nil
			}
			if err != nil {
				return err
			}
			fmt.Fprint(cmd.OutOrStdout(), string(data))
			return nil
		},
	}
}
