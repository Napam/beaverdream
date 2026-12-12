// A grid world that collision, rays, damage and drawing all read, plus a
// spatial hash for finding nearby things without testing every pair.

// grid is a box of cells, w by h by d, each size world units wide. A cell
// holds hit points: 0 is empty, 1 to 255 is solid. A 2D world has d = 1.
export function grid(w, h, d, size) {
  const CHUNK = 8 // drawing rebuilds changed chunks of 8 by 8 by 8 cells
  let hp = new Uint8Array(w * h * d)
  let base = hp.slice()
  let dirty = {}
  const g = { w, h, d, size }
  const inside = (x, y, z) => x >= 0 && y >= 0 && z >= 0 && x < w && y < h && z < d
  const at = (x, y, z) => (z * h + y) * w + x
  function mark(x, y, z) {
    dirty[Math.floor(x / CHUNK) + ',' + Math.floor(y / CHUNK) + ',' + Math.floor(z / CHUNK)] = true
  }
  const cell = (v) => Math.floor(v / size)

  g.get = (x, y, z) => (inside(x, y, z || 0) ? hp[at(x, y, z || 0)] : 0)
  g.set = (x, y, z, v) => {
    z = z || 0
    v = Math.max(0, Math.min(255, v | 0))
    if (!inside(x, y, z) || hp[at(x, y, z)] === v) return
    hp[at(x, y, z)] = v
    mark(x, y, z)
  }
  // fill sets every cell from (x0, y0, z0) to (x1, y1, z1), inclusive.
  g.fill = (x0, y0, z0, x1, y1, z1, v) => {
    for (let z = z0; z <= z1; z++)
      for (let y = y0; y <= y1; y++) for (let x = x0; x <= x1; x++) g.set(x, y, z, v)
  }
  g.solidAt = (px, py, pz) => g.get(cell(px), cell(py), cell(pz || 0)) > 0
  // box is the min corner x, y, z and its size w, h, d in world units.
  g.boxHits = (b) => {
    const e = 0.0001
    const bz = b.z || 0
    for (let z = cell(bz); z <= Math.max(cell(bz), cell(bz + (b.d || 0) - e)); z++)
      for (let y = cell(b.y); y <= cell(b.y + b.h - e); y++)
        for (let x = cell(b.x); x <= cell(b.x + b.w - e); x++) if (g.get(x, y, z) > 0) return true
    return false
  }
  // ray walks the cells from (ox, oy, oz) along (dx, dy, dz) and returns the
  // first solid one within max: its cell, the distance t, the hit point and
  // the face normal. null means clear. Without a finite max it goes to the
  // far side of the grid.
  g.ray = (ox, oy, oz, dx, dy, dz, max) => {
    const len = Math.hypot(dx, dy, dz)
    if (!len) return null
    oz = oz || 0
    if (!(max < Infinity)) max = Math.hypot(w, h, d) * size
    dx /= len
    dy /= len
    dz /= len
    let x = cell(ox)
    let y = cell(oy)
    let z = cell(oz)
    const sx = dx > 0 ? 1 : -1
    const sy = dy > 0 ? 1 : -1
    const sz = dz > 0 ? 1 : -1
    let tx = dx ? ((x + (dx > 0)) * size - ox) / dx : Infinity
    let ix = dx ? size / Math.abs(dx) : Infinity
    let ty = dy ? ((y + (dy > 0)) * size - oy) / dy : Infinity
    let iy = dy ? size / Math.abs(dy) : Infinity
    let tz = dz ? ((z + (dz > 0)) * size - oz) / dz : Infinity
    let iz = dz ? size / Math.abs(dz) : Infinity
    let t = 0
    let n = [0, 0, 0]
    while (t <= max) {
      if (g.get(x, y, z) > 0)
        return { x, y, z, t, px: ox + dx * t, py: oy + dy * t, pz: oz + dz * t, n }
      if (tx < ty && tx < tz) {
        x += sx
        t = tx
        tx += ix
        n = [-sx, 0, 0]
      } else if (ty < tz) {
        y += sy
        t = ty
        ty += iy
        n = [0, -sy, 0]
      } else {
        z += sz
        t = tz
        tz += iz
        n = [0, 0, -sz]
      }
    }
    return null
  }
  // sees is line of sight between two points.
  g.sees = (a, b) => {
    const dz = (b.z || 0) - (a.z || 0)
    const dist = Math.hypot(b.x - a.x, b.y - a.y, dz)
    return !g.ray(a.x, a.y, a.z || 0, b.x - a.x, b.y - a.y, dz, dist - 0.0001)
  }
  // carve takes power hit points from every cell whose center is within r of
  // the point, and returns how many it emptied. Without power it empties.
  g.carve = (px, py, pz, r, power) => {
    let broke = 0
    const flat = d === 1
    const lo = (v) => Math.max(0, cell(v - r)) // only cells inside the grid
    const hi = (v, n) => Math.min(n - 1, cell(v + r))
    for (let z = lo(pz || 0); z <= hi(pz || 0, d); z++)
      for (let y = lo(py); y <= hi(py, h); y++)
        for (let x = lo(px); x <= hi(px, w); x++) {
          const v = g.get(x, y, z)
          if (!v) continue
          const cz = flat ? 0 : (z + 0.5) * size - (pz || 0)
          if (Math.hypot((x + 0.5) * size - px, (y + 0.5) * size - py, cz) > r) continue
          const left = power == null ? 0 : Math.max(0, v - Math.max(0, power))
          g.set(x, y, z, left)
          if (!left) broke++
        }
    return broke
  }
  // save keeps the current cells as the in-memory baseline restore returns
  // to, for a new round. Changes that must outlive the page need a row.
  g.save = () => {
    base = hp.slice()
  }
  g.restore = () => {
    for (let i = 0; i < hp.length; i++)
      if (hp[i] !== base[i]) {
        hp[i] = base[i]
        mark(i % w, Math.floor(i / w) % h, Math.floor(i / (w * h)))
      }
  }
  // takeDirty returns the chunks changed since the last call, as "cx,cy,cz"
  // keys, so drawing rebuilds only those.
  g.takeDirty = () => {
    const k = Object.keys(dirty)
    dirty = {}
    return k
  }
  return g
}

