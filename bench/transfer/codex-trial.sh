#!/usr/bin/env bash
# The transfer benchmark's run on Codex (ADR 0148, slice E1), made from an
# agent's pod of a trial: scripts/bench-transfer.sh run --harness codex
# --context CONTEXT calls this, with TRIAL_AGENT_BASE and TRIAL_MODEL set.
#
#   bench/transfer/codex-trial.sh CONTEXT KEEP RUN-ARGS...
#
# A trial on Codex (TRIAL_HARNESS=codex, TRIAL_PROXY) whose meter sends the
# plan's host to the installation's meter for trials (TRIAL_MODEL), which
# puts the plan's sign-in on: no pod of the trial holds one. Its one agent,
# `bench` (trial-values.yaml), is a job with every tool, so in bypass, the
# one mode Codex runs in here. A pod of that agent is made, the benchmark
# copied into it and started there detached (run.py run --harness codex),
# its log followed; at its end its run directory is copied back under
# CARMAN_BENCH_ROOT/transfer, beside the meter's records of the pod's use
# (meter.json: the trial's own meter's model.usage, provider codex). The
# trial is taken down at the end unless KEEP is 1 (--keep).
set -euo pipefail
cd "$(dirname "$0")/../.."
die() { echo "bench-transfer: $*" >&2; exit 1; }
context="${1:?}" keep="${2:-}"
shift 2

export TRIAL_NAME="${TRIAL_NAME:-bench-transfer}"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
root="${CARMAN_BENCH_ROOT:-$HOME/carman-bench}/transfer"
mkdir -p "$root"
pod=""

finish() {
    local code=$?
    [ -z "$pod" ] || "${kube[@]}" delete pod "$pod" --ignore-not-found --wait=false >/dev/null 2>&1 || true
    if [ "$keep" = 1 ]; then
        echo "bench-transfer: the trial $name is left up (scripts/trial.sh $context down)" >&2
    else
        scripts/trial.sh "$context" down >/dev/null 2>&1 || echo "bench-transfer: the trial $name was not taken down: scripts/trial.sh $context down" >&2
    fi
    exit "$code"
}
trap finish EXIT

TRIAL_HARNESS=codex TRIAL_PROXY=1 TRIAL_VALUES=bench/transfer/trial-values.yaml scripts/trial.sh "$context" up | tail -1
"${kube[@]}" rollout status "deployment/${pre}egress" --timeout=240s >/dev/null

# A pod of the agent, as a run of it would be (its labels name the trial
# and the agent, which is how the meter knows it), owned by its CronJob so
# that the trial taken down takes it too.
pod="${pre}bench-$(date -u +%H%M%S)"
"${kube[@]}" get "cronjob/${pre}agent-bench" -o json | python3 -I -c '
import json, sys
cron = json.load(sys.stdin)
template = cron["spec"]["jobTemplate"]
spec = template["spec"]["template"]["spec"]
spec["restartPolicy"] = "Never"
labels = dict(cron["metadata"].get("labels", {}), **template["spec"]["template"].get("metadata", {}).get("labels", {}))
owner = {"apiVersion": "batch/v1", "kind": "CronJob", "name": cron["metadata"]["name"], "uid": cron["metadata"]["uid"]}
print(json.dumps({"apiVersion": "v1", "kind": "Pod",
    "metadata": {"name": sys.argv[1], "labels": labels, "annotations": template["spec"]["template"].get("metadata", {}).get("annotations", {}), "ownerReferences": [owner]},
    "spec": spec}))
' "$pod" | "${kube[@]}" create -f - >/dev/null
"${kube[@]}" wait --for=condition=Ready "pod/$pod" --timeout=300s >/dev/null || die "the pod $pod did not start: $("${kube[@]}" describe pod "$pod" | tail -5)"

