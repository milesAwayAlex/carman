# new-ask-the-maker: A session asks the session that made its task, not the owner

Status: Proposed (2026-12-10). Amends ADR 0045 (where a message to the
owner goes), ADR 0047 (who may write to a session), ADR 0096 (a call of
`notify-owner` from a pod), ADR 0117 and ADR 0120 (a top-level task an
agent's session makes), and the owner's notice of a message (ADR 0048).

## Context

On 2026-12-10 a lead's session wrote to the owner directly. Its task
was a top-level task that the desk's session made on the owner's behalf
(ADR 0117, 0120): the desk had the context of the request and had made
the task; the lead had only its brief. The owner's notice told him to
answer the lead. His words: "this is wrong. it should either point at
the session, or the lead should ask the session, then the session
escalates to me on slack."

What the dispatcher did, read in the code at c6975d5:

- A message to `owner` from any agent's session was a notice to him,
  whoever had made the sender's task (`message.Service.send`, `route`).
  Its notice said "To answer: dispatch reply ID", and the answer went to
  the sender.
- `notify-owner` in an agent's pod runs the installation's own command,
  which sends to the owner with no word from the dispatcher; the image's
  wrapper then records the call (ADR 0096).
- A task records who made it: `Creator` (`agent/NAME`, `owner`,
  `place/NAME`, a message's sender), the session that made it
  (`CreatorSession`), and its parent. A child's parent session already
  gives the child more and hears of its end (ADR 0102, 0117); a top-level
  task tells the session that made it when it ends (ADR 0117).
- A pod of a lifecycle agent is made for one session, and its token
  says which (the pod's labels, `Caller.Session`, ADR 0099): what the pod
  calls is that session's, whatever the caller says.
- A session's agent may be written to only by the agents its entry's
  `writtenBy` names (ADR 0047). The lead's agent was not among the desk's.

## Decision

**A session of a task that another session made asks that session.**
What it writes to the owner goes to its *maker* instead:

- of a top-level task an agent's session made (`dispatcher task create`
  with no parent, or a message to an agent by name that became a task,
  ADR 0117 and 0120): that session; where that session was a session of a
  task, the task's latest session (one that took the task over since);
- of a child: its parent task's latest session.

The maker is the first of these, going up, that is not gone. A maker is
gone when it is closed (ADR 0091) or forgotten from messaging's records,
or its conversation's archive is forgotten (`forgotten` tier). Above a
maker is its own task's maker, by the same rules. At the top, or with
every maker gone, the owner, as before; his notice then says which
makers were passed and why (`passed` on the message).

Unchanged, as the owner's: a session on his machine (his token's place),
his conversations (an attended agent's top-level task, ADR 0118), a task
he made himself (his token, his machine's, an item of his queue, which
the agent that added it did not make, ADR 0117), the dispatcher's own (a
routine's task, the dreamer's questions), a session of no task (a
standing agent's window, a job's run), and a message that answers one of
his own: where he writes to a session, it answers him.

**A message.** `dispatcher send owner` from such a session is sent to
the maker (`to` is the maker's session; `given` stays `owner`; `taken`
records that it was written to the owner, how, the maker, and the makers
passed). The writers' rule (ADR 0047) is not asked of it: the
dispatcher routes it, and a session may always write to its makers. The
sender is told:

> sent to agent desk's session tenant-isolation (486d247a) (the session
> of task T), which made your task; it decides what goes to the owner. A
> session asks the session that made its task, not the owner: its answer
> comes to you as a message. ...

The maker gets it as an ordinary message from a peer's session, with:

> agent lead's session T2 wrote this as a message to the owner (dispatcher
> send owner). The dispatcher brought it to you instead, since this
> session, of task T, made the sender's task, T2: a session asks the
> session that made its task, not the owner. Answer it as any message,
> from what you know and what the owner already said. Where it needs the
> owner (his decision, his word, an act only he may take), tell him
> yourself (dispatcher send owner, or notify-owner) in your own words,
> saying what you need of him, and answer the sender that you did.

It answers with `dispatcher reply` (ADR 0047 lets an answer through), and
escalates by its own message to the owner, which goes to him or to its
own maker by the same rule. A maker whose task finished is resumed for it
as a follow-up, as any message to it would (ADR 0101); where it is not
resumed (its follow-up budget, a forgotten conversation), the message
goes on to the owner as its sender wrote it, saying why, and is not left
with nobody.

