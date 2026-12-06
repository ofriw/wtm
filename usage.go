package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"wtm/internal/core"
)

// usage.go — the cost/active-time domain shared by every harness. Parsers turn
// session records into usageEvent values; addBilledSession folds those into a
// worktreeUsage. This file owns the folding, the money/span model, the
// cross-file dedupe and the display grammar; the session loader that drives
// addBilledSession (the report path) lives in usage_report.go.

// estimateSubscriptionOverage is the exact reason a subscription-billed $0
// reads estimated. status prints it verbatim beside the cache-write reason, so
// the reader can tell an allowance caveat from a token-split guess.
const estimateSubscriptionOverage = "a subscription covers the request inside its allowance, but extra usage may bill at list price, so the $0 billed cost is an estimate"

// estimateReasons names which "~" caveats a rendered total carries: the cache-write
// lifetime guess vs the subscription-overage allowance caveat. The legend prints
// only the set reasons, so a table with one kind of estimate never explains the other.
type estimateReasons struct{ cache, overage bool }

func needsOverageLegend(p core.CostPair) bool {
	return p.Billed.Known() && p.Billed.HasCause(core.CauseSubscriptionOverage)
}

func needsCacheLegend(p core.CostPair) bool {
	if pairShowsList(p) && p.List.Known() && p.List.HasCause(core.CauseCacheWrite) {
		return true
	}
	return p.Billed.Known() && p.Billed.HasCause(core.CauseCacheWrite)
}

func costReasons(p core.CostPair) estimateReasons {
	return estimateReasons{cache: needsCacheLegend(p), overage: needsOverageLegend(p)}
}

func (r estimateReasons) merge(o estimateReasons) estimateReasons {
	return estimateReasons{cache: r.cache || o.cache, overage: r.overage || o.overage}
}

func (r estimateReasons) any() bool { return r.cache || r.overage }

// tokenCosts is a harness-reported per-class price (Pi). A nil field means the
// harness did not price that class, so its tier stays absent, never zero.
type tokenCosts struct {
	input      *float64
	output     *float64
	cacheRead  *float64
	cacheWrite *float64
}

// pricedEvent is one event's price: the total (token classes plus web search)
// and the per-tier breakdown. Both sides are filled together, so the billed/list
// rule reaches every figure the display draws from one event.
type pricedEvent struct {
	total core.CostPair
	tiers core.TokenTiers
}

// usageKey is the cheap byte pre-filter: a session line without it cannot bill,
// so content-heavy lines are never unmarshalled.
var usageKey = []byte("\"usage\"")

// scanRecord reads a JSON record's top-level type and usage presence in one
// token walk. typ/typOK are the top-level "type" string; hasUsage reports a
// usage key at a billing location: the top level or one nested inside a message
// object. malformed marks a body that did not read as a well-formed object, so
// callers fail closed instead of trusting a partial record.
func scanRecord(b []byte) (typ string, typOK, hasUsage, malformed bool) {
	dec := json.NewDecoder(bytes.NewReader(b))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return "", false, false, true
	}
	msg := 0 // open message objects whose members are being scanned
	for {
		if !dec.More() {
			if msg == 0 {
				return typ, typOK, hasUsage, false
			}
			if _, err := dec.Token(); err != nil { // close this message object
				return typ, typOK, hasUsage, true
			}
			msg--
			continue
		}
		key, err := dec.Token()
		if err != nil {
			return typ, typOK, hasUsage, true
		}
		name, ok := key.(string)
		if !ok {
			return typ, typOK, hasUsage, true
		}
		switch name {
		case "usage":
			hasUsage = true
			if !skipJSONValue(dec, false) {
				return typ, typOK, hasUsage, true
			}
		case "type":
			if msg == 0 && !typOK {
				v, err := dec.Token()
				if err != nil {
					return typ, typOK, hasUsage, true
				}
				if s, ok := v.(string); ok {
					typ, typOK = s, true
				}
			} else if !skipJSONValue(dec, false) {
				return typ, typOK, hasUsage, true
			}
		case "message":
			tok, err := dec.Token()
			if err != nil {
				return typ, typOK, hasUsage, true
			}
			if d, ok := tok.(json.Delim); ok {
				switch d {
				case '{':
					msg++
				case '[':
					if !skipJSONValue(dec, true) {
						return typ, typOK, hasUsage, true
					}
				}
			}
		default:
			if !skipJSONValue(dec, false) {
				return typ, typOK, hasUsage, true
			}
		}
	}
}

