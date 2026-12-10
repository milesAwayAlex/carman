-- The node's build slots (ADR new-build-slots): each lease, waiting for a
-- slot or holding one, one JSON value each, with the columns it is chosen
-- by. Every change is written with its slot.* event in the same
-- transaction (internal/dispatch/slots). Leases live for a minute without
-- being renewed, so the table holds a few rows.
CREATE TABLE IF NOT EXISTS build_slots (
    id      text PRIMARY KEY,
    asked   timestamptz NOT NULL,
    expires timestamptz NOT NULL,
    value   jsonb NOT NULL
);
