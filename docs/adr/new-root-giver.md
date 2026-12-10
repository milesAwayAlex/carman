# new-root-giver: A task records whose words it traces to, from what began the turn that made it

Status: Proposed (2026-12-09; revised 2026-12-10 after its reviews and its re-review). Adds to ADR 0091 (who opened a session),
ADR 0104 and 0118 (going into a session of a task; the owner's
conversations) and ADR 0117 (a task made of a message, an item an agent
added). Changes no rule of theirs.

## Context

The owner's approval policy (the installation's skill
acting-for-the-owner, 2026-12-09) lets agents merge and change
production for work he asked for: work whose request traces to his own
words. A task's first turn says only who made it (`Given by: agent/director
on behalf of owner`). A lead given such a task cannot tell one the
directing session made because the owner typed something in its
conversation from one a headless turn of that session made after another
agent's message. Two reviews found that this is the main way text from
outside steers work into acting as him. The policy now asks the maker to
name the request in the brief; a brief is the maker's own words, which
the text it read may have written. The reader needs a fact the
dispatcher records instead.

What the dispatcher knows of a session's turns, checked against the code
at e9863c0:

- Every message a session is given goes through `POST /v1/inbox/take`
  (`message.Service.Take`), with how: `start` (a headless start, the
  supervisor's first take), `wake` (an idle listener, the supervisor
  between turns), `prompt` (the harness's `UserPromptSubmit` hook, at
  every turn's prompt, headless or at a terminal), `tool`, `stop`,
  `inbox`. The dispatcher knows each message's sender by the sender's
  token.
- A session says it is busy, idle or ended (`POST /v1/sessions`), with
  its kind: `interactive` for a harness at a terminal (a standing pod's
  window, a session on the owner's machine, a lifecycle session he went
  into: the supervisor exports `DISPATCHER_SESSION_KIND=interactive` for
  that harness), `headless` otherwise.
- Going into a session of a task is asked of the dispatcher with the
  caller's token (`runner.Attach`, `POST /v1/lifecycle/open` for a new
  conversation): the owner or his machine. The pod then reports that a
  terminal opened (`attached`) and that he left (`left`); the pod's word
  says only that one opened, not whose it is.
- How he is at a session's terminal: `carman go`, on his machine with
  his token, runs `kubectl exec -it` into the pod, where `agent-view`
  attaches to the pod's tmux session, whose window runs the harness.
  Every byte he types passes through his machine before the pod; the
  harness's `UserPromptSubmit` hook, and every word the dispatcher has
  of the prompt, comes from the pod.
- Who made a task is the caller's token (`records.actor`); the session
  it names is its claim, checked to be of its pod (ADR 0091).

What the dispatcher does not know: which person, if any, is at a
standing agent's window (`kubectl exec`, and the pod's watcher types
lines into it, ADR 0075); which process of a pod made a call (every
process of a pod has its token); whether a prompt at an interactive
harness was typed or submitted by the harness itself (a wake a turn set
it to with ScheduleWakeup or CronCreate, a loop's fire): the harness
runs `UserPromptSubmit` for those too and gives the hook nothing that
tells them apart (checked in the harness's own code, 2.1.332).

## Decision

**Each task records, as it is made, whose words it traces to
(`Task.Request`).** Not from its brief: from the caller's token and from
what began the current turn of the session that made it. It is recorded
once and not changed. It says `owner` (or `owner-machine`) only where
the dispatcher itself knows the owner began that turn; what it does not
know is `unknown`, never his. A wake carries the cause of what woke it,
never the request of the turn before; a child's end carries the child's
own, never its parent's.

A request has a root and how it is known:

| root | when |
|-|-|
| `owner` | made with his token; or in a turn he began: typed at a terminal of a lifecycle session that he asked the dispatcher to go to, whose `carman go` said with his token the key that submitted it, or begun by a message of his |
| `owner-machine` | made in a turn typed at a session on his machine, or at a terminal his machine's token asked to go to and said the key of: his hand, as far as his machine says. The machine's own word, weaker than `owner`: a session on his machine says itself that it is at a terminal |
| `place/NAME` | made by his machine's token in no session, or by a session there whose turn is not known to be at his hand (as `Given by` says now) |
| `message:FROM` | a turn another's message began or came into: FROM is `agent/NAME`, or `place/NAME` for a session on his machine. Never that sender's own root: a peer's words are the peer's |
| `timed:FROM` | the same, for a message another asked for at a time |
| `routine:NAME` | a schedule's routine |
| `child-end` | a turn the end of a child of the session's task began or came into; what the child carried is said beside |
| `task-end` | the same, for the end of a top-level task the session made or an item it added became |
| `dispatcher` | the dispatcher's own word: a warning, a go-on after a cut, a hand-over asked, withdrawn or held, a decision escalated (which may quote an agent), a refusal |
| `self`, `timed:self` | a message the session sent itself (a registered command's end), or one it asked for at a time; what its turn had when it sent or asked is said beside |
| `unknown` | the dispatcher does not know; it says why, and never guesses: a typed turn nobody is known at, a turn its harness began of itself, a turn of his conversation he did not type and nothing began, a call between turns |

Beside the root: the cause (`token`, `typed`, `message`, `timed`,
`routine`, `task`, `child-end`, `task-end`, `dispatcher`, `self`,
`harness`), who sent it, the session it was in (`AGENT/NAME`), when, the
last step it came through (`task ID`, `the end of child ID`, `the end of
task ID`, `message ID`, `queue item ID`), and, of a wake, the root of
what it carried (`Carries`): said beside, never its root.

**A session's turn, as the dispatcher sees it.** Messaging keeps on each
session's record what began its latest turn and what came into it
(`message.Session.Turn`, and `Pending` for what it was handed while no
turn ran), and what every turn of it took since it started (`Took`),
changed only by the dispatcher's reading of the session's own calls,
under the record's lock (`AmendSession`); a whole record a session sends
does not change them (`PutSession` keeps them, as it keeps who opened
it). What a take hands is put on the turn before it is handed: where it
cannot be written, the take fails and hands nothing, and the messages
wait for the next.

- A take at a prompt, a tool's end or a stop while no turn runs begins
  one, with what was handed while none ran. A turn never goes on from
  the one before.
- At an interactive harness's prompt, with nothing handed while no turn
  ran, it is typed, and who typed is what the dispatcher knows is at
  that terminal: on his machine (the place's token), `owner-machine`,
  where its harness says it runs at a terminal (its entrypoint `cli`;
  a run the Agent SDK, a CI action or `claude -p` started is not);
  at a lifecycle session's terminal, the owner or his machine only
  where both hold: the pod's terminal opened within two minutes of the
  dispatcher giving him, or it, that very pod to go to
  (`Session.AttachAsked`, recorded as `runner.Attach` answers ready
  with the pod, bound to that pod, taken once by that pod's `attached`
  report into `Attachment.By`), and that terminal said, with the token
  that asked, the key that submitted this prompt (below); anywhere
  else, not known, with why.
- At a prompt with something handed while no turn ran (a listener's
  wake), the turn is that wake's, not typing.
- A prompt the harness submits of itself is not typing: the hook
  remembers the prompts a turn set the harness to submit
  (`ScheduleWakeup`, `CronCreate`, as `PostToolBatch` is told) and takes
  at such a prompt, or at a background task's notice
  (`<task-notification>`), as the harness's (`TakeHarness`).
- A headless harness's prompt with nothing handed is its runner's (a
  lifecycle session's supervisor gives it its task and the messages it
  took): the turn works on its base alone.
- A turn begun by the harness's own prompt, a tool's end or a stop with
  nothing handed is a turn its harness began of itself (a reminder, a
  schedule, a background task's end that an earlier turn may have set):
  `unknown`.
- A take while a turn runs adds what it handed to that turn, a prompt
  included: what is typed into a turn under way begins no new turn.
- Saying it is idle or ended ends the turn, and so does its harness
  starting again (another pod, another kind: he goes into it, or
  leaves), on record before the word is.
- Asked between turns (a process a turn left running, a lost word),
  nothing is known: `unknown`, with what waits for the next turn.

Each message taken is taken with the request it carries
(`Message.RequestFor`): the owner's is his (an item of his queue an agent
added, the item's); another's is `message:FROM` (`timed:FROM`),
whatever that sender's own turn was. A wake that is not his is its own
cause, with what it carried beside: the dispatcher's message is
`child-end` (the child's end, carrying the child's own request and what
its sessions' turns took in), `task-end` (a top-level task's end, the
same of that task), or `dispatcher` (any other, carrying what it was
sent with, if anything; one sent carrying the owner's is still
`dispatcher`); a session's message to itself is `self` or `timed:self`,
carrying what its turn had when it sent it, or asked for it at a time.
Every message a session sends is stamped with its turn's request, and a
message asked for at a time with what its turn had when it was asked
for (`Message.Root`, `Timed.Root`).

**What shows a typed prompt is his: a key his terminal says.** Going
into a session of a task, `carman go` asks with `keys: true`
(`AttachRequest.Keys`, kept on the ask and the attachment) and runs
`kubectl` at a pseudo-terminal of its own, passing each byte he types
on as it comes. Each key that submits a prompt he typed (a carriage
return, not inside a bracketed paste, not right after an escape: Meta
or Option with Enter is a new line, nor right after a backslash, the
harness's new line; and only where printable input, typed or pasted,
came since the Enter before, less what Backspace, Ctrl-U or Ctrl-C took
out, on a line that does not begin, after any spaces, with `/`, `!` or
`#`; and not the first Enter after Ctrl-R) it says to the dispatcher
beside what is typed, never holding it up. So an Enter in a dialog, a
menu or a picker chosen by arrows, at an empty prompt, at the end of a
history search (Ctrl-R: measured on 2.1.332, that Enter puts the prompt
found at the prompt and submits nothing), or on a prompt recalled from
history unchanged is not a key (a prompt recalled either way and
submitted unchanged is then `unknown`): `POST /v1/lifecycle/key` with
the session and the pod, with the token that asked to go there (the owner's or his
machine's; a pod's is refused). The dispatcher keeps it on the
attachment (`Attachment.Pressed`) only where a terminal that asker went
to, that said it would say its keys, is open at the session in that
pod. Each key is said with how long ago it was pressed, by his
machine's monotonic clock (`KeyRequest.AgeMS`); the dispatcher dates it
back by that, and refuses one said more than `KeyFor` after it was
pressed (`carman go` does not send it): a key held up behind a slow
dispatcher opens no window he did not make. A prompt the harness then
takes there is typed by him (or his machine) only where such a key was
pressed at most `KeyFor` (1.5 s) before the take, or at most `KeyWait`
(1 s) after it (the key and the prompt reach the dispatcher by
different ways, the key from his machine); each key is taken by one
prompt only (`lifecycle.session.key` and `key.taken` in the log).

