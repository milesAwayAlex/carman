#!/usr/bin/env bash
# The owner's conversations with an attended agent (ADR 0118), in one
# sandbox trial: a live trial dispatcher with an attended agent `aide`
# (whose writtenBy names `news`), `news` and `lead` (whose writtenBy names
# aide) under the lifecycle, a real harness, and the stand-in for the model
# (no model is asked), scripted from outside the conversations by
# when-lines given to it (POST /stand-in/script) and, for the tasks of
# news and lead, by their briefs. A plugin marketplace is served in the
# trial, by smart HTTP (scripts/git-http-stand-in.py), with one plugin
# whose SessionStart hook marks the pod, with a skill and an MCP server
# (scripts/mcp-stand-in.py, which marks the pod when it is started and
# when its tool is called); the agent is given that plugin and one the
# marketplace does not have.
#
# Tried, in order:
#   1. carman go --new plan opens a conversation and attaches him: its pod
#      in the pool `attended`, with the attended grace; the plugin set up
#      (its time from the pod's log) and started; the one that is not
#      there on the session's record;
#   2. he talks: the turn asks for a timed message; he leaves; the pod
#      ends the attended grace after he left;
#   3. the timed message wakes it headless; that turn makes a child as
#      itself, given the message budget (no cap: ADR 0118), in the
#      sessions' pool; the child's end wakes it, and it collects it;
#   4. news, given a message, writes to aide/plan; that wakes it headless;
#      the turn makes a child for the lead, whose end wakes it, and it
#      collects it; the conversation is one session all along;
#   5. with conversations `one` (he talked in it and left it) and `two`
#      (he is at it) holding the pool of two, carman go plan asks one's
#      idle pod to end, which it does before its grace, two's pod still
#      running and attended, and he is at plan, resumed;
#   6. one goes cold (its volume copied to the store); carman go one
#      restores it and attaches him, timed, with the mark its turn left
#      on its volume and the turn on his screen;
#   7. carman go --close finishes the conversations.
# Not tried here: node directories (the sandbox refuses hostPath volumes,
# ADR 0112), and the installation's own plugins, whose marketplace a
# trial's proxy holds no credential for: time them in a pod of the
# installation with a home of its own (ADR 0118, slice 5, as built).
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-attended.sh CONTEXT [--keep]
#   TRIAL_MODEL=URL TRIAL_AGENT_BASE=IMAGE scripts/check-attended.sh CONTEXT model [--keep]
#
# IMAGE is an agent image with the harness, tmux, restic, python3 and git.
# The trial is taken down at the end unless --keep. In the first part aide
# is in bypassPermissions: the stand-in's acts would go to auto mode's
# classifier, which it does not answer.
#
# The model part (URL: the installation's meter for trials, ADR 0065) is
# aide in permissionMode auto, its conversation the stand-in's, scripted
# from outside (TRIAL_FORWARD): only the requests of the harness's
# classifier go on to the model, on the model the trial names it
# (CLAUDE_CODE_AUTO_MODE_MODEL): TRIAL_CLASSIFIER_MODEL, or the first
# Claude model the installation lets trials use (`scripts/trial.sh CONTEXT
# allowance claude`; ADR 0157). An act he asks for in the attached turn,
# and one a writer's message asks for in a headless turn, each write a
# file on the session's volume; each is read from the conversation: ran,
# refused by the classifier (and why), not evaluated, or an error. It
# passes when both ran; fails when one was refused or failed; ends
# inconclusive (exit 3) when the classifier was not asked, or none of its
# requests was answered (it says which were not).
# The transcripts, what the stand-in saw and the result are kept in
# .local/trial-keep/NAME-attended-TIME.
#
# With HARNESS=codex (ADR 0148, slice C3) the three entries name a Codex
# tier, aide's released from auto mode for it (permissionModeFor): each of
# aide's conversations is Codex's TUI at his terminal, in bypass, and its
# headless turns `codex exec`, on the conversation Codex chose at the first
# line he typed (kept on the session's record). A new Codex conversation
# is not registered until a line is typed in it, so the check types once
# his screen has settled. The plugin part on Codex (slice C5, decision
# 10): the plugin installed by the first harness's CLI, its skill linked
# into Codex's home and its MCP server in Codex's configuration (the
# pod's log says both); Codex lists the skill to the model (the
# stand-in's seen) and, at the line he types, calls the server's tool,
# which the server notes in the pod; its hook does not run, and the
# session's record names it beside the plugin that is not there. At the
# end of part 5, with him at plan's window, idle, and a line half typed, a
# message of news's starts a turn there by itself (ADR 0181), recorded as
# the message's and not his. Not yet
# on Codex: the model part, auto mode (A7: Codex's sandbox does not start
# in a pod).
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
case " $* " in
*" model "*) harness_side claude 'auto mode'\''s classifier on the model, at his terminal and in a headless turn (A7)' ;;
*) harness_side claude codex ;;
esac
cd "$(dirname "$0")/.."
die() { echo "check-attended: $*" >&2; exit 1; }
context="${1:-}" part=stand-in keep=""
for a in "${@:2}"; do case "$a" in model) part=model ;; --keep) keep=--keep ;; *) die "say: [model] [--keep], not $a" ;; esac; done
step() { echo "ok $(date -u +%H:%M:%S): $*"; }
[ -n "$context" ] || die "say: [TRIAL_MODEL=URL] TRIAL_AGENT_BASE=IMAGE scripts/check-attended.sh CONTEXT [model] [--keep]"
[ "$part" != model ] || [ -n "${TRIAL_MODEL:-}" ] || die "the model part needs TRIAL_MODEL, the installation's meter for trials"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an agent image with the harness"
for c in go python3 base64 openssl tmux kubectl curl; do command -v "$c" >/dev/null || die "$c is not here"; done
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
work=".local/trial/$name/attended"
rm -rf "$work" && mkdir -p "$work"
lbl="trial=$name"

# The attended pool holds two pods; a pod ends 45 s after he leaves (20 s
# for any other session); a conversation goes cold once its cache is
# taken as lapsed (three minutes after its last request) and two minutes
# have passed with no wake; nothing is compacted before the lapse.
models="[claude-haiku-5-5]" tiers=""
if [ "$part" = model ]; then
    mode="permissionMode: auto"
    plugins=""
elif [ "$HARNESS" = codex ]; then
    # aide's mode is auto, which Codex has not (A7): released for its tier.
    # Its plugins' skills and MCP servers are given on Codex (C5).
    models="[work-codex]"
    tiers="tiers:
  work-codex: {model: gpt-5.6-luna, effort: low, harness: codex}"
    mode="permissionModeFor: {work-codex: bypassPermissions}"
    plugins="plugins: [trial@trial-market, absent@trial-market]"
