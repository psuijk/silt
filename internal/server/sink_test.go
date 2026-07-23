package server

import (
	"reflect"
	"testing"

	"github.com/psuijk/silt/internal/api"
)

// sinkFor stamps identity onto the engine's anonymous progress calls and
// forwards them, so a subscriber sees fully-identified events.
func TestSinkForStampsAndPublishes(t *testing.T) {
	h := newHub()
	sub := h.subscribe()
	defer sub.unsubscribe()

	sink := h.sinkFor("projA", "r1")
	sink.SourceStarted("transcripts")
	sink.SourceFinished(api.SourceReport{Key: "transcripts", Pulled: 3, Written: 3})

	want := []event{
		{ProjectID: "projA", RunID: "r1", Kind: kindStarted, SourceKey: "transcripts"},
		{ProjectID: "projA", RunID: "r1", Kind: kindFinished, SourceKey: "transcripts",
			Report: api.SourceReport{Key: "transcripts", Pulled: 3, Written: 3}},
	}
	for i, w := range want {
		select {
		case got := <-sub.c:
			if !reflect.DeepEqual(got, w) {
				t.Fatalf("event %d: got %+v, want %+v", i, got, w)
			}
		default:
			t.Fatalf("event %d: nothing published", i)
		}
	}
}

// Two runs share one hub; their events are told apart only by the stamp each sink
// applied — proving identity is bound per-run at the seam, not in the engine.
func TestSinkForDistinguishesConcurrentRuns(t *testing.T) {
	h := newHub()
	sub := h.subscribe()
	defer sub.unsubscribe()

	h.sinkFor("A", "r1").SourceStarted("s")
	h.sinkFor("B", "r2").SourceStarted("s")

	got := map[string]string{} // projectID -> runID
	for i := 0; i < 2; i++ {
		ev := <-sub.c
		got[ev.ProjectID] = ev.RunID
	}
	if got["A"] != "r1" || got["B"] != "r2" {
		t.Fatalf("stamps crossed: %v", got)
	}
}
