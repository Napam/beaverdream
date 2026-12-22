package handlers

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/webmaster"
)

// Config holds the environment knobs one world's handlers enforce.
type Config struct {
	// AppPort and AppURL locate the management plane for world links. Empty
	// AppURL derives the origin from the request's host and AppPort.
	AppPort string
	AppURL  string
	// AppSessionTTL and PlaySessionTTL are the cookie lifetimes. Zero means a
	// browser-session cookie.
	AppSessionTTL  time.Duration
	PlaySessionTTL time.Duration
	// PlayPort and PlayURL locate the world for the admin panel.
	PlayPort string
	PlayURL  string
	// SecureCookies makes every session cookie Secure and names them with the
	// __Host- prefix. It is decided once at startup and never from a request.
	SecureCookies bool
	// CompactAfterTokens is the estimated whole-prompt size that triggers
	// compaction when no admin setting exists. Zero uses
	// webmaster.CompactAfterTokens.
	CompactAfterTokens int
	// CompactAfterTurns is the turn-count backstop for very short turns.
	// Zero uses the default.
	CompactAfterTurns int
	// TurnMaxRounds and MaxOutputTokens are the env defaults for a turn's
	// rounds and output cap when no admin setting exists. Zero falls back to
	// the runner's rounds and webmaster.DefaultMaxOutputTokens.
	TurnMaxRounds   int
	MaxOutputTokens int
	// ReasoningEffort is the env default effort. ReasoningEffortSet marks it
	// as configured (main always sets it, possibly empty); without it a
	// handler falls back to the runner's effort.
	ReasoningEffort    string
	ReasoningEffortSet bool
	// DatastarSrc is the script path the world loads Datastar from, content
	// hashed in production. Empty uses webmaster.DatastarPath.
	DatastarSrc string
	// ThreeSrc is the path the import map gives "three", content hashed in
	// production. Empty uses webmaster.ThreePath.
	ThreeSrc string
	// ThreeAddonsSrc is the path the import map gives "three/addons". Empty
	// uses webmaster.ThreeAddonsPath.
	ThreeAddonsSrc string
	// ZzfxSrc is the path the import map gives "zzfx". Empty uses
	// webmaster.ZzfxPath.
	ZzfxSrc string
	// DisableAlertRepairs keeps the browser error log without starting repairs.
	DisableAlertRepairs bool
}

// Deps is everything one world's handlers need. The world is already open and
// migrated when New is called.
type Deps struct {
	Logger   *slog.Logger
	Registry *registry.Registry
	World    registry.World
	DB       *sql.DB
	Queries  *sqlc.Queries
	Runner   *webmaster.ChangesetRunner
	Config   Config
	Budget   registry.Budget
	// ModelSem caps model turns across every loaded world. Nil means no cap.
	ModelSem chan struct{}
}

// Handlers serves the world and the admin panel.
type Handlers struct {
	logger *slog.Logger
	reg    *registry.Registry
	// world is the row this runtime serves. It is an atomic pointer because a
	// rename swaps the slug while requests and streams keep using the runtime.
	world   atomic.Pointer[registry.World]
	db      *sql.DB
	queries *sqlc.Queries
	runner  *webmaster.ChangesetRunner
	cfg     Config
	budget  registry.Budget
	// modelSem is the instance-wide model turn limiter shared by every world.
	modelSem chan struct{}

	// hub tells the open pages' live streams what changed. Every write to
	// the world publishes; the streams do the reading.
	hub *hub

	// presence is the play-page roster and its open streams. Admin and
	// progress streams are never part of it.
	presence presence

	// mu serializes changesets. One process, one site: a second changeset
	// waiting beats two of them writing versions over each other.
	mu sync.Mutex

	// stateMu serializes shared-state writes, so two clicks cannot read the
	// same counter and write the same next value.
	stateMu sync.Mutex

	// journalClears counts admin clears of a journal key. A stream that has
	// seen fewer tells its page to read its feeds again, because a clear can
	// leave the newest row id where it was and the page would never notice.
	journalClears atomic.Int64
	// holdingsGen counts writes to state_holdings; holders caches the top
	// lists for one generation.
	holdingsGen atomic.Int64
	holders     holdersCache

	// The worker coalesces posts that arrive while a changeset is running, so
	// a burst becomes one rewrite instead of a queue of them.
	liveMu  sync.Mutex
	version int64
	pending []sqlc.Post
	// draining counts posts the worker has taken from pending and not yet
	// started a turn for, so the queue never reads empty in that gap.
	draining int
	// waiting holds the admin instructions that have been sent and are
	// waiting for the changeset lock, so the panel can show them queued.
	waiting     []waitingInstruction
	running     *runState
	lastError   string
	lastStateAt map[string]time.Time
	// now is the clock of visitor ops, income and the holding reads. Tests
	// replace it.
	now func() time.Time
	// stateCooldown is the gap between one browser's writes to one key.
	stateCooldown time.Duration
	journalBucket map[string]*journalBucket
	// journalNames caches the display names journal rows carry.
	journalNamesMu sync.Mutex
	journalNames   map[string]journalNameEntry
	// alertSeen collapses repeated browser errors from one visitor into one
	// event each.
	alertSeen map[alertKey]time.Time
	// pendingRepair is the automatic repair the worker will run when the page
	// it was reported against is still current. The database holds the
	// once-per-page rule; this is only the handoff to the worker.
	pendingRepair *alertRepair
	// resetGen counts world resets. A repair queued before a reset carries the
	// generation it saw, so an id the reset reused cannot revive it.
	resetGen atomic.Int64
	// resetMu separates a reset from the beacon's page read and report
	// insert. Reset takes the write side; a beacon takes a read lock, so the
	// page it binds cannot be reset under it.
	resetMu sync.RWMutex
	// draftQueued is true while a draft publish waits out draftEvery.
	draftQueued bool
	// cancelRun stops the model call in flight; stopped counts the resets
	// that have not finished yet, so overlapping resets keep work paused.
	// Both guarded by liveMu.
	cancelRun context.CancelCauseFunc
	stopped   int
	wake      chan struct{}
	stop      chan struct{}
	closeOnce sync.Once
	workerWG  sync.WaitGroup

	compactAfterTurns int
	// pageOverBudget makes the "page alone is too big" log fire once per
	// stretch. Guarded by mu.
	pageOverBudget bool
}

