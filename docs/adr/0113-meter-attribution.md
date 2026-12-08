# 0113: The meter charges a lifecycle session by its pod, passes only what it counts, counts a cut answer's output, and holds trials to tokens

Status: Proposed (2026-12-08). Adds to ADR 0050 (the meter), ADR 0064
(limits at the proxy), ADR 0065 (trials reach the model) and ADR 0099
(the session lifecycle's records take the meter's).

## Context

Two reviews found four ways past the meter's limits.

1. **A task's budget was charged by the session id the caller sends.**
   The meter's record said, by `X-Claude-Code-Session-Id`, what each
   session used, and the lifecycle's records charged a task only for an
   id that was a session of theirs. A harness started inside a session's
   pod (`child-harness`, `claude -p`) has an id of its own, which no
   record has: what it used was charged to nobody's task. A process that
   sent another session's id charged that session's task instead. One
   record also said at most 16 sessions, so child sessions could take
   the places of others. The proxy's own limit (`proxyLimit`) was not
   affected: it is keyed on the pod.
2. **Only `POST /v1/messages`, spelled exactly, was counted.** Every other
   path of the model's host was passed with the credential on and no
   limit, count or trial's list of models: batches, an older endpoint,
   and `/v1/messages` in another spelling (case, doubled slashes, dots,
   escapes) that the meter's comparison missed and that the API, or
   something between, may read as a message.
3. **An answer cut before its last event was counted without its
   output.** A stream says its output in `message_delta`, its last usage
   event; a caller that closed the connection after the content and
   before it was counted with the input of `message_start` and an output
   of about one token. A whole answer cut before its `usage` was not
   counted at all.
4. **A sandbox pod that says it is a trial's reaches the model outside
   its agent's limit.** The trial's port knows a caller by its pod's
   labels `trial` and `agent` (ADR 0065), which a pod in the sandbox
   sets itself, and agents may make any pod there. Its use is
   `trial/TRIAL/AGENT`, held by the trials' list of models and count of
   requests, and by no count of tokens.

A lifecycle pod is made by the session runner for one session (labels
`lifecycle: session` and `session: ID`, ADR 0099), in the installation's
namespace, where agents make no pods; the runner already takes those
labels as the pod's identity for messages and tasks (`Claim`). The meter
knows the pod a request comes from by its address (ADR 0050, 0087).

## Decision

**A lifecycle session is charged by its pod.** The address table gives
the meter, for a pod with `lifecycle: session`, the session its label
names. Every answer to that pod is charged to that session in the
record's `seen`, whatever id the request names: a child harness's use is
the session's, and so its task's. The id a request names is a hint inside
the pod only: a request naming the pod's own session (and not marked a
side request) is its main conversation, whose last request and prompt
size the record says; any other is counted in its weight alone. A pod
made for no session says nothing by session, so no request names its way
into a task's budget. On the installation's port for trials (`Trials`),
where sandbox pods label themselves, no pod has a session. A trial's own
meter (`TRIAL_PROXY`, ADR 0068) reads its sandbox as its own namespace
and takes the lifecycle labels there at their word: a pod in the sandbox
can charge that trial's sessions, and nothing of the installation's. A record is one pod's, so it now says
one session at most; the cap of 16 stays, as a guard on its size.

**The meter passes only what it counts or knows to spend nothing.** A
path is taken as it decodes (the harness escapes values in some paths
under `/api/`, and `/v1%2Fmessages` is a message); one that then has `.`
or `..` segments or doubled slashes is refused. Of the rest it passes
`POST /v1/messages` (a trailing slash taken off), which it counts and
limits; `POST /v1/messages/cache_touch`, the harness's keepalive of a
prompt cache, counted and limited as a message, as a side request of its
session that binds none (an answer with no usage is counted as a request,
`unread`); `POST /v1/messages/count_tokens`, which spends nothing; the
harness's own requests under `/api/`; and reads (`GET`, `HEAD`,
`OPTIONS`) elsewhere. A request under `/v1/messages/` other than those
(batches), `/v1/messages` in another case or by another method, and any
other write is refused with a 402 whose words name the method and path,
counted as `unpassed` in the pod's record and logged with the path, so
that an endpoint a new harness needs is found at its first use. This
applies to the trial's port as well. Harness 2.1.326 was measured to send
only `GET` under `/api/`, `HEAD /api/hello` and `POST
/v1/messages?beta=true` (ADR 0050, 0065). Endpoints the harness has,
behind its own switches, that stay refused: `/v1/code/*`, `/v1/design/*`,
first-party MCP over `POST` on the API's host, `/v1/files` and
`/v1/privacy-consents`.

**A cut answer is counted with what came of it.** A stream that ends
with no `message_delta` usage, and a whole answer that ends before it
could be read, are counted with an output of one token for every three
bytes of content that reached the caller (text, tool input and thinking
of the deltas; the bytes of a whole answer), or the output said so far,
whichever is more; such an answer is counted in the record's `cut`. A
token is about four bytes of English: the estimate errs high, which for
a limit is the side to err on. An answer cut while the API still
generates may have cost more than reached the caller; that is not seen.

**Trials together are held to a count of weighted tokens a day**
(`egress.model.trials.tokens`, 4,000,000 as shipped and wherever it is
not said, 0 for none), beside
the list of models and the count of requests, and taken back from the
log after a restart as the count of requests is. Tying a trial's
identity to something its pod cannot set was considered and not done:
the agents are who stand trials up (`scripts/trial.sh`, with their own
rights over the sandbox), so a pod, a service account, a configmap or a
Deployment that marks a trial is one an agent can make by hand. The
trials' port is therefore taken as what it is, a door for whatever runs
in the sandbox, held by its own limits and not by any agent's; whose
trial it was stays the pod's word, recorded as before.

## Consequences

- A task's usage counts what child harnesses in its pod used, and no
  session's usage moves by what another pod claims. The bindings to
  accounts (ADR 0088) still go by the id a request names: they choose an
  account for a prompt cache, which is per conversation, and charge
  nobody.
- A standing agent's pod is held only by its `proxyLimit`, as before;
  sessions there are not lifecycle sessions and are said by no record.
- A client that cuts its answers is counted near what it read. Input of
  a whole answer cut before its `usage` is not known and not counted.
- A new endpoint the harness needs is refused until it is added to the
  meter's list: the refusal is a 402 that says the path.
- The trials' token limit is for all trials together, so one trial can
  spend the others' day, as with the count of requests.
- Tests: `TestR10MeterChargesThePodsSession`,
  `TestR10AddressesSayThePodsSession`,
  `TestR10MeterRefusesWhatItDoesNotCount`, `TestR10MeterCountsACutAnswer`,
  `TestR10TrialsHeldToTheirTokens`; `scripts/test.sh` checks the chart
  holds trials to tokens by default.
- The harness's prompt-cache keepalive (`/v1/messages/cache_touch`) names no
  model, so on the trial port, where every request must name an allowed
  model, it is refused with a 402; trials lose only the keepalive.
- A path escaped twice (`%252e%252e`) decodes once to a clean path and
  passes; it would reach a counted endpoint uncounted only if the API
  decoded twice. Accepted.
