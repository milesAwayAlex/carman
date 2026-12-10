# new-notice-readers: Agents the owner names read the words of what he was told

Status: Proposed (2026-12-10). Adds to ADR 0051 (agents named as readers,
2026-11-28) and ADR 0096 (every notice is recorded); changes neither for
an agent not named here. Ships with nobody named.

## Context

The owner, 2026-12-10, to the platform's directing session (the
director, ADR 0119): "you having to ask for those messages is wrong. you
should be able to read the messages sent to me, at least from the
dispatcher if not from slack itself. it's crucial for our ability to
built a sustainable notification system."

Two things stood in the way.

**A reader could not read from its lifecycle pods.** The installation
names the director among `dispatcher.readers`, yet `dispatcher notices`
and `dispatcher status` in its attended pod were refused (403 on `GET
/v1/events`). The dispatcher knew the caller well enough; the client did
not show it. A pod of the session lifecycle (ADR 0099: a start, an
attach) is made from the agent's job template, which sets
`DISPATCHER_TOKEN` to the token all agents share, for a run's own
records (ADR 0043). The client read with `DISPATCHER_TOKEN` wherever it
was set, and fell back to the pod's own token only where it was not: in
a standing pod, so a reader read from there and nowhere else. The shared
token names no agent, so the dispatcher could not count it as a reader.
That was a fault, not a decision, and is mended here beside this record:
the reading commands (`status`, `log`, `plan`, `limits`, `notices`,
`usage`) show the pod's own token wherever the pod has one. No pod is
given the owner's token (ADR 0051), so nothing that read as the owner
reads as an agent now; where a command is run as the owner beside a pod's
token, `DISPATCHER_IDENTITY=/dev/null` already says so (`scripts/deploy.sh
CONTEXT dispatch`, `carman`).

**A reader does not read the words of others' notices.** ADR 0096 lets a
reader see every record of a notice, with who raised it and why, and the
words only of its own agent's notices and of the dispatcher's about its
own log. A notice of a message is that message's words, and ADR 0051
withholds a message's words from a reader that is neither party. So the
director sees that the owner was told something by the builder, the
dispatcher or a job, and not what: to improve how the owner is notified,
it has to ask him, or a session on his machine, for each text.

## Decision

**A second list, `dispatcher.noticeReaders`, empty as shipped.** An agent
named in it, which must also be in `dispatcher.readers` (the chart fails
the render otherwise, and the dispatcher counts one that is not as
nothing), reads in the log, by its pod's own token:

- every record of a notice to the owner whole, words included:
  `notice.sent` and `notice.withheld` (title, text, as they went after
  ADR 0048's check), `notice.called` (title, text, link) by whoever
  called `notify-owner`;
- the event behind each: for a notice of a message, the `message.sent`
  to the owner whole, body included, the dispatcher's own messages
  among them. The other events a notice is of (a job's end, a miss, a
  model switch, a task's end, the disk, a sandbox's owner) a reader
  already reads whole.

**A notice's task carries its words too**, and is held to the same rule.
The task that sends a notice (`notice/EVENT`) has the title and text in
its payload (`TASK_TITLE`, `TASK_TEXT`), and `GET /v1/tasks` showed them
to every reader, past ADR 0096's withholding in the record. A reader not
named here now sees them withheld there, its own agent's notices too
(it reads those in the log); the owner and a named notice reader see
them as they are.

Not more: a message the owner sent, one between others, one to the owner
that was refused or is still timed keep their words withheld as for any
reader. `dispatcher message ID` stays the parties' door (it would show the
owner's answers too); the message's words are read in the log
(`dispatcher log --type message.sent`). It reads and nothing else, as any
reader.

The owner adds the director:

```yaml
dispatcher:
  readers: [platform, director]
  noticeReaders: [director]
```

**What this exposes.** The words of everything the owner is told through
the dispatcher become readable to the agents named, and so to every
session of theirs and whatever those sessions read, keep or pass on:

- other agents' messages to the owner, whole: a builder's report, the
  dreamer's questions, a lead's request, with whatever those carry of
  the work (paths, excerpts of logs, a person's words a session quoted,
  findings about systems it worked on);
- the texts of `notify-owner` calls by any agent or job, with their
  links;
- the dispatcher's own messages to the owner, and the text of a notice
  withheld (ADR 0048) or replaced (ADR 0096: a replaced notice's record
  carries the replacement, and the event it is about keeps the words, so
  a named agent reads the words that were kept off the channel when that
  event is a message to the owner).

What no reader reads stays so: the owner's own messages to others, and
messages between agents and sessions. Credential-shaped words are already
kept out of a notice's record (ADR 0096); words in a message body are not
checked, and a named agent reads them as they were written.

**Why it is the owner's choice.** ADR 0051 withheld message words from
readers so that naming an agent a reader would not make it a reader of
everybody's correspondence with the owner; that holds for every reader
not named here. Whether one agent may read all of it is a judgment on
that agent (how far its sessions are trusted, what it does with what it
reads, whether its own transcripts are kept where others read them), not
an engineering default, so the chart ships the list empty and the
dispatcher widens nothing by itself. An agent that is kept from messages
on purpose (the surveyor, ADR 0058) is not to be named, as for readers.

**Slack is out of scope.** This reads what the dispatcher recorded of
what it handed to the notice channel and what agents' `notify-owner`
calls said, not the channel itself: not what the channel delivered, not
the owner's replies there, not anything else in the owner's Slack.
Reading Slack itself goes through a credential for it that the egress
proxy keeps for the agents its entry names (ADR 0031, ADR 0085), not
through the dispatcher; whether the director is to be one of them is
another decision, not made here.

## Consequences

- With the director named, `dispatcher notices --json` and `dispatcher
  log --type notice.sent|notice.called|message.sent` in any of its pods
  show the words, and it can see how the owner is told without asking
  him.
- Every pod of a reader reads alike: standing, lifecycle start and
  attach. `cmd/dispatcher` (`TestAReaderReadsFromEachOfItsPods`) fails
  without the client's change: a reader's lifecycle pods, which have the
  shared token beside their own, were refused.
- `internal/dispatch/api` (`TestNoticeReadersReadWhatTheOwnerWasTold`):
  a named notice reader reads the words of notices of all three kinds and
  of messages to the owner, not of a message from the owner, between
  others or still timed; a reader not named reads as before, and no
  longer reads a notice's words in its task; a name not among the
  readers reads nothing.
- A named agent's transcripts and memory may now hold other agents'
  words to the owner. Memory refuses credential-shaped words; the rest is
  as trusted as the agent named.
- Taking an agent out of the list stops its reading at the next deploy;
  what it read before stays where it put it.
