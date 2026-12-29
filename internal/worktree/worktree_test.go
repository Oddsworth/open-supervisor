package worktree

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=t@t", "-c", "user.name=t", "-c", "commit.gpgsign=false"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func TestSetupAndRemove(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "repo")
	_ = os.MkdirAll(root, 0o755)
	runGit(t, root, "init", "-q", "-b", "main")
	_ = os.WriteFile(filepath.Join(root, "lock.txt"), []byte("v1"), 0o644)
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "init")
	_ = os.WriteFile(filepath.Join(root, ".env"), []byte("A=1"), 0o644)
	var log strings.Builder
	spec := Spec{Root: root, Path: Dir(filepath.Join(dir, "data"), "demo", "PROJ-1"), Branch: "agent/issue-PROJ-1", Base: "main",
		Copy: []string{".env"}, Setup: "echo ran >> setup.log", SetupWhen: []string{"lock.txt"}, Log: &log}
	path, err := Setup(spec)
	if err != nil {
		t.Fatal(err, log.String())
	}
	if data, _ := os.ReadFile(filepath.Join(path, ".env")); string(data) != "A=1" {
		t.Fatal(".env wasn't copied")
	}
	if info, err := os.Stat(filepath.Join(path, Scratch)); err != nil || !info.IsDir() {
		t.Fatalf("no %s scratch folder in the new worktree: %v", Scratch, err)
	}
	if _, err := Setup(spec); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(path, "setup.log")); strings.Count(string(data), "ran") != 1 {
		t.Fatalf("setup ran %q; want once while the lockfile is unchanged", data)
	}
	if err := Remove(spec); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("the worktree is still there")
	}
	if out, _ := exec.Command("git", "-C", root, "branch", "--list", spec.Branch).Output(); !strings.Contains(string(out), spec.Branch) {
		t.Fatal("the branch went with the worktree")
	}
	if !Gone(root, path, spec.Branch) {
		t.Fatal("Gone = false for a worktree removed with its branch left")
	}
	if Gone(root, path, "agent/issue-never") {
		t.Fatal("Gone = true for an issue that never had a branch")
	}
}

func TestSetupSkippedWithoutWatchedFiles(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "repo")
	_ = os.MkdirAll(root, 0o755)
	runGit(t, root, "init", "-q", "-b", "main")
	_ = os.WriteFile(filepath.Join(root, "go.mod"), []byte("module x"), 0o644)
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "init")
	var log strings.Builder
	spec := Spec{Root: root, Path: Dir(filepath.Join(dir, "data"), "demo", "1"), Branch: "agent/issue-1", Base: "main",
		Setup: "exit 1", SetupWhen: []string{"pnpm-lock.yaml"}, Log: &log}
	if _, err := Setup(spec); err != nil {
		t.Fatalf("setup ran with none of its watched files in the checkout: %v", err)
	}
	_ = Remove(spec)
}

func TestRefresh(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "repo")
	_ = os.MkdirAll(root, 0o755)
	runGit(t, root, "init", "-q", "-b", "main")
	_ = os.WriteFile(filepath.Join(root, "go.mod"), []byte("module x"), 0o644)
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "init")
	_ = os.WriteFile(filepath.Join(root, ".env"), []byte("A=1"), 0o644)
	spec := Spec{Root: root, Path: Dir(filepath.Join(dir, "data"), "demo", "1"), Branch: "agent/issue-1", Base: "main",
		Copy: []string{".env"}, Setup: "echo ran >> setup.log"}
	Refresh(spec)
	if _, err := os.Stat(spec.Path); !os.IsNotExist(err) {
		t.Fatal("Refresh made a directory where there was no worktree")
	}
	path, err := Setup(spec)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(root, ".env"), []byte("A=1\nB=2"), 0o644)
	Refresh(spec)
	if data, _ := os.ReadFile(filepath.Join(path, ".env")); string(data) != "A=1\nB=2" {
		t.Fatalf(".env is %q; want the key added to the main checkout since setup", data)
	}
	if data, _ := os.ReadFile(filepath.Join(path, "setup.log")); strings.Count(string(data), "ran") != 1 {
		t.Fatalf("setup ran %q; want only from Setup", data)
	}
	_ = Remove(spec)
}

