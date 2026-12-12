// Two-context browser gate for one world page.
//
// Signs two visitors in through the app and runs ten checks with the step
// selected by run.mjs. Writes report.md and result.json into runDir.
import fs from 'node:fs/promises'
import path from 'node:path'
import { pathToFileURL } from 'node:url'

const TOTAL = 10
const RENDERER_TIMEOUT_MS = 30_000

const log = (...parts) => console.log(...parts)
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))

class RendererStalled extends Error {}

// Playwright's evaluate methods do not have a timeout. Bound them from Node
// so the timer still fires when Chromium cannot run JavaScript.
async function rendererCall(label, call) {
  let timer
  try {
    return await Promise.race([
      call(),
      new Promise((_, reject) => {
        timer = setTimeout(
          () => reject(new RendererStalled(`renderer stalled: ${label} exceeded ${RENDERER_TIMEOUT_MS / 1000}s`)),
          RENDERER_TIMEOUT_MS
        )
      }),
    ])
  } finally {
    clearTimeout(timer)
  }
}

// Console noise that a healthy world produces. Page errors are never filtered.
function noise(text) {
  return (
    !text ||
    text.includes('favicon') ||
    text.includes('net::ERR_ABORTED') ||
    text.includes('Download the React DevTools') ||
    text.includes('Autoplay is only allowed') ||
    text.includes('play() failed because the user')
  )
}

