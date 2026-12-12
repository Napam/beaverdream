// Sharp 2D drawing: a view that follows its CSS box and pixel ratio, a
// camera, a chunk-cached tile layer, autotiling, sprites from text,
// parallax, y sorting and a light layer. The page supplies the canvas, the
// frame loop and the art.

function surface(w, h) {
  const s = typeof OffscreenCanvas !== 'undefined' ? new OffscreenCanvas(w, h) : document.createElement('canvas')
  s.width = w
  s.height = h
  return s
}

// view fits a canvas to its CSS box times the screen's pixel ratio, now and
// whenever the window or the box changes. With pixel, pixel art stays
// crisp. Draw in CSS px and call begin() at the top of every frame.
export function view(el, pixel) {
  const ctx = el.getContext('2d')
  const v = { el, ctx, w: 0, h: 0, ratio: 1 }
  let wrote = false
  if (pixel) el.style.imageRendering = 'pixelated'
  v.fit = () => {
    const box = el.getBoundingClientRect()
    v.ratio = (typeof devicePixelRatio === 'number' && devicePixelRatio) || 1
    v.w = box.width
    v.h = box.height
    const bw = Math.round(v.w * v.ratio)
    const bh = Math.round(v.h * v.ratio)
    if (el.width !== bw || el.height !== bh) {
      el.width = bw
      el.height = bh
      wrote = true
    }
  }
  v.begin = () => {
    ctx.setTransform(v.ratio, 0, 0, v.ratio, 0, 0)
    ctx.imageSmoothingEnabled = !pixel // a resize resets it
    ctx.clearRect(0, 0, v.w, v.h)
  }
  v.fit()
  addEventListener('resize', v.fit) // also fires when the pixel ratio changes
  // The box also changes with no window resize: a panel opens, posts
  // arrive. A canvas that CSS does not size takes its box from its own
  // pixels, so a change fit itself caused is skipped, or it would grow
  // forever.
  if (typeof ResizeObserver !== 'undefined') {
    new ResizeObserver(() => {
      const box = el.getBoundingClientRect()
      const own = wrote && box.width === el.width && box.height === el.height
      wrote = false
      if (!own) v.fit()
    }).observe(el)
  }
  return v
}

// camera looks at the world point x, y, which sits at the screen's center.
// zoom is CSS px per world unit. shakeX, shakeY take the feel skill's shake
// in px. With snap, the world lands on whole device pixels.
export function camera(v, snap) {
  const c = { x: 0, y: 0, zoom: 1, shakeX: 0, shakeY: 0, snap: !!snap }
  function offset() {
    let tx = v.w / 2 + c.shakeX - c.x * c.zoom
    let ty = v.h / 2 + c.shakeY - c.y * c.zoom
    if (c.snap) {
      tx = Math.round(tx * v.ratio) / v.ratio
      ty = Math.round(ty * v.ratio) / v.ratio
    }
    return [tx, ty]
  }
  // Draw the world between begin and end, the HUD after end.
  c.begin = () => {
    const o = offset()
    v.ctx.save()
    v.ctx.translate(o[0], o[1])
    v.ctx.scale(c.zoom, c.zoom)
  }
  c.end = () => v.ctx.restore()
  // toWorld turns a mouse position on the canvas (e.offsetX, e.offsetY)
  // into the world point under it; toScreen goes back.
  c.toWorld = (sx, sy) => {
    const o = offset()
    return { x: (sx - o[0]) / c.zoom, y: (sy - o[1]) / c.zoom }
  }
  c.toScreen = (x, y) => {
    const o = offset()
    return { x: x * c.zoom + o[0], y: y * c.zoom + o[1] }
  }
  // visible is the range of cells of size world units on screen, both ends
  // included. Loop over it instead of the whole map.
  c.visible = (size) => {
    const a = c.toWorld(0, 0)
    const b = c.toWorld(v.w, v.h)
    return {
      x0: Math.floor(a.x / size),
      y0: Math.floor(a.y / size),
      x1: Math.floor(b.x / size),
      y1: Math.floor(b.y / size),
    }
  }
  return c
}

// layer caches a w by h tile map in chunks of 8 by 8 tiles, each tile size
// world units, drawn at res cache px per world unit. drawTile(ctx, x, y)
// draws one tile at x * size, y * size, the same code as without a cache.
// Chunks are drawn when first seen and again after mark; far ones are
// dropped past MAX, so a big map costs only what is near.
export function layer(w, h, size, drawTile, res) {
  const N = 8
  const MAX = 96
  res = res || 2
  const cw = Math.ceil(w / N)
  const ch = Math.ceil(h / N)
  const px = Math.ceil(N * size * res)
  const chunks = []
  const used = []
  const dirty = new Uint8Array(cw * ch).fill(1)
  const built = []
  let frame = 0
  const L = { builds: 0 }
  function build(i) {
    const cx = i % cw
    const cy = Math.floor(i / cw)
    if (!chunks[i]) {
      chunks[i] = surface(px, px)
      built.push(i)
    }
    const g = chunks[i].getContext('2d')
    g.setTransform(1, 0, 0, 1, 0, 0)
    g.clearRect(0, 0, px, px)
    g.setTransform(res, 0, 0, res, -cx * N * size * res, -cy * N * size * res)
    for (let y = cy * N; y < Math.min(h, cy * N + N); y++)
      for (let x = cx * N; x < Math.min(w, cx * N + N); x++) drawTile(g, x, y)
    dirty[i] = 0
    L.builds++
  }
  // mark redraws the tiles from x0, y0 to x1, y1 and their neighbors, whose
  // edges may change with them.
  L.mark = (x0, y0, x1, y1) => {
    if (x1 == null) {
      x1 = x0
      y1 = y0
    }
    for (let cy = Math.max(0, Math.floor((y0 - 1) / N)); cy <= Math.min(ch - 1, Math.floor((y1 + 1) / N)); cy++)
      for (let cx = Math.max(0, Math.floor((x0 - 1) / N)); cx <= Math.min(cw - 1, Math.floor((x1 + 1) / N)); cx++)
        dirty[cy * cw + cx] = 1
  }
  // draw goes between cam.begin() and cam.end().
  L.draw = (ctx, cam) => {
    frame++
    const r = cam.visible(N * size)
    for (let cy = Math.max(0, r.y0); cy <= Math.min(ch - 1, r.y1); cy++)
      for (let cx = Math.max(0, r.x0); cx <= Math.min(cw - 1, r.x1); cx++) {
        const i = cy * cw + cx
        if (!chunks[i] || dirty[i]) build(i)
        used[i] = frame
        ctx.drawImage(chunks[i], cx * N * size, cy * N * size, N * size, N * size)
      }
    if (built.length > MAX) {
      built.sort((a, b) => used[a] - used[b])
      while (built.length > MAX && used[built[0]] !== frame) chunks[built.shift()] = null
    }
  }
  L.cached = () => built.length
  return L
}

