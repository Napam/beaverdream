package skills

import (
	"encoding/json"
	"testing"

	"github.com/Napam/beaverdream/lib/webmaster/internal/jsrun"
)

// controlsHarness imports controls.mjs with fake browser services, drives
// bindKeys with key events and platformer with frames by hand, and reports
// what the numbers and edges did.
const controlsHarness = `
import { pathToFileURL } from 'node:url'

const handlers = {}
let rafCalls = 0
let listenerAdds = 0
globalThis.requestAnimationFrame = () => { rafCalls++ }
globalThis.addEventListener = (type, fn) => { listenerAdds++; handlers[type] = fn }

const { bindKeys, platformer } = await import(pathToFileURL(process.argv[2]).href)
const out = {}
out.importRaf = rafCalls
out.importListeners = listenerAdds

const MAP = [
  '##########',
  '#........#',
  '#........#',
  '#....###.#',
  '#........#',
  '##########']
const BINDINGS = {
  ArrowLeft: 'left', KeyA: 'left', ArrowRight: 'right', KeyD: 'right',
  ArrowUp: 'jump', Space: 'jump', KeyW: 'jump'
}

function key(type, code, opts) {
  opts = opts || {}
  let prevented = false
  handlers[type]({
    code: code,
    key: opts.key || code,
    metaKey: !!opts.meta,
    ctrlKey: !!opts.ctrl,
    altKey: !!opts.alt,
    target: { closest: () => (opts.form ? {} : null) },
    preventDefault: () => { prevented = true }
  })
  return prevented
}

function fresh(active) {
  const keys = bindKeys(BINDINGS, active === undefined ? {} : { active: active })
  const player = platformer({
    map: MAP,
    tileSize: 32,
    body: { x: 48, y: 132, w: 20, h: 28 },
    speed: 220, start: 14, stop: 18,
    gravity: 1800, maxFall: 900,
    jumpSpeed: Math.sqrt(2 * 1800 * 80)
  })
  return { keys: keys, player: player }
}

function frame(s, dt) {
  for (const a of ['left', 'right', 'jump'])
    if (s.keys.held(a)) s.player.press(a)
    else s.player.release(a)
  s.player.update(dt)
  s.keys.clearEdges()
}

function run(s, seconds, fps, each) {
  const n = Math.round(seconds * fps)
  for (let i = 0; i < n; i++) {
    frame(s, 1 / fps)
    if (each) each(s.player.me, i)
  }
}

// Landing: fall from the spawn row onto the floor.
let s = fresh()
out.helperRaf = rafCalls
out.helperListeners = listenerAdds
s.player.me.y = 40
run(s, 1, 60)
out.landBottom = s.player.me.y + s.player.me.h
out.landGround = s.player.me.ground

// Wall: hold right on the floor until the right wall stops the box.
key('keydown', 'ArrowRight')
run(s, 3, 60)
out.wallRight = s.player.me.x + s.player.me.w
out.wallVx = s.player.me.vx
key('keyup', 'ArrowRight')

// Frame-rate independence: 0.3s of holding right from rest, and the height
// of a held jump from the floor.
out.x = {}; out.vx = {}; out.jump = {}
for (const fps of [30, 60, 144]) {
  s = fresh(); run(s, 0.5, fps)
  key('keydown', 'KeyD'); run(s, 0.3, fps)
  out.x[fps] = s.player.me.x; out.vx[fps] = s.player.me.vx
  key('keyup', 'KeyD')

  s = fresh(); run(s, 0.5, fps)
  const floorY = s.player.me.y
  let top = floorY
  key('keydown', 'Space')
  run(s, 1, fps, (me) => { top = Math.min(top, me.y) })
  key('keyup', 'Space')
  out.jump[fps] = floorY - top
}

// A short tap rises less than a held jump.
s = fresh(); run(s, 0.5, 60)
const tapFloor = s.player.me.y
let tapTop = tapFloor
key('keydown', 'Space'); run(s, 0.05, 60); key('keyup', 'Space')
run(s, 1, 60, (me) => { tapTop = Math.min(tapTop, me.y) })
out.tap = tapFloor - tapTop

// Coyote time and the jump buffer: walk off the platform's right edge.
function offLedge(lateSeconds) {
  const ledge = fresh()
  ledge.player.me.x = 200; ledge.player.me.y = 96 - ledge.player.me.h
  run(ledge, 0.2, 60)
  key('keydown', 'ArrowRight')
  for (let i = 0; i < 120 && ledge.player.me.ground; i++) frame(ledge, 1 / 60)
  key('keyup', 'ArrowRight')
  run(ledge, lateSeconds, 60)
  key('keydown', 'Space')
  frame(ledge, 1 / 60)
  const immediate = ledge.player.me.vy < 0
  let later = false
  run(ledge, 0.2, 60, (me) => { if (me.vy < 0) later = true })
  key('keyup', 'Space')
  return { immediate: immediate, later: later }
}
out.coyote = offLedge(0.05)
out.late = offLedge(0.2)

// Two keys for one action: releasing one keeps the action held, and the last
// release gives the edge.
s = fresh()
key('keydown', 'ArrowRight'); key('keydown', 'KeyD')
out.bothHeld = s.keys.held('right')
key('keyup', 'KeyD')
out.oneStillHeld = s.keys.held('right')
out.notReleasedYet = !s.keys.released('right')
key('keyup', 'ArrowRight')
out.lastReleased = s.keys.released('right')

// Held and repeat edges: the first keydown presses, a repeat keeps the action
// held without a new edge, and a held jump jumps once, not again on landing.
s = fresh()
key('keydown', 'Space')
out.firstPress = s.keys.pressed('jump')
out.heldAfterDown = s.keys.held('jump')
s.keys.clearEdges()
key('keydown', 'Space', { repeat: true })
out.repeatNoPress = !s.keys.pressed('jump')
out.heldAfterRepeat = s.keys.held('jump')
key('keyup', 'Space')
out.releaseEdge = s.keys.released('jump')
out.notHeldAfterUp = !s.keys.held('jump')
s.keys.clearEdges()
key('keydown', 'Space')
out.secondPress = s.keys.pressed('jump')
key('keyup', 'Space')

s = fresh(); run(s, 0.5, 60)
key('keydown', 'Space')
let jumps = 0, wasRising = false
run(s, 2.5, 60, (me) => {
  key('keydown', 'Space', { repeat: true })
  const rising = me.vy < 0
  if (rising && !wasRising) jumps++
  wasRising = rising
})
key('keyup', 'Space')
out.repeatJumps = jumps

// Focus loss drops held keys and reports them released; the box coasts.
s = fresh(); run(s, 0.5, 60)
key('keydown', 'KeyD'); run(s, 0.3, 60)
handlers.blur()
out.blurHeld = s.keys.held('right')
out.blurReleased = s.keys.released('right')
run(s, 0.2, 60)
out.blurVx = s.player.me.vx
out.blurCoasts = s.player.me.vx < 50

// Keys typed into the post form do not move the avatar, only arrows and Space
// are kept from scrolling, and unbound keys are left alone.
s = fresh()
key('keydown', 'KeyD', { form: true })
run(s, 0.5, 60)
out.typedVx = s.player.me.vx
// A key pressed with Cmd, Ctrl or Alt is a shortcut and must not move.
s = fresh(); key('keydown', 'KeyD', { meta: true }); run(s, 0.5, 60)
out.shortcutVx = s.player.me.vx
s = fresh(); key('keydown', 'KeyD', { ctrl: true }); run(s, 0.3, 60)
out.ctrlVx = s.player.me.vx
s = fresh(); key('keydown', 'KeyD', { alt: true }); run(s, 0.3, 60)
out.altVx = s.player.me.vx
// A keyup for a key never pressed here does not cut a jump short.
s = fresh(); run(s, 0.5, 60)
key('keydown', 'Space'); run(s, 0.05, 60)
const rising = s.player.me.vy
key('keyup', 'KeyW')
out.strayRelease = s.player.me.vy === rising && rising < 0
key('keyup', 'Space')
// A key let go while Cmd is down sends no keyup on macOS: letting go of Cmd
// drops what is held, so the box coasts to a stop instead of running on.
s = fresh(); run(s, 0.5, 60)
key('keydown', 'KeyD'); run(s, 0.3, 60)
handlers.keyup({ code: 'MetaLeft', key: 'Meta' })
run(s, 0.2, 60)
out.afterCmd = s.player.me.vx < 50

s = fresh()
out.arrowPrevented = key('keydown', 'ArrowLeft')
out.spaceInFormPrevented = key('keydown', 'Space', { form: true })
out.letterPrevented = key('keydown', 'KeyA')
out.otherPrevented = key('keydown', 'PageDown')
out.mapSize = [s.player.W, s.player.H]

// Input outside the play area: no preventDefault and no motion, while a key
// held during play still releases when play stops.
let inPlay = false
s = fresh(() => inPlay)
out.idlePrevented = key('keydown', 'ArrowLeft')
run(s, 0.5, 60)
out.idleVx = s.player.me.vx
inPlay = true
out.playPrevented = key('keydown', 'ArrowRight')
run(s, 0.3, 60)
out.playVx = s.player.me.vx
inPlay = false
key('keyup', 'ArrowRight')
out.idleReleased = s.keys.released('right') && !s.keys.held('right')
out.idleAgainPrevented = key('keydown', 'KeyD')
run(s, 0.2, 60)
out.idleAgainHeld = s.keys.held('right')
out.idleAgainVx = s.player.me.vx

out.totalRaf = rafCalls
console.log(JSON.stringify(out))
`

