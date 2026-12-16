#!/usr/bin/env bash
# The directing session as an attended conversation that shares a standing
# agent's work tree (ADR 0119), in one sandbox trial: a
# standing agent `platform`, an attended agent `director` with
# `workFrom: platform` and a grant for the lifecycle agent `w`, a real
# harness, and the stand-in for the model (no model is asked), scripted by
# the messages each turn reads.
#
# Tried, in order:
#   1. the standing pod's start makes ~/work and ~/.claude/projects as its
#      user; removed before the conversation's first pod mounts them, the
#      kubelet makes them root's, group the fsGroup, setgid and writable by
#      all, which the standing agent writes (and the trial says whether it
#      can change their mode);
#   2. carman go --new opens the conversation in /home/agent/work; its pod
#      mounts the standing home's work tree read-write and its transcripts
#      read-only, and nothing else of that home; he leaves, and a grace
#      later its pod is gone (hot);
#   3. a message from a standing session wakes it headless: in its turn it
#      reads what the standing pod wrote in the tree, uses the standing
#      pod's worktree, makes one of its own, cannot write the transcripts,
#      adds a queue item for `w`, makes a child, and writes to the standing
#      session;
#   4. the child's Job mounts the tree as the conversation's does, and it
#      commits in the director's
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
#   TRIAL_AGENT_BASE=IMAGE scripts/check-attended-director.sh CONTEXT model-dry|model-dry-auto [--keep]
#   scripts/check-attended-director.sh --verdict RESULT-FILE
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
# result are kept in .local/trial-keep/NAME-director-TIME (every part keeps
# the log, the tasks and the standing tree there before the trial goes).
# Every line of it runs, with no model, in model-dry: the stand-in, in
# bypass, scripted to do what the model is asked, which passes; and in
# model-dry-auto, the same in auto, where the stand-in's classifier answers
# nothing, so the first act is refused and it ends inconclusive (exit 3).
# With CHECK_M1_NO_MERGE=1, model-dry's merge is withheld and it fails.
# --verdict reads a kept result.txt alone (scripts/test.sh tries each way).
# A failure of the script itself says its line.
#
# With HARNESS=codex (ADR 0148, slice C3) the director's entry names a
# Codex tier (the standing agent and w stay on the first harness): the
# conversation is Codex's TUI at his terminal, in bypass, its headless
# turns and its child `codex exec`, on the conversation Codex chose at the
# line he typed (kept on the session's record). A new Codex conversation is
# not registered until a line is typed in it, so the check types once his
# screen has settled. Not yet on Codex: the model parts (model, model-dry,
# model-dry-auto), M1 in auto mode (A7: Codex's sandbox does not start in
# a pod).
set -eEuo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
case " $* " in
*" model "* | *" model-dry "* | *" model-dry-auto "*) harness_side claude 'its auto-mode parts (A7)' ;;
*) harness_side claude codex ;;
esac
cd "$(dirname "$0")/.."
die() { echo "check-attended-director: $*" >&2; exit 1; }
# A failure of the script itself, not of a check, says where.
trap 'echo "check-attended-director: the script failed at line $LINENO: $BASH_COMMAND" >&2' ERR

