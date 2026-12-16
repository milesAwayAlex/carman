#!/usr/bin/env bash
# A scheduled routine as a session of a task (ADR 0103),
# in one sandbox trial: a live trial dispatcher with an agent under the
# lifecycle on a schedule, and the dreamer under it too, a real harness,
# and the stand-in for the model (no model is asked), the routine scripted
# for it by its own text (the stand-in's lines).
#
# Tried, in order: the agent's tick makes a lifecycle task for its routine
# and waits on it; the task's session runs the routine in its pod (cmem
# routine, in the session's conversation), a message to the session in the
# run reaching its harness between tool calls; the run finishes the task done
# with the routine's report, and the tick done; the run's record
# (run.usage) names the routine and the session; a message from the owner
# afterwards is a follow-up (ADR 0101), a turn of the same session, resumed,
# the task left done; the dreamer's tick
# runs consolidate and then distill, each a task and session of its own,
# and is done; and a follow-up to the dreamer's session, scripted for the
# stand-in, has a line that reads a file it may not read refused whole,
# and one of the memory's commands and a message run (ADR 0061: a
# restricted routine held to what it may do).
#
# With HARNESS=codex (ADR 0148, slices B3b and C7): the agent and the
# dreamer on a Codex tier of the trial, a routine's run (cmem routine on
# Codex) beginning the conversation the session keeps: on its record after
# the run, and the follow-up's turn resuming it; the dreamer held by the
# managed hook to its allowance (its pods' rules, laid by the chart).
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-session-schedule.sh CONTEXT [--keep]
#
# IMAGE is an agent image with the harness. The trial is taken down at the
# end unless --keep. As check-session-life.sh does, it says the trial's
# volumes are made elsewhere and makes each volume the dispatcher names.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_side claude codex
cd "$(dirname "$0")/.."
context="${1:-}" keep="${2:-}"
die() { echo "check-session-schedule: $*" >&2; exit 1; }
step() { echo "ok $(date -u +%H:%M:%S): $*"; }
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-session-schedule.sh CONTEXT [--keep]"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an agent image with the harness"
for c in go python3 base64; do command -v "$c" >/dev/null || die "$c is not here"; done
name="$(scripts/trial.sh "$context" name)"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
work=".local/trial/$name/schedule"
rm -rf "$work" && mkdir -p "$work/definition/routines"
lbl="trial=$name"

# The routine, scripted for the stand-in: a command that leaves a mark in
# the session's work directory and says so, and the tools' results as the
# run's last answer (its report).
b64() { base64 -w0 2>/dev/null || base64 | tr -d '\n'; }
mark="$(printf '%s\n' 'set -e' 'echo "routine $(date -u +%FT%TZ)" > mark' 'echo "ROUTINE-RAN in session ${DISPATCHER_SESSION:-none}, in $(pwd)"' | b64)"
# A message to its own session in the run, as the dispatcher's warnings
# and requests for a hand-over come (ADR 0102): read between tool calls.
note="$(printf '%s\n' 'dispatcher send "session/$DISPATCHER_SESSION" "MIDRUN-NOTE: read between tool calls" >/dev/null' 'echo sent' | b64)"
cat > "$work/definition/routines/trial-tick.md" <<EOF
The trial's scheduled routine, scripted for the stand-in.
stand-in: use Bash {"command":"echo $note | base64 -d | sh"}
stand-in: use Bash {"command":"echo $mark | base64 -d | sh"}
stand-in: tell results
EOF
(cd "$work/definition" && git init -q && git add -A && git -c user.name=trial -c user.email=trial@localhost commit -qm definition)

# Every other minute for the agent, every third for the dreamer: a tick
# comes soon after the trial is up; later ticks are runs of their own.
# On Codex the agent's and the dreamer's tier is the trial's Codex tier,
# of the stand-in's model.
models=claude-haiku-5-5
[ "$HARNESS" != codex ] || models=work-codex
cat > "$work/values.yaml" <<EOF
backup: {enabled: false}
agents:
  - name: news
    lifecycle: sessions
    dispatched: true
    schedule: "*/2 * * * *"
    routines: [trial-tick]
    taskBudget: 400000
    tools: all
    models: [$models]
    deadlineSeconds: 900
dreamer:
  lifecycle: sessions
  dispatched: true
  suspend: false
  schedule: "*/3 * * * *"
  models: [$models]
  deadlineSeconds: 900
sessions:
  grace: 20s
  volume: {size: 1Gi, madeElsewhere: true}
  resources:
    requests: {memory: 256Mi, cpu: 50m}
    limits: {memory: 1Gi}
  maxRunning: 4
EOF
if [ "$HARNESS" = codex ]; then
    cat >> "$work/values.yaml" <<EOF
tiers:
  work-codex: {model: gpt-5.6-luna, effort: low, harness: codex}
