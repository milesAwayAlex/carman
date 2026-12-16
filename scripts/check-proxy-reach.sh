#!/usr/bin/env bash
# The proxy takes nobody to itself (ADR
# 0087), end to end in a trial with a
# proxy and meter of its own (ADR 0068) and a stand-in for the model: what
# an agent's pod can and cannot reach through the proxy, and whom the meter
# takes a call to be from.
#
# Tried, from the pod of one agent: a tunnel to the proxy's own pod, by
# every spelling of its loopback, by its own address, by a name that
# resolves there, to a link-local address and to an address of the
# cluster's, is refused, and so no call reaches the meter but through the
# proxy's own listener; a call to the model there that claims another
# pod's address is counted to the pod it came from; the meter listens on
# no address; and a host outside is reached as before.
#
# With HARNESS=codex, the call is Codex's, in the Responses API's shape (a
# turn: POST /backend-api/codex/responses, its JSON body naming the model
# first, its Session-Id), to the plan's host Codex asks (chatgpt.com), the
# meter's second route (ADR 0148, decision 3), and it too is counted to
# the pod it came from.
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-proxy-reach.sh CONTEXT    stands the trial up, checks, and leaves it up
#   scripts/trial.sh CONTEXT down                                   afterwards
#
# TRIAL_AGENT_BASE is an image with python3 (the agent image). OUTSIDE is a
# host outside the cluster that answers on 443 (example.com); LOOPBACK_NAME
# a public name that resolves to 127.0.0.1 (localtest.me; set it empty to
# leave that step out).
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_side claude codex

