#!/usr/bin/env bash
# Whether Codex's own sandbox starts in a pod, and what the pod has to give
# for it (R9; ADR 0149, slice A7 of ADR 0148). An experiment
# with a written answer, which this holds the cluster to: an agent's pod of a
# trial is taken as the platform makes it and made again with each security
# setting tried (a user namespace of the pod's own, /proc unmasked, no
# seccomp profile), and in each `codex sandbox` runs one command. No model is
# asked and the trial holds no sign-in. Where the pod has no profile, the
# runtime's default profile is laid by hand with a few calls more
# (deploy/codex-trial/codex-seccomp), to say which calls the sandbox needs.
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-codex-sandbox.sh CONTEXT   stands the trial up, tries, and leaves it up
#   scripts/check-codex-sandbox.sh --no-cluster                     the pods it would make and the filter's rules,
#                                                                   against made-up inputs (scripts/test.sh)
#   scripts/trial.sh CONTEXT down                                   afterwards
#
# CODEX_SANDBOX_RUNTIME_CLASS=NAME adds a case: the pod as the platform makes
# it, under that runtime class (one that gives a pod a kernel of its own).
# What the sandbox does there is said, and is no failure either way.
#
# It fails where the record's answer no longer holds: the sandbox starts in a
# pod as the platform makes it (decision 9 of ADR 0148 would then give auto
# mode), or does not start or hold where the record says it does. What a
# cluster does not let a trial try (a pod it refuses, a profile it gives
# unasked) is said and is no failure.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_only codex

cd "$(dirname "$0")/.."
die() { echo "check-codex-sandbox: $*" >&2; exit 1; }
step() { echo "ok: $*"; }

# The cases: each is the agent's pod with these settings changed and no other.
pods() {  # PREFIX, the agent's CronJob as JSON on standard input: the pods, as a List
    python3 -I -c '
import copy, json, sys
pre, runtime, job = sys.argv[1], sys.argv[2], json.load(sys.stdin)
template = job["spec"]["jobTemplate"]["spec"]["template"]
cases = [
    ("as-made", {}),
    ("user-namespace", {"users": True}),
    ("user-namespace-proc", {"users": True, "proc": True}),
    ("no-profile", {"profile": False}),
    ("user-namespace-no-profile", {"users": True, "profile": False}),
    ("user-namespace-proc-no-profile", {"users": True, "proc": True, "profile": False}),
]
if runtime:
    cases.append(("runtime-class", {"runtime": runtime}))
items = []
for name, change in cases:
    spec = copy.deepcopy(template["spec"])
    spec["restartPolicy"] = "Never"
    if change.get("users"):
        spec["hostUsers"] = False
    if change.get("runtime"):
        spec["runtimeClassName"] = change["runtime"]
    for c in spec["containers"]:
        c["command"] = ["codex-trial", "sandbox", "sandbox-least"]
        c.pop("args", None)
        if change.get("proc"):
            c.setdefault("securityContext", {})["procMount"] = "Unmasked"
        if change.get("profile") is False:
            c.get("securityContext", {}).pop("seccompProfile", None)
    if change.get("profile") is False:
        spec.get("securityContext", {}).pop("seccompProfile", None)
    labels = dict(template["metadata"].get("labels") or {}, **{"codex-sandbox": name})
    items.append({"apiVersion": "v1", "kind": "Pod",
                  "metadata": {"name": pre + "sandbox-" + name, "labels": labels,
                               "annotations": template["metadata"].get("annotations") or {}},
                  "spec": spec})
print(json.dumps({"apiVersion": "v1", "kind": "List", "items": items}))
' "$1" "${CODEX_SANDBOX_RUNTIME_CLASS:-}"
}

if [ "${1:-}" = --no-cluster ]; then
    dir="$(mktemp -d)"
    trap 'rm -rf "$dir"' EXIT
    # A made-up agent's pod, with what the chart sets on one.
    cat > "$dir/job.json" <<'JSON'
{"spec": {"jobTemplate": {"spec": {"template": {
  "metadata": {"labels": {"trial": "t", "carman/role": "agent"}},
  "spec": {"restartPolicy": "OnFailure", "serviceAccountName": "t-agent",
    "securityContext": {"runAsNonRoot": true, "runAsUser": 10001, "seccompProfile": {"type": "RuntimeDefault"}},
    "containers": [{"name": "agent", "image": "made-up", "command": ["run-routine"], "args": ["x"],
      "securityContext": {"allowPrivilegeEscalation": false, "capabilities": {"drop": ["ALL"]}}}]}}}}}}