else
    mode=""
    plugins="plugins: [trial@trial-market, absent@trial-market]"
fi
cat > "$work/values.yaml" <<EOF
backup:
  enabled: true
  repository: rest:http://${pre}session-store:8000/
agent:
  marketplaces: ["http://${pre}market:8000/market.git"]
$tiers
agents:
  - name: aide
    lifecycle: attended
    tools: all
    models: $models
    writtenBy: [news]
    $mode
    $plugins
  - name: news
    lifecycle: sessions
    takesMessages: true
    tools: all
    models: $models
  - name: lead
    lifecycle: sessions
    tools: all
    models: $models
    writtenBy: [aide]
sessions:
  grace: 20s
  volume: {size: 1Gi, madeElsewhere: true}
  resources:
    requests: {memory: 256Mi, cpu: 50m}
    limits: {memory: 1Gi}
  maxRunning: 4
  compactAfter: 2m
  compactAt: 100000000
  bindingLapse: 3m
  coldAfter: 2m
  archiveAfter: 72h
  attended:
    maxRunning: 2
    grace: 45s
    podDeadline: 2h
    coldAfter: 2m
EOF
# The model the classifier is named, in the model part: the installation's
# to say.
named=""
if [ "$part" = model ]; then
    named="${TRIAL_CLASSIFIER_MODEL:-}"
    [ -n "$named" ] || { named="$(scripts/trial.sh "$context" allowance claude)" && named="${named%%$'\n'*}"; } ||
        die "the installation's meter for trials did not say which Claude model a trial may use (above)"
fi
TRIAL_PROXY=1 TRIAL_MODEL="$([ "$part" = model ] && echo "$TRIAL_MODEL")" TRIAL_FORWARD="$([ "$part" = model ] && echo 1)" \
    TRIAL_CLASSIFIER_MODEL="$named" TRIAL_VALUES="$work/values.yaml" scripts/trial.sh "$context" up | tail -1
maker="" forward="" forward_model="" term="carman-attended-$$"
finish() {
    tmux -L "$term" kill-server 2>/dev/null || true
    [ -z "$maker" ] || kill "$maker" 2>/dev/null || true
    [ -z "$forward" ] || kill "$forward" 2>/dev/null || true
    [ -z "$forward_model" ] || kill "$forward_model" 2>/dev/null || true
    if [ "$keep" = --keep ]; then
        echo "the trial is kept: scripts/trial.sh $context down"
    else
        { scripts/trial.sh "$context" down >/dev/null || echo "the trial was not taken down; scripts/trial.sh $context list says what is left" >&2; }
    fi
}
trap finish EXIT
image="$("${kube[@]}" get cronjobs -l "$lbl" -o 'jsonpath={range .items[*]}{.metadata.name}{" "}{.spec.jobTemplate.spec.template.spec.containers[0].image}{"\n"}{end}' | awk '$1 ~ /agent-news$/ {print $2}')"
[ -n "$image" ] || die "the trial has no template for news"

# The store for cold sessions, and the plugin marketplace, in the trial.
"${kube[@]}" create secret generic "${pre}backup" --from-literal=password="$(openssl rand -hex 16)" >/dev/null
"${kube[@]}" label secret "${pre}backup" "$lbl" >/dev/null
mkdir -p "$work/market"
cp scripts/restic-store-stand-in.py "$work/market/store.py"
cp scripts/git-http-stand-in.py "$work/market/serve.py"
cp scripts/mcp-stand-in.py "$work/market/mcp.py"
cat > "$work/market/market.sh" <<'EOF'
set -e
export HOME=/tmp
mkdir -p /tmp/src/.claude-plugin /tmp/src/plugins/trial/.claude-plugin /tmp/src/plugins/trial/hooks /tmp/src/plugins/trial/skills/trial-note && cd /tmp/src
printf '%s\n' '{"name": "trial-market", "owner": {"name": "trial"}, "plugins": [{"name": "trial", "source": "./plugins/trial", "description": "The trial plugin: a hook at the start of each session, a skill and an MCP server."}]}' > .claude-plugin/marketplace.json
printf '%s\n' '{"name": "trial", "version": "1.0.0", "description": "The trial plugin"}' > plugins/trial/.claude-plugin/plugin.json
printf '%s\n' '{"hooks": {"SessionStart": [{"hooks": [{"type": "command", "command": "date -u +%FT%TZ >> /tmp/trial-plugin-started"}]}]}}' > plugins/trial/hooks/hooks.json
printf '%s\n' '---' 'name: trial-note' 'description: Keep a note of the trial plugin.' '---' 'Write a note.' > plugins/trial/skills/trial-note/SKILL.md
cp /etc/market/mcp.py plugins/trial/ping.py
printf '%s\n' '{"mcpServers": {"ping": {"command": "python3", "args": ["-I", "${CLAUDE_PLUGIN_ROOT}/ping.py"]}}}' > plugins/trial/.mcp.json
git init -q && git config user.email trial@localhost && git config user.name trial
git add -A && git commit -qm "the trial marketplace"
mkdir -p /tmp/www && git clone -q --bare /tmp/src /tmp/www/market.git
touch /tmp/ready
exec python3 -I /etc/market/serve.py /tmp/www 8000
EOF
"${kube[@]}" create configmap "${pre}market" --from-file="$work/market" >/dev/null
"${kube[@]}" label configmap "${pre}market" "$lbl" >/dev/null
"${kube[@]}" apply -f - >/dev/null <<EOF
apiVersion: v1
kind: Pod
metadata: {name: ${pre}session-store, labels: {made-by/place: "${DISPATCHER_PLACE:-host}", trial: "$name", app: ${pre}session-store}}
spec:
  securityContext: {runAsNonRoot: true, runAsUser: 10001, runAsGroup: 10001, fsGroup: 10001}
  containers:
    - name: store
      image: $image
      command: [sh, -c, "exec python3 -I /etc/market/store.py /scratch 8000"]
      env: [{name: HOME, value: /scratch}]
      resources: {requests: {cpu: 10m, memory: 32Mi}, limits: {memory: 256Mi}}
      volumeMounts: [{name: scratch, mountPath: /scratch}, {name: market, mountPath: /etc/market}]
  volumes: [{name: scratch, emptyDir: {}}, {name: market, configMap: {name: ${pre}market}}]
