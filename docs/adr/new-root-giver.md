# new-root-giver: A task records whose words it traces to, from what began the turn that made it

Status: Proposed (2026-12-09). Adds to ADR 0091 (who opened a session),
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
- Who made a task is the caller's token (`records.actor`); the session
  it names is its claim, checked to be of its pod (ADR 0091).

What the dispatcher does not know: which person, if any, is at a
standing agent's window (`kubectl exec`, and the pod's watcher types
lines into it, ADR 0075); which process of a pod made a call (every
process of a pod has its token).

## Decision

**Each task records, as it is made, whose words it traces to
(`Task.Request`).** Not from its brief: from the caller's token and from
what began the current turn of the session that made it. It is recorded
once and not changed.

A request has a root and how it is known:

| root | when |
|-|-|
| `owner` | made with his token; or in a turn he began: typed at a terminal of a lifecycle session that he asked the dispatcher to go to, or begun by a message of his |
| `owner-machine` | made in a turn typed at a session on his machine, or at a terminal his machine's token asked to go to: his hand, as far as his machine says |
| `place/NAME` | made by his machine's token in no session, or by a session there whose turn is not known to be at his hand (as `Given by` says now) |
| `message:FROM` | a turn another's message began or came into: FROM is `agent/NAME`, or `place/NAME` for a session on his machine. Never that sender's own root: a peer's words are the peer's |
| `timed:FROM` | the same, for a message another asked for at a time |
| `routine:NAME` | a schedule's routine |
| `unknown` | the dispatcher does not know; it says why, and never guesses |

Beside the root: the cause (`token`, `typed`, `message`, `timed`,
`routine`, `task`), who sent it, the session it was in (`AGENT/NAME`),
when, and the last step it came through (`task ID`, `the end of child
ID`, `the end of task ID`, `queue item ID`).

**A session's turn, as the dispatcher sees it.** Messaging keeps on each
session's record what began its latest turn and what came into it
(`message.Session.Turn`, and `Pending` for what it was handed while no
turn ran), changed only by the dispatcher's reading of the session's own
calls, under the record's lock (`AmendSession`); a whole record a
session sends does not change it (`PutSession` keeps it, as it keeps
who opened it).

- A take at a prompt, a tool's end or a stop while no turn runs begins
  one, with what was handed while none ran. At an interactive harness's
  prompt it is typed, and who typed is what the dispatcher knows is at
  that terminal: on his machine (the place's token), `owner-machine`; at
  a lifecycle session's terminal, the owner or his machine where the
  terminal its pod opened is one he, or it, asked to go to within the
  last 30 minutes (`Session.AttachAsked`, taken once by the pod's
  `attached` report into `Attachment.By`); anywhere else, not known.
- A take while a turn runs adds what it handed to that turn, a prompt
  included: what is typed into a turn under way, and a harness's own
  prompt for a message a listener woke it with, begin no new turn.
- Saying it is idle or ended ends the turn.
- A turn begun by the dispatcher's own word alone (go on after a cut,
  a nudge, a warning, a hand-over ask), or by nothing, goes on from the
  turn before: those carry nobody's request.

Each message taken is taken with the request it carries
(`Message.RequestFor`): the owner's is his; another's is
`message:FROM` (`timed:FROM`); the dispatcher's own carries what it was
sent with (`Message.Root`): a child's end the child's request, a
top-level task's end that task's, an item of the queue the item's; else
nothing. A session's message to itself (a reminder at a time, a
registered command's end) carries the request its turn had when it sent
it: every message a session sends is stamped with that, and a message
asked for at a time with what its turn had when it was asked for.

**The turn's request: the latest cause that is not the owner's wins.**
Of what began the turn and what came into it, the latest whose root is
not `owner` or `owner-machine`; where all are his, his machine's if any
is, else the latest (`message.Weakest`). So a turn he typed and a peer's
message then came into is the peer's, whatever he typed after in the
same turn; his next typed turn is his again. What was handed while no
turn ran is counted with the latest.

