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

-- cleanup_state has a single row that records the last cleanup, so that the
-- replicas clean up once per interval together.
CREATE TABLE cleanup_state (
    id boolean PRIMARY KEY DEFAULT true CHECK (id),
    started_at timestamptz NOT NULL,
    finished_at timestamptz,
    error text
);

-- +goose Down

DROP TABLE cleanup_state;
DROP TABLE cleanup_policies;
