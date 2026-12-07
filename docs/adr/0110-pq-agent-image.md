# 0110: The agent's own TLS offers a post-quantum key exchange

Status: Proposed (2026-12-07). Adds to ADR 0094 (the proxy offers it to
the hosts it calls).

## Context

ADR 0094 made the proxy offer X25519MLKEM768 first where it opens the
connection to a real host. Every other connection out of an agent's pod is
the agent's own TLS, end to end through a tunnel the proxy only passes on,
and its client chooses what to offer. Measured by capturing each client's
ClientHello on a local listener, the agent image on Debian 12
(`node:22-slim`) offered only classical groups from OpenSSL 3.0 (openssl,
curl, Python, so gcloud and the image's own Python scripts), from GnuTLS
(Debian's git), from Go 1.22 (gh 2.63.2) and from OpenTofu, which switches
the hybrid group off in its `go.mod` (`godebug tlsmlkem=0`). Node 22
(which brings its own OpenSSL 3.5), the harness, and the Go programs built
with Go 1.24 or later (kubectl, restic, crane, cmem, the dispatcher's
client) already offered it first.

For a host the proxy holds a credential for, the agent's TLS ends at the
proxy, and the proxy's answer there set no groups: Envoy's default as a
server is X25519 and P-256, so that leg, inside the cluster, was classical
whatever the agent offered.

## Decision

- The agent image is built on Debian 13 (`node:22-trixie-slim`), whose
  OpenSSL 3.5 offers X25519MLKEM768 first by default. An installation that
  builds its own base (`CARMAN_AGENT_BASE`) builds it on the same.
- gh is a release built with a Go that offers it (2.106.1).
- The image adds `tlsmlkem=1` to `GODEBUG` (after what a base set), which
  a binary's `go.mod` default gives way to, so OpenTofu and the providers
  it starts offer it as well. Every other Go program in the image already
  has it on; this changes nothing for them. A `GODEBUG` set in a pod's
  environment (an agent's `env:`) replaces the image's whole value, and
  tofu is classical again there unless it says `tlsmlkem=1` too.
- The proxy's answer to the agent (each `DownstreamTlsContext`) offers
  `ecdh_curves: [X25519MLKEM768, X25519, P-256]`, as its call to the host
  does.

Each is negotiated: a peer that does not take the hybrid group gets
X25519 or P-256 as before. The exception is a network device between that
mishandles a ClientHello split across two packets: the hybrid key share
(1,216 bytes) makes it that large, and such a connection fails rather
than falls back. That is why OpenTofu turned the group off (its
`go.mod` names services that misbehaved; opentofu issue 2642, open, is to
take the setting out once the group is widely taken); no such failure is
known on the hosts an installation here reaches. Where one shows, the way
back is `GODEBUG=tlsmlkem=0` in that run's environment, or in an agent's
`env:` for all its runs; for a curl or Python client, its own option for
groups (`curl --curves X25519`).

Left as it is: Debian's git, whose GnuTLS (3.8.9 in Debian 13) does not
know the hybrid group. An installation whose base puts another git first
on the path (one linked with OpenSSL 3.5) has that one; for a host the
proxy holds a credential for, the leg outside the cluster is the proxy's
anyway. And the benchmark's image (`bench/clbench/docker/Dockerfile.claude`,
on `node:22-slim`), which is not an agent's.

## What was checked

With a listener that reads one ClientHello and prints its groups and key
shares, in pods in the sandbox, the image before and after, built from this
Dockerfile, and an image built like the installation's own base (its Nix
store over `node:22-trixie-slim`): after, openssl, curl 8.14, Python 3.13,
gcloud, node, npm, the harness's npm copy, gh, kubectl, tofu, restic,
crane, cmem and the dispatcher's client each offer X25519MLKEM768 first
with a key share for it beside X25519; Debian's git does not. The image's
tools start and say their versions, a login shell gets the agent's
environment, and the agent-view and agent-wake checks of `scripts/test.sh`
pass with Debian 13's tmux (3.5a). With Envoy 1.33.0 as the server, a
client on Debian 13 negotiated X25519MLKEM768 only with `ecdh_curves`
set, and X25519 without it; a client on Debian 12 got X25519 either way.
`envoy --mode validate` takes the rendered configuration and refuses a
made-up group name. The node's image pulls and the build daemon's already
offer the hybrid group first. Not tried: the vendor's native installer on
Debian 13, which every agent runs at its start.

## Follow-up

Python 3.13 in Debian 13 verifies strictly by default
(`VERIFY_X509_STRICT`), which Debian 12's 3.11 did not, and refused the
proxy's certificate for every host it holds a credential for: "Missing
Authority Key Identifier". The deploy had made the authority and the
certificate with the owner's openssl, LibreSSL on macOS, which adds no key
identifiers. curl, Node and Go do not ask for them. The deploy and the
trial now name both identifiers, sign again with its own key an authority
that lacks one, and issue the certificate again (deploy/README.md;
`scripts/check-egress-certs.sh`, without a cluster).

