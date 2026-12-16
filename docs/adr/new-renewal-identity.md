# new-renewal-identity: Only the renewal beside the proxy raises a renewal that failed; a check reaches nothing of the installation

Status: Proposed (2026-12-15). Amends ADR 0148 where the renewal of
Codex's sign-in tells of a failure with the agent role's shared token,
holding `renewal.failed` to one writer the way ADR 0116 holds
`usage.observed`. Uses ADR 0045's pod tokens and ADR 0050's meter label.

## Context

On 2026-12-15 the owner was told nine times (05:58Z to 06:27Z, and
10:52Z) that the Codex sign-in the egress proxy holds had ended and that
its renewal kept failing. The sign-in was good: `codex-check` passed
through the day and Codex's use was metered. The events carried the
shapes of a stand-in: `status 401 refresh_token_reused`, then `status 502`
a second later, each with a token running out a minute after.

They came from `scripts/check-codex-credential.sh` run by hand in an
agent's pod, as sessions run one row of the check matrix to try their
slice. The check runs `deploy/agent/codex-credential` against a stand-in
for the sign-in service; its parts before the one that tries the alarm
ran it with the pod's environment, which names the real dispatcher and
holds the agent role's shared token, and with the real dispatcher's
client on the path (the check's stand-in for it was written only later).
The renewal's refusals there were told to the dispatcher, which took
them, and its notices told the owner. Reproduced in an agent's pod with a
client that records what it is asked: two `renewal.failed`, as above.
The log does not say which session ran it: the shared token names no
pod, and the events say only `agent/codex-credential`. The times match
sessions building and reviewing the renewal's alarm (slice
`codex-renew-alert`) and, at 10:52Z, sessions trying Codex's columns of
the matrix.

Two holes made it:

1. **A check inherits the installation it is run beside.** `scripts/test.sh`
   clears the variables that name the dispatcher, the memory, the cluster
   and the proxy (`scripts/clean-env.sh`) for everything it runs, and every
   package's tests clear them too. A check run by hand, or by
   `scripts/check-parity.sh`, cleared nothing: a part of it that runs a
   command of the platform against a stand-in reaches the real service
   wherever the check forgot a stand-in.
2. **Anyone with the shared token may raise the alarm.** `renewal.failed`
   is an alarm to the owner (a person must sign in again, by hand, on the
   owner's machine), and the dispatcher took it from any holder of the agent
   role's shared token, which every agent's pod has. ADR 0148 chose that
   token for the renewal's container knowing it was wide; it did not weigh
   who else holds it.

## Decision

**A check reaches nothing of the installation it is run beside, unless it
is a check of an installation by design.** `scripts/harness.sh`, which
every row of the matrix sources before anything else, takes those
variables out of the environment (`scripts/clean-env.sh`, the same list as
`scripts/test.sh` and `internal/testenv`) and puts the checks' stand-in for
`notify-owner` first on the path. A check of an installation by design (one
that names `CONTEXT`: a trial in the cluster it names, or the installation
itself) says `harness_installation 'WHY'` next, and has its environment
back as it was; so do the benchmarks on the owner's model account and
`scripts/consolidate.sh`, which writes to the memory by design.
`scripts/test.sh` holds every `scripts/check-*.sh` to sourcing it first and
to naming `CONTEXT` where it says `harness_installation`, and proves with a
made-up check that the environment is cleared and given back.
`check-codex-credential.sh` also has its stand-in for the dispatcher's
client first on the path from its start, and `scripts/test.sh` runs it as
in an agent's pod (the installation's address and shared token set, clients
that record on the path) and fails if any is called.

**`renewal.failed` is taken from the renewal beside the egress proxy, by
that pod's token for its renewals, and from the owner; from anyone else it
is refused (403) and the refusal recorded.**

- The egress proxy's pod gets a second projected token, audience
  `dispatcher-renewal`, mounted in the renewal's container (`renew-codex`)
  alone; the meter's token (audience `dispatcher`) is not mounted there,
  and the renewal no longer has the shared token. `codex-credential` reads
  the token from the file `DISPATCHER_TOKEN_FILE` names at each tell (the
  cluster replaces it hourly), and never tells with `DISPATCHER_TOKEN`.
- The dispatcher verifies it as it verifies any pod's token, and takes it
  only from a pod it knows as the meter's (label `dispatcher-role: meter`,
  no agent); from any other pod the token proves nothing. Such a caller
  has the role `renewal`, which reaches `POST /v1/events` alone and emits
  `renewal.failed` alone.
- A `renewal.*` event from any other caller (the shared token, an agent's
  pod by its own token, the meter) is refused and recorded as
  `renewal.refused`: who sent it (the pod and agent where its token names
  them, else the shared token), its ID, source and data. Nobody is told;
  whoever reads the log sees it.

Three ways to know the renewal were open. The meter's own token in the
renewal's container is ADR 0116's way exactly, but gives the container
that holds the sign-in the meter's ways too: the readings admission acts
on, and the bindings that move sessions among accounts, which is why ADR
0148 did not take it. A token of its own made by the chart is a new
secret to keep in step across the chart and the dispatcher, readable by
whoever reads the namespace's secrets. A second audience for the pod's
own token needs no secret, the cluster vouches for the pod, the container
that mounts it is its only holder, and the dispatcher already trusts the
label that makes a pod the meter's. The third is taken.

## Consequences

- The events' ID and source are `renewal/codex/SINCE/KIND` and
  `renewal/codex-credential` (they were `agent/renewal/...` and
  `agent/codex-credential`); the notices are composed as before.
- Rollout: the dispatcher first, then the proxy's pod (one chart upgrade
  changes both; the order is which comes up first). A new proxy's pod with
  an old dispatcher has its renewal token refused (401: not for the
  dispatcher); an old one with a new dispatcher tells with the shared
  token, refused (403) and recorded. Neither tells the owner anything
  false; in both a real failure is not told while it lasts: the renewal
  says on its log and in its status that the owner could not be told, and
  tells again after its wait (`CODEX_RENEW_RETRY`), so a tell is at most
  one wait late once both are new. A new renewal given a dispatcher's
  address and no `DISPATCHER_TOKEN_FILE` (a chart of before this) says so
  on its log once in a row of failures.
- A refused `renewal.*` is recorded once a minute for each sender and
  type, with how many more were refused since, and with what the caller
  said cut short (its data up to 4 KiB, the rest to 200 characters).
- The record names a pod only where the caller showed its pod's own
  token. `dispatcher emit` shows the shared token, so a stray tell from
  an agent's pod, as on 2026-12-15, is recorded as the shared token's; its
  ID, source and data say what sent it.
- Who may make a pod labelled `dispatcher-role: meter` in the
  dispatcher's namespace rests on that namespace's access rules, as the
  meter's identity does.
- The trust put in the label `dispatcher-role: meter` is the meter's
  already: whoever can make a pod in the dispatcher's namespace so
  labelled is the meter now, and can be the renewal. Agents make no pods
  there.
- A check of an installation by design still has the environment it is run
  in, all of it; keeping its stand-ins apart from it is its own care. So do
  the benchmarks and `consolidate.sh`, which `scripts/test.sh` does not
  hold to naming `CONTEXT`. `scripts/check-parity.sh` sources no
  `harness.sh` (each row it runs clears its own), and `kubectl` still reads
  the user's own configuration. A check run by hand leaves a small
  directory for the stand-in of `notify-owner` in the temporary directory,
  removed by a later run after a day.
- The owner can still emit `renewal.failed` (to try a notice); the owner's
  machine cannot.
