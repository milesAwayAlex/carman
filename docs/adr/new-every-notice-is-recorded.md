# new-every-notice-is-recorded: Every notice to the owner is recorded, with who raised it and why

Status: Proposed (2026-12-06). Adds to ADR 0036, ADR 0043 and ADR 0088;
changes no decision of theirs but when the owner is told an account rests.

## Context

The owner got a notice that the platform's directing session could not
trace: the meter's line that an account "was refused by the API ... the
sessions bound to it move to another account". The usage reading had
asked that account by name, the API refused it, and no session was bound
there. Three things stood in the way of finding that out:

- The dispatcher's own notices are messages from `dispatcher` to the
  owner. An agent that reads the log sees the message's event with its
  words withheld, and `dispatcher message ID` refuses it, the message
  being neither from nor to that agent. Nothing said what made the
  dispatcher send it.
- A call of the installation's `notify-owner` made by an agent or a job
  itself (an agent's session, `run-routine`, `backup-state`) records
  nothing in the dispatcher at all.
- The account-rested line did not say what found the rest, nor whether
  any session was bound; for a reading that found it with nothing bound,
  there was nothing for the owner to do.

The owner said the gaps in what is recorded matter more than the refusal.

## Decision

**Every notice the dispatcher gives is recorded.** One handed on to the
notice task is `notice.sent`; one withheld stays `notice.withheld`. Both
carry the notice's words as they went (after the check of ADR 0048), the
type of the event it is about, who raised it (`raised_by`: the sender of a
message to the owner, or `dispatcher`) and the event behind it
(`because`). A message the dispatcher sends of its own names the event
that made it send it, on the message itself (`because`: the meter's
`model.binding`, a `client.refused`, a `message.waited`, a `session.cut`),
and the record of its notice carries that.

**Every call of `notify-owner` is recorded.** The agent image has a
wrapper of the installation's command (`deploy/agent/notify-owner`, put
first on the PATH by `agent-env` where the installation has one). It runs
the installation's command, then records the call through the
dispatcher's client (`dispatcher notice`, `POST /v1/notices`) as
`notice.called`: the words, the caller as its token says (an agent's pod,
the owner's machine, the backup job by its role's token), the session
where the dispatcher knows it as the caller's (else as claimed), the task
the caller said (`TASK_ID`), and the command's exit code. It fails open:
a dispatcher not reached holds back no notice, and the installation's exit
code is returned. The dispatcher's own notice task is not recorded twice.
Words that look like a credential are not kept in the log. The backup job
did not have the installation's commands on its PATH (it does not source
`agent-env`); it now runs the command from where it is mounted.

**`notice.*` is the dispatcher's to write**, through these two ways; an
agent cannot emit such an event through the log's door. Agents named as
readers of the log (`dispatcher.readers`) read the records whole
(`dispatcher notices`, or `dispatcher log --type notice.sent`); the words
of messages between others, the owner's replies among them, stay withheld
as before. A notice of a message carries its first line, which went to
the notice channel already and is not more private than the log.

**The account-rested notice names its trigger.** The meter's event of a
rest says what found it (`asked_by`, the session whose request was
refused, or `reading`, the usage reading asking the account by name, with
its agent) and how many sessions were bound to the account then, of those
the limit binds (`bound`). The owner's line says both. A refusal (not an
answer on extra usage, which is paid for) found by the reading with no
session bound is recorded and not told: nothing moves, and the event in
the log is the record. Found by a session, or with sessions bound, it is
told as before.

## Consequences

- Whoever traces a notice reads `dispatcher notices`: one line each, the
  time, sent, withheld, replaced or called, who raised it and on what.
- An installation's own `notify-owner` needs no change to be recorded. A
  command of the same name that an agent calls by its full path, or a
  pod that does not source `agent-env`, goes around the wrapper.
- With the dispatcher's database outside the cluster the backup job has
  no backup token, and its call is not recorded (the notice still goes).
- A notice the owner did not get because a reading found a rest with
  nothing bound may still be wanted later; the event is in the log, and
  `dispatcher account` shows the rest.
