// Starts an isolated local world, publishes a page into it, then hands two
// browsers to e2e/gate.mjs.
//
//   node e2e/run.mjs
//
// Environment:
//   E2E_CANDIDATE  candidate folder, absolute or relative to the repo root;
//                  defaults to the built-in fixture e2e/fixtures/shared
//   E2E_SLUG       world slug; defaults to the candidate folder basename
//   E2E_STEP       explicit step module; otherwise the candidate's steps.mjs,
//                  then e2e/steps/<slug>.mjs, then the transport probe
//   E2E_PROBE_KEY  journal key for a transport-only run; it must be declared
//                  in the candidate's journal_schema.json and must not be a
//                  latest feed
//   E2E_WORLD_DB   copied world .db to start from instead of an empty world;
//                  E2E_SLUG is required with it
//   E2E_VISITOR    returning visitor id to use with E2E_WORLD_DB
//   E2E_KEEP=1     leave the local servers running after the browser gate
//   HEADFUL=1      visible browser windows
//
// Every run gets tmp/e2e/<slug>-<stamp>/ with its own registry, world files,
// static build, logs and report. Children get a short environment allowlist,
// so the repo's .env never reaches them. Nothing writes to web/static.
import fs from 'node:fs/promises'
import { createWriteStream, existsSync, readFileSync } from 'node:fs'
import net from 'node:net'
import path from 'node:path'
import { spawn } from 'node:child_process'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { gate } from './gate.mjs'
import { publishCandidate } from './publish.mjs'

const HERE = path.dirname(fileURLToPath(import.meta.url))
const REPO = findRepoRoot(HERE)
const TMP = path.join(REPO, 'tmp', 'e2e')
const CHECK_COUNT = 10

// BASE_ENV is the whole environment a child gets. Inheriting the parent would
// hand the server the repo's .env: provider keys, TLS paths and other hosts.
const BASE_ENV = {
  PATH: process.env.PATH || '/usr/bin:/bin',
  HOME: process.env.HOME || '',
  TMPDIR: process.env.TMPDIR || '',
  LANG: process.env.LANG || 'en_US.UTF-8',
}

const children = []
let cleanupPromise
let cleanupStarted = false

try {
  await main()
} catch (err) {
  console.error(`FAIL ${err.stack || err.message}`)
  process.exitCode = 1
}
if (!cleanupStarted) await exit(process.exitCode ?? 0)

async function main() {
  const candidateDir = resolveCandidate()
  const worldDb = resolveWorldDb()
  const slug = resolveSlug(candidateDir, worldDb)
  const headful = process.env.HEADFUL === '1'
  const run = {
    id: '',
    dir: '',
    slug,
    candidateDir,
    worldDb,
    visitor: (process.env.E2E_VISITOR || '').trim(),
    keep: process.env.E2E_KEEP === '1',
    headful,
    accounts: [],
    step: null,
    coverage: '',
    appUrl: '',
    playUrl: '',
    version: null,
    stages: [],
    result: null,
    failure: null,
  }

  // The run directory comes first, so an early validation failure still
  // leaves a report behind.
  await createRunDir(run)
  process.on('SIGINT', () => interrupt(run, 130))
  process.on('SIGTERM', () => interrupt(run, 143))

  try {
    await validate(run)
    await buildBinaries(run)
    await buildAssets(run)
    await prepareData(run)
    await startMock(run)
    await startApp(run)
    await publish(run)
    run.result = await gate({
      runDir: run.dir,
      slug: run.slug,
      appUrl: run.appUrl,
      playUrl: run.playUrl,
      accounts: run.accounts,
      candidateDir: run.candidateDir,
      worldDb: run.worldDb,
      returning: run.returning,
      stateSchema: run.stateSchema,
      probeKey: run.step.key ?? null,
      version: run.version,
      headful: run.headful,
      coverage: run.coverage,
      publishWarnings: run.publishWarnings,
      stepPath: run.step.path,
    })
  } catch (err) {
    run.failure = err
    stage(run, 'run', false, err.message)
    console.error(`FAIL ${err.message}`)
  }

  if (cleanupStarted) return
  if (run.keep && run.result) {
    run.app.child.unref()
    run.mock.child.unref()
    console.log(`app: ${run.appUrl}`)
    console.log(`play: ${run.playUrl}/worlds/${run.slug}/`)
    console.log(`accounts: ${run.paths.accounts}`)
    console.log(
      `republish: ADMIN_TOKEN_PATH=${shellQuote(run.paths.token)} APP_URL=${run.appUrl} ` +
        `node ${shellQuote(path.join(HERE, 'publish.mjs'))} ${run.slug} ${shellQuote(run.candidateDir)}`
    )
    console.log(
      `stop: kill ${run.app.child.pid} ${run.mock.child.pid}; ` +
        `rm -f -- ${shellQuote(run.paths.accounts)} ${shellQuote(run.paths.token)}; ` +
        `rmdir -- ${shellQuote(path.dirname(run.paths.accounts))}`
    )
  } else {
    await cleanup(run)
  }
  if (!cleanupStarted) await finish(run)
}

