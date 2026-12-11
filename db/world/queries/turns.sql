-- name: CreatePost :one
INSERT INTO
  turns (kind, author, body)
VALUES
  ('post', ?, ?)
RETURNING
  id,
  author,
  body,
  created_at,
  kind;

-- name: CreateReply :one
-- Naps's words in the room: done's reply, written in its turn's finish
-- transaction so it takes the newest id, or a say while the turn runs.
INSERT INTO
  turns (kind, author, body)
VALUES
  ('reply', 'Naps', ?)
RETURNING
  id;

-- name: ListPosts :many
SELECT
  *
FROM
  posts
ORDER BY
  id ASC;

-- name: GetPost :one
SELECT
  *
FROM
  posts
WHERE
  id = ?;

-- name: LatestPostID :one
SELECT
  CAST(COALESCE(MAX(id), 0) AS INTEGER)
FROM
  posts;

-- name: ListRecentPosts :many
SELECT
  *
FROM
  posts
ORDER BY
  id DESC
LIMIT
  ?;

-- name: AddTurnTrigger :exec
INSERT INTO
  turn_triggers (turn_id, post_id)
VALUES
  (?, ?);

-- name: ListTriggerPosts :many
-- The posts a changeset was started to answer. Replies are the webmaster's
-- own words, never a trigger.
SELECT
  p.*
FROM
  posts p
  JOIN turn_triggers tt ON tt.post_id = p.id
WHERE
  tt.turn_id = ?
  AND p.kind = 'post'
ORDER BY
  p.id ASC;

-- name: TurnForPost :one
-- The newest changeset that was started to answer this post, or 0 when none
-- was. A retry copies its triggers, so a post can have several.
SELECT
  CAST(COALESCE(MAX(turn_id), 0) AS INTEGER)
FROM
  turn_triggers
WHERE
  post_id = ?;

-- name: ListPostsAfter :many
-- The posts an open page has not shown yet, newest first, the order the page
-- reads.
SELECT
  *
FROM
  posts
WHERE
  id > ?
ORDER BY
  id DESC
LIMIT
  ?;

-- name: CreateTurn :one
INSERT INTO
  turns (kind, author, body)
VALUES
  (?, ?, ?)
RETURNING
  *;

-- name: CreatePublishTurn :one
INSERT INTO
  turns (kind, author, body, notes)
VALUES
  ('publish', ?, ?, ?)
RETURNING
  id;

-- name: StartTurn :one
INSERT INTO
  turns (kind, author, body, status, notes, origin)
VALUES
  (
    ?,
    ?,
    ?,
    'running',
    COALESCE(
      (
        SELECT
          notes
        FROM
          turns
        WHERE
          kind IN ('changeset', 'publish')
          AND status != 'running'
        ORDER BY
          id DESC
        LIMIT
          1
      ),
      ''
    ),
    ?
  )
RETURNING
  *;

-- name: FinishTurn :exec
UPDATE turns
SET
  said = ?,
  changes = ?,
  notes = ?,
  status = ?,
  error_text = ?,
  messages = ?,
  duration_ms = ?
WHERE
  id = ?;

-- name: SaveRunningMessages :exec
-- The conversation so far of a turn still running, so a crash leaves the
-- prompt and the finished rounds for the admin. A finished turn is never
-- overwritten.
UPDATE turns
SET
  messages = ?
WHERE
  id = ?
  AND status = 'running';

-- name: FailTurn :exec
-- Close a turn that never reached its finish transaction without touching
-- notes. The row already inherited the previous notes at start, and keeps
-- the conversation saved while it ran.
UPDATE turns
SET
  status = 'error',
  error_text = ?
WHERE
  id = ?;

-- name: FailRunningTurns :exec
-- A restart leaves the turn that was running behind. It never finished, so it
-- must not look like a turn the model can read back. It keeps the
-- conversation saved while it ran, for the admin.
UPDATE turns
SET
  status = 'error',
  error_text = 'interrupted by a restart'
WHERE
  kind = 'changeset'
  AND status = 'running';

-- name: ListRoomLog :many
-- The conversation the webmaster reads back, after the compacted history and
-- before the turn it is answering. A finished failed turn stays, so a say it
-- posted has an outcome line; a running turn has no outcome yet.
SELECT
  t.id,
  t.kind,
  t.author,
  t.body,
  t.said,
  t.changes,
  t.status,
  v.id AS version_id
FROM
  turns t
  LEFT JOIN site_versions v ON v.turn_id = t.id
WHERE
  t.id > ?
  AND t.id < ?
  AND NOT (
    t.kind = 'changeset'
    AND t.status = 'running'
  )
ORDER BY
  t.id DESC
LIMIT
  ?;