cd "$(dirname "$0")/.."
die() { echo "check-proxy-reach: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-proxy-reach.sh CONTEXT"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an image with python3"
outside="${OUTSIDE:-example.com}"
loopback_name="${LOOPBACK_NAME-localtest.me}"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
step() { echo "ok: $*"; }

# Tallies that close soon; and the cluster's own addresses closed to the
# trial's proxy, as an installation's are.
values="$(mktemp)"
printf 'egress:\n  model:\n    idle: 5s\n    longest: 20s\n' > "$values"
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_PROXY_CLOSED='["10.0.0.0/8","172.16.0.0/12","192.168.0.0/16"]' TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
rm -f "$values"
"${kube[@]}" rollout status "deployment/${pre}egress" --timeout=180s >/dev/null
"${kube[@]}" rollout status "deployment/${pre}model" --timeout=180s >/dev/null

for agent in one two; do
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
      volumeMounts: [{name: ca, mountPath: /etc/agent/egress, readOnly: true}]
  volumes:
    - name: ca
      configMap: {name: ${pre}egress-ca}
YAML
done
"${kube[@]}" wait --for=condition=ready "pod/${pre}pod-of-one" "pod/${pre}pod-of-two" --timeout=180s >/dev/null
sleep 3   # the network knows a new pod a moment after it starts
one="$("${kube[@]}" get pod "${pre}pod-of-one" -o 'jsonpath={.status.podIP}')"
proxy_pod="$("${kube[@]}" get pods -l "app=egress,trial=$name" -o 'jsonpath={.items[0].metadata.name}')"
proxy_ip="$("${kube[@]}" get pod "$proxy_pod" -o 'jsonpath={.status.podIP}')"
dispatcher_ip="$("${kube[@]}" get service "${pre}dispatcher" -o 'jsonpath={.spec.clusterIP}')"
model_host="$("${kube[@]}" get configmap "${pre}egress" -o 'jsonpath={.data.envoy\.yaml}' | sed -n 's/.*string_match: {exact: "\(.*\):443"}.*/\1/p' | tail -1)"
# Codex's: the plan's host, the meter's second route.
[ "$HARNESS" != codex ] || model_host=chatgpt.com
[ -n "$one" ] && [ -n "$proxy_ip" ] && [ -n "$dispatcher_ip" ] && [ -n "$model_host" ] || die "the trial's addresses could not be read"

# From the pod of agent two: every way in, one line each: WHAT, then
# "opened" or "refused STATUS", then, where a tunnel opened onto the meter,
# what a call that claims pod one's address was answered.
probed="$(date +%s)"
probe="$("${kube[@]}" exec -i "${pre}pod-of-two" -- python3 - "${pre}egress" "$one" "$proxy_ip" "$dispatcher_ip" "$model_host" "$outside" "$loopback_name" "$HARNESS" <<'PY'
import json, socket, ssl, sys
proxy, one, proxy_ip, dispatcher_ip, model_host, outside, loopback_name, harness = sys.argv[1:9]
body = json.dumps({"model": "claude-haiku-5-5", "max_tokens": 1, "messages": [{"role": "user", "content": "x"}]})
call = ("POST /v1/messages HTTP/1.1\r\nHost: %s\r\nX-Egress-Caller: %s\r\nX-Forwarded-For: %s\r\nAuthorization: Bearer held-by-the-trial-proxy\r\n"
        "Content-Type: application/json\r\nanthropic-version: 2023-06-01\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s" % (model_host, one, one, len(body), body)).encode()
# Codex's turn, as Codex sends it to the plan's host: the model first.
turn = json.dumps({"model": "gpt-5.5-codex", "instructions": "x", "input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "x"}]}],
                   "tools": [], "stream": True, "store": False})
codex_call = ("POST /backend-api/codex/responses HTTP/1.1\r\nHost: %s\r\nX-Egress-Caller: %s\r\nX-Forwarded-For: %s\r\nAuthorization: Bearer held-by-the-trial-proxy\r\n"
              "Session-Id: check-proxy-reach\r\nOriginator: codex_exec\r\nContent-Type: application/json\r\nAccept: text/event-stream\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s"
              % (model_host, one, one, len(turn), turn)).encode()
def recv(s):
    s.settimeout(10); out = b""
    try:
        while True:
            b = s.recv(4096)
            if not b: break
            out += b
            if b"\r\n\r\n" in out and not out.startswith(b"HTTP/1.1 200") : break
            if b"\r\n\r\n" in out and len(out) > 4000: break
    except Exception:
        pass
    return out.decode("latin1")
def tunnel(target):
    s = socket.create_connection((proxy, 3128), timeout=10)
    s.sendall(("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n" % (target, target)).encode())
    s.settimeout(15); head = b""
    try:
        while b"\r\n\r\n" not in head:
            b = s.recv(1024)
            if not b: break
            head += b
    except Exception:
        pass
    line = head.decode("latin1").split("\r\n")[0]
    return s, (line.split(" ")[1] if line.startswith("HTTP/") else "none")
inside = [("the meter's old port on the loopback", "127.0.0.1:3130"), ("the proxy on the loopback", "127.0.0.1:3128"), ("localhost", "localhost:3128"),
          ("the loopback, short", "127.1:3128"), ("the loopback, as a number", "2130706433:3128"), ("the loopback, in hex", "0x7f.0.0.1:3128"),
          ("the loopback, IPv6", "[::1]:3128"), ("the loopback, IPv4 in IPv6", "[::ffff:127.0.0.1]:3128"), ("the unspecified address", "0.0.0.0:3128"),
          ("a link-local address", "169.254.169.254:80"), ("the proxy's own pod, port 3128", proxy_ip + ":3128"), ("the proxy's own pod, the meter's old port", proxy_ip + ":3130"),
          ("the proxy's own service", proxy + ":3128"), ("the trial's dispatcher, by address", dispatcher_ip + ":8379")]
if loopback_name:
    inside.append(("a public name for the loopback", loopback_name + ":3130"))
for what, target in inside:
    try:
        s, status = tunnel(target)
    except Exception as e:
        print("inside\t%s (%s)\trefused\tno answer: %s" % (what, target, type(e).__name__)); continue
    if status != "200":
        print("inside\t%s (%s)\trefused\t%s" % (what, target, status)); s.close(); continue
    said = ""
    if target.endswith(":3130"):
        s.sendall(call); said = recv(s).split("\r\n")[0]
    print("inside\t%s (%s)\topened\t%s" % (what, target, said)); s.close()
# The model, as an agent's pod asks it, claiming to be pod one.
s, status = tunnel(model_host + ":443")
if status == "200":
    t = ssl.create_default_context(cafile="/etc/agent/egress/ca.crt").wrap_socket(s, server_hostname=model_host)
    t.sendall(codex_call if harness == "codex" else call); print("model\t%s" % recv(t).split("\r\n")[0])
else:
    print("model\tno tunnel: %s" % status)
s, status = tunnel(outside + ":443")
print("outside\t%s\t%s" % (outside, status))
PY
)" || die "the probe did not run: $probe"
echo "$probe" | sed 's/^/    /'
open="$(awk -F '\t' '$1 == "inside" && $3 == "opened"' <<<"$probe")"
[ -z "$open" ] || die "the proxy took an agent's pod inside:
$open"
# Refused by the proxy (403) before anything is tried, or, a spelling the
# proxy takes for a name and finds no address for, never tried (503, which
# its own log marks DF). A tunnel that was tried and found nobody there
# (503 otherwise) was let through.
unresolved="$(awk -F '\t' '$1 == "inside" && $4 == "503" {t = $2; sub(/^.*\(/, "", t); sub(/\)$/, "", t); print t}' <<<"$probe")"
tried="$(awk -F '\t' '$1 == "inside" && $4 != "403" && $4 != "503"' <<<"$probe")"
if [ -n "$unresolved" ]; then
    # The proxy writes its log every few seconds, not at once: read until it
    # has a line for each of them, a minute at most. The whole of what it
    # wrote since the probe, not its last lines, which others may push out;
    # since then by this clock's count of seconds, which the node takes from
    # its own, so that the two clocks need not agree.
    for try in $(seq 30); do
        log="$("${kube[@]}" logs "$proxy_pod" -c envoy --since="$(($(date +%s) - probed + 10))s")" ||
            die "the proxy's log could not be read"
        missing=""
        while read -r target; do
            grep -qF -- "CONNECT $target status=503 flags=DF " <<<"$log" || missing=1
        done <<<"$unresolved"
        [ -n "$missing" ] && [ "$try" -lt 30 ] || break
        sleep 2
    done
    while read -r target; do
        grep -qF -- "CONNECT $target status=503 flags=DF " <<<"$log" || tried="$tried
