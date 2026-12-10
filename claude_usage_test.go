package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/testutil"
)

// claude_usage_test.go — the Claude parser contract: every assistant record
// becomes a candidate event tagged with its turn identity, cache classes stay
// apart, the synthetic model is skipped, an omitted cache-write lifetime is
// kept as unclassified so pricing can report it unknown, and the worktree-level
// dedupe keeps the largest record of a turn across session files. One record is
// space-separated so a re-serialized transcript still bills.

const claudeFixture = `{"type":"queue-operation","operation":"dequeue","cwd":null}
{"type": "assistant", "timestamp": "2026-01-01T00:00:01Z", "requestId": "r1", "message": {"id": "x", "model": "claude-opus-4-6", "usage": {"input_tokens": 3, "output_tokens": 1, "cache_read_input_tokens": 10, "cache_creation_input_tokens": 20, "cache_creation": {"ephemeral_5m_input_tokens": 20, "ephemeral_1h_input_tokens": 0}, "service_tier": "standard"}}}
{"type":"assistant","timestamp":"2026-01-01T00:00:02Z","requestId":"r1","message":{"id":"x","model":"claude-opus-4-6","usage":{"input_tokens":3,"output_tokens":400,"cache_read_input_tokens":10,"cache_creation_input_tokens":20,"cache_creation":{"ephemeral_5m_input_tokens":20,"ephemeral_1h_input_tokens":0},"service_tier":"standard","server_tool_use":{"web_search_requests":2}}}}
{"type":"assistant","timestamp":"2026-01-01T00:00:03Z","requestId":"r2","message":{"id":"y","model":"claude-opus-4-6","usage":{"input_tokens":1,"output_tokens":2,"cache_creation_input_tokens":50,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"service_tier":"standard"}}}
{"type":"assistant","timestamp":"2026-01-01T00:00:04Z","requestId":"r3","message":{"id":"z","model":"<synthetic>","usage":{"input_tokens":0,"output_tokens":0}}}
{"type":"user","timestamp":"2026-01-01T00:00:05Z","message":{"role":"user"}}
`

func parseClaudeFixture(t *testing.T) []agent.UsageEvent {
	t.Helper()
	parsed, err := claudeUsageEvents(bufio.NewReader(strings.NewReader(claudeFixture)))
	if err != nil {
		t.Fatalf("claudeUsageEvents: %v", err)
	}
	return parsed.Events
}

// keptBilled returns the events a billed mask marks, so a test can inspect the
// dedupe outcome the way folding does.
func keptBilled(events []agent.UsageEvent, billed []bool) []agent.UsageEvent {
	var out []agent.UsageEvent
	for i, e := range events {
		if billed[i] {
			out = append(out, e)
		}
	}
	return out
}

// dedupeOne runs the worktree-level dedupe the way buildUsageForTest does and returns
// the surviving billed events, so the tests pin the dedupe contract, not its
// plumbing.
func dedupeOne(sessions ...[]agent.UsageEvent) []agent.UsageEvent {
	billed := dedupeKeyedEvents(sessions, nil)
	var out []agent.UsageEvent
	for i, s := range sessions {
		out = append(out, keptBilled(s, billed[i])...)
	}
	return out
}

func TestClaudeUsageDedupePrefersLargest(t *testing.T) {
	raw := parseClaudeFixture(t)
	// The two streaming records for turn x both reach the dedupe; the parser
	// itself no longer collapses them.
	if len(raw) != 3 {
		t.Fatalf("got %d candidate events, want 3 (synthetic skipped): %+v", len(raw), raw)
	}
	events := dedupeOne(raw)
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2 (turn deduped): %+v", len(events), events)
	}
	// The two records for turn x collapse to the one with output 400 and the
	// web-search count.
	first := events[0]
	if first.Tokens.Output != 400 {
		t.Errorf("output = %d, want 400 (largest stream wins)", first.Tokens.Output)
	}
	if first.Tokens.CacheWrite5m != 20 || first.Tokens.CacheWrite1h != 0 {
		t.Errorf("cache classes = %+v, want 5m=20 1h=0", first.Tokens)
	}
	if first.WebSearch != 2 {
		t.Errorf("webSearch = %d, want 2", first.WebSearch)
	}
	if first.Tier != "standard" {
		t.Errorf("tier = %q, want standard", first.Tier)
	}
}

