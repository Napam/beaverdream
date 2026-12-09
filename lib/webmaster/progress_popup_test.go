package webmaster

import (
	"encoding/json"
	"html"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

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

// The busy spinner is the one animation the shell owns. It starts hidden and
// the live stream patches it while a rewrite is queued or running.
func TestThePageShowsWhenTheSiteIsRewriting(t *testing.T) {
	doc := SiteDoc(Site{HTML: PostsPlaceholder}, nil)
	for _, want := range []string{
		`id="bd-busy"`,
		`display:none!important`,
		`bd-busy-spin`,
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("the page is missing %q", want)
		}
	}
	if !strings.Contains(BusyIndicator(true), `display:block!important`) {
		t.Error("the busy spinner does not show when busy")
	}
	// The spinner must not eat clicks on the page beneath it.
	if !strings.Contains(doc, `pointer-events:none!important`) {
		t.Error("the busy spinner can swallow clicks")
	}
}

// The progress button and panel start hidden. The page's live stream never
// carries progress: the panel opens its own request, and only on a click.
func TestThePageCarriesTheProgressPopup(t *testing.T) {
	doc := SiteDoc(Site{HTML: PostsPlaceholder, BasePath: "/worlds/heroes"}, nil)
	for _, want := range []string{
		`id="bd-progress-btn"`,
		`id="bd-progress"`,
		`@get(&#39;/worlds/heroes/progress&#39;`,
		`include: /^_bdProgress$/`,
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("the page is missing %q", want)
		}
	}
	// The shell starts idle: a visible button holding the checkmark. Busy
	// swaps the checkmark for the spinner under the button, and the name
	// follows the state.
	idle, busy := ProgressButton("", ProgressIdle), ProgressButton("", ProgressBusy)
	for _, button := range []string{idle, busy} {
		if strings.Contains(button, `display:none`) ||
			!strings.Contains(button, `visibility:visible!important`) {
			t.Errorf("the progress button is not locked visible: %s", button)
		}
		if size := buttonSize(t, button); size < 32 {
			t.Errorf("the progress button is a %dpx target, too small to hit", size)
		}
	}
	if !strings.Contains(idle, "<svg") || strings.Contains(busy, "<svg") {
		t.Error("the checkmark does not swap with the spinner")
	}
	if !strings.Contains(doc, ProgressButton("/worlds/heroes", ProgressIdle)) {
		t.Error("the shell does not render the idle button")
	}
	if strings.Contains(idle, `"what the webmaster is doing"`) ||
		!strings.Contains(busy, `"what the webmaster is doing"`) {
		t.Error("the button's name does not follow the state")
	}
	if strings.Contains(doc, `&#34;progress&#34;`) {
		t.Error("the live stream's signals carry progress")
	}
}

// buttonSize reads the progress button's locked width, so the test can check
// the target is big enough to hit without naming the size.
func buttonSize(t *testing.T, button string) int {
	t.Helper()
	match := regexp.MustCompile(`width:(\d+)px!important`).FindStringSubmatch(button)
	if match == nil {
		t.Fatalf("the progress button has no locked width: %s", button)
	}
	size, err := strconv.Atoi(match[1])
	if err != nil {
		t.Fatalf("the progress button's width is not a number: %v", err)
	}
	return size
}

// A model stylesheet cannot hide the wrapper of the progress button and panel:
// its display and the properties that hide an element are inline and
// important, like the spinner's.
func TestTheProgressWrapperIsLockedLikeTheSpinner(t *testing.T) {
	popup := ProgressPopup("", ProgressIdle)
	start := strings.Index(popup, `<div id="bd-progress-box"`)
	end := strings.Index(popup[start:], `>`)
	wrapper := popup[start : start+end]
	for _, want := range []string{
		`display:contents!important`,
		`visibility:visible!important`,
		`opacity:1!important`,
	} {
		if !strings.Contains(wrapper, want) {
			t.Errorf("the progress wrapper is missing %q: %s", want, wrapper)
		}
	}
}

// A shell rendered after a failed turn shows the cross, and every other
// state shows something else. The cross never carries error text.
func TestTheShellShowsACrossAfterAFailedTurn(t *testing.T) {
	failed := SiteDoc(Site{HTML: PostsPlaceholder, LastTurnFailed: true}, nil)
	ok := SiteDoc(Site{HTML: PostsPlaceholder}, nil)
	if !strings.Contains(failed, ProgressButton("", ProgressFailed)) ||
		strings.Contains(failed, ProgressButton("", ProgressIdle)) {
		t.Error("a failed turn does not show the cross")
	}
	if !strings.Contains(ok, ProgressButton("", ProgressIdle)) ||
		strings.Contains(ok, ProgressButton("", ProgressFailed)) {
		t.Error("an ok page does not show the checkmark")
	}
	if ProgressButton("", ProgressFailed) == ProgressButton("", ProgressIdle) ||
		ProgressButton("", ProgressFailed) == ProgressButton("", ProgressBusy) {
		t.Error("the failed button is not distinct")
	}
}

