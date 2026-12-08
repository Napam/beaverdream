// Package webmaster asks the model to rewrite the site. It owns the loop, the
// tool surface, and the rules about what the model may write.
package webmaster

import (
	"encoding/json"
	"fmt"
	"html"
	"math/rand/v2"
	"regexp"
	"strings"
	"time"
)

// PostsPlaceholder marks where the code-owned post list goes inside the page.
// The list stays out of the model's hands so a post can never vanish just
// because the model rewrote the page without it.
const PostsPlaceholder = "{{posts}}"

// Site is one version of the page: the body markup and a stylesheet.
// StateSchema and Shared belong to the model-declared shared state, not to the
// version row itself.
type Site struct {
	Version       int64
	CSS           string
	HTML          string
	StateSchema   string
	Shared        map[string]json.RawMessage
	JournalSchema string
	Journal       map[string]JournalState
	// JournalRulesUsed is the highest rules number stored under each key
	// with rows, declared or not. Only the schema tool reads it.
	JournalRulesUsed map[string]int
	// Holdings totals every key visitors hold, declared now or not. Only the
	// prompt reads it, to show the visitor counters and the hidden ones.
	Holdings []HoldingTotal
	// Mine and Tops seed the $mine and $tops signals on the first render.
	// Mine is this visitor's own holdings; Tops holds raw JSON so the page
	// package does not need the handler's row type.
	Mine map[string]int64
	// Rates is whole units per second this visitor earns of each earn key,
	// 0 omitted. MineAt is the server unix milliseconds Mine and Rates were
	// read: Mine already holds income up to then.
	Rates  map[string]int64
	MineAt int64
	Tops   json.RawMessage
	// JournalCursor is the newest journal row id when the page was rendered.
	// The live stream pushes every row after it.
	JournalCursor    int64
	Visitor          string
	Name             string
	Plain            bool
	ChangesSinceHeal int
	// LastTurnFailed is true when the newest finished changeset failed, so the
	// shell shows the cross instead of the checkmark.
	LastTurnFailed bool
	// WorldID is the world's immutable registry id. Code-owned browser
	// storage is keyed by it, so a reused slug cannot load a deleted world's
	// saves or drafts. Empty keeps the root keys used by tests and a page
	// served without a world.
	WorldID string
	// WorldSlug is the world's address name. It is shown to page scripts but
	// never used as a storage key.
	WorldSlug string
	// BasePath is where the world is mounted, without a trailing slash, for
	// example "/worlds/heroes". Empty mounts it at the root.
	BasePath string
	// AccountURL is the app's account page. Empty uses "/account". The app
	// owns sign-in, so the page only links to it.
	AccountURL string
	// Datastar is the script path the page loads. Empty uses DatastarPath.
	Datastar string
	// Three is the path the page's import map gives the bare name "three".
	// Empty uses ThreePath.
	Three string
	// ThreeAddons is the path the import map gives "three/addons". Empty
	// uses ThreeAddonsPath.
	ThreeAddons string
	// Zzfx is the path the import map gives "zzfx". Empty uses ZzfxPath.
	Zzfx string
}

// baseURL is the world's mount path without a trailing slash. It is the
// prefix every code-owned runtime endpoint and reload link uses.
func (s Site) baseURL() string {
	base := strings.TrimSpace(s.BasePath)
	for len(base) > 1 && strings.HasSuffix(base, "/") {
		base = strings.TrimSuffix(base, "/")
	}
	if base == "/" {
		return ""
	}
	return base
}

// endpoint joins the world's mount path to one code-owned route.
func (s Site) endpoint(path string) string {
	return s.baseURL() + path
}

// storeRoot is the prefix for every browser key the page runtime owns. The
// world id, not the slug, keeps a renamed or reused world from seeing another
// world's saved state.
func (s Site) storeRoot() string {
	if s.WorldID == "" {
		return "bd:"
	}
	return "bd:" + s.WorldID + ":"
}

// accountHref is the app account link in the code-owned footer.
func (s Site) accountHref() string {
	if s.AccountURL == "" {
		return "/account"
	}
	return s.AccountURL
}

// HoldingTotal is how much of one visitor counter everyone holds together,
// and by how many visitors.
type HoldingTotal struct {
	Key     string
	Total   int64
	Holders int64
}

// Post is one message in the room.
type Post struct {
	ID int64
	// Author is the display name shown on the page.
	Author string
	// AuthorID is the stable identity id the page scripts see as
	// data-author-id. It stays distinct when two people share a display
	// name.
	AuthorID string
	Body     string
	// When is the post's time as it reads in UTC, for data-when and the
	// no-JavaScript fallback.
	When string
	// At is the same time as RFC3339, so the page script can show it in the
	// viewer's timezone. Empty leaves the post without a time element.
	At string
	// Kind is TurnPost for a visitor post and TurnReply for the webmaster's
	// answer. Only Kind marks a reply: a visitor can call themselves
	// webmaster.
	Kind string
}

