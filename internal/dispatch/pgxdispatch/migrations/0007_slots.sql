-- The node's build slots (ADR new-build-slots): each lease, waiting for a
-- slot or holding one, one JSON value each, with the columns it is chosen
-- by. Every change is written with its slot.* event in the same
-- transaction (internal/dispatch/slots), but for a renewal, which writes
-- its own row alone (renewed and expires, in the value and the column).
-- Leases live for a minute or two without being renewed, so the table
-- holds a few rows.
CREATE TABLE IF NOT EXISTS build_slots (
    id      text PRIMARY KEY,
    pod     text NOT NULL,
    asked   timestamptz NOT NULL,
    expires timestamptz NOT NULL,
    value   jsonb NOT NULL
);

-- The slots' settings the owner made at run time: 'mode' (off, record or
-- on), read at each ask; none: the installation's value.
CREATE TABLE IF NOT EXISTS build_slot_settings (
    name   text PRIMARY KEY,
    value  text NOT NULL,
    set_at timestamptz NOT NULL
);
