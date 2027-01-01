package engine

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Oddsworth/open-supervisor/internal/adapter"
	"github.com/Oddsworth/open-supervisor/internal/config"
	"github.com/Oddsworth/open-supervisor/internal/core"
	"github.com/Oddsworth/open-supervisor/internal/store"
)

// withScheduled gives the project a scheduled tracker of its own.
func withScheduled(p *Project) *fakeHost {
	sched := newHost()
	sched.web = "https://sched"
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

// readsPosts puts what was posted on a held issue among its comments, as the tracker would.
func readsPosts(h *fakeHost, key string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.comments[key] = nil
	for i, body := range h.posted {
		if h.postedTo[i] == key {
			mark := h.marks[i]
			h.comments[key] = append(h.comments[key], core.Comment{ID: "p" + strconv.Itoa(i), Kind: core.OnIssue, Body: body, Agent: &mark, At: time.Now()})
		}
	}
}

func TestTransferredIssueWithoutAMarkerKeepsItsOldHold(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	sched := withScheduled(p)
	until := time.Date(2099, 6, 10, 9, 0, 0, 0, time.UTC)
	for key, at := range map[string]time.Time{"30": until, "31": until.AddDate(1, 0, 0)} {
		p.Store.Create(key, "Later", "https://fake/issues/"+key, "s")
		p.Store.Update(key, func(r *store.Record) { r.State = store.Scheduled; r.RunAt = &at })
	}
	// #30 has moved: its old key reads as closed, at its new address.
	host.issues["30"] = &core.Issue{Key: "46", Title: "Later", URL: "https://sched/issues/46"}
	host.issues["31"] = &core.Issue{Key: "31", Title: "Later", Open: true, URL: "https://fake/issues/31"}
	sched.issues["46"] = &core.Issue{Key: "46", Title: "Later", Open: true, URL: "https://sched/issues/46", Body: "No marker."}
	p.reconcileScheduled()
	check := func() {
		t.Helper()
		if r := p.Store.Get("scheduled#46"); r == nil || r.State != store.Scheduled || r.RunAt == nil || !r.RunAt.Equal(until) {
			t.Fatalf("hold: %+v", r)
		}
		if len(host.openedKeys()) != 0 {
			t.Fatal("it started early")
		}
		if posted := sched.comments_(); len(posted) != 1 || !strings.Contains(posted[0], "<!-- runAt: 2099-06-10T09:00Z -->") {
			t.Fatalf("posted: %q", posted)
		}
	}
	check()
	// With the old record gone, the marker written back holds it.
	p.Store.Remove("30")
	readsPosts(sched, "46")
	p.reconcileScheduled()
	check()
}

func TestScheduledIssueKeepsItsHoldWhenTheMarkerIsEditedOut(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	sched := withScheduled(p)
	host.prs[80] = core.PR{ID: 80, State: core.PROpen}
	sched.issues["17"] = &core.Issue{Key: "17", Title: "Later", Open: true, Body: "<!-- waitFor: pr:80:merged; until 2099-01-01T00:00Z -->"}
	p.reconcileScheduled()
	sched.issues["17"].Body = "Rewritten."
	p.reconcileScheduled()
	if r := p.Store.Get("scheduled#17"); r == nil || len(r.Waits) != 1 || r.RunAt == nil {
		t.Fatalf("hold: %+v", r)
	}
	if posted := sched.comments_(); len(posted) != 1 || !strings.Contains(posted[0], "<!-- waitFor: pr:80:merged; until 2099-01-01T00:00Z -->") {
		t.Fatalf("posted: %q", posted)
	}
	if len(host.openedKeys()) != 0 {
		t.Fatal("it started early")
	}
}

func TestScheduledIssueWithNoHoldStaysHeldUntilToldOtherwise(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	sched := withScheduled(p)
	for _, key := range []string{"18", "19"} {
		sched.issues[key] = &core.Issue{Key: key, Title: "Later", Open: true, URL: "https://sched/issues/" + key, Body: "No marker."}
	}
	p.reconcileScheduled()
	readsPosts(sched, "18") // the question itself must not read as a hold
	readsPosts(sched, "19")
	p.reconcileScheduled()
	p.wakeDue()
	if len(host.openedKeys()) != 0 {
		t.Fatal("it started with nothing to say when")
	}
	if posted := sched.comments_(); len(posted) != 2 || !strings.Contains(posted[0], StartNowLabel) {
		t.Fatalf("posted: %q", posted)
	}
	// A marker holds it, and a cancelled hold starts it.
	sched.comments["18"] = append(sched.comments["18"], core.Comment{ID: "c1", Kind: core.OnIssue, Body: "<!-- runAt: 2099-01-01T00:00Z -->", At: time.Now()})
	sched.comments["19"] = append(sched.comments["19"], core.Comment{ID: "c2", Kind: core.OnIssue, Body: "<!-- waitFor: cancel -->", At: time.Now()})
	p.reconcileScheduled()
	if r := p.Store.Get("scheduled#18"); r == nil || r.RunAt == nil || r.RunAt.Year() != 2099 {
		t.Fatalf("hold: %+v", r)
	}
	if n := len(host.openedKeys()); n != 1 {
		t.Fatalf("opened %d, want the cancelled one", n)
	}
}

func TestWaitForAnIssueToCloseFollowsItsTransfer(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	sched := withScheduled(p)
	set := func(h *fakeHost, i core.Issue) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.issues[i.Key] = &i
	}
	// #60 was transferred: here it reads as closed, and it is open and held in the scheduled tracker.
	set(host, core.Issue{Key: "60", Moved: &core.Moved{Key: "41", URL: "https://sched/issues/41", Open: true}})
	set(sched, core.Issue{Key: "41", Title: "Wave 1", Open: true})
	p.Store.Create("61", "Wave 2", "https://fake/issues/61", "s")
	since := time.Now()
	p.Store.Update("61", func(r *store.Record) {
		r.State, r.WaitSince = store.Scheduled, &since
		r.Waits = []core.Cond{{Kind: core.CondIssue, Ref: "60", On: "closed"}}
	})
	stillWaits := func(when string) {
		t.Helper()
		p.checkWaits("61")
		if r := p.Store.Get("61"); r.State != store.Scheduled || len(r.Waits) != 1 {
			t.Fatalf("%s, the wait ended: %+v", when, r)
		}
	}
	stillWaits("held in the scheduled tracker")
	// Its hold is over: it is opened here as #70, and the held issue closes.
	set(host, core.Issue{Key: "70", Title: "Wave 1", Open: true})
	sched.mu.Lock()
	sched.issues["41"].Open = false
	sched.comments["41"] = []core.Comment{{ID: "c1", Kind: core.OnIssue, Body: "Opened.\n\n<!-- openedAs: 70 -->", At: time.Now()}}
	sched.mu.Unlock()
	stillWaits("opened here again")
	set(host, core.Issue{Key: "70", Title: "Wave 1"})
	p.checkWaits("61")
	if r := p.Store.Get("61"); len(r.Waits) != 0 {
		t.Fatalf("the wait outlived the issue: %+v", r)
	}
}

