package core

import (
	"math"
	"slices"
	"sort"
	"time"
)

type EstimateCause uint8

const (
	// CauseCacheWrite: a record omitted the 5m/1h cache-write split.
	CauseCacheWrite EstimateCause = 1 << iota
	// CauseSubscriptionOverage: a covered $0 may still bill overage. Only
	CauseSubscriptionOverage
)

type Money struct {
	Amount  float64
	Unknown bool
	Causes  EstimateCause
	Any     bool
}

func (m *Money) AddKnown(v float64) {
	m.Any = true
	m.Amount += v
}

func (m *Money) AddEstimated(v float64, cause EstimateCause) {
	m.Any = true
	m.Amount += v
	m.Causes |= cause
}

func (m *Money) AddUnknown() {
	m.Any = true
	m.Unknown = true
}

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

func (m Money) HasCause(c EstimateCause) bool { return m.Causes&c != 0 }

func KnownZero() Money { return Money{Any: true} }

func EstimatedZero() Money {
	var m Money
	m.AddEstimated(0, CauseSubscriptionOverage)
	return m
}

type CostPair struct {
	List         Money
	Billed       Money
	Subscription bool
}

func (p *CostPair) Add(o CostPair) {
	p.List.Add(o.List)
	p.Billed.Add(o.Billed)
	p.Subscription = p.Subscription || o.Subscription
}

func (p *CostPair) AddUnknown() {
	p.List.AddUnknown()
	p.Billed.AddUnknown()
}

func (p CostPair) Known() bool { return p.Billed.Known() }

func RoundCost(v float64) float64 {
	const scale = 1e6
	if v >= math.MaxInt64/scale || v <= -math.MaxInt64/scale {
		return v
	}
	return float64(int64(v*scale+0.5)) / scale
}

func RoundRate(v float64) float64 { return RoundCost(v) }

type Tier int

const (
	TierInput Tier = iota
	TierCacheRead
	TierCacheWrite
	TierOutput
	NumTiers
)

type TokenTiers [NumTiers]CostPair

func (t *TokenTiers) Add(o TokenTiers) {
	for i := range t {
		t[i].Add(o[i])
	}
}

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

type TierMask uint8

func (m TierMask) Has(id Tier) bool { return m&(1<<id) != 0 }

func (m TierMask) With(id Tier) TierMask { return m | 1<<id }

func (t PromptTokens) CorruptPrompt() bool {
	return t.Corrupt.Has(TierInput) || t.Corrupt.Has(TierCacheRead) || t.Corrupt.Has(TierCacheWrite)
}

func (t PromptTokens) Total() int64 {
	return t.Input + t.Output + t.CacheRead + t.CacheWrite5m + t.CacheWrite1h + t.UnclassifiedCacheWrite
}

// HasUsageEvidence reports any recorded token use, including a rejected count:
// sanitization zeroes the figure, but zero tokens is not the same as no record.
func (t PromptTokens) HasUsageEvidence() bool { return t.Total() > 0 || t.Corrupt != 0 }

func (t PromptTokens) Context() int64 {
	return t.Input + t.CacheRead + t.CacheWrite5m + t.CacheWrite1h + t.UnclassifiedCacheWrite
}

func (t PromptTokens) Miss() int64 { return t.Context() - t.CacheRead }

func (t PromptTokens) HitRate() (float64, bool) {
	if t.CorruptPrompt() || t.Miss() <= 0 {
		return 0, false
	}
	return min(float64(t.CacheRead)/float64(t.Context()), MaxHitRate), true
}

const MaxHitRate = 0.999

func (t PromptTokens) RatiosDefined() bool {
	return t.Corrupt == 0 && t.Context() > 0 && t.Output > 0
}

func (t PromptTokens) OutputRatio(n int64) (float64, bool) {
	if t.Output <= 0 {
		return 0, false
	}
	return float64(n) / float64(t.Output), true
}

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

func satAdd(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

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

type Span struct{ Start, End time.Time }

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

type ModelUsage struct {
	Cost    CostPair
	Tiers   TokenTiers
	Tokens  PromptTokens
	Spans   []Span
	Partial bool // lost records may have carried this model's tokens or time
}

func (m *ModelUsage) Active() time.Duration { return UnionDuration(m.Spans) }

func (m *ModelUsage) TokensKnown() bool { return m.Tokens.HasUsageEvidence() }

type HarnessUsage struct {
	Cost    CostPair
	Spans   []Span // causal turn spans
	Models  map[string]*ModelUsage
	Partial bool // an unreadable session or dropped record may belong here
}

func (h *HarnessUsage) Active() time.Duration { return UnionDuration(h.Spans) }

type WorktreeUsage struct {
	Harnesses map[string]*HarnessUsage
	Partial   bool
}

func (u *WorktreeUsage) HasEvents() bool { return len(u.Harnesses) > 0 }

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

func (u *WorktreeUsage) Active() time.Duration {
	var spans []Span
	for _, h := range u.Harnesses {
		spans = append(spans, h.Spans...)
	}
	return UnionDuration(spans)
}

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

func (h *HarnessUsage) Model(name string) *ModelUsage {
	m := h.Models[name]
	if m == nil {
		m = &ModelUsage{}
		h.Models[name] = m
	}
	return m
}

func (m *ModelUsage) Absorb(o *ModelUsage) {
	m.Spans = append(m.Spans, o.Spans...)
	m.Cost.Add(o.Cost)
	m.Tiers.Add(o.Tiers)
	m.Tokens = m.Tokens.Plus(o.Tokens)
	m.Partial = m.Partial || o.Partial
}

func MinTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func MaxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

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

func (u *WorktreeUsage) Tokens() PromptTokens {
	var t PromptTokens
	for _, h := range u.Harnesses {
		for _, m := range h.Models {
			t = t.Plus(m.Tokens)
		}
	}
	return t
}

func (u *WorktreeUsage) SortedModelNames(models map[string]*ModelUsage) []string {
	names := make([]string, 0, len(models))
	for name := range models {
		names = append(names, name)
	}
	sortModels(names, func(n string) CostPair { return models[n].Cost })
	return names
}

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

func (m Money) Known() bool { return m.Any && !m.Unknown }
