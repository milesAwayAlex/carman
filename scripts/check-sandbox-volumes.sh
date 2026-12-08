#!/usr/bin/env bash
# The sandbox's volume types (ADR new-sandbox-volumes), tried on a cluster
# where the installation is deployed: a pod, a Deployment, a Job and a
# CronJob that mount a type the node's own drivers mount (nfs, iscsi,
# flexVolume) are refused by the sandbox's policies, each by name, and
# hostPath by those or by the namespace's pod security; those that mount
# restricted's types are allowed. Everything is made as a server dry run,
# so nothing runs and nothing is left.
#
#   scripts/check-sandbox-volumes.sh CONTEXT [NAMESPACE]
#
# CONTEXT is one that may create workloads in the sandbox (an agent's
# context `sandbox`, or the owner's); NAMESPACE is the sandbox, the
# context's own unless said. Where the context may read cluster-scoped
# objects, the cluster's type check of each policy must have no warning.
set -euo pipefail

die() { echo "check-sandbox-volumes: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: scripts/check-sandbox-volumes.sh CONTEXT [NAMESPACE]"
ns="${2:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
[ -n "$ns" ] || die "the context $context names no namespace; name the sandbox"
k=(kubectl --context "$context" --namespace "$ns")
id="$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')"

# The cluster's type check, where this context may read the policies.
for part in pods templates cronjobs; do
    p="sandbox-volumes-$part-$ns"
    if ! gen="$(kubectl --context "$context" get validatingadmissionpolicy "$p" -o 'jsonpath={.status.observedGeneration}' 2>&1)"; then
        case "$gen" in
            *Forbidden*|*forbidden*) echo "skip  $p: this context may not read it, so its type check is not read"; continue ;;
            *) die "the policy $p is not there: $gen" ;;
        esac
    fi
    [ -n "$gen" ] || die "the policy $p has not been type-checked"
    warnings="$(kubectl --context "$context" get validatingadmissionpolicy "$p" -o 'jsonpath={.status.typeChecking.expressionWarnings}')"
    [ -z "$warnings" ] || die "the policy $p has type warnings: $warnings"
    echo "ok    $p type-checked with no warning"
done

# Objects with one volume each, as a flow mapping (VOLUME is "TYPE: {...}").
spec() { echo "{restartPolicy: Never, containers: [{name: c, image: busybox, command: [true]}], volumes: [{name: v, $1}]}"; }
pod() { printf 'apiVersion: v1\nkind: Pod\nmetadata: {name: vol-%s-%s}\nspec: %s\n' "$2" "$id" "$(spec "$1")"; }
deployment() {
    printf 'apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: vol-%s-%s}\nspec: {selector: {matchLabels: {a: b}}, template: {metadata: {labels: {a: b}}, spec: %s}}\n' \
        "$2" "$id" "$(spec "$1" | sed 's/restartPolicy: Never/restartPolicy: Always/')"
}
job() { printf 'apiVersion: batch/v1\nkind: Job\nmetadata: {name: vol-%s-%s}\nspec: {suspend: true, template: {spec: %s}}\n' "$2" "$id" "$(spec "$1")"; }
cronjob() {
    printf 'apiVersion: batch/v1\nkind: CronJob\nmetadata: {name: vol-%s-%s}\nspec: {schedule: "0 0 1 1 *", suspend: true, jobTemplate: {spec: {template: {spec: %s}}}}\n' \
        "$2" "$id" "$(spec "$1")"
}

nfs='nfs: {server: 192.0.2.1, path: /export}'
iscsi='iscsi: {targetPortal: "192.0.2.1:3260", iqn: "iqn.2001-04.com.example:x", lun: 0}'
flex='flexVolume: {driver: "example.com/driver"}'
host='hostPath: {path: /}'

# A refusal counts only when one of these policies says it; pod security's
# counts for hostPath alone, which baseline already refuses.
policy="ValidatingAdmissionPolicy 'sandbox-volumes-[a-z]*-$ns'"
outcome() {  # MANIFEST: allowed, refused (by a policy), podsecurity or error
    local out
    if out="$("${k[@]}" create --dry-run=server -f - <<<"$1" 2>&1)"; then echo allowed
    elif grep -q "$policy" <<<"$out"; then echo "refused: $out"
    elif grep -q 'violates PodSecurity' <<<"$out"; then echo "podsecurity: $out"
    else echo "error: $out"; fi
}

# A deploy puts the policies in force a moment after it ends.
for i in $(seq 60); do
    case "$(outcome "$(pod "$nfs" probe)")" in refused*) break ;; esac
    [ "$i" = 60 ] && die "after 60 seconds a pod with an nfs volume is not refused in $ns: is the chart with agent.sandbox.volumePolicy deployed?"
    sleep 1
done

fails=0 total=0
try() {  # WANT(allowed|refused|refused-or-podsecurity) WHAT MANIFEST
    local want="$1" what="$2" got
    total=$((total + 1))
    got="$(outcome "$3")"
    case "$want/${got%%:*}" in
        allowed/allowed | refused/refused | refused-or-podsecurity/refused | refused-or-podsecurity/podsecurity)
            echo "ok    $what: ${got%%:*}" ;;
        *) echo "FAIL  $what: ${got%%:*}, want $want"; fails=$((fails + 1)) ;;
    esac
    [ "$got" = allowed ] || printf '      %s\n' "$(printf %s "${got#*: }" | tr '\n' ' ' | cut -c1-300)"
    return 0
}

for kind in pod deployment job cronjob; do
    try refused "a $kind with an nfs volume" "$($kind "$nfs" nfs)"
    try refused "a $kind with an iscsi volume" "$($kind "$iscsi" iscsi)"
    try refused "a $kind with a flexVolume" "$($kind "$flex" flex)"
    try refused-or-podsecurity "a $kind with a hostPath volume" "$($kind "$host" host)"
    try allowed "a $kind with an emptyDir" "$($kind 'emptyDir: {}' empty)"
done
try allowed "a pod with a configMap" "$(pod 'configMap: {name: anything, optional: true}' cm)"
try allowed "a pod with a projected token" "$(pod 'projected: {sources: [{serviceAccountToken: {path: t}}]}' projected)"
try allowed "a pod with a downwardAPI volume" "$(pod 'downwardAPI: {items: [{path: n, fieldRef: {fieldPath: metadata.name}}]}' downward)"
try allowed "a pod with a claim" "$(pod 'persistentVolumeClaim: {claimName: anything}' claim)"
try allowed "a pod with an ephemeral claim" \
    "$(pod 'ephemeral: {volumeClaimTemplate: {spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Mi}}}}}' ephemeral)"
try refused "a pod with an emptyDir and an nfs volume" \
    "$(pod "$nfs" mixed | sed 's/volumes: \[/volumes: [{name: e, emptyDir: {}}, /')"

[ "$fails" = 0 ] || die "$fails of $total not as wanted"
echo "check-sandbox-volumes: all $total as wanted"
