#!/usr/bin/env bash
# `cmem hook codex` in a real Codex turn (ADR 0148, slice A6): a trial of
# Codex under a ChatGPT plan (ADR 0147; deploy/codex-trial) runs one
# `codex exec` turn with the hook as adapters/codex installs it, and the
# conversation Codex kept must have, each as the kind of item Codex makes
# of it: what memory holds about a program before a command runs it and
# about a failure after a command failed (developer messages), and the
# prompt of a blocked Stop (a user message, in the same turn). The memory is
# the trial's own, and the run's notes are under a scope of their own.
# It spends a little of the plan: one short turn, some five to ten requests.
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-codex-hook.sh CONTEXT   stands the trial up, checks, and leaves it up
#   scripts/trial.sh CONTEXT down                                afterwards; the sign-in goes with the trial
#
# The sign-in is a person's own, made on their machine and put in the secret
# codex-trial-auth (TRIAL_CODEX_AUTH) of the trial's namespace by them:
#
#   export CODEX_HOME="$(mktemp -d)"; codex login
#   kubectl --context CONTEXT -n NAMESPACE create secret generic codex-trial-auth --from-file=auth.json=/dev/stdin < "$CODEX_HOME/auth.json"
#   rm -rf "$CODEX_HOME"
#
# A sign-in has one refresher: never one an installation's proxy renews.
# Without that secret there is nothing to check, and this says so and ends well.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_only codex

cd "$(dirname "$0")/.."
die() { echo "check-codex-hook: $*" >&2; exit 1; }
step() { echo "ok: $*"; }
context="${1:-}"
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-codex-hook.sh CONTEXT"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
auth="${TRIAL_CODEX_AUTH:-codex-trial-auth}"

there="$("${kube[@]}" get secret "$auth" --ignore-not-found -o 'jsonpath={.metadata.name}/{.metadata.labels.codex-trial}')" || die "the cluster did not say whether the secret $auth is in $namespace"
if [ -z "$there" ]; then
    harness_skip "no sign-in to try with (no secret $auth in $namespace); the head of this script says how one is put there"
fi
whose="${there#*/}"
[ -z "$whose" ] || [ "$whose" = "$name" ] || die "the sign-in in the secret $auth is the trial $whose's; a sign-in has one refresher, so this trial ($name) does not take it"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an agent image for Codex to be laid over"

TRIAL_HARNESS=codex TRIAL_CODEX_SIGNIN=1 TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_PROXY_HOSTS=chatgpt.com TRIAL_VALUES=deploy/codex-trial/values.yaml scripts/trial.sh "$context" up | tail -1
"${kube[@]}" rollout status "deployment/${pre}egress" --timeout=240s >/dev/null
"${kube[@]}" rollout status "statefulset/${pre}cmem" --timeout=240s >/dev/null
for _ in $(seq 60); do
    "${kube[@]}" logs "deployment/${pre}egress" -c renew-codex --tail=50 2>/dev/null | grepq "renewed at" && break
    sleep 3
done
"${kube[@]}" logs "deployment/${pre}egress" -c renew-codex --tail=50 | grepq "renewed at" ||
    die "the renewal beside the trial's proxy has no sign-in to hand it: $("${kube[@]}" logs "deployment/${pre}egress" -c renew-codex --tail=5 2>&1)"

# The turn, in a pod of the trial's agent as an agent's run is, with the
# hook's run alone.
job="${pre}agent-codex-hook-$(date -u +%H%M%S)"
"${kube[@]}" get "cronjob/${pre}agent-codex" -o json | python3 -I -c '
import json, sys
cron = json.load(sys.stdin)
template = cron["spec"]["jobTemplate"]
ran = [c for c in template["spec"]["template"]["spec"]["containers"] if (c.get("command") or [""])[0] == "codex-trial"]
if len(ran) != 1:
    sys.exit("the agent codex of the trial has no one container that runs codex-trial")
ran[0]["command"] = ["codex-trial", "cmem-hook"]
# As kubectl create job --from makes one: the CronJob owns it, so that
# the trial taken down takes it too.
labels = dict(cron["metadata"].get("labels", {}), **template.get("metadata", {}).get("labels", {}))
owner = {"apiVersion": "batch/v1", "kind": "CronJob", "name": cron["metadata"]["name"], "uid": cron["metadata"]["uid"], "controller": True}
print(json.dumps({"apiVersion": "batch/v1", "kind": "Job",
    "metadata": {"name": sys.argv[1], "labels": labels, "annotations": template.get("metadata", {}).get("annotations", {}), "ownerReferences": [owner]},
    "spec": template["spec"]}))
' "$job" | "${kube[@]}" create -f - >/dev/null
ended=""
for _ in $(seq 120); do
    ended="$("${kube[@]}" get "job/$job" -o 'jsonpath={.status.conditions[?(@.status=="True")].type}')"
    case " $ended " in *" Complete "*|*" Failed "*) break ;; esac
    sleep 5
done
case " $ended " in *" Complete "*|*" Failed "*) ;; *) die "the run $job neither ended nor failed in ten minutes" ;; esac
out="$("${kube[@]}" logs "job/$job" --tail=-1 | grep '^codex-trial: cmem-hook: ' | sed 's/^codex-trial: cmem-hook: //' || true)"
[ -n "$out" ] || die "the run $job said nothing: $("${kube[@]}" logs "job/$job" --tail=20 2>&1)"

grep -qF "exit=0 completed=1" <<<"$out" || die "the turn did not complete:
$out"
reached="$(sed -n 's/^in-the-conversation //p' <<<"$out")"
# Context before a command and after one is a developer message there; the
# blocked Stop's reason is the next prompt, a user message.
for want in "before-command message/developer" "after-failure message/developer" "stop message/user"; do
    read -r moment kind <<<"$want"
    grep -qE "$moment=yes\([^ ]*$kind" <<<"$reached" || die "what the hook gives at $moment is not in the conversation Codex kept as a $kind: $reached
$(grep '^hook ' <<<"$out" || true)"
done
step "a turn with cmem hook codex completed, and the conversation Codex kept has each of: recall before a command, the entry after a failed one, the blocked Stop's prompt ($reached; $(grep -E '^(write-succeeded|reply-names)' <<<"$out" | tr '\n' ' '))"
echo "the trial $name ran the turn; take it down, and the sign-in with it, with: scripts/trial.sh $context down"
