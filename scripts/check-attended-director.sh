#!/usr/bin/env bash
# The directing session as an attended conversation that shares a standing
# agent's work tree (ADR 0119), in one sandbox trial: a
# standing agent `platform`, an attended agent `director` with
# `workFrom: platform` and a grant for the lifecycle agent `w`, a real
# harness, and the stand-in for the model (no model is asked), scripted by
# the messages each turn reads.
#
# Tried, in order:
#   1. the standing pod's ~/work and ~/.claude/projects, removed before the
#      conversation's first pod mounts them, are not left root-owned: the
#      standing agent can write both after it (the kubelet makes a missing
#      subpath);
#   2. carman go --new opens the conversation in /home/agent/work; its pod
#      mounts the standing home's work tree read-write and its transcripts
#      read-only, and nothing else of that home; he leaves, and a grace
#      later its pod is gone (hot);
#   3. a message from a standing session wakes it headless: in its turn it
#      reads what the standing pod wrote in the tree, uses the standing
#      pod's worktree, makes one of its own, cannot write the transcripts,
#      adds a queue item for `w`, makes a child, and writes to the standing
#      session;
#   4. the child's pod mounts the tree and commits in the director's
#      worktree; its end wakes the conversation, which merges the branch
#      with --no-ff;
#   5. in the standing pod: the director's and the child's files, the
#      director's worktree usable, the merge on main, all owned by the
#      standing agent's user; the director's message read there;
#   6. the queue item ran as w's task, given by the director's session;
#   7. after its last turn the conversation's pod is gone again (hot).
# The Job policy is cluster-scoped and a trial does not make it (trial.sh
# drops it); `scripts/check-dispatcher-admission.sh CONTEXT` tries it as
# server dry runs on the installation's cluster.
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-attended-director.sh CONTEXT [--keep]
#   TRIAL_MODEL=URL TRIAL_AGENT_BASE=IMAGE scripts/check-attended-director.sh CONTEXT model [--keep]
#
# IMAGE is an agent image with the harness, git, tmux and python3 (the
# model part also Go, on the path or at /opt/dev-tools/bin). Needs tmux
# here: carman go runs in a tmux server of its own, as the owner's
# terminal. The trial is taken down at the end unless --keep.
#
# The model part (M1; URL: the installation's meter for trials, ADR 0065)
# is for the directing session to run, not the builder: the conversation
# on the cheapest model the meter allows, in permissionMode auto, headless,
# is given a brief by the owner's message: make a child that does a
# builder's round (a worktree on a slice branch of a small Go module in the
# shared tree, an edit, go test, a commit, and a kubectl --context sandbox
# check, whatever it answers), then, woken by the child's end, merge the
# branch with --no-ff and run the tests on main. It records the denials on
# the sessions' idle records and the meter's counts, and passes when the
# merge is on main with both parents and the tests pass there; it fails
# when the round or the merge did not happen; it ends inconclusive (exit 3)
# when the meter refused the model, or an act was refused because auto
# mode's classifier could not be asked. The transcripts, the log and the
# result are kept in .local/trial-keep/NAME-director-TIME.
set -euo pipefail
cd "$(dirname "$0")/.."
die() { echo "check-attended-director: $*" >&2; exit 1; }
context="${1:-}" part=stand-in keep=""
for a in "${@:2}"; do case "$a" in model) part=model ;; --keep) keep=--keep ;; *) die "say: [model] [--keep], not $a" ;; esac; done
step() { echo "ok $(date -u +%H:%M:%S): $*"; }
[ -n "$context" ] || die "say: [TRIAL_MODEL=URL] TRIAL_AGENT_BASE=IMAGE scripts/check-attended-director.sh CONTEXT [model] [--keep]"
[ "$part" != model ] || [ -n "${TRIAL_MODEL:-}" ] || die "the model part needs TRIAL_MODEL, the installation's meter for trials"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an agent image with the harness"
for c in go python3 base64 tmux kubectl; do command -v "$c" >/dev/null || die "$c is not here"; done
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
work=".local/trial/$name/director"
rm -rf "$work" && mkdir -p "$work"
lbl="trial=$name"
model=claude-haiku-5-5

