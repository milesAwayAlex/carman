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
for cleared in $(compgen -e); do
    case "$cleared" in
    DISPATCHER_* | CMEM_* | CARMAN_* | AGENT_* | TASK_* | METER_* | USAGE_* | WATCH_* | WORLD_* | STAND_IN_* | EGRESS_* | BACKUP_* | RESTIC_* | \
        CLAUDE_* | CLAUDECODE | ANTHROPIC_* | KUBERNETES_* | KUBECONFIG | GOOGLE_APPLICATION_CREDENTIALS | PG* | \
        HTTP_PROXY | HTTPS_PROXY | ALL_PROXY | NO_PROXY | http_proxy | https_proxy | all_proxy | no_proxy)
        unset "$cleared"
        ;;
    esac
done
unset cleared
