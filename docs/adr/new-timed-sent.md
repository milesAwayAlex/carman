# new-timed-sent: A message at a time is sent as the session that asked for it, whatever its pod; one that cannot be sent holds no other back

Status: Proposed (2026-12-11). Amends ADR 0074 ("Sent as an ordinary
message, at the time").

## Context

On 2026-12-11 the owner's conversation director/main asked at 07:12 UTC
for a message to itself at 15:00 (`message.timed` 1211-0712-8240ebdf62f2).
At 20:11 it had not been sent, and no message asked for at a time had
been sent since 07:05: six whose time had come (09:30 twice, 10:00,
15:00, 15:30, 16:00) waited, and five more, for the next day, would have.

The router's pass sends what is due oldest first, and stopped at the
first error. The oldest one waiting, asked on 12-10 at 09:23 by a lead's
session for 12-11 09:30, could not be sent: the sender is acted as again
at the time (`Act`), as the session's last pod on record, and for an
agent under the session lifecycle that asks the runner whether that pod
may act as the session (`Claim`), which reads the pod's labels from the
cluster. The lead's session had not run since the day before, and its
last pod had ended. The runner remembers the labels of the pods it has
seen since it started, and the dispatcher had been deployed at 04:09, so
it asked the cluster, which said not found: an error, not a refusal.
The same lead's message from that pod had been sent at 21:00 the day
before, while the runner still remembered it. So from 09:30 the pass
failed at that message every three seconds, and every message due after
it was never tried. The dispatcher only logged a warning.

A session asks for a message to itself and ends its turn; its pod ends a
minute and a half later. So a lifecycle session's last pod is gone at
the time more often than not, and any such message failed when the
dispatcher had restarted since that pod was last seen.

## Decision

- **Sent as the session that asked.** The sender proved which session it
  was when it asked (`SendAt` acts as it then). At the time the message
  is sent as that session without asking again whether a pod may act as
  it, nor whether another pod of the session runs: the session may be in
  another pod by now, which the message names when the dispatcher knows
  it, or in none. That the session is still its agent's is looked at, as
  before, and the address and the right to write are judged then, as ADR
  0074 says.
- **None holds another back.** A message whose sending fails (the store,
  the cluster, anything that is not a refusal) is tried again at the next
  pass, and the pass goes on to the others; the failures are logged
  together, each with its message's id.
- **Given up after an hour.** One whose sending has failed for an hour
  (`TimedGiveUp`, counted in the dispatcher that tries) is recorded as
  `refused` on its `message.timed.done`, with the error and since when,
  and its sender is told, as for any refusal. A failure after the message
  was recorded sent (its routing) is the router's, which routes it again,
  as before.
- **Late, said so.** A message sent more than two minutes after its time
  says how late it is and that it could not be sent at its time, no longer
  that the dispatcher was not running: it may have been running and
  unable to send it.

## Consequences

- When this is deployed, the messages that waited since 12-11 09:30 are
  sent at once, each saying how late it is. One a session whose task
  has finished asked for itself is sent and waits with the session; it
  does not resume it (as any message from a session to itself).
- A failure of one message no longer stops the others; a failure that
  lasts is in the log as a refusal within an hour, and told to its
  sender, not only in the dispatcher's warnings.

## The checks

`internal/dispatch/pgxdispatch/timed_test.go`:
`TestR2MessagesAtATimeFromSessionsWhosePodsHaveGone` (the day's case: a
lead's message from a pod the cluster no longer has, before a
conversation's from a pod it has left; both sent at 15:00, the first
saying it is late) and
`TestR2AMessageAtATimeThatCannotBeSentHoldsNoOtherBack` (one that fails
is tried again while the next is sent, and after an hour is refused and
its sender told).
