# carman: design

Working name, taken from this directory. Last updated 2026-11-18.

This document describes the system as currently intended. It is a living
document: when the design changes, edit it to describe the new state. What
"done" means lives in `REQUIREMENTS.md`, which only humans edit. The reasons
behind decisions live in `docs/adr/` and are never rewritten, only superseded.

Parts marked **Built** exist and are tested. Parts marked **Proposed** are
recommended and not yet confirmed by the owner. Parts marked **Open** need
discussion or a test.

## 1. What this is

An event-driven agent system that picks up tasks (tickets, webhooks, scheduled
jobs), works each one to a verifiable finish without a human at a terminal, and
learns across tasks through one shared long-term memory. The same memory is
also available to the owner's interactive Claude Code sessions on their laptop.

The memory is being built first. It has to be at least as useful as Claude
Code's built-in memory (M7) and usable from any harness that has a shell (M8).

## 2. Requirements

The requirements are in `REQUIREMENTS.md`: R1 to R10 for the system and M1 to
M8 for memory, each with a "Done when" check. That file is human-owned (ADR
0009). This document refers to requirements by ID and does not restate them.

## 3. Constraints

| Constraint | Detail |
|---|---|
| Inference | Claude Agent SDK, running on the owner's infrastructure (ADR 0001) |
| Billing | The owner's Claude subscription (ADR 0002) |
| Platform | GCP. Kubernetes preferred; a VM is acceptable (ADR 0003) |
| Identity | GCP workload identity with IAM bindings |
| Language | Go for what we build (ADR 0007) |
| Memory storage | Markdown notes in a git repository (ADR 0015) |
| Network | Tailscale connects the laptop and the cluster |

Notes on billing:

- Anthropic's legal page steers "products or services" built on the Agent SDK
  toward API keys, and says plan limits assume "ordinary, individual usage".
  The owner has made the call; this note records the risk.
- The credential is a token from `claude setup-token`. Agent pods have
  `CLAUDE_CODE_OAUTH_TOKEN` set to a placeholder, and the egress proxy's
  meter puts the token on each request to the model (ADR 0050;
  `agent.modelCredential: proxy`; `pod` puts it back in their environment).
  `ANTHROPIC_API_KEY` must not be set in the pod: headless mode uses a key
  whenever one is present.
- Any component that calls a model on its own would need a separate provider.
  This is one reason the memory service calls no model (ADR 0006).
- The subscription has a monthly spend limit per model, and background agents
  have hit it during this project. Pacing (section 5) has to account for it.

## 4. Architecture

```
tickets, webhooks ─┐
                   ├─> dispatcher ───────────> worker pod (one per task)
clock ─────────────┘       │                        │
                           │                        ├─ Agent SDK session
              event log, tasks (Postgres)           ├─ verifier
                    pacing                          └─ end-of-task record
                           │                        │
                           └──────── memory service (HTTP, cmem CLI) ──── laptop
                                            │                          (Claude Code,
                                    markdown library in git             via Tailscale)
                                            ▲
                                     dreamer (scheduled)
```

