package core

import (
	"math"
	"slices"
	"sort"
	"time"
)

// EstimateCause names the documented assumption behind an estimated amount. It
// is a bit set, so a fold that mixes both assumptions keeps both reasons and
// the legend can print exactly the ones the rendered cells carry.
type EstimateCause uint8

const (
	// CauseCacheWrite: a record omitted the 5m/1h cache-write split.
	CauseCacheWrite EstimateCause = 1 << iota
	// CauseSubscriptionOverage: a covered $0 may still bill overage. Only
	// EstimatedZero may set it; the guard fails the build on any other writer.
	CauseSubscriptionOverage
)

// Money accumulates a cost while keeping "unknown" sticky: a total is unknown
// when any contributor has no price. A cause is also sticky: a total is
// estimated when any contributor rests on an assumption. A real zero stays a
// known, exact zero.
type Money struct {
	Amount  float64
	Unknown bool
	Causes  EstimateCause
	Any     bool
}

// AddKnown records an exact contribution: a price the harness reported or the
// catalog listed.
func (m *Money) AddKnown(v float64) {
	m.Any = true
	m.Amount += v
}

// AddEstimated records a contribution derived from a documented assumption
// rather than a reported price (see CauseCacheWrite and CauseSubscriptionOverage).
func (m *Money) AddEstimated(v float64, cause EstimateCause) {
	m.Any = true
	m.Amount += v
	m.Causes |= cause
}

// AddUnknown records an unpriced contribution and taints the total unknown.
func (m *Money) AddUnknown() {
	m.Any = true
	m.Unknown = true
}

// Add folds another accumulator in; an empty source is a no-op.
func (m *Money) Add(o Money) {
	if !o.Any {
		return
	}
	m.Any = true
	m.Causes |= o.Causes
	if o.Unknown {
		m.Unknown = true
		return
	}
	m.Amount += o.Amount
}

// HasCause reports one documented assumption among the total's causes.
func (m Money) HasCause(c EstimateCause) bool { return m.Causes&c != 0 }

// KnownZero is a priced $0.00: the marginal cost of a proven subscription turn,
// distinct from an absent or unknown total.
func KnownZero() Money { return Money{Any: true} }

// EstimatedZero is a priced $0.00 that rests on an assumption: a proven
// subscription that may bill overage at list price once its allowance is used
// up. The marginal cost inside the allowance is $0; the estimate flag carries
// that caveat, and the list price is shown beside it.
func EstimatedZero() Money {
	var m Money
	m.AddEstimated(0, CauseSubscriptionOverage)
	return m
}

// CostPair holds the two prices of one accumulator. List is the pay-as-you-go
// value; Billed is what the credentials actually charge. Subscription marks a
// total where at least one event was proven subscription-billed, so the display
// can show both. An unproven row keeps billed == list and renders exactly as
// before, so the fallback never changes output.
// LIMIT: money's zero value is comparable (every field is a scalar, including
// the causes bit set). sortModels compares only known-ness and amount, so a
// future non-comparable field cannot break that test.
type CostPair struct {
	List         Money
	Billed       Money
	Subscription bool
}

// Add folds another pair in. subscription is sticky: one covered event marks
// the total, so the list price stays visible beside the discounted billed value.
func (p *CostPair) Add(o CostPair) {
	p.List.Add(o.List)
	p.Billed.Add(o.Billed)
	p.Subscription = p.Subscription || o.Subscription
}

// AddUnknown taints both sides of the pair unknown.
func (p *CostPair) AddUnknown() {
	p.List.AddUnknown()
	p.Billed.AddUnknown()
}

// Known reports a priced billed total (a real zero included).
func (p CostPair) Known() bool { return p.Billed.Known() }

// RoundCost kills float summation noise so JSON output is stable; 1e-6 is well
// below a cent and above the error of summing real token prices. Above the int64
// fixed-point range (|v| > MaxInt64/1e6) the int64 conversion would wrap to a
// wrong exact figure, so the exact float is kept instead.
func RoundCost(v float64) float64 {
	const scale = 1e6
	if v >= math.MaxInt64/scale || v <= -math.MaxInt64/scale {
		return v
	}
	return float64(int64(v*scale+0.5)) / scale
}

// RoundRate gives a 0..1 share the same 1e-6 trim as a price, so a ratio in the
// machine contract is as byte-stable as a cost.
func RoundRate(v float64) float64 { return RoundCost(v) }

// Tier names one accumulator and JSON token class. The order is the index into
// TokenTiers and TierJSONKeys; the table's display order is separate (see
// status_detail.go detailTokenMeta).
type Tier int

