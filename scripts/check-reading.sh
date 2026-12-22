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
#
# With HARNESS=codex (ADR 0148, slice C6), a part for Codex alone, in a
# trial on Codex (TRIAL_AGENT_BASE) whose meter sends the plan's host to the
# stand-in, with no harness and no model: the reading agent's pod asks the
# plan's usage path through the meter (dispatcher reading --codex), which
# records the answer as a reading of the plan (provider codex, no model,
# the stand-in's Codex windows), and a limit reached as the plan's refusal;
# another pod is refused it and nothing is recorded; the usage reading's
# own job reads it too; and dispatcher plan says Codex's account on its own
# readings. The steps above are the first harness's (the matrix's table).
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_side claude codex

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

if [ "$HARNESS" = codex ]; then
    [ -n "${TRIAL_AGENT_BASE:-}" ] || harness_skip "HARNESS=codex needs TRIAL_AGENT_BASE, the image a trial on Codex lays Codex over"
    part='the reading job'\''s pod reads the plan'\''s usage path through the meter, and another pod is refused it (C6)'
    die() { harness_part "$part" fail "$*"; echo "check-reading: $*" >&2; exit 1; }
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
  codex:
    account: plan-a
YAML
    TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
    rm -f "$values"
    "${kube[@]}" rollout status "deployment/${pre}egress" --timeout=180s >/dev/null
    "${kube[@]}" rollout status "deployment/${pre}model" --timeout=180s >/dev/null
    image="$("${kube[@]}" get deployment "${pre}dispatcher" -o 'jsonpath={.spec.template.spec.containers[0].image}')"
    for p in "caller caller" "reader usage"; do
        set -- $p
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
      volumeMounts: [{name: ca, mountPath: /etc/agent/egress, readOnly: true}]
  volumes:
    - name: ca
      configMap: {name: ${pre}egress-ca}
YAML
    done
    "${kube[@]}" wait --for=condition=ready "pod/${pre}caller" "pod/${pre}reader" --timeout=120s >/dev/null
    sleep 2   # the network knows a new pod a moment after it starts
    owner() { scripts/trial.sh "$context" deploy dispatch "$@"; }
    codex_readings() { owner log --type usage.observed --last 200 2>/dev/null | grep -F '"provider":"codex"' || true; }
    standing() { "${kube[@]}" exec "${pre}caller" -- wget -q -O - --header 'content-type: application/json' --post-data "$1" "http://${pre}model:8080/stand-in/standing" >/dev/null; }
    read_as() { "${kube[@]}" exec "${pre}$1" -- dispatcher reading --codex 2>&1 || true; }
    await_reading() {  # WORDS: a reading of the plan with them, newer than the count given
        local before="$1" words="$2"
        for _ in $(seq 30); do
            [ "$(codex_readings | wc -l)" -gt "$before" ] && codex_readings | tail -n +"$((before + 1))" | grepq -F -- "$words" && return 0
            sleep 2
        done
        die "no new reading of Codex's plan saying $words; the last: $(codex_readings | tail -2 | cut -c1-400)
the meter's log: $("${kube[@]}" logs "deployment/${pre}egress" -c meter --tail=15 2>&1)"
    }

    # 1. By hand, as the reading job's pod: read and recorded.
    standing '{"provider":"codex","status":"allowed","windows":{"5h":{"utilization":0.33,"reset_in":9000},"7d":{"utilization":0.44,"reset_in":300000}}}'
    n="$(codex_readings | wc -l)"
    out="$(read_as reader)"
    grep -qF "five_hour 33%" <<<"$out" && grep -qF "seven_day 44%" <<<"$out" || die "the reading agent's pod was not answered the plan's standing: $out"
    await_reading "$n" '"agent":"usage"'
    rec="$(codex_readings | tail -1)"
    grep -qF '"account":"plan-a"' <<<"$rec" && grep -qF '"model":""' <<<"$rec" && grep -qF '"utilization":0.33' <<<"$rec" && grep -qF '"utilization":0.44' <<<"$rec" ||
        die "the reading is not the plan's, of account plan-a and no model, with its windows: $(cut -c1-400 <<<"$rec")"
    step "the reading agent's pod asked the plan's usage path through the meter, with no harness and no model: $out; recorded as a reading of the plan (provider codex, account plan-a, no model)"

    # 2. Another pod is refused it, and nothing is recorded.
    n="$(codex_readings | wc -l)"
    out="$(read_as caller)"
    grep -qF "403" <<<"$out" && grep -qF "reading job's to ask" <<<"$out" || die "another agent's pod was not refused the plan's standing: $out"
    sleep 8
    [ "$(codex_readings | wc -l)" = "$n" ] || die "a refused ask was recorded: $(codex_readings | tail -1 | cut -c1-300)"
    step "another agent's pod was refused the plan's standing (403), and nothing was recorded"

    # 3. A limit reached is the plan's refusal, until its reset.
    standing '{"provider":"codex","status":"rejected","windows":{"5h":{"utilization":1,"reset_in":3600,"status":"rejected"}}}'
    n="$(codex_readings | wc -l)"
    out="$(read_as reader)"
    grep -qF "LIMIT REACHED (five_hour)" <<<"$out" || die "a limit reached was not said: $out"
    await_reading "$n" '"refused":{"limit":"five_hour"'
    step "a limit reached is read as the plan's refusal: $out"
    standing '{"provider":"codex","status":"allowed","windows":{"5h":{"utilization":0.35,"reset_in":9000,"status":"allowed"}}}'

    # 4. The job itself.
    n="$(codex_readings | wc -l)"
    owner submit "${pre}agent-usage" "reading-$(date +%H%M%S)" >/dev/null
    for _ in $(seq 90); do
        [ "$(codex_readings | wc -l)" -gt "$n" ] && break
        sleep 2
    done
    # Recorded before the job says so: give it a moment to print.
    for _ in $(seq 15); do
        job="$("${kube[@]}" logs -l "app=agent-usage,trial=$name" --tail=40 2>&1 || true)"
        grep -qF "read the plan's standing of Codex" <<<"$job" && break
        sleep 2
    done
    [ "$(codex_readings | wc -l)" -gt "$n" ] || die "the usage reading's job did not read the plan's standing; it said:
$job"
    grep -qF "read the plan's standing of Codex" <<<"$job" || die "the job did not say it read the plan's standing: $job"
    step "the usage reading's own job read the plan's standing of Codex: $(grep -F "read the plan's standing of Codex" <<<"$job" | tail -1)"

    # 5. The plan reckons Codex's account on its own readings.
    plan="$(owner plan)"
    grep -qF "the plan of Codex's plan" <<<"$plan" && grep -qF "account plan-a (held by the proxy" <<<"$plan" || die "the plan does not say Codex's account:
$plan"
    step "dispatcher plan says Codex's account on its own readings: $(grep -F 'account plan-a (held' <<<"$plan" | sed 's/^ *//' | cut -c1-160)"
    harness_part "$part" pass
    echo "Codex's plan is read by the reading job alone, in the trial $name. Take it down with: scripts/trial.sh $context down"
    harness_end
    exit 0
fi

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
ask() { "${kube[@]}" exec "${pre}$1" -- dispatcher stand-in ask --model stand-in --hour "${@:2}" 2>&1 || true; }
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
    job="$("${kube[@]}" logs -l "app=agent-usage,trial=$name" --tail=40 2>&1 || true)"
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
