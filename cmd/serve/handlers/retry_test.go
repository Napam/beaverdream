package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/webmaster"
	"github.com/Napam/beaverdream/web/pages"
)

// failingModel makes every model call fail while the returned flag is set.
func failingModel(t *testing.T) (*handlers.Handlers, *sqlc.Queries, *atomic.Bool) {
	t.Helper()
	var failing atomic.Bool
	failing.Store(true)
	h, queries := setupWithModel(t, handlers.Config{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && failing.Load() {
				http.Error(w, "SECRETMODELERROR", http.StatusInternalServerError)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	return h, queries, &failing
}

// failedPostTurn posts, waits for the turn to fail and for the world to go
// idle, and returns the failed turn.
func failedPostTurn(
	t *testing.T,
	h *handlers.Handlers,
	queries *sqlc.Queries,
) sqlc.ListChangesetsRow {
	t.Helper()
	postForm(t, h.CreatePost, "/posts", url.Values{"body": {"make it matrix"}})
	waitFor(t, "the turn to fail", func() bool {
		turns, err := queries.ListChangesets(context.Background(), 5)
		return err == nil && len(turns) == 1 && turns[0].Status == "error" && !h.HasWorkForTest()
	})
	turns, _ := queries.ListChangesets(context.Background(), 5)
	return turns[0]
}

func indexBody(t *testing.T, h *handlers.Handlers) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.Index(rec, withIdentity(httptest.NewRequest(http.MethodGet, "/", nil), "dave"))
	return rec.Body.String()
}

func retry(t *testing.T, h *handlers.Handlers) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/progress/retry", nil)
	req.Header.Set("Datastar-Request", "true")
	rec := httptest.NewRecorder()
	h.RetryProgress(rec, withIdentity(req, "dave"))
	return rec
}

func triggerIDs(t *testing.T, queries *sqlc.Queries, turn int64) []int64 {
	t.Helper()
	posts, err := queries.ListTriggerPosts(context.Background(), turn)
	if err != nil {
		t.Fatalf("trigger posts: %v", err)
	}
	ids := make([]int64, len(posts))
	for i, post := range posts {
		ids[i] = post.ID
	}
	return ids
}

// A failed turn turns the shell's checkmark into a cross, and a retry puts the
// same posts through the worker as a new turn. When it succeeds the cross is
// gone, and a second click is refused.
func TestRetryRerunsTheFailedPostsAndClearsTheCross(t *testing.T) {
	h, queries, failing := failingModel(t)
	failed := failedPostTurn(t, h, queries)
	if !strings.Contains(indexBody(t, h), "bd-pg-cross") {
		t.Error("the shell does not show the cross after a failed turn")
	}

	failing.Store(false)
	if rec := retry(t, h); rec.Code != http.StatusNoContent {
		t.Fatalf("retry status = %d, want 204: %s", rec.Code, rec.Body.String())
	}
	if rec := retry(t, h); rec.Code != http.StatusConflict {
		t.Errorf("a second retry status = %d, want 409", rec.Code)
	}
	waitFor(t, "the retry to succeed", func() bool {
		turns, err := queries.ListChangesets(context.Background(), 5)
		return err == nil && len(turns) == 2 && turns[0].Status != "running" && !h.HasWorkForTest()
	})
	turns, _ := queries.ListChangesets(context.Background(), 5)
	if turns[0].Status == "error" || turns[0].ID == failed.ID {
		t.Fatalf("newest turn = %+v, want a new turn that did not fail", turns[0])
	}
	got, want := triggerIDs(t, queries, turns[0].ID), triggerIDs(t, queries, failed.ID)
	if len(got) == 0 || len(got) != len(want) || got[0] != want[0] {
		t.Errorf("retry answered posts %v, want %v", got, want)
	}
	if strings.Contains(indexBody(t, h), "bd-pg-cross") {
		t.Error("the cross stayed after a turn succeeded")
	}
	if rec := retry(t, h); rec.Code != http.StatusConflict {
		t.Errorf("a retry of a recovered turn status = %d, want 409", rec.Code)
	}
}

// An admin retry waiting for the changeset lock already counts as work, so a
// player's Retry cannot queue the posts it is about to answer.
func TestAdminRetryBlocksAPlayerRetryWhileItWaits(t *testing.T) {
	h, queries, failing := failingModel(t)
	failed := failedPostTurn(t, h, queries)
	failing.Store(false)

	release := h.LockChangesetsForTest()
	done := make(chan struct{})
	go func() {
		defer close(done)
		postAdminAt(t, h.RetryTurn, "/admin/turns/retry", strconv.FormatInt(failed.ID, 10))
	}()
	waitFor(t, "the admin retry to count as work", h.HasWorkForTest)
	if rec := retry(t, h); rec.Code != http.StatusConflict {
		t.Errorf("player retry beside an admin retry = %d, want 409", rec.Code)
	}
	release()
	<-done
	if turns, _ := queries.ListChangesets(context.Background(), 5); len(turns) != 2 {
		t.Errorf("turns = %d, want the failed one and one retry", len(turns))
	}
	if h.HasWorkForTest() {
		t.Error("the admin retry left the world busy")
	}
}

// A retry names the failed turn it answers and is refused when a newer turn
// has finished since, whatever it saw before.
func TestQueuePostsIfIdleRefusesAnOlderFailure(t *testing.T) {
	h, queries, _ := failingModel(t)
	first := failedPostTurn(t, h, queries)
	if rec := retry(t, h); rec.Code != http.StatusNoContent {
		t.Fatalf("retry = %d, want 204", rec.Code)
	}
	waitFor(t, "the retry to fail again", func() bool {
		turns, err := queries.ListChangesets(context.Background(), 5)
		return err == nil && len(turns) == 2 && turns[0].Status == "error" && !h.HasWorkForTest()
	})
	posts, err := queries.ListTriggerPosts(context.Background(), first.ID)
	if err != nil || len(posts) == 0 {
		t.Fatalf("trigger posts = %v, %v", posts, err)
	}
	if h.QueuePostsIfIdleForTest(context.Background(), first.ID, posts...) || h.HasWorkForTest() {
		t.Error("a retry of an older failure queued the posts again")
	}
}

// Without a play session the retry route answers 204 and queues nothing; over
// budget it refuses with 429 and queues nothing.
func TestRetryRefusesWithoutASessionAndOverBudget(t *testing.T) {
	h, queries, failing := failingModel(t)
	failedPostTurn(t, h, queries)
	failing.Store(false)

	rec := httptest.NewRecorder()
	h.RetryProgress(rec, httptest.NewRequest(http.MethodPost, "/progress/retry", nil))
	if rec.Code != http.StatusNoContent || h.HasWorkForTest() {
		t.Fatalf(
			"anonymous retry = %d, work = %v, want 204 and nothing queued",
			rec.Code,
			h.HasWorkForTest(),
		)
	}

	h.SetBudgetForTest(registry.Budget{Identity: 1, Global: 1000})
	if err := h.RegistryForTest().
		RecordUsage(context.Background(), "dave", h.WorldForTest().ID, 1, 1); err != nil {
		t.Fatalf("seed usage: %v", err)
	}
	if rec := retry(t, h); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("over-budget retry = %d, want 429", rec.Code)
	}
	if h.HasWorkForTest() {
		t.Error("the refused retry queued work")
	}
	if turns, _ := queries.ListChangesets(context.Background(), 5); len(turns) != 1 {
		t.Errorf("turns = %d, want only the failed one", len(turns))
	}
}

