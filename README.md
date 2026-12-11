# wtm

**A Git worktree manager for AI-native software factories.** One worktree per job, task, or PR — `wtm` makes each checkout ready to work in, prices what it hosts, and reclaims it (and its conversation history) when it is done.

[![ci](https://github.com/ofriw/wtm/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/ofriw/wtm/actions/workflows/ci.yml)
![Go](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go)
![License](https://img.shields.io/badge/license-Unlicense-blue)

## The problem

Working in an AIsoftware factory means one worktree per job. Each new checkout needs setup before anyone can work in it: ChunkHound indexed, Pi or Claude Code wired up. When the job is done you want to know what it cost to build. And abandoned worktrees pile up — along with the conversation history the harness kept for each one, which nobody bothers to clean up.

`wtm` is the butler and accountant for that factory floor:

- **`add`** makes a worktree ready in one command — harness wired, index seeded.
- **`status`** prices every worktree: age, active time, and model spend.
- **`gc`** reclaims abandoned worktrees and purges their harness sessions.

It is harness-agnostic (Pi, Claude Code, ChunkHound, plain MCP) and non-destructive by default: every destructive step is disclosed first and needs explicit confirmation.

## See it in action

**Setup — one command makes a new worktree ready to work in:**

![wtm add](assets/demo/add.gif)

**Accounting — `status` prices every worktree: age, active time, model spend:**

![wtm status](assets/demo/status.gif)

**Cleanup — `gc` reclaims abandoned worktrees and purges their sessions:**

![wtm gc](assets/demo/gc.gif)

## Commands

| Command | What it does |
|---|---|
| `add` | Create a worktree, ready to work in — a new branch for a new name, a new checkout of an existing branch. `--temp`/`--ttl` create a disposable checkout. |
| `status` | See every worktree: active or unused, age, active time, cost, integrations. |
| `delete` | Reclaim a single worktree by branch — even an active one. |
| `gc` | Reclaim the unused ones, and nothing else. Sessions are purged too. |
| `promote` | Make a temporary worktree permanent. |
| `config` | One setting: `unusedTTL`, the active/unused boundary. |

**Existing branches.** If the branch already exists, `add` checks it out in a new worktree instead of creating a new branch. A branch can have only one checkout; if it's already checked out, `add` refuses.

Run **`wtm --help`** for the authoritative usage, flags, and exit codes, and **`wtm <command> -h`** for a command's own options. The built-in help is the single source of truth for the CLI surface.

## Temporary worktrees

Short-lived checkouts for code reviews, exploration, and experiments:

```sh
wtm add <branch> --temp [--ttl 30m]
```

This creates a `tmp/<name>` branch with an idle window (default 1h). Only `wtm gc` collects expired temps; `wtm promote` makes one permanent. The full lifecycle, collection rules, and safety guarantees are in [temp-worktrees.md](temp-worktrees.md).

## Install

Requires **git** and **Go 1.26+**. ChunkHound is optional — without it, `add` seeds the worktree and skips indexing.

```sh
git clone https://github.com/ofriw/wtm
cd wtm
go build -o wtm .
```

Put `wtm` on your `PATH`. It works from any repo; `--root` targets one explicitly.

## License

[Unlicense](LICENSE) — public domain.
