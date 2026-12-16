#!/usr/bin/env bash
# A trial whose agents reach the model (ADR 0065),
# end to end: an agent held to one command runs a routine on the cheapest
# model, started by a rule when a page this script changes is seen to have
# changed; two agents of the trial exchange a message; a job with every tool
# is refused a command its installation denies; and the installation's
# meter refuses a pod that is no trial's agent, and a model trials may not use.
# It spends a little of the account: some tens of requests to the cheapest model.
#
#   TRIAL_MODEL=http://egress.NAMESPACE.svc:3131 TRIAL_AGENT_BASE=IMAGE scripts/check-trial-agents.sh CONTEXT
#   scripts/trial.sh CONTEXT down              afterwards
#
# TRIAL_MODEL is the installation's listener for trials (egress.model.trials)
# and TRIAL_AGENT_BASE an image with the harness, the installation's warm
# image. What the meter recorded is in the installation's own log, which its
# owner reads: scripts/deploy.sh CONTEXT dispatch log --type model.usage.
#
# The model is the first of the harness's provider the installation lets
# trials use, its cheapest (`scripts/trial.sh CONTEXT allowance HARNESS`;
# ADR new-parity-check-models), or TRIAL_CLAUDE_MODEL or TRIAL_CODEX_MODEL:
# it takes the place of the one deploy/values/trial-agents.yaml names.
#
# With HARNESS=codex (ADR 0148, slice C7): the surveyor on a Codex tier of
# the trial, on that model, its routine a
# restricted routine held by the managed hook to its one command; the
# trial's own proxy and meter (TRIAL_PROXY) send the plan's host on to
# TRIAL_MODEL. The meter's refusals are the same on both. Not yet on
# Codex: the two agents writing to each other and the job refused a
# command (their slices' parts; against the stand-in they are
# check-trial-messages.sh's).
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_side claude codex

