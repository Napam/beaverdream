package skills

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/Napam/beaverdream/lib/webmaster/internal/jsrun"
)

// feelModule is the built module the served page loads.
func feelModule(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs("../../../web/assets/bd/feel.mjs")
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// feelHarness imports feel.mjs, drives frames by hand and reports what the
// numbers did. Importing the module alone must touch no browser service.
const feelHarness = `
import assert from 'node:assert/strict'
import { pathToFileURL } from 'node:url'

;(async () => {
const before = new Set(Object.keys(globalThis))
const mod = await import(pathToFileURL(process.argv[2]).href)
const { createEffects } = mod
const out = { exports: Object.keys(mod), inert: Object.keys(globalThis).filter((k) => !before.has(k)) }
let handlers = {}

const EVENTS = {
  shot:  { trauma: 0.04, stop: 0,    burst: 3,  speed: 90,  life: 0.15, size: 2, tone: 880, buzz: 0 },
  land:  { trauma: 0.3,  stop: 0,    burst: 8,  speed: 120, life: 0.4,  size: 3, tone: 110, buzz: 20 },
  hit:   { trauma: 0.35, stop: 0.06, burst: 12, speed: 220, life: 0.35, size: 3, tone: 330, buzz: 40 },
  smash: { trauma: 0.5,  stop: 0.04, burst: 24, speed: 260, life: 0.8,  size: 4, tone: 90,  buzz: 60 },
  kill:  { trauma: 0.6,  stop: 0.12, burst: 32, speed: 320, life: 0.7,  size: 4, tone: 60,  buzz: 120 }
}

function fresh(extra, events) {
  handlers = {}
  globalThis.addEventListener = (type, fn) => { handlers[type] = fn }
  for (const k of ['performance', 'AudioContext', 'navigator', 'matchMedia']) {
    if (extra && k in extra) Object.defineProperty(globalThis, k, { value: extra[k], configurable: true, writable: true })
  }
  return createEffects(events || EVENTS)
}
function run(fx, seconds, fps, each) {
  const n = Math.round(seconds * fps)
  let game = 0
  for (let i = 0; i < n; i++) { game += fx.update(1 / fps); if (each) each(fx, i) }
  return game
}
function amp(fx, seconds) {
  let m = 0
  run(fx, seconds, 60, (f) => { m = Math.max(m, Math.hypot(f.shake.x, f.shake.y)) })
  return m
}
function live(fx) { let n = 0; fx.each(() => n++); return n }

// Shake: grows with trauma squared, caps at full trauma, and is gone once the
// trauma has decayed.
let fx = fresh()
fx.impact('land', { x: 0, y: 0 })
out.landAmp = amp(fx, 0.05)
fx = fresh()
fx.impact('kill', { x: 0, y: 0 })
out.killAmp = amp(fx, 0.05)
fx = fresh()
for (let i = 0; i < 20; i++) fx.impact('kill', { x: 0, y: 0 })
out.capAmp = amp(fx, 0.05)
run(fx, 1 / 1.5, 60)
out.afterDecay = Math.hypot(fx.shake.x, fx.shake.y)

// An impact without a place happens at the listener.
fx = fresh(); fx.at.x = 300; fx.at.y = 40
fx.impact('smash')
out.noPlaceAmp = amp(fx, 0.05)
let atListener = true
fx.each((p) => { if (Math.hypot(p.x - 300, p.y - 40) > 60 || p.z !== 0 || p.vz !== 0) atListener = false })
out.noPlaceAtListener = atListener

// Distance: an impact past HEAR adds nothing, unless it is mine.
fx = fresh(); fx.at.x = 0
fx.impact('kill', { x: 900, y: 0 })
out.farAmp = amp(fx, 0.1)
fx = fresh()
fx.impact('kill', { x: 900, y: 0 }, 1, true)
out.farMineAmp = amp(fx, 0.1)

// Hum shakes only on the frames it is called.
fx = fresh()
fx.hum(0.5); fx.update(1 / 60)
out.humOn = Math.hypot(fx.shake.x, fx.shake.y) + Math.abs(fx.shake.roll)
fx.update(1 / 60); fx.update(1 / 60)
out.humOff = Math.hypot(fx.shake.x, fx.shake.y) + Math.abs(fx.shake.roll)

// Hit stop: only my own hits freeze, two stops do not add up, and the game
// gets its dt back after.
fx = fresh()
fx.impact('hit', { x: 0, y: 0 })
out.othersStop = run(fx, 0.1, 60)
fx = fresh()
fx.impact('kill', { x: 0, y: 0 }, 1, true)
fx.impact('kill', { x: 0, y: 0 }, 1, true)
out.frozen = run(fx, 0.1, 60)
out.resumed = run(fx, 0.1, 60)

// Particles: the pool never grows, every one dies within its life, and the
// shake decays the same at any frame rate.
fx = fresh()
for (let i = 0; i < 100; i++) fx.impact('kill', { x: 0, y: 0, z: 0 })
out.live = live(fx)
let fades = true; fx.each((p, f) => { if (f < 0 || f > 1) fades = false })
out.fades = fades
run(fx, 1, 60)
out.liveAfter = live(fx)
let flatZ = true
fx = fresh(); fx.impact('smash', { x: 5, y: 5 }); run(fx, 0.2, 60)
fx.each((p) => { if (p.z !== 0) flatZ = false })
out.flatZ = flatZ

// Full trauma is gone after 1/DECAY seconds at any frame rate.
out.decay = {}
for (const fps of [30, 144]) {
  fx = fresh(); fx.impact('kill', { x: 0, y: 0 }); fx.impact('kill', { x: 0, y: 0 })
  run(fx, 0.7, fps)
  out.decay[fps] = Math.hypot(fx.shake.x, fx.shake.y)
}

// Squash: settling an untouched body keeps it at rest.
const untouched = {}
assert.equal(createEffects({}).settle(untouched, 0.016), 0)
assert.deepEqual(untouched, { pop: 0, popV: 0, flash: 0 })

// A pop overshoots once and settles near zero within half a second.
fx = fresh()
const body = {}
fx.pop(body, 0.3)
let low = 0
for (let i = 0; i < 30; i++) low = Math.min(low, fx.settle(body, 1 / 60))
out.overshoot = low
for (let i = 0; i < 30; i++) fx.settle(body, 1 / 60)
out.settled = Math.abs(body.pop)
out.flash = body.flash

// Sound: nothing before a gesture, a capped number of voices after one, and
// nothing when muted. Rumble only for my own events. A gesture alone opens no
// audio context: the fallback tone opens it when a tone actually plays.
let made = 0, contexts = 0, rumbles = 0, vibrated = 0, fakeNow = 0
const fake = {
  performance: { now: () => fakeNow * 1000 },
  AudioContext: function () {
    contexts++
    this.state = 'running'; this.currentTime = 0; this.destination = {}
    const param = () => ({ setValueAtTime() {}, exponentialRampToValueAtTime() {} })
    this.createOscillator = () => { made++; return { frequency: param(), connect() {}, start() {}, stop() {} } }
    this.createGain = () => ({ gain: param(), connect() {} })
  },
  navigator: {
    getGamepads: () => [null, { vibrationActuator: { playEffect: () => { rumbles++; return Promise.resolve() } } }],
    vibrate: () => { vibrated++ },
  },
  matchMedia: () => ({ matches: true }),
}
fx = fresh(fake)
fx.impact('hit', { x: 0, y: 0 })
out.beforeGesture = made
out.contextsBeforeGesture = contexts
handlers.pointerdown()
out.contextsAfterGesture = contexts
for (let i = 0; i < 20; i++) fx.impact('hit', { x: 0, y: 0 })
out.voices = made
fx = fresh(fake); made = 0; handlers.keydown(); fx.muted = true
fx.impact('hit', { x: 0, y: 0 })
out.muted = made
rumbles = 0; vibrated = 0
fx.impact('hit', { x: 0, y: 0 })
out.othersRumble = rumbles + vibrated
fx.impact('hit', { x: 0, y: 0 }, 1, true)
out.mineRumble = [rumbles, vibrated]
// Named sounds: nothing before a gesture or when muted, quieter far away,
// one per name inside the cooldown, and a cap on a burst of different names.
const played = []
const synth = (...a) => { played.push(a) }
const table = { coin: [, , 1675], thud: [0.8, , 129], b: [], c: [], d: [], e: [], f: [], g: [] }
fx = fresh(fake)
fx.sounds(table, synth)
fx.sound('coin', { x: 0, y: 0 })
out.soundBeforeGesture = played.length
handlers.pointerdown()
fx.sound('coin', { x: 0, y: 0 })
fx.sound('coin', { x: 0, y: 0 })
out.soundCooldown = played.length
fakeNow += 0.1
fx.sound('thud', { x: 400, y: 0 })
out.soundVolumes = [played[0][0], played[1][0]]
fx.sound('coin', { x: 900, y: 0 })
out.soundFar = played.length
fx.sound('nope')
fx.muted = true
fakeNow += 0.1
fx.sound('coin', { x: 0, y: 0 })
out.soundMuted = played.length
fx.muted = false
played.length = 0
fakeNow += 1
for (const n of ['coin', 'thud', 'b', 'c', 'd', 'e', 'f', 'g']) fx.sound(n, { x: 0, y: 0 })
out.soundBurst = played.length
fakeNow += 0.3
fx.sound('coin', { x: 0, y: 0 })
out.soundAfterBurst = played.length
played.length = 0
const withSound = Object.assign({}, EVENTS, { hit: Object.assign({}, EVENTS.hit, { sound: 'thud' }) })
fx = fresh(fake, withSound); handlers.keydown()
fx.sounds(table, synth)
let tones = made
fx.impact('hit', { x: 0, y: 0 })
out.eventSound = [played.length, made === tones]
fx.impact('nope', { x: 0, y: 0 })

// A long frame is capped at 1/30, so the spring and the game stay stable
// after a hidden tab.
fx = fresh()
out.capped = fx.update(0.25)
const slow = {}
fx.pop(slow, 0.3)
for (let i = 0; i < 6; i++) fx.settle(slow, fx.update(0.25))
out.slowPop = Math.abs(slow.pop)

// Many hits in a row never squash a body past flat.
const mashed = {}
for (let i = 0; i < 10; i++) fx.pop(mashed, 0.4)
out.mashedPop = mashed.pop

// An impact without y, as a 3D page might send, leaves the shake a number.
fx = fresh()
fx.impact('hit', { x: 0, z: 0 })
fx.update(1 / 60)
out.noY = [fx.shake.x, fx.shake.y, fx.shake.roll].every(Number.isFinite)

console.log(JSON.stringify(out))
})().catch((e) => { console.error(e); process.exit(1) })
`

func TestFeelCore(t *testing.T) {
	out := jsrun.RunModule(t, feelModule(t), feelHarness, "")
	t.Logf("%s", out)
	var got struct {
		Exports, Inert                       []string
		LandAmp, KillAmp, CapAmp, AfterDecay float64
		FarAmp, FarMineAmp, HumOn, HumOff    float64
		OthersStop, Frozen, Resumed          float64
		Live, LiveAfter                      int
		Fades, FlatZ                         bool
		Decay                                map[string]float64
		Overshoot, Settled, Flash            float64
		BeforeGesture, Voices, Muted         int
		ContextsBeforeGesture                int
		ContextsAfterGesture                 int
		SoundBeforeGesture, SoundCooldown    int
		SoundFar, SoundMuted                 int
		SoundBurst, SoundAfterBurst          int
		SoundVolumes                         []float64
		EventSound                           []any
		OthersRumble                         int
		MineRumble                           []int
		Capped, SlowPop                      float64
		NoY                                  bool
		NoPlaceAmp, MashedPop                float64
		NoPlaceAtListener                    bool
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, out)
	}
	if len(got.Exports) != 1 || got.Exports[0] != "createEffects" {
		t.Errorf("exports = %v, want only createEffects", got.Exports)
	}
	if len(got.Inert) != 0 {
		t.Errorf("importing the module added globals %v, want none", got.Inert)
	}
	if !(got.LandAmp > 0.3 && got.LandAmp < got.KillAmp && got.KillAmp < got.CapAmp) {
		t.Errorf(
			"shake land %v kill %v capped %v, want growing with the event",
			got.LandAmp,
			got.KillAmp,
			got.CapAmp,
		)
	}
	if got.CapAmp > 16.01 || got.AfterDecay != 0 {
		t.Errorf("capped shake %v (max 16), after decay %v (want 0)", got.CapAmp, got.AfterDecay)
	}
	for fps, amp := range got.Decay {
		if amp != 0 {
			t.Errorf("full trauma still shakes %v px after 0.7s at %s fps", amp, fps)
		}
	}
	if got.FarAmp != 0 || got.FarMineAmp == 0 {
		t.Errorf(
			"far impact shook %v, far impact of mine shook %v; want 0 and more",
			got.FarAmp,
			got.FarMineAmp,
		)
	}
	if got.NoPlaceAmp == 0 || !got.NoPlaceAtListener {
		t.Errorf(
			"an impact without a place shook %v with particles at the listener %v, want some and true",
			got.NoPlaceAmp,
			got.NoPlaceAtListener,
		)
	}
	if got.MashedPop <= 0 || got.MashedPop >= 1 {
		t.Errorf("ten pops in a row squash to %v, want above 0 and under 1", got.MashedPop)
	}
	if got.HumOn == 0 || got.HumOff != 0 {
		t.Errorf("hum shook %v while called and %v after, want some and 0", got.HumOn, got.HumOff)
	}
	if got.OthersStop < 0.099 || got.Frozen != 0 || got.Resumed < 0.06 {
		t.Errorf("game dt: others' hit %v, my kills %v then %v; want 0.1, 0, over 0.06",
			got.OthersStop, got.Frozen, got.Resumed)
	}
	if got.Live != 500 || got.LiveAfter != 0 || !got.Fades || !got.FlatZ {
		t.Errorf("particles: live %d (pool 500), after 1s %d, fades %v, 2D flat %v",
			got.Live, got.LiveAfter, got.Fades, got.FlatZ)
	}
	if got.Overshoot >= 0 || got.Settled > 0.01 || got.Flash != 0 {
		t.Errorf("pop overshoot %v, settled %v, flash %v; want below 0, near 0, 0",
			got.Overshoot, got.Settled, got.Flash)
	}
	if got.BeforeGesture != 0 || got.Voices != 8 || got.Muted != 0 {
		t.Errorf(
			"sounds before a gesture %d, voices %d (cap 8), muted %d",
			got.BeforeGesture,
			got.Voices,
			got.Muted,
		)
	}
	if got.ContextsBeforeGesture != 0 || got.ContextsAfterGesture != 0 {
		t.Errorf(
			"the fallback audio context opened %d times before a gesture and %d on one, want 0 and 0",
			got.ContextsBeforeGesture,
			got.ContextsAfterGesture,
		)
	}
	if got.SoundBeforeGesture != 0 || got.SoundCooldown != 1 || got.SoundFar != 2 ||
		got.SoundMuted != 2 {
		t.Errorf(
			"sound before a gesture %d, after a repeat %d (want 1), far %d (want 2), muted %d (want 2)",
			got.SoundBeforeGesture,
			got.SoundCooldown,
			got.SoundFar,
			got.SoundMuted,
		)
	}
	if len(got.SoundVolumes) != 2 || got.SoundVolumes[0] != 1 ||
		got.SoundVolumes[1] >= 0.8 || got.SoundVolumes[1] <= 0.3 {
		t.Errorf("volumes %v, want 1 for a sound at the listener and less than 0.8 at 400px",
			got.SoundVolumes)
	}
	if got.SoundBurst != 6 || got.SoundAfterBurst != 7 {
		t.Errorf("a burst of 8 names started %d (cap 6), then one more %d (want 7)",
			got.SoundBurst, got.SoundAfterBurst)
	}
	if len(got.EventSound) != 2 || got.EventSound[0] != 1.0 || got.EventSound[1] != true {
		t.Errorf("an event with a sound played %v, want one named sound and no tone",
			got.EventSound)
	}
	if d := got.Capped - 1.0/30; d > 1e-9 || d < -1e-9 {
		t.Errorf("update(0.25) returned %v, want the 1/30 cap", got.Capped)
	}
	if got.SlowPop > 0.3 {
		t.Errorf("a pop after six 0.25s frames is %v, want settling, not growing", got.SlowPop)
	}
	if !got.NoY {
		t.Error("an impact without y made the shake NaN")
	}
	if got.OthersRumble != 0 || len(got.MineRumble) != 2 || got.MineRumble[0] != 1 ||
		got.MineRumble[1] != 1 {
		t.Errorf(
			"rumble for others %d, for mine %v; want 0 and one pad plus one vibrate",
			got.OthersRumble,
			got.MineRumble,
		)
	}
}