// BaseCSS is prepended to every render. It holds only what the code-owned
// markup needs: the color and font variables, and the styles for the posts
// and the name link. The page layout belongs to the model's stylesheet, so a
// rewrite starts from a blank body, not from a column it has to undo.
const BaseCSS = `
:root{
  --bg:#f2efe6;
  --panel:#fbf9f2;
  --fg:#1f1f1f;
  --accent:#34345c;
  --name:#117743;
  --muted:#6b6b63;
  --border:#cfc8b8;
  --font:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,Helvetica,Arial,sans-serif;
}
*{box-sizing:border-box}
body{background:var(--bg);color:var(--fg);font-family:var(--font);line-height:1.6;font-size:16px}
.post{background:var(--panel);border:1px solid var(--border);border-radius:2px;padding:.65em .75em;margin-bottom:.55em}
.post-head{display:flex;gap:.5em;align-items:baseline;font-size:.82em;flex-wrap:wrap}
.post-author{color:var(--name);font-weight:700}
.post-when{color:var(--muted)}
.post-no{color:var(--muted);margin-left:auto}
.post-body{white-space:pre-wrap;margin-top:.3em;overflow-wrap:anywhere}
.post-body .quote{color:#789922}
.post-body .post-ref{color:var(--accent);text-decoration:underline}
.post-webmaster{border-left:3px solid var(--accent)}
.post-webmaster .post-author{color:var(--accent)}
.empty{color:var(--muted);font-style:italic}
.beaver-id{margin:1.25em;font-size:.75em;color:var(--muted);text-align:right}
.beaver-id a{color:var(--muted)}
.beaver-id a:hover{color:var(--accent)}
`

var postRefPattern = regexp.MustCompile(`&gt;&gt;(\d+)`)

// RenderPosts turns stored posts into the markup that replaces
// PostsPlaceholder. Everything is escaped: post bodies are untrusted input.
// The small post conventions survive escaping: lines that start with > are
// greentext, and >>12 links to another post.
func RenderPosts(posts []Post) string {
	if len(posts) == 0 {
		return `<p class="empty">no posts yet</p>`
	}
	var b strings.Builder
	for _, p := range posts {
		author := p.Author
		if author == "" {
			author = "anon"
		}
		authorID := p.AuthorID
		if authorID == "" {
			authorID = author
		}
		class, kind := "post", TurnPost
		if p.Kind == TurnReply {
			class, kind = "post post-webmaster", TurnReply
		}
		when := `<time class="post-when">` + html.EscapeString(p.When) + `</time>`
		if p.At != "" {
			when = `<time class="post-when" data-bd-time="short" datetime="` +
				html.EscapeString(p.At) + `">` + html.EscapeString(p.When) + `</time>`
		}
		fmt.Fprintf(
			&b,
			`<article class="%s" id="p%d" data-id="%d" data-kind="%s" data-author="%s" data-author-id="%s" data-when="%s">`+
				`<div class="post-head">`+
				`<span class="post-author">%s</span>`+
				`%s`+
				`<span class="post-no">No.%d</span></div>`+
				`<div class="post-body">%s</div></article>`,
			class,
			p.ID,
			p.ID,
			kind,
			html.EscapeString(authorID),
			html.EscapeString(authorID),
			html.EscapeString(p.When),
			html.EscapeString(author),
			when,
			p.ID,
			renderPostBody(p.Body),
		)
	}
	return b.String()
}

// renderPostBody escapes a post line by line, then adds greentext and quote
// links. Escaping happens before either feature, so a body cannot smuggle
// markup in.
func renderPostBody(body string) string {
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		escaped := postRefPattern.ReplaceAllString(
			html.EscapeString(line),
			`<a class="post-ref" href="#p$1">&gt;&gt;$1</a>`,
		)
		if strings.HasPrefix(line, ">") && !strings.HasPrefix(line, ">>") {
			lines[i] = `<span class="quote">` + escaped + `</span>`
		} else {
			lines[i] = escaped
		}
	}
	return strings.Join(lines, "\n")
}

// FormatWhen renders a stored timestamp for a post header, falling back to the
// raw value if it ever changes shape.
func FormatWhen(s string) string {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return s
	}
	return t.Format("Jan 2 15:04")
}

// busyCSS animates the code-owned spinner. It is separate from BaseCSS so the
// keyframes survive whatever the model writes over the page variables. The
// turn is a custom property so the reduced-motion rule can stop it: an inline
// important animation would beat a stylesheet important one.
const busyCSS = `<style>
@keyframes bd-busy-spin { to { transform: rotate(var(--bd-busy-turn, 1turn)) } }
@media (prefers-reduced-motion: reduce) {
  #bd-busy-ring { --bd-busy-turn: 0turn }
}
</style>`

// BusyIndicator is the code-owned spinner. The live stream patches it whole
// when a rewrite is queued, starts or ends. Every rule on the container is
// inline and important, so a model stylesheet cannot move or hide it. The ring
// spins inside the container: the container's transform lock is important, and
// an important declaration beats an animation on the same element.
func BusyIndicator(busy bool) string {
	display := "none"
	if busy {
		display = "block"
	}
	return `<div id="bd-busy" role="status" aria-label="updating the page" ` +
		`style="display:` + display + `!important;` + lockedBox +
		`top:11px!important;left:11px!important;width:14px!important;height:14px!important;` +
		`pointer-events:none!important"><span id="bd-busy-ring" ` +
		`style="display:block!important;width:100%!important;height:100%!important;` +
		`box-sizing:border-box!important;border-radius:50%!important;` +
		`border-width:2px!important;border-style:solid!important;` +
		`border-color:rgba(127,127,127,.4)!important;border-top-color:rgba(127,127,127,.9)!important;` +
		`animation:bd-busy-spin .7s linear infinite!important"></span></div>`
}

// Progress is what a page may know about a running rewrite. It carries a
// coarse phase, how long the turn has run, the names of the posters (the rest
// counted in More), how many requests wait behind it, one row per round and
// the last few finished turns. Of the model's words it carries only the say
// and reply text and the tail of the live round's reasoning, never other
// arguments or results.
type Progress struct {
	Phase   string
	Elapsed time.Duration
	Queued  int
	Authors []string
	More    int
	// Rounds is the current turn's rounds, newest first.
	Rounds []ProgressRound
	// Earlier counts finished rounds past the ones listed.
	Earlier int
	Recent  []ProgressTurn
	// Failed is set when idle and the newest finished turn failed. RetryURL
	// is the retry route, set only when players may retry it: empty hides the
	// button.
	Failed   bool
	RetryURL string
	// AdminURL is the world's admin page, set only for an admin viewer: empty
	// shows no link.
	AdminURL string
}

