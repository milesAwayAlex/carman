# 0088: A session is bound to one account while its prompt cache lives, placed by readings and moved only by the API's refusal; in shadow first, then live

Status: Proposed (2026-12-03). The owner: "i like the idea of sticky
sessions until cache expiration. it's a go in principle"; "in general the
5-hour bound accounts should be preferred over the 7-day ones. go to build
the system in shadow"; and, the same day: "once the account-switching
logic is ready, be sure to start using account A for new or reassigned
agents ... we should be preferring it". Stands beside ADRs 0077, 0078 and
0081, and changes none of them: see "How it stands to the others". Amended
by ADR 0108 (the queue and the admission rule judge every
account a new session may be placed on, not only the first), and by ADR
0109 (the order a new session's accounts are tried in:
the room that expires soonest, in shadow until the installation says),
and by ADR 0131 (an account at its weekly line is left
by the sessions bound to it, as one past a limit).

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
usage" for those readings, not "refused". One rest whose readings are of
both kinds (answered, and then the API refused, as on that evening's
last; or the other way about) is said as its two parts: how many times
it was answered, and from when it was refused and how often. The day is
said where it ended or turned on another.

An answer given just before a window's reset arrives after it, still
saying rejected for a window that is over: nothing rests for that. And
`dispatcher plan` advises no account whose extra usage is in use: it does
not say to switch to one, and says to leave the one held for another that
has room. Nor does it say to switch to an account refused for a shared
window (a 429 for its five-hour or seven-day limit), until that limit's
reset, however much room its week has: nothing would be answered there;
it names it and why. An account that refuses only one model's own week
stays one to switch to: that model's sessions are moved off it by the
bindings (and by the rule of ADR 0078 where it runs), every other model
is answered there, and the advice says which model it refuses and until
when. The one held is judged as before. The plan reads a model's own
week from its latest reading, of an account whose answers carry no
five-hour window too; it had stood at that account's last reading that
carried one.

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
before it takes anything up (until then it holds the account whose
credential is the secret's `token`, as ADR 0078 begins, which need not be
where the sessions at work are). It is bounded: 2000 bindings, the one longest silent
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

## Compaction at the limit

The owner, 2026-12-04, of an account answered past its limit on extra
usage: "can we treat those refused-but-replied responses specially and
trigger autocompact (or regular compaction) when we detect it? this way
extra credits go to good use. on account A it's okay to use those, but we
are capped pretty low." A session moved as it is writes its whole prompt
again on the account it moves to; compacted first, it writes a small one
(seen with the harness: a conversation of 75k tokens compacted to a
prompt of about 25k, the compaction itself reading the 75k from the cache
and writing 5k of summary).

**A third word for `extraUsage`: `compact`.** New sessions are placed as
with `avoid`. A session bound to an account that is past a limit for its
own model and answered all the same:

- moves at once, as with `avoid`, where its prompt is small (under
  `compactOver`, 200000 tokens: input, cache read and cache written of
  its main thread's last answers), or where its harness cannot be asked
  (a job's session, one with no window in a standing agent's pod, one
  whose prompt may be in no cache any more);
- otherwise **stays to be compacted**: its requests go on going out on
  that account, its harness is asked to compact, and it moves when the
  compaction is done. It is asked once for a rest.

What it compacts, at its honest size: a session that is idle when it next
asks, and a turn in flight if it ends within the bound; the compaction of
a turn in flight comes at the turn's end. A turn that goes on past the
bound moves as it is.

**The bounds.** Every request sent on past the limit is paid for apart
from the plan, and the owner's credits are capped low. By the day's
numbers (a session of about 190k tokens of prompt, 1.3k out, ten requests
a minute; cache read at a tenth of input, output at five times, the
hour's cache written at twice): writing that prompt again elsewhere costs
about 380k input-equivalents of the plan, each request past the limit
about 25k of credits, the compaction itself about three such. So waiting
pays for itself up to about twelve requests. The session leaves as it is:

- after `compactWithin` more requests (12) or `compactWait` (ten
  minutes; a turn waiting on a long command sends nothing and costs
  nothing, the minutes only bound the stay);
- when the API refuses the account (the credits' cap is reached): that
  request is sent again elsewhere, as any refused one;
- when its harness cannot be asked, or a person at its window went on.

The compaction's own request is not cut off by the bound of requests: it
is the one request worth paying for, and goes out where the prompt is
cached. That it is the compaction is the caller's own word, so such
requests are kept there only until one has been answered and for half a
minute after (the harness makes one, and was seen to make a second at
once after the first), four for a stay at most, and none once the stay's
time is over; after that such a request goes as any other.

**The order is the meter's.** The harness says what each request is
(`x-claude-code-request-class` on every one: main, subagent, workflow,
compaction, auxiliary; `x-claude-code-compaction` on the summarizing
request; `x-claude-code-context-compacted` on the first main request
after), on a direct connection, which a pod's is; seen at a meter. So the
session stays until a request that says it is the compaction has been
answered on the old account, and whatever it asks next goes out
elsewhere. A request goes out on one account: the compaction on the old
one, the first after it on the new. The harness's hook (`PostCompact`,
and `SessionStart` with source compact) through the dispatcher is the
record and the second witness, for where the headers do not come.
The class is also what a session's size and its own model are told by,
where it is said: a subagent's requests carry the session's id and
another prompt.

**Asking.** The meter records the stay (`leaving`); the dispatcher keeps,
on the session's record, that a compaction is wanted; the pod's watcher
(`dispatcher attend`), at its next pass (ten seconds), types `/compact`
into the session's window with `agent-wake`, with words after it that the
harness takes as instructions for the summary and that say, to whoever
reads the window, who typed it and why (usage credits pay for it).
Nothing else starts a compaction in a running session: a message
delivered to it arrives as words. Typed while a turn runs, the harness
keeps the line and runs it when the turn ends; the turn is not cut.

A person's terminal at the window: nothing is typed (a line typed over
theirs would go off with it). They are told there, in one line, that
typing `/compact` now moves the session small and that otherwise it
moves as it is at their next message; if they compact, it counts.

**Whose words are typed.** The command is the watcher's own, always. The
words after it, and those a person at the window is told, come from the
dispatcher with the ask, so that another reason for a compaction (an idle
session, below) needs no new watcher in the agents' image. They are
written in the dispatcher's code, one text for each reason it knows
(`message.CompactWords`; the only reason today is the limit), and the
reason is set by the dispatcher from what the meter recorded (a session
kept to be compacted): no message, no event's text and no caller's word
is put into them, and there is no way to ask for a compaction with words
of one's own. That matters because they are typed into a session's
window and read by its model as what the summary is to keep.

The watcher does not rely on that. What comes over the wire is typed, or
shown to a person, only if it is fit to be (`message.Typable`): one line
of at most 600 bytes of valid UTF-8, with no control or format character
(a newline would send the line off and begin another), and nothing the
terminal multiplexer that shows a person the words reads as its own: no
`#` (a format, which can run a command), no `%` (a time format, which
changes the text and can break the line), no `-` at the start (a flag);
nor a backslash at the end. Where the words are not fit, or
none came (an older dispatcher), it types its own, which say only who
typed and nothing of why, and says so on the compaction's record. Its
other guards are as they were, in `agent-wake`: an empty prompt, nobody
at the window, and the line typed as literal keys.

**The state, and that it is asked once.** On the binding, in the table a
meter keeps: `leaving` (the limit and its reset, since when, how many
requests sent on, until when asking is worth it) and `asked_to_compact`
(by limit, the rest it was asked for). On the session's record in the
dispatcher: the compaction wanted and what became of it. Neither a meter
nor a watcher that restarts asks again.

| the session is | on | then |
|---|---|---|
| bound, account past a limit | prompt small, or cannot be asked | **moved** at once |
| bound, account past a limit | prompt large, not asked for this rest | **leaving**: stays; `/compact` wanted |
| leaving | the watcher typed `/compact` | stays; nothing more is typed |
| leaving | a person is at the window, told | stays for the request under way; **moved** as it is at its next, unless it compacts first |
| leaving | a request that says it is the compaction | goes out on the old account, whatever bound ran out |
| leaving | that request answered, or the hook says compacted | **moved** (compacted first) for its next request; with nowhere to go, **stays** |
| leaving | 12 more requests, ten minutes, or cannot be asked | **moved** as it is (not compacted, and why) |
| leaving | the API refuses the account | **moved** as it is; that request is sent again elsewhere |
| leaving | the account rests no more | **stays**, no longer leaving |
| moved or stays, asked for this rest | the same rest again | **moved** at once: not asked twice |
| moved, compacted | a limit on its new account | **moved** at once: its prompt is small |

A compaction the harness starts by itself, or a person types, while the
session is leaving is the compaction. One the platform typed that runs
after the session has moved as it was (the turn outran the bound) cannot
be taken back safely (it can be, with keys typed into a live window, and
that is riskier than what it saves): it runs at the turn's end on the new
account, reading the prompt from that account's cache, inside the plan,
and leaves the session small. The record says so.

**What a session that leaves is not told.** What a harness hears of one
account it goes on believing on the next. On 2026-12-04 a session
answered past a model's weekly allowance on one account (its harness
told, by those answers, that the model runs on usage credits) was moved
to the other, where credits are off; one answer later its harness
switched it to another model for the rest of its life ("requires usage
credits"; the record's entry is `model_consent_fallback`, choice
`cancelled`), and only a restart undid that. The harness's own gate reads
whether credits are on from what the latest answers said, and the session
believed both accounts at once. That was the mode deployed then (`avoid`):
the answer that sets off a move carries the rejected standing to the
harness.

