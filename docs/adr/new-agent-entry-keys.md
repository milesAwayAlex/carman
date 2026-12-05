# new-agent-entry-keys: An agent's entry says only words the chart knows, and an interactive agent may say the model its sessions start on

Status: Proposed (2026-12-05).

## Context

A trial's standing session ran on another model than its agent's entry
named. The entry said `model: claude-haiku-5-5`, and the session asked
for another. `model` was no word of an agent's entry: the chart read
`models`, the ladder of a job's routine, and for the usage readings alone
an interactive agent's `model`; nothing gave it to a harness. Seven of
the repository's own trial checks wrote it on an interactive agent, and
none of them had it mean anything. Helm takes a word it does not know
and says nothing.

So for a standing session the definition did not say a model at all.
The pod's script (`agent-open`) gives the harness one only where a
session was opened with one (`--model`, remembered with the session);
otherwise the harness takes its own default, which is what the home's
settings hold, else the account's. The home's settings are written by a
`/model` in any session of that home, and by the harness itself when it
makes another model its default after changing a session's model (ADR
0090): one such change would then reach every session opened there
without a model.

## Decision

**A word the chart does not know is refused.** On an agent's entry and on
the dreamer's, the render fails and names every such word with the entry
it is in ("agent desk: modle"), and lists the words an entry has. A
deploy renders before it changes anything, so a stray word stops it at
the start. It is done in the chart's templates, as a credential's entry
and a skill's already are, so that the message can name the agent.

Covered: `agents[]` and `dreamer`. Covered before: `egress.credentials[]`,
`skills`, an agent's `tools`. Not covered: the dispatcher's lists
(`schedules`, `rules`, `watches`, `hooks`), which are handed whole to the
dispatcher or to a watch's job, and the other maps of the values
(`agent`, `egress`, `dispatcher`, `usage`, `backup`, `memory`), where a
stray word is still left out silently; a schema for the whole of the
values is the tool for those, and is another change.

**An interactive agent's entry may say `model`: the model its sessions
start on.** Unset, nothing changes. Set, its pod has it
(`AGENT_SESSION_MODEL`), and `agent-open` gives it to the harness at
every start of a session that was not opened with a model of its own.
Which model a session starts on is then, in this order:

1. the one the session was opened with (`agent-open --model`, `carman go
   --new --model`), which the pod remembers with the session;
2. the definition's, for its agent;
3. the harness's own (the home's saved default, else the account's).

It is given as the harness's own flag at the start, which stands above
what the harness has saved in the home. So a default that a `/model` in
some session wrote there, or that the harness wrote by itself, does not
reach a session of an agent whose entry says a model. It is not written
into the pod's list of sessions: a session with no model of its own
follows the definition as it is at each start, and `agent-open --model
default` gives a session back to it.

It does not touch a session that runs: a `/model` a person types there
holds until that harness ends. At the session's next start (the pod's
restart, a message that opens it again, `/exit` and `carman go`) it is on
the definition's model again; a choice that is to outlast that is made
with `agent-open --model`.

On a job's entry `model` is refused, with what a job has in its place:
`models`, its ladder.

**The trial checks' entries** now mean what was written: their standing
sessions start on the model named.

**Which model a session started on, and which answers it, are on its
line.** The session's hook already tells the dispatcher which model
answered the main conversation last, whenever that changes (ADR 0092).
The dispatcher keeps it on the session's record, and beside it the model
the session started on: the first that answered since its start, or,
where the first word since its start is a switch, the model that switch
says it was moved off. `dispatcher peers`, `carman go --list` and
`carman top` end a session's line with them: "on MODEL since its start",
or "started on A, answered by B" where somebody or something changed it
since (a session marked as put off its model says that in their place:
what it asked for and what it is on). Both are what the harness's own
record says, not what anybody meant: a session whose agent's entry says
a model says that model after its first turn, which is how to see that
the entry was followed. At a new start the model it started on is not
known until its first turn has ended.

## Consequences

- A deploy of an installation whose values hold a stray word on an
  agent's or the dreamer's entry fails until the word is taken out or
  put right. Checked before this was made to refuse: the installation's
  definition as deployed and each of the repository's values render
  with nothing refused.
- A new word for an agent's entry has to be added to the chart's list,
  or the chart refuses the word it itself reads; a check holds the words
  the values document against the list.
- With `model` set, a person's `/model` in a session lasts for that
  harness's life, not across its starts.
- A harness started by hand in the pod (`claude`, a child harness) is
  given nothing by the pod's script and takes the home's default as
  before.
- Checked: `scripts/test.sh` (the chart: stray words on agents' entries
  and the dreamer's, each named; a model on a job; the model only where
  said, in an interactive agent's pod; the documented words; the
  repository's values; the pod's script: the definition's model where a
  session has none, the session's own before it, `--model default`);
  `internal/dispatch/pgxdispatch` and `cmd/carman` (the model a session
  started on and the one that answered last: on the record, through a
  whole-record write, after a new start, and on the line);
  `scripts/check-session-model.sh CONTEXT`, in a trial with a real
  harness and no model: a session of an agent whose entry says a model
  asks for that model though the home's saved default is another, a
  session opened with a model of its own asks for its own, and a session
  of an agent whose entry says none asks for the home's saved default.
- A session says which models from its first turn after its hook knows
  this, and a session not running says the last. A person's `/model`
  shows as "started on A, answered by B", and so does a switch for a
  turn that has ended.