// The retry budget check reads the stored admin budgets, not only the env
// budget: a stored per-identity budget of 1 refuses a poster already past it,
// and clearing the row lets the retry through.
func TestRetryReadsTheStoredBudget(t *testing.T) {
	h, queries, failing := failingModel(t)
	failedPostTurn(t, h, queries)
	failing.Store(false)

	reg := h.RegistryForTest()
	ctx := context.Background()
	if err := reg.RecordUsage(ctx, "dave", h.WorldForTest().ID, 1, 1); err != nil {
		t.Fatalf("seed usage: %v", err)
	}
	if _, err := reg.DB().ExecContext(ctx, `INSERT INTO settings (key, value, updated_at)
		VALUES (?, '1', strftime('%Y-%m-%dT%H:%M:%fZ'))`,
		registry.SettingDailyTokensIdentity); err != nil {
		t.Fatalf("seed stored budget: %v", err)
	}
	if rec := retry(t, h); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("retry over the stored budget = %d, want 429", rec.Code)
	}
	if h.HasWorkForTest() {
		t.Error("the refused retry queued work")
	}
	if turns, _ := queries.ListChangesets(context.Background(), 5); len(turns) != 1 {
		t.Fatalf("turns = %d, want only the failed one", len(turns))
	}

	if _, err := reg.DB().ExecContext(ctx, `DELETE FROM settings WHERE key = ?`,
		registry.SettingDailyTokensIdentity); err != nil {
		t.Fatalf("clear stored budget: %v", err)
	}
	if rec := retry(t, h); rec.Code != http.StatusNoContent {
		t.Fatalf(
			"retry after clearing the stored budget = %d, want 204: %s",
			rec.Code,
			rec.Body.String(),
		)
	}
	waitFor(t, "the retry to succeed", func() bool {
		turns, err := queries.ListChangesets(context.Background(), 5)
		return err == nil && len(turns) == 2 && turns[0].Status != "running" && !h.HasWorkForTest()
	})
}

