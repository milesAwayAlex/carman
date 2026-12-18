# new-kept-limits: A kept credential limited to named requests and a time, its use on record

Status: Proposed (2026-12-18). Adds to ADR 0085 (a credential kept for
named agents, asked for by name), which said "nothing limits which paths
of the host a kept credential is used on" and left "a list of paths" and
"an event in the dispatcher's log for a refusal" unbuilt.

## Context

A person's own sign-in kept at the proxy for named agents (ADR 0085) can
do everything that person can do at the service. The task it is kept for
may need a handful of requests: a few writes and the reads that check
them, for a few days. ADR 0085 keeps the credential from other agents'
pods and out of every pod; it does not keep the named agents to the task,
and nothing says afterwards what was done with it. The real use that
asked for this: two agents, seven hosts, each with its own token, the
same four requests (a GET and a PUT on two paths) and the same end.

## Decision

**An entry may name the requests its credential may be put on.**
`allow: [{method: PUT, path: /v1/x}, {method: GET, path: /v1/y/*}]`.
A method is exact, in capitals. A path is exact, or a prefix written
ending `/*`, which takes every path under it (`/v1/y/a`, `/v1/y/a/b`) and
not the prefix itself (`/v1/y/`, `/v1/y`). No regular expressions, no
other `*`. A path as written is plain: from `/`, no `%`, `?`, `#`, `;`,
`\`, space, `//`, or a segment of dots alone; the chart refuses any other
at the render and the meter again as it starts. With no `allow`, any
request (ADR 0085 as it was).

**The request's path is read as a host would, and one that does not
normalise is refused.** The meter takes the target as the proxy passed
it, never cleaned or decoded by its own server, cuts the query (no part of
the match) and refuses: a path not from `/`; a fragment; a byte that is a
control, a space or outside ASCII; a backslash; a `;` (path parameters,
which some servers read into a segment: `..;/`); a `%` not followed by two
hex digits; an encoded `/`, `\`, `.`, `%` (double encoding), `;`, `?`,
`#`, a control, a space or a byte outside ASCII (overlong forms of `.`);
and, decoded, a `//` or a segment of dots alone (`.`, `..`, `...`). What
is left is decoded once and matched. A request that names another method
than its own by the headers or query parameters some servers take for
one (`X-HTTP-Method-Override`, `X-HTTP-Method`, `X-Method-Override`;
`_method`, `$method`, `$httpMethod` and those three as parameters, a
parameter's name read decoded whole, as a framework reads it, and one
that does not decode refused too) is refused where routes are named: the
proxy passes those headers to the meter's question.

**An entry may say when it ends.** `until: 2026-12-31T00:00:00Z`
(RFC 3339). From that instant the meter puts the credential on nothing
and refuses each request that asks for it, saying it has ended. The
meter records the end once (`kept.ended`, its ID the key's and the
until's, so a meter that starts again after it, or two at once, make one
event), and the dispatcher tells the owner, once, which credential ended,
for whom and where, and how its secret is removed. The chart refuses an
`until` in the past at the render: an installation whose credential has
ended does not deploy again until its entry is taken out, which is the
reminder that the secret is to go too.

**`allow`, `until` and `hosts` are for a kept credential alone.** An
entry without `for` that says any of them is refused at the render: on a
credential every agent has they would read as limits the proxy does not
apply (only the meter applies them).

**Several hosts: one entry, `hosts: {HOST: KEY, ...}`, in place of `host`
and `key`.** Chosen over one entry per host naming the same key, which
would repeat `for`, `allow` and `until` on each entry and let them
disagree. The entry's `for`, `allow`, `until` and `header` are every
host's. A key under one host is put on that host's requests alone; a key
under two hosts is one secret shared by them (one value, one record of
limits). A key named by two entries is refused. So the use that asked
for this is one entry: `for`, `until`, four routes, seven lines of hosts.
That a key never goes to another host holds by two things: each host's
listener asks for the keys of its own host alone (its routes), and the
meter puts a key on a request only where the host the listener says is
one of the key's hosts.

**Its own agent is told why.** A refusal to a pod of an agent the
credential is kept for says which key, method and path and why (another
method or path, a path that does not normalise and how, a method
override, ended). To any other pod it says as little as before (ADR
0085: not for whom, nor which keys are kept).

