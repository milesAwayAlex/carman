# Sourced by every check of ADR 0148's matrix (scripts/check-*.sh, and the
# benchmarks that are rows of it): which harness the check tries, and what
# it says to scripts/check-parity.sh when its side for that harness is not
# built. Sourced before the check changes directory:
#
#   . "$(dirname "$0")/harness.sh"
#
# HARNESS is the harness a check tries: `claude` (the first harness, where
# unset) or `codex`. A check that starts a trial passes it on as
# TRIAL_HARNESS, which scripts/trial.sh reads. Each check then says, once,
# near its top and before it touches anything, which kind it is:
#
#   harness_side claude 'PART (SLICE)'...   built for the harnesses named; on another, each PART
#                                           is not yet and the check ends there (exit 3)
#   harness_only claude|codex               the check is that harness's alone: asked for the
#                                           other, it does nothing and says n/a (exit 4)
#   harness_none                            the check tries no harness (run once by the matrix)
#
# and, where a check has named parts it runs (ADR 0148: `part`):
#
#   harness_part NAME pass|fail|'not yet'|n/a [WHY]   a part's state, said and recorded
#   harness_not_yet 'PART (SLICE)'...       these parts are not yet: recorded, exit 3 now
#   harness_end                             at the end: exit 3 if a part was not yet
#   harness_skip WHY                        what the check needs is not here: said, recorded,
#                                           and it ends well (exit 0), as the check did before
#
# What it is run beside is not the check's (ADR 0153): sourced,
# this takes out of the environment what names the installation (the real
# dispatcher, memory, cluster and proxy, and their tokens:
# scripts/clean-env.sh, as scripts/test.sh does for all it runs), and puts
# the checks' stand-in for notify-owner first on PATH. A check run by hand
# in an agent's pod or on the owner's machine so reaches none of it. A
# check of an installation by design (one that names CONTEXT, and a
# benchmark on the owner's account) says so before anything else, and has
# the environment back as it was:
#
#   harness_installation 'WHAT IT REACHES'
#
# scripts/test.sh holds the checks to it: every check sources this first,
# and one that says harness_installation names CONTEXT.
#
# PARITY_PROBE=1 asks only the first: the check ends at its declaration,
# 0 where its side is built (or it tries no harness), 3 not yet, 4 n/a, and
# does nothing else (scripts/check-parity.sh asks every check so first).
#
# Exit 3 alone is not "not yet": two checks end inconclusive with 3 (ADR
# 0117's verdict). What scripts/check-parity.sh reads is what these
# functions write to the file PARITY_REPORT names, one line each:
# `not yet<TAB>PART`, `part<TAB>STATE<TAB>NAME<TAB>WHY`, `n/a<TAB>WHY`,
# `skipped<TAB>WHY`, and,
# asked first, `built<TAB>HARNESS`.

# For a check with a trial of its own that has a proxy (TRIAL_PROXY), after
# each start or change of it, with the check's own kube, pre and name set:
#
#   proxy_rolled                            waits until the trial's proxy serves and no pod
#                                           from before goes on beside it (it drains, ADR
#                                           0178), so that `deployment/...egress`
#                                           names the one the check means

harness_check_name="$(basename "$0")"
harness_bad_part=""

# Keep what clean-env.sh changes for harness_installation, in this shell
# only. Besides the variables it clears it sets PATH and CHECK_NOTIFIED.
harness_kept_names=(PATH)
harness_kept_values=("$PATH")
harness_notified_was="${CHECK_NOTIFIED+x}"
if [ -n "$harness_notified_was" ]; then
    harness_kept_names+=(CHECK_NOTIFIED)
    harness_kept_values+=("$CHECK_NOTIFIED")
fi
. "$(dirname "${BASH_SOURCE[0]}")/clean-env.sh" --keep-for-harness

harness_installation() {
    [ -n "${1:-}" ] || { echo "harness_installation: say what the check reaches" >&2; exit 2; }
    local i
    for i in "${!harness_kept_names[@]}"; do
        export "${harness_kept_names[$i]}=${harness_kept_values[$i]}"
    done
    [ -n "$harness_notified_was" ] || unset CHECK_NOTIFIED
}