func TestFresh(t *testing.T) {
	dir := t.TempDir()
	origin, root, other := filepath.Join(dir, "origin.git"), filepath.Join(dir, "repo"), filepath.Join(dir, "other")
	runGit(t, dir, "init", "-q", "--bare", "-b", "main", origin)
	runGit(t, dir, "clone", "-q", origin, root)
	_ = os.WriteFile(filepath.Join(root, "a.txt"), []byte("v1"), 0o644)
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "one")
	runGit(t, root, "push", "-q", "origin", "HEAD:main")
	// A later commit pushed from elsewhere: the fresh checkout has it though the main checkout doesn't.
	runGit(t, dir, "clone", "-q", origin, other)
	_ = os.WriteFile(filepath.Join(other, "a.txt"), []byte("v2"), 0o644)
	runGit(t, other, "commit", "-qam", "two")
	runGit(t, other, "push", "-q", "origin", "HEAD:main")
	_ = os.WriteFile(filepath.Join(root, ".env"), []byte("A=1"), 0o644)
	var log strings.Builder
	spec := Spec{Root: root, Path: filepath.Join(dir, "data", "job-1"), Base: "main", Copy: []string{".env"}, Setup: "echo ran >> setup.log", Log: &log}
	path, err := Fresh(spec)
	if err != nil {
		t.Fatal(err, log.String())
	}
	if data, _ := os.ReadFile(filepath.Join(path, "a.txt")); string(data) != "v2" {
		t.Errorf("a.txt = %q; want the remote head's", data)
	}
	if data, _ := os.ReadFile(filepath.Join(path, ".env")); string(data) != "A=1" {
		t.Error(".env wasn't copied")
	}
	if _, err := os.Stat(filepath.Join(path, Scratch)); err != nil {
		t.Errorf("no %s scratch folder: %v", Scratch, err)
	}
	if data, _ := os.ReadFile(filepath.Join(path, "setup.log")); string(data) != "ran\n" {
		t.Errorf("setup.log = %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(data) != "v1" {
		t.Error("the main checkout moved")
	}
	if err := Remove(spec); err != nil {
		t.Fatal(err)
	}
	if out, _ := exec.Command("git", "-C", root, "worktree", "list").Output(); strings.Contains(string(out), "job-1") {
		t.Errorf("worktree still listed: %s", out)
	}
}

func TestSetupFromAnotherRemote(t *testing.T) {
	dir := t.TempDir()
	upstream, root := filepath.Join(dir, "upstream.git"), filepath.Join(dir, "repo")
	runGit(t, dir, "init", "-q", "--bare", "-b", "main", upstream)
	runGit(t, dir, "clone", "-q", "-o", "upstream", upstream, root)
	_ = os.WriteFile(filepath.Join(root, "a.txt"), []byte("v1"), 0o644)
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "one")
	runGit(t, root, "push", "-q", "upstream", "HEAD:main", "HEAD:refs/heads/agent/issue-2")
	var log strings.Builder
	spec := Spec{Root: root, Remote: "upstream", Path: filepath.Join(dir, "data", "issue-2"), Branch: "agent/issue-2", Base: "main", Log: &log}
	path, err := Setup(spec)
	if err != nil {
		t.Fatal(err, log.String())
	}
	if strings.Contains(log.String(), "fetch failed") {
		t.Fatalf("fetched from origin: %s", log.String())
	}
	if out, _ := exec.Command("git", "-C", path, "rev-parse", "--abbrev-ref", "@{upstream}").Output(); strings.TrimSpace(string(out)) != "upstream/agent/issue-2" {
		t.Fatalf("tracks %q", out)
	}
}

