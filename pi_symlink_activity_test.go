package main

import (
	"context"
	"strings"
	"testing"

	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/fs"
	"wtm/internal/git"
	"wtm/internal/testutil"
)

func hiddenSessionDirectory(t *testing.T) string {
	t.Helper()
	return testutil.HiddenSessionDirectory(t, agent.PiAgent.ConfigDir(), tempTestTime)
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
