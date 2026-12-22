-- name: AppendJournal :one
INSERT INTO
  journal (key, visitor, payload, match, rules, item)
VALUES
  (?, ?, ?, ?, ?, ?)
RETURNING
  *;

-- name: ListJournalSince :many
SELECT
  *
FROM
  journal
WHERE
  key = ?
  AND id > ?
ORDER BY
  id ASC
LIMIT
  ?;

-- name: ListJournalAfter :many
-- Rows of every key after a cursor, for the live stream. One cursor covers
-- every key, because ids are global.
SELECT
  *
FROM
  journal
WHERE
  id > ?
ORDER BY
  id ASC
LIMIT
  ?;

-- name: MaxJournalID :one
SELECT
  CAST(COALESCE(MAX(id), 0) AS INTEGER)
FROM
  journal;

-- name: JournalLatest :one
SELECT
  CAST(COALESCE(MAX(match), 0) AS INTEGER) AS current_match,
  CAST(COALESCE(MAX(rules), 0) AS INTEGER) AS current_rules,
  CAST(COUNT(*) AS INTEGER) AS row_count
FROM
  journal
WHERE
  key = ?;

-- name: TrimJournal :exec
-- Keep the newest ? rows for a key. Older rows fall off, so one key cannot
-- grow without bound. A row with an item is never trimmed, whatever schema the
-- page is on.
DELETE FROM journal
WHERE
  journal.key = ?1
  AND journal.item = ''
  AND journal.id <= COALESCE(
    (
      SELECT
        j.id
      FROM
        journal j
      WHERE
        j.key = ?1
        AND j.item = ''
      ORDER BY
        j.id DESC
      LIMIT
        1 OFFSET ?2
    ),
    0
  );

-- name: JournalTail :many
-- The newest rows of one match under one rules number: the game the page is
-- drawing right now.
SELECT
  *
FROM
  journal
WHERE
  key = ?
  AND match = ?
  AND rules = ?
ORDER BY
  id DESC
LIMIT
  ?;

-- name: JournalStored :many
-- What the stored rows of each key say, declared or not: the highest rules
-- number, how many rows there are and whether they are items. A schema write
-- must not hide or trim them.
SELECT
  key,
  CAST(MAX(rules) AS INTEGER) AS rules,
  CAST(COUNT(*) AS INTEGER) AS row_count,
  CAST(MAX(item <> '') AS INTEGER) AS has_items
FROM
  journal
GROUP BY
  key;

-- name: DeleteJournalExceptItems :exec
-- Heal keeps items rows: they are what players made.
DELETE FROM journal
WHERE
  item = '';

-- name: CountJournal :one
SELECT
  CAST(COUNT(*) AS INTEGER)
FROM
  journal;

-- name: DeleteJournalKey :exec
DELETE FROM journal
WHERE
  key = ?;

-- name: DeleteJournalVisitorMatch :exec
-- A latest key keeps one row per visitor per match, so an append replaces that
-- visitor's earlier row instead of growing the feed.
DELETE FROM journal
WHERE
  key = ?
  AND visitor = ?
  AND match = ?;

-- name: DeleteJournalItem :execrows
-- An append to an items key replaces the earlier row of the same item,
-- whoever wrote it.
DELETE FROM journal
WHERE
  key = ?
  AND item = ?
  AND item <> '';

-- name: JournalItemBytes :one
-- The payload bytes an items key holds, and how many of them belong to one
-- item, so an append can tell what the key would hold after it.
SELECT
  CAST(
    COALESCE(SUM(LENGTH(CAST(payload AS BLOB))), 0) AS INTEGER
  ) AS total,
  CAST(
    COALESCE(
      SUM(
        CASE
          WHEN item = sqlc.arg(item) THEN LENGTH(CAST(payload AS BLOB))
          ELSE 0
        END
      ),
      0
    ) AS INTEGER
  ) AS item_bytes
FROM
  journal
WHERE
  key = sqlc.arg(key);

