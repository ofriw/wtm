package usage

import (
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"
	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/testutil"
)

// usage_test.go — external contracts for the cost/active-time domain: cost
// accumulation, unknown propagation, interval union and the display grammar.

func at(sec int) time.Time { return time.Date(2026, 1, 1, 0, 0, sec, 0, time.UTC) }

// pairPricer adapts a list-only pricer to the costPair fold contract: unit
// tests care about the pay-as-you-go value, so billed mirrors list.
func pairPricer(f func(agent.UsageEvent) core.Money) func(agent.UsageEvent) PricedEvent {
	return func(e agent.UsageEvent) PricedEvent {
		m := f(e)
		return PricedEvent{total: core.CostPair{List: m, Billed: m}}
	}
}

func TestMoneyCellAndJSON(t *testing.T) {
	var unknown core.Money
	unknown.AddUnknown()
	var estimated core.Money
	estimated.AddEstimated(1.23, core.CauseCacheWrite)
	cases := []struct {
		name    string
		m       core.Money
		cell    string
		jsonNil bool
	}{
		{"absent is dash and null", core.Money{}, "-", true},
		{"unknown is unknown and null", unknown, "unknown", true},
		{"estimated is tilde and a number", estimated, "~$1.23", false},
		{"zero is a real zero", core.Money{Any: true}, "$0.00", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MoneyCell(tc.m); got != tc.cell {
				t.Errorf("cell = %q, want %q", got, tc.cell)
			}
			if got := MoneyJSONValue(tc.m) == nil; got != tc.jsonNil {
				t.Errorf("jsonValue nil = %v, want %v", got, tc.jsonNil)
			}
		})
	}
	// A known cost survives rounding noise.
	m := core.Money{}
	m.AddKnown(41.2)
	if got := MoneyCell(m); got != "$41.20" {
		t.Errorf("cell = %q, want $41.20", got)
	}
}

// TestMoneyUnknownIsSticky pins that a partial total never looks complete.
func TestMoneyUnknownIsSticky(t *testing.T) {
	var m core.Money
	m.AddKnown(1.5)
	m.AddUnknown()
	m.AddKnown(2.0)
	if MoneyCell(m) != "unknown" {
		t.Fatalf("cell = %q, want unknown", MoneyCell(m))
	}
	if MoneyJSONValue(m) != nil {
		t.Fatalf("unknown total must serialize as null")
	}
}

// TestMoneyEstimatedIsStickyAndQualified pins that an assumption survives
// folding, that a later exact contribution keeps the flag, and that unknown
// still dominates an estimate.
func TestMoneyEstimatedIsStickyAndQualified(t *testing.T) {
	var m core.Money
	m.AddEstimated(1.0, core.CauseCacheWrite)
	m.AddKnown(0.5)
	if got := MoneyCell(m); got != "~$1.50" {
		t.Fatalf("cell = %q, want ~$1.50", got)
	}
	if !MoneyIsEstimated(m) || MoneyJSONValue(m) == nil {
		t.Fatalf("estimated total lost its flag or its number: %+v", m)
	}
	m.AddUnknown()
	if got := MoneyCell(m); got != "unknown" {
		t.Fatalf("unknown must dominate estimated: %q", got)
	}
}

// TestMoneyMixedCausesAndUnknownPrecedence pins the bit-set contract: a fold
// keeps every cause, and unknown still hides the estimate from the JSON.
func TestMoneyMixedCausesAndUnknownPrecedence(t *testing.T) {
	var m core.Money
	m.AddEstimated(1, core.CauseCacheWrite)
	m.AddEstimated(2, core.CauseSubscriptionOverage)
	for _, cause := range []core.EstimateCause{core.CauseCacheWrite, core.CauseSubscriptionOverage} {
		if !m.HasCause(cause) {
			t.Errorf("cause %v missing from %+v", cause, m)
		}
	}
	if got := MoneyCell(m); got != "~$3.00" {
		t.Errorf("cell = %q, want ~$3.00", got)
	}
	if !MoneyIsEstimated(m) || MoneyJSONValue(m) == nil {
		t.Errorf("mixed estimate lost its number or flag: %+v", m)
	}
	m.AddUnknown()
	if got := MoneyCell(m); got != "unknown" {
		t.Errorf("unknown must dominate causes: %q", got)
	}
	if MoneyIsEstimated(m) || MoneyJSONValue(m) != nil {
		t.Errorf("unknown total must not serialize as an estimate: %+v", m)
	}
	if !m.HasCause(core.CauseCacheWrite) || !m.HasCause(core.CauseSubscriptionOverage) {
		t.Errorf("causes must survive the unknown taint: %+v", m)
	}
}

// TestCostPairEstimatedListRendersBesideExactBilled pins the subscription
// grammar: an exact zero billed beside an estimated list keeps both marks.
func TestCostPairEstimatedListRendersBesideExactBilled(t *testing.T) {
	p := core.CostPair{Billed: core.KnownZero(), Subscription: true}
	p.List.AddEstimated(1.23, core.CauseCacheWrite)
	if got := CostPairCell(p); got != "$0.00/~$1.23" {
		t.Fatalf("cell = %q, want $0.00/~$1.23", got)
	}
}

