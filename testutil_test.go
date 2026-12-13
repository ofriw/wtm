package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"wtm/internal/agent"
	"wtm/internal/core"

	"wtm/internal/fs"
	"wtm/internal/testutil"
	"wtm/internal/usage"
)

// testutil_test.go — hermetic fixtures shared by every Tier-1/Tier-3 test.
// No mocks: helpers drive the real git binary, the real filesystem and the
// real wtm binary. Tests must not call t.Parallel when they mutate env
// (t.Setenv/t.Chdir forbid it).

var (
	wtmBinPath  string
	wtmBuildErr error
	wtmBuildDir string
)

// TestMain builds the wtm binary ONCE before any test can sandbox HOME (a
// sandboxed HOME would relocate GOMODCACHE into a read-only temp module cache
// and break TempDir cleanup). Tier-1 tests simply ignore the binary.
func TestMain(m *testing.M) {
	buildWTMOnce()
	wireAgentParsers()
	code := m.Run()
	if wtmBuildDir != "" {
		_ = os.RemoveAll(wtmBuildDir)
	}
	os.Exit(code)
}

// exeName adds the host executable suffix so CLI fixtures resolve on Windows.
func exeName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func buildWTMOnce() {
	wtmBuildDir, wtmBuildErr = os.MkdirTemp("", "wtm-bin-")
	if wtmBuildErr != nil {
		return
	}
	wtmBinPath = filepath.Join(wtmBuildDir, exeName("wtm"))
	if out, err := exec.Command("go", "build", "-o", wtmBinPath, ".").CombinedOutput(); err != nil {
		wtmBuildErr = fmt.Errorf("go build: %w\n%s", err, out)
	}
}

// buildWTM returns the prebuilt wtm binary path, failing if the build failed.
func buildWTM(t *testing.T) string {
	t.Helper()
	if wtmBuildErr != nil {
		t.Fatal(wtmBuildErr)
	}
	return wtmBinPath
}

// gitWorktrees returns git's worktree listing with all paths normalized to
// forward slashes, matching the format required for cross-platform comparisons.
func gitWorktrees(t *testing.T, repo string) string {
	t.Helper()
	return filepath.ToSlash(testutil.MustGit(t, repo, "worktree", "list", "--porcelain"))
}

// worktreeListed reports whether git's listing holds wt, and returns the
// listing for failure messages. fs.Canonical(wt) resolves Windows 8.3 aliases
// (RUNNER~1) and casing, so a caller may pass any spelling of an existing path;
// git itself always emits the long canonical form.
func worktreeListed(t *testing.T, repo, wt string) (bool, string) {
	t.Helper()
	list := gitWorktrees(t, repo)
	return strings.Contains(list, filepath.ToSlash(fs.Canonical(wt))), list
}

// assertWorktreeListed asserts that git worktree list registers wt.
func assertWorktreeListed(t *testing.T, repo, wt string) {
	t.Helper()
	if listed, list := worktreeListed(t, repo, wt); !listed {
		t.Fatalf("git worktree list lost %s:\n%s", wt, list)
	}
}

// assertWorktreeNotListed asserts that git worktree list does not register wt.
func assertWorktreeNotListed(t *testing.T, repo, wt string) {
	t.Helper()
	if listed, list := worktreeListed(t, repo, wt); listed {
		t.Fatalf("git worktree list still has %s:\n%s", wt, list)
	}
}

// mentionsPath reports whether text names path. Both sides compare canonically:
// a raw t.TempDir path can be a Windows 8.3 alias (RUNNER~1) or a macOS /var
// symlink, while production embeds the canonical path it read. Both sides also
// use one separator spelling: git emits forward slashes on Windows, while
// t.TempDir paths use backslashes.
func mentionsPath(text, path string) bool {
	return strings.Contains(filepath.ToSlash(text), filepath.ToSlash(fs.Canonical(path)))
}

// assertErrorNamesPath pins that err names path.
func assertErrorNamesPath(t *testing.T, what string, err error, path string) {
	t.Helper()
	if err == nil || !mentionsPath(err.Error(), path) {
		t.Fatalf("%s (want %s): %v", what, path, err)
	}
}

// setHomeEnv points os.UserHomeDir at home on every OS: it reads HOME on Unix
// and USERPROFILE on Windows, so tests must set both or the rewrite is a no-op.
func setHomeEnv(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if runtime.GOOS == "windows" {
		vol := filepath.VolumeName(home)
		t.Setenv("HOMEDRIVE", vol)
		t.Setenv("HOMEPATH", strings.TrimPrefix(home, vol))
	}
}

type sandboxEnv struct {
	Home      string
	AgentDir  string
	ClaudeDir string
}

