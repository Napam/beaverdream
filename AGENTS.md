# Working on beaverdream

beaverdream is a world builder whose webmaster rewrites the page as people post.
Go + templ + chi + sqlite (sqlc, goose), with a small TS frontend. It is a toy:
prefer simple, readable code over production hardening.

How the app works lives in `docs/`. Start at
[docs/architecture.md](docs/architecture.md) (code map and "where to find"),
then [model-loop.md](docs/model-loop.md), [play-page.md](docs/play-page.md)
and [auth.md](docs/auth.md). Read the doc for the part you change, and update
it in the same change when behavior moves.

## Ground rules

- Use `tmp/` for scratch files and test output. It is gitignored.
- Read `Taskfile.yml` before running commands; it is the source of truth.
- After changes run the matching check:
  - go code: `task check.go`
  - web code: `task check.web`
  - both: `task check`
  - auto-fix: `task fix` (or `task fix.go` / `task fix.web`)
- `go test ./...` must pass. Tests use `lib/mockllm`, never a real model.
- Test behavior, not wording. Never assert that a skill body, the system
  prompt or a hint contains a phrase, a header or a name: prose changes all
  the time, and such a test only proves the text was typed. Run the code
  instead: skill cores in node, prompt builders on real data (the room log,
  the journal lines, section offsets), and the system prompt staying one
  stable string.

## Migrations

Production is live. The world and registry migration sets are separate and
both frozen: never edit an applied migration. Every schema change is a new
numbered migration in the matching set, with a `Down` section. A migration
that adds a table or column also backfills what existing rows need, and ships
with a test that builds the old schema, adds rows and upgrades it.

## Design values

- The model owns the page. Enforce only what keeps the site working; do not
  add sandboxes, regions or layout rules. Sabotage and a broken form are valid
  outcomes.
- Render on the server: templ + Datastar, with HTML or signals over SSE.
  Client JavaScript is the exception. Before writing a script, ask whether the
  server can render it and an attribute can trigger it.
- Code-owned pages (app, lobby, both admins) follow
  [the Tao of Datastar](https://data-star.dev/guide/the_tao_of_datastar).
  World pages are the model's and do things their own way.
  - State lives on the server. Signals only hold user interaction (a toggle,
    an open menu) and form input on its way to the server.
  - The server drives the page by patching elements or signals over SSE. Send
    a large chunk and let morph keep what did not change.
  - Every page works as plain server-rendered HTML first: links and GET forms
    navigate, POST forms redirect. Datastar goes on top. Leave browser history
    to the browser.
  - No optimistic updates. Show a loading indicator and let the server confirm.
  - Semantic HTML that works with a keyboard and a screen reader.

## Commits

Short, lowercase, imperative subject lines. `plans/` stays out of commits.
