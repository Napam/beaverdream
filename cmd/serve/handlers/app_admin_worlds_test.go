//nolint:bodyclose // bodies are closed by body() or drained as streams.
package handlers_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/registry"
)

func TestMemberCreatesSharedWorldButCannotManageIt(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()
	member, err := in.reg.CreateIdentityWithPassword(ctx, "member", "member-password", "Ada")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.reg.CreateIdentityWithPassword(
		ctx,
		"other",
		"other-password",
		"Other",
	); err != nil {
		t.Fatal(err)
	}
	b := in.newBrowser(t)
	b.login(in, "member", "member-password")
	csrf := b.csrf(in, "/")
	page := body(t, b.get(in.appURLFor("/")))
	if !strings.Contains(page, `action="/worlds#make-world"`) ||
		strings.Contains(page, `href="/admin"`) {
		t.Fatal("member lobby form/admin link wrong")
	}
	for _, tc := range []struct {
		slug, csrf string
		status     int
		text       string
	}{
		{"valid", "", http.StatusForbidden, ""},
		{"Heroes", csrf, http.StatusOK, "use lowercase letters, digits and dashes."},
		{"heroes", csrf, http.StatusOK, "that name is taken."},
	} {
		resp := b.post(in.appURLFor("/worlds"), url.Values{"slug": {tc.slug}, "csrf": {tc.csrf}})
		if resp.StatusCode != tc.status {
			t.Fatalf("create %s = %d", tc.slug, resp.StatusCode)
		}
		page := body(t, resp)
		if tc.text != "" &&
			(!strings.Contains(page, tc.text) || !strings.Contains(page, `value="`+tc.slug+`"`)) {
			t.Fatalf("missing error/retained slug: %s", page)
		}
	}
	resp := in.newBrowser(t).post(in.appURLFor("/worlds"), url.Values{"slug": {"anon"}})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anon create = %d", resp.StatusCode)
	}
	_ = body(t, resp)
	resp = b.post(in.appURLFor("/worlds"), url.Values{"slug": {"garden"}, "csrf": {csrf}})
	if resp.StatusCode != http.StatusSeeOther ||
		resp.Header.Get("Location") != "/?created=garden#world-garden" {
		t.Fatalf("member create = %d, %v, %s", resp.StatusCode, resp.Header, body(t, resp))
	}
	_ = body(t, resp)
	world, err := in.reg.GetWorldBySlug(ctx, "garden")
	if err != nil || world.CreatedBy != member.ID || world.Status != registry.WorldReady {
		t.Fatalf("world = %+v, %v", world, err)
	}
	page = body(t, b.get(in.appURLFor("/?created=garden")))
	if !strings.Contains(page, `id="world-garden"`) ||
		!strings.Contains(page, `your world is ready. press enter.`) {
		t.Fatal("new world card not marked")
	}
	other := in.newBrowser(t)
	other.login(in, "other", "other-password")
	if !strings.Contains(body(t, other.get(in.appURLFor("/"))), `id="world-garden"`) {
		t.Fatal("world not shared")
	}
	b.play(in, "garden")
	for _, path := range []string{"/admin", "/admin/worlds/garden/"} {
		resp := b.get(in.appURLFor(path))
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("member GET %s = %d", path, resp.StatusCode)
		}
		_ = body(t, resp)
	}
	for _, action := range []string{"delete", "rename", "reset", "heal", "changeset"} {
		resp := b.post(
			in.appURLFor("/admin/worlds/garden/"+action),
			url.Values{"csrf": {csrf}, "slug": {"renamed"}, "instruction": {"pink"}},
		)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("member %s = %d", action, resp.StatusCode)
		}
		_ = body(t, resp)
	}
	if got, err := in.reg.GetWorldBySlug(ctx, "garden"); err != nil || got.ID != world.ID {
		t.Fatalf("management changed world: %+v, %v", got, err)
	}
	handle := in.worldDB(t, world.ID)
	var turns, versions int
	if err := handle.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM turns`).
		Scan(&turns); err != nil {
		t.Fatal(err)
	}
	if err := handle.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM site_versions`).
		Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if turns != 0 || versions != 1 {
		t.Fatalf("management changed content: %d turns, %d versions", turns, versions)
	}
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	page = body(t, admin.get(in.appURLFor("/admin")))
	if !strings.Contains(strings.Join(strings.Fields(page), " "), "by Ada (member)") {
		t.Fatalf("creator not identified: %s", page)
	}
	if _, err := in.reg.CreateWorldRecord(ctx, "missing-creator", "no-creator", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body(t, admin.get(in.appURLFor("/admin"))), "no-creator") {
		t.Fatal("NULL creator world missing")
	}
}

