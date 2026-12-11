#!/usr/bin/env bash
# Seed the post-add fixture state for the status/gc scenes (not recorded):
# a cost-bearing Claude session on the added worktree, and an abandoned worktree.
set -euo pipefail

DEMO_HOME="${DEMO_HOME:?set DEMO_HOME}"
PRICE_DATE='2026-12-10T09:00:00+02:00'
OLD_STAMP=202001010000   # 2020-01-01 — past 90d cutoff => UNUSED
export HOME="$DEMO_HOME"

repo="$HOME/dev/app"
usage_wt="$HOME/dev/app-feature-billing-fix"

# cost-bearing claude session on the added worktree
project_dir="$HOME/.claude/projects/$(printf '%s' "$usage_wt" | sed 's/[^[:alnum:]]/-/g')"
mkdir -p "$project_dir"
{
  printf '{"type":"queue-operation","operation":"dequeue","cwd":null}\n'
  printf '{"type":"user","cwd":"%s","message":{"role":"user","content":"seed"}}\n' "$usage_wt"
  printf '{"type":"assistant","timestamp":"%s","requestId":"r1","message":{"id":"m1","model":"claude-sonnet-5-5","usage":{"input_tokens":100000,"output_tokens":60000,"cache_read_input_tokens":0,"cache_creation_input_tokens":10000,"cache_creation":{"ephemeral_5m_input_tokens":10000,"ephemeral_1h_input_tokens":0},"service_tier":"standard"}}}
' "$PRICE_DATE"
} >"$project_dir/claude-usage.jsonl"

# cost-bearing pi sessions on the added worktree: two providers, mirroring real
# world usage (openai-codex/gpt-6.1-sol, deepseek/deepseek-v4.1-flash)
pi_sessions="$HOME/pi-agent/sessions/pi-usage"
mkdir -p "$pi_sessions"
{
  printf '{"id":"pi-usage","cwd":"%s"}\n' "$usage_wt"
  printf '{"type":"message","timestamp":"2026-12-10T09:00:05Z","message":{"role":"assistant","provider":"openai-codex","model":"gpt-6.1-sol","usage":{"input":34000,"output":12000,"cacheRead":5000,"cacheWrite":0,"cost":{"total":1.2}}}}\n'
  printf '{"type":"message","timestamp":"2026-12-10T09:01:10Z","message":{"role":"assistant","provider":"deepseek","model":"deepseek-v4.1-flash","usage":{"input":42000,"output":18000,"cacheRead":8000,"cacheWrite":0,"cost":{"total":0.45}}}}\n'
} >"$pi_sessions/pi-usage.jsonl"

# Abandoned worktrees with a session to purge — each branch carries an old
# commit so it reads UNUSED under the 90d TTL. A committed vendor tree makes
# the gc scan slow enough that the progress bar visibly fills.
seed_abandoned() {
  local name="$1" branch="$2"
  local wt="$HOME/dev/$name"
  local project="$HOME/.claude/projects/$(printf '%s' "$wt" | sed 's/[^[:alnum:]]/-/g')"
  mkdir -p "$project"
  printf '{"type":"queue-operation","operation":"dequeue","cwd":null}\n' >"$project/gc-usage.jsonl"
  printf '{"type":"user","cwd":"%s","message":{"role":"user","content":"seed"}}\n' "$wt" >>"$project/gc-usage.jsonl"
  touch -t "$OLD_STAMP" "$project/gc-usage.jsonl"
  git -C "$repo" worktree add -q -b "$branch" "$wt" main
  mkdir -p "$wt/vendor"
  for i in $(seq 1 2000); do echo x >"$wt/vendor/f$i.txt"; done
  git -C "$wt" add -A
  GIT_AUTHOR_DATE='2020-01-01T00:00:00+00:00' GIT_COMMITTER_DATE='2020-01-01T00:00:00+00:00' \
    git -C "$wt" commit -q -m spike
  find "$wt" -mindepth 1 -exec touch -t "$OLD_STAMP" {} +
  touch -t "$OLD_STAMP" "$wt/.git"
  # the private git dir (index, logs, refs) is created fresh by worktree add and
  # reads as activity; backdate it too, like the test harness does
  local private_git
  private_git=$(git -C "$wt" rev-parse --absolute-git-dir)
  find "$private_git" -mindepth 1 -exec touch -t "$OLD_STAMP" {} +
}

seed_abandoned old-spike spike-search
seed_abandoned spike-crawler spike-crawler
seed_abandoned spike-dashboard spike-dashboard
seed_abandoned spike-metrics spike-metrics