-- name: JournalKeyStats :many
-- One row per key that has rows, declared or not. Every aggregate is bounded
-- by the trim, so the scan stays small.
SELECT
  j.key,
  CAST(COUNT(*) AS INTEGER) AS row_count,
  CAST(MIN(j.id) AS INTEGER) AS first_id,
  CAST(MAX(j.id) AS INTEGER) AS last_id,
  CAST(MIN(j.created_at) AS TEXT) AS first_at,
  CAST(MAX(j.created_at) AS TEXT) AS last_at,
  CAST(COUNT(DISTINCT j.visitor) AS INTEGER) AS visitors,
  CAST(SUM(LENGTH(CAST(j.payload AS BLOB))) AS INTEGER) AS payload_bytes,
  CAST(MAX(LENGTH(CAST(j.payload AS BLOB))) AS INTEGER) AS largest_payload,
  CAST(MIN(j.rules) AS INTEGER) AS min_rules,
  CAST(MAX(j.rules) AS INTEGER) AS max_rules,
  CAST(MAX(j.match) AS INTEGER) AS current_match,
  CAST(
    SUM(
      CASE
        WHEN j.match < (
          SELECT
            MAX(m.match)
          FROM
            journal m
          WHERE
            m.key = j.key
        ) THEN 1
        ELSE 0
      END
    ) AS INTEGER
  ) AS older_match_rows,
  CAST(
    SUM(
      CASE
        WHEN j.created_at >= CAST(sqlc.arg(since) AS TEXT) THEN 1
        ELSE 0
      END
    ) AS INTEGER
  ) AS recent_rows
FROM
  journal j
GROUP BY
  j.key
ORDER BY
  j.key;

-- name: JournalMatches :many
-- The matches a key holds, newest first, for the browser's match picker.
SELECT
  match,
  CAST(COUNT(*) AS INTEGER) AS row_count
FROM
  journal
WHERE
  key = ?
GROUP BY
  match
ORDER BY
  match DESC
LIMIT
  50;

-- name: JournalPage :many
-- A page of one key, newest first. A zero match, an empty visitor or a zero
-- before leaves that filter off.
SELECT
  *
FROM
  journal
WHERE
  key = sqlc.arg(key)
  AND (CAST(sqlc.arg(match) AS INTEGER) = 0 OR match = sqlc.arg(match))
  AND (CAST(sqlc.arg(visitor) AS TEXT) = '' OR visitor = sqlc.arg(visitor))
  AND (CAST(sqlc.arg(before) AS INTEGER) = 0 OR id < sqlc.arg(before))
ORDER BY
  id DESC
LIMIT
  sqlc.arg(page_size);

-- name: JournalBrowse :many
-- A page of one key for the admin browser, newest first, with each payload cut
-- to its first sqlc.arg(head) characters and its full size in bytes. An items
-- row can hold 128 KB, and the browser reads a page every second.
SELECT
  id,
  visitor,
  match,
  rules,
  item,
  created_at,
  SUBSTR(payload, 1, sqlc.arg(head)) AS payload,
  CAST(LENGTH(CAST(payload AS BLOB)) AS INTEGER) AS size
FROM
  journal
WHERE
  key = sqlc.arg(key)
  AND (CAST(sqlc.arg(match) AS INTEGER) = 0 OR match = sqlc.arg(match))
  AND (CAST(sqlc.arg(visitor) AS TEXT) = '' OR visitor = sqlc.arg(visitor))
  AND (CAST(sqlc.arg(before) AS INTEGER) = 0 OR id < sqlc.arg(before))
ORDER BY
  id DESC
LIMIT
  sqlc.arg(page_size);

-- name: JournalNewestPerVisitor :many
-- A latest key's first read: the newest row of each visitor in one match,
-- oldest first so the page folds them in the order their ids arrived.
SELECT
  j.id,
  j.key,
  j.visitor,
  j.payload,
  j.match,
  j.rules,
  j.created_at,
  j.item
FROM
  journal j
WHERE
  j.key = sqlc.arg(key)
  AND j.match = sqlc.arg(match)
  AND j.id = (
    SELECT
      MAX(m.id)
    FROM
      journal m
    WHERE
      m.key = j.key
      AND m.match = j.match
      AND m.visitor = j.visitor
  )
ORDER BY
  j.id ASC
LIMIT
  sqlc.arg(page_size);
