package webmaster

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
)

func args(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	return string(data)
}

// The page is intentionally unsandboxed. Scripts and event handlers in a
// page are the point of the toy, so they must survive the editor.
func TestSetSiteKeepsScriptsAndHandlers(t *testing.T) {
	html := `<script>document.body.remove()</script>` +
		`<div onclick="alert(1)">click</div>` + PostsPlaceholder
	ed := newEditor(Site{HTML: "original " + PostsPlaceholder})
	got := ed.run("set_site", args(t, map[string]string{"html": html}))
	if got != "ok" {
		t.Fatalf("got %q, want ok", got)
	}
	if ed.site.HTML != html {
		t.Fatalf("html was altered: %q", ed.site.HTML)
	}
}

func TestSetSiteEnforcesThePageCap(t *testing.T) {
	ed := newEditor(Site{})
	got := ed.run("set_site", args(t, map[string]string{
		"html": PostsPlaceholder + strings.Repeat("x", DefaultLimits().PageBytes),
	}))
	if !strings.HasPrefix(got, "rejected: page is ") || !strings.Contains(got, "remove at least") {
		t.Fatalf("got %q, want a page-size rejection with the overage", got)
	}
	if ed.dirty {
		t.Fatal("a rejected set_site marked the site dirty")
	}
}

// The old per-html cap was 192000 bytes. The page cap is larger and covers
// both fields, so a page that would not fit before now passes.
func TestSetSiteAcceptsAPageOverTheOldCap(t *testing.T) {
	ed := newEditor(Site{})
	got := ed.run("set_site", args(t, map[string]string{
		"html": PostsPlaceholder + strings.Repeat("x", 200_000),
	}))
	if got != "ok" {
		t.Fatalf("got %q, want ok", got)
	}
}

func TestPageCapCountsCSSAndHTMLTogether(t *testing.T) {
	ed := newEditor(Site{})
	got := ed.run("set_site", args(t, map[string]string{
		"css":  strings.Repeat("c", DefaultLimits().PageBytes-100),
		"html": PostsPlaceholder + strings.Repeat("h", 200),
	}))
	if !strings.HasPrefix(got, "rejected: page is ") {
		t.Fatalf("got %q, want a page-size rejection", got)
	}
	if ed.site.CSS != "" || ed.site.HTML != "" {
		t.Fatalf("a rejected page changed the site: %+v", ed.site)
	}
}

// The placeholder is where the posts go. One rule covers every path that
// writes the html, so a whole rewrite cannot drop it either.
func TestHTMLWithoutPlaceholderIsRejected(t *testing.T) {
	ed := newEditor(Site{HTML: "<main>" + PostsPlaceholder + "</main>"})
	got := ed.run("set_site", args(t, map[string]string{"html": "<main>no posts</main>"}))
	if !strings.Contains(got, "{{posts}}") || !strings.HasPrefix(got, "rejected:") {
		t.Fatalf("got %q, want a placeholder rejection", got)
	}
	if ed.dirty || ed.site.HTML != "<main>"+PostsPlaceholder+"</main>" {
		t.Fatalf("html changed: %q", ed.site.HTML)
	}
}

// A second placeholder would make a second post list with the same ids, and
// the live stream patches only the first. Edits and whole writes both refuse it.
func TestHTMLWithTwoPlaceholdersIsRejected(t *testing.T) {
	page := "<main>" + PostsPlaceholder + "</main>"
	ed := newEditor(Site{HTML: page})
	got := ed.run("set_site", args(t, map[string]string{
		"html": page + "<!-- " + PostsPlaceholder + " -->",
	}))
	if !strings.HasPrefix(got, "rejected:") || !strings.Contains(got, "exactly once") {
		t.Fatalf("set_site: got %q, want an exactly-once rejection", got)
	}
	got = ed.run("edit", args(t, map[string]string{
		"target": "html", "old": "", "new": "<script>x='" + PostsPlaceholder + "'</script>",
	}))
	if !strings.HasPrefix(got, "rejected:") {
		t.Fatalf("edit: got %q, want a rejection", got)
	}
	if ed.dirty || ed.site.HTML != page {
		t.Fatalf("html changed: %q", ed.site.HTML)
	}
}

// The placeholder is the only structure: a page that is nothing else is fine.
func TestHTMLCanBeJustThePosts(t *testing.T) {
	ed := newEditor(Site{HTML: "<main>" + PostsPlaceholder + "</main>"})
	if got := ed.run(
		"set_site",
		args(t, map[string]string{"html": PostsPlaceholder}),
	); got != "ok" {
		t.Fatalf("got %q, want ok", got)
	}
}

func TestEditAppendsToAnEmptyStylesheet(t *testing.T) {
	ed := newEditor(Site{})
	got := ed.run("edit", args(t, map[string]string{
		"target": "css", "old": "", "new": "h1{color:red}",
	}))
	if got != "ok" || ed.site.CSS != "h1{color:red}" || !ed.dirty {
		t.Fatalf("got %q, css %q, dirty %v", got, ed.site.CSS, ed.dirty)
	}
}

func TestEditAppendsOnANewLine(t *testing.T) {
	ed := newEditor(Site{CSS: "body{margin:0}"})
	ed.run("edit", args(t, map[string]string{"target": "css", "old": "", "new": "h1{color:red}"}))
	if ed.site.CSS != "body{margin:0}\nh1{color:red}" {
		t.Fatalf("css = %q", ed.site.CSS)
	}
}

func TestEditReplacesAUniqueMatch(t *testing.T) {
	ed := newEditor(Site{HTML: PostsPlaceholder + `<footer class="colophon">beaverdream</footer>`})
	got := ed.run("edit", args(t, map[string]string{
		"target": "html", "old": ">beaverdream<", "new": ">beaver nightmare<",
	}))
	if got != "ok" {
		t.Fatalf("got %q, want ok", got)
	}
	if ed.site.HTML != PostsPlaceholder+`<footer class="colophon">beaver nightmare</footer>` {
		t.Fatalf("html = %q", ed.site.HTML)
	}
}

func TestEditRejectsMissingText(t *testing.T) {
	ed := newEditor(Site{CSS: "body{margin:0}"})
	got := ed.run("edit", args(t, map[string]string{
		"target": "css", "old": "h1{color:blue}", "new": "h1{color:red}",
	}))
	if !strings.HasPrefix(got, "rejected: old text not found in css") {
		t.Fatalf("got %q, want a not-found rejection", got)
	}
	if ed.dirty || ed.site.CSS != "body{margin:0}" || ed.rejected != 1 {
		t.Fatalf("css %q, dirty %v, rejected %d", ed.site.CSS, ed.dirty, ed.rejected)
	}
}

func TestEditRejectsAnAmbiguousMatch(t *testing.T) {
	ed := newEditor(Site{CSS: "a{color:red}b{color:red}c{color:red}"})
	got := ed.run("edit", args(t, map[string]string{
		"target": "css", "old": "color:red", "new": "color:blue",
	}))
	if !strings.Contains(got, "matches 3 places") {
		t.Fatalf("got %q, want the match count", got)
	}
	if ed.dirty {
		t.Fatal("an ambiguous edit marked the site dirty")
	}
}

