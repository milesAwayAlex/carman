# new-after-stop-noise: After a planned stop, an idle session woken on demand is not "not back", and a reply to the dispatcher's own note is refused in plain words

Status: Proposed (2026-12-18). Adds to ADR 0135 (what came back at a
window's end), with ADR 0136 and 0161 (what a session waited on when its
pod went) as the measure; and to ADR 0045 (messages): an answer to a
message the dispatcher sent of its own.

## Context

After the planned stop of 2026-12-17 (a maintenance window of three
minutes, the VM stopped and started), two false signals:

- The notice at the window's end said "Not back yet: session 417c2398's
  pod (agent-studio)", and its grace would have told it again as a
  failure. That session was the owner's attended conversation (ADR
  0118), idle when the VM stopped. Its pod is not meant to come back by
  itself: it is made when the owner goes to it or a message comes. ADR
  0135 counts a session's pod back only when the session has a pod
  again, so every lifecycle session idle at the stop, whose pod is made
  on demand (storage hot or cold), was told for no fault.
- A lead session woken by the dispatcher's note after the restart (a
  message from `dispatcher`) answered it with `dispatcher reply`, and was
  refused: "no such addressee: there is no agent \"dispatcher\"". The
  delivery also told it "This is from the dispatcher itself, which you
  asked to tell you this", followed by nothing about answering; a
  session's habit is to answer a message.

## Decision

### 1. Not needed back: a session idle at the stop, woken on demand

When a held failure is a lifecycle session's pod (a `job.ended` whose
task names `TASK_SESSION`) and the session has no pod since (ADR 0135's
check), the dispatcher reads the session's record and judges it by what
it waited on when its pod went, ADR 0161's measure:

- **Expected back**, and not back until it has a pod again, if any of
  these holds: it was in a turn (a failed turn on its record, which
  Revive takes up; a record still in a turn on the pod that went; or the
  runner's `lifecycle.session.hot` for it since that pod started saying
  it was in a turn, as for a turn already cut at a limit, which gets no
  failed turn);
  its pod was held for its registered commands (`held`); a registered
  command ran in that pod and ended with it (no code; ADR 0136's note
  wakes it) or is still on record as running; a wake is on its record
  (a message waiting for it, an attach asked; not a compaction's); it
  has an open child task; a message asked for at a time waits to be
  sent to it. The window's `show` and the told notice say which.
- **Not needed back** otherwise, where its storage is `hot` or `cold`
  (or still on record on the pod that went, idle: the runner puts it
  hot a minute or two after): it counts with what is back (`Back` with
  `on_demand`, "not needed back: idle when its pod went, with nothing
  that wakes it by itself; its pod is made when it is woken"), is
  settled as back, and is told nothing of after the grace. The notice at
  the end says, beside the count of what is back, how many sessions were
  idle and are not needed back; `maintenance show` marks each `idle`.

A session that ended, was handed over, archived or forgotten, and any
session where the dispatcher has no lifecycle records, is judged as
before. A record that cannot be read leaves the session expected back,
said in how, and the window's other holds go on.

### 2. A reply to the dispatcher's own note is refused in plain words

Of the two ways the brief allowed (accept and record an answer that goes
nowhere, or refuse it saying the note needs none) the smaller is taken:
**refused**. A message whose sender is `dispatcher` (a restart's note, a
message that waits, a limit, a timed message refused, a message sent on)
has nobody who reads an answer; accepting one would need a new state of a
message (recorded, sent nowhere) in the log, the inbox and `peers`.
Refusing it is a few lines in one place, recorded as every refusal is
(`message.refused`), with words that say so: "message ID is the
dispatcher's own note, which needs no answer: nobody reads an answer to
it, so none is sent. Do what it says, if anything; to tell someone
something, send it to them (dispatcher send TO 'TEXT')". A message the
dispatcher sent on for a session that handed its task over (`fwd-ID`)
names the original to answer instead. The owner's answer is refused the
same way.

The note's own text says so as it is handed over: the dispatcher's
messages are no longer followed by "which you asked to tell you this",
but by "it needs no answer, and dispatcher reply to it is refused. Do
what it says, if anything" (one sent on, once or more: answer the message it brings, by the
original's id).
The owner's notice of a message from the dispatcher no longer gives a
`dispatch reply` command; it says the message needs no answer.

## Reversible, and decided here

- Open child tasks, and a message asked for at a time however far off,
  keep a session expected back (the brief names them), so such a session
  idle at the stop is still told after the grace if nothing woke it.
  Dropping either is one line in `maintenance.waited`.
- A wake on the record (a message waiting, an attach asked) also keeps it
  expected back: something should have woken it. Not in the brief; it
  tells more, never less.
- The judgement reads the record when the window ends and again at its
  grace, not a copy taken at the stop: what the stop's reconciler writes
  (hot, a failed turn, commands ended) says what the session was doing.
- Accepting an answer to the dispatcher (recorded, sent nowhere) can
  replace the refusal later without changing a record.

## Consequences

- A planned stop no longer tells the owner of his own idle conversation,
  nor of any idle lifecycle session whose pod is made on demand; one at
  work at the stop is told as before if it is not back.
- A session that answers the dispatcher's note is told plainly that no
  answer is needed, and why; the note says so before it answers.
- Checked: `internal/dispatch/maintenance` (each case: idle hot, cold or
  not yet put off the pod; in a turn; a command; held; a child; a timed
  message; a wake; archived and ended as before; woken since; no
  records); `internal/dispatch/notice` (the incident: the idle
  conversation counted back and not named, the session in a turn named
  and told after the grace); `internal/dispatch/pgxdispatch` (an answer
  to the dispatcher's note and to one sent on refused in those words and
  recorded, the owner's too, anybody else's answered); `internal/dispatch/message`
  (the note's words as handed over).
