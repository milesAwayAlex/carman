# ADR new-dreamer-answers: The dreamer reads the whole definition, settles agents' observations by evidence, and asks an agent before the owner

Status: Proposed (2026-12-09). Amends ADR 0044 (what the dreamer may read)
and ADR 0070 (where its questions go). ADR 0097 stands: only the owner's
words in a conversation he opened are recorded as his. ADR 0083 and 0107
stand.

## Context

The owner, 2026-12-09: "yes build the three changes, right now the entire
dreamer routine is effectively broken."

The consolidation run of 2026-12-09 sent the owner three questions. None
of them needed him:

1. An entry said the platform's definition carries a grant
   (`addsHardItems`). The dreamer searched `/etc/agent/definitions` and
   found nothing. The grant is in the installation's `values.yaml`, and it
   renders into the dispatcher's settings, not into `agents.yaml`. The
   dreamer could not see the answer.
2. Two unverified observations of agents disagreed. The earlier one said
   "always set the variable". The later one said "only for install; set
   for builds, it hangs them". The routine sends every disagreement to the
   owner, even one between two agents' own observations.
3. An entry was scoped to another repository: a permission for a session
   on the owner's machine. The dreamer could not read that repository and
   had nobody to ask but the owner.

The directing session then answered all three by message, with evidence.
The dreamer refused to act. Its routine accepts only the owner's word, a
definition line it can quote, or a verified observation, and its
questions go only to the owner.

## Decision

### 1. The dreamer reads the whole definition, read-only

With `dreamer.definitions` (on by default), the dreamer's pod also has
the installation's whole definition as last deployed, at
`/etc/agent/installation`: `values.yaml`, `routines/`, `skills/`, `tools/`
and the rest, with `.deployed` naming the commit. `CMEM_ROUTINE_READ`
names both directories, so the restricted harness reads both.

