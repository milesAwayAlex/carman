-- What the node's pods use and how long work waited (ADR new-pod-usage).
--
-- A task's wait before its attempt starts: since it was last made pending
-- (pending_since), and of that the time its pool was full (limited_us,
-- and limit_since while it is held so now). The new build sets them; an
-- old one leaves them, and the next start reads what there is.
ALTER TABLE tasks ADD COLUMN pending_since timestamptz;
ALTER TABLE tasks ADD COLUMN limit_since timestamptz;
ALTER TABLE tasks ADD COLUMN limited_us bigint NOT NULL DEFAULT 0;

-- Each pod's working set and CPU, by step: 60 (each minute, kept a day),
-- 300 (five minutes, kept eight days) and 3600 (an hour, kept 92 days).
-- A row of a step is the bucket that starts at `at`; samples is how many
-- readings it holds, the sums and maxima are of those. Who the pod is
-- for, as derived from its labels and the dispatcher's records; unknown
-- says why not, where it could not be.
CREATE TABLE IF NOT EXISTS usage_pods (
    step      integer NOT NULL,
    at        timestamptz NOT NULL,
    uid       text NOT NULL,
    node      text NOT NULL,
    namespace text NOT NULL,
    pod       text NOT NULL,
    kind      text NOT NULL,
    agent     text NOT NULL DEFAULT '',
    session   text NOT NULL DEFAULT '',
    task      text NOT NULL DEFAULT '',
    trial     text NOT NULL DEFAULT '',
    object    text NOT NULL DEFAULT '',
    unknown   text NOT NULL DEFAULT '',
    samples   integer NOT NULL,
    cpu_sum   double precision NOT NULL, -- cores
    cpu_max   double precision NOT NULL,
    mem_sum   double precision NOT NULL, -- bytes of working set
    mem_max   bigint NOT NULL,
    PRIMARY KEY (step, at, uid)
);

-- Each node's use, totals and pressure (the share of time some or all
-- runnable tasks stalled on CPU, memory or I/O: Linux's PSI), by step.
CREATE TABLE IF NOT EXISTS usage_nodes (
    step          integer NOT NULL,
    at            timestamptz NOT NULL,
    node          text NOT NULL,
    samples       integer NOT NULL,
    cpu_sum       double precision NOT NULL,
    cpu_max       double precision NOT NULL,
    cpu_capacity  double precision NOT NULL,
    mem_sum       double precision NOT NULL,
    mem_max       bigint NOT NULL,
    mem_capacity  bigint NOT NULL,
    mem_avail_min bigint NOT NULL,
    cpu_some      double precision NOT NULL, -- sums of shares (0 to 1)
    cpu_some_max  double precision NOT NULL,
    mem_some      double precision NOT NULL,
    mem_full      double precision NOT NULL,
    mem_full_max  double precision NOT NULL,
    io_some       double precision NOT NULL,
    io_full       double precision NOT NULL,
    pods_sum      bigint NOT NULL,
    sessions_sum  bigint NOT NULL,
    PRIMARY KEY (step, at, node)
);

-- When each pod of the namespaces read was made and scheduled, and the
-- scheduler's reason while it was not. Kept 92 days.
CREATE TABLE IF NOT EXISTS usage_starts (
    uid       text PRIMARY KEY,
    namespace text NOT NULL,
    pod       text NOT NULL,
    kind      text NOT NULL,
    agent     text NOT NULL DEFAULT '',
    session   text NOT NULL DEFAULT '',
    created   timestamptz NOT NULL,
    scheduled timestamptz,
    reason    text NOT NULL DEFAULT '',
    message   text NOT NULL DEFAULT '',
    gone      timestamptz -- when it was no longer listed, unscheduled
);
CREATE INDEX IF NOT EXISTS usage_starts_created ON usage_starts (created);
