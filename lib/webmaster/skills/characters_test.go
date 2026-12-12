package skills

import (
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"testing"

	"github.com/Napam/beaverdream/lib/webmaster/internal/jsrun"
)

// charactersHarness imports the characters module with the vendored three.js
// and drives every plan through scripted movement. Importing the module alone
// must add no globals and touch no browser service.
const charactersHarness = `
import { pathToFileURL } from 'node:url'

;(async () => {
const before = new Set(Object.keys(globalThis))
const mod = await import(pathToFileURL(process.argv[2]).href)
const out = { exports: Object.keys(mod), inert: Object.keys(globalThis).filter((k) => !before.has(k)) }
const THREE = await import(pathToFileURL(process.argv[3]).href)
const kit = mod.characterKit(THREE)
const DT = 1 / 60, v = new THREE.Vector3()

{
  const assert = (await import('node:assert/strict')).default
  const r = kit.rig({ plan: 'quadruped' })
  assert.throws(() => r.add({ on: 'handL' }), error => {
    assert.equal(error.constructor, Error)
    assert.match(error.message, /\bhandL\b/)
    for (const joint of Object.keys(r.joints)) assert(error.message.includes(joint), error.message)
    return true
  })
}

function world(obj) { obj.updateWorldMatrix(true, false); return obj.getWorldPosition(new THREE.Vector3()) }
// local turns a world point into the character's own frame: x left, z forward.
function local(r, p) { return r.root.children[0].worldToLocal(p.clone()) }
function corr(a, b) {
  const ma = a.reduce((s, x) => s + x, 0) / a.length, mb = b.reduce((s, x) => s + x, 0) / b.length
  let ab = 0, aa = 0, bb = 0
  for (let i = 0; i < a.length; i++) { ab += (a[i] - ma) * (b[i] - mb); aa += (a[i] - ma) ** 2; bb += (b[i] - mb) ** 2 }
  return ab / Math.sqrt(aa * bb)
}
// bounds is the box around a figure's meshes, without the outline shells.
function bounds(obj) {
  obj.updateMatrixWorld(true)
  const box = new THREE.Box3()
  obj.traverse((o) => {
    if (!o.isMesh || o.material.side === THREE.BackSide) return
    const pos = o.geometry.attributes.position
    for (let i = 0; i < pos.count; i++) box.expandByPoint(v.fromBufferAttribute(pos, i).applyMatrix4(o.matrixWorld))
  })
  return box
}
function meshes(obj) { let n = 0; obj.traverse((o) => { if (o.isMesh) n++ }); return n }
function finite(r) {
  let ok = true
  r.root.traverse((o) => { for (const k of ['x', 'y', 'z']) if (!Number.isFinite(o.rotation[k]) || !Number.isFinite(o.position[k])) ok = false })
  return ok
}

// walk moves the root along its facing at speed for seconds and records the
// feet, without telling pose anything, the way a remote player is posed.
function walk(r, speed, seconds, yaw, rec) {
  r.root.rotation.y = yaw
  for (let f = 0; f < seconds * 60; f++) {
    r.root.position.x += -Math.sin(yaw) * speed * DT
    r.root.position.z += -Math.cos(yaw) * speed * DT
    r.pose(DT)
    r.root.updateMatrixWorld(true)
    if (rec) rec(f)
  }
}

// Test fixtures: a horse and a few built figures, made the way a page would.
const horse = { plan: 'quadruped', height: 2, leg: 0.38, head: 0.15, eyes: 0.2, snout: 1.3, hoof: true, extras: ['ears', 'tail', 'mane'],
  colors: { main: '#a0704a', second: '#4b3426', muzzle: '#ead9c4' } }
const dog = { plan: 'quadruped', height: 0.7, head: 0.27, leg: 0.32, build: 1, snout: 0.55, extras: ['floppy', 'tail'],
  colors: { main: '#c98b55', second: '#8a5a33', muzzle: '#f7e6cc' } }
const TAU = Math.PI * 2
const recipes = {
  robot: [{ plan: 'biped', build: 0.7, shapes: { head: 'box', torso: 'box', hand: 'ball' }, colors: { main: '#9fb4c7', second: '#5b6b7a', skin: '#d9e2ea', hair: null } }, (r) => {
    r.add({ on: 'head', kind: 'cyl', size: [r.headR * 0.06, r.headR * 0.5], color: '#5b6b7a', at: [0, r.headR * 2.2, 0] })
    r.add({ on: 'head', kind: 'ball', size: [r.headR * 0.15], color: '#e5534b', at: [0, r.headR * 2.5, 0] })
    r.add({ on: 'chest', kind: 'box', size: [r.headR * 0.6, r.headR * 0.45, r.headR * 0.08], color: '#f4c542', at: [0, r.headR * 0.95, r.headR * 0.62] })
  }],
  penguin: [{ plan: 'flyer', height: 0.8, head: 0.22, colors: { main: '#2f3140', muzzle: '#f4a63a' } }, (r, H) => {
    r.scale(r.parts.torso[0], 1, 1.3, 1.15)
    r.parts.wing.forEach((w) => { w.visible = false })
    ;[-1, 1].forEach((s) => r.add({ size: [H * 0.16], at: [s * H * 0.24, H * 0.2, 0], scale: [0.25, 1, 0.5], turn: [0, 0, s * 0.3] }))
    r.add({ size: [H * 0.19], color: '#ffffff', at: [0, H * 0.2, H * 0.19], scale: [1, 1.3, 0.6] })
  }],
  crab: [{ plan: 'bug', legs: 6, height: 0.5, leg: 0.55, sideways: true, extras: [], colors: { main: '#ef6b4f', second: '#c94a35' } }, (r, H) => {
    r.scale(r.parts.torso[0], 1.45, 0.55, 1.15)
    ;[-1, 1].forEach((s) => {
      r.add({ size: [H * 0.15], at: [s * H * 0.55, H * 0.3, H * 0.62] })
      r.add({ size: [H * 0.1], at: [s * H * 0.47, H * 0.38, H * 0.82], scale: [0.8, 0.7, 1.7], turn: [0, -s * 0.5, 0] })
      r.add({ size: [H * 0.1], at: [s * H * 0.47, H * 0.22, H * 0.82], scale: [0.8, 0.7, 1.7], turn: [0, -s * 0.5, 0] })
    })
  }],
  spider: [{ plan: 'bug', legs: 8, height: 0.6, leg: 1.05, eyes: 0.3, extras: [], colors: { main: '#5a4f6b', second: '#3a3540' } }, (r) => { r.scale(r.parts.torso[0], 1.1, 0.95, 1.1) }],
  submarine: [{ plan: 'fish', height: 0.9, face: false, colors: { main: '#f4c542', second: '#f08a3c' } }, (r, H) => {
    ;['fin', 'mouth'].forEach((n) => r.parts[n].forEach((m) => { m.visible = false }))
    r.add({ kind: 'cap', size: [H * 0.1, H * 0.08], at: [0, H * 0.4, -H * 0.05], scale: [0.8, 1, 1.4] })
    r.add({ kind: 'cyl', size: [H * 0.02, H * 0.22], color: '#4a4650', at: [0, H * 0.6, 0] })
    r.add({ kind: 'cyl', size: [H * 0.03, H * 0.08], color: '#4a4650', at: [0, H * 0.7, H * 0.03], turn: [Math.PI / 2, 0, 0] })
    ;[-1, 1].forEach((s) => r.add({ kind: 'cyl', size: [H * 0.06, H * 0.02], color: '#bfe6f5', at: [s * H * 0.29, 0, -H * 0.12], turn: [0, 0, Math.PI / 2] }))
    r.add({ kind: 'cyl', size: [H * 0.13, H * 0.03], color: '#f2efe8', at: [0, H * 0.04, H * 0.55], turn: [Math.PI / 2, 0, 0] })
    r.add({ kind: 'cyl', size: [H * 0.1, H * 0.04], color: '#bfe6f5', at: [0, H * 0.04, H * 0.56], turn: [Math.PI / 2, 0, 0] })
    r.add({ kind: 'cone', size: [H * 0.06, H * 0.1], color: '#4a4650', at: [0, 0, -H * 0.6], turn: [-Math.PI / 2, 0, 0] })
    r.add({ name: 'prop', kind: 'box', size: [H * 0.16, H * 0.035, H * 0.02], color: '#4a4650', at: [0, 0, -H * 0.64], spin: ['z', 14] })
    r.add({ name: 'prop', kind: 'box', size: [H * 0.035, H * 0.16, H * 0.02], color: '#4a4650', at: [0, 0, -H * 0.64], spin: ['z', 14] })
  }],
  ufo: [{ plan: 'ghost', height: 1, colors: { main: '#a8f0c6' } }, (r, H) => {
    ;['skirt', 'hand', 'torso'].forEach((n) => r.parts[n].forEach((m) => { m.visible = false }))
    r.add({ name: 'saucer', size: [H * 0.34], color: '#9aa3ad', at: [0, H * 0.32, 0], scale: [2.1, 0.32, 2.1] })
    for (let i = 0; i < 8; i++) r.add({ size: [H * 0.045], color: '#fff3b0', at: [Math.sin(i / 8 * TAU) * H * 0.66, H * 0.3, Math.cos(i / 8 * TAU) * H * 0.66] })
  }],
}

// Every plan: the height asked for, standing on the ground, finite.
out.plans = {}
for (const plan of kit.plans) {
  const r = kit.rig({ plan, height: 2, extras: ['cape', 'hat', 'ears', 'horns', 'tail', 'wings'] })
  for (let i = 0; i < 30; i++) r.pose(DT, { grounded: true })
  r.root.updateMatrixWorld(true)
  const r2 = kit.rig({ plan, height: 2, extras: [] })
  r2.pose(DT)
  r2.root.updateMatrixWorld(true)
  const plain = bounds(r2.root)
  const soles = r.legs.map((l) => world(l.sole).y)
  // A boat's root is the waterline with the hull below it; a ghost hovers.
  const line = plan === 'boat' ? plain.min.y < -0.3 && plain.min.y > -0.8
    : plan === 'ghost' ? plain.min.y > 0.3 : plain.min.y > -0.01 && plain.min.y < 0.05
  out.plans[plan] = [
    plain.max.y > 1.7 && plain.max.y < 2.25,
    line,
    soles.length === 0 || Math.abs(Math.min(...soles)) < 0.01,
    finite(r),
    !r.joints.head || meshes(r.root) > meshes(r2.root),
  ]
}
out.ghost = (() => { const g = kit.rig({ plan: 'flyer', legs: 0 }); g.pose(DT); g.root.updateMatrixWorld(true); return bounds(g.root).min.y > 0.2 })()

// Legged plans walking: the lowest foot is on the ground every frame, no
// foot goes under it, and a planted foot does not slide.
out.walk = {}
// quadruped is the short-legged pet; quadruped tall opts into horse legs.
const gaits = [['biped', {}, 1.2], ['biped run', {}, 6], ['biped back', {}, -1], ['quadruped', {}, 1.2],
  ['quadruped run', {}, 7], ['quadruped slow', {}, 0.5], ['quadruped tall', { leg: 0.5, head: 0.14 }, 1.2],
  ['quadruped tall run', { leg: 0.5, head: 0.14 }, 7], ['quadruped horse', horse, 1.6], ['quadruped horse run', horse, 8],
  ['bug', { legs: 8 }, 0.8], ['flyer', {}, 1.2]]
for (const [name, extra, speed] of gaits) {
  const r = kit.rig({ plan: name.split(' ')[0], height: 1.8, ...extra })
  walk(r, 0, 0.5, 0.7)
  walk(r, speed, 1, 0.7)
  let lowest = 0, under = 0, slide = 0, flight = 0
  const planted = r.legs.map(() => null)
  walk(r, speed, 3, 0.7, () => {
    const ys = r.legs.map((l) => world(l.sole))
    const low = Math.min(...ys.map((p) => p.y))
    lowest = Math.max(lowest, Math.abs(low))
    if (low > 0.01) flight++
    under = Math.min(under, ...ys.map((p) => p.y))
    ys.forEach((p, i) => {
      if (p.y < 0.002) {
        if (planted[i]) slide = Math.max(slide, Math.hypot(p.x - planted[i].x, p.z - planted[i].z))
        else planted[i] = p.clone()
      } else planted[i] = null
    })
  })
  // A walk always has a foot down; a run has moments with none.
  out.walk[name] = [name.endsWith('run') ? flight > 10 : lowest < 0.004, under > -0.004, slide < 0.02]
}

// Gaits: a biped's legs alternate and its arms swing against them; a
// quadruped trots in diagonal pairs; the body bobs twice per cycle.
{
  const r = kit.rig({ plan: 'biped' })
  walk(r, 1.2, 1, 0)
  const u0 = [], u1 = [], a0 = [], ys = []
  let wraps = 0, lastCycle = r.motion.cycle
  walk(r, 1.2, 3, 0, () => {
    const m = r.motion
    u0.push(m.legs[0].u); u1.push(m.legs[1].u); a0.push(m.arms[0].swing); ys.push(r.joints.body.position.y)
    if (m.cycle < lastCycle) wraps++
    lastCycle = m.cycle
  })
  let dips = 0
  for (let i = 1; i < ys.length - 1; i++) if (ys[i] < ys[i - 1] && ys[i] <= ys[i + 1]) dips++
  out.biped = [corr(u0, u1) < -0.9, corr(a0, u1) > 0.9, wraps >= 2, Math.abs(dips - 2 * wraps) <= 1]

  const q = kit.rig({ plan: 'quadruped' })
  walk(q, 1.5, 1, 0)
  const legs = [[], [], [], []]
  walk(q, 1.5, 2, 0, () => q.motion.legs.forEach((l, i) => legs[i].push(l.u)))
  // legs: front left, front right, back left, back right
  out.trot = [corr(legs[0], legs[3]) > 0.9, corr(legs[1], legs[2]) > 0.9, corr(legs[0], legs[1]) < -0.9]
}

// Lean: running forward leans the head ahead of the hips; turning left
// leans into the turn, to the left.
{
  const r = kit.rig({ plan: 'biped' })
  walk(r, 6, 1.5, 0)
  const ahead = local(r, world(r.joints.head)).z - local(r, world(r.joints.body)).z
  let yaw = 0
  for (let f = 0; f < 90; f++) {
    yaw += 1.5 * DT
    r.root.rotation.y = yaw
    r.root.position.x += -Math.sin(yaw) * 6 * DT
    r.root.position.z += -Math.cos(yaw) * 6 * DT
    r.pose(DT)
  }
  r.root.updateMatrixWorld(true)
  const left = local(r, world(r.joints.head)).x - local(r, world(r.joints.body)).x
  out.lean = [ahead > 0.05, left > 0.05]
}

// Jump and land: legs tuck while rising, the body dips on landing and
// comes back up.
{
  const r = kit.rig({ plan: 'biped' })
  for (let i = 0; i < 60; i++) r.pose(DT, { grounded: true })
  const rest = r.joints.body.position.y
  let vy = 7, tuck = 0, dip = rest, after = 0
  for (let f = 0; f < 150; f++) {
    const air = r.root.position.y > 0 || vy > 0
    if (air) { vy -= 20 * DT; r.root.position.y = Math.max(0, r.root.position.y + vy * DT) }
    r.pose(DT, { grounded: !air })
    r.root.updateMatrixWorld(true)
    if (air && vy > 2) tuck = Math.max(tuck, Math.min(...r.legs.map((l) => world(l.sole).y)) - r.root.position.y)
    if (!air) dip = Math.min(dip, r.joints.body.position.y)
    after = r.joints.body.position.y
  }
  out.jump = [tuck > 0.1, rest - dip > 0.05, Math.abs(after - rest) < 0.01]
}

// A remote jump, posed from the root alone: legs tuck in the air, the body
// dips on landing. A flyer cruising above the ground keeps its wings open.
{
  const r = kit.rig({ plan: 'biped' })
  for (let i = 0; i < 60; i++) r.pose(DT)
  const rest = r.joints.body.position.y
  let vy = 7, y = 0, air = 1, dip = rest
  for (let f = 0; f < 120; f++) {
    if (y > 0 || vy > 0) { vy -= 20 * DT; y = Math.max(0, y + vy * DT) }
    r.root.position.y = y
    r.pose(DT)
    if (y > 0.9) air = Math.min(air, r.motion.air)
    if (y === 0) dip = Math.min(dip, r.joints.body.position.y)
  }
  const bird = kit.rig({ plan: 'flyer' })
  bird.root.position.y = 4
  walk(bird, 3, 1, 0)
  out.remote = [air > 0.5, rest - dip > 0.05, bird.motion.air > 0.9]
}

// Blends: idle, walk, run, jump, land, stop. Run at 240 and 480 frames a
// second: a joint in motion moves half as far per frame at twice the rate,
// a snap moves the same. A teleport and odd frame times stay finite.
function blend(fps) {
  const r = kit.rig({ plan: 'biped', extras: ['cape', 'tail'] })
  const joints = [r.joints.chest, r.joints.head, ...r.legs.flatMap((l) => [l.thigh, l.knee]), ...r.arms.flatMap((a) => [a.shoulder, a.elbow])]
  let prev = null, worst = 0, y = 0, vy = 0
  const dt = 1 / fps
  for (const [seconds, speed, ground] of [[1, 0, true], [1, 1.2, true], [1, 4, true], [1, 7, true], [0.7, 7, false], [1, 3, true], [1, 0, true]]) {
    if (!ground) vy = 6
    for (let f = 0; f < seconds * fps; f++) {
      if (!ground || y > 0) { vy -= 20 * dt; y = Math.max(0, y + vy * dt) }
      r.root.position.z -= speed * dt
      r.root.position.y = y
      r.pose(dt, { grounded: y === 0 && vy <= 0 })
      const now = joints.map((j) => [j.rotation.x, j.rotation.z])
      if (prev) now.forEach((a, i) => { worst = Math.max(worst, Math.abs(a[0] - prev[i][0]), Math.abs(a[1] - prev[i][1])) })
      prev = now
    }
  }
  return { r, worst }
}
{
  const a = blend(240), b = blend(480), r = a.r
  r.root.position.set(900, 0, -400)
  r.pose(DT); r.pose(0); r.pose(5); r.pose(NaN)
  out.blend = [b.worst < 0.65 * a.worst, a.worst < 0.3, finite(r), Math.abs(r.motion.speed) < 1]
}

// shapes and parts: a swapped part keeps its size and place, the figure
// keeps its height and feet, and every plan names its parts.
{
  const size = (m) => { m.updateWorldMatrix(true, false); return bounds(m).getSize(new THREE.Vector3()) }
  const a = kit.rig({ plan: 'biped', extras: [] }), b = kit.rig({ plan: 'biped', extras: [], shapes: { head: 'box', torso: 'box', foot: 'ball', nope: 'box', hand: 'star' } })
  a.pose(DT); b.pose(DT)
  const sa = size(a.parts.head[0]), sb = size(b.parts.head[0]), ta = size(a.parts.torso[0]), tb = size(b.parts.torso[0])
  const same = (p, q) => Math.abs(p.x - q.x) < 1e-3 && Math.abs(p.y - q.y) < 1e-3 && Math.abs(p.z - q.z) < 1e-3
  const boxed = b.parts.head[0].geometry !== a.parts.head[0].geometry && b.parts.hand[0].geometry === a.parts.hand[0].geometry
  const ha = bounds(a.root), hb = bounds(b.root)
  const c = kit.rig({ plan: 'quadruped', extras: ['tail'] })
  c.pose(DT)
  const named = kit.plans.every((plan) => { const r = kit.rig({ plan }); return r.parts.torso && r.parts.torso.length > 0 })
  out.shapes = [same(sa, sb), same(ta, tb), boxed, Math.abs(ha.max.y - hb.max.y) < 0.02, Math.abs(hb.min.y) < 0.01,
    named, c.parts.tail.length === 3]
}

// look: the same seed gives the same look, colors come from the palette,
// extras from the list, and seeds differ.
{
  const pal = ['#111111', '#222222', '#333333', '#444444', '#555555', '#666666', '#777777', '#888888']
  const opts = { palette: pal, hairs: ['#aa0000', '#00aa00'], extras: ['cape', 'hat', 'horns'] }
  const same = JSON.stringify(kit.look('ada', opts)) === JSON.stringify(kit.look('ada', opts))
  const looks = Array.from({ length: 40 }, (_, i) => kit.look('visitor-' + i, opts))
  const mains = new Set(looks.map((l) => l.colors.main))
  const inPal = looks.every((l) => pal.includes(l.colors.main) && pal.includes(l.colors.second) && l.colors.main !== l.colors.second &&
    opts.hairs.includes(l.colors.hair))
  const inList = looks.every((l) => l.extras.every((e) => opts.extras.includes(e)))
  const shapes = new Set(looks.map((l) => l.extras.join()))
  out.look = [same, mains.size >= 6, inPal, inList, shapes.size >= 4]
}

// act: the move shows on its joint while it runs and is gone after.
{
  const a = kit.rig({ plan: 'biped' }), b = kit.rig({ plan: 'biped' })
  a.act('armR', 0.5, () => [-2, 0, 0])
  for (let i = 0; i < 15; i++) { a.pose(DT); b.pose(DT) }
  const mid = a.joints.armR.rotation.x - b.joints.armR.rotation.x
  for (let i = 0; i < 30; i++) { a.pose(DT); b.pose(DT) }
  const later = a.joints.armR.rotation.x - b.joints.armR.rotation.x
  const quiet = kit.rig({ plan: 'biped' })
  quiet.act('head', 0.2, () => {})  // a move that returns nothing changes nothing
  for (let i = 0; i < 6; i++) quiet.pose(DT)
  out.act = [Math.abs(mid + 2) < 0.01, Math.abs(later) < 1e-9, finite(quiet)]
}

// Hand offsets are relative to the pose, never to the previous frame's act.
{
  const r = kit.rig({ plan: 'biped' })
  r.act('handR', 0.3, () => [0.2, 0, 0])
  for (let i = 0; i < 9; i++) r.pose(DT)
  const mid = r.joints.handR.rotation.x
  for (let i = 0; i < 51; i++) r.pose(DT)
  out.handAct = [mid, r.joints.handR.rotation.x]
}

// vehicle: wheels roll the distance driven, the nose lifts while speeding up.
{
  const r = kit.rig({ plan: 'vehicle', height: 1.5 })
  let lift = 0
  for (let f = 0; f < 120; f++) {
    r.root.position.z -= Math.min(8, f * 0.2) * DT
    r.pose(DT, { grounded: true })
    if (f < 30) lift = Math.min(lift, r.joints.chest.rotation.x)
  }
  const wheel = r.wheels[0]
  out.vehicle = [Math.abs(wheel.pivot.rotation.x * wheel.r + r.root.position.z) < 0.15, lift < -0.01, r.legs.length, r.eyes.length]
}

// wings flap in the air and fold on the ground; a hover flyer always flaps.
{
  const r = kit.rig({ plan: 'flyer' })
  const width = () => { r.root.updateMatrixWorld(true); const b = bounds(r.root); return b.max.x - b.min.x }
  for (let f = 0; f < 30; f++) r.pose(DT, { grounded: true })
  const foldedWidth = width()
  let open = 0
  let lo = 9, hi = -9
  for (let f = 0; f < 60; f++) { r.pose(DT, { grounded: false, vy: 1 }); open = Math.max(open, width()); lo = Math.min(lo, r.wings[1].pivot.rotation.z); hi = Math.max(hi, r.wings[1].pivot.rotation.z) }
  const g = kit.rig({ plan: 'flyer', legs: 0 })
  let glo = 9, ghi = -9
  for (let f = 0; f < 60; f++) { g.pose(DT); glo = Math.min(glo, g.wings[1].pivot.rotation.z); ghi = Math.max(ghi, g.wings[1].pivot.rotation.z) }
  out.wings = [open > 1.5 * foldedWidth, hi - lo > 0.8, ghi - glo > 0.8, g.legs.length]
}

// blob: hops as it moves and never sinks into the ground.
{
  const r = kit.rig({ plan: 'blob', height: 1 })
  let lo = 9, hi = -9, bottom = 9
  walk(r, 2, 1, 0)
  walk(r, 2, 2, 0, () => {
    lo = Math.min(lo, r.joints.body.position.y); hi = Math.max(hi, r.joints.body.position.y)
    bottom = Math.min(bottom, bounds(r.root).min.y)
  })
  out.blob = [hi - lo > 0.1, bottom > -0.01]
}

// The 2D arm recipe (rotate by -swing, then -elbow) puts the hand where the
// 3D rig does, seen from the side.
{
  const r = kit.rig({ plan: 'biped', height: 1.8 })
  let worst = 0
  walk(r, 5, 2, 0, () => {
    const a = r.motion.arms[1], arm = r.arms[1]  // the right arm
    const chest = r.joints.chest, sh = chest.worldToLocal(world(arm.shoulder)), hand = chest.worldToLocal(world(arm.hand))
    const upper = arm.elbow.position.length(), fore = arm.hand.position.length()
    const fwd = upper * Math.sin(a.swing) + fore * Math.sin(a.swing + a.elbow)
    const down = upper * Math.cos(a.swing) + fore * Math.cos(a.swing + a.elbow)
    worst = Math.max(worst, Math.abs((hand.z - sh.z) - fwd), Math.abs((sh.y - hand.y) - down))
  })
  out.arm2d = worst < 0.03
}

// Leg joints point the right way, at rest and through a walk and a run. A
// quadruped's front elbow sits behind the line from hip to foot; its hind
// leg has a stifle in front of the line from hip to hock, and a hock behind
// the line from stifle to foot. A biped's knee sits in front of hip to foot.
{
  // off: how far b sits ahead (+z, in the body's frame) of the line a-c, at b's height.
  const off = (a, b, c) => b.z - (a.z + (c.z - a.z) * (a.y - b.y) / (a.y - c.y))
  const bends = (spec, speed) => {
    const r = kit.rig(spec), front = [-Infinity], stifle = [Infinity], hock = [-Infinity]
    const rec = () => r.legs.forEach((l) => {
      const p = (o) => local(r, world(o)), hip = p(l.hip), knee = p(l.knee), sole = p(l.sole)
      if (!l.stifle) { front[0] = Math.max(front[0], off(hip, knee, sole)); return }
      const st = p(l.stifle)
      stifle[0] = Math.min(stifle[0], off(hip, st, knee)); hock[0] = Math.max(hock[0], off(st, knee, sole))
    })
    walk(r, 0, 0.5, 0, rec)
    walk(r, speed, 2, 0, rec)
    return [front[0] < 0, stifle[0] > 0, hock[0] < 0]
  }
  const biped = kit.rig({ plan: 'biped' })
  let knee = Infinity
  walk(biped, 0, 0.5, 0)
  walk(biped, 1.5, 2, 0, () => biped.legs.forEach((l) => {
    knee = Math.min(knee, local(biped, world(l.knee)).z - (local(biped, world(l.hip)).z + local(biped, world(l.sole)).z) / 2)
  }))
  out.bend = {
    'pet walk': bends({ plan: 'quadruped', head: 0.28, leg: 0.3 }, 1.2), 'pet run': bends({ plan: 'quadruped', head: 0.28, leg: 0.3 }, 5),
    'dog walk': bends(dog, 1), 'dog run': bends(dog, 4), 'horse walk': bends(horse, 2), 'horse run': bends(horse, 8),
    'tall horse run': bends({ ...horse, leg: 0.5 }, 8),
  }
  out.knee = knee > 0
}

// Proportions of the built rigs: the default quadruped is a pet with a big
// head and short legs, leg 0.5 gives tall legs, and the pet still fits its
// height.
{
  const shareOf = (r) => {
    r.pose(DT, { grounded: true })
    const all = bounds(r.root), h = all.max.y - all.min.y
    const head = bounds(r.parts.head[0]), torso = bounds(r.parts.torso[0])
    return { head: (head.max.y - head.min.y) / h, belly: torso.min.y / h, top: all.max.y }
  }
  const pet = shareOf(kit.rig({ plan: 'quadruped', height: 1, head: 0.28, leg: 0.3, eyes: 0.26 }))
  const plain = shareOf(kit.rig({ plan: 'quadruped', height: 1, head: 0.28, leg: 0.3, eyes: 0.26, extras: [] }))
  const tall = shareOf(kit.rig({ plan: 'quadruped', height: 1, leg: 0.5, head: 0.14 }))
  const bird = shareOf(kit.rig({ plan: 'flyer', height: 1, head: 0.18, eyes: 0.24 }))
  out.pet = [pet.head > 0.45, pet.belly < 0.3, plain.top > 0.9 && plain.top < 1.05, tall.belly > 0.4, bird.head > 0.3]
}

// Eyes are visible from the front and from 20 degrees to either side: rays
// at each eye hit the eye, its pupil or its glint first, not a snout, beak,
// hair or ear.
{
  const ray = new THREE.Raycaster()
  const seen = (r) => {
    r.pose(DT, { grounded: true })
    r.root.updateMatrixWorld(true)
    const all = []
    r.root.traverse((o) => { if (o.isMesh) all.push(o) })
    return r.eyes.length === 2 && r.eyes.every((e) => {
      const p = world(e)
      return [-0.35, 0, 0.35].every((a) => [[0, 0], [0.4, 0.3], [-0.4, 0.3], [0, -0.4]].every(([dx, dy]) => {
        const at = p.clone().add(new THREE.Vector3(dx, dy, 0).multiplyScalar(r.headR * 0.08))
        const dir = new THREE.Vector3(Math.sin(a), 0, Math.cos(a))  // the figure faces -z
        ray.set(at.clone().addScaledVector(dir, -10), dir)
        const hit = ray.intersectObjects(all, false)[0]
        let o = hit && hit.object
        while (o && o !== e) o = o.parent
        return o === e
      }))
    })
  }
  // onHead: from outside each eye, looking back at the head's center, the
  // head or body surface is right behind the eye, so no eye floats off it.
  const onHead = (r) => {
    r.pose(DT, { grounded: true })
    r.root.updateMatrixWorld(true)
    const body = []
    r.root.traverse((o) => { if (o.isMesh && o.material.side !== THREE.BackSide && !r.eyes.some((e) => e === o || e === o.parent || e === o.parent.parent)) body.push(o) })
    const center = r.joints.head.localToWorld(new THREE.Vector3(...r.headC))
    return r.eyes.every((e) => {
      const p = world(e), es = e.geometry.parameters.radius, n = p.clone().sub(center).normalize()
      ray.set(p.clone().addScaledVector(n, 2 * es), n.clone().negate())
      const hit = ray.intersectObjects(body, false)[0]
      return !!hit && hit.distance < 2.5 * es
    })
  }
  const faces = [{ plan: 'biped' }, { plan: 'quadruped' }, { plan: 'quadruped', leg: 0.5, head: 0.14, eyes: 0.22 }, horse,
    { plan: 'flyer' }, { plan: 'blob', extras: ['ears'] }, { plan: 'fish' }, { plan: 'ghost' }, { plan: 'serpent' }, { plan: 'bug' }, recipes.robot[0]]
  out.eyes = faces.map((spec) => seen(kit.rig(spec)))
  out.eyesOn = faces.map((spec) => onHead(kit.rig(spec)))
}

// Serpent: the body lies on the ground without sinking into it while it
// slithers, it swings side to side, and each part passes the same ground
// point at the same sideways offset, so nothing slides.
{
  const r = kit.rig({ plan: 'serpent', height: 1 }), balls = r.parts.torso, track = balls.map(() => [])
  let under = 0, lowest = 0, swing = 0
  walk(r, 1, 1, 0)
  walk(r, 1, 3, 0, () => {
    const lows = balls.map((b) => world(b).y - b.geometry.parameters.radius)
    under = Math.min(under, ...lows)
    lowest = Math.max(lowest, Math.abs(Math.min(...lows.slice(2))))
    balls.forEach((b, i) => { const p = world(b); track[i].push([p.z, local(r, p).x]) })
    swing = Math.max(swing, Math.abs(local(r, world(balls[6])).x))
  })
  // world x where ball 4 was, when ball 9 reaches the same z
  let slip = 0
  for (const [z, x] of track[9]) {
    let best = null
    for (const [z2, x2] of track[4]) if (!best || Math.abs(z2 - z) < Math.abs(best[0] - z)) best = [z2, x2]
    if (Math.abs(best[0] - z) < 0.01) slip = Math.max(slip, Math.abs(best[1] - x))
  }
  out.serpent = [under > -0.005, lowest < 0.005, swing > 0.05, slip < 0.03, finite(r)]
}

// Fish: resting on the floor it touches it; its tail beats faster when it
// swims than when it idles.
{
  const r = kit.rig({ plan: 'fish', height: 1 })
  const beats = (speed) => {
    let n = 0, last = r.joints.tail.rotation.y
    walk(r, speed, 2, 0, () => { const y = r.joints.tail.rotation.y; if ((y > 0) !== (last > 0)) n++; last = y })
    return n
  }
  walk(r, 0, 0.5, 0)
  const rest = bounds(r.root).min.y, idle = beats(0), swim = beats(1.5)
  out.fish = [rest > -0.01 && rest < 0.05, swim > idle + 2, idle > 1, finite(r)]
}

// Ghost: it hovers well clear of the ground, bobs a little, and its hem ripples.
{
  const r = kit.rig({ plan: 'ghost', height: 1 })
  let lo = 9, hi = -9, ripple = 0
  walk(r, 0.6, 4, 0, () => {
    const y = bounds(r.root).min.y
    lo = Math.min(lo, y); hi = Math.max(hi, y)
    const ys = r.parts.skirt.map((h) => h.position.y)
    ripple = Math.max(ripple, Math.max(...ys) - Math.min(...ys))
  })
  out.ghostly = [lo > 0.15, hi - lo > 0.04 && hi - lo < 0.2, ripple > 0.02]
}

// Machines. wheelsDown: every wheel touches the ground.
const wheelsDown = (r) => { r.root.updateMatrixWorld(true); return r.parts.wheel.every((w) => Math.abs(bounds(w).min.y) < 0.01) }
// tip records a point on a spinning part in the chest's frame; spread is
// how far it moves along each axis.
const tip = (r, mesh, p) => r.joints.chest.worldToLocal(mesh.localToWorld(p.clone()))
const spread = (pts) => ['x', 'y', 'z'].map((k) => Math.max(...pts.map((p) => p[k])) - Math.min(...pts.map((p) => p[k])))
{
  const car = kit.rig({ plan: 'vehicle' })
  car.pose(DT, { grounded: true })
  const train = kit.rig({ plan: 'train' })
  train.pose(DT, { grounded: true })
  const down = wheelsDown(car) && wheelsDown(train)
  walk(train, 2, 2, 0)
  const w = train.wheels[0]
  out.rolling = [down, train.wheels.length === 6, Math.abs(w.pivot.rotation.x * w.r + train.root.position.z) < 0.15, car.wheels.length === 4]
}
{
  // Plane: on the ground on its wheels; the propeller turns about the
  // nose axis and faster in flight; it banks into a turn and lifts its nose
  // to climb.
  const r = kit.rig({ plan: 'plane', height: 1.4 })
  r.pose(DT, { grounded: true })
  const down = wheelsDown(r), blade = r.parts.propeller[0], pts = [], prop = blade.parent
  let a0 = prop.rotation.z
  for (let i = 0; i < 60; i++) { r.pose(DT, { grounded: true }); pts.push(tip(r, blade, new THREE.Vector3(0.6, 0, 0))) }
  const idle = prop.rotation.z - a0
  r.root.position.y = 3
  let yaw = 0, lean = 0
  for (let i = 0; i < 90; i++) {
    yaw += 0.8 * DT; r.root.rotation.y = yaw
    r.root.position.x += -Math.sin(yaw) * 8 * DT; r.root.position.z += -Math.cos(yaw) * 8 * DT
    r.pose(DT)
  }
  r.root.updateMatrixWorld(true)
  const wing = r.parts.wing[0], left = wing.localToWorld(new THREE.Vector3(1, 0, 0)).y, right = wing.localToWorld(new THREE.Vector3(-1, 0, 0)).y
  a0 = prop.rotation.z
  for (let i = 0; i < 60; i++) { r.root.position.z -= 8 * DT; r.root.position.y += 3 * DT; r.root.rotation.y = 0; r.pose(DT) }
  const flying = prop.rotation.z - a0
  r.root.updateMatrixWorld(true)
  const nose = world(r.parts.nose[0]).y, tail = world(r.parts.wing[2]).y
  const s = spread(pts)
  out.plane = [down, s[2] < 1e-6 && s[0] > 0.5 && s[1] > 0.5, flying > 2 * idle, left < right - 0.1, nose > tail]
}
{
  // Helicopter: on its skids; the main rotor turns flat about the mast, the
  // tail rotor about the side axis; flying forward tips its nose down.
  const r = kit.rig({ plan: 'helicopter', height: 1.6 })
  r.pose(DT, { grounded: true })
  r.root.updateMatrixWorld(true)
  const down = Math.abs(bounds(r.root).min.y) < 0.01, main = r.parts.rotor[2], tailRotor = r.parts.rotor[0], mp = [], tp = []
  for (let i = 0; i < 60; i++) { r.pose(DT, { grounded: true }); mp.push(tip(r, main, new THREE.Vector3(0.9, 0, 0))); tp.push(tip(r, tailRotor, new THREE.Vector3(0, 0.15, 0))) }
  r.root.position.y = 3
  walk(r, 5, 1.5, 0)
  r.root.updateMatrixWorld(true)
  const front = r.joints.chest.localToWorld(new THREE.Vector3(0, 0.6, 0.5)).y, back = r.joints.chest.localToWorld(new THREE.Vector3(0, 0.6, -0.5)).y
  const ms = spread(mp), ts = spread(tp)
  out.heli = [down, ms[1] < 1e-6 && ms[0] > 1 && ms[2] > 1, ts[0] < 1e-6 && ts[1] > 0.1 && ts[2] > 0.1, front < back - 0.05]
}
{
  // Boat: the hull is below the waterline and the deck above it; it bobs
  // and rocks while it cruises.
  const r = kit.rig({ plan: 'boat', height: 1.4 })
  let lo = 9, hi = -9, rlo = 9, rhi = -9, hull = 0, deck = 9
  walk(r, 2, 5, 0, () => {
    const y = r.joints.body.position.y, z = r.joints.chest.rotation.z
    lo = Math.min(lo, y); hi = Math.max(hi, y); rlo = Math.min(rlo, z); rhi = Math.max(rhi, z)
    hull = Math.min(hull, bounds(r.parts.torso[0]).min.y); deck = Math.min(deck, world(r.parts.deck[0]).y)
  })
  out.boat = [hull < -0.25 && hull > -0.6, deck > 0.1, hi - lo > 0.04, rhi - rlo > 0.08, finite(r)]
}
{
  // Rocket: it stands on its fins with no flame; leaving the ground lights
  // the flame and it bobs as it climbs.
  const r = kit.rig({ plan: 'rocket', height: 2.4 })
  for (let i = 0; i < 20; i++) r.pose(DT, { grounded: true })
  r.root.updateMatrixWorld(true)
  const stand = Math.abs(bounds(r.root).min.y) < 0.01, flame = r.parts.flame[0].parent, cold = !flame.visible
  let lo = 9, hi = -9
  for (let i = 0; i < 120; i++) { r.root.position.y += 2 * DT; r.pose(DT); const y = r.joints.body.position.y; lo = Math.min(lo, y); hi = Math.max(hi, y) }
  out.rocket = [stand, cold, flame.visible && flame.scale.x > 0.5, hi - lo > 0.05]
}
{
  // Balloon: the basket sits on the ground; aloft, the basket sways under
  // the envelope and the burner burns.
  const r = kit.rig({ plan: 'balloon', height: 3.2 })
  r.pose(DT, { grounded: true })
  r.root.updateMatrixWorld(true)
  const sits = Math.abs(bounds(r.parts.basket[0]).min.y) < 0.01
  r.root.position.y = 5
  let lo = 9, hi = -9
  walk(r, 0.3, 6, 0, () => { const x = local(r, world(r.parts.basket[0])).x; lo = Math.min(lo, x); hi = Math.max(hi, x) })
  out.balloon = [sits, hi - lo > 0.05, r.parts.flame[0].parent.visible]
}

// lowest is the lowest vertex of a mesh in the world.
const lowest = (m) => { m.updateWorldMatrix(true, false); const pos = m.geometry.attributes.position; let y = Infinity
  for (let i = 0; i < pos.count; i++) y = Math.min(y, v.fromBufferAttribute(pos, i).applyMatrix4(m.matrixWorld).y); return y }
{
  // Plane at rest: the propeller clears the ground through two full turns.
  const p = kit.rig({ plan: 'plane', height: 1.4 }), prop = p.parts.propeller[0].parent
  let low = Infinity, a0 = null
  for (let i = 0; i < 600 && (a0 === null || prop.rotation.z - a0 < 4 * Math.PI); i++) {
    p.pose(DT, { grounded: true }); if (a0 === null) a0 = prop.rotation.z
    low = Math.min(low, lowest(p.parts.propeller[0]))
  }
  // Plane taxiing: accelerate to 4 at 8 a second squared, roll, brake at 8,
  // stand. The propeller stays above the ground the whole way.
  const taxi = kit.rig({ plan: 'plane', height: 1.4 })
  let speed = 0, taxiLow = Infinity
  for (let f = 0; f < 240; f++) {
    const t = f * DT
    speed = t < 0.5 ? 8 * t : t < 1.5 ? 4 : t < 2 ? Math.max(0, 4 - 8 * (t - 1.5)) : 0
    taxi.root.position.z -= speed * DT
    taxi.pose(DT)
    taxiLow = Math.min(taxiLow, lowest(taxi.parts.propeller[0]))
  }
  // Plane landing: cruise at 1.5 up and 4 forward, descend at 1 a second to
  // the floor, roll on, brake at 8 and stand. The propeller stays above the
  // ground on the approach, at touchdown and after, both when pose infers
  // contact from the root and when the page says grounded.
  const land = (tell) => {
    const r = kit.rig({ plan: 'plane', height: 1.4 })
    let y = 1.5, speed = 4, worst = Infinity
    r.root.position.y = y
    for (let f = 0; f < 600; f++) {
      const t = f * DT
      if (t > 1) y = Math.max(0, y - DT)
      if (y === 0 && t > 3) speed = Math.max(0, speed - 8 * DT)
      r.root.position.y = y; r.root.position.z -= speed * DT
      r.pose(DT, tell ? { grounded: y === 0 } : undefined)
      worst = Math.min(worst, lowest(r.parts.propeller[0]))
    }
    return worst
  }
  const landInferred = land(false), landTold = land(true)
  // Car: no tire vertex is inside the body's capsule.
  const car = kit.rig({ plan: 'vehicle' })
  car.pose(DT, { grounded: true }); car.root.updateMatrixWorld(true)
  const bodyMesh = car.parts.torso[0], gp = bodyMesh.geometry.parameters, half = gp.height / 2
  let inside = 0
  car.parts.wheel.forEach((t) => {
    const pos = t.geometry.attributes.position
    for (let i = 0; i < pos.count; i++) {
      const q = bodyMesh.worldToLocal(v.fromBufferAttribute(pos, i).applyMatrix4(t.matrixWorld).clone())
      const y = Math.max(-half, Math.min(half, q.y))
      if (Math.hypot(q.x, q.y - y, q.z) < gp.radius) inside++
    }
  })
  // Boat: the lowest point of the rim stays above the water in every phase.
  const boat = kit.rig({ plan: 'boat', height: 1.4 })
  let rim = Infinity
  walk(boat, 2, 5, 0, () => { rim = Math.min(rim, lowest(boat.parts.deck[0])) })
  // Car axles: while it speeds up and brakes, each axle's middle is inside
  // the body and its ends reach both tires' inner faces, so no wheel floats.
  const drive = kit.rig({ plan: 'vehicle' })
  let held = true
  for (let f = 0; f < 180; f++) {
    const t = f * DT
    drive.root.position.z -= (t < 1 ? 6 * t : Math.max(0, 6 - 12 * (t - 1))) * DT
    drive.pose(DT); drive.root.updateMatrixWorld(true)
    const b = drive.parts.torso[0], bp = b.geometry.parameters
    ;(drive.parts.axle || []).forEach((a) => {
      const len = a.geometry.parameters.height / 2, mid = b.worldToLocal(a.localToWorld(new THREE.Vector3(0, 0, 0)))
      const y = Math.max(-bp.height / 2, Math.min(bp.height / 2, mid.y))
      if (Math.hypot(mid.x, mid.y - y, mid.z) > bp.radius) held = false
      ;[-1, 1].forEach((e) => {
        const end = a.localToWorld(new THREE.Vector3(0, e * len, 0))
        const tire = drive.parts.wheel.find((w) => Math.abs(world(w).z - end.z) < 0.05 && Math.sign(world(w).x) === Math.sign(end.x))
        if (!tire || Math.abs(end.x) < Math.abs(world(tire).x) - tire.geometry.parameters.height / 2) held = false
      })
    })
  }
  out.clear = [low > 0, inside === 0, rim > 0, taxiLow > 0, (drive.parts.axle || []).length === 2 && held, landInferred > 0, landTold > 0]
}
{
  // Horse: hooves, slim lower legs, a tail that hangs from the rump;
  // the cat's tail tip is the end of the last segment.
  const h = kit.rig(horse)
  walk(h, 2, 1, 0)
  const root = world(h.tail[0]).y, tipH = world(h.tailTip)
  const hooves = h.parts.foot.every((f) => f.geometry.type === 'CylinderGeometry')
  const cat = kit.rig({ plan: 'quadruped', extras: ['tail'] }), last = world(cat.tail[2]), end = world(cat.tailTip), base = world(cat.tail[0])
  out.horse = [hooves, tipH.y < root - 0.4, end.distanceTo(base) > last.distanceTo(base) + 0.05]
}
{
  // A bug with spots and antennae named in the spec; the spider fixture adds
  // neither and keeps its long legs.
  const bug = kit.rig({ plan: 'bug', height: 1, extras: ['spots', 'antennae'] }), sp = kit.rig(recipes.spider[0])
  bug.pose(DT, { grounded: true })
  out.ladybug = [bug.parts.spot.length === 5, bug.parts.antenna.length === 4, bug.motion.legs[0].L < 0.7, !sp.parts.spot,
    sp.motion.legs[0].L > 0.6]
}
{
  // Crab: it scuttles sideways with planted feet that do not slide, a
  // foot always down, and its legs really step.
  const r = kit.rig(recipes.crab[0])
  recipes.crab[1](r, 0.5)
  let worst = 0, slide = 0, lifted = 0
  const planted = r.legs.map(() => null)
  for (let f = 0; f < 240; f++) {
    r.root.position.x -= 0.25 * DT  // yaw 0: the body's left is world -x; a walking pace
    r.pose(DT); r.root.updateMatrixWorld(true)
    if (f < 60) continue
    const ys = r.legs.map((l) => world(l.sole))
    worst = Math.max(worst, Math.abs(Math.min(...ys.map((p) => p.y))))
    ys.forEach((p, i) => {
      if (p.y > 0.01) lifted++
      if (p.y < 0.002) { if (planted[i]) slide = Math.max(slide, Math.hypot(p.x - planted[i].x, p.z - planted[i].z)); else planted[i] = p.clone() } else planted[i] = null
    })
  }
  out.crab = [worst < 0.004, slide < 0.02, lifted > 50, Math.abs(r.motion.speed - 0.25) < 0.03]
}

// The text's fixtures build, pose, and stand where they should.
{
  const build = ([spec, fn]) => { const r = kit.rig(spec); fn(r, spec.height || 1.8); walk(r, 0.5, 1, 0); r.root.updateMatrixWorld(true); return r }
  const floor = (r) => Math.abs(bounds(r.root).min.y) < 0.05
  const robot = build(recipes.robot), penguin = build(recipes.penguin), crab = build(recipes.crab), spider = build(recipes.spider)
  const sub = build(recipes.submarine), ufo = build(recipes.ufo)
  out.recipes = [
    floor(robot) && !robot.parts.hair && robot.parts.extra.length === 3,
    floor(penguin) && penguin.parts.extra.length === 3,
    floor(crab) && crab.parts.extra.length === 6,
    floor(spider) && spider.legs.length === 8,
    bounds(sub.root).min.y > -0.01 && sub.parts.extra.length === 8 && sub.parts.prop.length === 2 && sub.eyes.length === 0 &&
      sub.parts.fin.every((m) => !m.visible),
    bounds(ufo.root).min.y > 0.05 && ufo.parts.saucer.length === 1,
    [robot, penguin, crab, spider, sub, ufo].every(finite),
  ]
}

// Customization stays reachable: spec proportions, colors, materials, shapes,
// extras and face; every r.add kind and option; scale and remove.
{
  const colors = { main: '#123456', second: '#654321', skin: '#abcdef', hair: '#fedcba', muzzle: '#0f0f0f', eye: '#111111',
    outline: '#222222', horn: '#333333', glass: '#444444' }
  const r = kit.rig({ plan: 'biped', height: 1.6, build: 0.8, head: 0.2, eyes: 0.3, shade: 'smooth', outline: true,
    colors, extras: ['cape', 'hat', 'ears', 'floppy', 'horns', 'tail', 'wings'], shapes: { head: 'box', torso: 'box' } })
  r.pose(DT, { grounded: true }); r.root.updateMatrixWorld(true)
  const torso = r.parts.torso[0]
  const line = torso.children.find((c) => c.material.side === THREE.BackSide)
  const bare = kit.rig({ plan: 'biped', colors, face: false, outline: false })
  bare.pose(DT); bare.root.updateMatrixWorld(true)
  out.custom = [
    '#' + torso.material.color.getHexString() === '#123456',
    torso.material.type === 'MeshStandardMaterial',
    !!line && line.material.side === THREE.BackSide,
    torso.geometry.type === 'BoxGeometry' && r.parts.head[0].geometry.type === 'BoxGeometry',
    Math.abs(r.headR - 1.6 * 0.2) < 1e-9,
    Math.abs(r.eyes[0].geometry.parameters.radius - 0.3 * r.headR) < 1e-9,
    ['cape', 'hat', 'ears', 'horns', 'tail', 'wing'].every((n) => r.parts[n] && r.parts[n].length) && r.parts.ears.length === 4,
    bare.eyes.length === 0 && !bare.parts.torso[0].children.some((c) => c.material.side === THREE.BackSide),
  ]
  const quad = kit.rig({ plan: 'quadruped', height: 1.4, leg: 0.42, snout: 1.2, hoof: true, length: 2,
    extras: ['mane', 'tail', 'ears'] })
  quad.pose(DT, { grounded: true }); quad.root.updateMatrixWorld(true)
  out.quad = [Math.abs(quad.motion.legs[0].L - 1.4 * 0.42) < 1e-9,
    quad.parts.foot.every((f) => f.geometry.type === 'CylinderGeometry'), quad.parts.snout.length > 0,
    quad.parts.mane.length > 0, quad.tailHang === true, bounds(quad.root).getSize(new THREE.Vector3()).z > 1.5]
  const bug = kit.rig({ plan: 'bug', height: 0.8, legs: 4, sideways: true, extras: ['spots', 'antennae'] })
  out.bugFields = [bug.legs.length === 4, bug.motion.legs.every((l) => l.across !== 0), bug.parts.spot.length === 5,
    bug.parts.antenna.length === 4]
  out.flyer = [kit.rig({ plan: 'flyer', legs: 0 }).legs.length, kit.rig({ plan: 'flyer' }).legs.length > 0]

  const add = kit.rig({ plan: 'biped', outline: true })
  const kinds = { ball: [0.1], cap: [0.05, 0.2], box: [0.2, 0.1, 0.3], cone: [0.1, 0.2], cyl: [0.05, 0.2] }
  const names = Object.keys(kinds)
  const made = names.map((kind, i) => add.add({ on: i % 2 ? 'chest' : add.joints.head, kind, size: kinds[kind],
    color: '#00ff00', at: [0, i * 0.1, 0], scale: [1, 2, 1], turn: [0, 0.2, 0], name: 'probe' + i }))
  const spinner = add.add({ name: 'spinner', kind: 'box', size: [0.2, 0.02, 0.02], color: '#00ff00', at: [0, 1, 0], spin: ['z', 10] })
  add.pose(DT)
  const spun = spinner.parent.rotation.z
  add.pose(DT)
  const geometry = ['SphereGeometry', 'CapsuleGeometry', 'BoxGeometry', 'ConeGeometry', 'CylinderGeometry']
  out.add = [
    made.every((m, i) => m.geometry.type === geometry[i] && add.parts['probe' + i].length === 1),
    made.every((m) => '#' + m.material.color.getHexString() === '#00ff00'),
    made.every((m, i) => Math.abs(m.position.y - i * 0.1) < 1e-9 && Math.abs(m.position.x) < 1e-9),
    made.every((m) => Math.abs(m.scale.y - 2) < 1e-9 && Math.abs(m.rotation.y - 0.2) < 1e-9),
    made[0].parent === add.joints.head && made[1].parent === add.joints.chest,
    add.parts.spinner.length === 1 && spinner.parent !== add.joints.chest && spinner.parent.rotation.z !== spun,
  ]
  const s = kit.rig({ plan: 'biped', outline: true }), body = s.parts.torso[0], ring = body.children[0], before = ring.scale.x
  const scaled = s.scale(body, 2, 1, 1)
  const scene = new THREE.Scene()
  scene.add(s.root)
  s.remove()
  out.scale = [scaled === body, Math.abs(body.scale.x - 2) < 1e-9, ring.scale.x < before, s.root.parent === null]
  const car = kit.rig({ plan: 'vehicle', colors })
  out.specColors = ['#' + car.parts.cabin[0].material.color.getHexString() === '#444444',
    '#' + car.parts.wheel[0].material.color.getHexString() === '#111111']
}

console.log(JSON.stringify(out))
})().catch((e) => { console.error(e); process.exit(1) })
`

