package skills

// multiplayerReference is the multiplayer skill: the createNet factory and
// the page data and hooks it expects. The model reads it with load_skill, and
// net.mjs runs it. multiplayer_test.go imports the module's cases, so keep
// the documented slots, hooks and results in step with the code.
const multiplayerReference = `MULTIPLAYER:
Use createNet when players share anything: seeing each other, a board, hits,
effects, shared actors or rounds. Import the built-in module; do not paste a
core. Declare and pass all four feeds (moves, board, acts, sim) even when the
page uses only some of them. Add rounds when it runs matches.
Keep setup and the page's one frame loop together in the module script. Its
names are private, so wire buttons there with addEventListener; inline onclick
attributes cannot see those names.

<script type="module">
  import { createNet } from 'beaverdream/net'

  const net = createNet({
    moves: bd.journal('moves'),
    board: bd.journal('board'),
    acts: bd.journal('acts'),
    sim: bd.journal('sim')
  }, {
    me: { x: 50, y: 50, look: 'scout' },
    hooks: { spawn: placePlayer, drawPeer: drawPlayer, draw, drop: removePlayer }
  })

  // your input handler
  net.pose(player.x, player.y)

  // your one loop, after local input
  net.frame(dt)
</script>

SHARED PLAY CONTRACT (holds even if this skill does not load):
- Time comes from row.ms and bd.now(), never from math on row.at.
- Draw another visitor only while bd.here() lists them, and drop them when it
  does not.
- Run shared reactive actors only while bd.host() is true. It starts false,
  drops with the stream, and a new host resumes from the newest snapshot row.
- Draw a local action and a remote row through one function, and apply each
  shared effect once, from its row.
- The actor's page judges its own hit and writes the victim and damage; the
  victim's page applies that row. bd.host() judges shared enemies.
- A refused write is a defect: show it or reconcile it, never drop it.

Slot schemas: moves {latest:true}, board {max:1000}, acts {max:60},
sim {max:5}; optional rounds {max:60}.
An existing key may fill a slot when its schema, saved data and row format
already match. Pass feed handles, not key names. Call createNet once per page.
Put me and hooks in the options: they are in place before the core starts the
feeds. Call net.round before the first frame when the page uses rounds.

Hooks, set in the options or assigned later. spawn(me, ownRow) runs once your own pose
is restored, to place or clamp it. drawPeer(id, pose, self, name) draws every
body, including yours; label it with name, never id. name is missing until that
visitor's first pose lands. drop(id) removes a body. board() returns the defaults.
accept(key, value, visitor, state) returns false for an illegal turn.
draw(board, actors, host) draws shared state once per frame. actors is always
an array. act(payload,
shooter) plays an accepted effect. hurt(target, damage, shooter, actors?)
applies damage. seed() returns the first shared actors, step(actors, dt)
updates them on the host, snap(actors) returns the compact row, and
load(snapshot) restores one. refused(key) shows visible feedback.

Bodies: pass the fixed spawn in me. createNet copies it, so after construction
set look, facing or stance on net.me and use net.pose for position.
The core restores the newest placeable own row, then bd.load('pose'), then calls
spawn. Call net.pose(x, y) after spawn and after local movement. It sends at
most every 80 ms while moving and every 1.5 s at rest, including from a hidden
tab. Presence comes from bd.here() with the existing pose-age fallback. Never
elect a host or write a presence key; bd.host() is the server lease. A pose
before the first read is ignored.
In spawn, use ownRow?.payload to migrate the newest own row, even if it lacks x or y.

The board is one small ordinary log. Drawings, buildings and other things
players make go in their own items: true journal key (load the journal skill),
not in the board.

Board: net.set(key, value) appends a lasting change. Accepted rows fold in id
order into the board draw sees; accept gets that same state. Only the host
compacts settled rows into a snapshot. Keep the board under 1.5 KB of JSON so
its snapshot envelope fits. Set and unset can write once boardFeed.loaded is true,
even before the first fold. Pass a durable key and rules when the saved format
should replay; rename the key or bump rules to start fresh.
Use net.unset(key) to remove a key; accept sees undefined for the value.

Effects and damage: net.fx(payload) writes one accepted row, and act plays it
once on every page, including the writer. Show the accepted row; do not judge
a cosmetic effect as a second hit. The shooter judges a hit locally, then
calls net.hit(target, damage): a visitor string for a player or a numeric id
for an actor. Player damage reaches the victim as hurt('me', damage, shooter).
Actor damage reaches the host with its live actor list. A reload does not
replay old damage.

Shared actors: seed returns an array with stable numeric ids and finite x, y.
Guests draw their local seed until a snapshot arrives, even if that snapshot
is empty. Keep seed free of host-only work; guests only use it for drawing.
step mutates the host array or returns its replacement; snap returns the
published state. Guest draw reads the fields snap returned, using the snapshot's
own field names. Only a new host runs load to restore its simulation.
Keep every sim payload under 2048 UTF-8 bytes: round
positions, use short fields and cap the count. A guest eases other pages'
actors toward the snapshot by id. Motion derived only from bd.now() needs no
host.

Rounds: call const game = net.round(bd.journal('rounds')) and declare rounds
with max:60. When the lobby is ready, call game.start(players, leadMs) with up
to 16 distinct visitor ids. The first valid start in the new match wins. Read
game.state (null or {id, players, startAt}) and count down to startAt with
bd.now(); enable player input then. Only the host writes a leave, after a
seated visitor is absent from bd.here() for 3 s. The folded players list
follows accepted leaves; do not write on pagehide. Effects and actors are
scoped to the winning start id. For another round-tagged feed use
game.current(row) or tag the payload with game.state.id. An effect before the
first start returns null without a write or a refusal.

Writes resolve with the row or null. refused(key) receives the feed's journal
key, or that key with a -full suffix for a payload over 2048 UTF-8 bytes.
It receives board-full when a change would grow a board too big to snapshot.
Show or reconcile the miss. The page validates its own fields in hooks and
keeps rows small. Use row.ms with bd.now() for shared time.
Keeping a key and its rules replays its old
payloads; rename the key or bump rules to start fresh, and keep the old key
declared while the host folds it into the new one during a migration.
`
