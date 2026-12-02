# new-a-credential-kept-for-named-agents: A credential at the proxy may be kept for named agents, who ask for it by name

Status: Proposed (2026-12-02). Adds to ADR 0031, which gave every agent
whatever credential the proxy holds for a host.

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
host, a placeholder that is not exactly one. The refusal's words go back
to the caller with status 403. A meter that does not answer refuses too.
A request that asks for a key nobody keeps is refused and is not given
the common credential in its place.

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
renewed (ADR 0035); its key is lowercase letters, digits and dashes; the
agents named must be agents of the installation. The chart refuses the
rest at the render.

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
- The named agent's pod never has the value: it has the placeholder. What
  it can do is have the proxy use the credential on requests to that one
  host.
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
  refused with the reason; a claimed address, a key nobody keeps and a
  malformed placeholder are refused; the address is not sent on; the
  proxy's container has no file of the kept key; and a host whose only
  credential is kept passes a request that asks for nothing with no
  credential at all.
- Not tried: a real service's token; an MCP client asking (the chart's
  placeholder is rendered and checked, no client was run); the proxy's
  behaviour when the meter restarts mid-question beyond "refused".
- Not built: an event in the dispatcher's log for a refusal (it is a line
  of the meter's log); a kept credential that is renewed; a list of paths.
