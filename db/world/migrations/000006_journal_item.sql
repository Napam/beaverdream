-- +goose Up
-- An items key keeps one row per item and is never trimmed. The row names its
-- item here. Every other row, including all that exist already, has none.
ALTER TABLE journal
ADD COLUMN item TEXT NOT NULL DEFAULT '';

CREATE UNIQUE INDEX journal_key_item ON journal (key, item)
WHERE
  item <> '';

-- +goose Down
DROP INDEX journal_key_item;

ALTER TABLE journal
DROP COLUMN item;