// feelInstancesHarness builds two effects instances with event tables that do
// not overlap, then checks that names, pools, listeners, sounds and mute stay
// on the instance they were given to.
const feelInstancesHarness = `
import { pathToFileURL } from 'node:url'

;(async () => {
const { createEffects } = await import(pathToFileURL(process.argv[2]).href)
const out = {}
const handlers = {}
globalThis.addEventListener = (type, fn) => { (handlers[type] = handlers[type] || []).push(fn) }
function gesture() { for (const fn of handlers.pointerdown || []) fn() }
let fakeNow = 0
const fake = {
  performance: { now: () => fakeNow * 1000 },
  AudioContext: function () {
    this.state = 'running'; this.currentTime = 0; this.destination = {}
    const param = () => ({ setValueAtTime() {}, exponentialRampToValueAtTime() {} })
    this.createOscillator = () => ({ frequency: param(), connect() {}, start() {}, stop() {} })
    this.createGain = () => ({ gain: param(), connect() {} })
  },
}
for (const k of Object.keys(fake)) Object.defineProperty(globalThis, k, { value: fake[k], configurable: true, writable: true })

function live(fx) { let n = 0; fx.each(() => n++); return n }
function peaks(list) {
  const max = list.map(() => 0)
  for (let i = 0; i < 6; i++) {
    list.forEach((fx, j) => {
      fx.update(1 / 60)
      max[j] = Math.max(max[j], Math.hypot(fx.shake.x, fx.shake.y))
    })
  }
  return max
}

const zap = { trauma: 0.4, stop: 0, burst: 5, speed: 100, life: 0.2, size: 2, tone: 0, buzz: 0 }
const thump = { trauma: 0.6, stop: 0, burst: 9, speed: 140, life: 0.3, size: 3, tone: 0, buzz: 0 }
const a = createEffects({ zap })
const b = createEffects({ thump })

// A name only exists in its own table.
a.impact('thump', { x: 0, y: 0 })
b.impact('zap', { x: 0, y: 0 })
out.crossNames = [live(a), live(b)]
a.impact('zap', { x: 0, y: 0 })
b.impact('thump', { x: 0, y: 0 })
out.ownNames = [live(a), live(b)]
b.impact('zap', { x: 0, y: 0 })
out.poolApart = live(a) === 5

// Separate listeners: the same event shakes a and not b.
const near = createEffects({ zap })
const far = createEffects({ zap })
far.at.x = 800
near.impact('zap', { x: 0, y: 0 })
far.impact('zap', { x: 0, y: 0 })
const shaken = peaks([near, far])
out.listeners = [shaken[0] > 0, shaken[1] === 0]

// Separate sound tables and mute: a's table and mute do not reach b.
const playedA = []
const playedB = []
const coin = { trauma: 0, stop: 0, burst: 0, speed: 0, life: 0.1, size: 1, tone: 0, buzz: 0, sound: 'coin' }
const s1 = createEffects({ coin })
const s2 = createEffects({ coin })
s1.sounds({ coin: [, , 900] }, (...a) => playedA.push(a))
s2.sounds({ coin: [, , 120] }, (...a) => playedB.push(a))
gesture()
s1.impact('coin', { x: 0, y: 0 })
s2.impact('coin', { x: 0, y: 0 })
fakeNow += 0.1
s1.muted = true
s1.impact('coin', { x: 400, y: 0 })
s2.impact('coin', { x: 400, y: 0 })
out.soundTables = [playedA.length, playedB.length]
out.muteApart = [s1.muted, s2.muted]

console.log(JSON.stringify(out))
})().catch((e) => { console.error(e); process.exit(1) })
`