// sandbox isolates HOME/agent dirs and pins locale/timezone. On Windows
// os.UserHomeDir reads USERPROFILE/HOMEDRIVE.
func sandbox(t *testing.T) sandboxEnv {
	t.Helper()
	home := t.TempDir()
	agent := filepath.Join(home, "pi-agent")
	if err := os.MkdirAll(filepath.Join(agent, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	claude := filepath.Join(home, "claude")
	if err := os.MkdirAll(filepath.Join(claude, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	setHomeEnv(t, home)
	t.Setenv("PI_CODING_AGENT_DIR", agent)
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	// A metered key in the caller's environment would turn every Claude proof
	// unproven, so the sandbox clears the list the proof reads.
	for _, k := range []string{
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_UNIX_SOCKET",
		"CLAUDE_CODE_API_KEY_FILE_DESCRIPTOR", "CLAUDE_CODE_USE_BEDROCK",
		"CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY",
		"CLAUDE_CODE_USE_ANTHROPIC_AWS", "CLAUDE_CODE_USE_MANTLE",
	} {
		t.Setenv(k, "")
	}
	// Clear every host override that changes a price, a proof, or the clock:
	// a developer's pinned catalog or fake time must never leak into a test.
	for _, k := range []string{nowEnv, createdAtEnv, "WTM_RATES", "WTM_CLAUDE_PARENT_SCOPE", "CLAUDE_CODE_CUSTOM_OAUTH_URL", progressDelayEnv} {
		t.Setenv(k, "")
	}
	// Point the managed-settings list at a path that does not exist, so a
	// host's real /etc or /Library file cannot change a covered-cost test.
	t.Setenv("WTM_MANAGED_SETTINGS", filepath.Join(home, "absent-managed-settings.json"))
	t.Setenv("TZ", "UTC")
	t.Setenv("LC_ALL", "C")
	return sandboxEnv{Home: home, AgentDir: agent, ClaudeDir: claude}
}

// settingsFile is the single SSOT for where cmdConfig persists settings.
func settingsFile(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(home, ".wtm", "settings.json")
}

// setTTL seeds settings directly, bypassing the CLI for fixture speed.
func setTTL(t *testing.T, ttl string) {
	t.Helper()
	testutil.WriteFile(t, settingsFile(t), fmt.Sprintf("{\"unusedTTL\":%q}\n", ttl), 0o600)
}

// mkSession writes a Pi session header pointing at wtPath and pins its mtime.
func mkSession(t *testing.T, wtPath, dirName string, mtime time.Time) string {
	t.Helper()
	return mkAgentSession(t, agent.PiAgent.ConfigDir(), "sessions", wtPath, dirName, mtime)
}

// mkClaudeSession writes Claude metadata before the cwd-bearing conversation
// record, matching transcripts where the first record cannot identify an owner.
func mkClaudeSession(t *testing.T, wtPath, dirName string, mtime time.Time) string {
	t.Helper()
	return mkAgentSession(t, agent.ClaudeAgent.ConfigDir(), "projects", wtPath, dirName, mtime)
}

func claudeTranscript(wtPath string) string {
	return "{\"type\":\"queue-operation\",\"operation\":\"dequeue\",\"cwd\":null}\n" +
		fmt.Sprintf("{\"type\":\"user\",\"cwd\":%q,\"message\":{\"role\":\"user\",\"content\":\"seed\"}}\n", wtPath)
}

// mkAgentSession writes one JSONL session header under the harness session
// subdir, pins its mtime, and returns the file path.
func mkAgentSession(t *testing.T, configDir, subdir, wtPath, dirName string, mtime time.Time) string {
	t.Helper()
	p := filepath.Join(configDir, subdir, dirName, dirName+".jsonl")
	line := fmt.Sprintf("{\"id\":%q,\"cwd\":%q}\n", dirName, wtPath)
	if subdir == agent.ClaudeAgent.SessionSubdir {
		line = claudeTranscript(wtPath)
	}
	testutil.WriteFile(t, p, line, 0o644)
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return p
}

// capture redirects *target (os.Stdout/os.Stderr) for the duration of fn and
// returns everything written; a reader goroutine prevents pipe-buffer deadlock.
// Cleanup runs in a nested defer so t.Fatal/panic cannot leave the process
// with a redirected stdout/stderr.
func capture(t *testing.T, target **os.File, fn func()) string {
	t.Helper()
	old := *target
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	*target = w
	defer func() {
		*target = old
		_ = w.Close()
	}()
	done := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	var out string
	func() {
		defer func() {
			_ = w.Close()
			out = <-done
			_ = r.Close()
		}()
		fn()
	}()
	return out
}

func withStdout(t *testing.T, stdout *os.File, fn func()) {
	t.Helper()
	previous := os.Stdout
	os.Stdout = stdout
	defer func() { os.Stdout = previous }()
	fn()
}

func captureStdout(t *testing.T, fn func()) string { return capture(t, &os.Stdout, fn) }
func captureStderr(t *testing.T, fn func()) string { return capture(t, &os.Stderr, fn) }

// childTerminalEnv keeps CLI fixtures independent of the invoking terminal.
// Explicit overrides remain available for environment-precedence contracts.
func childTerminalEnv(overrides []string) []string {
	var env []string
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		switch key {
		case "COLUMNS", "LINES", "TERM", "COLORTERM", "NO_COLOR", "CLICOLOR", "CLICOLOR_FORCE":
			continue
		}
		env = append(env, kv)
	}
	return append(env, overrides...)
}

// runWTM execs the real binary in dir with extra env, returning stdout, stderr
// and the exit code. The subprocess is bounded by a timeout so a wedged binary
// fails the test instead of hanging it.
func runWTM(t *testing.T, dir string, env []string, args ...string) (string, string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, buildWTM(t), args...)
	cmd.Dir = dir
	cmd.Env = childTerminalEnv(env)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	rc := 0
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			rc = exit.ExitCode()
		} else if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("run wtm %v timed out after 2m", args)
		} else {
			t.Fatalf("run wtm %v: %v", args, err)
		}
	}
	return out.String(), errOut.String(), rc
}

