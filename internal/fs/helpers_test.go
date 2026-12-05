package fs

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"wtm/internal/testutil"
)

// fs-only fixtures. They are used by internal/fs tests exclusively, so they
// live with the package instead of the module-wide testutil home.

// FsAssertMode asserts path's permission bits, skipping on Windows where POSIX
// permission bits are not enforced.
func FsAssertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%s mode = %o, want %o", path, got, want)
	}
}

// AssertAtomicDirectory asserts that dir contains exactly one entry named name,
// which is a directory when isDir is true.
func AssertAtomicDirectory(t *testing.T, dir, name string, isDir bool) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != name || entries[0].IsDir() != isDir {
		t.Fatalf("directory must contain only %q (directory=%v): %v", name, isDir, entries)
	}
}

// ChmodTest pins permission bits regardless of umask, failing on error.
func ChmodTest(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// FsWriteTree seeds a tree with live daemon sidecars (top-level and nested)
// plus sibling files that must survive every copy.
func FsWriteTree(t *testing.T, root string) {
	t.Helper()
	for _, rel := range []string{
		"a.txt", "keep.txt", "daemon.log",
		"sub/b.txt", "sub/daemon.log",
		"watchman/state", "sub/watchman/state",
		".watchman/state", "sub/.watchman/state",
	} {
		testutil.WriteFile(t, filepath.Join(root, filepath.FromSlash(rel)), rel, 0o644)
	}
}

// FsExcludedRels lists the entries copy/clone must never carry over.
func FsExcludedRels() []string {
	return []string{"daemon.log", "sub/daemon.log", "watchman", "sub/watchman", ".watchman", "sub/.watchman"}
}
