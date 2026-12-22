package skills

// journalReference is the journal skill: the feed runtime, row limits, rules
// and match behavior. The runtime lives in journal_runtime.go; journal tests
// run it and journal_runtime_test.go checks the feed API. The small chat fold
// stays in the system prompt so the model sees one plain feed before loading
// this.
const journalReference = `JOURNAL REFERENCE:
The journal is an append-only public log. You declare a key, the page appends
small JSON payloads, and each visitor's page reads the rows in order and folds
them into the state it draws. Use it for custom shared events such as
movement, actions, chat and rounds; use shared state for fixed counters, lists
and choices, and visitor state for holdings.

DECLARING AND OPENING
- Declare keys with set_journal_schema, and open each one in a page script
  with bd.journal("KEY") using a single- or double-quoted literal name so the
  server can find it. A done call whose page no longer calls bd.journal for a
  declared key is sent back once, because the rows behind it would be
  unreachable. bd.journal throws for a key you did not declare, which stops
  that script.
- Send every key you keep in each schema write; omitted keys become
  unavailable to the page while their rows remain stored.
- On an ordinary key (not items), raise rules only when old rows would mean something different to the new
  reduce(); a style or render change keeps the current number. Omit rules to
  keep it. Rows under an older rules number are ignored, so a bump starts a
  fresh game state. Open tabs still running the old code reload themselves,
  and the server refuses their writes until they do. A bump skips past any
  rules number stored rows already carry; the tool result says so.
- Each ordinary key keeps only its newest max rows, and older rows are deleted for
  everyone. At 16 updates a second from 5 players, a few hundred rows covers
  the last few seconds. Split a fast key from a slow one: motion in a key with
  a small max, and anything that must last (seats, scores, chat) in its own
  key written rarely. A tally that must last belongs in a shared state
  counter, not the journal.
- latest: true keeps one row per visitor: an append replaces their earlier row
  of the same match, and render folds by row.visitor. Use it for where
  everyone is now, never for history a reducer replays, such as chat.

THINGS PLAYERS MAKE
- Drawings, buildings, levels, placed objects: anything players expect to find
  again goes in an items: true key. Never keep it in an ordinary key, because
  autosaves push older rows out and other players' work is gone.
- One thing is one item and one row, so a save is one write that lands whole:
  feed.append(payload, {item: 'canvas3'}). The item is 1 to 64 letters,
  digits or _ . / : - and the append replaces that item's row, whoever wrote
  it. rows holds one row per item, oldest write first. To remove a thing,
  write its item with an empty marker in the payload.
- Compress big data in the browser, then base64 it, and put a format marker
  in the payload so a later format can still read this one. A drawing falls to
  a fraction of its size. reduce is synchronous and unpack is not, so keep the
  rows in reduce, and unpack in render or later, once per row.id.
  Check fmt and skip a row you do not know.

<script>
async function pack(value) {
  const stream = new Blob([JSON.stringify(value)]).stream()
    .pipeThrough(new CompressionStream('deflate-raw'))
  const bytes = new Uint8Array(await new Response(stream).arrayBuffer())
  let text = ''
  for (let i = 0; i < bytes.length; i += 0x8000) {
    text += String.fromCharCode(...bytes.subarray(i, i + 0x8000))
  }
  return { fmt: 'dr1', data: btoa(text) }
}
async function unpack(payload) {
  if (!payload || payload.fmt !== 'dr1' || typeof payload.data !== 'string') return null
  try {
    const bytes = Uint8Array.from(atob(payload.data), c => c.charCodeAt(0))
    const stream = new Blob([bytes]).stream()
      .pipeThrough(new DecompressionStream('deflate-raw'))
    return JSON.parse(await new Response(stream).text())
  } catch (e) {
    return null
  }
}
</script>

- Split one thing into several items (name/0, name/1) only when it does not
  fit one row even compressed. Such a save is not atomic: others can see
  some pieces before the rest, so stamp every piece with one save id and
  draw the thing only when all its pieces carry the same id.
- A reducer cannot bring back an overwritten item by ignoring its
  replacement, because the old row is gone.
- A removed item's marker still takes a slot, so reuse item names (fixed slots
  or grid cells) instead of a new name for every object.
- Append only what changed, and stay inside the write allowance.
- The key is never trimmed. max is how many items fit, and the system prompt
  gives the row limit and the total an items key holds. Past max a new item is
  refused, and past the total a new item or a replacement that grows is too,
  both with reason full. A replacement that does not grow always works. Tell
  the visitor.
- There are no matches, and rules cannot be raised once it has rows. Put a
  format version in the payload and read old formats too, or declare a new key
  name and keep reading the old one.
- If the page already keeps things players make in ordinary keys, move them
  instead of copying that pattern. Declare an items key, keep reading the old
  keys until every thing has been saved again into the new one, write only to
  the new one, and never drop the old keys while they hold the only copy.

FEED RUNTIME
- feed.start(reduce, render) loads the rows once; after that the server pushes
  every new row as it is written, so each open page redraws within a moment.
- reduce(rows) gets the rows of the current match under the current rules (an
  items key has no matches),
  oldest first, including your own once they land. It returns any state you
  like; render(state, feed) draws it. Keep render cheap: it runs when rows
  arrive, on the next frame, and a hidden tab renders on a timer, so a title
  or sound set there still fires. For animation, let render store the state
  and draw from a requestAnimationFrame loop, easing other players toward
  their newest position.
- feed.append(payload) writes one row; on an ordinary key,
  feed.newMatch(payload) opens the next match. Both resolve with the stored row, or with null when the server refused
  it (too many writes, a closed match, or a page that is out of date). They
  never throw for that, so no catch is needed. A refusal dispatches
  beaverdream:journal-refused with {key, status, reason} on document, so the
  page can tell the visitor instead of losing the write.
- A row is {id, key, visitor, name, item, payload, match, rules, at, ms}. name
  is the writer's current display name; item is set on an items key. at is an
  ISO string; ms is the same instant in server milliseconds. Compare row.ms with
  bd.now(), which is estimated server time and falls back to the device clock
  before the first sample. Never parse at, never Number(row.at), and never
  compare Date.now() with a row.
- reduce re-folds every row in the window, so one row that makes it throw
  stops the draw for everyone until that row is trimmed away or a new match
  starts, or on an items key until its item is replaced. Check a field's type before you use it, and never assume a payload
  has the keys you expected.
- bd.visitor is the viewer's opaque id: use it for seats and for "your turn".
  row.visitor is set by the server and cannot be faked; on your own rows it
  equals bd.visitor. Trust it for seats, never a player id in the payload.
  Never draw it: show people row.name, as text.
- When your script throws, a reduce fails or the server rejects a payload, the
  server writes you a log line from the page's browser with the message. Only
  the current page reports; errors from replaced pages are dropped. Fix what
  it names.
- Anyone can append anything, so the log is public and untrusted. Never put a
  secret in it. The reducer is the referee: ignore rows that are out of turn,
  illegal or nonsense. It cannot veto one thing: any visitor can open the next
  match on an ordinary key, which starts fresh state for that feed. Offer a rematch
  control only once the game is over.
- Generate the layout from a shared seed: a constant, the match number or the
  day. Never pick a different seed in each tab.
- For shared play, load the multiplayer skill and import its net module from
  'beaverdream/net'; it owns the send cadence and feed slots.
`
