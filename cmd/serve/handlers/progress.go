package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/Napam/beaverdream/lib/webmaster"
	"github.com/Napam/beaverdream/web/pages"
	"github.com/starfederation/datastar-go/datastar"
)

// recentTurnsShown is how many finished turns the panel lists.
const recentTurnsShown = 5

// maxFinishedRounds is how many finished rounds the timeline lists.
const maxFinishedRounds = 6

// progressEvery is how often an open panel redraws its elapsed time.
const progressEvery = time.Second

// maxProgressAuthors is how many poster names a page is told. The rest are
// counted.
const maxProgressAuthors = 3

// Progress is the progress panel's stream. A page opens it only when its
// player opens the popup, so a page that never does costs the server nothing:
// no subscription, no ticker, no pushes. While it is open the server renders
// the panel and patches it on each change of the busy and draft topics, and
// once a second for the elapsed time while a turn runs. It stays open through
// idle, showing the recent turns, until the player closes the popup. A request
// with the open flag off is the player closing the popup: the browser aborts
// the open stream (same URL) and this answers with a hidden panel.
func (h *Handlers) Progress(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	if p == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var signals struct {
		Open bool `json:"_bdProgress"`
	}
	if err := datastar.ReadSignals(r, &signals); err != nil {
		h.logger.Debug("Progress stream sent unreadable signals")
	}

	if !signals.Open {
		_ = datastar.NewSSE(w, r).PatchElements(webmaster.ProgressPanel(nil))
		return
	}

	sub, cancel := h.hub.subscribeAs(topicBusy|topicDraft, p.IdentityID, p.SessionHash)
	defer cancel()
	select {
	case <-sub.closed:
		w.WriteHeader(http.StatusNoContent)
		return
	default:
	}
	if !h.streamSessionValid(r, p) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	sse := datastar.NewSSE(w, r)

	ctx := sse.Context()
	// The recent turns change only when a turn ends, so they are read on
	// open and on a busy wake, not on every chunk or tick.
	recent, failed, adminTurn := h.recentTurns(ctx)
	adminURL := h.adminWorldURL(r)
	// show draws the panel and reports whether a turn is queued or running.
	// Idle shows the recent turns under an idle header; the stream stays open
	// and goes live again when the next turn starts.
	show := func() (busy bool, err error) {
		progress, busy := h.publicProgress()
		progress.Recent = recent
		if p.Admin {
			progress.AdminURL = adminURL
		}
		if !busy && failed {
			progress.Failed = true
			// An admin instruction is private: players see that it failed,
			// and cannot retry it.
			if !adminTurn {
				progress.RetryURL = fmt.Sprintf(
					"%s/progress/retry?turn=%d", h.basePath(), recent[0].ID,
				)
			}
		}
		return busy, sse.PatchElements(webmaster.ProgressPanel(&progress))
	}

	keepalive := time.NewTicker(liveKeepalive)
	defer keepalive.Stop()
	// The clock ticks only while a turn runs.
	var tick *time.Ticker
	var tickC <-chan time.Time
	defer func() {
		if tick != nil {
			tick.Stop()
		}
	}()
	for first := true; ; first = false {
		if !first {
			select {
			case <-ctx.Done():
				return
			case <-sub.closed:
				return
			case <-h.stop:
				return
			case <-keepalive.C:
				if err := sse.Send("keepalive", nil); err != nil {
					return
				}
				continue
			case <-tickC:
			case <-sub.wake:
				if sub.take()&topicBusy != 0 {
					recent, failed, adminTurn = h.recentTurns(ctx)
				}
			}
		}
		busy, err := show()
		if err != nil {
			return
		}
		switch {
		case busy && tick == nil:
			tick = time.NewTicker(progressEvery)
			tickC = tick.C
		case !busy && tick != nil:
			tick.Stop()
			tick, tickC = nil, nil
		}
	}
}

// publicPhase is the coarse phase the players see. It names no tool and
// carries no model text, unlike the admin's phase. Needs liveMu or a copy.
func publicPhase(r *runState) string {
	switch {
	case r.Finishing:
		return "finishing"
	case r.Draft == nil && r.RoundDone:
		return "tools"
	case r.Draft != nil && (len(r.Draft.Calls) > 0 || r.Draft.Content != ""):
		return "writing"
	}
	return "thinking"
}