// A wait on a held issue carries on with the issue opened for it, under its new key, and never takes the project's
// own issue with the held one's number for it.
func TestWaitOnAHeldIssueFollowsItWhenItIsOpened(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	sched := withScheduled(p)
	sched.issues["77"] = &core.Issue{Key: "77", Title: "Wave 2", Open: true}
	host.issues["77"] = &core.Issue{Key: "77", Title: "A blog post"}
	since := time.Now()
	for key, on := range map[string]string{"61": "closed", "62": "review"} {
		p.Store.Create(key, "Wave 3", "https://fake/issues/"+key, "s")
		p.Store.Update(key, func(r *store.Record) {
			r.State, r.WaitSince = store.Scheduled, &since
			r.Waits = []core.Cond{{Kind: core.CondIssue, Ref: "scheduled#77", On: on}}
		})
	}
	fact := func(ref, on string) {
		p.meet(core.Fact{Kind: core.CondIssue, Project: p.Name, Ref: ref, On: on})
	}
	waits := func(key string) int { return len(p.Store.Get(key).Waits) }
	fact("77", "closed")
	fact("77", "review")
	p.checkWaits("61")
	p.checkWaits("62")
	if waits("61") != 1 || waits("62") != 1 {
		t.Fatal("the project's own #77 ended a wait on the held one")
	}
	// It starts: it is opened here as #90, and the held issue closes.
	sched.mu.Lock()
	sched.issues["77"].Open = false
	sched.comments["77"] = []core.Comment{{ID: "c1", Kind: core.OnIssue, Body: "Opened.\n\n<!-- openedAs: 90 -->", At: time.Now()}}
	sched.mu.Unlock()
	host.mu.Lock()
	host.issues["90"] = &core.Issue{Key: "90", Title: "Wave 2", Open: true}
	host.mu.Unlock()
	p.checkWaits("61")
	p.checkWaits("62")
	fact("91", "review")
	if waits("61") != 1 || waits("62") != 1 {
		t.Fatal("a wait ended when the held issue started")
	}
	fact("90", "review")
	if waits("61") != 1 || waits("62") != 0 {
		t.Fatalf("after its agent reported: %d and %d waits left, want 1 and 0", waits("61"), waits("62"))
	}
	host.mu.Lock()
	host.issues["90"].Open = false
	host.mu.Unlock()
	p.checkWaits("61")
	if waits("61") != 0 {
		t.Fatal("the wait outlived the issue")
	}
	waitFor(t, "told", func() bool {
		return slices.ContainsFunc(agent.turns(), func(s adapter.TurnSpec) bool {
			return strings.Contains(s.Body, "waiting for scheduled#77 to close. That has happened: #90 (opened for scheduled#77) was closed")
		})
	})
}