func TestControlsModule(t *testing.T) {
	out := jsrun.RunModule(t, bdModulePath(t, "controls"), controlsHarness, "")
	var got struct {
		ImportRaf, ImportListeners                 int
		HelperRaf, HelperListeners, TotalRaf       int
		LandBottom, WallRight, WallVx, Tap         float64
		BlurVx, TypedVx, ShortcutVx                float64
		CtrlVx, AltVx, IdleVx, PlayVx, IdleAgainVx float64
		LandGround                                 bool
		X, Vx, Jump                                map[string]float64
		Coyote, Late                               struct{ Immediate, Later bool }
		BothHeld, OneStillHeld, NotReleasedYet     bool
		LastReleased                               bool
		FirstPress, HeldAfterDown, RepeatNoPress   bool
		HeldAfterRepeat, ReleaseEdge               bool
		NotHeldAfterUp, SecondPress                bool
		RepeatJumps                                int
		BlurHeld, BlurReleased, BlurCoasts         bool
		StrayRelease, AfterCmd                     bool
		ArrowPrevented, SpaceInFormPrevented       bool
		LetterPrevented, OtherPrevented            bool
		MapSize                                    []float64
		IdlePrevented, PlayPrevented               bool
		IdleReleased, IdleAgainPrevented           bool
		IdleAgainHeld                              bool
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, out)
	}

	if got.ImportRaf != 0 || got.HelperRaf != 0 || got.TotalRaf != 0 {
		t.Errorf(
			"requestAnimationFrame calls: import %d, setup %d, run %d; want 0",
			got.ImportRaf,
			got.HelperRaf,
			got.TotalRaf,
		)
	}
	if got.ImportListeners != 0 || got.HelperListeners != 3 {
		t.Errorf(
			"listeners: import added %d, one bindKeys added %d; want 0 and 3",
			got.ImportListeners,
			got.HelperListeners,
		)
	}
	if got.LandBottom != 160 || !got.LandGround {
		t.Errorf("landed with bottom %v ground %v, want 160 true", got.LandBottom, got.LandGround)
	}
	if got.WallRight != 288 || got.WallVx != 0 {
		t.Errorf("stopped at %v with vx %v, want flush at 288 with 0", got.WallRight, got.WallVx)
	}
	for _, fps := range []string{"30", "144"} {
		if d := got.X[fps] - got.X["60"]; d > 1 || d < -1 {
			t.Errorf(
				"0.3s of running covers %v px at %sfps and %v at 60fps",
				got.X[fps],
				fps,
				got.X["60"],
			)
		}
		if d := got.Vx[fps] - got.Vx["60"]; d > 0.5 || d < -0.5 {
			t.Errorf(
				"speed after 0.3s is %v at %sfps and %v at 60fps",
				got.Vx[fps],
				fps,
				got.Vx["60"],
			)
		}
	}
	for _, fps := range []string{"30", "60", "144"} {
		if h := got.Jump[fps]; h < 79.5 || h > 80.01 {
			t.Errorf("jump at %sfps rose %v px, want 80", fps, h)
		}
	}
	if got.Tap <= 0 || got.Tap > 0.6*got.Jump["60"] {
		t.Errorf("a tap rose %v px against a full jump of %v", got.Tap, got.Jump["60"])
	}
	if !got.Coyote.Immediate {
		t.Error("a jump 0.05s after leaving the ledge did not fire")
	}
	if got.Late.Immediate {
		t.Error("a jump 0.2s after leaving the ledge fired in the air")
	}
	if !got.Late.Later {
		t.Error("a press shortly before landing was not buffered into a jump")
	}
	if !got.BothHeld || !got.OneStillHeld || !got.NotReleasedYet || !got.LastReleased {
		t.Errorf(
			"two keys for one action: both held %v, one held after a release %v, edge held back %v, last release edge %v; want all true",
			got.BothHeld,
			got.OneStillHeld,
			got.NotReleasedYet,
			got.LastReleased,
		)
	}
	if !got.FirstPress || !got.HeldAfterDown || !got.RepeatNoPress || !got.HeldAfterRepeat {
		t.Errorf(
			"edges: first press %v, held %v, repeat made no edge %v, still held %v; want all true",
			got.FirstPress,
			got.HeldAfterDown,
			got.RepeatNoPress,
			got.HeldAfterRepeat,
		)
	}
	if !got.ReleaseEdge || !got.NotHeldAfterUp || !got.SecondPress {
		t.Errorf(
			"edges: release %v, dropped %v, press again %v; want all true",
			got.ReleaseEdge,
			got.NotHeldAfterUp,
			got.SecondPress,
		)
	}
	if got.RepeatJumps != 1 {
		t.Errorf("holding jump through repeats jumped %d times, want once", got.RepeatJumps)
	}
	if got.BlurHeld || !got.BlurReleased || !got.BlurCoasts {
		t.Errorf(
			"focus loss: held %v, released %v, coasted %v; want false true true",
			got.BlurHeld,
			got.BlurReleased,
			got.BlurCoasts,
		)
	}
	if got.TypedVx != 0 {
		t.Errorf("a key typed into the form moved the avatar: vx %v", got.TypedVx)
	}
	if !got.StrayRelease || !got.AfterCmd {
		t.Errorf(
			"a stray keyup left the jump alone %v, letting go of Cmd dropped the held key %v; want both",
			got.StrayRelease,
			got.AfterCmd,
		)
	}
	if got.ShortcutVx != 0 || got.CtrlVx != 0 || got.AltVx != 0 {
		t.Errorf(
			"a key pressed with Cmd, Ctrl or Alt moved the avatar: vx %v, %v, %v",
			got.ShortcutVx,
			got.CtrlVx,
			got.AltVx,
		)
	}
	if !got.ArrowPrevented || got.SpaceInFormPrevented || got.LetterPrevented ||
		got.OtherPrevented {
		t.Errorf(
			"preventDefault: arrow %v, Space in the form %v, letter %v, PageDown %v; want true false false false",
			got.ArrowPrevented,
			got.SpaceInFormPrevented,
			got.LetterPrevented,
			got.OtherPrevented,
		)
	}
	if len(got.MapSize) != 2 || got.MapSize[0] != 320 || got.MapSize[1] != 192 {
		t.Errorf("platformer W and H are %v, want 320 192", got.MapSize)
	}
	if got.IdlePrevented || got.IdleVx != 0 {
		t.Errorf(
			"input outside the play area: prevented %v, vx %v; want false 0",
			got.IdlePrevented,
			got.IdleVx,
		)
	}
	if !got.PlayPrevented || got.PlayVx < 100 {
		t.Errorf(
			"input in the play area: prevented %v, vx %v; want true and moving",
			got.PlayPrevented,
			got.PlayVx,
		)
	}
	if !got.IdleReleased || got.IdleAgainPrevented || got.IdleAgainHeld || got.IdleAgainVx >= 50 {
		t.Errorf(
			"leaving play: released %v, left alone %v, still held %v, vx %v; want true false false and coasting",
			got.IdleReleased,
			got.IdleAgainPrevented,
			got.IdleAgainHeld,
			got.IdleAgainVx,
		)
	}
}