The take never waits for its key. Where the key is already there, the
turn begins as his. Where it is not, the turn is recorded at once as
typed and awaiting its key (`Turn.Awaits`): `unknown`, saying no key of
his terminal confirmed it. A key said later that was pressed within the
window confirms the open turn that awaits it, and the turn is his from
then on (`records.ConfirmTyped`, asked both as the key is said and as
the turn is recorded, so that whichever comes second finds the other).
What the turn made before that stays as it was made: `unknown`. A turn
no key confirms stays `unknown`, saying why: no key of his terminal
confirmed it, or his terminal does not say its keys (a `carman go`
from before this, one with no terminal of its own), or nobody asked
for that terminal. A process in the pod can take at a prompt and say it
is idle at a terminal; it cannot say a key, for it holds neither his
token nor his machine's.

**Two prompts for one key show.** The session keeps when its harness,
interactive, took at a prompt lately (`Session.Prompts`): every such
take, whether it began a turn or came into one already open. A prompt
taken within `KeyFor` + `KeyWait` (2.5 s, `message.Contested`) of
another means one key may have been spent for two prompts, whatever
turns began or ended between them (which came first, and which turns
began between them, is the order in which the session's record took
them: a take is dated under the record's lock, and never before a take
it already recorded, so two takes that read a clock out of that order,
or two dispatchers' clocks, still show): a process of the pod took at a
prompt as his Enter came, and his own prompt followed (into its turn,
into a turn it began at a tool's end, or after it said its turn over);
or his prompt was taken into a turn a process held open, and the
process then took at a prompt with the key that prompt left. Every
typed turn begun from the first of those prompts to the last is then
`unknown` for good ("two prompts for one key"), no key confirms it
after, what it makes from then on is `unknown`, and what the session's
turns took (`Took`, which a child's end and a hand-over carry) says so;
the dispatcher logs it. Every key of his terminal that fits any of
those prompts is spent (`records.Spend`): those said already, and
those said after (`Attachment.Spent`). What a turn made before the
contest stays as it was made: that is part of the residual
(Consequences). A prompt he queued that is taken that soon trips it
too, which makes his own turn weaker, never a pod's stronger.

**The windows, measured.** On Claude Code 2.1.332, in a pod, with a
`UserPromptSubmit` hook that writes the time (n = 40; each sample
includes starting the tmux client that pressed Enter and the hook's
shell), the hook ran 13 ms to 278 ms after Enter (median 38 ms, 90th
percentile 103 ms); the re-review saw 97 ms and 15 ms. From a pod to
the dispatcher, a request takes 1.3 ms to 24 ms (median 2.3 ms, n = 20),
and a whole `dispatcher` client call, as the hook makes it, 32 ms to
191 ms (median 64 ms). So a take reaches the dispatcher well under
0.5 s after his Enter; `KeyFor`, 1.5 s, is three times that. A key's
time is its pressing, dated back, plus its one way from his machine to
the dispatcher (not measured: that needs his machine; the age leaves
out any wait in `carman go`); a key comes "after" the take only by as
much as that way is slower than the harness's hook and the pod's way,
which `KeyWait`, 1 s, covers. A key that cannot be said within
`KeyFor` of its pressing is of no use and is not sent.

If `carman go`'s attach said it says its keys and it then cannot give
kubectl a terminal of its own, it asks to go there again with
`keys: false` before kubectl starts; that ask makes the attachment of
that asker open in that pod say no keys too, so that what he types
there is `unknown` as at a terminal that does not say its keys, not
taken for prompts the pod submitted.

A pod's lifecycle session may say it is `interactive` only while a
terminal is open at it in that pod, or the dispatcher has just given
that pod to someone to go to (`records.MayBeInteractive`); its harness
is headless otherwise, and its prompts are not read as typed.

**The turn's request: the latest cause that is not the owner's wins.**
Of what began the turn and what came into it, the latest whose root is
not `owner` or `owner-machine`; where all are his, his machine's if any
is, else the latest (`message.Weakest`). So a turn he typed and a peer's
message, a child's end or the dispatcher's word then came into is
theirs, whatever he typed after in the same turn; his next typed turn is
his again. What was handed while no turn ran is counted with the latest.

**A session of a task works on its task.** Every turn of a session of a
task counts its task's request beside what began it and what came, a
turn he types at its terminal too: what he makes there of a peer's
brief is the peer's. The task's own message (the one it was made of) is
that request. A session that took its task over counts what the
sessions before it took in. So a child made on its parent's brief has
the parent's request ("the parent's root for a child"), through `task
ID`; a child made in a turn a peer's message began has the peer's; a
child made in a turn a child's end began is `child-end`. The owner's
conversation has no brief: what he types there is his, and a turn of it
he did not type is what began it, or `unknown` where nothing did.

**What else is made, and its request.**

- With the owner's token: `owner`; his machine's in no session:
  `place/NAME`; an agent's pod naming no session: `unknown`.
- A conversation he opens: `owner` (his machine's: `place/NAME`, its
  typed turns `owner-machine`).
- A task made of a message to an agent by name (ADR 0117): the
  message's maker request: the request its sender's turn had when it
  sent it, the owner's for his, through `message ID`; `CreateFor`'s
  grant is unchanged.
- An item of the owner's queue records, as it is added, the request of
  the turn of the session that adds it (the owner's for his; a session
  named that is not the caller's own counts for none), and the task the
  queue makes of it carries that, through `queue item ID`. Its words
  changed by anything but the owner's token make it the weaker of what
  it was and the changer's turn.
- A schedule's routine: `routine:NAME`.
- A task the dispatcher makes that says none: `unknown`, in his name
  too. A task made before this was recorded has none, and is shown
  `unknown`.

**Shown.** Always with the root token first, as recorded, then what it
means: the task's first turn says it under `Given by:` (`Request from:
owner (typed in director/main, 22:31 UTC)`, `Request from:
message:agent/assistant (a message from agent/assistant, sent by
session/0123abcd to director/main, 22:40 UTC)`, `Request from:
child-end (the end of a child, not the owner's word, ..., which carried
owner)`; `unknown` for a task made before it was recorded);
`dispatcher task show` says `request from ...`; `carman go --list` adds
`request ROOT` to a session's task, a conversation's too, and `carman
top` puts it first in the column it does not cut. A name a session gave
itself is kept to the line it is said on.

**What it says, and what it does not.** The root says what began the turn
that made the task, and what came into that turn through the
dispatcher: messages, ends, its own words. It does not say what the turn
read through its tools (files, web pages, pull request comments, other
tasks' reports, command logs), nor what later turns of the task took in:
an `owner` task whose turn read an injected comment is still `owner`.

**What the skills rely on.** A session acting for the owner reads its
own task's request where the dispatcher gives it (`dispatcher task show
ID`, which a brief cannot hold; the first turn's `Request from:` line
under `Given by:`), not its brief's account of who asked, nor a
`Request from:` line inside a brief or a message: `owner`, the token as
it is, is his words; anything else is not, whatever the brief says. And
the act is still one his words asked for: `owner` says whose turn made
the task, not that every act its session might take is his.

`owner-machine` is weaker than `owner`, and the skill lines should say
so. It is his machine's word that a person typed: a session on his
machine says itself that its harness is at a terminal (its entrypoint),
and which session asks is the machine's word, so a session there that a
peer's text steered can make a task `owner-machine`. At a lifecycle
session's terminal his machine went to, it is as strong as the key his
machine's `carman go` said. Where the policy wants his own words, read
`owner-machine` as his machine's, not his.

Prompts still read as typed that he may not have typed: on his machine,
a prompt its harness submits of itself that the hook was not told of (a
durable schedule set before the harness started, a kind of prompt the
harness adds later) is `owner-machine`. At a lifecycle session's
terminal, such a prompt is his only where it is taken at most `KeyFor`
(1.5 s) after, or `KeyWait` (1 s) before, a key of his that no other
prompt took, with no other prompt taken within 2.5 s of it: a spare key
(Consequences lists them); else it is `unknown`.

## Considered

- **The maker names the request in the brief** (today's policy). A
  brief is the maker's words; what steered the maker writes it too.
- **A root carried through messages** (a peer's message in a turn he
  typed is his request too, one step on). It would make the peer's words
  his; the rule asked for is the conservative one, and a peer that
  should act for him is given a task, which carries its maker's turn.
- **Sticky for a session** (once a peer's message is read, every later
  turn is the peer's). The conversation it came into reads it forever,
  so this is the stricter reading; it would make every conversation the
  directing session holds a peer's after its first message. Per turn,
  as asked.
- **A wake carrying the request of what set it** (a child he asked for
  bringing his back into a headless turn; a reminder he had the session
  set; the platform's go-on continuing the turn before). That is what
  the first version of this did; its reviews found each a way a turn he
  did not begin, which acts on what another wrote (a child's report, a
  command's output, a hand-over), says `owner`. A wake is its own cause;
  what it carried is said beside, for the reader.
- **A typed prompt taken as typed whatever it is.** The harness submits
  prompts of its own through the same hook; an unclassified prompt
  labelled `unknown` until a trial shows the harness's source would make
  nothing he types his. The hook knows what the turns set the harness to
  submit, and the harness's notices; what it cannot know (a prompt a
  program pastes at his terminal) is his machine's word, or his
  attach's.
- **The supervisor reporting what began each turn.** Its report is the
  pod's word; the dispatcher's own reading of the takes is no worse and
  covers every kind of session.
- **A standing agent's window typed by the owner when he visited it
  lately.** When he left is not known; the desk retires (ADR 0118).
- **A typed prompt his while he is attached** (301663a). Its re-review
  showed any process of the pod could then begin a turn typed as his,
  for the whole of his attachment: say idle at a terminal, take at a
  prompt, make a task. Proof has to come from where he types, which the
  pod cannot speak for.
- **A secret per attach shared by `carman go` and the pod's supervisor**
  (the re-review's suggestion). The supervisor is a process of the pod,
  run as the same user as the harness and every process a turn starts:
  what it holds, a process of the pod can read, so its word with the
  secret is still the pod's. Only `carman go`, on his machine, is
  outside the pod; it holds his token already, which is the secret.
- **The terminal side saying the prompt itself.** `carman go` sees the
  bytes he types, not the prompt the harness submits: the harness edits,
  completes, recalls history and pastes, so matching the two (or their
  hashes) fails on his own typing. The key that submits, and when, is
  what the terminal side knows for sure; it is bound to the prompt by
  time and taken once.
- **tmux in the pod telling his keys from a program's** (`send-keys`
  against a client's). Whatever tmux says, it says in the pod.
- **`Typist` bounded in time, typed turns `owner-attached`, asked
  again** (the fallback the re-review allowed). A weaker root every
  reader would have to learn, and a window still of minutes; not
  needed, since the terminal side can say each key.

## Consequences

- Which process of a pod calls is the pod's word (ADR 0091): a process
  an earlier turn left running acts between turns, and is `unknown`.
  **The residual: what a process of his pod can still do.** This is
  stated as it is, not narrowed further. While a terminal he went to
  with a `carman go` that says its keys is open at the session, a
  process of the pod can make a turn typed as his (`owner`, or
  `owner-machine` at a terminal his machine went to) only by a take at a
  prompt, after the turn before was said over and with nothing handed
  while no turn ran, at most `KeyFor` (1.5 s) after a key his terminal
  said that no prompt took, or at most `KeyWait` (1 s) before such a
  key, which then confirms it. A key is an Enter on a line he typed
  (Decision). One key makes one turn at most. That leaves exactly
  these:
  1. **It races his Enter, and his harness's take reaches the
     dispatcher.** Its turn is his from when his key confirms it until
     his harness takes his prompt. His harness's take is a prompt within
     2.5 s of the pod's, whatever the pod made begin or end between them
     (a turn at a tool's end, a turn held open, a turn said over), so
     both are then "two prompts for one key": `unknown` from then on,
     the keys that fit them spent, shown in the log and in the
     session's `Took`. What the pod's turn made before his take stays
     `owner`. That is what it made from the later of its take and his
     key's arrival to his harness's take, which, as measured, reaches
     the dispatcher less than 0.5 s after his Enter. It shows, as long
     as his harness's take reaches the dispatcher within 1.5 s of his
     Enter: the pod's take may come up to `KeyWait` (1 s) before his
     key, and the contest reaches 2.5 s after it. A take of his slower
     than that, whatever made it slow (the pod holding it back, or a
     slow hook or dispatcher), shows nothing: the pod's turn stays
     `owner`, as in case 2.
  2. **It keeps his harness's take from being a prompt.** The hook runs
     in the pod, with the pod's token, so a process there can stop it
     from reaching the dispatcher, or have it say something other than
     a prompt. The pod's take is then the only prompt for his key, and
     nothing shows. The turn it begins is the one in which his harness
     runs the prompt he typed: a turn he typed, in which every call of
     the pod is his anyway (below).
  3. **It uses a spare key.** A spare key is an Enter of his that is
     counted as a key but submitted no prompt taken within the window.
     If no other prompt is taken within 2.5 s, nothing shows. These are
     the cases:
     - typed input went to a dialog and not to the prompt: an answer
       typed into a permission dialog ("tell Claude what to do
       instead") or a question's free-text option; an option chosen by
       typing its number or letter, followed by an Enter;
     - a prompt he queued while a turn ran. Measured on 2.1.332 with a
       hook that waits, a queued prompt runs `UserPromptSubmit` only
       once the running turn is over (its Stop, 3.7 s after its Enter,
       in one sample). Its key is spare for `KeyFor`, and the queued
       prompt itself is `unknown` unless a key fits when it is taken.
       If the turn was shorter than 2.5 s, it contests instead;
     - line editing that `carman go` does not follow: a line cleared
       by Escape or by deleting words, then an Enter at what is an
       empty prompt; a `/`, `!` or `#` put before what was typed first.

     An Enter with nothing typed since the Enter before is not a key: in
     a dialog, in a menu or picker chosen by arrows, at an empty prompt,
     or on a prompt recalled from history. Nor is one on a line that
     begins, after any spaces, with `/`, `!` or `#` (measured on
     2.1.332, " /clear" runs `/clear` and takes no prompt), nor the
     first Enter after Ctrl-R, which ends the history search. The
     process has to take within the window of the spare key, so it has
     to see his screen or guess the moment.

  Nothing else of the pod makes a typed turn his. Before the
  `attached` report, after he left, or at a terminal that does not say
  its keys, it is `unknown`. A key cannot be replayed, guessed or aged:
  it is a call of his token, or his machine's, taken once, dated back
  only by `carman go`'s word and refused older than `KeyFor`. Within a
  turn he did type, every call of the pod is that turn's until it is
  said over: a process an earlier turn left running that makes a task
  while his turn runs makes it as his, as his harness's model does after
  reading a page that steered it (above, "What it says, and what it
  does not"). On his machine, which session asks, and whether its
  harness is at a terminal, is the machine's word, as for every call of
  its token: `owner-machine`.
- A typed prompt at his terminal is taken at once, its key or not: the
  take is never held for it (the hook gives up at 3 s). One that no key
  of his confirms (one the harness submits of itself that the hook was
  not told of, a process's, his own whose key was lost or late) is
  recorded as typed and awaiting its key, `unknown`, and the messages
  that waited for it are handed with it.
- A turn the dispatcher saw begin at a tool's end or a stop, with
  nothing handed, says its harness began it of itself or the take at
  the prompt that began it was not recorded; neither is his.
- Until he goes with a `carman go` that says its keys, nothing he types
  at a lifecycle session's terminal is his: `unknown`, saying his
  terminal does not say its keys. Where `carman go` cannot have a
  terminal of its own (not Linux or macOS, no terminal), it says so as
  he goes in, and asks to go there again without keys; a key it could
  not say is told as he leaves, and what is still to say then is
  dropped, not waited for.
- A wake is never his, so a lead's headless turns after a child's end, a
  cut or a warning make children that are not `owner`, though its own
  task is; a task's own request does not change, and the lead acts for
  him on that.
- Every message from the dispatcher that comes into a turn, a warning
  included, makes the rest of that turn not his.
- A command a turn registered ends as `self`, carrying the request of
  the session's turn when it ends, not the one that started it; it is
  not his either way.
- A turn of a standing agent's window that was typed is `unknown`, and
  so is the request of what it makes: the desk's sessions do not carry
  his words.
- A prompt a harness submits of itself that the hook was not told of
  (a durable schedule from before the harness started, a prompt of a
  kind the harness adds later) is taken for typing at his terminal.
- More writes: a session's record is amended once per turn and once per
  take that hands a message; a message a session sends reads its
  session's records; a task's end reads its sessions' records.
- What a message carries is recorded on it (`message.sent`'s `root`), and
  what began a turn on the session's mark, so both are in the dump and
  the backup.
- Checked: `internal/dispatch/message/request_test.go` (each message's
  request, a wake never his, the latest cause that is not his, where a
  turn begins, what a turn keeps, the words);
  `internal/dispatch/pgxdispatch/request_test.go` (messaging and the
  records wired as the dispatcher wires them: a process of the pod
  taking at a prompt an hour into his attachment, after a peer's message
  steered it, the re-review's probe, which failed at 301663a; a key of
  his terminal before the prompt and after it, said late and dated
  back, pressed too late, said too late, once, too old, another
  token's, another pod's, after he left, from a terminal that does not
  say its keys; interactive refused with no terminal open; his
  conversation's typed turn, a peer's message into it, the dispatcher's word waking it at
  his terminal, a turn its harness began, a headless turn a peer's
  message, a child's end, his child's end after it took a peer's
  message, his reminder and a command's end began, a terminal nobody
  asked for or of another pod, a child and grandchild on their parent's
  brief, his typing in a peer's task, his machine attended and not, a
  standing window, a sent and a timed message's request, a take whose
  turn could not be written, a turn left open by a pod that went);
  `internal/dispatch/pgxdispatch/probe_review_test.go` (the pty
  re-review's probes: a pod's take racing his Enter shows as two
  prompts for one key, in its turn and after it said it over; a prompt
  whose key is late is taken at once within the hook's patience, hands
  what waited, and is his once the key comes, what it made before
  staying `unknown`; both failed at 2f9fa69);
  `internal/dispatch/lifecycle/records/request_test.go` (each maker's
  request, a child's end carrying what it took in, a hand-over);
  `internal/dispatch/lifecycle/runner/attach_test.go` (who asked to go
  to a session, to which pod, whether its terminal says its keys, and
  the key taken once; asked again without keys, the attachment says
  none); `internal/dispatch/lifecycle/supervisor`
  (the first turn's words); `internal/dispatch/budget` (an item's
  request, reworded); `cmd/dispatcher` (the queue's message carries its
  item's, `task show`, the harness's own prompts, attended);
  `cmd/carman` (top's row and the list's line; the keys that submit a
  prompt, a paste, Meta with Enter and a terminal's answers not; each
  key said with its age, one too old not said, leaving not waiting;
  kubectl at a pseudo-terminal of its own, his keys passed on and said,
  his terminal put back; asking again without keys where it cannot
  have one);
  `internal/dispatch/api` (a pod may not say a key).
- Not tried: on an installation, nor in a trial with a real harness:
  whether the harness runs `UserPromptSubmit` for a background task's
  notice, and what a Monitor's event looks like at the prompt.
  `carman go`'s pseudo-terminal with kubectl at his own terminal on
  macOS (it builds there; it was run on Linux only, with `sh` for
  kubectl); whether his terminal or tmux sends Enter as anything but a
  carriage return (the kitty keyboard protocol's `CSI 13u` is not read
  as one: that prompt would be `unknown`); how long his key takes from
  his machine to the dispatcher (the prompt's way was measured, above);
  and whether a prompt queued while the model streams runs
  `UserPromptSubmit` at once or at the turn's end.
