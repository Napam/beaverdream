// A* and a flow field over a grid of open cells, path following and spreading
// apart. Positions in and out are world units; the caller owns passability.

const D = Math.SQRT2
// Eight ways to step from a cell, with the cost of each.
const DIRS = [
  [1, 0, 1],
  [-1, 0, 1],
  [0, 1, 1],
  [0, -1, 1],
  [1, 1, D],
  [1, -1, D],
  [-1, 1, D],
  [-1, -1, D],
]

// heap is a priority queue: pop returns the id pushed with the smallest key.
function heap() {
  const ids = []
  const keys = []
  return {
    size: () => ids.length,
    clear: () => {
      ids.length = 0
      keys.length = 0
    },
    push: (id, key) => {
      let i = ids.length
      ids.push(id)
      keys.push(key)
      while (i > 0) {
        const p = (i - 1) >> 1
        if (keys[p] <= key) break
        ids[i] = ids[p]
        keys[i] = keys[p]
        i = p
      }
      ids[i] = id
      keys[i] = key
    },
    pop: () => {
      const top = ids[0]
      const id = ids.pop()
      const key = keys.pop()
      const n = ids.length
      if (n) {
        let i = 0
        for (;;) {
          let c = 2 * i + 1
          if (c >= n) break
          if (c + 1 < n && keys[c + 1] < keys[c]) c++
          if (keys[c] >= key) break
          ids[i] = ids[c]
          keys[i] = keys[c]
          i = c
        }
        ids[i] = id
        keys[i] = key
      }
      return top
    },
  }
}

