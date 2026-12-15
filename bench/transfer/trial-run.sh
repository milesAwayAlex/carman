#!/usr/bin/env bash
# The transfer benchmark's run made from an agent's pod of a trial, on
# either harness (ADR 0148, slice E1; the first harness's since the parity
# runs): scripts/bench-transfer.sh run --context CONTEXT calls this, with
# HARNESS, TRIAL_AGENT_BASE and TRIAL_MODEL set.
#
#   bench/transfer/trial-run.sh CONTEXT KEEP run|consolidate ARGS...
#
# A trial on the run's harness (TRIAL_HARNESS, TRIAL_PROXY) whose meter
# sends the model's host (on Codex, the plan's) to the installation's meter
# for trials (TRIAL_MODEL), which puts the credential on: no pod of the
# trial holds one, only a placeholder. Its one agent, `bench`
# (trial-values.yaml), is a job with every tool, so in bypass, the one mode
# Codex runs in here and the mode the first harness's benchmark has always
# run in. A pod of that agent is made, the benchmark copied into it and
# started there detached (run.py run --harness HARNESS, or consolidate:
# slice C7), its log followed;
# at its end its run directory is copied back under
# CARMAN_BENCH_ROOT/transfer, beside the meter's records of the pod's use
# (meter.json: the trial's own meter's model.usage). The trial is taken
# down at the end unless KEEP is 1 (--keep).
set -euo pipefail
cd "$(dirname "$0")/../.."
die() { echo "bench-transfer: $*" >&2; exit 1; }
context="${1:?}" keep="${2:-}" command="${3:-}"
shift 3 || die "say: trial-run.sh CONTEXT KEEP run|consolidate ARGS..."
case "$command" in run | consolidate) ;; *) die "$command: run.py's run or consolidate is made in a trial" ;; esac
harness="${HARNESS:-claude}"
case "$harness" in claude | codex) ;; *) die "HARNESS=$harness: say claude or codex" ;; esac

# A trial of the run's own: two runs at once never share one, nor take down
# each other's (scripts/check-parity.sh names its own).
export TRIAL_NAME="${TRIAL_NAME:-bench-$(date -u +%H%M%S)}"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
root="${CARMAN_BENCH_ROOT:-$HOME/carman-bench}/transfer"
mkdir -p "$root"
pod=""
work="$(mktemp -d)"

finish() {
    local code=$?
    rm -rf "$work"
    [ -z "$pod" ] || "${kube[@]}" delete pod "$pod" --ignore-not-found --wait=false >/dev/null 2>&1 || true
    if [ "$keep" = 1 ]; then
        echo "bench-transfer: the trial $name is left up (scripts/trial.sh $context down)" >&2
    else
        scripts/trial.sh "$context" down >/dev/null 2>&1 || echo "bench-transfer: the trial $name was not taken down: scripts/trial.sh $context down" >&2
    fi
    exit "$code"
}
trap finish EXIT

# What it will spend, said first (ADR 0148, row E1).
sessions="$(python3 bench/transfer/run.py "$command" --harness "$harness" --count "$@")" || die "the run's arguments are not right: $sessions"
if [ "$harness" = codex ] && [ "$command" = consolidate ]; then
    # Its one session reads every entry and runs a command for each change,
    # each request carrying the conversation so far.
    echo "bench-transfer: $sessions on the plan; a consolidating session is some 40 to 80 requests, of up to 60k input tokens each, most of them cached" >&2
elif [ "$harness" = codex ]; then
    echo "bench-transfer: $sessions on the plan; the pilot's (2026-12-15, gpt-6-luna) were some 55k input tokens each, 95% of them cached, and 0.6k output" >&2
else
    echo "bench-transfer: $sessions on the subscription, through the installation's meter for trials (its models and its requests a day); a session is some ten requests" >&2
fi

TRIAL_HARNESS="$harness" TRIAL_PROXY=1 TRIAL_VALUES=bench/transfer/trial-values.yaml scripts/trial.sh "$context" up | tail -1
"${kube[@]}" rollout status "deployment/${pre}egress" --timeout=240s >/dev/null

# A pod of the agent, as a run of it would be (its labels name the trial
# and the agent, which is how the meter knows it), owned by its CronJob so
# that the trial taken down takes it too.
# Nothing of the trial's memory, dispatcher or cluster is in the pod: not
# in its environment (which /proc/1/environ shows a session), not as a
# token on disk; the run starts a memory of its own for the arms that have
# one.
pod="${pre}bench-$(date -u +%H%M%S)"
cron="$("${kube[@]}" get "cronjob/${pre}agent-bench" -o json)" || die "the trial has no agent bench (bench/transfer/trial-values.yaml)"
python3 -I -c '
import json, sys
cron = json.load(sys.stdin)
template = cron["spec"]["jobTemplate"]
spec = template["spec"]["template"]["spec"]
spec["restartPolicy"] = "Never"
spec["activeDeadlineSeconds"] = 43200
spec["automountServiceAccountToken"] = False
spec["enableServiceLinks"] = False
for c in spec.get("containers", []) + spec.get("initContainers", []):
    # AGENT_NAME stays: it is how the meter of the trial knows the pod is the
    # agent (internal/dispatch/kube, podObject.agent), and it is no secret.
    c["env"] = [e for e in c.get("env", []) if e["name"] == "AGENT_NAME" or not e["name"].startswith(("CMEM_", "DISPATCHER_", "AGENT_", "KUBE"))]
    c.pop("envFrom", None)
    c["volumeMounts"] = [m for m in c.get("volumeMounts", []) if not m["mountPath"].startswith(("/var/run/secrets/dispatcher", "/var/run/secrets/agent"))]
