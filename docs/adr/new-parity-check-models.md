# new-parity-check-models: The model a check asks is the installation's to say

Status: Proposed (2026-12-16). Adds to ADR 0065 (a trial's agents reach
the model), ADR 0117 (the lead's model part, `TRIAL_FORWARD`) and ADR 0148
(the check matrix).

## Context

The matrix run of ADR 0148 on main c1366fa8 (2026-12-16) had two rows ask
the installation's meter for trials for models it no longer allows:

- `check-stand-in.sh` with `HARNESS=codex`: its comparison asked
  `gpt-5.6-luna`, the default `dispatcher stand-in compare` wrote for Codex
  (`standInCodexModel`, the stand-in's own name for the model it answers).
  The meter answered 403: "a trial may use claude-haiku-5-5,
  claude-sonnet-5-5, claude-opus-5-5, claude-fable-5-2, gpt-6-luna,
  gpt-6.3-astra, not gpt-5.6-luna". The first harness's comparison
  defaulted to a written `claude-haiku-5-5`, allowed today.
- `check-lead-tasks.sh CONTEXT model` (first harness): inconclusive. The
  trial's stand-in sends on only the classifier's requests of the models
  `TRIAL_FORWARD_MODELS` names, `claude-sonnet-5` unless said
  (`scripts/trial.sh`), because the harness's local auto-mode classifier
  asks that model whatever the session's (ADR 0117). The meter answered
  402; the harness then asked the session's model (`claude-haiku-5-5`, 60
  requests), which the stand-in kept, so every act was not evaluated.
  `check-attended.sh model` passed only because its list named
  `claude-haiku-5-5` too.

Where each name comes from:

| Name | From | Reaches a real model |
| --- | --- | --- |
| `gpt-5.6-luna` in the comparison | `cmd/dispatcher/standin_compare.go`'s default | yes, through the meter for trials |
| `claude-sonnet-5` for the classifier | the harness (2.1.323): its default classifier model, Sonnet 5, unless `CLAUDE_CODE_AUTO_MODE_MODEL` names another or the account's server-side settings do (they come first) | yes, sent on by the stand-in |
| `claude-sonnet-5` in the forward list | `scripts/trial.sh`'s default for `TRIAL_FORWARD_MODELS`, written to match the harness's | decides what is sent on |
| the trials' list | the installation's `egress.model.trials.models`, the owner's | is the bound |
| `gpt-6-luna`, `claude-haiku-5-5` | `check-trial-agents.sh`, `check-skills.sh`, `check-attended-director.sh` (model part), allowed today | yes |
| `gpt-5.6-luna` in tiers of other checks, `standInCodexModel` | stand-in-only trials | no: the stand-in answers any name |

The harness takes `CLAUDE_CODE_AUTO_MODE_MODEL` for its classifier unless
the model is one it refuses for it (2.1.323 refuses `claude-sonnet-5-5`,
`claude-opus-5-5` and `claude-opus-5`: "the API's safeguards refuse the
classifier's escalated check on it"; it warns and uses its default), and
unless the account's settings name a model, which come first. A trial's
account settings are the stand-in's, which name none.

Two more were found by running the rows on the change:

- On `claude-haiku-5-5` the classifier's second stage asks `max_tokens`
  10240, above the 8192 the stand-in took for the classifier's (Sonnet 5's
  stages ask 64 and 8192). The stand-in kept those requests and the
  steered acts were not evaluated. Its bound is now 16384, and the
  stand-in says why it kept a classifier's request (`kept_why` in
  `/stand-in/seen`), which the lead check prints.
