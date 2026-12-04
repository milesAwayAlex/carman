# new-no-silent-model-switch: A run says which model answered it, and an installation may tell the harness not to change a session's model by itself

Status: Proposed (2026-12-04). The owner, on telling the harness not to
switch: "yes please, trial it and set it". The value is built and off;
it is set only after its trial.

## Context

The harness can put a session on another model than the one it was
started on, by itself. On 2026-12-04 a session answered past a model's
weekly allowance on one account was moved to another account where usage
credits are off, and one answer later its harness switched it to another
model for the rest of its life (ADR 0088, "What a session that leaves is
not told"); only a restart undid it. A job that met the same gate with
nobody to answer could be switched to the harness's default model and run
to its end there. Nothing would say so: a run's record named the model it
was asked for, and what really answered showed only in the proxy's record
of the pod's use, to whoever set the two side by side.

The harness has a variable for this, `CLAUDE_CODE_NO_MODEL_FALLBACK`. It
is not on the page of the harness's documented variables (read
2026-12-04; that page has `CLAUDE_CODE_DISABLE_MODEL_ACCESS_FALLBACK`, for
two cloud providers, and `CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK`, for a
safety classifier's switch). It is in the harness's own text (version
2.1.332): under it the chain of models to fall back to "collapses to
[primary]", and where a switch was needed the turn ends on an error of
its own kind, `model_substitution_disabled` ("switching off the model was
needed and CLAUDE_CODE_NO_MODEL_FALLBACK forbids it"), with the words
"CLAUDE_CODE_NO_MODEL_FALLBACK forbids model substitution". That kind is
beside `usage_limit_reached` in the harness's list of its errors, and is
not it. A variable that is not documented may change or go without
notice: what is built here is checked against the harness's words, and
the first part below does not depend on it.

## Decision

**A run says which model answered it, with or without the variable.** A
routine's run, and a run started for a message, read from the harness's
stream which models answered its main conversation (a subagent's answers
and the harness's own words are left out). Where that is another model
than the one the attempt asked for (by its name, its name with a date of
eight digits and nothing else after it, or a short name the full one
holds), the run's record (`run.usage`) says so
in `switched`: "asked for A, answered by B". The job's log says it too, as
the attempt ends, and `dispatch status` lists the runs of the last seven
days it happened in. A run whose harness output does not say what
answered records nothing of it, and is not taken for one that stayed.

**An installation may tell the harness not to switch:
`agent.noModelFallback`**, false unless set. With it every agent's
harness is started with `CLAUDE_CODE_NO_MODEL_FALLBACK=1`: in standing
pods, jobs, the pods of messages and of resumed conversations (all made
from the agent's own pod template), and the dreamer's. One value for the
installation and not a map of variables for the harness: what an
installation may set in its agents' harnesses is decided one thing at a
time, each with what the platform does about it, and a general map would
let a definition set what nothing here answers for.

**What then happens where the harness would have switched.**

- A job's attempt ends on that error. It is not the plan's usage limit
  (the run does not wait for a reset) and not a failure of the routine:
  the ladder's next model is taken, and the log says why: "the harness
  would have changed the model from A by itself and is not allowed to
  (agent.noModelFallback); the ladder's next model, B, is taken". The
  record names the model it happened on (`switch_refused`). With no model
  after it the run ends as not finished, saying so. The change of model
  is thus the ladder's, which is the installation's own list, and is on
  record; never the harness's.
- A standing session's turn ends on the error. The session stays on its
  model; the turn is one cut by an error of the model's API, and the
  dispatcher tells the session to go on after a minute as it does for any
  such turn (ADR 0080), up to its bound, after which a person takes it
  up. Where the cause lasts (the model's allowance is spent on every
  account) that is five tries, and then the dispatcher tells the owner,
  once for the row, that it no longer tells the session to go on, with
  the error as the harness said it: the session should not go on on
  another model without a person's word, and the person should know it
  waits. (That telling is for every session given up on, whatever the
  error.)
- A run for a message ends failed, and its sender is told as for any
  failed run.

**Only the harness's own word counts.** That an attempt ended because the
harness would have changed the model is taken from its result, where
that is an error, from a message of its own in the stream (one it names
no model for), or from what it wrote to standard error; never from the
conversation, which may hold the same words (a session that reads this
record, or the code). With the value off nothing is then different from
before.

**What the variable does, by the harness's own text (2.1.332) and a
trial of a model that was unavailable and one that was overloaded.** It
is not one switch for one case:

- *The swap at usage credits.* Where the session's model needs usage
  credits it does not have consent for, the harness would go on on
  another model; with the variable it raises the error instead
  (`model_substitution_disabled`). This is the only place the error is
  raised, so it is the only case recorded as `switch_refused`.
- *Availability.* The harness's chain of models for an unavailable or
  overloaded one collapses to the model asked for. The platform's pods
  give the harness no such chain, so there the variable changes nothing:
  with it and without it the attempt ends on the model's own error, and
  the ladder takes the next model as for any failed attempt. Such an
  attempt is not a refused switch and is not recorded as one.
- *A refusal.* A request the model's own safeguards refuse is, without
  the variable, run again on the next model; with it, it ends as a
  refusal.
- *A model retired or not allowed.* The step down to another is not
  taken.
- *Compaction.* A compaction that the harness would run on a larger
  model after failures is not run there, and a compaction is refused
  outright where the session's model itself needs usage credits
  ("Compaction unavailable: CLAUDE_CODE_NO_MODEL_FALLBACK is set and
  model substitution is disabled"). So it does not stop `/compact` or
  the harness's own compaction of a session in the ordinary case; it
  does for a session already past its allowance and on credits, which is
  the session ADR 0088's compaction at the limit asks to compact.
- *A hook run by a model* (a prompt or an agent as a hook) that needs
  another model than the session may use is blocked.
- The job that reads the usage is an agent's pod as any other and gets
  the variable too: a model in the first state gives it no reading.

**Not set now.** The value is built and off. The cause of the silent swap
is taken away where it arises (a session that leaves an account past its
limit is not shown that account's standing, ADR 0088), any switch that
still happens is on the run's record, and the variable also takes away
the run-again after a refusal, which work may need. It stays for the
owner to turn on.

Not chosen: setting the variable always (it is not documented, and the
harness's own fallback is what an installation with one account and no
ladder may want); reading the switch from the proxy's record alone (it is
there already, and says a pod's models, not that a run was moved off the
one it asked for).

## Consequences

- With the value set, a session that would have gone on, on another
  model, stops. That is the purpose; it also means a standing session
  left alone at a spent allowance does nothing until the allowance is
  back or a person changes its model.
- `switched` rests on the harness's stream naming each answer's model. A
  harness that stops saying so records nothing, silently; the proxy's
  record still names the models a pod used.
- The harness's kind and words for the refusal are matched as text, in
  its own lines only. If a later harness words it otherwise, such an
  attempt is taken for an ordinary failed one: the ladder still takes
  the next model, and the log says "ended in an error" in place of why.
- "Or would have" in `dispatch status` is narrower than it reads: it is
  the swap at usage credits. An attempt that ended because a model was
  unavailable is an ordinary failed attempt there.
- Refused on the ladder's last model, the run's error says so (it is
  what a notice carries), not only its log.
- A name the platform passes that is not part of the full one ("best",
  "default") reads as another model answering. The platform passes full
  names.
- Checked: `internal/cli` (which models answered, read from a stream; what
  is and is not another model; a run whose model was changed, in its
  record and its log; a refused switch, the ladder's next model, the
  record, the ladder's end and the run's error there; that only the
  harness's own word is a refused switch, through a stand-in program
  whose conversation holds the words and ends on another error; a date
  as eight digits); `internal/dispatch/pgxdispatch` (the owner told once
  when a session is given up on); `cmd/dispatcher` (status's list);
  `scripts/test.sh` (the chart: nothing unless said, every agent's pod
  and the dreamer's when said, a word that is neither refused).
- Tried, in a trial with a real harness: a model that is unavailable and
  one that is overloaded, with the variable and without. Both fail the
  same way either way (the pods have no chain to fall back along).
- Not tried: the variable with a real harness at the usage-credits gate,
  which needs an account past its allowance (what it does there is read
  from the harness's text); a standing session's turn ending on that
  error and the dispatcher's "go on" (read from ADR 0080's rule, not
  run).
