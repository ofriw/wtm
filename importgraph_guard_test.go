package main

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// importRule pins a leaf directory to its allowed non-stdlib imports.
type importRule struct {
	dir            string
	exceptions     []string // extra allowed import paths for production files (exact; subpackages only for golang.org/x/sys)
	testExceptions []string // extra allowed import paths for test files only
}

// importGraphRules pins the leaf-package allowlist: each leaf may import only
// the standard library plus its documented exceptions below; test files may
// additionally import each rule's testExceptions. Any other internal or
// third-party import breaks the boundary. Focused guard for the phase-2
// leaves; the full import-graph guard lands in #19.
var importGraphRules = []importRule{
	{"internal/fs", []string{"golang.org/x/sys"}, []string{"wtm/internal/testutil"}},
	{"internal/git", []string{"wtm/internal/fs"}, []string{"wtm/internal/testutil"}},
	{"internal/testutil", nil, nil},
}

// modulePath is this module's import prefix, read from go.mod so a rename of
// the module can never silently change what the guard treats as internal.
var modulePath = loadModulePath()

func loadModulePath() string {
	b, err := os.ReadFile("go.mod")
	if err != nil {
		panic(fmt.Sprintf("read go.mod: %v", err))
	}
	for _, line := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(line, "module "); ok {
			return strings.TrimSpace(rest)
		}
	}
	panic("go.mod: module line missing")
}

// stdlibPkgs is the set of standard-library import paths from the Go toolchain,
// so a dotless third-party path (e.g. cgo's C) is never mistaken for stdlib.
var stdlibPkgs = sync.OnceValue(func() map[string]bool {
	out, err := exec.Command("go", "list", "std").Output()
	if err != nil {
		panic(fmt.Sprintf("go list std: %v", err))
	}
	m := make(map[string]bool)
	for _, line := range strings.Split(string(out), "\n") {
		if line != "" {
			m[line] = true
		}
	}
	return m
})

// stdlibImport reports whether p is a standard-library package.
func stdlibImport(p string) bool {
	return stdlibPkgs()[p]
}

// leafImportAllowed reports whether leaf dir d may import p. Test files may
// additionally use the rule's testExceptions; production files may not.
func leafImportAllowed(d, p string, isTest bool) bool {
	if stdlibImport(p) {
		return true
	}
	for _, rule := range importGraphRules {
		if rule.dir == d {
			for _, e := range rule.exceptions {
				// Subpackages are allowed only for golang.org/x/sys; every other
				// exception (here wtm/internal/fs) must match exactly.
				if p == e || (strings.HasPrefix(e, "golang.org/x/sys") && strings.HasPrefix(p, e+"/")) {
					return true
				}
			}
			if isTest {
				for _, e := range rule.testExceptions {
					if p == e {
						return true
					}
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

// checkLeafImports parses Go files under rule.dir and returns a message per
// import outside the allowlist (or per malformed literal): production files
// against exceptions, test files against exceptions plus testExceptions.
// Callers decide how to report them.
func checkLeafImports(t *testing.T, rule importRule) []string {
	t.Helper()
	var bad []string
	fset := token.NewFileSet()
	err := filepath.WalkDir(rule.dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		isTest := strings.HasSuffix(path, "_test.go")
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
			if !leafImportAllowed(rule.dir, name, isTest) {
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

// TestImportGraphGuardWalksTestFiles pins that the guard checks _test.go files
// too: a test file importing a package outside the rule's testExceptions must
// fail.
func TestImportGraphGuardWalksTestFiles(t *testing.T) {
	dir := t.TempDir()
	body := "package leaf\nimport \"wtm/internal/testutil\"\n"
	if err := os.WriteFile(filepath.Join(dir, "leaf_test.go"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	violations := checkLeafImports(t, importRule{dir: dir})
	if len(violations) != 1 {
		t.Fatalf("guard reported %d violations, want 1 for test-file import: %v", len(violations), violations)
	}
}

// TestImportGraphGuardRejectsNonStdlibDotless pins that stdlib classification
// comes from the toolchain, not a dot heuristic: cgo's C and a bare internal
// segment are not stdlib, while real std packages still are.
func TestImportGraphGuardRejectsNonStdlibDotless(t *testing.T) {
	for _, p := range []string{"C", "internal/secret", modulePath + "/internal/fs"} {
		if stdlibImport(p) {
			t.Errorf("stdlibImport(%q) = true, want false", p)
		}
	}
	for _, p := range []string{"fmt", "os/exec", "runtime/cgo", "internal/abi"} {
		if !stdlibImport(p) {
			t.Errorf("stdlibImport(%q) = false, want true", p)
		}
	}
}

// TestImportGraphGuardFsExceptionIsExact pins that golang.org/x/sys keeps
// subpackage access while wtm/internal/fs does not.
func TestImportGraphGuardFsExceptionIsExact(t *testing.T) {
	if !leafImportAllowed("internal/git", "wtm/internal/fs", false) {
		t.Error("exact wtm/internal/fs must be allowed for internal/git")
	}
	if leafImportAllowed("internal/git", "wtm/internal/fs/sub", false) {
		t.Error("subpackage wtm/internal/fs/sub must be rejected for internal/git")
	}
	if !leafImportAllowed("internal/fs", "golang.org/x/sys/unix", false) {
		t.Error("x/sys subpackage must be allowed for internal/fs")
	}
}

// TestModulePathMatchesGoMod pins the guard's module prefix to go.mod so a
// module rename surfaces as a failure instead of silently weakening the guard.
func TestModulePathMatchesGoMod(t *testing.T) {
	if modulePath != "wtm" {
		t.Errorf("modulePath = %q, want wtm", modulePath)
	}
}
