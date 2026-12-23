#!/usr/bin/env bash
# A session that does not hear is noticed (ADR
# 0075), end to end in a trial with a
# real harness and no model: a standing agent's pod with one session, in
# front of the stand-in for the model's API (ADR 0068).
#
#   1. the session's listener is ended by its process id: the session is
#      shown as idle, not listening; a message to it says so, the pod's
#      watcher types a line into its window, the turn's hook takes the
#      message, and the session listens again;
#   2. the same with a client looking at the window: nothing is typed, the
#      message says why, its sender is told after the time set
#      (dispatcher.messages.waitNotice, a minute here), and once the client
#      has gone the line is typed;
#   3. the same with a line left half typed in the window: nothing is typed
#      until the line is cleared;
#   5. the pod is killed with sessions at work (ADR 0161): one in
#      a turn, one idle with a command in the background, and one in a turn
#      whose directory is then gone; and the session above, idle. The two
#      at work that open again each take the dispatcher's note in a turn,
#      the idle one is given none, and the owner is told of the one that
#      cannot open, by name (last, after part 4 where it is asked for);
#   4. with CHECK_EXPIRY=1: a client of the pod goes on showing a token
#      after it has expired; the dispatcher records it once, `dispatch
#      status` and `peers` show it, a message to the session says it, and
#      when the client stops that is recorded. A pod's token lasts ten
#      minutes at the least, so this part waits about twelve.
#
#   TRIAL_AGENT_BASE=IMAGE [CHECK_EXPIRY=1] scripts/check-unheard.sh CONTEXT   stands the trial up, checks, leaves it up
#   scripts/trial.sh CONTEXT down                                              afterwards
#
# TRIAL_AGENT_BASE is an image with the harness, the installation's warm
# image for one. Nothing is asked of a model and nothing is spent.
#
# With HARNESS=codex (M8; ADR 0148, decision 7, slice C2) the desk's entry
# names a Codex tier, released from auto mode for it, and its session is
# Codex's TUI. No hook of Codex's waits, so it never has a listener: peers
# shows it idle and not listening from its first turn's end, and the line
# the pod's watcher queues in Codex (ADR 0180) is its wake, at once (part
# 1, with no listener to end), with a client at its window and a line half
# typed there too, which stays. Parts 2 and 3 are then as above for where
# Codex starts no turn by itself, after a turn that was stopped: the
# client at its window, and the half-typed line, which the watcher tells
# from Codex's empty prompt by asking the harness seam.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_side claude codex

