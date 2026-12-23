# new-codex-subagents-v2: Codex's subagents of the second form are held and gated

Status: Proposed (2026-12-23). Adds to ADR 0148: to decision 7 (the gate on
background work, slice B3b) and decision 9, condition 2 (every tool the
release offers is in the seam's table). Where ADR 0148 says that
multi_agent v2 is off by default and pinned off by the image, this record
corrects it.

## Context

Codex 0.177.4 has two forms of subagents. Which one a session has is not
decided by its configuration but by the model's own entry in the model
list (`multi_agent_version`): `multi_agent_v2 = false` in `config.toml`
only means that v2 is not forced on a model that does not name it. The
newer models name it, and a tier may name such a model (`gpt-6.3-astra`).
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
   itself. A pod under no rule at all is refused nothing, as ever.
5. **The gate reads each subagent's own file.** Codex keeps a conversation
   file for every subagent beside the session's, and that file says of each
   of its turns that it began (`task_started`) and ended (`task_complete`,
   with the error where it failed; `turn_aborted` where it was interrupted
   or closed). A subagent works where its last turn has not ended, or where
   it was given more work (`followup_task`, told from `send_message` by the
   call's id) since the last one that ended. The session's file is read for
   the subagents it called, and each subagent's for those it called in
   turn. One rule covers both forms. The marks of an end in the caller's
   file (v2's `completed` and `interrupted`, v1's
   `<subagent_notification>`) stand in only where a subagent has no file,
   since they are not enough: a v2 subagent that failed has none, and a
   subagent's subagent is not named in the session's file at all.
6. **Only the process at work counts.** Subagents run inside the codex
   process. What was written before that process started (from `/proc`), or
   before the last turn a `codex exec` began, is of one that is gone.
7. **The check asks as the tiers do.** The stand-in answers with the
   release's own model list (`cmd/dispatcher/codex-release-models.json`,
   printed by the binary, held to it by `scripts/test.sh`). The record of
   the tools (`internal/harness/testdata/codex-release-tools`) has a
   section for each kind of model: no code mode (`gpt-5.5`), code mode
   with v1 (`gpt-5.6-luna`), code mode with v2 (`gpt-6.3-astra`). All five
   places are read, `ALL_TOOLS` by a script the turn runs.

What cannot be told holds the turn's end once: a subagent with no file and
no mark of an end is taken to work. The gate's second Stop lets the turn
end, as before, so that no reading of a file can hold a session for good.

## Tried

TRIED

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
