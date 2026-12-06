package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wtm/internal/fs"
	"wtm/internal/testutil"
)

// birthtime_test.go — the AGE fact beyond the worktree wiring: the platform
// helper and the mtime-independence that fixes the reported young-age bug.

// TestWorktreeCreatedIgnoresGitMtime pins the bug this contract fixes: a main
// worktree's .git is a directory that git re-stamps on every index write, so a
// young mtime must never become AGE.
func TestWorktreeCreatedIgnoresGitMtime(t *testing.T) {
	t.Setenv(createdAtEnv, "")
	_ = os.Unsetenv(createdAtEnv)
	dir := t.TempDir()
	gitDir := filepath.Join(dir, ".git")
	if err := os.Mkdir(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A future stamp cannot lower a birth time, so this isolates the mtime
	// read: on APFS an mtime set before the birth time rewrites the birth.
	stamp := time.Now().Add(365 * 24 * time.Hour)
	if err := os.Chtimes(gitDir, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	got := worktreeCreated(dir, time.Now())
	if got.Equal(stamp) {
		t.Fatalf("worktreeCreated read the .git mtime %v", stamp)
	}
	if birth := fs.FileBirthTime(gitDir); birth.IsZero() {
		if os.Getenv(testutil.RequireBtimeEnv) != "" {
			t.Fatal("filesystem records no birth time, but WTM_REQUIRE_BTIME requires one")
		}
		t.Skip("filesystem records no birth time")
	} else if !got.Equal(birth) {
		t.Errorf("worktreeCreated = %v, want the birth time %v", got, birth)
	}
}

// TestWarnCreatedAtEnv pins the test-seam warning: malformed values are
// disclosed once at dispatch, before any renderer, and stay silent elsewhere.
func TestWarnCreatedAtEnv(t *testing.T) {
	t.Setenv(createdAtEnv, "nope")
	warned := captureStderr(t, func() {
		_ = dispatch("bogus", &globals{color: colorAuto, progress: progressAuto}, nil)
	})
	if n := strings.Count(warned, `WTM_CREATED_AT "nope"`); n != 1 {
		t.Errorf("disclosures = %d, want 1: %q", n, warned)
	}
	t.Setenv(createdAtEnv, "2020-01-01T00:00:00Z")
	if silent := captureStderr(t, warnCreatedAtEnv); silent != "" {
		t.Errorf("a valid seam must stay silent: %q", silent)
	}
}