**Which maker, exactly.** A maker the lifecycle has and messaging has
not heard from yet (one that took its task over and waits to start) is
reached through the latest session of its task that messaging has, which
the router follows on to the one that took it, as it forwards any message there; one
messaging forgot (its records keep a session for `retention`, the
lifecycle for longer) is passed. A job's run that ended and is not a
lifecycle session is passed: a question would start a run of its own,
with none of the context. Where the makers cannot be read, the message
goes to the owner, not to nobody. A session writes to any session of its
maker's task, the one that made its task included, whoever its writers
are. A pod made for one session that names none (its environment
stripped) writes to the owner as that session, by its token. A message
forwarded to the session that took a task over says to answer it with
`dispatcher reply` and its own id, so that an answer to the owner's
message stays his.

**A notice.** The image's wrapper of `notify-owner` asks the dispatcher
first (`dispatcher notice --maker`, `POST /v1/notices/maker`), with the
words it was given. Which session asks is the pod's token's (its labels),
never the caller's word: a pod made for one session only. Where that
session has a maker, the notice's title, text, link, urgency and
importance are sent to the maker as a message (`taken.via:
notify-owner`, so the maker is told it was a notice), the wrapper prints
what the dispatcher said and exits 0, and neither the installation's
command runs nor a call is recorded: the message is the record. The
dispatcher answers `owner` (exit 3) otherwise, and the wrapper runs as
before. Any other end (no dispatcher reached, one from before this, words
it refused) fails open: the owner's, as before. A standing pod, with
several sessions and no session on its labels, and a job's pod are the
owner's, as before.

**The notice names who acts on the answer.** The notice of any message
to the owner from an agent says at "To answer" which session the answer
goes to: "To answer agent desk's session tenant-isolation (486d247a),
which acts on your answer: dispatch reply ID". That is the sender, the
one he talks to. By the rule above a lead under another session no
longer reaches him, unless every session above it is gone, which the
notice says.

**The first turn says whom to ask.** A session of such a task is told,
beside who gave it: "Questions: ask session/ID (agent/NAME), which made
this task ...; a message to the owner from here goes to it (dispatcher
send owner, notify-owner), and it decides what goes to the owner"; a
child, its parent task's session.

## Consequences

- A lead's question reaches the session that has the request's context,
  which answers it or asks the owner once, in its own words. The owner
  hears from the session he talks to.
- A child's message to the owner goes to its parent's session. A child of
  the owner's conversation reaches that conversation, which is woken for
  it as for any message (ADR 0118), and tells him itself where it must.
- A maker wakes for its tasks' questions; a wake one starts counts
  against the sender's runs (`runsPerSender`), as any new message's does.
- The installation's lead skill should say to ask the session that made
  the task: the dispatcher brings a message to the owner there anyway, and
  the skill's wording saves a round.
- `dispatcher notices` does not list a notice the wrapper sent to a maker;
  `dispatcher message ID` and the log's `message.sent` (with `taken`) do.
- An agent image from before this records a call as before, and its
  notice goes to the owner; the rule for messages holds at once.
- A notice can reach both: where the dispatcher sent it to the maker but
  its answer did not reach the wrapper in time (15 seconds), the wrapper
  fails open and the owner gets it too. Where every maker is gone, the
  owner's notice from `notify-owner` does not say which were passed (the
  message does).
- A message taken to a maker that starts a run counts against its
  sender's runs, and past `runsPerSender` waits for the owner's lift like
  any other, where before a message to the owner was never held.
- A lead that answers the owner's message with `dispatcher send owner`,
  not `dispatcher reply`, sends it to its maker: the message it answers
  is what tells an answer apart.

## Later work

- **An ask for more.** `dispatcher task ask` from a top-level task an
  agent's session made still goes to the owner, though the agent that
  made it may now give it a later budget or deadline (ADR 0137, which
  names this as its own later work). It can go to the maker the same
  way, with the owner where the ask is past the maker's `addsBudget`.
- **An escalated task.** `dispatcher task state ID escalated` tells the
  owner, as before; for a task with a maker it could tell the maker first.
- **A standing pod's notify-owner.** Its token does not say which of its
  sessions called; it stays the owner's.