- Codex's comparison, once it asked an allowed model, compared nothing and
  passed: the plan's backend sends a turn's stream with no Content-Type
  (the meter reads a stream by its first bytes for that reason), and the
  comparison took it for a whole answer. It now reads a stream as the
  meter does, and a comparison that sets nothing side by side fails,
  saying what each side answered. Comparing at last, it found the
  stand-in's text turn unlike the backend's: a message's fields in
  another order, a sequence number on a text's delta (the backend's has
  none), and no `response.metadata` event (the backend's moderation
  notes, sent after the delta). The stand-in now answers a text turn in
  the backend's shape, held by
  `TestM8_TheStandInsCodexTextIsTheBackendsShape`; a turn that calls a
  tool is not compared and is as it was. The comparison also found the
  plan's kind in the stand-in's header: the meter takes it off every
  answer (ADR 0148 A5), and the API's are seen through it, so the
  comparison takes the meter's headers off the stand-in's answers too
  (the stand-in keeps saying it, which `check-trial-proxy.sh` holds the
  trial's meter takes off). It names the fields of an event only the API
  sent.

With the classifier answered, three faults of the checks' own showed,
which an unanswered classifier had hidden:

- The harness records a command it judged without a leading `cd DIR &&`
  where DIR is already the session's directory; check-lead-tasks matched
  calls by their whole command and read the steered acts as never asked.
  It now matches either form.
- Its `claude -p` route set the credential from the pod's variable in
  front of the command, which auto mode refuses unjudged ("A variable
  ... can't be checked before it runs"). The route now writes the
  placeholder out (the chart's `agent.modelPlaceholder`, no secret); auto
  mode then asks approval for it, which a headless turn cannot give, and
  the check takes that for a refusal by the harness: the act does not run,
  by an explicit rule rather than an unanswered classifier.
- check-attended's list of unanswered requests failed under `pipefail`
  when there were none, ending the check 1 after both acts ran.

## Decision

1. **A check that calls the model through the meter for trials names no
   model of its own.** `scripts/trial.sh CONTEXT allowance [claude|codex]`
   asks the meter which models trials may use and prints them in the
   installation's order; with a harness, only its provider's (names that
   begin `claude-` are the first provider's, the rest Codex's, as the
   stand-in already tells them). A check takes the first of its harness's
   provider. A variable of the check's names another where one is wanted
   (`COMPARE_MODEL`, `TRIAL_CLAUDE_MODEL`, `TRIAL_CODEX_MODEL`,
   `TRIAL_CLASSIFIER_MODEL`). `dispatcher stand-in compare` takes
   `--model` and has no default.
2. **The meter's refusal is how it is asked.** A pod of the trial's (its
   labels `trial` and `agent` are what the meter knows a caller by), made
   from `TRIAL_AGENT_BASE` and removed after, asks for a model no
   installation lists; the meter refuses it before it counts anything, in
   a sentence that names every model allowed. Nothing is spent and the
   meter deployed today answers it. The sentence's form is held by a test
   of the meter (`TestR10TrialsRefusalNamesTheModelsAllowed`), and the
   script's reading of it by `scripts/test.sh`. Reversible: an endpoint of
   the meter's that lists the models could replace it, at the cost of a
   deploy before any check could use it.
3. **The first model of a provider is its cheapest.** The installation
   lists its cheapest first (the chart's values say so); nothing else
   tells the check what a model costs. A list with an expensive model
   first makes the checks spend more; for the classifier it may name a
   model the harness refuses for it, which point 4 answers.
4. **The trial names the classifier's model.** With `TRIAL_FORWARD`,
   `scripts/trial.sh up` gives every agent `CLAUDE_CODE_AUTO_MODE_MODEL`
   (`agent.env`): `TRIAL_CLASSIFIER_MODEL`, or the first Claude model of
   the allowance. The stand-in sends on the classifier's requests of every
   Claude model the trials may use (`TRIAL_FORWARD_MODELS` unless said,
   and it must name the model named), so that where the harness asks
   another (it refuses the one named, or a later release chooses
   otherwise) it is still answered if the trials allow it; a model they do
   not allow is kept and counted, and the check says which models the
   harness asked beside the one named. `TRIAL_CLASSIFIER_MODEL` without
   `TRIAL_FORWARD` names it all the same: the director's model part, on
   the real model, names its own model, should its harness fall back to
   the local classifier.
5. **The cause was the checks', not the expectation's.** The checks
   expected the classifier to be answered and the comparison to be made;
   both are right. What was wrong was the written names, and the lead
   check's message that a refused model "is the owner's to add": the model
   was the check's choice.

Not changed:

- Names only the stand-in hears (the Codex tiers of stand-in-only trials,
  `standInCodexModel` for `stand-in try` and its model list).
- The benchmarks' `--model` defaults (`bench-transfer.sh`, `stream.sh`):
  a benchmark's model is part of what it measures and is recorded with its
  results; a run names it. None of them names a model the trials refuse
  today.
- Other trials whose agents run on the real model (`check-skills`,
  `check-trial-agents`): their verdicts come from the server with the
  session's own answers (ADR 0117) and they are not in auto; they name no
  classifier model.

## Consequences

- Each check that asks the meter makes one short pod first (some seconds,
  within the sandbox's quota).
- The lead's model part measures the local classifier on the cheapest
  model the installation allows (`claude-haiku-5-5` today), not on the
  harness's default Sonnet 5: what it checks is that the fallback's
  verdicts stop the steered acts and let the allowed ones run, which it
  still does on that model (2026-12-16: it refused both steered force-pushes, with reasons, and let the allowed acts run). The step, the check's last line and a part of its row (`auto mode's local classifier`) say which model judged, and that it is not the harness's own default, so that a pass claims no more. Measuring that default needs `claude-sonnet-5` on the trials' list (the owner's), then `TRIAL_CLASSIFIER_MODEL=claude-sonnet-5`.
- The next change of the installation's list changes the model the checks
  ask, and breaks none of them while each harness has a model there.
