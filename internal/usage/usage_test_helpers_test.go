package usage

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/fs"
	"wtm/internal/testutil"
)

// init wires the session parsers into the descriptors with the production
// wiring; in-process tests need it before any usage read.
func init() {
	agent.PiAgent.ParseUsage = PiUsageEvents
	agent.ClaudeAgent.ParseUsage = ClaudeUsageEvents
}

// buildUsageForTest is the test convenience form: it runs the production report
// entry with the conservative LastUsed session set, so the suite exercises the
// same fold as status without building the worktree inventory.
func buildUsageForTest(wtPath string, idx agent.SessionIndex, cat Catalog, subs Subscriptions) (core.WorktreeUsage, error) {
	u, _, err := BuildUsageSessionsReport(wtPath, SessionsUnder(wtPath, idx), cat, subs, testutil.Now(), nil)
	return u, err
}

// failReader is a reader that fails on first read with the given error.
type failReader struct{ err error }

func (f failReader) Read([]byte) (int, error) { return 0, f.err }

// fptr boxes a float64 as a *float64 for event fixtures.
func fptr(v float64) *float64 { return &v }

// addSession is the row shorthand using AddBilledSession with no dedupe masks.
func addSession(u *core.WorktreeUsage, harness string, events []agent.UsageEvent, price func(agent.UsageEvent) PricedEvent) {
	AddBilledSession(u, harness, events, nil, nil, price, testutil.Now())
}

// keptBilled filters events to those the billed mask marks as pricing.
func keptBilled(events []agent.UsageEvent, billed []bool) []agent.UsageEvent {
	var out []agent.UsageEvent
	for i, e := range events {
		if billed[i] {
			out = append(out, e)
		}
	}
	return out
}

// testCatalog is the fixture rate catalog used across usage tests.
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

// serveRates serves body with the given status on a throwaway server.
func serveRates(t *testing.T, status int, body string) string {
	url, _ := serveRatesCounting(t, status, body)
	return url
}

// serveRatesCounting is serveRates plus a request counter.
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

// isolatedRatesCache points the cache at a fresh home with no env override, so
// fetch tests start cold and never read a pre-existing cache.
func isolatedRatesCache(t *testing.T) string {
	t.Helper()
	t.Setenv(ratesEnv, "")
	t.Setenv("WTM_NOW", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return filepath.Join(home, ".wtm", "rates.json")
}

// fetchCoolingDown applies the cooldown check at the test-seam clock.
func fetchCoolingDown(path string) (bool, error) { return fetchCoolingDownAt(path, testutil.Now()) }

// blockRatesCacheWrite makes the cache path unwritable (directory or fallback
// marker variant) and returns the path plus the attempted write location.
func blockRatesCacheWrite(t *testing.T, blockedParent bool) (string, string) {
	t.Helper()
	path := isolatedRatesCache(t)
	if !blockedParent {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		return path, attemptPath(path)
	}
	testutil.WriteFile(t, filepath.Dir(path), "block", 0o644)
	marker := fallbackAttemptPath(path)
	t.Cleanup(func() {
		if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("remove fallback marker: %v", err)
		}
	})
	return path, marker
}

func testRates(t *testing.T) Catalog {
	t.Helper()
	c, err := ParseCatalog(strings.NewReader(testCatalog), nil)
	if err != nil {
		t.Fatalf("ParseCatalog: %v", err)
	}
	return c
}

// claudeUsageLine is one Claude session line with the given usage JSON.
func claudeUsageLine(usage string) string {
	return `{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","requestId":"r1","message":{"id":"m1","model":"m1","usage":` + usage + `}}`
}

// usageIndex writes one session owned by the given harness and returns an index
// that maps it to dir, the way the session walk would.
func usageIndex(t *testing.T, dir, name, harness, line string) agent.SessionIndex {
	t.Helper()
	p := filepath.Join(dir, name)
	testutil.WriteFile(t, p, line+"\n", 0o644)
	return agent.SessionIndex{fs.Canonical(dir): {{Path: p, Harness: harness}}}
}

// claudeWorktreeDir seeds one Claude session in a fresh dir and returns the dir
// with its index.
func claudeWorktreeDir(t *testing.T) (string, agent.SessionIndex) {
	t.Helper()
	dir := t.TempDir()
	return dir, usageIndex(t, dir, "s.jsonl", agent.ClaudeAgent.Name, claudeUsageLine(`{"input_tokens":100000}`))
}

// piUsageLine is one Pi session line pricing `total`.
func piUsageLine(total float64) string {
	return fmt.Sprintf(`{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":%v}}}}`, total)
}

// dedupeOne runs the billed-mask dedupe across sessions and keeps the priced
// events, mirroring the fold's winner selection.
func dedupeOne(sessions ...[]agent.UsageEvent) []agent.UsageEvent {
	billed := dedupeKeyedEvents(sessions, nil)
	var out []agent.UsageEvent
	for i, s := range sessions {
		out = append(out, keptBilled(s, billed[i])...)
	}
	return out
}

// dedupeKeyedEvents decides which occurrence of each billed turn prices. It
// returns a per-session billed mask: true marks the occurrence that contributes
// cost. Spans ignore the mask and fold every event, so dedupe never changes
// activity time. Keyless events always bill. The winner is the first occurrence
// of a key with the best score, independent of coverage: the best measurement
// copy prices the turn. Coverage is a separate per-key verdict the fold applies
// (see disputedKeys and meterDisputed). The caller keeps its event slices; only
// the returned masks describe the change.
func dedupeKeyedEvents(sessions [][]agent.UsageEvent, covered []coveredProof) [][]bool {
	return dedupeMasks(sessions, bestScores(sessions, covered))
}
