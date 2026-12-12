//nolint:bodyclose // bodies are closed by body() or intentionally streamed.
package handlers_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/webmaster"
)

func TestResetKeepsTheRegistryAndOtherWorlds(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	_, code, _ := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	id, _, token := in.redeem(t, code, "player")
	b := in.newBrowser(t)
	b.login(in, "player", "correct horse battery")
	heroesURL, _ := b.play(in, "heroes")
	if resp := b.postWorld(
		heroesURL,
		url.Values{"body": {"mocknoop heroes"}},
	); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("post heroes: status = %d", resp.StatusCode)
	} else {
		_ = resp.Body.Close()
	}
	waitFor(
		t,
		"the heroes turn",
		func() bool { return countWorldRows(t, in, in.heroesID, "changesets") > 0 },
	)
	// The charge is a registry write after the world commit, so wait for it
	// before snapshotting the total the reset must preserve.
	waitFor(t, "the turn's usage", func() bool {
		used, _, err := in.reg.UsageOn(context.Background(), id.ID, time.Now().UTC())
		return err == nil && used > 0
	})
	usedBefore, _, err := in.reg.UsageOn(context.Background(), id.ID, time.Now().UTC())
	if err != nil {
		t.Fatalf("usage: %v", err)
	}

	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	csrf := admin.csrf(in, "/")
	resp := admin.post(in.appURLFor("/admin/worlds/heroes/reset"), url.Values{"csrf": {csrf}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reset: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	_ = resp.Body.Close()

	if _, _, err := in.reg.Authenticate(
		context.Background(),
		token,
		registry.ScopeApp,
	); err != nil {
		t.Errorf("app session died with the reset: %v", err)
	}
	if _, err := in.reg.GetIdentity(context.Background(), id.ID); err != nil {
		t.Errorf("identity died with the reset: %v", err)
	}
	if _, err := in.reg.GetWorld(context.Background(), in.atlasID); err != nil {
		t.Errorf("other world died with the reset: %v", err)
	}
	if used, _, _ := in.reg.UsageOn(
		context.Background(),
		id.ID,
		time.Now().UTC(),
	); used != usedBefore {
		t.Errorf("usage = %d after reset, was %d", used, usedBefore)
	}

	// The old play session still opens the other world and can post there.
	atlasURL := in.playURLFor("/worlds/atlas/")
	page := b.get(atlasURL)
	if page.StatusCode != http.StatusOK || !strings.Contains(body(t, page), "data-version=") {
		t.Fatal("the old play session no longer opens another world")
	}
	resp = b.postWorld(in.playURLFor("/worlds/atlas"), url.Values{"body": {"after reset"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("post to atlas: status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
}

func TestResetClearsSharedState(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	seed, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if _, err := queries.CreateSiteVersion(ctx, sqlc.CreateSiteVersionParams{
		Css:         seed.Css,
		Html:        seed.Html,
		StateSchema: `{"votes":{"op":"counter"}}`,
		Reason:      "state test",
	}); err != nil {
		t.Fatalf("create version: %v", err)
	}
	if rec := stateForm(t, h.SetState, "votes", url.Values{}, "dave"); rec.Code != http.StatusOK {
		t.Fatalf("vote status = %d", rec.Code)
	}

	reset := postAdmin(t, h.ResetWorld, "/admin/reset", url.Values{})
	if reset.Code != http.StatusOK {
		t.Fatalf("reset status = %d", reset.Code)
	}
	rows, err := queries.ListSharedState(ctx)
	if err != nil {
		t.Fatalf("list state: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("state survived the reset: %+v", rows)
	}
}

func TestResetWorldClearsPostsAndHistory(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	rec := postForm(t, h.CreatePost, "/posts", url.Values{
		"author": {"dave"},
		"body":   {"make it matrix"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("post status = %d, want 303", rec.Code)
	}
	waitFor(t, "the rewrite", func() bool {
		site, err := queries.CurrentSite(ctx)
		return err == nil && site.ID > 1
	})

	reset := postAdmin(t, h.ResetWorld, "/admin/reset", url.Values{})
	if reset.Code != http.StatusOK {
		t.Fatalf("reset status = %d, want 200", reset.Code)
	}

	posts, err := queries.ListPosts(ctx)
	if err != nil {
		t.Fatalf("list posts: %v", err)
	}
	if len(posts) != 0 {
		t.Fatalf("posts after reset = %d, want an empty page", len(posts))
	}

	site, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if site.ID != 1 {
		t.Errorf("current version = %d, want the seed at 1", site.ID)
	}
	if site.TurnID.Valid {
		t.Errorf("current version belongs to turn %d, want the seed", site.TurnID.Int64)
	}

	runs, err := queries.ListChangesets(ctx, 10)
	if err != nil {
		t.Fatalf("list runs: %v", err)
	}
	if len(runs) != 0 {
		t.Errorf("changeset history survived the reset: %d", len(runs))
	}

	next, err := queries.CreateSiteVersion(ctx, sqlc.CreateSiteVersionParams{
		Html:   webmaster.PostsPlaceholder,
		Reason: "after reset",
	})
	if err != nil {
		t.Fatalf("create version: %v", err)
	}
	if next.ID != 2 {
		t.Errorf("next version id = %d, want 2", next.ID)
	}

	fresh, err := queries.CreatePost(ctx, sqlc.CreatePostParams{Body: "fresh"})
	if err != nil {
		t.Fatalf("create post: %v", err)
	}
	if fresh.ID != 1 {
		t.Errorf("next post id = %d, want 1", fresh.ID)
	}
}

func TestResetWorldRequiresToken(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
		Author: "dave",
		Body:   "keep me",
	}); err != nil {
		t.Fatalf("create post: %v", err)
	}

	rec := postForm(t, h.ResetWorld, "/admin/reset", url.Values{})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}

	posts, err := queries.ListPosts(ctx)
	if err != nil {
		t.Fatalf("list posts: %v", err)
	}
	if len(posts) != 1 {
		t.Fatalf("unauthenticated reset changed the page: %d posts", len(posts))
	}
}

func TestResetClearsCompactedMemory(t *testing.T) {
	h, queries := setupCompaction(t)
	ctx := context.Background()

	for i := 1; i <= compactionTurns+5; i++ {
		if _, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
			Author: "dave",
			Body:   "message " + strconv.Itoa(i),
		}); err != nil {
			t.Fatalf("create post %d: %v", i, err)
		}
	}
	postAdmin(t, h.SendInstruction, "/admin/changeset", url.Values{
		"instruction": {"make it pink"},
	})
	if _, err := queries.GetLatestSummary(ctx); err != nil {
		t.Fatalf("no summary before reset: %v", err)
	}

	reset := postAdmin(t, h.ResetWorld, "/admin/reset", url.Values{})
	if reset.Code != http.StatusOK {
		t.Fatalf("reset status = %d", reset.Code)
	}
	if summary, err := queries.GetLatestSummary(ctx); err == nil {
		t.Errorf("summary survived the reset: %+v", summary)
	}
}

// A reset between storing a post and running it deletes the post and rewinds
// the ids. The worker must not answer the deleted post, even when a new post
// has taken its id.
func TestResetDropsAQueuedPostThatReusedItsID(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	stale, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
		Author: "dave",
		Body:   "make it pink",
	})
	if err != nil {
		t.Fatalf("create post: %v", err)
	}

	reset := postAdmin(t, h.ResetWorld, "/admin/reset", url.Values{})
	if reset.Code != http.StatusOK {
		t.Fatalf("reset status = %d", reset.Code)
	}

	fresh, err := queries.CreatePost(ctx, sqlc.CreatePostParams{
		Author: "dave",
		Body:   "a different post",
	})
	if err != nil {
		t.Fatalf("create fresh post: %v", err)
	}
	if fresh.ID != stale.ID {
		t.Fatalf("fresh post id = %d, want the reused id %d", fresh.ID, stale.ID)
	}

	h.QueuePost(sqlc.Post(stale))
	h.RunPending()

	turns, err := queries.ListChangesets(ctx, 10)
	if err != nil {
		t.Fatalf("list turns: %v", err)
	}
	if len(turns) != 0 {
		t.Errorf("the worker answered a deleted post: %+v", turns)
	}
}

// A reset must not wait behind a model call. It cancels the turn in flight and
// wipes the page, so the admin request answers now instead of minutes later.
func TestResetCancelsTheRunningTurn(t *testing.T) {
	var hold atomic.Bool
	hold.Store(true)
	inFlight := make(chan struct{})
	h, queries := setupWithModel(t, handlers.Config{},
		func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// The server only notices a dropped client once the body is
				// read, so read it (and put it back) before blocking.
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(body))
				if !hold.Load() {
					next.ServeHTTP(w, r)
					return
				}
				select {
				case <-inFlight:
				default:
					close(inFlight)
				}
				<-r.Context().Done()
			})
		})

	postForm(t, h.CreatePost, "/posts", url.Values{"body": {"hold that turn"}})
	select {
	case <-inFlight:
	case <-time.After(5 * time.Second):
		t.Fatal("the model call never started")
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		postAdmin(t, h.ResetWorld, "/admin/reset", url.Values{})
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the reset waited for the model call")
	}

	ctx := context.Background()
	site, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if site.ID != 1 {
		t.Errorf("current version = %d, want the seed", site.ID)
	}
	posts, err := queries.ListPosts(ctx)
	if err != nil {
		t.Fatalf("list posts: %v", err)
	}
	if len(posts) != 0 {
		t.Errorf("reset left %d posts", len(posts))
	}

	// The worker has to start again: one post after the reset is enough.
	hold.Store(false)
	postFormAs(t, h.CreatePost, "/posts", url.Values{"body": {"after the reset"}}, "eve")
	waitFor(t, "the version after the reset", func() bool {
		current, err := queries.CurrentSite(ctx)
		return err == nil && current.ID == 2
	})
}

