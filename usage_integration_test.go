package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/fs"
	"wtm/internal/testutil"
)

// usage_integration_test.go — loader→pricer→cell contracts the unit tables do
// not cover end to end: the unclassified cache write, the pricing modifiers,
// and a partial worktree whose unreadable harness must taint the total.

// claudeUsageLine builds one assistant record with the given usage object, so a
// test drives the real parser rather than a hand-built event.
func claudeUsageLine(usage string) string {
	return `{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","requestId":"r1","message":{"id":"m1","model":"m1","usage":` + usage + `}}`
}

// usageIndex writes one session owned by the given harness and returns an index
// that maps it to dir, the way the session walk would.
func usageIndex(t *testing.T, dir, name, harness, line string) sessionIndex {
	t.Helper()
	p := filepath.Join(dir, name)
	testutil.WriteFile(t, p, line+"\n", 0o644)
	return sessionIndex{fs.Canonical(dir): {{path: p, harness: harness}}}
}

// TestBuildUsageClaudeUnclassifiedCacheWriteIsEstimated pins the end-to-end
// estimate: tokens with no 5m/1h lifetime are priced at the 5-minute rate, the
// cell carries the tilde, and the JSON keeps the number and sets the flag.
func TestBuildUsageClaudeUnclassifiedCacheWriteIsEstimated(t *testing.T) {
	dir := t.TempDir()
	idx := usageIndex(t, dir, "s.jsonl", agent.ClaudeAgent.Name,
		claudeUsageLine(`{"input_tokens":1000,"cache_creation_input_tokens":100}`))
	u, err := buildUsageForTest(dir, idx, testRates(t), subscriptions{})
	if err != nil {
		t.Fatal(err)
	}
	w := core.Worktree{Path: dir, Usage: &u}
	if got := cellCost(w, columnContext{}); got != "~$0.00" {
		t.Errorf("cost = %q, want ~$0.00", got)
	}
	cost := w.Cost()
	if v := moneyJSONValue(cost.Billed); v == nil {
		t.Errorf("json cost = nil, want a number")
	}
	if !moneyIsEstimated(cost.Billed) {
		t.Errorf("json cost missing the estimated flag: %+v", cost.Billed)
	}
}

func TestBuildUsageClaudePricingModifiers(t *testing.T) {
	cases := map[string]struct {
		usage string
		want  float64
	}{
		"standard":     {`{"input_tokens":100000}`, 0.1},
		"batch tier":   {`{"input_tokens":100000,"service_tier":"batch"}`, 0.05},
		"long context": {`{"input_tokens":250000}`, 0.5},
		"web search":   {`{"input_tokens":0,"server_tool_use":{"web_search_requests":2}}`, 0.02},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			idx := usageIndex(t, dir, "s.jsonl", agent.ClaudeAgent.Name, claudeUsageLine(tc.usage))
			u, err := buildUsageForTest(dir, idx, testRates(t), subscriptions{})
			if err != nil {
				t.Fatal(err)
			}
			cost := u.Cost()
			if !cost.Known() {
				t.Fatalf("cost unknown, want %v", tc.want)
			}
			if diff := cost.Billed.Amount - tc.want; diff > 1e-9 || diff < -1e-9 {
				t.Errorf("cost = %v, want %v", cost.Billed.Amount, tc.want)
			}
		})
	}
}

// TestBuildUsageCrossHarnessPartialIsUnknown pins the invariant that decides
// whether a partial sum can masquerade as complete: an unreadable harness must
// taint the total even when it contributes no readable spans, while a readable
// harness keeps its own priced total.
func TestBuildUsageCrossHarnessPartialIsUnknown(t *testing.T) {
	dir := t.TempDir()
	readable := filepath.Join(dir, "c.jsonl")
	testutil.WriteFile(t, readable, claudeUsageLine(`{"input_tokens":1000000}`)+"\n", 0o644)
	idx := sessionIndex{fs.Canonical(dir): {
		{path: filepath.Join(dir, "missing.jsonl"), harness: agent.PiAgent.Name},
		{path: readable, harness: agent.ClaudeAgent.Name},
	}}
	u, err := buildUsageForTest(dir, idx, testRates(t), subscriptions{})
	if err == nil {
		t.Fatal("buildUsageForTest must report the unreadable session")
	}
	if got := cellCost(core.Worktree{Path: dir, Usage: &u}, columnContext{}); got != "unknown" {
		t.Errorf("total cost = %q, want unknown: a partial sum must not look complete", got)
	}
	h, ok := u.Harnesses[agent.ClaudeAgent.Name]
	if !ok {
		t.Fatal("the readable harness was dropped")
	}
	if got := costPairCell(h.Cost); got != "$2.00" {
		t.Errorf("claude cost = %q, want $2.00", got)
	}
	if h.Partial {
		t.Error("a readable harness with no lost records must stay exact")
	}
	for name, m := range h.Models {
		if m.Partial {
			t.Errorf("model %q must stay exact when its harness lost nothing", name)
		}
	}
	var j jsonWorktree
	applyUsageJSON(&j, &u)
	jh := j.Usage[agent.ClaudeAgent.Name]
	if jh.Partial {
		t.Error("readable harness JSON must omit the partial flag")
	}
	for name, m := range jh.Models {
		if m.Partial {
			t.Errorf("readable model JSON %q must omit the partial flag", name)
		}
	}
}