// ProgressRound is one round of the running turn: Phase is "done" for a
// finished round, whose Label names what it did in plain words. Texts is what
// it said in the room (say and reply). Live marks the round in flight. Thinking
// is the tail of the live round's reasoning, already compact and cut to
// MaxThinkingLen; finished rounds leave it empty.
type ProgressRound struct {
	Phase    string
	Live     bool
	Label    string
	Elapsed  time.Duration
	Texts    []string
	Thinking string
}

// ProgressTurn is one finished changeset: Status is changed, kept, silent,
// failed or stopped, At is the stored RFC 3339 start time. Expandable rows
// open to show Reason, the error of a failed turn or else the webmaster's
// short log line, already redacted, collapsed and cut to MaxReasonLen; empty
// means none was recorded. An admin instruction and a stop are not expandable
// and carry no text.
type ProgressTurn struct {
	ID         int64
	Status     string
	At         string
	Duration   time.Duration
	Posts      int
	Expandable bool
	Reason     string
}

// lockedBox is the inline style that keeps a code-owned box on screen: shown,
// opaque, unclipped, untransformed and fixed above the page. The spinner, the
// progress wrapper, button and panel all start from it.
const lockedBox = `visibility:visible!important;opacity:1!important;transform:none!important;translate:none!important;` +
	`scale:1!important;rotate:none!important;clip-path:none!important;clip:auto!important;` +
	`filter:none!important;position:fixed!important;z-index:2147483647!important;` +
	`box-sizing:border-box!important;`

func progressGet(base string) string {
	return `@get('` + base + `/progress', {filterSignals: {include: /^_bdProgress$/, exclude: /^$/}})`
}

// ProgressPopup is the code-owned wrapper of the progress button and panel.
// The button opens the panel by starting the progress stream, and closing it
// (the button again, Escape, a click outside) cancels that stream: Datastar
// aborts the earlier request to the same URL, and the server answers the
// closing request with a hidden panel. The open flag is the local signal
// _bdProgress, sent only to that URL. It stays open until the player closes
// it, so the wrapper is never patched after the page loads: the busy patch
// replaces only the button, and the stream only the panel. The flag is kept in
// this tab's sessionStorage while open, so a reload or a form post reopens the
// panel at load and starts its stream; a closed popup stores and requests
// nothing. Every rule here is
// inline and important, so a model stylesheet cannot move or hide the
// wrapper. This, ProgressButton, ProgressPanel and progressCSS hold all of the
// popup's markup and styling.
func ProgressPopup(base, state string) string {
	closeIfOpen := `$_bdProgress && ($_bdProgress = false, ` + progressGet(base) + `)`
	key := `'bd-progress:` + base + `'`
	return `<div id="bd-progress-box" style="display:contents!important;` + lockedBox + `"` +
		progressAttr(
			"data-signals",
			`{_bdProgress: (() => { try { return sessionStorage.getItem(`+key+`) === '1' } catch (e) { return false } })()}`,
		) +
		progressAttr("data-init", `$_bdProgress && `+progressGet(base)) +
		progressAttr(
			"data-effect",
			`try { $_bdProgress ? sessionStorage.setItem(`+key+`, '1') : sessionStorage.removeItem(`+key+`) } catch (e) {}`,
		) +
		progressAttr("data-on:click__outside", closeIfOpen) +
		progressAttr("data-on:keydown__window", `evt.key === 'Escape' && `+closeIfOpen) + `>` +
		ProgressButton(base, state) + ProgressPanel(nil) + `</div>`
}

func progressAttr(name, value string) string {
	return ` ` + name + `="` + html.EscapeString(value) + `"`
}

// The states of the progress button: the spinner turns while busy, a
// checkmark shows when idle, and a muted red cross when the newest finished
// turn failed.
const (
	ProgressBusy   = "busy"
	ProgressIdle   = "idle"
	ProgressFailed = "failed"
)

// ProgressButton is the button the spinner sits in. It is a small frosted
// tile: while a rewrite is queued or running the spinner turns in the middle
// of it, and when idle it holds a checkmark, or a cross after a failed turn,
// drawn as inline SVG. It is always visible, so the popup opens at any time.
// The live stream patches it with the spinner. The glyph and the ring keep
// the same inline important colors at rest, hover and open, so no page rule can
// blank them; hover only draws the dark tile behind them.
func ProgressButton(base, state string) string {
	const svg = `<svg class="bd-pg-check%s" width="17" height="17" viewBox="0 0 14 14" ` +
		`aria-hidden="true" style="display:block!important;opacity:1!important;visibility:visible!important;color:%s!important">` +
		`<path d="%s" style="fill:none!important;stroke:currentColor!important;opacity:1!important" ` +
		`stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/></svg>`
	label, glyph := "what the webmaster is doing", ""
	switch state {
	case ProgressIdle:
		label = "what the webmaster did"
		glyph = fmt.Sprintf(svg, "", "#9a9aa3", "M2.5 7.5l3 3 6-7")
	case ProgressFailed:
		label = "the last update failed"
		glyph = fmt.Sprintf(svg, " bd-pg-cross", "#f87171",
			"M3.5 3.5l7 7M10.5 3.5l-7 7")
	}
	return `<button id="bd-progress-btn" type="button" aria-controls="bd-progress" ` +
		`aria-label="` + label + `"` +
		progressAttr("data-attr:aria-expanded", `$_bdProgress ? 'true' : 'false'`) +
		progressAttr("data-on:click", `$_bdProgress = !$_bdProgress; `+progressGet(base)) +
		` style="display:flex!important;align-items:center!important;` +
		`justify-content:center!important;` + lockedBox +
		`top:0!important;left:0!important;width:36px!important;height:36px!important;` +
		`padding:0!important;margin:0!important;border:0!important;border-radius:0!important;` +
		`background:transparent!important;pointer-events:auto!important;` +
		`color:#9a9aa3!important;cursor:pointer!important">` + glyph + `</button>`
}

