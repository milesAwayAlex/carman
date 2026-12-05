# 0092: A change of model by a session's harness is recorded, told to the owner when it puts the session off its model, and marked until it is settled

Status: Proposed (2026-12-05). Adds to ADR 0090 (a run says which model
answered it).

## Context

The owner, 2026-12-04, on the record ADR 0090 made: "what is there to
read the status line and fix it when it happens?"

Nothing was. A run's record says "asked for A, answered by B"
(`run.usage`: `switched`) and `dispatch status` lists such runs, for
whoever looks. And for a standing session not even that: the record is
read from the stream a run prints, and a session at a terminal prints
none. A standing session whose harness moved it to another model went on
there, for days if nobody noticed the line in its window.

The harness says so itself, in the conversation's record (the file it
adds to as the conversation goes): a line of type `system` with one of
three subtypes, read in the harness's own text (2.1.332) and, for the
second, in a record a pod's harness wrote (2.1.330):

- `model_fallback`, with a `trigger` (`model_not_found`,
  `permission_denied`, `overloaded`, `server_error`, `last_resort`,
  `model_blocked`), `originalModel`, `fallbackModel`: the model was not to
  be had. For the turn: the harness asks for its model again at the next.
- `model_consent_fallback`, with `choice` (`consent`, `switch_default`,
  `cancelled`), `originalModel`, `fallbackModel`, `persistedAsDefault`:
  the model needs usage credits the account has no consent for. For the
  session, and with `persistedAsDefault` the harness's default too.
- `model_refusal_fallback`, with `trigger`, `scope` (`session`, `local`),
  `originalModel`, `fallbackModel`: a request the model's safeguards
  refused, run again on another; with `scope: local` that one request
  only.

A person's `/model` writes none of these.

## Decision

