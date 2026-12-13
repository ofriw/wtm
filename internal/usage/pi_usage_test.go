package usage

import (
	"bufio"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/fs"
	"wtm/internal/testutil"
)

// pi_usage_test.go — the Pi parser contract: priced assistant messages, the
// spawn child (which lives only in the parent's tool result), and the rule that
// a child is counted exactly once.

const piFixture = `{"type":"session","version":3,"id":"s","timestamp":"2026-01-01T00:00:00Z","cwd":"/repo"}
{"type":"model_change","id":"m","timestamp":"2026-01-01T00:00:00Z","provider":"p","modelId":"m-default"}
{"type":"message","id":"a","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m-a","usage":{"cost":{"total":0.5}}}}
{"type":"message","id":"u","timestamp":"2026-01-01T00:00:02Z","message":{"role":"assistant","model":"m-a","usage":{"cost":{"total":0.25}}}}
{"type":"message","id":"c","timestamp":"2026-01-01T00:00:04Z","message":{"role":"assistant","model":"m-b","usage":{"cost":{"total":0.1}}}}
{"type":"message","id":"s","timestamp":"2026-01-01T00:00:05Z","message":{"role":"toolResult","toolName":"spawn","details":{"model":"m-child","stats":{"cost":0.7}}}}
{"type":"message","id":"b","timestamp":"2026-01-01T00:00:06Z","message":{"role":"assistant","model":"m-a","usage":{}}}
{"type":"compaction","id":"x","timestamp":"2026-01-01T00:00:07Z","summary":"handoff"}
`

func parsePi(t *testing.T, lines ...string) []agent.UsageEvent {
	t.Helper()
	parsed, err := PiUsageEvents(bufio.NewReader(strings.NewReader(strings.Join(lines, "\n") + "\n")))
	if err != nil {
		t.Fatalf("piUsageEvents: %v", err)
	}
	return parsed.Events
}

func parsePiFixture(t *testing.T) []agent.UsageEvent { return parsePi(t, piFixture) }

func assertPiEvent(t *testing.T, e agent.UsageEvent, model string, cost *float64) {
	t.Helper()
	if e.Model != model {
		t.Errorf("model = %q, want %q", e.Model, model)
	}
	switch {
	case cost == nil && e.Cost != nil:
		t.Errorf("cost = %v, want nil", *e.Cost)
	case cost != nil && e.Cost == nil:
		t.Errorf("cost = nil, want %v", *cost)
	case cost != nil && *e.Cost != *cost:
		t.Errorf("cost = %v, want %v", *e.Cost, *cost)
	}
}

// TestPiUsageReadErrorKeepsCompletedRecords pins the record-level loss contract:
// an interrupted read (io.ErrUnexpectedEOF) keeps the completed records and the
// caller taints only the tail, so a partial session never reads as complete but
// the readable cost survives.
func TestPiUsageReadErrorKeepsCompletedRecords(t *testing.T) {
	good := `{"type":"message","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":1}}}}`
	r := bufio.NewReader(io.MultiReader(
		strings.NewReader(good+"\n"),
		failReader{err: io.ErrUnexpectedEOF},
	))
	parsed, err := PiUsageEvents(r)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v, want io.ErrUnexpectedEOF", err)
	}
	if len(parsed.Events) != 1 {
		t.Fatalf("completed record lost: got %+v", parsed)
	}
	assertPiEvent(t, parsed.Events[0], "m", fptr(1))
}

// TestPiUsageTruncatedFinalRecordKeepsCompleted pins the tail-loss contract for
// Pi: a record cut before its newline keeps the completed records; only the cut
// tail is lost, so the caller taints the total partial.
func TestPiUsageTruncatedFinalRecordKeepsCompleted(t *testing.T) {
	good := `{"type":"message","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":1}}}}`
	cut := `{"type":"message","timestamp":"2026-01-01T00:00:02Z","message":{"role":"assistant","model":"m","content":[{"type":"text","text":"hel`
	parsed, err := PiUsageEvents(bufio.NewReader(strings.NewReader(good + "\n" + cut)))
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v, want io.ErrUnexpectedEOF", err)
	}
	if len(parsed.Events) != 1 {
		t.Fatalf("completed record lost: got %+v", parsed)
	}
	assertPiEvent(t, parsed.Events[0], "m", fptr(1))
}

func TestPiUsageEvents(t *testing.T) {
	events := parsePiFixture(t)
	// Compaction carries no usage and must not become an event.
	if len(events) != 5 {
		t.Fatalf("got %d events, want 5: %+v", len(events), events)
	}
	assertPiEvent(t, events[0], "m-a", fptr(0.5))
	assertPiEvent(t, events[1], "m-a", fptr(0.25))
	assertPiEvent(t, events[2], "m-b", fptr(0.1))
	assertPiEvent(t, events[3], "m-child", fptr(0.7))
	// A usage record with no cost stays an event with an unknown cost.
	assertPiEvent(t, events[4], "m-a", nil)
}

// TestPiModelFallbackFromModelChange pins that an assistant usage record with no
// model is attributed to the session's tracked model, not to "unknown".
func TestPiModelFallbackFromModelChange(t *testing.T) {
	events := parsePi(t,
		`{"type":"model_change","timestamp":"2026-01-01T00:00:00Z","modelId":"m-switched"}`,
		`{"type":"message","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","usage":{"cost":{"total":0.5}}}}`)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1: %+v", len(events), events)
	}
	assertPiEvent(t, events[0], "m-switched", fptr(0.5))
}

// TestPiSpawnCountsOnce pins the no-double-count invariant. Real Pi spawn
// results can carry the child cost in both the tool-result usage and
// details.stats, with equal values. The child must appear as one event.
func TestPiSpawnCountsOnce(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"toolResult","toolName":"spawn","usage":{"input":1,"output":2,"cacheRead":3,"cacheWrite":4,"cost":{"total":0.25}},"details":{"model":"m-child","stats":{"inputTokens":100,"outputTokens":50,"cacheReadTokens":20,"cacheWriteTokens":10,"cost":0.25}}}}`)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1: %+v", len(events), events)
	}
	assertPiEvent(t, events[0], "m-child", fptr(0.25))
	// The two shapes describe one child: stats wins, never the sum.
	if got, want := events[0].Tokens, (core.PromptTokens{Input: 100, Output: 50, CacheRead: 20, CacheWrite5m: 10}); got != want {
		t.Errorf("tokens = %+v, want %+v", got, want)
	}
}

// TestPiSpawnModernStatsTokens pins the modern token shape when the tool-result
// usage carries no token counts.
func TestPiSpawnModernStatsTokens(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"toolResult","toolName":"spawn","details":{"model":"m-child","stats":{"inputTokens":1000,"outputTokens":200,"cacheReadTokens":300,"cacheWriteTokens":40,"cost":0.7}}}}`)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1: %+v", len(events), events)
	}
	if got, want := events[0].Tokens, (core.PromptTokens{Input: 1000, Output: 200, CacheRead: 300, CacheWrite5m: 40}); got != want {
		t.Errorf("tokens = %+v, want %+v", got, want)
	}
}