// TestClaudeUsageDedupeAcrossSessions pins the invariant that survives a
// resume or fork: the same billed turn repeated in a second session file
// prices once, and the most complete record wins regardless of which file
// holds it.
func TestClaudeUsageDedupeAcrossSessions(t *testing.T) {
	event := func(id string, output int64) agent.UsageEvent {
		return agent.UsageEvent{At: at(0), Key: id + ":r1", Model: "m", Tokens: core.PromptTokens{Output: output}}
	}
	sessions := [][]agent.UsageEvent{
		{event("m1", 100), event("m2", 10)},
		{event("m1", 400)},
	}
	billed := dedupeKeyedEvents(sessions, nil)
	a, b := keptBilled(sessions[0], billed[0]), keptBilled(sessions[1], billed[1])
	if len(a) != 1 {
		t.Fatalf("session a kept %d events, want 1 (m2 only): %+v", len(a), a)
	}
	if a[0].Key != "m2:r1" {
		t.Errorf("session a kept %q, want m2 only", a[0].Key)
	}
	if len(b) != 1 || b[0].Tokens.Output != 400 {
		t.Errorf("session b = %+v, want the largest m1 record alone", b)
	}
}

// TestClaudeDedupeWebSearchBreaksTokenTie pins that two streaming records of one
// turn that tie on tokens must keep the larger web-search count, whose catalog
// price is real money.
func TestClaudeDedupeWebSearchBreaksTokenTie(t *testing.T) {
	mk := func(web int64) agent.UsageEvent {
		return agent.UsageEvent{At: at(0), Key: "m1:r1", Model: "m", Tokens: core.PromptTokens{Output: 10}, WebSearch: web}
	}
	sessions := [][]agent.UsageEvent{{mk(1)}, {mk(3)}}
	billed := dedupeKeyedEvents(sessions, nil)
	kept := keptBilled(sessions[0], billed[0])
	kept = append(kept, keptBilled(sessions[1], billed[1])...)
	if len(kept) != 1 || kept[0].WebSearch != 3 {
		t.Fatalf("kept = %+v, want the webSearch=3 record alone", kept)
	}
}

// TestClaudeCorruptWebSearchDuplicateLosesToValidSibling pins that a corrupt
// web-search count must not win the token tie and taint the turn as unknown; the
// valid sibling keeps the slot and its catalog-priced web search.
func TestClaudeCorruptWebSearchDuplicateLosesToValidSibling(t *testing.T) {
	line := func(web int64) string {
		return fmt.Sprintf(`{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","requestId":"r1","message":{"id":"m1","model":"m","usage":{"input_tokens":10,"server_tool_use":{"web_search_requests":%d}}}}`, web)
	}
	parsed, err := claudeUsageEvents(bufio.NewReader(strings.NewReader(line(1e13) + "\n" + line(1) + "\n")))
	if err != nil {
		t.Fatal(err)
	}
	kept := dedupeOne(parsed.Events)
	if len(kept) != 1 || kept[0].WebSearch != 1 {
		t.Fatalf("kept = %+v, want the webSearch=1 record alone", kept)
	}
}

// TestClaudeKeylessRecordsSurviveDedupe pins that an assistant record with
// neither a message id nor a request id gets an empty key, so unrelated id-less
// records both bill instead of collapsing to one winner.
func TestClaudeKeylessRecordsSurviveDedupe(t *testing.T) {
	line := `{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","message":{"model":"m","usage":{"input_tokens":1}}}`
	parsed, err := claudeUsageEvents(bufio.NewReader(strings.NewReader(line + "\n" + line + "\n")))
	if err != nil {
		t.Fatal(err)
	}
	events := parsed.Events
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2", len(events))
	}
	for i, e := range events {
		if e.Key != "" {
			t.Errorf("events[%d].key = %q, want empty", i, e.Key)
		}
	}
	if kept := dedupeOne(events); len(kept) != 2 {
		t.Fatalf("id-less records deduped to %d, want 2", len(kept))
	}
}

