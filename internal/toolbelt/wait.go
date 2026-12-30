package toolbelt

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Oddsworth/open-supervisor/internal/adapter"
	"github.com/Oddsworth/open-supervisor/internal/core"
	"github.com/Oddsworth/open-supervisor/internal/engine"
)

const conditionsHelp = `Conditions (any one of them ends the wait; with --all, only every one of them does):
  pr:<n>[:merged|closed]     the PR merges (the default) or closes; one that ends the other way ends the wait too
  issue:<key>[:closed]       the issue closes
  issue:<key>:<state>        the agent on the issue ends a turn in building, review, help, done or finished
  job:<name>                 the next run of the project's job ends
For a held issue, <key> is what issue create printed (scheduled#77) or the issue's link; the wait follows it when it is opened under a new key.
Put <project>/ before the number, key or name for another project under the same supervisor: pr:club/88:merged.`

func waitCmd(f *flags) *cobra.Command {
	var until string
	var cancelWait, all bool
	cmd := &cobra.Command{
		Use:   "wait <condition>... [--all] [--until <time>] <file|->",
		Short: "Park the issue until something happens (a PR merges, an issue closes, an agent reports, a job runs) or a time comes",
		Long: "Park the issue until any one of the conditions is met (every one of them, with --all), or the --until time comes, whichever is first. " +
			"The file says what you're waiting for and why; " +
			"the supervisor resumes your session with what happened. Comments still reach you meanwhile. A new wait replaces the last; --cancel drops it.\n\n" + conditionsHelp,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := open(f, true)
			if err != nil {
				return err
			}
			conds, file := args[:len(args)-1], args[len(args)-1]
			reason, err := readBody(file)
			if err != nil {
				return err
			}
			ctx, cancel := timeout()
			defer cancel()
			var h core.Hold
			if cancelWait {
				if len(conds) > 0 || until != "" || all {
					return errors.New("--cancel takes no conditions, --all or time")
				}
				h = core.Hold{Cancel: true}
			} else if h, err = s.holdFor(ctx, conds, all, until); err != nil {
				return err
			} else if err = s.notTooLong(h); err != nil {
				return err
			}
			return s.postHold(ctx, cmd, h, reason)
		},
	}
	cmd.Flags().StringVar(&until, "until", "", "the latest time to wait until (an ISO instant with Z or an offset, e.g. 2026-10-25T09:00Z); alone, park until then")
	cmd.Flags().BoolVar(&all, "all", false, "wait until every condition is met, not just the first")
	cmd.Flags().BoolVar(&cancelWait, "cancel", false, "drop the wait the issue has")
	return cmd
}

func scheduleCmd(f *flags) *cobra.Command {
	return &cobra.Command{
		Use:   "schedule <time> <file|->",
		Short: "Park the issue until a time (the same as wait --until)",
		Long:  "Park the issue until a time (an ISO instant with Z or an offset, e.g. 2026-10-25T09:00Z). The comment says when you'll pick it up and why; the supervisor resumes your session then.",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := open(f, true)
			if err != nil {
				return err
			}
			reason, err := readBody(args[1])
			if err != nil {
				return err
			}
			ctx, cancel := timeout()
			defer cancel()
			h, err := s.holdFor(ctx, nil, false, args[0])
			if err != nil {
				return err
			}
			if err := s.notTooLong(h); err != nil {
				return err
			}
			return s.postHold(ctx, cmd, h, reason)
		},
	}
}

