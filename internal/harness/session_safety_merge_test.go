package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wtm/internal/agent"
	"wtm/internal/testutil"
)

func forSessionAgents(t *testing.T, check func(*testing.T, agent.Agent)) {
	t.Helper()
	for _, a := range agent.Agents() {
		t.Run(a.Name, func(t *testing.T) {
			sandbox(t)
			check(t, a)
		})
	}
}

func safetySession(t *testing.T, a agent.Agent, name, content string, age time.Time) string {
	t.Helper()
	return testutil.SafetySession(t, a.ConfigDir(), a.SessionSubdir, name, content, age)
}

func requireSessionEvidence(t *testing.T, p string, age time.Time) {
	t.Helper()
	_, evidence, err := IndexSessionsStrict(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range evidence {
		if u.Path == p && u.ModTime.Equal(age) {
			return
		}
	}
	t.Fatalf("missing activity evidence for %s at %s: %+v", p, age, evidence)
}

func TestSharedSessionSafetyUnknownOwners(t *testing.T) {
	forSessionAgents(t, func(t *testing.T, a agent.Agent) {
		age := time.Unix(2_000_000, 0)
		for _, content := range []string{"{broken}\n", "{}\n", "{\"cwd\":\"relative\"}\n", ""} {
			p := safetySession(t, a, "unknown", content, age)
			requireSessionEvidence(t, p, age)
			warning := testutil.CaptureStderr(t, func() { mustIndexSessions(t) })
			if !strings.Contains(warning, p) {
				t.Fatalf("discovery did not disclose unknown ownership: %q", warning)
			}
		}
	})
}

func TestSharedSessionSafetyFileSymlinkAge(t *testing.T) {
	forSessionAgents(t, func(t *testing.T, a agent.Agent) {
		age := time.Unix(2_000_000, 0)
		target := filepath.Join(t.TempDir(), "target")
		testutil.WriteFile(t, target, "{}\n", 0o600)
		if err := os.Chtimes(target, age, age); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(a.ConfigDir(), a.SessionSubdir, "linked.jsonl")
		testutil.MustSymlink(t, target, link)
		requireSessionEvidence(t, link, age)
	})
}

func TestSharedSessionSafetyDirectoryAndDanglingLinks(t *testing.T) {
	forSessionAgents(t, func(t *testing.T, a agent.Agent) {
		root := filepath.Join(a.ConfigDir(), a.SessionSubdir)
		for _, target := range []string{t.TempDir(), filepath.Join(t.TempDir(), "missing")} {
			link := filepath.Join(root, fmt.Sprintf("link-%d", len(target)))
			testutil.MustSymlink(t, target, link)
			requireSessionEvidence(t, link, time.Time{})
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestSharedSessionSafetyMissingIndexedFile(t *testing.T) {
	forSessionAgents(t, func(t *testing.T, a agent.Agent) {
		owner := t.TempDir()
		p := safetySession(t, a, "owned", fmt.Sprintf("{\"cwd\":%q}\n", owner), time.Now())
		idx, _, err := IndexSessionsStrict(nil)
		if err != nil || !idxContains(idx, owner, p) {
			t.Fatalf("owned session not indexed: %v, %v", idx, err)
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if _, err := SessionLastUsed(owner, idx, true, nil); err == nil {
			t.Fatal("missing indexed session accepted by removal check")
		}
		warning := testutil.CaptureStderr(t, func() { _, _ = SessionLastUsed(owner, idx, false, nil) })
		if !strings.Contains(warning, p) {
			t.Fatalf("display did not disclose missing activity: %q", warning)
		}
		// Under the renderer the loss must ride the progress handle: a raw stderr
		// write would be erased by the next frame.
		display := &capturingProgress{}
		if stderr := testutil.CaptureStderr(t, func() { _, _ = SessionLastUsed(owner, idx, false, display) }); stderr != "" {
			t.Fatalf("warning bypassed the progress handle: %q", stderr)
		}
		if len(display.warns) != 1 || !strings.Contains(display.warns[0], p) {
			t.Fatalf("warns = %v, want 1 routed warning naming the missing path", display.warns)
		}
	})
}

func TestSharedSessionSafetyUnreadableChild(t *testing.T) {
	forSessionAgents(t, func(t *testing.T, a agent.Agent) {
		p := safetySession(t, a, "inside", "{}\n", time.Now())
		dir := filepath.Dir(p)
		if err := os.Chmod(dir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		if _, err := os.ReadDir(dir); err == nil {
			t.Skip("host permits reading mode-000 directories")
		}
		if _, _, err := IndexSessionsStrict(nil); err == nil || !strings.Contains(err.Error(), dir) {
			t.Fatalf("unreadable child must stop removal checks: %v", err)
		}
		warning := testutil.CaptureStderr(t, func() { _, _ = IndexSessions(agent.Agents(), SessionErrPolicy{}) })
		if !strings.Contains(warning, dir) {
			t.Fatalf("display did not disclose unreadable directory: %q", warning)
		}
	})
}

func TestSharedSessionSafetyUnreadableFileEvidence(t *testing.T) {
	forSessionAgents(t, func(t *testing.T, a agent.Agent) {
		age := time.Unix(2_000_000, 0)
		p := safetySession(t, a, "unreadable", "{}\n", age)
		makeUnreadable(t, p)
		requireSessionEvidence(t, p, age)
	})
}

func TestSharedSessionSafetyRootMustBeDirectory(t *testing.T) {
	forSessionAgents(t, func(t *testing.T, a agent.Agent) {
		root := filepath.Join(a.ConfigDir(), a.SessionSubdir)
		if err := os.RemoveAll(root); err != nil {
			t.Fatal(err)
		}
		testutil.WriteFile(t, root, "not a directory", 0o600)
		if _, _, err := IndexSessionsStrict(nil); err == nil || !strings.Contains(err.Error(), root) {
			t.Fatalf("invalid session root must stop removal checks: %v", err)
		}
	})
}