// TestCostPairShowsListIgnoresEstimateFlag pins the list rule: only priced-ness
// and amount show a list, never the estimated flag. An estimated list beside
// an equal exact billed stays single; a proven equal price shows no list.
func TestCostPairShowsListIgnoresEstimateFlag(t *testing.T) {
	equal := core.CostPair{Subscription: true}
	equal.Billed.AddKnown(1.23)
	equal.List.AddEstimated(1.23, core.CauseCacheWrite)
	if PairShowsList(equal) {
		t.Errorf("equal amounts must not show a list, estimated flag aside: %+v", equal)
	}
	if got := CostPairCell(equal); got != "$1.23" {
		t.Errorf("cell = %q, want $1.23", got)
	}
	exact := core.CostPair{Subscription: true}
	exact.Billed.AddKnown(2.5)
	exact.List.AddKnown(2.5)
	if PairShowsList(exact) {
		t.Errorf("proven equal price must not show a list: %+v", exact)
	}
	unproven := core.CostPair{}
	unproven.Billed.AddKnown(0)
	unproven.List.AddKnown(9.99)
	if PairShowsList(unproven) {
		t.Errorf("unproven pair must not show a list: %+v", unproven)
	}
	knownUnknown := core.CostPair{Subscription: true}
	knownUnknown.Billed.AddKnown(0)
	knownUnknown.List.AddUnknown()
	if !PairShowsList(knownUnknown) {
		t.Errorf("known billed beside unknown list must show: %+v", knownUnknown)
	}
	bothUnknown := core.CostPair{Subscription: true}
	bothUnknown.Billed.AddUnknown()
	bothUnknown.List.AddUnknown()
	if PairShowsList(bothUnknown) {
		t.Errorf("two unpriced sides must not show a list: %+v", bothUnknown)
	}
}