# Whether HARNESS was set by whoever ran the check, rather than taken as
# the first harness: a check of one harness alone keeps its own form when
# it is run by hand.
if [ -n "${HARNESS:-}" ]; then harness_was_asked=1; else harness_was_asked=""; fi
HARNESS="${HARNESS:-claude}"

# Asked first (PARITY_PROBE), the check ends at its declaration, saying so.
harness_probed() {
    [ -n "${PARITY_PROBE:-}" ] || return 0
    harness_record "built	$HARNESS"
    exit 0
}

harness_asked() { [ -n "$harness_was_asked" ]; }

harness_known() {
    case "$HARNESS" in
    claude | codex) ;;
    *)
        echo "$harness_check_name: HARNESS=$HARNESS: say claude or codex" >&2
        exit 2
        ;;
    esac
}

harness_record() {
    [ -z "${PARITY_REPORT:-}" ] || printf '%s\n' "$1" >> "$PARITY_REPORT"
}

harness_not_yet() {
    local part
    for part in "$@"; do
        echo "$harness_check_name: $HARNESS: not yet: $part"
        harness_record "not yet	$part"
    done
    [ $# -gt 0 ] || { echo "$harness_check_name: $HARNESS: not yet"; harness_record "not yet	"; }
    exit 3
}

harness_side() {
    harness_known
    local built=()
    while [ $# -gt 0 ]; do
        case "$1" in
        claude | codex) built+=("$1") ;;
        *) break ;;
        esac
        shift
    done
    [ ${#built[@]} -gt 0 ] || { echo "harness_side: name the harnesses the check is built for" >&2; exit 2; }
    local h
    for h in "${built[@]}"; do
        if [ "$h" = "$HARNESS" ]; then
            harness_probed
            export TRIAL_HARNESS="$HARNESS"
            return 0
        fi
    done
    harness_not_yet "$@"
}

harness_only() {
    harness_known
    case "${1:-}" in
    claude | codex) ;;
    *) echo "harness_only: say claude or codex" >&2; exit 2 ;;
    esac
    if harness_asked && [ "$HARNESS" != "$1" ]; then
        local why="this check tries $1 alone; scripts/check-parity.sh says why"
        echo "$harness_check_name: $HARNESS: n/a: $why"
        harness_record "n/a	$why"
        exit 4
    fi
    harness_probed
    HARNESS="$1"
    export TRIAL_HARNESS="$1"
}

harness_none() { harness_known; harness_probed; }

harness_part() {
    local name="$1" state="$2" why="${3:-}"
    case "$state" in
    pass | fail | 'not yet' | n/a) ;;
    *) echo "harness_part: $name: the state is pass, fail, 'not yet' or n/a, not $state" >&2; exit 2 ;;
    esac
    echo "$harness_check_name: $HARNESS: part $name: $state${why:+ ($why)}"
    harness_record "part	$state	$name	$why"
    [ "$state" != 'not yet' ] || harness_bad_part=1
}

harness_end() {
    [ -z "$harness_bad_part" ] || exit 3
}

harness_skip() {
    echo "$harness_check_name: skipped: $*" >&2
    harness_record "skipped	$*"
    exit 0
}

# grepq is grep -q that reads all its input. A reader that stops at the first
# match closes the pipe while the writer may still write: the writer dies of
# SIGPIPE and, under pipefail, the pipeline fails whenever the timing says so.
# After a pipe, use grepq where a check would use grep -q.
grepq() { grep "$@" >/dev/null; }

proxy_rolled() {
    local n
    "${kube[@]}" rollout status "deployment/${pre}egress" --timeout=240s >/dev/null || return 1
    for _ in $(seq 120); do
        n="$("${kube[@]}" get pods -l "app=egress,trial=$name" -o name | wc -l)"
        [ "$n" -gt 1 ] || return 0
        sleep 1
    done
    echo "$harness_check_name: the proxy's pod from before goes on for two minutes: $("${kube[@]}" get pods -l "app=egress,trial=$name" 2>&1)" >&2
    return 1
}
