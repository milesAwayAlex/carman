#!/usr/bin/env bash
# The session tiers' Jobs in a sandbox trial (ADR 0099):
# a session's volume, as a session's pod lays it out, copied to a restic
# store by a Job made from the trial's session-tier template, the volume
# deleted, restored onto a new volume and compared file by file with what
# was written, then the copy archived. The Jobs are made as the lifecycle's
# runner makes them (RunOnVolume): the template's job, its command replaced,
# the volume at /session, an empty directory at /scratch. The store is a
# stand-in for restic's REST server (scripts/restic-store-stand-in.py) in the
# trial; nothing leaves the namespace and no model is asked.
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-session-tier-trial.sh CONTEXT [--keep]
#
# IMAGE is an agent image (restic, python3 and git in it); the checkout's
# scripts are laid over it. The trial is taken down at the end unless --keep.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_side claude \
    'the session volume'\''s layout with Codex'\''s home beside the first harness'\''s (B3b)'
cd "$(dirname "$0")/.."
context="${1:-}" keep="${2:-}"
die() { echo "check-session-tier-trial: $*" >&2; exit 1; }
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-session-tier-trial.sh CONTEXT [--keep]"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an agent image"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
work=".local/trial/$name/tiers"
mkdir -p "$work"
sid=11111111-2222-4333-8444-555555555555

cat > "$work/values.yaml" <<EOF
backup:
  enabled: true
  repository: rest:http://${pre}session-store:8000/
agents:
  - name: worker
    lifecycle: sessions
EOF
TRIAL_VALUES="$work/values.yaml" scripts/trial.sh "$context" up
finish() {
    [ "$keep" = --keep ] || { scripts/trial.sh "$context" down >/dev/null || echo "the trial was not taken down; scripts/trial.sh $context list says what is left" >&2; }
}
trap finish EXIT

lbl="trial=$name"
image="$("${kube[@]}" get "cronjob/${pre}session-tier" -o 'jsonpath={.spec.jobTemplate.spec.template.spec.containers[0].image}')"
[ -n "$image" ] || die "the trial has no session-tier template"
"${kube[@]}" create secret generic "${pre}backup" --from-literal=password="$(openssl rand -hex 16)" >/dev/null
"${kube[@]}" label secret "${pre}backup" "$lbl" >/dev/null
"${kube[@]}" create configmap "${pre}session-store" --from-file=store.py=scripts/restic-store-stand-in.py >/dev/null
"${kube[@]}" label configmap "${pre}session-store" "$lbl" >/dev/null

