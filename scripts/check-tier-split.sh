#!/usr/bin/env bash
# R7, M8. One trial, both harnesses against the stand-in. Each task's
# session must run and finish on the side the dispatcher chose.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_only codex
cd "$(dirname "$0")/.."
context="${1:-}" keep="${2:-}"
die() { echo "check-tier-split: $*" >&2; exit 1; }
step() { echo "ok $(date -u +%H:%M:%S): $*"; }
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-tier-split.sh CONTEXT [--keep]"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an agent image with the harness"
for c in go python3 openssl base64; do command -v "$c" >/dev/null || die "$c is not here"; done
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
work=".local/trial/$name/tier-split"
mkdir -p "$work"

unset TRIAL_CODEX_SIGNIN TRIAL_MODEL TRIAL_FORWARD TRIAL_FORWARD_MODELS
cat > "$work/values.yaml" <<'EOF'
usage:
  enabled: true
  schedule: "0 0 1 1 *"
  model: claude-haiku-5-5
  skipModels: [claude-sonnet-5-5, claude-opus-5-5, claude-fable-5-2]
egress:
  model:
    idle: 5s
    longest: 20s
agents:
  - name: worker
    lifecycle: sessions
    tools: all
    models: [work]
sessions:
  grace: 20s
  volume: {size: 1Gi, madeElsewhere: true}
  resources:
    requests: {memory: 256Mi, cpu: 50m}
    limits: {memory: 768Mi}
  maxRunning: 4
tiers:
  work: {model: claude-haiku-5-5, effort: low, split: {tier: work-codex, share: 0.5}}
  work-codex: {model: gpt-5.6-luna, effort: low, harness: codex}
  hard: {model: claude-fable-5-2, effort: high, split: {tier: hard-codex, share: 0.5}}
  hard-codex: {model: gpt-5.6-luna, effort: high, harness: codex}
EOF
TRIAL_PROXY=1 TRIAL_VALUES="$work/values.yaml" scripts/trial.sh "$context" up | tail -1
. scripts/tier-trial.sh

# The usage reading's pod, which alone is answered the plan's standing.
"${kube[@]}" apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: ${pre}reader
  labels: {made-by/place: "${DISPATCHER_PLACE:-host}", trial: "$name", app: "${pre}reader", agent: "usage"}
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
"${kube[@]}" wait --for=condition=ready "pod/${pre}reader" --timeout=120s >/dev/null
sleep 2
standing '{"provider":"codex","status":"allowed","windows":{"5h":{"utilization":0.1,"reset_in":9000},"7d":{"utilization":0.1,"reset_in":300000}}}'
standing '{"status":"allowed","windows":{"7d":{"utilization":0.1,"reset_in":86400,"status":"allowed"}}}'
"${kube[@]}" exec "${pre}reader" -- dispatcher reading --codex
await 120 usage.observed '"provider":"codex"' >/dev/null
brief="$(cat <<'EOF' | use "given a task by the dispatcher"
dispatcher task finish "$DISPATCHER_SESSION_NAME" done SPLIT-DONE
EOF
)"
batch() {
    local stage="$1" ids=() made id i args=() cases=(1 2 3 4)
    if [ "$stage" = hard ]; then cases=(first fixed second); fi
    for i in "${cases[@]}"; do
        case "$i" in
            first|second) args=(--model claude-fable-5-2) ;;
            fixed) args=(--tier hard --fixed-tier) ;;
            *) args=(--tier work) ;;
        esac
        made="$(owner task create "split $stage $i" --agent worker "${args[@]}" --done 'the session finished it' --brief "$brief")"
        ids+=("$(task_of "$made")")
    done
    for id in "${ids[@]}"; do
        await 420 lifecycle.task.finished "$id" SPLIT-DONE >/dev/null
        owner task show "$id" --json > "$work/$id.json"
    done
    python3 - "$stage" "$work" "${ids[@]}" <<'PYTEST'
import json, sys
stage, work, *ids = sys.argv[1:]
sides = []
tier = "hard" if stage == "hard" else "work"
for i, task in enumerate(ids):
    with open(f"{work}/{task}.json") as f:
        t = json.load(f)
    s, = t["sessions"]
    p = s["profile"]
    assert t["state"] == "done" and t["tier_asked"] == p["tier_asked"] == tier, t
    sides.append(p["harness_name"])
    if stage == "hard" and i == 1:
        assert not t.get("split") and not p.get("split") and t["model"] == "claude-fable-5-2", t
        continue
    reason = t["split"]
    assert reason["share"] == .5 and reason.get("hard", False) == (stage == "hard"), t
    assert p["tier_answered"] == t["tier_answered"] == reason["answered"], t
    assert p["harness_name"] == {tier:"claude", tier+"-codex":"codex"}[t["tier_answered"]], t
    if stage == "refused":
        assert "held" in reason["why"], reason
    else:
        assert reason["why"] == "share", reason
assert sides == {"room": ["claude", "codex"] * 2, "hard": ["claude", "claude", "codex"],
                 "refused": ["claude"] * 4}[stage], sides
print(stage, sides)
PYTEST
}
batch room
batch hard
standing '{"provider":"codex","status":"rejected","windows":{"5h":{"utilization":1,"reset_in":3600,"status":"rejected"}}}'
said="$("${kube[@]}" exec "${pre}reader" -- dispatcher reading --codex 2>&1 || true)"
grep -qF 'LIMIT REACHED' <<<"$said" || die "expected a refusal: $said"
await 120 usage.observed '"provider":"codex"' '"refused"' >/dev/null
batch refused
report="$(owner tiers split-report --since 1h)"
echo "$report"
awk '$4!=$5 {next}
     $1=="work" && $2=="work" && $3=="drawn" && $4==2 {a=1}
     $1=="work" && $2=="work-codex" && $3=="drawn" && $4==2 {b=1}
     $1=="work" && $2=="work" && $3=="forced" && $4==4 {c=1}
     $1=="hard" && $2=="hard" && $3=="drawn" && $4==1 {d=1}
     $1=="hard" && $2=="hard-codex" && $3=="drawn" && $4==1 {e=1}
     END {exit !(a && b && c && d && e)}' <<<"$report" || die "split-report disagrees with the sessions"
step "the split and the hold in trial $name"
