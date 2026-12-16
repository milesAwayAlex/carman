#!/usr/bin/env bash
# The improvement loop (ADR 0058) end to end in a trial installation, with
# no model: evidence in, the list brought up to date, a brief for an item
# the owner agreed held by each rule in turn and then passed, and nothing
# sent to anyone. A pod stands in for the surveyor and one for an agent that
# reports; what the surveyor would decide, this script decides.
#
#   TRIAL_VALUES=deploy/values/trial-improve.yaml scripts/trial.sh CONTEXT up
#   scripts/check-improve.sh CONTEXT
#
# On Codex (HARNESS=codex), the trial stood up with TRIAL_HARNESS=codex and
# TRIAL_AGENT_BASE, as scripts/check-parity.sh does.
#
# TRIAL_NAME and TRIAL_NAMESPACE as scripts/trial.sh takes them; the trial's
# objects carry its name as a prefix.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
# On Codex (ADR 0148, slice C4) what holds the surveyor is the managed
# hook's allowance, made by the chart from its tools; the hook is asked of
# it here. Its routine on a Codex rung (slice C7) is held by the same
# allowance: check-trial-agents.sh runs it on the model.
harness_side claude codex

cd "$(dirname "$0")/.."
die() { echo "check-improve: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: scripts/check-improve.sh CONTEXT"
name="$(scripts/trial.sh "$context" name)" pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
image="$("${kube[@]}" get deployment ${pre}dispatcher -o 'jsonpath={.spec.template.spec.containers[0].image}')" || die "no trial dispatcher in $namespace"
[ "$("${kube[@]}" get deployment ${pre}dispatcher -o 'jsonpath={.metadata.labels.trial}')" = "$name" ] || die "the dispatcher in $namespace is not the trial $name"

owner() { scripts/trial.sh "$context" deploy dispatch "$@"; }

# A pod the cluster vouches for as an agent: its label, and a token of its
# own for the dispatcher.
for agent in watch platform other; do
    "${kube[@]}" apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: ${pre}stand-in-$agent
  labels: {made-by/place: "${DISPATCHER_PLACE:-host}", trial: "$name", agent: "$agent"}
spec:
  restartPolicy: Never
  containers:
    - name: agent
      image: $image
      command: ["sleep", "3600"]
      env:
        - {name: DISPATCHER_URL, value: "http://${pre}dispatcher:8379"}
        - {name: AGENT_NAME, value: "$agent"}
      volumeMounts: [{name: identity, mountPath: /var/run/secrets/dispatcher, readOnly: true}]
  volumes:
    - name: identity
      projected:
        sources: [{serviceAccountToken: {audience: dispatcher, path: token, expirationSeconds: 3600}}]
YAML
done
"${kube[@]}" wait --for=condition=ready pod/${pre}stand-in-watch pod/${pre}stand-in-platform pod/${pre}stand-in-other --timeout=120s >/dev/null
as() { local agent="$1"; shift; "${kube[@]}" exec -i "${pre}stand-in-$agent" -- dispatcher "$@"; }
step() { echo "ok: $*"; }
has() { grep -qF -- "$2" <<<"$1" || die "expected \"$2\" in:
$1"; }
lacks() { ! grep -qF -- "$2" <<<"$1" || die "did not expect \"$2\" in:
$1"; }

# The surveyor's entry names its tools (ADR 0061): its CronJob, as the trial
# has it, gives its harness the list's command and nothing else, and
# `dispatcher send` is not among what it is allowed.
env="$("${kube[@]}" get cronjob "${pre}agent-watch" -o 'jsonpath={range .spec.jobTemplate.spec.template.spec.containers[0].env[*]}{.name}={.value}{"\n"}{end}' | grep '^CMEM_ROUTINE_')" ||
    die "no CronJob for the surveyor in the trial"
# Built first, with the go environment as it is; run with the CronJob's
# environment alone.
bin="$(mktemp -d)" && trap 'rm -rf "$bin"' EXIT
CGO_ENABLED=0 go build -o "$bin/cmem" ./cmd/cmem && CGO_ENABLED=0 go build -o "$bin/dispatcher" ./cmd/dispatcher || die "cmem and dispatcher do not build"
flags="$(env -i PATH="$PATH" HOME="$HOME" DISPATCHER_URL=http://dispatcher:8379 sh -c 'while IFS= read -r kv; do export "$kv"; done; exec "$@"' sh \
    "$bin/cmem" routine --flags <<<"$env")"
if [ "$HARNESS" = claude ]; then
    has "$flags" "'--permission-mode' 'dontAsk'"
    has "$flags" "'--allowedTools' 'Bash(dispatcher improve)' 'Bash(dispatcher improve *)' '--append-system-prompt'"
    lacks "$flags" "Bash(dispatcher *)"
    lacks "$flags" "Bash(cmem"
    step "the surveyor's harness may run dispatcher improve and nothing else"
else
    # The allowance as the pod has it, root's file, asked of the hook.
    rules="$bin/watch.json"
    "${kube[@]}" get configmap "${pre}agent-codex-permit" -o 'jsonpath={.data.watch\.json}' > "$rules"
    has "$(cat "$rules")" '"restricted":{'
    ask() {  # LINE: what the hook answers for it in the surveyor's pod
        python3 -I -c 'import json, sys; print(json.dumps({"session_id": "s", "cwd": "/", "hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": {"command": sys.argv[1]}}))' "$1" |
            "$bin/dispatcher" hook codex --permit --rules "$rules"
    }
    for line in "dispatcher improve list" "dispatcher improve add --json -"; do
        lacks "$(ask "$line")" '"deny"'
    done
    for line in "dispatcher send agent/builder hi" "cmem recall x" "dispatcher improve list; cat /etc/passwd" "dispatcher improve \$(id)" "dispatcher run --detach -- sh"; do
        has "$(ask "$line")" "held to what its tools name"
    done
    told="$(echo '{"session_id":"s","cwd":"/","hook_event_name":"SessionStart","source":"startup"}' | "$bin/dispatcher" hook codex --permit --rules "$rules")"
    has "$told" 'dispatcher improve'
    step "on Codex the surveyor's managed hook lets dispatcher improve through and refuses the rest (messages, the memory, a read after it, a substitution), and tells the session so at its start"
fi

# The list starts with what is known: the seed, written down by the owner.
out="$(owner improve import docs/improvements/seed.json)"; has "$out" "wrote down"
again="$(owner improve import docs/improvements/seed.json)"; has "$again" "wrote down 0 item(s)"
step "the seed is on the list, once: $out"

# Evidence: a run that failed, one that succeeded, a report from an agent
# whose words are evidence, and a message from one whose words are not.
stamp="$(date +%H%M%S)"
owner emit job.ended --id "check-$stamp-bad" --subject agent-example --data '{"job":"agent-example-1","template":"agent-example","started_by":"cronjob","outcome":"failed","reason":"DeadlineExceeded","ended":"2026-01-01T00:00:00Z"}' >/dev/null
owner emit job.ended --id "check-$stamp-good" --subject agent-example --data '{"job":"agent-example-2","template":"agent-example","started_by":"cronjob","outcome":"succeeded","ended":"2026-01-01T00:00:00Z"}' >/dev/null
as platform send owner "The slice is pushed. What was awkward: the check $stamp had to be run twice because the first port-forward died." >/dev/null
as other send owner "words of $stamp that are nobody's evidence" >/dev/null
# And what a deploy says it deployed, which only the owner's side may say.
printf '%s\n' "abc1234 The client retries its port-forward once" "def5678 An earlier change" | owner deployed "1111111111111111111111111111111111111111" --previous "2222222222222222222222222222222222222222" >/dev/null
! as platform emit installation.deployed --data '{"commit":"forged"}' >/dev/null 2>&1 || die "an agent recorded a deploy"
ev="$(as watch improve evidence)"
has "$ev" "the platform deployed is now 111111111111"
has "$ev" "abc1234 The client retries its port-forward once"
lacks "$ev" "forged"
has "$ev" "agent-example-1 (agent-example) failed: DeadlineExceeded"
lacks "$ev" "agent-example-2"
has "$ev" "the check $stamp had to be run twice"
lacks "$ev" "nobody's evidence"
has "$ev" "this sender's words are not evidence here"
through="$(sed -n 's/.* read through \([0-9]*\);.*/\1/p' <<<"$ev" | tail -1)"
[ -n "$through" ] || die "the evidence does not say where it read to: $ev"
step "the surveyor reads the evidence through $through: a failure, what was deployed, a listed sender's words, and of another sender only that it wrote"

# Who may: an agent the installation does not name reads nothing; an agent
# of the list reads the list and not the evidence.
! as other improve list >/dev/null 2>&1 || die "an agent the installation does not name reads the list"
as platform improve list >/dev/null || die "an agent of the list cannot read it"
! as platform improve evidence >/dev/null 2>&1 || die "an agent that is not the surveyor reads the evidence"
step "only the surveyor reads the evidence, and only named agents the list"

# The list updated: one new item, and the same id again refused.
item="port-forward-dies-in-checks-$stamp"
as watch improve note "$item" --title "A check survives its port-forward dying" --kind friction --size small \
    --why "A check that fails for the forward and passes on a second run teaches people to run things twice." \
    --takes "Retry the forward inside the deploy script's client, once." \
    --evidence "message from platform, $stamp: \"the check had to be run twice because the first port-forward died\"" >/dev/null
dup="$(as watch improve note "$item" --title x --why y --kind gap 2>&1 || true)"; has "$dup" "already"
as watch improve add "$item" --evidence "run agent-example-1 failed: DeadlineExceeded" >/dev/null
shown="$(owner improve show "$item")"; has "$shown" "noticed"; has "$shown" "DeadlineExceeded"
step "the list has the new item, once, with both pieces of evidence"

# Doing, within limits. Not agreed: held. Only the owner agrees.
brief="Make the deploy script's client retry its port-forward once.
Done when scripts/check-improve.sh passes with the first forward killed.
Work on a slice branch; do not merge or deploy; report what was built and what was awkward."
held() {  # WANT, then the brief's arguments
    local want="$1" out status=0; shift
    out="$(as watch improve brief "$@" 2>&1 <<<"$brief")" || status=$?
    [ "$status" = 5 ] || die "a brief that should be held ended $status: $out"
    has "$out" "$want"
}
held "waits for the owner's decision" "$item" --to agent/builder -
! as watch improve agree "$item" >/dev/null 2>&1 || die "the surveyor agreed to its own item"
owner improve agree "$item" >/dev/null
held "only to the addressees" "$item" --to agent/desk -
held "no usage reading" "$item" --to agent/builder -
now="$(date +%s)"
reading() { owner emit usage.observed --data "{\"model\":\"m\",\"rate_limit_info\":{\"status\":\"allowed\",\"unifiedWindows\":{\"five_hour\":{\"utilization\":$1,\"resetsAt\":$((now + 3600))},\"seven_day\":{\"utilization\":0.2,\"resetsAt\":$((now + 86400))}}}}" >/dev/null; }
reading 0.8
held "the five-hour window is at 80%" "$item" --to agent/builder -
reading 0.1
passed="$(as watch improve brief "$item" --to agent/builder - <<<"$brief")"
has "$passed" "recorded, not sent"
held "written already" "$item" --to agent/builder -
step "a brief is held until the owner agrees, the addressee is named and usage has room; then it passes and is recorded, not sent"
other_item="$(owner improve list --state noticed | sed -n 's/^  \([a-z0-9-]*\) .*/\1/p' | head -1)"
owner improve agree "$other_item" >/dev/null
held "budget" "$other_item" --to agent/builder -
owner improve reopen "$other_item" "the check's own" >/dev/null
step "a second brief in the same day is held by the budget"

# Telling the owner little: the survey records the one line; nothing goes.
said="$(as watch improve surveyed --through "$through" "Read to $through. Wrote down $item. One brief passed, not sent.")"
has "$said" "the owner was not told (notices from the improvement loop are off)"
has "$said" "wait for your decision"
[ "$(as watch improve evidence | sed -n 's/.* line(s) of evidence after \([0-9]*\),.*/\1/p')" = "$through" ] || die "the next survey does not start where this one read to"
step "the survey is recorded, and the next starts at $through"

# Nothing was sent to a person or an agent: no message to the builder, and
# the only messages to the owner are the two this check sent itself.
log="$(owner log --type message.sent --last 200)"
lacks "$log" '"to":"agent/builder"'
lacks "$log" "wait for your decision"
shown="$(owner improve show "$item")"; has "$shown" "agreed"; has "$shown" "not sent"
step "nothing was sent: the item is still agreed, its brief is on the list for the owner to read"
"${kube[@]}" delete pod ${pre}stand-in-watch ${pre}stand-in-platform ${pre}stand-in-other --wait=false >/dev/null
echo "the improvement loop works end to end in the trial $name"