// TestPiSpawnStatsCostOnlyFallsBackToUsageTokens pins the single-source rule:
// when stats records no token class, the tool-result usage supplies the child's
// tokens, and the stats cost still prices it.
func TestPiSpawnStatsCostOnlyFallsBackToUsageTokens(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"toolResult","toolName":"spawn","usage":{"input":7,"output":3,"cacheRead":5,"cacheWrite":2,"cost":{"total":0.9}},"details":{"model":"m-child","stats":{"cost":0.4}}}}`)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1: %+v", len(events), events)
	}
	// stats wins the cost; usage supplies the missing token classes.
	assertPiEvent(t, events[0], "m-child", fptr(0.4))
	if got, want := events[0].Tokens, (core.PromptTokens{Input: 7, Output: 3, CacheRead: 5, CacheWrite5m: 2}); got != want {
		t.Errorf("tokens = %+v, want %+v", got, want)
	}
}

// TestPiSpawnLegacyResultsSchema pins the older Pi shape: a spawn result writes
// each child under details.results[].usage, with its own model and cost. The
// child must price on its own model, not the parent's, and must span its call.
func TestPiSpawnLegacyResultsSchema(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"assistant","model":"m-parent","content":[{"type":"toolCall","id":"c1","name":"spawn"}],"usage":{"cost":{"total":0.05}}}}`,
		`{"type":"message","timestamp":"2026-01-01T00:00:35Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"spawn","details":{"mode":"spawn","results":[{"prompt":"p","usage":{"model":"m-child","cost":0.7,"input":100,"output":50,"cacheRead":20,"cacheWrite":10},"output":"o"}]}}}`)
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2: %+v", len(events), events)
	}
	spawn := events[1]
	assertPiEvent(t, spawn, "m-child", fptr(0.7))
	if got, want := spawn.Tokens, (core.PromptTokens{Input: 100, Output: 50, CacheRead: 20, CacheWrite5m: 10}); got != want {
		t.Errorf("tokens = %+v, want %+v", got, want)
	}
	if !spawn.At.Equal(at(5)) || !spawn.End.Equal(at(35)) {
		t.Errorf("spawn span = %v..%v, want 00:00:05..00:00:35", spawn.At, spawn.End)
	}
}

// TestPiSpawnLegacyChildProvesNothing pins the fail-closed rule: an older
// result carries no route, so the child keeps an empty provider instead of
// inheriting the parent's — even under a proven parent, it must not read as
// covered.
func TestPiSpawnLegacyChildProvesNothing(t *testing.T) {
	events := parsePi(t,
		`{"type":"model_change","timestamp":"2026-01-01T00:00:00Z","provider":"openai-codex","modelId":"m-parent"}`,
		`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"spawn","details":{"mode":"spawn","results":[{"usage":{"model":"m-child","cost":0.7}}]}}}`)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1: %+v", len(events), events)
	}
	assertPiEvent(t, events[0], "m-child", fptr(0.7))
	if events[0].Provider != "" {
		t.Errorf("provider = %q, want empty (legacy child must not inherit the parent's)", events[0].Provider)
	}
}

// TestPiSpawnLegacyBatch pins a batch spawn that mixed models: one event per
// child, each on its own model, so no child is summed into another's row.
func TestPiSpawnLegacyBatch(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"toolResult","toolName":"spawn","details":{"mode":"spawn","results":[{"usage":{"model":"m-a","cost":0.1,"input":100,"output":10}},{"usage":{"model":"m-b","cost":0.2,"input":200,"output":20}}]}}}`)
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2: %+v", len(events), events)
	}
	assertPiEvent(t, events[0], "m-a", fptr(0.1))
	assertPiEvent(t, events[1], "m-b", fptr(0.2))
	if got, want := events[0].Tokens, (core.PromptTokens{Input: 100, Output: 10}); got != want {
		t.Errorf("m-a tokens = %+v, want %+v", got, want)
	}
	if got, want := events[1].Tokens, (core.PromptTokens{Input: 200, Output: 20}); got != want {
		t.Errorf("m-b tokens = %+v, want %+v", got, want)
	}
}

// TestPiSpawnTokensFoldIntoWorktree pins the downstream contract: child tokens
// reach the model rows, the worktree token total, the cache hit rate, and the
// input:output ratio.
func TestPiSpawnTokensFoldIntoWorktree(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"toolResult","toolName":"spawn","details":{"mode":"spawn","results":[{"usage":{"model":"m-a","cost":0.1,"input":100,"output":10,"cacheRead":50,"cacheWrite":5}},{"usage":{"model":"m-b","cost":0.2,"input":200,"output":20}}]}}}`)
	var u core.WorktreeUsage
	addSession(&u, "pi", events, pairPricer(func(e agent.UsageEvent) core.Money {
		var m core.Money
		if e.Cost != nil {
			m.AddKnown(*e.Cost)
		}
		return m
	}))
	got := u.Tokens()
	want := core.PromptTokens{Input: 300, Output: 30, CacheRead: 50, CacheWrite5m: 5}
	if got != want {
		t.Errorf("worktree tokens = %+v, want %+v", got, want)
	}
	if rate, ok := got.HitRate(); !ok || FormatPercent(rate) != "14.1%" {
		t.Errorf("hit rate = %v/%v, want 14.1%%", rate, ok)
	}
	if ratio, ok := got.OutputRatio(got.Context()); !ok || FormatRatio(ratio) != "11.8:1" {
		t.Errorf("input:output ratio = %v/%v, want 11.8:1", ratio, ok)
	}
}

