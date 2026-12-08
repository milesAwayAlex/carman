# new-reading-role: Only the meter and the usage reading's job write readings

Status: Proposed (2026-12-08). Closes the limit ADR 0105 names under
Consequences ("`usage.observed` is not [reserved], because the reading job
posts it with an agent's token"). Uses ADR 0045's pod tokens as they stand,
and the agent name the usage reading's job already has for the meter (ADR
0088).

## Context

Admission (ADR 0043, 0060), the queue's hold (ADR 0079), the plan (ADR
0077) and the prices and pace of limits (ADR 0105) all act on the latest
`usage.observed` readings. Two things write them: the meter, from the
answers' headers (ADR 0064), with its own role; and the usage reading's
job (`dispatcher reading`, ADR 0043 and 0052), which posted with the shared
agent token every agent pod has. Anything with that token could post a
reading: a window at 0% admits work the owner's headroom should hold back;
a refusal until next week holds a model that is not refused; a made-up
reset moves the price of a point.

Two ways to know the reading job were open. A token or role of its own,
made by the chart like the dispatcher's other tokens, is a new secret in
one more pod, kept in step across the chart, the dispatcher and the job.
Or the pod's own token for the dispatcher (ADR 0045): every agent pod,
the reading job's among them, already has one, and the dispatcher checks
it against the cluster's keys and its own lookup of the pod, which names
the agent (label `agent` or `AGENT_NAME`, set by whoever made the pod;
no agent makes pods in the dispatcher's namespace). The reading job is
the agent `usage` to the platform already: the meter follows that agent's
word on the account a request goes out on (ADR 0088), and the chart
refuses an agent of the installation by that name while the reading is on.

## Decision

**`usage.observed` is taken from the meter, from a pod of the agent the
dispatcher names as the reading's (`DISPATCHER_READING_AGENT`), by that
pod's own token, and from the owner.** The shared agent token, another
agent's pod and the owner's machine are refused (403), with a refusal
that says who may write it. With no reading agent named, no agent writes
readings.

- The chart sets `DISPATCHER_READING_AGENT=usage` on the dispatcher while
  `usage.enabled`, as it sets `METER_READING_AGENT` on the meter. No new
  secret: the job's pods already mount the projected token
  (`/var/run/secrets/dispatcher/token`).
- `dispatcher reading` uses the pod's own token where there is one, and
  `DISPATCHER_TOKEN` only where there is none (and so is then refused).
  A reading and a call refused for a limit (ADR 0052) go the same way;
  the job's readings are recorded from `agent/usage/usage-reading` where
  they were from `agent/usage-reading`. Nothing reads that source but
  to tell a meter's reading (`meter/`) from the job's.
- The owner keeps every type, as before: the trials' checks write
  readings as the owner.
- **The reading's pod holds nothing an agent writes beside that token.**
  Its harness used to start as any job's does: the image's hooks, memory
  (`CMEM_URL` with the worker token, whose `SessionStart` and `PreToolUse`
  hooks put entries any agent may write into the conversation) and the
  default tools, a way for words an agent wrote to reach the one token
  that writes readings. Now the chart gives that template no `CMEM_*`
  (`noMemory`), and `usage-reading` asks the harness with no settings
  (`--setting-sources ""`, so no hooks), no tools (`--tools ""`), no MCP
  servers, no skills, keeping no session, in an empty directory, with
  `CMEM_*` taken out and both hooks off besides. Tried with a real
  harness and the cheapest model: no hook ran (a `SessionStart` hook in
  its home did, without the flags), its first line says no tools, no MCP
  servers, no skills, and the stream's `rate_limit_event` is read as
  before.

## Consequences

- An agent can no longer forge the account's standing through the log.
  What remains: an agent that can make a pod named `usage` in the
  dispatcher's namespace, which none can; and the meter, which is trusted
  for this already. `run.usage` stays an agent's own report of its run
  (its cost, its last reading): `dispatch status` shows it, set against
  the meter's record, and no rule acts on it.
- The dispatcher and the agent image change together: a dispatcher of
  this change with a job image from before refuses the job's readings
  (it posts with the shared token), and the meter's readings go on. The
  usual deploy builds and rolls out both, and points the warm image at the
  new agent image; no values change is needed.
- A trial's readings are as forgeable as its other identities. A trial
  runs in the sandbox (ADR 0054), where agents may make any pod: one
  labelled for the trial with `AGENT_NAME=usage` is the trial's reading
  job to its dispatcher, as one with any other name is that agent. That
  is a trial's standing limit, not this record's; the installation's
  dispatcher takes no pod of the sandbox.
- Tests: `TestR7OnlyTheMeterAndTheReadingJobWriteReadings` in
  `internal/dispatch/api`, `TestR7TheReadingJobWritesReadingsByItsPod` in
  `cmd/dispatcher`, and the chart's checks in `scripts/test.sh` (the
  dispatcher told the reading agent; the reading's pods with no memory
  and a bare harness).
