package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Napam/beaverdream/lib/registry"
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
		_, queued, running, _ := h.liveSnapshot()
		busy = running != nil || queued > 0
		progress := webmaster.Progress{Phase: "idle"}
		if busy {
			progress = progressOf(queued, running)
		}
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

// RetryProgress runs the newest failed turn again for a player who pressed
// Retry in the popup. It puts the posts the turn answered back in the queue,
// so the worker runs them as a new turn under the same lock, model concurrency
// and daily budget as any post. It refuses unless the newest finished turn is a
// failed post turn and nothing runs or waits, so two clicks start one retry,
// and it never retries an admin instruction, whose text players cannot see.
// The posters' budgets are checked, since they are the ones charged.
func (h *Handlers) RetryProgress(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	if p == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	rows, err := h.queries.ListRecentTurns(r.Context(), 1)
	if err != nil {
		h.logger.Error("Failed to load the newest turn", slog.Any("error", err))
		writeStateError(w, http.StatusInternalServerError, "could not retry")
		return
	}
	if len(rows) == 0 || rows[0].Status != "failed" {
		writeStateError(w, http.StatusConflict, "nothing to retry")
		return
	}
	// The button names the failure it was drawn for. A click for an older
	// one must not retry a newer failure.
	if want := r.URL.Query().Get("turn"); want != "" && want != strconv.FormatInt(rows[0].ID, 10) {
		writeStateError(w, http.StatusConflict, "nothing to retry")
		return
	}
	origin, _, triggers, refusal, err := h.retryPlan(r.Context(), rows[0].ID)
	switch {
	case err != nil:
		h.logger.Error("Failed to read the failed turn", slog.Any("error", err))
		writeStateError(w, http.StatusInternalServerError, "could not retry")
		return
	case refusal != "":
		writeStateError(w, http.StatusConflict, "nothing to retry")
		return
	case origin == "admin":
		writeStateError(w, http.StatusForbidden, "only an admin can retry that")
		return
	}
	// The posters pay for the retry, so their budgets are the ones checked.
	if h.reg != nil {
		for _, id := range postAuthorIDs(triggers) {
			if err := h.reg.CheckBudget(
				r.Context(),
				id,
				h.effectiveBudget(r.Context()),
			); errors.Is(
				err,
				registry.ErrBudget,
			) {
				h.budgetRefused(w, r, "")
				return
			}
		}
	}
	if !h.queuePostsIfIdle(r.Context(), rows[0].ID, triggers...) {
		writeStateError(
			w,
			http.StatusConflict,
			"a turn is already running or nothing is left to retry",
		)
		return
	}
	w.WriteHeader(http.StatusNoContent)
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

// progressOf is the public progress: queued when only posts wait, otherwise
// the running turn's phase. An admin turn shows its phase and time only: no
// names, rounds, speech or reasoning.
func progressOf(queued int, running *runState) webmaster.Progress {
	p := webmaster.Progress{Queued: queued}
	if running == nil {
		p.Phase = "queued"
		return p
	}
	p.Phase = publicPhase(running)
	p.Elapsed = time.Since(running.Since)
	if running.Origin != "admin" {
		p.Rounds, p.Earlier = progressRounds(running)
		names := running.Authors
		if len(names) > maxProgressAuthors {
			p.More = len(names) - maxProgressAuthors
			names = names[:maxProgressAuthors]
		}
		p.Authors = append([]string(nil), names...)
	}
	return p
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

// progressRounds lays out the running turn's rounds, newest first: the round
// in flight, then each finished one. Players read the say and reply
// text, and the tail of the in-flight round's reasoning, which goes
// only to a player's panel while that round is being written: never a
// finished round's reasoning, and never the done reason, notes, other arguments or results.
// A finished round is named from its tool names only. Adjacent rounds with
// the same label merge into one row ("Edited the page (5 changes)", "Read up
// on a technique (x2)") with their times added. Only the newest
// maxFinishedRounds rows are listed; the rest are counted.
func progressRounds(r *runState) (rounds []webmaster.ProgressRound, earlier int) {
	// steps are the finished rows, newest first; counts[i] is what row i merged.
	type merged struct{ rounds, edits int }
	var steps []webmaster.ProgressRound
	var counts []merged
	// Between a finished round and the next, the finished round is already
	// stored and nothing is in flight yet to show.
	if !r.Finishing && (r.Draft != nil || !r.RoundDone) {
		live := webmaster.ProgressRound{
			Phase:   publicPhase(r),
			Live:    true,
			Elapsed: time.Since(r.RoundSince),
		}
		if r.Draft != nil {
			live.Thinking = thinkingTail(r.Draft.Reasoning)
			view := pages.RunProgress{Draft: r.Draft, Round: r.Round}.LiveDraft()
			for _, call := range view.Calls {
				for _, arg := range call.Args {
					if !arg.Quoted {
						continue
					}
					if text, ok := sayText(call.Name, arg.Key, arg.Value); ok {
						live.Texts = append(live.Texts, text)
					}
				}
			}
		}
		rounds = append(rounds, live)
	}
	for i := len(r.Messages) - 1; i >= 0; i-- {
		message := r.Messages[i]
		if message.Role != "assistant" {
			continue
		}
		round := webmaster.ProgressRound{Phase: "done"}
		if message.Stats != nil {
			round.Elapsed = message.Stats.Elapsed
		}
		var names []string
		for _, call := range message.ToolCalls {
			names = append(names, call.Name)
			if strings.HasPrefix(call.Result, "rejected") {
				continue
			}
			var args map[string]json.RawMessage
			if json.Unmarshal([]byte(call.Arguments), &args) != nil {
				continue
			}
			for key, raw := range args {
				var value string
				if json.Unmarshal(raw, &value) != nil {
					continue
				}
				if text, ok := sayText(call.Name, key, value); ok {
					round.Texts = append(round.Texts, text)
				}
			}
		}
		label, edits := roundLabel(names, len(round.Texts) > 0)
		// Adjacent rounds with the same label are one row; a round with a
		// quote is never merged, so each quote stays readable.
		if n := len(steps); n > 0 && len(round.Texts) == 0 && len(steps[n-1].Texts) == 0 &&
			steps[n-1].Label == label {
			steps[n-1].Elapsed += round.Elapsed
			counts[n-1].rounds++
			counts[n-1].edits += edits
			continue
		}
		round.Label = label
		steps = append(steps, round)
		counts = append(counts, merged{rounds: 1, edits: edits})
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
		earlier = len(steps) - maxFinishedRounds
		steps = steps[:maxFinishedRounds]
	}
	return append(rounds, steps...), earlier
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
