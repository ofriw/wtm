package main

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/fs"
	"wtm/internal/testutil"
	"wtm/internal/usage"
)

// status_usage_test.go — status-level contracts for cost and active time: the
// JSON extension, the detail block, and the harness-tagged usage loader.

func fptr(v float64) *float64 { return &v }

// fixtureUsage is a Pi worktree: deepseek-flash for an hour ending at 1h,
// grok-4.3 at the 2h mark, one harness session spanning two hours. Costs attach
// to the first event of each model so the harness total is 4.00.
func fixtureUsage() *core.WorktreeUsage {
	var u core.WorktreeUsage
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	addSession(&u, "pi", []agent.UsageEvent{
		{At: base, Model: "deepseek-flash", Cost: fptr(2.90)},
		{At: base.Add(time.Hour), Model: "deepseek-flash"},
		{At: base.Add(2 * time.Hour), Model: "grok-4.3", Cost: fptr(1.10)},
	}, pairPricer(func(e agent.UsageEvent) core.Money {
		var m core.Money
		if e.Cost != nil {
			m.AddKnown(*e.Cost)
		} else {
			m.AddKnown(0)
		}
		return m
	}))
	return &u
}

// pricedTokens is a one-model Pi worktree that recorded tk and $1, so a token
// aggregate test needs no session file.
func pricedTokens(tk core.PromptTokens) *core.WorktreeUsage {
	var u core.WorktreeUsage
	addSession(&u, "pi", []agent.UsageEvent{{At: at(0), Model: "m", Tokens: tk, Cost: fptr(1)}}, pairPricer(func(e agent.UsageEvent) core.Money {
		var m core.Money
		m.AddKnown(*e.Cost)
		return m
	}))
	return &u
}

func TestStatusJSONUsageContract(t *testing.T) {
	with := core.Worktree{Path: "/with", Usage: fixtureUsage()}
	without := core.Worktree{Path: "/without"}
	out := captureStdout(t, func() {
		if err := printStatusJSON([]core.Worktree{with, without}, at(0), 10*time.Hour, "/with"); err != nil {
			t.Errorf("printStatusJSON: %v", err)
		}
	})
	var got []jsonWorktree
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	if !got[0].Current {
		t.Error("current flag lost")
	}
	if got[0].Cost == nil || *got[0].Cost != 4.0 {
		t.Errorf("cost = %v, want 4.0", got[0].Cost)
	}
	if got[0].ActiveSeconds == nil || *got[0].ActiveSeconds != 7200 {
		t.Errorf("activeSeconds = %v, want 7200", got[0].ActiveSeconds)
	}
	pi, ok := got[0].Usage["pi"]
	if !ok {
		t.Fatalf("usage.pi missing: %s", out)
	}
	if pi.Cost == nil || *pi.Cost != 4.0 {
		t.Errorf("pi cost = %v, want 4.0", pi.Cost)
	}
	if pi.ActiveSeconds != 7200 {
		t.Errorf("pi activeSeconds = %d, want 7200", pi.ActiveSeconds)
	}
	if m := pi.Models["deepseek-flash"]; m.Cost == nil || *m.Cost != 2.9 {
		t.Errorf("deepseek cost = %v, want 2.9", m.Cost)
	}
	// A worktree with no events omits activeSeconds and usage and keeps cost null.
	if got[1].ActiveSeconds != nil || got[1].Usage != nil {
		t.Errorf("eventless worktree carried usage: %+v", got[1])
	}
	if got[1].Cost != nil {
		t.Errorf("eventless cost = %v, want null", got[1].Cost)
	}
}

// estimatedUsage is a worktree whose only cost rests on an assumption, so the
// tilde and the JSON flag have something to mark.
func estimatedUsage() *core.WorktreeUsage {
	var u core.WorktreeUsage
	addSession(&u, "claude", []agent.UsageEvent{{At: at(0), Model: "claude-sonnet-4-6"}}, pairPricer(func(agent.UsageEvent) core.Money {
		var m core.Money
		m.AddEstimated(1.23, core.CauseCacheWrite)
		return m
	}))
	return &u
}

// TestStatusJSONEstimatedFlag pins the machine caveat: an estimated amount still
// serializes as a number, and its side carries an explicit flag.
func TestStatusJSONEstimatedFlag(t *testing.T) {
	with := core.Worktree{Path: "/with", Usage: estimatedUsage()}
	out := captureStdout(t, func() {
		if err := printStatusJSON([]core.Worktree{with}, at(0), 10*time.Hour, "/with"); err != nil {
			t.Errorf("printStatusJSON: %v", err)
		}
	})
	var got []jsonWorktree
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	if !got[0].CostEstimated {
		t.Errorf("costEstimated = false, want true\n%s", out)
	}
	if got[0].Cost == nil {
		t.Errorf("estimated cost lost its number\n%s", out)
	}
	if m := got[0].Usage["claude"].Models["claude-sonnet-4-6"]; !m.CostEstimated {
		t.Errorf("model costEstimated = false, want true\n%s", out)
	}
}

// TestStatusCostLegend pins the cost legend: each set reason prints its SSOT
// line, the LIST column prints its own line, and an unset one stays silent. The
// asserts reference the constants, so prose edits move both sides together.
func TestStatusCostLegend(t *testing.T) {
	cacheOnly := captureStdout(t, func() { printCostLegend(costLegend{tableReasons: usage.EstimateReasons{Cache: true}}, colorNever, 0) })
	if !strings.Contains(cacheOnly, estimateLabel+" = "+usage.EstimateCacheWriteLifetime) {
		t.Fatalf("cache-only legend missing its line:\n%s", cacheOnly)
	}
	if strings.Contains(cacheOnly, usage.EstimateSubscriptionOverage) {
		t.Fatalf("cache-only legend must not explain overage:\n%s", cacheOnly)
	}
	overageOnly := captureStdout(t, func() { printCostLegend(costLegend{tableReasons: usage.EstimateReasons{Overage: true}}, colorNever, 0) })
	if !strings.Contains(overageOnly, estimateLabel+" = "+usage.EstimateSubscriptionOverage) {
		t.Fatalf("overage-only legend missing its line:\n%s", overageOnly)
	}
	if strings.Contains(overageOnly, usage.EstimateCacheWriteLifetime) {
		t.Fatalf("overage-only legend must not explain the cache split:\n%s", overageOnly)
	}
	both := captureStdout(t, func() {
		printCostLegend(costLegend{tableReasons: usage.EstimateReasons{Cache: true, Overage: true}, list: true}, colorNever, 0)
	})
	if strings.Count(both, estimateLabel+" = ") != 2 || !strings.Contains(both, listLegend.text) {
		t.Fatalf("full legend must print 2 estimate lines and the list line, got:\n%s", both)
	}
	if got := captureStdout(t, func() { printCostLegend(costLegend{}, colorNever, 0) }); got != "" {
		t.Fatalf("no-caveat legend must be empty, got:\n%q", got)
	}
	// The LIST line prints under the table even when the breakdown renders the
	// column too, so the table scanner never meets an unexplained second price.
	if got := captureStdout(t, func() { printCostLegend(costLegend{list: true}, colorNever, 0) }); !strings.Contains(got, listLegend.text) {
		t.Fatalf("a table-kept list line must print under the table, got:\n%q", got)
	}
	detail := captureStdout(t, func() { printDetailLegend(usage.EstimateReasons{}, true, false, true, colorNever, 0) })
	// The token group is a titled block: the heading prints alone, its clauses
	// indent under it, and every "=" still shares one column with the LIST line.
	wantDetail := "\nlist   = " + listLegend.text + "\n" +
		"tokens:\n" +
		"  in   = " + tokenLegend[0].text + "\n" +
		"  miss = " + tokenLegend[1].text + "\n" +
		"  hit% = " + tokenLegend[2].text + "\n"
	if detail != wantDetail {
		t.Fatalf("breakdown legend = \n%s\nwant:\n%s", detail, wantDetail)
	}
	if got := captureStdout(t, func() { printDetailLegend(usage.EstimateReasons{}, false, false, false, colorNever, 0) }); got != "" {
		t.Fatalf("an empty breakdown legend must print nothing, got:\n%q", got)
	}
	partial := captureStdout(t, func() { printCostLegend(costLegend{partial: true}, colorNever, 0) })
	if !strings.Contains(partial, partialLabel+" = "+partialLegend) {
		t.Fatalf("partial table legend missing its line:\n%s", partial)
	}
	if strings.Contains(partial, estimateLabel+" = ") {
		t.Fatalf("partial-only legend must not explain an estimate:\n%s", partial)
	}
	detailPartial := captureStdout(t, func() { printDetailLegend(usage.EstimateReasons{}, false, true, false, colorNever, 0) })
	if !strings.Contains(detailPartial, partialLabel+" = "+partialLegend) {
		t.Fatalf("partial detail legend missing its line:\n%s", detailPartial)
	}
}

// TestLegendFlagsEqualRendered pins the renderer/legend single-fit contract: the
// legend printed under the table must explain exactly what the table rendered. A
// clause the renderer cannot show (or silence beside a rendered marker) would
// re-open the mis-disclosure this fit was built to close.
func TestLegendFlagsEqualRendered(t *testing.T) {
	est := core.Worktree{Path: "/est", Usage: estimatedUsage()}
	list := core.Worktree{Path: "/sub", Usage: subscriptionUsage(at(0), 41.20)}
	partial := core.Worktree{Path: "/mix", Usage: &core.WorktreeUsage{
		Partial: true,
		Harnesses: map[string]*core.HarnessUsage{"pi": {
			Partial: true,
			Spans:   []core.Span{{Start: at(0), End: at(10)}},
			Models: map[string]*core.ModelUsage{"m": {
				Partial: true,
				Spans:   []core.Span{{Start: at(0), End: at(10)}},
			}},
		}},
	}}
	for _, budget := range []int{0, 10, 40} {
		wts := []core.Worktree{est, list, partial}
		fit := fitTable(statusSchema(false, wts), wts, columnContext{now: at(0), ttl: 10 * time.Hour}, budget)
		tableOut := captureStdout(t, func() { captureStderr(t, func() { printStatusTable(fit, colorNever, nil) }) })
		legendOut := captureStdout(t, func() { printCostLegend(fit.legend(), colorNever, budget) })
		header, _, _ := strings.Cut(tableOut, "\n")
		costRendered := strings.Contains(header, colCost.header)
		listRendered := strings.Contains(header, colList.header)
		activeRendered := strings.Contains(header, colActive.header)
		estimateMarker := strings.Contains(tableOut, "~$")
		partialMarker := strings.Count(tableOut, "~") > strings.Count(tableOut, "~$")
		if got := strings.Contains(legendOut, listLegend.text); got != listRendered {
			t.Errorf("budget %d: list legend=%v, LIST rendered=%v\n%s", budget, got, listRendered, tableOut)
		}
		if got := strings.Contains(legendOut, estimateLabel); got != (costRendered && estimateMarker) {
			t.Errorf("budget %d: estimate legend=%v, COST estimate rendered=%v\n%s", budget, got, costRendered && estimateMarker, tableOut)
		}
		if got := strings.Contains(legendOut, partialLabel); got != (activeRendered && partialMarker) {
			t.Errorf("budget %d: partial legend=%v, ACTIVE partial rendered=%v\n%s", budget, got, activeRendered && partialMarker, tableOut)
		}
	}
}

