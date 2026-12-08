package main

import (
	"bufio"
	"encoding/json"
	"errors"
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
	"wtm/internal/fs"
	"wtm/internal/testutil"
)

// subscription_test.go — the subscription proof and its two-price display. Every
// test drives the real credential files and the real session parsers under a
// sandboxed HOME, so the proof rules are exercised end to end, never mocked.

// piProviderLine builds one self-priced Pi assistant record with a provider, so
// a test drives the real parser and the provider capture.
func piProviderLine(provider string, total float64) string {
	return fmt.Sprintf(`{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","provider":%q,"model":"m","usage":{"cost":{"total":%v}}}}`, provider, total)
}

// piUsageWorktree folds one synthetic Pi session per given JSONL body through
// buildUsageForTest with the run's real credential proof.
func piUsageWorktree(t *testing.T, sessions ...string) core.WorktreeUsage {
	t.Helper()
	dir := t.TempDir()
	refs := make([]sessionRef, 0, len(sessions))
	for i, body := range sessions {
		path := filepath.Join(dir, fmt.Sprintf("s%d.jsonl", i))
		testutil.WriteFile(t, path, body, 0o644)
		refs = append(refs, sessionRef{path: path, harness: agent.PiAgent.Name})
	}
	u, err := buildUsageForTest(dir, sessionIndex{fs.Canonical(dir): refs}, nil, loadSubscriptions(false))
	if err != nil {
		t.Fatalf("buildUsageForTest: %v", err)
	}
	return u
}

// piUsageOne is the single-session case of piUsageWorktree.
func piUsageOne(t *testing.T, body string) core.WorktreeUsage {
	t.Helper()
	return piUsageWorktree(t, body+"\n")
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

// claudeWorktreeDir seeds one Claude session in a fresh dir and returns the dir
// with its index, so a test can seed project settings beside it.
func claudeWorktreeDir(t *testing.T) (string, sessionIndex) {
	t.Helper()
	dir := t.TempDir()
	return dir, usageIndex(t, dir, "s.jsonl", agent.ClaudeAgent.Name, claudeUsageLine(`{"input_tokens":100000}`))
}

// claudeUsageWorktree prices one Claude turn from the fixture catalog and the
// run's real credential proof.
func claudeUsageWorktree(t *testing.T) core.WorktreeUsage {
	t.Helper()
	dir, idx := claudeWorktreeDir(t)
	return buildClaudeUsage(t, dir, idx)
}

// buildClaudeUsage folds a seeded Claude worktree through the run's proof.
func buildClaudeUsage(t *testing.T, dir string, idx sessionIndex) core.WorktreeUsage {
	t.Helper()
	u, err := buildUsageForTest(dir, idx, testRates(t), loadSubscriptions(true))
	if err != nil {
		t.Fatalf("buildUsageForTest: %v", err)
	}
	return u
}

// worktreeJSON renders one usage through the machine contract and returns the
// raw object, so tests can assert both values and key presence.
func worktreeJSON(t *testing.T, u *core.WorktreeUsage) map[string]any {
	t.Helper()
	w := core.Worktree{Path: "/w", Usage: u}
	out := captureStdout(t, func() {
		if err := printStatusJSON([]core.Worktree{w}, at(0), 10*time.Hour, "/w"); err != nil {
			t.Fatalf("printStatusJSON: %v", err)
		}
	})
	var raw []map[string]any
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	return raw[0]
}

func TestPiProviderCapture(t *testing.T) {
	session := `{"type":"model_change","provider":"openai-codex","modelId":"gpt-5.4"}
{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","model":"gpt-5.4","usage":{"cost":{"total":1}}}}
{"type":"message","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","provider":"anthropic","model":"claude","usage":{"cost":{"total":2}}}}
{"type":"message","timestamp":"2026-01-01T00:00:02Z","message":{"role":"assistant","model":"claude","usage":{"cost":{"total":3}}}}
`
	parsed, err := piUsageEvents(bufio.NewReader(strings.NewReader(session)))
	if err != nil {
		t.Fatalf("piUsageEvents: %v", err)
	}
	events := parsed.Events
	want := []string{"openai-codex", "anthropic", "anthropic"}
	if len(events) != len(want) {
		t.Fatalf("events = %d, want %d", len(events), len(want))
	}
	for i, p := range want {
		if events[i].Provider != p {
			t.Errorf("event %d provider = %q, want %q", i, events[i].Provider, p)
		}
	}
}

// TestSubscriptionPiOAuthOnlyCovered pins the oauth-only rule: openai-codex can
// only bill through OAuth, so the session record alone proves the subscription.
func TestSubscriptionPiOAuthOnlyCovered(t *testing.T) {
	sandbox(t)
	u := piUsageOne(t, piProviderLine("openai-codex", 41.20))
	if got := costPairCell(u.Cost()); got != "$0.00/$41.20" {
		t.Fatalf("cost = %q, want $0.00/$41.20", got)
	}
	j := worktreeJSON(t, &u)
	if j["cost"] != 0.0 {
		t.Errorf("json cost = %v, want 0", j["cost"])
	}
	if j["listCost"] != 41.2 {
		t.Errorf("json listCost = %v, want 41.2", j["listCost"])
	}
}

// TestSubscriptionPiDualOAuthCovered pins the dual-mode rule: OAuth in the
// current auth.json proves a dual provider covered.
func TestSubscriptionPiDualOAuthCovered(t *testing.T) {
	sandbox(t)
	writeAuthJSON(t, `{"anthropic":{"type":"oauth"}}`)
	u := piUsageOne(t, piProviderLine("anthropic", 10))
	if got := costPairCell(u.Cost()); got != "$0.00/$10.00" {
		t.Fatalf("cost = %q, want $0.00/$10.00", got)
	}
}

// TestSubscriptionPiUnprovenStaysList pins the hard fallback rule across every
// way a Pi subscription can fail to prove: an api_key dual provider, an unknown
// provider, a dual provider with no auth.json, and no provider at all.
func TestSubscriptionPiUnprovenStaysList(t *testing.T) {
	cases := map[string]struct {
		auth string
		line string
	}{
		"dual api_key":        {`{"anthropic":{"type":"api_key"}}`, piProviderLine("anthropic", 10)},
		"dual missing entry":  {`{"deepseek":{"type":"api_key"}}`, piProviderLine("openai", 10)},
		"unknown provider":    {`{"anthropic":{"type":"oauth"}}`, piProviderLine("deepseek", 10)},
		"no provider":         {`{"anthropic":{"type":"oauth"}}`, `{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","model":"m","usage":{"cost":{"total":10}}}}` + "\n"},
		"missing auth file":   {"", piProviderLine("openai", 10)},
		"malformed auth file": {"{not json", piProviderLine("anthropic", 10)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			sandbox(t)
			if tc.auth != "" {
				writeAuthJSON(t, tc.auth)
			}
			u := piUsageOne(t, tc.line)
			if got := costPairCell(u.Cost()); got != "$10.00" {
				t.Fatalf("cost = %q, want the list price $10.00", got)
			}
			if _, ok := worktreeJSON(t, &u)["listCost"]; ok {
				t.Error("unproven output must omit listCost")
			}
		})
	}
}

