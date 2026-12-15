package handlers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

const (
	// roomLimit is the smallest number of turns the model reads back. The
	// query limit is the larger of this and the turn backstop, so the log
	// never drops its oldest line before compaction folds it in. A sliding
	// start would lose those turns and the cached prompt prefix every turn.
	roomLimit = 2000
	// defaultCompactAfterTurns is the backstop for many very short turns.
	defaultCompactAfterTurns = 10_000
	// compactMaxTurns caps one summarizer input, so a large backlog is folded
	// in several changesets instead of one call that overflows the model.
	compactMaxTurns = 1000
	// compactMaxChunks bounds the summary calls in one changeset, including
	// retries for a truncated or context-limited request.
	compactMaxChunks = 8
	// compactTimeout bounds all summarizer work one turn may do, independent
	// of the changeset deadline so an almost-expired turn can still compact.
	compactTimeout = 5 * time.Minute
)

// compactionContext gives compaction its own deadline while still following a
// reset or world shutdown from the turn's context. A changeset timeout or an
// admin stop does not cancel it.
func compactionContext(turnCtx context.Context) (context.Context, context.CancelCauseFunc) {
	// runContext carries a lifecycle context that only reset and world close
	// cancel, so a turn deadline that already fired cannot swallow the later
	// reset signal.
	if lifecycle, ok := turnCtx.Value(lifecycleContextKey{}).(context.Context); ok {
		base, cancelCause := context.WithCancelCause(lifecycle)
		ctx, cancelTimeout := context.WithTimeout(base, compactTimeout)
		return ctx, func(cause error) {
			cancelTimeout()
			cancelCause(cause)
		}
	}
	base, cancelCause := context.WithCancelCause(context.WithoutCancel(turnCtx))
	stop := context.AfterFunc(turnCtx, func() {
		cause := context.Cause(turnCtx)
		if errors.Is(cause, errWorldReset) || errors.Is(cause, errWorldClosed) {
			cancelCause(cause)
		}
	})
	ctx, cancelTimeout := context.WithTimeout(base, compactTimeout)
	return ctx, func(cause error) {
		stop()
		cancelTimeout()
		cancelCause(cause)
	}
}

// compactRoom folds the uncompacted history before the turn id before into
// one summary when it reaches either the message or the token threshold. It
// measures the whole stretch, then folds it in chunks until it is under the
// threshold. After it runs, the next prompt starts from that summary and only
// the turns after it. The caller runs it once a turn has finished, so the
// finished turn itself stays in the next log.
//
// The token budget covers the whole prompt: the transcript plus pageRunes, the
// size of the page the next turn reads. The first decision uses the provider's
// count for the initial request of the finished turn and scales the change in
// page and history size by the ratio that count implies. When no first-round
// usage came back, the fixed system and tool overhead joins the rune estimate.
//
// If the page alone fills the budget, compacting cannot help, so it logs once
// and leaves the history alone instead of summarizing on every turn.
func (h *Handlers) compactRoom(
	ctx context.Context,
	before int64,
	pageBefore int64,
	pageAfter int64,
	charge promptCharge,
	limits webmaster.Limits,
	model webmaster.TurnModel,
) error {
	pageTokens, pageUnit := charge.tokensFor(pageAfter)
	if pageTokens >= int64(limits.CompactTokens) {
		if !h.pageOverBudget {
			h.pageOverBudget = true
			h.logger.Info("The page alone exceeds the compaction budget; not compacting",
				slog.Int64("page_tokens", pageTokens),
				slog.String("tokens_unit", pageUnit),
				slog.Int("budget_tokens", limits.CompactTokens),
			)
		}
		return nil
	}
	h.pageOverBudget = false

	from, previous, err := h.latestSummary(ctx)
	if err != nil {
		return err
	}
	upTo := before - 1
	// Queued posts have not had their turn yet; the next turn shows them as
	// NEW POST. Leave them out of the summary so they are not answered twice.
	if pending := h.oldestPendingID(); pending > 0 && pending-1 < upTo {
		upTo = pending - 1
	}
	if upTo <= from {
		return nil
	}

	overhead := int64(webmaster.PromptOverheadRunes(limits))
	logBudget := limits.LogRunes
	if logBudget <= 0 {
		logBudget = webmaster.DefaultLimits().LogRunes
	}
	resolver := h.newAuthorResolver()
	var baseHistory int64
	measured := false
	calls := 0
	for chunks := 0; chunks < compactMaxChunks; chunks++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		stats, err := h.queries.SummaryStats(ctx, sqlc.SummaryStatsParams{
			ID:   from,
			ID_2: upTo,
		})
		if err != nil {
			return fmt.Errorf("measure the room: %w", err)
		}
		if stats.Turns == 0 {
			return nil
		}
		chars := numericInt64(stats.Chars)
		if !measured {
			baseHistory = chars
			measured = true
		}
		tokens, unit := estimatePromptTokens(
			charge, overhead, chars, pageAfter, baseHistory, pageBefore,
		)
		if stats.Turns < int64(h.compactAfterTurns) &&
			tokens < int64(limits.CompactTokens) {
			return nil
		}

		rows, err := h.queries.ListTurnsForSummary(ctx, sqlc.ListTurnsForSummaryParams{
			ID:    from,
			ID_2:  upTo,
			Limit: compactMaxTurns,
		})
		if err != nil {
			return fmt.Errorf("list turns to compact: %w", err)
		}
		if len(rows) == 0 {
			return nil
		}

		turns := make([]webmaster.Turn, len(rows))
		for i, row := range rows {
			turns[i] = webmaster.Turn{
				ID:      row.ID,
				Kind:    row.Kind,
				Author:  resolver.turnAuthor(ctx, row.Kind, row.Author),
				Body:    row.Body,
				Said:    row.Said,
				Changes: row.Changes,
				Status:  row.Status,
			}
		}
		_, included := webmaster.RenderLogOldest(turns, nil, logBudget)
		if included == 0 {
			return fmt.Errorf(
				"the oldest turn does not fit the %d-rune summary log budget",
				logBudget,
			)
		}

		var text string
		size := included
		for {
			if calls >= compactMaxChunks {
				return fmt.Errorf(
					"the summary call budget (%d) was spent before the chunk fit",
					compactMaxChunks,
				)
			}
			if calls > 0 && h.interactiveWorkWaiting() {
				return nil
			}
			calls++
			chunk := turns[:size]
			text, err = h.summarize(ctx, previous, chunk, limits, model)
			if !errors.Is(err, webmaster.ErrSummaryTruncated) {
				break
			}
			if size == 1 {
				return err
			}
			size = max(1, size/2)
		}
		if err != nil {
			return err
		}
		through := rows[size-1].ID
		if _, err := h.queries.CreateSummary(ctx, sqlc.CreateSummaryParams{
			ThroughTurnID: through,
			Text:          text,
		}); err != nil {
			return fmt.Errorf("store summary: %w", err)
		}

		h.logger.Info("Room compacted",
			slog.Int64("through_turn_id", through),
			slog.Int("turns", size),
			slog.Int64("estimated_tokens", tokens),
			slog.String("tokens_unit", unit),
		)

		from = through
		previous = text
		if h.interactiveWorkWaiting() {
			return nil
		}
	}
	return nil
}

