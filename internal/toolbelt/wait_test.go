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
