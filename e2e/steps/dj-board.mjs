// Step for the dj-board world: a real shared action on the booth.
//
// The page starts behind a sound gate. Entering the club builds the audio
// graph and reveals the booth. The plus button changes the shared BPM, which
// every page folds from the booth journal, so B's readout changing is the
// proof that the action travelled.
export const name = 'dj-board booth bpm'

async function enterClub(page) {
  await page.waitForFunction(() => !!window.bd, null, { timeout: 20000 })
  await page.click('#enterBtn')
  await page.waitForFunction(
    () => getComputedStyle(document.getElementById('gate')).display === 'none',
    null,
    { timeout: 20000 }
  )
  // A reload restores bd.save('djing') and enter() opens the booth itself, so
  // the booth button is already gone.
  const djing = await page.evaluate(() => document.body.classList.contains('djing'))
  if (!djing) await page.click('#boothBtn')
  await page.waitForFunction(() => document.body.classList.contains('djing'), null, { timeout: 10000 })
  for (let i = 0; i < 5; i++) {
    if (!(await page.locator('#coach').isVisible())) break
    await page.click('#coachNext')
  }
  await page.waitForFunction(() => document.getElementById('coach').hidden, null, { timeout: 10000 })
  await page.waitForFunction(() => window.bd.journal('booth').loaded, null, { timeout: 10000 })
}

export async function setup(page) {
  await enterClub(page)
}

async function bpm(page) {
  return page.evaluate(() => document.getElementById('bpmVal').textContent.trim())
}

export async function act(page, ctx, token) {
  const before = await bpm(page)
  await page.click('#bpmUp')
  await page.waitForFunction(
    (old) => document.getElementById('bpmVal').textContent.trim() !== old,
    before,
    { timeout: 5000 }
  )
  const after = await bpm(page)
  return { token, before, after }
}

export async function seen(page, ctx, token, result) {
  return (await bpm(page)) === result.after
}

export async function snapshot(page) {
  return { bpm: await bpm(page) }
}

export async function restored(page, snap) {
  return (await bpm(page)) === snap.bpm
}

// left checks the page's own draw list, not only the server roster. dj-board
// folds moves rows and prunes a visitor after 25 s without a row, so this can
// lag the roster by a few seconds. The floor count must match bd.here().
export async function left(page, visitorId) {
  const deadline = Date.now() + 8000
  while (Date.now() < deadline) {
    const ok = await page.evaluate(() => {
      const text = document.getElementById('npFloor')
      const count = text ? parseInt(text.textContent, 10) : NaN
      return Number.isFinite(count) && count === window.bd.here().length
    })
    if (ok) return true
    await new Promise((resolve) => setTimeout(resolve, 250))
  }
  return false
}