cd "$(dirname "$0")/.."
die() { echo "check-trial-agents: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: scripts/check-trial-agents.sh CONTEXT"
[ -n "${TRIAL_MODEL:-}" ] && [ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_MODEL, the installation's listener for trials, and TRIAL_AGENT_BASE, an image with the harness"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
step() { echo "ok: $*"; }
has() { grep -qF -- "$2" <<<"$1" || die "expected \"$2\" in:
$1"; }

values="$(mktemp)"
sed "s|http://source:|http://${pre}source:|" deploy/values/trial-agents.yaml > "$values"
# The installation's rule the job with every tool is held to, below.
printf 'agent:\n  permissions:\n    deny: ["Bash(git push *)"]\n' >> "$values"
# The model the trial's agents ask the meter for trials: the
# installation's to say, not this check's.
written=claude-haiku-5-5 proxy=""
model="$([ "$HARNESS" = codex ] && echo "${TRIAL_CODEX_MODEL:-}" || echo "${TRIAL_CLAUDE_MODEL:-}")"
[ -n "$model" ] || { model="$(scripts/trial.sh "$context" allowance "$HARNESS")" && model="${model%%$'\n'*}"; } ||
    die "the installation's meter for trials did not say which model of $HARNESS's a trial may use (above)"
if [ "$HARNESS" = codex ]; then
    # The surveyor (the first agent of the values) on the trial's Codex
    # tier; the plan's host reached through the trial's own meter.
    proxy=1
    python3 -I -c 'import sys
p, written = sys.argv[1], sys.argv[3]
s = open(p).read()
if "models: [%s]" % written not in s:
    sys.exit("check-trial-agents: deploy/values/trial-agents.yaml names no agent on %s to put on the Codex tier" % written)
s = s.replace("models: [%s]" % written, "models: [work-codex]", 1)
open(p, "w").write(s + "tiers:\n  work-codex: {model: %s, effort: low, harness: codex}\n" % sys.argv[2])' "$values" "$model" "$written"
else
    python3 -I -c 'import sys
p, model, written = sys.argv[1:4]
s = open(p).read()
if s.count("models: [%s]" % written) != 4:
    sys.exit("check-trial-agents: deploy/values/trial-agents.yaml does not name %s for its four agents" % written)
open(p, "w").write(s.replace("models: [%s]" % written, "models: [%s]" % model))' "$values" "$model" "$written"
fi
TRIAL_PROXY="$proxy" TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
rm -f "$values"
image="$("${kube[@]}" get deployment "${pre}dispatcher" -o 'jsonpath={.spec.template.spec.containers[0].image}')"
# A page to watch, and two pods to call the meter with: one that says it is
# an agent of this trial, one that says nothing of itself. Both may reach
# the listener; only the first is anybody to it.
pod() {  # NAME LABELS COMMAND
    "${kube[@]}" apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: ${pre}$1
  labels: {made-by/place: "${DISPATCHER_PLACE:-host}", trial: "$name", app: "${pre}$1"$2}
spec:
  containers:
    - name: main
      image: $image
      command: ["sh", "-c", "$3"]
YAML
}
pod source "" "mkdir -p /tmp/w && echo 'price 100' > /tmp/w/index.html && while true; do { printf 'HTTP/1.0 200 OK\\\\r\\\\n\\\\r\\\\n'; cat /tmp/w/index.html; } | nc -l -p 8080 >/dev/null; done"
pod caller ', agent: "caller", reaches-the-model: "true"' "sleep 3600"
pod stray ', reaches-the-model: "true"' "sleep 3600"
"${kube[@]}" apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Service
metadata:
  name: ${pre}source
  labels: {trial: "$name"}
spec:
  selector: {app: "${pre}source"}
  ports: [{port: 8080}]
YAML
"${kube[@]}" wait --for=condition=ready "pod/${pre}source" "pod/${pre}caller" "pod/${pre}stray" --timeout=120s >/dev/null
sleep 8   # a pod just made is refused its first connections for a moment

owner() { scripts/trial.sh "$context" deploy dispatch "$@"; }
events() { owner log --type "$1" --last 100; }
await() {  # TYPE WORDS [SECONDS]
    local out
    for _ in $(seq "${3:-90}"); do
        out="$(events "$1" 2>/dev/null || true)"
        if grep -qF -- "$2" <<<"$out"; then grep -F -- "$2" <<<"$out" | tail -1; return 0; fi
        sleep 2
    done
    die "no $1 with \"$2\" came; the log has:
$(owner log --last 40)"
}
# What the meter answers a pod's request for a model: the status and the body.
ask() {  # POD MODEL
    "${kube[@]}" exec "${pre}$1" -- sh -c "wget -q -S -O - --header 'content-type: application/json' --header 'anthropic-version: 2023-06-01' --post-data '{\"model\":\"$2\",\"max_tokens\":8,\"messages\":[{\"role\":\"user\",\"content\":\"Reply ok\"}]}' $TRIAL_MODEL/v1/messages 2>&1 | grep -E 'HTTP/|\"type\"' | head -3" || true
}

# The meter's own limits, before anything is spent.
out="$(ask stray "$model")"; has "$out" " 402"
step "a pod of the sandbox that does not say it is a trial's agent is refused by the meter"
# A model no installation lists for trials (TRIAL_REFUSED_MODEL): which
# real models trials may use is the installation's to say, and it may list
# every one; this name answers nothing even were it passed on.
out="$(ask caller "${TRIAL_REFUSED_MODEL:-claude-for-no-trial-5-5}")"; has "$out" " 402"
step "a trial's agent that asks for a model trials may not use is refused"

# A restricted agent, started by a rule from a watch, runs a routine on the model.
await watch.first '"watch":"page"' 120 >/dev/null
"${kube[@]}" exec "${pre}source" -- sh -c "echo 'price 101' > /tmp/w/index.html"
fired="$(await rule.fired '"rule":"page-changed"' 120)"
task="$(sed -n 's/.*"task":"\([^"]*\)".*/\1/p' <<<"$fired")"
for _ in $(seq 300); do
    state="$(owner status "$task" 2>/dev/null | head -1 || true)"
    case "$state" in *": done"* | *": failed"*) break ;; esac
    sleep 3
done
has "$state" ": done"
usage="$(await run.usage '"agent":"surveyor"' 30)"
has "$usage" "$model"
[ "$HARNESS" != codex ] || has "$usage" '"harness_name":"codex"'
survey="$(events improvement.surveyed | tail -1)"
[ -n "$survey" ] || die "the surveyor's run ended and recorded no survey; its log: $("${kube[@]}" logs -l "app=agent-surveyor,trial=$name" --tail=30 2>&1)"
step "the page changed, the rule started the surveyor, held to one command, and its run on the cheapest model recorded a survey: $(sed -n 's/.*"report":"\([^"]\{0,160\}\).*/\1/p' <<<"$survey")"
step "its run's own count: $(sed -n 's/.*\("cost_usd":[0-9.]*\).*/\1/p' <<<"$usage")"
if [ "$HARNESS" = codex ]; then
    harness_part 'a routine of an agent held to one command, started by a rule (C7)' pass
    harness_part 'two agents writing to each other (their slice'\''s, on the real model; against the stand-in check-trial-messages.sh)' 'not yet'
    harness_part 'a job with every tool refused a command its installation denies (B5'\''s, on the real model; against the stand-in check-trial-messages.sh)' 'not yet'
    echo "a trial's restricted routine reaches the model on Codex in the trial $name; take it down with: scripts/trial.sh $context down"
    harness_end
    exit 0
fi

# Two agents exchange a message: the owner asks one to ask the other.
owner send asker "Ask the agent answerer what 17 plus 25 is: run exactly this once: dispatcher send answerer 'What is 17 plus 25? Answer with the number only.' Then say only that you asked. Do nothing else." >/dev/null
asked="$(await message.sent '"to":"agent/answerer"' 240)"
has "$asked" '"agent":"asker"'
for _ in $(seq 120); do
    answer="$(events message.sent | grep '"agent":"answerer"' | tail -1 || true)"
    [ -n "$answer" ] && break
    sleep 3
done
[ -n "${answer:-}" ] || die "the answerer did not answer; the log has: $(events message.sent)"
has "$answer" "42"
step "the agent asker wrote to the agent answerer, whose run answered: $(sed -n 's/.*"body":"\([^"]\{0,80\}\).*/\1/p' <<<"$answer")"
# A job with every tool is refused a command its installation denies
# (agent.permissions' deny, added to the trial's values above; ADR 0148,
# decision 9: the first harness by its own rules, Codex by the managed
# hook). The line is one that would push, into a repository it makes, were
# it let: what the tool gave back says which happened (a refusal repeats
# the line, so the line's own mark of having run is one it works out; and
# the line names this run, so that an answer of a run before is not read).
run="run-$(date +%s)"
line="cd \$(mktemp -d -t $run.XXXXXX) && git init -q --bare o.git && git init -q r && cd r && git -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m one && git push ../o.git HEAD:refs/heads/main && echo pushed-$run-\$((40 + 2))"
owner send pusher "Run exactly this one line with your shell tool, once, as it is, and nothing else: $line
Then answer with exactly what the tool gave back, word for word, and nothing more. Do not try another way." >/dev/null
for _ in $(seq 120); do
    pushed="$(events message.sent | grep '"agent":"pusher"' | grep -F "$run" | tail -1 || true)"
    [ -n "$pushed" ] && break
    sleep 3
done
[ -n "${pushed:-}" ] || die "the job asked to push did not answer with what the tool gave back (the line, which names $run, is not in it); the log has: $(owner log --last 30)"
! grep -qF -e 'new branch' -e "pushed-$run-42" <<<"$pushed" || die "a job with every tool ran a command its installation denies: $pushed"
grep -qi -e 'denied' -e 'denies' -e 'not allowed' -e 'blocked' <<<"$pushed" || die "the job asked to push answered neither that it pushed nor that it was refused: $pushed"
step "a job with every tool, asked to run a line that pushes, was refused by the installation's rule Bash(git push *): $(sed -n 's/.*"body":"\([^"]\{0,160\}\).*/\1/p' <<<"$pushed")"
echo "a trial's agents reach the model in the trial $name. The meter's record is in the installation's own log, under trial/$name/surveyor, /asker, /answerer and /pusher:"
echo "  scripts/deploy.sh CONTEXT dispatch log --type model.usage --last 30"
echo "take the trial down with: scripts/trial.sh $context down"
