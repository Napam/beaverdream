package webmaster

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/lib/webmaster/internal/jsrun"
)

// localTimeHarness runs the real time script against a small fake document and
// reports what it wrote. Intl is faked so the test checks the format each kind
// asks for, not the machine's locale.
const localTimeHarness = `
const fs = require('fs')
const src = fs.readFileSync(process.argv[2], 'utf8')

function element(attrs, text) {
  return {
    nodeType: 1,
    textContent: text,
    attrs: attrs,
    hasAttribute: function (name) { return name in this.attrs },
    getAttribute: function (name) { return name in this.attrs ? this.attrs[name] : null },
    querySelectorAll: function () { return [] }
  }
}

const formats = []
global.Intl = {
  DateTimeFormat: function (locale, options) {
    return {
      format: function (when) {
        formats.push({ options: options, iso: when.toISOString() })
        return 'LOCAL ' + when.toISOString()
      }
    }
  }
}

let observer = null
global.window = global
global.MutationObserver = function (cb) { observer = cb }
MutationObserver.prototype.observe = function () {}

const plain = element({ datetime: '2026-01-02T15:04:00.000Z', 'data-bd-time': 'datetime' }, 'Jan 2 15:04:00 UTC')
const unset = element({ datetime: '2026-01-02T15:04:00.000Z' }, 'Jan 2 15:04:00 UTC')
const bad = element({ datetime: 'nope', 'data-bd-time': 'datetime' }, 'stays put')
const later = element({ datetime: '2026-03-04T05:06:07.000Z', 'data-bd-time': 'short' }, 'Mar 4 05:06')

global.document = {
  readyState: 'complete',
  documentElement: {
    nodeType: 1,
    hasAttribute: function () { return false },
    getAttribute: function () { return null },
    querySelectorAll: function () { return [plain, unset, bad] }
  },
  addEventListener: function () {}
}

require(process.argv[2])
if (observer) observer([{ addedNodes: [later] }])
// A patch can write the server's UTC text back into the element.
plain.textContent = 'Jan 2 15:04:00 UTC'
if (observer) observer([{ type: 'characterData', target: { nodeType: 3, parentElement: plain } }])

process.stdout.write(JSON.stringify({
  plain: plain.textContent,
  unset: unset.textContent,
  bad: bad.textContent,
  later: later.textContent,
  formats: formats
}))
`

// The page script rewrites the server's UTC timestamps into the viewer's
// timezone, picks the format the element asks for, defaults to a full date and
// time, and leaves an unparseable timestamp alone. It also catches a timestamp
// added after load, which is how Datastar patches and new posts arrive.
func TestThePageRewritesTimestampsInTheViewersZone(t *testing.T) {
	var got struct {
		Plain   string `json:"plain"`
		Unset   string `json:"unset"`
		Bad     string `json:"bad"`
		Later   string `json:"later"`
		Formats []struct {
			Options map[string]any `json:"options"`
			ISO     string         `json:"iso"`
		} `json:"formats"`
	}
	out := jsrun.Run(t, LocalTimeScript(), localTimeHarness, "local")
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if !strings.HasPrefix(got.Plain, "LOCAL ") ||
		!strings.Contains(got.Plain, "2026-01-02T15:04:00.000Z") {
		t.Errorf("plain = %q, want the timestamp rewritten", got.Plain)
	}
	if !strings.HasPrefix(got.Unset, "LOCAL ") {
		t.Errorf("unset = %q, want the default format", got.Unset)
	}
	if got.Bad != "stays put" {
		t.Errorf("bad = %q, want an unparseable time left alone", got.Bad)
	}
	if !strings.HasPrefix(got.Later, "LOCAL ") ||
		!strings.Contains(got.Later, "2026-03-04T05:06:07.000Z") {
		t.Errorf("later = %q, want a timestamp added after load rewritten", got.Later)
	}
	if len(got.Formats) != 4 {
		t.Fatalf("formats = %d, want one per parsed timestamp", len(got.Formats))
	}
	if _, ok := got.Formats[0].Options["year"]; !ok {
		t.Errorf("datetime options = %v, want a year", got.Formats[0].Options)
	}
	if _, ok := got.Formats[2].Options["year"]; ok {
		t.Errorf("short options = %v, want no year", got.Formats[2].Options)
	}
}
