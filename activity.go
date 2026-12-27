package main

import (
	"fmt"
	"path/filepath"
	"time"

	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/harness"
)

// activity.go — the root-side activity orchestration: the permanent-worktree
// safety guards and the strict/lenient session activity collectors shared by
// status and gc. The pure activity rules, scans, and session-age predicates
// moved to internal/core.

// Permanent cleanup has no fresh idle probe. Missing ownership therefore keeps
// every permanent candidate active; temp candidates use the locked fresh probe.
// When all unverified sessions have known ages, protection scopes to permanent
// worktrees older than the newest unverified session. A single unknown-age session
// preserves the original fail-closed contract.
func guardPermanentActivity(wts []core.Worktree, unknown []core.UnverifiedSession, now time.Time, p *progress) {
	if len(unknown) == 0 {
		return
	}
	for _, u := range unknown {
		warnProgress(p, "unverified session ownership: %s", u.Path)
	}
	if core.HasUnknownAgeSession(unknown) {
		keepPermanentsActive(wts, now, p)
		return
	}
	keepPermanentsOlderThan(wts, core.NewestKnownSession(unknown), now, p)
}

// keepPermanentsActive is the blanket fail-closed guard: one unknown-age
// session grants every permanent worktree fresh activity, so gc cannot prove
// any of them abandoned.
func keepPermanentsActive(wts []core.Worktree, now time.Time, p *progress) {
	for i := range wts {
		if !wts[i].Temp {
			wts[i].LastUsed = now
			warnProgress(p, "%s: keeping permanent worktree ACTIVE because session ownership is unverified", core.DisplayPath(wts[i].Path))
		}
	}
}

// keepPermanentsOlderThan applies the same age gate as
// core.UnverifiedSession.BlocksRemoval: only a session newer than known activity can
// hide recent use. The equality edge differs by intent — this guard protects on
// == (fail closed for permanents), the temp path removes on strict >.
func keepPermanentsOlderThan(wts []core.Worktree, newest, now time.Time, p *progress) {
	for i := range wts {
		if !wts[i].Temp && !wts[i].LastUsed.After(newest) {
			wts[i].LastUsed = now
			warnProgress(p, "%s: keeping permanent worktree ACTIVE because session ownership is unverified", core.DisplayPath(wts[i].Path))
		}
	}
}

// freshWorktreeActivity refreshes both sources under a fresh session index
// at now; discovery's cached index cannot authorize removal. Errors are fatal:
// removal must fail closed when activity is unreadable. Unverified sessions
// ride along so the caller can scope them per candidate instead of failing
// globally.
func freshWorktreeActivity(path string, now time.Time) (time.Time, []core.UnverifiedSession, error) {
	idx, unverified, err := harness.IndexSessionsStrict(nil)
	if err != nil {
		return time.Time{}, nil, fmt.Errorf("refresh agent sessions: %w", err)
	}
	last, err := readWorktreeActivityStrict(path, idx, now)
	if err != nil {
		return time.Time{}, nil, err
	}
	return last, unverified, nil
}

// worktreeLastUsed includes creation and Git changes so a new or actively
// edited worktree cannot be classified as abandoned before its first agent session.
// clock is the caller's report instant (the same now the status run read once):
// future mtimes are clamped to it, so a session newer than the report clock
// cannot break determinism.
func worktreeLastUsed(path string, idx agent.SessionIndex, p *progress, clock time.Time) time.Time {
	newest, _ := readWorktreeActivityLenient(path, idx, clock, p)
	return newest
}

// readWorktreeActivityLenient collects activity timestamps relative to now,
// ignoring errors. Used for display where failure must not block output.
func readWorktreeActivityLenient(path string, idx agent.SessionIndex, now time.Time, p *progress) (time.Time, error) {
	return collectActivity(path, idx, now, false, p)
}

// readWorktreeActivityStrict collects activity timestamps relative to now,
// failing on any error. Used immediately before idle-based removal where
// unreadable activity must prevent reclamation. Strict never warns, so it
// needs no progress handle.
func readWorktreeActivityStrict(path string, idx agent.SessionIndex, now time.Time) (time.Time, error) {
	return collectActivity(path, idx, now, true, nil)
}

// collectActivity merges agent sessions, the checkout backlink and Git
// modification times, clamping any future timestamp to now.
func collectActivity(path string, idx agent.SessionIndex, now time.Time, strict bool, p *progress) (time.Time, error) {
	newest, err := harness.SessionLastUsed(path, idx, strict, p)
	if err != nil {
		return newest, err
	}
	if err := core.UpdateNewest(&newest, filepath.Join(path, ".git")); err != nil && strict {
		return newest, err
	}
	if err := core.ScanGitModTimes(path, &newest, strict); err != nil && strict {
		return newest, err
	}
	if newest.After(now) {
		return now, nil
	}
	return newest, nil
}
