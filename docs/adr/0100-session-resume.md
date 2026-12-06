# 0100: Any session can be resumed: a finished task is reopened, from any tier

Status: Proposed (2026-12-06). Its reopening of a finished task (with
`dispatcher task reopen` and `sessions.maxReopenings`) is superseded by
ADR new-follow-up: a message to such a session is a follow-up, and the
task stays finished. Amends ADR 0099 in four
points: an ended session of a finished task can be woken again, an
archive is forgotten at an age, a task held after its hand-over keeps
its volume and what was sent to it, and six sessions' pods run at once,
not three. The rest of that record stands.

## Context

Under ADR 0099 a session ended with its task: a message
for it once the task had finished was recorded "not woken", and a pod's
start for it was refused (`runner/job.go`). The owner, 2026-12-06: a
finished session that cannot be resumed is "directly against my vision";
a session is a unit separate from the pod, hot, cold or archived, and
resumable from any of them.

The second review of the lifecycle (N5) found, besides, that a task held
at its budget or deadline after its session handed over lost messages
for the sessions before the latest, and usually its volume: the ended
session went cold at the binding's lapse, so the next started on an
empty volume unless the owner gave more within the hour.

And nothing said how long an archive is kept.

## Decision

### Resuming a session of a finished task reopens the task

A message for a session whose task is finished (done, failed or
cancelled) reopens the task, by the message's sender, and resumes the
session: by its id, with its conversation, from whatever tier its
storage is on. The owner reopens one too, with `dispatcher task reopen
ID ['WHY'] [--budget TOKENS] [--deadline 2h|TIME]`, and its session is
told why in a message, which wakes it.

**Why reopen, not a follow-up task.** A follow-up task linked to the
finished one would keep the finished record as it was, but it needs a
session, and a session belongs to one task: its usage counts to that
task's budget, its hand-overs are that task's, and the records end it
with its task. A follow-up would either move the old session to a new
task, breaking all three, or start a new session that forks the old
conversation under a new id, which is not the session resumed (the
owner's "session as a unit" is its id), leaves messages for the old id
to be forwarded, and writes the whole prompt to the cache again. Reopening
keeps one task, one session and one conversation, its prompt cache read
within the hour, and the usage where the budget counts it. What it costs
is that a finished task's result can change; so what it was is kept on
the task (`Task.Reopened`: when, by whom, why, the message, what state
and result it had), and a parent that had collected it is told.

**What a reopening does.**

- The task is open again, its result and finish cleared (kept in
  `Reopened`). It may spend, from what its tree has used, the budget the
  owner's reopening gives, or `sessions.messageBudget` (as a task made
  of a message) when none is given; a task with no budget reopened by
  the owner stays with none unless he gives one, and one reopened by
  anyone else gets `sessions.messageBudget`, whatever it had. A deadline that had passed is dropped,
  on record; the reopening may give a new one. The hand-over cap counts
  again from there, as after `task extend`.
- Its latest session is resumed: its end cleared, and what its next pod
  is to tell it (`Session.Resumed`). One that had handed the task over
  with no session after it (held, then cancelled) is followed by a new
  session started with that hand-over, as `task extend` starts one. A
  message for an earlier session of the task goes on to the latest, as
  for a task that goes on.
- A child whose parent is still open is to be settled again (its
  parent's session is told, and cannot finish until it is); one whose
  parent finished is handed to the owner, a root of his view. A limit of
  an ancestor that still holds (its tree's budget spent, its deadline
  passed) refuses the reopening, saying which task to give more.
- `lifecycle.task.reopened` and `lifecycle.session.reopened` record it.

**Who reopens.** Anyone who may write to the task's agent (ADR 0047's
`writtenBy`), by a message to a session of the task: a message to an
agent by name makes a task with a budget, and a reopening by a message
gives no more than that. Not the dispatcher's own messages, and not a
session of the same task (a timed message a session asked for itself
before it finished): those wait, as before, saying why. A cancelled task
only by the owner (a message from him, or `task reopen`): someone with
the right cancelled it.

Not by an answer, but the owner's. A session answers every message at
the end of its turn, so a message from a session of task X to a finished
session would reopen its task, and the answer would reopen X if X had
finished meanwhile: two reopenings and two budgets for a thank-you, and
more between models that write back. An answer to a finished session
waits with it, as a message for an ended session did, and is read when
the session is next resumed for another reason (a new message, or the
owner).

Not more than `sessions.maxReopenings` (3) times by others than the
owner and his machine since he last reopened the task (or ever, if he
has not): past that, a message waits for him, and he is told once, with
the command that reopens it (`lifecycle.task.reopen-held`). His
reopening clears it, and others may reopen as often again. This bounds
what a loop between agents, or one sender, spends on one task to that
many message budgets.

**From each tier.**

- *Hot* (its pod gone, its volume there) and *passed*: woken on its
  volume as any wake.
