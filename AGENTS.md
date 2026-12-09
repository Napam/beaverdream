# Working on beaverdream

beaverdream is a world builder whose webmaster rewrites the page as people post.
Go + templ + chi + sqlite (sqlc, goose), with a small TS frontend. It is a toy:
prefer simple, readable code over production hardening.

## Ground rules

- Use `tmp/` for scratch files and test output. It is gitignored.
- World migrations and registry migrations are separate sets, in separate
  folders, because the registry and each world are separate SQLite files.
  Production is live, so both sets are frozen: every schema change is a new
  numbered migration in the matching set, with a `Down` section. Never edit an
  applied migration. Goose will not re-run an applied version, and a live world
  keeps its data, so a migration that adds a table or column also backfills
  what existing rows need, and ships with a test that builds the old schema,
  adds rows and upgrades it. The world set is `000001_init.sql` (the whole
  first schema) and `000002_turn_triggers.sql` (the posts each changeset
  answered, backfilled from the old id-range rule, with retries
  copying the turn they retried), `000003_version_stats.sql` (what visitors
  did on each version, for the play report) and `000004_holding_settled.sql`
  (`state_holdings.settled_at`, backfilled to the migration time so nobody is
  paid for the past). The registry has
  `000001_auth.sql` (identities, logins, sessions, roles), `000002_data.sql`
  (invites, worlds, handoffs, usage), `000003_password_resets.sql`,
  `000004_settings.sql` (the world creation policy), `000005_world_health.sql`
  and `000006_invite_codes.sql` (`invites.code`, so the admin list shows
  each open invite's link; older invites keep an empty code and show no link). `task db.migrate.down`
  rolls the registry back to the auth migration, keeping accounts and
  sessions; `task db.migrate.up` applies the data again. World reset keeps the
  oldest `site_versions` row and rewinds its sequence, and clears the turns,
  room summaries, shared state, holdings, state ops and journal, in that world
  file only. The registry is never reset wholesale: no full reset drops the
  auth tables, and rolling back the data migration never touches world files.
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

## Shape of the app

- The registry is one SQLite file (`REGISTRY_PATH`): identities, logins,
  sessions, invites, roles, daily usage and the `worlds` table. Each world is
  its own SQLite file under `WORLDS_DIR`, named by the world's immutable random
  id, never its slug. No foreign key crosses the two files, so a world read
  handles an identity that is disabled or missing and shows a fallback name.
- `turns` is the room: one ordered row for every post, every changeset
  (`kind = 'changeset'`) and every server event (heal, undo, restore). `id` is
  the conversation order. The `posts` view exposes `kind = 'post'` and
  `kind = 'reply'` (the webmaster's answers) with their `kind`; the page
  reads posts through it, so other model text (said, notes, changes) cannot
  reach the page by accident. `site_versions` is the render, append-only; the
  current site is `MAX(id)` and `turn_id` names the turn that produced it.
  `room_summaries` holds the compacted history: the newest row is one message
  standing in for everything through `through_turn_id`. `shared_state` holds
  the model-declared shared values, and its schema travels on the version row.
  `state_holdings` holds what each identity owns of a visitor counter, and
  `state_ops` logs every successful visitor op for a day. `turn_triggers` names
  the posts each changeset was started to answer. `journal` holds the
  model-declared append-only feeds, and their schema travels there too.
- `lib/registry` owns the registry: schema, migrations, identity, login,
  session, invite, role, usage and world-row reads and writes. `lib/worlds`
  owns the world files: creation in three steps, open with `mode=rw`, migration
  on every open, lazy load and idle unload, deletion, and the crash cleanup for
  `creating` and `deleting` rows.
- `lib/webmaster` owns the model contract and the play page, in one package.
  The model loop: `changeset.go` (the loop), `stream.go` (one streamed round
  and its drafts), `trace.go` (`IdleLimits`, the stall watchdog, the admin
  trace), `tools.go` (tool dispatch), `tool_schema.go` (the tool schemas and
  the `Tools` list the admin reads), `edit.go` (the page edit engine and size
  checks), `prompt.go` (the system prompt), `user_prompt.go` (the user prompt
  and its sections), `page_moves.go` (the check behind the keys hint),
  `room.go` (the turn type, the room log and the change summary),
  `summarize.go` (the compaction summary), `play_report.go` (the play report
  lines), `constants.go` (caps, and `LimitsFor`), `identity.go`
  (`CleanIdentity`). Both halves read `state_schema.go` (visitor counters,
  recipes and their prices) and `journal_schema.go`. The play page: `site.go`
  (`Site`, `Post`, base CSS, the post list, the live mount and `SiteDoc`),
  `progress_popup.go` (the busy spinner and the progress button and panel),
  `live_script.go` (the browser stream script), `journal_runtime.go` (the
  code-owned `bd` runtime: journal, `bd.state` and `bd.save`), `localtime.go`,
  `pagecheck.go` (`CheckPage`) and `swallow.go` (`PostsSwallowedBy`).
  `lib/webmaster/skills` holds the skills and their registry;
  `lib/webmaster/internal/jsrun` runs JavaScript from tests in node or bun.
- `cmd/serve/handlers` owns HTTP. Two receivers share the package: `*App`
  owns the registry and the loaded worlds and serves every cross-world route
  (sign-in, lobby, account, the instance back office), and `*Handlers` is one
  loaded world, reached from the router through `worldPlay` and `worldAdmin`.
  `admin_*` files are one world's admin; `app_admin_*` files are the instance
  back office, like `AppAdmin` in `web/pages`.
  - `*App`: `app.go` (the `App` type), `routes.go` (both routers, the world
    adapters, the trailing-slash redirects and the app page writer),
    `world_runtime.go` (world load, idle unload, drain, rename in place),
    `auth.go` (cookies, sessions, bearer tokens, CSRF, security headers,
    stream cancels), `principal.go` (the request's identity), `login.go`
    (sign-in, sign-out, reset links, invite redemption), `lobby.go`,
    `handoff.go` (play code mint and exchange), `account.go` (name, password,
    logout everywhere, API tokens), `app_admin.go` (the back office tabs and
    their shared view), `app_admin_worlds.go` (world creation from the lobby
    and the admin, the creation policy, delete, rename),
    `app_admin_accounts.go` (invites, roles, reset links, disable),
    `app_admin_settings.go` (the settings tab's saves), `world_health.go`
    (the health card), `urls.go`.
  - `*Handlers`: `handlers.go` (the `Handlers` type, config, world wiring),
    `pages.go` (play, post, version), `live.go` (the stream and its
    projection), `hub.go` (topics and subscribers), `versions.go` (version
    writes, carry forward), `state.go` (shared state), `earn.go` and
    `holdings.go` (visitor counters and trades), `journal.go` (feeds),
    `client_errors.go` (the error beacon), `turn.go` (the changeset run path),
    `run_state.go` (the running turn's state and its drafts), `queue.go`
    (queued posts, the worker and stop/resume), `compact.go` (room compaction
    and summaries), `posts.go` (author names and post rows), `budget.go` (the
    daily budget: its limit, refusal, charge and read route), `settings.go`
    (the compaction limits and turn model a turn runs under), `progress.go`
    (the progress popup's data and redaction), `retry.go` (admin and player
    retry of a failed turn), `play_economy.go` (the economy lines of the play
    report), `admin.go` (the world admin pages), `admin_actions.go`
    (instruction, stop, undo, heal, restore), `reset.go`, `admin_live.go` (the
    admin streams), `admin_journal.go` and `admin_holdings.go` (the data
    page).
  - Tests sit beside the file they test (`retry.go`, `retry_test.go`);
    `*_internal_test.go` are in-package. Fixtures: `handlers_test.go` (one
    world), `app_acceptance_test.go` (a whole instance and a browser) and
    `export_test.go`.
- `web/pages` holds the templ views beside their view models: `app.templ`
  (the shells and header), `login.templ` (signed-out pages), `lobby.templ`,
  `account.templ`, `app_admin.templ` and `app_admin_settings.templ` (the
  instance back office, view model `app_view.go`), `admin.templ` and
  `admin_journal.templ` (one world's admin, view models `admin_view.go` and
  `admin_journal_view.go`).
- GET requests never call the model. Only a post or an admin instruction
  changes the site.

### Where to find

| question | where |
|---|---|
| which handler serves a path | `cmd/serve/handlers/routes.go` |
| a back office tab | view data `app_admin.go`; saves `app_admin_worlds.go`, `app_admin_accounts.go` (invites too), `app_admin_settings.go`; markup `web/pages/app_admin*.templ` |
| a setting's save, and the value a turn uses | `app_admin_settings.go`, then `settings.go` or `budget.go`; storage `lib/registry/settings.go` |
| the daily budget | `handlers/budget.go`; storage `lib/registry/usage.go` |
| sign-in, invites, handoff | `login.go`, `app_admin_accounts.go`, `handoff.go`; cookies in `auth.go` |
| world load, unload, delete | `handlers/world_runtime.go`, `app_admin_worlds.go`; files `lib/worlds` |
| the progress popup | data `handlers/progress.go`, markup `lib/webmaster/progress_popup.go` |
| retry of a failed turn | `handlers/retry.go` |
| the live stream | `handlers/live.go` and `hub.go`; browser side `lib/webmaster/live_script.go` |
| the play page document | `lib/webmaster/site.go` (`SiteDoc`) |
| `bd.journal`, `bd.state`, `bd.save` | `lib/webmaster/journal_runtime.go` |
| the model loop and its prompt | `lib/webmaster/changeset.go`, `prompt.go`, `user_prompt.go`, `tools.go` |
| a skill | `lib/webmaster/skills/<name>.go` |
| a migration | `db/world/migrations` or `db/registry/migrations`, tests in `db/` |

## Rules that must not break

- The changeset turn is reserved before its prompt is built, with
  `status = 'running'`. That id is what separates what the turn saw from posts
  that arrived while it ran: those get higher ids and appear after it in the
  next log. When the turn finishes, the version (if any) and the finished turn
  are written in one transaction. A crash leaves a running turn; `New` marks it
  as an error so it is never read back. While it runs, the prompt and each
  finished round are saved to its `messages`, and failing a turn keeps them,
  so the admin sees what a crashed turn read and did. A failed turn with no
  saved prompt shows the posts it answered, read back from `turns` the way a
  retry reads them.
- The webmaster answers in the room through `done`'s optional `reply`
  (`MaxReplyLen`). `reason` stays the short log line, stored as `said`; players
  can read it in the progress popup once the turn is finished (not a silent
  turn's, which is raw prose). Naps is the model's name; webmaster stays the role. A
  turn that did not fail and has a reply inserts one `kind = 'reply'`, author
  `Naps` row as the last write of its finish transaction, so the reply takes the
  newest id and the stream's post cursor cannot have passed it, then publishes
  `topicPosts`. Old replies keep author `webmaster` and render fine, because the
  page tells a reply by its kind, not its author. A `silent` turn posts the
  reply of a deferred `done`; error and stopped turns post nothing.
  `SummaryStats` counts a reply whole, as the log shows it. A reply is never
  a trigger: `ListPostsForTurn` reads `kind = 'post'` only. A later `done`
  without a reply keeps the one already given, so a deferred `done` does not
  lose it.
- `say(text)` lets the webmaster speak before the work: it inserts a `reply`
  row at once, through `ChangesetRunner.OnSay`, while the turn runs under `h.mu`,
  and publishes `topicPosts`, the same path as a visitor post. One per turn,
  capped at `maxSayLen`; the prompt has the model send it alone (with any
  skill loads) before the edit round, then reply again through `done`. A say
  stays in the room even if the turn later fails.
- The room log is words and field names only: `#id author: body`, one line per
  changeset turn with its `said` and `changes`, one `#id you replied: "..."`
  line per reply, kept whole, and one line per server event.
  Never put markup, notes, tool calls or a render in it. The current page is
  already in the prompt, and replaying historical tool calls would change the
  world again. The trigger posts are skipped in the log because NEW POST shows
  them whole.
- Compaction is one-way. When the whole prompt reaches the configured budget
  (500k tokens by default: the first decision takes the prompt tokens the
  provider reported for the finished turn's first round, and later chunks are
  measured with the ratio that count implies; four runes per token when no
  usage came back) or a 10k-turn backstop, the server replaces the uncompacted
  history with one summary
  message and starts a fresh log after that point. The
  thresholds are `Config.CompactAfterTokens` and `Config.CompactAfterTurns`;
  tests set them low. The token budget is also an admin setting
  (`compact_after_tokens`, settings tab) that overrides the Config and env default
  and is read once per turn, so it applies from the next turn; the page cap and
  room log budget are derived from it by `webmaster.LimitsFor`, never set. Rounds per turn, max output tokens and reasoning effort are admin settings on the same tab, read once per turn with the budget; a stored provider-default effort wins over a nonempty env value. Each field has an Override env toggle: off uses the env value and clears its row on save, and only the env value applies while it is off. The summary chains from the previous one, so old detail
  fades by design. Never summarize a running or failed turn, never put markup
  in the summary, and never let a failed summary block the changeset: the same
  turns are retried next time. Compaction runs after the finish transaction,
  still under `h.mu`, on turns before the finished one and before any queued
  post; the finished turn stays in the next log. The log query reads at least
  `CompactAfterTurns` turns, so its start never slides before compaction.
- The user prompt is ordered for the prompt cache: compacted history, then the
  page, then the notes, then the room log, then the new post. The page is the
  big stable block and the log changes every turn, so the page goes first.
  A page that already moves something with keys gets a short hint after the
  new post, so it never shifts the cached prefix. The hint reminds the model
  to load relevant skills before planning; the tool catalog describes them.
  A page with a journal schema gets
  a second hint after that one: keep what the other visitors see of a player
  in step with every change, through one renderer for both. A version that has
  played gets a play report after the hints, last in the prompt: loads,
  visitors, journal and state counts, and script errors, for the version the
  page is running. It never moves the cached prefix through the new post.
  Each earn counter gets one economy line: holders, the top and median rate
  per second, and for each recipe that costs it (four at most) the time to
  afford it at those rates, how many were bought, and flags: nobody has bought
  it, the median holder cannot reach it within the income window, and the page
  adds more than 6 a minute on the key, which means it ticks a timer on top of
  the passive income and earns twice. The report is capped at ten lines and
  the economy lines are the last the cap drops.
  The system prompt is one string, stable until an admin changes the budget
  (it states the page cap), and includes `BaseCSS` and a sample post rendered
  by `RenderPosts`.
- Out-of-band changes are turns, not silent edits. Heal, undo and restore
  each record an event turn in the same transaction as the version they carry.
  The webmaster's notes survive heal and failed turns; reset deletes them with
  the room.
- Keeping the page is a real turn. `done` with no edits writes no version and
  records `status = 'kept'`; no `done` at all records `silent`. Do not reject a
  no-op: the plain-world rule lives in the prompt, not in code.
- A version is two model fields: `css` and `html` (everything inside body).
  Enforce only what keeps the site working as an ever-changing page: the
  `{{posts}}` placeholder, the form contract in the prompt, the size caps and
  the code-owned shell. Do not add regions, required elements or layout rules.
  `BaseCSS` styles only code-owned markup (posts, the account link) and the color
  variables; the seed's layout lives in the seed's own stylesheet.
- The html must keep the literal `{{posts}}` placeholder exactly once; the
  server substitutes the escaped post list. `cleanHTML` rejects html without
  it or with a second copy, for `set_site` and `edit` alike, because a second
  list would repeat the post ids and the stream patches only the first.
  `SiteDoc` still appends the posts if a stored page lacks it. Never let posts
  be stored inside model-controlled HTML.
- Posts stay server markup; the model places them, it does not render them.
  Each `article.post` carries escaped `data-id`, `data-kind`, `data-author-id`
  and `data-when` for page scripts. `data-author-id` holds the identity id;
  `data-author` is emitted beside it for one release, so a page cached before
  the rename keeps working, then it goes. A reply gets `data-kind="reply"` and
  the class `post-webmaster` from its kind, never from its author name, since a
  visitor may call themselves webmaster. The prompt tells the model to position
  the articles inside `#bd-posts` (it has `display:contents`), never move
  them out or rebuild them, and never put visitor text through `innerHTML`.
  Do not add a parallel post data API: it would be a second source of truth
  and its copies would repeat the `#pN` ids.
- The model changes the page with `edit` (replace one exact, unique piece of
  the stylesheet or the html, or append when `old` is empty) and `set_site`
  (whole fields, for a restyle or a different kind of page). Output tokens
  are the latency, so the prompt steers small changes to `edit`. An edit
  result goes through the same `cleanCSS` / `cleanHTML` as a whole write, and a rejected edit leaves the
  field alone. When a response calls
  `done` next to a rejected call and rounds remain, the loop defers that
  `done` so the model can fix the call; its reason and notes stay as the
  fallback. `set_site` cleans every field before it assigns any, and a write
  that changes nothing is "ok (no change)". Matching for `old` tries exact
  text, then loose whitespace between words, then loose whitespace around
  `{}:;,>`, and stops at the first step that finds anything.
- `PostsSwallowedBy` reads the html before `{{posts}}` as the browser would
  and names an unclosed comment, raw-text element or tag that hides `{{posts}}`. When this
  turn's edits caused it and rounds remain, `done` is deferred once with the
  reason; calling `done` again keeps the page. It never rewrites markup.
- `CheckPage` parses the page's scripts the way a browser would. When this
  turn's edits broke one, `done` is deferred once with the errors, so the
  model can repair it; calling `done` again keeps the page.
- Every completion sends `tool_choice: required`; `done` is the only way to
  end a turn with words. Every round streams, with `include_usage`, or the
  stream reports no tokens. The loop still acts only on the whole reply; the
  chunks exist so the admin can watch. The summarizer does not stream.
- A round whose tool arguments are not JSON, or carry the provider's own tool
  markup, is a broken sample, not an edit to fix. It is resampled without
  being appended to the conversation, because replaying the markup puts it
  back in the prompt and the model copies it; five such rounds end the turn.
  Valid JSON of the wrong shape is an ordinary rejection. A provider that
  returns `reasoning_content` gets it back with every assistant tool call,
  since its thinking mode requires it; without it the model loses the tool
  format.
- A round whose stream goes quiet is dropped and sent again, never acted on.
  `IdleLimits` (3 min before the first event and while thinking, 2 min once a
  tool call's name has arrived) reset on every chunk that adds text, reasoning
  or call bytes, so a slow stream that keeps moving is never cut. A stream that
  closes with no finish reason and no usable call is treated the same way. A
  retry sends the identical request after a short pause, keeps nothing of the
  dropped round (its reasoning must not go back to the provider), and counts
  toward a streak of three, which ends the turn as an error with the page
  untouched. Stalled and resampled rounds do not use up `maxRounds`. A call cut
  off by `finish_reason: length` is rejected with a message, not resampled.
  Never put raw stream text in `Message.Content` or `Message.Reasoning`: the
  first goes back to the provider and the second can become the turn's reason.
  It lives in `RoundStats.Trace`, which only the admin reads.
- Stop turn cancels the running turn with the cause `errAdminStop`. It names
  the turn id, so a late click cannot stop the next turn, and it never takes
  `h.mu`. The turn is stored as an error labeled "stopped by admin".
- There is no sandbox. `webmaster.SiteDoc` is the document: the model's HTML,
  CSS and JavaScript run as the page. Do not reintroduce an iframe or strip
  scripts; sabotage is the point. Post bodies stay escaped.
- The only fixed markup is the document shell, the import map that gives
  `three` and `three/addons` to three.js 0.187 and `zzfx` to ZzFX 1.4.0
  (vendored in `web/vendor`, so pages need no CDN),
  Datastar and the live stream mount, the live script, the `bd-posts`
  container, the `bd-state` JSON tag, the small account link, and the busy
  spinner. The spinner is
  inline-styled and patched by the stream while a rewrite is queued or
  running, so a model stylesheet cannot move or hide it. The server also
  replaces `{{name}}`
  in the model's html with the escaped display name, and puts the same name
  on `<html data-name="...">` so model scripts can personalize in the browser.
  The post form is model markup: the system prompt gives it the exact method,
  action and field names. Do not reintroduce a code-owned composer; a broken
  form is a valid outcome.
- The read side is one Datastar stream per open page, `GET /worlds/{slug}/live`.
  Commands (`POST /worlds/{slug}/posts`, `/worlds/{slug}/state/{key}`,
  `/worlds/{slug}/journal/{key}`, every admin action, the worker) write the
  world file and then publish a topic. Topics are a bitmask:
  posts, site, busy, state, journal, and turns for the admin panel. Every
  stream re-reads the parts its page is missing and pushes them; a subscriber
  coalesces a burst into one sync, so the hub never blocks and never drops.
  The page holds its cursor as the `_bd` signal (`version`, `post`, `journal`)
  and the stream patches it as it pushes, so a reconnect resumes from what the
  page already shows and gets nothing twice.
- New posts are patched into `#bd-posts`: a prepend, or an inner replace when
  the page is more than one batch behind or a reset rewound the ids. A new
  post never reloads the page. The client drops a post id the page already
  shows, so a reconnect cannot double a prepend. `bdLive.posts` emits
  `beaverdream:post` with `mode` (`prepend` or `replace`) and the patched
  `ids`, so a script that places posts knows which ones to place. A
  stylesheet-only change
  patches `<style id="bd-css">` and calls `bdLive.css`; anything else calls
  `bdLive.reload`, which waits until the visitor stops typing or pressing keys
  (a 1.5 s quiet window, capped at 15 s from the first wait), then saves the
  draft and reading position first. Shared state arrives as the `$shared`
  signal, journal rows through `bd._rows`, the spinner through `#bd-busy`, and
  the cursor is patched last. A markup reload leaves the version cursor old
  until the page navigates, so a stream that dies during the typing wait asks
  for the reload again.
- Progress never rides the live stream. The popup is code-owned in `site.go`:
  a button that is always visible (the spinner turns in it while a rewrite
  runs, a checkmark when idle, a muted cross after a failed turn), one dark
  look whatever the color scheme, and a panel with the running turn's rounds
  and the last few finished turns. Model CSS must not be able to hide or move
  the spinner, the button or the panel: their colors and pointer events are
  inline literals, not custom properties a page can set. Opening is the only way a page learns
  anything about a turn: a closed popup means no request, no subscription and
  no ticker, and the open stream sends only its own flag. An open popup stays
  open until the player closes it (button, Escape, outside click): a finished
  turn, a reload or form post (the flag is kept in the tab's sessionStorage
  and reopens the panel at load) and a button patch never close it.
- What the popup may show: a coarse phase, the poster names, the queue size,
  the `say` text and the `done` reply, the tail of the live round's reasoning
  (in-memory draft only, never from a finished round), and, when a finished
  non-admin turn is opened, its stored error else the `said` line of a changed
  or kept turn, with links and key-like tokens replaced (the live reasoning gets
  the same), whitespace collapsed and a length cap. Never
  notes, page source, tool arguments, results or waiting instruction text.
  An admin viewer's panel also links the world's admin page; nobody else's does.
  An admin turn shows its phase only: no names, reasoning or reason, and its
  row cannot open. A stop shows its label only.
- After a failed post turn the popup offers Retry. It requeues the failed
  turn's stored trigger posts through the same path as the admin retry, so the
  worker, `MODEL_CONCURRENCY` and the daily budget apply. It acts only when
  the newest finished turn failed and nothing runs or waits, checked in the
  same lock as the queueing (a second click gets 409), refuses a click for an
  older failure than the button was drawn for (that check is in the same lock
  too), counts an admin retry as work from the moment it waits for the changeset
  lock, refuses a failed admin
  instruction with 403, checks the budget of the turn's posters, who are the
  ones charged, and never posts to the room.
- A cursor version of 0 adopts the current version instead of reloading, or a
  page that connected without one would reload forever. A stream without a
  name answers 204, which tells Datastar to stop retrying. Datastar commands
  answer 204 and never a redirect, because Datastar follows a redirect and
  would patch the page into the document. A plain form post still gets 303.
  `/version` stays as a plain JSON read for tools and tests; nothing polls it.
- Everyone sees the same page. Personalization happens in the browser: the
  server fills `{{name}}` and `<html data-name>` from the play session's
  identity, and the prompt tells the model to branch on
  `document.documentElement.dataset.name` in a script. The page is one shared
  document; only holdings, `$mine` and journal rows are per identity.
- Shared state is model-declared and server-applied. Only keys in the current
  version's `state_schema` are writable, values pass through
  `CleanStateValue`, and the ops are fixed (counter, list, choice). Writes are
  serialized and cooled down per identity and key (the play session's identity,
  never a fresh id).
  Do not let visitors create keys or store raw HTML. Reset and heal clear the
  shared values; restores keep them and take the old schema.
- A counter with `scope: "visitor"` is a whole-number count each visitor owns,
  and a `recipe` entry in the same schema map trades visitor counts. Keys and
  recipes share `maxStateKeys`. `SetState` branches on the current schema:
  a global key takes its op, a visitor counter takes `add=N` or `spend=N` and
  never the global +1, and a recipe trades. A visitor op runs in one
  transaction under `stateMu`: costs must be held, gains stay under `max` and
  the rolling-hour `per_hour`, and any miss rolls back everything and stores
  nothing. A visitor op without a play session is refused. Refusals carry
  a reason (`short`, `full`, `cap`, `slow`, `gone`, `bad`) and keep their real
  status; Datastar only patches a 200, so success is 204 to Datastar and JSON
  to a fetch. Cheating is accepted: the server keeps counts valid, not
  honest, and the prompt says so, because the page decides what earns.
  Holdings and one op go up to 1e12 (`MaxVisitorHolding`, `MaxVisitorAmount`,
  `MaxVisitorPerHour`). An omitted `per_hour` means no hour cap.
- A visitor counter takes `earn`: producer counters to whole units per second
  for each unit held (up to 8 producers, rate 1 to 1e9), and `earn_hours`, the
  window of income an absent visitor is credited (default 8, at most 24).
  Income is integrated from the declared rates and `state_holdings.settled_at`,
  and capped by the key's `max`. Every visitor op settles first, inside its
  transaction, so buying a producer pays the old rate up to that moment and the
  new rate only after it. A key with no row gets a zero-amount row at the
  first op, so a producer bought in that op earns from its purchase. Settled
  income is logged as a `state_ops` row with op `earn`, which `per_hour`
  ignores, so passive income never counts against the hour cap. Reads (`$mine`,
  `$tops`, the admin data page) compute the effective amount from the same
  formula and never write. Earn top lists are cached for one second.
  A recipe takes `growth` (1.0 to 2.0): the price of each unit is
  `ceil(base * growth^held)`, clamped to the holding limit, where `held` is
  the visitor's holding of the recipe's one gain key (`RecipePrice`,
  `RecipeTotal`). A recipe with `growth` must gain exactly 1 of that key, so
  unit i of a trade costs the price at `held + i`. That key cannot have `earn`:
  the page's live count moves with income between pushes while the server prices
  from the settled holding, so the schema is rejected. `POST
  /worlds/{slug}/state/{recipe}?n=1..100` runs the trade n times, all or
  nothing. The schema is rejected when a recipe's base cost is
  above a key's `max`, or above its `per_hour` when that key has no `earn`,
  because nobody could ever afford it. Each page also gets `$mineAt` (server
  unix ms when `$mine` was computed) and `$rates` (units per second of each
  earn key), pushed with `$mine`, so the page can show a count that moves
  between pushes.
- Holdings belong to the key's name, not to a schema. They survive every
  rewrite, heal and restore; a schema that omits a key hides it, and declaring
  the name again as a visitor counter brings it back. The current schema
  always wins, so a hidden name reused as a shared counter is just that. Only
  reset and the admin's clear key delete holdings, and a clear is a `state`
  event turn. Visitor counters stay out of `$shared`, `bd-state` and
  `GET /worlds/{slug}/state`. Each page gets its own `$mine` and everyone's
  `$tops` (top 10, `id` = `publicVisitor`, the page's `bd.visitor`, the identity id),
  seeded on the first render and pushed by its stream, which reads the play
  session's identity without drawing a cookie. Only the stream writes them: an
  op's answer can be older than a push from another tab. A push sends `null` for a key the
  schema dropped, since Datastar merges patches, and a new version pushes
  the state signals too. The top lists are cached per holdings write, so a
  burst of ops runs the query once, not once per stream. `bd.state` in the
  code-owned runtime keeps a FIFO queue with one request in flight, spaced
  260 ms apart per key, just above the server's 250 ms cooldown, so a burst of
  clicks does not turn into `slow` refusals. Waiting `add`s to one key merge
  into one request (nothing that touches the key may stand between them), and
  `add(n)` with n below 1 resolves ok with no request. Each call resolves
  `{ok, mine}` or `{ok: false, reason}`, aborts after 10 s as `slow`, and
  never sends a refusal to the error beacon. `bd.state.live(key)` is the last
  pushed count plus the income since `$mineAt`, on the server's clock;
  `price(recipe, n)` is the cost of n trades from live holdings, the same sum
  as `RecipeTotal`, and `trade(recipe, n)` sends `?n=`. The config carries the
  `recipes` so the runtime can price them.
- The journal is the model's one flexible store and the server never reads a
  payload. Rows are append-only, grouped by a model-declared key, and carry the
  browser's opaque visitor id plus the match and rules numbers. A `latest` key
  replaces the visitor's earlier row of the same match inside the append's
  transaction, so each visitor keeps one row there. Only keys in
  the current version's `journal_schema` are writable; visitors cannot create
  keys. Every declared key must be opened by a `bd.journal("key")` call in the
  page (the bare word in prose does not count), and a `done` whose page drops
  one is deferred, because its rows would be unreachable. A rules number
  belongs to the reducer that wrote rows under it: the page holds the rules
  its code was written for and sends them with every append, the server
  refuses a mismatch with 409, and a mismatch anywhere reloads the page, never
  just the feed. A rules bump in `set_journal_schema` skips past every number
  stored rows carry, declared key or not. A feed reads its rows once, and
  retries a failed first read once. The runtime starts that read at load and
  `start()` uses it, then the stream pushes every new row after that, so nothing
  polls. The feed keeps the same newest `max` rows the server trims to, so a
  reloaded tab and a long-open tab fold the same history, and it folds a burst
  once per frame. A hidden tab renders on a timer, because it parks animation
  frames. The client runtime is code-owned: it owns the append, the fold, the
  row window, the match and rules handling and the error reports. The model
  writes `reduce`, `render`, its send cadence and when to offer the next match,
  so those are the parts a bad page can get wrong. The motion example restores
  the visitor from their own newest row on the first render and sends nothing
  before that, because a reload restarts the page script at the spawn point. The
  log is public, so the reducer, not the server, rejects illegal rows.
- `bd.save(name, value)` and `bd.load(name, fallback)` in the code-owned
  runtime are the browser store: JSON under `bd:<world-id>:save:` in
  localStorage, at most `maxSaveLen` characters a name. A save lands in memory
  at once and reaches storage on a 500 ms timer and on `pagehide` or a hidden tab, so a
  page can save every frame. They never throw: storage that throws keeps the
  memory copy, a stored value that does not parse loads as the fallback, and
  a value that is not JSON or is too long is refused and reported once per
  name. The prompt has the model save what a reload would lose (position,
  camera, picks, settings) and restore it, unasked; it forbids touching
  localStorage directly. The motion example restores from the viewer's newest
  row, then the save, then the spawn, because the feed keeps only seconds of
  motion. Save names are namespaced by the world id, not the slug, so a reused
  slug does not load a deleted world's saves. Saves outlive world reset; pages
  check what they load.
- The admin data page (`/admin/worlds/{slug}/journal`, labelled "data") shows
  the shared state first, then every visitor counter, declared or hidden, with
  its holders and the picked visitor's state ops, then lists every declared
  journal key and any undeclared key that still has rows, with stats from one
  aggregate query, and browses one key's rows newest first. The site
  tab holds only versions and the reset; the overview shows the room summary
  and the latest notes. The selection (`key`, `match`, `visitor`,
  `before`) is in the URL, and the page's stream renders the same selection, so
  a patch never resets what the admin picked. The stream waits a second after
  each patch, because every append publishes and the stats scan every key.
  Payloads are shown as text only.
- Clearing a key (`POST /admin/worlds/{slug}/journal/{key}/clear`) deletes its
  rows and records a `journal` event turn in one transaction, under `stateMu`
  like an append, never `mu`, and it never calls the model. The key falls back
  to match 1; rules belong to the schema and do not change, and the id sequence
  is left alone so cursors stay monotonic. A clear bumps `journalClears`, and each
  stream that has seen fewer sends `bd._resync()`, because a clear can leave
  the newest row id where it was. The client reads the feed again on a pushed
  row from an older match it has not read, which covers a stream that was down.
- A browser error is a turn, not a console line. `/worlds/{slug}/errors` records
  one `alert` turn per message per stretch, labelled as visitor-reported, and never
  triggers a turn, or a script that throws again would loop forever. The
  beacon carries the page's version; an error from a page that is no longer
  current is dropped. Refusals the page did not cause (closed match, 409, 429,
  401) resolve `append` with null and never reach the beacon.
- The seed page reads like a plain light page with a post form. Do not mention
  rewriting, AI, or the gimmick in its header, form or footer; the first post is
  the reveal. Keep the seed in the world's `000001_init.sql` and the form
  example in the system prompt in sync.
- Identity is an account in the registry: one `identities` row and one or more
  `logins` rows. A password login stores the username as `external_id` and an
  argon2id hash as `secret_hash`. Display names are separate, not unique. Posts,
  holdings and journal rows key on `identities.id`; `publicVisitor` is that id
  itself. The old visitor and name cookies are gone, and the server ignores any
  author field in model markup.
- Session cookies are split by scope. The app cookie and the play cookie have
  different names, both HttpOnly, SameSite=Lax and host-only. An app session
  lasts `APP_SESSION_TTL` (7 days). A play session lasts `PLAY_SESSION_TTL`,
  which is 0 by default and means no expiry. Every check reads the registry,
  then refuses a revoked or expired session or a disabled identity. An app
  cookie never authorizes a play route and a play cookie never authorizes an
  app route. Play sessions are minted by the handoff, not by login.
- Admin is an identity with the `ADMIN` role, on the app port; its username is
  `admin` and its identity id is all zeroes. An admin can make or
  remove another admin from `/admin/accounts`, but the zero id cannot be
  disabled or demoted. `/admin` is the world list, `/admin/accounts` and
  `/admin/invites` hold the accounts and invites, and
  `/admin/worlds/{slug}/...` one world's changesets, site and data. A world
  can be renamed from its site tab; the id and file stay, and the loaded
  runtime's row is swapped in place, so queued posts and open streams survive.
  The play port serves no admin route. There is no `ADMIN_PORT`, no `ADMIN_URL`
  redirect, and no separate admin origin. The app refuses framing
  (`frame-ancestors 'none'` or `X-Frame-Options: DENY`) and sends
  `Cross-Origin-Opener-Policy: same-origin`, so a play page cannot frame it or
  keep a window-opener reference.
- An admin can issue a one-time password reset link for an enabled account. The
  link is stored as a hash, valid for one hour, and replaced when another is
  issued. Redeeming it updates the password login, revokes every session,
  deletes the identity's handoffs, and closes its streams. The system admin is
  never resettable; use `ADMIN_PASSWORD` and a restart.
- An account can change its password from `/account` with the current password.
  The change keeps the current app session, revokes every other app, play and
  API session, deletes handoffs and outstanding reset links, and closes the
  revoked sessions' streams. The system admin uses `ADMIN_PASSWORD` and a
  restart. Password hashing stays outside the write lock; the transaction
  rechecks the app session and the verified hash before writing.
- `ADMIN_PASSWORD` is the bootstrap, not a login cookie. On every start the
  server writes an argon2id hash of it into the admin identity's password
  login, clears `disabled_at`, grants `ADMIN` when missing, moves an older
  random-id admin onto the zero id, and revokes the admin's sessions when the
  password changed. Compare by verifying the password,
  not by comparing argon2 hashes. Empty generates a password and logs it. The UI
  does not change the system admin login.
- Every state-changing app POST that authenticates by cookie needs the `csrf`
  form field, derived with an HMAC from the session and compared in constant
  time. The panel renders it into every action form, and the live stream renders
  it into fragments that carry forms (undo, heal, restore). A request
  authenticated by an API bearer token skips the check, because a script cannot
  attach an ambient cookie. Never add an `Origin` or `Sec-Fetch-*` check:
  `Referrer-Policy: no-referrer` makes browsers report `Origin: null`, and plain
  HTTP on a LAN address sends no fetch metadata at all.
- An API token is an admin identity's `sessions` row with `scope = 'api'`, about
  32 random bytes, stored as a hash and shown once. It is revocable in one
  update. Send it only as `Authorization: Bearer <token>`, never as a query
  parameter or a form field. It works on the app port and is refused on the play
  port. There is no `X-Admin-Token` and no password-as-token.
- Pressing enter is an app POST with CSRF to `POST /worlds/{slug}/play`, the
  only route that mints a code. It mints a one-time code bound to the identity
  and the world, valid for `HANDOFF_TTL`. The play port exchanges the code for
  a play session, redirects to `/worlds/{slug}`, and drops the code from the
  URL. The code is single-use.
- Without a play session, a play request gets the gate page and
  `/worlds/{slug}/live` answers 204 so Datastar stops retrying. Revoking an
  identity revokes its sessions and cancels its open streams through every
  loaded world's hub, not just one. Revoking one session affects one browser.
- The daily token budget is charged in model tokens per UTC day. `usage` lives
  in the registry and is written after the world commit, not in the world
  finish transaction, because one transaction cannot span two SQLite files. The
  post check refuses over-budget posts with 429 reason `budget` and stores
  nothing. A batch splits its tokens evenly across its distinct identities; the
  global total takes the whole amount. Admin turns are never charged or
  refused. A running turn may overshoot by one turn per running world.
  `GET /worlds/{slug}/budget` reports `{used, limit}`. Both budgets are also
  admin settings (settings tab) that override the env values and are read per
  post check; a stored 0 is unlimited and wins over a nonzero env value. A
  budget refusal never goes to the error beacon.
- Admin pages and actions answer Datastar with `#admin-body` patched in place
  (a plain request renders the whole page), so no redirect needs a secret. Each
  page opens its own stream for its own panels. A turn's conversation is stored
  whole when it finishes (a running turn saves only the prompt and its rounds,
  for crashes), so the changesets page shows the running turn from memory: the
  prompt and every finished round in full as `ChangesetRunner.OnMessage` hears
  them, and the round being written as `#admin-draft`, which `OnDraft` fills chunk by
  chunk. A draft publishes `topicDraft` at most every 100 ms and patches only
  `#admin-draft` and the status card, never the whole inspector; the card names
  the phase (waiting, thinking, replying, writing a call, running its tools).
  Play streams do not subscribe to it. The stored turn replaces the live view
  when it lands, and a held turn that was running gets that one last patch: its
  mount carries `live=1`, so the patch also lands when the turn finished before
  the stream connected. `runState` rides on the public `/version` JSON, so its
  messages and draft never marshal.
- Changesets from posts run in the background through each world's worker, which
  coalesces a burst into one rewrite; admin changesets stay synchronous so the
  flash message works. The world's `h.mu` serializes both, the worker takes it
  before draining pending, and the timeout starts after the lock. Reset therefore
  cannot run a batch of posts it just deleted. `MODEL_CONCURRENCY` caps turns
  running at once across every loaded world. Tests wait for the version or run
  to land. The pending queue is kept in post id order, because a request stores
  its post before it queues it and two can arrive crossed; the batch cap keeps
  the newest `maxBatchPosts` ids. Posts beyond the cap are not triggers, but
  they stay in the room log, so the model still reads them, clipped. The
  changesets table lists every queued post as its own row under one batch row
  (they run as one turn), marks the ones past the cap `history`, and lists each
  waiting admin instruction on its own row with the sending admin. A queued
  post opens a detail under the table through `?queued=<post id>`, which is in
  the URL so the stream keeps it. The detail is resolved against the world
  each time: queued, included in a turn (`turn_triggers`), stored but never
  queued, or gone. It never predicts the prompt, which is built when the turn
  starts.
- Skills are how-tos the model reads with `load_skill(name)`, registered in
  `skills/skills.go`. A body is only ever a tool result: never in the room
  log, the page or the system prompt. A turn loads each skill once; a second
  load points back at the first result. A skill load is not an edit and does
  not end the turn, so the system prompt has the model send its loads in one
  response of their own, then edit. The skills are `controls`, `feel`, `audio`,
  `space`, `entities`, `paths`, `random`, `canvas`, `characters` and `economy`
  (ten in all); each teaches
  general technique, never one world's game. Each holds one script block
  that its `*_test.go` runs; change both together.
- A model error must leave the current version alone. `Changed` is forced false
  and no version row is written, but the turn is still recorded with its error.
- Restore copies an old version forward as a new row. History stays immutable.
- A retry of an errored turn is a new turn, never an edit of the failed row. An
  admin instruction is retried from its stored `body`; a post-triggered turn
  retries the posts in `turn_triggers`, the ids stored when the turn was
  reserved, in the same transaction as the turn. The range of ids between two
  turns proves nothing: an admin turn can take the lock between a post and the
  turn that answers it. A retry stores the same trigger ids, so a retry of a
  retry reads them directly. A crash can leave no stored prompt, so the posts
  are read back from the table rather than parsed out of the messages.
- Heal puts the seed page back by copying it forward as a new row and
  recording a heal turn. In that world it keeps posts and the webmaster's notes,
  clears shared state and the journal in the same transaction as that version,
  takes `h.mu`, and never calls the model. Only the admin panel heals: a quiet
  world keeps its page however long it sits.
- Reset is the one destructive action, and it touches one world file only. It
  keeps the oldest version, deletes every turn (posts, changesets, events,
  notes) with the compacted summaries, later versions, shared state, holdings,
  state ops and journal, and rewinds the world's id sequences. The registry is
  never reset: identities, sessions, invites, roles, usage and other worlds
  survive, so an old play session still works. It cancels that world's turn in
  flight and drops its queue before it takes `h.mu`, so it never waits on a
  model call and cannot race a changeset. Posts that arrive during the reset
  stay queued and run after it.
- A world is created in three steps: insert the registry row with
  `status = 'creating'`, create `<WORLDS_DIR>/<id>.db` and run its migrations,
  then set `status = 'ready'`. On start, finish or remove rows still `creating`
  or `deleting` together with their files. A delete sets `status = 'deleting'`,
  refuses new turns and plays, drains the world's worker and closes its streams,
  closes the database, removes the file and its `-wal` and `-shm`, then deletes
  the registry row.
- Any active identity can create a shared world from the lobby while creation
  is open. `worlds.Create` applies the registry setting and refuses members
  with `ErrWorldCreationClosed` when closed. Admins always create. The lobby
  posts to `/worlds`, the admin panel to `/admin/worlds`, through one creation
  path. `/admin/worlds/creation` changes the policy, which starts open and
  survives restarts. The admin list identifies creators by display name and
  username. Creation grants no management rights: rename, reset, heal, delete
  and model instructions stay admin-only.
- Open an existing world with `mode=rw`, never `rwc`, so a request after a
  delete cannot rebuild an orphan file. Migrations run on every open, each file
  keeps its own `goose_db_version`, and a world that sat idle catches up when it
  opens. An idle world has no subscribers, no queued posts and no running turn.
  Closing it drains the worker and its streams before the database closes.
  `WORLD_IDLE_TIMEOUT` controls the unload.
- Open the registry and every world file with `_txlock=immediate`, or start
  each write transaction with a write, because a deferred read-then-write can
  fail `SQLITE_BUSY_SNAPSHOT` without waiting; on a world that showed up as
  failed state ops and a 429 wall on an idle page. Times are text in the existing format
  (`strftime('%Y-%m-%dT%H:%M:%fZ')`). Ids are 128-bit random hex generated in
  Go; the registry has no autoincrement ids. World `turns.id` keeps its
  sequence because it is the conversation order.
- Invite redemption is one transaction whose first statement is the conditional
  `UPDATE invites SET uses = uses + 1 ...`; exactly one affected row is
  required. Then insert the identity, its password login and the first app
  session. A taken username rolls the use back with it. Failures show one
  message whether the code is unknown, expired, used up or revoked. `GET` never
  spends a use. Revoking an invite stops future redemptions only.
- There is no email, no login or HTTP rate limit and no audit log; the only
  limits are the per-visitor cooldown on state writes, plus the journal burst
  allowance. A post is never throttled: the worker coalesces a burst into one
  turn, and the daily token budget limits the cost. Regular application logs only. A public deployment
  puts the app and the play page on subdomains of one registrable domain over
  HTTPS. Secure cookie mode, which names both cookies `__Host-*` and reads only
  the prefixed name, is on when `TLS_CERT_FILE` is set or both `APP_URL` and
  `PLAY_URL` are `https`; one https URL beside a plain or empty one is a
  startup error. In that mode the play page cannot write or shadow the app
  cookie; LAN, one host over plain HTTP, keeps the plain names and has no such
  boundary.

## Frontend

The stack is templ + Datastar: render on the server and send HTML or signals
over SSE, with Datastar attributes doing the wiring. Client JavaScript is the
exception, only where the browser has to do the work itself. Before writing a
script, ask whether the server can render it and an attribute can trigger it.

The play page is assembled in Go (`lib/webmaster/site.go`), not templ. The
app pages and both admins are templ with tailwind classes (the files are in
the `web/pages` line of the map above); `web/pages/admin_view.go` turns
stored turns into what it shows. The user message in `turns.messages`
carries `sections`, byte offsets that tile the prompt, written by the same
builder that writes the prompt, so the inspector shows each part exactly as
the model read it. Charts are plain CSS bars. `web/build.ts` bundles every
`.ts` file in a `web/` subdirectory into `static/page-files/`;
`web/components/formatted-integer-input.ts` is one, loaded by the back
office shell in `web/pages/app.templ`. `web/pages/*.templ` is the place for
code-owned UI. Times render server-side in UTC inside
`<time data-bd-time datetime>`, and a code-owned script
(`lib/webmaster/localtime.go`, in every shell and in `SiteDoc`) rewrites the
text into the visitor's zone and locale, including after a Datastar patch or a
new post. `data-when` on a post stays the UTC text page scripts read.

## Local model setup

- Mock model: `task dev.mock-llm` on `localhost:6701`, model id `mock-model`.
  Keywords pick themes: `matrix`, `pink`/`cute`, `brutalist`/`concrete`;
  `mocknoop` and `mockfail` test the no-op and error
  paths. `mockskill` loads the controls skill in its first round.
  `mockwallet` declares two visitor counters and a recipe and ships a purse
  page that earns, trades and lists the top holders.
  `mockreply` keeps the page and posts a reply in the room.
  `mocksay` says a line first, then appends a CSS rule and replies again.
  `mockedit` appends one CSS rule, `mockpatch` replaces the default
  theme's accent, and `mockbadedit` sends an edit that misses, so the `done`
  next to it is deferred. Each sends the edit and `done` in one response.
  A streamed request gets the same reply cut into small chunks with a short
  line of reasoning first (`mockllm.Streamed`; test fakes that write a whole
  completion wrap themselves in it). `task dev.mock-llm` pauses 15 ms per
  chunk so a turn is slow enough to watch; tests use no pause.
  The mock reports rough usage, four request bytes per prompt token with the
  system message counted as cached, so the admin charts have numbers.
- Each changeset round logs `Changeset round finished` with its time, time to
  the first token, prompt,
  cached and completion tokens, the size of the reply and the reasoning, its
  `finish_reason`, the tools it called, how many were rejected, one clipped
  `outcome` line per call, and the `done_deferred` reason when a done was
  pushed back. The same stats are stored on each assistant message in
  `turns.messages`. `Changeset finished` sums
  the changeset: rounds, the done round, whether done was called at all, a
  done-only last round, rejections, truncated rounds, the cached ratio, the
  summary, notes, log and page sizes in runes, compaction time, and for posts
  the queue wait and the time from post to version. A changeset that runs out
  of rounds without done logs `Changeset ended without done` with the round
  budget, the reason and the last round's outcomes. The reason names what
  actually stopped the loop: the output cap, a round with no tool call, an
  empty choice list, or the round budget.
- Real model: override `OPENAI_BASE_URL` and `OPENAI_MODEL`. A model that
  supports OpenAI-style tool calls is required. Put the key in `OPENAI_API_KEY`,
  usually via `.env` (gitignored, `.env.example` is the template, loaded by the
  Taskfile). The server reads only the process environment; shell variables win
  over Taskfile values, which win over `.env`. OpenCode Go also gets a generated
  `x-opencode-session` header; pin it with `OPENCODE_SESSION_ID`. Reasoning
  models take `OPENAI_REASONING_EFFORT`.
- The dev server defaults are in `Taskfile.yml`; `APP_PORT=6930`,
  `PLAY_PORT=6932`, live reload proxy `6931` targeting the app port.