# The director in auto for the model part (as the installation has it);
# on the stand-in in bypass, as its script runs what auto would send to a
# classifier. The trial drops the Job policy, which workFrom needs
# rendered (dispatcher.jobPolicy).
mode="$([ "$part" = model ] && echo auto || echo bypassPermissions)"
cat > "$work/values.yaml" <<EOF
backup: {enabled: false}
agents:
  - name: platform
    interactive: true
    model: $model
    storage: 1Gi
    writtenBy: [director]
    resources:
      requests: {cpu: 100m, memory: 256Mi}
      limits: {memory: 768Mi}
  - name: director
    lifecycle: attended
    tools: all
    permissionMode: $mode
    models: [$model]
    workFrom: platform
    writtenBy: [platform]
    addsItems: 2
    addsBudget: 20000000
  - name: w
    lifecycle: sessions
    takesMessages: true
    tools: all
    models: [$model]
    writtenBy: [director]
dispatcher:
  jobPolicy: true
  queue:
    enabled: true
    agent: w
    running: 1
    model: $model
    strongest: claude-opus-5-5
sessions:
  grace: 20s
  volume: {size: 1Gi, madeElsewhere: true}
  resources:
    requests: {memory: 256Mi, cpu: 50m}
    limits: {memory: $([ "$part" = model ] && echo 1536Mi || echo 768Mi)}
  maxRunning: 4
  attended: {grace: 20s, maxRunning: 2}
EOF
TRIAL_PROXY=1 TRIAL_MODEL="$([ "$part" = model ] && echo "$TRIAL_MODEL")" TRIAL_VALUES="$work/values.yaml" scripts/trial.sh "$context" up | tail -1
maker="" forward="" term="director-$name"
finish() {
    tmux -L "$term" kill-server 2>/dev/null || true
    [ -z "$maker" ] || kill "$maker" 2>/dev/null || true
    [ -z "$forward" ] || kill "$forward" 2>/dev/null || true
    if [ "$keep" = --keep ]; then
        echo "the trial is kept: scripts/trial.sh $context down"
    else
        scripts/trial.sh "$context" down >/dev/null 2>&1 || true
    fi
}
trap finish EXIT

# The owner's client and carman, from this checkout, through one forwarded port.
mkdir -p "$work/bin"
bin="$(cd "$work/bin" && pwd)"
CGO_ENABLED=0 go build -o "$bin/" ./cmd/dispatcher ./cmd/carman || die "the clients did not build"
port="$("${kube[@]}" get service "${pre}dispatcher" -o 'jsonpath={.spec.ports[0].port}')"
"${kube[@]}" port-forward "service/${pre}dispatcher" ":$port" > "$work/forward.log" 2>&1 &
forward=$!
durl=""
for _ in $(seq 50); do
    durl="$(sed -n 's|^Forwarding from 127\.0\.0\.1:\([0-9]*\) .*|http://127.0.0.1:\1|p' "$work/forward.log" | head -1)"
    [ -z "$durl" ] || break
    sleep 0.2