// TestSubscriptionPiKimiException pins Pi's documented exception: kimi-coding
// bills as a subscription even when auth.json holds an api_key.
func TestSubscriptionPiKimiException(t *testing.T) {
	sandbox(t)
	writeAuthJSON(t, `{"kimi-coding":{"type":"api_key"}}`)
	u := piUsageOne(t, piProviderLine("kimi-coding", 7.5))
	if got := costPairCell(u.Cost()); got != "$0.00/$7.50" {
		t.Fatalf("cost = %q, want $0.00/$7.50", got)
	}
}

// TestSubscriptionCoveredWithUnknownList pins the mixed-truth rendering: a
// proven subscription with no list price shows a billed zero beside "unknown".
func TestSubscriptionCoveredWithUnknownList(t *testing.T) {
	sandbox(t)
	u := piUsageOne(t, `{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","provider":"openai-codex","model":"m","usage":{}}}`+"\n")
	if got := costPairCell(u.Cost()); got != "$0.00/unknown" {
		t.Fatalf("cost = %q, want $0.00/unknown", got)
	}
	j := worktreeJSON(t, &u)
	if j["cost"] != 0.0 {
		t.Errorf("json cost = %v, want 0", j["cost"])
	}
	v, ok := j["listCost"]
	if !ok {
		t.Fatal("covered output must carry listCost")
	}
	if v != nil {
		t.Errorf("listCost = %v, want null (unknown list)", v)
	}
}

// TestSubscriptionMixedWorktree pins that a covered and a metered session add
// up on both sides: the billed total keeps the metered cost, the list total
// keeps the full price.
func TestSubscriptionMixedWorktree(t *testing.T) {
	sandbox(t)
	u := piUsageWorktree(t,
		piProviderLine("openai-codex", 10)+"\n",
		`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"assistant","provider":"deepseek","model":"other","usage":{"cost":{"total":5}}}}`+"\n",
	)
	if got := costPairCell(u.Cost()); got != "$5.00/$15.00" {
		t.Fatalf("cost = %q, want $5.00/$15.00", got)
	}
	j := worktreeJSON(t, &u)
	if j["cost"] != 5.0 {
		t.Errorf("json cost = %v, want 5", j["cost"])
	}
	if j["listCost"] != 15.0 {
		t.Errorf("json listCost = %v, want 15", j["listCost"])
	}
}

// TestSubscriptionSpawnChildKeepsItsOwnProvider pins the spawn regression: a
// proven parent's child that Pi routed to a metered provider must stay at list
// price. Reading the parent's provider would fake a covered child, which is how
// a metered zai/glm child under an openai-codex parent showed a $billed/$list
// pair despite no subscription.
func TestSubscriptionSpawnChildKeepsItsOwnProvider(t *testing.T) {
	sandbox(t)
	body := `{"type":"model_change","timestamp":"2026-01-01T00:00:00Z","provider":"openai-codex","modelId":"m-parent"}` + "\n" +
		`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"toolResult","toolName":"spawn","details":{"model":"zai/glm","route":{"status":"routed","provider":"vercel-ai-gateway"},"stats":{"cost":0.06}}}}`
	u := piUsageOne(t, body)
	if got := costPairCell(u.Cost()); got != "$0.06" {
		t.Fatalf("cost = %q, want the metered list price $0.06", got)
	}
	if _, ok := worktreeJSON(t, &u)["listCost"]; ok {
		t.Error("a routed metered child must not produce a covered pair")
	}
}

// TestSubscriptionSpawnInheritedStaysCovered pins the other side: an inherited
// child under a proven parent is covered, so the fix never over-corrects.
func TestSubscriptionSpawnInheritedStaysCovered(t *testing.T) {
	sandbox(t)
	body := `{"type":"model_change","timestamp":"2026-01-01T00:00:00Z","provider":"openai-codex","modelId":"m-parent"}` + "\n" +
		`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"toolResult","toolName":"spawn","details":{"model":"m-child","route":{"status":"inherited"},"stats":{"cost":0.06}}}}`
	u := piUsageOne(t, body)
	if got := costPairCell(u.Cost()); got != "$0.00/$0.06" {
		t.Fatalf("cost = %q, want $0.00/$0.06", got)
	}
}

// TestSubscriptionSpawnLegacyChildStaysList pins the fail-closed rule end to
// end: a legacy results[] child carries no route, so even under a proven
// parent it stays at list price instead of inheriting the subscription.
func TestSubscriptionSpawnLegacyChildStaysList(t *testing.T) {
	sandbox(t)
	body := `{"type":"model_change","timestamp":"2026-01-01T00:00:00Z","provider":"openai-codex","modelId":"m-parent"}` + "\n" +
		`{"type":"message","timestamp":"2026-01-01T00:00:05Z","message":{"role":"toolResult","toolName":"spawn","details":{"mode":"spawn","results":[{"usage":{"model":"m-child","cost":0.06}}]}}}`
	u := piUsageOne(t, body)
	if got := costPairCell(u.Cost()); got != "$0.06" {
		t.Fatalf("cost = %q, want the metered list price $0.06", got)
	}
	if _, ok := worktreeJSON(t, &u)["listCost"]; ok {
		t.Error("a legacy child with no route must not produce a covered pair")
	}
}

// TestSubscriptionClaudeCovered pins the account proof: stripe_subscription with
// an event after the subscription start makes the turn covered.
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

func TestSubscriptionClaudeCovered(t *testing.T) {
	sandbox(t)
	writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
	u := claudeUsageWorktree(t)
	if got := costPairCell(u.Cost()); got != "$0.00/$0.10" {
		t.Fatalf("cost = %q, want $0.00/$0.10", got)
	}
}

// TestSubscriptionClaudeAcceptedBillingTypes pins the billing-type allowlist:
// every paid subscription shape proves coverage, while a metered override still
// voids it. Unknown shapes stay unproven in the table below.
func TestSubscriptionClaudeAcceptedBillingTypes(t *testing.T) {
	for _, billingType := range []string{
		"stripe_subscription",
		"stripe_subscription_contracted",
		"apple_subscription",
		"google_play_subscription",
	} {
		t.Run("covered/"+billingType, func(t *testing.T) {
			sandbox(t)
			writeClaudeAccount(t, billingType, "2020-01-01T00:00:00Z")
			u := claudeUsageWorktree(t)
			if got := costPairCell(u.Cost()); got != "$0.00/$0.10" {
				t.Fatalf("cost = %q, want $0.00/$0.10", got)
			}
			if _, ok := worktreeJSON(t, &u)["listCost"]; !ok {
				t.Error("covered output must carry listCost")
			}
		})
		t.Run("metered/"+billingType, func(t *testing.T) {
			sandbox(t)
			t.Setenv("ANTHROPIC_API_KEY", "sk-test")
			writeClaudeAccount(t, billingType, "2020-01-01T00:00:00Z")
			u := claudeUsageWorktree(t)
			if got := costPairCell(u.Cost()); got != "$0.10" {
				t.Fatalf("cost = %q, want list $0.10", got)
			}
		})
	}
}

