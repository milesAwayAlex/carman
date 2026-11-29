# new-an-account-held-for-named-agents: Beside the account the proxy holds for everybody, one may be held for named agents

Status: Proposed (2026-11-29). Adds to ADR 0078's manual mode.

## Context

An installation with two accounts for the model had one with half its
week unused and hours to its reset, and work that could use it (trials'
runs, on models that account still had). Holding that account at the
proxy would have moved every standing session to it: each conversation
loses its prompt cache at a change of account, and that account had none
of the strongest model left, which the sessions use.

## Decision

In the manual mode (`egress.model.accounts.mode: manual`) an account can
be held for agents by name, beside the one held for everybody.

- `dispatcher account hold NAME --for AGENT,AGENT 'WHY'` and `dispatcher
  account release --for AGENT,AGENT`, for whoever may change the account
  held (ADR 0078). Recorded as `model.account.agents` (the account, the
  agents, who and why, or the release); what holds now is the log's
  events in order. `model.account`, the account held for everybody, is
  not touched, so everything that reads "the account held" reads as
  before.
- The meter, which knows the agent of the pod a request comes from, sends
  a named agent's requests out on that account and all others on the
  account held. An agent is named by its own name or by the first part of
  it: a trial's agents are `trial/TRIAL/AGENT` at the meter, so `trial`
  names every trial's and `trial/TRIAL` one trial's. The meter's door for
  trials chooses the same way.
- **No falling back.** A request the named account refuses is refused as
  it is; none goes out on the other account. An account the meter has no
  credential for is refused by the command, and a name the log holds for
  one is not followed.
- **Readings say their account.** Each answer's standing is recorded with
  the account it went out on, a trial's too (their answers were not read
  before). `dispatcher status` shows the account held as before and each
  other account apart, by the readings that say they are its; the plan
  sorts readings by what they say (ADR 0077).
- Only the conversations of the agents named lose their prompt cache; the
  command says so, and with a session of theirs in a turn it needs
  `--now`.
- Nothing here runs by rule: it is held until released. A meter that
  starts takes it from the log, as it takes the account held.

## Consequences

- An account's unused room can be spent on chosen work without moving
  anybody else.
- A named agent has only that account: when it is used up or lacks a
  model, its requests fail until it is released. Nothing releases it at
  the account's reset.
- The usage reading job and the queue judge the account held for
  everybody; work sent to a named agent is not held back for the standing
  of the account it will go out on.
- What an agent's pod used is recorded by agent and model, not by
  account; which account it was is known from the time it was named.

## The checks

`internal/dispatch/meter` (`TestAccountsHeldForNamedAgents`): who goes out
on which, a trial by its first part, no fallback after a refusal, the
release, and nothing of it outside the manual mode. `internal/dispatch/api`
(`TestAccountHeldForNamedAgents`): the command through the API, who may,
what is refused and what is recorded. `scripts/check-account.sh CONTEXT`,
its last step: in a trial with two made-up accounts, the second is held
for one agent; its calls go out on it and another agent's stay; a reading
says it is of the second account and `dispatch status` shows it apart; a
call that account refuses is refused and goes nowhere else; released, its
calls go out on the first again.
