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
# With HARNESS=codex (ADR 0148, slices B3a and B3b), in parts: the
# session on a Codex tier of the trial, its Codex asking the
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
#
# And Codex's own subagents at a turn's end (ADR 0182),
# of both forms: a second agent on a model the release's list puts on
# multi_agent v2, whose session is sent a case a message. Held: one still
# working (the turn goes on, waits for it and ends with its work done), one
# started again with followup_task, one a finished subagent started, one
# forked with the conversation. Not held: one that finished, failed, was
# interrupted, or was only written to once finished. One left working at
# the second Stop is given up, on record, and is not said to run in the
# next turn. The first agent's session then does the same for v1.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_side claude codex

cd "$(dirname "$0")/.."
die() { echo "check-session-runner: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-session-runner.sh CONTEXT"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an image with the harness"
step() { echo "ok: $*"; }

values="$(mktemp)"
if [ "$HARNESS" = codex ]; then
    # The trial's Codex tier, of the stand-in's model.
    cat > "$values" <<'YAML'
tiers:
  work-codex: {model: gpt-5.6-luna, effort: low, harness: codex}
  work-codex-v2: {model: gpt-6.3-astra, effort: low, harness: codex}
agents:
  - name: worker
    lifecycle: sessions
    tools: all
    models: [work-codex]
  - name: worker2
    lifecycle: sessions
    tools: all
    models: [work-codex-v2]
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
"${kube[@]}" get pod "$pod" -o 'jsonpath={.spec.volumes[*].persistentVolumeClaim.claimName}' | grepq -F "session-$session" ||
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
    events lifecycle.session.turn | grep -F "$session" | tail -1 | grepq -F '"resume":true' || fail_part "the turn the command's exit woke did not resume the conversation"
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

    # A case of a session's: a message whose lines the stand-in follows for
    # that turn, and what the gate's records say of it once the turn is
    # over. The lines are the message's alone (`when "CASE" use ...`), so
    # that every case is a turn of one conversation.
    gated() {  # SESSION TYPE: how many such records it has
        count "lifecycle.session.gate.$1" "$2"
    }
    case_turn() {  # SESSION CASE LINES...: sends it, and waits until its turn has ended
        local s="$1" name="$2" body="Case $2." idle line; shift 2
        for line in "$@"; do body="$body
stand-in: when \"Case $name.\" use $line"; done
        idle="$(count lifecycle.session.idle "$s")"
        refused_before="$(gated refused "$s")" ended_before="$(gated ended "$s")" left_before="$(gated left "$s")"
        owner send "session/$s" "$body" >/dev/null
        for _ in $(seq 120); do [ "$(count lifecycle.session.idle "$s")" -gt "$idle" ] && break; sleep 2; done
        [ "$(count lifecycle.session.idle "$s")" -gt "$idle" ] || fail_part "case $name: its turn did not end"
    }
    # CASE HELD ENDED NAME [AGENTS]: the gate refused the turn's end HELD
    # times and gave up ENDED times, naming NAME each time and AGENTS
    # subagents in all (1), and left nothing as it was.
    gate_said() {
        local held ended left type said
        held=$(($(gated refused "$gs") - refused_before)) ended=$(($(gated ended "$gs") - ended_before)) left=$(($(gated left "$gs") - left_before))
        [ "$held" = "$2" ] && [ "$ended" = "$3" ] && [ "$left" = 0 ] ||
            fail_part "case $1: the turn's end was refused $held times (want $2), given up $ended (want $3) and let go $left (want 0): $(events lifecycle.session.gate.refused | grep -F "$gs" | tail -1)"
        for type in $([ "$2" = 0 ] || echo refused) $([ "$3" = 0 ] || echo ended); do
            said="$(events "lifecycle.session.gate.$type" | grep -F "$gs" | tail -1)"
            grepq -F "$4" <<<"$said" && [ "$(grep -o 'a subagent still working' <<<"$said" | wc -l)" = "${5:-1}" ] ||
                fail_part "case $1: the record gate.$type does not name $4 and ${5:-1} subagents: $said"
        done
    }
    spawn() {  # NAME FORK LINES...: spawn_agent of v2's
        python3 -I -c 'import json, sys
print("collaboration__spawn_agent " + json.dumps({"task_name": sys.argv[1], "fork_turns": sys.argv[2], "message": "\n".join(["Do it."] + ["stand-in: " + l for l in sys.argv[3:]])}))' "$@"
    }
    # Codex's shell gives a command back after ten seconds, and leaves it
    # running: one a turn waits for is shorter.
    slow() { python3 -I -c 'import json, sys; print("use Bash " + json.dumps({"command": "sleep %s; echo done > /session/work/%s" % (sys.argv[1], sys.argv[2])}))' "$1" "$2"; }
    wait_agent='collaboration__wait_agent {"timeout_ms": 90000}'
    # INPUT COMMAND...: what COMMAND says in the pod of the session of the
    # cases, with the file INPUT, and its code. The pod ends 20 seconds after
    # a turn, and what the check asks in between can take longer: a session
    # with none is woken by a message, and a command that did not get to its
    # end (its code is said last) is run again.
    in_pod() {
        local input="$1" pod out idle try; shift
        for try in 1 2 3; do
            idle=""
            pod="$(running_pod)"
            if [ -z "$pod" ]; then
                idle="$(count lifecycle.session.idle "$gs")"
                owner send "session/$gs" 'Are you there?' >/dev/null
                for _ in $(seq 60); do pod="$(running_pod)"; [ -n "$pod" ] && break; sleep 2; done
            fi
            out="$("${kube[@]}" exec -i "$pod" -- sh -c '"$@"; echo "code $?"' sh "$@" <"$input" 2>&1 || true)"
            # The turn that woke it is over before the next case's begins.
            if [ -n "$idle" ]; then
                for _ in $(seq 60); do [ "$(count lifecycle.session.idle "$gs")" -gt "$idle" ] && break; sleep 2; done
            fi
            case "$(tail -1 <<<"$out")" in
            "code "*) sed '$d' <<<"$out"; return "$(sed -n '$s/^code //p' <<<"$out")" ;;
            esac
        done
        echo "not looked at, in $try tries: $out"
        return 1
    }
    running_pod() { "${kube[@]}" get pods -l "session=$gs,trial=$name" --field-selector=status.phase=Running -o 'jsonpath={.items[*].metadata.name}' | cut -d' ' -f1; }
    # What happened is shown too, not only what the gate said: CASE LINE...,
    # what this very turn and its subagents did by Codex's own files, as
    # scripts/codex-turn.py tells it; and the turn did not fail.
    showed() {
        local case="$1" said; shift
        events lifecycle.session.idle | grep -F "$gs" | tail -1 | grep -vqF '"failed":true' || fail_part "case $case: the session's own turn failed"
        said="$(in_pod scripts/codex-turn.py python3 -I - /session/codex/sessions "$case" "$@")" ||
            fail_part "case $case: what happened is not what the case is of: $said"
    }
    # CASE STATE: the work the case's command leaves is done, or absent. A
    # file that could not be looked for is neither.
    work_is() {
        local state
        state="$(in_pod /dev/null sh -c 'cd /session/work && if [ -e "$1" ]; then cat "$1"; else echo absent; fi' sh "$1")" || true
        [ "$state" = "$2" ] || fail_part "case $1: the subagent's work is not $2: $state"
    }

    part='a subagent still working at the end of a turn refused, multi_agent v2 (ADR 0182)'
    before="$(events lifecycle.session.started | awk '{print $4}' | sort -u)"
    # The Stop's refusal is a message in the conversation, whose own line
    # has the session wait for what runs.
    owner send worker2 'Begin.