// A reset deletes every turn, so the lobby no longer ranks the world by the
// last one: a reset world with no posts sorts after one that had a post.
func TestResetClearsLobbyActivity(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()
	now := time.Now().UTC()
	if err := in.reg.SetWorldHealth(ctx, registry.WorldHealth{
		WorldID: in.heroesID, LastTurnAt: now.Add(-time.Hour), LastStatus: "changed",
	}); err != nil {
		t.Fatal(err)
	}
	if err := in.reg.SetWorldPostStats(ctx, registry.WorldPostStats{
		WorldID: in.atlasID, PostCount: 1, LastPostAt: now.Add(-2 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	if got := slugsOf(admin.lobby(in, "?sort=active")); !reflect.DeepEqual(
		got, []string{"heroes", "atlas"},
	) {
		t.Fatalf("active order before the reset = %v", got)
	}

	resp := admin.post(
		in.appURLFor("/admin/worlds/heroes/reset"),
		url.Values{"csrf": {admin.csrf(in, "/")}},
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reset: status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
	want := []string{"atlas", "heroes"}
	waitFor(t, "the reset world to drop its activity", func() bool {
		return reflect.DeepEqual(slugsOf(admin.lobby(in, "?sort=active")), want)
	})
}

// seedPageBytes is the size of a world file's oldest page, the one a reset
// keeps.
func seedPageBytes(t *testing.T, in *instance, id string) int {
	t.Helper()
	var n int
	if err := in.worldDB(t, id).DB.QueryRow(
		`SELECT length(css) + length(html) FROM site_versions ORDER BY id LIMIT 1`,
	).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Resetting a world the lobby has no health for yet records the seed page's
// size, so the admin card shows it.
func TestResetRecordsSeedSizeForAFreshWorld(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()
	if health, _ := in.reg.GetWorldHealth(ctx, []string{in.heroesID}); len(health) != 0 {
		t.Fatalf("a fresh world has health %+v", health)
	}
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	resp := admin.post(
		in.appURLFor("/admin/worlds/heroes/reset"),
		url.Values{"csrf": {admin.csrf(in, "/")}},
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reset: status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
	want := seedPageBytes(t, in, in.heroesID)
	waitFor(t, "the reset to record the seed size", func() bool {
		health, err := in.reg.GetWorldHealth(ctx, []string{in.heroesID})
		row, ok := health[in.heroesID]
		return err == nil && ok && row.PageBytes == want && row.LastTurnAt.IsZero()
	})
}

// The reset rewrites the lobby's health in the background. A turn that lands
// after the reset, while that write still waits on a busy registry, keeps its
// health, even when the clock gives the turn and the reset the same time.
func TestResetClearKeepsANewerTurn(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()
	if err := in.reg.SetWorldHealth(ctx, registry.WorldHealth{
		WorldID: in.heroesID, LastTurnAt: time.Now().UTC().Add(-time.Hour),
		LastStatus: "changed", PageBytes: 100,
	}); err != nil {
		t.Fatal(err)
	}
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	admin.play(in, "heroes")
	h := in.app.HandlersForTest(in.heroesID)
	stamp := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	h.SetClockForTest(func() time.Time { return stamp })

	// An immediate transaction holds the registry's write lock, so the
	// reset's write waits behind it. The reset runs on the world's handler
	// directly, since sign-in also writes the registry.
	tx, err := in.reg.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if code := postAdmin(t, h.ResetWorld, "/admin/reset", nil).Code; code != http.StatusOK {
		t.Fatalf("reset: status = %d", code)
	}

	// A turn after the reset, stamped by the same clock, stores itself in the
	// world file and then records its health.
	if _, err := in.worldDB(t, in.heroesID).DB.ExecContext(ctx,
		`INSERT INTO turns (kind, status, created_at) VALUES ('changeset', 'changed', ?)`,
		registry.FormatTimestamp(stamp),
	); err != nil {
		t.Fatal(err)
	}
	seed := seedPageBytes(t, in, in.heroesID)
	if _, err := tx.ExecContext(ctx,
		`UPDATE world_health SET last_turn_at = ?, last_status = 'changed', page_bytes = ?
		 WHERE world_id = ?`,
		registry.FormatTimestamp(stamp), seed, in.heroesID,
	); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// The reset's background work ends with the post stats.
	waitFor(t, "the reset's post stats", func() bool {
		stats, ok := postStatsOf(t, in, in.heroesID)
		return ok && stats.PostCount == 0
	})
	health, err := in.reg.GetWorldHealth(ctx, []string{in.heroesID})
	if err != nil {
		t.Fatal(err)
	}
	got := health[in.heroesID]
	if !got.LastTurnAt.Equal(stamp) || got.LastStatus != "changed" || got.PageBytes != seed {
		t.Errorf("health after the reset = %+v, want the newer turn at %v with %d bytes",
			got, stamp, seed)
	}
}