func TestCatchUp(t *testing.T) {
	dir := t.TempDir()
	origin := filepath.Join(dir, "origin.git")
	root := filepath.Join(dir, "repo")
	other := filepath.Join(dir, "other")
	runGit(t, dir, "init", "-q", "--bare", "-b", "main", origin)
	runGit(t, dir, "clone", "-q", origin, root)
	runGit(t, root, "checkout", "-q", "-b", "main")
	write := func(dir, name, body string) { _ = os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644) }
	write(root, "a.txt", "v1")
	write(root, "b.txt", "v1")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "one")
	runGit(t, root, "push", "-q", "origin", "main")
	runGit(t, dir, "clone", "-q", origin, other)
	push := func(name, body string) {
		write(other, name, body)
		runGit(t, other, "commit", "-qam", "change "+name)
		runGit(t, other, "push", "-q", "origin", "main")
	}
	spec := Spec{Root: root, Base: "main"}

	if got := CatchUp(spec); got != (Sync{}) {
		t.Errorf("up to date: %+v", got)
	}
	// An uncommitted change the update doesn't touch stays, and the checkout catches up.
	push("a.txt", "v2")
	push("a.txt", "v3")
	write(root, "b.txt", "mine")
	if got := CatchUp(spec); got != (Sync{Updated: 2}) {
		t.Errorf("dirty elsewhere: %+v", got)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(data) != "v3" {
		t.Errorf("a.txt = %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "b.txt")); string(data) != "mine" {
		t.Errorf("the uncommitted change went: %q", data)
	}
	// One it touches stops it.
	push("b.txt", "v2")
	if got := CatchUp(spec); got.Updated != 0 || got.Behind != 1 || !strings.Contains(got.Stale, "uncommitted") {
		t.Errorf("dirty in the way: %+v", got)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "b.txt")); string(data) != "mine" {
		t.Errorf("the uncommitted change went: %q", data)
	}
	runGit(t, root, "checkout", "-q", "--", "b.txt")
	// Another branch is left be.
	runGit(t, root, "checkout", "-q", "-b", "feature")
	if got := CatchUp(spec); got.Behind != 1 || got.Stale != "on feature, not main" {
		t.Errorf("on a branch: %+v", got)
	}
	if got := Behind(Spec{Root: root, Base: "main"}); got.Behind != 1 || got.Stale != "" {
		t.Errorf("Behind: %+v", got)
	}
	runGit(t, root, "checkout", "-q", "main")
	if got := CatchUp(spec); got != (Sync{Updated: 1}) {
		t.Errorf("back on main: %+v", got)
	}
	// Nor is a branch with commits of its own.
	write(root, "c.txt", "local")
	runGit(t, root, "add", "c.txt")
	runGit(t, root, "commit", "-qm", "local")
	push("a.txt", "v4")
	if got := CatchUp(spec); got.Behind != 1 || got.Stale != "main has commits origin/main doesn't" {
		t.Errorf("diverged: %+v", got)
	}
	// No remote, nothing to catch up with.
	if got := CatchUp(Spec{Root: root, Remote: "upstream"}); got != (Sync{}) {
		t.Errorf("no remote: %+v", got)
	}
}

func TestUnpushed(t *testing.T) {
	dir := t.TempDir()
	upstream, root := filepath.Join(dir, "upstream.git"), filepath.Join(dir, "repo")
	runGit(t, dir, "init", "-q", "--bare", "-b", "main", upstream)
	runGit(t, dir, "clone", "-q", upstream, root)
	_ = os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".local/\n"), 0o644)
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "one")
	runGit(t, root, "push", "-q", "origin", "HEAD:main")
	spec := Spec{Root: root, Path: filepath.Join(dir, "data", "issue-3"), Branch: "agent/issue-3", Base: "main"}
	if lost, err := Unpushed(spec); err != nil || lost != "" {
		t.Fatalf("no worktree: %q, %v", lost, err)
	}
	path, err := Setup(spec)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(path, ".local"), 0o755)
	_ = os.WriteFile(filepath.Join(path, ".local", "notes.md"), []byte("x"), 0o644)
	if lost, err := Unpushed(spec); err != nil || lost != "" {
		t.Fatalf("fresh worktree with scratch files: %q, %v", lost, err)
	}
	_ = os.WriteFile(filepath.Join(path, "b.txt"), []byte("x"), 0o644)
	if lost, _ := Unpushed(spec); !strings.Contains(lost, "uncommitted") {
		t.Fatalf("a new file: %q", lost)
	}
	runGit(t, path, "add", ".")
	runGit(t, path, "commit", "-qm", "two")
	if lost, _ := Unpushed(spec); !strings.Contains(lost, "1 commit") {
		t.Fatalf("an unpushed commit: %q", lost)
	}
	runGit(t, path, "push", "-q", "origin", "HEAD:agent/issue-3")
	if lost, err := Unpushed(spec); err != nil || lost != "" {
		t.Fatalf("pushed: %q, %v", lost, err)
	}
}