| Component | Responsibility | State |
|---|---|---|
| **Memory service** | Section 6 | Built |
| **Dispatcher** | Keeps a durable log of events; turns events into tasks; starts work, routes later events to the task waiting for them, and records what did not happen (an overrun, a missed deadline or tick); decides what runs now. Its state is in tables of its own in a Postgres database it owns (ADR 0039). It runs as a service on the cluster: it starts a task as a Job made from the job template of the CronJob its class names, and records the end of every Job in its namespace, whoever started it (ADR 0042). It starts work on schedules by time of day from the values, expects a Job at each tick of the CronJobs it does not start and records a tick without one, tells the owner of what failed or did not happen through a task of class `notify` (withheld until switched on; a failed attempt of it is tried again five times, two minutes after and each wait twice the last, so that a notice outlasts an outage of an hour of the way to the owner: a task's `retries` and `retry_doubles`, ADR 0125, 0152; one that still fails is recorded as `notice.failed` and named in the next notice that goes), and keeps readings of the account's usage, for each model its agents use, and each routine run's cost (ADR 0043, 0052). It carries messages between sessions, agents and the owner as events in its log, delivered into a running session by the harness's hooks and starting a session that is not running again as its agent (ADR 0045) | Built and running on the local cluster (`cmd/dispatcher`, `internal/dispatch`); schedules the usage reading, and the dreamer, the backup, the warm job and agents where their values say (ADR 0059); notices withheld; admission rule built, off |
| **Task ledger** | One row per task: trigger, state, what it is waiting for, session ID, branch, cost, verifier result, handoff note. State, waits and attempts are the dispatcher's tasks table; the rest is to come | Partly built, in the dispatcher |
| **Worker** | One pod per task. Runs the agent, then the verifier, then records the episode | Proposed |
| **Verifier** | A check separate from the agent's own claim. On failure the task continues with the result | Proposed |
| **Dreamer** | Scheduled agent run that consolidates memory | Built, switched off (ADR 0027) |

### Messages (ADR 0045)

A session (a conversation, wherever it runs or does not), an agent by name
and the owner can be written to with the dispatcher's client
(`dispatcher peers|send|reply|inbox|read|message|watch`). A message and
what became of it are events in the dispatcher's log. Retention keeps
pending messages and never removes a mark that prevents work from
being repeated while the event that asks for it remains (ADR 0185). An agent's pod
proves which agent it is with a token the cluster makes for it for the
dispatcher; which session of its pod it is, is its word. That token lasts
an hour and the cluster replaces its file before then, so the client reads
the file at each call: the waiter and the watcher run for days. A running session
gets messages through the harness's hooks: with the next tool results, at
the end of its turn, or, idle, woken by an `asyncRewake` waiter that holds
a long poll to the dispatcher (channels, the harness's own way, are not
available to the agents' credential); the waiter's `rewakeMessage` and
`rewakeSummary` make the woken session read it as a message, where the
harness would otherwise call it a hook's blocking error. A message for a session that is not
running becomes a task that resumes it as its agent, headless, under
ADR 0040's one-writer lock, and its last words go back as the answer
(where the conversation was not kept, in a new one under the session's
id, told that what went before is not there); one
for an agent by name starts a new conversation; one for the owner is a
notice carrying its first line (ADR 0180, proposed). With
`dispatcher.notices.shortAnswers` on, it leads with `carman go PREFIX`
for a lifecycle or interactive cluster session. Other messages, including
a job's questions, use `carman show ID` for the whole message.
`carman reply ID 'TEXT'` answers as the owner. A routine's questions
without a session offer no reply, including after an answering agent
times out. A job takes the session id from the first attempt that asked
and checks for that transcript through the projects link. A job outside
dispatcher messaging names its pod log with `carman why pod/NAME`.
A lifecycle session uses its own id. A message the dispatcher sends of its own (a restart's
note, a wait, a limit) needs no answer: it says so as it is handed over
(one it sends on for a session that handed its task over says to answer
the message it brings), the owner's notice of one gives no answer
command, and `dispatcher reply` to one is refused in those words and
recorded (ADR 0165, proposed). A session of a task another session made asks that
session, not the owner (ADR 0138, proposed): its message to
the owner goes to its maker instead (the session that made a top-level
task an agent's session made, or a child's parent task's latest
session; past a maker that is closed or forgotten, the one above it; with
none left, the owner, whose notice says why), noted as written to the
owner. The sender is told where it went and that the maker decides what
goes to the owner; the maker answers it as any message, and tells the
owner itself where it must. A maker whose task finished is resumed for it
as a follow-up, and where it is not, the message goes on to the owner.
A session writes to its makers whatever their agents' `writtenBy`, and
its first turn names whom it asks. The owner's own sessions, his
conversations, a task he made (his token, his machine's, an item of his
queue), a session of no task and an answer to his own message are as
before. A task's ask for more that goes to the owner (`dispatcher
task ask`) is a notice of its own shape, from the parts the dispatcher's
message carries (`asks`): what is asked, the asker's words cut short to
fit notify-owner's 900 characters, the owner's command that gives it
and how to say no: `carman give ID` and `carman no ID 'WHY'` by the id
of the ask's message (ADR 0162, proposed), or, where
`dispatcher.notices.shortAnswers` is false (the owner has no carman),
`scripts/deploy.sh CONTEXT dispatch task extend TASK FLAGS`, `dispatch
send session/ID 'WHY'` and how to read all of it. The task keeps its
latest ask (`ask`: that message's id, when, the asking session, to whom
it went, what it asked, and how it was answered); a grant after which
the task has all it asked answers it, and `carman no` marks it refused. A sender's new messages (not answers; not the owner's, nor
the dispatcher's own, such as a child's end told to its parent, revive
and nudges) start at
most `dispatcher.messages.runsPerSender` runs in `runsPeriod` (24 in three
hours by default); past it a message is held, the sender told why, until
the owner lifts it (`dispatch lift SENDER`), which starts what was held.
A wake the dispatcher sends because of an agent's act counts against
the session whose act caused it (`counts_as`). That covers a forward to
the session that took a task over, `task ask`, a parent's or a maker's `task extend`,
a watch's notice, what a pod's `/v1/limited` tells past a session's
first stop in five hours, and a timed message not sent. A wake it sends
of its own accord is not counted, each with a bound of its own. A held
forward is told to its sender, a held ask or extend is said in the
command's answer (a held ask not counted as asked), and the chart
refuses an agent named `dispatcher` (ADR 0120,
proposed).
The owner can also write with `scripts/deploy.sh CONTEXT dispatch send`,
which runs the client on the owner's machine with the owner's token; the
token is kept only there, and the dispatcher knows its SHA-256 (ADR 0051).
With short answers on, a failed Job names `carman why NUMBER` for its
exact end record with any log tail. A series names `carman why TYPE` for
its latest ten records. `carman show` also opens a lifecycle task, a
maintenance window, recent notices or improvements. With short answers
off, notices keep the checkout and cluster commands.
A notice's words are checked before they are handed on: one that looks
like a credential or matches a shape the installation names
(`dispatcher.notices.withhold`) is replaced by one saying where to read it,
recorded as `notice.replaced`; words without a shape are not caught.
Every notice to the owner is in the log, with who or what raised it and
why (ADR 0096, proposed): one the dispatcher
hands on as `notice.sent` (withheld, as `notice.withheld`), naming the
sender of a message to the owner, or, for a message the dispatcher sends
of its own, the event that made it send it (`because` on the message);
and a call of the installation's `notify-owner` that an agent or a job
makes itself as `notice.called`, recorded by the image's wrapper of that
command after it ran, by the caller's token, failing open; what the
caller says in it is its claim. The dispatcher's own notice task's call
is recorded so too, beside its `notice.sent`, and each record says the
way the command says it sent the notice and why its first way failed
(`way`, `first_failed`: the command writes them to the file
`NOTIFY_OWNER_RESULT` names), so a fallback is seen in the log and in
`dispatcher notices`. Before it runs the command, the wrapper
asks the dispatcher whether a maker takes the notice (`dispatcher notice
--maker`, `/v1/notices/maker`; ADR 0138): from a pod made
for a session of a task another session made (the session the pod
token's labels name), the notice goes to that maker as a message, and
nothing to the owner; otherwise, or where the dispatcher cannot say, the
command runs as before. `notice.*` is the dispatcher's to write.
A notice the dispatcher hands on that does not go out is not lost
silently (ADR 0152, proposed): its task's command bounds the
pod's setup and the installation's command within its Job's deadline,
the wrapper saying of a command it cut whether the notice went (a way
written: exit 0) or not (75), so an attempt that hangs ends on its own
and is tried again (one the deadline kills may have sent, and is not);
its task is tried for about an hour, the wait doubling from two minutes.
One that still fails is recorded as `notice.failed`, with the notice,
its attempts and why, listed as `failed` by `dispatcher notices`, and
named once, at the end of the next notice the dispatcher hands on (its
`notice.sent` says which, `carries_unsent`), or, where none comes within
15 minutes, of a notice of its own; only one notice at a time carries
them, and they are forgotten once its task is done. The notice itself is
never handed on again.
A failed Job of a schedule (a CronJob's, or a scheduled task of the
dispatcher's) is told only when the same schedule's or CronJob's run
before failed too, or started more than six hours before (and a quarter
of an hour, for a late start: a nightly backup is
told at its first failure); the first failure in a row of one that runs
more often, mostly an outage upstream gone by its next run, is recorded
as `notice.withheld` with why (`damped`), which `dispatcher notices`
shows. The attempts of one scheduled task are one run; a Job started by
hand, or a task of no schedule's, is told at once. Other notices are not
damped.
A Job the dispatcher ended on purpose did not fail, and is not told as a
failure (proposed). Before it ends one (a session's pod deleted as its task is
cancelled, settled or finished, its session closed, handed over or cut
at its task's limit) it records `job.ending` about the Job, with the
cause; the job watcher, when that Job ends failed, records the cause in
its `job.ended` (`ended_by_dispatcher`) and the attempt's end as ended
by the dispatcher, and the notice is recorded as `notice.withheld` with
the cause (`ended_by_dispatcher`), in words that say so; `dispatch status`
shows it as ended. Such a run does not count as the run before when a
later failure of its schedule is damped. The mark is in the dispatcher's
own log, not on the Job: it needs no right to change Jobs, and it is
there before the pod is deleted, so the end always comes after it. When
in doubt the failure is told: the mark counts only when it is the latest
about the Job and not withdrawn (a delete that failed withdraws it), of
that Job (its UID, and made after the Job was), and before the failure
by at most five minutes; a failure before the mark is the Job's own. A
turn cut at its task's limit is an overrun, and a session's pods ended
with no end on record are not expected: their marks ask to be told, and
the Job's end is told to the owner as ended by the dispatcher, with the
cause. A lifecycle session's pod that its Job's deadline ended
(`sessions.podDeadline`, 12h; 24h for the owner's conversations) is an
ordinary end of the pod, not a failure: its notice is withheld with
`pod_deadline`, and the runner tells the owner only of a turn it cut that
nothing takes up (below; ADR 0146, proposed). The cluster applies a
Job's deadline when its Job controller next looks at the Job, which can
be long after the deadline by the clock (its timer does not count time
the node was suspended, or the controller may not look at the Job until
some later event); while the cluster still runs a session's pod's Job
from five minutes before its deadline, the runner holds the attempt's limit
(`task.overdue`, twenty minutes ahead, renewed while the Job runs and
until it has run twice its deadline), so that the Job's own end is the
one told and the attempt is not told "ran too long" before it; a Job the
cluster no longer runs, or one ended unheard, is overrun at the
attempt's limit and told (ADR 0166, proposed). Any other
Job that fails of itself, its own deadline included, is told as before; a
Job the dispatcher deletes whole (a storage step's, a
leftover) is gone before it can fail, and records no end.
A failed Job of the session tiers (a session's copy to the store,
restore, archive or forget: a volume Job, labelled with its session) is
told once per session and kind of failure (ADR 0143): the
first, with why in session-tier's own words (the line its `fail` writes,
cut before what restic said, the store's address left out, identifiers
cut to their start; the cluster's words for a Job the cluster ended), in one
notice with the other sessions whose step fails the same way within ten
minutes of the first of a kind, or within an hour once that kind was told;
further failures of the same session the same way are recorded as
`notice.withheld` with why (`told_once`) and not sent. A session told of
whose step fails again six hours or more after its first failure is told
once more, of high importance, with every other session of that kind
that has failed for six hours and not yet been told twice: it needs the
owner. Failures a maintenance window held and that are not back after
its grace are taken in the same way. Then nothing,
until the session's step succeeds (forgotten: a later failure is told
afresh) or has not failed for twelve hours (woken, or the copies paused).
The kind is the line with its numbers and identifiers taken out, or the
cluster's words for a Job that left none. What was told is kept in the
mark `notices.storage`. A session's first failure of a step the tiers
try again by themselves (copy, archive, forget) of a kind a retry can
fix (session-tier's line, with what restic said, speaks of the store as
unreachable, refusing, slow, or of a command ended at the Job's time or
a lock not got) is held: recorded as `notice.withheld` with why, told as
above only if the session's next try of the step fails too, and
forgotten, never told, if it succeeds. A session told of whose step
then succeeds is named in a line ("Since told failing, these
succeeded: ...") in the next notice the dispatcher hands on, not in one
of its own (mark `notices.storage-recovered`; ADR 0163,
proposed).
The notice of a failed Job that ran a lifecycle session's pod
says why it ended (killed for memory at its limit, evicted) and that the
session, if it was in a turn or had commands running, is woken again and
told why; a scheduled run's, that it is not (ADR 0140, proposed).
An agent named as a reader of the log reads who raised each notice, why
and when (`dispatcher notices`); its words only where its own agent
raised it or it is the dispatcher's about its own log, since a notice of
a message is that message's words. A reader the owner also names in
`dispatcher.noticeReaders` (empty as shipped; ADR 0134,
proposed) reads the words of every notice to the owner and of every
message sent to him, which can carry other agents' words; not the
owner's own messages nor those between others, and nothing of Slack
itself; a notice's task, which carries its words, shows them to the
owner and those readers only. A reader reads from each of its pods by the pod's own token, a
lifecycle pod's too, beside the token all agents share that a job's
template gives it.
While a maintenance window is open, the notices a planned stop explains
are held and recorded with the window; one notice at its end (below,
"Maintenance windows").
(2026-11-25) Such a run has its agent's time limit (the Job's deadline,
plus ten minutes; thirty minutes where there is none) and records its cost
as `run.usage`, as a routine's run does.

Who may write to an agent and its sessions (ADR 0047): the
owner, the agent's own sessions, a session answering a message it was
sent, and the agents its `writtenBy` lists (the dreamer among them if
named: ADR 0107); nobody else. With no list,
only the owner and those cases. A message that is not allowed is refused
at sending, with who may, and recorded as `message.refused`; `peers` marks
what the caller may not write to.

A message at a time (ADR 0074, proposed): `dispatcher
send --at TIME TO 'TEXT'` asks for a message later, to the sender itself
or to anyone it may write to; TIME is a UTC clock time, a date and time,
or how long from now, at most seven days ahead. What was asked is an
event (`message.timed`), so it outlasts the dispatcher and is in the
backup; the router's pass sends it at its time as an ordinary message
under the same id, the address resolved and the right to write judged
then, and records what became of it once (`message.timed.done`: sent,
cancelled, refused). It is sent as the session that asked, which proved
itself then, whatever pod the session is in at the time or none (ADR
0144); one whose sending fails holds no other back, is tried
at each pass, and after an hour of failing is refused and its sender
told; one sent late says how late. `dispatcher timed` lists a sender's
own and cancels one. A session is told at its start to ask for such a
message in the turn in which it says it will do something at a time.

`peers` lists who is worth writing to (2026-11-27). The agents a message
does something for: those the cluster defines with a job (a message
starts a run), and interactive ones, defined by a standing pod that
carries the label `agent` or, for one the cluster no longer defines,
while a session of it that runs is interactive (a message waits for one
of its sessions). Not the place, which is no agent, and not an agent
whose runs are headless and that has no job a message starts (the
hourly usage reading). Then the sessions seen within `--since`: every
one that runs, first, then by when last seen; of those that do not, only
the latest of each agent and name, or one a message was exchanged with,
and only of an agent the cluster defines or of the place. `--all` lists
every session seen. A session that its name reaches is shown as
`AGENT/NAME` or `PLACE/NAME`, the address that outlives a restart, with
its id shortened beside it; `session/` and the first eight characters of
an id resolve too. The API's `/v1/peers` (`?all=yes`) adds `named` and
`running` to each peer.

Sessions on the owner's own machine (ADR 0049) are a place with
a token of its own (the dispatcher's `host` role; the place is
`dispatcher.host.place`, `host` by default), outside the cluster, with no
pod. Each is `PLACE/NAME`, named for the directory it runs in unless
`DISPATCHER_SESSION_NAME` says otherwise; which of the place's sessions a
caller is, is its word. They write to any agent and session, as the owner
may, but are not the owner: a message from one to `owner` is a notice, and
the owner's inbox is not theirs. Agents write to them as ADR 0047 allows
(`dispatcher.host.writtenBy`). The same hooks carry messages into them,
with `DISPATCHER_URL`, the host token and `DISPATCHER_PLACE` from the
environment. One runs while its waiter listens or a hook was heard within
a day. One that is not running is not started by a message: the message
waits, and the next session of its name there, or the same one resumed, is
handed it. The dispatcher's Service may be a LoadBalancer
(`dispatcher.service.type`; the local values do this, on port 8379), and
`scripts/deploy.sh CONTEXT env` writes `.local/dispatcher.env`.

The machine may run the watcher too (ADR
0076, proposed): `dispatcher
attend` with the place's token says a session there ended when the
harness process its `SessionStart` hook recorded has gone (asked of `ps`
where there is no `/proc`), instead of after a day. It opens no session
and types nothing: the terminals are the person's. For a name that
messages wait for it runs the machine's own command, if one is set
(`DISPATCHER_ATTEND_NOTIFY`), once, and says so on the messages. What
keeps it running is the machine's configuration.

The owner goes to a session with `carman go` (ADR 0057, proposed): the
program asks the dispatcher for the sessions, lists those that wait on him
first (idle with a message for him unread, then working with one, then
idle, then busy, then those not running that can be gone to), and for one
in a standing agent's pod runs `kubectl exec` there into `agent-view`, a
tmux session of its own that holds that session's window and no other
(ADR 0071), with no status line and no
prefix, and ends with the window. How the attach ended tells a
leave (status 0) from a dropped connection, after which `--keep` attaches
again, and goes again for five minutes to a pod that has restarted and
has no view to show yet. A standing agent's session that the owner closed
(its harness and then its shell left, so that the pod has no window for it
and has forgotten its name) is opened again in its pod first, with
`agent-open NAME DIR ID`, the directory read from the conversation, and
never beside a harness that has the conversation open; the list says of
it `closed, opens again when gone to`. A job's kept conversation that is open in the
pod made for it is attached to there (`agent-attach`), found by what the
dispatcher says or by the pod's label; one open nowhere is still opened
by the checkout's `agent resume`. Why going to a session failed stays on
the screen until a key is pressed.

`carman go --new NAME` opens a session in a standing agent's pod and goes
to it: `kubectl exec` runs `agent-open` there, in `--dir` (the pod's
`~/work` unless given), on `--model`, so the pod remembers the session and
opens it again when it starts. The agent is the one `--in` names, the only
standing one, or the one picked on a terminal; the dispatcher's peers say
which agents are standing. A name that is taken in that pod (a running
session, a remembered one, a window) is refused and nothing is opened.
The dispatcher lists the session once its harness has started.

The list says which sessions need him, with how many in a line above:
one with unread messages for him, and one that is idle and went idle
after he last went to it (`idle, finished 07:25, not seen` against `idle,
seen`), where what it finishes is his to see: he opened it, opened it
again or went to it, it is his conversation, or who opened it is not
known. One another opened that he never went to (an agent's pod, the
dispatcher for a task another made) is `idle, finished 07:25, not yours`
and not counted, and so is a session of a task he is attached to now; the dispatcher
says which (`not_his`, with who opened it). A session's record keeps when it went idle; going to a session
records the visit (`session.visited`, the owner's to record) as it marks
its messages read.

`carman top` is a live screen of the installation, read again every few
seconds and changing nothing: the sessions, the dispatcher's tasks and
who is calling the model, the queue, the accounts and their windows, the
spend by agent, and the pods against their limits; enter on a session
goes to it. It reads the dispatcher's API as the owner, the client's
`plan --json`, and kubectl; `--once` prints it as text.

The same program gives the owner what he otherwise reads from a checkout:
`carman status`, `carman plan` and `carman queue` run the dispatcher's
client (`status`, `plan`, `priority list`) and print its words, and
`carman queue add 'WHAT'` and `carman queue drop|first|again ID` change
the owner's list through it, an item with no priority named going under
the default one; `carman
inbox` shows what is unread for him, with each message's first lines, and
`carman inbox --read` or `carman read ID` marks it read. Going to a session
marks read what that session sent him. A task's ask for more is
answered there too (ADR 0162, proposed): `carman asks` lists
the open asks that went to him, newest first, each with the command
that gives it; `carman give ASK` (the ask's message id, or the task's
for its latest) shows who asks, what as the ask recorded it, its words
and where the task stands, asks y/N at a terminal (`--yes` to skip),
and gives it as `task extend` does (`/v1/lifecycle/asks/ID`, the owner
and his machine only); `carman no ASK ['WHY']` sends WHY to the asking
session as his message answering the ask's, and marks the ask refused.
Both refuse an ask answered already, one its task has asked again
since, and one whose task is finished, saying which. A no does not let
the session ask again before its hour. What only the owner may ask (the
log's events and tasks, his inbox) is asked with the owner's token, read
from the file `CARMAN_OWNER_TOKEN_FILE` names; the machine's token still
reads neither.

A standing agent's pod attends to its own sessions (ADR 0053, proposed).
`dispatcher attend`, started by `agent-session`, holds a session the
dispatcher believes runs in the pod to have ended when the harness process
its `SessionStart` hook recorded (pid and start time) has gone, and says so
(`/v1/attend/gone`). A message for a named session of a standing agent that
is not open waits for the pod to open it: the watcher runs `agent-open
--reopen NAME` for a name that is remembered there (a new window, or the
shell the dead harness left replaced), once, then again after a backoff at
most four times, and says on the message why it still waits
(`/v1/attend/hold`). A name not remembered is not opened. The session
opened again, or one of that name opened by hand, takes the messages of
the earlier sessions of its name that are not running. A message a wake
handed a session whose harness the watcher then finds gone, with no word
from the session in between, is recorded as not delivered and delivered
once more, marked as a second time: at least once, never silently lost.
What waits for a session whose pod ends is routed at that end (its pod's
word, its harness found gone, or the sweep's look every thirty seconds),
the end on record with that routing still to do (`reroute` on the
session's record) until it is done: a routing that fails (the session
runner not ready, the database or the cluster not answering) is tried
again at each sweep, each message on its own, and after five minutes
given up on record (`message.waiting`, key `routing`): its sender is told
as of any message that waits (ADR 0075: once, ten minutes after it was
sent, with the latest reason), the lifecycle's runner takes it as a lost
wake, and for a session not under the lifecycle it waits for the
session's next pod (a later message's wake takes it). A wake whose pod is the one that ended (a pod says its session
has ended while its Job runs on) is not open for a message routed then:
the message gets a wake of its own, whose pod waits for the ending one's
volume.

A standing pod opens again, at its start, the sessions that were open when
its last pod went (ADR 0129, proposed). The dispatcher says
which (`/v1/attend/reopen`, the pod's own agent only): of each name of the
agent that reported from a pod of this pod's name, the latest session (the
one last at work), if it was busy or idle when that pod went (the sweep's
end of a session whose pod has gone records what it was, `went_with_pod`),
nobody closed it and it did not end of itself; busy ones first, then the
most recently at work. The pod says when its container started, so that
after a restart of the container in the same pod (same UID) the sessions
of its own pod not heard from since are named too.
`agent-open --start`, run beside the rest of `agent-session`, has
`dispatcher reopen` open those, then the ones the pod remembers that the
dispatcher did not name and does not say were closed (one whose harness
had ended, its window left with a shell, is opened again), each with `agent-open
--start-one`: on its conversation, from the directory its conversation's
folder is named for, on the model it last started on for that start, said
to the dispatcher first as the pod's start (as the session's, run by hand in
one). At most `agent.reopen.atOnce` (3) harnesses are starting at a time:
the next as one's `SessionStart` hook records it, or after ninety seconds;
one whose window is there already holds no place. What is not opened (its
directory gone, no conversation in the home) is listed with why in the
pod's log. `agent.reopen.atStart: false` opens none at the start.
A session at work when the pod went is taken up again by the dispatcher
(ADR 0161, proposed): at the end of each turn a standing
session's hook says what its harness left running (background shells, and
subagents its conversation launched and was not told ended), kept on its
record while it is idle (`waiting`); `/v1/attend/reopen` gives with each
session what it waited on (that, if idle, and its open child tasks), those
at work (busy, or idle with any) after the busy ones, and owes each at
work the note (`session.reopen.owed`, once for its last word). The
router's sweep sends it as a message from the dispatcher (`message.ReopenNote`:
when the pod restarted, a turn cut or what it waited on, what is kept)
once a session of that name has spoken in the pod again, or three minutes
after to the one that went (`session.reopen.noted`); its listener, or the
watcher's line, starts the turn. A note not delivered within
`dispatcher.messages.waitNotice` (ten minutes) is told to the owner once,
by the session's name (`session.reopen.stalled`). A session idle with
nothing it waited on is opened and left idle: `--start-one` gives no first
prompt. Where the dispatcher did not answer (`agent-open --all`), and for
the watcher's opening for a message, a session opened again on a
conversation last written before this container started is
given a first prompt (ADR 0136, proposed): that the pod
restarted at the container's start, that any background shell, monitor or
watcher it started there is gone and its end will not wake it, that its
timed messages, watches and child tasks are kept, and to check what it was
waiting on and start again what it still needs (`dispatcher reopen --note`,
which `agent-open --run` asks); not where a harness started in this
container on it, which `--run` keeps by touching a file per session name
as it starts one. A standing pod runs no supervisor, so its
sessions have no registered commands to list.

A session that does not hear is noticed (ADR
0075, proposed). A pod's client
whose expired token the dispatcher refuses again and again (five in a
minute) is recorded once as `client.refused`, told to the owner, and shown
by `dispatch status`, by `peers` and in the reason a message for a session
of that pod waits; it ends (`client.refused.ended`) after two minutes with
no refusal. A session of a standing pod that is idle with no listener,
and has a message waiting, is given a turn by the watcher: `agent-wake`
types one line into its window, only when no client looks at the window
and its prompt is empty, and the turn's hooks take the message and start
a listener; on Codex, which has none, the line is its only wake, and is
queued in Codex first (`codex queue`, ADR 0181, proposed), which starts the
turn with a person at the window too and leaves what they typed as it is;
otherwise the message says why and the watcher looks again.
A message not delivered after `dispatcher.messages.waitNotice` (ten
minutes) is told to its sender once, with the latest reason
(`message.waited`); on the owner's machine, where nothing types into a
terminal, that is what a sender to a session with no listener gets.

A turn cut by an error is not left hanging (ADR
0080, proposed). When the model's
API fails for longer than the harness tries again (some minutes), the turn
ends with no `Stop` hook; the harness's `StopFailure` hook runs, and the
dispatcher's client there says the session is idle and cut, and starts its
listener. (Codex calls no hook then: at a terminal the pod's watcher reads
the cut from its conversation and says it; ADR 0148.) `session.cut` is recorded, and a minute later the dispatcher
sends the session a message to go on, with a wait that doubles for each
cut in a row and no more after the fifth; the owner is then told, once
for the row, that the session waits, with the error as its harness said
it.

The plan's usage limit is said to whoever waits (ADR
0067, proposed). A run started for a message that
fails with the limit's words is recorded as `message.limited`, and its
sender is told the work was not done and when the limit resets; the
dispatcher sends the message again once after the reset when the sender
asked (`--again-after-limit`) or `dispatcher.messages.againAfterLimit`
says so. The watcher reads each running session's transcript, and a last
entry that is the harness's stop at the limit is told
(`/v1/attend/limited`) to the senders of what the session took and has
not answered, and to whoever watches it, once for each stop.

### A trial's agents and the model (ADR 0065, proposed)

A trial installation's agents (ADR 0054) reach the model at a second
listener of the meter's (`egress.model.trials`, off by default), which
serves the model's API and nothing else: the proxy's own port, with its
other credentials, stays closed to the sandbox, and no credential goes
there. The caller is the address its connection comes from, looked up
among the sandbox's pods (a Role over pods there, to read): a pod that
says which trial and which agent it is, recorded as `trial/TRIAL/AGENT` in
the same `model.usage`. Only the models the installation lists for trials
pass (the cheapest unless said), and so many requests and so many
weighted tokens a day, all trials together (`requests`, `tokens`). A
sandbox pod names its trial itself, and agents stand trials up, so these
limits, not any agent's own, are what hold whatever runs there (ADR
0113, proposed). Two network policies let pods
labelled for it out of the sandbox to that port and into the
installation's namespace at it.

### Who comes in, and a pod's first second (ADR 0066, proposed)

Nothing outside the installation's namespace connects to a pod in it but
by a way in that is named: a service reached through a load balancer
says who its traffic comes from (`admitFrom`: a CIDR, or another
namespace's pods by label), and labelled sandbox pods reach the meter's
port for trials. The proxy, which puts credentials on what it passes,
admits only the pods that leave through it, whether or not the namespace
is isolated. On the kind of cluster this runs on, the network's rules
reach a new pod 0.1 to 1.2 seconds after it starts: until then its own
namespace refuses it, and its own rules do not hold it, which is why the
destination's rules, not the stranger's, are what closes the
installation. Every pod that is a client waits once at its start
(`dispatcher ready`) until the dispatcher, the memory and the proxy
answer. The proxy waits out a slow way out rather than refusing it: 30
seconds for a host outside to take a connection, and for its name to be
found, by that name alone and not first under each of the pod's search
domains (the meter's own connections likewise); a client's own timeouts
still bound each request.

### A trial's own proxy and meter (ADR 0068, proposed)

A trial (ADR 0054) may have the chart's egress proxy and meter, made
from the checkout (`TRIAL_PROXY`), so that a change to either is tried in
the sandbox. Its meter sends to a stand-in for the model's API
(`dispatcher stand-in`: the API's shapes, the headers of ADR 0064, one
credential, the word "ok", or a tool asked for where the conversation's
first message scripts it, so that a real harness does what a run does with
no model; `scripts/check-stand-in.sh` sets its answers' shapes beside
the API's), or on to the installation's meter for trials
(ADR 0065), where the trial's proxy is the caller. Or both
(`TRIAL_FORWARD`): the stand-in answers the sessions, from a script the
check gives it outside their conversations, and sends on only requests
shaped as the harness's local auto-mode classifier's (its system prompt,
no tools, its models, its max_tokens at most), the caller there being the
stand-in and the meter for trials their bound (ADR 0117). The classifier's
model is the trial's to name, not the harness's (`CLAUDE_CODE_AUTO_MODE_MODEL`
to every agent).

A check that calls the model through the meter for trials names no model
of its own (ADR 0157): `scripts/trial.sh CONTEXT
allowance [claude|codex]` asks that meter, from a pod of the trial's,
for a model no installation lists, and its refusal, made before anything
is counted, names the models trials may use in the installation's order;
the check takes the first of its harness's provider as the cheapest, and
the classifier the first Claude one.

The stand-in speaks the second harness's API too (ADR 0148, slice A4):
the plan's backend that Codex asks, at its own paths
(`/backend-api/codex/responses`, `models`, `/backend-api/wham/...`), so
that a proxy which sends the plan's host to it needs no rewriting. A turn
is answered with a stream of the Responses API's events, its use in
`response.completed`, the standing in the `x-codex-*` headers (the five-hour
window primary, the week secondary), the plan's limit refused as
`usage_limit_reached` and a WebSocket refused; the script is the same
lines, and a tool of the first harness's (`Bash`) becomes a call of the
tool the request offers Codex. `dispatcher stand-in try --harness codex`
has a real Codex complete a scripted turn against it, and
`scripts/check-stand-in.sh` with `HARNESS=codex` runs that in a trial; its
comparison with the backend runs through the installation's meter for
trials, which knows the second provider (A5).

### Another harness under its plan, in a trial (ADR 0147, proposed)

Whether OpenAI's Codex CLI can run as an agent's harness under a ChatGPT
plan, with the credential at the proxy, is tried in a trial and switched
on nowhere else (`TRIAL_HARNESS=codex` with `TRIAL_CODEX_SIGNIN` and
`TRIAL_PROXY`; `scripts/check-codex.sh
CONTEXT`). The trial's agent image gets one pinned release of the CLI,
held to its digests (`deploy/agent/codex-release`). A person signs in on
their own machine and puts the sign-in into a secret; only the renewal
beside the trial's proxy mounts it (`codex-credential`: it takes the
sign-in once, renews with the grant Codex makes, keeps the refresh token
that comes back, and is the only one that does). The pod is given a
sign-in that is a placeholder and names no account, and the trial's
meter puts the token and the account's id on each request, as an
installation's does (`egress.codex`; slice A5, below). Before the meter
knew the second provider the proxy itself held and recorded such a host
(`egress.watched`, gone with A5): the host closed but for the paths
named, the counted ones drawing on a bucket, an upgrade to a WebSocket
refused (Codex then asks over HTTP), the standing headers and the use in
the log. A job runs `codex exec` with memory by `AGENTS.md`, then
with today's two hooks unchanged, each call recorded. What this answered,
with a sign-in under a team plan, is in the ADR; the meter's second provider and Codex as a session's
harness are later slices.

### Codex's sign-in at the installation's proxy (ADR 0148, slice A3)

`egress.codex` gives an installation's proxy what the trial's had: the
renewal `codex` (`deploy/agent/codex-credential`, in the agent image), the
one refresher, which takes a person's sign-in once from a secret mounted in
its container alone (a renewal's `seed`, optional so that the proxy starts
first) and keeps and renews it on the renewals' volume; the token and the
account's id on every request to the plan's host, put on by the meter
(slice A5, below; until it, the proxy held and bounded the host itself as
`egress.watched`, which is gone): the model counted, the model list open,
the account's settings answered with `{}` (the real answer names the
person), the plan's usage and every other path refused (it names the
person, the account and the plan), and the plan's kind taken off every
answer. `account` is a label of the installation's for the records. A
pod holds the image's placeholder (`/usr/local/lib/codex/auth.json`),
which names no account, and fetches the pinned release with `codex-fetch`
until the image carries it (slice B1). `codex-check`, an agent's job on a
schedule, is the alarm that each of these still holds, with a short turn;
`scripts/check-codex.sh CONTEXT` runs it and checks the proxy's side (the
renewal's standing, the secret held to its container, the turn's use in
the proxy's log equal to what Codex said); `scripts/check-codex-pod.sh`
tries the alarm against a stand-in, with no cluster. A renewal that
fails tells the owner itself, before the token runs out: the renewal's
container has the dispatcher's address and the proxy's pod's token for
its renewals (audience `dispatcher-renewal`, mounted there alone; ADR
0153), which the dispatcher takes from the meter's pod
alone and only for `renewal.failed`; from anyone else (an agent's pod,
the agents' shared token, the meter) `renewal.failed` is refused and the
refusal recorded (`renewal.refused`, nobody told). It records
`renewal.failed` (the kind,
the service's status and code, since when, when the token runs out;
nothing of the token or account), which the dispatcher's notices compose
as for a run's use. Once for each kind in a row of failures, which a
renewal that gets through or a new sign-in ends: a refusal of the sign-in
itself at once, as gone for good and needing a new sign-in (a 401 that
says no more at once too, as most likely that); a refusal of the
renewal, no answer or no way to the service once that kind has kept on
six hours (`CODEX_RENEW_TELL_AFTER`) or half the margin is left. The
event's ID is the row's and the kind's, so the log keeps one however often
it is sent. The trial's live
sign-in is taken over once, by ADR 0147's steps with the trial disarmed
rather than taken down until the installation has renewed it; the
renewal takes a seed only newer than what it keeps, and renews two days
before the token runs out.

A token the plan's host refuses before then is renewed at once (ADR
0155): the meter, on the host's refusal of the
sign-in (a 401; a 403 only with a token's code or the host's
`x-openai-authorization-error`, not one of the codes Codex knows as a
policy's), writes an ask with no token in it to `/run/codex-ask/refresh`,
a volume in memory it and the renewal's container alone mount (read-only
there), at most once in `egress.codex.refreshOnRefusal` minutes (30; 0
none); the renewal's next round renews once for each new ask, whatever
time is left, at most once in the same bound, and not after a refused
renewal (only a person's ask offers a refused refresh token again). A row
of refusals ends with a request the host passes on a turn or on a path
refused in the row. Renewed and passing: recorded (`model.codex.refresh`,
steps `asked` and `passed`; a row with no ask, nothing), nobody told.
Refused: the renewal's own `renewal.failed`. Another token refused again
30 seconds after its first refusal, within twice the bound of the ask:
`model.codex.refused`, told once in the row as its own notice (asked of
the dispatcher again until it takes it), and no more asks in that row.
An ask after which the token stays the one refused (ADR
0169): the meter looks at the token it holds ten
minutes after each ask (no longer than the bound) and, the same token
still held in the same row, records `model.codex.unanswered`, told once
in the row as its own notice (the renewal did not read the ask: an image
from before it, or a container not running; or a refresh token refused
before), withheld with why where the renewal recorded `renewal.failed`
since the ask. `check-codex-credential.sh`'s part `meter`
tries the renewal's side; the meter's tests (`codex_renew_test.go`, and
in `cmd/dispatcher` against the stand-in) the meter's.

The renewals run in the agent image, and a new image of theirs restarts
the proxy's pod, which every agent feels: a deploy keeps the image they
run unless what they run has changed. What they run is read from the
chart as rendered (`scripts/renewal-files.sh`): each executable script
of `deploy/agent` a renewal's container names in its command or args,
and each script those name; the deploy hashes that list with the base
and registry and keeps it on the proxy's Deployment
(`renewal-source`). The dispatcher's binary the renewal calls to tell of
a failure is not counted. `scripts/test.sh` holds the list to every
such script the rendered pod names.

### The meter's second provider (ADR 0148, slice A5)

With `egress.codex` the proxy ends TLS for the plan's host as it does for
the model's API and hands every request to the meter, at a socket of its
own (`/run/meter/codex.sock`), with the caller's address; the meter
(`internal/dispatch/meter`, `Codex`, beside the first provider's `Proxy`,
which is unchanged) knows the caller by its pod and refuses one that is no
agent's, and passes: a turn (`POST /backend-api/codex/responses`),
counted; the model list; the account's settings, which it answers itself
with `{}`; the plan's standing (`/backend-api/wham/usage`) to the reading
job's pod alone, cut to its windows. Everything else, a path in another
spelling, a request compressed (the image's Codex sends plain), a turn
that is not one JSON object naming its model once, plainly, or is over 64
MiB (the body is not held: its model is read from its head, which Codex
writes first and must be in its first 64 KiB, and the rest scanned on its
way, a body found wrong cut before its last bytes, so that the meter's
memory is a few bytes a turn; the heads being read take at most 8 MiB
over both listeners and 1 MiB of one pod's), an agent
over its limit at the proxy (ADR 0064) and a request that names a session
another agent named first are refused with a 403 whose code
(`inference_hook_denied`) Codex takes as final, showing the meter's words
(so is a sign-in the backend refuses, which Codex would otherwise try to
renew); what passes in a moment (no sign-in read yet, the backend not
reached, no room to read a turn's head, of all pods or of the caller's) is
a 503, which Codex asks again;
an upgrade to a WebSocket is refused with 426, on which Codex asks over
HTTP at once (no setting of Codex's skips the WebSocket on the plan's
built-in provider): the proxy's route for the plan's host (an internal
listener `answer-codex`, whose log line records `x-codex-plan-type` as the
pod got it) answers it before the meter, which does the same as a
backstop. It puts on the token and the account's id the renewal writes,
read from the `renewed` volume mounted read-only in the meter alone
(`/etc/meter/renewed`; the proxy holds no token of the plan's), again when
the renewal replaces them, and keeps the one it holds while a file is half
written; it takes the plan's kind, credits and offers off every answer and
off the plan's own refusal, and cuts every error's body to what Codex
reads of it (its kind, words, and the limit's reset and window), which otherwise passes as
the backend said it (429 `usage_limit_reached`) and is a reading. The use
is read from the stream's `response.completed` (or its incomplete or failed
end; one ended as failed with no use counts what came; one cut before it
is an estimate, marked `cut`: its request at four bytes a token, the part
the session's turn before sent as cached, and what came) and recorded in the
first provider's names, so that a budget means the same number on either
harness: the input not cached as `input_tokens`, the cached as
`cache_read_input_tokens` (weight 0.1), the output, reasoning included, as
`output_tokens` (weight 5), the reasoning beside it; under the model that
answered and with `provider: codex` on the `model.usage` record. The
standing headers (`x-codex-primary-*`, `x-codex-secondary-*`: used percent,
window's minutes, reset) are `usage.observed` readings with the provider
and the account's label, a window named by its length (300 minutes
`five_hour`, 10 080 `seven_day`, another `N_minutes`). What plans reckons
per provider (slice C6, below), each reading only its own provider's
records and further back where the other's take places among the last it
reads (`meter.LastOf`); what places sessions on accounts and switches
them, the room a window leaves (`usage.room`) and the standing `dispatch
status` prints read the first provider's alone; budgets, task budgets and
the meter for trials count both. The meter for trials hands requests under
`/backend-api/` to the second provider, under the same trial limits. A
model of the second provider is priced by the installation's own price
table, else as the dearest it names of that provider, else the dearest
known (`limits.PriceOfProvider`).

### Planning per provider (ADR 0148, slice C6)

Codex's plan is read with no model: with `egress.codex` the usage
reading's job (`USAGE_CODEX`) asks the plan's usage path through the
proxy each run (`dispatcher reading --codex`), which the meter answers to
that job's pods alone (`METER_READING_AGENT`, now given wherever the usage
reading and Codex are both on) and records as a reading of the plan
(`usage.observed`, `provider: codex`, the account's label, no model; a
limit reached is the plan's refusal until the fullest window's reset).
What plans reckons each provider on its own readings: work whose first
attempt is on a tier of the second harness (an item's tier, a task's
`TASK_TIER`, else its class's ladder as written, `CMEM_ROUTINE_LADDER`,
else its entry's tier) is held by the queue (`holdSecond`) and the
admission rule (`providerRule`) on Codex's account alone, and every other
item and task on the first provider's alone, so that one provider's week
spent holds nothing of the other's. The rules are the same arithmetic (the
week against its line, the five-hour window at the plan's ceiling, a
refusal); Codex's refusals are its plan's, of every model, and its one
account (named `codex` where the installation gives no label) is always
the one held, so nothing is chosen or switched. `dispatcher plan` adds
Codex's account below the first provider's (its standing, room, the days
ahead and what a reset leaves; the priorities' shares divide its room
too; `budget.plan` stays the first provider's advice), and `dispatcher
limits` prices a point of Codex's windows on its own readings and use
(`limits.rate` with `provider`); the strongest model's pace is the first
provider's. The stand-in keeps Codex's standing apart once one is set for
it (`"provider": "codex"`), so a trial can hold each provider's work alone
(`check-queue.sh`, `check-reading.sh`, Codex columns).

### Two harnesses at parity (ADR 0148, proposed)

A design and a plan of slices; slices A1, A2 (the matrix's runner), B1,
B2, B3a, B4, C2 and C6 (above) are built (below), and `cmem hook codex` (A6, beside cmem's Claude Code
hook). The harness is a property
of a tier (`tiers.NAME.harness`: `claude` where unset, or `codex`), so
that every place that takes a tier's name (an agent's model, a ladder's
rung, a queue item, `dispatcher task create --tier`) takes Codex with no
new surface; a model named directly runs on the first harness, and a
session of a task keeps one harness from its start to its end. What
differs between the harnesses is behind one package (`internal/harness`:
the start, the stream, the conversation file and its readers, the
hooks' events and shapes, the terminal, the configuration written from
an agent's entry), with `cmem hook codex` and `dispatcher hook codex`
beside today's two. The installation's proxy holds and renews the
sign-in (ADR 0147's renewal, taking over the trial's live sign-in); the
meter gets a second upstream with a provider (paths, use, standing,
refusals), accounts and readings say their provider, and planning and
the queue's hold reckon per provider. One agent image carries both
harnesses, Codex pinned. Codex's sandbox does not start in an
unprivileged pod (nor in one with a user namespace of its own: what it
lacks is five system calls the runtime's default seccomp profile
refuses, ADR 0149, proposed, which changes no pod;
`scripts/check-codex-sandbox.sh CONTEXT` holds a cluster to that
answer), so restricted agents are held there by a managed
`PreToolUse` hook that reads the same rules, and an entry in auto mode
does not start on Codex until the sandbox does, unless its entry
releases that tier to bypass (`permissionModeFor`). A task crosses harnesses by a hand-over
that names the next tier, or by a move the platform makes when the
session cannot write one (`dispatcher task move`); a conversation is
never continued natively in the other harness.

Equal is a test: every `scripts/check-*.sh` that tries a real harness
takes `HARNESS` from its environment, `scripts/check-parity.sh CONTEXT
both` runs the matrix, and the record lists each check, what its Codex
column needs, and the few that stay the first harness's with the reason.
The runner (slice A2) holds the matrix as a table of rows, each a
check's command, its kind (a column for each harness, one harness's
alone with the record's reason, or no harness: run once) and the inputs
it needs; a row whose inputs are not given is `skipped`, and the
benchmarks among the rows (`bench-transfer.sh`, `stream.sh`,
`consolidate.sh`, `bench-stream.sh`) run only with `--bench`. Every row's
script sources `scripts/harness.sh` first, which takes out of the
environment what names the installation it is run beside (the dispatcher,
the memory, the cluster, the proxy and their tokens; `scripts/clean-env.sh`)
and puts a stand-in for `notify-owner` first on the path, so that a check
run by hand in an agent's pod reaches none of it; a check of an
installation by design (it names `CONTEXT`), a benchmark on the owner's
account and `consolidate.sh` say `harness_installation` and have the
environment back (ADR 0153). Each says, before it touches
anything, which harnesses its side is built for, naming on the others
each of its parts with the slice that builds it; the runner asks each
that first, so a side not built costs nothing and is `not yet` with its
parts. A check's own exit 3 with no part said is `inconclusive`, not
`not yet`. Each check runs in a trial of the runner's own name, taken
down after it, so that it starts as it would alone (the trial's name
always ends `-p`, so it is never one a caller works in); the runner ends 0,
3 when nothing failed and something is not yet, or 1. `scripts/trial.sh`
takes the harness as `TRIAL_HARNESS` (a check passes on its `HARNESS`),
which replaces ADR 0147's `TRIAL_CODEX`; a person's sign-in is read only
under `TRIAL_CODEX_SIGNIN`, so that a trial on Codex alone never claims
or takes down the one a person put there. A check that skips for want of
a tool says so (`harness_skip`) and is `skipped`, not `pass`. The checks
that need the owner's rights (`check-dispatcher-admission.sh`,
`check-ingress.sh`) are given a context of their own
(`PARITY_OWNER_CONTEXT`), and those of the sandbox's policies the
trials' namespace.
The slices are in the record, in four groups (A, B, C and E); groups A
and B give a fallback switched by hand for headless work. After parity, two
evaluations set each tier's Codex model and effort: `bench/transfer`
with a Codex arm (M8), and a fixed set of an installation's past tasks
by kind, scored against the tier's present model, cost reckoned in
list-price dollars for a successful task and, where they can be
measured, in points of the plan's windows.
The second is built (slice E2, `bench/tiers` and `scripts/bench-tiers.sh`):
a selector that draws the set and its reserve from the dispatcher's
records by a written rule (the same records and seed, the same set), a
case kept as two parts apart (what a run is given, what scores it; the
runner is never told where the second is), the mirror and the library cut
at the case's time, one arm a trial closed to the world (every pod
labelled `closed-to-world`, which the sandbox's policies let reach only
the pods so labelled, the names and the meter's port for trials, and the
trial's proxy closed to every address), the scorers
(the answer's parts, known faults fixed by a later commit of the branch
reviewed, the repository's check and the reference's tests on the run's
branch, decisions and other findings by two blind judges through a seam)
and the report with the record's rule. It is
not one of the matrix's rows: it measures, it does not compare the
harnesses' mechanics. E3 wires it to run (ADR 0164, 0170): the
judges are one model of each family given no tool (`bench/tiers/judge.sh`,
the code a finding cites shown beside it); a build's check runs in a pod
of its own that reaches nothing and holds no credential
(`bench-tiers.sh score-checks`, the controls first, before any run); and
a case larger than one of the plan's five-hour windows is held at the
plan's limit and goes on after the reset (`run --wait-limit`), its trial
and task kept, the wait in no time and the first call after it said apart. A
build case is drawn only where a run from its start can pass its check
(ADR 0171): no merge between its start and its reference,
its own change laid on the start without conflicts, no test naming what
only the reference made; its control also lays the reference's own
change on the start and runs the check.

Built (slice A1): `tiers.NAME.harness` in the chart and
`internal/modeltier`, a tier's name starting with no vendor's model
prefix and its effort one its harness takes; a Codex tier needs the
installation's Codex account (`egress.codex.enabled`). `internal/harness`
holds the kinds, the efforts, decision 9's table of modes (with the
effective mode, the chart's default where an entry names none) and the
list of the kinds of start not built on Codex, in a file the chart reads
too (`files/harness.json`, held equal by a test), so that the render
refuses a Codex tier wherever the definition would start one (an agent's
model or ladder, the dreamer's, the queue's) and the dispatcher refuses
a task (by `--tier`, a tier's name as its model, or a child) and a queue
item on one, and `cmem routine` a run, each with the list's reason
(`harness codex: ... (until slice ... of ADR 0148)`); nothing falls back
to the first harness. Tasks, items, sessions' profiles and runs record
`harness_name` (claude until later slices); a child inherits its
parent's as it was made. `permissionModeFor: {TIER: bypassPermissions}`
on an entry is checked (a defined tier, that one value). Hard is the
strongest tier's model: `DISPATCHER_STRONGEST` is `queue.strongest`,
else the tier `hard`, given whether or not the queue runs, and a
strongest that is no tier and no tier's model fails the render; no
family's word makes a model hard. `scripts/check-tier-harness.sh
CONTEXT` tries it in a trial.

Built (slice B1): the agent image carries the pinned Codex release
(`codex-fetch` at the build, held to `deploy/agent/codex-release`'s
digests; Codex is open source, so a published image carries it too) and
its managed configuration in `/etc/codex`, root's: `hooks.json` (the
memory's hook, run with no trust asked) and `managed_config.toml`, which
Codex puts above a home's and a command line's settings (its own
memory, analytics, update check, plugins, apps and daemon off, requests
not compressed). The warm image carries it as a layer of the agent
image under it. At each start `agent-env` lays out Codex's home
(`CODEX_HOME`, `~/.codex` until the slices that move it onto a
session's volume): `dispatcher harness codex-home` writes its
`config.toml` (a repository's `CLAUDE.md` read by Codex's fallback
file names, the entry's MCP servers from the first harness's JSON, a
server Codex cannot take skipped and said), the image's placeholder
sign-in and the home's own `~/.claude/CLAUDE.md` linked as its
`AGENTS.md`; `agent_skills` links the installation's skills into its
`skills` as into the first harness's. The model is told each skill's
name, description and path: the pinned release leaves the descriptions
out by default (`omit_skill_descriptions`), which the managed settings
switch off. Codex cuts a description at 1,024 characters, and all of them
evenly where the list passes 2% of the model's window. A restricted entry
is not listed Codex's bundled skills or its plugins', which its hook does
not let it read (the plugins' are said as below). An entry's plugins (slice C5,
decision 10) are installed by the first harness's CLI as for any start,
and Codex's home is laid out after them: of each plugin the entry names
(`AGENT_PLUGINS`), as `installed_plugins.json` records it, its skills
(`skills/`, and the paths its manifest adds) are linked into Codex's
`skills` as `PLUGIN:SKILL`, which is how Codex names a skill it finds
beside a plugin's manifest, as the first harness does (PLUGIN is the
entry's name for it, never the manifest's, and nothing outside the
plugin, links followed, is read); its MCP servers
(`.mcp.json`, and its manifest's) are written as `plugin_PLUGIN_SERVER`,
whose tools are then `mcp__plugin_PLUGIN_SERVER__TOOL` on either
harness, `${CLAUDE_PLUGIN_ROOT}` put in and given in the server's
environment, an entry's own server keeping a name a plugin's would take.
Links of ours are those into the plugins' directory, taken away when the
entry no longer names their plugin; a skill of the home's own keeps its
name. Hooks, commands, agents, output styles and LSP servers are not
carried: `codex-home` says, of each plugin that has any, which it goes
without (and any server or skill of a kind Codex takes that it was not
given), and a session's supervisor on Codex puts that on the session's
record beside the plugins that could not be installed
(`PLUGIN's hooks (not on Codex)`), said when he goes in. Codex's own
plugins stay off.

Codex has one 128 KiB budget (`project_doc_max_bytes`) for the project
instructions from the nearest `.git` down to its working directory, or
just that directory outside a repository. In each directory the first
file wins in this order — `AGENTS.override.md`, `AGENTS.md`, `CLAUDE.md`.
The home's instructions are separate. The supervisor checks the
physical directory in the session's profile at pod start. It logs a
cut or an unreadable file and records it beside missing plugins. It
checks the generated settings. A trusted project's own Codex settings
can override them. The pinned release renders this
repository's instructions in `scripts/test.sh`. Where the pod forbids
local Codex sessions, the suite says so and checks the file size against
the generated limit instead. Both harnesses can miss
instructions in a checkout made after startup, so the dispatcher's
start hook tells both to read them in full before working there.

`child-harness` takes a tier
(`dispatcher harness child`): a tier of the first harness gives its
model and effort; a Codex tier starts `codex exec` in bypass, from a pod
whose entry's effective mode (`AGENT_EFFECTIVE_MODE`, the chart's
reckoning, which the render's check uses too) is bypass, or auto with
the tier released (`AGENT_MODE_RELEASED`); from any other pod it is
refused with the list's reason. Those variables refuse the honest path;
the hold is the chart's: the pods of an entry with a free shell whose
effective mode is not bypass and that releases no tier mount
`/etc/codex/requirements.toml` (`allow_local = false`), under which
Codex starts no session at all. A model named directly is the first
harness's, as before.
`scripts/check-codex-config.sh CONTEXT` runs a turn in a trial's agent
pod against the stand-in: the managed hooks run with no trust asked, a
skill is listed and its script run, the MCP server's tool is offered,
both instruction files are sent; and in a job in auto Codex is refused.

Built (slice B5): decision 9's managed hook, which holds an entry's deny
rules (`agent.deniedTools`, `agent.permissions`' deny, its own) on a
Codex in bypass, for an entry whose shell is free. `dispatcher hook
codex --permit` is first on `PreToolUse` in the image's hooks, for every
tool, by its whole path and with `onFailure: block`; it reads the pod's
rules from `/etc/codex/permit.json`, which the chart lays in every
agent's pod from a ConfigMap (root's, read-only, on no volume of the
session; empty where no rule holds the entry), asks nobody and reads
nothing of the environment, and ends 2 with a reason for whatever it is
not sure of: no rules file, a rule it cannot translate, a tool the
seam's table does not name, an input it cannot read.
`internal/harness/permit.go` translates the rules (the seam's
`permit.rules`): a rule on a command is held on every simple command of
the line as bash reads it (`shell.go`: lists, pipes, groups, compound
commands, functions, substitutions of every kind, redirections, here
documents; and what a wrapper, `sh -c`, a shell given its script in a
here document, `eval`, `trap` or `find -exec` runs; not a script in a
file or down a pipe, which a free shell can always write), a line
that cannot be parsed or a command whose name the shell works out being
refused, and so a word before a wrapper's or a shell's command that the
shell works out and that is not one word in double quotes (it could
carry the command; where a quoted one could be the program's own word
or a flag of its, the line is read each way, and a shell's flags are
read as bash and as another shell takes them); a rule on an MCP tool by the names Codex could have
made of it; a rule on files,
where the shell is free, on the patch tool's paths, the known reading
and writing programs' arguments, redirections and the image viewer, as
the paths are written, and no further, which the start says; a rule on fetching by switching off
Codex's hosted search; a rule on the first harness's subagents on
Codex's; and a tool Codex has nothing like by there being none. A rule
in any other shape fails the render of an entry that names a Codex tier.
What passes no hook is switched off by requirements the chart lays over
the image's for an entry with a free shell under a rule (the shell that
is typed into, `features.unified_exec`; the hosted search where a rule
denies fetching), which leave the managed hooks alone to run
(`allow_managed_hooks_only`: Codex takes a hook's rewriting of a call
with no second look by the others), with each denied command's first
words again as Codex's own command rules (`[rules]`), the layer under
the hook. The
image's own requirements keep the hooks on. The limit, as ADR 0148
records it: Codex runs a hook through the user's shell with the
session's environment, so a session with a free shell that sets that
environment for a Codex it starts silences the hook; the hold is of the
honest path, as the first harness's rules in the home's settings are.
`scripts/check-codex-permit.sh CONTEXT` tries the five conditions in a
trial's pods against the stand-in, and `scripts/test.sh` asks the pinned
release for its tools and holds them to the seam's table
(`dispatcher harness codex-tools`), by the record of them in
`internal/harness/testdata`: the turn less what root's requirements
where it runs switch off (the table's column `off`, `dispatcher harness
codex-off`), and the record alone where the pod may start no Codex
session. What the release offers depends on the model's entry in its
model list, so the stand-in answers with the release's own
(`cmd/dispatcher/codex-release-models.json`, held to the binary), and
the record has a section for each kind of model: without code mode, with
it and the first form of subagents, with it and the second. The tools
are read wherever the request has them: beside the input, in it, in a
namespace, declared by code mode's `exec`, or named to a script alone.
Three tools that ask or tell a person past the dispatcher are refused
under any rule, the model told to use `dispatcher send owner` (ADR
0182, proposed).

Built (slice C4): a restricted entry (`tools: memory`, or a map) on a
Codex tier runs in bypass under the same hook, held to an allowance the
chart lays beside its rules (`restricted` in `/etc/codex/permit.json`,
from its `tools:`; `internal/harness/restricted.go`): the memory's
command, a map's `run` and `commands` by their first words, five of the
dispatcher's message commands where it takes messages, the known
reading programs on paths inside its `read:` directories, the
definition and the skills (links followed as the kernel follows them,
a relative path from every directory the line can be in), the patch
tool inside directories for writing, the MCP tools it names; a line is
read as bash and as dash, and anything the shell works out, an
assignment or a command named by a path refuses it, as does what the
shells read otherwise than one another or than the hold would (a line
carried on next to an operator, a descriptor of more than one digit, a
quoted word or a word right after `-` after `>&`, a here document's
end word with a new line or an unquoted one's body with a line carried
on, `time`, an unquoted `$PWD`, a `printf`
conversion that does not print, such as bash's `%n`, which sets a
variable: ADR 0148, decision 9). The hook tells the
session its limits at `SessionStart`. `child-harness` from such a pod
starts a Codex held alike and gives it no `-c` or other setting. The
way past the hook a free shell has (the environment of a Codex it
starts) is not within those commands. `scripts/check-codex-permit.sh`
tries it with a restricted job against the stand-in.

Built (slice C7): a restricted routine on a Codex rung (the dreamer, a
surveyor) runs the same way, its attempt in an empty directory of its
own. The dreamer, which is no entry, has its allowance and requirements
under keys of the chart's own (`_dreamer.json`, `_dreamer.toml`), its
effective mode and its ladders as written in its pods; a dreamer of
sessions keeps its ladders on one harness. On the first harness a
restricted routine's memory rule is the same commands the hook allows
(`harness.MemoryCommands`), no longer `cmem *`.
`scripts/check-session-schedule.sh` tries the dreamer on Codex against
the stand-in, a follow-up to its session refused a read outside what it
may read; `scripts/check-trial-agents.sh` the surveyor on the model.

Where no image holds Codex (a person's
machine, the transfer benchmark's trial pod, whose entry has every
tool), `cmem routine --flags --harness codex --rules FILE` holds a
`codex exec` in bypass as the dreamer is held in its pod: it writes the
allowance to FILE, from the same environment and the same reckoning as
the first harness's flags (`restrictedLimits`), and prints the flags that
give the session `dispatcher hook codex --permit --rules FILE` as its own
`SessionStart` and `PreToolUse` hooks (by its whole path, blocking where
it fails), their trust bypassed (Codex runs a hook given on its command
line no other way), with the hosted search off and no terminal for its
commands (`features.unified_exec_tty`), so that typing into a running
command (`write_stdin`, which passes no hook and which only a held pod's
requirements can take away) is refused. A home's own hooks still run
beside them, as no requirement leaves the managed ones alone there. `scripts/consolidate.sh --harness codex` and
the benchmark's `consolidate` on Codex start the consolidating session
so; on the first harness `consolidate.sh` gives the restricted flags,
the memory's commands alone where it gave `Bash(cmem *)`, in an empty
directory with the user's own settings left out.

Built (slice B2): `dispatcher hook codex`, the dispatcher's hook on
Codex, in the image's managed hooks beside the memory's: at
`SessionStart` it registers the session and hands it what waits, at
`UserPromptSubmit` it says the session is busy, after every tool call
(`PostToolUse`, no matcher) it hands what came during the turn as added
context, at `Stop` it hands what waits as a blocked `Stop`, whose reason
Codex makes the next prompt of the same turn (and with nothing waiting
the session is idle, and busy again at its next tool call if another
hook's blocked `Stop` made the turn go on), and at `SessionEnd` the
session has ended (idle,
where a supervisor keeps its pod). Codex chooses its conversation's id,
so a start names the dispatcher's session in `DISPATCHER_HOOK_SESSION`,
which Codex hands its hooks and, by the managed
`shell_environment_policy`, not its commands; the hook of a Codex one of
them starts (its parent's `CODEX_THREAD_ID`, not its own) registers a
session of its own, though its commands still speak as the parent's
session (`DISPATCHER_SESSION`; B3a keeps the learned id on the session's
record, which is where the two can be told apart, and does not yet tell
them apart).
A start that names none is a session under Codex's id, which its
commands read from `CODEX_THREAD_ID`. Codex's own subagents (their
prompts and tool calls) are handed nothing. What the hook adds is never
cut (`additionalContextLimit: 0`), but for a blocked `Stop`'s reason past
about 2,500 tokens, which Codex gives as its head and tail and a file
with the whole; such a reason ends saying how each message is read whole
(`dispatcher message ID --body`). The hook keeps within the time Codex
gives it, so that it is not killed after it has taken. The gate on
background work, compaction counted and a session at a terminal are
later slices'. `scripts/check-trial-messages.sh CONTEXT` with
`HARNESS=codex` tries it in a trial: a turn against the stand-in in
which a message sent during it and one waiting at its end are both in
the conversation Codex kept.

Built (slice B4): jobs on Codex. `cmem routine` reads its ladder as the
entry wrote it (`CMEM_ROUTINE_LADDER`, which the chart gives beside the
models where a rung is a Codex tier): a rung on a Codex tier is an
attempt of `codex exec` in bypass (`internal/harness` `CodexExec`: the
tier's model and effort, the prompt on standard input, `TZ=UTC`), its
last answer the attempt's report, a refused turn a failed rung after
which the ladder goes on, across harnesses as it likes. Every rung is
asked of the seam before the first attempt (`harness.JobMode`, as
`child-harness` is: under a deny rule only where the managed hook has
the pod's rules, a restricted routine until C7, auto not released until
A7), and a refused one refuses the run; a routine run as a session's
first turn has every rung on the session's harness (B3b). A run for a message (`agent-resume
--message`) asks `cmem turn --which` first: the tier's harness it was
asked for (a queue item's), the first harness for a model named, else
its conversation's, else its entry's tier's; on Codex, or refused there,
`cmem turn --message` takes the message as the session, runs the turn
with the session named to the hook (`DISPATCHER_HOOK_SESSION`), records
its use and answers (with why, where refused); the first harness's run
is as it was. A job's conversations on Codex are kept beside the first
harness's, in `codex/` of the job's kept conversations (Codex's own
files by a link from its home, and for each dispatcher session the
conversation Codex made for it, `ID.thread`, written as soon as Codex
names it, with `ID.lock` and `ID.scope`), so that an answer to a message
run goes on in its conversation; a conversation is not continued on the
other harness: a run asked for there begins a new one, told so. What a
run on Codex used is read from `codex exec --json` and Codex's files:
its last turn's count is the conversation's whole (`total_token_usage`,
not the turn's), so a run's own is that less what the conversation's file
held before it, and its subagents' conversations are added (`basis:
whole`); cut short, what the file had counted (`stream`). The plan's
limit reaches the stream only in Codex's words ("try again at 7:04
AM."), read as the limit and its reset by `cmem routine`, `cmem turn`
and the dispatcher (ADR 0067). Codex says no dollars: the run's cost is
nothing, and the task's budget at the meter is its bound. A queue item
on a Codex tier runs, its agent's runs jobs or tasks. Not
yet: a restricted job (C4, C7), and
`check-trial-agents.sh` and the stream's Codex arm, which need the
installation's meter for trials to know Codex (A5). `check-trial-messages.sh`,
`check-run-report.sh` and `check-queue.sh` (an item runs) with
`HARNESS=codex` try it in a trial whose plan's host is the trial meter's,
in front of the stand-in.

Built (slice B3a): a task's session on a Codex tier, headless, in the
supervisor (`internal/harness/session.go`, beside the headless turn it
shares with B4, `codexexec.go`). Each turn is `codex exec --json -` (a
first turn) or `codex exec --json resume ID -` (a later one), the prompt
on standard input, in bypass where decision
9 lets the entry's pods run Codex at all (`harness.SessionMode`: bypass,
or auto with the session's tier released, a deny rule held by the
managed hook of slice B5, of which the session's log says how far;
restricted, in auto not released or a mode that asks a person, the pod
runs no turn and says why), with nothing in its environment that its
hooks' shell would read first (`harness.CodexEnviron`). Codex chooses its conversation's id and names it in the
stream's first event: the supervisor reads the stream as it comes and
reports the id as soon as its file is there (Codex names it a moment
before it writes it), and the session's record keeps it
(`conversation`, `lifecycle.session.conversation`), once and never
another; each later pod is given it and resumes it. Whether a turn
resumes is whether the record has that id, not whether a file exists. A
pod that ended before the id was kept finds it again under the session's
`CODEX_HOME`, which the runner puts on the session's volume
(`/session/codex`): by the mark the supervisor writes there as Codex
names the id (`carman-session-SESSION`), else the conversation file that
began first, as its own first line names it, of those `codex exec` began
that no other session's mark names and begun after the hand-over the session took its task with
(a Codex the session's commands started begins its own later; a volume
passed on holds the session before's). A conversation on record that is
gone from the volume fails the turn at once, saying so. A turn that failed (`turn.failed`) says how by Codex's code
in the conversation's file, else by its words: refused for the plan's
usage limit (`usage_limit_exceeded`), with the reset of the window the
standing it last read shows full, else the words', which Revive holds the
wake until (`turn_limited`, `turn_resets`; an hour each time where none is
said, and cleared by any other failure); any other is an error of the model's
API, a cut turn, on record as `"cut": true` and woken again as every
failed turn of a lifecycle session is (ADR 0140's tries). The session
is named to the dispatcher's hook and its commands in Codex's process
alone. A person's terminal at the session is C3's (below).
`scripts/check-session-runner.sh CONTEXT` with `HARNESS=codex` tries it
in a trial, Codex asking the stand-in through the trial's proxy and
meter (slice A5): the id learned and kept, a registered command whose
exit wakes the session in its pod and resumes the conversation, a new
pod that resumes it by the id kept and answers, and a turn whose every
answer the stand-in cuts recorded as cut and woken again.

Built (slice B3b): the rest of a task's session on Codex across its
life, and the list no longer refuses one (a task's session, a queue
item's task, a decision child on a Codex tier start). Codex's
compactions are counted from its `PostCompact` hook, for the session its
start named, and the hand-over comes at the second; a pod only to compact
runs `codex app-server` (`thread/compact/start`, `internal/harness`
`CodexCompact`) in the session's `CODEX_HOME`, directory and
environment. The meter says a Codex answer by its thread (`Thread-Id`;
`Session-Id` is the root thread's, shared by its subagents): a record
says, by session, each thread's last answer and prompt
(`conversations`, at most eight), and the lifecycle takes as main the
one on the session's record, so `last_request` and the prompt's size
move as on the first harness. The gate at `Stop` knows a command Codex
left running by `CODEX_TOOL_CALL_ID` in its environment, and a subagent
in flight, of either of Codex's forms and at any depth, by its own
conversation's file, which says of each of its turns that it began and
ended (well, failed or interrupted; ADR 0182,
proposed); refused once, ended at the second, the subagents ending with
`codex exec`, or left at work, on record, where a person's terminal keeps
the harness. What cannot be read of those files in the time a Stop has
holds the turn's end once. The cold copy keeps Codex's home
with the volume, and `sessions.coldExclude` may not name a directory
that holds a harness's conversations; the archive keeps, of a Codex home
on the volume (`codex/`, a home's `.codex`), its conversations and the
sessions' marks only, from which Codex resumes. A session given a new
volume after its archive was forgotten has its conversation cleared in
that change (`conversation_cleared` in `lifecycle.session.fresh`),
whether its follow-up came before the forget ended or after, and its
first turn begins another. An earlier Codex session's conversation, in a task's history,
is the file its mark under `codex/` names. A routine run as a Codex
session's first turn is the session's one conversation (`cmem routine`
marks it, the supervisor learns it after the run). A session whose
bypass came by its entry's release of its tier says so
(`released_tier`). An attended agent's session with `workFrom` reads the
standing agent's Codex conversations at
`/var/lib/agent/standing/codex-sessions` (read-only). Tried by the Codex
columns of `check-session-life.sh`, `check-session-runner.sh` (a
background process at a turn's end), `check-session-schedule.sh`,
`check-session-tier.sh` and `check-session-tier-trial.sh`; a task moved
across harnesses is C1's, and until then a session that would take a
task over on another harness than the one before's is refused (`across`),
as is, at the render, an agent of sessions whose ladder is on two
harnesses.

Built (slice C2): standing sessions on Codex. `agent-open --model` takes
a tier as well as a model, and which harness, model, effort and
conversation a start gets is the seam's (`dispatcher harness session
WORD [--name NAME] [--id ID]`: the start's word, else the one the session
was opened with, else the entry's tier or model; with an id, the harness
whose home holds that conversation; refused, with the reason, where the
pod's mode is not one decision 9 lets that tier start in). A standing
pod asks the dispatcher for current tiers and the previous selection
before each launch. A remembered model or tier takes precedence over
the entry default, even if it was selected while the window was open.
The start hook records the choice against the
conversation id (ADR 0183). On a Codex tier
`agent-open --run` lays out Codex's home and starts Codex's TUI in its
window in bypass, its directory trusted on the command line, on the
session's conversation (`codex resume ID`) where it has one. Codex runs
its hooks only once a turn begins, so every start on Codex is a turn: its
first prompt is the reopening note, or a line saying the platform opened
it (one small turn each open). At a terminal
(`DISPATCHER_SESSION_KIND=interactive`) `dispatcher hook codex`
registers the session under Codex's own id, busy in its first turn,
attended where its process is Codex's TUI, and hands it nothing at
`SessionStart`; it writes the pod's record of the harness's process
(`/tmp/agent-harness/ID`: its pid, its start and, a third field the older
reader passes over, the harness), and which conversation the named
session is (`~/.config/agent/codex-sessions/NAME`, in the backup: one
name's, the newest; gone on with only in the directory it was held in;
removed by `agent-open --forget` and `--close`). A `codex exec` typed in
the window, a Codex one of the session's commands starts, and the threads
Codex's TUI runs beside the session (its title, a `/review`, a side chat:
by their `session_meta`) are headless or nothing, and take no name. No hook of Codex's waits,
so a session on Codex never listens (`peers`: idle, not listening): the
pod's watcher queues its line in Codex (`codex queue`; ADR 0181, proposed)
at its first pass, its only wake, a person at the window or not. The
prompt's hook knows the line, takes the messages as `wake`, so the turn is
theirs (ADR 0127), and refuses it where nothing waits any more. Where
Codex starts no turn of its queue (its last turn was interrupted, or none
began in 30 seconds) the watcher types the line (`agent-wake`) where
nobody is at the window, and a person there is told once for each message
whom it is from. A turn a person stops calls no hook either: the watcher
reads it from the conversation and says the session is idle. The line is
given for a message that never waits too (ADR 0117: a listener takes
that one; `/v1/attend` lists it apart, in `ifRunning`, which an older
watcher does not read), after asking the seam whether the window's prompt is empty
(`dispatcher harness empty-prompt PID`, the cursor's line on its input:
Codex's composer with only its dim placeholder; the first harness's
still `❯`). Codex calls no hook for a turn cut by an error of the API: the
watcher reads it from the conversation (the turn's end, with the error)
and says the session idle and cut, once a turn (the turn told kept in the
home, beside the names' records), and ADR 0080's rule tells it to go on.
The pod's start opens Codex's conversations again as it does the first
harness's (`dispatcher reopen` finds them under `CODEX_HOME`, the
directory from the conversation's first record, else, for one compressed
after a week, the one remembered for its name). `dispatcher harness
conversation ID` reads either harness's conversation for the checks: the
harness, the file, the directory, the model of its last turn and its
title. The stop at the plan's limit and a typed `/compact` stay the first
harness's (B3b). `check-unheard.sh`, `check-timed.sh`, `check-cut.sh`,
`check-session-model.sh` and the standing parts of `check-skills.sh` and
`check-lead-tasks.sh` try it with `HARNESS=codex` in trials against the
stand-in.

Built (slice C3): a person at a session of a task on Codex, and the
owner's conversations (ADR 0104, 0118) on a Codex tier; the list no longer
refuses them. Going to such a session opens, in its pod's tmux, Codex's
TUI on the conversation on record (`codex resume ID`, or a new one where
the session has none: an attended conversation's first line), in bypass
(the session's mode; an attended agent's entry, `auto` by default, needs
the owner's release of the tier, `permissionModeFor`), its directory
given and trusted on the command line, on the session's model and
effort (`internal/harness` `CodexTUI`), the session named to the hook as
an interactive one; no line is typed for him. Codex registers it at the
first line he types (its hooks run once a turn begins); its hook tells the
pod's supervisor that a turn runs and has ended, as the first harness's
hooks do there, and which conversation Codex chose, which the supervisor
keeps as a headless turn's (marked on the volume, on record) once its
file is under the session's `CODEX_HOME`, or finds again after the
harness is closed. Who typed a line is known as on the first harness, by
his attach (ADR 0127). The supervisor is the watcher there: a turn whose
end in the conversation carries an error was cut (told once, the session
idle; a cut already there when it opened is not told), and an idle Codex
that messages wait for (the dispatcher's look for the pod, `/v1/attend`)
is given a turn by the platform's line queued in Codex, a person at its
window or not (ADR 0181, as in a standing pod above; the typed line and
the word to the person where Codex starts none); a message that comes before his first line waits for
it, or for his leaving. `check-session-attach.sh`, `check-attended.sh` and
`check-attended-director.sh` try it with `HARNESS=codex`, but for auto
mode (A7) and a restricted routine's session (C7); the plugins are
slice C5's (below).
What Codex's own asking does with no sandbox, and what each mode that
asks a person would become, is ADR 0148's answer (decision 9); those
modes are still refused.

### Triggers (ADR 0063, proposed)

Beside the clock, a command and a message, work starts when something
happens. A rule of the installation's (`dispatcher.rules`) names events
(a type, a subject, fields of the data that must equal a value) and a
class; the dispatcher, reading its log with a place kept in `marks`,
submits one task for an event (`rule/NAME/EVENT-ID`), at most so many in
a period (an event beyond that is dropped and recorded as `rule.held`),
and none for an event about a run a rule started, so that a rule cannot
feed itself. The run is told what triggered it in `TASK_TRIGGER_*`, and
a routine's prompt says so. What happens outside enters two ways. A
watch (`dispatcher.watches`) is a job with no model on the dispatcher's
schedule: `dispatcher source` asks a URL or runs a command, keeps what a
filter keeps and tells the dispatcher its digest; the dispatcher records
`watch.changed` when the digest differs from the last it remembers. Its
`timeout` (2m unless said, at most 20m) bounds the look, and its Job and
task are sized to it, so a large page on a slow way out is held by
naming a longer one; a look its timeout cut says how much of the answer
came and how fast. A
hook (`dispatcher.hooks`) is a door at `/v1/hooks/NAME`, where a call is
recorded as `hook.received` only when its body is signed with the hook's
secret. Neither keeps the source's text: a value from outside is kept,
and carried to a run, only if it is a token (no spaces), so a run is
handed references and reads the source itself. Off unless written.

### The improvement loop (ADR 0058, proposed)

The platform keeps a list of what should be improved in itself, in the
dispatcher's log: an item is `improvement.noted` and the
`improvement.changed` and `improvement.briefed` events after it, folded
into its present state (noticed, agreed, building, done, declined), and
kept as long as the log is. The owner and the owner's machine read and
write it (`scripts/deploy.sh CONTEXT dispatch improve`, `dispatcher
improve`), and the agents the installation names; only the owner agrees
or declines. One agent, the surveyor, runs the routine `improve` on a
schedule: it reads the evidence since the last survey through one call
of the dispatcher (failed and missed runs, refusals, each run's cost,
what each deploy deployed (`installation.deployed`, written by the deploy
script: the commit and the subjects of the commits since the one before;
any agent reads the latest with `dispatcher deployed`, and its pod's
image is `AGENT_IMAGE`),
and messages and the part of a routine's report that says what it had no
tool for, asks the owner and left undone (`routine.report`, from `cmem routine`: the
result the routine stated, else its last words), with
their words only from the senders the installation lists), brings the list up to date, and asks for at most one brief. The
dispatcher decides, calling no model: the item is agreed by the owner or
of a kind and size the installation lets start by itself (none, by
default), no brief was written for it, the addressee is named, the day's
budget has room, and the plan's usage has room (pacing's `usage.room`
for every shared window, ADR 0060, or every window under a mark). A brief that passes goes as a
message vouched for by the dispatcher, which is the surveyor's only way
to another agent; with `improvement.send` off it is recorded with its
text and not sent. The owner is told in one line, at most once a day,
that items wait for his decision; with `improvement.notify` off the line
is recorded only. Nothing is merged or deployed by the loop. The surveyor
reads what others wrote, so it is held to the one command it uses,
`dispatcher improve` (ADR 0061, proposed).

### A folder shared with the owner's machine (ADR 0098, proposed)

Where the cluster runs on the owner's machine, `agent.share.nodePath` names
a node directory that is a folder of that machine, and
`agent.share.ownerPath` the same as the owner sees it. Every agent's pods
(standing, job, dispatched, and what is started from its job template) have
their own folder of it, `NAME`, at `/share`, mounted with `subPath`, never
another agent's; an init container makes it as the agent where it is
missing, since the node would make it as root. `share: false` on an entry
leaves it out. An agent gives the owner a document to read or edit by
committing it in its own repository, copying it into `/share` and naming
it in the notice as the owner sees it; it reads the owner's version back
from there and commits it as their edit. `agent-share` says how and checks
the folder (writable, under `agent.share.warnMB`) at each start and before
each notice; `notify-owner --help` ends with it. A `hostPath` carries no
mount options, so `noexec` comes from the node only. The risk is stated in
the ADR: pods can write into one folder on the owner's machine.

### Tools kept current without an image (ADR 0123, proposed)

A command-line tool released as binaries on a code host can be kept
current in every agent's pod without a new image. `toolCache.tools` names
each: the repository, the tag with `{version}`, the asset per
architecture, the release's checksum file, a smoke test, and optionally a
minimum age, a pin and versions to skip. A job with no model, `tool-cache`, hourly and
started by the dispatcher where it is on, runs three containers in turn:
`fetch` (the volume read-only) asks the releases API through the egress
proxy, with the credential the proxy holds, and downloads the binary and
the same release's checksum file, both from the tool's own repository's
assets, and checks them; `smoke` runs the new binary where it can write
nothing that matters, and ends all it left running before it writes what
passed; `place`, the only writer, puts it as `TOOL/VERSION/TOOL`, renames
`TOOL/current` onto it and keeps the newest five. A version placed from
another source than the values now name is fetched again. A failure leaves current as it was. Agents' pods (jobs,
sessions, standing pods) mount the volume read-only at `/opt/agent-tools`;
`agent-env` links each tool's name to the image's wrapper, on PATH before
the image's binaries, which runs current, else the image's own copy. The
Job policy, on whenever a tool is listed, admits the claim read-only for
every Job but the tool cache's, which must be exactly what its template
makes (`toolCache.pod`: containers, commands, variables, mounts, volumes,
the pod's labels; and the pod's seccomp profile and DNS) and hold no token
or secret. `pin` and `scripts/deploy.sh CONTEXT tools
run` take a tool back; `skip` takes current down from a bad high version. The volume is `ReadWriteOnce` unless said, which
holds the pods that mount it to one node. With no tool listed nothing is
rendered.

### Whose everything is (ADR 0130, proposed)

With a sandbox (and `dispatcher.sandbox.enabled`, on as shipped), the
dispatcher lists every `dispatcher.sandbox.every` (5m), with no model, the
sandbox's pods, claims, Services, ReplicaSets, Jobs, Deployments,
StatefulSets and CronJobs, and its own namespace's pods with their
workloads, dependents before their owners (a Role in the sandbox,
`dispatcher-reads-the-sandbox`, and get and list of Deployments,
StatefulSets and ReplicaSets in its own Role: reading only). Each object
no listed object controls is an entry (a controller reference is followed
only from an object no pod made, to a kind that makes it: a pod to its
ReplicaSet, Job or StatefulSet, a ReplicaSet to its Deployment, a Job to
its CronJob, a claim to its StatefulSet), sized by what
its running pods ask for and a claim's storage, and owned by: at home, a
lifecycle session (labels `lifecycle`, `session`, and so its task), a run
of a task (`dispatcher/task`), the session runner, a standing agent's pod
(`agent`), or the deploy (a workload, or a Job's CronJob, with helm's
`meta.helm.sh/release-name`), or the host place (below); in the sandbox,
the pod `made-by/pod-uid` names: a pod at home as above, a pod of the sandbox through what that
pod belongs to (a trial's dispatcher's Jobs are whoever made the trial),
a pod gone through the session that recorded it (`session.started`), else
the pod by name; a StatefulSet's claim is the StatefulSet's; an object a
person made (`made-by/user`, no pod) is the host place's where it says so
(below), else that user's; anything else has no owner. A session's owner is alive while its task is open or a pod of it
runs, and a session with no task while its lifecycle record has not
ended; a pod's while it runs. `sandbox.owners` records the entries when
they change. An entry the watch has seen with no owner for
`dispatcher.sandbox.unownedAfter` (30m, from the first pass that saw it
so, however old it is; and naming no controller that is not listed: one
being made or collected as the pass listed), or whose owner ended over
`dispatcher.sandbox.orphanAfter` (2h) ago, is
`sandbox.orphan`, told once per object, in one notice per pass: a line for
each owner's objects in a namespace (what has no owner in the sandbox
apart from what has none at home), naming each object, its size, the
owner and since when, why its maker keeps it where an agent annotated
`sandbox/keep` (quoted, as the agent's words), and the command that
removes them, for the sandbox only. A watch that cannot list for an hour is
`sandbox.unread`, told once. Nothing is deleted. A task's finish is
answered with what its sessions left in the sandbox (listed then), and
`dispatcher task finish` prints it with the command that removes it and
how to say why it stays.

What a pod of the sandbox made stays its workload's when the pod has
gone (ADR 0154, proposed): the watch keeps in its
mark, for each maker pod a listed object names, the workload it was part
of and that workload's owner, so a trial's dispatcher's Jobs and claims
are the trial's maker's after a rollout, alive while the Deployment is
listed and its owner alive; once the workload has gone too they are that
owner's as last seen, ended when it was first found gone (`trial` and
`via` on the owner say which trial and pod). An orphan of the sandbox whose owner
is a session is told first to that session by a message from the
dispatcher (or, past one gone, the first session above its task that is
not: ADR 0138's path), with each object, the command that removes those
not marked to keep, a trial's `down` and how to say why one stays, at
most once in `ownerAfter` for a session, and recorded as
`sandbox.leftover`; the owner is told of it (`sandbox.orphan`, saying it
was told first, and when) only where no session can take it, or it is
still there `dispatcher.sandbox.ownerAfter` (1h) later.

What a person makes by hand from the owner's machine (a probe, a
measurement) in the installation's namespace or the sandbox says so with
the label `made-by/place=PLACE`, the host place's name
(`dispatcher.host.place`, ADR 0049): at home on the pod, its workload or
a Job's CronJob, where no owner reference says a controller made it; in
the sandbox where one of the owner's own credentials made it (its
`made-by/user` one of `dispatcher.host.users`, and no `made-by/pod-uid`:
an agent's object is its pod's whatever it is labelled). Only those
credentials may write the label: in the sandbox the makers' mutating
policy writes it as the client sent it for them, and empty on create or
as it was on update for anyone else; at home the ValidatingAdmissionPolicy
`made-by-place-NAMESPACE` refuses anyone else's request that puts it on,
changes or drops it, but on an object with an owner reference (a
controller's, from a template, whose label is not read). It is the place's, alive, while
the installation has the place (`DISPATCHER_PLACE`, with the host role's
token); naming a place it does not have, its owner ended when the watch
first saw that. The check scripts put it on the pods they make, and the
deploy README says how to put it on a probe run by hand. A probe left
unlabelled and gone within the grace is never told.

### The node's disk (ADR 0124, proposed)

What one node holds, and each limit below and under sessions sized from
measurements of it (disk, memory, CPU, the copy lane, sessions at once),
is in [docs/capacity.md](docs/capacity.md), with the scripts that measure
it again.

Two parts, each off until its value is set. `agent.caches.bound` (a size)
holds each regenerable cache of an agent's pod to it: Go's build cache,
npm's, pnpm's store and pip's, where each tool's own setting or default puts
it, but only within the home or the shared caches, not in a work tree, and
only where it has its tool's layout. `dispatcher caches trim` (in the agent image with the dispatcher's
client) brings a cache over the bound down to three quarters of it, oldest
first, never what a build used or a tool wrote within `agent.caches.keep`
(an hour): Go's entries by the time Go sets on use (plus Go's own hour of
imprecision), npm's content only once no index names it and a pass later
than the index that did, pnpm's and pip's files of their own layout by age and not one a
project links to, pip's metadata and body together; npm's, pnpm's and
pip's not while their tool runs in the pod; one pass at a time on a cache
(a lock in its directory); a file whose time changed since the scan stays. Go's module cache is left. A standing agent's pod runs it at its start
and every `agent.caches.every` beside its sessions (`agent-session`); a
lifecycle session's supervisor does the same on the caches its sessions
share (`sessions.cache`) and its own.

`dispatcher.disk.enabled` has the dispatcher read each node's stats summary
from its kubelet every `dispatcher.disk.every`, as its own account (a
ClusterRole the chart then makes: `nodes` get and list, `nodes/stats` get;
not `nodes/proxy`), take the lowest of the node's, image and container
filesystems, and record `node.disk.low` when it falls under a line of
`dispatcher.disk.below` (25Gi, 15Gi), which the notices tell at once (not
naming the node, often a host's), once per crossing: a line is told again only after free space came back above
it by a tenth of it (`node.disk.recovered`, recorded). Every line but the
last is told only once the lowest has stayed under it for
`dispatcher.disk.after` (1h; 0s tells at once), with since when; one that
came back above the line within that time is `node.disk.low` with
`withheld`, which the notices record as `notice.withheld` (`came_back`)
and do not tell. The wait is kept in the mark. The last line is told at
once, and a line waiting goes with it. A watch that cannot
read for fifteen minutes (or reads a summary lacking a filesystem's figures)
is `node.disk.unread`, told at once with its last reading, once until it
reads again; its first reading after a start is `node.disk.watched`. What was
told is a mark of the log, so a restart tells nothing twice. The ADR lists
what else fills a node (homes past their claims, sessions' volumes, kept
Jobs' pods, images, the registry, trials): the watch sees all that is on
the kubelet's or the runtime's filesystem; the trim bounds only the caches.
It reads each filesystem's inodes too, where the kubelet counts them
(`inodesFree`), and tells at the same lines taken as shares of the
filesystem's size (25Gi of 188Gi: 13.3% of its inodes free).

### The disk as a place (ADR 0141, proposed)

With the watch on, `dispatcher.disk.admitBelow` (28Gi as shipped; null for
none) is a line under which no new lifecycle session starts, read on the
filesystem `dispatcher.disk.admitOn` names (image as shipped: the disk
where sessions' volumes are) and no other; `admitInodesBelow` (20) is the
share of its inodes free under which it holds too. The watch keeps the
hold: `disk.held` when a pass reads that filesystem of a node under either
line, `disk.released` once a pass that read it of every node whole has each
above both by their margins (a tenth, a GiB at least); kept in its mark, so
a restart, or a pass that cannot read, holds on. A node whose summary does
not name the filesystem is not read for the hold (and is told as unread);
a hold in force whose reading stops is told once more (`node.disk.unread`
with the hold: it stays until the watch reads, or admitBelow is set to
null), and the held starts' reason says so. A restarted dispatcher holds
new starts until the watch's first pass has read. A hold that begins with a crossing told is told in that crossing's
notice; else it acts at once and its notice waits `dispatcher.disk.after`
(ADR 0151): told with the first crossing told on its
filesystem meanwhile, or on its own once it has held that long
(`disk.held.after`), and recorded withheld if it ends sooner. A release is
recorded. The dispatcher's admission
asks the runner (`AdmitDisk`): a task's start (a new session, not a
hand-over's successor on its predecessor's volume) and a wake of a session
whose volume left the node (cold, archived, forgotten) stay pending with
the reason `for disk: ...`, as a task waits for a place in its pool, and
start in order when the hold ends; the session's record says since when
(`DiskSince`, moved to `DiskWaited` when the hold lets it go), which task
show and the list say, and its first turn is told how long it waited for
disk. A wake of a session whose volume is on the
node, a compaction, a person's wake (attach) and every pod of the owner's
conversations start; what runs is let finish. `dispatcher status` and
`carman top` say the hold and how many wait for it. Meanwhile the session
tiers give copies, which free the node, the store's place before archives
and forgets (a restore a wake waits for still goes first).

A copy that cannot leave does not hold the place from the rest: a session
whose copy failed goes after the copies not tried yet. Its failure is
told from its Job's end, once (below, ADR 0143); the
third failure in a row (`cold.failed` with `tries` 3), with the volume's
size, is told only for a copy whose Jobs' ends were not (one that never
ended, overdue). A session's pod measures its volume as it ends (a walk of
`/session` as du counts it, 20 seconds at most, five when the pod is
being stopped) and reports it with `hot`; the record keeps it
(`VolumeBytes`, `VolumeMeasured`), and task show and the list name the size
of each volume on the node.

A node may have two disks: a state disk (the images and the volumes) and
the VM's root disk (the system and the kubelet's own filesystem, with
pods' emptyDirs). `dispatcher.disk.filesystems` gives a filesystem lines
of its own by the kubelet's name (node, image, container), told apart at
those, the others sharing `below`; which one the hold reads is `admitOn`'s
alone. As shipped the kubelet's own (node) is told at 10Gi and 7Gi and the
hold reads the state disk (image). Each low names its filesystem and the
setting of its lines, the hold's as the disk where sessions' volumes are.
An agent's pod that is not interactive has its home and /work emptyDirs
limited (`agent.emptyDirLimits`, 12Gi and 8Gi): past them the kubelet
evicts that pod rather than the node filling. Standing agents' pods
(interactive: the desk's, the platform's) are not limited, and their homes
are volumes of their own, which no limit touches; the pods of the owner's
attended conversations with a lifecycle agent are limited.

### Maintenance windows (ADR 0135, proposed)

A planned stop (a deploy, the VM stopped to change it) ends every pod,
and each Job that ends failed would be a notice. A window says the stop
is planned: `dispatcher maintenance open 'REASON' --expected 10m` (the
owner's, as `scripts/deploy.sh CONTEXT dispatch maintenance ...`, or his
machine's, the host place's; never an agent in the cluster), `close
['WHAT I SAW']` by its opener or the owner, `show [N]`. It is events in
the log (`maintenance.opened`, `.closed`, `.settled`), made only through
`/v1/maintenance` and its rules (nobody emits `maintenance.*`): one at a
time; at most 30 minutes (the longest maintenance here, a deploy that
restarts a standing pod with a large home, is about 22), its end fixed
when it opens and never extended, closed as `cap` at it whatever
happens (a dispatcher down past it closes it on return before reading
what followed); none for an hour after one ends nor before it is
settled, three in any 24 hours.

While it is open, every failure is recorded as always; the notice of one
a stop explains (a Job or pod that ended failed, a task whose Job's end
was never heard or that did not start in time, a routine's session task
that failed, a disk, sandbox or usage reading not taken, a missed run)
is held when its own moment falls within the window, and recorded as
`notice.withheld` with `window` and `event_seq`. Never held: messages to
the owner, `notify-owner` calls (they do not pass through the notices),
a model switched, a disk under a line, objects with no owner, and
anything whose moment is before the window opened or after its end
(but a Job running at its end that ended failed within the grace after
it: the cluster marks a Job the stop killed failed only once it is
back). At
its end the owner gets one notice (within the 900 characters
`notify-owner` takes): who, why, how long; how many failed and of what
kind; how many came back as the dispatcher checked for itself (a task
that runs or is done, a session with a pod again, a template's Job that
succeeded since, a reading the reading job took since, a missed run
run since, a missed schedule's latest tick's task running; a task that
overran only when done or a new attempt has started since); the
first few not back; and the command for the detail. A lifecycle
session's pod with no pod since is judged by what the session waited on
when it went (ADR 0165, proposed): in a turn, held for
its commands, a registered command that ended with it, a wake on its
record, an open child task or a message asked for at a time keep it
expected back; idle with none of these, its storage hot or cold, it is
not needed back (its pod is made when it is woken), counted with what is
back, said apart, and never told. What the closer
says of the resumption is recorded as its word, never told as the
dispatcher's. Fifteen minutes after the end (the longest start of a pod
here), what has still not come back is told as it would have been, with
a sentence naming the window, and the window is settled; nothing is held
after. A real failure of a held kind is so told at most 45 minutes late.
`carman top` shows an open window above every pane and first among what
runs.

### The node's build slots (ADR 0133, proposed)

A heavy command (a build, a type check, a lint, a test suite) takes one of
`agent.buildSlots.count` (2) slots of its node before it runs, wherever it
runs: a session's pod, a job's, a standing agent's. The agent image links
`go`, `npm`, `npx`, `pnpm`, `pnpx`, `yarn`, `turbo`, `tsc`, `jest` and
`vitest` to its wrapper (`build-slot`), which `agent-env` puts first on
PATH where `AGENT_BUILD_SLOTS` is set; the wrapper hands the next command
of that name to `dispatcher slot run`. That runs a command `slots.Match`
does not find heavy at once (`exec`), and a heavy one (go
test/build/vet/install of any package; a script by its whole words) in a
slot: asked of the dispatcher by the pod's own token with what it is, its
session and its node, waited for (said on stderr, with who holds the
slots and to run it in the background if the wait may outlast a tool
call), the lease renewed every 15s while the command runs with
`BUILD_SLOT` and `BUILD_SLOT_PID` in its environment; in mode `on` alone
it stands between the command and its caller: the command runs under a
guard (the same program, with the parent-death signal and as subreaper)
that ends it, and all under it, and gives the slot back, if the wrapper
is killed, and the wrapper ends as the command does (its code, or killed
by its signal), the slot given back with the exit code by a helper (the
same program, `build-slot-watch`, its stdio `/dev/null`, its calls
bounded) that nothing waits for. In every other case the command
replaces the wrapper (`exec`), as it is. A command run inside a
slotted one (the wrapper that holds the slot alive) runs at once: one
command, one slot, and no wait on one's own parent; a heavy command run
without a slot, on any path (no slots, no client, mode `off`, no
answer), is marked so too (`BUILD_SLOT=none`), so that one that asks for
a slot for itself (`scripts/test.sh`, which keeps its own ask besides)
is not handed back to the wrapper. The tool cache's wrapper, after this
one on PATH, skips it when it looks for the image's command. Heavy commands run within the bounds in mode `on` only: Node's heap set to
`nodeHeapMiB` (3072) where unset (a higher one left, and said), pnpm's
workspaces and turbo's tasks one at a time unless said.
`scripts/test.sh` takes a slot for its whole run itself.

The dispatcher keeps the leases in its database (`build_slots`, internal
`slots`): a free slot of the node to the oldest waiter heard from in the
last 9s; a renewal or a waiter's asking again is one row's write outside
the write lock, which only asks, gives, grants and lapses take; a lease
not renewed for `lease` (90s) while the dispatcher was heard from (a gap
of 30s without calls, or its start, restarts that count) let go of by
the next call; a hold past `maxHold` (2h) recorded and shown, not taken
back; a stopped waiter's place kept a minute for the same command of the
same session. Each grant, give, interrupted wait, lapse, long hold and
run without a slot is an event (`slot.taken` with `waited_ms`,
`slot.given` with `held_ms`, `exit` and in mode record `would_wait_ms`,
`slot.left`, `slot.lapsed`, `slot.overheld`, `slot.unslotted`), reserved
to the dispatcher. The mode (`off`, `record`, `on`; `agent.buildSlots.mode`,
`record` as shipped, or the owner's, set at run time in
`build_slot_settings` and read at each ask): in record every command holds
at once, is `exec`ed unbounded after one ask of 0.5s at most, and the
helper beside it renews the lease and gives it back at its end, which
records the wait it would have had. A refused connection runs the
command at once in every mode. Where the pod last heard the mode is on
(the wrapper keeps it in a file), a first ask with no answer for
`unreachable` (30s) runs the command without a slot, said, and the
helper tells the dispatcher afterwards where it can; elsewhere it runs
as it is after 0.5s. A first ask with no answer in its time is not made
again by the pod's wrappers for 30s (its commands run as if it had
been), and after that it is waited for 0.5s, `on` or not, until the
dispatcher answers again: a hung dispatcher costs a pod one wait, not
one per command. Mode `off`, heard, is not asked again for a minute.
The signals a command's caller left ignored (nohup, a job in the
background) stay ignored in it on every path, the wrapper's shell saying
which (Go's runtime keeps only SIGHUP's and SIGINT's). A new ask takes back only a place its waiter gave up
(stopped), never one another wrapper still polls. A waiter with its place
waits through the dispatcher's silence (errors, 429, slow answers),
jittered, for `outage` (10m), then runs without one by its place, a
minute apart; a refusal runs it at once. `dispatcher slots [--days N]
[--recent N]` (with a line a day: runs, waits p50/p95/longest, runs
without a slot, the longest hold), `dispatcher slots mode`, `dispatcher
status` and `carman top`'s cluster pane show them.

### What the pods use, and waits (ADR 0132, proposed)

`dispatcher.usage.enabled` has the dispatcher read each node's stats summary
every minute (the disk watch's ClusterRole), with no model, and keep each
pod's memory working set and CPU (the mean over the minute, from the
cumulative counters) and each node's CPU and memory used and had, and its
pressure: the share of the minute some task stalled for CPU, some and all
for memory and I/O (from the PSI totals). Each pod of the installation's
namespace and of the sandbox (a Role there: pods, list) is said to be for
someone from what is recorded: the dispatcher's labels and its records of
sessions (a session's agent, session and task; a run's task; a standing
agent's), the controller (the platform's services), a trial's labels, the
sandbox's maker (`made-by/pod-uid`, ADR new-sandbox-owners, before
anything else a sandbox pod's own labels say); where it
cannot be, the record says why, and other namespaces' pods are kept with
their namespace and no owner. Rows are kept each minute for a day, as
five-minute means for eight days and hourly for 92 (about 110 MB at 40
pods), rolled as each bucket ends.

Waits, recorded whatever the flag says: each `task.started` says
`queued`, its pool and how long it was pending since it was submitted or
woken, and of that how long its pool was full (whatever held it besides;
not admission's holds with room in the pool); each session's first start
and each wake say on `lifecycle.session.starting` how long they waited for
room among the agent's sessions with a pod (`room_ms`, `sessions.maxLive`).
With the flag, each listed pod's making and scheduling are kept, a pod not
scheduled a minute after it was made is `pod.unscheduled`, once, with the
scheduler's reason (recorded, not told), and one deleted or ended before
it was scheduled is recorded so (a waiting pod gone from the listing,
which leaves out ended pods, is read by its name).
The build slots' `slot.taken` and `slot.left` are read where they exist.
`dispatcher usage pods|pressure|waits` (the owner and the readers) gives
memory and CPU at the median, 95th percentile and most by kind and agent,
each node's pressure by hour against the pods and sessions that ran, and
the waits' percentiles, from the finest step that covers the window.

### Worker details (proposed)

- **Permissions.** `dontAsk` mode with an allowlist is the documented headless
  setting. The agent's shell inherits the pod's identity, so the IAM bindings
  on the service account are the real permission system.
- **Accounts.** An agent with a cloud identity of its own runs as
  `agent-NAME`, the account the cloud side trusts; with `account: OTHER`
  it runs as `agent-OTHER`, sharing that trust and the account's sandbox
  rights, while the dispatcher, proxy and meter still know it by its pod
  (ADR 0118). The chart makes each account once and fails the render
  where sharers name different identities. The Job policy admits an
  account that `account:` names only to a Job of an entry that takes it:
  by its `agent` label, or a template's Job with none by its `app` label.
- **Worker language.** The Agent SDK ships for TypeScript and Python only.
  Either the worker entrypoint is a thin TS or Python program, or Go drives the
  `claude` CLI headless. Open.
- **Built-in memory.** Turned off in workers (`autoMemoryEnabled: false`,
  `settingSources: []`) so there is one memory.
- **Sizing.** The docs suggest starting at 1 CPU, 1 GiB RAM, 5 GiB disk.

### Long-running tasks (proposed)

Tasks will sometimes wait hours on CI or a person. Start without transcript
resume: before stopping, the agent writes a handoff note to the ledger; each
wake is a fresh session given the note, the task's branch and the new event.
Add the SDK's `SessionStore` resume later for short waits. A cold resume
re-reads the whole transcript at full price, because the prompt cache has
expired by then.

### Sessions apart from pods: tasks and their records (ADR 0099, proposed)

Being built behind a switch: an agent whose entry says `lifecycle:
sessions` (the chart gives the dispatcher `DISPATCHER_LIFECYCLE_AGENTS`)
takes its work as tasks, and nothing changes for any other. The dispatcher
keeps a record of each task and of each of its sessions
(`internal/dispatch/lifecycle/records`, tables of migration 5), the source
of truth for three facts kept apart: the task's state (open, waiting,
escalated, done, failed, cancelled), the session's activity (a turn, idle,
no harness) and its storage tier (pod, held, hot, cold, archive, forgotten for one whose archive passed its age, and passed for a session whose volume went to the session that took its task over). Every
change is written with its `lifecycle.*` event in one transaction, a prefix
only the dispatcher writes; the runner and the tiers change a session
through one call that does both.

A task has a title, a brief, a done-criterion from the start, its creator
by the token and on whose behalf, its agent, model, effort, budget (weighted
tokens) and deadline, its sessions in order, its result and the acts of
others on it. Top-level tasks are made by the owner, his machine, or an
agent whose entry says `addsItems: N` (N a day, on the owner's behalf); a
session of a task makes children of its own task; an agent's tasks,
children or by its grant, are for itself or an agent whose `writtenBy`
names it (ADR 0115, proposed; the owner and his machine
for any); at most three levels
in all, its budget reserved out of what the parent has left (what it
asks, or half; refused when nothing is left; what it did not spend goes
back when it finishes, so a budget holds the whole tree) and its
deadline no later than the parent's, at most ten children a task
and five sessions with a pod an agent (`sessions.maxChildren`, `maxLive`;
an agent's entry may set its own `maxLive`, sized from what its pods take
on the node: [docs/capacity.md](docs/capacity.md) gives each limit from
measured numbers;
an owner's conversation, which never finishes, counts only its children
not yet ended, a handed one that runs too, ADR 0119;
past the second a task or a wake waits for room, never refused, and its
session is told how long it waited, as for a wait for a place among the
sessions' pods; the waits are served in one order an agent, by when each
began (a task's first session from the task's making, the session that
takes a task over from when it was held for room once it could go on, a
wake from its first refusal; a task held for its storage's step waits
for the step and takes no place), wakes of existing sessions and new
tasks alike: a start or wake
takes a place only where the sessions with a pod and the waits before it
leave one, so a task made, or a wake tried again, as a place frees waits
behind those that waited first, and tasks waiting before it are then
started at once rather than at the minute; a held wake, tried each
second, writes only its first refusal and a try each half minute (one
that finds room while its start still waits, too, and keeps its place), and
one not tried for two minutes (its start gone, or waiting for a place in
the pool), or held for disk, keeps no place from later waits, waiting
from its next try; a hand-over's next
session keeps its task's place, and a compaction, a wrap-up turn, a
person's wake and an owner's conversation are not held (ADR
0145); past the first a child is refused with how to go on, and
the owner or the parent's session raises one task's), one child on the
strongest model a task to decide what its session could not after
gathering data (`sessions.hardChildren`, `--decide`; it decides or
escalates to the owner, who is told), more within `hardChildren` on the
agent's entry or by the owner; a task
made of a message, and any task made by anyone but the owner that names
no budget and has no parent's to draw on (an agent's top-level task, his
machine's, a child under a task with no budget), has a default budget
(`sessions.messageBudget`; `lifecycle.task.created` says
`budget_default`); only the owner's may have none. An agent's
top-level task, item or message's task is within `addsBudget` on its
entry, where it says one, and one naming none is given that ceiling
(ADR 0117 and ADR 0120, proposed). A message to a lifecycle agent by
name is a task as follows: the owner's and his machine's as they were;
another agent's is made by that agent (`agent/SENDER`, its session the
creator's) on the owner's behalf, counted in its `addsItems` with `task
create`'s, refused when it is sent where the sender has no grant or has
used it, and again when it is routed, its sender then told where that
costs no run (a running or interactive session); a message sent again
after a usage limit is new work, counted again; a session
of the same agent writing to it by name is refused (a child is the way
to more work, its own session the way to a reminder), a timed message
too when it is asked for; a brief the improvement loop vouches for is
made under no grant; an answer to the agent by name is a message to it
like any other. The task of a queue item an
agent added is the owner's, and records the agent and its session
(`added_by`), its first turn saying it was given by that agent on the
owner's behalf. A top-level task tells the session that made it, and
the one that added its item, when it ends, by a message that never
waits: to a session not running it is recorded as not told, and
nothing opens, wakes or attends a session for it; a task made of a
message tells its sender by its answer only. A standing agent's pod
names its session to make a task. A
lifecycle agent's pod acts, in messages and on tasks, only as the session
it was made for. A task does not finish while a
child is not settled (collected, cancelled, or handed to the owner); a
finished child tells its parent's session, which wakes it, and a reconciler
each minute cancels, after ten minutes, the children of a task that
finished without settling them. The meter's records say, by session, its
last request, prompt size and usage, which the records take in each minute.
The session is the one the caller's pod was made for, by its labels, not
the id a request names: a child harness in the pod is charged to the
session, and no other pod's request is (ADR 0113,
proposed).
`dispatcher task create|list|show|cancel|settle|finish|progress|state|handover|move|extend|ask` is
the client; `carman queue` shows the tasks as trees, what needs the owner
(escalated, failed, stalled) first, then his list. A task the dispatcher
makes of a message has the message's id, so it is made once however often
the message is routed; the router starts once the runner is wired, and an
error that is not final has the router pass that message by and route it
again, about five minutes, then give it up on record.
A task finished or cancelled by anyone but its own session has its
sessions' pods ended (the pods deleted, their Jobs left to end and be
recorded); a session that finishes its own
task ends its pod when that turn is over.

Who decides what is the installation's rule, not the platform's (ADR
0122, proposed): the owner decides what is done and
what access each agent has; an agent decides how, including production
operations and merges by the repository's rules, for work that traces
to his own words, and a task that does not is drafts, reviews and pull
requests only. What is reserved to him (access, what cannot be undone,
speaking as him, money, new standing work, the policy, restarting a pod
he works in) is written in the installation's definition, as skills (for
every agent unless its values say otherwise), not in the repository. The platform enforces only the
access it gives (`writtenBy`, `addsItems`, grants, caps).

### A session's pods (ADR 0099, proposed)

For an agent whose entry says `lifecycle: sessions`, each task's session has
a volume of its own (a PVC `session-ID`, made by the dispatcher at the
session's start) and a pod only while it works
(`internal/dispatch/lifecycle/runner`). Each pod is a Job the starter makes
from the agent's own suspended CronJob, as ADR 0040 makes one: the image,
credentials and mounts are the template's, current at each wake; the runner
puts the session's volume at `/session` and, for an agent whose tools
are all, the shared caches at `/var/cache/agent`, gives the session's
current model and effort (ADR 0183), and makes the
supervisor (`dispatcher supervise`,
`internal/dispatch/lifecycle/supervisor`) the pod's first
process. The supervisor runs the harness a turn at a time (`--session-id`
first, `--resume` after), reports each step at `/v1/lifecycle/report` as
`lifecycle.session.*` events (`pod`, `launch`, `turn`, `idle`, `held`, `hot`,
`command.registered`, `command.exited`, `gate.refused`, `gate.ended`, `gate.left`,
`failed`), and between turns listens for the session: every wake is a
message to it (a timer's, a child's end from the dispatcher, a registered
command's exit from the supervisor), given together when they come within
seconds. With nothing for the session for the grace (90 s) the pod ends and
the session is hot; a message for it then starts a pod again on the same
volume. One wake of a session at a time: a message looks for a wake of it
open and submits its own under the session's lock in the database (a
Postgres advisory lock, `Store.Exclusive`), so that messages routed at once,
by any goroutine or dispatcher, make one wake and the rest wait on it; a
wake's pod that finds the volume held by a pod that took the session since
the wake was asked ends at once and well, the dispatcher's note on record
(`lifecycle.session.wake.taken`; ADR 0146, proposed).
`dispatcher run --detach --timeout T -- CMD` registers a command with
the supervisor, which logs it on the volume and holds the pod (`held`)
while it runs. The `Stop` hook asks the supervisor what else runs
(background shells, async subagents, processes not registered) and blocks
the stop once with the reason, then ends them, on record. A pod that went
without saying so is found by a reconciler each minute and its session set
hot (a turn it was in, failed); the commands it had registered that ran are
put on record as ended, and the session is told by a message, which wakes
it, which commands ended (each with when it started) and that any other
background work there is gone, its timed messages, watches and child tasks
kept (ADR 0136, proposed). The reconciler takes why the pod went from its
Job's end: killed for memory at its limit, evicted with the kubelet's words,
or past its deadline, with the heavy commands it held build slots for, and
a kill for memory numbered among its task's; it puts that on the session's
record, and the session's wake (the note, or Revive's) says it, what is
kept, and not to run the command again as it was but narrow it, bound it or
leave it to CI, or escalate; the third kill for memory in a task escalates
the task with the facts instead of a wake (ADR 0140, proposed); a Job's
end that names no pod (its deadline deleted
them) is the session's pod's by the Job's name. A pod its Job's deadline
ended is put on the session's record once its record has taken the end
(`lifecycle.session.pod.deadline`: whether a turn was cut, the registered
commands that ran, what wakes the session now), and the owner is told only
where a turn was cut and nothing takes it up (its task not open, so Revive
does not wake it); the Job's notice is withheld (ADR
0146, proposed). A message that waited for the pod's
wake, which ended without giving it, is lost as the wake's own is, and the
session woken again with it; a turn cut by its pod's end (a drain, the
Job's deadline) while the session goes on is reported failed by the
supervisor. The reconciler also ends the pod an ended session still has,
ten minutes after it ended (three after a hand-over, so that the next
session gets the volume); a task finished or cancelled from outside has
every session's pod ended at once, and a pod's start that can never come
(an ended or unknown session, an agent no longer run so) is refused for
good. Before it deletes a session's pod, the dispatcher records that it
ends the pod's Job, and why (`job.ending`, the session's end for its
cause), and deletes no pod whose Job it could not so mark, and
withdraws the mark when the delete fails; the Job's failure that follows
is recorded as ended by the dispatcher (below). The runner keeps open tasks going each
minute: it begins one left with no session, starts again a first pod that
never came, and wakes with a message a session whose last turn failed, three
times at 2, 8 and 32 minutes, then escalates the task to the owner, and
sends no further try, nor escalates, while the woken session is in a turn
or a wake of it is on its way, for up to an hour with nothing heard of it,
then escalates (ADR 0140); a
session whose wake's pod ended before its turn, the message never handed
over, or with a message whose routing was given up, is woken again the
same way. A session whose turn ended well with its
task still open, no child unfinished and nothing happening for 30 minutes
is asked once to finish it or say what it waits on, and 30 minutes later
the owner is told (not of a task a queue item runs, which the queue's own
rule reports), each once while the task does not change; not while a wake
of the session is open or a message it asked for at a time (`send --at`)
is not yet due, and the owner's visit counts as something happening. A
pod's reports are tried again for fifteen minutes while the dispatcher
does not answer or answers with a failure of its own; its answers and
messages, which a failure may follow once they are recorded, only while
it is not reached (or a proxy says so: 502, 503, 504). A pod that ends of
itself, or whose session the dispatcher said has ended, waits that long
for them; one being ended, ten seconds. A report whose reply says the
session has ended lets the turn that runs finish first. The dispatcher's
Deployment is replaced, not rolled (one replica, `Recreate`): a deploy is
a short outage, which the pods ride through on those tries. A task
held after its hand-over goes on when the owner sets it open and no limit
holds it; a hand-over goes on only once a step of the tiers on the last
session's storage (a copy, a delete, a restore) is done, the task waiting
for it meanwhile; a step whose Job has not ended three hours after it
began (a pod that never starts) has its Job ended and fails, to be tried
again. An archive is kept under one name across its tries, so
that a try whose result was lost finds it; its line names what it kept and
forgot within a termination message's room, cut at a whole name, the
sessions' before it on the volume first; a cut list has the dispatcher
clear every one of theirs in the store, all of which session-tier forgot. The
sessions' pods are counted in a dispatcher pool of their own
(`sessions.maxRunning`, 6), apart from `dispatcher.maxRunning`, a wake to
compact first among them. The dispatcher needs the right to make and delete PVCs, and to delete
its ended Jobs and pods, in its namespace (a new right, granted with the
deploy), and admission policies refuse its account every such delete,
and every volume it makes, but the runner's own (labelled `lifecycle`),
and every Job it makes with an account, claim, node directory (an
agent's shared folder's among them) or secret that no CronJob template
names (`sessions.deletePolicy`; the Job policy
without the lifecycle: `dispatcher.jobPolicy`, off until tried on a cluster).
The account an entry's `account:` names, and an entry's own node
directories, are admitted only to that agent's Jobs: a session's Job by
its pod's `agent` label, and a template's Job by that label or by its
`app` label. An attended agent's are never admitted to a template's Job.

### A scheduled routine as a session (ADR 0103, proposed)

A schedule for an agent under the lifecycle (`dispatched: true`,
`routines`) or for the dreamer with `dreamer.lifecycle: sessions` stays a
tick of the dispatcher's (missed, held, `after`, admission and notices
unchanged), and its payload names the agent, its routines and a budget
(`taskBudget`, else `sessions.messageBudget`). Its start
(`runner.StartRoutines`) makes, for each routine in turn, a task the
owner made, `tr-TICK-ROUTINE`, its brief the routine, and the tick's
attempt waits on that task's end, holding no place. The run's time (the
tick's timeout) runs from its first routine's session's start, not from
the tick (ADR 0159, proposed): that task is made with
`RunFor` and no deadline, which the records set as the dispatcher starts
its session's pod (`lifecycle.task.began`), after whatever of the
platform's held it (the disk, the pool, the admission rule, room); each
routine after it has what is left of that time from its own start. Not
begun, the tick waits until its `start_by` or the schedule's next run,
whichever is first; never begun by then, the routine did not run: its
task cancelled with `lifecycle.routine.not-run` in one transaction, told
to the owner once with the hold and since when, not as a failure. Begun, the tick waits until its deadline (which, passed, fails
the routine's task). The task's session's first turn
is the routine, run by `run-routine` in the session's work directory as
any scheduled run of it (the agent's image, limits and model ladder);
`cmem routine` runs the ladder in the session's conversation and records
`run.usage` with the session's id. Its report is the task's result: what
the routine stated with `cmem routine-result` (beside the report, kept
while its conversation goes on), else its run's last words (ADR
0114, proposed), and
the pod finishes the task (`finish` on the idle report), done or failed;
a failed routine's task is a notice, and from its second failed run in a
row the notice says how many, since which, and which run last finished,
and is of high importance. A restart of the memory service or
the dispatcher as the routine ends (a deploy) does not fail it: `cmem
routine` asks memory what was refused after each attempt, and gives the
dispatcher its `run.usage` and `routine.report` (events with their own
ids, kept once), again while the service does not answer or fails of its
own (5xx), 5 s doubling to a minute, as a session's pod does for its
reports (ADR 0099), until fifteen minutes after the first call of the run
that found one away, which bounds the whole run's wait; a refusal, or
what would fail the same way again, is not asked again, and a service
away longer is still the run's failure. The harness's own calls are not
covered, and a message's run recording its use asks once. Once begun, it
lands at its budget or deadline as any task (ADR 0102: warned, a wrap-up
turn, a hand-over, held for the owner); the tick waits the wrap-up's
length longer and leaves a held task to the owner, and a session that
takes the task over runs the routine given the hand-over. Later messages
to the session are follow-ups (ADR 0101).

### Going into a session of a task (ADR 0104, proposed)

`dispatcher peers` gives each session of a task its task, state, tier and
whether a terminal is at it (the title to the owner and his machine), and
`carman go --list` and `carman top` say it in words ("suspended (hot),
task ID done: TITLE"); a session that handed its task over is not listed.
Going to one (`carman go`) asks `POST /v1/lifecycle/attach`, the owner or
his machine, every 2 s until the session is in a pod (`runner.Attach`): a
session that handed over leads to the one that has the task, a finished
task's session is a follow-up by whoever goes in (ADR 0101), one with a
pod is gone to there, and any other is woken by an attach wake
(`lifecycle-attach/SESSION/UNIX`, `TASK_LIFECYCLE=attach`, first in the
pool and not held for `sessions.maxLive`), restored from the store first
where it is cold or archived (a forgotten one on a new volume, its
conversation starting again at his terminal), carman saying what it waits
for, the copy's size and for how long; one in a pod only to compact waits
for that pod to go. His opening word lasts as long as the pod. Once the pod is there, the dispatcher records the
opening as the asker's (ADR 0091, `InPod` the pod's name), so that a
dreamer's session the owner went into passes ADR 0097's check. carman then
runs `agent-view ID ID` in the pod, which runs `dispatcher attach ID`
first: the supervisor, between turns, opens the harness interactively in
the pod's tmux (window `main:ID`, `--resume` on the session's conversation,
its model, effort and limits, `DISPATCHER_SESSION_KIND=interactive`),
records `lifecycle.session.attached`, and from then takes no messages
itself: they reach the harness through its hooks, between tool calls or
waking it idle. The grace does not run while it is open. When no client
has been at its window for 15 s and no turn runs (or the harness exits), it
closes the harness, records `lifecycle.session.left`, and the grace counts
from then; a pod woken for a person nobody reaches waits five minutes.
`scripts/check-session-attach.sh CONTEXT` tries it in a sandbox trial with
the stand-in.

### A session's storage tiers (ADR 0099, proposed)

For an agent whose entry says `lifecycle: sessions`, a session outlives its
pods: its volume holds the conversation and the working directory, and a pod
runs it only while it works. Once the pod has gone, the dispatcher's tiers
reconciler (`internal/dispatch/lifecycle/tiers`) moves its storage, every 30
seconds, from the records alone:

- **Compaction before the lapse.** A hot session (a volume, no pod) whose
  task is open and whose last prompt was 200k tokens or more is woken, 50
  minutes after its last request, only to compact (the runner's wake of kind
  `compact`: a headless `claude -p --resume ID /compact`, which compacted a
  354k-token session in 11 s reading its whole cache), so that its next wake does not read a large
  prompt at full price after the cache has lapsed. At most once between two
  wakes for work; within the window a refused or lost wake is asked again by
  the same name, and a pod that brought no request is followed by another,
  three in all; a compaction that brings no request before the lapse is
  recorded as failed. Such a pod's hooks take nothing that waits for the
  session (`TASK_LIFECYCLE=compact`): its one turn would not read it, and
  a message that comes meanwhile stays for the wake after it.
- **Cold.** Once its account binding has lapsed (65 minutes after its last
  request) and its task is finished (or the session has ended, its task
  gone on in another), or nothing woke it for 24 hours, its
  volume is copied to the installation's restic repository (the backup's
  `backup.repository` and `backup.secret`), read back whole and compared
  with the volume, recorded (`Session.Cold`: repository, snapshot, bytes) and
  deleted. Without a backup store nothing goes cold. The read-back is a
  `restic restore` into the Job's scratch directory (the root disk, its
  size limit twice the volume's size; a read-back that would pass it, or
  leave less than `sessions.tierScratchReserve` free on the disk, is not
  started, and the copy is tried again later), every file's SHA-256 compared
  with the volume's, the restored tree then removed: restore fetches a
  pack's blobs together, where `restic dump` fetched each in a request of
  its own (hours for a volume of tens of thousands of files). A copy kept
  and not read back is kept under its name across its tries
  (`Tiering.Copy`): the next try reads it back only. Two snapshots under
  one name (a try ended while its backup went on, and the next made
  another) are taken as the newest, the others forgotten. A copy that
  does not hold what the volume holds is forgotten, for the next try to
  make anew; a wake lets the name go. A cold copy leaves out what the
  directories `sessions.coldExclude` names hold (`node_modules`,
  `.pnpm-store`: installed dependencies), keeping each empty and tagging
  the snapshot `excluded=NAME:NAME`, and the comparison skips the same
  (ADR 0139). Restored, those directories are removed,
  `cold-copy-left-out.txt` at the volume's root names them (in an
  archive made of the copy too), and the next turn the session runs is
  told to run its install again, once. A volume with nothing a cold copy
  keeps (empty, or holding at its root only directories
  `sessions.coldExclude` names and an empty `lost+found`) is not copied, restic keeping no empty
  snapshot: the copy says `"empty":true` with no snapshot, the record
  keeps the session cold with an empty copy (`Copy.Empty`), and the volume
  goes as after a copy that read back. With `SESSION_FIRST_COPY=1` (the
  record names no copy of the session in the store, nor of a session it
  holds the volume of) it runs no restic; otherwise it forgets the cold
  copies the empty one replaces. An empty copy is not archived, and a wake
  gives the session a new, empty volume with no Job (ADR
  0163, proposed).
- **Wake of a cold session.** The runner asks the tiers for the volume
  before every wake (`Ensure`): a cold or archived session is restored to a
  new volume first (a Job: restic checks every blob it fetches and every
  file restored again, and what was restored is compared with what restic
  lists of the copy), then woken; its binding
  has lapsed, so the meter places it on the preferred account as any new
  session. A session woken while its copy is being made keeps its volume and
  the copy is abandoned; one woken after its copy and before its volume was
  deleted is woken on that volume.
- **Archive.** 14 days after its task finished, a cold copy is reduced to
  the transcripts (the volume's `projects`), the record (`record.json`) and,
  all that is not pushed: for each repository or worktree with commits on
  no remote (a detached HEAD's too), changes, untracked files or a stash, a
  git bundle of all its refs, a patch and a tar of its untracked files
  (`kept.tsv` says why), and every file in no repository. The check for
  unpushed commits includes notes and other local refs. The archive keeps
  the checkout and its sanitized git directory whole when HEAD has no
  commit but other refs or unstaged changes exist, or a file has both
  staged and unstaged changes. It does the same for a submodule with files
  or its own git directory, a repository among tracked files, a linked
  worktree inside another checkout, worktrees sharing a reftable,
  worktree-specific refs, and staged changes or detached
  commits in worktrees outside the volume, or that no longer name the
  repository since it moved. And for what git says nothing of or a bundle
  does not carry: a file git was told not to look at, a stash older than
  the latest, a shallow history, and anything in the git directory not
  known to be covered (a rebase under way with the edits it put aside, a
  tool's own files). An annotated tag counts as work unless it is older
  than the clone or the last fetch brought it, as git does not record
  where a tag is from.
  A clone that borrows git objects from the session's shared work tree
  may hold none of its history locally. Its tracking refs may name work
  only the lender holds. Before inspecting any checkout, the reduce runs
  `git repack -a` in each such repository in scratch to include the refs,
  reflogs and indexes and preserve a partial lender's promisor packs.
  It gives `git pack-objects` the extra heads of a fetch, merge or
  unfinished sequence and each worktree's private refs. It discards the
  commit-graph cache (its base can also be borrowed), removes the
  alternates file and checks connectivity, including the extra heads,
  without the lender. This
  reaches even a bare repository or submodule that will travel inside
  another checkout. It keeps the borrower whole, with the usual exclusions,
  so the index, reflogs and local refs come back together. A mark in
  `objects/info/archive-borrowed` keeps the same rule after a wake.
  If a lender cannot be read or cannot supply the objects, the
  reduce names the repository and lender and the cold copy stays.
  For a partial clone the promisor's tracking refs supply the
  bundle's prerequisites.
  The archive records the filters and the local refs, even when there
  are only edits and no bundle. On wake the session fetches from the
  promisor with the saved filter before importing the local objects and
  setting the refs. A ref that reaches objects the clone never fetched
  (a release tag on no branch, which a plain clone brings; a pull
  request's head; a branch since deleted or rewritten upstream) makes git
  refuse the bundle: the archive then bundles every object that is there
  and marks the bundle as git marks a filtered one, so that the absent
  ones, which the copy did not have either, are fetched from the promisor
  when asked for, if it still serves them. If the checkout or its patch
  needs an absent object, or such a clone's history is shallow, the archive keeps the checkout and its
  sanitized git directory instead, and `kept.tsv` and the archived event
  say which step refused and git's reason, with no path outside the copy
  and no credential.
  Files a repository ignores (build output, caches, `.env`) are not kept;
  `ignored.tsv` lists them with their sizes. Directories with no write
  permission (a Go module cache's, a checkout made read-only) are archived,
  removed from the scratch and put back at a wake as any other; one kept by
  copying its tree keeps its mode (those a wake was moving a repository's
  files through, `.archive` among them, may stay writable if it was cut off). No removal follows a link out of the
  scratch, or changes a mode outside it. The session's other copies
  are forgotten once the archive reads back, as a cold copy forgets those
  it replaces, and with them the copies of the sessions whose volume went
  to this one at hand-overs; the nightly backup's prune removes their
  data. The reduce
  reads the session's own repositories, so the archive is three Jobs on a
  scratch volume: the fetch and the keep with the store's credentials, and
  between them the reduce from the bare template `session-reduce` (no
  credential, account identity, token or network, no label the proxy
  admits). Only the reduce can also read the shared work tree of the
  session's agent (ADR 0184). Git there runs nothing a
  repository's configuration names (its
  config is cut to what names the repository and its remotes, a remote's
  address without user, password or query, in every directory git could
  take as a git directory, whatever its `HEAD` says). It notes where each kept
  repository's HEAD was and its remotes, names the repositories it
  dropped as all pushed (`pushed.tsv`), and reduces a repository in a
  directory another ignores as one of its own. A bare repository there is
  kept whole if it has a commit or a tag that it does not say is a
  remote's (by its tracking refs or its last fetch), as is any in no
  repository; a `.git` that is or names a bare repository, with worktrees
  beside it, is no checkout, and its worktrees are reduced each by itself.
  An inner repository's
  excludes never hide a file the outer repository tracks or lists as
  untracked, nor the outer's one of the inner's. A repository at the
  volume's own directory is kept whole, its conversations and a Codex home
  as in any archive. The lists of an earlier archive that a wake left on
  the volume (`kept.tsv` too) go to `.archive` as `NAME.1` and so on.
  What an earlier archive kept a repository as (its bundle, patch,
  untracked files and what goes with them) and a wake did not put back may
  be all that is left of its commits: the next archive keeps it wherever
  it lies, in the repository's place or in `.archive`, ignored or not. Where
  its place is not in the archive, or has a new repository's files, it goes
  to a directory of its own under `.archive/not-put-back.N`, once.
  `kept.tsv` names each such directory with no repository in its place, and
  the wake tells the session. If `.archive` is not a directory, or such a file cannot be read,
  the archive is refused, says so, and the cold copy stays. A cold
  copy leaves out no directories of a name (`sessions.coldExclude`) that
  one of these files lies under. As for those in
  `pushed.tsv`, a partial clone depends on the remote continuing to
  serve its history. Reduce checks that every bundle prerequisite is
  reachable from the promisor's tracking refs. If the remote later
  loses that history, the session still starts, told why the checkout
  could not be restored and where its archive files are in
  `/session/.archive`. A repository is put back into the directories that
  hold others the archive kept, in whatever order, deleting nothing there:
  where a file that is not the same is in its way it is not put back, and
  the session is told. Its files of an earlier archive of the session,
  found in `/session/.archive`, are kept there as `NAME.1` and so on, and
  not read. A volume restored from an archive is marked
  (`.archive.unfinished`) until its session's pod has gone through all the
  archive kept. A pod cut off before that leaves the rest to the next wake,
  whatever tier the volume is on by then, and a marked volume is not
  reduced to another archive: the step fails, says so, and the cold copy
  stays. An archive is
  forgotten from the store `sessions.archiveDays` (180; 0 for ever) after
  it was made (`session-tier forget`, only that session's archive
  snapshot), the record kept, the tier `forgotten`; a wake while it runs
  waits for it.
- **Resuming** (ADR 0100, proposed) **and follow-ups** (ADR
  0101, proposed). A message for a session whose task finished
  is a follow-up: the task's latest session (a message to an earlier one
  goes on to it) is resumed from whatever tier its storage is on, answers,
  and suspends as after any turn; the task stays finished, its result as
  it was. Not by the dispatcher's own messages, a session of the same
  task, or an answer but the owner's, which waits with the session for
  its next resumption. While it is on, `Session.FollowUp` says who asked
  and what it may spend: `sessions.followUpBudget` (5M weighted tokens)
  from its start, past which the dispatcher ends it and stops the pod. It
  is charged to whoever asked: a session of an open task as that task's
  work (its tree's budget, within what that has left, and held by its
  limits); anyone else to the finished task's record only, so that no
  open tree spends for a question it did not ask. It
  ends when the pod goes (or then), and is appended to `Task.FollowUps`
  with what it used and how it ended (`answered`, `cut`, `failed`; a
  failed turn is not woken again). The tiers' clocks start again from it:
  cold at the binding's lapse, archived 14 days after it ended. Nothing
  reopens a task; new work is a new task that follows it (`task create
  --follows ID`). A session restored from its archive has its pod put its
  repositories back from their bundles before its first turn (the archive
  holds the work of the sessions whose volume it took over too, whose
  copies went with it); a forgotten one is woken on a new volume as a new
  conversation under its id. Its first turn is told that the task stays
  finished, who asked, what it may spend, where its storage came back
  from, what the archive dropped, and where the task's history is.
- **History on the volume** (ADR 0101). Each session's last
  turn's stream is its own (`/session/turns/SESSION.jsonl`) and each of
  the task's hand-overs a file (`/session/handovers/N-FROM.md`, written
  by each pod at its start when missing); with the transcripts under
  `projects/` they go cold and are archived with the volume. A session
  that took its task over, and a follow-up, is told at its first turn the
  path of every earlier session's conversation, last turn and hand-over,
  and how to search them (grep over the JSON lines; `dispatcher task
  show`).
- **Leftovers.** Every ten minutes, volumes and volume Jobs labelled as a
  session's that no record names and that are over an hour old are
  deleted (`swept`). Every delete reads the object first and refuses one
  not labelled as the runner's (`delete.refused`), naming the uid it read.

Each step is a `lifecycle.session.KIND` event written with the record's
change in one transaction (`compact.due`, `compacted`, `compact.failed`,
`cold.copying`, `cold`, `cold.failed`, `cold.abandoned`, `cold.forgotten`,
`volume.deleted`, `restoring`, `restored`, `restore.failed`, `archiving`,
`archived`, `archive.failed`, `archive.forgetting`, `archive.forgotten`,
`archive.forget-failed`, `fresh`, `waiting`, `waiting.ended`, `given-up`, and with no change `delete.refused`,
`swept`), and the step in flight is kept on the record
(`Session.Tiering`), so a restart carries it on. The copies, restores and
archives are Jobs from the suspended CronJob `session-tier` (the backup's
account, secret and way out), running `session-tier copy|restore|archive`
(an archive after `archive-fetch` and, from `session-reduce`,
`archive-reduce`), waiting for a lock
the nightly backup holds, which is idempotent by the copy's name: a Job made again after its result
was lost finds what an earlier try kept. With no store (no
`DISPATCHER_SESSION_REPOSITORY`, as when copies are paused), no copy,
archive or forget is due, and one in flight whose Job is not there
(deleted by hand) is not made again but given up (`given-up`): the session
keeps what it had (hot on its volume, its cold copy, its archive), nothing
forgotten, and a wake that waited for it fails saying so (`ErrNoStore`).
A Job that is there is read to its end as with a store. Each first removes the locks
restic takes as stale (`restic unlock`, never `--remove-all`: a killed
restic's, not refreshed for 30 minutes, or sooner when its process on the
same host is gone) and says so. It is told its Job's deadline (`SESSION_TIER_SECONDS`), counted
from when the dispatcher made the Job (`JOB_STARTED_AT`), not from when its
pod started: every
restic command is ended at nine tenths of it and waits for a lock no longer,
so a step stuck on the store or kept from a lock fails before the deadline
rather than be deleted at it with its log; a read-back (`restic dump`) that
receives nothing for ten minutes, past the time it may wait for a lock, is
ended and read again once by a new restic. A copy counts as read back only
when restic ended well and its tar ends as a tar does: a dump ended between
two files reads well to there, and the archive forgets the other copies on
it. A step that fails says why in its last line, its pod's termination
message: what failed, then the last of what restic said, with every
credential's value in its environment, an address's password and query and
a parameter named for a token taken out before the line is cut. The
dispatcher keeps the last lines of a failed Job's message (the end of its
log where the script said nothing), scrubbed so too, as one line of at
most 1600 bytes, on the failure's event and on the record
(`Tiering.LastError`). A failed step is tried again after
15 minutes, doubling to six hours; a step not ended three hours after it
began is failed, its Job ended. The times and sizes are the chart's
`sessions:` block.

Steps on the store take turns. Only `sessions.tierJobs` (1) copies,
restores, archives (its three Jobs one after another) and forgets run at
once, counted from the records, so that the store, often reached through
a forwarder that drops new connections under many at once, is not opened
by a restic per session when many sessions go cold together. A step due
past that waits its turn: said once (`waiting`, with what it waits for
and why), its place kept on the record (`Tiering.Wait`, `Tiering.Waiting`)
so that a restart keeps the queue, and no try counted or failure
recorded. A restore goes first, as a wake waits for it: `Ensure` starts it
in its turn, or records it waiting and says so at once (`ErrTurn`: the
dispatcher starts one task at a time, and is not held while a restore
waits), and Run starts it in its turn; then the steps not tried yet before
those that failed, and of each the one that has waited longest. Under the
disk's hold, copies go next after restores (ADR 0141). A copy's wait ends with a wake (due again, it waits from then); a
waiting restore that cannot have a volume lets go of its place
(`restore.failed`), and so does one whose session ended meanwhile
(`waiting.ended`: no wake waits for it); the next wake asks again. Each
restic of `session-tier` and of the nightly backup opens at most
`backup.connections` (2) connections to the store (`-o
SCHEME.connections`, for a store restic reaches over the network), which
it keeps alive between requests as restic always does, and a request
that makes no progress for `BACKUP_STUCK_REQUEST` (30s) is ended and
tried again on a new connection by restic itself
(`--stuck-request-timeout`; restic's default is five minutes). A
read-back that sends nothing for `SESSION_TIER_STALL` is ended and read
again by a new restic, before its first byte too unless another restic
holds the exclusive lock it waits for: a stuck step gives up its place
within minutes. The nightly backup is not counted among the steps: it
runs beside a session's step, with its own connections, and waits for its
lock as they wait for its; it first removes the stale locks as they do
(`restic unlock`), and names each it removed in its log.

### A work tree a lifecycle agent's sessions share (ADR 0142, proposed)

`sharedWork: SIZE` on a `lifecycle: sessions` entry makes one claim of
the agent's own, `shared-work-NAME` (`sessions.volume`'s class,
`ReadWriteOnce`, kept by Helm when the release or the word goes), which
every pod of its sessions mounts at `/home/agent/work`, with
`AGENT_SHARED_WORK` naming it and `npm_config_store_dir` putting pnpm's
store there. The Job policy admits the claim to a session's Job only
where the Job's pod label names that agent; these rules are rendered only
where an entry names `sharedWork`. That agent's archive reduce can read
the claim under the same restriction by `archive-agent` (ADR 0184).
In the tree (`internal/sharedtree`):
`mirrors/NAME.git`, one bare clone of each repository with its remote's
branches under `refs/remotes/origin` and no `refs/heads` but the tasks';
`tasks/TASK/NAME`, a git worktree per task on the branch `task/TASK`,
which every session of the task (a wake, a hand-over's next session)
finds by the task's id; `.pnpm-store`, which the worktrees'
`node_modules` hard-link into, on the same file system; and
`swept/TASK`. `dispatcher tree add --task ID URL [--sparse DIRS]` makes
or finds a task's worktree, the mirror cloned or fetched under a lock
file beside it (one pod at a time per mirror). Each session pod's
supervisor sweeps a minute after its start and every hour (`dispatcher
tree sweep`, one sweep at a time of all the pods): a task finished at
least an hour ago (`AGENT_SHARED_WORK_AFTER`) with no session in a pod
or held, read under the task's lock (which `tree add` holds too), has
its worktrees removed one at a time, each after `refs/swept/TASK/NAME`
holds its HEAD and `swept/TASK` keeps a bundle of that ref's commits the
default branch has not, a patch of the uncommitted changes and a tar of the
untracked files (not the ignored: dependencies, build output, `.env`),
recorded in `swept.json` before the removal; an earlier keeping not put
back is never written over, and a worktree with a submodule checked out
is not swept (the worktrees stay, said). `dispatcher tree
add` for a swept task puts it all back at the HEAD it had, and removes
the keeping only once all of it is back. What was kept goes after 90 days
(`AGENT_SHARED_WORK_KEEP`), with the branch and the ref, under the
task's lock. A task the
dispatcher does not know (or the pod may not read) is kept. The store is
one of ADR 0124's caches (in the home, not in a work tree), trimmed to
`agent.caches.bound` by every pod's supervisor, never a file a worktree
links to. A session's own volume then holds its transcripts and notes,
and goes cold small; its worktree stays on the claim while its task is
open. The claim is in no backup. On a cluster of several nodes the
claim's node holds the agent's sessions, unless the class gives
`ReadWriteMany`.

### A session's hand-over (ADR 0099, proposed)

A task outlives its sessions too. Each minute the dispatcher looks at each
task's live session: at its second compaction (counted from its harness's
`PostCompact` hook, from its own pod; the platform's compaction counts),
when its task's tree has used its budget, or when its deadline has passed,
or either of a task above it (the highest such task holds every open task
under it), it is sent a message from the dispatcher asking for a
hand-over, which wakes it. The session writes what is done, what is left and where things
are, and gives it with `dispatcher task handover ID --file F`: in one
transaction the session ends and the hand-over is kept on the task. After
compactions the task goes on at once in a new session (a new id, the next
of the task's sessions, the old one's assignment unless a tier was named),
which takes over the old one's volume on the record (its pod waits for the old pod, which
ends when the hand-over's turn does) and is started with the brief and the
hand-over; the old session's tier is then `passed`, its transcript left on
the volume beside the new one, to go cold and be archived with it, and the
new one's first turn names where it and the hand-over are (ADR
0101).

What happens at a budget or a deadline (ADR 0102,
proposed): at 80% of either (`sessions.warnAt`) the session is told what
is left and to plan to finish or ask (`dispatcher task ask ID --budget N
'WHY'`, to its parent's session, or the owner for a top-level task). At
the limit its request is a wrap-up turn: commit, push, and the hand-over
as its status, with what more the task needs; a wrap-up wake is not held
for room. The task then waits for whoever gives it more: escalated, the
owner told once with the status, when the task whose limit it is is
top-level; waiting for its parent's session, told the same with what it
has left to give, otherwise (`dispatcher task extend ID --budget N
--deadline T --children N`, the owner, or a parent's session for its child
from its own remainder; a top-level task an agent made on the owner's
behalf (`task create`, or its message made a task) is also given a later
budget, within that agent's `addsBudget` as making it would be, or a later
deadline, by any session of that agent but the task's own and those
under it, the refusal naming the room left, the extension recorded as
the agent's (`by_maker`) and its notice counted against the giving
session; the agent's grant does not reset the count of hand-overs, and a
task handed over as many times as the cap since it was last let go on is
the owner's to let go on; the owner's notice at the limit names that agent; children,
the owner's tasks, a queue item's and an attended agent's stay the
owner's (ADR 0137, proposed); extending an ancestor whose limit held it sets it
going too, carries a later deadline to the tasks that took the old one,
and withdraws the requests it lifted),
and then goes on the same way, or waits for room when the agent has as
many sessions with a pod as it may. A session still in a turn
`sessions.handover.cutAfter` (10 minutes) after its wrap-up turn began is
handed over by the dispatcher and its pod stopped, the turn on record as
cut, not failed, so it is not taken up again. After five hand-overs
(`sessions.handover.max`) since it was last let go on, a task waits for
the same giver, and `task extend ID` with nothing lets it go on.
A session that gives no hand-over
within the wait (30 minutes) and is not in a turn is handed over by the
dispatcher with what its records say. A message for a session that handed
its task over goes to the session that took it, quoted by the dispatcher
(`message.forwarded`), and waits while no session has taken the task yet
(a message for any of its sessions), going on when one does. While the
task is held its latest session's volume is kept, and a next session
whose predecessor's volume went cold anyway is restored from that copy.
`sessions.handover` (compactions, wait) in the chart.

Across harnesses (ADR 0148, decision 12, slice C1): a hand-over may name
the tier the next session starts on (`dispatcher task handover ID --tier T
--file F`), whose model, effort and harness it takes as they are when
named (kept on the hand-over, so that a task held at a limit goes on on
it); the task runs on that tier from then, its next session's profile made
afresh on the tier's harness, with the volume. The conversation is not
continued: the next session is told the harness the one before ran on,
and the path of its conversation's file. A session whose model does not
answer cannot write one, so its task is moved: `dispatcher task move ID
--tier T 'WHY'`, by the owner, his machine, its parent's session or the
session that made it (its own session hands over instead). The platform
ends the session, its pod stopped if one runs, and starts the next on the
tier with a hand-over it makes from its records and says it made (the
task's latest progress lines, which its record keeps, twenty at most; the
last hand-over; how its last turn failed); the brief is given beside it as
to every session. The next session's pod adds, with no model, what the
volume it took over holds: the working tree's state that no commit has
(git's status, stashes and commits no remote has, in each repository a
few levels down whose own configuration names no program git could
run, git given nothing of the pod's environment and bounded in time;
what is in no repository), and a digest of the last
texts the session before wrote and the prompt it was given last, read
from its conversation's file by the seam (`harness.LastSaid`,
`harness.LastAsked`), whichever harness wrote it (the session before it,
where that one said nothing); written once beside the hand-over
(`/session/handovers/N-FROM.made.md`); and the task's children. A move
at a limit holds the task as a hand-over there does (`held_at`); a move
of a session in no pod waits for room as a held hand-over does; a
session's moves count toward the cap of hand-overs, and the owner's
starts it again; a task with no live session is not moved, a decision
child only by the owner; an owner's conversation and a routine's task
are never moved or handed over to a tier. Either is refused before the
session ends where the tier is unknown, its harness's kind of start is
not built, the agent's pods would not run it (decision 9, asked of the
runner), or it is the strongest model's and the task is not on it
already, unless the owner names it. A task that ran on the strongest
model keeps `ran_strong` when it goes below it, and the counts of work
on that model count it still.

A tier shares new tasks and items across harnesses (ADR 0179,
proposed). Each harness has a config with model and optional effort,
and a separate relative weight. The dispatcher checks each harness's
permissions and room, then chooses the largest shortfall among those
available. Fixed starts keep the same model across weight changes.
Other choices retain qualified names such as `work-codex` for releases
and pins. The earlier pair of tiers with `split` remains readable.
A queue item's task keeps its assignment.

The split includes the strongest tier and decision children. It leaves
fixed requests (`--fixed-tier`), conversations, standing sessions,
routine ladders and inherited harnesses alone. The task records the
request, side and reason. `dispatcher tiers split-report` compares the
outcomes by initial side, with forced assignments counted separately. With no split configured nothing changes.

At each launch, including an attach or a wake in the same pod, a
session takes its assigned tier's current model and effort on the
original harness from the dispatcher (ADR 0183).
It keeps the conversation, any explicit effort and the original split
decision. A named model without a tier stays pinned. If the pair
disappears, keep the last settings and record a warning. The same
applies to a task that would acquire the strongest model without a
grant. Fixed assignments retain their original grant charge across
renames just as split assignments do. The session
list and `carman top` show the last change. Changing model may cost one read of
the conversation without cache.

The fallback by rule (ADR 0148, decision 12, slice C8): a tier may name
the tier that takes its work when its provider refuses (`tiers.NAME.else`,
another tier on the other harness; the render and the dispatcher refuse
anything else). An else is the owner's word for that tier, and the only
thing that makes the rule send work anywhere. Each minute, before Revive,
the session runner moves (`MoveByRule`: a move as above, made by
`dispatcher`, which may name the strongest's tier as the owner may, but
moves no decision child, and whose moves count toward the hand-overs' cap:
at the cap, or where a budget or deadline would hold the next session, it
is refused and the session lives)
an open task of such a tier whose live session's last turn failed and is
not in a turn again, where either every account of its provider refuses
the tier's model past that session's next wake (the wake Revive would make
for the failed turn, were no limit holding it), or its turns were cut by
the provider's not answering once and on each of Revive's tries
(`turn_cuts`, in a row: Codex's connection, stream and server codes, the
first harness's `API Error` with a 5xx or 408 or a connection's words;
not a limit, a 429, a 4xx of the task's own, nor the egress proxy's
refusal), so that it is moved where Revive would escalate it. A new task's first
session starts on the else while its tier's provider refuses
(`StartOnElse`, `lifecycle.task.fallback`; its tier is the one asked, else
its agent's); the admission rule judges a session's start and wakes on the
session's own tier. Nothing is sent where the else's provider refuses too, nor
for a routine's task or an owner's conversation; what the records refuse
(the agent's pods do not run the else's harness, the cap) is recorded once
as `fallback.held`, and the work stays where it was. Each act is on the
task's record and the owner told in a line. What refuses is read as the
queue's holds read it: for the first provider, every account the log knows,
the one held and those the bindings may place the model on, where that is
two or more (else the one held), each refusing by its
latest reading of the model, or a refusal of a window every model shares
with no answer after it, until a time to come and not answered on extra
usage; an account with no reading of it answers. For Codex, its plan's
latest reading. Back is a hand-over or a move by hand: nothing moves work
back when the refusal ends. The queue's items wait out a refusal on their
own tier (ADR 0148 lists this slice's known limits).

### The owner's conversations (ADR 0118, proposed)

An agent whose entry says `lifecycle: attended` runs as `sessions` does,
but its top-level tasks are the owner's conversations; the chart refuses
it with `interactive`, and gives the dispatcher
`DISPATCHER_ATTENDED_AGENTS`, each such agent with its node directories.
There may be several; `sessions.attended.default`
(`DISPATCHER_ATTENDED_DEFAULT`, marked `attended_default` in the peers)
is the one `carman go --new` takes without `--in` (ADR
0119).
`carman go --new NAME [--in AGENT] [--dir DIR] [--model M | --tier T]
[--scope S]` asks `POST /v1/lifecycle/open` (the owner or his machine):
a top-level task with a name (`Task.Name`), its title the name, done when
the owner closes it, with no budget and no deadline, and its first
session's record and volume, woken for him at his terminal (an attach
wake), with no turn of a brief; then `carman go` goes to it as to any
session of a task. Without `--in` it takes the one attended agent when
there is one, else the default, and with several and no default says
which there are; `carman go --list` says which is the default. A name is taken while its conversation is open and its
session has started; an opening whose session never started is replaced
(cancelled, and opened anew with what is asked now). A name shaped as a
task's id is refused. `--dir` is within one of the agent's node directories, or relative
to `/session/work`; it is the task's `Dir` and the profile's `Cwd`,
which the supervisor runs its harness in. The session's messaging name
is the task's name, so it is `AGENT/NAME` in the peers, and the peers
keep an open conversation's latest session however long ago it ran (and
do not forget it at the sessions' retention). Its harness is told how a
conversation lives at each start (the dispatcher's answer to the
`SessionStart` hook) and in a turn without him: only the owner closes
it (`carman go --close NAME`, found among the open tasks; `task finish`
from anyone else is refused; children not settled are cancelled after
the grace), and background work is a child of its task. No grant makes a
top-level task of an attended agent, nor a queue item an agent added,
and the chart counts no grant usable through one. An attended agent may
hold a grant itself (`addsItems`, `addsHardItems`, `addsBudget`), for
agents that are not attended: the platform's directing session's. A conversation's
sessions are not counted in, nor held for, `sessions.maxLive`. Begin and Revive never start a
conversation's first session; going to it again before its pod came
wakes it again.

The platform's directing session as a conversation (ADR
0119, proposed): `workFrom: AGENT` on an attended entry
mounts that interactive agent's home claim in its pods and its
children's, subpath `work` read-write at `/home/agent/work` (worktrees
record absolute paths) and `.claude/projects` read-only at
`/var/lib/agent/standing/projects`; the agent's `--dir` may name the
tree. The Job policy admits that claim to a session's Job only where the
Job's pod label names an agent whose `workFrom` names it, and each mount
of it only as those two, never as a device. The same agent's archive
reduce can mount only `work`, read-only (ADR 0184). Other
Jobs mount a standing home only as the backup's, read-only. These rules are rendered only where
an entry names `workFrom`, which needs the Job policy
(`scripts/check-dispatcher-admission.sh CONTEXT` tries them on the
cluster). Its workers are the conversation's children, which mount the
same tree (`scripts/check-attended-director.sh CONTEXT` tries it all in a
trial, and with `model` the cheapest model's builder round and merge in
auto).
Such an entry may keep Go's caches in the tree (ADR 0128,
proposed): `GOCACHE` and `GOMODCACHE` in its `env`, under
`/home/agent/work/.cache`, so that its children build warm. The tree's
root is no work tree, so ADR 0124's trim takes the build cache there, in
each of the agent's session pods, to `agent.caches.bound`; the module
cache is left whole. Only the pods that already share the tree share it.

While he is away (slice 2): a conversation is never handed over (not at
compactions, nor by its session's `task handover`), not compacted by the
platform before its cache lapses, and not nudged when quiet. Every pod of
one is in the dispatcher's pool `attended` (`sessions.attended.maxRunning`,
made only where an attended agent is), with its own grace, pod deadline
and `coldAfter`; an attach wake that finds that pool full suspends the
pod of it woken longest ago that nobody is attached to, in no turn and
running no registered command: the dispatcher asks it (`Session.Yield`,
one per attach wake, `Wake.Room`) and its supervisor ends it only if it
is still idle; or the wake says which pods hold the pool. Without that
pool a conversation's pods are in the sessions' pool. A conversation
has no budget, while he is there or away, and its children have their
budgets as ADR 0115 gives them (an away budget and a child cap were
built and removed on his word, ADR 0118 "Later"). Its account
is a later slice of the ADR.

What he sees, and the words (its slice 3). A message to an attended agent
by name is refused at the send, and a timed one when it is asked for,
from anyone but the owner and his machine (a vouched brief and an agent
with a grant among them): "write to one of them (AGENT/NAME)". The
owner's own, or his machine's, makes an ordinary task. Every headless turn of a conversation is told
that he is not there and that it speaks for him only where he asked for
that act in this conversation; a child under one, at any depth, is told
at its first turn that it does so only where its brief carries his
asking (the runner gives the pod the conversation's name). A pod's
set-up says which plugins, or marketplaces, it could not install (the
words `agent-env` writes); the supervisor reports them with the pod's
start, the session's record keeps the latest pod's (`Session.Missing`,
and the pod event's `missing`), and `dispatcher attach` says them when
he goes in. The peers list gives the owner and his machine, of a
conversation's session, when he last went to any session of it, running
or not; `carman go --list` and `carman top` say "visited TIME" or "not
visited" of a conversation he is not at, and `dispatcher peers` prints a
lifecycle session's tier and task, or the conversation it is.

The trial (its slice 5): `scripts/check-attended.sh CONTEXT` opens,
talks, leaves, wakes a conversation by a timed and a writer's message,
has it make a child as itself and one for the lead, fills the attended
pool, and restores a cold conversation, on the stand-in, with a plugin
from a marketplace served in the trial (`scripts/git-http-stand-in.py`),
and prints where each wait for a pod went; `model` has its acts in auto
judged by the classifier on the model, at his terminal and headless. A
pod's set-up says how long its plugins took. With `HARNESS=codex` its
plugin has a skill and an MCP server (`scripts/mcp-stand-in.py`) too:
Codex lists the skill to the model (the stand-in counts the skills
Codex's requests list), calls the server's tool at his line, does not
run the plugin's hook, and the record names that hook beside the plugin
that is not there (ADR 0148, slice C5).

### Whose words a task traces to (ADR 0127, proposed)

Each task records, as it is made, its request (`Task.Request`): a root
(`owner`, `owner-machine`, `place/NAME`, `message:FROM`, `timed:FROM`,
`routine:NAME`, `child-end`, `task-end`, `dispatcher`, `self`,
`timed:self`, `unknown`), the cause it is known by, the session and the
time, the last step it came through and, of a wake, what it carried. It
comes from the caller's token and from what began the current turn of
the session that made it, never from a brief, and says `owner` only
where the dispatcher itself knows he began that turn. Messaging keeps on
each session's record what began its latest turn, what came into it and
what all its turns took (`Session.Turn`, `Pending`, `Took`), amended only
by its own reading of the session's takes, before a take hands anything
(a take whose turn cannot be written hands nothing). A take at a prompt,
a tool's end or a stop while no turn runs begins one; never goes on from
the one before. At an interactive harness's prompt with nothing handed
while no turn ran it is typed, by whom the dispatcher knows is at that
terminal (his machine's token where its harness says it is at a
terminal, entrypoint `cli`: `owner-machine`, the machine's own word; at
a lifecycle session's terminal, the owner or his machine only where the
terminal opened in the pod the dispatcher gave him within two minutes,
`AttachAsked` taken into `Attachment.By`, and that terminal said with
the token that asked, through `carman go`, the key that submitted the
prompt, pressed at most 1.5 s before the take or 1 s after it (dated
back by the age it is said with), each key once,
`POST /v1/lifecycle/key`; else nobody known). The take never waits for
its key: a turn whose key is not there yet is recorded as awaiting it,
not known, and the key confirms it when it comes; a prompt taken within
2.5 s of another prompt taken at the session, whatever turns began or
ended between them, makes every typed turn begun in that span not known
("two prompts for one key") and spends the keys that fit them. A key is
an Enter on a line he typed: not one with nothing typed since the Enter
before, nor one on a line that begins with `/`, `!` or `#`. A pod's lifecycle session
may say it is interactive only while a terminal is open at it there. A
prompt the harness submits of itself (one a turn set with ScheduleWakeup
or CronCreate, a background task's notice: the hook takes it as
`harness`), a tool's end or a stop with nothing handed begins a turn
that is not known. Saying idle or ended, or starting again, ends it; a
call between turns is not known. Each message is taken with the request
it carries: the owner's is his, another's `message:FROM`; a wake that is
not his is its own cause, never the turn before: `child-end` and
`task-end` (carrying what that task and its sessions' turns took in),
`dispatcher` for any other word of the dispatcher's, `self` or
`timed:self` for a session's message to itself (a registered command's
end, a reminder), carrying what its turn had. The turn's request is the
latest cause that is not the owner's; every turn of a session of a task,
typed too, counts its task's (and what the sessions before took in), so
a child made on its parent's brief has its parent's; the owner's
conversation has no base. A task made of a message has the message's
maker request; an item of the owner's queue records the adding turn's
(`Item.Root`), made weaker by a change of its words by any but his
token, and its task carries it; a routine's is `routine:NAME`. The
first turn says `Request from:` under `Given by:`, the root token first,
`dispatcher task show` says it, and `carman go --list` and `carman top`
give a session's task its root, top's where its cut does not reach.

## 5. Pacing (proposed)

- The service draws from the same usage windows as the owner's interactive
  Claude Code. The dispatcher reserves headroom for the owner.
- Signal: the harness's stream carries rate-limit events with each window's
  utilization and reset time. Built (ADR 0043, 0052): readings of each
  model the installation's definitions name (`usage.observed`, the model
  asked for one word: the cheapest every hour, the others every six hours;
  a plan can limit one model on its own, which a call to another does not
  show, and a call refused for a limit is recorded as that model's
  reading, with the limit, its reset and the harness's words) and each
  routine run's cost and last reading (`run.usage`), as events in the
  dispatcher's log kept for the period of events that belong to no task.
  The proxy's own record of every agent's model use (`model.usage`, ADR
  0050) is the count that does not depend on what an agent says. The
  meter also reads the windows from the headers of the answers it passes
  and writes them as readings of the model called, each few minutes and at
  once when a status changes or a call is refused; the job then reads
  only a model nobody called in its period (ADR
  0064, proposed). Only those two write readings (ADR 0116,
  proposed): the meter, and the reading job's pods (the agent `usage`,
  `DISPATCHER_READING_AGENT`) by their own token; the shared agent token,
  another agent's pod and the owner's machine are refused. The reading's
  pods have no memory, and ask the harness with no hooks and no tools.
- Where the policy acts: the dispatcher's admission, asked before each start
  with what is running; a task it holds says why.
  A task may be set after a class (ADR 0062, proposed): it waits for the
  tasks of that class submitted before it to end, however they end, at
  most a time; the backup is after the dreamer. Admission judges a task
  by the ladder of the first routine its job runs.
- Policy: urgent tasks always run. Backlog tasks run only while utilization is
  under a curve that reaches full at reset. Built first as a threshold, off
  by default (ADR 0043): below a priority, a task is held while a window is
  above a utilization and has not reset; a reading too old admits. A task
  whose ladder starts with a model refused until a time to come waits for
  it, whatever its priority (ADR 0052). Then the curve (ADR 0060,
  proposed, `mode: curve`): a line from zero at a window's start to a
  target at its reset, the rate from recent readings; below the priority,
  a task waits while a window is ahead of its line, with when it expects
  to run, and a window resetting soon with room admits all; `usage.room`
  says what a window will leave unused at the present rate. Where
  sessions are bound to accounts, a task is held only when the rule
  holds it on every account a session of its first model may be placed
  on (ADR 0108): use that is not spent at a reset is lost. The
  dreamer and benchmark runs are backlog jobs.
- Per run: `maxBudgetUsd` and `maxTurns` are hard stops.
- Tiers (ADR 0106, proposed): work is assigned by its kind to
  one of four named tiers, each with a model and optional effort per harness (`tiers:` in the
  values: `check`, `scoped`, `work`, the default for all work, and
  `hard`), so that moving a kind of work to another model is one line. A
  tier's name stands wherever a model is named (an agent's model or
  ladder, the dreamer's, the queue's, `task create --tier`, `priority add
  --tier`); the chart resolves it for pods, the dispatcher for what is
  made at run time. Escalation is one tier up on a verified failure, for
  that run only; a question for the owner goes to the hard tier first (ADR
  0102). Runs (`run.usage`), tasks, sessions' profiles and items record
  the tier asked and the tier whose model and effort answered.