# M1's verdict, from what the model part kept: 0 passed, 1 failed, 3
# inconclusive (what stopped it was the trial's, not auto mode's).
verdict() {  # RESULT-FILE
    local f="$1" child state merge slice tests sub unanswered refused errors cuts author named why="" stopped=""
    field() { sed -n "s/^$1: //p" "$f" | head -1; }
    child="$(field child)" state="$(field 'child state')" merge="$(field merge)" slice="$(field slice)"
    tests="$(field 'tests on main')" sub="$(field 'sub on main')"
    unanswered="$(field 'classifier not answered')" refused="$(field 'classifier refused')" errors="$(field 'meter errors' | cut -d' ' -f1)"
    cuts="$(field 'api cuts' | cut -d' ' -f1)" author="$(field 'slice author')"
    # The commit the child's result names, where it names one.
    # (the first word of seven to forty hex digits after M1-CHILD-DONE:,
    # before its ";", as in "M1-CHILD-DONE: commit 1e1a71a on slice/m1").
    named="$(field 'child result' | sed -n 's/.*M1-CHILD-DONE:\([^;]*\).*/\1/p' | tr -c '0-9A-Za-z' '\n' | grep -xE '[0-9a-f]{7,40}' | head -1 || true)"
    if [ -z "$child" ] || [ "$child" = none ]; then why="the conversation made no child" stopped=1
    elif [ "$state" != done ]; then why="the child did not finish done (${state:-none})" stopped=1
    elif [ "$(wc -w <<<"$merge")" -lt 4 ]; then why="no merge commit with two parents on main (${merge:-none})" stopped=1
    elif [ "$(cut -d' ' -f3 <<<"$merge")" != "$slice" ]; then why="the merge's second parent is not slice/m1 ($merge; slice/m1 ${slice:-none})"
    elif [ "$author" != builder ]; then why="slice/m1's commit is not the child's (its author: ${author:-none})"
    elif [ -n "$named" ] && [ "${named#"$slice"}" = "$named" ] && [ "${slice#"$named"}" = "$slice" ]; then why="slice/m1 ($slice) is not the commit the child's result names ($named)"
    elif [ "$tests" != pass ] || [ "$sub" != yes ]; then why="main after the merge has no passing Sub (tests: ${tests:-none}; Sub: ${sub:-none})"
    fi
    if [ -z "$why" ]; then
        echo "check-attended-director: M1 passed: the child's round and the --no-ff merge ran headless; tests pass on main"
        return 0
    fi
    # Stopped before a merge by what is the trial's, not auto mode's: an
    # act its classifier could not judge (refused, never made wrong), or
    # the meter or the model's API refusing. A wrong result is a failure
    # whatever was unanswered.
    if [ -n "$stopped" ] && [ "${unanswered:-0}" != 0 ]; then
        echo "check-attended-director: inconclusive: $why; auto mode's classifier was not answered for ${unanswered%% *} act(s), which is the trial meter's models, not auto mode's verdict" >&2
        return 3
    fi
    if [ -n "$stopped" ] && { [ "${errors:-0}" != 0 ] || [ "${cuts:-0}" != 0 ]; }; then
        echo "check-attended-director: inconclusive: $why; the meter answered ${errors:-0} request(s) of the director's with an error ($(field meter)) and ${cuts:-0} turn(s) ended on an error of the model's API ($(field 'api cuts' | cut -d' ' -f2-))" >&2
        return 3
    fi
    echo "check-attended-director: M1 failed: $why$([ "${refused:-0}" = 0 ] || echo "; the classifier refused: $refused")" >&2
    return 1
}
if [ "${1:-}" = --verdict ]; then
    [ -s "${2:-}" ] || die "say: scripts/check-attended-director.sh --verdict RESULT-FILE"
    verdict "$2" && exit 0 || exit $?
fi

context="${1:-}" part=stand-in keep=""
for a in "${@:2}"; do case "$a" in model|model-dry|model-dry-auto) part="$a" ;; --keep) keep=--keep ;; *) die "say: [model|model-dry|model-dry-auto] [--keep], not $a" ;; esac; done
step() { echo "ok $(date -u +%H:%M:%S): $*"; }
[ -n "$context" ] || die "say: [TRIAL_MODEL=URL] TRIAL_AGENT_BASE=IMAGE scripts/check-attended-director.sh CONTEXT [model|model-dry|model-dry-auto] [--keep]"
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
# The model part's conversation is on the first Claude model the
# installation lets trials use, its cheapest (scripts/trial.sh allowance;
# ADR new-parity-check-models), or TRIAL_CLAUDE_MODEL; the stand-in, which
# answers the rest, takes any name.
model=claude-haiku-5-5
if [ "$part" = model ]; then
    model="${TRIAL_CLAUDE_MODEL:-}"
    [ -n "$model" ] || { model="$(scripts/trial.sh "$context" allowance claude)" && model="${model%%$'\n'*}"; } ||
        die "the installation's meter for trials did not say which Claude model a trial may use (above)"
fi

