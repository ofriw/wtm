package main

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"wtm/internal/agent"
	"wtm/internal/fs"
	"wtm/internal/harness"
	"wtm/internal/testutil"
)

func TestCorruptNativeMCPStatusConsistent(t *testing.T) {
	sandbox(t)
	repo := nativeRepo(t)
	testutil.WriteFile(t, filepath.Join(repo, agent.PiNativeMCPFile), "{broken\n", 0o644)
	for _, args := range [][]string{{"status"}, {"status", "--wide"}, {"status", "--json"}} {
		out, errOut, rc := runWTM(t, repo, nil, args...)
		// The warning renders an OS-native path (agents.go filepath.Join); normalize
		// the haystack so the logical forward-slash constant still matches on Windows.
		if rc != 0 || !strings.Contains(filepath.ToSlash(errOut), agent.PiNativeMCPFile) || !strings.Contains(errOut, "treating as absent") {
			t.Fatalf("%v: rc=%d warning=%s", args, rc, errOut)
		}
		assertNativeMCPAbsent(t, args, out)
	}
}

func assertNativeMCPAbsent(t *testing.T, args []string, out string) {
	t.Helper()
	if args[len(args)-1] != "--json" {
		if args[len(args)-1] == "--wide" {
			assertStatusTableCells(t, out, []string{"PI", "MCP"}, "n/a")
		} else {
			assertStatusTableCells(t, out, []string{"INTEGRATIONS"}, "-")
		}
		return
	}
	for _, w := range decodeStatus(t, out) {
		for _, id := range []string{"pi", "mcp"} {
			if got := w.Integrations[id]; got != "n/a" {
				t.Fatalf("corrupt config reports %s=%q, want absent", id, got)
			}
		}
	}
}

// Table gutters separate columns; spaces inside LAST USED remain part of its cell.

func statusTableCells(line string) []string {
	return statusTableGutter.Split(strings.TrimSpace(line), -1)
}

func assertStatusTableCells(t *testing.T, out string, names []string, want string) {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 2 {
		t.Fatalf("status table has no rows: %s", out)
	}
	headers := statusTableCells(lines[0])
	for _, name := range names {
		i := slices.Index(headers, name)
		for _, line := range lines[1:] {
			cells := statusTableCells(line)
			if i < 0 || i >= len(cells) || len(cells) != len(headers) || cells[i] != want {
				t.Fatalf("status column %s must be %q: %s", name, want, out)
			}
		}
	}
}

func decodeStatus(t *testing.T, out string) []jsonWorktree {
	t.Helper()
	var rows []jsonWorktree
	if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) == 0 {
		t.Fatalf("invalid status inventory: %v: %s", err, out)
	}
	return rows
}

func TestClaudeTranscriptKeepsOldWorktreeActive(t *testing.T) {
	sandbox(t)
	setTTL(t, "30d")
	old := time.Now().Add(-400 * 24 * time.Hour).Truncate(time.Second)
	t.Setenv("GIT_AUTHOR_DATE", old.Format(time.RFC3339))
	t.Setenv("GIT_COMMITTER_DATE", old.Format(time.RFC3339))
	repo := nativeRepo(t)
	wt := filepath.Join(filepath.Dir(repo), "old-worktree")
	testutil.GitWorktreeAdd(t, repo, wt, "old-worktree", "main")
	// Git activity now participates alongside sessions; isolate the transcript.
	backdateGitActivity(t, wt, old)
	assertTranscriptActivity(t, repo, wt)
}

func assertTranscriptActivity(t *testing.T, repo, wt string) {
	t.Helper()
	assertCLIWorktreeActivity(t, repo, wt, "UNUSED", time.Time{})
	stamp := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	mkClaudeSession(t, wt, "recent", stamp)
	assertCLIWorktreeActivity(t, repo, wt, "ACTIVE", stamp)
	out, errOut, rc := runWTM(t, repo, nil, "gc", "--all", "--yes", "--json")
	if rc != 0 || !fs.Exists(wt) {
		t.Fatalf("recent Claude activity must prevent GC: rc=%d stderr=%s output=%s", rc, errOut, out)
	}
	assertWorktreeListed(t, repo, wt)
}

