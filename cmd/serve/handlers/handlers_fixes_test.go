package handlers_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

func storedMessages(t *testing.T, queries *sqlc.Queries, turnID int64) []webmaster.Message {
	t.Helper()
	row, err := queries.GetChangeset(context.Background(), turnID)
	if err != nil {
		t.Fatalf("read turn %d: %v", turnID, err)
	}
	var messages []webmaster.Message
	if err := json.Unmarshal([]byte(row.Messages), &messages); err != nil {
		t.Fatalf("decode turn %d messages: %v", turnID, err)
	}
	return messages
}

// A running turn saves its prompt at once, then checkpoints finished rounds
// in bounded steps rather than rewriting the whole transcript every round.
func TestRunningTurnCheckpointsItsConversationInBoundedSteps(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	turn, err := queries.StartTurn(ctx, sqlc.StartTurnParams{
		Kind:   webmaster.TurnChangeset,
		Author: "dave",
	})
	if err != nil {
		t.Fatalf("start turn: %v", err)
	}
	h.BeginRunForTest("post", []string{"dave"})
	h.SetRunningTurnForTest(turn.ID)
	t.Cleanup(h.EndRunForTest)

	h.AddRunMessageForTest(webmaster.Message{Role: "system", Content: "rules"})
	h.AddRunMessageForTest(webmaster.Message{Role: "user", Content: "prompt"})
	if got := len(storedMessages(t, queries, turn.ID)); got != 2 {
		t.Fatalf("saved %d messages after the prompt, want 2", got)
	}

	for i := 1; i <= 4; i++ {
		h.AddRunMessageForTest(webmaster.Message{Role: "assistant"})
		if got := len(storedMessages(t, queries, turn.ID)); got != 2 {
			t.Fatalf(
				"saved %d messages after %d rounds, want the bounded checkpoint to wait",
				got,
				i,
			)
		}
	}
	h.AddRunMessageForTest(webmaster.Message{Role: "assistant"})
	if got := len(storedMessages(t, queries, turn.ID)); got != 7 {
		t.Fatalf("saved %d messages after the fifth round, want 7", got)
	}
	h.AddRunMessageForTest(webmaster.Message{Role: "assistant"})
	if got := len(storedMessages(t, queries, turn.ID)); got != 7 {
		t.Fatalf("saved %d messages after an extra round, want the checkpoint still at 7", got)
	}
}

// A stop accepted while the turn waits for a model slot fails uncommitted and
// keeps the stopped label instead of falling through to the unfinished path.
func TestStopTurnWhileWaitingForModelSlotIsLabeledStopped(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	before, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	sem := make(chan struct{}, 1)
	sem <- struct{}{}
	h.SetModelSemForTest(sem)

	postForm(t, h.CreatePost, "/posts", url.Values{"body": {"mockedit stop me"}})
	var id int64
	waitFor(t, "the turn to wait for a model slot", func() bool {
		turns, err := queries.ListChangesets(ctx, 1)
		if err != nil || len(turns) != 1 || turns[0].Status != "running" {
			return false
		}
		id = turns[0].ID
		return h.RunningTurnIDForTest() == id
	})

	sid := strconv.FormatInt(id, 10)
	rec := postAdminAt(t, h.StopTurn, "/admin/stop/"+sid, sid)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "stop sent") {
		t.Fatalf("stop: status %d, body missing stop sent", rec.Code)
	}
	waitFor(t, "the stopped turn to be stored", func() bool {
		turns, err := queries.ListChangesets(ctx, 1)
		return err == nil && len(turns) == 1 && turns[0].Status == "error"
	})
	turns, err := queries.ListChangesets(ctx, 1)
	if err != nil || len(turns) != 1 {
		t.Fatalf("list turns: %v %+v", err, turns)
	}
	if turns[0].ErrorText != "stopped by admin" {
		t.Errorf("error text = %q, want stopped by admin", turns[0].ErrorText)
	}
	after, err := queries.CurrentSite(ctx)
	if err != nil || after.ID != before.ID {
		t.Errorf("version %d (err %v), want unchanged at %d", after.ID, err, before.ID)
	}
}

