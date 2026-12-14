package usage

import (
	"bufio"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/fs"
	"wtm/internal/testutil"
)

// usage_activity_test.go — the causal ACTIVE contract: turns, not gaps. A
// transcript gap is either work (tool execution) or idle (between turns); only
// turn boundaries can tell them apart.

func atMin(base time.Time, minutes int) time.Time {
	return base.Add(time.Duration(minutes) * time.Minute)
}

// sessionBlocks is the span-only view of a session's causal turns, used by
// activity tests that need no model attribution.
func sessionBlocks(events []agent.ActivityEvent) []core.Span { return turnSpans(buildTurns(events)) }

func TestSessionBlocksExcludeIdleBetweenTurns(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	blocks := sessionBlocks([]agent.ActivityEvent{
		{At: base, Kind: agent.ActivityHuman},
		{At: atMin(base, 1), Kind: agent.ActivityWork},
		{At: atMin(base, 2), Kind: agent.ActivityEnd},
		{At: atMin(base, 120), Kind: agent.ActivityHuman},
		{At: atMin(base, 125), Kind: agent.ActivityEnd},
	})
	want := 2*time.Minute + 5*time.Minute
	if got := core.UnionDuration(blocks); got != want {
		t.Fatalf("active = %v, want %v", got, want)
	}
}

func TestSessionBlocksMissingEndClosesAtLastWork(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	blocks := sessionBlocks([]agent.ActivityEvent{
		{At: base, Kind: agent.ActivityHuman},
		{At: atMin(base, 10), Kind: agent.ActivityWork},
		{At: atMin(base, 120), Kind: agent.ActivityHuman},
	})
	if got := core.UnionDuration(blocks); got != 10*time.Minute {
		t.Fatalf("active = %v, want 10m: a missing end_turn must not count idle", got)
	}
}

func TestSessionBlocksCountLongToolRun(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	blocks := sessionBlocks([]agent.ActivityEvent{
		{At: base, Kind: agent.ActivityHuman},
		{At: atMin(base, 1), Kind: agent.ActivityWork},
		{At: atMin(base, 60), Kind: agent.ActivityWork},
		{At: atMin(base, 65), Kind: agent.ActivityEnd},
	})
	if got := core.UnionDuration(blocks); got != 65*time.Minute {
		t.Fatalf("active = %v, want 65m: tool execution is work", got)
	}
}

func TestClipSpansKeepsOnlyTurnTime(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	raw := []core.Span{{Start: atMin(base, 1), End: atMin(base, 120)}}
	blocks := []core.Span{{Start: base, End: atMin(base, 5)}, {Start: atMin(base, 100), End: atMin(base, 105)}}
	clipped := clipSpans(raw, blocks)
	if got := core.UnionDuration(clipped); got != 9*time.Minute {
		t.Fatalf("clipped = %v, want 9m", got)
	}
}

// TestPiActivityCausalTurns pins the parser-to-ACTIVE path: a human prompt and
// an assistant turn stay active through a tool run, the next turn starts two
// hours later, and the two-hour idle is excluded.
func TestPiActivityCausalTurns(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	lines := []string{
		`{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"user","content":[{"type":"text","text":"hi"}]}}`,
		`{"type":"message","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m","stopReason":"toolUse","content":[{"type":"toolCall","id":"c1","name":"bash"}],"usage":{"cost":{"total":1}}}}`,
		`{"type":"message","timestamp":"2026-01-01T00:01:00Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"bash","content":[{"type":"text","text":"ok"}]}}`,
		`{"type":"message","timestamp":"2026-01-01T00:01:05Z","message":{"role":"assistant","model":"m","stopReason":"stop","content":[{"type":"text","text":"done"}],"usage":{"cost":{"total":1}}}}`,
		`{"type":"message","timestamp":"2026-01-01T02:00:00Z","message":{"role":"user","content":[{"type":"text","text":"again"}]}}`,
		`{"type":"message","timestamp":"2026-01-01T02:00:05Z","message":{"role":"assistant","model":"m","stopReason":"stop","usage":{"cost":{"total":1}}}}`,
	}
	parsed, err := PiUsageEvents(bufio.NewReader(strings.NewReader(strings.Join(lines, "\n") + "\n")))
	if err != nil {
		t.Fatal(err)
	}
	blocks := sessionBlocks(parsed.Activity)
	if got := core.UnionDuration(blocks); got != 70*time.Second {
		t.Fatalf("parsed active = %v, want 70s", got)
	}
	if len(blocks) != 2 {
		t.Fatalf("blocks = %v, want two turns", blocks)
	}
	if !blocks[0].Start.Equal(base) || !blocks[1].Start.Equal(atMin(base, 120)) {
		t.Fatalf("turn boundaries = %v, want %v and %v", blocks, base, atMin(base, 120))
	}
}

