#!/usr/bin/env bash
# Record one wtm demo scene with asciinema (real execution, real rendering),
# then render it to an animated GIF with agg.
set -euo pipefail

SCENE="${1:?scene: add|status|gc}"
DEMO_HOME="${DEMO_HOME:?set DEMO_HOME}"
WTM_BIN="${WTM_BIN:?set WTM_BIN}"

# Derive repo-relative paths so recordings can be regenerated on any machine.
DEMO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$DEMO_ROOT/../.." && pwd)"

# Capture the host's real identifiers before we override HOME, so the privacy
# guard below can forbid them in the recording.
REAL_HOME="${HOME:-}"

export HOME="$DEMO_HOME"
export PATH="$DEMO_HOME/stub-bin:$PATH"
export WTM_RATES="$DEMO_ROOT/rates.json"
export PI_CODING_AGENT_DIR="$DEMO_HOME/pi-agent"
export CLAUDE_CONFIG_DIR="$DEMO_HOME/.claude"

cd "$HOME/dev/app"
asciinema rec --window-size 160x36 --overwrite \
  -c "bash \"$DEMO_ROOT/scene-$SCENE.sh\"" \
  "$HOME/$SCENE.cast"

# Privacy guard: the published GIF must never show the host's real home or the
# author's repo checkout, and no other absolute POSIX path anchor (including
# macOS canonical /private/... forms). Screen content lives in the cast's
# event lines (from line 2 on); the header holds only the recording command.
# A leak here means refuse to render rather than publish it.
EVENTS="$HOME/$SCENE.cast"
for secret in "$REAL_HOME" "$REPO_ROOT"; do
  if [[ -n "$secret" ]] && tail -n +2 "$EVENTS" | rg -q --fixed-strings "$secret"; then
    echo "privacy guard: recording leaks '$secret'; refusing to render" >&2
    exit 1
  fi
done
if tail -n +2 "$EVENTS" | rg -q '(^|[[:space:]])/(Users|home|private|Volumes|tmp)/'; then
  echo "privacy guard: recording leaks an absolute path; refusing to render" >&2
  exit 1
fi

# Render every event as recorded: agg emits one frame per screen state, so any
# rewriting that flattens the cast's timeline (one giant "o" event) freezes the
# GIF into a single frame. A dark theme is required: huh paints option text
# with ANSI 252 (near white), which is invisible on a light background.
# Speed 1.0 and idle-time-limit 2 keep every distinct frame without merging.
agg --font-size 14 --speed 1.0 --idle-time-limit 2 --theme dracula \
  "$HOME/$SCENE.cast" "$REPO_ROOT/assets/demo/$SCENE.gif"
echo "wrote assets/demo/$SCENE.gif"