// addSession folds one fully billed session. Production folds through
// usage.AddBilledSession with dedupe masks; tests that need no dedupe use
// this shorthand, so the shipped code carries no test-only wrapper.
func addSession(u *core.WorktreeUsage, harness string, events []agent.UsageEvent, price func(agent.UsageEvent) usage.PricedEvent) {
	usage.AddBilledSession(u, harness, events, nil, nil, price, nowFunc())
}

// Root-side shims over the exported usage API let Tier-1/Tier-3 tests drive the
// real report/pricing path without reaching into internal/usage internals.

func at(sec int) time.Time { return time.Date(2026, 1, 1, 0, 0, sec, 0, time.UTC) }

// buildUsageForTest runs the production report entry via the exported API.
func buildUsageForTest(wtPath string, idx agent.SessionIndex, cat usage.Catalog, subs usage.Subscriptions) (core.WorktreeUsage, error) {
	u, _, err := usage.BuildUsageSessionsReport(wtPath, usage.SessionsUnder(wtPath, idx), cat, subs, nowFunc(), nil)
	return u, err
}

func loadSubscriptions(hasClaude bool) usage.Subscriptions { return usage.LoadSubscriptions(hasClaude) }

func costPairCell(p core.CostPair) string { return usage.CostPairCell(p) }

func moneyJSONValue(m core.Money) *float64 { return usage.MoneyJSONValue(m) }

func moneyIsEstimated(m core.Money) bool { return usage.MoneyIsEstimated(m) }

// unpriced is an event with no resolvable rate: both sides unknown, no tiers.
func unpriced() usage.PricedEvent {
	var p core.CostPair
	p.List.AddUnknown()
	p.Billed.AddUnknown()
	return usage.NewPricedEvent(p)
}

// pairPricer adapts a list-only pricer to the priced-event fold contract:
// unit tests care about the pay-as-you-go value, so billed mirrors list.
func pairPricer(f func(agent.UsageEvent) core.Money) func(agent.UsageEvent) usage.PricedEvent {
	return func(e agent.UsageEvent) usage.PricedEvent {
		m := f(e)
		return usage.NewPricedEvent(core.CostPair{List: m, Billed: m})
	}
}

// attemptPath mirrors the cooldown marker location for cache-path fixtures.
func attemptPath(path string) string { return path + ".attempt" }

// statusModel digs one harness model row out of a `status --json` worktree row,
// at the usage.<harness>.models.<model> boundary the machine contract publishes.
func statusModel(t *testing.T, row map[string]any, harness, model string) map[string]any {
	t.Helper()
	models := subscriptionObject(t, subscriptionObject(t, row["usage"])[harness])["models"]
	return subscriptionObject(t, subscriptionObject(t, models)[model])
}

// statusTier digs one priced class out of a model row: the tokens and cost pair
// the contract publishes per tier.
func statusTier(t *testing.T, model map[string]any, name string) map[string]any {
	t.Helper()
	return subscriptionObject(t, subscriptionObject(t, model["tiers"])[name])
}

// pinClock fixes the report instant one minute after the fixture transcript's
// opening prompt, so an open turn claims a bounded ACTIVE instead of the real
// time elapsed since 2026-01-01.
func pinClock(t *testing.T) {
	t.Helper()
	t.Setenv(nowEnv, time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC).Format(time.RFC3339))
}

// markPartial taints the total and each harness that kept some spans but also
// lost a session or records, mirroring the report's partial marking so
// renderer tests can seed a partial WorktreeUsage without a failed session.
func markPartial(u *core.WorktreeUsage, lost map[string]bool) {
	if len(lost) == 0 {
		return
	}
	u.Partial = true
	for name := range lost {
		h, ok := u.Harnesses[name]
		if !ok {
			continue
		}
		h.Partial = true
		h.Cost.AddUnknown()
		for _, m := range h.Models {
			m.Partial = true
			m.Cost.AddUnknown()
		}
	}
}