// TestUnwiredParserFailsLoudly pins that a descriptor whose ParseUsage is not
// wired reports the loud error instead of silently returning empty usage
// (guards the deferred-wiring nil hazard).
func TestUnwiredParserFailsLoudly(t *testing.T) {
	dir := t.TempDir()
	idx := usageIndex(t, dir, "s.jsonl", agent.PiAgent.Name, "")
	restore := agent.PiAgent.ParseUsage
	agent.PiAgent.ParseUsage = nil
	defer func() { agent.PiAgent.ParseUsage = restore }()

	u, err := buildUsageForTest(dir, idx, testRates(t), subscriptions{})
	if err == nil || !strings.Contains(err.Error(), "usage parser not wired") {
		t.Fatalf("buildUsageForTest err = %v, want the loud unwired-parser error", err)
	}
	if got := cellCost(core.Worktree{Path: dir, Usage: &u}, columnContext{}); got != "unknown" {
		t.Errorf("total cost = %q, want unknown: an unwired parser must taint the total", got)
	}
}

// piUsageLine builds one self-priced Pi record with the given cost total, so a
// test drives the real parser rather than a hand-built event.
func piUsageLine(total float64) string {
	return fmt.Sprintf(`{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":%v}}}}`, total)
}

// TestBuildUsageActivityOrderIndependent pins that activity time comes from the
// original events, so deduplicating a shared transcript never shrinks a session
// span. Both session orders yield the same active time and the same total.
func TestBuildUsageActivityOrderIndependent(t *testing.T) {
	piLine := func(id, ts string, cost float64) string {
		return fmt.Sprintf(`{"type":"message","id":%q,"timestamp":%q,"message":{"role":"assistant","model":"m","usage":{"cost":{"total":%v}}}}`, id, ts, cost)
	}
	bodyA := piLine("e0", "2026-01-01T00:00:00Z", 1) + "\n" + piLine("e1", "2026-01-01T00:00:10Z", 1) + "\n"
	bodyB := bodyA + piLine("e2", "2026-01-01T00:00:20Z", 1) + "\n"
	for _, order := range []string{"ab", "ba"} {
		t.Run(order, func(t *testing.T) {
			dir := t.TempDir()
			a := filepath.Join(dir, "a.jsonl")
			b := filepath.Join(dir, "b.jsonl")
			testutil.WriteFile(t, a, bodyA, 0o644)
			testutil.WriteFile(t, b, bodyB, 0o644)
			refs := []sessionRef{{path: a, harness: agent.PiAgent.Name}, {path: b, harness: agent.PiAgent.Name}}
			if order == "ba" {
				refs[0], refs[1] = refs[1], refs[0]
			}
			u, err := buildUsageForTest(dir, sessionIndex{fs.Canonical(dir): refs}, nil, subscriptions{})
			if err != nil {
				t.Fatal(err)
			}
			if got := seconds(u.Active()); got != 20 {
				t.Errorf("active = %ds, want 20s regardless of session order", got)
			}
			if h := u.Harnesses[agent.PiAgent.Name]; h == nil || seconds(h.Active()) != 20 {
				t.Errorf("harness active = %v, want 20s", h)
			}
			if got := u.Cost().Billed.Amount; math.Abs(got-3) > 1e-9 {
				t.Errorf("cost = %v, want 3 (each record billed once)", got)
			}
		})
	}
}

// TestBuildUsageDedupesPiForkAcrossSessionFiles pins that a resumed or forked
// Pi transcript prices once: identical content across files shares one key, so
// the second copy drops instead of doubling the total.
func TestBuildUsageDedupesPiForkAcrossSessionFiles(t *testing.T) {
	dir := t.TempDir()
	pathA := filepath.Join(dir, "a.jsonl")
	pathB := filepath.Join(dir, "b.jsonl")
	testutil.WriteFile(t, pathA, piUsageLine(1.5)+"\n", 0o644)
	testutil.WriteFile(t, pathB, piUsageLine(1.5)+"\n", 0o644)
	idx := sessionIndex{fs.Canonical(dir): {
		{path: pathA, harness: agent.PiAgent.Name},
		{path: pathB, harness: agent.PiAgent.Name},
	}}
	// Pi prices itself; no catalog is involved.
	u, err := buildUsageForTest(dir, idx, nil, subscriptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := costPairCell(u.Cost()); got != "$1.50" {
		t.Errorf("total cost = %q, want $1.50: the repeated Pi record must price once", got)
	}
}

// TestBuildUsageCorruptDuplicateLosesToValidSibling pins that a corrupt copy of
// a repeated billed turn never outranks the valid one: a rejected cost or count
// must not win the slot on its larger token count, so the valid copy prices and
// the money never vanishes into an unknown total.
func TestBuildUsageCorruptDuplicateLosesToValidSibling(t *testing.T) {
	piLine := func(input int64, total float64) string {
		return fmt.Sprintf(`{"type":"message","id":"e0","timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","model":"m","usage":{"input":%d,"cost":{"total":%v}}}}`, input, total)
	}
	for _, tc := range []struct {
		name       string
		harness    string
		cat        catalog
		a, b       string
		wantAmount float64
	}{
		// The corrupt $1e9 copy must lose to the valid $1.50 sibling.
		{"cost-overflow", agent.PiAgent.Name, nil, piLine(1000, 1e9), piLine(1, 1.5), 1.5},
		// m1 charges $1/M input and $2/M output: the valid six-token copy costs
		// 7e-6, while the corrupt copy's 100 output tokens would cost 2e-4.
		{"token-corrupt", agent.ClaudeAgent.Name, testRates(t), claudeUsageLine(`{"input_tokens":-5,"output_tokens":100}`), claudeUsageLine(`{"input_tokens":5,"output_tokens":1}`), 7e-6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			af, bf := filepath.Join(dir, "a.jsonl"), filepath.Join(dir, "b.jsonl")
			testutil.WriteFile(t, af, tc.a+"\n", 0o644)
			testutil.WriteFile(t, bf, tc.b+"\n", 0o644)
			idx := sessionIndex{fs.Canonical(dir): {
				{path: af, harness: tc.harness},
				{path: bf, harness: tc.harness},
			}}
			u, err := buildUsageForTest(dir, idx, tc.cat, subscriptions{})
			if err != nil {
				t.Fatal(err)
			}
			cost := u.Cost()
			if !cost.Known() {
				t.Fatalf("cost unknown: the corrupt duplicate won the slot instead of the valid copy")
			}
			if math.Abs(cost.Billed.Amount-tc.wantAmount) > 1e-12 {
				t.Fatalf("cost = %+v, want %v from the valid copy", cost.Billed, tc.wantAmount)
			}
		})
	}
}