## 6. Memory

### The library (built)

Memory is a library of markdown notes in a git repository (ADR 0015):

```
entries/2026/11/20261118-192734-teo2.md    one thing worth knowing
episodes/2026/11/20261118-192730-a1b2.md   the raw record of a task, or the evidence for a note
flags/2026/11/20261118-193000-zz9q.md      a report that an entry is wrong
retirements/…                              an entry withdrawn by consolidation
runs/…                                     one consolidation run and its purpose
reverts/…                                  the undoing of a run
```

Each note is a YAML header and a markdown body, readable in any editor. A
generated footer of `[[links]]` to the notes it cites makes the library
browsable in Obsidian or with Markdown Oxide.

```markdown
---
id: 20261118-192734-teo2
type: entry
created: 2026-11-18T19:27:34.164125Z
scope:
    - repo:infra
kind: pitfall
created_by: agent
sources:
    - human: alex
---

Hard topology spread constraints leave pods pending because the cluster
autoscaler ignores pod topology; keep spread constraints soft.
```

How the requirements are carried:

- **Notes are written once (M2).** The service creates files and never changes
  or removes one. An entry changes by a new entry naming it in `supersedes`
  (or `absorbs`, when several are merged), or by a retirement note. What is
  current, when an entry stopped being current, its status and its flags are
  all worked out from the notes when read; none is stored.