**A session of a task works on its task.** Every headless turn of a
session of a task counts its task's request beside what came: the
task's own message (the one it was made of) is that request. A session
that took its task over counts what the session before it carried at
its end, the weaker of the two. A turn typed at a terminal does not
count it: he is there. So a child made on its parent's brief has the
parent's request ("the parent's root for a child"), through `task ID`;
a child made in a turn a peer's message began has the peer's; a child
made in a turn a child's end began has that child's.

**What else is made, and its request.**

- With the owner's token: `owner`; his machine's in no session:
  `place/NAME`; an agent's pod naming no session: `unknown`.
- A conversation he opens: `owner` (his machine's: `place/NAME`, its
  typed turns `owner-machine`).
- A task made of a message to an agent by name (ADR 0117): the
  message's maker request: the request its sender's turn had when it
  sent it, the owner's for his; `CreateFor`'s grant is unchanged.
- An item of the owner's queue records, as it is added, the request of
  the turn of the session that adds it (the owner's for his; a session
  named that is not the caller's own counts for none), and the task the
  queue makes of it carries that, through `queue item ID`.
- A schedule's routine: `routine:NAME`.
- A task the dispatcher makes that says none: `owner` where it makes it
  in his name, else `unknown`. A task made before this was recorded has
  none, and is shown `unknown`.

**Shown.** The task's first turn says it under `Given by:` (`Request
from: owner (typed in director/main, 22:31 UTC)`, `Request from: a
message from agent/assistant (sent by session/0123abcd to
director/main, 22:40 UTC)`); `dispatcher task show` says `request from
...`; `carman go --list` and `carman top` add `request ROOT` to a
session's task, but for a conversation, which is his.

**What the skills rely on.** A session acting for the owner reads its
own task's request (`dispatcher task show ID`, the first turn's `Request
from:`), not its brief's account of who asked: `owner` or
`owner-machine` is his words; anything else is not, whatever the brief
says.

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
  as asked, with the platform's own go-ons continuing the turn before.
- **The supervisor reporting what began each turn.** Its report is the
  pod's word; the dispatcher's own reading of the takes is no worse and
  covers every kind of session.
- **A standing agent's window typed by the owner when he visited it
  lately.** When he left is not known; the desk retires (ADR 0118).

## Consequences

- Which process of a pod calls is the pod's word (ADR 0091): a process
  an earlier turn left running acts with the request of the session's
  turn when it acts, and one that calls `inbox/take` at a prompt while
  he is attached begins a turn typed as his. The dispatcher cannot tell
  it from his harness; at a terminal he asked for, he is the guard. On
  his machine, which session asks is the machine's word, as for every
  call of its token.
- A command a turn registered ends with the request of the session's
  turn when it ends, not the one that started it.
- A turn of a standing agent's window that was typed is `unknown`, and
  so is the request of what it makes: the desk's sessions do not carry
  his words.
- A child's end carries the child's request, so a peer's request does
  not come back as his by way of a child; a child he asked for carries
  his back into a headless turn.
- More writes: a session's record is amended once per turn and once per
  take that hands a message; a message a session sends reads its
  session's records.
- What a message carries is recorded on it (`message.sent`'s `root`), and
  what began a turn on the session's mark, so both are in the dump and
  the backup.
- Checked: `internal/dispatch/message/request_test.go` (each message's
  request, the latest cause that is not his, where a turn begins, what a
  turn keeps, the words); `internal/dispatch/pgxdispatch/request_test.go`
  (messaging and the records wired as the dispatcher wires them: his
  conversation's typed turn, a peer's message into it, a headless turn a
  peer's message and a child's end began, a terminal nobody asked for, a
  child and grandchild on their parent's brief, his machine typed and
  not, a standing window, a sent and a timed message's request);
  `internal/dispatch/lifecycle/records/request_test.go` (each maker's
  request, a child's end carrying its own, a hand-over);
  `internal/dispatch/lifecycle/runner/attach_test.go` (who asked to go
  to a session); `internal/dispatch/lifecycle/supervisor` (the first
  turn's words); `internal/dispatch/budget` (an item's request);
  `cmd/dispatcher` (the queue's message carries its item's, `task
  show`); `cmd/carman` (the list's words).
- Not tried: on an installation, nor in a trial with a real harness:
  whether the harness runs `UserPromptSubmit` for a turn a listener's
  wake begins is not relied on either way.
