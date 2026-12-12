// Seeded generation for pages: a repeatable generator, seeded noise and
// generators for mazes, dungeons, caves and scattered points. The same seed
// gives the same world in every browser and after a reload.

// hash turns any text or number into a 32-bit seed.
export function hash(text) {
  text = String(text)
  let h = 2166136261
  for (let i = 0; i < text.length; i++) {
    h ^= text.charCodeAt(i)
    h = Math.imul(h, 16777619)
  }
  h ^= h >>> 16
  h = Math.imul(h, 2246822507)
  h ^= h >>> 13
  h = Math.imul(h, 3266489909)
  h ^= h >>> 16
  return h >>> 0
}

// rng returns r: r() is a number in [0, 1), the same series for the same
// seed in every browser. The seed is any text or number.
export function rng(seed) {
  const base = hash(seed)
  let s = base
  function r() {
    s = (s + 0x6d2b79f5) | 0
    let t = Math.imul(s ^ (s >>> 15), 1 | s)
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296
  }
  // lo..hi, both included.
  r.int = (lo, hi) => lo + Math.floor(r() * (hi - lo + 1))
  r.range = (lo, hi) => lo + r() * (hi - lo)
  r.chance = (p) => r() < p
  r.pick = (list) => list[Math.floor(r() * list.length)]
  // weighted takes { name: weight } and returns a name, or undefined when
  // no weight is above 0.
  r.weighted = (table) => {
    let total = 0
    for (const k in table) total += Math.max(0, table[k])
    if (!(total > 0)) return undefined
    let x = r() * total
    let last
    for (const k in table) {
      if (!(table[k] > 0)) continue
      last = k
      x -= table[k]
      if (x < 0) return k
    }
    return last
  }
  // In place, and returns the list.
  r.shuffle = (list) => {
    for (let i = list.length - 1; i > 0; i--) {
      const j = Math.floor(r() * (i + 1))
      const t = list[i]
      list[i] = list[j]
      list[j] = t
    }
    return list
  }
  // fork gives a separate generator for one purpose. It depends only on this
  // seed and the name, so new draws for the loot never move the walls.
  r.fork = (name) => rng(base + ':' + name)
  return r
}

// day is the UTC date of nowMs as YYYY-MM-DD, with offsetDays added first:
// -1 is yesterday, 1 tomorrow. Pass bd.now() so every visitor agrees.
export function day(nowMs, offsetDays = 0) {
  return new Date(nowMs + (offsetDays || 0) * 86400000).toISOString().slice(0, 10)
}

// noise returns n(x, y, octaves): smooth values in -1..1 that change slowly
// with x and y. One octave is soft hills; more add finer detail.
export function noise(seed) {
  const r = rng(seed)
  const p = new Uint8Array(512)
  for (let i = 0; i < 256; i++) p[i] = i
  r.shuffle(p.subarray(0, 256))
  for (let i = 0; i < 256; i++) p[i + 256] = p[i]
  const grad = (g, x, y) => ((g & 1) ? -x : x) + ((g & 2) ? -y : y)
  const fade = (t) => t * t * t * (t * (t * 6 - 15) + 10)
  const lerp = (a, b, t) => a + (b - a) * t
  function one(x, y) {
    let X = Math.floor(x)
    let Y = Math.floor(y)
    x -= X
    y -= Y
    X &= 255
    Y &= 255
    const u = fade(x)
    const v = fade(y)
    const a = p[X] + Y
    const b = p[X + 1] + Y
    return lerp(
      lerp(grad(p[a], x, y), grad(p[b], x - 1, y), u),
      lerp(grad(p[a + 1], x, y - 1), grad(p[b + 1], x - 1, y - 1), u),
      v
    )
  }
  return function (x, y, octaves) {
    let sum = 0
    let amp = 1
    let norm = 0
    for (let o = 0; o < (octaves || 1); o++) {
      sum += amp * one(x, y)
      norm += amp
      amp *= 0.5
      x = x * 2 + 17.17
      y = y * 2 + 31.31
    }
    return sum / norm
  }
}

// An area is w by h cells, cells[y * w + x] 1 for wall and 0 for open.
// wall(x, y) is also true outside it.
function area(w, h, cells) {
  return {
    w,
    h,
    cells,
    wall(x, y) {
      return x < 0 || y < 0 || x >= w || y >= h || cells[y * w + x] === 1
    },
  }
}
const FOUR = [
  [1, 0],
  [-1, 0],
  [0, 1],
  [0, -1],
]

