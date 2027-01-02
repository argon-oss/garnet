<div align="center">
  <img src="https://cdn.jsdelivr.net/gh/argon-oss/argon-cdn@v2/avatar/avatar-dark.png" width="88" height="88" alt="Argon OSS">
  <h1>garnet</h1>
  <p><strong>Agent workflow router for software projects.</strong></p>
  <p>
    <a href="https://github.com/argon-oss/hq">Task store format</a> ·
    <a href="https://github.com/argon-oss/glyph">glyph</a> ·
    <a href="https://argon-oss.github.io/">Argon OSS</a>
  </p>
</div>

---

`garnet` routes work to AI agents and keeps the queue honest: it hands out a
task, locks it while an agent works, runs the project's gates, records every
state change in git and pushes the store to GitHub in batches. It is a single
statically linked Go binary that shells out to `git`; the task data lives in
whatever store you point it at (for Argon OSS that is the private
[`hq`](https://github.com/argon-oss/hq) repository, cloned to
`~/.local/share/argon/hq` by default).

> **Status: MVP.** The task lifecycle, queue, routing, log, doctor and sync
> commands below are implemented in Go (standard library only). `gate` and
> `worktree` are reserved for the next slice; see "Not in this release".

## Build

```
go build ./cmd/garnet
```

## Usage

```
# store selection: --store <path> (before or after the command), else
# $GARNET_STORE, else ~/.local/share/argon/hq
garnet --store /path/to/hq list --state ready
garnet add "Wire event handler props" --project glyph --area glyph/input \
  --agent deepseek --priority P1 --size M --tag input --tag dom \
  --depends 1,2 --context "Why and constraints." --accept "typecheck green"
garnet list [--kind task|idea] [--state S] [--project P] [--agent A] [--json]
garnet list --kind idea
garnet show 2 [--json]                  # task 2 or idea 2, whichever exists
garnet next --project glyph [--agent deepseek] [--json]
garnet claim 2 --agent deepseek [--lease 60m] [--force] [--json]
garnet renew 2 --agent deepseek [--lease 60m]
garnet release 2 --agent deepseek        # owner; or --agent human --force
garnet reclaim 2 [--agent human]         # only after the lease expired
garnet block 2 --agent deepseek "waiting on upstream parser"
garnet unblock 2 --agent deepseek
garnet review 2 --agent deepseek [--branch B] [--worktree W]
garnet done 2 --agent muse
garnet cancel 2 --reason "superseded by 5"   # task or idea
garnet ready 5 --area glyph/input --agent deepseek --size M \
  --priority P1 --accept "tests green"
garnet log [2] [--json]
garnet doctor [--fix-lock | --init-gitconfig]
garnet sync [--sync-every 5] [--force] [--dry-run] [--agent A]
```

`add` creates `tasks/NNNN-slug.json` in state `inbox` (id = max id + 1, at
most 9999; ids are 4 digits and are never reused) and commits
`task N: add "<title>"`. Dependencies given with `--depends` must be existing
tasks (not ideas), cannot be the task itself and cannot form a cycle; `ready`
re-checks the task's dependencies. Required string flags and `--accept` items
are trimmed; blank values are usage errors and duplicate acceptance items are
dropped. The store has one id namespace per repository: `tasks/` and `ideas/`
share it, so `NextID` (and `add`) skips ids used by ideas and an id never
collides across the two directories.

Ideas are documents in `ideas/NNNN-slug.json` with `kind: "idea"`. `show`,
`cancel`, `log` and `list` cover both directories, and `list` takes
`--kind task|idea` (without it both kinds are listed; ideas have empty
PRI/SIZE/AREA/AGENT columns). `cancel <idea-id> --reason R` closes an inbox
idea as `cancelled` in place: the file stays in `ideas/`, the commit keeps the
`task N:` subject prefix and `Task:`/`Agent:`/`State:`/`Reason:` trailers.
The lifecycle commands that move work (`claim`, `renew`, `release`, `reclaim`,
`block`, `unblock`, `review`, `done`, `ready`, `next`) refuse ideas with
`wrong_state`; a dependency must be a task in `tasks/`, and naming an idea is
`invalid_task`. Lookup is strict about location: a file is a document by its
`kind`, an idea under `tasks/` or a task under `ideas/` is `invalid_task`, and
the same id in both directories is `invalid_task` naming both files. Idea
promotion into a task is not done by the CLI. `claim` warns on stderr when `--agent`
differs from the routed agent (`--force` silences it) and is idempotent for the
same agent while the lease is unexpired (`alreadyClaimed: true`, no commit).
`next` orders ready tasks by priority (P0 first), then created, then id,
skips tasks with unfinished `dependsOn`, and reports unrouted tasks (no rule
and no explicit agent) on stderr. `routing.json` also accepts `priorityAny`
in `when`, matching the live store.

With `--json` every command prints `{"ok":true,...}` on stdout; refusals print
`{"ok":false,"code":"...","error":"..."}` and exit 1 (`wrong_state`,
`lease_held`, `not_owner`, `lease_active`, `not_found`, `invalid_task`,
`depends_unmet`, `store_locked`, `store_dirty`, `sync_conflict`, `git_failed`,
...). Usage errors exit 2 with code `usage`.

## Design constraints

- **Go, standard library only.** One binary, no runtime to install, no
  external modules in `go.mod`. JSON, flags, time, process execution and
  filesystem access all come from the standard library; `git` is invoked as
  a subprocess for history, locking and sync.
- **JSON store.** Tasks are JSON documents in a git repository. The format
  is strict: unknown fields are rejected on read (`DisallowUnknownFields`),
  so a typo fails at `claim` time instead of surfacing later. A human can
  still read the store without the tool.
- **Claims are locks.** A claimed task cannot be taken by a second worker;
  leases expire and `reclaim` returns abandoned work to the queue.
- **One writer per clone.** Mutations take an exclusive lock file, then
  commit. History is append-only and carries `Task:`, `Agent:` and `State:`
  trailers.
- **Batch sync.** Every mutation is a local commit; the clone is pushed when
  it is ahead by N commits (default 5) or on `garnet sync`. Never force-push.
- **Git identity.** When `GARNET_GITCONFIG` is set, every `git` subprocess
  runs with `GIT_CONFIG_GLOBAL=<path>` and `GIT_CONFIG_NOSYSTEM=1`, so store
  commits use that file's identity (e.g. the Argon bot, signing off) instead
  of the caller's personal `~/.gitconfig`; a set-but-missing path fails with
  `git_failed`. Unset, behavior is plain `git`. `garnet doctor` reports the
  effective `user.name`/`user.email` and whether signing would run;
  `garnet doctor --init-gitconfig` writes the default bot config to
  `$GARNET_GITCONFIG` (else `~/.local/share/argon/gitconfig`) only when the
  file does not exist, and refuses to overwrite.
- **Routing is data.** A policy file maps task shape (area, size, tags,
  priority) to an agent, model and budget. The engine knows nothing about
  any particular project.
- **Gates prove done.** Each project declares commands (typecheck, lint,
  test, build); the runner executes them in the task's worktree and records
  the result.
- **Apache-2.0.**

## Not in this release

`gate` and `worktree` are reserved command names that exit 2 with a usage
error, there is no `garnet mcp` server yet, and idea promotion from `ideas/`
into tasks is not performed by the CLI (ideas can be listed, shown, cancelled
and used in dependency checks only). Tasks carry no worktree or
gate execution; `log`, `doctor`, `sync` and the full task lifecycle above are
implemented along with the `GARNET_GITCONFIG` isolation described under
Design constraints.

## Layout

```
cmd/garnet/main.go      entry point: global flag scan and service run
internal/tasks/         task model, strict JSON codec, validation, state machine
internal/store/         open, read, lock, mutate/commit, log, sync, doctor helpers
internal/routing/       routing.json loading, validation and rule matching
internal/cli/           flag parsing, command implementations, help and rendering
go.mod                  module github.com/argon-oss/garnet, zero requires
```

The project site pages live in [`argon-oss/argon-oss.github.io`](https://github.com/argon-oss/argon-oss.github.io) under `garnet/` and load the shared stylesheet and favicon set pinned to `argon-cdn@v3`; the single guard in that repository (`sh scripts/check-site.sh`) enforces that invariant across all 9 pages.

Tests live next to the code as `*_test.go`; there is no `testdata/`
directory. Tests are `go test ./...` against temporary git repositories created
under `t.TempDir()`. The store format and state machine are specified in the `hq`
repository's `README.md` and `SCHEMA.md`.

## Relationship to `nephrite`

`nephrite` is the planned agent CLI (an interactive coding agent built on
`glyph`). `garnet` is the router that decides which agent and model gets
which task and whether the result is done. They are separate tools that can
be used independently; `garnet` treats an agent as an external executable
with a `run(task, worktree)` contract.

## License

Apache-2.0 — see [LICENSE](./LICENSE).
