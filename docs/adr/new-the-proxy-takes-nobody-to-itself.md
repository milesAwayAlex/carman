# new-the-proxy-takes-nobody-to-itself: The proxy takes nobody to itself, and the meter is asked at a socket

Status: Proposed (2026-12-02). Adds to ADR 0031 (the proxy and where it may
go) and ADR 0050 (the meter beside it, which knows a caller by its pod's
address).

## Context

The meter believes what the proxy tells it of the caller: the address the
tunnel came from, in a header the proxy sets on its own listener for the
model's host and nowhere else (ADR 0050). The meter listened on the pod's
loopback, and the proxy passed a tunnel to any name or address on to
wherever it resolved. So an agent's pod could ask the proxy for a tunnel to
`127.0.0.1:3130` and speak to the meter itself, with that header set to
another pod's address.

Shown in a trial with main's own proxy and meter: from the pod of one agent,
a tunnel to `127.0.0.1:3130` opened, a call to the model with another
pod's address in the header was answered 200, and the trial's log counted
it to the other agent. Such a call is counted and limited as the other
agent (ADR 0064), and goes out on an account held for it (ADR 0081). A
public name that resolves to the loopback did the same, so refusing by the
name asked would not have closed it. Tunnels to the unspecified address,
the proxy's own pod and service, and another service of the cluster by its
address opened too: `egress.closedTo` is a network policy, which says
nothing of a pod reaching itself, and is only as good as the cluster's
keeping of policies.

## Decision

**The meter is asked at a socket.** It listens at a path in a directory
that only its container and the proxy's share (`/run/meter/model.sock`,
for the user both run as), and on no address. `egress.model.port` is gone.
Run by hand it still takes an address on the loopback, and says in its log
that whatever reaches it there is believed; any other address it refuses to
listen on.

**One directory and one convention for the meter's sockets.** The socket
for credentials kept for named agents (ADR 0085) is beside the model's
(`/run/meter/kept.sock`), in the same directory, which a pod has whenever
it has a meter, mounted in those two containers and no other. Both are
made the same way (`ListenSocket`): a path and never an address, a socket
left behind replaced, mode 0600 or not listened at, and made again if its
file is taken away. What each answers stays its own: the model's believes
the proxy's header, and the kept one answers only when it is sure whose
pod asks (ADR 0085).

**The proxy refuses by where a tunnel or a request would go.** After the
name is resolved and before anything is sent, it refuses (403) an address
of its own (the loopback of each family, the unspecified address, an IPv4
address spelled as IPv6), a link-local one, and whatever `egress.closedTo`
names. This is in the proxy itself, beside the network policy that the
same list makes: it does not depend on the cluster keeping policies, and
it covers the pod's own addresses, which no policy does. A tunnel that
ends at a listener of the proxy's own (a host it holds a credential for,
the model's) is not judged: it has no such address. That is safe for a
host with a kept credential: its listener is reached only by a tunnel
asked for by that host's own name, from the caller's own connection, whose
address the proxy carries to the meter itself; and the one way there used
to be to arrive from another address, through a tunnel to the proxy's own
port, is refused here (and was already answered as the proxy's pod, which
is no agent's).

Not chosen:

- *Refusing by the name asked* (`localhost`, `127.*`). A name anyone can
  register resolves to the loopback; shown above.
- *The meter checking that the header came from the proxy* (a secret both
  hold). More to keep and to leak than a socket nobody else can open.
- *Only one of the two.* The socket alone leaves the next thing that
  listens on the loopback open to every agent; the refusal alone rests on
  a matcher the proxy's makers call little tried.

## What it does and does not close

- Legitimate use: none found that this breaks. Agents reach the
  installation's own services, the cluster's API and the sandbox directly
  (`NO_PROXY`), not through the proxy; ranges already in `closedTo` were
  closed by the policy wherever the cluster keeps policies. An
  installation that left a private range out of `closedTo` to reach it
  through the proxy still does.
- The pod's own address is refused only where `closedTo` covers the
  cluster's pod range (the default does). Nothing listens there that
  believes an address: the proxy's port, and the meter's port for trials,
  which knows a caller by the connection itself.
- A name whose address changes between the check and the connection: the
  proxy connects to the address it checked for as long as it keeps it
  (seconds); the policy still closes private ranges, and nothing on the
  loopback believes a caller now.
- The dispatcher and the memory service believe no address and no header
  of a caller's: they know a caller by its token. Looked for in their
  code; none found.
- A renewal's container that listens on the loopback for a sign-in was
  reachable the same way, and no longer is.

## Consequences

- Every installation's proxy configuration changes (the refusal is there
  with or without the meter), so a deploy restarts the proxy once.
- `egress.closedTo` is now read by the proxy too: an entry that is not a
  range of addresses fails the render.
- A request the proxy refuses this way is answered 403 by the proxy
  ("RBAC: access denied"), not by a failed connection.

## The checks

`internal/dispatch/meter/listen_test.go`: the socket, the loopback said,
any other address refused. `scripts/test.sh`: the render asks the meter at
the socket and names no address for it, and refuses each range, after the
name is resolved and before the request is sent on. `scripts/check-proxy-reach.sh
CONTEXT`, in a trial with the real proxy and meter: fifteen ways in from an
agent's pod (the loopback as an address, `localhost`, a public name for it,
other spellings, the unspecified address, a link-local one, the proxy's own
pod and service, another service's address), each refused by the proxy or
never resolved; the model's host and a host outside reached as before; a
call that claims another pod's address counted to the pod it came from;
the meter's socket and no address. It fails on main at the first step.
`scripts/check-trial-proxy.sh` passes with the meter at its socket.
Not tried: on the installation's own proxy; a name whose address changes
between two answers.