// TestBuildUsageAllUnreadableIsUnknown pins that total loss reads as unknown:
// with no readable spans the worktree keeps no harness, but the partial flag
// must still taint the total instead of reading as no usage.
func TestBuildUsageAllUnreadableIsUnknown(t *testing.T) {
	dir := t.TempDir()
	idx := sessionIndex{fs.Canonical(dir): {
		{path: filepath.Join(dir, "missing.jsonl"), harness: agent.PiAgent.Name},
	}}
	u, err := buildUsageForTest(dir, idx, nil, subscriptions{})
	if err == nil {
		t.Fatal("buildUsageForTest must report the unreadable session")
	}
	if u.HasEvents() {
		t.Fatal("an all-unreadable worktree must keep no harness")
	}
	if !u.Partial {
		t.Error("partial flag lost: total loss must taint the total")
	}
	if got := costPairCell(u.Cost()); got != "unknown" {
		t.Errorf("total cost = %q, want unknown, never -", got)
	}
}

// a resume or fork: a worktree whose two session files repeat the same billed
// turn prices it once, at the most complete record.
func TestBuildUsageDedupesTurnAcrossSessionFiles(t *testing.T) {
	dir := t.TempDir()
	pathA := filepath.Join(dir, "a.jsonl")
	pathB := filepath.Join(dir, "b.jsonl")
	testutil.WriteFile(t, pathA, claudeUsageLine(`{"input_tokens":100000}`)+"\n", 0o644)
	testutil.WriteFile(t, pathB, claudeUsageLine(`{"input_tokens":100000}`)+"\n", 0o644)
	idx := sessionIndex{fs.Canonical(dir): {
		{path: pathA, harness: agent.ClaudeAgent.Name},
		{path: pathB, harness: agent.ClaudeAgent.Name},
	}}
	u, err := buildUsageForTest(dir, idx, testRates(t), subscriptions{})
	if err != nil {
		t.Fatal(err)
	}
	cost := u.Cost()
	if !cost.Known() {
		t.Fatalf("cost unknown, want a single turn's price")
	}
	if got := costPairCell(cost); got != "$0.10" {
		t.Errorf("total cost = %q, want $0.10: the repeated turn must price once", got)
	}
}

// TestBuildUsageDedupesProviderVariantTurns pins the provider-independent
// dedupe key: one turn repeated across two sessions with different provider
// evidence bills once in either session order, so the order never changes the
// total.
func TestBuildUsageDedupesProviderVariantTurns(t *testing.T) {
	for _, order := range []string{"ab", "ba"} {
		t.Run(order, func(t *testing.T) {
			dir := t.TempDir()
			body := func(provider string) string {
				return fmt.Sprintf(`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"assistant","provider":%q,"model":"m","usage":{"cost":{"total":7}}}}`+"\n", provider)
			}
			a := filepath.Join(dir, "a.jsonl")
			b := filepath.Join(dir, "b.jsonl")
			testutil.WriteFile(t, a, body("p-a"), 0o644)
			testutil.WriteFile(t, b, body("p-b"), 0o644)
			refs := []sessionRef{{path: a, harness: agent.PiAgent.Name}, {path: b, harness: agent.PiAgent.Name}}
			if order == "ba" {
				refs[0], refs[1] = refs[1], refs[0]
			}
			u, err := buildUsageForTest(dir, sessionIndex{fs.Canonical(dir): refs}, nil, subscriptions{})
			if err != nil {
				t.Fatal(err)
			}
			if got := u.Cost().Billed.Amount; math.Abs(got-7) > 1e-9 {
				t.Errorf("cost = %v, want 7: a provider-variant turn must bill once", got)
			}
		})
	}
}

