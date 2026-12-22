#!/usr/bin/env bash
# A new version of the harness vetted before pods get it (ADR
# new-harness-vetting), end to end in a trial on the stand-in for the
# model, with no model: the trial's warm job, the dispatcher, a lifecycle
# agent `lead` whose task runs harness-vet, a registry of the trial's.
# The vendor's channel and installer are stand-ins served in the trial
# (WARM_RELEASES, WARM_INSTALLER): a release is the image's own harness
# under a version made up (2.1.990, 2.1.991), or one that fails its turns.
# The row the vetting runs is `smoke` (the candidate's harness says its
# version and answers a turn): the path is what is tried here, not the
# rows, which are each tried in their own check.
#
#   1. Nothing promoted: the warm tag points at the agent image, whose own
#      copy is taken as promoted; the channel's 2.1.990 is built onto the
#      candidate tag and reported, and pods keep starting from warm.
#   2. The dispatcher takes it (harness.candidate) and makes a lead task;
#      its session, scripted by the stand-in, runs the command its brief
#      gives; the verdict passes, the candidate is promoted, the warm job
#      is started by the dispatcher and moves warm to the candidate's
#      build: the next pod's harness is 2.1.990.
#   3. The channel moves to 2.1.991, a release that fails its turns: a
#      candidate, vetted, held, warm left on 2.1.990, the owner told once
#      with the row and its output's end (a trial's notices are withheld:
#      notice.withheld has the words).
#   4. The warm job again: the held candidate is not taken again.
#   5. Pods are behind the channel past behindAfter (2m here) with nothing
#      in vetting: told once (harness.behind); dispatcher harness show and
#      status say the versions, the candidate and the gap.
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-harness-vetting.sh CONTEXT [--keep]
#
# IMAGE is an agent image with the harness. The node's registry is out of
# the sandbox pods' reach, so the warm job builds into a registry of the
# trial's (crane registry serve, plain HTTP), on a small base image made
# there (TRIAL_WARM_BASE), and the new pods are not started from what it
# builds: what is tried is the path, from the warm job's report to the
# promotion and the hold, and the candidate read and run by harness-vet. Nothing is asked of a model and nothing is spent.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_only claude