const (
	TierInput Tier = iota
	TierCacheRead
	TierCacheWrite
	TierOutput
	NumTiers
)

// TierJSONKeys names each tier's machine-contract JSON key, indexed by tier. The
// key order is the tier order, so the contract and the accumulator can never
// disagree on which tier is which.
var TierJSONKeys = [NumTiers]string{
	"input",
	"cacheRead",
	"cacheWrite",
	"output",
}

// TokenTiers is a model's per-tier price breakdown, indexed by tier. Each tier
// keeps the billed/list pair, so the subscription invariant holds per tier
// exactly as it does for the total.
type TokenTiers [NumTiers]CostPair

// Add folds another tier table in, pair by pair.
func (t *TokenTiers) Add(o TokenTiers) {
	for i := range t {
		t[i].Add(o[i])
	}
}

// Totals sums the tier list prices; the caller adds the web search price and
// the resolved baseline to reach the event total.
func (t TokenTiers) Totals() Money {
	var m Money
	for i := range t {
		m.Add(t[i].List)
	}
	return m
}

// TaintCorrupt marks each rejected tier unknown on both sides, so a zeroed count
// never renders as a partial exact price while good sibling classes keep theirs.
func (t *TokenTiers) TaintCorrupt(mask TierMask) {
	for id := Tier(0); id < NumTiers; id++ {
		if mask.Has(id) {
			t[id].AddUnknown()
		}
	}
}

// PromptTokens are the priced prompt classes shared by every harness. Pi keeps
// one cache-write class (filled into CacheWrite5m); Claude keeps the 5-minute
// and 1-hour writes apart. UnclassifiedCacheWrite is Claude's flat
// cache_creation count when the record omits the lifetime breakdown. Corrupt
// marks rejected counts: zeroed, but the tier still reads unknown.
type PromptTokens struct {
	Input                  int64
	Output                 int64
	CacheRead              int64
	CacheWrite5m           int64
	CacheWrite1h           int64
	UnclassifiedCacheWrite int64
	Corrupt                TierMask
	// conflicts marks a class whose figures contradict each other inside one
	// record. The parser proves it but has no warning sink, so it flags the tier
	// and sanitizeTokens (the single sink site) rejects and names it. Cleared
	// there, so it never reaches a fold.
	Conflicts TierMask
}

// TierMask marks corrupt classes; the three write classes share TierCacheWrite,
// because the display collapses them into one cell.
type TierMask uint8

// Has reports whether the mask marks id.
func (m TierMask) Has(id Tier) bool { return m&(1<<id) != 0 }

// With returns the mask expanded to include id.
func (m TierMask) With(id Tier) TierMask { return m | 1<<id }

// CorruptPrompt reports a rejected input, cache-read or cache-write count, which
// invalidates every derived miss and hit-rate value.
func (t PromptTokens) CorruptPrompt() bool {
	return t.Corrupt.Has(TierInput) || t.Corrupt.Has(TierCacheRead) || t.Corrupt.Has(TierCacheWrite)
}

// Total is the sum of every token class, for dedupe scoring and the empty-tier
// test. It is not the prompt size; Context is.
func (t PromptTokens) Total() int64 {
	return t.Input + t.Output + t.CacheRead + t.CacheWrite5m + t.CacheWrite1h + t.UnclassifiedCacheWrite
}

// HasUsageEvidence reports any recorded token use, including a rejected count:
// sanitization zeroes the figure, but zero tokens is not the same as no record.
func (t PromptTokens) HasUsageEvidence() bool { return t.Total() > 0 || t.Corrupt != 0 }

// Context is the request's input size (every prompt token: fresh, written and
// cached), used for the long-context rate and as the hit-rate denominator.
func (t PromptTokens) Context() int64 {
	return t.Input + t.CacheRead + t.CacheWrite5m + t.CacheWrite1h + t.UnclassifiedCacheWrite
}

// Miss is the prompt tokens not served from cache: fresh input plus every cache
// write (the tokens a build spends). It is Context minus the cache reads, so
// the miss subtotal and the hit-rate denominator share one value.
func (t PromptTokens) Miss() int64 { return t.Context() - t.CacheRead }

// HitRate is the cache-read share of the prompt tokens, and ok=false when the
// ratio is undefined. A cache read always follows a build (uncached input or a
// cache write), so reads with no recorded miss mean the build predates the
// recorded window: the share would read a false 100% and is refused here, as is
// a model that recorded no prompt tokens at all. The share is also capped at
// MaxHitRate, so the 1e-6 machine rounding cannot lift a near-1 value to 1.0.
func (t PromptTokens) HitRate() (float64, bool) {
	if t.CorruptPrompt() || t.Miss() <= 0 {
		return 0, false
	}
	return min(float64(t.CacheRead)/float64(t.Context()), MaxHitRate), true
}