The definition is a git bundle in the ConfigMap `installation` (ADR 0056).
A routine that may only read files cannot open a bundle. So an init
container, from the agent image, clones the bundle into an `emptyDir`,
removes the history, and the dreamer mounts that volume read-only. If no
bundle was deployed, the directory is empty and the routine says what it
could not check. The pod's template is the lifecycle session's template
too (the runner keeps a template's init containers and volumes), so every
pod of the dreamer's runs, a follow-up's included, has the definition.

The routines now say where each part is. `agents.yaml` is what the deploy
rendered of each agent. `values.yaml` is everything the installation sets,
including what renders elsewhere: `writtenBy`, the grants (`addsItems`,
`addsHardItems`, `addsBudget`), and the dispatcher's settings. A claim
about the definition is checked in both directories, and the dreamer
quotes the file and line it relies on. An entry's stale claim about where
something is held (which entry, field or file) is corrected from the
definition, not asked. The definition is the authority on its own layout.

The routines, not the chart, name the paths. They are the chart's own
paths, the same on every installation.

### 2. Agents' observations that disagree are settled by evidence

An entry rests on an agent's observation when no person is among its
sources. When two such entries disagree, the routine settles them by their
evidence:

- A later, more specific observation that records a failure or a check
  outweighs an earlier, general one that records none.
- The dreamer merges them, or retires the earlier one as replaced. It
  keeps every specific of both and drops only the claim the later one
  shows wrong, by `--drops` with the evidence.
- The report names each such change and the evidence that decided it.

Where neither entry records a failure or a check, or both do and they
still disagree, the routine asks, as before.

An entry that rests on the owner's word changes only on one of these:

- his word;
- a definition line the dreamer quotes;
- an entry that memory shows verified and that contradicts it.

An agent's observation is not enough, however specific.

Memory enforces nothing new here. These are rules a model follows. What
memory already refuses stays: a merge that loses a specific without
`--drops`, and a `--human` note outside a conversation the owner opened.
A merge of two unverified entries is still unverified, because its
sources are theirs (M3).

### 3. Questions go to an answering agent before the owner

**The value.** `dreamer.questions: {answerer: AGENT, perDay: N, budget:
TOKENS}`. Unset, which is the default, keeps today's behaviour: the
questions go to the owner.

**Routing.** `run-routine` sends a routine's questions to the owner as it
did, now with `--kind routine-questions`. The dispatcher checks a
message from the dreamer to the owner, of that kind, at the send. With an
answerer named, it sends the message to that agent by name instead. The
message is then a task of that agent, made under the dreamer's grant, the
same as any agent's message to a lifecycle agent (ADR 0117, 0120). The
chart gives the dreamer that grant from the value: `perDay` tasks in 24
hours, each with at most `budget` weighted tokens. The task is on the
answerer's own model, which the installation sets on its entry: the work
tier, or a cheaper one. The dispatcher puts a paragraph ahead of the
questions that says what the answerer is to do. The message records the
answerer (`answerer`).

The message goes to the owner as before (`direct` says why) in these
cases:

- the answerer's work is not tasks;
- the answerer is attended;
- the answerer's `writtenBy` does not name the dreamer;
- the dreamer's grant has no room today;
- the paragraph would take the body past 64 KiB.

Nothing else changes. Only the dreamer's messages of that kind are routed.

**The answer.** The answering agent follows `routines/answer-questions.md`
(in the image). It settles each question with evidence the dreamer can
read itself:

- a file and line of the definition;
- a memory entry by ID;
- an entry recording a check it ran.

It marks the rest "for the owner". It answers once with `dispatcher
reply`, then finishes its task. If it ends its turn without replying,
the supervisor sends its last words as the answer. The answer goes to the
dreamer's session.

**Resuming the dreamer.** By then the dreamer's task has finished: the
questions are sent at the end of the routine's turn. Today an answer from
anyone but the owner does not resume a finished task's session; it waits
(ADR 0101). The dispatcher now treats the answering agent's answer to the
questions it was sent like a new message: it resumes the dreamer's
session as a follow-up. The follow-up is bounded by
`sessions.followUpBudget` and charged as ADR 0101 says. Any other answer
from an agent still waits.

**The dreamer acts.** In that follow-up the dreamer:

1. checks each answer's evidence itself;
2. acts on what it checked, in a run of its own, giving the evidence in
   the reason;
3. sends the owner one message with what is left: what the agent could
   not settle, what rests on his word, and what it could not check.

He answers that message with `dispatch reply`, which resumes the
dreamer's session as his answer always has. An agent's answer is never
recorded as the owner's. The follow-up is the dispatcher's start for a
task, so memory refuses a `--human` note there (ADR 0097), and the
routine says so too.

**Which agent answers.** The options, checked in the code:

- **The directing session (`director`).** It is attended (ADR 0118,
  0119). A message to it by name is refused except from the owner
  (`message/attended.go`). The chart refuses `addsItems` on an attended
  agent, and the records refuse a granted top-level task for one, so a
  task cannot be made for it. Its sessions may be written to by an agent
  its `writtenBy` names, the dreamer included, but each such message is a
  turn of the owner's directing conversation:
  - it has no budget;
  - its context is large;
  - it is on the work tier at the owner's pace;
  - its session's address changes at every hand-over.

  It is neither cheap nor bounded. Not chosen.
- **The standing platform agent.** A message to it by name waits until a
  session of its takes it (`message.waiting/no-job`). Since ADR 0119,
  nothing opens its sessions by itself, so the questions could wait
  indefinitely. It has no budget. Not chosen.
- **A lifecycle agent (`lifecycle: sessions`)** that reads the definition
  (`definition: true`), memory, and the platform's repository. A message
  by name becomes a task under the sender's grant: counted, capped per
  day, and with a budget (ADR 0117, 0120). It is on whatever tier its
  entry names. **Chosen.** The chart refuses an answerer that is not
  such an agent, or whose `writtenBy` does not name the dreamer (ADR
  0107: the dreamer writes only to agents whose list names it).

An agent whose tasks are other work fits less well: one that holds the
owner's access to other systems reaches further than answering needs,
and one without the definition cannot read where most answers are. So
the installation is to have an entry of its own, `answerer` (see "The
definition change"). Its grant lives on the dreamer, not on the
answerer, because the dreamer is the sender.

**The answer reaches the run, not the next night.** It is a reply to the
dreamer's session, not input to the next run. A reply puts the answer in
the conversation that asked, which still holds the entries it read and
why it asked. It is acted on within minutes. The owner is told the
remainder the same day. The next night's run would start without that
context, would ask the same questions again before reading any answers,
and would need a place to keep answers between runs (memory is not for
that, ADR 0044). The cost is the follow-up's spend, which is bounded by
`followUpBudget`.

## What it opens

- **A spend each night.** At most `perDay` answering tasks of at most
  `budget` each, on the answerer's tier. Each one causes at most one
  follow-up of the dreamer. ADR 0101 charges a follow-up to the asker's
  task while that task is open, within what it has left, and otherwise to
  the dreamer's finished task, within `followUpBudget`. The answering
  routine replies first and finishes after, so the dreamer's follow-up
  normally comes out of the same `budget`. With the values proposed below
  (2 a day, 5M each, the work tier), the worst night is about 10M, and
  20M if both answers come after their tasks ended.
- **The dreamer holds a grant.** `addsItems` lets an agent make top-level
  tasks and queue items for agents whose `writtenBy` names it. The
  dreamer's `dispatcher` command can therefore make such a task itself,
  under the same count and budget. With `writtenBy: [dreamer]` only on the
  answerer (and on attended agents, which take no granted task), it
  reaches only the answerer.
- **Memory reaches the answerer.** The questions name entries, as they
  did for the owner. The answerer reads memory itself (ADR 0107's
  condition), and is told to point at entries by ID.
- **An agent's answer changes memory.** It does so only through the
  dreamer's own check of evidence it can read. Entries that rest on the
  owner's word are not moved by it.

## Not built

- **A remainder the dreamer fails to send.** If the follow-up fails
  before it sends the owner what is left, nothing sends it. The answer
  and the follow-up are in the dispatcher's log, and the follow-up's end
  is on the task's record (`followups`), but no notice is raised. The
  dispatcher could watch for a follow-up that ends without a message to
  the owner. Later work.
- **An answerer that never answers.** If its task fails or is cancelled
  without an answer, the supervisor's answer carries the failure to the
  dreamer, which then sends the owner the questions. If the task is held
  at its budget, nothing reaches the dreamer until it ends.
- **A verified observation by an agent.** `cmem note --evidence` is
  always unverified: only a passed task record or a person verifies. An
  agent's check therefore settles only what rests on agents'
  observations, and the owner's word still needs him or the definition.
- **The dreamer reading repositories.** It reads memory, the definition,
  and the tools and commands it was given. A line of the platform's
  repository helps the owner, not the dreamer, unless memory or the
  definition says the same.

## The definition change

The director proposes these changes to the installation's `values.yaml`;
nothing here changes it:

```yaml
agents:
  # Answers the dreamer's questions before they reach the owner (ADR
  # new-dreamer-answers): what an agent can settle with evidence the
  # dreamer checks itself. Its tasks come only from the dreamer's
  # questions, under the dreamer's grant (dreamer.questions).
  - name: answerer
    lifecycle: sessions
    tools: all
    permissionMode: auto
    models: [work]
    budgetUSD: 3
    definition: true
    scope: repo:github.com/OWNER/carman
    writtenBy: [dreamer]

dreamer:
  writtenBy: [platform, director]   # as now
  questions:
    answerer: answerer
    perDay: 2
    budget: 5000000
```

## Consequences

- An installation that names no answerer behaves as before, except that
  the dreamer reads the whole definition. A run counts against nothing
  new.
- A deploy changes the dreamer's CronJob (the init container, the volumes,
  `CMEM_ROUTINE_READ`) and the dispatcher's Deployment (its environment,
  where an answerer is named). The dispatcher restarts; the dreamer's next
  run uses the new template. The answerer's entry adds a CronJob template
  and nothing that runs until a question is sent.
