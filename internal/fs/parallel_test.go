package fs

import (
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

// parallel_test.go — the pool contract and the determinism it must preserve:
// index content and order may not depend on how many workers ran.

func TestMapParallelKeepsIndexOrderAndBound(t *testing.T) {
	const n, workers = 64, 4
	var active, peak atomic.Int64
	out := MapParallel(n, workers, func(i int) int {
		now := active.Add(1)
		for {
			seen := peak.Load()
			if now <= seen || peak.CompareAndSwap(seen, now) {
				break
			}
		}
		time.Sleep(time.Millisecond)
		active.Add(-1)
		return i * 3
	})
	for i, got := range out {
		if want := i * 3; got != want {
			t.Fatalf("out[%d] = %d, want %d", i, got, want)
		}
	}
	if got := peak.Load(); got > workers {
		t.Errorf("peak concurrency = %d, want <= %d", got, workers)
	}
}

func TestMapParallelEmpty(t *testing.T) {
	called := false
	if out := MapParallel(0, 4, func(int) int { called = true; return 0 }); len(out) != 0 {
		t.Errorf("out = %v, want empty", out)
	}
	if called {
		t.Error("fn ran for an empty input")
	}
}

// TestMapParallelClampsWorkerCount pins the pool boundaries: a worker count
// above n or at/below zero still runs every index exactly once, in order.
func TestMapParallelClampsWorkerCount(t *testing.T) {
	for _, workers := range []int{100, 0, -1} {
		t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
			var runs atomic.Int64
			out := MapParallel(3, workers, func(i int) int {
				runs.Add(1)
				return i * 10
			})
			if want := []int{0, 10, 20}; !reflect.DeepEqual(out, want) {
				t.Errorf("out = %v, want %v", out, want)
			}
			if got := runs.Load(); got != 3 {
				t.Errorf("fn ran %d times, want 3", got)
			}
		})
	}
}
