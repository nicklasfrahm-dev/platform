-- +goose Up

ALTER TABLE tasks ADD COLUMN deleted_at timestamptz;

-- +goose Down

ALTER TABLE tasks DROP COLUMN deleted_at;
