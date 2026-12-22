package webmaster

import (
	"strconv"
)

// JournalMatchClosed is the refusal for an append to a match that is no longer
// open. The runtime knows this exact text: it means another visitor started
// the next match, so the page reloads the feed instead of reporting an error.
const JournalMatchClosed = "that match is not open"

// JournalRuntime is the code-owned client half of the journal: a tiny
// append-and-fold runtime the model's page script calls. It owns the feed,
// seat identity and error reporting. The model only writes reduce and render.
//
// A feed reads its rows once. The runtime starts that read at load and
// start() takes it. After that the page's live stream pushes every new row
// through bd._rows, so there is no poll. Rows that arrive while a read is out
// are held and merged when it lands, so a row written between the read and
// the push is never lost.
//
// The rules number in the config is the one the page's code was written for,
// and it never changes in this tab. Every append carries it. When the server
// reports other rules, the reducer on this page is the wrong one, so the page
// asks the live script for a full reload instead of folding rows it does not
// understand. A new match only reloads the feed.
//
// It is deliberately small. Keep it that way: anything the model has to
// reimplement is page code it reads back on every turn.
var JournalRuntime = `<script>
(function () {
  var tag = document.getElementById('bd-journal')
  var conf = {}
  if (tag) {
    try { conf = JSON.parse(tag.textContent || '{}') } catch (e) { conf = {} }
  }
  var visitor = conf.visitor || ''
  var keys = conf.keys || {}
  var cache = Object.create(null)
  // here is the visitors with the live stream open, oldest join first. The
  // page's own visitor is always in it, even before the stream says so. host
  // is false until the server grants it at the start of the stream, so only
  // one live page claims the grant.
  var here = (conf.here || []).slice()
  if (visitor && here.indexOf(visitor) < 0) here.push(visitor)
  var host = false
  // hostLease is how long a host grant lasts without a renewal. The server
  // repeats the grant while the stream is open, so a page that stops hearing
  // it stops simulating even when the connection still looks alive.
  var hostLease = 15000
  var leaseTimer = null
  // pageStale latches once any feed went stale: this document is waiting to
  // reload and must not simulate shared actors in the meantime.
  var pageStale = false

  // The world mount path and browser-key root come from the same code-owned
  // config. A page served under /worlds/SLUG/ must call its own routes and keep
  // its saves apart from every other world on this origin.
  var base = String(conf.base || '').replace(/\/+$/, '')
  var store = String(conf.store || 'bd:')
  function url(path) { return base + path }

  // A burst of rows must not re-reduce the whole feed for every row, so a
  // draw is deferred to the next frame. A hidden tab parks
  // requestAnimationFrame, so it gets a timer there and still renders titles
  // and sounds.
  var nextFrame = window.requestAnimationFrame || function (fn) {
    return setTimeout(fn, 16)
  }
  function schedule(fn) {
    if (document.hidden) return setTimeout(fn, 16)
    return nextFrame(fn)
  }

  // The version tells the server which page threw. An error from a page that
  // has since been replaced is about code nobody is served any more.
  function report(message) {
    try {
      var body = JSON.stringify({
        message: String(message).slice(0, 300),
        version: Number(document.documentElement.getAttribute('data-version')) || 0
      })
      if (navigator.sendBeacon) {
        navigator.sendBeacon(url('/errors'), new Blob([body], { type: 'application/json' }))
      } else {
        fetch(url('/errors'), { method: 'POST', body: body, keepalive: true })
      }
    } catch (e) {}
  }

  // A refusal the page can act on. append still resolves null, so a page
  // written before this event keeps working; a page that listens can back off
  // or show why its write was dropped. A refusal the page caused is a game
  // outcome, not a crash, so it does not go to the error beacon.
  function refuse(key, status, reason) {
    try {
      document.dispatchEvent(new CustomEvent('beaverdream:journal-refused', {
        detail: { key: key, status: status, reason: reason }
      }))
    } catch (e) {}
  }

  // The short word a page can show for a refused append. A request that never
  // reached the server has status 0.
  function refusalReason(status) {
    if (status === 401) return 'unauthorized'
    if (status === 404) return 'gone'
    if (status === 409) return 'rules'
    if (status === 422) return 'full'
    if (status === 429 || status === 0) return 'slow'
    return 'failed'
  }

  // notify tells page scripts where everyone is and which page simulates.
  function notify() {
    try {
      window.dispatchEvent(new CustomEvent('beaverdream:here', {
        detail: { here: here.slice(), host: host }
      }))
    } catch (e) {}
  }

  // hereChange replaces the presence list. The server sends join order; a
  // list equal to the one the page has fires nothing.
  function hereChange(list) {
    list = list || []
    var next = []
    var seen = Object.create(null)
    for (var i = 0; i < list.length; i++) {
      var id = String(list[i])
      if (!id || seen[id]) continue
      seen[id] = 1
      next.push(id)
    }
    if (visitor && !seen[visitor]) next.push(visitor)
    if (next.length === here.length) {
      var same = true
      for (var j = 0; j < next.length; j++) {
        if (next[j] !== here[j]) { same = false; break }
      }
      if (same) return
    }
    here = next
    notify()
  }

  // hostChange takes the server's grant. Dropping it is immediate: a page
  // that lost its stream must stop simulating, so a change to false fires
  // the same event as a roster change. A granted page holds a lease that only
  // a renewal restarts. Hidden or stale pages ignore late grants.
  function hostChange(granted) {
    granted = !!granted && !pageStale && !document.hidden
    if (leaseTimer) {
      clearTimeout(leaseTimer)
      leaseTimer = null
    }
    if (granted) leaseTimer = setTimeout(expireHost, hostLease)
    if (granted === host) return
    host = granted
    notify()
  }

  // expireHost drops a grant the server stopped renewing.
  function expireHost() {
    leaseTimer = null
    hostChange(false)
  }

  // stamp gives a row its time in server ms, so a page compares row.ms with
  // bd.now() and never parses row.at or reads this device's clock.
  function stamp(row) {
    row.ms = Date.parse(row.at)
  }

  // describe adds the top stack frame names to a message. No line numbers:
  // they count lines of the whole served document, which the model never
  // sees, so they point nowhere in the html it edits. Function names do.
  function describe(message, err) {
    var stack = err && err.stack ? String(err.stack) : ''
    var frames = []
    var lines = stack.split('\n')
    for (var i = 0; i < lines.length && frames.length < 2; i++) {
      var m = lines[i].match(/^\s*at\s+(?:new\s+)?([^\s(]+)/)
      if (m) frames.push(m[1])
    }
    return frames.length ? message + ' @ ' + frames.join(', ') : message
  }

  window.addEventListener('error', function (e) {
    report(describe(e.message || 'script error', e.error))
  })
  window.addEventListener('unhandledrejection', function (e) {
    var r = e.reason
    report(describe('unhandled rejection: ' + (r && r.message ? r.message : r), r))
  })

  function read(key) {
    return fetch(url('/journal/' + encodeURIComponent(key) + '?since=0'), { cache: 'no-store' })
      .then(function (r) {
        if (!r.ok) throw new Error('journal read ' + r.status)
        return r.json()
      })
  }

  function Journal(key) {
    var def = keys[key] || {}
    this.key = key
    this.match = def.match || 1
    this.rules = def.rules || 1
    this.max = def.max || 0
    // latest is true for a feed that keeps one row per visitor, so an append
    // replaces that visitor's earlier row instead of growing the window.
    this.latest = !!def.latest
    // items is true for a feed that keeps one row per item and is never
    // trimmed.
    this.items = !!def.items
    this.rows = []
    this.seen = {}
    this.reduce = null
    this.render = null
    this.started = false
    // loaded is true once a whole read has landed. Until then a pushed row
    // has no history to fold onto, so it starts the read again and waits in
    // held for it.
    this.loaded = false
    // retried is true once a failed first read has been retried.
    this.retried = false
    // held collects pushed rows while a read is out. null means no read is.
    this.held = null
    // again is true when a resync arrived while a read was out: that read may
    // be older than the change, so another follows it.
    this.again = false
    // pending is true while a draw waits for the next frame.
    this.pending = false
    this.stale = false
  }

  // expire stops this feed for good and asks the live script for a full
  // reload: the server has rules this page's reducer was not written for.
  Journal.prototype.expire = function () {
    if (this.stale) return
    this.stale = true
    pageStale = true
    document.dispatchEvent(new CustomEvent('beaverdream:stale', { detail: { key: this.key } }))
  }

  // replace applies the one-row rule of a latest key (per visitor) or an items
  // key (per item) to a row the client already holds, the same rule the server
  // applies in the append's transaction. It reports false when a newer row is
  // already here, so an append answer that lands after a push from another tab
  // cannot roll it back.
  Journal.prototype.replace = function (row) {
    var by = this.items ? 'item' : 'visitor'
    for (var i = this.rows.length - 1; i >= 0; i--) {
      var old = this.rows[i]
      if (old[by] !== row[by]) continue
      if (old.id > row.id) return false
      this.rows.splice(i, 1)
      delete this.seen[old.id]
    }
    return true
  }

  // add merges rows without ever repeating one, keeps them in id order, and
  // trims to max, the same window the server keeps. A latest or items feed
  // replaces the earlier row, so a long-open tab folds the same set a reloaded
  // one gets from its read.
  Journal.prototype.add = function (rows) {
    var changed = false
    for (var i = 0; i < rows.length; i++) {
      var row = rows[i]
      stamp(row)
      if (this.seen[row.id]) continue
      this.seen[row.id] = 1
      if (row.match !== this.match || row.rules !== this.rules) continue
      if ((this.latest || this.items) && !this.replace(row)) continue
      this.rows.push(row)
      changed = true
    }
    if (changed) {
      this.rows.sort(function (a, b) { return a.id - b.id })
      this.trim()
    }
    return changed
  }

  // trim keeps only the newest max rows, so a long-open tab folds the same
  // history a reloaded one gets. A late echo of a dropped row sorts to the
  // front and falls off again here.
  Journal.prototype.trim = function () {
    if (this.items || this.max <= 0 || this.rows.length <= this.max) return
    var drop = this.rows.splice(0, this.rows.length - this.max)
    for (var i = 0; i < drop.length; i++) delete this.seen[drop[i].id]
  }

  // queueDraw schedules one reduce and render for the next frame, so a burst
  // of rows costs one draw instead of one per row.
  Journal.prototype.queueDraw = function () {
    if (!this.render || this.pending) return
    var self = this
    this.pending = true
    schedule(function () {
      self.pending = false
      self.paint()
    })
  }

  Journal.prototype.paint = function () {
    var state
    try {
      state = this.reduce ? this.reduce(this.rows) : this.rows
    } catch (e) {
      report(describe('reduce(' + this.key + '): ' + (e && e.message ? e.message : e), e))
      return
    }
    try {
      this.render(state, this)
    } catch (e) {
      report(describe('render(' + this.key + '): ' + (e && e.message ? e.message : e), e))
    }
  }

  // receive takes rows the stream pushed. Rows under other rules expire the
  // page; a row from a newer match means someone started the next game, and
  // one from an older match means the feed was cleared, so the feed reads
  // itself whole either way.
  Journal.prototype.receive = function (rows) {
    if (this.stale || !this.started) return
    if (!this.loaded) this.load()
    if (this.held) {
      for (var i = 0; i < rows.length; i++) {
        stamp(rows[i])
        this.held.push(rows[i])
      }
      return
    }
    var fresh = []
    for (var j = 0; j < rows.length; j++) {
      stamp(rows[j])
      if (rows[j].rules !== this.rules) {
        this.expire()
        return
      }
      if (rows[j].match > this.match) {
        this.load()
        return
      }
      // The server never accepts a lower match than the newest, so a row
      // from an older match that this page has not read means the feed was
      // cleared and started over. A row already read is only a late echo.
      if (rows[j].match < this.match && !this.seen[rows[j].id]) {
        this.load()
        return
      }
      fresh.push(rows[j])
    }
    if (this.add(fresh)) this.queueDraw()
  }

  // load reads the whole feed. The rules number is not taken from the reply:
  // a different one expires the page instead. A failed read leaves the page
  // as it was, so a server hiccup never draws an empty game. A feed that
  // never loaded tries once more after a second, then on the next push. Only
  // one read is out at a time; rows pushed meanwhile wait in held. preloaded
  // is a read the runtime already sent; without one, load sends a new read.
  Journal.prototype.load = function (preloaded) {
    var self = this
    if (self.stale || self.held) return Promise.resolve()
    self.held = []
    self.again = false
    return (preloaded || read(self.key)).then(function (d) {
      var held = self.held
      self.held = null
      if (d.rules !== self.rules) {
        self.expire()
        return
      }
      self.match = d.match || 1
      self.rows = []
      self.seen = {}
      self.loaded = true
      self.add(d.rows || [])
      self.queueDraw()
      if (held.length) self.receive(held)
      if (self.again) return self.load()
    }, function () {
      var held = self.held
      self.held = null
      // Before the first read lands, held rows would fold onto nothing. The
      // next push asks for the whole feed again.
      if (held.length && self.loaded) self.receive(held)
      // A first read that fails is tried once more after a second, so a page
      // that waits on the feed before its first write still loads on a quiet
      // page.
      if (!self.loaded && !self.retried) {
        self.retried = true
        setTimeout(function () { if (!self.loaded) self.load() }, 1000)
      }
      if (self.again) return self.load()
    })
  }

  // append resolves with the stored row, or with null when the server
  // refused it for a reason that is not a bug in the page: a closed match
  // reloads the feed, other rules reload the page, too fast or no name drops
  // the write, and a full items key takes no new item. Every refusal also fires
  // beaverdream:journal-refused once with
  // its key, status and a short reason, so a page that writes every frame can
  // back off instead of dropping rows silently. A payload the server rejects
  // is the page's own mistake, so it is reported, and the promise still
  // resolves. Only a payload that cannot be serialized throws, before any
  // request is sent.
  Journal.prototype.append = function (payload, opts) {
    var self = this
    if (self.stale) return Promise.resolve(null)
    var match = (opts && opts.match) || self.match
    var item = opts && opts.item
    var body = JSON.stringify({ payload: payload, match: match, rules: self.rules, item: item })
    return fetch(url('/journal/' + encodeURIComponent(self.key)), {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: body,
      cache: 'no-store'
    }).then(function (r) {
      return r.json().catch(function () { return {} }).then(function (d) {
        if (r.status === 409) {
          self.expire()
          refuse(self.key, r.status, refusalReason(r.status))
          return null
        }
        if (r.status === 400 && d.error === '` + JournalMatchClosed + `') {
          self.load()
          refuse(self.key, r.status, refusalReason(r.status))
          return null
        }
        if (!r.ok) {
          if (r.status === 400) report('append(' + self.key + '): ' + (d.error || 'bad event'))
          refuse(self.key, r.status, refusalReason(r.status))
          return null
        }
        // Show it now. The stream pushes it again and add() skips it.
        stamp(d)
        self.receive([d])
        return d
      })
    }, function () {
      refuse(self.key, 0, 'slow')
      return null
    })
  }

  Journal.prototype.newMatch = function (payload) {
    return this.append(payload || {}, { match: this.match + 1 })
  }

  // start opens the feed. Both functions are the page's job, so a missing one
  // is reported instead of leaving a feed that never draws.
  Journal.prototype.start = function (reduce, render) {
    if (typeof reduce !== 'function') report('start(' + this.key + '): reduce is not a function')
    if (typeof render !== 'function') report('start(' + this.key + '): render is not a function')
    this.reduce = reduce
    this.render = render
    this.started = true
    // The read taken at load is used once, and only if no row was pushed for
    // this key since then. Any later load reads again.
    var pre = preloads[this.key]
    delete preloads[this.key]
    this.load(pre && !pre.missed ? pre.read : null)
    return this
  }

  // Every declared key is read as soon as the runtime loads, so a feed that
  // starts a moment later may already have its rows. start() takes the read
  // once. A row pushed for the key before then is not in the read, so the
  // feed reads again instead. A failed read is caught here, so the rejection
  // is not reported as unhandled. start() still takes it, and load retries a
  // failed first read.
  var preloads = Object.create(null)
  Object.keys(keys).forEach(function (key) {
    var p = read(key)
    p.then(null, function () {})
    preloads[key] = { read: p, missed: false }
  })

  // bd.state is the visitor-state half: counts this visitor owns. Calls run
  // one at a time in the order they were made, so a trade and a spend never
  // race on the numbers the page shows; the server is atomic either way. Every
  // call resolves, with { ok: true, mine } or { ok: false, reason }. A
  // refusal is a game outcome, not a bug in the page, so none of them reaches
  // the error beacon.
  //
  // Adds that wait to be sent merge: add(key, n) calls for one key that no
  // other op on that key separates become one request with the summed amount,
  // and every caller gets that one result. Spend and trade are never merged.
  // Two requests to one key start at least stateGap apart, just above the
  // server's 250 ms cooldown, so a page can call add on every click. The gap
  // is per key; a call for another key waits only for the calls ahead of it.
  //
  // The answer's mine goes to the caller only. $mine and bd.state.mine come
  // from the stream, which always pushes the newest count: an answer can land
  // after a push from another tab and would put an older count back.
  //
  // A call that hangs is aborted and resolves slow, so it cannot hold the
  // queue for the life of the tab.
  var stateTimeout = 10000
  var stateGap = 260
  // MaxVisitorAmount and MaxVisitorHolding in constants.go.
  var maxAmount = 1000000000000
  var maxHolding = 1000000000000
  // maxTradeCount in the handlers: the most one trade request carries.
  var maxTrade = 100
  var recipes = conf.recipes || {}
  var waiting = []
  var busy = false
  var sentAt = Object.create(null)
  var gapTimer = null

  function stateRun(op) {
    var abort = typeof AbortController === 'function' ? new AbortController() : null
    var timer = abort ? setTimeout(function () { abort.abort() }, stateTimeout) : null
    var path = '/state/' + encodeURIComponent(op.key) + op.query()
    sentAt[op.key] = Date.now()
    return fetch(url(path), {
      method: 'POST',
      headers: { Accept: 'application/json' },
      cache: 'no-store',
      signal: abort ? abort.signal : undefined
    }).then(function (r) {
      return r.json().catch(function () { return {} }).then(function (d) {
        if (r.ok && d && d.ok) return { ok: true, mine: d.mine || {} }
        return { ok: false, reason: (d && d.reason) || 'bad' }
      })
    }).then(null, function () {
      return { ok: false, reason: 'slow' }
    }).then(function (result) {
      if (timer) clearTimeout(timer)
      return result
    })
  }

  // pump sends the oldest waiting op once nothing is out and its key's gap
  // has passed; otherwise it sleeps until the gap is over. The wait is capped
  // at the gap, so a device clock that jumped back cannot park the queue.
  function pump() {
    if (gapTimer) clearTimeout(gapTimer)
    gapTimer = null
    if (busy || !waiting.length) return
    var op = waiting[0]
    var last = sentAt[op.key]
    var wait = last === undefined ? 0 : Math.min(stateGap, last + stateGap - Date.now())
    if (wait > 0) {
      gapTimer = setTimeout(pump, wait)
      return
    }
    waiting.shift()
    busy = true
    stateRun(op).then(function (result) {
      busy = false
      for (var i = 0; i < op.waiters.length; i++) op.waiters[i](result)
      pump()
    })
  }

  function enqueue(op) {
    op.waiters = []
    waiting.push(op)
    var p = new Promise(function (resolve) { op.waiters.push(resolve) })
    pump()
    return p
  }

  function amount(n) {
    return n === undefined ? 1 : Math.floor(Number(n))
  }

  // The names an op touches, for deciding what an add may merge across.
  function tradeNames(name) {
    var r = recipes[name] || {}
    return [name].concat(Object.keys(r.cost || {}), Object.keys(r.gain || {}))
  }
  function touches(op, key) {
    return op.names.indexOf(key) !== -1
  }

  // mergeTarget is the newest waiting add to key that no op touching key
  // stands behind.
  function mergeTarget(key) {
    for (var i = waiting.length - 1; i >= 0; i--) {
      var op = waiting[i]
      if (op.kind === 'add' && op.key === key) return op
      if (touches(op, key)) return null
    }
    return null
  }

  function sum(rs) {
    for (var i = 0; i < rs.length; i++) if (!rs[i].ok) return rs[i]
    return rs[rs.length - 1]
  }

  // The recipe's price curve, the same as RecipePrice in state_schema.go.
  function recipePrice(base, growth, held) {
    if (base <= 0) return 0
    if (!(growth > 1) || held <= 0) return Math.min(base, maxHolding)
    var price = Math.ceil(base * Math.pow(growth, held))
    if (isNaN(price) || price >= maxHolding) return maxHolding
    return price
  }

  // The server's clock minus this device's, taken when mineAt last arrived,
  // so a wrong device clock still agrees with the server.
  var clockOffset = 0
  var clockSampled = false
  function clock(mineAt) {
    state.mineAt = mineAt
    clockOffset = mineAt - Date.now()
    clockSampled = true
  }

  var state = {
    mine: conf.mine || {},
    tops: conf.tops || {},
    rates: conf.rates || {},
    mineAt: 0,
    add: function (key, n) {
      var left = amount(n)
      if (!isFinite(left) || left < 1) return Promise.resolve({ ok: true, mine: state.mine })
      var calls = []
      while (left > 0) {
        var op = mergeTarget(key)
        var room = op ? maxAmount - op.n : 0
        if (room > 0) {
          var take = Math.min(left, room)
          op.n += take
          left -= take
          calls.push(new Promise(function (resolve) { op.waiters.push(resolve) }))
        } else {
          var first = Math.min(left, maxAmount)
          left -= first
          calls.push(enqueue({
            kind: 'add', key: key, names: [key], n: first,
            query: function () { return '?add=' + this.n }
          }))
        }
      }
      return calls.length === 1 ? calls[0] : Promise.all(calls).then(sum)
    },
    spend: function (key, n) {
      var count = amount(n)
      return enqueue({
        kind: 'spend', key: key, names: [key],
        query: function () { return '?spend=' + count }
      })
    },
    trade: function (name, n) {
      var count = n === undefined ? 1 : Math.floor(Number(n))
      return enqueue({
        kind: 'trade', key: name, names: tradeNames(name),
        query: function () { return count === 1 ? '' : '?n=' + count }
      })
    },
    // live is what the visitor holds right now: the last count the server
    // sent plus the income since, for a key with a rate.
    live: function (key) {
      var base = Number(state.mine[key]) || 0
      var rate = Number(state.rates[key]) || 0
      if (rate > 0 && state.mineAt) {
        var seconds = Math.max(0, Date.now() + clockOffset - state.mineAt) / 1000
        base = Math.floor(base + rate * seconds)
      }
      return Math.max(0, Math.min(maxHolding, base))
    },
    // price is what n trades of the recipe cost from live holdings, as
    // { key: amount }: the same sum as RecipeTotal in state_schema.go for each cost.
    // A growing price reads the held count of the recipe's one gain key. Past
    // maxTrade the server refuses the trade anyway, so the sum stops there.
    price: function (name, n) {
      var r = recipes[name]
      var out = {}
      if (!r) return out
      var count = n === undefined ? 1 : Math.floor(Number(n))
      if (!(count >= 1)) count = 0
      count = Math.min(count, maxTrade)
      var gain = Object.keys(r.gain || {})
      var held = r.growth > 1 && gain.length === 1 ? state.live(gain[0]) : 0
      Object.keys(r.cost || {}).forEach(function (item) {
        var total = 0
        for (var i = 0; i < count && total < maxHolding; i++) {
          total += recipePrice(r.cost[item], r.growth, held + i)
        }
        out[item] = Math.min(total, maxHolding)
      })
      return out
    },
    // _clock is for the live stream: it dates a push of mine and rates.
    _clock: clock
  }
  if (conf.mineAt > 0) clock(conf.mineAt)

  // bd.save and bd.load keep small things in this browser across reloads
  // and page changes: where the visitor stood, the camera, settings. A save
  // lands in memory at once and reaches localStorage at most twice a second
  // and when the page hides, so a page can save every frame. Storage that
  // throws (private mode, full, blocked) still leaves the memory copy for
  // this tab. A value that is not JSON or is too long is the page's own
  // mistake: it is reported once per name and not kept. A stored value that
  // does not parse loads as the fallback. Every name is under the world's
  // immutable storage root, never the mutable slug.
  var savePrefix = store + 'save:'
  var saveMax = ` + strconv.Itoa(maxSaveLen) + `
  var saved = Object.create(null)
  var dirty = Object.create(null)
  var saveReported = Object.create(null)
  var flushTimer = null
  function storage() {
    try { return window.localStorage || null } catch (e) { return null }
  }
  function flush() {
    if (flushTimer) clearTimeout(flushTimer)
    flushTimer = null
    var ls = storage()
    for (var name in dirty) {
      delete dirty[name]
      try {
        if (!ls) continue
        if (saved[name] === null) ls.removeItem(savePrefix + name)
        else ls.setItem(savePrefix + name, saved[name])
      } catch (e) {}
    }
  }
  function saveProblem(name, what) {
    if (saveReported[name]) return
    saveReported[name] = 1
    report('save(' + name + '): ' + what)
  }
  function save(name, value) {
    name = String(name)
    var text = null
    if (value !== null && value !== undefined) {
      try { text = JSON.stringify(value) } catch (e) { text = undefined }
      if (typeof text !== 'string') {
        saveProblem(name, 'the value is not JSON')
        return false
      }
      if (text.length > saveMax) {
        saveProblem(name, 'the value is longer than ' + saveMax + ' characters')
        return false
      }
    }
    saved[name] = text
    dirty[name] = 1
    if (!flushTimer) flushTimer = setTimeout(flush, 500)
    return true
  }
  function load(name, fallback) {
    name = String(name)
    var text = saved[name]
    if (text === undefined) {
      var ls = storage()
      try { text = ls ? ls.getItem(savePrefix + name) : null } catch (e) { text = null }
    }
    if (typeof text !== 'string') return fallback
    try { return JSON.parse(text) } catch (e) { return fallback }
  }
  window.addEventListener('pagehide', flush)
  document.addEventListener('visibilitychange', function () {
    if (document.hidden) flush()
  })

  window.bd = {
    visitor: visitor,
    state: state,
    save: save,
    load: load,
    // here is the roster in first-join order, including visitors who briefly
    // disconnected and always including this page's visitor.
    here: function () { return here.slice() },
    // host is true only on the one page the server granted: only that page
    // simulates shared actors and publishes their rows. It goes false when
    // this page's stream is gone or the grant stops being renewed, until the
    // server says otherwise.
    host: function () { return host },
    // now is the server's clock in ms, the same clock as row.ms. Before a
    // mineAt has landed it is the device clock.
    now: function () {
      return clockSampled ? Date.now() + clockOffset : Date.now()
    },
    journal: function (key) {
      if (!Object.prototype.hasOwnProperty.call(keys, key)) {
        throw new Error('undeclared journal key: ' + key)
      }
      if (!cache[key]) cache[key] = new Journal(key)
      return cache[key]
    },
    // _rows and _resync are for the live stream. Rows carry their key; a key
    // no script opened is skipped.
    _rows: function (rows) {
      var byKey = Object.create(null)
      for (var i = 0; i < rows.length; i++) {
        var key = rows[i].key
        if (preloads[key]) preloads[key].missed = true // the read at load may predate it
        if (!cache[key]) continue
        if (!byKey[key]) byKey[key] = []
        byKey[key].push(rows[i])
      }
      for (var k in byKey) cache[k].receive(byKey[k])
    },
    _resync: function () {
      // A read taken at load may predate the change, so start() must not use it.
      for (var p in preloads) preloads[p].missed = true
      for (var k in cache) {
        var feed = cache[k]
        if (!feed.started) continue
        if (feed.held) feed.again = true
        else feed.load()
      }
    },
    // _here and _host are for the live stream: the presence list changed, or
    // this page's host grant did.
    _here: hereChange,
    _host: hostChange
  }
})()
</script>`