// TestPiSpawnLegacyIdenticalChildrenKeepBoth pins the dedupe discriminator: two
// children with equal time, model and cost are two real events, not a repeat.
func TestPiSpawnLegacyIdenticalChildrenKeepBoth(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"toolResult","toolName":"spawn","details":{"mode":"spawn","results":[{"usage":{"model":"m-a","cost":0.1}},{"usage":{"model":"m-a","cost":0.1}}]}}}`)
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2: %+v", len(events), events)
	}
	if events[0].Key == events[1].Key {
		t.Errorf("identical children share key %q; dedupe would drop one", events[0].Key)
	}
}

// TestPiEventKeyIgnoresProvider pins the fork-dedupe identity: the same record
// re-attributed to another running provider still dedupes, while a spawn
// batch index keeps two equal children distinct.
func TestPiEventKeyIgnoresProvider(t *testing.T) {
	a := agent.UsageEvent{At: at(5), Model: "m", Provider: "p-a", Cost: fptr(0.5)}
	b := agent.UsageEvent{At: at(5), Model: "m", Provider: "p-b", Cost: fptr(0.5)}
	// Content fallback (no ids): the same record re-attributed to another
	// running provider still dedupes.
	a.Key, b.Key = piEventKey(a, ""), piEventKey(b, "")
	if a.Key != b.Key {
		t.Fatalf("same content keys differ: %q vs %q", a.Key, b.Key)
	}
	// An explicit id is the identity, and it is provider-independent too.
	a.Key, b.Key = piEventKey(a, "e1"), piEventKey(b, "e1")
	if a.Key != b.Key {
		t.Fatalf("same id keys differ: %q vs %q", a.Key, b.Key)
	}
	if piEventKeyN(a, "e1", "spawn:0") == piEventKeyN(a, "e1", "spawn:1") {
		t.Errorf("spawn batch index must keep equal children distinct")
	}
	lists := [][]agent.UsageEvent{{a}, {b}}
	masks := dedupeKeyedEvents(lists, nil)
	if n := len(keptBilled(lists[0], masks[0])) + len(keptBilled(lists[1], masks[1])); n != 1 {
		t.Errorf("forked repeat kept %d events, want 1", n)
	}
}

// TestPiTopLevelUsageRecords pins that a top-level `usage` record (cache
// warming) and a compaction/branch_summary that carries usage all bill. The
// top-level usage record names its own model and provider and seeds the
// running attribution the model-less summary records inherit.
func TestPiTopLevelUsageRecords(t *testing.T) {
	events := parsePi(t,
		`{"type":"model_change","id":"mc","timestamp":"2026-01-01T00:00:00Z","provider":"p-start","modelId":"m-start"}`,
		`{"type":"usage","id":"u1","timestamp":"2026-01-01T00:00:01Z","kind":"cache_warm","provider":"p-warm","model":"m-warm","usage":{"cost":{"total":0.3}}}`,
		`{"type":"compaction","id":"cmp","timestamp":"2026-01-01T00:00:02Z","summary":"s","usage":{"cost":{"total":0.2}}}`,
		`{"type":"branch_summary","id":"br","timestamp":"2026-01-01T00:00:03Z","summary":"s","usage":{"cost":{"total":0.1}}}`)
	if len(events) != 3 {
		t.Fatalf("got %d events, want 3: %+v", len(events), events)
	}
	assertPiEvent(t, events[0], "m-warm", fptr(0.3))
	if events[0].Provider != "p-warm" {
		t.Errorf("top-level usage provider = %q, want p-warm", events[0].Provider)
	}
	assertPiEvent(t, events[1], "m-warm", fptr(0.2))
	assertPiEvent(t, events[2], "m-warm", fptr(0.1))
}

// TestPiRecordIdentityUsesID pins that the entry id is the identity, so two
// distinct records with equal content stay two, while the same id repeated (a
// fork copy) bills once.
func TestPiRecordIdentityUsesID(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","id":"a1","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":0.5}}}}`,
		`{"type":"message","id":"a2","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":0.5}}}}`)
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2: %+v", len(events), events)
	}
	if events[0].Key == events[1].Key {
		t.Errorf("distinct ids share key %q; dedupe would drop one", events[0].Key)
	}
	lists := [][]agent.UsageEvent{{events[0]}, {events[0]}}
	masks := dedupeKeyedEvents(lists, nil)
	if n := len(keptBilled(lists[0], masks[0])) + len(keptBilled(lists[1], masks[1])); n != 1 {
		t.Errorf("forked record kept %d events, want 1", n)
	}
}

// TestPiMissingCostAndZeroCostDiffer pins the cost-presence rule: with no id
// the content fallback still separates a known zero from a missing cost, so an
// unknown total is never hidden behind a zero.
func TestPiMissingCostAndZeroCostDiffer(t *testing.T) {
	zero := parsePi(t, `{"type":"message","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":0}}}}`)
	missing := parsePi(t, `{"type":"message","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m","usage":{}}}`)
	if len(zero) != 1 || len(missing) != 1 {
		t.Fatalf("want one event each, got %d and %d", len(zero), len(missing))
	}
	if zero[0].Key == missing[0].Key {
		t.Errorf("missing cost and known zero share key %q; dedupe would hide the unknown", zero[0].Key)
	}
}

// TestPiIdlessCostRevisionBillsOnce pins the fallback mirror of the id key: two
// id-less copies of one record (partial vs complete stream) share the content
// key, so exactly one bills and the larger cost wins.
func TestPiIdlessCostRevisionBillsOnce(t *testing.T) {
	partial := parsePi(t, `{"type":"message","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":0.01}}}}`)
	complete := parsePi(t, `{"type":"message","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":0.02}}}}`)
	if len(partial) != 1 || len(complete) != 1 {
		t.Fatalf("want one event each, got %d and %d", len(partial), len(complete))
	}
	kept := dedupeOne(partial, complete)
	if len(kept) != 1 {
		t.Fatalf("kept %d events, want 1 (revised copy bills once)", len(kept))
	}
	if kept[0].Cost == nil || *kept[0].Cost != 0.02 {
		t.Fatalf("winner cost = %v, want 0.02", kept[0].Cost)
	}
}

// TestPiSpawnLegacyResultWithoutCost pins that an older child with no cost stays
// an unknown-cost event, attributed to the parent's running model.
func TestPiSpawnLegacyResultWithoutCost(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","model":"m-parent","usage":{"cost":{"total":0.05}}}}`,
		`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"toolResult","toolName":"spawn","details":{"mode":"spawn","results":[{"usage":{}}]}}}`)
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2: %+v", len(events), events)
	}
	assertPiEvent(t, events[1], "m-parent", nil)
	if events[1].Tokens.Total() != 0 {
		t.Errorf("cost-only legacy child tokens = %+v, want none", events[1].Tokens)
	}
}

