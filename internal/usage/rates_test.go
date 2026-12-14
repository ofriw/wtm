package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/fs"
	"wtm/internal/testutil"
)

// rates_test.go — the catalog and pricing contracts: missing rates are unknown,
// listed zeros are real, tiers and long context select the right rate.

func assertCost(t *testing.T, p PricedEvent, want float64, known bool) {
	t.Helper()
	m := p.total.List
	if m.Known() != known {
		t.Fatalf("known = %v, want %v (money %+v)", m.Known(), known, m)
	}
	if known && math.Abs(m.Amount-want) > 1e-9 {
		t.Fatalf("amount = %v, want %v", m.Amount, want)
	}
}

type catalogLoadResult struct {
	catalog Catalog
	err     error
}

func assertFetchedCatalog(t *testing.T, c Catalog, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("loadCatalogFrom: %v", err)
	}
	assertCost(t, c.priceWith(agent.UsageEvent{Model: "m1", Tier: "standard", Tokens: core.PromptTokens{Input: 1000}}, nil), 0.001, true)
}

func assertCatalogBytes(t *testing.T, r io.Reader, want string) {
	t.Helper()
	got, err := io.ReadAll(r)
	if err != nil || string(got) != want {
		t.Fatalf("catalog = %q, err = %v, want %q", got, err, want)
	}
}

func assertPersistedCatalog(t *testing.T, path string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	assertCatalogBytes(t, f, testCatalog)
	assertNoRatesTempLeak(t, path)
}

// assertNoRatesTempLeak pins that fs.WriteFileAtomic left no sibling temp file.
// Other entries (e.g. the .attempt marker) are legitimate, so this must not
// require an otherwise empty directory.
func assertNoRatesTempLeak(t *testing.T, path string) {
	t.Helper()
	leftover, err := filepath.Glob(path + ".tmp-*")
	if err != nil {
		t.Fatal(err)
	}
	if len(leftover) != 0 {
		t.Fatalf("temp files left after cache write: %v", leftover)
	}
}

func assertRatesFetchCount(t *testing.T, hits *atomic.Int32, want int32) {
	t.Helper()
	if got := hits.Load(); got != want {
		t.Fatalf("fetches = %d, want %d", got, want)
	}
}

// writeFallbackMarker seeds a fallback cooldown marker and removes it after the
// test, so the private fallback directory never accumulates test state.
func writeFallbackMarker(t *testing.T, path string, rec rateAttemptRecord, mtime time.Time) string {
	t.Helper()
	dir, err := ensureFallbackDir()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, fallbackAttemptName(path))
	testutil.WriteFile(t, marker, string(data), 0o600)
	if err := os.Chtimes(marker, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(marker) })
	return marker
}

// pinStaleCatalog leaves a stale cache so the loader attempts a refresh.
func pinStaleCatalog(t *testing.T, body string) string {
	t.Helper()
	path := isolatedRatesCache(t)
	testutil.WriteFile(t, path, body, 0o644)
	old := time.Now().Add(-ratesCacheTTL - time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	return path
}

// pinFutureCatalog leaves a future-dated cache: the clock-skew shape that must
// read as stale rather than exceptionally fresh.
func pinFutureCatalog(t *testing.T) string {
	t.Helper()
	path := isolatedRatesCache(t)
	testutil.WriteFile(t, path, testCatalog, 0o644)
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, future, future); err != nil {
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
	return HumanDuration(time.Since(info.ModTime()))
}

// releaseBarrier bounds how long the server holds a response, so a change in
// the fetch count cannot stall the test. It must stay below the client timeout
// (ratesFetchTimeout) so the client never wins the race.
const releaseBarrier = 2 * time.Second

// serveRatesBarrier holds every response until all expected loaders arrive, or
// the bound expires, so the loaders overlap at the network.
func serveRatesBarrier(t *testing.T, payloads []string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), releaseBarrier)
	srv := httptest.NewServer(ratesBarrierHandler(ctx, payloads, new(atomic.Int32)))
	t.Cleanup(func() { cancel(); srv.Close() })
	return srv.URL
}

func ratesBarrierHandler(ctx context.Context, payloads []string, arrived *atomic.Int32) http.Handler {
	release := make(chan struct{})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(arrived.Add(1) - 1)
		if i >= len(payloads) {
			http.Error(w, "unexpected catalog request", http.StatusInternalServerError)
			return
		}
		if i == len(payloads)-1 {
			close(release)
		}
		select {
		case <-release:
		case <-ctx.Done():
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, payloads[i])
	})
}

func concurrentCatalogLoads(url string, loaders int) []catalogLoadResult {
	results := make(chan catalogLoadResult, loaders)
	for i := 0; i < loaders; i++ {
		go func() {
			c, err := loadCatalogFrom(url, testutil.Now())
			results <- catalogLoadResult{c, err}
		}()
	}
	all := make([]catalogLoadResult, loaders)
	for i := range all {
		all[i] = <-results
	}
	return all
}

func parallelRatePayloads(n int) []string {
	payloads := make([]string, n)
	for i := range payloads {
		input := float64(i+1) / 1_000_000
		output := float64(i+1) / 100_000
		payloads[i] = fmt.Sprintf(`{"m%d":{"input_cost_per_token":%g,"output_cost_per_token":%g}}`, i, input, output)
	}
	return payloads
}

// assertOneServedCatalog requires the loader's catalog to price exactly one of
// the served payloads at that payload's rate, proving it got one whole catalog.
func assertOneServedCatalog(t *testing.T, result catalogLoadResult, payloads []string) {
	t.Helper()
	if result.err != nil {
		t.Fatalf("loadCatalogFrom: %v", result.err)
	}
	for i := range payloads {
		model := fmt.Sprintf("m%d", i)
		priced := result.catalog.priceWith(agent.UsageEvent{Model: model, Tier: "standard", Tokens: core.PromptTokens{Input: 1000, Output: 1000}}, nil)
		if priced.total.List.Known() {
			assertCost(t, priced, float64(i+1)*0.011, true)
			return
		}
	}
	t.Fatal("loader returned no complete served catalog")
}

// assertOneServedCache requires the on-disk cache to equal exactly one served
// payload, byte for byte, and to leave no temp file behind.
func assertOneServedCache(t *testing.T, path string, payloads []string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, payload := range payloads {
		if string(got) == payload {
			assertNoRatesTempLeak(t, path)
			return
		}
	}
	t.Fatalf("cache is not one complete served payload: %q", got)
}

func TestParseCatalogSkipsUnpricedEntries(t *testing.T) {
	c := testRates(t)
	if _, ok := c["sample_spec"]; ok {
		t.Fatal("sample_spec must be skipped")
	}
	if _, ok := c["m1"]; !ok {
		t.Fatal("m1 missing")
	}
}

// TestParseCatalogNoPricedModels pins the empty-catalog sentinel: a document
// with only the sample spec and comment rows is a recognised failure, not a
// generic parse error.
func TestParseCatalogNoPricedModels(t *testing.T) {
	_, err := ParseCatalog(strings.NewReader(`{"sample_spec":{"input_cost_per_token":"float"},"#comment":{"note":"ignore"}}`), nil)
	if !errors.Is(err, errNoPricedModels) {
		t.Fatalf("err = %v, want errNoPricedModels", err)
	}
}