// charactersModule is the module the served page loads.
func charactersModule(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs("../../../web/assets/bd/characters.mjs")
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCharactersRigAndMotion(t *testing.T) {
	three, err := filepath.Abs("../../../web/vendor/three-v0.187.0.module.min.js")
	if err != nil {
		t.Fatal(err)
	}
	out := jsrun.RunModule(t, charactersModule(t), charactersHarness, three)
	t.Logf("%s", out)
	var got struct {
		Exports    []string
		Inert      []string
		Plans      map[string][]bool
		Ghost      bool
		Walk       map[string][]bool
		Remote     []bool
		Arm2d      bool
		Biped      []bool
		Trot       []bool
		Lean       []bool
		Jump       []bool
		Blend      []bool
		Shapes     []bool
		Look       []bool
		Act        []bool
		HandAct    []float64
		Vehicle    []any
		Wings      []any
		Blob       []bool
		Pet        []bool
		Eyes       []bool
		EyesOn     []bool
		Bend       map[string][]bool
		Knee       bool
		Serpent    []bool
		Fish       []bool
		Ghostly    []bool
		Rolling    []bool
		Plane      []bool
		Heli       []bool
		Boat       []bool
		Rocket     []bool
		Balloon    []bool
		Recipes    []bool
		Clear      []bool
		Horse      []bool
		Ladybug    []bool
		Crab       []bool
		Custom     []bool
		Quad       []bool
		BugFields  []bool
		Flyer      []any
		Add        []bool
		Scale      []bool
		SpecColors []bool
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, out)
	}
	check := func(name string, have any, want string) {
		t.Helper()
		if s := fmt.Sprint(have); s != want {
			t.Errorf("%s = %s, want %s", name, s, want)
		}
	}
	check("exports", got.Exports, "[characterKit]")
	check("import adds no globals", got.Inert, "[]")
	plans := []string{
		"biped", "quadruped", "bug", "flyer", "blob", "serpent", "fish", "ghost",
		"vehicle", "train", "plane", "helicopter", "boat", "rocket", "balloon",
	}
	for _, plan := range plans {
		check(
			plan+" [height ground-water-or-hover feet-down finite extras-on-a-head]",
			got.Plans[plan],
			"[true true true true true]",
		)
	}
	check("hover flyer off the ground", got.Ghost, "true")
	gaits := []string{
		"biped",
		"biped run",
		"biped back",
		"quadruped",
		"quadruped run",
		"quadruped slow",
		"quadruped tall",
		"quadruped tall run",
		"quadruped horse",
		"quadruped horse run",
		"bug",
		"flyer",
	}
	for _, gait := range gaits {
		check(
			gait+" [foot-down-or-run-flies none-under no-slide]",
			got.Walk[gait],
			"[true true true]",
		)
	}
	check(
		"remote [air-at-apex landing-dip cruising-flyer-airborne]",
		got.Remote,
		"[true true true]",
	)
	check("2D arm recipe matches the 3D hand", got.Arm2d, "true")
	check(
		"biped [legs-alternate arms-counter cycles bob-twice]",
		got.Biped,
		"[true true true true]",
	)
	check("trot [FL-BR FR-BL FL-FR-opposite]", got.Trot, "[true true true]")
	check("lean [forward into-turn]", got.Lean, "[true true]")
	check("jump [tuck dip recover]", got.Jump, "[true true true]")
	check(
		"blend [halves-with-dt small finite teleport-ignored]",
		got.Blend,
		"[true true true true]",
	)
	check(
		"look [same palette-spread in-palette in-list varied]",
		got.Look,
		"[true true true true true]",
	)
	check(
		"shapes [head-size torso-size swapped-only-known height feet all-named tail-parts]",
		got.Shapes,
		"[true true true true true true true]",
	)
	check("act [mid gone empty-ok]", got.Act, "[true true true]")
	if len(got.HandAct) != 2 {
		t.Fatalf("hand action observations = %v, want an active and an expired angle", got.HandAct)
	}
	if math.Abs(got.HandAct[0]-0.2) > 1e-9 || math.Abs(got.HandAct[1]) > 1e-9 {
		t.Errorf(
			"hand action angles = %v, want a 0.2-radian offset while active and zero after expiry",
			got.HandAct,
		)
	}
	check("vehicle [wheels-roll nose-up legs eyes]", got.Vehicle, "[true true 0 0]")
	check("wings [fold-narrower flap hover-flap hover-legs]", got.Wings, "[true true true 0]")
	check("blob [hops above-ground]", got.Blob, "[true true]")
	check(
		"pet [big-head short-legs fits-height tall-legs-opt-in bird-head]",
		got.Pet,
		"[true true true true true]",
	)
	faces := "[biped pet tall horse flyer blob fish ghost serpent bug robot]"
	allEleven := "[true true true true true true true true true true true]"
	check("eyes seen from the front "+faces, got.Eyes, allEleven)
	check("eyes sit on the head "+faces, got.EyesOn, allEleven)
	for _, gait := range []string{"pet walk", "pet run", "dog walk", "dog run", "horse walk", "horse run", "tall horse run"} {
		check(
			gait+" [fore-elbow-back hind-stifle-forward hind-hock-back]",
			got.Bend[gait],
			"[true true true]",
		)
	}
	check("biped knee forward", got.Knee, "true")
	check(
		"clearance [plane-prop-idle car-tires-outside-body boat-rim-above-water plane-prop-taxi car-axles-hold plane-lands-inferred plane-lands-told]",
		got.Clear,
		"[true true true true true true true]",
	)
	check("horse [hooves tail-hangs tail-tip-at-the-end]", got.Horse, "[true true true]")
	check(
		"bug [spots antennae short-legs spider-unspotted spider-long-legs]",
		got.Ladybug,
		"[true true true true true]",
	)
	check(
		"crab sideways [foot-down no-slide steps speed-sideways]",
		got.Crab,
		"[true true true true]",
	)
	check(
		"serpent [none-under on-ground swings no-slip finite]",
		got.Serpent,
		"[true true true true true]",
	)
	check(
		"fish [rests-on-floor beats-faster-swimming idles finite]",
		got.Fish,
		"[true true true true]",
	)
	check("ghost [hovers bobs hem-ripples]", got.Ghostly, "[true true true]")
	check(
		"car and train [wheels-down six-wheels rolls four-wheels]",
		got.Rolling,
		"[true true true true]",
	)
	check(
		"plane [wheels-down prop-about-nose faster-in-flight banks-into-turn nose-up-climbing]",
		got.Plane,
		"[true true true true true]",
	)
	check(
		"helicopter [on-skids rotor-flat tail-rotor-side nose-down-forward]",
		got.Heli,
		"[true true true true]",
	)
	check(
		"boat [hull-below-water deck-above bobs rocks finite]",
		got.Boat,
		"[true true true true true]",
	)
	check(
		"rocket [on-fins no-flame-grounded flame-aloft bobs]",
		got.Rocket,
		"[true true true true]",
	)
	check("balloon [basket-on-ground sways burner-aloft]", got.Balloon, "[true true true]")
	check(
		"recipes [robot penguin crab spider submarine ufo finite]",
		got.Recipes,
		"[true true true true true true true]",
	)
	check(
		"custom [main-color material outline shapes head-size eye-size extras no-face]",
		got.Custom,
		"[true true true true true true true true]",
	)
	check(
		"quadruped spec [leg hooves snout mane tail-hangs length]",
		got.Quad,
		"[true true true true true true]",
	)
	check("bug spec [leg-count sideways spots antennae]", got.BugFields, "[true true true true]")
	check("flyer [legs-0 hovers normal-legs]", got.Flyer, "[0 true]")
	check(
		"add [kinds names colors at scale-turn joint spin]",
		got.Add,
		"[true true true true true true]",
	)
	check("scale and remove [scale stretch outline root-gone]", got.Scale, "[true true true true]")
	check("spec colors [glass tire]", got.SpecColors, "[true true]")
}

