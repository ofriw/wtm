package harness

import (
	"path/filepath"
	"strings"
	"testing"
	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/testutil"
)

// capability_test.go — the integration registry's state model, independent of
// rendering, so a cell refactor cannot silently change what "partial", absent
// and n/a mean.

func TestChunkhoundCapabilityState(t *testing.T) {
	cases := []struct {
		name string
		cfg  bool
		db   bool
		want core.CapState
	}{
		{"none", false, false, core.CapAbsent},
		{"config only", true, false, core.CapPartial},
		{"db only", false, true, core.CapPartial},
		{"both", true, true, core.CapPresent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if tc.cfg {
				testutil.WriteFile(t, filepath.Join(root, ChunkhoundConfigFile), "{}", 0o644)
			}
			if tc.db {
				testutil.WriteFile(t, ChunkhoundDBPath(root), "{}", 0o644)
			}
			in := CapInput{root: root, mcp: map[string]bool{}}
			if got := chunkhoundCapability.probe(in); got != tc.want {
				t.Fatalf("chunkhound = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMCPCapabilityEquallySupported(t *testing.T) {
	for _, rel := range MCPConfigFiles() {
		t.Run(rel, func(t *testing.T) {
			root := t.TempDir()
			testutil.WriteFile(t, filepath.Join(root, rel), "{}", 0o644)
			in := CapInput{root: root, mcp: MCPConfigs(root, nil)}
			if got := mcpCapability.probe(in); got != core.CapPresent {
				t.Errorf("%s: mcp = %v, want present", rel, got)
			}
		})
	}
	t.Run("corrupt counts as absent", func(t *testing.T) {
		root := t.TempDir()
		testutil.WriteFile(t, filepath.Join(root, agent.PiNativeMCPFile), "{not json", 0o644)
		in := CapInput{root: root, mcp: MCPConfigs(root, nil)}
		if got := mcpCapability.probe(in); got != core.CapAbsent {
			t.Errorf("corrupt config: mcp = %v, want absent", got)
		}
	})
}

func TestCapabilityTokens(t *testing.T) {
	seen, seenID := map[string]bool{}, map[string]bool{}
	for _, c := range Capabilities() {
		tok := strings.ToLower(c.token)
		switch {
		case len(c.token) < 2:
			t.Errorf("%s token %q: want at least 2 chars", c.id, c.token)
		case !strings.HasPrefix(strings.ToLower(c.id), tok):
			t.Errorf("%s token %q: want a prefix of the id", c.id, c.token)
		case seen[tok]:
			t.Errorf("%s token %q: duplicate", c.id, c.token)
		}
		if seenID[c.id] {
			t.Errorf("%s: duplicate capability id", c.id)
		}
		seen[tok], seenID[c.id] = true, true
	}
}

func TestAnyMCPConfig(t *testing.T) {
	if anyMCPConfig(MCPConfigs(t.TempDir(), nil)) {
		t.Fatal("empty root must not be MCP-configured")
	}
	for _, rel := range MCPConfigFiles() {
		root := t.TempDir()
		testutil.WriteFile(t, filepath.Join(root, rel), "{}", 0o644)
		if !anyMCPConfig(MCPConfigs(root, nil)) {
			t.Fatalf("%s must mark the root configured", rel)
		}
	}
}