// TestEstimateLegendNeededFollowsRenderedCells pins the anti-dangle rule: the
// legend is needed only when a "~" cell actually renders, so a dropped COST
// column suppresses it. The estimated worktree is not the current one, so only
// the table can show the mark.
func TestCostLegendNeededFollowsRenderedCells(t *testing.T) {
	with := core.Worktree{Path: "/with", Usage: estimatedUsage()}
	cols := statusSchema(false, []core.Worktree{with})
	if r := fitTable(cols, []core.Worktree{with}, columnContext{now: at(0), ttl: 10 * time.Hour}, 0).legend(); !r.tableReasons.Any() {
		t.Fatal("an estimated table total must ask for the legend")
	}
	if r := fitTable(cols, []core.Worktree{with}, columnContext{now: at(0), ttl: 10 * time.Hour}, 5).legend(); r.tableReasons.Any() {
		t.Fatal("a dropped COST column must not ask for the legend")
	}
}

// TestCostLegendSelectivity pins the reason-aware legend: a cache-only
// total prints one line, an overage-only total prints the other, both print
// two, and an exact total prints none.
func TestCostLegendSelectivity(t *testing.T) {
	cacheEst := func() core.Money { var m core.Money; m.AddEstimated(1, core.CauseCacheWrite); return m }()
	overageEst := func() core.CostPair {
		var p core.CostPair
		p.List.AddKnown(1)
		p.Billed = core.EstimatedZero()
		p.Subscription = true
		return p
	}()
	pairUsage := func(p core.CostPair) *core.WorktreeUsage {
		u := &core.WorktreeUsage{Harnesses: map[string]*core.HarnessUsage{
			"pi": {Cost: p, Models: map[string]*core.ModelUsage{"m": {Cost: p}}},
		}}
		return u
	}
	cols := statusColumnsFor(false)
	cases := []struct {
		name      string
		pair      core.CostPair
		wantCache bool
		wantOver  bool
	}{
		{"cache-only", core.CostPair{List: cacheEst, Billed: cacheEst}, true, false},
		// A proven subscription may carry the same cache-write guess; it must
		// still ask for the cache line only, never the allowance caveat.
		{"covered-cache", core.CostPair{List: cacheEst, Billed: cacheEst, Subscription: true}, true, false},
		{"overage-only", overageEst, false, true},
		{"exact", core.CostPair{List: func() core.Money { var m core.Money; m.AddKnown(1); return m }(), Billed: func() core.Money { var m core.Money; m.AddKnown(0); return m }(), Subscription: true}, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := core.Worktree{Path: "/with", Usage: pairUsage(tc.pair)}
			r := fitTable(cols, []core.Worktree{w}, columnContext{now: at(0), ttl: 10 * time.Hour}, 0).legend().tableReasons
			if r.Cache != tc.wantCache || r.Overage != tc.wantOver {
				t.Fatalf("reasons = %+v, want cache=%v overage=%v", r, tc.wantCache, tc.wantOver)
			}
			out := captureStdout(t, func() { printCostLegend(costLegend{tableReasons: r}, colorNever, 0) })
			wantLines := 0
			if tc.wantCache {
				wantLines++
			}
			if tc.wantOver {
				wantLines++
			}
			if got := strings.Count(out, estimateLabel+" = "); got != wantLines {
				t.Fatalf("legend lines = %d, want %d:\n%s", got, wantLines, out)
			}
		})
	}
	t.Run("both", func(t *testing.T) {
		both := overageEst
		both.List = cacheEst
		w := core.Worktree{Path: "/with", Usage: pairUsage(both)}
		r := fitTable(cols, []core.Worktree{w}, columnContext{now: at(0), ttl: 10 * time.Hour}, 0).legend().tableReasons
		if !r.Cache || !r.Overage {
			t.Fatalf("reasons = %+v, want both", r)
		}
		if out := captureStdout(t, func() { printCostLegend(costLegend{tableReasons: r}, colorNever, 0) }); strings.Count(out, estimateLabel+" = ") != 2 {
			t.Fatalf("both-reasons legend must print 2 lines:\n%s", out)
		}
	})
}

func TestListCostJSONOmitsProvenUnknown(t *testing.T) {
	both := core.CostPair{Subscription: true}
	both.Billed.AddUnknown()
	both.List.AddUnknown()
	if got := listCostJSON(both); got != nil {
		t.Errorf("both-unknown listCost = %+v, want nil (omit the key)", got)
	}
	unproven := core.CostPair{}
	unproven.Billed.AddKnown(1)
	unproven.List.AddKnown(2)
	if got := listCostJSON(unproven); got != nil {
		t.Errorf("unproven listCost = %+v, want nil", got)
	}
	equal := core.CostPair{Subscription: true}
	equal.Billed.AddKnown(3)
	equal.List.AddKnown(3)
	if got := listCostJSON(equal); got != nil {
		t.Errorf("proven-equal listCost = %+v, want nil", got)
	}
	mixed := core.CostPair{Subscription: true, Billed: core.KnownZero()}
	mixed.List.AddUnknown()
	lc := listCostJSON(mixed)
	if lc == nil {
		t.Fatalf("known-billed/unknown-list listCost = nil, want explicit null")
	}
	raw, err := json.Marshal(lc)
	if err != nil {
		t.Fatalf("marshal listCost: %v", err)
	}
	if string(raw) != "null" {
		t.Errorf("listCost = %s, want null", raw)
	}
}

func TestStatusDetailBlock(t *testing.T) {
	with := core.Worktree{Path: "/with", Usage: fixtureUsage()}
	empty := core.Worktree{Path: "/empty"}
	other := core.Worktree{Path: "/other", Usage: fixtureUsage()}

	// No harness anywhere has events: the block is omitted.
	if out := captureStdout(t, func() { printStatusDetail([]core.Worktree{empty}, "/empty", at(0), colorNever, 0, nil) }); out != "" {
		t.Fatalf("block must be omitted when the repo has no usage:\n%s", out)
	}

	// The current worktree has events: a separated, titled block, then rows.
	out := captureStdout(t, func() { printStatusDetail([]core.Worktree{with, other}, "/with", at(0), colorNever, 0, nil) })
	if !strings.HasPrefix(out, "\ncurrent worktree") {
		t.Errorf("block must open with a blank line, then the identity row:\n%q", out)
	}
	for _, want := range []string{"current worktree", "active time", "MODEL", "↑ in", "↓ out", "↩ hit", "↪ write", "× miss", "● hit%", "deepseek-flash", "grok-4.3", "$4.00"} {
		if !strings.Contains(out, want) {
			t.Errorf("detail block missing %q:\n%s", want, out)
		}
	}
	// The summary labels keep their order above the breakdown grid.
	prev := 0
	for _, label := range []string{"\ncurrent worktree", "\nage", "\nactive time", "\ncost", "\nMODEL"} {
		i := strings.Index(out, label)
		if i < prev {
			t.Errorf("detail label %q out of order:\n%s", label, out)
		}
		prev = i
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("NoTTY detail block carried ANSI:\n%q", out)
	}

	// The repo has usage, but not in the current worktree: the note replaces rows.
	out = captureStdout(t, func() { printStatusDetail([]core.Worktree{empty, other}, "/empty", at(0), colorNever, 0, nil) })
	if !strings.Contains(out, "no agent usage recorded") {
		t.Errorf("empty current worktree must say so:\n%s", out)
	}
	if strings.Contains(out, "MODEL") {
		t.Errorf("empty current worktree must not print rows:\n%s", out)
	}
}

// TestStatusDetailTokenColumns pins the breakdown contract: one column per token
// metric, each headed by its glyph and label from detailTokenMeta, with every
// row's value in the matching column.
func TestStatusDetailTokenColumns(t *testing.T) {
	headers := columnHeaders(detailColumns())
	for i, d := range detailTokenMeta {
		if got, want := headers[3+i], d.glyph+" "+d.label; got != want {
			t.Errorf("token column %d header = %q, want %q", i, got, want)
		}
	}
	var u core.WorktreeUsage
	addSession(&u, "pi", []agent.UsageEvent{
		{At: at(0), Model: "m", Tokens: core.PromptTokens{Input: 5_300_000, Output: 732, CacheWrite5m: 714_800}, Cost: fptr(1)},
	}, pairPricer(func(e agent.UsageEvent) core.Money {
		var m core.Money
		m.AddKnown(*e.Cost)
		return m
	}))
	// in is the total prompt size (5.3M + 714.8k = 6.0M), not the uncached slice.
	if got, want := detailRows(&u, false)[0], []string{"m", "0s", "$1.00", "6.0M", "732", "-", "714.8k", "6.0M", "0.0%"}; !slices.Equal(got, want) {
		t.Errorf("detail row = %q, want %q", got, want)
	}
}

// TestStatusDetailTokenGlyphs pins the token group's glyph invariant: one
// display cell, text presentation (no U+FE0F). A 2-cell or color emoji overflows
// its box and clips the neighbouring label, and a fallback-font dingbat renders
// thin beside the bold header, so both classes are refused here, not at the
// terminal.
func TestStatusDetailTokenGlyphs(t *testing.T) {
	for _, d := range detailTokenMeta {
		if got := dispWidth(d.glyph); got != 1 {
			t.Errorf("%q glyph %q = %d cells, want 1", d.label, d.glyph, got)
		}
		if strings.ContainsRune(d.glyph, '\uFE0F') {
			t.Errorf("%q glyph %q carries U+FE0F; emoji presentation is not allowed", d.label, d.glyph)
		}
	}
}

