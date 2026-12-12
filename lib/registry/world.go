package registry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// World statuses. creating and deleting are recoverable: a start finishes or
// removes them.
const (
	WorldCreating = "creating"
	WorldReady    = "ready"
	WorldDeleting = "deleting"
)

// World is one row of the world index. The file path is derived from ID under
// WORLDS_DIR and is never stored, so a slug never touches the filesystem.
type World struct {
	ID        string
	Slug      string
	Status    string
	CreatedBy string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// WorldHealth is the lobby's cached view of one world: its last turn, the
// current page size and the browser errors still open against it. The world
// file remains the source of truth; a missing row means nothing has been
// recorded yet and reads as a zero value.
type WorldHealth struct {
	WorldID string
	// LastTurnAt is zero before the world's first turn.
	LastTurnAt time.Time
	// LastStatus is the last turn's status: changed, kept, silent, error,
	// alert, or empty for a server event.
	LastStatus string
	PageBytes  int
	Alerts     int
	UpdatedAt  time.Time
	// KeepAlerts leaves the stored alert count alone on an upsert. A turn
	// that did not change the page does not clear the alerts against it.
	KeepAlerts bool
}

// CreateWorldRecord inserts a world in the creating state. The worlds package
// is the normal caller: it creates the file and flips the row to ready.
func (r *Registry) CreateWorldRecord(
	ctx context.Context,
	id, slug, createdBy string,
) (*World, error) {
	if id == "" || slug == "" {
		return nil, fmt.Errorf("%w: world id and slug are required", ErrInvalidInput)
	}
	nowTime := r.now().UTC()
	now := FormatTimestamp(nowTime)
	var creator any
	if createdBy != "" {
		creator = createdBy
	}
	if _, err := r.db.ExecContext(ctx,
		`INSERT INTO worlds (id, slug, status, created_by, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		id, slug, WorldCreating, creator, now, now,
	); err != nil {
		if isUniqueViolation(err) {
			return nil, ErrWorldExists
		}
		return nil, fmt.Errorf("insert world: %w", err)
	}
	return &World{
		ID:        id,
		Slug:      slug,
		Status:    WorldCreating,
		CreatedBy: createdBy,
		CreatedAt: nowTime,
		UpdatedAt: nowTime,
	}, nil
}

// SetWorldStatus moves one world row and touches updated_at.
func (r *Registry) SetWorldStatus(ctx context.Context, id, status string) error {
	switch status {
	case WorldCreating, WorldReady, WorldDeleting:
	default:
		return fmt.Errorf("%w: bad world status %q", ErrInvalidInput, status)
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE worlds SET status = ?, updated_at = ? WHERE id = ?`,
		status, r.timestamp(), id,
	)
	if err != nil {
		return fmt.Errorf("set world status: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("set world status rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// RenameWorld changes a world's slug. The id and the file never move, so its
// posts, versions, state and play sessions survive; only the URL changes.
func (r *Registry) RenameWorld(ctx context.Context, id, slug string) error {
	if slug == "" {
		return fmt.Errorf("%w: world slug is required", ErrInvalidInput)
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE worlds SET slug = ?, updated_at = ? WHERE id = ?`,
		slug, r.timestamp(), id,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrWorldExists
		}
		return fmt.Errorf("rename world: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rename world rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteWorldRecord removes the index row.
func (r *Registry) DeleteWorldRecord(ctx context.Context, id string) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM worlds WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete world record: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete world record rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// GetWorld reads one world row.
func (r *Registry) GetWorld(ctx context.Context, id string) (*World, error) {
	world, err := scanWorld(r.db.QueryRowContext(ctx,
		`SELECT id, slug, status, COALESCE(created_by, ''), created_at, updated_at
		 FROM worlds WHERE id = ?`,
		id,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read world: %w", err)
	}
	return world, nil
}

// GetWorldBySlug reads one world row by its unique slug.
func (r *Registry) GetWorldBySlug(ctx context.Context, slug string) (*World, error) {
	world, err := scanWorld(r.db.QueryRowContext(ctx,
		`SELECT id, slug, status, COALESCE(created_by, ''), created_at, updated_at
		 FROM worlds WHERE slug = ?`,
		slug,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read world by slug: %w", err)
	}
	return world, nil
}

// ListWorlds returns every world, ready or not, newest first.
func (r *Registry) ListWorlds(ctx context.Context) ([]World, error) {
	return r.listWorlds(ctx,
		`SELECT id, slug, status, COALESCE(created_by, ''), created_at, updated_at
		 FROM worlds ORDER BY created_at DESC, id DESC`,
	)
}

// ListReadyWorlds is the lobby list.
func (r *Registry) ListReadyWorlds(ctx context.Context) ([]World, error) {
	return r.listWorlds(ctx,
		`SELECT id, slug, status, COALESCE(created_by, ''), created_at, updated_at
		 FROM worlds WHERE status = 'ready'
		 ORDER BY created_at ASC, id ASC`,
	)
}

// WorldsWithStatus is the recovery list.
func (r *Registry) WorldsWithStatus(ctx context.Context, status string) ([]World, error) {
	return r.listWorlds(ctx,
		`SELECT id, slug, status, COALESCE(created_by, ''), created_at, updated_at
		 FROM worlds WHERE status = ?
		 ORDER BY created_at ASC, id ASC`,
		status,
	)
}

func (r *Registry) listWorlds(
	ctx context.Context,
	query string,
	args ...any,
) ([]World, error) {
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list worlds: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var worlds []World
	for rows.Next() {
		world, err := scanWorld(rows)
		if err != nil {
			return nil, err
		}
		worlds = append(worlds, *world)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list worlds rows: %w", err)
	}
	return worlds, nil
}

func scanWorld(row rowScanner) (*World, error) {
	var (
		world     World
		createdAt string
		updatedAt string
	)
	if err := row.Scan(
		&world.ID, &world.Slug, &world.Status, &world.CreatedBy,
		&createdAt, &updatedAt,
	); err != nil {
		return nil, err
	}
	t, err := scanTime(createdAt)
	if err != nil {
		return nil, err
	}
	world.CreatedAt = t
	t, err = scanTime(updatedAt)
	if err != nil {
		return nil, err
	}
	world.UpdatedAt = t
	return &world, nil
}

// GetWorldHealth reads the cached health of several worlds in one query. A
// world with no row is absent from the map, so callers treat it as unknown.
func (r *Registry) GetWorldHealth(
	ctx context.Context,
	ids []string,
) (map[string]WorldHealth, error) {
	health := make(map[string]WorldHealth, len(ids))
	if len(ids) == 0 {
		return health, nil
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT world_id, last_turn_at, last_status, page_bytes, alerts, updated_at
		 FROM world_health WHERE world_id IN (SELECT value FROM json_each(?))`,
		idList(ids),
	)
	if err != nil {
		return nil, fmt.Errorf("read world health: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			row       WorldHealth
			lastTurn  string
			updatedAt string
		)
		if err := rows.Scan(
			&row.WorldID, &lastTurn, &row.LastStatus, &row.PageBytes,
			&row.Alerts, &updatedAt,
		); err != nil {
			return nil, err
		}
		if lastTurn != "" {
			if row.LastTurnAt, err = scanTime(lastTurn); err != nil {
				return nil, err
			}
		}
		if row.UpdatedAt, err = scanTime(updatedAt); err != nil {
			return nil, err
		}
		health[row.WorldID] = row
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read world health rows: %w", err)
	}
	return health, nil
}

// SetWorldHealth writes one world's cached health. It is best effort at the
// call sites: a lobby cache must never fail a request that changed a world.
func (r *Registry) SetWorldHealth(ctx context.Context, health WorldHealth) error {
	if health.WorldID == "" {
		return fmt.Errorf("%w: world id is required", ErrInvalidInput)
	}
	return r.writeWorldHealth(ctx, r.db, health)
}

// RefreshWorldHealth rewrites one world's health row, creating it if needed,
// from what read finds in the world file. read runs inside a registry write
// transaction, so any other health write lands wholly before it or after it.
// A turn stores itself in the world file before it writes its health, so a
// turn that wrote first is already in what read sees, and the row always
// matches the file. The rewrite clears the alerts.
func (r *Registry) RefreshWorldHealth(
	ctx context.Context,
	worldID string,
	read func(context.Context) (WorldHealth, error),
) error {
	if worldID == "" {
		return fmt.Errorf("%w: world id is required", ErrInvalidInput)
	}
	// The registry opens every transaction immediate, so this waits for the
	// write lock before read runs.
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("refresh world health: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	health, err := read(ctx)
	if err != nil {
		return fmt.Errorf("refresh world health: %w", err)
	}
	health.WorldID = worldID
	health.Alerts = 0
	health.KeepAlerts = false
	if err := r.writeWorldHealth(ctx, tx, health); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("refresh world health: %w", err)
	}
	return nil
}

func (r *Registry) writeWorldHealth(
	ctx context.Context,
	db interface {
		ExecContext(context.Context, string, ...any) (sql.Result, error)
	},
	health WorldHealth,
) error {
	lastTurn := ""
	if !health.LastTurnAt.IsZero() {
		lastTurn = FormatTimestamp(health.LastTurnAt)
	}
	_, err := db.ExecContext(ctx,
		`INSERT INTO world_health
		   (world_id, last_turn_at, last_status, page_bytes, alerts, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(world_id) DO UPDATE SET
		   last_turn_at = excluded.last_turn_at,
		   last_status = excluded.last_status,
		   page_bytes = excluded.page_bytes,
		   alerts = CASE WHEN ? THEN world_health.alerts ELSE excluded.alerts END,
		   updated_at = excluded.updated_at`,
		health.WorldID, lastTurn, health.LastStatus, health.PageBytes,
		health.Alerts, r.timestamp(), health.KeepAlerts,
	)
	if err != nil {
		return fmt.Errorf("write world health: %w", err)
	}
	return nil
}

// BumpWorldAlerts counts one browser error against a world. An alert is
// not a turn, so on an existing row it moves neither the last turn time nor
// its status: the lobby clock stays when the last changeset finished, and
// the alert shows only in the count. It inserts the row when the world has
// none yet.
func (r *Registry) BumpWorldAlerts(ctx context.Context, id string) error {
	if id == "" {
		return fmt.Errorf("%w: world id is required", ErrInvalidInput)
	}
	now := r.timestamp()
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO world_health
		   (world_id, last_turn_at, last_status, alerts, updated_at)
		 VALUES (?, ?, 'alert', 1, ?)
		 ON CONFLICT(world_id) DO UPDATE SET
		   alerts = world_health.alerts + 1,
		   updated_at = excluded.updated_at`,
		id, now, now,
	)
	if err != nil {
		return fmt.Errorf("bump world alerts: %w", err)
	}
	return nil
}