// TestPiSpawnRoutedProvider pins the child's billing provider: Pi records the
// provider that served a routed child on the spawn result, and that provider —
// not the parent's — must price the child.
func TestPiSpawnRoutedProvider(t *testing.T) {
	events := parsePi(t,
		`{"type":"model_change","timestamp":"2026-01-01T00:00:00Z","provider":"openai-codex","modelId":"m-parent"}`,
		`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"toolResult","toolName":"spawn","details":{"model":"m-child","route":{"status":"routed","provider":"vercel-ai-gateway"},"stats":{"cost":0.6}}}}`)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1: %+v", len(events), events)
	}
	assertPiEvent(t, events[0], "m-child", fptr(0.6))
	if events[0].Provider != "vercel-ai-gateway" {
		t.Errorf("provider = %q, want the routed child's vercel-ai-gateway", events[0].Provider)
	}
}

// TestPiSpawnInheritedProvider pins the fallback: an inherited child records no
// provider, so it bills on the parent's.
func TestPiSpawnInheritedProvider(t *testing.T) {
	events := parsePi(t,
		`{"type":"model_change","timestamp":"2026-01-01T00:00:00Z","provider":"openai-codex","modelId":"m-parent"}`,
		`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"toolResult","toolName":"spawn","details":{"model":"m-child","route":{"status":"inherited"},"stats":{"cost":0.6}}}}`)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1: %+v", len(events), events)
	}
	if events[0].Provider != "openai-codex" {
		t.Errorf("provider = %q, want the parent's openai-codex", events[0].Provider)
	}
}

// TestPiSpawnCostFromUsage covers a child that reports its cost only in the
// tool-result usage: the cost must not be lost or turned unknown.
func TestPiSpawnCostFromUsage(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"toolResult","toolName":"spawn","usage":{"cost":{"total":0.4}},"details":{"model":"m-child"}}}`)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1: %+v", len(events), events)
	}
	assertPiEvent(t, events[0], "m-child", fptr(0.4))
}

// TestPiSpawnWithoutCost pins that a non-error child with no reported cost is an
// unknown-cost event, not a silent omission.
func TestPiSpawnWithoutCost(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","timestamp":"2026-01-01T00:00:07Z","message":{"role":"toolResult","toolName":"spawn","details":{"model":"m-costless"}}}`)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1: %+v", len(events), events)
	}
	assertPiEvent(t, events[0], "m-costless", nil)
}

// TestPiFailedSpawnIsKnownZero pins the accounting fix: a failed spawn that
// reports neither a child nor a cost is a known zero, so it cannot poison the
// worktree total with unknown.
func TestPiFailedSpawnIsKnownZero(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","timestamp":"2026-01-01T00:00:07Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"spawn","isError":true,"details":{}}}`)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1: %+v", len(events), events)
	}
	assertPiEvent(t, events[0], "unknown", fptr(0))
}

// TestPiFailedSpawnBareRecordIsKnownZero pins the pre-filter contract: a failed
// spawn that carries only isError (no usage, stats or details) must still reach
// the parser, so the known-zero event is never silently dropped.
func TestPiFailedSpawnBareRecordIsKnownZero(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","timestamp":"2026-01-01T00:00:07Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"spawn","isError":true}}`)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1: %+v", len(events), events)
	}
	assertPiEvent(t, events[0], "unknown", fptr(0))
}

// TestPiSpawnRunningTime pins that a spawn spans from its tool call to its
// result, so a long child is attributed its running time rather than a point.
func TestPiSpawnRunningTime(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"assistant","model":"m-parent","content":[{"type":"toolCall","id":"c1","name":"spawn"}],"usage":{"cost":{"total":0.05}}}}`,
		`{"type":"message","timestamp":"2026-01-01T00:00:35Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"spawn","isError":true,"details":{}}}`)
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2: %+v", len(events), events)
	}
	spawn := events[1]
	assertPiEvent(t, spawn, "m-parent", fptr(0))
	if !spawn.At.Equal(at(5)) || !spawn.End.Equal(at(35)) {
		t.Errorf("spawn span = %v..%v, want 00:00:05..00:00:35", spawn.At, spawn.End)
	}
}

// TestPiSpawnErrorKeepsReportedCost pins that a failed child's partial cost is
// kept, and still spans its running time.
func TestPiSpawnErrorKeepsReportedCost(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"assistant","model":"m-parent","content":[{"type":"toolCall","id":"c1","name":"spawn"}],"usage":{"cost":{"total":0.01}}}}`,
		`{"type":"message","timestamp":"2026-01-01T00:00:20Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"spawn","isError":true,"usage":{"cost":{"total":0.4}},"details":{"model":"m-child"}}}`)
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2: %+v", len(events), events)
	}
	spawn := events[1]
	assertPiEvent(t, spawn, "m-child", fptr(0.4))
	if !spawn.At.Equal(at(5)) || !spawn.End.Equal(at(20)) {
		t.Errorf("spawn span = %v..%v, want 00:00:05..00:00:20", spawn.At, spawn.End)
	}
}

// TestPiSpawnCallWithoutUsageStillSpans pins the pre-filter rule: an assistant
// record carrying only a spawn toolCall (no usage) must still register the
// call, so the child's running time survives as the result's span.
func TestPiSpawnCallWithoutUsageStillSpans(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"assistant","model":"m-parent","content":[{"type":"toolCall","id":"c1","name":"spawn"}]}}`,
		`{"type":"message","timestamp":"2026-01-01T00:00:35Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"spawn","details":{}}}`)
	// A usage-less assistant record is no cost event; the spawn result is one.
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1: %+v", len(events), events)
	}
	spawn := events[0]
	if !spawn.At.Equal(at(5)) || !spawn.End.Equal(at(35)) {
		t.Errorf("spawn span = %v..%v, want 00:00:05..00:00:35", spawn.At, spawn.End)
	}
}

func TestPiUsageTimestamps(t *testing.T) {
	events := parsePiFixture(t)
	want := time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC)
	if !events[0].At.Equal(want) {
		t.Errorf("first event at = %v, want %v", events[0].At, want)
	}
	// A record without a usable timestamp contributes nothing and is counted.
	parsed, err := PiUsageEvents(bufio.NewReader(strings.NewReader(
		`{"type":"message","timestamp":"nope","message":{"role":"assistant","model":"m","usage":{"cost":{"total":1}}}}` + "\n")))
	if err != nil {
		t.Fatal(err)
	}
	events, dropped := parsed.Events, parsed.Dropped
	if len(events) != 0 {
		t.Fatalf("bad timestamp produced %d events, want 0", len(events))
	}
	if dropped != 1 {
		t.Errorf("dropped = %d, want 1: a bad timestamp must be disclosed", dropped)
	}
}