export async function gate({
  slug, appUrl, playUrl, headful, accounts, version, candidateDir, runDir,
  coverage, publishWarnings, stepPath, probeKey, worldDb, returning = null, stateSchema = {},
}) {
  const runID = path.basename(runDir)
  const probe = Boolean(probeKey)
  const reportPath = path.join(runDir, 'report.md')
  const resultPath = path.join(runDir, 'result.json')

  const sessions = []
  const checks = []
  const shots = []
  const logs = []
  let browser
  let runError = null
  let step = null
  let returningCheck = 'not checked'
  const startedAt = Date.now()

  function evaluate(page, fn, arg) {
    const label = sessionFor(page)?.label ?? 'page'
    return rendererCall(`${label} page.evaluate`, () => page.evaluate(fn, arg))
  }

  function callStep(name, page, ...args) {
    return rendererCall(`${sessionFor(page).label} step.${name}`, () => step[name](page, ...args))
  }

  async function waitUntil(fn, timeout = 8000, label = 'condition') {
    const begin = Date.now()
    let last = null
    while (Date.now() - begin < timeout) {
      try {
        const value = await fn()
        if (value) return value
        last = value
      } catch (err) {
        if (err instanceof RendererStalled) throw err
        last = err
      }
      await sleep(150)
    }
    const reason = last instanceof Error ? last.message : String(last)
    throw new Error(`${label} did not become true in ${timeout}ms (${reason})`)
  }

  function openSessions() {
    return sessions.filter((s) => s.page && !s.page.isClosed())
  }

  function sessionFor(page) {
    return sessions.find((s) => s.page === page)
  }

  // drainBeacons returns the beacons one page recorded since the last call.
  // The page runtime reports reducer and renderer exceptions this way, so they
  // count even when the browser itself saw no page error.
  async function drainBeacons(session) {
    if (!session.page || session.page.isClosed()) return []
    let all = []
    try {
      all = await evaluate(session.page, () =>
        window.__gate && Array.isArray(window.__gate.beacons) ? window.__gate.beacons : []
      )
    } catch (err) {
      if (err instanceof RendererStalled) throw err
      return []
    }
    const fresh = all.slice(session.beaconSeen)
    session.beaconSeen = all.length
    return fresh.filter((b) => {
      if (version == null) return true
      return b.version == null || String(b.version) === String(version)
    })
  }

  function beaconText(beacon) {
    return beacon.message ? `beacon v${beacon.version ?? '?'}: ${beacon.message}` : 'beacon'
  }

  // assertClean reports browser console errors, page errors and runtime error
  // beacons that arrived since the last check. Reading it consumes them, so a
  // later check shows only what came after.
  async function assertClean(label) {
    const bad = []
    let suppressed = 0
    for (const session of sessions) {
      suppressed += session.suppressed || 0
      for (const entry of session.errors) {
        if (entry.consumed || entry.phase !== 'world') continue
        if (entry.kind === 'console' && noise(entry.text)) {
          entry.consumed = true
          continue
        }
        bad.push(`${session.label} ${entry.kind}: ${entry.text}`)
      }
      for (const beacon of await drainBeacons(session)) {
        bad.push(`${session.label} ${beaconText(beacon)}`)
      }
    }
    if (!bad.length) return
    for (const session of sessions) {
      for (const entry of session.errors) {
        if (!entry.consumed && entry.phase === 'world') entry.consumed = true
      }
    }
    const more = suppressed ? ` (+${suppressed} suppressed)` : ''
    throw new Error(`${label}: ${bad.length}${more} browser error(s): ${bad.slice(0, 5).join(' | ')}`)
  }

  async function shot(session, label) {
    if (!session.page || session.page.isClosed()) return null
    const file = path.join(runDir, `${session.label}-${label}.png`)
    try {
      await session.page.screenshot({ path: file })
      shots.push(path.basename(file))
      return path.basename(file)
    } catch {
      return null
    }
  }

  async function runCheck(name, fn) {
    const at = Date.now()
    try {
      const detail = await fn()
      checks.push({
        name,
        pass: true,
        detail: detail || 'ok',
        ms: Date.now() - at,
      })
      log(`PASS ${name}${detail ? `: ${detail}` : ''}`)
    } catch (err) {
      checks.push({
        name,
        pass: false,
        detail: err.message,
        ms: Date.now() - at,
      })
      log(`FAIL ${name}: ${err.message}`)
    }
  }

  function presence() {
    return Promise.all(
      openSessions().map(async (session) => ({
        label: session.label,
        visitor: await evaluate(session.page, () => (window.bd ? window.bd.visitor : '')),
        here: await evaluate(session.page, () => (window.bd ? window.bd.here() || [] : [])),
        host: await evaluate(session.page, () => !!(window.bd && window.bd.host())),
      }))
    )
  }

  async function hostCount() {
    let count = 0
    for (const session of openSessions()) {
      if (await evaluate(session.page, () => !!(window.bd && window.bd.host()))) count++
    }
    return count
  }

  function waitPresence(count, timeout = 15000) {
    return waitUntil(
      async () => {
        const rows = await presence()
        if (rows.length < count) return false
        const expected = rows
          .map((r) => r.visitor)
          .filter(Boolean)
          .sort()
        return rows.every((row) => {
          const list = Array.isArray(row.here) ? row.here : []
          return (
            list.length === count &&
            new Set(list).size === count &&
            expected.every((visitor) => list.includes(visitor))
          )
        })
      },
      timeout,
      `${count} visitors in every roster`
    )
  }

  function waitHosts(count, timeout = 10000) {
    return waitUntil(async () => (await hostCount()) === count, timeout, `${count} host`)
  }

  async function waitBodies() {
    if (!step.bodies) return
    for (const { page, label } of openSessions()) {
      await waitUntil(
        async () => {
          const roster = (await evaluate(page, () => window.bd.here())).sort()
          const drawn = await callStep('bodies', page)
          if (drawn.length !== roster.length || [...drawn].sort().some((id, i) => id !== roster[i])) {
            throw new Error(`drawn ${JSON.stringify(drawn)}, roster ${JSON.stringify(roster)}`)
          }
          return true
        },
        12000,
        `${label} draws one body per visitor in its roster`
      )
    }
  }

  async function signIn(page, account) {
    await page.goto(`${appUrl}/login`, { waitUntil: 'domcontentloaded' })
    await page.fill('#username', account.username)
    await page.fill('#password', account.password)
    await Promise.all([
      page.waitForURL((url) => url.origin === appUrl && url.pathname === '/', {
        timeout: 20000,
        waitUntil: 'domcontentloaded',
      }),
      page.click('form button[type=submit]'),
    ])
  }

  async function enterWorld(page) {
    const card = page.locator(`#world-${slug}`)
    await card.waitFor({ state: 'visible', timeout: 20000 })
    const button = card.locator('form button[type=submit]')
    await Promise.all([
      page.waitForURL((url) => url.origin === playUrl && url.pathname.startsWith(`/worlds/${slug}`), {
        timeout: 30000,
        waitUntil: 'domcontentloaded',
      }),
      button.click(),
    ])
  }

  async function waitWorldReady(page) {
    await page.waitForFunction(() => !!window.bd, null, { timeout: 20000 })
    await page.waitForFunction(() => !!document.getElementById('bd-journal'), null, {
      timeout: 10000,
    })
    const session = sessionFor(page)
    if (session) session.phase = 'world'
  }

  async function journalConf(page) {
    return evaluate(page, () => {
      const tag = document.getElementById('bd-journal')
      if (!tag) return {}
      try {
        return JSON.parse(tag.textContent || '{}')
      } catch {
        return {}
      }
    })
  }

  async function ensureProbeFeed(page, key) {
    await evaluate(page, (name) => {
      const feed = window.bd.journal(name)
      if (!feed.started)
        feed.start(
          (rows) => rows,
          () => {}
        )
    }, key)
  }

  async function probeAppend(page, key, token) {
    let last = null
    for (let attempt = 0; attempt < 3; attempt++) {
      const row = await evaluate(
        page,
        async ({ name, value }) => {
          const feed = window.bd.journal(name)
          if (!feed.started)
            feed.start(
              (rows) => rows,
              () => {}
            )
          const stored = await feed.append({ gate: value })
          return stored ? { id: stored.id, visitor: stored.visitor } : null
        },
        { name: key, value: token }
      )
      if (row) return row
      last = await evaluate(page, () =>
        window.__gate && window.__gate.refusals ? window.__gate.refusals.slice(-1)[0] : null
      )
      await sleep(400)
    }
    throw new Error(`journal append to ${key} was refused: ${JSON.stringify(last)}`)
  }

  async function probeSeen(page, key, token) {
    await ensureProbeFeed(page, key)
    return evaluate(
      page,
      ({ name, value }) => {
        const feed = window.bd.journal(name)
        return feed.rows.some((row) => row.payload && row.payload.gate === value)
      },
      { name: key, value: token }
    )
  }

  // hidePage makes document.hidden true and fires visibilitychange, the same
  // signal a hidden tab sends. Datastar closes the live stream and the live
  // script drops the host grant.
  async function hidePage(page) {
    await evaluate(page, () => {
      Object.defineProperty(document, 'hidden', {
        configurable: true,
        get: () => true,
      })
      Object.defineProperty(document, 'visibilityState', {
        configurable: true,
        get: () => 'hidden',
      })
      document.dispatchEvent(new Event('visibilitychange'))
    })
  }

  async function showPage(page) {
    if (!page || page.isClosed()) return
    await evaluate(page, () => {
      delete document.hidden
      delete document.visibilityState
      document.dispatchEvent(new Event('visibilitychange'))
    })
  }

  async function contextPage(context) {
    const page = await context.newPage()
    const note = (entry) => {
      const session = sessionFor(page)
      if (!session) return
      entry.phase = session.phase
      if (session.errors.length < 100) session.errors.push(entry)
      else session.suppressed++
    }
    page.on('pageerror', (err) => note({ kind: 'pageerror', text: err.message }))
    page.on('console', (msg) => {
      if (msg.type() !== 'error') return
      note({ kind: 'console', text: msg.text() })
    })
    return page
  }

  try {
    step = await import(pathToFileURL(stepPath).href)

    let chromium
    try {
      ;({ chromium } = await import('playwright'))
    } catch (err) {
      throw new Error(
        `cannot load playwright from e2e/node_modules. Run task e2e.install once. (${err.message})`
      )
    }

    browser = await chromium.launch({
      headless: !headful,
      args: ['--mute-audio', '--disable-dev-shm-usage'],
    })

    for (let i = 0; i < 2; i++) {
      const account = accounts[i]
      const context = await browser.newContext({
        viewport: { width: 1280, height: 800 },
        deviceScaleFactor: 1,
      })
      await context.addInitScript((recordHoldings) => {
        const gate = window.__gate || (window.__gate = { refusals: [], beacons: [], recording: false })
        if (gate.recording) return
        gate.recording = true
        if (recordHoldings) {
          // Capture the runtime read before page scripts can award or spend
          // anything. Restore the ordinary global as soon as it is assigned.
          Object.defineProperty(window, 'bd', {
            configurable: true,
            set(bd) {
              const mine = bd?.state?.mine
              if (mine && typeof mine === 'object' && !Array.isArray(mine)) {
                gate.initialHoldings = { ...mine }
              }
              Object.defineProperty(window, 'bd', {
                value: bd, configurable: true, enumerable: true, writable: true,
              })
            },
          })
        }
        const record = (url, body) => {
          try {
            if (!String(url).includes('/errors')) return
            const push = (text) => {
              let message = String(text).slice(0, 300)
              let version = null
              try {
                const parsed = JSON.parse(String(text))
                if (parsed && parsed.message) message = String(parsed.message)
                if (parsed && parsed.version != null) version = parsed.version
              } catch {}
              gate.beacons.push({ message, version })
            }
            if (body && typeof body.text === 'function')
              body.text().then(push, () => push('unreadable beacon'))
            else if (body) push(body)
            else push('beacon')
          } catch {}
        }
        const sendBeacon = navigator.sendBeacon && navigator.sendBeacon.bind(navigator)
        if (sendBeacon) {
          navigator.sendBeacon = (url, body) => {
            record(url, body)
            return sendBeacon(url, body)
          }
        }
        const originalFetch = window.fetch
        if (originalFetch) {
          window.fetch = (input, init) => {
            try {
              const url = typeof input === 'string' ? input : input && input.url
              if (url) record(url, init && init.body)
            } catch {}
            return originalFetch(input, init)
          }
        }
        document.addEventListener('beaverdream:journal-refused', (e) => {
          gate.refusals.push(e && e.detail ? e.detail : {})
        })
      }, i === 0 && Boolean(returning))

      const page = await contextPage(context)
      const session = {
        label: `visitor${i + 1}`,
        account,
        context,
        page,
        phase: 'app',
        errors: [],
        beaconSeen: 0,
        suppressed: 0,
      }
      sessions.push(session)
      await signIn(page, account)
      session.phase = 'world'
      await enterWorld(page)
      await waitWorldReady(page)
    }

    const lead = sessions[0]
    const ctx = {
      slug,
      appUrl,
      playUrl,
      key: probeKey,
      returning,
      refusals: (page) =>
        evaluate(page, () => (window.__gate && window.__gate.refusals ? window.__gate.refusals : [])),
      probeAppend: (page, token) => probeAppend(page, probeKey, token),
      probeSeen: (page, token) => probeSeen(page, probeKey, token),
    }

    if (probe) {
      const conf = await journalConf(lead.page)
      const def = conf.keys && conf.keys[probeKey]
      if (!def) {
        throw new Error(
          `E2E_PROBE_KEY=${probeKey} is not a declared journal key on the published page. ` +
            `Declared keys: ${Object.keys((conf && conf.keys) || {}).join(', ') || 'none'}.`
        )
      }
      if (def.latest) {
        throw new Error(
          `E2E_PROBE_KEY=${probeKey} is a latest feed. The probe refuses to overwrite a ` +
            `pose or another one-row-per-visitor key. Pick a declared key without latest.`
        )
      }
    }

    for (const session of sessions) {
      if (step.setup) await callStep('setup', session.page, ctx)
      await shot(session, 'load')
    }

    await runCheck('both pages load on the published version', async () => {
      const details = []
      for (const session of sessions) {
        const state = await evaluate(session.page, () => ({
          bd: !!window.bd,
          visitor: window.bd ? window.bd.visitor : '',
          here: window.bd ? window.bd.here() || [] : [],
          body: document.body ? document.body.innerText.length : 0,
          docVersion: document.documentElement.getAttribute('data-version'),
          ready: document.documentElement.getAttribute('data-e2e-ready'),
        }))
        if (!state.bd) throw new Error(`${session.label} has no window.bd`)
        if (!state.visitor) throw new Error(`${session.label} has no visitor id`)
        if (state.body < 20) throw new Error(`${session.label} body is nearly empty`)
        if (!state.here.includes(state.visitor)) {
          throw new Error(`${session.label} roster does not include its own visitor`)
        }
        if (version != null && String(state.docVersion) !== String(version)) {
          throw new Error(`${session.label} is on page version ${state.docVersion}, published ${version}`)
        }
        if (state.ready != null && state.ready !== '1') {
          throw new Error(`${session.label} data-e2e-ready is ${state.ready}, not 1`)
        }
        details.push(`${session.label} v${state.docVersion}`)
      }
      if (returning) {
        const { visitor, mine } = await evaluate(lead.page, () => ({
          visitor: window.bd.visitor,
          mine: window.__gate.initialHoldings,
        }))
        if (visitor !== returning.visitor) {
          throw new Error(`returning visitor: expected ${returning.visitor}, got ${visitor}`)
        }
        // The runtime also supplies zeroes for declared counters with no row.
        const saved = returning.holdings
        const keys = new Set([...Object.keys(mine ?? {}), ...Object.keys(saved)])
        for (const key of keys) {
          const amount = mine?.[key]
          const def = stateSchema[key]
          const stored = Object.hasOwn(saved, key) ? saved[key] : 0
          if (amount === stored) continue
          // A counter with no saved row does not accrue income.
          if (Object.hasOwn(saved, key) && def?.earn && Number.isSafeInteger(amount) &&
              amount > stored && amount <= (def.max || 1_000_000_000_000)) continue
          throw new Error(`returning ${visitor}: bd.state.mine[${key}] = ${amount}, DB holding = ${stored}`)
        }
        if (!mine) throw new Error(`returning ${visitor}: initial bd.state.mine is missing`)
        const holdings = `returning ${visitor}: initial bd.state.mine agrees with saved holdings and passive income caps`
        if (step.returning) {
          returningCheck = 'step.returning failed'
          await waitUntil(async () => (await callStep('returning', lead.page, ctx)) === true, 12000, 'step.returning')
          returningCheck = 'step.returning passed'
        }
        details.push(holdings)
      }
      details.push(`returning: ${returningCheck}`)
      return details.join(', ')
    })

    await runCheck('no startup page or console errors', async () => {
      await assertClean('startup')
      return 'page, console and beacon errors: 0'
    })

    await runCheck('rosters list both visitors exactly once', async () => {
      await waitPresence(2)
      const rows = await presence()
      const ids = new Set(rows.map((r) => r.visitor))
      if (ids.size !== 2) throw new Error(`expected 2 distinct visitors, saw ${ids.size}`)
      await waitBodies()
      return rows.map((r) => `${r.label}=${r.here.length}`).join(', ')
    })

    await runCheck('exactly one host', async () => {
      await waitHosts(1)
      const rows = await presence()
      return rows.map((r) => `${r.label}:${r.host ? 'host' : 'guest'}`).join(', ')
    })

    await runCheck('action A shows in B', async () => {
      const token = `gate-${runID}-a2b`
      const result = await callStep('act', lead.page, ctx, token)
      await waitUntil(() => callStep('seen', sessions[1].page, ctx, token, result), 12000, 'B sees A action')
      await assertClean('action A to B')
      await shot(lead, 'action-a')
      await shot(sessions[1], 'action-b')
      return String(typeof result === 'object' ? JSON.stringify(result) : result).slice(0, 200)
    })

    await runCheck('action B shows in A', async () => {
      const token = `gate-${runID}-b2a`
      const result = await callStep('act', sessions[1].page, ctx, token)
      await waitUntil(() => callStep('seen', lead.page, ctx, token, result), 12000, 'A sees B action')
      await assertClean('action B to A')
      await shot(sessions[1], 'action-b-reverse')
      await shot(lead, 'action-a-reverse')
      return String(typeof result === 'object' ? JSON.stringify(result) : result).slice(0, 200)
    })

    await runCheck('reload keeps the visitor and shared state', async () => {
      let snapshot = null
      let marker = null
      if (probe) {
        marker = `gate-${runID}-reload`
        await probeAppend(lead.page, probeKey, marker)
        await waitUntil(
          () => probeSeen(sessions[1].page, probeKey, marker),
          12000,
          'B sees the reload marker'
        )
      } else {
        snapshot = await callStep('snapshot', lead.page, ctx)
        if (snapshot == null) throw new Error('step.snapshot returned nothing')
      }
      const before = await evaluate(lead.page, () => window.bd.visitor)
      await lead.page.reload({ waitUntil: 'domcontentloaded' })
      await waitWorldReady(lead.page)
      if (step.setup) await callStep('setup', lead.page, ctx)
      if (marker) {
        await waitUntil(() => probeSeen(lead.page, probeKey, marker), 15000, 'marker after reload')
      } else {
        await waitUntil(() => callStep('restored', lead.page, snapshot), 12000, 'step state after reload')
      }
      const after = await evaluate(lead.page, () => window.bd.visitor)
      if (after !== before) throw new Error('visitor id changed across reload')
      await waitPresence(2, 15000)
      await waitBodies()
      await waitHosts(1)
      await assertClean('reload')
      await shot(lead, 'reload')
      return marker ? `marker ${marker} survived` : 'step snapshot survived'
    })

    await runCheck('hiding the host hands off', async () => {
      await waitHosts(1)
      const rows = await presence()
      const hostRow = rows.find((r) => r.host)
      if (!hostRow) throw new Error('no host to hide')
      const host = sessions.find((s) => s.label === hostRow.label)
      let gapStart = 0
      let nextLabel = ''
      try {
        await hidePage(host.page)
        await waitUntil(
          () => evaluate(host.page, () => !(window.bd && window.bd.host())),
          3000,
          'hidden page drops its grant'
        )
        gapStart = Date.now()
        const next = await waitUntil(
          async () => {
            const list = await presence()
            return list.filter((r) => r.label !== host.label).find((r) => r.host) || false
          },
          10000,
          'another page takes the host'
        )
        nextLabel = next.label
        if (step.handoff) {
          const nextSession = sessions.find((s) => s.label === next.label)
          await waitUntil(
            () => callStep('handoff', nextSession.page, ctx),
            9000,
            'step actor progress on the new host'
          )
        }
      } finally {
        await showPage(host.page).catch(() => {})
      }
      await waitPresence(2, 15000)
      await waitHosts(1)
      await assertClean('host handoff')
      await shot(host, 'host-hidden-then-shown')
      const gap = gapStart ? `${Date.now() - gapStart}ms no-host gap` : 'no gap sampled'
      return `${host.label} -> ${nextLabel || 'next host'}, ${gap}`
    })

    await runCheck('a visitor who leaves is not drawn', async () => {
      await waitHosts(1)
      const rows = await presence()
      const hostRow = rows.find((r) => r.host)
      if (!hostRow) throw new Error('no host before the leave test')
      const leavingRow = rows.find((r) => r.label !== hostRow.label)
      if (!leavingRow) throw new Error('no non-host visitor to close')
      const leaving = sessions.find((s) => s.label === leavingRow.label)
      const host = sessions.find((s) => s.label === hostRow.label)
      const visitor = leavingRow.visitor
      const began = Date.now()
      await rendererCall(`${leaving.label} context close`, () => leaving.context.close())
      await waitUntil(
        async () => {
          const list = await presence()
          return list.length === 1 && list.every((r) => !r.here.includes(visitor))
        },
        40000,
        'the departed visitor left every roster'
      )
      const seconds = ((Date.now() - began) / 1000).toFixed(1)
      await waitHosts(1)
      let body = 'roster only'
      if (step.left) {
        await waitUntil(() => callStep('left', host.page, visitor), 12000, 'step body removal')
        body = 'body removed'
      }
      if (step.bodies) {
        await waitBodies()
        body = 'bodies match roster'
      }
      await assertClean('leave')
      await shot(host, 'after-leave')
      return `${leaving.label} left, ${visitor.slice(0, 8)} gone after ${seconds}s, ${body}`
    })

    await runCheck('no unexpected errors through the end', async () => {
      await assertClean('end')
      return 'page, console and beacon errors: 0'
    })
  } catch (err) {
    runError = err.stack || err.message
    log(`FAIL run: ${err.message}`)
  } finally {
    if (browser) {
      try {
        // Closing the browser also closes its contexts. Chromium has a
        // kill fallback if graceful browser shutdown stalls.
        await browser.close()
      } catch {}
    }
  }

  const passed = checks.filter((c) => c.pass).length
  const failed = checks.length - passed
  const ok = !runError && checks.length === TOTAL && failed === 0
  if (!runError && checks.length !== TOTAL) {
    runError = `gate ran ${checks.length} of ${TOTAL} checks`
  }
  const leaveLabel = step?.bodies || step?.left ? 'body hook' : 'roster only'

  for (const [dir, prefix] of [
    [runDir, ''],
    [path.join(runDir, 'logs'), 'logs/'],
  ]) {
    for (const file of await fs.readdir(dir).catch(() => [])) {
      if (!file.endsWith('.log')) continue
      const name = `${prefix}${file}`
      if (!logs.includes(name)) logs.push(name)
    }
  }

  const result = {
    slug,
    step: path.basename(stepPath),
    stepPath,
    probe,
    candidateDir,
    coverage,
    leave: leaveLabel,
    version,
    worldDb: worldDb || null,
    returning,
    returningCheck,
    appUrl,
    playUrl,
    visitors: sessions.length,
    runDir,
    startedAt: new Date(startedAt).toISOString(),
    seconds: Math.round((Date.now() - startedAt) / 100) / 10,
    total: TOTAL,
    passed,
    failed,
    runError,
    publishWarnings,
    checks,
    errors: sessions.map((s) => ({
      label: s.label,
      errors: s.errors,
      suppressed: s.suppressed,
    })),
    screenshots: shots,
    logs,
  }
  await fs.writeFile(resultPath, JSON.stringify(result, null, 2))

  const lines = []
  lines.push(`# Gate: ${slug}`)
  lines.push('')
  lines.push(`- run: ${runID}`)
  lines.push(`- step: ${path.basename(stepPath)}`)
  lines.push(`- coverage: ${coverage}${probe ? ` (key ${probeKey})` : ''}`)
  lines.push(`- start: ${worldDb ? `continuity from ${worldDb}` : 'fresh seed'}`)
  lines.push(`- returning: ${returningCheck}`)
  lines.push(`- leave check: ${leaveLabel}`)
  lines.push(`- app: ${appUrl}`)
  lines.push(`- world: ${playUrl}/worlds/${slug}/`)
  lines.push(`- published version: ${version ?? 'not checked'}`)
  lines.push(`- visitors: ${sessions.length}`)
  lines.push(`- result: ${ok ? 'pass' : 'fail'} (${passed}/${TOTAL} checks passed)`)
  lines.push('')
  if (publishWarnings.length) {
    lines.push('## Publish warnings')
    lines.push('')
    for (const warning of publishWarnings) lines.push(`- ${warning}`)
    lines.push('')
  }
  lines.push('| check | result | detail |')
  lines.push('| --- | --- | --- |')
  for (const check of checks) {
    const detail = String(check.detail || '')
      .replace(/\|/g, '/')
      .replace(/\n/g, ' ')
      .slice(0, 240)
    lines.push(`| ${check.name} | ${check.pass ? 'pass' : 'fail'} | ${detail} |`)
  }
  lines.push('')
  if (runError) {
    lines.push('## Run failure')
    lines.push('')
    lines.push('```')
    lines.push(String(runError).split('\n').slice(0, 20).join('\n'))
    lines.push('```')
    lines.push('')
  }
  lines.push('## Artifacts')
  lines.push('')
  for (const file of shots) lines.push(`- [${file}](./${file})`)
  for (const file of logs) lines.push(`- [${file}](./${file})`)
  if (!shots.length && !logs.length) lines.push('- none')
  lines.push('')
  lines.push('## Browser errors')
  lines.push('')
  for (const session of sessions) {
    const world = session.errors.filter((e) => e.phase === 'world')
    lines.push(`### ${session.label}`)
    lines.push('')
    if (!world.length) lines.push('- none')
    else for (const entry of world) lines.push(`- ${entry.kind}: ${entry.text}`)
    if (session.suppressed) lines.push(`- ${session.suppressed} further errors suppressed`)
    lines.push('')
  }
  await fs.writeFile(reportPath, lines.join('\n'))

  return result
}