// MaxHitRate is the highest share any model may report: no window is ever fully
// cache-served (a read always follows a build), and the cap stops the machine
// rounding in cacheJSON from emitting a false 1.0.
const MaxHitRate = 0.999

// RatiosDefined reports whether the summary's input:output ratios exist: both
// sides must have recorded tokens, since a ratio without a denominator (no
// output) or a numerator (no prompt tokens) is undefined, as is a corrupt class.
func (t PromptTokens) RatiosDefined() bool {
	return t.Corrupt == 0 && t.Context() > 0 && t.Output > 0
}

// OutputRatio is one input:output share for the worktree summary: n divided by
// the recorded output, ok=false when no output was recorded. Every summary
// ratio divides by the same output, so the three read as comparable addends
// (total = cached + uncached); a zero denominator is refused, never an infinity.
func (t PromptTokens) OutputRatio(n int64) (float64, bool) {
	if t.Output <= 0 {
		return 0, false
	}
	return float64(n) / float64(t.Output), true
}

// Tier returns the token count in one displayed tier. The cache-write classes
// (5m, 1h, unclassified) collapse into the single displayed write tier; the
// split stays internal so the rate catalog can price it exactly.
func (t PromptTokens) Tier(id Tier) int64 {
	switch id {
	case TierInput:
		return t.Input
	case TierCacheRead:
		return t.CacheRead
	case TierCacheWrite:
		return t.CacheWrite5m + t.CacheWrite1h + t.UnclassifiedCacheWrite
	case TierOutput:
		return t.Output
	}
	return 0
}

// satAdd adds with saturation: fold sums must never wrap int64 and flip
// evidence to absent.
func satAdd(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// Plus folds another count field by field; corruption is sticky across folds.
func (t PromptTokens) Plus(o PromptTokens) PromptTokens {
	return PromptTokens{
		Input: satAdd(t.Input, o.Input), Output: satAdd(t.Output, o.Output),
		CacheRead:              satAdd(t.CacheRead, o.CacheRead),
		CacheWrite5m:           satAdd(t.CacheWrite5m, o.CacheWrite5m),
		CacheWrite1h:           satAdd(t.CacheWrite1h, o.CacheWrite1h),
		UnclassifiedCacheWrite: satAdd(t.UnclassifiedCacheWrite, o.UnclassifiedCacheWrite),
		Corrupt:                t.Corrupt | o.Corrupt,
	}
}

// Span is one half-open activity interval.
type Span struct{ Start, End time.Time }

// MergeSpans sorts and unions overlapping or touching spans. It clones its
// input, so callers may pass a slice they still own.
func MergeSpans(spans []Span) []Span {
	if len(spans) == 0 {
		return nil
	}
	sorted := slices.Clone(spans)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Start.Before(sorted[j].Start) })
	out := []Span{sorted[0]}
	for _, s := range sorted[1:] {
		last := &out[len(out)-1]
		if s.Start.After(last.End) {
			out = append(out, s)
			continue
		}
		last.End = MaxTime(last.End, s.End)
	}
	return out
}

// UnionDuration merges overlapping spans and returns the covered time. A span
// with one event has zero length (its start equals its end). The sum is
// saturated at the maximum representable duration: a corrupt-but-parseable
// timestamp far outside the supported range makes time.Sub saturate, and adding
// two such spans would wrap negative (and project to an exact zero). Saturating
// keeps the total a qualified over-approximation instead of a false figure.
func UnionDuration(spans []Span) time.Duration {
	var total uint64
	for _, s := range MergeSpans(spans) {
		total += uint64(s.End.Sub(s.Start))
		if total > math.MaxInt64 {
			total = math.MaxInt64
		}
	}
	return time.Duration(total)
}

// ModelUsage is one model's totals inside a harness; spans are its usage
// spans clipped to the session's causal turns, merged for the active time.
type ModelUsage struct {
	Cost    CostPair
	Tiers   TokenTiers
	Tokens  PromptTokens
	Spans   []Span
	Partial bool // lost records may have carried this model's tokens or time
}

// Active is the merged union duration of this model's spans.
func (m *ModelUsage) Active() time.Duration { return UnionDuration(m.Spans) }

// TokensKnown reports any recorded token use, including rejected counts.
func (m *ModelUsage) TokensKnown() bool { return m.Tokens.HasUsageEvidence() }

// HarnessUsage is one harness's totals for a worktree.
type HarnessUsage struct {
	Cost    CostPair
	Spans   []Span // causal turn spans
	Models  map[string]*ModelUsage
	Partial bool // an unreadable session or dropped record may belong here
}