// worldInfo returns the registry row this runtime serves. Callers read it per
// request, never cache it, because a rename replaces it.
func (h *Handlers) worldInfo() registry.World {
	if w := h.world.Load(); w != nil {
		return *w
	}
	return registry.World{}
}

// setWorld replaces the row the runtime serves. A rename uses it so open
// requests and streams see the new slug without dropping queued work.
func (h *Handlers) setWorld(w registry.World) {
	h.world.Store(&w)
}

// New wires one world's handlers.
func New(d Deps) *Handlers {
	h := &Handlers{
		logger:        d.Logger,
		reg:           d.Registry,
		db:            d.DB,
		queries:       d.Queries,
		runner:        d.Runner,
		cfg:           d.Config,
		budget:        d.Budget,
		modelSem:      d.ModelSem,
		hub:           newHub(),
		lastStateAt:   make(map[string]time.Time),
		stateCooldown: stateCooldown,
		now:           time.Now,
		journalBucket: make(map[string]*journalBucket),
		alertSeen:     make(map[alertKey]time.Time),
		wake:          make(chan struct{}, 1),
		stop:          make(chan struct{}),

		compactAfterTurns: d.Config.CompactAfterTurns,
	}
	h.setWorld(d.World)

	if h.cfg.AppPort == "" {
		h.cfg.AppPort = "6930"
	}
	if h.cfg.PlayPort == "" {
		h.cfg.PlayPort = "6932"
	}
	if h.compactAfterTurns <= 0 {
		h.compactAfterTurns = defaultCompactAfterTurns
	}
	if site, err := d.Queries.CurrentSite(context.Background()); err == nil {
		h.version = site.ID
	}
	// A turn that was running when the process died never finished. Mark it
	// so it cannot be read back as something the webmaster said.
	if err := d.Queries.FailRunningTurns(context.Background()); err != nil {
		d.Logger.Error("Failed to close interrupted turns", slog.Any("error", err))
	}
	d.Runner.OnRound = h.setRunningRound
	d.Runner.OnRoundDone = h.logRoundDone
	d.Runner.OnDraft = h.setDraft
	d.Runner.OnMessage = h.addRunMessage
	d.Runner.OnSay = h.say
	h.workerWG.Add(1)
	go func() {
		defer h.workerWG.Done()
		h.worker()
	}()
	return h
}

// Close stops the background workers, cancels a turn in flight, and waits for
// them to finish. Tests call it; the server can too.
func (h *Handlers) Close() {
	h.closeOnce.Do(func() {
		close(h.stop)
		h.stopWork(errWorldClosed)
		h.workerWG.Wait()
	})
}

// siteWithShared attaches the model-declared shared state and journal to a
// version before it is rendered or sent to the model.
func (h *Handlers) siteWithShared(ctx context.Context, row sqlc.SiteVersion) webmaster.Site {
	site := siteFromRow(row)
	site.Journal = h.journalState(ctx, row.JournalSchema)
	schema := parseStateSchema(row.StateSchema)
	if len(schema) == 0 {
		return site
	}

	rows, err := h.queries.ListSharedState(ctx)
	if err != nil {
		h.logger.Error("Failed to load shared state", slog.Any("error", err))
		return site
	}
	site.Shared = stateValues(schema, rows)
	return site
}

// logRead logs a query that failed on a request's context, unless the client
// left first. A closed tab or a reload cancels its streams and reads, which is
// the page working as intended, not a server fault. A deadline still logs: no
// read has one today, and a slow query should stay visible if one is added.
func (h *Handlers) logRead(message string, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	h.logger.Error(message, slog.Any("error", err))
}

func truncate(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit])
}