// TestSubscriptionClaudeAccountFollowsSelectedFile pins the resolver: the file
// under the selected config dir decides the proof, so a stale HOME file can
// neither grant nor steal it.
func TestSubscriptionClaudeAccountFollowsSelectedFile(t *testing.T) {
	cases := map[string]struct {
		homeBody     string
		selectedBody string
		want         string
	}{
		"selected subscription wins": {
			homeBody:     claudeAccountBody("invoice", "2020-01-01T00:00:00Z", ""),
			selectedBody: claudeAccountBody("stripe_subscription", "2020-01-01T00:00:00Z", "false"),
			want:         "$0.00/$0.10",
		},
		"selected metered loses": {
			homeBody:     claudeAccountBody("stripe_subscription", "2020-01-01T00:00:00Z", "false"),
			selectedBody: claudeAccountBody("invoice", "2020-01-01T00:00:00Z", ""),
			want:         "$0.10",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			env := sandbox(t)
			writeClaudeAccountAt(t, filepath.Join(env.Home, ".claude.json"), tc.homeBody)
			writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"), tc.selectedBody)
			u := claudeUsageWorktree(t)
			if got := costPairCell(u.Cost()); got != tc.want {
				t.Fatalf("cost = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestSubscriptionClaudeConfigJSONPrimary pins the primary path: a .config.json
// in the config dir wins over .claude.json beside it, whatever the suffix.
func TestSubscriptionClaudeConfigJSONPrimary(t *testing.T) {
	sandbox(t)
	dir := agent.ClaudeAgent.ConfigDir()
	writeClaudeAccountAt(t, filepath.Join(dir, ".config.json"),
		claudeAccountBody("stripe_subscription", "2020-01-01T00:00:00Z", "false"))
	writeClaudeAccountAt(t, filepath.Join(dir, ".claude.json"),
		claudeAccountBody("invoice", "2020-01-01T00:00:00Z", ""))
	u := claudeUsageWorktree(t)
	if got := costPairCell(u.Cost()); got != "$0.00/$0.10" {
		t.Fatalf("cost = %q, want $0.00/$0.10 (the primary .config.json wins)", got)
	}
}

// TestSubscriptionClaudeCustomOAuthFile pins the custom-oauth suffix: when
// CLAUDE_CODE_CUSTOM_OAUTH_URL is set, the resolver reads
// .claude-custom-oauth.json instead of .claude.json.
func TestSubscriptionClaudeCustomOAuthFile(t *testing.T) {
	sandbox(t)
	t.Setenv("CLAUDE_CODE_CUSTOM_OAUTH_URL", "https://oauth.example")
	dir := agent.ClaudeAgent.ConfigDir()
	writeClaudeAccountAt(t, filepath.Join(dir, ".claude-custom-oauth.json"),
		claudeAccountBody("stripe_subscription", "2020-01-01T00:00:00Z", "false"))
	writeClaudeAccountAt(t, filepath.Join(dir, ".claude.json"),
		claudeAccountBody("invoice", "2020-01-01T00:00:00Z", ""))
	u := claudeUsageWorktree(t)
	if got := costPairCell(u.Cost()); got != "$0.00/$0.10" {
		t.Fatalf("cost = %q, want the custom-oauth file's proof", got)
	}
}

// TestSubscriptionClaudeOveragePossibleIsEstimated pins the tri-state: a proven
// subscription that still allows extra usage bills $0 inside the allowance but
// may charge list price over it, so the billed zero is an estimate and the list
// price is shown beside it.
func TestSubscriptionClaudeOveragePossibleIsEstimated(t *testing.T) {
	for _, tc := range []struct{ name, extra string }{{"enabled", "true"}, {"absent", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			sandbox(t)
			writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"),
				claudeAccountBody("stripe_subscription", "2020-01-01T00:00:00Z", tc.extra))
			u := claudeUsageWorktree(t)
			if got := costPairCell(u.Cost()); got != "~$0.00/$0.10" {
				t.Fatalf("cost = %q, want ~$0.00/$0.10", got)
			}
			j := worktreeJSON(t, &u)
			if j["cost"] != 0.0 {
				t.Errorf("json cost = %v, want 0", j["cost"])
			}
			if j["costEstimated"] != true {
				t.Errorf("json costEstimated = %v, want true", j["costEstimated"])
			}
		})
	}
}

// TestSubscriptionClaudeAllowanceOnlyIsExact pins the exact side: the account
// explicitly disables extra usage, so the $0 marginal cost is known, not
// estimated, and the estimated flag stays absent.
func TestSubscriptionClaudeAllowanceOnlyIsExact(t *testing.T) {
	sandbox(t)
	writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
	u := claudeUsageWorktree(t)
	if got := costPairCell(u.Cost()); got != "$0.00/$0.10" {
		t.Fatalf("cost = %q, want $0.00/$0.10", got)
	}
	if _, ok := worktreeJSON(t, &u)["costEstimated"]; ok {
		t.Error("an exact allowance-only cost must omit costEstimated")
	}
}

// TestSubscriptionClaudeUnprovenStaysList pins every way the Claude proof fails:
// a metered override, a different billing type, and an event before the
// subscription was created.
func TestSubscriptionClaudeUnprovenStaysList(t *testing.T) {
	cases := map[string]struct {
		prepare func(t *testing.T)
	}{
		"api key override": {func(t *testing.T) {
			t.Setenv("ANTHROPIC_API_KEY", "sk-test")
			writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
		}},
		"bedrock override": {func(t *testing.T) {
			t.Setenv("CLAUDE_CODE_USE_BEDROCK", "1")
			writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
		}},
		"vertex override": {func(t *testing.T) {
			t.Setenv("CLAUDE_CODE_USE_VERTEX", "1")
			writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
		}},
		"api key descriptor override": {func(t *testing.T) {
			t.Setenv("CLAUDE_CODE_API_KEY_FILE_DESCRIPTOR", "3")
			writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
		}},
		"anthropic aws override": {func(t *testing.T) {
			t.Setenv("CLAUDE_CODE_USE_ANTHROPIC_AWS", "1")
			writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
		}},
		"mantle override": {func(t *testing.T) {
			t.Setenv("CLAUDE_CODE_USE_MANTLE", "1")
			writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
		}},
		"key helper": {func(t *testing.T) {
			writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
			testutil.WriteFile(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), "settings.json"), `{"apiKeyHelper":"/bin/fetch"}`, 0o600)
		}},
		"local key helper": {func(t *testing.T) {
			writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
			testutil.WriteFile(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), "settings.local.json"), `{"apiKeyHelper":"/bin/fetch"}`, 0o600)
		}},
		"settings env key": {func(t *testing.T) {
			writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
			testutil.WriteFile(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), "settings.local.json"), `{"env":{"CLAUDE_CODE_USE_VERTEX":"1"}}`, 0o600)
		}},
		"user settings env key": {func(t *testing.T) {
			writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
			testutil.WriteFile(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), "settings.json"), `{"env":{"CLAUDE_CODE_USE_VERTEX":"1"}}`, 0o600)
		}},
		"settings api key descriptor": {func(t *testing.T) {
			writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
			testutil.WriteFile(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), "settings.local.json"), `{"env":{"CLAUDE_CODE_API_KEY_FILE_DESCRIPTOR":"3"}}`, 0o600)
		}},
		"settings anthropic aws": {func(t *testing.T) {
			writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
			testutil.WriteFile(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), "settings.local.json"), `{"env":{"CLAUDE_CODE_USE_ANTHROPIC_AWS":"1"}}`, 0o600)
		}},
		"settings mantle": {func(t *testing.T) {
			writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
			testutil.WriteFile(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), "settings.local.json"), `{"env":{"CLAUDE_CODE_USE_MANTLE":"1"}}`, 0o600)
		}},
		"unix socket override": {func(t *testing.T) {
			t.Setenv("ANTHROPIC_UNIX_SOCKET", "/tmp/claude.sock")
			writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
		}},
		"settings unix socket": {func(t *testing.T) {
			writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
			testutil.WriteFile(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), "settings.local.json"), `{"env":{"ANTHROPIC_UNIX_SOCKET":"/tmp/claude.sock"}}`, 0o600)
		}},
		"other billing type": {func(t *testing.T) {
			writeClaudeAccount(t, "invoice", "2020-01-01T00:00:00Z")
		}},
		"unknown billing type": {func(t *testing.T) {
			writeClaudeAccount(t, "future_subscription", "2020-01-01T00:00:00Z")
		}},
		"before subscription": {func(t *testing.T) {
			writeClaudeAccount(t, "stripe_subscription", "2027-01-01T00:00:00Z")
		}},
		"no account file": {func(t *testing.T) {}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			sandbox(t)
			tc.prepare(t)
			u := claudeUsageWorktree(t)
			if got := costPairCell(u.Cost()); got != "$0.10" {
				t.Fatalf("cost = %q, want the list price $0.10", got)
			}
			if _, ok := worktreeJSON(t, &u)["listCost"]; ok {
				t.Error("unproven output must omit listCost")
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
					sandbox(t)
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
					if got := costPairCell(u.Cost()); got != want {
						t.Fatalf("%s=%q cost = %q, want %q", key, tc.value, got, want)
					}
				})
			}
		}
	}
}