// publicProgress is the bounded public view of a running turn. finished
// caches each round's label and speech; the projection is rebuilt only when
// the run changes, not once per subscriber.
type cachedFinished struct {
	label   string
	edits   int
	elapsed time.Duration
	texts   []string
}

type publicProgress struct {
	phase   string
	rounds  []webmaster.ProgressRound
	earlier int
	hasLive bool
	// reasoningRound and reasoningRunes identify the reasoning snapshot behind
	// thinking, so argument-only draft updates reuse the cached redacted tail.
	reasoningRound int
	reasoningRunes int
	thinking       string
}

func cacheFinishedRound(message webmaster.Message) cachedFinished {
	round := cachedFinished{}
	if message.Stats != nil {
		round.elapsed = message.Stats.Elapsed
	}
	names := make([]string, 0, len(message.ToolCalls))
	for _, call := range message.ToolCalls {
		names = append(names, call.Name)
		if strings.HasPrefix(call.Result, "rejected") {
			continue
		}
		if text, ok := publicCallText(call.Name, call.Arguments); ok {
			round.texts = append(round.texts, text)
		}
	}
	round.label, round.edits = roundLabel(names, len(round.texts) > 0)
	return round
}

// publicCallText reads only the arguments the public popup may show: say's
// text and done's reply. Every other tool's arguments stay unparsed.
func publicCallText(call, arguments string) (string, bool) {
	var key string
	switch call {
	case "say":
		key = "text"
	case "done":
		key = "reply"
	default:
		return "", false
	}
	var args map[string]json.RawMessage
	if json.Unmarshal([]byte(arguments), &args) != nil {
		return "", false
	}
	var value string
	if json.Unmarshal(args[key], &value) != nil {
		return "", false
	}
	return sayText(call, key, value)
}

// draftPublicTexts reads the say and done speech out of the live draft. Only
// those calls' arguments are parsed.
func draftPublicTexts(draft *webmaster.Draft) []string {
	if draft == nil {
		return nil
	}
	var calls []webmaster.ToolCall
	for _, call := range draft.Calls {
		if call.Name == "say" || call.Name == "done" {
			calls = append(calls, webmaster.ToolCall{
				Name:      call.Name,
				Arguments: call.Arguments,
			})
		}
	}
	if len(calls) == 0 {
		return nil
	}
	view := pages.RunProgress{Draft: &webmaster.Draft{Calls: calls}}.LiveDraft()
	var texts []string
	for _, call := range view.Calls {
		for _, arg := range call.Args {
			if !arg.Quoted {
				continue
			}
			if text, ok := sayText(call.Name, arg.Key, arg.Value); ok {
				texts = append(texts, text)
			}
		}
	}
	return texts
}

func buildPublicProgress(r *runState) publicProgress {
	p := publicProgress{phase: publicPhase(r)}
	if r.Origin == "admin" {
		return p
	}
	type merged struct{ rounds, edits int }
	var steps []webmaster.ProgressRound
	var counts []merged
	for i := len(r.finished) - 1; i >= 0; i-- {
		finished := r.finished[i]
		round := webmaster.ProgressRound{
			Phase:   "done",
			Label:   finished.label,
			Elapsed: finished.elapsed,
			Texts:   finished.texts,
		}
		// Adjacent rounds with the same label are one row; a round with a
		// quote is never merged, so each quote stays readable.
		if n := len(steps); n > 0 && len(round.Texts) == 0 && len(steps[n-1].Texts) == 0 &&
			steps[n-1].Label == round.Label {
			steps[n-1].Elapsed += round.Elapsed
			counts[n-1].rounds++
			counts[n-1].edits += finished.edits
			continue
		}
		steps = append(steps, round)
		counts = append(counts, merged{rounds: 1, edits: finished.edits})
	}
	for i := range steps {
		switch c := counts[i]; {
		case c.edits > 1:
			steps[i].Label = fmt.Sprintf("%s (%d changes)", steps[i].Label, c.edits)
		case c.rounds > 1:
			steps[i].Label = fmt.Sprintf("%s (x%d)", steps[i].Label, c.rounds)
		}
	}
	if len(steps) > maxFinishedRounds {
		p.earlier = len(steps) - maxFinishedRounds
		steps = steps[:maxFinishedRounds]
	}
	// Between a finished round and the next, the finished round is already
	// stored and nothing is in flight yet to show.
	if !r.Finishing && (r.Draft != nil || !r.RoundDone) {
		live := webmaster.ProgressRound{
			Phase: p.phase,
			Live:  true,
		}
		if r.Draft != nil {
			live.Thinking = r.public.thinking
			live.Texts = draftPublicTexts(r.Draft)
		}
		steps = append([]webmaster.ProgressRound{live}, steps...)
		p.hasLive = true
	}
	p.rounds = steps
	return p
}