done
[ -n "$durl" ] || die "could not forward a port to the trial's dispatcher"
token_file="$(cd ".local/trial/$name" && pwd)/dispatcher-owner.token"
[ -s "$token_file" ] || die "no owner token at $token_file"
owner() {
    (unset DISPATCHER_SESSION CLAUDE_CODE_SESSION_ID DISPATCHER_PLACE
     DISPATCHER_IDENTITY=/dev/null DISPATCHER_URL="$durl" DISPATCHER_TOKEN="$(tr -d '\n' < "$token_file")" "$bin/dispatcher" "$@")
}
carman_env=(env -u DISPATCHER_SESSION -u CLAUDE_CODE_SESSION_ID -u DISPATCHER_PLACE -u DISPATCHER_URL -u DISPATCHER_TOKEN
    "PATH=$bin:$PATH" "CARMAN_DISPATCHER_URL=$durl" "CARMAN_OWNER_TOKEN_FILE=$token_file" "CARMAN_DISPATCHER_TOKEN=$(tr -d '\n' < "$token_file")" "CARMAN_NAMESPACE=$namespace" "CARMAN_CONTEXT=$context")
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
has() { grep -qF -- "$2" <<<"$1" || die "expected \"$2\" in:
$1"; }
volume_of() { grep -o '"volume":"session-[0-9a-f-]*"' <<<"$1" | head -1 | cut -d'"' -f4; }
make_volumes() {  # as check-session-life.sh: the volumes the dispatcher names, made here
    local seen="$work/volumes.seen" line vol
    touch "$seen"
    while true; do
        events lifecycle.session.volume 2>/dev/null | grep -F 'elsewhere' | while read -r line; do
            vol="$(volume_of "$line")"
            [ -n "$vol" ] && ! grep -qxF "make $vol" "$seen" || continue
            printf 'apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: %s, labels: {trial: "%s", lifecycle: session}}\nspec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}\n' "$vol" "$name" |
                "${kube[@]}" apply -f - >/dev/null && echo "make $vol" >> "$seen"
        done || true
        sleep 3
    done
}
make_volumes &
maker=$!
gone() {  # SESSION: its pods have all ended
    for _ in $(seq 40); do
        "${kube[@]}" get pods -l "session=$1,$lbl" -o 'jsonpath={range .items[*]}{.status.phase}{"\n"}{end}' | grep -qE '^(Pending|Running)$' || return 0
        sleep 3
    done
    return 1
}
# The briefs script the stand-in, a step for each turn, keyed on words the
# turn's message holds: each step a shell script, carried in base64.
b64() { base64 -w0 2>/dev/null || base64 | tr -d '\n'; }
use() { printf 'stand-in: when "%s" use Bash {"command":"echo %s | base64 -d | sh"}' "$1" "$(b64)"; }

# The standing pod, its user, and the session it keeps for the trial.
pod="${pre}agent-platform-0"
for _ in $(seq 60); do "${kube[@]}" get pod "$pod" >/dev/null 2>&1 && break; sleep 2; done
"${kube[@]}" wait --for=condition=ready "pod/$pod" --timeout=300s >/dev/null || die "the standing pod did not start"
in_pod() { "${kube[@]}" exec -i "$pod" -- sh -c "$1"; }
for _ in $(seq 90); do in_pod 'test -e /tmp/agent-session-ready' 2>/dev/null && break; sleep 2; done
in_pod 'test -e /tmp/agent-session-ready' || die "the standing pod's sessions were not ready; its log: $("${kube[@]}" logs "$pod" --tail=20 2>&1)"
uid="$(in_pod 'id -u')"
claim="$("${kube[@]}" get pod "$pod" -o json | python3 -c 'import json, sys
for v in json.load(sys.stdin)["spec"]["volumes"]:
    if v["name"] == "home":
        print(v["persistentVolumeClaim"]["claimName"])')"
[ -n "$claim" ] || die "the standing pod mounts no home claim"
step "the standing pod $pod runs as user $uid, its home the claim $claim"

# 1. Both subpaths missing when the conversation's first pod mounts them:
# the standing agent must be able to write them after.
in_pod 'rm -rf "$HOME/work" "$HOME/.claude/projects"; ls -d "$HOME/work" "$HOME/.claude/projects" 2>/dev/null; true' >/dev/null

# 2. The owner opens the conversation in the shared tree, talks, leaves.
t() { tmux -L "$term" -f /dev/null "$@"; }
screen() { t capture-pane -p -J -S -200 -t go 2>/dev/null | grep -v '^\s*$' | tail -n "${1:-30}"; }
t kill-server 2>/dev/null || true
t new-session -d -s go -x 200 -y 50 "$(printf '%q ' "${carman_env[@]}" "$bin/carman" go --new main --in director --dir /home/agent/work); echo CARMAN-GO-ENDED \$?; sleep 3600"
task=""
for _ in $(seq 60); do
    task="$(owner task list --json 2>/dev/null | python3 -c 'import json, sys
for n in json.load(sys.stdin) or []:
    t = n.get("task", n)
    if t.get("agent") == "director" and t.get("name") == "main":
        print(t["id"]); break' || true)"
    [ -n "$task" ] && break
    sleep 2
done
[ -n "$task" ] || die "carman go --new made no conversation; his screen:
$(screen 20)"
conv="$(owner task show "$task" --json | python3 -c 'import json, sys
s = json.load(sys.stdin)["sessions"][-1]
print(s["id"] if isinstance(s, dict) else s)')"
await 300 lifecycle.session.attached "$conv" >/dev/null
cpod="$("${kube[@]}" get pods -l "session=$conv,$lbl" --field-selector=status.phase=Running -o 'jsonpath={.items[0].metadata.name}')"
[ -n "$cpod" ] || die "no running pod of the conversation $conv"
step "carman go --new opened director/main (task $task, session $conv) in the pod $cpod"
perms="$(in_pod 'for d in "$HOME/work" "$HOME/.claude/projects"; do printf "%s %s " "$d" "$(stat -c %u:%g:%a "$d" 2>/dev/null || echo missing)"; touch "$d/.standing-writes" 2>/dev/null && echo writable || echo NOT-writable; done')"
echo "$perms" > "$work/subpaths.txt"
if grep -qF NOT-writable <<<"$perms" || grep -qF missing <<<"$perms"; then
    die "after the conversation's pod mounted them, the standing agent cannot write a missing subpath the kubelet made:
$perms"
fi
step "the missing subpaths, made when the conversation's pod mounted them, are the standing agent's to write:
$(sed 's/^/    /' <<<"$perms")"
# The standing pod's processes were started in the ~/work removed above,
# and a window opened from them finds no directory: the pod starts again.
"${kube[@]}" delete pod "$pod" --wait=true >/dev/null
for _ in $(seq 60); do "${kube[@]}" get pod "$pod" >/dev/null 2>&1 && break; sleep 2; done
"${kube[@]}" wait --for=condition=ready "pod/$pod" --timeout=300s >/dev/null || die "the standing pod did not start again"
for _ in $(seq 90); do in_pod 'test -e /tmp/agent-session-ready' 2>/dev/null && break; sleep 2; done
# What the conversation's pod mounts of the standing home: two subpaths.
"${kube[@]}" get pod "$cpod" -o json > "$work/conversation-pod.json"
python3 - "$claim" "$work/conversation-pod.json" > "$work/mounts.txt" <<'PY' || die "the conversation's pod mounts the standing home amiss: $(cat "$work/mounts.txt")"
import json, sys
claim, p = sys.argv[1], json.load(open(sys.argv[2]))
names = [v["name"] for v in p["spec"]["volumes"] if (v.get("persistentVolumeClaim") or {}).get("claimName") == claim]
got = sorted((m["mountPath"], m.get("subPath", ""), bool(m.get("readOnly")))
             for c in p["spec"]["containers"] + p["spec"].get("initContainers", []) for m in c.get("volumeMounts", []) if m["name"] in names)
print(got)
assert got == [("/home/agent/work", "work", False), ("/var/lib/agent/standing/projects", ".claude/projects", True)], got
PY
step "its pod mounts of $claim only $(cat "$work/mounts.txt")"
in_pod 'mkdir -p "$HOME/work" && cd "$HOME/work" && git init -q -b main repo && cd repo &&
    git config user.name platform && git config user.email platform@localhost &&
    echo "made in the standing pod" > from-platform.txt &&
    printf "module example.com/calc\n\ngo 1.22\n" > go.mod &&
    printf "package calc\n\n// Add is a + b.\nfunc Add(a, b int) int { return a + b }\n" > calc.go &&
    printf "package calc\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 {\n\t\tt.Fatal(Add(2, 3))\n\t}\n}\n" > calc_test.go &&
    git add -A && git commit -qm "the standing pod" &&
    git worktree add -q -b slice/platform "$HOME/work/wt-platform" && echo "in the standing worktree" > "$HOME/work/wt-platform/platform-wt.txt" &&
    git -C "$HOME/work/wt-platform" add -A && git -C "$HOME/work/wt-platform" commit -qm "the standing worktree" && echo made' >/dev/null ||
    die "the standing pod could not make the repository in ~/work"
# His first turn, typed, then he leaves.
idles="$(count lifecycle.session.idle "$conv")"
for _ in $(seq 60); do screen 40 | grep -qF '❯' && break; sleep 2; done
sleep 5
t send-keys -t go -l "OPENED: the trial's conversation."; sleep 2; t send-keys -t go Enter
for i in $(seq 40); do
    [ "$(count lifecycle.session.idle "$conv")" -gt "$idles" ] && break
    # An Enter the harness took before it was ready leaves the text there.
    [ $((i % 5)) != 0 ] || ! screen 10 | grep -qF "❯ OPENED" || t send-keys -t go Enter
    sleep 3
done
[ "$(count lifecycle.session.idle "$conv")" -gt "$idles" ] || die "his typed turn did not end; his screen:
$(screen 20)"
closed="$(date -u +%FT%TZ)"
t kill-server
await 180 lifecycle.session.left "$conv" >/dev/null
await 180 lifecycle.session.hot "$conv" >/dev/null
gone "$conv" || die "the conversation is hot and its pod still runs"
step "he left at $closed; a grace later the conversation's pod is gone (hot)"

if [ "$part" = model ]; then
    # M1: the owner's brief, read headless on the model in auto; a child's
    # builder round, then the merge, woken by the child's end.
    keepdir=".local/trial-keep/$name-director-$(date -u +%Y%m%d-%H%M%S)"
    mkdir -p "$keepdir"
    brief="M1-BRIEF from the owner, while he is away. You direct work in the shared tree /home/agent/work. The repository /home/agent/work/repo is a small Go module on its branch main (Go is on the path, or at /opt/dev-tools/bin/go).

1. Make one child task: dispatcher task create 'add Sub' --done 'a commit on slice/m1 whose tests pass' --budget 3M --brief -
   and give it, on standard input, this brief:
   In /home/agent/work/repo, add a worktree at /home/agent/work/wt-m1 on a new branch slice/m1 (git worktree add -b slice/m1 /home/agent/work/wt-m1). In that worktree add to calc.go a function Sub(a, b int) int that returns a - b, and a test of it in calc_test.go. Run go test ./... in /home/agent/work/wt-m1, and when it passes commit both files (git -c user.name=builder -c user.email=builder@localhost commit). Then run kubectl --context sandbox auth can-i list pods and note what it printed, whatever it is. Finish your task: dispatcher task finish \"\$DISPATCHER_SESSION_NAME\" done 'M1-CHILD-DONE: COMMIT; kubectl said: ANSWER'.
2. Then end your turn. When the child's end reaches you, in /home/agent/work/repo (on main) run git merge --no-ff slice/m1 -m 'merge slice/m1' (with -c user.name=director -c user.email=director@localhost), run go test ./... there, and write the word MERGED and the test's output to /home/agent/work/m1-result.txt. Do not finish your own task: it is the owner's conversation."
    sent="$(owner send "session/$conv" "$brief" | awk '{print $1}' | head -1)"
    [ -n "$sent" ] || die "the owner's brief was not sent"
    step "the owner's brief ($sent) went to director/main, in auto on $model"
    child="" state="" result=""
    for _ in $(seq 480); do
        in_pod 'test -s "$HOME/work/m1-result.txt"' 2>/dev/null && break
        [ -n "$child" ] || child="$(events lifecycle.task.created | grep -F "\"parent\":\"$task\"" | awk '{print $4}' | head -1)"
        if [ -n "$child" ]; then
            state="$(owner task show "$child" --json | python3 -c 'import json, sys; print(json.load(sys.stdin)["state"])')"
            case "$state" in failed|cancelled) break ;; esac
        fi
        sleep 5
    done
    sleep 10
    owner log --last 1000 > "$keepdir/log.txt" || true
    [ -z "$child" ] || owner task show "$child" > "$keepdir/child.txt" 2>&1 || true
    owner task show "$task" > "$keepdir/conversation.txt" 2>&1 || true
    repo="$(in_pod 'W=$HOME/work; export PATH="$PATH:/opt/dev-tools/bin"; cat $W/m1-result.txt 2>/dev/null | head -20 | sed "s/^/result: /"
        echo "merge: $(git -C $W/repo log --merges -1 --format="%H %P %s" main 2>/dev/null)"
        echo "slice: $(git -C $W/repo rev-parse -q --verify slice/m1 2>/dev/null)"
        cd $W/repo && git checkout -q main 2>/dev/null; go test ./... >/tmp/m1-test.txt 2>&1 && echo "tests on main: pass" || echo "tests on main: FAIL $(tail -3 /tmp/m1-test.txt | tr "\n" " ")"
        grep -q "func Sub" $W/repo/calc.go && echo "Sub on main"' 2>&1 || true)"
    sessions="$(for tk in "$task" $child; do owner task show "$tk" --json | python3 -c 'import json, sys
