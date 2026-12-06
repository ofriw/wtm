//go:build !windows

package fs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wtm/internal/testutil"

	"golang.org/x/sys/unix"
)

// control_file_unix_test.go — the hostile-file cases for ReadControlFile: a
// FIFO or a symlink to a FIFO must never hang a control-file reader. The type
// check runs on the opened handle (OpenRegularFile), so refusal happens without
// blocking and without a window where the path can be swapped.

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
		if !errors.Is(err, ErrNotRegularFile) {
			t.Fatalf("read = %v, want ErrNotRegularFile", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("guarded read blocked on a FIFO")
	}
}

func TestReadControlFileRejectsFIFO(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	mkfifo(t, path)
	assertRefusedQuickly(t, func() error {
		_, err := ReadControlFile(path)
		return err
	})
}

func TestReadControlFileRejectsSymlinkToFIFO(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	mkfifo(t, fifo)
	link := filepath.Join(dir, "settings.json")
	if err := os.Symlink(fifo, link); err != nil {
		t.Fatal(err)
	}
	assertRefusedQuickly(t, func() error {
		_, err := ReadControlFile(link)
		return err
	})
}

func TestReadControlFileAllowsSymlinkToRegularFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.json")
	testutil.WriteFile(t, target, `{"ok":true}`, 0o600)
	link := filepath.Join(dir, "settings.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	b, err := ReadControlFile(link)
	if err != nil || string(b) != `{"ok":true}` {
		t.Fatalf("symlinked control file = (%q, %v), want the target body", b, err)
	}
}

func TestReadControlFileRejectsSymlinkToDevice(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "settings.json")
	if err := os.Symlink("/dev/null", link); err != nil {
		t.Fatal(err)
	}
	// A device opens cleanly, so only a check on the handle can refuse it.
	assertRefusedQuickly(t, func() error {
		_, err := ReadControlFile(link)
		return err
	})
}

func TestReadControlFileRefusesFIFODespiteWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	mkfifo(t, path)
	// O_RDWR keeps a live writer on the FIFO without a blocking handshake, so a
	// type check that came after the open would read forever instead of refusing.
	writer, err := os.OpenFile(path, os.O_RDWR|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()
	assertRefusedQuickly(t, func() error {
		_, err := ReadControlFile(path)
		return err
	})
}

// TestReadControlFileCapsSymlinkTarget pins the review case: a symlink to a
// large regular file must hit the size cap, not read past it.
func TestReadControlFileCapsSymlinkTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.json")
	testutil.WriteFile(t, target, strings.Repeat("a", MaxControlFileBytes+1), 0o600)
	link := filepath.Join(dir, "settings.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	_, err := ReadControlFile(link)
	if !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("oversized symlink target = %v, want ErrFileTooLarge", err)
	}
}
