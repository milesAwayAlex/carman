# 0182: Codex's subagents of the second form are held and gated

Status: Proposed (2026-12-23). Adds to ADR 0148: to decision 7 (the gate on
background work, slice B3b) and decision 9, condition 2 (every tool the
release offers is in the seam's table). Where ADR 0148 says that
multi_agent v2 is off by default and pinned off by the image, this record
corrects it.

## Context

Codex 0.177.4 has two forms of subagents for the models it lists. Which
one a new session has is decided by the model's own entry in the model
list (`multi_agent_version`), unless agents are switched off whole:
`multi_agent_v2 = false` in `config.toml` only means that v2 is not forced
on a model that does not name it. A resumed conversation keeps the form it
began with, whatever model goes on with it, so both forms stay in use. The
newer models name v2, and a tier may name such a model (`gpt-6.3-astra`).
A session on one found:

- **its subagent tools refused**, under any deny rule: the hook refuses a
  tool that the seam's table does not name, and the table named v1's
  alone. The refusal was safe, and it left the model without subagents;
- **a gate that would not have seen them**, had they only been named: it
  read v1's marks in the session's own file. So the names and the gate
  come together here, never the names alone.

`scripts/test.sh` asks the pinned release for its tools so that this cannot
happen unseen, and it did, for five reasons, each of which hid tools:

1. the stand-in's model list was made up: one kind of entry, in the form of
   v1. The release decides what it offers by the entry;
2. one model was asked;
3. for the newer models Codex puts the tools in the request's input
   (`additional_tools`) and not beside it, which was not read;
4. a namespace of tools was read as one tool;
5. code mode's `exec` leaves the tools Codex defers out of its
   description, and names them only to a script (`ALL_TOOLS`).

Read in full, the release offers twelve tools the table did not name: v2's
six, `web.run`, `clock.curr_time`, `clock.sleep`,
`request_user_input_async`, `send_message_to_user_async`, and, found by the
fifth reason, `message_user.request_user_input`.

## Decision

1. **v2's six tools are held as v1's**: `collaboration.spawn_agent`,
   `send_message`, `followup_task`, `wait_agent`, `interrupt_agent` and
   `list_agents` are of the kind `agent`, refused under a rule on the first
   harness's `Agent`. A subagent's own calls pass the same hook, its
   subagents' too.
2. **`web.run` is `fetch`**: refused under a rule on fetching or searching,
   as the hosted search is.
3. **The clock is `plain`.** `clock.curr_time` reads the time.
   `clock.sleep` waits up to twelve hours, and is awaited in the turn that
   called it: it cannot outlive one. In a subagent it is part of a turn
   that is still working, which the gate sees.
4. **Three tools are refused under any rule, with what to use instead**
   (a kind of its own, `refused`, whose `why` the model is told).
   `request_user_input` waits for an answer at the session's own terminal:
   there it waits for whoever may be there; `codex exec` refuses it.
   `request_user_input_async` and `send_message_to_user_async` return
   `accepted` at once and put the question or the message into the turn's
   own output: headless, that is a stream no person reads, so an answer
   never comes and nothing says so; at a terminal it shows to who is there.
   Either way it goes past the dispatcher, which would neither record nor
   deliver it. The words point to `dispatcher send owner`, whose answer
   wakes the session, and for a person in the conversation to the answer
   itself; a restricted entry that may send no message is told to say it in
   its result. A pod under no rule at all is refused nothing, as ever.
   A hook's name is matched to the letter, as Codex makes it (the namespace
   joined to the name with nothing between, or the bare name it keeps for
   some, the table's `hook`): before, any tool that shared a row's name
   without its namespace was taken for it, so that one called `run` or
   `sleep` would have passed as `web.run` or `clock.sleep`.
5. **The gate reads each subagent's own file.** Codex keeps a conversation
   file for every subagent beside the session's, and that file says of each
   of its turns that it began (`task_started`) and ended (`task_complete`,
   with the error where it failed; `turn_aborted` where it was interrupted
   or closed). It also says of each task that it was taken up: v2 by an
   `inter_agent_communication_metadata` whose `trigger_turn` is true, v1 by
   the message from the user it came as. A subagent works while its last
   turn has not ended, or while a task it was given is still to be taken
   up: the one it was made with, v2's `followup_task` (told from
   `send_message` by the call's id) and v1's `send_input`. The session's
   file is read for the subagents it called, and each subagent's for those
   it called or gave work in turn; all are read before anything is decided.
   One rule covers both forms. The marks of an end in the caller's file
   (v2's `completed` and `interrupted`, v1's `<subagent_notification>`)
   stand in only where a subagent has no turn of its own on file (that of an
   interruption only once it is ten seconds old: it says that one was asked
   for), since
   they are not enough: a v2 subagent that failed has none, and a
   subagent's subagent is not named in the session's file at all.
   - The tasks given are set against those taken up, by their words, which
     Codex writes on both sides (v2's sealed, the same on both): work given
     while a turn runs may be taken in by that turn or begin the next,
     however long after it was given.
   - What an interruption or a failure dropped is on no file, and is not
     guessed at: three rules that did each let work go unsaid. Instead a
     task not said to be taken up holds until the subagent has been at rest
     for ten seconds, or has ended a turn that began more than ten seconds
     after the task was given, and then never again. Codex begins a turn on
     what waits at once, as the turn before ends or the task comes, and with
     all that waits. Of two tasks in the same words, one of which was said
     to be taken up, the one lost is that with which the subagent was at
     rest before the turn. The same ten seconds hold for one that was made and has
     begun no turn. The rule is held to a model of Codex's queue, over many
     made-up histories (`internal/harness/codexgate_model_test.go`): work
     that waits is never let go unsaid, and an agent at rest never holds.
     Closing the agent drops all.
   - A conversation is known by its own id, not by its file's name: one a
     person took back to an earlier prompt has a second file, and both are
     read. A forked subagent's file begins with its caller's marks, which
     are passed over: the file says where its own begin, by an ordinal, or in
     the older shape by its own settings, which Codex writes at once with
     what it copied. Until it says so, the subagent has not begun.
   - A subagent that no file read names is found by its own first line,
     which says the session it is of: a session begun by an older Codex
     keeps no mark of v1's calls. One written since the process began
     whose first line does not say whose it is could not be read.
   - A person at a terminal can archive a subagent, which moves its file to
     `archived_sessions`, beside `sessions`, and it works on from there: both
     are read.
   - The supervisor keeps what it read, so that a Stop reads only what is
     new; a file replaced or written anew is read again, and one that is
     gone says what it said, until its subagent's callers are told that it
     ended. A Stop waits for the reading at most 400 ms, which is within the hook's time, and the
     reading goes on behind it. What could not be read (not in that time, a
     line that does not read or is cut short, a directory that does not
     open) holds the turn's end once, said as such and apart from
     the subagents known to work; at the second Stop it is on record as
     left (`gate.left`), not as ended.
   - A harness at a person's terminal goes on after the turn, and so do its
     subagents: the first refusal says so, the second Stop records those as
     left at work (`gate.left`), not as ended, and the next turn's end is
     refused for them again. A new turn there keeps the process's start, so
     what an earlier turn left is seen still.
     The session is idle meanwhile, since a subagent's turns are not the
     session's: a message starts a turn by the line queued in Codex (ADR
     0181) and does not wait for the subagent.
6. **Only the process at work counts.** Subagents run inside the codex
   process. What was written before the supervisor started that process, or
   before the last turn a `codex exec` began, is of one that is gone.
7. **The check asks as the tiers do.** The stand-in answers with the
   release's own model list (`cmd/dispatcher/codex-release-models.json`,
   printed by the binary, held to it by `scripts/test.sh`). The record of
   the tools (`internal/harness/testdata/codex-release-tools`) has a
   section for each kind of model the list has, which a test holds it to: no code mode (`gpt-5.5`), code mode
   with v1 (`gpt-5.6-luna`), code mode with v2 (`gpt-6.3-astra`). All five
   places are read, `ALL_TOOLS` by a script the turn runs.

