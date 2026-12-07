# 0083: The dreamer may be written to by the agents its own list names

Status: Proposed (2026-11-30). Amends ADR 0070 in one point: who may
write to the dreamer. The rest of ADR 0070 stands. Amended by ADR
new-dreamer-writes-to-named-agents: an agent's `writtenBy` may name the
dreamer, which may then write to it.

## Context

ADR 0070 made the dreamer a party to messages and offered no `writtenBy`
for it: only the owner, his machine's sessions, its own sessions and an
answer reach it. The case that asks for more: the dreamer asked the owner
about two entries of memory; a session of the agent that builds the
platform checked the facts and corrected an entry, and could not tell the
dreamer, whose question stayed open until the owner answered it himself.

## Decision

**`dreamer.writtenBy`** lists the agents that may write to the dreamer,
as an agent's own `writtenBy` does for it (ADR 0047). It is empty unless
the installation says. The chart hands it to the dispatcher with the
other lists and refuses, at the render: a name that is not an agent of
the installation; the dreamer itself; the surveyor of the improvement
list (ADR 0058); and any list where the dreamer takes no messages
(`dreamer.messages` off).

Nothing else of ADR 0070 changes. The dreamer still writes only to the
owner and in answer to what it was sent, and nobody's `writtenBy` may
name it.

## What this opens

Said plainly, for whoever lists an agent here:

- **A spend.** A message from a listed agent starts a run of the dreamer,
  on the dreamer's models. It is bounded by the limit on runs a sender's
  messages start (ADR 0045's `runsPerSender`), and by nothing else.
- **A way for memory to reach that agent.** The dreamer reads all of
  memory, and answers what it is sent. What it says in an answer goes to
  the sender, so anything memory holds can reach a listed agent that
  asks. ADR 0070 kept that to the owner's side; this extends it to the
  agents listed.
- **Text a listed agent wrote reaches the dreamer as a request.** The
  dreamer is restricted (its memory role, what it may read and run), and
  what it does with a message is still within that; but a listed agent
  can ask it to change memory within its role.

For the agent that builds the platform this is little new: its sessions
read memory with `cmem` already, and note and correct entries themselves.
For an agent that is held away from memory, or reads what outsiders wrote
(a review of pull requests, a watch on a page), it is a real opening and
it should not be listed.

Not chosen: letting the dreamer write to named agents by itself (its
questions are the owner's to answer or to pass on; an agent it may answer
is enough for the case); a list that takes sessions rather than agents
(ADR 0047 knows agents).

## Consequences

- An installation that names nobody is exactly as ADR 0070 left it.
- Checked at the render (`scripts/test.sh`): nobody named gives no
  writer; a named agent reaches the dispatcher's list under `dreamer`;
  each of the four refusals. The dispatcher's own rule is the one every
  agent's list goes through (ADR 0047's tests); no message was sent to a
  dreamer in a trial for this.
