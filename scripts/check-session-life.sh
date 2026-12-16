#!/usr/bin/env bash
# The session lifecycle whole, in one sandbox trial (ADR 0099):
# a live trial dispatcher with `lifecycle: sessions` on one agent, a real
# harness, and the stand-in for the model (no model is asked), its answers
# scripted turn by turn by the task's brief (the stand-in's when-lines).
#
# Tried, in order: the owner's message makes a task; its session runs, and
# suspends (its pod gone, its volume kept); a timed message it asked for
# wakes it; it makes a child task, whose session finishes it, and the
# child's end wakes the parent, which collects it; compaction before the
# lapse fires on the hot session; the session goes cold (its volume copied
# to the store, read back, left for deletion) and a message restores it
# onto a new volume and wakes it there; its second compaction has it asked
# for a hand-over, which it writes; the task goes on in a new session on
# the same volume, which finishes it with its child settled; carman queue
# shows it. The lifecycle's times are shortened for the trial.
#
# With HARNESS=codex (ADR 0148, slice B3b): the same, the agent on a Codex
# tier of the trial, its Codex asking the stand-in through the trial's
# proxy and meter. Its first turn begins a conversation of Codex's own,
# kept on the session's record; each later turn, in a new pod, from cold
# onto a new volume, resumes it; the child runs on Codex too; the
# compaction is a pod's `codex app-server` (the meter telling the
# session's prompt by that conversation), counted by Codex's PostCompact;
# the next session, on Codex, begins a conversation of its own on the
# volume handed over.
#
# And, with HARNESS=codex, its part of slice C1 (ADR 0148, decision 12): a
# task moved across harnesses, both ways, on one volume. Its first session,
# on the first harness, hands it over naming a Codex tier; the next, on
# Codex, is refused by the stand-in for the plan's limit, and the owner
# moves the task to the first harness's tier; that session is refused in
# turn (the first provider's stand-in refusing its model), and the owner
# moves it to Codex, where it is finished while the first provider still
# refuses. Each moved session reads, in the hand-over its pod made, the
# file the first left uncommitted and what the session before said last,
# from the other harness's conversation. LIFE_PARTS (both where unset)
# runs `life` (the lifecycle above) or `across` alone.
#
#   TRIAL_AGENT_BASE=IMAGE [LIFE_PARTS=life|across] scripts/check-session-life.sh CONTEXT [--keep]
#
# IMAGE is an agent image with the harness, restic, python3 and git. The
# trial is taken down at the end unless --keep. As the runner's check does,
# it says the trial's volumes are made elsewhere (sessions.volume.
# madeElsewhere), and makes each volume the dispatcher names, and deletes
# each it leaves: a trial's dispatcher may make none until the
# installation gives it the right. The store is the restic REST stand-in
# (scripts/restic-store-stand-in.py), in the trial.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_side claude codex
cd "$(dirname "$0")/.."
context="${1:-}" keep="${2:-}"
parts="${LIFE_PARTS:-life across}"
[ "$HARNESS" = codex ] || parts="${parts/across/}"
case " $parts " in *" life "* | *" across "*) ;; *) echo "check-session-life: LIFE_PARTS says life, across or both (across runs in the Codex column only: HARNESS=codex)" >&2; exit 2 ;; esac
die() { echo "check-session-life: $*" >&2; exit 1; }
step() { echo "ok $(date -u +%H:%M:%S): $*"; }
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-session-life.sh CONTEXT [--keep]"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an agent image with the harness"
for c in go python3 openssl base64; do command -v "$c" >/dev/null || die "$c is not here"; done
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
work=".local/trial/$name/life"
mkdir -p "$work"
lbl="trial=$name"

# The lifecycle's times, shortened: a pod ends 20 s after a turn; a hot
# session with a prompt of 1000 tokens or more is compacted 7 minutes after
# its last request, its cache taken as lapsed at 8; it goes cold once
# lapsed and not woken for a minute; the hand-over at the second
# compaction. The compaction's time is longer than the child takes, on
# either harness (some five minutes, each of its pods starting in two or
# more), so that the first compaction comes after the child: one during
# it, and another after the turn that collects it, would be the second
# before the session went cold, and its hand-over would come first.
cat > "$work/values.yaml" <<EOF
backup:
  enabled: true
  repository: rest:http://${pre}session-store:8000/
