#!/usr/bin/env bash
# A change of model by a session's harness is told (ADR
# 0092), end to end in a trial with a real harness and
# no model: a standing agent's pod with one session, in front of the
# stand-in. The harness writes an entry into the conversation's record when
# it changes the model by itself; getting a real harness to do that takes
# an account past a model's allowance, so here the entry is put into the
# session's record by hand, as a pod's harness wrote it, and everything
# after that is the real thing: the harness's Stop hook, with the record's
# path the harness gives it, the dispatcher, the notices.
#
#   1. a turn on its own model: the hook keeps its place in the record,
#      and nothing is recorded;
#   2. the entry: at the end of the next turn the switch is recorded once,
#      the session's line says what it asked for and what it is on, and
#      the owner's notice is made; a further turn records nothing more;
#   3. the session is opened again on its conversation with the model it
#      asked for: at the end of its next turn it is recorded as back, and
#      its line says nothing of it.
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-model-switch.sh CONTEXT   stands the trial up, checks, leaves it up
#   scripts/trial.sh CONTEXT down                                  afterwards
#
# TRIAL_AGENT_BASE is an image with the harness. Nothing is asked of a
# model and nothing is spent.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_only claude

cd "$(dirname "$0")/.."
die() { echo "check-model-switch: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-model-switch.sh CONTEXT"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an image with the harness"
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
  - name: desk
    interactive: true
    model: claude-haiku-5-5
    storage: 1Gi
    resources:
      requests: {cpu: 100m, memory: 256Mi}
      limits: {memory: 768Mi}
YAML
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
rm -f "$values"
pod="${pre}agent-desk-0"
for _ in $(seq 60); do "${kube[@]}" get pod "$pod" >/dev/null 2>&1 && break; sleep 2; done
"${kube[@]}" wait --for=condition=ready "pod/$pod" --timeout=300s >/dev/null
in_pod() { "${kube[@]}" exec "$pod" -- sh -c "$1"; }
owner() { scripts/trial.sh "$context" deploy dispatch "$@"; }
for _ in $(seq 90); do in_pod 'test -e /tmp/agent-session-ready' 2>/dev/null && break; sleep 2; done
in_pod 'test -e /tmp/agent-session-ready' || die "the pod's sessions were not ready; its log: $("${kube[@]}" logs "$pod" --tail=20 2>&1)"
in_pod 'agent-open moved "$HOME/work"' >/dev/null

peer() { owner peers 2>/dev/null | grep -E '^desk/moved ' || true; }
await_peer() {  # WORDS [NOT-WORDS] [SECONDS]
    local line
    for _ in $(seq "${3:-60}"); do
        line="$(peer)"
        if grep -qF -- "$1" <<<"$line" && { [ -z "${2:-}" ] || ! grep -qF -- "$2" <<<"$line"; }; then echo "$line"; return 0; fi
        sleep 2
    done
    die "peers did not come to say \"$1\"${2:+ without \"$2\"} of desk/moved; it says: $(peer)"
}
count() { owner log --type "$1" --last 50 2>/dev/null | grep -c '"session"' || true; }
# A turn: a message wakes the session, and it is idle and listening again.
turn() {
    local sent
    sent="$(owner send desk/moved "$1")"
    has "$sent" " delivered"
    sleep 3
    await_peer "idle" "not listening" 60 >/dev/null
}
await_peer "idle" "not listening" 90 >/dev/null

# 1. A turn on its own model. The harness writes the turn's answer into
# the record after its Stop hook has run: it is the session's listener,
# a moment later, that finds which model answered.
turn 'Say ok.'
place=""
for _ in $(seq 20); do
    place="$(in_pod 'cat /tmp/agent-harness-record/* 2>/dev/null' || true)"
    grep -qF '"model":"' <<<"$place" && break
    sleep 2
done
has "$place" '"model":"'
has "$place" '"offset":'
on="$(sed -n 's/.*"model":"\([^"]*\)".*/\1/p' <<<"$place" | head -1)"
record="$(sed -n 's/.*"path":"\([^"]*\)".*/\1/p' <<<"$place" | head -1)"
[ -n "$record" ] && [ -n "$on" ] || die "the hook's place names no record, or no model: $place"
session="$(basename "$record" .jsonl)"
in_pod "test -s '$record'" || die "the record the harness named to its hook is not there: $record"
# The model it is to have asked for: another than the one it is on.
asked=claude-sonnet-5-5
[ "$on" != "$asked" ] || asked=claude-haiku-5-5
[ "$(count session.model.switched)" -eq 0 ] || die "a switch is recorded of a session on its own model: $(owner log --type session.model.switched --last 5)"
hasnt "$(peer)" "changed its model"
step "after a turn on its own model the hook has its place in the record the harness named to it, has told which model answers, and nothing is recorded"

# 2. The harness's entry, as it writes one when the model needs usage
# credits the account has no consent for.
entry='{"parentUuid":null,"isSidechain":false,"type":"system","subtype":"model_consent_fallback","content":"Switched to the other model for this session · the model asked for requires usage credits · /model to change","level":"warning","choice":"cancelled","originalModel":"'"$asked"'","originalModelName":"The model asked for","fallbackModel":"'"$on"'","persistedAsDefault":false,"isMeta":false,"uuid":"0f0f0f0f-1111-4222-8333-444455556666","timestamp":"'"$(date -u +%Y-%m-%dT%H:%M:%S.000Z)"'","userType":"external","entrypoint":"cli","sessionId":"'"$session"'","version":"0"}'
"${kube[@]}" exec -i "$pod" -- sh -c 'cat >> "$1"' sh "$record" <<<"$entry"
turn 'Say ok again.'
for _ in $(seq 20); do [ "$(count session.model.switched)" -ge 1 ] && break; sleep 2; done
log="$(owner log --type session.model.switched --last 5)"
has "$log" '"by":"harness"'
has "$log" "\"from\":\"$asked\""
has "$log" "\"to\":\"$on\""
has "$log" '"name":"moved"'
has "$log" '"why":"cancelled"'
line="$(await_peer "its harness changed its model: asked for $asked, on $on since " "" 15)"
has "$line" "(the model needs usage credits on this account)"
notice=""
for _ in $(seq 15); do
    notice="$(owner log --type notice.withheld --last 20 2>/dev/null | grep -F 'changed the model of session moved' || true)"
    [ -n "$notice" ] && break
    sleep 2
done
has "$notice" "The harness changed the model of session moved of agent desk"
has "$notice" "asked for $asked and is now answered by $on"
has "$notice" "the model asked for requires usage credits"
has "$notice" "/exit there, then carman go ${session:0:8}"
turn 'Say ok a third time.'
[ "$(count session.model.switched)" -eq 1 ] || die "the switch is recorded more than once: $(owner log --type session.model.switched --last 5)"
[ "$(owner log --type notice.withheld --last 50 2>/dev/null | grep -cF 'changed the model of session moved')" -eq 1 ] || die "the owner would be told more than once"
[ "$(count session.model.back)" -eq 0 ] || die "it is recorded as back while it is answered by the other model"
step "the entry in its record was found at the end of the turn: the switch is recorded once, by the harness; the session's line says what it asked for and what it is on; one notice for the owner was made, and a further turn made no other"

# 3. Opened again on its conversation with the model it asked for (what
# /exit and carman go do, with the agent's model).
in_pod 'agent-open --close moved' >/dev/null
sleep 2
in_pod "agent-open --model $asked moved \"\$HOME/work\" $session" >/dev/null
await_peer "idle" "not listening" 90 >/dev/null
has "$(peer)" "its harness changed its model"
turn 'Say ok on your own model.'
for _ in $(seq 20); do [ "$(count session.model.back)" -ge 1 ] && break; sleep 2; done
back="$(owner log --type session.model.back --last 5)"
has "$back" "\"model\":\"$asked\""
has "$back" "\"was_on\":\"$on\""
await_peer "idle" "changed its model" 15 >/dev/null
[ "$(count session.model.switched)" -eq 1 ] || die "the record's old entry was told again when the session was opened again: $(owner log --type session.model.switched --last 5)"
step "opened again on its conversation with the model it asked for: at the end of its next turn it is recorded as back, its line says nothing of the switch, and the entry of before was not told again"
echo "check-model-switch: all passed; scripts/trial.sh $context down takes the trial down"