func TestIssueClosedAfterATransfer(t *testing.T) {
	tracker, sched := newHost(), newHost()
	sched.web = "https://sched"
	ctx := context.Background()
	moved := func(key, url string, open bool) *core.Issue {
		return &core.Issue{Key: "1", Moved: &core.Moved{Key: key, URL: url, Open: open}}
	}
	sched.issues["41"] = &core.Issue{Key: "41"}                    // closed before it started
	sched.issues["42"] = moved("7", "https://fake/issues/7", true) // transferred back
	tracker.issues["7"] = &core.Issue{Key: "7", Open: true}
	for name, c := range map[string]struct {
		issue *core.Issue
		want  bool
	}{
		"never moved, closed":         {&core.Issue{Key: "1"}, true},
		"never moved, open":           {&core.Issue{Key: "1", Open: true}, false},
		"dropped while held":          {moved("41", "https://sched/issues/41", false), true},
		"transferred there and back":  {moved("42", "https://sched/issues/42", true), false},
		"open in an unrelated repo":   {moved("3", "https://other/issues/3", true), false},
		"closed in an unrelated repo": {moved("3", "https://other/issues/3", false), true},
	} {
		tracker.issues["1"] = c.issue
		if got, err := IssueClosed(ctx, tracker, sched, "1"); err != nil || got != c.want {
			t.Errorf("%s: %v %v, want %v", name, got, err, c.want)
		}
	}
	tracker.issues["1"] = moved("41", "https://sched/issues/41", true)
	if got, err := IssueClosed(ctx, tracker, nil, "1"); err != nil || got {
		t.Errorf("with no scheduled tracker: %v %v, want open", got, err)
	}
}

func TestTransferWebhookMovesAHeldIssueAtOnce(t *testing.T) {
	for _, c := range []struct {
		name, body string
		told       bool // the delivery says where it went
		openedSeen bool // the scheduled tracker's own webhook came first, before the old key could be followed
	}{
		{"no marker", "No marker.", true, false},
		{"a marker", "<!-- runAt: 2099-06-10T09:00Z -->", true, false},
		{"delivery without the new issue", "No marker.", false, false},
		{"opened there first", "No marker.", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
			sched := withScheduled(p)
			until := time.Date(2099, 6, 10, 9, 0, 0, 0, time.UTC)
			p.Store.Create("30", "Later", "https://fake/issues/30", "s")
			p.Store.Update("30", func(r *store.Record) { r.State = store.Scheduled; r.RunAt = &until })
			moved := core.Issue{Key: "46", Title: "Later", URL: "https://sched/issues/46", Body: c.body}
			there := moved
			there.Open = true
			sched.issues["46"] = &there
			if c.openedSeen {
				p.onScheduledSignal(core.Signal{Type: core.SigIssueChanged, Key: "46"})
			}
			host.issues["30"] = &moved
			sig := core.Signal{Type: core.SigIssueMoved, Key: "30"}
			if c.told {
				sig.Issue = &there
			}
			p.source().onSignal(sig)
			if p.Store.Get("30") != nil {
				t.Error("the old record stayed")
			}
			if r := p.Store.Get("scheduled#46"); r == nil || r.State != store.Scheduled || r.RunAt == nil || !r.RunAt.Equal(until) {
				t.Fatalf("hold: %+v", r)
			}
			posted := sched.comments_()
			if strings.Contains(c.body, "runAt") {
				if len(posted) != 0 {
					t.Errorf("posted: %q", posted)
				}
			} else if len(posted) == 0 || !strings.Contains(posted[len(posted)-1], "<!-- runAt: 2099-06-10T09:00Z -->") {
				t.Errorf("the marker wasn't written back: %q", posted)
			}
			if len(host.openedKeys()) != 0 || len(agent.turns()) != 0 {
				t.Error("it started early")
			}
		})
	}
}

