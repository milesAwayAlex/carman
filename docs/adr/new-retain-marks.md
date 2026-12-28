# ADR new-retain-marks: Retention keeps the evidence that work is done

Status: Proposed (2026-12-28). Amends the retention periods in ADRs 0042 and 0045.

## Context

When a waiter sees a message without a delivery record, it takes it.
Deleting old deliveries in one statement and old messages in another
made a delivered message available again between the two. Ordering the
statements alone would leave the same problem whenever a task, a batch
boundary or a longer retention period kept the request.

The wait notice is an early warning, not a final disposition. Some
senders get no such notice. A message can wait for a named session to
open again, or be handed to a harness whose pod later reports it gone.

## Decision

Each pruning statement checks for the source of a mark before removing
it. A mark can outlast its source. A reader that can hold a stale page
must see the request and the absence of its mark together before acting.
Pruning takes no lock on the dispatcher's write cursor.

Keep a pending message, timer or idle watch and the session records
needed to reach it. Keep unread owner mail until read. Allow the message
period after delivery, a second delivery, a read or a refusal for replies
and for a wake to be reported lost. A wake reported lost waits for the
second delivery. Keep the task ID that prevents a second start while
the message remains. For notices and rules the reader's saved place
takes over that role once it passes the source event.

## Consequences

The periods are minimums. A message nobody can take, an unread owner
inbox or a watch that never fires can keep records indefinitely. An
explicit cancellation or a recorded expiry reported to the sender
would bound that cost. Deleting the only copy by age would lose work
silently. No schema or installation change is required. An older leader
can still prune in the old order during a rollout or after a rollback.
