package skills

import (
	"testing"

	"github.com/Napam/beaverdream/lib/webmaster/internal/jsrun"
)

// The recipe for things players make runs: a big value packs into a payload
// that round-trips, and a payload of another format or none unpacks to null.
const journalPackHarness = `
const assert = require('node:assert/strict')
const fs = require('node:fs')
const src = fs.readFileSync(process.argv[2], 'utf8')
const { pack, unpack } = new Function(src + '; return { pack, unpack }')()

async function main() {
  const cells = Array.from({ length: 60000 }, (_, i) => (i * 7) % 13 < 3 ? 1 : 0)
  const drawing = { w: 300, h: 200, title: 'Ünïcode ✓', cells }
  const packed = await pack(drawing)
  assert.equal(typeof packed.fmt, 'string')
  assert.ok(JSON.stringify(packed).length < JSON.stringify(drawing).length / 4)
  assert.deepEqual(await unpack(JSON.parse(JSON.stringify(packed))), drawing)

  let seed = 7
  const noise = Array.from({ length: 70000 }, () => (seed = (seed * 48271) % 2147483647) % 256)
  assert.deepEqual(await unpack(await pack(noise)), noise)

  assert.equal(await unpack(null), null)
  assert.equal(await unpack({ fmt: 'other', data: 'x' }), null)

  const zlib = require('node:zlib')
  const raw = text => ({ fmt: 'dr1', data: zlib.deflateRawSync(text).toString('base64') })
  assert.equal(await unpack({ fmt: 'dr1', data: '!!not base64!!' }), null)
  assert.equal(await unpack({ fmt: 'dr1', data: Buffer.from('plain text').toString('base64') }), null)
  assert.equal(await unpack(raw('not json {')), null)
  assert.deepEqual(await unpack(raw('{"ok":1}')), { ok: 1 })
}
main().catch(err => { console.error(err); process.exitCode = 1 })
`

func TestJournalSkillPackRecipeRoundTrips(t *testing.T) {
	jsrun.Run(t, journalReference, journalPackHarness, "")
}