// validate resolves the candidate and the step before the first expensive
// step, so a mistaken path fails in a second.
async function validate(run) {
  const info = await fs.stat(run.candidateDir).catch(() => null)
  if (!info || !info.isDirectory()) {
    throw new Error(
      `candidate folder ${run.candidateDir} does not exist. create e2e/fixtures/shared or set E2E_CANDIDATE.`
    )
  }
  if (run.worldDb) {
    const dbInfo = await fs.stat(run.worldDb).catch(() => null)
    if (!dbInfo || !dbInfo.isFile()) {
      throw new Error(`E2E_WORLD_DB ${run.worldDb} is not a file`)
    }
  } else if (run.visitor) {
    throw new Error('E2E_VISITOR requires E2E_WORLD_DB')
  }
  if (!existsSync(path.join(HERE, 'node_modules', 'playwright'))) {
    throw new Error(
      `${path.join(HERE, 'node_modules', 'playwright')} is missing. run task e2e.install once; it does not download a browser during a run.`
    )
  }
  run.step = await resolveStep(run)
  run.coverage = run.step.probe ? 'transport only' : isFixture(run) ? 'fixture' : 'world ui'
  const source = run.worldDb ? `continuity from ${path.basename(run.worldDb)}` : 'fresh world'
  stage(run, 'validate', true, `${run.slug} ${run.coverage}, ${source}`)
}

async function resolveStep(run) {
  const explicit = process.env.E2E_STEP
  if (explicit) {
    const file = path.resolve(REPO, explicit)
    await requireStep(file)
    return { path: file, probe: false, source: 'E2E_STEP' }
  }
  const inCandidate = path.join(run.candidateDir, 'steps.mjs')
  if (existsSync(inCandidate)) {
    await requireStep(inCandidate)
    return { path: inCandidate, probe: false, source: 'candidate steps.mjs' }
  }
  const inRepo = path.join(REPO, 'e2e', 'steps', `${run.slug}.mjs`)
  if (existsSync(inRepo)) {
    await requireStep(inRepo)
    return { path: inRepo, probe: false, source: `e2e/steps/${run.slug}.mjs` }
  }
  const probeKey = (process.env.E2E_PROBE_KEY || '').trim()
  if (probeKey) {
    requireProbeKey(run.candidateDir, probeKey)
    return { path: path.join(HERE, 'steps', 'default.mjs'), probe: true, source: 'transport probe', key: probeKey }
  }
  throw new Error(
    [
      `no step for ${run.slug}.`,
      'add one in this order:',
      '  1. E2E_STEP=/abs/step.mjs',
      `  2. ${path.join(run.candidateDir, 'steps.mjs')}`,
      `  3. e2e/steps/${run.slug}.mjs`,
      '  4. transport only: E2E_PROBE_KEY=<declared non-latest journal key>',
    ].join('\n')
  )
}

