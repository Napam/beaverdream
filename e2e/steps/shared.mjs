// Step for e2e/fixtures/shared: the fixture's own visible buttons.
//
// Each visitor stamps the board and walks. Both changes must appear in the
// other context's DOM. The handoff check reads the groundskeeper's position.
const WAIT = 20000

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))

async function board(page) {
  return (await page.locator('#board').innerText()).trim()
}

async function visitorId(page) {
  return page.evaluate(() => window.bd.visitor)
}

async function marker(page, visitor) {
  return page.evaluate((id) => {
    const el = [...document.querySelectorAll('[data-visitor]')].find((node) => node.dataset.visitor === id)
    return el ? { x: Number(el.dataset.x), y: Number(el.dataset.y) } : null
  }, visitor)
}

async function actor(page) {
  return page.evaluate(() => {
    const el = document.getElementById('actor')
    if (!el || el.hidden) return null
    return { x: Number(el.dataset.x), y: Number(el.dataset.y) }
  })
}

export async function setup(page) {
  await page.waitForFunction(() => document.body.dataset.sharedReady === '1', null, {
    timeout: WAIT,
  })
  const me = await visitorId(page)
  await page.waitForFunction(
    (id) => [...document.querySelectorAll('[data-visitor]')].some((node) => node.dataset.visitor === id),
    me,
    { timeout: WAIT }
  )
}

export async function act(page) {
  const oldMark = await board(page)
  await page.locator('#stamp').click()
  await page.waitForFunction((old) => document.getElementById('board').textContent.trim() !== old, oldMark, {
    timeout: 10000,
  })
  const mark = await board(page)

  const me = await visitorId(page)
  const before = await marker(page, me)
  if (!before) throw new Error('the acting page has no marker for its own visitor')
  await page.locator('#walk').click()
  await page.waitForFunction(
    ({ id, x, y }) => {
      const el = [...document.querySelectorAll('[data-visitor]')].find((node) => node.dataset.visitor === id)
      return !!el && (Number(el.dataset.x) !== x || Number(el.dataset.y) !== y)
    },
    { id: me, x: before.x, y: before.y },
    { timeout: 8000 }
  )
  const { x, y } = await marker(page, me)
  return { mark, visitor: me, x, y }
}

export async function seen(page, ctx, token, result) {
  if ((await board(page)) !== result.mark) return false
  const now = await marker(page, result.visitor)
  return !!now && Math.abs(now.x - result.x) <= 1 && Math.abs(now.y - result.y) <= 1
}

export async function snapshot(page) {
  return { board: await board(page) }
}

export async function restored(page, snap) {
  return (await board(page)) === snap.board
}

// handoff runs on the page that just took the host grant. The shared actor
// must keep moving there, which fails if the new host only draws a peer.
export async function handoff(page) {
  const first = await actor(page)
  if (!first) return false
  const deadline = Date.now() + 6000
  while (Date.now() < deadline) {
    await sleep(400)
    const next = await actor(page)
    if (next && (Math.abs(next.x - first.x) >= 2 || Math.abs(next.y - first.y) >= 2)) {
      return true
    }
  }
  return false
}

export async function bodies(page) {
  return page.locator('[data-visitor]:visible').evaluateAll((nodes) => nodes.map((node) => node.dataset.visitor))
}
