#!/usr/bin/env bash
# A credential kept for named agents (ADR
# 0085), end to end with the real proxy
# and meter in a trial (ADR 0068): a host with two credentials, one every
# agent has and one kept for one agent, both made up. The host is an echo
# outside the cluster, which answers with the headers it was sent.
#
# Tried, by what the echo saw: a request that asks for nothing carries the
# credential every agent has, whoever sends it; a request that asks for the
# kept one by name carries it when it comes from a pod of its agent, and is
# refused from another agent's pod, also when that pod claims the address
# of the first; asking for one that
# is not kept is refused; a token of the caller's own does not pass; the
# address is not sent on to the host; and the proxy's container has no
# file of the kept credential. Then a kept credential limited to named
# routes and a time (ADR new-kept-limits): put on its routes alone, refused
# off them (another method or path, traversal and encoded forms, a method
# override), each use and refusal on record in the trial's dispatcher log,
# and after its until put on nothing, the end recorded.
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-kept-credential.sh CONTEXT    stands the trial up, checks, and leaves it up
#   scripts/trial.sh CONTEXT down                                      afterwards
#
# TRIAL_AGENT_BASE is an image with curl (the agent image). ECHO_HOST is
# the echo (httpbin.org): GET /headers answers the request's headers as
# JSON. Take a trial that is up down first: its proxy's certificate names
# the hosts it started with.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_none