// hash finds things near a point without testing every pair. Clear and add
// everything once a step, then ask near(). Things have x, y, z and r.
export function hash(size) {
  const buckets = new Map()
  let big = 0 // big is the largest r added
  const key = (x, y, z) => x + ',' + y + ',' + z
  const h = {}
  h.clear = () => {
    buckets.clear()
    big = 0
  }
  h.add = (e) => {
    if (e.r > big) big = e.r
    const k = key(Math.floor(e.x / size), Math.floor(e.y / size), Math.floor((e.z || 0) / size))
    if (!buckets.has(k)) buckets.set(k, [])
    buckets.get(k).push(e)
  }
  // near calls fn for every thing whose circle or sphere touches the one at
  // (x, y, z) with radius r, the asker included. It reads every bucket the
  // reach covers, or all of them when the reach covers more, so any r is
  // right and a small r usually touches only a few.
  h.near = (x, y, z, r, fn) => {
    z = z || 0
    function test(list) {
      for (let n = 0; n < list.length; n++) {
        const e = list[n]
        if (Math.hypot(e.x - x, e.y - y, (e.z || 0) - z) <= r + (e.r || 0)) fn(e)
      }
    }
    const m = r + big
    const x0 = Math.floor((x - m) / size)
    const y0 = Math.floor((y - m) / size)
    const z0 = Math.floor((z - m) / size)
    const x1 = Math.floor((x + m) / size)
    const y1 = Math.floor((y + m) / size)
    const z1 = Math.floor((z + m) / size)
    if (!((x1 - x0 + 1) * (y1 - y0 + 1) * (z1 - z0 + 1) <= buckets.size)) return buckets.forEach(test)
    for (let k = z0; k <= z1; k++)
      for (let j = y0; j <= y1; j++)
        for (let i = x0; i <= x1; i++) {
          const list = buckets.get(key(i, j, k))
          if (list) test(list)
        }
  }
  return h
}