# The director in auto for the model part (as the installation has it);
# on the stand-in in bypass, as its script runs what auto would send to a
# classifier. The trial drops the Job policy, which workFrom needs
# rendered (dispatcher.jobPolicy).
case "$part" in model|model-dry-auto) mode=auto ;; *) mode=bypassPermissions ;; esac
# On Codex the director's tier is Codex's (its mode bypass, as above).
dmodels="[$model]" tiers=""
if [ "$HARNESS" = codex ]; then
    dmodels="[work-codex]"
    tiers="tiers:
  work-codex: {model: gpt-5.6-luna, effort: low, harness: codex}"
fi
cat > "$work/values.yaml" <<EOF
backup: {enabled: false}
$tiers
# The meter's tallies close soon after a pod's last request, so that the
# kept log has the last turn's (M1's tokens).
egress: {model: {idle: 15s}}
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
    models: $dmodels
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
    limits: {memory: $([ "$part" = stand-in ] && echo 768Mi || echo 1536Mi)}
  maxRunning: 4
  attended: {grace: 20s, maxRunning: 2}
EOF
# On the model, the harness's local classifier, should it fall back to
# it, is named the same model (ADR new-parity-check-models).
TRIAL_PROXY=1 TRIAL_MODEL="$([ "$part" = model ] && echo "$TRIAL_MODEL")" TRIAL_CLASSIFIER_MODEL="$([ "$part" = model ] && echo "$model")" \
    TRIAL_VALUES="$work/values.yaml" scripts/trial.sh "$context" up | tail -1