// TestBuildUsageBatchTierWith1hWriteIsUnknown pins that the catalog has no
// batch 1-hour-write rate, so a batch-tier turn with 1h cache writes reads
// unknown rather than silently mispriced.
func TestBuildUsageBatchTierWith1hWriteIsUnknown(t *testing.T) {
	dir := t.TempDir()
	idx := usageIndex(t, dir, "s.jsonl", agent.ClaudeAgent.Name,
		claudeUsageLine(`{"input_tokens":100,"service_tier":"batch","cache_creation":{"ephemeral_1h_input_tokens":50}}`))
	u, err := buildUsageForTest(dir, idx, testRates(t), subscriptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := costPairCell(u.Cost()); got != "unknown" {
		t.Fatalf("cost = %q, want unknown (no batch 1h-write rate)", got)
	}
	if v := moneyJSONValue(u.Cost().Billed); v != nil {
		t.Fatalf("json cost = %v, want null", *v)
	}
}

// TestBuildUsageActiveTimeSurvivesDedupe pins that dedupe decides which copy of
// a billed turn prices, but activity time folds every event, so the billed mask
// never changes the active total while the cost drops the repeat.
func TestBuildUsageActiveTimeSurvivesDedupe(t *testing.T) {
	a := agent.UsageEvent{At: at(0), End: at(10), Model: "m", Key: "k", Cost: fptr(1)}
	b := agent.UsageEvent{At: at(20), End: at(30), Model: "m", Key: "k", Cost: fptr(1)}
	price := pairPricer(func(e agent.UsageEvent) core.Money {
		var m core.Money
		if e.Cost != nil {
			m.AddKnown(*e.Cost)
		} else {
			m.AddUnknown()
		}
		return m
	})
	var whole, deduped core.WorktreeUsage
	addBilledSession(&whole, "pi", []agent.UsageEvent{a, b}, nil, nil, price, nowFunc())
	masks := dedupeKeyedEvents([][]agent.UsageEvent{{a, b}}, nil)
	addBilledSession(&deduped, "pi", []agent.UsageEvent{a, b}, nil, masks[0], price, nowFunc())
	if whole.Active() != deduped.Active() {
		t.Fatalf("active = %v after dedupe, want %v (dedupe never changes time)", deduped.Active(), whole.Active())
	}
	if got := costPairCell(whole.Cost()); got != "$2.00" {
		t.Fatalf("whole cost = %q, want $2.00", got)
	}
	if got := costPairCell(deduped.Cost()); got != "$1.00" {
		t.Fatalf("deduped cost = %q, want $1.00", got)
	}
}

// TestBuildUsageBadTimestampWarnsAndPartials pins the never-silent contract: a
// billed record with a bad timestamp still drops, but the run warns once and
// the total reads partial instead of a smaller exact number.
func TestBuildUsageBadTimestampWarnsAndPartials(t *testing.T) {
	dir := t.TempDir()
	session := filepath.Join(dir, "s.jsonl")
	bad := `{"type":"message","timestamp":"nope","message":{"role":"assistant","model":"m","usage":{"cost":{"total":9}}}}`
	testutil.WriteFile(t, session, piUsageLine(1.5)+"\n"+bad+"\n", 0o644)
	ws := workspace{
		wts: []core.Worktree{{Path: dir}},
		idx: sessionIndex{fs.Canonical(dir): {{path: session, harness: agent.PiAgent.Name}}},
	}
	errOut := captureStderr(t, func() { _ = ws.loadUsage(nil, nowFunc()) })
	if got := strings.Count(errOut, warnPrefix); got != 1 {
		t.Fatalf("warnings = %d, want 1:\n%s", got, errOut)
	}
	u := ws.wts[0].Usage
	if u == nil || !u.Partial {
		t.Fatalf("dropped records must taint the total: %+v", u)
	}
	if got := cellCost(ws.wts[0], columnContext{}); got != "unknown" {
		t.Errorf("cost = %q, want unknown", got)
	}
}

// TestBuildUsageOversizedRecordWarnsAndPartials pins the disclosure end to end:
// an oversized billed record is counted, the total is partial, and the warning
// names the loss while a later good record still folds.
func TestBuildUsageOversizedRecordWarnsAndPartials(t *testing.T) {
	dir := t.TempDir()
	session := filepath.Join(dir, "s.jsonl")
	big := `{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":9}},"pad":"` + strings.Repeat("a", agent.MaxSessionHeader) + `"}}`
	testutil.WriteFile(t, session, big+"\n"+piUsageLine(1.5)+"\n", 0o644)
	ws := workspace{
		wts: []core.Worktree{{Path: dir}},
		idx: sessionIndex{fs.Canonical(dir): {{path: session, harness: agent.PiAgent.Name}}},
	}
	errOut := captureStderr(t, func() { _ = ws.loadUsage(nil, nowFunc()) })
	if !strings.Contains(errOut, "oversized") {
		t.Fatalf("warning must name the oversized loss:\n%s", errOut)
	}
	u := ws.wts[0].Usage
	if u == nil || !u.Partial {
		t.Fatalf("oversized record must taint the total: %+v", u)
	}
	if h := u.Harnesses[agent.PiAgent.Name]; h == nil || len(h.Models) == 0 {
		t.Fatalf("the good record after the loss must still fold: %+v", u)
	}
}

// TestBuildUsageOversizedUnbilledRecordDoesNotTaint pins the precise-loss
// policy: an oversized user message cannot carry billed usage, so it is skipped
// without warning and without hiding the readable cost.
func TestBuildUsageOversizedUnbilledRecordDoesNotTaint(t *testing.T) {
	dir := t.TempDir()
	session := filepath.Join(dir, "s.jsonl")
	big := `{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"user","content":"` + strings.Repeat("a", agent.MaxSessionHeader) + `"}}`
	testutil.WriteFile(t, session, big+"\n"+piUsageLine(1.5)+"\n", 0o644)
	ws := workspace{
		wts: []core.Worktree{{Path: dir}},
		idx: sessionIndex{fs.Canonical(dir): {{path: session, harness: agent.PiAgent.Name}}},
	}
	errOut := captureStderr(t, func() { _ = ws.loadUsage(nil, nowFunc()) })
	if errOut != "" {
		t.Fatalf("non-billed oversized record must not warn:\n%s", errOut)
	}
	u := ws.wts[0].Usage
	if u == nil || u.Partial {
		t.Fatalf("non-billed oversized record must not taint the total: %+v", u)
	}
	if got := costPairCell(u.Cost()); got != "$1.50" {
		t.Fatalf("cost = %q, want the readable $1.50", got)
	}
}

// TestBuildUsageProvenPiPlusEstimatedClaudeAsksNoOverageLegend pins end-to-end that an exact proven
// Pi charge beside an unproven Claude cache-write estimate
// carries the cache cause only, so the allowance caveat must not print.
func TestBuildUsageProvenPiPlusEstimatedClaudeAsksNoOverageLegend(t *testing.T) {
	sandbox(t)
	dir := t.TempDir()
	piPath := filepath.Join(dir, "p.jsonl")
	claudePath := filepath.Join(dir, "c.jsonl")
	testutil.WriteFile(t, piPath, piProviderLine("openai-codex", 1)+"\n", 0o644)
	testutil.WriteFile(t, claudePath, claudeUsageLine(`{"input_tokens":1000,"cache_creation_input_tokens":100}`)+"\n", 0o644)
	idx := sessionIndex{fs.Canonical(dir): {
		{path: piPath, harness: agent.PiAgent.Name},
		{path: claudePath, harness: agent.ClaudeAgent.Name},
	}}
	u, err := buildUsageForTest(dir, idx, testRates(t), loadSubscriptions(true))
	if err != nil {
		t.Fatal(err)
	}
	r := costReasons(u.Cost())
	if !r.cache {
		t.Errorf("reasons = %+v, want the cache-write caveat", r)
	}
	if r.overage {
		t.Errorf("reasons = %+v, want no allowance caveat: the estimate is a token split", r)
	}
}

// TestLoadUsagePiOnlyNeedsNoRatesCatalog pins that a repo with only Pi sessions
// resolves cost from the harness record without loading the catalog, so a
// missing WTM_RATES and an offline host change nothing.
func TestLoadUsagePiOnlyNeedsNoRatesCatalog(t *testing.T) {
	sandbox(t)
	// A missing pinned catalog makes any catalog load fail and warn, so this test
	// proves the loader is never reached instead of depending on network state.
	t.Setenv(ratesEnv, filepath.Join(t.TempDir(), "missing.json"))
	t.Setenv(nowEnv, "2026-01-01T01:00:00Z")
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	testutil.WriteFile(t, path, piProviderLine("", 1.5)+"\n", 0o644)
	ws := workspace{
		wts: []core.Worktree{{Path: dir}},
		idx: sessionIndex{fs.Canonical(dir): {{path: path, harness: agent.PiAgent.Name}}},
	}
	errOut := captureStderr(t, func() { _ = ws.loadUsage(nil, nowFunc()) })
	if strings.Contains(errOut, "claude cost unavailable") {
		t.Fatalf("a Pi-only repo must not load the catalog:\n%s", errOut)
	}
	u := ws.wts[0].Usage
	if u == nil || !u.Cost().Billed.Known() {
		t.Fatalf("Pi cost = %+v, want a resolved price", u)
	}
	if got := costPairCell(u.Cost()); got != "$1.50" {
		t.Errorf("cost = %q, want $1.50", got)
	}
}

// TestStatusClaudeCatalogOutageWarnsAndReportsUnknown pins the user-visible
// outage path: a missing catalog keeps status alive, warns, and reports unknown
// cost in both the table and the JSON contract.
func TestStatusClaudeCatalogOutageWarnsAndReportsUnknown(t *testing.T) {
	sandbox(t)
	t.Setenv(ratesEnv, filepath.Join(t.TempDir(), "missing.json"))
	t.Setenv(nowEnv, "2026-01-01T01:00:00Z")
	repo := nativeRepo(t)
	path := mkClaudeSession(t, repo, "outage", time.Date(2026, 1, 1, 0, 0, 10, 0, time.UTC))
	testutil.WriteFile(t, path, claudeTranscript(repo)+claudeUsageLine(`{"input_tokens":1000}`)+"\n", 0o644)

	out, errOut, rc := runWTM(t, repo, []string{"COLUMNS=200"}, "status", "--color=never")
	if rc != 0 {
		t.Fatalf("status exit %d: %s", rc, errOut)
	}
	if !strings.Contains(errOut, "claude cost unavailable") {
		t.Errorf("stderr must disclose the missing catalog:\n%s", errOut)
	}
	if !strings.Contains(out, "unknown") {
		t.Errorf("table must report unknown cost:\n%s", out)
	}

	jsonOut, jsonErr, rc := runWTM(t, repo, nil, "status", "--json")
	if rc != 0 {
		t.Fatalf("status --json exit %d: %s", rc, jsonErr)
	}
	var rows []map[string]any
	if err := json.Unmarshal([]byte(jsonOut), &rows); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, jsonOut)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if v, present := rows[0]["cost"]; !present || v != nil {
		t.Errorf("cost = %v (present %v), want null", v, present)
	}
}

