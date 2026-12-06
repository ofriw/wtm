package main

import (
	"encoding/json"
	"os"
	"time"
	"wtm/internal/core"
)

// status_json.go — the status machine contract: the JSON shape, its optional
// cost fields and the projection from usage accumulators. Rendering never
// leaks into this file.

type jsonWorktree struct {
	Path          string                      `json:"path"`
	Branch        string                      `json:"branch"`
	Upstream      string                      `json:"upstream"`
	Main          bool                        `json:"main"`
	Current       bool                        `json:"current"`
	LastUsed      *string                     `json:"lastUsed"`
	Status        string                      `json:"status"`
	AgeSeconds    *int64                      `json:"ageSeconds"`
	Cost          *float64                    `json:"cost"`
	CostEstimated bool                        `json:"costEstimated,omitempty"`
	ListCost      *optCost                    `json:"listCost,omitempty"`
	ListCostEst   bool                        `json:"listCostEstimated,omitempty"`
	ActiveSeconds *int64                      `json:"activeSeconds,omitempty"`
	Usage         map[string]jsonHarnessUsage `json:"usage,omitempty"`
	// Partial reports a total that lost an unreadable session, so a partial
	// sum never reads as complete. Omitted when the total is whole.
	Partial bool `json:"partial,omitempty"`
	// InputOutputRatio is the worktree-level input:output ratios; omitted when
	// the worktree recorded no output to divide by.
	InputOutputRatio *jsonInputOutputRatio `json:"inputOutputRatio,omitempty"`
	Integrations     map[string]string     `json:"integrations"`
	// Temp metadata carries the reclaim countdown; expiresAt is null for a
	// permanent checkout, so a consumer never re-derives the deadline.
	Temp      bool    `json:"temp"`
	ExpiresAt *string `json:"expiresAt"`
}

// jsonHarnessUsage is one harness's machine contract. cost is always present
// (null when unpriced); activeSeconds and models follow the harness's events.
type jsonHarnessUsage struct {
	Cost          *float64                  `json:"cost"`
	CostEstimated bool                      `json:"costEstimated,omitempty"`
	ListCost      *optCost                  `json:"listCost,omitempty"`
	ListCostEst   bool                      `json:"listCostEstimated,omitempty"`
	ActiveSeconds int64                     `json:"activeSeconds"`
	Partial       bool                      `json:"partial,omitempty"`
	Models        map[string]jsonModelUsage `json:"models"`
}

type jsonModelUsage struct {
	Cost            *float64                 `json:"cost"`
	CostEstimated   bool                     `json:"costEstimated,omitempty"`
	ListCost        *optCost                 `json:"listCost,omitempty"`
	ListCostEst     bool                     `json:"listCostEstimated,omitempty"`
	ActiveSeconds   int64                    `json:"activeSeconds"`
	Partial         bool                     `json:"partial,omitempty"`
	Tiers           map[string]jsonTierUsage `json:"tiers,omitempty"`
	CacheMissTokens *int64                   `json:"cacheMissTokens,omitempty"`
	CacheHitRate    *float64                 `json:"cacheHitRate,omitempty"`
}

// jsonTierUsage is one token tier's machine contract: the token count plus the
// billed cost and optional list price, mirroring the model-level cost shape so
// the billed/list invariant holds at every level. Tokens is null when rejected:
// the price may stay known, the count does not.
type jsonTierUsage struct {
	Tokens        *int64   `json:"tokens"`
	Cost          *float64 `json:"cost"`
	CostEstimated bool     `json:"costEstimated,omitempty"`
	ListCost      *optCost `json:"listCost,omitempty"`
	ListCostEst   bool     `json:"listCostEstimated,omitempty"`
}

// jsonInputOutputRatio is the machine contract for the summary's three
// input:output ratios. The three share one denominator, so total = cached +
// uncached before rounding; each field is trimmed to 1e-6 independently (see
// roundRate), so the rounded values can differ by that much. The JSON carries
// each so a consumer never re-derives the split.
type jsonInputOutputRatio struct {
	Total    float64 `json:"total"`
	Cached   float64 `json:"cached"`
	Uncached float64 `json:"uncached"`
	// Partial marks shares computed from a total that lost records. The values
	// remain the readable subset; the flag says they may change.
	Partial bool `json:"partial,omitempty"`
}

