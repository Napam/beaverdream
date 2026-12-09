//nolint:bodyclose // bodies are closed by body() or intentionally streamed.
package handlers_test

import (
	"context"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Napam/beaverdream"
	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/webmaster"
	"github.com/Napam/beaverdream/lib/worlds"
)

func TestWorldIsolationAndPageContract(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	_, code, _ := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	in.redeem(t, code, "player")
	b := in.newBrowser(t)
	b.login(in, "player", "correct horse battery")
	worldURL, page := b.play(in, "heroes")
	for _, want := range []string{
		`data-world="` + in.heroesID + `"`,
		`data-world-slug="heroes"`,
		`data-base="/worlds/heroes"`,
		`"base":"/worlds/heroes"`,
		`"store":"bd:` + in.heroesID + `:"`,
		`action="posts"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("heroes page is missing %q", want)
		}
	}
	if strings.Contains(page, `action="/posts"`) {
		t.Error("the seed still posts to an absolute root path")
	}
	if !strings.Contains(page, in.appURL+"/account") {
		t.Error("the page's account link does not point at the app")
	}

	// The same play session opens atlas without another handoff.
	other := b.get(in.playURLFor("/worlds/atlas/"))
	if other.StatusCode != http.StatusOK {
		t.Fatalf("atlas with the same play cookie: status = %d", other.StatusCode)
	}
	atlasPage := body(t, other)
	if strings.Contains(atlasPage, `data-world="`+in.heroesID+`"`) {
		t.Error("atlas rendered heroes' world id")
	}
	_ = worldURL
}

func TestIdleWorldUnloadsAndReopens(t *testing.T) {
	in := newInstance(t, instanceOptions{idleTime: 80 * time.Millisecond})
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	admin.play(in, "heroes")
	waitFor(t, "the world to load", func() bool { return in.app.LoadedForTest() > 0 })
	waitFor(t, "the idle unload", func() bool { return in.app.LoadedForTest() == 0 })
	page := admin.get(in.playURLFor("/worlds/heroes/"))
	if page.StatusCode != http.StatusOK || !strings.Contains(body(t, page), "data-version=") {
		t.Fatal("a reloaded world does not serve its page")
	}
}

func TestIdleUnloadWaitsForAnOpenStream(t *testing.T) {
	in := newInstance(t, instanceOptions{idleTime: 80 * time.Millisecond})
	_, code, _ := in.reg.CreateInvite(
		context.Background(),
		in.adminID,
		registry.InviteParams{MaxUses: 1},
	)
	in.redeem(t, code, "player")
	player := in.newBrowser(t)
	player.login(in, "player", "correct horse battery")
	player.play(in, "heroes")
	stream := player.get(in.playURLFor("/worlds/heroes/live"))
	if stream.StatusCode != http.StatusOK {
		t.Fatalf("live: status = %d", stream.StatusCode)
	}
	time.Sleep(300 * time.Millisecond)
	if got := in.app.LoadedForTest(); got == 0 {
		t.Fatal("a world with an open stream was unloaded")
	}
	_ = stream.Body.Close()
	waitFor(t, "the world to unload", func() bool { return in.app.LoadedForTest() == 0 })
}

func TestModelConcurrencyIsCappedAcrossWorlds(t *testing.T) {
	var active atomic.Int32
	var peak atomic.Int32
	in := newInstance(t, instanceOptions{model: func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			now := active.Add(1)
			for {
				old := peak.Load()
				if now <= old || peak.CompareAndSwap(old, now) {
					break
				}
			}
			time.Sleep(80 * time.Millisecond)
			defer active.Add(-1)
			next.ServeHTTP(w, r)
		})
	}})
	admin := in.newBrowser(t)
	admin.login(in, "admin", acceptanceAdminPassword)
	heroesURL, _ := admin.play(in, "heroes")
	atlasURL := in.playURLFor("/worlds/atlas/")
	if page := admin.get(atlasURL); !strings.Contains(body(t, page), "data-version=") {
		t.Fatal("atlas did not open with the same play session")
	}

	var wg sync.WaitGroup
	for _, target := range []string{heroesURL, in.playURLFor("/worlds/atlas")} {
		wg.Add(1)
		go func(target string) {
			defer wg.Done()
			resp := admin.postWorld(target, url.Values{"body": {"mocknoop concurrency"}})
			if resp.StatusCode != http.StatusSeeOther {
				t.Errorf("post: status = %d", resp.StatusCode)
			}
			_ = resp.Body.Close()
		}(strings.TrimSuffix(target, "/"))
	}
	wg.Wait()
	waitFor(t, "both turns", func() bool {
		return countRunningTurns(t, in, in.heroesID) == 0 &&
			countWorldRows(t, in, in.heroesID, "turns") > 0 &&
			countRunningTurns(t, in, in.atlasID) == 0 &&
			countWorldRows(t, in, in.atlasID, "turns") > 0
	})
	if got := peak.Load(); got > 1 {
		t.Errorf("model peak concurrency = %d, want at most 1", got)
	}
}

type blockingFS struct {
	fs.FS
	entered, release chan struct{}
	once             sync.Once
}

func (b *blockingFS) Open(name string) (fs.File, error) {
	b.once.Do(func() { close(b.entered); <-b.release })
	return b.FS.Open(name)
}

func TestDeleteDuringOpenDoesNotRecreateWorld(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	block := &blockingFS{
		FS:      beaverdream.WorldMigrationsFS,
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := worlds.NewManager(in.reg, in.worlds.Dir(), block, logger)
	app := handlers.NewApp(
		logger,
		in.reg,
		mgr,
		func() *webmaster.ChangesetRunner { return webmaster.New(mockOpenAI(in), "mock-model", 3, "") },
		handlers.AppConfig{},
	)
	defer app.Close()
	_, api, _ := in.createAdminAPIToken(context.Background())
	router := app.AppRouter()
	req := httptest.NewRequest("GET", "/admin/worlds/heroes/", nil)
	req.Header.Set("Authorization", "Bearer "+api)
	done := make(chan struct{})
	go func() { router.ServeHTTP(httptest.NewRecorder(), req); close(done) }()
	<-block.entered
	del := httptest.NewRequest("POST", "/admin/worlds/heroes/delete", nil)
	del.Header.Set("Authorization", "Bearer "+api)
	rec := httptest.NewRecorder()
	deleted := make(chan struct{})
	go func() { router.ServeHTTP(rec, del); close(deleted) }()
	select {
	case <-deleted:
		t.Fatal("delete did not wait for the world to open")
	case <-time.After(50 * time.Millisecond):
	}
	close(block.release)
	<-done
	<-deleted
	if rec.Code != 303 {
		t.Errorf("delete status %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(mgr.Path(in.heroesID)); err == nil {
		t.Error("opening request recreated deleted world file after successful delete")
	}
}

func TestDisableWhileWorldLoadsClosesStream(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	if _, err := in.reg.CreateIdentityWithPassword(
		context.Background(), "streamer", "streamer-password", "Streamer",
	); err != nil {
		t.Fatal(err)
	}
	id, sess, _, err := in.reg.Login(context.Background(), "streamer", "streamer-password")
	if err != nil {
		t.Fatal(err)
	}
	_, play, _ := in.reg.NewSession(context.Background(), id.ID, sess.LoginID, registry.ScopePlay)
	entered, release := make(chan struct{}), make(chan struct{})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app := handlers.NewApp(logger, in.reg, in.worlds, func() *webmaster.ChangesetRunner {
		close(entered)
		<-release
		return webmaster.New(mockOpenAI(in), "mock-model", 3, "")
	}, handlers.AppConfig{})
	defer app.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest("GET", "/worlds/heroes/live", nil).WithContext(ctx)
	req.AddCookie(&http.Cookie{Name: handlers.PlayCookieName, Value: play})
	done := make(chan struct{})
	go func() { app.PlayRouter().ServeHTTP(httptest.NewRecorder(), req); close(done) }()
	<-entered
	_, api, _ := in.createAdminAPIToken(context.Background())
	disable := httptest.NewRequest(
		"POST",
		"/admin/identities/"+id.ID+"/disable",
		strings.NewReader(""),
	)
	disable.Header.Set("Authorization", "Bearer "+api)
	app.AppRouter().ServeHTTP(httptest.NewRecorder(), disable)
	close(release)
	select {
	case <-done:
	case <-time.After(250 * time.Millisecond):
		t.Error("stream authenticated before disable subscribes after cancellation and stays open")
	}
	cancel()
	<-done
}

func TestMissingCreatingFileCleansSidecars(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	id := "0123456789abcdef0123456789abcdef"
	_, err := in.reg.CreateWorldRecord(context.Background(), id, "unfinished", in.adminID)
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if err := os.WriteFile(in.worlds.Path(id)+suffix, []byte("unfinished"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err = in.worlds.Recover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Stat(in.worlds.Path(id) + suffix); err == nil {
			t.Errorf("recovery removed creating row but left orphan %s", suffix)
		}
	}
}

func TestAdminRevokedWhileWorldLoads(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	_, api, err := in.createAdminAPIToken(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app := handlers.NewApp(logger, in.reg, in.worlds, func() *webmaster.ChangesetRunner {
		close(entered)
		<-release
		return webmaster.New(mockOpenAI(in), "mock-model", 3, "")
	}, handlers.AppConfig{})
	defer app.Close()
	req := httptest.NewRequest("GET", "/admin/worlds/heroes/live?page=overview", nil)
	req.Header.Set("Authorization", "Bearer "+api)
	done := make(chan struct{})
	rec := httptest.NewRecorder()
	go func() { app.AppRouter().ServeHTTP(rec, req); close(done) }()
	<-entered
	if err := in.reg.RevokeAPIToken(context.Background(), api); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("revoked admin stream stayed open")
	}
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestCloseWaitsForLoadingWorld(t *testing.T) {
	in := newInstance(t, instanceOptions{})
	block := &blockingFS{
		FS:      beaverdream.WorldMigrationsFS,
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := worlds.NewManager(in.reg, in.worlds.Dir(), block, logger)
	app := handlers.NewApp(logger, in.reg, mgr, func() *webmaster.ChangesetRunner {
		return webmaster.New(mockOpenAI(in), "mock-model", 3, "")
	}, handlers.AppConfig{})
	_, api, err := in.createAdminAPIToken(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/admin/worlds/heroes/", nil)
	req.Header.Set("Authorization", "Bearer "+api)
	opened := make(chan struct{})
	go func() { app.AppRouter().ServeHTTP(httptest.NewRecorder(), req); close(opened) }()
	<-block.entered
	closed := make(chan struct{})
	go func() { app.Close(); close(closed) }()
	select {
	case <-closed:
		t.Fatal("close returned while the world was loading")
	case <-time.After(50 * time.Millisecond):
	}
	close(block.release)
	<-opened
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("close did not drain the load")
	}
	if app.LoadedForTest() != 0 {
		t.Fatal("close left a loaded world")
	}
}
