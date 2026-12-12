package skills

// entitiesReference is the entities skill: kinds and moves from tables, with
// charge, cooldowns, transforms, pooled shots, spawning and a fixed step. The
// model reads it with load_skill. The imported module is run by
// entities_test.go, which checks that a kind only runs its own moves, the
// charge curve, the cooldown, the shot range at three frame rates, hits,
// walls, the pool, spawning, brains, the fixed step and that the dead run no
// moves; change both together.
const entitiesReference = `ENTITIES:
Use createEntities when a page has kinds of fighting things: characters,
enemies, units or vehicles, each with its own moves. Write your own KINDS,
MOVES, SHOTS and BRAINS. The module runs the fixed step, charge and cooldown
timers, pooled shots and movement with walls. The page writes all tables,
brains, collision, hit meaning and drawing.

<script type="module">
  import { createEntities } from 'beaverdream/entities'

  const world = createEntities({
    kinds: { scout: { hp: 80, speed: 7, r: 0.4, moves: { KeyE: 'shoot' } } },
    moves: { shoot: { cooldown: 0.15, run: (e, p, w) => w.fire(e, 'bolt') !== null } },
    shots: { bolt: { speed: 30, range: 25, r: 0.2, damage: 10 } },
    blocked: (x, y, r) => walls.hit(x, y, r),
    onHit: (shot, hit) => fx.impact('hit', { x: hit.x, y: hit.y })
  })
  const me = world.spawn('scout', 50, 50, true)

  // your input handlers
  world.press(me, 'KeyE')

  // your one loop
  const alpha = world.frame(dt)
</script>

The rule: everything a kind can do is in its KINDS entry. A new kind is a new
entry, and shared code never asks e.kind === 'name'. Two kinds that share a
move point at the same MOVES name; when one needs it different, it gets its
own move.

- Moves: cooldown is in seconds. A move with charge waits for release: a tap
  runs at power min (0 if unset), holding grows it to 1 over charge seconds.
  A run that returns false did not happen, so it has no cooldown and no
  onMove. Use e.cool[name] and world.charging(e, code) for a sweep or a bar.
- Keys: each kind maps key codes to moves. Skip a keydown with e.repeat and
  one typed into the post form or any other field.
- The callbacks run(e, p) and brain(e) get the instance last: world.push(e,
  speed) to dash, world.fire(e, type) for a shot, world.become(e, kind) to
  transform, world.nearest(e, pick) to find a target. Every other callback
  gets it too.
- Fixed step: world.frame(dt) steps at 60 Hz at any frame rate, so a shot
  flies the same range on every screen. Draw things at px + (x - px) * alpha
  and shots the same way. A long pause runs 0.1 s, not the whole gap.
- Drawing: world.things and world.shots are read lists. A live shot has on,
  type and px, py, x, y. The page draws the art, health bars and HUD.
- Shots fly from a fixed pool of 200 until they hit a body or a wall, or reach
  range. onShotEnd gets the reason: 'hit', 'wall' or 'range'. Shots damage the
  first body in the path and never their owner; change damage in SHOTS. A
  shot that moves more than half a wall per step needs the space skill's ray.
  A laser is not a shot: it is a ray every tick.
- blocked(x, y, r) is the walls; test the body's edge, not its center. With
  the space skill in 2D: return g.boxHits({ x: x - r, y: y - r, w: 2 * r,
  h: 2 * r }). Set onMove, onHit, onShotEnd and onDeath for effects and rows.
- Moving: the page moves every body on the ground. Set e.mx and e.my (-1 to
  1) from the held keys and e.face in radians; the module eases velocity to
  them at the kind's speed and a push eases back. A platformer avatar sets
  e.driven, copies its own body center into e.x and e.y each frame and applies
  pushes in onMove.
- Enemies: a kind with a brain and a max. spawnAway(kind, bounds, min) places
  one at least min from every player, or returns null at the kind's max or
  when there is no room in 20 tries. A brain whose name is not written leaves
  the body still. Math.random in spawnAway is not deterministic.
- 3D: x and y here are the ground, which is x and z in three.js. Pass the feet
  height yourself to blocked and effects.
- Host boundary: in shared play the page picks one accepted hit and one
  authoritative owner for each shared actor, and runs brains and spawnAway in
  the host step only. The actor list a guest renders does not run brains. Do
  not send a row from every onHit or onDeath callback.
`
