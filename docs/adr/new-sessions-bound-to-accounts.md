# new-sessions-bound-to-accounts: A session is bound to one account while its prompt cache lives, placed by readings and moved only by the API's refusal; in shadow first, then live

Status: Proposed (2026-12-03). The owner: "i like the idea of sticky
sessions until cache expiration. it's a go in principle"; "in general the
5-hour bound accounts should be preferred over the 7-day ones. go to build
the system in shadow"; and, the same day: "once the account-switching
logic is ready, be sure to start using account A for new or reassigned
agents ... we should be preferring it". Stands beside ADRs 0077, 0078 and
0081, and changes none of them: see "How it stands to the others".

## Context

The proxy's meter holds one account for everybody (ADR 0078's manual
mode), and a person changes it. Two things went wrong that way. On
2026-12-02 one account's five-hour window was refused for fourteen minutes
while the other stood at one percent, until a person switched. And every
change of account costs every live conversation its prompt cache, which
is the account's: so a change made for one session's sake is paid by all.

The rules of ADR 0078 moved the one account on readings, and readings are
late or of the wrong account: they were switched off the day they went on.
An open-source proxy that pools accounts does it otherwise (read for this
on 2026-12-02): each conversation stays on its account, and moves only when
the API refuses that account, until the reset the API names. A refusal is
never stale.

What a request carries was tried with a real harness (2026-12-03): every
request of a session, its subagents', its forks' and its side requests',
carries the session's id (`X-Claude-Code-Session-Id`); a fork reads its
parent's cached prefix; the main thread asks for the hour's cache on every
request; resume and compaction keep the id, `/clear` makes a new one; the
harness's check of its quota is answered 429 with nothing of the standing
while real requests pass; and an interactive resume sends that check under
an id nobody uses again.

## Decision

**A session is bound to one account.** The meter keeps, for each session
id, the account it is on, its own model and when it last asked. Everything
that carries the id follows the binding. The binding lives while the
session's prompt cache can: it lapses an hour and five minutes after the
session's last request, of any kind, and the session is placed anew at its
next message.

**Placement, at first sight or after a lapse.** Among the accounts the
session may use (today every account the meter has; people and shared pools
come in at this one place, `Bindings.May`), those that do not rest for the
session's model, the first in an order that has room by its last reading:

