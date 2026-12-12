//nolint:bodyclose // bodies are closed by body() or intentionally streamed.
package handlers_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/lib/registry"
)

// A finished turn and a browser alert both land in the registry's lobby cache,
// and a new page clears the alerts that were open against the old one.
func TestWorldHealthFollowsTurnsAndAlerts(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	b := in.newBrowser(t)
	b.login(in, "admin", acceptanceAdminPassword)

	worldURL, _ := b.play(in, "heroes")
	if resp := b.postWorld(
		worldURL,
		url.Values{"body": {"make it matrix"}},
	); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("post: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	waitFor(t, "the turn health row", func() bool {
		health, err := in.reg.GetWorldHealth(context.Background(), []string{in.heroesID})
		if err != nil {
			return false
		}
		row, ok := health[in.heroesID]
		return ok && row.LastStatus == "changed"
	})

	handle := in.worldDB(t, in.heroesID)
	var (
		pageBytes int
		versionID int64
	)
	if err := handle.DB.QueryRowContext(context.Background(),
		`SELECT length(css) + length(html) FROM site_versions ORDER BY id DESC LIMIT 1`,
	).Scan(&pageBytes); err != nil {
		t.Fatalf("read page size: %v", err)
	}
	if err := handle.DB.QueryRowContext(context.Background(),
		`SELECT MAX(id) FROM site_versions`,
	).Scan(&versionID); err != nil {
		t.Fatalf("read version: %v", err)
	}
	health, err := in.reg.GetWorldHealth(context.Background(), []string{in.heroesID})
	if err != nil {
		t.Fatalf("read health: %v", err)
	}
	if got := health[in.heroesID]; got.PageBytes != pageBytes || got.Alerts != 0 {
		t.Errorf("health = %+v, want %d page bytes and no alerts", got, pageBytes)
	}
	if health[in.heroesID].LastTurnAt.IsZero() {
		t.Error("the finished turn left no last turn time")
	}
	lastTurnAt := health[in.heroesID].LastTurnAt
	lastStatus := health[in.heroesID].LastStatus

	// A reported script error bumps the count only. It is not a turn, so
	// the last turn time and status stay where the finished turn put them.
	payload := fmt.Sprintf(`{"message":"boom","version":%d}`, versionID)
	req, err := http.NewRequest(
		http.MethodPost,
		in.playURLFor("/worlds/heroes/errors"),
		strings.NewReader(payload),
	)
	if err != nil {
		t.Fatalf("alert request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client.Do(req)
	if err != nil {
		t.Fatalf("post alert: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("alert status = %d, want 204", resp.StatusCode)
	}
	waitFor(t, "the alert health row", func() bool {
		health, err := in.reg.GetWorldHealth(context.Background(), []string{in.heroesID})
		if err != nil {
			return false
		}
		row, ok := health[in.heroesID]
		return ok && row.Alerts == 1 && row.LastStatus == lastStatus &&
			row.LastTurnAt.Equal(lastTurnAt)
	})

	// The next changed page closes the alert and records its own size.
	if resp := b.postWorld(
		worldURL,
		url.Values{"body": {"make it pink"}},
	); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("second post: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	waitFor(t, "the new page to clear the alert", func() bool {
		health, err := in.reg.GetWorldHealth(context.Background(), []string{in.heroesID})
		if err != nil {
			return false
		}
		row, ok := health[in.heroesID]
		return ok && row.Alerts == 0 && row.LastStatus == "changed"
	})
}

// The gallery renders both a world with an error row and one with no row at
// all, and puts the broken one first.
func TestLobbyGalleryShowsHealthAndSurvivesAMissingRow(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()
	if err := in.reg.SetWorldHealth(ctx, registry.WorldHealth{
		WorldID:    in.heroesID,
		LastTurnAt: time.Now().Add(-2 * time.Hour),
		LastStatus: "error",
		PageBytes:  900000,
	}); err != nil {
		t.Fatalf("set health: %v", err)
	}

	b := in.newBrowser(t)
	b.login(in, "admin", acceptanceAdminPassword)
	resp := b.get(in.appURLFor("/admin"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	page := body(t, resp)

	if !strings.Contains(page, "world-heroes") || !strings.Contains(page, "world-atlas") {
		t.Fatal("the gallery is missing a world slug")
	}
	if !strings.Contains(page, `data-health="error"`) {
		t.Error("the page carries no error state for the broken world")
	}
	if !strings.Contains(page, `data-health="none"`) {
		t.Error("a world with no health row broke the page instead of rendering as unknown")
	}
	if strings.Index(page, "world-heroes") > strings.Index(page, "world-atlas") {
		t.Error("the broken world does not sort first")
	}
}

// The one-time backfill reads each world that has no row and leaves a ready
// world playable: it only reads the newest version and the last turn.
func TestBackfillWorldHealthFillsMissingRows(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()
	if err := in.reg.SetWorldHealth(ctx, registry.WorldHealth{
		WorldID:    in.atlasID,
		LastStatus: "kept",
		PageBytes:  7,
	}); err != nil {
		t.Fatalf("seed a health row: %v", err)
	}

	in.app.BackfillWorldHealth(ctx)

	health, err := in.reg.GetWorldHealth(ctx, []string{in.heroesID, in.atlasID})
	if err != nil {
		t.Fatalf("read health: %v", err)
	}
	heroes, ok := health[in.heroesID]
	if !ok {
		t.Fatal("the backfill left the world without a row")
	}
	if heroes.PageBytes <= 0 {
		t.Errorf("backfilled page bytes = %d, want the seed page size", heroes.PageBytes)
	}
	if heroes.LastStatus != "" || !heroes.LastTurnAt.IsZero() {
		t.Errorf("backfilled health = %+v, want an untouched turn", heroes)
	}
	if atlas := health[in.atlasID]; atlas.PageBytes != 7 {
		t.Errorf("the backfill overwrote an existing row: %+v", atlas)
	}
}

func postStatsOf(t *testing.T, in *instance, id string) (registry.WorldPostStats, bool) {
	t.Helper()
	stats, err := in.reg.GetWorldPostStats(context.Background(), []string{id})
	if err != nil {
		t.Fatalf("read post stats: %v", err)
	}
	row, ok := stats[id]
	return row, ok
}

// A visitor post and an admin instruction stored as a post both move the
// lobby's post stats, and a reset puts them back to zero.
func TestPostStatsFollowPostsAndReset(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	b := in.newBrowser(t)
	b.login(in, "admin", acceptanceAdminPassword)

	if _, ok := postStatsOf(t, in, in.heroesID); ok {
		t.Fatal("a fresh world already has post stats")
	}
	before := time.Now().UTC().Add(-time.Second)
	worldURL, _ := b.play(in, "heroes")
	if resp := b.postWorld(
		worldURL,
		url.Values{"body": {"make it matrix"}},
	); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("post: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	waitFor(t, "one recent post in the stats", func() bool {
		stats, ok := postStatsOf(t, in, in.heroesID)
		return ok && stats.PostCount == 1 && !stats.LastPostAt.Before(before)
	})

	csrf := b.csrf(in, "/admin/worlds/heroes/")
	resp := b.post(in.appURLFor("/admin/worlds/heroes/changeset"), url.Values{
		"instruction": {"make it pink"},
		"also_post":   {"1"},
		"csrf":        {csrf},
	})
	_ = resp.Body.Close()
	waitFor(t, "the admin post in the stats", func() bool {
		stats, _ := postStatsOf(t, in, in.heroesID)
		return stats.PostCount == 2
	})

	resp = b.post(in.appURLFor("/admin/worlds/heroes/reset"), url.Values{"csrf": {csrf}})
	_ = resp.Body.Close()
	waitFor(t, "the reset to zero the post stats", func() bool {
		stats, ok := postStatsOf(t, in, in.heroesID)
		return ok && stats.PostCount == 0 && stats.LastPostAt.IsZero()
	})
}

// The startup recount counts posts, not replies, for every ready world, so a
// row a crash or a failed write left stale is repaired on the next start.
func TestRecountWorldPostStatsRepairsEveryWorld(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()
	if err := in.reg.SetWorldPostStats(ctx, registry.WorldPostStats{
		WorldID:   in.heroesID,
		PostCount: 99,
	}); err != nil {
		t.Fatalf("seed a post stats row: %v", err)
	}
	handle := in.worldDB(t, in.atlasID)
	if _, err := handle.DB.ExecContext(ctx,
		`INSERT INTO turns (kind, author, body, created_at) VALUES
		 ('post', 'a', 'one', '2026-01-02T03:04:05.000Z'),
		 ('reply', 'webmaster', 'hi', '2026-01-02T03:04:07.000Z'),
		 ('post', 'b', 'two', '2026-01-02T03:04:06.000Z')`,
	); err != nil {
		t.Fatalf("insert turns: %v", err)
	}

	in.app.RecountWorldPostStats(ctx)

	atlas, ok := postStatsOf(t, in, in.atlasID)
	want := time.Date(2026, 1, 2, 3, 4, 6, 0, time.UTC)
	if !ok || atlas.PostCount != 2 || !atlas.LastPostAt.Equal(want) {
		t.Errorf("backfilled stats = %+v (row %v), want 2 posts, last at %v", atlas, ok, want)
	}
	if heroes, ok := postStatsOf(t, in, in.heroesID); !ok || heroes.PostCount != 0 ||
		!heroes.LastPostAt.IsZero() {
		t.Errorf("the backfill kept a stale row: %+v (row %v), want no posts", heroes, ok)
	}
}

// A post's stats land after the client has gone, and a post answers without
// waiting for them.
func TestPostStatsSurviveALeavingClient(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	b := in.newBrowser(t)
	b.login(in, "admin", acceptanceAdminPassword)
	worldURL, _ := b.play(in, "heroes")
	postURL := strings.TrimRight(worldURL, "/") + "/posts"
	send := func(ctx context.Context, text string) <-chan struct{} {
		form := url.Values{"body": {"mocknoop " + text}}
		req, err := http.NewRequestWithContext(
			ctx, http.MethodPost, postURL, strings.NewReader(form.Encode()),
		)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept", "text/html")
		answered := make(chan struct{})
		go func() {
			defer close(answered)
			if resp, err := b.client.Do(req); err == nil {
				_ = resp.Body.Close()
			}
		}()
		return answered
	}
	statsReach := func(want int) func() bool {
		return func() bool {
			stats, ok := postStatsOf(t, in, in.heroesID)
			return ok && stats.PostCount == want
		}
	}

	// The recount waits behind the lock, and the client leaves once its post
	// is stored.
	release := handlers.LockPostStatsForTest(in.heroesID)
	ctx, cancel := context.WithCancel(context.Background())
	answered := send(ctx, "leaving")
	waitFor(t, "the post to be stored", func() bool {
		return countWorldRows(t, in, in.heroesID, "turns") > 0
	})
	time.Sleep(100 * time.Millisecond)
	cancel()
	<-answered
	time.Sleep(100 * time.Millisecond)
	release()
	waitFor(t, "the gone client's post stats", statsReach(1))

	release = handlers.LockPostStatsForTest(in.heroesID)
	defer release()
	select {
	case <-send(context.Background(), "staying"):
	case <-time.After(3 * time.Second):
		t.Error("the post waited for its post stats")
	}
	release()
	waitFor(t, "the second post's stats", statsReach(2))
}
