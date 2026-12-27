package main

import (
	"maps"
	"testing"

	"wtm/internal/core"
	"wtm/internal/harness"
)

func TestGroupedCell(t *testing.T) {
	// The first two registry entries are the project integrations
	// (chunkhound, mcp); the grouped cell keys off registry order.
	active := harness.Capabilities()[:2]
	ctx := columnContext{active: active}
	cases := []struct {
		name string
		caps map[string]core.CapState
		want string
	}{
		{"all present", map[string]core.CapState{"chunkhound": core.CapPresent, "mcp": core.CapPresent}, "chunk mcp"},
		{"partial and absent", map[string]core.CapState{"chunkhound": core.CapPartial}, "chunk~"},
		{"present and absent", map[string]core.CapState{"chunkhound": core.CapPresent}, "chunk"},
		{"empty", nil, "-"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cellIntegrations(core.Worktree{Caps: tc.caps}, ctx); got != tc.want {
				t.Errorf("cellIntegrations = %q, want %q", got, tc.want)
			}
		})
	}
	if got := cellIntegrations(core.Worktree{}, columnContext{}); got != "-" {
		t.Errorf("no applicable capability must render %q, got %q", "-", got)
	}
}

// TestCapabilityHeadersDoNotCollide pins the registry's collision guard: the
// real capability set must build, and a header that would overwrite a core
// column must panic instead of silently changing its shrink behavior.
func TestCapabilityHeadersDoNotCollide(t *testing.T) {
	_ = columnRegistryFor(harness.Capabilities())
	defer func() {
		if recover() == nil {
			t.Fatal("colliding capability header must panic")
		}
	}()
	columnRegistryFor([]harness.Capability{harness.NewCapability("path", "path", nil)})
}

// TestCapabilityApplicability pins the n/a distinction: a capability no
// worktree uses is not applicable, while an applicable one absent here is "-".
func TestCapabilityApplicability(t *testing.T) {
	wts := []core.Worktree{
		{Path: "/a", Caps: map[string]core.CapState{"mcp": core.CapPresent}},
		{Path: "/b", Caps: map[string]core.CapState{"chunkhound": core.CapPartial}},
	}
	active := harness.ActiveCapabilities(wts)
	for _, id := range []string{"mcp", "chunkhound"} {
		if !harness.Applicable(active, id) {
			t.Errorf("%s must be applicable: %v", id, active)
		}
	}
	if harness.Applicable(active, "claude") {
		t.Errorf("claude must be n/a: %v", active)
	}
	got := integrationStates(wts[0], active)
	// Derive the expected set so registering a new agent does not break a test
	// whose purpose is the n/a vs - distinction.
	want := map[string]string{}
	for _, c := range harness.Capabilities() {
		switch c.ID() {
		case "mcp":
			want[c.ID()] = "yes"
		case "chunkhound":
			want[c.ID()] = "-"
		default:
			want[c.ID()] = "n/a"
		}
	}
	if !maps.Equal(got, want) {
		t.Fatalf("states = %v, want %v", got, want)
	}
}

// TestMCPCapabilityEquallySupported pins the equal-support contract: every
// recognized MCP config — shared or harness-native — lights mcp, while the
// config a harness reads also lights that harness. A corrupt config counts as
// absent for both.