- the order: accounts whose answers carry a five-hour window before those
  whose do not (a five-hour window not used is lost within hours; it is
  learned from the answers' headers, not configured), then the one whose
  week ends soonest, then by name. `egress.model.accounts.bindingOrder`
  names accounts to come first, in its order;
- room: the five-hour window under its ceiling (`fiveHourCeiling`, 85%),
  the week under 98%, and the model's own limit, where its answers carry
  one, under 97%;
- an account never read is tried only when no known one has room; when
  none has room, the first that does not rest; when every one rests, the
  one free again soonest.

Readings only place. They never move a binding.

**A move, only on the API's refusal.** A refusal is a 429 whose own
headers show a window of the plan's rejected: the five-hour or the
seven-day window, which are the account's, or another, which is the asked
model's own limit. The account then rests *for that limit* until the reset
the answer named (five minutes when it names none): for every model when
the window is the account's, for that model alone when it is the model's
own. A session bound there whose own model was refused moves at once, to
where it would be placed now; the other sessions bound there move at their
next request of a model the account rests for. Each moves once. Nothing
returns at the reset.

Not a refusal: any other status; a 429 that says nothing of the standing
(the quota check's); one whose windows are all allowed (a limit by the
minute); and one refused for something that is no window of the answer
(overage alone).

**A side request on another model** than the session's own, where the
bound account rests or has no room for that model, goes out on another
account for that request alone; the binding stays.

**The session's own model** is the one its main thread asks on: the model
most of its requests for the hour's cache name. A title asked first on a
small model does not make that the session's.

**What binds nothing.** A request with no session id goes out as today, on
the account held. A session is bound at its first real message: the quota
check (it asks for one token) and requests that are no message bind
nothing and take no turn, so an id nobody uses again is never placed.

**A hold is above a binding.** `dispatcher account hold NAME --for
AGENTS` wins for those agents: their sessions are neither placed nor moved
while it stands, and their requests go out on that account, a refused one
being refused. A binding they had is kept, not dropped: it lapses by its
own time, and if the hold is released before, the session goes on where it
was bound.

The account held for everybody (`dispatcher account hold NAME`) is, where
bindings decide, three things. It is where a request with no session goes,
and one of a session not bound yet. It is the account the sessions at work
are bound to when bindings begin to decide. And telling the proxy to hold
an account, the one held already too, brings every session to it at once:
every binding is put on it, its rests are forgotten (the API's next
refusal says if it still rests), and the command says, as before, that
every conversation loses its prompt cache. A session new after that is
placed as any is: to keep everything on one account for good, turn the
bindings off or name the account first in `bindingOrder`.

**It survives the meter.** The table is recorded in the dispatcher's log
when it has changed, every five minutes and when the meter is told to end
(`model.binding.table`); a meter that starts asks the dispatcher for the
latest and for what was told since (`GET /v1/meter/bindings`). It is
bounded: 2000 bindings, the one longest silent going first.

## Shadow, then live

`egress.model.accounts.binding` is `off` (the default), `shadow` or
`live`. By the owner's rule for anything that moves usage by itself, an
installation runs shadow on its real traffic first, its placements are
read, and live is turned on by the owner's word.

With `shadow` every request goes out exactly as without it, on the account
held or held for its agent, and gets the API's own answer. Beside that the
meter records:

- `model.binding.would`, a few a session: placed (with every account's
  reading as it was used, and what plain taking turns would have chosen),
  moved (the limit, until when, the answer's own standing, and the cached
  prompt the session would have had to write again), diverted, lapsed;
- `model.binding.tally`, every five minutes: what went out, by where it
  would have gone, by taking turns, and where it went.

`dispatcher account` says the last day of it: sessions by would-be
account, tokens by would-be account against where they went, the moves and
the cache they would have cost. `dispatcher account replay` puts the
refusals the log already holds through the rule that tells a refusal.

A shadow sees only the answers of the account requests really go out on.
A refusal there moves the bindings on that account; of an account nothing
goes out on, it knows what the log last held. It cannot show what the
other account would have answered.

With `live` (which needs `mode: manual`: the two rules of ADR 0078 do not
run beside it) the bindings decide:

- **Going live moves nobody.** The meter that starts live binds every
  session at work to the account held, which is the one it is on: the
  sessions the meter's own records of use name within the last hour and a
  little, and those a shadow's table held. What a shadow kept says where
  sessions would have been, and is not taken for where they are. They
  lapse as any binding does, and are placed by the order then.
- **A new session, or one whose binding lapsed, is placed, and its
  requests go out on that account.**
- **A refused request is sent again.** The request is kept whole while it
  is under way (up to 4 MiB a request and 64 MiB together; a longer one is
  passed on as it comes). When the API refuses it for a limit of its
  account, the account rests, the session moves (or, a side request, goes
  elsewhere for that model), and the same request is sent once more on the
  new account: the caller sees the answer, not the refusal. A request not
  kept, and one for which no other account is to be had, gets the API's
  refusal as it was. A request of an agent an account is held for is never
  sent elsewhere.
- **The owner is told** when the API refuses an account, once for each
  limit: one line, by the dispatcher.
- The same records are kept, as what was done (`model.binding`, and the
  tally and the table marked live), and `dispatcher account` says where
  things went.

Going back from live to shadow or off sends every request out on the
account held again: the sessions bound elsewhere lose their prompt cache
once.

## How it stands to the others

- **ADR 0078** (the proxy switches by two rules; a manual mode). Its
  rules move one account for everybody on readings; this binds each
  session and moves on refusals. They do not run together: the rules stay
  off (`mode: manual`), and the shadow runs beside the manual mode. The
  least time between switches is not used here: an account refused is not
  gone back to before its reset, which bounds moves at one a session for
  each refusal, with no timer. 0078's sending of one model's requests
  elsewhere is kept as the side-request rule above.
- **ADR 0081** (an account held for named agents): above a binding, as
  said.
- **ADR 0077** (the plan): unchanged. Its advice on which account to hold
  becomes, when bindings decide, a matter of the order and of each
  account's room; the owner's reserve and the priorities are the plan's
  still, and nothing here spends or keeps them.

## What it does not do

- In shadow nothing is sent again: what a move would have saved the
  caller is not seen there.
- Where the model's own limit is refused on every account, or every
  account rests, the session stays and its request is refused.
- Sessions on different accounts each write the prompts they share (the
  system prefix) once on each: not counted in the shadow's cost.
- A model's own limit is told by "another window in that model's answers",
  and its rest is kept under the model's name as asked: two names of one
  model would rest apart.
- Whether a harness asks for the hour's cache in every version is not
  known; where none of a session's requests do, its own model is the one
  it asked first.

## The checks

`internal/dispatch/meter/binding_test.go`: the rule that tells a refusal,
on the log's own two refusals (2026-12-02 20:37:51 UTC, the five-hour
window of an account; 2026-12-01 07:29:46, one model's own limit) and on
what is none; those two replayed through the bindings (every session moves
once and none comes back; sessions of the refused model move, the others
stay, a side request on it goes elsewhere); placement and its order; lapse;
ids nobody uses again; a hold; the table taken up by a new meter.
`binding_proxy_test.go`: through the meter itself in shadow, every request
goes out as held and a refusal reaches the caller as it was.
`binding_live_test.go`: live, a session at work stays, a new one goes out
on the preferred account, a refused request is sent again and answered, one
too long to keep is not, a held agent's is never, and a hold brings every
session to its account. `scripts/check-binding.sh CONTEXT`: in a trial with
the real proxy and meter and two made-up accounts on the stand-in, in
shadow (placement, the order, a refusal and the rest until its reset, a
lapse, a restart of the meter, every request on the account held) and then
live (a session at work stays, a new one really goes out on the preferred
account, a refused request is answered by the other, a hold wins, a hold
for the agent wins, a restart). `dispatcher account replay` against the installation's
log (2026-12-03): the 12-02 refusals, nine readings, one rest of account a
for its five-hour window until 00:00 UTC; the 12-01 one, a rest of account
a for that model alone.
Not tried: on the installation's own meter, in either mode; a real
harness against live bindings (a request sent again mid-conversation); a
subagent started by a subagent.
