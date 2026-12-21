package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Oddsworth/open-supervisor/internal/adapter"
	"github.com/Oddsworth/open-supervisor/internal/core"
	"github.com/Oddsworth/open-supervisor/internal/store"
)

// withScheduled gives the project a scheduled tracker of its own.
func withScheduled(p *Project) *fakeHost {
	sched := newHost()
	p.Scheduled = sched
	return sched
}

func TestScheduledIssueOpensInTheProjectsTrackerWhenItsTimeComes(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	sched := withScheduled(p)
	sched.issues["12"] = &core.Issue{Key: "12", Title: "Revisit the cache", Open: true, URL: "https://sched/issues/12", Body: "Check the hit rate.\n\n<!-- runAt: 2099-01-01T00:00Z -->"}
	sched.comments["12"] = []core.Comment{{ID: "c1", Kind: core.OnIssue, Author: "alex", Body: "Look at the eviction too.", At: time.Now().Add(-time.Hour)}}
	p.reconcile()
	waitFor(t, "held", func() bool { return state(p, "scheduled#12") == store.Scheduled })
	if r := p.Store.Get("scheduled#12"); r.RunAt == nil || r.RunAt.Year() != 2099 {
		t.Fatalf("hold: %+v", r)
	}
	if len(host.openedKeys()) != 0 || len(agent.turns()) != 0 {
		t.Fatal("a held issue was opened before its time")
	}
	// Its time comes: the marker says a time just past, as it would at the reconcile that follows it.
	sched.mu.Lock()
	sched.issues["12"].Body = "Check the hit rate.\n\n<!-- runAt: 2020-01-01T00:00Z -->"
	sched.mu.Unlock()
	p.Store.Update("scheduled#12", func(r *store.Record) { past := time.Now().Add(-time.Minute); r.RunAt = &past })
	p.wakeDue()
	waitFor(t, "opened", func() bool { return len(host.openedKeys()) == 1 })
	key := host.openedKeys()[0]
	opened, _ := host.Issue(context.Background(), key)
	if opened.Title != "Revisit the cache" || !strings.Contains(opened.Body, "Check the hit rate.") || strings.Contains(opened.Body, "runAt") ||
		!strings.Contains(opened.Body, "https://sched/issues/12") || !strings.Contains(opened.Body, "> Look at the eviction too.") {
		t.Fatalf("opened issue: %+v", opened)
	}
	waitFor(t, "ran", func() bool { return len(agent.turns()) == 1 })
	if body := agent.turns()[0].Body; !strings.Contains(body, "This issue was scheduled to start at") {
		t.Fatalf("first turn:\n%s", body)
	}
	if !host.hasLabel(key, "agent-in-progress") {
		t.Error("the opened issue isn't claimed")
	}
	if i, _ := sched.Issue(context.Background(), "12"); i.Open {
		t.Error("the held issue is still open")
	}
	if posted := sched.comments_(); len(posted) != 1 || !strings.Contains(posted[0], "https://fake/issues/"+key) {
		t.Errorf("link on the held issue: %v", posted)
	}
	if p.Store.Get("scheduled#12") != nil {
		t.Error("the held record stayed")
	}
	// The next reconcile doesn't open it again.
	p.reconcile()
	time.Sleep(50 * time.Millisecond)
	if n := len(host.openedKeys()); n != 1 {
		t.Fatalf("opened %d times", n)
	}
}

func TestScheduledIssueWaitsOnTheProjectsPR(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	sched := withScheduled(p)
	host.prs[80] = core.PR{ID: 80, State: core.PROpen}
	sched.prs[80] = core.PR{ID: 80, State: core.PRMerged} // the scheduled tracker's own #80 isn't the one waited on
	sched.issues["13"] = &core.Issue{Key: "13", Title: "Wave 2", Open: true, Body: "<!-- waitFor: pr:80:merged -->"}
	p.reconcile()
	waitFor(t, "held", func() bool { return state(p, "scheduled#13") == store.Scheduled })
	time.Sleep(50 * time.Millisecond)
	if len(host.openedKeys()) != 0 {
		t.Fatal("opened before the project's PR merged")
	}
	p.onSignal(core.Signal{Type: core.SigPRClosed, PR: &core.PR{ID: 80, State: core.PRMerged}})
	waitFor(t, "ran", func() bool { return len(agent.turns()) == 1 })
	if body := agent.turns()[0].Body; !strings.Contains(body, "This issue was held, waiting for PR #80 to merge. That has happened") {
		t.Fatalf("first turn:\n%s", body)
	}
}

func TestStartNowLabelWakesAScheduledIssue(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	sched := withScheduled(p)
	sched.issues["14"] = &core.Issue{Key: "14", Title: "Later", Open: true, Body: "<!-- runAt: 2099-01-01T00:00Z -->"}
	p.reconcile()
	waitFor(t, "held", func() bool { return state(p, "scheduled#14") == store.Scheduled })
	sched.EditLabels(context.Background(), "14", []string{StartNowLabel}, nil)
	p.reconcile()
	waitFor(t, "ran", func() bool { return len(agent.turns()) == 1 })
	if body := agent.turns()[0].Body; !strings.Contains(body, "labelled it start-now") {
		t.Fatalf("first turn:\n%s", body)
	}
}

func TestClosingAScheduledIssueDropsItsHold(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	sched := withScheduled(p)
	sched.issues["15"] = &core.Issue{Key: "15", Title: "Later", Open: true, Body: "<!-- runAt: 2099-01-01T00:00Z -->"}
	p.reconcile()
	waitFor(t, "held", func() bool { return state(p, "scheduled#15") == store.Scheduled })
	sched.CloseIssue(context.Background(), "15")
	p.reconcile()
	waitFor(t, "dropped", func() bool { return p.Store.Get("scheduled#15") == nil })
	if len(host.openedKeys()) != 0 {
		t.Fatal("a closed held issue was opened")
	}
}

func TestCommentMovesAScheduledIssuesHold(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	sched := withScheduled(p)
	sched.issues["16"] = &core.Issue{Key: "16", Title: "Later", Open: true, Body: "<!-- runAt: 2098-01-01T00:00Z -->"}
	p.reconcile()
	waitFor(t, "held", func() bool { r := p.Store.Get("scheduled#16"); return r != nil && r.RunAt != nil })
	sched.comments["16"] = []core.Comment{{ID: "c9", Kind: core.OnIssue, Author: "alex", Body: "Not yet.\n\n<!-- runAt: 2099-06-01T00:00Z -->", At: time.Now()}}
	p.reconcile()
	waitFor(t, "moved", func() bool {
		r := p.Store.Get("scheduled#16")
		return r != nil && r.RunAt != nil && r.RunAt.Year() == 2099
	})
}
