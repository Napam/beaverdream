package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// WorldUpvotes is one world's vote tally as one account sees it.
type WorldUpvotes struct {
	Count int
	// Mine is true when the reading account has voted for the world.
	Mine bool
}

// WorldPostStats is the lobby's cached post count and newest post time for
// one world. The world file is the source of truth: the app rewrites the row
// from it after each post and each reset, and fills missing rows at startup.
type WorldPostStats struct {
	WorldID   string
	PostCount int
	// LastPostAt is zero when the world has no posts.
	LastPostAt time.Time
}

// WorldCreator names the account that created a world, for any signed-in
// reader.
type WorldCreator struct {
	DisplayName string
	// Username is the account's first password login, '' when it has none.
	Username string
}

// SetWorldUpvote records or removes one account's vote for a world. Voting
// twice or removing a vote that does not exist is a no-op. A missing world or
// account is ErrNotFound.
func (r *Registry) SetWorldUpvote(ctx context.Context, worldID, identityID string, up bool) error {
	if worldID == "" || identityID == "" {
		return fmt.Errorf("%w: world and identity are required", ErrInvalidInput)
	}
	if !up {
		if _, err := r.db.ExecContext(ctx,
			`DELETE FROM world_upvotes WHERE world_id = ? AND identity_id = ?`,
			worldID, identityID,
		); err != nil {
			return fmt.Errorf("remove world upvote: %w", err)
		}
		return nil
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO world_upvotes (world_id, identity_id, created_at)
		 VALUES (?, ?, ?)
		 ON CONFLICT (world_id, identity_id) DO NOTHING`,
		worldID, identityID, r.timestamp(),
	)
	if isForeignKeyViolation(err) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("add world upvote: %w", err)
	}
	return nil
}

// GetWorldUpvotes reads the vote count of several worlds and whether
// identityID voted for each. A world with no votes is absent from the map.
func (r *Registry) GetWorldUpvotes(
	ctx context.Context,
	ids []string,
	identityID string,
) (map[string]WorldUpvotes, error) {
	upvotes := make(map[string]WorldUpvotes, len(ids))
	if len(ids) == 0 {
		return upvotes, nil
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT world_id, COUNT(*), COALESCE(MAX(identity_id = ?), 0)
		 FROM world_upvotes WHERE world_id IN (SELECT value FROM json_each(?))
		 GROUP BY world_id`,
		identityID, idList(ids),
	)
	if err != nil {
		return nil, fmt.Errorf("read world upvotes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			worldID string
			row     WorldUpvotes
		)
		if err := rows.Scan(&worldID, &row.Count, &row.Mine); err != nil {
			return nil, err
		}
		upvotes[worldID] = row
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read world upvotes rows: %w", err)
	}
	return upvotes, nil
}

// SetWorldPostStats writes one world's cached post stats. It is best effort
// at the call sites, like SetWorldHealth.
func (r *Registry) SetWorldPostStats(ctx context.Context, stats WorldPostStats) error {
	if stats.WorldID == "" {
		return fmt.Errorf("%w: world id is required", ErrInvalidInput)
	}
	lastPost := ""
	if !stats.LastPostAt.IsZero() {
		lastPost = FormatTimestamp(stats.LastPostAt)
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO world_post_stats (world_id, post_count, last_post_at, updated_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT (world_id) DO UPDATE SET
		   post_count = excluded.post_count,
		   last_post_at = excluded.last_post_at,
		   updated_at = excluded.updated_at`,
		stats.WorldID, stats.PostCount, lastPost, r.timestamp(),
	)
	if err != nil {
		return fmt.Errorf("write world post stats: %w", err)
	}
	return nil
}

// GetWorldPostStats reads the cached post stats of several worlds. A world
// with no row is absent from the map: its stats are unknown.
func (r *Registry) GetWorldPostStats(
	ctx context.Context,
	ids []string,
) (map[string]WorldPostStats, error) {
	stats := make(map[string]WorldPostStats, len(ids))
	if len(ids) == 0 {
		return stats, nil
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT world_id, post_count, last_post_at
		 FROM world_post_stats WHERE world_id IN (SELECT value FROM json_each(?))`,
		idList(ids),
	)
	if err != nil {
		return nil, fmt.Errorf("read world post stats: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			row      WorldPostStats
			lastPost string
		)
		if err := rows.Scan(&row.WorldID, &row.PostCount, &lastPost); err != nil {
			return nil, err
		}
		if lastPost != "" {
			if row.LastPostAt, err = scanTime(lastPost); err != nil {
				return nil, err
			}
		}
		stats[row.WorldID] = row
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read world post stats rows: %w", err)
	}
	return stats, nil
}

// GetWorldCreators names the creator of several worlds. Any signed-in reader
// may call it. A world whose creator is unset, deleted or disabled is absent
// from the map, so the caller shows its own fallback.
func (r *Registry) GetWorldCreators(
	ctx context.Context,
	ids []string,
) (map[string]WorldCreator, error) {
	creators := make(map[string]WorldCreator, len(ids))
	if len(ids) == 0 {
		return creators, nil
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT w.id, i.display_name, COALESCE((
		   SELECT l.external_id FROM logins l
		   WHERE l.identity_id = i.id AND l.source = 'password'
		   ORDER BY l.created_at, l.id LIMIT 1
		 ), '')
		 FROM worlds w JOIN identities i ON i.id = w.created_by
		 WHERE w.id IN (SELECT value FROM json_each(?)) AND i.disabled_at IS NULL`,
		idList(ids),
	)
	if err != nil {
		return nil, fmt.Errorf("read world creators: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			worldID string
			row     WorldCreator
		)
		if err := rows.Scan(&worldID, &row.DisplayName, &row.Username); err != nil {
			return nil, err
		}
		creators[worldID] = row
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read world creators rows: %w", err)
	}
	return creators, nil
}

// idList encodes ids as one JSON array parameter for json_each, so a list of
// any length binds one SQL variable.
func idList(ids []string) string {
	data, _ := json.Marshal(ids)
	return string(data)
}

func isForeignKeyViolation(err error) bool {
	if err == nil {
		return false
	}
	var sqliteErr interface{ Code() int }
	// SQLITE_CONSTRAINT_FOREIGNKEY is 787.
	if errors.As(err, &sqliteErr) && sqliteErr.Code() == 787 {
		return true
	}
	return strings.Contains(err.Error(), "FOREIGN KEY constraint failed")
}
