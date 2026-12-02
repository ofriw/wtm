//go:build !windows

package fs

import (
	"context"
	"testing"
	"time"
)

// TestChildCommandClearedScopeDetachesKill proves a cleared kill scope leaves
// ChildCommand outside cancellation: the child survives the parent's cancel.
func TestChildCommandClearedScopeDetachesKill(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ChildCtx.Store(&ctx)
	ChildCtx.Store(nil) // clear the scope; kill must detach
	defer cancel()

	cmd := ChildCommand("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	cancel()
	select {
	case <-done:
		t.Fatal("cleared-scope child exited on cancel")
	case <-time.After(200 * time.Millisecond):
	}
	_ = cmd.Process.Kill()
	if err := <-done; err == nil {
		t.Fatal("killed child exited cleanly")
	}
}
