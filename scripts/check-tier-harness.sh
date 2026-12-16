#!/usr/bin/env bash
# The harness of a tier, in one sandbox trial (ADR 0148, slice A1): a
# live trial dispatcher with `lifecycle: sessions` on one agent, tiers of
# both harnesses (a Codex tier needs the installation's Codex account,
# egress.codex.enabled, which is all the trial says of one), a real
# harness and the stand-in for the model (no model is asked).
#
# Tried: a task on the Codex tier, by --tier and by its name as the model,
# is made on Codex (slice B3b took the list's row off) and says so
# (harness_name: codex), and is cancelled at once (check-session-runner.sh
# with HARNESS=codex runs a Codex session); a queue item on it too,
# dropped; a task on a tier of the first harness runs as before, its
# session started on that tier's model, and finishes; both it and its
# session's profile record the harness (harness_name: claude).
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-tier-harness.sh CONTEXT [--keep]
#
# IMAGE is an agent image with the harness. The trial is taken down at
# the end unless --keep. As the other lifecycle checks do, the trial's
# volumes are made here (sessions.volume.madeElsewhere) and deleted here.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_none
cd "$(dirname "$0")/.."
context="${1:-}" keep="${2:-}"
die() { echo "check-tier-harness: $*" >&2; exit 1; }
step() { echo "ok $(date -u +%H:%M:%S): $*"; }
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-tier-harness.sh CONTEXT [--keep]"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an agent image with the harness"
for c in go python3 base64; do command -v "$c" >/dev/null || die "$c is not here"; done
name="$(scripts/trial.sh "$context" name)"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
work=".local/trial/$name/tier-harness"
mkdir -p "$work"

cat > "$work/values.yaml" <<EOF
egress:
  codex: {enabled: true}
tiers:
  check: {model: claude-haiku-5-5, effort: low}
  work-codex: {model: gpt-6.3-astra, effort: high, harness: codex}
agents:
  - name: worker
    lifecycle: sessions
    tools: all
    models: [check]
sessions:
  grace: 20s
  volume: {size: 1Gi, madeElsewhere: true}
  resources:
    requests: {memory: 256Mi, cpu: 50m}
    limits: {memory: 1Gi}
EOF
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_VALUES="$work/values.yaml" scripts/trial.sh "$context" up | tail -1
maker="" forward=""
finish() {
    [ -z "$maker" ] || kill "$maker" 2>/dev/null || true
    [ -z "$forward" ] || kill "$forward" 2>/dev/null || true
    if [ "$keep" = --keep ]; then
        echo "the trial is kept: scripts/trial.sh $context down"
    else
        { scripts/trial.sh "$context" down >/dev/null || echo "the trial was not taken down; scripts/trial.sh $context list says what is left" >&2; }
    fi
}
trap finish EXIT

# The owner's client, from this checkout, through a forwarded port.
mkdir -p "$work/bin"
bin="$(cd "$work/bin" && pwd)"
CGO_ENABLED=0 go build -o "$bin/" ./cmd/dispatcher || die "the client did not build"
port="$("${kube[@]}" get service "$name-dispatcher" -o 'jsonpath={.spec.ports[0].port}')"
"${kube[@]}" port-forward "service/$name-dispatcher" ":$port" > "$work/forward.log" 2>&1 &
forward=$!
durl=""
for _ in $(seq 50); do
    durl="$(sed -n 's|^Forwarding from 127\.0\.0\.1:\([0-9]*\) .*|http://127.0.0.1:\1|p' "$work/forward.log" | head -1)"
    [ -z "$durl" ] || break
    sleep 0.2
