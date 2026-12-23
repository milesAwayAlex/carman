#!/usr/bin/env bash
# A roll of the egress proxy and its meter cuts no model turn (ADR
# 0178), end to end in a trial with real harnesses and no
# model: a trial with a proxy and meter of its own in front of the stand-in
# (ADR 0068), whose answers take half a minute.
#
#   1. a turn is under way through the proxy, its first answer half told,
#      and a pod makes a new request twice a second;
#   2. the proxy is rolled twice in a row, as a deploy does that changes it
#      and then a credential it reads as it starts: each new pod is ready
#      in seconds, while the first goes on, told to end;
#   3. the answer under way ends whole, on the pod told to end; the turn
#      goes on through a pod after it and ends well, no request of it asked
#      twice; no new request is refused; the first pod ends once its last
#      answer has;
#   4. two at once share what they must: a renewal beside the proxy never
#      runs twice at a time, the turn's session stays bound to the account
#      it was on, and every request is in the dispatcher's log.
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-egress-roll.sh CONTEXT   stands the trial up, checks, leaves it up (about three minutes)
#   scripts/trial.sh CONTEXT down                                 afterwards
#
# TRIAL_AGENT_BASE is an image with the harness. Nothing is asked of a
# model and nothing is spent. With HARNESS=codex two turns are under way at
# once, a Codex's (`codex exec`, the plan's host the trial meter's) beside
# the first harness's.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_side claude codex