// The Retry button names the turn it was drawn for; a click for an older
// failure is refused.
func TestRetryRefusesAStaleTurn(t *testing.T) {
	h, queries, failing := failingModel(t)
	failed := failedPostTurn(t, h, queries)
	event := openProgress(t, h, true).next(t, []string{`id="bd-progress-retry"`})
	if !strings.Contains(event.data, "/progress/retry?turn="+strconv.FormatInt(failed.ID, 10)) {
		t.Fatalf("the retry button does not name its turn: %s", event.data)
	}
	failing.Store(false)
	req := httptest.NewRequest(
		http.MethodPost,
		"/progress/retry?turn="+strconv.FormatInt(failed.ID+1000, 10),
		nil,
	)
	rec := httptest.NewRecorder()
	h.RetryProgress(rec, withIdentity(req, "dave"))
	if rec.Code != http.StatusConflict || h.HasWorkForTest() {
		t.Errorf(
			"stale retry = %d, work = %v, want 409 and nothing queued",
			rec.Code,
			h.HasWorkForTest(),
		)
	}
}

// A retry is charged to the posters of the failed turn, so a poster over
// budget blocks it whoever clicks.
func TestRetryChecksTheBudgetOfThePosters(t *testing.T) {
	h, queries, failing := failingModel(t)
	failedPostTurn(t, h, queries)
	failing.Store(false)
	h.SetBudgetForTest(registry.Budget{Identity: 1, Global: 1000})
	if err := h.RegistryForTest().
		RecordUsage(context.Background(), "dave", h.WorldForTest().ID, 1, 1); err != nil {
		t.Fatalf("seed usage: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/progress/retry", nil)
	rec := httptest.NewRecorder()
	h.RetryProgress(rec, withIdentity(req, "erin"))
	if rec.Code != http.StatusTooManyRequests || h.HasWorkForTest() {
		t.Errorf("retry = %d, work = %v, want 429 and nothing queued", rec.Code, h.HasWorkForTest())
	}
}

// An admin turn can win the changeset lock between a post and its turn. The
// posts are still the ones that turn answered, and a retry answers them again,
// not whatever posts happen to sit before it.
func TestRetryAnswersTheQueuedPostsAfterAnAdminTurnRanFirst(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	// An older post that an earlier turn already answered.
	postFormAs(t, h.CreatePost, "/posts", url.Values{"body": {"mocknoop old"}}, "eve")
	waitFor(t, "the first turn", func() bool {
		turns, err := queries.ListChangesets(ctx, 1)
		return err == nil && len(turns) == 1 && turns[0].Status != "running"
	})

	queued, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
		Author: "dave",
		Body:   "mockedit make it pink",
	})
	if err != nil {
		t.Fatalf("create post: %v", err)
	}
	h.HoldPost(createdPostRow(queued))

	// The admin turn takes the lock first, so it sits between the post and
	// the turn that answers it.
	req := httptest.NewRequest(http.MethodPost, "/admin/changeset", strings.NewReader(
		url.Values{"instruction": {"mocknoop admin first"}, "csrf": {"test-csrf"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Datastar-Request", "true")
	req = handlers.WithTestAdmin(req, "ada-id", "ada")
	h.SendInstruction(httptest.NewRecorder(), req)
	h.RunPending()

	runs, err := queries.ListChangesets(ctx, 10)
	if err != nil || len(runs) != 3 {
		t.Fatalf(
			"turns = %d, err = %v, want the old turn, the admin turn and the batch",
			len(runs),
			err,
		)
	}
	batch := runs[0]
	triggers, err := queries.ListTriggerPosts(ctx, batch.ID)
	if err != nil || len(triggers) != 1 || triggers[0].ID != queued.ID {
		t.Fatalf("batch triggers = %v, err = %v, want only post %d", triggers, err, queued.ID)
	}

	if err := queries.FailTurn(
		ctx,
		sqlc.FailTurnParams{ErrorText: "boom", ID: batch.ID},
	); err != nil {
		t.Fatalf("fail the batch: %v", err)
	}
	id := strconv.FormatInt(batch.ID, 10)
	if rec := postAdminAt(t, h.RetryTurn, "/admin/retry/"+id, id); rec.Code != http.StatusOK {
		t.Fatalf("retry: status = %d", rec.Code)
	}
	runs, err = queries.ListChangesets(ctx, 10)
	if err != nil || len(runs) != 4 {
		t.Fatalf("turns = %d, err = %v, want the retry added", len(runs), err)
	}
	retried, err := queries.ListTriggerPosts(ctx, runs[0].ID)
	if err != nil || len(retried) != 1 || retried[0].ID != queued.ID {
		t.Errorf("retry triggers = %v, err = %v, want only post %d", retried, err, queued.ID)
	}
}

// An errored admin turn can be run again. The retry is a new turn with the
// same instruction; the failed turn stays in history untouched.
func TestRetryRunsAnErroredAdminTurn(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	turn, err := queries.StartTurn(ctx, sqlc.StartTurnParams{
		Kind:   webmaster.TurnChangeset,
		Author: "admin",
		Body:   "mockedit please",
	})
	if err != nil {
		t.Fatalf("start turn: %v", err)
	}
	if err := queries.FailTurn(ctx, sqlc.FailTurnParams{
		ErrorText: "the model fell over",
		ID:        turn.ID,
	}); err != nil {
		t.Fatalf("fail turn: %v", err)
	}

	before, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}

	id := strconv.FormatInt(turn.ID, 10)
	rec := postAdminAt(t, h.RetryTurn, "/admin/retry/"+id, id)
	if rec.Code != http.StatusOK {
		t.Fatalf("retry: status = %d", rec.Code)
	}

	after, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site after the retry: %v", err)
	}
	if after.ID <= before.ID {
		t.Fatalf("version = %d, want it past %d", after.ID, before.ID)
	}

	runs, err := queries.ListChangesets(ctx, 10)
	if err != nil || len(runs) != 2 {
		t.Fatalf("turns = %d, err = %v, want the failed turn and its retry", len(runs), err)
	}
	if runs[0].ID == turn.ID || runs[0].Status != "changed" || runs[0].Body != "mockedit please" {
		t.Errorf("retry = %+v, want a changed turn answering the same instruction", runs[0])
	}
	if runs[1].ID != turn.ID || runs[1].Status != "error" {
		t.Errorf("the failed turn changed: %+v", runs[1])
	}

	// Only an errored turn offers the button.
	page := func(id int64) string {
		req := httptest.NewRequest(
			http.MethodGet,
			"/admin/changesets/"+strconv.FormatInt(id, 10),
			nil,
		)
		req = withAdmin(req)
		rec := httptest.NewRecorder()
		h.AdminChangeset(rec, withURLParam(req, "id", strconv.FormatInt(id, 10)))
		return rec.Body.String()
	}
	if !strings.Contains(page(turn.ID), "/admin/worlds/test/retry/"+id) {
		t.Error("the errored turn has no retry button")
	}
	if strings.Contains(page(runs[0].ID), "/admin/worlds/test/retry/") {
		t.Error("a turn that did not error offers a retry")
	}
}

// A post-triggered turn answers exactly the posts it had, not the ones that
// arrived while it ran. The page as it is now is what the retry rewrites.
func TestRetryAnswersThePostsItsTurnHad(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	first, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
		Author: "dave",
		Body:   "mockedit make it pink",
	})
	if err != nil {
		t.Fatalf("create post: %v", err)
	}
	turn, err := queries.StartTurn(ctx, sqlc.StartTurnParams{
		Kind:   webmaster.TurnChangeset,
		Author: "dave",
	})
	if err != nil {
		t.Fatalf("start turn: %v", err)
	}
	addTriggers(t, queries, turn.ID, first.ID)
	if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
		Author: "kit",
		Body:   "mockpatch later",
	}); err != nil {
		t.Fatalf("create later post: %v", err)
	}
	if err := queries.FailTurn(ctx, sqlc.FailTurnParams{
		ErrorText: "the model fell over",
		ID:        turn.ID,
	}); err != nil {
		t.Fatalf("fail turn: %v", err)
	}

	before, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	id := strconv.FormatInt(turn.ID, 10)
	rec := postAdminAt(t, h.RetryTurn, "/admin/retry/"+id, id)
	if rec.Code != http.StatusOK {
		t.Fatalf("retry: status = %d", rec.Code)
	}
	after, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site after the retry: %v", err)
	}
	if after.ID <= before.ID {
		t.Fatalf("version = %d, want it past %d", after.ID, before.ID)
	}

	runs, err := queries.ListChangesets(ctx, 10)
	if err != nil || len(runs) != 2 {
		t.Fatalf("turns = %d, err = %v", len(runs), err)
	}
	var messages []webmaster.Message
	if err := json.Unmarshal([]byte(runs[0].Messages), &messages); err != nil {
		t.Fatalf("decode the retry's conversation: %v", err)
	}
	trigger := pages.NewTurnRow(runs[0], messages).Trigger
	if !strings.Contains(trigger, "mockedit make it pink") {
		t.Errorf("trigger = %q, want the post the turn had", trigger)
	}
	if strings.Contains(trigger, "mockpatch later") {
		t.Errorf("trigger = %q, answered a post that arrived later", trigger)
	}
}