// maze carves w by h rooms into a (2w+1) by (2h+1) area. Every room is
// reachable and, with loops 0, by exactly one way. loops (0..1) opens that
// share of the other walls between rooms, so there are shortcuts.
export function maze(w, h, r, loops) {
  const W = 2 * w + 1
  const H = 2 * h + 1
  const cells = new Uint8Array(W * H).fill(1)
  const seen = new Uint8Array(w * h)
  const stack = [[0, 0]]
  seen[0] = 1
  cells[W + 1] = 0
  while (stack.length) {
    const c = stack[stack.length - 1]
    const next = []
    for (let k = 0; k < 4; k++) {
      const nx = c[0] + FOUR[k][0]
      const ny = c[1] + FOUR[k][1]
      if (nx >= 0 && ny >= 0 && nx < w && ny < h && !seen[ny * w + nx]) next.push([nx, ny])
    }
    if (!next.length) {
      stack.pop()
      continue
    }
    const n = r.pick(next)
    seen[n[1] * w + n[0]] = 1
    cells[(2 * n[1] + 1) * W + 2 * n[0] + 1] = 0
    cells[(c[1] + n[1] + 1) * W + c[0] + n[0] + 1] = 0 // the wall between them
    stack.push(n)
  }
  if (loops)
    for (let y = 1; y < H - 1; y++)
      for (let x = 1; x < W - 1; x++)
        if ((x + y) % 2 && cells[y * W + x] && r.chance(loops)) cells[y * W + x] = 0
  return area(W, H, cells)
}

// rooms places up to count rooms, each min to max cells wide, apart from
// each other, and joins each one to the closest earlier room by a corridor,
// so every room is reachable. The area's rooms list has each room's x, y, w,
// h and its center cx, cy.
export function rooms(w, h, r, count, min, max) {
  const cells = new Uint8Array(w * h).fill(1)
  const list = []
  function dig(x, y) {
    cells[y * w + x] = 0
  }
  // A straight corridor, across or down.
  function line(x0, y0, x1, y1) {
    for (let y = Math.min(y0, y1); y <= Math.max(y0, y1); y++)
      for (let x = Math.min(x0, x1); x <= Math.max(x0, x1); x++) dig(x, y)
  }
  for (let tries = 0; list.length < count && tries < count * 30; tries++) {
    const rw = r.int(min, max)
    const rh = r.int(min, max)
    if (rw > w - 2 || rh > h - 2) continue
    const x = r.int(1, w - rw - 1)
    const y = r.int(1, h - rh - 1)
    let clear = true
    for (let i = 0; i < list.length && clear; i++) {
      const o = list[i]
      clear = x > o.x + o.w || o.x > x + rw || y > o.y + o.h || o.y > y + rh // one wall between
    }
    if (!clear) continue
    list.push({ x, y, w: rw, h: rh, cx: x + (rw >> 1), cy: y + (rh >> 1) })
    for (let yy = y; yy < y + rh; yy++) for (let xx = x; xx < x + rw; xx++) dig(xx, yy)
  }
  for (let a = 1; a < list.length; a++) {
    const from = list[a]
    let to = list[0]
    for (let b = 1; b < a; b++)
      if (
        Math.abs(list[b].cx - from.cx) + Math.abs(list[b].cy - from.cy) <
        Math.abs(to.cx - from.cx) + Math.abs(to.cy - from.cy)
      )
        to = list[b]
    const across = r.chance(0.5) // turn the corner after going across, or after going down
    const bx = across ? to.cx : from.cx
    const by = across ? from.cy : to.cy
    line(from.cx, from.cy, bx, by)
    line(bx, by, to.cx, to.cy)
  }
  const out = area(w, h, cells)
  out.rooms = list
  return out
}