// TestStatusDisclosesPartialPiUsage pins through the real binary that a
// dropped record taints the total, so the table marks ACTIVE with "~", COST
// reads unknown, the partial legend prints, and JSON carries the flag.
func TestStatusDisclosesPartialPiUsage(t *testing.T) {
	sandbox(t)
	t.Setenv(ratesEnv, "")
	t.Setenv(nowEnv, "2026-01-01T01:00:00Z")
	repo := nativeRepo(t)
	path := mkSession(t, repo, "partial", time.Date(2026, 1, 1, 0, 0, 10, 0, time.UTC))
	body := fmt.Sprintf("{\"type\":\"session\",\"cwd\":%q}\n", repo)
	body += `{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":1}}}}
`
	body += `{"type":"message","timestamp":"2026-01-01T00:00:10Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":0}}}}
`
	body += `{"type":"message","timestamp":"bad","message":{"role":"assistant","model":"m","usage":` + "\n"
	testutil.WriteFile(t, path, body, 0o644)

	out, errOut, rc := runWTM(t, repo, []string{"COLUMNS=200"}, "status", "--color=never")
	if rc != 0 {
		t.Fatalf("status exit %d: %s", rc, errOut)
	}
	for _, want := range []string{"~10s", "unknown", partialLegend} {
		if !strings.Contains(out, want) {
			t.Errorf("table missing %q:\n%s", want, out)
		}
	}
	if !strings.Contains(errOut, "session record") {
		t.Errorf("stderr must disclose the dropped record:\n%s", errOut)
	}

	jsonOut, jsonErr, rc := runWTM(t, repo, nil, "status", "--json")
	if rc != 0 {
		t.Fatalf("status --json exit %d: %s", rc, jsonErr)
	}
	var rows []map[string]any
	if err := json.Unmarshal([]byte(jsonOut), &rows); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, jsonOut)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if rows[0]["partial"] != true {
		t.Errorf("partial = %v, want true", rows[0]["partial"])
	}
	if v, present := rows[0]["cost"]; !present || v != nil {
		t.Errorf("cost = %v (present %v), want null", v, present)
	}
}