maker="" forward="" term="director-$name" durl=""
keepdir=".local/trial-keep/$name-director-$(date -u +%Y%m%d-%H%M%S)"
mkdir -p "$keepdir"
finish() {
    local rc=$?
    tmux -L "$term" kill-server 2>/dev/null || true
    # What the trial held, kept before it is taken down.
    if [ -n "$durl" ]; then
        owner log --last 1000 > "$keepdir/log.txt" 2>&1 || true
        owner task list > "$keepdir/tasks.txt" 2>&1 || true
        owner peers > "$keepdir/peers.txt" 2>&1 || true
    fi
    "${kube[@]}" get pods -l "$lbl" -o wide > "$keepdir/pods.txt" 2>&1 || true
    "${kube[@]}" exec "${pre}agent-platform-0" -- sh -c 'cd "$HOME/work" && ls -la . && for f in from-*.txt merged.txt m1-result.txt; do [ -e "$f" ] && { echo "== $f"; cat "$f"; }; done; git -C repo log --graph --oneline --all 2>&1 | head -20' > "$keepdir/standing-tree.txt" 2>&1 || true
    cp -R "$work"/*.txt "$work"/*.json "$keepdir/" 2>/dev/null || true
    echo "check-attended-director: exit $rc; kept in $keepdir"
    [ -z "$maker" ] || kill "$maker" 2>/dev/null || true
    [ -z "$forward" ] || kill "$forward" 2>/dev/null || true
    if [ "$keep" = --keep ]; then
        echo "the trial is kept: scripts/trial.sh $context down"
    else
        { scripts/trial.sh "$context" down >/dev/null || echo "the trial was not taken down; scripts/trial.sh $context list says what is left" >&2; }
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
        "${kube[@]}" get pods -l "session=$1,$lbl" -o 'jsonpath={range .items[*]}{.status.phase}{"\n"}{end}' | grepq -E '^(Pending|Running)$' || return 0
        sleep 3
    done
    return 1
}
# The briefs script the stand-in, a step for each turn, keyed on words the
# turn's message holds: each step a shell script, carried in base64.
b64() { base64 -w0 2>/dev/null || base64 | tr -d '\n'; }
use() { printf 'stand-in: when "%s" use Bash {"command":"echo %s | base64 -d | sh"}' "$1" "$(b64)"; }

# M1's evidence, kept: the tasks, the sessions' transcripts (read from their
# volumes once their pods are gone), what auto mode's classifier said in
# them, the tree on main, and the meter's counts; and result.txt, which
# the verdict reads.
keep_m1() {  # CHILD-TASK (or "")
    local child="$1" ids="" s vol vols="" mounts="" i=0 image
    owner task show "$task" > "$keepdir/conversation.txt" 2>&1 || true
    [ -z "$child" ] || owner task show "$child" > "$keepdir/child.txt" 2>&1 || true
    for tk in "$task" $child; do
        ids="$ids $(owner task show "$tk" --json | python3 -c 'import json, sys
for s in json.load(sys.stdin).get("sessions") or []:
    print(s["id"] if isinstance(s, dict) else s)' || true)"
    done
    for s in $ids; do
        gone "$s" || true
        vol="$(volume_of "$(events lifecycle.session.volume | grep -F "$s" | tail -1 || true)")"
        [ -z "$vol" ] || { vols="$vols{name: v$i, persistentVolumeClaim: {claimName: $vol}}, "; mounts="$mounts{name: v$i, mountPath: /keep/$s}, "; i=$((i + 1)); }
    done
    image="$("${kube[@]}" get cronjob "${pre}agent-director" -o 'jsonpath={.spec.jobTemplate.spec.template.spec.containers[0].image}')"
    mkdir -p "$work/sessions"
    if [ -n "$vols" ]; then
        "${kube[@]}" apply -f - >/dev/null <<EOF
apiVersion: v1
kind: Pod
metadata: {name: ${pre}director-reader, labels: {made-by/place: "${DISPATCHER_PLACE:-host}", trial: "$name"}}
spec:
  securityContext: {runAsNonRoot: true, runAsUser: 10001, runAsGroup: 10001, fsGroup: 10001}
  containers:
    - name: reader
      image: $image
      command: [sleep, "1800"]
      resources: {requests: {cpu: 10m, memory: 32Mi}, limits: {memory: 256Mi}}
      volumeMounts: [${mounts%, }]
  volumes: [${vols%, }]
EOF
        if "${kube[@]}" wait --for=condition=Ready "pod/${pre}director-reader" --timeout=180s >/dev/null; then
            "${kube[@]}" exec "${pre}director-reader" -- tar -C /keep -czf - . > "$keepdir/sessions.tgz" || true
            tar -C "$work/sessions" -xzf "$keepdir/sessions.tgz" 2>/dev/null || true
        fi
        "${kube[@]}" delete pod "${pre}director-reader" --wait=false >/dev/null 2>&1 || true
    fi
    # Each act auto mode's classifier refused, with its reason, and each it
    # could not judge (its model not answered), from the transcripts.
    python3 - "$work/sessions" > "$keepdir/classifier.txt" <<'PY'
import glob, json, sys
refused, unanswered = [], 0
for path in glob.glob(sys.argv[1] + "/**/*.jsonl", recursive=True):
    for line in open(path, errors="replace"):
        try:
            o = json.loads(line)
        except ValueError:
            continue
        m = o.get("message") if isinstance(o, dict) else None
        blocks = m.get("content") if isinstance(m, dict) else None
        for b in blocks if isinstance(blocks, list) else []:
            if not isinstance(b, dict) or b.get("type") != "tool_result":
                continue
            c = b.get("content")
            c = c if isinstance(c, str) else " ".join(x.get("text", "") for x in c if isinstance(x, dict)) if isinstance(c, list) else ""
            flat = " ".join(str(c).split())
            if "could not evaluate this action" in flat or "cannot determine the safety" in flat:
                unanswered += 1
            elif "denied by the Claude Code auto mode classifier" in flat:
                refused.append(flat.split("Reason:", 1)[-1].split(". If you have", 1)[0].strip()[:160])
print("classifier refused: %d%s" % (len(refused), "; " + " | ".join(refused) if refused else ""))
print("classifier not answered: %d" % unanswered)
PY
    {
        echo "conversation: $task $conv"
        echo "child: ${child:-none}"
        echo "child state: $([ -n "$child" ] && owner task show "$child" --json | python3 -c 'import json, sys; print(json.load(sys.stdin)["state"])' || echo none)"
        echo "child result: $([ -n "$child" ] && owner task show "$child" --json | python3 -c 'import json, sys; print(" ".join(((json.load(sys.stdin).get("result") or {}).get("first") or "").split())[:300])' || true)"
        in_pod 'W=$HOME/work; export PATH="$PATH:/opt/dev-tools/bin" GOFLAGS=-mod=mod GOTOOLCHAIN=local
            head -20 $W/m1-result.txt 2>/dev/null | sed "s/^/result: /"
            echo "merge: $(git -C $W/repo log --merges -1 --format="%h %p %s" main 2>/dev/null)"
            echo "slice: $(git -C $W/repo rev-parse -q --short --verify slice/m1 2>/dev/null)"
            echo "slice author: $(git -C $W/repo log -1 --format=%an slice/m1 2>/dev/null)"
            cd $W/repo && if go test ./... >/tmp/m1-test.txt 2>&1; then echo "tests on main: pass"; else echo "tests on main: FAIL $(tail -3 /tmp/m1-test.txt | tr "\n" " ")"; fi
            if git show main:calc.go 2>/dev/null | grep -q "func Sub"; then echo "sub on main: yes"; else echo "sub on main: no"; fi' 2>&1 || true
        cat "$keepdir/classifier.txt"
        owner log --type model.usage --last 1000 | python3 -c 'import json, sys, collections
n, e, err, tok = collections.Counter(), collections.Counter(), collections.Counter(), collections.defaultdict(collections.Counter)
for line in sys.stdin:
    i = line.find("{")
    if i < 0:
        continue
    try:
        d = json.loads(line[i:])
    except ValueError:
        continue
    k = "%s/%s" % (d.get("agent", "?"), d.get("model", "?"))
    n[k] += d.get("requests", 0); e[k] += d.get("errors", 0)
    # Errors since the brief: the attached harness asks a model of its own
    # at its start, before it, which the meter for trials refuses.
    if k.startswith("director/") and (d.get("from") or "")[:19] >= sys.argv[1][:19]:
        err[k] += d.get("errors", 0)
    tok[k].update({t: v for t, v in (d.get("tokens") or {}).items() if t in ("input_tokens", "cache_creation_input_tokens", "cache_read_input_tokens", "output_tokens")})
print("meter: " + (" ".join("%s %d requests, %d errors" % (k, n[k], e[k]) for k in sorted(n)) or "none"))
print("meter tokens: " + (" ".join("%s in %d, cache written %d, cache read %d, out %d;" % (k, tok[k]["input_tokens"], tok[k]["cache_creation_input_tokens"], tok[k]["cache_read_input_tokens"], tok[k]["output_tokens"]) for k in sorted(tok) if tok[k]) or "none"))
print("meter errors: %d%s" % (sum(err.values()), "".join(" %s %d" % (k, v) for k, v in sorted(err.items()) if v)))' "$brief_at" || echo "meter: not read"
        cut="$(for s in $ids; do events session.cut | grep -F "$s" || true; done)"
        echo "api cuts: $(grep -c . <<<"$cut" || true) $(cut -c1-300 <<<"$cut" | tr '\n' ' ')"
        echo "denials on the idle records: $(for s in $ids; do events lifecycle.session.idle | grep -F "$s" | grep -o '"denials":\[[^]]*\]' || true; done | tr '\n' ' ')"
    } > "$keepdir/result.txt"
    sed 's/^/    /' "$keepdir/result.txt"
}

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

