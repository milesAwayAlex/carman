#!/usr/bin/env bash
# The stand-in for the model's API (dispatcher stand-in, ADR 0068) set
# beside the API itself: the harness is run once against each on one small
# prompt, and the answers' shapes compared: a stream's events, each one's
# fields in the order sent, the headers that carry the plan's standing.
# The stand-in is what a trial's proxy and meter are tried against; it is
# written from what the meter reads and falls behind as the API changes.
#
#   TRIAL_MODEL=http://egress.NAMESPACE.svc:3131 TRIAL_AGENT_BASE=IMAGE scripts/check-stand-in.sh CONTEXT
#   scripts/trial.sh CONTEXT down              afterwards
#
# TRIAL_MODEL is the installation's listener for trials (ADR 0065), and
# TRIAL_AGENT_BASE an image with the harness. The harness asks, because the
# API takes a plan's credential from it alone; its one run makes a request
# or two of the cheapest model, counted there as trial/NAME/compare: the
# first of the harness's provider the installation lets trials use
# (`scripts/trial.sh CONTEXT allowance HARNESS`), or COMPARE_MODEL. To run when the API or the
# harness has changed, and before trusting a check that passed on the
# stand-in alone.
#
# HARNESS=codex (ADR 0148, slice A4): the same for the second harness and
# the stand-in's second API, in two parts, each printed with its state:
#
#   turn      a real Codex completes a scripted turn against the stand-in:
#             the command the script asks for runs, its output comes back
#             in the answer, and Codex's count of the turn's use is the
#             stand-in's (no model; TRIAL_MODEL not needed)
#   compare   Codex asks the plan's backend through the installation's meter
#             for trials (TRIAL_MODEL; it knows the second provider where the
#             installation has egress.codex on, ADR 0148, slice A5) and the
#             stand-in, and their shapes are set side by side, as for the
#             first harness (dispatcher stand-in compare --harness codex),
#             on TRIAL_CODEX_MODEL (gpt-6-luna unless said: a model the
#             meter for trials lets trials use; the turn, which reaches no
#             meter, is on the stand-in's own); without TRIAL_MODEL it is
#             not run, and says why (n/a)
#
# It ends 0 when every part passes, 1 when one fails, and 3 (not yet) when
# none fails and one is not built.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_side claude codex

