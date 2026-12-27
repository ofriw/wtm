package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
	"wtm/internal/agent"
	"wtm/internal/testutil"
)

func requireSessionTime(t *testing.T, owner string, idx agent.SessionIndex, want time.Time) {
	t.Helper()
	for _, strict := range []bool{false, true} {
		got, err := SessionLastUsed(owner, idx, strict, nil)
		if err != nil || !got.Equal(want) {
			t.Fatalf("last used (strict=%v) = %s, %v; want %s", strict, got, err, want)
		}
	}
	if got, err := SessionLastUsed(owner, idx, false, nil); err != nil || !got.Equal(want) {
		t.Fatalf("display last used = %s, %v; want %s", got, err, want)
	}
}

func TestSharedSessionSafetyLastUsedContract(t *testing.T) {
	forSessionAgents(t, func(t *testing.T, a agent.Agent) {
		owner := t.TempDir()
		requireSessionTime(t, owner, agent.SessionIndex{}, time.Time{})
		newest := time.Unix(2_000_000, 0)
		content := fmt.Sprintf("{\"cwd\":%q}\n", owner)
		safetySession(t, a, "old", content, newest.Add(-time.Hour))
		safetySession(t, a, "new", content, newest)
		idx, _, err := IndexSessionsStrict(nil)
		if err != nil {
			t.Fatal(err)
		}
		requireSessionTime(t, owner, idx, newest)
	})
}

func TestSharedSessionSafetyReplacedIndexedFile(t *testing.T) {
	forSessionAgents(t, func(t *testing.T, a agent.Agent) {
		owner := t.TempDir()
		p := safetySession(t, a, "owned", fmt.Sprintf("{\"cwd\":%q}\n", owner), time.Now())
		idx := mustIndexSessions(t)
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(t.TempDir(), "foreign.jsonl")
		testutil.WriteFile(t, target, "{}\n", 0o600)
		testutil.MustSymlink(t, target, p)
		if _, err := SessionLastUsed(owner, idx, true, nil); err == nil {
			t.Fatal("indexed transcript replaced by a symlink must stop removal checks")
		}
	})
}

func TestSharedSessionSafetySymlinkedRoot(t *testing.T) {
	forSessionAgents(t, func(t *testing.T, a agent.Agent) {
		root := filepath.Join(a.ConfigDir(), a.SessionSubdir)
		if err := os.RemoveAll(root); err != nil {
			t.Fatal(err)
		}
		testutil.MustSymlink(t, t.TempDir(), root)
		owner := t.TempDir()
		p := safetySession(t, a, "owned", fmt.Sprintf("{\"cwd\":%q}\n", owner), time.Now())
		resolved, err := filepath.EvalSymlinks(p)
		if err != nil {
			t.Fatal(err)
		}
		idx, evidence, err := IndexSessionsStrict(nil)
		if err != nil || len(evidence) != 0 || !idxContains(idx, owner, resolved) {
			t.Fatalf("symlinked root must retain verified ownership: %v, %v, %v", idx, evidence, err)
		}
	})
}
