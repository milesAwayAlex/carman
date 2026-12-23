#!/usr/bin/env bash
# The check matrix of ADR 0148: two harnesses are functionally equal when
# this ends well for both. It runs every row of the matrix for the
# harnesses asked, one check at a time, and prints the table: for each
# check and harness `pass`, `fail`, `not yet` (the check's side for that
# harness is not built: it stopped at once, exit 3, with its parts named),
# `part` (some of its named parts are not `pass`), `inconclusive` (exit 3
# with nothing said of a part: ADR 0117's verdict), `n/a` (the record gives
# why, below the table) or `skipped` (an input it needs was not given, a
# tool it needs is not here, or a benchmark not asked for).
#
#   nix develop -c scripts/check-parity.sh CONTEXT [claude|codex|both] [--bench] [--strict] [--keep]
#   scripts/check-parity.sh --list      the matrix's rows: KIND<TAB>COMMAND
#
# both unless said. CONTEXT is where the trials run: an agent's context
# `sandbox`, or one of the owner's with TRIAL_NAMESPACE naming the sandbox;
# the checks of the sandbox's own policies are given that namespace. It is
# given in its environment what the checks are given, and passes it on:
# TRIAL_AGENT_BASE (an image with the harness, the installation's warm
# image), TRIAL_MODEL (the installation's meter for trials),
# TRIAL_NAMESPACE; and for single rows PARITY_OWNER_CONTEXT (a context of
# the owner's machine, which may make namespaces and cluster-scoped
# objects: check-dispatcher-admission.sh and check-ingress.sh),
# PARITY_NAMESPACE (the installation's namespace, for check-ingress.sh),
# TOOL_CACHE_IMAGE (for check-tool-cache.sh), PARITY_CMEM_URL and
# PARITY_CMEM_DREAMER_TOKEN (for consolidate.sh: a development service's,
# never the owner's memory). A row whose input is not given is `skipped`,
# named.
#
# --bench runs the rows that are benchmarks (they call a model on the
# subscription outside a trial, or write to a memory): without it they are
# `skipped`, said below the table. --strict fails on a skip, as
# scripts/test.sh does. Each check's trial is taken down after it
# (scripts/trial.sh CONTEXT down), and when the run is stopped, so that
# each starts as it would alone; --keep, for one row alone (PARITY_ONLY),
# leaves it up. The trial's name is TRIAL_NAME's, or the session's, with
# `-p`: a trial of anyone's own is never the runner's.
#
# Every check sources scripts/harness.sh and says first which harnesses
# its side is built for. Each is asked that first (PARITY_PROBE=1: it says,
# and does nothing else), so that a check whose side is not built costs
# nothing, its inputs and its benchmark's gate included. The checks that
# try no harness are run once, in a `claude` or `both` run. A row leaves
# the matrix, or becomes one harness's only, by a record (ADR 0148), and
# the matrix below is then changed with it; scripts/test.sh holds every
# check to a row and to the kind its row says.
#
# Each check's output is kept in .local/parity/STAMP/HARNESS/ (PARITY_OUT
# names another directory). PARITY_ONLY='check-a.sh check-b.sh' runs those
# rows alone. PARITY_TIMEOUT (90m) bounds each check.
#
# Ends 0 when no cell and no part is fail, inconclusive or not yet (nor,
# with --strict, skipped); 3 when nothing failed and something is not yet;
# 1 otherwise.
set -euo pipefail

cd "$(dirname "$0")/.."
die() { echo "check-parity: $*" >&2; exit 2; }
[ "${BASH_VERSINFO[0]}" -ge 4 ] || die "it needs bash 4 or later: run it in nix develop"
command -v timeout >/dev/null || die "it needs timeout (coreutils): run it in nix develop"
# Set for each check by this alone: one asked first, or told its harness,
# by the shell this is run from would say what it was not asked.
unset HARNESS PARITY_PROBE PARITY_REPORT

context="" which="" bench="" strict="" keep="" list=""
for arg in "$@"; do
    case "$arg" in
    --list) list=1 ;;
    --bench) bench=1 ;;
    --strict) strict=1 ;;
    --keep) keep=1 ;;
    claude | codex | both) [ -z "$which" ] || die "one of claude, codex, both"; which="$arg" ;;
    -*) die "say: scripts/check-parity.sh CONTEXT [claude|codex|both] [--bench] [--strict] [--keep]" ;;
    *) [ -z "$context" ] || die "say: scripts/check-parity.sh CONTEXT [claude|codex|both] [--bench] [--strict] [--keep]"; context="$arg" ;;
    esac