cd "$(dirname "$0")/.."
die() { echo "check-egress-roll: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-egress-roll.sh CONTEXT"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an image with the harness"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
step() { echo "ok: $*"; }

work="$(mktemp -d)"
followers=()
trap 'for p in "${followers[@]}"; do kill "$p" 2>/dev/null || true; done; rm -rf "$work"' EXIT
workers=(worker) tiers="" codex=""
if [ "$HARNESS" = codex ]; then
    workers+=(coworker)
    tiers='tiers:
  work-codex: {model: gpt-5.6-luna, effort: low, harness: codex}'
    codex='  - {name: coworker, takesMessages: true, tools: all, models: [work-codex], budgetUSD: 0.3, deadlineSeconds: 600}'
fi
# The renewal keeps, in the home its pods share, each round it ran and any
# that began while another ran.
cat > "$work/values.yaml" <<YAML
$tiers
agents:
  - {name: worker, takesMessages: true, tools: all, models: [claude-haiku-5-5], budgetUSD: 0.3, deadlineSeconds: 600}
$codex
dispatcher: {maxRunning: 4}
egress:
  renewals:
    - key: rolled
      every: 1
      command: [sh, -c, 'mkdir "\$HOME/busy" || echo "\$HOSTNAME" >> "\$HOME/overlaps"; echo "\$HOSTNAME" >> "\$HOME/rounds"; sleep 1; rmdir "\$HOME/busy"; echo "Bearer made-up-rolled"']
  model:
    idle: 5s
    longest: 20s
    accounts: {enabled: true, mode: manual, binding: live}
YAML
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_ACCOUNTS="first second" TRIAL_VALUES="$work/values.yaml" scripts/trial.sh "$context" up | tail -1
"${kube[@]}" rollout status "deployment/${pre}egress" --timeout=180s >/dev/null
image="$("${kube[@]}" get deployment "${pre}dispatcher" -o 'jsonpath={.spec.template.spec.containers[0].image}')"
"${kube[@]}" delete pod "${pre}prober" --ignore-not-found --grace-period=1 >/dev/null
"${kube[@]}" apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: ${pre}prober
  labels: {made-by/place: "${DISPATCHER_PLACE:-host}", trial: "$name", app: "${pre}prober", agent: "prober"}
spec:
  containers:
    - name: main
      image: $image
      # A new connection for each request, as a turn that begins makes.
      command: [sh, -c, "sleep 3; while :; do echo \"\$(date +%T) \$(timeout 20 dispatcher stand-in ask --model stand-in 2>&1 | head -1)\"; sleep 0.5; done"]
      resources: {requests: {cpu: 10m, memory: 16Mi}, limits: {memory: 128Mi}}
      env:
        - {name: HTTPS_PROXY, value: "http://${pre}egress:3128"}
        - {name: EGRESS_CA, value: /etc/agent/egress/ca.crt}
        - {name: CLAUDE_CODE_OAUTH_TOKEN, value: held-by-the-trial-proxy}
      volumeMounts: [{name: ca, mountPath: /etc/agent/egress, readOnly: true}]
  volumes:
    - name: ca
      configMap: {name: ${pre}egress-ca}
YAML
owner() { scripts/trial.sh "$context" deploy dispatch "$@" 2>/dev/null; }
# The proxy's pods: name, and `ending` for one told to end.
pods() { "${kube[@]}" get pods -l "app=egress,trial=$name" -o 'go-template={{range .items}}{{.metadata.name}}{{if .metadata.deletionTimestamp}} ending{{end}}{{"\n"}}{{end}}'; }
serving() { pods | grep -v ending | tail -1 || true; }
follow() {  # POD: its proxy's and its meter's log, kept past its end
    "${kube[@]}" logs -f "$1" -c envoy > "$work/$1.envoy" 2>/dev/null & followers+=("$!")
    "${kube[@]}" logs -f "$1" -c meter > "$work/$1.meter" 2>/dev/null & followers+=("$!")
}

# 1. The turns: an answer that asks for a command, then a last one, each
# half a minute long.
first="$(serving)"
[ -n "$first" ] || die "no pod of the trial's proxy runs: $(pods)"
follow "$first"
said='Do it.
stand-in: slow 30
stand-in: use Bash {"command":"echo one"}'
declare -A message=()
for w in "${workers[@]}"; do
    message[$w]="$(owner send "$w" "$said" | sed -n 's/^\([0-9a-f-]*\) \(delivered\|waiting\).*/\1/p')"
    [ -n "${message[$w]}" ] || die "the message to $w was not taken"
done
address() { "${kube[@]}" get pods -l "trial=$name" -o 'jsonpath={range .items[*]}{.metadata.name} {.status.podIP}{"\n"}{end}' | sed -n "s/^message-${message[$1]}-[^ ]* //p" | head -1; }
declare -A from=()
for w in "${workers[@]}"; do
    for _ in $(seq 60); do from[$w]="$(address "$w")"; [ -n "${from[$w]}" ] && break; sleep 1; done
    [ -n "${from[$w]}" ] || die "no pod runs for the message to $w"
done
# An answer under way is in no log yet: the stand-in says what it was asked.
asked() { "${kube[@]}" exec "${pre}prober" -- wget -q -O - "http://${pre}model:8080/stand-in/seen" 2>/dev/null || true; }
under_way() {
    local seen; seen="$(asked)"
    grep -qF '"claude-haiku-5-5":' <<<"$seen" && { [ "$HARNESS" != codex ] || grep -q '"responses":[1-9]' <<<"$seen"; }
}
for _ in $(seq 60); do under_way && break; sleep 1; done
under_way || die "the turns did not begin; the stand-in was asked: $(asked)"
sleep 4

# 2. Two rolls.
roll() {
    local began; began="$(date +%s)"
    "${kube[@]}" rollout restart "deployment/${pre}egress" >/dev/null
    "${kube[@]}" rollout status "deployment/${pre}egress" --timeout=120s >/dev/null || die "the proxy did not roll: $(pods)"
    took=$(($(date +%s) - began))
}
roll; one=$took; second="$(serving)"; follow "$second"
grep -q "^$first ending$" <<<"$(pods)" || die "the first pod is not there, told to end, as the second serves: $(pods)"
roll; two=$took; third="$(serving)"; follow "$third"
grep -q "^$first ending$" <<<"$(pods)" || die "the first pod was gone before its answers were done: $(pods)"
step "the proxy rolled twice, each new pod serving after ${one}s and ${two}s, while the first pod, told to end, went on with the answers under way"

# 3. The turns end well, each request asked once.
usage() { owner log --type run.usage --last 50 | grep -F "\"message\":\"${message[$1]}\"" | tail -1 || true; }
for w in "${workers[@]}"; do
    for _ in $(seq 60); do ran="$(usage "$w")"; [ -n "$ran" ] && break; sleep 2; done
    grep -qF '"outcome":"done"' <<<"$ran" || die "the turn of $w did not end well: ${ran:-nothing recorded}
$(cat "$work"/*.envoy | grep -F "from=${from[$w]} ")"
done
for _ in $(seq 60); do grep -q "^$first" <<<"$(pods)" || break; sleep 1; done
! grep -q "^$first" <<<"$(pods)" || die "the first pod goes on with nothing under way: $(tail -3 "$work/$first.meter")"
grep -qF "nothing is under way: the meter ends" "$work/$first.meter" || die "the first pod's meter did not say it ended with nothing under way: $(tail -5 "$work/$first.meter")"
for w in "${workers[@]}"; do
    [ "$w" = worker ] && what=model path=/v1/messages || what=codex path=/backend-api/codex/responses
    whole() { grep -F " status=200 flags=- " | sed -n 's/.* ms=\([0-9]*\).*/\1/p' | awk '$1 >= 25000' | wc -l; }
    # The proxy writes its log every ten seconds.
    for _ in $(seq 20); do
        lines="$(cat "$work"/*.envoy | grep -F " egress $what from=${from[$w]} POST " | grep -F "$path" | grep -v count_tokens || true)"
        [ "$(whole <<<"$lines")" -lt 2 ] || break
        sleep 1
    done
    [ "$(whole <<<"$lines")" -eq 2 ] || die "the turn of $w was not two answers told whole:
$lines"
    ! grep -vF " status=200 flags=- " <<<"$lines" | grepq . || die "a request of $w's turn was cut or refused:
$lines"
    [ "$(grep -F "from=${from[$w]} POST " "$work/$first.envoy" | grep -F "$path" | whole)" -ge 1 ] || die "the answer under way as the proxy rolled did not end on the pod told to end:
$lines"
    step "$w's turn ended well: its answer under way was told whole by the pod told to end, and the next once, with no request cut, refused or asked again"
done
probes="$("${kube[@]}" logs "${pre}prober")"
"${kube[@]}" delete pod "${pre}prober" --wait=false >/dev/null   # it asks on, which another check of this trial would count
n="$(grep -c 'status 200' <<<"$probes" || true)"
! grep -v 'status 200' <<<"$probes" | grepq . || die "new requests failed during the rolls:
$(grep -v 'status 200' <<<"$probes" | head -5)"
[ "$n" -ge 40 ] || die "only $n new requests were made"
step "none of $n new requests made meanwhile, two a second, was refused"

# 4. What two pods share.
kept() { "${kube[@]}" exec "$third" -c renew-rolled -- sh -c "cat \$HOME/$1 2>/dev/null || true"; }
[ -z "$(kept overlaps)" ] || die "the renewal ran twice at once: $(kept overlaps)"
[ "$(kept rounds | sort -u | wc -l)" -ge 3 ] || die "the renewal did not run in each of the three pods: $(kept rounds | sort | uniq -c)"
step "the renewal ran in each of the three pods and never twice at once ($(kept rounds | wc -l) rounds)"
# The turn's pod is this run's alone: a trial may be used for several.
records_of() {  # WORKER: what the meters recorded of what its turn asked of a model
    local pod; pod="$(usage "$1" | sed -n 's/.*"pod":"\([^"]*\)".*/\1/p')"
    [ -z "$pod" ] || owner log --type model.usage --last 500 | grep -F "\"pod\":\"$pod\"" | grep -F '"model":' || true
}
for _ in $(seq 30); do
    session="$(records_of worker | sed -n 's/.*"sessions":\["\([^"]*\)".*/\1/p' | head -1)"
    [ -n "$session" ] && break; sleep 2
done
[ -n "$session" ] || die "no meter recorded the session of the first harness's turn: $(records_of worker)"
placed="$(owner log --type model.binding --last 200 | grep -F '"kind":"placed"' | grep -F "$session" || true)"
[ "$(grep -c . <<<"$placed")" -eq 1 ] || die "the first harness's session was not placed once: $placed"
! owner log --type model.binding --last 200 | grep -F "$session" | grepq -F '"kind":"moved"' || die "the session was moved between accounts by the roll"
step "the session was placed on an account once, and stayed on it through a meter that had not placed it"
for w in "${workers[@]}"; do
    want="$(cat "$work"/*.envoy | grep -E " egress (model|codex) from=${from[$w]} POST " | grep -E '/v1/messages[? ]|/codex/responses ' | grep -vc count_tokens || true)"
    for _ in $(seq 30); do
        records="$(records_of "$w")"
        got="$(grep -o '"requests":[0-9]*' <<<"$records" | cut -d: -f2 | awk '{n += $1} END {print n + 0}')"
        [ "$got" -ge "$want" ] && break; sleep 2
    done
    [ "$got" -eq "$want" ] || die "$w made $want requests, and the meters recorded $got: $records
$(grep -i 'not sent\|refused\|error' "$work"/*.meter | tail -5)"
    grep -qF "\"meter\":\"$first\"" <<<"$records" || die "the first pod's meter did not record the answer it ended with: $records"
done
step "every request of the turns is in the dispatcher's log, once, whichever pod's meter counted it"
echo "check-egress-roll: all passed on $HARNESS; scripts/trial.sh $context down takes the trial down"
