# Development

## Setup

Run `task init` once after you clone. It installs the tools pinned in
`mise.toml`, installs the js dependencies in `web/`, and makes `.hooks/` the git
hooks directory.

## Tasks

- `task init`: install tools, js dependencies and the git hooks.
- `task dev`: run the server with live reload and the watchers for CSS, js and
  SQL. The app is on `6930`, the worlds on `6932`, and the live reload proxy on
  `6931`. Open the proxy to reload the page after each change.
- `task dev.mock-llm`: run the fake model on `6701`. Leave it running in its own
  terminal.
- `task check`: regenerate templ and sqlc code, then run the Go build,
  golangci-lint, templ format check, prettier, eslint, the TypeScript check and
  a bundle build.
- `task fix`: auto-fix formatting and lint in Go and in `web/`.
- `task build.go`: write `bin/app` with the assets and migrations embedded.
- `task e2e.install`: install the e2e runner's node dependencies and Chromium,
  once. `task e2e` runs the two-browser gate against a fresh local world, or a
  copied one with `E2E_WORLD_DB` and a returning visitor. `E2E_KEEP=1` keeps
  the local servers running after the gate. See
  [admin.md](admin.md#testing-a-rewrite-with-task-e2e).
- `task db.migrate.up` (also `task db.migrate`): run the goose migrations on
  the registry (`REGISTRY_PATH`, default `./data/registry.db`). World files
  migrate when they open.
- `task db.migrate.down`: roll the registry back to the auth migration
  (currently drops the data migration) while keeping accounts and sessions.
  World files stay; stop the app first.
- `task gen.templ` and `task gen.db`: regenerate code after you change a templ
  file or a SQL query.
- `task build.docker` and `task build.docker.run`: build the Docker image, or
  build it and run it. See [docker.md](docker.md).

## Logs

The server writes one JSON object per line to stdout, using `slog`'s JSON
handler. `task dev` pipes everything through `hl -P` (no pager), so you read
formatted logs without typing the pipe. `hl`, pinned in `mise.toml`, must be on
your PATH. Without it, `task dev` prints the raw JSON.

To read a built binary, pipe it yourself. The `2>&1` sends build errors and
stderr through the pipe too:

    ./bin/app 2>&1 | hl

`hl -l warn` shows only warnings and errors. `hl --help` lists the other flags.

### Changeset logs

- Each changeset round logs `Changeset round finished` with its time, time to
  the first token, prompt, cached and completion tokens, the size of the reply
  and the reasoning, its `finish_reason`, the tools it called, how many were
  rejected, one clipped `outcome` line per call, and the `done_deferred` reason
  when a done was pushed back. The same stats are stored on each assistant
  message in `turns.messages`.
- `Changeset finished` sums the changeset: rounds, the done round, whether done
  was called at all, a done-only last round, rejections, truncated rounds, the
  cached ratio, the summary, notes, log and page sizes in runes, compaction
  time, and for posts the queue wait and the time from post to version.
- A changeset that runs out of rounds without done logs
  `Changeset ended without done` with the round budget, the reason and the
  last round's outcomes. The reason names what actually stopped the loop: a
  round with no tool call or the round budget. A provider failure, a stream
  that never returns a choice, a truncated prose reply, or a cut-off tool call
  with no repair round left ends as a failed turn with its error stored on the
  turn instead.

## Tests

`go test ./...` runs the Go tests. They use `lib/mockllm` in place of a real
model, so they need no key and no network. Tests create a temporary registry and
temporary world files, so they never touch `data/`. Run them before you push.
There is no `task test` target.

### Model prompts and examples

`lib/webmaster/prompt.go` holds the stable system prompt contract,
`tool_schema.go` the tool descriptions, and `user_prompt.go` the per-turn
prompt builders. Tool descriptions explain arguments; the system prompt
explains when to use them. Detailed how-tos live in the fifteen skills under
`lib/webmaster/skills/`, and the code they name is the served modules and
runtime under `web/assets/bd/` and `lib/webmaster`. `summarize.go` holds the
compaction prompt. How the prompt is ordered and why is in
[model-loop.md](model-loop.md#the-prompt).

Keep the opening acknowledgment and skill loads ahead of implementation
planning. Keep contextual hints after the new posts so they do not shift the
cached history prefix. Tell the model to import the helper a skill names, and
leave a page's older pasted helper alone unless the edit is about it.

The journal runtime runs in Node or Bun from Go tests. A built-in module is
imported by its test through `jsrun.RunModule`, so the test exercises the same
file the page loads. Change the behavior test with the code, then run
`task check.go` and `go test ./...`. Do not test whether prompt prose contains
a particular phrase.

## Git hook

`task init` links `.hooks/` as git's hooks directory. The `pre-push` hook runs
`task check`, and a failing check stops the push. The hook does not run
`go test ./...`.

## Mock model

`task dev.mock-llm` answers with canned replies on `localhost:6701`, model id
`mock-model`. Keywords in the prompt pick the reply:

- `matrix`, `pink` or `cute`, `brutalist` or `concrete`, and `chaos`,
  `sabotage` or `prank`: themes. The last group writes a script that sabotages
  the page.
- `mocknoop`: leaves the site alone.
- `mockfail`: answers with HTTP 500.
- `mockedit`, `mockpatch`, `mockbadedit`: `mockedit` appends one CSS rule,
  `mockpatch` replaces the default theme's accent, and `mockbadedit` sends an
  edit that misses, so the `done` next to it is deferred. Each sends the edit
  and `done` in one response.
- `mockprose`: replies in words with no tool call.
- `mockgame`: ships a small game script.
- `mockskill`: loads the controls skill in its first round.
- `mockwallet`: declares two visitor counters and a recipe, and ships a purse
  page that earns, trades and lists the top holders.
- `mockreply`: keeps the page and posts a reply in the room.
- `mocksay`: says a line first, then appends a CSS rule and replies again.

A streamed request gets the same reply cut into small chunks with a short line
of reasoning first (`mockllm.Streamed`; test fakes that write a whole
completion wrap themselves in it). The mock takes a `-delay` flag (default
`15ms`) that pauses before each streamed chunk, so a turn is slow enough to
watch; tests use no pause. Run it with
`go run ./cmd/mockllm -addr localhost:6701 -delay 0` to skip the pause.

The mock reports rough usage, four request bytes per prompt token with the
system message counted as cached, so the admin charts have numbers.

## Layout

The file map lives in one place: the code map in
[architecture.md](architecture.md#code-map), with a
[where to find](architecture.md#where-to-find) table for the common
questions. The top level:

- `cmd/serve`: the server and its HTTP handlers. `cmd/mockllm`: the fake model.
- `lib/`: the registry, the world files, the model loop and play page
  (`webmaster`), and small libraries.
- `db/`: one folder per database, migrations and sqlc output.
- `web/`: templ pages, TypeScript components, the built-in page modules in
  `web/assets/bd`, tailwind input, vendored scripts and the built `static/`.
- `docs/`, `scripts/`, `.hooks/`. `bin/` holds built binaries and is ignored.
- `files_embed.go` and `files_noembed.go`: `go:embed` for `web/static` and the
  migrations; the `noembed` tag, which `dev-run.sh` uses, reads them from disk.