**Every request a kept credential is put on is on record, and none is
put on unrecorded.** The meter writes `kept.used` (step `put`: a grant,
the key, the host, the agent, its pod, the method, the normalised path,
when) to the dispatcher's log *before* it says yes, and says no (503,
"could not be put on record", which a caller may ask again) when the
dispatcher does not take it within 1.5 seconds, or when the meter has no
dispatcher. A kept credential therefore needs the dispatcher
(`dispatcher.enabled`; the chart refuses one without). The meter's yes
carries the grant in a header the proxy keeps as the request's metadata
(`dynamic_metadata_from_headers`) and never sends on; when the host
answers, a Lua filter on that host's listener says the grant and the
status to the meter at its socket (`POST /answered`), and the meter
writes `kept.used` again, step `answered`, with all of the put's fields
and the status. A use whose answer is not said within an hour (the
caller went before the answer) is recorded with no status and why, and
so is each the meter holds as it ends. Nothing of the request's headers
or body is recorded, nor its query. Refusals are `kept.refused` (key,
host, agent, pod, address, method, path, why), at most 30 a minute; past
that they are in the meter's log alone and counted into the next one
recorded. What waits for the dispatcher is bounded (5000 records; an
end is taken past the bound, and told only once it is taken), a record
the dispatcher refuses for what it is (a 4xx but 408 and 429) is dropped
and said in the meter's log rather than hold up the rest, and past 10000
uses waiting for their answers a request is refused as one that cannot
be put on record. The meter ends its records after its listeners have
drained, so that answers said while they drain are taken, and waits for
them (ten seconds at most). `kept.*` are written by the meter (its role, beside `model.*`)
and the owner; an agent's are refused. The owner and the log's readers
read them with `dispatcher log --type kept.used` (and `kept.refused`,
`kept.ended`).

Not chosen:

- *The status from the proxy's access log.* It has it, and the dispatcher
  cannot read it; an access logger that posts to an address is gRPC
  (`http_grpc`), a dependency the meter does not have.
- *The request through the meter* (it would see the status itself): ADR
  0085 refused the meter as a second way out.
- *One record per request, written with the answer.* A use the meter
  granted and then lost (a restart between the yes and the answer) would
  be on no record. The put before the yes is the record that cannot be
  missed; the answer adds to it.
- *Envoy's own path normalisation* (`normalize_path`, `merge_slashes`,
  `path_with_escaped_slashes_action`) on the listener. It changes what
  the host is sent, for every request of that host, the common
  credential's too, and it does not refuse what it does not normalise:
  the meter refusing leaves the request as the agent wrote it, or none.
- *Per-host routes in one entry.* The use has none; another key is
  another entry with its own `allow`.

## What it does and does not keep

- A named agent can make exactly the requests named, on the hosts named,
  until the time named, and each is on record with its answer. It can
  still make them as often as it likes, with any body: a route that takes
  a batch of operations, or a query language, is as wide as the
  operations it takes.
- The match is the meter's reading of the path. A host that reads a path
  otherwise (decodes twice, takes `+` or a case-folded path as another,
  maps an alias) is not covered beyond what is refused above; every
  encoding of `/`, `\`, `.` and `%` is refused for that reason.
- A method override in the body (a form's `_method`) is not seen: the
  meter does not see bodies. Override headers other than the three named
  are passed.
- A request granted before `until` may be answered after it. The meter's
  clock is the one that counts.
- An ended credential stays in the secret until a person takes it out
  (the notice says how); the meter puts it on nothing meanwhile.
- The record needs the dispatcher: while it is away no kept credential is
  put on anything (the model and other credentials are not affected).
  A status lost (the proxy's report not taken: a restart of the meter
  between the answer and the report) leaves the put on record, and an
  answered step with no status.
- The log's readers see each use's method and path; a path with an
  identifier in it is theirs to read. Neither carries the credential.
- ADR 0085's other limits stand (a host that echoes the request's
  headers hands the value to the caller; the proxy's container can ask
  the meter itself).

## Consequences

- The meter's list (`METER_KEPT`) says `hosts` (a list) in place of
  `host`, and `allow` and `until` where set; the meter takes `host` too.
- A host with a kept credential has, beside ADR 0085's filter, the
  override headers passed to the meter, the grant kept as metadata, and
  a Lua filter that reports the answer. Its listener and clusters are
  named for its first key, or, where that key is shared and named another
  host's already, for it and the host's place (`KEY.at.N`).
- A kept credential needs the dispatcher.
- Tests: `TestR3KeptCredentialOnlyOnItsRoutesAndTime`,
  `TestR10KeptCredentialUseOnRecord`, `TestR10KeptRecordsUnderLoad` and
  `TestR3KeptRoutesAsWritten` in
  `internal/dispatch/meter`; `TestR10_OnlyTheMeterRecordsAKeptCredentialsUse`
  in `internal/dispatch/api`; `TestR10AKeptCredentialsEndIsToldOnce` in
  `internal/dispatch/notice`; the chart's checks in `scripts/test.sh` (the
  hosts, the meter's list, each listener asking for its own host's keys,
  the report, and what is refused at the render). In a trial with the
  real proxy and meter and an echo outside the cluster
  (`scripts/check-kept-credential.sh`): the routes passed, each kind of
  refusal (another method and path, the prefix itself, traversal, encoded
  dots and slashes, double encoding, `//`, `;`, an override by header and
  by query, another agent), the records with their statuses in the
  trial's log, and the end after a near `until`, recorded and its notice
  made.
