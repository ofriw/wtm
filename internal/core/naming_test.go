package core

import (
	"strings"
	"testing"

	"wtm/internal/git"
)

func TestNormalizeBranch(t *testing.T) {
	cases := []struct {
		raw  string
		want string
		err  bool
	}{
		{"feature/login", "feature/login", false},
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
		{strings.Repeat("a", 81), "", true},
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
	wts := []git.Worktree{{Path: "/repo/main"}, {Path: "/repo/sibling"}}
	for _, c := range []struct {
		target string
		want   string
		ok     bool
	}{
		{"/repo/main", "/repo/main", true},
		{"/repo/main/sub", "/repo/main", true},
		{"/repo/other", "", false},
	} {
		got, ok := NestedIn(c.target, wts)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("NestedIn(%q) = %q, %v; want %q, %v", c.target, got, ok, c.want, c.ok)
		}
	}
}

func TestResolveLocalBranch(t *testing.T) {
	refs := map[string]bool{
		"feature/X": true,
		"main":      true,
	}
	choice, err := matchLocalBranch(refs, "feature/x")
	if err != nil || !choice.Exists || choice.Name != "feature/X" {
		t.Errorf("matchLocalBranch case-fold = %+v, %v", choice, err)
	}
	choice, err = matchLocalBranch(refs, "main")
	if err != nil || !choice.Exists {
		t.Errorf("matchLocalBranch exact = %+v, %v", choice, err)
	}
	if _, err := matchLocalBranch(map[string]bool{"feature/X": true, "feature/x": true}, "FEATURE/X"); err == nil {
		t.Error("ambiguous case-fold must error")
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
	// Address mode adds bare and tmp/ spellings.
	cands := addressCandidates("feature/X")
	if len(cands) == 0 || cands[0] != "feature/X" {
		t.Errorf("addressCandidates = %v", cands)
	}
	if got := StoredBranchName(refs, "FEATURE/x"); got != "feature/X" {
		t.Errorf("StoredBranchName = %q", got)
	}
}
