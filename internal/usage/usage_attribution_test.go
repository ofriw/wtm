package usage

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/fs"
	"wtm/internal/testutil"
)

// usage_attribution_test.go — a session belongs to the worktree that contains
// its cwd, not only to a worktree whose path equals it exactly. Display usage
// follows the deepest containing worktree, so a nested checkout is never
// double-counted. Destructive purge keeps using the exact index.

func refPaths(refs []agent.SessionRef) []string {
	out := make([]string, len(refs))
	for i, r := range refs {
		out[i] = r.Path
	}
	return out
}

func TestSessionsUnderIncludesAllDescendants(t *testing.T) {
	base := t.TempDir()
	root := fs.Canonical(filepath.Join(base, "repo"))
	sub := fs.Canonical(filepath.Join(root, "website"))
	nested := fs.Canonical(filepath.Join(root, "nested"))
	deep := fs.Canonical(filepath.Join(nested, "deep"))
	other := fs.Canonical(filepath.Join(base, "other"))
	idx := agent.SessionIndex{
		root:   {{Path: "root"}},
		sub:    {{Path: "sub"}},
		nested: {{Path: "nested"}},
		deep:   {{Path: "deep"}},
		other:  {{Path: "other"}},
	}
	// Descendant refs follow in sorted cwd order (nested < website), so the
	// deepest-owned session reads before a shallower sibling.
	if got, want := refPaths(SessionsUnder(root, idx)), []string{"root", "nested", "deep", "sub"}; !slices.Equal(got, want) {
		t.Fatalf("root sessions = %v, want %v", got, want)
	}
	if got, want := refPaths(SessionsUnder(other, idx)), []string{"other"}; !slices.Equal(got, want) {
		t.Fatalf("other sessions = %v, want %v", got, want)
	}
}

func TestSessionsUnderIgnoresSiblingPrefix(t *testing.T) {
	base := t.TempDir()
	root := fs.Canonical(filepath.Join(base, "repo"))
	sibling := fs.Canonical(filepath.Join(base, "repo-feature"))
	idx := agent.SessionIndex{root: {{Path: "root"}}, sibling: {{Path: "sibling"}}}
	got := refPaths(SessionsUnder(root, idx))
	if want := []string{"root"}; !slices.Equal(got, want) {
		t.Fatalf("sessions = %v, want %v", got, want)
	}
}

// TestPartitionSessionsDeepestOwner pins the run-once deepest-owner partition:
// a nested checkout owns its own and deeper sessions, so the parent report path
// never double-counts them.
func TestPartitionSessionsDeepestOwner(t *testing.T) {
	base := t.TempDir()
	root := fs.Canonical(filepath.Join(base, "repo"))
	sub := fs.Canonical(filepath.Join(root, "website"))
	nested := fs.Canonical(filepath.Join(root, "nested"))
	deep := fs.Canonical(filepath.Join(nested, "deep"))
	other := fs.Canonical(filepath.Join(base, "other"))
	idx := agent.SessionIndex{
		root:   {{Path: "root"}},
		sub:    {{Path: "sub"}},
		nested: {{Path: "nested"}},
		deep:   {{Path: "deep"}},
		other:  {{Path: "other"}},
	}
	wts := []core.Worktree{{Path: root}, {Path: nested}}
	parts := PartitionSessions(wts, idx)
	if got, want := refPaths(parts[root]), []string{"root", "sub"}; !slices.Equal(got, want) {
		t.Errorf("partition[%s] = %v, want %v", root, got, want)
	}
	if got, want := refPaths(parts[nested]), []string{"nested", "deep"}; !slices.Equal(got, want) {
		t.Errorf("partition[%s] = %v, want %v", nested, got, want)
	}
	if _, ok := parts[other]; ok {
		t.Errorf("unowned other path must not be partitioned")
	}
}

// piTurnBody is one Pi session with a prompt at start and a stop at end, so its
// causal block is exactly the interval and its billed cost is the given value.
func piTurnBody(cwd, start, end string, cost float64) string {
	return strings.Join([]string{
		fmt.Sprintf(`{"type":"session","timestamp":%q,"cwd":%q}`, start, cwd),
		fmt.Sprintf(`{"type":"message","timestamp":%q,"message":{"role":"user","content":"hi"}}`, start),
		fmt.Sprintf(`{"type":"message","timestamp":%q,"message":{"role":"assistant","model":"m","stopReason":"stop","usage":{"cost":{"total":%v}}}}`, end, cost),
	}, "\n") + "\n"
}

func writeTurnSession(t *testing.T, dir, name, cwd, start, end string, cost float64) agent.SessionRef {
	t.Helper()
	path := filepath.Join(dir, name)
	testutil.WriteFile(t, path, piTurnBody(cwd, start, end, cost), 0o644)
	return agent.SessionRef{Path: path, Harness: agent.PiAgent.Name}
}

func TestBuildUsageForCountsDescendantSessions(t *testing.T) {
	base := t.TempDir()
	root := fs.Canonical(filepath.Join(base, "repo"))
	sub := fs.Canonical(filepath.Join(root, "website"))
	sessions := t.TempDir()
	rootRef := writeTurnSession(t, sessions, "root.jsonl", root, "2026-01-01T00:00:00Z", "2026-01-01T00:05:00Z", 1)
	subRef := writeTurnSession(t, sessions, "sub.jsonl", sub, "2026-01-01T00:10:00Z", "2026-01-01T00:17:00Z", 1)
	idx := agent.SessionIndex{root: {rootRef}, sub: {subRef}}

	// The test helper routes through the production report entry, so it counts
	// descendant sessions exactly as a one-worktree report does.
	exact, err := buildUsageForTest(root, idx, nil, Subscriptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := exact.Active().Minutes(), 12.0; got != want {
		t.Fatalf("exact active = %v, want %v", got, want)
	}
	if got, want := exact.Cost().Billed.Amount, 2.0; got != want {
		t.Fatalf("exact cost = %v, want %v", got, want)
	}

	parts := PartitionSessions([]core.Worktree{{Path: root}, {Path: sub}}, idx)
	nested, _, err := BuildUsageSessionsReport(root, parts[fs.Canonical(root)], nil, Subscriptions{}, testutil.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := nested.Active().Minutes(), 5.0; got != want {
		t.Fatalf("nested-worktree active = %v, want %v (no double count)", got, want)
	}
}