// failReader ends a stream with err after the wrapped reader is exhausted.
type failReader struct{ err error }

func (f failReader) Read([]byte) (int, error) { return 0, f.err }

// TestClaudeUsageReadErrorKeepsCompletedRecords pins the record-level loss
// contract: an interrupted read (io.ErrUnexpectedEOF) keeps the completed
// records and the caller taints only the tail, so a partial session never reads
// as complete but the readable cost survives.
func TestClaudeUsageReadErrorKeepsCompletedRecords(t *testing.T) {
	first := `{"type":"assistant","timestamp":"2026-01-01T00:00:02Z","requestId":"r2","message":{"id":"b","model":"m","usage":{"input_tokens":2}}}`
	r := bufio.NewReader(io.MultiReader(
		strings.NewReader(first+"\n"),
		failReader{err: io.ErrUnexpectedEOF},
	))
	parsed, err := claudeUsageEvents(r)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v, want io.ErrUnexpectedEOF", err)
	}
	if len(parsed.Events) != 1 {
		t.Fatalf("completed record lost: got %+v", parsed)
	}
}

// TestClaudeUsageTruncatedFinalRecordKeepsCompleted pins the tail-loss contract
// for Claude: a record cut before its newline keeps the completed records; only
// the cut tail is lost, so the caller taints the total partial.
func TestClaudeUsageTruncatedFinalRecordKeepsCompleted(t *testing.T) {
	good := `{"type":"assistant","timestamp":"2026-01-01T00:00:01Z","requestId":"r1","message":{"id":"a","model":"m","usage":{"input_tokens":2}}}`
	cut := `{"type":"assistant","timestamp":"2026-01-01T00:00:02Z","requestId":"r2","message":{"id":"b","model":"m","content":[{"type":"text","text":"hel`
	parsed, err := claudeUsageEvents(bufio.NewReader(strings.NewReader(good + "\n" + cut)))
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v, want io.ErrUnexpectedEOF", err)
	}
	if len(parsed.Events) != 1 {
		t.Fatalf("completed record lost: got %+v", parsed)
	}
}

func TestClaudeUsageUnclassifiedCacheWrite(t *testing.T) {
	events := dedupeOne(parseClaudeFixture(t))
	second := events[1]
	if second.Tokens.UnclassifiedCacheWrite != 50 {
		t.Fatalf("unclassifiedCacheWrite = %d, want 50", second.Tokens.UnclassifiedCacheWrite)
	}
}

func TestClaudeUsageSkipsUntimestamped(t *testing.T) {
	parsed, err := claudeUsageEvents(bufio.NewReader(strings.NewReader(
		`{"type":"assistant","message":{"id":"x","model":"m","usage":{"input_tokens":1}}}` + "\n",
	)))
	if err != nil {
		t.Fatal(err)
	}
	events, dropped := parsed.Events, parsed.Dropped
	if len(events) != 0 {
		t.Fatalf("untimestamped record produced %d events, want 0", len(events))
	}
	if dropped != 1 {
		t.Errorf("dropped = %d, want 1: an untimestamped billed record must be disclosed", dropped)
	}
}

// TestClaudeUsageOversizedRecordIsDropped pins the bounded-memory loss
// contract: an oversized billed record with a nested type is counted once, and
// the next good record still prices.
func TestClaudeUsageOversizedRecordIsDropped(t *testing.T) {
	big := `{"data":{"type":"progress"},"type":"assistant","timestamp":"2026-01-01T00:00:00Z","message":{"id":"big","model":"m","usage":{"input_tokens":999999},"pad":"` + strings.Repeat("a", agent.MaxSessionHeader) + `"}}`
	good := `{"type":"assistant","timestamp":"2026-01-01T00:00:01Z","requestId":"good","message":{"id":"good","model":"m","usage":{"input_tokens":100,"output_tokens":10}}}`
	parsed, err := claudeUsageEvents(bufio.NewReader(strings.NewReader(big + "\n" + good + "\n")))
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
	if events[0].Tokens.Input != 100 || events[0].Tokens.Output != 10 {
		t.Errorf("good record tokens = %+v, want input=100 output=10", events[0].Tokens)
	}
}