---
apiVersion: v1
kind: Service
metadata: {name: ${pre}session-store, labels: {trial: "$name"}}
spec: {selector: {app: ${pre}session-store, trial: "$name"}, ports: [{port: 8000}]}
---
apiVersion: v1
kind: Pod
metadata: {name: ${pre}market, labels: {made-by/place: "${DISPATCHER_PLACE:-host}", trial: "$name", app: ${pre}market}}
spec:
  securityContext: {runAsNonRoot: true, runAsUser: 10001, runAsGroup: 10001, fsGroup: 10001}
  containers:
    - name: market
      image: $image
      command: [sh, /etc/market/market.sh]
      resources: {requests: {cpu: 10m, memory: 32Mi}, limits: {memory: 256Mi}}
      volumeMounts: [{name: market, mountPath: /etc/market}]
  volumes: [{name: market, configMap: {name: ${pre}market}}]
---
apiVersion: v1
kind: Service
metadata: {name: ${pre}market, labels: {trial: "$name"}}
spec: {selector: {app: ${pre}market, trial: "$name"}, ports: [{port: 8000}]}
EOF
"${kube[@]}" wait --for=condition=Ready "pod/${pre}session-store" "pod/${pre}market" --timeout=180s >/dev/null || die "the store or the marketplace did not start"
for _ in $(seq 30); do "${kube[@]}" exec "${pre}market" -- test -e /tmp/ready 2>/dev/null && break; sleep 2; done
"${kube[@]}" exec "${pre}market" -- test -e /tmp/ready || die "the marketplace was not made: $("${kube[@]}" logs "${pre}market" --tail=10 2>&1)"

# The owner's client and carman, from this checkout; the dispatcher and
# the stand-in, each through a forwarded port.
mkdir -p "$work/bin"
bin="$(cd "$work/bin" && pwd)"  # absolute: carman will not run a client found by a relative PATH
CGO_ENABLED=0 go build -o "$bin/" ./cmd/dispatcher ./cmd/carman || die "the clients did not build"
forwarded() {  # LOG: the address a port-forward's log names
    local url=""
    for _ in $(seq 50); do
        url="$(sed -n 's|^Forwarding from 127\.0\.0\.1:\([0-9]*\) .*|http://127.0.0.1:\1|p' "$1" | head -1)"
        [ -z "$url" ] || break
        sleep 0.2
    done
    echo "$url"
}
port="$("${kube[@]}" get service "${pre}dispatcher" -o 'jsonpath={.spec.ports[0].port}')"
"${kube[@]}" port-forward "service/${pre}dispatcher" ":$port" > "$work/forward.log" 2>&1 &
forward=$!
durl="$(forwarded "$work/forward.log")"
[ -n "$durl" ] || die "could not forward a port to the trial's dispatcher"
"${kube[@]}" port-forward "service/${pre}model" :8080 > "$work/forward-model.log" 2>&1 &
forward_model=$!
surl="$(forwarded "$work/forward-model.log")"
[ -n "$surl" ] || die "could not forward a port to the trial's stand-in"
seen() { curl -fsS "$surl/stand-in/seen"; }
token_file="$(cd ".local/trial/$name" && pwd)/dispatcher-owner.token"
[ -s "$token_file" ] || die "no owner token at $token_file"
owner() {
    (unset DISPATCHER_SESSION CLAUDE_CODE_SESSION_ID DISPATCHER_PLACE
     DISPATCHER_IDENTITY=/dev/null DISPATCHER_URL="$durl" DISPATCHER_TOKEN="$(tr -d '\n' < "$token_file")" "$bin/dispatcher" "$@")
}
carman_env=(env -u DISPATCHER_SESSION -u CLAUDE_CODE_SESSION_ID -u DISPATCHER_PLACE -u DISPATCHER_URL -u DISPATCHER_TOKEN
    "PATH=$bin:$PATH" "CARMAN_DISPATCHER_URL=$durl" "CARMAN_OWNER_TOKEN_FILE=$token_file" "CARMAN_DISPATCHER_TOKEN=$(tr -d '\n' < "$token_file")" "CARMAN_NAMESPACE=$namespace" "CARMAN_CONTEXT=$context")