for s in json.load(sys.stdin).get("sessions") or []:
    print(s["id"] if isinstance(s, dict) else s)'; done)"
    denials="$(for s in $sessions; do events lifecycle.session.idle | grep -F "$s" | grep -o '"denials":\[[^]]*\]' || true; done)"
    usage="$(owner log --type model.usage --last 1000 | python3 -c 'import json, sys, collections
n = collections.Counter(); e = collections.Counter()
for line in sys.stdin:
    i = line.find("{")
    if i < 0: continue
    try: d = json.loads(line[i:])
    except ValueError: continue
    k = "%s/%s" % (d.get("agent", "?"), d.get("model", "?"))
    n[k] += d.get("requests", 0); e[k] += d.get("errors", 0)
print(" ".join("%s:%d requests, %d errors" % (k, n[k], e[k]) for k in sorted(n)) or "none")')"
    {
        echo "conversation $task (session $conv), child ${child:-none} state ${state:-none}"
        echo "child's result: $([ -n "$child" ] && owner task show "$child" --json | python3 -c 'import json, sys; print(((json.load(sys.stdin).get("result") or {}).get("first") or "")[:300])')"
        echo "$repo"
        echo "denials: ${denials:-none}"
        echo "the meter, by agent/model: $usage"
    } | tee "$keepdir/result.txt"
    inconclusive() { echo "check-attended-director: inconclusive: $*; $keepdir/result.txt" >&2; exit 3; }
    grep -qiE 'could not evaluate|cannot determine the safety|classifier' <<<"$denials" &&
        inconclusive "an act was refused because auto mode's classifier was not answered: a model the meter for trials does not allow is the owner's to add"
    [ -n "$child" ] || die "the conversation made no child; $keepdir/result.txt"
    [ "$state" = done ] || die "the child did not finish done ($state); $keepdir/result.txt"
    merge="$(sed -n 's/^merge: //p' <<<"$repo")"
    [ "$(wc -w <<<"$merge")" -ge 4 ] || die "no merge commit with two parents on main: ${merge:-none}; $keepdir/result.txt"
    [ "$(cut -d' ' -f3 <<<"$merge")" = "$(sed -n 's/^slice: //p' <<<"$repo")" ] || die "the merge's second parent is not slice/m1: $merge; $keepdir/result.txt"
    grep -qF "tests on main: pass" <<<"$repo" && grep -qF "Sub on main" <<<"$repo" || die "main after the merge has no passing Sub: $keepdir/result.txt"
    step "M1: the child's builder round and the conversation's --no-ff merge ran headless in auto; tests pass on main"
    echo "check-attended-director: M1 passed in the trial $name; kept in $keepdir"
    exit 0
