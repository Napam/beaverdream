package skills

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/Napam/beaverdream/lib/webmaster/internal/jsrun"
)

// entitiesHarness imports the served entities module and drives frames by
// hand. The tables below are fixture inputs: the page writes them, the module
// only runs them.
const entitiesHarness = `
import { pathToFileURL } from 'node:url'

const before = new Set(Object.keys(globalThis))
const mod = await import(pathToFileURL(process.argv[2]).href)
const out = { exports: Object.keys(mod), inert: Object.keys(globalThis).filter((k) => !before.has(k)) }

// Fresh fixture tables for each instance so a test never borrows another
// instance's kinds, moves, shots or brains.
function tables() {
  return {
    kinds: {
      scout: { hp: 80, speed: 7, r: 0.4, moves: { KeyX: 'dash', KeyE: 'shoot' } },
      heavy: { hp: 160, speed: 4, r: 0.5, moves: { KeyX: 'slam', KeyQ: 'grow' } },
      giant: { hp: 300, speed: 5, r: 1.2, moves: { KeyX: 'slam', KeyQ: 'shrink' } },
      walker: { hp: 30, speed: 2, r: 0.4, moves: {}, brain: 'chase', max: 6 }
    },
    moves: {
      dash: { cooldown: 0.6, run: (e, p, w) => w.push(e, 18 * p) },
      shoot: { cooldown: 0.15, run: (e, p, w) => w.fire(e, 'bolt') !== null },
      slam: { cooldown: 0.7, charge: 1, min: 0.3, run: () => {} },
      grow: { cooldown: 1, run: (e, p, w) => w.become(e, 'giant') },
      shrink: { cooldown: 1, run: (e, p, w) => w.become(e, 'heavy') }
    },
    shots: { bolt: { speed: 30, range: 25, r: 0.2, damage: 10 } },
    brains: {
      chase: (e, w) => {
        const t = w.nearest(e, (o) => o.player)
        if (!t) { e.mx = e.my = 0; return }
        const d = Math.hypot(t.x - e.x, t.y - e.y) || 1
        e.mx = (t.x - e.x) / d; e.my = (t.y - e.y) / d
        e.face = Math.atan2(e.my, e.mx)
      }
    }
  }
}
function fresh(hooks) {
  const t = tables()
  const w = mod.createEntities({ kinds: t.kinds, moves: t.moves, shots: t.shots, brains: t.brains, ...hooks })
  return { w, t }
}
function run(w, seconds, fps) {
  const n = Math.round(seconds * fps)
  for (let i = 0; i < n; i++) w.frame(1 / fps)
}

// A kind only does what its own table lists: a scout has no grow, a heavy has
// no shoot.
const moves = []
let w = fresh({ onMove: (name, e, p) => moves.push([name, Math.round(p * 100) / 100]) }).w
const scout = w.spawn('scout', 0, 0, true)
const heavy = w.spawn('heavy', 0, 5, true)
w.press(scout, 'KeyQ'); w.release(scout, 'KeyQ')
w.press(heavy, 'KeyE'); w.release(heavy, 'KeyE')
out.wrongKeys = [scout.kind, moves.length]

// Transform: grow swaps the moves and keeps the share of health.
heavy.hp = 80
w.press(heavy, 'KeyQ'); w.release(heavy, 'KeyQ')
out.grown = [heavy.kind, heavy.hp]
w.press(heavy, 'KeyE')
out.grownShoots = moves.length
run(w, 1, 60)

// Charge: a tap is min power, a long hold is full, halfway is in between.
// A held key does nothing until it is released.
function charge(seconds) {
  moves.length = 0
  run(w, 1, 60)
  w.press(heavy, 'KeyX')
  run(w, seconds, 60)
  const during = moves.length
  const bar = w.charging(heavy, 'KeyX')
  w.release(heavy, 'KeyX')
  return [during, Math.round(bar * 100) / 100, moves[0] && moves[0][1]]
}
out.tap = charge(0.05)
out.half = charge(0.68)
out.full = charge(1.5)

// Cooldown: a second slam inside 0.7s is ignored.
moves.length = 0
run(w, 1, 60)
w.press(heavy, 'KeyX'); w.release(heavy, 'KeyX')
run(w, 0.3, 60)
w.press(heavy, 'KeyX'); w.release(heavy, 'KeyX')
out.cooled = moves.length
run(w, 0.5, 60)
w.press(heavy, 'KeyX'); w.release(heavy, 'KeyX')
out.again = moves.length

// Shots fly their range and end there at any frame rate, since the world
// steps in fixed steps.
out.range = {}
for (const fps of [30, 60, 144]) {
  const ends = []
  const shot = fresh({ onShotEnd: (s, why) => ends.push([why, Math.round(s.x * 100) / 100]) })
  const me = shot.w.spawn('scout', 0, 0, true)
  shot.w.press(me, 'KeyE')
  run(shot.w, 0.5, fps)
  const mid = ends.length
  run(shot.w, 1, fps)
  out.range[fps] = [mid, ends]
}

// A shot hits the first thing in its path, never its owner; three kill a
// walker. No brain here, so the walker stands still.
const hits = [], deaths = []
w = fresh({ brains: {}, onHit: (s, e) => hits.push(e.kind), onDeath: (e) => deaths.push(e.kind) }).w
const me = w.spawn('scout', 0, 0, true)
w.spawn('walker', 10, 0)
for (let i = 0; i < 3; i++) { w.press(me, 'KeyE'); run(w, 0.6, 60) }
out.hits = hits
out.deaths = [deaths, w.things.length]

// Walls stop shots and bodies at their edge, not their center: the wall is
// at x = 2 and the dash alone would carry the scout past 2.5.
const wall = []
w = fresh({ blocked: (x, y, r) => x + r > 2, onShotEnd: (s, why) => wall.push([why, Math.round(s.x * 100) / 100]) }).w
const shooter = w.spawn('scout', 0, 0, true)
w.press(shooter, 'KeyE')
w.press(shooter, 'KeyX')
run(w, 1, 60)
out.wall = wall
out.wallX = Math.round(shooter.x * 100) / 100
const dash = fresh()
const dasher = dash.w.spawn('scout', 0, 0, true)
dash.w.press(dasher, 'KeyX')
run(dash.w, 1, 60)
out.dashAlone = Math.round(dasher.x * 100) / 100
out.dashSettles = Math.abs(dasher.vx) < 0.05

// The shot pool never grows, and a full pool returns null instead of a shot.
let fired = 0
w = fresh({ onMove: () => fired++ }).w
const gun = w.spawn('scout', 0, 0, true)
for (let i = 0; i < 400; i++) { gun.cool = {}; w.press(gun, 'KeyE') }
out.pool = [w.shots.length, w.shots.filter((s) => s.on).length, fired]

// Spawning: never within min of a player, and never past the kind's max.
w = fresh().w
const p1 = w.spawn('scout', 5, 5, true)
const p2 = w.spawn('scout', 15, 15, true)
let closest = Infinity, made = 0
for (let i = 0; i < 50; i++) {
  const e = w.spawnAway('walker', { x: 0, y: 0, w: 40, h: 40 }, 6)
  if (!e) continue
  made++
  closest = Math.min(closest, Math.hypot(e.x - p1.x, e.y - p1.y), Math.hypot(e.x - p2.x, e.y - p2.y))
}
out.spawn = [made, closest >= 6]
w = fresh().w
w.spawn('scout', 5, 5, true)
out.noRoom = w.spawnAway('walker', { x: 0, y: 0, w: 10, h: 10 }, 100)

// Brains: a walker closes on the nearest player and faces it.
w = fresh().w
w.spawn('scout', 0, 0, true)
const chaser = w.spawn('walker', 10, 0)
run(w, 1, 60)
out.chase = Math.round(chaser.x * 100) / 100
out.chaseFace = Math.round(chaser.face * 100) / 100

// Input: mx and my move at the kind's speed along any direction.
w = fresh().w
const walkerMe = w.spawn('scout', 0, 0, true)
walkerMe.mx = 1; walkerMe.my = 1
run(w, 2, 60)
out.diagonalSpeed = Math.round(Math.hypot(walkerMe.vx, walkerMe.vy) * 100) / 100

// A driven thing is moved by the page: the world runs its timers, not its
// body.
w = fresh().w
const driven = w.spawn('scout', 3, 3, true)
driven.driven = true; driven.mx = 1
w.press(driven, 'KeyX')
run(w, 0.5, 60)
out.driven = [driven.x, driven.y, driven.cool.dash < 0.6]

// A long pause runs at most 0.1s of steps.
const paused = fresh()
let steps = 0
paused.t.brains.count = () => { steps++ }
paused.t.kinds.walker.brain = 'count'
paused.w.spawn('walker', 0, 0)
paused.w.frame(5)
out.pauseSteps = steps

// A charge move without min starts at 0, and become is open to the page.
const powers = []
const plain = fresh({ onMove: (name, e, p) => powers.push(p) })
plain.t.moves.slam.min = undefined
const big = plain.w.spawn('heavy', 0, 0, true)
plain.w.press(big, 'KeyX'); plain.w.release(big, 'KeyX')
out.noMin = powers
plain.w.become(big, 'giant')
out.become = big.kind

// Drawing blends: one and a half steps run one step and leave alpha at a
// half, with px one step behind x.
w = fresh().w
const runner = w.spawn('scout', 0, 0, true)
runner.mx = 1
const alpha = w.frame(1.5 / 60)
out.alpha = [Math.round(alpha * 100) / 100, runner.px < runner.x]

// The dead do nothing, and a kind whose brain is not written yet still steps.
let lateMoves = 0
const dead = fresh({ onMove: () => lateMoves++ })
const ghost = dead.w.spawn('scout', 0, 0, true)
ghost.hp = 0
dead.w.press(ghost, 'KeyX')
dead.t.kinds.walker.brain = 'unwritten'
dead.w.spawn('walker', 5, 5)
run(dead.w, 0.1, 60)
out.dead = [lateMoves, dead.w.things.length]

console.log(JSON.stringify(out))
`