// A retry that fails can be retried again. It has no posts of its own, so the
// handler walks back to the turn it copied instead of answering nothing.
func TestRetryOfARetryAnswersTheSamePosts(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	post, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
		Author: "dave",
		Body:   "mockedit make it pink",
	})
	if err != nil {
		t.Fatalf("create post: %v", err)
	}
	turn, err := queries.StartTurn(ctx, sqlc.StartTurnParams{
		Kind:   webmaster.TurnChangeset,
		Author: "dave",
	})
	if err != nil {
		t.Fatalf("start turn: %v", err)
	}
	addTriggers(t, queries, turn.ID, post.ID)
	if err := queries.FailTurn(
		ctx,
		sqlc.FailTurnParams{ErrorText: "boom", ID: turn.ID},
	); err != nil {
		t.Fatalf("fail turn: %v", err)
	}

	firstID := strconv.FormatInt(turn.ID, 10)
	if rec := postAdminAt(
		t,
		h.RetryTurn,
		"/admin/retry/"+firstID,
		firstID,
	); rec.Code != http.StatusOK {
		t.Fatalf("first retry: status = %d", rec.Code)
	}
	runs, err := queries.ListChangesets(ctx, 10)
	if err != nil || len(runs) != 2 {
		t.Fatalf("turns = %d, err = %v", len(runs), err)
	}
	retry := runs[0]
	if retry.Status != "changed" {
		t.Fatalf("first retry status = %q, want changed", retry.Status)
	}

	// Fail the retry itself, then retry it again.
	if err := queries.FailTurn(ctx, sqlc.FailTurnParams{
		ErrorText: "the retry fell over too",
		ID:        retry.ID,
	}); err != nil {
		t.Fatalf("fail the retry: %v", err)
	}
	id := strconv.FormatInt(retry.ID, 10)
	if rec := postAdminAt(t, h.RetryTurn, "/admin/retry/"+id, id); rec.Code != http.StatusOK {
		t.Fatalf("second retry: status = %d", rec.Code)
	}

	runs, err = queries.ListChangesets(ctx, 10)
	if err != nil || len(runs) != 3 {
		t.Fatalf("turns = %d, err = %v, want the failed retry and its retry", len(runs), err)
	}
	if runs[0].Status != "changed" {
		t.Fatalf("second retry status = %q, want changed", runs[0].Status)
	}
	var messages []webmaster.Message
	if err := json.Unmarshal([]byte(runs[0].Messages), &messages); err != nil {
		t.Fatalf("decode the second retry: %v", err)
	}
	trigger := pages.NewTurnRow(runs[0], messages).Trigger
	if !strings.Contains(trigger, post.Body) {
		t.Errorf("trigger = %q, want the post the first turn had", trigger)
	}
}
