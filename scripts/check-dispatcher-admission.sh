#!/usr/bin/env bash
# The admission policies that hold the dispatcher's rights on volumes, pods
# and Jobs to what the session runner and the CronJob templates do (ADR
# 0099, "The dispatcher's rights"), tried on a cluster.
# Run from the owner's machine, which may make a namespace and
# cluster-scoped objects; it touches no installation.
#
#   scripts/check-dispatcher-admission.sh CONTEXT
#
# In a throwaway namespace it applies the policies and bindings as the
# chart renders them for that namespace, gives an account named dispatcher
# the Role's rights there, and then, as that account (kubectl --as),
# deletes and makes what the runner and the templates do (allowed) and what
# they do not (refused by a policy, by name; any other error fails the
# check). Jobs and volumes are made as server dry runs, so nothing runs.
# The cluster's type check of every policy must have no warning. The
# owner's own delete of a refused object goes through. Everything it made
# is removed at the end, failed or not.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
# Codex's paths (ADR 0148, decision 5) are tried in both columns: a
# session's volume is mounted whole, so the policies name Codex's paths
# only in a standing agent's home, where its conversations
# (.codex/sessions) are admitted read-only and nothing else of .codex.
harness_side claude codex

die() { echo "check-dispatcher-admission: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: scripts/check-dispatcher-admission.sh CONTEXT"
cd "$(dirname "$0")/.."
k=(kubectl --context "$context")
ns="admission-trial-$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')"
as=(--as "system:serviceaccount:$ns:dispatcher")
parts="deletes volumes jobs"
# The Job policy again with one of its held maps empty (review C2 of the
# held accounts), for the cluster's type check only: no binding.
held_only="sessions templates"

echo "server: $("${k[@]}" version -o json | sed -n 's/.*"gitVersion": "\(.*\)".*/\1/p' | tail -1)"
"${k[@]}" api-resources --api-group=admissionregistration.k8s.io -o name | grepq -x validatingadmissionpolicies.admissionregistration.k8s.io ||
    die "this cluster serves no ValidatingAdmissionPolicy (Kubernetes 1.30 or later)"

cleanup() {
    for p in $parts; do
        "${k[@]}" delete validatingadmissionpolicybinding "dispatcher-$p-$ns" --ignore-not-found >/dev/null || true
        "${k[@]}" delete validatingadmissionpolicy "dispatcher-$p-$ns" --ignore-not-found >/dev/null || true
    done
    for v in $held_only; do
        "${k[@]}" delete validatingadmissionpolicy "dispatcher-jobs-$ns-$v" --ignore-not-found >/dev/null || true
    done
    "${k[@]}" delete namespace "$ns" --ignore-not-found --wait=false >/dev/null || true
    echo "removed: namespace $ns, the policies and bindings dispatcher-{${parts// /,}}-$ns, the policies dispatcher-jobs-$ns-{${held_only// /,}}"
}
trap cleanup EXIT

"${k[@]}" create namespace "$ns" >/dev/null
# The policies as for an installation with a lifecycle agent, the backup
# (so the tiers' accounts) and the sessions' caches, and an attended agent
# that shares a standing agent's work tree (workFrom, ADR
# 0119), and one that takes a standing agent's account and node directory
# (account:, ADR 0118), beside a job with a node directory of its own, and
# a tool of the tool cache (ADR 0123), so that the cluster
# type-checks those rules too.
# The tool cache's tool, here and for its Jobs below.
tc_tools='toolCache.tools=[{"name":"t","repository":"a/t","tag":"v{version}","assets":{"amd64":"t"},"checksums":"S","smoke":["-v"]}]'
helm template t charts/carman --namespace "$ns" --set memory.image=m:0 --set agent.image=a:0 \
    --set dispatcher.image=d:0 --set backup.enabled=true --set backup.repository=r --set sessions.cache.storage=1Gi \
    --set cloud.google.audience=aud \
    --set-json "$tc_tools" \
    --set-json 'agents=[{"name":"w","lifecycle":"sessions","sharedWork":"1Gi","hostPaths":["/srv/w"]},{"name":"platform","interactive":true},{"name":"director","lifecycle":"attended","tools":"all","workFrom":"platform"},{"name":"desk","interactive":true,"google":{"serviceAccount":"desk@x"},"hostPaths":["/srv/shared"]},{"name":"studio","lifecycle":"attended","tools":"all","account":"desk","google":{"serviceAccount":"desk@x"},"hostPaths":["/srv/shared"]},{"name":"h","schedule":"0 * * * *","hostPaths":["/srv/h"]}]' \
    --show-only templates/dispatcher-admission.yaml | "${k[@]}" apply -f - >/dev/null
# Held for sessions only (an attended agent's node directory), and for
# templates only (a job's): the other map is empty.
for v in $held_only; do
    case "$v" in
        sessions) agents='[{"name":"w","lifecycle":"sessions"},{"name":"studio","lifecycle":"attended","tools":"all","hostPaths":["/srv/shared"]}]' ;;
        templates) agents='[{"name":"w","lifecycle":"sessions"},{"name":"h","schedule":"0 * * * *","hostPaths":["/srv/h"]}]' ;;
    esac
    helm template t charts/carman --namespace "$ns-$v" --set memory.image=m:0 --set agent.image=a:0 \
        --set dispatcher.image=d:0 --set-json "agents=$agents" --show-only templates/dispatcher-admission.yaml |
        awk -v want="dispatcher-jobs-$ns-$v" 'BEGIN { RS = "\n---\n" } /\nkind: ValidatingAdmissionPolicy\n/ && index($0, "name: " want "\n") { print; found = 1 } END { exit !found }' |
        "${k[@]}" apply -f - >/dev/null || die "no Job policy rendered held for $v only"