// optCost is the optional list price beside a machine cost. The key is present
// only when a proven subscription makes the billed and list values differ (see
// listCostJSON); its nil pointer is therefore not a "no subscription" signal.
// When present, a nil v renders null: the subscription is proven but the list
// is unknown.
type optCost struct{ v *float64 }

func (o optCost) MarshalJSON() ([]byte, error) {
	if o.v == nil {
		return []byte("null"), nil
	}
	return json.Marshal(*o.v)
}

// listCostJSON emits the list price only when showsList() is true and at least
// one side is priced. Unproven output, a proven equal price, and a proven
// both-unknown partial all omit the key. When present, a null value means the
// list is unknown.
func listCostJSON(p core.CostPair) *optCost {
	if !pairShowsList(p) || pairBothUnpriced(p) {
		return nil
	}
	return &optCost{v: moneyJSONValue(p.List)}
}

// printJSON writes indented JSON to stdout (machine output contract).
func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func printStatusJSON(wts []core.Worktree, now time.Time, ttl time.Duration, current string) error {
	active := activeCapabilities(wts)
	out := make([]jsonWorktree, 0, len(wts))
	for _, w := range wts {
		out = append(out, jsonWorktreeFrom(w, now, ttl, active, current))
	}
	return printJSON(out)
}

// jsonWorktreeFrom projects one worktree into the machine contract.
func jsonWorktreeFrom(w core.Worktree, now time.Time, ttl time.Duration, active []capability, current string) jsonWorktree {
	j := jsonWorktree{
		// WHY: branchName() is the SSOT for detached display so JSON matches the table's "(detached)".
		Path: w.Path, Branch: w.BranchName(), Upstream: w.Upstream.Short, Main: w.Main,
		Current: w.Path == current, Status: w.Status(now, ttl),
		Integrations: integrationStates(w, active),
	}
	applyCostJSON(&j, w.Cost())
	j.LastUsed = rfc3339Ptr(w.LastUsed)
	j.AgeSeconds = ageSeconds(w, now)
	j.InputOutputRatio = inputOutputRatioJSON(w.Usage)
	applyUsageJSON(&j, w.Usage)
	applyTempJSON(&j, w)
	return j
}

// applyCostJSON projects the billed/list pair; listCost is emitted only when a
// proven subscription makes it differ, and its estimate flag qualifies it.
func applyCostJSON(j *jsonWorktree, cost core.CostPair) {
	j.Cost = moneyJSONValue(cost.Billed)
	j.CostEstimated = moneyIsEstimated(cost.Billed)
	if lc := listCostJSON(cost); lc != nil {
		j.ListCost = lc
		j.ListCostEst = moneyIsEstimated(cost.List)
	}
}

// applyTempJSON mirrors the table's TEMP cell: expiresAt is emitted only for a
// temp checkout, so a permanent one serializes temp:false/expiresAt:null.
func applyTempJSON(j *jsonWorktree, w core.Worktree) {
	j.Temp = w.Temp
	if w.Temp {
		s := formatTempDeadline(w.TempExpiresAt())
		j.ExpiresAt = &s
	}
}

