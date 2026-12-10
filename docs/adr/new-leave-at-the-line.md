# new-leave-at-the-line: An account at its weekly line is used up for the sessions bound to it too

Status: Proposed (2026-12-10). The owner: "can we make the accounts with
99% weekly limit used to be considered used up? i don't really want to
hit the refusals, so compacting as soon as we hit 98 or 99% and stopping
using the account sounds like a safe move. is it hard to build? if it is
don't do it, but if it's easy, nice to have". Amends ADR 0088 (when a
binding moves).

## Context

Where sessions are bound to accounts (ADR 0088), an account whose
seven-day window is at 98% by its last reading, or whose model's own
weekly limit is at 97%, takes no new session. The sessions already bound
to it stay until the API refuses it, or answers it past the limit on
extra usage. A refused session's turn is cut, and is sent again on
another account with its whole prompt written there anew; one answered
on extra usage is paid for apart from the plan. The way a session leaves
an account past a limit with `extraUsage: compact` already exists: a
large session whose harness can be asked stays, the pod's watcher types
/compact, and it moves small; a small one moves at once.

## Decision

**A reading at the line moves the sessions bound there.** With
`egress.model.accounts.leaveFull`, when the last reading of an account
(an answer's headers, or a reading in the dispatcher's log) shows its
week at `weekFull` or past it, the account is used up for every session
bound to it; at `ownFull` of a model's own weekly limit, for that
model's sessions. They leave it as from an account past a limit and
answered on extra usage, by the same path: a large session that can be
asked is kept to be compacted (`leaving`, marked `line`, the watcher's
words saying the account is nearly at its weekly limit), within the same
bounds of requests and time, and moves when it has; a small one, and one
that cannot be asked, moves at once. They are moved when a reading
shows it (an answer of the account's, or the dispatcher's log, looked at
every 15 seconds in the manual mode live binding needs, every minute
otherwise), not only when they next ask. Where it is moved by a reading
and not at its own request, its prompt is taken to be cached until an
hour after its last request, which wrote it there.

**Only to an account with room.** A session leaves an account at its line
only for one that does not rest for its model and has room by a recent
reading (the five-hour window under its ceiling, the week under its
line, the model's own under its line), read within twice `readEvery`
(2h as shipped): in the manual mode the meter reads no account itself,
and an account with no traffic is known only by its last answer or the
hourly usage reading. Each is judged by its own reading's time: an
answer of one model reads the account's week, not another model's own
limit, so the meter keeps when each model's own limit was read (from
the answers of that model, and the log's reading of it). Where the
destination has an own limit for the session's model, or the session is
at that model's own line, that limit is to have been read within the
same bound; one never read for the model is not left for at the
model's own line. Where none has, it stays, is told once (`stays`,
`line`, saying why: none has room, or the one that had was read too
long ago), and is not asked to compact for nothing; it leaves at the
next reading after one has room.

**A hold by name is above it.** The sessions of an agent an account is
held for by name (`account hold --for`) neither leave nor are asked to
compact. Whether the agent is held is asked of the proxy's own word at
the time (the source a request's hold comes from), not of the session's
last request: a hold placed between two requests, or a meter that
started again since, keeps them where they are. A session already kept
at the line to be compacted when its agent is held stays at the next
reading or its first held request, whichever comes first (`stays`, not
compacted: the dispatcher stops waiting for its compaction); once
the hold is gone it is at the line as any session, and is asked again.

**Nothing rests.** The API has refused nothing: the account does not rest,
and nothing is withheld from what its answers say. A line ends when a
reading shows the window under it, or at its reset; a session kept to be
compacted then stays (`stays`: under its line again, not compacted, and
the dispatcher stops waiting for its compaction), and is asked again if
the line comes back. A limit the account
already rests for (refused, or answered past it on extra usage) is a
rest, told and left as one, and not also told as at its line.

**Recorded and told.** The account is recorded once for each reset as
`full` (in `model.binding`, or `model.binding.would` in shadow), with how
many sessions the limit binds there; the table keeps what was told, so a
meter that takes it up does not tell it again. A reading's reset moves by
seconds between answers: resets within an hour of each other are the
same one, for the account's `full`, a session's `stays` and the
compaction it was asked for. The last two are of the account the
session was on: moved to another account, it is asked to compact, or
told that it stays, at that account's line, whatever its reset. Where bindings decide and
some session is bound there, the owner is told in a line, as of a rest.
Each session's move is `moved` with `line`.

**Values.** `weekFull` (0.98) and `ownFull` (0.97) are the lines, used
also for new sessions and by the account rules (ADR 0078), as before.
`leaveFull` not set is on where `extraUsage` is `compact`, off
otherwise; set, it is what it says (on without `compact`: every session
moves at once, uncompacted).

## Consequences

- A session no longer reaches the refusal at the end of an account's
  week where another account has room: it moves a little earlier, small
  if it can be compacted.
- Near the end of every account's week there may be nowhere to go: the
  sessions then stay, as before this, and the refusal or extra usage
  comes as before.
- A person's hold of an account at its line (`account hold`, ADR 0078's
  manual mode, for everybody) brings the sessions to it, and the next
  reading moves them off again, as a refusal does after a hold; a hold
  for named agents is above the bindings, and their sessions stay.
- An account that nothing has read for two hours is not left for: near
  the end of the week a session may stay on an account at its line
  while another, unread, has room, until the usage reading or an answer
  reads it.
- A session at a model's own line leaves only for an account whose own
  limit for that model was read within the same two hours. The usage
  reading reads models other than the cheapest every `everyHours` (6h as
  shipped), so it is mostly the answers of that model's sessions there,
  new sessions placed there included, that read it.
- The compaction asked for at the line is paid for within the plan, on
  the account at its line: it brings that account a little further
  toward its limit.

## Open points

From the review of the first build (740c3d6), not done here:

- A session told that it `stays` at the line (nowhere to go) is told so
  again, once, by a meter that has started since: what each session was
  told is not kept in the table.
- A line whose reading carries no reset (an own window without
  `resetsAt`) is kept, and told, once and never again in later weeks; so
  is a session's `stays` for it. Such a line could be forgotten after a
  week, or not kept.
- Where a rest ends (the account "rests no more", ADR 0088) a session
  kept to be compacted for it stays without the dispatcher being told
  (no `not compacted`), so a compaction still wanted may be typed until
  its time; at the line this is now told.
- The `full` record's count of sessions includes those that do not
  leave (held by name, sent to find out whether an account rests,
  already leaving); its words say so.
- A hold of an account at its line for everybody brings the sessions to
  it until the next reading (Consequences); ADR 0088 and the values
  describe a hold as above the bindings, which is true only of a hold by
  name.
- The chart does not check the range of `fiveHourCeiling`, as it now
  does `weekFull` and `ownFull` (on main already).
