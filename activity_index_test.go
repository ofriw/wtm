package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
	"wtm/internal/core"
	"wtm/internal/fs"
	"wtm/internal/git"
	"wtm/internal/testutil"
)

func backdateActivityIndex(t *testing.T, path string, when time.Time) string {
	t.Helper()
	dir, err := git.GitPrivateDir(path)
	if err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(dir, "index")
	setMtime(t, index, when)
	return index
}

func backdateGitActivity(t *testing.T, path string, when time.Time) {
	t.Helper()
	backdateActivityIndex(t, path, when)
	setMtime(t, filepath.Join(path, ".git"), when)
}

func stageWorktreeActivity(t *testing.T, w core.Worktree, kind string) string {
	t.Helper()
	path := filepath.Join(w.Path, "tracked.txt")
	if kind == "new" {
		path = filepath.Join(w.Path, "new.txt")
	}
	if kind == "delete" {
		testutil.MustGit(t, w.Path, "rm", "tracked.txt")
		return ""
	}
	testutil.WriteFile(t, path, "staged activity", 0600)
	testutil.MustGit(t, w.Path, "add", "--", path)
	return path
}

func pinStagedActivity(t *testing.T, w core.Worktree, kind, source string) {
	t.Helper()
	path := stageWorktreeActivity(t, w, kind)
	recent := tempNow.Add(-30 * time.Minute)
	fileTime, indexTime := recent, tempTestTime
	if source == "index" {
		fileTime, indexTime = tempTestTime, recent
	}
	if path != "" {
		setMtime(t, path, fileTime)
	}
	backdateActivityIndex(t, w.Path, indexTime)
}

func assertStagedSurvives(t *testing.T, kind, source string) {
	t.Helper()
	repo, w, session := idleTempCheckout(t)
	before := mustReadTempStore(t)
	idx := cleanupSessionIndex(t, repo)
	pinStagedActivity(t, w, kind, source)
	res, _ := runIdleCleanup(t, repo, w, idx)
	assertTempStore(t, before)
	if len(res.Skipped) != 1 || !fs.Exists(w.Path) || !fs.Exists(session) || !git.RefExists(repo, "refs/heads/"+w.Branch) {
		t.Fatalf("staged activity lost resources: %+v", res)
	}
	if discovered(t, repo, w.Path).Unused(tempNow, time.Hour) {
		t.Fatal("status missed staged activity")
	}
}

func TestGCProtectsStagedActivity(t *testing.T) {
	for _, kind := range []string{"modify", "new", "delete"} {
		for _, source := range []string{"index", "file"} {
			if kind == "delete" && source == "file" {
				continue
			}
			t.Run(kind+"/"+source, func(t *testing.T) { assertStagedSurvives(t, kind, source) })
		}
	}
}

func inspectIdleRepeatedly(t *testing.T, repo string, w core.Worktree) {
	t.Helper()
	for i := 0; i < 3; i++ {
		if !discovered(t, repo, w.Path).Unused(tempNow, time.Hour) {
			t.Fatal("status restarted idle window")
		}
		if _, err := verifyTempIdle(mustReadTempStore(t), w, tempNow); err != nil {
			t.Fatal(err)
		}
	}
}

func TestActivityInspectionDoesNotRefreshIndex(t *testing.T) {
	repo, w, _ := idleTempCheckout(t)
	path := stageWorktreeActivity(t, w, "modify")
	setMtime(t, path, tempTestTime)
	index := backdateActivityIndex(t, w.Path, tempTestTime)
	inspectIdleRepeatedly(t, repo, w)
	info, err := os.Stat(index)
	if err != nil || !info.ModTime().Equal(tempTestTime) {
		t.Fatalf("inspection changed index: %v, %v", info, err)
	}
	res, _ := runIdleCleanup(t, repo, w, cleanupSessionIndex(t, repo))
	if len(res.Removed) != 1 || fs.Exists(w.Path) {
		t.Fatalf("abandoned staged checkout survived: %+v", res)
	}
}