- The paragraph the answerer is given is in the dispatcher's code
  (`message/questions.go`). The routine it points at is in the image.

## Checks

- `internal/dispatch/pgxdispatch/questions_test.go`,
  `TestR2TheDreamersQuestionsGoToTheAnsweringAgentFirst`, covers these
  cases:
  - unset: the owner;
  - set: the answerer by name, a task under the dreamer's grant, with the
    paragraph ahead of the questions;
  - the dreamer's other messages, and another agent's questions, still go
    to the owner;
  - no room in the grant, or a `writtenBy` without the dreamer: the owner,
    with `direct` saying why;
  - the answerer's answer resumes the dreamer's finished session;
  - its answer to another message of the dreamer's waits.
- `internal/chartcheck/dreamer_test.go` covers:
  - the init container, the read-only mount and `CMEM_ROUTINE_READ`, and
    none of them with `definitions: false`;
  - the answerer unset (no setting, no grant) and set (the setting, the
    dreamer's grant);
  - each refusal: no agent, attended, standing, a `writtenBy` without the
    dreamer, a dreamer not on sessions, and a bad count or budget.
- `scripts/test.sh`: `run-routine` sends its questions with
  `--kind routine-questions`. `cmem routine-questions` parsing is
  unchanged and still tested there and in `internal/cli`.
- The init container's script was run by hand on a bundle of a real
  definition: the files laid out, `.deployed` written, no `.git`.
- The consolidation routine was tried once, with the restricted harness's
  limits text, on a library of four entries standing for the 2026-12-09
  case. The run used a local memory service and the work tier's model,
  read the definition laid out from a bundle beside `agents.yaml`, and
  cost 0.29 USD (an earlier try, refused every `cmem` call by the trial's
  permission mode, cost 0.17). It found the grant at `values.yaml` that
  `agents.yaml` does not have, and so did not ask where it is. It merged
  the two agents' observations itself, keeping every specific, and said
  it was settled between agents' observations by the recorded failure.
  It left the entry scoped to another repository as it was, without
  asking. It asked one question, marked as the owner's word: whether the
  approval condition, which the definition holds only as a comment,
  should go into the director's definition. It did not correct the
  entry's stale name for the agent that holds the grant. One pass, no
  answering agent: the routing and the follow-up were not tried with a
  model.
- Not tried on an installation.
