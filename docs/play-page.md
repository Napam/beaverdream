# The play page

What the browser gets: the document shell, posts, the live stream, the
progress popup, shared state, visitor counters, the journal, browser saves and
the error beacon. The document is built in `lib/webmaster/site.go`; see
[architecture.md](architecture.md) for the rest of the file map.

## The document

- There is no sandbox. `webmaster.SiteDoc` is the document: the model's HTML,
  CSS and JavaScript run as the page. Do not reintroduce an iframe or strip
  scripts; sabotage is the point. Post bodies stay escaped.
- The only fixed markup is the document shell, the import map that gives
  `three` and `three/addons` to three.js 0.187 and `zzfx` to ZzFX 1.4.0 (both
  vendored in `web/vendor`), `beaverdream/<name>` to each built-in page
  library, Datastar and the live stream mount, the live script, the `bd-posts`
  container, the `bd-state` JSON tag, the small account link, and the busy
  spinner.
- The spinner is inline-styled and patched by the stream while a rewrite is
  queued or running, so a model stylesheet cannot move or hide it.
- `BaseCSS` styles only code-owned markup (posts, the account link) and the
  color variables; the seed's layout lives in the seed's own stylesheet.
- The account link is fixed in the bottom right corner, so it adds no height to
  a full-screen page and stays above a full-screen canvas. The top left corner
  belongs to the progress button. The page's CSS can restyle or move
  `.beaver-id`.
- The server replaces `{{name}}` in the model's html with the escaped display
  name, and puts the same name on `<html data-name="...">` so model scripts can
  personalize in the browser.
- The post form is model markup: the system prompt gives it the exact method,
  action and field names. Do not reintroduce a code-owned composer; a broken
  form is a valid outcome.
- Everyone sees the same page. Personalization happens in the browser: the
  server fills `{{name}}` and `<html data-name>` from the play session's
  identity, and the prompt tells the model to branch on
  `document.documentElement.dataset.name` in a script. The page is one shared
  document; only holdings, `$mine` and journal rows are per identity.

### The seed page

The seed page reads like a plain light page with a post form. Do not mention
rewriting, AI, or the gimmick in its header, form or footer; the first post is
the reveal. Keep the seed in the world's `000001_init.sql` and the form example
in the system prompt in sync.

### Built-in page modules

- `beaverdream/net`, `beaverdream/random`, `beaverdream/paths`,
  `beaverdream/space`, `beaverdream/canvas`, `beaverdream/characters`,
  `beaverdream/audio`, `beaverdream/feel`, `beaverdream/controls` and
  `beaverdream/entities` are opt-in ES modules. The source is
  `web/assets/bd/<name>.mjs`, and the production URL carries the content hash.
- The import map always holds an entry for each, but an entry fetches nothing.
  A page imports a factory and calls it; that call starts the feeds, input or
  loop it needs. A module adds no global, and it reads `bd`, the document and
  timers when constructed, so two tabs stay independent.
- Keep setup, input handlers and the frame loop together in the module script.
  Its names are private: wire buttons there with `addEventListener`.
- The library hands back the page's own look. `characterKit` falls back to
  neutral gray shapes with no outline or extras, and `createMusic` ships the
  player and instrument rows, not a song; the page supplies palette, art and
  the song data.
- `createEffects` can settle a body before its first hit; missing spring and
  flash fields start at zero. In 3D, apply the shake roll with `camera.rotateZ`
  after aiming the camera with `lookAt` each frame.
- The module and its import path are a contract. A deploy fixes a module for
  the next load, an open tab keeps what it loaded, and saved rows and names
  keep their shape under the same import.
- A page that still copies a helper into its own script keeps working. Only an
  explicit edit moves it to the module.

## Posts

- Posts stay server markup; the model places them, it does not render them.
  Each `article.post` carries escaped `data-id`, `data-kind`,
  `data-author-id` and `data-when` for page scripts. `data-author-id` holds the
  identity id; `data-author` is emitted beside it for one release, so a page
  cached before the rename keeps working, then it goes.
- A reply gets `data-kind="reply"` and the class `post-webmaster` from its
  kind, never from its author name, since a visitor may call themselves
  webmaster.
- The prompt tells the model to position the articles inside `#bd-posts` (it
  has `display:contents`), never move them out or rebuild them, and never put
  visitor text through `innerHTML`.
