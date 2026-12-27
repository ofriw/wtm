package main

import (
	"testing"
	"time"

	"wtm/internal/core"
)

func TestSharedSessionSafetyEvidenceAge(t *testing.T) {
	known := time.Unix(2_000_000, 0)
	for _, age := range []time.Time{{}, known.Add(time.Second), known, known.Add(-time.Second)} {
		want := age.IsZero() || age.After(known)
		if got := (core.UnverifiedSession{ModTime: age}).BlocksRemoval(known); got != want {
			t.Fatalf("activity at %s blocks %s = %v, want %v", age, known, got, want)
		}
	}
}
