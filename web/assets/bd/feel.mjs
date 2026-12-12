// Effects for impacts: shake, local hit stop, particles, squash, named sounds
// and rumble from one call. createEffects returns one independent instance, so
// two pages in one runtime keep separate tables, pools and gates.

const SHAKE = 16 // px of shake at full trauma
const ROLL = 0.04 // radians of roll at full trauma
const DECAY = 1.5 // trauma lost per second
const HEAR = 800 // farther than this from fx.at: no shake, no sound
const GRAVITY = 600 // particle gravity, px/s2
const DRAG = 3 // particle velocity lost per second
const POOL = 500
const COOLDOWN = 0.05 // a name's repeat gap, seconds
const VOICES = 6 // named sounds per 0.25 seconds
const TONES = 8 // fallback tones at once

function nowS() {
  if (typeof performance !== 'undefined' && performance.now) {
    return performance.now() / 1000
  }
  return Date.now() / 1000
}

// createEffects takes the page's event table. A row holds: trauma 0..1 adds
// shake, stop freezes only this page (seconds), burst is the particle count,
// speed (px/s) and life (s) shape them, size is px, tone is a fallback pitch in
// Hz (0 is silent), buzz is rumble in ms for the visitor it happened to, and an
// optional sound names a row of the table given to fx.sounds.
export function createEffects(events) {
  events = events || {}

  const api = {
    at: { x: 0, y: 0, z: 0 },
    shake: { x: 0, y: 0, roll: 0 },
    muted: false,
  }

  let trauma = 0
  let hum = 0
  let stop = 0
  let clock = 0
  let cursor = 0
  const pool = []
  for (let i = 0; i < POOL; i++) {
    pool.push({ on: false, x: 0, y: 0, z: 0, vx: 0, vy: 0, vz: 0, age: 0, life: 1, size: 1 })
  }

  let sounds = {}
  let synth = null
  const lastPlayed = {}
  let plays = []
  let unlocked = false
  let audio = null
  let voices = 0

  // impact is the one call for anything that happens. strength scales it
  // (1 is normal), mine is true when it happens to this visitor's own avatar.
  // Without at it happens where the listener is.
  api.impact = function (type, at, strength, mine) {
    const e = events[type]
    if (!e) return
    const flat = !at || at.z == null // no place, or a place on a 2D page
    at = at || api.at
    if (strength == null) strength = 1
    const d = Math.hypot(
      (at.x || 0) - (api.at.x || 0),
      (at.y || 0) - (api.at.y || 0),
      (at.z || 0) - (api.at.z || 0)
    )
    const near = mine ? 1 : Math.max(0, 1 - d / HEAR)
    trauma = Math.min(1, trauma + e.trauma * strength * near)
    if (mine) {
      stop = Math.max(stop, e.stop)
      buzz(e.buzz * strength)
    }
    burst(at, e, Math.min(strength, 2), flat)
    if (e.sound && sounds[e.sound]) api.sound(e.sound, at, strength, mine)
    else tone(e.tone, strength * near)
  }

  // sounds registers the page's table of named zzfx parameter arrays and the
  // zzfx function, from import { zzfx } from 'zzfx'.
  api.sounds = function (table, fn) {
    sounds = table || {}
    synth = fn
  }

  // sound plays one named sound, quieter with distance like impact. Nothing
  // plays before a gesture, when muted, twice inside COOLDOWN seconds, or with
  // more than VOICES sounds started in the last 0.25 s: a burst of the same
  // thing would only clip.
  api.sound = function (name, at, strength, mine) {
    const p = sounds[name]
    if (!p || !synth || !unlocked || api.muted) return
    if (strength == null) strength = 1
    const d = at
      ? Math.hypot(
          (at.x || 0) - (api.at.x || 0),
          (at.y || 0) - (api.at.y || 0),
          (at.z || 0) - (api.at.z || 0)
        )
      : 0
    const volume =
      (p[0] == null ? 1 : p[0]) * Math.min(strength, 1) * (mine ? 1 : Math.max(0, 1 - d / HEAR))
    if (volume < 0.05) return
    const now = nowS()
    if (now - (lastPlayed[name] == null ? -1 : lastPlayed[name]) < COOLDOWN) return
    plays = plays.filter(function (t) {
      return now - t < 0.25
    })
    if (plays.length >= VOICES) return
    lastPlayed[name] = now
    plays.push(now)
    const args = p.slice()
    args[0] = volume
    synth.apply(null, args)
  }

  // hum shakes only while it is called, once a frame: a held beam, an engine.
  api.hum = function (amount) {
    hum = Math.max(hum, amount)
  }

  // update runs every frame with the real dt. It returns the dt this page
  // should step its own game with: capped at 1/30 so a hidden tab cannot
  // tunnel bodies through walls, and 0 during a hit stop.
  api.update = function (dt) {
    dt = Math.min(dt, 1 / 30)
    clock += dt
    trauma = Math.max(0, trauma - DECAY * dt)
    let s = Math.max(trauma, hum)
    s *= s
    hum = 0
    api.shake.x = SHAKE * s * wave(0)
    api.shake.y = SHAKE * s * wave(1)
    api.shake.roll = ROLL * s * wave(2)
    const drag = Math.exp(-DRAG * dt)
    for (let i = 0; i < POOL; i++) {
      const p = pool[i]
      if (!p.on) continue
      p.age += dt
      if (p.age >= p.life) {
        p.on = false
        continue
      }
      p.vx *= drag
      p.vy = p.vy * drag + GRAVITY * dt
      p.vz *= drag
      p.x += p.vx * dt
      p.y += p.vy * dt
      p.z += p.vz * dt
    }
    const game = stop > 0 ? 0 : dt
    stop = Math.max(0, stop - dt)
    return game
  }

  // each visits the live particles with fade 1 at birth, 0 at death.
  api.each = function (fn) {
    for (let i = 0; i < POOL; i++) {
      if (pool[i].on) fn(pool[i], 1 - pool[i].age / pool[i].life)
    }
  }

  // pop squashes a body that was hit and flashes it white; settle springs it
  // back, overshooting about once. Draw it scaled (1 + o.pop, 1 - o.pop).
  // Hits in a row add up to 0.8 at most, or the body would turn inside out.
  api.pop = function (o, amount) {
    o.pop = Math.min(0.8, (o.pop || 0) + amount)
    o.popV = o.popV || 0
    o.flash = 0.08
  }

  api.settle = function (o, dt) {
    const pop = o.pop || 0
    const popV = o.popV || 0
    o.popV = popV + (-300 * pop - 14 * popV) * dt
    o.pop = pop + o.popV * dt
    o.flash = Math.max(0, (o.flash || 0) - dt)
    return o.pop
  }

  function wave(k) {
    // smooth noise, a different one per axis
    return (
      Math.sin(clock * (31 + 7 * k) + 1.7 * k) * 0.6 + Math.sin(clock * (17 + 5 * k) + 4.1 * k) * 0.4
    )
  }

  function burst(at, e, strength, flat) {
    const n = Math.round(e.burst * strength)
    for (let i = 0; i < n; i++) {
      const p = pool[cursor]
      cursor = (cursor + 1) % POOL // a full pool reuses the oldest
      const a = Math.random() * Math.PI * 2
      const b = flat ? 0 : Math.acos(2 * Math.random() - 1) - Math.PI / 2
      const v = e.speed * (0.4 + 0.6 * Math.random()) * Math.sqrt(strength)
      p.on = true
      p.age = 0
      p.life = e.life * (0.6 + 0.4 * Math.random())
      p.size = e.size
      p.x = at.x || 0
      p.y = at.y || 0
      p.z = at.z || 0
      p.vx = Math.cos(a) * Math.cos(b) * v
      p.vy = Math.sin(a) * Math.cos(b) * v
      p.vz = Math.sin(b) * v
    }
  }

  // ear marks the visitor's first gesture. The fallback tone context is made
  // by tone, so a page whose sounds all use zzfx never allocates one.
  function ear() {
    unlocked = true
    if (audio && audio.state === 'suspended') audio.resume()
  }

  if (typeof addEventListener === 'function') {
    addEventListener('pointerdown', ear)
    addEventListener('keydown', ear)
  }

  function tone(hz, volume) {
    if (!unlocked || !hz || api.muted || volume < 0.05 || voices >= TONES) return
    if (typeof AudioContext === 'undefined') return
    if (!audio) audio = new AudioContext()
    if (audio.state === 'suspended') audio.resume()
    const now = audio.currentTime
    const o = audio.createOscillator()
    const g = audio.createGain()
    o.type = hz < 200 ? 'triangle' : 'square'
    o.frequency.setValueAtTime(hz * (0.9 + 0.2 * Math.random()), now)
    o.frequency.exponentialRampToValueAtTime(hz * 0.5, now + 0.15)
    g.gain.setValueAtTime(0.0001, now)
    g.gain.exponentialRampToValueAtTime(0.2 * Math.min(volume, 1), now + 0.005)
    g.gain.exponentialRampToValueAtTime(0.0001, now + 0.2)
    o.connect(g)
    g.connect(audio.destination)
    o.onended = function () {
      voices--
    }
    o.start(now)
    o.stop(now + 0.21)
    voices++
  }

  function buzz(ms) {
    if (ms <= 0 || typeof navigator === 'undefined') return
    const pads = navigator.getGamepads ? navigator.getGamepads() : []
    for (let i = 0; i < pads.length; i++) {
      const act = pads[i] && pads[i].vibrationActuator
      if (!act) continue
      const r = act.playEffect('dual-rumble', {
        duration: ms,
        strongMagnitude: Math.min(1, ms / 120),
        weakMagnitude: 0.5,
      })
      if (r && r.catch) r.catch(function () {})
    }
    if (navigator.vibrate && matchMedia('(pointer: coarse)').matches) {
      navigator.vibrate(Math.min(ms, 80))
    }
  }

  return api
}