// skipJSONValue consumes one JSON value from dec, reporting false when the input
// ends or corrupts mid-value; opened drains the rest of an already-open value.
func skipJSONValue(dec *json.Decoder, opened bool) bool {
	depth := 0
	if opened {
		depth = 1
	}
	for {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		d, ok := tok.(json.Delim)
		if !ok {
			if depth == 0 {
				return true
			}
			continue
		}
		switch d {
		case '{', '[':
			depth++
		case '}', ']':
			if depth == 1 {
				return true
			}
			depth--
		}
	}
}

// derefInt reads an optional JSON count; absent means zero, never a negative
// sentinel. Parsers use it so one missing field cannot fail a record.
func derefInt(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// rawFields is the per-figure decode seam shared by every transcript parser. A
// typed decode of the whole struct fails on the first number this build cannot
// hold (an int64 overflow, a fraction, 1e999), and with it loses every readable
// charge, count, and timestamp in the same record. Reading the object as raw
// members lets each parser reject one figure by name and keep its siblings.
type rawFields map[string]json.RawMessage

func rawObject(b []byte) (rawFields, error) {
	var f rawFields
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	return f, nil
}

func (f rawFields) value(key string) (json.RawMessage, bool) {
	raw, ok := f[key]
	return raw, ok && statesValue(raw)
}

// count reads one optional integer figure. A value that is not an integer this
// build can hold keeps the unreadable sentinel, so its class reads unknown.
func (f rawFields) count(key string) *int64 {
	raw, ok := f.value(key)
	if !ok {
		return nil
	}
	v := new(int64)
	if json.Unmarshal(raw, v) != nil {
		*v = unreadableCount
	}
	return v
}

// amount reads one optional price figure; an unreadable one keeps +Inf for a
// JSON number and NaN for a non-number, both rejected by invalidAmount. A
// negative-zero parse (a negative underflow like -1e-999 that rounds to -0)
// is unreadable too: it is not an exact figure, and passing it would price a
// real charge at a silent zero. Explicit numeric zero stays a valid, exact
// free class.
func (f rawFields) amount(key string) *float64 {
	raw, ok := f.value(key)
	if !ok {
		return nil
	}
	v := new(float64)
	if json.Unmarshal(raw, v) != nil {
		if isJSONNumber(raw) {
			*v = math.Inf(1)
		} else {
			*v = math.NaN()
		}
		return v
	}
	if *v == 0 && math.Signbit(*v) {
		*v = math.NaN() // negative underflow (-1e-999) rounds to -0; not exact
	}
	return v
}

// text reads one optional string figure; an unreadable one keeps the unreadable
// marker, which names no tier or model and so prices unknown.
func (f rawFields) text(key string) *string {
	raw, ok := f.value(key)
	if !ok {
		return nil
	}
	v := new(string)
	if json.Unmarshal(raw, v) != nil {
		*v = unreadableText
	}
	return v
}

// decodeObject reads a nested figure, keeping absence distinct from a zero value.
// Only numeric and text members get a per-field pardon: a member that is not the
// object it claims to be fails the record.
func decodeObject[T any](f rawFields, key string) (*T, error) {
	raw, ok := f.value(key)
	if !ok {
		return nil, nil
	}
	v := new(T)
	if err := json.Unmarshal(raw, v); err != nil {
		return nil, err
	}
	return v, nil
}

// usageEvent is one parsed cost/time record before catalog pricing. A harness
// that prices its own records (Pi) sets cost; a token-only harness (Claude)
// leaves cost nil and fills tokens/tier/webSearch. end is set only for a spawn
// child, whose running time spans its tool call to its result; a zero end is a
// point event. key is the billed-turn identity (Claude: message id + request
// id); a non-empty key dedupes across a worktree's sessions, because a resumed
// or forked transcript repeats earlier messages.
type usageEvent struct {
	at        time.Time
	end       time.Time
	key       string
	model     string
	provider  string // Pi provider id; empty for Claude (never dual-mode)
	cost      *float64
	tokens    core.PromptTokens
	tierCost  *tokenCosts // harness-reported per-class price; nil for Claude
	tier      string
	webSearch int64
}

func (e usageEvent) endAt() time.Time {
	if e.end.After(e.at) {
		return e.end
	}
	return e.at
}

// addBilledSession folds one session where billed[i] marks the events that
// contribute cost. Activity folds every event's causal turns before the cost
// gate, so dedupe never changes active time and a session that recorded turns
// but no usage still proves TIME (cost stays absent, never a free zero). Only
// the billed subset contributes money. A nil mask bills every event, which is
// the no-dedupe case. A nil activity slice is the test/older-parse fallback: it
// treats the usage event range as one turn.
func addBilledSession(u *core.WorktreeUsage, harness string, events []usageEvent, activity []activityEvent, billed []bool, price func(usageEvent) pricedEvent, now time.Time) {
	turns := sessionTurns(activity, events)
	if len(events) == 0 && len(turns) == 0 {
		return
	}
	h := u.Harness(harness)
	// An empty event set is a usage-free transcript: its turns prove TIME (and
	// the answering model's share) but no money or loss.
	if len(events) > 0 {
		attributeTurns(h, foldSession(events, h, billed, price, answerBarriers(turns, events)), turns, events, now)
	} else {
		creditAnswers(h, turns, now)
	}
	h.Spans = append(h.Spans, clampSpans(turnSpans(turns), now)...)
}

// attributeTurns clips each model's usage runs to the turns, then credits the
// turns' uncovered openings to the answering models. Attribution uses the
// complete turns; only the resulting spans are clamped to the clock, so a turn
// crossing the clock still credits its answering model.
func attributeTurns(h *core.HarnessUsage, perModel map[string]*core.ModelUsage, turns []turn, events []usageEvent, now time.Time) {
	clipped, covered := clipModels(perModel, turns)
	prefixes := turnOpenings(turns, events, core.MergeSpans(covered))
	for name, m := range perModel {
		m.Spans = append(clampSpans(clipped[name], now), clampSpans(prefixes[name], now)...)
		h.Model(name).Absorb(m)
	}
	absorbAnswerOnly(h, perModel, prefixes, now)
}

// creditAnswers proves a usage-free transcript's model time: every turn with an
// explicit answer credits that model its opening. No usage means no partial
// flag, because no billed record was lost.
func creditAnswers(h *core.HarnessUsage, turns []turn, now time.Time) {
	absorbAnswerOnly(h, nil, turnOpenings(turns, nil, nil), now)
}

// absorbAnswerOnly adds the prefixes of models that no usage event names, so a
// named assistant reply with no usage still appears with its time. perModel may
// be nil, which is the usage-free transcript case.
func absorbAnswerOnly(h *core.HarnessUsage, perModel map[string]*core.ModelUsage, prefixes map[string][]core.Span, now time.Time) {
	for name, spans := range prefixes {
		if perModel[name] != nil {
			continue
		}
		h.Model(name).Absorb(&core.ModelUsage{Spans: clampSpans(spans, now)})
	}
}

// clipModels clips each model's raw runs to the session turns and returns the
// per-model result plus one flat slice of that time for coverage checks.
func clipModels(perModel map[string]*core.ModelUsage, turns []turn) (map[string][]core.Span, []core.Span) {
	blocks := turnSpans(turns)
	clipped := make(map[string][]core.Span, len(perModel))
	var covered []core.Span
	for name, m := range perModel {
		spans := clipSpans(m.Spans, blocks)
		clipped[name] = spans
		covered = append(covered, spans...)
	}
	return clipped, covered
}

// foldSession accumulates one session's harness cost and returns each model's
// raw usage spans and cost. The caller clips those spans to the session's
// causal turns, so model TIME excludes idle between turns without losing a
// spawn child's call-to-result attribution.
func foldSession(events []usageEvent, h *core.HarnessUsage, billed []bool, price func(usageEvent) pricedEvent, barriers map[string][]core.Span) map[string]*core.ModelUsage {
	perModel := map[string]*core.ModelUsage{}
	prev := ""
	for i, e := range events {
		prev = foldEvent(perModel, h, e, billed == nil || i >= len(billed) || billed[i], prev, price, barriers[e.model])
	}
	return perModel
}

// foldEvent extends one model's open run and both cost accumulators. prev is
// the previous event's model: consecutive same-model events chain into one raw
// run (first→last event), a different model closes the run. The caller later
// clips the raw runs to the session's causal turns, so idle never reaches a
// model's TIME. An isolated event is a point. A non-billed event still chains
// spans; only its money is skipped.
func foldEvent(perModel map[string]*core.ModelUsage, h *core.HarnessUsage, e usageEvent, bill bool, prev string, price func(usageEvent) pricedEvent, barriers []core.Span) string {
	m := modelFor(perModel, e.model)
	extendRun(m, e, prev, barriers)
	if bill {
		foldBilled(m, h, e, price)
	}
	return e.model
}

// modelFor returns (creating if needed) the session accumulator for one model.
func modelFor(perModel map[string]*core.ModelUsage, name string) *core.ModelUsage {
	m := perModel[name]
	if m == nil {
		m = &core.ModelUsage{}
		perModel[name] = m
	}
	return m
}

// extendRun chains consecutive same-model events into one raw run; a different
// model or an empty run starts a new span. Raw spans may include idle between
// turns; addBilledSession clips them to the causal turns.
func extendRun(m *core.ModelUsage, e usageEvent, prev string, barriers []core.Span) {
	if prev == e.model && len(m.Spans) > 0 && !bridgesForeignTurn(&m.Spans[len(m.Spans)-1], e, barriers) {
		last := &m.Spans[len(m.Spans)-1]
		last.Start = core.MinTime(last.Start, e.at)
		last.End = core.MaxTime(last.End, e.endAt())
		return
	}
	m.Spans = append(m.Spans, core.Span{Start: e.at, End: e.endAt()})
}

// bridgesForeignTurn reports whether chaining the previous span onto e would
// bridge a turn answered by another model. Such a barrier lies wholly between
// the previous span's end and e's start, so the chain would cover the foreign
// answer's turn.
func bridgesForeignTurn(last *core.Span, e usageEvent, barriers []core.Span) bool {
	for _, b := range barriers {
		if !b.Start.Before(last.End) && !b.End.After(e.at) {
			return true
		}
	}
	return false
}

// answerBarriers maps each model named by the transcript to the merged spans of
// turns answered by a different model, so a same-model chain never bridges a
// foreign answer. Turns with no named answer are not barriers; a session where
// every answer belongs to one model has none either.
func answerBarriers(turns []turn, events []usageEvent) map[string][]core.Span {
	byAnswer := map[string][]core.Span{}
	for _, t := range turns {
		if t.answer != "" {
			byAnswer[t.answer] = append(byAnswer[t.answer], t.Span)
		}
	}
	if len(byAnswer) <= 1 {
		return nil
	}
	names := make(map[string]bool)
	for _, e := range events {
		names[e.model] = true
	}
	out := make(map[string][]core.Span)
	for name := range names {
		if foreign := foreignAnswerSpans(name, byAnswer); len(foreign) > 0 {
			out[name] = core.MergeSpans(foreign)
		}
	}
	return out
}

// foreignAnswerSpans collects the spans of every turn answered by a different
// model, so a bridge across one of them misattributes the foreign answer.
func foreignAnswerSpans(name string, byAnswer map[string][]core.Span) []core.Span {
	var foreign []core.Span
	for ans, spans := range byAnswer {
		if ans != name {
			foreign = append(foreign, spans...)
		}
	}
	return foreign
}

// foldBilled adds one event's priced pair to the model and harness totals.
func foldBilled(m *core.ModelUsage, h *core.HarnessUsage, e usageEvent, price func(usageEvent) pricedEvent) {
	p := price(e)
	m.Cost.Add(p.total)
	m.Tiers.Add(p.tiers)
	m.Tokens = m.Tokens.Plus(e.tokens)
	h.Cost.Add(p.total)
}

// dedupeScore orders two copies of one billed turn. A copy that carries its own
// price first beats one that lost it, so a self-priced Pi copy is never dropped
// for a larger token-only copy (see piEventKeyN). A valid copy then beats one
// with a rejected figure, so a corrupt remainder never outranks the valid copy
// of the same turn. Then the larger token total wins, because a partial stream
// undercounts; a token tie breaks on the web-search count, which the catalog
// prices as real money, then on the larger self-priced cost. Either field alone
// can carry cost the other copy lacks.
type dedupeScore struct {
	tokens  int64
	web     int64
	cost    float64
	hasCost bool
	valid   bool
}

func (s dedupeScore) beats(o dedupeScore) bool {
	if s.hasCost != o.hasCost {
		return s.hasCost
	}
	if s.valid != o.valid {
		return s.valid
	}
	if s.tokens != o.tokens {
		return s.tokens > o.tokens
	}
	if s.web != o.web {
		return s.web > o.web
	}
	return s.cost > o.cost
}

// invalidTierCosts reports whether any harness-reported tier price is rejected.
func invalidTierCosts(c *tokenCosts) bool {
	return invalidCostPtr(c.input) || invalidCostPtr(c.output) || invalidCostPtr(c.cacheRead) || invalidCostPtr(c.cacheWrite)
}

func invalidCostPtr(v *float64) bool { return v != nil && invalidCost(*v) != "" }

// scoreOf reads the comparable size of one event for dedupe: token and
// web-search counts for catalog-priced turns, self-priced cost for Pi turns.
// A corrupt figure ranks as absent and marks the copy invalid, using the same
// validators as the fold, so it cannot outscore its valid sibling and bury real
// money. No warning fires here: folding stays the single warning and
// unknown-taint site.
func scoreOf(e usageEvent) dedupeScore {
	s := dedupeScore{tokens: e.tokens.Total(), valid: e.tokens.Corrupt == 0}
	if invalidCount(e.webSearch) == "" {
		s.web = e.webSearch
	} else {
		s.valid = false
	}
	if e.cost != nil {
		if invalidCost(*e.cost) == "" {
			s.cost, s.hasCost = *e.cost, true
		} else {
			s.valid = false
		}
	}
	if e.tierCost != nil && invalidTierCosts(e.tierCost) {
		s.valid = false
	}
	return s
}

// dedupeBest is a key's winning score across every copy plus the coverage
// verdict. hasUncovered tracks whether any metered (uncovered) copy exists, so
// a larger covered copy cannot erase the fact that a metered twin proves the
// charge. Election always selects the best measurement copy by score, regardless
// of coverage; hasUncovered only marks the key disputed so the fold bills the
// winning copy at list price instead of substituting a covered $0.
type dedupeBest struct {
	score        dedupeScore
	hasUncovered bool
}

// coveredProof reports whether one event's own provider and timestamp fall under
// its session's subscription proof. It is per-event, so a metered twin in one
// session is never hidden by a covered copy of the same turn in another.
type coveredProof func(usageEvent) bool

// dedupeMasks derives the per-session billed masks from the precomputed best
// scores, so the fold can compute masks and the disputed-key verdict from one
// walk.
func dedupeMasks(sessions [][]usageEvent, best map[string]dedupeBest) [][]bool {
	masks := make([][]bool, len(sessions))
	for si, events := range sessions {
		masks[si] = electBilledMask(events, best)
	}
	return masks
}

// disputedKeys reports the billed-turn keys that have at least one metered
// (uncovered) copy. Such a key is disputed: the elected copy may be covered, but
// the bill must stay at list price and the conflict is disclosed.
func disputedKeys(best map[string]dedupeBest) map[string]bool {
	keys := make(map[string]bool, len(best))
	for k, w := range best {
		if w.hasUncovered {
			keys[k] = true
		}
	}
	return keys
}

// coveredOf returns the session's coverage proof, defaulting to never-covered so
// a caller that passes no proofs treats every copy as metered.
func coveredOf(covered []coveredProof, si int) coveredProof {
	if si < len(covered) && covered[si] != nil {
		return covered[si]
	}
	return func(usageEvent) bool { return false }
}

// bestScores records the overall winning score per billed-turn key and whether
// any metered (uncovered) copy exists. Coverage is read per event, not per
// session, so a metered twin in one session is never hidden by a covered copy of
// the same turn in another.
func bestScores(sessions [][]usageEvent, covered []coveredProof) map[string]dedupeBest {
	best := map[string]dedupeBest{}
	for si, events := range sessions {
		cov := coveredOf(covered, si)
		for _, e := range events {
			if e.key == "" {
				continue
			}
			s := scoreOf(e)
			w, ok := best[e.key]
			// A tie keeps the first occurrence as the winner.
			if !ok || s.beats(w.score) {
				w.score = s
			}
			if !cov(e) {
				w.hasUncovered = true
			}
			best[e.key] = w
		}
	}
	return best
}

// electBilledMask marks the billed occurrence of each key. Election is purely
// measurement: the first copy at the best score wins, regardless of coverage, so
// the richest record always prices the turn. The coverage verdict is applied
// later by the fold (see meterDisputed), not here.
func electBilledMask(events []usageEvent, best map[string]dedupeBest) []bool {
	mask := make([]bool, len(events))
	for ei, e := range events {
		if e.key == "" {
			mask[ei] = true
			continue
		}
		electKeyedCopy(mask, ei, e, best)
	}
	return mask
}

// electKeyedCopy awards the slot for one keyed event: the first copy at the
// overall best score wins and later equal duplicates drop. Coverage never
// changes which copy is elected; it only decides whether the winning copy's bill
// is disputed (see meterDisputed).
func electKeyedCopy(mask []bool, ei int, e usageEvent, best map[string]dedupeBest) {
	w, ok := best[e.key]
	if !ok {
		return
	}
	s := scoreOf(e)
	if s.beats(w.score) || w.score.beats(s) {
		return // not a tie: a better copy won, or the slot was already taken
	}
	mask[ei] = true
	delete(best, e.key)
}

// durationUnits is the mixed-radix basis for humanDuration, largest first.
// Months use 30 days and years 365, matching the previous single-unit grammar.
var durationUnits = []struct {
	size time.Duration
	name string
}{
	{365 * 24 * time.Hour, "y"},
	{30 * 24 * time.Hour, "M"},
	{24 * time.Hour, "d"},
	{time.Hour, "h"},
	{time.Minute, "m"},
}

// humanDuration is the single grammar for every time figure (age, active time,
// per-model time): the non-zero units from years down to minutes, with seconds
// only below a minute, so a span reads as one breakdown ("2d 5h 11m") and a
// future mark never reads negative.
func humanDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int64(d.Seconds()))
	}
	var parts []string
	for _, u := range durationUnits {
		if n := int64(d / u.size); n > 0 {
			parts = append(parts, fmt.Sprintf("%d%s", n, u.name))
			d -= time.Duration(n) * u.size
		}
	}
	if len(parts) == 0 {
		return "0s"
	}
	return strings.Join(parts, " ")
}

