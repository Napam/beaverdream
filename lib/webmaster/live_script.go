package webmaster

// liveScript is the code-owned half of the live page that Datastar does not
// cover. The stream calls it: reload for a markup change, css after a
// stylesheet was patched in place, posts after new posts landed, state after
// shared values moved. Every reload saves unsent text and the reading
// position first, and it waits while someone is typing. The model can break
// this at runtime; that is part of the game.
const liveScript = `<script>
(function () {
  var replacePage = location.replace.bind(location)
  var html = document.documentElement
  var typingAt = 0
  var waitingSince = 0
  var reloading = false
  var restored = false

  // The journal config carries the world mount path and storage root. Both
  // runtimes read them from one code-owned tag, so a page under /worlds/SLUG/
  // reaches its own routes and storage.
  var conf = {}
  var confTag = document.getElementById('bd-journal')
  if (confTag) {
    try { conf = JSON.parse(confTag.textContent || '{}') } catch (e) { conf = {} }
  }
  var base = String(conf.base || '').replace(/\/+$/, '')
  var store = String(conf.store || 'bd:')
  function url(path) { return base + path }
  function storageKey(name) { return store + name }

  // A model page may keep the absolute /posts form or use the relative one
  // the prompt asks for. The textarea's name is the contract in both.
  function postArea() {
    return document.querySelector('form[action$="/posts"] textarea[name=body]') ||
      document.querySelector('textarea[name=body]')
  }

  // Keys and input both count as typing. Capture sees them even when a page
  // script stops propagation.
  function markTyping() { typingAt = Date.now() }
  document.addEventListener('input', markTyping, true)
  document.addEventListener('keydown', markTyping, true)
  // A page holds the host grant only while its live stream does. Datastar
  // closes the play stream while the tab is hidden (openWhenHidden is off)
  // and reports a dropped one as retrying on the mount element; the stale
  // event means this page must reload. Each path drops the grant at once, so
  // no page simulates shared actors beside the server's next host.
  function dropHost() {
    try {
      if (window.bd && window.bd._host) window.bd._host(false)
    } catch (e) {}
  }
  document.addEventListener('visibilitychange', function () {
    if (document.hidden) dropHost()
  })
  document.addEventListener('datastar-fetch', function (e) {
    var detail = e && e.detail
    if (!detail || detail.type !== 'retrying') return
    if (!detail.el || detail.el.id !== 'bd-live') return
    dropHost()
  })
  // The journal runtime sends this when the server has journal rules this
  // page's code was not written for. Only a fresh page has the right code.
  document.addEventListener('beaverdream:stale', function () {
    dropHost()
    maybeReload(html.getAttribute('data-version') || '0')
  })

  function emit(name, detail) {
    document.dispatchEvent(new CustomEvent(name, { detail: detail }))
  }

  function saveState() {
    try {
      // Before the draft has been restored, the box is still empty. Saving
      // now would overwrite the draft this page is about to bring back.
      if (!restored) return
      var area = postArea()
      if (area) {
        sessionStorage.setItem(storageKey('draft'), area.value)
        sessionStorage.setItem(storageKey('focused'), document.activeElement === area ? '1' : '0')
      }
      var posts = document.querySelectorAll('.post')
      for (var i = 0; i < posts.length; i++) {
        var box = posts[i].getBoundingClientRect()
        if (box.bottom > 0) {
          sessionStorage.setItem(storageKey('scroll'), JSON.stringify({
            id: posts[i].id,
            top: Math.round(box.top)
          }))
          break
        }
      }
    } catch (e) {}
  }

  function restoreState() {
    try {
      if (location.search.indexOf('v=') !== -1) {
        if (window.history && history.replaceState) {
          history.replaceState(null, '', location.pathname + location.hash)
        }
      }
      var draft = sessionStorage.getItem(storageKey('draft'))
      var area = postArea()
      if (draft !== null && area) {
        area.value = draft
        // Datastar's data-bind listens for input, not for a scripted value.
        area.dispatchEvent(new Event('input', { bubbles: true }))
        if (sessionStorage.getItem(storageKey('focused')) === '1') {
          area.focus()
          area.setSelectionRange(area.value.length, area.value.length)
        }
        sessionStorage.removeItem(storageKey('draft'))
        sessionStorage.removeItem(storageKey('focused'))
      }
      var raw = sessionStorage.getItem(storageKey('scroll'))
      if (raw && !location.hash) {
        var anchor = JSON.parse(raw)
        var el = document.getElementById(anchor.id)
        if (el) {
          var top = el.getBoundingClientRect().top + window.scrollY
          window.scrollTo(0, Math.max(0, top - anchor.top))
        }
      }
      sessionStorage.removeItem(storageKey('scroll'))
    } catch (e) {}
    restored = true
  }

  // The version is in the URL, so each reload is a real navigation.
  // restoreState strips the query again.
  function maybeReload(next) {
    if (reloading) return
    var now = Date.now()
    if (!waitingSince) waitingSince = now
    if (now - typingAt < 1500 && now - waitingSince < 15000) {
      setTimeout(function () { maybeReload(next) }, 500)
      return
    }
    reloading = true
    saveState()
    replacePage(url('/?v=' + next))
  }

  window.bdLive = {
    reload: maybeReload,
    css: function (version) {
      html.setAttribute('data-version', String(version))
      emit('beaverdream:update', { version: version })
    },
    // mode is prepend when ids are new posts on top of the list, or replace
    // when ids are the whole list and anything placed before is gone.
    posts: function (newest, mode, ids) {
      // A stream can die after the post patch and before the cursor patch, so
      // a reconnect may prepend the same rows again. The ids are the truth.
      var box = document.getElementById('bd-posts')
      if (box) {
        var seen = {}
        for (var i = 0; i < box.children.length;) {
          var el = box.children[i]
          if (el.id && seen[el.id]) {
            box.removeChild(el)
          } else {
            if (el.id) seen[el.id] = true
            i++
          }
        }
      }
      html.setAttribute('data-post', String(newest))
      emit('beaverdream:post', { post: newest, mode: mode, ids: ids || [] })
    },
    // rates and mineAt travel with mine: they date the same read. Without
    // them the page keeps the ones it has.
    state: function (values, mine, tops, rates, mineAt) {
      var tag = document.getElementById('bd-state')
      if (tag) tag.textContent = JSON.stringify(values)
      var own = window.bd && window.bd.state
      if (own && mine) own.mine = mine
      if (own && tops) own.tops = tops
      if (own && rates) own.rates = rates
      if (own && typeof mineAt === 'number' && mineAt > 0 && own._clock) own._clock(mineAt)
      emit('beaverdream:state', {
        state: values,
        mine: own ? own.mine : mine || {},
        tops: own ? own.tops : tops || {},
        rates: own ? own.rates : rates || {},
        mineAt: own ? own.mineAt : mineAt || 0
      })
    }
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', restoreState)
  } else {
    restoreState()
  }
})()
</script>`