// characters2DHarness imports the same module with no three.js and draws a
// walk from motion alone.
const characters2DHarness = `
import { pathToFileURL } from 'node:url'

;(async () => {
const before = new Set(Object.keys(globalThis))
const mod = await import(pathToFileURL(process.argv[2]).href)
const out = { exports: Object.keys(mod), inert: Object.keys(globalThis).filter((k) => !before.has(k)) }
const kit = mod.characterKit()
out.shape = [typeof kit.motion, typeof kit.look, typeof kit.rig, Array.isArray(kit.plans), kit.plans.length]
const pal = ['#111111', '#222222']
const look = kit.look('ada', { palette: pal, extras: ['cape'], chance: 1 })
out.look = [pal.includes(look.colors.main), pal.includes(look.colors.second), look.extras.length === 1]
const neutral = kit.look('ada'), neutralPal = ['#8f8f8f', '#5f5f5f']
out.lookNeutral = [neutralPal.includes(neutral.colors.main), neutralPal.includes(neutral.colors.second), neutral.colors.main !== neutral.colors.second]

const DT = 1 / 60
const m = kit.motion({ legs: [{ L: 16, phase: 0 }, { L: 16, phase: 0.5 }], arms: 2, H: 48 })
let x = 0, worst = 0, under = 0, slide = 0
const planted = [null, null]
for (let f = 0; f < 240; f++) {
  x += 40 * DT
  m.update(DT, { speed: 40, vy: 0, grounded: true })
  if (f < 60) continue
  const hipY = m.hip + m.bodyY  // height above the ground
  const feet = m.legs.map((l) => ({
    x: x + 8 * Math.sin(l.thigh) + 8 * Math.sin(l.thigh - l.knee),
    y: hipY - 8 * Math.cos(l.thigh) - 8 * Math.cos(l.thigh - l.knee),
  }))
  worst = Math.max(worst, Math.abs(Math.min(feet[0].y, feet[1].y)))
  under = Math.min(under, feet[0].y, feet[1].y)
  feet.forEach((p, i) => {
    if (p.y < 0.01) { if (planted[i] == null) planted[i] = p.x; else slide = Math.max(slide, Math.abs(p.x - planted[i])) } else planted[i] = null
  })
}
out.flat = [worst < 0.02, under > -0.02, slide < 0.2, m.arms.length]
const n = kit.motion({ legs: [{ L: 10 }], H: 20 })
out.separate = [n !== m, n.t === 0, n.legs.length === 1, m.legs.length === 2]
console.log(JSON.stringify(out))
})().catch((e) => { console.error(e); process.exit(1) })
`

func TestCharacters2D(t *testing.T) {
	out := jsrun.RunModule(t, charactersModule(t), characters2DHarness, "")
	t.Logf("%s", out)
	var got struct {
		Exports     []string
		Inert       []string
		Shape       []any
		Look        []bool
		LookNeutral []bool
		Flat        []any
		Separate    []bool
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, out)
	}
	check := func(name string, have any, want string) {
		t.Helper()
		if s := fmt.Sprint(have); s != want {
			t.Errorf("%s = %s, want %s", name, s, want)
		}
	}
	check("exports", got.Exports, "[characterKit]")
	check("import adds no globals", got.Inert, "[]")
	check(
		"kit without three.js [motion look rig plans plan-count]",
		got.Shape,
		"[function function function true 15]",
	)
	check("look without three.js [main second extras]", got.Look, "[true true true]")
	check("look defaults stay neutral [main second apart]", got.LookNeutral, "[true true true]")
	check("2D [on-ground none-under no-slide arms]", got.Flat, "[true true true 2]")
	check("two motions [independent fresh legs legs]", got.Separate, "[true true true true]")
}