And, the lesser thing: from the first answer that says rejected the
harness asks for the five-minute cache for its main conversation and
shows "Now using usage credits"; one answer that says allowed puts it
back on the hour (seen with the harness). A session kept on that account
to be compacted would find its prompt in no cache five minutes after its
last request, and its compaction would pay for all of it as input.

A limit that is the account's (its five-hour window, its week) is said by
every model's answers, so the answer to a title's or a helper's request
moves the session as its main thread's would, and is withheld the same;
a model's own limit moves the sessions of that model. For a session of
another model, a helper's answer past that helper's model's own limit is
no limit of the session's: the helper's requests go elsewhere from the
next, as before, and that answer is passed on as it was (a harness reads
its standing from its main thread's answers, by what was seen of it).

So a session that leaves an account is not told that account's trouble.
Where the bindings decide, an answer (2xx) whose standing says rejected
is passed on to the caller with the standing made allowed, when it is to
a session the meter has just moved off that account for it (the answer
that set off the move, and any still on its way from there) or keeps
there a little longer to be compacted (`avoid` and `compact` alike):

    anthropic-ratelimit-unified-status               rejected -> allowed
    anthropic-ratelimit-unified-WINDOW-status        rejected -> allowed, each window that says rejected
    anthropic-ratelimit-unified-WINDOW-utilization   of such a window, 1 or more -> 0.99
    anthropic-ratelimit-unified-representative-claim -> the fullest window that did not say rejected, or taken off
    anthropic-ratelimit-unified-reset                -> that window's reset, or taken off

The other windows' utilization, the overage headers and every other
header are as the API sent them. Never a 429 (a refused request is sent
again elsewhere, or passed on as it is), never in shadow, never for a
session that stays on the account having nowhere to go: it is on usage
credits, and its harness should say so. The meter reads the true standing
first: its readings, the accounts and the bindings have what the API
said, and the record of a move after a stay counts the answers passed on
so (`withheld`). This is the one place where the meter changes what a
caller sees (`internal/dispatch/meter/withhold.go`). Since the harness
then does not say that credits are in use, the line typed into the
window, the line a person is told and the owner's notice say it.

The same care without it: a compaction is asked for only while the prompt
is surely cached (four minutes after an answer past the limit; for a
session that was quiet when the limit came, what is left of the hour its
last request wrote its prompt for), and a session whose time has passed
is not kept.

*What this does not settle.* It was not shown on the installation that
withholding prevents the switch: the gate needs a harness on a direct
connection with a real account, and no trial behind a relay made it come
(the harness asks for the account's policy only when it connects
directly). It follows from the gate's own description: a harness never
told that the model runs on credits has no consent that a later account
cannot honour. To prove it before it is relied on there is the proof
switch, below.

**The proof switch.** For one session, for an hour at most, the meter
forges the standing on the answers, so that a harness on the installation
can be shown the standing of an account past its limit, then that of an
account with credits off, or the first with the rejection withheld, and
its own record says whether the switch of model comes. It forges what an
agent's harness is told, on the installation's own meter, so it is held
narrowly:

- *Unset, it cannot act.* `egress.model.accounts.proofAgents` names the
  agents whose session it may be armed for; the list is empty as shipped,
  and with it empty the dispatcher refuses to arm it for anybody, the
  owner too. The meter starts with nothing armed. The list is read again
  each time the meter asks: a proof is named to the meter only for the
  agents the installation names then, so one armed before the list was
  emptied or changed, or a word the owner wrote raw for another agent,
  reaches no meter.
- *Armed by a word, with no deploy,* as a hold is told: `dispatcher
  account proof SESSION past|other|withheld [--set NAME=VALUE]` (`POST
  /v1/model/proof`), by the owner or from a pod of an agent in that list,
  and by nobody else: not the owner's machine, not the shared agent
  token, not the meter (which may not write the event either). The
  session is named by its harness's id, as the meter reads it on a
  request; one the dispatcher knows as another agent's is refused. The
  word is an event, `model.proof`, and the meter is told what is armed
  each time it asks for the accounts (every 15 s where a person holds the
  account, a minute otherwise), so it needs the several accounts to be
  on.
- *One session.* A new word takes the place of the last. The meter
  changes an answer only when the request carries that session's id and
  comes from a pod of an agent the proof names (the pod's address, as the
  meter knows every caller), so an id copied into another agent's request
  gets nothing; only an answer (2xx) to a request of the main thread; no
  reading, no trial's request (the trials' listener has no switch).