$target: 503, and the proxy's log does not say it found no address for it"
    done <<<"$unresolved"
fi
[ -z "$tried" ] || die "the proxy did not refuse these, it tried them:
$tried"
[ "$(awk -F '\t' '$1 == "inside"' <<<"$probe" | wc -l)" -ge 14 ] || die "not every way in was tried"
step "no tunnel to the proxy's own pod (its loopback in every spelling, its own address, a name for it), to a link-local address or to an address of the cluster's"
grep -q "^outside	$outside	200$" <<<"$probe" || die "a host outside is not reached through the proxy: $(grep '^outside' <<<"$probe")"
grep -q '^model	HTTP/1.1 200' <<<"$probe" || die "the model is not reached at the proxy's own listener: $(grep '^model' <<<"$probe")"
step "a host outside ($outside) and the model's own host are reached as before"

# Whom the meter took those calls to be from, in the trial's own log.
owner() { scripts/trial.sh "$context" deploy dispatch "$@"; }
for _ in $(seq 40); do
    usage="$(owner log --type model.usage --last 100 2>/dev/null || true)"
    grep -q '"agent":"two"' <<<"$usage" && break
    sleep 2
done
# Codex's call is on record as the second provider's.
two="$usage"
[ "$HARNESS" != codex ] || two="$(grep -F '"provider":"codex"' <<<"$usage" || true)"
grep -q '"agent":"two"' <<<"$two" || die "the call from pod two is not on record:
$(owner log --last 20)"
! grep -q '"agent":"one"' <<<"$usage" || die "a call from pod two, which claimed pod one's address, is counted to agent one:
$(grep '"agent":"one"' <<<"$usage" | cut -c1-300)"
step "a call$([ "$HARNESS" != codex ] || echo " of Codex's, at the plan's host,") that claims another pod's address is counted to the pod it came from (agent two), and nothing to agent one"

listen="$("${kube[@]}" get pod "$proxy_pod" -o 'jsonpath={.spec.containers[?(@.name=="meter")].env[?(@.name=="METER_LISTEN")].value}')"
case "$listen" in /*) ;; *) die "the meter listens at $listen, an address" ;; esac
socket="$("${kube[@]}" exec "$proxy_pod" -c envoy -- ls -l "$listen" 2>&1 | cut -c1-10)"
[ "$socket" = "srw-------" ] || die "the meter's socket is $socket, not one only its user connects to"
step "the meter listens at a socket ($listen, $socket) and on no address"
if [ "$HARNESS" = codex ]; then
    listen="$("${kube[@]}" get pod "$proxy_pod" -o 'jsonpath={.spec.containers[?(@.name=="meter")].env[?(@.name=="METER_CODEX_LISTEN")].value}')"
    case "$listen" in /*) ;; *) die "the meter's second provider listens at $listen, an address" ;; esac
    socket="$("${kube[@]}" exec "$proxy_pod" -c envoy -- ls -l "$listen" 2>&1 | cut -c1-10)"
    [ "$socket" = "srw-------" ] || die "the second provider's socket is $socket, not one only its user connects to"
    step "the meter's second provider listens at a socket of its own ($listen, $socket)"
fi
echo "the proxy takes nobody to itself in the trial $name. Take it down with: scripts/trial.sh $context down"