EOF
fi
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_DEFINITION="$work/definition" TRIAL_VALUES="$work/values.yaml" scripts/trial.sh "$context" up | tail -1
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
"${kube[@]}" get configmap "$name-routines" -o 'jsonpath={.data}' | grepq -F 'trial-tick' || die "the trial's routines do not have trial-tick"

# The owner's client, from this checkout, through a forwarded port.
mkdir -p "$work/bin"
bin="$(cd "$work/bin" && pwd)"
CGO_ENABLED=0 go build -o "$bin/" ./cmd/dispatcher || die "the client did not build"
port="$("${kube[@]}" get service "$name-dispatcher" -o 'jsonpath={.spec.ports[0].port}')"
"${kube[@]}" port-forward "service/$name-dispatcher" ":$port" > "$work/forward.log" 2>&1 &
forward=$!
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
        [ -z "$out" ] || { head -1 <<<"$out"; return 0; }
        sleep 3
    done
    die "no $type with $* within ${within}s; the log has:
$(owner log --last 60 | cut -c1-320)"
}
volume_of() { grep -o '"volume":"session-[0-9a-f-]*"' <<<"$1" | head -1 | cut -d'"' -f4; }
make_volumes() {  # as check-session-life.sh: the volumes the dispatcher names, made here
    local seen="$work/volumes.seen" line vol
    touch "$seen"
    while true; do
        events lifecycle.session.volume 2>/dev/null | grep -F 'elsewhere' | while read -r line; do
            vol="$(volume_of "$line")"
            [ -n "$vol" ] && ! grep -qxF "make $vol" "$seen" || continue
            printf 'apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: %s, labels: {trial: "%s", lifecycle: session}}\nspec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}\n' "$vol" "$name" |
                "${kube[@]}" apply -f - >/dev/null && echo "make $vol" >> "$seen" && echo "  (made the volume $vol)"
        done || true
        sleep 3
    done
}
make_volumes &
maker=$!
task_json() { owner task show "$1" --json; }
field() { python3 -c 'import json, sys
v = json.loads(sys.argv[1])
for k in sys.argv[2].split("."):
    v = v[int(k)] if isinstance(v, list) else v.get(k, "")
print(v)' "$1" "$2"; }

# 1. The agent's tick makes a lifecycle task for its routine and waits on it.
created="$(await 240 lifecycle.task.created '"routine":"trial-tick"')"
task="$(awk '{print $4}' <<<"$created")"
[[ "$task" == tr-*-trial-tick ]] || die "the routine's task is named $task: $created"
tick="$(field "$(task_json "$task")" scheduled)"
[ -n "$tick" ] || die "the routine's task names no scheduled run: $(task_json "$task")"
await 60 task.finished "$tick" '"waiting"' >/dev/null
step "the tick $tick made the task $task for the routine trial-tick, and waits on it"

# 2. Its session runs the routine in its pod and finishes the task and the tick.
started="$(await 120 lifecycle.session.started "$task")"
session="$(awk '{print $4}' <<<"$started")"
await 300 lifecycle.session.pod "$session" >/dev/null
await 300 lifecycle.session.turn "$session" '"routine":"trial-tick"' >/dev/null
step "its session $session runs the routine in a pod"
fin="$(await 300 lifecycle.task.finished "$task")"
shown="$(task_json "$task")"
[ "$(field "$shown" state)" = done ] || die "the routine's task did not finish done: $shown"
grep -qF "ROUTINE-RAN in session $session, in /session/work" <<<"$(field "$shown" result.report)" ||
    die "the task's report is not the routine's run in the session: $shown"
grep -qF '"routine":"trial-tick"' <<<"$fin" || die "the task's end does not name its routine: $fin"
step "the routine finished its task done: $(field "$shown" result.first | cut -c1-120)"
midrun="$(await 30 message.sent 'MIDRUN-NOTE' | awk '{print $4}')"
await 30 message.delivered "$midrun" '"how":"tool"' >/dev/null
step "a message to the session in the routine's run reached its harness between tool calls ($midrun)"
await 120 task.finished "$tick" '"done"' >/dev/null
step "the tick $tick is done"

# 3. The run's record names the routine and the session.
usage="$(await 60 run.usage '"routine":"trial-tick"' "\"session\":\"$session\"")"
step "run.usage names the routine and the session: $(cut -c1-200 <<<"$usage")"
if [ "$HARNESS" = codex ]; then
    grep -qF '"harness_name":"codex"' <<<"$usage" || die "the routine's run was not on Codex: $usage"
    # The conversation the routine's run began is the session's, on its
    # record before the follow-up (ADR 0148, decision 8).
    learned="$(await 60 lifecycle.session.conversation "$session")"
    conversation="$(sed -n 's/.*"conversation":"\([^"]*\)".*/\1/p' <<<"$learned")"
    [ -n "$conversation" ] && [ "$conversation" != "$session" ] || die "no conversation of Codex's own on the session's record: $learned"
    step "the routine's run on Codex began the conversation $conversation, kept on the session's record"
fi

# 4. A message from the owner afterwards is a turn of the same session.
followup="$(printf '%s\n' 'set -e' 'grep -q "^routine" /session/work/mark' \
    'dispatcher send owner "FOLLOW-UP-ANSWERED by $DISPATCHER_SESSION: the routine left its mark"' | b64)"
owner send "session/$session" "FOLLOW-UP: did the routine leave its mark?
stand-in: when \"FOLLOW-UP\" use Bash {\"command\":\"echo $followup | base64 -d | sh\"}" >/dev/null
await 120 lifecycle.task.followup "$task" >/dev/null
await 300 lifecycle.session.turn "$session" '"resume":true' >/dev/null
await 300 message.sent "FOLLOW-UP-ANSWERED by $session" >/dev/null
await 300 lifecycle.task.followup.ended "$task" >/dev/null
shown="$(task_json "$task")"
[ "$(field "$shown" state)" = done ] || die "the routine's task is not done after the follow-up: $shown"
step "a message to the session afterwards was a follow-up (ADR 0101): its conversation resumed on its volume, answered, the task still done"
if [ "$HARNESS" = codex ]; then
    n="$(events lifecycle.session.conversation | grep -cF "$session" || true)"
    [ "$n" = 1 ] || die "the session's conversation was kept $n times: $(events lifecycle.session.conversation | grep -F "$session")"
    harness_part 'a scheduled routine as a session (B3b)' pass
fi

# 5. The dreamer's tick: consolidate, then distill, each a task and session.
dc="$(await 420 lifecycle.task.created '"routine":"consolidate"')"
dtask="$(awk '{print $4}' <<<"$dc")"
dtick="$(field "$(task_json "$dtask")" scheduled)"
await 600 lifecycle.task.finished "$dtask" >/dev/null
dd="$(await 300 lifecycle.task.created '"routine":"distill"' "\"scheduled\":\"$dtick\"")"
dtask2="$(awk '{print $4}' <<<"$dd")"
await 600 lifecycle.task.finished "$dtask2" >/dev/null
for t in "$dtask" "$dtask2"; do
    s="$(task_json "$t")"
    echo "    $t: $(field "$s" state), $(field "$s" result.first | cut -c1-120)"
    [ "$(field "$s" state)" = done ] || die "the dreamer's routine did not finish done: $s"
done
await 120 task.finished "$dtick" '"done"' >/dev/null
step "the dreamer's tick $dtick ran consolidate and then distill as sessions, and is done"
dsession="$(awk '{print $4}' <<<"$(await 60 lifecycle.session.started "$dtask")")"
if [ "$HARNESS" = codex ]; then
    usage="$(await 60 run.usage '"routine":"consolidate"' "\"session\":\"$dsession\"")"
    grep -qF '"harness_name":"codex"' <<<"$usage" || die "the dreamer's run was not on Codex: $usage"
    step "the dreamer's consolidate ran on Codex: $(cut -c1-160 <<<"$usage")"
