package core

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"wtm/internal/fs"
	"wtm/internal/git"
)

func TestNormalizeBranch(t *testing.T) {
	cases := []struct {
		raw  string
		want string
		err  bool
	}{
		{"feature/login", "feature/login", false},
		{"release/1.2.0", "release/1.2.0", false},
		{" Feature/Login ", "feature/login", false},
		{"my_branch", "my-branch", false},
		{"two  spaces", "two-spaces", false},
		{"a..b", "a.b", false},
		{"--x--", "x", false},
		{"trailing-", "trailing", false},
		{"", "", true},
		{"@", "", true},
		{"bad@{yesterday}", "", true},
		{"bad..", "bad", false},
		{"a{b", "", true},
		{"feature/", "", true},
		{"feature//x", "", true},
		{"feature/@scope/auth", "feature/@scope/auth", false},
		{"feature/a.lock", "", true},
		{"..", "", true},
		{strings.Repeat("a", maxBranchLen+1), "", true},
	}
	for _, c := range cases {
		got, err := normalizeBranch(c.raw)
		if c.err {
			if err == nil {
				t.Errorf("normalizeBranch(%q) = %q, want error", c.raw, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("normalizeBranch(%q): %v", c.raw, err)
			continue
		}
		if got != c.want {
			t.Errorf("normalizeBranch(%q) = %q, want %q", c.raw, got, c.want)
		}
	}
}

func TestTempBranch(t *testing.T) {
	if got, err := TempBranch("feature/x"); err != nil || got != "tmp/feature/x" {
		t.Errorf("TempBranch(feature/x) = %q, %v; want tmp/feature/x", got, err)
	}
	if got, err := TempBranch("tmp/feature/x"); err != nil || got != "tmp/feature/x" {
		t.Errorf("TempBranch(tmp/feature/x) = %q, %v; want unchanged", got, err)
	}
	if got, err := TempBranch("Tmp/X"); err != nil || got != "tmp/x" {
		t.Errorf("TempBranch(Tmp/X) = %q, %v; want tmp/x", got, err)
	}
	if got, err := TempBranch("tmp/tmp/x"); err != nil || got != "tmp/tmp/x" {
		t.Errorf("TempBranch(tmp/tmp/x) = %q, %v; want unchanged", got, err)
	}
}

func TestSlugify(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"feature/login", "feature-login"},
		{"feature/Login", "feature-login"},
		{"a/b/c", "a-b-c"},
		{"-x-", "x"},
		{"plain", "plain"},
	} {
		if got := Slugify(c.in); got != c.want {
			t.Errorf("Slugify(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestProjectNameAndDeriveDirName(t *testing.T) {
	if got := ProjectName(nil); got != "worktree" {
		t.Errorf("ProjectName(nil) = %q", got)
	}
	if got := DeriveDirName("repo", "feature/login"); got != "repo-feature-login" {
		t.Errorf("DeriveDirName = %q", got)
	}
}

func TestNestedIn(t *testing.T) {
	root := t.TempDir()
	main := fs.Canonical(filepath.Join(root, "main"))
	sibling := fs.Canonical(filepath.Join(root, "sibling"))
	wts := []git.Worktree{{Path: main}, {Path: sibling}}
	for _, c := range []struct {
		target string
		want   string
		ok     bool
	}{
		{main, main, true},
		{filepath.Join(main, "sub"), main, true},
		{fs.Canonical(filepath.Join(root, "other")), "", false},
	} {
		got, ok := NestedIn(c.target, wts)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("NestedIn(%q) = %q, %v; want %q, %v", c.target, got, ok, c.want, c.ok)
		}
	}
}

func TestResolveLocalBranch(t *testing.T) {
	refs := map[string]bool{
		"feature/X":   true,
		"Feature/C++": true,
		"main":        true,
	}
	choice, err := matchLocalBranch(refs, "feature/x")
	if err != nil || !choice.Exists || choice.Name != "feature/X" {
		t.Errorf("matchLocalBranch case-fold = %+v, %v", choice, err)
	}
	choice, err = matchLocalBranch(refs, "main")
	if err != nil || !choice.Exists {
		t.Errorf("matchLocalBranch exact = %+v, %v", choice, err)
	}
	if _, err := matchLocalBranch(map[string]bool{"feature/X": true, "feature/x": true}, "FEATURE/X"); !errors.Is(err, ErrAmbiguousBranch) {
		t.Errorf("ambiguous case-fold = %v, want %v", err, ErrAmbiguousBranch)
	}
	// Exact spelling must beat ambiguity: a stored variant wins without error.
	choice, err = matchLocalBranch(map[string]bool{"Feature/X": true, "feature/x": true}, "Feature/X")
	if err != nil || !choice.Exists || choice.Name != "Feature/X" {
		t.Errorf("matchLocalBranch exact beats ambiguity = %+v, %v", choice, err)
	}
	// ResolveLocalBranch create-mode falls back to normalized name.
	choice, err = ResolveLocalBranch(refs, "feature/new", BranchForAdd)
	if err != nil || choice.Exists || choice.Name != "feature/new" {
		t.Errorf("ResolveLocalBranch create = %+v, %v", choice, err)
	}
	choice, err = ResolveLocalBranch(refs, "feature/X", BranchForAdd)
	if err != nil || !choice.Exists {
		t.Errorf("ResolveLocalBranch attach = %+v, %v", choice, err)
	}
	choice, err = ResolveLocalBranch(refs, "feature/c++", BranchForAdd)
	if err != nil || !choice.Exists || choice.Name != "Feature/C++" {
		t.Errorf("ResolveLocalBranch attach C++ = %+v, %v; want Feature/C++", choice, err)
	}
	// Address mode adds bare and tmp/ spellings.
	cands := addressCandidates("feature/X")
	if len(cands) == 0 || cands[0] != "feature/X" {
		t.Errorf("addressCandidates = %v", cands)
	}
	if got := StoredBranchName(refs, "FEATURE/x"); got != "feature/X" {
		t.Errorf("StoredBranchName = %q", got)
	}
	// Temp-add mode resolves through the tmp/ identity.
	for _, tc := range []struct {
		raw, want string
	}{
		{"x", "tmp/x"},
		{"TMP/X", "tmp/x"},
	} {
		choice, err := ResolveLocalBranch(refs, tc.raw, BranchForTempAdd)
		if err != nil || choice.Exists || choice.Name != tc.want {
			t.Errorf("ResolveLocalBranch(%q, temp) = %+v, %v; want %q", tc.raw, choice, err, tc.want)
		}
	}
	// Address mode resolves bare-name and tmp/ aliases against stored branches.
	addressRefs := map[string]bool{"Feature/under_score": true, "review-x": true, "tmp/keep": true}
	for _, tc := range []struct {
		raw, want string
		exists    bool
	}{
		{"feature/under_score", "Feature/under_score", true},
		{"Review X", "review-x", true},
		{"keep", "tmp/keep", true},
		{"missing", "missing", false},
	} {
		choice, err := ResolveLocalBranch(addressRefs, tc.raw, BranchForAddress)
		if err != nil || choice.Exists != tc.exists || choice.Name != tc.want {
			t.Errorf("ResolveLocalBranch(%q, address) = %+v, %v; want %q exists=%v", tc.raw, choice, err, tc.want, tc.exists)
		}
	}
	if _, err := ResolveLocalBranch(nil, "", BranchForAdd); err == nil {
		t.Error("empty branch must be rejected")
	}
	if _, err := ResolveLocalBranch(nil, "feature/@{x}", BranchForAdd); err == nil {
		t.Error("invalid ref must be rejected")
	}
}
