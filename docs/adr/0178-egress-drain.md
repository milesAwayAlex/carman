# 0178: The egress proxy hands over to the next one, and cuts no answer

Status: Proposed (2026-12-23). Changes how ADR 0072's meter ends
(decision 1, its ten seconds) and how the pod of ADRs 0031, 0035 and 0050
is replaced; rests on ADR 0153's tokens and ADR 0155's ask.

## Context

Every agent's connection to a model passes through one pod: the proxy
(Envoy), the meter beside it, and the renewals of the credentials that do
not last. A deploy that changes any of them replaces the pod. Where there
are renewals the Deployment's strategy was `Recreate`: a sign-in's refresh
token is good for one use, and two renewals must not use it at once. So the
old pod ended, waiting ten seconds for the answers under way, and then the
new one started.

Measured in a trial (a real Claude Code and a real Codex, `codex exec`,
each in a turn whose answer takes 45 seconds; one restart in the middle):

| | what a roll did |
|---|---|
| Claude's answer under way | cut 10 s after the signal, at 24 s of 45; the harness asked again within the turn and got the whole answer anew; the turn ended well after 80 s |
| Codex's answer under way | the same, at 25 s of 45; the turn ended well after 73 s |
| a new request | refused with a 503 for about 10 s, then its connection refused: about 12 s in all |
| a gap of 75 s | both turns still ended well, by the harnesses' own tries |

A cut answer is paid for twice, and what a harness survives is a matter of
its own patience: where every try fails, Codex gives up in under a minute
and Claude Code in about three and a half (`scripts/check-cut.sh`), the
turn then ends on an error, and ADR 0080 has to wake it. For this reason
deploys were held by hand until no turn was under way.

## Decision

**A roll starts the new pod first and lets the old one finish.** Nothing
is held, by a person or by the dispatcher, since nothing in the pod needs
to run alone.

1. **Surge.** `RollingUpdate`, `maxSurge: 1`, `maxUnavailable: 0`. The old
   pod is told to end only when the new one is ready, which it is when the
   meter has taken up what the one before it kept (45 s at most, where the
   dispatcher does not answer) and each renewal's first round is over,
   whatever came of it (100 seconds at most). Both serve for five seconds more
   (`minReadySeconds`), while the network learns of the new one.
2. **The meter drains.** Told to end, it goes on answering until nothing
   is under way and no request came for two seconds, 30 seconds at least
   and `egress.model.drainMinutes` (15; 1 to 20) at most; what is under
   way then is cut, and recorded with what had come of it. It sends its records as before (ADR
   0072), and again if more came. The pod's grace period is that bound and two
   and a half minutes.
3. **The proxy and the renewals outlive the meter.** They are sidecars in
   the cluster's sense (init containers with `restartPolicy: Always`): they
   end after the meter, which needs the one for its answers' way and the
   others for a credential that is renewed meanwhile. As the drain begins the meter tells the proxy, at its
   administration socket, to close each connection once its answer has
   ended (`/healthcheck/fail`), so that its client goes over to the new pod
   (an answer whose head was sent before is followed by one more on that
   connection, which is told whole too). The socket is a file in a volume the two containers alone
   share, which only their own user opens; no port, so nothing an agent can
   reach. Without a meter the proxy's container waits ten seconds before it ends,
   and what is longer than that is cut, as before.
4. **What two pods share is safe with two.** The table below.
5. **The deploy waits for the new pod, not for the old one.**
   `rollout status` returns when the new pod serves; the old one is at most
   about 16 minutes behind it, and a second roll during that time is a third pod.

### What two pods do at once