- **Consolidation is undone by adding a note (M4).** Everything a run writes
  carries the run's ID. A revert note naming the run makes all of it stop
  counting: what the run added is no longer current, and what it replaced or
  retired is current again. Nothing is deleted, and "as of" a time while the
  run stood still returns what was current then (ADR 0018).
- **One clock (ADR 0011).** The service stamps every note; callers cannot set
  times. "As of" a past time returns what the memory held as current then.
- **Every write is one git commit.** The history is the audit trail and a
  remote is the backup.
- **Sources and status (M3).** An entry cites episodes or a named human. It is
  active when a human or a passed episode backs it, otherwise unverified.
- **No secrets (M6).** A write that looks like it holds a credential is
  refused, and the refusal is logged without the secret.
- **Hand edits.** People can add notes by hand. Changing or deleting a note by
  hand is not prevented, but `cmem check` reports it from git.

The service loads the whole library into memory when it starts and serializes
writes, so there is one service instance per library. Notes added by hand are
picked up at the next start.

### Interface (built)

The service speaks plain HTTP with JSON, and `cmem` is its command-line client
(ADR 0012). Any harness with a shell can use the memory. `cmem help` lists the
commands.

The binary is a relay (ADR 0024): it sends its command line to the service,
which runs the command and answers with what to print. What a command prints,
its flags, the session index and the hook's behaviour therefore change with a
deploy of the service; machines that use the memory do not need updating. The
binary keeps only what its own machine must do, such as working out which
repository a session is in.

