package toolbelt

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Oddsworth/open-supervisor/internal/adapter"
	"github.com/Oddsworth/open-supervisor/internal/config"
	"github.com/Oddsworth/open-supervisor/internal/core"
	"github.com/Oddsworth/open-supervisor/internal/engine"
)

type stubTracker struct {
	adapter.Tracker
	issues map[string]core.Issue
}

func (t stubTracker) Issue(_ context.Context, key string) (core.Issue, error) {
	return t.issues[key], nil
}

func (t stubTracker) IssueURL(key string) string { return "https://stub/issues/" + key }

func TestWaitOnATransferredIssueIsNotAlreadyMet(t *testing.T) {
	tr := stubTracker{issues: map[string]core.Issue{"1": {Key: "1", Moved: &core.Moved{Key: "4", URL: "https://sched/issues/4", Open: true}}}}
	s := &session{b: &engine.Bound{Spec: &config.Project{Name: "web"}, Tracker: tr}, cfg: config.New("")}
	if h, err := s.holdFor(context.Background(), []string{"issue:1"}, false, ""); err != nil || len(h.Conds) != 1 {
		t.Errorf("got %+v %v, want a wait on #1", h, err)
	}
}

func TestHoldForAllLeavesOutWhatHasHappened(t *testing.T) {
	tr := stubTracker{issues: map[string]core.Issue{"1": {Key: "1", Open: false}, "2": {Key: "2", Open: true}, "3": {Key: "3", Open: false}}}
	s := &session{b: &engine.Bound{Spec: &config.Project{Name: "web"}, Tracker: tr}, cfg: config.New("")}
	ctx := context.Background()
	// Any of them: one already closed means there's nothing to wait for.
	if _, err := s.holdFor(ctx, []string{"issue:1", "issue:2"}, false, ""); err == nil || !strings.Contains(err.Error(), "already closed") {
		t.Errorf("any: %v", err)
	}
	h, err := s.holdFor(ctx, []string{"issue:1", "issue:2"}, true, "")
	if err != nil || !h.All || len(h.Conds) != 1 || h.Conds[0].Ref != "2" {
		t.Errorf("all: %+v %v", h, err)
	}
	if _, err := s.holdFor(ctx, []string{"issue:1", "issue:3"}, true, ""); err == nil || !strings.Contains(err.Error(), "all of it has happened already") {
		t.Errorf("all met: %v", err)
	}
}

type namedTracker struct {
	adapter.Tracker
	name string
}

func (t namedTracker) Describe() string { return t.name }

func TestHeldIssueOpensInTheScheduledTrackerWhenThereIsOne(t *testing.T) {
	own, sched := namedTracker{name: "own"}, namedTracker{name: "sched"}
	s := &session{b: &engine.Bound{Spec: &config.Project{Name: "web"}, Tracker: own}, cfg: config.New("")}
	if in, labels := s.heldIn(); in.Describe() != "own" || len(labels) != 1 || labels[0] != "scheduled" {
		t.Errorf("without a scheduled tracker: %s %v", in.Describe(), labels)
	}
	s.b.Scheduled = sched
	if in, labels := s.heldIn(); in.Describe() != "sched" || len(labels) != 0 {
		t.Errorf("with a scheduled tracker: %s %v", in.Describe(), labels)
	}
}

func TestLongWaitOnATimeAloneIsRefusedWithAScheduledTracker(t *testing.T) {
	s := &session{b: &engine.Bound{Spec: &config.Project{Name: "web"}, Tracker: namedTracker{}}, cfg: config.New("")}
	far := time.Now().Add(72 * time.Hour)
	near := time.Now().Add(24 * time.Hour)
	cond := []core.Cond{{Kind: core.CondPR, Ref: "5", On: "merged"}}
	// No scheduled tracker: as before, any time will do.
	if err := s.notTooLong(core.Hold{Until: &far}); err != nil {
		t.Errorf("without a scheduled tracker: %v", err)
	}
	s.b.Scheduled = namedTracker{}
	if err := s.notTooLong(core.Hold{Until: &far}); err == nil || !strings.Contains(err.Error(), "more than 48 hours away") || !strings.Contains(err.Error(), "agent issue create") {
		t.Errorf("72 hours on a time alone: %v", err)
	}
	if err := s.notTooLong(core.Hold{Until: &near}); err != nil {
		t.Errorf("24 hours: %v", err)
	}
	if err := s.notTooLong(core.Hold{Conds: cond, Until: &far}); err != nil {
		t.Errorf("a condition capped by a time: %v", err)
	}
	s.cfg.Settings.MaxWaitHours = 100
	if err := s.notTooLong(core.Hold{Until: &far}); err != nil {
		t.Errorf("with the limit raised to 100 hours: %v", err)
	}
}

// siteTracker names its issues <name>#<key> or https://<name>/issues/<key>, and holds some.
type siteTracker struct {
	stubTracker
	name string
}

func (t siteTracker) Describe() string { return t.name }

func (t siteTracker) IssueURL(key string) string { return "https://" + t.name + "/issues/" + key }

func (t siteTracker) KeyIn(ref string) (string, bool) {
	if key, ok := strings.CutPrefix(ref, t.name+"#"); ok {
		return key, true
	}
	return strings.CutPrefix(ref, "https://"+t.name+"/issues/")
}

func TestWaitOnAHeldIssueIsNotOnTheProjectsOwnWithItsNumber(t *testing.T) {
	own := siteTracker{stubTracker{issues: map[string]core.Issue{"77": {Key: "77"}, "5": {Key: "5", Open: true}}}, "me/site"}
	sched := siteTracker{stubTracker{issues: map[string]core.Issue{"77": {Key: "77", Open: true}}}, "me/site-scheduled"}
	s := &session{b: &engine.Bound{Spec: &config.Project{Name: "web"}, Tracker: own, Scheduled: sched}, cfg: config.New("")}
	ctx := context.Background()
	for arg, want := range map[string]string{
		"issue:scheduled#77:closed":                        "issue:scheduled#77:closed",
		"issue:https://me/site-scheduled/issues/77":        "issue:scheduled#77:closed",
		"issue:https://me/site-scheduled/issues/77:review": "issue:scheduled#77:review",
		"issue:me/site-scheduled#77:closed":                "issue:scheduled#77:closed",
		"issue:web/scheduled#77":                           "issue:scheduled#77:closed",
		"issue:https://me/site/issues/5:closed":            "issue:5:closed",
		"issue:me/site#5":                                  "issue:5:closed",
	} {
		h, err := s.holdFor(ctx, []string{arg}, false, "")
		if err != nil || len(h.Conds) != 1 || h.Conds[0].String() != want {
			t.Errorf("%s: got %+v %v, want %s", arg, h.Conds, err, want)
		}
	}
	for arg, want := range map[string]string{
		"issue:77":                              "already closed",
		"issue:https://me/other/issues/77":      "isn't an issue in this project's trackers",
		"issue:other/https://me/site/issues/77": "isn't an issue in this project's trackers",
	} {
		if _, err := s.holdFor(ctx, []string{arg}, false, ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", arg, err, want)
		}
	}
	s.b.Scheduled = nil
	if _, err := s.holdFor(ctx, []string{"issue:scheduled#77"}, false, ""); err == nil || !strings.Contains(err.Error(), "no scheduled tracker") {
		t.Errorf("with no scheduled tracker: %v", err)
	}
}