// publicProgress returns the public progress panel's data, building the
// bounded projection once per state change under liveMu. Reasoning is redacted
// outside the lock from an immutable snapshot and cached until it changes.
func (h *Handlers) publicProgress() (webmaster.Progress, bool) {
	for {
		h.liveMu.Lock()
		queued := len(h.pending) + h.draining + len(h.waiting)
		if h.running == nil {
			h.liveMu.Unlock()
			if queued == 0 {
				return webmaster.Progress{Phase: "idle"}, false
			}
			return webmaster.Progress{Queued: queued, Phase: "queued"}, true
		}
		r := h.running
		var reasoning string
		computeTail := false
		if r.Origin != "admin" && r.Draft != nil {
			reasoning = r.Draft.Reasoning
			computeTail = r.public.reasoningRound != r.Round ||
				r.public.reasoningRunes != len(reasoning)
		}
		if computeTail {
			round := r.Round
			h.liveMu.Unlock()
			tail := thinkingTail(reasoning)
			h.liveMu.Lock()
			if h.running != r || r.Round != round || r.Draft == nil ||
				r.Draft.Reasoning != reasoning {
				h.liveMu.Unlock()
				continue
			}
			r.public.reasoningRound = round
			r.public.reasoningRunes = len(reasoning)
			r.public.thinking = tail
			r.publicDirty = true
		}
		if !r.publicSet || r.publicDirty {
			cached := r.public
			next := buildPublicProgress(r)
			next.reasoningRound = cached.reasoningRound
			next.reasoningRunes = cached.reasoningRunes
			next.thinking = cached.thinking
			r.public = next
			r.publicSet = true
			r.publicDirty = false
		}
		p := webmaster.Progress{
			Queued:  queued,
			Phase:   r.public.phase,
			Elapsed: time.Since(r.Since),
			Rounds:  append([]webmaster.ProgressRound(nil), r.public.rounds...),
			Earlier: r.public.earlier,
		}
		if r.public.hasLive && len(p.Rounds) > 0 {
			p.Rounds[0].Elapsed = time.Since(r.RoundSince)
		}
		if r.Origin != "admin" {
			names := r.Authors
			if len(names) > maxProgressAuthors {
				p.More = len(names) - maxProgressAuthors
				names = names[:maxProgressAuthors]
			}
			p.Authors = append([]string(nil), names...)
		}
		h.liveMu.Unlock()
		return p, true
	}
}

// thinkingTail is the newest part of a round's reasoning for the popup:
// redacted like a reason, whitespace collapsed, at most MaxThinkingLen runes, with a leading "…"
// when
// the start was cut.
func thinkingTail(reasoning string) string {
	runes := []rune(strings.Join(strings.Fields(redact(reasoning)), " "))
	if len(runes) > webmaster.MaxThinkingLen {
		return "…" + string(runes[len(runes)-webmaster.MaxThinkingLen:])
	}
	return string(runes)
}

