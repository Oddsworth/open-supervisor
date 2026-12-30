package core

import (
	"strings"
	"testing"
	"time"
)

func TestParseCond(t *testing.T) {
	cases := map[string]string{
		"pr:1257":                "pr:1257:merged",
		"pr:#12:closed":          "pr:12:closed",
		"pr:club/88:merged":      "pr:club/88:merged",
		"issue:PROJ-12":          "issue:PROJ-12:closed",
		"issue:12:review":        "issue:12:review",
		"Issue:club/#4:finished": "issue:club/4:finished",
		"job:backup":             "job:backup",
		"job:club/nightly-sync":  "job:club/nightly-sync",
	}
	for in, want := range cases {
		c, err := ParseCond(in)
		if err != nil || c.String() != want {
			t.Errorf("%q: got %q %v, want %q", in, c, err, want)
		}
		if back, err := ParseCond(c.String()); err != nil || back != c {
			t.Errorf("%q doesn't read back: %+v %v", c, back, err)
		}
	}
	for _, bad := range []string{"", "pr", "pr:abc", "pr:12:open", "issue:12:started", "job:backup:ok", "branch:main", "pr:/12", "pr:1:2:3"} {
		if _, err := ParseCond(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestHoldIn(t *testing.T) {
	h, ok := HoldIn("Waiting on the schema PR.\n\n<!-- waitFor: pr:1257:merged issue:club/12:review; until 2026-10-25T09:00Z -->")
	if !ok || len(h.Conds) != 2 || h.Until == nil || h.Until.Format(time.RFC3339) != "2026-10-25T09:00:00Z" {
		t.Fatalf("waitFor: %+v %v", h, ok)
	}
	if h.Conds[1] != (Cond{Kind: CondIssue, Project: "club", Ref: "12", On: "review"}) {
		t.Errorf("second condition: %+v", h.Conds[1])
	}
	if got, _ := HoldIn("[waitFor: job:backup]"); len(got.Conds) != 1 || got.Until != nil {
		t.Errorf("bracketed: %+v", got)
	}
	// The last marker wins, whichever kind.
	if got, _ := HoldIn("<!-- waitFor: pr:1 --> then <!-- runAt: 2026-10-25T09:00Z -->"); len(got.Conds) != 0 || got.Until == nil {
		t.Errorf("runAt after waitFor: %+v", got)
	}
	if got, _ := HoldIn("<!-- runAt: 2026-10-25T09:00Z --> then <!-- waitFor: cancel -->"); !got.Cancel {
		t.Errorf("cancel: %+v", got)
	}
	// A bad marker is skipped, not taken as an empty wait.
	if got, ok := HoldIn("<!-- waitFor: pr:1 --> <!-- waitFor: nonsense -->"); !ok || len(got.Conds) != 1 {
		t.Errorf("bad marker: %+v %v", got, ok)
	}
	if got, ok := HoldIn("<!-- waitFor: all issue:2307 issue:2308 -->"); !ok || !got.All || len(got.Conds) != 2 {
		t.Errorf("all: %+v %v", got, ok)
	}
	for _, h := range []Hold{{Conds: h.Conds, Until: h.Until}, {Conds: h.Conds, All: true, Until: h.Until}, {Conds: h.Conds, All: true}, {Until: h.Until}, {Conds: h.Conds[:1]}, {Cancel: true}} {
		back, ok := HoldIn("<!-- " + h.Spec() + " -->")
		if !ok || back.Spec() != h.Spec() {
			t.Errorf("%q doesn't read back: %+v", h.Spec(), back)
		}
	}
}

func TestHoldWithASpacedJobName(t *testing.T) {
	h, ok := HoldIn("<!-- waitFor: all job:automated bets reconcile pr:12 job:club/nightly  sync; until 2026-11-23T06:00Z -->")
	if !ok || !h.All || len(h.Conds) != 3 || h.Until == nil {
		t.Fatalf("got %+v %v", h, ok)
	}
	if h.Conds[0].Ref != "automated bets reconcile" || h.Conds[1].Ref != "12" || h.Conds[2] != (Cond{Kind: CondJob, Project: "club", Ref: "nightly  sync"}) {
		t.Errorf("conditions: %+v", h.Conds)
	}
	if !h.Conds[0].Meets(Fact{Kind: CondJob, Project: "p", Ref: "automated bets reconcile", On: "ok"}, "p") {
		t.Error("the job's run doesn't meet the wait")
	}
	for _, spec := range []Hold{{Conds: h.Conds[:1], Until: h.Until}, {Conds: h.Conds, All: true}} {
		if err := spec.Readable(); err != nil {
			t.Errorf("%q: %v", spec.Spec(), err)
		}
	}
	if got := HoldProblems("<!-- waitFor: job:automated bets reconcile; until 2026-11-23T06:00Z -->"); len(got) != 0 {
		t.Errorf("problems: %v", got)
	}
}

func TestUnreadableHoldKeepsItsTimeAndSaysWhy(t *testing.T) {
	body := "<!-- waitFor: pr:1 nonsense; until 2026-11-23T06:00Z -->"
	h, ok := HoldIn(body)
	if !ok || len(h.Conds) != 0 || h.Until == nil {
		t.Fatalf("got %+v %v", h, ok)
	}
	if got := HoldProblems(body); len(got) != 1 || !strings.Contains(got[0], "only its time") {
		t.Errorf("problems: %v", got)
	}
	if got := HoldProblems("<!-- waitFor: nonsense -->"); len(got) != 1 || !strings.Contains(got[0], "ignored") {
		t.Errorf("no time: %v", got)
	}
	if _, ok := HoldIn("<!-- waitFor: issue:12 stray -->"); ok {
		t.Error("a stray word after an issue was accepted")
	}
	for _, name := range []string{"a;b", "a]b", "a>b", "reconcile pr:1"} {
		if err := (Hold{Conds: []Cond{{Kind: CondJob, Ref: name}}}).Readable(); err == nil {
			t.Errorf("job %q passed as readable", name)
		}
	}
}

func TestHoldDescribe(t *testing.T) {
	at := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	cs := []Cond{{Kind: CondIssue, Ref: "2307", On: "closed"}, {Kind: CondIssue, Ref: "2308", On: "closed"}}
	if got := (Hold{Conds: cs, Until: &at}).Describe(); got != "#2307 to close, or #2308 to close, or 25 Oct 2026 09:00 UTC" {
		t.Errorf("any: %q", got)
	}
	if got := (Hold{Conds: cs, All: true, Until: &at}).Describe(); got != "#2307 to close, and #2308 to close, or 25 Oct 2026 09:00 UTC at the latest" {
		t.Errorf("all: %q", got)
	}
}

func TestMeets(t *testing.T) {
	merged := Cond{Kind: CondPR, Ref: "12", On: "merged"}
	if !merged.Meets(Fact{Kind: CondPR, Project: "web", Ref: "12", On: "merged"}, "web") {
		t.Error("the merge")
	}
	if !merged.Meets(Fact{Kind: CondPR, Project: "web", Ref: "12", On: "closed"}, "web") {
		t.Error("a PR closed unmerged ends a wait for its merge")
	}
	if merged.Meets(Fact{Kind: CondPR, Project: "api", Ref: "12", On: "merged"}, "web") {
		t.Error("another project's PR #12")
	}
	other := Cond{Kind: CondIssue, Project: "club", Ref: "PROJ-3", On: "review"}
	if !other.Meets(Fact{Kind: CondIssue, Project: "club", Ref: "proj-3", On: "review"}, "web") {
		t.Error("another project's issue reaching review")
	}
	if other.Meets(Fact{Kind: CondIssue, Project: "club", Ref: "PROJ-3", On: "building"}, "web") {
		t.Error("the wrong state")
	}
}

func TestWaitOnAHeldIssueReadsBackAndSaysWhatItWasOpenedAs(t *testing.T) {
	c, err := ParseCond("issue:club/scheduled#77")
	if err != nil || c != (Cond{Kind: CondIssue, Project: "club", Ref: "scheduled#77", On: "closed"}) {
		t.Fatalf("got %+v %v", c, err)
	}
	if err := (Hold{Conds: []Cond{c}}).Readable(); err != nil {
		t.Error(err)
	}
	if c.Meets(Fact{Kind: CondIssue, Project: "club", Ref: "77", On: "closed"}, "web") {
		t.Error("the project's own #77 met it")
	}
	if got := (Fact{Kind: CondIssue, Project: "club", Ref: "90", On: "closed"}).Describe(c); got != "#90 (opened for scheduled#77) in club was closed" {
		t.Errorf("described as %q", got)
	}
}
