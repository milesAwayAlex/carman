#!/usr/bin/env bash
# The tool cache (ADR 0123), its job run against a stand-in for
# the code host's releases (scripts/release-stand-in.py) that serves a
# fake tool, faketool:
#
#   1. releases 1.0.0 and 1.1.0: the job takes 1.1.0, and an agent's
#      wrapper (agent-env, AGENT_TOOLS) runs it from the volume, which it
#      cannot write;
#   2. a release 1.2.0 whose binary does not match its SHA256SUMS: the
#      job fails, says it refused it, and current stays at 1.1.0;
#   3. a pin to 1.1.0 with the code host gone: current stays, and nothing
#      is asked of the host.
#
#   scripts/check-tool-cache.sh --local
#       on this machine: the job's three steps as the dispatcher binary
#       built from here, in directories of their own (scripts/test.sh runs
#       this; it needs python3 and go)
#   TOOL_CACHE_IMAGE=IMAGE scripts/check-tool-cache.sh CONTEXT [NAMESPACE]
#       in the sandbox: the stand-in in a pod, the chart's own tool-cache
#       CronJob and claim (renamed for this run, its schedule suspended)
#       against it, a Job made from it for each step, and a pod that
#       mounts the claim read-only as agents do. IMAGE is an agent image
#       built from this tree (scripts/deploy.sh CONTEXT agent-image) that
#       the sandbox can pull; CONTEXT one that may make pods, claims,
#       Jobs and CronJobs in the sandbox (the owner's, or an agent's
#       sandbox context); NAMESPACE the context's own unless said. The
#       job runs as the namespace's default account, as scripts/trial.sh
#       runs a trial's pods: the chart's tool-cache account is a mark for
#       the installation's Job policy (ADR 0123), which the sandbox does
#       not have, and a sandbox lets agents make no account.
#       Everything it made is removed at the end, failed or not. On a
#       cluster of more than one node the claim is ReadWriteOnce, so the
#       pods wait for the node the first one took.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_none

cd "$(dirname "$0")/.."
die() { echo "check-tool-cache: $*" >&2; exit 1; }
step() { echo "ok    $*"; }