// TestStatusDetailHitRateGuard pins the cache-hit invariant: a cache read always
// follows a cache build (uncached input or a write), so a model whose window
// records hits but no build is refused instead of read as a false 100%. The
// guard also keeps rounding from reaching 100%.
func TestStatusDetailHitRateGuard(t *testing.T) {
	cases := []struct {
		name   string
		tokens core.PromptTokens
		want   string
	}{
		{"hits without a build", core.PromptTokens{CacheRead: 3_800_000}, "unknown"},
		{"hits with a build", core.PromptTokens{Input: 1, CacheRead: 10_000_000}, "99.9%"},
		{"only output", core.PromptTokens{Output: 732}, "-"},
		{"no hits", core.PromptTokens{Input: 1000}, "0.0%"},
	}
	for _, c := range cases {
		if got := hitRateCell(&core.ModelUsage{Tokens: c.tokens}); got != c.want {
			t.Errorf("%s: hitRateCell = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestStatusDetailTokenRatios pins the summary's input:output ratios: every
// share divides the recorded output, so the group is additive (total = cached +
// uncached), and a worktree with no output shows no ratio rows at all — a ratio
// without a denominator is undefined.
func TestStatusDetailTokenRatios(t *testing.T) {
	// context = 5.3M + 4.0M + 0.7M = 10.0M; output = 0.5M.
	u := pricedTokens(core.PromptTokens{Input: 5_300_000, CacheRead: 4_000_000, CacheWrite5m: 700_000, Output: 500_000})
	rows := detailSummaryRows(core.Worktree{Path: "/wt", Usage: u}, at(0))
	want := [][]string{
		{"total in:out", "20.0:1"},
		{"cached in:out", "8.0:1"},
		{"uncached in:out", "12.0:1"},
	}
	got := rows[len(rows)-len(want):]
	for i := range want {
		if !slices.Equal(got[i], want[i]) {
			t.Errorf("ratio row %d = %q, want %q", i, got[i], want[i])
		}
	}
	if rows := detailSummaryRows(core.Worktree{Path: "/wt", Usage: pricedTokens(core.PromptTokens{Input: 1000})}, at(0)); len(rows) != 4 {
		t.Errorf("rows without output = %d, want 4 (ratio group hidden):\n%q", len(rows), rows)
	}
	if rows := tokenRatioRows(core.PromptTokens{Output: 100}, false); len(rows) != 0 {
		t.Errorf("output-only rows = %q, want hidden (no input context)", rows)
	}
}

// TestStatusInputOutputRatioJSON pins the machine contract: the key carries all
// three shares, and a worktree that recorded no output omits the key entirely.
func TestStatusInputOutputRatioJSON(t *testing.T) {
	tokens := core.PromptTokens{Input: 5_300_000, CacheRead: 4_000_000, CacheWrite5m: 700_000, Output: 500_000}
	out := captureStdout(t, func() {
		if err := printStatusJSON([]core.Worktree{
			{Path: "/ratio", Usage: pricedTokens(tokens)},
			{Path: "/no-output", Usage: pricedTokens(core.PromptTokens{Input: 1000})},
		}, at(0), 10*time.Hour, "/ratio"); err != nil {
			t.Errorf("printStatusJSON: %v", err)
		}
	})
	var got []jsonWorktree
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	r := got[0].InputOutputRatio
	if r == nil || r.Total != 20 || r.Cached != 8 || r.Uncached != 12 {
		t.Errorf("inputOutputRatio = %+v, want total=20 cached=8 uncached=12", r)
	}
	if got[1].InputOutputRatio != nil {
		t.Errorf("no-output worktree must omit inputOutputRatio, got %+v", got[1].InputOutputRatio)
	}
	if inputOutputRatioJSON(pricedTokens(core.PromptTokens{Output: 100})) != nil {
		t.Errorf("output-only worktree must omit inputOutputRatio")
	}
	if !strings.Contains(out, `"inputOutputRatio"`) {
		t.Errorf("JSON must name the key:\n%s", out)
	}
}

// TestInputOutputRatioRoundingDrift pins the documented bound (see
// jsonInputOutputRatio): the three shares divide one output, so
// total = cached + uncached holds before rounding, and after each field's
// independent 1e-6 trim the rounded values can differ by at most 1e-6.
// Repeating decimals are the adversarial mixes: they maximize trim error.
func TestInputOutputRatioRoundingDrift(t *testing.T) {
	for _, tc := range []struct {
		name string
		tk   core.PromptTokens
	}{
		{"thirds", core.PromptTokens{Input: 2, CacheRead: 1, Output: 3}},
		{"sevenths", core.PromptTokens{Input: 5, CacheRead: 2, CacheWrite5m: 3, Output: 7}},
		{"large", core.PromptTokens{Input: 1_000_003, CacheRead: 1_000_001, Output: 3_000_007}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := captureStdout(t, func() {
				if err := printStatusJSON([]core.Worktree{
					{Path: "/ratio", Usage: pricedTokens(tc.tk)},
				}, at(0), 10*time.Hour, "/ratio"); err != nil {
					t.Errorf("printStatusJSON: %v", err)
				}
			})
			var got []jsonWorktree
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatalf("invalid JSON: %v\n%s", err, out)
			}
			r := got[0].InputOutputRatio
			if r == nil {
				t.Fatal("ratios undefined, want defined")
			}
			// Compare in integer micro-units: the bound is exact in decimals,
			// and float64 representation would blur it by ~1e-16 relative.
			mu := func(v float64) int64 { return int64(math.Round(v * 1e6)) }
			drift := mu(r.Total) - (mu(r.Cached) + mu(r.Uncached))
			if drift < 0 {
				drift = -drift
			}
			if drift > 1 {
				t.Errorf("rounded drift %d micro-units exceeds 1e-6: %+v", drift, r)
			}
		})
	}
}

// TestSummaryFittedWidthEmpty pins the empty-rows guard: no rows means no
// value width, never a panic.
func TestSummaryFittedWidthEmpty(t *testing.T) {
	if got := summaryFittedWidth(nil, 80); got != 0 {
		t.Errorf("summaryFittedWidth(nil) = %d, want 0", got)
	}
	if got := summaryHiddenGroups(nil, 80); len(got) != 0 {
		t.Errorf("summaryHiddenGroups(nil) = %q, want empty", got)
	}
}

// TestCostLegendSplitsTableAndDetail pins the per-block ownership: table marks
// print under the table, detail marks under the breakdown, never crossed.
// TestCostLegendSplitsTableAndDetail pins the per-block ownership: table
// marks print under the table, detail marks under the breakdown, never crossed.
// When the current worktree is absent ("/elsewhere"), printStatusDetail is a
// no-op, so no detail legend is produced — the table legend stands alone.
func TestCostLegendSplitsTableAndDetail(t *testing.T) {
	now := at(0)
	env := sandbox(t)
	tableWT := core.Worktree{Path: filepath.Join(env.Home, "wt-table"), Usage: estimatedUsage()}
	cols := statusSchema(false, []core.Worktree{tableWT})
	l := fitTable(cols, []core.Worktree{tableWT}, columnContext{now: now, ttl: 10 * time.Hour}, 0).legend()
	if !l.tableReasons.Any() {
		t.Fatal("estimated table total must set tableReasons")
	}
	// The current worktree is not in the list, so printStatusDetail is a no-op.
	if out := captureStdout(t, func() { printStatusDetail([]core.Worktree{tableWT}, "/elsewhere", now, colorNever, 0, nil) }); out != "" {
		t.Fatalf("absent current worktree must print no detail block, got:\n%q", out)
	}
}

// TestStatusPartialJSONFlag pins the machine disclosure for partial totals:
// a tainted total carries partial:true, while a whole total omits the key.
func TestStatusPartialJSONFlag(t *testing.T) {
	var u core.WorktreeUsage
	addSession(&u, "pi", []agent.UsageEvent{{At: at(0), Model: "m", Cost: fptr(1)}}, pairPricer(func(e agent.UsageEvent) core.Money {
		var m core.Money
		if e.Cost != nil {
			m.AddKnown(*e.Cost)
		}
		return m
	}))
	markPartial(&u, map[string]bool{"pi": true})
	partial := core.Worktree{Path: "/partial", Usage: &u}
	whole := core.Worktree{Path: "/whole", Usage: fixtureUsage()}
	out := captureStdout(t, func() {
		if err := printStatusJSON([]core.Worktree{partial, whole}, at(0), 10*time.Hour, "/whole"); err != nil {
			t.Errorf("printStatusJSON: %v", err)
		}
	})
	var got []jsonWorktree
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	if !got[0].Partial {
		t.Error("partial total lost its flag")
	}
	if got[1].Partial {
		t.Error("whole total must not carry partial")
	}
	var raw []map[string]any
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	if raw[0]["partial"] != true {
		t.Errorf("partial key = %v, want true", raw[0]["partial"])
	}
	if _, ok := raw[1]["partial"]; ok {
		t.Error("whole total must omit the partial key")
	}
	// The loss reaches the harness and model levels too, not just the worktree.
	pi := got[0].Usage["pi"]
	if !pi.Partial {
		t.Error("harness partial flag lost")
	}
	if m := pi.Models["m"]; !m.Partial {
		t.Error("model partial flag lost")
	}
	if m := pi.Models["m"]; m.Cost != nil {
		t.Errorf("affected model cost = %v, want null (unknown)", *m.Cost)
	}
}

// TestStatusPartialDerivedValuesAreMarked pins the mixed-loss contract: readable
// values are lower-bound estimates, not exact, and every affected level says so.
func TestStatusPartialDerivedValuesAreMarked(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.jsonl")
	testutil.WriteFile(t, good, `{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","model":"m","usage":{"input":100,"output":10,"cacheRead":20,"cost":{"total":1}}}}
{"type":"message","timestamp":"2026-01-01T00:00:10Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":1}}}}
`, 0o644)
	idx := agent.SessionIndex{fs.Canonical(dir): {
		{Path: filepath.Join(dir, "missing.jsonl"), Harness: agent.PiAgent.Name},
		{Path: good, Harness: agent.PiAgent.Name},
	}}
	u, err := buildUsageForTest(dir, idx, nil, usage.Subscriptions{})
	if err == nil {
		t.Fatal("buildUsageForTest must report the unreadable session")
	}
	wt := core.Worktree{Path: dir, Usage: &u}
	if got := cellActive(wt, columnContext{}); got != "~10s" {
		t.Errorf("active = %q, want ~10s", got)
	}
	if got := cellCost(wt, columnContext{}); got != "unknown" {
		t.Errorf("cost = %q, want unknown", got)
	}
	wantRow := []string{"m", "~10s", "unknown", "~120", "~10", "~20", "unknown", "~100", "~16.7%"}
	if got := detailRows(&u, false)[0]; !slices.Equal(got, wantRow) {
		t.Errorf("detail row = %q, want %q", got, wantRow)
	}
	rows := detailSummaryRows(wt, at(0))
	wantRatios := [][]string{{"total in:out", "~12.0:1"}, {"cached in:out", "~2.0:1"}, {"uncached in:out", "~10.0:1"}}
	gotRatios := rows[len(rows)-len(wantRatios):]
	for i := range wantRatios {
		if !slices.Equal(gotRatios[i], wantRatios[i]) {
			t.Errorf("ratio row %d = %q, want %q", i, gotRatios[i], wantRatios[i])
		}
	}
	var j jsonWorktree
	j.InputOutputRatio = inputOutputRatioJSON(&u)
	applyUsageJSON(&j, &u)
	if !j.Partial || j.ActiveSeconds == nil || *j.ActiveSeconds != 10 {
		t.Fatalf("worktree JSON = %+v, want partial with activeSeconds 10", j)
	}
	pi := j.Usage[agent.PiAgent.Name]
	if !pi.Partial {
		t.Error("harness partial flag lost")
	}
	m := pi.Models["m"]
	if !m.Partial || m.Cost != nil || m.CacheHitRate == nil || m.CacheMissTokens == nil {
		t.Fatalf("model JSON = %+v, want partial, null cost, cache metrics", m)
	}
	if j.InputOutputRatio == nil || !j.InputOutputRatio.Partial {
		t.Fatalf("ratio JSON = %+v, want partial shares", j.InputOutputRatio)
	}
}

// TestLoadUsageKeepsAllUnreadable pins the disclosure fix: a worktree whose
// every session is unreadable keeps its usage so the loss reads as unknown
// with the partial flag, never as no usage.
func TestLoadUsageKeepsAllUnreadable(t *testing.T) {
	dir := t.TempDir()
	ws := workspace{wts: []core.Worktree{{Path: dir}}, idx: agent.SessionIndex{fs.Canonical(dir): {
		{Path: filepath.Join(dir, "missing.jsonl"), Harness: "pi"},
	}}}
	captureStderr(t, func() { _ = ws.loadUsage(nil, nowFunc()) })
	u := ws.wts[0].Usage
	if u == nil {
		t.Fatal("partial usage dropped: total loss reads as no usage")
	}
	if got := cellCost(ws.wts[0], columnContext{}); got != "unknown" {
		t.Errorf("cost = %q, want unknown", got)
	}
	if got := cellActive(ws.wts[0], columnContext{}); got != "unknown" {
		t.Errorf("active = %q, want unknown (not a measured 0s)", got)
	}
	var j jsonWorktree
	applyUsageJSON(&j, u)
	if !j.Partial {
		t.Error("partial flag lost on total loss")
	}
	if j.ActiveSeconds != nil {
		t.Errorf("activeSeconds = %v, want omitted on total loss", *j.ActiveSeconds)
	}
	if j.Usage != nil {
		t.Errorf("usage = %+v, want omitted on total loss", j.Usage)
	}
}

// routes each through the right pricer: Pi's own cost and Claude's tokens.
func TestBuildUsagePricesHarnesses(t *testing.T) {
	dir := t.TempDir()
	piFile := filepath.Join(dir, "pi.jsonl")
	testutil.WriteFile(t, piFile, `{"type":"message","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":1.5}}}}
`, 0o644)
	claudeFile := filepath.Join(dir, "claude.jsonl")
	testutil.WriteFile(t, claudeFile, `{"type":"assistant","timestamp":"2026-01-01T00:00:02Z","requestId":"r","message":{"id":"x","model":"m1","usage":{"input_tokens":100000,"output_tokens":0,"service_tier":"standard"}}}
`, 0o644)
	cat := testRates(t)
	wt := dir
	idx := agent.SessionIndex{fs.Canonical(wt): {
		{Path: piFile, Harness: "pi"},
		{Path: claudeFile, Harness: "claude"},
	}}
	u, err := buildUsageForTest(wt, idx, cat, usage.Subscriptions{})
	if err != nil {
		t.Fatalf("buildUsageForTest: %v", err)
	}
	if got := costPairCell(u.Harnesses["pi"].Cost); got != "$1.50" {
		t.Errorf("pi cost = %q, want $1.50", got)
	}
	// 100k input tokens at m1's standard input rate (1e-6).
	if got := costPairCell(u.Harnesses["claude"].Cost); got != "$0.10" {
		t.Errorf("claude cost = %q, want $0.10", got)
	}
}

// TestBuildUsageMissingCatalogIsUnknown pins graceful degradation: a Claude
// session priced without a catalog is unknown, never silently zero.
func TestBuildUsageMissingCatalogIsUnknown(t *testing.T) {
	dir := t.TempDir()
	claudeFile := filepath.Join(dir, "claude.jsonl")
	testutil.WriteFile(t, claudeFile, `{"type":"assistant","timestamp":"2026-01-01T00:00:02Z","requestId":"r","message":{"id":"x","model":"m1","usage":{"input_tokens":100,"service_tier":"standard"}}}
`, 0o644)
	idx := agent.SessionIndex{fs.Canonical(dir): {{Path: claudeFile, Harness: "claude"}}}
	u, err := buildUsageForTest(dir, idx, nil, usage.Subscriptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := costPairCell(u.Harnesses["claude"].Cost); got != "unknown" {
		t.Errorf("claude cost = %q, want unknown", got)
	}
}

func TestWorktreeCostMoney(t *testing.T) {
	if got := costPairCell((core.Worktree{}).Cost()); got != "-" {
		t.Errorf("eventless cost = %q, want -", got)
	}
	w := core.Worktree{Usage: fixtureUsage()}
	if got := costPairCell(w.Cost()); got != "$4.00" {
		t.Errorf("cost = %q, want $4.00", got)
	}
}

// TestWorktreeZeroCostIsKnown pins the design rule: a reported zero is a known
// $0.00, never unknown.
func TestWorktreeZeroCostIsKnown(t *testing.T) {
	var u core.WorktreeUsage
	addSession(&u, "pi", []agent.UsageEvent{{At: at(0), Model: "m"}}, pairPricer(func(agent.UsageEvent) core.Money {
		var m core.Money
		m.AddKnown(0)
		return m
	}))
	w := core.Worktree{Usage: &u}
	if got := costPairCell(w.Cost()); got != "$0.00" {
		t.Errorf("zero cost = %q, want $0.00", got)
	}
	if v := moneyJSONValue(w.Cost().Billed); v == nil || *v != 0 {
		t.Errorf("zero cost json = %v, want 0", v)
	}
}

// TestDetailBlockUnknownCost pins the unpriced breakdown row: a harness with
// events but no price reads "unknown", not "-" and not a number.
func TestDetailBlockUnknownCost(t *testing.T) {
	var u core.WorktreeUsage
	addSession(&u, "claude", []agent.UsageEvent{{At: at(0), Model: "claude-sonnet-4-6"}}, pairPricer(func(agent.UsageEvent) core.Money {
		var m core.Money
		m.AddUnknown()
		return m
	}))
	w := core.Worktree{Path: "/w", Usage: &u}
	out := captureStdout(t, func() { printStatusDetail([]core.Worktree{w}, "/w", at(0), colorNever, 0, nil) })
	if !strings.Contains(out, "unknown") {
		t.Errorf("unpriced detail row must read unknown:\n%s", out)
	}
	if !strings.Contains(out, "claude-sonnet-4-6") {
		t.Errorf("model row missing:\n%s", out)
	}
}

// TestCellActiveZeroSpanIsZeroSeconds pins the design rule: "-" is only for a
// worktree with no events. A point event spans zero time, which is a measured
// "0s", so real activity must not hide behind "-".
func TestCellActiveZeroSpanIsZeroSeconds(t *testing.T) {
	var u core.WorktreeUsage
	addSession(&u, "pi", []agent.UsageEvent{{At: at(0), Model: "m"}}, pairPricer(func(agent.UsageEvent) core.Money {
		var m core.Money
		m.AddKnown(0)
		return m
	}))
	if got := cellActive(core.Worktree{Path: "/w", Usage: &u}, columnContext{}); got != "0s" {
		t.Errorf("zero-span active time = %q, want 0s", got)
	}
	if got := cellActive(core.Worktree{Path: "/w"}, columnContext{}); got != "-" {
		t.Errorf("no-event active time = %q, want -", got)
	}
}

// TestCellAgeUnknownMark pins the absent-creation-mark contract: AGE reads "-"
// and the JSON age is null, never a real zero.
func TestCellAgeUnknownMark(t *testing.T) {
	now := at(0).Add(time.Hour)
	if got := cellAge(core.Worktree{}, columnContext{now: now}); got != "-" {
		t.Errorf("unknown creation mark age = %q, want -", got)
	}
	if got := ageSeconds(core.Worktree{}, now); got != nil {
		t.Errorf("unknown age seconds = %v, want nil", got)
	}
}

// TestBuildUsageUnionsOverlappingSessions pins the harness-level union across
// sessions: two concurrent sessions count one wall-clock span, not their sum.
func TestBuildUsageUnionsOverlappingSessions(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.jsonl")
	testutil.WriteFile(t, a, `{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":1}}}}
{"type":"message","timestamp":"2026-01-01T00:00:10Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":1}}}}
`, 0o644)
	b := filepath.Join(dir, "b.jsonl")
	testutil.WriteFile(t, b, `{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":1}}}}
{"type":"message","timestamp":"2026-01-01T00:00:20Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":1}}}}
`, 0o644)
	idx := agent.SessionIndex{fs.Canonical(dir): {{Path: a, Harness: "pi"}, {Path: b, Harness: "pi"}}}
	u, err := buildUsageForTest(dir, idx, nil, usage.Subscriptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Active(); got != 20*time.Second {
		t.Errorf("union active = %v, want 20s", got)
	}
}

// TestBuildUsageUnreadableSessionIsUnknown pins that an unreadable session
// makes the harness cost unknown without dropping the sessions that did load.
func TestBuildUsageUnreadableSessionIsUnknown(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.jsonl")
	testutil.WriteFile(t, good, `{"type":"message","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":1.5}}}}
`, 0o644)
	spanned := filepath.Join(dir, "spanned.jsonl")
	testutil.WriteFile(t, spanned, `{"type":"message","timestamp":"2026-01-01T00:00:10Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":1}}}}
{"type":"message","timestamp":"2026-01-01T00:00:20Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":1}}}}
`, 0o644)
	idx := agent.SessionIndex{fs.Canonical(dir): {
		{Path: filepath.Join(dir, "missing.jsonl"), Harness: "pi"},
		{Path: good, Harness: "pi"},
		{Path: spanned, Harness: "pi"},
	}}
	u, err := buildUsageForTest(dir, idx, nil, usage.Subscriptions{})
	if err == nil {
		t.Fatal("buildUsageForTest must report the unreadable session")
	}
	if got := costPairCell(u.Cost()); got != "unknown" {
		t.Errorf("cost = %q, want unknown", got)
	}
	if got := u.Active(); got != 10*time.Second {
		t.Errorf("active = %v, want 10s: a later session must survive the error", got)
	}
}

// TestPartialProvenHarnessCell pins the unknown/unknown collapse: a proven
// subscription harness marked partial renders as "unknown", not "unknown/unknown".
func TestPartialProvenHarnessCell(t *testing.T) {
	sandbox(t)
	u := piUsageOne(t, piProviderLine("openai-codex", 10))
	markPartial(&u, map[string]bool{"pi": true})
	wt := core.Worktree{Path: "/test", Usage: &u}
	if got := cellCost(wt, columnContext{}); got != "unknown" {
		t.Errorf("cost = %q, want unknown", got)
	}
}

// TestStatusPartialZeroStaysUnknown pins unknown != zero: when a lost total has
// no readable token or span count, the cell must not read an approximate zero.
func TestStatusPartialZeroStaysUnknown(t *testing.T) {
	m := &core.ModelUsage{Partial: true, Cost: core.CostPair{Billed: core.KnownZero()}}
	if got := totalInputCell(m); got != "unknown" {
		t.Errorf("in = %q, want unknown", got)
	}
	if got := tokenCount(m, core.TierOutput); got != "unknown" {
		t.Errorf("out = %q, want unknown", got)
	}
	if got := missCount(m); got != "unknown" {
		t.Errorf("miss = %q, want unknown", got)
	}
	if got := hitRateCell(m); got != "unknown" {
		t.Errorf("hit%% = %q, want unknown", got)
	}
	rows := detailRows(&core.WorktreeUsage{Harnesses: map[string]*core.HarnessUsage{
		"pi": {Models: map[string]*core.ModelUsage{"m": m}},
	}}, false)
	if got := rows[0][1]; got != "unknown" {
		t.Errorf("model time = %q, want unknown", got)
	}
	if rows := tokenRatioRows(core.PromptTokens{}, true); len(rows) != len(detailRatioMeta) || rows[0][1] != "unknown" {
		t.Errorf("partial undefined ratios = %q, want unknown rows", rows)
	}
}

// TestStatusPartialLegendNeedsRenderedMarker pins the anti-dangle rule: a total
// loss renders "unknown", not "~", so no legend explains a missing marker.
func TestStatusPartialLegendNeedsRenderedMarker(t *testing.T) {
	lost := core.Worktree{Path: "/lost", Usage: &core.WorktreeUsage{Partial: true}}
	if anyPartialActive([]core.Worktree{lost}) {
		t.Error("a total loss must not claim a partial ACTIVE marker")
	}
	lostWts := []core.Worktree{lost}
	lostCols := statusSchema(false, lostWts)
	lostLegend := fitTable(lostCols, lostWts, columnContext{now: at(0)}, 0).legend()
	if lostLegend.partial {
		t.Error("table legend must not print a partial clause without a marker")
	}
	if got := captureStdout(t, func() { printCostLegend(lostLegend, colorNever, 0) }); strings.Contains(got, partialLabel) {
		t.Errorf("table legend printed a dangling partial clause:\n%s", got)
	}
	lostFit := fitDetailBlock(lost, at(0), 0)
	if lostFit.partial {
		t.Error("detail legend must not print a partial clause without a marker")
	}
	if got := captureStdout(t, func() { printDetailLegend(usage.EstimateReasons{}, false, lostFit.partial, false, colorNever, 0) }); strings.Contains(got, partialLabel) {
		t.Errorf("detail legend printed a dangling partial clause:\n%s", got)
	}

	mixed := core.Worktree{Path: "/mixed", Usage: &core.WorktreeUsage{
		Partial: true,
		Harnesses: map[string]*core.HarnessUsage{"pi": {
			Partial: true,
			Spans:   []core.Span{{Start: at(0), End: at(10)}},
			Models: map[string]*core.ModelUsage{"m": {
				Partial: true,
				Spans:   []core.Span{{Start: at(0), End: at(10)}},
			}},
		}},
	}}
	mixedWts := []core.Worktree{mixed}
	if !anyPartialActive(mixedWts) {
		t.Error("a readable partial span must claim the ACTIVE marker")
	}
	mixedCols := statusSchema(false, mixedWts)
	mixedLegend := fitTable(mixedCols, mixedWts, columnContext{now: at(0)}, 0).legend()
	if !mixedLegend.partial {
		t.Error("table legend must explain the rendered partial marker")
	}
	if got := captureStdout(t, func() { printCostLegend(mixedLegend, colorNever, 0) }); !strings.Contains(got, partialLabel) {
		t.Errorf("table legend missing the partial clause:\n%s", got)
	}
	mixedFit := fitDetailBlock(mixed, at(0), 0)
	if !mixedFit.partial {
		t.Error("detail legend must explain the rendered partial marker")
	}
	if got := captureStdout(t, func() { printDetailLegend(usage.EstimateReasons{}, false, mixedFit.partial, false, colorNever, 0) }); !strings.Contains(got, partialLabel) {
		t.Errorf("detail legend missing the partial clause:\n%s", got)
	}
}

// TestStatusPartialDetailLegendCoversTokenAndRatioMarkers pins the other detail
// marker sources: a partial token cell and a partial ratio row each need the
// legend even when no readable span exists.
func TestStatusPartialDetailLegendCoversTokenAndRatioMarkers(t *testing.T) {
	cases := map[string]core.PromptTokens{
		"token": {Input: 1},
		"ratio": {Input: 1, Output: 1},
	}
	for name, tokens := range cases {
		t.Run(name, func(t *testing.T) {
			u := core.WorktreeUsage{Partial: true, Harnesses: map[string]*core.HarnessUsage{"pi": {
				Partial: true,
				Models: map[string]*core.ModelUsage{"m": {
					Partial: true,
					Tokens:  tokens,
				}},
			}}}
			w := core.Worktree{Path: "/wt", Usage: &u}
			if f := fitDetailBlock(w, at(0), 0); !f.partial {
				t.Errorf("detail legend missing a rendered %s marker", name)
			}
		})
	}
}

// TestStatusPartialZeroSecondsJSONStaysQualified pins the machine contract for a
// partial harness or model whose readable activity is zero: activeSeconds:0 is
// kept, and partial:true marks it as a lower bound.
func TestStatusPartialZeroSecondsJSONStaysQualified(t *testing.T) {
	u := core.WorktreeUsage{Partial: true, Harnesses: map[string]*core.HarnessUsage{"pi": {
		Partial: true,
		Models: map[string]*core.ModelUsage{"m": {
			Partial: true,
			Cost:    core.CostPair{Billed: core.KnownZero()},
		}},
	}}}
	var j jsonWorktree
	applyUsageJSON(&j, &u)
	if !j.Partial || j.ActiveSeconds == nil || *j.ActiveSeconds != 0 {
		t.Fatalf("worktree JSON = %+v, want partial with activeSeconds 0", j)
	}
	h := j.Usage["pi"]
	if !h.Partial || h.ActiveSeconds != 0 {
		t.Errorf("harness JSON = %+v, want partial with activeSeconds 0", h)
	}
	m := h.Models["m"]
	if !m.Partial || m.ActiveSeconds != 0 {
		t.Errorf("model JSON = %+v, want partial with activeSeconds 0", m)
	}
}

// TestStatusJSONTiers pins the machine contract for the per-tier breakdown: a
// model with recorded tokens carries a tiers map with the exact counts and the
// billed/list cost keys the table shows, so a consumer can read the same
// breakdown without parsing the table.
func TestStatusJSONTiers(t *testing.T) {
	var u core.WorktreeUsage
	price := usage.UsagePricer(agent.Agent{Name: "pi"}, nil, usage.Subscriptions{}, nil)
	addSession(&u, "pi", []agent.UsageEvent{{
		At: at(0), Model: "m", Cost: fptr(0.30),
		Tokens:   core.PromptTokens{Input: 1000, Output: 500, CacheRead: 2000, CacheWrite5m: 100},
		TierCost: &agent.TokenCosts{Input: fptr(0.10), Output: fptr(0.15), CacheRead: fptr(0.04), CacheWrite: fptr(0.01)},
	}}, price)
	w := core.Worktree{Path: "/w", Usage: &u}
	out := captureStdout(t, func() {
		if err := printStatusJSON([]core.Worktree{w}, at(0), 10*time.Hour, "/w"); err != nil {
			t.Errorf("printStatusJSON: %v", err)
		}
	})
	var got []jsonWorktree
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	tiers := got[0].Usage["pi"].Models["m"].Tiers
	if len(tiers) != int(core.NumTiers) {
		t.Fatalf("tiers = %d keys, want %d\n%s", len(tiers), core.NumTiers, out)
	}
	if in := tiers["input"]; in.Tokens == nil || *in.Tokens != 1000 || in.Cost == nil || *in.Cost != 0.10 {
		t.Errorf("input tier = %+v, want 1000 tokens @ 0.10", in)
	}
	if cw := tiers["cacheWrite"]; cw.Tokens == nil || *cw.Tokens != 100 {
		t.Errorf("cacheWrite tier = %+v, want 100 tokens", cw)
	}
	if got := tiers["cacheRead"].Tokens; got == nil || *got != 2000 {
		t.Errorf("cacheRead tokens = %v, want 2000", got)
	}
	m := got[0].Usage["pi"].Models["m"]
	if m.CacheMissTokens == nil || *m.CacheMissTokens != 1100 {
		t.Errorf("cacheMissTokens = %v, want 1100", m.CacheMissTokens)
	}
	if m.CacheHitRate == nil || *m.CacheHitRate != 0.645161 {
		t.Errorf("cacheHitRate = %v, want 0.645161", m.CacheHitRate)
	}
}

// TestStatusJSONCacheMetricsOmitted pins when the derived cache keys are absent:
// a model with no prompt tokens omits both, and a model whose hits have no
// recorded build omits only the rate, so the contract never carries a 100%.
func TestStatusJSONCacheMetricsOmitted(t *testing.T) {
	var u core.WorktreeUsage
	price := usage.UsagePricer(agent.Agent{Name: "pi"}, nil, usage.Subscriptions{}, nil)
	addSession(&u, "pi", []agent.UsageEvent{
		{At: at(0), Model: "notokens", Cost: fptr(0.10)},
		{At: at(0), Model: "outputonly", Cost: fptr(0.10), Tokens: core.PromptTokens{Output: 500}},
		{At: at(0), Model: "nobuild", Cost: fptr(0.10), Tokens: core.PromptTokens{CacheRead: 5000}},
	}, price)
	w := core.Worktree{Path: "/w", Usage: &u}
	out := captureStdout(t, func() {
		if err := printStatusJSON([]core.Worktree{w}, at(0), 10*time.Hour, "/w"); err != nil {
			t.Errorf("printStatusJSON: %v", err)
		}
	})
	var got []jsonWorktree
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	models := got[0].Usage["pi"].Models
	for _, name := range []string{"notokens", "outputonly"} {
		if m := models[name]; m.CacheMissTokens != nil || m.CacheHitRate != nil {
			t.Errorf("%s: cache metrics present without prompt tokens: %+v", name, m)
		}
	}
	if m := models["nobuild"]; m.CacheMissTokens == nil || *m.CacheMissTokens != 0 || m.CacheHitRate != nil {
		t.Errorf("nobuild = %+v, want miss 0 and no rate", m)
	}
}

// TestStatusJSONCacheKeysConsumer pins the raw machine keys a consumer reads:
// a token-bearing model carries tiers/cacheMissTokens/cacheHitRate, a model
// with no tokens omits all three, and hits without a build keep the miss
// count but omit the rate, so no consumer ever reads a false 100%.
func TestStatusJSONCacheKeysConsumer(t *testing.T) {
	var u core.WorktreeUsage
	price := usage.UsagePricer(agent.Agent{Name: "pi"}, nil, usage.Subscriptions{}, nil)
	addSession(&u, "pi", []agent.UsageEvent{
		{At: at(0), Model: "withtokens", Cost: fptr(0.30), Tokens: core.PromptTokens{Input: 1000, CacheRead: 2000}},
		{At: at(0), Model: "notokens", Cost: fptr(0.10)},
		{At: at(0), Model: "nobuild", Cost: fptr(0.10), Tokens: core.PromptTokens{CacheRead: 5000}},
	}, price)
	w := core.Worktree{Path: "/w", Usage: &u}
	out := captureStdout(t, func() {
		if err := printStatusJSON([]core.Worktree{w}, at(0), 10*time.Hour, "/w"); err != nil {
			t.Errorf("printStatusJSON: %v", err)
		}
	})
	var raw []map[string]any
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	models := raw[0]["usage"].(map[string]any)["pi"].(map[string]any)["models"].(map[string]any)
	// Tier keys are the SSOT names, so a rename moves both sides together.
	wantTiers := map[string]bool{}
	for _, k := range core.TierJSONKeys {
		wantTiers[k] = true
	}
	with := models["withtokens"].(map[string]any)
	if tiers, ok := with["tiers"].(map[string]any); !ok {
		t.Errorf("withtokens tiers missing:\n%s", out)
	} else {
		for k := range tiers {
			if !wantTiers[k] {
				t.Errorf("tiers key %q not in core.TierJSONKeys", k)
			}
		}
		for k := range wantTiers {
			if _, ok := tiers[k]; !ok {
				t.Errorf("tiers key %q missing", k)
			}
		}
	}
	for _, k := range []string{"cacheMissTokens", "cacheHitRate"} {
		if _, ok := with[k]; !ok {
			t.Errorf("withtokens %s missing", k)
		}
	}
	bare := models["notokens"].(map[string]any)
	for _, k := range []string{"tiers", "cacheMissTokens", "cacheHitRate"} {
		if _, ok := bare[k]; ok {
			t.Errorf("notokens must omit %s", k)
		}
	}
	nobuild := models["nobuild"].(map[string]any)
	if _, ok := nobuild["cacheMissTokens"]; !ok {
		t.Error("nobuild must keep cacheMissTokens")
	}
	if _, ok := nobuild["cacheHitRate"]; ok {
		t.Error("nobuild must omit cacheHitRate (hits with no build)")
	}
}

// TestListColumnFollowsTheData pins the data-dependent schema: the LIST column
// exists only when a row carries a list price, each row's cell is that row's own
// list price or a dash, and the billed COST cell never packs the pair.
func TestListColumnFollowsTheData(t *testing.T) {
	proven := core.Worktree{Path: "/sub", Usage: subscriptionUsage(at(0), 41.20)}
	metered := core.Worktree{Path: "/pay", Usage: fixtureUsage()}
	with, without := statusSchema(false, []core.Worktree{proven, metered}), statusSchema(false, []core.Worktree{metered})
	if !slices.Contains(columnHeaders(with), colList.header) {
		t.Errorf("a proven subscription must add the LIST column: %v", columnHeaders(with))
	}
	if slices.Contains(columnHeaders(without), colList.header) {
		t.Errorf("a table of single prices must not carry a LIST column: %v", columnHeaders(without))
	}
	if cols, _ := detailSchema(proven.Usage); !slices.Contains(columnHeaders(cols), colList.header) {
		t.Errorf("a model list price must add the breakdown's LIST column: %v", columnHeaders(cols))
	}
	if got := cellCost(proven, columnContext{}); got != "$0.00" {
		t.Errorf("proven billed cell = %q, want $0.00", got)
	}
	if got := cellList(proven, columnContext{}); got != "$41.20" {
		t.Errorf("proven list cell = %q, want $41.20", got)
	}
	if got := cellList(metered, columnContext{}); got != "-" {
		t.Errorf("metered list cell = %q, want -", got)
	}
}

// subscriptionUsage is one priced worktree whose pair proves a subscription:
// billed $0 metered $list, so the LIST column has a value to carry.
func subscriptionUsage(now time.Time, list float64) *core.WorktreeUsage {
	var u core.WorktreeUsage
	addSession(&u, "pi", []agent.UsageEvent{{At: now, Model: "m"}}, func(agent.UsageEvent) usage.PricedEvent {
		var l, billed core.Money
		l.AddKnown(list)
		billed.AddKnown(0)
		return usage.NewPricedEvent(core.CostPair{List: l, Billed: billed, Subscription: true})
	})
	return &u
}

// TestTiersJSONSubscriptionListCost pins the tier-level list contract: a proven
// subscription tier carries both its priced $0 billed cost and its list price,
// while an unproven tier omits listCost even when its list side is priced.
func TestTiersJSONSubscriptionListCost(t *testing.T) {
	var m core.ModelUsage
	m.Tokens = core.PromptTokens{Input: 100}
	m.Tiers[core.TierInput].Billed = core.KnownZero()
	m.Tiers[core.TierInput].List.AddKnown(0.30)
	m.Tiers[core.TierInput].Subscription = true
	m.Tiers[core.TierOutput].List.AddKnown(0.50)

	out := tiersJSON(m.Tokens, m.Tiers)
	in, ok := out["input"]
	if !ok {
		t.Fatalf("input tier missing: %+v", out)
	}
	if in.Cost == nil || *in.Cost != 0 {
		t.Errorf("input cost = %v, want the proven 0", in.Cost)
	}
	if in.ListCost == nil || in.ListCost.v == nil || *in.ListCost.v != 0.30 {
		t.Errorf("input listCost = %+v, want 0.30", in.ListCost)
	}
	if o, ok := out["output"]; !ok {
		t.Fatalf("output tier missing: %+v", out)
	} else if o.ListCost != nil {
		t.Errorf("unproven output listCost = %+v, want nil", o.ListCost)
	}
}

// TestHitRateCappedBelowOne pins the no-false-100% cap: a window that rounds to
// a full cache share is clipped at maxHitRate, so its percent and its machine
// rate stay below 1.
func TestHitRateCappedBelowOne(t *testing.T) {
	tokens := core.PromptTokens{CacheRead: 2_000_000, Input: 1}
	rate, ok := tokens.HitRate()
	if !ok {
		t.Fatal("hitRate undefined for a window with a build")
	}
	if rate > core.MaxHitRate {
		t.Errorf("hitRate = %v, want <= %v", rate, core.MaxHitRate)
	}
	if got := usage.FormatPercent(rate); got != "99.9%" {
		t.Errorf("usage.FormatPercent(%v) = %q, want 99.9%%", rate, got)
	}
	_, ratePtr := cacheJSON(tokens)
	if ratePtr == nil {
		t.Fatal("cacheJSON rate missing")
	}
	if *ratePtr >= 1 {
		t.Errorf("cacheJSON rate = %v, want < 1", *ratePtr)
	}
}

// TestStatusDetailTokenLegendOnlyWithTokens pins the anti-dangle rule at the
// detail block: the token legend prints only when a model actually recorded
// tokens, never beside a breakdown whose token cells are all dashes.
func TestStatusDetailTokenLegendOnlyWithTokens(t *testing.T) {
	costOnly := core.WorktreeUsage{Harnesses: map[string]*core.HarnessUsage{
		"pi": {Models: map[string]*core.ModelUsage{"m": {Cost: core.CostPair{Billed: core.KnownZero()}}}},
	}}
	withTokens := core.WorktreeUsage{Harnesses: map[string]*core.HarnessUsage{
		"pi": {Models: map[string]*core.ModelUsage{"m": {Cost: core.CostPair{Billed: core.KnownZero()}, Tokens: core.PromptTokens{Input: 100}}}},
	}}
	costOut := captureStdout(t, func() {
		printStatusDetail([]core.Worktree{{Path: "/w", Usage: &costOnly}}, "/w", at(0), colorNever, 0, nil)
	})
	if strings.Contains(costOut, tokenLegendTitle) {
		t.Errorf("cost-only detail must not print the token legend:\n%s", costOut)
	}
	tokOut := captureStdout(t, func() {
		printStatusDetail([]core.Worktree{{Path: "/w", Usage: &withTokens}}, "/w", at(0), colorNever, 0, nil)
	})
	if !strings.Contains(tokOut, tokenLegendTitle) {
		t.Errorf("token-bearing detail must print the token legend:\n%s", tokOut)
	}
}

// TestCorruptCauseWarnsOnceAcrossSessions pins the once-per-cause contract: the
// same corrupt count repeated across separate worktrees warns once, not once
// per worktree, while a distinct cause keeps its own line. Only the report-level
// dedupe can collapse identical causes from different worktrees, so removing it
// floods stderr here.
func TestCorruptCauseWarnsOnceAcrossSessions(t *testing.T) {
	sandbox(t)
	pinRates(t)
	repo := nativeRepo(t)
	cause := `{"input_tokens":-5,"output_tokens":10}`
	for _, branch := range []string{"wt-a", "wt-b"} {
		wt := filepath.Join(filepath.Dir(repo), branch)
		testutil.GitWorktreeAdd(t, repo, wt, branch, "main")
		seedSubscriptionSession(t, wt, "corrupt-"+branch, cause)
	}
	distinct := filepath.Join(filepath.Dir(repo), "wt-distinct")
	testutil.GitWorktreeAdd(t, repo, distinct, "wt-distinct", "main")
	seedSubscriptionSession(t, distinct, "corrupt-distinct",
		`{"input_tokens":1000,"output_tokens":10,"server_tool_use":{"web_search_requests":-3}}`)

	out, stderr, rc := runWTM(t, repo, nil, "status")
	if rc != 0 {
		t.Fatalf("status exit %d: %s", rc, stderr)
	}
	for causeText, want := range map[string]int{"token input: negative": 1, "webSearch: negative": 1} {
		if n := strings.Count(stderr, causeText); n != want {
			t.Errorf("warnings for %q = %d, want %d\n%s", causeText, n, want, stderr)
		}
	}
	if !strings.Contains(out, "unknown") {
		t.Errorf("corrupt count must read unknown:\n%s", out)
	}
}

// detailModelCells returns the detail grid row's cells for one model, in
// display order: MODEL TIME COST, then the token group (in, out, hit, write,
// miss, hit%). Unbounded output (no COLUMNS, no TTY) renders the full grid and
// no LIST column for an unproven fixture, so the row shape is stable here.
func detailModelCells(t *testing.T, out, model string) []string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == model {
			return fields
		}
	}
	t.Fatalf("detail model row missing for %q:\n%s", model, out)
	return nil
}

// TestClaudeCorruptCounts pins the corrupt-count contract: a rejected class
// never renders or serializes, only its tier reads unknown, and the derived
// cost and ratios go unknown rather than understated. The fixture lists
// above-200k rates, so a corrupt prompt class also hides the context that
// selects them: every tier cost reads unknown while its valid token count stays.
func TestClaudeCorruptCounts(t *testing.T) {
	for _, tc := range []struct {
		name, usage, cause string
		input              any
		cacheRead, write   bool
	}{
		{"input", `{"input_tokens":1000000000001,"output_tokens":10}`, "above", nil, false, false},
		{"cache", `{"input_tokens":1000,"output_tokens":10,"cache_read_input_tokens":-5}`, "negative", float64(1000), true, false},
		{"write", `{"input_tokens":1000,"output_tokens":10,"cache_creation":{"ephemeral_5m_input_tokens":-1,"ephemeral_1h_input_tokens":1000}}`, "negative", float64(1000), false, true},
		{"flatWrite", `{"input_tokens":1000,"output_tokens":10,"cache_creation_input_tokens":-5}`, "negative", float64(1000), false, true},
		{"flatWriteTotal", `{"input_tokens":1000,"output_tokens":10,"cache_creation_input_tokens":1000000000001,"cache_creation":{"ephemeral_5m_input_tokens":600000000000,"ephemeral_1h_input_tokens":400000000001}}`, "above", float64(1000), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sandbox(t)
			pinRates(t)
			repo := nativeRepo(t)
			seedSubscriptionSession(t, repo, "corrupt-"+tc.name, tc.usage)

			out, stderr, rc := runWTM(t, repo, nil, "status")
			if rc != 0 {
				t.Fatalf("status exit %d: %s", rc, stderr)
			}
			cells := detailModelCells(t, out, "claude-sonnet-4-6")
			// The affected class reads unknown in its own grid cells, independent
			// of the cost cell, so a rejected count can neither render exactly nor
			// hide behind an unrelated "unknown".
			if cells[2] != "unknown" {
				t.Errorf("model cost cell = %q, want unknown\n%s", cells[2], out)
			}
			if cells[3] != "unknown" || cells[4] != "10" {
				t.Errorf("model token cells = %#v, want in=unknown out=10", cells[3:5])
			}
			if tc.cacheRead && cells[5] != "unknown" {
				t.Errorf("cache-hit cell = %q, want unknown", cells[5])
			}
			if tc.write && cells[6] != "unknown" {
				t.Errorf("cache-write cell = %q, want unknown", cells[6])
			}
			if !strings.Contains(stderr, "token") || !strings.Contains(stderr, tc.cause) {
				t.Errorf("stderr misses the count cause:\n%s", stderr)
			}

			rows := subscriptionStatus(t, repo)
			model := subscriptionObject(t, subscriptionObject(t, subscriptionObject(t, subscriptionObject(t, rows[0]["usage"])["claude"])["models"])["claude-sonnet-4-6"])
			if v, present := model["cost"]; !present || v != nil {
				t.Errorf("model cost = %#v (present %v), want explicit null", v, present)
			}
			tiers := subscriptionObject(t, model["tiers"])
			checkTier := func(name string, tokens any) {
				t.Helper()
				got := subscriptionObject(t, tiers[name])
				if v, present := got["tokens"]; !present || v != tokens {
					t.Errorf("%s tier tokens = %#v (present %v), want %#v", name, v, present, tokens)
				}
				if v, present := got["cost"]; !present || v != nil {
					t.Errorf("%s tier cost = %#v (present %v), want explicit null", name, v, present)
				}
			}
			checkTier("input", tc.input)
			checkTier("output", float64(10))
			for _, c := range []struct {
				check bool
				tier  string
			}{{tc.cacheRead, "cacheRead"}, {tc.write, "cacheWrite"}} {
				if c.check {
					checkTier(c.tier, nil)
				}
			}
			if _, present := model["cacheMissTokens"]; present {
				t.Errorf("cacheMissTokens = %v, want omitted for a corrupt prompt side", model["cacheMissTokens"])
			}
			if _, present := rows[0]["inputOutputRatio"]; present {
				t.Error("inputOutputRatio must be omitted when a token class is corrupt")
			}
		})
	}
}

// TestStatusJSONInvalidCatalogWarns: the shipped binary in --json mode must warn
// on stderr for a corrupt catalog and never price it into the JSON.
func TestStatusJSONInvalidCatalogWarns(t *testing.T) {
	rates := filepath.Join(sandbox(t).Home, "rates.json")
	testutil.WriteFile(t, rates, invalidRates, 0o644)
	writeClaudeAccount(t, "stripe_subscription", "2025-01-01T00:00:00Z")
	repo := nativeRepo(t)
	seedSubscriptionSession(t, repo, "session", `{"input_tokens":100000}`)
	stdout, stderr, rc := runWTM(t, repo, []string{"WTM_RATES=" + rates}, "status", "--json")
	if rc != 0 {
		t.Fatalf("status exit %d: %s", rc, stderr)
	}
	if !strings.Contains(stderr, "claude-sonnet-4-6.standard.input") || !strings.Contains(stderr, "negative") {
		t.Errorf("stderr misses the catalog cause:\n%s", stderr)
	}
	if v, present := statusRows(t, stdout)[0]["listCost"]; !present || v != nil {
		t.Errorf("listCost = %v (present %v), want explicit null: corrupt rates cannot price", v, present)
	}
}

// TestStatusJSONMalformedExactRateStaysUnknown pins the exact-row contract: a
// malformed figure in an exact catalog row must read unknown and warn, never be
// priced from that row's alias name, while the row's valid sibling figures keep
// pricing exactly. Both malformed shapes count: a wrong JSON type, and a number
// this build cannot hold.
func TestStatusJSONMalformedExactRateStaysUnknown(t *testing.T) {
	for _, tc := range []struct{ name, figure, cause string }{
		{"wrong JSON type", `"oops"`, "not a number"},
		{"number out of range", "1e400", "number out of range"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rates := filepath.Join(sandbox(t).Home, "rates.json")
			// The alias row m prices input at 0.001, so a borrowed alias price
			// would show as 0.10 for 100 input tokens.
			body := `{"vendor/m":{"input_cost_per_token":` + tc.figure +
				`,"output_cost_per_token":0.001},"m":{"input_cost_per_token":0.001,"output_cost_per_token":0.001}}`
			testutil.WriteFile(t, rates, body, 0o644)
			writeClaudeAccount(t, "stripe_subscription", "2025-01-01T00:00:00Z")
			repo := nativeRepo(t)
			seedClaudeModelSession(t, repo, "session", "vendor/m", `{"input_tokens":100,"output_tokens":10}`)
			stdout, stderr, rc := runWTM(t, repo, []string{"WTM_RATES=" + rates}, "status", "--json")
			if rc != 0 {
				t.Fatalf("status exit %d: %s", rc, stderr)
			}
			if !strings.Contains(stderr, "vendor/m.input_cost_per_token") || !strings.Contains(stderr, tc.cause) {
				t.Errorf("stderr must name the malformed field and %q:\n%s", tc.cause, stderr)
			}
			row := statusRows(t, stdout)[0]
			if v, present := row["listCost"]; !present || v != nil {
				t.Errorf("listCost = %v (present %v), want explicit null: a malformed rate cannot be exact", v, present)
			}
			model := subscriptionObject(t, subscriptionObject(t, subscriptionObject(t,
				subscriptionObject(t, row["usage"])["claude"])["models"])["vendor/m"])
			if v, present := model["listCost"]; !present || v != nil {
				t.Errorf("model listCost = %v (present %v), want explicit null: the alias must not substitute", v, present)
			}
			tiers := subscriptionObject(t, model["tiers"])
			if in := subscriptionObject(t, tiers["input"]); in["tokens"] != float64(100) || in["listCost"] != nil {
				t.Errorf("input tier = %+v, want 100 tokens and an unknown list price, not the alias 0.10", in)
			}
			if out := subscriptionObject(t, tiers["output"]); out["listCost"] != 0.01 {
				t.Errorf("output tier = %+v, want the valid sibling to keep its exact list price 0.01", out)
			}
		})
	}
}