// TestClaudeUsageSkipsNonAssistant pins the type filter: only an assistant
// record carries billed usage, so a user record with a usage object makes no
// event; the unexpected usage fails closed and taints the total instead.
func TestClaudeUsageSkipsNonAssistant(t *testing.T) {
	parsed, err := claudeUsageEvents(bufio.NewReader(strings.NewReader(
		`{"type":"user","timestamp":"2026-01-01T00:00:00Z","message":{"id":"x","model":"m","usage":{"input_tokens":1}}}` + "\n",
	)))
	if err != nil {
		t.Fatal(err)
	}
	events, dropped := parsed.Events, parsed.Dropped
	if len(events) != 0 {
		t.Fatalf("non-assistant record produced %d events, want 0", len(events))
	}
	if dropped != 1 {
		t.Errorf("dropped = %d, want 1: a usage-bearing non-assistant record must taint", dropped)
	}
}

// TestClaudeUsageSkipsCorruptLines pins corrupt-JSONL resilience: 'not json'
// and truncated lines interleaved between good records are skipped, and the
// good turn (deduped to its largest stream) survives intact.
func TestClaudeUsageSkipsCorruptLines(t *testing.T) {
	good := strings.Split(strings.TrimRight(claudeFixture, "\n"), "\n")
	truncated := `{"type":"assistant","timestamp":"2026-01-01T00:00:02Z","requestId":"r1","message":{"id":"x","model":"m","usage":{"input_tokens":`
	mixed := []string{
		good[0],
		"not json",
		good[1],
		truncated,
		good[2],
		"also not json",
		good[3], good[4],
		`{"type":"assistant","timestamp":"2026-01-01T00:00:0`,
	}
	parsed, err := claudeUsageEvents(bufio.NewReader(strings.NewReader(strings.Join(mixed, "\n") + "\n")))
	if err != nil {
		t.Fatal(err)
	}
	events, dropped := parsed.Events, parsed.Dropped
	if len(events) != 3 {
		t.Fatalf("got %d candidate events, want 3: %+v", len(events), events)
	}
	if dropped != 1 {
		t.Errorf("dropped = %d, want 1: only the truncated usage line is unreadable", dropped)
	}
	deduped := dedupeOne(events)
	first := deduped[0]
	if first.Tokens.Output != 400 || first.WebSearch != 2 || first.Tier != "standard" {
		t.Errorf("good turn corrupted: %+v, want output=400 webSearch=2 tier=standard", first)
	}
	if second := deduped[1]; second.Tokens.UnclassifiedCacheWrite != 50 {
		t.Errorf("unclassifiedCacheWrite = %d, want 50", second.Tokens.UnclassifiedCacheWrite)
	}
}

// TestClaudeActivityCausalTurns pins the Claude turn state: a human prompt, a
// tool_use, its tool_result, and an end_turn stay one turn; a later prompt is a
// new turn, so the idle between them is excluded.
func TestClaudeActivityCausalTurns(t *testing.T) {
	lines := []string{
		`{"type":"user","timestamp":"2026-01-01T00:00:00Z","message":{"role":"user","content":"hi"}}`,
		`{"type":"assistant","timestamp":"2026-01-01T00:00:01Z","requestId":"r1","message":{"id":"m1","model":"claude","stop_reason":"tool_use","content":[],"usage":{"input_tokens":1}}}`,
		`{"type":"user","isMeta":true,"timestamp":"2026-01-01T00:00:30Z","message":{"role":"user","content":"meta"}}`,
		`{"type":"user","timestamp":"2026-01-01T00:01:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`,
		`{"type":"assistant","timestamp":"2026-01-01T00:01:05Z","requestId":"r2","message":{"id":"m2","model":"claude","stop_reason":"end_turn","content":[],"usage":{"output_tokens":1}}}`,
		`{"type":"user","timestamp":"2026-01-01T02:00:00Z","message":{"role":"user","content":"again"}}`,
		`{"type":"assistant","timestamp":"2026-01-01T02:00:05Z","requestId":"r3","message":{"id":"m3","model":"claude","stop_reason":"end_turn","content":[],"usage":{"output_tokens":1}}}`,
	}
	parsed, err := claudeUsageEvents(bufio.NewReader(strings.NewReader(strings.Join(lines, "\n") + "\n")))
	if err != nil {
		t.Fatal(err)
	}
	blocks := sessionBlocks(parsed.Activity)
	if got := core.UnionDuration(blocks); got != 70*time.Second {
		t.Fatalf("active = %v, want 70s", got)
	}
	if len(blocks) != 2 {
		t.Fatalf("blocks = %v, want two turns", blocks)
	}
}

