package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"wtm/internal/agent"
	"wtm/internal/fs"
	"wtm/internal/testutil"
)

func TestClaudeMetadataBeforeOwner(t *testing.T) {
	sandbox(t)
	owner := t.TempDir()
	stamp := time.Now().Add(-time.Hour).Truncate(time.Second)
	path := mkClaudeSession(t, owner, "metadata-first", stamp)
	idx := mustIndexSessions(t)
	used, err := sessionLastUsed(owner, idx, false, nil)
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
				testutil.WriteFile(t, keep, claudeTranscript(t.TempDir()), 0o644)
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

func assertPurgeKeepsFile(t *testing.T, owner string, idx sessionIndex, owned, keep string) {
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
	testutil.WriteFile(t, keep, claudeTranscript(t.TempDir()), 0o644)
	makeUnreadable(t, keep)
	assertOwnedSessionPurged(t, owner, idx, owned)
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("unreadable history removed: %v", err)
	}
}

func assertOwnedSessionPurged(t *testing.T, owner string, idx sessionIndex, owned string) {
	t.Helper()
	n, err := purgeSessions(owner, idx)
	if err != nil || n != 1 || fs.Exists(owned) {
		t.Fatalf("purge: count=%d error=%v owned survives=%v", n, err, fs.Exists(owned))
	}
}

func makeUnreadable(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })
	if f, err := os.Open(path); err == nil {
		_ = f.Close()
		t.Skip("host allows reading mode-000 files")
	}
}