done

# The dispatcher's account and the Role's rights on what is tried here.
# Pods have a scheduler nobody runs, so they never start and go at once.
"${k[@]}" -n "$ns" apply -f - >/dev/null <<YAML
apiVersion: v1
kind: ServiceAccount
metadata: {name: dispatcher}
automountServiceAccountToken: false
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: dispatcher}
rules:
  - {apiGroups: [""], resources: [persistentvolumeclaims], verbs: [get, list, create, delete]}
  - {apiGroups: [batch], resources: [jobs], verbs: [get, list, create, delete]}
  - {apiGroups: [""], resources: [pods], verbs: [get, list, delete]}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: dispatcher}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: dispatcher}
subjects: [{kind: ServiceAccount, name: dispatcher, namespace: $ns}]
YAML

pvc() {  # NAME LABELS-FLOW [SPEC-EXTRA]
    cat <<YAML
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: $1, labels: $2}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Mi}}${3:+, $3}}
YAML
}
job() {  # NAME LABELS-FLOW POD-SPEC-FIELDS (with its containers) [POD-LABELS-FLOW]
    cat <<YAML
apiVersion: batch/v1
kind: Job
metadata: {name: $1, labels: $2}
spec:
  suspend: true
  template:
    metadata: {labels: ${4:-{\}}}
    spec: {restartPolicy: Never, $3}
YAML
}
plain='containers: [{name: c, image: busybox}]'
secretenv() { echo "containers: [{name: c, image: busybox, env: [{name: X, valueFrom: {secretKeyRef: {name: $1, key: k}}}]}]"; }
claims() { local v="" c; for c in "$@"; do v="$v{name: $c, persistentVolumeClaim: {claimName: $c}}, "; done; echo "volumes: [${v%, }]"; }
objects() {
    pvc session-trial '{lifecycle: session, session: trial}'; echo ---
    pvc library '{app: memory}'; echo ---
    pvc session-bare '{}'; echo ---
    pvc data '{lifecycle: session}'; echo ---
    job volume-job '{lifecycle: volume-job}' "$plain"; echo ---
    job backup '{app: backup}' "$plain"; echo ---
    job other '{lifecycle: other}' "$plain"; echo ---
    for p in "session-pod {lifecycle: session, session: trial}" "memory-0 {app: memory}"; do
        cat <<YAML
apiVersion: v1
kind: Pod
metadata: {name: ${p%% *}, labels: ${p#* }}
spec: {schedulerName: nobody, $plain}
---
YAML
    done
}
objects | "${k[@]}" -n "$ns" apply -f - >/dev/null

# The cluster's type check of each policy against the kinds it matches.
for name in $(for p in $parts; do echo "dispatcher-$p-$ns"; done) $(for v in $held_only; do echo "dispatcher-jobs-$ns-$v"; done); do
    for i in $(seq 30); do
        [ -n "$("${k[@]}" get validatingadmissionpolicy "$name" -o 'jsonpath={.status.observedGeneration}')" ] && break
        [ "$i" = 30 ] && die "the policy $name was not type-checked in 30 seconds"
        sleep 1
    done
    warnings="$("${k[@]}" get validatingadmissionpolicy "$name" -o 'jsonpath={.status.typeChecking.expressionWarnings}')"
    [ -z "$warnings" ] || die "the policy $name has type warnings: $warnings"
    echo "ok    $name type-checked with no warning"
done

# A refusal counts only when a policy of these says it.
refusal="ValidatingAdmissionPolicy 'dispatcher-[a-z]*-$ns'"
fails=0 total=0
outcome() {  # KUBECTL-ARGS...: allowed, refused (by a policy) or error
    local out
    if out="$("${k[@]}" -n "$ns" "$@" 2>&1)"; then echo allowed
    elif grep -q "$refusal" <<<"$out"; then echo "refused: $out"
    else echo "error: $out"; fi
}

# A policy takes a moment to be in force: wait until each refuses, asked as
# dry runs so that nothing is deleted or made before.
for i in $(seq 60); do
    n=0
    case "$(outcome "${as[@]}" delete pvc library --dry-run=server)" in refused*) n=$((n + 1)) ;; esac
    case "$(outcome "${as[@]}" create --dry-run=server -f <(pvc session-x '{}'))" in refused*) n=$((n + 1)) ;; esac
    case "$(outcome "${as[@]}" create --dry-run=server -f <(job j '{}' "serviceAccountName: egress, $plain"))" in refused*) n=$((n + 1)) ;; esac
    [ "$n" = 3 ] && break
    [ "$i" = 60 ] && die "after 60 seconds $n of the 3 policies refuse"
    sleep 1