- Do not add a parallel post data API: it would be a second source of truth
  and its copies would repeat the `#pN` ids.

## The live stream

- The read side is one Datastar stream per open page,
  `GET /worlds/{slug}/live`. Commands (`POST /worlds/{slug}/posts`,
  `/worlds/{slug}/state/{key}`, `/worlds/{slug}/journal/{key}`, every admin
  action, the worker) write the world file and then publish a topic.
- Topics are a bitmask: posts, site, busy, state, journal, presence, and turns
  for the admin panel. Every stream re-reads the parts its page is missing and
  pushes them; a subscriber coalesces a burst into one sync, so the hub never
  blocks and never drops.
- Presence is a topic of its own. Every play page with the live stream open
  adds its visitor id, several tabs of one visitor count once, and admin and
  progress streams never count. The roster is in first-join order and keeps
  a visitor for 20 seconds after their last stream closes. Reconnecting in
  that time keeps their place. A new arrival or an expired grace pushes the
  roster to each stream. The page config seeds the same list. The oldest
  open stream holds the host grant and hands it off when it closes, even
  while that visitor is still on the roster.
- The page holds its cursor as the `_bd` signal (`version`, `post`, `journal`)
  and the stream patches it as it pushes, so a reconnect resumes from what the
  page already shows and gets nothing twice.
- New posts are patched into `#bd-posts`: a prepend, or an inner replace when
  the page is more than one batch behind or a reset rewound the ids. A new
  post never reloads the page. The client drops a post id the page already
  shows, so a reconnect cannot double a prepend. `bdLive.posts` emits
  `beaverdream:post` with `mode` (`prepend` or `replace`) and the patched
  `ids`, so a script that places posts knows which ones to place.
- A stylesheet-only change patches `<style id="bd-css">` and calls
  `bdLive.css`; anything else calls `bdLive.reload`, which waits until the
  visitor stops typing or pressing keys (a 1.5 s quiet window, capped at 15 s
  from the first wait), then saves the draft and reading position first.
- Shared state arrives as the `$shared` signal, journal rows through
  `bd._rows`, the spinner through `#bd-busy`, and the cursor is patched last.
  A markup reload leaves the version cursor old until the page navigates, so a
  stream that dies during the typing wait asks for the reload again.
- A cursor version of 0 adopts the current version instead of reloading, or a
  page that connected without one would reload forever.
- A stream without a name answers 204, which tells Datastar to stop retrying.
  Datastar commands answer 204 and never a redirect, because Datastar follows
  a redirect and would patch the page into the document. A plain form post
  still gets 303.
- `/version` stays as a plain JSON read for tools and tests; nothing polls it.

## Progress popup

- Progress never rides the live stream. The popup is code-owned in `site.go`
  (markup in `progress_popup.go`): a button that is always visible (the
  spinner turns in it while a rewrite runs, a checkmark when idle, a muted
  cross after a failed turn), one dark look whatever the color scheme, and a
  panel with the running turn's rounds and the last few finished turns.
- Model CSS must not be able to hide or move the spinner, the button or the
  panel: their colors and pointer events are inline literals, not custom
  properties a page can set.
- Opening is the only way a page learns anything about a turn: a closed popup
  means no request, no subscription and no ticker, and the open stream sends
  only its own flag.
- An open popup stays open until the player closes it (button, Escape, outside
  click): a finished turn, a reload or form post (the flag is kept in the
  tab's sessionStorage and reopens the panel at load) and a button patch never
  close it.

### What the popup may show

A coarse phase, the poster names, the queue size, the `say` text and the
`done` reply, the tail of the live round's reasoning (in-memory draft only,
never from a finished round), and, when a finished non-admin turn is opened,
its stored error else the `said` line of a changed or kept turn. Links and
key-like tokens are replaced (the live reasoning gets the same), whitespace
collapsed and the length capped.

Never notes, page source, tool arguments, results or waiting instruction text.
An admin viewer's panel also links the world's admin page; nobody else's does.
An admin turn shows its phase only: no names, reasoning or reason, and its row
cannot open. A stop shows its label only.

The server builds one bounded public projection per run-state change under
`liveMu` and hands every subscriber that cached copy. Finished rounds cache
only their public label and say/reply text; only `say` and `done` arguments
are parsed for public speech, and the full draft stays available to the admin
inspector. The redacted reasoning tail is computed outside `liveMu` from an
immutable snapshot, cached until the reasoning changes, and published only if
that snapshot is still current.