// roundLabel names what a finished round did in plain words, from the tool
// names alone: never an argument, a skill name or a result. Speech comes
// first, then page edits, then the rest. A page edit round also returns how
// many changes it made, so merged rounds can add them up.
func roundLabel(names []string, spoke bool) (label string, edits int) {
	count := func(want ...string) (n int) {
		for _, name := range names {
			for _, w := range want {
				if name == w {
					n++
				}
			}
		}
		return n
	}
	switch edits = count("edit", "set_site"); {
	case spoke && count("done") > 0:
		return "Naps replied", 0
	case spoke:
		return "Naps said", 0
	case edits > 0:
		return "Edited the page", edits
	case count("done") > 0:
		return "Finished up", 0
	case count("load_skill") > 0:
		return "Read up on a technique", 0
	case count("set_state_schema") > 0:
		return "Set up shared state", 0
	case count("set_journal_schema") > 0:
		return "Set up the feed", 0
	}
	return "Thinking it over", 0
}

// sayText picks the two arguments players may read, the text of say and the
// reply of done, cut to the lengths the tools keep.
func sayText(call, key, value string) (string, bool) {
	limit := 0
	switch {
	case call == "say" && key == "text":
		limit = webmaster.MaxSayLen
	case call == "done" && key == "reply":
		limit = webmaster.MaxReplyLen
	default:
		return "", false
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", false
	}
	if runes := []rune(value); len(runes) > limit {
		value = string(runes[:limit])
	}
	return value, true
}

var (
	reasonURL    = regexp.MustCompile(`https?://\S+`)
	reasonBearer = regexp.MustCompile(`(?i)\bbearer\s+\S+`)
	reasonToken  = regexp.MustCompile(`(?i)\b(?:sk|key|token)[-_A-Za-z0-9]{12,}`)
	reasonAssign = regexp.MustCompile(
		`(?i)\b[-_a-z0-9]*(?:key|token|secret|password|passwd|pwd|authorization)["']?\s*[:=]\s*` +
			`(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|\S+)`,
	)
)

// redact replaces links and key-like tokens, which a provider error or the
// model's own words can carry. Quoted values go whole.
func redact(text string) string {
	text = reasonAssign.ReplaceAllString(text, "[redacted]")
	text = reasonURL.ReplaceAllString(text, "[url]")
	text = reasonBearer.ReplaceAllString(text, "Bearer [redacted]")
	return reasonToken.ReplaceAllString(text, "[redacted]")
}

// reasonText is a finished turn's reason for the popup: redacted, whitespace
// collapsed, and cut to MaxReasonLen runes.
func reasonText(text string) string {
	runes := []rune(strings.Join(strings.Fields(redact(text)), " "))
	if len(runes) > webmaster.MaxReasonLen {
		return string(runes[:webmaster.MaxReasonLen])
	}
	return string(runes)
}

// recentTurns is the last few finished changesets for the panel: the status,
// when it started, how long it took, how many posts it answered and, for a
// post turn, its reason: the error of a failed turn, else its stored said
// line. An admin turn and a stop carry no text, and no notes or arguments are
// read.
func (h *Handlers) recentTurns(
	ctx context.Context,
) (turns []webmaster.ProgressTurn, failed, admin bool) {
	rows, err := h.queries.ListRecentTurns(ctx, recentTurnsShown)
	if err != nil {
		h.logRead("Progress stream could not load recent turns", err)
		return nil, false, false
	}
	turns = make([]webmaster.ProgressTurn, len(rows))
	for i, row := range rows {
		turns[i] = webmaster.ProgressTurn{
			ID:         row.ID,
			Status:     row.Status,
			At:         row.CreatedAt,
			Duration:   time.Duration(row.DurationMs) * time.Millisecond,
			Posts:      int(row.Posts),
			Expandable: row.AdminTurn == 0 && row.Status != "stopped",
			Reason:     reasonText(row.Reason),
		}
	}
	if len(rows) > 0 {
		failed, admin = rows[0].Status == "failed", rows[0].AdminTurn != 0
	}
	return turns, failed, admin
}

// lastTurnFailed reports whether the newest finished changeset failed, which
// is what turns the button's checkmark into a cross. A stop is not a failure.
func (h *Handlers) lastTurnFailed(ctx context.Context) bool {
	rows, err := h.queries.ListRecentTurns(ctx, 1)
	if err != nil {
		h.logRead("Could not load the newest turn", err)
		return false
	}
	return len(rows) > 0 && rows[0].Status == "failed"
}
