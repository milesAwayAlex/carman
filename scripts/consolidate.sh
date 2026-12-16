#!/usr/bin/env bash
# Runs one consolidation pass over the memory (routines/consolidate.md) in a
# session of either harness that holds the consolidation credential.
#
#   CMEM_URL=http://127.0.0.1:8377 CMEM_DREAMER_TOKEN=... scripts/consolidate.sh [--harness claude|codex] [--model MODEL]
#
# --harness (or HARNESS, as scripts/check-parity.sh sets it; claude where
# neither is said) is the harness the session runs on; --model its model
# (sonnet on the first harness; on Codex, Codex's own default where unsaid).
# The session is held as the dreamer is (ADR 0148, slice C7): it may run the
# memory's commands that read and write entries, read the directories in
# CMEM_ROUTINE_READ if any, and nothing else; both harnesses' limits come
# from one reckoning, `cmem routine --flags`. On the first harness those are
# its flags. On Codex, which runs in bypass, they are the dispatcher's
# managed hook (`dispatcher hook codex --permit`, so `dispatcher` must be on
# PATH) given as the session's own hooks, reading the allowance written to a
# file of the run's, with what passes no hook switched off. The session
# starts in an empty directory of its own, and the memory's and the
# dispatcher's hooks are off: it only tidies. Afterwards:
#   cmem consolidate log            what the run changed
#   cmem consolidate revert RUN WHY undo all of it (needs the same credential)
set -euo pipefail
die() { echo "consolidate: $*" >&2; exit 1; }

model=""
while [ $# -gt 0 ]; do
    case "$1" in
    --harness)
        [ $# -ge 2 ] || die "--harness: say claude or codex"
        [ -z "${HARNESS:-}" ] || [ "$HARNESS" = "$2" ] || die "--harness $2 and HARNESS=$HARNESS differ"
        export HARNESS="$2"
        shift 2
        ;;
    --model) model="${2:?--model needs a value}"; shift 2 ;;
    *)
        # Asked only which harnesses it is built for, it reads no further.
        [ -z "${PARITY_PROBE:-}" ] || break
        die "unknown argument $1; say: scripts/consolidate.sh [--harness claude|codex] [--model MODEL]"
        ;;
    esac
done

. "$(dirname "$0")/harness.sh"
harness_installation 'the memory CMEM_URL names, by design'
harness_side claude codex

cd "$(dirname "$0")/.."
routine="$PWD/routines/consolidate.md"
[ -n "${CMEM_URL:-}" ] || die "set CMEM_URL to the memory service's address"
[ -n "${CMEM_DREAMER_TOKEN:-}" ] || die "set CMEM_DREAMER_TOKEN to the consolidation role's token"
command -v cmem >/dev/null || die "cmem is not on PATH"
command -v "$HARNESS" >/dev/null || die "$HARNESS is not on PATH"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir "$work/session"

# What the session may do, by `cmem routine`'s reckoning: the memory's
# commands and what CMEM_ROUTINE_READ names; no messages (the dispatcher's
# address is not passed on), and never every tool, whatever this shell says.
held="$(env -u CMEM_ROUTINE_TOOLS -u CMEM_ROUTINE_MEMORY -u CMEM_ROUTINE_RUN -u CMEM_ROUTINE_MCP_CONFIG -u CMEM_ROUTINE_MCP_TOOLS \
    -u CMEM_ROUTINE_WRITE -u AGENT_SKILLS_TREE -u DISPATCHER_URL \
    cmem routine --flags --harness "$HARNESS" --rules "$work/allowance.json")" || die "cmem routine --flags gave no limits"
eval "set -- $held"
[ $# -gt 0 ] || die "cmem routine --flags gave no limits"

# The hooks and the harness's own memory are for working sessions; this one
# only tidies.
export CMEM_TOKEN="$CMEM_DREAMER_TOKEN" CMEM_HOOK=off DISPATCHER_HOOK=off CLAUDE_CODE_DISABLE_AUTO_MEMORY=1
unset DISPATCHER_URL
cd "$work/session"
if [ "$HARNESS" = codex ]; then
    # In bypass, as in a pod: the hook is what holds it. So it is asked
    # first, as the session will ask it, about a line it must refuse; a
    # dispatcher that has no permit hook would let every call through.
    probe="{\"hook_event_name\":\"PreToolUse\",\"session_id\":\"probe\",\"cwd\":\"$work/session\",\"tool_name\":\"Bash\",\"tool_input\":{\"command\":\"cat /etc/passwd\"}}"
    said="$(dispatcher hook codex --permit --rules "$work/allowance.json" <<<"$probe" 2>&1)" && code=0 || code=$?
    [ "$code" = 2 ] || grep -q '"permissionDecision": *"deny"' <<<"$said" ||
        die "the dispatcher on PATH did not refuse a line the allowance refuses (exit $code: $said); it needs dispatcher hook codex --permit"
    codex exec --skip-git-repo-check --dangerously-bypass-approvals-and-sandbox ${model:+-m "$model"} "$@" - <"$routine"
else
    # The project's settings alone, which this empty directory has none
    # of: a user's own allow rules would widen what the flags allow.
    claude -p "$(cat "$routine")" --model "${model:-sonnet}" --setting-sources project "$@"
fi
