package main

import "testing"

// fixes_review_b_test.go — regressions for the Phase B fixes from the PR #2
// review: every ratio meta row must carry a JSON projection rather than
// silently zeroing. The long-context key-table test moved to
// internal/usage/fixes_review_b_test.go.

func TestDetailRatioMetaRowsProject(t *testing.T) {
	const probe = 1.25
	for _, d := range detailRatioMeta {
		if d.set == nil {
			t.Errorf("detailRatioMeta row %q has nil set projection", d.label)
			continue
		}
		r := jsonInputOutputRatio{}
		d.set(&r, probe)
		switch d.jsonKey {
		case "total":
			if r.Total != probe || r.Cached != 0 || r.Uncached != 0 {
				t.Errorf("row %q set fields = %v/%v/%v, want total=%v only", d.label, r.Total, r.Cached, r.Uncached, probe)
			}
		case "cached":
			if r.Cached != probe || r.Total != 0 || r.Uncached != 0 {
				t.Errorf("row %q set fields = %v/%v/%v, want cached=%v only", d.label, r.Total, r.Cached, r.Uncached, probe)
			}
		case "uncached":
			if r.Uncached != probe || r.Total != 0 || r.Cached != 0 {
				t.Errorf("row %q set fields = %v/%v/%v, want uncached=%v only", d.label, r.Total, r.Cached, r.Uncached, probe)
			}
		default:
			t.Errorf("detailRatioMeta row %q has unknown jsonKey %q", d.label, d.jsonKey)
		}
	}
}
