#!/usr/bin/env bash
# The admission policies that hold the dispatcher's rights on volumes, pods
# and Jobs to what the session runner and the CronJob templates do (ADR
# new-session-lifecycle, "The dispatcher's rights"), tried on a cluster.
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

die() { echo "check-dispatcher-admission: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: scripts/check-dispatcher-admission.sh CONTEXT"
cd "$(dirname "$0")/.."
k=(kubectl --context "$context")
ns="admission-trial-$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')"
as=(--as "system:serviceaccount:$ns:dispatcher")
parts="deletes volumes jobs"

echo "server: $("${k[@]}" version -o json | sed -n 's/.*"gitVersion": "\(.*\)".*/\1/p' | tail -1)"
"${k[@]}" api-resources --api-group=admissionregistration.k8s.io -o name | grep -qx validatingadmissionpolicies.admissionregistration.k8s.io ||
    die "this cluster serves no ValidatingAdmissionPolicy (Kubernetes 1.30 or later)"

cleanup() {
    for p in $parts; do
        "${k[@]}" delete validatingadmissionpolicybinding "dispatcher-$p-$ns" --ignore-not-found >/dev/null || true
        "${k[@]}" delete validatingadmissionpolicy "dispatcher-$p-$ns" --ignore-not-found >/dev/null || true
    done
    "${k[@]}" delete namespace "$ns" --ignore-not-found --wait=false >/dev/null || true
    echo "removed: namespace $ns, the policies and bindings dispatcher-{${parts// /,}}-$ns"
}
trap cleanup EXIT

"${k[@]}" create namespace "$ns" >/dev/null
# The policies as for an installation with a lifecycle agent, the backup
# (so the tiers' accounts) and the sessions' caches.
helm template t charts/carman --namespace "$ns" --set memory.image=m:0 --set agent.image=a:0 \
    --set dispatcher.image=d:0 --set backup.enabled=true --set backup.repository=r --set sessions.cache.storage=1Gi \
    --set-json 'agents=[{"name":"w","lifecycle":"sessions"}]' \
    --show-only templates/dispatcher-admission.yaml | "${k[@]}" apply -f - >/dev/null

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
job() {  # NAME LABELS-FLOW POD-SPEC-FIELDS (with its containers)
    cat <<YAML
apiVersion: batch/v1
kind: Job
metadata: {name: $1, labels: $2}
spec:
  suspend: true
  template:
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
for p in $parts; do
    for i in $(seq 30); do
        [ -n "$("${k[@]}" get validatingadmissionpolicy "dispatcher-$p-$ns" -o 'jsonpath={.status.observedGeneration}')" ] && break
        [ "$i" = 30 ] && die "the policy dispatcher-$p-$ns was not type-checked in 30 seconds"
        sleep 1
    done
    warnings="$("${k[@]}" get validatingadmissionpolicy "dispatcher-$p-$ns" -o 'jsonpath={.status.typeChecking.expressionWarnings}')"
    [ -z "$warnings" ] || die "the policy dispatcher-$p-$ns has type warnings: $warnings"
    echo "ok    dispatcher-$p-$ns type-checked with no warning"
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

try() {  # WANT(allowed|refused) WHAT KUBECTL-ARGS...
    local want="$1" what="$2" got
    shift 2
    total=$((total + 1))
    got="$(outcome "$@")"
    if [ "${got%%:*}" = "$want" ]; then echo "ok    $what: ${got%%:*}"; else echo "FAIL  $what: ${got%%:*}, want $want"; fails=$((fails + 1)); fi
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

try allowed "the owner deletes the library's volume" delete pvc library --wait=false

[ "$fails" = 0 ] || die "$fails of $total not as wanted"
echo "check-dispatcher-admission: all $total as wanted"