### Retry from the popup

After a failed post turn the popup offers Retry. It requeues the failed turn's
stored trigger posts through the same path as the admin retry, so the worker,
`MODEL_CONCURRENCY` and the daily budget apply.

- It acts only when the newest finished turn failed and nothing runs or waits,
  checked in the same lock as the queueing (a second click gets 409).
- It refuses a click for an older failure than the button was drawn for (that
  check is in the same lock too).
- It counts an admin retry as work from the moment it waits for the changeset
  lock.
- It refuses a failed admin instruction with 403.
- It checks the budget of the turn's posters, who are the ones charged, and
  never posts to the room. It reads the effective budget once for the batch;
  an over-budget poster gets 429, while a budget-check error returns 500
  `could not retry` and queues nothing.

## Shared state

Shared state is model-declared and server-applied. Only keys in the current
version's `state_schema` are writable, values pass through `CleanStateValue`,
and the ops are fixed (counter, list, choice). Writes are serialized and
cooled down per identity and key (the play session's identity, never a fresh
id). Do not let visitors create keys or store raw HTML. Reset and heal clear
the shared values; restores keep them and take the old schema.

## Visitor counters and recipes

- A counter with `scope: "visitor"` is a whole-number count each visitor owns,
  and a `recipe` entry in the same schema map trades visitor counts. Keys and
  recipes share `maxStateKeys`.
- `SetState` branches on the current schema: a global key takes its op, a
  visitor counter takes `add=N` or `spend=N` and never the global +1, and a
  recipe trades.
- A visitor op runs in one transaction under `stateMu`: costs must be held,
  gains stay under `max` and the rolling-hour `per_hour`, and any miss rolls
  back everything and stores nothing. A visitor op without a play session is
  refused.
- Refusals carry a reason (`short`, `full`, `cap`, `slow`, `gone`, `bad`) and
  keep their real status; Datastar only patches a 200, so success is 204 to
  Datastar and JSON to a fetch.
- Cheating is accepted: the server keeps counts valid, not honest, and the
  prompt says so, because the page decides what earns.
- Holdings and one op go up to 1e12 (`MaxVisitorHolding`, `MaxVisitorAmount`,
  `MaxVisitorPerHour`). An omitted `per_hour` means no hour cap.

### Earn

- A visitor counter takes `earn`: producer counters to whole units per second
  for each unit held (up to 8 producers, rate 1 to 1e9), and `earn_hours`, the
  window of income an absent visitor is credited (default 8, at most 24).
- Income is integrated from the declared rates and
  `state_holdings.settled_at`, and capped by the key's `max`. Every visitor op
  settles first, inside its transaction, so buying a producer pays the old
  rate up to that moment and the new rate only after it. A key with no row
  gets a zero-amount row at the first op, so a producer bought in that op
  earns from its purchase.
- Settled income is logged as a `state_ops` row with op `earn`, which
  `per_hour` ignores, so passive income never counts against the hour cap.
- Reads (`$mine`, `$tops`, the admin data page) compute the effective amount
  from the same formula and never write. Earn top lists are cached for one
  second.

### Growth and trades

- A recipe takes `growth` (1.0 to 2.0): the price of each unit is
  `ceil(base * growth^held)`, clamped to the holding limit, where `held` is the
  visitor's holding of the recipe's one gain key (`RecipePrice`,
  `RecipeTotal`). A recipe with `growth` must gain exactly 1 of that key, so
  unit i of a trade costs the price at `held + i`.
- That key cannot have `earn`: the page's live count moves with income between
  pushes while the server prices from the settled holding, so the schema is
  rejected.
- `POST /worlds/{slug}/state/{recipe}?n=1..100` runs the trade n times, all or
  nothing.
- The schema is rejected when a recipe's base cost is above a key's `max`, or
  above its `per_hour` when that key has no `earn`, because nobody could ever
  afford it.
- Each page also gets `$mineAt` (server unix ms when `$mine` was computed) and
  `$rates` (units per second of each earn key), pushed with `$mine`, so the
  page can show a count that moves between pushes.

### Holdings

- Holdings belong to the key's name, not to a schema. They survive every
  rewrite, heal and restore; a schema that omits a key hides it, and declaring
  the name again as a visitor counter brings it back. The current schema
  always wins, so a hidden name reused as a shared counter is just that.