// TestSubscriptionClaudeProjectOverrideStaysList pins the repo-level rule:
// Claude Code reads the worktree's own .claude/settings*.json, so an
// apiKeyHelper or a metered env key there bills outside the subscription.
func TestSubscriptionClaudeProjectOverrideStaysList(t *testing.T) {
	cases := map[string]struct {
		path string
		body string
	}{
		"helper settings":       {agent.ClaudeSettingsFile, `{"apiKeyHelper":"/bin/fetch"}`},
		"helper local settings": {agent.ClaudeLocalSettingsFile, `{"apiKeyHelper":"/bin/fetch"}`},
		"env api key":           {agent.ClaudeSettingsFile, `{"env":{"ANTHROPIC_API_KEY":"sk-test"}}`},
		"env key descriptor":    {agent.ClaudeSettingsFile, `{"env":{"CLAUDE_CODE_API_KEY_FILE_DESCRIPTOR":"3"}}`},
		"env vertex":            {agent.ClaudeLocalSettingsFile, `{"env":{"CLAUDE_CODE_USE_VERTEX":"1"}}`},
		"env anthropic aws":     {agent.ClaudeLocalSettingsFile, `{"env":{"CLAUDE_CODE_USE_ANTHROPIC_AWS":"1"}}`},
		"env mantle":            {agent.ClaudeLocalSettingsFile, `{"env":{"CLAUDE_CODE_USE_MANTLE":"1"}}`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			sandbox(t)
			writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
			dir, idx := claudeWorktreeDir(t)
			testutil.WriteFile(t, filepath.Join(dir, tc.path), tc.body, 0o600)
			u := buildClaudeUsage(t, dir, idx)
			if got := costPairCell(u.Cost()); got != "$0.10" {
				t.Fatalf("cost = %q, want the list price $0.10", got)
			}
			if _, ok := worktreeJSON(t, &u)["listCost"]; ok {
				t.Error("a repo override must omit listCost")
			}
		})
	}
}

// TestSubscriptionClaudeProjectDisabledFlagStaysCovered pins the boolean grammar
// on the repo path: a disabled provider switch keeps the account proof.
func TestSubscriptionClaudeProjectDisabledFlagStaysCovered(t *testing.T) {
	sandbox(t)
	writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
	dir, idx := claudeWorktreeDir(t)
	testutil.WriteFile(t, filepath.Join(dir, agent.ClaudeLocalSettingsFile), `{"env":{"CLAUDE_CODE_USE_VERTEX":"false"}}`, 0o600)
	u := buildClaudeUsage(t, dir, idx)
	if got := costPairCell(u.Cost()); got != "$0.00/$0.10" {
		t.Fatalf("cost = %q, want $0.00/$0.10 (a disabled switch keeps coverage)", got)
	}
}

// TestSubscriptionClaudeCleanProjectStaysCovered pins the other side: a project
// setting that does not touch a metered key keeps the account proof.
func TestSubscriptionClaudeCleanProjectStaysCovered(t *testing.T) {
	sandbox(t)
	writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
	dir, idx := claudeWorktreeDir(t)
	testutil.WriteFile(t, filepath.Join(dir, agent.ClaudeSettingsFile), `{"env":{"WTM_UNRELATED":"1"}}`, 0o600)
	u := buildClaudeUsage(t, dir, idx)
	if got := costPairCell(u.Cost()); got != "$0.00/$0.10" {
		t.Fatalf("cost = %q, want $0.00/$0.10", got)
	}
}

// TestSubscriptionClaudeParentSettingsIgnored pins the scope: a metered helper
// in an ancestor directory voids the proof, so the turn stays at list price;
// WTM_CLAUDE_PARENT_SCOPE=0 disables the ancestor walk and keeps it covered.
func TestSubscriptionClaudeParentSettingsIgnored(t *testing.T) {
	for _, file := range []string{agent.ClaudeSettingsFile, agent.ClaudeLocalSettingsFile} {
		t.Run(file, func(t *testing.T) {
			seed := func(t *testing.T) (string, sessionIndex) {
				t.Helper()
				sandbox(t)
				writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
				parent := t.TempDir()
				testutil.WriteFile(t, filepath.Join(parent, file), `{"apiKeyHelper":"/bin/fetch"}`, 0o600)
				dir := filepath.Join(parent, "child")
				return dir, usageIndex(t, dir, "s.jsonl", agent.ClaudeAgent.Name, claudeUsageLine(`{"input_tokens":100000}`))
			}
			t.Run("parent voids", func(t *testing.T) {
				dir, idx := seed(t)
				u := buildClaudeUsage(t, dir, idx)
				if got := costPairCell(u.Cost()); got != "$0.10" {
					t.Fatalf("cost = %q, want $0.10 (ancestor settings void the proof)", got)
				}
				if _, ok := worktreeJSON(t, &u)["listCost"]; ok {
					t.Error("unproven output must omit listCost")
				}
			})
			t.Run("scope disabled", func(t *testing.T) {
				dir, idx := seed(t)
				t.Setenv("WTM_CLAUDE_PARENT_SCOPE", "0")
				u := buildClaudeUsage(t, dir, idx)
				if got := costPairCell(u.Cost()); got != "$0.00/$0.10" {
					t.Fatalf("cost = %q, want $0.00/$0.10 (disabled ancestor walk)", got)
				}
			})
		})
	}
}

