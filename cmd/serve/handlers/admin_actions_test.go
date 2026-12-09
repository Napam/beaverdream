package handlers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

// holdModel lets the first free calls through, then answers nothing until
// release closes or the client goes away.
func holdModel(
	calls *atomic.Int32,
	release chan struct{},
	free int32,
) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) <= free {
				next.ServeHTTP(w, r)
				return
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Stop turn cancels the running turn. It ends as an error labeled "stopped by
// admin", the page stays as it was, and the world takes the next turn.
func TestStopTurnEndsTheRunningTurn(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	var once sync.Once
	h, queries := setupWithModel(
		t,
		handlers.Config{},
		holdModel(&calls, release, 1),
	)
	// After the server's cleanup, so a fatal cannot leave a held call
	// blocking the close.
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	ctx := context.Background()
	before, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}

	// One turn runs to the end, so its id is a real turn that is not running.
	postForm(t, h.CreatePost, "/posts", url.Values{"body": {"mockedit make it red"}})
	var finished int64
	waitFor(t, "the first turn to finish", func() bool {
		turns, err := queries.ListChangesets(ctx, 1)
		if err != nil || len(turns) != 1 || turns[0].Status == "running" {
			return false
		}
		finished = turns[0].ID
		return true
	})
	before, err = queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}

	// Another author, because one author's rewrites are rate limited.
	postFormAs(t, h.CreatePost, "/posts", url.Values{"body": {"mockedit make it blue"}}, "erin")
	var id int64
	waitFor(t, "the second turn to be running", func() bool {
		turns, err := queries.ListChangesets(ctx, 1)
		if err != nil || len(turns) != 1 || turns[0].Status != "running" || calls.Load() < 2 {
			return false
		}
		id = turns[0].ID
		return true
	})

	// A stop that names the finished turn is refused and cancels nothing.
	old := strconv.FormatInt(finished, 10)
	rec := postAdminAt(t, h.StopTurn, "/admin/stop/"+old, old)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "not running") {
		t.Fatalf("stale stop: status %d, body missing \"not running\"", rec.Code)
	}
	turns, err := queries.ListChangesets(ctx, 1)
	if err != nil || turns[0].Status != "running" {
		t.Fatalf("a stop with a stale id ended the turn: %+v, %v", turns, err)
	}

	sid := strconv.FormatInt(id, 10)
	if rec := postAdminAt(t, h.StopTurn, "/admin/stop/"+sid, sid); rec.Code != http.StatusOK {
		t.Fatalf("stop: status = %d", rec.Code)
	}
	waitFor(t, "the stopped turn to be stored", func() bool {
		turns, err := queries.ListChangesets(ctx, 1)
		return err == nil && len(turns) == 1 && turns[0].Status != "running"
	})
	turns, err = queries.ListChangesets(ctx, 1)
	if err != nil {
		t.Fatalf("list turns: %v", err)
	}
	if turns[0].Status != "error" || turns[0].ErrorText != "stopped by admin" {
		t.Errorf("status %q, error %q, want an error labeled stopped by admin",
			turns[0].Status, turns[0].ErrorText)
	}
	after, err := queries.CurrentSite(ctx)
	if err != nil || after.ID != before.ID {
		t.Errorf("version %d, err %v, want the page left at %d", after.ID, err, before.ID)
	}
}

func TestSendInstructionDoesNotCreatePost(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	rec := postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"make it pink"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	posts, err := queries.ListPosts(ctx)
	if err != nil {
		t.Fatalf("list posts: %v", err)
	}
	if len(posts) != 0 {
		t.Fatalf("admin instruction changed the posts: %d", len(posts))
	}

	current, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if !strings.Contains(current.Css, "ff6fae") {
		t.Errorf("site was not restyled: %q", current.Css)
	}
}