var progressText = map[string]string{
	"queued":    "Waiting for its turn",
	"thinking":  "Thinking it over",
	"writing":   "Writing the update",
	"tools":     "Changing the page",
	"finishing": "Almost done",
	"idle":      "Nothing running right now",
}

// progressCSS styles the button and the panel: one frosted surface, a header,
// a timeline of the running turn's rounds and a list of recent turns. Every
// color is a literal, never a custom property, so a page's variables cannot
// reach the panel. The panel's own box is inline and important in
// ProgressPanel; everything inside it is classed and scoped here. Display and
// color rules are important, so a model stylesheet that hides spans or divs
// wholesale or recolors them cannot empty the panel. Motion stops under
// reduced motion.
const progressCSS = `<style>
#bd-progress-btn .bd-pg-check{transition:transform .16s ease}
#bd-progress-btn::before{content:"";position:absolute;left:50%;top:50%;z-index:-1;box-sizing:border-box;width:28px;height:28px;translate:-50% -50%;background:transparent;border:1px solid transparent;transition:background-color .16s ease,border-color .16s ease,box-shadow .16s ease}
#bd-progress-btn:hover::before,#bd-progress-btn:focus-visible::before,#bd-progress-btn[aria-expanded="true"]::before{background:rgba(0,0,0,.6);border-color:rgba(255,255,255,.1);box-shadow:0 1px 3px rgba(0,0,0,.3),0 1px 2px -1px rgba(0,0,0,.3);backdrop-filter:blur(12px)}
#bd-progress-btn *{visibility:visible!important}
#bd-progress-btn:hover .bd-pg-check{transform:scale(1.1)}
#bd-progress-btn:active .bd-pg-check{transform:scale(.9)}
#bd-progress-btn:focus-visible{outline:2px solid rgba(160,160,170,.6);outline-offset:0}
@keyframes bd-pg-pulse { 50% { opacity: .3 } }
#bd-progress{font-variant-numeric:tabular-nums;scrollbar-width:thin;scrollbar-color:rgba(255,255,255,.1) transparent;overscroll-behavior:contain}
#bd-progress::-webkit-scrollbar{width:10px}
#bd-progress::-webkit-scrollbar-thumb{background:rgba(255,255,255,.1);border:3px solid transparent;background-clip:padding-box;border-radius:0}
#bd-progress *{box-sizing:border-box;font-family:inherit;visibility:visible!important}
#bd-pg-inner{display:block!important;opacity:1;translate:0 0;transition:opacity .18s ease,translate .18s ease}
@starting-style { #bd-pg-inner{opacity:0;translate:0 -6px} }
#bd-progress .bd-pg-head{display:grid!important;grid-template-columns:1fr auto;align-items:baseline;gap:0 10px;padding:12px 14px 13px}
#bd-progress .bd-pg-elapsed{display:block!important;font:12px/1 ui-monospace,monospace;color:#b4b4bb!important}
#bd-progress .bd-pg-phase{display:block!important;font-size:15px;font-weight:600;letter-spacing:-.01em;color:#f4f4f5!important}
#bd-progress .bd-pg-retry{display:inline-block!important;grid-column:1/-1;justify-self:start;margin-top:9px;padding:4px 13px;border:1px solid rgba(255,255,255,.1);border-radius:0;background:rgba(255,255,255,.07);color:#f4f4f5!important;font:inherit;font-size:12px;cursor:pointer}
#bd-progress .bd-pg-retry:hover{border-color:#b4b4bb}
#bd-progress .bd-pg-who{display:block!important;grid-column:1/-1;margin-top:3px;font-size:12px;color:#b4b4bb!important;overflow-wrap:anywhere}
#bd-progress .bd-pg-steps{display:block!important;padding:0 14px 4px}
#bd-progress .bd-pg-step{position:relative;display:block!important;padding:0 0 12px 19px}
#bd-progress .bd-pg-step::before{content:"";position:absolute;left:1px;top:5px;width:7px;height:7px;border-radius:50%;background:rgba(0,0,0,.6);border:1.5px solid rgba(255,255,255,.1)}
#bd-progress .bd-pg-step::after{content:"";position:absolute;left:4px;top:14px;bottom:1px;width:1px;background:rgba(255,255,255,.1)}
#bd-progress .bd-pg-step:last-child::after{display:none}
#bd-progress .bd-pg-step-live::before{background:#38bdf8;border-color:transparent;box-shadow:0 0 0 2px rgba(56,189,248,.14);animation:bd-pg-pulse 1.6s ease-in-out infinite}
#bd-progress .bd-pg-more{display:block!important;padding:0 0 10px 19px;font-size:12px;color:#b4b4bb!important}
#bd-progress .bd-pg-row{display:flex!important;align-items:baseline;gap:10px}
#bd-progress .bd-pg-step-name{display:block!important;flex:1 1 auto;font-size:13px;color:#f4f4f5!important}
#bd-progress .bd-pg-step-live .bd-pg-step-name{font-weight:600}
#bd-progress .bd-pg-quote{display:block!important;margin-top:7px;padding:7px 10px;border:1px solid rgba(255,255,255,.1);border-radius:0;background:rgba(255,255,255,.07);color:#f4f4f5!important;font-size:12.5px;line-height:1.45;white-space:pre-wrap;overflow-wrap:anywhere}
#bd-progress .bd-pg-think{display:block!important;margin-top:6px;max-height:9em;overflow:hidden;color:#b4b4bb!important;font-size:12px;font-style:italic;line-height:1.45;overflow-wrap:anywhere}
#bd-progress .bd-pg-naps{display:block!important;margin-bottom:2px;font-size:10px;font-weight:700;letter-spacing:.09em;text-transform:uppercase;color:#b4b4bb!important}
#bd-progress .bd-pg-sec{display:block!important;padding:11px 14px 12px;border-top:1px solid rgba(255,255,255,.1)}
#bd-progress .bd-pg-label{display:block!important;margin-bottom:7px;font-size:10px;font-weight:700;letter-spacing:.1em;text-transform:uppercase;color:#b4b4bb!important}
#bd-progress .bd-pg-turn{display:flex!important;align-items:center;gap:8px;padding:3px 0;font-size:12px;color:#b4b4bb!important}
#bd-progress .bd-pg-admin{display:inline!important;font-size:12px;color:#b4b4bb!important;text-decoration:underline;cursor:pointer}
#bd-progress .bd-pg-admin:hover{color:#f4f4f5!important}
#bd-progress .bd-pg-item{display:block!important}
#bd-progress .bd-pg-btn{width:100%;margin:0;border:0;border-radius:0;background:transparent;font:inherit;font-size:12px;text-align:left;cursor:pointer}
#bd-progress .bd-pg-btn:hover .bd-pg-when{color:#f4f4f5!important}
#bd-progress .bd-pg-btn:focus-visible{outline:2px solid rgba(160,160,170,.6);outline-offset:0}
#bd-progress .bd-pg-chev{display:block!important;flex:none;width:6px;height:6px;margin:0 2px 2px 0;border:solid currentColor;border-width:0 1.5px 1.5px 0;rotate:45deg;transition:rotate .16s ease}
#bd-progress .bd-pg-open .bd-pg-chev{rotate:-135deg;margin:3px 2px 0 0}
#bd-progress .bd-pg-why{display:none!important;margin:3px 0 6px 14px;padding:7px 10px;border:1px solid rgba(255,255,255,.1);border-radius:0;background:rgba(255,255,255,.07);color:#f4f4f5!important;font-size:12.5px;line-height:1.45;white-space:pre-wrap;overflow-wrap:anywhere}
#bd-progress .bd-pg-open .bd-pg-why{display:block!important}
#bd-progress .bd-pg-sdot{display:block!important;flex:none;width:6px;height:6px;border-radius:50%;background:#b4b4bb}
#bd-progress .bd-pg-ok .bd-pg-sdot{background:#34d399}
#bd-progress .bd-pg-bad .bd-pg-sdot{background:#f87171}
#bd-progress .bd-pg-status{display:block!important;flex:none;color:#f4f4f5!important}
#bd-progress .bd-pg-bad .bd-pg-status{color:#f87171!important}
#bd-progress .bd-pg-when{display:block!important;flex:0 1 auto;overflow:hidden;white-space:nowrap;text-overflow:ellipsis}
#bd-progress .bd-pg-meta{display:block!important;flex:none;margin-left:auto;font:11px ui-monospace,monospace}
@media (prefers-reduced-motion: reduce) {
  #bd-progress-btn,#bd-progress-btn .bd-pg-check,#bd-pg-inner,#bd-progress .bd-pg-chev{transition:none}
  #bd-progress .bd-pg-step-live::before{animation:none}
}
</style>`

