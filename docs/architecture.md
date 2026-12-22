# Architecture

How the code is laid out, where each concern lives, and how the two kinds of
SQLite file are stored and managed. The rules for the model loop are in
[model-loop.md](model-loop.md), the play page in [play-page.md](play-page.md),
and accounts and sessions in [auth.md](auth.md).

GET requests never call the model. Only a post or an admin instruction changes
the site.

## Storage

- The registry is one SQLite file (`REGISTRY_PATH`): identities, logins,
  sessions, invites, roles, daily usage and the `worlds` table. Each world is
  its own SQLite file under `WORLDS_DIR`, named by the world's immutable random
  id, never its slug. No foreign key crosses the two files, so a world read
  handles an identity that is disabled or missing and shows a fallback name.
- `turns` is the room: one ordered row for every post, every changeset
  (`kind = 'changeset'`) and every server event (heal, undo, restore,
  publish). `id` is the conversation order. The `posts` view exposes
  `kind = 'post'` and `kind = 'reply'` (the webmaster's answers) with their
  `kind`; the page reads posts through it, so other model text (said, notes,
  changes) cannot reach the page by accident.
- `site_versions` is the render, append-only; the current site is `MAX(id)`
  and `turn_id` names the turn that produced it.
- `room_summaries` holds the compacted history: the newest row is one message
  standing in for everything through `through_turn_id`.
- `shared_state` holds the model-declared shared values, and its schema
  travels on the version row. `state_holdings` holds what each identity owns
  of a visitor counter, and `state_ops` logs every successful visitor op for a
  day.
- `turn_triggers` names the posts each changeset was started to answer.
- `journal` holds the model-declared append-only feeds, and their schema
  travels there too.

### SQLite rules

- Open the registry and every world file with `_txlock=immediate`, or start
  each write transaction with a write. A deferred read-then-write can fail
  `SQLITE_BUSY_SNAPSHOT` without waiting; on one world that showed up as failed
  state ops and a 429 wall on an idle page.
- Times are text in the existing format (`strftime('%Y-%m-%dT%H:%M:%fZ')`).
- Ids are 128-bit random hex generated in Go; the registry has no
  autoincrement ids. World `turns.id` keeps its sequence because it is the
  conversation order.

### Migrations

World migrations and registry migrations are separate sets in separate
folders (`db/world/migrations`, `db/registry/migrations`, tests in `db/`),
because the registry and each world are separate SQLite files. Both sets are
frozen; see the migration rule in `AGENTS.md`.

World set:

- `000001_init.sql`: the whole first schema, including the seed page.
- `000002_turn_triggers.sql`: the posts each changeset answered, backfilled
  from the old id-range rule, with retries copying the turn they retried.
- `000003_version_stats.sql`: what visitors did on each version, for the play
  report.
- `000004_holding_settled.sql`: `state_holdings.settled_at`, backfilled to the
  migration time so nobody is paid for the past.
- `000005_turn_alert_source.sql`: the reporter and page stamp on alerts, and
  the changeset origin used to identify repairs.
- `000006_journal_item.sql`: `journal.item`, empty on every row that is not in
  an items key, unique per key otherwise.

Registry set:

- `000001_auth.sql`: identities, logins, sessions, roles.
- `000002_data.sql`: invites, worlds, handoffs, usage.
- `000003_password_resets.sql`.
- `000004_settings.sql`: the world creation policy.
- `000005_world_health.sql`.
- `000006_invite_codes.sql`: `invites.code`, so the admin list shows each open
  invite's link. Older invites keep an empty code and show no link.
- `000007_world_lobby.sql`: `world_upvotes` (one vote per account per world)
  and `world_post_stats` (the lobby's cached post count and last post time).
  It adds no stats rows: posts live in the world files, so the app recounts
  every ready world from its file at startup.

`task db.migrate.down` rolls the registry back to the auth migration, keeping
accounts and sessions; `task db.migrate.up` applies the data again. Rolling
back the data migration never touches world files. The registry is never reset
wholesale: no full reset drops the auth tables.

## World lifecycle

- A world is created in three steps: insert the registry row with
  `status = 'creating'`, create `<WORLDS_DIR>/<id>.db` and run its migrations,
  then set `status = 'ready'`. On start, finish or remove rows still
  `creating` or `deleting` together with their files.
- A delete sets `status = 'deleting'`, refuses new turns and plays, drains the
  world's worker and closes its streams, closes the database, removes the file
  and its `-wal` and `-shm`, then deletes the registry row.
- Any active identity can create a shared world from the lobby while creation
  is open. `worlds.Create` applies the registry setting and refuses members
  with `ErrWorldCreationClosed` when closed. Admins always create. The lobby
  posts to `/worlds`, the admin panel to `/admin/worlds`, through one creation
  path. `/admin/worlds/creation` changes the policy, which starts open and
  survives restarts. The admin list identifies creators by display name and
  username. Creation grants no management rights: rename, reset, heal, delete
  and model instructions stay admin-only.
- A world can be renamed from its site tab; the id and file stay, and the
  loaded runtime's row is swapped in place, so queued posts and open streams
  survive.
- Open an existing world with `mode=rw`, never `rwc`, so a request after a
  delete cannot rebuild an orphan file. Migrations run on every open, each file
  keeps its own `goose_db_version`, and a world that sat idle catches up when
  it opens.
- An idle world has no subscribers, no queued posts and no running turn.
  Closing it drains the worker and its streams before the database closes.
  `WORLD_IDLE_TIMEOUT` controls the unload.

### Heal and reset

- Heal puts the seed page back by copying it forward as a new row and
  recording a heal turn. In that world it keeps posts and the webmaster's
  notes and the items rows of the journal, clears shared state and the other
  journal rows in the same transaction as that version, takes `h.mu`, and never calls the model. Only the admin panel heals:
  a quiet world keeps its page however long it sits.
- Reset is the one destructive action, and it touches one world file only. It
  keeps the oldest `site_versions` row, deletes every turn (posts, changesets,
  events, notes) with the compacted summaries, later versions, shared state,
  holdings, state ops and journal, and rewinds the world's id sequences. The
  registry is never reset: identities, sessions, invites, roles, usage and
  other worlds survive, so an old play session still works. It cancels that
  world's turn in flight (including a compaction summary) and drops its queue
  before it takes `h.mu`, so it never waits on a model call and cannot race a
  changeset. Posts that arrive during the reset stay queued and run after it.
- Restore copies an old version forward as a new row. History stays
  immutable.
- Publish ships a hand-written page through the admin API as a normal
  version, with a publish turn and optional replacement notes. It shares
  the page checks with `done`, supports dry runs and refuses while a turn is
  running or queued. Undo and restore work as for any version.

## Code map

- `lib/registry` owns the registry: schema, migrations, identity, login,
  session, invite, role, usage and world-row reads and writes. `world.go` holds
  the world rows and their health cache; `world_lobby.go` holds the lobby's
  upvotes, post stats and creator names.
- `lib/worlds` owns the world files: creation in three steps, open with
  `mode=rw`, migration on every open, lazy load and idle unload, deletion, and
  the crash cleanup for `creating` and `deleting` rows.
- `lib/webmaster` owns the model contract and the play page, in one package.
  - The model loop: `changeset.go` (the loop, context budget and provider
    fallbacks), `stream.go` (one streamed round, tool-call ordering and its
    drafts), `trace.go` (`IdleLimits`, the stall watchdog, the admin trace),
    `tools.go` (tool dispatch and required-argument checks), `tool_schema.go`
    (the tool schemas and the `Tools` list the admin reads), `edit.go` (the
    page edit engine and size checks), `prompt.go` (the stable system prompt
    contract), `user_prompt.go` (the user prompt and its sections),
    `last_change.go` (the last change section and its window), `linediff.go`
    (the line diff behind it), `page_moves.go` (the check behind the keys
    hint), `room.go` (the turn type, the room log, oldest-prefix chunking and
    the change summary), `summarize.go` (the compaction summary and truncation
    handling), `play_report.go` (the play report lines), `constants.go` (caps,
    provider request env and `LimitsFor`), `identity.go` (`CleanIdentity`).
  - Both halves read `state_schema.go` (visitor counters, recipes and their
    prices) and `journal_schema.go`.
  - The play page: `site.go` (`Site`, `Post`, base CSS, the post list, the
    live mount and `SiteDoc`), `progress_popup.go` (the busy spinner and the
    progress button and panel), `live_script.go` (the browser stream script),
    `journal_runtime.go` (the code-owned `bd` runtime: journal, `bd.state` and
    `bd.save`), `localtime.go`, `pagecheck.go` (`CheckPage`), `scopecheck.go`
    (introduced scope findings) and `swallow.go` (`PostsSwallowedBy`).
  - `lib/webmaster/skills` holds the fifteen skills and their registry;
    `lib/webmaster/internal/jsrun` runs JavaScript from tests in node or bun,
    importing a served module file with `RunModule` and extracting a script
    block from code-owned text with `Run`.
- `web/assets/bd/<name>.mjs` holds the ten built-in page modules; see
  [built-in page modules](#built-in-page-modules).
- `cmd/serve/handlers` owns HTTP. Two receivers share the package: `*App` owns
  the registry and the loaded worlds and serves every cross-world route
  (sign-in, lobby, account, the instance back office), and `*Handlers` is one
  loaded world, reached from the router through `worldPlay` and `worldAdmin`.
  `admin_*` files are one world's admin; `app_admin_*` files are the instance
  back office, like `AppAdmin` in `web/pages`.
  - `*App`: `app.go` (the `App` type), `routes.go` (both routers, the world
    adapters, the trailing-slash redirects and the app page writer),
    `world_runtime.go` (world load, idle unload, drain, rename in place),
    `auth.go` (cookies, sessions, bearer tokens, CSRF, security headers,
    stream cancels), `principal.go` (the request's identity), `login.go`
    (sign-in, sign-out, reset links, invite redemption), `lobby.go` (the
    lobby's cards, search, sort and upvote),
    `handoff.go` (play code mint and exchange), `account.go` (name, password,
    logout everywhere, API tokens), `app_admin.go` (the back office tabs and
    their shared view), `app_admin_worlds.go` (world creation from the lobby
    and the admin, the creation policy, delete, rename),
    `app_admin_accounts.go` (invites, roles, reset links, disable),
    `app_admin_settings.go` (the settings tab's saves), `world_health.go` (the
    health card, the post stats recount, the health backfill and the post
    stats recount at startup), `urls.go`.
  - `*Handlers`: `handlers.go` (the `Handlers` type, config, world wiring),
    `pages.go` (play, post, version), `live.go` (the stream and its
    projection), `hub.go` (topics and subscribers), `versions.go` (version
    writes, carry forward), `state.go` (shared state), `earn.go` and
    `holdings.go` (visitor counters and trades), `journal.go` (feeds),
    `client_errors.go` (the error beacon), `turn.go` (the changeset run path),
    `run_state.go` (the running turn's state, bounded checkpoints and drafts),
    `queue.go` (queued posts, the worker and stop/resume), `compact.go` (room
    compaction, oldest-forward chunks and summaries), `posts.go` (cached author
    names and post rows), `budget.go` (the daily budget: its limit, refusal,
    charge, first-round prompt measurement and read route), `settings.go` (the
    compaction limits and turn model a turn runs under), `progress.go` (the
    cached public progress projection, data and redaction), `retry.go` (admin
    and player retry of a failed turn), `play_economy.go` (the economy lines of the play
    report), `admin.go` (the world admin pages), `admin_actions.go`
    (instruction, stop, undo, heal, restore), `admin_publish.go` (the
    hand-written publish route), `reset.go`, `admin_live.go` (the admin
    streams), `admin_journal.go` and `admin_holdings.go` (the data page).
  - Tests sit beside the file they test (`retry.go`, `retry_test.go`);
    `*_internal_test.go` are in-package. Fixtures: `handlers_test.go` (one
    world), `app_acceptance_test.go` (a whole instance and a browser) and
    `export_test.go`.
- `web/pages` holds the templ views beside their view models: `app.templ` (the
  shells and header), `login.templ` (signed-out pages), `lobby.templ`,
  `account.templ`, `app_admin.templ` and `app_admin_settings.templ` (the
  instance back office, view model `app_view.go`), `admin.templ` and
  `admin_journal.templ` (one world's admin, view models `admin_view.go` and
  `admin_journal_view.go`).

### Where to find

| question                                    | where                                                                                                                                         |
| ------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------- |
| which handler serves a path                 | `cmd/serve/handlers/routes.go`                                                                                                                |
| a back office tab                           | view data `app_admin.go`; saves `app_admin_worlds.go`, `app_admin_accounts.go` (invites too), `app_admin_settings.go`; markup `web/pages/app_admin*.templ` |
| a setting's save, and the value a turn uses | `app_admin_settings.go`, then `settings.go` or `budget.go`; storage `lib/registry/settings.go`                                                |
| the daily budget                            | `handlers/budget.go`; storage `lib/registry/usage.go`                                                                                         |
| sign-in, invites, handoff                   | `login.go`, `app_admin_accounts.go`, `handoff.go`; cookies in `auth.go`                                                                       |
| world load, unload, delete                  | `handlers/world_runtime.go`, `app_admin_worlds.go`; files `lib/worlds`                                                                        |
| the progress popup                          | data `handlers/progress.go`, markup `lib/webmaster/progress_popup.go`                                                                         |
| retry of a failed turn                      | `handlers/retry.go`                                                                                                                           |
| the live stream                             | `handlers/live.go` and `hub.go`; browser side `lib/webmaster/live_script.go`                                                                  |
| the play page document                      | `lib/webmaster/site.go` (`SiteDoc`)                                                                                                           |
| `bd.journal`, `bd.state`, `bd.save`         | `lib/webmaster/journal_runtime.go`                                                                                                            |
| the model loop and its prompt               | `lib/webmaster/changeset.go`, `prompt.go`, `user_prompt.go`, `tools.go`                                                                       |
| a skill                                     | `lib/webmaster/skills/<name>.go`                                                                                                              |
| a built-in page module                      | `web/assets/bd/<name>.mjs`, mapped in `lib/webmaster/site.go`                                                                                 |
| the two-browser check                       | `e2e/`; `task e2e`                                                                                                                            |
| publishing a hand-written page              | `cmd/serve/handlers/admin_publish.go`                                                                                                         |
| a migration                                 | `db/world/migrations` or `db/registry/migrations`, tests in `db/`                                                                             |

## Frontend

The stack is templ + Datastar: render on the server and send HTML or signals
over SSE, with Datastar attributes doing the wiring. Client JavaScript is the
exception, only where the browser has to do the work itself.

Code-owned pages follow the Tao of Datastar, as listed under Design values in
`AGENTS.md`. World pages are the model's and do things their own way.

- The play page is assembled in Go (`lib/webmaster/site.go`), not templ. The
  app pages and both admins are templ with tailwind classes (the
  `web/pages` files in the code map); `web/pages/*.templ` is the place for
  code-owned UI.
- `web/pages/admin_view.go` turns stored turns into what the admin shows. The
  user message in `turns.messages` carries `sections`, byte offsets that tile
  the prompt, written by the same builder that writes the prompt, so the
  inspector shows each part exactly as the model read it. Charts are plain CSS
  bars.
- `web/build.ts` bundles every `.ts` file in a `web/` subdirectory into
  `static/page-files/`; `web/components/formatted-integer-input.ts` is one,
  loaded by the back office shell in `web/pages/app.templ`.
- The lobby is the reference code-owned page. Search and sort are one GET
  form, so every result is a plain page with its own URL. With Datastar the
  form searches live: typing sends `@get('/')` with the form after 300ms, and
  a sort change or Enter sends it at once. The server answers a Datastar GET
  with a patch of `#lobby-results` (status line, a screen reader count, the
  cards or the empty state), never the form, so focus and typed text stay put,
  then a script that runs `history.replaceState` with the search's URL.
  Datastar aborts an unfinished request when the next one to the same method
  and URL starts, so a slow older answer never lands. The results dim while a
  request is in flight (`data-indicator`), and the search button is hidden
  with `data-show` since it only serves a browser without script. An upvote is
  a POST form carrying the wanted state
  (`up=1` or `up=0`); without JavaScript it redirects back to the card, and
  with Datastar the server answers with an SSE patch of that one card, or in
  vote order a morph of the whole matching grid in its new order. The vote
  form carries the lobby URL's `q`, `sort` and `created`, so a patched card
  renders the same as a reload. The button shows a busy state until then; it
  is never disabled, so keyboard focus stays on it. The lobby has one polite
  status line (`#lobby-status`). The Datastar client reads only a 200 answer,
  so a refused Datastar vote (bad token, bad form, missing world, server
  error) answers 200 with its reason patched into that line, and a counted
  vote clears it. A Datastar vote or search from an ended session gets the
  same, with a sign-in link, from `anonymousApp` in `auth.go`; every other
  route and every plain request keeps the 401. A plain form keeps its status pages.
- Times render server-side in UTC inside `<time data-bd-time datetime>`, and a
  code-owned script (`lib/webmaster/localtime.go`, in every shell and in
  `SiteDoc`) rewrites the text into the visitor's zone and locale, including
  after a Datastar patch or a new post. `data-when` on a post stays the UTC
  text page scripts read.

### Built-in page modules

- The opt-in page libraries are ES modules in
  `web/assets/bd/{net,random,paths,space,canvas,characters,audio,feel,controls,entities}.mjs`.
  `web/build.ts` exposes `web/assets` as-is under `static/assets`, and the
  production Go build embeds the result. There is no separate bundling step,
  asset server or runtime loader.
- `SiteDoc` writes an import map that gives each module the specifier
  `beaverdream/<name>`, pointing at the content-hashed production URL, or the
  unhashed file with `noembed`. One list in `site.go` holds the names and
  paths for both `SiteDoc` and `CheckPage`. The three.js and ZzFX entries keep
  their own wiring.
- An entry alone fetches nothing. A page imports a factory from a module and
  calls it, and that call starts any feeds, listeners or loop. No module sets a
  global, and none has to be mounted. `createNet` needs all four feeds and
  throws without them.
- A module and its import path are a contract: rows, callbacks and save names
  stay compatible under the same specifier, and a fix reaches an opted-in world
  on its next load, not mid-tab. The content hash is cache identity, not API
  version selection.
- Net's `draw` always receives an actor array. Guests draw their local seed
  while waiting for a sim snapshot, or an empty array if the seed does not
  return an array. The first snapshot replaces the seed, even if it is empty.
- A page that still holds a pasted copy of a helper keeps working. Nothing
  rewrites or aliases it; moving to the module is an explicit page edit.

## End-to-end run

`task e2e` builds the app into its own directory under `tmp/e2e/` with its own
databases and staged assets, seeds a fresh world, publishes the bundled fixture
or a candidate folder, and checks it in two Chromium contexts: roster, one
host, both directions of shared play, reload, handoff and the leave grace.
With `E2E_WORLD_DB` it copies a real world file into the run and registers its
id and slug in the run's fresh registry. Account A uses a saved visitor id
and the load check compares saved holdings for the published schema's visitor
counters with `bd.state.mine`. Earn counters can include accrued income up
to their published cap.
The bundled fixture checks both poses
and board changes in each direction,
and compares drawn bodies with the roster on join, reload and leave. The run
prints `PASS 10/10` and the report path, and exits nonzero on any failed check.
`E2E_KEEP=1` leaves the app and mock model running after the gate and keeps
the credentials for manual play and republishing until the printed stop command.
`task e2e.install` installs Playwright once. The environment variables, the
candidate layout and the step interface are in
[e2e/README.md](../e2e/README.md). Neither e2e target is part of `task check`.
