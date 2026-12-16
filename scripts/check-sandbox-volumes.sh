#!/usr/bin/env bash
# The sandbox's volume types (ADR 0112), tried on a cluster
# where the installation is deployed: a pod, a Deployment, a Job and a
# CronJob that mount a type the node's own drivers mount (nfs, iscsi,
# flexVolume) are refused by the sandbox's policies, each by name, and
# hostPath by those or by the namespace's pod security; those that mount
# restricted's types are allowed. A claim that names a volume, has a
# selector or asks for no class is refused, and so is a workload whose
# ephemeral volume or claim template would be. All of that is
# made as server dry runs. Then one real claim and a pod that uses it, to
# see the control plane still binds a claim to the volume its class
# provisions; both are removed at the end, failed or not.
#
#   scripts/check-sandbox-volumes.sh CONTEXT [NAMESPACE]
#
# CONTEXT is one that may create workloads in the sandbox (an agent's
# context `sandbox`, or the owner's); NAMESPACE is the sandbox, the
# context's own unless said. Where the context may read cluster-scoped
# objects, the cluster's type check of each policy must have no warning.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_none

die() { echo "check-sandbox-volumes: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: scripts/check-sandbox-volumes.sh CONTEXT [NAMESPACE]"
ns="${2:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
[ -n "$ns" ] || die "the context $context names no namespace; name the sandbox"
k=(kubectl --context "$context" --namespace "$ns")
id="$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')"
parts="pods templates statefulsets cronjobs claims"

cleanup() {
    "${k[@]}" delete pod "vol-binds-$id" --ignore-not-found --wait=false >/dev/null 2>&1 || true
    "${k[@]}" delete pvc "vol-binds-$id" --ignore-not-found --wait=false >/dev/null 2>&1 || true
}
trap cleanup EXIT

# The cluster's type check, where this context may read the policies. A
# policy just deployed has no observed generation until it is checked.
for part in $parts; do
    p="sandbox-volumes-$part-$ns"
    for i in $(seq 30); do
        if ! gen="$(kubectl --context "$context" get validatingadmissionpolicy "$p" -o 'jsonpath={.status.observedGeneration}' 2>&1)"; then
            case "$gen" in
                *[Ff]orbidden*) gen=forbidden; break ;;
                *) die "the policy $p is not there: $gen" ;;
            esac
        fi
        [ -n "$gen" ] && break
        [ "$i" = 30 ] && die "the policy $p was not type-checked in 30 seconds"
        sleep 1
    done
    if [ "$gen" = forbidden ]; then echo "skip  $p: this context may not read it, so its type check is not read"; continue; fi
    warnings="$(kubectl --context "$context" get validatingadmissionpolicy "$p" -o 'jsonpath={.status.typeChecking.expressionWarnings}')"
    [ -z "$warnings" ] || die "the policy $p has type warnings: $warnings"
    echo "ok    $p type-checked with no warning"
done