// summarize runs one summarizer call under the compaction context's total
// deadline. The context is independent of the changeset deadline but follows
// reset and world shutdown cancellation.
func (h *Handlers) summarize(
	ctx context.Context,
	previous string,
	turns []webmaster.Turn,
	limits webmaster.Limits,
	model webmaster.TurnModel,
) (string, error) {
	if !h.acquireModel(ctx) {
		return "", ctx.Err()
	}
	defer h.releaseModel()
	text, err := h.runner.Summarize(ctx, previous, turns, limits, model)
	if err != nil {
		return "", fmt.Errorf("summarize: %w", err)
	}
	return text, nil
}

// numericInt64 reads an aggregate that sqlc types as interface{}.
func numericInt64(value any) int64 {
	switch number := value.(type) {
	case int64:
		return number
	case int:
		return int64(number)
	case float64:
		return int64(number)
	}
	return 0
}

// latestSummary returns the compacted history and the last turn it covers.
func (h *Handlers) latestSummary(ctx context.Context) (int64, string, error) {
	row, err := h.queries.GetLatestSummary(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", nil
	}
	if err != nil {
		return 0, "", fmt.Errorf("load summary: %w", err)
	}
	return row.ThroughTurnID, row.Text, nil
}

// roomFor loads the conversation a turn is answering: the compacted history,
// the turns after it, and the webmaster's latest notes.
func (h *Handlers) roomFor(ctx context.Context, before int64) (webmaster.Room, error) {
	from, summary, err := h.latestSummary(ctx)
	if err != nil {
		return webmaster.Room{}, err
	}

	rows, err := h.queries.ListRoomLog(ctx, sqlc.ListRoomLogParams{
		ID:    from,
		ID_2:  before,
		Limit: int64(max(roomLimit, h.compactAfterTurns)),
	})
	if err != nil {
		return webmaster.Room{}, fmt.Errorf("list room log: %w", err)
	}
	turns := make([]webmaster.Turn, len(rows))
	resolver := h.newAuthorResolver()
	for i, row := range rows {
		turns[len(rows)-1-i] = webmaster.Turn{
			ID:      row.ID,
			Kind:    row.Kind,
			Author:  resolver.turnAuthor(ctx, row.Kind, row.Author),
			Body:    row.Body,
			Said:    row.Said,
			Changes: row.Changes,
			Status:  row.Status,
		}
		if row.VersionID.Valid {
			turns[len(rows)-1-i].VersionID = row.VersionID.Int64
		}
	}

	notes, err := h.queries.LatestNotes(ctx)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return webmaster.Room{}, fmt.Errorf("load notes: %w", err)
	}
	return webmaster.Room{Summary: summary, Log: turns, Notes: notes}, nil
}
