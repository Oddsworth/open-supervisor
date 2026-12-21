package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/Oddsworth/open-supervisor/internal/adapter"
)

func init() {
	adapter.Register(adapter.Spec{Type: "test-host", Title: "Test host", Roles: []adapter.Role{adapter.RoleRepo, adapter.RoleTracker},
		Fields: []adapter.Field{{Key: "token", Label: "Token", Type: adapter.Secret, Required: true}}})
	adapter.Register(adapter.Spec{Type: "test-agent", Title: "Test agent", Roles: []adapter.Role{adapter.RoleAgent}})
}

func TestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	c := New(path)
	c.Settings.Agent = "claude"
	c.Connections["claude"] = &Connection{Type: "test-agent", Values: adapter.Values{"model": "opus"}}
	c.Connections["gh"] = &Connection{Type: "test-host", Values: adapter.Values{"token": "env:GH_TOKEN"}}
	c.Projects = []*Project{{Name: "site", Root: "~/Code/site", Repo: &Binding{Connection: "gh", Values: adapter.Values{"repo": "me/site"}}, Tracker: &Binding{Connection: "gh", Values: adapter.Values{}}}}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "model: opus") || !strings.Contains(string(data), "repo: me/site") {
		t.Fatalf("inline values weren't written flat:\n%s", data)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Connections["claude"].Values["model"] != "opus" || got.Projects[0].Repo.Values["repo"] != "me/site" || got.Projects[0].Repo.Connection != "gh" {
		t.Fatalf("%+v", got.Projects[0].Repo)
	}
	if got.Settings.MaxTurns != 4 || got.Settings.Labels.Claimed != "agent-in-progress" || !got.Settings.Jobs {
		t.Fatalf("defaults: %+v", got.Settings)
	}
}

func TestValidate(t *testing.T) {
	c := New("x.yaml")
	c.Settings.Agent = "gh"
	c.Connections["gh"] = &Connection{Type: "test-host", Values: adapter.Values{}}
	c.Connections["bad name"] = &Connection{Type: "nope", Values: adapter.Values{}}
	c.Projects = []*Project{{Name: "a", Root: "/x", Repo: &Binding{Connection: "missing"}, Tracker: &Binding{Connection: "gh"},
		Jobs: []Job{{Name: "j", Command: []string{"true"}, On: &JobTrigger{Branches: []string{"main"}}}}}}
	err := c.Validate()
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, want := range []string{"can't be a agent", "unknown type", "Token is required", `no connection named "missing"`, "names are letters", "job j: on needs events or webhook"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
}

func TestLabelsMerge(t *testing.T) {
	base := DefaultSettings().Labels
	l := Labels{Claimed: "claude-in-progress", Help: "claude needs help"}.Merge(base)
	if l.Claimed != "claude-in-progress" || l.Review != base.Review || len(l.Skip) != 3 || l.Status("help") != "claude needs help" {
		t.Fatalf("%+v", l)
	}
}

func TestSecrets(t *testing.T) {
	t.Setenv("OS_TEST_SECRET", "s3cret")
	if v, err := ResolveSecret("env:OS_TEST_SECRET"); err != nil || v != "s3cret" {
		t.Fatal(v, err)
	}
	if v, _ := ResolveSecret("https://example.com"); v != "https://example.com" {
		t.Fatal("a URL isn't a reference")
	}
	if v, err := ResolveSecret("cmd:echo hi"); err != nil || v != "hi" {
		t.Fatal(v, err)
	}
	if _, err := ResolveSecret("env:OS_TEST_UNSET"); err == nil {
		t.Fatal("an unset variable should fail")
	}
}

func TestLabelsAdmits(t *testing.T) {
	has := func(labels ...string) func(string) bool {
		return func(l string) bool {
			for _, x := range labels {
				if x == l {
					return true
				}
			}
			return false
		}
	}
	all := DefaultSettings().Labels
	if !all.Admits(has()) || all.Admits(has("backlog")) {
		t.Fatal("without require, everything but the skip labels is claimed")
	}
	only := Labels{Require: []string{"agent"}}.Merge(all)
	for _, c := range []struct {
		labels []string
		want   bool
	}{{nil, false}, {[]string{"agent"}, true}, {[]string{"agent", "backlog"}, false}, {[]string{"scheduled"}, true}, {[]string{"agent-in-progress"}, true}} {
		if got := only.Admits(has(c.labels...)); got != c.want {
			t.Errorf("Admits(%v) = %v; want %v", c.labels, got, c.want)
		}
	}
}

func TestGitFor(t *testing.T) {
	c := New("")
	p := &Project{Name: "a"}
	if g := c.GitFor(p); g.RemoteName() != "origin" || g.Sign {
		t.Fatalf("default: %+v", g)
	}
	c.Settings.Git = Git{Remote: "upstream"}
	p.Git = &Git{Sign: true}
	if g := c.GitFor(p); g.RemoteName() != "upstream" || !g.Sign {
		t.Fatalf("project over settings: %+v", g)
	}
}

func TestValidateLand(t *testing.T) {
	c := New("")
	c.Settings.Agent = "a"
	c.Connections["a"] = &Connection{Type: "nope"}
	c.Projects = []*Project{{Name: "p", Root: "/x", Repo: &Binding{Connection: "a"}, Sweep: Sweep{Land: "merge"}}}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), `sweep.land is push or pr, not "merge"`) {
		t.Fatalf("err: %v", err)
	}
}