// TestStatusJSONAllMalformedExactRateStaysUnknown pins the no-sibling shape of
// the exact-row contract: a vendor-qualified exact row whose stated figures are
// all unreadable must stay an exact model with unknown classes, so an alias row
// cannot silently supply its price. The alias m prices input at 0.001, so a
// silent substitution would show 0.10 for 100 input tokens.
func TestStatusJSONAllMalformedExactRateStaysUnknown(t *testing.T) {
	rates := filepath.Join(sandbox(t).Home, "rates.json")
	body := `{"vendor/m":{"input_cost_per_token":"oops"},"m":{"input_cost_per_token":0.001,"output_cost_per_token":0.001}}`
	testutil.WriteFile(t, rates, body, 0o644)
	writeClaudeAccount(t, "stripe_subscription", "2025-01-01T00:00:00Z")
	repo := nativeRepo(t)
	seedClaudeModelSession(t, repo, "session", "vendor/m", `{"input_tokens":100,"output_tokens":10}`)
	stdout, stderr, rc := runWTM(t, repo, []string{"WTM_RATES=" + rates}, "status", "--json")
	if rc != 0 {
		t.Fatalf("status exit %d: %s", rc, stderr)
	}
	if !strings.Contains(stderr, "vendor/m.input_cost_per_token") || !strings.Contains(stderr, "not a number") {
		t.Errorf("stderr must name the malformed field and its cause:\n%s", stderr)
	}
	row := statusRows(t, stdout)[0]
	if v, present := row["listCost"]; !present || v != nil {
		t.Errorf("listCost = %v (present %v), want explicit null: the corrupt exact row must block alias pricing", v, present)
	}
	model := subscriptionObject(t, subscriptionObject(t, subscriptionObject(t,
		subscriptionObject(t, row["usage"])["claude"])["models"])["vendor/m"])
	if v, present := model["listCost"]; !present || v != nil {
		t.Errorf("model listCost = %v (present %v), want explicit null: the alias must not substitute", v, present)
	}
	in := subscriptionObject(t, subscriptionObject(t, model["tiers"])["input"])
	if in["tokens"] != float64(100) || in["listCost"] != nil {
		t.Errorf("input tier = %+v, want 100 tokens and an unknown list price, not the alias 0.10", in)
	}
}