// requireStep loads the module and checks the hooks the gate calls. A real
// step must also prove reloaded state; the probe helper covers transport.
async function requireStep(file) {
  if (!existsSync(file)) throw new Error(`step ${file} does not exist`)
  const mod = await import(pathToFileURL(file).href)
  const missing = []
  if (typeof mod.act !== 'function') missing.push('act(page, ctx, token)')
  if (typeof mod.seen !== 'function') missing.push('seen(page, ctx, token, result)')
  if (typeof mod.snapshot !== 'function') missing.push('snapshot(page, ctx)')
  if (typeof mod.restored !== 'function') missing.push('restored(page, snapshot)')
  if ('returning' in mod && typeof mod.returning !== 'function') {
    throw new Error(`${file}: returning(page, ctx) must be a function`)
  }
  if (missing.length) {
    throw new Error(
      `${file} is missing required exports: ${missing.join(', ')}. ` +
        'a real step proves both directions and the reloaded state; use E2E_PROBE_KEY only for transport mode.'
    )
  }
}

// requireProbeKey refuses a latest feed: the probe appends rows, and a latest
// feed would overwrite the page's saved pose or slot.
function requireProbeKey(candidateDir, key) {
  const schemaFile = path.join(candidateDir, 'journal_schema.json')
  let schema
  try {
    schema = JSON.parse(requireText(schemaFile))
  } catch (err) {
    throw new Error(`E2E_PROBE_KEY needs ${schemaFile} as a JSON list: ${err.message}`)
  }
  if (!Array.isArray(schema)) {
    throw new Error(`${schemaFile} must be a JSON list of keys`)
  }
  const declared = schema.find((entry) => entry && entry.name === key)
  if (!declared) {
    throw new Error(`E2E_PROBE_KEY=${key} is not declared in ${schemaFile}`)
  }
  if (declared.latest === true) {
    throw new Error(`E2E_PROBE_KEY=${key} is a latest feed; the probe needs an append-only key`)
  }
}

async function createRunDir(run) {
  await fs.mkdir(TMP, { recursive: true })
  const stamp = new Date().toISOString().replace(/[:.]/g, '-')
  for (let attempt = 0; attempt < 20; attempt++) {
    const id = `${run.slug}-${stamp}${attempt === 0 ? '' : `-${attempt}`}`
    const dir = path.join(TMP, id)
    try {
      // Non-recursive: mkdir fails on an existing path, so two simultaneous
      // runs can never share a directory.
      await fs.mkdir(dir)
      run.id = id
      run.dir = dir
      await fs.mkdir(path.join(dir, 'logs'))
      return
    } catch (err) {
      if (err.code !== 'EEXIST') throw err
    }
  }
  throw new Error(`could not create an exclusive run directory under ${TMP}`)
}

async function buildBinaries(run) {
  const log = path.join(run.dir, 'logs', 'build.log')
  await runCmd(
    'go',
    ['build', '-tags', 'noembed', '-o', run.dir, './cmd/serve', './e2e/seed', './cmd/mockllm'],
    { cwd: REPO, log }
  )
  stage(run, 'build binaries', true, 'serve, seed, mockllm')
}

// buildAssets reproduces the web build with an absolute outdir, so the run
// owns its static tree and no two runs touch web/static.
async function buildAssets(run) {
  const web = path.join(REPO, 'web')
  const staticDir = path.join(run.dir, 'web', 'static')
  await fs.mkdir(staticDir, { recursive: true })
  const webEnv = { ...BASE_ENV, OUTDIR: staticDir }
  await runCmd('bun', ['run', 'build.ts'], {
    cwd: web,
    env: webEnv,
    log: path.join(run.dir, 'logs', 'web.log'),
  })
  await runCmd(
    'bunx',
    [
      'tailwindcss',
      '-i',
      'tailwind.css',
      '-o',
      path.join(staticDir, 'tailwind.css'),
      '--minify',
      '--cwd',
      '.',
    ],
    { cwd: web, env: BASE_ENV, log: path.join(run.dir, 'logs', 'tailwind.log') }
  )
  stage(run, 'build assets', true, 'web/static built into the run')
}

