package skills

// charactersReference is the characters skill: three.js figures from body
// plans, animated from how they move, plus the same motion for 2D. The model
// reads it with load_skill. The script block is run by characters_test.go
// against the vendored three.js, which checks every plan's height and
// ground line, feet on the ground without sliding (pet, tall and horse
// legs), which way leg joints point, gait phases, arm swing, bob, lean,
// landing, smooth blends, proportions, eyes visible and on the head, the
// serpent's slither, fish, ghost and machine motion, the text's recipes,
// seeded looks, actions, wings, hops and the 2D numbers from a kit made
// without three.js; change both together.
const charactersReference = `CHARACTERS REFERENCE:
Use this for any character someone plays or meets: players, enemies,
animals, pets, monsters, robots, cars, trains, planes, helicopters, boats,
rockets, balloons. The kit is a helper: it gives a
body a skeleton, a walk, a run, a jump and a starting shape. The design is
yours. This core is tested. Reuse helpers already on the page, or copy the
functions you need with their dependencies intact. For 2D, use motion and its
helpers without the three.js rig. Put them in the module script or a plain
script before it.

<script>
function characterKit(THREE) {
  var TAU = Math.PI * 2, ZERO = [0, 0, 0]
  function clamp(v, a, b) { return v < a ? a : v > b ? b : v }
  function smooth(t) { t = clamp(t, 0, 1); return t * t * (3 - 2 * t) }
  function toward(cur, goal, k, dt) { return cur + (goal - cur) * (1 - Math.exp(-k * dt)) }
  function frac(x) { return x - Math.floor(x) }
  function wrap(a) { return a - TAU * Math.floor((a + Math.PI) / TAU) }
  function rng(seed) {
    var s = 2166136261, text = String(seed)
    for (var i = 0; i < text.length; i++) { s ^= text.charCodeAt(i); s = Math.imul(s, 16777619) }
    function r() {
      s = (s + 0x6D2B79F5) | 0
      var t = Math.imul(s ^ (s >>> 15), 1 | s)
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296
    }
    r.pick = function (list) { return list[Math.floor(r() * list.length)] }
    return r
  }

  // motion turns movement into angles, with no three.js, so 2D can use it.
  // d.legs: [{ L, phase, bend, splay, rest, across }]: L hip to sole, phase
  // 0..1 in the step cycle, bend -1 for a joint that points back (hind
  // legs), splay radians outward, rest the share of L the hip stands at,
  // across 1 or -1 for a leg on the left or right that steps sideways (a
  // crab: speed is then sideways, toward the left). Each frame
  // update(dt, { speed, vy, turn, grounded, aim }): speed along facing,
  // negative backward; vy up; turn rad/s; aim { yaw, pitch } for the head,
  // relative to the body. Then read legs[i].thigh and knee (radians, forward
  // positive), bodyY (add to the hip height), arms[i].swing, raise and
  // elbow, lean, roll, pitch, headYaw, headPitch, squash, breath, blink,
  // hopY and flap.
  function motion(d) {
    var legs = (d.legs || []).map(function (l) {
      var splay = l.splay || 0, rest = (l.rest || 0.97) * l.L
      // A splayed foot keeps its sideways distance from the hip, side.
      return { L: l.L, bend: l.bend || 1, phase: l.phase || 0, R: rest * Math.cos(splay), side: rest * Math.sin(splay),
        spread: splay, across: l.across || 0, u: 0, h: 0, thigh: 0, knee: 0 }
    })
    // reach is how far forward and how far out each foot is from its hip.
    function reach(l) { return l.across ? [0, l.side + l.across * l.u] : [l.u, l.side] }
    var arms = []
    for (var i = 0; i < (d.arms || 0); i++) arms.push({ swing: 0, raise: 0, elbow: 0.2 })
    var upright = d.lean == null ? 1 : d.lean
    var m = { legs: legs, arms: arms, hip: legs.length ? legs[0].R : (d.H || 1) * 0.3, t: 0, cycle: 0, speed: 0, vy: 0,
      air: 0, walk: 0, crouch: 0, bodyY: 0, lean: 0, roll: 0, pitch: 0, headYaw: 0, headPitch: 0,
      breath: 0, blink: 1, hop: 0, hopY: 0, squash: 1, flap: 0 }
    var airTime = 0, fall = 0, dip = 0, run = 0, rise = 0, nextBlink = 2, seed = frac((d.seed || 0) * 0.618 + 0.1), acts = {}, offsets = {}
    // act plays a move on a named joint for seconds: fn(k), k 0..1, returns
    // [x, y, z] radians added to the pose, faded in and out. A new act on
    // the same joint replaces the old one.
    m.act = function (name, seconds, fn) { acts[name] = { t: 0, len: seconds, fn: fn } }
    m.offset = function (name) { return offsets[name] || ZERO }
    m.update = function (dt, s) {
      dt = clamp(dt || 0, 0, 0.1)
      s = s || {}
      if (dt <= 0) return m
      m.t += dt
      var speed = s.speed || 0, vy = s.vy || 0, turn = s.turn || 0, grounded = s.grounded !== false, R = m.hip
      var accel = clamp((speed - m.speed) / dt, -60 * R, 60 * R)
      m.speed = speed; m.vy = vy
      if (!grounded) { airTime += dt; fall = Math.min(fall, vy) } else {
        if (airTime > 0.15) dip = Math.max(dip, clamp(-fall / (12 * R), 0.25, 1))
        airTime = 0; fall = 0
      }
      dip = toward(dip, 0, 6, dt)
      m.crouch = toward(m.crouch, dip, 14, dt)  // landing sinks in fast, then rises slowly
      m.air = toward(m.air, grounded ? 0 : 1, grounded ? 12 : 8, dt)
      var pace = Math.abs(speed) / R  // leg lengths per second
      m.walk = toward(m.walk, smooth(pace / 1.5), 10, dt)
      var w = m.walk * (1 - m.air)
      run = toward(run, smooth(pace / 3 - 1), 6, dt)
      // D is the ground one step cycle covers, and stance its share with a
      // foot down: a half when walking, less when running, so both feet leave
      // the ground and the stride can grow instead of the legs blurring. Slow
      // walks take shorter steps, not sliding ones; only the slowest shuffle
      // blends toward standing.
      var stance = 0.5 - 0.2 * run, g = Math.max(w, 0.35)
      var D = R * Math.min(1.05 / stance, Math.max(1.3 + 0.12 * pace, pace / 3)) * g
      if (grounded) m.cycle = frac(m.cycle + speed * dt / D)
      rise = toward(rise, vy > 0 ? 1 : 0, 8, dt)
      var A = D * stance / 2, lift = 0.1 * R + 0.15 * A, yb = 0, stepW = w / g
      legs.forEach(function (l) {
        // Stance: the foot moves back exactly as fast as the body moves
        // forward, so it stays planted. Swing: it lifts and returns.
        var p = frac(m.cycle + l.phase), u, h
        if (p < stance) { u = A * (1 - 2 * p / stance); h = 0 } else {
          var q = (p - stance) / (1 - stance)
          u = A * (2 * smooth(q) - 1); h = lift * Math.sin(Math.PI * q)
        }
        var ua = l.R * (0.12 + 0.12 * rise) * (l.phase < 0.5 ? 1 : 0.4), ha = l.R * (0.12 + 0.35 * rise)
        l.u = u * stepW + ua * m.air; l.h = h * stepW + ha * m.air
        // The body sinks just enough for the farthest-reaching foot.
        var f = reach(l)
        yb = Math.min(yb, Math.sqrt(Math.max(0, 0.96 * l.L * l.L - f[0] * f[0] - f[1] * f[1])) + l.h - l.R)
      })
      m.bodyY = yb - m.crouch * 0.25 * R
      legs.forEach(function (l) {  // two equal bones reaching for (side, -down, forward)
        var f = reach(l), down = l.R + m.bodyY - l.h, plane = Math.sqrt(down * down + f[1] * f[1])
        l.spread = Math.atan2(f[1], down)
        var r = clamp(Math.sqrt(f[0] * f[0] + plane * plane), 0.3 * l.L, 0.999 * l.L)
        var k = 2 * Math.acos(r / l.L), a = Math.atan2(f[0], plane)
        l.thigh = a + l.bend * k / 2; l.knee = l.bend * k
      })
      arms.forEach(function (a, i) {
        var leg = legs[i]
        a.swing = (leg ? -leg.u / R * 1.2 : 0) * w + m.air * (0.7 * rise - 0.2)
        a.raise = 0.08 + m.air * (0.5 + 0.4 * rise)
        a.elbow = 0.2 + 0.9 * run * w + 0.3 * m.air
      })
      m.lean = toward(m.lean, clamp(0.03 * pace + 0.02 * accel / R, -0.15, 0.35) * upright, 6, dt)
      m.roll = toward(m.roll, clamp(-0.05 * turn * pace, -0.4, 0.4) * upright, 6, dt)
      m.pitch = toward(m.pitch, clamp(-0.015 * accel / R, -0.15, 0.15), 6, dt)
      var gy = 0, gp = 0
      if (s.aim) { gy = clamp(s.aim.yaw || 0, -1.1, 1.1); gp = clamp(s.aim.pitch || 0, -0.6, 0.6) } else if (d.glance !== false) {
        gy = 0.4 * Math.sin(m.t * 0.45 + seed * TAU) * Math.sin(m.t * 0.17) * (1 - w)
        gp = 0.05 * Math.sin(m.t * 0.3)
      }
      m.headYaw = toward(m.headYaw, gy, 8, dt); m.headPitch = toward(m.headPitch, gp, 8, dt)
      m.breath = 0.025 * Math.sin(m.t * 2.4) * (1 - w)
      m.blink = 1
      if (m.t > nextBlink) {
        m.blink = 0.1
        if (m.t > nextBlink + 0.12) { m.blink = 1; nextBlink = m.t + 2 + 3 * frac(nextBlink * 0.618 + seed) }
      }
      m.squash = 1 - 0.3 * m.crouch
      if (grounded) m.hop += Math.abs(speed) * dt / (R * 2.5)
      m.hopY = Math.sin(Math.PI * frac(m.hop)) * R * 0.5 * w
      m.flap = Math.sin(m.t * TAU * (vy > 0.5 ? 6 : 3.5))
      offsets = {}
      for (var name in acts) {
        var act = acts[name]
        act.t += dt
        if (act.t >= act.len) { delete acts[name]; continue }
        var k = act.t / act.len, fade = smooth(Math.min(1, k / 0.15, (1 - k) / 0.15)), v = act.fn(k) || ZERO
        offsets[name] = [v[0] * fade, v[1] * fade, v[2] * fade]
      }
      return m
    }
    return m
  }

  // look picks colors and extras from a seed, such as a visitor id, so
  // everyone looks different and the same on every screen. o.palette,
  // o.skins and o.hairs are color lists; o.extras the extras it may pick from.
  var PALETTE = ['#d9483b', '#2f6fd6', '#f2b233', '#3fa66b', '#8a4fd0', '#e46aa0', '#26a3b5', '#e97b2c']
  var SKINS = ['#f6d7bd', '#eec09b', '#d39a6c', '#a86c45', '#6f4429']
  var HAIRS = ['#2b2120', '#4a3426', '#8a5a33', '#d9a95b', '#b5452f', '#e8e2d6']
  function look(seed, o) {
    o = o || {}
    var r = rng(seed), pal = o.palette || PALETTE, main = r.pick(pal), second = main
    for (var i = 0; i < 8 && second === main && pal.length > 1; i++) second = r.pick(pal)
    var out = { colors: { main: main, second: second, skin: r.pick(o.skins || SKINS) }, build: r() }
    if (o.extras) out.extras = o.extras.filter(function () { return r() < (o.chance == null ? 0.4 : o.chance) })
    out.colors.hair = r.pick(o.hairs || HAIRS)  // drawn last, so a seed keeps the extras it had before hair
    return out
  }

  var DEFAULTS = { plan: 'biped', height: 1.8, build: 0.5, head: 0.15, eyes: 0.19, shade: 'toon', outline: true }
  var COLORS = { main: '#d9483b', second: '#2f3d6b', skin: '#f1c9a5', hair: '#4a3426', muzzle: '#fff4e3', eye: '#17151f',
    outline: '#17151f', horn: '#efe6cf', glass: '#bfe6f5' }
  // A plan's own defaults, over DEFAULTS and COLORS: the quadruped is a pet
  // with short legs, a big head and big eyes; the flyer a soft bird; the
  // machines toys in two bright colors.
  var PLAN_DEFAULTS = {
    quadruped: { head: 0.28, leg: 0.3, eyes: 0.26, colors: { main: '#e9a35f', second: '#a8643a' } },
    flyer: { head: 0.18, eyes: 0.24, colors: { main: '#6aaee6', muzzle: '#f4b347' } },
    bug: { leg: 0.6, eyes: 0.26, colors: { main: '#e5534b', second: '#3a3540' } },
    serpent: { height: 0.6, head: 0.3, eyes: 0.26, colors: { main: '#7fcf9a', second: '#f4e27a' } },
    fish: { height: 0.6, eyes: 0.24, colors: { main: '#ff9a62', second: '#ffd166' } },
    ghost: { height: 1.2, eyes: 0.24, colors: { main: '#f4f1ff' } },
    vehicle: { height: 1.1, colors: { main: '#e5534b', second: '#f4c542' } },
    train: { height: 1.5, colors: { main: '#3f8fd8', second: '#e5534b' } },
    plane: { height: 1.4, colors: { main: '#f4c542', second: '#3f8fd8' } },
    helicopter: { height: 1.6, colors: { main: '#4fb3a9', second: '#f4c542' } },
    boat: { height: 1.4, colors: { main: '#e05a4f', second: '#f6f1e7' } },
    rocket: { height: 2.4, colors: { main: '#f6f1e7', second: '#e5534b' } },
    balloon: { height: 3.2, colors: { main: '#ef6b5b', second: '#fff1d6' } },
  }
  var TIRE = '#35323d', TRIM = '#f2efe8', PROP = '#4a4650'
  var PLAN_EXTRAS = { quadruped: ['ears', 'tail'], bug: ['spots', 'antennae'] }
  var geos = {}, mats = {}, gradient = null, made = 0

  function shape(kind, a, b, c) {
    var key = kind + ':' + a.toFixed(4) + ':' + (b || 0).toFixed(4) + ':' + (c || 0).toFixed(4)
    if (geos[key]) return geos[key]
    var g = kind === 'ball' ? new THREE.SphereGeometry(a, 18, 14)
      : kind === 'cap' ? new THREE.CapsuleGeometry(a, b, 4, 12)
      : kind === 'box' ? new THREE.BoxGeometry(a, b, c)
      : kind === 'cone' ? new THREE.ConeGeometry(a, b, 12)
      : kind === 'cyl' ? new THREE.CylinderGeometry(a, a, b, 18)
      : kind === 'bowl' ? new THREE.SphereGeometry(a, 18, 8, 0, TAU, Math.PI / 2, Math.PI / 2)  // the lower half of a ball
      : kind === 'hoof' ? new THREE.CylinderGeometry(a * 0.8, a, b, 18)  // narrower on top
      : new THREE.PlaneGeometry(a, b, 1, 4)
    g.computeBoundingBox()
    return (geos[key] = g)
  }
  function material(color, shade, two) {
    var key = color + shade + (two ? '2' : '')
    if (mats[key]) return mats[key]
    var side = two ? THREE.DoubleSide : THREE.FrontSide
    if (shade === 'outline') return (mats[key] = new THREE.MeshBasicMaterial({ color: color, side: THREE.BackSide }))
    if (shade === 'flat') return (mats[key] = new THREE.MeshBasicMaterial({ color: color, side: side }))
    if (shade === 'smooth') return (mats[key] = new THREE.MeshStandardMaterial({ color: color, roughness: 0.8, side: side }))
    if (!gradient) {
      gradient = new THREE.DataTexture(new Uint8Array([90, 170, 255]), 3, 1, THREE.RedFormat)
      gradient.minFilter = gradient.magFilter = THREE.NearestFilter
      gradient.needsUpdate = true
    }
    return (mats[key] = new THREE.MeshToonMaterial({ color: color, gradientMap: gradient, side: side }))
  }

  // rig builds a figure. spec: plan (see plans below), height (ground to top
  // at most), build 0 slim .. 1 chunky, head (head radius as a share of
  // height), eyes (eye radius as a share of the head's), leg (quadruped or
  // bug hip to sole as a share of height), snout (a quadruped's face
  // length, in head radii), hoof (a quadruped on hooves), sideways (a bug
  // that steps sideways), colors { main, second, skin, hair, muzzle, eye,
  // outline, horn, glass }, extras (cape, hat, ears, floppy, horns, tail,
  // wings, mane, spots, antennae), shade
  // (toon, smooth, flat), outline, face, legs (a bug's count, 0 for a
  // hovering flyer), length (quadruped, serpent, vehicle, train, plane,
  // boat), shapes ({ part: 'box', 'ball', 'cyl' or 'cone' }). Put
  // rig.root in the scene,
  // set its position (the feet) and rotation.y (the controls skill's yaw:
  // forward is -sin yaw, -cos yaw), then call rig.pose(dt) every frame.
  function rig(spec) {
    var s = {}, k
    spec = spec || {}
    var own = PLAN_DEFAULTS[spec.plan || DEFAULTS.plan] || {}
    for (k in DEFAULTS) s[k] = DEFAULTS[k]
    for (k in own) s[k] = own[k]
    for (k in spec) if (spec[k] != null) s[k] = spec[k]
    s.colors = {}
    for (k in COLORS) s.colors[k] = COLORS[k]
    for (k in own.colors || {}) s.colors[k] = own.colors[k]
    for (k in spec.colors || {}) s.colors[k] = spec.colors[k]
    var H = s.height, b = s.build, C = s.colors, extras = s.extras || PLAN_EXTRAS[s.plan] || []
    var root = new THREE.Group(), turned = new THREE.Group()
    turned.rotation.y = Math.PI  // built facing +z, so yaw 0 faces -z
    root.add(turned)
    var body = pivot(turned), chest = pivot(body)
    var R = { root: root, joints: { body: body, chest: chest }, legs: [], arms: [], wings: [],
      tail: [], wheels: [], eyes: [], parts: {}, base: 0, travel: 0, spin: [], spun: 0, dt: 0, fly: 0 }, legDesc = []

    function pivot(parent, x, y, z) { var g = new THREE.Group(); g.position.set(x || 0, y || 0, z || 0); parent.add(g); return g }
    // part makes one named mesh; r.parts[name] lists every mesh of that name.
    function part(name, parent, kind, a, b2, c, color, x, y, z, two) {
      var g = shape(kind, a, b2, c), mesh = new THREE.Mesh(g, material(color, s.shade, two))
      mesh.position.set(x || 0, y || 0, z || 0)
      parent.add(mesh)
      ;(R.parts[name] = R.parts[name] || []).push(mesh)
      if (s.outline && kind !== 'plane') {
        var size = g.boundingBox.getSize(new THREE.Vector3()), t = 2 * H * 0.016
        var line = new THREE.Mesh(g, material(C.outline, 'outline'))
        line.scale.set(1 + t / Math.max(size.x, 1e-3), 1 + t / Math.max(size.y, 1e-3), 1 + t / Math.max(size.z, 1e-3))
        mesh.add(line)
      }
      return mesh
    }
    // sized stretches a part and keeps its outline as thin as everywhere else.
    function sized(mesh, x, y, z) {
      mesh.scale.set(x, y, z)
      if (!mesh.geometry.boundingBox) mesh.geometry.computeBoundingBox()
      var size = mesh.geometry.boundingBox.getSize(new THREE.Vector3()), t = 2 * H * 0.016
      mesh.children.forEach(function (c) {
        if (c.material.side === THREE.BackSide) c.scale.set(1 + t / Math.max(size.x * x, 1e-3), 1 + t / Math.max(size.y * y, 1e-3), 1 + t / Math.max(size.z * z, 1e-3))
      })
      return mesh
    }
    function bone(name, parent, from, to, r, color) {  // a capsule from one point to another
      var dir = new THREE.Vector3(to[0] - from[0], to[1] - from[1], to[2] - from[2]), len = dir.length()
      var mesh = part(name, parent, 'cap', r, Math.max(0.001, len), 0, color,
        (from[0] + to[0]) / 2, (from[1] + to[1]) / 2, (from[2] + to[2]) / 2)
      mesh.quaternion.setFromUnitVectors(new THREE.Vector3(0, 1, 0), dir.normalize())
      return mesh
    }
    function leg(x, z, L, r, o) {
      var hip = pivot(body, x, 0, z), sp = pivot(hip), thigh = pivot(sp), l = L / 2, stifle = null
      if (o.hind) {
        // A hind leg: a wide haunch forward and down to the stifle (the
        // knee, pointing forward), then a calf slanting back to the hinge,
        // which is the hock and points back.
        var st = [0, -0.25 * L, 0.18 * L]
        stifle = pivot(thigh, st[0], st[1], st[2])
        bone('thigh', thigh, [0, 0, 0], st, r * o.thick, o.color)
        bone('calf', thigh, st, [0, -l, 0], r * 0.95, o.color)
      } else part('thigh', thigh, 'cap', r * (o.thick || 1), l, 0, o.color, 0, -l / 2, 0)  // o.thick widens the top
      var knee = pivot(thigh, 0, -l, 0)
      part('shin', knee, 'cap', r * (o.hoof ? 0.7 : 0.9), Math.max(0.001, l - 1.8 * r), 0, o.color, 0, -l / 2, 0)
      // The ankle stays level and one radius above the ground; the sole is
      // straight under it.
      var ankle = pivot(knee, 0, -l, 0)
      if (o.foot) part('foot', ankle, 'box', r * 2.2, r * 1.6, r * 3.4, o.foot, 0, -r * 0.2, r * 0.8)
      else if (o.hoof) part('foot', ankle, 'hoof', r * 1.05, r * 0.9, 0, o.hoof, 0, -r * 0.55, r * 0.05)  // flat-bottomed, sole on the ground
      else if (o.paw) sized(part('foot', ankle, 'ball', r * 1.3, 0, 0, o.color, 0, -r * 0.025, r * 0.3), 1, 0.75, 1.15)  // a round paw, sole on the ground
      else part('foot', ankle, 'ball', r, 0, 0, o.color, 0, 0, 0)
      R.legs.push({ hip: hip, splay: sp, thigh: thigh, stifle: stifle, knee: knee, ankle: ankle, sole: pivot(ankle, 0, -r, 0), side: o.side })
      legDesc.push({ L: L, phase: o.phase || 0, bend: o.bend || 1, splay: o.splay || 0, rest: o.rest, across: o.across })
    }
    function arm(x, y, len, r, side) {
      var sh = pivot(chest, x, y, 0), l = len / 2
      part('upperArm', sh, 'cap', r, l, 0, C.main, 0, -l / 2, 0)
      var el = pivot(sh, 0, -l, 0)
      part('forearm', el, 'cap', r * 0.9, l, 0, C.main, 0, -l / 2, 0)
      var hand = pivot(el, 0, -l - r * 0.3, 0)
      part('hand', hand, 'ball', r * 1.45, 0, 0, C.skin, 0, 0, 0)
      R.arms.push({ shoulder: sh, elbow: el, hand: hand, side: side })
    }
    function head(parent, x, y, z, hr, center, color, wide) {
      var hd = pivot(parent, x, y, z)
      R.joints.head = hd; R.headR = hr; R.headC = center
      if (color) part('head', hd, 'ball', hr, 0, 0, color, center[0], center[1], center[2])
      // White backs, so eyes read on any color. s.eyes is the eye radius as
      // a share of the head's; bigger eyes sit wider. wide (0..1) moves them
      // round to the sides and turns them out, for a horse or a fish. They
      // stay on the surface. A glint, up and to the same side on both, makes
      // them look wet and alive.
      var es = hr * s.eyes, w = wide || 0
      if (s.face !== false) [-1, 1].forEach(function (side) {
        var e = new THREE.Mesh(shape('ball', es), material('#ffffff', 'flat'))
        var ex = hr * (0.17 + 0.25 * w) + es, ez = Math.sqrt(Math.max(0.05 * hr * hr, 0.95 * hr * hr - ex * ex - 0.0144 * hr * hr))
        e.position.set(center[0] + side * ex, center[1] + hr * 0.12, center[2] + ez)
        e.rotation.y = side * Math.atan2(ex, ez) * w
        e.scale.set(1, 1.3, 0.55)
        var pupil = new THREE.Mesh(shape('ball', es * 0.63), material(C.eye, 'flat'))
        pupil.position.set(0, -es * 0.1, es * 0.63)
        var glint = new THREE.Mesh(shape('ball', es * 0.2), material('#ffffff', 'flat'))
        glint.position.set(es * 0.22, es * 0.25, es * 0.5)
        pupil.add(glint)
        e.add(pupil)
        hd.add(e); R.eyes.push(e)
      })
      return hd
    }
    function wheel(x, z, r, w) {  // a tire with a hub and a bar that shows it turning
      var p = pivot(body, x, 0, z), tire = part('wheel', p, 'cyl', r, w, 0, TIRE, 0, 0, 0)
      tire.rotation.z = Math.PI / 2
      part('hub', tire, 'cyl', r * 0.55, w * 1.06, 0, TRIM, 0, 0, 0)
      part('hub', tire, 'box', r * 0.95, w * 1.1, r * 0.2, C.second, 0, 0, 0)
      R.wheels.push({ pivot: p, r: r })
    }
    // wings: a flat oval each side; lobes adds that many round scallops
    // along the trailing edge, for a dragon or a bat.
    function wings(parent, x, y, z, span, chord, color, lobes) {
      [-1, 1].forEach(function (side) {
        var p = pivot(parent, side * x, y, z)
        p.rotation.order = 'YXZ'
        part('wing', p, 'ball', span / 2, 0, 0, color, side * span / 2, 0, 0).scale.set(1, 0.1, chord / span)
        for (var li = 0; li < (lobes || 0); li++) {
          var lx = span * (li + 0.7) / (lobes + 0.6)
          sized(part('wing', p, 'ball', chord * 0.34, 0, 0, color, side * lx, 0, -chord * 0.32), 1, 0.25, 1)
        }
        R.wings.push({ pivot: p, side: side })
      })
    }

    var plan = s.plan
    if (plan === 'biped') {
      var hr = H * s.head, L = H * 0.36, lr = H * (0.04 + 0.03 * b), tw = H * (0.2 + 0.1 * b)
      var th = Math.max(H * 0.15, H - 0.97 * L - lr - 2 * hr - 0.02 * H), ar = lr * 0.85
      R.base = 0.97 * L + lr
      ;[1, -1].forEach(function (side) { leg(side * tw * 0.27, 0, L, lr, { side: side, phase: side > 0 ? 0 : 0.5, color: C.second, foot: C.main }) })
      part('torso', chest, 'cap', tw / 2, Math.max(0.001, th - tw), 0, C.main, 0, th / 2, 0).scale.z = 0.72
      var bhd = head(chest, 0, th + 0.02 * H, 0, hr, [0, hr, 0], C.skin)
      // Hair is a cap over the back and top of the head: the hairline is
      // above the eyes and the sides end above the ears.
      if (C.hair) part('hair', bhd, 'ball', hr * 1.04, 0, 0, C.hair, 0, hr * 1.1, -hr * 0.15)
      ;[1, -1].forEach(function (side) { arm(side * (tw / 2 + ar * 0.6), th - ar * 1.2, H * 0.25, ar, side) })
      R.back = { parent: chest, at: [0, th - ar, -tw * 0.36], w: tw * 1.05, len: H * 0.48 }
      R.tailAt = { parent: body, at: [0, 0, -tw * 0.3], len: H * 0.4, r: lr * 0.8 }
    } else if (plan === 'quadruped') {
      // leg is hip to sole as a share of height; longer legs get a longer body.
      var qL = H * s.leg, qr = H * (0.045 + 0.03 * b), rb = H * (0.15 + 0.06 * b), len = s.length || H * (0.5 + s.leg)
      var qh = H * s.head * 1.05, by = rb * 0.55, sn = s.snout || 0
      R.base = 0.975 * qL + qr
      // As on a real animal seen from the side: the front leg's elbow points
      // back; the hind leg has a wide haunch, a knee (stifle) pointing
      // forward and a hock pointing back. The legs stand at the body's
      // corners on round paws, or on hooves with slimmer lower legs.
      ;[[1, 1, 0], [-1, 1, 0.5], [1, -1, 0.5], [-1, -1, 0]].forEach(function (q) {
        leg(q[0] * rb * 0.68, q[1] * len * 0.34, qL, qr, { side: q[0], phase: q[2], bend: -1, rest: 0.975, hind: q[1] < 0,
          thick: q[1] < 0 ? 1.4 : 1.15, paw: true, hoof: s.hoof && C.second, color: C.main })
      })
      part('torso', chest, 'cap', rb, Math.max(0.001, len - 2 * rb), 0, C.main, 0, by, 0).rotation.x = Math.PI / 2
      // The head tops out at height, but never rises more than a short neck
      // above the back: short legs with a small head make a shorter figure,
      // not a giraffe. Longer legs allow a longer, more upright neck.
      var hy = Math.min(H - R.base - 1.3 * qh, by + rb + 0.2 * qh + Math.max(0, s.leg - 0.3) * H * 2), hz = len / 2 + qh * 0.3
      bone('neck', chest, [0, by, len / 2 - rb * 0.6], [0, hy, hz], rb * 0.5, C.main)
      var hc0 = [0, qh * 0.3, qh * 0.35], qhd = head(chest, 0, hy, hz, qh, hc0, C.main, Math.min(1, sn))
      // snout is the face's length in head radii: under 0.8 a dog's muzzle
      // with a pale pad and a dark round nose; from 0.8 a horse's long face
      // with a soft pale nose and two nostrils.
      var tip = [0, hc0[1] - qh * (0.2 + 0.25 * sn), hc0[2] + qh * (0.25 + sn)]
      if (sn >= 0.8) {
        bone('snout', qhd, [0, hc0[1] - qh * 0.1, hc0[2] + qh * 0.2], tip, qh * 0.55, C.main)
        sized(part('nose', qhd, 'ball', qh * 0.6, 0, 0, C.muzzle, 0, tip[1], tip[2] + qh * 0.12), 1, 0.85, 0.9)
        ;[-1, 1].forEach(function (side) { part('nose', qhd, 'ball', qh * 0.1, 0, 0, C.eye, side * qh * 0.24, tip[1] + qh * 0.08, tip[2] + qh * 0.62) })
      } else if (sn > 0) {
        bone('snout', qhd, [0, hc0[1] - qh * 0.1, hc0[2] + qh * 0.2], tip, qh * 0.5, C.main)
        sized(part('snout', qhd, 'ball', qh * 0.48, 0, 0, C.muzzle, 0, tip[1], tip[2]), 1.1, 0.8, 0.9)
        part('nose', qhd, 'ball', qh * 0.15, 0, 0, C.eye, 0, tip[1] + qh * 0.28, tip[2] + qh * 0.36)
      } else {
        // A small, low muzzle clears the eyes; the nose is a dark dot on its top.
        part('snout', qhd, 'ball', qh * 0.4, 0, 0, C.muzzle, 0, -qh * 0.05, qh * 1.05).scale.set(1.15, 0.85, 1)
        part('nose', qhd, 'ball', qh * 0.11, 0, 0, C.eye, 0, qh * 0.12, qh * 1.43)
      }
      // A mane is a flat crest from the withers up to the back of the head.
      if (extras.indexOf('mane') >= 0) {
        sized(bone('mane', chest, [0, by + rb * 0.85, len / 2 - rb * 1.1], [0, hy + qh * 1.05, hz + qh * 0.15], rb * 0.3, C.second), 0.45, 1, 1)
      }
      R.back = { parent: chest, at: [0, by + rb, len * 0.2], w: rb * 1.6, len: len * 0.45 }
      // A hooved animal's tail hangs from the top of the rump.
      R.tailHang = !!s.hoof
      R.tailAt = s.hoof ? { parent: chest, at: [0, by + rb * 0.75, -len / 2 + rb * 0.15], len: len * 0.5, r: rb * 0.3 }
        : { parent: chest, at: [0, by + rb * 0.3, -len / 2], len: len * 0.55, r: rb * 0.38 }
      R.shoulders = [rb * 0.8, by + rb * 0.6, len * 0.22]
    } else if (plan === 'bug') {
      // leg is the leg length as a share of height: short legs (0.6, a
      // ladybug) get a bigger shell and face, long ones (1.05) a spider's.
      // sideways steps across, like a crab.
      var lk = clamp((1.05 - s.leg) / 0.45, 0, 1), n = Math.max(2, Math.round((s.legs || 6) / 2)), bL = H * s.leg
      var br = H * (0.035 + 0.015 * lk), brb = H * (0.36 + 0.2 * lk), bh = H * (0.2 + 0.1 * lk)
      R.base = 0.7 * bL * Math.cos(0.95) + br
      for (var i = 0; i < n; i++) [1, -1].forEach(function (side) {
        leg(side * brb * 0.55, brb * 1.1 * (0.6 - 1.2 * i / (n - 1)), bL, br,
          { side: side, phase: ((i + (side > 0 ? 0 : 1)) % 2) * 0.5, splay: 0.95, rest: 0.7, color: C.second, across: s.sideways ? side : 0 })
      })
      part('torso', chest, 'ball', brb, 0, 0, C.main, 0, brb * 0.35, 0).scale.set(1, 0.75, 1.35)
      var bhd = head(chest, 0, brb * 0.4, brb * 1.3, bh, [0, 0, bh * 0.5], C.second)
      if (extras.indexOf('spots') >= 0) [[0.45, 0.25], [-0.45, 0.25], [0.42, -0.45], [-0.42, -0.45], [0, -0.85]].forEach(function (p) {
        var sy = brb * (0.35 + 0.75 * Math.sqrt(Math.max(0, 1 - p[0] * p[0] - p[1] * p[1] / 1.82)))
        sized(part('spot', chest, 'ball', brb * 0.16, 0, 0, C.second, p[0] * brb, sy, p[1] * brb), 1, 0.45, 1)
      })
      if (extras.indexOf('antennae') >= 0) [-1, 1].forEach(function (side) {
        var top = [side * bh * 0.55, bh * 1.55, bh * 0.85]
        bone('antenna', bhd, [side * bh * 0.3, bh * 0.75, bh * 0.5], top, bh * 0.05, C.second)
        part('antenna', bhd, 'ball', bh * 0.13, 0, 0, C.second, top[0], top[1], top[2])
      })
      R.back = { parent: chest, at: [0, brb, 0], w: brb * 1.4, len: brb * 1.5 }
      R.tailAt = { parent: chest, at: [0, brb * 0.35, -brb * 1.3], len: H * 0.5, r: br * 1.4 }
    } else if (plan === 'flyer') {
      var fr = H * 0.24, fh = H * s.head * 1.1
      if (s.legs === 0) { R.base = H * 0.32; R.hover = true } else {
        var fL = H * 0.24, flr = H * 0.03
        R.base = 0.9 * fL + flr
        ;[1, -1].forEach(function (side) { leg(side * fr * 0.4, 0, fL, flr, { side: side, phase: side > 0 ? 0 : 0.5, rest: 0.9, color: C.muzzle, foot: C.muzzle }) })
      }
      part('torso', chest, 'ball', fr, 0, 0, C.main, 0, fr * 0.9, 0).scale.z = 1.15
      var fhd = head(chest, 0, fr * 1.55, fr * 0.45, fh, [0, fh * 0.5, 0], C.main)
      part('beak', fhd, 'cone', fh * 0.24, fh * 0.5, 0, C.muzzle, 0, fh * 0.3, fh * 1.1).rotation.x = Math.PI / 2
      wings(chest, fr * 0.85, fr * 1.1, 0, H * 0.8, H * 0.3, C.main)
      R.back = { parent: chest, at: [0, fr * 1.6, -fr * 0.8], w: fr * 1.4, len: H * 0.4 }
      R.tailAt = { parent: chest, at: [0, fr * 0.8, -fr * 1.05], len: H * 0.35, r: fr * 0.2 }
    } else if (plan === 'blob') {
      var or = H / 2
      R.blob = part('torso', chest, 'ball', or, 0, 0, C.main, 0, or, 0)
      head(chest, 0, or, 0, or, [0, 0, 0])
      R.back = { parent: chest, at: [0, or * 1.6, -or * 0.6], w: or, len: or }
      R.tailAt = { parent: chest, at: [0, or * 0.4, -or * 0.95], len: or, r: or * 0.15 }
    } else if (plan === 'serpent') {
      // A legless body of balls in two colors behind a raised head. The body
      // swings in a wave that travels back exactly as fast as the body moves,
      // so every part follows the same track and nothing slides sideways.
      // Overlapping balls, as many as the length needs, tapering to the tip;
      // neighbours stay overlapped at the widest swing, so it reads as one
      // body.
      var sr = H * 0.18, sn2 = Math.max(10, Math.round((s.length || H * 1.8) / (sr * 0.75))), sgap = (s.length || H * 1.8) / sn2
      var shr = H * s.head, segs = [], wave = 0, kw = 4.2 / H
      for (var si = 0; si < sn2; si++) {
        var ri = sr * (1 - 0.6 * si / sn2), sg = pivot(chest, 0, ri + Math.max(0, 2 - si) * H * 0.12, -(si + 0.5) * sgap)
        part('torso', sg, 'ball', ri, 0, 0, si % 3 === 1 ? C.second : C.main, 0, 0, 0)
        segs.push({ pivot: sg, ramp: Math.min(1, si / 3) })
      }
      head(chest, 0, H - shr, shr * 0.2, shr, [0, 0, 0], C.main)
      R.move = function (m, dt) {
        var go = Math.min(1, Math.abs(m.speed) / H), amp = H * (0.04 + 0.1 * go)
        wave += dt * (kw * m.speed + 1.2 * (1 - go))
        chest.scale.set(1, 1, 1)
        segs.forEach(function (g, i) { g.pivot.position.x = amp * g.ramp * Math.sin(wave - kw * sgap * i) })
      }
    } else if (plan === 'fish') {
      // A round fish taller than wide: a tail fin that beats faster the
      // faster it swims, a dorsal fin, two side fins and a small smile. The
      // root is under the belly.
      var fb = H * 0.4, ftail = pivot(chest, 0, 0, -fb * 1.3), sideFins = [], swim = 0
      R.base = H * 0.41; R.fish = true
      sized(part('torso', chest, 'ball', fb, 0, 0, C.main, 0, 0, 0), 0.75, 1, 1.45)
      sized(part('fin', ftail, 'cone', H * 0.26, H * 0.32, 0, C.second, 0, 0, -H * 0.13), 0.22, 1, 1).rotation.x = Math.PI / 2
      sized(part('fin', chest, 'cone', H * 0.14, H * 0.26, 0, C.second, 0, fb * 0.9, -fb * 0.15), 0.22, 1, 1).rotation.x = -0.5
      ;[-1, 1].forEach(function (side) {
        var p = pivot(chest, side * fb * 0.68, -fb * 0.25, fb * 0.25)
        sized(part('fin', p, 'ball', H * 0.1, 0, 0, C.second, side * H * 0.05, 0, -H * 0.03), 0.7, 0.25, 1)
        sideFins.push({ pivot: p, side: side })
      })
      head(chest, 0, 0, 0, fb, [0, fb * 0.12, fb * 0.5], null, 0.7)
      // The body is narrower than a ball: set each eye on its surface, high
      // and forward, turned the way the surface faces.
      R.eyes.forEach(function (e) {
        var side = e.position.x < 0 ? -1 : 1
        e.position.set(side * fb * 0.475, fb * 0.15, fb * 1.1)
        e.rotation.y = side * 1.0
      })
      sized(part('mouth', chest, 'ball', H * 0.045, 0, 0, C.eye, 0, -fb * 0.15, fb * 1.42), 1.7, 0.45, 0.5)
      R.joints.tail = ftail
      R.move = function (m, dt) {
        var go = Math.min(1, Math.abs(m.speed) / H)
        swim += dt * (4 + 7 * go)
        ftail.rotation.set(0, (0.3 + 0.25 * go) * Math.sin(swim), 0)
        chest.scale.set(1, 1, 1)
        chest.rotation.set(m.lean, -0.08 * Math.sin(swim) * (0.5 + go), m.roll)
        sideFins.forEach(function (f) { f.pivot.rotation.set(0, 0, f.side * (0.2 + 0.3 * Math.sin(swim * 0.7))) })
        body.position.y += H * 0.03 * Math.sin(m.t * 1.6) * m.air
      }
    } else if (plan === 'ghost') {
      // A floating sheet: a round top, a short skirt with a wavy hem of balls
      // that ripples, two nub hands, blush, no feet. It bobs and leans into
      // its drift.
      var gr = H * 0.34, hems = [], nubs = []
      R.base = H * 0.1
      part('torso', chest, 'cyl', gr, H * 0.3, 0, C.main, 0, H * 0.41, 0)
      var ghd = head(chest, 0, H * 0.56, 0, gr, [0, 0, 0], C.main)
      ;[-1, 1].forEach(function (side) {
        sized(part('cheek', ghd, 'ball', H * 0.05, 0, 0, '#ffb3c1', side * gr * 0.5, -gr * 0.2, gr * 0.83), 1, 0.6, 0.35)
        nubs.push(part('hand', chest, 'ball', H * 0.08, 0, 0, C.main, side * gr * 1.02, H * 0.4, H * 0.05))
      })
      for (var gi = 0; gi < 7; gi++) hems.push(part('skirt', chest, 'ball', H * 0.1, 0, 0, C.main, Math.sin(gi / 7 * TAU) * gr * 0.78, H * 0.26, Math.cos(gi / 7 * TAU) * gr * 0.78))
      R.move = function (m) {
        body.position.y += H * 0.05 * Math.sin(m.t * 1.8)
        chest.scale.set(1, 1, 1)
        chest.rotation.set(clamp(0.12 * m.speed / H, -0.35, 0.35), 0, m.roll)
        hems.forEach(function (h, i) { h.position.y = H * (0.26 + 0.035 * Math.sin(m.t * 3 - i * 1.8)) })
        nubs.forEach(function (h, i) { h.position.y = H * (0.4 + 0.03 * Math.sin(m.t * 2.2 + i * 2)) })
      }
    } else if (plan === 'vehicle') {
      // A toy car: a rounded body, a glass cabin under a rounded roof, big
      // wheels with hubs, head and tail lights. The cabin is the head joint
      // and turns with aim.
      var vl = s.length || H * 2, vw = H * 0.96, wr = H * 0.25, cr = H * 0.21, cg = H * 0.17, gl = vl * 0.5
      R.base = wr; R.vehicle = true
      if (s.face == null) s.face = false
      sized(part('torso', chest, 'cap', cr, Math.max(0.001, vl - 2 * cr), 0, C.main, 0, H * 0.1, 0), vw / 2 / cr, 1, 1).rotation.x = Math.PI / 2
      var cab = head(chest, 0, H * 0.45, -vl * 0.06, cg, [0, 0, 0])
      sized(part('cabin', cab, 'cap', cg, Math.max(0.001, gl - 2 * cg), 0, C.glass, 0, 0, 0), vw * 0.42 / cg, 1, 1).rotation.x = Math.PI / 2
      sized(part('roof', cab, 'cap', cg, Math.max(0.001, gl - 2 * cg), 0, C.main, 0, cg, 0), vw * 0.45 / cg, 1.06, 0.53).rotation.x = Math.PI / 2
      ;[1, -1].forEach(function (side) {
        // The tires stand just outside the body, so they never cut into it.
        wheel(side * (vw / 2 + H * 0.12), vl * 0.3, wr, H * 0.2)
        wheel(side * (vw / 2 + H * 0.12), -vl * 0.3, wr, H * 0.2)
        // An axle runs through the body's underside from hub to hub, so the
        // wheels are held on even when the body pitches.
        part('axle', body, 'cyl', H * 0.035, vw + H * 0.06, 0, PROP, 0, 0, side * vl * 0.3).rotation.z = Math.PI / 2
        part('light', chest, 'ball', H * 0.07, 0, 0, '#fff3b0', side * vw * 0.3, H * 0.13, vl / 2 - cr * 0.25)
        part('light', chest, 'ball', H * 0.055, 0, 0, '#ff6b5b', side * vw * 0.3, H * 0.13, -vl / 2 + cr * 0.25)
      })
    } else if (plan === 'train') {
      // A toy steam engine: a round boiler with a dark smokebox door and a
      // lamp, a chimney with a flared top, a cab with a window band under a
      // barrel roof, a cowcatcher and six wheels. It chugs as it rolls.
      var tl = s.length || H * 2, tw2 = H * 0.75, twr = H * 0.17
      R.base = twr; R.vehicle = true
      part('torso', chest, 'box', tw2, H * 0.1, tl, C.second, 0, H * 0.12, 0)
      part('boiler', chest, 'cyl', H * 0.24, tl * 0.6, 0, C.main, 0, H * 0.4, tl * 0.18).rotation.x = Math.PI / 2
      part('boiler', chest, 'cyl', H * 0.25, H * 0.06, 0, PROP, 0, H * 0.4, tl * 0.48).rotation.x = Math.PI / 2
      part('light', chest, 'ball', H * 0.07, 0, 0, '#fff3b0', 0, H * 0.62, tl * 0.47)
      part('chimney', chest, 'cyl', H * 0.08, H * 0.18, 0, PROP, 0, H * 0.68, tl * 0.36)
      part('chimney', chest, 'cone', H * 0.14, H * 0.1, 0, PROP, 0, H * 0.78, tl * 0.36).rotation.x = Math.PI
      part('cabin', chest, 'box', tw2 * 0.95, H * 0.42, tl * 0.36, C.main, 0, H * 0.38, -tl * 0.3)
      part('cabin', chest, 'box', tw2 * 0.97, H * 0.15, tl * 0.38, C.glass, 0, H * 0.48, -tl * 0.3)
      sized(part('roof', chest, 'cap', H * 0.1, Math.max(0.001, tw2 * 1.05 - H * 0.2), 0, C.second, 0, H * 0.62, -tl * 0.3), 0.6, 1, tl * 0.21 / (H * 0.1)).rotation.z = Math.PI / 2
      sized(part('nose', chest, 'cone', H * 0.3, H * 0.22, 0, C.second, 0, H * 0.04, tl / 2 + H * 0.06), 1, 1, 0.5).rotation.x = Math.PI / 2
      ;[1, -1].forEach(function (side) { [0.3, 0, -0.3].forEach(function (zf) { wheel(side * tw2 * 0.45, zf * tl, twr, H * 0.12) }) })
      R.move = function () { body.position.y += H * 0.006 * Math.abs(Math.sin(R.travel * 3 / H)) }
    } else if (plan === 'plane') {
      // A chubby toy plane: a round fuselage, a glass bubble cockpit, round
      // wings and tail, a propeller that spins faster as it flies, wheels on
      // struts. In the air it bobs, banks into turns and lifts its nose to
      // climb.
      var pl = s.length || H * 2.2, gw = H * 0.12
      R.base = gw; R.vehicle = true
      part('torso', chest, 'cap', H * 0.24, Math.max(0.001, pl - H * 0.48), 0, C.main, 0, H * 0.32, 0).rotation.x = Math.PI / 2
      sized(part('cabin', chest, 'ball', H * 0.17, 0, 0, C.glass, 0, H * 0.5, pl * 0.06), 1, 0.8, 1.4)
      sized(part('wing', chest, 'ball', 1, 0, 0, C.second, 0, H * 0.24, pl * 0.08), H * 1.3, H * 0.05, H * 0.28)
      sized(part('wing', chest, 'ball', 1, 0, 0, C.second, 0, H * 0.36, -pl / 2 + H * 0.2), H * 0.5, H * 0.04, H * 0.15)
      sized(part('wing', chest, 'ball', 1, 0, 0, C.second, 0, H * 0.58, -pl / 2 + H * 0.2), H * 0.04, H * 0.3, H * 0.2)
      part('nose', chest, 'cone', H * 0.09, H * 0.16, 0, TRIM, 0, H * 0.32, pl / 2 + H * 0.06).rotation.x = Math.PI / 2
      var prop = pivot(chest, 0, H * 0.32, pl / 2 + H * 0.03)
      part('propeller', prop, 'box', H * 0.82, H * 0.08, H * 0.03, PROP, 0, 0, 0)  // clears the ground as it turns
      R.spin.push({ obj: prop, axis: 'z', rate: 30 })
      ;[1, -1].forEach(function (side) {
        wheel(side * H * 0.3, pl * 0.15, gw, H * 0.1)
        bone('strut', chest, [side * H * 0.1, H * 0.16, pl * 0.15], [side * H * 0.26, 0, pl * 0.15], H * 0.025, PROP)
      })
      part('wheel', chest, 'ball', H * 0.1, 0, 0, TIRE, 0, -H * 0.02, -pl / 2 + H * 0.3)
      R.move = function (m) {
        // R.fly is 0 on the ground and small just above it, so the plane is
        // level when it lands, taxis and brakes, and the propeller clears.
        chest.rotation.set(-clamp(Math.atan2(m.vy, Math.max(H, Math.abs(m.speed))), -0.5, 0.5) * R.fly, 0, 1.5 * m.roll * R.fly)
        body.position.y += H * 0.04 * Math.sin(m.t * 1.6) * R.fly
      }
    } else if (plan === 'helicopter') {
      // A round toy helicopter: an egg body with a big glass front, a tail
      // boom with a fin, a main rotor and a tail rotor that always turn, and
      // skids. In the air it bobs, tips its nose into its travel and banks.
      var sk = H * 0.035, hb = H * 0.34
      R.base = sk; R.vehicle = true
      sized(part('torso', chest, 'ball', hb, 0, 0, C.main, 0, H * 0.42, 0), 1, 0.9, 1.2)
      sized(part('cabin', chest, 'ball', hb * 0.8, 0, 0, C.glass, 0, H * 0.47, hb * 0.7), 0.95, 0.8, 0.8)
      bone('boom', chest, [0, H * 0.48, -hb * 0.8], [0, H * 0.6, -H * 1.15], H * 0.07, C.main)
      sized(part('wing', chest, 'ball', 1, 0, 0, C.second, 0, H * 0.7, -H * 1.15), H * 0.03, H * 0.16, H * 0.12)
      part('mast', chest, 'cyl', H * 0.05, H * 0.14, 0, PROP, 0, H * 0.79, 0)
      var tr = pivot(chest, H * 0.08, H * 0.62, -H * 1.12), mr = pivot(chest, 0, H * 0.945, 0)
      part('rotor', tr, 'box', H * 0.02, H * 0.36, H * 0.05, PROP, 0, 0, 0)
      part('rotor', tr, 'box', H * 0.02, H * 0.05, H * 0.36, PROP, 0, 0, 0)
      part('rotor', mr, 'box', H * 2.3, H * 0.03, H * 0.11, PROP, 0, 0, 0)
      part('rotor', mr, 'box', H * 0.11, H * 0.03, H * 2.3, PROP, 0, 0, 0)
      part('rotor', mr, 'ball', H * 0.04, 0, 0, C.second, 0, 0, 0)
      R.spin.push({ obj: mr, axis: 'y', rate: 14 }, { obj: tr, axis: 'x', rate: 30 })
      ;[1, -1].forEach(function (side) {
        part('skid', chest, 'cap', sk, H * 0.9, 0, PROP, side * H * 0.3, 0, 0).rotation.x = Math.PI / 2
        ;[1, -1].forEach(function (zf) { bone('skid', chest, [side * H * 0.3, 0, zf * H * 0.22], [side * H * 0.18, H * 0.2, zf * H * 0.18], H * 0.025, PROP) })
      })
      R.move = function (m) {
        chest.rotation.set(clamp(0.1 * m.speed / H, -0.3, 0.3) * R.fly, 0, 1.2 * m.roll * R.fly)
        body.position.y += H * 0.03 * Math.sin(m.t * 2) * R.fly
      }
    } else if (plan === 'boat') {
      // A toy tugboat with its root at the waterline: a round hull below it
      // (r.draft deep), a white rim, a wooden deck, portholes, a rounded
      // cabin with a window band and a funnel. It bobs and rocks, lifts its
      // bow with speed and leans out of turns.
      var bl2 = s.length || H * 1.7, bw2 = H * 0.95, cb = H * 0.17
      R.base = 0; R.vehicle = true; R.draft = H * 0.26
      sized(part('torso', chest, 'bowl', 1, 0, 0, C.main, 0, H * 0.2, 0), bw2 / 2, H * 0.46, bl2 / 2)
      sized(part('deck', chest, 'cyl', 1, H * 0.06, 0, C.second, 0, H * 0.2, 0), bw2 * 0.52, 1, bl2 * 0.515)
      sized(part('deck', chest, 'cyl', 1, H * 0.02, 0, '#d9a066', 0, H * 0.24, 0), bw2 * 0.46, 1, bl2 * 0.46)
      ;[1, -1].forEach(function (side) {
        [0.15, -0.15].forEach(function (zf) { part('window', chest, 'cyl', H * 0.055, H * 0.02, 0, C.glass, side * bw2 * 0.455, H * 0.1, zf * bl2).rotation.z = Math.PI / 2 })
      })
      sized(part('cabin', chest, 'cap', cb, Math.max(0.001, bl2 * 0.34 - 2 * cb), 0, C.second, 0, H * 0.42, -bl2 * 0.04), bw2 * 0.32 / cb, 1, 1).rotation.x = Math.PI / 2
      sized(part('cabin', chest, 'cap', cb, Math.max(0.001, bl2 * 0.34 - 2 * cb), 0, C.glass, 0, H * 0.47, -bl2 * 0.04), bw2 * 0.33 / cb, 1.02, 0.42).rotation.x = Math.PI / 2
      sized(part('roof', chest, 'cap', cb, Math.max(0.001, bl2 * 0.38 - 2 * cb), 0, C.main, 0, H * 0.6, -bl2 * 0.04), bw2 * 0.37 / cb, 1, 0.3).rotation.x = Math.PI / 2
      part('chimney', chest, 'cyl', H * 0.12, H * 0.36, 0, C.main, 0, H * 0.8, -bl2 * 0.1)
      part('chimney', chest, 'cyl', H * 0.125, H * 0.06, 0, PROP, 0, H * 0.97, -bl2 * 0.1)
      R.move = function (m) {
        body.position.y += H * 0.025 * Math.sin(m.t * 1.3)
        chest.rotation.set(0.03 * Math.sin(m.t * 1.1 + 1) - clamp(0.04 * m.speed / H, -0.06, 0.12), 0, 0.06 * Math.sin(m.t * 0.9) - 0.5 * m.roll)
      }
    } else if (plan === 'rocket') {
      // A round toy rocket on three fins, a porthole at the front, a nose
      // cone, and a flame that lights when it leaves the ground. In the air
      // it bobs, wobbles and tips toward its travel.
      var rr = H * 0.2, flame = pivot(chest, 0, H * 0.08, 0)
      R.base = 0; R.vehicle = true
      part('torso', chest, 'cap', rr, H * 0.38, 0, C.main, 0, H * 0.47, 0)
      part('nose', chest, 'cone', rr * 0.97, H * 0.34, 0, C.second, 0, H * 0.83, 0)
      part('window', chest, 'cyl', H * 0.1, H * 0.04, 0, TRIM, 0, H * 0.55, rr * 0.93).rotation.x = Math.PI / 2
      part('window', chest, 'cyl', H * 0.075, H * 0.05, 0, C.glass, 0, H * 0.55, rr * 0.95).rotation.x = Math.PI / 2
      ;[0, 1, 2].forEach(function (i) {
        var a = Math.PI + i * TAU / 3
        sized(part('fin', chest, 'ball', 1, 0, 0, C.second, Math.sin(a) * rr * 1.1, H * 0.17, Math.cos(a) * rr * 1.1), H * 0.025, H * 0.17, H * 0.11).rotation.y = a
      })
      R.parts.flame = [['#ffb347', 0.12, 0.3], ['#fff3b0', 0.07, 0.2]].map(function (f) {
        var mesh = new THREE.Mesh(shape('cone', H * f[1], H * f[2]), material(f[0], 'flat'))
        mesh.rotation.x = Math.PI; mesh.position.y = -H * f[2] / 2; flame.add(mesh)
        return mesh
      })
      R.move = function (m) {
        var burn = Math.max(m.air, clamp(m.vy / H, 0, 1))
        flame.visible = burn > 0.05
        flame.scale.set(burn, burn * (0.85 + 0.25 * Math.sin(m.t * 31) * Math.sin(m.t * 17)), burn)
        chest.rotation.set(clamp(0.1 * m.speed / H, -0.3, 0.3) * R.fly, 0, (m.roll + 0.03 * Math.sin(m.t * 1.3)) * R.fly)
        body.position.y += H * 0.03 * Math.sin(m.t * 2) * R.fly
      }
    } else if (plan === 'balloon') {
      // A hot air balloon: a striped envelope, a skirt, ropes down to a
      // wicker basket, a burner flame. In the air it drifts, bobs and sways
      // slowly from the envelope.
      var er = H * 0.3, hang = pivot(chest, 0, H * 0.66, 0), burner = pivot(hang, 0, -H * 0.44, 0)
      R.base = 0; R.vehicle = true
      sized(part('torso', hang, 'ball', er, 0, 0, C.main, 0, 0, 0), 1, 1.13, 1)
      ;[0, 1, 2].forEach(function (i) { sized(part('stripe', hang, 'ball', er, 0, 0, C.second, 0, 0, 0), 0.32, 1.145, 1.015).rotation.y = i * Math.PI / 3 })
      part('skirt', hang, 'cone', er * 0.55, H * 0.12, 0, C.main, 0, -er * 1.1, 0).rotation.x = Math.PI
      part('basket', hang, 'cyl', H * 0.13, H * 0.15, 0, '#c98b4f', 0, -H * 0.585, 0)
      part('basket', hang, 'cyl', H * 0.14, H * 0.03, 0, '#8a5a33', 0, -H * 0.51, 0)
      ;[[1, 1], [1, -1], [-1, 1], [-1, -1]].forEach(function (c) {
        bone('rope', hang, [c[0] * H * 0.09, -H * 0.51, c[1] * H * 0.09], [c[0] * H * 0.12, -H * 0.31, c[1] * H * 0.12], H * 0.007, '#6b5a4a')
      })
      var fire = new THREE.Mesh(shape('cone', H * 0.04, H * 0.1), material('#ffb347', 'flat'))
      burner.add(fire); R.parts.flame = [fire]
      R.move = function (m) {
        hang.rotation.set((0.04 * Math.sin(m.t * 0.5 + 1) + clamp(0.03 * m.speed / H, -0.1, 0.1)) * R.fly, 0, (0.05 * Math.sin(m.t * 0.7) + 0.5 * m.roll) * R.fly)
        body.position.y += H * 0.015 * Math.sin(m.t * 0.9) * R.fly
        burner.visible = m.air > 0.05
        burner.scale.setScalar(0.8 + 0.3 * Math.sin(m.t * 23) * Math.sin(m.t * 13))
      }
    } else throw new Error('characterKit: no plan ' + plan)

    var hd = R.joints.head, hr2 = R.headR, hc = R.headC || [0, 0, 0]
    function has(name) { return extras.indexOf(name) >= 0 }
    if (hd && has('hat')) part('hat', hd, 'cone', hr2 * 0.85, hr2 * 1.3, 0, C.second, hc[0], hc[1] + hr2 * 1.35, hc[2])
    // Flat triangles; round cones read as horns. A long face gets tall,
    // narrow, upright ears set back.
    var ek = Math.min(1, s.snout || 0)
    if (hd && has('ears')) [-1, 1].forEach(function (side) {
      var ear = part('ears', hd, 'cone', hr2 * (0.36 - 0.14 * ek), hr2 * (0.75 + 0.2 * ek), 0, C.main,
        hc[0] + side * hr2 * (0.55 - 0.15 * ek), hc[1] + hr2 * (0.95 + 0.05 * ek), hc[2] - hr2 * 0.15 * ek)
      ear.rotation.z = -side * (0.4 - 0.25 * ek); ear.scale.z = 0.45 + 0.3 * ek
    })
    // floppy ears hang low at the sides of the head, a dog's.
    if (hd && has('floppy')) [-1, 1].forEach(function (side) {
      sized(part('ears', hd, 'ball', hr2 * 0.42, 0, 0, C.second, hc[0] + side * hr2 * 0.97, hc[1], hc[2] - hr2 * 0.3), 0.38, 1.35, 0.7)
        .rotation.z = side * 0.25
    })
    // Horns are short and stubby, not spikes, on the forehead in front of
    // any ears, leaning back.
    if (hd && has('horns')) [-1, 1].forEach(function (side) {
      var horn = part('horns', hd, 'cone', hr2 * 0.17, hr2 * 0.55, 0, C.horn, hc[0] + side * hr2 * 0.25, hc[1] + hr2 * 0.85, hc[2] + hr2 * 0.42)
      horn.rotation.set(-0.5, 0, -side * 0.3)
    })
    if (R.back && has('cape')) {
      var cp = pivot(R.back.parent, R.back.at[0], R.back.at[1], R.back.at[2])
      part('cape', cp, 'plane', R.back.w, R.back.len, 0, C.second, 0, -R.back.len / 2, 0, true)
      R.joints.cape = cp
    }
    // A quadruped's wings rise from its shoulders, broad with a scalloped
    // edge in second, a dragon's; others get a plain pair on the back.
    if (R.shoulders && has('wings')) wings(chest, R.shoulders[0], R.shoulders[1], R.shoulders[2], H * 0.7, H * 0.32, C.second, 3)
    else if (R.back && has('wings') && plan !== 'flyer') wings(R.back.parent, R.back.w * 0.3, R.back.at[1], R.back.at[2], H * 0.45, H * 0.18, C.main)
    if (R.tailAt && has('tail')) {
      var tp = R.tailAt.parent, seg = R.tailAt.len / 3, at = R.tailAt.at
      for (var j = 0; j < 3; j++) {
        var tj = pivot(tp, at[0], at[1], at[2])
        bone('tail', tj, [0, 0, 0], [0, seg * 0.3, -seg], R.tailAt.r * (1 - j * 0.15), has('mane') ? C.second : C.main)
        R.tail.push(tj); tp = tj; at = [0, seg * 0.3, -seg]
      }
      R.tailTip = pivot(tp, at[0], at[1], at[2])  // the end of the last segment
    }
    R.legs.forEach(function (l) { if (l.side > 0 && !R.joints.legL) R.joints.legL = l.thigh; if (l.side < 0 && !R.joints.legR) R.joints.legR = l.thigh })
    R.arms.forEach(function (a) {
      R.joints[a.side > 0 ? 'armL' : 'armR'] = a.shoulder
      R.joints[a.side > 0 ? 'handL' : 'handR'] = a.hand
    })
    R.wings.forEach(function (w) { R.joints[w.side > 0 ? 'wingL' : 'wingR'] = w.pivot })
    if (R.tail.length) R.joints.tail = R.tail[0]
    // shapes swaps a part's shape for another of the same size and place.
    for (var pn in s.shapes || {}) {
      var kind = s.shapes[pn]
      if (['box', 'ball', 'cyl', 'cone'].indexOf(kind) < 0) continue
      ;(R.parts[pn] || []).forEach(function (mesh) {
        var size = mesh.geometry.boundingBox.getSize(new THREE.Vector3())
        var g = kind === 'box' ? shape('box', 1, 1, 1) : shape(kind, 0.5, 1)
        mesh.geometry = g; mesh.scale.multiply(size)
        mesh.children.forEach(function (c) { if (c.material.side === THREE.BackSide) c.geometry = g })
      })
      // A box head's front is flat and further out: the eyes become dots on it.
      if (pn === 'head' && kind === 'box') R.eyes.forEach(function (e) { e.position.z = hc[2] + hr2 * 1.02; e.rotation.y = 0 })
    }

    var M = R.motion = motion({ legs: legDesc, arms: R.arms.length, H: H, seed: rng(JSON.stringify(spec) + ':' + made++)(),
      lean: plan === 'biped' || R.vehicle ? 1 : plan === 'blob' || plan === 'serpent' || s.sideways ? 0 : plan === 'quadruped' ? 0.15 : plan === 'ghost' ? 0.6 : 0.35,
      glance: !R.vehicle && !R.fish })
    var last = null, sm = { speed: 0, vy: 0, turn: 0 }

    // pose reads how far the root moved since the last call, so a remote
    // player eased toward its rows animates on its own. It counts as on the
    // ground when the root is at o.floor (default 0). o overrides: speed,
    // vy, turn, grounded (pass it when you know: a roof, a platform), floor,
    // aim { yaw, pitch } relative to the body.
    R.pose = function (dt, o) {
      o = o || {}
      var p = root.position, yaw = root.rotation.y
      if (!last) last = { x: p.x, y: p.y, z: p.z, yaw: yaw }
      var vx = 0, vy = 0, vz = 0, turn = 0
      if (dt > 0 && dt < 0.25) { vx = (p.x - last.x) / dt; vy = (p.y - last.y) / dt; vz = (p.z - last.z) / dt; turn = wrap(yaw - last.yaw) / dt }
      if (vx * vx + vy * vy + vz * vz > 1600 * H * H) { vx = vy = vz = turn = 0 }  // a teleport, not a step
      dt = clamp(dt || 0, 0, 0.1)
      last = { x: p.x, y: p.y, z: p.z, yaw: yaw }
      R.travel += -(vx * Math.sin(yaw) + vz * Math.cos(yaw)) * dt  // wheels roll the real distance
      var f = 1 - Math.exp(-14 * dt)
      // A sideways walker's speed is toward its left: the body's +x, which
      // is -cos yaw, sin yaw in the world.
      var go = s.sideways ? -vx * Math.cos(yaw) + vz * Math.sin(yaw) : -(vx * Math.sin(yaw) + vz * Math.cos(yaw))
      sm.speed += (go - sm.speed) * f
      sm.vy += (vy - sm.vy) * f; sm.turn += (turn - sm.turn) * f
      var grounded = o.grounded != null ? o.grounded : p.y <= (o.floor || 0) + H * 0.02
      M.update(dt, {
        speed: o.speed != null ? o.speed : sm.speed, vy: o.vy != null ? o.vy : sm.vy,
        turn: o.turn != null ? o.turn : sm.turn, aim: o.aim, grounded: grounded
      })
      // fly scales a machine's flight pose (pitch, bank, bob, sway): 0 on the
      // ground at once, and fading in over the first height above the floor,
      // so a plane coming in to land levels out before its propeller can
      // reach the ground.
      R.fly = grounded ? 0 : Math.min(M.air, clamp((p.y - (o.floor || 0)) / H, 0, 1))
      // Propellers and rotors idle on the ground and spin up to full speed
      // in the air or on the move.
      R.dt = dt
      R.spun += dt * (0.3 + 0.7 * Math.min(1, M.air + Math.abs(M.speed) / (2 * H)))
      apply()
      return R
    }
    // act: see motion.act. Joints: body, chest, head, armL, armR, handL,
    // handR, legL, legR, wingL, wingR, tail, cape. For an arm, -x swings it forward and
    // z lifts it to the side (+ for armL, - for armR).
    R.act = function (name, seconds, fn) { M.act(name, seconds, fn) }
    // scale stretches a part and keeps its outline thin.
    R.scale = sized
    // add makes your own part in the rig's style, with its outline: o.on a
    // joint name (default chest), o.kind ball, cap, box, cone or cyl, o.size
    // [radius] or [radius, length] or [w, h, d], o.color, o.at [x, y, z] in
    // the joint's frame (+z forward), o.scale [x, y, z], o.turn [x, y, z]
    // radians, o.name its r.parts name (default extra), o.spin [axis, rate]
    // turns it about its own 'x', 'y' or 'z' like a propeller: slowly at
    // rest, rate radians a second on the move or aloft.
    R.add = function (o) {
      var on = typeof o.on === 'string' ? R.joints[o.on] : o.on || chest, z = o.size || [H * 0.05], at = o.at || ZERO
      if (o.spin) { on = pivot(on, at[0], at[1], at[2]); at = ZERO; R.spin.push({ obj: on, axis: o.spin[0], rate: o.spin[1] }) }
      var mesh = part(o.name || 'extra', on, o.kind || 'ball', z[0], z[1] || 0, z[2] || 0, o.color || C.main, at[0], at[1], at[2])
      if (o.scale) sized(mesh, o.scale[0], o.scale[1], o.scale[2])
      if (o.turn) mesh.rotation.set(o.turn[0], o.turn[1], o.turn[2])
      return mesh
    }
    R.remove = function () { if (root.parent) root.parent.remove(root) }

    function apply() {
      var m = M, wide = 1 + (1 - m.squash) * 0.5
      body.position.y = R.base + (R.vehicle ? 0 : m.bodyY)  // machines have no legs to crouch on: wheels stay on the ground
      body.rotation.set(0, 0, 0); body.scale.set(1, 1, 1)
      if (R.vehicle) { chest.rotation.set(m.pitch, 0, -m.roll * 0.4); chest.scale.set(1, 1, 1) } else {
        chest.rotation.set(m.lean, 0, m.roll)
        chest.scale.set(wide, (1 + m.breath) * m.squash, wide)
      }
      if (R.hover) body.position.y += H * 0.05 * Math.sin(m.t * 2.2)
      if (R.blob) {
        var sy = (1 - 0.15 * Math.cos(TAU * m.hop) * m.walk * (1 - m.air)) * m.squash * (1 + m.breath)
        body.position.y += m.hopY
        chest.scale.set(1 / Math.sqrt(sy), sy, 1 / Math.sqrt(sy))
      }
      R.legs.forEach(function (l, i) {
        var g = m.legs[i]
        l.splay.rotation.set(0, 0, l.side * g.spread)
        l.thigh.rotation.set(-g.thigh, 0, 0); l.knee.rotation.set(g.knee, 0, 0); l.ankle.rotation.set(g.thigh - g.knee, 0, -l.side * g.spread)
      })
      R.arms.forEach(function (a, i) {
        var g = m.arms[i]
        a.shoulder.rotation.set(-g.swing, 0, a.side * g.raise); a.elbow.rotation.set(-g.elbow, 0, 0)
        a.hand.rotation.set(0, 0, 0)
      })
      var hd2 = R.joints.head
      if (hd2) {
        if (R.vehicle) hd2.rotation.set(-m.headPitch, m.headYaw, 0)
        else hd2.rotation.set(-m.headPitch - m.lean * 0.6, m.headYaw, -m.roll * 0.5)
      }
      R.eyes.forEach(function (e) { e.scale.y = 1.3 * m.blink })
      if (R.joints.cape) R.joints.cape.rotation.set(0.12 + Math.min(1.2, Math.abs(m.speed) / H * 0.25 + Math.max(0, -m.vy) * 0.04) +
        0.06 * Math.sin(m.t * 9) * m.walk, 0, 0)
      R.tail.forEach(function (t, i) {
        var sway = Math.sin(m.t * (3 + 4 * m.walk) - i * 0.7) * (0.2 + 0.05 * m.walk)
        if (R.tailHang) t.rotation.set(i ? -0.2 : -1.3, sway * 0.4, 0)  // down from the rump, swishing a little
        else t.rotation.set(0.15 - 0.1 * m.walk, sway, 0)
      })
      var open = R.hover ? 1 : m.air, beat = m.vy < -1 && !R.hover ? 0.1 + 0.08 * m.flap : 0.15 + 0.75 * m.flap
      // Folded wings stand on edge and lie back along the body; open ones
      // beat up and down.
      R.wings.forEach(function (w) {
        w.pivot.rotation.set(1.4 * (1 - open), w.side * 1.35 * (1 - open), w.side * (-0.25 * (1 - open) + beat * open))
      })
      R.wheels.forEach(function (w) { w.pivot.rotation.set(R.travel / w.r, 0, 0) })
      R.spin.forEach(function (p) { p.obj.rotation[p.axis] = R.spun * p.rate })
      if (R.move) R.move(m, R.dt)
      for (var name in R.joints) {
        var off = m.offset(name)
        if (off === ZERO) continue
        var j = R.joints[name].rotation
        j.set(j.x + off[0], j.y + off[1], j.z + off[2])
      }
    }
    apply()
    return R
  }

  return { rig: rig, motion: motion, look: look, plans: ['biped', 'quadruped', 'bug', 'flyer', 'blob', 'serpent', 'fish', 'ghost',
    'vehicle', 'train', 'plane', 'helicopter', 'boat', 'rocket', 'balloon'] }
}
</script>

DESIGN FIRST: before any code, decide who each character is in this
world and what makes them recognizable at a glance: a silhouette,
one or two signature details, colors that fit. Superheroes look like
superheroes (a costume, a mask, an emblem, a cape or none), animals look
like those animals (ears, snout, tail, the right build), robots look built.
The defaults are a starting point, not a style. Two worlds should never get
the same figure, and a good character is fun to look at. Unless the world
asks for horror, every figure is friendly and appealing: round forms, a big
head, big eyes, soft colors. Enemies are rivals, not nightmares.

- Setup: const kit = characterKit(THREE). One rig per character:
  const r = kit.rig({ plan, height, build, head, eyes, leg, snout, hoof,
  sideways, colors, extras, shapes }), then scene.add(r.root).
- Plans are bodies, not looks. Pick the body that moves right, then make it
  look like the character. Creatures: biped (two legs and arms), quadruped
  (four legs; a short-legged pet by default), bug (many splayed legs: 8,
  6), flyer (a bird with wings; legs 0 to hover), blob (a ball with a face),
  serpent (a legless body that slithers), fish (swims; tail, dorsal and
  side fins), ghost (floats with a rippling hem, no feet). Machines, each a
  bright toy that moves by itself from how its root moves: vehicle (a car;
  the cabin is the head joint and turns with aim), train, plane,
  helicopter, boat, rocket, balloon.
- Make it yours, from cheap to rich:
  - height (the top of the figure), build (0 slim .. 1 chunky), head (head
    radius as a share of height: 0.12 .. 0.2 for people, 0.13 .. 0.18 for a
    horse, 0.25 .. 0.32 for pets and serpents), eyes (eye radius as a share
    of the head's: 0.19 for people, 0.24 .. 0.3 for pets and birds), leg
    (hip to sole as a share of height: a quadruped's 0.3 pet .. 0.5 tall; a
    bug's 0.6 ladybug .. 1.05 spider), snout (a quadruped's face length in
    head radii: 0 round, 0.4 .. 0.7 a dog's muzzle with a dark nose, 0.8 ..
    1.4 a horse's long face with nostrils), hoof (true: a quadruped on
    hooves with slim lower legs and a tail hanging from the rump), sideways
    (true: a bug that steps sideways, a crab; its speed is toward its left,
    the body's +x), length (body length for quadruped, serpent and the long
    machines), colors { main, second, skin, hair, muzzle, eye, outline,
    horn, glass }, extras (cape, hat, ears, floppy, horns, tail, wings,
    mane, spots, antennae). hair is a biped's hair cap; null for bald or a
    robot. muzzle colors the snout, beak and bird feet. floppy is a dog's
    low hanging ears, in second. mane is a quadruped's crest, in second,
    and turns the tail second too. A quadruped's wings are broad and
    scalloped, in second, from its shoulders. spots and antennae are the
    bug's defaults (a ladybug); pass extras [] for a plain bug.
  - shapes swaps a part's shape at the same size: { head: 'box', torso:
    'box' } and colors { hair: null } for a robot, { head: 'cone' } for a
    wizard's helmet, { ears: 'ball' } for round bear or mouse ears.
  - r.parts[name] lists that part's meshes (torso, head, hair, neck, snout,
    nose, beak, mane, upperArm, forearm, hand, thigh, calf, shin, foot,
    wing, tail, fin, mouth, cheek, skirt, spot, antenna, wheel, hub, cabin,
    roof, light, boiler, chimney, propeller, rotor, deck, window, flame,
    stripe, basket, axle). Hide
    one (m.visible = false), stretch it with r.scale(m, x, y, z), which
    keeps its outline thin, or recolor it with a new material. Never scale
    r.eyes: blink owns their scale; set the size with eyes.
  - Add your own parts in the rig's style with r.add({ on, kind, size,
    color, at, scale, turn, name, spin }): on a joint name (default chest)
    or a pivot such as r.tailTip, kind ball, cap, box, cone or cyl, size
    [radius], [radius, length] or [w, h, d], at [x, y, z] in the joint's
    frame (+z forward), turn [x, y, z] radians, name its r.parts name
    (default extra), spin ['z', 14] turns it about its own axis like a
    propeller, faster on the move. Joints: head, chest, body, handL, handR,
    armL, armR, legL, legR, wingL, wingR, tail, cape: a mask, an emblem, a
    sword, antennae, a shell, a jetpack. They move with the joint.
    r.legs[i].sole is where each foot touches; r.tailTip is the end of the
    tail; r.headR is the head radius, for sizing what you add.
- Animals: start from a recipe, then make it that animal. Heights next to a
  1.8 player: hamster 0.25, cat 0.5, dog 0.7, pony 1.3, horse 2. In the
  recipes, h is the height: 0.2h is a fifth of it.
  - pet (cat, fox, bear, pig): the quadruped defaults are a pet (head
    0.28, leg 0.3, eyes 0.26). Cat or fox: keep the pointed ears. Bear or
    mouse: shapes { ears: 'ball' }. Pig: extras ['tail'] and a wider snout
    (r.scale the snout 1.4, 0.85, 1).
  - dog: height 0.7, head 0.27, leg 0.32, build 1, snout 0.55, extras
    ['floppy', 'tail'], colors { main '#c98b55', second '#8a5a33', muzzle
    '#f7e6cc' }.
  - horse: height 2, leg 0.38, head 0.15, eyes 0.2, snout 1.3, hoof true,
    extras ['ears', 'tail', 'mane'], colors { main '#a0704a', second
    '#4b3426', muzzle '#ead9c4' }; leg 0.5 for a tall one. Deer or cow:
    the same with snout 0.8 .. 1, horns for a cow, no mane.
  - critter (hamster, chick, bunny, slime pet): blob, height 0.25 .. 0.6,
    extras ['ears', 'tail'], shapes { ears: 'ball' }. Bunny: r.scale each
    ear 1, 2, 0.45, hide the tail and r.add a ball on the tail joint.
  - bird: the flyer defaults are a bird (head 0.18, eyes 0.24, a beak).
    Pick main for the feathers and muzzle for the beak and feet.
  - penguin: flyer, which already has the beak and orange feet: height 0.8,
    head 0.22, colors { main '#2f3140', muzzle '#f4a63a' }; r.scale the
    torso 1, 1.3, 1.15; hide the wings and r.add two flippers, size
    [0.16h], at [±0.24h, 0.2h, 0], scale [0.25, 1, 0.5], turn [0, 0,
    ±0.3]; a white belly, size [0.19h], at [0, 0.2h, 0.19h], scale [1, 1.3,
    0.6]. Waddle: after r.pose, add 0.12 * Math.sin(r.motion.cycle * 2 *
    Math.PI) * r.motion.walk to r.joints.chest.rotation.z.
  - ladybug or beetle: the bug defaults (short legs 0.6, spots, antennae).
  - crab: bug, legs 6, height 0.5, leg 0.55, sideways true, extras [],
    main '#ef6b4f', second '#c94a35'; r.scale the torso 1.45, 0.55, 1.15
    (wide across); per side a claw: a ball, size [0.15h], at [±0.55h,
    0.3h, 0.62h], and two rounded tips, size [0.1h], at [±0.47h, 0.38h and
    0.22h, 0.82h], scale [0.8, 0.7, 1.7], turn [0, ∓0.5, 0] so they point
    in. Move it sideways: its speed is toward its left.
  - spider: bug, legs 8, height 0.6, leg 1.05, eyes 0.3, extras [], main
    '#5a4f6b', second '#3a3540'; r.scale the torso 1.1, 0.95, 1.1.
  - snake or worm: serpent (height 0.6, head 0.3). Noodle dragon: serpent,
    height 1, length 3.5, extras ['horns'], main '#e5534b', second
    '#f4e27a'.
  - fish: the fish defaults (height 0.6). Root under the belly: raise it to
    swim; the tail beats faster as it moves.
  - ghost or jellyfish or spirit: the ghost defaults (height 1.2).
  - dragon or monster pet: the pet with extras ['ears', 'tail', 'wings',
    'horns'], main '#6cc48a', second '#3f8f6a', horn '#fff1c9'.
- Animal colors: set main and muzzle for every animal. main is the fur,
  feathers or scales: warm, slightly soft tones (ginger #e9a35f, brown
  #b98552, cream #f3e2c4, grey #9aa3ad, mint #7fcf9a, sky #6aaee6). Pure
  primaries read as a costume. muzzle is the snout and belly: cream or
  white or a paler main, never a human skin tone. A belly patch is r.add of
  a ball in the muzzle color on the chest, scale [1, 1, 0.5]; blush is two
  small flat pink balls ('#ffb3c1') under the eyes on the head. For
  kit.look on animals, pass fur colors as palette.
- Machines are toys in two bright colors (main the body, second the trim).
  Heights next to a 1.8 player: car 1.1, train 1.5, boat 1.4, plane 1.4
  (wings 2.6h across), helicopter 1.6 (rotor 2.3h), rocket 2.4, balloon
  3.2. Drive them like any rig: set the root and its yaw, then r.pose(dt).
  They move by themselves: wheels roll the distance, propellers and rotors
  idle on the ground and spin up aloft, a plane banks into turns and lifts
  its nose to climb, a helicopter tips into its travel, a boat bobs and
  rocks, a rocket lights its flame off the ground, a balloon sways.
  - plane, helicopter, rocket, balloon: raise the root to fly; at y 0 (or
    { floor }) they rest on wheels, skids, fins or the basket.
  - boat: the root is the water surface; the hull sits r.draft below it.
  - train wagon: another train rig with its boiler, chimney, light and nose
    hidden, 1.1 × length behind the engine.
  - submarine: fish, height 0.9, face false, main '#f4c542', second
    '#f08a3c'; hide the fin and mouth parts. r.add a tower, kind cap, size
    [0.1h, 0.08h], at [0, 0.4h, -0.05h], scale [0.8, 1, 1.4]; a periscope,
    cyl [0.02h, 0.22h] at [0, 0.6h, 0], color '#4a4650', and its head, cyl
    [0.03h, 0.08h] at [0, 0.7h, 0.03h], turn [PI / 2, 0, 0]; portholes, cyl
    [0.06h, 0.02h] in '#bfe6f5' at [±0.29h, 0, -0.12h], turn [0, 0, PI /
    2]; a bow window, cyl [0.1h, 0.04h] in '#bfe6f5' in a ring, cyl [0.13h,
    0.03h] in '#f2efe8', at [0, 0.04h, 0.56h], turn [PI / 2, 0, 0]; at the
    stern a cone hub [0.06h, 0.1h] at [0, 0, -0.6h], turn [-PI / 2, 0, 0],
    and a propeller, two crossed boxes [0.16h, 0.035h, 0.02h] and [0.035h,
    0.16h, 0.02h] at [0, 0, -0.64h], each with spin ['z', 14].
  - UFO: ghost, height 1, main '#a8f0c6' (the pilot); hide the skirt, hand
    and torso parts; r.add a saucer, size [0.34h], color '#9aa3ad', at [0,
    0.32h, 0], scale [2.1, 0.32, 2.1], name 'saucer', and eight lights,
    size [0.045h], '#fff3b0', around it at radius 0.66h, height 0.3h.
- Examples:
  - a robot: kit.rig({ plan: 'biped', build: 0.7, shapes: { head: 'box',
    torso: 'box', hand: 'ball' }, colors: { main: '#9fb4c7', second:
    '#5b6b7a', skin: '#d9e2ea', hair: null } }); the box head makes the
    eyes dots. With R = r.headR, r.add on the head an antenna, cyl [0.06R,
    0.5R] at [0, 2.2R, 0], and a red ball [0.15R] at [0, 2.5R, 0]; on the
    chest a yellow panel, box [0.6R, 0.45R, 0.08R] at [0, 0.95R, 0.62R].
  - a hero: kit.rig({ plan: 'biped', build: 0.8, colors: { main: '#1d4fd8',
    second: '#d62828', skin: '#e9b98f' }, extras: ['cape'] }), a flat star
    on r.joints.chest at the front (+z, chest height), a dark band over the
    eyes on r.joints.head.
  - a cat: kit.rig({ plan: 'quadruped', height: 0.5, head: 0.3, eyes: 0.27,
    build: 0.9, colors: { main: '#f0a85a', muzzle: '#fff3e2' } }), and
    r.add({ on: r.tailTip, size: [0.05] }) for a fluffy tip.
- Points on the body: pose sets angles, not world matrices. After r.pose,
  call r.root.updateMatrixWorld(), then read the point, every frame, never
  cached: r.joints.handR.localToWorld(v.set(0, 0, 0.1)) for a point in front
  of the palm. That is where shots, sparks, trails and anything thrown or attached
  start, so they leave the hand as it moves.
- Style follows the page: toon with outlines is the default. Flat with
  outline: false reads as low-poly, smooth as soft. Use the same style for
  every character in a world, and add your own meshes in that style.
- Variety: kit.look(seed, { palette, skins, hairs, extras }) gives each
  visitor or entity its own colors (main, second, skin, hair) and extras
  from your lists; same seed, same look on every screen. Pick the palette
  and extras to fit the theme. Several kinds of
  enemy: each its own plan, shapes, size and details, never one shape in
  different colors.
- Every frame, after moving: r.root.position is the feet, r.root.rotation.y
  the yaw (set it; never lookAt), then r.pose(dt). Others need nothing: pose
  reads how the root moved, so a remote player eased toward its rows walks,
  runs, jumps and lands by itself. It is on the ground when the root is at
  y 0; pass { floor } for another ground height, or { grounded } when you
  know (your own player on a roof or a platform). The head follows { aim:
  { yaw, pitch } }, relative to the body: yaw = camera yaw - root yaw.
- Materials are shared by every rig with the same color. To flash or recolor
  one character, give its meshes a clone, or show a child mesh.
- Moves: r.act(joint, seconds, fn) for a punch, a wave, a spin or a nod:
  r.act('armR', 0.3, k => [-2.2 * Math.sin(Math.PI * k), 0, 0]). Give each
  character moves that fit it. Game actions belong to the page; the rig only
  shows them.
- Idle life: blink, breath, glance and tail sway are built in. Every few
  seconds, at a seeded random time, play one small move while standing: a
  head tilt, r.act('head', 0.8, k => [0, 0, 0.35 * Math.sin(Math.PI * k)]),
  or a happy wag, r.act('tail', 1, k => [0, 0.5 * Math.sin(k * 25), 0]).
- Readability: big heads and big hands and feet read best at game
  distance. Keep hair, skin, main and second clearly apart in value, so
  the face and clothes read. The player stays the brightest thing on screen. Toon needs
  light: a HemisphereLight plus a DirectionalLight. Use emissive for small
  accents only.
- 2D or a drawn style (pixel art, paper, sprites): skip rig and draw the
  characters your way, with motion for the movement. The page needs no
  three.js for that: const kit = characterKit().
  kit.motion({ legs: [{ L: 16, phase: 0 }, { L: 16, phase: 0.5 }], arms:
  2, H: 48 }) gives the same gait with no three.js; m.update(dt, { speed:
  vx * facing, vy: -vy, grounded }) each frame. Hip at x, ground - (m.hip +
  m.bodyY); ctx.scale(facing, 1); per leg ctx.rotate(-leg.thigh), draw the
  thigh down L/2, translate there, ctx.rotate(leg.knee), draw the shin. Arms
  hang from shoulders you place: ctx.rotate(-arm.swing), the upper arm,
  translate, ctx.rotate(-arm.elbow), the forearm. Body squash with
  m.squash, tilt with m.lean, blink with m.blink.
- Many of one thing (a crowd, 200 birds): a rig each costs about 30 meshes.
  Past 40 characters, use simple shapes far away and rigs near the camera.
`
