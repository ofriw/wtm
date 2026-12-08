package agent

import (
	"time"

	"wtm/internal/core"
)

// parse.go — the session-parse contract: one session file's parsed facts and
// the record vocabulary the harness parsers produce.

// SessionParse is one session file's parsed facts. Events price the session;
// Activity reconstructs its turns; Dropped counts records that could have
// carried billed usage; Unsupported names the record types that dropped because
// a readable type carried usage at a billing location, so the disclosure can
// call them out.
type SessionParse struct {
	Events      []UsageEvent
	Activity    []ActivityEvent
	Dropped     int
	Unsupported map[string]int
}

// ActivityKind is one record's effect on the open agent turn.
type ActivityKind uint8

const (
	// ActivityWork keeps a turn open: assistant tool use, a tool result, or an
	// agent-side usage record such as compaction.
	ActivityWork ActivityKind = iota
	// ActivityHuman is a prompt typed by the user; it opens a new turn.
	ActivityHuman
	// ActivityEnd is end_turn/error/abort; it closes the open turn.
	ActivityEnd
)

// ActivityEvent is one turn boundary or work marker. Answer carries an
// assistant record's model: only that explicit answer may own a turn's opening,
// so a warmup or summary usage record (work without an answer) never can.
type ActivityEvent struct {
	At     time.Time
	Kind   ActivityKind
	Answer string
}

// TokenCosts is a harness-reported per-class price (Pi). A nil field means the
// harness did not price that class, so its tier stays absent, never zero.
type TokenCosts struct {
	Input      *float64
	Output     *float64
	CacheRead  *float64
	CacheWrite *float64
}

// UsageEvent is one parsed cost/time record before catalog pricing. A harness
// that prices its own records (Pi) sets Cost; a token-only harness (Claude)
// leaves Cost nil and fills Tokens/Tier/WebSearch. End is set only for a spawn
// child, whose running time spans its tool call to its result; a zero End is a
// point event. Key is the billed-turn identity (Claude: message id + request
// id); a non-empty key dedupes across a worktree's sessions, because a resumed
// or forked transcript repeats earlier messages.
type UsageEvent struct {
	At        time.Time
	End       time.Time
	Key       string
	Model     string
	Provider  string // Pi provider id; empty for Claude (never dual-mode)
	Cost      *float64
	Tokens    core.PromptTokens
	TierCost  *TokenCosts // harness-reported per-class price; nil for Claude
	Tier      string
	WebSearch int64
}

// EndAt is the event's trailing instant: its span end when set, else its point.
func (e UsageEvent) EndAt() time.Time {
	if e.End.After(e.At) {
		return e.End
	}
	return e.At
}