// A stop accepted while the turn loads its room is still labeled stopped, not
// a retryable failure.
func TestStopTurnDuringRoomLoadIsLabeledStopped(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	reserved := make(chan int64, 1)
	release := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	restore := handlers.SetBeforeRoomLoadForTest(func(turnID int64) {
		reserved <- turnID
		<-release
	})
	t.Cleanup(restore)

	postForm(t, h.CreatePost, "/posts", url.Values{"body": {"mockedit stop me"}})
	var id int64
	select {
	case id = <-reserved:
	case <-time.After(5 * time.Second):
		t.Fatal("the turn never reached room loading")
	}
	sid := strconv.FormatInt(id, 10)
	rec := postAdminAt(t, h.StopTurn, "/admin/stop/"+sid, sid)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "stop sent") {
		t.Fatalf("stop: status %d, body missing stop sent", rec.Code)
	}
	once.Do(func() { close(release) })
	waitFor(t, "the stopped turn to be stored", func() bool {
		turns, err := queries.ListChangesets(ctx, 1)
		return err == nil && len(turns) == 1 && turns[0].Status == "error"
	})
	turns, err := queries.ListChangesets(ctx, 1)
	if err != nil || len(turns) != 1 {
		t.Fatalf("list turns: %v %+v", err, turns)
	}
	if turns[0].ErrorText != "stopped by admin" {
		t.Errorf("error text = %q, want stopped by admin", turns[0].ErrorText)
	}
}

// Reset cancels a summary already in flight after the turn deadline fired,
// instead of waiting out its model call under the changeset lock.
func TestResetCancelsASummaryAfterTurnDeadline(t *testing.T) {
	started := make(chan struct{})
	var startOnce sync.Once
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	h, queries := setupWithSummarizer(t, handlers.Config{
		CompactAfterTokens: 10_000_000,
		CompactAfterTurns:  5,
	}, func(w http.ResponseWriter, r *http.Request) {
		startOnce.Do(func() { close(started) })
		select {
		case <-r.Context().Done():
		case <-release:
		}
		http.Error(w, "stopped", http.StatusRequestTimeout)
	})
	ctx := context.Background()
	for i := 1; i <= 6; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave", Body: fmt.Sprintf("post %d", i),
		}); err != nil {
			t.Fatalf("create post: %v", err)
		}
	}
	restore := handlers.SetChangesetTimeoutForTest(time.Millisecond)
	t.Cleanup(restore)

	turnDone := make(chan struct{})
	go func() {
		defer close(turnDone)
		postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
			"instruction": {"make it pink"},
		})
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the summary never started")
	}
	resetDone := make(chan struct{})
	go func() {
		defer close(resetDone)
		postAdmin(t, h.ResetWorld, "/admin/reset", url.Values{})
	}()
	select {
	case <-resetDone:
	case <-time.After(3 * time.Second):
		t.Fatal("reset waited for the summary after the turn deadline")
	}
	select {
	case <-turnDone:
	case <-time.After(3 * time.Second):
		t.Fatal("the admin turn did not finish after the summary was canceled")
	}
	if site, err := queries.CurrentSite(ctx); err != nil || site.ID != 1 {
		t.Errorf("site after reset = %+v, err %v; want the seed", site, err)
	}
}

// Reset cancels a summary already in flight instead of waiting out its
// model call under the changeset lock.
func TestResetCancelsASummaryInProgress(t *testing.T) {
	started := make(chan struct{})
	var startOnce sync.Once
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	h, queries := setupWithSummarizer(t, handlers.Config{
		CompactAfterTokens: 10_000_000,
		CompactAfterTurns:  5,
	}, func(w http.ResponseWriter, r *http.Request) {
		startOnce.Do(func() { close(started) })
		select {
		case <-r.Context().Done():
		case <-release:
		}
		http.Error(w, "stopped", http.StatusRequestTimeout)
	})
	ctx := context.Background()
	for i := 1; i <= 6; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave", Body: fmt.Sprintf("post %d", i),
		}); err != nil {
			t.Fatalf("create post: %v", err)
		}
	}

	turnDone := make(chan struct{})
	go func() {
		defer close(turnDone)
		postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
			"instruction": {"make it pink"},
		})
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the summary never started")
	}
	resetDone := make(chan struct{})
	go func() {
		defer close(resetDone)
		postAdmin(t, h.ResetWorld, "/admin/reset", url.Values{})
	}()
	select {
	case <-resetDone:
	case <-time.After(3 * time.Second):
		t.Fatal("reset waited for the summary in progress")
	}
	select {
	case <-turnDone:
	case <-time.After(3 * time.Second):
		t.Fatal("the admin turn did not finish after the summary was canceled")
	}
	if site, err := queries.CurrentSite(ctx); err != nil || site.ID != 1 {
		t.Errorf("site after reset = %+v, err %v; want the seed", site, err)
	}
	if summary, err := queries.GetLatestSummary(ctx); err == nil {
		t.Errorf("a canceled summary was stored: %+v", summary)
	}
}

