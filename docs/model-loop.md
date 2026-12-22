# The model loop

How a changeset turn runs: reservation, the prompt, tools, streaming, the
room log, compaction, retries and the queue. The code is in `lib/webmaster`
(the loop and prompt) and `cmd/serve/handlers` (the run path, queue and
budget); see [architecture.md](architecture.md) for the file map.

## Turn lifecycle

- The changeset turn is reserved before its prompt is built, with
  `status = 'running'`. That id separates what the turn saw from posts that
  arrived while it ran: those get higher ids and appear after it in the next
  log.
- When the turn finishes, the version (if any) and the finished turn are
  written in one transaction.
- A crash leaves a running turn; `New` marks it as an error so it is never
  resumed as a live turn. While it runs, the prompt is saved at once and the
  transcript is checkpointed every five assistant rounds, for crashes; the
  finish transaction stores the full conversation. Failing a turn keeps its
  saved messages, so the admin sees what a crashed turn read and did. A failed
  turn with no saved prompt shows the posts it answered, read back from
  `turns` the way a retry reads them.
- Keeping the page is a real turn. `done` with no edits writes no version and
  records `status = 'kept'`; no `done` at all records `silent`. Do not reject
  a no-op: the plain-world rule lives in the prompt, not in code.
- A model error leaves the current version alone. `Changed` is forced false
  and no version row is written, but the turn is still recorded with its
  error. Five broken-argument rounds in a turn, a stall streak of three, a
  prose-only reply cut off by the output cap, a cut-off tool call with no
  repair round left, and a stream with no choice at all are failed turns:
  staged edits and any deferred reply are discarded while the transcript stays
  in the record. Intentional no-ops and ordinary round-budget endings stay
  separate.
- Heal, undo, restore and publish record an event turn in the same transaction
  as their version. The webmaster's notes survive heal and failed turns.
  Publish can replace the notes; the next turn inherits them as it would
  after a changeset. Reset deletes them with the room.
- Repeated browser alerts on the current version start one repair turn on
  their own: the admin fix instruction, authored `browser alert`, exempt from
  the player budget. The turn's stored origin, not the author name, marks it as
  a repair. Two different visitors must report the same message, and the
  database holds the once-per-page rule: a page a repair wrote is not repaired
  again, and a world gets at most three automatic repairs per UTC day. The
  repair runs on the world's worker and waits while any admin instruction is
  queued, so shutdown cancels it and waits for its failure record before the
  database closes; reset drops a queued repair and clears the rule with the
  rest of the history. `DISABLE_ALERT_REPAIRS=1` keeps recording browser alerts
  but skips automatic repairs; the e2e runner sets it for its local server.
- Stop turn cancels the running turn with the cause `errAdminStop`. It names
  the turn id, so a late click cannot stop the next turn, and it never takes
  `h.mu`. Accepting a stop and moving the turn to finishing are one decision
  under `liveMu`: a stop that wins prevents the page from committing, and a
  stop after finishing is refused. An accepted stop fails the turn
  uncommitted, including while it loads the room or waits for a model slot,
  and the turn is stored as an error labeled "stopped by admin".

## Talking in the room