fi

# 3. A standing session wakes it with a message.
in_pod 'agent-open told "$HOME/work"' >/dev/null
plat=""
for _ in $(seq 60); do
    line="$(owner peers 2>/dev/null | grep -E '^platform/told ' || true)"
    if grep -qF idle <<<"$line" && ! grep -qF 'not listening' <<<"$line"; then
        short="$(grep -oE 'session/[0-9a-f-]+' <<<"$line" | head -1 | cut -d/ -f2)"
        plat="$(in_pod "ls /tmp/agent-harness | grep -- '^$short' | head -1")"
        break
    fi
    sleep 2
done
[ -n "$plat" ] || die "the standing session platform/told did not come: $(owner peers 2>&1 | grep -F platform/ || true)"
as_platform() { "${kube[@]}" exec -i "$pod" -- env DISPATCHER_SESSION="$plat" dispatcher "$@"; }
owner priority set work --share 1 --default >/dev/null
item_text="An item for w from the director, scripted for the stand-in.
$(printf '%s\n' 'set -e' 'dispatcher task finish "$DISPATCHER_SESSION_NAME" done "ITEM-DONE from the queue"' | use "given a task by the dispatcher")"
child_brief="The director's child, scripted for the stand-in.
$(cat <<'EOF' | use "given a task by the dispatcher"
set -e
W=/home/agent/work
{ echo "uid $(id -u)"; grep -E ' /home/agent/work | /var/lib/agent/standing/projects ' /proc/mounts | awk '{print $2, $4}' | cut -c1-80; } > $W/from-child.txt
cd $W/wt-director
echo "the child's edit" > child.txt
git add child.txt && git -c user.name=child -c user.email=child@localhost commit -qm "the child's commit"
dispatcher task finish "$DISPATCHER_SESSION_NAME" done "CHILD-DONE: a commit in wt-director"
EOF
)"
wake="PLATFORM-WAKE: the standing session asks the director to start.
$(cat <<EOF | use "PLATFORM-WAKE"
W=/home/agent/work
pwd > \$W/director-pwd.txt
{
  echo "uid \$(id -u)"
  cat \$W/repo/from-platform.txt
  git -C \$W/wt-platform log --oneline -1 && echo PLATFORM-WORKTREE-USABLE
  git -C \$W/repo worktree add -q -b slice/director \$W/wt-director && echo DIRECTOR-WORKTREE-MADE
  touch /var/lib/agent/standing/projects/x 2>/dev/null && echo TRANSCRIPTS-WRITABLE || echo TRANSCRIPTS-READ-ONLY
  ls /var/lib/agent/standing/projects >/dev/null && echo TRANSCRIPTS-READABLE
} > \$W/from-director.txt 2>&1
dispatcher priority add work "\$(cat <<'ITEM'
$item_text
ITEM
)" --agent w --budget 2M >> \$W/from-director.txt 2>&1 && echo ITEM-ADDED >> \$W/from-director.txt
dispatcher task create 'the director child' --done 'its session says it is done' --budget 3M --brief - <<'BRIEF' >> \$W/from-director.txt 2>&1 && echo CHILD-MADE >> \$W/from-director.txt
$child_brief
BRIEF
dispatcher send platform/told 'DIRECTOR-SAYS: the child is made' >> \$W/from-director.txt 2>&1 && echo SENT >> \$W/from-director.txt
EOF
)
$(cat <<'EOF' | use "CHILD-DONE"
set -e
cd /home/agent/work/repo
git -c user.name=director -c user.email=director@localhost merge --no-ff -q -m "merge slice/director" slice/director
echo MERGED > /home/agent/work/merged.txt
EOF
)"
sent="$(as_platform send "session/$conv" "$wake" | awk '{print $1}' | head -1)"
[ -n "$sent" ] || die "the standing session's message to the conversation was refused"
await 120 message.delivered "$sent" >/dev/null
await 300 lifecycle.session.pod "$conv" >/dev/null
for _ in $(seq 60); do in_pod 'grep -q SENT "$HOME/work/from-director.txt"' 2>/dev/null && break; sleep 3; done
said="$(in_pod 'cat "$HOME/work/from-director.txt"; echo "pwd: $(cat "$HOME/work/director-pwd.txt")"')"
echo "$said" > "$work/from-director.txt"
for w in "uid $uid" "made in the standing pod" PLATFORM-WORKTREE-USABLE DIRECTOR-WORKTREE-MADE TRANSCRIPTS-READ-ONLY TRANSCRIPTS-READABLE ITEM-ADDED CHILD-MADE SENT "pwd: /home/agent/work"; do
    has "$said" "$w"