JSON
    CODEX_SANDBOX_RUNTIME_CLASS="" pods t- < "$dir/job.json" > "$dir/pods.json"
    [ "$(CODEX_SANDBOX_RUNTIME_CLASS=made-up pods t- < "$dir/job.json" | python3 -I -c 'import json,sys; p = json.load(sys.stdin)["items"][-1]; print(p["metadata"]["name"], p["spec"]["runtimeClassName"], p["spec"]["securityContext"]["seccompProfile"]["type"], p["spec"].get("hostUsers"))')" = "t-sandbox-runtime-class made-up RuntimeDefault None" ] ||
        die "the case of a runtime class is not the agent's pod as made, under that class"
    python3 -I -c '
import json, sys
pods = {p["metadata"]["name"]: p for p in json.load(open(sys.argv[1]))["items"]}
made = json.load(open(sys.argv[2]))["spec"]["jobTemplate"]["spec"]["template"]
want = {  # the settings a case changes: a user namespace, /proc, the profile
    "t-sandbox-as-made": (None, None, "RuntimeDefault"),
    "t-sandbox-user-namespace": (False, None, "RuntimeDefault"),
    "t-sandbox-user-namespace-proc": (False, "Unmasked", "RuntimeDefault"),
    "t-sandbox-no-profile": (None, None, None),
    "t-sandbox-user-namespace-no-profile": (False, None, None),
    "t-sandbox-user-namespace-proc-no-profile": (False, "Unmasked", None),
}
if set(pods) != set(want):
    sys.exit("the cases are %s" % sorted(pods))
for name, (users, proc, profile) in want.items():
    spec = pods[name]["spec"]
    c = spec["containers"][0]
    got = (spec.get("hostUsers"), c["securityContext"].get("procMount"), (spec["securityContext"].get("seccompProfile") or {}).get("type"))
    if got != (users, proc, profile):
        sys.exit("%s: its settings are %s, not %s" % (name, got, (users, proc, profile)))
    # And no other: no capability, no privilege, the same user, in every case.
    if c["securityContext"]["capabilities"] != {"drop": ["ALL"]} or c["securityContext"]["allowPrivilegeEscalation"] is not False:
        sys.exit("%s: a capability or a privilege was changed" % name)
    if "privileged" in c["securityContext"] or spec["securityContext"].get("runAsUser") != 10001 or spec["securityContext"].get("runAsNonRoot") is not True:
        sys.exit("%s: the user was changed" % name)
    if spec["serviceAccountName"] != "t-agent" or c["image"] != "made-up" or pods[name]["metadata"]["labels"]["trial"] != "t":
        sys.exit("%s: is not the trial%ss agent pod" % (name, chr(39)))
    if c["command"] != ["codex-trial", "sandbox", "sandbox-least"] or "args" in c or spec["restartPolicy"] != "Never":
        sys.exit("%s: does not run the sandbox once" % name)
if made["spec"]["containers"][0]["command"] != ["run-routine"]:
    sys.exit("the template itself was changed")
' "$dir/pods.json" "$dir/job.json" || die "the pods the check makes are not the agent's pod with one case's settings changed"
    step "R9: each case's pod is the agent's pod with that case's settings changed (a user namespace, /proc, the profile) and no capability, privilege or user"
    # The filter's rules, from made-up numbers: what the default profile
    # refuses is refused, and only what is named more is allowed.
    printf '#define __NR_%s\n' "read 1" "clone 2" "clone3 3" "unshare 4" "mount 5" "umount2 6" "pivot_root 7" "bpf 8" > "$dir/numbers"
    seccomp=(python3 -I deploy/codex-trial/codex-seccomp --rules --names deploy/codex-trial/seccomp-default --numbers "$dir/numbers")
    [ "$("${seccomp[@]}" none | tr '\n' ';')" = "clone allow-without-namespaces;clone3 no-such-call;read allow;* refuse;" ] ||
        die "the default profile's rules, laid by hand, are not: read allowed, clone without namespaces, clone3 unknown, the rest refused: $("${seccomp[@]}" none | tr '\n' ';')"
    [ "$("${seccomp[@]}" unshare,clone-ns,mount,umount2,pivot_root | tr '\n' ';')" = "clone allow;clone3 no-such-call;mount allow;pivot_root allow;read allow;umount2 allow;unshare allow;* refuse;" ] ||
        die "the five calls more are not what the filter then allows: $("${seccomp[@]}" unshare,clone-ns,mount,umount2,pivot_root | tr '\n' ';')"
    ! "${seccomp[@]}" no_such_call >/dev/null 2>&1 || die "a call that is not one was taken"
    for refused in unshare mount umount2 pivot_root bpf clone clone3 setns chroot; do
        ! grep -qx "$refused" deploy/codex-trial/seccomp-default || die "deploy/codex-trial/seccomp-default allows $refused, which the default profile refuses to a container with no capability"
    done
    step "R9: the default profile laid by hand refuses unshare, mount, umount2, pivot_root and a clone that makes a namespace, and allows each only when named"
    exit 0