// The panel names which admin sent an instruction. The turn row carries the
// name; the stored posts and the room log do not.
func TestSendInstructionRecordsTheAdminWhoSentIt(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	req := httptest.NewRequest(http.MethodPost, "/admin/changeset", strings.NewReader(
		url.Values{"instruction": {"make it pink"}, "csrf": {"test-csrf"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Datastar-Request", "true")
	req = handlers.WithTestAdmin(req, "ada-id", "ada")
	rec := httptest.NewRecorder()
	h.SendInstruction(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	runs, err := queries.ListChangesets(ctx, 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %d, err = %v", len(runs), err)
	}
	if runs[0].Author != "admin (ada)" {
		t.Errorf("turn author = %q, want %q", runs[0].Author, "admin (ada)")
	}
}

// An instruction stored as a post still names the admin on the turn row.
func TestSendInstructionAlsoPostNamesTheAdmin(t *testing.T) {
	h, queries := setup(t)

	req := httptest.NewRequest(http.MethodPost, "/admin/changeset", strings.NewReader(
		url.Values{
			"instruction": {"make it pink"},
			"also_post":   {"1"},
			"csrf":        {"test-csrf"},
		}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Datastar-Request", "true")
	req = handlers.WithTestAdmin(req, "ada-id", "ada")
	h.SendInstruction(httptest.NewRecorder(), req)

	runs, err := queries.ListChangesets(context.Background(), 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %d, err = %v", len(runs), err)
	}
	if runs[0].Author != "admin (ada)" {
		t.Errorf("turn author = %q, want %q", runs[0].Author, "admin (ada)")
	}
}

func TestUndoLastRestoresThePreviousVersion(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	seed, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}

	rec := postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"make it pink"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("runChangeset status = %d", rec.Code)
	}
	changed, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if changed.ID <= seed.ID {
		t.Fatalf("changeset did not create a version: %d", changed.ID)
	}

	undo := postAdmin(t, h.UndoLast, "/admin/undo", url.Values{})
	if undo.Code != http.StatusOK {
		t.Fatalf("undo status = %d", undo.Code)
	}
	restored, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if restored.ID <= changed.ID {
		t.Fatalf("undo did not append a version: %d", restored.ID)
	}
	if restored.Css != seed.Css || restored.Html != seed.Html {
		t.Errorf("undo did not restore the previous version: %+v", restored)
	}
}

func TestHealSiteReturnsToTheSeed(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	seed, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	rec := postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"make it pink"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("runChangeset status = %d", rec.Code)
	}
	changed, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if changed.Css == seed.Css {
		t.Fatal("the changeset did not change the site")
	}

	if err := queries.UpsertSharedState(ctx, sqlc.UpsertSharedStateParams{
		Key:   "votes",
		Value: "7",
	}); err != nil {
		t.Fatalf("upsert state: %v", err)
	}

	heal := postAdmin(t, h.HealSite, "/admin/heal", url.Values{})
	if heal.Code != http.StatusOK {
		t.Fatalf("heal status = %d", heal.Code)
	}
	healed, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if healed.ID <= changed.ID {
		t.Fatalf("heal did not append a version: %d", healed.ID)
	}
	if healed.Css != seed.Css || healed.Html != seed.Html {
		t.Errorf("heal did not restore the seed: %+v", healed)
	}
	posts, err := queries.ListPosts(ctx)
	if err != nil {
		t.Fatalf("list posts: %v", err)
	}
	if len(posts) != 0 {
		t.Errorf("heal changed the posts: %d", len(posts))
	}
	state, err := queries.ListSharedState(ctx)
	if err != nil {
		t.Fatalf("list state: %v", err)
	}
	if len(state) != 0 {
		t.Errorf("heal kept stale shared state: %+v", state)
	}

	again := postAdmin(t, h.HealSite, "/admin/heal", url.Values{})
	if again.Code != http.StatusOK {
		t.Fatalf("second heal status = %d", again.Code)
	}
	after, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if after.ID != healed.ID {
		t.Errorf("healing a plain page appended version %d", after.ID)
	}
}

func TestUndoLastAtTheSeedDoesNothing(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	before, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	rec := postAdmin(t, h.UndoLast, "/admin/undo", url.Values{})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	after, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if after.ID != before.ID {
		t.Errorf("undo at the seed created version %d", after.ID)
	}
}

func TestHealRecordsATurn(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"make it pink"},
	})
	rec := postAdmin(t, h.HealSite, "/admin/heal", url.Values{})
	if rec.Code != http.StatusOK {
		t.Fatalf("heal status = %d", rec.Code)
	}

	rows, err := queries.ListRoomLog(ctx, sqlc.ListRoomLogParams{
		ID:    0,
		ID_2:  1 << 60,
		Limit: 100,
	})
	if err != nil {
		t.Fatalf("list room log: %v", err)
	}
	found := false
	for _, row := range rows {
		if row.Kind == webmaster.TurnHeal {
			found = true
			if row.Body == "" {
				t.Error("heal turn has no explanation for the webmaster")
			}
		}
	}
	if !found {
		t.Fatalf("heal left no turn: %+v", rows)
	}
}