// TestBuildUsageActiveUsesCausalTurns proves the fold consumes parser activity,
// not a first-to-last usage span.
func TestBuildUsageActiveUsesCausalTurns(t *testing.T) {
	dir := t.TempDir()
	session := filepath.Join(dir, "s.jsonl")
	body := strings.Join([]string{
		`{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"user","content":"hi"}}`,
		`{"type":"message","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m","stopReason":"toolUse","usage":{"cost":{"total":1}},"content":[{"type":"toolCall","id":"c1","name":"bash"}]}}`,
		`{"type":"message","timestamp":"2026-01-01T00:01:00Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"bash","content":"ok"}}`,
		`{"type":"message","timestamp":"2026-01-01T00:01:05Z","message":{"role":"assistant","model":"m","stopReason":"stop","usage":{"cost":{"total":1}}}}`,
		`{"type":"message","timestamp":"2026-01-01T02:00:00Z","message":{"role":"user","content":"again"}}`,
		`{"type":"message","timestamp":"2026-01-01T02:00:05Z","message":{"role":"assistant","model":"m","stopReason":"stop","usage":{"cost":{"total":1}}}}`,
	}, "\n") + "\n"
	testutil.WriteFile(t, session, body, 0o644)
	u, err := buildUsageForTest(dir, agent.SessionIndex{fs.Canonical(dir): {{Path: session, Harness: agent.PiAgent.Name}}}, nil, Subscriptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Active(); got != 70*time.Second {
		t.Fatalf("active = %v, want 70s", got)
	}
}

// TestPiActivityAcceptsSpacedMessageKey pins the encoder-independence of the
// cheap prefilter: the colon is not part of the key, so "message" : must still
// reach the activity decoder. Under-matching drops billable time silently.
func TestPiActivityAcceptsSpacedMessageKey(t *testing.T) {
	lines := []string{
		`{"type":"message","timestamp":"2026-01-01T00:00:00Z","message" : {"role":"user","content":[{"type":"text","text":"hi"}]}}`,
		`{"type":"message","timestamp":"2026-01-01T00:01:00Z","message":{"role":"assistant","model":"m","stopReason":"stop","usage":{"cost":{"total":1}}}}`,
	}
	parsed, err := PiUsageEvents(bufio.NewReader(strings.NewReader(strings.Join(lines, "\n") + "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if got := core.UnionDuration(sessionBlocks(parsed.Activity)); got != time.Minute {
		t.Fatalf("active = %v, want 1m", got)
	}
}

// TestPiActivityIgnoresMessageTextOutsideTheKey pins the other side of the
// prefilter: a non-message record whose value happens to spell message must not
// create a turn. The decoder's top-level type check owns that decision.
func TestPiActivityIgnoresMessageTextOutsideTheKey(t *testing.T) {
	line := `{"type":"session","timestamp":"2026-01-01T00:00:00Z","note":"message"}`
	parsed, err := PiUsageEvents(bufio.NewReader(strings.NewReader(line + "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Activity) != 0 {
		t.Fatalf("activity = %v, want none", parsed.Activity)
	}
}

// TestClampSpansBoundsFutureTurns pins the clamp boundary: a straddling turn
// ends at the report clock, and a wholly future turn is dropped.
func TestClampSpansBoundsFutureTurns(t *testing.T) {
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	straddling := clampSpans(sessionBlocks([]agent.ActivityEvent{
		{At: now.Add(-10 * time.Minute), Kind: agent.ActivityHuman},
		{At: now.Add(10 * time.Minute), Kind: agent.ActivityEnd},
	}), now)
	if got := core.UnionDuration(straddling); got != 10*time.Minute {
		t.Fatalf("straddling active = %v, want 10m", got)
	}
	future := clampSpans(sessionBlocks([]agent.ActivityEvent{
		{At: now.Add(time.Minute), Kind: agent.ActivityHuman},
		{At: now.Add(2 * time.Minute), Kind: agent.ActivityEnd},
	}), now)
	if len(future) != 0 {
		t.Fatalf("future spans = %v, want none", future)
	}
}

// TestAttributeTurnsClampsClippedModelSpans pins the clipped-span clamp at the fold boundary: a
// model span stamped after the report instant must never let a model row exceed
// the harness total in the same run. It drives addBilledSession, the real fold
// entry, instead of re-enacting its composition.
func TestAttributeTurnsClampsClippedModelSpans(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 10, 0, 0, time.UTC)
	var u core.WorktreeUsage
	AddBilledSession(&u, "pi",
		[]agent.UsageEvent{{At: now.Add(-5 * time.Minute), End: now.Add(15 * time.Minute), Model: "m"}},
		[]agent.ActivityEvent{
			{At: now.Add(-10 * time.Minute), Kind: agent.ActivityHuman},
			{At: now.Add(-5 * time.Minute), Kind: agent.ActivityWork},
			{At: now.Add(20 * time.Minute), Kind: agent.ActivityEnd},
		},
		nil, func(agent.UsageEvent) PricedEvent { return unpriced() }, now)
	h := u.Harnesses["pi"]
	// The clipped span runs to now+15m, so pre-fix it stayed unclamped at 20m
	// and a model row could claim more time than the worktree total. The fix
	// clamps it to the report clock: 5m of real usage before now.
	if got := h.Model("m").Active(); got != 5*time.Minute {
		t.Fatalf("model active = %v, want 5m (clipped span clamped to the report clock)", got)
	}
	if h.Active() < h.Model("m").Active() {
		t.Fatalf("model active %v exceeds harness active %v", h.Model("m").Active(), h.Active())
	}
}

// TestTurnOpeningsCreditTheAnswerer pins the attribution contract: a turn's
// opening belongs to the model of its assistant answer, never to a warmup or
// summary usage record; the boundary record stays with the turn it closed; and
// clipped model time is never re-attributed.
func TestTurnOpeningsCreditTheAnswerer(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	sec := func(n int) time.Time { return base.Add(time.Duration(n) * time.Second) }
	warmup := []agent.UsageEvent{{At: sec(5), Model: "warmup"}}
	child := []agent.UsageEvent{{At: sec(5), End: sec(60), Model: "child"}, {At: sec(65), Model: "parent"}}
	cases := []struct {
		name    string
		turns   []turn
		events  []agent.UsageEvent
		covered []core.Span
		want    map[string][]core.Span
	}{
		{
			name:   "warmup is not an answer",
			turns:  []turn{{Span: core.Span{Start: sec(0), End: sec(30)}, answer: "answer", answerAt: sec(30)}},
			events: warmup,
			want:   map[string][]core.Span{"answer": {{Start: sec(0), End: sec(30)}}},
		},
		{
			name:   "opening stops at the answer's first record",
			turns:  []turn{{Span: core.Span{Start: sec(0), End: sec(65)}, answer: "parent", answerAt: sec(5)}},
			events: child,
			want:   map[string][]core.Span{"parent": {{Start: sec(0), End: sec(5)}}},
		},
		{
			name:    "covered opening is not re-attributed",
			turns:   []turn{{Span: core.Span{Start: sec(0), End: sec(65)}, answer: "parent", answerAt: sec(5)}},
			events:  child,
			covered: []core.Span{{Start: sec(2), End: sec(4)}},
			want:    map[string][]core.Span{"parent": {{Start: sec(0), End: sec(2)}, {Start: sec(4), End: sec(5)}}},
		},
		{
			name:   "boundary record stays with the turn it closed",
			turns:  []turn{{Span: core.Span{Start: sec(0), End: sec(3)}, answer: "a", answerAt: sec(3)}, {Span: core.Span{Start: sec(3), End: sec(10)}, answer: "b", answerAt: sec(10)}},
			events: []agent.UsageEvent{{At: sec(3), Model: "a"}, {At: sec(10), Model: "b"}},
			want:   map[string][]core.Span{"a": {{Start: sec(0), End: sec(3)}}, "b": {{Start: sec(3), End: sec(10)}}},
		},
		{
			name:  "no assistant answer falls back to a point event",
			turns: []turn{{Span: core.Span{Start: sec(0), End: sec(60)}, answerAt: sec(0)}},
			events: []agent.UsageEvent{
				{At: sec(0), Model: "boundary"},
				{At: sec(30), Model: "late"},
				{At: sec(10), Model: "early"},
			},
			want: map[string][]core.Span{"early": {{Start: sec(0), End: sec(10)}}},
		},
	}
	for _, c := range cases {
		got := turnOpenings(c.turns, c.events, c.covered)
		if len(got) != len(c.want) {
			t.Errorf("%s: openings = %v, want %v", c.name, got, c.want)
			continue
		}
		for name, want := range c.want {
			if !slices.Equal(got[name], want) {
				t.Errorf("%s: %s opening = %v, want %v", c.name, name, got[name], want)
			}
		}
	}
}
