#!/usr/bin/env bash
# The owner goes into a session of a task (ADR 0104), in one
# sandbox trial: a live trial dispatcher with an agent under the lifecycle
# and the dreamer under it on a schedule, a real harness, and the stand-in
# for the model (no model is asked), scripted by the task's brief and the
# routine's text (the stand-in's when-lines).
#
# Tried, in order: the owner's message makes a task, whose first turn runs
# and suspends (hot, its pod gone); carman go, from this checkout, in a tmux
# of this machine's, lists it with its tier and task, wakes it for him (a
# pod of its own on its volume) and attaches him to its harness there,
# resumed on its conversation; the opening is recorded as his; a turn typed
# through the attachment runs on the session's volume, and a message sent
# during it reaches the harness between tool calls; while he is at it the
# grace does not pass; he leaves (his terminal closed), the pod records it,
# and the session suspends a grace after he left. Then the dreamer: its
# scheduled consolidate cites the owner and memory refuses it, the
# dispatcher having opened that conversation (ADR 0097); the owner goes into
# that session (a follow-up of the finished task) and a note citing him,
# typed there, is taken.
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-session-attach.sh CONTEXT [--keep]
#
# IMAGE is an agent image with the harness and tmux. The trial is taken down
# at the end unless --keep. As check-session-life.sh does, it says the
# trial's volumes are made elsewhere and makes each volume the dispatcher
# names. Needs tmux here: carman go runs in a tmux server of its own, as the
# owner's terminal.
#
# With HARNESS=codex (ADR 0148, slice C3) news's entry names a Codex tier:
# its first turn is a `codex exec` that begins a conversation of Codex's
# own, kept on the session's record, and carman go opens Codex's TUI on it
# at his terminal, in bypass, resumed. Codex runs its hooks once a turn
# begins, so the start at his terminal is recorded (and checked) after the
# line he types; the rest is as above. Before he leaves, idle with him at
# its window: a message starts a turn by itself (ADR 0181), with a line of
# his half typed and with a menu open, both left as they are; so too while
# a subagent an earlier turn left still works (multi_agent v2; ADR 0182),
# for which the message's turn is held once; after a turn he stopped he is
# told once, and his next line brings the message. news is on a model with
# the second form of subagents. The dreamer is on a Codex tier too, its
# rung a restricted routine (C7: a `codex exec` in bypass under the managed
# hook, held to its allowance); carman go opens its session in Codex's TUI
# in bypass, and his line there, the first of its hooks, is what makes the
# conversation his before its note is written.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_side claude codex
cd "$(dirname "$0")/.."
context="${1:-}" keep="${2:-}"
die() { echo "check-session-attach: $*" >&2; exit 1; }
step() { echo "ok $(date -u +%H:%M:%S): $*"; }
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-session-attach.sh CONTEXT [--keep]"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an agent image with the harness"
for c in go python3 base64 tmux kubectl; do command -v "$c" >/dev/null || die "$c is not here"; done
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
work=".local/trial/$name/attach"
rm -rf "$work" && mkdir -p "$work/definition/routines"
lbl="trial=$name"
b64() { base64 -w0 2>/dev/null || base64 | tr -d '\n'; }
use() { printf 'stand-in: when "%s" use Bash {"command":"echo %s | base64 -d | sh"}' "$1" "$(b64)"; }

# The dreamer's consolidate, scripted: a note citing the owner in its
# scheduled run, what memory said of it its report; and the same in a turn
# the owner types into its session (OWNER-WORDS). The dreamer may run only
# cmem and dispatcher, so each is a cmem command alone.
cite() { printf 'cmem note --kind fact --global --human owner --evidence %s %s' "'the owner said $1 in the trial'" "'The trial word is $1.'"; }
cat > "$work/definition/routines/consolidate.md" <<EOF
The trial's consolidate, scripted for the stand-in.
stand-in: use Bash {"command":"$(cite SCHEDULED-WORD)"}
stand-in: tell results
stand-in: when "OWNER-WORDS" use Bash {"command":"$(cite ATTACH-OWNER-WORD)"}
EOF
printf '%s\n' "The trial's distill, scripted for the stand-in: nothing to do." > "$work/definition/routines/distill.md"
(cd "$work/definition" && git init -q && git add -A && git -c user.name=trial -c user.email=trial@localhost commit -qm definition)

