-- +goose Up
-- An alert now remembers who sent it, which version their page declared, and
-- when that version was written. Two visitors reporting the same error on the
-- same page is the corroboration that lets a repair run, and a report bound to
-- a replaced page cannot be folded into the page that reused its id. Existing
-- alerts predate the binding: their empty identity and missing version keep
-- them diagnostic only.
ALTER TABLE turns
ADD COLUMN identity_id TEXT NOT NULL DEFAULT '';

ALTER TABLE turns
ADD COLUMN reported_version_id INTEGER REFERENCES site_versions (id) ON DELETE SET NULL;

-- The version's created_at at the moment the report was accepted. The id alone
-- is reused after a reset, so the stamp is what tells the pages apart.
ALTER TABLE turns
ADD COLUMN reported_version_at TEXT NOT NULL DEFAULT '';

-- What started a changeset: post, admin or alert. The author is a display
-- name, which a person can choose, so the origin is what marks a repair.
ALTER TABLE turns
ADD COLUMN origin TEXT NOT NULL DEFAULT '';

-- A repair turn from before the origin column carries the instruction the
-- server generated. A normal turn by someone whose display name is
-- "browser alert" has no such body and stays a post turn.
UPDATE turns
SET
  origin = 'alert'
WHERE
  kind = 'changeset'
  AND author = 'browser alert'
  AND body LIKE 'Visitors'' browsers reported this error from the current page%';

-- +goose Down
ALTER TABLE turns
DROP COLUMN origin;

ALTER TABLE turns
DROP COLUMN reported_version_at;

ALTER TABLE turns
DROP COLUMN reported_version_id;

ALTER TABLE turns
DROP COLUMN identity_id;