// caller passes the report instant, so usage clamping and every renderer share
// it even when a slow step runs between the clock read and the render. The
// pinned env clock is an hour behind, so a stray nowFunc() read inside
// loadUsage would see both stamps as future and drop the span.
func TestLoadUsageUsesReportInstant(t *testing.T) {
	dir := t.TempDir()
	report := at(120)
	t.Setenv(nowEnv, at(60).Format(time.RFC3339))
	session := filepath.Join(dir, "s.jsonl")
	testutil.WriteFile(t, session, `{"type":"message","timestamp":"2026-01-01T00:01:50Z","message":{"role":"assistant","model":"m","usage":{"input":10,"output":1,"cost":{"total":1}}}}
{"type":"message","timestamp":"2026-01-01T00:02:00Z","message":{"role":"assistant","model":"m","usage":{"input":10,"output":1,"cost":{"total":1}}}}
`, 0o644)
	ws := workspace{
		wts: []core.Worktree{{Path: dir}},
		idx: agent.SessionIndex{fs.Canonical(dir): {{Path: session, Harness: agent.PiAgent.Name}}},
	}
	if err := ws.loadUsage(nil, report); err != nil {
		t.Fatalf("loadUsage: %v", err)
	}
	if got := cellActive(ws.wts[0], columnContext{now: report}); got != "10s" {
		t.Fatalf("active = %q, want 10s from the report instant", got)
	}
	var j jsonWorktree
	applyUsageJSON(&j, ws.wts[0].Usage)
	if j.ActiveSeconds == nil || *j.ActiveSeconds != 10 {
		t.Fatalf("activeSeconds = %v, want 10: the table and the JSON must agree", j.ActiveSeconds)
	}
}