- Only reset and the admin's clear key delete holdings, and a clear is a
  `state` event turn.
- Visitor counters stay out of `$shared`, `bd-state` and
  `GET /worlds/{slug}/state`. Each page gets its own `$mine` and everyone's
  `$tops` (top 10, `id` = `publicVisitor`, the page's `bd.visitor`, the
  identity id), seeded on the first render and pushed by its stream, which
  reads the play session's identity without drawing a cookie.
- Only the stream writes `$mine` and `$tops`: an op's answer can be older than
  a push from another tab. A push sends `null` for a key the schema dropped,
  since Datastar merges patches, and a new version pushes the state signals
  too. The top lists are cached per holdings write, so a burst of ops runs the
  query once, not once per stream.

### `bd.state`

- `bd.state` in the code-owned runtime keeps a FIFO queue with one request in
  flight, spaced 260 ms apart per key, just above the server's 250 ms
  cooldown, so a burst of clicks does not turn into `slow` refusals.
- Waiting `add`s to one key merge into one request (nothing that touches the
  key may stand between them), and `add(n)` with n below 1 resolves ok with no
  request.
- Each call resolves `{ok, mine}` or `{ok: false, reason}`, aborts after 10 s
  as `slow`, and never sends a refusal to the error beacon.
- `bd.state.live(key)` is the last pushed count plus the income since
  `$mineAt`, on the server's clock; `price(recipe, n)` is the cost of n trades
  from live holdings, the same sum as `RecipeTotal`, and `trade(recipe, n)`
  sends `?n=`. The config carries the `recipes` so the runtime can price them.
- `bd.now()` is the server's clock in unix ms: `Date.now()` plus the offset
  from the last `$mineAt`, or the device clock until the first one lands.
  Journal rows carry `row.ms` on the same clock, so a page compares those and
  never parses `row.at` or reads the device clock.
- `bd.here()` is the visitor roster, oldest join first, always including this
  page's visitor. Switching tabs, reloading or a brief screen lock keeps a
  visitor in the roster for up to 20 seconds after their last stream closes.
  A change dispatches `beaverdream:here` on window with `detail.here`.
- `bd.host()` is true only on the one page with the host grant. The server
  grants it to the oldest open stream, so two tabs of one visitor hold one
  roster place and only one of them simulates. A grant change, or a roster
  change, dispatches `beaverdream:here` with `detail.host` too. A page whose
  live stream drops, or whose tab is hidden (the stream closes and reopens),
  drops the grant at once, so no page simulates beside the server's next
  host. The grant is a lease: the server renews it every 5 s, and a page
  drops it after 15 s without a renewal, so a half-open stream cannot keep
  simulating. The server times out blocked stream writes after 10 s and
  passes the grant to the next live stream. A write already in flight during
  a handoff may still land; pages resume from the newest snapshot.

## Journal

- The journal is the model's one flexible store and the server never reads a
  payload. Rows are append-only, grouped by a model-declared key, and carry
  the browser's opaque visitor id plus the match and rules numbers.
- A `latest` key replaces the visitor's earlier row of the same match inside
  the append's transaction, so each visitor keeps one row there. An open feed
  replaces that visitor's row too, on load and on every live append, so an open
  tab and a reloaded one fold the same visitors.
- An `items` key holds what players make (drawings, buildings, levels). Every
  append names an `item` (`ValidJournalItem`: 1 to 64 safe characters) and
  replaces that item's row, whoever wrote it, in the same transaction. The key
  is never trimmed, on the server or in an open feed. At `max` items a new one
  is refused with 422, `full` to the page, and replacing still works. It has
  no matches, so no visitor can hide the others' work.
- Row size depends on the key. An ordinary row holds at most
  `maxJournalPayload` (2048) bytes of payload text. A row of an items key holds
  `maxItemPayload` (128 KB), so a whole thing is one row and a save is one
  write. The webmaster compresses big data in the browser (the journal skill
  has the recipe) and splits one thing over several items only past that
  limit, which is not atomic. An items key also holds at most `MaxItemsBytes`
  (8 MB) of payload in all. The append sums the key's payload bytes in its
  transaction, counting the new row in place of the one it replaces. A new
  item, or a replacement that grows, past the total is refused 422 `full`,
  like a key at `max`. A replacement that is the same size or smaller always
  works. A read returns the whole key, so a full key is a read of about 8 MB.