**The session's hook reads its record as it grows.** The dispatcher's
hook already runs at the end of every turn and is given the record's
path. It keeps, for each session, how far it has read (a file of its own
beside the one that names the session's harness), and reads what was
added since: the three entries above, of the main conversation (not a
subagent's), and which model answered the main conversation last after
the last of them. At a session's start it marks the record's end, so
that what an older conversation holds is not told as if it had just
happened; where it has a place in that record already (the harness was
started again where it ran before) it reads on from there.

It looks three times, because the harness writes a turn's last lines
into the record after its `Stop` hooks have run (seen in a trial with
2.1.332: the turn's answer was not in the file when the hook looked, and
was a moment later): at the turn's end (`Stop`, `StopFailure`), which
finds all but the last lines; two seconds later, by the session's
listener (the hook the harness starts beside each turn's end to wait for
a message, which holds nothing up), so that a session that then stays
idle is not left unread until its next turn; and at the next turn's
start. A headless run has no listener: what its last lines say is said
by the run's own record of use.

It is bounded and cannot fail the hook: at most 16 MiB a look (of more,
the end), two seconds, no line over 1 MiB taken apart (such a line is a
tool's output), a line still being written left for the next look; no
record, no path or a place it cannot keep is nothing found.

**It tells the dispatcher only when there is something to tell**
(`POST /v1/sessions/model`): a switch, or another model answering than
the one it last told. Most turns it calls nothing. A dispatcher that
does not answer leaves what was found owed: it is told with the next
look, and the turn's end is said as ever. One that does not know the
call (an older one) is not asked again for an hour, so that no session
posts at every look to no end: the dispatcher is to go out before the
agents' image, or with it. What it refuses as no report is dropped, with
a line on the hook's standard error, and not sent for ever; where it
says the session is not that pod's, it is asked again ten minutes later.

**The dispatcher records each switch once**, by its entry's id, as
`session.model.switched`: the session, its agent and pod, the model
asked for and the model taken, the harness's cause and the line it
showed, when, and `by: harness`. Only the session's own pod (or the
owner's machine, of its sessions) says it. A model's name is taken as
said (cut to a word), whatever kind of name it is; an entry that is of
no kind a harness writes, or names no model, is left out and the rest
taken.

**The mark.** A switch that puts a session that was on its model onto
another sets a mark on the session's record (`switched`): what it asked
for, what it is on, why, and since when. Switches that follow while the
mark is there are recorded, change what the mark says the session is on,
and move neither what it first asked for nor the time: a model not to be
had for an hour falls back at every turn, and that is one time off its
model, not twelve. The mark is taken off when

- the model it asked for answers its main conversation again, whoever
  brought that about (the harness at the next turn, a person's `/model`,
  a new start): `session.model.back`;
- another model answers than the one it asked for and the one its
  harness moved it to: somebody chose (`session.model.settled`);
- the owner goes to the session: he has seen it
  (`session.model.settled`), and no list says it any more.

A request run again elsewhere (`scope: local`) is recorded and marks
nothing; so is a switch in a job's own session, whose run's record says
which model answered it. The answer to such a request comes from the
other model while the session stays on its own: the hook does not count
it as what answers the session, also where the record brings it only
after the turn's end, so that it is not taken for somebody's choice.

The mark, and who opened and closed a session (ADR 0091), are changed
under the record's lock by one call (`AmendSession`) and by nothing
else: a writer of the whole record keeps them as the record has them,
so one that read the record a moment before does not undo the change.

**The owner is told when the mark is set, through the dispatcher's
notices** (ADR 0043), so by the installation's `notify-owner` and under
the notices' own check of their words. Not for the switches that follow
while the session is off its model; and at most three times a day for
one session and twelve for all of one agent's sessions, the rest
recorded with why they were not told (`quiet`):

- a session: which session of which agent, what it asked for, what
  answers it now, the line the harness showed, and what puts it back:
  for a switch that stays, "/exit there, then carman go ID, which opens
  it again on its conversation, on the model it is started with there; or
  /model there", once the account has room; for one that is for the
  turn, that it ends by itself.
- a run (`run.usage` with `switched`): which routine of which agent,
  "asked for A, answered by B", and that nothing is to be put back: the
  work stands as done by that model and the next run asks for its own
  again. Low, whenever.

**The session is marked as needing him** in `carman go --list` and
`carman top` (and said in `dispatcher peers`): "its model was changed",
with what it asked for, what it is on, since when and why, busy or idle,
while the mark is there. A job's session is not.

## Said, not built

**An automatic remedy for a standing session.** The pod's watcher could
put a session back by itself: when the session is idle, nobody is at its
window, the switch is still on its record, and the cause is gone (the
account the session's requests go out on has room for the model, by the
meter's own readings). Two ways, and what could go wrong with each:

- *Reopen the harness on its conversation* (`agent-open --close`, then
  `--reopen`, which starts it on the model it is started with there). It
  loses what the harness held and the record does not: shells and tasks
  it left running in the background, a line somebody typed and did not
  send, the prompt cache (the whole prompt is written again, on the
  dearer model, which for a long session is most of what the switch
  saved). A message that arrives between the watcher's look and the
  close is taken by a harness that is about to end. And the harness's
  gate is asked again at the new start: if it still says no (it reads
  what the home's own file holds of usage credits, not the meter's
  readings), the session is switched again at its first request, and
  the watcher has a loop unless it tries once for a switch and not again
  for hours.
- *Type `/model MODEL` into its window*, as `/compact` is typed (ADR
  0088): the harness and all it holds stay. The cache is still written
  again, and the gate is still asked again.

Either undoes a choice: an entry whose `choice` is `consent` or
`switch_default` was answered by a person at the window, and only
`cancelled` (nobody answered) is the harness's own doing; a remedy
should leave the other two alone. Neither undoes `persistedAsDefault`,
which is in the home's settings (the platform's starts give the harness
a model, so it reaches only a harness started by hand there). And a
switch for the turn needs none: it ends by itself.

If it is built: the typed `/model`, for `cancelled` and for refusals
with `scope: session` only, once for a switch, in shadow first (what it
would have typed and why not, recorded), with the cause judged by the
meter's reading of the account the session is bound to.

**A scheduled job answered by another model: is the run not finished?**
For a routine that names its model as required, I would not make it so.
By the time the run's record says "answered by B" the work is done:
notes written, messages sent, a report made. Counting it not finished
sends the ladder to its next model, which does the work again, on yet
another model, beside what the first left. What such a routine needs is
that the work does not start on another model, and that is ADR 0090's
variable: with it the attempt ends before any work and the ladder goes
on openly. It is one value for the installation today; the owner is
advised not to set it for all (it also takes away the run-again after a
refusal). So the step that answers the question is that value for one
agent (`noModelFallback` on an agent's entry), for the agents whose
routines require their model, and until then the notice above: he knows
which run it was, and decides whether its work is to be done again.

## Consequences

- What a pod says of its own sessions is the pod's word, as its sessions'
  state is: a process in a pod can report a switch that did not happen,
  and the owner is told. It can do so for its own agent's sessions only,
  and what it gets is bounded: once while a session is marked, three
  times a day for a session, twelve a day for its agent.
- The owner who goes to a session that is off its model has dismissed
  it: if he leaves it there, nothing says so again until its harness
  changes its model anew.
- The entries' names and fields are the harness's and not documented;
  the third (`model_refusal_fallback`) is read from the harness's text
  alone. A harness that names them otherwise is one whose switches are
  not found: nothing is told, silently. A run's own record (ADR 0090)
  does not rest on them.
- A session started before its hook knew this is marked at its first
  look and told of from then.
- The mark is on the session's record until the model asked for answers
  again. A session that ended while on the other model keeps it, and is
  not said to need the owner while it does not run.
- A closing and this both change one thing of a session's record under
  its lock (`AmendSession`), and leave what its harness last said.
- Checked: `cmd/dispatcher` (what is found in a record, with the entry a
  pod's harness wrote: only the harness's entries of the main
  conversation, each line once across looks, the model that answered
  after, owed when not told, a line still being written, a long line,
  another file, more than a look reads; the hook at the end of a turn,
  with a dispatcher that does not know the call);
  `internal/dispatch/pgxdispatch` (who may say it, what is left
  out, once for an entry, moved again, back, a request run again
  elsewhere, names of another kind; told once for a row of twelve, for
  sixty said by a pod, three a day for a session and twelve for an
  agent; the mark settled by a third model and by the owner's visit, a
  job's session, and a stale copy of the record written over an
  amended one); `internal/dispatch/notice` (the
  notice's words for a session and a run, and what is none);
  `cmd/carman` (who needs him, the order, the lines).
- Tried in a trial with a real harness and no model
  (`scripts/check-model-switch.sh CONTEXT`): the harness gives its hook
  the record's path; an entry put into the record by hand, as a pod's
  harness wrote one, is found after the turn, recorded once, said on the
  session's line and made into one notice; the session opened again on
  its conversation with the model asked for is recorded as back.
- Not tried: on an installation; a real harness writing such an entry
  itself while its hook looks (it takes an account past a model's
  allowance, or a model that is not to be had).