# make_release ROOT VERSION ok|bad [PUBLISHED]: a release of faketool, its
# binary for amd64 and arm64 and their SHA256SUMS; bad lists a wrong sum.
releases_sh='make_release() {
    d="$1/faketool-v$2"
    mkdir -p "$d"
    printf "#!/bin/sh\necho faketool %s\n" "$2" > "$d/faketool-linux-amd64"
    cp "$d/faketool-linux-amd64" "$d/faketool-linux-arm64"
    if [ "$3" = ok ]; then sum="$(python3 -c "import hashlib,sys; print(hashlib.sha256(open(sys.argv[1],\"rb\").read()).hexdigest())" "$d/faketool-linux-amd64")"
    else sum="$(printf %064d 0)"; fi
    printf "%s  faketool-linux-amd64\n%s  faketool-linux-arm64\n" "$sum" "$sum" > "$d/SHA256SUMS"
    printf "%s\n" "${4:-2026-01-01T00:00:00Z}" > "$d/.published"
}'
eval "$releases_sh"
tools_json() {  # API [PIN]
    printf '{"api":"%s","keep":3,"tools":[{"name":"faketool","repository":"example/faketool","tag":"faketool-v{version}","assets":{"amd64":"faketool-linux-amd64","arm64":"faketool-linux-arm64"},"checksums":"SHA256SUMS","smoke":["--version"]%s}]}' \
        "$1" "${2:+,\"pin\":\"$2\"}"
}

if [ "${1:-}" = --local ]; then
    command -v python3 >/dev/null || die "no python3"
    work="$(mktemp -d)"
    server=""
    trap '[ -z "$server" ] || kill "$server" 2>/dev/null; rm -rf "$work"' EXIT
    CGO_ENABLED=0 go build -o "$work/dispatcher" ./cmd/dispatcher
    mkdir -p "$work/releases" "$work/cache"
    make_release "$work/releases" 1.0.0 ok
    sleep 0.01
    make_release "$work/releases" 1.1.0 ok
    port=""
    for try in 1 2 3 4 5; do
        p=$((20000 + RANDOM % 20000))
        python3 -I scripts/release-stand-in.py "$work/releases" "$p" 2>"$work/server.err" &
        server=$!
        for i in $(seq 50); do
            if python3 -c 'import socket,sys; socket.create_connection(("127.0.0.1", int(sys.argv[1])), 0.2)' "$p" 2>/dev/null; then port=$p; break; fi
            kill -0 "$server" 2>/dev/null || break
            sleep 0.1
        done
        [ -z "$port" ] || break
        kill "$server" 2>/dev/null || true
        server=""
    done
    [ -n "$port" ] || die "the stand-in did not start: $(cat "$work/server.err")"
    run() {  # [PIN]: one run, each step in directories of its own; prints the lines, ends as place ends
        local stage results
        stage="$(mktemp -d "$work/stage.XXXX")" results="$(mktemp -d "$work/results.XXXX")"
        export TOOL_CACHE
        TOOL_CACHE="$(tools_json "http://127.0.0.1:$port" "${1:-}")"
        "$work/dispatcher" tool-cache fetch --cache "$work/cache" --stage "$stage" &&
            "$work/dispatcher" tool-cache smoke --stage "$stage" --results "$results" &&
            "$work/dispatcher" tool-cache place --cache "$work/cache" --stage "$stage" --results "$results" 2>&1
    }
    wrapped() {
        HOME="$work" PATH="/usr/bin:/bin" AGENT_TOOLS=faketool AGENT_TOOLS_DIR="$work/cache" AGENT_TOOLS_BIN="$work/bin" \
            AGENT_TOOL_WRAPPER="$PWD/deploy/agent/agent-tool" sh -c '. deploy/agent/agent-env && faketool --version'
    }
    out="$(run)" || die "the first run failed: $out"
    [ "$(readlink "$work/cache/faketool/current")" = 1.1.0 ] && [ "$(wrapped)" = "faketool 1.1.0" ] ||
        die "after the first run current is $(readlink "$work/cache/faketool/current" || true): $out"
    step "the newest release is taken, and the wrapper runs it"
    sleep 0.01
    make_release "$work/releases" 1.2.0 bad
    if out="$(run)"; then die "a release whose sum is wrong was placed: $out"; fi
    grep -q 'refused' <<<"$out" && [ "$(wrapped)" = "faketool 1.1.0" ] && [ ! -e "$work/cache/faketool/1.2.0" ] ||
        die "a wrong sum: $out"
    step "a release whose binary does not match its SHA256SUMS is refused, and current stays"
    kill "$server"
    wait "$server" 2>/dev/null || true
    server=""
    out="$(run 1.1.0)" || die "a pin on the volume with the host gone failed: $out"
    grep -q 'at 1.1.0, as pinned' <<<"$out" || die "a pin: $out"
    step "a pin to a version on the volume needs nothing of the code host"
    echo "check-tool-cache: all as wanted, on this machine"
    exit 0
fi

context="${1:-}"
[ -n "$context" ] || die "say: scripts/check-tool-cache.sh --local, or TOOL_CACHE_IMAGE=IMAGE scripts/check-tool-cache.sh CONTEXT [NAMESPACE]"
image="${TOOL_CACHE_IMAGE:-}"
[ -n "$image" ] || die "set TOOL_CACHE_IMAGE, an agent image built from this tree that the sandbox can pull"
ns="${2:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
[ -n "$ns" ] || die "the context $context names no namespace; name the sandbox"
k=(kubectl --context "$context" --namespace "$ns")
id="tc-$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')"

cleanup() {
    "${k[@]}" delete pod,service,configmap,cronjob,job -l "tool-cache-check=$id" --ignore-not-found --wait=false >/dev/null 2>&1 || true
    # By name as well: an apply that failed part way has labelled nothing.
    "${k[@]}" delete pvc,cronjob,configmap "$id" --ignore-not-found --wait=false >/dev/null 2>&1 || true
    echo "removed: what is labelled tool-cache-check=$id, and the claim, CronJob and ConfigMap $id"
}
trap cleanup EXIT

# The stand-in, its releases made in its pod.
"${k[@]}" create configmap "$id" --from-file=release-stand-in.py=scripts/release-stand-in.py \
    --from-literal=releases.sh="$releases_sh" >/dev/null
"${k[@]}" label configmap "$id" "tool-cache-check=$id" >/dev/null
"${k[@]}" apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata: {name: $id-releases, labels: {made-by/place: "${DISPATCHER_PLACE:-host}", tool-cache-check: $id, app: $id-releases}}
spec:
  securityContext: {runAsNonRoot: true, runAsUser: 10001, seccompProfile: {type: RuntimeDefault}}
  containers:
    - name: releases
      image: $image
      command: ["sh", "-c", ". /cfg/releases.sh && make_release /tmp/r 1.0.0 ok && sleep 1 && make_release /tmp/r 1.1.0 ok && exec python3 -I /cfg/release-stand-in.py /tmp/r 8080"]
      securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
      volumeMounts: [{name: cfg, mountPath: /cfg}]
  volumes: [{name: cfg, configMap: {name: $id}}]
---
apiVersion: v1
kind: Service
metadata: {name: $id, labels: {tool-cache-check: $id}}
spec: {selector: {app: $id-releases}, ports: [{port: 8080}]}
YAML
"${k[@]}" wait --for=condition=Ready "pod/$id-releases" --timeout=180s >/dev/null || die "the stand-in did not start"

# The chart's own CronJob and claim, for this run and against the stand-in;
# never on its schedule. Not its account: the job runs as the namespace's
# default (its token is not mounted either way). The stand-in is where the
# egress proxy would be, so that the fetch waits for it as it waits for the
# proxy (dispatcher ready): the network knows a new pod a moment after it
# starts, and refuses it until then. The api is http, which goes straight.
render() {  # [PIN]
    helm template t charts/carman --namespace "$ns" --set memory.image=m:0 --set agent.image="$image" --set dispatcher.image=d:0 \
        --set dispatcher.enabled=false --set toolCache.api="http://$id:8080" \
        --set-json "toolCache.tools=$(tools_json x "${1:-}" | python3 -c 'import json,sys; print(json.dumps(json.load(sys.stdin)["tools"]))')" \
        --show-only templates/tool-cache.yaml |
        python3 -Ic 'import re,sys; print("\n---\n".join(d for d in re.split(r"(?m)^---\n", sys.stdin.read()) if not re.search(r"(?m)^kind: ServiceAccount$", d)))' |
        sed -e "s/^\(  *\)name: tool-cache$/\1name: $id/" -e "s/claimName: tool-cache$/claimName: $id/" \
            -e "s/serviceAccountName: tool-cache$/serviceAccountName: default/" -e "s/app: tool-cache$/app: $id/" \
            -e "s|value: http://egress:3128$|value: http://$id:8080|" -e 's/^  suspend: false$/  suspend: true/'
}
# What the run rests on, said where a change of the chart leaves a sed with
# nothing to match: no account, the default's, the wait on the stand-in.
rendered="$(render)"
! grep -qx 'kind: ServiceAccount' <<<"$rendered" && grep -q '^ *serviceAccountName: default$' <<<"$rendered" &&
    grep -q "^ *value: http://$id:8080$" <<<"$rendered" && grep -q '^  suspend: true$' <<<"$rendered" ||
    die "the chart's tool-cache.yaml no longer renders as render() expects (account, proxy or suspend): change render()"
"${k[@]}" apply -f - >/dev/null <<<"$rendered"
"${k[@]}" label cronjob "$id" "tool-cache-check=$id" --overwrite >/dev/null
n=0
run() {  # prints the job's lines; ends as the job ends. Run in $(...), it counts nothing: n=$((n + 1)) first
    local job="$id-$n" state="" i
    "${k[@]}" create job "$job" "--from=cronjob/$id" >/dev/null
    "${k[@]}" label job "$job" "tool-cache-check=$id" >/dev/null
    for i in $(seq 120); do
        state="$("${k[@]}" get "job/$job" -o 'jsonpath={.status.conditions[?(@.status=="True")].type}' 2>/dev/null)"
        case "$state" in *Complete*|*Failed*) break ;; esac
        sleep 2
    done
    "${k[@]}" logs "job/$job" --all-containers --prefix=false 2>/dev/null | grep '^tool-cache: ' || true
    case "$state" in *Complete*) return 0 ;; *) return 1 ;; esac
}
read_only() {  # what faketool says in a pod that mounts the claim as agents do, and whether it may write
    local pod="$id-reader-$n"
    "${k[@]}" apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata: {name: $pod, labels: {made-by/place: "${DISPATCHER_PLACE:-host}", tool-cache-check: $id}}
spec:
  restartPolicy: Never
  securityContext: {runAsNonRoot: true, runAsUser: 10001, runAsGroup: 10001, fsGroup: 10001, fsGroupChangePolicy: OnRootMismatch, seccompProfile: {type: RuntimeDefault}}
  containers:
    - name: agent
      image: $image
      command: ["sh", "-c", ". /usr/local/lib/agent-env && faketool --version && if touch /opt/agent-tools/x 2>/dev/null; then echo writable; else echo read-only; fi"]
      env: [{name: AGENT_TOOLS, value: faketool}, {name: AGENT_TOOLS_DIR, value: /opt/agent-tools}]
      securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
      volumeMounts: [{name: tools, mountPath: /opt/agent-tools, readOnly: true}]
  volumes: [{name: tools, persistentVolumeClaim: {claimName: $id, readOnly: true}}]
YAML
    "${k[@]}" wait --for=jsonpath='{.status.phase}'=Succeeded "pod/$pod" --timeout=180s >/dev/null 2>&1 || true
    "${k[@]}" logs "$pod" 2>/dev/null | tr '\n' ' '
}

n=$((n + 1))
out="$(run)" || die "the first run failed: $out"
got="$(read_only)"
[ "$got" = "faketool 1.1.0 read-only " ] || die "after the first run an agent's pod says: $got ($out)"
step "the newest release is taken; an agent's wrapper runs it, and cannot write the volume"
"${k[@]}" exec "$id-releases" -- sh -c '. /cfg/releases.sh && make_release /tmp/r 1.2.0 bad' || die "could not add a release"
n=$((n + 1))
if out="$(run)"; then die "a release whose sum is wrong was placed: $out"; fi
got="$(read_only)"
grep -q refused <<<"$out" && [ "$got" = "faketool 1.1.0 read-only " ] || die "a wrong sum: $got ($out)"
step "a release whose binary does not match its SHA256SUMS is refused, and current stays"
"${k[@]}" delete pod "$id-releases" --wait=true >/dev/null
render 1.1.0 | "${k[@]}" apply -f - >/dev/null
n=$((n + 1))
out="$(run)" || die "a pin on the volume with the host gone failed: $out"
grep -q 'at 1.1.0, as pinned' <<<"$out" || die "a pin: $out"
step "a pin to a version on the volume needs nothing of the code host"
echo "check-tool-cache: all as wanted, in $ns"