func TestFeelTwoInstances(t *testing.T) {
	out := jsrun.RunModule(t, feelModule(t), feelInstancesHarness, "")
	t.Logf("%s", out)
	var got struct {
		CrossNames, OwnNames []int
		PoolApart            bool
		Listeners            []bool
		SoundTables          []int
		MuteApart            []bool
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, out)
	}
	if len(got.CrossNames) != 2 || got.CrossNames[0] != 0 || got.CrossNames[1] != 0 {
		t.Errorf("an event name from the other table made %v particles, want none", got.CrossNames)
	}
	if len(got.OwnNames) != 2 || got.OwnNames[0] != 5 || got.OwnNames[1] != 9 {
		t.Errorf("each instance made %v particles for its own event, want [5 9]", got.OwnNames)
	}
	if !got.PoolApart {
		t.Error("one instance's event touched the other's particle pool")
	}
	if len(got.Listeners) != 2 || !got.Listeners[0] || !got.Listeners[1] {
		t.Errorf("listeners = %v, want the near instance shaken and the far one still",
			got.Listeners)
	}
	if len(got.SoundTables) != 2 || got.SoundTables[0] != 1 || got.SoundTables[1] != 2 {
		t.Errorf("each instance played %v named sounds, want [1 2]", got.SoundTables)
	}
	if len(got.MuteApart) != 2 || !got.MuteApart[0] || got.MuteApart[1] {
		t.Errorf("mute = %v, want the first instance muted and the second not", got.MuteApart)
	}
}