# The benchmark, and how it is started there: the arguments written as
# words for bash, the cmem of the trial's image (this checkout's).
stage="$(mktemp -d)"
mkdir -p "$stage/bench/transfer" "$stage/bench/retrieval"
cp bench/transfer/run.py bench/transfer/cmem_arm.py bench/transfer/codex_arm.py bench/transfer/cases.json bench/transfer/crowd.json "$stage/bench/transfer/"
cp bench/retrieval/set.json "$stage/bench/retrieval/"
{
    # The environment an agent's run has: trust in the proxy's authority
    # above all (its interception of the plan's host).
    echo '. /usr/local/lib/agent-env || exit 1'
    echo 'cd "$HOME/bench" || exit 1'
    printf 'CARMAN_BENCH_ROOT="$HOME/bench/out" CARMAN_CMEM_BIN="$(command -v cmem)" python3 bench/transfer/run.py run --harness codex'
    printf ' %q' "$@"
    echo ' > run.log 2>&1'
    echo 'echo $? > exit'
} > "$stage/go.sh"
tar -C "$stage" -cf - . | "${kube[@]}" exec -i "$pod" -- sh -c 'rm -rf "$HOME/bench" && mkdir -p "$HOME/bench" && tar -C "$HOME/bench" -xf -'
rm -rf "$stage"
"${kube[@]}" exec "$pod" -- sh -c 'cd "$HOME/bench" && setsid nohup bash go.sh >/dev/null 2>&1 </dev/null &'
echo "bench-transfer: started in $pod of the trial $name" >&2

# Its log, as it grows, until it ends. A pod that is gone ends the wait.
shown=0 code=""
while :; do
    sleep 15
    phase="$("${kube[@]}" get pod "$pod" -o 'jsonpath={.status.phase}' 2>/dev/null)" || phase=""
    [ "$phase" = Running ] || die "the pod $pod is ${phase:-gone}; its run is lost"
    lines="$("${kube[@]}" exec "$pod" -- sh -c "tail -n +$((shown + 1)) \"\$HOME/bench/run.log\" 2>/dev/null" 2>/dev/null)" || continue
    if [ -n "$lines" ]; then
        printf '%s\n' "$lines"
        shown=$((shown + $(printf '%s\n' "$lines" | wc -l)))
    fi
    code="$("${kube[@]}" exec "$pod" -- sh -c 'cat "$HOME/bench/exit" 2>/dev/null || true' 2>/dev/null)" || code=""
    [ -z "$code" ] || break
done
# What the log said after the last look.
"${kube[@]}" exec "$pod" -- sh -c "tail -n +$((shown + 1)) \"\$HOME/bench/run.log\" 2>/dev/null" || true

run="$("${kube[@]}" exec "$pod" -- sh -c 'sed -n "s|^run directory: .*/||p" "$HOME/bench/run.log" | head -1')" || run=""
[ -n "$run" ] || die "the run said no run directory (exit $code); its log is above"
"${kube[@]}" exec "$pod" -- sh -c "tar -C \"\$HOME/bench/out/transfer\" -cf - '$run'" | tar -C "$root" -xf - || die "the run's directory did not come back"
"${kube[@]}" exec "$pod" -- sh -c 'cat "$HOME/bench/run.log"' > "$root/$run/run.log" || true

# The meter's records of the pod: closed a while after its last request
# (egress.model.idle, two minutes), then sent on.
echo "bench-transfer: waiting for the meter's records of $pod" >&2
sleep 150
scripts/trial.sh "$context" deploy dispatch log --type model.usage --limit 1000 2>/dev/null | python3 -I -c '
import json, sys
pod, out = sys.argv[1], sys.argv[2]
records, tokens, requests, models = 0, {}, 0, {}
for line in sys.stdin:
    if "{" not in line:
        continue
    try:
        data = json.loads(line[line.index("{"):])
    except ValueError:
        continue
    if data.get("pod") != pod:
        continue
    records += 1
    requests += data.get("requests") or 0
    if data.get("model"):
        models[data["model"]] = models.get(data["model"], 0) + (data.get("requests") or 0)
    for k, v in (data.get("tokens") or {}).items():
        tokens[k] = tokens.get(k, 0) + v
json.dump({"pod": pod, "records": records, "requests": requests, "models": models, "tokens": tokens}, open(out, "w"), indent=2)
cached, output = tokens.get("cache_read_input_tokens", 0), tokens.get("output_tokens", 0)
inp = tokens.get("input_tokens", 0) + cached
print(f"the meter: {records} record(s), {requests} request(s) by model {models}; input {inp / 1000:.0f}k tokens "
      f"({cached / 1000:.0f}k cached), output {output / 1000:.1f}k")
' "$pod" "$root/$run/meter.json" || echo "bench-transfer: the trial's log of the meter could not be read" >&2

echo "run directory: $root/$run"
[ "$code" = 0 ] || die "the run ended $code"
