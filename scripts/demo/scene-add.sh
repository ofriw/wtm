#!/usr/bin/env bash
# Scene: add — create a new worktree, ready to work in.
set -euo pipefail

printf '$ cd ~/dev/app\n'
cd "$HOME/dev/app"

printf '$ wtm add feature/billing-fix\n'
"$WTM_BIN" add feature/billing-fix

sleep 2
printf '\n$ wtm\n'
"$WTM_BIN" status