// Active is the merged union duration of this harness's spans.
func (h *HarnessUsage) Active() time.Duration { return UnionDuration(h.Spans) }

// WorktreeUsage is every harness's totals for one worktree. A worktree with no
// events has no harnesses, which is the "no events" signal everywhere. Partial
// marks a total that lost an unreadable session, so it never reads as complete.
type WorktreeUsage struct {
	Harnesses map[string]*HarnessUsage
	Partial   bool
}

// HasEvents reports any harness entry for the worktree.
func (u *WorktreeUsage) HasEvents() bool { return len(u.Harnesses) > 0 }

// Cost sums every harness's billed/list pair; a partial total taints the sum unknown.
func (u *WorktreeUsage) Cost() CostPair {
	var p CostPair
	for _, h := range u.Harnesses {
		p.Add(h.Cost)
	}
	// A harness whose every session was unreadable keeps no entry (see
	// markPartial), so the worktree-level flag must taint the total itself.
	if u.Partial {
		p.AddUnknown()
	}
	return p
}

// Active is the merged union duration across every harness.
func (u *WorktreeUsage) Active() time.Duration {
	var spans []Span
	for _, h := range u.Harnesses {
		spans = append(spans, h.Spans...)
	}
	return UnionDuration(spans)
}

// Harness returns (creating if needed) the accumulator for one harness.
func (u *WorktreeUsage) Harness(name string) *HarnessUsage {
	if u.Harnesses == nil {
		u.Harnesses = map[string]*HarnessUsage{}
	}
	h := u.Harnesses[name]
	if h == nil {
		h = &HarnessUsage{Models: map[string]*ModelUsage{}}
		u.Harnesses[name] = h
	}
	return h
}

// Model returns (creating if needed) the accumulator for one model.
func (h *HarnessUsage) Model(name string) *ModelUsage {
	m := h.Models[name]
	if m == nil {
		m = &ModelUsage{}
		h.Models[name] = m
	}
	return m
}

// Absorb folds a per-session model accumulator into the worktree-wide one.
func (m *ModelUsage) Absorb(o *ModelUsage) {
	m.Spans = append(m.Spans, o.Spans...)
	m.Cost.Add(o.Cost)
	m.Tiers.Add(o.Tiers)
	m.Tokens = m.Tokens.Plus(o.Tokens)
	m.Partial = m.Partial || o.Partial
}

// MinTime returns the earlier of two times.
func MinTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// MaxTime returns the later of two times.
func MaxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// MergedModels folds every harness's models into one accumulator per name,
// summing cost, tokens, and spans. The detail block lists models, not
// harnesses, so a name shared by two harnesses reads as a single row.
func (u *WorktreeUsage) MergedModels() map[string]*ModelUsage {
	out := make(map[string]*ModelUsage, len(u.Harnesses))
	for _, h := range u.Harnesses {
		for name, m := range h.Models {
			dst := out[name]
			if dst == nil {
				dst = &ModelUsage{}
				out[name] = dst
			}
			dst.Absorb(m)
		}
	}
	return out
}

// Tokens sums every model's folded token counts across harnesses: the
// worktree-level total the summary ratios divide. Dedupe already decided which
// events fold, so this only adds what those folds recorded.
func (u *WorktreeUsage) Tokens() PromptTokens {
	var t PromptTokens
	for _, h := range u.Harnesses {
		for _, m := range h.Models {
			t = t.Plus(m.Tokens)
		}
	}
	return t
}

// SortedModelNames returns the merged models ordered most expensive first,
// then unknown costs, then by name.
func (u *WorktreeUsage) SortedModelNames(models map[string]*ModelUsage) []string {
	names := make([]string, 0, len(models))
	for name := range models {
		names = append(names, name)
	}
	sortModels(names, func(n string) CostPair { return models[n].Cost })
	return names
}

// sortModels orders model names by billed cost: known before unknown, then
// descending amount, then name. Billed is the reader-facing amount, so its
// order decides the rows; one comparator serves every model listing.
func sortModels(names []string, cost func(string) CostPair) {
	sort.Slice(names, func(i, j int) bool {
		a, b := cost(names[i]).Billed, cost(names[j]).Billed
		if ak, bk := a.Known(), b.Known(); ak != bk {
			return ak
		}
		if !a.Unknown && !b.Unknown && a.Amount != b.Amount {
			return a.Amount > b.Amount
		}
		return names[i] < names[j]
	})
}

// Known reports a priced total (a real zero included).
func (m Money) Known() bool { return m.Any && !m.Unknown }
