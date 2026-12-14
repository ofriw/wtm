package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/fs"
	"wtm/internal/git"
	"wtm/internal/testutil"
)

func identityCheckout(t *testing.T) (string, string, core.Worktree) {
	t.Helper()
	sandbox(t)
	repo := testutil.InitRepo(t, "main")
	testutil.MustGit(t, repo, "commit", "--allow-empty", "-qm", "initial")
	path := filepath.Join(filepath.Dir(repo), "temp")
	testutil.GitWorktreeAdd(t, repo, path, "tmp/test", "HEAD")
	seedTempRecord(t, path, "tmp/test", "100ms", tempTestTime)
	w := buildWorktree(git.Worktree{Path: path, Branch: "tmp/test"}, agent.SessionIndex{}, nil, mustReadTempStore(t), nil, time.Now())
	if !w.Temp || !validTempIdentity(w.TempIdentity) {
		t.Fatalf("identity was not attached: %+v", w)
	}
	return repo, path, w
}

func assertPermanentAfterReconcile(t *testing.T, path, branch string) {
	t.Helper()
	before := buildWorktree(git.Worktree{Path: path, Branch: branch}, agent.SessionIndex{}, nil, mustReadTempStore(t), nil, time.Now())
	if before.Temp {
		t.Fatal("unverified checkout inherited temp rules before reconciliation")
	}
	if err := reconcileTempStore(); err != nil {
		t.Fatal(err)
	}
	store := mustReadTempStore(t)
	if _, ok := store[fs.Canonical(path)]; ok {
		t.Fatal("stale record survived reconciliation")
	}
	w := buildWorktree(git.Worktree{Path: path, Branch: branch}, agent.SessionIndex{}, nil, store, nil, time.Now())
	if w.Temp {
		t.Fatal("replacement checkout became temp")
	}
}

func TestTempIdentitySameBranchRecreation(t *testing.T) {
	repo, path, old := identityCheckout(t)
	testutil.MustGit(t, repo, "worktree", "remove", path)
	testutil.MustGit(t, repo, "worktree", "add", path, "tmp/test")
	if err := verifyTempWorktree(old); err == nil {
		t.Fatal("same branch recreation passed removal verification")
	}
	assertPermanentAfterReconcile(t, path, "tmp/test")
}

func TestTempIdentityPathReuse(t *testing.T) {
	repo, path, old := identityCheckout(t)
	testutil.MustGit(t, repo, "worktree", "remove", path)
	testutil.GitWorktreeAdd(t, repo, path, "permanent", "HEAD")
	if err := verifyTempWorktree(old); err == nil {
		t.Fatal("path reuse passed removal verification")
	}
	assertPermanentAfterReconcile(t, path, "permanent")
}

func TestTempIdentitySwitchedBranch(t *testing.T) {
	_, path, old := identityCheckout(t)
	testutil.MustGit(t, path, "switch", "-c", "permanent")
	if err := verifyTempWorktree(old); err == nil {
		t.Fatal("branch switch passed removal verification")
	}
	assertPermanentAfterReconcile(t, path, "permanent")
}

func TestTempIdentityChangedBeforeRemoval(t *testing.T) {
	_, path, old := identityCheckout(t)
	if _, err := addTempRecord(path, tempRecord{CreatedAt: tempNow, TTL: "1h", Branch: old.Branch}); err != nil {
		t.Fatal(err)
	}
	if err := verifyTempWorktree(old); err == nil {
		t.Fatal("changed registry identity passed verification")
	}
	rec := mustReadTempStore(t)[fs.Canonical(path)]
	if rec.Identity == old.TempIdentity {
		t.Fatal("new record reused identity")
	}
}