// prepareData links the migration tree into the run directory, then seeds a
// fresh registry and world. The app runs from the same directory.
async function prepareData(run) {
  const db = path.join(run.dir, 'db')
  await fs.symlink(path.relative(run.dir, path.join(REPO, 'db')), db, 'dir')

  const data = path.join(run.dir, 'data')
  const worlds = path.join(data, 'worlds')
  await fs.mkdir(worlds, { recursive: true })
  run.paths = {
    registry: path.join(data, 'registry.db'),
    worlds,
    accounts: path.join(run.dir, 'creds', 'accounts.json'),
    token: path.join(run.dir, 'creds', 'admin_token'),
    password: `e2e-${randomToken()}`,
  }
  const env = {
    ...BASE_ENV,
    REGISTRY_PATH: run.paths.registry,
    WORLDS_DIR: run.paths.worlds,
    ADMIN_PASSWORD: run.paths.password,
    WORLD_SLUG: run.slug,
    WORLD_DB: run.worldDb,
    WORLD_VISITOR: run.visitor,
    RETURNING_PATH: path.join(run.dir, 'returning.json'),
    ACCOUNTS_PATH: run.paths.accounts,
    ADMIN_TOKEN_PATH: run.paths.token,
  }
  await runCmd(path.join(run.dir, 'seed'), [], {
    cwd: run.dir,
    env,
    log: path.join(run.dir, 'logs', 'seed.log'),
  })
  run.accounts = JSON.parse(await fs.readFile(run.paths.accounts, 'utf8'))
  if (run.worldDb) run.returning = JSON.parse(await fs.readFile(env.RETURNING_PATH, 'utf8'))
  const source = run.worldDb ? `continuity from ${path.basename(run.worldDb)}` : `world ${run.slug}`
  stage(run, 'seed', true, `${run.accounts.length} visitors, ${source}`)
}

async function startMock(run) {
  run.mockPort = await freePort([])
  run.mock = await startChild(path.join(run.dir, 'mockllm'), ['-addr', `127.0.0.1:${run.mockPort}`], {
    cwd: run.dir,
    env: BASE_ENV,
    log: path.join(run.dir, 'logs', 'mockllm.log'),
    detached: run.keep,
  })
  await waitFor(`http://127.0.0.1:${run.mockPort}/v1/models`, {
    entry: run.mock,
    label: 'mockllm',
  })
  stage(run, 'mockllm', true, `127.0.0.1:${run.mockPort}`)
}

// startApp retries a bounded number of times on a lost port race, because a
// port that was free a moment ago can be taken before the server binds it.
async function startApp(run) {
  let lastErr = null
  for (let attempt = 1; attempt <= 4; attempt++) {
    const appPort = await freePort([])
    const playPort = await freePort([appPort])
    run.appPort = appPort
    run.playPort = playPort
    run.appUrl = `http://127.0.0.1:${appPort}`
    run.playUrl = `http://127.0.0.1:${playPort}`
    const env = appEnv(run)
    run.app = await startChild(path.join(run.dir, 'serve'), [], {
      cwd: run.dir,
      env,
      log: path.join(run.dir, 'logs', 'server.log'),
      detached: run.keep,
    })
    try {
      await waitFor(`${run.appUrl}/login`, {
        entry: run.app,
        label: 'app login',
        timeout: 60000,
      })
      await waitFor(`${run.playUrl}/`, {
        entry: run.app,
        label: 'play origin',
        timeout: 30000,
      })
      stage(run, 'server', true, `${run.appUrl} and ${run.playUrl}`)
      return
    } catch (err) {
      lastErr = err
      await stopChild(run.app)
      writeLine(path.join(run.dir, 'logs', 'server.log'), `\n[attempt ${attempt} failed: ${err.message}]\n`)
    }
  }
  throw new Error(`the server did not start after 4 attempts: ${lastErr.message}`)
}

