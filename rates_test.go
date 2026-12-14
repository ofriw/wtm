package main

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/testutil"
	"wtm/internal/usage"
)

// rates_test.go — the catalog and pricing contracts: missing rates are unknown,
// listed zeros are real, tiers and long context select the right rate.

func assertCost(t *testing.T, p core.CostPair, want float64, known bool) {
	t.Helper()
	m := p.List
	if m.Known() != known {
		t.Fatalf("known = %v, want %v (money %+v)", m.Known(), known, m)
	}
	if known && math.Abs(m.Amount-want) > 1e-9 {
		t.Fatalf("amount = %v, want %v", m.Amount, want)
	}
}

const testCatalog = `{
  "m1": {
    "input_cost_per_token": 0.000001,
    "output_cost_per_token": 0.000002,
    "cache_read_input_token_cost": 0.0000001,
    "cache_creation_input_token_cost": 0.00000125,
    "cache_creation_input_token_cost_above_1hr": 0.000002,
    "input_cost_per_token_batches": 0.0000005,
    "output_cost_per_token_batches": 0.000001,
    "cache_read_input_token_cost_batches": 0.00000005,
    "cache_creation_input_token_cost_batches": 0.000000625,
    "input_cost_per_token_above_200k_tokens": 0.000002,
    "output_cost_per_token_above_200k_tokens": 0.000004,
    "cache_creation_input_token_cost_above_1hr_above_200k_tokens": 0.000003,
    "search_context_cost_per_query": {"search_context_size_medium": 0.01}
  },
  "claude-opus-4-6": {"input_cost_per_token": 0.000005, "output_cost_per_token": 0.000025},
  "sample_spec": {"input_cost_per_token": "float"}
}`

func testRates(t *testing.T) usage.Catalog {
	t.Helper()
	c, err := usage.ParseCatalog(strings.NewReader(testCatalog), nil)
	if err != nil {
		t.Fatalf("ParseCatalog: %v", err)
	}
	return c
}

// serveRates runs a local catalog server: no external network is ever touched.
func serveRates(t *testing.T, status int, body string) string {
	url, _ := serveRatesCounting(t, status, body)
	return url
}

// serveRatesCounting is serveRates plus a request counter, so tests pin the
// fetch contract through the network boundary instead of internal markers.
func serveRatesCounting(t *testing.T, status int, body string) (string, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &hits
}

func isolatedRatesCache(t *testing.T) string {
	t.Helper()
	t.Setenv("WTM_RATES", "") // A local override would bypass the fetch under test.
	// pinStaleCatalog stamps mtimes with the wall clock; a host-pinned nowEnv
	// would make a deliberately stale cache look fresh.
	t.Setenv("WTM_NOW", "")
	home := t.TempDir()
	setHomeEnv(t, home)
	return filepath.Join(home, ".wtm", "rates.json")
}

