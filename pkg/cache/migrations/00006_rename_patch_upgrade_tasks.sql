-- +goose Up

UPDATE tasks
SET type = 'TalosRelease', data = jsonb_set(data, '{spec,type}', '"TalosRelease"')
WHERE type = 'PatchUpgrade';

-- +goose Down

UPDATE tasks
SET type = 'PatchUpgrade', data = jsonb_set(data, '{spec,type}', '"PatchUpgrade"')
WHERE type = 'TalosRelease';