- The webmaster answers in the room through `done`'s optional `reply`
  (`MaxReplyLen`). `reason` stays the short log line, stored as `said`;
  players can read it in the progress popup once the turn is finished (not a
  silent turn's, which is raw prose). Naps is the model's name; webmaster
  stays the role.
- A turn that did not fail and has a reply inserts one `kind = 'reply'`,
  author `Naps` row as the last write of its finish transaction, so the reply
  takes the newest id and the stream's post cursor cannot have passed it, then
  publishes `topicPosts`. Old replies keep author `webmaster` and render fine,
  because the page tells a reply by its kind, not its author.
- A `silent` turn posts the reply of a deferred `done`; error and stopped
  turns post nothing. A later `done` without a reply keeps the one already
  given, so a deferred `done` does not lose it.
- `SummaryStats` counts a reply whole, as the log shows it. A reply is never a
  trigger: `ListPostsForTurn` reads `kind = 'post'` only.
- `say(text)` lets the webmaster speak before the work: it inserts a `reply`
  row at once through `ChangesetRunner.OnSay`, while the turn runs under
  `h.mu`, and publishes `topicPosts`, the same path as a visitor post. There is
  no once-per-turn limit in code. The prompt and tool description steer to one
  quick say up front (sent alone, with any skill loads, before the edit round),
  quiet while working, and the final word through `done`. Each say is capped at
  `MaxSayLen`. A say stays posted even if the turn later fails.

## The room log

The room log is words and field names only: `#id author: body`, one line per
changeset turn with its `said` and `changes`, one `#id you replied: "..."` line
per reply, kept whole, and one line per server event. Never put markup, notes,
tool calls or a render in it. The current page is already in the prompt, and
replaying historical tool calls would change the world again. The trigger
posts are skipped in the log because NEW POST shows them whole.

A finished failed turn keeps its line too, ending in
`[failed before writing the page]`, so a `say` that acknowledged the work is
not left looking like a shipped change. A running turn is not read back.
Post authors resolve once per room build, and reply rows render as Naps
without a registry lookup.

## Compaction

- Compaction is one-way. When the whole prompt reaches the configured budget,
  or a 10k-turn backstop, the server replaces the uncompacted history with one
  summary message and starts a fresh log after that point.
- The budget is 500k tokens by default. The first decision uses the first
  attempted round of the finished turn: the provider's prompt tokens and the
  complete serialized request runes (`PromptRunes`, including tool definitions
  and message framing). It predicts the next request by scaling that ratio
  across the page size change and the history removed by compaction; with no
  first-round usage it adds the fixed system and tool overhead to the history
  and page at four runes per token.
- Summarizer input moves oldest-first: each query takes up to 1,000 rows and
  includes the longest rendered prefix that fits the room-log rune budget and
  the summarizer's own context window after the previous summary, instructions
  and output cap. The summary cursor advances only through rows included (a row
  with no rendered line is consumed without taking space), and the oldest row
  alone exceeding the budget fails compaction. A summary cut off by the output
  cap (`finish_reason: length`) or refused for context length is rejected and
  retried with half the chunk, down to one turn; truncated text is never
  stored. Retries count against the eight-call budget per changeset.
- The thresholds are `Config.CompactAfterTokens` and
  `Config.CompactAfterTurns`; tests set them low. The token budget is also an
  admin setting (`compact_after_tokens`, settings tab) that overrides the
  Config and env default and is read once per turn, so it applies from the
  next turn. The page cap and room log budget are derived from it by
  `webmaster.LimitsFor`, never set.
- The summary chains from the previous one, so old detail fades by design.
  Never summarize a running or failed turn, never put markup in the summary,
  and never let a failed summary block the changeset: the same turns are
  retried next time.
- Compaction runs after the finish transaction, still under `h.mu`, on turns
  before the finished one and before any queued post; the finished turn stays
  in the next log. The log query reads at least `CompactAfterTurns` turns, so
  its start never slides before compaction. Compaction has its own five-minute
  total deadline per turn, still follows reset and world shutdown
  cancellation (including a summary already in flight and after the turn's own
  deadline fired), and stops before a retry or between chunks when a queued
  post, waiting admin instruction or alert repair needs the lock. Up to eight
  summary calls, retries included, run per turn.

## Turn settings

Rounds per turn, max output tokens and reasoning effort are admin settings on
the same tab as the token budget, read once per turn with it. A stored
provider-default effort wins over a nonempty env value. Each field has an
Override env toggle: off uses the env value and clears its row on save, and
only the env value applies while it is off. See
[configuration.md](configuration.md) for the env variables.

## The prompt

- The user prompt is ordered for the prompt cache: compacted history, then the
  page, then the notes, then the room log, then the new post. The page is the
  big stable block and the log changes every turn, so the page goes first.
- A post that follows a version a turn wrote within the last 30 minutes gets a
  last change section right after the new post: up to three model changes,
  newest first, each with the version id, its age before the newest post, the
  turn's reason, and a line diff of html and css against the version before it,
  two context lines per hunk. The newest model change keeps 3,000 characters
  and the older ones get shorter clips, 800 and 500, with a 4,500 cap on the
  section.
  A version written by an admin heal, undo or restore carry-forward is skipped,
  because it is not the model's attempt. The current page's entry names the top
  five refused journal and state writes on that version, each as `key:reason`
  with its count, when there are any; when the current page is a carry-forward
  it gets its own entry for them ahead of the older model changes. A seed, a
  version no turn wrote, an older version or a turn with no post adds nothing.
  The system prompt points a model whose change did not work at this section
  before it tries again.
- A page that already moves something with keys gets a short hint after the
  new post, so it never shifts the cached prefix. The hint reminds the model
  to load relevant skills before planning; the tool catalog describes them.
- A page with a journal schema gets a second hint after that one: if the edit
  changes what another visitor sees, does or shares, load the `multiplayer`
  skill and keep one path from accepted rows to the screen. The system prompt
  carries the short shared-play contract and a small chat fold, tells the
  model to import the helpers a skill names instead of pasting them, and to
  leave a working pasted helper alone on an unrelated edit. The skill names
  `beaverdream/net`, which holds the shared-play core.
- A version that has played gets a play report after the hints, last in the
  prompt: loads, visitors, journal and state counts, and script errors, for the
  version the page is running. It never moves the cached prefix through the
  new post. Each earn counter gets one economy line: holders, the top and
  median rate per second, and for each recipe that costs it (four at most) the
  time to afford it at those rates, how many were bought, and flags: nobody has
  bought it, the median holder cannot reach it within the income window, and
  the page adds more than 6 a minute on the key, which means it ticks a timer
  on top of the passive income and earns twice. The report is capped at ten
  lines and the economy lines are the last the cap drops.
- The system prompt is one string, stable until an admin changes the budget
  (it states the page cap), and includes `BaseCSS` and a sample post rendered
  by `RenderPosts`. It keeps the runtime contract, tool-selection rules and
  short module/CDN rules; detailed how-tos for UI, journal runtime, saves,
  economy, three.js and characters live in skills.

## Page edits

- A version is two model fields: `css` and `html` (everything inside body).
  Enforce only what keeps the site working as an ever-changing page: the
  `{{posts}}` placeholder, the form contract in the prompt, the size caps and
  the code-owned shell. Do not add regions, required elements or layout rules.
- The model changes the page with `edit` (replace one exact, unique piece of
  the stylesheet or the html, or append when `old` is empty) and `set_site`
  (whole fields, for a restyle or a different kind of page). Output tokens are
  the latency, so the prompt steers small changes to `edit`.
- A call that carries a field its tool schema does not define, misses a
  required field (or sends it as `null`), or sends `null` instead of an object
  is rejected with the field name and the corrected call shape, so the model
  can fix it in one round. Deliberate empty values stay valid (an empty
  `new` deletes, an empty `reason` stays quiet), and `keys: []` clears a
  schema. Broken JSON keeps the resample path. Only the first `done` in a
  response is accepted; a second `done` is rejected.
- An edit result goes through the same `cleanCSS` / `CleanHTML` as a whole
  write, and a rejected edit leaves the field alone. `set_site` cleans every
  field before it assigns any, and a write that changes nothing is "ok (no
  change)".
