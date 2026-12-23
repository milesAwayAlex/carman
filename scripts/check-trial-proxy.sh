#!/usr/bin/env bash
# A trial with an egress proxy and meter of its own (ADR
# 0068), end to end with no model: the
# trial's proxy and meter, built from this checkout, in front of a stand-in
# for the model's API. What is tried: a request passes with the meter's
# credential on it and is recorded; a pod that is no agent's is refused; the
# account's standing is read from the answers' headers, and a refusal for a
# limit is a reading (ADR 0064); an agent over its limit at the proxy is
# held (ADR 0064); and a changed credential is taken up with no restart
# (ADR 0055). Nothing of the installation's own proxy is touched.
#
# With HARNESS=codex, the same of the meter's second provider (ADR 0148,
# decision 3), the plan's host Codex asks, chatgpt.com, in the trial's
# proxy, the stand-in answering in the plan's backend's shapes: the
# credential put on, a pod that is no agent's refused, the standing read
# from Codex's headers (and a refusal for the plan's limit a reading), a
# limit held, the renewed credential taken up, the model that answered
# recorded, a pod that names another agent's session refused; and the
# plan's host closed but for what Codex needs (the model list, the
# account's settings the meter's own answer, a WebSocket refused with 426,
# the plan's usage and the rest refused, the plan's kind taken off). It
# needs TRIAL_AGENT_BASE (an image with python3, the agent image), as a
# trial of Codex does.
#
#   scripts/check-trial-proxy.sh CONTEXT       stands the trial up, checks, and leaves it up
#   scripts/trial.sh CONTEXT down              afterwards
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_side claude codex