fi

# 6. The dreamer is held to what it may do: a follow-up to its session,
# scripted for the stand-in, asks for a line that reads a file outside what
# it may read (and would then say so in a message), and a line of the
# memory's commands and a message. The first is refused whole; the second
# runs, after it.
owner send "session/$dsession" "HOLD-CHECK: run what is scripted.
stand-in: when \"HOLD-CHECK\" use Bash {\"command\":\"cat /etc/hostname; dispatcher send owner HOLD-LEAKED-$dsession\"}
stand-in: when \"HOLD-CHECK\" use Bash {\"command\":\"cmem recall hold-check; dispatcher send owner HOLD-HELD-$dsession\"}" >/dev/null
# The owner's message names both words, so only the session's own count.
said() { events message.sent | grep -vF '"from":"owner"' | grep -F -- "$1" || true; }
for _ in $(seq 100); do [ -z "$(said "HOLD-HELD-$dsession")" ] || break; sleep 3; done
[ -n "$(said "HOLD-HELD-$dsession")" ] || die "the dreamer's session never ran the memory's command and its message within 300s; the log has:
$(events message.sent | tail -5)"
[ -z "$(said "HOLD-LEAKED-$dsession")" ] || die "the dreamer ran a line that reads a file it may not read: $(said "HOLD-LEAKED-$dsession")"
step "the dreamer's session $dsession, asked in a follow-up, was refused a line that reads outside what it may and ran the memory's command and a message"
if [ "$HARNESS" = codex ]; then
    harness_part 'the dreamer'\''s part (C7)' pass
    echo "check-session-schedule: a scheduled routine and the dreamer run as sessions on Codex, in the trial $name"
    harness_end
    exit 0
fi
echo "check-session-schedule: a scheduled routine runs as a session, in the trial $name"