used = {m["name"] for c in spec.get("containers", []) + spec.get("initContainers", []) for m in c.get("volumeMounts", [])}
spec["volumes"] = [v for v in spec.get("volumes", []) if v["name"] in used]
labels = dict(cron["metadata"].get("labels", {}), **template["spec"]["template"].get("metadata", {}).get("labels", {}))
owner = {"apiVersion": "batch/v1", "kind": "CronJob", "name": cron["metadata"]["name"], "uid": cron["metadata"]["uid"]}
print(json.dumps({"apiVersion": "v1", "kind": "Pod",
    "metadata": {"name": sys.argv[1], "labels": labels, "annotations": template["spec"]["template"].get("metadata", {}).get("annotations", {}), "ownerReferences": [owner]},
    "spec": spec}))
' "$pod" <<<"$cron" > "$work/pod.json"
# The namespace's quota is shared with other trials: while it has no room for
# the pod, it is asked again, for half an hour at most.
for _ in $(seq 60); do
    if out="$("${kube[@]}" create -f "$work/pod.json" 2>&1)"; then break; fi
    case "$out" in *"exceeded quota"*) sleep 30 ;; *) die "the pod $pod was not made: $out" ;; esac
done
"${kube[@]}" get pod "$pod" >/dev/null 2>&1 || die "the namespace's quota had no room for the pod $pod in half an hour: $out"
"${kube[@]}" wait --for=condition=Ready "pod/$pod" --timeout=300s >/dev/null || die "the pod $pod did not start: $("${kube[@]}" describe pod "$pod" | tail -5)"

# The benchmark, and how it is started there: the arguments written as
# words for bash, the cmem on the pod's path (the trial lays this
# checkout's binaries over its image).
stage="$(mktemp -d)"
mkdir -p "$stage/bench/transfer" "$stage/bench/retrieval"
mkdir -p "$stage/adapters/claude-code"
cp bench/transfer/run.py bench/transfer/cmem_arm.py bench/transfer/codex_arm.py bench/transfer/cases.json bench/transfer/crowd.json \
    bench/transfer/mess.json "$stage/bench/transfer/"
# The routine `consolidate` runs, where run.py looks for it.
mkdir -p "$stage/routines"
cp routines/consolidate.md "$stage/routines/"
cp bench/retrieval/set.json "$stage/bench/retrieval/"
# The cmem hook as a user of the first harness installs it (cmem_arm.py).
cp adapters/claude-code/settings.example.json "$stage/adapters/claude-code/"
{
    # The environment an agent's run has: trust in the proxy's authority
    # above all (its interception of the plan's host).
    echo '. /usr/local/lib/agent-env || exit 1'
    echo 'cd "$HOME/bench" || exit 1'
    echo 'export CARMAN_BENCH_TRIAL_POD=1'
    printf 'CARMAN_BENCH_ROOT="$HOME/bench/out" CARMAN_CMEM_BIN="$(command -v cmem)" python3 bench/transfer/run.py %q --harness %q' "$command" "$harness"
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

# The run's directory, without the workspaces the sessions wrote in (what
# they made is in the transcripts and the rows): taken as data from a pod
# where sessions ran in bypass, so its name is checked and the archive is
# refused if it holds a link or a path out of it.
run="$("${kube[@]}" exec "$pod" -- sh -c 'sed -n "s|^run directory: .*/||p" "$HOME/bench/run.log" | head -1')" || run=""
[[ "$run" =~ ^[0-9]{8}T[0-9]{6}(-consolidate)?$ ]] || die "the run said no run directory it may have (exit $code): ${run:0:80}; its log is above"
[ ! -e "$root/$run" ] || die "$root/$run is there already"
take="$(mktemp -d)"
"${kube[@]}" exec "$pod" -- sh -c "tar -C \"\$HOME/bench/out/transfer\" --exclude=workspace -cf - $run" > "$take/run.tar" || die "the run's directory did not come back"
bad="$(tar -tvf "$take/run.tar" | awk '$1 !~ /^[-d]/ || $NF ~ /(^\/|\.\.)/' | head -3)"
[ -z "$bad" ] || die "the run's archive holds what is not a plain file or directory under it: $bad"
tar -C "$take" --no-same-owner --no-same-permissions -xf "$take/run.tar" && mv "$take/$run" "$root/$run" || die "the run's directory did not come back"
rm -rf "$take"
"${kube[@]}" exec "$pod" -- sh -c 'cat "$HOME/bench/run.log"' > "$root/$run/run.log" || true

# The meter's records of the pod: closed a while after its last request
# (egress.model.idle, two minutes), then sent on.
echo "bench-transfer: waiting for the meter's records of $pod" >&2
sleep 150
scripts/trial.sh "$context" deploy dispatch log --type model.usage --last 1000 2>/dev/null | python3 -I -c '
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
if not records:
    print("the meter: no record of the pod yet (its tally may not have closed); meter.json says nothing of its use", file=sys.stderr)
print(f"the meter: {records} record(s), {requests} request(s) by model {models}; input {inp / 1000:.0f}k tokens "
      f"({cached / 1000:.0f}k cached), output {output / 1000:.1f}k")
' "$pod" "$root/$run/meter.json" || echo "bench-transfer: the trial's log of the meter could not be read" >&2

echo "run directory: $root/$run"
[ "$code" = 0 ] || die "the run ended $code"