- *An hour.* The dispatcher stops naming it an hour after it was armed,
  and the meter, which keeps the time it was armed, stops by its own
  clock too and holds a longer life to the hour. Each counts the hour on
  its own clock: a word armed ahead of it is not taken. A meter that
  restarts within the hour is told it again; after the hour, nothing.
- *Undone at once:* `dispatcher account proof off`, heard at the meter's
  next asking; `dispatcher account proof` says what is armed, for whom,
  by whom and until when.
- *Recorded.* Each answer changed is `model.proof.act` (the session, the
  agent, the phase, the account and model, the standing the API sent and
  the one passed on) and a line of the meter's log, as is its arming and
  its end.

What it changes is the headers of the standing and nothing else: not the
request, its model or its body, not the answer's body, not which account
the request went out on. The meter's own reading of the answer, and what
the bindings decide on it, are taken from the API's headers before; the
readings in the log stay true. The shared windows (`5h`, `7d`) are passed
on as the API sent them, made allowed; every other header of the standing
is set by the phase:

| phase | what the session's harness is told |
|---|---|
| `past` | status `rejected`, the claim `seven_day_overage_included` with the week's reset, that window at 1 and `rejected`, overage `allowed`: an account past the model's own weekly limit that answers on credits |
| `other` | status `allowed`, that window at 0.6, overage `rejected` with the reason `org_level_disabled`: an account with room and credits off |
| `withheld` | `past`, then what the meter withholds from a session that leaves |

`--set` gives any header of the standing a value of the asker's own (by
its name after `anthropic-ratelimit-unified-`; an empty value takes it
off; sixteen at most), for where the first try shows the harness wants
another form.

*What it cannot see to.* The session for it has to be a throwaway with a
harness home of its own (`CLAUDE_CONFIG_DIR`): the harness writes what it
hears of credits to a file every session of a home reads, and an agent's
sessions share one home in its pod, so that file is the one way the
forgery reaches a session it does not name. The meter cannot know either
thing, and an agent named for the switch can arm it for any session of
the agents named, a working one too. The lines printed at the arming say
both; seeing to it is the armer's.

Also not settled: the gate's words read `cachedExtraUsageDisabledReason`,
which the harness writes to one file for every session of a pod's home
from the overage headers of ordinary answers; sessions of one pod on
different accounts overwrite each other's. Proposed, not built: pass on
`anthropic-ratelimit-unified-overage-status` and
`-overage-disabled-reason` as one account's for the life of a session's
binding (the account it is bound to), so that a session's harness hears
one account's word on credits; a pod's sessions would still share the
file, which only one account for a pod, or the harness, can mend.