// feelZzfxHarness configures only named ZzFX sounds and an event with tone 0,
// then proves the fallback tone context stays unopened while the synth plays.
const feelZzfxHarness = `
import { pathToFileURL } from 'node:url'

;(async () => {
const { createEffects } = await import(pathToFileURL(process.argv[2]).href)
const out = {}
let contexts = 0, oscillators = 0, handler = null
globalThis.addEventListener = (type, fn) => { if (type === 'pointerdown') handler = fn }
Object.defineProperty(globalThis, 'AudioContext', {
  configurable: true, writable: true,
  value: function () {
    contexts++
    const param = () => ({ setValueAtTime() {}, exponentialRampToValueAtTime() {} })
    this.state = 'running'; this.currentTime = 0; this.destination = {}
    this.createOscillator = () => { oscillators++; return { frequency: param(), connect() {}, start() {}, stop() {} } }
    this.createGain = () => ({ gain: param(), connect() {} })
  },
})
const played = []
const zzfx = (...a) => played.push(a)

const fx = createEffects({
  shot: { trauma: 0.1, stop: 0, burst: 2, speed: 90, life: 0.2, size: 2, tone: 880, buzz: 0 },
  boom: { trauma: 0.2, stop: 0, burst: 3, speed: 120, life: 0.3, size: 3, tone: 0, buzz: 0, sound: 'boom' },
  quiet: { trauma: 0.05, stop: 0, burst: 1, speed: 60, life: 0.1, size: 1, tone: 0, buzz: 0 },
})
fx.sounds({ boom: [, , 120] }, zzfx)

// A gesture alone opens nothing.
handler()
out.afterGesture = contexts
out.soundsBefore = played.length
// ZzFX rows and silent rows never need the fallback tone.
for (let i = 0; i < 10; i++) fx.impact('boom', { x: 0, y: 0 })
for (let i = 0; i < 10; i++) fx.impact('quiet', { x: 0, y: 0 })
out.zzfxOnly = [contexts, oscillators, played.length]
out.volume = played.length ? played[0][0] : -1

// A row with a tone still opens the context once, when the tone plays.
const tone = createEffects({ blip: { trauma: 0.1, stop: 0, burst: 1, speed: 80, life: 0.1, size: 2, tone: 440, buzz: 0 } })
handler()
tone.impact('blip', { x: 0, y: 0 })
tone.impact('blip', { x: 0, y: 0 })
out.tone = [contexts, oscillators]

console.log(JSON.stringify(out))
})().catch((e) => { console.error(e); process.exit(1) })
`

