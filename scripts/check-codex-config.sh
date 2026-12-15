#!/usr/bin/env bash
# A start on Codex configured as the platform configures it, from an agent's
# pod (M8; ADR 0148, decision 5, slice B1). A trial whose agent image has the
# pinned Codex and the image's managed configuration (/etc/codex) runs one
# job, a job with every tool, whose pod lays out a skill, an MCP server and
# instruction files as an entry gives them, lays out Codex's home as a
# pod's start does, and has child-harness start Codex on a Codex tier for
# one turn against the stand-in in that pod (deploy/codex-trial/
# codex-config-try). No model is asked and the trial holds no sign-in.
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-codex-config.sh CONTEXT   stands the trial up, tries, and leaves it up
#   scripts/trial.sh CONTEXT down                                  afterwards
#
# It passes when the managed hooks ran with no trust asked and Codex took
# what they added, the skill was listed to the model and its script ran,
# the MCP server's tool was among the turn's tools, the home's instructions
# and a repository's CLAUDE.md were in what the model was sent, the sign-in
# stayed the placeholder, and child-harness refused Codex from a pod in
# auto, under a deny rule and restricted.
set -euo pipefail

cd "$(dirname "$0")/.."
die() { echo "check-codex-config: $*" >&2; exit 1; }

context="${1:-}"
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-codex-config.sh CONTEXT"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an agent image for Codex to be laid over"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")

# The trial names a secret that is not there: it is given no sign-in, and
# takes none that another trial holds.
TRIAL_CODEX=1 TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_CODEX_AUTH="${pre}no-sign-in" TRIAL_VALUES=deploy/codex-trial/config-values.yaml \
    scripts/trial.sh "$context" up | tail -1

# The job's pod, as the platform makes it, run once.
pod="${pre}codex-config-try"
"${kube[@]}" delete "pod/$pod" --ignore-not-found --wait=true --timeout=120s >/dev/null
"${kube[@]}" get "cronjob/${pre}agent-codex-config" -o json | python3 -I -c '
import json, sys
job, name = json.load(sys.stdin), sys.argv[1]
t = job["spec"]["jobTemplate"]["spec"]["template"]
meta = t.get("metadata", {})
meta["name"] = name
spec = t["spec"]
spec["restartPolicy"] = "Never"
print(json.dumps({"apiVersion": "v1", "kind": "Pod", "metadata": meta, "spec": spec}))
' "$pod" | "${kube[@]}" apply -f - >/dev/null
phase=""
for _ in $(seq 200); do
    phase="$("${kube[@]}" get "pod/$pod" -o 'jsonpath={.status.phase}')"
    case "$phase" in Succeeded | Failed) break ;; esac
    sleep 3
done
out="$("${kube[@]}" logs "pod/$pod" --tail=-1 2>&1 || true)"
grep '^codex-config: ' <<<"$out" || true
case "$phase" in Succeeded | Failed) ;; *) die "the pod did not end ($phase)" ;; esac
[ "$(grep '^codex-config: ' <<<"$out" | tail -1)" = "codex-config: ok" ] ||
    die "the start on Codex is not as the platform configures it (the pod's last lines: $(tail -5 <<<"$out" | tr '\n' ' '))"
echo "ok: a start on Codex from an agent's pod in the trial $name is configured as decision 5 says. Take the trial down with: scripts/trial.sh $context down"