func rfc3339Ptr(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func ageSeconds(w core.Worktree, now time.Time) *int64 {
	if w.Created.IsZero() {
		return nil
	}
	s := seconds(now.Sub(w.Created))
	return &s
}

// applyUsageJSON adds the event-derived fields; an eventless worktree omits
// them. A total loss keeps partial:true but no measured values: activeSeconds
// and usage would otherwise read as a false measured zero.
func applyUsageJSON(j *jsonWorktree, u *core.WorktreeUsage) {
	if u == nil {
		return
	}
	j.Partial = u.Partial
	if !u.HasEvents() {
		return
	}
	a := seconds(u.Active())
	j.ActiveSeconds = &a
	j.Usage = usageJSON(u)
}

func usageJSON(u *core.WorktreeUsage) map[string]jsonHarnessUsage {
	out := make(map[string]jsonHarnessUsage, len(u.Harnesses))
	for name, h := range u.Harnesses {
		out[name] = harnessUsageJSON(h)
	}
	return out
}

// harnessUsageJSON projects one harness's totals and its per-model contracts.
func harnessUsageJSON(h *core.HarnessUsage) jsonHarnessUsage {
	models := make(map[string]jsonModelUsage, len(h.Models))
	for model, m := range h.Models {
		models[model] = modelUsageJSON(m)
	}
	hu := jsonHarnessUsage{Cost: moneyJSONValue(h.Cost.Billed), CostEstimated: moneyIsEstimated(h.Cost.Billed), ActiveSeconds: seconds(h.Active()), Partial: h.Partial, Models: models}
	if lc := listCostJSON(h.Cost); lc != nil {
		hu.ListCost = lc
		hu.ListCostEst = moneyIsEstimated(h.Cost.List)
	}
	return hu
}

// modelUsageJSON projects one model's totals, derived cache metrics and list price.
func modelUsageJSON(m *core.ModelUsage) jsonModelUsage {
	mu := jsonModelUsage{Cost: moneyJSONValue(m.Cost.Billed), CostEstimated: moneyIsEstimated(m.Cost.Billed), ActiveSeconds: seconds(m.Active()), Partial: m.Partial, Tiers: tiersJSON(m.Tokens, m.Tiers)}
	mu.CacheMissTokens, mu.CacheHitRate = cacheJSON(m.Tokens)
	if lc := listCostJSON(m.Cost); lc != nil {
		mu.ListCost = lc
		mu.ListCostEst = moneyIsEstimated(m.Cost.List)
	}
	return mu
}

// tierMeta is each tier's JSON key, indexed by tier and kept in tier order, so
// the machine contract and the accumulator can never disagree on which tier is
// which.
var tierMeta = [...]string{
	core.TierInput:      "input",
	core.TierCacheRead:  "cacheRead",
	core.TierCacheWrite: "cacheWrite",
	core.TierOutput:     "output",
}

// compile-time guard: tierMeta must index every tier.
var _ [core.NumTiers]string = tierMeta

// tiersJSON projects a model's token tiers into the machine contract. It returns
// nil when no tier recorded tokens and none was rejected, so a cost-only legacy
// record omits the breakdown. A rejected tier emits null, not an omission that
// would read as "never recorded".
func tiersJSON(tokens core.PromptTokens, tiers core.TokenTiers) map[string]jsonTierUsage {
	if tokens.Total() == 0 && tokens.Corrupt == 0 {
		return nil
	}
	out := make(map[string]jsonTierUsage, core.NumTiers)
	for t := core.Tier(0); t < core.NumTiers; t++ {
		tu := jsonTierUsage{Cost: moneyJSONValue(tiers[t].Billed), CostEstimated: moneyIsEstimated(tiers[t].Billed)}
		if !tokens.Corrupt.Has(t) {
			n := tokens.Tier(t)
			tu.Tokens = &n
		}
		if lc := listCostJSON(tiers[t]); lc != nil {
			tu.ListCost = lc
			tu.ListCostEst = moneyIsEstimated(tiers[t].List)
		}
		out[tierMeta[t]] = tu
	}
	return out
}

// cacheJSON projects a model's derived cache metrics into the machine contract.
// Both keys are omitted without prompt tokens or with a rejected prompt count:
// a zeroed count would make the subtotal and share a lie. The hit rate also
// omits undefined builds, so the contract carries no false 100%.
func cacheJSON(t core.PromptTokens) (*int64, *float64) {
	if t.Context() == 0 || t.CorruptPrompt() {
		return nil, nil
	}
	miss := t.Miss()
	if rate, ok := t.HitRate(); ok {
		r := core.RoundRate(rate)
		return &miss, &r
	}
	return &miss, nil
}

// inputOutputRatioJSON projects the worktree's input:output ratios. It returns
// nil when no output was recorded: a ratio without a denominator is undefined,
// so the contract stays silent rather than emit an infinity.
func inputOutputRatioJSON(u *core.WorktreeUsage) *jsonInputOutputRatio {
	if u == nil {
		return nil
	}
	t := u.Tokens()
	if !t.RatiosDefined() {
		return nil
	}
	r := jsonInputOutputRatio{Partial: u.Partial}
	for _, d := range detailRatioMeta {
		if d.set == nil {
			panic("detailRatioMeta row has no JSON projection")
		}
		v, _ := t.OutputRatio(d.num(t))
		d.set(&r, core.RoundRate(v))
	}
	return &r
}

// integrationStates is the stable JSON contract: every capability id is always
// present, so adding an agent adds a key without changing the shape consumers
// switch on.
func integrationStates(w core.Worktree, active []capability) map[string]string {
	m := make(map[string]string, len(capabilities()))
	for _, c := range capabilities() {
		m[c.id] = wideText(w.Caps[c.id], applicable(active, c.id))
	}
	return m
}