- Large rows reach three more places. The request body limit
  (`maxJournalBody`) is the largest row plus its envelope. A live push stops at
  `liveJournalBytes` of payload as well as at `liveJournalBatch` rows, and a
  page that is further behind reads its feeds again. The data page reads each
  payload cut to 2048 characters with its size in bytes. The prompt shows a
  payload longer than an ordinary row as its size and first characters.
- Stored rows limit what a schema write can do. `items` cannot change once a
  key has rows, an items key with rows cannot raise its rules, and it cannot
  be `latest`. Raising an ordinary key's rules reports how many rows the page
  stops seeing. Every version write (turn, publish, restore, undo, heal) goes
  through `insertVersion`, which makes the schema agree with the rows
  (`FitJournalSchema`): a restored version cannot make an items key trim or
  hide them, though a version that lacks the key does not show it. The trim
  query also skips any row with an item.
- An items key's `max` never goes below its stored item count. When a turn's
  schema is changed to fit rows written while it ran, the same transaction
  records a `journal` turn naming the key, which the webmaster reads in the
  room log. A restore or undo records the same.
- An append reads the schema inside its write transaction, so it follows the
  version that is current when the row lands.
- Heal keeps items rows and clears the other rows. Its room log line names
  the kept keys, so the webmaster can declare them again, and open tabs read
  their feeds again. Clearing a key and a world
  reset delete items too.
- Every row a page gets (read, push, append answer) carries `name`, the
  writer's current display name, or `someone` for a missing, disabled or
  unnamed identity. It is not stored. Names are cached per world for
  `journalNameTTL`, so a rename reaches rows delivered after about a minute.
  Rows an open tab already holds keep the old name until it reads the feed
  again, as on a reload. `createNet` passes
  it to `drawPeer(id, pose, self, name)`.
- Only keys in the current version's `journal_schema` are writable; visitors
  cannot create keys. Every declared key must be opened by a
  `bd.journal("key")` call in the page (the bare word in prose does not
  count), and `done` defers when a change leaves a key newly unopened, because
  its rows would be unreachable.
- A rules number belongs to the reducer that wrote rows under it: the page
  holds the rules its code was written for and sends them with every append,
  the server refuses a mismatch with 409, and a mismatch anywhere reloads the
  page, never just the feed. A rules bump in `set_journal_schema` skips past
  every number stored rows carry, declared key or not.
- A feed reads its rows once, and retries a failed first read once. The
  runtime starts that read at load and `start()` uses it, then the stream
  pushes every new row after that, so nothing polls.
- Outside items keys, the feed keeps the same newest `max` rows the server
  trims to, so a reloaded tab and a long-open tab fold the same history. It
  folds a burst once per frame. A hidden tab renders on a timer, because it
  parks animation frames.
- Every row carries `ms`, its `at` parsed to server unix ms, whether it came
  from a read, a push or the append's answer. Compare it with `bd.now()` for
  clock skew; never parse `at` or use `Date.now()` with a row time.
- The client runtime is code-owned: it owns the append, the fold, the row
  window, the match and rules handling and the error reports. The model writes
  `reduce`, `render`, its send cadence and when to offer the next match, so
  those are the parts a bad page can get wrong.
- `createNet` from `beaverdream/net` restores the visitor on the first moves
  render and owns the send cadence, including a timer heartbeat when the tab is
  hidden. It passes the newest raw own row as `spawn(me, ownRow)` for migration
  even if the row lacks a placeable pose. It copies the starting pose; update
  `net.me` or call `net.pose(x, y)` after construction. Only the host steps shared
  actors; a returned array replaces the host list. Guests draw the fields
  returned by `snap`, easing positions toward the snapshot. Only a new host
  runs `load` to restore the simulation. An empty actor list only writes a
  snapshot to clear an earlier non-empty one. The board can
  validate moves in row order, including `net.unset(key)` with an `undefined`
  value for the `accept` hook. Set and unset can write once `boardFeed.loaded`
  is true, including before the first fold. Accepted deletions survive
  compaction. The optional rounds feed accepts one start per match and folds
  host-written departures.
- The `refused` hook gets the feed's journal key for a refused write, or the
  key with `-full` appended for an oversized payload. A change that would
  grow a board too big to snapshot reports `board-full`.
