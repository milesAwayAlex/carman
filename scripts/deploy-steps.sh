# shellcheck shell=bash
# How scripts/deploy.sh says which step failed (ADR new-deploy-step-errors).
# Sourced, not run; works in bash 3.2 (a Mac's).
#
#   run_step NAME COMMAND...   runs the command as the step NAME; if it fails
#                              says "deploy: step NAME failed (exit N): COMMAND",
#                              with a hint when its output reads as the network's,
#                              and exits with the command's own code
#   try_step NAME COMMAND...   the same, but returns the code instead of exiting
#                              (for a step that is retried or only warned of)
#   step NAME                  names the step a plain command of the script is in;
#                              a failure there (set -e) is reported at exit as
#                              "deploy: step NAME failed (exit N)"
#
# A step that passes names nothing after it: a failure outside any step says
# nothing of one. The command of a step runs where errexit is off (it is
# called in a || list), so a function given to a step ends at its first
# failing command by `|| return`, not by set -e.
# A step's stderr is kept and shown when it ends (stdout goes through as it
# is). deploy_steps_report is the script's EXIT trap.
deploy_step=""
deploy_step_reported=""

# The output of a failed step reads as the network's: a name that did not
# resolve, a connection that was refused, reset or timed out.
network_error() {
    grep -Eiq 'no such host|could not resolve|temporary failure in name resolution|name or service not known|nodename nor servname|servernotfound|dial tcp|connection (refused|reset|timed out)|network is unreachable|no route to host|i/o timeout|tls handshake timeout|unable to connect|failed to connect' "$1"
}

step() { deploy_step="$1"; }

try_step() {
    local name="$1" rc=0 errf
    shift
    deploy_step="$name"
    errf="$(mktemp)"
    "$@" 2>"$errf" || rc=$?
    cat "$errf" >&2
    if [ "$rc" != 0 ]; then
        echo "deploy: step $name failed (exit $rc): $*" >&2
        if network_error "$errf"; then
            echo "deploy: its output reads as a network failure (a DNS or connection error): check this machine's network and DNS, then deploy again" >&2
        fi
        deploy_step_reported=1
    else
        deploy_step=""
    fi
    rm -f "$errf"
    return "$rc"
}

run_step() {
    local rc=0
    try_step "$@" || rc=$?
    [ "$rc" = 0 ] || exit "$rc"
}

# build_image TAG CONTEXT [BUILD-ARG...]: docker build, quietly; a failed one
# is named and then run again with its output, which -q holds back.
build_image() {
    local rc=0 tag="$1" dir="$2"
    shift 2
    try_step "image build" docker build -q --label built-by=deploy "$@" -t "$tag" "$dir" >/dev/null || rc=$?
    [ "$rc" = 0 ] && return 0
    echo "deploy: step image build: the build again, with its output:" >&2
    docker build --label built-by=deploy "$@" -t "$tag" "$dir" >&2 || true
    exit "$rc"
}

# EXIT trap: a failure no run_step reported still names its step, if one was named.
deploy_steps_report() {
    local rc=$?
    if [ "$rc" != 0 ] && [ -z "$deploy_step_reported" ] && [ -n "$deploy_step" ]; then
        echo "deploy: stopped in step $deploy_step (exit $rc)" >&2
    fi
    return "$rc"
}