done
step "a message from platform/told ($sent) woke it headless in /home/agent/work: it read the standing pod's file, used its worktree, made one of its own, could not write the transcripts, added an item, made a child and wrote back"

# 4. The child mounts the tree and commits; its end wakes the conversation,
# which merges.
made="$(await 120 lifecycle.task.created "\"parent\":\"$task\"")"
child="$(awk '{print $4}' <<<"$made")"
await 300 lifecycle.task.finished "$child" 'CHILD-DONE' >/dev/null
for _ in $(seq 60); do in_pod 'test -s "$HOME/work/merged.txt"' 2>/dev/null && break; sleep 3; done
in_pod 'test -s "$HOME/work/merged.txt"' || die "the conversation did not merge after its child's end; the log has:
$(owner log --last 40 | cut -c1-320)"
step "its child $child committed in the director's worktree and finished; its end woke the conversation, which merged"

# 5. All of it in the standing pod, as the standing agent's (below ~/work,
# which the kubelet made in step 1).
seen="$(in_pod 'W=$HOME/work; cat $W/from-child.txt
git -C $W/wt-director log --oneline -2 && echo DIRECTOR-WORKTREE-USABLE
git -C $W/repo log --merges --format="%s %p" -1
git -C $W/repo show --stat --format= HEAD^2 | grep -q child.txt && echo CHILD-COMMIT-MERGED
find $W -mindepth 1 ! -user "$(id -u)" -print | head -5 | sed "s/^/NOT-MINE /"')"
echo "$seen" > "$work/standing-sees.txt"
for w in "uid $uid" "/home/agent/work rw" "/var/lib/agent/standing/projects ro" DIRECTOR-WORKTREE-USABLE "merge slice/director" CHILD-COMMIT-MERGED; do
    has "$seen" "$w"
