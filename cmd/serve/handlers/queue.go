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

// waitingInstruction is an admin instruction waiting for a turn, with the
// sender the panel names on its row. Trigger is the post it was also stored
// as. Held marks one the worker leaves alone, because the request that listed
// it runs it itself: an admin retry.
type waitingInstruction struct {
	Text    string
	Author  string
	Trigger *sqlc.Post
	Held    bool
}

// queueInstruction queues an instruction for the worker, which runs one per
// turn in the order they were queued.
func (h *Handlers) queueInstruction(item waitingInstruction) {
	h.liveMu.Lock()
	h.waiting = append(h.waiting, item)
	h.liveMu.Unlock()
	h.hub.publish(topicBusy)
	h.wakeWorker()
}

// takeInstruction removes the oldest instruction the worker runs. It counts as
// draining until its run begins, so the world never reads idle in between.
func (h *Handlers) takeInstruction() (waitingInstruction, bool) {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	i := slices.IndexFunc(h.waiting, func(w waitingInstruction) bool { return !w.Held })
	if h.stopped > 0 || i < 0 {
		return waitingInstruction{}, false
	}
	item := h.waiting[i]
	h.waiting = slices.Delete(h.waiting, i, i+1)
	h.draining = 1
	return item, true
}

// addWaiting and removeWaiting show an admin retry as queued while it waits
// for the changeset lock behind a running turn.
func (h *Handlers) addWaiting(label, author string) {
	h.liveMu.Lock()
	h.waiting = append(h.waiting, waitingInstruction{Text: label, Author: author, Held: true})
	h.liveMu.Unlock()
	h.hub.publish(topicBusy)
}

func (h *Handlers) removeWaiting(label, author string) {
	h.liveMu.Lock()
	for i, item := range h.waiting {
		if item.Held && item.Text == label && item.Author == author {
			h.waiting = append(h.waiting[:i], h.waiting[i+1:]...)
			break
		}
	}
	h.liveMu.Unlock()
	h.hub.publish(topicBusy)
	// An alert repair waits for this row, and no turn may follow to wake it.
	h.wakeWorker()
}

// queuePost queues a post for the worker. Posts that arrive while a
// changeset is running are collected into the next one, so a burst becomes one
// rewrite rather than a long queue.
func (h *Handlers) queuePost(post sqlc.Post) { h.queuePosts(post) }

// queuePosts queues several posts at once, so the worker takes them as one
// batch: a retry puts back the posts a failed turn answered.
func (h *Handlers) queuePosts(posts ...sqlc.Post) {
	h.liveMu.Lock()
	pending := h.addPendingLocked(posts)
	h.liveMu.Unlock()
	h.announceQueued(posts, pending)
}

// queuePostsIfIdle is queuePosts for a retry of the failed turn failedID: it
// queues only when nothing runs, waits or is queued and that turn is still the
// newest finished one, all checked under the same lock as the queueing, so a
// post, a turn or another retry that lands first wins and this one is refused.
func (h *Handlers) queuePostsIfIdle(ctx context.Context, failedID int64, posts ...sqlc.Post) bool {
	h.liveMu.Lock()
	if h.busyLocked() {
		h.liveMu.Unlock()
		return false
	}
	rows, err := h.queries.ListRecentTurns(ctx, 1)
	if err != nil || len(rows) == 0 || rows[0].ID != failedID || rows[0].Status != "failed" {
		h.liveMu.Unlock()
		return false
	}
	pending := h.addPendingLocked(posts)
	h.liveMu.Unlock()
	h.announceQueued(posts, pending)
	return true
}

func (h *Handlers) addPendingLocked(posts []sqlc.Post) int {
	for _, post := range posts {
		h.addPending(post)
	}
	return len(h.pending)
}

func (h *Handlers) announceQueued(posts []sqlc.Post, pending int) {
	h.hub.publish(topicBusy)

	for _, post := range posts {
		h.logger.Info("Post queued for a rewrite",
			slog.Int64("post_id", post.ID),
			slog.String("author", post.Author),
			slog.Int("pending", pending),
		)
	}

	h.wakeWorker()
}

