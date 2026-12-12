// Music for a page: songs written as data and scheduled on Web Audio. The
// player keeps time, waits for the visitor's first gesture, never stacks two
// loops and passes the mix through a limiter. Importing this file opens no
// audio and adds no listeners; createMusic does that.

const AHEAD = 0.4 // seconds scheduled ahead
const TICK = 25 // ms between scheduler checks
const HOLD = {}
const MAX_NOTES = 6

// Semitones above the key. The seven-note scales make real chords. The
// pentatonic ones have no two notes that clash, and their chords are open.
const SCALES = {
  major: [0, 2, 4, 5, 7, 9, 11], // bright, home, cheerful
  minor: [0, 2, 3, 5, 7, 8, 10], // sad, serious, epic
  dorian: [0, 2, 3, 5, 7, 9, 10], // minor with hope: quests, roads, grooves
  mixolydian: [0, 2, 4, 5, 7, 9, 10], // major with grit: rock, adventure, folk
  lydian: [0, 2, 4, 6, 7, 9, 11], // floating: wonder, flight, dreams
  phrygian: [0, 1, 3, 5, 7, 8, 10], // dark: menace, deserts, the underworld
  harmonic: [0, 2, 3, 5, 7, 8, 11], // harmonic minor: drama, villains, a pull home
  majorPent: [0, 2, 4, 7, 9], // no semitone clashes; open chords
  minorPent: [0, 3, 5, 7, 10], // the minor pentatonic: no semitone clashes
  blues: [0, 3, 5, 6, 7, 10],
}

// An instrument is a row: wave (sine, triangle, sawtooth, square), cutoff (a
// low-pass in Hz, lower is softer), attack, decay and release in s, sustain
// 0..1 of the peak, gain, detune (cents, a second voice for width), hz and to
// (a fixed pitch that sweeps, for drums), noise (a high-pass in Hz over hiss
// instead of a wave).
const SOUNDS = {
  sub: { wave: 'sine', gain: 0.45, attack: 0.01, decay: 0.3, sustain: 0.8, release: 0.08 },
  bass: {
    wave: 'triangle',
    cutoff: 700,
    gain: 0.4,
    attack: 0.01,
    decay: 0.2,
    sustain: 0.6,
    release: 0.08,
  },
  pluck: {
    wave: 'sawtooth',
    cutoff: 1400,
    gain: 0.14,
    attack: 0.005,
    decay: 0.25,
    sustain: 0,
    release: 0.1,
  },
  keys: {
    wave: 'triangle',
    cutoff: 2200,
    gain: 0.16,
    attack: 0.01,
    decay: 0.6,
    sustain: 0.3,
    release: 0.3,
  },
  pad: {
    wave: 'sawtooth',
    cutoff: 900,
    gain: 0.05,
    attack: 0.4,
    decay: 1,
    sustain: 0.8,
    release: 1,
    detune: 8,
  },
  lead: {
    wave: 'square',
    cutoff: 1800,
    gain: 0.07,
    attack: 0.02,
    decay: 0.2,
    sustain: 0.7,
    release: 0.15,
  },
  flute: { wave: 'sine', gain: 0.18, attack: 0.08, decay: 0.3, sustain: 0.8, release: 0.2 },
  bell: {
    wave: 'sine',
    gain: 0.12,
    attack: 0.002,
    decay: 1.2,
    sustain: 0,
    release: 0.5,
    detune: 1200,
  },
  kick: { wave: 'sine', hz: 150, to: 42, gain: 0.7, attack: 0.002, decay: 0.12, sustain: 0, release: 0.05 },
  tom: { wave: 'sine', hz: 190, to: 90, gain: 0.4, attack: 0.002, decay: 0.15, sustain: 0, release: 0.05 },
  snare: { noise: 1500, gain: 0.3, attack: 0.001, decay: 0.08, sustain: 0, release: 0.05 },
  hat: { noise: 7000, gain: 0.08, attack: 0.001, decay: 0.03, sustain: 0, release: 0.02 },
}

const LETTERS = { C: 0, D: 2, E: 4, F: 5, G: 7, A: 9, B: 11 }

