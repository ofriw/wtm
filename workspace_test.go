package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wtm/internal/agent"
	"wtm/internal/fs"
	"wtm/internal/git"
	"wtm/internal/testutil"
)

// TestDiscoveryRawScanFailureSurfaces pins the discovery-failure contract at
// the CLI edge: a failing raw git scan fails the command and surfaces its error,
// so a user sees why discovery could not proceed.
func TestDiscoveryRawScanFailureSurfaces(t *testing.T) {
	sandbox(t)
	nonRepo := t.TempDir()
	_, stderr, rc := runWTM(t, nonRepo, nil, "--root", nonRepo, "status")
	if rc != 1 {
		t.Fatalf("rc = %d, want 1\nstderr: %s", rc, stderr)
	}
	if !strings.Contains(stderr, "git worktree list") || !strings.Contains(stderr, "not a git repository") {
		t.Fatalf("raw-scan failure did not surface; stderr:\n%s", stderr)
	}
}

// TestScanWorktreesWarningOrder pins the diagnostic contract: workers may run
// in any order, but warnings emit in input order, so identical inventories
// produce identical stderr. Malformed MCP configs give every worktree exactly
// one warning without needing a git repository.
func TestScanWorktreesWarningOrder(t *testing.T) {
	const worktrees, runs = 8, 10
	in := discoveryInputs{raw: make([]git.Worktree, worktrees)}
	want := make([]string, worktrees)
	for i := range in.raw {
		dir := t.TempDir()
		testutil.WriteFile(t, filepath.Join(dir, agent.ProjectMCPFile), "{broken\n", 0o644)
		in.raw[i] = git.Worktree{Path: dir}
		want[i] = fs.Canonical(dir)
	}
	for run := range runs {
		events := make(chan progressEvent, 4*worktrees+8)
		p := &progress{ctx: context.Background(), events: events}
		if _, err := scanWorktrees(in, p, time.Now()); err != nil {
			t.Fatal(err)
		}
		close(events)
		var notices []string
		for ev := range events {
			if ev.kind == evNotice {
				notices = append(notices, ev.text)
			}
		}
		if len(notices) != worktrees {
			t.Fatalf("run %d: %d notices, want %d", run, len(notices), worktrees)
		}
		for i, text := range notices {
			if !strings.Contains(text, filepath.Join(want[i], agent.ProjectMCPFile)) {
				t.Fatalf("run %d: notice %d = %q, want warning for %s", run, i, text, want[i])
			}
		}
	}
}
