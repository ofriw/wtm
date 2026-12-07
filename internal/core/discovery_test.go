package core

import (
	"testing"
	"time"
)

func TestSortWorktrees(t *testing.T) {
	wts := []Worktree{
		{Path: "/repo/old", Main: false, LastUsed: fixedNow.Add(-5 * time.Hour)},
		{Path: "/repo/main", Main: true, LastUsed: fixedNow.Add(-1 * time.Hour)},
		{Path: "/repo/active-new", Main: false, LastUsed: fixedNow.Add(1 * time.Hour)},
		{Path: "/repo/e", Main: false, LastUsed: fixedNow},
		{Path: "/repo/d", Main: false, LastUsed: fixedNow},
	}
	SortWorktrees(wts)
	want := []string{"/repo/main", "/repo/active-new", "/repo/d", "/repo/e", "/repo/old"}
	for i, w := range wts {
		if w.Path != want[i] {
			t.Fatalf("sort order[%d] = %s, want %s", i, w.Path, want[i])
		}
	}
}
