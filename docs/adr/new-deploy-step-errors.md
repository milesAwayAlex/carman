# new-deploy-step-errors: A failed deploy says which step failed

Status: Proposed (2026-12-16). Adds to ADR 0019 (the deploy script) and
ADR 0030 (the chart); changes no accepted decision.

## Context

On the owner's machine a deploy exited 1 with no message of its own, twice
in one night: the machine's DNS was down, the step that signs in to the
registry (the cloud's command, to its token endpoint) failed, and only that
command's warnings showed. `scripts/deploy.sh` stops at the first failing
command (`set -e`) and most of its steps said nothing; the push's own error
was thrown away. A person reading the output could not tell which step it
was, whether it was the network, or that a second try a minute later would
pass.

## Decision

1. A step has a name a person reads: `registry auth`, `image build`,
   `push`, `render`, `apply`, `wait for rollout`, `record`. A failing step
   ends the script with the command's own exit code and says, last:
   `deploy: step NAME failed (exit N): COMMAND`. A step that passes
   names nothing after it. A step's command shows as written, except the
   sign-in, which shows by a function's name: its text may hold a token.
   (`scripts/deploy-steps.sh`, sourced by the script.) A step's stderr is
   shown when the step ends, not as it goes; its stdout is not held.
2. When a failed step's output reads as the network's (a name that did not
   resolve, a connection refused, reset or timed out, an unreachable
   network), a line says so and names the remedy: the network and DNS, then
   deploy again. The patterns are a list in one function; a miss only drops
   the hint.
3. Registry auth is a step of its own: `CARMAN_REGISTRY_AUTH`, the
   installation's command that signs this machine in to `CARMAN_REGISTRY`
   (set in `.local/bench.env`, like the registry), run before anything is
   built. Only this step is tried again: `CARMAN_REGISTRY_AUTH_TRIES` times
   (3) with `CARMAN_REGISTRY_AUTH_WAIT` seconds between (10), so a passing
   outage of half a minute is crossed and a real refusal costs twenty
   seconds. Build, push, apply and rollout are not retried: they change
   things, or take long, and the person is told what failed.
   A token that runs out during a long build is not signed in again.
4. `record` only warns, as before, and now says it is that step.

## Decided where no document said

All reversible (a default, a name, a variable):

- No variable of the script named the sign-in before; the script relied on
  the container runtime's own credential helper, whose failure showed only as
  "could not push". `CARMAN_REGISTRY_AUTH` is unset by default, so an
  installation that signs in some other way sees no change except that the
  push now shows its own error.
- Retried on any failure of that command, not only a network-looking one: it
  cannot tell an expired login from an outage, and three tries is cheap.
- 3 tries 10 seconds apart is a short bound, not an outage's length.

## Checks

`scripts/test.sh`: a stub step that fails is named with its exit code and
the network hint (and a refusal is not called the network); the script's
registry-auth step is tried three times and no more, and passes on a second
try. No requirement of `REQUIREMENTS.md` covers the deploy script.
