package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wtm/internal/agent"
	"wtm/internal/testutil"
)

func TestPiAgentDir(t *testing.T) {
	sb := sandbox(t)
	if got := agent.PiAgent.ConfigDir(); got != sb.AgentDir {
		t.Fatalf("agent.PiAgent.ConfigDir() = %q, want %q", got, sb.AgentDir)
	}
	t.Setenv("PI_CODING_AGENT_DIR", "")
	if got, want := agent.PiAgent.ConfigDir(), filepath.Join(sb.Home, ".pi", "agent"); got != want {
		t.Fatalf("default agent.PiAgent.ConfigDir() = %q, want %q", got, want)
	}
}

func TestSessionCWD(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{"valid", "{\"cwd\":\"/x\"}\n", "/x"},
		{"missing cwd key", "{\"id\":\"a\"}\n", ""},
		{"malformed json", "not json\n", ""},
		{"empty file", "", ""},
		{"no trailing newline", "{\"cwd\":\"/y\"}", "/y"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, fmt.Sprintf("s%d.jsonl", i))
			testutil.WriteFile(t, p, tc.content, 0o644)
			if got, err := agent.PiAgent.ReadSessionOwner(p); err != nil || got != tc.want {
				t.Fatalf("session owner = %q, error %v, want %q", got, err, tc.want)
			}
		})
	}

	t.Run("oversize header returns empty", func(t *testing.T) {
		p := filepath.Join(dir, "big.jsonl")
		testutil.WriteFile(t, p, "{\"cwd\":\""+strings.Repeat("a", agent.MaxSessionHeader)+"\"}\n", 0o644)
		if got, err := agent.PiAgent.ReadSessionOwner(p); err != nil || got != "" {
			t.Fatalf("oversize must return empty, got %d chars, error %v", len(got), err)
		}
	})

	t.Run("nonexistent path reports error", func(t *testing.T) {
		if got, err := agent.PiAgent.ReadSessionOwner(filepath.Join(dir, "nope")); !os.IsNotExist(err) || got != "" {
			t.Fatalf("nonexistent must report missing path, got %q, error %v", got, err)
		}
	})
}