- Matching for `old` tries exact text, then loose whitespace between words,
  then loose whitespace around `{}:;,>`, and stops at the first step that
  finds anything.
- The html must keep the literal `{{posts}}` placeholder exactly once; the
  server substitutes the escaped post list. `CleanHTML` rejects html without
  it or with a second copy, for `set_site` and `edit` alike, because a second
  list would repeat the post ids and the stream patches only the first.
  `SiteDoc` still appends the posts if a stored page lacks it. Never let posts
  be stored inside model-controlled HTML.

### Deferred done

- When a response calls `done` next to a rejected call and rounds remain, the
  loop defers the accepted `done` so the model can fix the call; its reason
  and notes stay as the fallback. Only the accepted `done`'s result is
  replaced; a rejected `done` keeps its own argument error, and a second valid
  `done` is rejected.
- All newly actionable shipping problems (hidden posts, script errors,
  unopened or undeclared keys and introduced scope findings) are returned
  together in one deferred `done` result, clipped to 2,000 runes with a bounded
  share for each category and room for the repair sentence. A category marked
  warned is one shown in full; a clipped category stays eligible next `done`,
  and checks are reused while the page and schemas are unchanged.
- `PostsSwallowedBy` reads the html before `{{posts}}` as the browser would and
  names an unclosed comment, raw-text element or tag that hides `{{posts}}`.
  When this turn's edits caused it and rounds remain, `done` is deferred once
  with the reason; calling `done` again keeps the page. It never rewrites
  markup.