- The log is public, so the reducer, not the server, rejects illegal rows.

### Clearing a key

Clearing a key (`POST /admin/worlds/{slug}/journal/{key}/clear`) deletes its
rows and records a `journal` event turn in one transaction, under `stateMu`
like an append, never `mu`, and it never calls the model. The key falls back
to match 1; rules belong to the schema and do not change, and the id sequence
is left alone so cursors stay monotonic. A clear bumps `journalClears`, and
each stream that has seen fewer sends `bd._resync()`, because a clear can leave
the newest row id where it was. The client reads the feed again on a pushed
row from an older match it has not read, which covers a stream that was down.

## Browser saves

- `bd.save(name, value)` and `bd.load(name, fallback)` in the code-owned
  runtime are the browser store: JSON under `bd:<world-id>:save:` in
  localStorage, at most `maxSaveLen` characters a name.
- A save lands in memory at once and reaches storage on a 500 ms timer and on
  `pagehide` or a hidden tab, so a page can save every frame.
- They never throw: storage that throws keeps the memory copy, a stored value
  that does not parse loads as the fallback, and a value that is not JSON or
  is too long is refused and reported once per name.
- The prompt has the model save what a reload would lose (position, camera,
  picks, settings) and restore it, unasked; it forbids touching localStorage
  directly. `createNet` restores from the viewer's newest motion row, then the
  save, then the fixed spawn.
- Save names are namespaced by the world id, not the slug, so a reused slug
  does not load a deleted world's saves. Saves outlive world reset; pages
  check what they load.

## Error beacon

A browser error is a turn, not a console line. `/worlds/{slug}/errors` records
one `alert` turn per message per visitor per stretch, labelled as
visitor-reported, and caps the burst. The beacon carries the page's version,
and the report also stores that page's creation stamp: an error from a page
that is no longer current is dropped, and a reset that reuses the id cannot
fold an old report into the new page. Two different visitors
reporting the same message on the current page start one repair turn on
their own, with the instruction the admin fix button sends. The turn is
authored `browser alert` and costs no player budget; its stored origin, not the
author name a person can choose, marks it as a repair. One visitor repeating the
same error is one source, and a report with no version stays diagnostic. The
database holds the once-per-page rule: a page that already had a repair gets no
second one, and a page a repair wrote gets none at all, so a broken fix goes to
the admin card instead of another model turn. A world also gets at most three
automatic repairs per UTC day, which bounds the server's unmetered spend no
matter how many accounts report. The trust model is invite-gated reporters,
two distinct visitors on the same page, one repair per page, and three per
world per UTC day. A reset clears that history, and
an idle unload or restart does not forget it. The repair queues behind the
worker, admin work goes first, and the repair is dropped when the page it named
was replaced before its turn started. Refusals the page did not cause (closed
match, 409, 429, 401) resolve
`append` with null and never reach the beacon. Each report
carries the error message plus the top two stack frame names, so the admin
card can show where the page broke; a cross-origin script error arrives
with neither, and the browser's generic "Script error." is all there is.
An alert bumps only the open count: it does not move the lobby card's
last-turn time, which stays when the last changeset finished (the changesets
page stamps turn start times, so a long turn reads earlier there).

The lobby card shows the open count as an "N alerts" chip and the
back-office card as "N alerts open". For an admin it links to the alerts card at the top of that world's
admin overview: the reports against the current page grouped by message,
with counts and first and last times, and a fix button per group that sends
the message to the model as an admin instruction. Shipping a new page
version clears the count; there is no dismiss, because the reports stay in
the version stats the next prompt reads.

## Admin data page

The admin data page (`/admin/worlds/{slug}/journal`, labelled "data") shows the
shared state first, then every visitor counter, declared or hidden, with its
holders and the picked visitor's state ops, then lists every declared journal
key and any undeclared key that still has rows, with stats from one aggregate
query, and browses one key's rows newest first. Payloads are shown as text
only.

The selection (`key`, `match`, `visitor`, `before`) is in the URL, and the
page's stream renders the same selection, so a patch never resets what the
admin picked. The stream waits a second after each patch, because every append
publishes and the stats scan every key.

The site tab holds only versions and the reset; the overview shows the room
summary and the latest notes, with the open browser alerts card first when
the current page has any.
