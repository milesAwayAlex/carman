# 0085: A credential at the proxy may be kept for named agents, who ask for it by name

Status: Proposed (2026-12-02). Adds to ADR 0031, which gave every agent
whatever credential the proxy holds for a host. Added to by ADR
new-kept-limits (routes, a time, several hosts, and each use on record).

## Context

The egress proxy holds one credential for a host and header and puts it on
every agent's request to that host (ADR 0031). That fits a credential of
the installation's: a bot's token, a read-only key. It does not fit one
that is a person's: the owner's own token for a service reads everything
he can read there and writes as him, and belongs behind the agents that
work for him directly, not behind a job that reads what strangers wrote.
And such a token is often for a host that already has a credential every
agent uses (a bot's token for the same service), which the chart refused:
two credentials for one host and header.

## Decision

**An entry of `egress.credentials` may say whom it is for**: `for:
[AGENT, ...]`. Such a credential is *kept*: it is put on a request only
when the request asks for it by name and comes from a pod of one of those
agents. A host may have one credential every agent has (no `for`) and any
number kept, on the same header.

**A request asks by a placeholder that names the key**, where the
credential goes: `Authorization: Bearer held-by-the-egress-proxy.KEY`.
A request that asks for nothing gets what every agent gets, from any pod,
as before: a kept credential never replaces the common one by itself, so a
tool of a named agent that means to act as the installation's bot still
does. A placeholder is what a tool, a token variable or an MCP server's
configuration can all carry; the chart writes it into an agent's MCP
configuration where the server's host has a credential kept for that
agent.

**The proxy asks the meter.** For a request that asks, the proxy (its
external authorization filter, at that host's listener only) puts the
question to the meter beside it: the asking header, the address the
tunnel came from as the proxy itself appended it, and the host, in the
listener's own word. The meter knows whose pod has an address (as it does
for the model, ADR 0050), and answers with the header to set, or refuses:
a pod of another agent, no agent's pod, a key that is not kept for that
host, a placeholder that is not exactly one. A meter that does not answer
refuses too. A request that asks for a key nobody keeps is refused and is
not given the common credential in its place.

**The meter answers only when it is sure whose pod asks.** For this
question it does not answer from a table of addresses however old (as it
does for the model): the cluster's API must have confirmed the table
within three seconds, by a list or by word from its watch, and the pods
are listed again if not; when the API cannot be read, or two running pods
are listed with the address, the address is nobody's and the request is
refused. A list that was being read while the watch brought a change is
not put over the change. Of forwarded addresses it reads the last element
of the last line, which is the proxy's own. The proxy waits ten seconds
for the answer, longer than the meter waits for a pod that has just
started (eight).

**A refusal says little.** It goes back to the caller with status 403
and says that the key asked for is not one kept for the caller's agent at
that host: the same words whether the key is kept for others or for
nobody, never for whom, and a key that is not a key's shape is not
repeated. The meter's log has the whole of it.

**Where it is held.** The kept credential's value is a key of the same
secret (`egress-credentials`, put there by the same pipe), mounted into
the meter's container alone; the proxy's own container has only the keys
it adds itself, and never a kept one in its configuration or files. The
meter answers on a socket in a directory only the two containers share,
not on an address: a renewal's container in the same pod cannot ask. The
meter reads the value at each question and logs who was given which key,
and each refusal with its reason, never a value. The proxy's log says
which key a request asked for (`asked=KEY`).

**Limits of this version.** A kept credential needs the meter
(`agent.modelCredential: proxy` or `both`); it cannot be one that is
renewed (ADR 0035), at the model's own host, or in a header the proxy or
the connection uses (`Host`, `X-Forwarded-For` and the like); its key is
lowercase letters, digits and dashes; the agents named must be agents of
the installation. An entry says `host`, `key`, `header` and `for` and
nothing else: a mistyped word (`For`, `fors`) would otherwise render a
credential meant to be kept as one every agent has. The chart refuses all
of this at the render.

Not chosen:

- *The credential in the named agents' pods.* It is what ADR 0031 exists
  to avoid: a pod that holds it can send it anywhere.
- *Replacing the common credential for every request of a named agent.*
  Simpler, and wrong: the desk's notice would go out as the owner.
- *The request going through the meter*, as the model's does. The meter
  would become a second way out of the cluster for arbitrary hosts; here
  it only answers a question and the proxy stays the one way out.
- *A header of its own for asking* (`X-Egress-Credential`). Fewer clients
  can set a header than can set a token.

## What it does and does not keep

- Kept for an agent means: for every process in that agent's pods. A
  session there, and whatever it runs, can ask. It keeps the credential
  from *other agents'* pods, which is the line the installation draws
  when it names agents.
- Naming an agent names whoever may write to it. An agent whose
  `writtenBy` lists another, or whose sessions another's may write to,
  can be asked by that one to use the credential: a message starts a pod
  of the named agent, which may ask. Who may write to a named agent is
  part of who has the credential's use.
- The named agent's pod never has the value: it has the placeholder. What
  it can do is have the proxy use the credential on requests to that one
  host. That holds only while the host never gives a token back: a
  service with a call that echoes the request's headers, or one that
  issues further tokens to a caller holding this one, hands the pod a
  value after all.
- The mounts keep the value out of the proxy's own container's files and
  configuration, not out of its reach: that container shares the socket,
  and can put the question to the meter itself. The two containers are
  one pod and one trust; the socket keeps the *other* containers of the
  pod (the renewals) and everything outside it from asking.
- On a host with a kept credential the proxy removes a caller's own
  `X-Forwarded-For` before the host is called (it holds the pod's
  address there); on other hosts it is passed as before.
- The meter knows a caller by its pod's address. In the moment an address
  passes from an ended pod to a new one the meter may still know the old
  owner; the same holds for the model's credential today.
- Nothing limits which paths of the host a kept credential is used on.
- What a named agent does with what it reads is not the proxy's to see.

## Consequences

- An installation with no `for` renders exactly as before: no filter, no
  socket, no mount.
- The proxy's configuration gains, for a host with a kept credential, the
  external authorization filter and routes that turn filters off per
  route; both are checked against the real proxy in a trial.
- Tried in a trial with the real proxy and meter and an echo outside the
  cluster (`scripts/check-kept-credential.sh`, made-up values): a request
  that asks for nothing carries the common credential from either agent's
  pod; asked for by name from its agent's pod, the kept one is on the
  request and the common one is not; from the other agent's pod it is
  refused, also when it claims the first pod's own address, in one line
  and in two; a key nobody keeps and a malformed placeholder are refused; the address is not sent on; the
  proxy's container has no file of the kept key; and a host whose only
  credential is kept passes a request that asks for nothing with no
  credential at all.
- The trial's host is an echo outside the cluster (httpbin.org unless
  `ECHO_HOST` says another), so the check fails when that is away. An
  echo of the trial's own was considered: the proxy calls a credential's
  host over TLS checked against the public authorities, on port 443, and
  an echo inside the cluster would need a way to turn that off, which is
  not a switch to add to the proxy for a check.
- Not tried: a real service's token; an MCP client asking (the chart's
  placeholder is rendered and checked, no client was run); the proxy's
  behaviour when the meter restarts mid-question beyond "refused".
- Not built: an event in the dispatcher's log for a refusal (it is a line
  of the meter's log); a kept credential that is renewed; a list of paths.
