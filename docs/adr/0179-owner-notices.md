# 0179: Owner notices use the installed client

Status: Proposed (2026-12-23). Extends ADR 0162 to the other notices.

## Context

An ask for more already gave the owner a command to run from any directory.
A message still asked for a checkout to read it, and a failed Job named
three commands, one of which stopped working once the cluster deleted
the Job. A routine's questions could even offer a reply when the run
said it had no conversation to resume.

## Decision

With `dispatcher.notices.shortAnswers` on, a notice gives one way to see
the detail and, where applicable, one way to answer. An ask keeps its two
choices. A lifecycle or interactive cluster session leads with
`carman go PREFIX`. For a message from elsewhere, `carman show ID` reads all of it, including a
message already marked read. `carman read` still only marks messages read.
`carman reply ID 'TEXT'` sends the text as the owner. The dispatcher
resolves the sender of the original message. Its own messages and a
routine's questions without a session offer no reply.

A Job failure names `carman why NUMBER`. The number is the sequence of
the Job's end record in the dispatcher's log. The client checks that the
record it got has that number, so a gap cannot show another Job's log.
Other events can use the same command. For a series, `carman why TYPE`
shows its ten most recent records. The detail stays off the notice
channel. For a lifecycle task, maintenance window, notices and suggested
improvements, `carman show` asks the existing dispatcher client for its
read-only view. These commands require the owner's file, as the inbox does.
There is no new endpoint or permission.

The first harness gives its session id in its result. For a job,
`cmem routine` passes the id of the first attempt that asked to
`run-routine`, which checks for that transcript through the projects link. A search by modification
time skipped the link, and following it could pick another run's file.
An attempt on Codex supplies no such id. A lifecycle session keeps its
own id on either harness.

## Consequences

Install the rebuilt owner client before enabling these notices. A kept
job conversation that needs a new pod still needs `CARMAN_CHECKOUT` for
`go`. A direct job notice outside dispatcher messaging has no message
id. It uses `carman why pod/NAME` to read the report while the pod is
kept, with the owner's usual cluster access.
Job messages use `show` and `reply`, which need no checkout. Installations
without the client can set `shortAnswers: false` to keep the checkout and
cluster commands. Removing resources, changing credentials and forcing a
promotion remain separate operator actions.
