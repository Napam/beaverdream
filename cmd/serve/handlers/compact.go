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
	// compactMaxChunks bounds the summarizer calls in one changeset.
	compactMaxChunks = 8
	// summarizeTimeout is separate from the changeset budget so a slow summary
	// cannot starve the rewrite that follows it.
	summarizeTimeout = 5 * time.Minute
)

// compactRoom folds the uncompacted history before the turn id before into
// one summary when it reaches either the message or the token threshold. It
// measures the whole stretch, then folds it in chunks until it is under the
// threshold. After it runs, the next prompt starts from that summary and only
// the turns after it. The caller runs it once a turn has finished, so the
// finished turn itself stays in the next log.
//
// The token budget covers the whole prompt: the transcript plus pageRunes, the
// size of the page the next turn reads. The first decision uses the prompt
// tokens the provider charged for the first round of the finished turn, which
// is the only measure of the prompt that includes the cached system message
// without that turn's later rounds. Later chunks are measured with the ratio
// that charge implies. A charge of zero, from a mock or a crashed turn, keeps
// the old four-runes-per-token estimate.
//
// If the page alone fills the budget, compacting cannot help, so it logs once
// and leaves the history alone instead of summarizing on every turn.
func (h *Handlers) compactRoom(
	ctx context.Context,
	before int64,
	pageRunes int64,
	charge promptCharge,
	limits webmaster.Limits,
	model webmaster.TurnModel,
) error {
	pageTokens, pageUnit := charge.tokensFor(pageRunes)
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

	for chunks := 0; chunks < compactMaxChunks; chunks++ {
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
		tokens, unit := charge.tokensFor(chars + pageRunes)
		if chunks == 0 && charge.tokens > 0 {
			// The provider's own count for the first round that just ran
			// includes the system message and the new post, so it decides the
			// first question exactly; the estimate only measures the history.
			tokens, unit = charge.tokens, "reported prompt tokens"
		}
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
				Author:  h.turnAuthorName(ctx, row.Kind, row.Author),
				Body:    row.Body,
				Said:    row.Said,
				Changes: row.Changes,
				Status:  row.Status,
			}
		}

		text, err := h.summarize(ctx, previous, turns, limits, model)
		if err != nil {
			return err
		}
		through := rows[len(rows)-1].ID
		if _, err := h.queries.CreateSummary(ctx, sqlc.CreateSummaryParams{
			ThroughTurnID: through,
			Text:          text,
		}); err != nil {
			return fmt.Errorf("store summary: %w", err)
		}

		h.logger.Info("Room compacted",
			slog.Int64("through_turn_id", through),
			slog.Int("turns", len(turns)),
			slog.Int64("estimated_tokens", tokens),
			slog.String("tokens_unit", unit),
		)

		from = through
		previous = text
		if len(rows) < compactMaxTurns {
			return nil
		}
	}
	return nil
}

// summarize gives the summarizer its own budget. It must not inherit an
// almost-expired changeset deadline, even though it still runs under h.mu.
func (h *Handlers) summarize(
	ctx context.Context,
	previous string,
	turns []webmaster.Turn,
	limits webmaster.Limits,
	model webmaster.TurnModel,
) (string, error) {
	summaryCtx, cancel := context.WithTimeout(
		context.WithoutCancel(ctx),
		summarizeTimeout,
	)
	defer cancel()
	if !h.acquireModel(summaryCtx) {
		return "", summaryCtx.Err()
	}
	defer h.releaseModel()
	text, err := h.runner.Summarize(summaryCtx, previous, turns, limits, model)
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
	for i, row := range rows {
		turns[len(rows)-1-i] = webmaster.Turn{
			ID:      row.ID,
			Kind:    row.Kind,
			Author:  h.turnAuthorName(ctx, row.Kind, row.Author),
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
