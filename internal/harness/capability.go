package harness

import (
	"path/filepath"
	"strings"

	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/fs"
	"wtm/internal/usage"
)

// capability.go — the integration registry. The grouped INTEGRATIONS cell, the
// opt-in --wide columns and the JSON contract all derive from Capabilities(),
// so a new integration is one descriptor, never a renderer or schema edit. The
// capState type itself moved to internal/core.

// CapInput is the per-worktree probe evidence. It carries the parsed MCP
// inventory so probes never re-parse a config.
type CapInput struct {
	root string
	mcp  map[string]bool
}

// Capability is one detectable integration: a stable id (also the JSON key and
// the --wide header), a short token the grouped cell shows, and its probe. token
// must be a prefix of id, so the grouped cell and --wide share one vocabulary.
type Capability struct {
	id    string
	token string
	probe func(CapInput) core.CapState
}

// NewCapInput builds the per-worktree probe evidence from its root and the
// parsed MCP inventory (see MCPConfigs).
func NewCapInput(root string, mcp map[string]bool) CapInput {
	return CapInput{root: root, mcp: mcp}
}

// NewCapability builds a Capability from its parts. Production capabilities
// come from Capabilities; the constructor exists so callers/tests can build a
// synthetic entry (e.g. the column-collision guard) without a probe fixture.
func NewCapability(id, token string, probe func(CapInput) core.CapState) Capability {
	return Capability{id: id, token: token, probe: probe}
}

// ID is the capability's stable id: also its JSON key and --wide header.
func (c Capability) ID() string { return c.id }

// capabilities is the SSOT. The fixed project integrations come first, then
// one per agent — so registering an agent in agents() also adds its token,
// wide column and JSON key with no edits here.
func Capabilities() []Capability {
	caps := []Capability{chunkhoundCapability, mcpCapability}
	for _, a := range agent.Agents() {
		caps = append(caps, capabilityOf(a))
	}
	return caps
}

var (
	// chunkhound is partial when only one of config/db exists: a half-set-up
	// workspace is a state the old CONFIG/DB columns could not express.
	chunkhoundCapability = Capability{
		id: "chunkhound", token: "chunk",
		probe: func(in CapInput) core.CapState {
			cfg := fs.Exists(filepath.Join(in.root, ChunkhoundConfigFile))
			db := fs.Exists(ChunkhoundDBPath(in.root))
			return presence(cfg && db, cfg || db)
		},
	}
	// mcp is MCP support of any kind: every recognized MCP config counts
	// equally (the shared project file, a harness's native config), so a
	// worktree wired through any one of them reads mcp=yes. The config that
	// wires a harness additionally lights that harness's own capability.
	mcpCapability = Capability{
		id: "mcp", token: "mcp",
		probe: func(in CapInput) core.CapState { return presentIf(anyMCPConfig(in.mcp)) },
	}
)

func presentIf(ok bool) core.CapState {
	if ok {
		return core.CapPresent
	}
	return core.CapAbsent
}

// presence reports partial when only some of a capability's artifacts exist.
func presence(full, some bool) core.CapState {
	switch {
	case full:
		return core.CapPresent
	case some:
		return core.CapPartial
	default:
		return core.CapAbsent
	}
}

// capabilityStates classifies one worktree for every registered capability.
func CapabilityStates(in CapInput) map[string]core.CapState {
	states := make(map[string]core.CapState, len(Capabilities()))
	for _, c := range Capabilities() {
		states[c.id] = c.probe(in)
	}
	return states
}

// activeCapabilities keeps, in registry order, the capabilities at least one
// worktree carries. A capability no worktree carries is not applicable to the
// project: it stays out of the grouped cell but reports "n/a" in wide/JSON.
func ActiveCapabilities(wts []core.Worktree) []Capability {
	var active []Capability
	for _, c := range Capabilities() {
		if anyWorktreeHas(wts, c.id) {
			active = append(active, c)
		}
	}
	return active
}

func anyWorktreeHas(wts []core.Worktree, id string) bool {
	for _, w := range wts {
		if w.Caps[id] != core.CapAbsent {
			return true
		}
	}
	return false
}

func Applicable(active []Capability, id string) bool {
	for _, c := range active {
		if c.id == id {
			return true
		}
	}
	return false
}

// isCapabilityHeader reports whether a grid header names a registered
// capability, so ui styling keys off the registry instead of a column list.
// Headers are always upper-cased from capability ids, so exact match suffices.
func IsCapabilityHeader(header string) bool {
	for _, c := range Capabilities() {
		if header == strings.ToUpper(c.id) {
			return true
		}
	}
	return false
}

// groupedToken renders a capability the worktree carries: the token when fully
// wired, token~ when partial (shared notExactMarker). Absent capabilities never
// reach here.
func (c Capability) GroupedToken(s core.CapState) string {
	if s == core.CapPartial {
		return c.token + usage.NotExactMarker
	}
	return c.token
}

// wideText is the --wide/JSON state word. inUse false yields "n/a", which
// keeps "this project does not use it" distinct from an applicable-but-absent
// "-".
func WideText(s core.CapState, inUse bool) string {
	if !inUse {
		return "n/a"
	}
	switch s {
	case core.CapPresent:
		return "yes"
	case core.CapPartial:
		return "partial"
	default:
		return usage.DashValue
	}
}
