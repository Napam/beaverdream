package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/env"
	"github.com/Napam/beaverdream/lib/webmaster"
)

// changesetTimeout bounds one model call sequence. It is a backstop: a quiet
// stream is cut by the idle limits long before. A whole legal page is about
// 17 minutes of generation, and a few rounds follow it. TURN_TIMEOUT
// overrides it for a provider that is slower still.
var changesetTimeout = env.GetEnvPositiveDuration("TURN_TIMEOUT", time.Hour)

// beforeRoomLoad is a test seam that pauses a reserved turn just before it
// reads the room.
var beforeRoomLoad func(turnID int64)

// runChangeset runs one admin changeset and waits for it. It takes h.mu, then starts
// the timeout, so time spent queued behind another changeset does not eat the
// model's budget.
func (h *Handlers) runChangeset(
	ctx context.Context,
	origin string,
	instruction string,
	triggerPost *sqlc.Post,
) (webmaster.Result, error) {
	var triggers []sqlc.Post
	if triggerPost != nil {
		triggers = []sqlc.Post{*triggerPost}
	}
	return h.runChangesetBatch(ctx, origin, instruction, triggers)
}

// runChangesetBatch is runChangeset for a set of triggers: a coalesced burst, or the posts
// a retried turn answered.
func (h *Handlers) runChangesetBatch(
	ctx context.Context,
	origin string,
	instruction string,
	triggers []sqlc.Post,
) (webmaster.Result, error) {
	sender := adminAuthor(ctx)
	if origin == "admin" {
		h.addWaiting(instruction, sender)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if origin == "admin" {
		h.removeWaiting(instruction, sender)
	}
	return h.runChangesetLocked(ctx, origin, instruction, triggers)
}

// runChangesetLocked runs one changeset with h.mu held. A caller that has to read the
// rows behind the triggers takes the lock itself, so a reset cannot slip
// between the read and the run.
func (h *Handlers) runChangesetLocked(
	ctx context.Context,
	origin string,
	instruction string,
	triggers []sqlc.Post,
) (webmaster.Result, error) {
	ctx, cancel := changesetContext(ctx)
	defer cancel(nil)
	if !h.startRun(cancel) {
		return webmaster.Result{}, errors.New("the world is resetting")
	}
	defer h.clearRun()

	runAuthors := postAuthors(triggers)
	switch origin {
	case "admin":
		runAuthors = []string{adminAuthor(ctx)}
	case autoRepairOrigin:
		runAuthors = []string{autoRepairAuthor}
	}
	h.beginRun(origin, runAuthors)
	res, err := h.runChangesetHeld(ctx, origin, instruction, triggers)
	h.endRun(err)
	return res, err
}

// runChangesetHeld is runChangeset with h.mu already held. triggerPosts is empty for admin
// instructions, which never become posts. A burst arrives as several triggers.
// On a model error the site is left alone; a partial rewrite is worse than no
// rewrite.
func (h *Handlers) runChangesetHeld(
	ctx context.Context,
	origin string,
	instruction string,
	triggerPosts []sqlc.Post,
) (webmaster.Result, error) {
	batchStart := time.Now()
	current, err := h.queries.CurrentSite(ctx)
	if err != nil {
		return webmaster.Result{}, fmt.Errorf("current site: %w", err)
	}

	triggers := make([]webmaster.Post, 0, len(triggerPosts))
	for _, post := range triggerPosts {
		triggers = append(triggers, h.postFromRow(ctx, post))
	}
	if len(triggers) == 0 {
		author := "admin"
		if origin == autoRepairOrigin {
			author = autoRepairAuthor
		}
		triggers = []webmaster.Post{{Author: author, Body: instruction}}
	}

	// Reserving the turn before reading the log is what makes the transcript
	// honest: posts that arrive during this run get a higher id, so the next
	// turn sees them after this one, where they belong.
	//
	// The author column names who the turn answers, so the admin panel can
	// tell turns apart after they finish.
	turnBody := ""
	if origin == "admin" || origin == autoRepairOrigin {
		turnBody = instruction
	}
	authors := []string{adminAuthor(ctx)}
	if origin == autoRepairOrigin {
		authors = []string{autoRepairAuthor}
	} else if origin != "admin" && len(triggerPosts) > 0 {
		authors = h.postAuthorNames(ctx, triggerPosts)
	}
	var turn sqlc.Turn
	err = h.inTx(ctx, func(q *sqlc.Queries) error {
		var err error
		turn, err = q.StartTurn(ctx, sqlc.StartTurnParams{
			Kind:   webmaster.TurnChangeset,
			Author: strings.Join(authors, ", "),
			Body:   turnBody,
			Origin: origin,
		})
		if err != nil {
			return err
		}
		for _, post := range triggerPosts {
			err = q.AddTurnTrigger(ctx, sqlc.AddTurnTriggerParams{
				TurnID: turn.ID,
				PostID: post.ID,
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return webmaster.Result{}, fmt.Errorf("start turn: %w", err)
	}
	h.setRunningTurn(turn.ID)

	postIDs := make([]int64, 0, len(triggers))
	for _, post := range triggers {
		if post.ID > 0 {
			postIDs = append(postIDs, post.ID)
		}
	}
	startAttrs := []any{
		slog.Int64("turn_id", turn.ID),
		slog.String("origin", origin),
		slog.Int("posts", len(postIDs)),
		slog.Any("post_ids", postIDs),
		slog.Any("authors", authors),
	}
	if origin == "admin" {
		startAttrs = append(startAttrs, slog.String("instruction", instruction))
	}
	h.logger.Info("Changeset started", startAttrs...)

	// A turn that never reaches the finish transaction must not stay
	// "running": the next prompt would treat it as a turn in flight forever.
	finished := false
	defer func() {
		if finished {
			return
		}
		closeCtx, cancel := context.WithTimeout(
			context.WithoutCancel(ctx),
			10*time.Second,
		)
		defer cancel()
		h.liveMu.Lock()
		var messages []webmaster.Message
		stopped := false
		if h.running != nil && h.running.TurnID == turn.ID {
			messages = h.running.Messages
			stopped = h.running.Stopped
		}
		h.liveMu.Unlock()
		if len(messages) > 0 {
			h.saveRunningMessages(turn.ID, messages)
		}
		errorText := "the changeset did not finish"
		if stopped {
			errorText = errAdminStop.Error()
		}
		if err := h.queries.FailTurn(closeCtx, sqlc.FailTurnParams{
			ErrorText: errorText,
			ID:        turn.ID,
		}); err != nil {
			h.logger.Error(
				"Failed to close an unfinished turn",
				slog.Int64("turn_id", turn.ID),
				slog.Any("error", err),
			)
		}
	}()

	currentSite := h.siteWithShared(ctx, current)
	currentSite.JournalStored = h.journalStored(ctx)
	currentSite.Holdings = h.holdingTotals(ctx)
	if seed, err := h.queries.SeedSiteVersion(ctx); err == nil {
		currentSite.Plain = sameSiteContent(current, seed)
	}
	if count, err := h.queries.CountChangedSinceHeal(ctx); err == nil {
		currentSite.ChangesSinceHeal = int(count)
	}

	// The budget and the model settings are read once, so a change by an
	// admin applies from the next turn and never splits one.
	limits, _ := effectiveLimits(ctx, h.reg, h.cfg, h.logger)
	model := effectiveTurnModel(ctx, h.reg, h.cfg, h.runner, h.logger)
	if beforeRoomLoad != nil {
		beforeRoomLoad(turn.ID)
	}
	room, err := h.roomFor(ctx, turn.ID)
	if err != nil {
		if h.turnStopped(turn.ID) {
			return webmaster.Result{}, errAdminStop
		}
		return webmaster.Result{}, err
	}
	room.Limits = limits
	room.Model = model
	// What visitors did on the page being replaced is the only report the
	// model gets from the browser. A version with no counters adds nothing.
	room.Play = h.versionPlay(ctx, current)
	// A post that follows a turn's version is answering that change, so the
	// prompt carries what the turn wrote.
	room.LastChanges = h.lastChangeForTurn(ctx, current, triggerPosts)

	var res webmaster.Result
	var mutErr error
	var elapsed int64
	if h.acquireModel(ctx) {
		start := time.Now()
		res, mutErr = h.runner.RunPosts(ctx, currentSite, room, triggers)
		elapsed = time.Since(start).Milliseconds()
		h.releaseModel()
	} else {
		mutErr = context.Cause(ctx)
		if mutErr == nil {
			mutErr = ctx.Err()
		}
	}
	cause := context.Cause(ctx)
	stopped := h.setFinishing(turn.ID)
	if stopped {
		mutErr = errAdminStop
		res.Changed = false
		res.Changes = ""
		res.Reply = ""
		res.Notes = nil
		res.Done = false
		res.Reason = ""
	} else if mutErr == nil && cause != nil {
		mutErr = cause
	}
	if mutErr != nil {
		res.Changed = false
		res.Changes = ""
		res.Reply = ""
		res.Notes = nil
		res.Done = false
	}

	status := "silent"
	switch {
	case res.Changed:
		status = "changed"
	case res.Done:
		status = "kept"
	}
	if mutErr != nil {
		status = "error"
	}

	// A turn that ran out of rounds without done is the one case where the
	// reason line is the only clue, so say what the last round was doing.
	if mutErr == nil && !res.Done {
		h.logger.Warn("Changeset ended without done",
			slog.Int64("turn_id", turn.ID),
			slog.Int("rounds", len(res.Rounds)),
			slog.Int("max_rounds", model.MaxRounds),
			slog.String("status", status),
			slog.String("reason", res.Reason),
			slog.Bool("changed", res.Changed),
			slog.String("last_round", lastRoundLine(res)),
		)
	}

	// Notes survive a turn that changed nothing, and a failed turn: they are
	// the webmaster's memory, not part of the page.
	notes := room.Notes
	if res.Notes != nil {
		notes = *res.Notes
	}

	messagesJSON := "[]"
	if data, err := json.Marshal(res.Messages); err != nil {
		h.logger.Error("Failed to marshal changeset messages", slog.Any("error", err))
	} else {
		messagesJSON = string(data)
	}
	errorText := ""
	if mutErr != nil {
		errorText = mutErr.Error()
		if stopped || errors.Is(context.Cause(ctx), errAdminStop) {
			errorText = errAdminStop.Error()
			mutErr = errAdminStop
		}
	}

	// The version and the finished turn land together, so a reader never sees
	// a "changed" turn without its page, or a page with no explanation. The
	// write uses a detached context: on a model timeout the changeset context
	// is already dead, and the record of the failure still has to land.
	finishCtx, cancel := context.WithTimeout(
		context.WithoutCancel(ctx),
		10*time.Second,
	)
	defer cancel()

	// A reply goes on the page from any turn that did not fail. A silent turn
	// can carry one: its done was deferred and never called again, and the
	// reply it gave is still what the visitors asked for. It is written last
	// in the transaction, so it takes the newest id and reaches every open
	// page past posts that arrived while the turn ran.
	reply := ""
	if status != "error" {
		reply = res.Reply
	}
	var versionID sql.NullInt64
	txErr := h.inTx(finishCtx, func(q *sqlc.Queries) error {
		if res.Changed {
			version, err := insertVersion(finishCtx, q, sqlc.CreateSiteVersionParams{
				Css:           res.Site.CSS,
				Html:          res.Site.HTML,
				StateSchema:   webmaster.NormalizeSchema(res.Site.StateSchema),
				JournalSchema: webmaster.NormalizeSchema(res.Site.JournalSchema),
				TurnID:        sql.NullInt64{Int64: turn.ID, Valid: true},
				Reason:        res.Reason,
			})
			if err != nil {
				return err
			}
			versionID = sql.NullInt64{Int64: version.ID, Valid: true}
			// The room log is how the webmaster hears that its page and the
			// stored schema disagree.
			note := webmaster.RefitJournalNote(res.Site.JournalSchema, version.JournalSchema)
			if note != "" {
				if _, err := q.CreateTurn(finishCtx, sqlc.CreateTurnParams{
					Kind:   webmaster.TurnJournal,
					Author: "server",
					Body:   note,
				}); err != nil {
					return fmt.Errorf("record the schema note: %w", err)
				}
			}
		}
		if err := q.FinishTurn(finishCtx, sqlc.FinishTurnParams{
			Said:       res.Reason,
			Changes:    res.Changes,
			Notes:      notes,
			Status:     status,
			ErrorText:  errorText,
			Messages:   messagesJSON,
			DurationMs: elapsed,
			ID:         turn.ID,
		}); err != nil {
			return err
		}
		if reply == "" {
			return nil
		}
		_, err := q.CreateReply(finishCtx, reply)
		return err
	})
	var postToVersion time.Duration
	if txErr != nil {
		mutErr = fmt.Errorf("store turn: %w", txErr)
		status = "error"
	} else {
		finished = true
		// Usage is charged after the world commit, never inside it: the two
		// files cannot share a transaction. A crash here loses one turn's
		// charge, which is the accepted gap. Admin turns and admin-authored
		// shares are exempt in the registry.
		h.recordUsage(ctx, origin, triggerPosts, turn.ID, res)
		// The lobby's cache follows the page and the turn. A new version
		// clears the alerts that were open against the old page; a kept,
		// silent or failed turn leaves them standing.
		pageBytes := len(currentSite.CSS) + len(currentSite.HTML)
		if versionID.Valid {
			pageBytes = len(res.Site.CSS) + len(res.Site.HTML)
		}
		h.recordWorldHealth(finishCtx, status, pageBytes, versionID.Valid)
		// The conversation is stored now, so the inspector can drop the live
		// rounds before compaction runs.
		h.finishRunningTurn()
		if reply != "" {
			h.hub.publish(topicPosts)
		}
		if versionID.Valid {
			h.setVersion(versionID.Int64)
			if oldest, ok := oldestPostTime(triggerPosts); ok {
				postToVersion = time.Since(oldest)
			}
			if what := webmaster.PostsSwallowedBy(res.Site); what != "" {
				h.logger.Warn("The new page hides its posts",
					slog.Int64("version_id", versionID.Int64),
					slog.String("cause", what),
				)
			}
		}
	}

	// Compaction runs after the turn has landed, so a slow summary delays the
	// next turn rather than this one's page. It is best effort: a failed
	// summary must not take the changeset down with it, and the same turns are
	// retried next time. The page the next turn reads counts against the
	// budget. The changeset deadline may already be spent, so compaction runs
	// on its own clock; summarize bounds each model call.
	//
	// A reset cancels this turn and then waits for the lock. Summarizing turns
	// the reset is about to delete would put a model call back in that wait,
	// so a canceled turn skips it.
	nextPage := currentSite
	if res.Changed {
		nextPage = res.Site
	}
	compactStart := time.Now()
	if ctx.Err() != context.Canceled {
		compactCtx, cancelCompaction := compactionContext(ctx)
		err := h.compactRoom(
			compactCtx,
			turn.ID,
			int64(webmaster.PageRunes(currentSite)),
			int64(webmaster.PageRunes(nextPage)),
			promptChargeFromRounds(res.Rounds),
			limits,
			model,
		)
		cause := context.Cause(compactCtx)
		cancelCompaction(nil)
		if err != nil {
			if !errors.Is(cause, errWorldReset) && !errors.Is(cause, errWorldClosed) {
				h.logger.Error("Failed to compact the room", slog.Any("error", err))
			}
		}
	}
	compactMs := time.Since(compactStart).Milliseconds()

	attrs := []any{
		slog.Int64("turn_id", turn.ID),
		slog.String("origin", origin),
		slog.String("status", status),
		slog.Int64("version_id", versionID.Int64),
		slog.Int64("duration_ms", elapsed),
		slog.String("said", res.Reason),
		slog.Int("reply_runes", utf8.RuneCountInString(reply)),
		slog.String("changes", res.Changes),
	}
	attrs = append(attrs, roundAttrs(res)...)
	attrs = append(attrs,
		slog.Int("summary_runes", utf8.RuneCountInString(room.Summary)),
		slog.Int("notes_runes", utf8.RuneCountInString(room.Notes)),
		slog.Int("log_runes", webmaster.LogRunes(room.Log, triggerIDs(triggers))),
		slog.Int("page_runes", webmaster.PageRunes(currentSite)),
		slog.Int64("compact_ms", compactMs),
	)
	if oldest, ok := oldestPostTime(triggerPosts); ok {
		attrs = append(attrs,
			slog.Int64("queue_wait_ms", batchStart.Sub(oldest).Milliseconds()),
			slog.Int64("post_to_version_ms", postToVersion.Milliseconds()),
		)
	}
	h.logger.Info("Changeset finished", attrs...)

	return res, mutErr
}

// acquireModel takes the instance-wide model turn slot, or gives up when the
// turn is canceled while it waits. A nil semaphore means no cap.
func (h *Handlers) acquireModel(ctx context.Context) bool {
	if h.modelSem == nil {
		return true
	}
	select {
	case h.modelSem <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (h *Handlers) releaseModel() {
	if h.modelSem != nil {
		<-h.modelSem
	}
}

// roundAttrs sums the rounds of one changeset for the finish log. A done-only
// last round after earlier rounds is a round spent on one sentence, which the
// prompt asks the model to avoid.
func roundAttrs(res webmaster.Result) []any {
	var prompt, cached, rejected, truncated int64
	for _, round := range res.Rounds {
		prompt += round.PromptTokens
		cached += round.CachedTokens
		rejected += int64(round.Rejected)
		if round.FinishReason == "length" {
			truncated++
		}
	}
	doneOnly := false
	if n := len(res.Rounds); n > 1 {
		last := res.Rounds[n-1].Tools
		doneOnly = len(last) == 1 && last[0] == "done"
	}
	cacheRatio := 0.0
	if prompt > 0 {
		cacheRatio = math.Round(float64(cached)/float64(prompt)*100) / 100
	}
	return []any{
		slog.Int("rounds", len(res.Rounds)),
		slog.Int("done_round", res.DoneRound),
		slog.Bool("done", res.Done),
		slog.Bool("last_round_done_only", doneOnly),
		slog.Int64("rejected", rejected),
		slog.Int64("truncated_rounds", truncated),
		slog.Int64("prompt_tokens", prompt),
		slog.Float64("cached_ratio", cacheRatio),
	}
}

// lastRoundLine names what the final round called and what came back, so a
// turn that ran out of rounds says what the model was busy with.
func lastRoundLine(res webmaster.Result) string {
	if len(res.Rounds) == 0 {
		return ""
	}
	return strings.Join(res.Rounds[len(res.Rounds)-1].Outcomes, " | ")
}

// triggerIDs is the set of posts a turn answers, which the log skips.
func triggerIDs(triggers []webmaster.Post) map[int64]bool {
	ids := make(map[int64]bool, len(triggers))
	for _, trigger := range triggers {
		ids[trigger.ID] = true
	}
	return ids
}

// oldestPostTime is when the first post of a batch was written. Admin turns
// have no posts.
func oldestPostTime(posts []sqlc.Post) (time.Time, bool) {
	var oldest time.Time
	for _, post := range posts {
		created, err := time.Parse(time.RFC3339Nano, post.CreatedAt)
		if err != nil {
			continue
		}
		if oldest.IsZero() || created.Before(oldest) {
			oldest = created
		}
	}
	return oldest, !oldest.IsZero()
}

// changesetContext detaches the work from the request, so a refresh does not
// cancel a changeset halfway, then bounds it.
func changesetContext(ctx context.Context) (context.Context, context.CancelCauseFunc) {
	return runContext(context.WithoutCancel(ctx))
}

type lifecycleContextKey struct{}

// turnStopped reports whether an admin stop was accepted for this turn.
func (h *Handlers) turnStopped(turnID int64) bool {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	return h.running != nil && h.running.TurnID == turnID && h.running.Stopped
}

// runContext bounds one turn by changesetTimeout. Its cancel takes a cause, so
// a stop from the admin can be told from a timeout or a reset. A separate
// lifecycle context follows only reset and world close, so compaction can
// still be canceled after the turn deadline fired.
func runContext(parent context.Context) (context.Context, context.CancelCauseFunc) {
	lifecycle, cancelLifecycle := context.WithCancelCause(parent)
	modelBase, cancelModel := context.WithCancelCause(parent)
	ctx, cancelTimeout := context.WithTimeout(modelBase, changesetTimeout)
	ctx = context.WithValue(ctx, lifecycleContextKey{}, lifecycle)
	return ctx, func(cause error) {
		if !errors.Is(cause, errAdminStop) &&
			!errors.Is(cause, context.DeadlineExceeded) {
			cancelLifecycle(cause)
		}
		cancelModel(cause)
		cancelTimeout()
	}
}