func TestUnionDuration(t *testing.T) {
	cases := []struct {
		name  string
		spans []core.Span
		want  time.Duration
	}{
		{"empty", nil, 0},
		{"single point is zero", []core.Span{{Start: at(0), End: at(0)}}, 0},
		{"disjoint adds", []core.Span{{Start: at(0), End: at(10)}, {Start: at(20), End: at(25)}}, 15 * time.Second},
		{"overlap counts once", []core.Span{{Start: at(0), End: at(10)}, {Start: at(5), End: at(15)}}, 15 * time.Second},
		{"touching merges", []core.Span{{Start: at(0), End: at(10)}, {Start: at(10), End: at(20)}}, 20 * time.Second},
		{"contained span ignored", []core.Span{{Start: at(0), End: at(20)}, {Start: at(5), End: at(10)}}, 20 * time.Second},
		{"unsorted input", []core.Span{{Start: at(20), End: at(25)}, {Start: at(0), End: at(10)}}, 15 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := core.UnionDuration(tc.spans); got != tc.want {
				t.Errorf("unionDuration = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestUnionDurationSaturatesOverflow pins that two spans whose times lie far
// outside the supported range each saturate Time.Sub to the maximum duration,
// and their sum must saturate instead of wrapping negative (which projected to
// an exact zero).
func TestUnionDurationSaturatesOverflow(t *testing.T) {
	far1 := core.Span{Start: time.Date(1000, 1, 1, 0, 0, 0, 0, time.UTC), End: time.Date(1300, 1, 1, 0, 0, 0, 0, time.UTC)}
	far2 := core.Span{Start: time.Date(1400, 1, 1, 0, 0, 0, 0, time.UTC), End: time.Date(1700, 1, 1, 0, 0, 0, 0, time.UTC)}
	got := core.UnionDuration([]core.Span{far1, far2})
	if got <= 0 {
		t.Fatalf("unionDuration = %v, want a saturated positive total (never a wrapped zero)", got)
	}
	if Seconds(got) <= 0 {
		t.Fatalf("seconds = %d, want positive: overflow must not project to zero", Seconds(got))
	}
}

// TestRoundCostNeverWraps pins that the fixed-point cost rounding must never wrap a
// representable float into a wrong exact figure. A total above the int64
// fixed-point range keeps its exact float value instead of wrapping to a huge
// negative, and still renders and serializes as a known positive number.
func TestRoundCostNeverWraps(t *testing.T) {
	for _, v := range []float64{1e13, 1e15, 9e18} {
		if got := core.RoundCost(v); got != v {
			t.Errorf("roundCost(%g) = %g, want the unchanged exact float", v, got)
		}
	}
	var m core.Money
	m.AddKnown(1e15)
	if MoneyCell(m) == "-" || strings.HasPrefix(MoneyCell(m), "-$") || MoneyJSONValue(m) == nil {
		t.Errorf("large money = %q / %v, want a known positive figure", MoneyCell(m), MoneyJSONValue(m))
	}
}

// TestSanitizeWarnsOnNegativeWebSearch pins that a corrupt web-search count warns during
// sanitization, before any rate lookup, so a missing catalog cannot suppress the
// disclosure.
func TestSanitizeWarnsOnNegativeWebSearch(t *testing.T) {
	events := []agent.UsageEvent{{Model: "m", WebSearch: -3}}
	var warns []string
	sanitizeEvents(events, func(err error) { warns = append(warns, err.Error()) })
	if len(warns) != 1 || !strings.Contains(warns[0], "webSearch") || !strings.Contains(warns[0], "negative") {
		t.Errorf("warnings = %q, want one webSearch negative warning", warns)
	}
}

// TestCostPairSumsWithoutWrapping pins that aggregates accumulate without wrapping and keep the
// unknown taint sticky when any contributor is unpriced.
func TestCostPairSumsWithoutWrapping(t *testing.T) {
	var p core.CostPair
	for i := 0; i < 1000; i++ {
		var m core.Money
		m.AddKnown(1e6)
		p.List.Add(m)
	}
	if got := *MoneyJSONValue(p.List); got != 1e9 {
		t.Errorf("sum = %g, want 1e9", got)
	}
	p.AddUnknown()
	if MoneyJSONValue(p.List) != nil {
		t.Errorf("unknown taint must stick: %v", MoneyJSONValue(p.List))
	}
}

// TestWorktreeUsageAggregates pins the three active-time scopes and cost
// accumulation for two sessions in one worktree.
func TestWorktreeUsageAggregates(t *testing.T) {
	costs := map[string]float64{"a": 1.0, "b": 2.0}
	price := pairPricer(func(e agent.UsageEvent) core.Money {
		var m core.Money
		if c, ok := costs[e.Model]; ok {
			m.AddKnown(c)
		} else {
			m.AddUnknown()
		}
		return m
	})
	var u core.WorktreeUsage
	// Session 1: model a at t0..t10, model b at t5..t15.
	addSession(&u, "pi", []agent.UsageEvent{
		{At: at(0), Model: "a"}, {At: at(10), Model: "a"}, {At: at(5), Model: "b"}, {At: at(15), Model: "b"},
	}, price)
	// Session 2: model a at t100..t110.
	addSession(&u, "claude", []agent.UsageEvent{{At: at(100), Model: "a"}, {At: at(110), Model: "a"}}, price)
	addSession(&u, "claude", []agent.UsageEvent{{At: at(105), Model: "cc"}}, price)

	if !u.HasEvents() {
		t.Fatal("hasEvents = false, want true")
	}
	// Worktree span unions session 1 (0..15) and session 2 (100..110).
	if got := u.Active(); got != 25*time.Second {
		t.Errorf("worktree active = %v, want 25s", got)
	}
	pi := u.Harnesses["pi"]
	if got := pi.Active(); got != 15*time.Second {
		t.Errorf("pi active = %v, want 15s", got)
	}
	if got := pi.Models["a"].Active(); got != 10*time.Second {
		t.Errorf("pi model a active = %v, want 10s", got)
	}
	claude := u.Harnesses["claude"]
	if got := claude.Active(); got != 10*time.Second {
		t.Errorf("claude active = %v, want 10s", got)
	}
	// claude cost = a(1)+a(1)+cc(unknown).
	if CostPairCell(claude.Cost) != "unknown" {
		t.Errorf("claude cost = %q, want unknown", CostPairCell(claude.Cost))
	}
	if CostPairCell(pi.Cost) != "$6.00" {
		t.Errorf("pi cost = %q, want $6.00", CostPairCell(pi.Cost))
	}
}

// TestModelRunsDoNotInheritIdleTime pins the run rule: consecutive same-model
// events chain (first→last), but a different model closes the run, so an
// interleaved model never inherits another model's idle time.
func TestModelRunsDoNotInheritIdleTime(t *testing.T) {
	known := pairPricer(func(agent.UsageEvent) core.Money {
		var m core.Money
		m.AddKnown(0)
		return m
	})
	var u core.WorktreeUsage
	// Session: a@0, b@10, a@20. Model b closes a's first run, so a is two points.
	addSession(&u, "pi", []agent.UsageEvent{
		{At: at(0), Model: "a"}, {At: at(10), Model: "b"}, {At: at(20), Model: "a"},
	}, known)
	if got := u.Harnesses["pi"].Models["a"].Active(); got != 0 {
		t.Errorf("model a active = %v, want 0 (interleaved points)", got)
	}
	if got := u.Harnesses["pi"].Active(); got != 20*time.Second {
		t.Errorf("harness active = %v, want 20s", got)
	}
	// Consecutive same-model events still chain into one span.
	var v core.WorktreeUsage
	addSession(&v, "pi", []agent.UsageEvent{{At: at(0), Model: "a"}, {At: at(10), Model: "a"}}, known)
	if got := v.Harnesses["pi"].Models["a"].Active(); got != 10*time.Second {
		t.Errorf("chained run = %v, want 10s", got)
	}
}

// TestSpawnSpanExtendsActiveTime pins that an event with an end (a spawn child)
// contributes its running time to the model and the session, not a single point.
func TestSpawnSpanExtendsActiveTime(t *testing.T) {
	known := pairPricer(func(agent.UsageEvent) core.Money {
		var m core.Money
		m.AddKnown(0)
		return m
	})
	var u core.WorktreeUsage
	addSession(&u, "pi", []agent.UsageEvent{
		{At: at(0), Model: "parent"},
		{At: at(10), End: at(70), Model: "child"},
	}, known)
	if got := u.Harnesses["pi"].Models["child"].Active(); got != 60*time.Second {
		t.Errorf("child active = %v, want 60s", got)
	}
	if got := u.Harnesses["pi"].Active(); got != 70*time.Second {
		t.Errorf("harness active = %v, want 70s", got)
	}
}

func TestMergedModelOrder(t *testing.T) {
	var u core.WorktreeUsage
	price := pairPricer(func(e agent.UsageEvent) core.Money {
		var m core.Money
		m.AddKnown(map[string]float64{"cheap": 1, "pricey": 5}[e.Model])
		return m
	})
	addSession(&u, "claude", []agent.UsageEvent{{At: at(0), Model: "cheap"}}, price)
	addSession(&u, "pi", []agent.UsageEvent{{At: at(0), Model: "cheap"}, {At: at(0), Model: "pricey"}}, price)
	models := u.MergedModels()
	if names := u.SortedModelNames(models); len(names) != 2 || names[0] != "pricey" || names[1] != "cheap" {
		t.Fatalf("sortedModelNames = %v, want cost-descending [pricey cheap]", names)
	}
}

// TestTimeGrammar pins the one duration grammar every time cell uses: the
// non-zero units from years to minutes, seconds only below a minute.
func TestTimeGrammar(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{0, "0s"},
		{30 * time.Second, "30s"},
		{5 * time.Minute, "5m"},
		{45 * time.Minute, "45m"},
		{2*time.Hour + 14*time.Minute, "2h 14m"},
		{6 * time.Hour, "6h"},
		{55*time.Hour + time.Minute, "2d 7h 1m"},
		{12 * 24 * time.Hour, "12d"},
		{8 * 30 * 24 * time.Hour, "8M"},
		{3 * 365 * 24 * time.Hour, "3y"},
	}
	for _, tc := range cases {
		if got := HumanDuration(tc.d); got != tc.want {
			t.Errorf("humanDuration(%v) = %q, want %q", tc.d, got, tc.want)
		}
	}
}

// TestWorktreeCostUnknownAcrossHarnesses pins that one unpriced harness makes
// the worktree total unknown, so a partial sum never looks complete.
func TestWorktreeCostUnknownAcrossHarnesses(t *testing.T) {
	var u core.WorktreeUsage
	known := pairPricer(func(agent.UsageEvent) core.Money {
		var m core.Money
		m.AddKnown(2)
		return m
	})
	unknown := pairPricer(func(agent.UsageEvent) core.Money {
		var m core.Money
		m.AddUnknown()
		return m
	})
	addSession(&u, "pi", []agent.UsageEvent{{At: at(0), Model: "a"}}, known)
	addSession(&u, "claude", []agent.UsageEvent{{At: at(1), Model: "b"}}, unknown)
	if got := CostPairCell(u.Cost()); got != "unknown" {
		t.Errorf("worktree cost = %q, want unknown", got)
	}
}

// TestEstimatedZeroRendersTildeZero pins the overage grammar: a subscription
// $0 inside the allowance reads "~$0.00" and stays estimated.
func TestEstimatedZeroRendersTildeZero(t *testing.T) {
	m := core.EstimatedZero()
	if got := MoneyCell(m); got != "~$0.00" {
		t.Fatalf("cell = %q, want ~$0.00", got)
	}
	if !MoneyIsEstimated(m) {
		t.Fatalf("estimatedZero lost its flag: %+v", m)
	}
	if MoneyJSONValue(m) == nil {
		t.Fatal("estimated zero must serialize as a number")
	}
}

// TestFoldEventUnbilledKeepsSpanNotCost pins the mask guard: a non-billed event
// still extends the run, while both cost sides stay absent and unknown-free.
func TestFoldEventUnbilledKeepsSpanNotCost(t *testing.T) {
	per := map[string]*core.ModelUsage{}
	var h core.HarnessUsage
	price := func(agent.UsageEvent) PricedEvent {
		var c core.CostPair
		c.Billed.AddKnown(1)
		c.List.AddKnown(1)
		return PricedEvent{total: c}
	}
	prev := foldEvent(per, &h, agent.UsageEvent{At: at(0), Model: "m"}, false, "", price, nil)
	foldEvent(per, &h, agent.UsageEvent{At: at(10), Model: "m"}, false, prev, price, nil)
	if got := per["m"].Active(); got != 10*time.Second {
		t.Errorf("model active = %v, want 10s", got)
	}
	if got := CostPairCell(h.Cost); got != "-" {
		t.Errorf("harness cost = %q, want absent -", got)
	}
}

// TestClaudeTurnKey pins the turn identity: only the both-empty case is
// keyless, so unrelated id-less records never collapse.
func TestClaudeTurnKey(t *testing.T) {
	for _, tc := range []struct{ msg, req, want string }{
		{"", "", ""},
		{"a", "", "a:"},
		{"", "r", ":r"},
		{"a", "r", "a:r"},
	} {
		if got := claudeTurnKey(tc.msg, tc.req); got != tc.want {
			t.Errorf("claudeTurnKey(%q,%q) = %q, want %q", tc.msg, tc.req, got, tc.want)
		}
	}
}

// TestFoldSessionShortMaskBills pins the fail-to-bill rule: a billed mask
// shorter than the event list bills the uncovered tail, so a truncated mask
// never silently zeroes real cost. Spans fold every event either way.
func TestFoldSessionShortMaskBills(t *testing.T) {
	events := []agent.UsageEvent{
		{At: at(1), Model: "m", Cost: fptr(1)},
		{At: at(2), Model: "m", Cost: fptr(2)},
	}
	price := pairPricer(func(e agent.UsageEvent) core.Money {
		var m core.Money
		if e.Cost != nil {
			m.AddKnown(*e.Cost)
		} else {
			m.AddUnknown()
		}
		return m
	})
	var u core.WorktreeUsage
	AddBilledSession(&u, "pi", events, nil, []bool{false}, price, testutil.Now())
	if got := CostPairCell(u.Cost()); got != "$2.00" {
		t.Errorf("cost = %q, want $2.00 (short mask bills the tail)", got)
	}
	if got := u.Active(); got != time.Second {
		t.Errorf("active = %v, want 1s (spans ignore the mask)", got)
	}
}

// TestDedupeEqualScoresElectFirst pins the beats-tie rule: two copies of one
// billed turn with equal cost elect the first only, so a repeated transcript
// never double-bills.
func TestDedupeEqualScoresElectFirst(t *testing.T) {
	a := agent.UsageEvent{At: at(1), Model: "m", Key: "k", Cost: fptr(1)}
	b := agent.UsageEvent{At: at(2), Model: "m", Key: "k", Cost: fptr(1)}
	masks := dedupeKeyedEvents([][]agent.UsageEvent{{a}, {b}}, nil)
	if !masks[0][0] || masks[1][0] {
		t.Fatalf("masks = %v, want the first equal copy billed only", masks)
	}
	same := dedupeKeyedEvents([][]agent.UsageEvent{{a, b}}, nil)
	if !same[0][0] || same[0][1] {
		t.Fatalf("same-session masks = %v, want the first equal copy billed only", same)
	}
}

// TestMeteredTwinDisputesKeyAtListPrice pins the measurement/coverage decoupling: election selects
// the best measurement copy (the richer one) regardless of coverage, while a
// metered twin makes the key disputed so the bill stays at list price instead of
// substituting a covered $0. The outcome — not which physical copy is elected —
// is what the contract guarantees, in either session order.
func TestMeteredTwinDisputesKeyAtListPrice(t *testing.T) {
	priceAtList := func(e agent.UsageEvent) PricedEvent {
		var p PricedEvent
		if e.Tokens.Total() > 0 {
			p.total.List.AddKnown(0.3)
		} else {
			p.total.List.AddUnknown()
		}
		p.total.Billed = p.total.List
		return p
	}
	coveredPrice := func(e agent.UsageEvent) PricedEvent {
		p := priceAtList(e)
		coverTiers(&p, core.KnownZero)
		return p
	}
	meteredPrice := func(e agent.UsageEvent) PricedEvent { return priceAtList(e) }
	covered := func(agent.UsageEvent) bool { return true }
	metered := func(agent.UsageEvent) bool { return false }
	coveredTurn := agent.UsageEvent{At: at(1), Model: "m", Key: "k", Tokens: core.PromptTokens{Input: 100001}}
	meteredTurn := agent.UsageEvent{At: at(2), Model: "m", Key: "k"}
	cases := []struct {
		name     string
		sessions []parsedSession
	}{
		{
			"metered-first",
			[]parsedSession{
				{harness: agent.PiAgent.Name, events: []agent.UsageEvent{meteredTurn}, proof: metered, price: meteredPrice},
				{harness: agent.PiAgent.Name, events: []agent.UsageEvent{coveredTurn}, proof: covered, price: coveredPrice},
			},
		},
		{
			"covered-first",
			[]parsedSession{
				{harness: agent.PiAgent.Name, events: []agent.UsageEvent{coveredTurn}, proof: covered, price: coveredPrice},
				{harness: agent.PiAgent.Name, events: []agent.UsageEvent{meteredTurn}, proof: metered, price: meteredPrice},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var u core.WorktreeUsage
			foldParsedSessions(&u, tc.sessions, testutil.Now(), nil)
			if got := CostPairCell(u.Cost()); got != "$0.30" {
				t.Errorf("cost = %q, want $0.30 (bill at list price; no coverage substitution)", got)
			}
		})
	}
}

// TestCostPairReasons pins the legend selectivity: each estimate kind reports
// only its own reason, both merge, and an exact total reports neither.
func TestCostPairReasons(t *testing.T) {
	var estM core.Money
	estM.AddEstimated(1, core.CauseCacheWrite)
	knownM := func(v float64) core.Money { var m core.Money; m.AddKnown(v); return m }
	cacheOnly := core.CostPair{List: estM, Billed: estM}
	if !needsCacheLegend(cacheOnly) || needsOverageLegend(cacheOnly) {
		t.Errorf("cache-only reasons = %+v, want cache only", CostReasons(cacheOnly))
	}
	overageOnly := core.CostPair{List: knownM(1), Billed: core.EstimatedZero(), Subscription: true}
	if needsCacheLegend(overageOnly) || !needsOverageLegend(overageOnly) {
		t.Errorf("overage-only reasons = %+v, want overage only", CostReasons(overageOnly))
	}
	both := core.CostPair{List: estM, Billed: core.EstimatedZero(), Subscription: true}
	if r := CostReasons(both); !r.Cache || !r.Overage {
		t.Errorf("both reasons = %+v, want cache+overage", r)
	}
	// A proven subscription that also carries a cache-write estimate must ask
	// for the cache line only: the estimate came from the token split, not the
	// allowance caveat.
	coveredCache := core.CostPair{List: estM, Billed: estM, Subscription: true}
	if r := CostReasons(coveredCache); !r.Cache || r.Overage {
		t.Errorf("covered cache reasons = %+v, want cache only", r)
	}
	// A subscription hides a list whose amount equals the billed one, so its
	// estimate must not ask for a cache line the cell cannot show.
	hidden := core.CostPair{List: estM, Billed: knownM(1), Subscription: true}
	if PairShowsList(hidden) || needsCacheLegend(hidden) {
		t.Errorf("hidden-list reasons = %+v, want no cache line", CostReasons(hidden))
	}
	exact := core.CostPair{List: knownM(1), Billed: knownM(0), Subscription: true}
	if r := CostReasons(exact); r.Any() {
		t.Errorf("exact reasons = %+v, want none", r)
	}
	if got := (EstimateReasons{Cache: true}.Merge(EstimateReasons{Overage: true})); !got.Cache || !got.Overage {
		t.Errorf("merge = %+v, want both", got)
	}
}

// TestPiTierBreakdownFolds pins the per-tier accumulator for a self-priced
// harness: the record's token counts and class costs land in the model's
// displayed tiers, so the sub-rows a reader sees are the record's own numbers.
func TestPiTierBreakdownFolds(t *testing.T) {
	var u core.WorktreeUsage
	price := UsagePricer(agent.Agent{Name: "pi"}, nil, Subscriptions{}, nil)
	addSession(&u, "pi", []agent.UsageEvent{{
		At: at(0), Model: "m", Cost: fptr(0.30),
		Tokens:   core.PromptTokens{Input: 1000, Output: 500, CacheRead: 2000, CacheWrite5m: 100},
		TierCost: &agent.TokenCosts{Input: fptr(0.10), Output: fptr(0.15), CacheRead: fptr(0.04), CacheWrite: fptr(0.01)},
	}}, price)
	m := u.Harnesses["pi"].Models["m"]
	for _, tc := range []struct {
		tier core.Tier
		cell string
	}{{core.TierInput, "$0.10"}, {core.TierCacheRead, "$0.04"}, {core.TierCacheWrite, "$0.01"}, {core.TierOutput, "$0.15"}} {
		if got := CostPairCell(m.Tiers[tc.tier]); got != tc.cell {
			t.Errorf("%s tier cell = %q, want %q", core.TierJSONKeys[tc.tier], got, tc.cell)
		}
	}
	if got := m.Tokens.Tier(core.TierCacheWrite); got != 100 {
		t.Errorf("cache write tokens = %d, want 100", got)
	}
	if got := m.Tokens.Total(); got != 3600 {
		t.Errorf("total tokens = %d, want 3600", got)
	}
}

// TestCoverTiersDiscountsEveryTier pins the invariant: a proven subscription
// replaces the billed side of the total AND of every priced tier, while the
// list side stays visible and an unpriced tier stays absent (never a fake $0).
func TestCoverTiersDiscountsEveryTier(t *testing.T) {
	var p PricedEvent
	p.total.List.AddKnown(3)
	p.total.Billed = p.total.List
	p.tiers[core.TierInput].List.AddKnown(1)
	p.tiers[core.TierInput].Billed = p.tiers[core.TierInput].List
	p.tiers[core.TierOutput].List.AddKnown(2)
	p.tiers[core.TierOutput].Billed = p.tiers[core.TierOutput].List

	coverTiers(&p, core.KnownZero)
	if got := CostPairCell(p.total); got != "$0.00/$3.00" {
		t.Errorf("total cell = %q, want $0.00/$3.00", got)
	}
	if got := CostPairCell(p.tiers[core.TierInput]); got != "$0.00/$1.00" {
		t.Errorf("input cell = %q, want $0.00/$1.00", got)
	}
	if got := CostPairCell(p.tiers[core.TierOutput]); got != "$0.00/$2.00" {
		t.Errorf("output cell = %q, want $0.00/$2.00", got)
	}
	if p.tiers[core.TierCacheRead].List.Any || p.tiers[core.TierCacheRead].Billed.Any {
		t.Error("an unpriced tier must stay absent, not become a fake $0.00")
	}
	if MoneyIsEstimated(p.tiers[core.TierInput].Billed) {
		t.Error("an allowance-covered tier is an exact zero, not an estimate")
	}

	// Overage possible: every priced tier reads as the estimated zero.
	var e PricedEvent
	e.total.List.AddKnown(1)
	e.tiers[core.TierInput].List.AddKnown(1)
	coverTiers(&e, core.EstimatedZero)
	if got := CostPairCell(e.tiers[core.TierInput]); got != "~$0.00/$1.00" {
		t.Errorf("overage tier cell = %q, want ~$0.00/$1.00", got)
	}
}

// TestFormatTokensBoundary pins the unit floor: values round down so none
// cross into the next unit (999999 reads 999.9k, not 1000.0k).
func TestFormatTokensBoundary(t *testing.T) {
	cases := []struct {
		n    int64
		want string
	}{
		{999, "999"},
		{1000, "1.0k"},
		{999999, "999.9k"},
		{1000000, "1.0M"},
	}
	for _, tc := range cases {
		if got := FormatTokens(tc.n); got != tc.want {
			t.Errorf("formatTokens(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

// TestMergedModelsCollision pins the merged-row rule: one model name in two
// harnesses reads as one detail row with summed cost and tokens.
func TestMergedModelsCollision(t *testing.T) {
	var u core.WorktreeUsage
	price := pairPricer(func(e agent.UsageEvent) core.Money {
		var m core.Money
		m.AddKnown(*e.Cost)
		return m
	})
	addSession(&u, "pi", []agent.UsageEvent{{At: at(0), Model: "m", Cost: fptr(1)}}, price)
	addSession(&u, "claude", []agent.UsageEvent{{At: at(0), Model: "m", Cost: fptr(2)}}, price)
	models := u.MergedModels()
	if len(models) != 1 {
		t.Fatalf("merged models = %d, want 1", len(models))
	}
	if got := CostPairCell(models["m"].Cost); got != "$3.00" {
		t.Errorf("merged cost = %q, want $3.00", got)
	}
	if names := u.SortedModelNames(models); len(names) != 1 || names[0] != "m" {
		t.Errorf("sorted names = %q, want [m]", names)
	}
}

// FuzzUnionDuration pins the union invariants over random spans: the cover
// stays within the summed lengths, and neither input order nor duplication
// changes it.
func FuzzUnionDuration(f *testing.F) {
	f.Add([]byte{0, 10, 5, 15, 20, 5})
	f.Fuzz(func(t *testing.T, data []byte) {
		var spans []core.Span
		var sum time.Duration
		for i := 0; i+3 < len(data); i += 4 {
			start := int(data[i])<<8 | int(data[i+1])
			length := int(data[i+2])<<8 | int(data[i+3])
			spans = append(spans, core.Span{Start: at(start % 3600), End: at(start%3600 + length%3600)})
			sum += time.Duration(length%3600) * time.Second
		}
		got := core.UnionDuration(spans)
		if got < 0 || got > sum {
			t.Fatalf("unionDuration = %v outside [0, %v]", got, sum)
		}
		rev := slices.Clone(spans)
		slices.Reverse(rev)
		if core.UnionDuration(rev) != got {
			t.Fatalf("order changed the union: %v vs %v", core.UnionDuration(rev), got)
		}
		if core.UnionDuration(slices.Concat(spans, spans)) != got {
			t.Fatal("duplication changed the union")
		}
	})
}

// FuzzMoneyFold pins the fold invariants over random accumulations: the total
// is order-independent, unknown dominates, and the amount sums every priced part.
func FuzzMoneyFold(f *testing.F) {
	f.Add([]byte{0, 1, 2, 100})
	f.Fuzz(func(t *testing.T, data []byte) {
		var parts []core.Money
		var want float64
		var anyUnknown, anyEstimated bool
		for _, b := range data {
			var p core.Money
			switch b % 3 {
			case 0:
				p.AddKnown(float64(b))
				want += float64(b)
			case 1:
				p.AddEstimated(float64(b), core.CauseCacheWrite)
				want += float64(b)
				anyEstimated = true
			default:
				p.AddUnknown()
				anyUnknown = true
			}
			parts = append(parts, p)
		}
		var fwd, rev core.Money
		for _, p := range parts {
			fwd.Add(p)
		}
		for i := len(parts) - 1; i >= 0; i-- {
			rev.Add(parts[i])
		}
		if MoneyCell(fwd) != MoneyCell(rev) {
			t.Fatalf("fold order changed the cell: %q vs %q", MoneyCell(fwd), MoneyCell(rev))
		}
		if anyUnknown != fwd.Unknown || anyUnknown != rev.Unknown {
			t.Fatal("unknown must be sticky regardless of order")
		}
		if anyEstimated && !anyUnknown && (!MoneyIsEstimated(fwd) || !MoneyIsEstimated(rev)) {
			t.Fatal("estimated must survive the fold")
		}
		if !anyUnknown && (fwd.Amount != want || rev.Amount != want) {
			t.Fatalf("amount = %v/%v, want %v", fwd.Amount, rev.Amount, want)
		}
	})
}

// TestDedupeRandomOrder pins the order invariant: shuffling sessions bills
// each key exactly once and the max-score copy wins, so resume/fork repeats
// never double-bill and the richest record always prices the turn.
func TestDedupeRandomOrder(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	copies := map[string][]agent.UsageEvent{
		// Cost presence beats token size (see TestDedupeCostPresenceBeatsTokenSize).
		"cost": {{At: at(1), Model: "m", Key: "cost", Cost: fptr(2), Tokens: core.PromptTokens{Input: 100}},
			{At: at(2), Model: "m", Key: "cost", Tokens: core.PromptTokens{Input: 5000}}},
		"tokens": {{At: at(1), Model: "m", Key: "tokens", Tokens: core.PromptTokens{Input: 100}},
			{At: at(2), Model: "m", Key: "tokens", Tokens: core.PromptTokens{Input: 900}}},
		"web": {{At: at(1), Model: "m", Key: "web", Tokens: core.PromptTokens{Input: 100}, WebSearch: 1},
			{At: at(2), Model: "m", Key: "web", Tokens: core.PromptTokens{Input: 100}, WebSearch: 4}},
		"price": {{At: at(1), Model: "m", Key: "price", Cost: fptr(1), Tokens: core.PromptTokens{Input: 100}},
			{At: at(2), Model: "m", Key: "price", Cost: fptr(7), Tokens: core.PromptTokens{Input: 100}}},
	}
	best := map[string]dedupeScore{}
	for k, evs := range copies {
		for _, e := range evs {
			if s := scoreOf(e); best[k] == (dedupeScore{}) || s.beats(best[k]) {
				best[k] = s
			}
		}
	}
	base := [][]agent.UsageEvent{
		{copies["cost"][0], copies["tokens"][0], {At: at(3), Model: "m"}},
		{copies["web"][0], copies["price"][0]},
		{copies["cost"][1], copies["tokens"][1], copies["web"][1], copies["price"][1]},
	}
	for trial := 0; trial < 20; trial++ {
		sessions := slices.Clone(base)
		rng.Shuffle(len(sessions), func(i, j int) { sessions[i], sessions[j] = sessions[j], sessions[i] })
		for si := range sessions {
			sessions[si] = slices.Clone(sessions[si])
			rng.Shuffle(len(sessions[si]), func(i, j int) { sessions[si][i], sessions[si][j] = sessions[si][j], sessions[si][i] })
		}
		masks := dedupeKeyedEvents(sessions, nil)
		billed := map[string]int{}
		for si, events := range sessions {
			for ei, e := range events {
				if !masks[si][ei] {
					continue
				}
				if e.Key == "" {
					continue // keyless events always bill; not part of the invariant
				}
				billed[e.Key]++
				if s := scoreOf(e); s != best[e.Key] {
					t.Fatalf("trial %d: key %q billed %+v, want best %+v", trial, e.Key, s, best[e.Key])
				}
			}
		}
		for k := range copies {
			if billed[k] != 1 {
				t.Fatalf("trial %d: key %q billed %d times, want once", trial, k, billed[k])
			}
		}
	}
}

// TestTokensAccrueOnlyForBilled pins that dedupe masks prune tokens with
// cost: unbilled events keep spans but add no tokens.
func TestTokensAccrueOnlyForBilled(t *testing.T) {
	var u core.WorktreeUsage
	price := pairPricer(func(e agent.UsageEvent) core.Money {
		var m core.Money
		m.AddKnown(*e.Cost)
		return m
	})
	events := []agent.UsageEvent{
		{At: at(0), Model: "m", Cost: fptr(1), Tokens: core.PromptTokens{Input: 100}},
		{At: at(10), Model: "m", Cost: fptr(1), Tokens: core.PromptTokens{Input: 100}},
	}
	AddBilledSession(&u, "pi", events, nil, []bool{true, false}, price, testutil.Now())
	m := u.Harnesses["pi"].Models["m"]
	if got := m.Tokens.Input; got != 100 {
		t.Errorf("billed tokens = %d, want 100", got)
	}
	if got := CostPairCell(m.Cost); got != "$1.00" {
		t.Errorf("billed cost = %q, want $1.00", got)
	}
}

// TestWebSearchJoinsTotalNotTiers pins the tier gap: web search prices the
// total, never a tier, so tiers can sum below the model total.
func TestWebSearchJoinsTotalNotTiers(t *testing.T) {
	c := testRates(t)
	p := c.priceWith(agent.UsageEvent{Model: "m1", Tier: "standard", WebSearch: 2}, nil)
	if !p.total.List.Known() || p.total.List.Amount == 0 {
		t.Fatalf("web-search total must be known nonzero, got %+v", p.total.List)
	}
	for i := range p.tiers {
		if p.tiers[i].List.Any {
			t.Errorf("tier %d must stay absent for web-search-only event", i)
		}
	}
}

// TestDedupeCostPresenceBeatsTokenSize pins the cost-presence precedence: a
// self-priced copy that carries its own cost must win over a larger token-only
// copy of the same turn, so a reverse-diffed Pi price is never dropped for a
// cost-less duplicate.
func TestDedupeCostPresenceBeatsTokenSize(t *testing.T) {
	a := agent.UsageEvent{At: at(1), Model: "m", Key: "k", Cost: fptr(2), Tokens: core.PromptTokens{Input: 100}}
	b := agent.UsageEvent{At: at(2), Model: "m", Key: "k", Tokens: core.PromptTokens{Input: 5000}}
	masks := dedupeKeyedEvents([][]agent.UsageEvent{{a}, {b}}, nil)
	if !masks[0][0] || masks[1][0] {
		t.Fatalf("masks = %v, want the cost-bearing copy billed only", masks)
	}
}
