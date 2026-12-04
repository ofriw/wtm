package fs

import (
	"os"
	"path/filepath"
	"testing"

	"wtm/internal/testutil"
)

// copy_test.go — Tier-1 copy/clone contracts restored during leaf extraction:
// symlink replication (incl. dangling), copy fallback modes, sidecar exclusion,
// and direct sidecar removal. Exercises the same pitfalls as the root-level
// composition test, at the primitive boundary.

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
}

func TestCopyLink(t *testing.T) {
	src := filepath.Join(t.TempDir(), "link")
	mustSymlink(t, "target-file", src)

	dst := filepath.Join(t.TempDir(), "out", "link")
	if err := copyLink(src, dst); err != nil {
		t.Fatalf("copyLink: %v", err)
	}
	if got, err := os.Readlink(dst); err != nil || got != "target-file" {
		t.Fatalf("readlink = (%q,%v), want target-file", got, err)
	}

	// Dangling targets must survive without dereferencing.
	dangle := filepath.Join(t.TempDir(), "dangle")
	mustSymlink(t, "does-not-exist", dangle)
	dst2 := filepath.Join(t.TempDir(), "d2")
	if err := copyLink(dangle, dst2); err != nil {
		t.Fatalf("copyLink dangling: %v", err)
	}
	if got, _ := os.Readlink(dst2); got != "does-not-exist" {
		t.Fatalf("dangling readlink = %q", got)
	}
}

func TestCopyTree(t *testing.T) {
	t.Run("dirs files and modes", func(t *testing.T) {
		src := t.TempDir()
		dst := filepath.Join(t.TempDir(), "dst")
		testutil.FsWriteTree(t, src)
		testutil.ChmodTest(t, filepath.Join(src, "sub"), 0o700)
		testutil.ChmodTest(t, filepath.Join(src, "a.txt"), 0o640)
		if err := copyTree(src, dst); err != nil {
			t.Fatalf("copyTree: %v", err)
		}
		for _, rel := range []string{"a.txt", "keep.txt", "sub/b.txt"} {
			b, _ := os.ReadFile(filepath.Join(dst, filepath.FromSlash(rel)))
			if string(b) != rel {
				t.Fatalf("%s content = %q, want %q", rel, b, rel)
			}
		}
		testutil.FsAssertMode(t, filepath.Join(dst, "sub"), 0o700)
		testutil.FsAssertMode(t, filepath.Join(dst, "a.txt"), 0o640)
	})

	t.Run("excludes daemon sidecars including nested", func(t *testing.T) {
		src := t.TempDir()
		dst := filepath.Join(t.TempDir(), "dst")
		testutil.FsWriteTree(t, src)
		if err := copyTree(src, dst); err != nil {
			t.Fatalf("copyTree: %v", err)
		}
		for _, rel := range testutil.FsExcludedRels() {
			if Exists(filepath.Join(dst, filepath.FromSlash(rel))) {
				t.Fatalf("excluded %s was copied", rel)
			}
		}
		if !Exists(filepath.Join(dst, "keep.txt")) || !Exists(filepath.Join(dst, "sub", "b.txt")) {
			t.Fatal("siblings of excluded entries must survive")
		}
	})

	t.Run("does not dereference symlinks", func(t *testing.T) {
		src := t.TempDir()
		dst := filepath.Join(t.TempDir(), "dst")
		testutil.WriteFile(t, filepath.Join(src, "a.txt"), "A", 0o644)
		mustSymlink(t, "a.txt", filepath.Join(src, "link"))
		if err := copyTree(src, dst); err != nil {
			t.Fatalf("copyTree: %v", err)
		}
		info, err := os.Lstat(filepath.Join(dst, "link"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Fatal("link was dereferenced")
		}
		if got, _ := os.Readlink(filepath.Join(dst, "link")); got != "a.txt" {
			t.Fatalf("readlink = %q, want a.txt", got)
		}
	})
}

func TestRemoveExcluded(t *testing.T) {
	root := t.TempDir()
	testutil.FsWriteTree(t, root)
	if err := removeExcluded(root); err != nil {
		t.Fatalf("removeExcluded: %v", err)
	}
	for _, rel := range testutil.FsExcludedRels() {
		if Exists(filepath.Join(root, filepath.FromSlash(rel))) {
			t.Fatalf("excluded %s survived", rel)
		}
	}
	for _, rel := range []string{"a.txt", "keep.txt", "sub/b.txt"} {
		if !Exists(filepath.Join(root, filepath.FromSlash(rel))) {
			t.Fatalf("kept %s was removed", rel)
		}
	}
}
