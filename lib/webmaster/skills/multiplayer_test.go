package skills

import (
	"testing"

	"github.com/Napam/beaverdream/lib/webmaster/internal/jsrun"
)

// netModule is the served multiplayer source imported by these cases. The
// path is relative to this package's directory when go test runs.
const netModule = "../../../web/assets/bd/net.mjs"

// multiplayerHarness builds fake tabs and runs one named case against the
// module. Each tab owns its feeds and browser services, so two tabs share the
// scripted server without sharing the core's state.
const multiplayerHarness = `// Harness for web/assets/bd/net.mjs. It builds fake tabs (server, feeds and
// browser services), creates one core per tab, and frames them together.
//
// node harness.mjs /abs/path/net.mjs ScenarioName

const scenario = process.argv[3]
const modulePath = process.argv[2]
let assert, createNet, inertTouches

const max = { moves: 300, board: 1000, acts: 60, sim: 5, rounds: 60 }
const log = Object.fromEntries(Object.keys(max).map(key => [key, []]))
const attempts = [], pages = [], rate = new Map()
let clock = 1000000, id = 0, streaming = true
const copy = v => JSON.parse(JSON.stringify(v))
const last = rows => rows[rows.length - 1]

// The server and each tab have their own trimmed window. The stream drains
// in id order, independently of that tab's append replies and first reads.
function merge(key, rows, row) {
  if (rows.some(r => r.id === row.id)) return rows
  if (key === 'moves') {
    if (rows.some(r => r.visitor === row.visitor && r.id > row.id)) return rows
    rows = rows.filter(r => r.visitor !== row.visitor)
  }
  return [...rows, row].sort((a, b) => a.id - b.id).slice(-max[key])
}

function tab(name, saved = {}, setup = {}) {
  const P = {
    here: ['ann', 'bob'], host: false, feeds: {}, saved, pending: [],
    actors: [], boards: [], peers: new Map(), gone: [], acts: [], hurts: [],
    spawns: [], steps: [], refused: [], timers: [], hidden: false,
  }
  let onHere
  const window = { addEventListener: (_name, fn) => { onHere = fn } }
  let onVisibility
  const document = {
    get hidden() { return P.hidden },
    addEventListener: (_name, fn) => { onVisibility = fn },
  }
  P.hide = hidden => { P.hidden = hidden; onVisibility?.() }
  const setTimeout = (fn, delay) => {
    const timer = { fn, at: clock + delay }
    P.timers.push(timer)
    return timer
  }
  const clearTimeout = timer => { P.timers = P.timers.filter(t => t !== timer) }
  let host = false
  Object.defineProperty(P, 'host', {
    get: () => host,
    set: value => { host = value; onHere?.({ detail: { host } }) },
  })
  function feed(key) {
    return P.feeds[key] ||= {
      key, rows: [], match: 1, max: max[key],
      start(reduce, render) { this.reduce = reduce; this.render = render },
      read() {
        this.match = last(log[key])?.match || 1
        this.rows = log[key].filter(r => r.match === this.match)
        this.loaded = this.dirty = true
      },
      receive(r) {
        if (!this.loaded) return
        if (r.match !== this.match) { this.read(); return }
        const rows = merge(key, this.rows, r)
        if (rows !== this.rows) this.dirty = true
        this.rows = rows
      },
      paint() {
        if (!this.dirty) return
        this.dirty = false
        this.render(this.reduce(this.rows), this)
      },
      append(payload, opts) {
        const match = opts?.match || this.match
        const bytes = Buffer.byteLength(JSON.stringify(payload))
        attempts.push({ name, key, payload: copy(payload), bytes })
        const current = last(log[key])?.match || 1
        if (P.refuse === true || P.refuse === key || bytes > 2048 || match < current || match > current + 1)
          return Promise.resolve(null)
        const bucket = rate.get(name + '/' + key) || { tokens: 30, at: clock }
        bucket.tokens = Math.min(30, bucket.tokens + (clock - bucket.at) * 20 / 1000)
        bucket.at = clock
        if (bucket.tokens < 1) return Promise.resolve(null)
        bucket.tokens--
        rate.set(name + '/' + key, bucket)
        const row = { id: ++id, key, visitor: name, payload: copy(payload), match, rules: 1, ms: clock }
        log[key] = merge(key, log[key], row)
        for (const other of pages) if (other.feeds[key]) other.pending.push(row)
        this.receive(row)
        return Promise.resolve(row)
      },
      newMatch(payload) { return this.append(payload, { match: this.match + 1 }) },
    }
  }
  const bd = {
    visitor: name, now: () => clock, here: () => P.here, host: () => P.host,
    load: (k, fallback) => P.saved[k] ?? fallback,
    save: (k, v) => { P.saved[k] = copy(v) }, journal: feed,
  }
  const hooks = {
    draw: (board, actors, host) => {
      P.boards.push(copy(board))
      if (actors) P.actors.push({ x: actors[0]?.x ?? actors.x, host })
    },
    drawPeer: (id, p, self) => P.peers.set(id, { ...p, self }),
    drop: id => { P.gone.push(id); P.peers.delete(id) },
    act: (p, who) => P.acts.push([p.k, who]),
    hurt: (...args) => P.hurts.push(args),
    spawn: p => P.spawns.push(copy(p)),
    seed: () => [{ id: 1, x: 0, y: 0 }],
    load: copy,
    step: (s, dt) => { P.steps.push(s[0].x); s[0].x += dt * 100 },
    refused: key => P.refused.push(key),
  }
  Object.assign(hooks, setup.hooks || {})
  P.net = createNet(
    { moves: feed('moves'), board: feed('board'), acts: feed('acts'), sim: feed('sim') },
    {
      me: setup.me || { x: 0, y: 0 }, hooks, bd, document, window,
      setTimeout, clearTimeout, TextEncoder,
    }
  )
  P.read = () => { for (const f of Object.values(P.feeds)) f.read() }
  P.journal = feed
  P.stream = () => {
    for (const r of P.pending.splice(0)) P.feeds[r.key].receive(r)
  }
  pages.push(P)
  return P
}

async function tick(list, ms = 16) {
  clock += ms
  for (const P of pages) {
    const due = P.timers.filter(t => t.at <= clock)
    P.timers = P.timers.filter(t => t.at > clock)
    for (const t of due) t.fn()
  }
  if (streaming) for (const P of list) P.stream()
  for (const P of list) {
    for (const f of Object.values(P.feeds)) f.paint()
    P.net.frame(ms / 1000)
  }
  await Promise.resolve()
}

async function run(list, ms) {
  for (let elapsed = 0; elapsed < ms; elapsed += 16) await tick(list)
}

const cases = {
  async InertImport() {
    assert.equal(typeof createNet, 'function')
    assert.deepEqual(inertTouches, [], 'importing must not read browser services')
    assert.deepEqual(attempts, [], 'importing must not write a feed')
    assert.deepEqual(pages, [], 'importing must not create a page')
  },

  async SetupOrder() {
    const order = []
    const seen = []
    function feed(key) {
      return {
        key, rows: [], match: 1,
        start(reduce, render) {
          order.push(key)
          this.reduce = reduce
          this.render = render
          render(reduce(this.rows))
        },
        append(payload) {
          const row = { id: ++id, key, visitor: 'ann', payload: copy(payload), match: this.match, rules: 1, ms: clock }
          this.rows.push(row)
          return Promise.resolve(row)
        },
        newMatch(payload) { return this.append(payload) },
      }
    }
    const hooks = {
      spawn: p => seen.push(['spawn', p.x, p.y, p.look]),
      board: () => { seen.push(['board']); return {} },
      draw: () => seen.push(['draw']),
      drawPeer: () => {}, drop: () => {}, act: () => {}, hurt: () => {},
      accept: () => true, seed: () => [], load: copy, step: () => {}, snap: () => [],
      refused: () => {},
    }
    const bd = {
      visitor: 'ann', now: () => clock, here: () => ['ann'], host: () => false,
      load: (_k, fallback) => fallback, save: () => {}, journal: feed,
    }
    const document = { hidden: false, addEventListener: () => {} }
    const window = { addEventListener: () => {} }
    const net = createNet(
      { moves: feed('moves'), board: feed('board'), acts: feed('acts'), sim: feed('sim') },
      { me: { x: 12, y: 34, look: 'scout' }, hooks, bd, document, window, setTimeout, clearTimeout, TextEncoder }
    )
    assert.deepEqual(order, ['moves', 'board', 'acts', 'sim'], 'the four feeds start in order')
    assert.deepEqual(seen, [['spawn', 12, 34, 'scout'], ['board']], 'hooks and pose exist before feeds start')
    seen.length = 0
    net.frame(0.016)
    assert.deepEqual(seen.at(-1), ['draw'], 'the configured hooks drive the first frame')
  },

  async SeparateInstances() {
    const A = tab('ann'), B = tab('bob')
    A.read(); B.read()
    const round = A.net.round(A.journal('rounds'))
    await tick([A, B])
    assert.equal(await A.net.fx({ k: 'wave' }), null, 'Ann is waiting for a round')
    assert(await B.net.fx({ k: 'wave' }), 'Bob has no round and can play')
    await tick([A, B])
    assert.deepEqual(A.acts, [], 'the lobby effect stays local')
    assert.deepEqual(B.acts, [['wave', 'bob']])
    assert.notEqual(A.net.me, B.net.me)
    assert.notEqual(A.net.hooks, B.net.hooks)
    A.net.me = { x: 4, y: 5 }
    assert.equal(B.net.me.x, 0, 'a pose change stays in its tab')
    A.net.hooks.draw = () => {}
    B.net.hooks.draw = () => {}
    assert.equal(round.state, null)
  },

  async ReassignHooksAndPose() {
    const A = tab('ann'), B = tab('bob')
    A.net.me = { x: 20, y: 40, look: 'green' }
    const drawn = []
    A.net.hooks = { drawPeer: (id, p, self) => { if (self) drawn.push([id, p.x, p.y, p.look]) } }
    A.read(); B.read()
    await tick([A, B])
    assert.deepEqual(last(drawn), ['ann', 20, 40, 'green'])
    await tick([A, B])
    assert.equal(B.peers.get('ann').look, 'green')
    A.net.me = { look: 'blue' }
    await run([A, B], 160)
    assert.deepEqual(last(drawn), ['ann', 20, 40, 'blue'])
    assert.equal(B.peers.get('ann').look, 'blue')
  },

  async HostHurtReceivesActors() {
    const A = tab('ann'), B = tab('bob')
    A.net.hooks.seed = () => [{ id: 1, x: 0, y: 0, hp: 100 }]
    const hurt = (id, damage, shooter, actors) => {
      assert.equal(shooter, 'ann')
      assert(Array.isArray(actors), 'the host must receive its live actor list')
      actors.find(a => a.id === id).hp -= damage
    }
    B.net.hooks.hurt = hurt
    A.host = true
    A.read(); B.read()
    await run([A, B], 130)
    A.host = false; B.host = true
    await A.net.hit(1, 25)
    await run([A, B], 170)
    assert.equal(last(log.sim).payload.s[0].hp, 75, 'damage persists in the new host snapshot')
    assert.equal(last(log.sim).visitor, 'bob')
    assert.deepEqual(A.hurts, [])
  },

  async HiddenPoseHeartbeat() {
    const A = tab('ann'), B = tab('bob')
    A.hide(true)
    await run([B], 2000)
    assert(!log.moves.length, 'a hidden tab cannot publish before restoration')
    A.hide(false)
    A.read(); B.read()
    await run([A, B], 32)
    assert(B.peers.has('ann'))
    A.hide(true)
    const before = attempts.filter(r => r.name === 'ann' && r.key === 'moves').length
    // Hidden tabs have timers but no animation frames. The roster keeps Ann
    // for 20 s, until its grace expires.
    await run([B], 10000)
    assert(B.peers.has('ann'), 'the pose remains fresh during roster grace')
    const pulses = attempts.filter(r => r.name === 'ann' && r.key === 'moves').length - before
    assert(pulses >= 5 && pulses <= 7, 'hidden poses use the idle cadence')
    await run([B], 10000)
    assert(B.peers.has('ann'))
    B.here = ['bob']
    await tick([B])
    assert.equal(last(B.gone), 'ann')
    A.hide(false)
    const lastWrite = log.moves.find(r => r.visitor === 'ann')
    await run([B], 2000)
    assert.equal(log.moves.find(r => r.visitor === 'ann').id, lastWrite.id, 'visible frames take over from the hidden timer')
  },

  async LobbyEffectIsLocal() {
    const A = tab('ann')
    const round = A.net.round(A.journal('rounds'))
    A.read()
    await tick([A])
    assert.equal(await A.net.fx({ k: 'wave' }), null)
    assert(!attempts.some(r => r.key === 'acts'))
    assert.deepEqual(A.refused, [], 'a suppressed lobby effect is not a server refusal')
    await round.start(['ann'])
    await tick([A])
    A.refuse = 'acts'
    assert.equal(await A.net.fx({ k: 'wave' }), null)
    assert(attempts.some(r => r.key === 'acts'))
    assert.deepEqual(A.refused, ['acts'])
  },

  async BoardAcceptsOnlyLegalTurns() {
    const A = tab('ann'), B = tab('bob')
    const rules = {
      board: () => ({ move: 0 }),
      accept: (k, v, who, s) =>
        k === 'move' && v === s.move + 1 && who === (s.move % 2 ? 'bob' : 'ann'),
    }
    for (const P of [A, B]) Object.assign(P.net.hooks, rules)
    A.host = true
    A.read(); B.read()
    await tick([A, B])
    await B.net.set('move', 1)
    await tick([A, B])
    for (const P of [A, B]) assert.equal(last(P.boards).move, 0, 'Bob cannot take the first turn')
    streaming = false
    await A.net.set('move', 1)
    await B.net.set('move', 2)
    await tick([A, B])
    streaming = true
    await tick([A, B])
    for (const P of [A, B]) assert.equal(last(P.boards).move, 2)
    for (let i = 0; i < 60; i++) {
      await B.net.set('move', 3)
      await tick([A, B], 55)
    }
    await run([A, B], 3200)
    const snapshot = last(log.board.filter(r => r.payload.t === 'snap'))
    assert.equal(snapshot.payload.s.move, 2, 'compaction honors the same turn rule')
    const C = tab('ann')
    Object.assign(C.net.hooks, rules)
    C.read()
    await tick([C])
    assert.deepEqual(last(C.boards), last(A.boards))
  },

  async BoardDeletesKeys() {
    const hooks = {
      board: () => ({ tile: 1, locked: 2 }),
      accept: (key, value, visitor) => key !== 'locked' || value !== undefined || visitor === 'ann',
    }
    const A = tab('ann', {}, { hooks }), B = tab('bob', {}, { hooks })
    A.host = true
    A.read(); B.read()
    await tick([A, B])
    let board
    A.net.hooks.draw = state => { board = state }
    assert(await B.net.set('legacy', undefined))
    await tick([A, B])
    assert(Object.hasOwn(board, 'legacy'), 'an ordinary set with no stored value still owns the key')
    assert(await B.net.unset('legacy'))
    assert(await B.net.set('tile', false))
    await tick([A, B])
    assert(!Object.hasOwn(board, 'legacy'))
    assert.equal(board.tile, false)
    assert.equal(last(B.boards).tile, false)
    assert(await B.net.unset('locked'))
    assert(await B.net.unset('tile'))
    await tick([A, B])
    assert.deepEqual(board, { locked: 2 })
    assert.deepEqual(last(B.boards), { locked: 2 })

    for (let i = 0; i < 60; i++) {
      await B.net.set('score', i)
      await tick([A, B], 55)
    }
    await run([A, B], 3200)
    const snapshot = last(log.board.filter(r => r.payload.t === 'snap'))
    assert.equal(snapshot.payload.s.locked, 2)
    assert(!Object.hasOwn(snapshot.payload.s, 'tile'))
    // A new tab reads the compacted state after the original edits have aged out.
    log.board = log.board.filter(r => r.id > snapshot.payload.at)
    const C = tab('cam', {}, { hooks })
    C.read()
    await tick([C])
    assert.deepEqual(last(C.boards), { locked: 2, score: 59 })
    assert(await C.net.set('tile', 3), 'a later set can recreate the key')
    await tick([C])
    assert.deepEqual(last(C.boards), { locked: 2, score: 59, tile: 3 })
  },

  async ReturnedActorLists() {
    const A = tab('ann'), B = tab('bob')
    const drawn = new Map()
    for (const P of [A, B]) P.net.hooks.draw = (_, actors) => drawn.set(P, copy(actors))
    A.net.hooks.seed = () => [{ id: 1, x: 0, y: 0 }, { id: 2, x: 10, y: 0 }]
    A.net.hooks.step = actors => actors.filter(actor => actor.id === 2)
    A.host = true
    A.read(); B.read()
    await run([A, B], 160)
    for (const P of [A, B]) assert.deepEqual(drawn.get(P), [{ id: 2, x: 10, y: 0 }])

    A.net.hooks.step = actors => actors[0].x = 11
    await tick([A, B])
    assert.deepEqual(drawn.get(A), [{ id: 2, x: 11, y: 0 }])
    A.net.hooks.step = () => []
    await run([A, B], 160)
    for (const P of [A, B]) assert.deepEqual(drawn.get(P), [])
  },

  async NonHostActors() {
    const A = tab('ann'), B = tab('bob')
    A.read(); B.read()
    A.host = true
    await run([A, B], 1400)
    assert.equal(B.steps.length, 0)
    assert(B.actors.length > 2, 'the non-host page draws no shared actors')
    assert.equal(last(B.actors).host, false)
    const delta = last(B.actors).x - B.actors.at(-2).x
    assert(delta > 0 && delta < 5, 'actors should move smoothly between snapshots')
    assert.equal(last(A.actors).host, true)
    assert(log.sim.length === 5, 'the server keeps five recent snapshots')
    assert(attempts.filter(r => r.key === 'sim').length >= 9, 'the host sends display snapshots')
    const snap = last(log.sim).payload.s[0].x
    const steps = A.steps.length
    A.host = false; B.host = true
    await tick([A, B])
    assert.equal(B.steps[0], snap)
    assert.equal(A.steps.length, steps)
    await A.feeds.sim.append({ t: 'sim', s: [{ id: 1, x: 9999, y: 0 }] })
    await run([A, B], 160)
    assert(last(B.steps) < 9999, 'a late row must not replace the running sim')
    await A.net.hit(1, 15)
    await tick([A, B])
    assert.deepEqual(A.hurts, [])
    assert.equal(B.hurts.length, 1)
    assert.deepEqual(B.hurts[0].slice(0, 3), [1, 15, 'ann'])
    B.host = false; A.host = true
    await run([A], 160)
    const latest = last(log.sim).payload.s[0].x
    A.host = false; B.host = true
    await tick([B])
    assert.equal(last(B.steps), latest, 'host loss still counts when the tab missed the intervening frames')
  },

  async GuestsDrawSnapshotFields() {
    const A = tab('ann'), B = tab('bob')
    const drawn = []
    let loads = 0
    A.net.hooks = {
      seed: () => [{ id: 1, x: 2, y: 3, dead: true }],
      step: () => {},
      snap: actors => actors.map(({ dead, ...pose }) => ({ ...pose, d: Number(dead) })),
    }
    B.net.hooks = {
      draw: (_, actors) => drawn.push(copy(actors)),
      load: actors => {
        loads++
        return actors.map(({ d, ...pose }) => ({ ...pose, dead: Boolean(d) }))
      },
      step: () => {},
    }
    A.host = true
    A.read(); B.read()
    await tick([A, B])
    await tick([A, B])
    assert.deepEqual(last(drawn), [{ id: 1, x: 2, y: 3, d: 1 }])
    assert.equal(loads, 0)

    A.host = false; B.host = true
    await tick([B])
    await tick([B])
    assert.deepEqual(last(drawn), [{ id: 1, x: 2, y: 3, dead: true }])
    assert.equal(loads, 1)
  },

  async EmptyActorSnapshots() {
    const A = tab('ann'), B = tab('bob'), C = tab('cam')
    const actor = { id: 1, x: 3, y: 4 }
    const local = [{ id: 1, x: 17, y: 8 }], drawn = []
    let seeds = 0
    let active = false
    A.net.hooks = {
      seed: () => [],
      step: actors => {
        if (active && !actors.length) actors.push(actor)
        if (!active) actors.length = 0
      },
    }
    B.net.hooks = {
      seed: () => { seeds++; return local },
      step: () => assert(B.host, 'a guest seed is only used for drawing'),
      draw: (board, list) => {
        assert(Array.isArray(list), 'draw always receives an actor array')
        drawn.push(copy(list))
      },
    }
    C.net.hooks.seed = () => null
    A.host = true
    await tick([A, B, C])
    assert.deepEqual(last(drawn), local, 'the guest draws its seed before the first read')
    assert.deepEqual(last(C.actors), { x: undefined, host: false }, 'a null seed draws an empty array')
    A.read(); B.read()
    const writes = () => attempts.filter(r => r.key === 'sim')
    await run([A, B], 400)
    assert.equal(writes().length, 0, 'an empty seed should not write snapshots')
    assert(drawn.every(list => list[0]?.x === 17), 'an empty first read keeps the local seed')
    assert.equal(seeds, 1, 'the seed is produced once while waiting for a snapshot')
    assert.deepEqual(last(A.actors), { x: undefined, host: true }, 'the host draws its empty seed')

    active = true
    await run([A, B], 400)
    assert.deepEqual(last(log.sim).payload.s, [actor])
    assert.deepEqual(last(drawn), [actor], 'the first snapshot replaces the local seed')

    active = false
    A.refuse = 'sim'
    await run([A, B], 160)
    assert.deepEqual(last(drawn), [actor], 'a refused clear leaves the last snapshot in place')
    assert.deepEqual(last(writes()).payload.s, [])
    A.refuse = false
    const before = writes().length
    await run([A, B], 400)
    assert.deepEqual(writes().slice(before).map(r => r.payload.s), [[]], 'send one clear, then stop')
    assert.deepEqual(last(drawn), [], 'an empty snapshot clears the guest actors')

    A.host = false; B.host = true
    await run([A, B], 400)
    assert.equal(writes().length, before + 1, 'the next host keeps the cleared snapshot')
    assert.equal(seeds, 1, 'promotion loads the snapshot instead of reseeding')
  },

  async OutOfOrderActs() {
    const A = tab('ann'), B = tab('bob')
    A.read(); B.read()
    await tick([A, B])
    streaming = false
    await B.net.hit('ann', 20)
    await A.net.hit('bob', 25)
    await tick([A, B]) // own higher id paints before A hears B's lower id
    assert.deepEqual(A.acts, [['hit', 'ann']])
    streaming = true
    await run([A, B], 48)
    assert.deepEqual(A.acts, [['hit', 'ann'], ['hit', 'bob']])
    assert.deepEqual(B.acts, [['hit', 'bob'], ['hit', 'ann']])
    assert.deepEqual(A.hurts, [['me', 20, 'bob']])
    assert.deepEqual(B.hurts, [['me', 25, 'ann']])
    for (let i = 0; i < 65; i++) {
      await B.net.fx({ k: 'flash' })
      await tick([A, B], 50)
    }
    assert.equal(log.acts.length, 60)
    assert.equal(A.feeds.acts.rows.length, 60)
    const C = tab('ann')
    C.read()
    await tick([C])
    assert.deepEqual(C.hurts, [], 'a reload never reapplies damage')
  },

  async OversizeSnapshots() {
    const A = tab('ann'), B = tab('bob')
    A.read(); B.read()
    A.host = true
    await tick([A, B])
    await A.net.set('early', 'keep')
    // Individually tiny rows exceed the snapshot limit in UTF-8 (not UTF-16).
    for (let i = 0; i < 60; i++) {
      await B.feeds.board.append({ t: 'set', k: 'tile' + i, v: '🦫'.repeat(8) })
      await tick([A, B], 55)
    }
    await run([A, B], 3200)
    assert(!attempts.some(r => r.key === 'board' && r.bytes > 2048), 'oversize board snapshot reached append')
    assert(A.refused.includes('board-full'))
    assert.equal(last(B.boards).early, 'keep')
    A.net.hooks.snap = () => [{ id: 1, x: 0, y: 0, look: '🦫'.repeat(600) }]
    await run([A, B], 240)
    assert(!attempts.some(r => r.key === 'sim' && r.bytes > 2048), 'oversize sim snapshot reached append')
    assert(A.refused.includes('sim-full'))
    // The window really trims. A new placement must not make a full board
    // silently fall back to retaining only the newest thousand raw edits.
    for (let i = 0; i < 950; i++) {
      await B.net.set('new' + i, '🦫'.repeat(8))
    }
    await run([A, B], 32)
    assert(log.board.length < 1000)
    assert.equal(last(B.boards).early, 'keep')
  },

  async BoardRefusesWithJournalKey() {
    const A = tab('ann')
    A.feeds.board.key = 'tiles'
    assert.equal(await A.net.set('tile', 1), null)
    A.read()
    await tick([A])
    assert.equal(await A.net.set('__proto__', 1), null)
    assert.deepEqual(A.refused, ['tiles', 'tiles'])
    assert.deepEqual(A.feeds.board.rows, [])
  },

  async BoardWritesBeforeFirstFold() {
    const A = tab('ann'), B = tab('bob')
    await B.feeds.board.append({ t: 'set', k: 'old', v: 1 })
    A.read(); B.read()
    assert(A.feeds.board.loaded)
    assert(await A.net.set('new', 2))
    assert(await A.net.unset('old'))
    assert.deepEqual(A.refused, [])
    await tick([A, B])
    for (const P of [A, B]) assert.deepEqual(last(P.boards), { new: 2 })
  },

  async BoardCompaction() {
    const A = tab('ann'), B = tab('bob')
    A.read(); B.read()
    A.host = true
    await tick([A, B])
    await B.net.set('early', 1)
    await run([A, B], 6400)
    assert(!log.board.some(r => r.payload.t === 'snap'), 'motion ids must not trigger a board snapshot')
    for (let i = 0; i < 59; i++) {
      await B.net.set('score', i)
      await tick([A, B], 55)
    }
    streaming = false
    await B.net.set('late', 7)
    await A.net.set('newer', 5)
    await run([A], 1050)
    streaming = true
    A.refuse = 'board'
    await run([A, B], 3100)
    assert.equal(last(A.boards).late, 7, 'do not snapshot over a peer row delayed behind the append reply')
    assert.equal(last(B.boards).late, 7)
    assert(A.refused.includes('board'))
    assert(!log.board.some(r => r.payload.t === 'snap'))
    A.refuse = false
    await run([A, B], 1200)
    assert(log.board.some(r => r.payload.t === 'snap'))
    for (let i = 0; i < 1040; i++) {
      await B.net.set('score', i)
      await tick([A, B], 55)
    }
    assert.equal(log.board.length, 1000)
    assert(!log.board.some(r => r.payload.t === 'set' && r.payload.k === 'early'))
    const C = tab('ann')
    C.read()
    await tick([C])
    assert.deepEqual(last(C.boards), last(A.boards))
    assert.equal(last(C.boards).early, 1)
    A.refuse = true
    assert.equal(await A.net.set('score', -1), null)
    await tick([A, B])
    assert(A.refused.includes('board'))
    assert.equal(last(A.boards).score, 1039)
  },

  async RestoreCadenceAndPresence() {
    const A = tab('ann', { pose: { x: 7, y: 8 } }), B = tab('bob')
    await A.net.pose(0, 0)
    await run([A], 200)
    assert(!log.moves.length, 'a pose must wait for the first read')
    A.read(); B.read()
    A.net.me.look = 'cap'
    await tick([A, B])
    assert.deepEqual(A.spawns, [{ x: 7, y: 8, look: 'cap' }])
    for (let i = 0; i < 120; i++) {
      A.net.pose(20 + i, 50)
      await tick([A, B])
    }
    const writes = attempts.filter(r => r.name === 'ann' && r.key === 'moves').length
    assert(writes >= 20 && writes <= 26, '120 frames should send about 24 poses')
    await run([A, B], 9000)
    assert(Math.abs(B.peers.get('ann').x - 139) < 1, 'idle players remain visible')
    assert.equal(B.peers.get('ann').look, 'cap')
    assert.equal(log.moves.length, 2, 'latest keeps one pose per visitor')
    B.here = ['bob']
    await tick([B])
    assert.equal(last(B.gone), 'ann')
    B.here = ['ann', 'bob']
    await tick([B])
    assert(B.peers.has('ann'))
    await run([B], 8100)
    assert(!B.peers.has('ann'), 'a stale pose drops even if someone remains in the roster')
    const C = tab('ann')
    C.net.pose(0, 0)
    C.read()
    await tick([C])
    assert.equal(C.spawns.length, 1)
    assert.equal(C.spawns[0].x, 139)
    assert.equal(C.spawns[0].look, 'cap')
  },

  async RestoreLegacyPose() {
    const A = tab('ann'), B = tab('bob')
    await A.feeds.moves.append({ x: 6, z: 7 })
    await A.feeds.moves.append({ x: 12, z: 34, w: 56, yaw: 2 })
    await B.feeds.moves.append({ x: 8, z: 9 })
    const C = tab('ann', { pose: { x: 1, y: 2 } })
    C.net.hooks.spawn = (me, row) => {
      C.spawns.push(copy(me))
      assert.equal(row.visitor, 'ann')
      assert.deepEqual(row.payload, { x: 12, z: 34, w: 56, yaw: 2 })
      const { x, z, yaw } = row.payload
      C.net.pose(x, z)
      me.yaw = yaw
    }
    C.read()
    await tick([C])
    assert.deepEqual(C.spawns, [{ x: 1, y: 2 }])
    assert(!C.peers.has('bob'), 'legacy peer rows cannot be drawn')
    assert.deepEqual(C.peers.get('ann'), { x: 12, y: 34, yaw: 2, self: true })
    assert.deepEqual(last(log.moves).payload, { x: 12, y: 34, yaw: 2 })
  },

  async Rounds() {
    const A = tab('ann'), B = tab('bob')
    const a = A.net.round(A.journal('rounds'))
    const b = B.net.round(B.journal('rounds'))
    A.host = true
    A.read(); B.read()
    await tick([A, B])
    assert.equal(a.state, null)
    assert.equal(await a.start(['ann', 'ann']), null, 'a seat list must contain distinct visitors')
    streaming = false
    const startAt = clock + 3000
    const first = await b.start(['ann', 'bob'], 3000)
    const late = await a.start(['bob'], 4000)
    assert.equal(first.match, late.match)
    await tick([A, B])
    streaming = true
    await tick([A, B])
    assert.deepEqual(copy(a.state), { id: first.id, players: ['ann', 'bob'], startAt })
    assert.deepEqual(copy(b.state), copy(a.state))
    assert.equal(A.steps.length, 0, 'the host must honor the server countdown')
    assert.equal(await a.start(['ann', 'bob']), null, 'a second click cannot advance the countdown')
    await B.net.fx({ k: 'go' })
    await tick([A, B])
    assert.deepEqual(A.acts, [['go', 'bob']])

    // Only the host writes a leave, and only after a continuous absence.
    A.here = ['ann']; B.here = ['bob']
    await run([A, B], 1500)
    A.here = ['ann', 'bob']
    await tick([A, B])
    A.here = ['ann']
    await run([A, B], 2000)
    assert.deepEqual(copy(a.state.players), ['ann', 'bob'])
    await run([A, B], 1300)
    assert.deepEqual(copy(a.state.players), ['ann'])
    assert.deepEqual(copy(b.state.players), ['ann'])
    const leaves = log.rounds.filter(r => r.payload.t === 'leave')
    assert.deepEqual(leaves.map(r => [r.visitor, r.payload.v]), [['ann', 'bob']])

    A.here = ['ann', 'bob']; B.here = ['ann', 'bob']
    const next = await b.start(['ann', 'bob'])
    await tick([A, B])
    assert.equal(a.state.id, next.id)
    assert(a.current({ payload: { r: next.id } }))
    assert(!a.current({ payload: { r: first.id } }))
    await A.feeds.rounds.append({ t: 'leave', v: 'bob', r: first.id })
    await B.feeds.acts.append({ k: 'end', r: first.id })
    await B.feeds.acts.append({ k: 'hit', v: 'ann', d: 20, r: late.id })
    await B.feeds.sim.append({ t: 'sim', s: [{ id: 1, x: 9999, y: 0 }], r: first.id })
    await tick([A, B])
    assert.deepEqual(copy(a.state.players), ['ann', 'bob'])
    assert.deepEqual(A.acts, [['go', 'bob']])
    assert.deepEqual(A.hurts, [])
    assert.notEqual(last(B.actors)?.x, 9999)
  },
}

async function main() {
  assert = (await import('node:assert/strict')).default
  const trapKeys = ['bd', 'document', 'window']
  if (scenario === 'InertImport') {
    inertTouches = []
    for (const key of trapKeys) {
      Object.defineProperty(globalThis, key, {
        configurable: true,
        get() { inertTouches.push(key); return undefined },
      })
    }
  }
  try {
    const { pathToFileURL } = await import('node:url')
    createNet = (await import(pathToFileURL(modulePath).href)).createNet
    const runCase = cases[scenario]
    if (!runCase) throw new Error('unknown scenario: ' + scenario)
    await runCase()
  } finally {
    if (scenario === 'InertImport') for (const key of trapKeys) delete globalThis[key]
  }
}

main().catch(err => { console.error(err); process.exitCode = 1 })
`

func TestMultiplayerModule(t *testing.T) {
	for _, scenario := range []string{
		"InertImport", "SetupOrder", "SeparateInstances",
		"ReassignHooksAndPose", "HostHurtReceivesActors",
		"HiddenPoseHeartbeat", "LobbyEffectIsLocal",
		"BoardAcceptsOnlyLegalTurns", "BoardDeletesKeys", "ReturnedActorLists", "NonHostActors",
		"GuestsDrawSnapshotFields", "EmptyActorSnapshots",
		"OutOfOrderActs", "OversizeSnapshots", "BoardRefusesWithJournalKey", "BoardWritesBeforeFirstFold", "BoardCompaction",
		"RestoreCadenceAndPresence", "RestoreLegacyPose", "Rounds",
	} {
		t.Run(scenario, func(t *testing.T) {
			jsrun.RunModule(t, netModule, multiplayerHarness, scenario)
		})
	}
}
