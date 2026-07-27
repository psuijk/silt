package server

import (
	"fmt"
	"reflect"
	"testing"
)

// A published event must reach every current subscriber — this is the fan-out
// that lets two clients (two tabs, a tab + a CLI watcher) watch the same run.
func TestHubBroadcastsToAllSubscribers(t *testing.T) {
	h := newHub()
	a := h.subscribe()
	defer a.unsubscribe()
	b := h.subscribe()
	defer b.unsubscribe()

	ev := event{ProjectID: "P", RunID: "r1", Kind: kindStarted, SourceKey: "transcripts"}
	h.publish(ev)

	for _, sub := range map[string]*subscription{"a": a, "b": b} {
		select {
		case got := <-sub.c:
			if !reflect.DeepEqual(got, ev) {
				t.Fatalf("subscriber got %+v, want %+v", got, ev)
			}
		default:
			t.Fatal("subscriber received nothing; broadcast must reach every subscriber")
		}
	}
}

// A subscriber that never drains must not stall publish. The events past the
// buffer are dropped, not queued and not blocked — the fact this test returns at
// all proves publish is non-blocking.
func TestHubPublishDropsWhenSubscriberBufferFull(t *testing.T) {
	h := newHub()
	sub := h.subscribe()
	defer sub.unsubscribe()

	for i := 0; i < subBuffer+5; i++ {
		h.publish(event{RunID: "r1", SourceKey: fmt.Sprint(i)})
	}

	got := 0
	for {
		select {
		case <-sub.c:
			got++
			continue
		default:
		}
		break
	}
	if got != subBuffer {
		t.Fatalf("buffered %d events, want %d (extras must be dropped)", got, subBuffer)
	}
}

// unsubscribe removes the subscriber and closes its channel; a later publish
// reaches nobody and must not panic, and unsubscribe must be safe to call twice.
func TestSubscriptionUnsubscribeIsIdempotent(t *testing.T) {
	h := newHub()
	sub := h.subscribe()

	sub.unsubscribe()
	h.publish(event{RunID: "r1", SourceKey: "transcripts"}) // must not panic

	if _, ok := <-sub.c; ok {
		t.Fatal("channel should be closed and empty after unsubscribe")
	}
	sub.unsubscribe() // idempotent — must not panic
}

// Publishing with no subscribers is a no-op, not a panic or a block.
func TestHubPublishWithNoSubscribers(t *testing.T) {
	newHub().publish(event{RunID: "r1", SourceKey: "transcripts"})
}
