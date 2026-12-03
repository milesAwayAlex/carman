# 0088: A session is bound to one account while its prompt cache lives, placed by readings and moved only by the API's refusal; in shadow first, then live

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
status is rejected and whose headers show a window of the plan's rejected:
the five-hour or the seven-day window, which are the account's, or
another, which is the asked model's own limit. The account then rests *for
that limit* until the reset the answer named (five minutes when it names
none): for every model when the window is the account's, for that model
alone when it is the model's own. A session bound there whose own model
was refused moves at once, to where it would be placed now; the other
sessions bound there move at their next request of a model the account
rests for. Each moves once. Nothing returns at the reset.

Not a refusal: any other status; a 429 that says nothing of the standing
(the quota check's); one whose own status is allowed, whatever a window of
it is marked (a limit by the minute); and
one refused for something that is no window of the answer (overage alone).

**An account answered past its limit rests too.** Where the account has
extra usage (paid for apart from the plan), the API does not refuse a
request past a limit: it answers it, 200, and the answer says its own
status rejected and the window rejected. On 2026-12-03, the bindings
deciding, an account at 100% of its five-hour window was answered so for
twenty minutes (229 requests), and then, past one model's weekly
allowance, for that model; no answer was a 429, so nothing rested, no
session moved, and nobody was told, while the other account had room. The
readings then did not say an answer's status, and the replay had taken
every rejected reading for a 429.

Such an answer is taken for the refusal it would have been: the account
rests for that limit until its reset, the session whose answer it was
moves for its next request (the answer itself is the caller's already),
the others bound there move as they ask, and a new session is placed
elsewhere. It is recorded and told as what it is (`rested` and `moved`
with `over`), and the owner's line says extra usage. Two things differ
from a refusal:

- a session moves only to an account that does not rest for its model.
  Where every other account rests, it stays where it is answered: extra
  usage, not a refusal; work in flight is finished, and the owner is told
  once;
- a new session, when every account rests, does what the installation
  says (`egress.model.accounts.extraUsage`). `avoid`, the default: it
  goes to an account the API refuses, the one free again soonest, and
  waits, whichever reset is sooner: money spent without the owner's word
  is the worse error. `use`: it goes to the account that answers. Where
  only accounts that answer rest, there is nowhere else, and it goes to
  the one free again soonest. The queue's hold and the admission rule
  agree: a model past its limit on the account its session would go to
  is held as one refused, and says why. The owner's line says which of
  the two the installation does;
- nothing is sent to such an account to find out whether it still rests
  (the hourly try): the message would be answered and paid for. Its rest
  ends at its reset, or when a reading of it shows the limit allowed.

A reading now says its answer's status (`code`), whether it was answered
past a limit (`over`), and what the answer said of the account's extra
usage (`overageStatus`: allowed or rejected, as the harness's own
readings name it). Of the proxy's older readings, a rejected one without
the mark of a refusal was such an answer. `dispatcher status` and
`dispatcher plan` say of each account whether it has extra usage and,
while it is past a limit and answered, that extra usage is in use and for
what; `dispatcher account replay` says "answered past its limit, on extra
usage" for those readings, not "refused".

An answer given just before a window's reset arrives after it, still
saying rejected for a window that is over: nothing rests for that. And
`dispatcher plan` advises no account whose extra usage is in use: it does
not say to switch to one, and says to leave the one held for another that
has room.

Read again by that, the two earlier cases in the log the first build took
for refusals (2026-12-01 07:29:46, one model's own limit; 2026-12-02
20:37:51 to 20:51:05, the five-hour window) were the same: no reading of
them carries the mark of a 429. The tests that replay them as 429s stand
as tests of a refusal. Up to then the installation had shown only the
answered kind; at 21:58:13 that evening came its first real refusal, a 429
for that model on that account, six seconds after its last answer past
the limit, and the bindings deployed then rested the account and moved
the session. Not known: the headers of extra usage on a real answer
beyond the status (the meter kept only the windows), and no header that
says "this answer was on extra usage" was seen, so none is read.

**A rest ends when the account itself says so.** The reset a refusal
named is not the last word: on 2026-12-01 an account refused one model's
own limit until three days later and answered it allowed, at nothing,
eight minutes on, its owner having reset the limits. An answer of the
account, or a reading of it in the log, newer than the refusal, that shows
the limit allowed ends the rest, and that is recorded (`woke`). A model's
own limit is shown only by that model's answers; a shared window an
answer no longer carries is gone, which is allowed. Only an answer to a
request sent after the rest began counts: a long prompt's first byte takes
seconds and a refusal none, so an answer let in before the limit arrives
after the refusal and shows the window allowed still (in the log, 97% and
allowed four seconds before the refusal of 2026-12-02). A rest is told
once, when it begins: refused again while it rests, it is at most made
longer.

*What asks an account that rests.* In shadow the account held goes on
being asked, and its answers end its rests. Live, nothing goes out on an
account that rests, so nothing would find out that it rests no more. Of
the ways to ask (the usage reading held to each account; a placement that
tries; nothing) the placement was chosen: an account that has rested an
hour is sent the first message of a session new then, once an hour, and
only a message kept whole, which is sent again elsewhere if the account
refuses it. It costs one refused request an hour and nobody sees it;
answered, the rest is over and the session stays, which is where the
order wanted it. The usage reading was not chosen for this: it is a
session like any other and is placed like one, and holding it to an
account would need the job to know of accounts. Nothing was not chosen: a
week's rest that ended early would cost the account's room for days.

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
(`model.binding.table`) every five minutes when something was done to a
binding, a quarter of a binding's life after it was last kept when
sessions only went on asking, and when the meter is told to end. A meter
that starts asks the dispatcher for the latest and for what was told
since (`GET /v1/meter/bindings`), and brings when each session last asked
up to the minute by its own records of use, so that a meter that was
killed drops no binding of a session at work. Until it has taken that up
it decides nothing: every request goes out as held, nothing is placed,
and it keeps no table of its own over the one there; it asks until the
dispatcher answers, and hears the log's word on which account is held
before it takes anything up (until then it holds the first by name, which
is not where the sessions at work are). It is bounded: 2000 bindings, the one longest silent
going first, and so many models' limits, rests and side requests for an
account or a session and no more.

A meter that has taken the table up keeps it as its own within five
minutes, with what it adopted and followed, so that `dispatcher account`
shows what is bound now and not the table of the meter before it. And
when each session last asked is brought up, by the records of use, before
a binding is judged to have lapsed.

The table says when the last word on which account to hold that its
bindings followed was said, and the record of a hold says it too. The
meter that takes them up follows a word said later than that, and no
other. The table's own time does not serve: a meter asks the log every
quarter of a minute, and keeps its last table as it ends after a word it
has not heard.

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
- **Deciding again moves nobody either.** A meter with bindings off keeps
  no table, so after live, off for a while, and live again, the latest
  table is the one kept when they last decided. It is taken up as it is
  (its rests, and its bindings that have not lapsed), and every session at
  work that it does not bind is bound to the account it is on, as at
  going live. So is, at any start, a session at work that was not bound
  yet. What this leaves: bindings off for less than a binding's life. A
  session the table binds elsewhere than the account held went out as
  held meanwhile and goes back to its binding's account, one more prompt
  written again; the log does not say that the bindings were off.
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

## Readings, the queue and the admission rule, where bindings decide

**A reading is of the account it names.** The meter says the account of
every answer it reads. The usage reading's own record names none: the job
is a harness, which sees no headers, and its session is placed as any
other, so its reading may be of another account than the one held. Such a
record was taken for the held account's. Now, from where the log's
readings begin to name their account, one that names none is nobody's by
default: the plan, the pace, the queue's holds and what the meter is
seeded with leave it out. Nothing is lost by that, since the meter reads
the same answer and names its account. Where no reading names an account
(one credential, or no meter), they are the held account's as before.

**The queue's holds and the admission rule judge the account new work
goes out on.** A run they admit is a new session, and live a new session
is placed, not sent to the account held. The meter says, each quarter of
a minute, which account a session new now would be placed on, and beside
it the models whose session would go elsewhere (an account's limit for
that model alone rests or is spent: of the models whose own limit some
account's answers have shown). While it says so and its bindings decide,
the admission rule paces against the readings of the account a session of
the task's first model goes to, and the queue holds an item by the
standing and the readings of the account a session of its model goes to,
in place of the account held. Without bindings, in shadow, before the
meter has taken up what was kept (it says no account then: everything
still goes as held), or when it has said nothing for five minutes, they
judge the account held as before. What this leaves: `dispatcher plan`
still speaks of the account held.

## Every account is read

With sessions bound, the hourly usage reading's sessions were placed like
any other, so they read the preferred account, and the other was read by
nothing once no session was bound to it: its reading aged all day, the
owner's view, the pace and the plan for it went stale, and the first
placement on it when the preferred one filled was made on an old reading.

**The reading job asks for each account by name, and the meter follows
that for the job alone.** Where the meter holds several accounts, the job
asks each model that is due once for each account, its request naming the
account in a header (`X-Egress-Account`; the harness sends what
`ANTHROPIC_CUSTOM_HEADERS` names). The meter sends such a request out on
that account when the caller's pod is the reading agent's, as the meter
itself knows the pod (by its address, told by the proxy at the socket: ADR
0087), and for no other agent: another's request that names an account
goes as it would have. The meter is sure of the pod before it follows the
name, as it is for a credential kept for named agents (ADR 0085): by a
list of the pods the cluster confirmed within seconds, so that a pod
given the address of a reading pod that has just ended is not taken for
it; not sure, it drops the name and the request goes as any other. The
chart refuses an agent of the installation named `usage` while the
reading is on. The header is taken off every request, whoever
sent it, and never reaches the API. An account the meter has not is
refused (400). The chart names the agent to the meter (`usage`, the job's)
where there are several accounts and the reading is on; the meter says so
to the dispatcher, which tells the job the accounts to read and when each
model was last read on each.

The other way was the meter sending a small request of its own for each
account, on a timer, with no job. It does not work on the model's API as
it is: a request no harness wrote is refused (429) with nothing of the
standing (ADR 0078 found it for the account not held, and the harness's
own check of its quota, one token long, is answered the same), and the
meter is not made to pass for a harness. The job is a harness, and is
there already.

This is the reading's, not a binding's: it is so with bindings off, in
shadow and live alike, wherever the meter holds several accounts and the
reading is on. In shadow it is the one kind of request that does not go
out on the account held.

- **It binds nothing.** A reading's request is not put to the bindings:
  no session is bound, placed or moved by it, nothing is told of it, it
  takes no turn and is not in the tally. Its sessions are left out of
  those adopted at a start.
- **Its answer is the account's word.** The meter records the standing
  under the account the request went out on (`usage.observed`, agent
  `usage`), which is what the plan, the pace, the queue and `dispatcher
  status` read for that account; what the job records itself names no
  account, as before. The bindings take it as any answer's.
- **An account that rests is read all the same.** A reading that shows
  the limit allowed ends the rest (`woke`); one refused leaves it, begins
  one if none was known (told once, the owner too), and counts as having
  asked the account. So the hourly try, a new session's first message sent
  to an account that has rested an hour, is seldom needed now for the
  shared windows: every answer carries them, and each account is read
  within the hour. It stays for a model's own limit, which only that
  model's answers show and which is read every `usage.everyHours`, and for
  an installation whose reading is off or failing.
- **What is asked, and what it costs.** A model is due for an account
  when no answer of that model on that account was read within its period
  (the proxy reads every answer, so the account sessions are on is seldom
  asked): at most one small call an hour for each account on the reading's
  own model, and one every `usage.everyHours` on each other model, each
  about what a reading cost before. On an account with a five-hour window
  a reading starts one if none is open, as the job did on the account it
  landed on; now on every account, so each such account has a window open
  most of the time, its reset moving with the reading and not with the
  first work on it.

Not done: the job's own record does not name the account (a job cannot
know where its request went; the meter's record does). A meter older than
this ignores the name, and a job older than this does not ask by account:
either way readings go as before.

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

A review of the first build (2026-12-03) found what is now in the
sections above; each finding has a test, most of them the reviewer's own
probe (`binding_review_test.go`, and in `cmd/dispatcher/binding_test.go`
the reading that names no account). `dispatcher account replay` now also
ends a rest where the log's next answer of that account shows the limit
allowed: against the installation's log, the rest of 2026-12-01 07:29:46
ends at 07:37:17, not on 12-04.

A second review, of that (2026-12-03), found three things for before the
bindings decide, and two edges of what the queue judges; they are in the
sections above, with tests in `binding_before_live_test.go` (here and in
`cmd/dispatcher`): bindings that decide again after being off adopt the
sessions at work; an answer that was under way at the refusal ends no
rest; a hold told just before a meter ended is followed by the next; the
meter says no placing account before it has taken up the table, and says
the models placed elsewhere. `scripts/check-binding.sh` turns the
bindings off and on again as its last step.

An account answered past its limit: `binding_over_test.go`, on the
standing the log holds of 2026-12-03 18:40 and 20:01 (the rule; the
sessions that move and those that stay; no try; the table; the same
through the meter in shadow and live), and in `cmd/dispatcher`
`TestR10ARejectedStandingThatWasAnswered` (the replay and the standing's
words on those readings). `scripts/check-binding.sh`, step 12: the
stand-in answers an account past its limit as the API did.

Reading every account: `internal/dispatch/meter/reading_test.go` (through
the meter, in shadow and live: the reading agent's request goes out on the
account it names and binds, places and tallies nothing; another agent's
goes as it would have and the name reaches nobody; an account the meter
has not is refused; a resting account is read, a refused reading counts as
having asked it, an allowed one ends the rest; and a binding's time is
brought up before a lapse is judged), the dispatcher's word to the job
(`TestR10TheReadingJobIsToldWhichAccountsToRead`) and what the job is
given to read (`TestR10EachAccountIsDueForItsOwnReading`).
`scripts/check-reading.sh CONTEXT`: in a trial with the real proxy and
meter, two made-up accounts and bindings live, the same by requests made
from a pod of the reading agent and from another's, and, with an image
that has the harness, the usage reading's own job reading each account.
