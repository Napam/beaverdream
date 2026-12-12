/**
 * createEntities runs the small parts every fighting page repeats: a fixed
 * step, charge and cooldown timers, a pooled set of shots, and movement with
 * walls. The page writes the kinds, moves, shots and brains, judges what a hit
 * means and draws everything. The module knows nothing about bd, the DOM or
 * the page's globals, so a Node test can drive it with no browser.
 *
 * All page callbacks get the instance as their last argument when they need
 * its operations: push, fire, become and nearest.
 */

const STEP = 1 / 60
const HOLD = 0.18 // a press held past HOLD charges
const POOL = 200
const EASE = 6 // per second: velocity eases to input so a push fades
const CATCHUP = 0.1 // a long pause runs at most this much world time

export function createEntities(options = {}) {
  const kinds = options.kinds || {}
  const moves = options.moves || {}
  const defs = options.shots || {}
  const brains = options.brains || {}
  const blocked = options.blocked || (() => false)
  const onMove = options.onMove || (() => {})
  const onHit = options.onHit || (() => {})
  const onShotEnd = options.onShotEnd || (() => {})
  const onDeath = options.onDeath || (() => {})

  const things = []
  const shots = []
  for (let i = 0; i < POOL; i++) shots.push({ on: false })
  let acc = 0

  const world = {
    things,
    shots,
    frame,
    spawn,
    spawnAway,
    press,
    release,
    charging,
    become,
    nearest,
    fire,
    push,
  }

  function spawn(kind, x, y, player) {
    const e = {
      kind,
      x,
      y,
      px: x,
      py: y,
      vx: 0,
      vy: 0,
      mx: 0,
      my: 0,
      face: 0,
      hp: kinds[kind].hp,
      cool: {},
      held: {},
      player: !!player,
    }
    things.push(e)
    return e
  }

  // spawnAway places a kind at a random spot inside bounds at least min from
  // every player, or returns null when its max is reached or no spot is free.
  function spawnAway(kind, bounds, min) {
    let count = 0
    for (const e of things) if (e.kind === kind) count++
    if (kinds[kind].max && count >= kinds[kind].max) return null
    for (let tries = 0; tries < 20; tries++) {
      const x = bounds.x + Math.random() * bounds.w
      const y = bounds.y + Math.random() * bounds.h
      let ok = !blocked(x, y, kinds[kind].r, world)
      for (const e of things) {
        if (!ok) break
        if (e.player && Math.hypot(e.x - x, e.y - y) < min) ok = false
      }
      if (ok) return spawn(kind, x, y)
    }
    return null
  }

  // press and release are the keys of the thing this visitor plays.
  function press(e, code) {
    const name = moveFor(e, code)
    if (!name || e.held[code] != null) return
    if (!moves[name].charge) use(e, name, 1)
    else e.held[code] = 0
  }

  function release(e, code) {
    const t = e.held[code]
    delete e.held[code]
    const name = moveFor(e, code)
    if (t == null || !name || !moves[name].charge) return
    use(e, name, power(moves[name], t))
  }

  // charging is 0 to 1 while a key is held, for a charge bar.
  function charging(e, code) {
    const name = moveFor(e, code)
    return e.held[code] == null || !name ? 0 : power(moves[name], e.held[code])
  }

  function moveFor(e, code) {
    const own = kinds[e.kind]
    return own.moves && own.moves[code]
  }

  // frame takes the real dt and steps the world in fixed STEPs. It returns
  // how far into the next step it is, so drawing can blend px to x. A long
  // pause runs at most CATCHUP seconds of steps, not the whole gap.
  function frame(dt) {
    acc = Math.min(acc + dt, CATCHUP)
    while (acc >= STEP) {
      step()
      acc -= STEP
    }
    return acc / STEP
  }

  function step() {
    const ease = Math.exp(-EASE * STEP)
    for (const e of things) {
      const k = kinds[e.kind]
      e.px = e.x
      e.py = e.y
      for (const c in e.cool) e.cool[c] = Math.max(0, e.cool[c] - STEP)
      for (const h in e.held) e.held[h] += STEP
      if (e.driven) continue // the page moves it, the world runs only its moves
      if (brains[k.brain]) brains[k.brain](e, world)
      const len = Math.max(1, Math.hypot(e.mx, e.my))
      const tx = (e.mx / len) * k.speed
      const ty = (e.my / len) * k.speed
      e.vx = tx + (e.vx - tx) * ease
      e.vy = ty + (e.vy - ty) * ease
      const nx = e.x + e.vx * STEP
      const ny = e.y + e.vy * STEP
      if (!blocked(nx, e.y, k.r, world)) e.x = nx
      else e.vx = 0
      if (!blocked(e.x, ny, k.r, world)) e.y = ny
      else e.vy = 0
    }
    for (const s of shots) if (s.on) fly(s)
    for (let j = things.length - 1; j >= 0; j--) {
      if (things[j].hp <= 0) onDeath(things.splice(j, 1)[0], world)
    }
  }

  function fly(s) {
    const def = defs[s.type]
    const d = def.speed * STEP
    s.px = s.x
    s.py = s.y
    s.x += s.dx * d
    s.y += s.dy * d
    s.went += d
    if (blocked(s.x, s.y, def.r, world)) return end(s, 'wall')
    for (const e of things) {
      if (e === s.owner || e.hp <= 0) continue
      if (Math.hypot(e.x - s.x, e.y - s.y) <= def.r + kinds[e.kind].r) {
        e.hp -= def.damage
        onHit(s, e, world)
        return end(s, 'hit')
      }
    }
    if (s.went >= def.range) end(s, 'range')
  }

  function end(s, why) {
    s.on = false
    onShotEnd(s, why, world)
  }

  // fire takes the first shot with no flight in it, aimed along face. It
  // returns null when every shot is in flight.
  function fire(e, type) {
    for (const s of shots) {
      if (s.on) continue
      s.on = true
      s.type = type
      s.owner = e
      s.went = 0
      s.x = s.px = e.x
      s.y = s.py = e.y
      s.dx = Math.cos(e.face)
      s.dy = Math.sin(e.face)
      return s
    }
    return null
  }

  function use(e, name, p) {
    if (e.hp <= 0 || e.cool[name] > 0 || moves[name].run(e, p, world) === false) return
    e.cool[name] = moves[name].cooldown
    onMove(name, e, p, world)
  }

  function power(m, held) {
    const lo = m.min || 0
    return held < HOLD ? lo : lo + (1 - lo) * Math.min(1, (held - HOLD) / m.charge)
  }

  // push adds speed along face. The easing in step turns it into a slide.
  function push(e, v) {
    e.vx += Math.cos(e.face) * v
    e.vy += Math.sin(e.face) * v
  }

  // become turns a thing into another kind: its moves and size change, its
  // health keeps the same share, and its cooldowns carry over.
  function become(e, kind) {
    e.hp = (e.hp / kinds[e.kind].hp) * kinds[kind].hp
    e.kind = kind
    e.held = {}
  }

  // nearest picks the closest thing other than e that passes pick.
  function nearest(e, pick) {
    let best = null
    let bd = Infinity
    for (const o of things) {
      if (o === e || !pick(o)) continue
      const d = Math.hypot(o.x - e.x, o.y - e.y)
      if (d < bd) {
        bd = d
        best = o
      }
    }
    return best
  }

  return world
}