// TestSpecRowStaysSilent pins that the catalog's prose rows claim no price: no
// catalog entry and no warning, so loading the public catalog stays clean even
// though a malformed figure in a priced row must warn.
func TestSpecRowStaysSilent(t *testing.T) {
	var warns []string
	c, err := ParseCatalog(strings.NewReader(`{"sample_spec":{"input_cost_per_token":"float","search_context_cost_per_query":"prose"},"m":{"input_cost_per_token":0.000001}}`),
		func(err error) { warns = append(warns, err.Error()) })
	if err != nil {
		t.Fatalf("parseCatalog: %v", err)
	}
	if len(c) != 1 {
		t.Fatalf("catalog = %v, want only the priced row", c)
	}
	if len(warns) != 0 {
		t.Errorf("warnings = %q, want none: prose is not a malformed price", warns)
	}
}

// TestPriceWebSearchWithoutSearchRateIsUnknown pins the missing-rate rule: a
// query the model entry cannot price taints the total instead of adding zero.
func TestPriceWebSearchWithoutSearchRateIsUnknown(t *testing.T) {
	c := Catalog{"m": {standard: tokenRates{input: fptr(0.000001)}}}
	p := c.priceWith(agent.UsageEvent{Model: "m", Tier: "standard", Tokens: core.PromptTokens{Input: 1}, WebSearch: 1}, nil)
	if !PairBothUnpriced(p.total) {
		t.Fatalf("price = %+v, want both sides unknown: the search rate is absent", p.total)
	}
	if got := CostPairCell(p.total); got != "unknown" {
		t.Errorf("cell = %q, want unknown", got)
	}
	if got := MoneyJSONValue(p.total.List); got != nil {
		t.Errorf("json = %v, want null", *got)
	}
}

// TestPriceTokenClasses pins each class at its own rate: a cache write must not
// use the cache read rate, and a 1-hour write must not use the 5-minute rate.
// The context stays below 200k so the long-context rate does not apply.
func TestPriceTokenClasses(t *testing.T) {
	c := testRates(t)
	e := agent.UsageEvent{Model: "m1", Tier: "standard", Tokens: core.PromptTokens{
		Input: 80_000, Output: 100_000, CacheRead: 10_000, CacheWrite5m: 10_000, CacheWrite1h: 10_000,
	}}
	assertCost(t, c.priceWith(e, nil), 0.08+0.2+0.001+0.0125+0.02, true)
}

func TestPriceBatchTier(t *testing.T) {
	c := testRates(t)
	e := agent.UsageEvent{Model: "m1", Tier: "batch", Tokens: core.PromptTokens{
		Input: 80_000, Output: 100_000, CacheRead: 10_000, CacheWrite5m: 10_000,
	}}
	// The batch 1-hour class is absent in the fixture and unused here.
	assertCost(t, c.priceWith(e, nil), 0.04+0.1+0.0005+0.00625, true)
}

func TestPriceLongContext(t *testing.T) {
	c := testRates(t)
	e := agent.UsageEvent{Model: "m1", Tier: "standard", Tokens: core.PromptTokens{Input: 250_000, Output: 1_000_000}}
	// Context exceeds 200k, so the above-200k rates apply.
	assertCost(t, c.priceWith(e, nil), 0.5+4, true)
}

// TestPriceLongContextBoundary pins the threshold: context at exactly 200k
// uses standard rates; above it uses long-context rates.
func TestPriceLongContextBoundary(t *testing.T) {
	c := testRates(t)
	atThreshold := agent.UsageEvent{Model: "m1", Tier: "standard", Tokens: core.PromptTokens{Input: 200_000}}
	assertCost(t, c.priceWith(atThreshold, nil), 0.2, true)
	above := agent.UsageEvent{Model: "m1", Tier: "standard", Tokens: core.PromptTokens{Input: 200_001}}
	assertCost(t, c.priceWith(above, nil), 200_001*0.000002, true)
}

// TestPriceLongContextOneHourCacheWrite pins C1: a 1-hour cache write above
// 200k context bills at the above-200k 1-hour rate, not unknown.
func TestPriceLongContextOneHourCacheWrite(t *testing.T) {
	c := testRates(t)
	e := agent.UsageEvent{Model: "m1", Tier: "standard", Tokens: core.PromptTokens{Input: 250_000, CacheWrite1h: 10_000}}
	assertCost(t, c.priceWith(e, nil), 250_000*0.000002+10_000*0.000003, true)
}

func TestPriceWebSearch(t *testing.T) {
	c := testRates(t)
	assertCost(t, c.priceWith(agent.UsageEvent{Model: "m1", Tier: "standard", WebSearch: 3}, nil), 0.03, true)
}

// TestPriceUnknown pins every unpriced path: missing model, unknown tier, and a
// cache-write lifetime that has no 5-minute rate to estimate from.
func TestPriceUnknown(t *testing.T) {
	c := testRates(t)
	cases := map[string]agent.UsageEvent{
		"missing model":               {Model: "nope", Tier: "standard", Tokens: core.PromptTokens{Input: 1}},
		"unknown tier":                {Model: "m1", Tier: "priority", Tokens: core.PromptTokens{Input: 1}},
		"cache write with no 5m rate": {Model: "claude-opus-4-6", Tier: "standard", Tokens: core.PromptTokens{UnclassifiedCacheWrite: 100}},
		"non-batch rate for batches":  {Model: "m1", Tier: "batch", Tokens: core.PromptTokens{CacheWrite1h: 1}},
		"batch with long context":     {Model: "m1", Tier: "batch", Tokens: core.PromptTokens{Input: 250_000}},
	}
	for name, e := range cases {
		t.Run(name, func(t *testing.T) {
			if p := c.priceWith(e, nil); p.total.List.Known() {
				t.Fatalf("price = %+v, want unknown", p)
			}
		})
	}
}

// TestPriceUnclassifiedCacheWriteIsEstimated pins the one assumption wtm makes:
// tokens with no 5m/1h lifetime are priced at the 5-minute rate and flagged
// estimated, because a 1-hour write would cost more.
func TestPriceUnclassifiedCacheWriteIsEstimated(t *testing.T) {
	c := testRates(t)
	m := c.priceWith(agent.UsageEvent{Model: "m1", Tier: "standard", Tokens: core.PromptTokens{UnclassifiedCacheWrite: 100}}, nil)
	assertCost(t, m, 100*0.00000125, true)
	if !MoneyIsEstimated(m.total.List) {
		t.Fatalf("price = %+v, want estimated", m)
	}
}

func TestResolveModelCandidates(t *testing.T) {
	c := testRates(t)
	for _, name := range []string{"m1", "provider/m1", "anthropic.claude-opus-4-6-v1", "claude-opus-4-6", "m1-v2-20240101", "m1:qualifier-v3"} {
		if _, ok := resolveModel(c, name); !ok {
			t.Errorf("resolveModel(%q) failed", name)
		}
	}
	if _, ok := resolveModel(c, "not-a-model"); ok {
		t.Error("unknown model resolved")
	}
}

