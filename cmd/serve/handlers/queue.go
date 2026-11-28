package handlers

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"slices"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
)

// waitingInstruction is an admin instruction queued behind a running turn,
// with the sender the panel names on its row.
type waitingInstruction struct {
	Text   string
	Author string
}

// addWaiting and removeWaiting show an admin instruction as queued while it
// waits for the changeset lock behind a running turn.
func (h *Handlers) addWaiting(instruction, author string) {
	h.liveMu.Lock()
	h.waiting = append(h.waiting, waitingInstruction{Text: instruction, Author: author})
	h.liveMu.Unlock()
	h.hub.publish(topicBusy)
}

func (h *Handlers) removeWaiting(instruction, author string) {
	h.liveMu.Lock()
	for i, item := range h.waiting {
		if item.Text == instruction && item.Author == author {
			h.waiting = append(h.waiting[:i], h.waiting[i+1:]...)
			break
		}
	}
	h.liveMu.Unlock()
	h.hub.publish(topicBusy)
}

// queuePost queues a post for the worker. Posts that arrive while a
// changeset is running are collected into the next one, so a burst becomes one
// rewrite rather than a long queue.
func (h *Handlers) queuePost(post sqlc.Post) {
	h.liveMu.Lock()
	h.addPending(post)
	pending := len(h.pending)
	h.liveMu.Unlock()
	h.hub.publish(topicBusy)

	h.logger.Info("Post queued for a rewrite",
		slog.Int64("post_id", post.ID),
		slog.String("author", post.Author),
		slog.Int("pending", pending),
	)

	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// addPending keeps the queue in post id order. Concurrent requests store their
// post before they queue it, so arrival order need not match id order, and the
// batch cap must keep the newest ids. Needs h.liveMu.
func (h *Handlers) addPending(post sqlc.Post) {
	h.pending = append(h.pending, post)
	slices.SortStableFunc(h.pending, func(a, b sqlc.Post) int {
		return cmp.Compare(a.ID, b.ID)
	})
}

// worker is the single background runner. It drains the queue, runs one
// changeset for the batch, and goes back to waiting.
func (h *Handlers) worker() {
	for {
		select {
		case <-h.stop:
			return
		case <-h.wake:
		}
		h.runPending()
	}
}

func (h *Handlers) runPending() {
	// Take the changeset lock before looking at the queue. A reset that holds
	// the lock then clears pending, so its posts cannot run after the reset.
	h.mu.Lock()
	defer h.mu.Unlock()

	h.liveMu.Lock()
	if h.stopped > 0 {
		h.liveMu.Unlock()
		return
	}
	batch := h.pending
	h.pending = nil
	h.liveMu.Unlock()

	// A batch that turns out empty or capped never starts a run, so the
	// spinner hears about the drained queue here. A batch that runs is
	// published by beginRun, without a not-busy flash in between.
	batch = h.liveOnly(context.Background(), batch)
	if len(batch) == 0 {
		h.hub.publish(topicBusy)
		return
	}
	if len(batch) > maxBatchPosts {
		dropped := batch[:len(batch)-maxBatchPosts]
		droppedIDs := make([]int64, len(dropped))
		for i, post := range dropped {
			droppedIDs[i] = post.ID
		}
		h.logger.Warn("Queued posts dropped from the batch",
			slog.Int("dropped", len(dropped)),
			slog.Any("post_ids", droppedIDs),
			slog.Int("kept", maxBatchPosts),
		)
		batch = batch[len(batch)-maxBatchPosts:]
	}

	batchIDs := make([]int64, len(batch))
	for i, post := range batch {
		batchIDs[i] = post.ID
	}
	h.logger.Info("Changeset batch ready",
		slog.Int("posts", len(batch)),
		slog.Any("post_ids", batchIDs),
	)

	ctx, cancel := runContext(context.Background())
	if !h.startRun(cancel) {
		cancel(nil)
		return
	}
	h.beginRun("post", h.postAuthorNames(context.Background(), batch))
	_, err := h.runChangesetHeld(ctx, "post", "", batch)
	cancel(nil)
	h.clearRun()
	h.endRun(err)

	// A reset cancels the turn in flight on purpose, so that is not a failure.
	if err != nil && !errors.Is(err, context.Canceled) {
		h.logger.Error(
			"Changeset failed",
			slog.Int64("post_id", batch[len(batch)-1].ID),
			slog.Int("batch", len(batch)),
			slog.Any("error", err),
		)
	}
}

const maxBatchPosts = 10

// liveOnly drops queued posts that a reset deleted. Post ids are rewound by a
// reset, so an id alone proves nothing: the stored row must match the queued
// post on id, author, body and creation time. A different post that reuses the
// id has a different timestamp, or different text. Needs h.mu.
func (h *Handlers) liveOnly(ctx context.Context, batch []sqlc.Post) []sqlc.Post {
	kept := make([]sqlc.Post, 0, len(batch))
	for _, post := range batch {
		stored, err := h.queries.GetPost(ctx, post.ID)
		if err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				h.logger.Error("Failed to check a queued post",
					slog.Int64("post_id", post.ID), slog.Any("error", err))
			}
			continue
		}
		if stored != post {
			continue
		}
		kept = append(kept, post)
	}
	return kept
}

