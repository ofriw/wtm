package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wtm/internal/agent"
	"wtm/internal/fs"
	"wtm/internal/testutil"
)

// pi_test.go — Tier-1 contracts for pi.go against the real agent-dir layout
// and real git repos. No mocks.

// mustIndexSessions builds the session index once for a test, failing on error.
func mustIndexSessions(t *testing.T) agent.SessionIndex {
	t.Helper()
	idx, err := IndexSessions(agent.Agents(), SessionErrPolicy{FailClosed: true})
	if err != nil {
		t.Fatalf("IndexSessions: %v", err)
	}
	return idx
}

// idxContains reports whether idx maps fs.Canonical(wt) to a ref holding p.
func idxContains(idx agent.SessionIndex, wt, p string) bool {
	for _, r := range idx[fs.Canonical(wt)] {
		if r.Path == p {
			return true
		}
	}
	return false
}

func TestIndexPiSessions(t *testing.T) {
	sandbox(t)
	wt := t.TempDir()

	t.Run("canonical cwd match", func(t *testing.T) {
		p := mkSession(t, wt, "s1", time.Now())
		idx := mustIndexSessions(t)
		if !idxContains(idx, wt, p) {
			t.Fatalf("index[%s] = %v, want %s", fs.Canonical(wt), idx[fs.Canonical(wt)], p)
		}
	})

	t.Run("symlinked worktree path still matches", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "wtlink")
		testutil.MustSymlink(t, wt, link)
		p := mkSession(t, link, "s2", time.Now())
		idx := mustIndexSessions(t)
		if !idxContains(idx, wt, p) {
			t.Fatalf("index(real) = %v, want %s", idx[fs.Canonical(wt)], p)
		}
		if !idxContains(idx, link, p) {
			t.Fatalf("index(link) = %v, want %s", idx[fs.Canonical(link)], p)
		}
	})

	t.Run("recursive walk ignores non-jsonl entries", func(t *testing.T) {
		base := filepath.Join(agent.PiAgent.ConfigDir(), "sessions")
		header := "{\"cwd\":" + fmt.Sprintf("%q", wt) + "}\n"
		testutil.WriteFile(t, filepath.Join(base, "loose.jsonl"), header, 0o644)
		testutil.WriteFile(t, filepath.Join(base, "sdir", "notes.txt"), header, 0o644)
		idx := mustIndexSessions(t)
		if !idxContains(idx, wt, filepath.Join(base, "loose.jsonl")) {
			t.Fatalf("recursive walk must index a loose jsonl session")
		}
		for _, r := range idx[fs.Canonical(wt)] {
			if strings.HasSuffix(r.Path, "notes.txt") {
				t.Fatalf("non-session entry returned: %s", r.Path)
			}
		}
	})
}

// TestIndexSessionsSymlinkedRoot pins that a symlinked session root still
// indexes: WalkDir never descends a symlink, so the root is resolved first —
// otherwise a dotfiles-style symlink would hide live sessions as UNUSED.
func TestIndexSessionsSymlinkedRoot(t *testing.T) {
	sb := sandbox(t)
	wt := t.TempDir()
	sessions := filepath.Join(sb.AgentDir, "sessions")
	if err := os.RemoveAll(sessions); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(t.TempDir(), "sessions")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.MustSymlink(t, real, sessions)

	p := mkSession(t, wt, "s1", time.Now())
	want, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	idx := mustIndexSessions(t)
	if !idxContains(idx, wt, want) {
		t.Fatalf("symlinked root: index[%s] = %v, want %s", fs.Canonical(wt), idx[fs.Canonical(wt)], want)
	}
}

func TestLastUsed(t *testing.T) {
	sandbox(t)
	wt := t.TempDir()
	idx := mustIndexSessions(t)
	if got, err := SessionLastUsed(wt, idx, false, nil); err != nil || !got.IsZero() {
		t.Fatalf("SessionLastUsed with no sessions = %v, err %v, want zero", got, err)
	}
	newest := time.Unix(2_000_000, 0)
	mkSession(t, wt, "old", time.Unix(1_000_000, 0))
	mkSession(t, wt, "new", newest)
	idx = mustIndexSessions(t)
	if got, err := SessionLastUsed(wt, idx, false, nil); err != nil || !got.Equal(newest) {
		t.Fatalf("SessionLastUsed = %v, err %v, want %v", got, err, newest)
	}
}

func TestPurgePiSessions(t *testing.T) {
	sandbox(t)
	wt := t.TempDir()
	other := t.TempDir()
	p1 := mkSession(t, wt, "d1", time.Now())
	p2 := mkSession(t, wt, "d2", time.Now())
	keep := mkSession(t, other, "d3", time.Now())

	n, err := PurgeSessions(wt, mustIndexSessions(t))
	if err != nil {
		t.Fatalf("PurgeSessions: %v", err)
	}
	if n != 2 {
		t.Fatalf("purged %d, want 2", n)
	}
	for _, p := range []string{p1, p2} {
		if fs.Exists(p) {
			t.Fatalf("session file survived: %s", p)
		}
		if fs.Exists(filepath.Dir(p)) {
			t.Fatalf("emptied session dir survived: %s", filepath.Dir(p))
		}
	}
	if !fs.Exists(keep) {
		t.Fatalf("other worktree session was purged: %s", keep)
	}
}

