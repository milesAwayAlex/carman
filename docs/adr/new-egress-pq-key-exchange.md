# new-egress-pq-key-exchange: The proxy offers a post-quantum key exchange to the hosts it calls

Status: Proposed (2026-12-05). Adds to ADR 0031 (the proxy, which holds
credentials and calls the real host) and ADR 0050 (the meter, which calls
the model's API).

## Context

Where the proxy holds a credential it ends the agent's TLS and opens its
own connection to the real host. As shipped, Envoy (1.33.0) offered only
X25519 and P-256 on that connection, so the key exchange to every such
host was classical, though most of the hosts an installation names take
the hybrid post-quantum group X25519MLKEM768 (8 of 12 on one installation,
measured 2026-12-03). A key exchange recorded now can be broken later by
a machine that does not exist yet; the hybrid group is broken only if both
of its halves are.

## Decision

Every connection the proxy opens to a real host (the clusters of
`egress.credentials`, the only upstream TLS contexts in the chart) offers
`ecdh_curves: [X25519MLKEM768, X25519, P-256]`. The host chooses: one that
takes the hybrid group and prefers it gets it, one that does not gets
X25519 or P-256 as before, over TLS 1.2 too (the hybrid group is TLS 1.3
only). Nothing is a setting: the list is negotiated, so offering it costs
a host that does not take it nothing but a larger first message.

The model's API is called by the meter, in Go, not by Envoy. Go's TLS
client offers X25519MLKEM768 first by default for a module of Go 1.24 or
later (this one says 1.26), and the meter's transport says only the
minimum version, so it already does; it is left to the default, which
follows Go's own choice of groups, rather than pinned. A `tlsmlkem=0`
GODEBUG, or an older `go` line, would take it away.

Outside this decision: tunnels the proxy only passes on (hosts with no
credential held), which are the agent's own TLS end to end, its client
choosing; and the renewals (`egress.renewals`), the installation's own
commands in the proxy's pod that sign in to their hosts with their own
TLS clients, whatever those offer.

## What was checked

On the real image (envoyproxy/envoy:v1.33.0, BoringSSL), in one pod in
the sandbox: `envoy --mode validate` takes the rendered configuration, and
fails with "Failed to initialize ECDH curves" on a made-up group name, so
the name is checked and not ignored. With the chart's client settings
against local TLS servers, Envoy's per-cluster `ssl.curves` stats said:
X25519MLKEM768 to a server that takes only it; X25519 to a classical TLS
1.3 server; P-256 over TLS 1.2 to a server that offers only that; to a
server taking both, the server's own order decides (X25519MLKEM768 where
it puts it first, X25519 where it puts X25519 first). The client as it was
(no `ecdh_curves`) failed its handshake to the server that takes only the
hybrid group. Go's client, configured as the meter's, negotiated
X25519MLKEM768 with a server that takes only it. Not tried against the
installation's real hosts: what each negotiates is shown by the proxy's
`ssl.curves` stats once deployed. Not measured either: whether a classical
host now costs a second round trip (a HelloRetryRequest). The client is
expected to send an X25519 key share beside the hybrid one, so that only a
TLS 1.3 host taking P-256 alone would retry; the handshake time per
cluster before and after the deploy would show it.