func TestTempIdentityAdminTokenChanged(t *testing.T) {
	_, path, old := identityCheckout(t)
	tokenPath, err := tempIdentityPath(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(tokenPath, path+string(os.PathSeparator)) {
		t.Fatal("identity stored inside checkout")
	}
	if err := os.WriteFile(tokenPath, []byte(fixtureTempIdentity), 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyTempWorktree(old); err == nil {
		t.Fatal("changed admin token passed verification")
	}
	assertPermanentAfterReconcile(t, path, old.Branch)
}

func TestTempIdentityInvalidNeverTemp(t *testing.T) {
	_, path, w := identityCheckout(t)
	for _, identity := range []string{"", "bad", strings.Repeat("a", 63)} {
		rec := mustReadTempStore(t)[fs.Canonical(path)]
		rec.Identity = identity
		got := buildWorktree(git.Worktree{Path: path, Branch: w.Branch}, agent.SessionIndex{}, nil, tempStore{fs.Canonical(path): rec}, nil, time.Now())
		if got.Temp {
			t.Fatalf("invalid identity %q marked temp", identity)
		}
	}
	// The valid record must still verify under the lock: the loop above only
	// fed copies to buildWorktree and never touched the registry.
	if err := verifyTempWorktree(w); err != nil {
		t.Fatal(err)
	}
}

func TestPromotionStrictMalformedRecord(t *testing.T) {
	_, path, _ := identityCheckout(t)
	registry, _ := tempPath()
	cases := []string{"{", "null", `{"target":null}`, `{"target":{"ttl":"bogus"}}`}
	for _, data := range cases {
		if err := os.WriteFile(registry, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := promoteTempRecord(path); err == nil {
			t.Fatalf("malformed registry accepted: %s", data)
		}
	}
}

func TestPromotionUnreadableRegistry(t *testing.T) {
	_, path, _ := identityCheckout(t)
	registry, _ := tempPath()
	if err := os.Remove(registry); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(registry, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := promoteTempRecord(path); err == nil {
		t.Fatal("unreadable registry reported permanent")
	}
}

func TestPromotionJSONAndIdentityRemoval(t *testing.T) {
	repo, path, w := identityCheckout(t)
	out := captureStdout(t, func() {
		if err := promoteWorktree(&globals{root: repo, json: true}, w.Branch); err != nil {
			t.Fatal(err)
		}
	})
	var result promoteResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if !result.Promoted || result.Path != fs.Canonical(path) || result.Branch != w.Branch {
		t.Fatalf("promotion JSON: %+v", result)
	}
	assertPromotionState(t, path, w.Branch)
}

// A temp worktree is addressed by its bare name: `promote review` resolves to
// tmp/review, the same way `delete review` does.
func TestPromoteMatchesTempPrefix(t *testing.T) {
	repo, path, w := identityCheckout(t)
	out := captureStdout(t, func() {
		if err := promoteWorktree(&globals{root: repo, json: true}, "test"); err != nil {
			t.Fatal(err)
		}
	})
	var result promoteResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if !result.Promoted || result.Branch != w.Branch {
		t.Fatalf("promotion JSON: %+v", result)
	}
	assertPromotionState(t, path, w.Branch)
}

func assertPromotionState(t *testing.T, path, branch string) {
	t.Helper()
	tokenPath, _ := tempIdentityPath(path)
	if _, err := os.Stat(tokenPath); !os.IsNotExist(err) {
		t.Fatalf("identity remains: %v", err)
	}
	if promoted, err := promoteTempRecord(fs.Canonical(path)); err != nil || promoted {
		t.Fatalf("retry = %v, %v", promoted, err)
	}
	if got := testutil.MustGit(t, path, "branch", "--show-current"); strings.TrimSpace(got) != branch {
		t.Fatal("promotion changed branch")
	}
}

func restrictRegistryWrites(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX directory permission contract")
	}
	registry, _ := tempPath()
	dir := filepath.Dir(registry)
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	probe := filepath.Join(dir, "permission-probe")
	if err := os.WriteFile(probe, nil, 0600); err == nil {
		_ = os.Remove(probe)
		// Six fail-closed tests rest on this. A privileged run proves nothing
		// and hides that silently, so refuse to lose the contract where it is
		// the only coverage: CI must not run these as root.
		if os.Getenv("CI") != "" {
			t.Fatal("process bypasses permissions: fail-closed contract untested")
		}
		t.Skip("process bypasses permissions")
	}
}

func TestPromotionCommandRejectsCorruptTargetRecord(t *testing.T) {
	repo, path, w := identityCheckout(t)
	registry, _ := tempPath()
	data, err := json.Marshal(map[string]any{fs.Canonical(path): map[string]any{"ttl": "broken"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(registry, data, 0600); err != nil {
		t.Fatal(err)
	}
	captureStderr(t, func() {
		if err := promoteWorktree(&globals{root: repo, json: true}, w.Branch); err == nil {
			t.Fatal("corrupt target record was silently reported permanent")
		}
	})
}

func TestClearTempRecordWriteFailure(t *testing.T) {
	_, path, w := identityCheckout(t)
	restrictRegistryWrites(t)
	if err := clearTempRecord(fs.Canonical(path)); err == nil {
		t.Fatal("clear write failure reported success")
	}
	if err := verifyTempWorktree(w); err != nil {
		t.Fatalf("failed clear changed temp identity: %v", err)
	}
}

func TestTempRecordWriteFailure(t *testing.T) {
	_, path, old := identityCheckout(t)
	restrictRegistryWrites(t)
	_, err := addTempRecord(path, tempRecord{CreatedAt: tempNow, TTL: "1h", Branch: old.Branch})
	if err == nil {
		t.Fatal("record write failure reported success")
	}
	if rec := mustReadTempStore(t)[fs.Canonical(path)]; rec.Identity != old.TempIdentity {
		t.Fatal("failed mutation replaced registry identity")
	}
	if err := verifyTempWorktree(old); err == nil {
		t.Fatal("failed mutation left stale temp permission verified")
	}
}

func TestTempRecordInvalidIdentityRejected(t *testing.T) {
	_, path, old := identityCheckout(t)
	_, err := addTempRecord(path, tempRecord{CreatedAt: tempNow, TTL: "1h", Branch: old.Branch, Identity: "invalid"})
	if err == nil {
		t.Fatal("invalid supplied identity accepted")
	}
	if err := verifyTempWorktree(old); err != nil {
		t.Fatalf("invalid add changed existing identity: %v", err)
	}
}

func TestPromotionRegistryWriteFailure(t *testing.T) {
	_, path, _ := identityCheckout(t)
	restrictRegistryWrites(t)
	if _, err := promoteTempRecord(fs.Canonical(path)); err == nil {
		t.Fatal("write failure reported success")
	}
	if _, ok := mustReadTempStore(t)[fs.Canonical(path)]; !ok {
		t.Fatal("failed promotion discarded registry record")
	}
	tokenPath, _ := tempIdentityPath(path)
	if _, err := os.Stat(tokenPath); err != nil {
		t.Fatal("failed promotion removed identity")
	}
}