// TestStatusDisclosesUnsupportedTypePiUsage pins the disclosure through the real binary: a
// readable record of an unhandled type that still reports usage drops, taints
// the total, renders unknown, and stderr names the unsupported record type. The
// usage key is spelled escaped (\u0075sage), which decodes to "usage": the byte
// pre-filter must still route it to the structural scan, or the record would
// vanish silently without tainting.
func TestStatusDisclosesUnsupportedTypePiUsage(t *testing.T) {
	sandbox(t)
	t.Setenv(ratesEnv, "")
	t.Setenv(nowEnv, "2026-01-01T01:00:00Z")
	repo := nativeRepo(t)
	path := mkSession(t, repo, "unsupported-type", time.Date(2026, 1, 1, 0, 0, 10, 0, time.UTC))
	body := fmt.Sprintf("{\"type\":\"session\",\"cwd\":%q}\n", repo)
	body += `{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"user","content":"go"}}` + "\n"
	body += `{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":1}}}}` + "\n"
	body += `{"type":"turn_batch","timestamp":"2026-01-01T00:00:10Z","\u0075sage":{"input":9000,"output":900,"cost":{"total":4.9}}}` + "\n"
	testutil.WriteFile(t, path, body, 0o644)

	out, errOut, rc := runWTM(t, repo, []string{"COLUMNS=200"}, "status", "--color=never")
	if rc != 0 {
		t.Fatalf("status exit %d: %s", rc, errOut)
	}
	if !strings.Contains(out, "unknown") {
		t.Errorf("table must read unknown for the partial COST:\n%s", out)
	}
	for _, want := range []string{"unsupported", "turn_batch"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr must name the unsupported record type (%q):\n%s", want, errOut)
		}
	}

	jsonOut, jsonErr, rc := runWTM(t, repo, nil, "status", "--json")
	if rc != 0 {
		t.Fatalf("status --json exit %d: %s", rc, jsonErr)
	}
	var rows []map[string]any
	if err := json.Unmarshal([]byte(jsonOut), &rows); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, jsonOut)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if rows[0]["partial"] != true {
		t.Errorf("partial = %v, want true", rows[0]["partial"])
	}
	if v, present := rows[0]["cost"]; !present || v != nil {
		t.Errorf("cost = %v (present %v), want null", v, present)
	}
	// The billed assistant's model row survives the dropped sibling and must
	// render the same partial-unknown verdict at the model level, never a blank
	// name key.
	pi := subscriptionObject(t, subscriptionObject(t, rows[0]["usage"])["pi"])
	m := subscriptionObject(t, subscriptionObject(t, pi["models"])["m"])
	if m["cost"] != nil || m["partial"] != true {
		t.Errorf("model m = %#v, want partial unknown", m)
	}
	if models, ok := pi["models"].(map[string]any); ok {
		if _, blank := models[""]; blank {
			t.Error("models must not carry an empty-name row")
		}
	}
}

