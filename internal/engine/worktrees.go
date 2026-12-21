package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Oddsworth/open-supervisor/internal/logx"
	"github.com/Oddsworth/open-supervisor/internal/store"
	"github.com/Oddsworth/open-supervisor/internal/worktree"
)

// spareAge is how long a worktree no record holds is left before the sweep takes it, so one made by hand for
// an issue not claimed yet isn't taken from under whoever made it.
const spareAge = 24 * time.Hour

// SpareWorktree is an issue worktree the supervisor no longer needs: its issue is finished, or every PR it opened
// has merged or closed, or no record holds it (the issue was dropped, or finished long enough ago to be
// forgotten), and no agent task runs from it.
type SpareWorktree struct {
	Path string
	// Key is the issue, "" when no record holds it.
	Key string
	// Landed is an issue not finished yet whose PRs have all merged or closed: its agent may still want the
	// worktree, so it goes only with nothing in it that isn't pushed.
	Landed bool
}

// IssueWorktrees lists a project's issue worktrees (not the jobs' fresh checkouts), and of those the spare ones.
// stateDir is the project's, where its tasks are recorded.
func IssueWorktrees(dataDir, stateDir, project string, st *store.Store) (all []string, spare []SpareWorktree) {
	all, _ = filepath.Glob(filepath.Join(dataDir, "worktrees", project, "issue-*"))
	sort.Strings(all)
	held := map[string]*store.Record{}
	for _, r := range st.All() {
		held[worktree.Dir(dataDir, project, r.Key)] = r
	}
	for _, path := range all {
		if len(TasksWithin(stateDir, path)) > 0 {
			continue
		}
		switch r := held[path]; {
		case r == nil:
			spare = append(spare, SpareWorktree{Path: path})
		case r.State == store.Finished:
			spare = append(spare, SpareWorktree{Path: path, Key: r.Key})
		case landed(r):
			spare = append(spare, SpareWorktree{Path: path, Key: r.Key, Landed: true})
		}
	}
	return all, spare
}

// landed is an issue with PRs, every one merged or closed, whose agent isn't working or parked on a wait.
func landed(r *store.Record) bool {
	switch r.State {
	case store.Running, store.Manual, store.Scheduled:
		return false
	}
	if len(r.PRs) == 0 || len(r.Waits) > 0 {
		return false
	}
	for _, id := range r.PRs {
		if !slices.Contains(r.ClosedPRs, id) {
			return false
		}
	}
	return true
}

// SpareNames are the spare worktrees for people to read: "#12" for a finished issue, the folder for the rest.
func SpareNames(spare []SpareWorktree) string {
	var names []string
	for _, w := range spare {
		if w.Key != "" {
			names = append(names, refOf(w.Key))
		} else {
			names = append(names, filepath.Base(w.Path))
		}
	}
	return strings.Join(names, ", ")
}

// sweepWorktrees removes the project's spare worktrees (see RemoveSpare), and stops the processes left running from
// worktrees that are gone. The branches stay.
func (p *Project) sweepWorktrees() {
	_, spare := IssueWorktrees(p.hub.dataDir(), p.StateDir, p.Name, p.Store)
	RemoveSpare(p.Root, p.git.RemoteName(), spare, p.logf)
	ClearShelves(p.hub.dataDir(), p.Name, p.Store, p.logf)
	p.killOrphans()
}

// ShelfLife is how long the scratch folder of a finished issue's worktree is kept (worktree.Retire): long enough
// for a comment on the closed issue to bring its agent back to it.
var ShelfLife = 14 * 24 * time.Hour

// ClearShelves removes the scratch folders kept for removed worktrees (worktree.Shelf) whose issues are no longer
// held, or have been finished, or kept, for over ShelfLife, so nobody is likely to make their worktrees again.
func ClearShelves(dataDir, project string, st *store.Store, logf func(string, ...any)) {
	finished, live := map[string]bool{}, map[string]bool{}
	for _, r := range st.All() {
		shelf := worktree.Shelf(worktree.Dir(dataDir, project, r.Key))
		if r.State == store.Finished {
			finished[shelf] = true
		} else {
			live[shelf] = true
		}
	}
	shelves, _ := filepath.Glob(filepath.Join(dataDir, "worktrees", project, ".scratch", "issue-*"))
	for _, shelf := range shelves {
		if live[shelf] {
			continue
		}
		if finished[shelf] {
			if info, err := os.Stat(shelf); err == nil && time.Since(info.ModTime()) < ShelfLife {
				continue
			}
		}
		if err := os.RemoveAll(shelf); err != nil {
			logf("couldn't clear the kept scratch folder %s: %s", shelf, logx.ErrText(err))
			continue
		}
		logf("cleared the kept scratch folder %s", shelf)
	}
}

// RemoveSpare removes the spare worktrees that can go without losing work: those of finished issues, which
// removing at the finish missed; those of issues whose PRs have all landed, when everything on them is pushed;
// and those no record holds that have nothing uncommitted and have sat a day. It returns how many it removed.
func RemoveSpare(root, remote string, spare []SpareWorktree, logf func(string, ...any)) int {
	removed := 0
	for _, w := range spare {
		spec := worktree.Spec{Root: root, Remote: remote, Path: w.Path}
		if w.Key == "" && !idle(w.Path) {
			continue
		}
		if w.Landed {
			if lost, err := worktree.Unpushed(spec); err != nil || lost != "" {
				continue
			}
		}
		// A landed issue isn't over, so its agent may come back to what it kept in .local/; so may a finished
		// one's, brought back by a comment or a reopen. Only a worktree no record holds goes with its .local/.
		remove := worktree.Remove
		switch {
		case w.Landed:
			remove = worktree.Evict
		case w.Key != "":
			remove = worktree.Retire
		}
		if err := remove(spec); err != nil {
			logf("couldn't remove the spare worktree %s: %s", w.Path, logx.ErrText(err))
			continue
		}
		logf("removed the spare worktree %s", w.Path)
		removed++
	}
	return removed
}

// idle is a worktree untouched for spareAge with nothing uncommitted. One git can't read isn't.
func idle(path string) bool {
	info, err := os.Stat(path)
	if err != nil || time.Since(info.ModTime()) < spareAge {
		return false
	}
	out, err := exec.Command("git", "-C", path, "status", "--porcelain").Output()
	return err == nil && len(out) == 0
}