// entitiesInstanceHarness checks that two instances share no entities, shots,
// timing or tables, and that a callback gets its own instance.
const entitiesInstanceHarness = `
import { pathToFileURL } from 'node:url'

const mod = await import(pathToFileURL(process.argv[2]).href)
const out = {}

function tables() {
  return {
    kinds: {
      scout: { hp: 80, speed: 7, r: 0.4, moves: { KeyE: 'shoot' } },
      prey: { hp: 5, speed: 0, r: 0.4, moves: {} }
    },
    moves: { shoot: { cooldown: 0, run: (e, p, w) => w.fire(e, 'bolt') !== null } },
    shots: { bolt: { speed: 30, range: 25, r: 0.2, damage: 5 } },
    brains: {}
  }
}

const seen = {}
function recorder(tag) {
  return {
    onMove: (name, e, p, w) => { seen[tag + 'Move'] = w },
    onHit: (s, e, w) => { seen[tag + 'Hit'] = w },
    onShotEnd: (s, why, w) => { seen[tag + 'End'] = w },
    onDeath: (e, w) => { seen[tag + 'Death'] = w }
  }
}

const a = mod.createEntities({ ...tables(), ...recorder('a') })
const b = mod.createEntities({ ...tables(), ...recorder('b') })

const ea = a.spawn('scout', 0, 0, true)
const eb = b.spawn('scout', 10, 10, true)
out.lists = [a.things.length, b.things.length, a.things === b.things, a.shots === b.shots, a !== b]

// A half step in one instance stays in that instance: the other half does not
// finish it, and the other's own half is its own.
ea.mx = 1
a.frame(0.5 / 60)
b.frame(0.5 / 60)
out.timing = [b.things[0].x === 10, ea.x === 0]
a.frame(0.5 / 60)
out.timing.push(ea.x > 0, b.things[0].x === 10)

// A shot fired here never appears in the other pool.
a.press(ea, 'KeyE')
out.pools = [a.shots.filter((s) => s.on).length, b.shots.filter((s) => s.on).length]

// A spawn and a hit in one instance report that instance, not the other.
const prey = a.spawn('prey', 1, 0)
out.other = [a.things.length, b.things.length]
for (let i = 0; i < 4; i++) a.frame(1 / 60)
out.hooks = [
  seen.aMove === a && seen.aHit === a && seen.aEnd === a && seen.aDeath === a,
  seen.bMove === undefined && seen.bHit === undefined && seen.bEnd === undefined && seen.bDeath === undefined
]
out.dead = [a.things.length, b.things.length]
out.keep = [a.things[0] === ea, b.things[0] === eb]

console.log(JSON.stringify(out))
`

