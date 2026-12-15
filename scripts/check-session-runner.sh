#!/usr/bin/env bash
# A lifecycle session in a pod of its own on a volume of its own (ADR
# 0099), end to end with a real harness and no model: a
# trial with a proxy of its own in front of the stand-in (ADR 0068), whose
# answers the task's brief scripts.
#
# Tried: the owner's message to an agent whose entry says lifecycle:
# sessions makes a task; its session gets a volume and a pod made from the
# agent's CronJob with the supervisor first; the harness begins the
# conversation under the session's id; a registered command (dispatcher run)
# holds the pod; a background shell left at the turn's end is refused once
# and ended at the second stop, on record; the command's exit wakes the
# session in the same pod; the pod ends after the grace and the session is
# hot; a message to the session then starts a new pod on the same volume,
# which resumes the conversation, answers, and goes hot again.
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-session-runner.sh CONTEXT    stands the trial up, checks, leaves it up
#   scripts/trial.sh CONTEXT down                                     afterwards
#
# TRIAL_AGENT_BASE is an image with the harness. Nothing is asked of a model.
# A trial's dispatcher may make no volumes until the installation gives it
# the right (sandbox.yaml): the trial says its volumes are made elsewhere,
# and this check makes each session's, as the one running it may.
#
# With HARNESS=codex (ADR 0148, slice B3a), in parts: the session on a
# Codex tier of the trial (harness.trying lets the trial start a task's
# session on Codex before slice B3b has finished it), its Codex asking the
# stand-in through the trial's proxy and meter (slice A5). Its first turn
# begins a conversation whose id Codex chooses, kept on the session's
# record as Codex names it; a registered command holds the pod and its exit
# wakes the session there, a turn that resumes that conversation; a
# message after the pod ended starts another, which resumes it, by the id
# kept, and answers; a second task's first turn, whose every answer the
# stand-in cuts, is recorded failed and cut, and the dispatcher wakes the
# session again, whose next turn goes on. A command Codex leaves running at
# the turn's end (an exec_command that yields, `sleep 600`) is refused at
# the turn's Stop and ended at the second, on record, as on the first
# harness (the gate, slice B3b).
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_side claude codex