func TestAdminTogglesMemberWorldCreation(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()
	if _, err := in.reg.CreateIdentityWithPassword(
		ctx,
		"member",
		"member-password",
		"Member",
	); err != nil {
		t.Fatal(err)
	}
	member, admin := in.newBrowser(t), in.newBrowser(t)
	member.login(in, "member", "member-password")
	admin.login(in, "admin", acceptanceAdminPassword)
	csrf, memberCSRF := admin.csrf(in, "/admin"), member.csrf(in, "/")
	for _, tc := range []struct {
		b      *browser
		form   url.Values
		status int
	}{
		{admin, url.Values{"open": {"0"}}, http.StatusForbidden},
		{admin, url.Values{"csrf": {csrf}, "open": {"bad"}}, http.StatusBadRequest},
		{member, url.Values{"csrf": {memberCSRF}, "open": {"0"}}, http.StatusNotFound},
	} {
		resp := tc.b.post(in.appURLFor("/admin/worlds/creation"), tc.form)
		if resp.StatusCode != tc.status {
			t.Fatalf("toggle refusal = %d, want %d", resp.StatusCode, tc.status)
		}
		_ = body(t, resp)
	}
	for _, open := range []string{"0", "1"} {
		resp := admin.post(
			in.appURLFor("/admin/worlds/creation"),
			url.Values{"csrf": {csrf}, "open": {open}},
		)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/admin" {
			t.Fatalf("toggle = %d, %v", resp.StatusCode, resp.Header)
		}
		_ = body(t, resp)
		page := body(t, member.get(in.appURLFor("/")))
		if strings.Contains(page, `action="/worlds#make-world"`) != (open == "1") {
			t.Fatal("member form disagrees with policy")
		}
		if open == "0" {
			if !strings.Contains(page, "making worlds is closed") {
				t.Fatal("no closed explanation")
			}
			if page := body(
				t,
				admin.get(in.appURLFor("/admin")),
			); !strings.Contains(page, "admins only") ||
				!strings.Contains(page, "open to members") {
				t.Fatal("toggle state wrong")
			}
			if page := body(
				t,
				admin.get(in.appURLFor("/")),
			); !strings.Contains(page, `action="/worlds#make-world"`) ||
				!strings.Contains(page, "closed for members") {
				t.Fatal("admin lobby closed incorrectly")
			}
			resp := member.post(
				in.appURLFor("/worlds"),
				url.Values{"csrf": {memberCSRF}, "slug": {"refused"}},
			)
			if strings.Count(body(t, resp), "making worlds is closed") != 1 {
				t.Fatal("closed error missing or repeated")
			}
			if _, err := in.reg.GetWorldBySlug(
				ctx,
				"refused",
			); !errors.Is(
				err,
				registry.ErrNotFound,
			) {
				t.Fatalf("closed create = %v", err)
			}
			for _, path := range []string{"/worlds", "/admin/worlds"} {
				slug := "admin-lobby"
				if path == "/admin/worlds" {
					slug = "admin-panel"
				}
				resp := admin.post(in.appURLFor(path), url.Values{"csrf": {csrf}, "slug": {slug}})
				if resp.StatusCode != http.StatusSeeOther {
					t.Fatalf("admin closed create = %d, %s", resp.StatusCode, body(t, resp))
				}
				_ = body(t, resp)
			}
			member.play(in, "heroes")
		}
	}
}