// TestPiUsageSkipsCorruptLines pins corrupt-JSONL resilience: 'not json' and
// truncated lines interleaved between good events are skipped, and the good
// costs survive intact. The truncated assistant line carries the usage key so
// it passes the pre-filter and exercises the decode-failure path.
func TestPiUsageSkipsCorruptLines(t *testing.T) {
	good := strings.Split(strings.TrimRight(piFixture, "\n"), "\n")
	truncated := `{"type":"message","id":"a","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m-a","usage":{"cost":{"total":`
	lines := []string{
		good[0], good[1], good[2],
		"not json",
		truncated,
		good[3], good[4],
		`{"type":"message","timestamp":"2026-01-01T00:00:0`,
		good[5], good[6], good[7],
	}
	parsed, err := PiUsageEvents(bufio.NewReader(strings.NewReader(strings.Join(lines, "\n") + "\n")))
	if err != nil {
		t.Fatal(err)
	}
	events, dropped := parsed.Events, parsed.Dropped
	if len(events) != 5 {
		t.Fatalf("got %d events, want 5: %+v", len(events), events)
	}
	if dropped != 1 {
		t.Errorf("dropped = %d, want 1: only the truncated usage line is unreadable", dropped)
	}
	assertPiEvent(t, events[0], "m-a", fptr(0.5))
	assertPiEvent(t, events[1], "m-a", fptr(0.25))
	assertPiEvent(t, events[2], "m-b", fptr(0.1))
	assertPiEvent(t, events[3], "m-child", fptr(0.7))
	assertPiEvent(t, events[4], "m-a", nil)
}

// TestPiUsageOversizedRecordIsDropped pins the bounded-memory loss contract: a
// reordered oversized record is counted once, and the next good record prices.
func TestPiUsageOversizedRecordIsDropped(t *testing.T) {
	big := `{"type":"message","pad":"` + strings.Repeat("a", agent.MaxSessionHeader) + `","timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":9}}}}`
	parsed, err := PiUsageEvents(bufio.NewReader(strings.NewReader(big + "\n" + piUsageLine(1.5) + "\n")))
	if err != nil {
		t.Fatal(err)
	}
	events, dropped := parsed.Events, parsed.Dropped
	if dropped != 1 {
		t.Errorf("dropped = %d, want 1", dropped)
	}
	if len(events) != 1 {
		t.Fatalf("got %d events, want only the good record: %+v", len(events), events)
	}
	assertPiEvent(t, events[0], "m", fptr(1.5))
}

// TestPiProviderToolResultDoesNotUpdate pins that a toolResult with a provider
// field does not update the running provider. Only assistant messages carry the
// session's provider; a toolResult's provider belongs to a child agent and must
// not leak into subsequent parent events.
func TestPiProviderToolResultDoesNotUpdate(t *testing.T) {
	events := parsePi(t,
		`{"type":"model_change","timestamp":"2026-01-01T00:00:00Z","provider":"openai-codex","modelId":"m-parent"}`,
		`{"type":"message","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m-parent","provider":"anthropic","usage":{"cost":{"total":0.1}}}}`,
		`{"type":"message","timestamp":"2026-01-01T00:00:02Z","message":{"role":"toolResult","provider":"openai","toolName":"bash","usage":{"cost":{"total":0.05}}}}`,
		`{"type":"message","timestamp":"2026-01-01T00:00:03Z","message":{"role":"assistant","model":"m-parent","usage":{"cost":{"total":0.2}}}}`)
	if len(events) != 3 {
		t.Fatalf("got %d events, want 3: %+v", len(events), events)
	}
	// The toolResult at events[1] must not have updated the running provider.
	// The next assistant message at events[2] must still carry "anthropic".
	if events[2].Provider != "anthropic" {
		t.Errorf("events[2].provider = %q, want anthropic (toolResult provider must not leak)", events[2].Provider)
	}
}

// TestPiCacheMissBillsOnce pins the design rule that Pi reports the cost after
// it re-bills a cache miss: cache fields on a record are informational, and the
// command adds cost.total once — never a separate cache-miss price.
func TestPiCacheMissBillsOnce(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":0.5},"cache_read":1000,"cache_write":500}}}`)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	assertPiEvent(t, events[0], "m", fptr(0.5))
}

// TestPiSameIDCostRevisionBillsOnce pins the id-key rule: two copies of one
// record (partial vs complete stream) share the id, so exactly one bills and
// the larger cost wins.
func TestPiSameIDCostRevisionBillsOnce(t *testing.T) {
	a := agent.UsageEvent{At: at(1), Model: "m", Cost: fptr(0.01)}
	b := agent.UsageEvent{At: at(1), Model: "m", Cost: fptr(0.02)}
	a.Key = piEventKeyN(a, "e1", "")
	b.Key = piEventKeyN(b, "e1", "")
	if a.Key != b.Key {
		t.Fatalf("same id keys differ: %q vs %q", a.Key, b.Key)
	}
	lists := [][]agent.UsageEvent{{a}, {b}}
	masks := dedupeKeyedEvents(lists, nil)
	kept := append(keptBilled(lists[0], masks[0]), keptBilled(lists[1], masks[1])...)
	if len(kept) != 1 {
		t.Fatalf("kept %d events, want 1", len(kept))
	}
	if kept[0].Cost == nil || *kept[0].Cost != 0.02 {
		t.Fatalf("winner cost = %v, want 0.02", kept[0].Cost)
	}
}

// TestPiSameIDNilVsZeroBillsOnce pins the presence rule under an id key: a
// nil-cost copy and a known-zero copy share the id, so exactly one bills and
// the known zero wins over the unknown.
func TestPiSameIDNilVsZeroBillsOnce(t *testing.T) {
	a := agent.UsageEvent{At: at(1), Model: "m"}
	b := agent.UsageEvent{At: at(1), Model: "m", Cost: fptr(0)}
	a.Key = piEventKeyN(a, "e1", "")
	b.Key = piEventKeyN(b, "e1", "")
	if a.Key != b.Key {
		t.Fatalf("same id keys differ: %q vs %q", a.Key, b.Key)
	}
	lists := [][]agent.UsageEvent{{a}, {b}}
	masks := dedupeKeyedEvents(lists, nil)
	kept := append(keptBilled(lists[0], masks[0]), keptBilled(lists[1], masks[1])...)
	if len(kept) != 1 {
		t.Fatalf("kept %d events, want 1", len(kept))
	}
	if kept[0].Cost == nil || *kept[0].Cost != 0 {
		t.Fatalf("winner cost = %v, want the known 0", kept[0].Cost)
	}
}