// pinStaleCatalog leaves a stale cache so the loader attempts a refresh.
func pinStaleCatalog(t *testing.T, body string) string {
	t.Helper()
	path := isolatedRatesCache(t)
	testutil.WriteFile(t, path, body, 0o644)
	old := time.Now().Add(-usage.RatesCacheTTL - time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	return path
}

// fileAgeLabel is the age a warning must report, read from the file itself so
// the test does not depend on the label helper under test.
func fileAgeLabel(t *testing.T, path string) string {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return usage.HumanDuration(time.Since(info.ModTime()))
}

// TestStaleCatalogWarningSurvivesRenderer pins the delivery path: the stale
// notice must ride the progress handle, or the next frame would erase it.
func TestStaleCatalogWarningSurvivesRenderer(t *testing.T) {
	path := pinStaleCatalog(t, testCatalog)
	age := fileAgeLabel(t, path)
	url := serveRates(t, http.StatusInternalServerError, "boom")
	var g globals
	g.progress = progressAlways
	var out strings.Builder
	err := withProgressTo(&out, &g, progressOptions{}, func(p *progress) error {
		_, err := usage.LoadCatalogFromURL(url, p, nowFunc())
		return err
	})
	if err != nil {
		t.Fatalf("withProgressTo: %v", err)
	}
	got := out.String()
	for _, want := range []string{"rate catalog refresh failed", "HTTP 500", age} {
		if !strings.Contains(got, want) {
			t.Errorf("plain progress = %q, want %q", got, want)
		}
	}
}

// TestRatesCacheWriteFailureRidesProgressHandle pins that a renderer window
// receives the disclosure as a notice: a raw stderr write would be erased by
// the next frame.
func TestRatesCacheWriteFailureRidesProgressHandle(t *testing.T) {
	_ = blockRatesCacheWrite(t)
	url := serveRates(t, http.StatusOK, testCatalog)
	events := make(chan progressEvent, 16)
	p := &progress{ctx: context.Background(), events: events}
	errOut := captureStderr(t, func() {
		c, err := usage.LoadCatalogFromURL(url, p, nowFunc())
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		if _, ok := c["m1"]; !ok {
			t.Fatal("fetched catalog must price m1")
		}
	})
	if errOut != "" {
		t.Errorf("renderer window leaked raw stderr: %q", errOut)
	}
	close(events)
	var notices []string
	for ev := range events {
		if ev.kind == evNotice {
			notices = append(notices, ev.text)
		}
	}
	writeWarnings := 0
	for _, n := range notices {
		if strings.Contains(n, "rate cache write failed") {
			writeWarnings++
		}
	}
	if writeWarnings != 1 {
		t.Fatalf("notices = %q, want one cache-write warning", notices)
	}
}

func blockRatesCacheWrite(t *testing.T) string {
	t.Helper()
	path := isolatedRatesCache(t)
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	return attemptPath(path)
}

// invalidRates mirrors the fixture's shape: one negative figure and one figure
// far above any real per-token price.
const invalidRates = `{"claude-sonnet-4-6":{"input_cost_per_token":-0.001,"output_cost_per_token":2}}`

// runCatalogProgress loads the catalog through a real progress handle, so the
// test observes the disclosure seam a user sees.
func runCatalogProgress(t *testing.T, work func(*progress) error) (string, error) {
	t.Helper()
	var g globals
	g.progress = progressAlways
	var out strings.Builder
	err := withProgressTo(&out, &g, progressOptions{}, work)
	return out.String(), err
}

// TestCatalogInvalidRateWarns pins that a corrupt figure is never money and
// always disclosed: a rejected class stays unknown and one warning names the
// model, field and cause, whether the progress renderer runs or not.
func TestCatalogInvalidRateWarns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rates.json")
	testutil.WriteFile(t, path, invalidRates, 0o644)
	t.Setenv("WTM_RATES", path)
	want := []string{"claude-sonnet-4-6.standard.input", "negative", "claude-sonnet-4-6.standard.output", "above 1 USD/token"}
	for _, tc := range []struct {
		name     string
		renderer bool
	}{
		{"with-renderer", true},
		{"without-renderer", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c usage.Catalog
			if tc.renderer {
				out, err := runCatalogProgress(t, func(p *progress) error {
					var lerr error
					c, lerr = usage.LoadCatalogReporting(p, nowFunc())
					return lerr
				})
				if err != nil {
					t.Fatal(err)
				}
				for _, w := range want {
					if !strings.Contains(out, w) {
						t.Errorf("warnings = %q, want %q", out, w)
					}
				}
			} else {
				c = warnNoRenderer(t, "", want...)
			}
			price := usage.UsagePricer(agent.Agent{Name: "claude", CatalogRated: true}, c, usage.Subscriptions{}, nil)
			var u core.WorktreeUsage
			usage.AddBilledSession(&u, "claude", []agent.UsageEvent{{Model: "claude-sonnet-4-6", Tokens: core.PromptTokens{Input: 10}}}, nil, nil, price, nowFunc())
			assertCost(t, u.Cost(), 0, false)
		})
	}
}

