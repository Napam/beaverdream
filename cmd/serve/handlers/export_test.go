package handlers

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/webmaster"
)

// WithTestPrincipal puts a synthetic signed-in identity on a request. Tests
// call handler methods directly, so the auth middleware is not in the path;
// this is the one seam that replaces it. Production never calls it.
func WithTestPrincipal(
	r *http.Request,
	id, name string,
	admin bool,
	csrfOK bool,
) *http.Request {
	return withPrincipal(r, &principal{
		IdentityID:   id,
		DisplayName:  name,
		SessionHash:  "test-session-" + id,
		SessionToken: "test-token-" + id,
		Scope:        registry.ScopePlay,
		Admin:        admin,
		CSRFOK:       csrfOK,
		CSRFToken:    "test-csrf",
	})
}

// WithTestAdmin is WithTestPrincipal for the app/admin plane.
func WithTestAdmin(r *http.Request, id, name string) *http.Request {
	return withPrincipal(r, &principal{
		IdentityID:   id,
		DisplayName:  name,
		LoginID:      "test-login-" + id,
		SessionHash:  "test-session-" + id,
		SessionToken: "test-token-" + id,
		Scope:        registry.ScopeApp,
		Admin:        true,
		CSRFOK:       true,
		CSRFToken:    "test-csrf",
	})
}

// TestAuth wraps a handler with the principal the production auth middleware
// would set. Event streams run through a real httptest server, so the identity
// has to live on the server side of the request.
func AuthForTest(h *Handlers, next http.Handler, id, name string, admin bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		_, err := h.reg.DB().
			ExecContext(ctx, `INSERT OR IGNORE INTO identities (id, display_name) VALUES (?, ?)`, id, name)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		login := "fixture-" + id
		_, err = h.reg.DB().
			ExecContext(ctx, `INSERT OR IGNORE INTO logins (id, identity_id, source, external_id) VALUES (?, ?, 'password', ?)`, login, id, login)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		if admin {
			if err = h.reg.GrantRole(ctx, id, registry.RoleAdmin); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
		}
		session, token, err := h.reg.NewSession(ctx, id, login, registry.ScopePlay)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		next.ServeHTTP(w, withPrincipal(r, &principal{
			IdentityID:   id,
			DisplayName:  name,
			SessionHash:  session.Hash,
			SessionToken: token,
			Scope:        registry.ScopePlay,
			Admin:        admin,
			CSRFOK:       true,
			CSRFToken:    "test-csrf",
		}))
	})
}

// JournalState and JournalStored expose what the prompt and the schema tool
// get about the journal, without running a model.
func (h *Handlers) JournalState(
	ctx context.Context,
	schema string,
) map[string]webmaster.JournalState {
	return h.journalState(ctx, schema)
}

func (h *Handlers) JournalStored(ctx context.Context) map[string]webmaster.JournalStored {
	return h.journalStored(ctx)
}

// ExecForTest runs raw SQL on the handler's database, so a test can make a
// write fail with a trigger.
func (h *Handlers) ExecForTest(ctx context.Context, query string) error {
	_, err := h.db.ExecContext(ctx, query)
	return err
}

// QueuePost and RunPending let tests queue a post and drain the queue without
// racing the background worker.
func (h *Handlers) QueuePost(post sqlc.Post) { h.queuePost(post) }

func (h *Handlers) RunPending() { h.runPending() }

// HandlersForTest returns a loaded world's handlers, or nil when the world has
// no runtime. Tests use it to inspect work across a rename.
func (a *App) HandlersForTest(worldID string) *Handlers {
	a.mu.Lock()
	defer a.mu.Unlock()
	if rt := a.runtimes[worldID]; rt != nil {
		return rt.h
	}
	return nil
}

// PendingForTest reports how many posts are queued on a loaded world. A
// negative count means the world has no runtime.
func (a *App) PendingForTest(worldID string) int {
	h := a.HandlersForTest(worldID)
	if h == nil {
		return -1
	}
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	return len(h.pending)
}