// TestPiSameIDDifferentTimestampBillsTwice pins the time binding on the id key:
// two unrelated sessions can collide on the short random id, but not on the
// exact timestamp, so both turns must bill.
func TestPiSameIDDifferentTimestampBillsTwice(t *testing.T) {
	a := agent.UsageEvent{At: at(1), Model: "m", Cost: fptr(0.5)}
	b := agent.UsageEvent{At: at(2), Model: "m", Cost: fptr(0.5)}
	a.Key = piEventKeyN(a, "e1", "")
	b.Key = piEventKeyN(b, "e1", "")
	if a.Key == b.Key {
		t.Fatalf("same id but different time share key %q; one turn would drop", a.Key)
	}
	lists := [][]agent.UsageEvent{{a}, {b}}
	masks := dedupeKeyedEvents(lists, nil)
	kept := append(keptBilled(lists[0], masks[0]), keptBilled(lists[1], masks[1])...)
	if len(kept) != 2 {
		t.Fatalf("kept %d events, want 2 (distinct times bill separately)", len(kept))
	}
}

// TestPiIdlessSameTimestampCollisionBillsOnce pins that id-less records with
// equal time, model and cost share one fallback key, so the same record seen in
// two sessions bills once. Both sessions still count toward active time.
func TestPiIdlessSameTimestampCollisionBillsOnce(t *testing.T) {
	line := `{"type":"message","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":0.5}}}}`
	a := parsePi(t, line)
	b := parsePi(t, line)
	if len(a) != 1 || len(b) != 1 {
		t.Fatalf("want one event each, got %d and %d", len(a), len(b))
	}
	if a[0].Key != b[0].Key {
		t.Fatalf("equal id-less records keys differ: %q vs %q", a[0].Key, b[0].Key)
	}
	kept := dedupeOne(a, b)
	if len(kept) != 1 {
		t.Fatalf("kept %d events, want 1 (same-timestamp collision bills once)", len(kept))
	}
}

// TestPiSpawnCopyPairingBillsOnce pins the copy identity: a spawn result that
// appears in two sessions must bill once even when only one session holds the
// call that pairs it with a span. The key must use the result time before the
// paired copy replaces its activity timestamp with the call time.
func TestPiSpawnCopyPairingBillsOnce(t *testing.T) {
	call := `{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"assistant","content":[{"type":"toolCall","id":"c1","name":"spawn"}]}}`
	for _, tc := range []struct{ name, idField string }{
		{"with record id", `"id":"r1",`},
		{"without record id", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := `{"type":"message",` + tc.idField + `"timestamp":"2026-01-01T00:00:35Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"spawn","details":{"model":"m-child","stats":{"inputTokens":100,"outputTokens":50,"cost":0.3}}}}`
			dir := t.TempDir()
			paired, unpaired := filepath.Join(dir, "paired.jsonl"), filepath.Join(dir, "unpaired.jsonl")
			testutil.WriteFile(t, paired, call+"\n"+result+"\n", 0o644)
			testutil.WriteFile(t, unpaired, result+"\n", 0o644)
			idx := agent.SessionIndex{fs.Canonical(dir): {
				{Path: paired, Harness: agent.PiAgent.Name},
				{Path: unpaired, Harness: agent.PiAgent.Name},
			}}
			u, err := buildUsageForTest(dir, idx, nil, Subscriptions{})
			if err != nil {
				t.Fatalf("buildUsageForTest: %v", err)
			}
			if got := CostPairCell(u.Cost()); got != "$0.30" {
				t.Fatalf("cost = %q, want $0.30 (the copied child bills once)", got)
			}
			if got, want := u.Tokens(), (core.PromptTokens{Input: 100, Output: 50}); got != want {
				t.Fatalf("tokens = %+v, want %+v (the copied child folds once)", got, want)
			}
			if got := u.Active(); got != 30*time.Second {
				t.Fatalf("active = %v, want 30s (paired copy keeps the call-to-result span)", got)
			}
		})
	}
}

// TestPiSpawnWithoutIDCrossSessionBillsOnce pins that a spawn batch without a
// record id still dedupes across sessions — the content fallback plus the child
// index is the identity — so a repeated transcript bills each child once.
func TestPiSpawnWithoutIDCrossSessionBillsOnce(t *testing.T) {
	line := `{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"toolResult","toolName":"spawn","details":{"mode":"spawn","results":[{"usage":{"model":"m-a","cost":0.1,"input":100,"output":10,"cacheRead":5,"cacheWrite":2}},{"usage":{"model":"m-b","cost":0.2,"input":200,"output":20}}]}}}`
	a := parsePi(t, line)
	b := parsePi(t, line)
	if len(a) != 2 || len(b) != 2 {
		t.Fatalf("want two children each, got %d and %d", len(a), len(b))
	}
	kept := dedupeOne(a, b)
	if len(kept) != 2 {
		t.Fatalf("kept %d children, want 2 (each child bills once)", len(kept))
	}
	var u core.WorktreeUsage
	price := pairPricer(func(e agent.UsageEvent) core.Money {
		var m core.Money
		if e.Cost != nil {
			m.AddKnown(*e.Cost)
		} else {
			m.AddUnknown()
		}
		return m
	})
	billed := dedupeKeyedEvents([][]agent.UsageEvent{a, b}, nil)
	AddBilledSession(&u, "pi", a, nil, billed[0], price, testutil.Now())
	AddBilledSession(&u, "pi", b, nil, billed[1], price, testutil.Now())
	if got := CostPairCell(u.Cost()); got != "$0.30" {
		t.Fatalf("cost = %q, want $0.30 (cross-session spawn bills once)", got)
	}
	wantTokens := core.PromptTokens{Input: 300, Output: 30, CacheRead: 5, CacheWrite5m: 2}
	if got := u.Tokens(); got != wantTokens {
		t.Fatalf("tokens = %+v, want %+v (each child folds once)", got, wantTokens)
	}
}

