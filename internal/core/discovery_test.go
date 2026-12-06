package core

import (
	"testing"
	"time"
)

func TestSortWorktrees(t *testing.T) {
	wts := []Worktree{
		{Path: "/repo/old", Main: false, LastUsed: fixedNow.Add(-5 * time.Hour)},
		{Path: "/repo/main", Main: true, LastUsed: fixedNow.Add(-1 * time.Hour)},
		{Path: "/repo/new", Main: false, LastUsed: fixedNow.Add(-1 * time.Hour)},
		{Path: "/repo/a", Main: false, LastUsed: fixedNow.Add(-3 * time.Hour)},
	}
	SortWorktrees(wts)
	want := []string{"/repo/main", "/repo/new", "/repo/a", "/repo/old"}
	for i, w := range wts {
		if w.Path != want[i] {
			t.Fatalf("sort order[%d] = %s, want %s", i, w.Path, want[i])
		}
	}
}
