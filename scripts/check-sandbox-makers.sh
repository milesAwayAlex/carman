#!/usr/bin/env bash
# The maker of what is made in the sandbox (ADR 0130), tried
# on a cluster where the installation is deployed: a config map, a pod and
# a Deployment made with labels and annotations that name another maker
# carry, as the API server answers a server dry run, the caller's own: its
# pod's UID and name, its account and its username, as `kubectl auth
# whoami` gives them; a label made-by/place the caller wrote is kept only
# where the caller is the owner's (an agent's comes back empty). A config
# map made as an agent makes one, with no
# label of its own, is admitted and carries its maker: a fault of the
# mutating policy, whose failure policy is Fail, refuses it (the cluster
# keeps no type check of a mutating policy to read). An update of an
# object made before the policies, left as it is (a server dry run), is
# admitted and carries an empty maker, also where the update names
# another. Then a real config map, made and changed by a label and an
# annotation that name another maker, keeps its own; it is removed at the
# end, failed or not.
#
#   scripts/check-sandbox-makers.sh CONTEXT [NAMESPACE]
#
# CONTEXT is an agent's context `sandbox` (an account of the installation's
# namespace in a pod; the owner's context checks the user and an empty pod);
# NAMESPACE is the sandbox, the context's own unless said. Where the
# context may read cluster-scoped objects, the cluster's type check of the
# validating policy must have no warning. The validating policy's refusal
# is not reached from a client: the mutation is always before it. Where no
# object made before the policies is left in the namespace, the update of
# one is not tried, and said so.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_none

die() { echo "check-sandbox-makers: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: scripts/check-sandbox-makers.sh CONTEXT [NAMESPACE]"
ns="${2:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
[ -n "$ns" ] || die "the context $context names no namespace; name the sandbox"
command -v python3 >/dev/null || die "python3 reads the API's answers"
k=(kubectl --context "$context" --namespace "$ns")
id="$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')"

errf="$(mktemp)"
cleanup() {
    "${k[@]}" delete configmap "makers-$id" --ignore-not-found --wait=false >/dev/null 2>&1 || true
    rm -f "$errf"
}
trap cleanup EXIT

# Who the cluster says the caller is.
who="$(kubectl --context "$context" auth whoami -o json)" || die "kubectl auth whoami failed on $context"
read -r user uid pod account < <(python3 -c '
import json, sys
u = json.load(sys.stdin)["status"]["userInfo"]
extra = u.get("extra") or {}
first = lambda k: (extra.get(k) or [""])[0]
name = u["username"]
parts = name.split(":")
account = parts[3] if len(parts) == 4 and parts[:2] == ["system", "serviceaccount"] else ""
print(name or "-", first("authentication.kubernetes.io/pod-uid") or "-", first("authentication.kubernetes.io/pod-name") or "-", account or "-")
' <<<"$who")
for v in user uid pod account; do [ "${!v}" = - ] && printf -v "$v" ''; done
echo "the caller: $user, pod ${pod:-none} (${uid:-no UID})"

policy=sandbox-makers-$ns
if gen="$(kubectl --context "$context" get validatingadmissionpolicy "$policy" -o 'jsonpath={.status.observedGeneration}' 2>&1)"; then
    for i in $(seq 30); do
        [ -n "$gen" ] && break
        [ "$i" = 30 ] && die "the policy $policy was not type-checked in 30 seconds"
        sleep 1
        gen="$(kubectl --context "$context" get validatingadmissionpolicy "$policy" -o 'jsonpath={.status.observedGeneration}')"
    done
    warnings="$(kubectl --context "$context" get validatingadmissionpolicy "$policy" -o 'jsonpath={.status.typeChecking.expressionWarnings}')"
    [ -z "$warnings" ] || die "the policy $policy has type warnings: $warnings"
    echo "ok    $policy type-checked with no warning"
else
    case "$gen" in
        *[Ff]orbidden*) echo "skip  $policy: this context may not read it, so its type check is not read" ;;
        *) die "the policy $policy is not there: $gen" ;;
    esac
fi

forged='labels: {"made-by/pod-uid": "forged", "made-by/account": "forged", keep: "yes"}, annotations: {"made-by/user": "forged", "made-by/pod": "forged"}'
configmap() { printf 'apiVersion: v1\nkind: ConfigMap\nmetadata: {name: makers-%s, %s}\ndata: {a: b}\n' "$id" "$forged"; }
pod() { printf 'apiVersion: v1\nkind: Pod\nmetadata: {name: makers-%s, %s}\nspec: {restartPolicy: Never, containers: [{name: c, image: busybox, command: ["true"]}]}\n' "$id" "$forged"; }
deployment() {
    printf 'apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: makers-%s, %s}\nspec: {replicas: 0, selector: {matchLabels: {a: b}}, template: {metadata: {labels: {a: b}}, spec: {containers: [{name: c, image: busybox}]}}}\n' "$id" "$forged"
}

# The maker an object as answered carries: UID ACCOUNT USER POD KEEP.
maker() {
    python3 -c '
import json, sys
m = json.load(sys.stdin)["metadata"]
l, a = m.get("labels") or {}, m.get("annotations") or {}
print("|".join([l.get("made-by/pod-uid", "<none>"), l.get("made-by/account", "<none>"), a.get("made-by/user", "<none>"), a.get("made-by/pod", "<none>"), l.get("keep", "<none>")]))
'
}
want="$uid|$account|$user|$pod|yes"

