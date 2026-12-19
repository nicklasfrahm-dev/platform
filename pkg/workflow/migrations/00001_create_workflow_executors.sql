-- +goose Up

-- workflow_executors holds the lease of every process that runs workflows.
-- A process renews its lease while it runs and releases it when it stopped
-- its workflows. The pending workflows of an executor without a lease are
-- taken over by the others, as its process stopped or crashed.
CREATE TABLE workflow_executors (
    executor_id text PRIMARY KEY,
    application_version text NOT NULL,
    renewed_at timestamptz NOT NULL
);