What cannot be told holds the turn's end once: a subagent with no turn on
file and no mark of an end is taken to work. The gate's second Stop lets the turn
end, as before, so that no reading of a file can hold a session for good.

## Tried

On Codex 0.177.4 in the sandbox, each against the stand-in, in bypass: the
hold by `scripts/check-codex-permit.sh`, the gate by
`scripts/check-session-runner.sh` with `HARNESS=codex` (a session's pod,
its supervisor and the managed hooks). v1 is `gpt-5.6-luna`, v2
`gpt-6.3-astra`.

| Try | v1 | v2 |
|---|---|---|
| a denied command in a subagent | refused, told the rule (before this change, by the same hook) | refused, told the rule |
| a patch to a denied path in a subagent | the same | refused, told the rule |
| an allowed command, an allowed patch in a subagent | a command runs (before this change) | run |
| a denied command in a subagent's subagent | not tried | refused, told the rule |
| a rule on `Agent` | `spawn_agent` refused, no subagent began, the next call runs | all six refused, no subagent began, the next call runs |
| a restricted entry (`tools: memory`; the map by unit tests) | refused (by unit tests) | the six, the clock, `web.run` and the three that speak to a person refused; no subagent began; the memory runs |
| under no deny rule, the denied line in a subagent | not tried | runs |
| a subagent working at the turn's Stop | refused once, given up at the second | refused once; the session waited, and the turn ended with the work done |
| one left working at the second Stop | given up, on record | given up, on record; the next turn's end not refused for it |
| one that finished | not held (by unit tests, on Codex's own file) | not held |
| one that failed | not tried | not held. A `wait_agent` begun after the failure is not woken by it, and waited out its 90 seconds; one it came in was |
| one interrupted (v1: closed) at work | not held | not held |
| `send_message` to a finished one | not tried | not held |
| `followup_task` to a finished one | v1 has none | refused at the Stop, by its name |
| a finished subagent's own, still working | not tried | refused at the Stop, by its name |
| one forked with the conversation, waiting on the clock | not tried | refused at the Stop, by its name |
| a command a finished subagent left running | not tried | refused at the Stop, ended at the second |
| `clock.sleep` in the session's own turn | v1 has none | ends within the turn, not held |

## Limits

- `gpt-5.5` defers some tools behind `tool_search`, whose results are not
  asked for: the check reads the tools offered at a turn's start and those
  a script may call. A deferred tool that the table does not name is still
  refused by the hook. No tier names that model.
- The gate reads marks of a file format Codex does not document. A release
  that changes them is met at the change of the pin:
  `scripts/check-session-runner.sh` with `HARNESS=codex` tries each case
  above on a real Codex.
- A rule on `Agent` refuses v2's tools one call at a time, by the hook. The
  hook's own limit (ADR 0148, decision 9: the hold is of the honest path)
  stands.
- In a session begun by an older Codex, whose file keeps no mark of v1's
  calls, a `send_input` that no turn has taken up yet is not seen; a
  subagent at work there is.
- Codex only appends to a conversation's file, and puts another in its
  place by a new one: the reader rests on that. A file that something else
  wrote over, with the same last kilobyte where it had been read to, and
  longer than before or of the same length and time, is read on from there.
- Work that an interruption or a failure dropped, or a v1 call that was
  refused, holds a turn's end that comes within ten seconds of it, or
  before the subagent has rested so long or ended a turn begun so long
  after, once each. A later task in the same words that begins its turn
  within two seconds of the subagent's last cannot be told from the one
  dropped, and stands in its place.
- Codex can leave a v2 follow-up waiting with no turn begun on it, if it
  comes in the milliseconds in which the subagent's turn finishes and an
  `interrupt_agent` comes in them too: nothing runs until another
  `followup_task` begins a turn, which then takes up both. After ten seconds such a
  task is not said to wait: to hold for it would be to hold for every task
  that an interruption dropped, which looks the same on file.
- Codex can keep a v2 follow-up in an agent's queue with no turn begun on
  it, if its managed requirements are changed under the running process to
  ones that the agent's own settings break, and begin that turn when they
  are changed back. The platform writes them before the process starts and
  never while it runs. After ten seconds such a task is not said to wait.
- A person who writes to a subagent at a terminal, in the very words of a
  task that is on its way to it in that moment, or that is given within two
  seconds after, is taken for that task.
- Other readers of Codex's conversations (what the session last said, its
  use, its model) still find a conversation's file by the name an ordinary
  one has, and so do not find the file of one a person took back to an
  earlier prompt at a terminal. That was so before, and is not changed
  here.

## Rejected

- **Naming the tools and leaving the gate.** A session would have ended its
  turn over a working subagent, which `codex exec` kills as it exits: work
  lost with nothing said.
- **Counting `started` against `completed` in the session's file.** It is
  v1's way, and wrong for a subagent that failed (held for nothing), for
  one given more work and for a subagent's subagent (both lost).
- **Forcing v1 on every model.** No key of the configuration does it for a
  model whose entry names v2, and a model list of the platform's own would
  have to follow the backend's.
- **Letting the two `_async` tools through at a terminal only.** The hook
  is not told whether a person is there, and the same session goes on
  headless.