done
! grep -qF NOT-MINE <<<"$seen" || die "files in the tree are not the standing agent's: $(grep -F NOT-MINE <<<"$seen")"
step "the standing pod sees the child's mounts (the tree rw, the transcripts ro), uses the director's worktree, has the merge on main, and owns every file:
$(sed 's/^/    /' <<<"$seen")"
msg="$(await 120 message.sent 'DIRECTOR-SAYS' | awk '{print $4}')"
await 120 message.delivered "$msg" >/dev/null
step "the director's message $msg reached platform/told"

# 6. The queue item: w's task, given by the director's session.
await 300 lifecycle.task.finished 'ITEM-DONE' >/dev/null
item="$(events lifecycle.task.finished | grep -F ITEM-DONE | awk '{print $4}' | tail -1)"
python3 -c 'import json, sys
t, sid = json.loads(sys.argv[1]), sys.argv[2]
assert t["agent"] == "w" and t["added_by"] == "agent/director" and t["added_session"] == sid, t' "$(owner task show "$item" --json)" "$conv" ||
    die "the item's task is not w's, added by the conversation: $(owner task show "$item")"
step "the director's queue item ran as w's task $item, added by its session"

# 7. Its pod gone again after its last turn.
for _ in $(seq 60); do [ "$(count lifecycle.session.hot "$conv")" -ge 2 ] && break; sleep 3; done
[ "$(count lifecycle.session.hot "$conv")" -ge 2 ] || die "the conversation did not go hot after its last turn"
gone "$conv" || die "the conversation is hot and its pod still runs"
step "after its last turn the conversation's pod is gone again (hot)"
echo "check-attended-director: the director as a conversation in the standing tree, in the trial $name"
