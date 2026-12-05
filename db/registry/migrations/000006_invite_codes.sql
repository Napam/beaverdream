-- +goose Up
-- The admin can read an invite link back at any time, so the code is kept next
-- to its hash. Lookup still goes through code_hash. Invites made before this
-- migration only have the hash, so their code stays '' and the list shows no
-- link for them.
ALTER TABLE invites ADD COLUMN code TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE invites DROP COLUMN code;