done
[ -n "$context" ] || [ -n "$list" ] || die "say: scripts/check-parity.sh CONTEXT [claude|codex|both] [--bench] [--strict] [--keep]"
which="${which:-both}"
case "$which" in both) harnesses=(claude codex) ;; *) harnesses=("$which") ;; esac

# The matrix (ADR 0148, "The check matrix"). One row a line:
#   KIND | COMMAND | NEEDS | WHY
# KIND: both (a column for each harness), claude or codex (that harness's
# alone, WHY being the record's reason), once (no harness and no provider),
# and `bench` after any of them for a benchmark that runs only with --bench.
# COMMAND is a script of scripts/ and its arguments, with CONTEXT,
# OWNER (PARITY_OWNER_CONTEXT), NAMESPACE (PARITY_NAMESPACE) and SANDBOX
# (TRIAL_NAMESPACE, or nothing: the context's own) put in. NEEDS: what must be set in the environment.
# `before:` in WHY is a command run first (for a check that is given its
# trial rather than standing it up).
matrix_default='
both  | check-stand-in.sh CONTEXT                 | TRIAL_AGENT_BASE TRIAL_MODEL |
both  | check-trial-proxy.sh CONTEXT              | TRIAL_AGENT_BASE             |
both  | check-proxy-reach.sh CONTEXT              | TRIAL_AGENT_BASE             |
both  | check-skills.sh CONTEXT                   | TRIAL_AGENT_BASE TRIAL_MODEL |
both  | check-trial-messages.sh CONTEXT           | TRIAL_AGENT_BASE             |
both  | check-session-runner.sh CONTEXT           | TRIAL_AGENT_BASE             |
both  | check-session-life.sh CONTEXT             | TRIAL_AGENT_BASE             |
both  | check-session-schedule.sh CONTEXT         | TRIAL_AGENT_BASE             |
both  | check-lead-tasks.sh CONTEXT               | TRIAL_AGENT_BASE             |
both  | check-lead-tasks.sh CONTEXT model         | TRIAL_AGENT_BASE TRIAL_MODEL |
both  | check-queue.sh CONTEXT                    | TRIAL_AGENT_BASE             |
both  | check-run-report.sh CONTEXT               | TRIAL_AGENT_BASE             |
both  | check-trial-agents.sh CONTEXT             | TRIAL_AGENT_BASE TRIAL_MODEL |
both  | check-cut.sh CONTEXT                      | TRIAL_AGENT_BASE             |
both  | check-egress-roll.sh CONTEXT              | TRIAL_AGENT_BASE             |
both  | check-unheard.sh CONTEXT                  | TRIAL_AGENT_BASE             |
both  | check-timed.sh CONTEXT                    | TRIAL_AGENT_BASE             |
both  | check-session-model.sh CONTEXT            | TRIAL_AGENT_BASE             |
both  | check-session-attach.sh CONTEXT           | TRIAL_AGENT_BASE             |
both  | check-attended.sh CONTEXT                 | TRIAL_AGENT_BASE             |
both  | check-attended.sh CONTEXT model           | TRIAL_AGENT_BASE TRIAL_MODEL |
both  | check-attended-director.sh CONTEXT        | TRIAL_AGENT_BASE             |
both  | check-attended-director.sh CONTEXT model  | TRIAL_AGENT_BASE TRIAL_MODEL |
both  | check-reading.sh CONTEXT                  | TRIAL_AGENT_BASE             |
both  | check-improve.sh CONTEXT                  | TRIAL_AGENT_BASE             | before: TRIAL_VALUES=deploy/values/trial-improve.yaml scripts/trial.sh CONTEXT up
both  | check-backup-copy.sh                      |                              |
both  | check-session-tier.sh                     |                              |
both  | check-session-tier-trial.sh CONTEXT       | TRIAL_AGENT_BASE             |
both  | check-dispatcher-admission.sh OWNER       | PARITY_OWNER_CONTEXT         |
both bench | bench-transfer.sh run --context CONTEXT --arms none,cmem --cases kubectl-context | |
both bench | bench-transfer.sh consolidate        |                              |
both bench | stream.sh CONTEXT run none           | TRIAL_AGENT_BASE TRIAL_MODEL |
both bench | consolidate.sh                       | PARITY_CMEM_URL PARITY_CMEM_DREAMER_TOKEN |
codex | check-codex.sh OWNER                      | PARITY_OWNER_CONTEXT         | Codex only: the alarm against the real backend through the installation'"'"'s proxy (interception, the placeholder, the renewal, the use held to what Codex said)
codex | check-codex-config.sh CONTEXT             | TRIAL_AGENT_BASE             | Codex only: the image'"'"'s configuration of Codex and its refusals in pods as the platform makes them, against the stand-in (B1)
codex | check-codex-permit.sh CONTEXT             | TRIAL_AGENT_BASE             | Codex only: decision 9'"'"'s managed hook, its five conditions tried against the pinned release in pods under deny rules, against the stand-in (B5)
codex | check-codex-credential.sh                 |                              | Codex only: the renewal of the sign-in against a stand-in for its service
codex | check-codex-hook.sh CONTEXT               | TRIAL_AGENT_BASE             | Codex only: cmem'"'"'s hook on Codex in a real turn under a person'"'"'s sign-in (A6)
codex | check-codex-pod.sh                        |                              | Codex only: the pod'"'"'s side of the sign-in against a stand-in for the proxy and the plan'"'"'s host
codex | check-codex-sandbox.sh CONTEXT            | TRIAL_AGENT_BASE             | Codex only: whether Codex'"'"'s own sandbox starts in a pod as the platform makes it (ADR 0149)
codex | check-tier-split.sh CONTEXT               | TRIAL_AGENT_BASE             | Codex only: both harnesses in one trial, sharing new tasks by rule
codex | check-fallback.sh CONTEXT                 | TRIAL_AGENT_BASE             | Codex only: the fallback by rule moves work from the first harness to Codex and needs both in one trial (TRIAL_HARNESS=codex), as the part across of check-session-life.sh does (C8)
claude | check-account.sh CONTEXT                 | TRIAL_AGENT_BASE             | the choice between several accounts of one provider; one Codex account at first, and the column is owed when a second is added
claude | check-switch.sh CONTEXT                  |                              | the choice between several accounts of one provider; one Codex account at first, and the column is owed when a second is added
claude | check-binding.sh CONTEXT                 |                              | sessions bound to accounts rest on several accounts and on the first API'"'"'s prompt cache and extra usage
claude | check-proof.sh CONTEXT                   | TRIAL_AGENT_BASE             | it forges the standing for sessions bound to accounts; its case of a pod naming another pod'"'"'s session is tried for Codex in check-trial-proxy.sh
claude | check-compact.sh CONTEXT                 | TRIAL_AGENT_BASE             | it tries the typed /compact that moves a session between accounts; compaction as such is counted in check-session-life.sh
claude | check-model-switch.sh CONTEXT            | TRIAL_AGENT_BASE             | a harness that changes its model by itself; Codex is not known to, and the model that answered is recorded by the meter (check-trial-proxy.sh)
claude | check-routine-tools.sh                  |                              | a restricted routine'"'"'s MCP definitions loaded as they are asked for is the first harness'"'"'s ToolSearch; Codex has no such tool, and what its servers'"'"' definitions cost is not yet measured
claude | check-harness-vetting.sh CONTEXT         | TRIAL_AGENT_BASE             | it vets new releases of the first harness, which the warm job builds from the vendor'"'"'s installer; Codex is a pinned release (codex-release)
claude bench | bench-stream.sh smoke exploitable_poker none |                | its pilot was inconclusive; it is not carried to a second harness
once  | check-egress-certs.sh                     |                              |
once  | check-ingress.sh OWNER NAMESPACE          | PARITY_OWNER_CONTEXT PARITY_NAMESPACE |
once  | check-kept-credential.sh CONTEXT          | TRIAL_AGENT_BASE             |
once  | check-sandbox-makers.sh CONTEXT SANDBOX   |                              |
once  | check-sandbox-volumes.sh CONTEXT SANDBOX  |                              |
once  | check-tool-cache.sh CONTEXT SANDBOX       | TOOL_CACHE_IMAGE             |
once  | check-trial-cleanup.sh                    |                              |
once  | check-triggers.sh CONTEXT                 |                              |
once  | check-tier-harness.sh CONTEXT             | TRIAL_AGENT_BASE             |
'
# scripts/test.sh gives a matrix and checks of its own.
checks="${PARITY_CHECKS:-scripts}"
matrix="${PARITY_MATRIX:+$(cat "$PARITY_MATRIX")}"
matrix="${matrix:-$matrix_default}"
timeout_each="${PARITY_TIMEOUT:-90m}"