func TestTransferElsewhereDropsAHeldIssueAndTellsAWorkingAgent(t *testing.T) {
	_, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	until := time.Date(2099, 6, 10, 9, 0, 0, 0, time.UTC)
	p.Store.Create("30", "Later", "https://fake/issues/30", "s")
	p.Store.Update("30", func(r *store.Record) { r.State = store.Scheduled; r.RunAt = &until })
	host.issues["31"] = &core.Issue{Key: "31", Title: "Now", Open: true}
	p.reconcile()
	waitFor(t, "worked", func() bool { return state(p, "31") == store.Review })
	for _, key := range []string{"30", "31"} {
		p.source().onSignal(core.Signal{Type: core.SigIssueMoved, Key: key, Issue: &core.Issue{Key: "9", URL: "https://other/issues/9", Open: true}})
	}
	if p.Store.Get("30") != nil {
		t.Error("the held record stayed")
	}
	if r := p.Store.Get("31"); r == nil || !r.IssueClosedReported {
		t.Errorf("the agent wasn't told: %+v", r)
	}
}

func TestScheduledTrackersWebhookKeepsItsHolds(t *testing.T) {
	s, p := setup(t, func(spec adapter.TurnSpec, _ *fakeTurn) core.Outcome { return review("ok") })
	sched := withScheduled(p)
	hooked := &hookedHost{fakeHost: sched, target: "svc:later"}
	p.Scheduled = hooked
	p.Spec.Scheduled = &config.Binding{Connection: "later"}
	p.Jobs.SetSpecs([]config.Job{{Name: "deploy", Command: []string{"true"}, On: &config.JobTrigger{Events: []string{"push"}}}})
	hooks := buildHooks(s.Sources(), s.Projects())
	path := p.Name + "/later"
	if len(hooks[path]) != 1 || hooks[path][0].target != "svc:later" || hooks[path][0].path != path {
		t.Fatalf("hooks: %+v", hooks)
	}
	if len(hooks[path][0].jobProjects()) != 0 || slices.Contains(hooked.events, "push") {
		t.Fatal("the project's jobs run on the scheduled tracker's events")
	}
	send := func(sigs ...core.Signal) {
		t.Helper()
		hooked.sigs = sigs
		if !s.deliver(hooks[path], http.Header{}, []byte("{}")) {
			t.Fatal("not taken")
		}
	}
	set := func(change func(i *core.Issue)) {
		sched.mu.Lock()
		defer sched.mu.Unlock()
		change(sched.issues["20"])
	}
	year := func(y int) func() bool {
		return func() bool {
			r := p.Store.Get("scheduled#20")
			return r != nil && r.RunAt != nil && r.RunAt.Year() == y
		}
	}
	sched.issues["20"] = &core.Issue{Key: "20", Title: "Later", Open: true, Body: "<!-- runAt: 2098-01-01T00:00Z -->"}
	send(core.Signal{Type: core.SigIssueChanged, Key: "20"})
	waitFor(t, "held", year(2098))

	c := core.Comment{ID: "c9", Kind: core.OnIssue, Author: "alex", Body: "<!-- runAt: 2099-06-01T00:00Z -->", At: time.Now()}
	sched.mu.Lock()
	sched.comments["20"] = []core.Comment{c}
	sched.mu.Unlock()
	send(core.Signal{Type: core.SigIssueComment, Key: "20", Comment: &c})
	waitFor(t, "moved", year(2099))

	set(func(i *core.Issue) { i.Open = false })
	send(core.Signal{Type: core.SigIssueClosed, Key: "20"})
	waitFor(t, "dropped", func() bool { return p.Store.Get("scheduled#20") == nil })

	set(func(i *core.Issue) { i.Open = true; i.Labels = []string{StartNowLabel} })
	send(core.Signal{Type: core.SigIssueReopened, Key: "20"})
	waitFor(t, "started", func() bool { return len(host.openedKeys()) == 1 && len(agent.turns()) == 1 })
}