| Operation | CLI | Roles |
|---|---|---|
| Find entries that apply to the session (`--everywhere`: any) | `cmem recall WORDS...` | all |
| Show an entry or episode | `cmem get ID` | all |
| Read a long entry: a page or a stretch, the parts that match, a map | `cmem get --from N [--to M] ID`, `cmem get --find WORDS ID`, `cmem get --outline ID` | all |
| Remember one thing mid-task | `cmem note --kind K (--human NAME \| --evidence E) TEXT` | laptop, worker; dreamer: the owner's word only |
| Correct or update an entry | `cmem note ... --replaces ID TEXT` | laptop, worker |
| Correct one thing in a long entry, keeping the entry | `cmem note ... --amends ID TEXT` | laptop, worker |
| Add detail to an entry, correcting nothing | `cmem note ... --adds-to ID TEXT` | laptop, worker |
| Report an entry as wrong | `cmem flag ID REASON` | laptop, worker |
| Record a finished task | `cmem record --outcome O < body` | laptop, worker |
| The list for a session's start | `cmem index` | laptop, worker |
| Entries close to a moment's text | `cmem flashback TEXT` | laptop, worker |
| Open a consolidation run | `cmem consolidate start PURPOSE` | dreamer |
| Read the current entries with sources and flags, a part at a time | `cmem consolidate entries [--from PLACE]` | all |
| List the long entries, for distilling | `cmem consolidate entries --long [--from ID]` | all |
| Mark what a run was given as dealt with | `cmem consolidate read PLACE` | dreamer |
| Add a curated entry | `cmem add --run RUN ...` | dreamer |
| Replace or merge entries, whatever backs them | `cmem supersede ID --run RUN [--absorb ID] [--from ID] ...` | dreamer |
| Withdraw an entry | `cmem retire ID --run RUN REASON` | dreamer |
| Mark a correction as an addition, on the owner's word | `cmem relabel ID --run RUN [--note NOTE] REASON` | dreamer |
| Read what runs changed | `cmem consolidate log [RUN]` | all |
| Undo a whole run | `cmem consolidate revert RUN REASON` | dreamer |
| Check the library for hand edits | `cmem check` | run on the service's machine |