func TestSetupRefusesAFullDisk(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "repo")
	_ = os.MkdirAll(root, 0o755)
	runGit(t, root, "init", "-q", "-b", "main")
	_ = os.WriteFile(filepath.Join(root, "a.txt"), []byte("12345"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "b.txt"), []byte("123"), 0o644)
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "init")
	if got := checkoutSize(root, "main"); got != 8 {
		t.Fatalf("checkoutSize = %d, want 8", got)
	}
	spec := Spec{Root: root, Path: Dir(filepath.Join(dir, "data"), "demo", "1"), Branch: "agent/issue-1", Base: "main", Disk: 90}
	if _, err := Setup(spec); err != nil {
		t.Fatalf("a disk with room refused: %v", err)
	}
	_ = Remove(spec)
	// Keeping all but a byte of the disk free can't be met.
	old := MaxReserve
	MaxReserve = 1 << 62
	defer func() { MaxReserve = old }()
	spec.Disk = 1e-12
	_, err := Setup(spec)
	var noRoom *NoRoom
	if !errors.As(err, &noRoom) {
		t.Fatalf("Setup on a full disk = %v, want NoRoom", err)
	}
	if noRoom.Need != 8 || !strings.Contains(err.Error(), "not enough disk space") {
		t.Fatalf("NoRoom = %+v (%v)", noRoom, err)
	}
	if _, err := os.Stat(spec.Path); !os.IsNotExist(err) {
		t.Fatal("a refused worktree was made anyway")
	}
}

func TestSetupClearsAHalfMadeWorktree(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "repo")
	_ = os.MkdirAll(root, 0o755)
	runGit(t, root, "init", "-q", "-b", "main")
	_ = os.WriteFile(filepath.Join(root, "a.txt"), []byte("a"), 0o644)
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "init")
	// Whatever made git fail, no folder is left to be reused as if it were whole.
	spec := Spec{Root: root, Path: Dir(filepath.Join(dir, "data"), "demo", "2"), Branch: "agent/issue-2", Base: "nope"}
	if _, err := Setup(spec); err == nil {
		t.Fatal("Setup from a missing base passed")
	}
	if _, err := os.Stat(spec.Path); !os.IsNotExist(err) {
		t.Fatal("the failed worktree was left behind")
	}
}

func TestSetupReplacesAFolderThatIsNoCheckout(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "repo")
	_ = os.MkdirAll(root, 0o755)
	runGit(t, root, "init", "-q", "-b", "main")
	_ = os.WriteFile(filepath.Join(root, "lock.txt"), []byte("v1"), 0o644)
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "init")
	_ = os.WriteFile(filepath.Join(root, ".env"), []byte("A=1"), 0o644)
	spec := Spec{Root: root, Path: Dir(filepath.Join(dir, "data"), "demo", "3"), Branch: "agent/issue-3", Base: "main",
		Copy: []string{".env"}, Setup: "echo ran >> setup.log", SetupWhen: []string{"lock.txt"}}
	if _, err := Setup(spec); err != nil {
		t.Fatal(err)
	}
	// The checkout goes, its registration stays, and the folder comes back with only what was copied or cached.
	_ = os.RemoveAll(spec.Path)
	_ = os.MkdirAll(filepath.Join(spec.Path, "node_modules", ".vite"), 0o755)
	_ = os.WriteFile(filepath.Join(spec.Path, ".env"), []byte("A=1"), 0o644)
	path, err := Setup(spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(path, "lock.txt")); err != nil {
		t.Fatal("Setup reused a folder with no checkout in it")
	}
	if data, _ := os.ReadFile(filepath.Join(path, "setup.log")); !strings.Contains(string(data), "ran") {
		t.Fatal("setup didn't run in the new checkout")
	}
}

func TestSetupLeavesABrokenCheckout(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "repo")
	_ = os.MkdirAll(root, 0o755)
	runGit(t, root, "init", "-q", "-b", "main")
	_ = os.WriteFile(filepath.Join(root, "a.txt"), []byte("a"), 0o644)
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "init")
	spec := Spec{Root: root, Path: Dir(filepath.Join(dir, "data"), "demo", "4"), Branch: "agent/issue-4", Base: "main"}
	_ = os.MkdirAll(spec.Path, 0o755)
	_ = os.WriteFile(filepath.Join(spec.Path, ".git"), []byte("gitdir: "+filepath.Join(dir, "nowhere")+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(spec.Path, "work.txt"), []byte("uncommitted"), 0o644)
	if _, err := Setup(spec); err == nil {
		t.Fatal("Setup passed over a checkout git can't use")
	}
	if _, err := os.Stat(filepath.Join(spec.Path, "work.txt")); err != nil {
		t.Fatal("Setup cleared a folder that may hold uncommitted work")
	}
}

