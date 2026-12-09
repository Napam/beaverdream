package webmaster

import (
	"fmt"
	"html"
	"strings"
	"time"
)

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