// TestParseCatalogMissingVsZero pins the pointer distinction: an absent rate is
// unknown, while a listed zero is priced at zero.
func TestParseCatalogMissingVsZero(t *testing.T) {
	c, err := ParseCatalog(strings.NewReader(`{"z": {"input_cost_per_token": 0, "output_cost_per_token": 0}}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	assertCost(t, c.priceWith(agent.UsageEvent{Model: "z", Tier: "standard", Tokens: core.PromptTokens{Input: 500}}, nil), 0, true)
	// An absent output rate with nonzero output tokens is unknown.
	c2, _ := ParseCatalog(strings.NewReader(`{"z": {"input_cost_per_token": 0.001}}`), nil)
	if p := c2.priceWith(agent.UsageEvent{Model: "z", Tier: "standard", Tokens: core.PromptTokens{Output: 5}}, nil); p.total.List.Known() {
		t.Fatalf("absent rate must be unknown, got %+v", p)
	}
}

// TestCatalogNegativeZeroAmountRejected pins at the catalog boundary that a
// negative underflow (-1e-999) rounds to negative zero and must read unknown
// with an out-of-range disclosure, never as an exact free figure; an explicit
// numeric zero stays a valid, exact free class.
func TestCatalogNegativeZeroAmountRejected(t *testing.T) {
	var warns []string
	sink := func(err error) { warns = append(warns, err.Error()) }
	c, err := ParseCatalog(strings.NewReader(`{"z": {"input_cost_per_token": -1e-999, "output_cost_per_token": 0.001}}`), sink)
	if err != nil {
		t.Fatal(err)
	}
	p := c.priceWith(agent.UsageEvent{Model: "z", Tier: "standard", Tokens: core.PromptTokens{Input: 500}}, nil)
	if p.total.List.Known() {
		t.Fatalf("negative-zero input rate must read unknown, got %+v", p.total.List)
	}
	found := false
	for _, w := range warns {
		if strings.Contains(w, "number out of range") {
			found = true
		}
	}
	if !found {
		t.Errorf("warnings = %q, want an out-of-range disclosure for the rejected figure", warns)
	}
	// An explicit numeric zero stays exact and silent.
	c2, err := ParseCatalog(strings.NewReader(`{"z": {"input_cost_per_token": 0, "output_cost_per_token": 0.001}}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	assertCost(t, c2.priceWith(agent.UsageEvent{Model: "z", Tier: "standard", Tokens: core.PromptTokens{Input: 500}}, nil), 0, true)
}

func TestLoadCatalogEnvOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rates.json")
	testutil.WriteFile(t, path, testCatalog, 0o644)
	t.Setenv(ratesEnv, path)
	c, err := LoadCatalog(testutil.Now())
	if err != nil {
		t.Fatalf("loadCatalog: %v", err)
	}
	if _, ok := c["m1"]; !ok {
		t.Error("m1 missing from the pinned catalog")
	}
}

func TestLoadCatalogUnreadableOverride(t *testing.T) {
	t.Setenv(ratesEnv, filepath.Join(t.TempDir(), "missing.json"))
	if _, err := LoadCatalog(testutil.Now()); err == nil {
		t.Fatal("loadCatalog must fail when the pinned catalog is missing")
	}
}

// TestLocalCatalogTooLargeFails pins the local bound: an oversized pinned
// catalog reports a size error, not a parse failure or a missing file.
func TestLocalCatalogTooLargeFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rates.json")
	testutil.WriteFile(t, path, strings.Repeat("x", ratesMaxBytes+1), 0o644)
	t.Setenv(ratesEnv, path)
	if _, err := LoadCatalog(testutil.Now()); !errors.Is(err, errRateCatalogTooLarge) {
		t.Fatalf("err = %v, want errRateCatalogTooLarge", err)
	}
}

// TestFreshCacheTooLargeIsRefused pins the same bound on the cache route: a
// corrupt fresh cache cannot be served and cannot OOM the run.
func TestFreshCacheTooLargeIsRefused(t *testing.T) {
	t.Setenv("WTM_NOW", "")
	path := filepath.Join(t.TempDir(), "rates.json")
	testutil.WriteFile(t, path, strings.Repeat("x", ratesMaxBytes+1), 0o644)
	if st := readFreshCache(path, nil, testutil.Now()); st.fresh {
		t.Fatal("an oversized fresh cache must not be served")
	}
	if _, err := parseCatalogFile(path, nil); !errors.Is(err, errRateCatalogTooLarge) {
		t.Fatalf("parseCatalogFile err = %v, want errRateCatalogTooLarge", err)
	}
}