// TestClaudeCorruptSearchWarnsWhenRatesCannotResolve pins the combined cause: a
// rejected prompt class leaves a long-context model's rate set unresolvable, so
// the price is never computed and the corrupt web-search count used to go
// undisclosed with it. Both causes surface, each named once per run.
func TestClaudeCorruptSearchWarnsWhenRatesCannotResolve(t *testing.T) {
	sandbox(t)
	pinRates(t)
	repo := nativeRepo(t)
	seedSubscriptionSession(t, repo, "search-and-input",
		`{"input_tokens":-5,"output_tokens":10,"server_tool_use":{"web_search_requests":-3}}`)
	out, stderr, rc := runWTM(t, repo, nil, "status", "--json")
	if rc != 0 {
		t.Fatalf("status exit %d: %s", rc, stderr)
	}
	for _, want := range []string{"token input: negative", "webSearch: negative"} {
		if n := strings.Count(stderr, want); n != 1 {
			t.Errorf("warnings for %q = %d, want 1:\n%s", want, n, stderr)
		}
	}
	rows := statusRows(t, out)
	if rows[0]["cost"] != nil {
		t.Errorf("cost = %v, want null: two rejected figures cannot price an exact total", rows[0]["cost"])
	}
	if model := statusModel(t, rows[0], agent.ClaudeAgent.Name, "claude-sonnet-4-6"); model["cost"] != nil {
		t.Errorf("model cost = %v, want null", model["cost"])
	}
}