// entitiesModule is the built module the served page loads.
func entitiesModule(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs("../../../web/assets/bd/entities.mjs")
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestEntitiesWorld(t *testing.T) {
	out := jsrun.RunModule(t, entitiesModule(t), entitiesHarness, "")
	t.Logf("%s", out)
	var got struct {
		Exports          []string
		Inert            []string
		WrongKeys        []any
		Grown            []any
		GrownShoots      int
		Tap, Half, Full  []float64
		Cooled, Again    int
		Range            map[string][]json.RawMessage
		Hits             []string
		Deaths           []json.RawMessage
		Wall             json.RawMessage
		WallX, DashAlone float64
		DashSettles      bool
		ChaseFace        float64
		DiagonalSpeed    float64
		Driven           []any
		PauseSteps       int
		NoMin            []float64
		Become           string
		Pool             []int
		Spawn            []any
		NoRoom           any
		Chase            float64
		Alpha            []any
		Dead             []int
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, out)
	}
	if fmt.Sprint(got.Exports) != "[createEntities]" {
		t.Errorf("exports = %v, want only createEntities", got.Exports)
	}
	if len(got.Inert) != 0 {
		t.Errorf("importing the module added globals %v", got.Inert)
	}
	if fmt.Sprint(got.WrongKeys) != "[scout 0]" {
		t.Errorf("keys a kind does not list = %v, want [scout 0]: nothing ran", got.WrongKeys)
	}
	if fmt.Sprint(got.Grown) != "[giant 150]" || got.GrownShoots != 1 {
		t.Errorf(
			"grow = %v with %d moves, want [giant 150] and only the grow",
			got.Grown,
			got.GrownShoots,
		)
	}
	for name, c := range map[string][]float64{"tap": got.Tap, "half": got.Half, "full": got.Full} {
		exp := map[string]float64{"tap": 0.3, "half": 0.65, "full": 1}[name]
		if len(c) != 3 || c[0] != 0 || c[1] != exp || c[2] != exp {
			t.Errorf("%s charge = %v, want [0 %v %v]", name, c, exp, exp)
		}
	}
	if got.Cooled != 1 || got.Again != 2 {
		t.Errorf("slams during the cooldown %d, after %d; want 1 and 2", got.Cooled, got.Again)
	}
	for _, fps := range []string{"30", "60", "144"} {
		if r := got.Range[fps]; len(r) != 2 || string(r[0]) != "0" ||
			string(r[1]) != `[["range",25]]` {
			t.Errorf("shot at %s fps = %s, want in flight at 0.5s and ended at 25", fps, r)
		}
	}
	if fmt.Sprint(got.Hits) != "[walker walker walker]" ||
		len(
			got.Deaths,
		) != 2 || string(got.Deaths[0]) != `["walker"]` || string(got.Deaths[1]) != "1" {
		t.Errorf("hits %v deaths %s, want three hits and the walker gone", got.Hits, got.Deaths)
	}
	if string(got.Wall) != `[["wall",2]]` || got.WallX < 1.5 || got.WallX > 1.6 {
		t.Errorf(
			"wall: shot %s, scout at %v; want the shot ended at the wall and the scout's edge at 2",
			got.Wall,
			got.WallX,
		)
	}
	if got.DashAlone < 2.5 || !got.DashSettles {
		t.Errorf("a dash with no wall went %v and settles %v; want past 2.5 and back to rest",
			got.DashAlone, got.DashSettles)
	}
	if fmt.Sprint(got.Pool) != "[200 200 200]" {
		t.Errorf("pool [size live moves] = %v, want [200 200 200]", got.Pool)
	}
	if fmt.Sprint(got.Spawn) != "[6 true]" || got.NoRoom != nil {
		t.Errorf(
			"spawn [made far] = %v, no room = %v; want [6 true] and null",
			got.Spawn,
			got.NoRoom,
		)
	}
	if got.Chase < 8.2 || got.Chase > 8.5 || got.ChaseFace != 3.14 {
		t.Errorf(
			"walker after 1s at x = %v facing %v, want about 8.33 facing pi",
			got.Chase,
			got.ChaseFace,
		)
	}
	if got.DiagonalSpeed != 7 {
		t.Errorf("diagonal input reached speed %v, want the scout's 7", got.DiagonalSpeed)
	}
	if fmt.Sprint(got.Driven) != "[3 3 true]" {
		t.Errorf("driven [x y cooling] = %v, want [3 3 true]: unmoved, timers running", got.Driven)
	}
	if fmt.Sprint(got.Dead) != "[0 1]" {
		t.Errorf(
			"dead thing [moves run, things left with an unwritten brain] = %v, want [0 1]",
			got.Dead,
		)
	}
	if got.PauseSteps != 6 {
		t.Errorf("a 5s frame ran %d steps, want 6 (0.1s)", got.PauseSteps)
	}
	if fmt.Sprint(got.NoMin) != "[0]" || got.Become != "giant" {
		t.Errorf(
			"a tap without min gave %v and become gave %q; want [0] and giant",
			got.NoMin,
			got.Become,
		)
	}
	if fmt.Sprint(got.Alpha) != "[0.5 true]" {
		t.Errorf("blend = %v, want [0.5 true]", got.Alpha)
	}
}