// formatPercent renders a 0..1 share as a one-decimal percent. The ceiling
// lives in hitRate (core.MaxHitRate), so the caller never passes a value that
// could round to a false 100%.
func formatPercent(v float64) string {
	return fmt.Sprintf("%.1f%%", v*100)
}

// formatRatio renders an input:output share with the output normalised to 1.
// The shared denominator is what makes the summary's three ratios comparable
// and additive.
func formatRatio(v float64) string {
	return fmt.Sprintf("%.1f:1", v)
}

// formatTokens renders a token count in a compact unit: exact below 1000, then
// k/M/B with one decimal, rounded down so a value never crosses into the next
// unit (999999 reads 999.9k, not 1000.0k). The exact count stays in JSON.
func formatTokens(n int64) string {
	switch {
	case n < 1_000:
		return fmt.Sprintf("%d", n)
	case n < 1_000_000:
		return fmt.Sprintf("%.1fk", math.Floor(float64(n)/100)/10)
	case n < 1_000_000_000:
		return fmt.Sprintf("%.1fM", math.Floor(float64(n)/100_000)/10)
	default:
		return fmt.Sprintf("%.1fB", math.Floor(float64(n)/100_000_000)/10)
	}
}

// seconds is the JSON unit for every active-time value.
func seconds(d time.Duration) int64 {
	if d < 0 {
		return 0
	}
	return int64(d / time.Second)
}