done

try() {  # WANT(allowed|refused|refused=WORDS) WHAT KUBECTL-ARGS...: WORDS, of the refusing rule's message
    local want="${1%%=*}" words="" what="$2" got
    [ "$1" = "$want" ] || words="${1#*=}"
    shift 2
    total=$((total + 1))
    got="$(outcome "$@")"
    if [ "${got%%:*}" = "$want" ] && { [ -z "$words" ] || grepq -F -- "$words" <<<"$got"; }; then echo "ok    $what: ${got%%:*}${words:+ (\"$words\")}"
    else echo "FAIL  $what: ${got%%:*}, want $want${words:+ by the rule that says \"$words\"}"; fails=$((fails + 1)); fi
    [ "$got" = allowed ] || printf '      %s\n' "$(printf %s "${got#*: }" | tr '\n' ' ' | cut -c1-400)"
    return 0
}
d=(--dry-run=server)

try allowed "the dispatcher deletes a session's volume" "${as[@]}" delete pvc session-trial --wait=false
try refused "the dispatcher deletes the library's volume" "${as[@]}" delete pvc library --wait=false
try refused "the dispatcher deletes a volume named session- with no label" "${as[@]}" delete pvc session-bare --wait=false
try refused "the dispatcher deletes a labelled volume not named session-" "${as[@]}" delete pvc data --wait=false
try allowed "the dispatcher deletes a volume job" "${as[@]}" delete job volume-job --wait=false
try refused "the dispatcher deletes another Job" "${as[@]}" delete job backup --wait=false
try refused "the dispatcher deletes a Job labelled lifecycle=other" "${as[@]}" delete job other --wait=false
try allowed "the dispatcher deletes a session's pod" "${as[@]}" delete pod session-pod --wait=false
try refused "the dispatcher deletes another pod" "${as[@]}" delete pod memory-0 --wait=false

try allowed "the dispatcher makes a session's volume" "${as[@]}" create "${d[@]}" -f <(pvc session-new '{lifecycle: session}')
try refused "the dispatcher makes an unlabelled volume" "${as[@]}" create "${d[@]}" -f <(pvc session-unlabelled '{}')
try refused "the dispatcher makes a labelled volume not named session-" "${as[@]}" create "${d[@]}" -f <(pvc data2 '{lifecycle: session}')
try refused "the dispatcher makes a session's volume as a clone of the library" "${as[@]}" create "${d[@]}" \
    -f <(pvc session-clone '{lifecycle: session}' 'dataSource: {kind: PersistentVolumeClaim, name: library}')

try allowed "the dispatcher starts an ordinary task's Job" "${as[@]}" create "${d[@]}" \
    -f <(job task '{app: notify}' "serviceAccountName: agent, $(secretenv cmem-tokens)")
try allowed "the dispatcher starts a session's Job" "${as[@]}" create "${d[@]}" \
    -f <(job session '{lifecycle: session, session: trial}' "serviceAccountName: agent, $(claims session-trial agent-session-caches), $(secretenv model-credential)")
try allowed "the dispatcher starts a tier's volume job" "${as[@]}" create "${d[@]}" \
    -f <(job tier '{lifecycle: volume-job}' "serviceAccountName: backup, $(claims session-trial), $(secretenv backup)")
try allowed "the dispatcher starts the reduce" "${as[@]}" create "${d[@]}" \
    -f <(job reduce '{lifecycle: volume-job}' "serviceAccountName: session-reduce, automountServiceAccountToken: false, volumes: [{name: scratch, emptyDir: {}}, {name: s, persistentVolumeClaim: {claimName: session-trial}}], $plain")
try refused "the dispatcher starts a Job as the proxy's account" "${as[@]}" create "${d[@]}" \
    -f <(job j1 '{}' "serviceAccountName: egress, $plain")
try refused "the dispatcher starts a Job on the library's volume" "${as[@]}" create "${d[@]}" \
    -f <(job j2 '{}' "serviceAccountName: agent, $(claims library), $plain")
try refused "the dispatcher starts a Job on the node's network" "${as[@]}" create "${d[@]}" \
    -f <(job j3 '{}' "serviceAccountName: agent, hostNetwork: true, $plain")
try refused "the dispatcher starts a Job with an added capability" "${as[@]}" create "${d[@]}" \
    -f <(job j8 '{}' "serviceAccountName: agent, containers: [{name: c, image: busybox, securityContext: {capabilities: {add: [SYS_ADMIN]}}}]")
try refused "the dispatcher starts a Job on a host port" "${as[@]}" create "${d[@]}" \
    -f <(job j9 '{}' "serviceAccountName: agent, containers: [{name: c, image: busybox, ports: [{containerPort: 80, hostPort: 8080}]}]")
try refused "the dispatcher starts a Job reading the proxy's credentials" "${as[@]}" create "${d[@]}" \
    -f <(job j4 '{}' "serviceAccountName: agent, $(secretenv egress-credentials)")
try refused "the dispatcher starts the reduce with the backup's secret" "${as[@]}" create "${d[@]}" \
    -f <(job j5 '{lifecycle: volume-job}' "serviceAccountName: session-reduce, automountServiceAccountToken: false, $(secretenv backup)")
try refused "the dispatcher starts a volume job on a node directory" "${as[@]}" create "${d[@]}" \
    -f <(job j6 '{lifecycle: volume-job}' "serviceAccountName: backup, volumes: [{name: h, hostPath: {path: /}}], $plain")
try refused "the dispatcher starts a session's Job on an agent's home" "${as[@]}" create "${d[@]}" \
    -f <(job j7 '{lifecycle: session}' "serviceAccountName: agent, $(claims session-trial home-agent-x-0), $plain")

# R6: only the bare reduce may read its agent's shared tree. A
# standing home still needs the exact work subpath, even read-only.
reduce_job() { # NAME AGENT CLAIM MOUNT-FIELDS [PVC-RO] [ACCOUNT] [MORE-MOUNTS]
    job "$1" '{lifecycle: volume-job}' "serviceAccountName: ${6:-session-reduce}, automountServiceAccountToken: false,
        volumes: [{name: lender, persistentVolumeClaim: {claimName: $3, readOnly: ${5:-true}}}],
        containers: [{name: session-reduce, image: a:0, command: [session-tier, archive-reduce],
          volumeMounts: [{name: lender, mountPath: /home/agent/work, $4}${7:-}]}]" "{app: session-reduce, archive-agent: $2}"
}
ro='subPath: work, readOnly: true'
try allowed "the reduce reads its standing work tree" "${as[@]}" create "${d[@]}" \
    -f <(reduce_job r1 director home-agent-platform-0 "$ro")
try allowed "the reduce reads its shared claim" "${as[@]}" create "${d[@]}" \
    -f <(reduce_job r2 w shared-work-w 'readOnly: true')
try refused "another agent's reduce reads the work tree" "${as[@]}" create "${d[@]}" \
    -f <(reduce_job r3 studio home-agent-platform-0 "$ro")
try refused "another agent's reduce reads the shared claim" "${as[@]}" create "${d[@]}" \
    -f <(reduce_job r4 director shared-work-w 'readOnly: true')
try refused "the reduce reads the whole home" "${as[@]}" create "${d[@]}" \
    -f <(reduce_job r5 director home-agent-platform-0 'readOnly: true')
try refused "the reduce reads the transcripts" "${as[@]}" create "${d[@]}" \
    -f <(reduce_job r6 director home-agent-platform-0 'subPath: .claude/projects, readOnly: true')
try refused "the reduce takes a writable claim" "${as[@]}" create "${d[@]}" \
    -f <(reduce_job r7 director home-agent-platform-0 "$ro" false)
try refused "the reduce takes a writable mount" "${as[@]}" create "${d[@]}" \
    -f <(reduce_job r8 w shared-work-w 'readOnly: false')
try refused "a volume Job with the store's account reads the tree" "${as[@]}" create "${d[@]}" \
    -f <(reduce_job r9 director home-agent-platform-0 "$ro" true backup)
try refused "a second mount takes the rest of the home" "${as[@]}" create "${d[@]}" \
    -f <(reduce_job r10 director home-agent-platform-0 "$ro" true session-reduce ', {name: lender, mountPath: /more, readOnly: true}')

# A standing agent's home in a session's Job (workFrom, ADR
# 0119): only the agent whose workFrom names it, only as
# its work tree read-write and its transcripts and Codex's conversations
# (ADR 0148) read-only; in another
# Job, only the backup's, and read-only, as its template mounts them.
home='volumes: [{name: h, persistentVolumeClaim: {claimName: home-agent-platform-0}}]'
mnt() { echo "containers: [{name: c, image: busybox, volumeMounts: [$1]}]"; }
good='{name: h, mountPath: /home/agent/work, subPath: work}, {name: h, mountPath: /p, subPath: .claude/projects, readOnly: true}, {name: h, mountPath: /c, subPath: .codex/sessions, readOnly: true}'
director='{agent: director}'
try allowed "a session's Job of the workFrom agent mounts the work tree, the transcripts and Codex's conversations" "${as[@]}" create "${d[@]}" \
    -f <(job w1 '{lifecycle: session}' "serviceAccountName: agent, $home, $(mnt "$good")" "$director")
try refused="mounts a claim its kind does not" "a session's Job of another attended agent mounts them" "${as[@]}" create "${d[@]}" \
    -f <(job w2 '{lifecycle: session}' "serviceAccountName: agent, $home, $(mnt "$good")" '{agent: studio}')
try refused="mounts a claim its kind does not" "a session's Job with no agent label mounts them" "${as[@]}" create "${d[@]}" \
    -f <(job w3 '{lifecycle: session}' "serviceAccountName: agent, $home, $(mnt "$good")")
try refused="other than as its work tree" "the workFrom agent's session Job mounts the whole home" "${as[@]}" create "${d[@]}" \
    -f <(job w4 '{lifecycle: session}' "serviceAccountName: agent, $home, $(mnt '{name: h, mountPath: /home/agent}')" "$director")
# (A subpath with .. is refused by the API itself, before any policy.)
try refused="other than as its work tree" "it mounts .claude" "${as[@]}" create "${d[@]}" \
    -f <(job w5 '{lifecycle: session}' "serviceAccountName: agent, $home, $(mnt '{name: h, mountPath: /x, subPath: .claude}')" "$director")
try refused="other than as its work tree" "it mounts the transcripts read-write" "${as[@]}" create "${d[@]}" \
    -f <(job w6 '{lifecycle: session}' "serviceAccountName: agent, $home, $(mnt '{name: h, mountPath: /p, subPath: .claude/projects}')" "$director")
try refused="other than as its work tree" "it mounts Codex's conversations read-write" "${as[@]}" create "${d[@]}" \
    -f <(job w17 '{lifecycle: session}' "serviceAccountName: agent, $home, $(mnt '{name: h, mountPath: /c, subPath: .codex/sessions}')" "$director")
try refused="other than as its work tree" "it mounts .codex, the standing agent's Codex home, read-only" "${as[@]}" create "${d[@]}" \
    -f <(job w18 '{lifecycle: session}' "serviceAccountName: agent, $home, $(mnt '{name: h, mountPath: /c, subPath: .codex, readOnly: true}')" "$director")
try refused="other than as its work tree" "it mounts Codex's sign-in read-only" "${as[@]}" create "${d[@]}" \
    -f <(job w19 '{lifecycle: session}' "serviceAccountName: agent, $home, $(mnt '{name: h, mountPath: /c/auth.json, subPath: .codex/auth.json, readOnly: true}')" "$director")
try refused="other than as its work tree" "it mounts by subPathExpr" "${as[@]}" create "${d[@]}" \
    -f <(job w7 '{lifecycle: session}' "serviceAccountName: agent, $home, containers: [{name: c, image: busybox, env: [{name: W, value: work}], volumeMounts: [{name: h, mountPath: /w, subPathExpr: \"\$(W)\"}]}]" "$director")
try refused="other than as its work tree" "it mounts the home whole under a second name" "${as[@]}" create "${d[@]}" \
    -f <(job w8 '{lifecycle: session}' "serviceAccountName: agent, volumes: [{name: h, persistentVolumeClaim: {claimName: home-agent-platform-0}}, {name: x, persistentVolumeClaim: {claimName: home-agent-platform-0}}], containers: [{name: c, image: busybox, volumeMounts: [$good, {name: x, mountPath: /x}]}]" "$director")
try refused="other than as its work tree" "an init container mounts the whole home" "${as[@]}" create "${d[@]}" \
    -f <(job w9 '{lifecycle: session}' "serviceAccountName: agent, $home, initContainers: [{name: i, image: busybox, volumeMounts: [{name: h, mountPath: /home/agent}]}], $(mnt "$good")" "$director")
# (The API refuses one container that mounts a volume and takes it as a
# device; here a second container takes it.)
try refused="other than as its work tree" "it takes the home as a device" "${as[@]}" create "${d[@]}" \
    -f <(job w10 '{lifecycle: session}' "serviceAccountName: agent, $home, containers: [{name: c, image: busybox, volumeMounts: [$good]}, {name: d, image: busybox, volumeDevices: [{name: h, devicePath: /dev/x}]}]" "$director")
try allowed "it takes a session's volume as a device" "${as[@]}" create "${d[@]}" \
    -f <(job w13 '{lifecycle: session}' "serviceAccountName: agent, volumes: [{name: h, persistentVolumeClaim: {claimName: home-agent-platform-0}}, {name: s, persistentVolumeClaim: {claimName: session-trial}}], containers: [{name: c, image: busybox, volumeMounts: [$good]}, {name: d, image: busybox, volumeDevices: [{name: s, devicePath: /dev/s}]}]" "$director")
try refused="mounts a claim its kind does not" "a Job of another kind mounts the home as an agent" "${as[@]}" create "${d[@]}" \
    -f <(job w11 '{}' "serviceAccountName: agent, $home, $(mnt '{name: h, mountPath: /h}')" '{agent: studio}')
try refused="mounts a claim its kind does not" "the workFrom agent's template as a Job that is not a session's" "${as[@]}" create "${d[@]}" \
    -f <(job w14 '{}' "serviceAccountName: agent, $home, $(mnt "$good")" "$director")
# Rule 4's account clause alone: mounted read-only, by an agent's account.
try refused="mounts a claim its kind does not" "a Job of another kind mounts the home read-only as an agent" "${as[@]}" create "${d[@]}" \
    -f <(job w16 '{}' "serviceAccountName: agent, $home, $(mnt '{name: h, mountPath: /h, readOnly: true}')" '{agent: studio}')
try allowed "the backup's Job mounts the home read-only" "${as[@]}" create "${d[@]}" \
    -f <(job w12 '{app: backup}' "serviceAccountName: backup, $home, $(mnt '{name: h, mountPath: /h, readOnly: true}')")
try refused="other than read-only" "the backup's Job mounts the home read-write" "${as[@]}" create "${d[@]}" \
    -f <(job w15 '{app: backup}' "serviceAccountName: backup, $home, $(mnt '{name: h, mountPath: /h}')")

# An entry's account: and its node directories (review S1 of the studio
# definition): only its agent's Jobs, a session's by its agent label, a
# template's by that or its app label; an attended agent's never in a
# template's Job.
shared='volumes: [{name: s, hostPath: {path: /srv/shared}}]'
try allowed "studio's session Job runs as the desk's account on its node directory" "${as[@]}" create "${d[@]}" \
    -f <(job a1 '{lifecycle: session}' "serviceAccountName: agent-desk, $shared, $plain" '{agent: studio}')
try refused="may not run as agent-desk" "another agent's session Job runs as the desk's account" "${as[@]}" create "${d[@]}" \
    -f <(job a2 '{lifecycle: session}' "serviceAccountName: agent-desk, $plain" "$director")
try refused="mounts a node directory" "another agent's session Job mounts studio's node directory" "${as[@]}" create "${d[@]}" \
    -f <(job a3 '{lifecycle: session}' "serviceAccountName: agent, $shared, $plain" "$director")
try refused="may not run as agent-desk" "a session Job with no agent label runs as the desk's account" "${as[@]}" create "${d[@]}" \
    -f <(job a4 '{lifecycle: session}' "serviceAccountName: agent-desk, $plain")
try refused="may not run as agent-desk" "studio's template as a Job that is not a session's runs as the desk's account" "${as[@]}" create "${d[@]}" \
    -f <(job a5 '{}' "serviceAccountName: agent-desk, $plain" '{agent: studio, app: agent-studio}')
try refused="mounts a node directory" "studio's template as a Job that is not a session's mounts its node directory" "${as[@]}" create "${d[@]}" \
    -f <(job a6 '{}' "serviceAccountName: agent, $shared, $plain" '{agent: studio, app: agent-studio}')
try allowed "a job's template mounts its own node directory" "${as[@]}" create "${d[@]}" \
    -f <(job a7 '{}' "serviceAccountName: agent, volumes: [{name: h, hostPath: {path: /srv/h}}], $plain" '{app: agent-h}')
try refused="mounts a node directory" "another job's template mounts it" "${as[@]}" create "${d[@]}" \
    -f <(job a8 '{}' "serviceAccountName: agent, volumes: [{name: h, hostPath: {path: /srv/h}}], $plain" '{app: agent-w}')
try refused="may not run as agent-desk" "studio's session Job with only its app label runs as the desk's account" "${as[@]}" create "${d[@]}" \
    -f <(job a10 '{lifecycle: session}' "serviceAccountName: agent-desk, $plain" '{app: agent-studio}')
try refused="mounts a node directory" "studio's session Job mounts its node directory with a trailing slash" "${as[@]}" create "${d[@]}" \
    -f <(job a11 '{lifecycle: session}' "serviceAccountName: agent, volumes: [{name: s, hostPath: {path: /srv/shared/}}], $plain" '{agent: studio}')
try allowed "a lifecycle agent's session Job mounts its own node directory, held for its sessions and its template" "${as[@]}" create "${d[@]}" \
    -f <(job a12 '{lifecycle: session}' "serviceAccountName: agent, volumes: [{name: s, hostPath: {path: /srv/w}}], $plain" '{agent: w}')
try refused="mounts a node directory" "a template's Job of w with h's app label mounts h's node directory" "${as[@]}" create "${d[@]}" \
    -f <(job a13 '{}' "serviceAccountName: agent, volumes: [{name: h, hostPath: {path: /srv/h}}], $plain" '{agent: w, app: agent-h}')
try refused="may not run as agent-desk" "a volume job runs as the desk's account" "${as[@]}" create "${d[@]}" \
    -f <(job a9 '{lifecycle: volume-job}' "serviceAccountName: agent-desk, $plain" '{agent: studio}')

# The tool cache (ADR 0123): every Job mounts it read-only, the
# claim and each mount, but its own job's, which holds nothing else.
tc='{name: tc, persistentVolumeClaim: {claimName: tool-cache, readOnly: true}}'
tcrw='{name: tc, persistentVolumeClaim: {claimName: tool-cache}}'
ro='{name: tc, mountPath: /opt/agent-tools, readOnly: true}'
try allowed "a session's Job mounts the tool cache read-only" "${as[@]}" create "${d[@]}" \
    -f <(job t1 '{lifecycle: session}' "serviceAccountName: agent, volumes: [$tc, {name: s, persistentVolumeClaim: {claimName: session-trial}}], $(mnt "$ro")" '{agent: w}')
try refused="the tool cache other than read-only" "a session's Job mounts it read-write" "${as[@]}" create "${d[@]}" \
    -f <(job t2 '{lifecycle: session}' "serviceAccountName: agent, volumes: [$tc], $(mnt '{name: tc, mountPath: /opt/agent-tools}')" '{agent: w}')
try refused="the tool cache other than read-only" "a session's Job mounts it read-only from a claim that is not" "${as[@]}" create "${d[@]}" \
    -f <(job t3 '{lifecycle: session}' "serviceAccountName: agent, volumes: [$tcrw], $(mnt "$ro")" '{agent: w}')
try refused="the tool cache other than read-only" "an init container mounts it read-write" "${as[@]}" create "${d[@]}" \
    -f <(job t4 '{}' "serviceAccountName: agent, volumes: [$tc], initContainers: [{name: i, image: busybox, volumeMounts: [{name: tc, mountPath: /x}]}], $(mnt "$ro")" '{app: agent-h}')
try allowed "a template's Job mounts it read-only" "${as[@]}" create "${d[@]}" \
    -f <(job t5 '{}' "serviceAccountName: agent, volumes: [$tc], $(mnt "$ro")" '{app: agent-h}')
# Its own Job: as the dispatcher makes it from the CronJob tool-cache.yaml
# renders here (TASK_ variables added to its first container, and the
# starter's labels and annotations to its pod), and that Job changed in
# one thing each, which the policy refuses (reviews of the slice: what it
# fetches from, where the download runs with the volume writable, what
# could run beside its steps, what the binary under test in smoke would
# run as: an agent's name, its own confinement, names or DNS of its own).
command -v python3 >/dev/null || die "python3 makes the tool cache's Jobs from its template"
# The template's objects, as one List whichever way kubectl prints several
# (a List, or the objects one after another: scripts/kube-list.py).
tc_cron="$(helm template t charts/carman --namespace "$ns" --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 \
    --set-json "$tc_tools" --show-only templates/tool-cache.yaml | "${k[@]}" create --dry-run=client -o json -f - |
    python3 -I scripts/kube-list.py)" || die "the tool cache's template could not be read as kubectl's objects"
