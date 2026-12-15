#!/usr/bin/env bash
# Every account is read (ADR 0088), end to end
# in a trial with its own proxy and meter in front of the stand-in for the
# model's API, two made-up accounts there, and sessions bound to accounts
# (live). The meter holds the second account; the first is the preferred
# one. Tried:
#
#   1. with TRIAL_AGENT_BASE, the usage reading's own job, a real harness:
#      it reads the model due once on each account, and each answer is
#      recorded as that account's standing;
#   2. a request of the reading agent's pod that names an account goes out
#      on it, each of the two, and binds and places nothing;
#   3. another agent's request that names an account goes as it would
#      have, and one that names an account the meter has not is refused;
#   4. an account at its limit is read all the same: refused, it rests;
#      read again when the limit is allowed, the rest is over.
#
#   scripts/check-reading.sh CONTEXT                          stands the trial up, checks, and leaves it up
#   TRIAL_AGENT_BASE=IMAGE scripts/check-reading.sh CONTEXT   with the job itself (an image with the harness)
#   scripts/trial.sh CONTEXT down                             afterwards
#
# No model is asked and nothing is spent.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_side claude \
    'the reading job'\''s pod reads the plan'\''s usage path through the meter, and another pod is refused it (C6)'

cd "$(dirname "$0")/.."
die() { echo "check-reading: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: scripts/check-reading.sh CONTEXT"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
step() { echo "ok: $*"; }
has() { grep -qF -- "$2" <<<"$1" || die "expected \"$2\" in:
$1"; }

# The reading on, of its own model alone, and started by nothing but this.
values="$(mktemp)"
cat > "$values" <<'YAML'
usage:
  enabled: true
  schedule: "0 0 1 1 *"
  model: claude-haiku-5-5
  skipModels: [claude-sonnet-5-5, claude-opus-5-5, claude-fable-5-2]
  resources:
    requests: {cpu: 50m, memory: 128Mi}
    limits: {memory: 768Mi}
egress:
  model:
    idle: 5s
    longest: 20s
    accounts:
      enabled: true
      mode: manual
      binding: live
      bindingLapse: 10m
      bindingEvery: 5s
YAML
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_ACCOUNTS="second first" TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
rm -f "$values"
"${kube[@]}" rollout status "deployment/${pre}egress" --timeout=180s >/dev/null
"${kube[@]}" rollout status "deployment/${pre}model" --timeout=180s >/dev/null
image="$("${kube[@]}" get deployment "${pre}dispatcher" -o 'jsonpath={.spec.template.spec.containers[0].image}')"
pod() {  # NAME AGENT
    "${kube[@]}" apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: ${pre}$1
  labels: {made-by/place: "${DISPATCHER_PLACE:-host}", trial: "$name", app: "${pre}$1", agent: "$2"}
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
pod caller caller
pod reader usage
"${kube[@]}" wait --for=condition=ready "pod/${pre}caller" "pod/${pre}reader" --timeout=120s >/dev/null
sleep 2   # the network knows a new pod a moment after it starts

owner() { scripts/trial.sh "$context" deploy dispatch "$@"; }
did() { owner log --type model.binding --last 200 2>/dev/null || true; }
readings() { owner log --type usage.observed --last 200 2>/dev/null || true; }
ask() { "${kube[@]}" exec "${pre}$1" -- dispatcher stand-in ask --hour "${@:2}" 2>&1 || true; }
standin() { "${kube[@]}" exec "${pre}caller" -- sh -c "wget -q -O - $* http://${pre}model:8080$path" 2>&1 || true; }
seen() { path=/stand-in/seen standin; }
standing() { path=/stand-in/standing standin "--header 'content-type: application/json' --post-data '$1'"; }
asked_of() { seen | python3 -c 'import json,sys; print((json.load(sys.stdin).get("by_account") or {}).get(sys.argv[1], 0))' "$1"; }
# Where the next request goes out: the account whose count rises.
goes() {  # what to run
    local f s
    f="$(asked_of first)" s="$(asked_of second)"
    out="$("$@")"
    case "$(( $(asked_of first) - f )),$(( $(asked_of second) - s ))" in
    1,0) echo first ;; 0,1) echo second ;; 0,0) echo nowhere ;; *) echo "first +$(( $(asked_of first) - f )), second +$(( $(asked_of second) - s ))" ;;
    esac
}
of() { readings | grep -F '"agent":"usage"' | grep -cF "\"account\":\"$1\"" || true; }