function appEnv(run) {
  return {
    ...BASE_ENV,
    HOST: '127.0.0.1',
    APP_PORT: String(run.appPort),
    PLAY_PORT: String(run.playPort),
    APP_URL: run.appUrl,
    PLAY_URL: run.playUrl,
    REGISTRY_PATH: run.paths.registry,
    WORLDS_DIR: run.paths.worlds,
    ADMIN_PASSWORD: run.paths.password,
    OPENAI_BASE_URL: `http://127.0.0.1:${run.mockPort}/v1`,
    OPENAI_MODEL: 'mock-model',
    WORLD_IDLE_TIMEOUT: '0',
    DISABLE_ALERT_REPAIRS: '1',
  }
}

async function publish(run) {
  const token = (await fs.readFile(run.paths.token, 'utf8')).trim()
  const result = await publishCandidate({
    candidateDir: run.candidateDir,
    slug: run.slug,
    appUrl: run.appUrl,
    token,
  })
  run.version = result.version
  run.stateSchema = result.publish.state_schema
  if (run.returning) {
    run.returning.holdings = Object.fromEntries(
      Object.entries(run.returning.holdings).filter(([key]) => {
        const def = run.stateSchema[key]
        return def?.op === 'counter' && def.scope === 'visitor'
      })
    )
  }
  run.publishWarnings = [...(result.dry.warnings || []), ...(result.publish.warnings || [])]
  for (const warning of result.dry.warnings || []) console.log(`warning (dry run): ${warning}`)
  for (const warning of result.publish.warnings || []) console.log(`warning: ${warning}`)
  stage(run, 'publish', true, `dry run ok, version ${result.version}`)
}

async function finish(run) {
  const reportPath = path.join(run.dir, 'report.md')
  if (!run.result) await reportSetupFailure(run, reportPath)

  const { checks, passed, runError } = run.result ?? { checks: [], passed: 0 }
  const ok = checks.length === CHECK_COUNT && passed === CHECK_COUNT && !runError
  const suffix = run.coverage === 'transport only' ? '  (transport only)' : ''
  console.log(`${ok ? 'PASS' : 'FAIL'} ${passed}/${CHECK_COUNT}  ${rel(reportPath)}${suffix}`)
  if (runError) console.log(`run: ${runError.split('\n')[0]}`)
  const failed = checks.filter((check) => !check.pass).map((check) => check.name)
  if (failed.length) console.log(`failed checks: ${failed.join(', ')}`)
  process.exitCode = ok ? 0 : 1
}

// Before the browser gate starts, only the setup stages are available.
async function reportSetupFailure(run, reportPath) {
  const summary = {
    runId: run.id,
    runDir: run.dir,
    slug: run.slug,
    candidate: run.candidateDir,
    worldDb: run.worldDb || null,
    step: run.step ? run.step.path : null,
    stepSource: run.step ? run.step.source : null,
    coverage: run.coverage,
    appUrl: run.appUrl,
    playUrl: run.playUrl,
    version: run.version,
    stages: run.stages,
    checks: [],
    screenshots: [],
    passed: 0,
    failed: 0,
    failure: run.failure ? run.failure.message : null,
  }
  await fs.writeFile(path.join(run.dir, 'result.json'), JSON.stringify(summary, null, 2) + '\n')

  const lines = []
  lines.push(`# e2e: ${run.slug}`, '')
  lines.push(`- run: ${run.id}`)
  lines.push(`- coverage: ${run.coverage || 'unknown'}`)
  lines.push(`- candidate: ${run.candidateDir}`)
  lines.push(`- start: ${run.worldDb ? `continuity from ${run.worldDb}` : 'fresh seed'}`)
  lines.push(`- step: ${summary.stepSource || 'none'}`)
  lines.push(`- app: ${run.appUrl || 'not started'}`)
  lines.push(`- play: ${run.playUrl || 'not started'}`)
  lines.push(`- published version: ${run.version ?? 'none'}`)
  lines.push('- result: fail before browser checks')
  lines.push('')
  lines.push('## Stages', '')
  lines.push('| stage | result | detail |')
  lines.push('| --- | --- | --- |')
  for (const entry of run.stages) {
    lines.push(`| ${entry.name} | ${entry.ok ? 'pass' : 'fail'} | ${cell(entry.detail)} |`)
  }
  lines.push('')
  lines.push('## Artifacts', '')
  lines.push(`- logs: [logs/](./logs/)`)
  if (run.failure) {
    lines.push('', '## Failure', '', '```', run.failure.message, '```')
  }
  lines.push('')
  await fs.writeFile(reportPath, lines.join('\n'))
}

