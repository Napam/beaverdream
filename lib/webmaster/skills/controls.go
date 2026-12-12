package skills

// controlsReference is the controls skill: how a page with movement should
// feel. The model reads it with load_skill, so it arrives as a tool result
// and never in the prompt prefix. controls_test.go runs the module behind it
// and checks the landing, the wall, the jump height, the coyote time, the
// buffer, frame-rate independence and the input guards: two keys for one
// action, held and repeat edges, a form, shortcuts, focus loss and keys
// outside the play area; change both together.
const controlsReference = `CONTROLS REFERENCE:
Use this when you build or change a world someone moves through. Make it feel
good without being asked. Start from the nearest GENRES line, then tune it to
this world with TUNING: a heavy mech and a squirrel should not move alike.

Import the tested helpers. The page owns the bindings, its one frame loop and
its drawing; neither helper draws or starts a loop of its own:

<script type="module">
import { bindKeys, platformer } from 'beaverdream/controls'

const MAP = [  // constant, never random
  '##########',
  '#........#',
  '#........#',
  '#....###.#',
  '#........#',
  '##########']
let inPlay = true  // false while a menu, a dialog or a field should own the keys
const keys = bindKeys({
  ArrowLeft: 'left', KeyA: 'left',
  ArrowRight: 'right', KeyD: 'right',
  ArrowUp: 'jump', KeyW: 'jump', Space: 'jump'
}, { active: () => inPlay })
const player = platformer({
  map: MAP, tileSize: 32,
  body: { x: 48, y: 132, w: 20, h: 28 },
  speed: 220, start: 14, stop: 18,
  gravity: 1800, maxFall: 900, jumpSpeed: Math.sqrt(2 * 1800 * 80)
})

let last = 0
function frame(now) {
  keys.clearEdges()  // if you read pressed() or released(), do it just before this
  const dt = last ? Math.min((now - last) / 1000, 1 / 30) : 0
  last = now
  for (const a of ['left', 'right', 'jump'])
    if (keys.held(a)) player.press(a)
    else player.release(a)
  player.update(dt)
  draw(player.me)  // the page's own canvas or DOM
  requestAnimationFrame(frame)
}
requestAnimationFrame(frame)
</script>

- Input: a binding maps KeyboardEvent.code to an action, so two keys can share
  one action. held is read every frame; pressed and released are edges since
  the last clearEdges, for one-shot actions like use or attack. Read all
  pressed() and released() edges and immediately call clearEdges() at the
  top of the frame so later input survives to the next frame. A repeated
  keydown keeps held and adds no edge, and press ignores an already held
  action, so holding jump does not bounce on landing. Touch feeds the same
  check, for example const on = a => keys.held(a) || touch[a], so a held
  touch button behaves like a held key.
- active runs on each keydown. While it returns false, bound keys and scroll
  prevention stay with the page: a field, a menu, a shortcut or a seam
  outside the play area keeps its own keys. Losing focus releases what was
  held, so a missed keyup cannot run the body on.
  Handle Escape and other menu keys in a separate keydown listener.
- dt is seconds. Clamp it to 1/30 so a stalled tab does not step the body
  through a wall. Run the camera in the same frame: no second loop.
- The box: stopping eases at least as fast as starting, both 0.6 as fast in
  the air. Keep speed times 1/30 under one tile. Air control is the 0.6.

CAMERAS: after the player moves, lerp(goal, 1 - Math.exp(-k * dt)). Snap on
the first frame and after a respawn. A fixed factor like 0.1 jitters.
- Side-scroll: a deadzone a third of the screen wide, look-ahead a quarter
  screen, k 4, clamped to the level, whole pixels.
- Top-down: k 6, clamped to the map, none if the map fits. Isometric: a fixed
  angle, WASD along the screen axes.
- Third person: drag turns yaw, goal 4 back and 1.5 up, k 8, pulled in to a
  ray hit. It stays put when the player stops. Move by camera yaw; the avatar
  turns to its movement at 10 rad/s.
- First person: pointer lock on a canvas click, drag to look while unlocked.
  Look is never smoothed. No head bob unless asked. Sprint eases FOV up 5.
- Chase: behind and above, k 5, aimed ahead, FOV 70 to 85 with speed.
- Orbit: drag orbits, wheel zooms, k 6, pitch 0.1..1.4, auto-rotate if asked.

TUNING: what each number feels like, for any genre, including ones not
listed below.
- Weight is how fast speed changes. A high START and STOP is snappy and
  light; a low one is heavy, icy or a vehicle. A STOP lower than START
  slides. Never zero: instant speed feels like a cursor, not a body.
- Design a jump by height and time to the top, then work out the rest:
  GRAVITY = 2 * height / time^2, JUMP = GRAVITY * time. 0.3s is snappy, 0.5s
  floaty. Falling faster than rising (gravity x1.5 to x2 on the way down)
  feels firm; equal feels like the moon.
- Forgiveness keeps the controls fair: coyote time, a jump buffer and a short
  hop when the key is let go early. Keep them in anything with jumps or
  timing. Lower them only when the post asks for something punishing.
- Speed is relative to the view. Cross the screen in 1 to 3 s on foot; a
  vehicle can be faster if the camera pulls back or the FOV opens.
- Movement can be the theme. Swimming eases slowly and floats up, a skater
  keeps speed and turns wide, a grappling hook swings on a rope as a
  pendulum, a ghost passes through walls, a tank turns before it drives.
  Build that from the same parts: ease rates, gravity, what blocks.

From the same parts, other styles:
- Top-down: no gravity, ease vy like vx, divide the input by Math.hypot(dx, dy)
  when it is over 1. Facing is the last nonzero input.
- Grid: move to the next tile center at a fixed speed. A step that would pass
  it stops there, takes the queued turn if open, and spends the rest. Never
  test x % T === 0.
- Steps: one tile per press, tweened over 0.1s. A held key repeats after
  0.18s, then 8 a second; a press mid-step is kept. Snake: a fixed tick, two
  queued turns, no reversing.
- 3D: import * as THREE from 'three' in a module script. rotation.order
  'YXZ'; yaw and pitch -= movementX and movementY * 0.0025, pitch clamped to
  -1.4..1.4. Forward (-sin yaw, 0, -cos yaw) and right (cos yaw, 0, -sin yaw)
  sum, normalized, eased. Move x then z, each against walls, so the player
  slides.

SHARED PLAY: your avatar, physics and camera are local. With the net helper,
the module already posts a pose at most every 80 ms while moving and every
1.5 s at rest, with a timer while hidden. Send a lasting world change as one
row and let it own the cadence; never add a second loop or send timer for
movement. Load the multiplayer skill for presence, rounds, hits and shared
actors.

GENRES: starting points, not rules.
- FPS: first person. Walk 4.5 m/s, Shift x1.6, Space jump, C crouch at half
  speed, start k 10, stop k 15, FOV 75.
- Third-person action: third person, jumps like the box.
- Farm or cozy sim: top-down at k 4 from a high 3/4 view, 3 to 4 tiles/s, E
  uses the highlighted tile in front. No mouse look.
- Top-down RPG: 8-way, 4 to 6 tiles/s, k 15.
- Platformer: the box with side-scroll, jumps 2 to 3 tiles, x1.5 gravity
  while falling.
- Pacman: grid, the whole maze in view, 7 to 8 tiles/s.
- Sokoban, roguelike: steps, and the camera snaps per room.
- Racing: chase. W/S throttle and brake, A/D steer less as speed grows,
  sideways speed eased to 0 at k 6 (2 to drift). Never instant top speed.
- Flight, space: chase at k 6. W thrusts along facing, A/D roll, mouse pitch.
  No gravity, drag k 0.3, a top speed, no stop on release.
`
