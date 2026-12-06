// Package core is the isolated domain model of wtm: the worktree model, branch
// resolution, activity timing, and the usage data model. As a leaf package it
// imports only the standard library plus wtm/internal/fs and wtm/internal/git,
// so it carries no ui, harness, or orchestration coupling. Discovery and
// reporting orchestration live in the root package and consume this exported
// model.
package core

import (
	"time"

	"wtm/internal/git"
)

// CapState is one worktree's relationship to a capability. Applicability ("the
// project uses this capability nowhere") is a view concern and never stored, so
// a probe sees only the worktree in front of it.
type CapState int

const (
	CapAbsent CapState = iota
	CapPartial
	CapPresent
)

// DetachedValue is the display token for a worktree with no checked-out branch.
const DetachedValue = "(detached)"

// StatusActive is the live STATUS word: the activity grammar returns it and the
// UI matches it, so a rename cannot drift between producer and style.
const StatusActive = "ACTIVE"

// Worktree is the shared model: one git worktree plus its harness inventory.
type Worktree struct {
	Path     string
	Branch   string
	Upstream git.Upstream // configured tracking branch; zero value = none
	Main     bool
	Dirty    bool // uncommitted changes; surfaced for gc (picker label, forced-removal warning), never a filter
	LastUsed time.Time

	// Temp metadata is applied only after registry identity and branch checks.
	Temp         bool
	TempTTL      time.Duration
	TempCreated  time.Time
	TempIdentity string
	// Caps uses the capability registry's ids and states.
	Caps map[string]CapState
	// Created is the worktree creation mark: the filesystem birth time of its
	// .git entry. Zero when the filesystem records none, which renders as an
	// unknown age.
	Created time.Time
	// Usage is the cost/active-time summary; nil when the worktree has no agent
	// events. Only status fills it; gc and add leave it nil.
	Usage *WorktreeUsage
}

// BranchName returns the display branch: the checked-out branch, or the
// detached marker when none is checked out.
func (w Worktree) BranchName() string {
	if w.Branch == "" {
		return DetachedValue
	}
	return w.Branch
}

// Unused reports whether gc may reclaim a worktree: a temp one past its own
// idle window, a permanent one past the global unusedTTL. It is the single
// candidate predicate for status and gc.
func (w Worktree) Unused(now time.Time, ttl time.Duration) bool {
	if w.Temp {
		return TempExpired(w.TempCreated, w.LastUsed, w.TempTTL, now)
	}
	return w.LastUsed.IsZero() || now.Sub(w.LastUsed) > ttl
}

// TempExpiresAt is the deadline a temp worktree is measured against.
// TempDeadline owns the formula. Zero for a permanent worktree.
func (w Worktree) TempExpiresAt() time.Time {
	if !w.Temp {
		return time.Time{}
	}
	return TempDeadline(w.TempCreated, w.LastUsed, w.TempTTL)
}

// Status is the live STATUS word for one worktree at now against ttl.
func (w Worktree) Status(now time.Time, ttl time.Duration) string {
	if w.Unused(now, ttl) {
		return "UNUSED"
	}
	return StatusActive
}

// Cost is the worktree's price pair; empty when it has no events.
func (w Worktree) Cost() CostPair {
	if w.Usage == nil {
		return CostPair{}
	}
	return w.Usage.Cost()
}
