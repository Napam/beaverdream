package handlers

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/web/pages"
)

// attachWorldHealth adds the cached health to the lobby's worlds and orders
// them: error first, then open alerts, then newest last turn, then slug. A
// world with no row keeps the zero health, so a fresh install renders.
func (a *App) attachWorldHealth(
	ctx context.Context,
	worlds []pages.AppWorld,
) []pages.AppWorld {
	limits, _ := effectiveLimits(ctx, a.reg, a.cfg.Config, a.logger)
	for i := range worlds {
		worlds[i].PageLimit = limits.PageBytes
	}
	if a.reg != nil && len(worlds) > 0 {
		ids := make([]string, len(worlds))
		for i, world := range worlds {
			ids[i] = world.ID
		}
		health, err := a.reg.GetWorldHealth(ctx, ids)
		if err != nil {
			a.logger.Error("Failed to read world health", slog.Any("error", err))
		} else {
			for i := range worlds {
				row, ok := health[worlds[i].ID]
				if !ok {
					continue
				}
				worlds[i].HealthKnown = true
				worlds[i].LastTurnAt = row.LastTurnAt
				worlds[i].LastStatus = row.LastStatus
				worlds[i].PageBytes = row.PageBytes
				worlds[i].Alerts = row.Alerts
			}
		}
	}
	sort.SliceStable(worlds, func(i, j int) bool {
		left, right := worlds[i], worlds[j]
		if left.HealthRank() != right.HealthRank() {
			return left.HealthRank() < right.HealthRank()
		}
		if !left.LastTurnAt.Equal(right.LastTurnAt) {
			return left.LastTurnAt.After(right.LastTurnAt)
		}
		return left.Slug < right.Slug
	})
	return worlds
}

// recordWorldHealth writes the lobby's cached row after a turn. It is best
// effort: a failed cache write is logged and never changes the request.
func (h *Handlers) recordWorldHealth(
	ctx context.Context,
	status string,
	pageBytes int,
	resetAlerts bool,
) {
	if h.reg == nil {
		return
	}
	world := h.worldInfo()
	if world.ID == "" {
		return
	}
	err := h.reg.SetWorldHealth(ctx, registry.WorldHealth{
		WorldID:    world.ID,
		LastTurnAt: time.Now().UTC(),
		LastStatus: status,
		PageBytes:  max(pageBytes, 0),
		KeepAlerts: !resetAlerts,
	})
	if err != nil {
		h.logger.Warn("Failed to record world health",
			slog.String("world_id", world.ID),
			slog.Any("error", err),
		)
	}
}

// postStatsLocks holds one *sync.Mutex per world id. It orders a world's
// recounts, so a slower recount cannot overwrite a newer one, while different
// worlds recount at the same time.
var postStatsLocks sync.Map

// postStatsLock is the lock of one world's post stats recount.
func postStatsLock(worldID string) *sync.Mutex {
	lock, _ := postStatsLocks.LoadOrStore(worldID, &sync.Mutex{})
	mu, _ := lock.(*sync.Mutex)
	return mu
}

// lobbyCacheTimeout bounds one background write to the lobby caches, so a
// stuck registry cannot hold a closing world forever.
const lobbyCacheTimeout = 10 * time.Second

// recordPostStatsLater recounts this world's posts in the background, after a
// post is stored, so the post does not wait on the count or the registry.
// Close waits for it, so it never reads a closed world file. A recount that
// fails or never runs is repaired by the recount at the next start.
func (h *Handlers) recordPostStatsLater() {
	h.workerWG.Add(1)
	go func() {
		defer h.workerWG.Done()
		h.recordPostStats()
	}()
}

// recordPostStats recounts this world's posts and stores them for the lobby.
// It has its own bounded context, so a client that leaves cannot cancel it.
// It is best effort: a failure is logged.
func (h *Handlers) recordPostStats() {
	if h.reg == nil {
		return
	}
	world := h.worldInfo()
	if world.ID == "" {
		return
	}
	mu := postStatsLock(world.ID)
	mu.Lock()
	defer mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), lobbyCacheTimeout)
	defer cancel()
	stats, err := readPostStats(ctx, h.db)
	if err == nil {
		stats.WorldID = world.ID
		err = h.reg.SetWorldPostStats(ctx, stats)
	}
	if err != nil {
		h.logger.Warn("Failed to record post stats",
			slog.String("world_id", world.ID),
			slog.Any("error", err),
		)
	}
}