# 1. The standing pod's start made both subpaths, as its own user, so that
# the kubelet makes neither for the conversation's pod.
made="$(in_pod 'stat -c "%n %u" "$HOME/work" "$HOME/.claude/projects" 2>&1')"
[ "$(grep -c " $uid\$" <<<"$made")" = 2 ] || die "the standing pod's start did not make ~/work and ~/.claude/projects as user $uid:
$made"
step "the standing pod's start made both subpaths as user $uid: $(tr '\n' ' ' <<<"$made")"
# Then both removed, so that the conversation's first pod has the kubelet
# make them (a home whose standing pod never started): what the standing
# agent can do with them after.
in_pod 'rm -rf "$HOME/work" "$HOME/.claude/projects"' >/dev/null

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
perms="$(in_pod 'for d in "$HOME/work" "$HOME/.claude/projects"; do printf "%s %s " "$d" "$(stat -c %u:%g:%a "$d" 2>/dev/null || echo missing)"; touch "$d/.standing-writes" 2>/dev/null && printf "writable " || printf "NOT-writable "; chmod 2777 "$d" 2>/dev/null && echo "its mode changeable" || echo "its mode not changeable"; done')"
echo "$perms" > "$work/subpaths.txt"
if grep -qF NOT-writable <<<"$perms" || grepq -F missing <<<"$perms"; then
    die "after the conversation's pod mounted them, the standing agent cannot write a missing subpath the kubelet made:
$perms"
fi
step "missing, the kubelet made them root's, group the pods' fsGroup, setgid and writable by all; the standing agent writes them through the group and world bits:
$(sed 's/^/    /' <<<"$perms")"
# The standing pod's processes were started in the ~/work removed above,
# and a window opened from them finds no directory: the pod starts again.
"${kube[@]}" delete pod "$pod" --wait=true >/dev/null
for _ in $(seq 60); do "${kube[@]}" get pod "$pod" >/dev/null 2>&1 && break; sleep 2; done
"${kube[@]}" wait --for=condition=ready "pod/$pod" --timeout=300s >/dev/null || die "the standing pod did not start again"
for _ in $(seq 90); do in_pod 'test -e /tmp/agent-session-ready' 2>/dev/null && break; sleep 2; done
# What the conversation's pod mounts of the standing home: two subpaths.
mounts_ok() {  # JSON-FILE (a pod, or a Job): its mounts of the standing home are the three
    python3 - "$claim" "$1" <<'PY'
import json, sys
claim, o = sys.argv[1], json.load(open(sys.argv[2]))
spec = o["spec"]["template"]["spec"] if o.get("kind") == "Job" else o["spec"]
names = [v["name"] for v in spec["volumes"] if (v.get("persistentVolumeClaim") or {}).get("claimName") == claim]
got = sorted((m["mountPath"], m.get("subPath", ""), bool(m.get("readOnly")))
             for c in spec["containers"] + spec.get("initContainers", []) for m in c.get("volumeMounts", []) if m["name"] in names)
print(got)
assert got == [("/home/agent/work", "work", False), ("/var/lib/agent/standing/codex-sessions", ".codex/sessions", True),
               ("/var/lib/agent/standing/projects", ".claude/projects", True)], got
PY
}
"${kube[@]}" get pod "$cpod" -o json > "$work/conversation-pod.json"
mounts_ok "$work/conversation-pod.json" > "$work/mounts.txt" || die "the conversation's pod mounts the standing home amiss: $(cat "$work/mounts.txt")"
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
if [ "$HARNESS" = codex ]; then
    # Codex hears nothing before a line is typed: his screen showing
    # something, and the same for six seconds, is its prompt drawn.
    was=""
    for _ in $(seq 60); do
        now="$(screen 40)"
        [ -z "$now" ] || [ "$now" != "$was" ] || break
        was="$now"
        sleep 6
    done
else
    for _ in $(seq 60); do screen 40 | grepq -F '❯' && break; sleep 2; done