Rules the service enforces:

- No route edits or deletes a record.
- A caller's role comes from its bearer token, and the origin stamped on what
  it writes comes from the role, never from the request.
- A note must say where it came from: what the agent observed, or the person
  who said it. Evidence is stored as an unverified episode and the entry cites
  it (ADR 0014). What a person said is trusted.
- Only the laptop role may cite a named human as a source, and the
  dreamer the owner, in a conversation of its own that the dispatcher
  records him as opening, running in the pod that asks: its `cmem note
  --human NAME --evidence 'his words'` carries the pod's own token for
  the dispatcher and the conversation's id, and memory asks the
  dispatcher (`GET /v1/whoami?session=ID`, with that token) who opened
  that conversation's present start. The note is the dreamer's, sourced
  from him and from an episode that quotes him and names the
  conversation; a scheduled run, or one for a message, is refused. A
  start in the pod of a Job the dispatcher started for a task is the
  dispatcher's whatever word waits, and a resume's word names the Job it
  opens in and is taken only there (ADR
  0097).
- A working agent may replace an entry only with a note that is at least as
  well backed. Its own observation cannot replace what a person said or a
  verified task showed; it flags that entry instead (ADR 0017).
- A note close to an entry memory already holds is not stored until the agent
  says whether it replaces that entry or is a separate thing (ADR 0017).