cd "$(dirname "$0")/.."
die() { echo "check-stand-in: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: TRIAL_MODEL=URL scripts/check-stand-in.sh CONTEXT"
harness="${HARNESS:-claude}"
case "$harness" in claude|codex) ;; *) die "HARNESS is claude or codex, not $harness" ;; esac
api="${TRIAL_MODEL:-}"
if [ "$harness" = claude ]; then
    [ -n "$api" ] && [ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_MODEL, the installation's listener for trials, and TRIAL_AGENT_BASE, an image with the harness"
else
    [ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an image the trial lays Codex over"
fi
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
# The model the comparison asks: the installation's to say, not this
# check's (ADR new-parity-check-models).
model=""
if [ -n "$api" ]; then
    model="${COMPARE_MODEL:-}"
    [ -n "$model" ] || { model="$(scripts/trial.sh "$context" allowance "$harness")" && model="${model%%$'\n'*}"; } ||
        die "the installation's meter for trials did not say which model of $harness's a trial may use (above)"
fi
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")

# A trial with a proxy of its own has the stand-in; its meter is not asked
# here. One agent, so that the trial makes the image with the harness.
values="$(mktemp)"
printf 'agents:\n  - name: compare\n    takesMessages: true\n    tools: all\n    models: [claude-haiku-5-5]\n' > "$values"
# The second harness is laid into the trial's agent image by TRIAL_HARNESS
# (ADR 0148). The stand-in needs no sign-in, and a trial on Codex takes none
# unless told to (TRIAL_CODEX_SIGNIN).
codex=()
[ "$harness" = claude ] || codex=(TRIAL_HARNESS=codex)
env ${codex[@]+"${codex[@]}"} TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
rm -f "$values"
"${kube[@]}" rollout status "deployment/${pre}model" --timeout=180s >/dev/null
template="$("${kube[@]}" get cronjob "${pre}agent-compare" -o json)" pod="$(mktemp)"
# A pod the installation's meter knows as an agent of this trial, with the
# credential the trial made up for its stand-in, and what the chart lays
# for Codex in the entry's own pods (/etc/codex: its rules for the managed
# hook, which refuses every tool where they are not there, and its
# requirements where it has its own; ADR 0148, slice B5): the volumes
# named codex-* of the entry's template, mounted as it mounts them.
python3 -I -c '
import json, sys
t = json.load(sys.stdin)["spec"]["jobTemplate"]["spec"]["template"]["spec"]
pre, name, place, harness, context = sys.argv[1:6]
main = t["containers"][0]
mounts = [m for m in main.get("volumeMounts", []) if m["name"].startswith("codex-")]
volumes = [v for v in t.get("volumes", []) if v["name"].startswith("codex-")]
if harness == "codex" and not any(m["mountPath"] == "/etc/codex/permit.json" for m in mounts):
    sys.exit("check-stand-in: the entry compare has no /etc/codex/permit.json in its template, so Codex would run no tool; the trial %s is left up: scripts/trial.sh %s down" % (name, context))
print(json.dumps({
    "apiVersion": "v1", "kind": "Pod",
    "metadata": {"name": pre + "compare", "labels": {"made-by/place": place, "trial": name, "app": pre + "compare", "agent": "compare", "reaches-the-model": "true"}},
    "spec": {
        "restartPolicy": "Never",
        "containers": [{
            "name": "main", "image": main["image"], "command": ["sleep", "600"],
            "resources": {"requests": {"cpu": "50m", "memory": "128Mi"}, "limits": {"memory": "768Mi"}},
            "env": [{"name": "STAND_IN_TOKEN", "valueFrom": {"secretKeyRef": {"name": pre + "model-credential", "key": "token"}}}],
            "volumeMounts": mounts,
        }],
        "volumes": volumes,
    },
}))
' "$pre" "$name" "${DISPATCHER_PLACE:-host}" "$harness" "$context" <<<"$template" >"$pod"
"${kube[@]}" apply -f "$pod" >/dev/null
rm -f "$pod"
"${kube[@]}" wait --for=condition=ready "pod/${pre}compare" --timeout=120s >/dev/null
if [ "$harness" = codex ]; then
    # The parts, each with its state; the pod goes whatever they come to.
    turn=pass
    "${kube[@]}" exec "${pre}compare" -- dispatcher ready -- dispatcher stand-in try --harness codex --stand-in "http://${pre}model:8080" || turn=fail
    compare=n/a status=0
    if [ -n "$api" ]; then
        # The plan's backend as the installation's meter for trials passes
        # it (counted there as trial/NAME/compare), and the stand-in.
        "${kube[@]}" exec "${pre}compare" -- dispatcher stand-in compare --harness codex --model "$model" --api "$api" --stand-in "http://${pre}model:8080" || status=$?
        compare=pass
        [ "$status" -eq 0 ] || compare=fail
    fi
    "${kube[@]}" delete pod "${pre}compare" --wait=false >/dev/null
    harness_part turn "$turn"
    if [ "$compare" = n/a ]; then
        harness_part compare n/a "skipped: no TRIAL_MODEL, the installation's meter for trials, to ask the plan's backend through"
    else
        harness_part compare "$compare"
    fi
    [ "$turn" = pass ] || die "a real Codex did not complete a scripted turn against the stand-in (above); the trial $name is left up: scripts/trial.sh $context down"
    [ "$status" -ne 4 ] || die "the stand-in says something the plan's backend does not (above); change cmd/dispatcher/standin_responses.go to the backend's shape"
    [ "$status" -eq 0 ] || die "the plan's backend and the stand-in could not be compared (above)"
    echo "a real Codex completed a scripted turn against the stand-in, in the trial $name$([ "$compare" = n/a ] || echo ", and the stand-in's answers are the plan's backend's in shape"). Take it down with: scripts/trial.sh $context down"
    harness_end
    exit 0
fi
status=0
"${kube[@]}" exec "${pre}compare" -- dispatcher ready -- dispatcher stand-in compare --model "$model" --api "$api" --stand-in "http://${pre}model:8080" || status=$?
"${kube[@]}" delete pod "${pre}compare" --wait=false >/dev/null
[ "$status" -ne 4 ] || die "the stand-in says something the API does not (above); change cmd/dispatcher/standin.go to the API's shape"
[ "$status" -eq 0 ] || die "the two could not be compared (above)"
echo "the stand-in's answers are the API's in shape, in the trial $name; lines marked behind are what the API has more. Take it down with: scripts/trial.sh $context down"