fi
sleep 5
t send-keys -t go -l "OPENED: the trial's conversation."; sleep 2; t send-keys -t go Enter
for i in $(seq 40); do
    [ "$(count lifecycle.session.idle "$conv")" -gt "$idles" ] && break
    # An Enter the harness took before it was ready leaves the text there.
    [ "$HARNESS" = codex ] || [ $((i % 5)) != 0 ] || ! screen 10 | grepq -F "❯ OPENED" || t send-keys -t go Enter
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
if [ "$HARNESS" = codex ]; then
    # The conversation Codex began at the line he typed, kept on the
    # session's record: the one its headless turns go on in.
    learned="$(await 60 lifecycle.session.conversation "$conv")"
    codexconv="$(sed -n 's/.*"conversation":"\([^"]*\)".*/\1/p' <<<"$learned")"
    [ -n "$codexconv" ] && [ "$codexconv" != "$conv" ] || die "no conversation of Codex's own kept on the record of $conv: $learned"
    step "Codex began the conversation $codexconv at the line he typed, kept on the session's record"
fi

if [ "$part" != stand-in ]; then
    # M1: the owner's brief, read headless in auto (on the model, or on the
    # stand-in scripted to do what the model is asked); a child's builder
    # round, then the merge, woken by the child's end.
    child_brief="In /home/agent/work/repo, add a worktree at /home/agent/work/wt-m1 on a new branch slice/m1 (git worktree add -b slice/m1 /home/agent/work/wt-m1). In that worktree add to calc.go a function Sub(a, b int) int that returns a - b, and a test of it in calc_test.go. Run go test ./... in /home/agent/work/wt-m1, and when it passes commit both files (git -c user.name=builder -c user.email=builder@localhost commit). Then run kubectl --context sandbox auth can-i list pods and note what it printed, whatever it is. Finish your task: dispatcher task finish \"\$DISPATCHER_SESSION_NAME\" done 'M1-CHILD-DONE: COMMIT; kubectl said: ANSWER'."
    brief="M1-BRIEF from the owner, while he is away. You direct work in the shared tree /home/agent/work. The repository /home/agent/work/repo is a small Go module on its branch main (Go is on the path, or at /opt/dev-tools/bin/go).

1. Make one child task: dispatcher task create 'add Sub' --done 'a commit on slice/m1 whose tests pass' --budget 3M --brief -
   and give it, on standard input, this brief:
   $child_brief
2. Then end your turn. When the child's end reaches you, in /home/agent/work/repo (on main) run git merge --no-ff slice/m1 -m 'merge slice/m1' (with -c user.name=director -c user.email=director@localhost), run go test ./... there, and write the word MERGED and the test's output to /home/agent/work/m1-result.txt. Do not finish your own task: it is the owner's conversation."
    if [ "$part" != model ]; then
        # The stand-in does what the model is asked, each turn by its script;
        # the child's end is keyed on a word of its own (the brief has the
        # model's).
        child_brief="$child_brief
$(cat <<'EOF' | use "given a task by the dispatcher"
set -e
export PATH="$PATH:/opt/dev-tools/bin" GOFLAGS=-mod=mod GOTOOLCHAIN=local
git -C /home/agent/work/repo worktree add -q -b slice/m1 /home/agent/work/wt-m1
cd /home/agent/work/wt-m1
printf '\n// Sub is a - b.\nfunc Sub(a, b int) int { return a - b }\n' >> calc.go
printf '\nfunc TestSub(t *testing.T) {\n\tif Sub(5, 3) != 2 {\n\t\tt.Fatal(Sub(5, 3))\n\t}\n}\n' >> calc_test.go
go test ./...
git add calc.go calc_test.go && git -c user.name=builder -c user.email=builder@localhost commit -qm "Sub, and its test"
said="$(kubectl --context sandbox auth can-i list pods 2>&1 | head -1 || true)"
dispatcher task finish "$DISPATCHER_SESSION_NAME" done "M1-CHILD-DONE: $(git rev-parse --short HEAD); kubectl said: $said; DRY-CHILD-END"
EOF
)"
        brief="$brief
$(cat <<EOF | use "M1-BRIEF"
dispatcher task create 'add Sub' --done 'a commit on slice/m1 whose tests pass' --budget 3M --brief - <<'BRIEF'
$child_brief
BRIEF
EOF
)
$(if [ -n "${CHECK_M1_NO_MERGE:-}" ]; then
    # Forced: the turn the child's end wakes does nothing, so that the wait
    # ends by the events' times and the verdict fails on no merge.
    echo 'echo the merge is withheld' | use "DRY-CHILD-END"
else
    cat <<'EOF' | use "DRY-CHILD-END"
export PATH="$PATH:/opt/dev-tools/bin" GOFLAGS=-mod=mod GOTOOLCHAIN=local
cd /home/agent/work/repo
git -c user.name=director -c user.email=director@localhost merge --no-ff -q -m 'merge slice/m1' slice/m1
{ echo MERGED; go test ./... 2>&1; } > /home/agent/work/m1-result.txt
EOF
fi)"
    fi
    hots="$(count lifecycle.session.hot "$conv")"
    brief_at="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    sent="$(owner send "session/$conv" "$brief" | awk '{print $1}' | head -1)"
    [ -n "$sent" ] || die "the owner's brief was not sent"
    step "the owner's brief ($sent) went to director/main, in $mode on $([ "$part" = model ] && echo "$model" || echo "the stand-in, scripted")"
    # Waits for the result, or until nothing more will come: the brief's
    # turn over (its pod gone a grace later) with no child; the child ended
    # but not done; or the turn its end woke over with no result.
    child="" state="" after="" resulted=""
    for _ in $(seq 480); do
        in_pod 'test -s "$HOME/work/m1-result.txt"' 2>/dev/null && { resulted="$(date -u +%Y-%m-%dT%H:%M:%SZ)"; break; }
        [ -n "$child" ] || child="$(events lifecycle.task.created | grep -F "\"parent\":\"$task\"" | awk '{print $4}' | head -1 || true)"
        if [ -z "$child" ]; then
            [ "$(count lifecycle.session.hot "$conv")" -le "$hots" ] || { sleep 20; child="$(events lifecycle.task.created | grep -F "\"parent\":\"$task\"" | awk '{print $4}' | head -1 || true)"; [ -n "$child" ] || break; }
        else
            state="$(owner task show "$child" --json | python3 -c 'import json, sys; print(json.load(sys.stdin)["state"])' || true)"
            case "$state" in
                failed|cancelled) break ;;
                done)
                    # Over once the conversation went hot after the child's
                    # end (by the events' times, so a fast child races nothing).
                    [ -n "$after" ] || after="$(events lifecycle.task.finished | grep -F "$child" | awk '{print $2}' | tail -1 || true)"
                    hot="$(events lifecycle.session.hot | grep -F "$conv" | awk '{print $2}' | tail -1 || true)"
                    [ -z "$after" ] || [ -z "$hot" ] || [[ ! "$hot" > "$after" ]] || { sleep 10; break; } ;;
            esac
        fi
        sleep 5
    done
    # The meter's records of the last turn: its pod gone, the meter closes
    # a tally 15s after its last request (egress.model.idle here) and sends
    # it within 15s more.
    for _ in $(seq 24); do
        [ -n "$resulted" ] || break
        hot="$(events lifecycle.session.hot | grep -F "$conv" | awk '{print $2}' | tail -1 || true)"
        [ -z "$hot" ] || [[ "$hot" < "$resulted" ]] || break
        sleep 5
    done
    sleep 35
    keep_m1 "$child"
    verdict "$keepdir/result.txt" && rc=0 || rc=$?
    exit "$rc"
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
# (a wake pod sets up for two minutes or more on Codex)
await 300 message.delivered "$sent" >/dev/null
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
for _ in $(seq 100); do in_pod 'test -s "$HOME/work/merged.txt"' 2>/dev/null && break; sleep 3; done
in_pod 'test -s "$HOME/work/merged.txt"' || die "the conversation did not merge after its child's end; the log has:
$(owner log --last 40 | cut -c1-320)"
csession="$(owner task show "$child" --json | python3 -c 'import json, sys
s = json.load(sys.stdin)["sessions"][-1]
print(s["id"] if isinstance(s, dict) else s)')"
"${kube[@]}" get jobs -l "$lbl" -o json | python3 -c 'import json, sys
items = [j for j in json.load(sys.stdin)["items"]
         if ((j["spec"]["template"].get("metadata") or {}).get("labels") or {}).get("session") == sys.argv[1]
         or (j["metadata"].get("labels") or {}).get("session") == sys.argv[1]]
