package harness

import (
	"fmt"
	"testing"
	"time"

	"wtm/internal/agent"
	"wtm/internal/testutil"
)

// sandbox isolates HOME/agent dirs via the shared testutil fixture.
func sandbox(t *testing.T) testutil.SandboxEnv {
	t.Helper()
	return testutil.Sandbox(t)
}

// mkSession writes a Pi session header pointing at wtPath and pins its mtime.
func mkSession(t *testing.T, wtPath, dirName string, mtime time.Time) string {
	t.Helper()
	return testutil.MkAgentSession(t, agent.PiAgent.ConfigDir(), "sessions", wtPath, dirName, mtime, false)
}

// mkClaudeSession writes Claude metadata before the cwd-bearing conversation
// record, matching transcripts where the first record cannot identify an owner.
func mkClaudeSession(t *testing.T, wtPath, dirName string, mtime time.Time) string {
	t.Helper()
	return testutil.MkAgentSession(t, agent.ClaudeAgent.ConfigDir(), "projects", wtPath, dirName, mtime, true)
}

// capturingProgress is the Progress seam double for white-box tests: it
// records Warnf calls so a test can pin that warnings route through the
// handle (never raw stderr) without depending on root progress internals.
// Root's real *progress routing to renderer notices is pinned by the root
// progress tests.
type capturingProgress struct {
	warns []string
}

func (c *capturingProgress) Detail(string) {}
func (c *capturingProgress) Abort() error  { return nil }
func (c *capturingProgress) Warnf(format string, a ...any) {
	c.warns = append(c.warns, fmt.Sprintf(format, a...))
}

var tempTestTime = testutil.TempTestTime

var tempNow = tempTestTime.Add(2 * time.Hour)