// TestClaudeOversizedNonBilledRecordsDoNotDrop pins the precise-loss fix: a
// huge progress or user record cannot bill, even with a nested assistant type.
func TestClaudeOversizedNonBilledRecordsDoNotDrop(t *testing.T) {
	pad := strings.Repeat("a", agent.MaxSessionHeader)
	progress := `{"data":{"type":"assistant"},"type":"progress","timestamp":"2026-01-01T00:00:00Z","pad":"` + pad + `"}`
	user := `{"type":"user","timestamp":"2026-01-01T00:00:01Z","message":{"role":"user","content":"` + pad + `"}}`
	good := `{"type":"assistant","timestamp":"2026-01-01T00:00:02Z","requestId":"r1","message":{"id":"m1","model":"m","usage":{"input_tokens":1}}}`
	parsed, err := claudeUsageEvents(bufio.NewReader(strings.NewReader(progress + "\n" + user + "\n" + good + "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Dropped != 0 {
		t.Fatalf("dropped = %d, want 0 for non-billed oversized records", parsed.Dropped)
	}
	if len(parsed.Events) != 1 {
		t.Fatalf("events = %d, want the good record", len(parsed.Events))
	}
}

// claudeSiblingRates prices every class at a distinct, readable figure, so a
// test can tell which classes a rejected one took down with it.
const claudeSiblingRates = `{"m":{"input_cost_per_token":0.01,"output_cost_per_token":0.02,` +
	`"cache_read_input_token_cost":0.003,"cache_creation_input_token_cost":0.03}}`

// claudeCatalogStatus prices one Claude turn through the real CLI against a
// test-written catalog, returning the model row and the run's stderr.
func claudeCatalogStatus(t *testing.T, rates, usage string) (map[string]any, string) {
	t.Helper()
	env := sandbox(t)
	pinClock(t)
	path := filepath.Join(env.Home, "rates.json")
	testutil.WriteFile(t, path, rates, 0o644)
	repo := nativeRepo(t)
	seedClaudeModelSession(t, repo, "turn", "m", usage)
	stdout, stderr, rc := runWTM(t, repo, []string{ratesEnv + "=" + path}, "status", "--json")
	if rc != 0 {
		t.Fatalf("status exit %d: %s", rc, stderr)
	}
	return statusModel(t, statusRows(t, stdout)[0], agent.ClaudeAgent.Name, "m"), stderr
}

// TestClaudeUnreadableFigureKeepsSiblings pins the unreadable-figure scoping for Claude: a count this
// build cannot read voids only its own class. The turn stays billed, its
// readable counts keep their exact prices, and one warning names the field.
func TestClaudeUnreadableFigureKeepsSiblings(t *testing.T) {
	for _, tc := range []struct {
		name, usage, cause string
		input              any
	}{
		{"int-overflow", `{"input_tokens":9223372036854775808,"output_tokens":7,"cache_read_input_tokens":100}`, "token input: unreadable", nil},
		{"int-fraction", `{"input_tokens":1.5,"output_tokens":7,"cache_read_input_tokens":100}`, "token input: unreadable", nil},
		{"search-fraction", `{"input_tokens":100,"output_tokens":7,"server_tool_use":{"web_search_requests":1.5}}`, "webSearch: unreadable", float64(100)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model, stderr := claudeCatalogStatus(t, claudeSiblingRates, tc.usage)
			if n := strings.Count(stderr, tc.cause); n != 1 {
				t.Errorf("warnings for %q = %d, want 1:\n%s", tc.cause, n, stderr)
			}
			// A rejected figure leaves its cost unknown: an exact total built
			// without that class would read as the real invoice.
			if model["cost"] != nil {
				t.Errorf("model cost = %v, want null", model["cost"])
			}
			if got := statusTier(t, model, "input")["tokens"]; got != tc.input {
				t.Errorf("input tier tokens = %v, want %v", got, tc.input)
			}
			if out := statusTier(t, model, "output"); out["tokens"] != float64(7) || out["cost"] != 0.14 {
				t.Errorf("output tier = %+v, want the readable 7 tokens at 0.14", out)
			}
		})
	}
}

// TestClaudeCacheWriteSplitContradiction pins that a lifetime breakdown that
// outruns the record's own flat cache_creation total contradicts it, so no
// write figure of that record is trusted: the tier reads unknown, the cause
// warns once, and the total never reads exact. A breakdown with no stated total
// states no contradiction, so it keeps pricing exactly.
func TestClaudeCacheWriteSplitContradiction(t *testing.T) {
	for _, tc := range []struct {
		name, usage string
		warns       bool
		tokens      any
		write, cost any
	}{
		{
			name:   "contradiction",
			usage:  `{"input_tokens":100,"output_tokens":10,"cache_creation_input_tokens":500,"cache_creation":{"ephemeral_5m_input_tokens":700,"ephemeral_1h_input_tokens":0}}`,
			warns:  true,
			tokens: nil,
			write:  nil,
			cost:   nil,
		},
		{
			name:   "absent-total",
			usage:  `{"input_tokens":100,"output_tokens":10,"cache_creation":{"ephemeral_5m_input_tokens":700,"ephemeral_1h_input_tokens":0}}`,
			tokens: float64(700),
			write:  21.0,
			cost:   22.2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := 0
			if tc.warns {
				want = 1
			}
			model, stderr := claudeCatalogStatus(t, claudeSiblingRates, tc.usage)
			if n := strings.Count(stderr, "cache write split"); n != want {
				t.Errorf("contradiction warnings = %d, want %d:\n%s", n, want, stderr)
			}
			if got := statusTier(t, model, "cacheWrite"); got["tokens"] != tc.tokens || got["cost"] != tc.write {
				t.Errorf("cacheWrite tier = %+v, want tokens %v cost %v", got, tc.tokens, tc.write)
			}
			if model["cost"] != tc.cost {
				t.Errorf("model cost = %v, want %v", model["cost"], tc.cost)
			}
			// The classes the contradiction does not touch keep their exact price.
			if in := statusTier(t, model, "input"); in["cost"] != float64(1) {
				t.Errorf("input tier = %+v, want the valid sibling to keep its 1", in)
			}
		})
	}
}

// TestClaudeRealAssistantShapePrices pins the real-transcript shape: a realistic Claude assistant
// record — content blocks serialized before the usage block, as in real
// transcripts — yields one event priced from the catalog, not a silent loss.
func TestClaudeRealAssistantShapePrices(t *testing.T) {
	line := `{"type":"assistant","timestamp":"2026-01-01T00:00:01Z","requestId":"r1","message":{"id":"x","model":"claude-opus-4-6","content":[{"type":"text","text":"working on it"}],"usage":{"input_tokens":1000,"output_tokens":500}}}`
	parsed, err := claudeUsageEvents(bufio.NewReader(strings.NewReader(line + "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Events) != 1 {
		t.Fatalf("events = %d, want 1: %+v", len(parsed.Events), parsed.Events)
	}
	assertCost(t, testRates(t).priceWith(parsed.Events[0], nil), 0.0175, true)
}