// warnNoRenderer loads the catalog from url with no progress handle, as --json
// and every non-TTY run do, and pins that each want string reaches stderr.
func warnNoRenderer(t *testing.T, url string, want ...string) usage.Catalog {
	t.Helper()
	var c usage.Catalog
	var err error
	out := captureStderr(t, func() { c, err = usage.LoadCatalogFromURL(url, nil, nowFunc()) })
	if err != nil {
		t.Fatalf("loadCatalogFromNotify: %v", err)
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("warnings = %q, want %q", out, w)
		}
	}
	return c
}

// TestColdStartDoesNotWarnAboutMissingCache pins that a first run is a normal
// fetch: only a real cache failure may warn.
func TestColdStartDoesNotWarnAboutMissingCache(t *testing.T) {
	path := isolatedRatesCache(t)
	url, hits := serveRatesCounting(t, http.StatusOK, testCatalog)
	out, err := runCatalogProgress(t, func(p *progress) error {
		_, err := usage.LoadCatalogFromURL(url, p, nowFunc())
		return err
	})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if hits.Load() != 1 {
		t.Errorf("fetches = %d, want 1", hits.Load())
	}
	if strings.Contains(out, path) || strings.Contains(out, "refetching") {
		t.Errorf("cold start must not warn about a missing cache: %q", out)
	}
}

// TestCorruptCacheWarnsAndRefetches pins the corrupt-cache disclosure and
// fallback: a corrupt fresh cache names its path and refetches, whether the
// progress renderer runs or not, and the fetched copy still prices.
func TestCorruptCacheWarnsAndRefetches(t *testing.T) {
	for _, tc := range []struct {
		name     string
		renderer bool
	}{
		{"with-renderer", true},
		{"without-renderer", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := isolatedRatesCache(t)
			url, hits := serveRatesCounting(t, http.StatusOK, testCatalog)
			testutil.WriteFile(t, path, `{corrupt`, 0o644)
			if tc.renderer {
				out, err := runCatalogProgress(t, func(p *progress) error {
					_, err := usage.LoadCatalogFromURL(url, p, nowFunc())
					return err
				})
				if err != nil {
					t.Fatalf("load: %v", err)
				}
				if hits.Load() != 1 {
					t.Errorf("fetches = %d, want 1: a corrupt cache must not be served", hits.Load())
				}
				for _, want := range []string{path, "refetching"} {
					if !strings.Contains(out, want) {
						t.Errorf("warnings = %q, want %q", out, want)
					}
				}
				return
			}
			if c := warnNoRenderer(t, url, path, "refetching"); len(c) == 0 {
				t.Errorf("catalog = %v, want the fetched copy", c)
			}
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0o755); err != nil {
				t.Fatal(err)
			}
			warnNoRenderer(t, url, path, "refetching")
			if hits.Load() != 2 {
				t.Errorf("fetches = %d, want 2: the local fixture must supply both refetches", hits.Load())
			}
		})
	}
}

