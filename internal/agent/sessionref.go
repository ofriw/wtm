package agent

import "bufio"

// SessionIndex maps a canonical worktree cwd to its session files. It is built
// once per command via indexSessions so discovery costs one walk per harness
// instead of one per worktree.
type SessionIndex map[string][]SessionRef

// SessionRef carries an owned file, the boundary for empty-dir cleanup, the
// harness that owns it, and the cwd the session was recorded from, so usage
// loads without re-resolving the harness and prices with the session's own
// settings, not the worktree root's.
type SessionRef struct {
	Path       string
	Group      string
	Harness    string
	Cwd        string
	Root       string
	RootTarget string
	Owner      func(*bufio.Reader) (string, error)
}
