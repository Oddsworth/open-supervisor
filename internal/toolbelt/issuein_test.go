package toolbelt

import (
	"strings"
	"testing"

	"github.com/Oddsworth/open-supervisor/internal/config"
	"github.com/Oddsworth/open-supervisor/internal/engine"
)

// repoTracker names its issues <name>#<key>.
type repoTracker struct{ namedTracker }

func (t repoTracker) KeyIn(ref string) (string, bool) { return strings.CutPrefix(ref, t.name+"#") }

func TestIssueInFindsTheTrackerTheIssueIsIn(t *testing.T) {
	own, sched := repoTracker{namedTracker{name: "me/site"}}, repoTracker{namedTracker{name: "me/site-scheduled"}}
	for _, c := range []struct {
		ref, tracker, key string
		noScheduled       bool
	}{
		{ref: "55", tracker: "me/site", key: "55"},
		{ref: "PROJ-5", tracker: "me/site", key: "PROJ-5"},
		{ref: "me/site#55", tracker: "me/site", key: "55"},
		{ref: "me/site-scheduled#55", tracker: "me/site-scheduled", key: "55"},
		{ref: "scheduled#55", tracker: "me/site-scheduled", key: "55"},
		{ref: "me/other#55"},
		{ref: "me/site-scheduled#55", noScheduled: true},
	} {
		s := &session{key: c.ref, cfg: config.New(""), b: &engine.Bound{Spec: &config.Project{Name: "web"}, Tracker: own}}
		if !c.noScheduled {
			s.b.Scheduled = sched
		}
		tr, key, err := s.issueIn(false)
		if c.tracker == "" {
			if err == nil || !strings.Contains(err.Error(), "me/site") || strings.Contains(err.Error(), ", me/site-scheduled)") == c.noScheduled {
				t.Errorf("%s: got %v, want an error naming the project's trackers", c.ref, err)
			}
			continue
		}
		if err != nil || tr.Describe() != c.tracker || key != c.key {
			t.Errorf("%s: got %v %q %v, want %s %s", c.ref, tr, key, err, c.tracker, c.key)
		}
	}
}
