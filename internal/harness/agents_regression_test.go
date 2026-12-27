package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/fs"
	"wtm/internal/testutil"
)

func TestClaudeMetadataBeforeOwner(t *testing.T) {
	sandbox(t)
	owner := t.TempDir()
	stamp := time.Now().Add(-time.Hour).Truncate(time.Second)
	path := mkClaudeSession(t, owner, "metadata-first", stamp)
	idx := mustIndexSessions(t)
	used, err := SessionLastUsed(owner, idx, false, nil)
	if !idxContains(idx, owner, path) || err != nil || !used.Equal(stamp) {
		t.Fatalf("metadata-first transcript not attributed to %s at %s", owner, stamp)
	}
}

// Unknown files must survive even when the only indexed owner is removed.
func TestPurgePreservesUnattributedFiles(t *testing.T) {
	for _, name := range []string{"malformed", "oversized", "artifact", "late-owner"} {
		t.Run(name, func(t *testing.T) {
			sandbox(t)
			owner := t.TempDir()
			owned := mkClaudeSession(t, owner, "collision", time.Now())
			keep := filepath.Join(filepath.Dir(owned), name+".jsonl")
			content := unownedTranscript(t, name)
			testutil.WriteFile(t, keep, content, 0o644)
			idx := mustIndexSessions(t)
			if name == "late-owner" {
				testutil.WriteFile(t, keep, testutil.ClaudeTranscript(t.TempDir()), 0o644)
			}
			assertPurgeKeepsFile(t, owner, idx, owned, keep)
		})
	}
}

func unownedTranscript(t *testing.T, name string) string {
	t.Helper()
	if name == "oversized" {
		return "{\"cwd\":\"" + strings.Repeat("x", 4<<20) + "\"}\n"
	}
	if name == "artifact" {
		return "{\"type\":\"queue-operation\",\"cwd\":null}\n"
	}
	return "not valid JSON\n"
}

func assertPurgeKeepsFile(t *testing.T, owner string, idx agent.SessionIndex, owned, keep string) {
	t.Helper()
	before, err := os.ReadFile(keep)
	if err != nil {
		t.Fatal(err)
	}
	assertOwnedSessionPurged(t, owner, idx, owned)
	after, err := os.ReadFile(keep)
	if err != nil || string(after) != string(before) {
		t.Fatalf("unrelated history changed: %s: %v", keep, err)
	}
}

// A transcript can become unreadable after indexing; purge cannot remove it
// merely because it shares the indexed owner's directory.
func TestPurgePreservesUnreadableFile(t *testing.T) {
	sandbox(t)
	owner := t.TempDir()
	owned := mkClaudeSession(t, owner, "collision", time.Now())
	idx := mustIndexSessions(t)
	keep := filepath.Join(filepath.Dir(owned), "unreadable.jsonl")
	testutil.WriteFile(t, keep, testutil.ClaudeTranscript(t.TempDir()), 0o644)
	makeUnreadable(t, keep)
	assertOwnedSessionPurged(t, owner, idx, owned)
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("unreadable history removed: %v", err)
	}
}

func assertOwnedSessionPurged(t *testing.T, owner string, idx agent.SessionIndex, owned string) {
	t.Helper()
	n, err := PurgeSessions(owner, idx)
	if err != nil || n != 1 || fs.Exists(owned) {
		t.Fatalf("purge: count=%d error=%v owned survives=%v", n, err, fs.Exists(owned))
	}
}

func makeUnreadable(t *testing.T, path string) { testutil.MakeUnreadable(t, path) }

func unlistableSessionFixture(t *testing.T) (owner, owned, blocked string) {
	t.Helper()
	sandbox(t)
	owner = t.TempDir()
	owned = mkClaudeSession(t, owner, "visible", time.Now())
	blocked = filepath.Join(agent.ClaudeAgent.ConfigDir(), agent.ClaudeAgent.SessionSubdir, "blocked")
	testutil.WriteFile(t, filepath.Join(blocked, "inside.jsonl"), testutil.ClaudeTranscript(owner), 0o644)
	if err := os.Chmod(blocked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0o755) })
	if _, err := os.ReadDir(blocked); err == nil {
		t.Skip("host allows listing mode-000 directories")
	}
	return
}

// Hidden child contents cannot prove inactivity, so reclamation must stop.
func TestIndexRejectsUnlistableDirectory(t *testing.T) {
	_, _, blocked := unlistableSessionFixture(t)
	if _, err := IndexSessions(agent.Agents(), SessionErrPolicy{FailClosed: true}); err == nil || !strings.Contains(err.Error(), blocked) {
		t.Fatalf("strict index must identify unreadable child %s: %v", blocked, err)
	}
}