// TestUnreadableSessionFailClosed pins the one policy split: reclamation must
// refuse to act on an incomplete index, while read-only discovery discloses the
// unreadable transcript and reports what it knows.
func TestUnreadableSessionFailClosed(t *testing.T) {
	sandbox(t)
	repo := nativeRepo(t)
	path := mkClaudeSession(t, repo, "unreadable", time.Now())
	makeUnreadable(t, path)

	if _, err := indexSessions(agent.Agents(), sessionErrPolicy{failClosed: true}); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("reclamation index must fail on unreadable transcript %s: %v", path, err)
	}
	var idx sessionIndex
	warned := captureStderr(t, func() {
		var err error
		idx, err = indexSessions(agent.Agents(), sessionErrPolicy{})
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
var statusTableGutter = regexp.MustCompile(`\s{2,}`)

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

func unlistableSessionFixture(t *testing.T) (owner, owned, blocked string) {
	t.Helper()
	sandbox(t)
	owner = t.TempDir()
	owned = mkClaudeSession(t, owner, "visible", time.Now())
	blocked = filepath.Join(agent.ClaudeAgent.ConfigDir(), agent.ClaudeAgent.SessionSubdir, "blocked")
	testutil.WriteFile(t, filepath.Join(blocked, "inside.jsonl"), claudeTranscript(owner), 0o644)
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
	if _, err := indexSessions(agent.Agents(), sessionErrPolicy{failClosed: true}); err == nil || !strings.Contains(err.Error(), blocked) {
		t.Fatalf("strict index must identify unreadable child %s: %v", blocked, err)
	}
}

func TestIndexWarnsOnUnlistableDirectory(t *testing.T) {
	owner, owned, blocked := unlistableSessionFixture(t)
	var idx sessionIndex
	warning := captureStderr(t, func() {
		var err error
		idx, err = indexSessions(agent.Agents(), sessionErrPolicy{})
		if err != nil {
			t.Fatalf("lenient index: %v", err)
		}
	})
	if !strings.Contains(warning, blocked) || !strings.Contains(warning, warnPrefix) {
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

	idx, err := indexSessions(agent.Agents(), sessionErrPolicy{failClosed: true})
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
	idx, err := indexSessions(agent.Agents(), sessionErrPolicy{failClosed: true})
	if err != nil {
		t.Fatalf("indexSessions without HOME: %v", err)
	}
	if len(idx) != 0 {
		t.Fatalf("index without HOME must be empty, got %v", idx)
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

// TestUnwiredParserFailsLoudly pins that a descriptor whose ParseUsage is not
// wired reports the loud error instead of silently returning empty usage
// (guards the deferred-wiring nil hazard).
func TestUnwiredParserFailsLoudly(t *testing.T) {
	restore := agent.PiAgent.ParseUsage
	defer func() { agent.PiAgent.ParseUsage = restore }()
	agent.PiAgent.ParseUsage = nil

	loss := newUsageLoss()
	ref := sessionRef{harness: "pi", path: "session.jsonl"}
	if s, ok := parseWorktreeSession(ref, catalog{}, newProofCache(subscriptions{}, ""), &loss, nil); ok {
		t.Fatalf("parseWorktreeSession = (%+v, true), want false on unwired parser", s)
	}
	if !loss.lost["pi"] {
		t.Errorf("pi session must be marked lost")
	}
	found := false
	for _, e := range loss.errs {
		if strings.Contains(e.Error(), "usage parser not wired for pi") {
			found = true
		}
	}
	if !found {
		t.Errorf("causes = %v, want the loud unwired-parser error", loss.errs)
	}
}

// TestClaudeOwnerRecordBound pins agent.MaxSessionOwnerRecords: an owner within the
// bound is indexed, one past it is unknown, and unknown history survives purge.
func TestClaudeOwnerRecordBound(t *testing.T) {
	sandbox(t)
	owner := t.TempDir()
	inside := mkClaudeSession(t, owner, "inside", time.Now())
	dir := filepath.Dir(inside)
	atBound := filepath.Join(dir, "at-bound.jsonl")
	testutil.WriteFile(t, atBound, cwdAfterRecords(owner, agent.MaxSessionOwnerRecords-1), 0o644)
	pastBound := filepath.Join(dir, "past-bound.jsonl")
	testutil.WriteFile(t, pastBound, cwdAfterRecords(owner, agent.MaxSessionOwnerRecords), 0o644)

	idx := mustIndexSessions(t)
	if !idxContains(idx, owner, atBound) {
		t.Fatalf("owner at record %d must be indexed", agent.MaxSessionOwnerRecords-1)
	}
	if idxContains(idx, owner, pastBound) {
		t.Fatalf("owner past record %d must be unknown", agent.MaxSessionOwnerRecords)
	}
	n, err := purgeSessions(owner, idx)
	if err != nil || n != 2 {
		t.Fatalf("purge: count=%d error=%v, want 2", n, err)
	}
	if !fs.Exists(pastBound) {
		t.Fatalf("history past the owner bound must survive purge: %s", pastBound)
	}
}

// cwdAfterRecords builds a Claude transcript with `before` cwd-less metadata
// records before the user record that carries the owner cwd.
func cwdAfterRecords(owner string, before int) string {
	var b strings.Builder
	for i := 0; i < before; i++ {
		b.WriteString("{\"type\":\"queue-operation\",\"operation\":\"dequeue\",\"cwd\":null}\n")
	}
	fmt.Fprintf(&b, "{\"type\":\"user\",\"cwd\":%q,\"message\":{\"role\":\"user\",\"content\":\"seed\"}}\n", owner)
	return b.String()
}

// Destructive indexing refuses an unreadable root; display reports the gap
// without blocking the inventory.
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
	if _, err := indexSessions(agent.Agents(), sessionErrPolicy{failClosed: true}); err == nil || !strings.Contains(err.Error(), root) {
		t.Fatalf("strict index on unreadable root = %v, want error naming %s", err, root)
	}
	warning := captureStderr(t, func() {
		if _, err := indexSessions(agent.Agents(), sessionErrPolicy{}); err != nil {
			t.Fatalf("display index on unreadable root: %v", err)
		}
	})
	if !strings.Contains(warning, root) {
		t.Fatalf("display warning must name %s, got %q", root, warning)
	}
}
