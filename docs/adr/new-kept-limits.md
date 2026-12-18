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
is left is decoded once and matched.

**Where routes are named, a request carries only the headers that say
how its body is shaped and what it accepts.** A host may take a method,
a path or a host from a header (`X-HTTP-Method-Override`,
`X-Original-URL`, `X-Forwarded-Host`, `Forwarded`, and others no list
of refusals would finish), so the meter refuses a request with any header
not on a list of what is allowed: the `Accept`, `Content-*`, `If-*`,
`Cache-Control`, `Pragma`, `Date`, `Expect`, `User-Agent`, trace and
connection headers, the proxy's own, the credentials' own headers of that
host, and those the entry names (`headers: [x-name, ...]`, lower case,
only with `allow`). The proxy passes the meter every header's name and
value for this. A header spelled with `_` (which some hosts read as with
`-`) is refused by the proxy itself on a host with a limited credential
(`headers_with_underscores_action: REJECT_REQUEST`, for that host's
other requests too). A query parameter whose name, decoded whole as a
framework decodes it, has `method` in it is refused, and so is one whose
name does not decode. Inside the tunnel the listener of a host with a
kept credential speaks HTTP/1 alone (`codec_type: HTTP1`; the TLS offers
`http/1.1` already), so that the meter is asked of the request line the
host is sent, with no translation from HTTP/2 between (whose `:path`
may hold bytes the question to the meter would show cleaned).

**A limited credential's request is bounded, and its answer is not a
way around the limits.** On its route a request lasts five minutes at
most (`max_stream_duration`), so that `until` bounds when a write is
done and not only when it began (a body sent slowly would otherwise
carry a grant of before the end into the hours after it), and the
host's `Set-Cookie` is taken off the answer: a session the host makes
from the owner's sign-in would be the agent's to use with no
placeholder, no route, no until and no record. A kept credential with
no limits is as before (an MCP server's stream is not cut).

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

**`allow`, `until`, `hosts` and `headers` are for a kept credential
alone.** An entry without `for` that says any of them is refused at the render: on a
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
when; the names of the query's parameters and a digest of the query;
for a path past 200 bytes, its length and a digest) to the dispatcher's
log *before* it says yes, and says no (429, "could not be put on record",
which a caller may ask again; a 5xx would reach the caller as a bare 403)
when the
dispatcher does not take it within 1.5 seconds, or when the meter has no
dispatcher. A kept credential therefore needs the dispatcher
(`dispatcher.enabled`; the chart refuses one without). The meter's yes
carries the grant in a header the proxy keeps as the request's metadata
(`dynamic_metadata_from_headers`) and never sends on; when the host
answers, a Lua filter on that host's listener says the grant and the
status to the meter at its socket (`POST /answered`), and the meter
writes `kept.used` again, step `answered`, with all of the put's fields
and the status. A use whose answer is not said within six minutes (the
caller went before the answer) is recorded with no status, saying that
the request may have been done, and so is each the meter holds as it
ends. Nothing of the request's headers or body is recorded, nor the
query's values. Refusals are `kept.refused` (key, host, agent, pod,
address, method, path, why): in a minute at most 30 of each caller and
300 of all, and past that still the first of each caller, key and kind
of reason, so that one pod's refusals cannot keep another's out of the
log; the rest are in the meter's log alone and counted, by whose, into
the next one recorded. What waits for the dispatcher is bounded (5000 records; an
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
  meter does not see bodies. Nor is a target in the query: the query is
  no part of the match, so a host that takes what a write acts on from
  the query is as wide there as its query (the record has the
  parameters' names and a digest of the query).
- What an answer carries in its body (a token an allowed route returns,
  an export of keys) is the agent's; only `Set-Cookie` is taken off. A
  route whose answer is a credential is as wide as that credential.
- A request granted before `until` may be done up to five minutes after
  it. The meter's clock is the one that counts.
- A named agent can keep a status off the record by going before the
  answer; the put is on record, and its answered step says the request
  may have been done.
- Requests with and without the kept credential share the proxy's
  connections to a host. A disagreement between the proxy and a host on
  where a request ends could let one ride on another's line; none is
  known for HTTP/1 in the proxy's version, and a pool of its own for the
  kept routes is left for when one is.
- The proxy's version (v1.33.0) has later patch releases fixing its Lua
  runtime; the script here takes nothing of the agent's but the status,
  and moving to the latest patch release is left to the next update of
  the proxy.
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
- A kept credential needs the dispatcher. A key with `.at.` in it is
  refused, and so is a credential in a header the proxy uses for this
  (`x-egress-kept-grant`, `x-egress-status`, the override headers). The
  meter reads its list strictly: a word it does not know, or an empty
  `allow`, and it keeps nothing.
- Tests: `TestR3KeptCredentialOnlyOnItsRoutesAndTime`,
  `TestR10KeptCredentialUseOnRecord`, `TestR10KeptRecordsUnderLoad`,
  `TestR10KeptRefusalsNotCrowdedOut`, `TestR3KeptCredentialHeldToItsHeaders`
  and `TestR3KeptRoutesAsWritten` in
  `internal/dispatch/meter`; `TestR10_OnlyTheMeterRecordsAKeptCredentialsUse`
  in `internal/dispatch/api`; `TestR10AKeptCredentialsEndIsToldOnce` in
  `internal/dispatch/notice`; the chart's checks in `scripts/test.sh` (the
  hosts, the meter's list, each listener asking for its own host's keys,
  the report, and what is refused at the render). In a trial with the
  real proxy and meter and an echo outside the cluster
  (`scripts/check-kept-credential.sh`): the routes passed, each kind of
  refusal (another method and path, the prefix itself, traversal, encoded
  dots and slashes, double encoding, `//`, `;`, an override by header and
  by query, a header off the list, one spelled with `_`, another agent),
  the host's `Set-Cookie` taken off, the records with their statuses in the
  trial's log, and the end after a near `until`, recorded and its notice
  made.