// map is w by h cells, each size world units wide. open(cx, cy) says whether
// a walker may stand in that cell; it is read live, so a broken wall opens
// the way at once.
export function map(w, h, size, open) {
  const m = { w, h, size }
  const cost = new Float64Array(w * h)
  const from = new Int32Array(w * h)
  const seen = new Uint32Array(w * h)
  const shut = new Uint32Array(w * h)
  let stamp = 0
  const q = heap()
  const cell = (v) => Math.floor(v / size)
  const ok = (x, y) => x >= 0 && y >= 0 && x < w && y < h && !!open(x, y)
  // A diagonal step needs both side cells open, so nothing cuts a corner.
  function can(x, y, d) {
    if (!ok(x + d[0], y + d[1])) return false
    return !(d[0] && d[1]) || (ok(x + d[0], y) && ok(x, y + d[1]))
  }
  const center = (i) => ({ x: (i % w + 0.5) * size, y: (Math.floor(i / w) + 0.5) * size })
  // Octile distance, never more than the real cost.
  function guess(x, y, tx, ty) {
    const dx = Math.abs(x - tx)
    const dy = Math.abs(y - ty)
    return dx + dy + (D - 2) * Math.min(dx, dy)
  }

  // find returns the cell centers from the start to the goal, start excluded,
  // with path.reached true. When the goal is shut in or off the map, or the
  // budget of cells runs out, it leads to the closest cell it found and
  // reached is false. null means the start is inside a wall.
  m.find = function (ax, ay, bx, by, budget) {
    const sx = cell(ax)
    const sy = cell(ay)
    const tx = cell(bx)
    const ty = cell(by)
    if (!ok(sx, sy)) return null
    budget = budget || 3000
    stamp++
    q.clear()
    // A goal off the map has no cell: -1, so it cannot pass for the cell its
    // number would wrap to.
    const start = sy * w + sx
    const goal = tx >= 0 && ty >= 0 && tx < w && ty < h ? ty * w + tx : -1
    let best = start
    let bestGuess = guess(sx, sy, tx, ty)
    cost[start] = 0
    from[start] = -1
    seen[start] = stamp
    q.push(start, bestGuess)
    for (let n = 0; q.size() && n < budget; ) {
      const cur = q.pop()
      if (shut[cur] === stamp) continue
      shut[cur] = stamp
      n++
      if (cur === goal) {
        best = cur
        break
      }
      const x = cur % w
      const y = Math.floor(cur / w)
      const left = guess(x, y, tx, ty)
      if (left < bestGuess) {
        best = cur
        bestGuess = left
      }
      for (let k = 0; k < 8; k++) {
        const d = DIRS[k]
        if (!can(x, y, d)) continue
        const nb = cur + d[1] * w + d[0]
        const c = cost[cur] + d[2]
        if (shut[nb] === stamp || (seen[nb] === stamp && c >= cost[nb])) continue
        seen[nb] = stamp
        cost[nb] = c
        from[nb] = cur
        q.push(nb, c + guess(nb % w, Math.floor(nb / w), tx, ty))
      }
    }
    const path = []
    for (let i = best; i !== start; i = from[i]) path.push(center(i))
    path.reverse()
    path.reached = best === goal
    return path
  }

  // flow measures every open cell's walking distance to the nearest of some
  // targets at once, so any number of walkers can ask it the way.
  m.flow = function () {
    const dist = new Float64Array(w * h)
    const done = new Uint8Array(w * h)
    let at = {}
    const f = {}
    // build takes the targets as points with x and y, and forgets the old ones.
    f.build = (targets) => {
      dist.fill(Infinity)
      done.fill(0)
      at = {}
      q.clear()
      for (let t = 0; t < targets.length; t++) {
        const tx = cell(targets[t].x)
        const ty = cell(targets[t].y)
        if (!ok(tx, ty)) continue
        const i = ty * w + tx
        dist[i] = 0
        at[i] = { x: targets[t].x, y: targets[t].y }
        q.push(i, 0)
      }
      while (q.size()) {
        const cur = q.pop()
        if (done[cur]) continue
        done[cur] = 1
        const x = cur % w
        const y = Math.floor(cur / w)
        for (let k = 0; k < 8; k++) {
          const d = DIRS[k]
          if (!can(x, y, d)) continue
          const nb = cur + d[1] * w + d[0]
          const c = dist[cur] + d[2]
          if (c < dist[nb]) {
            dist[nb] = c
            q.push(nb, c)
          }
        }
      }
    }
    // dist is how many cells of walking lie between a point and the nearest
    // target: 0 in a target's cell, Infinity when no target can be reached.
    f.dist = (x, y) => {
      const cx = cell(x)
      const cy = cell(y)
      return cx >= 0 && cy >= 0 && cx < w && cy < h ? dist[cy * w + cx] : Infinity
    }
    // toward returns the point to head for next: the center of the neighbor
    // closest to a target, or the target itself in its own cell. null when no
    // target can be reached from here.
    f.toward = (x, y) => {
      const cx = cell(x)
      const cy = cell(y)
      const i = cy * w + cx
      const here = f.dist(x, y)
      if (!(here < Infinity)) return null
      if (here === 0) return at[i]
      let best = -1
      let low = here
      for (let k = 0; k < 8; k++) {
        const d = DIRS[k]
        if (!can(cx, cy, d)) continue
        const nb = i + d[1] * w + d[0]
        if (dist[nb] < low) {
          low = dist[nb]
          best = nb
        }
      }
      return best < 0 ? null : center(best)
    }
    return f
  }
  return m
}

// follow returns the point to head for along a path from find, dropping the
// points already within reach. It keeps the last point, so a walker stops at
// the goal. null when the path is empty.
export function follow(path, x, y, reach) {
  while (path.length > 1 && Math.hypot(path[0].x - x, path[0].y - y) <= reach) path.shift()
  return path[0] || null
}

// apart returns a push away from every thing in list that is closer than both
// radii plus gap, stronger the deeper the overlap. Add it to the walker's
// direction so a crowd spreads out instead of stacking. e itself may be in
// the list.
export function apart(e, list, gap) {
  let px = 0
  let py = 0
  for (let i = 0; i < list.length; i++) {
    const o = list[i]
    if (o === e) continue
    const room = (e.r || 0) + (o.r || 0) + (gap || 0)
    let dx = e.x - o.x
    let dy = e.y - o.y
    let d = Math.hypot(dx, dy)
    if (d >= room) continue
    const push = (room - d) / room
    if (!d) {
      const a = Math.random() * 2 * Math.PI
      dx = Math.cos(a)
      dy = Math.sin(a)
      d = 1
    }
    px += (dx / d) * push
    py += (dy / d) * push
  }
  return { x: px, y: py }
}
