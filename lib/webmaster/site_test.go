package webmaster

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A new version replaces the page in one frame. No fades, no eased color
// changes, no enter/leave classes.
func TestThePageSwitchesWithoutATransition(t *testing.T) {
	doc := SiteDoc(
		Site{HTML: "<h1>beaverdream</h1>" + PostsPlaceholder},
		nil,
	)
	for _, banned := range []string{
		"transition",
		"animation",
		"bd-leaving",
		"bd-entering",
		"bdFadeIn",
	} {
		if strings.Contains(stripBusy(doc), banned) {
			t.Errorf("the page contains %q; it should switch without a transition", banned)
		}
	}
}

// The page carries the beaver icon, so the tab is not blank.
func TestThePageCarriesTheBeaverIcon(t *testing.T) {
	icon := `<link rel="icon" type="image/svg+xml" href="` + FaviconPath + `">`
	doc := SiteDoc(Site{HTML: PostsPlaceholder}, nil)
	if !strings.Contains(doc, icon) {
		t.Errorf("the page is missing %s", icon)
	}
}

// stripBusy removes the code-owned spinner and its keyframes, so a test about
// page transitions can look at everything else the shell serves.
func stripBusy(doc string) string {
	doc = strings.Replace(doc, busyCSS, "", 1)
	doc = strings.Replace(doc, progressCSS, "", 1)
	doc = strings.Replace(doc, ProgressPopup("", ProgressIdle), "", 1)
	const open = `<div id="bd-busy"`
	if start := strings.Index(doc, open); start >= 0 {
		if end := strings.Index(doc[start:], `</div>`); end >= 0 {
			doc = doc[:start] + doc[start+end+len(`</div>`):]
		}
	}
	return doc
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

// Every page loads Datastar and opens one live stream, carrying what it
// already shows so the stream pushes only what it lacks.
func TestThePageOpensTheLiveStream(t *testing.T) {
	doc := SiteDoc(Site{
		Version:       4,
		HTML:          `<main>{{posts}}</main>`,
		StateSchema:   `{"likes":{"op":"counter"}}`,
		Shared:        map[string]json.RawMessage{"likes": json.RawMessage("2")},
		JournalCursor: 12,
	}, []Post{{ID: 9, Author: "a", Body: "hi"}})
	for _, want := range []string{
		`<script type="module" src="/static/datastar.js"></script>`,
		`id="bd-live"`,
		`data-init="@get(&#39;/live&#39;`,
		`retry: &#39;always&#39;`,
		`retryMaxCount: Infinity`,
		`filterSignals: {include: /^_bd\./`,
		`&#34;_bd&#34;:{&#34;version&#34;:4,&#34;post&#34;:9,&#34;journal&#34;:12}`,
		`&#34;shared&#34;:{&#34;likes&#34;:2}`,
		`<main><div id="bd-posts" style="display:contents"><article class="post" id="p9" `,
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("the page is missing %q", want)
		}
	}
	// Nothing polls any more.
	if strings.Contains(doc, "setInterval") {
		t.Error("the code-owned page still polls")
	}

	hashed := SiteDoc(Site{HTML: PostsPlaceholder, Datastar: "/static/datastar.abc.js"}, nil)
	if !strings.Contains(hashed, `src="/static/datastar.abc.js"`) {
		t.Error("the page ignores the hashed Datastar path")
	}
}

// A visitor can name themselves "{{posts}}". The placeholder is split before
// the name is substituted, so the name cannot mint a second post container.
func TestANameCannotAddAPostContainer(t *testing.T) {
	doc := SiteDoc(
		Site{Name: "{{posts}}", HTML: "<main>{{name}}{{posts}}</main>"},
		[]Post{{ID: 1, Author: "a", Body: "hi"}},
	)
	if n := strings.Count(doc, `id="bd-posts"`); n != 1 {
		t.Errorf("the page has %d post containers, want 1", n)
	}
}