func progressDuration(d time.Duration) string {
	secs := int(d.Seconds())
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	return fmt.Sprintf("%dm %ds", secs/60, secs%60)
}

// ProgressPanel is the panel inside ProgressPopup, rendered on the server: nil
// is the hidden panel. It is a header, the running turn's rounds as a timeline
// and the recent turns as a list. Names, tool names and the model's words are
// escaped. Everything sits in bd-pg-inner, which fades in when the panel
// opens: a patch morphs that element instead of inserting it, so the panel
// does not animate again while it is open.
func ProgressPanel(p *Progress) string {
	display, phase := "none", ""
	var body strings.Builder
	if p != nil {
		display, phase = "block", p.Phase
		body.WriteString(`<div id="bd-pg-inner">` + progressHead(p))
		if len(p.Rounds) > 0 {
			body.WriteString(`<div class="bd-pg-steps">`)
			for _, round := range p.Rounds {
				body.WriteString(progressRound(round))
			}
			if p.Earlier > 0 {
				fmt.Fprintf(&body, `<div class="bd-pg-more">and %d earlier steps</div>`, p.Earlier)
			}
			body.WriteString(`</div>`)
		}
		if len(p.Recent) > 0 {
			body.WriteString(
				`<div class="bd-pg-sec"><span class="bd-pg-label">recent turns</span>`,
			)
			for _, turn := range p.Recent {
				body.WriteString(progressTurn(turn))
			}
			body.WriteString(`</div>`)
		}
		if p.AdminURL != "" {
			body.WriteString(`<div class="bd-pg-sec"><a class="bd-pg-admin" href="` +
				html.EscapeString(
					p.AdminURL,
				) + `" target="_blank" rel="noopener">Open in admin</a></div>`)
		}
		body.WriteString(`</div>`)
	}
	return `<div id="bd-progress" data-phase="` + phase + `" style="display:` + display + `!important;` + lockedBox +
		`top:36px!important;left:4px!important;width:min(340px,calc(100vw - 8px))!important;` +
		`max-height:calc(100vh - 44px)!important;overflow:auto!important;padding:0!important;` +
		`margin:0!important;pointer-events:auto!important;background:rgba(0,0,0,.6)!important;` +
		`backdrop-filter:blur(12px)!important;-webkit-backdrop-filter:blur(12px)!important;` +
		`color:#f4f4f5!important;border:1px solid rgba(255,255,255,.1)!important;border-radius:0!important;` +
		`box-shadow:0 1px 3px rgba(0,0,0,.3)!important;` +
		`font:13px/1.45 system-ui,sans-serif!important">` + body.String() + `</div>`
}