cd "$(dirname "$0")/.."
die() { echo "check-unheard: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-unheard.sh CONTEXT"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an image with the harness"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
step() { echo "ok: $*"; }
has() { grep -qF -- "$2" <<<"$1" || die "expected \"$2\" in:
$1"; }

values="$(mktemp)"
# What peers says of an idle session that hears: Codex's never does.
quiet="not listening"
[ "$HARNESS" != codex ] || quiet=""
if [ "$HARNESS" = codex ]; then
    cat > "$values" <<'YAML'
tiers:
  work-codex: {model: gpt-5.6-luna, effort: low, harness: codex}
agents:
  - name: desk
    interactive: true
    model: work-codex
    permissionModeFor: {work-codex: bypassPermissions}
    storage: 1Gi
    resources:
      requests: {cpu: 100m, memory: 256Mi}
      limits: {memory: 768Mi}
dispatcher:
  messages:
    waitNotice: 1m
YAML
else
    cat > "$values" <<'YAML'
agents:
  - name: desk
    interactive: true
    model: claude-haiku-5-5
    storage: 1Gi
    resources:
      requests: {cpu: 100m, memory: 256Mi}
      # Part 5 runs four harnesses at once.
      limits: {memory: 2Gi}
dispatcher:
  messages:
    waitNotice: 1m
YAML
fi
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
rm -f "$values"
pod="${pre}agent-desk-0"
if [ -n "${CHECK_EXPIRY:-}" ]; then
    # The pod's token for the dispatcher at its shortest life, ten minutes.
    "${kube[@]}" get statefulset "${pre}agent-desk" -o json | python3 -c '
import json, sys
o = json.load(sys.stdin)
changed = False
for v in o["spec"]["template"]["spec"]["volumes"]:
    for s in v.get("projected", {}).get("sources", []):
        t = s.get("serviceAccountToken")
        if t and t.get("audience") == "dispatcher" and t.get("expirationSeconds") != 600:
            t["expirationSeconds"] = 600
            changed = True
for k in ("status",):
    o.pop(k, None)
for k in ("resourceVersion", "uid", "creationTimestamp", "generation", "managedFields"):
    o["metadata"].pop(k, None)
print(json.dumps(o) if changed else "")' > "$values.sts"
    if [ -s "$values.sts" ]; then
        "${kube[@]}" apply -f "$values.sts" >/dev/null
        "${kube[@]}" delete pod "$pod" --wait=true >/dev/null 2>&1 || true
    fi
    rm -f "$values.sts"
fi
for _ in $(seq 60); do "${kube[@]}" get pod "$pod" >/dev/null 2>&1 && break; sleep 2; done
"${kube[@]}" wait --for=condition=ready "pod/$pod" --timeout=300s >/dev/null
started="$(date +%s)"

in_pod() { "${kube[@]}" exec "$pod" -- sh -c "$1"; }
owner() { scripts/trial.sh "$context" deploy dispatch "$@"; }
for _ in $(seq 90); do in_pod 'test -e /tmp/agent-session-ready' 2>/dev/null && break; sleep 2; done
in_pod 'test -e /tmp/agent-session-ready' || die "the pod's sessions were not ready; its log: $("${kube[@]}" logs "$pod" --tail=20 2>&1)"
in_pod 'agent-open notes "$HOME/work"' >/dev/null

# What peers says of the session.
peer() { owner peers 2>/dev/null | grep -E '^desk/notes ' || true; }
await_peer() {  # WORDS [NOT-WORDS] [SECONDS]
    local line
    for _ in $(seq "${3:-60}"); do
        line="$(peer)"
        if grep -qF -- "$1" <<<"$line" && { [ -z "${2:-}" ] || ! grep -qF -- "$2" <<<"$line"; }; then echo "$line"; return 0; fi
        sleep 2
    done
    die "peers did not come to say \"$1\"${2:+ without \"$2\"} of desk/notes; it says: $(peer)
the watcher's log: $(in_pod 'tail -15 /tmp/agent-attend.log' 2>&1)"
}
# The session's id, and the ids of its listeners: the processes of the idle
# waiter that have the session's harness above them.
session() {
    if [ "$HARNESS" = codex ]; then
        # The pod's record of which conversation the name is in, which the
        # session's hook writes (the pod may run another session too).
        in_pod 'cat "$HOME/.config/agent/codex-sessions/notes"'
    else
        in_pod 'ls /tmp/agent-harness | grep -v -e "^attend" -e "\." | head -1'
    fi
}
listeners() {
    in_pod 'h="$(cut -d" " -f1 "/tmp/agent-harness/'"$1"'")"
for p in $(pgrep -f "dispatcher hook claude-code --wait"); do
    q="$p"
    while [ "${q:-0}" -gt 1 ]; do
        [ "$q" = "$h" ] && { echo "$p"; break; }
        q="$(awk "/^PPid:/ {print \$2}" "/proc/$q/status" 2>/dev/null)"
    done
done' | tr '\n' ' '
}
deafen() {  # ends the session's listeners by their ids, and waits until it shows
    local ids
    if [ "$HARNESS" = codex ]; then
        # Codex's session has none to end: no hook of its waits.
        ids="$(in_pod 'pgrep -f "dispatcher hook .*-[-]wait" || true' | tr '\n' ' ')"
        [ -z "${ids// /}" ] || die "a listener runs beside the Codex session ($ids)"
        await_peer "idle, not listening" >/dev/null
        return 0
    fi
    ids="$(listeners "$sid")"
    [ -n "${ids// /}" ] || die "the session has no listener to end; peers says: $(peer)"
    in_pod "kill $ids"
    await_peer "idle, not listening" >/dev/null
}
status_of() { owner message "$1" 2>/dev/null || true; }
await_message() {  # ID WORDS [SECONDS]
    local out
    for _ in $(seq "${3:-60}"); do
        out="$(status_of "$1")"
        grep -qF -- "$2" <<<"$out" && { echo "$out"; return 0; }
        sleep 2
    done
    die "message $1 did not come to say \"$2\":
$(status_of "$1")
the watcher's log: $(in_pod 'tail -15 /tmp/agent-attend.log' 2>&1)"
}
send() { owner send desk/notes "$1"; }   # prints: ID STATE: DETAIL

if [ "$HARNESS" = codex ]; then
    await_peer "idle, not listening" "" 90 >/dev/null
else
    await_peer "idle" "not listening" 90 >/dev/null
fi
sid="$(session)"
[ -n "$sid" ] || die "the pod has no record of the session's harness (/tmp/agent-harness)"
if [ "$HARNESS" = codex ]; then
    deafen
    step "the Codex session, idle after its first turn, has no listener: peers says idle, not listening"
else
    first="$(send 'Say ok.')"
    has "$first" " delivered"
    has "$first" "(wake)"
    await_peer "idle" "not listening" >/dev/null
    step "a session with its listener is woken by a message: ${first%% *}"

    # 1. Its listener ended by its id: shown, said, put right.
    deafen
    step "its listener, ended by its process id, is not put back by the harness: peers says idle, not listening"
fi
sent="$(send 'Say ok again.')"
id="${sent%% *}"
if ! grep -qF " delivered" <<<"$sent"; then
    has "$sent" "not listening"
    has "$sent" "watcher"
fi
if [ "$HARNESS" = codex ]; then
    out="$(await_message "$id" '"how":"wake"' 60)"
    has "$out" "not listening"
    has "$(in_pod 'cat /tmp/agent-attend.log')" "a line was queued there, which starts its turn"
    ! in_pod 'grep -q "a line was typed into its window" /tmp/agent-attend.log' || die "a line was typed too: $(in_pod 'tail -5 /tmp/agent-attend.log')"
    await_peer "idle, not listening" >/dev/null
    step "a message for it says it does not listen; the pod's watcher queued a line in Codex, which started its turn, whose hook took the message ($id)"
else
    out="$(await_message "$id" '"how":"prompt"' 60)"
    has "$out" "not listening"
    has "$(in_pod 'cat /tmp/agent-attend.log')" "a line was typed into its window"
    await_peer "idle" "not listening" >/dev/null
    [ -n "$(listeners "$sid" | tr -d ' ')" ] || die "the turn the line started left the session with no listener"
    step "a message for it says it does not listen; the pod's watcher typed a line into its window, the turn's hook took the message ($id), and the session listens again"
fi

# 2. A client looks at the window: nothing is typed, the sender is told.
tmux_pod='t() { "$(cat /tmp/agent-tmux)" -S "/tmp/tmux-$(id -u)/default" "$@"; }'
by=prompt
in_pod "$tmux_pod"'; t select-window -t main:=notes; "$(cat /tmp/agent-tmux)" -L person -f /dev/null new-session -d -x 120 -y 40 "$(cat /tmp/agent-tmux) -S /tmp/tmux-$(id -u)/default attach -t main"'
for _ in $(seq 30); do [ -n "$(in_pod "$tmux_pod"'; t list-clients' 2>/dev/null)" ] && break; sleep 1; done
window() { in_pod "$tmux_pod"'; t capture-pane -p -t main:=notes' 2>/dev/null | grep -v '^ *$' | tail -n "${1:-15}"; }
if [ "$HARNESS" = codex ]; then
    # On Codex a person at the window and a line half typed there hold
    # nothing back (ADR 0180): the queued line starts the turn, and the
    # half-typed one stays.
    by=wake
    in_pod "$tmux_pod"'; t send-keys -t main:=notes -l "half a line a person left"'
    sent="$(send 'Say ok with a person there.')"
    id="${sent%% *}"
    await_message "$id" '"how":"wake"' 60 >/dev/null
    await_peer "idle" >/dev/null
    has "$(window)" "half a line a person left"
    [ "$(grep -cF "message.delivered" <<<"$(status_of "$id")")" = 1 ] || die "not handed over once: $(status_of "$id")"
    step "with a client at its window and a line half typed there, the message started a turn by itself ($id); the line is as it was"
    # What follows is for where Codex starts no turn by itself: after a
    # turn a person stopped.
    in_pod "$tmux_pod"'; t send-keys -t main:=notes C-u; sleep 1; t send-keys -t main:=notes -l "stand-in: when \"stopped turn\" use Bash {\"command\":\"sleep 40\"} "; t send-keys -t main:=notes -l "a stopped turn"; sleep 1; t send-keys -t main:=notes Enter'
    await_peer "busy" >/dev/null
    sleep 3
    in_pod "$tmux_pod"'; t send-keys -t main:=notes Escape'
    for _ in $(seq 15); do grepq -F "interrupted" <<<"$(window)" && break; sleep 1; done
    has "$(window)" "interrupted"
    await_peer "idle" >/dev/null
fi
deafen
sent="$(send 'Say ok a third time.')"
id="${sent%% *}"
out="$(await_message "$id" "a person's terminal is at its window" 60)"
! grep -qF "message.delivered" <<<"$out" || die "a line was typed into a window a client looks at: $out"
step "with a client at its window nothing is typed$([ "$HARNESS" != codex ] || echo ', after a turn that was stopped'), and the message says why"
for _ in $(seq 75); do
    inbox="$(owner inbox 2>/dev/null || true)"
    grep -qF "Your message $id" <<<"$inbox" && break
    sleep 2
done
has "$inbox" "Your message $id"
has "$inbox" "has not been delivered"
has "$inbox" "a person's terminal is at its window"
has "$(status_of "$id")" "message.waited"
step "after the time set its sender is told once that it waits, and why"
in_pod '"$(cat /tmp/agent-tmux)" -L person kill-server'
if [ "$HARNESS" = codex ]; then
    # 3, on Codex, with 2's message: a line left half typed in the window
    # of a session whose turn was stopped is not sent off with the
    # watcher's.
    in_pod "$tmux_pod"'; t send-keys -t main:=notes -l "half a line a person left"'
    await_message "$id" "not at an empty prompt" 60 >/dev/null
    ! grep -qF "message.delivered" <<<"$(status_of "$id")" || die "a line was typed over one left half typed: $(status_of "$id")"
    in_pod "$tmux_pod"'; t send-keys -t main:=notes C-u'
fi
await_message "$id" "\"how\":\"$by\"" 60 >/dev/null
await_peer "idle" "$quiet" >/dev/null
step "once the client has gone$([ "$HARNESS" != codex ] || echo ', and the line left half typed there is cleared'), the line is typed and the message taken ($id)"

# 3. A line left half typed: not sent off with the watcher's.
if [ "$HARNESS" != codex ]; then
    deafen
    in_pod "$tmux_pod"'; t send-keys -t main:=notes -l "half a line a person left"'
    sent="$(send 'Say ok a fourth time.')"
    id="${sent%% *}"
    out="$(await_message "$id" "not at an empty prompt" 60)"
    ! grep -qF "message.delivered" <<<"$out" || die "a line was typed over one left half typed: $out"
    in_pod "$tmux_pod"'; t send-keys -t main:=notes C-u'
    await_message "$id" "\"how\":\"$by\"" 60 >/dev/null
    step "a line left half typed in its window is not sent off with the watcher's; cleared, the line is typed ($id)"
fi

# 5. The pod goes with sessions at work (ADR 0161): one in a
#    turn (an answer of the stand-in's that takes two minutes), one idle with a command in the background, one
#    in a turn whose directory is gone before the pod comes back, and the
#    session of the parts above, idle. The pod is killed (its container
#    ends with no word from the harnesses). Its start opens them again;
#    the dispatcher sends the two at work that open the note as a message,
#    which each takes in a turn, with nobody at it; the idle one runs no
#    turn; the owner is told of the one that cannot open, by name.
restart_part() {
    if [ "$HARNESS" = codex ]; then
        step "part 5 (a pod's restart with sessions at work) is not tried on Codex: every open of a Codex session is a turn (ADR 0148, slice C2), and its hook does not say what it left running"
        return 0
    fi
    local name sent busy_line
    for name in busy1 bg1 gone1; do
        in_pod "mkdir -p \"\$HOME/work/$name\" && agent-open $name \"\$HOME/work/$name\"" >/dev/null
    done
    for name in busy1 bg1 gone1; do
        for _ in $(seq 60); do owner peers 2>/dev/null | grep -qE "^desk/$name .*idle" && break; sleep 2; done
    done
    # In a turn: the stand-in's answer takes two minutes (the first message
    # of the conversation says so; auto mode, with no model for its
    # classifier here, refuses a long command, and the harness a plain
    # sleep). Idle with a command in the background: the stand-in asks for
    # it, and the turn ends.
    owner send desk/busy1 'stand-in: slow 120
go busy' >/dev/null
    owner send desk/gone1 'stand-in: slow 120
go busy' >/dev/null
    owner send desk/bg1 'stand-in: when "go background" use Bash {"command":"sleep 1800","run_in_background":true}
go background' >/dev/null
    for name in busy1 gone1; do
        for _ in $(seq 60); do owner peers 2>/dev/null | grep -qE "^desk/$name .*busy" && break; sleep 2; done
        owner peers 2>/dev/null | grep -qE "^desk/$name .*busy" || die "desk/$name did not go busy in its command: $(owner peers 2>&1 | grep desk/)"
    done
    for _ in $(seq 60); do
        [ "$(in_pod 'pgrep -fx "sleep 1800" | wc -l' 2>/dev/null)" = 1 ] &&
            owner peers 2>/dev/null | grep -qE "^desk/bg1 .*idle" && break
        sleep 2
    done
    [ "$(in_pod 'pgrep -fx "sleep 1800" | wc -l')" = 1 ] ||
        die "desk/bg1's command is not running in the background: $(in_pod 'ps -eo pid,args | grep [s]leep')"
    for name in busy1 gone1; do
        owner peers 2>/dev/null | grep -qE "^desk/$name .*busy" || die "desk/$name is not in its turn: $(owner peers 2>&1 | grep desk/)"
    done
    await_peer "idle" >/dev/null
    in_pod 'rm -rf "$HOME/work/gone1"'
    step "desk/busy1 and desk/gone1 are in a turn, the model's answer under way; desk/bg1 is idle with a command in the background; desk/notes is idle"

    # The pod is killed: its harnesses end with no word.
    "${kube[@]}" delete pod "$pod" --grace-period=1 --wait=true >/dev/null
    for _ in $(seq 60); do "${kube[@]}" get pod "$pod" >/dev/null 2>&1 && break; sleep 2; done
    "${kube[@]}" wait --for=condition=ready "pod/$pod" --timeout=300s >/dev/null
    for _ in $(seq 90); do in_pod 'grep -q "reopen: opened" /tmp/agent-reopen.log' 2>/dev/null && break; sleep 2; done
    local log; log="$(in_pod 'cat /tmp/agent-reopen.log')"
    has "$log" "busy1: agent-open: busy1"
    has "$log" "it was busy when the last pod went"
    has "$log" "it was idle when the last pod went, waiting on a background shell of yours"
    has "$log" "gone1: its directory"
    grep -qE "notes: agent-open: notes .*it was idle when the last pod went\)" <<<"$log" || die "desk/notes is not opened as idle with nothing it waited on: $log"
    step "the new pod's start opens them again, busy first, saying what desk/bg1 waited on; desk/gone1's directory is gone"

    # The note, as the dispatcher's message, taken in a turn by the two at
    # work that opened; none for the idle one.
    local noted id ok=0
    for _ in $(seq 120); do
        noted="$(owner log --type session.reopen.noted --last 20 2>/dev/null || true)"
        if grep -qF '"name":"busy1"' <<<"$noted" && grep -qF '"name":"bg1"' <<<"$noted"; then ok=1; break; fi
        sleep 2
    done
    [ "$ok" = 1 ] || die "the dispatcher did not send the note to desk/busy1 and desk/bg1: $noted"
    ! grep -qF '"name":"notes"' <<<"$noted" || die "the note was sent to desk/notes, which was idle: $noted"
    for name in busy1 bg1; do
        id="$(grep -F "\"name\":\"$name\"" <<<"$noted" | head -1 | sed -n 's/.*"message":"\([^"]*\)".*/\1/p')"
        [ -n "$id" ] || die "no message id in the note's record for $name: $noted"
        await_message "$id" 'message.delivered' 90 >/dev/null
    done
    # Each conversation, by its name; the note in those at work, not in the
    # idle one's.
    conv_of() { in_pod "grep -l '\"customTitle\":\"$1\"' \"\$HOME\"/.claude/projects/*/*.jsonl | head -1"; }
    local file
    for name in busy1 bg1; do
        file="$(conv_of "$name")"
        [ -n "$file" ] || die "no conversation of desk/$name in the pod's home"
        for _ in $(seq 60); do in_pod "grep -q 'your pod restarted at' '$file'" && break; sleep 2; done
        in_pod "grep -q 'your pod restarted at' '$file'" || die "the note did not reach the conversation of desk/$name ($file)"
    done
    step "desk/busy1 and desk/bg1 are each sent the note and take it in a turn, with nobody at them"
    sleep 20
    file="$(conv_of notes)"
    [ -n "$file" ] || die "no conversation of desk/notes in the pod's home"
    ! in_pod "grep -q -e 'your pod restarted at' -e 'this pod restarted at' '$file'" ||
        die "desk/notes, idle with nothing it waited on, was given the note"
    await_peer "idle" >/dev/null
    step "desk/notes, idle with nothing it waited on, is opened and left idle, given no note"

    # desk/gone1 cannot open: its note waits, and the owner is told by name.
    for _ in $(seq 200); do
        owner inbox 2>/dev/null | grep -qF "Session desk/gone1 was at work when its pod" && break
        sleep 3
    done
    has "$(owner inbox)" "Session desk/gone1 was at work when its pod"
    has "$(owner log --type session.reopen.stalled --last 10)" '"name":"gone1"'
    step "desk/gone1, at work and not opened again, has its note wait; the owner is told once, by its name"
}

if [ -z "${CHECK_EXPIRY:-}" ]; then
    restart_part
    echo "a session that does not hear is noticed and put right, on $HARNESS, in the trial $name (the part that lets a token expire was not asked for: CHECK_EXPIRY=1). Take it down with: scripts/trial.sh $context down"
    exit 0
fi

# 4. A client that goes on showing a token after it has expired.
in_pod 'cat "${DISPATCHER_IDENTITY:-/var/run/secrets/dispatcher/token}" > /tmp/old-token
(while true; do DISPATCHER_IDENTITY=/tmp/old-token dispatcher whoami >/dev/null 2>&1; sleep 1; done) >/dev/null 2>&1 &
echo $! > /tmp/old-client.pid'
left=$(( started + 600 + 30 + 75 - $(date +%s) ))
echo "waiting for the pod's token to expire and its refusals to go on: about $(( left > 0 ? left / 60 + 1 : 1 )) minute(s)"
for _ in $(seq 480); do
    refused="$(owner log --type client.refused --last 20 2>/dev/null | grep -F "$pod" || true)"
    [ -n "$refused" ] && break
    sleep 2
done
[ -n "$refused" ] || die "no client.refused for $pod came; the dispatcher's log: $("${kube[@]}" logs "deployment/${pre}dispatcher" --tail=10 2>&1)"
[ "$(wc -l <<<"$refused")" -eq 1 ] || die "the pod's refusals are recorded more than once: $refused"
has "$refused" '"agent":"desk"'
has "$refused" "expired"
has "$(owner status)" "refused again and again"
has "$(owner inbox)" "is refusing a client of pod $pod"
step "a client of the pod that shows an expired token again and again is recorded once, the owner is told, and dispatch status shows it"
deafen
has "$(await_peer "been refused by the dispatcher")" "idle, not listening"
sent="$(send 'Say ok a fifth time.')"
id="${sent%% *}"
grep -qF " delivered" <<<"$sent" || has "$sent" "been refused by the dispatcher"
await_message "$id" "\"how\":\"$by\"" 60 >/dev/null
step "peers says of its session that does not listen that a client of its pod is refused, and so does a message to it; the pod's watcher, whose token is of now, still wakes it"
in_pod 'kill "$(cat /tmp/old-client.pid)"'
for _ in $(seq 120); do
    ended="$(owner log --type client.refused.ended --last 20 2>/dev/null | grep -F "$pod" || true)"
    [ -n "$ended" ] && break
    sleep 2
done
[ -n "$ended" ] || die "the end of the pod's refusals was not recorded"
! grep -qF "refused again and again" <<<"$(owner status)" || die "dispatch status still shows the pod as refused"
step "when the client stops, that is recorded, and dispatch status no longer shows it"
restart_part
echo "a session that does not hear is noticed and put right, in the trial $name. Take it down with: scripts/trial.sh $context down"