// readPostStats counts a world file's posts and reads the newest post time.
// Replies are not posts.
func readPostStats(ctx context.Context, db *sql.DB) (registry.WorldPostStats, error) {
	var (
		stats    registry.WorldPostStats
		lastPost string
	)
	err := db.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(MAX(created_at), '') FROM turns WHERE kind = 'post'`,
	).Scan(&stats.PostCount, &lastPost)
	if err != nil {
		return stats, err
	}
	if lastPost != "" {
		if stats.LastPostAt, err = registry.ParseTimestamp(lastPost); err != nil {
			return stats, err
		}
	}
	return stats, nil
}

// RecountWorldPostStats recounts the post stats of every ready world from its
// file at startup. Posts recount in the background, so a crash or a failed
// registry write can leave a row stale; this pass repairs it. Each world costs
// one open and one indexed count.
func (a *App) RecountWorldPostStats(ctx context.Context) {
	if a == nil || a.reg == nil || a.worlds == nil {
		return
	}
	start := time.Now()
	worlds, err := a.reg.ListReadyWorlds(ctx)
	if err != nil {
		a.logger.Error("Failed to list worlds for the post stats recount", slog.Any("error", err))
		return
	}
	filled, skipped := 0, 0
	for _, world := range worlds {
		if err := a.recountOneWorldPostStats(ctx, world); err != nil {
			skipped++
			a.logger.Warn("Skipped a world in the post stats recount",
				slog.String("world_id", world.ID),
				slog.String("slug", world.Slug),
				slog.Any("error", err),
			)
			continue
		}
		filled++
	}
	a.logger.Info("Recounted world post stats",
		slog.Int("worlds", filled),
		slog.Int("skipped", skipped),
		slog.Duration("elapsed", time.Since(start)),
	)
}

func (a *App) recountOneWorldPostStats(ctx context.Context, world registry.World) error {
	handle, err := a.worlds.Open(ctx, world.ID)
	if err != nil {
		return err
	}
	defer func() { _ = handle.Close() }()
	stats, err := readPostStats(ctx, handle.DB)
	if err != nil {
		return err
	}
	stats.WorldID = world.ID
	return a.reg.SetWorldPostStats(ctx, stats)
}

// BackfillWorldHealth fills the lobby cache for ready worlds that have no row
// yet. It is the one place other than a finished turn that reads a world file
// for the lobby: each world is opened, its newest version and last turn are
// read, and the row is written. A world that is already open is fine, since a
// second connection only reads; a world that fails to open is skipped and
// logged, never fatal.
func (a *App) BackfillWorldHealth(ctx context.Context) {
	if a == nil || a.reg == nil || a.worlds == nil {
		return
	}
	start := time.Now()
	worlds, err := a.reg.ListReadyWorlds(ctx)
	if err != nil {
		a.logger.Error("Failed to list worlds for the health backfill", slog.Any("error", err))
		return
	}
	ids := make([]string, 0, len(worlds))
	for _, world := range worlds {
		ids = append(ids, world.ID)
	}
	health, err := a.reg.GetWorldHealth(ctx, ids)
	if err != nil {
		a.logger.Error("Failed to read world health", slog.Any("error", err))
		return
	}
	filled, skipped := 0, 0
	for _, world := range worlds {
		if _, ok := health[world.ID]; ok {
			continue
		}
		if err := a.backfillOneWorldHealth(ctx, world); err != nil {
			skipped++
			a.logger.Warn("Skipped a world in the health backfill",
				slog.String("world_id", world.ID),
				slog.String("slug", world.Slug),
				slog.Any("error", err),
			)
			continue
		}
		filled++
	}
	a.logger.Info("Backfilled world health",
		slog.Int("worlds", filled),
		slog.Int("skipped", skipped),
		slog.Duration("elapsed", time.Since(start)),
	)
}

// backfillOneWorldHealth reads one world's newest page size and last turn and
// stores them. It never keeps the handle open.
func (a *App) backfillOneWorldHealth(ctx context.Context, world registry.World) error {
	handle, err := a.worlds.Open(ctx, world.ID)
	if err != nil {
		return err
	}
	defer func() { _ = handle.Close() }()
	health, err := readWorldHealth(ctx, handle.DB)
	if err != nil {
		return err
	}
	health.WorldID = world.ID
	return a.reg.SetWorldHealth(ctx, health)
}

// readWorldHealth reads a world file's newest page size and its last turn,
// preferring the last changeset. A world with no turns has a zero last turn.
func readWorldHealth(ctx context.Context, db *sql.DB) (registry.WorldHealth, error) {
	var health registry.WorldHealth
	err := db.QueryRowContext(ctx,
		`SELECT length(css) + length(html) FROM site_versions ORDER BY id DESC LIMIT 1`,
	).Scan(&health.PageBytes)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return health, err
	}
	var lastTurn string
	err = db.QueryRowContext(ctx,
		`SELECT created_at, status FROM turns
		 ORDER BY (kind = 'changeset') DESC, id DESC
		 LIMIT 1`,
	).Scan(&lastTurn, &health.LastStatus)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return health, err
	}
	if lastTurn != "" {
		if health.LastTurnAt, err = registry.ParseTimestamp(lastTurn); err != nil {
			return health, err
		}
	}
	return health, nil
}