owner account hold second 'the trial begins on the second' >/dev/null
sleep 18
standing '{"account":"first","status":"allowed","windows":{"5h":{"utilization":0.1,"reset_in":9000,"status":"allowed"},"7d":{"utilization":0.4,"reset_in":86400}}}'
standing '{"account":"second","status":"allowed","windows":{"5h":{"utilization":0.2,"reset_in":9000,"status":"allowed"},"7d":{"utilization":0.3,"reset_in":400000}}}'
has "$("${kube[@]}" logs "deployment/${pre}egress" -c meter --tail=-1 2>&1)" "a session's requests go out on its account"

# 1. The job itself.
if [ -n "${TRIAL_AGENT_BASE:-}" ]; then
    f="$(asked_of first)" s="$(asked_of second)"
    owner submit "${pre}agent-usage" "reading-$(date +%H%M%S)" >/dev/null
    for _ in $(seq 90); do
        [ "$(of first)" -ge 1 ] && [ "$(of second)" -ge 1 ] && break
        sleep 2
    done
    job="$("${kube[@]}" logs -l "app=${pre}agent-usage" --tail=40 2>&1 || true)"
    [ "$(of first)" -ge 1 ] && [ "$(of second)" -ge 1 ] || die "the job did not read both accounts (first: $(of first), second: $(of second) readings); it said:
$job
the meter's log:
$("${kube[@]}" logs "deployment/${pre}egress" -c meter --tail=20 2>&1)"
    [ "$(asked_of first)" -gt "$f" ] && [ "$(asked_of second)" -gt "$s" ] || die "the job's requests did not go out on both accounts: $(seen)"
    ! grep -qF '"kind":"placed"' <<<"$(did)" || die "the job's sessions were placed: $(did | cut -c1-300)"
    step "the usage reading's job, a real harness, read the model due on each account (first +$(( $(asked_of first) - f )), second +$(( $(asked_of second) - s )) requests), each answer recorded as that account's standing, and no session was placed"
else
    echo "skipped: the usage reading's own job (set TRIAL_AGENT_BASE, an image with the harness)"
fi

# 2. By hand, as the job's pod: each account by name; nothing bound.
[ "$(goes ask reader --session read-1 --account first)" = first ] || die "a reading that names the first account did not go out on it: $out"
[ "$(goes ask reader --session read-2 --account second)" = second ] || die "a reading that names the second account did not go out on it: $out"
sleep 8
! grep -qF '"session":"read-' <<<"$(did)" || die "a reading's session was told of by the bindings: $(did | grep read- | cut -c1-300)"
[ "$(of first)" -ge 1 ] && [ "$(of second)" -ge 1 ] || die "the readings were not recorded each under its account: $(readings | tail -4 | cut -c1-300)"
step "a request of the reading agent's pod went out on the account it named, each of the two, was recorded as that account's standing, and bound and placed nothing"

# 3. Another agent's word is not followed; an account the meter has not is refused.
[ "$(goes ask caller --session other --account second)" = first ] || die "another agent named the second account, and its request did not go where a new session is placed (first): $out"
out="$(ask reader --session read-3 --account third)"
has "$out" "status 400"; has "$out" "no account"
[ "$(goes ask reader --session read-4)" = first ] || die "the reading agent's request that names no account did not go as any session's: $out"
step "another agent's request that named an account went where it would have (placed on the first); a reading of an account the meter has not was refused"

# 4. An account at its limit is read all the same.
standing '{"account":"second","status":"rejected","windows":{"5h":{"utilization":1,"reset_in":600,"status":"rejected"}}}'
out="$(ask reader --session read-5 --account second)"; has "$out" "status 429"
for _ in $(seq 20); do grep -qF '"kind":"rested"' <<<"$(did)" && break; sleep 2; done
has "$(did)" '"kind":"rested"'
[ "$(goes ask reader --session read-6 --account second)" = second ] || die "an account that rests was not read: $out"
standing '{"account":"second","status":"allowed","windows":{"5h":{"utilization":0.1,"reset_in":9000,"status":"allowed"}}}'
[ "$(goes ask reader --session read-7 --account second)" = second ] || die "an account that rests was not read: $out"
for _ in $(seq 20); do grep -qF '"kind":"woke"' <<<"$(did)" && break; sleep 2; done
has "$(did)" '"kind":"woke"'
[ "$(grep -cF '"kind":"rested"' <<<"$(did)")" = 1 ] || die "the rest was told more than once: $(did | grep rested | cut -c1-300)"
step "the second account at its limit was read all the same: refused, it rested (told once); read again with the limit allowed, its rest was over"
echo "every account is read by name, in the trial $name. Take it down with: scripts/trial.sh $context down"
