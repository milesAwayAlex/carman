# ADR new-dreamer-writes-to-named-agents: An agent's writtenBy may name the dreamer

Status: Proposed (2026-12-07). Amends ADR 0070 in one point: to whom the
dreamer may write. Reverses what ADR 0083 did not choose ("letting the
dreamer write to named agents by itself"). The rest of ADR 0070 and ADR
0083 stands.

## Context

ADR 0070 let the dreamer write only to the owner and in answer to what it
was sent, and the chart refused any agent's `writtenBy` that named it, so
that what memory holds would reach only the owner's side. In practice the
dreamer's questions are often about the platform's own work (whether an
entry is still true of the code, whether a correction was meant), which a
session of the agent that builds the platform can answer and the owner
would only pass on. A conversation of the dreamer's that the owner had
resumed could not ask the directing session again: its message was refused
because it answered nothing. The owner asked for that wall to go.

## Decision

- **An agent's `writtenBy` may name `dreamer`**, where the dreamer is a
  party to messages (`dreamer.messages` on); the chart refuses it where it
  is not. The dispatcher's rule is ADR 0047's, unchanged: a message from
  the dreamer to an agent, or to one of its sessions, goes through if that
  agent's list names it. Nobody is listed unless the installation says.
- **What still holds.** The dreamer keeps its restrictions (its memory
  role, what it may read, run and call; ADR 0044, 0046, 0061). Its
  messages reach the receiving session as any agent's do: framed by the
  dispatcher as information from a peer, not the owner's instruction, and
  what it asks as a request (ADR 0045). The surveyor of the improvement
  list (ADR 0058) stays refused in every `writtenBy`. Who may write to the
  dreamer is still ADR 0083's list.
- **How it cites memory.** A restricted agent that has both the memory
  command and messages (in practice, the dreamer) is told in its limits:
  a message to anyone but the owner may reach a session working in another
  repository, so point at a memory entry by its ID rather than quote it,
  and quote or retell nothing of an entry of another repository's scope.
  It is said in the limits, not in a routine, because a run started by a
  message may begin with no routine's prompt.

## The risk ADR 0070 guarded against

The dreamer reads memory of every scope. A message it starts can carry an
entry of one repository, or something the owner said in another setting,
into a session that works elsewhere, and from there into what that
session writes (a commit, a comment, a pull request).

What limits it:

- **Who is named.** Only agents the owner lists can receive it. The
  values say to list only agents that read memory themselves.
- **Scope in memory is not an access boundary.** A session that may run
  `cmem` can already ask for another repository's entries by naming the
  scope, and search tells it where a better match lies. For such an agent
  the dreamer's message adds little it could not read. For an agent held
  away from memory, or one that reads what outsiders wrote, it is a real
  opening, and that agent should not name the dreamer.
- **The instruction to cite by ID.** It is an instruction to a model, not
  a filter; nothing checks a message's text. It keeps the ordinary case
  (a question about one entry, of the receiver's own repository) from
  carrying more than it needs.
- **The record.** Every message is an event in the dispatcher's log, which
  is the owner's, and can be read after the fact.

Not chosen: a filter in the dispatcher that compares a message from the
dreamer with memory's entries of other scopes. It would need the
dispatcher to read memory, and a paraphrase passes it.

## Consequences

- An installation whose agents name nobody is as ADR 0070 left it.
- The dreamer can start runs of an agent that names it, within ADR 0045's
  limit on runs a sender's messages start.
- Checked at the render (`scripts/test.sh`): a `writtenBy` naming the
  dreamer reaches the dispatcher's list; it is refused with
  `dreamer.messages` off; the surveyor is refused as before. The
  instruction to cite by ID is checked in `internal/cli`'s tests of a
  restricted agent's limits. No message from the dreamer to an agent was
  sent in a trial for this.