function cell(value) {
  return String(value || '')
    .replace(/\|/g, '/')
    .replace(/\n/g, ' ')
    .slice(0, 240)
}

function stage(run, name, ok, detail) {
  run.stages.push({ name, ok, detail })
}

// ---- children and ports ----

async function startChild(cmd, args, { cwd, env, log, detached }) {
  const file = await fs.open(log, 'a')
  try {
    const child = spawn(cmd, args, { cwd, env, detached, stdio: ['ignore', file.fd, file.fd] })
    const entry = { child }
    children.push(entry)
    child.on('error', (err) => {
      entry.error = err
    })
    child.on('exit', (code, signal) => {
      entry.exited = { code, signal }
    })
    return entry
  } finally {
    await file.close()
  }
}

async function stopChild(entry) {
  if (!entry || !entry.child) return
  const child = entry.child
  if (entry.error || entry.exited || child.exitCode !== null || child.signalCode) return
  child.kill('SIGTERM')
  await waitForExit(child, 3000)
  if (child.exitCode === null && !child.signalCode) {
    child.kill('SIGKILL')
    await waitForExit(child, 2000)
  }
}

function waitForExit(child, ms) {
  return new Promise((resolve) => {
    function done() {
      clearTimeout(timer)
      child.off('exit', done)
      resolve()
    }
    const timer = setTimeout(done, ms)
    child.once('exit', done)
  })
}

function cleanup(run) {
  return (cleanupPromise ??= (async () => {
    for (const entry of children) await stopChild(entry)
    // Credentials are temporary; the logs, report and screenshots stay.
    if (run.paths) {
      await fs.rm(run.paths.accounts, { force: true }).catch(() => {})
      await fs.rm(run.paths.token, { force: true }).catch(() => {})
      await fs.rmdir(path.dirname(run.paths.accounts)).catch(() => {})
    }
  })())
}

function interrupt(run, code) {
  if (cleanupStarted) return
  cleanupStarted = true
  console.error('\ninterrupted')
  for (const entry of children) entry.child.kill('SIGTERM')
  cleanup(run)
    .then(() => finish(run))
    .finally(() => exit(code))
}

async function exit(code) {
  // The report and owned resources are finished. Flush the verdict and exit
  // even if an imported step left a timer or other handle behind.
  await Promise.all(
    [process.stdout, process.stderr].map((stream) => new Promise((resolve) => stream.write('', resolve)))
  )
  process.exit(code)
}

async function waitFor(url, { entry, label, timeout = 20000, interval = 150 }) {
  const deadline = Date.now() + timeout
  let lastErr = null
  while (Date.now() < deadline) {
    if (entry?.error) {
      throw new Error(`${label} could not start: ${entry.error.message}`)
    }
    if (entry?.exited) {
      throw new Error(`${label} exited with ${entry.exited.code ?? entry.exited.signal} before answering`)
    }
    try {
      const res = await fetch(url, { signal: AbortSignal.timeout(2000), redirect: 'manual' })
      if (res.status < 500) return res
      lastErr = new Error(`HTTP ${res.status}`)
    } catch (err) {
      lastErr = err
    }
    await delay(interval)
  }
  throw new Error(`${label} did not answer at ${url} within ${timeout}ms: ${lastErr?.message || ''}`)
}