// TestMetadataTextMentionsUsageDoesNotDrop pins the structural policy on both
// parsers: text that merely spells "usage" — plain or escaped — is not a
// billing key, so queue-operation, summary and progress metadata never taint a
// total.
func TestMetadataTextMentionsUsageDoesNotDrop(t *testing.T) {
	lines := []string{
		`{"type":"queue-operation","operation":"dequeue","note":"usage"}`,
		`{"type":"summary","text":"usage"}`,
		`{"type":"progress","detail":"a\u0075sage b"}`,
	}
	for _, tc := range []struct {
		name  string
		parse func(*bufio.Reader) (agent.SessionParse, error)
	}{
		{"claude", claudeUsageEvents},
		{"pi", piUsageEvents},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := tc.parse(bufio.NewReader(strings.NewReader(strings.Join(lines, "\n") + "\n")))
			if err != nil {
				t.Fatal(err)
			}
			if parsed.Dropped != 0 {
				t.Errorf("dropped = %d, want 0", parsed.Dropped)
			}
			if len(parsed.Events) != 0 || len(parsed.Activity) != 0 {
				t.Errorf("metadata must produce no events or activity")
			}
		})
	}
}

// TestBuildUsageMessageNotLastStillBills pins field-order independence: a
// record whose message block is not the final key still bills exactly, so a
// trailing key never pushes a priced record into the silent-loss path.
func TestBuildUsageMessageNotLastStillBills(t *testing.T) {
	cat, err := parseCatalog(strings.NewReader(claudeSiblingRates), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, harness, line string
		cost                float64
	}{
		{"pi", agent.PiAgent.Name,
			`{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":1.5}}},"meta":{"k":"v"}}`,
			1.5},
		{"claude", agent.ClaudeAgent.Name,
			`{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","requestId":"r1","message":{"id":"x","model":"m","usage":{"input_tokens":1000,"output_tokens":500}},"meta":{"k":"v"}}`,
			20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			idx := usageIndex(t, dir, "s.jsonl", tc.harness, tc.line)
			u, err := buildUsageForTest(dir, idx, cat, subscriptions{})
			if err != nil {
				t.Fatal(err)
			}
			if u.Partial {
				t.Error("trailing keys must not taint the total")
			}
			b := u.Cost().Billed
			if !b.Known() || math.Abs(b.Amount-tc.cost) > 1e-9 {
				t.Errorf("billed cost = %+v, want %v", b, tc.cost)
			}
		})
	}
}

// TestBuildUsageGoodSessionStaysExact pins the other half: a fully readable
// session stays exact, with no warning and no partial flag.
func TestBuildUsageGoodSessionStaysExact(t *testing.T) {
	dir := t.TempDir()
	idx := usageIndex(t, dir, "s.jsonl", agent.PiAgent.Name, piUsageLine(1.5))
	u, err := buildUsageForTest(dir, idx, nil, subscriptions{})
	if err != nil {
		t.Fatal(err)
	}
	if u.Partial {
		t.Error("a fully readable session must not be partial")
	}
	if got := costPairCell(u.Cost()); got != "$1.50" {
		t.Errorf("cost = %q, want $1.50", got)
	}
}