- `CheckPage` parses the page's scripts the way a browser would. When this
  turn's edits broke one, `done` is deferred once with the errors, so the
  model can repair it; calling `done` again keeps the page.
- The final page and schema are checked together at `done`. A state key
  the page names in a `bd.state` call, a `$shared`/`$mine`/`$tops` field or a
  `state/KEY` route that the state schema does not declare defers `done` once
  with the key, when this turn introduced the mismatch. A literal prefix
  extended by concatenation or template interpolation is skipped. A key the
  page already probed without a declaration stays quiet. `set_journal_schema`
  also warns in its own result when the new schema drops a key the page still
  opens, because those writes will be refused.
- When this turn's edits or schema write introduce an unbound name, a startup
  read before its declaration, or a `bd.journal` key the schema does not
  declare, `done` is deferred once with the findings, the same way the other
  page checks defer it; calling `done` again keeps the page. The journal-key
  rule is the page/schema check for journal keys, and it skips a probe inside a
  try/catch. The newer time-text and startup-var rules stay log only.
- Once the turn ends, a static scope check (`scopecheck.go`) looks for unbound
  names, startup TDZ reads, `bd.journal` keys the schema does not declare,
  arithmetic on a row's `.at` time string (or `performance.now()` mixed with
  wall-clock time), and startup member reads of a `var` before it is assigned.
  The startup TDZ rule skips conditional operands of `||`, `&&`, `??` and
  ternaries.
  It compares the page the turn ships with the page it started from; the
  shipping gate reuses its findings when the page and schemas are unchanged.
  The findings this turn introduced go to the slog log, a capped number per
  turn, whether or not they also deferred `done`.