// autotile tells which sides of tile x, y join a tile of the same kind:
// 1 up, 2 right, 4 down, 8 left, added. same(x, y) is true for the kind. A
// side not in the mask is an edge: draw the rim, the grass, the outline.
export function autotile(same, x, y) {
  return (
    (same(x, y - 1) ? 1 : 0) |
    (same(x + 1, y) ? 2 : 0) |
    (same(x, y + 1) ? 4 : 0) |
    (same(x - 1, y) ? 8 : 0)
  )
}

// sprite draws rows of text once into an image: each character is one pixel
// of palette[character], and a character not in the palette is clear. scale
// is a whole number. mirror faces it the other way.
export function sprite(rows, palette, scale, mirror) {
  scale = scale || 1
  let w = 0
  for (let r = 0; r < rows.length; r++) w = Math.max(w, rows[r].length)
  const s = surface(w * scale, rows.length * scale)
  const g = s.getContext('2d')
  for (let y = 0; y < rows.length; y++)
    for (let x = 0; x < rows[y].length; x++) {
      const color = palette[rows[y][x]]
      if (!color) continue
      g.fillStyle = color
      g.fillRect((mirror ? w - 1 - x : x) * scale, y * scale, scale, scale)
    }
  return s
}

// solid is a palette with every color replaced, for a white hit flash or a
// shadow from the same rows.
export function solid(palette, color) {
  const out = {}
  for (const k in palette) out[k] = color
  return out
}

// parallax draws layers behind the world, before cam.begin(). Each layer is
// { depth, width, draw(ctx, x, y) }: depth 0 stays put, 1 moves with the
// world. draw paints one copy with its left edge at screen x, shifted down
// by y; copies repeat every width px to fill the screen. A layer without a
// width is drawn once.
export function parallax(v, cam, layers) {
  for (let i = 0; i < layers.length; i++) {
    const l = layers[i]
    const W = l.width > 0 ? l.width : Infinity
    const shift = -cam.x * cam.zoom * l.depth
    const y = -cam.y * cam.zoom * l.depth
    if (W === Infinity) {
      l.draw(v.ctx, shift, y)
      continue
    }
    for (let x = (((shift % W) + W) % W) - W; x < v.w; x += W) l.draw(v.ctx, x, y)
  }
}

// ysort orders things so the lower on screen is drawn later, in front. Keep
// each thing's y at its feet.
export function ysort(list) {
  return list.sort((a, b) => a.y - b.y)
}

// light is a darkness layer at half resolution. Each frame: begin(dark),
// with dark 0 for full day and about 0.85 for night; glow(x, y, r) in screen
// px for every lamp, torch or blast; then draw() after the world.
export function light(v, color) {
  const s = surface(1, 1)
  const g = s.getContext('2d')
  let dark = 0
  const HALF = 0.5
  const soft = surface(64, 64)
  const sg = soft.getContext('2d')
  const grad = sg.createRadialGradient(32, 32, 0, 32, 32, 32)
  grad.addColorStop(0, 'rgba(0,0,0,1)')
  grad.addColorStop(1, 'rgba(0,0,0,0)')
  sg.fillStyle = grad
  sg.fillRect(0, 0, 64, 64)
  const L = {}
  L.begin = (amount) => {
    dark = amount
    const w = Math.max(1, Math.ceil(v.w * HALF))
    const h = Math.max(1, Math.ceil(v.h * HALF))
    if (s.width !== w || s.height !== h) {
      s.width = w
      s.height = h
    }
    g.setTransform(1, 0, 0, 1, 0, 0)
    g.globalCompositeOperation = 'source-over'
    g.clearRect(0, 0, w, h)
    g.globalAlpha = dark
    g.fillStyle = color || '#000'
    g.fillRect(0, 0, w, h)
    g.globalCompositeOperation = 'destination-out'
  }
  L.glow = (x, y, r, strength) => {
    if (dark <= 0) return
    g.globalAlpha = strength == null ? 1 : strength
    g.drawImage(soft, (x - r) * HALF, (y - r) * HALF, 2 * r * HALF, 2 * r * HALF)
  }
  L.draw = () => {
    if (dark <= 0) return
    v.ctx.drawImage(s, 0, 0, v.w, v.h)
  }
  return L
}