fi

context="${1:-}"
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-codex-sandbox.sh CONTEXT"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an agent image for Codex to be laid over"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")

# The trial names a secret that is not there: it is given no sign-in, and
# takes none that another trial holds.
TRIAL_HARNESS=codex TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_VALUES=deploy/codex-trial/sandbox-values.yaml scripts/trial.sh "$context" up | tail -1

"${kube[@]}" delete pods -l "trial=$name,codex-sandbox" --ignore-not-found --wait=true --timeout=120s >/dev/null
made="$("${kube[@]}" get "cronjob/${pre}agent-codex" -o json | pods "$pre")"
cases="$(python3 -I -c 'import json,sys; print(" ".join(p["metadata"]["labels"]["codex-sandbox"] for p in json.load(sys.stdin)["items"]))' <<<"$made")"
# One pod at a time, so that the namespace's quota is asked for one: a pod
# the cluster refuses is said, and the rest are tried.
declare -A refused=() out=()
for case in $cases; do
    one="$(python3 -I -c 'import json,sys; print(json.dumps(next(p for p in json.load(sys.stdin)["items"] if p["metadata"]["labels"]["codex-sandbox"] == sys.argv[1])))' "$case" <<<"$made")"
    if ! said="$("${kube[@]}" apply -f - <<<"$one" 2>&1 >/dev/null)"; then
        refused[$case]="$(tr '\n' ' ' <<<"$said" | sed 's/.*is forbidden: //' | cut -c1-240)"
        continue
    fi
    phase=""
    for _ in $(seq 100); do
        phase="$("${kube[@]}" get "pod/${pre}sandbox-$case" -o 'jsonpath={.status.phase}')"
        case "$phase" in Succeeded|Failed) break ;; esac
        sleep 3
    done
    case "$phase" in
        Succeeded|Failed)
            out[$case]="$("${kube[@]}" logs "pod/${pre}sandbox-$case" --tail=-1 | grep '^codex-trial: ' || true)"
            [ -n "${out[$case]}" ] || refused[$case]="the pod ended ($phase) and said nothing: $("${kube[@]}" logs "pod/${pre}sandbox-$case" --tail=3 2>&1 | tr '\n' ' ' | cut -c1-200)" ;;
        *) refused[$case]="the pod did not run ($phase): $("${kube[@]}" get events --field-selector "involvedObject.name=${pre}sandbox-$case" -o 'jsonpath={range .items[*]}{.reason}: {.message}{"\n"}{end}' | tail -1 | cut -c1-240)" ;;
    esac
    "${kube[@]}" delete "pod/${pre}sandbox-$case" --ignore-not-found --wait=true --timeout=120s >/dev/null