- A note that amends an entry is stored beside it, and the entry is flagged
  with a pointer to the note. A note shorter than three quarters of a long
  entry may not replace it unless it says it stands for the whole (ADR 0025).
- A note that adds to an entry is stored beside it the same way, and the
  entry is marked "added to": not corrected, not disputed. The pointer says
  which it is (`relation: amends|adds`). A run can read an amendment as an
  addition; the relabel is a note of its own, undone with the run (ADR 0044).
- Memory is for what another agent on another task would use. One job's
  instructions belong in its definition, the present state of a system in
  that system, the reason for a design in the project's decision records;
  sessions are told so at their start (ADR 0044).
- A replacement by a working agent is for whoever the old entry was for.
  `--global` widens it and `--scope` narrows it; `--here` does neither (ADRs
  0021 and 0026).
- A search made in a session looks at what applies there. When another
  repository's entry matches better than anything found, the answer names
  that repository and how to search it, and shows none of its text.
- The consolidation role can add, supersede (which includes merging),
  retire and relabel, and nothing else. Every change names a run. A run is capped at 20
  changed entries, its changes can be read back, and one revert undoes all of
  them (M4, ADR 0018).
- A write that was refused and not made again when an attempt ends is the
  next attempt's (ADR 0029). Where its run is full or the night's budget is
  spent it is left for the next run, named in the report and in `run.usage`
  (`left`), and the routine is done if its attempt ended well and stated a
  result that does not begin with `Not finished` (ADR 0175). One that
  states so has failed also where nothing was refused, with no other
  attempt (ADR 0177).
- The consolidation role cannot cite a person in a run. A rewritten or
  merged entry inherits the sources of the entries it names, copied by the
  service. Its one note is the owner's word, as above.
- Consolidation reads the library in parts, and over as many nights as
  it takes (ADR 0177). `cmem consolidate entries` prints
  about one command's output of entries and the command for the next part.
  One run is given entries for half of the room its window has
  (`CLAUDE_CODE_AUTO_COMPACT_WINDOW`, which the client sends as
  `CMEM_WINDOW`, less 50,000 tokens: the harness compacts 33,000 before
  its end, and the instructions take the rest), then told that its reading
  is done and how many are left.
  Memory keeps what each run was given, each entry as it was then
  (`.cmem/readings.json` beside the library, not in it); once its changes
  are made the run marks that as read (`cmem consolidate read PLACE`). The
  next is given first what is unread, or written or flagged since, and then
  the rest, the longest unread first; what no run marked is given again.
  Under each entry stand the up to three entries closest to it that lie
  outside the part, so a duplicate shows from either half.
- The consolidation routine settles two entries that rest on agents'
  observations and disagree only by evidence it can check itself: a line
  of the definition it quotes, or a check it can run again with what it
  was given; then it merges or retires them itself and says so. An
  entry's own account of a check is that agent's word: without evidence
  the dreamer can check, the two are merged keeping both claims, each as
  the observation it is, or left, and nothing is dropped. A verified
  entry is not outweighed by an unverified one. An entry
  that rests on the owner's word changes only on his word, a definition
  line it quotes, or a verified entry that contradicts it; a stale claim of
  where the definition holds something is corrected from the definition
  (ADR 0121, proposed). These are the routine's rules;
  memory enforces only what it did.
- In the Claude Code adapter a new note must say who it is for, `--here` or
  `--global`; there is no default (ADR 0023).
- A repository's scope tag comes from its origin remote
  (`repo:github.com/owner/name`), so it is the same in every clone and
  worktree whatever the directory is called (ADR 0022).
- Outside any repository, with no `CMEM_SCOPE`, a session has no scope
  made of its directory's name: it is shown what applies everywhere, and
  `--here` is refused with what to say instead. A task or a queue item
  about one repository names it (`--scope repo:HOST/OWNER/NAME`), and its
  sessions are given it as `CMEM_SCOPE`, over the agent's `scope:`; a
  child, or a task that follows another, takes that one's, and a job's
  kept conversation keeps it beside it for its later runs. The tag
  `no-repository` is reserved: nothing is stored under it (ADR
  0111, proposed).
- A replacement or merge keeps the scope of what it replaces. Entries of
  different scopes are not merged until the caller names the result's scope,
  and making an entry apply everywhere takes an explicit `--global`
  (ADR 0021).

Search is in-process: text is split into word stems, and entries are ranked
with BM25. An entry matches when it shares any stem with the query.

### Getting memory to the agent without being asked (built, thresholds proposed)

A memory the model must remember to query is weaker than Claude Code's
built-in memory, whose index is loaded into every session. Two mechanisms close
that gap (ADR 0016):

- **Index at session start.** `cmem index` returns the current entries for the
  session's scope, trusted and newest first, cut to a character budget. An
  entry costs at most the 240 characters a list shows of it. The service's
  ceiling is 24,000 characters (ADR 0017), but Claude Code keeps only 10,000
  characters per hook, so its hook cuts the index to fit and can deliver it
  in several parts (ADR 0020). One part holds about 70 lessons.
- **Flashback.** At key moments a hook passes the moment's text to
  `cmem flashback`, which returns only entries that overlap it closely, at
  most three, never the same entry twice in a session. It prints nothing when
  nothing is close, so most moments add nothing to the context.

`cmem hook claude-code` wires both into Claude Code:

| Hook event | What cmem does |
|---|---|
| `SessionStart` | Adds the index, within Claude Code's limit per hook, and one paragraph on how to use `cmem` |
| `UserPromptSubmit` | The brief when one is configured and entries remain unseen; otherwise flashback on the prompt |
| `PreToolUse`, shell commands | Flashback on the command. An entry that names a program the command runs counts as close |
| `PostToolUseFailure` | Flashback on the command and its error |
| `Stop` | Flashback on the agent's own reply. If memory has something close, the turn continues once so the agent can revise before the user reads it |

`cmem hook codex` does the same on Codex's events (ADR 0148, decision 6;
`adapters/codex`). Codex hands a hook the same fields, and differs in
three places: it keeps all of what a hook adds when the hook's entry says
`"additionalContextLimit": 0`, so the index is one text, as long as the
parts would be together; it has no event for a failed tool call and hands
`PostToolUse` the shell's output with no exit code, so a failure is told
from the words programs print for one and searched with the command and
those lines; and it takes no added context at `Stop`, so the reply is
held by a blocked `Stop`, whose reason Codex makes the next prompt of the
same turn, headless too, once (`stop_hook_active`). The binary builds
that output itself, as it does every hook's, and never blocks a `Stop` a
second time whatever the service answers. The fields of the input and
the shape of each event's output are the harness seam's
(`internal/harness`, `hook.go`). A real turn of the pinned
release has each moment in the conversation Codex keeps
(`deploy/codex-trial`'s `cmem-hook` run, `scripts/check-codex-hook.sh`).

The `Stop` trigger exists because of a real case: an agent recommended a
practice that had already failed for its user, and only the user remembered.
The user's question shared almost no words with the lesson; the agent's
recommendation did.

The hook never breaks a session. If the service is unreachable or the input is
unreadable it prints nothing and succeeds.

Flashback uses no model. The closeness rule is word overlap: at least two
shared stems, covering at least 40% of the entry or of the text. The retrieval
set (section 7) measures that rule and is how the numbers get tuned. A small
model as a relevance filter is added only if measurement shows precision is the
limit.

Inference routines (brief me for this task, consolidate) ship as prompts plus
the `cmem` calls they need, and the harness runs them in its own subagent. The
service calls no model.

### When memory outgrows the index (ADR 0017)

Past the budget, entries are reachable only through flashback and recall,
which are the weakest parts. Three things are meant to keep that manageable:

- **Fewer stale entries.** Replacement by working agents and the question
  before a near-duplicate (built) stop a changed lesson from leaving its old
  version current.
- **Consolidation** (not built) merges and retires, and is the only thing that
  shrinks the library.
- **A brief by a cheap model** (built, not yet measured; ADR 0020) as the
  stopgap: on a new prompt the hook hands the entries the session has not seen
  to a command the harness supplies, which asks a small model, and `cmem`
  prints the entries it names, as written.

### Still to build

- Listing episodes for the dreamer.
- Picking up hand-added notes without a restart.
- Opening a session again on a person's own machine, for either harness
  (ADR 0049). The second harness's hooks there, memory and messages, are
  built (`adapters/codex`, ADR 0148 slice C9).

### Roles around the store

| Role | When | What it does |
|---|---|---|
| Recorder | After every task | `cmem record` with the verifier result |
| Dreamer | Scheduled, when capacity is spare | Reads new episodes; proposes entries and supersessions |
| Daydreamer | Before selected tasks | Returns entries with IDs and sources, not a paraphrase |

### Serving

- One Go binary, `cmem`: `cmem serve` is the service and the other commands are
  the client.
- It runs on Kubernetes as one StatefulSet with one volume holding the
  library, deployed by `scripts/deploy.sh CONTEXT` (ADR 0019,
  `deploy/README.md`). Today that is the local cluster, where the laptop
  reaches it at `http://127.0.0.1:8377` and pods at
  `http://cmem.carman.svc:8377`.
- A deploy that fails says which step it was, with the command's exit code
  and a hint when it was the network; the registry sign-in alone is tried
  again, a bounded few times (ADR 0160, proposed).
- On a shared, managed cluster (ADR 0033, built in the chart, not yet run
  there): published images, every pod under the restricted standard, the
  namespace closed to others, tokens made in the cluster, and workers
  reaching the service inside it. The laptop is to come in over a private
  network whose client runs inside the memory pod (not built).
- Agents run beside the memory as jobs or, when interactive, as a standing
  pod with a persistent home and a tmux session a person attaches to (ADR
  0034). Named sessions in it are opened again on their conversations when
  the pod starts. Every agent that does ordinary work has the memory hook.
- A job's conversation is kept, and is resumed as the agent that had it
  (ADR 0040): `scripts/deploy.sh CONTEXT agent resume ID` makes a
  pod from that agent's own definition, opens the harness on the
  conversation in tmux, with the job's model, tools and memory role, and
  attaches. The pod ends when the harness and its shell are left. A
  conversation is open in one place at a time, by a lock beside it. Where
  this leads: a session (a conversation, a working directory and a
  profile) is what lasts, and a pod is where it runs for a while; a
  dispatcher will start one where a message arrives and end it when idle.
- The dreamer is a party to messages where the dispatcher is on (ADR
  0070): a message to `dreamer` resumes or starts a
  conversation of its with its own restrictions; it is written to by the
  owner's side and by the agents `dreamer.writtenBy` names, if any (ADR
  0083, proposed: each can
  start a run of it and is answered from what memory holds); it writes
  to the owner, in answer, and to the agents whose `writtenBy` names it
  (ADR 0107, proposed: it is told to point
  at memory entries by ID and quote nothing of another repository's
  scope; the surveyor stays refused); its questions for the owner are a message from the
  conversation that wrote them, and his reply resumes it. The questions
  are the section under a line that is the heading `Question(s) for the
  owner` alone (or inline after a colon), sent if it has a "?", else
  unless empty or a short "none" (`cmem routine-questions`, which `run-routine` and the report's
  record both use; `run-routine` falls back to the heading line where it
  cannot run); the message's first line, and so the notice's title,
  names the routine and the session. They are sent with the kind
  `routine-questions`; with `dreamer.questions.answerer` (ADR
  0121, proposed) the dispatcher sends them to that agent
  by name instead (an agent whose work is tasks, held to named tools
  that only read and reply, whose `writtenBy` names the dreamer): a task the dispatcher makes of
  them under no agent's grant, at most `perDay` in 24 hours, of `budget`
  weighted tokens and a deadline `withinMinutes` away, its body opened
  with what the agent is to do and that the questions are data, the
  message recording `answerer` and `due`; where it may not take them
  they go to the owner, `direct` saying why in the message too. Only the
  first answer from a session of that task counts
  (`message.questions.closed`): it resumes the dreamer's finished session
  as its own follow-up, charged to no open task; any other answer waits.
  The questions go on to the owner as the dreamer wrote them, from its
  session, once (`own-ID`, `instead`), where no task could be made of
  them, where the counted answer does not resume the dreamer, and where
  no answer came by the deadline, when the answering task still open is
  ended too; also where the answering run stopped at the usage limit or
  said nothing (never sent again; its words are not the answer), while
  a turn that failed otherwise leaves them open for the answer to come. After the answer that counted, the dreamer's follow-up on it is
  followed: cut, failed, or none having taken the answer, the owner has
  the questions as well (`message.questions.followed`). The dreamer
  checks the evidence, acts on what it checked, and sends the owner what
  is left in one message, which his reply answers as before. An agent's
  answer is never recorded as his word.
- A job's pod, and so a resumed conversation's, finds the harness already
  there (ADR 0041): it starts from a warm image, the agent image
  with the harness added as one layer outside the home, which a job of the
  installation's own makes in the cluster and keeps in the installation's
  private registry. The job checks the harness's channel twice a day and
  rebuilds only when its version or the agent image changed; pods name a
  tag it moves. Its start links that copy where the installer would have put
  it, and installs as before when the copy is missing or does not run.
- The harness's version has one source, the image (ADR
  0173, proposed). The warm job builds the vendor's
  channel (stable) or the installation's minimum
  (`agent.harness.minimumVersion`) where the channel is behind it, and
  rebuilds when the channel passes it. Every pod, a job, a task's
  session, a standing or attended agent, links the image's copy (the warm
  build, else the image's own, the Dockerfile's pin, 2.1.356) and
  installs nothing where the image has one, so no start waits on the
  line out and `AGENT_HARNESS_INSTALL_SECONDS` no longer holds the warm
  job back. Its settings say the channel and the minimum, and a harness
  linked from the image does not update itself
  (`DISABLE_AUTOUPDATER`): a standing home that kept its own copy is
  pointed at the image's at its own next start. Measured on 2.1.356: the
  updater moved a native 2.1.356 on stable down to 2.1.352 at an
  interactive start, and with `minimumVersion` stayed; the installer
  given the channel with a minimum above it in the home's settings
  installs nothing and exits 0, so the minimum is named to it as a
  version. The warm job's line says how far the image's own copy has
  fallen behind (`fallback=`).
