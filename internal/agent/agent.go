// Package agent owns the shared vocabulary between the harness side and the
// usage side of wtm: the integration descriptors, the session-parse contract,
// and the session-line protocol. It is a leaf so either side can move into its
// own package without importing the other.
package agent

import (
	"bufio"
	"os"
	"path/filepath"
)

// ProjectMCPFile is the repo-root project MCP config. Pi's pi-mcp-adapter and
// Claude Code both read it, so it is a shared constant, not a per-harness one.
const ProjectMCPFile = ".mcp.json"

// Agent describes one harness's per-worktree and per-user layout.
type Agent struct {
	Name          string
	StatusToken   string   // grouped-cell token; a prefix of name, guarded by TestCapabilityTokens
	StatusFiles   []string // repo-relative paths whose presence means the harness is wired
	MCPFiles      []string // MCP configs seeded even when git-ignored
	SeedFiles     []string // repo-relative files seeded only when git-ignored
	SeedDir       string   // tree walked per-file through the ignore gate
	SeedSkip      []string // repo-relative paths inside seedDir never copied
	ConfigDirEnv  string
	ConfigDirRel  []string // under home
	SessionSubdir string
	SessionOwner  func(*bufio.Reader) (string, error)
	// ParseUsage reads one session file into cost events, causal turn activity,
	// and the count of records that could have carried billed usage but were not
	// priced: unreadable records (bad JSON, timestamp, or oversized) and readable
	// records whose billing type is unsupported. A nonzero count lets the caller
	// warn and taint the total partial. Descriptors ship with ParseUsage
	// zero-valued; root wires it before any usage read.
	ParseUsage func(*bufio.Reader) (SessionParse, error)
	// CatalogRated marks a harness whose records carry tokens but no cost, so
	// the public catalog must price them (Claude Code); a self-pricing harness
	// (Pi) adds cost to each event.
	CatalogRated bool
}

// Agents is the SSOT for known harnesses: seeding, indexing and MCP status all
// iterate it. It returns value copies of the descriptor vars; ParseUsage
// wiring must assign the exported PiAgent/ClaudeAgent vars, not slice elements.
func Agents() []Agent { return []Agent{PiAgent, ClaudeAgent} }

// ConfigDirBase resolves the harness state base dir: the env override when set,
// else the user's home. An unset HOME yields "".
func (a Agent) ConfigDirBase() string {
	if d := os.Getenv(a.ConfigDirEnv); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

// ConfigDir resolves the harness state dir: the env override when set (used
// as-is, matching the original behavior), else the home base joined with
// ConfigDirRel. An unresolvable base yields "".
func (a Agent) ConfigDir() string {
	if d := os.Getenv(a.ConfigDirEnv); d != "" {
		return d
	}
	base := a.ConfigDirBase()
	if base == "" {
		return ""
	}
	return filepath.Join(append([]string{base}, a.ConfigDirRel...)...)
}

// ReadSessionOwner resolves the session owner per the descriptor's SessionOwner:
// Pi reads the first record only; Claude scans up to MaxSessionOwnerRecords for
// a cwd.
func (a Agent) ReadSessionOwner(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	return a.SessionOwner(bufio.NewReader(f))
}
