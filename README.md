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
state change in git and pushes the store to GitHub in batches. It is the
public CLI and engine; the task data lives in whatever store you point it at
(for Argon OSS that is the private [`hq`](https://github.com/argon-oss/hq)
repository, cloned to `~/.local/share/argon/hq` by default).

> **Status: placeholder.** The repositories and the data contract exist; the
> CLI has not been implemented yet. This README freezes the intent and the
> contract so the first implementation slice has a target.

## Design constraints

- **Zero dependencies, ESM, Node ≥ 22.** Git and the filesystem are the only
  infrastructure. No database, no daemon, no network call except `git push`
  and `git pull`.
- **Store is data.** Tasks are YAML files in a git repository. `garnet`
  validates and mutates them; a human can read the store without the tool.
- **Claims are locks.** A claimed task cannot be taken by a second worker;
  leases expire and `reclaim` returns abandoned work to the queue.
- **One writer per clone.** Mutations take an exclusive lock file, then
  commit. History is append-only and carries `Task:`, `Agent:` and `State:`
  trailers.
- **Batch sync.** Every mutation is a local commit; the clone is pushed when
  it is ahead by N commits (default 5) or on `garnet sync`. Never force-push.
- **Routing is data.** A policy file maps task shape (area, size, tags,
  priority) to an agent, model and budget. The engine knows nothing about
  any particular project.
- **Gates prove done.** Each project declares commands (typecheck, lint,
  test, build); the runner executes them in the task's worktree and records
  the result.
- **Apache-2.0.**

## Planned CLI

```
garnet add "title" --project glyph --area glyph/input --size M
garnet list [--state ready] [--project glyph] [--json]
garnet next --project glyph [--agent deepseek]
garnet claim <id> --agent deepseek        # atomic: ready -> claimed, lease set
garnet renew <id> --agent deepseek
garnet release <id> --agent deepseek      # claim cleared, back to ready
garnet reclaim <id>                       # only after lease expiry
garnet block <id> "reason" --agent deepseek
garnet unblock <id>
garnet review <id> --agent deepseek       # claimed -> review
garnet done <id> --agent muse             # review -> done
garnet gate <id>                          # run projects/<name>.yaml gates in the worktree
garnet worktree <id>                      # create branch + worktree for the task
garnet log [<id>]                         # git log of the store, filtered by task
garnet sync [--sync-every 5]              # pull --rebase, then push if ahead
```

`--store <path>` or `GARNET_STORE` selects the task store; the default is
`~/.local/share/argon/hq`.

## Layout (intended)

```
bin/garnet.mjs          entry point
src/store/              read, validate, lock, commit, sync a store clone
src/tasks/              task model and state machine
src/routing/            policy loading and rule matching
src/workspace/          branches and worktrees per task
src/gates/              run project gate commands
src/cli/                argument parsing and commands
test/                   node:test against temporary git stores
```

The store format and state machine are specified in the `hq` repository's
`README.md` and `SCHEMA.md`.

## Relationship to `nephrite`

`nephrite` is the planned agent CLI (an interactive coding agent built on
`glyph`). `garnet` is the router that decides which agent and model gets
which task and whether the result is done. They are separate tools that can
be used independently; `garnet` treats an agent as an external executable
with a `run(task, worktree)` contract.

## License

Apache-2.0 — see [LICENSE](./LICENSE).