// TestSubscriptionClaudeGrandparentSettingsVoidProof pins the full ancestor
// walk: a metered settings file above the immediate parent still voids the
// proof, so a nested checkout cannot hide a helper one level up. The disabled
// subtest proves the grandparent, not ambient host state, caused the verdict.
func TestSubscriptionClaudeGrandparentSettingsVoidProof(t *testing.T) {
	seed := func(t *testing.T) (string, sessionIndex) {
		t.Helper()
		sandbox(t)
		writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
		grand := t.TempDir()
		testutil.WriteFile(t, filepath.Join(grand, agent.ClaudeSettingsFile), `{"apiKeyHelper":"/bin/fetch"}`, 0o600)
		dir := filepath.Join(grand, "mid", "child")
		return dir, usageIndex(t, dir, "s.jsonl", agent.ClaudeAgent.Name, claudeUsageLine(`{"input_tokens":100000}`))
	}
	t.Run("grandparent voids", func(t *testing.T) {
		dir, idx := seed(t)
		u := buildClaudeUsage(t, dir, idx)
		if got := costPairCell(u.Cost()); got != "$0.10" {
			t.Fatalf("cost = %q, want the list price $0.10: a grandparent helper voids the proof", got)
		}
		if _, ok := worktreeJSON(t, &u)["listCost"]; ok {
			t.Error("unproven output must omit listCost")
		}
	})
	t.Run("scope disabled", func(t *testing.T) {
		dir, idx := seed(t)
		t.Setenv("WTM_CLAUDE_PARENT_SCOPE", "0")
		u := buildClaudeUsage(t, dir, idx)
		if got := costPairCell(u.Cost()); got != "$0.00/$0.10" {
			t.Fatalf("cost = %q, want $0.00/$0.10: disabling the walk keeps the proof", got)
		}
		if _, ok := worktreeJSON(t, &u)["listCost"]; !ok {
			t.Error("covered output must carry listCost")
		}
	})
}

