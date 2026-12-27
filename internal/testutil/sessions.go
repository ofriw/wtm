package testutil

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TempTestTime is the shared fixed instant for mtime fixtures; JSON round-trips compare equal.
var TempTestTime = time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)

// MkAgentSession writes one JSONL session under configDir/subdir/dirName, pins mtime, returns path.
// Claude sessions use ClaudeTranscript (metadata before cwd-bearing record) instead of a header line.
func MkAgentSession(t *testing.T, configDir, subdir, wtPath, dirName string, mtime time.Time, claude bool) string {
	t.Helper()
	p := filepath.Join(configDir, subdir, dirName, dirName+".jsonl")
	line := fmt.Sprintf("{\"id\":%q,\"cwd\":%q}\n", dirName, wtPath)
	if claude {
		line = ClaudeTranscript(wtPath)
	}
	WriteFile(t, p, line, 0o644)
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return p
}

// SafetySession writes content under configDir/subdir/safety/name.jsonl and pins its mtime to age.
func SafetySession(t *testing.T, configDir, subdir, name, content string, age time.Time) string {
	t.Helper()
	p := filepath.Join(configDir, subdir, "safety", name+".jsonl")
	WriteFile(t, p, content, 0o600)
	if err := os.Chtimes(p, age, age); err != nil {
		t.Fatal(err)
	}
	return p
}

// MakeUnreadable chmods path unreadable, restoring at cleanup; hosts that can still read mode-000 skip.
func MakeUnreadable(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })
	if f, err := os.Open(path); err == nil {
		_ = f.Close()
		t.Skip("host allows reading mode-000 files")
	}
}

// HiddenSessionDirectory symlinks configDir/sessions/hidden to a dir holding one
// session file whose mtime stays mtime even after the file is appended to.
func HiddenSessionDirectory(t *testing.T, configDir string, mtime time.Time) string {
	t.Helper()
	target := t.TempDir()
	file := filepath.Join(target, "active.jsonl")
	WriteFile(t, file, "{}\n", 0o600)
	if err := os.Chtimes(target, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	WriteFile(t, file, "{}\n{}\n", 0o600)
	link := filepath.Join(configDir, "sessions", "hidden")
	MustSymlink(t, target, link)
	return link
}