trim() { local s="$1"; s="${s#"${s%%[![:space:]]*}"}"; printf '%s' "${s%"${s##*[![:space:]]}"}"; }

kinds=() commands=() needs=() whys=()
while IFS= read -r line; do
    [ -n "$(trim "$line")" ] || continue
    IFS='|' read -r k c n w <<<"$line"
    k="$(trim "$k")" c="$(trim "$c")"
    if [ -n "${PARITY_ONLY:-}" ]; then
        script="${c%% *}"
        case " $PARITY_ONLY " in *" $script "* | *" $c "*) ;; *) continue ;; esac
    fi
    kinds+=("$k") commands+=("$c") needs+=("$(trim "$n")") whys+=("$(trim "$w")")
done <<<"$matrix"
[ ${#commands[@]} -gt 0 ] || die "no row of the matrix is asked for (PARITY_ONLY=${PARITY_ONLY:-})"
[ -z "$keep" ] || [ ${#commands[@]} = 1 ] || die "--keep is for one row alone (PARITY_ONLY): each check's trial is the next one's otherwise"
if [ -n "$list" ]; then
    for i in "${!commands[@]}"; do printf '%s\t%s\n' "${kinds[$i]}" "${commands[$i]}"; done
    exit 0
fi

out="${PARITY_OUT:-.local/parity/$(date -u +%Y%m%dT%H%M%SZ)}"
mkdir -p "$out"
trial_name=""
trial_up=""
trial_down() {
    trial_up=""
    [ -z "$keep" ] || return 0
    "$checks/trial.sh" "$context" down >/dev/null 2>&1 || echo "check-parity: the trial $trial_name was not taken down; scripts/trial.sh $context list says what is left" >&2
}
# The runner's own trial: never one of the name a caller works in.
trial_named() {
    [ -z "$trial_name" ] || return 0
    local base="${TRIAL_NAME:-}"
    [ -n "$base" ] || base="$(env -u TRIAL_NAME "$checks/trial.sh" "$context" name)" || die "scripts/trial.sh $context name said no name; set TRIAL_NAME"
    export TRIAL_NAME="$base-p"
    trial_name="$(env "$checks/trial.sh" "$context" name)" || die "scripts/trial.sh $context name said no name for $TRIAL_NAME"
}
trap '[ -z "$trial_up" ] || trial_down; exit 130' INT TERM

# The command line of row I, its words put in.
argv_of() {
    local c="${commands[$1]}"
    c="${c//CONTEXT/$context}"
    c="${c//OWNER/${PARITY_OWNER_CONTEXT:-}}"
    c="${c//SANDBOX/${TRIAL_NAMESPACE:-}}"
    c="${c//NAMESPACE/${PARITY_NAMESPACE:-}}"
    printf '%s' "$c"
}
# Its name in the table and of its files: the command without its placeholders.
row_name() { local c="${commands[$1]}" w; for w in CONTEXT OWNER SANDBOX NAMESPACE; do c="${c// $w/}"; done; printf '%s' "$c"; }
slug_of() { row_name "$1" | tr -cs 'A-Za-z0-9.-' '-' | sed 's/-*$//'; }
on_cluster() { case "${commands[$1]}" in *CONTEXT*) return 0 ;; esac; return 1; }

# States and parts, by row and harness.
declare -A state reason parts
# A report's parts, one a line: STATE<TAB>NAME (WHY).
parts_of() {
    awk -F '\t' '$1 == "part" {print $2 "\t" $3 ($4 != "" ? " (" $4 ")" : "")} $1 == "not yet" && $2 != "" {print "not yet\t" $2}' "$1"
}
note() { printf '%-9s %s\n' "$1" "$2" >&2; }

run_cell() {  # ROW HARNESS (empty: the check tries no harness)
    local i="$1" h="$2" key="$1/${2:-once}" dir slug log report argv=() code=0 need missing="" started before
    dir="$out/${h:-once}" slug="$(slug_of "$i")"
    mkdir -p "$dir"
    log="$dir/$slug.log" report="$dir/$slug.report"
    : > "$report"
    read -r -a argv <<<"$(argv_of "$i")"
    local env=(PARITY_REPORT="$report")
    [ -z "$h" ] || env+=(HARNESS="$h")

    # Asked first: which harnesses its side is built for.
    env "${env[@]}" PARITY_PROBE=1 "$checks/${argv[0]}" "${argv[@]:1}" > "$log" 2>&1 < /dev/null || code=$?
    if [ "$code" != 0 ]; then
        if [ "$code" = 3 ] && grep -q '^not yet	' "$report"; then
            state[$key]="not yet"
            parts[$key]="$(parts_of "$report")"
        elif [ "$code" = 4 ]; then
            state[$key]="n/a" reason[$key]="$(sed -n 's/^n\/a	//p' "$report" | head -1)"
        else
            state[$key]="fail" reason[$key]="it did not say which harnesses it is built for (exit $code): $log"
        fi
        note "${state[$key]}" "${argv[0]} ${h:-}"
        return 0
    fi
    if ! grep -q '^built	' "$report"; then
        state[$key]="fail" reason[$key]="it did not say which harnesses it is built for: $log"
        note fail "${argv[0]} ${h:-}"
        return 0
    fi
    for need in ${needs[$i]}; do [ -n "${!need:-}" ] || missing="$missing $need"; done
    if [ -n "$missing" ]; then
        state[$key]="skipped" reason[$key]="needs$missing"
        note skipped "${argv[0]} ${h:-}: needs$missing"
        return 0
    fi
    case " ${kinds[$i]} " in *" bench "*)
        if [ -z "$bench" ]; then
            state[$key]="skipped" reason[$key]="a benchmark: --bench runs it"
            note skipped "${argv[0]} ${h:-}: --bench runs it"
            return 0
        fi
        ;;
    esac
    ! on_cluster "$i" || trial_named
    [ "${argv[0]}" != consolidate.sh ] || env+=(CMEM_URL="${PARITY_CMEM_URL:-}" CMEM_DREAMER_TOKEN="${PARITY_CMEM_DREAMER_TOKEN:-}")
    started=$(date +%s)
    echo "check-parity: ${h:-once}: $(argv_of "$i") ($log)" >&2
    : > "$report"
    code=0
    before="$(sed -n 's/^before: //p' <<<"${whys[$i]}")"
    ! on_cluster "$i" || trial_up=1
    if [ -n "$before" ]; then
        before="${before//CONTEXT/$context}"
        env "${env[@]}" TRIAL_HARNESS="${h:-claude}" timeout -k 1m "$timeout_each" bash -c "$before" > "$log" 2>&1 < /dev/null || code=$?
        [ "$code" = 0 ] || { state[$key]="fail" reason[$key]="what it is given first failed (exit $code): $log"; trial_down; note fail "${argv[0]} ${h:-}"; return 0; }
    fi
    env "${env[@]}" timeout -k 1m "$timeout_each" "$checks/${argv[0]}" "${argv[@]:1}" >> "$log" 2>&1 < /dev/null || code=$?
    ! on_cluster "$i" || trial_down
    local took=$(( $(date +%s) - started ))
    local p_bad p_pass
    parts[$key]="$(parts_of "$report")"
    p_bad="$(awk -F '\t' '($1 == "part" && ($2 == "fail" || $2 == "not yet")) || $1 == "not yet" {print "x"; exit}' "$report")"
    p_pass="$(awk -F '\t' '$1 == "part" && $2 == "pass" {print "x"; exit}' "$report")"
    if [ "$code" = 0 ] && grep -q '^skipped	' "$report"; then
        state[$key]="skipped" reason[$key]="$(sed -n 's/^skipped	//p' "$report" | head -1)"
    elif [ "$code" = 0 ]; then
        if [ -n "$p_bad" ]; then state[$key]="part"; else state[$key]="pass"; fi
    elif [ "$code" = 3 ] && grep -q -e '^not yet	' -e '^part	not yet	' "$report"; then
        if [ -n "$p_pass" ]; then state[$key]="part"; else state[$key]="not yet"; fi
    elif [ "$code" = 3 ]; then
        state[$key]="inconclusive" reason[$key]="$log"
    elif [ "$code" = 124 ] || [ "$code" = 137 ]; then
        state[$key]="fail" reason[$key]="it ran past $timeout_each: $log"
    else
        state[$key]="fail" reason[$key]="exit $code: $log"
    fi
    note "${state[$key]}" "${argv[0]} ${h:-} (${took}s)"
}

has_harness() { local h; for h in "${harnesses[@]}"; do [ "$h" = "$1" ] || continue; return 0; done; return 1; }

for i in "${!commands[@]}"; do
    case "${kinds[$i]%% *}" in
    once)
        has_harness claude || { state[$i/once]="not run" reason[$i/once]="run once, with claude or both"; continue; }
        run_cell "$i" ""
        ;;
    both)
        for h in "${harnesses[@]}"; do run_cell "$i" "$h"; done
        ;;
    claude | codex)
        for h in "${harnesses[@]}"; do
            if [ "$h" = "${kinds[$i]%% *}" ]; then run_cell "$i" "$h"; else state[$i/$h]="n/a" reason[$i/$h]="${whys[$i]}"; fi
        done
        ;;
    *) die "the matrix has a row of no kind it knows: ${kinds[$i]} | ${commands[$i]}" ;;
    esac