# The objects of this check, each labelled for the trial's down.
pod_spec() {  # NAME CLAIM-OR-EMPTY COMMAND: a pod of the agent image, run as the template's pods are
    python3 - "$1" "$2" "$3" "$name" "$image" <<'PY'
import json, sys
name, claim, command, trial, image = sys.argv[1:]
vols, mounts = [{"name": "scratch", "emptyDir": {}}], [{"name": "scratch", "mountPath": "/scratch"}]
if claim:
    vols.append({"name": "session", "persistentVolumeClaim": {"claimName": claim}})
    mounts.append({"name": "session", "mountPath": "/session"})
print(json.dumps({"apiVersion": "v1", "kind": "Pod", "metadata": {"name": name, "labels": {"trial": trial}},
    "spec": {"restartPolicy": "Never", "securityContext": {"runAsNonRoot": True, "runAsUser": 10001, "runAsGroup": 10001, "fsGroup": 10001},
        "containers": [{"name": "c", "image": image, "command": ["sh", "-c", command], "env": [{"name": "HOME", "value": "/scratch"}],
            "volumeMounts": mounts, "resources": {"requests": {"cpu": "10m", "memory": "32Mi"}, "limits": {"memory": "256Mi"}}}],
        "volumes": vols}}))
PY
}
run_pod() {  # NAME CLAIM COMMAND: runs it to its end, prints its log
    pod_spec "$1" "$2" "$3" | "${kube[@]}" apply -f - >/dev/null
    for _ in $(seq 1 120); do
        phase="$("${kube[@]}" get "pod/$1" -o 'jsonpath={.status.phase}')"
        case "$phase" in Succeeded) break ;; Failed) "${kube[@]}" logs "pod/$1" >&2; die "the pod $1 failed" ;; esac
        sleep 2
    done
    [ "$phase" = Succeeded ] || die "the pod $1 did not end: $phase"
    "${kube[@]}" logs "pod/$1"
    "${kube[@]}" delete "pod/$1" --wait=true --timeout=60s >/dev/null
}
claim() {  # NAME
    printf '{"apiVersion":"v1","kind":"PersistentVolumeClaim","metadata":{"name":"%s","labels":{"trial":"%s"}},"spec":{"accessModes":["ReadWriteOnce"],"resources":{"requests":{"storage":"100Mi"}}}}' "$1" "$name" |
        "${kube[@]}" apply -f - >/dev/null
}
# A Job as the runner makes it from the template: its command replaced, the
# volume at /session (read-only for a copy), an empty directory at /scratch.
tier_job() {  # NAME CLAIM READONLY ARGS...: runs it to its end, prints its termination message
    # TEMPLATE (session-tier) and SCRATCH (a claim at /scratch, else an empty directory) from the environment.
    local job="$1" vol="$2" ro="$3"
    shift 3
    "${kube[@]}" get "cronjob/${pre}${TEMPLATE:-session-tier}" -o json | SCRATCH="${SCRATCH:-}" python3 -c '
import json, os, sys
cj = json.load(sys.stdin)
job, vol, ro, name, args = sys.argv[1], sys.argv[2], sys.argv[3] == "true", sys.argv[4], sys.argv[5:]
spec = cj["spec"]["jobTemplate"]["spec"]
pod = spec["template"]["spec"]
c = pod["containers"][0]
c["command"], c["args"] = ["session-tier"] + args, []
c["terminationMessagePolicy"] = "FallbackToLogsOnError"
c.setdefault("env", []).append({"name": "SESSION_SCRATCH", "value": "/scratch"})
if len(args) > 1:
    c.setdefault("env", []).append({"name": "SESSION_RECORD", "value": json.dumps({"session": {"id": args[1]}, "task": {"title": "a trial"}})})
c.setdefault("volumeMounts", []).append({"name": "scratch", "mountPath": "/scratch"})
scratch = os.environ.get("SCRATCH")
pod.setdefault("volumes", []).append({"name": "scratch", "persistentVolumeClaim": {"claimName": scratch}} if scratch else {"name": "scratch", "emptyDir": {}})
if vol:
    c["volumeMounts"].append({"name": "session", "mountPath": "/session", "readOnly": ro})
    pod["volumes"].append({"name": "session", "persistentVolumeClaim": {"claimName": vol, "readOnly": ro}})
spec["template"].setdefault("metadata", {}).setdefault("labels", {})["trial"] = name
print(json.dumps({"apiVersion": "batch/v1", "kind": "Job", "metadata": {"name": job, "labels": {"trial": name}}, "spec": spec}))
' "$job" "$vol" "$ro" "$name" "$@" | "${kube[@]}" apply -f - >/dev/null
    for _ in $(seq 1 150); do
        state="$("${kube[@]}" get "job/$job" -o 'jsonpath={.status.succeeded}/{.status.failed}')"
        case "$state" in 1/*) break ;; */1) "${kube[@]}" logs "job/$job" >&2 || true; die "the Job $job failed" ;; esac
        sleep 2
    done
    [ "${state%%/*}" = 1 ] || die "the Job $job did not end: $state"
    "${kube[@]}" get pods -l "job-name=$job" -o 'jsonpath={.items[0].status.containerStatuses[0].state.terminated.message}'
}
manifest='import hashlib, os, stat
for d, dirs, files in sorted(os.walk("/session")):
    dirs.sort()
    for n in sorted(dirs + files):
        p = os.path.join(d, n); st = os.lstat(p)
        if stat.S_ISREG(st.st_mode):
            print("f", os.path.relpath(p, "/session"), oct(stat.S_IMODE(st.st_mode)), hashlib.sha256(open(p, "rb").read()).hexdigest())
        elif stat.S_ISLNK(st.st_mode):
            print("l", os.path.relpath(p, "/session"), os.readlink(p))
        elif stat.S_ISDIR(st.st_mode) and n != "lost+found":
            print("d", os.path.relpath(p, "/session"))'

# The store, in the trial.
pod_spec "${pre}session-store" "" "exec python3 -I /etc/store/store.py /scratch 8000" | python3 -c '
import json, sys
p, pre = json.load(sys.stdin), sys.argv[1]
p["spec"]["restartPolicy"] = "Always"
p["metadata"]["labels"]["app"] = pre + "session-store"
p["spec"]["containers"][0]["volumeMounts"].append({"name": "store", "mountPath": "/etc/store"})
p["spec"]["volumes"].append({"name": "store", "configMap": {"name": pre + "session-store"}})
print(json.dumps(p))' "$pre" | "${kube[@]}" apply -f - >/dev/null
printf '{"apiVersion":"v1","kind":"Service","metadata":{"name":"%ssession-store","labels":{"trial":"%s"}},"spec":{"selector":{"app":"%ssession-store","trial":"%s"},"ports":[{"port":8000}]}}' "$pre" "$name" "$pre" "$name" |
    "${kube[@]}" apply -f - >/dev/null
"${kube[@]}" wait --for=condition=Ready "pod/${pre}session-store" --timeout=180s >/dev/null || die "the store did not start"

