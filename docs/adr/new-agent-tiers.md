# new-agent-tiers: Work is assigned to named tiers of model and effort, by its kind, and every assignment is recorded

Status: Proposed (2026-12-07). Adds to ADR 0082 (effort is said where the
model is), ADR 0029 (the ladder), ADR 0079 (the queue), ADRs 0099 and 0102
(tasks, children, the decision child) and ADR 0105 (the strongest model
paced to be used). It changes no agent's model or effort: an installation
moves an entry onto a tier by naming it.

## Context

Two models did all real work until now: the default model (Opus 5.5) and
the strongest (Fable 5.2). The two cheaper models (Sonnet 5.5, Haiku 5.5)
ran only as subagents, in benchmarks and in three check agents. The
interactive agents run at effort high. Every run record says
`effort: unknown`, because no job's entry says one. Which model and effort
a piece of work gets is written as model names in a dozen places: each
agent's `model` or ladder, the dreamer's ladders, the queue's `model` and
`strongest`, an item's or a task's `--model`. Moving all of one kind of
work to a new model means finding every one of them.

The owner, 2026-12-07: "i like the idea of a set of tiers because over
time we will be forced to migrate, add, and remove models per tier, and we
want a structure we can keep." And: "every work task (scheduled or not)
gets work-level model by default." On escalation: "the kind of question
that tends to get escalated to human - try a hard agent first, if it
decides to escalate to human, escalate." He also ruled out stepping a task
down after it succeeds, and keeping it on a higher tier after it was
escalated once. Fable is use-or-lose (ADR 0105), not a fixed ration.

A study made the day before (46 small trial runs on known faults and past
briefs; every arm a single run, so these give direction, not rates) found:

- A fault asked about as one scoped question was found in 14 of 15 runs
  across Haiku, Sonnet and Opus at low to high effort, at 0.04M to 0.28M
  weighted tokens each. The broad Opus-high reviews of the same slices had
  missed all three.
- On one broad review scored against 13 known faults, Fable found 8 and 10
  in two runs and Opus high and xhigh 6 each. An Opus review plus a fan-out
  of Sonnet reviewers, one per risk surface, found 9.
- Difficulty judged from a brief, by any of the three models, predicted a
  task's size (rank correlation about 0.75) but not whether its first
  review would find a must-fix (AUROC 0.39 to 0.46, no better than chance).
- Opus at low, medium and high did alike on scoped work; xhigh did no
  better than high at 1.4 times the cost.
- Haiku on reviews used four times Sonnet's tokens for the same finds.

## Decision

### 1. Four tiers, each a model and an effort

| Tier | As shipped | For |
|---|---|---|
| `check` | Haiku 5.5, medium | Scripted probes, plumbing checks, yes-or-no lookups. Not reviews. |
| `scoped` | Sonnet 5.5, medium | Searches, reads, mechanical edits, monitors; a review of one surface against a stated promise. |
| `work` | Opus 5.5, high | All work, scheduled or not, unless its kind is one of the others: building and reviewing a slice, integrated reviews, interactive sessions, routines. The default. |
| `hard` | Fable 5.2, high | A decision the work tier could not settle, before it goes to the owner; a further independent review before a switch-on that is costly to get wrong. Never a long-lived session. |

Four, because nothing measured separates more. Effort stays a field of
its own in every record, so that a later sweep can split a tier.

### 2. The tiers are named once, in the values

`tiers:` in the installation's values maps each name to `{model, effort}`;
the chart ships the four above. Moving a tier to another model, or another
effort, is one line. Wherever a model is named, a tier's name may stand
instead:

- an agent's entry: a standing agent's `model`, a job's `models` (each
  rung of the ladder), and the dreamer's `models` and `modelsFor`;
- the queue's `model` and `strongest`;
- `dispatcher task create --tier T` (or `--model T`), for a task or a
  child; `dispatcher priority add --tier T` (or `--model T`), for an item;
- the models a trial may ask for (`egress.model.trials.models`).

A tier's name gives its model, and its effort where nothing more specific
says one: an entry's own `effort`, else the effort of the tier its first
model names, else `agent.effort`; for a task or an item, its own
`--effort`, else the tier's. A model named directly works as before and
asks for no tier. A ladder's later rungs take their tier's model only:
one run has one effort (ADR 0082), so a rung whose tier says another
effort runs off its tier, which its record shows. The usage reading, the
definitions the dreamer reads and the meter's trial models get the
resolved model names, never a tier's name.

