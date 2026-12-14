package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/fs"
	"wtm/internal/git"
	"wtm/internal/testutil"
)

func hiddenSessionDirectory(t *testing.T) string {
	t.Helper()
	target := t.TempDir()
	file := filepath.Join(target, "active.jsonl")
	testutil.WriteFile(t, file, "{}\n", 0o600)
	if err := os.Chtimes(target, tempTestTime, tempTestTime); err != nil {
		t.Fatal(err)
	}
	// Updating an existing session leaves its containing directory old.
	testutil.WriteFile(t, file, "{}\n{}\n", 0o600)
	link := filepath.Join(agent.PiAgent.ConfigDir(), "sessions", "hidden")
	testutil.MustSymlink(t, target, link)
	return link
}

func cleanupHiddenSession(t *testing.T, repo string, w core.Worktree, idx agent.SessionIndex) (gcResult, []string, error) {
	t.Helper()
	var res gcResult
	events := make(chan progressEvent, 64)
	p := &progress{ctx: context.Background(), events: events}
	res, err := gcCleanup(repo, []core.Worktree{w}, remotePlan{keep: true}, false, idx, gcMode{deleteTemp: true, idleOnly: true}, tempNow, p)
	close(events)
	var notices []string
	for ev := range events {
		if ev.kind == evNotice {
			notices = append(notices, ev.text)
		}
	}
	return res, notices, err
}

func TestPiSymlinkDirectoryBlocksIdleGC(t *testing.T) {
	repo, w, session := idleTempCheckout(t)
	before := mustReadTempStore(t)
	idx := cleanupSessionIndex(t, repo)
	link := hiddenSessionDirectory(t)
	res, notices, err := cleanupHiddenSession(t, repo, w, idx)
	assertTempStore(t, before)
	if !fs.Exists(w.Path) || !fs.Exists(session) || !git.RefExists(repo, "refs/heads/"+w.Branch) {
		t.Fatal("unknown-age session directory must preserve checkout, sessions and branch")
	}
	// Unknown age fails closed as a skip, not a failure: the checkout is safe.
	if err != nil || len(res.Removed) != 0 || len(res.Skipped) != 1 || res.Skipped[0] != w.Path || len(res.Failed) != 0 {
		t.Fatalf("unknown-age activity must skip idle GC: %+v, %v", res, err)
	}
	if !strings.Contains(strings.Join(notices, "\n"), link) {
		t.Fatalf("skip must identify the hidden session directory: %v", notices)
	}
}

func TestPiSymlinkDirectoryHasUnknownAge(t *testing.T) {
	sandbox(t)
	link := hiddenSessionDirectory(t)
	info, err := os.Stat(link)
	if err != nil || !info.ModTime().Equal(tempTestTime) {
		t.Fatalf("fixture directory age = %v, %v", info, err)
	}
	_, unverified, err := indexSessionsStrict(nil)
	if err != nil || len(unverified) != 1 {
		t.Fatalf("symlink discovery = %v, %v", unverified, err)
	}
	if unverified[0].Path != link || !unverified[0].ModTime.IsZero() {
		t.Fatalf("symlink directory must have unknown age: %+v", unverified[0])
	}
}

func TestPiSymlinkFileRetainsTargetAge(t *testing.T) {
	for _, age := range []time.Time{tempTestTime, tempNow} {
		t.Run(age.Format(time.RFC3339), func(t *testing.T) {
			sandbox(t)
			target := filepath.Join(t.TempDir(), "target.jsonl")
			testutil.WriteFile(t, target, "{}\n", 0o600)
			if err := os.Chtimes(target, age, age); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(agent.PiAgent.ConfigDir(), "sessions", "linked.jsonl")
			testutil.MustSymlink(t, target, link)
			_, unverified, err := indexSessionsStrict(nil)
			if err != nil || len(unverified) != 1 || !unverified[0].ModTime.Equal(age) {
				t.Fatalf("file symlink target age = %+v, %v; want %v", unverified, err, age)
			}
		})
	}
}