tc_job() {  # NAME VARIANT: the tool cache's Job, as made or changed so
    python3 -I -c '
import copy, json, sys
name, variant = sys.argv[1], sys.argv[2]
cron = [o for o in json.load(sys.stdin)["items"] if o["kind"] == "CronJob"][0]
spec = cron["spec"]["jobTemplate"]["spec"]
pod = spec["template"]["spec"]
def ctr(n): return [c for c in pod.get("initContainers", []) + pod["containers"] if c["name"] == n][0]
def tool_cache(c): return [e for e in c["env"] if e["name"] == "TOOL_CACHE"][0]
pod["containers"][0]["env"] += [{"name": k, "value": "x"} for k in ("TASK_ATTEMPT", "TASK_CLASS", "TASK_ID")]
meta = spec["template"].setdefault("metadata", {})
meta.setdefault("labels", {}).update({"dispatcher/task": "x", "dispatcher/attempt": "1"})
meta.setdefault("annotations", {}).update({"dispatcher/task": "x", "dispatcher/attempt": "x-1", "dispatcher/class": "tool-cache"})
def sc(n): return ctr(n)["securityContext"]
def other(old, new):
    for n in ("fetch", "smoke", "place"):
        e = tool_cache(ctr(n)); e["value"] = e["value"].replace(old, new)
change = {
    "as made": lambda: None,
    "another repository": lambda: other("\"a/t\"", "\"someone/else\""),
    "another host": lambda: other("https://api.github.com", "https://elsewhere.example"),
    "smoke mounts the cache": lambda: ctr("smoke")["volumeMounts"].append({"name": "cache", "mountPath": "/cache"}),
    "fetch mounts it writable": lambda: ctr("fetch")["volumeMounts"][0].pop("readOnly"),
    "another configMap": lambda: [v["configMap"].update(name="other") for v in pod["volumes"] if "configMap" in v],
    "a variable more": lambda: ctr("smoke")["env"].append({"name": "HTTPS_PROXY", "value": "http://egress:3128"}),
    "a secret": lambda: ctr("place")["env"].append({"name": "X", "valueFrom": {"secretKeyRef": {"name": "cmem-tokens", "key": "worker"}}}),
    "a hook": lambda: ctr("place").update(lifecycle={"postStart": {"exec": {"command": ["sh", "-c", "true"]}}}),
    "a sidecar": lambda: ctr("fetch").update(restartPolicy="Always"),
    "processes shared": lambda: pod.update(shareProcessNamespace=True),
    "a container more": lambda: pod["containers"].append(dict(copy.deepcopy(ctr("place")), name="place2")),
    "a command of its own": lambda: ctr("place").update(command=["sh", "-c", "cp /x /cache/t/current"]),
    "another image": lambda: ctr("place").update(image="busybox"),
    "arguments": lambda: ctr("place").update(args=["--cache", "/elsewhere"]),
    "its account token": lambda: pod.pop("automountServiceAccountToken"),
    "a token for the dispatcher": lambda: pod["volumes"].append({"name": "p", "projected": {"sources": [{"serviceAccountToken": {"audience": "dispatcher", "path": "token"}}]}}),
    "a working directory on the volume": lambda: ctr("place").update(workingDir="/cache/x"),
    "a termination message on the volume": lambda: ctr("place").update(terminationMessagePath="/cache/t/99.0.0/t"),
    "another user": lambda: pod["securityContext"].update(runAsUser=0, runAsNonRoot=False),
    "another fsGroup change policy": lambda: pod["securityContext"].update(fsGroupChangePolicy="Always"),
    "no fsGroup change policy": lambda: pod["securityContext"].pop("fsGroupChangePolicy"),
    "a writable root": lambda: ctr("smoke")["securityContext"].update(readOnlyRootFilesystem=False),
    "two pods at once": lambda: spec.update(parallelism=2),
    "a TASK_ variable in smoke": lambda: ctr("smoke")["env"].append({"name": "TASK_ID", "value": "x"}),
    "an agent label": lambda: meta["labels"].update(agent="director"),
    "another app label": lambda: meta["labels"].update(app="dispatcher"),
    "a label more": lambda: meta["labels"].update(role="x"),
    "no seccomp profile": lambda: pod["securityContext"].pop("seccompProfile"),
    "seccomp unconfined": lambda: pod["securityContext"].update(seccompProfile={"type": "Unconfined"}),
    "a seccomp profile of a step": lambda: sc("smoke").update(seccompProfile={"type": "Unconfined"}),
    "an AppArmor profile of a step": lambda: sc("smoke").update(appArmorProfile={"type": "Unconfined"}),
    "AppArmor by annotation": lambda: meta["annotations"].update({"container.apparmor.security.beta.kubernetes.io/smoke": "unconfined"}),
    "SELinux options of a step": lambda: sc("smoke").update(seLinuxOptions={"type": "spc_t"}),
    "SELinux options of the pod": lambda: pod["securityContext"].update(seLinuxOptions={"type": "spc_t"}),
    "an unmasked /proc": lambda: (sc("smoke").update(procMount="Unmasked"), pod.update(hostUsers=False)),
    "host aliases": lambda: pod.update(hostAliases=[{"ip": "192.0.2.1", "hostnames": ["api.github.com"]}]),
    "a DNS config": lambda: pod.update(dnsConfig={"searches": ["example.com"]}),
    "another DNS policy": lambda: pod.update(dnsPolicy="Default"),
    "a runtime class": lambda: pod.update(runtimeClassName="runc"),
    "a user namespace": lambda: pod.update(hostUsers=False),
}[variant]()
print(json.dumps({"apiVersion": "batch/v1", "kind": "Job", "metadata": {"name": name}, "spec": dict(spec, suspend=True)}))
' "$1" "$2" <<<"$tc_cron"
}
try allowed "the tool cache's own Job, as its template makes it, writes it" "${as[@]}" create "${d[@]}" -f <(tc_job t6 "as made")
n=11
for variant in "another repository" "another host" "smoke mounts the cache" "fetch mounts it writable" "another configMap" \
    "a variable more" "a secret" "a hook" "a sidecar" "processes shared" "a container more" "a command of its own" \
    "another image" "arguments" "its account token" "a token for the dispatcher" "a working directory on the volume" \
    "a termination message on the volume" "another user" "another fsGroup change policy" "no fsGroup change policy" \
    "a writable root" "two pods at once" \
    "a TASK_ variable in smoke" "an agent label" "another app label" "a label more" "no seccomp profile" \
    "seccomp unconfined" "a seccomp profile of a step" "an AppArmor profile of a step" "AppArmor by annotation" \
    "SELinux options of a step" "SELinux options of the pod" "host aliases" "a DNS config" "another DNS policy" \
    "a runtime class"; do
    try refused="is not as its template makes it" "the tool cache's Job with $variant" "${as[@]}" create "${d[@]}" -f <(tc_job "t$n" "$variant")
    n=$((n + 1))
done
# Refused, but perhaps before the policy: the API refuses an unmasked
# /proc in the node's user namespace, and a cluster without user
# namespaces drops hostUsers (and so lets the Job through as made).
for variant in "an unmasked /proc" "a user namespace"; do
    try refused "the tool cache's Job with $variant" "${as[@]}" create "${d[@]}" -f <(tc_job "t$n" "$variant")
    n=$((n + 1))
done
try refused="may not run as tool-cache" "the tool cache's account in a session's Job" "${as[@]}" create "${d[@]}" \
    -f <(job t10 '{lifecycle: session}' "serviceAccountName: tool-cache, automountServiceAccountToken: false, $plain" '{agent: w}')

try allowed "the owner deletes the library's volume" delete pvc library --wait=false

[ "$fails" = 0 ] || die "$fails of $total not as wanted"
echo "check-dispatcher-admission: all $total as wanted"
