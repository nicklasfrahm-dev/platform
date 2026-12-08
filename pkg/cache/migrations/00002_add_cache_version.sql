-- Tables are refreshed if their rows were written with an older version of
-- the table than the replica reading them. Existing rows have version 0.

-- +goose Up

ALTER TABLE cache_state ADD COLUMN version integer NOT NULL DEFAULT 0;

-- +goose Down

ALTER TABLE cache_state DROP COLUMN version;
