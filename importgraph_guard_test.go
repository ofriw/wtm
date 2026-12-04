package main

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// importGraphRules pins the leaf-package allowlist: each leaf may import only
// the standard library plus its documented exceptions below. Any other
// internal or third-party import breaks the boundary. Focused guard for the
// phase-2 leaves; the full import-graph guard lands in #19.
var importGraphRules = []struct {
	dir        string
	exceptions []string // extra allowed import paths (exact or subpackage)
}{
	{"internal/fs", []string{"golang.org/x/sys"}},
	{"internal/git", []string{"wtm/internal/fs"}},
}

// moduleRoot is this module's import prefix; paths under it are internal and
// never standard library.
const moduleRoot = "wtm"

// stdlibImport reports whether p is a standard-library package: its first path
// element contains no dot and is not the module root (e.g. "fmt" vs
// "github.com/x" or "wtm/internal/fs").
func stdlibImport(p string) bool {
	i := strings.IndexByte(p, '/')
	if i < 0 {
		i = len(p)
	}
	return !strings.Contains(p[:i], ".") && p[:i] != moduleRoot
}

// leafImportAllowed reports whether leaf dir d may import p.
func leafImportAllowed(d, p string) bool {
	if stdlibImport(p) {
		return true
	}
	for _, rule := range importGraphRules {
		if rule.dir == d {
			for _, e := range rule.exceptions {
				if p == e || strings.HasPrefix(p, e+"/") {
					return true
				}
			}
		}
	}
	return false
}

// TestImportGraphLeafBoundaries parses every non-test Go file under the leaf
// dirs and fails on any import outside the allowlist.
func TestImportGraphLeafBoundaries(t *testing.T) {
	fset := token.NewFileSet()
	for _, rule := range importGraphRules {
		err := filepath.WalkDir(rule.dir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				return fmt.Errorf("parse %s: %w", path, err)
			}
			for _, imp := range f.Imports {
				if name := strings.Trim(imp.Path.Value, `"`); !leafImportAllowed(rule.dir, name) {
					t.Errorf("%s imports %s, not allowed for %s", path, name, rule.dir)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