// progressHeadText is the panel's top line. It says what the whole turn is
// doing, so it does not repeat the phase of the round below it. The phases
// that show before or after the rounds keep their own words.
func progressHeadText(phase string) string {
	switch phase {
	case "idle", "queued", "finishing":
		return progressText[phase]
	}
	return "Naps is working on the page"
}

// progressHead is the panel's top: a status pill with the elapsed time beside
// it, what the turn is doing in plain words, and who it answers with what
// waits behind it.
func progressHead(p *Progress) string {
	var b strings.Builder
	b.WriteString(`<div class="bd-pg-head">`)
	b.WriteString(
		`<span class="bd-pg-phase">` + html.EscapeString(progressHeadText(p.Phase)) + `</span>`,
	)
	if p.Phase != "queued" && p.Phase != "idle" {
		b.WriteString(`<span class="bd-pg-elapsed">` + progressDuration(p.Elapsed) + `</span>`)
	}
	who := append([]string(nil), p.Authors...)
	if p.More > 0 {
		who = append(who, fmt.Sprintf("%d more", p.More))
	}
	var notes []string
	if p.Failed {
		notes = append(notes, "The last update did not go through.")
	}
	if len(who) > 0 {
		notes = append(notes, "answering "+strings.Join(who, ", "))
	}
	switch {
	case p.Queued == 1:
		notes = append(notes, "1 post waiting")
	case p.Queued > 1:
		notes = append(notes, fmt.Sprintf("%d posts waiting", p.Queued))
	}
	if len(notes) > 0 {
		b.WriteString(`<span class="bd-pg-who">` +
			html.EscapeString(strings.Join(notes, " · ")) + `</span>`)
	}
	if p.RetryURL != "" {
		b.WriteString(`<button id="bd-progress-retry" type="button" class="bd-pg-retry"` +
			progressAttr("data-on:click", `@post('`+p.RetryURL+`')`) + `>Retry</button>`)
	}
	return b.String() + `</div>`
}

// progressRound is one step of the timeline: the node and the connector are
// drawn by progressCSS, so the markup is the phase, the duration and what the
// model said in the room.
func roundName(round ProgressRound) string {
	if round.Label != "" {
		return round.Label
	}
	return progressText[round.Phase]
}

func progressRound(round ProgressRound) string {
	class := "bd-pg-step"
	if round.Live {
		class += " bd-pg-step-live"
	}
	var b strings.Builder
	b.WriteString(`<div class="` + class + `"><div class="bd-pg-row">` +
		`<span class="bd-pg-step-name">` + html.EscapeString(roundName(round)) +
		`</span><span class="bd-pg-elapsed">` + progressDuration(round.Elapsed) + `</span></div>`)
	if round.Thinking != "" {
		b.WriteString(`<div class="bd-pg-think"><span class="bd-pg-naps">Thinking</span>` +
			html.EscapeString(round.Thinking) + `</div>`)
	}
	for _, text := range round.Texts {
		b.WriteString(`<div class="bd-pg-quote"><span class="bd-pg-naps">Naps</span>` +
			html.EscapeString(text) + `</div>`)
	}
	return b.String() + `</div>`
}

// progressTurn is one finished turn: a dot colored by how it ended, the status
// word, when it started in the viewer's zone, and how long it took with how
// many posts it answered.
func progressTurn(turn ProgressTurn) string {
	tone := " bd-pg-ok"
	switch turn.Status {
	case "failed", "stopped":
		tone = " bd-pg-bad"
	case "kept", "silent":
		tone = " bd-pg-off"
	}
	meta := progressDuration(turn.Duration)
	switch {
	case turn.Posts == 1:
		meta += " · 1 post"
	case turn.Posts > 1:
		meta += fmt.Sprintf(" · %d posts", turn.Posts)
	}
	cells := `<span class="bd-pg-sdot"></span>` +
		`<span class="bd-pg-status">` + html.EscapeString(turn.Status) + `</span>` +
		`<time class="bd-pg-when" data-bd-time="short" datetime="` +
		html.EscapeString(turn.At) + `">` + html.EscapeString(FormatWhen(turn.At)) +
		` UTC</time><span class="bd-pg-meta">` + meta + `</span>`
	if !turn.Expandable {
		return `<div class="bd-pg-turn` + tone + `">` + cells + `</div>`
	}
	reason := turn.Reason
	if reason == "" {
		reason = "no reason recorded"
	}
	open := fmt.Sprintf("$_bdt%d", turn.ID)
	return `<div class="bd-pg-item"` +
		progressAttr("data-signals__ifmissing", fmt.Sprintf("{_bdt%d: false}", turn.ID)) +
		progressAttr("data-class:bd-pg-open", open) + `>` +
		`<button type="button" class="bd-pg-turn bd-pg-btn` + tone + `" aria-expanded="false"` +
		progressAttr("data-attr:aria-expanded", open+` ? 'true' : 'false'`) +
		progressAttr("data-on:click", open+` = !`+open) + `>` + cells +
		`<span class="bd-pg-chev"></span></button>` +
		`<div class="bd-pg-why">` + html.EscapeString(reason) + `</div></div>`
}

// PostsContainer wraps the rendered posts in the element the live stream
// patches. display:contents keeps it out of the model's layout, so the posts
// lay out as children of whatever holds {{posts}}.
func PostsContainer(rendered string) string {
	return `<div id="bd-posts" style="display:contents">` + rendered + `</div>`
}

// DatastarPath is where the page loads Datastar from when the server does not
// pass a content-hashed path.
const DatastarPath = "/static/datastar.js"

