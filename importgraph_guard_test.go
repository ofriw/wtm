package main

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// importRule pins a leaf directory to its allowed non-stdlib imports.
type importRule struct {
	dir        string
	exceptions []string // extra allowed import paths (exact or subpackage)
}

// importGraphRules pins the leaf-package allowlist: each leaf may import only
// the standard library plus its documented exceptions below. Any other
// internal or third-party import breaks the boundary. Focused guard for the
// phase-2 leaves; the full import-graph guard lands in #19.
var importGraphRules = []importRule{
	{"internal/fs", []string{"golang.org/x/sys"}},
	{"internal/git", []string{"wtm/internal/fs"}},
	{"internal/testutil", nil},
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

// importPath decodes an import literal (imp.Path.Value) to its path string. The
// parser emits the literal exactly as written, so a raw (backtick) literal and
// an interpreted (quoted) literal must both decode to the same path; trimming
// quotes would leave the backtick behind and let a forbidden raw text pass the
// standard-library check.
func importPath(literal string) (string, error) {
	return strconv.Unquote(literal)
}

// checkLeafImports parses non-test Go files under rule.dir and returns a message
// per import outside the allowlist (or per malformed literal). Callers decide
// how to report them.
func checkLeafImports(t *testing.T, rule importRule) []string {
	t.Helper()
	var bad []string
	fset := token.NewFileSet()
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
			name, err := importPath(imp.Path.Value)
			if err != nil {
				bad = append(bad, fmt.Sprintf("%s: malformed import literal %s: %v", path, imp.Path.Value, err))
				continue
			}
			if !leafImportAllowed(rule.dir, name) {
				bad = append(bad, fmt.Sprintf("%s imports %s, not allowed for %s", path, name, rule.dir))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return bad
}

// TestImportGraphLeafBoundaries runs the leaf-boundary guard over every pinned
// leaf package and fails on each reported violation.
func TestImportGraphLeafBoundaries(t *testing.T) {
	for _, rule := range importGraphRules {
		for _, msg := range checkLeafImports(t, rule) {
			t.Error(msg)
		}
	}
}

// TestImportGraphGuardRejectsForbiddenLiterals runs the real parse→decode→
// allowlist path against a temp leaf importing wtm/internal/testutil as both an
// interpreted and a raw literal; a broken decoder would let the raw one pass.
func TestImportGraphGuardRejectsForbiddenLiterals(t *testing.T) {
	dir := t.TempDir()
	body := "package leaf\nimport (\n\t\"wtm/internal/testutil\"\n\t`wtm/internal/testutil`\n)\n"
	if err := os.WriteFile(filepath.Join(dir, "leaf.go"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	violations := checkLeafImports(t, importRule{dir: dir})
	if len(violations) != 2 {
		t.Fatalf("guard reported %d violations, want 2 (interpreted + raw literal): %v", len(violations), violations)
	}
}