done

# The table.
width=12
for i in "${!commands[@]}"; do n="$(row_name "$i")"; [ ${#n} -le $width ] || width=${#n}; done
[ $width -le 70 ] || width=70
printf '\n%-*s' "$width" "check"; for h in "${harnesses[@]}"; do printf '  %-14s' "$h"; done; printf '\n'
declare -A count
bad="" notyet="" skips=""
tally() {
    count[$1]=$(( ${count[$1]:-0} + 1 ))
    case "$1" in fail) bad="a check failed" ;; inconclusive) bad="${bad:-a check was inconclusive}" ;; "not yet" | part) notyet=1 ;; skipped) skips=1 ;; esac
}
nas=() skipped_rows=() onces=()
for i in "${!commands[@]}"; do
    [ "${kinds[$i]%% *}" != once ] || { onces+=("$i"); continue; }
    printf '%-*s' "$width" "$(row_name "$i")"
    for h in "${harnesses[@]}"; do
        printf '  %-14s' "${state[$i/$h]}"
        tally "${state[$i/$h]}"
        case "${state[$i/$h]}" in
        n/a) nas+=("$(row_name "$i") on $h: ${reason[$i/$h]}") ;;
        skipped) skipped_rows+=("$(row_name "$i") on $h: ${reason[$i/$h]}") ;;
        fail | inconclusive) skipped_rows+=("$(row_name "$i") on $h: ${state[$i/$h]}, ${reason[$i/$h]}") ;;
        esac
    done
    printf '\n'
    for h in "${harnesses[@]}"; do
        [ -n "${parts[$i/$h]:-}" ] || continue
        while IFS='	' read -r s p; do
            printf '    %s: %-8s %s\n' "$h" "$s" "$p"
            case "$s" in fail) bad="${bad:-a part failed}" ;; "not yet") notyet=1 ;; esac
        done <<<"${parts[$i/$h]}"
    done