// TestHostileModelNameStaysSingleLine pins that a model name carrying newlines
// and tabs interpolates into warnings, so the display text must normalize
// control characters and keep every warning on one line. JSON keeps the raw ID,
// because machines parse it and never render it.
func TestHostileModelNameStaysSingleLine(t *testing.T) {
	sandbox(t)
	hostile := "a\nBREAK\tEND"
	rates := filepath.Join(t.TempDir(), "rates.json")
	testutil.WriteFile(t, rates, `{`+
		`"a\nBREAK\tEND": {"input_cost_per_token": -3, "output_cost_per_token": 1e-05}`+`
}`+"\n", 0o644)
	t.Setenv("WTM_RATES", rates)
	repo := nativeRepo(t)
	seedClaudeModelSession(t, repo, "hostile", hostile, `{"input_tokens":-5,"output_tokens":10}`)

	_, stderr, rc := runWTM(t, repo, nil, "status")
	if rc != 0 {
		t.Fatalf("status exit %d: %s", rc, stderr)
	}
	if !strings.Contains(stderr, "a BREAK END") || strings.ContainsAny(stderr, "\t\r") ||
		strings.Contains(stderr, "\nBREAK") {
		t.Errorf("warnings must stay single-line with controls normalized, raw name kept readable:\n%s", stderr)
	}
	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(line, warnPrefix) && strings.Contains(line, "BREAK") && strings.Contains(line, "\t") {
			t.Errorf("warning line carries a raw tab: %q", line)
		}
	}

	out, stderr, rc := runWTM(t, repo, nil, "status", "--json")
	if rc != 0 {
		t.Fatalf("status --json exit %d: %s", rc, stderr)
	}
	models := subscriptionObject(t, subscriptionObject(t, subscriptionObject(t, statusRows(t, out)[0]["usage"])["claude"])["models"])
	if _, ok := models[hostile]; !ok {
		t.Errorf("JSON must keep the raw model ID %q, got keys %v", hostile, models)
	}
}