func TestEntitiesInstances(t *testing.T) {
	out := jsrun.RunModule(t, entitiesModule(t), entitiesInstanceHarness, "")
	t.Logf("%s", out)
	var got struct {
		Lists  []any
		Timing []bool
		Pools  []int
		Hooks  []bool
		Other  []int
		Dead   []int
		Keep   []bool
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, out)
	}
	if len(got.Lists) != 5 || fmt.Sprint(got.Lists) != "[1 1 false false true]" {
		t.Errorf("lists = %v, want [1 1 false false true]: separate instances and lists", got.Lists)
	}
	if len(got.Timing) != 4 || !got.Timing[0] || !got.Timing[1] || !got.Timing[2] ||
		!got.Timing[3] {
		t.Errorf("timing = %v, want four true: each instance keeps its own step", got.Timing)
	}
	if fmt.Sprint(got.Pools) != "[1 0]" {
		t.Errorf("live shots per instance = %v, want [1 0]", got.Pools)
	}
	if fmt.Sprint(got.Hooks) != "[true true]" {
		t.Errorf("callbacks saw their own instance = %v, want [true true]", got.Hooks)
	}
	if fmt.Sprint(got.Other) != "[2 1]" {
		t.Errorf("entity counts after a spawn = %v, want [2 1]", got.Other)
	}
	if fmt.Sprint(got.Dead) != "[1 1]" {
		t.Errorf("entity counts after a death = %v, want [1 1]", got.Dead)
	}
	if fmt.Sprint(got.Keep) != "[true true]" {
		t.Errorf("each instance kept its own entity = %v, want [true true]", got.Keep)
	}
}
