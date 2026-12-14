package usage

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/testutil"
)

// subscription_test.go — the subscription proof and its two-price display. Every
// test drives the real credential files and the real session parsers under a
// sandboxed HOME, so the proof rules are exercised end to end, never mocked.

type subscriptionSandboxEnv struct {
	Home      string
	AgentDir  string
	ClaudeDir string
}

// subscriptionSandbox isolates HOME and the agent config dirs and clears every
// host override that changes a proof, a price, or the clock, mirroring the root
// sandbox's essential setup for the moved unit tests.
func subscriptionSandbox(t *testing.T) subscriptionSandboxEnv {
	t.Helper()
	home := t.TempDir()
	agentDir := filepath.Join(home, "pi-agent")
	if err := os.MkdirAll(filepath.Join(agentDir, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	claudeDir := filepath.Join(home, "claude")
	if err := os.MkdirAll(filepath.Join(claudeDir, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	for _, k := range claudeMeteredKeys() {
		t.Setenv(k, "")
	}
	t.Setenv("WTM_MANAGED_SETTINGS", filepath.Join(home, "absent-managed-settings.json"))
	// Clear every host override that changes a price, a proof, or the clock,
	// mirroring the root sandbox so a developer's pinned catalog or fake time
	// cannot leak into the moved unit tests.
	for _, k := range []string{"WTM_NOW", "WTM_RATES", "WTM_CLAUDE_PARENT_SCOPE", "CLAUDE_CODE_CUSTOM_OAUTH_URL"} {
		t.Setenv(k, "")
	}
	return subscriptionSandboxEnv{Home: home, AgentDir: agentDir, ClaudeDir: claudeDir}
}

func writeAuthJSON(t *testing.T, body string) {
	t.Helper()
	testutil.WriteFile(t, filepath.Join(agent.PiAgent.ConfigDir(), "auth.json"), body, 0o600)
}

// claudeAccountBody renders one oauthAccount record. extraUsage is the raw
// hasExtraUsageEnabled JSON literal; an empty value omits the field, which
// states that extra usage may be billed.
func claudeAccountBody(billingType, since, extraUsage string) string {
	extra := ""
	if extraUsage != "" {
		extra = fmt.Sprintf(`,"hasExtraUsageEnabled":%s`, extraUsage)
	}
	return fmt.Sprintf(`{"oauthAccount":{"billingType":%q,"subscriptionCreatedAt":%q%s}}`, billingType, since, extra)
}

// writeClaudeAccount seeds the account file Claude Code actually reads under the
// sandbox: the selected config dir's .claude.json, with extra usage disabled so
// the covered cost is exact.
func writeClaudeAccount(t *testing.T, billingType, since string) {
	t.Helper()
	writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"),
		claudeAccountBody(billingType, since, "false"))
}

// writeClaudeAccountAt seeds an arbitrary account file, so a test can place a
// legacy HOME file, a .config.json primary, or a custom-oauth file.
func writeClaudeAccountAt(t *testing.T, path, body string) {
	t.Helper()
	testutil.WriteFile(t, path, body, 0o600)
}

// claudeUsageWorktree prices one Claude turn from the fixture catalog and the
// run's real credential proof.
func claudeUsageWorktree(t *testing.T) core.WorktreeUsage {
	t.Helper()
	dir, idx := claudeWorktreeDir(t)
	return buildClaudeUsage(t, dir, idx)
}

// buildClaudeUsage folds a seeded Claude worktree through the run's proof.
func buildClaudeUsage(t *testing.T, dir string, idx agent.SessionIndex) core.WorktreeUsage {
	t.Helper()
	u, err := buildUsageForTest(dir, idx, testRates(t), LoadSubscriptions(true))
	if err != nil {
		t.Fatalf("buildUsageForTest: %v", err)
	}
	return u
}

func TestClaudeSettingsMeteredOverrideKeys(t *testing.T) {
	for _, key := range []string{"ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_USE_FOUNDRY"} {
		t.Run(key, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "settings.json")
			testutil.WriteFile(t, path, fmt.Sprintf(`{"env":{%q:"1"}}`, key), 0o600)
			metered, err := settingsMetered(path)
			if err != nil || !metered {
				t.Fatalf("settings with %s must invalidate proof: metered=%v err=%v", key, metered, err)
			}
		})
	}
}

// TestClaudeProviderFlagBooleanSemantics pins Claude's boolean grammar on both
// proof paths: only 1/true/yes/on disable coverage; a disabled flag keeps it.
func TestClaudeProviderFlagBooleanSemantics(t *testing.T) {
	boolKeys := []string{
		"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX",
		"CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_USE_ANTHROPIC_AWS",
		"CLAUDE_CODE_USE_MANTLE",
	}
	values := []struct {
		value string
		true  bool
	}{
		{"", false}, {"0", false}, {"false", false}, {"no", false}, {"off", false},
		{"1", true}, {"true", true}, {"yes", true}, {"on", true},
		{" TRUE ", true}, {"  On  ", true}, {" FALSE ", false},
	}
	for _, key := range boolKeys {
		for _, scope := range []string{"process", "settings"} {
			for _, tc := range values {
				t.Run(key+"/"+scope+"/"+tc.value, func(t *testing.T) {
					subscriptionSandbox(t)
					writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
					if scope == "process" {
						t.Setenv(key, tc.value)
					} else {
						path := filepath.Join(agent.ClaudeAgent.ConfigDir(), "settings.local.json")
						testutil.WriteFile(t, path, fmt.Sprintf(`{"env":{%q:%q}}`, key, tc.value), 0o600)
					}
					want := "$0.00/$0.10"
					if tc.true {
						want = "$0.10"
					}
					u := claudeUsageWorktree(t)
					if got := CostPairCell(u.Cost()); got != want {
						t.Fatalf("%s=%q cost = %q, want %q", key, tc.value, got, want)
					}
				})
			}
		}
	}
}

// TestSubscriptionClaudeWorktreeSettingsIsolation pins the per-worktree scope:
// one loaded proof covers a clean worktree and drops only the worktree carrying
// its own metered settings, with no leak either way.
func TestSubscriptionClaudeWorktreeSettingsIsolation(t *testing.T) {
	subscriptionSandbox(t)
	writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
	base := t.TempDir()
	dirty := filepath.Join(base, "dirty")
	testutil.WriteFile(t, filepath.Join(dirty, agent.ClaudeSettingsFile), `{"apiKeyHelper":"/bin/fetch"}`, 0o600)
	subs := LoadSubscriptions(true)
	if !subs.claude {
		t.Fatal("the account proof must load before scoping")
	}
	for dir, want := range map[string]string{
		filepath.Join(base, "clean"): "$0.00/$0.10",
		dirty:                        "$0.10",
	} {
		idx := usageIndex(t, dir, "s.jsonl", agent.ClaudeAgent.Name, claudeUsageLine(`{"input_tokens":100000}`))
		u, err := buildUsageForTest(dir, idx, testRates(t), subs)
		if err != nil {
			t.Fatalf("buildUsageForTest(%s): %v", dir, err)
		}
		if got := CostPairCell(u.Cost()); got != want {
			t.Errorf("%s cost = %q, want %q", dir, got, want)
		}
	}
	if !subs.claude {
		t.Error("scoping one worktree must not poison the shared proof")
	}
}

// TestClaudeProvenMissingSince pins the zero-since boundary directly (both
// parsers drop dateless records, so no fixture can produce one end to end):
// with no known start, dated events are unproven, dateless ones covered.
func TestClaudeProvenMissingSince(t *testing.T) {
	s := Subscriptions{claude: true}
	if s.claudeProven(at(0)) {
		t.Error("dated event with unknown start must be unproven")
	}
	if !s.claudeProven(time.Time{}) {
		t.Error("dateless event with unknown start must stay covered")
	}
}

// TestSubscriptionClaudeBoundaryAtSince pins the exact boundary: an event at
// the subscription start time is covered (not before).
func TestSubscriptionClaudeBoundaryAtSince(t *testing.T) {
	subscriptionSandbox(t)
	writeClaudeAccount(t, "stripe_subscription", "2026-01-01T00:00:00Z")
	u := claudeUsageWorktree(t)
	if got := CostPairCell(u.Cost()); got != "$0.00/$0.10" {
		t.Fatalf("cost = %q, want $0.00/$0.10 (event at exact since is covered)", got)
	}
}

// TestClaudeAccountFileBaseMapping pins the config-dir owner: claudeAccountFile
// builds its suffixed path from CLAUDE_CONFIG_DIR when set, else HOME. The
// .config.json primary must be absent so the resolver reaches the suffixed
// candidate.
func TestClaudeAccountFileBaseMapping(t *testing.T) {
	env := subscriptionSandbox(t)
	t.Setenv("CLAUDE_CONFIG_DIR", env.ClaudeDir)
	if p, ok, err := claudeAccountFile(); !ok || err != nil {
		t.Fatalf("claudeAccountFile with env dir = %q, ok=%v, err=%v; want ok", p, ok, err)
	} else if got := filepath.Dir(p); got != env.ClaudeDir {
		t.Errorf("base = %q, want the CLAUDE_CONFIG_DIR value %q", got, env.ClaudeDir)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if p, ok, err := claudeAccountFile(); !ok || err != nil {
		t.Fatalf("claudeAccountFile without env dir = %q, ok=%v, err=%v; want ok", p, ok, err)
	} else if got := filepath.Dir(p); got != env.Home {
		t.Errorf("base = %q, want HOME %q", got, env.Home)
	}
}

// TestClaudeAccountFileMatrix pins 1B: the resolver precedence across HOME,
// the selected config dir, the .config.json primary, the custom-oauth suffix,
// and a missing file. It drives the real files and the real parser, so a HOME
// regression fails here instead of hiding.
func TestClaudeAccountFileMatrix(t *testing.T) {
	sub := claudeAccountBody("stripe_subscription", "2020-01-01T00:00:00Z", "false")
	metered := claudeAccountBody("invoice", "2020-01-01T00:00:00Z", "")
	cases := map[string]struct {
		setup func(t *testing.T, env subscriptionSandboxEnv)
		oauth bool
		want  string
	}{
		"selected config dir wins over HOME": {func(t *testing.T, env subscriptionSandboxEnv) {
			writeClaudeAccountAt(t, filepath.Join(env.Home, ".claude.json"), sub)
			writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"), metered)
		}, false, "$0.10"},
		"HOME subscription loses to selected metered": {func(t *testing.T, env subscriptionSandboxEnv) {
			writeClaudeAccountAt(t, filepath.Join(env.Home, ".claude.json"), metered)
			writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"), sub)
		}, false, "$0.00/$0.10"},
		"HOME file decides when config dir unset": {func(t *testing.T, env subscriptionSandboxEnv) {
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			writeClaudeAccountAt(t, filepath.Join(env.Home, ".claude.json"), sub)
		}, false, "$0.00/$0.10"},
		"config.json primary wins over selected claude file": {func(t *testing.T, env subscriptionSandboxEnv) {
			writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".config.json"), sub)
			writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"), metered)
		}, false, "$0.00/$0.10"},
		"custom-oauth suffix wins when endpoint set": {func(t *testing.T, env subscriptionSandboxEnv) {
			writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude-custom-oauth.json"), sub)
			writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"), metered)
		}, true, "$0.00/$0.10"},
		"plain file ignored when endpoint set": {func(t *testing.T, env subscriptionSandboxEnv) {
			writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"), sub)
		}, true, "$0.10"},
		"missing file stays list": {func(t *testing.T, env subscriptionSandboxEnv) {}, false, "$0.10"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			env := subscriptionSandbox(t)
			if tc.oauth {
				t.Setenv("CLAUDE_CODE_CUSTOM_OAUTH_URL", "https://oauth.example")
			}
			tc.setup(t, env)
			u := claudeUsageWorktree(t)
			if got := CostPairCell(u.Cost()); got != tc.want {
				t.Fatalf("cost = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestClaudeAccountLargeHistoryProves pins the streaming read: a multi-MB
// history field ahead of oauthAccount must not void the proof.
func TestClaudeAccountLargeHistoryProves(t *testing.T) {
	subscriptionSandbox(t)
	history := strings.Repeat("x", 4<<20)
	body := fmt.Sprintf(`{"projects":{"p":{"history":[%q]}},"oauthAccount":{"billingType":"stripe_subscription","subscriptionCreatedAt":"2020-01-01T00:00:00Z","hasExtraUsageEnabled":false}}`, history)
	writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"), body)
	subs := LoadSubscriptions(true)
	if !subs.claude {
		t.Fatal("a large history field must not void the proof")
	}
	if want := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC); !subs.since.Equal(want) {
		t.Fatalf("since = %v, want %v", subs.since, want)
	}
}

// TestClaudeAccountTrailingDataStaysUnproven pins strict decoding: a valid
// object followed by garbage is a corrupt file, not a proof.
func TestClaudeAccountTrailingDataStaysUnproven(t *testing.T) {
	subscriptionSandbox(t)
	writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"),
		claudeAccountBody("stripe_subscription", "2020-01-01T00:00:00Z", "false")+" trailing")
	if LoadSubscriptions(true).claude {
		t.Fatal("trailing data must not prove the subscription")
	}
}

// TestLoadSubscriptionsSkipsUnusedClaude pins the gated read: a Pi-only run must
// not let a Claude account file prove anything, while the Pi proof still loads.
func TestLoadSubscriptionsSkipsUnusedClaude(t *testing.T) {
	subscriptionSandbox(t)
	writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
	writeAuthJSON(t, `{"anthropic":{"type":"oauth"}}`)
	subs := LoadSubscriptions(false)
	if subs.claude || subs.managed {
		t.Fatal("a Pi-only run must not read the Claude account or its managed verdict")
	}
	if !subs.piOAuth["anthropic"] {
		t.Fatal("the Pi credential proof must still load")
	}
	if !LoadSubscriptions(true).claude {
		t.Fatal("the same fixture must prove when Claude is used")
	}
}

// TestManagedSettingsPathsEmptyMeansDefault pins the override grammar: an empty
// value or an all-empty list cannot disable the enterprise check.
func TestManagedSettingsPathsEmptyMeansDefault(t *testing.T) {
	for _, raw := range []string{"", string(os.PathListSeparator)} {
		t.Setenv("WTM_MANAGED_SETTINGS", raw)
		if got, want := managedSettingsPaths(), defaultManagedSettingsPaths(); !slices.Equal(got, want) {
			t.Errorf("value %q: paths = %v, want defaults %v", raw, got, want)
		}
	}
	explicit := filepath.Join(t.TempDir(), "managed.json")
	t.Setenv("WTM_MANAGED_SETTINGS", explicit)
	if got := managedSettingsPaths(); len(got) != 1 || got[0] != explicit {
		t.Errorf("paths = %v, want [%s]", got, explicit)
	}
}

// TestForWorktreeReportMissingSettingsKeepsProof pins the harmless case: an
// absent settings file leaves the subscription proof intact with no warning.
func TestForWorktreeReportMissingSettingsKeepsProof(t *testing.T) {
	subscriptionSandbox(t)
	writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
	dir, _ := claudeWorktreeDir(t)
	subs := LoadSubscriptions(true)
	if !subs.claude {
		t.Fatal("account proof must load")
	}
	scoped, warnings := subs.forWorktree(dir)
	if !scoped.claude || len(warnings) != 0 {
		t.Fatalf("missing settings: claude=%v warnings=%v, want proof and silence", scoped.claude, warnings)
	}
}

// TestForWorktreeReportRefusedSettingsFailsClosed pins the disclosure: a
// directory at the settings path invalidates the proof and reports the path and
// reason for the parent to emit.
func TestForWorktreeReportRefusedSettingsFailsClosed(t *testing.T) {
	subscriptionSandbox(t)
	writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
	dir, _ := claudeWorktreeDir(t)
	settings := filepath.Join(dir, agent.ClaudeSettingsFile)
	if err := os.MkdirAll(settings, 0o700); err != nil {
		t.Fatal(err)
	}
	subs := LoadSubscriptions(true)
	scoped, warnings := subs.forWorktree(dir)
	if scoped.claude {
		t.Fatal("a refused settings file must invalidate the proof")
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0].Error(), settings) ||
		!strings.Contains(warnings[0].Error(), "not a regular file") {
		t.Fatalf("warnings = %v, want the path and the refusal reason", warnings)
	}
}

// TestReadPiOAuthRefusalIsReported pins auth.json disclosure: a missing file is
// silent, while an unreadable one returns the path and reason.
func TestReadPiOAuthRefusalIsReported(t *testing.T) {
	subscriptionSandbox(t)
	path := filepath.Join(agent.PiAgent.ConfigDir(), "auth.json")
	if _, err := readPiOAuth(path); err != nil {
		t.Fatalf("missing auth.json = %v, want silence", err)
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := readPiOAuth(path)
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("unreadable auth.json = %v, want path and reason", err)
	}
}

// TestClaudeAccountStatErrorVoidsProof pins F7: an unknowable account file must
// not fall back to the other path and invent a proof. A self-referential link
// makes stat fail with a cause other than "missing", which is the case a plain
// existence check hides.
func TestClaudeAccountStatErrorVoidsProof(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink loops need privileges on Windows")
	}
	env := subscriptionSandbox(t)
	link := filepath.Join(env.ClaudeDir, ".config.json")
	if err := os.Symlink(".config.json", link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	// A legacy-file proof must not be claimed when the primary is unknowable.
	writeClaudeAccount(t, "stripe_subscription", "2025-01-01T00:00:00Z")
	subs := LoadSubscriptions(true)
	if subs.claude {
		t.Fatal("an unstatable account file must not prove a subscription")
	}
	if subs.ClaudeErr == nil || !strings.Contains(subs.ClaudeErr.Error(), ".config.json") {
		t.Fatalf("claudeErr = %v, want the account stat failure", subs.ClaudeErr)
	}
}

// TestClaudeAccountDanglingSymlinkVoidsProof pins the ENOENT-distinction rule:
// a present primary entry whose symlink target is missing is not absence. It is
// an unreadable account, so it voids the proof instead of letting the fallback
// prove a subscription. The loop (ELOOP) case stays covered by
// TestClaudeAccountStatErrorVoidsProof.
func TestClaudeAccountDanglingSymlinkVoidsProof(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	env := subscriptionSandbox(t)
	link := filepath.Join(env.ClaudeDir, ".config.json")
	if err := os.Symlink(filepath.Join(env.ClaudeDir, "missing-target"), link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	// A legacy-file proof must not be claimed when the primary is dangling.
	writeClaudeAccount(t, "stripe_subscription", "2025-01-01T00:00:00Z")
	subs := LoadSubscriptions(true)
	if subs.claude {
		t.Fatal("a dangling primary account must not prove a subscription")
	}
	if subs.ClaudeErr == nil || !strings.Contains(subs.ClaudeErr.Error(), ".config.json") {
		t.Fatalf("claudeErr = %v, want the primary stat failure", subs.ClaudeErr)
	}
}
