package skills

// multiplayerReference contains the core exercised by multiplayer_test.go.
const multiplayerReference = `MULTIPLAYER REFERENCE:
Copy the core whole. Declare all four keys even without shared actors:
moves {latest:true}, board {max:1000}, acts {max:60}, sim {max:5}.
Install the hooks before the first frame. Call net.frame(dt) in rAF with dt in
seconds. Use one renderer for everyone's bodies, actions and shared actors;
treat draw inputs as read-only.

    net.me = { x: 50, y: 50 }
    net.hooks = {
      spawn: placePlayer,
      drawPeer: drawPlayer
    }

- Bodies: set your fixed spawn on net.me and use spawn(me) to move your own
  body when the feed restores it. Restore order: newest own row, bd.load,
  fixed spawn. Clamp to your world in spawn. net.pose(x,y) updates the local
  body after restore; set facing, stance and look on net.me. The core sends
  at most every 80 ms while moving and every 1.5 s at rest, using a timer
  while hidden. drawPeer(id,p,self) runs for local and remote; drop(id)
  removes a body. Presence comes from bd.here(), with a pose age fallback.
  Never elect a host or write a presence key.
- Lasting changes: net.set(k,v) writes to the ordered board; draw(board,actors,
  host) sees the accepted fold. Use board() for default values. Only the host
  compacts settled rows into a snapshot. Keep the board under 1.5 KB of JSON
  and show board-full in refused(key). Larger build worlds can use a separate
  max:1000 placement log with no snapshots and a hard budget of about 900
  edits, or partition durable data. Never rely on trimmed rows to rebuild.
  Optional accept(k,v,visitor,state) returns false for illegal moves; use only these inputs.
- Effects and hits: net.fx({k:..., ...}) plays through act(payload,shooter)
  once per page, including the writer, from the accepted row. Show the same
  effect on either body. The shooter judges a hit locally, then calls
  net.hit(target,damage). Target is an opaque visitor string or a numeric
  actor id. hurt("me",damage,shooter) runs on the victim's page. The host
  gets hurt(id,damage,shooter,actors) with its live list to update the actor.
  A reload does not replay damage.
- Shared actors: seed() returns an array of actors with stable numeric id
  and finite x,y. step(actors,dt) updates it on the host. snap(actors) returns
  the compact array to publish; load(snapshot) restores it on handoff.
  Keep the entire payload under 2048 UTF-8 bytes: round positions, use short
  fields and cap the actor count. Show sim-full in refused(key). Every tab
  draws the actors; peers ease toward snapshots by id. Pure motion based on
  bd.now() needs no host.
- Rounds: call var race = net.round(bd.journal('rounds')) and declare that
  extra key with max:60. When ready for a new round, call
  race.start(players, leadMs) with up to 16 visitor ids; the first valid start
  in the new match wins. Read race.state (null or {id,players,startAt}) and
  count down to startAt using bd.now(); enable game input at that time. The
  core waits until then to step actors. Only the host writes leave rows after
  a seated visitor is absent from bd.here() for 3 s. The folded players list
  reflects accepted leaves; no pagehide write. Effects and actors are scoped
  to the winning start id; use race.current(row) for other round-tagged feeds
  (payload.r = race.state.id). Before the first start, fx and hit resolve null
  without writing or calling refused. Keep the rounds key for starts and leaves.
- Writes resolve with the row or null; refused(key) should show or reconcile
  the miss. Validate game-specific fields in your hooks. Use row.ms and
  bd.now() for shared time. Treat old rows as inputs: keeping a key and rules
  replays its old payloads. Rename or bump rules to start fresh. To migrate,
  keep the old key declared and let the host fold it into the new one.

<script>
var net = (function () {
  const noop = () => {}, same = s => s
  const H = {
    spawn: noop, drawPeer: noop, drop: noop, draw: noop, board: () => ({}),
    accept: () => true,
    act: noop, hurt: noop, seed: noop, load: same, step: noop, snap: same, refused: noop
  }
  const me = { x: 0, y: 0 }, full = new Set(), bytes = new TextEncoder()
  let targets = new Map(), peers = new Map(), restored = false, lastPose = -Infinity, sentPose, heartbeat
  let board = {}, boardReady = false, lastBoard = -Infinity, savingBoard = false
  let played, sim, simReady = false, actorViews = new Map(), lastSim = -Infinity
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

  const moves = bd.journal('moves')
  moves.start(rows => {
    const out = new Map()
    for (const r of rows) if (point(r.payload)) out.set(r.visitor, r)
    return out
  }, rows => {
    targets = rows
    if (restored) return
    const saved = rows.get(bd.visitor)?.payload || bd.load('pose', null)
    if (point(saved)) Object.assign(me, saved)
    restored = true
    H.spawn(me)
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
    clearTimeout(heartbeat)
    if (!restored || !document.hidden) return
    publishPose(bd.now())
    heartbeat = setTimeout(hiddenHeartbeat, 1500)
  }
  function ease(views, id, target, k) {
    const old = views.get(id)
    if (!old || Math.hypot(target.x - old.x, target.y - old.y) > 200) return { ...target }
    return { ...target, x: old.x + (target.x - old.x) * k, y: old.y + (target.y - old.y) * k }
  }

  const boardFeed = bd.journal('board')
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
      if (H.accept(p.k, p.v, r.visitor, state)) state[p.k] = p.v
      at = r.id
      count++
    }
    return { state, at, count }
  }
  boardFeed.start(rows => foldBoard(rows).state, s => { board = s; boardReady = true })
  function set(k, v) {
    if (!boardReady) return refuse('board')
    k = String(k)
    if (k === '__proto__') return refuse('board')
    const { state } = foldBoard(boardFeed.rows)
    const before = bytes.encode(JSON.stringify(state)).length
    state[k] = v
    // Reserve room for the snapshot envelope and its next row id.
    const snap = { t: 'snap', s: state, at: Number.MAX_SAFE_INTEGER }
    if (!fits(snap) && bytes.encode(JSON.stringify(state)).length >= before)
      return refuse('board-full')
    return send(boardFeed, { t: 'set', k, v })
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
  const acts = bd.journal('acts')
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

  const simFeed = bd.journal('sim')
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
      const list = hostActors()
      if (sim) {
        if (!game || now >= game.state.startAt) H.step(sim, dt)
        if (bd.host() && now - lastSim >= 120) {
          lastSim = now
          const s = H.snap(sim)
          if (bd.host()) send(simFeed, { t: 'sim', s, r: roundID() })
        }
      }
      actorViews.clear()
      return list
    }
    const next = new Map()
    if (simRound !== roundID()) actorViews.clear()
    simRound = roundID()
    for (const a of latestActors() || []) next.set(a.id, ease(actorViews, a.id, a, k))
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
        if (restored) H.drawPeer(id, me, true)
        continue
      }
      const r = targets.get(id)
      if (!r || now - r.ms > 8000) continue
      const p = ease(peers, id, r.payload, k)
      next.set(id, p)
      H.drawPeer(id, p, false)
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

  window.addEventListener('beaverdream:here', e => {
    if (!e.detail.host) { hosting = false; missing?.clear() }
  })
  document.addEventListener('visibilitychange', hiddenHeartbeat)
  return {
    get me() { return me }, set me(p) { Object.assign(me, p) },
    get hooks() { return H }, set hooks(h) { Object.assign(H, h) },
    frame, pose, set, fx, hit, round
  }
})()
</script>
`