func TestEvictKeepsScratchForSetup(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "repo")
	_ = os.MkdirAll(root, 0o755)
	runGit(t, root, "init", "-q", "-b", "main")
	_ = os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".local/\n"), 0o644)
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "init")
	spec := Spec{Root: root, Path: Dir(filepath.Join(dir, "data"), "demo", "7"), Branch: "agent/issue-7", Base: "main"}
	path, err := Setup(spec)
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(path, Scratch, "w", "deck.py")
	_ = os.MkdirAll(filepath.Dir(script), 0o755)
	_ = os.WriteFile(script, []byte("print(1)"), 0o644)
	if err := Evict(spec); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("the evicted worktree is still there")
	}
	if !Kept(path) {
		t.Fatal("Kept says nothing was kept from the evicted worktree")
	}
	if _, err := Setup(spec); err != nil {
		t.Fatal(err)
	}
	if Kept(path) {
		t.Fatal("Kept still says so once Setup has put the scratch folder back")
	}
	if data, err := os.ReadFile(script); err != nil || string(data) != "print(1)" {
		t.Fatalf("the scratch file didn't come back with the worktree: %q %v", data, err)
	}
	if _, err := os.Stat(Shelf(path)); !os.IsNotExist(err) {
		t.Fatal("the shelf is still there once its scratch folder is back")
	}
	// Remove is for an issue that's over: the scratch folder goes, and Setup doesn't bring it back.
	if err := Evict(spec); err != nil {
		t.Fatal(err)
	}
	if err := Remove(spec); err != nil {
		t.Fatal(err)
	}
	if Kept(path) {
		t.Fatal("Remove left the kept scratch folder behind")
	}
	if _, err := Setup(spec); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(script); !os.IsNotExist(err) {
		t.Fatal("a removed worktree's scratch file came back")
	}
}

// Retire keeps a finished issue's scratch folder for a later comment to bring back, in place of an older one.
func TestRetireKeepsTheNewestScratch(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "repo")
	_ = os.MkdirAll(root, 0o755)
	runGit(t, root, "init", "-q", "-b", "main")
	_ = os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".local/\n"), 0o644)
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "init")
	spec := Spec{Root: root, Path: Dir(filepath.Join(dir, "data"), "demo", "7"), Branch: "agent/issue-7", Base: "main"}
	path, err := Setup(spec)
	if err != nil {
		t.Fatal(err)
	}
	// A shelf left from before, which Setup didn't restore because the worktree had a .local/ of its own.
	_ = os.MkdirAll(Shelf(path), 0o755)
	_ = os.WriteFile(filepath.Join(Shelf(path), "old"), []byte("old"), 0o644)
	_ = os.WriteFile(filepath.Join(path, Scratch, "deck.py"), []byte("print(1)"), 0o644)
	if err := Retire(spec); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("the retired worktree is still there")
	}
	if _, err := os.Stat(filepath.Join(Shelf(path), "old")); !os.IsNotExist(err) {
		t.Fatal("the older shelf wasn't replaced")
	}
	if info, err := os.Stat(Shelf(path)); err != nil || time.Since(info.ModTime()) > time.Minute {
		t.Fatalf("the shelf isn't stamped with when it was kept: %v", err)
	}
	if _, err := Setup(spec); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(path, Scratch, "deck.py")); err != nil || string(data) != "print(1)" {
		t.Fatalf("the scratch file didn't come back with the worktree: %q %v", data, err)
	}
}