// The retry button shows only when the panel is given a retry route, and only
// on a failed idle panel.
func TestProgressPanelOffersRetryOnlyWithARoute(t *testing.T) {
	with := ProgressPanel(
		&Progress{Phase: "idle", Failed: true, RetryURL: "/worlds/x/progress/retry"},
	)
	without := ProgressPanel(&Progress{Phase: "idle", Failed: true})
	plain := ProgressPanel(&Progress{Phase: "idle"})
	if !strings.Contains(with, `id="bd-progress-retry"`) ||
		!strings.Contains(with, `/worlds/x/progress/retry`) {
		t.Error("a failed panel with a route has no retry button")
	}
	if strings.Contains(without, `id="bd-progress-retry"`) ||
		strings.Contains(plain, `id="bd-progress-retry"`) {
		t.Error("a retry button shows without a route")
	}
}

// The admin link shows in every state when the panel is given a URL, opens in
// a new tab without an opener, and is escaped.
func TestProgressPanelLinksTheAdminPageOnlyWithAURL(t *testing.T) {
	for _, phase := range []string{"idle", "queued", "writing"} {
		panel := ProgressPanel(&Progress{Phase: phase, AdminURL: `http://app/admin/worlds/a"b`})
		if !strings.Contains(panel, `href="http://app/admin/worlds/a&#34;b"`) ||
			!strings.Contains(panel, `target="_blank" rel="noopener"`) {
			t.Errorf("%s panel has no escaped admin link: %s", phase, panel)
		}
		if plain := ProgressPanel(&Progress{Phase: phase}); strings.Contains(plain, "/admin") {
			t.Errorf("%s panel without a URL links the admin: %s", phase, plain)
		}
	}
}

// The panel renders visitor names and the model's words, so it escapes both,
// and a closed panel is empty.
func TestProgressPanelEscapesWhatItShows(t *testing.T) {
	panel := ProgressPanel(&Progress{
		Phase:   "thinking",
		Authors: []string{`<b>x</b>`},
		More:    2,
		Rounds: []ProgressRound{{
			Phase: "said",
			Texts: []string{"line one\n<script>alert(1)</script>"},
		}},
	})
	if strings.Contains(panel, "<b>") || strings.Contains(panel, "<script>") {
		t.Errorf("panel = %s, want every name and text escaped", panel)
	}
	for _, want := range []string{"&lt;b&gt;x&lt;/b&gt;", "2 more", "line one\n&lt;script&gt;"} {
		if !strings.Contains(panel, want) {
			t.Errorf("panel is missing %q: %s", want, panel)
		}
	}
	if hidden := ProgressPanel(nil); !strings.Contains(hidden, "display:none!important") ||
		!strings.HasSuffix(hidden, `"></div>`) {
		t.Errorf("hidden panel = %s, want an empty hidden panel", hidden)
	}
}

// The header is the plain line, with the elapsed time beside it only while a
// turn runs.
func TestProgressHeaderLineAndElapsed(t *testing.T) {
	running := ProgressPanel(&Progress{Phase: "writing", Elapsed: 75 * time.Second})
	if !strings.Contains(running, "Naps is working on the page") ||
		!strings.Contains(running, "1m 15s") {
		t.Errorf("a running panel lacks its line or elapsed time: %s", running)
	}
	idle := ProgressPanel(&Progress{Phase: "idle", Elapsed: 75 * time.Second})
	if !strings.Contains(idle, "Nothing running right now") || strings.Contains(idle, "1m 15s") {
		t.Errorf("an idle panel shows a running clock: %s", idle)
	}
}

// A recent turn opens on a click with no request. Its open state is a
// client-only signal declared only when missing, and the server markup never
// says open, so a patch of the panel (up to once a second) leaves an opened
// row open: the same input renders the same panel and nothing in it resets
// the signal. An admin row is plain markup with no reason.
func TestProgressRecentTurnsExpandLocally(t *testing.T) {
	progress := &Progress{Phase: "idle", Recent: []ProgressTurn{
		{
			ID:         7,
			Status:     "changed",
			At:         "2026-01-02T03:04:05Z",
			Expandable: true,
			Reason:     "a <i>line</i>",
		},
		{ID: 8, Status: "failed", At: "2026-01-02T03:04:05Z", Expandable: true},
		{ID: 9, Status: "changed", At: "2026-01-02T03:04:05Z", Reason: "ignored"},
	}}
	panel := ProgressPanel(progress)
	for _, want := range []string{
		`data-signals__ifmissing="{_bdt7: false}"`,
		`data-on:click="$_bdt7 = !$_bdt7"`,
		`data-class:bd-pg-open="$_bdt7"`,
		`aria-expanded="false"`,
		`a &lt;i&gt;line&lt;/i&gt;`,
		"no reason recorded",
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("panel is missing %q: %s", want, panel)
		}
	}
	if strings.Contains(panel, "_bdt9") || strings.Contains(panel, "ignored") ||
		strings.Count(panel, "<button") != 2 {
		t.Errorf("the admin row opens or carries text: %s", panel)
	}
	if strings.Contains(panel, `class="bd-pg-item bd-pg-open"`) || strings.Contains(panel, "@get") {
		t.Errorf("the panel opens a row itself or asks the server: %s", panel)
	}
	if again := ProgressPanel(progress); again != panel {
		t.Error("the same turns render a different panel")
	}
}
