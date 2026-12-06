# new-limits-landing: What happens when legitimate work reaches a limit

Status: Proposed (2026-12-06). Amends ADR 0099 in what follows a budget,
a deadline, the cap of hand-overs and `sessions.maxChildren`, in the
length of the turn before a cut and from when it is reckoned, and in
children on the strongest model (one a task with no grant, not none);
and ADRs 0099 and 0100 in what a session is told when it waits for room.
The rest of those records stands. ADR 0101 (follow-ups, no reopening)
came first; its follow-up budget is as it decided.

## Context

The session lifecycle (ADRs 0099, 0100) bounds what sessions spend and
make: places for pods, sessions with a pod per agent, children per task,
budgets, deadlines, hand-overs, follow-ups (ADR 0101, which removed
reopening and its cap). Each bound was written to stop
a runaway. Not all of them said what happens to work that is going well
when it reaches one. The owner, 2026-12-06: "limits are important to
manage risks of running agents, but one question to always keep in mind
is what happens when we hit them during legitimate work. i don't want
tasks tripping over the limit and coming back to me half-baked, or
worse." And on the strongest model: "i'm fine with us using Fable, for
what we really need it for, eg if an Opus agent cannot make a decision
even after gathering data, it's a defensible decision to start a Fable
agent and hand it the available data, rather than escalating to me
directly. the Fable agent has an option to escalate if it deems
necessary."

Before this record, as built:

- A session that waited for room (`sessions.maxLive`) or for a place
  (`sessions.maxRunning`) waited, and was never told; neither did it fail.
- A budget or a deadline gave no warning. At the limit the session was
  told to spend nothing more and to hand over, and a turn still running
  five minutes after the request was cut. The request was timed from when
  it was asked, so a session idle when asked, whose wake waited for a
  place, could be cut moments into the turn it was woken for.
- Any task held at a limit, a child's too, was escalated to the owner,
  and the owner was told nothing; only the owner could give more.
- Past `sessions.maxChildren` a child was refused with "do the work in
  it, or ask the owner", and only the installation's setting could change.
- A child on the strongest model needed `hardChildren` on the agent's
  entry; none unless named.

## Decision

Five rules, then what each limit does under them.

1. **Room only waits.** A limit on places (`sessions.maxRunning`,
   `sessions.maxLive`) never fails work: what is held starts when there is
   room, and the session is told, with the first turn it runs after it
   starts, how long it waited and for what (no turn is run for that note
   alone).
2. **Budgets and deadlines warn first, then give a wrap-up turn.** At
   `sessions.warnAt` (80%) of a budget, or of the time from when a
   deadline was set, the session is told how much is left and to plan to
   finish within it or ask for more now. At the limit it is given one
   wrap-up turn: start no new work, commit and push, stop cleanly what it
   started, and write its status as the hand-over (what is done, what is
   left, where things are, what more the task needs and why). The cut
   comes only after that turn has had `sessions.handover.cutAfter` (now
   10 minutes, was 5), reckoned from the turn's start.
3. **A child's limit is its parent's to answer.** A parent's session
   gives a child more from its own remainder, without the owner. Only a
   top-level task's limit reaches the owner, and it reaches him as a
   message with the session's status, not a bare "budget spent".
4. **Asking is a command.** `dispatcher task ask ID [--budget N]
   [--deadline T] [--children N] [--strongest N] 'WHY'`, by the task's own
   session, sends its words and the task's standing (usage against budget,
   deadline, children, its progress line) to whoever gives it more, with
   the command that does: the parent's latest session, or the owner for a
   top-level task (and for `--strongest`, which only the owner gives).
   One ask an hour while none is given (`Task.Asked`, cleared by a
   grant), so a session in a loop does not fill its giver's inbox.