// TestCopyPiHarnessMCP pins the explicit MCP seed: every recognized config
// copies whenever the source has one and the checkout does not, ignored or
// not. The ordinary-file control proves the exemption is MCP-only: gated .pi
// files copy solely when ignored, and the native config is owned by the seed
// alone (the .pi walk skips it instead of re-gating it).
func TestCopyPiHarnessMCP(t *testing.T) {
	for _, rel := range MCPConfigFiles() {
		for _, ignored := range []bool{false, true} {
			tag := "unignored"
			if ignored {
				tag = "ignored"
			}
			t.Run(rel+"/"+tag, func(t *testing.T) {
				src := testutil.InitRepo(t, "main")
				dst := testutil.InitRepo(t, "main")
				if ignored {
					testutil.WriteFile(t, filepath.Join(dst, ".gitignore"), ".mcp.json\n.pi/mcp.json\n.pi/note.txt\n", 0o644)
				}
				dstFile := filepath.Join(dst, rel)

				if err := CopyHarness(src, dst); err != nil {
					t.Fatalf("absent src no-op: %v", err)
				}
				if fs.Exists(dstFile) {
					t.Fatalf("absent source must not create %s", rel)
				}

				testutil.WriteFile(t, filepath.Join(src, rel), "SRC", 0o644)
				testutil.WriteFile(t, filepath.Join(src, ".pi", "note.txt"), "NOTE", 0o644)
				if err := CopyHarness(src, dst); err != nil {
					t.Fatalf("CopyHarness: %v", err)
				}
				if b, _ := os.ReadFile(dstFile); string(b) != "SRC" {
					t.Fatalf("%s %s = %q, want SRC", rel, tag, b)
				}
				if got := fs.Exists(filepath.Join(dst, ".pi", "note.txt")); got != ignored {
					t.Fatalf("gated control copied=%v, want %v", got, ignored)
				}

				testutil.WriteFile(t, dstFile, "DST", 0o644)
				if err := CopyHarness(src, dst); err != nil {
					t.Fatalf("re-copy: %v", err)
				}
				if b, _ := os.ReadFile(dstFile); string(b) != "DST" {
					t.Fatalf("existing %s overwritten: %q", rel, b)
				}
			})
		}
	}
}

// TestCorruptMCPConfigTreatedAsAbsent pins that an existing but unparseable
// MCP config warns and counts as absent: status must never claim it healthy.
func TestCorruptMCPConfigTreatedAsAbsent(t *testing.T) {
	for _, rel := range MCPConfigFiles() {
		root := t.TempDir()
		testutil.WriteFile(t, filepath.Join(root, rel), "{not json", 0o644)
		if configs := MCPConfigs(root, nil); configs[rel] {
			t.Fatalf("corrupt %s must count as absent, got %v", rel, configs)
		}
	}
}

func TestCopyPiHarnessPI(t *testing.T) {
	src := testutil.InitRepo(t, "main")
	dst := testutil.InitRepo(t, "main")
	testutil.WriteFile(t, filepath.Join(dst, ".gitignore"), ".pi/ignored.txt\n.pi/keep.txt\n", 0o644)
	testutil.WriteFile(t, filepath.Join(dst, ".pi", "tracked.txt"), "from-dst", 0o644)
	testutil.GitCommit(t, dst, "tracked pi file", ".gitignore", ".pi/tracked.txt")
	testutil.WriteFile(t, filepath.Join(dst, ".pi", "keep.txt"), "keep", 0o644)

	testutil.WriteFile(t, filepath.Join(src, ".pi", "ignored.txt"), "from-src", 0o644)
	testutil.WriteFile(t, filepath.Join(src, ".pi", "keep.txt"), "from-src", 0o644)
	testutil.WriteFile(t, filepath.Join(src, ".pi", "tracked.txt"), "from-src", 0o644)
	testutil.WriteFile(t, filepath.Join(src, ".pi", "plain.txt"), "from-src", 0o644)

	if err := CopyHarness(src, dst); err != nil {
		t.Fatalf("CopyHarness: %v", err)
	}
	piFile := func(rel string) string { return filepath.Join(dst, ".pi", rel) }
	if b, _ := os.ReadFile(piFile("ignored.txt")); string(b) != "from-src" {
		t.Fatalf("dst-ignored file = %q, want from-src", b)
	}
	if b, _ := os.ReadFile(piFile("keep.txt")); string(b) != "keep" {
		t.Fatalf("existing dst file overwritten: %q", b)
	}
	if b, _ := os.ReadFile(piFile("tracked.txt")); string(b) != "from-dst" {
		t.Fatalf("dst-tracked file overwritten: %q", b)
	}
	if fs.Exists(piFile("plain.txt")) {
		t.Fatal("src-unignored file must not be copied")
	}
}

// TestCorruptMCPConfigWarnsThroughRenderer pins that the corrupt-config warning
// travels through the Progress handle, not a raw stderr write that the next
// renderer frame would erase. (Root's *progress turns Warnf into a notice;
// that routing is pinned by the root progress tests.)
func TestCorruptMCPConfigWarnsThroughRenderer(t *testing.T) {
	root := t.TempDir()
	testutil.WriteFile(t, filepath.Join(root, agent.ProjectMCPFile), "{not json", 0o644)
	p := &capturingProgress{}
	MCPConfigs(root, p)
	if len(p.warns) != 1 || !strings.Contains(p.warns[0], agent.ProjectMCPFile) {
		t.Fatalf("warns = %v, want one warning naming %s", p.warns, agent.ProjectMCPFile)
	}
}