# Objects with one volume each, as a flow mapping (VOLUME is "TYPE: {...}").
spec() { echo "{restartPolicy: Never, containers: [{name: c, image: busybox, command: [\"true\"]}], volumes: [{name: v, $1}]}"; }
pod() { printf 'apiVersion: v1\nkind: Pod\nmetadata: {name: vol-%s-%s}\nspec: %s\n' "$2" "$id" "$(spec "$1")"; }
deployment() {
    printf 'apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: vol-%s-%s}\nspec: {selector: {matchLabels: {a: b}}, template: {metadata: {labels: {a: b}}, spec: %s}}\n' \
        "$2" "$id" "$(spec "$1" | sed 's/restartPolicy: Never/restartPolicy: Always/')"
}
statefulset() {  # VOLUME NAME [CLAIM-TEMPLATE-SPEC-EXTRA]
    local claims=""
    [ -z "${3:-}" ] || claims=", volumeClaimTemplates: [{metadata: {name: data}, spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Mi}}, $3}}]"
    printf 'apiVersion: apps/v1\nkind: StatefulSet\nmetadata: {name: vol-%s-%s}\nspec: {serviceName: s, replicas: 0, selector: {matchLabels: {a: b}}, template: {metadata: {labels: {a: b}}, spec: %s}%s}\n' \
        "$2" "$id" "$(spec "$1" | sed 's/restartPolicy: Never/restartPolicy: Always/')" "$claims"
}
job() { printf 'apiVersion: batch/v1\nkind: Job\nmetadata: {name: vol-%s-%s}\nspec: {suspend: true, template: {spec: %s}}\n' "$2" "$id" "$(spec "$1")"; }
cronjob() {
    printf 'apiVersion: batch/v1\nkind: CronJob\nmetadata: {name: vol-%s-%s}\nspec: {schedule: "0 0 1 1 *", suspend: true, jobTemplate: {spec: {template: {spec: %s}}}}\n' \
        "$2" "$id" "$(spec "$1")"
}
claim() {  # NAME [SPEC-EXTRA]
    printf 'apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: %s}\nspec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Mi}}%s}\n' \
        "$1" "${2:+, $2}"
}

nfs='nfs: {server: 192.0.2.1, path: /export}'
iscsi='iscsi: {targetPortal: "192.0.2.1:3260", iqn: "iqn.2001-04.com.example:x", lun: 0}'
flex='flexVolume: {driver: "example.com/driver"}'
host='hostPath: {path: /}'
template='volumeClaimTemplate: {spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Mi}}'

# A refusal counts only when one of these policies says it; pod security's
# counts for hostPath alone, which baseline already refuses. Not being let
# into the namespace at all is no outcome: it ends the check.
policy="ValidatingAdmissionPolicy 'sandbox-volumes-[a-z]*-$ns'"
outcome() {  # MANIFEST: allowed, refused (by a policy), podsecurity or error
    local out
    if out="$("${k[@]}" create --dry-run=server -f - <<<"$1" 2>&1)"; then echo allowed
    elif grep -q "$policy" <<<"$out"; then echo "refused: $out"
    elif grep -q 'violates PodSecurity' <<<"$out"; then echo "podsecurity: $out"
    elif grep -qE 'is forbidden: User|namespaces? "[^"]*" not found|NotFound' <<<"$out"; then
        die "$context may not create there, or there is no namespace $ns: $out"
    else echo "error: $out"; fi
}

# A deploy puts the policies in force a moment after it ends.
for i in $(seq 60); do
    got="$(outcome "$(pod "$nfs" probe)")" || exit 1
    case "$got" in refused*) break ;; esac
    [ "$i" = 60 ] && die "after 60 seconds a pod with an nfs volume is not refused in $ns: is the chart with agent.sandbox.volumePolicy deployed?"
    sleep 1
done

fails=0 total=0
try() {  # WANT(allowed|refused|refused-or-podsecurity) WHAT MANIFEST
    local want="$1" what="$2" got
    total=$((total + 1))
    got="$(outcome "$3")" || exit 1
    case "$want/${got%%:*}" in
        allowed/allowed | refused/refused | refused-or-podsecurity/refused | refused-or-podsecurity/podsecurity)
            echo "ok    $what: ${got%%:*}" ;;
        */error) echo "FAIL  $what: an error, not a policy's answer (the namespace's quota full, for one), want $want"; fails=$((fails + 1)) ;;
        *) echo "FAIL  $what: ${got%%:*}, want $want"; fails=$((fails + 1)) ;;
    esac
    [ "$got" = allowed ] || printf '      %s\n' "$(printf %s "${got#*: }" | tr '\n' ' ' | cut -c1-300)"
    return 0
}