// TestSubscriptionClaudeManagedOverrideStaysList pins the enterprise rule: a
// managed-settings.json with a helper or metered env key voids every
// worktree's proof at once, since IT owns that file.
func TestSubscriptionClaudeManagedOverrideStaysList(t *testing.T) {
	cases := map[string]string{
		"helper":            `{"apiKeyHelper":"/bin/fetch"}`,
		"env key":           `{"env":{"CLAUDE_CODE_USE_VERTEX":"1"}}`,
		"env anthropic aws": `{"env":{"CLAUDE_CODE_USE_ANTHROPIC_AWS":"1"}}`,
		"env mantle":        `{"env":{"CLAUDE_CODE_USE_MANTLE":"1"}}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			sandbox(t)
			managed := filepath.Join(t.TempDir(), "managed-settings.json")
			testutil.WriteFile(t, managed, body, 0o600)
			t.Setenv("WTM_MANAGED_SETTINGS", managed)
			writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
			u := claudeUsageWorktree(t)
			if got := costPairCell(u.Cost()); got != "$0.10" {
				t.Fatalf("cost = %q, want the list price $0.10", got)
			}
			if _, ok := worktreeJSON(t, &u)["listCost"]; ok {
				t.Error("a managed override must omit listCost")
			}
		})
	}
}

// TestSubscriptionClaudeManagedDisabledFlagStaysCovered pins the boolean
// grammar on the enterprise path: a disabled switch keeps coverage.
func TestSubscriptionClaudeManagedDisabledFlagStaysCovered(t *testing.T) {
	sandbox(t)
	managed := filepath.Join(t.TempDir(), "managed-settings.json")
	testutil.WriteFile(t, managed, `{"env":{"CLAUDE_CODE_USE_MANTLE":"0"}}`, 0o600)
	t.Setenv("WTM_MANAGED_SETTINGS", managed)
	writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
	u := claudeUsageWorktree(t)
	if got := costPairCell(u.Cost()); got != "$0.00/$0.10" {
		t.Fatalf("cost = %q, want $0.00/$0.10 (a disabled switch keeps coverage)", got)
	}
}

// TestSubscriptionClaudeWorktreeSettingsIsolation pins the per-worktree scope:
// one loaded proof covers a clean worktree and drops only the worktree carrying
// its own metered settings, with no leak either way.
func TestSubscriptionClaudeWorktreeSettingsIsolation(t *testing.T) {
	sandbox(t)
	writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
	base := t.TempDir()
	dirty := filepath.Join(base, "dirty")
	testutil.WriteFile(t, filepath.Join(dirty, agent.ClaudeSettingsFile), `{"apiKeyHelper":"/bin/fetch"}`, 0o600)
	subs := loadSubscriptions(true)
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
		if got := costPairCell(u.Cost()); got != want {
			t.Errorf("%s cost = %q, want %q", dir, got, want)
		}
	}
	if !subs.claude {
		t.Error("scoping one worktree must not poison the shared proof")
	}
}

// TestSubscriptionClaudeMissingSinceDatedStaysList pins the fail-closed rule:
// an absent or unparseable start mark proves nothing about dated history, so
// a dated event stays at list price. Only a dateless event (no timestamp to
// contradict the proof) stays covered — see TestClaudeProvenMissingSince.
func TestSubscriptionClaudeMissingSinceDatedStaysList(t *testing.T) {
	for _, since := range []string{"", "not-a-time"} {
		t.Run("since="+since, func(t *testing.T) {
			sandbox(t)
			writeClaudeAccount(t, "stripe_subscription", since)
			u := claudeUsageWorktree(t)
			if got := costPairCell(u.Cost()); got != "$0.10" {
				t.Fatalf("cost = %q, want the list price $0.10", got)
			}
			if _, ok := worktreeJSON(t, &u)["listCost"]; ok {
				t.Error("an unproven dated event must omit listCost")
			}
		})
	}
}

// TestClaudeProvenMissingSince pins the zero-since boundary directly (both
// parsers drop dateless records, so no fixture can produce one end to end):
// with no known start, dated events are unproven, dateless ones covered.
func TestClaudeProvenMissingSince(t *testing.T) {
	s := subscriptions{claude: true}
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
	sandbox(t)
	writeClaudeAccount(t, "stripe_subscription", "2026-01-01T00:00:00Z")
	u := claudeUsageWorktree(t)
	if got := costPairCell(u.Cost()); got != "$0.00/$0.10" {
		t.Fatalf("cost = %q, want $0.00/$0.10 (event at exact since is covered)", got)
	}
}

// TestSubscriptionListCostAtEveryLevel pins the machine contract: a proven
// subscription carries listCost at the worktree, harness, and model levels.
func TestSubscriptionListCostAtEveryLevel(t *testing.T) {
	sandbox(t)
	u := piUsageOne(t, piProviderLine("openai-codex", 41.20))
	j := worktreeJSON(t, &u)
	if j["listCost"] != 41.2 {
		t.Errorf("worktree listCost = %v, want 41.2", j["listCost"])
	}
	harness := j["usage"].(map[string]any)[agent.PiAgent.Name].(map[string]any)
	if harness["listCost"] != 41.2 {
		t.Errorf("harness listCost = %v, want 41.2", harness["listCost"])
	}
	model := harness["models"].(map[string]any)["m"].(map[string]any)
	if model["listCost"] != 41.2 {
		t.Errorf("model listCost = %v, want 41.2", model["listCost"])
	}
}

// TestSubscriptionEqualListShowsNoPair pins the one show rule: a proven
// subscription whose list is also zero has nothing to compare, so the table
// shows one value and the JSON omits listCost.
func TestSubscriptionEqualListShowsNoPair(t *testing.T) {
	sandbox(t)
	u := piUsageOne(t, piProviderLine("openai-codex", 0))
	if got := costPairCell(u.Cost()); got != "$0.00" {
		t.Fatalf("cost = %q, want $0.00", got)
	}
	if _, ok := worktreeJSON(t, &u)["listCost"]; ok {
		t.Error("an equal list price must omit listCost")
	}
}

// TestSubscriptionPartialCoveredOmitsListCost pins the both-unknown case: when
// a partial total taints both sides, neither price is comparable, so the table
// reads "unknown" and the JSON omits listCost at every level. A null beside
// "unknown" adds no signal, so even a harness whose amounts differ before
// tainting omits the key once both sides are unknown.
func TestSubscriptionPartialCoveredOmitsListCost(t *testing.T) {
	sandbox(t)
	u := piUsageOne(t, piProviderLine("openai-codex", 10))
	markPartial(&u, map[string]bool{agent.PiAgent.Name: true})
	if got := costPairCell(u.Cost()); got != "unknown" {
		t.Fatalf("cost = %q, want unknown", got)
	}
	j := worktreeJSON(t, &u)
	// Worktree total: both sides unknown and equal, so listCost is omitted.
	if _, ok := j["listCost"]; ok {
		t.Error("a tainted equal total must omit listCost: no side is comparable")
	}
	// Harness level: both sides tainted unknown, so listCost is omitted as well.
	harness, ok := j["usage"].(map[string]any)[agent.PiAgent.Name].(map[string]any)
	if !ok {
		t.Fatalf("harness entry missing: %+v", j["usage"])
	}
	if harness["cost"] != nil {
		t.Errorf("harness cost = %v, want null (unknown)", harness["cost"])
	}
	if v, present := harness["listCost"]; present {
		t.Errorf("harness listCost = %v, want omitted (both sides unknown)", v)
	}
}

// TestSubscriptionUnprovenOutputUnchanged pins the regression contract: with no
// proof anywhere, the cost cell and JSON are exactly today's list-price output.
func TestSubscriptionUnprovenOutputUnchanged(t *testing.T) {
	sandbox(t)
	u := piUsageOne(t, piProviderLine("deepseek", 1.5))
	w := core.Worktree{Path: "/w", Usage: &u}
	if got := cellCost(w, columnContext{}); got != "$1.50" {
		t.Errorf("table cost = %q, want $1.50", got)
	}
	j := worktreeJSON(t, &u)
	if j["cost"] != 1.5 {
		t.Errorf("json cost = %v, want 1.5", j["cost"])
	}
	if _, ok := j["listCost"]; ok {
		t.Error("unproven output must omit listCost at the worktree level")
	}
	harness := j["usage"].(map[string]any)["pi"].(map[string]any)
	if harness["cost"] != 1.5 {
		t.Errorf("harness cost = %v, want 1.5", harness["cost"])
	}
	if _, ok := harness["listCost"]; ok {
		t.Error("unproven output must omit listCost at the harness level")
	}
	model := harness["models"].(map[string]any)["m"].(map[string]any)
	if _, ok := model["listCost"]; ok {
		t.Error("unproven output must omit listCost at the model level")
	}
}

// TestSubscriptionClaudeLegacyMissingFieldIsOveragePossible pins that a legacy
// account file without hasExtraUsageEnabled may still bill overage, so the
// covered $0 is an estimate. A future upgrade that writes the field as false
// flips this to an exact $0.
func TestSubscriptionClaudeLegacyMissingFieldIsOveragePossible(t *testing.T) {
	sandbox(t)
	writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"),
		`{"oauthAccount":{"billingType":"stripe_subscription","subscriptionCreatedAt":"2020-01-01T00:00:00Z"}}`)
	u := claudeUsageWorktree(t)
	if got := costPairCell(u.Cost()); got != "~$0.00/$0.10" {
		t.Fatalf("cost = %q, want ~$0.00/$0.10 (absent field means overage possible)", got)
	}
	if _, ok := worktreeJSON(t, &u)["costEstimated"]; !ok {
		t.Error("a legacy overage-possible cost must set costEstimated")
	}
}

// TestSubscriptionClaudeZeroTokenStaysExact pins 2C: a zero-token turn under an
// overage-possible proof costs exactly $0 — there is nothing to push into
// overage, so the estimate flag must stay absent.
func TestSubscriptionClaudeZeroTokenStaysExact(t *testing.T) {
	sandbox(t)
	writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"),
		claudeAccountBody("stripe_subscription", "2020-01-01T00:00:00Z", "true"))
	dir := t.TempDir()
	idx := usageIndex(t, dir, "s.jsonl", agent.ClaudeAgent.Name, claudeUsageLine(`{}`))
	u, err := buildUsageForTest(dir, idx, testRates(t), loadSubscriptions(true))
	if err != nil {
		t.Fatal(err)
	}
	if got := costPairCell(u.Cost()); got != "$0.00" {
		t.Fatalf("cost = %q, want $0.00 (a zero-token turn is exact)", got)
	}
	if _, ok := worktreeJSON(t, &u)["costEstimated"]; ok {
		t.Error("a zero-token turn must omit costEstimated")
	}
}

// TestClaudeAccountFileBaseMapping pins the config-dir owner: claudeAccountFile
// builds its suffixed path from CLAUDE_CONFIG_DIR when set, else HOME. The
// .config.json primary must be absent so the resolver reaches the suffixed
// candidate.
func TestClaudeAccountFileBaseMapping(t *testing.T) {
	env := sandbox(t)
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
		setup func(t *testing.T, env sandboxEnv)
		oauth bool
		want  string
	}{
		"selected config dir wins over HOME": {func(t *testing.T, env sandboxEnv) {
			writeClaudeAccountAt(t, filepath.Join(env.Home, ".claude.json"), sub)
			writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"), metered)
		}, false, "$0.10"},
		"HOME subscription loses to selected metered": {func(t *testing.T, env sandboxEnv) {
			writeClaudeAccountAt(t, filepath.Join(env.Home, ".claude.json"), metered)
			writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"), sub)
		}, false, "$0.00/$0.10"},
		"HOME file decides when config dir unset": {func(t *testing.T, env sandboxEnv) {
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			writeClaudeAccountAt(t, filepath.Join(env.Home, ".claude.json"), sub)
		}, false, "$0.00/$0.10"},
		"config.json primary wins over selected claude file": {func(t *testing.T, env sandboxEnv) {
			writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".config.json"), sub)
			writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"), metered)
		}, false, "$0.00/$0.10"},
		"custom-oauth suffix wins when endpoint set": {func(t *testing.T, env sandboxEnv) {
			writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude-custom-oauth.json"), sub)
			writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"), metered)
		}, true, "$0.00/$0.10"},
		"plain file ignored when endpoint set": {func(t *testing.T, env sandboxEnv) {
			writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"), sub)
		}, true, "$0.10"},
		"missing file stays list": {func(t *testing.T, env sandboxEnv) {}, false, "$0.10"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			env := sandbox(t)
			if tc.oauth {
				t.Setenv("CLAUDE_CODE_CUSTOM_OAUTH_URL", "https://oauth.example")
			}
			tc.setup(t, env)
			u := claudeUsageWorktree(t)
			if got := costPairCell(u.Cost()); got != tc.want {
				t.Fatalf("cost = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestSubscriptionOverageUnknownListShape pins 3B: a proven overage-possible
// turn with no catalog bills ~$0.00 against an unknown list, and the JSON keeps
// the number, the estimate flag, and an explicit null listCost.
func TestSubscriptionOverageUnknownListShape(t *testing.T) {
	sandbox(t)
	writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"),
		claudeAccountBody("stripe_subscription", "2020-01-01T00:00:00Z", "true"))
	dir := t.TempDir()
	idx := usageIndex(t, dir, "s.jsonl", agent.ClaudeAgent.Name, claudeUsageLine(`{"input_tokens":100000}`))
	u, err := buildUsageForTest(dir, idx, nil, loadSubscriptions(true))
	if err != nil {
		t.Fatal(err)
	}
	if got := costPairCell(u.Cost()); got != "~$0.00/unknown" {
		t.Fatalf("cost = %q, want ~$0.00/unknown", got)
	}
	j := worktreeJSON(t, &u)
	if j["cost"] != 0.0 {
		t.Errorf("json cost = %v, want 0", j["cost"])
	}
	if j["costEstimated"] != true {
		t.Errorf("json costEstimated = %v, want true", j["costEstimated"])
	}
	lc, present := j["listCost"]
	if !present {
		t.Fatal("a proven subscription with an unknown list must keep listCost (null)")
	}
	if lc != nil {
		t.Errorf("json listCost = %v, want null", lc)
	}
	if _, ok := j["listCostEstimated"]; ok {
		t.Error("an unknown list must omit listCostEstimated")
	}
}

// TestSubscriptionOverageWebSearchOnlyIsEstimated pins that a covered event
// whose only spend is a web search reads estimated, not an exact zero: the
// search can overflow the allowance and bill at list price.
func TestSubscriptionOverageWebSearchOnlyIsEstimated(t *testing.T) {
	sandbox(t)
	writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"),
		claudeAccountBody("stripe_subscription", "2020-01-01T00:00:00Z", "true"))
	dir := t.TempDir()
	idx := usageIndex(t, dir, "s.jsonl", agent.ClaudeAgent.Name,
		claudeUsageLine(`{"server_tool_use":{"web_search_requests":2}}`))
	u, err := buildUsageForTest(dir, idx, nil, loadSubscriptions(true))
	if err != nil {
		t.Fatal(err)
	}
	if got := costPairCell(u.Cost()); got != "~$0.00/unknown" {
		t.Fatalf("cost = %q, want ~$0.00/unknown (a covered web-search-only turn is an estimate)", got)
	}
	if j := worktreeJSON(t, &u); j["costEstimated"] != true {
		t.Errorf("json costEstimated = %v, want true", j["costEstimated"])
	}
}

// TestParentScopeKillSwitchWarnsOncePerRun pins the kill switch: it keeps the
// proof fail-open and discloses itself once per run. loadUsage owns that single
// disclosure, so no shared latch can race the parse pool.
func TestParentScopeKillSwitchWarnsOncePerRun(t *testing.T) {
	sandbox(t)
	writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
	t.Setenv("WTM_CLAUDE_PARENT_SCOPE", "0")
	if subs := loadSubscriptions(true); !subs.claude {
		t.Fatal("fixture must seed a proven Claude subscription")
	}
	dir, idx := claudeWorktreeDir(t)
	ratesPath := filepath.Join(t.TempDir(), "rates.json")
	testutil.WriteFile(t, ratesPath, testCatalog, 0o644)
	t.Setenv(ratesEnv, ratesPath)
	ws := workspace{wts: []core.Worktree{{Path: dir}}, idx: idx}
	for run := 1; run <= 2; run++ {
		errOut := captureStderr(t, func() { _ = ws.loadUsage(nil, nowFunc()) })
		if got := strings.Count(errOut, "WTM_CLAUDE_PARENT_SCOPE=0"); got != 1 {
			t.Fatalf("run %d warnings = %d, want exactly 1 per run:\n%s", run, got, errOut)
		}
	}
}

// TestClaudeAccountLargeHistoryProves pins the streaming read: a multi-MB
// history field ahead of oauthAccount must not void the proof.
func TestClaudeAccountLargeHistoryProves(t *testing.T) {
	sandbox(t)
	history := strings.Repeat("x", 4<<20)
	body := fmt.Sprintf(`{"projects":{"p":{"history":[%q]}},"oauthAccount":{"billingType":"stripe_subscription","subscriptionCreatedAt":"2020-01-01T00:00:00Z","hasExtraUsageEnabled":false}}`, history)
	writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"), body)
	subs := loadSubscriptions(true)
	if !subs.claude {
		t.Fatal("a large history field must not void the proof")
	}
	if want := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC); !subs.since.Equal(want) {
		t.Fatalf("since = %v, want %v", subs.since, want)
	}
}

// TestClaudeAccountOversizedWarns pins the size failure: a capped read must not
// read as a corrupt file, because a silent list-price fallback hides its cause.
func TestClaudeAccountOversizedWarns(t *testing.T) {
	sandbox(t)
	path := filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := f.Truncate(claudeAccountMaxBytes + 1); err != nil {
		t.Fatal(err)
	}
	subs := loadSubscriptions(true)
	if subs.claude || !errors.Is(subs.claudeErr, fs.ErrFileTooLarge) {
		t.Fatalf("proof = %v, err = %v; want no proof and ErrFileTooLarge", subs.claude, subs.claudeErr)
	}
	dir, idx := claudeWorktreeDir(t)
	ratesPath := filepath.Join(t.TempDir(), "rates.json")
	testutil.WriteFile(t, ratesPath, testCatalog, 0o644)
	t.Setenv(ratesEnv, ratesPath)
	ws := workspace{wts: []core.Worktree{{Path: dir}}, idx: idx}
	errOut := captureStderr(t, func() { _ = ws.loadUsage(nil, nowFunc()) })
	if !strings.Contains(errOut, "67108865") || !strings.Contains(errOut, "list price") {
		t.Fatalf("warning must name the size and the list-price fallback:\n%s", errOut)
	}
}

// TestClaudeAccountTrailingDataStaysUnproven pins strict decoding: a valid
// object followed by garbage is a corrupt file, not a proof.
func TestClaudeAccountTrailingDataStaysUnproven(t *testing.T) {
	sandbox(t)
	writeClaudeAccountAt(t, filepath.Join(agent.ClaudeAgent.ConfigDir(), ".claude.json"),
		claudeAccountBody("stripe_subscription", "2020-01-01T00:00:00Z", "false")+" trailing")
	if loadSubscriptions(true).claude {
		t.Fatal("trailing data must not prove the subscription")
	}
}

// TestLoadSubscriptionsSkipsUnusedClaude pins the gated read: a Pi-only run must
// not let a Claude account file prove anything, while the Pi proof still loads.
func TestLoadSubscriptionsSkipsUnusedClaude(t *testing.T) {
	sandbox(t)
	writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
	writeAuthJSON(t, `{"anthropic":{"type":"oauth"}}`)
	subs := loadSubscriptions(false)
	if subs.claude || subs.managed {
		t.Fatal("a Pi-only run must not read the Claude account or its managed verdict")
	}
	if !subs.piOAuth["anthropic"] {
		t.Fatal("the Pi credential proof must still load")
	}
	if !loadSubscriptions(true).claude {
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
	sandbox(t)
	writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
	dir, _ := claudeWorktreeDir(t)
	subs := loadSubscriptions(true)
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
	sandbox(t)
	writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
	dir, _ := claudeWorktreeDir(t)
	settings := filepath.Join(dir, agent.ClaudeSettingsFile)
	if err := os.MkdirAll(settings, 0o700); err != nil {
		t.Fatal(err)
	}
	subs := loadSubscriptions(true)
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
	sandbox(t)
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

// TestStatusWarnsOnRefusedProjectSettings pins the e2e path: status finishes and
// warns with the settings path and the reason, instead of silently using list
// price.
func TestStatusWarnsOnRefusedProjectSettings(t *testing.T) {
	sandbox(t)
	repo := testutil.InitRepo(t, "main")
	testutil.WriteFile(t, filepath.Join(repo, "README.md"), "hello\n", 0o644)
	testutil.GitCommit(t, repo, "seed", "README.md")
	wt := filepath.Join(filepath.Dir(repo), "wt")
	testutil.GitWorktreeAdd(t, repo, wt, "wt", "main")
	mkClaudeSession(t, wt, "owned", time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
	rates, err := filepath.Abs("test/fixtures/rates.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(ratesEnv, rates)
	settings := filepath.Join(wt, agent.ClaudeSettingsFile)
	if err := os.MkdirAll(settings, 0o700); err != nil {
		t.Fatal(err)
	}
	// An unclean spelling must still match: status names the canonical path it
	// read, so a raw compare must fail on every OS, not only Windows.
	expected := settings + string(os.PathSeparator) + "."

	_, stderr, rc := runWTM(t, repo, nil, "status")
	if rc != 0 {
		t.Fatalf("rc = %d, want 0\n%s", rc, stderr)
	}
	if !mentionsPath(stderr, expected) || !strings.Contains(stderr, "not a regular file") ||
		!strings.Contains(stderr, "claude costs use list price") {
		t.Fatalf("status must disclose the refused settings path and reason; stderr:\n%s", stderr)
	}
}

// TestUsageReportCarriesWorktreeWarnings pins the disclosure seam: a refused
// project settings file voids the Claude proof (list price) and must reach status
// as a warning through buildUsageForReportAt's slice. Dropping or corrupting
// that slice must fail here, not show up as an unexplained bill.
func TestUsageReportCarriesWorktreeWarnings(t *testing.T) {
	sandbox(t)
	dir, idx := claudeWorktreeDir(t)
	writeClaudeAccount(t, "stripe_subscription", "2020-01-01T00:00:00Z")
	settings := filepath.Join(dir, agent.ClaudeSettingsFile)
	if err := os.MkdirAll(settings, 0o700); err != nil {
		t.Fatalf("seed settings directory: %v", err)
	}
	parts := partitionSessions([]core.Worktree{{Path: dir}}, idx)
	u, warnings, err := buildUsageSessionsReport(dir, parts[fs.Canonical(dir)], testRates(t), loadSubscriptions(true), nowFunc(), nil)
	if err != nil {
		t.Fatalf("buildUsageForReport: %v", err)
	}
	if len(warnings) != 1 {
		t.Fatalf("warnings = %v, want the one settings refusal", warnings)
	}
	if w := warnings[0].Error(); !strings.Contains(w, settings) || !strings.Contains(w, "not a regular file") {
		t.Fatalf("warning = %q, want the settings path and the refusal reason", w)
	}
	if got := costPairCell(u.Cost()); got != "$0.10" {
		t.Fatalf("cost = %q, want the list price $0.10 (the proof must be voided)", got)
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
	env := sandbox(t)
	link := filepath.Join(env.ClaudeDir, ".config.json")
	if err := os.Symlink(".config.json", link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	// A legacy-file proof must not be claimed when the primary is unknowable.
	writeClaudeAccount(t, "stripe_subscription", "2025-01-01T00:00:00Z")
	subs := loadSubscriptions(true)
	if subs.claude {
		t.Fatal("an unstatable account file must not prove a subscription")
	}
	if subs.claudeErr == nil || !strings.Contains(subs.claudeErr.Error(), ".config.json") {
		t.Fatalf("claudeErr = %v, want the account stat failure", subs.claudeErr)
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
	env := sandbox(t)
	link := filepath.Join(env.ClaudeDir, ".config.json")
	if err := os.Symlink(filepath.Join(env.ClaudeDir, "missing-target"), link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	// A legacy-file proof must not be claimed when the primary is dangling.
	writeClaudeAccount(t, "stripe_subscription", "2025-01-01T00:00:00Z")
	subs := loadSubscriptions(true)
	if subs.claude {
		t.Fatal("a dangling primary account must not prove a subscription")
	}
	if subs.claudeErr == nil || !strings.Contains(subs.claudeErr.Error(), ".config.json") {
		t.Fatalf("claudeErr = %v, want the primary stat failure", subs.claudeErr)
	}
}
