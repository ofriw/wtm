package usage

import (
	"bufio"
	"errors"
	"strings"
	"testing"
)

// TestUsageLossReportsEveryCause pins that distinct session-read causes are all
// disclosed, not hidden behind the first.
func TestUsageLossReportsEveryCause(t *testing.T) {
	l := newUsageLoss()
	l.fail("claude", errors.New("cause one"))
	l.fail("pi", errors.New("cause two"))
	l.fail("claude", errors.New("cause one")) // identical text collapses
	err := usageLossErr(l.errs, l.dropped, l.unsupported)
	if err == nil {
		t.Fatal("usageLossErr = nil, want both causes")
	}
	s := err.Error()
	if !strings.Contains(s, "cause one") || !strings.Contains(s, "cause two") {
		t.Fatalf("usageLossErr = %q, want both distinct causes", s)
	}
}

// TestClaudeRecordLevelUsageTaints pins that an assistant record routed for
// billing whose payload has no usable message usage taints the total instead of
// vanishing in silence.
func TestClaudeRecordLevelUsageTaints(t *testing.T) {
	line := `{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","requestId":"r1","message":null,"usage":{"input_tokens":1000}}`
	out, err := ClaudeUsageEvents(bufio.NewReader(strings.NewReader(line + "\n")))
	if err != nil {
		t.Fatalf("claudeUsageEvents: %v", err)
	}
	if len(out.Events) != 0 {
		t.Fatalf("events = %d, want 0 for an unusable payload", len(out.Events))
	}
	if out.Dropped != 1 {
		t.Errorf("dropped = %d, want 1 (record-level usage must taint)", out.Dropped)
	}
}

// TestPiMessageRecordLevelUsageBills pins that a message record carrying
// top-level usage (with no message body) still bills, matching the "usage"
// record handling.
func TestPiMessageRecordLevelUsageBills(t *testing.T) {
	line := `{"type":"message","id":"e1","timestamp":"2026-01-01T00:00:00Z","message":null,"usage":{"input":100,"output":50}}`
	out, err := PiUsageEvents(bufio.NewReader(strings.NewReader(line + "\n")))
	if err != nil {
		t.Fatalf("piUsageEvents: %v", err)
	}
	if len(out.Events) != 1 {
		t.Fatalf("events = %d, want 1", len(out.Events))
	}
	e := out.Events[0]
	if e.Tokens.Input != 100 || e.Tokens.Output != 50 {
		t.Errorf("tokens = %d/%d, want 100/50", e.Tokens.Input, e.Tokens.Output)
	}
}

// TestClaudeUsageLineFixtureGuard keeps the para fixture honest: the line shape
// the record-level-usage test relies on must keep parser as assistant-with-usage.
func TestClaudeUsageLineFixtureGuard(t *testing.T) {
	line := `{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","requestId":"r1","message":null,"usage":{"input_tokens":1000}}`
	typ, typOK, hasUsage, malformed := scanRecord([]byte(line))
	if !typOK || typ != "assistant" || !hasUsage || malformed {
		t.Fatalf("scanRecord = %q/%v/%v/%v, want assistant/true/true/false", typ, typOK, hasUsage, malformed)
	}
}
