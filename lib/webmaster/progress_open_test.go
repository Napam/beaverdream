package webmaster

import (
	"encoding/json"
	"html"
	"regexp"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/lib/webmaster/internal/jsrun"
)

// openHarness evaluates the popup wrapper's own attribute expressions the way
// Datastar would, against a fake sessionStorage, and reports what they did.
const openHarness = `

const attrs = JSON.parse(require('fs').readFileSync(process.argv[2], 'utf8'))
const kind = process.argv[3]
const stored = {}
const writes = []
const storages = {
  fine: {
    getItem: (k) => (k in stored ? stored[k] : null),
    setItem: (k, v) => { writes.push(k); stored[k] = String(v) },
    removeItem: (k) => { delete stored[k] }
  },
  throwing: {
    getItem: () => { throw new Error('denied') },
    setItem: () => { throw new Error('denied') },
    removeItem: () => { throw new Error('denied') }
  }
}
const storage = storages[kind === 'throwing' ? 'throwing' : 'fine']
const initial = (value) => {
  if (value !== null) stored[attrs.key] = value
  return new Function('sessionStorage', 'return (' + attrs.signals + ')._bdProgress')(storage)
}
const effect = (open) => new Function('sessionStorage', '$_bdProgress', attrs.effect)(storage, open)
const out = {}
out.fresh = initial(null)
out.afterOpen = (effect(true), stored[attrs.key] || null)
out.reload = initial(stored[attrs.key] === undefined ? null : stored[attrs.key])
out.afterClose = (effect(false), stored[attrs.key] || null)
out.reopen = initial(null)
console.log(JSON.stringify(out))
`

// An open popup survives a reload or a form post: the flag is read back at
// load, so the panel opens and starts its stream, and closing forgets it.
func TestThePopupRemembersBeingOpenAcrossLoads(t *testing.T) {
	box := ProgressPopup("/worlds/heroes", ProgressIdle)
	attr := func(name string) string {
		m := regexp.MustCompile(` ` + name + `="([^"]*)"`).FindStringSubmatch(box)
		if m == nil {
			t.Fatalf("the popup has no %s", name)
		}
		return html.UnescapeString(m[1])
	}
	src, _ := json.Marshal(map[string]string{
		"key":     "bd-progress:/worlds/heroes",
		"signals": attr("data-signals"),
		"effect":  attr("data-effect"),
	})
	var got struct {
		Fresh, AfterOpen, Reload, AfterClose, Reopen any
	}
	for _, kind := range []string{"fine", "throwing"} {
		out := jsrun.Run(t, "<script>"+string(src)+"</script>", openHarness, kind)
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatalf("%s: %v: %s", kind, err, out)
		}
		if got.Fresh != false || (kind == "throwing" && got.Reload != false) {
			t.Errorf("%s: a page opened without being asked: %s", kind, out)
		}
		if kind == "fine" && (got.AfterOpen != "1" || got.Reload != true ||
			got.AfterClose != nil || got.Reopen != false) {
			t.Errorf("fine: open state not kept across a load and forgotten on close: %s", out)
		}
	}
	if !strings.Contains(attr("data-init"), "@get('/worlds/heroes/progress'") {
		t.Error("an open popup does not start its stream at load")
	}
}