func TestCacheFreshness(t *testing.T) {
	pinned := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	t.Setenv("WTM_NOW", pinned.Format(time.RFC3339))
	path := filepath.Join(t.TempDir(), "rates.json")
	testutil.WriteFile(t, path, testCatalog, 0o644)
	old := pinned.Add(-ratesCacheTTL - time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if fresh, err := cacheFresh(path, pinned); err != nil || fresh {
		t.Fatalf("stale cache fresh=%v err=%v, want false", fresh, err)
	}
	now := pinned.Add(-ratesCacheTTL + time.Hour)
	if err := os.Chtimes(path, now, now); err != nil {
		t.Fatal(err)
	}
	if fresh, err := cacheFresh(path, pinned); err != nil || !fresh {
		t.Fatalf("new cache fresh=%v err=%v, want true", fresh, err)
	}
}

// TestLoadCatalogStaleCacheFallback pins the cold-fetch guard: after a failed
// attempt, the next load skips the network and serves the stale cache instead
// of stalling. The cooldown is observed through the server, not the marker.
func TestLoadCatalogStaleCacheFallback(t *testing.T) {
	pinStaleCatalog(t, testCatalog)
	url, hits := serveRatesCounting(t, http.StatusInternalServerError, "boom")
	if _, err := loadCatalogFrom(url, testutil.Now()); err != nil {
		t.Fatalf("stale fallback: %v", err)
	}
	c, err := loadCatalogFrom(url, testutil.Now())
	if err != nil {
		t.Fatalf("loadCatalogFrom: %v", err)
	}
	if _, ok := c["m1"]; !ok {
		t.Error("stale cache was not used")
	}
	if hits.Load() != 1 {
		t.Errorf("fetches = %d, want 1: the retry must skip the network", hits.Load())
	}
}

// TestLoadCatalogFreshCacheSkipsNetwork pins the cache-first order: a fresh
// cache is served without touching the network.
func TestLoadCatalogFreshCacheSkipsNetwork(t *testing.T) {
	testutil.WriteFile(t, isolatedRatesCache(t), testCatalog, 0o644)
	url, hits := serveRatesCounting(t, http.StatusOK, testCatalog)
	c, err := loadCatalogFrom(url, testutil.Now())
	if err != nil {
		t.Fatalf("loadCatalogFrom: %v", err)
	}
	if _, ok := c["m1"]; !ok {
		t.Error("fresh cache was not served")
	}
	if hits.Load() != 0 {
		t.Errorf("fetches = %d, want 0: the network was touched", hits.Load())
	}
}

func TestFetchCoolingDown(t *testing.T) {
	pinned := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	t.Setenv("WTM_NOW", pinned.Format(time.RFC3339))
	path := filepath.Join(t.TempDir(), "rates.json")
	if cooling, _ := fetchCoolingDown(path); cooling {
		t.Fatal("no marker must not cool down")
	}
	cause := errors.New("rate catalog: HTTP 500")
	if err := markFetchAttempt(path, cause); err != nil {
		t.Fatal(err)
	}
	recent := pinned.Add(-ratesRetryCooldown / 2)
	if err := os.Chtimes(attemptPath(path), recent, recent); err != nil {
		t.Fatal(err)
	}
	cooling, got := fetchCoolingDown(path)
	if !cooling {
		t.Fatal("recent marker must cool down")
	}
	if got == nil || got.Error() != cause.Error() {
		t.Fatalf("cause = %v, want %v", got, cause)
	}
	// An empty marker from an older build still cools down, with a generic cause.
	testutil.WriteFile(t, attemptPath(path), "", 0o644)
	if err := os.Chtimes(attemptPath(path), recent, recent); err != nil {
		t.Fatal(err)
	}
	cooling, got = fetchCoolingDown(path)
	if !cooling || !errors.Is(got, errRateCatalogCoolingDown) {
		t.Fatalf("empty marker cause = %v, want errRateCatalogCoolingDown", got)
	}
	old := pinned.Add(-ratesRetryCooldown - time.Minute)
	if err := os.Chtimes(attemptPath(path), old, old); err != nil {
		t.Fatal(err)
	}
	if cooling, _ := fetchCoolingDown(path); cooling {
		t.Fatal("expired marker must not cool down")
	}
}

// TestRatesFetchSuccessCachesAndPrices pins the refresh path through the real
// loader: a 200 body is cached to disk and prices models, so a later offline
// run can serve it.
func TestRatesFetchSuccessCachesAndPrices(t *testing.T) {
	path := isolatedRatesCache(t)
	c, err := loadCatalogFrom(serveRates(t, http.StatusOK, testCatalog), testutil.Now())
	assertFetchedCatalog(t, c, err)
	assertPersistedCatalog(t, path)
}

// TestRatesFetchErrorFallsBackToStale pins the outage path: an HTTP 500 with a
// stale cache on disk still serves old prices instead of unknown, and the
// failed attempt cools the retry down.
func TestRatesFetchErrorFallsBackToStale(t *testing.T) {
	pinStaleCatalog(t, testCatalog)
	url, hits := serveRatesCounting(t, http.StatusInternalServerError, "boom")
	c, err := loadCatalogFrom(url, testutil.Now())
	if err != nil {
		t.Fatalf("stale fallback: %v", err)
	}
	if _, ok := c["m1"]; !ok {
		t.Fatal("stale cache was not used")
	}
	if _, err := loadCatalogFrom(url, testutil.Now()); err != nil {
		t.Fatalf("second load: %v", err)
	}
	if hits.Load() != 1 {
		t.Errorf("fetches = %d, want 1: the retry must cool down", hits.Load())
	}
}

// TestStaleCatalogWarningNamesCauseAndAge pins the stale-serving disclosure: one
// stderr notice carries the failed refresh cause and the real cache age, so an
// outage never silently shows old prices.
func TestStaleCatalogWarningNamesCauseAndAge(t *testing.T) {
	path := pinStaleCatalog(t, testCatalog)
	age := fileAgeLabel(t, path)
	url := serveRates(t, http.StatusInternalServerError, "boom")
	stderr := testutil.CaptureStderr(t, func() {
		if _, err := loadCatalogFrom(url, testutil.Now()); err != nil {
			t.Fatalf("stale fallback: %v", err)
		}
	})
	if n := strings.Count(stderr, "rate catalog refresh failed"); n != 1 {
		t.Fatalf("notices = %d, want exactly one: %q", n, stderr)
	}
	for _, want := range []string{"HTTP 500", age} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
	}
}

// TestFutureCacheMtimeIsStale pins the clock-skew guard: a future mtime must
// not masquerade as a fresh cache, so the loader still tries the network and
// keeps the file for the stale fallback.
func TestFutureCacheMtimeIsStale(t *testing.T) {
	path := pinFutureCatalog(t)
	if fresh, err := cacheFresh(path, testutil.Now()); err != nil || fresh {
		t.Fatalf("future mtime fresh=%v err=%v, want stale", fresh, err)
	}
	url, hits := serveRatesCounting(t, http.StatusInternalServerError, "boom")
	if _, err := loadCatalogFrom(url, testutil.Now()); err != nil {
		t.Fatalf("stale fallback: %v", err)
	}
	if hits.Load() != 1 {
		t.Errorf("fetches = %d, want 1: a future mtime must not skip the network", hits.Load())
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("cache file removed: %v", err)
	}
}

// TestFutureCacheMtimeNoticeExplainsReason pins the honest label: a warning for
// a future-dated cache names the reason instead of a plausible age.
func TestFutureCacheMtimeNoticeExplainsReason(t *testing.T) {
	pinFutureCatalog(t)
	url := serveRates(t, http.StatusInternalServerError, "boom")
	stderr := testutil.CaptureStderr(t, func() {
		if _, err := loadCatalogFrom(url, testutil.Now()); err != nil {
			t.Fatalf("stale fallback: %v", err)
		}
	})
	for _, want := range []string{"HTTP 500", "mtime in the future"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
	}
}

// TestRatesFetchErrorWithoutCache pins the cold-outage path: an HTTP 500 with
// no cache fails the load, so the caller reports unknown, never invented prices.
func TestRatesFetchErrorWithoutCache(t *testing.T) {
	isolatedRatesCache(t)
	url, hits := serveRatesCounting(t, http.StatusInternalServerError, "boom")
	if _, err := loadCatalogFrom(url, testutil.Now()); err == nil {
		t.Fatal("HTTP 500 with no cache must fail the load")
	}
	if _, err := loadCatalogFrom(url, testutil.Now()); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("second load = %v, want the recorded HTTP 500 cause", err)
	}
	if hits.Load() != 1 {
		t.Errorf("fetches = %d, want 1: the retry must cool down", hits.Load())
	}
}

// TestModelCandidatesRejectsVersionFragments pins the dot-split guard: a
// version dot must not emit a fragment that could silently match a different
// catalog key, while a provider dot ("anthropic.claude-…") still splits.
func TestModelCandidatesRejectsVersionFragments(t *testing.T) {
	c := testRates(t)
	for _, name := range []string{"gpt-4.1", "gemini-2.5-flash", "m1.5"} {
		if _, ok := resolveModel(c, name); ok {
			t.Errorf("version-dotted %q resolved; a fragment must stay unknown", name)
		}
	}
	if _, ok := resolveModel(c, "anthropic.claude-opus-4-6-v1"); !ok {
		t.Error("provider-qualified dot must still split")
	}
}