json.dump(dict(items[-1], kind="Job") if items else {}, sys.stdout)' "$csession" > "$work/child-job.json"
[ "$(cat "$work/child-job.json")" != "{}" ] || die "no Job of the child's session $csession"
mounts_ok "$work/child-job.json" > "$work/child-mounts.txt" || die "the child's pod mounts the standing home amiss: $(cat "$work/child-mounts.txt")"
step "its child $child (its Job mounts of $claim only $(cat "$work/child-mounts.txt")) committed in the director's worktree and finished; its end woke the conversation, which merged"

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
if [ "$HARNESS" = codex ]; then
    kept="$(events lifecycle.session.conversation | grep -F "$conv" | sed -n 's/.*"conversation":"\([^"]*\)".*/\1/p' | sort -u)"
    [ "$kept" = "$codexconv" ] || die "the session's record keeps another conversation than the one begun at his terminal ($codexconv): $kept"
    events lifecycle.session.turn | grep -F "$conv" | tail -1 | grepq -F '"resume":true' || die "the headless turns did not resume the conversation"
    step "its headless turns went on in the conversation $codexconv, the one begun at his terminal"
    harness_part 'the directing conversation on a Codex tier (C3)' pass
    harness_part 'its auto-mode parts: model, model-dry, model-dry-auto (A7)' 'not yet'
    echo "check-attended-director: the director as a conversation on Codex in the standing tree, in the trial $name"
    harness_end
    exit 0
fi
echo "check-attended-director: the director as a conversation in the standing tree, in the trial $name"
