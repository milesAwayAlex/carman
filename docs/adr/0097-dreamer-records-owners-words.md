# 0097: The dreamer records the owner's words, in a conversation the dispatcher records him as opening

Status: Accepted (2026-12-06, the owner: "take the ADR, i don't want to read it, we'll test it in practice"). Widens ADR 0014's rule that only the laptop
cites a person, for the dreamer, in one case; once accepted, ADR 0014's
status line says so. Changes two rules of ADR 0091 (proposed) on whose
word a start takes. The owner, after the dreamer told him it could not
record his answer: "dreamer/consolidate complained of missing tools, please
fix it".

## Context

The owner resumed a conversation of the dreamer's
(`scripts/deploy.sh agent resume`) and answered the two questions of its
report. To one, that a flagged entry was right again ("now it's back on.
the accounts are switched automatically now"), the dreamer answered that
memory held no entry saying so and that it could not write one that cites
him. It was right: the consolidation role can add, supersede, retire and
relabel in a run, citing only episodes and the entries it draws from
(`--from`); it may not cite a person (ADR 0014, ADR 0018), and `POST
/v1/notes` was not open to it at all. So the owner's word, said at the
keyboard to the agent that keeps memory, could not be kept, and the
dreamer told him to find another session to say it to.

The rule has its reason: in a scheduled run nobody is at the dreamer's
keyboard, and a role that could cite a person there could put words in
anybody's mouth. But a conversation the owner opened himself is the case
ADR 0014 names: a person is present.

Memory cannot tell those conversations apart: every dreamer pod, the
nightly run's and a resume's, holds the same memory token. The dispatcher
can. It knows each pod by a token the cluster makes for it (ADR 0045),
and records who opened each start of each session, by the opener's own
token: the owner's word is the owner's (ADR 0091).

## Decision

**The dreamer may note the owner's words, citing him, in a conversation
whose present start the dispatcher records the owner as opening, running
in the pod that asks.** Nowhere else.

- `POST /v1/notes` is open to the consolidation role for that one note:
  with `--human NAME`, his words quoted in `--evidence`, and the
  conversation named. A note of the role's own observation is refused: it
  changes entries in a run.
- **A start is the owner's only where it is his.** Two rules of ADR 0091
  change, since a word said by session id was taken by the first start of
  that id from any pod of the agent (found in review: a run the dispatcher
  started for a message to `session/ID`, taking the conversation up within
  five minutes of the owner's word, took his word, and his own resume pod
  then had "nobody said"):
  - a start in the pod of a Job the dispatcher started for a task (the
    pod's name bears the task out, as ADR 0091 checks) is the
    dispatcher's, for that task, whatever word waits;
  - an opener may name the pod it opens in, or the Job whose pod it is
    (`dispatcher opening --in POD-OR-JOB`); such a word is for a start in
    that pod only, once, and is taken there whatever started elsewhere
    since. `scripts/deploy.sh agent resume` names the Job it makes.
- The role's `cmem note --human` sends, besides the memory token, the
  pod's own token for the dispatcher (`X-Dispatcher-Identity`, read from
  `/var/run/secrets/dispatcher/token` or `DISPATCHER_IDENTITY`) and the
  conversation it is typed in (`CMEM_SESSION_ID`, else the dispatcher's
  hook's `DISPATCHER_SESSION`, else the harness's
  `CLAUDE_CODE_SESSION_ID`). Only the dreamer's pods (`AGENT_NAME=dreamer`)
  send the token: an interactive agent on the laptop's role cites a person
  without it, and its token, which acts as its pod at the dispatcher, does
  not go where it is not used. Through the relay (ADR 0024) the binary sends
  the token as a header of `/v1/cli`, for that command only, and the
  service hands it to the command it runs; a setting cannot stand in for
  it.
- Memory asks the dispatcher (`CMEM_DISPATCHER_URL`), with the pod's
  token: `GET /v1/whoami?session=ID`. The dispatcher answers for a session
  of the asking pod only (its record names that pod's UID; the owner may
  ask of any): who opened its present start (who opened it again last,
  else who first opened it), how and when, and whether it runs now (not
  ended, not closed). Memory takes the note when the pod is the dreamer's,
  the session runs, and the opener is `owner`; otherwise it refuses and
  says why, naming who the dispatcher records as the opener.
- The note is an entry by the dreamer (`created_by: dreamer`), sourced
  from the person named and an episode: his words as quoted, and a line
  naming the conversation, how he opened it and when, as the dispatcher
  records it. Not where from: the machine's name the resume says stays in
  the dispatcher's log, not in an entry every session is shown.
  `--replaces`, `--amends` and `--adds-to` work as for any note; the
  pointer an `--amends` or `--adds-to` note leaves (`POST
  /v1/entries/ID/flag` with a relation and a note) is open to the role
  under the same check, and no other flag is.
- The token is passed to the dispatcher and kept nowhere: not in the
  library, not in memory's log.
- `scripts/deploy.sh agent resume` says when the dispatcher could not be
  told that the owner opens the conversation (it was silent before), since
  his words there then cannot be recorded as his.
- The routines (`routines/consolidate.md`, `routines/distill.md`) say how,
  and that a scheduled run or a run for a message puts it in its report
  instead.

Not chosen:

- A second memory token for resumed pods: the resume pod is made from the
  dreamer's CronJob's template, so the deploy script would have to put a
  credential on the cluster for it, and the trust would be "whoever can
  make a pod here", not the owner's word.
- Memory reviewing the pod's token with the cluster itself: it would need
  the cluster's keys and the pod's record, and would still have to ask the
  dispatcher who opened the session.
- The cmem client asking the dispatcher and passing on the answer: memory
  would then trust what the pod says about itself.
- Runs for the owner's message (`dispatch reply` to the dreamer's
  questions, ADR 0070). The opener there is the dispatcher, for a task; the
  task names the message and its sender. It could count, but a run for a
  message may take others' messages into the same run (ADR 0083's
  writers), and a headless run's model would have to tell whose words are
  whose. Not built: there the dreamer reports, and the owner resumes the
  conversation to say it.
