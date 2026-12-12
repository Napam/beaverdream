-- +goose Up
-- One upvote per account per world. Voting again or removing a missing vote
-- changes nothing. The vote goes with its world and with its account.
CREATE TABLE world_upvotes (
  world_id TEXT NOT NULL REFERENCES worlds (id) ON DELETE CASCADE,
  identity_id TEXT NOT NULL REFERENCES identities (id) ON DELETE CASCADE,
  created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
  PRIMARY KEY (world_id, identity_id)
);

CREATE INDEX world_upvotes_identity ON world_upvotes (identity_id);

-- The lobby's cached post count and last post time per world. Posts live in
-- the world files, which SQL cannot read, so this migration adds no rows: a
-- world without a row has unknown stats, and the app fills it from the world
-- file at startup. Each post and each reset rewrites the row.
CREATE TABLE world_post_stats (
  world_id TEXT PRIMARY KEY REFERENCES worlds (id) ON DELETE CASCADE,
  post_count INTEGER NOT NULL DEFAULT 0,
  -- created_at of the newest post, '' when the world has none.
  last_post_at TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

-- +goose Down
DROP TABLE IF EXISTS world_post_stats;

DROP INDEX IF EXISTS world_upvotes_identity;

DROP TABLE IF EXISTS world_upvotes;
