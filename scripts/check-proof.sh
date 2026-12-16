#!/usr/bin/env bash
# The proof switch (ADR 0088): for one session, the meter forges the
# standing on the answers, armed and undone by a word. End to end in a
# trial with its own proxy and meter in front of the stand-in, and two
# standing agents, one of them named as the one it may be armed for:
#
#   1. nothing armed: the standing reaches a session as the stand-in sent
#      it; an agent the installation does not name cannot arm it, nor can
#      anybody arm it for a session of that agent's;
#   2. the named agent arms it for one session (past): within the meter's
#      asking that session's answers say the account is past the model's
#      own limit and answers on credits; another session of the same agent,
#      and the same session id sent from the other agent's pod, are told
#      what the stand-in said;
#   3. the second word (other): room, and credits off; the third
#      (withheld) with a header set by hand;
#   4. each answer changed is recorded with what the API had sent, and the
#      meter's own readings say what the stand-in said;
#   5. the meter is started again within the hour: still armed;
#   6. off: undone at the meter's next asking.
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-proof.sh CONTEXT   stands the trial up, checks, leaves it up
#   scripts/trial.sh CONTEXT down                           afterwards
#
# No harness runs here. With one (the proof itself), the session named is a
# throwaway with a harness home of its own (CLAUDE_CONFIG_DIR): the harness
# writes what it hears of credits to a file every session of a home reads.
#
# TRIAL_AGENT_BASE is an image for the agents' pods (the arming is by an
# agent's pod, with its own token). No model is asked and nothing is
# spent. That it lapses after an hour is not waited for here: the tests
# of the meter and of the dispatcher check it.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_only claude