- *Cold*: its whole copy restored to a new volume (as before).
- *Archive*: restored from what the archive kept: the transcripts and
  the record whole; each repository with work not pushed as a bundle of
  its refs and HEAD, a patch of its changes, a tar of its untracked files
  and now also where HEAD was (`head`) and its remotes (`remotes`). The
  session's pod puts each repository back before the first turn, in the
  session's own pod and so with nothing the session could not reach
  already: cloned again from its bundle onto the branch it was on, its
  stash's latest entry back, its changes applied, its untracked files
  restored, its remotes set; the archive's own files of it moved to
  `/session/.archive`. The first turn is told plainly what was put back,
  what could not be, and what the archive dropped: the repositories that
  had nothing unpushed (now named in `pushed.tsv`, with remote, branch
  and commit, to be cloned again), the files repositories ignore (build
  output, caches, local settings and credentials such as `.env`, listed
  in `ignored.tsv`), and everything outside `/session`.
- *Forgotten* (below): nothing of it is left but its record. It is woken
  on a new, empty volume, as a new conversation under its id, with its
  task's record, and told that nothing was kept.

Every first turn after a reopening says that the session is resumed, who
reopened its task, what it was, and that the task must be finished again;
the turn's report clears it from the record.

### Archives are forgotten at an age

`sessions.archiveDays` (180; 0 keeps archives for ever): an archive this
many days after it was made is forgotten from the store by the archive
reconciler, a step of its own (`forget`, a Job of `session-tier` with no
volume, named `forget-SESSION-UNIX` and swept as the others). It forgets
only the snapshot the record names, and only when the store says it is
that session's archive: host `sessions`, tagged `session=ID` and
`tier=archive`; anything else is refused. A failure is tried again with
the tiers' backoff. The session's tier becomes `forgotten`, its record and
the archive's (snapshot, size, when it was made and when forgotten)
kept; the nightly backup's prune removes the data. Why 180 days: the
dispatcher's log keeps events that belong to no task 4320 hours (and a
finished task's 720), so an archive kept longer has nothing left in the
log to explain it; at 3 to 7 MB an archive and ten tasks a day, the store
holds about 1.5 GB a month of them, some 9 GB at the age. A snapshot the store
no longer has counts as forgotten (a try before, cut off), which the Job
and the dispatcher's log say. A wake while a forget runs waits for it,
as for an archive in flight: forgotten, the session is woken on a new
volume; failed, it is restored from the archive.

The reduce now reads a remote's address into what it keeps, so it keeps
it without what could be a credential (a URL's user, password, query
and fragment), in the copy's configuration it reads and in `remotes` and
`pushed.tsv`; the session's pod scrubs them again, for an archive made
before. And a repository inside a directory another repository ignores
(a clone kept in an ignored path) is reduced as one of its own, after
the outer, which used to drop it with its commits as an ignored path;
the put-back puts the outer back beside it.

### A task held after its hand-over keeps its volume and its messages (N5)

- While a task is held after its latest session handed it over (for the
  owner at a limit or the cap, or then for room), that session's volume
  is not taken cold, however long the owner takes.
- A message for any session of such a task waits, not only one for the
  latest; when a session takes the task over (`task extend`, room found,
  a reopening), what waited for each of the task's sessions goes on to
  it.
- A latest session that went cold before the task was taken over (before
  this rule, or held while a copy was in flight) does not leave the next
  on an empty volume: the next is restored from that cold copy (its
  record names the copy and the session it is of; the restore selects it
  by that session's tag), and its first turn says so. It does not archive
  that copy as its own.

### Sessions' pods: six at once

`sessions.maxRunning` goes from 3 to 6. A session resumed from any tier
is one more pod wanting a place, and the place is the installation's,
not an agent's. Measured over nine days of one agent's sessions (a pod
counted while in a turn and for the 90 s grace after): of the 119.6
hours in which it held any, it held more than three 3.7% of the time and
at most five 99.7% of it (nine at most, in one fan-out of children); at
3 it waited about 4.4 hours in those days, all of it in fan-outs, and
other agents' work queued behind it. The node sets the ceiling: six
CPUs, and memory for six pods at typical use (about 0.6 GiB each) and
even with all six running a test suite at once (about 8.8 GB, within
19.5 GiB). CPU is shared then, which slows work and fails none. A second
node raises it; an installation on a smaller node lowers it.

## Consequences

- A finished task is not final: the owner's view shows it open again,
  its earlier finishes in `Reopened`.
- Anyone who may write to an agent can spend one message budget per
  reopening, as a message to the agent by name already could, and no
  more than `sessions.maxReopenings` of them on one task without the
  owner.
- An answer that arrives after its addressee finished is read only when
  that session is next resumed; its sender knows from the message's
  record that it waits.
- A timed message a session set for itself and left behind when it
  finished does not bring it back; a sender who wants that writes again.
- What the archive did not keep stays lost: a forgotten session starts
  over with its record only, and a resumed archive lacks ignored files
  and pushed repositories until the session makes or clones them again.
- Unproven on a cluster: the put-back runs in the agent image's git as
  the unit test runs it against the reduce's real output, and the forget
  against a local restic repository (`scripts/check-session-tier.sh`);
  the whole on a trial installation is not run.
