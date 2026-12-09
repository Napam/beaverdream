package handlers_test

import (
	"context"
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

// The busy patch of the live stream carries the cross when the page opens on a
// failed turn, and swaps it for the spinner while the retry runs.
func TestLiveStreamPatchesTheCrossAndTheSpinner(t *testing.T) {
	h, queries, failing := failingModel(t)
	failedPostTurn(t, h, queries)
	live := openLive(t, h, cursor{Version: currentVersion(t, queries)})
	live.next(t, []string{`id="bd-progress-btn"`, "the last update failed"})

	failing.Store(false)
	retry(t, h)
	live.next(t, []string{`id="bd-progress-btn"`, "what the webmaster is doing"})
	live.next(t, []string{`id="bd-progress-btn"`, "what the webmaster did"}, "failed")
	for _, event := range live.seen {
		if strings.Contains(event.data, "SECRETMODELERROR") {
			t.Errorf("the live stream carried error text: %+v", event)
		}
	}
}

// An open idle panel after a failed post turn offers Retry and keeps the error
// in the failed turn's row; the page's live stream never carries it.
func TestProgressPanelOffersRetryAfterAFailedTurn(t *testing.T) {
	h, queries, _ := failingModel(t)
	failedPostTurn(t, h, queries)
	event := openProgress(
		t,
		h,
		true,
	).next(t, []string{`data-phase="idle"`, `id="bd-progress-retry"`})
	if !strings.Contains(event.data, "500 Internal Server Error") {
		t.Errorf("the failed turn's row is missing its error: %s", event.data)
	}
}

// A failed admin instruction shows the failure but no Retry, and a player
// cannot retry it through the route.
func TestAdminInstructionFailureOffersPlayersNoRetry(t *testing.T) {
	h, queries, _ := failingModel(t)
	postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{"instruction": {"ADMINSECRET"}})
	waitFor(t, "the admin turn to fail", func() bool {
		turns, err := queries.ListChangesets(context.Background(), 5)
		return err == nil && len(turns) == 1 && turns[0].Status == "error"
	})
	event := openProgress(t, h, true).next(t, []string{`data-phase="idle"`, "did not go through"})
	if strings.Contains(event.data, `id="bd-progress-retry"`) ||
		strings.Contains(event.data, "ADMINSECRET") {
		t.Errorf("an admin failure offered a retry or leaked its text: %s", event.data)
	}
	if !strings.Contains(indexBody(t, h), "bd-pg-cross") {
		t.Error("the shell does not show the cross after a failed admin turn")
	}
	if rec := retry(t, h); rec.Code != http.StatusForbidden {
		t.Errorf("a player retry of an admin turn = %d, want 403", rec.Code)
	}
	if h.HasWorkForTest() {
		t.Error("the refused retry queued work")
	}
}

// A provider error that carries a credential assignment reaches the popup
// without the value.
func TestProgressPanelRedactsCredentialAssignmentsInErrors(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	turn, err := queries.StartTurn(ctx, sqlc.StartTurnParams{Kind: "changeset", Author: "dave"})
	if err != nil {
		t.Fatalf("start turn: %v", err)
	}
	if err := queries.FailTurn(ctx, sqlc.FailTurnParams{
		ErrorText: `bad request api_key=abcdefghijklmnop token: qrstuvwxyz123456 password=hunter2hunter2`,
		ID:        turn.ID,
	}); err != nil {
		t.Fatalf("fail turn: %v", err)
	}
	event := openProgress(t, h, true).next(t, []string{`data-phase="idle"`, "bad request"})
	for _, leaked := range []string{"abcdefghijklmnop", "qrstuvwxyz123456", "hunter2hunter2"} {
		if strings.Contains(event.data, leaked) {
			t.Errorf("the panel carried %q: %s", leaked, event.data)
		}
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

// A turn an admin stopped is not a failure: no cross, no Retry.
func TestAStoppedTurnShowsNoCrossAndNoRetry(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	turn, err := queries.StartTurn(ctx, sqlc.StartTurnParams{Kind: "changeset", Author: "dave"})
	if err != nil {
		t.Fatalf("start turn: %v", err)
	}
	if err := queries.FailTurn(
		ctx,
		sqlc.FailTurnParams{ErrorText: "stopped by admin", ID: turn.ID},
	); err != nil {
		t.Fatalf("fail turn: %v", err)
	}
	if strings.Contains(indexBody(t, h), "bd-pg-cross") {
		t.Error("a stopped turn shows the cross")
	}
	event := openProgress(t, h, true).next(t, []string{`data-phase="idle"`, "stopped"})
	if strings.Contains(event.data, "did not go through") ||
		strings.Contains(event.data, `id="bd-progress-retry"`) {
		t.Errorf("a stopped turn offered a retry: %s", event.data)
	}
	if rec := retry(t, h); rec.Code != http.StatusConflict {
		t.Errorf("retry of a stopped turn = %d, want 409", rec.Code)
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
