package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
	"github.com/Napam/beaverdream/web/pages"
)

const (
	// draftEvery bounds how often a streaming round repaints the admin panel.
	// A fast model sends dozens of chunks a second; the panel needs a few.
	draftEvery = 100 * time.Millisecond
	// runningCheckpointEvery bounds how often a running turn rewrites its
	// whole conversation for crash recovery. The prompt is saved at once and
	// the finish transaction stores the full transcript.
	runningCheckpointEvery = 5
)

// runState is what the live endpoint and the admin panel show while a
// changeset is in flight. Messages is the conversation so far, the prompt and
// every finished round, and Draft is the round the model is writing now, so
// the turn inspector can follow the turn before it is stored. /version is
// public and carries this as JSON, so model text stays out of it.
type runState struct {
	Origin     string              `json:"origin"`
	Authors    []string            `json:"authors,omitempty"`
	Round      int                 `json:"round"`
	Since      time.Time           `json:"since"`
	TurnID     int64               `json:"turn_id,omitempty"`
	RoundSince time.Time           `json:"-"`
	Messages   []webmaster.Message `json:"-"`
	Draft      *webmaster.Draft    `json:"-"`
	RoundDone  bool                `json:"-"`
	// Finishing is true once the model is done and the turn is being stored,
	// or once an admin stop was accepted. A stop after that point is refused.
	Finishing bool `json:"-"`
	// Stopped marks an admin stop accepted while the model phase was open.
	Stopped bool `json:"-"`
	// finished caches each finished round's public label and speech, and
	// public is the bounded public projection built once per state update.
	finished    []cachedFinished
	unchecked   int
	public      publicProgress
	publicSet   bool
	publicDirty bool
}

// beginRun, endRun and the snapshot helpers keep the live state in one place.
func (h *Handlers) beginRun(origin string, authors []string) {
	h.liveMu.Lock()
	now := time.Now()
	h.draining = 0
	h.running = &runState{
		Origin:      origin,
		Authors:     authors,
		Round:       1,
		Since:       now,
		RoundSince:  now,
		publicDirty: true,
	}
	h.lastError = ""
	h.liveMu.Unlock()
	h.hub.publish(topicBusy)
}

func (h *Handlers) endRun(err error) {
	h.liveMu.Lock()
	h.running = nil
	if err != nil {
		h.lastError = err.Error()
	}
	repair := h.pendingRepair != nil
	h.liveMu.Unlock()
	// The run's turn and any summary have landed by now, version or not.
	h.hub.publish(topicBusy | topicTurns)
	if repair {
		h.wakeWorker()
	}
}

// startRun remembers how to cancel the model call. It returns false when a
// reset has already stopped work, so the caller drops its batch instead of
// starting a turn the reset would have to wait for.
func (h *Handlers) startRun(cancel context.CancelCauseFunc) bool {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	if h.stopped > 0 {
		return false
	}
	h.cancelRun = cancel
	return true
}

func (h *Handlers) clearRun() {
	h.liveMu.Lock()
	h.cancelRun = nil
	h.liveMu.Unlock()
}

func (h *Handlers) setRunningRound(round int) {
	h.liveMu.Lock()
	if h.running != nil {
		h.running.Round = round
		h.running.RoundSince = time.Now()
		h.running.Draft = nil
		h.running.RoundDone = false
		h.running.publicDirty = true
	}
	h.liveMu.Unlock()
	h.logger.Info("Changeset round started", slog.Int("round", round))
	h.hub.publish(topicBusy)
}

// setFinishing moves the run past its model calls, atomically with stopTurn's
// acceptance under liveMu. It reports whether an accepted stop won instead, in
// which case the turn must fail uncommitted.
func (h *Handlers) setFinishing(turnID int64) (stopped bool) {
	h.liveMu.Lock()
	if h.running != nil {
		stopped = h.running.Stopped
		if !stopped && h.running.TurnID == turnID {
			h.running.Finishing = true
			h.running.publicDirty = true
		}
	}
	h.liveMu.Unlock()
	h.hub.publish(topicBusy)
	return stopped
}

// setRunningTurn names the stored turn this run is writing, and tells the
// turns page. The row exists from here on, so its inspector can show the
// rounds as they finish.
func (h *Handlers) setRunningTurn(id int64) {
	h.liveMu.Lock()
	if h.running != nil {
		h.running.TurnID = id
	}
	h.liveMu.Unlock()
	h.hub.publish(topicTurns)
}

// finishRunningTurn drops the live conversation once it is stored, and tells
// the turns page to read the stored turn. It runs before compaction, so the
// inspector does not wait on the summarizer.
func (h *Handlers) finishRunningTurn() {
	h.liveMu.Lock()
	if h.running != nil {
		h.running.TurnID = 0
		h.running.Messages = nil
		h.running.Draft = nil
		h.running.RoundDone = false
		h.running.finished = nil
		h.running.unchecked = 0
		h.running.publicDirty = true
	}
	h.liveMu.Unlock()
	h.hub.publish(topicTurns)
}

