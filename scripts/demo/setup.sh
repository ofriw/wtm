#!/usr/bin/env bash
# Build the wtm demo fixture: a throwaway sandbox that exercises the real
# binary without touching user state or real credentials.
#
# Layout (paths render as ~/... in recordings):
#   $DEMO_HOME/dev/app            repo to work in
#   $DEMO_HOME/.wtm              wtm state
#   $DEMO_HOME/.claude/projects  Claude session transcripts (cost source)
#   $DEMO_HOME/pi-agent/sessions Pi session transcripts
#
# NOTE: this only primes the pristine base repo. The recordings then mutate the
# fixture in order (add -> seed usage/abandoned -> status -> gc).
set -euo pipefail

DEMO_HOME="${DEMO_HOME:?set DEMO_HOME}"
SEED_DATE='2026-12-01T09:00:00+02:00'
OLD_STAMP=202001010000   # 2020-01-01 — past 90d cutoff => UNUSED

rm -rf "$DEMO_HOME"
mkdir -p "$DEMO_HOME"

# --- offline chunkhound stub -------------------------------------------------
# wtm runs `chunkhound index <root>`; a stub that materializes a db satisfies
# the integration without network or embeddings.
STUB_BIN="$DEMO_HOME/stub-bin"
mkdir -p "$STUB_BIN"
cat >"$STUB_BIN/chunkhound" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
cmd=${1:-}; root=${2:-}
if [[ $cmd == index ]]; then
  mkdir -p "$root/.chunkhound/db"
  : >"$root/.chunkhound/db/chunks.db"
  printf '{"indexed_root_path":"%s"}\n' "$root" >"$root/.chunkhound/db/chunks.db.root.json"
  exit 0
fi
exit 1
STUB
chmod +x "$STUB_BIN/chunkhound"

# --- seed repo ---------------------------------------------------------------
export HOME="$DEMO_HOME"
repo="$HOME/dev/app"
mkdir -p "$HOME/dev"
git init -q -b main "$repo"
git -C "$repo" config user.name wtm
git -C "$repo" config user.email wtm@example.com
echo 'hello' >"$repo/README.md"
git -C "$repo" add README.md
GIT_AUTHOR_DATE="$SEED_DATE" GIT_COMMITTER_DATE="$SEED_DATE" \
  git -C "$repo" commit -q -m seed