// ThreePath is where the import map points "three" when the server does not
// pass a content-hashed path. The file is three.js 0.187.0, vendored in
// web/vendor, so model pages need no CDN.
const ThreePath = "/static/three.module.js"

// ThreeAddonsPath is where the import map points "three/addons": a chosen
// set of three.js examples bundled into one file that imports "three".
const ThreeAddonsPath = "/static/three-addons.js"

// ZzfxPath is where the import map points "zzfx": ZzFX 1.4.0, a tiny sound
// synth, vendored in web/vendor as an ES module.
const ZzfxPath = "/static/zzfx.js"

// FaviconPath is the beaver icon the code-owned pages put in their tab. The
// path is literal, not content-hashed: the document builders do not know the
// static root, and a 885-byte icon is not worth threading one through.
const FaviconPath = "/static/assets/beaver.svg"

// LiveCursor is what an open page has already shown. The page holds it as the
// _bd signal and sends it whenever its stream opens, so a reconnect resumes
// from the page, not from the start.
type LiveCursor struct {
	Version int64 `json:"version"`
	Post    int64 `json:"post"`
	Journal int64 `json:"journal"`
}

// visitorSignals is the first $mine, $rates and $tops, never nil, so markup
// bound to them has something to read before the stream connects.
func visitorSignals(site Site) (mine, rates map[string]int64, tops json.RawMessage) {
	mine, rates = site.Mine, site.Rates
	if mine == nil {
		mine = map[string]int64{}
	}
	if rates == nil {
		rates = map[string]int64{}
	}
	tops = site.Tops
	if len(tops) == 0 || !json.Valid(tops) {
		tops = json.RawMessage(`{}`)
	}
	return mine, rates, tops
}

// liveMount is the hidden element that opens the page's one live stream. Its
// signals carry the cursor, the shared state, which model markup reads as
// $shared.KEY, and the visitor's holdings and the top holders as $mine and
// $tops. Only _bd goes to /live; the leading underscore keeps it out of every
// @post the model writes.
func liveMount(site Site, newestPost int64) string {
	state := site.Shared
	if state == nil {
		state = map[string]json.RawMessage{}
	}
	mine, rates, tops := visitorSignals(site)
	signals, err := json.Marshal(struct {
		BD     LiveCursor                 `json:"_bd"`
		Shared map[string]json.RawMessage `json:"shared"`
		Mine   map[string]int64           `json:"mine"`
		MineAt int64                      `json:"mineAt"`
		Rates  map[string]int64           `json:"rates"`
		Tops   json.RawMessage            `json:"tops"`
	}{
		BD: LiveCursor{
			Version: site.Version,
			Post:    newestPost,
			Journal: site.JournalCursor,
		},
		Shared: state,
		Mine:   mine,
		MineAt: site.MineAt,
		Rates:  rates,
		Tops:   tops,
	})
	if err != nil {
		signals = []byte(`{"_bd":{},"shared":{},"mine":{},"mineAt":0,"rates":{},"tops":{}}`)
	}
	// retry always: a clean close (a deploy) reconnects too. The jitter keeps
	// every tab from reconnecting in the same instant.
	retry := 1000 + rand.IntN(2000)
	init := fmt.Sprintf(
		`@get('%s', {retry: 'always', retryMaxCount: Infinity, retryInterval: %d, `+
			`filterSignals: {include: /^_bd\./, exclude: /^$/}})`,
		site.endpoint("/live"),
		retry,
	)
	return `<div id="bd-live" hidden data-signals="` + html.EscapeString(string(signals)) +
		`" data-init="` + html.EscapeString(init) + `"></div>`
}

// journalKeyConfig is one key as the client runtime gets it. Rules is the
// number this page's code was written for; the runtime holds it for the life
// of the tab. Max is the same row window the server keeps.
type journalKeyConfig struct {
	Match int `json:"match"`
	Rules int `json:"rules"`
	Max   int `json:"max,omitempty"`
}

// recipeConfig is one recipe as the client runtime gets it, so bd.state.price
// can add up what a trade costs without a request.
type recipeConfig struct {
	Cost   map[string]int64 `json:"cost"`
	Gain   map[string]int64 `json:"gain"`
	Growth float64          `json:"growth,omitempty"`
}

// journalConfig is the data the client runtime needs: who is looking, and the
// declared journal keys with their current match, rules number and row limit.
// The row count and recent rows the prompt uses stay out of the page.
func journalConfig(site Site) []byte {
	keys := make(map[string]journalKeyConfig, len(site.Journal))
	for key, state := range site.Journal {
		keys[key] = journalKeyConfig{Match: state.Match, Rules: state.Rules, Max: state.Max}
	}
	mine, rates, tops := visitorSignals(site)
	var recipes map[string]recipeConfig
	for name, def := range ParseStateSchema(site.StateSchema) {
		if def.Op != "recipe" {
			continue
		}
		if recipes == nil {
			recipes = map[string]recipeConfig{}
		}
		recipes[name] = recipeConfig{Cost: def.Cost, Gain: def.Gain, Growth: def.Growth}
	}
	data, err := json.Marshal(struct {
		Visitor string                      `json:"visitor"`
		Keys    map[string]journalKeyConfig `json:"keys"`
		Mine    map[string]int64            `json:"mine"`
		MineAt  int64                       `json:"mineAt,omitempty"`
		Rates   map[string]int64            `json:"rates,omitempty"`
		Recipes map[string]recipeConfig     `json:"recipes,omitempty"`
		Tops    json.RawMessage             `json:"tops"`
		// Base is the world mount path the runtime prefixes to its routes.
		Base string `json:"base"`
		// Store is the browser-key root. It carries the immutable world id,
		// so saves and drafts cannot cross worlds that share a slug.
		Store string `json:"store"`
	}{
		Visitor: site.Visitor,
		Keys:    keys,
		Mine:    mine,
		MineAt:  site.MineAt,
		Rates:   rates,
		Recipes: recipes,
		Tops:    tops,
		Base:    site.baseURL(),
		Store:   site.storeRoot(),
	})
	if err != nil {
		return []byte(`{"visitor":"","keys":{},"mine":{},"tops":{},"base":"","store":"bd:"}`)
	}
	return data
}