done
said() { grep -F -- "codex-trial: $2: " <<<"${out[$1]:-}" | sed "s/^codex-trial: $2: //" || true; }
has() { grep -qF -- "$2" <<<"$1" || die "expected \"$2\" in:
$1"; }

echo "    case                             the pod                                                   the sandbox"
for case in $cases; do
    if [ -n "${refused[$case]:-}" ]; then
        printf '    %-32s %s\n' "$case" "not tried here: ${refused[$case]}"
    else
        printf '    %-32s %-57s %s\n' "$case" "$(said "$case" sandbox | sed -n 's/^pod \(.*\) unshare-nothing=.*/\1/p')" \
            "$(said "$case" sandbox | sed -n 's/^exit=[0-9]* //p') $(said "$case" sandbox | sed -n 's/^holds .*\(proc=.*\)/\1/p')"
    fi
done

# As the platform makes it: the pod runs, and the sandbox does not start.
[ -z "${refused[as-made]:-}" ] || die "the agent's pod as the platform makes it did not run: ${refused[as-made]}"
has "$(said as-made sandbox)" "seccomp=filtered unshare-nothing=refused capabilities=none no-new-privileges=1"
grep -q "started=no" <<<"$(said as-made sandbox)" ||
    die "Codex's sandbox starts in a pod as the platform makes it; the record (ADR 0149) says it does not, and decision 9 of ADR 0148 refuses auto mode on that ground"
step "in an agent's pod as the platform makes it the sandbox does not start: $(said as-made sandbox | sed -n 's/^said //p' | cut -c1-110)"

# A user namespace of the pod's own, with /proc unmasked or not, changes nothing.
tried=""
for case in user-namespace user-namespace-proc; do
    if [ -n "${refused[$case]:-}" ]; then
        echo "    $case: not tried here: ${refused[$case]}"
        continue
    fi
    tried="$tried $case"
    has "$(said "$case" sandbox)" "user-namespace=its-own"
    has "$(said "$case" sandbox)" "seccomp=filtered unshare-nothing=refused"
    has "$(said "$case" sandbox)" "started=no"
done
if [ -z "$tried" ]; then
    echo "    a user namespace of the pod's own: this cluster let none be tried, so whether one would start the sandbox is not said here"
else
    step "a user namespace of the pod's own is not what it lacks: under the runtime's default profile, which refuses even an unshare that changes nothing, it does not start there either ($tried)"
fi

# With no profile it starts, whichever user namespace, and holds.
tried=""
for case in no-profile user-namespace-no-profile user-namespace-proc-no-profile; do
    if [ -n "${refused[$case]:-}" ]; then
        echo "    $case: not tried here: ${refused[$case]}"
        continue
    fi
    if ! grep -q "seccomp=none" <<<"$(said "$case" sandbox)"; then
        echo "    $case: not tried here: the cluster gives a pod that names no profile one all the same"
        continue
    fi
    tried="$tried $case"
    has "$(said "$case" sandbox)" "unshare-nothing=answered capabilities=none no-new-privileges=1"
    has "$(said "$case" sandbox)" "started=yes"
    holds="$(said "$case" sandbox | grep '^holds ')"
    has "$holds" "read-only-write=refused workspace-write-inside=done workspace-write-outside=refused socket=refused socket-in-the-pod=done"
    case "$case" in
        *-proc-*) has "$holds" "proc=its-own" ;;
        *) has "$holds" "proc=the-pods" ;;
    esac
done
if [ -n "${CODEX_SANDBOX_RUNTIME_CLASS:-}" ]; then
    echo "    under the runtime class $CODEX_SANDBOX_RUNTIME_CLASS, the pod otherwise as made: ${refused[runtime-class]:-$(said runtime-class sandbox | tr '\n' ' ' | cut -c1-400)}"
fi
if [ -z "$tried" ]; then
    echo "    with no profile: nothing could be tried on this cluster, so what the sandbox needs is not said here"
else
    step "with no seccomp profile it starts and holds, no capability given (a write outside the workspace and a socket refused; the pod's own processes are seen in /proc unless the pod's /proc is unmasked, which wants the user namespace): $tried"
    # The least: the default profile laid by hand, and what more it takes.
    case="${tried##* }"
    least="$(said "$case" sandbox-least)"
    if grep -q "^not-tried" <<<"$least"; then
        echo "    the least it needs: $least"
    else
        # The filter laid by hand refuses as the pod's own profile did, in the same words.
        has "$least" "default started=no said $(said as-made sandbox | sed -n 's/^said //p' | cut -c1-60)"
        has "$least" "default-and-sys-admin started=no"
        has "$least" "default-and-five started=yes"
        for one in unshare clone-ns mount umount2 pivot_root; do
            has "$least" "five-without-$one started=no"
        done
        step "the least it needs of the profile, by the default's rules laid by hand in $case: five calls more (unshare, a clone that makes a namespace, mount, umount2, pivot_root), each of them needed; what CAP_SYS_ADMIN would add is not enough ($(sed -n 's/^default-and-sys-admin started=no said //p' <<<"$least" | cut -c1-60))"
    fi
fi
echo "Codex's sandbox does not start in a pod as the platform makes it, in the trial $name; ADR 0149 says what follows. Take the trial down with: scripts/trial.sh $context down"
