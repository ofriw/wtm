package usage

import "testing"

// fixes_review_b_test.go — the long-context key-table regression moved from the
// root suite: a writer adding a key must extend aboveFields with a slot here.

func TestAboveFieldKeysExact(t *testing.T) {
	want := []string{
		"input_cost_per_token_above_200k_tokens",
		"output_cost_per_token_above_200k_tokens",
		"cache_read_input_token_cost_above_200k_tokens",
		"cache_creation_input_token_cost_above_200k_tokens",
		"cache_creation_input_token_cost_above_1hr_above_200k_tokens",
	}
	if len(aboveFields) != len(want) {
		t.Fatalf("aboveFields = %d rows, want %d", len(aboveFields), len(want))
	}
	for i, w := range want {
		if aboveFields[i].key != w {
			t.Errorf("aboveFields[%d].key = %q, want %q", i, aboveFields[i].key, w)
		}
	}
}