# A deploy puts the policies in force a moment after it ends.
for i in $(seq 60); do
    # (A warning of pod security goes to stderr, not into the JSON.)
    out="$("${k[@]}" create --dry-run=server -o json -f - <<<"$(configmap)" 2>"$errf")" ||
        die "$context may not create a config map in $ns, or the policy refuses it: $(cat "$errf")"
    [ "$(maker <<<"$out")" = "$want" ] && break
    [ "$i" = 60 ] && die "after 60 seconds a config map made in $ns carries $(maker <<<"$out"), not $want: is the chart with agent.sandbox.makers deployed?"
    sleep 1
done

fails=0 total=0
check() {  # WHAT GOT WANT
    total=$((total + 1))
    if [ "$2" = "$3" ]; then echo "ok    $1"; else echo "FAIL  $1: $2, want $3"; fails=$((fails + 1)); fi
}
for kind in configmap pod deployment; do
    out="$("${k[@]}" create --dry-run=server -o json -f - <<<"$($kind)" 2>"$errf")" || { check "a $kind is admitted" "$(tr '\n' ' ' <"$errf")" admitted; continue; }
    check "a $kind made naming another maker carries its own (pod UID|account|user|pod|its own label)" "$(maker <<<"$out")" "$want"
done

# As an agent makes one: no label of its own.
if out="$("${k[@]}" create configmap "makers-$id-plain" --from-literal=a=b --dry-run=server -o json 2>"$errf")"; then
    check "a config map made with no label of its own is admitted and carries its maker" "$(maker <<<"$out")" "$uid|$account|$user|$pod|<none>"
else
    check "a config map made with no label of its own is admitted" "$(tr '\n' ' ' <"$errf")" admitted
fi

# The label made-by/place is the owner's own credentials' alone
# (dispatcher.host.users, ADR 0130 section 5): an agent's comes back
# empty. From a credential that is no pod's (the owner's), what comes back
# is said, not checked: the list is the chart's.
placed="$(printf 'apiVersion: v1\nkind: ConfigMap\nmetadata: {name: makers-%s-place, labels: {made-by/place: forged}}\ndata: {a: b}\n' "$id")"
if out="$("${k[@]}" create --dry-run=server -o json -f - <<<"$placed" 2>"$errf")"; then
    got="$(python3 -c 'import json, sys; print((json.load(sys.stdin)["metadata"].get("labels") or {}).get("made-by/place", "<none>"))' <<<"$out")"
    if [ -n "$uid" ]; then
        check "a config map an agent labels made-by/place carries it empty" "$got" ""
    else
        echo "note  a config map $user labels made-by/place=forged carries made-by/place=$got (forged where $user is in dispatcher.host.users, else empty)"
    fi
else
    check "a config map labelled made-by/place is admitted" "$(tr '\n' ' ' <"$errf")" admitted
fi

# An object made before the policies (no made-by/pod-uid at all), updated
# by a server dry run, so left untouched.
legacy="$("${k[@]}" get configmaps,services,persistentvolumeclaims,deployments,statefulsets,jobs,cronjobs -o json 2>"$errf" | python3 -c '
import json, sys
for o in json.load(sys.stdin)["items"]:
    m = o["metadata"]
    if "made-by/pod-uid" not in (m.get("labels") or {}):
        print(o["kind"].lower() + "/" + m["name"])
        break
')" || die "could not list $ns to find an object made before the policies: $(cat "$errf")"
if [ -z "$legacy" ]; then
    echo "skip  no object made before the policies is left in $ns, so the update of one is not tried"
else
    # kubectl patch, not kubectl label: in a server dry run, kubectl label
    # -o json prints the object as the client changed it, not as the API
    # server answered, so the maker written would not be seen.
    for update in "{\"labels\": {\"makers-check\": \"$id\"}}|<none>|admitted on an update and carries an empty maker" \
        "{$(sed 's/labels: /"labels": /; s/annotations: /"annotations": /; s/keep:/"keep":/' <<<"$forged")}|yes|updated to name another maker, carries an empty one"; do
        IFS='|' read -r meta keep what <<<"$update"
        if out="$("${k[@]}" patch "$legacy" --type merge -p "{\"metadata\": $meta}" --dry-run=server -o json 2>"$errf")"; then
            check "$legacy, made before the policies, is $what" "$(maker <<<"$out")" "||||$keep"
        else
            check "$legacy, made before the policies, is admitted on an update" "$(tr '\n' ' ' <"$errf")" admitted
        fi
    done
fi

# A real one, changed to name another.
"${k[@]}" create -f - <<<"$(printf 'apiVersion: v1\nkind: ConfigMap\nmetadata: {name: makers-%s}\ndata: {a: b}\n' "$id")" >/dev/null
"${k[@]}" label configmap "makers-$id" --overwrite made-by/pod-uid=forged made-by/account=forged keep=yes >/dev/null
"${k[@]}" annotate configmap "makers-$id" --overwrite made-by/user=forged made-by/pod=forged >/dev/null
check "a config map changed to name another maker keeps its own" "$("${k[@]}" get configmap "makers-$id" -o json | maker)" "$want"

echo "$((total - fails)) of $total as they should be"
[ "$fails" = 0 ]
