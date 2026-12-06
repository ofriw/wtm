package core

import "time"

// temp.go — the temp worktree deadline math. The temp registry store and its
// lifecycle orchestration stay in the root package.

// TempDeadline returns the deadline anchored on the newer of creation and last
// use, so any edit, commit or agent session pushes it forward.
func TempDeadline(createdAt, lastUsed time.Time, ttl time.Duration) time.Time {
	if lastUsed.After(createdAt) {
		createdAt = lastUsed
	}
	return createdAt.Add(ttl)
}

// TempExpired reports whether now is past the temp deadline.
func TempExpired(createdAt, lastUsed time.Time, ttl time.Duration, now time.Time) bool {
	return now.After(TempDeadline(createdAt, lastUsed, ttl))
}
