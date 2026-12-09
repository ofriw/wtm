package agent

// descriptors.go — the known harness descriptors.

// Pi reads per-project MCP servers from two mutually-exclusive configs:
// pi-mcp-adapter reads the repo-root project MCP file (shared with Claude
// Code); Pi's built-in MCP reads `.pi/mcp.json`, gated by project trust. Either
// may hold secrets, so wtm seeds both even when git ignores them.
const PiNativeMCPFile = ".pi/mcp.json"

const (
	ClaudeSettingsFile      = ".claude/settings.json"
	ClaudeLocalSettingsFile = ".claude/settings.local.json"
	claudeWorktreesDir      = ".claude/worktrees"
)

// PiAgent is the Pi.dev agent descriptor. ParseUsage is zero-valued; root
// wires it before any usage read (see wtm main.run).
var PiAgent = Agent{
	Name:          "pi",
	StatusToken:   "pi",
	StatusFiles:   []string{PiNativeMCPFile},
	MCPFiles:      []string{ProjectMCPFile, PiNativeMCPFile},
	SeedDir:       ".pi",
	ConfigDirEnv:  "PI_CODING_AGENT_DIR",
	ConfigDirRel:  []string{".pi", "agent"},
	SessionSubdir: "sessions",
	SessionOwner:  piSessionOwner,
}

// ClaudeAgent is the Claude Code agent descriptor. It shares the repo-root
// project MCP file with Pi's pi-mcp-adapter. `.claude/worktrees` holds Claude's
// own nested worktrees, so seeding must never copy it into a new checkout.
var ClaudeAgent = Agent{
	Name:          "claude",
	StatusToken:   "claude",
	StatusFiles:   []string{ClaudeSettingsFile, ClaudeLocalSettingsFile},
	MCPFiles:      []string{ProjectMCPFile},
	SeedFiles:     []string{"CLAUDE.local.md"},
	SeedDir:       ".claude",
	SeedSkip:      []string{claudeWorktreesDir},
	ConfigDirEnv:  "CLAUDE_CONFIG_DIR",
	ConfigDirRel:  []string{".claude"},
	SessionSubdir: "projects",
	SessionOwner:  claudeSessionOwner,
	// Claude writes tokens, not prices: the catalog must price them.
	CatalogRated: true,
}