stand-in: when "still working: /root/kept" use '"$wait_agent" >/dev/null
    gs="$(new_session)"
    volume "$gs"
    await lifecycle.session.idle "$gs" >/dev/null
    # What is to be at work at the Stop has the time to get to it; a command
    # that is then ended is answered so, or cut, or not answered.
    ended='exec|exec-aborted|exec-unanswered'
    first='Bash {"command": "sleep 2"}'
    case_turn "$gs" kept "$(spawn kept none "$(slow 8 kept)")" "$first"
    gate_said kept 1 0 /root/kept
    showed kept 'root spawn_agent>/root/kept exec refused wait_agent complete' '/root/kept began exec stop stopped complete'
    work_is kept done
    step "v2: a turn whose subagent still worked was refused its end, waited for it, and ended with its work done"
    case_turn "$gs" finished "$(spawn finished none)" "$wait_agent"
    gate_said finished 0 0
    showed finished 'root spawn_agent>/root/finished wait_agent complete' '/root/finished began complete'
    case_turn "$gs" failed "$(spawn failed none fail)" "$wait_agent"
    gate_said failed 0 0
    # A failure wakes the wait it comes in, and not one begun after it.
    showed failed 'root spawn_agent>/root/failed wait_agent|wait_agent-late complete' '/root/failed began failed'
    case_turn "$gs" interrupted "$(spawn interrupted none 'use clock__sleep {"duration_ms": 60000}')" 'Bash {"command": "sleep 3"}' 'collaboration__interrupt_agent {"target": "/root/interrupted"}'
    gate_said interrupted 0 0
    showed interrupted 'root spawn_agent>/root/interrupted exec interrupt_agent>/root/interrupted complete' '/root/interrupted began sleep-aborted aborted'
    case_turn "$gs" written "$(spawn written none)" "$wait_agent" 'collaboration__send_message {"target": "/root/written", "message": "x"}'
    gate_said written 0 0
    showed written 'root spawn_agent>/root/written wait_agent send_message>/root/written complete' '/root/written began complete'
    step "v2: a turn whose subagent finished, failed, was interrupted, or was only written to once finished ended at once"
    case_turn "$gs" left "$(spawn left none "$(slow 60 left)")" "$first"
    gate_said left 1 1 /root/left
    showed left 'root spawn_agent>/root/left exec refused complete' "/root/left began $ended stop stopped ..."
    work_is left absent
    case_turn "$gs" after 'Bash {"command": "true"}'
    gate_said after 0 0
    showed after 'root exec complete'
    step "v2: one left working at the second Stop was given up, on record, and the next turn's end was not refused for it"
    case_turn "$gs" again "$(spawn again none)" "$wait_agent" \
        "$(python3 -I -c 'import json; print("collaboration__followup_task " + json.dumps({"target": "/root/again", "message": "More.\nstand-in: use Bash {\"command\": \"sleep 60\"}"}))')" "$first"
    gate_said again 1 1 /root/again
    showed again 'root spawn_agent>/root/again wait_agent followup_task>/root/again exec refused complete' "/root/again began complete began $ended stop stopped ..."
    case_turn "$gs" outer "$(spawn outer none "use $(spawn inner none "$(slow 60 inner)")")" "$wait_agent" "$first"
    gate_said outer 1 1 /root/outer/inner
    showed outer 'root spawn_agent>/root/outer wait_agent exec refused complete' '/root/outer began spawn_agent>/root/outer/inner complete stop stopped' "/root/outer/inner began $ended stop stopped ..."
    work_is inner absent
    case_turn "$gs" forked "$(spawn forked all 'use clock__sleep {"duration_ms": 60000}')" "$first"
    gate_said forked 1 1 /root/forked
    showed forked 'root spawn_agent>/root/forked exec refused complete' '/root/forked forked began sleep-aborted|sleep-unanswered stop stopped ...'
    case_turn "$gs" shell "$(spawn shell none 'use exec_command {"cmd":"sleep 600","yield_time_ms":500}')" "$wait_agent"
    gate_said shell 1 1 'sleep 600' 0
    showed shell 'root spawn_agent>/root/shell wait_agent refused complete' '/root/shell began exec complete stop stopped'
    case_turn "$gs" slept 'clock__sleep {"duration_ms": 3000}'
    gate_said slept 0 0
    showed slept 'root sleep complete'
    step "v2: refused for a finished subagent started again by followup_task, for a finished one's own, and for one forked with the conversation that waited on the clock, and for a command a finished one left running; clock.sleep ends within its turn"
    harness_part "$part" pass

    part='a subagent still working at the end of a turn refused, multi_agent v1 (B3b)'
    gs="$session"
    case_turn "$gs" old 'multi_agent_v1__spawn_agent {"message": "Do it.\nstand-in: use Bash {\"command\": \"sleep 60\"}"}' "$first"
    gate_said old 1 1 'a subagent still working'
    showed old 'root exec spawn_agent exec refused complete' "- began $ended stop stopped ..."
    case_turn "$gs" closed 'exec {"input": "const a = await tools.multi_agent_v1__spawn_agent({message: \"Do it.\\nstand-in: use Bash {\\\"command\\\": \\\"sleep 60\\\"}\"}); await new Promise((r) => setTimeout(r, 3000)); text(JSON.stringify(await tools.multi_agent_v1__close_agent({target: a.agent_id})));"}'
    gate_said closed 0 0
    showed closed 'root exec spawn_agent close_agent complete' '- began exec-aborted aborted'
    step "v1: a turn whose subagent still worked was refused its end, and given up at the second Stop; one closed at work was not said to run"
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
    for _ in $(seq 150); do events lifecycle.session.revived | grepq -F "$cut" && break; sleep 2; done
    events lifecycle.session.revived | grepq -F "$cut" || fail_part "the dispatcher did not wake the session whose turn was cut"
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
for _ in $(seq 60); do events lifecycle.session.turn | grep -F "$session" | grepq -F '"resume":true' && break; sleep 2; done
events lifecycle.session.turn | grep -F "$session" | grepq -F '"resume":true' || die "the new pod did not resume the conversation"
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