function mod(a, n) {
  return ((a % n) + n) % n
}
function hz(midi) {
  return 440 * Math.pow(2, (midi - 69) / 12)
}
function whole(v, lo, hi, fallback) {
  v = Math.round(+v)
  return v >= lo && v <= hi ? v : fallback
}
// pitch is degree d of the scale above base, any integer, wrapping octaves.
function pitch(base, scale, d) {
  return base + 12 * Math.floor(d / scale.length) + scale[mod(d, scale.length)]
}
function keyOf(k) {
  if (k == null) return 0
  if (typeof k === 'number') return isFinite(k) ? mod(Math.round(k), 12) : null
  const m = /^([A-Ga-g])([#b]?)$/.exec(String(k))
  return m ? mod(LETTERS[m[1].toUpperCase()] + (m[2] === '#' ? 1 : m[2] === 'b' ? -1 : 0), 12) : null
}

// parse reads one pattern into a slot per step: null is a rest, HOLD holds.
function parse(text, where, problems) {
  const slots = []
  String(text)
    .replace(/\|/g, ' ')
    .split(/\s+/)
    .forEach((tok) => {
      if (!tok) return
      if (tok === '.') return slots.push(null)
      if (tok === '-') return slots.push(HOLD)
      let vel = 0.7
      const end = tok.charAt(tok.length - 1)
      if (end === '!' || end === '~') {
        vel = end === '!' ? 1 : 0.35
        tok = tok.slice(0, -1)
      }
      const notes = []
      tok.split('+').forEach((part) => {
        const m = /^(?:(x)|C(7?)|c(-?\d+)|(-?\d+))([#b]*)$/.exec(part)
        if (!m) return problems.push(where + ': unknown note ' + part)
        let shift = 0
        for (let i = 0; i < m[5].length; i++) shift += m[5].charAt(i) === '#' ? 1 : -1
        if (m[2] != null) for (let k = 0; k < (m[2] ? 4 : 3); k++) notes.push({ stack: k, shift })
        else if (m[1]) notes.push({ tone: 0, shift })
        else if (m[3] != null) notes.push({ tone: +m[3], shift })
        else notes.push({ degree: +m[4], shift })
      })
      if (notes.length > MAX_NOTES) {
        problems.push(where + ': more than ' + MAX_NOTES + ' notes at once')
        notes.length = MAX_NOTES
      }
      slots.push(notes.length ? { notes, vel } : null)
    })
  return slots
}

// compile checks a song and lays its form out in steps. A broken part becomes
// silence or a fallback and a line in problems; it never throws. sounds is the
// player's instrument table.
function compile(song, sounds) {
  const s = song || {}
  let problems = []
  let scale = Array.isArray(s.scale) ? s.scale : SCALES[s.scale == null ? 'major' : s.scale]
  if (!scale || !scale.length) {
    problems.push('unknown scale ' + s.scale)
    scale = SCALES.major
  }
  let key = keyOf(s.key)
  if (key == null) {
    problems.push('unknown key ' + s.key)
    key = 0
  }
  const beat = whole(s.beat, 1, 8, 4)
  const bar = beat * whole(s.bar, 1, 16, 4)
  const tracks = []
  const byName = {}
  for (const name in s.tracks || {}) {
    const t = s.tracks[name] || {}
    const label = t.sound == null ? name : t.sound
    const spec = typeof label === 'object' ? label : sounds[label]
    if (!spec) problems.push('track ' + name + ': unknown sound ' + label)
    byName[name] = {
      name,
      spec: spec || sounds.keys,
      base: 12 * (whole(t.octave, 0, 8, 4) + 1) + key,
      mood: +t.mood || 0,
      gain: t.gain == null ? 1 : Math.max(0, +t.gain || 0),
    }
    tracks.push(byName[name])
  }
  const sections = s.sections || {}
  const form = s.form == null ? Object.keys(sections) : typeof s.form === 'string' ? s.form.split('') : s.form
  const parts = []
  let length = 0
  for (let i = 0; i < form.length; i++) {
    const sec = sections[form[i]]
    const where = 'section ' + form[i]
    if (!sec) {
      problems.push('form: no section ' + form[i])
      continue
    }
    const chords = (sec.chords && sec.chords.length ? sec.chords : [0]).map((c) => {
      if (c === Math.round(c)) return c
      problems.push(where + ': chord ' + c + ' is not a scale degree')
      return 0
    })
    const part = { name: form[i], start: length, chords, patterns: {} }
    let longest = 0
    for (const name in sec) {
      if (name === 'chords' || name === 'bars') continue
      if (!byName[name]) {
        problems.push(where + ': no track ' + name)
        continue
      }
      const slots = parse(sec[name], where + ' ' + name, problems)
      if (slots.length) {
        part.patterns[name] = slots
        longest = Math.max(longest, slots.length)
      }
    }
    part.length = bar * whole(sec.bars, 1, 256, Math.max(chords.length, Math.ceil(longest / bar)))
    length += part.length
    parts.push(part)
  }
  if (!length) problems.push('no sections to play')
  problems = problems.filter((p, i) => problems.indexOf(p) === i)
  return {
    problems,
    scale,
    beat,
    bar,
    tracks,
    byName,
    parts,
    length,
  }
}

// note is the midi number of one parsed note: a degree, a chord tone (root,
// third and fifth, repeating by octaves) or a stacked chord note folded into
// the octave around the track's base, so chords move by small steps.
function note(scale, base, chord, n) {
  let m
  if (n.degree != null) m = pitch(base, scale, n.degree)
  else if (n.tone != null) m = pitch(base, scale, chord + 2 * mod(n.tone, 3)) + 12 * Math.floor(n.tone / 3)
  else m = base - 5 + mod(pitch(base, scale, chord + 2 * n.stack) - base + 5, 12)
  return m + n.shift
}

// createMusic returns one player for the page. sounds adds or overrides
// instrument rows by name. Nothing sounds before a visitor gesture, and the
// audio context is created only when a gesture lands with playback requested.
export function createMusic({ sounds } = {}) {
  const instruments = { ...SOUNDS, ...sounds }
  // Browser services are read once, bound to their global, so calling them
  // from the player keeps the receiver the browser expects.
  const bind = (f) => (typeof f === 'function' ? f.bind(globalThis) : null)
  const services = {
    ctx: typeof AudioContext === 'function' ? AudioContext : null,
    on: bind(addEventListener),
    every: bind(setInterval),
    clear: bind(clearInterval),
    later: bind(setTimeout),
  }

  let cached = null
  let cache = null
  function compiled(song) {
    if (song !== cached) {
      cache = compile(song, instruments)
      cached = song
    }
    return cache
  }

  // events lists what starts on one step of a song. Pure: no audio.
  function events(song, step) {
    const c = compiled(song)
    const out = []
    if (!c.length) return out
    const s = mod(step, c.length)
    let part = c.parts[0]
    for (let i = 1; i < c.parts.length; i++) if (s >= c.parts[i].start) part = c.parts[i]
    const local = s - part.start
    const chord = part.chords[Math.floor(local / c.bar) % part.chords.length]
    c.tracks.forEach((t) => {
      const pat = part.patterns[t.name]
      if (!pat) return
      const at = local % pat.length
      const slot = pat[at]
      let steps = 1
      if (!slot || slot === HOLD) return
      while (at + steps < pat.length && local + steps < part.length && pat[at + steps] === HOLD) steps++
      const midi = slot.notes.map((n) => note(c.scale, t.base, chord, n))
      out.push({
        track: t.name,
        steps,
        vel: slot.vel,
        midi: midi.sort((a, b) => a - b),
      })
    })
    return out
  }

  function section(song, name) {
    const parts = compiled(song).parts
    for (let i = 0; i < parts.length; i++) if (parts[i].name === name) return parts[i].start
    report(['cue: no section ' + name])
    return null
  }

  let ctx = null
  let bus = null
  let noise = null
  let timer = null
  let next = 0
  let step = 0
  let wanted = false
  let heard = false
  let pending = null
  const told = {}

  // report tells each problem once as a page error, without stopping the
  // script that called play.
  function report(problems) {
    problems.forEach((p) => {
      if (told[p] || !services.later) return
      told[p] = true
      services.later(() => {
        throw new Error('music: ' + p)
      })
    })
  }

  function build() {
    if (!services.ctx) return
    ctx = new services.ctx()
    bus = ctx.createGain()
    const limit = ctx.createDynamicsCompressor() // a loud mix cannot clip
    bus.connect(limit)
    limit.connect(ctx.destination)
    noise = ctx.createBuffer(1, ctx.sampleRate, ctx.sampleRate)
    const data = noise.getChannelData(0)
    for (let i = 0; i < data.length; i++) data[i] = Math.random() * 2 - 1
    level()
  }

  // wake runs on every gesture. begin opens audio only when a song is waiting,
  // so an idle player never allocates a context or a timer.
  function wake() {
    heard = true
    begin()
  }

  function begin() {
    if (!wanted) return
    if (!ctx) build()
    if (!ctx) return
    if (ctx.state === 'suspended') ctx.resume()
    run()
  }

  // level applies volume and muted: call it after changing either.
  function level() {
    if (bus) bus.gain.setTargetAtTime(player.muted ? 0 : player.volume, ctx.currentTime, 0.05)
  }

  function run() {
    if (!ctx || timer != null || !player.song) return
    next = ctx.currentTime + 0.1
    timer = services.every ? services.every(pump, TICK) : null
    pump()
  }

  // stepLength keeps a bad bpm from looping forever.
  function stepLength(c) {
    return 60 / Math.min(300, Math.max(30, +player.song.bpm || 100)) / c.beat
  }

  function pump() {
    let c = compiled(player.song)
    let len = stepLength(c)
    // A hidden tab parks its timer and the clock runs on. Go on from now,
    // instead of starting every missed step at once.
    if (next < ctx.currentTime) next = ctx.currentTime
    while (next < ctx.currentTime + AHEAD) {
      if (pending && mod(step, c.bar) === 0) {
        if (pending.song) {
          report(compiled(pending.song).problems)
          player.song = pending.song
          step = 0
        }
        if (pending.section != null) {
          const at = section(player.song, pending.section)
          if (at != null) step = at
        }
        pending = null
        c = compiled(player.song)
        len = stepLength(c)
      }
      const swing = step % 2 ? Math.min(0.5, Math.max(0, +player.song.swing || 0)) * len : 0
      const list = events(player.song, step)
      for (let i = 0; i < list.length; i++) {
        const t = c.byName[list[i].track]
        if (player.mood >= t.mood) voice(t, list[i], next + swing, len)
      }
      next += len
      step++
    }
  }

  function voice(t, e, at, len) {
    const dur = e.steps * len
    const vol = e.vel * t.gain
    if (t.spec.hz || t.spec.noise) return sound(t.spec, 0, at, dur, vol)
    for (let i = 0; i < e.midi.length; i++) sound(t.spec, e.midi[i], at, dur, vol)
  }

  function sound(spec, midi, t, dur, vol) {
    const a = Math.max(0.001, +spec.attack || 0.005)
    const d = Math.max(0.001, +spec.decay || 0.1)
    const r = Math.max(0.001, +spec.release || 0.05)
    const sus = spec.sustain == null ? 1 : +spec.sustain
    const cents = spec.detune ? [0, +spec.detune] : [0]
    const peak = ((spec.gain == null ? 0.2 : +spec.gain) * vol) / cents.length
    const end = t + Math.max(dur, a)
    const stop = end + 3 * r
    const g = ctx.createGain()
    let into = g
    g.gain.setValueAtTime(0, t)
    g.gain.linearRampToValueAtTime(peak, t + a)
    g.gain.setTargetAtTime(peak * sus, t + a, d / 3)
    g.gain.setTargetAtTime(0, end, r / 3)
    g.connect(bus)
    if (spec.cutoff) {
      into = ctx.createBiquadFilter()
      into.type = 'lowpass'
      into.frequency.value = spec.cutoff
      into.connect(g)
    }
    if (spec.noise) {
      const s = ctx.createBufferSource()
      const hp = ctx.createBiquadFilter()
      s.buffer = noise
      s.loop = true
      hp.type = 'highpass'
      hp.frequency.value = spec.noise
      s.connect(hp)
      hp.connect(into)
      s.start(t)
      s.stop(stop)
      return
    }
    cents.forEach((c) => {
      const o = ctx.createOscillator()
      o.type = spec.wave || 'triangle'
      if (spec.hz) {
        o.frequency.setValueAtTime(spec.hz, t)
        if (spec.to) o.frequency.exponentialRampToValueAtTime(spec.to, t + d)
      } else o.frequency.value = hz(midi)
      o.detune.value = c
      o.connect(into)
      o.start(t)
      o.stop(stop)
    })
  }

  // play starts a song. The song already playing goes on untouched; another
  // takes over at the next bar line. Before a gesture it waits; a gesture
  // after it starts the song.
  function play(song) {
    song = song || player.song
    if (!song) return
    if (timer != null) {
      if (song !== player.song) pending = { song }
      else if (pending) pending.song = null
      return
    }
    report(compiled(song).problems)
    player.song = song
    step = 0
    pending = null
    wanted = true
    if (heard) begin()
  }

  // cue moves to the first section with this name at the next bar line.
  function cue(name) {
    if (!player.song) return
    if (timer == null) {
      const at = section(player.song, name)
      if (at != null) step = at
      return
    }
    pending = { song: pending && pending.song, section: name }
  }

  function stop() {
    wanted = false
    pending = null
    if (timer != null && services.clear) services.clear(timer)
    timer = null
  }

  const player = {
    muted: false,
    volume: 0.35,
    mood: 1,
    song: null,
    SCALES,
    SOUNDS: instruments,
    hz,
    events,
    check: (song) => compiled(song).problems,
    play,
    stop,
    cue,
    level,
  }

  if (services.on) {
    services.on('pointerdown', wake)
    services.on('keydown', wake)
  }
  return player
}