// SiteDoc builds the page served to visitors. There is no sandbox: the
// model's markup, CSS and scripts are the page. The only code-owned parts are
// the document shell, Datastar and the live stream mount, the live script, the
// post container, the busy spinner, and the small name link. The post form is
// model markup, so it can move it, restyle it, or break it.
func SiteDoc(site Site, posts []Post) string {
	name := site.Name
	if name == "" {
		name = "Anonymous"
	}
	escapedName := html.EscapeString(name)
	// Split on the posts placeholder before replacing {{name}}: a visitor
	// named "{{posts}}" must not become a second post container.
	parts := strings.Split(site.HTML, PostsPlaceholder)
	for i := range parts {
		parts[i] = strings.ReplaceAll(parts[i], "{{name}}", escapedName)
	}
	rendered := PostsContainer(RenderPosts(posts))
	page := strings.Join(parts, rendered)
	if len(parts) == 1 {
		// The model dropped the placeholder. Showing the posts beats hiding
		// them until someone notices.
		page += rendered
	}

	// data-post is the newest post on the page. The stream starts from it.
	var newest int64
	for _, p := range posts {
		newest = max(newest, p.ID)
	}

	datastar := site.Datastar
	if datastar == "" {
		datastar = DatastarPath
	}
	imports := map[string]string{
		"three":        site.Three,
		"three/addons": site.ThreeAddons,
		"zzfx":         site.Zzfx,
	}
	if imports["three"] == "" {
		imports["three"] = ThreePath
	}
	if imports["three/addons"] == "" {
		imports["three/addons"] = ThreeAddonsPath
	}
	if imports["zzfx"] == "" {
		imports["zzfx"] = ZzfxPath
	}
	// A map of strings always marshals, and Marshal escapes < and >, so a
	// path cannot close the script tag.
	importMap, _ := json.Marshal(map[string]map[string]string{"imports": imports})

	var b strings.Builder
	// data-name is code-owned so the model's JavaScript can tell who is
	// looking without reading the HttpOnly cookie. The world fields are for
	// scripts that need to build a world URL; the runtime already uses them.
	fmt.Fprintf(
		&b,
		`<!doctype html><html lang="en" data-version="%d" data-post="%d" data-name="%s" `+
			`data-world="%s" data-world-slug="%s" data-base="%s"><head><meta charset="utf-8">`,
		site.Version,
		newest,
		escapedName,
		html.EscapeString(site.WorldID),
		html.EscapeString(site.WorldSlug),
		html.EscapeString(site.baseURL()),
	)
	b.WriteString(`<meta name="viewport" content="width=device-width,initial-scale=1">`)
	b.WriteString(`<link rel="icon" type="image/svg+xml" href="` + FaviconPath + `">`)
	b.WriteString(`<title>`)
	if site.WorldSlug != "" {
		b.WriteString(html.EscapeString(site.WorldSlug))
		b.WriteString(" · ")
	}
	b.WriteString(`beaverdream</title>`)
	// The import map must come before every module script, so model scripts
	// can import "three", "three/addons" and "zzfx" without a URL.
	b.WriteString(`<script type="importmap">`)
	b.Write(importMap)
	b.WriteString(`</script>`)
	// A module script is deferred, so Datastar starts after the whole page,
	// model scripts included, has parsed.
	b.WriteString(`<script type="module" src="` + html.EscapeString(datastar) + `"></script>`)
	// The journal config and runtime are code-owned and come before any model
	// markup, so a page script can call bd.journal() while the page parses.
	b.WriteString(`<script type="application/json" id="bd-journal">`)
	b.Write(journalConfig(site))
	b.WriteString(`</script>`)
	b.WriteString(JournalRuntime)
	// Both code-owned scripts go before the model's markup, so an unclosed
	// tag in the page cannot swallow them.
	b.WriteString(localTimeScript)
	b.WriteString(liveScript)
	b.WriteString(busyCSS)
	b.WriteString(progressCSS)
	b.WriteString(`<style>`)
	b.WriteString(BaseCSS)
	b.WriteString(`</style><style id="bd-css">`)
	b.WriteString(site.CSS)
	b.WriteString(`</style></head><body>`)
	// The stream mount and the spinner come before the model's markup for
	// the same reason as the live script.
	b.WriteString(liveMount(site, newest))
	// The spinner comes after the progress popup, so it paints over the
	// button's frosted tile and turns in the middle of it.
	state := ProgressIdle
	if site.LastTurnFailed {
		state = ProgressFailed
	}
	b.WriteString(ProgressPopup(site.baseURL(), state))
	b.WriteString(BusyIndicator(false))
	if site.StateSchema != "" || len(site.Shared) > 0 {
		state := site.Shared
		if state == nil {
			state = map[string]json.RawMessage{}
		}
		data, err := json.Marshal(state)
		if err != nil {
			data = []byte("{}")
		}
		b.WriteString(`<script type="application/json" id="bd-state">`)
		b.Write(data)
		b.WriteString(`</script>`)
	}
	b.WriteString(page)
	b.WriteString(
		`<p class="beaver-id"><a href="` + html.EscapeString(
			site.accountHref(),
		) + `">account</a></p>`,
	)
	b.WriteString(`</body></html>`)
	return b.String()
}