// stopWork cancels the model call in flight and drops the queue, so a reset
// does not wait minutes for a turn it is about to delete. Nothing new starts
// until every reset that called this has resumed.
func (h *Handlers) stopWork(cause error) {
	h.liveMu.Lock()
	h.stopped++
	h.pending = nil
	cancel := h.cancelRun
	h.cancelRun = nil
	h.liveMu.Unlock()
	if cancel != nil {
		cancel(cause)
	}
	h.hub.publish(topicBusy)
}

// errWorldReset, errWorldClosed and errAdminStop are the causes a turn's
// context carries when it is canceled on purpose.
var (
	errWorldReset  = errors.New("the world was reset")
	errWorldClosed = errors.New("the world closed")
	errAdminStop   = errors.New("stopped by admin")
)

// stopTurn cancels the running turn when it is the one the admin looked at.
// A stop that arrives after the turn ended names an old id and does nothing,
// so it cannot cancel the next turn. It never takes h.mu, which the running
// turn holds, and it leaves the queue alone: the posts still get their turn.
func (h *Handlers) stopTurn(turnID int64) bool {
	h.liveMu.Lock()
	cancel := h.cancelRun
	match := h.running != nil && h.running.TurnID == turnID && turnID != 0 &&
		!h.running.Finishing
	h.liveMu.Unlock()
	if !match || cancel == nil {
		return false
	}
	cancel(errAdminStop)
	return true
}

// resumeWork lets the worker run again. A post that arrived during the reset
// is still queued, and its wake was used up, so it gets one now.
func (h *Handlers) resumeWork() {
	h.liveMu.Lock()
	if h.stopped > 0 {
		h.stopped--
	}
	queued := h.stopped == 0 && len(h.pending) > 0
	h.liveMu.Unlock()
	if queued {
		select {
		case h.wake <- struct{}{}:
		default:
		}
	}
}

// hasWork reports a queued post, an admin instruction waiting for the lock,
// or a turn in flight. A world with any of them is not idle.
func (h *Handlers) hasWork() bool {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	return h.running != nil || len(h.pending) > 0 || len(h.waiting) > 0
}

// queuedWork copies the posts waiting for the next turn and the admin
// instructions waiting behind the running one, so a page can show them
// without holding the lock while it renders.
func (h *Handlers) queuedWork() ([]sqlc.Post, []waitingInstruction) {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	return append([]sqlc.Post(nil), h.pending...),
		append([]waitingInstruction(nil), h.waiting...)
}

// oldestPendingID is the lowest id among queued posts, or zero.
func (h *Handlers) oldestPendingID() int64 {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	var oldest int64
	for _, post := range h.pending {
		if oldest == 0 || post.ID < oldest {
			oldest = post.ID
		}
	}
	return oldest
}