// TestPiUsageTokensAndTierCost pins the parser's token contract: a modern Pi
// record fills the shared prompt-token classes and the per-class price split,
// while a legacy total-only record leaves both token and tier data absent.
func TestPiUsageTokensAndTierCost(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","id":"a1","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m","usage":{"input":100,"output":50,"cacheRead":200,"cacheWrite":30,"cost":{"input":0.1,"output":0.2,"cacheRead":0.03,"cacheWrite":0.01,"total":0.34}}}}`)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1: %+v", len(events), events)
	}
	e := events[0]
	if e.Tokens.Input != 100 || e.Tokens.Output != 50 || e.Tokens.CacheRead != 200 || e.Tokens.CacheWrite5m != 30 {
		t.Errorf("tokens = %+v, want input=100 output=50 cacheRead=200 cacheWrite5m=30", e.Tokens)
	}
	assertPiEvent(t, e, "m", fptr(0.34))
	if e.TierCost == nil {
		t.Fatal("tierCost = nil, want the record's per-class prices")
	}
	for _, tc := range []struct {
		name string
		got  *float64
		want float64
	}{
		{"input", e.TierCost.Input, 0.1},
		{"output", e.TierCost.Output, 0.2},
		{"cacheRead", e.TierCost.CacheRead, 0.03},
		{"cacheWrite", e.TierCost.CacheWrite, 0.01},
	} {
		if tc.got == nil {
			t.Errorf("tierCost.%s = nil, want %v", tc.name, tc.want)
			continue
		}
		if *tc.got != tc.want {
			t.Errorf("tierCost.%s = %v, want %v", tc.name, *tc.got, tc.want)
		}
	}

	// A legacy record prices only the total: no tokens, no per-class split.
	legacy := parsePi(t,
		`{"type":"message","id":"a2","timestamp":"2026-01-01T00:00:02Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":0.5}}}}`)
	if len(legacy) != 1 {
		t.Fatalf("got %d legacy events, want 1", len(legacy))
	}
	if legacy[0].TierCost != nil {
		t.Errorf("legacy tierCost = %+v, want nil (only total priced)", legacy[0].TierCost)
	}
	if legacy[0].Tokens.Total() != 0 {
		t.Errorf("legacy tokens.total() = %d, want 0", legacy[0].Tokens.Total())
	}
}