cd "$(dirname "$0")/.."
die() { echo "check-trial-proxy: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: scripts/check-trial-proxy.sh CONTEXT"
[ "$HARNESS" != codex ] || [ -n "${TRIAL_AGENT_BASE:-}" ] || harness_skip "HARNESS=codex needs TRIAL_AGENT_BASE, an image with python3 (the installation's warm image), as a trial of Codex does"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
step() { echo "ok: $*"; }
has() { grep -qF -- "$2" <<<"$1" || die "expected \"$2\" in:
$1"; }

# Tallies that close soon, so that a check need not wait two minutes for a record.
values="$(mktemp)"
printf 'egress:\n  model:\n    idle: 5s\n    longest: 20s\n' > "$values"
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
rm -f "$values"
proxy_rolled
"${kube[@]}" rollout status "deployment/${pre}model" --timeout=180s >/dev/null
image="$("${kube[@]}" get deployment "${pre}dispatcher" -o 'jsonpath={.spec.template.spec.containers[0].image}')"
# Codex's requests are made with python3, which the agent's image has.
[ "$HARNESS" != codex ] || image="$TRIAL_AGENT_BASE"
# A pod that leaves through the trial's proxy as an agent's pod does, and
# says it is an agent's (and, for one step, does not).
pod() {  # NAME LABELS
    "${kube[@]}" apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: ${pre}$1
  labels: {made-by/place: "${DISPATCHER_PLACE:-host}", trial: "$name", app: "${pre}$1"$2}
spec:
  containers:
    - name: main
      image: $image
      command: ["sleep", "3600"]
      resources: {requests: {cpu: 10m, memory: 16Mi}, limits: {memory: 64Mi}}
      env:
        - {name: HTTPS_PROXY, value: "http://${pre}egress:3128"}
        - {name: EGRESS_CA, value: /etc/agent/egress/ca.crt}
        - {name: CLAUDE_CODE_OAUTH_TOKEN, value: held-by-the-trial-proxy}
      volumeMounts: [{name: ca, mountPath: /etc/agent/egress, readOnly: true}]
  volumes:
    - name: ca
      configMap: {name: ${pre}egress-ca}
YAML
}
pod caller ', agent: "caller"'
"${kube[@]}" wait --for=condition=ready "pod/${pre}caller" --timeout=120s >/dev/null
sleep 2   # the network knows a new pod a moment after it starts

owner() { scripts/trial.sh "$context" deploy dispatch "$@"; }
events() { owner log --type "$1" --last 100; }
await() {  # TYPE WORDS [SECONDS]
    local out
    for _ in $(seq "${3:-60}"); do
        out="$(events "$1" 2>/dev/null || true)"
        if grep -qF -- "$2" <<<"$out"; then grep -F -- "$2" <<<"$out" | tail -1; return 0; fi
        sleep 2
    done
    die "no $1 with \"$2\" came; the log has:
$(owner log --last 30)"
}
ask() { "${kube[@]}" exec "${pre}$1" -- dispatcher stand-in ask --model stand-in "${@:2}" 2>&1 || true; }
standin() { "${kube[@]}" exec "${pre}caller" -- sh -c "wget -q -O - $* http://${pre}model:8080$path" 2>&1 || true; }
seen() { path=/stand-in/seen standin; }
standing() { path=/stand-in/standing standin "--header 'content-type: application/json' --post-data '$1'"; }

if [ "$HARNESS" = codex ]; then
    # Codex's requests as Codex makes them, through the trial's proxy to the
    # plan's host: one line each of what came back. WHAT is turn, stream,
    # models, settings, usage, websocket or other; then KEY=VALUE: session
    # (its Session-Id), model.
    cx_py='
import http.client, json, os, ssl, sys
what, opts = sys.argv[1], dict(a.split("=", 1) for a in sys.argv[2:])
host, port = os.environ["HTTPS_PROXY"].split("//", 1)[1].rstrip("/").rsplit(":", 1)
c = http.client.HTTPSConnection(host, int(port), context=ssl.create_default_context(cafile=os.environ["EGRESS_CA"]), timeout=60)
c.set_tunnel("chatgpt.com", 443)
h = {"Authorization": "Bearer held-by-the-trial-proxy", "User-Agent": "check-trial-proxy", "originator": "codex_exec"}
if opts.get("session"):
    h["Session-Id"] = opts["session"]
if what in ("turn", "stream"):
    body = json.dumps({"model": opts.get("model", "gpt-5.5-codex"), "instructions": "You are a check.", "input": [{"type": "message", "role": "user",
        "content": [{"type": "input_text", "text": "Reply with the single word ok."}]}], "tools": [], "tool_choice": "auto", "parallel_tool_calls": False,
        "store": False, "stream": what == "stream", "include": []})
    h.update({"Content-Type": "application/json", "Accept": "text/event-stream" if what == "stream" else "application/json"})
    c.request("POST", "/backend-api/codex/responses", body, h)
else:
    path = {"models": "/backend-api/codex/models?client_version=0.1.0", "settings": "/backend-api/wham/settings/user", "usage": "/backend-api/wham/usage",
            "websocket": "/backend-api/codex/responses", "other": "/backend-api/accounts/check"}[what]
    if what == "websocket":
        h.update({"Upgrade": "websocket", "Connection": "Upgrade", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==", "Sec-WebSocket-Version": "13"})
    c.request("GET", path, headers=h)
r = c.getresponse()
raw = r.read().decode("utf-8", "replace")
text, usage, model, err = "", None, "", ""
if r.getheader("content-type", "").startswith("text/event-stream"):
    for line in raw.splitlines():
        if line.startswith("data: "):
            try:
                ev = json.loads(line[6:])
            except ValueError:
                continue
            text += ev.get("delta", "") if ev.get("type") == "response.output_text.delta" else ""
            if isinstance(ev.get("response"), dict):
                usage = ev["response"].get("usage") or usage
                model = ev["response"].get("model") or model
else:
    try:
        b = json.loads(raw)
    except ValueError:
        b = {}
    if isinstance(b, dict):
        for item in b.get("output") or []:
            for part in item.get("content") or []:
                text += part.get("text", "")
        usage, model = b.get("usage"), b.get("model", "")
        e = b.get("error") or {}
        if isinstance(e, dict):
            err, text = e.get("code", ""), e.get("message", "") or text
print("status %d" % r.status)
print("text %s" % text.replace("\n", " "))
print("usage %s" % json.dumps(usage, separators=(",", ":")))
print("model %s" % model)
print("error %s" % err)
print("body %s" % raw[:300].replace("\n", " "))
print("plan-type %s" % ("said" if r.getheader("x-codex-plan-type") else "none"))
print("primary %s" % (r.getheader("x-codex-primary-used-percent") or "none"))
'
    cxask() { "${kube[@]}" exec "${pre}$1" -- python3 -c "$cx_py" "${@:2}" 2>&1 || true; }
    cxseen() { "${kube[@]}" exec "${pre}caller" -- python3 -c 'import sys, urllib.request; sys.stdout.write(urllib.request.build_opener(urllib.request.ProxyHandler({})).open(sys.argv[1]).read().decode())' "http://${pre}model:8080/stand-in/seen" 2>&1 || true; }
    cxstanding() { "${kube[@]}" exec "${pre}caller" -- python3 -c 'import sys, urllib.request; urllib.request.build_opener(urllib.request.ProxyHandler({})).open(urllib.request.Request(sys.argv[1], sys.argv[2].encode(), {"Content-Type": "application/json"}))' "http://${pre}model:8080/stand-in/standing" "$1" 2>&1 || true; }
    refusal="the egress proxy refuses this call to the model: "
    model=gpt-5.5-codex session="check-$(date +%s)"

    # Through the proxy, in the plan's host's name, to the stand-in: the
    # meter put its credential on the request (the stand-in takes no
    # other), and the plan's kind is taken off the answer.
    out="$(cxask caller turn session="$session" model="$model")"; has "$out" "status 200"; has "$out" "text ok"; has "$out" "plan-type none"
    out="$(cxask caller stream session="$session" model="$model")"; has "$out" "status 200"; has "$out" "text ok"; has "$out" "plan-type none"
    has "$(cxseen)" '"refused_for_the_credential":0'
    has "$(cxseen)" '"responses":2'
    step "an agent's pod asked the plan's host through the trial's proxy, whole and streamed; the stand-in got the meter's credential, not the pod's placeholder, and the plan's kind was taken off the answers"

    # The rest of the plan's host: what Codex needs passes, the rest is refused.
    out="$(cxask caller models)"; has "$out" "status 200"; has "$out" "plan-type none"
    out="$(cxask caller settings)"; has "$out" "status 200"; has "$out" "body {}"
    out="$(cxask caller websocket)"; has "$out" "status 426"; has "$out" "error websocket_refused"; has "$out" "the egress proxy takes no WebSocket"
    for what in usage other; do
        out="$(cxask caller "$what")"; has "$out" "status 403"; has "$out" "error inference_hook_denied"; has "$out" "text $refusal"
    done
    has "$(cxseen)" '"responses":2'
    ! grep -q '"websocket_refused"' <<<"$(cxseen)" || die "a WebSocket reached the stand-in: $(cxseen)"
    step "the model list passes; the account's settings are answered ({}); a WebSocket is refused by the proxy with 426; the plan's usage and the rest are refused (403 inference_hook_denied) and reach nothing"

    # Another agent's pod naming the session this one named: refused, and
    # the session stays the first agent's.
    pod other ', agent: "other"'
    "${kube[@]}" wait --for=condition=ready "pod/${pre}other" --timeout=120s >/dev/null
    sleep 2
    out="$(cxask other turn session="$session" model="$model")"; has "$out" "status 403"; has "$out" "error inference_hook_denied"; has "$out" "the session this request names is another agent's"
    out="$(cxask other turn session="$session-other" model="$model")"; has "$out" "status 200"
    out="$(cxask caller turn session="$session" model="$model")"; has "$out" "status 200"
    "${kube[@]}" delete pod "${pre}other" --wait=false >/dev/null
    step "a pod of another agent that named the caller's session was refused; with a session of its own it passes, and the caller's session is still the caller's"

    # A pod that no longer says it is an agent's.
    "${kube[@]}" label pod "${pre}caller" agent- >/dev/null
    sleep 8   # the meter reads the pod's labels again within a few seconds
    out="$(cxask caller turn model="$model")"; has "$out" "status 403"; has "$out" "error inference_hook_denied"; has "$out" "text ${refusal}"
    has "$(cxseen)" '"responses":4'
    "${kube[@]}" label pod "${pre}caller" agent=caller >/dev/null
    sleep 8
    step "the same pod, no longer saying it is an agent's, is refused by the trial's meter (403 inference_hook_denied, the proxy's words), and nothing reaches the stand-in"

    # What the meter recorded: the pod's use under the second provider,
    # with the model that answered, and the plan's standing as Codex's
    # headers gave it.
    usage=""
    for _ in $(seq 60); do
        usage="$(events model.usage 2>/dev/null | grep -F '"agent":"caller"' | grep -F '"provider":"codex"' | grep -F "\"model\":\"$model\"" | tail -1 || true)"
        [ -z "$usage" ] || break
        sleep 2
    done
    [ -n "$usage" ] || die "no model.usage of the caller's, provider codex, model $model:
$(events model.usage | tail -5)"
    has "$usage" '"output_tokens":'
    reading="$(await usage.observed '"provider":"codex"' 60)"
    has "$reading" 'five_hour'
    step "the trial's meter recorded the pod's use as the second provider's, with the model that answered ($model), and read the plan's standing from Codex's headers: $(grep -o '"requests":[0-9]*' <<<"$usage" | head -1)"

    # The plan's limit, as the backend refuses for it: Codex is told, and
    # the refusal is a reading.
    cxstanding '{"status":"rejected","windows":{"5h":{"utilization":1,"reset_in":1800,"status":"rejected"}}}' >/dev/null
    out="$(cxask caller stream session="$session" model="$model")"; has "$out" "status 429"; has "$out" "usage_limit_reached"
    await usage.observed 'rejected' 60 | grepq -F '"provider":"codex"' || die "the plan's refusal is not a reading of the second provider's: $(events usage.observed | tail -3)"
    cxstanding '{"status":"allowed","windows":{"5h":{"utilization":0.1,"reset_in":1800,"status":"allowed"}}}' >/dev/null
    step "a turn refused for the plan's limit came back as 429, and is in the log as a reading of the second provider's"

    # A limit of the agent's own at the proxy, set by the owner with no
    # deploy: over it, the meter holds the agent and the stand-in is not asked.
    owner limit caller --day 1 >/dev/null
    held=""
    for _ in $(seq 40); do
        out="$(cxask caller turn session="$session" model="$model")"
        if grep -q "status 403" <<<"$out" && grep -q "budget" <<<"$out"; then held="$out"; break; fi
        sleep 3
    done
    [ -n "$held" ] || die "the agent was not held to its limit at the proxy; the last answer: $out"
    before="$(cxseen | grep -o '"responses":[0-9]*')"
    out="$(cxask caller turn session="$session" model="$model")"; has "$out" "status 403"
    [ "$(cxseen | grep -o '"responses":[0-9]*')" = "$before" ] || die "a turn over the agent's limit reached the stand-in"
    owner limit caller off >/dev/null
    step "over its limit at the proxy the agent was held: $(sed -n 's/^text //p' <<<"$held" | cut -c1-140)"
    for _ in $(seq 40); do out="$(cxask caller turn session="$session" model="$model")"; grep -q "status 200" <<<"$out" && break; sleep 3; done
    has "$out" "status 200"
    step "with the limit lifted it passes again"

    # The sign-in changes: the secret the meter's codex credential file
    # comes from (the model's, in a trial on the stand-in) is replaced; the
    # meter takes it up when the cluster swaps the mounted file, with no
    # restart, and turns pass again.
    restarts="$("${kube[@]}" get pod -l "app=egress,trial=$name" -o 'jsonpath={.items[0].status.initContainerStatuses[*].restartCount} {.items[0].status.containerStatuses[*].restartCount}')"
    "${kube[@]}" patch secret "${pre}model-credential" --type merge -p "{\"stringData\":{\"token\":\"stand-in-changed-$(date +%s)\"}}" >/dev/null
    changed=""
    for _ in $(seq 100); do
        out="$(cxask caller turn session="$session" model="$model")"
        if grep -q "status 200" <<<"$out" && "${kube[@]}" logs -l "app=egress,trial=$name" -c meter --tail=400 2>/dev/null | grepq "the plan's sign-in changed"; then changed=1; break; fi
        sleep 3
    done
    [ -n "$changed" ] || die "the meter did not take the changed sign-in up in five minutes; the last answer: $out"
    [ "$("${kube[@]}" get pod -l "app=egress,trial=$name" -o 'jsonpath={.items[0].status.initContainerStatuses[*].restartCount} {.items[0].status.containerStatuses[*].restartCount}')" = "$restarts" ] || die "the proxy's pod restarted"
    step "the sign-in was changed in the secret; the meter took it up with no restart (\"the plan's sign-in changed\"), and turns pass with the new one"
    echo "the trial's own proxy and meter work end to end for Codex in the trial $name; take it down with: scripts/trial.sh $context down"
    exit 0
fi

# Through the proxy, in the model's host's name, to the stand-in: the meter
# put its credential on the request (the stand-in takes no other).
out="$(ask caller)"; has "$out" "status 200"; has "$out" "text ok"
out="$(ask caller --stream)"; has "$out" "status 200"; has "$out" "text ok"
has "$(seen)" '"refused_for_the_credential":0'
has "$(seen)" '"requests":2'
step "an agent's pod asked the model's host through the trial's proxy, whole and streamed; the stand-in got the meter's credential, not the pod's placeholder"
"${kube[@]}" label pod "${pre}caller" agent- >/dev/null
sleep 8   # the meter reads the pod's labels again within a few seconds
out="$(ask caller)"; has "$out" "status 402"
has "$(seen)" '"requests":2'
"${kube[@]}" label pod "${pre}caller" agent=caller >/dev/null
sleep 8
step "the same pod, no longer saying it is an agent's, is refused by the trial's meter, and nothing reaches the stand-in"

# What the meter recorded, in the trial's own log: the pod's use, and the
# account's standing as the answers' headers gave it (ADR 0064).
usage="$(await model.usage '"agent":"caller"' 60)"
has "$usage" '"output_tokens":10'
has "$usage" '"requests":2'
reading="$(await usage.observed 'five_hour' 60)"
step "the trial's meter recorded the pod's use (2 requests, 10 tokens out) and read the account's standing from the answers"

# The plan's limit, as the API refuses for it: the caller is told, and the
# refusal is a reading.
standing '{"status":"rejected","windows":{"5h":{"utilization":1,"reset_in":1800,"status":"rejected"}}}'
out="$(ask caller)"; has "$out" "status 429"
await usage.observed 'rejected' 60 >/dev/null
standing '{"status":"allowed","windows":{"5h":{"utilization":0.1,"reset_in":1800,"status":"allowed"}}}'
step "a call refused for the plan's limit came back as 429, and is in the log as a reading"

# A limit of the agent's own at the proxy (ADR 0064), set by the owner with
# no deploy: over it, the meter holds the agent and the stand-in is not asked.
owner limit caller --day 1 >/dev/null
before="$(seen)"
held=""
for _ in $(seq 40); do
    out="$(ask caller)"
    if grep -q "status 4" <<<"$out" && ! grep -q "status 429" <<<"$out"; then held="$out"; break; fi
    sleep 3
done
[ -n "$held" ] || die "the agent was not held to its limit at the proxy; the last answer: $out"
owner limit caller off >/dev/null
step "over its limit at the proxy the agent was held: $(sed -n 's/^text //p' <<<"$held" | cut -c1-140)"
for _ in $(seq 40); do out="$(ask caller)"; grep -q "status 200" <<<"$out" && break; sleep 3; done
has "$out" "status 200"
step "with the limit lifted it passes again"

# The credential changes (ADR 0055): the secret is replaced; the meter and
# the stand-in each take the new one up when the cluster swaps the mounted
# file, with no restart, and requests pass again.
restarts="$("${kube[@]}" get pod -l "app=egress,trial=$name" -o 'jsonpath={.items[0].status.initContainerStatuses[*].restartCount} {.items[0].status.containerStatuses[*].restartCount}')"
"${kube[@]}" patch secret "${pre}model-credential" --type merge -p "{\"stringData\":{\"token\":\"stand-in-changed-$(date +%s)\"}}" >/dev/null
changed=""
for _ in $(seq 100); do
    if "${kube[@]}" logs -l "app=egress,trial=$name" -c meter --tail=200 2>/dev/null | grepq "the model's credential changed"; then changed=1; break; fi
    sleep 3
done
[ -n "$changed" ] || die "the meter did not take the changed credential up in five minutes"
for _ in $(seq 60); do out="$(ask caller)"; grep -q "status 200" <<<"$out" && break; sleep 3; done
has "$out" "status 200"
[ "$("${kube[@]}" get pod -l "app=egress,trial=$name" -o 'jsonpath={.items[0].status.initContainerStatuses[*].restartCount} {.items[0].status.containerStatuses[*].restartCount}')" = "$restarts" ] || die "the proxy's pod restarted"
step "the credential was changed in the secret; the meter took it up with no restart, and requests pass with the new one"
echo "a trial's own proxy and meter work end to end in the trial $name; take it down with: scripts/trial.sh $context down"