cd "$(dirname "$0")/.."
die() { echo "check-session-runner: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-session-runner.sh CONTEXT"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an image with the harness"
step() { echo "ok: $*"; }

values="$(mktemp)"
if [ "$HARNESS" = codex ]; then
    # The trial's Codex tier, of the stand-in's model; a task's session on
    # it is tried here before the list lets one start (harness.trying).
    cat > "$values" <<'YAML'
tiers:
  work-codex: {model: gpt-5.6-luna, effort: low, harness: codex}
harness:
  trying: [task-session]
agents:
  - name: worker
    lifecycle: sessions
    tools: all
    models: [work-codex]
YAML
else
    cat > "$values" <<'YAML'
agents:
  - name: worker
    lifecycle: sessions
    tools: all
    models: [claude-haiku-5-5]
YAML
fi
cat >> "$values" <<'YAML'
sessions:
  grace: 20s
  volume: {size: 1Gi, madeElsewhere: true}
  resources:
    requests: {memory: 256Mi, cpu: 50m}
    limits: {memory: 1Gi}
dispatcher:
  maxRunning: 3
YAML
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
rm -f "$values"
name="$(scripts/trial.sh "$context" name)"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")

owner() { scripts/trial.sh "$context" deploy dispatch "$@"; }
events() { owner log --type "$1" --last 200; }
await() {  # TYPE WORDS... : the latest event of the type with every one of the words
    local type="$1" out; shift
    for _ in $(seq 90); do
        out="$(events "$type" 2>/dev/null || true)"
        for w in "$@"; do out="$(grep -F -- "$w" <<<"$out" || true)"; done
        [ -z "$out" ] || { tail -1 <<<"$out"; return 0; }
        sleep 2
    done
    die "no $type with $* came; the log has:
$(owner log --last 40 | cut -c1-300)"
}
count() { events "$1" | grep -F -- "$2" | grep -cF -- "${3:-}" || true; }

# The owner's message to the agent: a task, whose brief scripts the
# stand-in: a command registered to run beside the session, then a shell
# left in the background at the turn's end.
brief='Build it.
stand-in: use Bash {"command":"echo begun > /session/work/mark && dispatcher run --detach --timeout 2m -- sh -c \"sleep 25; echo built; exit 3\""}'
# The shell left behind at the turn's end, in the form each harness has
# one: the first's in the background; Codex's an exec_command that yields
# (Codex leaves it running past the turn's end; slice B3b).
if [ "$HARNESS" = codex ]; then
    brief="$brief"'
stand-in: use exec_command {"cmd":"sleep 600","yield_time_ms":500}'
else
    brief="$brief"'
stand-in: use Bash {"command":"sleep 600","run_in_background":true}'
fi
before="$(events lifecycle.session.started | awk '{print $4}' | sort -u)"
owner send worker "$brief" >/dev/null
# The session the message made: one not there before (a trial up again
# keeps its log).
new_session() {
    local s
    for _ in $(seq 90); do
        s="$(events lifecycle.session.started | awk '{print $4}' | sort -u | comm -13 <(printf '%s\n' "$before") - | head -1)"
        [ -n "$s" ] && { echo "$s"; return 0; }
        sleep 2
    done
    die "no session started; the log has:
$(owner log --last 40 | cut -c1-300)"
}
session="$(new_session)"
step "the message made a task, and its session $session"

# Its volume, made here as the trial says.
volume() {
    "${kube[@]}" apply -f - >/dev/null <<YAML
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: session-$1
  labels: {trial: "$name"}
spec:
  accessModes: ["ReadWriteOnce"]
  resources: {requests: {storage: 1Gi}}
YAML
}
volume "$session"
await lifecycle.session.pod "$session" >/dev/null
pod="$("${kube[@]}" get pods -l "session=$session,trial=$name" -o 'jsonpath={.items[0].metadata.name}')"
cmd="$("${kube[@]}" get pod "$pod" -o 'jsonpath={.spec.containers[0].command}')"
grep -qF 'supervise' <<<"$cmd" || die "the session's pod does not run the supervisor first: $cmd"
"${kube[@]}" get pod "$pod" -o 'jsonpath={.spec.volumes[*].persistentVolumeClaim.claimName}' | grep -qF "session-$session" ||
    die "the session's pod does not mount its volume"
step "its pod $pod runs the supervisor on the volume session-$session"

if [ "$HARNESS" = codex ]; then
    part='start, resume in a new pod, the id learned and kept, a registered command (B3a)'
    fail_part() { harness_part "$part" fail "$1"; die "$1"; }
    turn="$(await lifecycle.session.turn "$session")"
    grep -qF '"resume":true' <<<"$turn" && fail_part "the first turn resumed a conversation: $turn"
    learned="$(await lifecycle.session.conversation "$session")"
    conversation="$(sed -n 's/.*"conversation":"\([^"]*\)".*/\1/p' <<<"$learned")"
    [ -n "$conversation" ] && [ "$conversation" != "$session" ] || fail_part "no conversation of Codex's own kept on the session's record: $learned"
    await lifecycle.session.command.registered "$session" >/dev/null
    step "Codex began the conversation $conversation, kept on the session's record, and registered a command (dispatcher run)"
    gate='a background process at the end of a turn refused (B3b)'
    await lifecycle.session.gate.refused "$session" 'sleep 600' >/dev/null
    await lifecycle.session.gate.ended "$session" 'sleep 600' >/dev/null
    sleep 5
    [ "$(count lifecycle.session.gate.refused "$session")" = 1 ] ||
        { harness_part "$gate" fail "refused more than once"; die "the gate refused more than once: what it ended left something behind"; }
    step "a command Codex left running at the turn's end was refused at its Stop, and ended at the second"
    harness_part "$gate" pass
    await lifecycle.session.held "$session" >/dev/null
    exited="$(await lifecycle.session.command.exited "$session")"
    grep -qF '"code":3' <<<"$exited" || fail_part "the command's exit is not on record with its code: $exited"
    for _ in $(seq 30); do [ "$(count lifecycle.session.turn "$session")" -ge 2 ] && break; sleep 2; done
    [ "$(count lifecycle.session.turn "$session")" -ge 2 ] || fail_part "the command's exit did not wake the session"
    [ "$(count lifecycle.session.pod "$session")" = 1 ] || fail_part "the command's exit started another pod"
    events lifecycle.session.turn | grep -F "$session" | tail -1 | grep -qF '"resume":true' || fail_part "the turn the command's exit woke did not resume the conversation"
    step "the command's exit (code 3) woke the session in the same pod, which resumed the conversation"
    await lifecycle.session.hot "$session" 'within the grace' >/dev/null
    for _ in $(seq 30); do
        phase="$("${kube[@]}" get pod "$pod" -o 'jsonpath={.status.phase}' 2>/dev/null || echo gone)"
        [ "$phase" = Succeeded ] || [ "$phase" = gone ] && break
        sleep 2
    done
    [ "$phase" = Succeeded ] || [ "$phase" = gone ] || fail_part "the pod did not end after the grace: $phase"
    step "the pod ended after the grace and the session is hot"
    sent="$(owner send "session/$session" 'Are you there?')"
    for _ in $(seq 60); do [ "$(count lifecycle.session.pod "$session")" -ge 2 ] && break; sleep 2; done
    [ "$(count lifecycle.session.pod "$session")" -ge 2 ] || fail_part "the message did not start a pod for the session"
    for _ in $(seq 60); do [ "$(count lifecycle.session.turn "$session" '"resume":true')" -ge 2 ] && break; sleep 2; done
    [ "$(count lifecycle.session.turn "$session" '"resume":true')" -ge 2 ] || fail_part "the new pod did not resume the conversation"
    id="$(sed -n 's/^\([0-9]\{4\}-[0-9]\{4\}-[0-9a-f]*\).*/\1/p' <<<"$sent" | head -1)"
    [ -z "$id" ] || await message.sent "\"answers\":\"$id\"" >/dev/null
    [ "$(count lifecycle.session.conversation "$session")" = 1 ] || fail_part "the session's conversation was kept more than once: $(events lifecycle.session.conversation | grep -F "$session")"
    for _ in $(seq 60); do [ "$(count lifecycle.session.hot "$session")" -ge 2 ] && break; sleep 2; done
    [ "$(count lifecycle.session.hot "$session")" -ge 2 ] || fail_part "the session did not go hot again"
    step "a message woke it in a new pod, which resumed the conversation $conversation by the id kept, answered, and went hot again"
    harness_part "$part" pass

    part='a turn the stand-in fails, recorded as cut and woken again (B3a)'
    before="$(events lifecycle.session.started | awk '{print $4}' | sort -u)"
    owner send worker 'Try it.
stand-in: cut 6' >/dev/null
    cut="$(new_session)"
    volume "$cut"
    failed="$(await lifecycle.session.idle "$cut" '"failed":true')"
    grep -qF '"cut":true' <<<"$failed" || fail_part "the turn the stand-in cut is not recorded as cut: $failed"
    grep -qF '"limited":true' <<<"$failed" && fail_part "the turn the stand-in cut is recorded as refused for the plan's limit: $failed"
    step "the first turn of session $cut, every answer of which the stand-in cut, is recorded failed and cut"
    for _ in $(seq 150); do events lifecycle.session.revived | grep -qF "$cut" && break; sleep 2; done
    events lifecycle.session.revived | grep -qF "$cut" || fail_part "the dispatcher did not wake the session whose turn was cut"
    for _ in $(seq 90); do events lifecycle.session.idle | grep -F "$cut" | tail -1 | grep -vqF '"failed":true' && break; sleep 2; done
    events lifecycle.session.idle | grep -F "$cut" | tail -1 | grep -vqF '"failed":true' || fail_part "the turn after the wake did not end well"
    step "the dispatcher woke it again, and its next turn went on"
    harness_part "$part" pass
    echo "a lifecycle session on Codex lived apart from its pods, in the trial $name. Take it down with: scripts/trial.sh $context down"
    harness_end
    exit 0
fi

turn="$(await lifecycle.session.turn "$session")"
grep -qF '"resume":true' <<<"$turn" && die "the first turn resumed a conversation: $turn"
await lifecycle.session.command.registered "$session" >/dev/null
step "the harness began the conversation, and registered a command (dispatcher run)"

await lifecycle.session.gate.refused "$session" 'sleep 600' >/dev/null
await lifecycle.session.gate.ended "$session" 'sleep 600' >/dev/null
sleep 5
[ "$(count lifecycle.session.gate.refused "$session")" = 1 ] ||
    die "the gate refused more than once: what it ended left something behind"
step "a shell left in the background was refused at the turn's end, and ended at the second stop"

await lifecycle.session.held "$session" >/dev/null
step "the pod is held while the command runs"
exited="$(await lifecycle.session.command.exited "$session")"
grep -qF '"code":3' <<<"$exited" || die "the command's exit is not on record with its code: $exited"
for _ in $(seq 30); do [ "$(count lifecycle.session.turn "$session")" -ge 2 ] && break; sleep 2; done
[ "$(count lifecycle.session.turn "$session")" -ge 2 ] || die "the command's exit did not wake the session"
[ "$(count lifecycle.session.pod "$session")" = 1 ] || die "the command's exit started another pod"
step "the command's exit (code 3) woke the session in the same pod"

hot="$(await lifecycle.session.hot "$session" 'within the grace')"
for _ in $(seq 30); do
    phase="$("${kube[@]}" get pod "$pod" -o 'jsonpath={.status.phase}' 2>/dev/null || echo gone)"
    [ "$phase" = Succeeded ] || [ "$phase" = gone ] && break
    sleep 2
done
[ "$phase" = Succeeded ] || [ "$phase" = gone ] || die "the pod did not end after the grace: $phase"
step "the pod ended after the grace and the session is hot"

# A message to the session wakes it in a new pod, on the same volume.
sent="$(owner send "session/$session" 'Are you there?')"
for _ in $(seq 60); do [ "$(count lifecycle.session.pod "$session")" -ge 2 ] && break; sleep 2; done
[ "$(count lifecycle.session.pod "$session")" -ge 2 ] || die "the message did not start a pod for the session"
for _ in $(seq 60); do events lifecycle.session.turn | grep -F "$session" | grep -qF '"resume":true' && break; sleep 2; done
events lifecycle.session.turn | grep -F "$session" | grep -qF '"resume":true' || die "the new pod did not resume the conversation"
step "a message woke it in a new pod, which resumed the conversation"
id="$(sed -n 's/^\([0-9]\{4\}-[0-9]\{4\}-[0-9a-f]*\).*/\1/p' <<<"$sent" | head -1)"
if [ -n "$id" ]; then
    await message.sent "\"answers\":\"$id\"" >/dev/null
    step "and answered the owner's message"
fi
for _ in $(seq 60); do [ "$(count lifecycle.session.hot "$session")" -ge 2 ] && break; sleep 2; done
[ "$(count lifecycle.session.hot "$session")" -ge 2 ] || die "the session did not go hot again"
step "and went hot again after the grace"
echo "a lifecycle session lived apart from its pods, in the trial $name. Take it down with: scripts/trial.sh $context down"