// postHold posts the reason on the issue with the hold, for the supervisor to read.
func (s *session) postHold(ctx context.Context, cmd *cobra.Command, h core.Hold, reason string) error {
	if s.dryRun {
		fmt.Fprintln(cmd.OutOrStdout(), "dry run: would wait for", h.Describe())
		return nil
	}
	body := reason + "\n\n" + s.b.Tracker.HoldMarker(h)
	url, err := postComment(ctx, body,
		func(ctx context.Context) (string, error) { return s.b.Tracker.Comment(ctx, s.key, body, s.mark()) },
		func(ctx context.Context, since time.Time) ([]core.Comment, error) {
			return s.b.Tracker.Comments(ctx, s.key, since)
		}, cmd.ErrOrStderr())
	if err != nil {
		return err
	}
	if h.Cancel {
		fmt.Fprintf(cmd.OutOrStdout(), "wait cancelled: %s\n", url)
		return nil
	}
	fmt.Fprintf(cmd.OutOrStdout(), "waiting for %s: %s\n", h.Describe(), url)
	return nil
}

// notTooLong refuses to park a live issue on a time alone further ahead than settings.maxWaitHours, in a
// project with a scheduled tracker: work that far off is opened as an issue of its own, held there, and this
// one finishes. A condition, capped by a time or not, is waited for as long as it takes.
func (s *session) notTooLong(h core.Hold) error {
	limit := s.cfg.Settings.MaxWait()
	if s.b.Scheduled == nil || len(h.Conds) > 0 || h.Until == nil || time.Until(*h.Until) <= limit {
		return nil
	}
	return fmt.Errorf("won't park this issue until %s: that is more than %d hours away. "+
		"Report where the work has got to, open the recheck as an issue of its own with "+
		"`agent issue create --title <title> --until %s <file>` (it waits out of the way until then), and let this issue finish",
		h.Until.UTC().Format("2006-01-02T15:04Z"), int(limit.Hours()), h.Until.UTC().Format("2006-01-02T15:04Z"))
}

// holdFor reads conditions and a time into a hold, checking each names something that exists and hasn't
// happened already. With all, a condition that has already happened is left out, unless every one has.
func (s *session) holdFor(ctx context.Context, conds []string, all bool, until string) (core.Hold, error) {
	h := core.Hold{All: all}
	var done []string
	if until != "" {
		at, err := core.ParseTime(until)
		if err != nil {
			return h, fmt.Errorf("%q isn't a time: use an ISO instant like 2026-10-25T09:00Z", until)
		}
		if !at.After(time.Now()) {
			return h, fmt.Errorf("%s is already past", at.Format(time.RFC3339))
		}
		h.Until = &at
	}
	for _, arg := range conds {
		arg, err := s.shortCond(arg)
		if err != nil {
			return h, err
		}
		c, err := core.ParseCond(arg)
		if err != nil {
			return h, err
		}
		if strings.EqualFold(c.Project, s.b.Spec.Name) {
			c.Project = ""
		}
		if err := s.checkCond(ctx, c); err != nil {
			var met alreadyMet
			if all && errors.As(err, &met) {
				done = append(done, string(met))
				continue
			}
			return h, err
		}
		h.Conds = append(h.Conds, c)
	}
	if len(done) > 0 && len(h.Conds) == 0 {
		return h, fmt.Errorf("all of it has happened already (%s): no need to wait, carry on now", strings.Join(done, "; "))
	}
	if len(h.Conds) == 0 && h.Until == nil {
		return h, errors.New("say what to wait for: a condition, --until <time>, or both")
	}
	if err := h.Readable(); err != nil {
		return h, err
	}
	return h, nil
}

// shortCond is a condition on an issue named in full (owner/repo#12) or by its link, with the issue's key in its
// place, which is what a wait's marker carries. Any other condition is returned as it is.
func (s *session) shortCond(arg string) (string, error) {
	kind, ref, ok := strings.Cut(strings.TrimSpace(arg), ":")
	if !ok || !strings.EqualFold(kind, string(core.CondIssue)) {
		return arg, nil
	}
	on := ""
	if i := strings.LastIndex(ref, ":"); i >= 0 && !strings.Contains(ref[i:], "/") {
		ref, on = ref[:i], ref[i:]
	}
	if !strings.Contains(ref, "/") {
		return arg, nil
	}
	if key, ok := keyIn(s.b, ref); ok {
		return kind + ":" + key + on, nil
	}
	for _, p := range s.cfg.Projects {
		full, ok := strings.CutPrefix(ref, p.Name+"/")
		if !ok || !strings.Contains(full, "/") {
			continue
		}
		b, err := bind(s.cfg, p)
		if err != nil {
			return "", err
		}
		if key, ok := keyIn(b, full); ok {
			return kind + ":" + p.Name + "/" + key + on, nil
		}
	}
	if strings.Contains(ref, "://") {
		return "", fmt.Errorf("%s isn't an issue in this project's trackers; for another project's, put <project>/ before the link", ref)
	}
	return arg, nil
}