// TestSettingsRefusalWarnsOncePerRun pins that a refused settings file met from
// two session cwds of one worktree is one cause, so emitUsageWarning — the
// single per-run dedupe owner — emits one line.
func TestSettingsRefusalWarnsOncePerRun(t *testing.T) {
	sandbox(t)
	repo := nativeRepo(t)
	wt := filepath.Join(filepath.Dir(repo), "wt")
	testutil.GitWorktreeAdd(t, repo, wt, "wt", "main")
	mkClaudeSession(t, wt, "rooted", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	// A second session whose cwd is a subdirectory reaches the same refused
	// settings file through the ancestor walk, so its cause text is identical.
	sub := filepath.Join(wt, "sub")
	mkClaudeSession(t, sub, "nested", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
	pinRates(t)
	if err := os.MkdirAll(filepath.Join(wt, agent.ClaudeSettingsFile), 0o700); err != nil {
		t.Fatal(err)
	}

	_, stderr, rc := runWTM(t, repo, nil, "status")
	if rc != 0 {
		t.Fatalf("status exit %d: %s", rc, stderr)
	}
	if n := strings.Count(stderr, "not a regular file"); n != 1 {
		t.Errorf("settings-refusal warnings = %d, want 1\n%s", n, stderr)
	}
}

// TestStatusUsageSingleReportInstant pins the one-clock-per-run contract: the
// status command reads the report clock exactly once, so usage clamping, ages,
// cache freshness and every renderer agree on one instant. The seam is the
// injectable nowFunc variable.
func TestStatusUsageSingleReportInstant(t *testing.T) {
	sandbox(t)
	repo := nativeRepo(t)
	orig := nowFunc
	reads := 0
	nowFunc = func() time.Time {
		reads++
		return time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	}
	t.Cleanup(func() { nowFunc = orig })
	if err := dispatch("status", &globals{root: repo, json: true}, nil); err != nil {
		t.Fatalf("status: %v", err)
	}
	if reads != 1 {
		t.Errorf("clock reads = %d, want exactly 1 per status run", reads)
	}
}

// TestStatusUsageNonStatusUnchanged pins that the report clock belongs to status
// alone: a non-status command never reads it, and a pinned clock must not break
// the command.
func TestStatusUsageNonStatusUnchanged(t *testing.T) {
	sandbox(t)
	repo := nativeRepo(t)
	t.Setenv(nowEnv, "2026-01-01T12:00:00Z")
	orig := nowFunc
	reads := 0
	nowFunc = func() time.Time {
		reads++
		return time.Now()
	}
	t.Cleanup(func() { nowFunc = orig })
	if err := dispatch("config", &globals{root: repo}, nil); err != nil {
		t.Fatalf("config: %v", err)
	}
	if reads != 0 {
		t.Errorf("clock reads = %d, want 0 for a non-status command", reads)
	}
}