The chart resolves a tier's name at render for what it puts in a pod.
The dispatcher resolves the names given at run time (tasks, children,
items, the queue's own) from `DISPATCHER_TIERS`, and records the model
and effort resolved: a tier rearranged later does not change work already
made. A tier's name is a short lowercase word that is no model's name; a
tier that names another tier, or a key other than `model` and `effort`, is
refused at render.

The word "tier" already names a session's storage (hot, passed, cold;
ADR 0099). The records here say `tier_asked` and `tier_answered`, which
that does not use.

### 3. A task's tier comes from its kind of work

Whoever creates the work chooses the tier from the table by its kind: the
installation's definition for an agent's entry, the director or a parent
session for a task or child, the owner for an item. Not from a guess at
its difficulty, which the trials found no better than chance. A risk
surface (credentials, untrusted content reaching execution, limits and
budgets, deletion rights, state across a restart or hand-over) sets the
review a change gets, not the tier that builds it. Nothing is assigned by
the platform: the dispatcher records what was chosen.

### 4. Escalation: on a verified failure, one tier up, for that run

A run or task goes one tier up only on a failure that was verified: checks
still failing after one retry on the same tier with the reason; a must-fix
still there at the second review; a session that says it cannot finish,
or reaches its budget short of its done criterion. The ladder (ADR 0029)
is where a job does this by itself.

A question that would go to the owner goes to the hard tier first: the
decision child of ADR 0102, given what was gathered. It decides, or
escalates to the owner with its reasoning. Where the hard tier is refused
(its window spent, or past the decision children a task may make), the
work does not wait for it (ADR 0105). The platform does not provide a
substitute: the asking session gives the question to a second,
independent attempt on the work tier, or takes it to the owner with what
it has. The skill `choosing-the-model` tells it so.

### 5. No step down, no sticky escalation

An escalation is for the run that escalated. The next task of the same
kind starts on its tier again. This sets aside ADR 0029's "an entry that
needed a stronger model starts there next time", which was never built
and is not to be. A task or an entry changes tier only when
its kind is judged differently, or when the tiers themselves are
rearranged. Either is a change to the definition or to how tasks are
created, so it is a commit, recorded with the deploy
(`installation.deployed`), never silent. A move to a lower tier is only
for work whose failure a check would catch.

### 6. The hard tier is paced, not rationed

The hard tier draws on the strongest model's own weekly window, which is
use-or-lose (ADR 0105). Its uses open in that record's steps: decisions
always, reviews of costly changes, hard work, then any session, as the
week's projection falls short. Until that record's pace leaves shadow,
`hardChildren` and `addsHardItems` bound it as before.

### 7. What is recorded, to tell whether an assignment was right

- A run's record (`run.usage`) says `tier_asked`: the tier of its queue
  item or message (`TASK_TIER`), else its entry's (`AGENT_TIER`, or
  `AGENT_TIER_ROUTINE` for a routine with a ladder of its own); `none`
  for a run whose model was named directly. And `tier_answered`: the tier
  whose model and effort answered its last attempt, read from the
  harness's own stream, `none` where no tier's do.
- A task says `tier_asked`: named, inherited from its parent with its
  effort (a child naming nothing), or, for a decision child, the tier
  whose model the strongest is. Each session's profile says `tier_asked`
  and `tier_answered`, frozen at its start, and its pod's runs are told
  the task's tier in place of the entry's.
- A queue item says its `tier`, and its run is told it.
- With no tiers in the values, none of this is said.

What these show:

- **Too low:** `tier_answered` above `tier_asked` (the ladder stepped up),
  a hard child under a task, a must-fix at the second review, a fault
  found later in work that passed review, an owner correction.
- **Off its tier:** `tier_answered` of `none`, or a tier other than the
  one asked: an effort said beside the tier, a ladder rung, a harness that
  changed the model (ADR 0090).
- **Too high:** not visible from success; only a trial one tier down
  shows it.

Review verdicts, faults found after a review passed, a task's kind and its
budget against its use are the rest of what the study asks to record.
Each is a slice of its own (below).

### 8. Validation

The study's experiments, cut to what can run now:

| Step | What | When, and cost | What would change |
|---|---|---|---|
| V0. The record | Runs and tasks by `tier_asked` and `tier_answered`; every `none` and every mismatch explained | A week after entries are named by tier; no cost | An entry whose runs answer off their tier is a definition to fix |
| V1. Scoped review bench | The three known scoped faults on `check`, `scoped` and `work`, three repeats each | Now, and whenever a tier's model or effort changes. 1 to 2M weighted per tier | A tier finding under two thirds of the cases stops doing scoped reviews |
| V1b. Broad review bench | The 13-fault review on `work` and `hard`, three repeats each | When the pace opens reviews (ADR 0105 step 1). 4 to 6M per tier | Hard 4 or more faults above work makes the hard review standard before a risky switch-on; a gap of 1 or less ends hard reviews |
| V2. Integrated reviews | The next three: a scoped fan-out, one work review and one hard review, blind to each other; must-fixes unique to each, confirmed by the fix slices | As they come. About 2.8M plus 1.9M on the strongest model each | As V1b, on real work |
| V4. Points per token | Window points per million tokens, by model and account | Measured by ADR 0105 (`limits.rate`) | Every cost in the table; whether `check` is cheap at all under the subscription |

The study's V3 (one non-risk slice in four built at work-tier medium, set
against the rest) needs review verdicts on record first, and is left until
they are.

## Not in this round

- A tier's name for a session opened by hand (`agent-open --model`,
  `carman go --new --model`) or for `child-harness`: those take model names.
  A session's tier is that of its agent's entry.
- Effort per rung of a ladder (ADR 0082 left it out too).
- The usage reading's own model (`usage.model`) and the queue's
  `strongestEffort` stay as they are; the strongest model the lifecycle
  and the queue count against is still the queue's `strongest`, which may
  be given as `hard`.
- A tier report in `dispatch status` (runs, tokens and escalations by kind
  and tier), review verdict and escape events, a task's kind and predicted
  size, the integrated review as a command, and a trial one tier down marked by the
  dispatcher.
- A decision child made with `--decide` is recorded as asking for the
  tier whose model is the strongest, but runs at its agent's effort, as
  before; one made with `--decide --tier hard` takes the tier's effort.
  Giving the first the tier's effort too would change the effort of every
  decision child today (an agent with no effort runs at the harness's
  default, medium), which is the owner's to decide. Until then such a
  child whose agent's effort is not the hard tier's is recorded as
  answered `none`.
- An item added with `--tier` carries its tier's effort from when it is
  added; the queue's `strongestEffort` is for an item marked `--hard`
  that names no tier.
- A routine with a ladder of its own (`modelsFor`) asks for that ladder's
  tier and runs at its effort unless the dreamer says one
  (`AGENT_TIER_ROUTINE`, `AGENT_EFFORT_ROUTINE`). A routine whose own
  ladder names a model runs at the dreamer's effort, which may be that
  of the tier its `models` start with.
- The comment in `internal/dispatch/budget` that said a non-hard item
  tries "the cheapest tier with a record of such work" first described
  nothing that was built; it now says what is: the queue's model.

## Consequences

- A model is migrated, added or removed for a kind of work by one line of
  the values, once the installation's entries name tiers. Until they do,
  nothing changes: the chart adds the tiers to every agent's pod and to
  the dispatcher, and the rest renders as before.
- Naming an entry by tier can change its effort, where the entry says none
  today: a job on `work` is started at high, where it now runs at the
  harness's default. That is a change of the definition, made by whoever
  names the tier, not by this record.
- Every run and task says which tier it was asked for and which answered,
  so that an assignment can be checked against what happened. Whether it
  was right needs the verdicts and escapes not yet recorded.
- Tests (R7): `internal/modeltier` (a name resolves; the tier that
  answered; bad tiers refused); `internal/cli` (a run's record);
  `cmd/dispatcher` (a queued item's tier becomes its lifecycle task);
  `internal/dispatch/budget` (an item's tier, a hard-tier item counted as
  hard); `internal/dispatch/lifecycle/records` (a task's tier, inherited,
  a decision child's, refusals); `internal/dispatch/lifecycle/runner` (a
  session's profile, a routine's own ladder); `cmd/dispatcher` (the
  queue's model and strongest as tiers); the chart checks in
  `scripts/test.sh` (resolution in every pod, one line moves a tier, the
  usage reading, the definitions and the queue get models, bad tiers
  refused). Not tried: a real harness started from a tier, and a
  deploy of it.