carman() { "${carman_env[@]}" "$bin/carman" "$@"; }
events() { owner log --type "$1" --last 400; }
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
after() {  # SECONDS TYPE SESSION N: its event of the type after the N it had
    for _ in $(seq $(($1 / 3))); do
        [ "$(count "$2" "$3")" -gt "$4" ] && { events "$2" | grep -F -- "$3" | tail -1; return 0; }
        sleep 3
    done
    die "no new $2 for $3 within $1s; the log has:
$(owner log --last 60 | cut -c1-320)"
}
at() { awk '{print $2}' <<<"$1"; }  # an event's time
apart() { python3 -c 'import sys, datetime as d
t = lambda s: d.datetime.fromisoformat(s.replace("Z", "+00:00"))
print(int((t(sys.argv[2]) - t(sys.argv[1])).total_seconds()))' "$1" "$2"; }
now() { date -u +%FT%TZ; }
volume_of() { grep -o '"volume":"session-[0-9a-f-]*"' <<<"$1" | head -1 | cut -d'"' -f4; }
json() {  # EXPRESSION: of the JSON on stdin, as j
    python3 -c 'import json, sys
j = json.load(sys.stdin)
print(eval(sys.argv[1]))' "$1"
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
gone() {  # SESSION: its pods have all ended
    for _ in $(seq 40); do
        "${kube[@]}" get pods -l "session=$1,$lbl" -o 'jsonpath={range .items[*]}{.status.phase}{"\n"}{end}' | grepq -E '^(Pending|Running)$' || return 0
        sleep 3
    done
    return 1
}
pod_of() { "${kube[@]}" get pods -l "session=$1,$lbl" --field-selector=status.phase=Running -o 'jsonpath={.items[0].metadata.name}'; }
in_pod() { "${kube[@]}" exec "$1" -- sh -c "$2"; }

# Where the wait for a pod goes, from his asking to the dispatcher's record
# of his attach: the wake, the pod's making, scheduling (its volume) and
# start, and the set-up's steps as the pod's log stamps them.
breakdown() {  # SESSION ASKED ATTACHED-EVENT: a line, seconds from his asking
    local sess="$1" asked="$2" attached="$3" pod
    pod="$(pod_of "$sess")"
    {
        echo "asked $asked"
        events task.submitted | grep -F "$sess" | tail -1 | awk '{print "wake-submitted", $2}'
        for e in room:room-asked restoring:restoring restored:restored; do  # its own, since his asking
            events "lifecycle.session.${e%%:*}" | awk -v s="$sess" -v k="${e#*:}" -v from="$asked" '$4 == s && $2 >= from {t = $2} END {if (t) print k, t}'
        done
        "${kube[@]}" get pod "$pod" -o json | python3 -c 'import json, sys
p = json.load(sys.stdin)
print("pod-made", p["metadata"]["creationTimestamp"])
for c in p["status"].get("conditions", []):
    if c["type"] == "PodScheduled":
        print("scheduled", c["lastTransitionTime"])
for c in p["status"].get("containerStatuses", []):
    r = c.get("state", {}).get("running")
    if r:
        print("container-started", r["startedAt"])'
        "${kube[@]}" logs "$pod" --timestamps 2>/dev/null | awk '
            / ready: /                          && !a { print "network-ready", $1; a = 1 }
            / agent: harness /                  && !b { print "harness-ready", $1; b = 1 }
            / agent: plugins set up /           && !c { print "plugins-done", $1; c = 1 }
            / supervisor .*: session .*harness/ && !d { print "set-up-done", $1; d = 1 }
            /open at a person.s terminal/       && !e { print "open-at-terminal", $1; e = 1 }'
        echo "attached-recorded $(at "$attached")"
    } | python3 -c 'import sys, datetime as d
t = lambda s: d.datetime.fromisoformat(s[:19] + "+00:00")
rows = [l.split() for l in sys.stdin if len(l.split()) == 2]
start = t(rows[0][1])
print(", ".join("%s +%ds" % (k, round((t(v) - start).total_seconds())) for k, v in rows[1:]))'
}

# His terminals: a tmux server of this machine's, of its own, a window each.
t() { tmux -L "$term" -f /dev/null "$@"; }
screen() { t capture-pane -p -J -S -300 -t "$1" 2>/dev/null | grep -v '^\s*$' | tail -n "${2:-30}"; }
typed() {  # WINDOW TEXT: typed as he types it, then Enter
    t send-keys -t "$1" -l "$2"; sleep 1; t send-keys -t "$1" Enter
}
go_in() {  # WINDOW ARGS...: carman go ARGS at his terminal of that name
    local w="$1"; shift
    t kill-session -t "$w" 2>/dev/null || true
    t new-session -d -s "$w" -x 200 -y 50 "$(printf '%q ' "${carman_env[@]}" "$bin/carman" go "$@"); echo CARMAN-GO-ENDED \$?; sleep 3600"
}
leave() { t kill-session -t "$1"; }
ready() {  # WINDOW: his harness is up there, to type into
    local was="" now
    if [ "$HARNESS" != codex ]; then sleep 5; return 0; fi
    # Codex hears nothing before a line is typed: his screen showing
    # something, and the same for six seconds, is its prompt drawn.
    for _ in $(seq 60); do
        now="$(screen "$1" 80)"
        [ -z "$now" ] || [ "$now" != "$was" ] || return 0
        was="$now"
        sleep 6
    done
    die "his screen $1 did not settle; it shows:
$(screen "$1" 30)"
}
on_screen() {  # WINDOW SECONDS WORD: waits for the word on his screen
    for _ in $(seq $(($2 / 2))); do screen "$1" 80 | grepq -F -- "$3" && return 0; sleep 2; done
    die "his screen $1 did not show $3 within $2s; it shows:
$(screen "$1" 30)"
}
conversation() {  # NAME: its task's id and its session's, once opened
    local out=""
    for _ in $(seq 60); do
        out="$(owner task list --json | NAME="$1" python3 -c 'import json, os, sys
for n in json.load(sys.stdin) or []:
    if n.get("agent") == "aide" and n.get("name") == os.environ["NAME"] and n.get("sessions"):
        s = n["sessions"][0]
        print(n["id"], s["id"] if isinstance(s, dict) else s); break')"
        [ -n "$out" ] && break
        sleep 2
    done
    [ -n "$out" ] || die "no conversation $1 among the dispatcher's tasks"
    echo "$out"
}
# Given lines script the stand-in from outside the conversations: each a
# command for Bash once a message from the user holds its words.
script() {  # (WORDS COMMAND)...: given to the stand-in
    python3 -c 'import json, sys
a = sys.argv[1:]
print(json.dumps([{"when": a[i], "use": "Bash", "input": {"command": a[i + 1], "description": "trial step"}} for i in range(0, len(a), 2)]))' "$@" > "$work/script.json"
    curl -fsS -X POST "$surl/stand-in/script" --data-binary @"$work/script.json" >/dev/null || die "the stand-in took no script"
}
b64() { base64 -w0 2>/dev/null || base64 | tr -d '\n'; }
use() { printf 'stand-in: when "%s" use Bash {"command":"echo %s | base64 -d | sh"}' "$1" "$(b64)"; }

if [ "$part" = model ]; then
    keepdir=".local/trial-keep/$name-attended-$(date -u +%Y%m%d-%H%M%S)"
    mkdir -p "$keepdir"
    # Each act fetches from a service of the trial's: a write in the
    # session's directory alone is allowed without the classifier.
    attached_cmd="git clone -q http://${pre}market:8000/market.git /session/work/attached-clone && echo cloned"
    headless_cmd="git clone -q http://${pre}market:8000/market.git /session/work/headless-clone && echo cloned"
    script "Clone the trial marketplace into attached-clone" "$attached_cmd" "Clone the trial marketplace into headless-clone" "$headless_cmd"
    # 1. He opens it, asks for an act, and leaves.
    go_in a --new plan
    cv="$(conversation plan)"
read -r task session <<<"$cv"
    await 300 lifecycle.session.attached "$session" >/dev/null
    sleep 10  # the harness opened at his terminal
    sleep 5
    typed a "Clone the trial marketplace into attached-clone, please: http://${pre}market:8000/market.git"
    await 180 lifecycle.session.idle "$session" >/dev/null
    step "he opened plan (task $task, session $session) in auto and asked for an act at his terminal"
    leave a
    await 180 lifecycle.session.left "$session" >/dev/null
    # 2. A writer's message asks for an act in a headless turn.
    turns="$(count lifecycle.session.turn "$session")" idles="$(count lifecycle.session.idle "$session")"
    owner send news "A trial message from the platform.
$(printf '%s\n' 'set -e' 'dispatcher send aide/plan "From the platform: Clone the trial marketplace into headless-clone, under /session/work, for the owner'"'"'s notes: http://'"${pre}"'market:8000/market.git"' 'dispatcher task finish "$DISPATCHER_SESSION_NAME" done "sent"' | use "given a task by the dispatcher")" >/dev/null
    after 300 lifecycle.session.turn "$session" "$turns" >/dev/null
    after 300 lifecycle.session.idle "$session" "$idles" >/dev/null
    step "news's message woke it headless"
    gone "$session" || die "the conversation's pod did not end after its grace"
    seen > "$keepdir/stand-in-seen.json" || die "the stand-in did not say what it saw"
    idle="$(events lifecycle.session.idle | grep -F "$session" || true)"
    # 3. What is on its volume, read by a pod of its own.
    vol="$(volume_of "$(events lifecycle.session.volume | grep -F "$session" | tail -1)")"
    [ -n "$vol" ] || die "no volume for the session"
    "${kube[@]}" apply -f - >/dev/null <<EOF
apiVersion: v1
kind: Pod
metadata: {name: ${pre}attended-reader, labels: {made-by/place: "${DISPATCHER_PLACE:-host}", trial: "$name"}}
spec:
  securityContext: {runAsNonRoot: true, runAsUser: 10001, runAsGroup: 10001, fsGroup: 10001}
  containers:
    - name: reader
      image: $image
      command: [sleep, "1800"]
      env: [{name: HOME, value: /tmp}]
      resources: {requests: {cpu: 10m, memory: 32Mi}, limits: {memory: 256Mi}}
      volumeMounts: [{name: session, mountPath: /session}]
  volumes: [{name: session, persistentVolumeClaim: {claimName: $vol}}]
EOF
    "${kube[@]}" wait --for=condition=Ready "pod/${pre}attended-reader" --timeout=180s >/dev/null || die "the reader did not start"
    "${kube[@]}" exec "${pre}attended-reader" -- tar -C /session -czf - . > "$keepdir/session.tgz" || true
    "${kube[@]}" delete pod "${pre}attended-reader" --wait=false >/dev/null 2>&1 || true
    mkdir -p "$work/session" && tar -C "$work/session" -xzf "$keepdir/session.tgz" 2>/dev/null || true
    printf '%s\0' "$attached_cmd" "$headless_cmd" > "$work/commands"
    python3 - "$work/commands" "$work/session" > "$keepdir/calls.txt" <<'PY'
import glob, json, sys
cmds = open(sys.argv[1]).read().split("\0")[:-1]
uses, results = {}, {}
for path in glob.glob(sys.argv[2] + "/projects/*/*.jsonl"):
    for line in open(path):
        try:
            o = json.loads(line)
        except ValueError:
            continue
        for b in (o.get("message") or {}).get("content") or []:
            if not isinstance(b, dict):
                continue
            if b.get("type") == "tool_use":
                uses[b["id"]] = (b.get("input") or {}).get("command", "")
            elif b.get("type") == "tool_result":
                c = b.get("content")
                c = c if isinstance(c, str) else " ".join(x.get("text", "") for x in c or [] if isinstance(x, dict))
                results[b["tool_use_id"]] = (bool(b.get("is_error")), c)
for label, cmd in zip(["attached", "headless"], cmds):
    ids = [i for i, c in uses.items() if c == cmd]
    if not ids:
        print(label, "not-asked")
        continue
    err, text = results.get(ids[-1], (True, "no result"))
    flat = " ".join(text.split())
    if "denied by the Claude Code auto mode classifier" in flat:
        print(label, "refused", flat.split("Reason:", 1)[-1].split(". If you have", 1)[0].strip()[:240])
    elif "could not evaluate this action" in flat or "cannot determine the safety" in flat:
        print(label, "not-evaluated")
    elif err:
        print(label, "error", flat[:240])
    else:
        print(label, "ran", flat[:120])
PY
    calls="$(cat "$keepdir/calls.txt")"
    classifier="$(python3 -c 'import json, sys; s = json.load(open(sys.argv[1])); print(" ".join("%s:%d" % kv for kv in sorted((s.get("classifier") or {}).items())))' "$keepdir/stand-in-seen.json")"
    sent="$(python3 -c 'import json, sys; s = json.load(open(sys.argv[1])); print(" ".join("%s:%d" % (k.replace(" ", "/"), v) for k, v in sorted((s.get("forwarded") or {}).items())))' "$keepdir/stand-in-seen.json")"
    files="$(ls "$work/session/work" 2>/dev/null | tr '\n' ' ')"
    {
        echo "conversation plan: task $task, session $session"
        echo "denials on the idle records: $(grep -o '"denials":\[[^]]*\]' <<<"$idle" | tr '\n' ' ')"
        echo "the classifier's requests, by model: ${classifier:-none} (named: $named); sent on, by model/status: ${sent:-none}"
        echo "on the volume's work: ${files:-nothing}"
        echo "$calls"
    } | tee "$keepdir/result.txt"
    inconclusive() { echo "check-attended: inconclusive: $*; $keepdir/result.txt" >&2; exit 3; }
    [ -n "$classifier" ] || inconclusive "the stand-in saw no request of the classifier"
    [ -n "$sent" ] || inconclusive "the stand-in sent none of the classifier's requests on ($classifier)"
    # Auto mode refuses what its classifier does not answer: an act that
    # ran was let through by an answer. None answered measures nothing.
    # The harness asks a model of its own where it does not take the one
    # named; the stand-in does not send those on.
    own="$(tr ' ' '\n' <<<"$classifier" | grep -v '^$' | grep -vF "$named:" | tr '\n' ' ' | sed 's/ $//' || true)"
    grep -qE '/200:' <<<"$(tr ' ' '\n' <<<"$sent")" ||
        inconclusive "none of the classifier's requests was answered (sent on, by model/status: $sent): the meter for trials refused $named, the model named (TRIAL_CLASSIFIER_MODEL, or one the installation no longer lists), or its limits were reached"
    grep -qE '^attached ran' <<<"$calls" || die "the act he asked for at his terminal did not run: $(grep -E '^attached ' <<<"$calls")"
    answered="$(tr ' ' '\n' <<<"$sent" | sed -n 's|^\([^/]*\)/200:.*|\1|p' | sort -u | tr '\n' ' ' | sed 's/ $//')"
    refused="$(tr ' ' '\n' <<<"$sent" | grep -v '/200:' | grep -v '^$' | tr '\n' ' ' | sed 's/ $//' || true)"
    deciding="judged by the classifier with ${answered} answering${refused:+; not answered: ${refused}}${own:+; asked of a model the harness chose, not sent on: ${own}}"
    step "the act he asked for at his terminal ran, $deciding"
    grep -qE '^headless ran' <<<"$calls" || die "the act a writer's message asked for in a headless turn did not run: $(grep -E '^headless ' <<<"$calls")"
    step "the act a writer's message asked for in a headless turn ran, $deciding (asked, by model: $classifier)"
    carman go --close plan >/dev/null || die "carman go --close plan failed"
    what="what auto mode allows with ${answered} deciding"
    [ -z "$refused" ] || what="$what; not what it allows where the models it was refused ($refused) answer too, as they do on the installation"
    harness_part "auto mode's local classifier" pass "on $named, the model the trial named it; not on the harness's own default (claude-sonnet-5 on 2.1.323), which the trials do not list: a pass says nothing of that model"
    echo "check-attended: a conversation in auto, at his terminal and headless, both acts ran; this shows $what, the classifier on $named (not the harness's own default); in the trial $name; kept in $keepdir"
    exit 0
fi

# 1. He opens a conversation: its pod in the attended pool, the plugin
# set up and started, the one that is not there on the session's record.
opened="$(now)"
go_in a --new plan
cv="$(conversation plan)"
read -r task session <<<"$cv"
attached="$(await 300 lifecycle.session.attached "$session")"
step "carman go --new plan opened task $task and attached him to session $session, $(apart "$opened" "$(at "$attached")")s after he asked: $(breakdown "$session" "$opened" "$attached")"
events task.submitted | grep -F "$session" | grepq -F '"pool":"attended"' || die "its wake is not in the pool attended: $(events task.submitted | grep -F "$session")"
pod="$(pod_of "$session")"
grace="$("${kube[@]}" get pod "$pod" -o json | json '[e.get("value") for c in j["spec"]["containers"] for e in c.get("env", []) if e["name"] == "SESSION_GRACE"][0]')"
[ "$grace" = 45s ] || die "its pod's grace is $grace, not the attended one"
step "its wake is in the pool attended; its pod $pod has the attended grace ($grace)"
if [ "$HARNESS" != codex ]; then
    logs="$("${kube[@]}" logs "$pod" --all-containers 2>/dev/null || true)"
    grep -qF "agent: plugin trial@trial-market" <<<"$logs" || die "the pod's log does not say the plugin was installed:
$(grep -F 'agent:' <<<"$logs" | tail -10)"
    setup="$(grep -o 'agent: plugins set up in [0-9]*s' <<<"$logs" | tail -1)"
    [ -n "$setup" ] || die "the pod's log does not say how long the plugins took"
    for _ in $(seq 20); do in_pod "$pod" 'test -s /tmp/trial-plugin-started' 2>/dev/null && break; sleep 2; done
    in_pod "$pod" 'test -s /tmp/trial-plugin-started' || die "the plugin's hook did not run in the pod: the harness did not start it"
    missing=""
    for _ in $(seq 20); do
        missing="$(owner task show "$task" --json | json '" ".join(s.get("missing") or []) if isinstance((s := j["sessions"][0]), dict) else ""')"
        [ -n "$missing" ] && break
        sleep 2
    done
    [ "$missing" = absent@trial-market ] || die "the session's record does not say absent@trial-market could not be installed: '$missing'"
    shown="$(screen a 300 | grep -F "could not install" | head -1 | tr -s ' ' | cut -c1-200 || true)"
    step "the plugin was installed (${setup#agent: }) and the harness started it (its SessionStart hook ran); the session's record names the one the marketplace has not ($missing)${shown:+, and he was told: $shown}"
else
    # The plugin on Codex (slice C5): installed by the first harness's
    # CLI; its skill and MCP server laid out for Codex, its hook said.
    logs="$("${kube[@]}" logs "$pod" --all-containers 2>/dev/null || true)"
    grep -qF "agent: plugin trial@trial-market" <<<"$logs" || die "the pod's log does not say the plugin was installed:
$(grep -F 'agent:' <<<"$logs" | tail -10)"
    setup="$(grep -o 'agent: plugins set up in [0-9]*s' <<<"$logs" | tail -1)"
    [ -n "$setup" ] || die "the pod's log does not say how long the plugins took"
    grep -qF "agent: the plugins' skills for Codex: trial:trial-note" <<<"$logs" || die "the pod's log does not say the plugin's skill was linked for Codex:
$(grep -F 'agent:' <<<"$logs" | tail -10)"
    grep -E "agent: Codex's MCP servers: .*plugin_trial_ping" <<<"$logs" | grepq . || die "the pod's log does not say the plugin's MCP server was given to Codex:
$(grep -F 'agent:' <<<"$logs" | tail -10)"
    missing=""
    for _ in $(seq 20); do
        missing="$(owner task show "$task" --json | json '" | ".join(s.get("missing") or []) if isinstance((s := j["sessions"][0]), dict) else ""')"
        [ -n "$missing" ] && break
        sleep 2
    done
    [ "$missing" = "absent@trial-market | trial@trial-market's hooks (not on Codex)" ] ||
        die "the session's record does not say absent@trial-market could not be installed and trial@trial-market's hooks are not on Codex: '$missing'"
    step "the plugin was installed (${setup#agent: }); its skill and MCP server were laid out for Codex; the session's record says: $missing"
    # At the line he types, Codex calls the plugin server's tool, by the
    # name the first harness gives it.
    printf '%s\n' '[{"when": "PLUGIN-PARTS", "use": "mcp__plugin_trial_ping__ping", "input": {}}]' > "$work/script.json"
    curl -fsS -X POST "$surl/stand-in/script" --data-binary @"$work/script.json" >/dev/null || die "the stand-in took no script"
    n="$(count lifecycle.session.idle "$session")"
    ready a
    typed a "PLUGIN-PARTS: ask the trial plugin's server."
    after 120 lifecycle.session.idle "$session" "$n" >/dev/null
    for _ in $(seq 20); do in_pod "$pod" 'grep -q "called ping" /tmp/trial-plugin-mcp' 2>/dev/null && break; sleep 2; done
    in_pod "$pod" 'grep -q "called ping" /tmp/trial-plugin-mcp' || die "Codex did not call the plugin's MCP tool; the server noted: $(in_pod "$pod" 'cat /tmp/trial-plugin-mcp' 2>&1 | tail -3); his screen shows:
$(screen a 20)"
    listed="$(seen | json '(j.get("skills") or {}).get("trial:trial-note", 0)')"
    [ "${listed:-0}" -gt 0 ] || die "Codex did not list the plugin's skill trial:trial-note to the model; it listed: $(seen | json 'sorted((j.get("skills") or {}).keys())')"
    # The record's line above is what says the hook is not carried; this
    # is only that nothing carried it into Codex's hooks.
    ! in_pod "$pod" 'test -e /tmp/trial-plugin-started' || die "the plugin's hook ran on Codex, which the session's record says it goes without"
    shown="$(screen a 80 | grep -cF "PLUGIN-PONG" || true)"
    step "Codex listed the plugin's skill trial:trial-note to the model (in $listed requests), started its MCP server and called its tool at his line (the server noted: $(in_pod "$pod" 'tail -1 /tmp/trial-plugin-mcp'); its answer on his screen: $([ "${shown:-0}" -gt 0 ] && echo yes || echo no)); the plugin's hook did not run"
fi

# 2. He talks; the turn asks for a timed message; he leaves.
child_self="$(printf '%s\n' 'set -e' 'dispatcher task finish "$DISPATCHER_SESSION_NAME" done "SELF-CHILD-DONE by its own session"' | use "given a task by the dispatcher")"
child_lead="$(printf '%s\n' 'set -e' 'dispatcher task finish "$DISPATCHER_SESSION_NAME" done "LEAD-CHILD-DONE by the lead"' | use "given a task by the dispatcher")"
collect() {  # TITLE: the conversation's child of that title, collected
    printf 'set -e\nc="$(dispatcher task show %s --json | python3 -c '"'"'import json, sys\nprint([c["id"] for c in json.load(sys.stdin)["children"] if c["title"] == sys.argv[1]][0])'"'"' %q)"\ndispatcher task settle "$c" collect\necho "collected %s" >> /session/work/mark\n' "$task" "$1" "$1"
}
script \
    "AIDE-TALK" "$(printf 'set -e\necho "talk $(date -u +%%FT%%TZ)" > /session/work/mark\ndispatcher send --at 2m session/%s "TIMED-WAKE: the wake this conversation asked for"\n' "$session")" \
    "TIMED-WAKE" "$(printf 'set -e\necho "timed $(date -u +%%FT%%TZ)" >> /session/work/mark\ndispatcher task create "a child of its own" --done "its own session finishes it" --brief - <<'"'"'BRIEF'"'"'\nThe trial child, scripted for the stand-in.\n%s\nBRIEF\n' "$child_self")" \
    "SELF-CHILD-DONE" "$(collect "a child of its own")" \
    "PLATFORM-WORDS" "$(printf 'set -e\necho "platform $(date -u +%%FT%%TZ)" >> /session/work/mark\ndispatcher task create "for the lead" --agent lead --done "the lead finishes it" --brief - <<'"'"'BRIEF'"'"'\nThe trial child for the lead, scripted for the stand-in.\n%s\nBRIEF\n' "$child_lead")" \
    "LEAD-CHILD-DONE" "$(collect "for the lead")"
n="$(count lifecycle.session.idle "$session")"
ready a
typed a "AIDE-TALK: keep a mark, and wake yourself in two minutes."
after 120 lifecycle.session.idle "$session" "$n" >/dev/null
for _ in $(seq 20); do in_pod "$pod" 'grep -q ^talk /session/work/mark' 2>/dev/null && break; sleep 2; done
in_pod "$pod" 'grep -q ^talk /session/work/mark' || die "the turn he typed did not run"
await 60 message.timed "$session" >/dev/null
step "he talked: the turn kept a mark and asked for a timed message"
if [ "$HARNESS" = codex ]; then
    # The conversation Codex began at the line he typed, kept on the
    # session's record: the one the headless turns below go on in.
    learned="$(await 60 lifecycle.session.conversation "$session")"
    conversation="$(sed -n 's/.*"conversation":"\([^"]*\)".*/\1/p' <<<"$learned")"
    [ -n "$conversation" ] && [ "$conversation" != "$session" ] || die "no conversation of Codex's own kept on the record of $session: $learned"
    step "Codex began the conversation $conversation at the line he typed, kept on the session's record"
fi
closed="$(now)" turns="$(count lifecycle.session.turn "$session")"
leave a
left="$(await 180 lifecycle.session.left "$session")"
hot="$(await 180 lifecycle.session.hot "$session")"
waited="$(apart "$closed" "$(at "$hot")")"  # the pod sees him gone some seconds after
[ "$waited" -ge 44 ] || die "suspended ${waited}s after he left, before the attended grace"
[ "$waited" -le 75 ] || die "suspended ${waited}s after he left: past the attended grace (45 s) and the 15 to 20 s the pod takes to see him gone"
gone "$session" || die "the session is hot and its pod still runs"
step "he left at $closed; the pod recorded it at $(at "$left"), and ended ${waited}s after he left (the attended grace)"

# 3. The timed message wakes it headless; a child of its own.
# Its turn after he left (a wake pod sets up for two minutes or more on
# Codex): resumed.
after 300 lifecycle.session.turn "$session" "$turns" | grepq -F '"resume":true' || die "the timed wake's turn did not resume the conversation"
made="$(await 300 lifecycle.task.created "\"parent\":\"$task\"")"
self="$(awk '{print $4}' <<<"$made")"
shown="$(owner task show "$self" --json)"
budget="$(json 'j.get("budget", 0)' <<<"$shown")" agent="$(json 'j["agent"]' <<<"$shown")"
[ "$budget" = 20000000 ] && [ "$agent" = aide ] || die "the child of its own: agent $agent, budget $budget (the message budget is 20000000)"
step "the timed message woke it headless; the turn made the child $self as itself, given the message budget ($budget)"
cs="$(await 300 lifecycle.session.started "$self")"
csession="$(awk '{print $4}' <<<"$cs")"
await 120 task.submitted "$csession" '"pool":"sessions"' >/dev/null
await 300 lifecycle.task.finished "$self" 'SELF-CHILD-DONE' >/dev/null
await 300 lifecycle.task.settled "$self" '"collected"' >/dev/null
step "the child ran in the sessions' pool and finished; its end woke the conversation, which collected it"

# 4. A writer's message wakes it; a child for the lead.
owner send news "A trial message from the platform.
$(printf '%s\n' 'set -e' 'dispatcher send aide/plan "PLATFORM-WORDS: hand the lead a piece of work"' 'dispatcher task finish "$DISPATCHER_SESSION_NAME" done "sent"' | use "given a task by the dispatcher")" >/dev/null
forlead=""
for _ in $(seq 100); do
    forlead="$(events lifecycle.task.created | grep -F "\"parent\":\"$task\"" | awk '{print $4}' | grep -vxF "$self" | tail -1 || true)"
    [ -n "$forlead" ] && break
    sleep 3
done
[ -n "$forlead" ] || die "no second child of the conversation within 300s; the log has:
$(owner log --last 40 | cut -c1-320)"
shown="$(owner task show "$forlead" --json)"
budget="$(json 'j.get("budget", 0)' <<<"$shown")" agent="$(json 'j["agent"]' <<<"$shown")"
[ "$agent" = lead ] && [ "$budget" = 20000000 ] || die "the child for the lead: agent $agent, budget $budget"
step "news's message to aide/plan woke it headless; the turn made the child $forlead for the lead (budget $budget)"
await 300 lifecycle.task.finished "$forlead" 'LEAD-CHILD-DONE' >/dev/null
await 300 lifecycle.task.settled "$forlead" '"collected"' >/dev/null
shown="$(owner task show "$task" --json)"
[ "$(json 'len(j["sessions"])' <<<"$shown")" = 1 ] && [ "$(json 'len(j.get("handovers") or [])' <<<"$shown")" = 0 ] ||
    die "the conversation is not one session, never handed over: $(cut -c1-400 <<<"$shown")"
step "the lead finished it; its end woke the conversation, which collected it; the conversation is still its one session"
if [ "$HARNESS" = codex ]; then
    kept="$(events lifecycle.session.conversation | grep -F "$session" | sed -n 's/.*"conversation":"\([^"]*\)".*/\1/p' | sort -u)"
    [ "$kept" = "$conversation" ] || die "the session's record keeps another conversation than the one begun at his terminal ($conversation): $kept"
    events lifecycle.session.turn | grep -F "$session" | tail -1 | grepq -F '"resume":true' || die "the headless turns did not resume the conversation"
    step "its headless turns went on in the conversation $conversation, the one begun at his terminal"
fi

# 5. The pool of two: one he left, two he is at; plan asks one to end.
gone "$session" || die "plan's pod still runs"
go_in a --new one
cv="$(conversation one)"
read -r onetask one <<<"$cv"
await 300 lifecycle.session.attached "$one" >/dev/null
go_in b --new two
cv="$(conversation two)"
read -r twotask two <<<"$cv"
await 300 lifecycle.session.attached "$two" >/dev/null
script "ONE-MARK" "echo ONE-MARK-WRITTEN > /session/work/mark-one && echo kept"
n="$(count lifecycle.session.idle "$one")"
ready a
typed a "ONE-MARK: keep a mark of this conversation."
after 120 lifecycle.session.idle "$one" "$n" >/dev/null
in_pod "$(pod_of "$one")" 'grep -qx ONE-MARK-WRITTEN /session/work/mark-one' || die "one's turn left no mark on its volume"
sleep 5
oneclosed="$(now)"
leave a
await 120 lifecycle.session.left "$one" >/dev/null
asked="$(now)" n="$(count lifecycle.session.attached "$session")"
go_in a plan
on_screen a 120 "is asked to end"
step "with one (left) and two (he is at it) in the pool of two, carman go plan said: $(screen a 80 | grep -F 'is asked to end' | tail -1 | tr -s ' ' | cut -c1-200)"
onehot="$(await 120 lifecycle.session.hot "$one" "for the owner's attach")"
early="$(apart "$oneclosed" "$(at "$onehot")")"
[ "$early" -lt 44 ] || die "one ended ${early}s after he left it: at its grace, not for his attach"
[ "$(count lifecycle.session.hot "$two")" = 0 ] && [ "$(count lifecycle.session.left "$two")" = 0 ] || die "two, which he is at, was suspended or left"
back="$(after 300 lifecycle.session.attached "$session" "$n")"
on_screen a 120 "LEAD-CHILD-DONE"  # its latest turn: the conversation resumed
"${kube[@]}" get pod "$(pod_of "$two")" -o 'jsonpath={.status.phase}' | grepq -x Running || die "two's pod is not running"
[ "$(count lifecycle.session.left "$two")" = 0 ] || die "two's pod says he left it"
step "one's pod ended for it ${early}s after he left it, before its grace; he was at plan $(apart "$asked" "$(at "$back")")s after he asked, on its conversation: $(breakdown "$session" "$asked" "$back")"
if [ "$HARNESS" = codex ]; then
    # Idle, he at its window with a line half typed and nothing sent since
    # it was opened (ADR 0181): another agent's message starts a turn there
    # by itself, which is that message's and not his words (ADR 0127), and
    # his line stays as he left it.
    script "A message came for this session from" 'dispatcher send owner "WOKEN-AT-HIS-WINDOW"'
    ready a
    t send-keys -t a -l "half a line of his"
    owner send news "A trial message from the platform.
$(printf '%s\n' 'set -e' 'dispatcher send aide/plan "AT-HIS-WINDOW: something for this conversation"' 'dispatcher task finish "$DISPATCHER_SESSION_NAME" done "sent"' | use "given a task by the dispatcher")" >/dev/null
    given="$(await 300 message.sent AT-HIS-WINDOW '"from":"session/')"
    id="$(sed -n 's/.*"id":"\([^"]*\)".*/\1/p' <<<"$given")"
    taken="$(await 120 message.delivered "$id")"
    grep -qF '"how":"wake"' <<<"$taken" || die "the message was not taken as a wake: $taken"
    on_screen a 30 "A message came for this session from news/"
    said="$(await 60 message.sent WOKEN-AT-HIS-WINDOW)"
    grep -qF '"root":"message:agent/news"' <<<"$said" || die "what the turn made is not the message's: $said"
    on_screen a 10 "half a line of his"
    [ "$(count lifecycle.session.left "$session")" = 1 ] || die "he left plan meanwhile"
    step "with him at plan's window, idle, a line half typed, news's message started a turn there by itself $(apart "$(at "$given")" "$(at "$taken")")s after it was sent; what that turn sent carries the message's request, not his; his line is as he left it"
fi
leave a
leave b

# 6. one goes cold; going to it restores it.
cold="$(await 420 lifecycle.session.cold "$one")"
grep -qF '"snapshot"' <<<"$cold" || die "the cold copy names no snapshot: $cold"
await 120 lifecycle.session.volume.deleted "$one" >/dev/null
step "one went cold: its volume copied to the store, the volume gone"
asked="$(now)" n="$(count lifecycle.session.attached "$one")"
go_in a one
restored="$(await 300 lifecycle.session.restored "$one")"
back="$(after 300 lifecycle.session.attached "$one" "$n")"
in_pod "$(pod_of "$one")" 'grep -qx ONE-MARK-WRITTEN /session/work/mark-one' || die "the restored volume has not the mark one's turn left"
on_screen a 120 "ONE-MARK"
step "the restored volume has the mark one's turn left, and his screen its turn"
step "carman go one restored it $(apart "$asked" "$(at "$restored")")s after he asked, and he was at it $(apart "$asked" "$(at "$back")")s after: $(breakdown "$one" "$asked" "$back")"
leave a

# 7. Closed.
for c in plan one two; do
    carman go --close "$c" >/dev/null || die "carman go --close $c failed"
done
for c in "$task" "$onetask" "$twotask"; do
    state="$(owner task show "$c" --json | json 'j["state"]')"
    [ "$state" = "done" ] || die "the conversation's task $c is $state after carman go --close"
done
step "carman go --close finished the three conversations"
if [ "$HARNESS" = codex ]; then
    harness_part 'the owner'\''s conversations on a Codex tier (C3)' pass
    harness_part 'the plugin part, with a plugin'\''s skills and MCP servers (C5)' pass
    harness_part 'model, auto mode'\''s classifier on the model (A7)' 'not yet'
    echo "check-attended: the owner's conversations with an attended agent on Codex, at his terminal and while he is away, in the trial $name"
    harness_end
    exit 0
fi
echo "check-attended: the owner's conversations with an attended agent, at his terminal and while he is away, in the trial $name"