// TestCorruptFreshCacheAndFailedFetchShowBothCauses pins that neither failure
// hides the other: the cache cause is a warning and the fetch cause is the
// returned error the caller reports.
func TestCorruptFreshCacheAndFailedFetchShowBothCauses(t *testing.T) {
	path := isolatedRatesCache(t)
	testutil.WriteFile(t, path, `{corrupt`, 0o644)
	url := serveRates(t, http.StatusInternalServerError, "boom")
	out, err := runCatalogProgress(t, func(p *progress) error {
		_, err := usage.LoadCatalogFromURL(url, p, nowFunc())
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("err = %v, want the fetch cause", err)
	}
	if !strings.Contains(out, path) || !strings.Contains(out, "refetching") {
		t.Errorf("warnings = %q, want the cache cause naming %s", out, path)
	}
}

// TestCorruptRateCauseDisclosedOnceAcrossRetry pins that a corrupt-rate cause is disclosed
// once per run, even when the retry path re-parses the same cache file after a
// failed refresh.
func TestCorruptRateCauseDisclosedOnceAcrossRetry(t *testing.T) {
	pinStaleCatalog(t, invalidRates)
	url := serveRates(t, http.StatusInternalServerError, "boom")
	out, _ := runCatalogProgress(t, func(p *progress) error {
		_, err := usage.LoadCatalogFromURL(url, p, nowFunc())
		return err
	})
	if !strings.Contains(out, "refresh failed") {
		t.Fatalf("stale fallback disclosure missing:\n%s", out)
	}
	for _, want := range []string{"claude-sonnet-4-6.standard.input", "claude-sonnet-4-6.standard.output"} {
		if n := strings.Count(out, want); n != 1 {
			t.Errorf("warnings for %q = %d, want 1 per cause across the retry:\n%s", want, n, out)
		}
	}
}

// TestRateCatalogStaleMalformedReportsBothCauses pins that when a stale cache is
// itself malformed and the refresh fails, both distinct causes are reported once
// — the cache parse failure as a warning, the fetch cause as the returned error.
func TestRateCatalogStaleMalformedReportsBothCauses(t *testing.T) {
	path := pinStaleCatalog(t, `{corrupt`)
	url := serveRates(t, http.StatusInternalServerError, "boom")
	out, err := runCatalogProgress(t, func(p *progress) error {
		_, err := usage.LoadCatalogFromURL(url, p, nowFunc())
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("err = %v, want the fetch cause", err)
	}
	if n := strings.Count(out, path); n != 1 {
		t.Errorf("cache parse cause mentioned %d times, want once:\n%s", n, out)
	}
}

// TestRateCatalogColdStartFetchFailStaysSilent pins that an absent cache (cold
// start) stays silent even when the refresh fails — the fetch cause is the only
// report, never a spurious cache-parse warning.
func TestRateCatalogColdStartFetchFailStaysSilent(t *testing.T) {
	path := isolatedRatesCache(t)
	url := serveRates(t, http.StatusInternalServerError, "boom")
	out, err := runCatalogProgress(t, func(p *progress) error {
		_, err := usage.LoadCatalogFromURL(url, p, nowFunc())
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("err = %v, want the fetch cause", err)
	}
	if strings.Contains(out, path) || strings.Contains(out, "refetching") {
		t.Errorf("cold start must stay silent about the missing cache: %q", out)
	}
}

// TestRateCatalogFetchedBodySharesDedupeSink pins that the fetched body is
// parsed through the run's shared deduplicated sink, so a malformed search row
// in the fetched body is reported exactly once after a fresh-corrupt cache
// forced the refetch.
func TestRateCatalogFetchedBodySharesDedupeSink(t *testing.T) {
	const body = `{"m":{"input_cost_per_token":0.000001,"search_context_cost_per_query":{"search_context_size_medium":"oops"}}}`
	testutil.WriteFile(t, isolatedRatesCache(t), `{corrupt`, 0o644) // fresh but unparseable → refetch
	url, hits := serveRatesCounting(t, http.StatusOK, body)
	out, err := runCatalogProgress(t, func(p *progress) error {
		_, err := usage.LoadCatalogFromURL(url, p, nowFunc())
		return err
	})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if hits.Load() != 1 {
		t.Errorf("fetches = %d, want 1", hits.Load())
	}
	want := "m.webSearch.search_context_size_medium: not a number"
	if n := strings.Count(out, want); n != 1 {
		t.Errorf("search warning count = %d, want exactly 1 across cache parse + fetch:\n%s", n, out)
	}
}

// TestRatesRefreshKeepsCacheFileMode pins that a refresh keeps a private cache
// private. The server serves different valid data than the seeded cache, so a
// refresh that never fetches or never replaces the file cannot pass.