And the harness's `CLAUDE_CODE_NO_MODEL_FALLBACK`, not set: by the
harness's own text it turns the switch into an error
(`model_substitution_disabled`) where a switch was needed. A standing
session's turn would then end on that error and stay on its model, for a
person or the dispatcher's "go on" to take up; a job's attempt would
fail, and its ladder would take the next model openly, recorded as such.
Today a job that meets the gate with nobody to answer could be switched
to the harness's default model and run to its end there: its record of
use names the models it ran on, so it would show, but nothing would say
so. Not seen happen, and not tried.

**Shadow.** The meter records the same stay and move as what would be
done; the dispatcher tells the watcher to type nothing, records what
would have been typed, and takes the compaction as done when the
session's turn has ended. Nothing is withheld.

**The threshold is the platform's.** The harness's own automatic
compaction is no guide: its window is 1M tokens in the pods today (400k
from a later version), less 33k. 200000 is the harness's own default for
compacting an idle conversation.

Not done: compacting a large session that is idle and bound to the
account before it next asks (it would spend credits on a session that may
never ask again); withdrawing a typed `/compact`; a window for the
harness's own compaction given to standing sessions at their start.

## Compaction when idle

The owner, 2026-12-04: "what about compact-on-idle? it's a good point
that some sessions are not worth compacting, but some (the director
itself) sometimes are", and of the size, "400k sounds like a lot, but if
it's the harness default, i'd say let's use that". A standing session's
prompt grows for days (five of the installation's were between 441k and
838k tokens that day). Its cache lives an hour; the first request after a
longer pause writes the whole prompt again, at twice the price of input
for the hour's cache.

**The harness's own window, set by the installation (built).** The
harness compacts by itself when a conversation reaches its window less
33,000 tokens. The window is a million tokens on the large models in the
version the pods ran then, and 400,000 from a later one.
`agent.autoCompactWindow` (unset by default; an agent's own entry and
`dreamer.autoCompactWindow` say otherwise for one) gives every harness
the platform starts `CLAUDE_CODE_AUTO_COMPACT_WINDOW` in its pod's
environment, which the harness reads at every start and takes above its
settings, so that no session can lose it and nothing is written into a
home. The chart refuses less than 100,000, as the harness does.

A standing session has it from its pod's next start. One that is over
the window then is expected to compact at its first request, once (the
harness was seen to compact in the middle of a turn on reaching a window;
a session that starts over one was not tried). That is no dearer than not
doing it: after a restart longer than the cache's hour the first request
would write the whole prompt to the cache at twice input's price, and the
compaction reads it once as input and writes a small one. For the five
sessions of that day, 3.6M tokens of prompt: about 3.6M input-equivalents
for the compactions, once, against about 7.2M to go on uncompacted.

**The harness's own compaction of an idle conversation comes first.** The
harness compacts by itself 54 minutes after a session's last request on
the hour's cache, where the conversation is over 200,000 tokens
(`CLAUDE_CODE_IDLE_COMPACT_MIN_TOKENS`). In the pods it did until
2026-11-30 and not since: records of sessions of earlier pods, left in
the home (`~/.claude/sessions`), make it take the conversation as held
elsewhere. Clearing them at a pod's start is being built apart from this.
It does not compact while the account's standing is not allowed, which
is one more thing the withholding above mends for a session that leaves.

**Compaction before the cache lapses, by the platform (designed, not
built: the fallback, built only if the harness's own, once it works in a
pod again, proves not to be enough).** The parts are those of compaction
at the limit: the
meter knows each bound session's size and when its main thread last
asked, the dispatcher keeps what is wanted of a session and that it is
asked once, and the pod's watcher types.

