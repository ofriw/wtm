package main

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"wtm/internal/agent"
	"wtm/internal/fs"
	"wtm/internal/harness"
)

// indexPaths projects the index to its comparable content: owner cwd → ordered
// session paths. agent.SessionRef holds a parse function, which DeepEqual cannot
// compare, and the order is exactly what "deterministic" means here.
func indexPaths(idx agent.SessionIndex) map[string][]string {
	out := make(map[string][]string, len(idx))
	for cwd, refs := range idx {
		paths := make([]string, len(refs))
		for i, r := range refs {
			paths[i] = r.Path
		}
		out[cwd] = paths
	}
	return out
}

// TestIndexSessionsIndependentOfWorkers pins that pooling the owner reads
// changes only the wall clock: the same sessions land under the same cwds in
// the same order, so LAST USED and the dedupe fold cannot drift with load.
// Boundary worker counts are covered too: > n and <= 0 both clamp.
func TestIndexSessionsIndependentOfWorkers(t *testing.T) {
	sandbox(t)
	wtA, wtB := t.TempDir(), t.TempDir()
	base := time.Now().Add(-time.Hour)
	for i := range 24 {
		mkSession(t, wtA, fmt.Sprintf("a%02d", i), base.Add(time.Duration(i)*time.Minute))
		mkClaudeSession(t, wtB, fmt.Sprintf("b%02d", i), base.Add(time.Duration(i)*time.Minute))
	}
	// Capture the product pool size before pinning the serial run: reading it
	// from the mutated global is what made both runs serial.
	defaultWorkers := fs.ScanWorkers
	serial := indexWithWorkers(t, 1)
	for _, workers := range []int{defaultWorkers, 4096, 0, -1} {
		t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
			pooled := indexWithWorkers(t, workers)
			if !reflect.DeepEqual(indexPaths(serial), indexPaths(pooled)) {
				t.Errorf("pooled index differs from serial\nserial: %v\npooled: %v",
					indexPaths(serial), indexPaths(pooled))
			}
			for _, path := range []string{wtA, wtB} {
				if got, want := worktreeLastUsed(path, pooled, nil, time.Now()), worktreeLastUsed(path, serial, nil, time.Now()); !got.Equal(want) {
					t.Errorf("LAST USED for %s = %s, want %s (workers=%d)", path, got, want, workers)
				}
			}
		})
	}
}

// indexWithWorkers indexes the sandbox with a pinned pool size. The global is
// restored on return, so a later read can never observe a pinned value.
func indexWithWorkers(t *testing.T, workers int) agent.SessionIndex {
	t.Helper()
	old := fs.ScanWorkers
	fs.ScanWorkers = workers
	defer func() { fs.ScanWorkers = old }()
	idx, err := harness.IndexSessions(agent.Agents(), harness.SessionErrPolicy{FailClosed: true})
	if err != nil {
		t.Fatalf("harness.IndexSessions(workers=%d): %v", workers, err)
	}
	return idx
}
