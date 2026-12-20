-- +goose Up

-- cleanup_runs holds the last runs of every policy as the JSON of their
-- CleanupRun. Older runs are pruned when a run is recorded.
CREATE TABLE cleanup_runs (
    policy text NOT NULL REFERENCES cleanup_policies (name) ON DELETE CASCADE,
    started_at timestamptz NOT NULL,
    run jsonb NOT NULL,
    PRIMARY KEY (policy, started_at)
);

-- +goose Down

DROP TABLE cleanup_runs;
