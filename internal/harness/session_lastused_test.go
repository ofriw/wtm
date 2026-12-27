package harness

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"wtm/internal/agent"
	"wtm/internal/fs"
	"wtm/internal/testutil"
)

// TestSessionLastUsedCountsDescendant pins that last-used follows the newest
// session under the worktree, including descendant cwds. It exercises the root
// orchestration (SessionsUnder + SessionLastUsed) on the stable boundary.
func TestSessionLastUsedCountsDescendant(t *testing.T) {
	base := t.TempDir()
	root := fs.Canonical(filepath.Join(base, "repo"))
	sub := fs.Canonical(filepath.Join(root, "website"))
	dir := t.TempDir()
	exact := filepath.Join(dir, "exact.jsonl")
	descendant := filepath.Join(dir, "descendant.jsonl")
	testutil.WriteFile(t, exact, "exact\n", 0o644)
	testutil.WriteFile(t, descendant, "descendant\n", 0o644)
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	newest := old.Add(2 * time.Hour)
	if err := os.Chtimes(exact, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(descendant, newest, newest); err != nil {
		t.Fatal(err)
	}
	idx := agent.SessionIndex{root: {{Path: exact}}, sub: {{Path: descendant}}}
	got, err := SessionLastUsed(root, idx, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(newest) {
		t.Fatalf("last used = %v, want the descendant's %v", got, newest)
	}
}