| what | with two |
|---|---|
| a renewal's sign-in (its refresh token good once) | a round of a renewal holds a lock (`flock`) in the home the pods share, five minutes at most, and either pod's rounds hand its own meter what the home holds. A round under way as its pod ends finishes, and hands on what it got. The volume is one node's at a time (`ReadWriteOnce`), and the new pod prefers the old one's node: on another node it waits for the volume, and the old pod, not yet told to end, serves (see Consequences) |
| the ask to renew at once (ADR 0155) | the meter told to end asks no more, the next one does; what is renewed reaches both by the home |
| which account is held; switching (ADR 0078, 0081) | the meter told to end decides nothing more, reads no account it does not hold, and does not tell the dispatcher which it holds. It still follows the log's word |
| sessions bound to accounts (ADR 0088) | each record and table names its meter. The meter told to end keeps its table at once and none after it. The next one takes up what was kept as it starts, and every ten seconds, for 25 minutes, what the other did since, by the log's order: a session it does not know is taken in, one the other moved off a refusing account is moved, and that account's rest is known. A person's word on the account stands above what either did before it |
| who the caller is to the dispatcher | the dispatcher took a token of no pod that was being deleted, so the records of a meter that drained for longer than a minute were refused, and lost. It now knows the proxy's pod as the meter until the time it was given to end is over; an agent's pod as before |
| the pod's tokens | the cluster gives a pod that ends no new one. They now last two hours, and are replaced at a fifth of that before their end: 24 minutes at least are left, which is what bounds the drain at 20 |
| use, limits (ADR 0064), a trial's day (ADR 0065) | each meter records what passed through it, once. Each counts a limit by the log and its own requests, so what the other has not sent yet (five minutes at most) can be spent beyond the limit, as after any restart |
| a credential kept for named agents (ADR 0168) | nothing kept in memory: each use is recorded before it is put on. `kept.ended` is one event, by its id |

### The first deploy

The pod from before does not take the lock and does not know the drain. The
deploy that brings this in therefore replaces it as before, once
(`Recreate`, said by the deploy), and sets the new strategy after it. That
is the last roll that cuts an answer.

## Consequences

- A deploy that changes the proxy needs no hold and no quiet moment. The
  same trial, rolled twice during the first of two 30-second answers: both
  turns ended well with each request asked once, the first answers told
  whole by the pod told to end, and none of over 200 new requests refused
  (`scripts/check-egress-roll.sh CONTEXT`, with `HARNESS=codex` for both
  harnesses).
- An answer longer than the drain's bound is cut. So is one whose agent's
  pod, or whose network, goes.
- What passes through the proxy to other hosts (a tunnel, a long download)
  is not the meter's, and the meter does not see it: it has the 30 seconds
  at least, and as long as answers of a model are under way. Its client
  asks again.
- During a roll the proxy's memory and processor requests are there twice,
  or more times where rolls follow each other within minutes.
- A roll waits for a first round of each renewal and for the meter: ten
  seconds in the trial, two minutes (each renewal) or five (the meter) before
  the cluster starts a container again.
- For some seconds, from the new meter's start until the old one is told to
  end, both decide. Where the meter switches accounts by itself, a switch
  that falls due just then is recorded, and told, twice; both make the same.
- On a cluster of several nodes, a new pod with renewals that finds no room
  on the old one's node cannot mount the volume, and the roll stands still:
  nothing is cut, and the deploy fails at its wait. Someone makes room, or
  deletes the old pod (it drains, and gives the volume up).
  A pod that is deleted or evicted, not rolled, is replaced at once but
  on another node only once its drain is over: new requests are refused
  meanwhile, as they were for up to 40 seconds before this.
- A renewal whose first round fails, or waits for the lock beyond the 100
  seconds, leaves the new pod without that credential until a round
  succeeds, as at any start; requests that need it are refused by their host
  meanwhile. The old pod is not kept for it: a sign-in that has ended would
  keep every deploy from finishing.
- A session new to both meters that asks the old pod and within ten seconds the
  new one can be placed twice, on two accounts: its small prompt cache is
  written once more. The next hearing changes nothing for it.
- A chart from before this, deployed after it (a rollback), is `Recreate`
  again, and its new pod waits until the old one has drained:
  `deploy/RECOVERY.md` says how to cut that short.
- It needs Kubernetes 1.29 for the sidecar and, without the meter, 1.30 for
  the wait.

## Not chosen

- **Holding new turns at the dispatcher for a roll.** It would stop work
  for as long as the longest answer, would not cover sessions at a terminal
  or subagents within a turn, and nothing needs it.
- **Two proxies always.** Limits, bindings and the renewal would be two
  at once all day, rather than for minutes with one of them leaving.
- **The renewals in a Deployment of their own.** The proxy and the meter
  would read their files over a shared volume or the cluster's API, which a
  renewal's token is kept from today; the lock is one line.
