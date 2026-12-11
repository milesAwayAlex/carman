# 0057: `carman go` puts the owner in a session, wherever it runs

Status: Proposed (2026-11-27).

## Context

The owner's sessions run in several places: named harness sessions in
standing agents' pods (ADR 0034), each a window of the pod's tmux session
`main`; jobs' conversations, kept after their pods (ADR 0040); and sessions
on his own machine (ADR 0049). The dispatcher knows all of them (`peers`,
ADR 0045). Getting to one meant knowing which pod, attaching to its tmux
(`agent attach`), and finding the window; from the checkout, `agent resume
ID` goes to a conversation by id. The owner, 2026-11-27: one command,
`carman go`, from any directory and without the checkout, that lists the
sessions with those waiting on him first and puts him in one; and one
window of his own tmux for each remote session, with the pod's tmux out of
his way.

## Decision

**A program, `carman`, with the subcommand `go`.** `cmd/carman`, a Nix
package of its own (`nix/packages/carman.nix`, the flake's `carman`). It
asks the dispatcher for the sessions and runs kubectl to go to one.

- `carman go`: a picker, `fzf` when it is on PATH and there is a terminal,
  a numbered list otherwise; `--list` prints and exits (`--names`: only
  what each is gone to by); `--print [NAME]` picks or resolves and prints
  what the session is gone to by, going nowhere, for a caller that names
  its own window after it.
- `carman go NAME`, `AGENT/NAME`, `session/ID`, or the start of an id (four
  characters or more). A name two agents' sessions have means the one that
  runs when only one does; otherwise it is an error that lists them.
- What a session is gone to by, everywhere: `AGENT/NAME` when a name
  reaches it, else `session/ID`.

**The order: who needs the owner most.** From what the dispatcher knows: a
session that is idle and has sent the owner a message he has not read;
then one that has sent him one and is working; then idle sessions; then
busy ones; then those not running that can be gone to (a standing agent's
session that its name still reaches, whose window the pod opens again, and
jobs' kept conversations). Within each, the one heard from last first. For
this, a peer now carries its pod, how it runs, whether its agent is a
standing one, and how many messages it sent the owner that are unread. The
last is given to the owner and to the owner's machine only: the machine's
token does not read the owner's inbox (ADR 0049), and still does not; it
learns how many wait from each session, which is what the list needs.
Sessions on the owner's own machine are not listed: they are in a terminal
of his already.

**Where it goes.**

- A session in a standing agent's pod: `kubectl exec -it POD -- agent-view
  ID NAME`, in the cluster and namespace of the configuration.
- A job's kept conversation that is open, in the pod made for it (ADR
  0040): `kubectl exec -it POD -- agent-attach`, as the script that made
  the pod attaches. The pod is the one the dispatcher says its session
  runs in, or, when the dispatcher knows no session that runs, the pod
  the cluster has with the conversation's id as its label `conversation`.
  No pod is made and no checkout is needed ("A kept conversation that is
  open", below).
- A job's kept conversation that is open nowhere: the checkout's
  `scripts/deploy.sh CONTEXT agent resume ID` when `CARMAN_CHECKOUT` names
  a checkout, which makes the pod that goes on as its agent; with none it
  says so, and what to run. That logic moves into the program later.
- A headless run that is going on has no terminal: it says so.

**Configuration is the environment.** `CARMAN_CONTEXT` (the kubectl
context; nothing is run without it), `CARMAN_NAMESPACE` (`carman` unless
set), `CARMAN_DISPATCHER_URL` and `CARMAN_DISPATCHER_TOKEN` (or
`DISPATCHER_URL` and `DISPATCHER_TOKEN`, as the client has them: the
owner's machine's token is enough), `CARMAN_KUBECTL` (`kubectl`),
`CARMAN_CHECKOUT` (optional).

**In the pod, each client has a view of its own.** Clients attached to one
tmux session share its current window, so two windows of the owner's tmux
could not show two sessions of one pod. `agent-view` makes, for each
attach, a session in `main`'s group (`new-session -t main`): the same
windows, a current window of its own. It finds the session's window by the
harness process its `SessionStart` hook recorded (ADR 0053), or by name,
after asking `agent-open --reopen` for a session that is not running. In a
view:

- no status line and no prefix key (session options, so `main` keeps its
  own for `agent attach` and the watcher): the owner's tmux is the only one
  he drives, and every key reaches the harness;
- the mouse is on, so that the wheel scrolls back through the session's
  history, which with no prefix has no other way in;
- `destroy-unattached`: the view goes when its client does, however that
  is; a view left with no client is removed by the next one;
- a hook ends the view when its window closes, so that it does not go on
  to show a neighbouring session under the same name.

There is no key to leave a view from inside. It is left by closing the
window of one's own tmux that holds it, or by ending the session (its
harness, then the shell it leaves).

**A dropped connection.** `kubectl exec` ends when the laptop sleeps or
the network changes. How the attach ended says which it was: `agent-view`
ends with status 0 when the view was left (its client went, or its window
closed) and with 3 when there is nothing to show, and kubectl gives its
status back; any other ending is a drop. A signal to the program itself
(its terminal closed, an interrupt while it waits) is a leave. Without
`--keep` a drop is an error. With `--keep` it attaches again after two
seconds, doubling to thirty, asking the dispatcher each time which session
the name reaches by then; a way that has not held for five minutes (every
attach since ended within five seconds) ends it with an error. With
`--keep` a refusal (3) is gone to again in the same way and within the
same five minutes: a pod that restarts cannot be reached for a while, then
has no tmux session, then not yet the session's window, and a window of
the owner's that keeps has to outlast all three (until 2026-11-30 a
refusal ended it at once, and five quick failures did, about half a minute:
a pod's restart ended every window that kept). Only attaching is done
again: the script that makes a pod for a kept conversation runs once. A
closed session that its pod says it cannot open again ("A session the
owner closed", below) is not gone to again at all: waiting does not
change that. So
`carman go --keep NAME` ends with 0 exactly when the session was left,
with 3 when there was nothing to go to for five minutes or the session
cannot be opened again, and with another status on an error; a cancelled
picker is 130.

**Why it failed stays on the screen.** When going to a session fails (no
such session, no view, a way that ended) and there is a terminal, the
program says so and waits for a key before it ends: a pane or a window
made for the command closes when it ends, and took the reason with it.
With no terminal it ends at once, with the same status.

**What a drop leaves in the pod.** The view's client there is not hung up
when the connection goes (seen from the owner's machine, 2026-11-27: the
kubectl killed, the client stayed attached, and its view with it). Two
things end it. The next attach from the same place to the same session
ends the client before it (`AGENT_ATTACH_ID`), as `agent-attach` does. And
for the case that no such attach ever comes (a laptop closed, another
terminal opened later), the far end says it is there: beside each attach
the program keeps a second `kubectl exec` with no terminal (`agent-view
--beat`) and writes it a line every twenty seconds; a view that asked for
this (`AGENT_VIEW_BEAT`) and has heard nothing for ninety seconds is ended
in the pod, with the reader the drop left waiting. When the program itself
leaves (its window was closed), it says so on the same channel, and the
view is ended at once (without that word a closed window's view lasted
the ninety seconds: seen from the owner's machine, 2026-11-27). Its client ends as a
drop does, so a program that is still there and keeps (`--keep`) attaches
again. The beat's process is in a process group of its own, and an
attach that a signal ended just before a signal reached the program is a
leave too: a terminal that goes hangs up its whole foreground group at
once when the program is not the session's leader (run under a shell,
seen from the owner's machine, 2026-11-28: the view stayed until the
silence ended it), and the bye has to outlive that. A view attached by hand, with no beat, lives until its client goes.

**A new session** (added 2026-11-27, when the owner retired the one
long-lived terminal he opened sessions from). `carman go --new NAME [--in
AGENT] [--dir DIR] [--model MODEL] [--keep]` opens a named session in a
standing agent's pod and goes to it.

- Which agent: the one `--in` names; with one standing agent, that one;
  with several and none named, the owner is asked on a terminal, and with
  no terminal it is refused with their names. The program knows them from
  the dispatcher's peers: an agent now says whether it is a standing one
  (`standing`, as its sessions already did), so that one with no session
  yet can be opened in. Its pod is the one its sessions were last seen in,
  or else the one pod of its StatefulSet (`agent-NAME-0`), as the chart
  names it and as `agent attach` has it.
- Where: `--dir` is a directory in the pod. With none it is the pod's
  `~/work`, where the pod's own tmux and its sessions start (`agent-open`
  with no directory means where it is run, and `kubectl exec` runs it
  nowhere in particular); one that is not absolute is under `~/work`. A
  directory that is not there is an error: nothing is made. `--model` is
  `agent-open --model`.
- How: `kubectl exec POD -- sh -c SCRIPT`, which runs `agent-open` there,
  so the session is remembered by the pod and opened again when it starts,
  like any other of its sessions. The name, the directory and the model
  are the script's arguments, never part of its text. It is `agent-open`
  as the pods have it, so a pod need not be restarted for a new image.
- A name that is taken is refused, and nothing is opened: when the
  dispatcher knows a running session of that agent and name, before
  anything is run; and in the pod, when the name is remembered there or
  has a window. It is not gone to instead: whoever asks for a new session
  names a directory and a model, and would be put in another conversation,
  somewhere else, with nothing to tell him so; the refusal says `carman go
  AGENT/NAME`, which is one command more. The check is before `agent-open`
  because `agent-open` with a remembered name gives it the new directory.
- Then it is gone to exactly as `carman go NAME` is: a view of its window
  (ADR 0071), with `--keep` if asked. Its id is not known yet, so the view
  is found by the window's name (`agent-view '' NAME`); after a drop
  `--keep` asks the dispatcher for the name, as it does for any session.
- The list is the dispatcher's, and the dispatcher learns of a session
  from its harness (its `SessionStart` hook). Until then, a second or so
  after it is opened, `carman go --list`, the picker and `carman go NAME`
  from another window do not know the new session; the window that opened
  it shows the harness starting. If the name was used in that pod before,
  the list shows that earlier session, not running, for that moment.
- A name used before, in the same directory: `agent-open` goes on with the
  latest conversation of that name there, as it does at a pod's restart.
  A new conversation is a new name.
- Ending a session for good is as before: `/exit` in it, then `exit` in
  the shell it leaves, which closes its window and makes the pod forget
  it; its conversation is kept. The usage text says so. A form of `carman
  go` for it is not built: forgetting alone (`agent-open --forget`) would
  leave the harness running and listed, and ending a harness from outside
  is `agent-open`'s to do first.

**The owner's views and his inbox** (added 2026-11-28: the owner wanted
what he read from a checkout with `scripts/deploy.sh CONTEXT dispatch ...`
in his own command, from any directory).

- `carman status [TASK-ID]`, `carman plan [--json]` and `carman queue` run
  the dispatcher's client (`dispatcher status`, `plan`, `priority list`)
  and give its words and its status as they are. The views are computed
  and worded in that client and are still growing, so the program neither
  copies nor parses them. Which client: `CARMAN_DISPATCHER`, else the one
  the package was built with (the Nix package builds its own in), else
  `dispatcher` on PATH.
- The queue is added to as well as read: `carman queue add 'WHAT' [--in
  PRIORITY] [--hard] [--model MODEL] [--first]` and `carman queue
  drop|first|again ID` are the client's `priority add|drop|first|again`
  (ADR 0077's list, which ADR 0079's runner works through). With no `--in`
  the item goes under the default priority, which the program asks the
  dispatcher for, since the dispatcher takes no item without one. Setting
  and removing priorities, and saying an item is begun or done, are not
  the program's: the first is rare and stays with the checkout, the second
  is the work's own word.
- As whom: the events and tasks that `status` and `plan` read are the
  owner's to read, and so is his inbox; the machine's token reads neither
  (ADR 0049), and that is not widened. The program takes the owner's token
  from the file `CARMAN_OWNER_TOKEN_FILE` names (ADR 0051 keeps it in a
  checkout's `.local/dispatcher-owner.token`), reads it when a command
  needs it, and hands it to the client by the environment, never a command
  line; it is in no shell's environment. `queue` is asked with the owner's
  token when there is one and with the machine's otherwise. `carman go`
  itself still needs only the machine's.
- `carman inbox` shows what is unread for the owner: each message's id,
  who sent it by what `carman go` takes, when, and its first three lines.
  `carman inbox --read` marks all of it read, `carman read ID...` the ones
  named.
- Going to a session marks read what that session sent the owner: he went
  to look. It is done as the attach begins, with the owner's token; with
  none nothing is marked, and the program says so when the session has
  something unread. Only that session's messages, by its id: an earlier
  session of the same name keeps its own.
- A session that can no longer be gone to is not in the list, so its
  unread messages are nobody's count there; they stay in the inbox, said
  to be from a session that is gone, until they are read. A session that
  is listed keeps its count until it is gone to or its messages are
  marked: nothing is marked read by age.

**Which sessions need him** (added 2026-11-29; the owner: "i do not know
which conversations actually need my attention"). A session that finishes
its turn and waits, its report being its last answer, sent him no message
and so showed nothing.

- A session needs him when it has unread messages for him, or when it is
  idle at a terminal and went idle after he last went to it (or he never
  did): it finished a turn he has not seen. The list says which: `idle,
  finished 07:25, not seen` (his clock; with the day when it is not
  today) against `idle, seen`. A line above the list says how many need
  him (`3 need you`); `--list --names` stays names only.
- The order: unread and idle, unread and working, finished and not seen,
  idle and seen, busy, not running.
- Two facts are new in the dispatcher. A session's record keeps when it
  went idle (kept while it stays idle, set again after a turn). A visit is
  an event, `session.visited`, recorded with the owner's token as marking
  read is (`POST /v1/sessions/ID/visited`); the machine's token cannot.
  Peers give both, for an idle session, to the owner and his machine.
- `carman go` records the visit as it attaches and again as it leaves, so
  that what the session finished while he was in it is seen. Without the
  owner's token it cannot, and says the list will go on saying not seen.
- Judged only where it means something: not a busy session, a headless
  run, or one not running. A session that went idle before the dispatcher
  kept when is judged by when it was last heard from. With a dispatcher
  that tells none of this, no session is judged and the list is as before.
- Marking read asks the dispatcher for the session's own unread messages
  (`/v1/inbox?from=session/ID`), and the inbox gives the latest 200. It
  gave the oldest 200 of everything unread, so going to a session behind
  that many older ones marked nothing and said nothing (seen on the
  owner's machine, 2026-11-29). A count that marking does not account for
  is said, and what could not be done is said again on leaving, since the
  view takes the screen at once.
- The count of unread messages is made in the query, per sender, over all
  of them. It was read from the owner's oldest 200 unread messages, so a
  session that wrote today counted for nothing behind 200 old ones.

**Only what is his to see** (added 2026-12-11; the owner: "carman top
shows 15, but most of those are marked mistakenly, such as subagents i
never meant to interact with"). A session finished and not seen was
marked whoever had opened it, so a standing agent's sessions its own
pod opened, which report to the session that opened them, counted as
waiting on him.

- A session needs him when it has unread messages for him (as before);
  when its harness put it off its model (ADR 0092, as before); or when
  it finished a turn he has not seen and that turn is his to see: he
  opened it (with his token or from his machine) or opened it again,
  went to it, or it is a conversation of his (ADR 0118).
- One another opened that he never went to (a session of an agent's
  pod, by its word; the dispatcher's, for a task another made) is listed
  among the idle ones, `idle, finished 21:40, not yours`, and not
  counted. The dispatcher says it, to the owner and his machine, as
  `not_his` on an idle session's peer (why: who opened it); the
  lifecycle clears it on his conversations. A client that is not told
  judges as before. Going to one without the owner's token records no
  visit, and `carman go` says the list goes on saying `not yours`.
- Where who opened it is not known (opened before openers were
  recorded, on 2026-12-05; nobody said; no longer on record) it is his:
  hiding a session of his is worse than one mark too many. Every session
  opened since is judged by its recorded opener.
- One open at his terminal now (a lifecycle session he is attached to)
  is not marked: he sees its turns as they finish. When he leaves, the
  visit is recorded as before.
- Reconstructed from the dispatcher's log at 21:50 the day it was
  asked: no session of a task another made was marked, a headless
  session never being judged. The fifteen were, at most, five of the
  assistant's sessions of 2026-12-08, each with an answer to him unread,
  and the ten idle sessions at a terminal in standing agents' pods and
  his conversation. Of those, only his conversation, while he is in it,
  leaves the count by this rule: the sessions opened before openers were
  recorded stay his. The assistant's answers go when he reads them.

**A live screen** (added 2026-11-29). `carman top` shows the installation
on one screen, read again every five seconds (`--every`), and changes
nothing: the sessions with those that need the owner marked; the
dispatcher's tasks and who is calling the model at the proxy; the queue;
the accounts held and each one's windows; the spend by agent; the pods
of the installation's namespace and of the sandbox (`CARMAN_SANDBOX`)
against their limits. One pane at a time under a line of what matters;
tab or 1 to 6 change the pane, enter on a session goes to it as `carman
go --keep` does and comes back on leaving, q leaves. `carman top --once`
prints every pane once, as text.

- It reads what the views read, as the owner: the dispatcher's API, the
  client's `plan --json` for the accounts' windows (the plan's arithmetic
  is the client's), and kubectl for the cluster. Nothing was added to the
  API. A part that cannot be had is said in its own pane.
- No library draws it: stty puts the terminal in raw mode and a few
  escape sequences draw. The module gains no dependency, and so the Nix
  packages' vendor hash does not change.
- Who is at the model is read from the meter's records of the last five
  minutes, by agent and model. The meter does not know a run's kind or
  effort, so those are shown for the dispatcher's tasks, from what each
  was given (`TASK_KIND`, `TASK_EFFORT`), and as unknown for a caller
  that is no task (a session, a trial's agent). A run's cost is known
  when it ends, so a running one shows its calls and output tokens.
- The spend is what runs that ended reported, in dollars, today and in
  seven days; beside it the output tokens at the proxy, from its latest
  thousand records, which the pane says when they reach back less than
  seven days. Under it, the runs of seven days by the model each ended
  on, its effort and its kind, as `dispatcher status` groups them.

## Tried

In a standing agent's pod, with two trial sessions and a tmux server of
its own standing for the owner's: two views showed the two windows at
once, each sized by its own client (80x20 beside 110x30); shift+tab,
escape, vim's keys and the pod tmux's own prefix all reached the harness;
`main` kept its status line and prefix; closing a session's window ended
its view with status 0; closing the outer window removed the view. Not
tried here: `kubectl exec` from outside (the pod has no rights to exec),
the wheel and the clipboard in a real terminal, and a real drop.

`--new`, in a standing agent's pod, with a kubectl that runs there what
follows `--` and a tmux server of its own standing for the owner's
terminal: a session opened under a new name, in a directory under `~/work`
and on a named model, was remembered by the pod with both, shown in the
view at its prompt, and listed by the dispatcher 0.8 seconds after the
command was started; the same name again was refused, with nothing
changed; `/exit` and then `exit` ended the program with status 0, closed
the window and made the pod forget the name; closing the outer terminal
left the session running and removed its view. Not tried: through a real
`kubectl exec`.

## A kept conversation that is open (2026-11-30)

A fault, seen from the owner's machine: a job's kept conversation that was
open in its pod could not be gone to. The dispatcher lists the session
there as running at a terminal, and the program went to it as to a
standing agent's session, with `agent-view ID NAME`; that pod has no
window by the session's name and, as seen there, no record of its
harness, so the view ended with 3 and the owner's pane closed with it.

Two ways to mend it. The pod's side: `agent-resume` records the harness
and names the window, so that a view finds it. Or this program's:
it attaches there with `agent-attach`, as `scripts/deploy.sh CONTEXT agent
resume ID` does. The second is taken. It is the smaller, one case in what
is run; it mends the pods that are open now, which hold the conversations
the owner wants back, and the first only those made after; and that pod's
tmux session holds one window, so a view of one window among several has
nothing to add. What it gives up is the view's beat: a client a dropped
connection leaves in such a pod stays until the next attach from the same
place ends it, as with the script.

A kept conversation the dispatcher knows no running session of may be
open all the same (its harness was left and its shell not, or its session
never told the dispatcher of itself). The cluster is asked: a pod that is
not ended and carries the conversation's id as its label `conversation`
is attached to, and nothing else is made. Only with none is the checkout's
script run.

**Tried** in the sandbox, with a real `kubectl exec`, on a pod from the
agent image that ran this checkout's `agent-resume --hold` on a made-up
conversation (the harness found no such conversation and ended, leaving
the shell: no model was asked), a tmux server standing for the owner's
terminal and a stand-in for the dispatcher's list. `agent-view` there
ended with 3, as the owner saw. `carman go` to the session listed as
running attached to the pod's tmux session, what was typed arrived, and
detaching ended it with 0 and left no client. Listed as a kept
conversation that does not run, with no checkout named: the same pod was
attached to and no pod was made. Leaving the pod's shell under `--keep`
ended with 0 and the pod ended. A view under `--keep` whose pod was
deleted and made again under the same name: the drop, then "no tmux
session yet" for the 36 seconds the pod took to set up, then no such
window, each gone to again; the view came back at the next try after the
window was opened, a minute after the pod was deleted. In a window made for the command, a view that could
not be opened left its reason on the screen until a key was pressed, and
a name that is no session too; with no terminal it ended at once with 3.
Not tried: from the owner's machine, on a pod a real resume made, with a
harness in its conversation.

## A session the owner closed (2026-12-01)

A fault, seen from the owner's machine: a standing agent's session he had
closed could not be gone to. He had left its harness and then the shell
after it, which closes its window and makes the pod forget its name
(`agent-open --forget`). The list said it was not running, and going to it
ran `agent-view ID NAME`, which finds no window and can open again only
what the pod remembers: it ended with 3, and with `--keep` that was tried
for five minutes.

Going to such a session now opens it again where it lived, and then shows
it, in one step. Before the view of a standing agent's session that the
dispatcher says is not running, the program runs a script in the pod, with
the conversation's id and the session's name as its arguments (never in
its text), by a `kubectl exec` with no terminal:

- A window of that name is there (the harness was left and its shell was
  not), or the session's harness runs after all: nothing is done, and the
  view shows it as before (`agent-view` opens the harness again in a window
  that only an idle shell is left in, when the pod remembers the name).
- Otherwise `agent-open NAME DIR ID`: a window of that name, the harness on
  that conversation, and the pod remembers the session again, so it comes
  back after a restart. It is started as any session of that pod is: the
  pod's model, the agent's effort and its permission mode. A model the
  session had been opened with (`--model`) went when the pod forgot the
  name, and is not looked for.

DIR is read from the conversation. The dispatcher's record of a session
has the directory too, but does not give it to whoever lists the sessions,
and the conversation is the one thing that has to be in the pod anyway:
each of its records says the directory it was written in (`cwd`), and the
one the conversation's folder is named for is where the harness finds the
conversation again. The folder's name alone does not give the directory
back (every character that is no letter or digit is a dash in it), so it
is used only to choose among the directories the records say. When none
of them fits, or the directory is gone, the session is not opened and the
owner is told how to do it by hand; it is never opened somewhere the
harness would start a new conversation under the old name.

Only where the conversation lived: the script runs in the pod the
dispatcher last saw the session in, and opens only a conversation that
pod's home holds. A job's kept conversation is not a standing agent's and
keeps its own way (above, and ADR 0040). And only by the owner going to
it: a message for a closed session opens nothing, as before, and closing
means what it meant.

**Never a second harness on one conversation.** The dispatcher has to say
the session is not running, and the pod has to agree: no window of the
name, no live process under the session's harness record (ADR 0053), and
no harness started on that conversation's id. One found with no window to
show is refused, not doubled. The pod's own opening of its remembered
sessions at its start is waited for. Two terminals that go to one closed
session at the same moment take turns in the pod (a lock), so the second
finds the window the first made and both are shown the one session.

**What the script ends with.** 0 when there is something to show; 3 while
the pod is still starting (no tmux session yet), which `--keep` waits
out; 6 when the session cannot be opened again there (no such
conversation in that home, no directory, a harness that has it open
elsewhere, `agent-open` failing), which is said with the reason and never
tried again. A refusal by the view itself (3) is still waited out with
`--keep`, because waiting can change it: a session the dispatcher still
takes for running, whose window is gone, is found to have ended by the
pod's watcher within a minute, and is then opened again as above.

**The list** says of such a session `closed, opens again when gone to`,
where it said `not running`: it is not a session that is idle, and not
one that cannot be gone to.

Nothing in the pod changes: the script is the program's, and uses the
`agent-open` and `agent-view` the image has.

**Tried** in a standing agent's pod, with the image's own `agent-open`
and `agent-view`, a kubectl that runs there what follows `--`, a tmux
server of its own standing for the owner's terminal, and the real
dispatcher. A session opened in a directory with a dot and a dash in its
name, given one turn, its harness left and then its shell: no window, the
name forgotten, the list saying closed; `agent-view` alone ended with 3,
as the owner saw. `carman go NAME` then said in one line that it was
opening the conversation again, and within three seconds the view showed
the harness on the same conversation, under the same id, in that
directory; the pod remembered the name again. From two terminals at the
same moment: one window, one harness, both shown it, the second saying
its window was there. With only the harness left: the window stayed, and
the view opened the harness again in it. With the conversation moved out
of the home and `--keep`: refused once, with the reason, and ended at
once. Not tried: through a real `kubectl exec` from the owner's machine,
and at a pod's restart.

## Consequences

- The owner needs kubectl with rights to exec into agents' pods, which he
  has; the program holds no credential beyond the dispatcher's token.
- What the owner's tmux does with it (a window for each session running
  `carman go --keep NAME`, a key for the picker) is the machine's
  configuration, not this repository's.
- Copying text: selection with the mouse is tmux's in the pod (the view
  has the mouse); it reaches the owner's clipboard as the pod's tmux
  configuration sends it (OSC 52), as in `agent attach` today.
- Notices are unchanged: a link from a notice to a session waits for the
  channel it would be sent through.
