package core

import (
	"testing"
	"time"
)

var fixedNow = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func TestTempDeadlineAndExpired(t *testing.T) {
	created := fixedNow.Add(-10 * time.Hour)
	deadline := TempDeadline(created, time.Time{}, 24*time.Hour)
	if !deadline.Equal(created.Add(24 * time.Hour)) {
		t.Errorf("TempDeadline = %v, want created+24h", deadline)
	}
	// Last used anchors the deadline forward.
	lastUsed := fixedNow.Add(-2 * time.Hour)
	deadline = TempDeadline(created, lastUsed, 24*time.Hour)
	if !deadline.Equal(lastUsed.Add(24 * time.Hour)) {
		t.Errorf("TempDeadline with lastUsed = %v, want lastUsed+24h", deadline)
	}
	if TempExpired(created, time.Time{}, 24*time.Hour, fixedNow) {
		t.Error("expired: now is before created+24h")
	}
	if !TempExpired(created, time.Time{}, 1*time.Hour, fixedNow) {
		t.Error("must be expired: now is 10h after created with 1h TTL")
	}
	if TempExpired(created, lastUsed, 24*time.Hour, fixedNow) {
		t.Error("expired: lastUsed 2h ago + 24h TTL is in the future")
	}
}

func TestWorktreeUnusedStatusTempExpiresAt(t *testing.T) {
	permanentIdle := Worktree{LastUsed: fixedNow.Add(-10 * 24 * time.Hour)}
	if !permanentIdle.Unused(fixedNow, 7*24*time.Hour) {
		t.Error("permanent idle past TTL must be unused")
	}
	if permanentIdle.Unused(fixedNow, 30*24*time.Hour) {
		t.Error("permanent within TTL must be active")
	}
	if permanentIdle.Status(fixedNow, 7*24*time.Hour) != "UNUSED" {
		t.Error("status must be UNUSED")
	}
	if permanentIdle.Status(fixedNow, 30*24*time.Hour) != StatusActive {
		t.Error("status must be ACTIVE")
	}

	temp := Worktree{Temp: true, TempCreated: fixedNow.Add(-2 * time.Hour), TempTTL: 24 * time.Hour}
	if temp.Unused(fixedNow, 0) {
		t.Error("temp within TTL must not be unused")
	}
	tempPast := Worktree{Temp: true, TempCreated: fixedNow.Add(-50 * time.Hour), TempTTL: 24 * time.Hour}
	if !tempPast.Unused(fixedNow, 0) {
		t.Error("temp past TTL must be unused")
	}
	if got := tempPast.TempExpiresAt(); !got.Equal(tempPast.TempCreated.Add(24 * time.Hour)) {
		t.Errorf("TempExpiresAt = %v", got)
	}
	if got := permanentIdle.TempExpiresAt(); !got.IsZero() {
		t.Errorf("permanent TempExpiresAt must be zero, got %v", got)
	}
}

func TestSessionAgeHelpers(t *testing.T) {
	unknown := []UnverifiedSession{{Path: "/a"}}
	if !HasUnknownAgeSession(unknown) {
		t.Error("zero-age session must be unknown-age")
	}
	known := []UnverifiedSession{{Path: "/a", ModTime: fixedNow.Add(-1 * time.Hour)}}
	if HasUnknownAgeSession(known) {
		t.Error("known-age sessions must not be unknown-age")
	}
	if !known[0].BlocksRemoval(fixedNow.Add(-2 * time.Hour)) {
		t.Error("newer session blocks removal")
	}
	if known[0].BlocksRemoval(fixedNow) {
		t.Error("older session must not block removal")
	}
	if got := NewestKnownSession(known); !got.Equal(known[0].ModTime) {
		t.Errorf("NewestKnownSession = %v", got)
	}
}