// The viewer's name is on the document so model-written JavaScript can make
// the page personal without reading the HttpOnly cookie.
func TestThePageCarriesTheViewersName(t *testing.T) {
	doc := SiteDoc(
		Site{Name: "O'Brien", HTML: PostsPlaceholder},
		nil,
	)
	if !strings.Contains(doc, `data-name="O&#39;Brien"`) {
		t.Errorf("the page does not carry the escaped viewer name: %s", doc[:200])
	}
}

// data-post is the newest post id on the page, so the live script can tell
// when the page has posts it does not show.
func TestThePageCarriesTheNewestPostID(t *testing.T) {
	posts := []Post{
		{ID: 7, Author: "a", Body: "newest"},
		{ID: 9, Author: "b", Body: "out of order"},
		{ID: 3, Author: "c", Body: "oldest"},
	}
	doc := SiteDoc(Site{Version: 4, HTML: PostsPlaceholder}, posts)
	if !strings.Contains(doc, `data-post="9"`) {
		t.Errorf("page does not carry the newest post id: %.200s", doc)
	}

	empty := SiteDoc(Site{Version: 4, HTML: PostsPlaceholder}, nil)
	if !strings.Contains(empty, `data-post="0"`) {
		t.Errorf("empty page does not carry data-post=0: %.200s", empty)
	}
}

func TestACSSOnlySiteCarriesBothStamps(t *testing.T) {
	doc := SiteDoc(Site{Version: 5, CSS: "body{color:red}"}, []Post{{ID: 2}})
	for _, want := range []string{`data-version="5"`, `data-post="2"`} {
		if !strings.Contains(doc, want) {
			t.Errorf("page is missing %q", want)
		}
	}
}

// The import map gives model scripts "three", "three/addons" and "zzfx". It
// comes before every module script, or the browser ignores it.
func TestSiteDocMapsThree(t *testing.T) {
	doc := SiteDoc(Site{HTML: PostsPlaceholder}, nil)
	want := `<script type="importmap">{"imports":{"three":"/static/three.module.js",` +
		`"three/addons":"/static/three-addons.js","zzfx":"/static/zzfx.js"}}</script>`
	at := strings.Index(doc, want)
	if at < 0 {
		t.Fatalf("no import map for three in %.400q", doc)
	}
	if first := strings.Index(doc, `type="module"`); first < at {
		t.Error("a module script comes before the import map")
	}

	hashed := SiteDoc(Site{
		HTML:        PostsPlaceholder,
		Three:       "/static/three-abc.module.js",
		ThreeAddons: "/static/three-addons-def.js",
		Zzfx:        "/static/zzfx-ghi.js",
	}, nil)
	if !strings.Contains(
		hashed,
		`{"three":"/static/three-abc.module.js","three/addons":"/static/three-addons-def.js","zzfx":"/static/zzfx-ghi.js"}`,
	) {
		t.Error("the page ignores the hashed three.js paths")
	}
}

// journalConfigJSON reads the code-owned config tag the runtimes share.
func journalConfigJSON(t *testing.T, doc string) map[string]any {
	t.Helper()
	const open = `<script type="application/json" id="bd-journal">`
	start := strings.Index(doc, open)
	if start < 0 {
		t.Fatal("page is missing the journal config tag")
	}
	start += len(open)
	end := strings.Index(doc[start:], `</script>`)
	if end < 0 {
		t.Fatal("journal config tag is not closed")
	}
	var conf map[string]any
	if err := json.Unmarshal([]byte(doc[start:start+end]), &conf); err != nil {
		t.Fatalf("decode journal config: %v", err)
	}
	return conf
}