// Models often copy a section with different indentation or line breaks.
func TestEditToleratesWhitespaceDrift(t *testing.T) {
	ed := newEditor(Site{CSS: "h1 {\n\tcolor: red;\n}\np { margin: 0 }"})
	got := ed.run("edit", args(t, map[string]string{
		"target": "css", "old": "h1 { color: red; }", "new": "h1 { color: blue; }",
	}))
	if got != "ok" {
		t.Fatalf("got %q, want ok", got)
	}
	if ed.site.CSS != "h1 { color: blue; }\np { margin: 0 }" {
		t.Fatalf("css = %q", ed.site.CSS)
	}
}

// A model that reformats a rule while copying it still hits, in both
// directions: spaces added around punctuation, and spaces removed.
func TestEditToleratesPunctuationSpacing(t *testing.T) {
	cases := []struct {
		name, field, old, want string
	}{
		{
			name:  "spaces added",
			field: "a{color:red}\nb{margin:0}",
			old:   "a { color: red }",
			want:  "a{color:blue}\nb{margin:0}",
		},
		{
			name:  "spaces removed",
			field: "h1 {\n  color: red;\n  margin: 0;\n}",
			old:   "h1{color:red;margin:0;}",
			want:  "a{color:blue}",
		},
		{
			name:  "space after a tag",
			field: "<h1>beaverdream</h1>\n<p class=\"tagline\">\n  a small page</p>",
			old:   `<p class="tagline">a small page</p>`,
			want:  "<h1>beaverdream</h1>\na{color:blue}",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, matches := applyEdit(tc.field, tc.old, "a{color:blue}")
			if matches != 1 {
				t.Fatalf("matches = %d, want 1", matches)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// Loosening the match must not turn two places into one.
func TestEditPunctuationMatchStillRejectsAmbiguity(t *testing.T) {
	field := "a { color: red }\nb { margin: 0 }\na{color:red}"
	if _, matches := applyEdit(field, "a {color : red}", "x"); matches != 2 {
		t.Fatalf("matches = %d, want 2", matches)
	}

	// The whitespace step finds two places, so the looser step never runs.
	field = "a { color: red }\na  {  color:  red  }"
	if _, matches := applyEdit(field, "a { color: red }", "x"); matches != 1 {
		t.Fatalf("exact matches = %d, want 1", matches)
	}
	if _, matches := applyEdit(field, "a {\ncolor: red }", "x"); matches != 2 {
		t.Fatalf("whitespace matches = %d, want 2", matches)
	}
}

func TestEditCannotRemoveThePlaceholder(t *testing.T) {
	page := `<main><div class="thread">` + PostsPlaceholder + `</div></main>`
	ed := newEditor(Site{HTML: page})
	got := ed.run("edit", args(t, map[string]string{
		"target": "html", "old": PostsPlaceholder, "new": "",
	}))
	if !strings.HasPrefix(got, "rejected: html must contain {{posts}}") {
		t.Fatalf("got %q, want a placeholder rejection", got)
	}
	if ed.site.HTML != page {
		t.Fatalf("html changed: %q", ed.site.HTML)
	}
}

func TestEditEnforcesThePageCap(t *testing.T) {
	ed := newEditor(Site{
		CSS:  strings.Repeat("c", DefaultLimits().PageBytes-10),
		HTML: PostsPlaceholder,
	})
	got := ed.run("edit", args(t, map[string]string{
		"target": "css", "old": "", "new": strings.Repeat("x", 20),
	}))
	if !strings.HasPrefix(got, "rejected: page is ") {
		t.Fatalf("got %q, want a page-size rejection", got)
	}
	if ed.dirty {
		t.Fatal("a rejected edit marked the site dirty")
	}
}

func TestEditsApplyInOrder(t *testing.T) {
	ed := newEditor(Site{HTML: "<h1>beaverdream</h1>" + PostsPlaceholder})
	ed.run("edit", args(t, map[string]string{
		"target": "html", "old": "beaverdream", "new": "beaver dream",
	}))
	got := ed.run("edit", args(t, map[string]string{
		"target": "html", "old": "beaver dream", "new": "BEAVER DREAM",
	}))
	if got != "ok" || ed.site.HTML != "<h1>BEAVER DREAM</h1>"+PostsPlaceholder {
		t.Fatalf("got %q, html %q", got, ed.site.HTML)
	}
}

func TestEditRejectsAnUnknownTarget(t *testing.T) {
	ed := newEditor(Site{})
	got := ed.run("edit", args(t, map[string]string{"target": "sidebar", "old": "", "new": "x"}))
	if !strings.Contains(got, "unknown target") {
		t.Fatalf("got %q, want an unknown-target rejection", got)
	}
}

func TestEditWithoutAChangeIsNotDirty(t *testing.T) {
	ed := newEditor(Site{CSS: "h1{color:red}"})
	got := ed.run("edit", args(t, map[string]string{
		"target": "css", "old": "color:red", "new": "color:red",
	}))
	if got != "ok (no change)" || ed.dirty {
		t.Fatalf("got %q, dirty %v", got, ed.dirty)
	}
}

// The stylesheet is served as-is too. A breakout is a legitimate (if rude)
// way for a visitor to change the page.
func TestSetSiteUpdatesOnlyProvidedFields(t *testing.T) {
	ed := newEditor(Site{CSS: "old css", HTML: "<main>old " + PostsPlaceholder + "</main>"})
	got := ed.run("set_site", args(t, map[string]any{"css": "body{color:red}"}))
	if got != "ok" {
		t.Fatalf("got %q, want ok", got)
	}
	if ed.site.CSS != "body{color:red}" {
		t.Errorf("provided fields were not applied: %+v", ed.site)
	}
	if ed.site.HTML != "<main>old "+PostsPlaceholder+"</main>" {
		t.Errorf("untouched fields changed: %+v", ed.site)
	}
}

// A rejected field rejects the whole call. A later successful call must not
// carry a stylesheet that slipped in before the rejection.
func TestSetSiteRejectsTheWholeCall(t *testing.T) {
	original := Site{
		CSS:  "body{margin:0}",
		HTML: "<h1>beaverdream</h1><main>" + PostsPlaceholder + "</main>",
	}
	ed := newEditor(original)
	got := ed.run("set_site", args(t, map[string]string{
		"css":  "body{background:red}",
		"html": "<main>no posts</main>",
	}))
	if !strings.HasPrefix(got, "rejected:") {
		t.Fatalf("got %q, want a rejection", got)
	}
	if ed.site.CSS != original.CSS || ed.site.HTML != original.HTML || ed.dirty {
		t.Fatalf("a rejected set_site changed the page: %+v, dirty %v", ed.site, ed.dirty)
	}
}

func TestSetSiteWithIdenticalContentIsNotDirty(t *testing.T) {
	ed := newEditor(Site{CSS: "body{margin:0}", HTML: "<main>" + PostsPlaceholder + "</main>"})
	got := ed.run("set_site", args(t, map[string]string{
		"css":  "  body{margin:0}\n",
		"html": "<main>" + PostsPlaceholder + "</main>",
	}))
	if got != "ok (no change)" || ed.dirty {
		t.Fatalf("got %q, dirty %v", got, ed.dirty)
	}
}

func TestSetSiteNeedsAField(t *testing.T) {
	ed := newEditor(Site{})
	got := ed.run("set_site", args(t, map[string]any{}))
	if !strings.HasPrefix(got, "rejected:") {
		t.Fatalf("got %q, want a rejection", got)
	}
}

func TestSetSiteKeepsCSSBreakoutsAndURLs(t *testing.T) {
	css := `body{background:url(https://example.com/x.png)}` +
		`</style><script>alert(1)</script>`
	ed := newEditor(Site{CSS: "original"})
	got := ed.run("set_site", args(t, map[string]string{"css": css}))
	if got != "ok" {
		t.Fatalf("got %q, want ok", got)
	}
	if ed.site.CSS != css {
		t.Fatalf("css was altered: %q", ed.site.CSS)
	}
}

func TestSetStateSchemaAcceptsAValidSchema(t *testing.T) {
	ed := newEditor(Site{})
	got := ed.run("set_state_schema", args(t, map[string]any{"keys": []map[string]any{
		{"name": "votes_pink", "op": "counter"},
		{"name": "vibes", "op": "list", "max": 5},
		{"name": "weather", "op": "choice", "options": []string{"rain", "sun"}},
	}}))
	if got != "ok" {
		t.Fatalf("got %q, want ok", got)
	}
	for _, want := range []string{
		`"votes_pink":{"op":"counter"}`,
		`"vibes":{"op":"list","max":5}`,
		`"weather":{"op":"choice","options":["rain","sun"]}`,
	} {
		if !strings.Contains(ed.site.StateSchema, want) {
			t.Errorf("schema is missing %q: %s", want, ed.site.StateSchema)
		}
	}
}

func TestSetStateSchemaRejectsBadKeys(t *testing.T) {
	cases := []map[string]any{
		{"name": "Bad Name", "op": "counter"},
		{"name": "votes", "op": "delete"},
		{"name": "weather", "op": "choice", "options": []string{"rain"}},
	}
	for _, key := range cases {
		ed := newEditor(Site{})
		got := ed.run("set_state_schema", args(t, map[string]any{"keys": []map[string]any{key}}))
		if !strings.HasPrefix(got, "rejected:") {
			t.Errorf("key %v: got %q, want a rejection", key, got)
		}
	}
}

func TestDoneStopsAndKeepsReason(t *testing.T) {
	ed := newEditor(Site{})
	ed.run("done", args(t, map[string]string{"reason": "  left it alone  "}))
	if !ed.done {
		t.Fatal("done was not recorded")
	}
	if ed.reason != "left it alone" {
		t.Fatalf("reason = %q", ed.reason)
	}
}

// A deferred done can be called again without its reply; the reply given
// first still goes in the room. A long reply is cut to the cap.
func TestDoneKeepsTheFirstReply(t *testing.T) {
	ed := newEditor(Site{})
	ed.run("done", args(t, map[string]string{"reason": "a", "reply": " the answer "}))
	ed.terminal = false
	ed.run("done", args(t, map[string]string{"reason": "b"}))
	if ed.reply != "the answer" {
		t.Fatalf("reply = %q", ed.reply)
	}
	ed.terminal = false
	ed.run(
		"done",
		args(t, map[string]string{"reason": "c", "reply": strings.Repeat("x", MaxReplyLen+50)}),
	)
	if n := len([]rune(ed.reply)); n != MaxReplyLen {
		t.Fatalf("reply runes = %d, want %d", n, MaxReplyLen)
	}
}

// say posts every time it is called, trimmed and capped. An empty say or a
// failed post is rejected, and neither stops a later say from posting.
func TestSayPostsEveryTime(t *testing.T) {
	ed := newEditor(Site{})
	var said []string
	fail := true
	ed.say = func(text string) error {
		if fail {
			return errors.New("db down")
		}
		said = append(said, text)
		return nil
	}
	say := func(text string) string {
		return ed.run("say", args(t, map[string]string{"text": text}))
	}

	if got := say("  "); !strings.HasPrefix(got, "rejected:") {
		t.Fatalf("empty say = %q", got)
	}
	if got := say("sure"); !strings.HasPrefix(got, "rejected:") {
		t.Fatalf("failed post = %q", got)
	}
	fail = false
	if got := say(" " + strings.Repeat("x", MaxSayLen+20)); strings.HasPrefix(got, "rejected:") {
		t.Fatalf("say = %q", got)
	}
	if got := say("again"); strings.HasPrefix(got, "rejected:") {
		t.Fatalf("second say = %q, want it posted too", got)
	}
	if got := say("and again"); strings.HasPrefix(got, "rejected:") {
		t.Fatalf("third say = %q, want it posted too", got)
	}
	if len(said) != 3 || len([]rune(said[0])) != MaxSayLen || said[1] != "again" ||
		said[2] != "and again" {
		t.Fatalf(
			"said = %q, want the long line cut to %d runes, then both short ones whole",
			said,
			MaxSayLen,
		)
	}
	if ed.rejected != 2 || ed.done {
		t.Fatalf("rejected = %d, done = %v", ed.rejected, ed.done)
	}
}

func TestSiteDocSubstitutesPosts(t *testing.T) {
	doc := SiteDoc(
		Site{Version: 3, HTML: "<h1>hi</h1><main>" + PostsPlaceholder + "</main>"},
		[]Post{{ID: 7, Author: "dave", Body: "hello", When: "today"}},
	)
	if !strings.Contains(doc, "hello") || !strings.Contains(doc, `id="p7"`) {
		t.Fatalf("doc is missing the post: %s", doc)
	}
	if strings.Contains(doc, PostsPlaceholder) {
		t.Fatal("placeholder was not replaced")
	}
	if !strings.Contains(doc, `data-version="3"`) {
		t.Fatal("page does not carry the version for live reload")
	}
	if strings.Contains(doc, "<form") {
		t.Fatal("server injected a post form")
	}
	if strings.Contains(doc, "beaver-controls") {
		t.Fatal("server injected the old composer")
	}
}

// The base stylesheet styles only code-owned markup. Layout and the form are
// the model's, so a rewrite does not start inside a column it has to undo.
func TestBaseCSSHasNoLayout(t *testing.T) {
	for _, layout := range []string{"max-width", ".postbox", "main{", "h1"} {
		if strings.Contains(BaseCSS, layout) {
			t.Errorf("base stylesheet carries layout %q", layout)
		}
	}
}

func TestRenderPostsAddsPostConventions(t *testing.T) {
	got := RenderPosts([]Post{{
		ID:     3,
		Author: "dave",
		When:   "now",
		Body:   ">>1\n>still flooded\n<script>x</script>",
	}})
	if !strings.Contains(got, `<a class="post-ref" href="#p1">&gt;&gt;1</a>`) {
		t.Errorf("missing a quote link: %s", got)
	}
	if !strings.Contains(got, `<span class="quote">&gt;still flooded</span>`) {
		t.Errorf("missing greentext: %s", got)
	}
	if !strings.Contains(got, "No.3") {
		t.Errorf("missing the post number: %s", got)
	}
	if strings.Contains(got, "<script>x</script>") {
		t.Errorf("post body was not escaped: %s", got)
	}
}

// Page scripts read a post's fields from data attributes, not by scraping its
// spans. The author is visitor input, so the attribute is escaped too.
func TestRenderPostsCarriesDataAttributes(t *testing.T) {
	got := RenderPosts([]Post{{ID: 3, Author: `d"><b>`, When: "Nov 4 21:00", Body: "hi"}})
	want := `<article class="post" id="p3" data-id="3" data-kind="post" data-author="d&#34;&gt;&lt;b&gt;" data-author-id="d&#34;&gt;&lt;b&gt;" data-when="Nov 4 21:00">`
	if !strings.HasPrefix(got, want) {
		t.Errorf("got %s, want it to start with %s", got, want)
	}
}

// A reply is marked by its kind and escaped like any post. A visitor who
// names themselves webmaster gets no mark.
// A post's time keeps the UTC text in data-when and carries the raw timestamp
// the page script rewrites for the viewer.
func TestRenderPostsCarriesTheTimeForTheViewer(t *testing.T) {
	got := RenderPosts([]Post{{
		ID: 4, Author: "kit", When: "Jan 2 15:04", At: "2026-01-02T15:04:00.000Z", Body: "hi",
	}})
	if !strings.Contains(got, `data-bd-time="short"`) ||
		!strings.Contains(got, `datetime="2026-01-02T15:04:00.000Z"`) {
		t.Errorf("post has no machine-readable time: %s", got)
	}
	if !strings.Contains(got, `data-when="Jan 2 15:04"`) {
		t.Errorf("data-when lost its UTC text: %s", got)
	}
}

func TestRenderPostsMarksRepliesByKind(t *testing.T) {
	got := RenderPosts([]Post{
		{ID: 2, Kind: TurnReply, Author: "webmaster", Body: "a <b>bold</b> claim"},
		{ID: 1, Kind: TurnPost, Author: "webmaster", Body: "fake"},
	})
	reply, visitor, _ := strings.Cut(got, `<article class="post" id="p1"`)
	if !strings.Contains(reply, `class="post post-webmaster"`) ||
		!strings.Contains(reply, `data-kind="reply"`) {
		t.Errorf("reply is not marked: %s", reply)
	}
	if strings.Contains(reply, "<b>") {
		t.Errorf("reply body was not escaped: %s", reply)
	}
	if visitor == "" || strings.Contains(visitor, "post-webmaster") {
		t.Errorf("a visitor named webmaster was marked: %s", got)
	}
}

func TestSiteDocHasInPlaceStyleTargets(t *testing.T) {
	doc := SiteDoc(
		Site{Version: 4, CSS: "body{background:#000}", HTML: PostsPlaceholder},
		nil,
	)
	for _, want := range []string{`id="bd-css"`, `data-version="4"`} {
		if !strings.Contains(doc, want) {
			t.Errorf("page is missing %q", want)
		}
	}
	if strings.Contains(doc, "beaver-note") {
		t.Error("the page still renders a note above the posts")
	}
	if strings.Index(doc, "beaverdream:update") > strings.Index(doc, "</head>") {
		t.Error("live script is not in the head, where model markup cannot swallow it")
	}
}

func TestSiteDocSubstitutesTheVisitorName(t *testing.T) {
	doc := SiteDoc(
		Site{Name: `<b>dave</b>`, HTML: `<p>{{name}}</p>` + PostsPlaceholder},
		nil,
	)
	if !strings.Contains(doc, `&lt;b&gt;dave&lt;/b&gt;`) {
		t.Errorf("name was not escaped into the page: %s", doc)
	}
	if strings.Contains(doc, "{{name}}") {
		t.Error("name placeholder was not replaced")
	}
}

func TestSiteDocEmbedsSharedStateSafely(t *testing.T) {
	doc := SiteDoc(
		Site{
			HTML:        PostsPlaceholder,
			StateSchema: `{"votes":{"op":"counter"}}`,
			Shared: map[string]json.RawMessage{
				"votes": json.RawMessage(`{"html":"<b>x</b>"}`),
			},
		},
		nil,
	)
	if !strings.Contains(doc, `id="bd-state"`) {
		t.Fatal("shared state tag is missing")
	}
	if strings.Contains(doc, "<b>x</b>") {
		t.Fatal("shared state was embedded as raw HTML")
	}
	if !strings.Contains(doc, `\u003cb\u003e`) {
		t.Errorf("state is not JSON-escaped: %s", doc)
	}
}

func TestSiteDocKeepsPostsWhenPlaceholderMissing(t *testing.T) {
	doc := SiteDoc(
		Site{HTML: "<main>no placeholder here</main>"},
		[]Post{{ID: 1, Body: "still here"}},
	)
	if !strings.Contains(doc, "still here") {
		t.Fatalf("post disappeared: %s", doc)
	}
}

func TestSiteDocEscapesPostBodies(t *testing.T) {
	doc := SiteDoc(Site{HTML: PostsPlaceholder}, []Post{{ID: 1, Body: `<script>x</script>`}})
	if strings.Contains(doc, "<script>x</script>") {
		t.Fatalf("post body was not escaped: %s", doc)
	}
	if !strings.Contains(doc, "&lt;script&gt;") {
		t.Fatalf("post body is missing entirely: %s", doc)
	}
}

func TestSiteDocServesModelMarkupInline(t *testing.T) {
	doc := SiteDoc(
		Site{
			Version: 1,
			CSS:     `body{background:#000}`,
			HTML:    `<script>document.title='owned'</script>` + PostsPlaceholder,
		},
		nil,
	)
	if !strings.Contains(doc, `<script>document.title='owned'</script>`) {
		t.Fatalf("model script was stripped: %s", doc)
	}
	if strings.Contains(doc, "<iframe") {
		t.Fatal("page is still wrapped in an iframe")
	}
}

func TestDoneStoresNotes(t *testing.T) {
	ed := newEditor(Site{})
	got := ed.run("done", args(t, map[string]any{
		"reason": "not now.",
		"notes":  "dave promised to come back. kit owes me one.",
	}))
	if got != "ok" {
		t.Fatalf("got %q, want ok", got)
	}
	if ed.notes == nil || !strings.Contains(*ed.notes, "kit owes me one") {
		t.Fatalf("notes = %v", ed.notes)
	}
	if !ed.done || ed.dirty {
		t.Fatalf("done = %v, dirty = %v", ed.done, ed.dirty)
	}
}

func TestSetStateSchemaTakesVisitorCountersAndRecipes(t *testing.T) {
	ed := newEditor(Site{})
	got := ed.run("set_state_schema", args(t, map[string]any{"keys": []map[string]any{
		// A recipe may come before the counters it names.
		{
			"name": "buy_rod",
			"op":   "recipe",
			"cost": map[string]int{"coins": 150},
			"gain": map[string]int{"rod": 1},
		},
		{
			"name":     "coins",
			"op":       "counter",
			"scope":    "visitor",
			"label":    "<b>Gold</b>",
			"per_hour": 1e9,
		},
		{"name": "rod", "op": "counter", "scope": "visitor", "max": 5},
		{"name": "likes", "op": "counter", "max": 3},
	}}))
	if got != "ok" {
		t.Fatalf("got %q, want ok", got)
	}
	schema := ParseStateSchema(ed.site.StateSchema)
	if coins := schema["coins"]; !coins.Visitor() || coins.HourCap() != 1e9 ||
		coins.HoldingCap() != MaxVisitorHolding || coins.Label != "bGold/b" {
		t.Errorf("coins = %+v, want a visitor counter with its own hour cap", coins)
	}
	if rod := schema["rod"]; rod.HoldingCap() != 5 {
		t.Errorf("rod holds up to %d, want 5", rod.HoldingCap())
	}
	if likes := schema["likes"]; !likes.Global() || likes.Max != 0 {
		t.Errorf("likes = %+v, want a plain shared counter", likes)
	}
	if recipe := schema["buy_rod"]; recipe.Global() || recipe.Visitor() ||
		recipe.Cost["coins"] != 150 || recipe.Gain["rod"] != 1 {
		t.Errorf("buy_rod = %+v", recipe)
	}
}

func TestSetStateSchemaRejectsBadVisitorKeysAndRecipes(t *testing.T) {
	coins := map[string]any{"name": "coins", "op": "counter", "scope": "visitor"}
	gem := map[string]any{"name": "gem", "op": "counter", "scope": "visitor"}
	likes := map[string]any{"name": "likes", "op": "counter"}
	recipe := func(cost, gain map[string]int) map[string]any {
		return map[string]any{"name": "deal", "op": "recipe", "cost": cost, "gain": gain}
	}
	cases := map[string][]map[string]any{
		"visitor list":  {{"name": "wall", "op": "list", "scope": "visitor"}},
		"unknown scope": {{"name": "coins", "op": "counter", "scope": "room"}},
		"names a shared key": {
			coins,
			likes,
			recipe(map[string]int{"likes": 1}, map[string]int{"coins": 1}),
		},
		"names nothing": {
			coins,
			recipe(map[string]int{"fish": 1}, map[string]int{"coins": 1}),
		},
		"empty gain": {coins, recipe(map[string]int{"coins": 1}, map[string]int{})},
		"zero amount": {
			coins,
			gem,
			recipe(map[string]int{"coins": 0}, map[string]int{"gem": 1}),
		},
		"too big": {
			coins,
			gem,
			recipe(map[string]int{"coins": MaxVisitorAmount + 1}, map[string]int{"gem": 1}),
		},
		"same key both sides": {
			coins,
			gem,
			recipe(map[string]int{"coins": 1, "gem": 1}, map[string]int{"coins": 2}),
		},
		"five entries on side": fiveCostRecipe(),
	}
	for name, keys := range cases {
		ed := newEditor(Site{})
		got := ed.run("set_state_schema", args(t, map[string]any{"keys": keys}))
		if !strings.HasPrefix(got, "rejected:") {
			t.Errorf("%s: got %q, want a rejection", name, got)
		}
		if ed.site.StateSchema != "" {
			t.Errorf("%s: a rejected schema was stored", name)
		}
	}

	var many []map[string]any
	for i := range maxStateKeys + 1 {
		many = append(many, map[string]any{"name": fmt.Sprintf("k%d", i), "op": "counter"})
	}
	ed := newEditor(Site{})
	if got := ed.run(
		"set_state_schema",
		args(t, map[string]any{"keys": many}),
	); !strings.HasPrefix(
		got,
		"rejected:",
	) {
		t.Errorf("%d keys: got %q, want a rejection", len(many), got)
	}
	ed = newEditor(Site{})
	if got := ed.run(
		"set_state_schema",
		args(t, map[string]any{"keys": many[:maxStateKeys]}),
	); strings.HasPrefix(got, "rejected:") {
		t.Errorf("%d keys: got %q, want them accepted", maxStateKeys, got)
	}
}

func stateSchemaResult(t *testing.T, keys ...map[string]any) (string, map[string]StateKey) {
	t.Helper()
	ed := newEditor(Site{})
	got := ed.run("set_state_schema", args(t, map[string]any{"keys": keys}))
	return got, ParseStateSchema(ed.site.StateSchema)
}

func TestStateSchemaIdleEconomy(t *testing.T) {
	cookies := func(extra map[string]any) map[string]any {
		key := map[string]any{"name": "cookies", "op": "counter", "scope": "visitor"}
		maps.Copy(key, extra)
		return key
	}
	cursor := map[string]any{"name": "cursor", "op": "counter", "scope": "visitor"}
	buy := func(extra map[string]any) map[string]any {
		key := map[string]any{
			"name": "buy_cursor", "op": "recipe",
			"cost": map[string]int{"cookies": 15}, "gain": map[string]int{"cursor": 1},
		}
		maps.Copy(key, extra)
		return key
	}

	got, schema := stateSchemaResult(t,
		cookies(map[string]any{"earn": map[string]int{"cursor": 2}}),
		cursor, buy(map[string]any{"growth": 1.15}))
	if got != "ok" {
		t.Fatalf("got %q, want ok", got)
	}
	if c := schema["cookies"]; c.Earn["cursor"] != 2 || c.EarnWindowHours() != DefaultEarnHours ||
		c.HourCap() != MaxVisitorPerHour {
		t.Errorf("cookies = %+v", c)
	}
	if schema["buy_cursor"].Growth != 1.15 {
		t.Errorf("growth = %v", schema["buy_cursor"].Growth)
	}
	_, schema = stateSchemaResult(t,
		cookies(map[string]any{"earn": map[string]int{"cursor": 1}, "earn_hours": 24}), cursor)
	if schema["cookies"].EarnWindowHours() != 24 {
		t.Errorf("earn window = %d", schema["cookies"].EarnWindowHours())
	}
	if _, schema = stateSchemaResult(
		t,
		cookies(nil),
		cursor,
		buy(map[string]any{"growth": 1.0}),
	); schema["buy_cursor"].Growth != 0 {
		t.Errorf("growth 1 should store as flat, got %v", schema["buy_cursor"].Growth)
	}

	tooMany := map[string]int{}
	keys := []map[string]any{}
	for i := range MaxEarnProducers + 1 {
		name := fmt.Sprintf("p%d", i)
		tooMany[name] = 1
		keys = append(keys, map[string]any{"name": name, "op": "counter", "scope": "visitor"})
	}
	global := map[string]any{"name": "likes", "op": "counter"}
	cases := map[string]struct {
		keys []map[string]any
		want string
	}{
		"self producer": {
			[]map[string]any{cookies(map[string]any{"earn": map[string]int{"cookies": 1}})},
			`"cookies"`,
		},
		"undeclared": {
			[]map[string]any{cookies(map[string]any{"earn": map[string]int{"ghost": 1}})},
			`"ghost"`,
		},
		"global producer": {
			[]map[string]any{cookies(map[string]any{"earn": map[string]int{"likes": 1}}), global},
			`"likes"`,
		},
		"zero rate": {
			[]map[string]any{cookies(map[string]any{"earn": map[string]int{"cursor": 0}}), cursor},
			`"cursor"`,
		},
		"huge rate": {
			[]map[string]any{
				cookies(map[string]any{"earn": map[string]int{"cursor": MaxEarnRate + 1}}),
				cursor,
			},
			`"cursor"`,
		},
		"nine producers": {append(keys, cookies(map[string]any{"earn": tooMany})), `"cookies"`},
		"earn on global": {
			[]map[string]any{
				{"name": "likes", "op": "counter", "earn": map[string]int{"likes": 1}},
			},
			`"likes"`,
		},
		"hours without": {
			[]map[string]any{cookies(map[string]any{"earn_hours": 4})},
			`"cookies"`,
		},
		"hours above 24": {
			[]map[string]any{
				cookies(map[string]any{"earn": map[string]int{"cursor": 1}, "earn_hours": 25}),
				cursor,
			},
			`"cookies"`,
		},
		"negative hours": {
			[]map[string]any{
				cookies(map[string]any{"earn": map[string]int{"cursor": 1}, "earn_hours": -1}),
				cursor,
			},
			`"cookies"`,
		},
		"growth too high": {
			[]map[string]any{cookies(nil), cursor, buy(map[string]any{"growth": 2.5})},
			`"buy_cursor"`,
		},
		"growth below one": {
			[]map[string]any{cookies(nil), cursor, buy(map[string]any{"growth": 0.5})},
			`"buy_cursor"`,
		},
		"growth on key": {[]map[string]any{cookies(map[string]any{"growth": 1.1})}, `"cookies"`},
		"cost over max": {[]map[string]any{
			cookies(map[string]any{"max": 100}), cursor,
			buy(map[string]any{"cost": map[string]int{"cookies": 101}}),
		}, `"buy_cursor"`},
		"cost over per_hour": {[]map[string]any{
			cookies(map[string]any{"per_hour": 100}), cursor,
			buy(map[string]any{"cost": map[string]int{"cookies": 101}}),
		}, `"cookies"`},
	}
	for name, c := range cases {
		got, schema := stateSchemaResult(t, c.keys...)
		if !strings.HasPrefix(got, "rejected:") || !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want a rejection naming %s", name, got, c.want)
		}
		if len(schema) != 0 {
			t.Errorf("%s: a rejected schema was stored", name)
		}
	}

	// A per_hour cap does not make a price unreachable when income is declared.
	got, _ = stateSchemaResult(t,
		cookies(map[string]any{"per_hour": 100, "earn": map[string]int{"cursor": 1}}), cursor,
		buy(map[string]any{"cost": map[string]int{"cookies": 101}}))
	if got != "ok" {
		t.Errorf("earn with per_hour: got %q, want ok", got)
	}
}

func TestGrowthNeedsOneGainKey(t *testing.T) {
	counter := func(name string) map[string]any {
		return map[string]any{"name": name, "op": "counter", "scope": "visitor"}
	}
	recipe := func(growth float64, gain map[string]int) map[string]any {
		key := map[string]any{
			"name": "buy", "op": "recipe",
			"cost": map[string]int{"coins": 10}, "gain": gain,
		}
		if growth != 0 {
			key["growth"] = growth
		}
		return key
	}
	one := map[string]int{"rod": 1}
	two := map[string]int{"rod": 1, "reel": 1}

	if got, schema := stateSchemaResult(t, counter("coins"), counter("rod"), counter("reel"),
		recipe(1.2, one)); got != "ok" || schema["buy"].Growth != 1.2 {
		t.Errorf("one gain with growth: got %q, %+v", got, schema["buy"])
	}
	if got, _ := stateSchemaResult(t, counter("coins"), counter("rod"), counter("reel"),
		recipe(0, two)); got != "ok" {
		t.Errorf("flat price with two gains: got %q, want ok", got)
	}
	got, schema := stateSchemaResult(t, counter("coins"), counter("rod"), counter("reel"),
		recipe(1.2, two))
	if !strings.HasPrefix(got, "rejected:") || !strings.Contains(got, `"buy"`) || len(schema) != 0 {
		t.Errorf("two gains with growth: got %q, want a rejection naming buy", got)
	}

	// A gain above 1 would make ten single trades cost far more than one
	// trade of n=10, since each unit prices at held+i.
	got, schema = stateSchemaResult(t, counter("coins"), counter("rod"), counter("reel"),
		recipe(1.15, map[string]int{"rod": 10}))
	if !strings.HasPrefix(got, "rejected:") || !strings.Contains(got, `"buy"`) || len(schema) != 0 {
		t.Errorf("gain of 10 with growth: got %q, want a rejection naming buy", got)
	}

	// The page prices from a live count that moves with income, the server
	// from the settled one, so a growth recipe cannot gain an earning key.
	mine := map[string]any{
		"name": "mine", "op": "counter", "scope": "visitor",
		"earn": map[string]int{"rod": 1},
	}
	growing := map[string]any{
		"name": "buy", "op": "recipe", "growth": 1.15,
		"cost": map[string]int{"coins": 10}, "gain": map[string]int{"mine": 1},
	}
	got, schema = stateSchemaResult(t, counter("coins"), counter("rod"), mine, growing)
	if !strings.HasPrefix(got, "rejected:") || !strings.Contains(got, `"buy"`) ||
		!strings.Contains(got, `"mine"`) || len(schema) != 0 {
		t.Errorf("growth on an earn key: got %q, want a rejection naming buy and mine", got)
	}
	flat := map[string]any{
		"name": "buy", "op": "recipe",
		"cost": map[string]int{"coins": 10}, "gain": map[string]int{"mine": 1},
	}
	if got, _ := stateSchemaResult(t, counter("coins"), counter("rod"), mine, flat); got != "ok" {
		t.Errorf("flat recipe on an earn key: got %q, want ok", got)
	}
}

func TestToolSchemaDeclaresIdleFields(t *testing.T) {
	for _, tool := range Tools() {
		if tool.Name != "set_state_schema" {
			continue
		}
		var params struct {
			Properties struct {
				Keys struct {
					Items struct {
						Properties map[string]map[string]any `json:"properties"`
					} `json:"items"`
				} `json:"keys"`
			} `json:"properties"`
		}
		if err := json.Unmarshal([]byte(tool.Parameters), &params); err != nil {
			t.Fatal(err)
		}
		props := params.Properties.Keys.Items.Properties
		for _, name := range []string{"earn", "earn_hours", "growth"} {
			if props[name]["type"] == nil {
				t.Errorf("set_state_schema does not declare %s", name)
			}
		}
		return
	}
	t.Fatal("no set_state_schema tool")
}

// The same table runs in node against the page runtime, so keep the numbers.
func TestRecipePriceTable(t *testing.T) {
	prices := []struct {
		base   int64
		growth float64
		held   int64
		want   int64
	}{
		{15, 0, 10, 15},
		{15, 1, 10, 15},
		{15, 1.15, 0, 15},
		{15, 1.15, 1, 18},
		{15, 1.15, 10, 61},
		{100, 2, 10, 102400},
		{100, 2, 60, MaxVisitorHolding},
		{1, 1.5, 3, 4},
		{MaxVisitorHolding, 2, 5, MaxVisitorHolding},
	}
	for _, p := range prices {
		if got := RecipePrice(p.base, p.growth, p.held); got != p.want {
			t.Errorf("RecipePrice(%d, %v, %d) = %d, want %d", p.base, p.growth, p.held, got, p.want)
		}
	}
	totals := []struct {
		base   int64
		growth float64
		held   int64
		n      int64
		want   int64
	}{
		{15, 0, 3, 4, 60},
		{15, 1.15, 0, 3, 15 + 18 + 20},
		{100, 2, 0, 3, 700},
		{100, 2, 50, 3, MaxVisitorHolding},
		{15, 1.15, 5, 0, 0},
	}
	for _, p := range totals {
		if got := RecipeTotal(p.base, p.growth, p.held, p.n); got != p.want {
			t.Errorf("RecipeTotal(%d, %v, %d, %d) = %d, want %d",
				p.base, p.growth, p.held, p.n, got, p.want)
		}
	}
}

func fiveCostRecipe() []map[string]any {
	keys := []map[string]any{{"name": "out", "op": "counter", "scope": "visitor"}}
	cost := map[string]int{}
	for i := range 5 {
		name := fmt.Sprintf("in%d", i)
		keys = append(keys, map[string]any{"name": name, "op": "counter", "scope": "visitor"})
		cost[name] = 1
	}
	return append(keys, map[string]any{
		"name": "deal", "op": "recipe", "cost": cost, "gain": map[string]int{"out": 1},
	})
}

// The state section shows what visitors hold of each declared visitor key,
// and the keys that still hold something but are not declared now, even
// when the current schema reuses the name for a shared counter.
func TestPagePromptListsVisitorAndHiddenHoldings(t *testing.T) {
	site := Site{
		HTML:        PostsPlaceholder,
		StateSchema: `{"coins":{"op":"counter","scope":"visitor","label":"Gold"},"rod":{"op":"counter","scope":"visitor"},"koi":{"op":"counter"}}`,
		Holdings: []HoldingTotal{
			{Key: "coins", Total: 1234, Holders: 5},
			{Key: "koi", Total: 300, Holders: 2},
			{Key: "pearl", Total: 7, Holders: 1},
		},
	}
	lines := strings.Split(pagePrompt(site), "\n")
	find := func(prefix string) string {
		for _, line := range lines {
			if strings.HasPrefix(line, prefix) {
				return line
			}
		}
		t.Fatalf("no line starts with %q in:\n%s", prefix, strings.Join(lines, "\n"))
		return ""
	}
	if line := find("coins "); !strings.Contains(line, "1234") || !strings.Contains(line, "5") ||
		!strings.Contains(line, "Gold") {
		t.Errorf("coins line = %q, want its label, total and holders", line)
	}
	find("rod ")
	hidden := find("koi:")
	if !strings.Contains(hidden, "300") {
		t.Errorf("koi line = %q, want its total", hidden)
	}
	find("pearl:")
}

// A page already over the cap has to be able to come back down. An edit that
// shrinks it is kept and says how much is still over; refusing it would leave
// the page stuck.
func TestEditAcceptsAnOverCapEditThatShrinks(t *testing.T) {
	ed := newEditor(Site{
		CSS:  strings.Repeat("c", DefaultLimits().PageBytes) + "\nREMOVE-ME-PLEASE",
		HTML: PostsPlaceholder,
	})
	got := ed.run("edit", args(t, map[string]string{
		"target": "css", "old": "REMOVE-ME-PLEASE", "new": "",
	}))
	want := fmt.Sprintf("ok (shrunk 17 bytes; still %d over the cap)", len(PostsPlaceholder))
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if !ed.dirty || ed.site.CSS != strings.Repeat("c", DefaultLimits().PageBytes) {
		t.Fatalf("the shrink was not applied: dirty %v, css %d bytes", ed.dirty, len(ed.site.CSS))
	}
}

// Growing a page that is already over the cap is still refused, or the cap
// would only apply to pages below it.
func TestEditRejectsAnOverCapEditThatGrows(t *testing.T) {
	ed := newEditor(Site{
		CSS:  strings.Repeat("c", DefaultLimits().PageBytes),
		HTML: PostsPlaceholder,
	})
	got := ed.run("edit", args(t, map[string]string{
		"target": "css", "old": "", "new": "h1{color:red}",
	}))
	if !strings.HasPrefix(got, "rejected: page is ") {
		t.Fatalf("got %q, want a page-size rejection", got)
	}
	if ed.dirty || len(ed.site.CSS) != DefaultLimits().PageBytes {
		t.Fatalf(
			"a rejected edit changed the page: dirty %v, css %d bytes",
			ed.dirty, len(ed.site.CSS),
		)
	}
}

// A copied anchor that misses is usually off by a few characters. Naming the
// current lines around the closest piece of old is more useful than the label.
func TestEditMissShowsTheCurrentLines(t *testing.T) {
	ed := newEditor(Site{CSS: ".header {\n  color: red;\n  padding: 14px;\n}"})
	got := ed.run("edit", args(t, map[string]string{
		"target": "css",
		"old":    ".header {\n  color: blue;\n  padding: 14px;\n}",
		"new":    ".header {\n  color: blue;\n  padding: 14px;\n}",
	}))
	if !strings.HasPrefix(got, "rejected: old text not found in css") {
		t.Fatalf("got %q, want a not-found rejection", got)
	}
	if !strings.Contains(got, "2: color: red;") {
		t.Fatalf("got %q, want the line where the anchor matched", got)
	}
	if !strings.Contains(got, "The css now reads:") || strings.Contains(got, "%s") {
		t.Errorf("got %q, want the target field filled into the hint", got)
	}
}

// With no piece of old in the field, the reply says how big the field is so
// the model stops guessing a bigger anchor.
func TestEditMissWithoutACloseAnchorNamesTheFieldSize(t *testing.T) {
	ed := newEditor(Site{CSS: "a{color:red}\nb{margin:0}\nc{padding:0}\nd{border:0}"})
	got := ed.run("edit", args(t, map[string]string{
		"target": "css", "old": "nothing like this appears", "new": "x",
	}))
	if !strings.Contains(got, "has 4 lines") {
		t.Fatalf("got %q, want the field size", got)
	}
}

// An ambiguous anchor names each place by line, so the model can see what the
// two copies have in common and include the text that differs.
func TestEditAmbiguousMatchNamesBothLines(t *testing.T) {
	ed := newEditor(Site{CSS: "a{color:red}\nb{color:red}"})
	got := ed.run("edit", args(t, map[string]string{
		"target": "css", "old": "color:red", "new": "color:blue",
	}))
	for _, want := range []string{"matches 2 places", "line 1: a{color:red}", "line 2: b{color:red}"} {
		if !strings.Contains(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if ed.dirty {
		t.Fatal("an ambiguous edit marked the site dirty")
	}
}

// A field the tool schema does not define is a schema mistake the model can
// fix at once, so the result names the field and shows the call shape it can
// send instead. Broken JSON still takes the resample path.
func TestUnknownToolFieldIsRejectedWithTheCorrectedCall(t *testing.T) {
	ed := newEditor(Site{
		HTML:          PostsPlaceholder,
		JournalSchema: `{"moves":{"rules":3}}`,
	})

	got := ed.run(
		"set_journal_schema",
		`{"keys":[{"name":"moves","latest_ignore":true}]}`,
	)
	for _, want := range []string{"rejected:", `"latest_ignore"`} {
		if !strings.Contains(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if ed.dirty {
		t.Fatal("a rejected schema write marked the site dirty")
	}
	if ed.rejected != 1 {
		t.Errorf("rejected = %d, want 1", ed.rejected)
	}

	// The corrected call, sent next round, lands.
	_, example, ok := strings.Cut(got, "{")
	if !ok {
		t.Fatalf("rejection gives no corrected call: %q", got)
	}
	got = ed.run("set_journal_schema", "{"+example)
	if got != "ok" {
		t.Fatalf("corrected call = %q, want ok", got)
	}
	moves := ParseJournalSchema(ed.site.JournalSchema)["moves"]
	if !moves.Latest || moves.Rules != 3 {
		t.Errorf("the corrected call gave moves %+v, want latest at rules 3", moves)
	}

	got = ed.run("edit", `{"target":"html","targett":"css","old":"","new":"<p>x</p>"}`)
	if !strings.Contains(got, `"targett"`) ||
		!strings.Contains(got, `{"target":"html","old":"<h1>","new":"<h2>"}`) {
		t.Errorf("edit unknown field = %q, want the field and a corrected example", got)
	}

	// A required field keeps its own rejection; only fields the schema does
	// not know come back as unknown.
	got = ed.run("done", `{"reason":"ok","mood":"happy"}`)
	if !strings.Contains(got, `"mood"`) {
		t.Errorf("done unknown field = %q, want the field name", got)
	}

	before := ed.badArguments
	got = ed.run("say", `{"text":`)
	if !strings.HasPrefix(got, "rejected: arguments are not valid JSON") {
		t.Errorf("broken JSON = %q, want the resample-path rejection", got)
	}
	if ed.badArguments != before+1 {
		t.Errorf("badArguments = %d, want %d", ed.badArguments, before+1)
	}
}

// Dropping a journal key the page still opens is a write that will be
// refused, so the schema result says which key and why.
func TestSetJournalSchemaWarnsWhenItDropsAnOpenKey(t *testing.T) {
	ed := newEditor(Site{
		HTML: `<script>var chat = bd.journal("chat");` +
			`var moves = bd.journal("moves");</script>` + PostsPlaceholder,
		JournalSchema: `{"chat":{"max":100},"moves":{"max":300}}`,
	})
	got := ed.run("set_journal_schema", `{"keys":[{"name":"chat","max":100}]}`)
	for _, want := range []string{"warning", "moves", "refused"} {
		if !strings.Contains(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if strings.Contains(got, "chat") {
		t.Errorf("got %q, want only the dropped key named", got)
	}
}

// A key the page never opened is not a warning when the schema drops it.
func TestSetJournalSchemaDoesNotWarnForAnUnopenedKey(t *testing.T) {
	ed := newEditor(Site{
		HTML:          `<script>var chat = bd.journal("chat");</script>` + PostsPlaceholder,
		JournalSchema: `{"chat":{"max":100},"moves":{"max":300}}`,
	})
	got := ed.run("set_journal_schema", `{"keys":[{"name":"chat","max":100}]}`)
	if got != "ok" {
		t.Fatalf("got %q, want ok: the page does not open the dropped key", got)
	}
}

// Missing required fields are rejected, including explicit null, while a
// deliberate empty string is still accepted.
func TestRequiredToolArgumentsAreEnforced(t *testing.T) {
	ed := newEditor(Site{
		CSS:  "body{margin:0}",
		HTML: "<main>" + PostsPlaceholder + "</main>",
	})
	for _, arguments := range []string{
		`{"target":"css","old":"body{margin:0}"}`,
		`{"target":"css","old":"body{margin:0}","new":null}`,
		`{"target":"html"}`,
		`null`,
	} {
		got := ed.run("edit", arguments)
		if !strings.HasPrefix(got, "rejected:") {
			t.Errorf("edit %s = %q, want a rejection", arguments, got)
		}
		if ed.site.CSS != "body{margin:0}" || ed.dirty {
			t.Fatalf("edit %s changed the page: %+v", arguments, ed.site)
		}
	}
	if got := ed.run(
		"edit",
		`{"target":"css","old":"body{margin:0}","new":""}`,
	); got != "ok" || ed.site.CSS != "" || !ed.dirty {
		t.Fatalf("deliberate empty new = %q, css %q, dirty %v", got, ed.site.CSS, ed.dirty)
	}
}

func TestSchemaToolsNeedKeysAndAcceptAnEmptyArray(t *testing.T) {
	ed := newEditor(Site{
		StateSchema:   `{"coins":{"op":"counter"}}`,
		JournalSchema: `{"moves":{"max":10}}`,
	})
	for _, call := range []struct {
		name, arguments string
	}{
		{"set_state_schema", `{}`},
		{"set_state_schema", `{"keys":null}`},
		{"set_state_schema", `null`},
		{"set_journal_schema", `{}`},
		{"set_journal_schema", `{"keys":null}`},
	} {
		got := ed.run(call.name, call.arguments)
		if !strings.HasPrefix(got, "rejected:") {
			t.Errorf("%s %s = %q, want a rejection", call.name, call.arguments, got)
		}
		if ed.site.StateSchema != `{"coins":{"op":"counter"}}` ||
			ed.site.JournalSchema != `{"moves":{"max":10}}` || ed.dirty {
			t.Fatalf("%s %s changed the schemas: %+v", call.name, call.arguments, ed.site)
		}
	}
	if got := ed.run("set_state_schema", `{"keys":[]}`); got != "ok" {
		t.Fatalf("clearing state schema = %q, want ok", got)
	}
	if len(ParseStateSchema(ed.site.StateSchema)) != 0 {
		t.Errorf("state schema was not cleared: %q", ed.site.StateSchema)
	}
	if got := ed.run("set_journal_schema", `{"keys":[]}`); got != "ok" {
		t.Fatalf("clearing journal schema = %q, want ok", got)
	}
	if len(ParseJournalSchema(ed.site.JournalSchema)) != 0 {
		t.Errorf("journal schema was not cleared: %q", ed.site.JournalSchema)
	}
}

func TestDoneSayAndSkillNeedTheirRequiredFields(t *testing.T) {
	ed := newEditor(Site{})
	for _, arguments := range []string{`{}`, `{"reason":null}`, `null`} {
		got := ed.run("done", arguments)
		if !strings.HasPrefix(got, "rejected:") {
			t.Errorf("done %s = %q, want a rejection", arguments, got)
		}
		if ed.done || ed.reason != "" {
			t.Fatalf("done %s ended the turn", arguments)
		}
	}
	if got := ed.run("done", `{"reason":""}`); got != "ok" || !ed.done || ed.reason != "" {
		t.Fatalf("deliberate empty reason = %q, done %v, reason %q", got, ed.done, ed.reason)
	}

	other := newEditor(Site{})
	for _, call := range []struct{ name, arguments string }{
		{"load_skill", `{}`},
		{"load_skill", `{"name":null}`},
		{"say", `{}`},
		{"say", `{"text":null}`},
	} {
		if got := other.run(call.name, call.arguments); !strings.HasPrefix(got, "rejected:") {
			t.Errorf("%s %s = %q, want a rejection", call.name, call.arguments, got)
		}
	}
}

// A second done in the same response is rejected instead of overwriting the
// accepted terminal decision.
func TestDuplicateDoneCallsInOneResponseAreRejected(t *testing.T) {
	ed := newEditor(Site{})
	first := ed.run(
		"done",
		`{"reason":"first","reply":"hello","notes":"keep this"}`,
	)
	second := ed.run(
		"done",
		`{"reason":"second","reply":"bye","notes":"replace it"}`,
	)
	if first != "ok" || !strings.HasPrefix(second, "rejected:") {
		t.Fatalf("first = %q, second = %q", first, second)
	}
	if ed.reason != "first" || ed.reply != "hello" ||
		ed.notes == nil || *ed.notes != "keep this" || ed.rejected != 1 {
		t.Fatalf("terminal state = reason %q, reply %q, notes %v, rejected %d",
			ed.reason, ed.reply, ed.notes, ed.rejected)
	}
}