// usagePricer resolves one event to its price pair and per-tier breakdown. The
// list side is the pay-as-you-go price today's code reports; a proven
// subscription replaces the billed side with the $0 marginal cost while the
// list side stays visible. A Claude proof that still permits overage yields an
// estimated zero only when the event priced something (a known nonzero list,
// real tokens, or a self-priced cost); a zero-token event keeps the exact zero,
// so an empty turn never reads estimated. The substitution reaches every tier,
// so a covered event never shows a bare $0.00 beside a metered list per tier.
// API-key and otherwise metered usage still bills, so a proven $0 never claims
// the whole invoice.
func usagePricer(a agent, cat catalog, subs subscriptions, warn warnSink) func(usageEvent) pricedEvent {
	return func(e usageEvent) pricedEvent {
		p := listPrice(a, cat, e, warn)
		switch subs.coverage(a.name, e.provider, e.at) {
		case coverageAllowance:
			coverTiers(&p, core.KnownZero)
		case coverageOveragePossible:
			// A nonzero search count is spend evidence even when rejected: an
			// unknown list price must not yield an exact zero.
			if (p.total.List.Known() && p.total.List.Amount != 0) || e.tokens.HasUsageEvidence() || e.webSearch != 0 || e.cost != nil {
				coverTiers(&p, core.EstimatedZero)
			} else {
				coverTiers(&p, core.KnownZero)
			}
		}
		return p
	}
}