done
if [ ${#onces[@]} -gt 0 ]; then
    printf '\nno harness and no provider, run once:\n'
    for i in "${onces[@]}"; do
        printf '%-*s  %s%s\n' "$width" "$(row_name "$i")" "${state[$i/once]}" "${reason[$i/once]:+ (${reason[$i/once]})}"
        [ "${state[$i/once]}" = "not run" ] || tally "${state[$i/once]}"
    done
fi
if [ ${#nas[@]} -gt 0 ]; then
    printf '\nn/a, as ADR 0148 gives it:\n'
    printf '  %s\n' "${nas[@]}"
fi
if [ ${#skipped_rows[@]} -gt 0 ]; then
    printf '\nnot passed, and why:\n'
    printf '  %s\n' "${skipped_rows[@]}"
fi
summary=""
for s in pass fail inconclusive "not yet" part n/a skipped; do
    [ -z "${count[$s]:-}" ] || summary="$summary, ${count[$s]} $s"
done
printf '\n%s: %s; the checks'"'"' output is in %s\n' "$which" "${summary#, }" "$out"
if [ -n "$bad" ]; then
    echo "check-parity: it does not end well: $bad"
    exit 1
elif [ -n "$notyet" ]; then
    echo "check-parity: it does not end well: something is not yet"
    exit 3
elif [ -n "$skips" ] && [ -n "$strict" ]; then
    echo "check-parity: it does not end well: --strict, and something was skipped"
    exit 1
fi
[ -z "$skips" ] || echo "check-parity: it ends well for what it ran; something was skipped, and with --strict that fails"
[ -n "$skips" ] || echo "check-parity: it ends well"
