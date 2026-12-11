#!/usr/bin/env bash
# Whether the node kills the one process that overran a container's memory,
# not the whole container (ADR new-oom-contain): the kubelet's
# singleProcessOOMKill. Tried on a cluster, in a namespace one may make
# pods and exec into (an agent's sandbox context will do).
#
#   scripts/check-oom.sh CONTEXT [NAMESPACE]
#   scripts/check-oom.sh --local
#
# A pod with a 256Mi limit whose shell starts a child that allocates past
# it (busybox's tail on /dev/zero keeps one endless line). It passes when
# the child is killed, the shell is alive, and the container's
# memory.events says oom_kill 1 and oom_group_kill 0. It fails, saying the
# node lacks singleProcessOOMKill, when the container was killed whole
# (memory.oom.group: the kernel's group kill), and fails otherwise with
# what it saw. The pod is removed at the end, failed or not.
#
# --local checks this script's own reading, with no cluster: against a
# stand-in for kubectl, a node that kills the one process passes, one that
# kills the container whole fails saying it lacks singleProcessOOMKill, one
# whose container ends otherwise (it could not start) fails saying that,
# and one where nothing is killed fails saying so (scripts/test.sh runs it).
#
# OOM_TRIAL_IMAGE names the image (a busybox; docker.io/library/busybox:1.36
# unless said); OOM_TRIAL_WAIT how long to wait for the kill (120 s).
set -euo pipefail

die() { echo "check-oom: $*" >&2; exit 1; }

if [ "${1:-}" = --local ]; then
    stand="$(mktemp -d)"
    trap 'rm -rf "$stand"' EXIT
    # The stand-in answers as the node of OOM_STAND_IN would: single (the
    # child killed, the shell alive), whole (the container OOMKilled), none
    # (nothing killed), error (the container could not start), pull (its image
# not pulled).
    cat >"$stand/kubectl" <<'STAND'
#!/usr/bin/env bash
case "$OOM_STAND_IN:$*" in
*"config view"*) echo trial ;;
*" apply "*) cat >/dev/null ;;
*" delete "*) ;;
*"{.spec.nodeName}"*) echo node-a ;;
whole:*"{.status.phase}"*|error:*"{.status.phase}"*) echo Failed ;;
pull:*"{.status.phase}"*) echo Pending ;;
pull:*"waiting.reason}"*) echo ImagePullBackOff ;;
*"waiting.reason}"*) ;;
error:*"terminated.reason}"*) echo StartError ;;
error:*"terminated.exitCode}"*) echo 128 ;;
*"{.status.phase}"*) echo Running ;;
whole:*"terminated.reason}"*) echo OOMKilled ;;
whole:*"terminated.exitCode}"*) echo 137 ;;
*"terminated."*) ;;
single:*" logs "*) printf 'child 7\nchild-ended 137\n' ;;
*" logs "*) printf 'child 7\n' ;;
*"memory.events"*) printf 'low 0\nhigh 0\nmax 9\noom 1\noom_kill 1\noom_group_kill 0\n' ;;
*"memory.oom.group"*) echo 0 ;;
*) echo "kubectl stand-in: $*" >&2; exit 1 ;;
esac
STAND
    chmod +x "$stand/kubectl"
    self="$(cd "$(dirname "$0")" && pwd)/check-oom.sh"
    try() { PATH="$stand:$PATH" OOM_STAND_IN="$1" OOM_TRIAL_WAIT=2 "$self" stand-in >"$stand/out" 2>&1; }
    try single || { cat "$stand/out" >&2; die "--local: a node that kills the one process did not pass"; }
    grep -q '^PASS: ' "$stand/out" || die "--local: the pass was not said"
    ! try whole || die "--local: a container killed whole passed"
    grep -q 'FAIL: the node lacks singleProcessOOMKill' "$stand/out" || { cat "$stand/out" >&2; die "--local: a container killed whole was not said to lack singleProcessOOMKill"; }
    ! try error || die "--local: a container that could not start passed"
    grep -q 'FAIL: the container ended StartError (exit 128), not killed for memory' "$stand/out" || { cat "$stand/out" >&2; die "--local: a container that could not start was not said as it is"; }
    ! try pull || die "--local: a container whose image was not pulled passed"
    grep -q 'FAIL: the container never ran within 2s (waiting: ImagePullBackOff)' "$stand/out" || { cat "$stand/out" >&2; die "--local: an image not pulled was not said as it is"; }
    ! try none || die "--local: nothing killed passed"
    grep -q 'FAIL: nothing ended within 2s' "$stand/out" || { cat "$stand/out" >&2; die "--local: nothing killed was not said"; }
    echo "check-oom --local: a node that kills the one process passes; one that kills the container whole, one whose container did not start or whose image was not pulled, or nothing, fails"
    exit 0
fi

context="${1:-}"
[ -n "$context" ] || die "say: scripts/check-oom.sh CONTEXT [NAMESPACE]"
k=(kubectl --context "$context")
ns="${2:-$("${k[@]}" config view --minify -o jsonpath='{.contexts[0].context.namespace}' 2>/dev/null || true)}"
[ -n "$ns" ] || die "the context $context names no namespace; name one"
k+=(--namespace "$ns")
image="${OOM_TRIAL_IMAGE:-docker.io/library/busybox:1.36}"
wait_for="${OOM_TRIAL_WAIT:-120}"
pod="oom-trial-$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')"