- Every declared journal key must be opened by a `bd.journal("key")` call in
  the page, and a `done` that leaves a key newly unopened is deferred (see
  [play-page.md](play-page.md#journal)).
- Admin publish uses the same page checks. It reports all failed checks
  together; `force` allows the publish and returns the problems as warnings.
  See [admin.md](admin.md#publishing-a-page-by-api).

## Requests and streaming

- Every changeset completion sends `tool_choice: required` and
  `parallel_tool_calls: true`; `done` is the only way to end a turn with words.
  A provider that rejects `required` over `tool_choice` itself (some accept
  only `auto`, muse-ember included) gets that round resent with `auto`, and
  later turns on the runner start on `auto`. A provider that rejects
  `parallel_tool_calls` gets the round resent without that field and the
  runner remembers it. The output cap uses `max_tokens` by default or
  `max_completion_tokens` from `LLM_OUTPUT_TOKEN_PARAM`; a provider rejecting
  the field itself gets one resent with the alternate, remembered for the
  runner's lifetime. Temperature, `top_p` and `seed` come from env as
  described in [configuration.md](configuration.md).
- Every round streams, with `include_usage`, or the stream reports no tokens.
  The loop still acts only on the whole reply; the chunks exist so the admin
  can watch. The summarizer does not stream.
- A round whose tool arguments are not JSON, or carry the provider's own tool
  markup, is a broken sample, not an edit to fix. It is resampled without
  being appended to the conversation, because replaying the markup puts it
  back in the prompt and the model copies it; five broken rounds in a turn end
  it as a failed turn. Valid JSON of the wrong shape is an ordinary
  rejection.
- A provider that returns `reasoning_content` gets it back with every
  assistant tool call, since its thinking mode requires it; without it the
  model loses the tool format.
- Tool calls are assembled by provider index and dispatched in ascending index
  order even when deltas interleave; calls without an index stay separate
  calls. Missing or duplicate IDs are normalized to unique IDs shared by the
  assistant call and its tool result, and a provider reusing an index for a
  different call fails the turn as a protocol error. Empty tool deltas are
  ignored.
- The context window bounds the complete request: messages with framing plus
  tool definitions. Before sending, the loop estimates it from four runes per
  token until a round reports prompt tokens, then from that measured ratio.
  The fixed prompt is built once, the rendered room log is sized on its own,
  and each history group keeps its serialized size as it joins or leaves the
  request. When a request is too large, the room log is trimmed oldest-first
  before any work is dropped; if the page plus system prompt and tools still
  cannot fit with no log, the turn fails before any request with an error
  naming the prompt tokens, page bytes, context window, output and repair
  reserves and the env settings to change. In later rounds, if trimming the log
  is not enough, the oldest work group is evicted: the prompt is rebased on the
  staged page and schemas, a compact record keeps posted `say` text, rejected
  calls and deferred repairs, and evicted skills may be loaded again. If the
  request still does not fit after all work is evicted, the turn fails with the
  same context error. The page itself is never trimmed. The prompt budget
  reserves the output cap plus 4,096 tokens for the next round's repair.

### Stalls

- A round whose stream goes quiet is dropped and sent again, never acted on.
  `IdleLimits` (3 min before the first event and while thinking, 2 min once a
  tool call's name has arrived) reset on every chunk that adds text, reasoning
  or call bytes, so a slow stream that keeps moving is never cut; empty tool
  deltas do not reset it. A stream that closes with no finish reason and no
  usable call, returns no choice at all (including usage only), or that fails
  with a transport error after the response started, is treated the same way
  (the transport case records the `transport` stall phase). Provider HTTP
  errors, in-band provider error events, malformed event JSON and cancellation
  stay immediate.
- A retry sends the identical request after a short pause, keeps nothing of
  the dropped round (its reasoning must not go back to the provider), and
  counts toward a streak of three, which ends the turn as an error with the
  page untouched. Provider-reported usage from stalled and failed rounds is
  recorded before classification and still counts against the daily budget.
- Stalled and resampled rounds do not use up `maxRounds`. A call cut off by
  `finish_reason: length` is rejected with a message, not resampled, while a
  repair round remains; if the cut-off call lands on the last working round it
  fails the turn. A prose-only reply cut off the same way fails the turn.
- Never put raw stream text in `Message.Content` or `Message.Reasoning`: the
  first goes back to the provider and the second can become the turn's reason.
  It lives in `RoundStats.Trace`, which only the admin reads.

## Skills

Skills are how-tos the model reads with `load_skill(name)`, registered in
`skills/skills.go`. A body is only ever a tool result: never in the room log,
the page or the system prompt. A turn loads each skill once; a second load
points back at the first result unless context eviction dropped that group,
which allows loading it again. A skill load is not an edit and does not end
the turn, so the system prompt has the model send its loads in one response of
their own, then edit. Each summary says when to load the skill, in the words
a post would use, because the model picks before it has planned anything.

The skills are `controls`, `multiplayer`, `feel`, `audio`, `space`,
`entities`, `paths`, `random`, `canvas`, `characters`, `three`, `ui`,
`economy`, `journal` and `saving` (fifteen in all); each teaches general
technique, never one world's game. The ten module skills (`controls` through
`characters`) name the built-in module they use, as `beaverdream/<name>`, and
one short module example; the implementation is the served module, so there
is no code to paste. The other five teach the calls and libraries the page
already serves: `three` the served three.js 0.187 build and addons, `ui` the
Datastar attributes, reserved ids and room events, `economy` the `bd.state`
schema and pricing, `journal` the `bd.journal` feed runtime and rules, and
`saving` the `bd.save`/`bd.load` restore and renaming rules. Detailed guidance
for these areas lives in the skill bodies, keeping the stable system prompt
small.

The modules are tested where they live: `skills/<name>_test.go` imports
`web/assets/bd/<name>.mjs` with `jsrun.RunModule` in an ES module harness, and
`journal_runtime_test.go` imports `net.mjs` beside the journal runtime.
Economy keeps `bd.state.price` parity with Go's `RecipeTotal` in
`state_economy_test.go`. Never assert that a body contains words.

## Queue and worker

- Posts and admin instructions run in the background through each world's
  worker. A burst of posts is coalesced into one rewrite. Instructions run one
  per turn, in send order, ahead of waiting posts and alert repairs, so the
  request answers "queued" at once. The queue is in memory: reset drops it,
  stopping a turn leaves it, and a failure shows on the stored turn.
- The world's `h.mu` serializes both, the worker takes it before draining
  pending, and the timeout starts after the lock. Reset therefore cannot run a
  batch of posts it just deleted.
- `MODEL_CONCURRENCY` caps turns running at once across every loaded world.
  Tests wait for the version or run to land.
- The pending queue is kept in post id order, because a request stores its
  post before it queues it and two can arrive crossed; the batch cap keeps the
  newest `maxBatchPosts` ids. Posts beyond the cap are not triggers, but they
  stay in the room log, so the model still reads them, clipped.
- A post is never throttled: the worker coalesces a burst into one turn, and
  the daily token budget limits the cost.

## Retry

- A retry of an errored turn is a new turn, never an edit of the failed row.
  An admin instruction is retried from its stored `body`; a post-triggered
  turn retries the posts in `turn_triggers`, the ids stored when the turn was
  reserved, in the same transaction as the turn.
- The range of ids between two turns proves nothing: an admin turn can take
  the lock between a post and the turn that answers it. A retry stores the
  same trigger ids, so a retry of a retry reads them directly. A crash can
  leave no stored prompt, so the posts are read back from the table rather
  than parsed out of the messages.
- Player retry reads the effective budget once for the batch and refuses a
  budget-check database error with 500 `could not retry` without queueing
  anything; an over-budget refusal answers 429 like a normal post.
- The player Retry button in the progress popup is described in
  [play-page.md](play-page.md#retry-from-the-popup).

## Daily budget

- The daily token budget is charged in model tokens per UTC day. Every round
  the provider reported usage for counts, including stalled and failed rounds.
  `usage` lives in the registry and is written after the world commit, not in
  the world finish transaction, because one transaction cannot span two SQLite
  files.
- The post check refuses over-budget posts with 429 reason `budget` and stores
  nothing. A budget refusal never goes to the error beacon.
- A batch splits its tokens evenly across its distinct identities; the global
  total takes the whole amount. Admin turns are never charged or refused. A
  running turn may overshoot by one turn per running world.
- `GET /worlds/{slug}/budget` reports `{used, limit}`.
- Both budgets are also admin settings (settings tab) that override the env
  values and are read per post check; a stored 0 is unlimited and wins over a
  nonzero env value.

## Admin changesets page

- Admin pages and actions answer Datastar with `#admin-body` patched in place
  (a plain request renders the whole page), so no redirect needs a secret.
  Each page opens its own stream for its own panels.
- A turn's conversation is stored whole when it finishes (a running turn saves
  its prompt at once and checkpoints the transcript every five assistant
  rounds, for crashes), so the changesets page shows the running turn from
  memory: the prompt and every finished round in full as
  `ChangesetRunner.OnMessage` hears them, and the round being written as
  `#admin-draft`, which `OnDraft` fills chunk by chunk.
- A draft publishes `topicDraft` at most every 100 ms and patches only
  `#admin-draft` and the status card, never the whole inspector; the card
  names the phase (waiting, thinking, replying, writing a call, running its
  tools). Play streams do not subscribe to it.
- The stored turn replaces the live view when it lands, and a held turn that
  was running gets that one last patch: its mount carries `live=1`, so the
  patch also lands when the turn finished before the stream connected.
- `runState` rides on the public `/version` JSON, so its messages and draft
  never marshal.
- The changesets table lists every queued post as its own row under one batch
  row (they run as one turn), marks the ones past the cap `history`, and lists
  each waiting admin instruction on its own row with the sending admin.
- A queued post opens a detail under the table through `?queued=<post id>`,
  which is in the URL so the stream keeps it. The detail is resolved against
  the world each time: queued, included in a turn (`turn_triggers`), stored
  but never queued, or gone. It never predicts the prompt, which is built when
  the turn starts.
