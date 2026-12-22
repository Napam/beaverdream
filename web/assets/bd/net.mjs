// The shared-play core: poses, an ordered board, effects and damage, host
// actors, and optional rounds. A page supplies the journal feeds and the
// hooks that place, draw and damage its own bodies.
//
// createNet reads the browser globals (bd, document, window and timers) once
// at construction. A test may pass those services in options so two instances
// can run side by side with their own fake pages.

const noop = () => {}
const same = s => s

const defaultHooks = () => ({
  spawn: noop, drawPeer: noop, drop: noop, draw: noop, board: () => ({}),
  accept: () => true,
  act: noop, hurt: noop, seed: noop, load: same, step: noop, snap: same, refused: noop
})

// createNet starts the four feeds. Options may carry the initial pose, the
// hooks, and the services a test supplies instead of the browser globals.
export function createNet(feeds, options = {}) {
  if (!feeds || !feeds.moves || !feeds.board || !feeds.acts || !feeds.sim) {
    throw new TypeError('createNet needs moves, board, acts and sim feeds')
  }
  const bd = options.bd ?? globalThis.bd
  if (!bd) throw new TypeError('createNet needs the bd runtime')
  const doc = options.document ?? globalThis.document
  const target = options.window ?? globalThis.window ?? globalThis
  const setTimer = options.setTimeout ?? globalThis.setTimeout
  const clearTimer = options.clearTimeout ?? globalThis.clearTimeout
  const Encoder = options.TextEncoder ?? globalThis.TextEncoder

  const H = defaultHooks()
  Object.assign(H, options.hooks || {})
  const me = { x: 0, y: 0 }
  Object.assign(me, options.me || {})
  const full = new Set()
  const bytes = new Encoder()
  let targets = new Map(), peers = new Map(), restored = false, lastPose = -Infinity, sentPose, heartbeat
  let board = {}, boardReady = false, lastBoard = -Infinity, savingBoard = false
  let played, sim, simReady = false, actorViews = new Map(), lastSim = -Infinity
  let guestSeed, guestRound
  let clearingSim = false
  let game, missing, simRound, hosting = false, checkRound = noop

  function refuse(key) {
    H.refused(key)
    return Promise.resolve(null)
  }
  function send(feed, payload, nextMatch) {
    const key = feed.key + '-full'
    if (!fits(payload)) {
      if (full.has(key)) return Promise.resolve(null)
      full.add(key)
      return refuse(key)
    }
    full.delete(key)
    const reply = nextMatch ? feed.newMatch(payload) : feed.append(payload)
    return reply.then(row => row || refuse(feed.key))
  }
  function fits(payload) { return bytes.encode(JSON.stringify(payload)).length <= 2048 }
  function point(p) { return p && Number.isFinite(p.x) && Number.isFinite(p.y) }

  const moves = feeds.moves
  moves.start(rows => {
    const next = new Map()
    let ownRow
    for (const r of rows) {
      if (point(r.payload)) next.set(r.visitor, r)
      if (r.visitor === bd.visitor) ownRow = r
    }
    return { next, ownRow }
  }, ({ next, ownRow }) => {
    targets = next
    if (restored) return
    const saved = next.get(bd.visitor)?.payload || bd.load('pose', null)
    if (point(saved)) Object.assign(me, saved)
    restored = true
    H.spawn(me, ownRow)
    hiddenHeartbeat()
  })
  function pose(x, y) {
    if (restored && point({ x, y })) { me.x = x; me.y = y }
  }
  function publishPose(now) {
    if (!restored || now - lastPose < 80) return
    const text = JSON.stringify(me)
    if (text === sentPose && now - lastPose < 1500) return
    sentPose = text
    lastPose = now
    bd.save('pose', me)
    send(moves, me)
  }
  function hiddenHeartbeat() {
    clearTimer(heartbeat)
    if (!restored || !doc.hidden) return
    publishPose(bd.now())
    heartbeat = setTimer(hiddenHeartbeat, 1500)
  }
  function ease(views, id, target, k) {
    const old = views.get(id)
    if (!old || Math.hypot(target.x - old.x, target.y - old.y) > 200) return { ...target }
    return { ...target, x: old.x + (target.x - old.x) * k, y: old.y + (target.y - old.y) * k }
  }

  const boardFeed = feeds.board
  function foldBoard(rows, cutoff = Infinity) {
    let state = H.board(), at = 0, count = 0
    for (const r of rows) {
      const p = r.payload, through = p?.at
      if (p?.t === 'snap' && p.s && typeof p.s === 'object' && !Array.isArray(p.s) &&
          Number.isSafeInteger(through) && through >= at && through < r.id) {
        state = p.s
        at = through
      }
    }
    state = { ...state }
    for (const r of rows) {
      if (r.ms > cutoff) break
      const p = r.payload
      if (r.id <= at || p?.t !== 'set' || typeof p.k !== 'string' || p.k === '__proto__') continue
      const remove = p.unset === true
      const value = remove ? undefined : p.v
      if (H.accept(p.k, value, r.visitor, state)) {
        if (remove) delete state[p.k]
        else state[p.k] = value
      }
      at = r.id
      count++
    }
    return { state, at, count }
  }
  boardFeed.start(rows => foldBoard(rows).state, s => { board = s; boardReady = true })
  function set(k, v) {
    if (!boardReady && !boardFeed.loaded) return refuse(boardFeed.key)
    k = String(k)
    if (k === '__proto__') return refuse(boardFeed.key)
    const { state } = foldBoard(boardFeed.rows)
    const before = bytes.encode(JSON.stringify(state)).length
    state[k] = v
    // Reserve room for the snapshot envelope and its next row id.
    const snap = { t: 'snap', s: state, at: Number.MAX_SAFE_INTEGER }
    if (!fits(snap) && bytes.encode(JSON.stringify(state)).length >= before)
      return refuse('board-full')
    return send(boardFeed, { t: 'set', k, v })
  }
  function unset(k) {
    if (!boardReady && !boardFeed.loaded) return refuse(boardFeed.key)
    k = String(k)
    if (k === '__proto__') return refuse(boardFeed.key)
    // Tabs with the older reducer see undefined and omit the key from snapshots.
    return send(boardFeed, { t: 'set', k, unset: true })
  }
  function compact(now) {
    if (!boardReady || savingBoard || now - lastBoard < 1000) return
    lastBoard = now
    // A local append reply can arrive before an older peer row on the stream.
    const { state, at, count } = foldBoard(boardFeed.rows, now - 2000)
    if (count < 60 || !bd.host()) return
    savingBoard = true
    send(boardFeed, { t: 'snap', s: state, at }).then(() => { savingBoard = false })
  }

  function roundID() { return game?.state?.id }
  function current(row) { return row.payload?.r === roundID() && (!game || !!game.state) }
  const acts = feeds.acts
  acts.start(same, playActs)
  function playActs(rows) {
    const next = new Set(), now = bd.now()
    for (const r of rows) {
      const p = r.payload
      if (!played || played.has(r.id) || now - r.ms > 5000) { next.add(r.id); continue }
      if (!p || !current(r)) continue
      if (p.k === 'hit' && Number.isFinite(p.d) && p.d > 0 && p.d <= 100) {
        if (p.v === bd.visitor) H.hurt('me', p.d, r.visitor)
        else if (Number.isFinite(p.b) && bd.host()) {
          if (!simReady) continue
          H.hurt(p.b, p.d, r.visitor, hostActors())
        }
      }
      next.add(r.id)
      H.act(p, r.visitor)
    }
    played = next
  }
  function fx(p) {
    if (game && !game.state) return Promise.resolve(null)
    return send(acts, { ...p, r: roundID() })
  }
  function hit(target, dmg) {
    const d = Math.min(100, Math.max(0, Math.round(+dmg || 0)))
    if (Number.isFinite(target)) return fx({ k: 'hit', b: target, d })
    if (typeof target === 'string' && target) return fx({ k: 'hit', v: target, d })
    return Promise.resolve(null)
  }

  const simFeed = feeds.sim
  simFeed.start(same, () => {
    if (simReady) return
    simReady = true
    if (played) playActs(acts.rows)
  })
  function latestActors() {
    const row = simFeed.rows.findLast(r => current(r) && r.payload?.t === 'sim' && Array.isArray(r.payload.s))
    return row?.payload.s.filter(a => point(a) && Number.isFinite(a.id))
  }
  function hostActors() {
    if (!hosting || simRound !== roundID()) {
      const latest = latestActors()
      sim = latest ? H.load(JSON.parse(JSON.stringify(latest))) : H.seed()
      simRound = roundID()
      hosting = true
    }
    return sim || []
  }
  function actors(host, dt, now, k) {
    if (host) {
      let list = hostActors()
      if (sim && (!game || now >= game.state.startAt)) {
        const next = H.step(sim, dt)
        if (Array.isArray(next)) sim = list = next
      }
      if (bd.host() && now - lastSim >= 120) {
        lastSim = now
        const s = list.length ? H.snap(list) : []
        if (bd.host()) {
          if (s?.length) send(simFeed, { t: 'sim', s, r: roundID() })
          else if (!clearingSim && latestActors()?.length) {
            clearingSim = true
            send(simFeed, { t: 'sim', s: [], r: roundID() }).then(() => { clearingSim = false })
          }
        }
      }
      actorViews.clear()
      return Array.isArray(list) ? list : []
    }
    if (simRound !== roundID()) actorViews.clear()
    simRound = roundID()
    if (guestRound !== simRound) {
      guestRound = simRound
      guestSeed = undefined
    }
    const latest = latestActors()
    if (!latest) {
      if (bd.host()) return []
      if (guestSeed === undefined) {
        const seed = H.seed()
        guestSeed = Array.isArray(seed) ? seed : []
      }
      return guestSeed ?? []
    }
    guestSeed = null
    const next = new Map()
    for (const a of latest) next.set(a.id, ease(actorViews, a.id, a, k))
    actorViews = next
    return Array.from(next.values())
  }

  function round(feed) {
    let ready = false, starting = false
    game = {
      state: null, current,
      start(players, lead = 3000) {
        if (!ready || starting || !validPlayers(players)) return Promise.resolve(null)
        const now = bd.now()
        if (game.state && now < game.state.startAt) return Promise.resolve(null)
        starting = true
        const startAt = now + Math.max(1000, Math.min(10000, +lead || 3000))
        return send(feed, { t: 'start', players, startAt }, true).then(row => {
          starting = false
          return row
        })
      }
    }
    checkRound = (now, here) => {
      for (const v of game.state?.players || []) {
        if (here.includes(v)) { missing.delete(v); continue }
        if (!missing.has(v)) missing.set(v, now)
        if (bd.host() && now - missing.get(v) >= 3000) {
          missing.set(v, now)
          send(feed, { t: 'leave', v, r: game.state.id })
        }
      }
    }
    function validPlayers(p) {
      return Array.isArray(p) && p.length > 0 && p.length <= 16 &&
        p.every(v => typeof v === 'string' && v.length > 0 && v.length <= 128) &&
        new Set(p).size === p.length
    }
    feed.start(rows => {
      let s = null
      for (const r of rows) {
        const p = r.payload
        if (!s && p?.t === 'start' && validPlayers(p.players) &&
            Number.isFinite(p.startAt) && Math.abs(p.startAt - r.ms) <= 15000)
          s = { id: r.id, players: p.players, startAt: p.startAt }
        if (s && p?.t === 'leave' && p.r === s.id) s.players = s.players.filter(v => v !== p.v)
      }
      return s
    }, s => {
      ready = true
      if (s?.id !== game.state?.id || !missing) missing = new Map()
      game.state = s
      if (played) playActs(acts.rows)
    })
    return game
  }

  function frame(dt) {
    dt = Math.min(Math.max(+dt || 0, 0), 0.1)
    const now = bd.now(), here = bd.here(), k = 1 - Math.exp(-10 * dt), next = new Map()
    publishPose(now)
    for (const id of here) {
      if (id === bd.visitor) {
        if (restored) H.drawPeer(id, me, true, targets.get(id)?.name)
        continue
      }
      const r = targets.get(id)
      if (!r || now - r.ms > 8000) continue
      const p = ease(peers, id, r.payload, k)
      next.set(id, p)
      H.drawPeer(id, p, false, r.name)
    }
    for (const id of peers.keys()) if (!next.has(id)) H.drop(id)
    peers = next
    const host = bd.host() && simReady && (!game || !!game.state)
    const list = actors(host, dt, now, k)
    if (bd.host()) { compact(now); checkRound(now, here) }
    else missing?.clear()
    hosting = host
    H.draw(board, list, bd.host())
  }

  target.addEventListener('beaverdream:here', e => {
    if (!e.detail.host) { hosting = false; missing?.clear() }
  })
  doc.addEventListener('visibilitychange', hiddenHeartbeat)
  return {
    get me() { return me }, set me(p) { Object.assign(me, p) },
    get hooks() { return H }, set hooks(h) { Object.assign(H, h) },
    frame, pose, set, unset, fx, hit, round
  }
}