// TestFixtureRatesParity pins the shipped catalog against the loader: the
// fixture parses, its model resolves, and a Claude token event plus a Pi
// self-priced event both price known, so catalog drift fails here instead of
// surfacing as unknown costs.
func TestFixtureRatesParity(t *testing.T) {
	f, err := os.Open("../../test/fixtures/rates.json")
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	defer func() { _ = f.Close() }()
	c, err := ParseCatalog(f, nil)
	if err != nil {
		t.Fatalf("parseCatalog fixture: %v", err)
	}
	if _, ok := resolveModel(c, "claude-sonnet-4-6"); !ok {
		t.Fatal("claude-sonnet-4-6 must resolve from the fixture")
	}
	// 100k input at 3e-6 plus 10k output at 1.5e-5.
	claude := agent.UsageEvent{Model: "claude-sonnet-4-6", Tier: "standard",
		Tokens: core.PromptTokens{Input: 100_000, Output: 10_000}}
	assertCost(t, c.priceWith(claude, nil), 0.45, true)
	pi := agent.UsageEvent{At: at(0), Model: "m", Cost: fptr(1.5)}
	p := UsagePricer(agent.Agent{Name: "pi"}, c, Subscriptions{}, nil)(pi)
	if !p.total.List.Known() || !p.total.Billed.Known() {
		t.Fatalf("pi self-priced event must stay known: %+v", p.total)
	}
}

