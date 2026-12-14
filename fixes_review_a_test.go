package main

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
	"wtm/internal/core"
	"wtm/internal/usage"
)

// fixes_review_a_test.go — regressions for the Phase A correctness fixes from
// the PR #2 review: cancel must not arm the rate cooldown, usage-bearing
// records must never vanish without tainting, control chars are stripped from
// display labels, fold sums saturate, and every session-read cause is disclosed.

// TestRatesCancelDoesNotArmCooldown pins that a user-cancelled fetch returns
// the cancellation (not a transport failure), writes no cooldown marker, and
// lets the very next run fetch immediately.
func TestRatesCancelDoesNotArmCooldown(t *testing.T) {
	path := isolatedRatesCache(t)
	arrived := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan progressEvent, 16)
	p := &progress{ctx: ctx, events: events}
	done := make(chan struct{})
	var gotErr error
	go func() {
		_, gotErr = usage.LoadCatalogFromURL(srv.URL, p, time.Now())
		close(done)
	}()
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("fetch request never reached the server")
	}
	cancel()
	<-done
	if !errors.Is(gotErr, context.Canceled) {
		t.Fatalf("loadCatalogFromNotify err = %v, want context.Canceled", gotErr)
	}
	if _, serr := os.Lstat(attemptPath(path)); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("cooldown marker written despite cancellation: %v", serr)
	}
	// The next run must retry immediately and succeed.
	url, hits := serveRatesCounting(t, http.StatusOK, testCatalog)
	c, err := usage.LoadCatalogFromURL(url, nil, time.Now())
	if err != nil {
		t.Fatalf("immediate retry failed: %v", err)
	}
	if _, ok := c["m1"]; !ok {
		t.Fatal("retry served no catalog")
	}
	if hits.Load() != 1 {
		t.Errorf("retry fetches = %d, want 1", hits.Load())
	}
}

// TestRatesDeadlineDoesNotArmCooldown pins the timeout shape of the same
// guard: a run whose context deadline expires mid-fetch must not arm a
// cooldown, so the next run retries immediately.
func TestRatesDeadlineDoesNotArmCooldown(t *testing.T) {
	path := isolatedRatesCache(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	events := make(chan progressEvent, 16)
	p := &progress{ctx: ctx, events: events}
	_, err := usage.LoadCatalogFromURL(srv.URL, p, time.Now())
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		t.Fatalf("loadCatalogFromNotify err = %v, want a context deadline/cancel error", err)
	}
	if _, serr := os.Lstat(attemptPath(path)); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("cooldown marker written despite deadline: %v", serr)
	}
	url, hits := serveRatesCounting(t, http.StatusOK, testCatalog)
	if _, err := usage.LoadCatalogFromURL(url, nil, time.Now()); err != nil {
		t.Fatalf("immediate retry failed: %v", err)
	}
	if hits.Load() != 1 {
		t.Errorf("retry fetches = %d, want 1", hits.Load())
	}
}

// TestPromptTokensPlusSaturates pins that fold sums cannot wrap int64 and flip
// evidence to absent.
func TestPromptTokensPlusSaturates(t *testing.T) {
	a := core.PromptTokens{Input: math.MaxInt64 - 1, Output: math.MaxInt64}
	b := core.PromptTokens{Input: 5, Output: 1}
	got := a.Plus(b)
	if got.Input != math.MaxInt64 {
		t.Errorf("input = %d, want saturating MaxInt64", got.Input)
	}
	if got.Output != math.MaxInt64 {
		t.Errorf("output = %d, want saturating MaxInt64", got.Output)
	}
}

// TestDetailRowStripsControlChars pins that a model label carrying a literal
// control byte renders without it.
func TestDetailRowStripsControlChars(t *testing.T) {
	m := &core.ModelUsage{Cost: core.CostPair{Billed: core.Money{Any: true}}, Spans: []core.Span{}}
	row := detailRow("evil\x08name", m, false)
	if strings.Contains(row[0], "\x08") {
		t.Fatalf("control byte survived rendering: %q", row[0])
	}
	if row[0] != "evilname" {
		t.Errorf("row[0] = %q, want %q", row[0], "evilname")
	}
}

// TestDetailRowStripsANSIBeforeControls ensures stripping order: ANSI escape
// sequences are removed first, then residual control bytes.
func TestDetailRowStripsANSIBeforeControls(t *testing.T) {
	m := &core.ModelUsage{Cost: core.CostPair{Billed: core.Money{Any: true}}, Spans: []core.Span{}}
	row := detailRow("\x1b[31mred\x1b[0m\x08", m, false)
	if strings.Contains(row[0], "\x1b") || strings.Contains(row[0], "\x08") {
		t.Fatalf("escape or control byte survived: %q", row[0])
	}
	if row[0] != "red" {
		t.Errorf("row[0] = %q, want %q", row[0], "red")
	}
}