agents:
  - name: worker
    lifecycle: sessions
    tools: all
    models: [$([ "$HARNESS" = codex ] && echo work-codex || echo claude-haiku-5-5)]
sessions:
  grace: 20s
  volume: {size: 1Gi, madeElsewhere: true}
  resources:
    requests: {memory: 256Mi, cpu: 50m}
    limits: {memory: 1Gi}
  compactAfter: 7m
  compactAt: 1000
  bindingLapse: 8m
  coldAfter: 1m
  archiveAfter: 72h
  handover: {compactions: 2, wait: 10m}
  maxRunning: 4  # the parent, its child and a compaction at once
EOF
if [ "$HARNESS" = codex ]; then
    cat >> "$work/values.yaml" <<'EOF'
tiers:
  work-codex: {model: gpt-5.6-luna, effort: low, harness: codex}
  work: {model: claude-haiku-5-5, effort: low}
EOF
fi
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_VALUES="$work/values.yaml" scripts/trial.sh "$context" up | tail -1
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

# The store, its password, in the trial.
"${kube[@]}" create secret generic "${pre}backup" --from-literal=password="$(openssl rand -hex 16)" >/dev/null
"${kube[@]}" label secret "${pre}backup" "$lbl" >/dev/null
"${kube[@]}" create configmap "${pre}session-store" --from-file=store.py=scripts/restic-store-stand-in.py >/dev/null
"${kube[@]}" label configmap "${pre}session-store" "$lbl" >/dev/null
image="$("${kube[@]}" get "cronjob/${pre}session-tier" -o 'jsonpath={.spec.jobTemplate.spec.template.spec.containers[0].image}')"
[ -n "$image" ] || die "the trial has no session-tier template"
"${kube[@]}" apply -f - >/dev/null <<EOF
apiVersion: v1
kind: Pod
metadata: {name: ${pre}session-store, labels: {made-by/place: "${DISPATCHER_PLACE:-host}", trial: "$name", app: ${pre}session-store}}
spec:
  securityContext: {runAsNonRoot: true, runAsUser: 10001, runAsGroup: 10001, fsGroup: 10001}
  containers:
    - name: store
      image: $image
      command: [sh, -c, "exec python3 -I /etc/store/store.py /scratch 8000"]
      env: [{name: HOME, value: /scratch}]
      resources: {requests: {cpu: 10m, memory: 32Mi}, limits: {memory: 256Mi}}
      volumeMounts: [{name: scratch, mountPath: /scratch}, {name: store, mountPath: /etc/store}]
  volumes: [{name: scratch, emptyDir: {}}, {name: store, configMap: {name: ${pre}session-store}}]
---
apiVersion: v1
kind: Service
metadata: {name: ${pre}session-store, labels: {trial: "$name"}}
spec: {selector: {app: ${pre}session-store, trial: "$name"}, ports: [{port: 8000}]}
EOF
"${kube[@]}" wait --for=condition=Ready "pod/${pre}session-store" --timeout=180s >/dev/null || die "the store did not start"