// addRunMessage keeps the conversation as it grows: the prompt first, then
// each finished round, which replaces the draft it grew from. The turns page
// shows it in full before the turn is stored.
func (h *Handlers) addRunMessage(message webmaster.Message) {
	var turnID int64
	var messages []webmaster.Message
	save := false
	h.liveMu.Lock()
	if h.running != nil {
		h.running.Messages = append(h.running.Messages, message)
		if message.Role == "assistant" {
			h.running.Draft = nil
			h.running.RoundDone = true
			h.running.finished = append(
				h.running.finished,
				cacheFinishedRound(message),
			)
			h.running.unchecked++
		}
		if message.Role == "user" {
			save = true
		} else if message.Role == "assistant" &&
			h.running.unchecked >= runningCheckpointEvery {
			save = true
			h.running.unchecked = 0
		}
		h.running.publicDirty = true
		turnID = h.running.TurnID
		if save {
			messages = append([]webmaster.Message(nil), h.running.Messages...)
		}
	}
	h.liveMu.Unlock()
	h.hub.publish(topicBusy)
	// The prompt and bounded checkpoints of the rounds go to the row, so a
	// turn cut off by a crash or a restart still shows most of what it read
	// and did. The finish transaction stores the whole transcript.
	if turnID > 0 && save {
		h.saveRunningMessages(turnID, messages)
	}
}

// saveRunningMessages writes the conversation so far to a running turn. A
// failed write only costs the admin a view of a crashed turn, so it logs.
func (h *Handlers) saveRunningMessages(turnID int64, messages []webmaster.Message) {
	data, err := json.Marshal(messages)
	if err != nil {
		h.logger.Error("Failed to marshal running messages", slog.Any("error", err))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.queries.SaveRunningMessages(ctx, sqlc.SaveRunningMessagesParams{
		Messages: string(data),
		ID:       turnID,
	}); err != nil {
		h.logger.Warn("Failed to save running messages",
			slog.Int64("turn_id", turnID),
			slog.Any("error", err),
		)
	}
}

// say posts the webmaster's say call on the page while its turn still runs,
// so a visitor hears back before the work is done. It runs under h.mu, inside
// the turn, so a reset cannot delete the room around it.
func (h *Handlers) say(ctx context.Context, text string) error {
	if _, err := h.queries.CreateReply(ctx, text); err != nil {
		return fmt.Errorf("create reply: %w", err)
	}
	h.hub.publish(topicPosts)
	return nil
}

// setDraft keeps the round being written and repaints the admin panel at
// most once per draftEvery. The publish waits out the interval and then
// carries the newest draft, so the last chunk before a pause is never lost.
func (h *Handlers) setDraft(draft webmaster.Draft) {
	h.liveMu.Lock()
	if h.running == nil {
		h.liveMu.Unlock()
		return
	}
	before := publicPhase(h.running)
	h.running.Draft = &draft
	h.running.publicDirty = true
	phaseChanged := publicPhase(h.running) != before
	queue := !h.draftQueued
	h.draftQueued = true
	h.liveMu.Unlock()
	// Play pages hear only a change of the coarse phase, never each chunk.
	if phaseChanged {
		h.hub.publish(topicBusy)
	}
	if !queue {
		return
	}
	time.AfterFunc(draftEvery, func() {
		h.liveMu.Lock()
		h.draftQueued = false
		h.liveMu.Unlock()
		h.hub.publish(topicDraft)
	})
}

func (h *Handlers) logRoundDone(stats webmaster.RoundStats) {
	attrs := []any{
		slog.Int("round", stats.Round),
		slog.Int64("ms", stats.Elapsed.Milliseconds()),
		slog.Int64("first_token_ms", stats.FirstToken.Milliseconds()),
		slog.Int64("prompt_tokens", stats.PromptTokens),
		slog.Int64("cached_tokens", stats.CachedTokens),
		slog.Int64("completion_tokens", stats.CompletionTokens),
		slog.Int("reply_runes", stats.ReplyRunes),
		slog.Int("reasoning_runes", stats.ReasoningRunes),
		slog.String("tools", strings.Join(stats.Tools, ",")),
		slog.Int("rejected", stats.Rejected),
		slog.String("finish_reason", stats.FinishReason),
		slog.String("outcomes", strings.Join(stats.Outcomes, " | ")),
	}
	if stats.Deferred != "" {
		attrs = append(attrs, slog.String("done_deferred", stats.Deferred))
	}
	if stats.Resampled {
		attrs = append(attrs, slog.Bool("resampled", true))
	}
	if stats.Stalled {
		attrs = append(attrs, slog.Bool("stalled", true))
	}
	if t := stats.Trace; t != nil {
		attrs = append(attrs,
			slog.String("backend_model", t.Model),
			slog.String("fingerprint", t.Fingerprint),
			slog.Int("attempts", t.Attempts),
			slog.Int64("headers_ms", t.Headers.Milliseconds()),
			slog.Int64("tool_name_ms", t.Name.Milliseconds()),
			slog.Int64("last_event_ms", t.LastEvent.Milliseconds()),
			slog.Int64("longest_gap_ms", t.LongestGap.Milliseconds()),
			slog.String("gap_phase", t.GapPhase),
			slog.Int64("reasoning_tokens", t.ReasoningTokens),
			slog.Bool("finished", t.Finished),
		)
	}
	h.logger.Info("Changeset round finished", attrs...)
}

// runProgress is the live turn for the inspector, or nil when nothing runs.
func (h *Handlers) runProgress() *pages.RunProgress {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	if h.running == nil || h.running.TurnID == 0 {
		return nil
	}
	run := &pages.RunProgress{
		TurnID:     h.running.TurnID,
		Round:      h.running.Round,
		Since:      h.running.Since,
		RoundSince: h.running.RoundSince,
		Authors:    append([]string(nil), h.running.Authors...),
		Messages:   append([]webmaster.Message(nil), h.running.Messages...),
		RoundDone:  h.running.RoundDone,
	}
	if h.running.Draft != nil {
		draft := *h.running.Draft
		run.Draft = &draft
	}
	return run
}
