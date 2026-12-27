//go:build !windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wtm/internal/agent"
	"wtm/internal/fs"
	"wtm/internal/harness"
	"wtm/internal/testutil"
	"wtm/internal/usage"

	"golang.org/x/sys/unix"
)

// control_file_unix_test.go — hostile control files (FIFO, device symlink,
// oversized) refused at the command boundary: catalog loads, the Claude
// account, MCP config, and the shared stores. The primitive ReadControlFile
// cases live in internal/fs.

func mkfifo(t *testing.T, path string) {
	t.Helper()
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertRefusedQuickly(t *testing.T, read func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- read() }()
	select {
	case err := <-done:
		if !errors.Is(err, fs.ErrNotRegularFile) {
			t.Fatalf("read = %v, want ErrNotRegularFile", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("guarded read blocked on a FIFO")
	}
}

// TestLoadCatalogRejectsFIFO pins the status hang: a FIFO at WTM_RATES is the
// catalog path status cannot work without, so its read must refuse the handle
// instead of blocking forever in open(2).
func TestLoadCatalogRejectsFIFO(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rates.json")
	mkfifo(t, path)
	t.Setenv("WTM_RATES", path)
	assertRefusedQuickly(t, func() error {
		_, err := usage.LoadCatalog(nowFunc())
		return err
	})
}

// TestLoadCatalogRejectsSymlinkToFIFO covers the same hang behind a link, which
// is the shape a copied or committed cache path takes.
func TestLoadCatalogRejectsSymlinkToFIFO(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "rates.fifo")
	mkfifo(t, fifo)
	link := filepath.Join(dir, "rates.json")
	if err := os.Symlink(fifo, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WTM_RATES", link)
	assertRefusedQuickly(t, func() error {
		_, err := usage.LoadCatalog(nowFunc())
		return err
	})
}

func TestReadClaudeAccountRejectsFIFO(t *testing.T) {
	env := sandbox(t)
	path := filepath.Join(env.ClaudeDir, ".claude.json")
	mkfifo(t, path)
	var subs usage.Subscriptions
	done := make(chan struct{})
	go func() { subs = usage.LoadSubscriptions(true); close(done) }()
	select {
	case <-done:
		if !errors.Is(subs.ClaudeErr, fs.ErrNotRegularFile) {
			t.Fatalf("claude err = %v, want ErrNotRegularFile", subs.ClaudeErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("guarded read blocked on a FIFO")
	}
}

// TestValidMCPConfigRejectsFIFO pins the unconditional repo vector: a committed
// .mcp.json symlink/FIFO must be refused with a warning, never opened. It
// drives the scan through harness.MCPConfigs (the exported boundary) rather
// than the private validator, so the refusal is pinned end-to-end.
func TestValidMCPConfigRejectsFIFO(t *testing.T) {
	root := t.TempDir()
	mkfifo(t, filepath.Join(root, agent.ProjectMCPFile))
	events := make(chan progressEvent, 1)
	p := &progress{ctx: context.Background(), events: events}
	done := make(chan map[string]bool, 1)
	go func() { done <- harness.MCPConfigs(root, p) }()
	select {
	case configs := <-done:
		if configs[agent.ProjectMCPFile] {
			t.Fatal("a FIFO MCP config must count as absent")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("MCPConfigs blocked on a FIFO")
	}
	select {
	case ev := <-events:
		if ev.kind != evNotice || !strings.Contains(ev.text, agent.ProjectMCPFile) || !strings.Contains(ev.text, "not a regular file") {
			t.Fatalf("warning = %+v, want the path and the refusal reason", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("FIFO MCP config was refused without a warning")
	}
}

// wtmHome points HOME at a temp dir and returns its .wtm store directory.
func wtmHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".wtm")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// controlStores names the two command-wide control files and their readers.
func controlStores() []struct {
	name string
	file string
	read func() error
} {
	return []struct {
		name string
		file string
		read func() error
	}{
		{"settings", "settings.json", func() error { _, _, err := loadSettings(); return err }},
		{"temp store", "temp.json", func() error { _, err := readTempStoreUnlocked(); return err }},
	}
}

// TestControlStoresRejectFIFO pins the command-wide hang: status, add, gc and
// delete all read these stores, so a FIFO must be refused before open(2) blocks.
func TestControlStoresRejectFIFO(t *testing.T) {
	for _, tc := range controlStores() {
		t.Run(tc.name, func(t *testing.T) {
			mkfifo(t, filepath.Join(wtmHome(t), tc.file))
			assertRefusedQuickly(t, tc.read)
		})
	}
}

// TestControlStoresRejectOversizedFile pins the size cap on the command-wide
// readers, not just the primitive.
func TestControlStoresRejectOversizedFile(t *testing.T) {
	for _, tc := range controlStores() {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(wtmHome(t), tc.file)
			testutil.WriteFile(t, path, strings.Repeat("a", fs.MaxControlFileBytes+1), 0o600)
			if err := tc.read(); !errors.Is(err, fs.ErrFileTooLarge) {
				t.Fatalf("%s = %v, want ErrFileTooLarge", tc.file, err)
			}
		})
	}
}
