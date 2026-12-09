package web

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Requests that need a value being computed wait for it instead of computing it too; one asking
// after the cache was dropped does not take the value computed before.
func TestDerivedComputesOnceForConcurrentRequests(t *testing.T) {
	web := newTestWeb(t)
	var calls atomic.Int32
	release := make(chan struct{})
	compute := func() any {
		calls.Add(1)
		<-release
		return "first"
	}
	var wait sync.WaitGroup
	results := make([]any, 8)
	for i := range results {
		wait.Add(1)
		go func(i int) {
			defer wait.Done()
			results[i] = web.derived("slow", compute)
		}(i)
	}
	// every request waiting for the one computing
	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)

	// dropped while it is computed: a new request computes again, for the library as it is now
	web.invalidateDerived()
	if value := web.derived("slow", func() any { return "second" }); value != "second" {
		t.Fatalf("after the cache was dropped: %v", value)
	}

	close(release)
	wait.Wait()
	if calls.Load() != 1 {
		t.Fatalf("computed %d times, want once", calls.Load())
	}
	for _, result := range results {
		if result != "first" {
			t.Fatalf("results: %v", results)
		}
	}
}

// A computation that fails leaves no request waiting: the next ones compute the value.
func TestDerivedAfterAFailedComputation(t *testing.T) {
	web := newTestWeb(t)
	func() {
		defer func() { _ = recover() }()
		web.derived("broken", func() any { panic("failed") })
	}()
	done := make(chan any)
	go func() { done <- web.derived("broken", func() any { return "ok" }) }()
	select {
	case value := <-done:
		if value != "ok" {
			t.Fatalf("value: %v", value)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a failed computation left the value waited for")
	}
}
