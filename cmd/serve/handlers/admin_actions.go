package handlers

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
	"github.com/Napam/beaverdream/web/pages"
	"github.com/go-chi/chi/v5"
)

// UndoLast copies the version before the current one forward. It is the
// one-click answer to a rewrite that went too far.
func (h *Handlers) UndoLast(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}

	// The lock covers the write only. Rendering the panel is slow and must not
	// hold up posts or state writes.
	message, ok := func() (string, bool) {
		h.mu.Lock()
		defer h.mu.Unlock()

		current, err := h.queries.CurrentSite(r.Context())
		if err != nil {
			h.logger.Error("Failed to load current site", slog.Any("error", err))
			http.Error(w, "Could not undo", http.StatusInternalServerError)
			return "", false
		}
		if current.ID <= 1 {
			return "nothing to undo", true
		}

		previous, err := h.queries.GetSiteVersion(r.Context(), current.ID-1)
		if err != nil {
			return "the previous version is gone", true
		}
		restored, err := h.carryVersion(
			r.Context(),
			previous,
			webmaster.TurnUndo,
			"admin",
			fmt.Sprintf("undid version %d", current.ID),
		)
		if err != nil {
			h.logger.Error("Failed to undo the last version", slog.Any("error", err))
			http.Error(w, "Could not undo", http.StatusInternalServerError)
			return "", false
		}
		h.setVersion(restored.ID)
		return fmt.Sprintf("undid version %d", current.ID), true
	}()
	if ok {
		h.adminDone(w, r, h.panel(pages.PageSite), message)
	}
}

// HealSite puts the plain seed back. Posts and items rows stay; shared state
// and the rest of the journal are cleared with it.
func (h *Handlers) HealSite(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	changed, err := h.heal(r.Context())
	if err != nil {
		h.logger.Error("Failed to heal the site", slog.Any("error", err))
		h.adminDone(w, r, h.panel(pages.PageSite), "heal failed: "+err.Error())
		return
	}
	if !changed {
		h.adminDone(w, r, h.panel(pages.PageSite), "the site is already plain")
		return
	}
	h.adminDone(w, r, h.panel(pages.PageSite), "the site went back to the seed")
}

// SendInstruction queues a free-form instruction for the model and answers at
// once. It can also store the instruction as a real post, which is useful for
// setting up a mood without pretending to be a visitor.
func (h *Handlers) SendInstruction(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form", http.StatusBadRequest)
		return
	}

	panel := h.panel(pages.PageChangesets)
	instruction := truncate(strings.TrimSpace(r.FormValue("instruction")), webmaster.MaxBodyLen)
	if instruction == "" {
		h.adminDone(w, r, panel, "nothing to send")
		return
	}

	var trigger *sqlc.Post
	if r.FormValue("also_post") != "" {
		post, err := h.queries.CreatePost(r.Context(), sqlc.CreatePostParams{
			Author: "admin",
			Body:   instruction,
		})
		if err != nil {
			h.logger.Error("Failed to store admin post", slog.Any("error", err))
		} else {
			converted := createdPost(post)
			trigger = &converted
			h.hub.publish(topicPosts)
			h.recordPostStatsLater()
		}
	}

	h.queueInstruction(waitingInstruction{
		Text:    instruction,
		Author:  adminAuthor(r.Context()),
		Trigger: trigger,
	})
	sse := h.adminDone(w, r, panel, "queued")
	// The alert card posts here too, and must not clear a draft in the box.
	if sse == nil || r.FormValue("box") == "" {
		return
	}
	if err := sse.PatchSignals([]byte(`{"_instruction":"","_unsent":false}`)); err != nil {
		h.logger.Warn("Failed to clear the instruction box", slog.Any("error", err))
	}
}

// StopTurn cancels the turn that is running, when it is the one named. The
// turn ends as an error labeled "stopped by admin", the page stays as it was,
// and what queued meanwhile still gets its turn. It does not take h.mu:
// the running turn holds it, so waiting there would wait for the thing to stop.
func (h *Handlers) StopTurn(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "Bad turn id", http.StatusBadRequest)
		return
	}
	panel := pages.Panel{Base: h.adminBase(), Page: pages.PageChangesets, Turn: id}
	if h.stopTurn(id) {
		h.adminDone(w, r, panel, "stop sent, the turn is ending")
		return
	}
	h.adminDone(w, r, panel, "that turn is not running")
}

// RestoreVersion copies an old version forward as a new one. History stays
// append-only, so a restore is itself undoable.
func (h *Handlers) RestoreVersion(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "Bad version id", http.StatusBadRequest)
		return
	}

	// A restore that races a running changeset would be silently undone when
	// that changeset writes its version. Take the same lock, but release it
	// before rendering the panel.
	message, ok := func() (string, bool) {
		h.mu.Lock()
		defer h.mu.Unlock()

		version, err := h.queries.GetSiteVersion(r.Context(), id)
		if err != nil {
			http.NotFound(w, r)
			return "", false
		}
		restored, err := h.carryVersion(
			r.Context(),
			version,
			webmaster.TurnRestore,
			"admin",
			fmt.Sprintf("restored version %d", id),
		)
		if err != nil {
			h.logger.Error("Failed to restore version", slog.Any("error", err))
			http.Error(w, "Could not restore", http.StatusInternalServerError)
			return "", false
		}
		h.setVersion(restored.ID)
		return fmt.Sprintf("restored version %d", id), true
	}()
	if ok {
		h.adminDone(w, r, h.panel(pages.PageSite), message)
	}
}

// heal copies the seed version forward. It is a restore, not a model call.
// Only the admin panel asks for it; a world left alone keeps its page.
func (h *Handlers) heal(ctx context.Context) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stateMu.Lock()
	defer h.stateMu.Unlock()

	current, err := h.queries.CurrentSite(ctx)
	if err != nil {
		return false, fmt.Errorf("current site: %w", err)
	}
	seed, err := h.queries.SeedSiteVersion(ctx)
	if err != nil {
		return false, fmt.Errorf("seed site: %w", err)
	}
	if sameSiteContent(current, seed) {
		return false, nil
	}

	stored, err := readJournalStored(ctx, h.queries)
	if err != nil {
		return false, fmt.Errorf("read stored journal rows: %w", err)
	}
	var kept []string
	for key, have := range stored {
		if have.Items {
			kept = append(kept, key)
		}
	}
	body := "the site went quiet; the plain page is back. you remember."
	if len(kept) > 0 {
		slices.Sort(kept)
		body += " what players saved is still in these journal keys: " +
			strings.Join(kept, ", ") + ". declare them again with items to read it."
	}

	healed, err := h.carryVersionAfter(
		ctx,
		seed,
		webmaster.TurnHeal,
		"server",
		body,
		func(q *sqlc.Queries) error {
			if err := q.DeleteSharedState(ctx); err != nil {
				return fmt.Errorf("clear shared state: %w", err)
			}
			if err := q.DeleteJournalExceptItems(ctx); err != nil {
				return fmt.Errorf("clear journal: %w", err)
			}
			return nil
		},
	)
	if err != nil {
		return false, err
	}
	h.setVersion(healed.ID)
	// Items rows can leave the newest row id where it was, so open pages are
	// told to read again.
	h.journalClears.Add(1)
	h.hub.publish(topicState | topicJournal)
	h.logger.Info("Site returned to the seed", slog.Int64("version_id", healed.ID))
	return true, nil
}
