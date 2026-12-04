package main

import (
	"bytes"
	"encoding/json"
	iofs "io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"wtm/internal/fs"
	"wtm/internal/testutil"
)

// filesystem_regression_test.go — Tier-1 filesystem contracts (canonical
// paths, copy/clone trees, JSON IO) exercised against the real filesystem.
// No mocks or stubs.

func TestCanonical(t *testing.T) {
	root := fs.Canonical(t.TempDir())

	t.Run("clean", func(t *testing.T) {
		sep := string(filepath.Separator)
		got := fs.Canonical(root + sep + "a" + sep + ".." + sep + "x")
		if want := filepath.Join(root, "x"); got != want {
			t.Fatalf("canonical = %q, want %q", got, want)
		}
	})

	t.Run("idempotent", func(t *testing.T) {
		once := fs.Canonical(filepath.Join(root, "missing"))
		if twice := fs.Canonical(once); twice != once {
			t.Fatalf("canonical not idempotent: %q -> %q", once, twice)
		}
	})

	t.Run("symlinked ancestor preserves non-existent tail", func(t *testing.T) {
		base := t.TempDir()
		real := filepath.Join(base, "real")
		if err := os.MkdirAll(filepath.Join(real, "kid"), 0o755); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(base, "link")
		testutil.MustSymlink(t, real, link)
		got := fs.Canonical(filepath.Join(link, "gone"))
		if want := filepath.Join(fs.Canonical(real), "gone"); got != want {
			t.Fatalf("canonical = %q, want %q", got, want)
		}
	})

	t.Run("relative path", func(t *testing.T) {
		t.Chdir(root)
		got := fs.Canonical("sub/./gone")
		if want := filepath.Join("sub", "gone"); got != want {
			t.Fatalf("canonical = %q, want %q", got, want)
		}
	})
}

func TestCopyFile(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src.txt")
	testutil.WriteFile(t, src, "hello", 0o600)
	testutil.ChmodTest(t, src, 0o600)

	dst := filepath.Join(t.TempDir(), "dst.txt")
	if err := fs.CopyFile(src, dst); err != nil {
		t.Fatalf("copyFile: %v", err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "hello" {
		t.Fatalf("content = %q, want hello", b)
	}
	testutil.FsAssertMode(t, dst, 0o600)

	testutil.WriteFile(t, dst, "old", 0o644)
	if err := fs.CopyFile(src, dst); err != nil {
		t.Fatalf("copyFile overwrite: %v", err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "hello" {
		t.Fatalf("overwritten content = %q, want hello", b)
	}
}

func TestCloneDir(t *testing.T) {
	src := t.TempDir()
	testutil.FsWriteTree(t, src)
	dst := filepath.Join(t.TempDir(), "clone")
	if err := fs.CloneDir(src, dst); err != nil {
		t.Fatalf("cloneDir: %v", err)
	}
	want := fsWalkFiles(t, src)
	fsDropExcluded(want)
	if got := fsWalkFiles(t, dst); !reflect.DeepEqual(got, want) {
		t.Fatalf("clone tree = %#v, want %#v", got, want)
	}
	for _, rel := range testutil.FsExcludedRels() {
		if fs.Exists(filepath.Join(dst, filepath.FromSlash(rel))) {
			t.Fatalf("clone kept excluded %s", rel)
		}
	}
}

func TestWriteJSONContract(t *testing.T) {
	p := filepath.Join(t.TempDir(), "out.json")
	in := map[string]any{"known": 1, "extra": "x"}
	if err := fs.WriteJSON(p, in); err != nil {
		t.Fatalf("fs.WriteJSON: %v", err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(b, []byte("\n")) {
		t.Fatalf("must end with newline: %q", b)
	}
	if !bytes.Contains(b, []byte("\n  \"known\"")) || bytes.Contains(b, []byte("\t")) {
		t.Fatalf("must use 2-space indent, got %q", b)
	}
	testutil.FsAssertMode(t, p, 0o644)

	var out map[string]json.RawMessage
	if err := fs.ReadJSON(p, &out); err != nil {
		t.Fatalf("readJSON round-trip: %v", err)
	}
	if string(out["known"]) != "1" || string(out["extra"]) != `"x"` {
		t.Fatalf("round-trip lost keys: %v", out)
	}
}

func TestWriteJSONPreservesExistingMode(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "secret.json")
	testutil.WriteFile(t, p, "{}\n", 0o600)
	testutil.ChmodTest(t, p, 0o600)
	if err := fs.WriteJSON(p, map[string]any{"token": "x"}); err != nil {
		t.Fatalf("fs.WriteJSON: %v", err)
	}
	testutil.FsAssertMode(t, p, 0o600)
	testutil.AssertAtomicDirectory(t, dir, filepath.Base(p), false)
}

func TestPrintJSON(t *testing.T) {
	out := captureStdout(t, func() {
		if err := fs.PrintJSON(map[string]any{"a": 1}); err != nil {
			t.Errorf("printJSON: %v", err)
		}
	})
	if want := "{\n  \"a\": 1\n}\n"; out != want {
		t.Fatalf("printJSON = %q, want %q", out, want)
	}
}

func TestExists(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	testutil.WriteFile(t, file, "x", 0o644)
	if !fs.Exists(file) || !fs.Exists(dir) {
		t.Fatal("existing file/dir must report true")
	}
	if fs.Exists(filepath.Join(dir, "missing")) {
		t.Fatal("missing path must report false")
	}
}

// TestWriteJSONStatFailureReturnsError pins the privacy boundary: when the
// existing mode cannot be read, fs.WriteJSON must fail instead of defaulting to
// 0644 and widening a private file. A self-referential link makes stat fail
// with a cause other than "missing", which a plain existence check hides.
func TestWriteJSONStatFailureReturnsError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink loops need privileges on Windows")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "secret.json")
	if err := os.Symlink(filepath.Base(p), p); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := fs.WriteJSON(p, map[string]any{"token": "x"}); err == nil {
		t.Fatal("fs.WriteJSON must surface the stat failure instead of defaulting to 0644")
	}
	info, err := os.Lstat(p)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("private path was replaced: info=%v err=%v", info, err)
	}
	testutil.AssertAtomicDirectory(t, dir, filepath.Base(p), false)
}

func fsWalkFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	m := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d iofs.DirEntry, err error) error {
		if err != nil || p == root {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case d.Type()&iofs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			m[rel] = "link:" + target
		case d.IsDir():
			m[rel] = "dir"
		default:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			m[rel] = string(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func fsDropExcluded(m map[string]string) {
	for k := range m {
		for _, seg := range strings.Split(k, "/") {
			if seg == "daemon.log" || seg == "watchman" || seg == ".watchman" {
				delete(m, k)
				break
			}
		}
	}
}
