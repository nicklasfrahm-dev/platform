-- +goose Up

-- events is the log of all published CloudEvents. The CloudEvents
-- specification requires source and id to identify an event, which lets
-- multiple producers publish the same fact.
CREATE TABLE events (
    sequence bigserial PRIMARY KEY,
    source text NOT NULL,
    id text NOT NULL,
    type text NOT NULL,
    published_at timestamptz NOT NULL DEFAULT now(),
    event jsonb NOT NULL,
    UNIQUE (source, id)
);

CREATE INDEX events_type_sequence ON events (type, sequence);
CREATE INDEX events_published_at ON events (published_at);

-- event_claims records which replica handles an event of an exclusive
-- subscription. A claim that is neither completed nor renewed within the
-- lease can be taken over by another replica.
CREATE TABLE event_claims (
    subscription text NOT NULL,
    sequence bigint NOT NULL REFERENCES events (sequence) ON DELETE CASCADE,
    claimed_by text NOT NULL,
    claimed_at timestamptz NOT NULL,
    completed_at timestamptz,
    attempts integer NOT NULL DEFAULT 1,
    error text,
    PRIMARY KEY (subscription, sequence)
);

-- +goose Down

DROP TABLE event_claims;
DROP TABLE events;