cleanup() {
    "${k[@]}" delete pod "$pod" --ignore-not-found --wait=false >/dev/null 2>&1 || true
    echo "removed: pod $pod"
}
trap cleanup EXIT

# The shell (the container's first process) starts the child, says its
# end, and stays. Non-root and with nothing added, so that a namespace
# held to the restricted pod security admits it.
"${k[@]}" apply -f - >/dev/null <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: $pod
  labels: {app: oom-trial}
spec:
  restartPolicy: Never
  terminationGracePeriodSeconds: 1
  automountServiceAccountToken: false
  securityContext:
    runAsNonRoot: true
    runAsUser: 65534
    seccompProfile: {type: RuntimeDefault}
  containers:
  - name: trial
    image: $image
    command:
    - sh
    - -c
    - |
      tail /dev/zero &
      child=\$!
      echo "child \$child"
      wait \$child
      echo "child-ended \$?"
      exec sleep 600
    resources:
      requests: {cpu: 10m, memory: 256Mi}
      limits: {memory: 256Mi}
    securityContext:
      allowPrivilegeEscalation: false
      capabilities: {drop: [ALL]}
EOF
echo "pod $pod in $ns ($image), limit 256Mi"

state=""
for _ in $(seq "$wait_for"); do
    phase="$("${k[@]}" get pod "$pod" -o jsonpath='{.status.phase}' 2>/dev/null || true)"
    reason="$("${k[@]}" get pod "$pod" -o jsonpath='{.status.containerStatuses[0].state.terminated.reason}' 2>/dev/null || true)"
    logs="$("${k[@]}" logs "$pod" 2>/dev/null || true)"
    if [ -n "$reason" ] || [ "$phase" = Failed ] || [ "$phase" = Succeeded ]; then
        state="whole"
        break
    fi
    if grep -q '^child-ended ' <<<"$logs"; then
        state="child"
        break
    fi
    sleep 1
done
node="$("${k[@]}" get pod "$pod" -o jsonpath='{.spec.nodeName}' 2>/dev/null || true)"
echo "node: ${node:-unknown}"
echo "the pod said:"
sed 's/^/  /' <<<"$logs"

case "$state" in
whole)
    code="$("${k[@]}" get pod "$pod" -o jsonpath='{.status.containerStatuses[0].state.terminated.exitCode}' 2>/dev/null || true)"
    echo "the container ended whole: ${reason:-no reason} (exit ${code:-unknown}), the shell with its child"
    # Only a kill for memory says the node's setting; any other end (an
    # image that cannot start, a policy) is said as it is.
    [ "$reason" = OOMKilled ] || die "FAIL: the container ended ${reason:-without a reason} (exit ${code:-unknown}), not killed for memory: the trial did not run; see the pod's words above"
    die "FAIL: the node lacks singleProcessOOMKill: a memory overrun kills the whole container (memory.oom.group), not the one process. Set singleProcessOOMKill: true in the kubelet's configuration (on k3s a drop-in in /var/lib/rancher/k3s/agent/etc/kubelet.conf.d/) and restart it; pods made after take it"
    ;;
child) ;;
*)
    phase="$("${k[@]}" get pod "$pod" -o jsonpath='{.status.phase}' 2>/dev/null || true)"
    # A container that never ran (an image not pulled, a pod not
    # scheduled) is said as it is, not as a child that was not killed.
    waiting="$("${k[@]}" get pod "$pod" -o jsonpath='{.status.containerStatuses[0].state.waiting.reason}' 2>/dev/null || true)"
    [ -z "$waiting" ] || die "FAIL: the container never ran within ${wait_for}s (waiting: $waiting): the trial did not run"
    [ "$phase" != Pending ] || die "FAIL: the pod was not started within ${wait_for}s (Pending: not scheduled, or its image not pulled yet): the trial did not run"
    die "FAIL: nothing ended within ${wait_for}s (pod $phase): the child was not killed; is the limit applied, and does the image have busybox's tail?"
    ;;
esac

ended="$(sed -n 's/^child-ended //p' <<<"$logs" | head -1)"
events="$("${k[@]}" exec "$pod" -- cat /sys/fs/cgroup/memory.events 2>/dev/null || true)"
group="$("${k[@]}" exec "$pod" -- cat /sys/fs/cgroup/memory.oom.group 2>/dev/null || true)"
echo "the shell is alive; its child ended with $ended"
echo "memory.events:"
sed 's/^/  /' <<<"$events"
echo "memory.oom.group: ${group:-unreadable}"
kills="$(awk '$1 == "oom_kill" { print $2 }' <<<"$events")"
groupkills="$(awk '$1 == "oom_group_kill" { print $2 }' <<<"$events")"
[ "$ended" = 137 ] || die "FAIL: the child ended with $ended, not 137 (killed by signal 9)"
[ "$kills" = 1 ] || die "FAIL: memory.events says oom_kill ${kills:-nothing}, not 1"
[ "${groupkills:-0}" = 0 ] || die "FAIL: memory.events says oom_group_kill $groupkills: the node lacks singleProcessOOMKill"
echo "PASS: the node kills the one process that overran (singleProcessOOMKill): the child was killed, the shell lives, oom_kill 1, oom_group_kill ${groupkills:-absent (a kernel before 5.17)}"