// coverTiers replaces the billed side of the total and every priced tier with
// the coverage zero, keeping the list side intact. The invariant: every cost
// figure carries the billed/list pair, so a proven subscription discounts each
// tier exactly as it discounts the total. A tier the event never priced stays
// absent rather than becoming a spurious $0.00.
func coverTiers(p *pricedEvent, zero func() core.Money) {
	p.total.Billed = zero()
	p.total.Subscription = true
	for i := range p.tiers {
		if !p.tiers[i].List.Any {
			continue
		}
		p.tiers[i].Billed = zero()
		p.tiers[i].Subscription = true
	}
}

// listPrice resolves one event's pay-as-you-go price and per-tier breakdown: a
// harness-supplied cost wins, a catalog-rated token record is priced from the
// catalog, and everything else (including a catalog-rated record with no
// catalog) is unknown.
func listPrice(a agent, cat catalog, e usageEvent, warn warnSink) pricedEvent {
	switch {
	case e.cost != nil || e.tierCost != nil:
		return piPrice(e, warn)
	case a.catalogRated && cat != nil:
		return cat.priceWith(e, warn)
	default:
		return unpriced()
	}
}

// piPrice prices a self-reported Pi event: the record carries the total and,
// in modern sessions, the per-class split. An older record with only the total
// leaves every tier absent rather than inventing a breakdown, and a record with
// only the split leaves the total unknown. A corrupt figure is unknown: a
// negative subtracts money and an overflow reads as a real bill.
func piPrice(e usageEvent, warn warnSink) pricedEvent {
	var p pricedEvent
	if e.cost != nil {
		addReportedCost(&p.total.List, *e.cost, "cost.total", warn)
	} else {
		// A record that reports only its per-class split states no total, so the
		// total stays unknown instead of borrowing a partial breakdown.
		p.total.List.AddUnknown()
	}
	if c := e.tierCost; c != nil {
		addReportedTiers(&p.tiers, c, warn)
	}
	for i := range p.tiers {
		p.tiers[i].Billed = p.tiers[i].List
	}
	p.total.Billed = p.total.List
	return p
}

