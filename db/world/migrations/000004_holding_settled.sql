-- +goose Up
-- When a holding's passive income was last paid into amount. Income is
-- integrated from declared rates, so every row needs a start. Rows that exist
-- now start at the migration time: nobody is paid for the past. An empty value
-- read at runtime means "now", so a row never accrues from nothing.
ALTER TABLE state_holdings
ADD COLUMN settled_at TEXT NOT NULL DEFAULT '';

UPDATE state_holdings
SET
  settled_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now');

-- +goose Down
ALTER TABLE state_holdings
DROP COLUMN settled_at;