-- name: CreateAlert :one
-- One browser error report, bound to the visitor who sent it, the version
-- their page declared, and the stamp that version had when the beacon was
-- accepted. A report with no version leaves the binding NULL and empty and can
-- never count as corroboration.
INSERT INTO
  turns (
    kind,
    author,
    body,
    identity_id,
    reported_version_id,
    reported_version_at
  )
VALUES
  ('alert', 'browser', ?, ?, ?, ?)
RETURNING
  *;

-- name: LatestAlert :one
-- The newest browser error report, for a test and the admin card.
SELECT
  *
FROM
  turns
WHERE
  kind = 'alert'
ORDER BY
  id DESC
LIMIT
  1;

-- name: CountAlertSenders :one
-- How many distinct visitors reported one message against one version. The
-- version stamp keeps a report bound to a replaced page out of the count after
-- a reset reuses the id. The repair needs two: one visitor's repeated reports
-- are one source.
SELECT
  COUNT(DISTINCT identity_id)
FROM
  turns
WHERE
  kind = 'alert'
  AND reported_version_id = ?
  AND reported_version_at = ?
  AND body = ?
  AND identity_id != '';

-- name: CountRepairsSince :one
-- How many automatic repairs started at or after one moment. The origin marks
-- a repair, never the author name.
SELECT
  COUNT(*)
FROM
  turns
WHERE
  kind = 'changeset'
  AND origin = 'alert'
  AND created_at >= ?;

-- name: VersionTurnOrigin :one
-- What started the turn that wrote one version, or empty for the seed.
SELECT
  COALESCE(t.origin, '')
FROM
  site_versions v
  LEFT JOIN turns t ON t.id = v.turn_id
WHERE
  v.id = ?;

-- name: ListAlertsSince :many
-- The browser error reports at or after one moment, oldest first. The admin
-- overview groups these to show what is open against the current page.
SELECT
  id,
  body,
  created_at
FROM
  turns
WHERE
  kind = 'alert'
  AND created_at >= ?
ORDER BY
  id ASC
LIMIT
  ?;

-- name: LatestNotes :one
SELECT
  notes
FROM
  turns
WHERE
  kind IN ('changeset', 'publish')
  AND status != 'running'
ORDER BY
  id DESC
LIMIT
  1;

-- name: ListChangesets :many
SELECT
  t.*,
  v.id AS version_id
FROM
  turns t
  LEFT JOIN site_versions v ON v.turn_id = t.id
WHERE
  t.kind = 'changeset'
ORDER BY
  t.id DESC
LIMIT
  ?;

-- name: GetChangeset :one
SELECT
  t.*,
  v.id AS version_id
FROM
  turns t
  LEFT JOIN site_versions v ON v.turn_id = t.id
WHERE
  t.kind = 'changeset'
  AND t.id = ?;

-- name: CountChangesetsSince :one
SELECT
  count(*)
FROM
  turns
WHERE
  kind = 'changeset'
  AND created_at >= ?;

-- name: CountChangedSinceHeal :one
SELECT
  count(*)
FROM
  turns
WHERE
  kind = 'changeset'
  AND status = 'changed'
  AND id > COALESCE(
    (
      SELECT
        MAX(id)
      FROM
        turns
      WHERE
        kind = 'heal'
    ),
    0
  );

-- name: ListRecentTurns :many
-- The finished changesets the progress panel lists. The status is already the
-- public word, the posts are counted and an admin instruction is only flagged.
-- The reason is the error text of a failed turn, else the short log line of a
-- turn that changed or kept the page; blank for an admin turn, a stop and a
-- silent turn, whose said is raw prose. No other text leaves the query.
SELECT
  t.id,
  CAST(t.body != '' AS INTEGER) AS admin_turn,
  CAST(
    CASE
      WHEN t.body != '' THEN ''
      WHEN t.status = 'error'
      AND t.error_text = 'stopped by admin' THEN ''
      WHEN t.status = 'error' THEN t.error_text
      WHEN t.status IN ('changed', 'kept') THEN t.said
      ELSE ''
    END AS TEXT
  ) AS reason,
  CAST(
    CASE
      WHEN t.status = 'error' THEN CASE
        WHEN t.error_text = 'stopped by admin' THEN 'stopped'
        ELSE 'failed'
      END
      ELSE t.status
    END AS TEXT
  ) AS status,
  t.created_at,
  t.duration_ms,
  CAST(
    (
      SELECT
        count(*)
      FROM
        turn_triggers tt
      WHERE
        tt.turn_id = t.id
    ) AS INTEGER
  ) AS posts
FROM
  turns t
WHERE
  t.kind = 'changeset'
  AND t.status != 'running'
ORDER BY
  t.id DESC
LIMIT
  ?;
