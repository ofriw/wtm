#!/usr/bin/env bash
# Scene: gc — the full interactive flow: discovery scan, the MultiSelect
# picker (space toggles a subset, enter accepts), safe confirmation prompt,
# and only after consent, removal + prune + session purge. Both dialogs are
# real TUIs (huh), so expect drives them.
set -euo pipefail

printf '$ cd ~/dev/app\n'
cd "$HOME/dev/app"

printf '$ wtm gc\n'
expect <<'EXP'
set timeout 30
# pump drains the child's output while waiting. A bare `sleep` stops expect's
# read loop, so every frame produced during the wait reaches the recorder as one
# burst afterwards and the cast loses the per-keystroke animation.
proc pump {sec} {
  set timeout $sec
  expect { timeout {} }
  set timeout 30
}
log_user 0
spawn $env(WTM_BIN) gc
log_user 1
expect {
  "Select worktrees to remove" {}
  timeout { puts stderr "picker did not appear"; exit 1 }
}
pump 1
send " "
pump 1
send "\033\[B"
pump 1
send " "
pump 1
send "\r"
expect {
  "worktree(s)" {}
  timeout { puts stderr "confirm did not appear"; exit 1 }
}
pump 1
send "y"
pump 1
send "\r"
expect eof
EXP
