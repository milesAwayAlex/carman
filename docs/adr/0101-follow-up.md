# 0101: A message to a finished task's session is a follow-up; the task is not reopened, and the session knows where its history is

Status: Proposed (2026-12-06). Supersedes the part of ADR 0100 that
reopens a finished task ("Resuming a session of a finished task reopens
the task", with `dispatcher task reopen` and `sessions.maxReopenings`).
The rest of ADR 0100 stands: a session is resumed from any tier, an
archive is forgotten at its age, a task held after its hand-over keeps
its volume and its messages, and six sessions' pods run at once. Amends
ADR 0099 on where a session's last turn is kept.

## Context

ADR 0100 had a message to a session of a finished task reopen the task:
open again, its result cleared, a budget given, finished again by its
session. The owner, 2026-12-06: "why do we need to reopen the task on
resuming a session? the use case here is that the task is done, but i
want to ask a question, or request a report or estimate. the session
then either answers the question, generates the report, and goes away
after idling. if we reopen the task, how do we re-close it?"

Reopening made a finished result changeable, had the session finish its
task a second time after answering a question, settled a child again or
handed it to the owner, and needed a cap on how often others could
reopen (a loop between agents spends a budget each time).

He asked too: "let's make sure the old transcript is still available, and
the new session knows where to search - we don't want to be blindly
oblivious." At a hand-over the successor takes the predecessor's volume,
so the predecessor's transcript is on it (ADR 0099), but nothing told the
successor where, the hand-over's text was only in the dispatcher's
records, and every session on a volume wrote its last turn to the same
`/session/last-turn.jsonl`, the successor's overwriting the
predecessor's.

## Decision

### A follow-up resumes the session and leaves the task finished

A message to a session whose task is finished (done, failed or
cancelled) is a follow-up. The task's latest session is resumed, by its
id, with its conversation, from whatever tier its storage is on (as ADR
0100 resumes it). A message to an earlier session of the task (one that
handed it over) goes on to the latest, whose volume holds the earlier
sessions' transcripts. The session answers, its pod waits out its grace
as after any turn, and goes: the follow-up has ended (unless a message
started a pod for it again meanwhile, whose going ends it). Hot, cold and
archive come again on their clocks, which start again from the
follow-up: cold at the binding's lapse after its last request, archived
14 days after it ended (the archive's clock is the later of the task's
finish and the session's end), forgotten `sessions.archiveDays` after
that archive was made, which replaces the one before.

The task does not change: its state, result, finish, budget and deadline
stay, and a child stays settled as it was. What is recorded:

- On the session while it is on, `Session.FollowUp`: who asked, the
  message, when, the tier it came from, its budget, and the session's
  usage at its start; and `Session.Resumed`, what its pod's first turn is
  told.
- On the task when it ends, appended to `Task.FollowUps`: who asked,
  when, the message, the session, the tier, when it ended, what it used
  (the session's usage since its start, weighted) and its outcome
  (`answered`; `cut` at its budget; `failed` when a turn of it failed).
  `dispatcher task show` lists them.
- Events `lifecycle.task.followup` and `lifecycle.task.followup.ended`.

**A follow-up is charged to whoever asked it**, not to the finished
task's tree, whose budget was for its own work. Asked by a session of an
open task (a parent's session asking a finished child, say), it is work
done for that task: its usage counts to that task's, and so to its tree
and its budget, and it is held by that task's limits as its own work is.
Asked by anyone else (the owner, his machine, a standing session, an
agent by name), its usage is on the finished task's `FollowUps` only and
counts to no open tree; otherwise anyone who may write to a finished
child's agent could spend its open parent's budget and put the parent on
hold (the review's probe). The finished task's own usage stays what its
work used. A meter record that arrives after the follow-up ended, stamped
with a request from within it, is the follow-up's still (records reach
the log a minute or two late).

The session is told, at its first turn, that the task stays finished,
who asked, what it may spend, where its storage came back from (and, from
an archive, what was put back and what was dropped), and where the task's
history is (below); not to finish, reopen or hand over the task; and that
what asks for new work is a new task, which it says in its answer.

A failed turn in a follow-up is not woken again (ADR 0099's revival is
for open tasks); the follow-up ends `failed` when the pod goes. A message
while a follow-up is on goes to the session as to any running session,
in the same follow-up. One routed to it as its pod was going, and so not
delivered, is routed again when the follow-up ends, and asks a follow-up
of its own (not after a cut, which it would only start again).

**Who asks one.** As ADR 0100 had for reopening: anyone who may write to
the task's agent (ADR 0047's `writtenBy`), by a message to a session of
the task; not the dispatcher's own messages, not a session of the same
task (a timed message a session set before it finished), and not an
answer but the owner's (it waits with the session and is read when the
session is next resumed). A cancelled task's session answers one too: it
stays cancelled, and a question about what it got done is what a
follow-up is for.

**New work is a new task.** A follow-up does not take up the task again.
New work is a new task that follows the old one: `dispatcher task create
'TITLE' --follows ID ...` (`NewTask.Follows`, a finished task only,
shown by `task show`), made by whoever may make a task (the owner, his
machine, an agent with the grant, or a message to the agent by name).
Its session starts on its own volume; the old task's record is read with
`dispatcher task show ID`, and a question about the old work is a
follow-up to the old session. Nothing reopens a task: `dispatcher task
reopen` and the API's `reopen` action are refused, saying what to do
instead.

### Each follow-up is bounded on its own: `sessions.followUpBudget`, 5M

A follow-up may spend `sessions.followUpBudget` weighted tokens (ADR
0064) from its start, 5,000,000 unless set; one charged to an asker's task
no more than that task's tree (and every tree above it) had left when it
was asked, and none when a limit holds the asker's task (its budget spent
or deadline passed: refused, saying which task to give more). Each minute
the dispatcher looks at the follow-ups that are on; one past its budget,
or whose asker's task a limit has come to hold meanwhile, is ended `cut`,
its pod stopped, and its asker told, if the owner or a session (an agent
by name would be given a task by the message), that more is a new task
that follows. With a bound on each, no cap on how many is needed: each
one is asked by someone who may write to the agent and can spend no more
than its budget, and an answer does not start one, so two sessions
answering each other do not loop.

**Why 5M, not `sessions.messageBudget` (20M).** A message's budget is
for a task: work from an empty conversation through to a result. A
follow-up is one question, a report or an estimate on a conversation
that exists. What it costs, in weighted tokens: its first request writes
the whole prompt to the cache again (the cache is gone after the hot
tier's hour), at most about 200,000 tokens before the second compaction
hands the task over, so 250,000; each later request reads that prompt
from the cache at a tenth, about 20,000, plus its output (2,000 tokens,
10,000 weighted). A report that takes forty requests is about 1.5M; 5M is
some 150 requests at the largest prompt, or a follow-up that compacts
once and goes on. Past that it is not a follow-up but work, and it is
the new task's budget that should hold it. A quarter of a message's
budget keeps what one asker can spend on a finished task without the
owner well below what a message to the agent by name already gives.

### The history is on the volume, named, and kept

- **Each session's last turn is its own file**,
  `/session/turns/SESSION.jsonl`, written over at each of that session's
  turns and never by another's. `/session/last-turn.jsonl`, written by
  sessions before this record, is left where it is and named.
- **Each hand-over is a file**, `/session/handovers/N-FROM.md` (N its
  place among the task's hand-overs, FROM the session that gave it), with
  who gave it to whom, when, why and its text, written by every pod of
  the task at its start when it is not there yet, and never written over.
- **The cold copy and the archive keep them.** The cold copy is the whole
  volume. The archive keeps `projects/` whole (every session's transcript
  on the volume, the predecessors' too) and every file in no repository,
  which `turns/` and `handovers/` are. `scripts/check-session-tier.sh`
  checks both with a predecessor's transcript, two last turns and a
  hand-over on the volume, and the supervisor's test puts back an archive
  made by the real reduce and finds them.
- **The successor's first turn names them**, and so does a follow-up's:
  for each of the task's sessions, the path of its conversation and its
  last turn on this volume (or that nothing of it is there), the path of
  each hand-over, and how to search them (`grep -l 'WORDS'
  /session/projects/*/*.jsonl` finds the conversations, `grep -n 'WORDS'
  FILE | cut -c1-400` where, each line a JSON record; `dispatcher task
  show ID` gives every hand-over and follow-up from the records). A
  follow-up to an archived session is told the same once its storage is
  put back; a forgotten one is told what is left (the hand-overs, written
  again from the records).
- **No command of its own.** A `session transcript` command would print a
  path the note already gives, and searching a JSON-lines file is what
  grep does; it can be added if sessions are seen to search badly.

## Consequences

- A finished task's result is final; what was asked of it afterwards,
  and what that cost, is on its record beside it.
- `sessions.maxReopenings`, `Task.Reopened` and `Task.ReopenHeld` are
  gone. A record a dispatcher wrote under ADR 0100 (the same day, behind
  the lifecycle's switch) loses its list of reopenings when it is next
  written; nothing reads it.
- Anyone who may write to an agent can spend up to 5M weighted tokens per
  follow-up on a finished task's session, without the owner, as often as
  they write, charged to no open tree unless they are a session of one; a
  sender that loops is visible in `Task.FollowUps`, and the owner can stop
  the agent from being written to (`writtenBy`).
- A task's usage is what its own work used; what was spent answering
  follow-ups is beside it, each with whom it was charged to.
- A message whose wake the runner refused in the moment between a
  follow-up's end and the routing again of what waited (a wake already
  submitted) waits for the next message to the session. One for an open
  task's session that missed its pod is woken again by the runner (ADR
  0099, Keeping a task going).
- A follow-up's work lands in its session's working directory, not in a
  task: a session that does new work despite its note leaves it there,
  recorded only as the follow-up's usage. The note, and the budget, are
  what hold it.
- Unproven on a cluster: a follow-up's end is driven by the pod's own
  `hot` report and by the runner's sweep for a pod that went without
  one, both unit-tested; the whole on a trial installation is not run.
