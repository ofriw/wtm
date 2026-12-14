package usage

import (
	"testing"

	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/testutil"
)

// usage_integration_test.go — the fold/dedupe contracts moved from the root
// integration suite.

func TestBuildUsageActiveTimeSurvivesDedupe(t *testing.T) {
	a := agent.UsageEvent{At: at(0), End: at(10), Model: "m", Key: "k", Cost: fptr(1)}
	b := agent.UsageEvent{At: at(20), End: at(30), Model: "m", Key: "k", Cost: fptr(1)}
	price := pairPricer(func(e agent.UsageEvent) core.Money {
		var m core.Money
		if e.Cost != nil {
			m.AddKnown(*e.Cost)
		} else {
			m.AddUnknown()
		}
		return m
	})
	var whole, deduped core.WorktreeUsage
	AddBilledSession(&whole, "pi", []agent.UsageEvent{a, b}, nil, nil, price, testutil.Now())
	masks := dedupeKeyedEvents([][]agent.UsageEvent{{a, b}}, nil)
	AddBilledSession(&deduped, "pi", []agent.UsageEvent{a, b}, nil, masks[0], price, testutil.Now())
	if whole.Active() != deduped.Active() {
		t.Fatalf("active = %v after dedupe, want %v (dedupe never changes time)", deduped.Active(), whole.Active())
	}
	if got := CostPairCell(whole.Cost()); got != "$2.00" {
		t.Fatalf("whole cost = %q, want $2.00", got)
	}
	if got := CostPairCell(deduped.Cost()); got != "$1.00" {
		t.Fatalf("deduped cost = %q, want $1.00", got)
	}
}