// addReportedTiers records a harness-reported per-class price. Each field names
// itself so a rejected figure discloses the class it voided.
func addReportedTiers(tiers *core.TokenTiers, c *tokenCosts, warn warnSink) {
	addKnownClass(&tiers[core.TierInput].List, c.input, "tierCost.input", warn)
	addKnownClass(&tiers[core.TierOutput].List, c.output, "tierCost.output", warn)
	addKnownClass(&tiers[core.TierCacheRead].List, c.cacheRead, "tierCost.cacheRead", warn)
	addKnownClass(&tiers[core.TierCacheWrite].List, c.cacheWrite, "tierCost.cacheWrite", warn)
}

// addKnownClass records a harness-reported class price. A nil field leaves the
// tier untouched, which reads as absent, never as a real zero.
func addKnownClass(m *core.Money, v *float64, field string, warn warnSink) {
	if v != nil {
		addReportedCost(m, *v, field, warn)
	}
}

// notExactMarker is the shared "not exact" glyph. One constant owns the mark:
// a partial integration token, an estimated price, and a partial total all
// render it, so readers decode one symbol.
const notExactMarker = "~"

// markNotExact prefixes a rendered value with the shared "not exact" marker.
func markNotExact(s string) string { return notExactMarker + s }

// roundCost kills float summation noise so JSON output is stable; 1e-6 is well
// below a cent and above the error of summing real token prices. Above the int64
// fixed-point range (|v| > MaxInt64/1e6) the int64 conversion would wrap to a
// wrong exact figure, so the exact float is kept instead.
func roundCost(v float64) float64 {
	const scale = 1e6
	if v >= math.MaxInt64/scale || v <= -math.MaxInt64/scale {
		return v
	}
	return float64(int64(v*scale+0.5)) / scale
}