# A grace of 20 s; the dreamer every fourth minute, its first tick soon.
# On Codex news and the dreamer are on the trial's Codex tiers, of the
# stand-in's models: the dreamer's rung a restricted routine there (C7).
models=claude-haiku-5-5 news_models=claude-haiku-5-5 tiers=""
if [ "$HARNESS" = codex ]; then
    models=work-codex news_models=work-codex-v2
    tiers="tiers:
  work-codex: {model: gpt-5.6-luna, effort: low, harness: codex}
  work-codex-v2: {model: gpt-6.3-astra, effort: low, harness: codex}"
fi
cat > "$work/values.yaml" <<EOF
backup: {enabled: false}
agents:
  - name: news
    lifecycle: sessions
    tools: all
    models: [$news_models]
dreamer:
  lifecycle: sessions
  dispatched: true
  suspend: false
  schedule: "*/4 * * * *"
  models: [$models]
  deadlineSeconds: 900
$tiers
sessions:
  grace: 20s
  volume: {size: 1Gi, madeElsewhere: true}
  resources:
    requests: {memory: 256Mi, cpu: 50m}
    limits: {memory: 1Gi}
  maxRunning: 4
EOF
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_DEFINITION="$work/definition" TRIAL_VALUES="$work/values.yaml" scripts/trial.sh "$context" up | tail -1
maker="" forward="" term="carman-attach-$$"
finish() {
    tmux -L "$term" kill-server 2>/dev/null || true
    [ -z "$maker" ] || kill "$maker" 2>/dev/null || true
    [ -z "$forward" ] || kill "$forward" 2>/dev/null || true
    if [ "$keep" = --keep ]; then
        echo "the trial is kept: scripts/trial.sh $context down"
    else
        { scripts/trial.sh "$context" down >/dev/null || echo "the trial was not taken down; scripts/trial.sh $context list says what is left" >&2; }
    fi
}
trap finish EXIT
# The dreamer reads a routine from /etc/agent/routines before the image's
# /routines; its template mounts no such folder, so the trial mounts the
# installation's routines there (its Jobs are made from the template at
# each wake).
"${kube[@]}" patch cronjob "${pre}dreamer" --type=json -p "[
  {\"op\":\"add\",\"path\":\"/spec/jobTemplate/spec/template/spec/volumes/-\",\"value\":{\"name\":\"trial-routines\",\"configMap\":{\"name\":\"${pre}routines\"}}},
  {\"op\":\"add\",\"path\":\"/spec/jobTemplate/spec/template/spec/containers/0/volumeMounts/-\",\"value\":{\"name\":\"trial-routines\",\"mountPath\":\"/etc/agent/routines\",\"readOnly\":true}}]" >/dev/null ||
    die "could not mount the trial's routines in the dreamer's template"

# The owner's client and carman, from this checkout, through one forwarded port.
mkdir -p "$work/bin"
bin="$(cd "$work/bin" && pwd)"
CGO_ENABLED=0 go build -o "$bin/" ./cmd/dispatcher ./cmd/carman || die "the clients did not build"
port="$("${kube[@]}" get service "${pre}dispatcher" -o 'jsonpath={.spec.ports[0].port}')"
"${kube[@]}" port-forward "service/${pre}dispatcher" ":$port" > "$work/forward.log" 2>&1 &
forward=$!
for _ in $(seq 50); do
    durl="$(sed -n 's|^Forwarding from 127\.0\.0\.1:\([0-9]*\) .*|http://127.0.0.1:\1|p' "$work/forward.log" | head -1)"
    [ -z "$durl" ] || break
    sleep 0.2
done
[ -n "$durl" ] || die "could not forward a port to the trial's dispatcher"
token_file="$(cd "$(dirname ".local/trial/$name/dispatcher-owner.token")" && pwd)/dispatcher-owner.token"
[ -s "$token_file" ] || die "no owner token at $token_file"
owner() {
    (unset DISPATCHER_SESSION CLAUDE_CODE_SESSION_ID DISPATCHER_PLACE
     DISPATCHER_IDENTITY=/dev/null DISPATCHER_URL="$durl" DISPATCHER_TOKEN="$(tr -d '\n' < "$token_file")" "$bin/dispatcher" "$@")
}
carman_env=(env -u DISPATCHER_SESSION -u CLAUDE_CODE_SESSION_ID -u DISPATCHER_PLACE -u DISPATCHER_URL -u DISPATCHER_TOKEN
    "PATH=$bin:$PATH" "CARMAN_DISPATCHER_URL=$durl" "CARMAN_OWNER_TOKEN_FILE=$token_file" "CARMAN_DISPATCHER_TOKEN=$(tr -d '\n' < "$token_file")" "CARMAN_NAMESPACE=$namespace" "CARMAN_CONTEXT=$context")
carman() { "${carman_env[@]}" "$bin/carman" "$@"; }
events() { owner log --type "$1" --last 300; }
await() {  # SECONDS TYPE WORDS...: the latest event of the type with all the words
    local within="$1" type="$2" out; shift 2
    for _ in $(seq $((within / 3))); do
        out="$(events "$type" 2>/dev/null || true)"
        for w in "$@"; do out="$(grep -F -- "$w" <<<"$out" || true)"; done
        [ -z "$out" ] || { tail -1 <<<"$out"; return 0; }
        sleep 3
    done
    die "no $type with $* within ${within}s; the log has:
$(owner log --last 60 | cut -c1-320)"
}
count() { events "$1" | grep -F -- "$2" | grep -cF -- "${3:-}" || true; }
at() { awk '{print $2}' <<<"$1"; }  # an event's time
apart() { python3 -c 'import sys, datetime as d
t = lambda s: d.datetime.fromisoformat(s.replace("Z", "+00:00"))
print(int((t(sys.argv[2]) - t(sys.argv[1])).total_seconds()))' "$1" "$2"; }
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
gone() {  # SESSION: its pods have all ended
    for _ in $(seq 40); do
        "${kube[@]}" get pods -l "session=$1,$lbl" -o 'jsonpath={range .items[*]}{.status.phase}{"\n"}{end}' | grepq -E '^(Pending|Running)$' || return 0
        sleep 3
    done
    return 1
}
in_pod() { "${kube[@]}" exec "$1" ${3:+-c "$3"} -- sh -c "$2"; }

# The owner's terminal: a tmux server of this machine's, of its own.
t() { tmux -L "$term" -f /dev/null "$@"; }
screen() { t capture-pane -p -J -S -200 -t go 2>/dev/null | grep -v '^\s*$' | tail -n "${1:-30}"; }
typed() {  # TEXT, typed as he types it, then Enter
    t send-keys -t go -l "$1"; sleep 1; t send-keys -t go Enter
}
go_to() {  # SESSION: carman go, at the owner's terminal
    t kill-server 2>/dev/null || true
    t new-session -d -s go -x 200 -y 50 "$(printf '%q ' "${carman_env[@]}" "$bin/carman" go "session/$1"); echo CARMAN-GO-ENDED \$?; sleep 3600"
}
on_screen() {  # SECONDS WORD: waits for the word on his screen
    for _ in $(seq $(($1 / 2))); do screen 60 | grepq -F -- "$2" && return 0; sleep 2; done
    die "his screen did not show $2 within $1s; it shows:
$(screen 30)"
}

# 1. A task, its first turn, suspended. The typed turn's command takes a
# while, so that a message comes during it: on Codex, whose shell gives a
# command that runs past ten seconds back to the model still running, it
# waits instead (at most nine) for the check's mark that the message is
# sent.
if [ "$HARNESS" = codex ]; then
    during='for _ in 1 2 3 4 5 6 7 8 9; do [ -e /session/work/mid-sent ] && break; sleep 1; done'
else
    during='sleep 25'
fi
long='sleep 40'
# On Codex: a turn whose subagent waits on the clock for two minutes, and
# so is at work still at the turn's end and in the turn after.
aside_lines=""
[ "$HARNESS" != codex ] || aside_lines='
stand-in: when "ASIDE-TURN" use collaboration__spawn_agent {"task_name": "aside", "fork_turns": "none", "message": "Do it.\nstand-in: use clock__sleep {\"duration_ms\": 120000}"}
stand-in: when "ASIDE-TURN" use Bash {"command": "sleep 2"}'
brief="The trial of going into a session, scripted for the stand-in.
$(printf '%s\n' "$long" | use "STOPPED-TURN")
$(printf '%s\n' 'set -e' 'echo "begun in $DISPATCHER_SESSION_KIND" > /session/work/mark' | use "given a task by the dispatcher")
$(printf '%s\n' 'set -e' "$during" 'echo "ATTACHED-TURN-RAN as ${DISPATCHER_SESSION_KIND:-?}" >> /session/work/mark' 'cat /session/work/mark' | use "ATTACH-TURN")$aside_lines"
owner send news "$brief" >/dev/null
started="$(await 120 lifecycle.session.started)"
session="$(awk '{print $4}' <<<"$started")"
await 300 lifecycle.session.pod "$session" >/dev/null
hot="$(await 180 lifecycle.session.hot "$session" 'within the grace')"
gone "$session" || die "the session is hot and its pod still runs"
step "the owner's message made a task; its session $session ran its first turn and suspended (hot, its pod gone)"

# 2. Listed with its tier and task; gone to, it is woken for him.
listed="$(carman go --list | grep -F "${session:0:8}" || true)"
grep -qF "suspended (hot), task " <<<"$listed" || die "carman go --list does not show it suspended with its task: $listed
$(carman go --list)"
step "carman go --list: $(tr -s ' ' <<<"$listed" | cut -c1-160)"
go_to "$session"
await 60 lifecycle.session.attach "$session" '"by":"owner"' >/dev/null
await 300 lifecycle.session.pod "$session" '"lifecycle":"attach"' >/dev/null
attached="$(await 180 lifecycle.session.attached "$session")"
pod="$("${kube[@]}" get pods -l "session=$session,$lbl" --field-selector=status.phase=Running -o 'jsonpath={.items[0].metadata.name}')"
[[ "$pod" == *lifecycle-attach* ]] || die "the session's pod is not its attach wake's: $pod"
on_screen 120 "given a task by the dispatcher"
step "carman go woke it for him in the pod $pod, and attached him to its harness, resumed on its conversation:
$(screen 8 | sed 's/^/    /')"
# The start at his terminal is his: the session's record says the owner
# opened it again, from his machine, in that pod (ADR 0091). (On Codex it
# is recorded at the first line he types, when its hooks first run.)
owners_start() {
    local start
    start="$(await 60 session.started "$session" '"kind":"interactive"' '"reopened":{"by":"owner"')"
    grep -qF "\"pod\":\"$pod\"" <<<"$start" || die "the owner's start is not in the session's pod: $start"
    step "the dispatcher records the start at his terminal as the owner's: $(grep -o '"reopened":{[^}]*}' <<<"$start" | cut -c1-200)"
}
[ "$HARNESS" = codex ] || owners_start

# 3. A turn typed through the attachment; a message between its tool calls.
typed "ATTACH-TURN: add a line to the mark."
await 60 lifecycle.session.turn "$session" '"resume":true' >/dev/null
[ "$HARNESS" = codex ] || sleep 5
mid="$(owner send "session/$session" 'MID-ATTACH: written while the owner is at the session' | sed -n 's/^\([^ ]*\) .*/\1/p' | head -1)"
[ "$HARNESS" != codex ] || in_pod "$pod" 'touch /session/work/mid-sent'
await 90 message.delivered "$mid" '"how":"tool"' >/dev/null
[ "$HARNESS" != codex ] || owners_start
for _ in $(seq 30); do in_pod "$pod" 'grep -q ATTACHED-TURN-RAN /session/work/mark' 2>/dev/null && break; sleep 2; done
mark="$(in_pod "$pod" 'cat /session/work/mark')"
grep -qF "begun in" <<<"$mark" && grep -qF "ATTACHED-TURN-RAN as interactive" <<<"$mark" || die "the typed turn did not run on the session's volume: $mark"
on_screen 60 "ATTACH-TURN: add a line"  # (the harness folds the command's output)
step "a turn typed through the attachment ran on the session's volume, and the message $mid reached it between tool calls:
$(sed 's/^/    /' <<<"$mark")"
# The grace passes while he is there, and the session stays.
sleep 30
[ "$(count lifecycle.session.hot "$session")" = 1 ] || die "the session was suspended while the owner was at it"
"${kube[@]}" get pod "$pod" -o 'jsonpath={.status.phase}' | grepq -x Running || die "the session's pod ended while the owner was at it"
step "more than a grace after the turn, with him at it, it is not suspended"
if [ "$HARNESS" = codex ]; then
    # Still the conversation Codex began headless: the line typed at his
    # terminal went on in it.
    conv="$(events lifecycle.session.conversation | grep -F "$session" | sed -n 's/.*"conversation":"\([^"]*\)".*/\1/p' | sort -u)"
    [ "$(grep -c . <<<"$conv")" = 1 ] || die "the session's record does not keep one conversation of Codex's: $conv"
    in_pod "$pod" 'f="$(grep -rlF ATTACH-TURN "${CODEX_HOME:-$HOME/.codex}/sessions" 2>/dev/null | head -1)"; case "$f" in *'"$conv"'*) ;; *) exit 1 ;; esac' ||
        die "the turn typed at his terminal is not in the conversation $conv"
    step "the turn typed at his terminal went on in the conversation Codex began headless ($conv), the one on record"
fi

if [ "$HARNESS" = codex ]; then
    # Idle, with him at its window (ADR 0181): a message starts a turn by
    # itself, no key pressed. First with a line of his half typed, which
    # stays and is not sent; then with a menu of Codex's open, which stays
    # open.
    to_him() {  # TEXT: a message of the owner's, sent now; its id
        owner send "session/$session" "$1" | sed -n 's/^\([^ ]*\) .*/\1/p' | head -1
    }
    woken() {  # ID: taken as a wake; the seconds it waited
        local sent taken
        taken="$(await 90 message.delivered "$1")"
        grep -qF '"how":"wake"' <<<"$taken" || die "message $1 was not taken as a wake: $taken"
        sent="$(events message.sent | grep -F "$1" | head -1)"
        apart "$(at "$sent")" "$(at "$taken")"
    }
    pod_log() { "${kube[@]}" logs "$pod" --all-containers 2>/dev/null || true; }
    t send-keys -t go -l "half a line of his"
    sleep 1
    one="$(to_him 'IDLE-DRAFT: written while he has a line half typed')"
    waited="$(woken "$one")"
    on_screen 30 "A message came for this session from the owner"
    on_screen 10 "half a line of his"
    step "idle with him at its window and a line half typed, the message $one started a turn by itself ${waited}s after it was sent; his line is as he left it"
    t send-keys -t go C-u; sleep 1
    t send-keys -t go -l "/model"; sleep 1; t send-keys -t go Enter
    on_screen 20 "Select Model"
    two="$(to_him 'IDLE-MENU: written while he has a menu open')"
    waited="$(woken "$two")"
    on_screen 10 "Select Model"
    t send-keys -t go Escape; sleep 1
    step "with Codex's menu of models open, the message $two started a turn ${waited}s after it was sent; the menu stayed"
    # Idle, a subagent of the session's still at work: its turn's end was
    # held once and it was left (ADR 0182). A message starts a turn all the
    # same, whose end is held once for that subagent, which so was at work
    # through it; the next one, after the subagent ended, is not held.
    gated() { count "lifecycle.session.gate.$1" "$session" "a subagent still working: /root/aside"; }
    aside_is() {  # what its own file says of its last turn
        in_pod "$pod" 'f="$(grep -rl "\"agent_path\":\"/root/aside\"" "${CODEX_HOME:-$HOME/.codex}/sessions" | xargs grep -L ASIDE-TURN | head -1)"
            [ -n "$f" ] || { echo "no file"; exit 0; }
            grep -oE "\"type\":\"(task_started|task_complete|turn_aborted)\"" "$f" | tail -1 | cut -d\" -f4'
    }
    idles="$(count lifecycle.session.idle "$session")"
    typed "ASIDE-TURN: a subagent that takes its time."
    for _ in $(seq 40); do [ "$(gated left)" = 1 ] && [ "$(count lifecycle.session.idle "$session")" -gt "$idles" ] && break; sleep 1; done
    [ "$(gated refused)" = 1 ] && [ "$(gated left)" = 1 ] || die "a turn's end over a subagent at work was refused $(gated refused) times and let go $(gated left): $(events lifecycle.session.gate.refused | tail -2)"
    aside="$(to_him 'IDLE-ASIDE: written while a subagent works')"
    waited="$(woken "$aside")"
    state="$(aside_is)"
    [ "$state" = task_started ] || die "the subagent was not at work when the message was taken: $state"
    for _ in $(seq 30); do [ "$(gated left)" = 2 ] && break; sleep 1; done
    [ "$(gated refused)" = 2 ] && [ "$(gated left)" = 2 ] || die "the message's turn, a subagent at work, was refused its end $(gated refused) times in all (want 2) and let go $(gated left) (want 2)"
    for _ in $(seq 60); do state="$(aside_is)"; [ "$state" = task_started ] || break; sleep 3; done
    [ "$state" = task_complete ] || die "the subagent left at work did not end its own work: $state"
    after="$(to_him 'IDLE-AFTER: written once the subagent ended')"
    woken "$after" >/dev/null
    on_screen 30 "A message came for this session from the owner"
    sleep 5
    [ "$(gated refused)" = 2 ] || die "a turn's end was held for a subagent that had ended"
    step "idle while a subagent still worked, the message $aside started a turn by itself ${waited}s after it was sent; that turn's end was held once for the subagent, which ended its work, and the next turn's was not"
    # After a turn he stopped, Codex starts none by itself: he is told on
    # the status line, once, whose message waits and what brings it; the
    # next line he sends brings it.
    typed "STOPPED-TURN: a turn he stops."
    on_screen 10 "esc to interrupt"  # within the ten seconds Codex waits for its command
    t send-keys -t go Escape
    on_screen 20 "interrupted"
    three="$(to_him 'AFTER-A-STOP: written after he stopped a turn')"
    on_screen 60 "A message from the owner waits for this session. It comes with the next line you send."
    sleep 75  # more than a minute: once it was told again each
    [ "$(pod_log | grep -cF 'a person is at its window: told there')" = 1 ] || die "he was not told once: $(pod_log | grep -F 'a message waits' | tail -5)"
    ! events message.delivered | grep -F "$three" | grepq . || die "the message was taken with no line of his: $(events message.delivered | grep -F "$three")"
    ! pod_log | grepq -iF "listener" || die "the pod's log speaks of a listener: $(pod_log | grep -iF listener | tail -2)"
    typed "GO-ON: the next line he sends."
    await 60 message.delivered "$three" '"how":"prompt"' >/dev/null
    on_screen 30 "GO-ON"
    for m in "$one" "$two" "$aside" "$after" "$three"; do
        [ "$(events message.delivered | grep -cF "$m")" = 1 ] || die "message $m was not handed over once: $(events message.delivered | grep -F "$m")"
    done
    in_pod "$pod" '! grep -rhF "half a line of his" "${CODEX_HOME:-$HOME/.codex}/sessions"' || die "his half-typed line went into the conversation"
    step "after a turn he stopped he was told once whose message waits, and his next line brought it ($three); each message was handed over once, and his half-typed line never sent"
fi

# 4. He leaves; the pod says so; a grace later it is suspended.
closed="$(date -u +%FT%TZ)"
t kill-server
left="$(await 180 lifecycle.session.left "$session")"
[ "$(apart "$closed" "$(at "$left")")" -ge 14 ] || die "the pod said he left before 15 s had passed: $left"
for _ in $(seq 40); do [ "$(count lifecycle.session.hot "$session")" -ge 2 ] && break; sleep 3; done
[ "$(count lifecycle.session.hot "$session")" -ge 2 ] || die "no suspension within 120s of his leaving; the log has:
$(owner log --last 30 | cut -c1-320)"
hot="$(events lifecycle.session.hot | grep -F "$session" | tail -1)"
waited="$(apart "$closed" "$(at "$hot")")"
[ "$waited" -ge 19 ] || die "suspended ${waited}s after he left, before the grace"
last="$(events session.started | grep -F "$session" | tail -1)"
grep -qF '"kind":"headless"' <<<"$last" && grep -qF '"reopened":{"by":"dispatcher"' <<<"$last" ||
    die "headless again, the session's start is not the dispatcher's: $last"
gone "$session" || die "the session is hot and its pod still runs"
step "he left (his terminal closed at $closed); the pod recorded it at $(at "$left"), and the session was suspended ${waited}s after he left, its pod gone; its start then the dispatcher's again"

[ "$HARNESS" != codex ] || harness_part 'carman go to a task'\''s session at the owner'\''s terminal, a message in mid-turn and while he is idle there, the grace (C3)' pass

# 5. The dreamer: its scheduled consolidate cites the owner and is refused.
# (A consolidate from before the routine was mounted is passed over.)
dtask="" report=""
for _ in $(seq 200); do
    for tk in $(events lifecycle.task.finished | grep -F '"routine":"consolidate"' | awk '{print $4}'); do
        r="$(owner task show "$tk" --json | python3 -c 'import json, sys; print((json.load(sys.stdin).get("result") or {}).get("report", ""))')"
        grep -qF "did not open conversation" <<<"$r" || continue
        dtask="$tk" report="$r"
    done
    [ -z "$dtask" ] || break
    sleep 3
done
[ -n "$dtask" ] || die "no scheduled consolidate ran the trial's script within 600s; the log has:
$(owner log --last 30 | cut -c1-320)"
grep -qF "records it as opened by the dispatcher, for task lifecycle-start/" <<<"$report" ||
    die "the scheduled consolidate's note citing the owner was not refused as one he did not open: $report"
step "the scheduled consolidate ($dtask) cited the owner and memory refused it: $(grep -o 'the owner did not open[^.]*' <<<"$report" | head -1)"
dsession="$(owner task show "$dtask" --json | python3 -c 'import json, sys
s = json.load(sys.stdin)["sessions"][-1]
print(s["id"] if isinstance(s, dict) else s)')"
gone "$dsession" || die "the dreamer's session is finished and its pod still runs"

# 6. The owner goes into it and says it there: taken as his word.
go_to "$dsession"
await 300 lifecycle.session.attached "$dsession" >/dev/null
on_screen 120 "trial's consolidate"
typed "OWNER-WORDS: remember the trial word."
cmem_pod="$("${kube[@]}" get pods -o name | grep -F "${pre}cmem" | head -1)"
for _ in $(seq 40); do in_pod "${cmem_pod#pod/}" 'grep -rl ATTACH-OWNER-WORD /data/library' >/dev/null 2>&1 && break; sleep 3; done
note="$(in_pod "${cmem_pod#pod/}" 'grep -rl ATTACH-OWNER-WORD /data/library | head -1 | xargs cat')" ||
    die "memory's library has no note with the owner's word; his screen:
$(screen 30)"
grep -qF "which the owner opened" <<<"$note" || die "the note does not say the owner opened the conversation: $note"
! in_pod "${cmem_pod#pod/}" 'grep -rl SCHEDULED-WORD /data/library' >/dev/null 2>&1 || die "memory's library has the scheduled run's note"
step "in the dreamer's session he went into, the note citing him was taken (ADR 0097):
$(grep -E 'owner said|which the owner opened' <<<"$note" | sed 's/^/    /')"
t kill-server
await 180 lifecycle.session.left "$dsession" >/dev/null
step "he left the dreamer's session"
if [ "$HARNESS" = codex ]; then
    harness_part 'the dreamer'\''s part, a restricted routine at the owner'\''s terminal (C3, C7)' pass
    echo "check-session-attach: the owner goes into a session of a task, wherever it is, on Codex, in the trial $name"
    harness_end
    exit 0
fi
echo "check-session-attach: the owner goes into a session of a task, wherever it is, in the trial $name"
