# 0082: The effort a harness is started with is said where its model is

Status: Proposed (2026-11-29).

## Context

The harness takes an effort for models that have one (`--effort low |
medium | high | xhigh | max`). Nothing in the platform said one: every
start passed a model only, so every session and run had the harness's own
default, whatever the work.

## Decision

Effort is said in the same places as the model, and carried the same way.

- **In the definition.** An agent's entry may have `effort: LEVEL`;
  `agent.effort` is the one for every agent that says none, and
  `dreamer.effort` the dreamer's. The chart refuses a level the harness
  does not take. The pod has it as `AGENT_EFFORT`; with none said the
  variable is not set.
- **At every start the platform makes.** `cmem routine` (a routine's
  run), `agent-open` (a standing agent's sessions), and `agent-resume`
  (a kept conversation resumed, and a run started for a message) pass
  `--effort` when the pod has one. Where none is set nothing is passed,
  as before.
- **In the queue.** An item may name its effort (`dispatcher priority add
  ... --effort LEVEL`). A hard item with none takes
  `dispatcher.queue.strongestEffort` if the installation sets it. The run
  is told by the dispatcher (`TASK_EFFORT`, beside `TASK_MODEL`), which
  comes before the agent's own; an item that is neither hard nor names
  one runs at the agent's.
- **`child-harness`** takes it among its arguments already
  (`child-harness MODEL 'PROMPT' --effort high`) and passes none
  otherwise: an agent's effort is for its own sessions, not for what it
  starts.

Not chosen: an effort per model in the ladder (a routine that climbs to a
stronger model would then change two things at once, and nothing has
asked for it); an effort per session of a standing agent, remembered like
its model (`agent-open --effort`): left until somebody needs two
sessions of one agent at different efforts.

**Each run records it** (added 2026-11-29). A run's record (`run.usage`)
has the effort its harness was started with, `effort`, beside its models
and cost, and a `kind`: a short lowercase label of what the run was for,
which is its routine's name for a routine's run, and for a run a message
started what the message carried (`dispatcher send ... --kind LABEL`,
`dispatcher priority add ... --kind LABEL`). Where nothing said one it is
`unknown`, and so is a record from before: a label is never guessed from
the agent or the words. A standing session is not a run and has no record.
`dispatcher status` shows the week's runs by model, effort and kind; the
records are read with `GET /v1/events?type=run.usage`.

## Consequences

- An effort is a property of an agent, with the queue able to say
  otherwise for one item. A message somebody sends cannot name one.
- The harness decides what a level means for a model, and ignores it for
  a model that has none; the platform only passes the word.
- The list shows an item's effort, and the queue's note on a started
  item says the effort it was started with. What a standing session was
  started with is not in the session list: the dispatcher's record of a
  session has no place for it, and its pod's `AGENT_EFFORT` says it.
- Checked: the chart's render (an agent's own before the default, none
  set where none is said, a wrong level refused), `agent-open` against a
  stand-in harness, `cmem routine`'s arguments, the queue's choice and
  the list's refusal in Go tests. Read only: `agent-resume`'s two starts,
  which need a pod. Not tried: a real harness started with each level.