- Sessions of other agents that are not the laptop's role. Interactive
  agents have the laptop's token where a person drives them (ADR 0034);
  the same check could later let a worker cite the owner in a session he
  opened. Not built.

## Consequences

- The 2026-12-05 resume left no record of the owner's opening: the
  dispatcher's log holds no `session.opening` for it, and the session's
  record says "nobody said" for that start. The deploy script's call had
  failed without a word. Under this decision that conversation would still
  be refused; a resume made with this checkout says when the dispatcher was
  not told.
- A name in `--human` is the dreamer's word, as the laptop's is (ADR 0014):
  the owner is the one known to be present, not which name is his.
- Anything in the dreamer's pod may run `cmem note --human` while the
  owner's conversation runs there; the pod runs only that conversation's
  harness and its commands.
- The episode's origin is `worker`, as for every caller that is not the
  laptop (memory knows two origins); the entry's `created_by: dreamer` and
  the episode's line say whose it is.
- A resume from a checkout before this one names no Job: its word is taken
  by the next start of the conversation that is not a dispatcher's Job, as
  before.
- Memory now depends on the dispatcher for this one case; with no
  dispatcher, or when it cannot be reached, the dreamer cites nobody, as
  before.
- The network: memory's pod reaches the dispatcher within the namespace;
  no policy holds memory's pod to named destinations.
- Checked: `internal/server/owner_test.go` (a conversation the owner
  resumed; a scheduled run, a run for a message, a harness started by hand,
  an ended conversation, one named from another pod, another agent's pod,
  no pod token, a token the dispatcher does not know, no conversation, his
  words not quoted, a note of the role's own, a worker, no dispatcher
  configured; the pointer of an `--amends` note and a plain flag; the token
  not in the library; the dispatcher's answer read field by field);
  `internal/cli/owner_test.go` (the token and the conversation sent through
  the relay and from the machine itself, for that command alone, not as a
  setting); `internal/dispatch/pgxdispatch/opening_test.go`,
  `TestR2ASessionsPodAsksWhoOpenedItsStart` (a job's start, the owner's
  resume asked from its pod, who is not told, ended, started again by
  nobody's word, closed) and `TestR2ARunForAMessageTakesNoOwnersWord` (a
  run for a message after the owner's word, with and without a Job named;
  his resume pod after it; a pod the word does not name; once; a name that
  is none); the CLI test also checks a laptop-role pod sends no token; `scripts/test.sh` (the chart tells memory where
  the dispatcher is only where there is one).
- Not tried: on an installation, with a real resumed conversation.