// cave grows open ground from a random fill: fill defaults to 0.45, the share
// that starts as wall, and steps (default 4) smooth it. Only the largest open
// region is kept, so every open cell is reachable. The edge is always wall.
export function cave(w, h, r, fill, steps) {
  fill = fill == null ? 0.45 : fill
  steps = steps == null ? 4 : steps
  let cells = new Uint8Array(w * h)
  const edge = (x, y) => x === 0 || y === 0 || x === w - 1 || y === h - 1
  for (let y = 0; y < h; y++)
    for (let x = 0; x < w; x++) cells[y * w + x] = edge(x, y) || r.chance(fill) ? 1 : 0
  for (let s = 0; s < steps; s++) {
    const next = new Uint8Array(w * h)
    for (let y = 0; y < h; y++)
      for (let x = 0; x < w; x++) {
        let walls = 0
        for (let dy = -1; dy <= 1; dy++)
          for (let dx = -1; dx <= 1; dx++) {
            if (!dx && !dy) continue
            const ax = x + dx
            const ay = y + dy
            if (ax < 0 || ay < 0 || ax >= w || ay >= h || cells[ay * w + ax]) walls++
          }
        next[y * w + x] = edge(x, y) || walls > 4 ? 1 : walls < 4 ? 0 : cells[y * w + x]
      }
    cells = next
  }
  const label = new Int32Array(w * h)
  let best = 0
  let bestSize = 0
  let id = 0
  for (let i = 0; i < w * h; i++) {
    if (cells[i] || label[i]) continue
    const queue = [i]
    let size = 0
    label[i] = ++id
    while (queue.length) {
      const c = queue.pop()
      const cx = c % w
      const cy = Math.floor(c / w)
      size++
      for (let k = 0; k < 4; k++) {
        const nx = cx + FOUR[k][0]
        const ny = cy + FOUR[k][1]
        const ni = ny * w + nx
        if (nx >= 0 && ny >= 0 && nx < w && ny < h && !cells[ni] && !label[ni]) {
          label[ni] = id
          queue.push(ni)
        }
      }
    }
    if (size > bestSize) {
      bestSize = size
      best = id
    }
  }
  for (let i = 0; i < w * h; i++) if (!cells[i] && label[i] !== best) cells[i] = 1
  return area(w, h, cells)
}

// scatter places points over w by h with no two closer than gap and no big
// empty holes: trees, rocks, stars, pickups. ok(x, y), if given, refuses a
// spot, such as one inside a wall.
export function scatter(w, h, gap, r, ok) {
  const size = gap / Math.SQRT2
  const gw = Math.ceil(w / size)
  const gh = Math.ceil(h / size)
  const grid = new Int32Array(gw * gh).fill(-1)
  const points = []
  const active = []
  const gap2 = gap * gap
  function free(x, y) {
    if (x < 0 || y < 0 || x >= w || y >= h || (ok && !ok(x, y))) return false
    const gx = Math.floor(x / size)
    const gy = Math.floor(y / size)
    for (let j = Math.max(0, gy - 2); j <= Math.min(gh - 1, gy + 2); j++)
      for (let i = Math.max(0, gx - 2); i <= Math.min(gw - 1, gx + 2); i++) {
        const n = grid[j * gw + i]
        if (n < 0) continue
        const dx = points[n].x - x
        const dy = points[n].y - y
        if (dx * dx + dy * dy < gap2) return false
      }
    return true
  }
  function add(x, y) {
    grid[Math.floor(y / size) * gw + Math.floor(x / size)] = points.length
    active.push(points.length)
    points.push({ x, y })
  }
  // Grow from a random free spot until nothing fits, then try new spots, so
  // places ok cuts apart get filled too. 30 misses in a row ends it.
  for (let misses = 0; misses < 30; ) {
    const sx = r.range(0, w)
    const sy = r.range(0, h)
    if (!free(sx, sy)) {
      misses++
      continue
    }
    misses = 0
    add(sx, sy)
    while (active.length) {
      const k = r.int(0, active.length - 1)
      const p = points[active[k]]
      let placed = false
      for (let n = 0; n < 30 && !placed; n++) {
        const dx = r.range(-2, 2) * gap
        const dy = r.range(-2, 2) * gap
        const d2 = dx * dx + dy * dy
        if (d2 < gap2 || d2 > 4 * gap2) continue // only the ring from gap to 2 gap
        if (free(p.x + dx, p.y + dy)) {
          add(p.x + dx, p.y + dy)
          placed = true
        }
      }
      if (!placed) {
        active[k] = active[active.length - 1]
        active.pop()
      }
    }
  }
  return points
}
