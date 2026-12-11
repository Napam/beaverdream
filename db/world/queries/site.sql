-- name: CurrentVersionID :one
SELECT
  MAX(id)
FROM
  site_versions;

-- name: CurrentVersionStamp :one
-- The current version's id and when it was written, without its page bodies.
-- The error beacon uses the stamp to tell one page from a later page that
-- reused the id.
SELECT
  id,
  created_at
FROM
  site_versions
ORDER BY
  id DESC
LIMIT
  1;

-- name: CurrentSite :one
SELECT
  *
FROM
  site_versions
ORDER BY
  id DESC
LIMIT
  1;

-- name: SeedSiteVersion :one
SELECT
  *
FROM
  site_versions
ORDER BY
  id ASC
LIMIT
  1;

-- name: GetSiteVersion :one
SELECT
  *
FROM
  site_versions
WHERE
  id = ?;

-- name: CreateSiteVersion :one
INSERT INTO
  site_versions (css, html, state_schema, journal_schema, turn_id, reason)
VALUES
  (?, ?, ?, ?, ?, ?)
RETURNING
  *;

-- name: ListSiteVersions :many
SELECT
  *
FROM
  site_versions
ORDER BY
  id DESC
LIMIT
  ?;

-- name: ListLastChangeVersions :many
-- The newest model changes in the window, plus the version each one replaced.
-- Joining the turn up front skips carry-forwards, so a run of admin versions
-- cannot push the changes the post is answering out of the result. Versions
-- written after the newest post are not answering it and are skipped. The
-- predecessor is the next lower id of any kind, which is the page the model
-- started from.
WITH
  eligible AS (
    SELECT
      v.id
    FROM
      site_versions v
      JOIN turns t ON t.id = v.turn_id
    WHERE
      v.id <= sqlc.arg(before_id)
      AND v.id > 1
      AND t.kind = 'changeset'
      AND v.created_at >= sqlc.arg(after)
      AND v.created_at <= sqlc.arg(until)
    ORDER BY
      v.id DESC
    LIMIT
      sqlc.arg(limit)
  ),
  wanted AS (
    SELECT
      id
    FROM
      eligible
    UNION
    SELECT
      (
        SELECT
          MAX(p.id)
        FROM
          site_versions p
        WHERE
          p.id < eligible.id
      )
    FROM
      eligible
  )
SELECT
  v.*,
  COALESCE(t.kind, '') AS turn_kind
FROM
  site_versions v
  LEFT JOIN turns t ON t.id = v.turn_id
WHERE
  v.id IN (
    SELECT
      id
    FROM
      wanted
  )
ORDER BY
  v.id DESC;