// World shutdown cancels a summary in flight so the worker exits promptly.
func TestShutdownCancelsASummaryInProgress(t *testing.T) {
	started := make(chan struct{})
	var startOnce sync.Once
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	h, queries := setupWithSummarizer(t, handlers.Config{
		CompactAfterTokens: 10_000_000,
		CompactAfterTurns:  5,
	}, func(w http.ResponseWriter, r *http.Request) {
		startOnce.Do(func() { close(started) })
		select {
		case <-r.Context().Done():
		case <-release:
		}
		http.Error(w, "stopped", http.StatusRequestTimeout)
	})
	ctx := context.Background()
	for i := 1; i <= 6; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave", Body: fmt.Sprintf("post %d", i),
		}); err != nil {
			t.Fatalf("create post: %v", err)
		}
	}
	postForm(t, h.CreatePost, "/posts", url.Values{"body": {"make it pink"}})
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the summary never started")
	}
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		h.Close()
	}()
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("Close waited for the summary in progress")
	}
}

// Compaction yields between chunks when interactive work is queued behind the
// changeset lock.
func TestCompactionStopsBetweenChunksWhenWorkIsWaiting(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	h, queries := setupWithSummarizer(t, handlers.Config{
		CompactAfterTokens: 10_000_000,
		CompactAfterTurns:  4,
	}, func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		writeSummaryReply(w, fmt.Sprintf("memory %d", n), "stop")
	})
	ctx := context.Background()
	for i := 1; i <= 1005; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave", Body: fmt.Sprintf("p%d", i),
		}); err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
	}
	queued, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
		Author: "kit", Body: "waiting",
	})
	if err != nil {
		t.Fatalf("create queued post: %v", err)
	}
	h.HoldPost(createdPostRow(queued))

	rec := postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"make it pink"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin changeset status = %d", rec.Code)
	}
	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 1 {
		t.Errorf("summary calls = %d, want compaction to yield after one chunk", gotCalls)
	}
	summary, err := queries.GetLatestSummary(ctx)
	if err != nil {
		t.Fatalf("no summary: %v", err)
	}
	if summary.ThroughTurnID != 1000 {
		t.Errorf("summary covers through %d, want the first chunk through 1000",
			summary.ThroughTurnID)
	}
}

// A reply renders as Naps even if a registry identity happens to share the
// persona name; reply rows never need identity resolution.
func TestReplyAuthorIsThePersonaNotARegistryIdentity(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()
	if _, err := h.RegistryForTest().DB().ExecContext(ctx,
		`INSERT OR IGNORE INTO identities (id, display_name) VALUES (?, ?)`,
		"Naps", "NOTNAPS"); err != nil {
		t.Fatalf("seed identity: %v", err)
	}
	if _, err := queries.CreateReply(ctx, "hello from the room"); err != nil {
		t.Fatalf("create reply: %v", err)
	}
	page := indexBody(t, h)
	if strings.Contains(page, "NOTNAPS") {
		t.Errorf("a reply resolved its author through the registry: %s", page)
	}
	if !strings.Contains(page, `<span class="post-author">Naps</span>`) {
		t.Error("the reply is not signed Naps")
	}
}

// A budget read error refuses a player retry the same way a normal post is
// refused, instead of queueing an unbudgeted turn.
func TestRetryHandlesABudgetReadError(t *testing.T) {
	h, queries, failing := failingModel(t)
	failedPostTurn(t, h, queries)
	failing.Store(false)
	ctx := context.Background()
	if _, err := h.RegistryForTest().DB().ExecContext(ctx,
		`ALTER TABLE usage RENAME TO usage_gone`); err != nil {
		t.Fatalf("break usage table: %v", err)
	}
	rec := retry(t, h)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("retry status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	if h.HasWorkForTest() {
		t.Error("the failed budget check still queued work")
	}
	if turns, _ := queries.ListChangesets(ctx, 5); len(turns) != 1 {
		t.Errorf("turns = %d, want only the failed turn", len(turns))
	}
}