# The owner's client and carman, from this checkout, through one forwarded port.
mkdir -p "$work/bin"
bin="$(cd "$work/bin" && pwd)"  # absolute: carman will not run a client found by a relative PATH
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
token_file=".local/trial/$name/dispatcher-owner.token"
[ -s "$token_file" ] || die "no owner token at $token_file"
owner() {
    (unset DISPATCHER_SESSION CLAUDE_CODE_SESSION_ID DISPATCHER_PLACE
     DISPATCHER_IDENTITY=/dev/null DISPATCHER_URL="$durl" DISPATCHER_TOKEN="$(tr -d '\n' < "$token_file")" "$bin/dispatcher" "$@")
}
carman() {
    (unset DISPATCHER_SESSION CLAUDE_CODE_SESSION_ID DISPATCHER_PLACE DISPATCHER_URL DISPATCHER_TOKEN
     PATH="$bin:$PATH" CARMAN_DISPATCHER_URL="$durl" CARMAN_OWNER_TOKEN_FILE="$token_file" CARMAN_NAMESPACE="$namespace" CARMAN_CONTEXT="$context" "$bin/carman" "$@")
}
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
volume_of() { grep -o '"volume":"session-[0-9a-f-]*"' <<<"$1" | head -1 | cut -d'"' -f4; }
# On Codex: the conversation kept on a session's record (Codex's own id,
# not the session's), kept once.
conversation_of() {  # SESSION
    local learned conv
    learned="$(await 180 lifecycle.session.conversation "$1")"
    conv="$(sed -n 's/.*"conversation":"\([^"]*\)".*/\1/p' <<<"$learned")"
    [ -n "$conv" ] && [ "$conv" != "$1" ] || die "no conversation of Codex's own kept on the record of $1: $learned"
    [ "$(count lifecycle.session.conversation "$1")" = 1 ] || die "the conversation of $1 was kept more than once: $(events lifecycle.session.conversation | grep -F "$1")"
    echo "$conv"
}

# The volumes the dispatcher names, made here, labelled as it labels its own
# (it deletes no volume that is not a session's); those it leaves, deleted here.
make_volumes() {  # a pass that finds nothing is no failure (pipefail)
    local seen="$work/volumes.seen" line vol
    touch "$seen"
    while true; do
        { events lifecycle.session.volume | grep -F 'elsewhere'; events lifecycle.session.restoring; } 2>/dev/null | while read -r line; do
            vol="$(volume_of "$line")"
            [ -n "$vol" ] && ! grep -qxF "make $vol" "$seen" || continue
            printf 'apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: %s, labels: {trial: "%s", lifecycle: session}}\nspec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}\n' "$vol" "$name" |
                "${kube[@]}" apply -f - >/dev/null && echo "make $vol" >> "$seen" && echo "  (made the volume $vol)"
        done || true
        events lifecycle.session.volume.deleted 2>/dev/null | grep -F '"left"' | while read -r line; do
            vol="$(volume_of "$line")"
            [ -n "$vol" ] && ! grep -qxF "delete $vol" "$seen" || continue
            "${kube[@]}" delete pvc "$vol" --wait=false >/dev/null 2>&1 && echo "delete $vol" >> "$seen" && echo "  (deleted the volume $vol, as the dispatcher left it)"
        done || true
        sleep 3
    done
}
make_volumes &
maker=$!

# The brief scripts the stand-in, a step for each turn, keyed on words the
# turn's prompt holds: each step a shell script, carried in base64.
b64() { base64 -w0 2>/dev/null || base64 | tr -d '\n'; }
use() { printf 'stand-in: when "%s" use Bash {"command":"echo %s | base64 -d | sh"}' "$1" "$(b64)"; }
life_part() {
child_finish="$(printf '%s\n' 'set -e' 'dispatcher task finish "$DISPATCHER_SESSION_NAME" done "CHILD-FINISHED by its own session"' | use "given a task by the dispatcher")"
brief="The combined trial of the session lifecycle, scripted for the stand-in.
$(cat <<'EOF' | use "given a task by the dispatcher"
set -e
echo "begun $(date -u +%FT%TZ)" > /session/work/mark
dispatcher send --at 1m "session/${DISPATCHER_SESSION:-$CLAUDE_CODE_SESSION_ID}" 'TIMER-FIRED: the wake this session asked for'
dispatcher task progress "$DISPATCHER_SESSION_NAME" 'begun; a timer asked for'
EOF
)
$(cat <<EOF | use "TIMER-FIRED"
set -e
echo "timer \$(date -u +%FT%TZ)" >> /session/work/mark
dispatcher task create 'the trial child' --done 'its own session says it is finished' --brief - <<'BRIEF'
The trial's child, scripted for the stand-in.
$child_finish
BRIEF
EOF
)
$(cat <<'EOF' | use "CHILD-FINISHED"
set -e
c="$(dispatcher task show "$DISPATCHER_SESSION_NAME" --json | python3 -c 'import json, sys; print(json.load(sys.stdin)["children"][0]["id"])')"
dispatcher task settle "$c" collect
echo "collected $c" >> /session/work/mark
dispatcher task progress "$DISPATCHER_SESSION_NAME" 'the child collected'
EOF
)
$(cat <<'EOF' | use "COLD-WAKE"
set -e
grep -q '^begun' /session/work/mark
echo "restored $(date -u +%FT%TZ)" >> /session/work/mark
dispatcher task progress "$DISPATCHER_SESSION_NAME" 'woken from cold, its work there'
EOF
)
$(cat <<'EOF' | use "asks this session to hand task"
set -e
echo "handed over $(date -u +%FT%TZ)" >> /session/work/mark
dispatcher task handover "$DISPATCHER_SESSION_NAME" --file - <<'HANDOVER'
Done: the mark in /session/work/mark, the timed wake, the child (collected), the wake from the store.
Left: finish the task.
Where: /session/work/mark on this volume, which the next session takes over.
HANDOVER
EOF
)
$(cat <<'EOF' | use "after the session before you handed it over"
set -e
grep -q '^restored' /session/work/mark
grep -q '^handed over' /session/work/mark
dispatcher task finish "$DISPATCHER_SESSION_NAME" done "LIFE-TRIAL-DONE: the volume came over, $(wc -l < /session/work/mark) lines in the mark"
EOF
)"

# 1. A task, its session, its volume and pod; the first turn; suspended.
owner send worker "$brief" >/dev/null
started="$(await 120 lifecycle.session.started)"
session="$(awk '{print $4}' <<<"$started")"
task="$(owner task list --json | python3 -c 'import json, sys
for n in json.load(sys.stdin):
    if n.get("agent") == "worker" and not n.get("parent"):
        print(n["id"]); break')"
[ -n "$session" ] && [ -n "$task" ] || die "no task or session: $started"
step "the owner's message made task $task, and its session $session"
await 300 lifecycle.session.pod "$session" >/dev/null
await 180 lifecycle.task.progress "$task" 'a timer asked for' >/dev/null
step "its pod ran the first turn, which asked for a timed message"
if [ "$HARNESS" = codex ]; then
    conversation="$(conversation_of "$session")"
    step "Codex began the conversation $conversation, kept on the session's record"
fi
await 120 lifecycle.session.hot "$session" 'within the grace' >/dev/null
gone=""  # hot is recorded as the pod is told to end; it shows Running a while, then Completed
for _ in $(seq 30); do
    phases="$("${kube[@]}" get pods -l "session=$session,$lbl" -o 'jsonpath={range .items[*]}{.status.phase}{"\n"}{end}')"
    grep -qE '^(Pending|Running)$' <<<"$phases" || { gone=1; break; }
    sleep 3
done
[ -n "$gone" ] || die "the session is hot and its pod still runs after 90s"
"${kube[@]}" get pvc "session-$session" >/dev/null || die "the session's volume is gone"
step "suspended: its pod gone, its volume kept"

# 2. The timer wakes it; it makes a child, whose end wakes it again.
await 180 lifecycle.session.turn "$session" '"resume":true' >/dev/null
[ "$(count lifecycle.session.pod "$session")" -ge 2 ] || die "the timer did not start a pod for the session"
step "the timed message woke it in a new pod, which resumed the conversation"
made="$(await 180 lifecycle.task.created "\"parent\":\"$task\"")"
child="$(awk '{print $4}' <<<"$made")"
step "it made the child task $child"
carman queue > "$work/queue-running.txt"  # to a file first: grep -q ending a pipe early fails it (pipefail)
grep -qF "$child" "$work/queue-running.txt" || die "carman queue does not show the child: $(cat "$work/queue-running.txt")"
step "carman queue shows the task and its child"
await 300 lifecycle.task.finished "$child" 'CHILD-FINISHED' >/dev/null
await 240 lifecycle.task.settled "$child" '"collected"' >/dev/null
step "the child's own session finished it; its end woke the parent, which collected it"
if [ "$HARNESS" = codex ]; then
    # The child names no tier: its harness is its agent's own, which its
    # session's start says (the task's record names none).
    owner task show "$child" --json | python3 -c 'import json, sys
t = json.load(sys.stdin)
p = t["sessions"][0].get("profile") or {}
assert p.get("harness_name") == "codex", "the child session says harness %r" % p.get("harness_name")' || die "the child did not run on Codex"
    step "the child ran on Codex too"
fi

# 3. Compaction before the lapse, on the hot session.
await 120 lifecycle.session.hot "$session" >/dev/null
await 600 lifecycle.session.compact.due "$session" >/dev/null
await 240 lifecycle.session.harness.compacted "$session" >/dev/null
await 240 lifecycle.session.compacted "$session" >/dev/null
step "compacted before the lapse in a pod woken only for it (its PostCompact hook counted)"

# 4. Cold: copied to the store and its volume left; a message restores it.
cold="$(await 600 lifecycle.session.cold "$session")"
grep -qF '"snapshot"' <<<"$cold" || die "the cold copy names no snapshot: $cold"
await 120 lifecycle.session.volume.deleted "$session" >/dev/null
step "cold: its volume copied to the store and read back, the volume gone"
owner send "session/$session" 'COLD-WAKE: are you there?' >/dev/null
restoring="$(await 180 lifecycle.session.restoring "$session")"
newvol="$(volume_of "$restoring")"
await 300 lifecycle.session.restored "$session" >/dev/null
await 240 lifecycle.task.progress "$task" 'woken from cold' >/dev/null
step "a message restored it onto a new volume ($newvol) and woke it there, its work on it"
if [ "$HARNESS" = codex ]; then
    events lifecycle.session.turn | grep -F "$session" | tail -1 | grep -qF '"resume":true' ||
        die "the turn on the restored volume did not resume the conversation"
    [ "$(conversation_of "$session")" = "$conversation" ] || die "the conversation on record changed"
    step "on the restored volume Codex resumed the conversation $conversation, the one on record"
fi

# 5. The second compaction; the hand-over; the next session takes the volume.
await 720 lifecycle.session.handover.asked "$session" '"compactions"' >/dev/null
step "at its second compaction it was asked for a hand-over"
await 300 lifecycle.task.handover "$task" "\"from\":\"$session\"" >/dev/null
shown="$(owner task show "$task" --json)"
next="$(python3 -c 'import json, sys; t = json.loads(sys.argv[1]); print(t["handovers"][0]["to"] if t.get("handovers") else "")' "$shown")"
[ -n "$next" ] && [ "$next" != "$session" ] || die "the hand-over names no next session: $shown"
python3 -c 'import json, sys
t, vol = json.loads(sys.argv[1]), sys.argv[2]
h = t["handovers"][0]
assert h["volume"] == vol and "Left: finish the task." in h["text"], h
old = [s for s in t["sessions"] if s["id"] == h["from"]][0]
new = [s for s in t["sessions"] if s["id"] == h["to"]][0]
assert old.get("ended") and old.get("passed_to") == h["to"] and new.get("volume") == vol and new["seq"] == 2, (old, new)' "$shown" "$newvol" ||
    die "the hand-over's records: $shown"
step "it handed over; the next session $next took the volume $newvol"
await 180 lifecycle.session.hot "$session" 'handed its task over' >/dev/null
await 300 lifecycle.session.pod "$next" >/dev/null
if [ "$HARNESS" = codex ]; then
    nextconv="$(conversation_of "$next")"
    [ "$nextconv" != "$conversation" ] || die "the next session took over the conversation $conversation"
    step "the next session, on Codex, began a conversation of its own ($nextconv) on the volume"
fi

# 6. The next session finishes the task, its child settled.
await 300 lifecycle.task.finished "$task" 'LIFE-TRIAL-DONE' >/dev/null
shown="$(owner task show "$task" --json)"
python3 -c 'import json, sys
t = json.loads(sys.argv[1])
assert t["state"] == "done" and t["children"][0]["settled"] == "collected", t
assert [s["tier"] for s in t["sessions"]][0] == "passed", t["sessions"]' "$shown" || die "the finished task: $shown"
step "the next session finished it: $(python3 -c 'import json, sys; print(json.loads(sys.argv[1])["result"]["first"])' "$shown")"
carman queue > "$work/queue-done.txt"
grep -F "$task" "$work/queue-done.txt" | grep -F DONE >/dev/null || die "carman queue does not show the task done: $(cat "$work/queue-done.txt")"
step "carman queue shows it done:"
sed 's/^/    /' "$work/queue-done.txt"
echo "check-session-life: the session lifecycle, whole, in the trial $name"
}

# Slice C1's part: a task moved across harnesses, both ways, on one volume.
# The stand-in's standing is set from a pod of the trial's that may reach
# it, as an agent's does: Codex refused by the plan's five-hour window, the
# first harness's model by its own weekly limit (7d_haiku), each alone.
across_part() {
    "${kube[@]}" apply -f - >/dev/null <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: ${pre}caller
  labels: {made-by/place: "${DISPATCHER_PLACE:-host}", trial: "$name", app: "${pre}caller", agent: "caller", app.kubernetes.io/component: agent}
spec:
  securityContext: {runAsNonRoot: true, runAsUser: 10001, runAsGroup: 10001}
  containers:
    - name: main
      image: $image
      command: [sleep, "7200"]
      resources: {requests: {cpu: 10m, memory: 16Mi}, limits: {memory: 64Mi}}
EOF
    "${kube[@]}" wait --for=condition=Ready "pod/${pre}caller" --timeout=180s >/dev/null || die "the caller pod did not start"
    standing() {
        "${kube[@]}" exec "${pre}caller" -- python3 -I -c 'import sys, urllib.request
urllib.request.build_opener(urllib.request.ProxyHandler({})).open(urllib.request.Request(sys.argv[1], sys.argv[2].encode(), {"Content-Type": "application/json"}), timeout=20).read()' \
            "http://${pre}model:8080/stand-in/standing" "$1" >/dev/null || die "the stand-in's standing was not set: $1"
    }
    local codex_refused='{"windows": {"5h": {"utilization": 1.0, "reset_in": 3600, "status": "rejected"}}}'
    local codex_allowed='{"windows": {"5h": {"utilization": 0.1, "reset_in": 10800, "status": "allowed"}}}'
    local claude_refused='{"windows": {"7d_haiku": {"utilization": 1.0, "reset_in": 3600, "status": "rejected"}}}'
    # Each step reports what it found, so that a miss says which.
    local abrief
    abrief="A task moved across harnesses, scripted for the stand-in.
stand-in: tell results
$(cat <<'EOF' | use "given a task by the dispatcher"
set -e
mkdir -p /session/work/across && cd /session/work/across
git init -q . && git -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false commit -q --allow-empty -m first
echo x > UNCOMMITTED-MARK
echo LEG-ONE-SAID
dispatcher task progress "$DISPATCHER_SESSION_NAME" 'ACROSS leg 1, on the first harness: the tree made'
dispatcher task handover "$DISPATCHER_SESSION_NAME" --tier work-codex --file - <<'HANDOVER' >/dev/null
Done: the repository /session/work/across, a file in it left uncommitted. Left: the rest, on Codex.
HANDOVER
EOF
)
$(cat <<'EOF' | use "after the session before you handed it over"
set -e
tree=no; [ -f /session/work/across/UNCOMMITTED-MARK ] && tree=yes
echo LEG-TWO-SAID
dispatcher task progress "$DISPATCHER_SESSION_NAME" "ACROSS leg 2, on Codex: tree=$tree"
EOF
)
$(cat <<'EOF' | use "moved it to this session, on harness claude"
set -e
f="$(ls /session/handovers/*.made.md | tail -1)"
tree=no; grep -q 'UNCOMMITTED-MARK' "$f" && tree=yes
said=no; grep -q 'LEG-TWO-SAID' "$f" && said=yes
echo LEG-THREE-SAID
dispatcher task progress "$DISPATCHER_SESSION_NAME" "ACROSS leg 3, on the first harness: tree=$tree said=$said"
EOF
)
$(cat <<'EOF' | use "moved it to this session, on harness codex"
set -e
f="$(ls /session/handovers/*.made.md | tail -1)"
tree=no; grep -q 'UNCOMMITTED-MARK' "$f" && tree=yes
said=no; grep -q 'LEG-THREE-SAID' "$f" && said=yes
dispatcher task finish "$DISPATCHER_SESSION_NAME" done "ACROSS-DONE: tree=$tree said=$said"
EOF
)"
    local made task s1 s2 s3 s4 shown
    made="$(owner task create 'moved across harnesses' --agent worker --tier work --done 'its last session says it is finished' --brief "$abrief")"
    task="$(grep -o 't[0-9]\{4\}-[0-9]\{4\}-[0-9a-f]\{8\}' <<<"$made" | head -1)"
    [ -n "$task" ] || die "no task was made: $made"
    nth() { owner task show "$task" --json | python3 -c 'import json, sys; s = json.load(sys.stdin).get("sessions") or []; n = int(sys.argv[1]); print(s[n]["id"] if len(s) > n else "")' "$1"; }
    s1="$(nth 0)"
    step "across: task $task on the first harness's tier, its session $s1"

    # 1. It hands over naming the Codex tier; the next is on Codex.
    await 300 lifecycle.task.handover "$task" "\"from\":\"$s1\"" '"tier":"work-codex"' >/dev/null
    s2="$(nth 1)"
    await 300 lifecycle.session.pod "$s2" >/dev/null
    await 420 lifecycle.task.progress "$task" 'ACROSS leg 2, on Codex: tree=yes' >/dev/null
    step "across: its session handed it over to tier work-codex; the next, $s2, on Codex, has the volume"

    # 2. The stand-in refuses Codex for the plan's limit; the owner moves
    # the task back to the first harness.
    await 180 lifecycle.session.idle "$s2" >/dev/null
    standing "$codex_refused"
    owner send "session/$s2" 'ACROSS-WAKE: go on' >/dev/null
    await 420 lifecycle.session.idle "$s2" '"failed":true' >/dev/null
    step "across: the stand-in refused Codex's turn"
    owner task move "$task" --tier work 'the plan refuses Codex: back to the first harness' >/dev/null
    await 120 lifecycle.task.handover "$task" "\"from\":\"$s2\"" '"why":"move"' '"tier":"work"' >/dev/null
    # Moved while Codex still refused; the first harness's sessions do not
    # ask it, and the last leg's does.
    standing "$codex_allowed"
    s3="$(nth 2)"
    await 300 lifecycle.task.progress "$task" 'ACROSS leg 3, on the first harness: tree=yes said=yes' >/dev/null
    step "across: moved to the first harness; its session $s3 read the tree and what the Codex session said last"

    # 3. The first provider's stand-in refuses its model; the owner moves
    # the task to Codex, which finishes it while the refusal stands.
    await 180 lifecycle.session.idle "$s3" >/dev/null
    standing "$claude_refused"
    owner send "session/$s3" 'ACROSS-WAKE: go on' >/dev/null
    await 600 lifecycle.session.idle "$s3" '"failed":true' >/dev/null
    step "across: the first provider's stand-in refused its model's turn"
    owner task move "$task" --tier work-codex 'the first provider refuses: to Codex' >/dev/null
    await 120 lifecycle.task.handover "$task" "\"from\":\"$s3\"" '"why":"move"' '"tier":"work-codex"' >/dev/null
    s4="$(nth 3)"
    await 600 lifecycle.task.finished "$task" 'ACROSS-DONE: tree=yes said=yes' >/dev/null
    shown="$(owner task show "$task" --json)"
    python3 - "$shown" "$s1" "$s2" "$s3" "$s4" <<'PY' || die "the moved task's records: $shown"
import json, sys
t = json.loads(sys.argv[1]); ids = sys.argv[2:]
assert t["state"] == "done", t["state"]
ss = {s["id"]: s for s in t["sessions"]}
assert [s["id"] for s in t["sessions"]] == ids, [s["id"] for s in t["sessions"]]
assert [(ss[i].get("profile") or {}).get("harness_name") for i in ids] == ["claude", "codex", "claude", "codex"], [ss[i].get("profile") for i in ids]
h = t["handovers"]
assert [(x["why"], x.get("tier"), x.get("before"), x.get("harness_name")) for x in h] == [
    ("own", "work-codex", "claude", "codex"), ("move", "work", "codex", "claude"), ("move", "work-codex", "claude", "codex")], h
vol = h[0]["volume"]
assert vol and all(x.get("volume") == vol for x in h), h
assert "did not write this hand-over" in h[1]["text"] and "did not write this hand-over" in h[2]["text"], h
PY
    standing '{"windows": {"7d_haiku": {"utilization": 0.1, "reset_in": 3600, "status": "allowed"}}}'
    step "across: moved to Codex while the first provider refused; its session $s4 read the tree and what the first harness's session said last, and finished the task"
    echo "check-session-life: a task moved across harnesses, both ways, in the trial $name"
}

case " $parts " in *" life "*) life_part ;; esac
case " $parts " in *" across "*) across_part ;; esac
if [ "$HARNESS" = codex ]; then
    case " $parts " in
    *" life "*) harness_part 'suspend, timed wake, a child, compaction counted, cold and restore, a hand-over (B3b)' pass ;;
    *) harness_part 'suspend, timed wake, a child, compaction counted, cold and restore, a hand-over (B3b)' n/a 'not run: LIFE_PARTS' ;;
    esac
    case " $parts " in
    *" across "*) harness_part 'a task moved across harnesses, both ways (C1)' pass ;;
    *) harness_part 'a task moved across harnesses, both ways (C1)' n/a 'not run: LIFE_PARTS' ;;
    esac
    harness_end
fi