# A session's volume: its transcript, a working directory with a commit on
# no remote and a file not tracked, a registered command's log.
claim "${pre}sv-1"
run_pod "${pre}sv-fill" "${pre}sv-1" "set -e
mkdir -p /session/projects/-session-work /session/work /session/commands
python3 -c 'import hashlib
for i in range(1, 2001): print(\"{\\\"n\\\":%d,\\\"t\\\":\\\"%s\\\"}\" % (i, hashlib.sha512(str(i).encode()).hexdigest() * 4))' > /session/projects/-session-work/$sid.jsonl
echo ran > /session/commands/1.log
git init -q -b main /session/work/repo && cd /session/work/repo && echo one > f && git add f
git -c user.name=a -c user.email=a@example.invalid commit -q -m 'not pushed'
echo note > untracked.txt
python3 -c '$manifest'" > "$work/written"
[ "$(grep -c '^f ' "$work/written")" -ge 4 ] || die "the volume was not written: $(cat "$work/written")"

said="$(tier_job "${pre}copy-1" "${pre}sv-1" true copy "$sid" "copy-$sid-1" /session)"
snap="$(printf '%s' "$said" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d["files"] >= 4, d; print(d["snapshot"])')" ||
    die "the copy's Job did not say what it kept: $said"
echo "copied: $said"
# An ended pod that mounted a claim holds it from deletion until it goes:
# the copy's Job goes first, as the runner's DeleteVolume takes it.
"${kube[@]}" delete job "${pre}copy-1" --cascade=foreground --wait=true --timeout=120s >/dev/null
"${kube[@]}" delete pvc "${pre}sv-1" --wait=true --timeout=120s >/dev/null || die "the copied volume was not deleted"
claim "${pre}sv-2"
said="$(tier_job "${pre}restore-1" "${pre}sv-2" false restore "$sid" "$snap" /session)"
echo "restored: $said"
run_pod "${pre}sv-read" "${pre}sv-2" "python3 -c '$manifest'" > "$work/restored"
# Modes aside: a pod that mounts the volume with an fsGroup (as session
# pods do) may have the kubelet add the group's write bit (with
# OnRootMismatch, where the volume's top is not yet the group's: a new
# claim); session-tier compares modes as its own pod sees them.
nomode() { awk '$1 == "f" {$3 = ""} {print}' "$1"; }
diff <(nomode "$work/written") <(nomode "$work/restored") >&2 || die "the restored volume differs from the one written"
# The archive: three Jobs on a scratch claim; the reduce from the bare
# template, in a pod with no credential, token or network (review M1).
claim "${pre}sv-scratch"
SCRATCH="${pre}sv-scratch" tier_job "${pre}archive-1-fetch" "" true archive-fetch "$sid" "$snap" "archive-$sid-1" >/dev/null
TEMPLATE=session-reduce SCRATCH="${pre}sv-scratch" tier_job "${pre}archive-1-reduce" "" true archive-reduce >/dev/null
# The pod as the cluster made it: no token mounted, no variable but the
# scratch's, no volume but the scratch, no label the proxy admits. A trial
# makes no ServiceAccount or NetworkPolicy (a sandbox refuses them): its pods
# run as the namespace's default, and the chart's check holds the rest.
"${kube[@]}" get pods -l "job-name=${pre}archive-1-reduce" -o json | python3 -c 'import json,sys
p = json.load(sys.stdin)["items"][0]
s, c = p["spec"], p["spec"]["containers"][0]
bad = []
if s.get("automountServiceAccountToken") is not False: bad.append("token")
if [v["name"] for v in s.get("volumes", [])] != ["scratch"]: bad.append("volumes %s" % s.get("volumes"))
if [m["mountPath"] for m in c.get("volumeMounts", [])] != ["/scratch"]: bad.append("mounts %s" % c.get("volumeMounts"))
if [e["name"] for e in c.get("env", [])] != ["SESSION_SCRATCH"] or c.get("envFrom"): bad.append("env %s" % c.get("env"))
if "app.kubernetes.io/component" in p["metadata"].get("labels", {}): bad.append("labels")
if s.get("hostNetwork") or s.get("hostPID") or s.get("hostIPC"): bad.append("host")
assert not bad, bad' || die "the reduce's pod holds more than its scratch"
echo "reduced: a pod with no token, no variable but SESSION_SCRATCH, no volume but the scratch"
said="$(SCRATCH="${pre}sv-scratch" tier_job "${pre}archive-1" "" true archive "$sid" "$snap" "archive-$sid-1")"
printf '%s' "$said" | python3 -c 'import json,sys
d = json.load(sys.stdin)
assert d["forgot"] == sys.argv[1] and "work/repo(commits untracked)" in d["kept"], d' "$snap" || die "the archive's Job did not say it kept the work not pushed and forgot the copy: $said"
echo "archived: $said"
echo "check-session-tier-trial: a session's volume copied, deleted, restored whole and archived by Jobs from the trial's template"