func formatCost(v float64) string { return fmt.Sprintf("$%.2f", roundCost(v)) }

// moneyCell is the table contract: "-" absent, "unknown" unpriced, "~$d.dd"
// when an assumption priced part of the total, else "$d.dd".
func moneyCell(m core.Money) string {
	switch {
	case !m.Any:
		return dashValue
	case m.Unknown:
		return unknownValue
	case m.Causes != 0:
		return markNotExact(formatCost(m.Amount))
	default:
		return formatCost(m.Amount)
	}
}

// moneyJSONValue is the machine contract: null when absent or unknown. An
// estimated total is a number; costEstimated carries the caveat.
func moneyJSONValue(m core.Money) *float64 {
	if !m.Any || m.Unknown {
		return nil
	}
	v := roundCost(m.Amount)
	return &v
}

// moneyIsEstimated reports a numeric total that includes an assumed price, so
// the JSON contract can flag it beside the amount it qualifies.
func moneyIsEstimated(m core.Money) bool { return m.Known() && m.Causes != 0 }

// pairShowsList reports whether the pair carries a list price worth rendering: a
// proven subscription made the billed amount differ. The table and the JSON
// both consume this one rule, so they can never disagree on when to show it.
func pairShowsList(p core.CostPair) bool {
	return p.Subscription && (p.Billed.Known() != p.List.Known() || p.Billed.Amount != p.List.Amount)
}

// pairBothUnpriced reports a pair whose two sides are both unpriced, so a
// partial taint collapses to one "unknown" instead of "unknown/unknown".
func pairBothUnpriced(p core.CostPair) bool { return !p.List.Known() && !p.Billed.Known() }

// costPairCell is the table contract: the billed value, plus "/list" when a
// proven subscription makes the two differ, so a reader sees the actual charge
// and the price the same tokens would cost metered.
func costPairCell(p core.CostPair) string {
	if pairShowsList(p) {
		// After markPartial taints both sides, collapse to single "unknown"
		if pairBothUnpriced(p) {
			return unknownValue
		}
		return moneyCell(p.Billed) + "/" + moneyCell(p.List)
	}
	return moneyCell(p.Billed)
}