// keyIn is the key of the issue ref names in full or by its link, in a project's own tracker or its scheduled one.
func keyIn(b *engine.Bound, ref string) (string, bool) {
	if namer, ok := b.Tracker.(adapter.IssueNamer); ok {
		if key, ok := namer.KeyIn(ref); ok {
			return key, true
		}
	}
	if namer, ok := b.Scheduled.(adapter.IssueNamer); ok {
		if key, ok := namer.KeyIn(ref); ok {
			return engine.HeldKey(key), true
		}
	}
	return "", false
}

// warnHold tells the agent when a comment carries a wait the supervisor won't act on as written.
func (s *session) warnHold(ctx context.Context, body string, checkJobs bool, w io.Writer) {
	for _, why := range core.HoldProblems(body) {
		fmt.Fprintln(w, "warning:", why)
	}
	h, ok := core.HoldIn(body)
	if !ok || !checkJobs {
		return
	}
	for _, c := range h.Conds {
		if c.Kind != core.CondJob {
			continue
		}
		if err := s.checkCond(ctx, c); err != nil {
			fmt.Fprintln(w, "warning:", err)
		}
	}
}

// alreadyMet is the error for a condition that has already been met.
type alreadyMet string

func (e alreadyMet) Error() string { return string(e) + ": no need to wait, carry on now" }

// checkCond fails a condition that names nothing, or one already met (so the agent carries on instead).
func (s *session) checkCond(ctx context.Context, c core.Cond) error {
	b := s.b
	if c.Project != "" {
		spec := s.cfg.Project(c.Project)
		if spec == nil {
			return fmt.Errorf("%s: no project here is called %s", c, c.Project)
		}
		other, err := bind(s.cfg, spec)
		if err != nil {
			return err
		}
		b = other
	}
	switch c.Kind {
	case core.CondPR:
		id, _ := strconv.Atoi(c.Ref)
		pr, err := b.Repo.PR(ctx, id)
		if err != nil {
			return fmt.Errorf("%s: couldn't read PR #%d: %w", c, id, err)
		}
		if pr.State != core.PROpen {
			return alreadyMet(fmt.Sprintf("PR #%d is already %s", id, pr.State))
		}
	case core.CondIssue:
		tracker, key, err := engine.TrackerFor(b.Tracker, b.Scheduled, c.Ref)
		if err != nil {
			return err
		}
		issue, err := tracker.Issue(ctx, key)
		if err != nil {
			return fmt.Errorf("%s: couldn't read issue %s: %w", c, c.Ref, err)
		}
		if !issue.Open && c.On == "closed" {
			// One transferred elsewhere, or a held one that has started, isn't open here either, but its work may
			// be still to come.
			closed, err := engine.IssueClosed(ctx, b.Tracker, b.Scheduled, c.Ref)
			if err != nil {
				return fmt.Errorf("%s: couldn't read issue %s: %w", c, c.Ref, err)
			}
			if closed {
				return alreadyMet(fmt.Sprintf("issue %s is already closed", c.Ref))
			}
		}
	case core.CondJob:
		names := engine.JobNames(b.Spec)
		if !slices.Contains(names, c.Ref) {
			if len(names) == 0 {
				return fmt.Errorf("%s: the project has no jobs", c)
			}
			return fmt.Errorf("%s: no job called %s (there are %s)", c, c.Ref, strings.Join(names, ", "))
		}
	}
	return nil
}
