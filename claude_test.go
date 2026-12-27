package main

import (
	"path/filepath"
	"testing"
	"time"

	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/git"
	"wtm/internal/testutil"
)

func TestClaudeConfigDir(t *testing.T) {
	sb := sandbox(t)
	if got := agent.ClaudeAgent.ConfigDir(); got != sb.ClaudeDir {
		t.Fatalf("agent.ClaudeAgent.ConfigDir() = %q, want %q", got, sb.ClaudeDir)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if got, want := agent.ClaudeAgent.ConfigDir(), filepath.Join(sb.Home, ".claude"); got != want {
		t.Fatalf("default agent.ClaudeAgent.ConfigDir() = %q, want %q", got, want)
	}
}

// TestBuildWorktreeClaude pins the claude capability to the project or local
// settings file.
func TestBuildWorktreeClaude(t *testing.T) {
	for _, rel := range []string{"", agent.ClaudeSettingsFile, agent.ClaudeLocalSettingsFile} {
		t.Run(rel, func(t *testing.T) {
			root := t.TempDir()
			if rel != "" {
				testutil.WriteFile(t, filepath.Join(root, rel), "{}", 0o644)
			}
			w := buildWorktree(git.Worktree{Path: root, Main: true}, agent.SessionIndex{}, nil, nil, nil, time.Now())
			want := core.CapAbsent
			if rel != "" {
				want = core.CapPresent
			}
			if w.Caps["claude"] != want {
				t.Fatalf("%s: claude = %v, want %v", rel, w.Caps["claude"], want)
			}
		})
	}
	// A harness settings file is a presence signal, not a parsed config: even a
	// corrupt one counts as wired (contrast the MCP configs, which must parse).
	t.Run("corrupt settings still wired", func(t *testing.T) {
		root := t.TempDir()
		testutil.WriteFile(t, filepath.Join(root, agent.ClaudeSettingsFile), "{not json", 0o644)
		w := buildWorktree(git.Worktree{Path: root, Main: true}, agent.SessionIndex{}, nil, nil, nil, time.Now())
		if w.Caps["claude"] != core.CapPresent {
			t.Fatalf("corrupt settings: claude = %v, want present", w.Caps["claude"])
		}
	})
}
