package webmaster

import (
	"testing"

	"github.com/Napam/beaverdream/lib/webmaster/internal/jsrun"
)

const journalExampleHarness = `
const assert = require('node:assert/strict')
const fs = require('node:fs')
const vm = require('node:vm')
const rows = [
  { visitor: 'them', payload: null },
  { visitor: 'them', payload: { text: 5 } },
  { visitor: 'them', payload: { text: '' } },
  { visitor: 'them', payload: { text: 'a'.repeat(141) } },
  { visitor: 'them', name: 'Them', payload: { text: 'hello' }, ms: 12345 },
]
let paint, drawn, errors = 0, refuse = false, attempts = 0
const feed = {
  start(reduce, render) { paint = () => render(reduce(rows)); paint() },
  async append(payload) {
    attempts++
    if (refuse) return null
    const row = { visitor: 'me', name: 'Me', payload, ms: 12346 }
    rows.push(row)
    paint()
    return row
  },
}
const ctx = vm.createContext({
  bd: { journal: () => feed },
  drawChat: state => { drawn = JSON.parse(JSON.stringify(state)) },
  showChatError: () => errors++,
})
vm.runInContext(fs.readFileSync(process.argv[2], 'utf8'), ctx)
async function main() {
  assert.deepEqual(drawn, [{ who: 'Them', text: 'hello', ms: 12345 }])
  await ctx.sayInChat('  ')
  assert.equal(attempts, 0)
  await ctx.sayInChat('  ' + 'b'.repeat(150) + '  ')
  assert.deepEqual(drawn.at(-1), { who: 'Me', text: 'b'.repeat(140), ms: 12346 })
  refuse = true
  await ctx.sayInChat('did not land')
  assert.equal(errors, 1)
  assert.equal(drawn.length, 2)
}
main().catch(err => { console.error(err); process.exitCode = 1 })
`

func TestJournalExampleChatFold(t *testing.T) {
	jsrun.Run(t, journalPrompt, journalExampleHarness, "")
}