cd "$(dirname "$0")/.."
die() { echo "check-kept-credential: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-kept-credential.sh CONTEXT"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an image with curl"
echo_host="${ECHO_HOST:-httpbin.org}"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
step() { echo "ok: $*"; }

values="$(mktemp)"
cat > "$values" <<YAML
agents:
  - name: named
    takesMessages: true
    tools: all
  - name: other
    takesMessages: true
    tools: all
egress:
  credentials:
    - {host: $echo_host, key: everybody}
    - {host: $echo_host, key: kept-one, for: [named]}
YAML
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_PROXY_HOSTS="$echo_host" TRIAL_PROXY_KEYS="everybody kept-one limited" TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
rm -f "$values"
"${kube[@]}" rollout status "deployment/${pre}egress" --timeout=180s >/dev/null

# A pod of each agent, as the chart labels an agent's, leaving through the trial's proxy.
for agent in named other; do
    "${kube[@]}" apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: ${pre}pod-of-$agent
  labels: {made-by/place: "${DISPATCHER_PLACE:-host}", trial: "$name", app: "${pre}pod-of-$agent", agent: "$agent", app.kubernetes.io/component: agent}
spec:
  restartPolicy: Never
  containers:
    - name: main
      image: $TRIAL_AGENT_BASE
      command: ["sleep", "1800"]
      resources: {requests: {cpu: 10m, memory: 32Mi}, limits: {memory: 128Mi}}
      env:
        - {name: HTTPS_PROXY, value: "http://${pre}egress:3128"}
      volumeMounts: [{name: ca, mountPath: /etc/agent/egress, readOnly: true}]
  volumes:
    - name: ca
      configMap: {name: ${pre}egress-ca}
YAML
done
"${kube[@]}" wait --for=condition=ready "pod/${pre}pod-of-named" "pod/${pre}pod-of-other" --timeout=180s >/dev/null
sleep 3   # the network knows a new pod a moment after it starts

# What the echo saw of a request from a pod: the status, then the body.
ask() {  # AGENT [curl arguments]
    local agent="$1"; shift
    "${kube[@]}" exec "${pre}pod-of-$agent" -- curl -sS -m 20 --cacert /etc/agent/egress/ca.crt -w '\nstatus %{http_code}\n' "$@" "https://$echo_host/headers" 2>&1 || true
}
has() { grep -qF -- "$2" <<<"$1" || die "expected \"$2\" in:
$1"; }
hasnot() { ! grep -qiF -- "$2" <<<"$1" || die "did not expect \"$2\" in:
$1"; }

for agent in named other; do
    out="$(ask "$agent")"; has "$out" "status 200"; has "$out" "Bearer made-up-everybody"; hasnot "$out" "made-up-kept-one"; hasnot "$out" "X-Forwarded-For"
    out="$(ask "$agent" -H 'Authorization: Bearer a-token-of-the-pods-own')"; has "$out" "Bearer made-up-everybody"; hasnot "$out" "a-token-of-the-pods-own"
done
step "a request that asks for nothing carries what every agent has, from either agent's pod, whatever it sent; its address is not sent on"

out="$(ask named -H 'Authorization: Bearer held-by-the-egress-proxy.kept-one')"
has "$out" "status 200"; has "$out" "Bearer made-up-kept-one"; hasnot "$out" "made-up-everybody"; hasnot "$out" "X-Forwarded-For"
step "asked for by name from a pod of its agent, the kept credential is on the request, and the other is not"

out="$(ask other -H 'Authorization: Bearer held-by-the-egress-proxy.kept-one')"
has "$out" "status 403"; has "$out" "kept-one is not a credential kept for agent other at this host"; hasnot "$out" "made-up"; hasnot "$out" "named"
step "from another agent's pod it is refused, and says why: $(sed -n 's/.*"message":"\([^"]*\)".*/\1/p' <<<"$out" | cut -c1-150)"

# The other agent's pod claims the address of the pod the credential is kept
# for, in one line and in two: the proxy's own word comes last and counts.
theirs="$("${kube[@]}" get pod "${pre}pod-of-named" -o 'jsonpath={.status.podIP}')"
[ -n "$theirs" ] || die "the pod of the named agent has no address"
out="$(ask other -H 'Authorization: Bearer held-by-the-egress-proxy.kept-one' -H "X-Forwarded-For: $theirs")"
has "$out" "status 403"; has "$out" "agent other"; hasnot "$out" "made-up"
out="$(ask other -H 'Authorization: Bearer held-by-the-egress-proxy.kept-one' -H "X-Forwarded-For: $theirs" -H "X-Forwarded-For: $theirs")"
has "$out" "status 403"; has "$out" "agent other"; hasnot "$out" "made-up"
out="$(ask named -H 'Authorization: Bearer held-by-the-egress-proxy.no-such')"
has "$out" "status 403"; has "$out" "no-such is not a credential kept for agent named at this host"; hasnot "$out" "made-up"
out="$(ask named -H 'Authorization: Bearer xheld-by-the-egress-proxy.kept-one')"
has "$out" "status 403"; hasnot "$out" "made-up"
step "claiming the named pod's own address ($theirs) changes nothing; a name nobody keeps, and a placeholder that is not exactly one, are refused and not given what every agent has"

files="$("${kube[@]}" exec "deployment/${pre}egress" -c envoy -- ls /etc/envoy/credentials 2>&1 | tr '\n' ' ')"
[ "$files" = "everybody " ] || die "the proxy's own container has: $files"
log="$("${kube[@]}" logs "deployment/${pre}egress" -c meter --tail=200)"
has "$log" "a kept credential was put on a request"; has "$log" "agent=named"; has "$log" "a kept credential was refused"; hasnot "$log" "made-up"
# The proxy writes its own log every few seconds.
for _ in $(seq 15); do "${kube[@]}" logs "deployment/${pre}egress" -c envoy --tail=200 | grepq "asked=kept-one" && break; sleep 2; done
has "$("${kube[@]}" logs "deployment/${pre}egress" -c envoy --tail=200)" "asked=kept-one"
step "the proxy's container has only what every agent has ($files); the meter's log says who was given the kept one and who was refused, and holds no value"
# A host whose only credential is kept (as a service only the owner's own
# agents use would be): the same trial, its values changed.
values="$(mktemp)"
cat > "$values" <<YAML
agents:
  - name: named
    takesMessages: true
    tools: all
  - name: other
    takesMessages: true
    tools: all
egress:
  credentials:
    - {host: $echo_host, key: kept-one, for: [named]}
YAML
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
rm -f "$values"
"${kube[@]}" rollout status "deployment/${pre}egress" --timeout=180s >/dev/null
sleep 3
out="$(ask named -H 'Authorization: Bearer held-by-the-egress-proxy.kept-one')"; has "$out" "status 200"; has "$out" "Bearer made-up-kept-one"
out="$(ask other -H 'Authorization: Bearer held-by-the-egress-proxy.kept-one')"; has "$out" "status 403"; hasnot "$out" "made-up"
out="$(ask named)"; has "$out" "status 200"; hasnot "$out" "made-up"; hasnot "$out" "Authorization"
"${kube[@]}" exec "deployment/${pre}egress" -c envoy -- ls /etc/envoy/credentials >/dev/null 2>&1 && die "the proxy's own container has a credentials directory, with nothing of its own to hold"
step "a host whose only credential is kept: on a request of its agent that asks, refused to another's, and a request that asks for nothing carries none"

# A kept credential limited to named routes and a time (ADR
# new-kept-limits), beside the one every agent has: the same trial, its
# values changed again. The echo's /anything answers any method and path
# with what it was sent.
limited_up() {  # UNTIL
    values="$(mktemp)"
    cat > "$values" <<YAML
agents:
  - name: named
    takesMessages: true
    tools: all
  - name: other
    takesMessages: true
    tools: all
egress:
  credentials:
    - {host: $echo_host, key: everybody}
    - for: [named]
      until: "$1"
      allow:
        - {method: PUT, path: /anything/allowed}
        - {method: GET, path: /anything/under/*}
        - {method: GET, path: /response-headers}
      hosts: {$echo_host: limited}
YAML
    TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
    rm -f "$values"
    "${kube[@]}" rollout status "deployment/${pre}egress" --timeout=180s >/dev/null
    sleep 3
}
limited_up "$(date -u -d '+1 day' +%Y-%m-%dT%H:%M:%SZ)"
# What the echo saw of a request of METHOD to PATH, sent as it is written.
askp() {  # AGENT METHOD PATH [curl arguments]
    local agent="$1" method="$2" path="$3"; shift 3
    local asks=(-H 'Authorization: Bearer held-by-the-egress-proxy.limited')
    [ -z "${NOASK:-}" ] || asks=()
    "${kube[@]}" exec "${pre}pod-of-$agent" -- curl -sS -m 20 --cacert /etc/agent/egress/ca.crt --path-as-is -X "$method" -w '\nstatus %{http_code}\n' \
        ${asks[@]+"${asks[@]}"} "$@" "https://$echo_host$path" 2>&1 || true
}
out="$(askp named PUT /anything/allowed)"; has "$out" "status 200"; has "$out" "Bearer made-up-limited"; has "$out" '"method": "PUT"'; hasnot "$out" "made-up-everybody"
out="$(askp named PUT '/anything/allowed?x=1')"; has "$out" "status 200"; has "$out" "Bearer made-up-limited"
out="$(askp named GET /anything/under/a/b)"; has "$out" "status 200"; has "$out" "Bearer made-up-limited"; has "$out" '"method": "GET"'
step "the limited credential is put on its routes: PUT /anything/allowed (a query is no part of the match), GET under /anything/under/"
refused() {  # AGENT METHOD PATH WORDS [curl arguments]
    local agent="$1" method="$2" path="$3" words="$4"; shift 4
    out="$(askp "$agent" "$method" "$path" "$@")"
    has "$out" "status 403"; has "$out" "$words"; hasnot "$out" "made-up"
}
refused named GET /anything/allowed "limited GET /anything/allowed: not among the requests limited may be put on"
refused named DELETE /anything/allowed "limited DELETE /anything/allowed: not among the requests"
refused named PUT /anything/other "limited PUT /anything/other: not among the requests"
refused named PUT /anything/under/a "not among the requests"
refused named GET /anything/under "not among the requests"
refused named GET /anything/under/../allowed "does not normalise: it has a segment of dots (..)"
refused named GET /anything/under/%2e%2e/allowed "does not normalise: it has an encoded"
refused named GET /anything/under/a%2fb "does not normalise: it has an encoded"
refused named GET /anything/under/%252e%252e/allowed "does not normalise: it has an encoded"
refused named GET /anything/under//a "does not normalise: it has an empty segment"
refused named GET '/anything/under/..;/allowed' "does not normalise: it has a ;"
refused named GET /anything/under/a "names another method by the header x-http-method-override" -H 'X-HTTP-Method-Override: DELETE'
refused named PUT '/anything/allowed?_method=DELETE' "names another method by the query parameter _method"
refused other PUT /anything/allowed "limited is not a credential kept for agent other at this host"
refused named PUT /anything/allowed "(not a key's name)" -H 'Authorization: Bearer a-token-of-the-pods-own'
refused named GET /anything/under/a "carries the header x-original-url" -H 'X-Original-URL: /anything/other'
refused named GET /anything/under/a "carries the header x-forwarded-host" -H 'X-Forwarded-Host: elsewhere.example.com'
refused named GET '/anything/under/a?_%6dethod=DELETE' "names another method by the query parameter _method"
# A header spelled with _ is refused by the proxy itself.
out="$(askp named GET /anything/under/a -H 'X_HTTP_Method_Override: DELETE')"; has "$out" "status 400"; hasnot "$out" "made-up"
# HTTP/2 inside the tunnel is not spoken: the request goes as HTTP/1.1.
out="$(askp named GET /anything/under/a --http2)"; has "$out" "status 200"; has "$out" "Bearer made-up-limited"
# A session the host sets is not handed to the agent on a kept request; with what every agent has it is.
out="$(askp named GET '/response-headers?Set-Cookie=session%3Dfrom-the-host' -D -)"; has "$out" "status 200"; hasnot "$out" "set-cookie: session"
out="$(NOASK=1 askp named GET '/response-headers?Set-Cookie=session%3Dfrom-the-host' -D -)"; has "$out" "status 200"; grep -qi "set-cookie: session=from-the-host" <<<"$out" || die "with what every agent has, the host's Set-Cookie should pass:
$out"
step "a header not on the list (X-Original-URL, X-Forwarded-Host) and an override's name partly encoded are refused by the meter, one spelled with _ by the proxy; HTTP/2 is not spoken; the host's Set-Cookie is taken off a kept answer"
out="$(NOASK=1 askp named PUT /anything/allowed -H 'Authorization: Bearer a-token-of-the-pods-own')"; has "$out" "status 200"; has "$out" "Bearer made-up-everybody"; hasnot "$out" "made-up-limited"
step "refused off its routes, with which key, method and path and why: another method, another path, the prefix itself, traversal, encoded dots and slashes, double encoding, //, ;, a method override by header or query, another agent, the placeholder beside a token of the pod's own; no placeholder carries what every agent has"
# On record in the trial's dispatcher log: each use with its answer, and the refusals.
owner() { scripts/trial.sh "$context" deploy dispatch "$@"; }
await() {  # TYPE PATTERN
    local out
    for _ in $(seq 40); do
        out="$(owner log --type "$1" --last 200 2>/dev/null || true)"
        if grep -qE -- "$2" <<<"$out"; then return 0; fi
        sleep 3
    done
    die "no $1 matching $2 in the trial's log:
$out"
}
await kept.used '"step": ?"put".*"path": ?"/anything/allowed"|"path": ?"/anything/allowed".*"step": ?"put"'
await kept.used '"status": ?200'
used="$(owner log --type kept.used --last 200)"
grep -E '"step": ?"answered"' <<<"$used" | grep -E '"method": ?"GET"' | grep -E '"path": ?"/anything/under/a/b"' | grep -E '"agent": ?"named"' | grepq -E '"status": ?200' ||
    die "the GET's answer is not on record with its agent, method, path and status:
$used"
grep -E '"step": ?"answered"' <<<"$used" | grep -E '"method": ?"PUT"' | grepq -E '"pod": ?"'"${pre}"'pod-of-named"' || die "the PUT's answer does not name its pod:
$used"
hasnot "$used" "made-up"; hasnot "$used" "x=1"
await kept.refused '"why": ?"not among its routes"'
await kept.refused '"agent": ?"other"'
hasnot "$(owner log --type kept.refused --last 200)" "made-up"
step "each use is on record in the dispatcher's log (kept.used: put, then answered with the host's status; agent, pod, method, path, no query, no value), and each refusal (kept.refused)"

# Its until: rendered a little ahead, then passed (the chart refuses one
# in the past: scripts/test.sh).
until="$(date -u -d '+150 seconds' +%Y-%m-%dT%H:%M:%SZ)"
limited_up "$until"
out="$(askp named PUT /anything/allowed)"; has "$out" "status 200"; has "$out" "Bearer made-up-limited"
while [ "$(date -u +%s)" -le "$(date -u -d "$until" +%s)" ]; do sleep 5; done
refused named PUT /anything/allowed "limited PUT /anything/allowed: limited it ended at $until and is put on nothing since"
await kept.ended '"key": ?"limited"'
# The owner's notice: sent, or withheld where the trial's notices are off.
told=""
for _ in $(seq 40); do
    told="$( (owner log --type notice.sent --last 100; owner log --type notice.withheld --last 100) 2>/dev/null | grep -F 'The kept credential limited has ended' || true)"
    [ -n "$told" ] && break
    sleep 3
done
[ -n "$told" ] || die "no notice of the end came"
step "after its until ($until) it is put on nothing and refused, saying so; the end is on record (kept.ended) and the owner's notice made ($(grep -oE 'notice\.(sent|withheld)' <<<"$told" | head -1))"

echo "a credential is kept for its agents in the trial $name. Take it down with: scripts/trial.sh $context down"