func TestCreationEmptyStatesAndUnreadablePolicy(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	ctx := context.Background()
	for _, id := range []string{in.heroesID, in.atlasID} {
		if err := in.worlds.Delete(ctx, in.adminID, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := in.reg.CreateIdentityWithPassword(
		ctx,
		"member",
		"member-password",
		"Member",
	); err != nil {
		t.Fatal(err)
	}
	b := in.newBrowser(t)
	b.login(in, "member", "member-password")
	page := body(t, b.get(in.appURLFor("/")))
	if !strings.Contains(page, "make the first one above.") ||
		!strings.Contains(page, `action="/worlds#make-world"`) {
		t.Fatal("open empty lobby has no creation path")
	}
	csrf := b.csrf(in, "/")
	if err := in.reg.SetWorldCreationOpen(ctx, in.adminID, false); err != nil {
		t.Fatal(err)
	}
	page = body(t, b.get(in.appURLFor("/")))
	if !strings.Contains(page, "an admin can make one.") ||
		strings.Contains(page, "make the first one above.") {
		t.Fatal("closed empty lobby has misleading copy")
	}
	if _, err := in.reg.DB().ExecContext(ctx, `DROP TABLE settings`); err != nil {
		t.Fatal(err)
	}
	page = body(t, b.get(in.appURLFor("/")))
	if strings.Contains(page, `action="/worlds#make-world"`) ||
		strings.Contains(page, "closed right now") ||
		strings.Contains(page, "an admin can make one.") {
		t.Fatal("unreadable policy displayed as a closed policy")
	}
	resp := b.post(in.appURLFor("/worlds"), url.Values{"csrf": {csrf}, "slug": {"refused"}})
	if !strings.Contains(body(t, resp), `role="alert"`) {
		t.Fatal("failed create silently hid its error")
	}
}

func TestDeleteWorldRemovesOnlyThatWorld(t *testing.T) {
	in := newInstance(t, instanceOptions{budget: registry.Budget{}})
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	csrf := admin.csrf(in, "/")
	resp := admin.post(in.appURLFor("/admin/worlds"), url.Values{
		"slug": {"tempworld"}, "csrf": {csrf},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	_ = resp.Body.Close()
	world, err := in.reg.GetWorldBySlug(context.Background(), "tempworld")
	if err != nil {
		t.Fatalf("read created world: %v", err)
	}
	file := in.worlds.Path(world.ID)
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("world file missing: %v", err)
	}

	// The world's own admin panel deletes it too, not only the world list.
	siteResp := admin.get(in.appURLFor("/admin/worlds/" + world.Slug + "/site"))
	if siteResp.StatusCode != http.StatusOK {
		t.Fatalf("site page: status = %d", siteResp.StatusCode)
	}
	if html := body(t, siteResp); !strings.Contains(
		html,
		`action="/admin/worlds/`+world.Slug+`/delete"`,
	) {
		t.Error("the site page has no delete form")
	}

	resp = admin.post(
		in.appURLFor("/admin/worlds/"+world.Slug+"/delete"),
		url.Values{"csrf": {csrf}},
	)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("delete: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	_ = resp.Body.Close()
	if _, err := in.reg.GetWorld(context.Background(), world.ID); err == nil {
		t.Error("world row survived delete")
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("world file survived delete: %v", err)
	}
	if _, err := in.reg.GetWorld(context.Background(), in.heroesID); err != nil {
		t.Errorf("delete removed another world: %v", err)
	}
	// The play route no longer opens it and does not recreate the file.
	member := in.newBrowser(t)
	_, code, _ := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	in.redeem(t, code, "member")
	member.login(in, "member", "correct horse battery")
	member.play(in, "heroes")
	resp = member.get(in.playURLFor("/worlds/tempworld/"))
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("deleted world play: status = %d, want 404", resp.StatusCode)
	}
	_ = resp.Body.Close()
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("a request recreated the deleted world file")
	}
}

func TestRenameWorldMovesTheSlugAndKeepsTheFile(t *testing.T) {
	in := newInstance(t, instanceOptions{budget: registry.Budget{}})
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	csrf := admin.csrf(in, "/")
	resp := admin.post(in.appURLFor("/admin/worlds"), url.Values{
		"slug": {"oldname"}, "csrf": {csrf},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	_ = resp.Body.Close()
	world, err := in.reg.GetWorldBySlug(context.Background(), "oldname")
	if err != nil {
		t.Fatalf("read created world: %v", err)
	}
	file := in.worlds.Path(world.ID)

	// Open the panel under the old slug first, so its runtime is cached and
	// the rename has to drop it.
	siteResp := admin.get(in.appURLFor("/admin/worlds/oldname/site"))
	if siteResp.StatusCode != http.StatusOK {
		t.Fatalf("site page: status = %d", siteResp.StatusCode)
	}
	if html := body(t, siteResp); !strings.Contains(html, `action="/admin/worlds/oldname/rename"`) {
		t.Fatalf("site page was not rendered under the old slug")
	}

	resp = admin.post(
		in.appURLFor("/admin/worlds/oldname/rename"),
		url.Values{"slug": {"newname"}, "csrf": {csrf}},
	)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("rename: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	if loc := resp.Header.Get("Location"); loc != "/admin/worlds/newname/site" {
		t.Errorf("rename redirect = %q", loc)
	}
	_ = resp.Body.Close()

	if got, err := in.reg.GetWorld(context.Background(), world.ID); err != nil ||
		got.Slug != "newname" {
		t.Fatalf("renamed world = %+v, %v", got, err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Errorf("rename moved the world file: %v", err)
	}
	oldResp := admin.get(in.appURLFor("/admin/worlds/oldname/site"))
	if oldResp.StatusCode != http.StatusNotFound {
		t.Errorf("old slug site: status = %d, want 404", oldResp.StatusCode)
	}
	_ = oldResp.Body.Close()

	// The runtime was cached under the old slug. The new page has to carry
	// the new base, or every admin form on it would post to a dead route.
	siteResp = admin.get(in.appURLFor("/admin/worlds/newname/site"))
	if siteResp.StatusCode != http.StatusOK {
		t.Fatalf("renamed site page: status = %d", siteResp.StatusCode)
	}
	if html := body(t, siteResp); !strings.Contains(html, `action="/admin/worlds/newname/rename"`) {
		t.Error("renamed site page still carries the old slug")
	}

	// A taken slug is refused and leaves the world where it was.
	resp = admin.post(
		in.appURLFor("/admin/worlds/newname/rename"),
		url.Values{"slug": {"heroes"}, "csrf": {csrf}},
	)
	if resp.StatusCode == http.StatusSeeOther {
		t.Error("rename onto a taken slug was accepted")
	}
	_ = resp.Body.Close()
	if got, err := in.reg.GetWorld(context.Background(), world.ID); err != nil ||
		got.Slug != "newname" {
		t.Fatalf("world after a refused rename = %+v, %v", got, err)
	}
}

// A request that read the world row before a rename must not cache a runtime
// with the old slug. That request is why acquireWorld re-reads the row after
// registering its load.
func TestRenameReopensWithTheCurrentSlug(t *testing.T) {
	in := newInstance(t, instanceOptions{budget: registry.Budget{}})
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	csrf := admin.csrf(in, "/")
	resp := admin.post(in.appURLFor("/admin/worlds"), url.Values{
		"slug": {"stale-name"}, "csrf": {csrf},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	_ = resp.Body.Close()

	old, err := in.reg.GetWorldBySlug(context.Background(), "stale-name")
	if err != nil {
		t.Fatalf("read created world: %v", err)
	}
	if err := in.reg.RenameWorld(context.Background(), old.ID, "fresh-name"); err != nil {
		t.Fatalf("rename: %v", err)
	}

	slug, release, err := in.app.AcquireStaleForTest(context.Background(), *old)
	if err != nil {
		t.Fatalf("open with the stale row: %v", err)
	}
	defer release()
	if slug != "fresh-name" {
		t.Fatalf("runtime opened with slug %q, want %q", slug, "fresh-name")
	}
}

// A rename keeps the runtime, so posts already queued for the worker still
// get their turn. Dropping the runtime would clear the queue with the world
// still there.
func TestRenameKeepsQueuedPosts(t *testing.T) {
	in := newInstance(t, instanceOptions{budget: registry.Budget{}})
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	csrf := admin.csrf(in, "/")
	resp := admin.post(in.appURLFor("/admin/worlds"), url.Values{
		"slug": {"busy-name"}, "csrf": {csrf},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	_ = resp.Body.Close()
	world, err := in.reg.GetWorldBySlug(context.Background(), "busy-name")
	if err != nil {
		t.Fatalf("read created world: %v", err)
	}

	// Load the runtime under the old slug.
	siteResp := admin.get(in.appURLFor("/admin/worlds/busy-name/site"))
	if siteResp.StatusCode != http.StatusOK {
		t.Fatalf("site page: status = %d", siteResp.StatusCode)
	}
	_ = body(t, siteResp)
	h := in.app.HandlersForTest(world.ID)
	if h == nil {
		t.Fatal("the world did not load")
	}
	h.HoldPost(sqlc.Post{ID: 1, Author: "dave", Body: "still queued", Kind: "post"})

	resp = admin.post(
		in.appURLFor("/admin/worlds/busy-name/rename"),
		url.Values{"slug": {"busy-name-2"}, "csrf": {csrf}},
	)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("rename: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	_ = resp.Body.Close()

	// Give a runtime drop, if one happens, time to clear the queue.
	time.Sleep(100 * time.Millisecond)
	if got := in.app.PendingForTest(world.ID); got != 1 {
		t.Fatalf("queued posts after rename = %d, want 1", got)
	}
	if got := in.app.HandlersForTest(world.ID); got != h {
		t.Fatal("rename replaced the world runtime")
	}
}

func TestDeleteWorldClosesItsStreamsAndLeavesOthersAlone(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	_, code, _ := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	in.redeem(t, code, "player")
	player := in.newBrowser(t)
	player.login(in, "player", "correct horse battery")
	player.play(in, "heroes")
	heroesStream := player.get(in.playURLFor("/worlds/heroes/live"))
	atlasStream := player.get(in.playURLFor("/worlds/atlas/live"))
	if heroesStream.StatusCode != http.StatusOK || atlasStream.StatusCode != http.StatusOK {
		t.Fatalf("streams: heroes %d atlas %d", heroesStream.StatusCode, atlasStream.StatusCode)
	}
	time.Sleep(100 * time.Millisecond)

	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	csrf := admin.csrf(in, "/")
	resp := admin.post(
		in.appURLFor("/admin/worlds/heroes/delete"),
		url.Values{"csrf": {csrf}},
	)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("delete: status = %d, body %s", resp.StatusCode, body(t, resp))
	}
	_ = resp.Body.Close()

	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, heroesStream.Body)
		_ = heroesStream.Body.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the deleted world's stream stayed open")
	}
	// The other world's stream is untouched.
	go func() {
		time.Sleep(150 * time.Millisecond)
		_ = atlasStream.Body.Close()
	}()
	if _, err := in.reg.GetWorld(context.Background(), in.heroesID); err == nil {
		t.Error("deleted world row survived")
	}
	if _, err := in.reg.GetWorld(context.Background(), in.atlasID); err != nil {
		t.Error("delete removed the other world")
	}
	resp = player.get(in.playURLFor("/worlds/atlas/"))
	if resp.StatusCode != http.StatusOK || !strings.Contains(body(t, resp), "data-version=") {
		t.Error("the other world stopped working after a delete")
	}
}

type pinnedBody struct {
	entered, release chan struct{}
	once             sync.Once
}

func (b *pinnedBody) Read(p []byte) (int, error) {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return 0, io.EOF
}
func (b *pinnedBody) Close() error { return nil }

func TestCanceledDeleteCanBeRetried(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	_, play, _ := in.reg.NewSession(
		context.Background(),
		in.adminID,
		in.adminLoginID,
		registry.ScopePlay,
	)
	_, api, _ := in.createAdminAPIToken(context.Background())
	pinned := &pinnedBody{entered: make(chan struct{}), release: make(chan struct{})}
	post := httptest.NewRequest("POST", "/worlds/heroes/posts", pinned)
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	post.AddCookie(&http.Cookie{Name: handlers.PlayCookieName, Value: play})
	posted := make(chan struct{})
	go func() { in.app.PlayRouter().ServeHTTP(httptest.NewRecorder(), post); close(posted) }()
	<-pinned.entered
	ctx, cancel := context.WithCancel(context.Background())
	del := httptest.NewRequest("POST", "/admin/worlds/heroes/delete", nil).WithContext(ctx)
	del.Header.Set("Authorization", "Bearer "+api)
	deleted := make(chan struct{})
	go func() { in.app.AppRouter().ServeHTTP(httptest.NewRecorder(), del); close(deleted) }()
	waitFor(t, "deleting", func() bool {
		world, err := in.reg.GetWorld(context.Background(), in.heroesID)
		return err == nil && world.Status == registry.WorldDeleting
	})
	cancel()
	<-deleted
	close(pinned.release)
	<-posted
	retryCtx, retryCancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer retryCancel()
	retry := httptest.NewRequest("POST", "/admin/worlds/heroes/delete", nil).
		WithContext(retryCtx)
	retry.Header.Set("Authorization", "Bearer "+api)
	rec := httptest.NewRecorder()
	in.app.AppRouter().ServeHTTP(rec, retry)
	if world, err := in.reg.GetWorld(context.Background(), in.heroesID); err == nil {
		t.Errorf(
			"retry cannot finish deletion after original request canceled: status=%s HTTP=%d",
			world.Status,
			rec.Code,
		)
	}
}