// wakeWorker asks the worker to drain its queue. The channel holds one signal,
// so a burst of callers costs one wake.
func (h *Handlers) wakeWorker() {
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

// worker is the single background runner. It runs one changeset, for the
// oldest queued instruction or else the batch of queued posts, and goes back
// to waiting.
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

// clearDraining ends the handoff of a batch that did not become a turn.
func (h *Handlers) clearDraining() {
	h.liveMu.Lock()
	h.draining = 0
	h.liveMu.Unlock()
	h.hub.publish(topicBusy)
}

// drainPending takes the queued posts for the next turn. It reports false when
// a reset has paused work.
func (h *Handlers) drainPending() ([]sqlc.Post, bool) {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	if h.stopped > 0 {
		return nil, false
	}
	batch := h.pending
	h.pending = nil
	h.draining = len(batch)
	return batch, true
}

func (h *Handlers) runPending() {
	// Take the changeset lock before looking at the queue. A reset that holds
	// the lock then clears pending, so its posts cannot run after the reset.
	h.mu.Lock()
	defer h.mu.Unlock()

	// Admin instructions go first, one per turn. The lock is released after
	// each, and the next wake takes what is left.
	if item, ok := h.takeInstruction(); ok {
		h.runInstruction(item)
		h.wakeWorker()
		return
	}

	batch, ok := h.drainPending()
	if !ok {
		return
	}

	// A batch that turns out empty never starts a run, so the spinner hears
	// about the drained queue here. A batch that runs is published by
	// beginRun, and stays counted as queued until then, so nothing reads idle
	// in between. An empty batch is also when a queued alert repair gets its
	// turn.
	batch = h.liveOnly(context.Background(), batch)
	if len(batch) == 0 {
		if h.runQueuedRepair() {
			return
		}
		h.clearDraining()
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
		h.clearDraining()
		return
	}
	h.beginRun("post", h.postAuthorNames(context.Background(), batch))
	_, err := h.runChangesetHeld(ctx, "post", "", "", batch)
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

// runInstruction runs one queued instruction. Needs h.mu.
func (h *Handlers) runInstruction(item waitingInstruction) {
	defer h.clearDraining()
	ctx := context.Background()
	var triggers []sqlc.Post
	if item.Trigger != nil {
		triggers = h.liveOnly(ctx, []sqlc.Post{*item.Trigger})
		// A reset deleted the post, so the instruction belongs to the old world.
		if len(triggers) == 0 {
			return
		}
	}
	_, err := h.runChangesetLocked(ctx, "admin", item.Author, item.Text, triggers)
	if err != nil && !errors.Is(err, context.Canceled) {
		h.logger.Error("Instruction failed", slog.Any("error", err))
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

// stopWork cancels the model call in flight and drops the queues, so a reset
// does not wait minutes for a turn it is about to delete. Nothing new starts
// until every reset that called this has resumed.
func (h *Handlers) stopWork(cause error) {
	h.liveMu.Lock()
	h.stopped++
	h.pending = nil
	h.pendingRepair = nil
	h.waiting = slices.DeleteFunc(h.waiting, func(w waitingInstruction) bool { return !w.Held })
	h.draining = 0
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
		!h.running.Finishing && cancel != nil
	if match {
		h.running.Stopped = true
		h.running.Finishing = true
		h.running.publicDirty = true
	}
	h.liveMu.Unlock()
	if !match {
		return false
	}
	cancel(errAdminStop)
	h.hub.publish(topicBusy)
	return true
}

// resumeWork lets the worker run again. Work that arrived during the reset
// is still queued, and its wake was used up, so it gets one now.
func (h *Handlers) resumeWork() {
	h.liveMu.Lock()
	if h.stopped > 0 {
		h.stopped--
	}
	queued := h.stopped == 0 &&
		(len(h.pending) > 0 || len(h.waiting) > 0 || h.pendingRepair != nil)
	h.liveMu.Unlock()
	if queued {
		h.wakeWorker()
	}
}

// hasWork reports a queued post, a queued alert repair, an admin instruction
// waiting for the lock, or a turn in flight. A world with any of them is not
// idle.
func (h *Handlers) hasWork() bool {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	return h.busyLocked()
}

// busyLocked is hasWork for a caller that holds h.liveMu.
func (h *Handlers) busyLocked() bool {
	return h.running != nil || len(h.pending) > 0 || h.pendingRepair != nil ||
		h.draining > 0 || len(h.waiting) > 0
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

// interactiveWorkWaiting reports work that waits for the changeset lock: a
// queued post, a waiting admin instruction or an alert repair. Compaction
// yields between chunks when one arrives.
func (h *Handlers) interactiveWorkWaiting() bool {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	return len(h.pending) > 0 || len(h.waiting) > 0 || h.pendingRepair != nil
}

// oldestPendingID is the lowest id among posts waiting for a turn, or zero.
func (h *Handlers) oldestPendingID() int64 {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	var oldest int64
	for _, post := range h.pending {
		if oldest == 0 || post.ID < oldest {
			oldest = post.ID
		}
	}
	for _, item := range h.waiting {
		if item.Trigger != nil && (oldest == 0 || item.Trigger.ID < oldest) {
			oldest = item.Trigger.ID
		}
	}
	return oldest
}