done
[ -n "$durl" ] || die "could not forward a port to the trial's dispatcher"
token_file=".local/trial/$name/dispatcher-owner.token"
[ -s "$token_file" ] || die "no owner token at $token_file"
owner() {
    (unset DISPATCHER_SESSION CLAUDE_CODE_SESSION_ID DISPATCHER_PLACE
     DISPATCHER_IDENTITY=/dev/null DISPATCHER_URL="$durl" DISPATCHER_TOKEN="$(tr -d '\n' < "$token_file")" "$bin/dispatcher" "$@")
}
events() { owner log --type "$1" --last 300; }
await() {  # SECONDS TYPE WORDS...: the latest event of the type with all the words
    local within="$1" type="$2" out; shift 2
    for _ in $(seq $((within / 3))); do
        out="$(events "$type" 2>/dev/null || true)"
        for w in "$@"; do out="$(grep -F -- "$w" <<<"$out" || true)"; done
        [ -z "$out" ] || { tail -1 <<<"$out"; return 0; }
        sleep 3
    done
    die "no $type with $* within ${within}s; the log has:
$(owner log --last 60 | cut -c1-320)"
}
volume_of() { grep -o '"volume":"session-[0-9a-f-]*"' <<<"$1" | head -1 | cut -d'"' -f4; }
make_volumes() {  # the volumes the dispatcher names, made here; those it leaves, deleted
    local seen="$work/volumes.seen" line vol
    touch "$seen"
    while true; do
        events lifecycle.session.volume 2>/dev/null | grep -F 'elsewhere' | while read -r line; do
            vol="$(volume_of "$line")"
            [ -n "$vol" ] && ! grep -qxF "make $vol" "$seen" || continue
            printf 'apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: %s, labels: {trial: "%s", lifecycle: session}}\nspec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}\n' "$vol" "$name" |
                "${kube[@]}" apply -f - >/dev/null && echo "make $vol" >> "$seen"
        done || true
        events lifecycle.session.volume.deleted 2>/dev/null | grep -F '"left"' | while read -r line; do
            vol="$(volume_of "$line")"
            [ -n "$vol" ] && ! grep -qxF "delete $vol" "$seen" || continue
            "${kube[@]}" delete pvc "$vol" --wait=false >/dev/null 2>&1 && echo "delete $vol" >> "$seen"
        done || true
        sleep 3
    done
}
make_volumes &
maker=$!

# 1. On the Codex tier: made on Codex, said on its record, cancelled at
# once; a queue item on it too, dropped.
for how in "--tier work-codex" "--model work-codex"; do
    # shellcheck disable=SC2086 # two words, on purpose
    t="$(owner task create 'on codex' --done 'cancelled by the check' --agent worker $how --brief 'nothing' | awk '{print $1; exit}')"
    [ -n "$t" ] || die "a task on the Codex tier ($how) was not made"
    said="$(owner task show "$t" --json)"
    owner task cancel "$t" 'the check runs no Codex session' >/dev/null || die "the task on the Codex tier ($how) was not cancelled"
    python3 -c '
import json, sys
t = json.loads(sys.argv[1])
task = t.get("task", t)
assert task.get("harness_name") == "codex", "the task says harness %r" % task.get("harness_name")
' "$said" || die "a task on the Codex tier ($how): $said"
done
owner priority set work --share 1 --default >/dev/null || die "the priority the queue item goes under was not set"
item="$(owner priority add work 'on codex' --tier work-codex)" || die "a queue item on the Codex tier was not added: $item"
grep -qF '(tier work-codex: gpt-6.3-astra)' <<<"$item" || die "the queue item on the Codex tier: $item"
owner priority drop "$(awk '{print $1; exit}' <<<"$item")" 'the check runs none' >/dev/null || die "the queue item was not dropped"
step "a task and a queue item on the Codex tier are made on Codex, and taken back"

# 2. On the first harness's tier: runs as before, and says its harness.
b64() { base64 -w0 2>/dev/null || base64 | tr -d '\n'; }
script="$(printf '%s\n' 'set -e' 'dispatcher task finish "$DISPATCHER_SESSION_NAME" done "TIER-HARNESS-DONE on the first harness"' | b64)"
task="$(owner task create 'on the first harness' --done 'its session finishes it' --agent worker --tier check \
    --brief "stand-in: when \"given a task by the dispatcher\" use Bash {\"command\":\"echo $script | base64 -d | sh\"}" | awk '{print $1; exit}')"
[ -n "$task" ] || die "the task on the check tier was not made"
await 300 lifecycle.task.finished "$task" 'TIER-HARNESS-DONE' >/dev/null
shown="$(owner task show "$task" --json)"
python3 -c '
import json, sys
t = json.loads(sys.argv[1])
task = t.get("task", t)
assert task.get("harness_name") == "claude", "the task says harness %r" % task.get("harness_name")
assert task.get("tier_asked") == "check", "the task says tier %r" % task.get("tier_asked")
ss = t.get("sessions") or []
assert ss, "no session shown"
p = ss[0].get("profile") or {}
assert p.get("harness_name") == "claude", "its session profile says harness %r" % p.get("harness_name")
assert p.get("model") == "claude-haiku-5-5", "its session started on %r" % p.get("model")
' "$shown" || die "the task's record: $shown"
step "a task on the check tier ran as before on claude-haiku-5-5 and finished; it and its session say harness claude"
echo "check-tier-harness: all passed"
