package testutil

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// SandboxEnv is the isolated home fixture Sandbox builds.
type SandboxEnv struct {
	Home      string
	AgentDir  string
	ClaudeDir string
}

// setHomeEnv points os.UserHomeDir at home on every OS: it reads HOME on Unix
// and USERPROFILE on Windows, so tests must set both or the rewrite is a no-op.
func setHomeEnv(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if runtime.GOOS == "windows" {
		vol := filepath.VolumeName(home)
		t.Setenv("HOMEDRIVE", vol)
		t.Setenv("HOMEPATH", strings.TrimPrefix(home, vol))
	}
}

// Sandbox isolates HOME/agent dirs and pins locale/timezone. On Windows
// os.UserHomeDir reads USERPROFILE/HOMEDRIVE. The env names below mirror the
// root seams (seam_env.go, progress.go) as literals: testutil cannot import
// the root package, so the literals are the seam (see NowEnv in clock.go).
func Sandbox(t *testing.T) SandboxEnv {
	t.Helper()
	home := t.TempDir()
	agentDir := filepath.Join(home, "pi-agent")
	if err := os.MkdirAll(filepath.Join(agentDir, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	claudeDir := filepath.Join(home, "claude")
	if err := os.MkdirAll(filepath.Join(claudeDir, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	setHomeEnv(t, home)
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	// A metered key in the caller's environment would turn every Claude proof
	// unproven, so the sandbox clears the list the proof reads.
	for _, k := range []string{
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_UNIX_SOCKET",
		"CLAUDE_CODE_API_KEY_FILE_DESCRIPTOR", "CLAUDE_CODE_USE_BEDROCK",
		"CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY",
		"CLAUDE_CODE_USE_ANTHROPIC_AWS", "CLAUDE_CODE_USE_MANTLE",
	} {
		t.Setenv(k, "")
	}
	// Clear every host override that changes a price, a proof, or the clock:
	// a developer's pinned catalog or fake time must never leak into a test.
	for _, k := range []string{NowEnv, "WTM_CREATED_AT", "WTM_RATES", "WTM_CLAUDE_PARENT_SCOPE", "CLAUDE_CODE_CUSTOM_OAUTH_URL", "WTM_PROGRESS_DELAY"} {
		t.Setenv(k, "")
	}
	// Point the managed-settings list at a path that does not exist, so a
	// host's real /etc or /Library file cannot change a covered-cost test.
	t.Setenv("WTM_MANAGED_SETTINGS", filepath.Join(home, "absent-managed-settings.json"))
	t.Setenv("TZ", "UTC")
	t.Setenv("LC_ALL", "C")
	return SandboxEnv{Home: home, AgentDir: agentDir, ClaudeDir: claudeDir}
}
