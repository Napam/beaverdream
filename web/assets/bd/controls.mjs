// Input and platformer motion for pages that move something. Both helpers are
// setup only: nothing listens, draws or starts a frame loop until the page
// calls them, and neither needs a global draw.

const FORM = 'input, textarea, select, [contenteditable]'

// bindKeys maps KeyboardEvent.code to an action name, so several keys can
// share one action. held(action) says a bound key is down; pressed(action)
// and released(action) are edges since the last clearEdges(). Read and clear
// them together at the start of the frame. active gates play input: a function returning false
// leaves bound keys and scroll prevention to the browser and to forms.
export function bindKeys(bindings, { active } = {}) {
  const live = typeof active === 'function' ? active : () => active === undefined || !!active
  const down = new Set() // key codes this helper accepted
  const codes = new Map() // action -> held key codes
  const pressed = new Set()
  const released = new Set()

  function inForm(target) {
    return !!(target && target.closest && target.closest(FORM))
  }

  function onDown(e) {
    const action = bindings[e.code]
    if (!action || !live()) return
    if (e.metaKey || e.ctrlKey || e.altKey) return // a shortcut
    if (inForm(e.target)) return // typing belongs to the field
    if (e.code.indexOf('Key') !== 0) e.preventDefault() // arrows and Space scroll
    if (down.has(e.code)) return // a repeat keydown keeps the action held
    down.add(e.code)
    let set = codes.get(action)
    if (!set) codes.set(action, (set = new Set()))
    if (set.size === 0) pressed.add(action)
    set.add(e.code)
  }

  function onUp(e) {
    if (e.key === 'Meta') return drop() // macOS sent no keyup for keys let go under Cmd
    const action = bindings[e.code]
    if (!action || !down.delete(e.code)) return // never pressed here: typed into a form
    const set = codes.get(action)
    if (!set) return
    set.delete(e.code)
    if (set.size === 0) {
      codes.delete(action)
      released.add(action)
    }
  }

  // drop forgets what is down, as on focus loss: a held action is reported as
  // released so the page does not keep moving on a key it will never see up.
  function drop() {
    for (const action of codes.keys()) {
      pressed.delete(action)
      released.add(action)
    }
    codes.clear()
    down.clear()
  }

  globalThis.addEventListener('keydown', onDown)
  globalThis.addEventListener('keyup', onUp)
  globalThis.addEventListener('blur', drop)

  return {
    held(action) {
      const set = codes.get(action)
      return !!set && set.size > 0
    },
    pressed(action) {
      return pressed.has(action)
    },
    released(action) {
      return released.has(action)
    },
    clearEdges() {
      pressed.clear()
      released.clear()
    },
  }
}

// platformer moves a box through a map of rows, '#' solid and anything else
// open. body gives the start x, y, w and h in pixels; speed is px/s, start and
// stop are ease rates per second, gravity and maxFall are px/s and jumpSpeed
// is px/s. press and release take 'left', 'right' or 'jump'; a held action
// ignores repeated presses, so holding jump does not bounce on landing. The
// page calls update(dt) in seconds once per frame and draws me.
export function platformer({
  map,
  tileSize,
  body,
  speed,
  start,
  stop,
  gravity,
  maxFall,
  jumpSpeed,
}) {
  const T = tileSize
  const W = map[0].length * T
  const H = map.length * T
  const me = {
    x: body.x,
    y: body.y,
    w: body.w,
    h: body.h,
    vx: 0,
    vy: 0,
    ground: false,
    coyote: 0,
    buffer: 0,
  }
  const held = { left: false, right: false, jump: false }

  function press(action) {
    if (!(action in held) || held[action]) return
    held[action] = true
    if (action === 'jump') me.buffer = 0.12
  }

  function release(action) {
    if (!(action in held) || !held[action]) return
    held[action] = false
    if (action === 'jump' && me.vy < 0) me.vy *= 0.5 // a tap rises less
  }

  function ease(v, target, k, dt) {
    return target + (v - target) * Math.exp(-k * dt)
  }

  function solid(tx, ty) {
    return !map[ty] || !map[ty][tx] || map[ty][tx] === '#'
  }

  function hits() {
    for (let ty = Math.floor(me.y / T); ty <= Math.floor((me.y + me.h - 0.001) / T); ty++)
      for (let tx = Math.floor(me.x / T); tx <= Math.floor((me.x + me.w - 0.001) / T); tx++)
        if (solid(tx, ty)) return true
    return false
  }

  function update(dt) {
    const dir = (held.right ? 1 : 0) - (held.left ? 1 : 0)
    const vx = me.vx
    let vy = me.vy
    me.vx = ease(vx, dir * speed, (dir ? start : stop) * (me.ground ? 1 : 0.6), dt)
    me.coyote = me.ground ? 0.1 : me.coyote - dt
    me.buffer -= dt
    if (me.buffer > 0 && me.coyote > 0) {
      vy = -jumpSpeed
      me.buffer = me.coyote = 0
    }
    me.vy = Math.min(vy + gravity * dt, maxFall)

    const dx = ((vx + me.vx) / 2) * dt // the average speed is right at any fps
    me.x += dx
    if (hits()) {
      me.x = dx > 0 ? Math.floor((me.x + me.w) / T) * T - me.w : (Math.floor(me.x / T) + 1) * T
      me.vx = 0
    }
    const dy = ((vy + me.vy) / 2) * dt
    me.y += dy
    me.ground = false
    if (hits()) {
      if (dy > 0) {
        me.y = Math.floor((me.y + me.h) / T) * T - me.h
        me.ground = true
      } else me.y = (Math.floor(me.y / T) + 1) * T
      me.vy = 0
    }
  }

  return { me, W, H, press, release, update }
}