cd "$(dirname "$0")/.."
die() { echo "check-proof: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-proof.sh CONTEXT"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an image for the agents' pods"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
step() { echo "ok: $*"; }
has() { grep -qF -- "$2" <<<"$1" || die "expected \"$2\" in:
$1"; }
hasnt() { ! grep -qF -- "$2" <<<"$1" || die "did not expect \"$2\" in:
$1"; }

values="$(mktemp)"
cat > "$values" <<'YAML'
agents:
  - name: named
    interactive: true
    model: claude-haiku-5-5
    storage: 1Gi
    resources:
      requests: {cpu: 100m, memory: 256Mi}
      limits: {memory: 640Mi}
  - name: other
    interactive: true
    model: claude-haiku-5-5
    storage: 1Gi
    resources:
      requests: {cpu: 100m, memory: 256Mi}
      limits: {memory: 640Mi}
egress:
  model:
    idle: 5s
    longest: 20s
    accounts:
      enabled: true
      mode: manual
      proofAgents: [named]
YAML
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_ACCOUNTS="first second" TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
rm -f "$values"
"${kube[@]}" rollout status "deployment/${pre}egress" --timeout=180s >/dev/null
"${kube[@]}" rollout status "deployment/${pre}model" --timeout=180s >/dev/null
for a in named other; do
    for _ in $(seq 60); do "${kube[@]}" get pod "${pre}agent-$a-0" >/dev/null 2>&1 && break; sleep 2; done
    "${kube[@]}" wait --for=condition=ready "pod/${pre}agent-$a-0" --timeout=300s >/dev/null
done
in_pod() { "${kube[@]}" exec "${pre}agent-$1-0" -- sh -c "$2"; }
for _ in $(seq 90); do in_pod other 'test -e /tmp/agent-session-ready' 2>/dev/null && break; sleep 2; done
owner() { scripts/trial.sh "$context" deploy dispatch "$@"; }
# What a session of an agent is told of the standing: AGENT SESSION.
ask() {
    local out
    for _ in 1 2 3 4 5; do
        out="$(in_pod "$1" "dispatcher stand-in ask --standing --session $2" 2>&1 || true)"
        grep -q "^status 200" <<<"$out" && break
        sleep 3
    done
    echo "$out"
}
meter_log() { "${kube[@]}" logs "deployment/${pre}egress" -c meter --tail=-1 2>&1; }
# Wait until the session's answers carry (or no longer carry) a header's value.
until_told() {  # AGENT SESSION 'header NAME: VALUE' [SECONDS]
    local out
    for _ in $(seq "${4:-25}"); do
        out="$(ask "$1" "$2")"
        grep -qF -- "$3" <<<"$out" && { echo "$out"; return 0; }
        sleep 2
    done
    die "session $2 of $1 was not told \"$3\": $out
$(meter_log | tail -8)"
}
acts() { owner log --type model.proof.act --last 200 2>/dev/null | grep -c '"phase"' || true; }

# 1. Nothing armed; who may not arm it, and what for.
has "$(owner account proof 2>&1)" "The proof switch is off"
plain="$(ask named proof-1)"
has "$plain" "status 200"
has "$plain" "header status: allowed"
hasnt "$plain" "7d_oi"
out="$(in_pod other "dispatcher account proof proof-1 past" 2>&1 || true)"
has "$out" "egress.model.accounts.proofAgents: named"
out="$(in_pod named "dispatcher account proof proof-1 sideways" 2>&1 || true)"
has "$out" "past, other or withheld"
[ "$(acts)" -eq 0 ] || die "an answer was changed with nothing armed: $(owner log --type model.proof.act --last 5)"
step "with nothing armed a session is told what the stand-in said; an agent the installation does not name cannot arm it"

# 2. Armed by the named agent, for one session.
out="$(in_pod named "dispatcher account proof proof-1 past" 2>&1)"
has "$out" "The proof switch is armed for proof-1, phase past, by agent/named"
has "$out" "dispatcher account proof off"
past="$(until_told named proof-1 "header status: rejected")"
has "$past" "status 200"
has "$past" "header representative-claim: seven_day_overage_included"
has "$past" "header 7d_oi-status: rejected"
has "$past" "header 7d_oi-utilization: 1"
has "$past" "header overage-status: allowed"
has "$past" "header 5h-status: allowed"
has "$(meter_log)" "the proof switch is armed"
out="$(ask named proof-2)"
has "$out" "header status: allowed"; hasnt "$out" "7d_oi"
out="$(ask other proof-1)"
has "$out" "header status: allowed"; hasnt "$out" "7d_oi"
step "armed by the named agent: its one session is told the account is past the model's own limit and on credits; its other session, and that session's id from another agent's pod, are told what the stand-in said"

# 3. The second word, and the third with a header set by hand.
in_pod named "dispatcher account proof proof-1 other" >/dev/null
out="$(until_told named proof-1 "header overage-status: rejected")"
has "$out" "header status: allowed"
has "$out" "header overage-disabled-reason: org_level_disabled"
has "$out" "header 7d_oi-utilization: 0.6"
owner account proof proof-1 withheld --set overage-disabled-reason=out_of_credits >/dev/null
out="$(until_told named proof-1 "header overage-disabled-reason: out_of_credits")"
has "$out" "header status: allowed"
has "$out" "header 7d_oi-status: allowed"
has "$out" "header 7d_oi-utilization: 0.99"
has "$(owner account proof 2>&1)" "phase withheld, by owner"
step "the second word says room and credits off; the third, by the owner, the past standing withheld, with a header set by hand"

# 4. Recorded, and the meter's own readings stay what the stand-in said.
log="$(owner log --type model.proof.act --last 200 2>/dev/null)"
has "$log" '"session":"proof-1"'
has "$log" '"agent":"named"'
has "$log" '"phase":"past"'
has "$log" '"was":{'
hasnt "$log" '"session":"proof-2"'
hasnt "$log" '"agent":"other"'
hasnt "$(owner log --type usage.observed --last 200 2>/dev/null)" '"status":"rejected"'
[ "$(owner log --type model.proof --last 20 2>/dev/null | grep -c '"phase"')" -eq 3 ] || die "the three words are not three events: $(owner log --type model.proof --last 20)"
step "each answer changed is recorded with what the stand-in had sent, for that session and agent only; no reading of the meter's says rejected"

# 5. The meter started again within the hour is told it again.
"${kube[@]}" delete pod -l "app=egress,trial=$name" --wait=false >/dev/null
sleep 3
"${kube[@]}" rollout status "deployment/${pre}egress" --timeout=180s >/dev/null
until_told named proof-1 "header overage-disabled-reason: out_of_credits" 45 >/dev/null
step "the meter, started again within the hour, is armed again by the log's word"

# 6. Off.
out="$(in_pod named "dispatcher account proof off" 2>&1)"
has "$out" "The proof switch is off"
before="$(acts)"
out="$(until_told named proof-1 "header status: allowed" 25)"
for _ in $(seq 15); do out="$(ask named proof-1)"; grep -q "7d_oi" <<<"$out" || break; sleep 2; done
hasnt "$out" "7d_oi"
sleep 2
settled="$(acts)"
ask named proof-1 >/dev/null
[ "$(acts)" -eq "$settled" ] || die "an answer was changed after the switch was turned off (before $before, then $settled, now $(acts))"
has "$(meter_log)" "the proof switch is off"
step "off: at the meter's next asking the session is told what the stand-in said again, and nothing more is recorded"
echo "check-proof: all passed"
