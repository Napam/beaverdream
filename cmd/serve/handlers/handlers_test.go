package handlers_test

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Napam/beaverdream"
	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/db"
	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/mockllm"
	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/webmaster"
	"github.com/go-chi/chi/v5"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	_ "modernc.org/sqlite"
)

const testAdminToken = "test-token"

// addTriggers records the posts a hand-made turn was started to answer, the
// way the changeset does when it reserves its turn.
func addTriggers(t *testing.T, queries *sqlc.Queries, turnID int64, postIDs ...int64) {
	t.Helper()
	for _, id := range postIDs {
		err := queries.AddTurnTrigger(context.Background(), sqlc.AddTurnTriggerParams{
			TurnID: turnID,
			PostID: id,
		})
		if err != nil {
			t.Fatalf("add trigger: %v", err)
		}
	}
}

func setup(t *testing.T) (*handlers.Handlers, *sqlc.Queries) {
	t.Helper()
	return setupWithConfig(t, handlers.Config{})
}

func setupWithConfig(t *testing.T, cfg handlers.Config) (*handlers.Handlers, *sqlc.Queries) {
	t.Helper()
	return setupWithModel(t, cfg, func(next http.Handler) http.Handler { return next })
}

// setupWithModel lets a test wrap the mock model, to fail or hold some calls.
func setupWithModel(
	t *testing.T,
	cfg handlers.Config,
	wrap func(http.Handler) http.Handler,
) (*handlers.Handlers, *sqlc.Queries) {
	t.Helper()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db") +
		"?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
	dbConn, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = dbConn.Close() })

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if _, err := db.RunMigrations(
		context.Background(),
		beaverdream.WorldMigrationsFS,
		dbConn,
		logger,
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	reg, err := registry.Open(
		context.Background(),
		filepath.Join(dir, "registry.db"),
		beaverdream.RegistryMigrationsFS,
		logger,
		registry.WithHasher(registry.NewArgon2id(1, 1024, 1)),
	)
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	t.Cleanup(func() { _ = reg.Close() })

	mockServer := httptest.NewServer(wrap(mockllm.Handler()))
	t.Cleanup(mockServer.Close)

	client := openai.NewClient(
		option.WithBaseURL(mockServer.URL),
		option.WithAPIKey("test"),
	)
	queries := sqlc.New(dbConn)
	h := handlers.New(handlers.Deps{
		Logger:   logger,
		Registry: reg,
		World: registry.World{
			ID: "test-world", Slug: "test", Status: registry.WorldReady,
		},
		DB:      dbConn,
		Queries: queries,
		Runner:  webmaster.New(client, "mock-model", 3, ""),
		Config:  cfg,
	})
	t.Cleanup(h.Close)
	return h, queries
}

func withURLParam(req *http.Request, key, value string) *http.Request {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add(key, value)
	return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
}

// withIdentity makes a request as a signed-in play identity. The id is the
// name here because these unit tests do not seed a registry identity for every
// speaker; the world handler falls back to the id when it cannot resolve one.
func withIdentity(req *http.Request, name string) *http.Request {
	return handlers.WithTestPrincipal(req, name, name, false, true)
}

// withAdmin makes a request as the system admin on the app plane.
func withAdmin(req *http.Request) *http.Request {
	return handlers.WithTestAdmin(req, "admin", "admin")
}

func postForm(
	t *testing.T,
	h http.HandlerFunc,
	path string,
	form url.Values,
) *httptest.ResponseRecorder {
	t.Helper()
	return postFormAs(t, h, path, form, "dave")
}

// postAdmin sends an admin form with the token in the header, the way the
// panel does when Datastar drives it.
func postAdmin(
	t *testing.T,
	h http.HandlerFunc,
	path string,
	form url.Values,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = withAdmin(req)
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

// sendInstruction sends an admin instruction and waits for the worker to run
// it and anything queued behind it.
func sendInstruction(
	t *testing.T,
	h *handlers.Handlers,
	form url.Values,
) *httptest.ResponseRecorder {
	t.Helper()
	rec := postAdmin(t, h.SendInstruction, "/admin/changeset", form)
	waitIdle(t, h)
	return rec
}

func waitIdle(t *testing.T, h *handlers.Handlers) {
	t.Helper()
	waitFor(t, "the queued turns", h.IdleForTest)
}

// sendInstructionAhead sends an instruction while a post is held in the queue,
// and returns once its turn is over, with the post's turn paused before it
// reads the room.
func sendInstructionAhead(
	t *testing.T,
	h *handlers.Handlers,
	form url.Values,
) *httptest.ResponseRecorder {
	t.Helper()
	var turns atomic.Int32
	next, release := make(chan struct{}), make(chan struct{})
	restore := handlers.SetBeforeRoomLoadForTest(func(int64) {
		if turns.Add(1) == 2 {
			close(next)
			<-release
		}
	})
	t.Cleanup(func() {
		close(release)
		h.Close()
		restore()
	})
	rec := postAdmin(t, h.SendInstruction, "/admin/changeset", form)
	select {
	case <-next:
	case <-time.After(10 * time.Second):
		t.Fatal("the held post never got its turn")
	}
	return rec
}

// postAdminAt is postAdmin for a route that carries an {id} parameter.
func postAdminAt(
	t *testing.T,
	h http.HandlerFunc,
	path string,
	id string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, nil)
	req = withAdmin(req)
	rec := httptest.NewRecorder()
	h(rec, withURLParam(req, "id", id))
	return rec
}

// getAdmin is a GET with the token in the header.
func getAdmin(t *testing.T, h http.HandlerFunc, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req = withAdmin(req)
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func postFormAs(
	t *testing.T,
	h http.HandlerFunc,
	path string,
	form url.Values,
	name string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if name != "" {
		req = withIdentity(req, name)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func stateForm(
	t *testing.T,
	h http.HandlerFunc,
	key string,
	form url.Values,
	name string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/state/"+key, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if name != "" {
		req = withIdentity(req, name)
	}
	req = withURLParam(req, "key", key)
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

// waitFor polls until fn is true. Changesets run in the background now, so
// tests have to wait for the version or run to land.
func waitFor(t *testing.T, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func createdPostRow(row sqlc.CreatePostRow) sqlc.Post { return sqlc.Post(row) }
