// Package testutil exposes hermetic fixtures shared by package-level tests in
// internal/fs and internal/git. It must not import any wtm/internal package:
// the tests of those packages import this one, so any internal dependency here
// would create an import cycle. The git fixtures below therefore run the real
// git binary via os/exec, never through internal/git's wrapper.
package testutil

import (
	"bytes"
	iofs "io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// WriteFile writes content at path with mode, creating parent directories.
func WriteFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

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
		WriteFile(t, filepath.Join(root, filepath.FromSlash(rel)), rel, 0o644)
	}
}

// FsExcludedRels lists the entries copy/clone must never carry over.
func FsExcludedRels() []string {
	return []string{"daemon.log", "sub/daemon.log", "watchman", "sub/watchman", ".watchman", "sub/.watchman"}
}

// FsWalkFiles snapshots a tree as rel-path -> content, "dir" or "link:<target>".
func FsWalkFiles(t *testing.T, root string) map[string]string {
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

// FsDropExcluded removes the entries copy/clone must never carry over.
func FsDropExcluded(m map[string]string) {
	for k := range m {
		for _, seg := range strings.Split(k, "/") {
			if seg == "daemon.log" || seg == "watchman" || seg == ".watchman" {
				delete(m, k)
				break
			}
		}
	}
}

// MustSymlink creates link pointing at target, skipping when the host cannot
// create symlinks. Shared by root and leaf tests so the skip policy lives in
// one place.
func MustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
}

// RequireBtimeEnv turns the birth-time skip into a failure on filesystems that
// must record birth times (macOS APFS), so the birth-time path is proven in CI.
const RequireBtimeEnv = "WTM_REQUIRE_BTIME"

// GitTestDate pins commit identity/time so commits are reproducible.
const GitTestDate = "2020-01-01T00:00:00+00:00"

// MustGit runs git via os/exec in dir and fails the test on error.
func MustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		t.Fatalf("git %s: %s", strings.Join(args, " "), msg)
	}
	return strings.TrimSpace(stdout.String())
}

// InitRepo creates a repo named "repo" inside a per-test temp dir so sibling
// worktrees live under the same cleaned-up tree.
func InitRepo(t *testing.T, branch string) string {
	t.Helper()
	t.Setenv("GIT_AUTHOR_NAME", "wtm")
	t.Setenv("GIT_AUTHOR_EMAIL", "wtm@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "wtm")
	t.Setenv("GIT_COMMITTER_EMAIL", "wtm@example.com")
	t.Setenv("GIT_AUTHOR_DATE", GitTestDate)
	t.Setenv("GIT_COMMITTER_DATE", GitTestDate)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "empty-gitconfig"))
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	MustGit(t, repo, "init", "-q", "-b", branch)
	MustGit(t, repo, "config", "user.name", "wtm")
	MustGit(t, repo, "config", "user.email", "wtm@example.com")
	MustGit(t, repo, "config", "core.autocrlf", "false")
	MustGit(t, repo, "config", "core.filemode", "false")
	MustGit(t, repo, "config", "commit.gpgsign", "false")
	return repo
}

// GitCommit stages paths and commits them with msg.
func GitCommit(t *testing.T, repo, msg string, paths ...string) {
	t.Helper()
	MustGit(t, repo, append([]string{"add", "--"}, paths...)...)
	MustGit(t, repo, "commit", "-q", "-m", msg)
}

// GitWorktreeAdd adds a worktree at path on a new branch started from start.
func GitWorktreeAdd(t *testing.T, repo, path, branch, start string) {
	t.Helper()
	MustGit(t, repo, "worktree", "add", "-b", branch, path, start)
}

// GitTestCommit creates the initial commit every ref-seeding fixture needs.
func GitTestCommit(t *testing.T, repo string) {
	t.Helper()
	WriteFile(t, filepath.Join(repo, "seed.txt"), "seed\n", 0o644)
	GitCommit(t, repo, "seed", "seed.txt")
}

// GitTestBranch points a local branch ref at HEAD.
func GitTestBranch(t *testing.T, repo, branch string) {
	t.Helper()
	MustGit(t, repo, "update-ref", "refs/heads/"+branch, "HEAD")
}

// GitTestRemoteHead makes refs/remotes/<remote>/HEAD a symref to
// refs/remotes/<remote>/<branch> using local refs only (no network).
func GitTestRemoteHead(t *testing.T, repo, remote, branch string) {
	t.Helper()
	target := "refs/remotes/" + remote + "/" + branch
	MustGit(t, repo, "update-ref", target, "HEAD")
	MustGit(t, repo, "symbolic-ref", "refs/remotes/"+remote+"/HEAD", target)
}

// GitTestUpstreamFixture seeds a repo with a local bare origin: a real remote
// that needs no network.
func GitTestUpstreamFixture(t *testing.T) (repo, origin string) {
	t.Helper()
	repo = InitRepo(t, "main")
	GitTestCommit(t, repo)
	origin = filepath.Join(filepath.Dir(repo), "origin.git")
	MustGit(t, repo, "init", "-q", "--bare", "-b", "main", origin)
	MustGit(t, repo, "remote", "add", "origin", origin)
	MustGit(t, repo, "push", "-q", "origin", "main")
	return repo, origin
}

// RemoteHasBranch reports whether a branch still exists on a remote, checked
// from workDir so a local bare origin needs no network.
func RemoteHasBranch(t *testing.T, workDir, remote, branch string) bool {
	t.Helper()
	return MustGit(t, workDir, "ls-remote", "--heads", remote, "refs/heads/"+branch) != ""
}