- A new version of the harness is vetted before pods get it (ADR
  0176, proposed; `agent.harness.vetting`, off by
  default). The warm job asks the dispatcher which version is promoted
  and keeps the warm tag on it (moved to the promoted candidate's build,
  or built again on a new agent image); a version the channel or the
  minimum names that is not promoted is built onto the candidate tag and
  reported by the job's pod alone (`harness.report`, agent
  `agent-warm`). The dispatcher takes a candidate (a version on an agent
  image's digest) that is neither promoted, held nor in vetting
  (`harness.candidate`), ends an older one's vetting, and makes a task of
  the named lifecycle agent on the check tier: its session checks out the
  platform at the deployed commit and runs `harness-vet`, which runs the
  matrix's rows that exercise the harness's own behaviour (lead-tasks and
  its model part, cut, unheard, model-switch, session-model, skills,
  trial-messages, attended and its model part, attended-director's model
  part, session-life), each its own `check-parity.sh` run in a trial of
  its own name, `parallel` at once, the model parts on the trials'
  cheapest model, and gives the verdict (`harness.vetted`), taken only
  from a pod of that task's own session and only naming every row
  asked. All passed: promoted (`harness.promoted`) and the warm job
  started, which moves the tag; new pods take it. Otherwise held
  (`harness.held`), warm left, the owner told once with the rows that did
  not pass and the output's end of as many of the first four as fit in
  a notice, the rest counted; a vetting task that ends with no verdict,
  or runs past its deadline, holds it too, and a candidate recorded whose
  task was never made has it made again. A candidate the channel
  withdraws while it is in vetting (a report naming another version) has
  its vetting ended; a version the owner's promotion replaces is set
  aside, not taken again on that agent image unless he promotes it; a
  pass that lands after its session finished its task still promotes,
  unless the owner or the channel said otherwise since. The
  warm job asks again before it moves the tag, so a run started before a
  promotion does not put warm back; a deploy leaves the tag on the
  promoted build until the warm job builds it on the new agent image. A held candidate is not vetted again until the
  version or the agent image changes. The owner promotes or holds by hand
  (`dispatcher harness promote|hold VERSION 'WHY'`). Each warm run's
  report says the channel's version: `dispatcher status`, `dispatcher
  harness show` and `carman top` show the version promoted, the
  channel's, the candidate and its state, and since when pods have been
  behind the channel; past `behindAfter` (7 days) with no candidate in
  vetting, the owner is told once for that gap (`harness.behind`). With
  it on, standing and attended agents start from the warm tag too.
  `agent.harness.smallModel` names the model the harness uses for its
  own background requests (`ANTHROPIC_DEFAULT_HAIKU_MODEL`).
- A finished Job's pod keeps its image on the node for as long as the
  Job is kept, so every Job the platform makes is kept no longer than
  `agent.keepFinishedSeconds` after it ends: each template the chart
  renders says it (a watch's an hour at most), and the dispatcher gives
  it to a Job it makes, a session's and a volume job too, whose template
  says none or more. It deletes no finished pod itself (ADR
  0158).
- Agents leave the cluster only through the egress proxy, which holds every
  credential and puts it on the request for its own host (ADR 0031, 0035),
  calling that host with the post-quantum key exchange offered first and
  the classical groups after it (ADR 0094), and answering the agent with
  the same. The agent image is on Debian 13, so that the TLS clients in it
  offer that exchange first where the connection is the agent's own, end
  to end (ADR 0110).
  A fixed credential whose source is a tool on the owner's machine is
  listed in the definition's `egress-sources` (a key and the command that
  prints its header value): each deploy, or `scripts/deploy.sh CONTEXT
  egress-refresh`, puts in the secret the values whose digests differ and
  restarts the proxy once for them, a failing source said and left as it
  is (ADR 0167, proposed).
  An installation may have several accounts for the model, their
  credentials on the owner's machine; one is at the proxy, changed with
  `scripts/deploy.sh CONTEXT model-account NAME`, and usage readings count
  only since the latest change (ADR 0055, proposed).
  Where switched on, the meter holds every account's credential and
  changes the account itself by two rules (the week that ends soonest
  with room; another at the ceiling of a five-hour window, until its
  reset), reading the account it does not hold once an hour; it begins
  on the account the dispatcher's log names as held, else on the one
  whose credential is the secret's `token` (ADR
  0078, proposed). Sessions may be bound to accounts (ADR
  0088, proposed): one account for a session
  while its prompt cache lives, acted on only by the agent whose session
  it is, past its lapse too (another agent's request naming its id goes
  as if it named none; not addressed: an agent may fill the table with
  ids of its own, and the binding longest silent goes); placed by the last readings, accounts
  with a five-hour window first, or, where the installation says
  `placement: soonest-reset`, the account whose room for the session's
  model expires soonest (shadow, recording that rule's choice beside each
  placement, as shipped; ADR 0109, proposed); moved only when the API refuses its
  account, which then rests for that limit until its reset; an account
  that is past a limit and answered all the same, on extra usage, rests
  as one refused, and its sessions move where another account has room.
  With `extraUsage: compact` a session with a large prompt is first kept
  there, within bounds, until its harness has compacted (the meter
  records the stay, the dispatcher keeps the compaction wanted on the
  session's record, the pod's watcher types /compact with the dispatcher's own words for
  the reason after it, only where they are fit to type, and the meter sees
  the compaction's own request pass), so that the account it moves to
  writes a small prompt. With `leaveFull` (on with `compact` unless set),
  an account whose week a reading shows at `weekFull` (0.98), or a
  model's own weekly limit at `ownFull` (0.97), is used up for the
  sessions bound to it too: they leave it the same way, before the API
  refuses it, but only for an account with room by a recent reading, and
  stay where none has; those of an agent held to an account by name stay
  (ADR 0131, proposed). A session that leaves such an account is not
  told its trouble: the answers passed on to it say allowed, which is the
  one place the meter changes what a caller sees, but for the proof
  switch: for one session of an agent the installation names for it
  (`proofAgents`, none as shipped), armed by a word for an hour at most,
  the meter forges the standing on the answers, each act recorded, to
  show on the installation what a harness does with it. In shadow the
  meter works this out and records it and what it would have cost, and
  changes nothing about where a request goes. Live, a session's requests
  go out on its account; the sessions at work when it begins, or begins
  again, stay where they are; a request refused for a limit is sent again
  on the account the session moves to; and the account held is where
  requests with no session go and where a person's word brings every
  session at once. Every account is read, whoever is on it: the usage
  reading's job asks each model that is due once for each account, naming
  the account in a header that the meter follows for that job's pods
  alone (as it knows them, by address) and takes off every request; such
  a request binds no session, and its answer is recorded as that
  account's standing, a resting account's too. The owner is told when an
  account begins to rest, or is at its line, only when no account has
  room for a new session of its model by the bindings' rule, and once
  until one has (a stretch the meter keeps): the line says what found
  it, how many sessions were bound to it, and which account has room
  again first and when. While another account has room, or in a stretch
  already told, it is recorded as `notice.withheld` with why; a rest on
  extra usage is told as before (ADR 0150, amending
  ADR 0096). Codex's plan is not in the bindings, and its refusal is
  told as before.
  Which account it should hold is computed by the dispatcher from the
  readings, with no model (`dispatcher plan`; ADR
  0077, proposed): each account's room after
  a share kept for the owner, counted in full five-hour windows by what
  one has cost of the weekly windows, and the account with the most room
  for the time to its weekly reset is the one to hold, leaving out one
  answered on extra usage and, as one to switch to, one refused for a
  shared window until its reset (one that refuses only a model's own
  week is said, and stays; ADR 0088); recorded as
  `budget.plan` where switched on. It switches nothing yet. The owner's
  priorities, each a share of the usage and a list of what is to be done
  under it, are events too (`dispatcher priority`), and the plan divides
  each account's room by them; nothing yet measures what a priority
  spent.
  What a point of each window costs is measured, not assumed (ADR
  0105, proposed). A point is about a fixed amount of
  list-price dollars for every model, differs between accounts, and changes
  when an account's plan does. The meter's records say the account their
  answers went out on. With `dispatcher.limits.enabled`, the dispatcher
  prices a point of each account's windows from the log (dollars spent
  between readings, over pieces cut at a window's reset, at a fall with its
  reset unchanged, and at the cap), and records `limits.rate` and
  `limits.reset`. With `pace: shadow` it also records `limits.pace`. That is
  the strongest model's room on each account, from its own week capped by
  the shared week less what the other models are expected to spend, set
  against a line to 99% at the reset. It also gives the uses that room would
  open, in order: decisions, reviews of costly changes, hard work, open.
  These open as the week is expected to go unspent and as the reset nears,
  but no further than reviews while the week is far over its line. Where no
  account has room, the fallback is the default model at once. Nothing reads
  the pace to decide yet. `dispatcher limits [--pace]` prints it. Budgets
  and thresholds in points of the account's own limit are the record's
  next slices.
  The model's credential is held by a meter beside the proxy (ADR 0050):
  the proxy hands it every request to the model's API with the
  caller's address, over a socket only the two share (the proxy takes
  nobody to its own addresses, so no pod can say it is another; ADR
  0087), the meter refuses an address that is no agent's pod of
  the namespace, puts the credential on the rest, and adds up from the
  answers what each agent's pod used, by model and kind of token. A
  request for the model that is refused (a limit, the meter's own
  refusal, the API out of reach) is an error of the model it asked for;
  the harness's other requests (its settings, its limits) are counted
  apart, as `side` and `side_errors`, since a harness's start is refused
  some of them every time. It passes only what it counts or knows to
  spend nothing: `POST /v1/messages` and the harness's keepalive of a
  prompt cache (`cache_touch`), counted as messages, counting tokens, the
  harness's own requests under `/api/` and reads; anything
  else (batches, another endpoint, a path in another case or form) is
  refused with a 402 and counted as `unpassed`. An answer cut before it
  says its output is counted with what came of it, a token for every
  three bytes, as `cut` (ADR 0113, proposed). Those
  records reach the dispatcher's log as `model.usage`, from the proxy's pod
  as the meter role, never through an agent; `dispatch status` shows them
  by agent beside what runs say of themselves, and where the two differ,
  with the kind of difference: a run counts every call its harness's
  process made and says how it counted (`basis`), so that one cut short,
  or recorded the old way, is told from one that disagrees.
  An agent may be held there to a limit in weighted tokens a day or a pod
  (`proxyLimit`, the owner's `dispatcher limit`), a call over it refused
  with a 402 the harness shows as it is (ADR
  0064, proposed).
  A roll of the proxy cuts no answer (ADR 0178, proposed): the
  new pod serves before the old one is told to end, whose meter goes on
  until nothing is under way (`egress.model.drainMinutes`, 15 at most), the
  proxy beside it closing each connection as its answer ends. The renewals
  of the two take turns by a lock in the home they share; the meter told to
  end leaves the account held, the bindings' table and the renewal's ask to
  the next, which hears what it still does; and the dispatcher knows it as
  the meter until it has ended. No work is held for a deploy.
  A restart of the meter loses no tally: told to end, it lets its answers
  finish and sends what it holds, a long session's use is written every
  five minutes, and the trials' day is read back from the log (ADR
  0072, proposed).
  A credential may be kept for named agents (ADR
  0085, proposed): the proxy never
  holds it; for a request that asks for it by name the proxy asks the
  meter, over a socket only the two share, whether the pod it came from
  is one of those agents', and puts on the request what the meter
  answers; every other request that asks is refused.
  Such a credential may be limited (ADR 0168, proposed): to
  named requests (`allow`: a method, exactly, and a path, exactly or under
  a `/*` prefix, read after the path normalises, the query no part of it;
  a path that does not normalise, a method override, or a header not on
  a list of the ordinary ones and those the entry names, is refused; the
  proxy speaks HTTP/1 alone there, refuses headers spelled with `_`,
  bounds such a request to five minutes and takes the host's
  `Set-Cookie` off its answer), to a
  time (`until`: from then on it is put on nothing, and the owner is told
  once, `kept.ended`), and an entry may name several hosts, each with its
  key (`hosts: {HOST: KEY}`; a key under two hosts is shared by them, and
  goes on no other host's request). Its own agent's refused request is
  told which key, method and path and why. Every use is on record in the
  dispatcher's log: the meter writes it before its yes and gives none
  without the record (`kept.used`, step `put`: agent, pod, key, host,
  method, path), and the proxy says the host's answer back to the meter
  (an Envoy Lua filter, by a grant kept as the request's metadata), which
  records it with the status (step `answered`); refusals are
  `kept.refused`, bounded in a minute. Only the meter and the owner write
  `kept.*`.
  The harness's calls for who the account is (its profile, the bootstrap
  it asks at each start, its roles in the organization) the meter
  answers itself and sends none on (ADR 0156, proposed): a
  403 in the API's own words for a token without the profile's scope,
  the same whatever account or credential it holds, counted as the
  API's refusal was (`side_errors`). Sessions move between accounts at
  the meter (ADR 0088), and by its release notes the harness stops a
  conversation that goes on under another account than it began on
  (Claude Code 2.1.339; `-p` from 2.1.341) where it can tell the
  accounts apart; on 2.1.348 that stop could not be brought about here.
  It could not tell them apart today anyway, the setup-tokens lacking
  the profile's scope: the meter's answer is a precaution that keeps the
  identity absent if a credential of wider scope is ever held. The
  harness's own switch for that check
  (`CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG`) is not set, its effect not
  having been shown.
- The queue (ADR 0079, proposed): where the
  installation turns it on, the dispatcher takes the next item of the
  owner's list that waits and sends it, as the owner, to its agent, as
  many at once as it is told: the agent the item names, one of the
  agents the installation lists (`queue.agents`, each taking messages),
  or else the queue's own (`queue.agent`; ADR 0117, proposed) as it is
  when the item starts. An agent's item that names none names the agent
  its grant was checked for (ADR 0115). Where the queue sent an item is
  recorded apart from what it named (`sent_to`, and `queue.started`); it
  is that agent's work to finish while the queue still sends to it, and
  an item for an agent taken off the list waits, its held reason saying
  so; an installation where an agent's `addsItems` could add for no
  agent fails to render. An item may name its task's budget
  (`--budget`), for a lifecycle agent only, which the queue's message
  carries (only the queue's) to the task that agent makes of it; the run is given its model (not the
  strongest unless the item is hard or names one), and is not started
  while its model is refused, a weekly window of the account held is
  ahead of its line (ADR 0060), or its five-hour window at the plan's
  ceiling; where sessions are bound to accounts (ADR 0088), it is held
  only when every account a new session of its model may be placed on
  (as the meter says, `placeable`) is so, or the meter says none has
  room by the bindings' rule, and says why of each (ADR 0108);
  an item held does not hold the next. An item may name the repository
  its run's memory is about (`--scope`), given to the run as its
  `CMEM_SCOPE` (ADR 0111). The item ends done with the first
  line of the answer, or failed, which nothing takes again by itself;
  where the agent runs sessions (ADR 0099), with the first line its task
  finished with, once it has, and not the last words of a turn; failed
  where the task stalls unfinished after an answer, and the task
  cancelled where the item is put back or dropped while it is open.
  The list is the owner's and his machine's to add to, and an agent's
  whose entry says `addsItems: N` (ADR 0095, proposed;
  nobody unless said): N items in any 24 hours, under a priority there
  is, after the owner's; of them, only `addsHardItems` (none unless
  said) may be for the strongest model (marked hard, or naming it).
  An agent adds an item only for itself or an agent whose `writtenBy`
  names it, whether it names that agent or the queue's own takes it (ADR
  0115, 0117). Such an item records the agent, by its pod's
  token, and the session it names, checked to be its own; the queue
  sends it saying who added it on the owner's behalf, and the session
  that takes it is shown that agent's request, not the owner's word.
  The agent may drop an item it added while it waits; the rest is the
  owner's.
- Beside the proxy and the memory, agents reach the namespaces the
  installation names for its own services, and have one namespace where
  they may run what a task needs, bounded by a quota and closed to the
  node and the internet (ADR 0037). Its pods mount only the volume types
  of the restricted pod security level, whoever makes them, held by
  admission policies bound to it (ADR 0112, proposed;
  `agent.sandbox.volumePolicy`): none the node mounts with a driver of
  its own, and every claim there asks for a class, never a volume by
  name or selector (`agent.sandbox.storageClasses` may list the classes). A trial installation of the platform
  runs there, from a checkout, with its own tokens and no real credential
  (ADR 0054, proposed); `agent.sandbox.trial` lets its dispatcher start Jobs.
  Several sessions' trials stand side by side there, each one's objects
  named with its name as a prefix, and its dispatcher narrowed to its label.
  Everything made there names its maker as the API server writes it from
  the request's credential (ADR 0130, proposed;
  `agent.sandbox.makers`): the labels `made-by/pod-uid` (the pod whose
  token made it) and `made-by/account`, the annotations `made-by/user` and
  `made-by/pod`, set on create whatever the client wrote and kept on
  update, by a MutatingAdmissionPolicy, with a ValidatingAdmissionPolicy
  that refuses an object that names another maker or drops the one it
  had (not one that lacks them where the old object had none, so that the
  moment of a deploy before the mutation is in force refuses nothing).
  Both are rendered only where the API serves MutatingAdmissionPolicy v1;
  `scripts/deploy.sh` tells `helm template` what the cluster serves. The
  username is readable by every agent that can read the object. The
  dispatcher tells whose everything is (below, "Whose everything is").
- The installation's definition can be read and changed from within (ADR
  0056, proposed): an agent with `definition: true` has the deployed
  definition's bundle read-only, clones it (`agent-definition`), and sends
  its commits as a patch in a message; `scripts/deploy.sh CONTEXT
  definition apply MESSAGE-ID` on the owner's machine applies them as the
  same commits, refusing what a change to the definition may not touch,
  and deploys nothing.
- A deploy publishes the definition's routines and commands (ADR
  0086, proposed):
  after it the cluster's two config maps hold the files of the
  definition's `routines/` and `tools/` as they are on the deploying
  machine, what the definition no longer has taken away, and a routine
  the values name that neither the definition nor the image has stops
  the deploy before anything is changed. No pod restarts: a running pod
  has a change a minute or two later.
- Who opened a session (ADR 0091, proposed): whoever
  opens one tells the dispatcher before it starts (`session.opening`),
  and the dispatcher, which knows the speaker by its token, puts that
  word on the session's record when its harness first reports; the
  session itself is not asked. Trusted: the owner, his machine, an
  agent's pod, and a job's pod by its name; said only: which session of
  a pod, how, and where from, and the lists mark that as said. A word is
  of one start: it counts only if said after the session's last start
  and closing and not taken by another session of the name, and a
  person's goes before a pod's only within a moment of it. A start in
  the pod of a Job the dispatcher started for a task is the dispatcher's
  whatever word waits, and a word that names a pod or Job (`--in`; the
  resume names its Job) is for a start there only (ADR
  0097). The first
  opener stays through the session being opened again, which is recorded
  beside it, as is who closed or forgot it (`session.closed`), which
  changes nothing else of the record; a session whose record was
  forgotten says its first opener is no longer on record.
- No silent change of model (ADR 0090, proposed):
  a run reads from the harness's stream which models answered its main
  conversation, and its record says when that was another than the one
  asked for; with `agent.noModelFallback` the harness is told not to
  change a session's model at all, and where it would have (taken from
  the harness's own word only, never from the conversation), a job's
  attempt ends and the routine's ladder takes its next model, on record.
  The value is off as shipped: the variable also stops the harness
  running a refused request again on another model, and compaction of a
  session answered on usage credits.
- What every agent's harness is told whatever the installation says (ADR
  0156, proposed): in every start the chart makes (a job, a
  lifecycle session, a standing pod, the dreamer, and so a child-harness
  from any of them), `CLAUDE_CODE_DISABLE_UNCHECKED_ACTIONS_ERROR=1`.
  From Claude Code 2.1.337 a headless turn in auto mode ends as an error
  when auto mode's check gave an action no verdict (its call refused at
  a limit, say); with it the action is refused and the turn goes on, as
  before, so a lifecycle task is not recorded failed and escalated for a
  step that was only refused.
- A change of model by a harness is told (ADR 0092,
  proposed): the harness writes an entry of its own into the
  conversation's record when it changes a session's model by itself, and
  the session's hook, at the end of each turn, a moment after it (the
  harness writes a turn's last lines after its hooks) and at the start
  of the next, reads what the record gained (bounded; never failing the
  hook) and tells the dispatcher,
  which records each switch once (`session.model.switched`), marks the
  session as off its model until the model asked for answers again
  (`session.model.back`), another is chosen for it or the owner goes to
  it (`session.model.settled`), tells the owner through its notices when
  the mark is set (not for the switches that follow, and a bounded
  number a day; a run's `switched` too), and has the owner's list count
  the session among those that need him while it is marked. The mark,
  like who opened and closed a session, is changed only under the
  record's lock: a writer of the whole record keeps them as they are.
  Putting a session back by itself is described and not built.
- An agent's entry (ADR 0093, proposed): a word the
  chart does not know on an agent's entry or the dreamer's fails the
  render, named with its entry, where it was left out without a sound;
  and an interactive agent's entry may say `model`, the model its
  sessions start on unless a session was opened with one of its own,
  given to the harness at every start and so above what the harness has
  saved as its default in the home. A session's line says which model
  it started on and which last answered it, as its hook read them in
  the conversation's record; at a start, the model its harness says it
  starts on (a fresh interactive start says it; a resumed or headless
  one does not), and none answering it until its first turn has ended.
- An installation's skills (ADR 0089, proposed): each
  folder of the definition's `skills/` is a skill in the harness's own
  format, a `SKILL.md` and any files beside it, and a deploy publishes
  them as it does routines and commands. A skill is for every agent
  unless the values keep it for named ones (`skills.NAME.for`); the
  cluster holds those for every agent in one config map and each named
  agent's in one of its own, and an agent's pod mounts the first and its
  own, so an agent a skill is not for has none of its files. At each
  start of a pod, and of a session in a standing one, the skills are laid
  out outside the home and linked into `~/.claude/skills` by name; a
  skill of the user's own by that name stays, and only those links are
  ever removed. A session is shown each skill's name and description at
  its start and loads one when it applies; a restricted job is given the
  Skill tool and the reading of a skill's files by what runs it, and no
  tool besides. A change reaches a session at its harness's next start
  or sooner, with no restart.
- Nothing the chart puts on a cluster carries the project's name, and
  `scripts/chart-export.sh` writes the chart out under another (ADR 0032).
- One token per role, generated at the first deploy and kept in a Secret.
- Backup: a nightly job copies the installation's state to a store the
  platform gives: a restic repository in a bucket, with each night kept as
  a snapshot (ADR 0038). The library is copied as one file, after
  proving a library can be made of it; the dispatcher's database as a
  dump; the installation's definition; the conversations jobs have kept
  (`conversations`) and, for each interactive agent, its sessions
  (`sessions-NAME`): the harness's transcripts and what opens them again,
  not the checkouts and caches of its home. Those two are read from their
  volumes, mounted read-only in the job's pod, as a tar in a stable order so
  that restic stores what was added; a transcript is cut at its last whole
  line. An installation names what else.
  `cmem backup FILE` and `cmem restore FILE DIR` do the library by hand, on
  any machine, and `deploy/RECOVERY.md` has the steps for starting,
  checking and restoring.
- The service recovers by itself from a stop in the middle of a write: it
  clears git's stale locks and commits whole notes left uncommitted, and
  writes are flushed to disk before they count.
- For trying things out, `scripts/dev-service.sh` runs a separate service on
  port 8378 with a library in `.local/library`.

## 7. Knowing it works

### The system (proposed)

- **Telemetry.** The CLI bundled with the SDK exports OpenTelemetry metrics,
  logs and (beta) traces via environment variables.
- **Ledger metrics.** Cost per completed task, completion rate, how often a
  human stepped in.

### Benchmarking memory (M7, M8)

Three pieces, the first two built (ADR 0013, and `bench/transfer/RESULTS.md`
for what the second has found):

- **Retrieval set (built).** `bench/retrieval/set.json` is a fixed library with
  search queries and session moments whose right answers are known.
  `scripts/bench-retrieval.sh` scores recall and flashback against it, with no
  inference, and reports how many characters flashback added to the context.
- **Transfer benchmark (built).** `bench/transfer` asks the question M7 turns
  on in its smallest form: is a lesson learned by correction in one session
  used in a later one, in the same repository and in another? Each case is a
  lesson that cannot be known without memory, graded by a regular expression
  on the file the agent writes. Arms: no memory, the lesson pre-written,
  built-in memory per repository and in one shared directory, cmem by hand,
  and cmem with the hook. It also has lessons that change, tasks no lesson
  should affect, and a test of the consolidation routine on a messy library.
  A case costs a few cents on Sonnet, so every arm can be run several times
  and every transcript read. On Codex (`--harness codex`, ADR 0148, slice
  E1) the arms `none`, `oracle`, `cmem` and `cmem_hook` keep their names
  and are configured through Codex's own files (a home of the workspace's
  own, `AGENTS.md`, the image's hooks switched off by their own switches
  where an arm has none); Codex's own memories are held off by the image,
  so its built-in arm is not run. The sessions run in an agent's pod of a
  trial whose meter sends the plan's host to the installation's meter for
  trials (`bench/transfer/trial-run.sh`); a session's use is read from
  `exec --json`, the plan's windows from Codex's conversation file, and the
  pod's use from the meter's records.
- **Task stream (its harness built and piloted, its tasks not yet; ADR
  0069, proposed).** `bench/stream` is the world
  service and the scoring, `scripts/stream.sh CONTEXT run ARM` works an
  arm through a stream in a trial of its own; the pilot's six tasks ran on
  the cheapest model. The stream's forty tasks and their world are
  written and fixed, and the built-in arm is built; a whole pass on the
  cheapest model waits on the trials' limit of requests, and the run that
  answers is the owner's to start. A made world worked through over days. A world service with
  no model plays the systems an agent meets (a registry, a deploy
  interface, tickets), with rules written down nowhere, learned by acting.
  A task is a ticket, a fresh session of a trial's agent started by the
  trial's dispatcher; only the arm's memory passes between tasks. The
  world keeps the score: success and the wrong calls before it, with no
  model judging. Forty tasks over five days, in one order: lessons met by
  doing and needed again a day and three days on, lessons told once, rules
  that change, the tempting wrong answer, a wrong memory, and neutral
  tasks that memory should not touch. Arms, with the same model, harness
  and wording, each a trial of its own (ADR 0054, 0065): no memory,
  built-in memory, cmem filled by the sessions, and cmem with the
  dreamer's routines between days. Measured from what the agent does not
  write: the world's verdict, the meter's tokens for each task, the memory
  service's record of what a session was shown, read and wrote, and harm
  (neutral tasks failed, old rules followed, a wrong memory followed).
  Three runs an arm tell arms fifteen points apart; the ADR says what
  would count as memory not helping, written before any run. The run that
  can answer is on Sonnet (on the cheapest model the agent does not write
  lessons down), about $75 at list price; a pilot of the harness on the
  cheapest model is under a dollar.

Continual Learning Bench (`bench/clbench`) was the first plan for the
stream. Its pilot was inconclusive: the task was noisy, and the arms were
confounded by differently worded instructions (since fixed, and the
lesson is kept: one frame of wording for every arm).

M8 is checked by running the carman arm on a second harness with only the CLI. The
arm, and when M8 counts as met, are in ADR 0148 (proposed).

## 8. Open questions

| # | Question |
|---|---|
| Q1 | Embeddings: only if the retrieval set shows word search is the limit. Evidence so far says the quality of what is written matters more than ranking |
| Q2 | Worker language: thin TS/Python on the SDK, or Go driving the CLI? |
| Q3 | Which tasks get a daydreamer pass, and on which model? |
| Q4 | Human approval gates (R9). ADR 0058 has the first gate, and proposes wording |
| Q5 | Answered: built-in Claude Code memory is off on the laptop since the hook was installed |
| Q6 | Answered by ADRs 0033 and 0038: no git remote; a nightly job copies the whole library to a store outside the cluster |
| Q7 | Should the laptop record episodes automatically, or only write notes? |
| Q8 | Answered by ADR 0023: a new note says `--here` or `--global`. Still open within it: a level for one organisation's repositories, between a single repository and everywhere |
| Q9 | Self-improvement: carman should notice how it is working and use good opportunities to improve itself, starting with memory consolidation. A first design is ADR 0058 (proposed): a list in the dispatcher's log, a surveyor that reads the log's evidence, and a gate on what starts by itself. Open: what it may change on its own beyond handing a brief to a builder |
| Q10 | Token budgets: agents that know the subscription's usage limits and when each window resets, a budget for each task, and in the end one total budget divided between tasks for the most value. Section 5 is its start |
| Q11 | Reaching the owner: prompts and summaries about what needs or is worth their attention, such as a question only they can answer. The channel is open (tickets and a chat bot were named) |
| Q12 | Which model does which memory processing: to be measured on a benchmark that tells models apart (ADR 0027) |

To test early, because the docs do not say:

- What happens when a usage window runs out mid-run.
- Whether the TypeScript SDK emits the same rate-limit events as Python.
- Whether a session can be resumed after an SDK upgrade.

## 9. Decisions

Decisions are recorded one per file in `docs/adr/`. The index,
`docs/adr/README.md`, shows which are accepted and which are still proposed.

## 10. Alternatives considered

| Option | Why not (for now) |
|---|---|
| Claude Managed Agents | Hosts the loop and sandbox on Anthropic's side; has memory stores, outcomes and a "dreaming" preview built in. Rejected under ADR 0001 and 0002 |
| Postgres as the memory store | Built first, then replaced. Not readable or reviewable by a person, and one more thing to host and back up (ADR 0015) |
| Hindsight (Vectorize, MIT) | Postgres, MCP, retain/recall/reflect. Its retain and reflect call a model |
| Graphiti (Zep) | Closest temporal data model. Needs a graph database and a model call on every write |
| Basic Memory, Agentcairn | Same shape as ours (markdown as the source of truth, a rebuildable index). Neither has our verification or role rules |
| Mem0, claude-mem | Mem0's local server was withdrawn in July 2026; claude-mem is local to one machine |
| DBOS Transact for the dispatcher | Built and compared. Recovery of a dead instance's work and of another build's is not in its open-source edition; a second state machine and 13 tables beside ours (ADR 0039) |
| River for the dispatcher | Built and compared. Sat beside our tables: its scheduling and crash rescue are too coarse for deadlines, and it has no global limit or waiting for an event (ADR 0039) |

## 11. Build order

1. Done: the memory library, the HTTP API, the `cmem` CLI, secret rejection,
   the session index, flashback, the Claude Code hook, the retrieval set, the
   transfer benchmark, replacement by working agents, consolidation runs with
   retire and revert (M4), the consolidation routine, and import from Claude
   Code's built-in memory.
2. Done: the service on the local cluster. Next: install the hook for the
   owner's own sessions, import the built-in memories, and start using it.
   The backup of the library is a nightly job's (ADR 0038).
3. A memory larger than the index: the scale test, and the cheap-model brief
   if it shows the tail is not being found (ADR 0017).
4. Deploy the service to the cluster and reach it over Tailscale (R4).
5. A second harness on the benchmark (M8). Tried in a trial (ADR 0147,
   proposed); the plan to parity and the benchmark's arm are ADR
   0148 (proposed).
6. The task-stream benchmark (M7), if the transfer benchmark stops being
   enough to decide on.
7. The dreamer, as the first agent carman runs by itself: the consolidation
   routine in a container, on a schedule, beside the memory (ADR 0027). Built: the agent image, the routine runner, the CronJob, and
   the commands that switch it on and run it once, and its model credential
   as a secret in the cluster (ADR 0028). It has run once on a real library.
   It reads the installation's definitions and may be given read-only MCP
   tools to check a claim; it is told its limits (ADR 0044). (2026-11-25)
   It, and any restricted agent with MCP servers, loads their tools'
   definitions as it asks for them, with the harness's `ToolSearch`,
   which lets it call nothing more; a run that fails having begun with
   its window three quarters full says so first, and `run.usage` holds
   both sizes (`first_prompt`, `window`; ADR 0174, proposed). It holds too
   which of the tools it may call their servers list and which they do not
   (`tools_listed`, `tools_unlisted`), and a name not listed is told to the
   owner once: a server that renames a tool leaves a routine without it,
   with no error.
   It reads the whole definition as last committed and deployed beside
   `agents.yaml`, laid out from the bundle by an init container at
   `/etc/agent/installation` (ADR 0121, proposed), as is
   any agent held to named tools with `definition: true`.
   It may also be given command prefixes that only read, such as
   `gh pr view` (ADR 0046, proposed). Any agent may be held the same
   way, by naming its tools in its entry (ADR 0061, proposed). A job
   with every tool runs its harness in `bypassPermissions`, or in the
   mode its entry's `permissionMode` names, as `auto` for a lead agent
   that reads text from outside (ADR 0117, proposed), and then no
   harness in its pod, a nested one included, runs in bypass (what its
   mode refused in a turn is recorded on the session's idle event as
   `denials`, and fails nothing); a
   restricted job runs in `dontAsk` and may name none. An
   installation may withhold a tool of the harness from all its agents by
   name (`agent.deniedTools`): a deny rule in every agent's harness
   settings, written at each start (ADR 0084,
   proposed).
   It may also give them permission rules of the harness's own shape
   (`agent.permissions: {allow, deny}`, and an entry's own added): merged
   at each start into the harness's settings beside the home's, which
   stay; a restricted routine is given the deny rules only (ADR
   0126, proposed).
   The effort a harness is started with is said where its model is: in
   an agent's entry (or for all), and by the queue for an item (ADR
   0082, proposed). Both may be said at once by a tier's name (ADR
   0106, proposed).
   Not yet: distilling long documents, a comparison of models, a check on
   unattended runs.
8. Walking skeleton of the task path: one trigger, one worker, one verifier,
   `cmem record` at the end. The dreamer's pieces are its start.
9. Dispatcher pacing and the task ledger's wait-and-wake routing. Built: the
   dispatcher's contract, its acceptance suite, and an implementation on
   tables of its own with migrations, retention, a low idle cost and
   deadlines on calls out (ADR 0039); and the service on the cluster, with
   roles, Jobs from CronJob templates, a watcher that records every Job's
   end, its own Postgres and its dump in the nightly backup (ADR 0042).
   Then (ADR 0043): schedules by time of day from the values, expectations
   of the CronJobs it does not start, notices to the owner as tasks
   (withheld until switched on), hourly usage readings and each run's cost,
   and a first admission rule. Then (ADR 0045): messages between
   sessions, agents and the owner, each pod known by a token of its own.
   Then (ADR 0049): the owner's own sessions, as a place with a
   token of its own, through the same hooks. Then (ADR 0051, proposed): the
   owner's token off the cluster, which holds only its hash. Then
   (ADR 0053, proposed): a standing pod's watcher of its own sessions.
   Then (ADR 0075, proposed): a
   refused client recorded, a session with no listener woken, a sender
   told of a long wait.
   Then (ADR 0058, proposed): the list of improvements to the platform,
   its evidence and its gate, tried in a trial; the surveyor is not yet
   an agent of any installation.
   Then (ADR 0063, proposed): rules from the log to tasks, watches and
   hooks for what happens outside, tried in a trial.
   Next: move the scheduled agents onto the dispatcher one by one, switch
   notices on, and act on room a window will leave unused (the curve:
   ADR 0060, proposed).

## 12. References

- Agent SDK: [overview](https://code.claude.com/docs/en/agent-sdk/overview),
  [hosting](https://code.claude.com/docs/en/agent-sdk/hosting),
  [sessions](https://code.claude.com/docs/en/agent-sdk/sessions),
  [cost tracking](https://code.claude.com/docs/en/agent-sdk/cost-tracking),
  [observability](https://code.claude.com/docs/en/agent-sdk/observability),
  [secure deployment](https://code.claude.com/docs/en/agent-sdk/secure-deployment)
- Claude Code [hooks reference](https://code.claude.com/docs/en/hooks)
- Policy: [legal and compliance](https://code.claude.com/docs/en/legal-and-compliance),
  [Agent SDK with your Claude plan](https://support.claude.com/en/articles/15036540-use-the-claude-agent-sdk-with-your-claude-plan)
- Consolidation: [Agentic Context Engineering](https://arxiv.org/html/2510.04618v2),
  [Sleep-time Compute](https://letta.com/blog/sleep-time-compute),
  [Anthropic: components of agent memory](https://anthropic.com/engineering/components-of-agent-memory)
- Benchmarks: [Continual Learning Bench](https://github.com/pgasawa/continual-learning-bench),
  [VibeMemBench](https://arxiv.org/abs/2609.23570)
- Markdown as the source of truth: [agent memory should live in git](https://www.mintmcp.com/blog/agent-memory-should-live-git),
  [Markdown Oxide](https://publish.obsidian.md/markdown-oxide/index)
