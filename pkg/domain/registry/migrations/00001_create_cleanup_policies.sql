-- +goose Up

-- cleanup_policies decide which versions of artifacts are deleted. last_run
-- holds the CleanupRun of the last cleanup as JSON.
CREATE TABLE cleanup_policies (
    name text PRIMARY KEY,
    display_name text NOT NULL DEFAULT '',
    pattern text NOT NULL,
    priority integer NOT NULL DEFAULT 0,
    older_than integer NOT NULL DEFAULT 0,
    older_than_unit text NOT NULL DEFAULT 'Days',
    keep_latest integer NOT NULL DEFAULT 0,
    include_deployed boolean NOT NULL DEFAULT false,
    dry_run boolean NOT NULL DEFAULT false,
    last_run jsonb,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down

DROP TABLE cleanup_policies;