cd "$(dirname "$0")/.."
die() { echo "check-harness-vetting: $*" >&2; exit 1; }
context="${1:-}" keep="${2:-}"
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-harness-vetting.sh CONTEXT [--keep]"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an image with the harness"
for c in python3 base64 kubectl curl; do command -v "$c" >/dev/null || die "$c is not here"; done
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
work=".local/trial/$name/vetting"
rm -rf "$work" && mkdir -p "$work"
step() { echo "ok: $*"; }
has() { grep -qF -- "$2" <<<"$1" || die "expected \"$2\" in:
$1"; }

forward=""
finish() {
    [ -z "$forward" ] || kill "$forward" 2>/dev/null || true
    "${kube[@]}" delete pod,service "${pre}releases" --ignore-not-found --wait=false >/dev/null 2>&1 || true
    if [ "$keep" = --keep ]; then
        echo "the trial is kept: scripts/trial.sh $context down"
    else
        { scripts/trial.sh "$context" down >/dev/null || echo "the trial was not taken down; scripts/trial.sh $context list says what is left" >&2; }
    fi
}
trap finish EXIT

# The vendor's stand-in: the channel's file and the installer, served from
# a directory this check writes, by the agent image's python3. Made first:
# and the trial's registry beside them.
cat > "$work/releases.yaml" <<EOF
apiVersion: v1
kind: Pod
metadata: {name: ${pre}releases, labels: {trial: "$name", app: ${pre}releases}}
spec:
  restartPolicy: Never
  securityContext: {runAsNonRoot: true, runAsUser: 10001, seccompProfile: {type: RuntimeDefault}}
  containers:
    - name: releases
      image: $TRIAL_AGENT_BASE
      imagePullPolicy: IfNotPresent
      workingDir: /tmp
      command: ["sh", "-c", "mkdir -p /tmp/r /tmp/reg && (crane registry serve --address :5000 --disk /tmp/reg &) && cd /tmp/r && exec python3 -m http.server 8080"]
      securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
      resources: {requests: {cpu: 10m, memory: 64Mi}, limits: {memory: 512Mi}}
---
apiVersion: v1
kind: Service
metadata: {name: ${pre}releases, labels: {trial: "$name"}}
spec:
  selector: {app: ${pre}releases}
  ports: [{name: http, port: 8080}, {name: registry, port: 5000}]
EOF
"${kube[@]}" apply -f "$work/releases.yaml" >/dev/null
"${kube[@]}" wait --for=condition=ready "pod/${pre}releases" --timeout=300s >/dev/null
registry="${pre}releases:5000"
# The base the warm job builds on: an image of one empty layer, in the
# trial's registry. harness-vet's smoke takes the candidate's last layer
# alone and runs it in the vetting session's pod.
base="$("${kube[@]}" exec "${pre}releases" -- sh -c 'mkdir -p /tmp/e && tar -cf /tmp/e.tar -C /tmp/e . && for _ in 1 2 3 4 5; do crane append --insecure -f /tmp/e.tar -t localhost:5000/'"${pre}"'agent:base >/dev/null 2>&1 && break; sleep 1; done; crane digest --insecure localhost:5000/'"${pre}"'agent:base')" ||
    die "the trial's registry did not take the base image"
release() {  # VERSION [broken]: the channel says VERSION
    local broken="${2:-}"
    "${kube[@]}" exec -i "${pre}releases" -- sh -c 'cd /tmp/r && cat > install.sh && printf "%s\n" "$1" > stable && if [ -n "$2" ]; then : > "broken-$1"; fi' sh "$1" "$broken" <<EOF
#!/bin/sh
# The installer's stand-in: the image's own harness under the version the
# channel names, or, for a release marked broken, one that fails its turns.
v="\$1"; [ "\$v" = stable ] && v="\$(curl -fsS http://${pre}releases:8080/stable)"
mkdir -p "\$HOME/.local/share/claude/versions" "\$HOME/.local/bin"
f="\$HOME/.local/share/claude/versions/\$v"
if curl -fsS "http://${pre}releases:8080/broken-\$v" >/dev/null 2>&1; then
    printf '#!/bin/sh\ncase "\$1" in --version) echo "%s (Claude Code)" ;; *) echo "error: this release is broken (a stand-in)" >&2; exit 1 ;; esac\n' "\$v" > "\$f"
else
    printf '#!/bin/sh\ncase "\$1" in --version) echo "%s (Claude Code)" ;; *) exec /usr/local/bin/claude "\$@" ;; esac\n' "\$v" > "\$f"
fi
chmod +x "\$f" && ln -sf "\$f" "\$HOME/.local/bin/claude"
echo "installed \$v"
EOF
}
release 2.1.990
step "the vendor's stand-in serves the stable channel at 2.1.990; the trial's registry is $registry, with a base image $base"

cat > "$work/values.yaml" <<EOF
backup: {enabled: false}
agent:
  env:
    WARM_RELEASES: http://${pre}releases:8080
    WARM_INSTALLER: http://${pre}releases:8080/install.sh
    WARM_INSTALL_WAITS: ""
  warm:
    enabled: true
    dispatched: true
    pushRegistry: "$registry"
    insecure: true
    keep: 2
    # Pods start from this tag of the agent's repository: on the node, the
    # trial's own image; the warm job moves it in the trial's registry.
    tag: trial
  harness:
    vetting:
      enabled: true
      agent: lead
      rows: [smoke]
      parallel: 1
      deadline: 20m
      budget: 2000000
      behindAfter: 2m
agents:
  - name: lead
    lifecycle: sessions
    tools: all
    models: [claude-haiku-5-5]
sessions:
  grace: 20s
  volume: {size: 1Gi, madeElsewhere: true}
  resources:
    requests: {memory: 256Mi, cpu: 50m}
    limits: {memory: 1Gi}
  maxRunning: 2
EOF
TRIAL_WARM_BASE="$registry/${pre}agent@$base" TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_VALUES="$work/values.yaml" scripts/trial.sh "$context" up | tail -1
owner() { scripts/trial.sh "$context" deploy dispatch "$@"; }
events() { owner log --type "$1" --last 100 2>/dev/null || true; }
await() {  # SECONDS TYPE WORDS...: the latest event of the type with all the words
    local within="$1" type="$2" out; shift 2
    for _ in $(seq $((within / 5))); do
        out="$(events "$type")"
        for w in "$@"; do out="$(grep -F -- "$w" <<<"$out" || true)"; done
        [ -z "$out" ] || { tail -1 <<<"$out"; return 0; }
        sleep 5
    done
    die "no $type with $* within ${within}s; the log has:
$(events "$type" | tail -5)
the harness: $(owner harness show 2>&1)"
}
warm_run() {  # ID: a run of the warm job, to its end; its line
    owner submit "${pre}agent-warm" "$1" --timeout 30m >/dev/null
    local job=""
    for _ in $(seq 120); do
        job="$("${kube[@]}" get jobs -l "trial=$name" -o json | python3 -c 'import json, sys
for j in json.load(sys.stdin)["items"]:
    if j["metadata"]["name"].startswith(sys.argv[1]) and (j["status"].get("succeeded") or j["status"].get("failed")):
        print(j["metadata"]["name"]); break' "$1" 2>/dev/null || true)"
        [ -n "$job" ] && break
        sleep 5
    done
    [ -n "$job" ] || die "the warm job's run $1 did not end; $(owner status 2>&1 | tail -20)"
    "${kube[@]}" logs "job/$job" --tail=5 | grep '^warm: ' | tail -1
}
# The stand-in scripts the vetting session from outside its conversation:
# where its brief names the candidate, it runs the command the brief gives
# (harness-vet; at once, not registered: a trial's turn waits for it), says
# the harness its pod runs, and finishes the task with harness-vet's last
# line.
"${kube[@]}" port-forward "service/${pre}model" :8080 > "$work/forward.log" 2>&1 &
forward=$!
surl=""
for _ in $(seq 50); do
    surl="$(sed -n 's|^Forwarding from 127\.0\.0\.1:\([0-9]*\) .*|http://127.0.0.1:\1|p' "$work/forward.log" | head -1)"
    [ -z "$surl" ] || break
    sleep 0.2
done
[ -n "$surl" ] || die "could not forward a port to the trial's stand-in"
vet_script='set -e
cmd="$(dispatcher task show "$DISPATCHER_SESSION_NAME" | grep -o "harness-vet --candidate .*" | head -1)"
[ -n "$cmd" ] || { dispatcher task finish "$DISPATCHER_SESSION_NAME" failed "the brief gives no harness-vet command"; exit 0; }
said="$(eval "HARNESS_VET_STAGGER=0 $cmd" 2>/tmp/vet.err | tail -1)" || true
dispatcher task finish "$DISPATCHER_SESSION_NAME" done "${said:-harness-vet said nothing: $(tail -c 300 /tmp/vet.err)}"'
b64="$(printf '%s' "$vet_script" | base64 -w0 2>/dev/null || printf '%s' "$vet_script" | base64 | tr -d '\n')"
python3 -c 'import json, sys
print(json.dumps([{"when": "Vet the harness candidate %s" % v, "use": "Bash", "input": {"command": "echo %s | base64 -d | sh" % sys.argv[1], "description": "vet %s" % v}} for v in ("2.1.990", "2.1.991")]))' "$b64" > "$work/script.json"
curl -fsS -X POST "$surl/stand-in/script" --data-binary @"$work/script.json" >/dev/null || die "the stand-in took no script"

# 1. The first warm run.
line="$(warm_run warm-1)"
has "$line" "rebuilt=base"
has "$line" "promoted="
has "$line" "candidate=2.1.990(vetting)"
cand="$(await 60 harness.candidate '"version":"2.1.990"')"
task="$(sed -n 's/.*"task":"\(th-[^"]*\)".*/\1/p' <<<"$cand" | head -1)"
[ -n "$task" ] || die "the candidate names no task: $cand"
step "nothing promoted: warm points at the agent image, and 2.1.990 is built onto the candidate tag and taken for vetting as task $task ($line)"

# 2. Vetted, promoted, the warm tag moved.
await 900 harness.vetted '"pass":true' >/dev/null
await 60 harness.promoted '"version":"2.1.990"' '"by":"vetting"' >/dev/null
step "the session's harness-vet passed the candidate, and it is promoted"
for _ in $(seq 120); do
    shown="$(owner harness show 2>&1 || true)"
    grep -qF "harness: promoted 2.1.990;" <<<"$shown" && grep -qF "candidate 2.1.990 on agent image" <<<"$shown" && break
    sleep 5
done
has "$shown" "harness: promoted 2.1.990;"
# The warm job the dispatcher started for the promotion moved the tag; its
# report says warm holds 2.1.990.
for _ in $(seq 120); do
    events harness.report | tail -1 | grep -qF '"warm":{"version":"2.1.990"' && break
    sleep 5
done
events harness.report | tail -1 | grep -qF '"warm":{"version":"2.1.990"' || die "no warm run after the promotion says warm holds 2.1.990: $(events harness.report | tail -2)"
step "the dispatcher started the warm job, which moved warm to the candidate's build"

# 3. A broken release: held, warm left, the owner told once.
release 2.1.991 broken
line="$(warm_run warm-2)"
has "$line" "promoted=2.1.990"
has "$line" "candidate=2.1.991(vetting)"
await 60 harness.candidate '"version":"2.1.991"' >/dev/null
held="$(await 900 harness.held '"version":"2.1.991"')"
has "$held" '"by":"vetting"'
has "$held" "this release is broken"
told="$(await 120 notice.withheld 'The harness 2.1.991 is held')"
has "$told" "smoke, fail; its output ends:"
has "$told" "this release is broken"
[ "$(events notice.withheld | grep -cF 'The harness 2.1.991 is held')" = 1 ] || die "the hold is told more than once"
shown="$(owner harness show)"
has "$shown" "harness: promoted 2.1.990"
has "$shown" "candidate 2.1.991 on agent image"
has "$shown" ": held by vetting"
step "2.1.991 is held, warm stays on 2.1.990, and the owner is told once with the row and its output's end"

# 4. Not taken again.
line="$(warm_run warm-3)"
has "$line" "candidate=2.1.991(held)"
[ "$(events harness.candidate | grep -c '"version":"2.1.991"')" = 1 ] || die "the held candidate was taken again: $(events harness.candidate)"
step "the warm job's next run reports the held candidate, which is not taken again ($line)"

# 5. The gap, past behindAfter, told once.
behind="$(await 300 harness.behind '"version":"2.1.991"')"
has "$behind" '"held":"2.1.991"'
await 120 notice.withheld 'Pods have been behind the harness' >/dev/null
sleep 70
[ "$(events harness.behind | grep -c '"version":"2.1.991"')" = 1 ] || die "the gap is told more than once"
status="$(owner status)"
has "$status" "harness: promoted 2.1.990"
has "$status" "behind the channel since"
has "$status" "candidate 2.1.991"
step "pods behind the channel past behindAfter with nothing in vetting are told once, and status says the versions and the gap"
echo "check-harness-vetting: it ends well"