for kind in pod deployment statefulset job cronjob; do
    try refused "a $kind with an nfs volume" "$($kind "$nfs" nfs)"
    try refused "a $kind with an iscsi volume" "$($kind "$iscsi" iscsi)"
    try refused "a $kind with a flexVolume" "$($kind "$flex" flex)"
    try refused-or-podsecurity "a $kind with a hostPath volume" "$($kind "$host" host)"
    try refused "a $kind whose ephemeral volume's claim names a volume" "$($kind "ephemeral: {$template, volumeName: some-volume}}}" named)"
    try refused "a $kind whose ephemeral volume's claim has a selector" "$($kind "ephemeral: {$template, selector: {matchLabels: {a: b}}}}}" selector)"
    try refused "a $kind whose ephemeral volume's claim asks for no class" "$($kind "ephemeral: {$template, storageClassName: \"\"}}}" noclass)"
    try allowed "a $kind with an emptyDir" "$($kind 'emptyDir: {}' empty)"
done
try allowed "a pod with a configMap" "$(pod 'configMap: {name: anything, optional: true}' cm)"
try allowed "a pod with a projected token" "$(pod 'projected: {sources: [{serviceAccountToken: {path: t}}]}' projected)"
try allowed "a pod with a downwardAPI volume" "$(pod 'downwardAPI: {items: [{path: "n", fieldRef: {fieldPath: metadata.name}}]}' downward)"
try allowed "a pod with a claim" "$(pod 'persistentVolumeClaim: {claimName: anything}' claim)"
try allowed "a pod with an ephemeral claim" "$(pod "ephemeral: {$template}}}" ephemeral)"
try refused "a pod with an emptyDir and an nfs volume" \
    "$(pod "$nfs" mixed | sed 's/volumes: \[/volumes: [{name: e, emptyDir: {}}, /')"
try allowed "a StatefulSet with a claim template" "$(statefulset 'emptyDir: {}' vct 'volumeMode: Filesystem')"
try refused "a StatefulSet whose claim template names a volume" "$(statefulset 'emptyDir: {}' vctnamed 'volumeName: some-volume')"
try refused "a StatefulSet whose claim template has a selector" "$(statefulset 'emptyDir: {}' vctselector 'selector: {matchLabels: {a: b}}')"
try refused "a StatefulSet whose claim template asks for no class" "$(statefulset 'emptyDir: {}' vctnoclass 'storageClassName: ""')"
try allowed "a claim a class provisions" "$(claim "vol-claim-$id")"
try refused "a claim that names a volume" "$(claim "vol-named-$id" 'volumeName: some-volume')"
try refused "a claim with a selector" "$(claim "vol-selector-$id" 'selector: {matchLabels: {a: b}}')"
try refused "a claim that asks for no class" "$(claim "vol-noclass-$id" 'storageClassName: ""')"

# A real claim, and a pod that uses it so that a class that waits for its
# first consumer provisions it: the control plane binds it, which the
# claims policy lets it alone do. The pod need never start.
"${k[@]}" create -f - >/dev/null <<<"$(claim "vol-binds-$id")" || die "the claim vol-binds-$id was not made"
"${k[@]}" create -f - >/dev/null <<<"$(pod "persistentVolumeClaim: {claimName: vol-binds-$id}" binds)" ||
    die "the pod vol-binds-$id was not made"
total=$((total + 1))
for i in $(seq 120); do
    [ "$("${k[@]}" get pvc "vol-binds-$id" -o 'jsonpath={.status.phase}')" = Bound ] && { echo "ok    the control plane binds a claim: Bound"; break; }
    if [ "$i" = 120 ]; then
        echo "FAIL  the control plane binds a claim: not bound in 120 seconds; its events:"
        "${k[@]}" get events --field-selector "involvedObject.name=vol-binds-$id" -o 'custom-columns=REASON:.reason,MESSAGE:.message' | sed 's/^/      /'
        fails=$((fails + 1))
    fi
    sleep 1
done

[ "$fails" = 0 ] || die "$fails of $total not as wanted"
echo "check-sandbox-volumes: all $total as wanted"