func TestIndexWarnsOnUnlistableDirectory(t *testing.T) {
	owner, owned, blocked := unlistableSessionFixture(t)
	var idx agent.SessionIndex
	warning := testutil.CaptureStderr(t, func() {
		var err error
		idx, err = IndexSessions(agent.Agents(), SessionErrPolicy{})
		if err != nil {
			t.Fatalf("lenient index: %v", err)
		}
	})
	if !strings.Contains(warning, blocked) || !strings.Contains(warning, core.WarnPrefix) {
		t.Fatalf("unreadable child warning missing: %q", warning)
	}
	if !idxContains(idx, owner, owned) {
		t.Fatalf("sibling session not indexed: %s", owned)
	}
}

// A dangling symlink named like a session holds nothing to attribute or purge,
// so the walk must skip it instead of failing the index.
func TestIndexSkipsDanglingSessionSymlink(t *testing.T) {
	sandbox(t)
	owner := t.TempDir()
	owned := mkClaudeSession(t, owner, "real", time.Now())
	ghost := filepath.Join(filepath.Dir(owned), "ghost.jsonl")
	if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), ghost); err != nil {
		t.Fatal(err)
	}

	idx, err := IndexSessions(agent.Agents(), SessionErrPolicy{FailClosed: true})
	if err != nil {
		t.Fatalf("dangling symlink must not abort indexing: %v", err)
	}
	if !idxContains(idx, owner, owned) {
		t.Fatalf("sibling session not indexed: %s", owned)
	}
}

// With no harness state dir resolvable (no env override, no HOME), every
// harness silently contributes nothing: an empty index, no error.
func TestIndexSessionsWithoutHome(t *testing.T) {
	sandbox(t)
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", "") // os.UserHomeDir fails; harness state is unknowable
	idx, err := IndexSessions(agent.Agents(), SessionErrPolicy{FailClosed: true})
	if err != nil {
		t.Fatalf("IndexSessions without HOME: %v", err)
	}
	if len(idx) != 0 {
		t.Fatalf("index without HOME must be empty, got %v", idx)
	}
}

func TestClaudeOwnerRecordBound(t *testing.T) {
	sandbox(t)
	owner := t.TempDir()
	inside := mkClaudeSession(t, owner, "inside", time.Now())
	dir := filepath.Dir(inside)
	atBound := filepath.Join(dir, "at-bound.jsonl")
	testutil.WriteFile(t, atBound, testutil.CwdAfterRecords(owner, agent.MaxSessionOwnerRecords-1), 0o644)
	pastBound := filepath.Join(dir, "past-bound.jsonl")
	testutil.WriteFile(t, pastBound, testutil.CwdAfterRecords(owner, agent.MaxSessionOwnerRecords), 0o644)

	idx := mustIndexSessions(t)
	if !idxContains(idx, owner, atBound) {
		t.Fatalf("owner at record %d must be indexed", agent.MaxSessionOwnerRecords-1)
	}
	if idxContains(idx, owner, pastBound) {
		t.Fatalf("owner past record %d must be unknown", agent.MaxSessionOwnerRecords)
	}
	n, err := PurgeSessions(owner, idx)
	if err != nil || n != 2 {
		t.Fatalf("purge: count=%d error=%v, want 2", n, err)
	}
	if !fs.Exists(pastBound) {
		t.Fatalf("history past the owner bound must survive purge: %s", pastBound)
	}
}

func TestIndexUnreadableSessionRootIsFatal(t *testing.T) {
	sandbox(t)
	owner := t.TempDir()
	mkClaudeSession(t, owner, "visible", time.Now())
	root := filepath.Join(agent.ClaudeAgent.ConfigDir(), agent.ClaudeAgent.SessionSubdir)
	if err := os.Chmod(root, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
	if _, err := os.ReadDir(root); err == nil {
		t.Skip("host allows listing mode-000 session root")
	}
	if _, err := IndexSessions(agent.Agents(), SessionErrPolicy{FailClosed: true}); err == nil || !strings.Contains(err.Error(), root) {
		t.Fatalf("strict index on unreadable root = %v, want error naming %s", err, root)
	}
	warning := testutil.CaptureStderr(t, func() {
		if _, err := IndexSessions(agent.Agents(), SessionErrPolicy{}); err != nil {
			t.Fatalf("display index on unreadable root: %v", err)
		}
	})
	if !strings.Contains(warning, root) {
		t.Fatalf("display warning must name %s, got %q", root, warning)
	}
}