// TestPriceLongContextPartialAboveFallsBack pins the validation-time fallback:
// an unlisted above-200k class inherits its standard rate.
func TestPriceLongContextPartialAboveFallsBack(t *testing.T) {
	c, err := ParseCatalog(strings.NewReader(`{"mx":{"input_cost_per_token":0.000001,"cache_creation_input_token_cost_above_1hr_above_200k_tokens":0.000003}}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	e := agent.UsageEvent{Model: "mx", Tier: "standard", Tokens: core.PromptTokens{Input: 250_000, CacheWrite1h: 10_000}}
	assertCost(t, c.priceWith(e, nil), 250_000*0.000001+10_000*0.000003, true)
}

// TestRejectedAboveRateStaysUnknown pins that a listed but corrupt above-200k
// figure reads unknown instead of borrowing the cheaper standard rate.
func TestRejectedAboveRateStaysUnknown(t *testing.T) {
	var warns []string
	c, err := ParseCatalog(strings.NewReader(`{"mx":{"input_cost_per_token":0.000001,"output_cost_per_token":0.000002,"cache_creation_input_token_cost_above_1hr_above_200k_tokens":-1}}`),
		func(err error) { warns = append(warns, err.Error()) })
	if err != nil {
		t.Fatal(err)
	}
	bad := agent.UsageEvent{Model: "mx", Tokens: core.PromptTokens{Input: 250_000, CacheWrite1h: 10_000}}
	assertCost(t, c.priceWith(bad, nil), 0, false)
	long := agent.UsageEvent{Model: "mx", Tokens: core.PromptTokens{Input: 250_000, Output: 1_000}}
	assertCost(t, c.priceWith(long, nil), 250_000*0.000001+1_000*0.000002, true)
	assertCost(t, c.priceWith(agent.UsageEvent{Model: "mx", Tokens: core.PromptTokens{Input: 1_000}}, nil), 0.001, true)
	if len(warns) != 1 || !strings.Contains(warns[0], "mx.above_200k.cacheWrite1h") {
		t.Errorf("warnings = %q, want one above-200k cause", warns)
	}
}

// Delete-sharing readers retain old bytes while new openers see fetched bytes.
// This rejects in-place writes and Windows rename without POSIX semantics.
func TestRatesRefreshReplacesHeldSnapshot(t *testing.T) {
	const stale = `{"m1":{"input_cost_per_token":0.000009}}`
	path := pinStaleCatalog(t, stale)
	held, err := fs.OpenNoBlock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	c, err := loadCatalogFrom(serveRates(t, http.StatusOK, testCatalog), testutil.Now())
	assertFetchedCatalog(t, c, err)
	assertPersistedCatalog(t, path)
	assertCatalogBytes(t, held, stale)
}

// TestRatesCacheWriteFailureStillPrices pins that a failed cache write is
// non-fatal: the loader prices the fetched catalog, warns, and leaves no
// cooldown marker, so the next run can fetch and price again.
func TestRatesCacheWriteFailureStillPrices(t *testing.T) {
	path := isolatedRatesCache(t)
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	url, hits := serveRatesCounting(t, http.StatusOK, testCatalog)
	errOut := testutil.CaptureStderr(t, func() {
		c, err := loadCatalogFrom(url, testutil.Now())
		assertFetchedCatalog(t, c, err)
	})
	if !strings.Contains(errOut, "rate cache write failed") {
		t.Errorf("stderr must disclose the cache-write failure:\n%s", errOut)
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		t.Fatalf("cache directory replaced or missing: info=%v err=%v", info, err)
	}
	assertNoRatesTempLeak(t, path)
	if _, err := os.Stat(attemptPath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cache-write failure must not arm a cooldown: %v", err)
	}
	// The next run refetches and prices; storage failure must not hide costs.
	testutil.CaptureStderr(t, func() {
		c, err := loadCatalogFrom(url, testutil.Now())
		assertFetchedCatalog(t, c, err)
	})
	assertRatesFetchCount(t, hits, 2)
}

// TestRatesCacheWriteFailureRefetchesEveryRun pins both blocked-cache shapes:
// a working network keeps pricing, and no cooldown marker suppresses the next
// fetch.
func TestRatesCacheWriteFailureRefetchesEveryRun(t *testing.T) {
	for _, blockedParent := range []bool{false, true} {
		name := "cache path is directory"
		if blockedParent {
			name = "cache parent is file"
		}
		t.Run(name, func(t *testing.T) {
			path, marker := blockRatesCacheWrite(t, blockedParent)
			url, hits := serveRatesCounting(t, http.StatusOK, testCatalog)
			for i := int32(1); i <= 2; i++ {
				errOut := testutil.CaptureStderr(t, func() {
					c, err := loadCatalogFrom(url, testutil.Now())
					assertFetchedCatalog(t, c, err)
				})
				want := "rate cache write failed"
				if blockedParent {
					want = "skipping the rate cache write"
				}
				if !strings.Contains(errOut, want) {
					t.Errorf("run %d stderr must name the cache-write failure (%q):\n%s", i, want, errOut)
				}
				assertRatesFetchCount(t, hits, i)
				if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("run %d must not leave a cooldown marker: %v", i, err)
				}
			}
			assertNoRatesTempLeak(t, path)
		})
	}
}

// TestMarkFetchAttemptFallsBackWhenCacheDirUnwritable pins the marker fallback:
// when HOME/.wtm cannot be created (it is a file), a per-cache marker under the
// OS temp directory still arms the cooldown.
func TestMarkFetchAttemptFallsBackWhenCacheDirUnwritable(t *testing.T) {
	path := isolatedRatesCache(t)
	t.Cleanup(func() { _ = os.Remove(fallbackAttemptPath(path)) })
	if err := os.WriteFile(filepath.Dir(path), []byte("block"), 0o644); err != nil {
		t.Fatal(err)
	}
	url, hits := serveRatesCounting(t, http.StatusInternalServerError, "boom")
	if _, err := loadCatalogFrom(url, testutil.Now()); err == nil {
		t.Fatal("a cold outage with an unwritable cache directory must fail")
	}
	if _, err := loadCatalogFrom(url, testutil.Now()); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("second load = %v, want the recorded HTTP 500 cause", err)
	}
	if hits.Load() != 1 {
		t.Errorf("fetches = %d, want 1: the fallback marker must arm the cooldown", hits.Load())
	}
}

// TestFetchCoolingDownIgnoresFutureMarker pins the clock guard: a marker with a
// future mtime is invalid, not an arbitrarily long cooldown.
func TestFetchCoolingDownIgnoresFutureMarker(t *testing.T) {
	path := isolatedRatesCache(t)
	marker := writeFallbackMarker(t, path, rateAttemptRecord{Message: "future"}, time.Now().Add(time.Hour))
	if cooling, _ := fetchCoolingDown(path); cooling {
		t.Fatal("a future marker must not cool down")
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("future marker must be removed: %v", err)
	}
}

// TestFetchCoolingDownRejectsNonRegularMarker pins the file-type guard: a
// directory at the marker path is never opened as a marker.
func TestFetchCoolingDownRejectsNonRegularMarker(t *testing.T) {
	path := isolatedRatesCache(t)
	marker := fallbackAttemptPath(path)
	if err := os.MkdirAll(marker, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(marker) })
	if cooling, _ := fetchCoolingDown(path); cooling {
		t.Fatal("a non-regular marker must not cool down")
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid marker must be removed: %v", err)
	}
}

// TestFetchCoolingDownRemovesExpiredMarker pins cleanup: an expired marker
// cannot leak in the fallback directory forever.
func TestFetchCoolingDownRemovesExpiredMarker(t *testing.T) {
	path := isolatedRatesCache(t)
	marker := writeFallbackMarker(t, path, rateAttemptRecord{Message: "old"}, time.Now().Add(-ratesRetryCooldown-time.Minute))
	if cooling, _ := fetchCoolingDown(path); cooling {
		t.Fatal("an expired marker must not cool down")
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired marker must be removed: %v", err)
	}
}

// TestReadAttemptCauseSanitizesControlCharacters pins the terminal-injection
// guard: marker text is stripped of control bytes before it reaches stderr.
func TestReadAttemptCauseSanitizesControlCharacters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "marker")
	testutil.WriteFile(t, path, `{"message":"a\u001b[31mb\nc"}`, 0o600)
	err := readAttemptCause(path)
	if err == nil {
		t.Fatal("marker must produce a cause")
	}
	if got := err.Error(); got != "a[31mbc" {
		t.Fatalf("cause = %q, want control bytes stripped", got)
	}
}

// TestSanitizeAttemptMessageExactCap pins the length cap: output never exceeds
// maxAttemptMessageBytes and never splits a multi-byte rune to fit.
func TestSanitizeAttemptMessageExactCap(t *testing.T) {
	msg := strings.Repeat("x", maxAttemptMessageBytes-1) + "\U0001F600" + strings.Repeat("y", 16)
	got := sanitizeAttemptMessage(msg)
	if len(got) > maxAttemptMessageBytes {
		t.Fatalf("len = %d, want <= %d", len(got), maxAttemptMessageBytes)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("cause %q is not valid UTF-8: a rune was split", got)
	}
}

// TestClearAttemptMarkersRemovesBoth pins cleanup after a successful fetch.
func TestClearAttemptMarkersRemovesBoth(t *testing.T) {
	path := isolatedRatesCache(t)
	testutil.WriteFile(t, attemptPath(path), `{"message":"old"}`, 0o600)
	fallback := writeFallbackMarker(t, path, rateAttemptRecord{Message: "old"}, time.Now())
	clearAttemptMarkers(path)
	for _, marker := range []string{attemptPath(path), fallback} {
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("marker %s survived cleanup: %v", marker, err)
		}
	}
}

// TestFetchRatesRejectsOversizedBody pins the read cap: a body over the limit
// is refused with the size sentinel and never returned for parsing.
func TestFetchRatesRejectsOversizedBody(t *testing.T) {
	url, _ := serveRatesCounting(t, http.StatusOK, strings.Repeat("x", ratesMaxBytes+1))
	data, err := fetchRates(context.Background(), url)
	if data != nil || !errors.Is(err, errRateCatalogTooLarge) {
		t.Fatalf("fetchRates = %d bytes, %v; want nil, errRateCatalogTooLarge", len(data), err)
	}
}

// TestFetchRatesAcceptsExactSizeLimit pins the boundary: the cap rejects only
// a body larger than the limit, never exactly the limit.
func TestFetchRatesAcceptsExactSizeLimit(t *testing.T) {
	url, _ := serveRatesCounting(t, http.StatusOK, strings.Repeat("x", ratesMaxBytes))
	data, err := fetchRates(context.Background(), url)
	if err != nil || len(data) != ratesMaxBytes {
		t.Fatalf("fetchRates = %d bytes, %v; want the exact cap accepted", len(data), err)
	}
}

// TestRatesOversizedWithoutCacheFails pins the cold path: an oversized body
// with no fallback catalog reports the size error, not a missing-file error.
func TestRatesOversizedWithoutCacheFails(t *testing.T) {
	isolatedRatesCache(t)
	url, hits := serveRatesCounting(t, http.StatusOK, strings.Repeat("x", ratesMaxBytes+1))
	if _, err := loadCatalogFrom(url, testutil.Now()); !errors.Is(err, errRateCatalogTooLarge) {
		t.Fatalf("err = %v, want errRateCatalogTooLarge", err)
	}
	if _, err := loadCatalogFrom(url, testutil.Now()); !errors.Is(err, errRateCatalogTooLarge) {
		t.Fatalf("cooled-down err = %v, want the recorded size cause", err)
	}
	if hits.Load() != 1 {
		t.Errorf("fetches = %d, want 1: the retry must cool down", hits.Load())
	}
}

// TestRatesOversizedFallsBackToStale pins the fallback order: a stale cache
// still prices when the fetched body breaks the size cap.
func TestRatesOversizedFallsBackToStale(t *testing.T) {
	pinStaleCatalog(t, testCatalog)
	url, hits := serveRatesCounting(t, http.StatusOK, strings.Repeat("x", ratesMaxBytes+1))
	c, err := loadCatalogFrom(url, testutil.Now())
	if err != nil {
		t.Fatalf("stale fallback: %v", err)
	}
	if _, ok := c["m1"]; !ok {
		t.Fatal("stale cache was not used")
	}
	if _, err := loadCatalogFrom(url, testutil.Now()); err != nil {
		t.Fatalf("second load: %v", err)
	}
	if hits.Load() != 1 {
		t.Errorf("fetches = %d, want 1: the retry must cool down", hits.Load())
	}
}

// TestRatesParallelLoadsKeepValidCatalog pins the loader contract under
// concurrency: every loader returns one complete catalog, and the cache holds
// exactly one complete payload. Fewer fetches (cache sharing) pass. An extra
// fetch is rejected by the barrier only while no cache exists; once a peer has
// cached, a rejected loader still passes by serving that cache.
func TestRatesParallelLoadsKeepValidCatalog(t *testing.T) {
	path := isolatedRatesCache(t)
	const loaders = 16
	payloads := parallelRatePayloads(loaders)
	for _, result := range concurrentCatalogLoads(serveRatesBarrier(t, payloads), loaders) {
		assertOneServedCatalog(t, result, payloads)
	}
	assertOneServedCache(t, path, payloads)
}

// TestCorruptTokenCountsPriceUnknown pins the stable price boundary: a negative
// or absurd count taints the price instead of producing negative or overflowing
// money that reads as real.
func TestCorruptTokenCountsPriceUnknown(t *testing.T) {
	rate, search := 0.000001, 0.01
	c := Catalog{"m": {standard: tokenRates{input: &rate}, webSearch: &search}}
	for name, e := range map[string]agent.UsageEvent{
		"negative count":    {Model: "m", Tokens: core.PromptTokens{Input: -5}},
		"absurd count":      {Model: "m", Tokens: core.PromptTokens{Input: int64(maxTokenCount) + 1}},
		"absurd estimate":   {Model: "m", Tokens: core.PromptTokens{UnclassifiedCacheWrite: int64(maxTokenCount) + 1}},
		"negative requests": {Model: "m", WebSearch: -3},
		"absurd requests":   {Model: "m", WebSearch: int64(maxTokenCount) + 1},
	} {
		if p := c.priceWith(e, nil); p.total.List.Known() {
			t.Errorf("%s = %+v, want unknown", name, p.total.List)
		}
	}
}

// TestDerivedPriceCeiling pins the product ceiling: a count inside maxTokenCount
// times a rate inside maxCatalogRate can exceed maxSessionCost, so the bill reads
// unknown, not exact money.
func TestDerivedPriceCeiling(t *testing.T) {
	over, edge, full := 0.000003, 0.000001, int64(maxTokenCount)
	c := Catalog{"m": {standard: tokenRates{input: &over, cacheWrite5m: &over}, webSearch: &over}}
	for _, e := range []agent.UsageEvent{
		{Model: "m", Tokens: core.PromptTokens{Input: full}},
		{Model: "m", Tokens: core.PromptTokens{UnclassifiedCacheWrite: full}},
		{Model: "m", WebSearch: full},
	} {
		var warns []string
		assertCost(t, c.priceWith(e, func(err error) { warns = append(warns, err.Error()) }), 0, false)
		if len(warns) != 1 || !strings.Contains(warns[0], "price: above 1e+06 USD") {
			t.Errorf("%+v: warnings = %q, want one ceiling warning", e, warns)
		}
	}
	// Independent valid tiers can exceed the event ceiling when summed.
	both := Catalog{"m": {standard: tokenRates{input: &over, output: &over}}}
	var warns []string
	p := both.priceWith(agent.UsageEvent{Model: "m", Tokens: core.PromptTokens{Input: 300_000_000_000, Output: 300_000_000_000}}, func(err error) { warns = append(warns, err.Error()) })
	assertCost(t, p, 0, false)
	if !p.tiers[core.TierInput].List.Known() || !p.tiers[core.TierOutput].List.Known() || len(warns) != 1 {
		t.Errorf("event=%+v warnings=%q; want valid tiers and one total warning", p, warns)
	}
	// 1e-6 USD/token × 1e12 tokens is exactly maxSessionCost: still exact money.
	edgeCat := Catalog{"m": {standard: tokenRates{input: &edge}}}
	assertCost(t, edgeCat.priceWith(agent.UsageEvent{Model: "m", Tokens: core.PromptTokens{Input: full}}, nil), maxSessionCost, true)
}

// TestSecondarySearchWarningSurvivesBrokenAuthoritative pins that every stated search size is validated and
// warned, even when the authoritative (first stated) size is broken and the
// class must stay unknown.
func TestSecondarySearchWarningSurvivesBrokenAuthoritative(t *testing.T) {
	m := map[string]json.RawMessage{
		"search_context_size_medium": json.RawMessage(`"not-a-number"`),
		"search_context_size_low":    json.RawMessage(`[1]`),
		"search_context_size_high":   json.RawMessage(`{"x":1}`),
	}
	var warns []string
	if got := searchRate(m, "m", func(err error) { warns = append(warns, err.Error()) }); got != nil {
		t.Errorf("searchRate = %v, want nil when the authoritative size is broken", got)
	}
	if len(warns) != 3 {
		t.Errorf("warnings = %q, want one per stated size (medium/low/high)", warns)
	}
}

// TestCatalogDocumentationRowsRecognizedSilently pins that documentation rows (sample_spec and
// comment rows) are recognised before any price decode, so their prose values
// never warn and never become catalog entries.
func TestCatalogDocumentationRowsRecognizedSilently(t *testing.T) {
	var warns []string
	c, err := ParseCatalog(strings.NewReader(`{"sample_spec":{"input_cost_per_token":"float","search_context_cost_per_query":"prose"},"#comment":{"note":"ignore"},"m":{"input_cost_per_token":0.000001}}`),
		func(err error) { warns = append(warns, err.Error()) })
	if err != nil {
		t.Fatalf("parseCatalog: %v", err)
	}
	if len(c) != 1 {
		t.Fatalf("catalog = %v, want only the priced row", c)
	}
	if len(warns) != 0 {
		t.Errorf("warnings = %q, want none for documentation rows", warns)
	}
}

// TestSearchRateFirstStatedSizeWinsInvalidWarn pins that every stated search size is validated on
// decode (negative and over-limit figures warn once each), while the first
// stated size keeps precedence and the selected price survives.
func TestSearchRateFirstStatedSizeWinsInvalidWarn(t *testing.T) {
	m := map[string]json.RawMessage{
		"search_context_size_medium": json.RawMessage(`0.01`),
		"search_context_size_low":    json.RawMessage(`-1`),
		"search_context_size_high":   json.RawMessage(`2`),
	}
	var warns []string
	got := searchRate(m, "m", func(err error) { warns = append(warns, err.Error()) })
	if got == nil || math.Abs(*got-0.01) > 1e-12 {
		t.Fatalf("searchRate = %v, want 0.01 (first stated size wins)", got)
	}
	if len(warns) != 2 {
		t.Fatalf("warnings = %q, want one per invalid stated size (low/high)", warns)
	}
	for _, want := range []string{"search_context_size_low", "search_context_size_high"} {
		found := false
		for _, w := range warns {
			if strings.Contains(w, want) {
				found = true
			}
		}
		if !found {
			t.Errorf("warnings = %q, want one naming %s", warns, want)
		}
	}
}

// TestRatesRefreshKeepsCacheFileMode pins that a refresh keeps a private cache
// private. The server serves different valid data than the seeded cache, so a
// refresh that never fetches or never replaces the file cannot pass.
func TestRatesRefreshKeepsCacheFileMode(t *testing.T) {
	for _, seed := range []os.FileMode{0o600, 0o666} {
		path := pinStaleCatalog(t, testCatalog)
		if err := os.Chmod(path, seed); err != nil {
			t.Fatal(err)
		}
		// A valid payload distinct from testCatalog: only a real replacement proves
		// the refresh wrote through to the cache file.
		replacement := `{"m-replaced":{"input_cost_per_token":0.000003,"output_cost_per_token":0.000004}}`
		url, hits := serveRatesCounting(t, http.StatusOK, replacement)
		if _, err := loadCatalogFrom(url, testutil.Now()); err != nil {
			t.Fatalf("loadCatalogFrom: %v", err)
		}
		if hits.Load() != 1 {
			t.Fatalf("server hits = %d, want 1: a refresh must fetch", hits.Load())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != replacement {
			t.Fatalf("cache bytes = %q, want the replacement payload", data)
		}
		// Windows does not preserve POSIX permission bits, so the mode invariant
		// only holds where chmod does.
		if runtime.GOOS != "windows" {
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != seed {
				t.Fatalf("seed %o: cache info=%v err=%v, want mode preserved (%o)", seed, info, err, seed)
			}
		}
	}
}

// TestRatesRefreshStatFailureKeepsCachePath pins that an unreadable mode skips
// the write, and that one stat failure is disclosed once: the cause with its net
// effect, never the same error twice.
func TestRatesRefreshStatFailureKeepsCachePath(t *testing.T) {
	path := isolatedRatesCache(t)
	testutil.MustSymlink(t, filepath.Base(path), path)
	_, causeErr := os.Stat(path) // the loop the loader trips over
	var lerr error
	stderr := testutil.CaptureStderr(t, func() {
		_, lerr = loadCatalogFrom(serveRates(t, http.StatusOK, testCatalog), testutil.Now())
	})
	info, serr := os.Lstat(path)
	if lerr != nil || serr != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("load err=%v; cache path replaced: info=%v err=%v", lerr, info, serr)
	}
	if causeErr == nil {
		t.Fatal("the link loop must not be statable: the fixture is wrong")
	}
	if want := causeErr.Error(); strings.Count(stderr, want) != 1 {
		t.Fatalf("cause %q appears %d times, want exactly one warning: %q", want, strings.Count(stderr, want), stderr)
	}
	if n := strings.Count(stderr, "warning: "); n != 1 {
		t.Fatalf("warnings = %d, want exactly one: %q", n, stderr)
	}
	if !strings.Contains(stderr, "skipping the rate cache write") {
		t.Errorf("stderr = %q, want the net effect of the stat failure", stderr)
	}
}

// TestCorruptPromptKeepsStandardOnlyPrice pins that a rejected prompt count
// refuses long-context selection but not a model whose rates never depend on
// context: valid sibling tokens stay priced and the corrupt tier stays unknown.
func TestCorruptPromptKeepsStandardOnlyPrice(t *testing.T) {
	c := Catalog{"m": {standard: tokenRates{input: fptr(0.000001), output: fptr(0.000002)}}}
	p := c.priceWith(agent.UsageEvent{Model: "m", Tokens: core.PromptTokens{
		Input: 10, Output: 5, Corrupt: core.TierMask(0).With(core.TierInput),
	}}, nil)
	assertCost(t, p, 0, false)
	if p.tiers[core.TierInput].List.Known() || !p.tiers[core.TierOutput].List.Known() {
		t.Errorf("tiers = %+v, want the corrupt input unknown and output priced", p.tiers)
	}
}

// TestBareIDCorruptRowStaysUnknown pins the bare-id exact-row contract: a row
// whose name is not provider-qualified but states a price that fails to decode
// must stay a model with unknown classes, so an alias row formed by stripping
// its suffix cannot supply an exact price, and one warning names the broken
// figure.
func TestBareIDCorruptRowStaysUnknown(t *testing.T) {
	var warns []string
	c, err := ParseCatalog(strings.NewReader(`{"gpt-6-20250101":{"input_cost_per_token":"oops"},"gpt-6":{"input_cost_per_token":0.001}}`),
		func(err error) { warns = append(warns, err.Error()) })
	if err != nil {
		t.Fatal(err)
	}
	p := c.priceWith(agent.UsageEvent{Model: "gpt-6-20250101", Tokens: core.PromptTokens{Input: 100}}, nil)
	assertCost(t, p, 0, false) // unknown, never 0.10 from the alias
	if p.tiers[core.TierInput].List.Known() {
		t.Errorf("input tier = %+v, want unknown: the alias must not substitute", p.tiers[core.TierInput].List)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "gpt-6-20250101.input_cost_per_token") {
		t.Errorf("warnings = %q, want one naming the broken figure", warns)
	}
}

// TestMalformedAboveRateStaysUnknown pins that a stated but undecodable
// above-200k figure rejects that class instead of silently borrowing the cheaper
// standard rate: the total reads unknown with exactly one warning, while valid
// above figures still price at the above rate and rows with no above figures
// still standard-fill.
func TestMalformedAboveRateStaysUnknown(t *testing.T) {
	var warns []string
	c, err := ParseCatalog(strings.NewReader(`{"m":{"input_cost_per_token":0.000001,"output_cost_per_token":0.000002,"input_cost_per_token_above_200k_tokens":"bad"}}`),
		func(err error) { warns = append(warns, err.Error()) })
	if err != nil {
		t.Fatal(err)
	}
	assertCost(t, c.priceWith(agent.UsageEvent{Model: "m", Tokens: core.PromptTokens{Input: 300_000}}, nil), 0, false)
	if len(warns) != 1 || !strings.Contains(warns[0], "above_200k") || !strings.Contains(warns[0], "not a number") {
		t.Errorf("warnings = %q, want one naming the broken above-200k figure", warns)
	}
	valid, _ := ParseCatalog(strings.NewReader(`{"m":{"input_cost_per_token":0.000001,"input_cost_per_token_above_200k_tokens":0.000002}}`), nil)
	assertCost(t, valid.priceWith(agent.UsageEvent{Model: "m", Tokens: core.PromptTokens{Input: 300_000}}, nil), 0.6, true)
	unlisted, _ := ParseCatalog(strings.NewReader(`{"m":{"input_cost_per_token":0.000001}}`), nil)
	assertCost(t, unlisted.priceWith(agent.UsageEvent{Model: "m", Tokens: core.PromptTokens{Input: 300_000}}, nil), 0.3, true)
}

// TestSearchRateBrokenPreferredStaysUnknown pins the search-rate precedence: the
// first stated size is authoritative, so a malformed medium must be rejected
// with one warning and never borrow a lower-priority (low/high) price. A valid
// medium still wins over low, and a later malformed size still warns.
func TestSearchRateBrokenPreferredStaysUnknown(t *testing.T) {
	var warns []string
	c, err := ParseCatalog(strings.NewReader(`{"m":{"input_cost_per_token":0.000001,"search_context_cost_per_query":{"search_context_size_medium":"broken","search_context_size_low":0.01}}}`),
		func(err error) { warns = append(warns, err.Error()) })
	if err != nil {
		t.Fatal(err)
	}
	assertCost(t, c.priceWith(agent.UsageEvent{Model: "m", Tokens: core.PromptTokens{Input: 10}, WebSearch: 4}, nil), 0, false)
	if len(warns) != 1 || !strings.Contains(warns[0], "search_context_size_medium") {
		t.Errorf("warnings = %q, want one naming the broken medium", warns)
	}
	var warns2 []string
	valid, err := ParseCatalog(strings.NewReader(`{"m":{"input_cost_per_token":0.000001,"search_context_cost_per_query":{"search_context_size_medium":0.02,"search_context_size_low":"bad"}}}`),
		func(err error) { warns2 = append(warns2, err.Error()) })
	if err != nil {
		t.Fatal(err)
	}
	assertCost(t, valid.priceWith(agent.UsageEvent{Model: "m", Tokens: core.PromptTokens{Input: 10}, WebSearch: 4}, nil), 0.08001, true)
	if len(warns2) != 1 || !strings.Contains(warns2[0], "search_context_size_low") {
		t.Errorf("warnings = %q, want one naming the broken low", warns2)
	}
}
