package toolbelt

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestRootPath(t *testing.T) {
	top := t.TempDir()
	sub := filepath.Join(top, "pipeline", "lab")
	if err := os.MkdirAll(filepath.Join(sub, "run"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{filepath.Join(sub, "run.sh"), filepath.Join(sub, "run", "local.sh")} {
		if err := os.WriteFile(f, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name, dir string
		command   []string
		want      string
	}{
		{"written from the root", sub, []string{"sh", "pipeline/lab/run.sh"}, "pipeline/lab/run.sh"},
		{"the program itself", sub, []string{"pipeline/lab/run.sh", "--fast"}, "pipeline/lab/run.sh"},
		{"already at the root", top, []string{"sh", "pipeline/lab/run.sh"}, ""},
		{"there from the cwd", sub, []string{"sh", "run/local.sh"}, ""},
		{"a path from the cwd comes first", sub, []string{"sh", "run/local.sh", "pipeline/lab/run.sh"}, ""},
		{"nowhere", sub, []string{"sh", "missing/run.sh"}, ""},
		{"no paths", sub, []string{"make", "backfill"}, ""},
		{"flags and absolutes", sub, []string{"node", "--out=pipeline/lab/run.sh", filepath.Join(top, "pipeline/lab/run.sh")}, ""},
	}
	for _, c := range cases {
		if got := rootPath(c.dir, top, c.command); got != c.want {
			t.Errorf("%s: rootPath = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestCheckoutRoot(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	top := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", top).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	sub := filepath.Join(top, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := checkoutRoot(sub); !same(got, top) {
		t.Errorf("checkoutRoot = %q, want %q", got, top)
	}
	if got := checkoutRoot(t.TempDir()); got != "" && same(got, top) {
		t.Errorf("checkoutRoot outside the checkout = %q", got)
	}
}
