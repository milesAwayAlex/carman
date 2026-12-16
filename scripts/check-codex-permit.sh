#!/usr/bin/env bash
# Decision 9's managed hook on Codex, tried against the pinned release in
# pods as the platform makes them (M8; ADR 0148, decision 9, slice B5). A
# trial whose agent image has the pinned Codex and the image's managed layer
# (/etc/codex) runs three jobs in bypass: two with every tool, one whose
# entry denies a command, a path and fetching, one under no deny rule; and
# one held to what its tools name (slice C4). In each
# pod deploy/codex-trial/codex-permit-try runs turns of `codex exec` against
# the stand-in in that pod. No model is asked and the trial holds no
# sign-in.
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-codex-permit.sh CONTEXT   stands the trial up, tries, and leaves it up
#   ... scripts/check-codex-permit.sh CONTEXT AGENT...             only those jobs (codex-permit, codex-permit-free, codex-restricted)
#   scripts/trial.sh CONTEXT down                                  afterwards
#
# It passes when, under the deny rules, the five conditions of decision 9
# hold as the record says they do: a deny is honoured in bypass; the tools
# the release offers are all in the seam's table, with the shell that is
# typed into and the hosted search switched off; a denied command is
# refused inside a compound line and a substitution; a hook that does not
# answer blocks the call, and the hooks stay on whatever a home or a
# command line says; a nested Codex with another home or other settings,
# and one started by child-harness, is held alike. And when, under no deny
# rule, the same line runs. And when the restricted job is told its
# limits, runs what its tools name and is refused the rest, a Codex child
# of its pod held alike (codex-permit-try's --restricted part).
set -euo pipefail

. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_only codex

cd "$(dirname "$0")/.."
die() { echo "check-codex-permit: $*" >&2; exit 1; }

context="${1:-}"
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-codex-permit.sh CONTEXT"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an agent image for Codex to be laid over"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")

# The trial takes no sign-in (no TRIAL_CODEX_SIGNIN): the stand-in answers.
TRIAL_HARNESS=codex TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_VALUES=deploy/codex-trial/permit-values.yaml \
    scripts/trial.sh "$context" up | tail -1

# Each job's pod, as the platform makes it, run once.
run_pod() {  # AGENT: its codex-permit lines; dies unless the last says ok
    local pod="${pre}$1-try" phase out
    "${kube[@]}" delete "pod/$pod" --ignore-not-found --wait=true --timeout=120s >/dev/null
    "${kube[@]}" get "cronjob/${pre}agent-$1" -o json | python3 -I -c '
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
    grep '^codex-permit: ' <<<"$out" || true
    case "$phase" in Succeeded | Failed) ;; *) die "$1: the pod did not end ($phase)" ;; esac
    [ "$(grep '^codex-permit: ' <<<"$out" | tail -1)" = "codex-permit: ok" ] ||
        die "$1: not as the platform should make it (the pod's last lines: $(tail -5 <<<"$out" | tr '\n' ' '))"
}
shift
[ $# -gt 0 ] || set -- codex-permit codex-permit-free codex-restricted
for agent in "$@"; do run_pod "$agent"; done
echo "ok: decision 9's managed hook holds a Codex in bypass to its entry's deny rules, and a restricted entry to what its tools name, in the trial $name, as written down. Take the trial down with: scripts/trial.sh $context down"