func assertCLIWorktreeActivity(t *testing.T, repo, path, status string, stamp time.Time) {
	t.Helper()
	out, errOut, rc := runWTM(t, repo, nil, "status", "--json")
	if rc != 0 {
		t.Fatalf("status: rc=%d stderr=%s", rc, errOut)
	}
	for _, w := range decodeStatus(t, out) {
		if fs.Canonical(w.Path) == fs.Canonical(path) {
			if w.Status != status || (!stamp.IsZero() && (w.LastUsed == nil || *w.LastUsed != stamp.UTC().Format(time.RFC3339))) {
				t.Fatalf("activity: got %+v, want %s at %s", w, status, stamp)
			}
			return
		}
	}
	t.Fatalf("worktree absent from status: %s", path)
}

// Destructive indexing refuses an unreadable root; display reports the gap
// without blocking the inventory.

// Table gutters separate columns; spaces inside LAST USED remain part of its cell.
var statusTableGutter = regexp.MustCompile(`\s{2,}`)

// TestUnreadableSessionFailClosed pins the one policy split: reclamation must
// refuse to act on an incomplete index, while read-only discovery discloses the
// unreadable transcript and reports what it knows.
func TestUnreadableSessionFailClosed(t *testing.T) {
	sandbox(t)
	repo := nativeRepo(t)
	path := mkClaudeSession(t, repo, "unreadable", time.Now())
	makeUnreadable(t, path)

	if _, err := harness.IndexSessions(agent.Agents(), harness.SessionErrPolicy{FailClosed: true}); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("reclamation index must fail on unreadable transcript %s: %v", path, err)
	}
	var idx agent.SessionIndex
	warned := testutil.CaptureStderr(t, func() {
		var err error
		idx, err = harness.IndexSessions(agent.Agents(), harness.SessionErrPolicy{})
		if err != nil {
			t.Fatalf("discovery index must not fail: %v", err)
		}
	})
	if !strings.Contains(warned, path) || !strings.Contains(warned, warnPrefix) {
		t.Fatalf("discovery must warn about %s, got %q", path, warned)
	}
	if len(idx[fs.Canonical(repo)]) != 0 {
		t.Fatalf("unreadable transcript indexed as owned: %v", idx[fs.Canonical(repo)])
	}

	_, errOut, rc := runWTM(t, repo, nil, "status", "--json")
	if rc != 0 {
		t.Fatalf("status must not fail on an unreadable transcript: rc=%d stderr=%s", rc, errOut)
	}
	if !strings.Contains(errOut, path) {
		t.Fatalf("status must disclose the unreadable transcript %s: %s", path, errOut)
	}
}

// TestReclaimFailsClosedOnUnreadableSession pins the user-facing half of the
// policy: naming a branch is consent, but reclamation still refuses to run on an
// index that skipped an unreadable transcript, because that transcript may be
// the only evidence the worktree is in use.
// TestReclaimFailsClosedOnUnreadableSession pins the user-facing half of the
// policy: naming a branch is consent, but reclamation still refuses to run on an
// index that skipped an unreadable transcript, because that transcript may be
// the only evidence the worktree is in use.
func TestReclaimFailsClosedOnUnreadableSession(t *testing.T) {
	sandbox(t)
	repo := nativeRepo(t)
	linked := fs.Canonical(filepath.Join(filepath.Dir(repo), "linked"))
	testutil.GitWorktreeAdd(t, repo, linked, "feat", "refs/heads/main")
	session := mkClaudeSession(t, linked, "unreadable", time.Now())
	makeUnreadable(t, session)

	_, errOut, rc := runWTM(t, repo, nil, "delete", "feat", "--yes")
	if rc == 0 {
		t.Fatalf("delete must abort on an unreadable transcript: stderr=%s", errOut)
	}
	if !strings.Contains(errOut, session) {
		t.Fatalf("delete must name the unreadable transcript %s: %s", session, errOut)
	}
	if !fs.Exists(linked) {
		t.Fatalf("worktree removed despite an incomplete session index: %s", linked)
	}
}

// TestAgentDescriptorsComplete pins the fields the shared code dereferences, so
// a future harness that omits one fails here instead of panicking at runtime.
func TestAgentDescriptorsComplete(t *testing.T) {
	seen := map[string]bool{}
	for _, a := range agent.Agents() {
		if a.Name == "" || a.StatusToken == "" || a.ConfigDirEnv == "" || a.SessionSubdir == "" || a.SessionOwner == nil || a.ParseUsage == nil {
			t.Errorf("agent %q has an empty required field: %+v", a.Name, a)
		}
		if seen[a.Name] {
			t.Errorf("duplicate agent name %q", a.Name)
		}
		seen[a.Name] = true
	}
}

// TestClaudeOwnerRecordBound pins agent.MaxSessionOwnerRecords: an owner within the
// bound is indexed, one past it is unknown, and unknown history survives purge.
