-- The session lifecycle's records (ADR new-session-lifecycle): a task and
-- each of its sessions, one JSON value each, with the columns they are
-- chosen by. Every change to them is written with its lifecycle.* event in
-- the same transaction (internal/dispatch/lifecycle/records).
CREATE TABLE IF NOT EXISTS lifecycle_tasks (
    id       text PRIMARY KEY,
    parent   text,
    agent    text NOT NULL DEFAULT '',
    state    text NOT NULL,
    created  timestamptz NOT NULL,
    finished timestamptz,
    value    jsonb NOT NULL
);
CREATE INDEX IF NOT EXISTS lifecycle_tasks_parent ON lifecycle_tasks (parent) WHERE parent IS NOT NULL;
CREATE INDEX IF NOT EXISTS lifecycle_tasks_open ON lifecycle_tasks (created) WHERE finished IS NULL;

CREATE TABLE IF NOT EXISTS lifecycle_sessions (
    id      text PRIMARY KEY,
    task    text NOT NULL,
    agent   text NOT NULL,
    tier    text NOT NULL,
    created timestamptz NOT NULL,
    ended   timestamptz,
    value   jsonb NOT NULL
);
CREATE INDEX IF NOT EXISTS lifecycle_sessions_task ON lifecycle_sessions (task);
CREATE INDEX IF NOT EXISTS lifecycle_sessions_tier ON lifecycle_sessions (tier) WHERE ended IS NULL;
