#!/usr/bin/env bash
# The admission policy that holds the dispatcher's deletes to what the
# session runner makes (ADR new-session-lifecycle, "The dispatcher's
# rights"), tried on a cluster. Run from the owner's machine, which may
# make a namespace and cluster-scoped objects; it touches no installation.
#
#   scripts/check-dispatcher-deletes.sh CONTEXT
#
# In a throwaway namespace it applies the policy and binding as the chart
# renders them for that namespace, gives an account named dispatcher the
# Role's volume, Job and pod rights there, and then, as that account
# (kubectl --as), deletes and makes what the runner does (allowed) and what
# it does not (refused); the owner's own delete of a refused object goes
# through. Everything it made is removed at the end, failed or not.
set -euo pipefail

die() { echo "check-dispatcher-deletes: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: scripts/check-dispatcher-deletes.sh CONTEXT"
cd "$(dirname "$0")/.."
k=(kubectl --context "$context")
ns="deletes-trial-$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')"
as=(--as "system:serviceaccount:$ns:dispatcher")
policy="dispatcher-deletes-$ns"

echo "server: $("${k[@]}" version -o json | sed -n 's/.*"gitVersion": "\(.*\)".*/\1/p' | tail -1)"
"${k[@]}" api-resources --api-group=admissionregistration.k8s.io -o name | grep -qx validatingadmissionpolicies.admissionregistration.k8s.io ||
    die "this cluster serves no ValidatingAdmissionPolicy (Kubernetes 1.30 or later)"

cleanup() {
    "${k[@]}" delete validatingadmissionpolicybinding "$policy" --ignore-not-found >/dev/null || true
    "${k[@]}" delete validatingadmissionpolicy "$policy" --ignore-not-found >/dev/null || true
    "${k[@]}" delete namespace "$ns" --ignore-not-found --wait=false >/dev/null || true
    echo "removed: namespace $ns, policy and binding $policy"
}
trap cleanup EXIT

"${k[@]}" create namespace "$ns" >/dev/null
helm template t charts/carman --namespace "$ns" --set memory.image=m:0 --set agent.image=a:0 \
    --set dispatcher.image=d:0 --set backup.repository=r --set-json 'agents=[{"name":"w","lifecycle":"sessions"}]' \
    --show-only templates/dispatcher-deletes.yaml | "${k[@]}" apply -f - >/dev/null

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

pvc() {  # NAME LABELS-JSON
    cat <<YAML
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: $1, labels: $2}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Mi}}}
YAML
}
objects() {
    pvc session-trial '{lifecycle: session, session: trial}'; echo ---
    pvc library '{app: memory}'; echo ---
    for j in "volume-job {lifecycle: volume-job}" "backup {app: backup}"; do
        cat <<YAML
apiVersion: batch/v1
kind: Job
metadata: {name: ${j%% *}, labels: ${j#* }}
spec:
  suspend: true
  template:
    spec: {restartPolicy: Never, containers: [{name: c, image: busybox}]}
---
YAML
    done
    for p in "session-pod {lifecycle: session, session: trial}" "memory-0 {app: memory}"; do
        cat <<YAML
apiVersion: v1
kind: Pod
metadata: {name: ${p%% *}, labels: ${p#* }}
spec: {schedulerName: nobody, containers: [{name: c, image: busybox}]}
---
YAML
    done
}
objects | "${k[@]}" -n "$ns" apply -f - >/dev/null

# A policy takes a moment to be in force: wait for the first refusal,
# asked as a dry run so that nothing is deleted before it is.
for i in $(seq 30); do
    if ! "${k[@]}" -n "$ns" "${as[@]}" delete pvc library --dry-run=server >/dev/null 2>&1; then break; fi
    [ "$i" = 30 ] && die "the policy refused nothing in 30 seconds"
    sleep 1
done

fails=0
try() {  # WANT(allowed|refused) WHAT KUBECTL-ARGS...
    local want="$1" what="$2" out got
    shift 2
    if out="$("${k[@]}" -n "$ns" "$@" 2>&1)"; then got=allowed; else got=refused; fi
    if [ "$got" = "$want" ]; then echo "ok    $what: $got"; else echo "FAIL  $what: $got, want $want"; fails=$((fails + 1)); fi
    [ "$got" = refused ] && echo "      ${out//$'\n'/ }"
    return 0
}
try allowed "the dispatcher deletes a session's volume" "${as[@]}" delete pvc session-trial --wait=false
try refused "the dispatcher deletes the library's volume" "${as[@]}" delete pvc library --wait=false
try allowed "the dispatcher deletes a volume job" "${as[@]}" delete job volume-job --wait=false
try refused "the dispatcher deletes another Job" "${as[@]}" delete job backup --wait=false
try allowed "the dispatcher deletes a session's pod" "${as[@]}" delete pod session-pod --wait=false
try refused "the dispatcher deletes another pod" "${as[@]}" delete pod memory-0 --wait=false
try allowed "the dispatcher makes a session's volume" "${as[@]}" apply -f <(pvc session-new '{lifecycle: session}')
try refused "the dispatcher makes an unlabelled volume" "${as[@]}" apply -f <(pvc session-bare '{}')
try refused "the dispatcher makes a labelled volume not named session-" "${as[@]}" apply -f <(pvc data '{lifecycle: session}')
try allowed "the owner deletes the library's volume" delete pvc library --wait=false

[ "$fails" = 0 ] || die "$fails of 10 not as wanted"
echo "check-dispatcher-deletes: all 10 as wanted"