// AcquireStaleForTest opens a world with a row a caller read before a rename,
// the way a request that resolved the old slug does. It reports the slug the
// runtime came up with.
func (a *App) AcquireStaleForTest(
	ctx context.Context,
	info registry.World,
) (string, func(), error) {
	rt, release, err := a.acquireWorld(ctx, info)
	if err != nil {
		return "", nil, err
	}
	return rt.h.worldInfo().Slug, release, nil
}

// HoldPost queues a post without waking the worker, so it stays pending.
func (h *Handlers) HoldPost(post sqlc.Post) {
	h.liveMu.Lock()
	h.addPending(post)
	h.liveMu.Unlock()
}

// HoldInstruction shows an admin instruction as waiting for a turn without the
// worker running it.
func (h *Handlers) HoldInstruction(text, author string) { h.addWaiting(text, author) }

// TableCountsForTest counts the rows of every table, so a test can check
// that reset reaches tables it does not know by name.
func (h *Handlers) TableCountsForTest(ctx context.Context) (map[string]int, error) {
	rows, err := h.db.QueryContext(ctx,
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	counts := make(map[string]int, len(names))
	for _, name := range names {
		var n int
		if err := h.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM "`+name+`"`).
			Scan(&n); err != nil {
			return nil, err
		}
		counts[name] = n
	}
	return counts, nil
}

// SetClockForTest replaces the clock of visitor ops, income and holding reads.
func (h *Handlers) SetClockForTest(now func() time.Time) { h.now = now }

// NoStateCooldown lets a test write one key several times in a row.
func (h *Handlers) NoStateCooldown() { h.stateCooldown = 0 }

// StateOpIDsForTest lists op_id for every state_ops row in id order.
func (h *Handlers) StateOpIDsForTest(ctx context.Context) ([]int64, error) {
	rows, err := h.db.QueryContext(ctx, `SELECT op_id FROM state_ops ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// SequencesForTest reads sqlite_sequence: every AUTOINCREMENT table that has
// handed out an id, and the highest one.
func (h *Handlers) SequencesForTest(ctx context.Context) (map[string]int64, error) {
	rows, err := h.db.QueryContext(ctx, `SELECT name, seq FROM sqlite_sequence`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	seqs := make(map[string]int64)
	for rows.Next() {
		var name string
		var seq int64
		if err := rows.Scan(&name, &seq); err != nil {
			return nil, err
		}
		seqs[name] = seq
	}
	return seqs, rows.Err()
}

// LoadedForTest reports how many worlds the app currently holds open.
func (a *App) LoadedForTest() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.runtimes)
}

// RegistryForTest exposes the registry so a test can inspect usage rows.
func (h *Handlers) RegistryForTest() *registry.Registry { return h.reg }

// WorldForTest is the world this handler serves.
func (h *Handlers) WorldForTest() registry.World { return h.worldInfo() }

// SetBudgetForTest changes the budget one world handler enforces.
func (h *Handlers) SetBudgetForTest(b registry.Budget) { h.budget = b }

// BeginRunForTest and EndRunForTest show a turn as running without calling a
// model, and AddRunMessageForTest moves its phase the way a finished round does.
func (h *Handlers) BeginRunForTest(origin string, authors []string) { h.beginRun(origin, authors) }

func (h *Handlers) EndRunForTest() { h.endRun(nil) }

func (h *Handlers) AddRunMessageForTest(message webmaster.Message) { h.addRunMessage(message) }

func (h *Handlers) SetRunningTurnForTest(id int64) { h.setRunningTurn(id) }

func (h *Handlers) RunningTurnIDForTest() int64 {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	if h.running == nil {
		return 0
	}
	return h.running.TurnID
}

// SetModelSemForTest replaces the model slot limiter for one test.
func (h *Handlers) SetModelSemForTest(sem chan struct{}) { h.modelSem = sem }

// SubscribersForTest counts the open streams on the world's hub.
func (h *Handlers) SubscribersForTest() int { return h.hub.subscriberCount() }

func (h *Handlers) RemoveInstructionForTest(text, author string) { h.removeWaiting(text, author) }

// ForgetAlertForTest clears the beacon's repeat window for one message, so a
// test can report the same error twice.
func (h *Handlers) ForgetAlertForTest(message string) {
	h.liveMu.Lock()
	for key := range h.alertSeen {
		if key.message == message {
			delete(h.alertSeen, key)
		}
	}
	h.liveMu.Unlock()
}

// ReopenForTest builds a second runtime over the same world database, the way
// a request after an idle unload does. The caller closes the first runtime.
func (h *Handlers) ReopenForTest() *Handlers {
	return New(Deps{
		Logger:   h.logger,
		Registry: h.reg,
		World:    h.worldInfo(),
		DB:       h.db,
		Queries:  h.queries,
		Runner:   h.runner,
		Config:   h.cfg,
		Budget:   h.budget,
		ModelSem: h.modelSem,
	})
}

// SetAlertBeforeInsertHookForTest pauses a beacon after it chooses the page
// for its report and before it stores it, so a test can start a reset. Nil
// clears the hook.
func SetAlertBeforeInsertHookForTest(hook func()) { alertBeforeInsert = hook }

// DailyRepairCapForTest is how many automatic repairs one world may start a
// day.
func DailyRepairCapForTest() int { return autoRepairDailyCap }

// DrainPendingForTest takes the queued posts the way the worker does just
// before it starts their turn, and leaves the turn unstarted.
func (h *Handlers) DrainPendingForTest() { h.drainPending() }

// SetDraftForTest shows a round as being written, the way a streaming model
// call does.
func (h *Handlers) SetDraftForTest(draft webmaster.Draft) { h.setDraft(draft) }

// DraftSubscribersForTest counts the open streams that listen for drafts.
func (h *Handlers) DraftSubscribersForTest() int {
	h.hub.mu.Lock()
	defer h.hub.mu.Unlock()
	n := 0
	for sub := range h.hub.subs {
		if sub.want&topicDraft != 0 {
			n++
		}
	}
	return n
}

// SetChangesetTimeoutForTest shortens the turn timeout for one test.
func SetChangesetTimeoutForTest(d time.Duration) func() {
	old := changesetTimeout
	changesetTimeout = d
	return func() { changesetTimeout = old }
}

// IdleForTest reports that nothing is queued or running.
func (h *Handlers) IdleForTest() bool { return !h.hasWork() }

// SetBeforeRoomLoadForTest pauses a reserved turn before it reads the room.
func SetBeforeRoomLoadForTest(fn func(int64)) func() {
	old := beforeRoomLoad
	beforeRoomLoad = fn
	return func() { beforeRoomLoad = old }
}

// LockChangesetsForTest holds the changeset lock, as a running turn does, and
// returns the release.
func (h *Handlers) LockChangesetsForTest() (release func()) {
	h.mu.Lock()
	return h.mu.Unlock
}

// QueuePostsIfIdleForTest is a player retry of the failed turn failedID.
func (h *Handlers) QueuePostsIfIdleForTest(
	ctx context.Context,
	failedID int64,
	posts ...sqlc.Post,
) bool {
	return h.queuePostsIfIdle(ctx, failedID, posts...)
}

// HasWorkForTest reports a turn running, queued or waiting.
func (h *Handlers) HasWorkForTest() bool { return h.hasWork() }

// LockPostStatsForTest holds a world's post stats lock until the returned
// unlock runs, so tests can delay its recount. Unlocking twice is fine.
func LockPostStatsForTest(worldID string) func() {
	mu := postStatsLock(worldID)
	mu.Lock()
	var once sync.Once
	return func() { once.Do(mu.Unlock) }
}

// Registry is the registry a test world resolves names in.
func (h *Handlers) Registry() *registry.Registry { return h.reg }