// The stream, reload and runtime routes live under the world's mount path.
func TestSiteDocUsesTheWorldBaseForRuntimeRoutes(t *testing.T) {
	doc := SiteDoc(Site{
		WorldID:   "w1",
		WorldSlug: "heroes",
		BasePath:  "/worlds/heroes/",
		HTML:      PostsPlaceholder,
	}, nil)
	for _, want := range []string{
		`data-base="/worlds/heroes"`,
		`data-world="w1"`,
		`data-world-slug="heroes"`,
		`data-init="@get(&#39;/worlds/heroes/live&#39;`,
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("the world page is missing %q", want)
		}
	}
	conf := journalConfigJSON(t, doc)
	if conf["base"] != "/worlds/heroes" {
		t.Errorf("runtime base = %v, want /worlds/heroes", conf["base"])
	}
	if conf["store"] != "bd:w1:" {
		t.Errorf("runtime store = %v, want bd:w1:", conf["store"])
	}
}

// A world keeps its saves under the immutable id, so reusing its slug cannot
// open another world's browser store.
func TestSiteDocNamespacesStorageByWorldID(t *testing.T) {
	withSlug := func(id string) map[string]any {
		return journalConfigJSON(t, SiteDoc(Site{
			WorldID:   id,
			WorldSlug: "same",
			BasePath:  "/worlds/same",
			HTML:      PostsPlaceholder,
		}, nil))
	}
	a := withSlug("id-a")
	b := withSlug("id-b")
	if a["store"] != "bd:id-a:" || b["store"] != "bd:id-b:" {
		t.Fatalf("stores = %v and %v, want each world id", a["store"], b["store"])
	}
	if a["store"] == b["store"] {
		t.Error("two worlds that share a slug share a browser store")
	}
}

// A page without a world keeps the root routes and storage keys tests use.
func TestSiteDocKeepsRootDefaults(t *testing.T) {
	doc := SiteDoc(Site{HTML: PostsPlaceholder}, nil)
	if !strings.Contains(doc, `data-init="@get(&#39;/live&#39;`) {
		t.Error("the root page does not open /live")
	}
	conf := journalConfigJSON(t, doc)
	if conf["base"] != "" || conf["store"] != "bd:" {
		t.Errorf("root runtime config = base %v store %v", conf["base"], conf["store"])
	}
	if !strings.Contains(doc, `<a href="/account">account</a>`) {
		t.Error("the root page does not link to the default account page")
	}
}

// The page's footer points at the app account. It never renders the old
// name form or its route.
func TestSiteDocLinksToTheAppAccount(t *testing.T) {
	doc := SiteDoc(Site{
		HTML:       PostsPlaceholder,
		AccountURL: `https://app.example/account?x=1&y=2`,
	}, nil)
	if !strings.Contains(doc, `<a href="https://app.example/account?x=1&amp;y=2">account</a>`) {
		t.Errorf("the account link is missing or unescaped: %s", doc)
	}
	if strings.Contains(doc, "/identity") || strings.Contains(doc, `name="name"`) {
		t.Error("the page still carries the old identity form")
	}
}

// The spinner, the button and the panel keep their own colors in inline
// styles, so a page that sets the popup's custom properties cannot blank
// them, and none of them can be made to ignore the pointer.
func TestCodeOwnedControlsDoNotReadPageVariables(t *testing.T) {
	inlineStyle := func(markup string) string {
		start := strings.Index(markup, `style="`)
		return markup[start : start+strings.Index(markup[start+7:], `"`)]
	}
	for name, markup := range map[string]string{
		"spinner": BusyIndicator(true),
		"button":  ProgressButton("", ProgressFailed),
		"panel":   ProgressPanel(&Progress{Phase: "idle"}),
	} {
		if strings.Contains(markup, "var(--bd-") {
			t.Errorf("the %s reads a custom property a page can set: %s", name, markup)
		}
	}
	if style := inlineStyle(
		ProgressButton("", ProgressIdle),
	); !strings.Contains(
		style,
		"pointer-events:auto!important",
	) {
		t.Errorf("the button can lose the pointer: %s", style)
	}
	if style := inlineStyle(
		ProgressPanel(&Progress{Phase: "idle"}),
	); !strings.Contains(
		style,
		"pointer-events:auto!important",
	) {
		t.Errorf("the panel can lose the pointer: %s", style)
	}
}
