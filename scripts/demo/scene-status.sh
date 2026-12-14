#!/usr/bin/env bash
# Scene: status — the accountant view: age, active time, and model spend.
# Run from the feature worktree so its cost breakdown is the current detail.
set -euo pipefail

printf '$ cd ~/dev/app-feature-billing-fix\n'
cd "$HOME/dev/app-feature-billing-fix"

printf '$ wtm status --progress always\n'
"$WTM_BIN" status --progress always

printf '\n$ wtm status --wide --progress always\n'
"$WTM_BIN" status --wide --progress always
