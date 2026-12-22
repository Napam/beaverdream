package handlers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/webmaster"
	"github.com/Napam/beaverdream/web/pages"
	"github.com/go-chi/chi/v5"
)

// errNoRetryTurn is a retry whose id names no changeset.
var errNoRetryTurn = errors.New("no such changeset")

// RetryTurn runs an errored changeset again as a new turn. An admin
// instruction is sent as it was stored; a turn that answered posts answers the
// same posts, found in the range the worker had coalesced into it. The failed
// turn stays, so a retry that fails again can be retried from its page.
func (h *Handlers) RetryTurn(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "Bad turn id", http.StatusBadRequest)
		return
	}
	panel := pages.Panel{Base: h.adminBase(), Page: pages.PageChangesets, Turn: id}

	res, refusal, err := h.runRetry(r.Context(), id)
	switch {
	case errors.Is(err, errNoRetryTurn):
		http.NotFound(w, r)
	case err != nil:
		h.adminDone(w, r, panel, "retry failed: "+err.Error())
	case refusal != "":
		h.adminDone(w, r, panel, refusal)
	case res.Changed:
		h.adminDone(
			w,
			r,
			pages.Panel{Base: h.adminBase(), Page: pages.PageChangesets},
			"retried: "+res.Reason,
		)
	default:
		h.adminDone(
			w,
			r,
			pages.Panel{Base: h.adminBase(), Page: pages.PageChangesets},
			"retried, no change: "+res.Reason,
		)
	}
}

// runRetry reads the failed turn and its posts under h.mu, so a reset cannot
// delete them between the read and the run. A refusal is a message for the
// panel, not an error. The world counts as busy from the moment the retry
// starts waiting for the lock until its run begins, so a player's Retry cannot
// queue the same posts in between.
func (h *Handlers) runRetry(
	ctx context.Context,
	id int64,
) (webmaster.Result, string, error) {
	label, sender := fmt.Sprintf("retry of turn %d", id), adminAuthor(ctx)
	h.addWaiting(label, sender)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.liveMu.Lock()
	h.draining++
	h.liveMu.Unlock()
	h.removeWaiting(label, sender)

	origin, instruction, triggers, refusal, err := h.retryPlan(ctx, id)
	if err != nil || refusal != "" {
		h.clearDraining()
		return webmaster.Result{}, refusal, err
	}
	res, err := h.runChangesetLocked(ctx, origin, sender, instruction, triggers)
	if err != nil {
		h.clearDraining()
	}
	return res, "", err
}

// retryPlan reads an errored turn and what running it again takes: the
// instruction of an admin turn, or the posts a post turn answered, from the
// trigger ids stored on it. The admin retry runs the plan itself and the
// player retry queues its posts. A refusal is a message, not an error.
func (h *Handlers) retryPlan(
	ctx context.Context,
	id int64,
) (origin, instruction string, triggers []sqlc.Post, refusal string, err error) {
	turn, err := h.queries.GetChangeset(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil, "", errNoRetryTurn
	}
	if err != nil {
		return "", "", nil, "", fmt.Errorf("load turn: %w", err)
	}
	if turn.Status != "error" {
		return "", "", nil, "only a turn that errored can be retried", nil
	}
	if strings.TrimSpace(turn.Body) != "" {
		return "admin", turn.Body, nil, "", nil
	}
	triggers, err = h.postsAnsweredBy(ctx, id)
	if err != nil {
		return "", "", nil, "", err
	}
	if len(triggers) == 0 {
		return "", "", nil, "nothing to retry: the turn has no instruction and no posts", nil
	}
	return "post", "", triggers, "", nil
}

// postsAnsweredBy is the batch a changeset was started to answer, from the
// trigger ids stored on it. A retry stores the same ids, so a retry of a retry
// reads them directly.
func (h *Handlers) postsAnsweredBy(ctx context.Context, id int64) ([]sqlc.Post, error) {
	posts, err := h.queries.ListTriggerPosts(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("list the turn's posts: %w", err)
	}
	return posts, nil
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
	// Read the effective budget once for the whole batch.
	if h.reg != nil {
		budget := h.effectiveBudget(r.Context())
		for _, id := range postAuthorIDs(triggers) {
			err := h.reg.CheckBudget(r.Context(), id, budget)
			if errors.Is(err, registry.ErrBudget) {
				h.budgetRefused(w, r, "")
				return
			}
			if err != nil {
				h.logger.Error("Failed to check the budget", slog.Any("error", err))
				writeStateError(w, http.StatusInternalServerError, "could not retry")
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