5. **A decision may go to the strongest model.** Each task not itself on
   the strongest model may start one child on it with no grant
   (`sessions.hardChildren`, 1), to make a decision its session could not
   make after gathering data: `dispatcher task create 'DECIDE: ...'
   --decide --brief-file FILE`, the brief being what was gathered. That
   child decides (finishes with the decision as its result's first line),
   or escalates to the owner, who is told, with the question and how to
   answer, and so is its parent's session.

### Each limit

**`sessions.maxRunning`** (6 pods of sessions at once, the installation's).
Legitimate work that reaches it waits in the dispatcher's pool, highest
priority first (a compaction, then a message's wake, then a first start);
nothing has a start deadline, so nothing fails. Each pod's start is
stamped with when it was asked (`TASK_ASKED`), and a start that waited a
minute or more has its session told at its first turn: "waited 7m for a
place among the installation's session pods (sessions.maxRunning: 6):
nothing failed, it only waited." A wrap-up turn keeps its whole length
however long it waited, since its cut is reckoned from its start.

**`sessions.maxLive`** (5 sessions with a pod per agent). A new task past
it is recorded and waits (`waiting for room: ...`), started oldest first
as room frees, as before; its first session is told how long its task
waited. A wake past it is refused at its start and kept by the dispatcher
to try again, as before; the first refusal is now on the session's record
(`RoomSince`, `lifecycle.session.room.waiting`, once), and the session is
told at its first turn how long it waited. A wrap-up turn at a limit is
not held for room, as a compaction is not: it is one bounded turn, and
holding it would let a limit's cut fall on a turn that never had the
chance to wrap up.

**`sessions.maxChildren`** (10 a task, every child it ever had counted).
Past it a child is refused, with how to go on: do the rest in this
session (the results of finished children are its own), or ask for more
with `dispatcher task ask ID --children N`. The owner, or the parent's
session up to what the parent may have itself, raises one task's
(`dispatcher task extend ID --children N`, `Task.ChildLimit`). Settling or
cancelling children still frees no room, so a loop that makes and cancels
children is still bounded.

**`sessions.hardChildren`** (1 a task; `hardChildren` on an agent's
entry as before). A task not on the strongest model makes one child on
it with no grant; a task on it makes none of its own (deciding is its
work already). Past that, the agent's grant (N in any 24 hours) gives
more, those children marked (`Task.HardGrant`) and counted apart; past
both, a child naming the strongest model is refused with the ways on
(another model; escalate the decision; `dispatcher task ask ID
--strongest N`), and one naming no model takes the agent's own, as
before. The owner raises one task's (`--strongest N`); a parent cannot,
since it would hand out what the owner reserved. The owner's own children
are not counted. What bounds the cost of a decision child is its budget,
reserved out of its parent's like any child's. A decision child
(`Task.Decision`) is told at its first turn to decide, or to escalate to
the owner what is his to decide (his preferences, money, a risk he has not
accepted, data that cannot settle it); its own escalation tells the owner
(the question, the brief to read, and `dispatcher send session/ID` to
answer), and tells its parent's session that it waits for him.

**Budgets: `sessions.messageBudget` and a task's own.** A task made of a
message has 20M weighted tokens unless the message gives one, as before;
any budget behaves as follows. At 80% of it (its tree's use, the meter's
records each minute) the session is told what is used and left and to
plan or ask (`lifecycle.task.warned`, once per budget value, so a budget
raised warns again near its new end). The warning is told only while the
session has a pod: a session with none is not woken for it (a turn on a
cold cache could spend much of a small budget's rest), and is warned when
its next wake brings a pod. A task held for room, for its giver or for
the owner is not warned; one waiting on something of its own is. At 100% the wrap-up turn. The
hand-over then holds the task for whoever gives more: escalated, for the
owner, when the task whose limit it is is top-level, and the owner is
told once with the hand-over as its status and the command to extend or
cancel; waiting (`waiting for its parent: ...`), for that task's parent's
session, otherwise, which is told the same with what it has left to
give. Tasks held only by an ancestor's limit are not told separately:
the ancestor's own hand-over carries the status. A parent's grant is
checked against its remainder (its budget less what it used and what its
children hold): a child's new budget may take at most what is left, and
the parent is told how much it may give when it asks too much. When a
grant frees a task but leaves one under it held by its own limit, where
the freed task's limit held it before, that one is told to its own giver
with its hand-over, as a new hold is; only those still held by another
task's limit are listed to whoever gave. A parent
that has too little asks for its own task in turn; the chain ends at the
owner.

**Deadlines.** The same, with time: the warning at 80% of the time from
when the deadline was set (made, or extended: `Task.DeadlineFrom`), the
wrap-up turn when it passes, the hold for the giver. A parent gives a
child a later deadline no later than its own.

**`sessions.handover.cutAfter`** (now 10 minutes). The wrap-up turn's
length. It is reckoned from the start of the first turn after the request
(`HandoverAsk.Turn`, set as the turn's report arrives), or from the
request for a turn that was running when it was made (the request
reaches a running turn between tool calls). Only a turn still running at
its end is cut, with the dispatcher's hand-over from its records. A
session idle at the limit is not cut, as before; the dispatcher hands
over for it after `sessions.handover.wait` (30 minutes), reckoned the same
way.

**`sessions.handover.max`** (5 hand-overs since the task was last let go
on). A task at the cap is held for its giver as at a limit: the owner for
a top-level task, its parent's session for a child, told with the last
hand-over; `dispatcher task extend ID` with nothing lets it go on, by the
owner or, for a child, the parent's session. Each session's hand-over is
written when asked, so nothing is half-done at the cap; the cap remains
what stops a task with no budget from chaining sessions for ever.

**`sessions.handover.compactions`** (the second compaction). Not a hold:
the session hands over and its task goes on at once in a new session on
the same volume, as before. Legitimate work loses nothing but the
conversation's detail, which the hand-over carries.

**`sessions.followUpBudget`** (5M a follow-up, ADR 0101). Unchanged
here: a follow-up past it is ended and its asker told that more is a new
task that follows. It changes nothing of its finished task, so nothing of
the task's work is left half-done; what it loses is its answer's rest.
(`sessions.maxReopenings`, which an earlier draft of this record covered,
went with reopening in ADR 0101.)

**Compaction before the lapse and cold.** Neither stops work. A
compaction that fails is tried again within its hour, then recorded, and
the session goes cold as any other. A cold session's wake restores its
volume first; a restore that fails refuses the wake and is tried again
with the tiers' backoff, so the work waits, and is not lost.

### What a session is told, in one place

Its first turn's note now says all of the above in a paragraph: the
warning and the wrap-up turn, `dispatcher task ask`, the children's limit
and how to go on, that a child's limit comes to it and how to give more,
the decision child, and that a session that cannot be started waits and
is told.

## Not in this round

- A wrap-up wake keeps a message's priority in the pool (50), below a
  compaction's. Its cut is reckoned from its start, so a wait costs it
  nothing but time; a session idle at the limit whose wake cannot start
  for `sessions.handover.wait` is handed over by the dispatcher from its
  records.
- A child held for a parent that does not answer shows as stalled in the
  owner's view after two hours (`StalledAfter`), which is how it reaches
  him; nothing reminds the parent.
- A follow-up gets no warning and no wrap-up turn before
  `sessions.followUpBudget` ends it: it is one question or report, and
  ADR 0101 bounds it as such. If cut follow-ups prove common, the warning
  and the wrap-up turn apply to it as they do to a task.
- A restore that keeps failing is retried for ever without telling the
  owner.
- A task that is no decision child and is escalated by its own session
  still tells nobody; the owner's view shows it first.
- An ask, or a held child's status, whose parent task has no live
  session (it handed over and none has taken it yet) goes to the owner,
  not to wait for the parent's next session.

## Consequences

- The owner hears of a limit only for a top-level task, once, with a
  status he can act on, and of a decision only when the strongest model
  could not settle it either.
- A parent's session can spend its remainder on a child that asks, as it
  could already spend it on a new child: no tree spends past its root's
  budget, as before.
- A task may start one child on the strongest model where it could start
  none. Its budget is reserved out of the parent's, so the tree's cost is
  bounded as before; the strongest model's own weekly limit is the
  owner's other guard (ADRs 0077, 0095).
- `sessions.handover.cutAfter` doubles: a session past its limit can
  spend up to ten minutes of a turn more, plus the meter's lag.
- Unit tests in `internal/dispatch/lifecycle/{records,runner,supervisor}`
  (each named R7): the warning at 80% of a budget and of a deadline, once
  per value; the wrap-up request, the owner told with the status for a
  top-level task and nobody for a child; a child's limit going to its
  parent, the parent's grant from its remainder and its refusals; the
  ask; maxChildren's refusal and its raise; one decision child a task,
  the grant beyond, the owner's raise, the escalation told; a capped
  child let go on by its parent; a wake held for room told how long, a
  pool wait told, a first start that waited told; a wrap-up wake not held
  for room and its cut reckoned from its turn. Not proven: whether a real
  model writes a useful status in its wrap-up turn, and acts on a warning
  (the first thing to watch when an agent is turned on); none of it on a
  trial installation.