func TestHost(t *testing.T) {
	c, err := Parse("x.yaml", []byte("settings:\n  host: { minutes: 2, disk: 80 }\n"))
	if err != nil {
		t.Fatal(err)
	}
	if load, memory, disk := c.Settings.Host.Thresholds(); c.Settings.Host.Minutes != 2 || load != 1.5 || memory != 90 || disk != 80 {
		t.Fatalf("host %+v: thresholds %v %v %v", c.Settings.Host, load, memory, disk)
	}
	c.Settings.Host.Memory = 120
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "settings.host") {
		t.Fatalf("err: %v", err)
	}
	// Off by default, and left out of a new config.
	if data, _ := yaml.Marshal(New("").Settings); strings.Contains(string(data), "host") {
		t.Errorf("a new config has a host block:\n%s", data)
	}
}

func TestAmbient(t *testing.T) {
	c := New(filepath.Join(t.TempDir(), "config.yaml"))
	if c.Settings.Ambient.Mode() != "direct" {
		t.Fatal("ambient sharing is on by default")
	}
	c.Settings.Ambient.On = true
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "settings.ambient") {
		t.Fatalf("on without a key: %v", err)
	}
	c.Settings.Ambient.Key = "env:OPENROUTER_API_KEY"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	a := c.Settings.Ambient.Settled()
	if a.Mode() != "ambient" || a.Model != "cloudflare/clef-omni" || a.Threshold != DefaultAmbientThreshold {
		t.Fatalf("settled %+v", a)
	}
	c.Settings.Ambient.Threshold = 1.5
	if err := c.Validate(); err == nil {
		t.Fatal("a threshold over 1 passed")
	}
}

func TestScheduledTracker(t *testing.T) {
	c := New("")
	c.Settings.Agent = "claude"
	c.Connections["claude"] = &Connection{Type: "test-agent", Values: adapter.Values{}}
	c.Connections["gh"] = &Connection{Type: "test-host", Values: adapter.Values{"token": "env:GH_TOKEN"}}
	p := &Project{Name: "site", Root: "~/Code/site", Repo: &Binding{Connection: "gh"}, Tracker: &Binding{Connection: "gh"},
		Scheduled: &Binding{Connection: "gh", Values: adapter.Values{"repo": "me/site-scheduled"}}}
	c.Projects = []*Project{p}
	if err := c.Validate(); err != nil {
		t.Fatalf("a scheduled tracker on a tracker connection: %v", err)
	}
	p.Scheduled.Connection = "claude"
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "scheduled") {
		t.Fatalf("a scheduled tracker on an agent: %v", err)
	}
	if got := c.Settings.MaxWait().Hours(); got != DefaultMaxWaitHours {
		t.Errorf("default max wait: %v", got)
	}
	c.Settings.MaxWaitHours = 72
	if got := c.Settings.MaxWait().Hours(); got != 72 {
		t.Errorf("max wait: %v", got)
	}
}
