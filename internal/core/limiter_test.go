package core

import (
	"context"
	"testing"
	"time"
)

// A full key blocks further acquires until a slot is released.
func TestLimiterEnforcesCapPerKey(t *testing.T) {
	l := NewLimiter(map[string]int{"readai": 1}, 4)
	rel1, err := l.Acquire(context.Background(), "readai")
	if err != nil {
		t.Fatal(err)
	}

	acquired := make(chan struct{})
	go func() {
		rel2, _ := l.Acquire(context.Background(), "readai")
		close(acquired)
		rel2()
	}()

	select {
	case <-acquired:
		t.Fatal("second acquire proceeded while cap (1) was full")
	case <-time.After(50 * time.Millisecond):
	}

	rel1() // frees the slot; the blocked acquire proceeds
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("second acquire did not proceed after release")
	}
}

// Different keys (source types) have independent budgets.
func TestLimiterKeysAreIndependent(t *testing.T) {
	l := NewLimiter(map[string]int{"readai": 1, "jira": 1}, 4)
	relA, _ := l.Acquire(context.Background(), "readai")
	defer relA()

	done := make(chan struct{})
	go func() {
		relB, _ := l.Acquire(context.Background(), "jira")
		relB()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("acquire on an independent key blocked")
	}
}

// A waiter that's cancelled while blocked gets ctx.Err() and a no-op release.
func TestLimiterAcquireRespectsContextCancel(t *testing.T) {
	l := NewLimiter(map[string]int{"readai": 1}, 4)
	rel, _ := l.Acquire(context.Background(), "readai")
	defer rel()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	release, err := l.Acquire(ctx, "readai") // blocked; ctx expires
	if err == nil {
		t.Fatal("expected context error when cap full and ctx cancels")
	}
	release() // must be a safe no-op
}

// The default cap applies to any type not listed explicitly.
func TestLimiterDefaultAppliesToUnlistedKey(t *testing.T) {
	l := NewLimiter(nil, 2)
	r1, _ := l.Acquire(context.Background(), "gdoc")
	r2, _ := l.Acquire(context.Background(), "gdoc")

	acquired := make(chan struct{})
	go func() {
		r3, _ := l.Acquire(context.Background(), "gdoc")
		close(acquired)
		r3()
	}()
	select {
	case <-acquired:
		t.Fatal("third acquire proceeded past default cap (2)")
	case <-time.After(50 * time.Millisecond):
	}
	r1()
	r2()
	<-acquired
}

// Releasing twice must not over-free — otherwise a buggy caller breaches the cap.
func TestLimiterReleaseIsIdempotent(t *testing.T) {
	l := NewLimiter(map[string]int{"readai": 1}, 4)
	rel, _ := l.Acquire(context.Background(), "readai")
	rel()
	rel() // second call must not free a phantom slot

	r1, _ := l.Acquire(context.Background(), "readai")
	defer r1()
	acquired := make(chan struct{})
	go func() {
		r2, _ := l.Acquire(context.Background(), "readai")
		close(acquired)
		r2()
	}()
	select {
	case <-acquired:
		t.Fatal("double release over-freed a slot (cap breached)")
	case <-time.After(50 * time.Millisecond):
	}
}
