# Sourced by the checks (scripts/test.sh, and those that are run alone):
# takes out of the environment what would lead a check to the installation
# it is run beside. The checks are run every day in an agent's pod and on
# the owner's machine, where the environment names the real dispatcher,
# the real memory service (the owner's memory), the cluster, the egress
# proxy and the tokens for them. What a check needs of these it sets
# itself, to an address of its own. Kept: what steers the checks
# (DISPATCH_TEST_DATABASE_URL and the like begin otherwise, as TRIAL_ and
# CHECK_ do). The same list as internal/testenv, which does this for each
# package's tests.

# Completion builtins are optional. Read the names directly from awk's
# environment so even a multiline value can never be taken for a name.
# A matching name that bash cannot unset is an error. Require the final
# marker too, so an empty listing or a failed read cannot skip the loop.
cleared_names="$(LC_ALL=C awk '
    BEGIN {
        if (!("PATH" in ENVIRON)) exit 1
        for (name in ENVIRON) {
            if (name ~ /^(DISPATCHER_|CMEM_|CARMAN_|AGENT_|TASK_|METER_|USAGE_|WATCH_|WORLD_|STAND_IN_|EGRESS_|BACKUP_|RESTIC_|CODEX_|CLAUDE_|ANTHROPIC_|KUBERNETES_|PG)/ ||
                name ~ /^(CLAUDECODE|KUBECONFIG|GOOGLE_APPLICATION_CREDENTIALS|TOOL_CACHE|HARNESS_MINIMUM_VERSION|HTTP_PROXY|HTTPS_PROXY|ALL_PROXY|NO_PROXY|http_proxy|https_proxy|all_proxy|no_proxy)$/) {
                if (name !~ /^[A-Za-z_][A-Za-z_0-9]*$/) exit 1
                print name
            }
        }
        print "."
    }
')" || { echo "clean-env.sh: cannot list exported variable names" >&2; exit 1; }
cleared=""
while IFS= read -r cleared; do
    [ -n "$cleared" ] && [ "$cleared" != . ] || break
    if [ "${1:-}" = --keep-for-harness ]; then
        harness_kept_names+=("$cleared")
        harness_kept_values+=("${!cleared}")
    fi
    if ! unset -v "$cleared" || [ -n "${!cleared+x}" ]; then
        echo "clean-env.sh: cannot clear $cleared" >&2
        exit 1
    fi
done <<< "$cleared_names"
[ "$cleared" = . ] || { echo "clean-env.sh: incomplete list of exported variable names" >&2; exit 1; }
unset cleared cleared_names
# Nothing a check runs writes to the owner: notify-owner is a stand-in,
# first on PATH, that keeps its arguments in the file CHECK_NOTIFIED names
# (a check that expects a notice reads it). Made once, for the checks a
# run of scripts/test.sh starts too.
if [ -z "${CHECK_NOTIFIED:-}" ] || [ ! -x "$(dirname "$CHECK_NOTIFIED")/notify-owner" ]; then
    # A check run alone makes its own; those of checks run a day ago and
    # more are gone (nothing removes one when its check ends: a check's
    # own EXIT trap would replace any set here).
    find "${TMPDIR:-/tmp}" -maxdepth 1 -name 'check-stubs.*' -user "$(id -u)" -mmin +1440 -exec rm -rf {} + 2>/dev/null || true
    stubs="$(mktemp -d "${TMPDIR:-/tmp}/check-stubs.XXXXXX")"
    export CHECK_NOTIFIED="$stubs/notified"
    printf '#!/bin/sh\nprintf "%%s\\n" "$*" >> "%s"\n' "$CHECK_NOTIFIED" > "$stubs/notify-owner"
    chmod +x "$stubs/notify-owner"
    unset stubs
fi
case ":$PATH:" in
":$(dirname "$CHECK_NOTIFIED"):"*) ;;
*) export PATH="$(dirname "$CHECK_NOTIFIED"):$PATH" ;;
esac
