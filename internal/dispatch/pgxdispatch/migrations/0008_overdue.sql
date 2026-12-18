-- A running attempt whose work is known to run past its limit (a
-- task.overdue: a session's pod whose Job the cluster has not yet ended at
-- its own deadline) is not overrun before held_until. Cleared when an
-- attempt starts; NULL: the attempt's own limit alone.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS held_until timestamptz;