// TestPiOversizedNonBilledRecordsDoNotDrop pins the fail-closed loss contract: a
// huge user message is provably free, so it must not taint; a huge non-spawn
// tool result is unknowable (the 8 KiB prefix cannot prove the >4 MiB body has
// no usage), so it fails closed and drops.
func TestPiOversizedNonBilledRecordsDoNotDrop(t *testing.T) {
	pad := strings.Repeat("a", agent.MaxSessionHeader)
	user := `{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"user","content":[{"type":"text","text":"` + pad + `"}]}}`
	result := `{"type":"message","timestamp":"2026-01-01T00:00:01Z","message":{"role":"toolResult","toolName":"bash","content":[{"type":"text","text":"` + pad + `"}]}}`
	good := `{"type":"message","timestamp":"2026-01-01T00:00:02Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":1}}}}`
	parsed, err := PiUsageEvents(bufio.NewReader(strings.NewReader(user + "\n" + result + "\n" + good + "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Dropped != 1 {
		t.Fatalf("dropped = %d, want 1 (non-spawn toolResult fails closed)", parsed.Dropped)
	}
	if len(parsed.Events) != 1 {
		t.Fatalf("events = %d, want the good record", len(parsed.Events))
	}
}

// TestOversizedPiMessageBillable pins the fail-closed classifier for a discarded
// message. Only a readable user message is provably free: the 8 KiB prefix
// cannot prove a >4 MiB record has no usage, so assistant and toolResult (even
// with a visible non-spawn toolName) bill, and an unreadable prefix bills.
func TestOversizedPiMessageBillable(t *testing.T) {
	pad := strings.Repeat("a", agent.MaxSessionPrefix)
	for _, tc := range []struct {
		name   string
		prefix string
		want   bool
	}{
		{
			name:   "toolResult body mentions stats",
			prefix: `{"type":"message","message":{"role":"toolResult","toolName":"bash","content":[{"type":"text","text":"{\"stats\":1}"}]}}`,
			want:   true,
		},
		{
			name:   "toolResult structured details without usage",
			prefix: `{"type":"message","message":{"role":"toolResult","toolName":"bash","details":{"stats":{"cost":0}},"content":[]}}`,
			want:   true,
		},
		{
			name:   "toolResult real usage",
			prefix: `{"type":"message","message":{"role":"toolResult","toolName":"bash","usage":{"cost":{"total":1}}}}`,
			want:   true,
		},
		{name: "toolResult truncated toolName", prefix: `{"type":"message","message":{"role":"toolResult","toolName":"bash`, want: true},
		{
			name:   "spawn toolResult",
			prefix: `{"type":"message","message":{"role":"toolResult","toolName":"spawn","details":{"stats":{"cost":1}}}}`,
			want:   true,
		},
		{
			name:   "assistant usage",
			prefix: `{"type":"message","message":{"role":"assistant","usage":{"cost":{"total":1}}}}`,
			want:   true,
		},
		{
			name:   "no readable role",
			prefix: `{"type":"message","message":{"content":[]}}`,
			want:   true,
		},
		{
			name:   "prefix ends before role",
			prefix: `{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"pad":"` + pad + `"`,
			want:   true,
		},
		{
			name:   "user",
			prefix: `{"type":"message","message":{"role":"user","content":[]}}`,
			want:   false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := oversizedPiMessageBillable([]byte(tc.prefix)); got != tc.want {
				t.Errorf("oversizedPiMessageBillable = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestPiOversizedToolResultTextDoesNotDrop pins the fail-closed loss contract:
// escaped body text mentioning every key word is not billing evidence, but the
// non-spawn oversized toolResult still drops because the 8 KiB prefix cannot
// prove the >4 MiB body has no usage; the good record still prices.
func TestPiOversizedToolResultTextDoesNotDrop(t *testing.T) {
	pad := strings.Repeat(`\"stats\":1,\"usage\":{},\"details\":{`, agent.MaxSessionHeader/16)
	result := `{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"toolResult","toolName":"bash","content":[{"type":"text","text":"` + pad + `"}]}}`
	good := `{"type":"message","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":1}}}}`
	if len(result) <= agent.MaxSessionHeader {
		t.Fatalf("record = %d bytes, want oversized", len(result))
	}
	parsed, err := PiUsageEvents(bufio.NewReader(strings.NewReader(result + "\n" + good + "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Dropped != 1 {
		t.Fatalf("dropped = %d, want 1: non-spawn toolResult fails closed", parsed.Dropped)
	}
	if len(parsed.Events) != 1 {
		t.Fatalf("events = %d, want the good record", len(parsed.Events))
	}
	assertPiEvent(t, parsed.Events[0], "m", fptr(1))
}

// TestPiOversizedToolResultWithoutToolNameIsDropped pins that a tool result
// without a complete non-spawn name bills.
func TestPiOversizedToolResultWithoutToolNameIsDropped(t *testing.T) {
	pad := strings.Repeat("a", agent.MaxSessionHeader)
	result := `{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"toolResult","content":[{"type":"text","text":"` + pad + `"}]}}`
	parsed, err := PiUsageEvents(bufio.NewReader(strings.NewReader(result + "\n")))
	if err != nil || parsed.Dropped != 1 {
		t.Fatalf("dropped = %d, err = %v, want 1", parsed.Dropped, err)
	}
}

// TestPiOversizedToolResultUsageIsDropped pins the fail-closed half: a non-spawn
// tool result whose visible head carries real usage is dropped and counted, so
// the total reads partial instead of silently losing a priced record.
func TestPiOversizedToolResultUsageIsDropped(t *testing.T) {
	pad := strings.Repeat("a", agent.MaxSessionHeader)
	result := `{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"toolResult","toolName":"bash","usage":{"cost":{"total":0.5}},"content":[{"type":"text","text":"` + pad + `"}]}}`
	if len(result) <= agent.MaxSessionHeader {
		t.Fatalf("record = %d bytes, want oversized", len(result))
	}
	parsed, err := PiUsageEvents(bufio.NewReader(strings.NewReader(result + "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Dropped != 1 {
		t.Fatalf("dropped = %d, want 1: real usage must taint the total", parsed.Dropped)
	}
	if len(parsed.Events) != 0 {
		t.Fatalf("events = %d, want none", len(parsed.Events))
	}
}

// TestPiRealAssistantShapePrices pins the real-transcript shape: a realistic Pi assistant message — a
// content block serialized before the usage block, as in real transcripts —
// yields one event priced from the catalog.
func TestPiRealAssistantShapePrices(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","id":"a1","timestamp":"2026-01-01T00:00:05Z","message":{"role":"assistant","model":"m1","content":[{"type":"text","text":"hi"}],"usage":{"input":100000,"output":50000}}}`)
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1: %+v", len(events), events)
	}
	price := testRates(t).priceWith(events[0], nil).total.List
	if !price.Known() || price.Amount == 0 {
		t.Fatalf("price = %+v, want a known positive catalog price", price)
	}
}

// TestPiRealToolResultDetailsBeforeUsagePrices pins the spawn shape: the
// child's details block precedes its usage block, and both describe one child —
// one priced event with the child's own cost.
func TestPiRealToolResultDetailsBeforeUsagePrices(t *testing.T) {
	events := parsePi(t,
		`{"type":"message","id":"a2","timestamp":"2026-01-01T00:00:05Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"spawn","details":{"model":"m-child","stats":{"cost":0.7}},"usage":{"cost":{"total":0.7}}}}`)
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1: %+v", len(events), events)
	}
	assertPiEvent(t, events[0], "m-child", fptr(0.7))
}

// TestPiFailOpenCornersStayClosed pins the recorded fail-open corners — an
// escaped \u0075sage usage key that evades the literal byte scan, a record whose
// corruption precedes its usage, and the turn_batch unknown type with details
// serialized before usage — each taint or bill, never vanish silently.
func TestPiFailOpenCornersStayClosed(t *testing.T) {
	for _, tc := range []struct {
		name        string
		line        string
		wantEvents  int
		wantDropped int
		wantUnsup   string
	}{
		{
			name:       "escaped usage key bills",
			line:       `{"type":"message","id":"a1","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m","\u0075sage":{"cost":{"total":0.5}}}}`,
			wantEvents: 1,
		},
		{
			name:        "corrupted before usage drops",
			line:        `{"type":"message","timestamp":"bad"quote","message":{"role":"assistant","model":"m","usage":{"cost":{"total":1}}}}`,
			wantDropped: 1,
		},
		{
			name:        "turn_batch details before usage drops",
			line:        `{"type":"turn_batch","timestamp":"2026-01-01T00:00:00Z","details":{},"usage":{"input":9000,"output":900,"cost":{"total":4.9}}}`,
			wantDropped: 1,
			wantUnsup:   "turn_batch",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := PiUsageEvents(bufio.NewReader(strings.NewReader(tc.line + "\n")))
			if err != nil {
				t.Fatal(err)
			}
			if len(parsed.Events) != tc.wantEvents {
				t.Errorf("events = %d, want %d", len(parsed.Events), tc.wantEvents)
			}
			if parsed.Dropped != tc.wantDropped {
				t.Errorf("dropped = %d, want %d", parsed.Dropped, tc.wantDropped)
			}
			if tc.wantUnsup != "" && parsed.Unsupported[tc.wantUnsup] != 1 {
				t.Errorf("unsupported[%s] = %d, want 1", tc.wantUnsup, parsed.Unsupported[tc.wantUnsup])
			}
			if tc.wantEvents == 1 && parsed.Events[0].Cost == nil {
				t.Error("a billed event must carry a cost")
			}
		})
	}
}

// TestPiEscapedUsageKeyAlternateSpellingBills pins the escaped-key bypass fix:
// any valid JSON escape that decodes to "usage" (here u\u0073age) must bill,
// not just the single \u0075sage spelling the byte filter knew.
func TestPiEscapedUsageKeyAlternateSpellingBills(t *testing.T) {
	line := `{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","model":"m","u\u0073age":{"cost":{"total":1}}}}`
	events := parsePi(t, line)
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1: %+v", len(events), events)
	}
	assertPiEvent(t, events[0], "m", fptr(1))
}

// TestPiOversizedToolResultUsageAfterPadTaints pins the fail-closed fix for a
// usage block placed AFTER the long field: the 8 KiB prefix cannot see it, so
// the non-spawn toolResult must still drop and taint rather than read free.
func TestPiOversizedToolResultUsageAfterPadTaints(t *testing.T) {
	pad := strings.Repeat("a", agent.MaxSessionHeader)
	result := `{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"toolResult","toolName":"bash","content":[{"type":"text","text":"` + pad + `"}],"usage":{"cost":{"total":1}}}}`
	if len(result) <= agent.MaxSessionHeader {
		t.Fatalf("record = %d bytes, want oversized", len(result))
	}
	parsed, err := PiUsageEvents(bufio.NewReader(strings.NewReader(result + "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Dropped != 1 {
		t.Fatalf("dropped = %d, want 1: usage after the pad must still taint", parsed.Dropped)
	}
	if len(parsed.Events) != 0 {
		t.Fatalf("events = %d, want none", len(parsed.Events))
	}
}