// An issue that carries on after its PR merged finds its branch deleted on the remote: setup drops the stale
// tracking ref, says so, and leaves every other ref alone.
func TestSetupAfterTheRemoteBranchIsDeleted(t *testing.T) {
	const branch, tracking = "agent/issue-4", "refs/remotes/origin/agent/issue-4"
	rev := func(t *testing.T, dir, ref string) string {
		t.Helper()
		out, err := git(dir, "rev-parse", ref)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	// start is an issue whose branch was pushed, and another branch, both then deleted on the remote from elsewhere.
	start := func(t *testing.T) (Spec, *strings.Builder) {
		t.Helper()
		dir, root, other := fetchRepo(t)
		log := &strings.Builder{}
		spec := Spec{Root: root, Path: filepath.Join(dir, "data", "issue-4"), Branch: branch, Base: "main", Log: log}
		if _, err := Setup(spec); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(spec.Path, "b.txt"), []byte("x"), 0o644)
		runGit(t, spec.Path, "add", ".")
		runGit(t, spec.Path, "commit", "-qm", "two")
		runGit(t, spec.Path, "push", "-q", "origin", branch, branch+":mine")
		if _, err := Setup(spec); err != nil {
			t.Fatal(err)
		}
		if !refExists(root, tracking) || strings.Contains(log.String(), "is gone") {
			t.Fatalf("setup took a branch the remote has for a deleted one: %s", log)
		}
		runGit(t, other, "push", "-q", "origin", "--delete", branch, "mine")
		return spec, log
	}

	t.Run("with the local branch", func(t *testing.T) {
		spec, log := start(t)
		work := rev(t, spec.Root, branch)
		// The other branch held the same commits; without its ref only the deleted one says they were pushed.
		runGit(t, spec.Root, "update-ref", "-d", "refs/remotes/origin/mine")
		// The second setup, with the ref already dropped, still says the branch is gone.
		for range 2 {
			log.Reset()
			if _, err := Setup(spec); err != nil {
				t.Fatal(err)
			}
			if refExists(spec.Root, tracking) {
				t.Fatal("the deleted branch's tracking ref is still there")
			}
			if !strings.Contains(log.String(), "the remote branch "+branch+" is gone") {
				t.Fatalf("setup didn't say the branch is gone: %s", log)
			}
		}
		if got := rev(t, spec.Path, "HEAD"); got != work {
			t.Fatalf("the worktree is at %s; want the local branch's %s", got, work)
		}
		// What was pushed before the branch was deleted isn't lost with the worktree; what came after is.
		if lost, err := Unpushed(spec); err != nil || lost != "" {
			t.Fatalf("commits pushed before the branch was deleted: %q, %v", lost, err)
		}
		runGit(t, spec.Path, "commit", "-q", "--allow-empty", "-m", "three")
		if lost, _ := Unpushed(spec); !strings.Contains(lost, "1 commit") {
			t.Fatalf("a commit made since: %q", lost)
		}
		runGit(t, spec.Path, "push", "-q", "origin", branch)
		log.Reset()
		if _, err := Setup(spec); err != nil {
			t.Fatal(err)
		}
		if !refExists(spec.Root, tracking) || strings.Contains(log.String(), "is gone") {
			t.Fatalf("setup took the branch pushed again for a deleted one: %s", log)
		}
	})

	t.Run("without the local branch", func(t *testing.T) {
		spec, log := start(t)
		if err := Remove(spec); err != nil {
			t.Fatal(err)
		}
		runGit(t, spec.Root, "branch", "-q", "-D", branch)
		if _, err := Setup(spec); err != nil {
			t.Fatal(err)
		}
		if got, base := rev(t, spec.Path, "HEAD"), rev(t, spec.Root, "origin/main"); got != base {
			t.Fatalf("the worktree starts from %s; want the base branch's %s", got, base)
		}
		if refExists(spec.Root, tracking) || !strings.Contains(log.String(), "is gone") {
			t.Fatalf("the deleted branch's tracking ref is still there, or setup didn't say: %s", log)
		}
		if !refExists(spec.Root, "refs/remotes/origin/mine") {
			t.Fatal("setup dropped another branch's tracking ref")
		}
	})

	t.Run("when the remote can't be reached", func(t *testing.T) {
		spec, log := start(t)
		runGit(t, spec.Root, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "nowhere.git"))
		if _, err := Setup(spec); err != nil {
			t.Fatal(err)
		}
		// The lookup failing on its own, after a fetch that worked.
		spec.dropDeleted()
		if !refExists(spec.Root, tracking) || strings.Contains(log.String(), "is gone") {
			t.Fatalf("setup took a failed lookup for a deleted branch: %s", log)
		}
	})
}