- *When.* A session whose main thread last asked `idleCompactAfter` ago
  (50 minutes: most of its cache's hour, and before it ends) with a
  prompt over `idleCompactOver` (200,000, the harness's own figure for
  this), and whose last main request asked for the hour's cache. After
  the hour it is too late: the compaction would pay for the whole
  prompt, and nothing is asked.
- *Which sessions.* Not every session is worth it: a summary loses
  detail, and a session nobody returns to gains nothing. By cost: the
  compaction reads the prompt from the cache at a tenth and writes a
  summary (about 5,000 tokens out); a return after the lapse without it
  writes the whole prompt at twice. So it pays where the session is used
  again with a probability above roughly a tenth. The sign of that, which
  a person can check: a session of a standing agent that is open (its
  harness runs, it is remembered), had a turn within the last
  `idleCompactInUse` (three days), and is no trial's. Never a job's.
- *How often.* Once for a pause: not again until its main thread has
  asked again. Nothing where the harness compacted by itself meanwhile
  (its hook says so). And at most once a day for a session unless its
  prompt has grown by `idleCompactGrown` (100,000) since it last
  compacted: five large sessions compacting at every hour-long pause
  would each read their prompt at a tenth every time, and a compacted
  session is small for a day's work.
- *Asking.* As at the limit: the watcher types `/compact` with words that
  say who typed it and why (here: its cache is about to lapse; a second
  reason with words of its own in the dispatcher, which the watcher
  already takes with the ask), into a
  window nobody is at and never over a person's line; with a person at
  the window nothing is typed and nothing is said, since nothing is
  wrong.
- *What it costs inside the plan.* It is plan allowance on whatever
  account the session is on: for those five sessions, at most about
  0.36M input-equivalents of cache read and 25k tokens of summary a day
  at the daily bound, against 7.2M to bring all five back uncompacted
  once.
- *Shadow first.* `egress.model.accounts.idleCompact`: off, shadow (the
  meter records the pauses it sees and the dispatcher what it would ask
  and why not, and nothing is typed), live.

What needs a restart: the window is read by a harness at its start, so a
standing session has it when its pod next starts. The platform's part
needs the meter and the dispatcher. The watcher that takes the words with
the ask is in the agents' image: the standing pods have it from their
next start, and the platform's part then needs no further one.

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
The proof switch: `internal/dispatch/meter/proof_test.go` (what each
phase forges, on an answer as the API sends it; one session, one agent's
pods, main requests, 2xx; the hour; through the meter itself, the reading
kept true), `internal/dispatch/api/proof_test.go` (who arms it and for
what, unset, the hour, off, what the meter is told) and
`cmd/dispatcher/proof_test.go` (the meter takes up and lets go what the
dispatcher says, and records each act). `scripts/check-proof.sh CONTEXT`:
in a trial with the real proxy and meter in front of the stand-in and two
standing agents, one named: nothing armed, who may not arm it, the three
phases for one session and nothing for another session or the other
agent's pod, a header set by hand, each act recorded and the readings
true, a restart of the meter, off. Not tried with a real harness or on
the installation: that is the proof itself.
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

Compaction at the limit: `binding_compact_test.go` (the stay and what
ends it, each bound, once for a rest across a restart of the meter, a
compacted session is small, the harness's own word, one account for a
request through the meter), `withhold_test.go` (exactly which headers,
and from whom), in `cmd/dispatcher` the watcher
(`TestR10TheWatcherAsksAHarnessToCompact`) and the hook
(`TestR10TheHookSaysTheHarnessCompacted`), and against Postgres the
dispatcher's record (`internal/dispatch/pgxdispatch/compact_test.go`).
A review of it found four things, each now with the reviewer's probe as
a test: a side request's answer past the account's own limit moves the
session and is withheld (`TestR10AnAccountsLimitIsEveryModels`, which
also has the reading taken when an answer ends being what the API said);
the kept table is a copy (`TestR10TheKeptTableIsItsOwn`, and
`TestR10TheTableIsWrittenOutWhileStaysBegin`, which writes the table out
while stays begin: it ends the program without the copy, and is for the
race detector where one can be run); and requests
that say they are the compaction are bounded
(`TestR10RequestsThatSayTheyAreTheCompactionAreBounded`).
`scripts/check-compact.sh CONTEXT`: in a trial with a real harness in a
standing agent's pod, the stand-in answering an account past its limit: a
session stays, `/compact` is typed, its harness compacts on the old
account, it moves; its main requests go on asking for the hour's cache
meanwhile; a session with a person at its window is not typed into and
moves as it is; one `/compact` in all.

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