// TestBuildUsageCorruptTierLosesToValidTierSibling pins the tier half of the
// corrupt-duplicate rule: two copies of one Pi turn agree on its tokens and its
// $1 total but report opposite input-class prices. A rejected tier cannot win
// the slot on first occurrence, so the valid copy's $1 tier charge is what the
// fold reports instead of an unknown class.
func TestBuildUsageCorruptTierLosesToValidTierSibling(t *testing.T) {
	piTierLine := func(input float64) string {
		return fmt.Sprintf(`{"type":"message","id":"e0","timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","model":"m","usage":{"input":2,"cost":{"input":%v,"total":1}}}}`, input)
	}
	dir := t.TempDir()
	af, bf := filepath.Join(dir, "a.jsonl"), filepath.Join(dir, "b.jsonl")
	testutil.WriteFile(t, af, piTierLine(-1)+"\n", 0o644)
	testutil.WriteFile(t, bf, piTierLine(1)+"\n", 0o644)
	idx := sessionIndex{fs.Canonical(dir): {
		{path: af, harness: agent.PiAgent.Name},
		{path: bf, harness: agent.PiAgent.Name},
	}}
	u, err := buildUsageForTest(dir, idx, nil, subscriptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Harness(agent.PiAgent.Name).Model("m").Tiers[core.TierInput].List; !got.Known() || got.Amount != 1 {
		t.Fatalf("input tier = %+v, want the valid copy's $1", got)
	}
	if cost := u.Cost(); !cost.Billed.Known() || cost.Billed.Amount != 1 {
		t.Fatalf("cost = %+v, want the stated $1 total", cost.Billed)
	}
}

// TestStatusEmptyClaudeModelRendersUnknown pins the empty-model contract through
// the real binary: an assistant record that names no model renders under the
// shared unknown label in the table and JSON, never reads a catalog price — even
// when the catalog pins an "unknown" entry — and keeps its readable tokens.
func TestStatusEmptyClaudeModelRendersUnknown(t *testing.T) {
	sandbox(t)
	t.Setenv(nowEnv, "2026-01-01T01:00:00Z")
	rates := filepath.Join(t.TempDir(), "rates.json")
	testutil.WriteFile(t, rates, `{"unknown":{"input_cost_per_token":0.01,"output_cost_per_token":0.02}}`, 0o644)
	repo := nativeRepo(t)
	path := mkClaudeSession(t, repo, "unnamed", time.Date(2026, 1, 1, 0, 0, 10, 0, time.UTC))
	testutil.WriteFile(t, path, claudeTranscript(repo)+`{"type":"assistant","timestamp":"2026-01-01T00:00:05Z","requestId":"r1","message":{"id":"m1","model":"","stop_reason":"end_turn","usage":{"input_tokens":1000,"output_tokens":500}}}`+"\n", 0o644)

	out, stderr, rc := runWTM(t, repo, []string{ratesEnv + "=" + rates, "COLUMNS=200"}, "status", "--color=never")
	if rc != 0 {
		t.Fatalf("status exit %d: %s", rc, stderr)
	}
	if !strings.Contains(out, unknownValue) {
		t.Errorf("table detail must render the unknown model label:\n%s", out)
	}

	jsonOut, jsonErr, rc := runWTM(t, repo, []string{ratesEnv + "=" + rates}, "status", "--json")
	if rc != 0 {
		t.Fatalf("status --json exit %d: %s", rc, jsonErr)
	}
	rows := statusRows(t, jsonOut)
	m := statusModel(t, rows[0], agent.ClaudeAgent.Name, unknownValue)
	if m["cost"] != nil {
		t.Errorf("unknown model cost = %v, want null: the reserved label must never price", m["cost"])
	}
	if got := statusTier(t, m, "input")["tokens"]; got != float64(1000) {
		t.Errorf("input tier tokens = %v, want 1000", got)
	}
	if got := statusTier(t, m, "output")["tokens"]; got != float64(500) {
		t.Errorf("output tier tokens = %v, want 500", got)
	}
	models := subscriptionObject(t, subscriptionObject(t, rows[0]["usage"])[agent.ClaudeAgent.Name])["models"]
	if models, ok := models.(map[string]any); ok {
		if _, blank := models[""]; blank {
			t.Error("models must not carry an empty-name key")
		}
	}
}

// TestPiUsageTailLossKeepsCompletedRecords pins the record-level loss at the
// report boundary: a cut final record keeps the completed records' cost and
// active time and taints the total partial; a file-open failure still drops the
// whole session.
func TestPiUsageTailLossKeepsCompletedRecords(t *testing.T) {
	dir := t.TempDir()
	good := `{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"user","content":[]}}` + "\n" +
		`{"type":"message","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":0.5}}}}`
	cut := "\n" + `{"type":"message","timestamp":"2026-01-01T00:00:02Z","message":{"role":"assistant","model":"m","content":[{"type":"text","text":"hel`
	p := filepath.Join(dir, "s.jsonl")
	testutil.WriteFile(t, p, good+cut, 0o644)
	idx := sessionIndex{fs.Canonical(dir): {{path: p, harness: agent.PiAgent.Name}}}
	u, err := buildUsageForTest(dir, idx, nil, loadSubscriptions(false))
	if err == nil {
		t.Fatal("tail loss must still disclose the dropped record")
	}
	if !u.Partial {
		t.Error("tail loss must taint the total partial")
	}
	h := u.Harnesses[agent.PiAgent.Name]
	if h == nil {
		t.Fatal("completed harness lost")
	}
	if got := costPairCell(h.Cost); got != "$0.50" {
		t.Errorf("harness cost = %q, want $0.50 (completed record survives)", got)
	}
	if !h.Partial {
		t.Error("harness must carry the partial flag")
	}
	if h.Active() <= 0 {
		t.Errorf("completed record's active time lost: %+v", h)
	}
}

// TestPiUsageOpenFailureStillDropsSession pins that only record-level tail loss
// keeps completed records; a file-open failure keeps today's whole-session drop.
func TestPiUsageOpenFailureStillDropsSession(t *testing.T) {
	dir := t.TempDir()
	idx := sessionIndex{fs.Canonical(dir): {{path: filepath.Join(dir, "missing.jsonl"), harness: agent.PiAgent.Name}}}
	u, err := buildUsageForTest(dir, idx, nil, loadSubscriptions(false))
	if err == nil {
		t.Fatal("open failure must surface an error")
	}
	if !u.Partial {
		t.Error("open failure must taint the total partial")
	}
	if len(u.Harnesses) != 0 {
		t.Errorf("harnesses = %d, want none (whole-session drop)", len(u.Harnesses))
	}
}
