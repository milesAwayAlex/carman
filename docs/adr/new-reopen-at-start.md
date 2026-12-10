# new-reopen-at-start: A standing agent's pod opens again, at its start, the sessions that were open when its last pod went, a few at a time

Status: Proposed (2026-12-10)

## Context

A standing agent's pod (ADR 0034) opened at its start the sessions it
remembered (`agent-open --all`): those opened with `agent-open` and not
forgotten since, from a list in its home. A deploy that restarted two
standing pods left their tmux with none of the sessions that had been in
them, and the owner found and opened each again by hand.

The pod's list is not the only record of what was open, and not the best:

- A session started in the pod another way (a harness started by hand in
  a window, `claude --name`, a conversation brought from elsewhere) is not
  on it, though the dispatcher knows it ran there, by name, with its
  conversation, its directory and the model it started on (ADR 0045, 0091,
  0092).
- The list says what was opened, not what was open: it cannot tell a
  session that went with its pod from one whose harness had been left.
- Every entry was opened at once: a pod with many sessions started every
  harness together, each with its servers, in a pod bounded in memory.

## Decision

**The dispatcher says which.** A new call for a standing agent's pod alone,
with the pod's own token, `GET /v1/attend/reopen`, answers with the
sessions of the pod's agent that reported from a pod of this pod's name,
other than this pod, and went with it: of each name only the latest
session, and that one only if

- it was busy or idle when its pod went: not yet found ended, or ended by
  the dispatcher because its pod had gone. That end now says what the
  session was (`went_with_pod` on its record); an end recorded before
  that is known by its reason ("its pod NAME has gone"), and counted as
  idle;
- nobody closed or forgot it since (`agent-open --close`, `--forget`,
  leaving its window, `carman go --close`: ADR 0091); those names are
  listed as closed;
- it did not end of itself before (its `SessionEnd`, or the watcher
  finding its harness gone: ADR 0053); those names are listed as ended.

A name that runs, or ran, in the asking pod is left out: it is open
already. The answer is in the order to open them: busy ones first (a turn
was cut), then the most recently at work (when it last went idle, or
started). Each comes with its conversation's id, its directory and the
model it last started on. The owner, the owner's machine and another
agent's pod are refused; a pod is told only of its own agent.

**The pod opens them, a few at a time.** `agent-session` runs `agent-open
--start` beside the rest of its start (the watcher and the pod's loop do
not wait for it), which runs `dispatcher reopen`:

1. It asks the dispatcher, waiting up to two minutes for one that does not
   answer (a deploy may restart it beside the pod); one that refuses, or
   does not know the call (a dispatcher from before this), is not waited
   for. Without an answer it opens what the pod remembers, as before.
2. It opens first the dispatcher's sessions, in its order; then those the
   pod remembers that the dispatcher did not name, in the list's order,
   but not one the dispatcher says was closed. A remembered session whose
   latest session ended of itself is opened, as `agent-open --all` did.
3. Each on its conversation, from the directory the conversation's folder
   is named for (the one remembered, the one last reported, or one its
   records name: the harness finds a conversation again only from there;
   the same rule as `carman go` opening a closed session). One the pod
   remembers whose conversation is not in its home is opened by its name,
   as before; one it does not remember is not opened.
4. On the model it last started on, given for that start alone (the
   session's own model in the pod, where it was opened with one, goes
   first): a later opening follows the definition again.
5. At most `agent.reopen.atOnce` (three) whose harness has not yet started:
   the next is opened as one's `SessionStart` hook has recorded its harness
   (ADR 0053), or after ninety seconds, whichever is first; one known only
   by its name is given the ninety seconds.
6. Each through `agent-open --start-one NAME DIR ID MODEL`, which says to
   the dispatcher, before the window is made, that the pod's start opens
   it, and why ("it was busy when the last pod went", "remembered in the
   pod"): the session's record says it was opened again by the pod's start
   (ADR 0091). It is remembered in the pod from then on. A window of its
   name already there (`carman go` or the watcher was first) is left as it
   is; they take turns at `carman go`'s lock.

A session whose directory is gone, whose conversation is not in the pod's
home and that the pod does not remember, or whose conversation names no
directory it can be opened from, is not opened, and listed with why at the
end of what the start says: in the pod's log and `/tmp/agent-reopen.log`.

**A value to turn it off.** `agent.reopen.atStart` (true as shipped) and
`agent.reopen.atOnce` (3), given to every standing pod as
`AGENT_REOPEN_AT_START` and `AGENT_REOPEN_AT_ONCE`. Off, the pod's start
opens no session at all; a person opens them (`carman go`, `agent-open`),
or the watcher does for a message (ADR 0053).

## Consequences

- A deploy, a node's restart or an eviction that replaces a standing pod
  no longer leaves its sessions closed: each is back in its window, on
  its conversation, within a few minutes for a pod with many.
- A session closed on purpose stays closed; one whose harness was left
  but whose window was not stays as the pod's list had it.
- The first start after this is deployed: a session ended for its pod's
  going before the dispatcher recorded what it was is opened as idle, by
  the reason of its end; one whose pod went while the dispatcher was not
  running is still busy or idle on its record, and opened.
- Opened sessions resume a conversation, and so a model's prompt cache is
  written again for each, at the account's cost, when nobody may come to
  them for hours. That is the price of finding them open; turning it off
  is the value above.
- What was not opened is in the pod's log, not yet on the session's record
  nor in `carman go --list`.
- Checked: `internal/dispatch/pgxdispatch/reopen_test.go` (which sessions,
  the latest of a name, busy first, before and after the dispatcher found
  the old pod gone, an end from before the record said it, closed and
  ended ones, a name opened in the new pod, refused callers, another
  agent's pod of the same name); `cmd/dispatcher/reopen_test.go` (the plan:
  order, directory from the conversation's folder, model, the pod's own
  sessions, closed and gone ones; the bound, with a clock; the command
  against a stand-in dispatcher and agent-open);
  `internal/chartcheck/reopen_test.go` (the values); `scripts/test.sh`
  (`agent-open --start-one` and `--start` against a fake tmux and
  dispatcher).
- Not tried: in a pod on an installation, with real harnesses.
