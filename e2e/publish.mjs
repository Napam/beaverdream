// Reads a candidate folder and posts it to the local publish route.
//
// The candidate layout is the rewrite workflow's:
//   html or page.html              required
//   css or style.css              optional
//   state_schema.json             optional, a JSON list of keys
//   journal_schema.json           optional, a JSON list of keys
//   reason.txt                    optional
//   notes.txt                     non-blank for a real publish
//
// publishCandidate sends the same body first with dry_run, then without it.
// The real publish replaces the webmaster's notes, so it refuses a candidate
// with no notes. It never sends force.
import path from 'node:path'
import { existsSync, readFileSync } from 'node:fs'
import { pathToFileURL } from 'node:url'

export class PublishError extends Error {
  constructor(stage, status, errors, warnings = []) {
    const detail = errors.length ? `: ${errors.join(' | ')}` : ''
    const where = status === 0 ? '' : ` with HTTP ${status}`
    super(`${stage} failed${where}${detail}`)
    this.name = 'PublishError'
    this.stage = stage
    this.status = status
    this.errors = errors
    this.warnings = warnings
  }
}

// readCandidate turns one candidate folder into the body the route takes.
export function readCandidate(dir) {
  const htmlFile = pickFile(dir, ['html', 'page.html'])
  if (!htmlFile) {
    throw new Error(`${dir} is not a candidate: it needs an html or page.html file`)
  }
  const cssFile = pickFile(dir, ['css', 'style.css'])
  const notesPath = path.join(dir, 'notes.txt')
  const notes = existsSync(notesPath) ? readText(notesPath).trim() : ''
  return {
    dir,
    html: readText(htmlFile),
    css: cssFile ? readText(cssFile) : '',
    stateSchema: readSchema(dir, 'state_schema.json'),
    journalSchema: readSchema(dir, 'journal_schema.json'),
    reason: existsSync(path.join(dir, 'reason.txt')) ? readText(path.join(dir, 'reason.txt')).trim() : '',
    notes,
    hasNotes: notes !== '',
  }
}

// publishCandidate runs the dry run and then the real publish. dryOnly stops
// after the dry run, which needs no notes.
export async function publishCandidate({ candidateDir, slug, appUrl, token, dryOnly = false }) {
  const candidate = readCandidate(candidateDir)
  const body = {
    html: candidate.html,
    css: candidate.css,
    state_schema: candidate.stateSchema,
    journal_schema: candidate.journalSchema,
    reason: candidate.reason,
  }
  if (candidate.notes) body.notes = candidate.notes

  const url = `${appUrl.replace(/\/+$/, '')}/admin/worlds/${encodeURIComponent(slug)}/publish`
  const dry = await post(url, token, { ...body, dry_run: true }, 'dry run')
  if (dryOnly) {
    return { candidate, url, dry, publish: null, version: null }
  }
  if (!candidate.hasNotes) {
    throw new PublishError('publish', 0, [
      `${candidateDir} needs a non-empty notes.txt; a publish without notes leaves the webmaster reading the old page`,
    ])
  }
  const publish = await post(url, token, body, 'publish')
  if (typeof publish.version !== 'number') {
    throw new PublishError('publish', 200, ['the publish reply has no version'])
  }
  return { candidate, url, dry, publish, version: publish.version }
}

async function post(url, token, body, stage) {
  let res
  try {
    res = await fetch(url, {
      method: 'POST',
      headers: {
        authorization: `Bearer ${token}`,
        'content-type': 'application/json',
      },
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(30000),
    })
  } catch (err) {
    throw new PublishError(stage, 0, [`${url} is not reachable: ${err.message}`])
  }
  const text = await res.text()
  let data = null
  try {
    data = JSON.parse(text)
  } catch {
    data = null
  }
  if (!res.ok) {
    const errors = data && Array.isArray(data.errors) ? data.errors : [text.slice(0, 400)]
    const warnings = data && Array.isArray(data.warnings) ? data.warnings : []
    throw new PublishError(stage, res.status, errors, warnings)
  }
  if (!data) {
    throw new PublishError(stage, res.status, ['the reply is not JSON'])
  }
  return data
}

function pickFile(dir, names) {
  for (const name of names) {
    const file = path.join(dir, name)
    if (existsSync(file)) return file
  }
  return null
}

function readText(file) {
  return readFileSync(file, 'utf8')
}

// readSchema returns the list form the route takes. A missing file means no
// keys; a non-list is a candidate mistake, not a silent empty schema.
function readSchema(dir, name) {
  const file = path.join(dir, name)
  if (!existsSync(file)) return []
  let value
  try {
    value = JSON.parse(readText(file))
  } catch (err) {
    throw new Error(`${file} is not valid JSON: ${err.message}`)
  }
  if (!Array.isArray(value)) {
    throw new Error(`${file} must be a JSON list of keys`)
  }
  return value
}

// main runs the module from the command line, for a single candidate against
// an already running local server.
async function main() {
  const args = process.argv.slice(2)
  const dryOnly = args.includes('--dry-only')
  const [slug, dirArg] = args.filter((arg) => !arg.startsWith('--'))
  if (!slug || !dirArg) {
    console.error('usage: ADMIN_TOKEN_PATH=<file> node e2e/publish.mjs <slug> <candidate-dir> [--dry-only]')
    process.exit(2)
  }
  const tokenPath = process.env.ADMIN_TOKEN_PATH
  if (!tokenPath || !existsSync(tokenPath)) {
    console.error(`no admin token at ${tokenPath || 'ADMIN_TOKEN_PATH'}`)
    process.exit(1)
  }
  const appUrl = (process.env.APP_URL || 'http://127.0.0.1:6930').replace(/\/+$/, '')
  const token = readText(tokenPath).trim()
  const candidateDir = path.resolve(dirArg)
  try {
    const result = await publishCandidate({ candidateDir, slug, appUrl, token, dryOnly })
    for (const warning of result.dry.warnings || []) console.log(`warning: ${warning}`)
    console.log(`dry run: ok, nothing written`)
    if (!result.publish) return
    for (const warning of result.publish.warnings || []) console.log(`warning: ${warning}`)
    console.log(`publish: version ${result.version}`)
  } catch (err) {
    for (const warning of err.warnings || []) console.log(`warning: ${warning}`)
    for (const error of err.errors || [err.message]) console.error(`error: ${error}`)
    process.exit(1)
  }
}

const isCLI = process.argv[1] && import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href
if (isCLI) await main()