// freePort asks the kernel for an unused loopback port, then closes it. A
// simultaneous run can still win the race, which startApp retries.
async function freePort(exclude) {
  for (let attempt = 0; attempt < 20; attempt++) {
    const server = net.createServer()
    await new Promise((resolve, reject) => {
      server.once('error', reject)
      server.listen(0, '127.0.0.1', resolve)
    })
    const { port } = server.address()
    await new Promise((resolve) => server.close(resolve))
    if (!exclude.includes(port)) return port
  }
  throw new Error('could not find a free loopback port')
}

// ---- commands ----

async function runCmd(cmd, args, { cwd, env = BASE_ENV, log }) {
  const chunks = []
  const child = spawn(cmd, args, { cwd, env, stdio: ['ignore', 'pipe', 'pipe'] })
  child.stdout.on('data', (chunk) => chunks.push(chunk))
  child.stderr.on('data', (chunk) => chunks.push(chunk))
  const timeout = setTimeout(() => child.kill('SIGKILL'), 5 * 60 * 1000)
  let code
  try {
    code = await new Promise((resolve, reject) => {
      child.on('error', reject)
      child.on('exit', (exitCode, signal) => resolve(exitCode ?? `signal ${signal}`))
    })
  } finally {
    clearTimeout(timeout)
  }
  const text = Buffer.concat(chunks).toString()
  if (log) await fs.writeFile(log, text)
  if (code !== 0) {
    throw new Error(`${cmd} ${args.join(' ')} failed (${code})\n${tail(text)}`)
  }
  return text
}

function writeLine(file, text) {
  try {
    const stream = createWriteStream(file, { flags: 'a' })
    stream.end(text)
  } catch {}
}

// ---- small helpers ----

function findRepoRoot(start) {
  let dir = start
  for (;;) {
    if (existsSync(path.join(dir, 'go.mod')) && existsSync(path.join(dir, 'Taskfile.yml'))) {
      return dir
    }
    const parent = path.dirname(dir)
    if (parent === dir) throw new Error(`no beaverdream repo above ${start}`)
    dir = parent
  }
}

function resolveCandidate() {
  const value = (process.env.E2E_CANDIDATE || '').trim()
  if (!value) return path.join(REPO, 'e2e', 'fixtures', 'shared')
  return path.isAbsolute(value) ? value : path.resolve(REPO, value)
}

function resolveWorldDb() {
  const value = (process.env.E2E_WORLD_DB || '').trim()
  if (!value) return ''
  return path.isAbsolute(value) ? value : path.resolve(REPO, value)
}

// A copied world file names no slug, so continuity needs an explicit one.
function resolveSlug(candidateDir, worldDb) {
  const explicit = (process.env.E2E_SLUG || '').trim()
  if (worldDb && !explicit) {
    throw new Error('E2E_WORLD_DB needs E2E_SLUG, the slug of the copied world')
  }
  return sanitizeSlug(explicit || path.basename(candidateDir))
}

function isFixture(run) {
  return path.resolve(run.candidateDir) === path.join(REPO, 'e2e', 'fixtures', 'shared')
}

function sanitizeSlug(value) {
  const slug = value
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, '-')
    .replace(/-+/g, '-')
    .replace(/^-|-$/g, '')
    .slice(0, 48)
  if (!slug) throw new Error(`cannot make a world slug from ${value}`)
  return slug
}

function rel(file) {
  return path.relative(REPO, file)
}

function tail(text, max = 3000) {
  return text.length > max ? text.slice(-max) : text
}

function delay(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms))
}

function shellQuote(value) {
  return "'" + value.replaceAll("'", "'\\''") + "'"
}

function requireText(file) {
  return readFileSync(file, 'utf8')
}

function randomToken() {
  const bytes = new Uint8Array(9)
  globalThis.crypto.getRandomValues(bytes)
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
}