func TestFeelZzfxOnlySkipsFallbackContext(t *testing.T) {
	out := jsrun.RunModule(t, feelModule(t), feelZzfxHarness, "")
	t.Logf("%s", out)
	var got struct {
		AfterGesture int
		SoundsBefore int
		ZzfxOnly     []int
		Volume       float64
		Tone         []int
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, out)
	}
	if got.AfterGesture != 0 || got.SoundsBefore != 0 {
		t.Errorf("a gesture opened %d contexts and played %d sounds before any event, want 0 and 0",
			got.AfterGesture, got.SoundsBefore)
	}
	if len(got.ZzfxOnly) != 3 || got.ZzfxOnly[0] != 0 || got.ZzfxOnly[1] != 0 ||
		got.ZzfxOnly[2] == 0 {
		t.Errorf(
			"the ZzFX-only path opened %v contexts/oscillators and played %d sounds, want 0/0 and some",
			got.ZzfxOnly[:2],
			got.ZzfxOnly[2],
		)
	}
	if got.Volume <= 0 || got.Volume > 1 {
		t.Errorf("a named sound played at volume %v, want above 0 and at most 1", got.Volume)
	}
	if len(got.Tone) != 2 || got.Tone[0] != 1 || got.Tone[1] != 2 {
		t.Errorf("two tone rows opened %v contexts and %v oscillators, want one shared context",
			got.Tone[0], got.Tone[1])
	}
}
