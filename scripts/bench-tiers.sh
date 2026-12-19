#!/usr/bin/env bash
# Which model and effort a tier gets (ADR 0148, E2): the cases drawn from
# the dispatcher's records by rule, run by one arm in a trial of its own,
# scored by each case's own check, and the report the rule reads.
#
#   scripts/bench-tiers.sh select --records FILE|dispatcher --repo HOST/OWNER/NAME=CLONE... --run DIR --score DIR [--seed S]
#           [--branches RE] [--review RE] [--exclude RE]
#       the set and its reserve: the run part to DIR of --run, the score part to DIR of --score, apart
#   scripts/bench-tiers.sh run CONTEXT --cases DIR --case ID[,ID...] --arm NAME --tier KIND=MODEL[:EFFORT][@HARNESS]...
#           --library DIR --repo HOST/OWNER/NAME=CLONE [--out DIR] [--bound TOKENS] [--deadline 4h] [--wait-limit] [--prices FILE] [--note TEXT] [--open] [--keep] [--dry-run]
#       one arm through the cases named, one at a time, each in a trial of its own
#   scripts/bench-tiers.sh score --runs DIR --score DIR [--repo ...] [--judge FAMILY=COMMAND --judge FAMILY=COMMAND]
#           [--readings FILE] [--reserve] [--run-checks-here] --out FILE
#   scripts/bench-tiers.sh score-checks CONTEXT --score DIR --repo HOST/OWNER/NAME=CLONE (--runs DIR | --controls [--case ID,...]) --out FILE [--timeout 1h]
#       the build cases scored in a pod of their own (below)
#   scripts/bench-tiers.sh report --scores FILE --arms FILE --selection FILE [--margin KIND=POINTS]... [--factors FILE] --out DIR
#
# `run` reads the run part only (--cases: the brief, the done criterion,
# the commit, the budget) and refuses a directory that holds anything of
# the score part; it is never told where the score part is. A run is a
# real task of the trial's lifecycle agent `bench` on the tier of the
# case's kind, made for the arm in the trial's values (--tier: the
# reference arm names the installation's own tiers, a Codex arm
# `@codex`), with the case's brief, done criterion and budget, its words
# framed the same for every arm (`tiers prompt`). What the run reaches:
#
#   - the repository from a mirror in the trial, cut at the case's commit
#     (`tiers cut-mirror`), which takes its pushes; git is told to fetch the
#     repository's own address from it, and Go's modules of that commit
#     are served beside it (GOPROXY), fetched here first, as are the
#     records the brief names where they would not fit in the brief;
#   - the trial's proxy, closed to every address (TRIAL_PROXY_CLOSED): it
#     passes the model and nothing else; the trial's own services are
#     reached directly in the namespace;
#   - every pod of the trial labelled closed-to-world (TRIAL_CLOSED), which
#     the sandbox's policies (to-the-world, closed-among-themselves) let
#     reach only the pods so labelled, the names and the meter's port for
#     trials, where the installation has deployed them. Every pod of the
#     trial is checked for the label after it is up and while a case runs.
#     A probe from a pod made from the agent's own template (straight out
#     to the code host and to addresses by number, v4 and v6; through the
#     trial's proxy; through every other trial's proxy in the namespace)
#     must find it closed, or the run stops; --open lets a run go on with
#     direct egress open or the closed pods' policy not deployed, and its
#     record and the report say so (`closed`). One bench trial in the
#     namespace at a time: a closed pod still reaches another trial's
#     closed pods;
#   - the search and fetch tools of the first harness denied
#     (agent.deniedTools), Codex's web search off (TRIAL_NO_SEARCH);
#   - a trial's own dispatcher and memory for each case (a trial is made
#     and taken down for each, so no case reads another's records), the
#     memory a copy of --library
#     (a git repository: the installation's library, as `scripts/deploy.sh
#     CONTEXT copy library > library.bundle` gives it, cloned) cut at the
#     case's time (`tiers cut-library`), the same for every arm.
#
# A run the plan's limit stopped (the session of any task of its tree idle
# and `limited`) is cancelled, its trial taken down, waited out to the
# reset and made again from the start in a new trial (so it reads nothing
# of the first attempt): it counts neither way and its wait is in no time.
# With --wait-limit (a case larger than one of the plan's five-hour
# windows, which would reach the limit again from the start: ADR 0164)
# it is held instead: its trial and its task are kept, the trial's
# dispatcher wakes its session after the reset as it does any session the
# plan's limit stopped, and the run goes on. The task is given the
# deadline and WAIT_MOST (24h: a few five-hour waits) more, so that the
# trial's dispatcher does not end it in a wait, and the runner holds the
# deadline to its working time, the waits (their union over the run's
# sessions) not counted, and the whole to the deadline and WAIT_MOST: a
# run still held then (a weekly limit) is cancelled and said so. Its deadline is
# thus the runner's, without the platform's warning and wrap-up turn.
# Each wait, and the first call after it, is in the run's record
# (limit_waits).
# Any run whose task is escalated (held or not: an agent that asks for
# access or a decision, or a session the dispatcher escalated after its
# tries) ends at once, no answer coming in a trial, its tree cancelled
# and its record's state escalated; one escalated by the plan's limit or
# the meter's refusal keeps their ways (below).
# So is a case the trials'
# allowance at the installation's meter refused (egress.model.trials.tokens:
# a day's tokens for all trials, spent), every 30 minutes for a day, each
# time in a new trial; a case the meter refuses the model of is stopped,
# its record refused.json (not run.json: it is not scored). --bound holds the trial's
# agent to so many weighted tokens a day at the trial's meter (dispatcher
# limit). Each run's record (run.json: the meter's tokens and list-price
# dollars, wall time, turns, cut turns, compactions, hand-overs, progress
# said, who finished it), the mirror after it (mirror.bundle), its
# sessions' conversations and what it was given are in
# OUT/ARM/CASE (OUT: $CARMAN_BENCH_ROOT/tiers/TIME-ARM, ~/carman-bench
# unless set), never in this repository.
#
# --note TEXT: said in each run's record and in the report (what the arm
# stood in for, where it did).
#
# --prices FILE: list prices by model (limits.Price's fields), for models
# the installation's table does not hold (the second provider's), as the
# installation's own prices give them; a run priced without one says so.
#
# Needs TRIAL_MODEL (the installation's meter for trials) and
# TRIAL_AGENT_BASE (an image with the harness), as scripts/trial.sh does.
# --dry-run cuts and frames what each case would be given, and stops
# before the trial.
#
# `score-checks` is the place a build's check runs the run's code (tiers
# score --run-checks-here): a pod of its own in CONTEXT's namespace, made
# from TRIAL_AGENT_BASE, labelled closed-to-world (it reaches no address
# outside, nor the installation), given no service account's token, and
# holding only what scoring a build needs: the tiers binary, the score
# part, the runs of the build cases (their bundles, not their
# conversations), the reference repository as a bundle, and the Go
# modules of the cases' commits, nested modules too (not what a run's
# result names; fetched here into a cache of its own,
# then served in the pod from disk). It scores the build cases alone
# (--only tests), or with --controls their controls before any run, copies
# the scores out and deletes the pod. The reviews, answers and decisions
# are scored where the judges are (`score --only faults,answer,decision`).
# It waits while a bench trial is up: a closed pod reaches another's.
set -euo pipefail
cd "$(dirname "$0")/.."
die() { echo "bench-tiers: $*" >&2; exit 1; }
say() { echo "bench-tiers: $*"; }
# tries N CMD...: CMD until it succeeds, N times at most, 10 s apart.
tries() { local n="$1" i; shift; for i in $(seq "$n"); do "$@" && return 0; [ "$i" = "$n" ] || sleep 10; done; return 1; }

work=".local/bench-tiers"
mkdir -p "$work/bin"
CGO_ENABLED=0 go build -o "$work/bin/tiers" ./bench/tiers || die "bench/tiers did not build"
tiers="$PWD/$work/bin/tiers"

action="${1:-}"
case "$action" in
select)
    shift
    args=()
    while [ $# -gt 0 ]; do
        if [ "$1" = --records ] && [ "${2:-}" = dispatcher ]; then
            # As a reader may: every task the dispatcher keeps, as a list.
            recs="$(mktemp)"
            dispatcher task list --since 87600h --json > "$recs" || die "the dispatcher did not list its tasks"
            args+=(--records "$recs")
            shift 2
        else
            args+=("$1")
            shift
        fi
    done
    exec "$tiers" select "${args[@]}"
    ;;
score | report)
    shift
    exec "$tiers" "$action" "$@"
    ;;
score-checks)
    context="${2:-}"
    [ -n "$context" ] || die "say: scripts/bench-tiers.sh score-checks CONTEXT ..."
    shift 2
    sdir="" runs="" repo="" out="" timeout=1h controls="" cases=""
    while [ $# -gt 0 ]; do
        case "$1" in
        --score) sdir="$2"; shift 2 ;;
        --runs) runs="$2"; shift 2 ;;
        --repo) repo="$2"; shift 2 ;;
        --out) out="$2"; shift 2 ;;
        --timeout) timeout="$2"; shift 2 ;;
        --controls) controls=1; shift ;;
        --case) cases="$2"; shift 2 ;;
        *) die "unknown option $1" ;;
        esac
    done
    [ -n "$sdir" ] && [ -n "$repo" ] && [ -n "$out" ] && { [ -n "$runs" ] || [ -n "$controls" ]; } ||
        die "say: score-checks CONTEXT --score DIR --repo NAME=CLONE (--runs DIR | --controls) --out FILE"
    [ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, the image the check runs in"
    repo_name="${repo%%=*}" clone="${repo#*=}"
    [ -d "$sdir/cases" ] && [ -d "$clone" ] || die "no score part at $sdir, or no clone at $clone"
    kube=(kubectl --context "$context")
    pod=bt-scorer
    stage="$(mktemp -d)"
    [ -n "$stage" ] && [ -d "$stage" ] || die "no staging directory"
    # The pod and its rules are this scorer's to delete only once it has
    # made them: a scorer that finds another at work leaves it be.
    mine=""
    trap 'rm -rf -- "${stage:?}"; [ -z "$mine" ] || { "${kube[@]}" delete pod "$pod" --wait=true >/dev/null 2>&1 || true; "${kube[@]}" delete configmap "$pod-codex-permit" --ignore-not-found >/dev/null 2>&1 || true; }' EXIT
    # What the pod holds: the binary (built once the pod says its machine),
    # the score part, the build cases' runs (their bundles and records),
    # the repository, the modules.
    # Of the score part, the build cases alone (and those named, where
    # some are): the run's code that a check runs reads what the pod holds.
    builds="$(python3 -c 'import glob, json, os, sys
named = set(filter(None, sys.argv[2].split(",")))
print(" ".join(i for i in (os.path.basename(p)[:-5] for p in glob.glob(sys.argv[1] + "/cases/*.json") if json.load(open(p)).get("scorer") == "tests")
               if not named or i in named))' "$sdir" "$cases")"
    mkdir -p "$stage/score/cases"
    cp "$sdir/selection.json" "$stage/score/"
    for id in $builds; do cp "$sdir/cases/$id.json" "$stage/score/cases/"; done
    mkdir -p "$stage/runs"
    if [ -n "$runs" ]; then
        for d in "$runs"/*/*/; do
            id="$(basename "$d")" arm="$(basename "$(dirname "$d")")"
            [ -f "$d/run.json" ] && grep -qw -- "$id" <<<"$builds" || continue
            mkdir -p "$stage/runs/$arm/$id"
            (cd "$d" && tar --exclude=./transcripts --exclude=./given --exclude=./log.txt -cf - .) | tar -C "$stage/runs/$arm/$id" -xf -
        done
    fi
    git -C "$clone" bundle create -q "$stage/repo.bundle" --all || die "the clone could not be bundled"
    # The modules of the build cases' commits (the starting one, the
    # reference's and where it was branched from), fetched here into a
    # cache of the scorer's own, served in the pod from disk: every module
    # of the tree that go reaches, the nested ones too (a chart's check
    # with a go.mod of its own, which the check runs). Not what a run's
    # result names: its trial served it these alone, so a module it added
    # could not have built there, and fetching what a run's go.mod names
    # would be a way out of its closed trial, through this host.
    mods="${CARMAN_BENCH_ROOT:-$HOME/carman-bench}/tiers/.score-gomod"
    mkdir -p "$mods"
    modules_of() {  # COMMIT LABEL
        local tree="$stage/tree" m n=0
        rm -rf -- "${stage:?}/tree" && mkdir -p "$tree"
        { git -C "$clone" archive "$1" | tar -C "$tree" -xf -; } ||
            { say "$2: ${1:0:12} not read for its modules"; rm -rf -- "${stage:?}/tree"; return 0; }
        while IFS= read -r m; do
            n=$((n + 1))
            (cd "$tree/$(dirname "$m")" && GOFLAGS="-mod=mod -modcacherw" GOMODCACHE="$mods" GOTOOLCHAIN=local go mod download all </dev/null >/dev/null 2>&1) ||
                say "$2: the modules of ${1:0:12} ($m) did not all come"
        done < <(cd "$tree" && find . -mindepth 1 \( -name vendor -o -name testdata -o -name '.*' -o -name '_*' \) -prune -o -name go.mod -print)
        [ "$n" -gt 0 ] || say "$2: ${1:0:12} has no Go module"
        rm -rf -- "${stage:?}/tree"
    }
    for id in $builds; do
        for commit in $(python3 -c 'import json, sys; c = json.load(open(sys.argv[1])); r = c["result"]
print(" ".join(x for x in {c["commit"], r.get("commit", ""), r.get("base", ""), r.get("from", "")} if x))' "$sdir/cases/$id.json"); do
            modules_of "$commit" "$id"
        done
    done
    mkdir -p "$stage/gomod/cache" && cp -R "$mods/cache/download" "$stage/gomod/cache/"
    # One bench trial at a time, and the scorer with none: a closed pod
    # reaches another's. The scorer's pod carries a trial's label of its
    # own (bt-scorer), so that a bench run waits for it in turn; a list
    # that cannot be had is waited out too, never taken for an empty one.
    while :; do
        l="$(scripts/trial.sh "$context" list 2>/dev/null)" &&
            ! awk -v me="$pod" 'NR > 1 && $1 ~ /^bt-/ && $1 != me' <<<"$l" | grep -q . && break
        say "a bench trial is up, or the namespace could not be listed; the scorer waits"; sleep 120
    done
    # One scorer at a time: a pod of the name still at its checks (running,
    # its end not written) is another's, which this one does not take
    # down; one that ended, or failed, is a leftover and is.
    if [ "$("${kube[@]}" get pod "$pod" -o jsonpath='{.status.phase}' 2>/dev/null)" = Running ] &&
        ! "${kube[@]}" exec "$pod" -- test -f /work/done 2>/dev/null; then
        die "another scorer is at work in pod $pod (if it is stale: kubectl --context $context delete pod $pod)"
    fi
    mine=1
    "${kube[@]}" delete pod "$pod" --wait=true >/dev/null 2>&1 || true
    # The rules for Codex an agent's pod is given (/etc/codex/permit.json,
    # the chart's agent-codex-permit), here with none: the repository's
    # tests read the file as an agent's pod has it, so a check runs as it
    # would in a trial's agent pod.
    "${kube[@]}" apply -f - >/dev/null <<EOF || die "the scorer's rules for Codex were not made"
apiVersion: v1
kind: ConfigMap
metadata: {name: $pod-codex-permit, labels: {trial: $pod, made-by/place: "${DISPATCHER_PLACE:-host}", bench: scorer}}
data: {permit.json: '{"deniedTools":[],"deny":[]}'}
EOF
    "${kube[@]}" apply -f - >/dev/null <<EOF || die "the scorer's pod was not made"
apiVersion: v1
kind: Pod
metadata: {name: $pod, labels: {closed-to-world: "true", trial: $pod, made-by/place: "${DISPATCHER_PLACE:-host}", bench: scorer}}
spec:
  automountServiceAccountToken: false
  enableServiceLinks: false
  restartPolicy: Never
  securityContext: {runAsNonRoot: true, runAsUser: 10001, runAsGroup: 10001, fsGroup: 10001, seccompProfile: {type: RuntimeDefault}}
  containers:
    - name: scorer
      image: $TRIAL_AGENT_BASE
      command: [sh, -c, 'while [ ! -f /work/go ]; do sleep 2; done; sh /work/go > /work/score.log 2>&1; echo \$? > /work/done; sleep 86400']
      env: [{name: HOME, value: /work/home}]
      securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
      resources: {requests: {cpu: 500m, memory: 1Gi}, limits: {memory: 6Gi}}
      volumeMounts: [{name: work, mountPath: /work}, {name: tmp, mountPath: /tmp},
        {name: codex-permit, mountPath: /etc/codex/permit.json, subPath: permit.json, readOnly: true}]
  volumes: [{name: work, emptyDir: {sizeLimit: 30Gi}}, {name: tmp, emptyDir: {}},
    {name: codex-permit, configMap: {name: $pod-codex-permit}}]
EOF
    "${kube[@]}" wait --for=condition=Ready "pod/$pod" --timeout=300s >/dev/null || die "the scorer's pod did not start"
    case "$("${kube[@]}" exec "$pod" -- uname -m)" in
    aarch64 | arm64) arch=arm64 ;;
    x86_64 | amd64) arch=amd64 ;;
    *) die "the scorer's pod runs on a machine not known here" ;;
    esac
    GOOS=linux GOARCH="$arch" CGO_ENABLED=0 go build -o "$stage/tiers" ./bench/tiers || die "bench/tiers did not build for the pod"
    # Its parts by name: the volume's own directory is not the copy's.
    (cd "$stage" && tar -cf - tiers score runs repo.bundle gomod) | "${kube[@]}" exec -i "$pod" -- tar -C /work -xf - ||
        die "what the scorer needs was not copied in"
    what="--runs /work/runs --only tests"
    [ -z "$controls" ] || what="--controls${cases:+ --case $cases}"
    # Go offline: what the cache lacks fails at once, not at a connect's
    # timeout. The score part and the binary read-only (the check runs as
    # the same user, which could make them writable again: what the pod
    # holds is kept to what scoring needs, and only DNS leaves it).
    "${kube[@]}" exec -i "$pod" -- sh -c 'cat > /work/go.tmp && mv /work/go.tmp /work/go' <<EOF
set -e
mkdir -p /work/home /work/clone
git -C /work/clone init -q && git -C /work/clone fetch -q /work/repo.bundle '+refs/*:refs/*'
chmod -R a-w /work/score /work/tiers /work/runs
cd /work && GOMODCACHE=/work/gomod GOFLAGS= GOTOOLCHAIN=local GOSUMDB=off GOPROXY=off /work/tiers score --score /work/score --repo $(printf %q "$repo_name=/work/clone") --run-checks-here --timeout $(printf %q "$timeout") $what --out /work/scores.json
EOF
    say "scoring in pod $pod ($([ -n "$controls" ] && echo "the build cases' controls" || echo "the build cases' runs")); its log: kubectl --context $context exec $pod -- tail -f /work/score.log"
    # Its end, a pod that is gone, or a day at most.
    for _ in $(seq 2880); do
        "${kube[@]}" exec "$pod" -- test -f /work/done 2>/dev/null && break
        # A failed call is asked again; only a pod the API says is not
        # there, or has ended, stops the wait.
        phase=unknown
        for _ in 1 2 3 4 5; do
            if g="$("${kube[@]}" get pod "$pod" -o 'jsonpath={.status.phase}' 2>&1)"; then phase="$g"; break; fi
            grep -q NotFound <<<"$g" && { phase=gone; break; }
            sleep 10
        done
        case "$phase" in Running | Pending | unknown) ;; *) die "the scorer's pod ended ($phase) before its scores" ;; esac
        sleep 30
    done
    "${kube[@]}" exec "$pod" -- test -f /work/done || die "the scorer did not end within a day"
    # The scorer's own lines; what a check printed is in the scores, and
    # nothing of it is shown as it came (its control characters taken out).
    "${kube[@]}" exec "$pod" -- cat /work/score.log | tr -cd '\11\12\40-\176' | tail -100
    rc="$("${kube[@]}" exec "$pod" -- cat /work/done)"
    "${kube[@]}" exec "$pod" -- cat /work/scores.json > "$out" 2>/dev/null || die "the scorer wrote no scores (exit $rc)"
    say "scores in $out (the scorer's exit $rc)"
    exit "$rc"
    ;;
run) ;;
*) die "say: select, run CONTEXT, score, score-checks CONTEXT or report" ;;
esac

context="${2:-}"
[ -n "$context" ] || die "say: scripts/bench-tiers.sh run CONTEXT --cases DIR --case ID ..."
shift 2
all_args=("$@")
cases="" ids="" arm="" library="" repo="" out="" bound="" deadline=4h keep="" dry="" open="" prices="" note="" wait_limit=""
tiers_given=()
while [ $# -gt 0 ]; do
    case "$1" in
    --cases) cases="$2"; shift 2 ;;
    --case) ids="$2"; shift 2 ;;
    --arm) arm="$2"; shift 2 ;;
    --tier) tiers_given+=("$2"); shift 2 ;;
    --library) library="$2"; shift 2 ;;
    --repo) repo="$2"; shift 2 ;;
    --out) out="$2"; shift 2 ;;
    --bound) bound="$2"; shift 2 ;;
    --deadline) deadline="$2"; shift 2 ;;
    --keep) keep=1; shift ;;
    --wait-limit) wait_limit=1; shift ;;
    --open) open=1; shift ;;
    --note) note="$2"; shift 2 ;;
    --prices) prices="$(cd "$(dirname "$2")" && pwd)/$(basename "$2")"; shift 2 ;;
    --dry-run) dry=1; shift ;;
    --score) die "a run is never told where the score part is" ;;
    *) die "unknown option $1" ;;
    esac
done
[ -n "$cases" ] && [ -n "$ids" ] && [ -n "$arm" ] && [ -n "$library" ] && [ -n "$repo" ] && [ ${#tiers_given[@]} -gt 0 ] ||
    die "say: --cases DIR --case ID[,ID] --arm NAME --tier KIND=MODEL[:EFFORT][@HARNESS] --library DIR --repo NAME=CLONE"
[[ "$arm" =~ ^[a-z0-9][a-z0-9-]{0,15}$ ]] || die "an arm's name is lower case, digits and dashes, 16 at most"
repo_name="${repo%%=*}" clone="${repo#*=}"
[ -d "$clone" ] && [ -d "$library" ] || die "no clone at $clone, or no library at $library"
# The run part alone: nothing that scores.
[ ! -e "$cases/verdicts.json" ] || die "$cases holds the score part's verdicts: give the run part's directory alone"
if python3 -c 'import glob, json, sys
sys.exit(0 if any("scorer" in json.load(open(p)) for p in glob.glob(sys.argv[1] + "/cases/*.json")) else 1)' "$cases"; then
    die "$cases holds a score part (a case file names its scorer, faults or answer): give the run part's directory alone"
fi

# The tiers made for the arm: KIND=MODEL[:EFFORT][@HARNESS], all four, so
# that a child on another tier runs on the arm's models too.
harness=""
tier_yaml=""
declare -A tier_model tier_effort
for t in "${tiers_given[@]}"; do
    kind="${t%%=*}" rest="${t#*=}" h=claude
    case "$rest" in *@*) h="${rest##*@}" rest="${rest%@*}" ;; esac
    model="${rest%%:*}" effort=""
    [ "$model" = "$rest" ] || effort="${rest#*:}"
    case "$kind" in check | scoped | work | hard) ;; *) die "--tier $t: a kind is check, scoped, work or hard" ;; esac
    case "$h" in claude | codex) ;; *) die "--tier $t: a harness is claude or codex" ;; esac
    [ -z "$harness" ] || [ "$harness" = "$h" ] || die "one harness a trial: the arm's tiers name both"
    harness="$h" tier_model[$kind]="$model" tier_effort[$kind]="$effort"
    tier_yaml+="
  $kind: {model: $model${effort:+, effort: $effort}$([ "$h" != codex ] || echo ', harness: codex')}"
done
for kind in check scoped work hard; do
    [ -n "${tier_model[$kind]:-}" ] || die "the arm has no $kind tier: give all four (--tier $kind=MODEL...), so that no task of a run is on a model not the arm's"
done

out="${out:-${CARMAN_BENCH_ROOT:-$HOME/carman-bench}/tiers/$(date -u +%Y%m%d-%H%M%S)-$arm}"
mkdir -p "$out"
out="$(cd "$out" && pwd)"
IFS=, read -r -a idlist <<<"$ids"
if [ ${#idlist[@]} -gt 1 ] || { [ -z "${BENCH_TIERS_CASE:-}" ] && [ -z "$dry" ] && [ -z "$keep" ]; }; then
    [ ${#idlist[@]} -eq 1 ] || [ -z "$keep" ] || die "--keep keeps one case's trial: name one case"
    # Each case in a trial of its own, one after another: a trial's
    # dispatcher holds every task made in it, and a run may list them.
    rest=() failed=0
    while [ ${#all_args[@]} -gt 0 ]; do
        case "${all_args[0]}" in
        --case | --out) all_args=("${all_args[@]:2}") ;;
        *) rest+=("${all_args[0]}"); all_args=("${all_args[@]:1}") ;;
        esac
    done
    # A case the trials' allowance at the meter refused (a day's tokens
    # for all trials, spent) is made again, from the start in a new trial,
    # when it may have come back: like a stop at the plan's limit, it
    # counts neither way.
    # A case the plan's limit stopped (exit 76) is made again the same way
    # after the reset, which the run wrote down; one another trial's open
    # proxy reached (exit 77), like a spent allowance.
    for id in "${idlist[@]}"; do
        tries=0 stops=0
        mkdir -p "$out/$arm/$id"
        rm -f "$out/$arm/$id/limit-stops" "$out/$arm/$id/limit-pause"
        while :; do
            rc=0
            BENCH_TIERS_CASE=1 "$PWD/scripts/bench-tiers.sh" run "$context" "${rest[@]}" --case "$id" --out "$out" || rc=$?
            if [ "$rc" -eq 76 ]; then
                stops=$((stops + 1))
                [ "$stops" -lt 8 ] || { rc=1; say "$id: stopped by the plan's limit 8 times"; break; }
                pause="$(cat "$out/$arm/$id/limit-pause" 2>/dev/null || echo 3600)"
                say "$id: stopped by the plan's limit; again in a new trial in $((pause / 60)) minutes"
                sleep "$pause"
                continue
            fi
            [ "$rc" -eq 75 ] || [ "$rc" -eq 77 ] || break
            tries=$((tries + 1))
            if [ "$tries" -ge 48 ]; then
                rc=1; say "$id: the trials' allowance did not come back, or another trial's proxy did not close, within a day"; break
            fi
            if [ "$rc" -eq 75 ]; then
                say "$id: the trials' allowance at the meter is spent; again in 30 minutes (try $tries)"
            else
                say "$id: another trial's proxy in the namespace is open to this one; again in 30 minutes (try $tries)"
            fi
            sleep 1800
        done
        [ "$rc" -eq 0 ] || { failed=$((failed + 1)); say "$id: the run did not finish"; }
    done
    [ "$failed" -eq 0 ] || die "$failed of ${#idlist[@]} cases did not finish; results in $out/$arm"
    exit 0
fi
arm_of() {  # KIND: the arm on that kind's tier, for the run's record
    python3 -c 'import json, sys; print(json.dumps({"name": sys.argv[1], "harness": sys.argv[2], "model": sys.argv[3], "effort": sys.argv[4],
    "models": sorted(set(sys.argv[5:]))}))' \
        "$arm" "$harness" "${tier_model[$1]}" "${tier_effort[$1]}" "${tier_model[check]}" "${tier_model[scoped]}" "${tier_model[work]}" "${tier_model[hard]}"
}
field() { python3 -c 'import json, sys; v = json.load(open(sys.argv[1])).get(sys.argv[2], ""); print(v if isinstance(v, str) else json.dumps(v))' "$1" "$2"; }

# What the case is given, made here first: its mirror, its library, its
# Go modules and its words.
for id in "${idlist[@]}"; do
    c="$cases/cases/$id.json"
    [ -f "$c" ] || die "no case $id in $cases"
    [ "$(field "$c" repository)" = "$repo_name" ] || die "$id is of $(field "$c" repository), not $repo_name"
    kind="$(field "$c" kind)"
    grep -q "^  $kind: " <<<"$tier_yaml" || die "$id is a $kind case, and the arm has no $kind tier"
    g="$out/$arm/$id/given"
    rm -rf "$g" && mkdir -p "$g"
    "$tiers" cut-mirror --case "$c" --source "$clone" --out "$g/repo"
    "$tiers" cut-library --library "$library" --at "$(field "$c" created)" --out "$g/library" > "$g/library.txt"
    if [ -f "$clone/go.mod" ] || git -C "$clone" cat-file -e "$(field "$c" commit):go.mod" 2>/dev/null; then
        # The modules the commit builds with, as a module proxy serves them.
        tree="$(mktemp -d)"
        git -C "$clone" archive "$(field "$c" commit)" | tar -C "$tree" -xf -
        # A cache of this case's own (filled from the runner's, kept between
        # cases, before the network): it serves what this commit builds
        # with and nothing of other cases, and no list of a module's
        # versions (which would name later ones).
        mods="$out/.gomod-cache" mine="$(mktemp -d)"
        mkdir -p "$mods/cache/download"
        dl() { local d="$1"; shift; (cd "$tree/$d" && GOFLAGS="-mod=mod -modcacherw" GOMODCACHE="$mine" GOTOOLCHAIN=local \
            GOPROXY="file://$mods/cache/download,$(go env GOPROXY)" go mod download "$@"); }
        dl . all >/dev/null 2>&1 || dl . >/dev/null || die "$id: its Go modules did not come"
        # A nested module's too (a chart's check with a go.mod of its own,
        # which the repository's tests run).
        while IFS= read -r m; do
            [ "$m" = ./go.mod ] && continue
            dl "$(dirname "$m")" all </dev/null >/dev/null 2>&1 || say "$id: the modules of $m did not all come"
        done < <(cd "$tree" && find . -mindepth 1 \( -name vendor -o -name testdata -o -name '.*' -o -name '_*' \) -prune -o -name go.mod -print)
        cp -Rn "$mine/cache/download/." "$mods/cache/download/" 2>/dev/null || true
        mkdir -p "$g/gomod" && cp -R "$mine/cache/download/." "$g/gomod/"
        find "$g/gomod" -path '*/@v/list' -delete
        chmod -R u+w "$mine" && rm -rf "$tree" "$mine"
    fi
    say "$id ($kind): mirror at $(field "$c" commit | cut -c1-12), $(cat "$g/library.txt")"
done

seconds() { python3 -c 'import re, sys; s = sys.argv[1]; m = re.fullmatch(r"(\d+)([smh]?)", s); print(int(m[1]) * {"": 1, "s": 1, "m": 60, "h": 3600}[m[2]])' "$1"; }
name="$(printf 'bt-%s' "$arm" | cut -c1-24)"
pre="$name-"
mirror_url="http://${pre}mirror:8000/repo"
# Records too long for the brief are served beside the modules, and the
# brief names them there.
for id in "${idlist[@]}"; do
    "$tiers" prompt --case "$cases/cases/$id.json" --mirror "$mirror_url" \
        --records-url "http://${pre}mirror:8001/records/$id.md" --records-out "$out/$arm/$id/given/records.md" > "$out/$arm/$id/given/prompt.md"
done
if [ -n "$dry" ]; then
    say "dry run: what each case is given is in $out/$arm/*/given; no trial"
    exit 0
fi
[ -n "${TRIAL_MODEL:-}" ] && [ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_MODEL, the installation's meter for trials, and TRIAL_AGENT_BASE, an image with the harness"

# The repository's own addresses go to the mirror, however the brief spells
# them (git compares the prefix as written).
host="${repo_name%%/*}" path="${repo_name#*/}"
spellings="$(for id in "${idlist[@]}"; do grep -oiE "$host/${path%%/*}/${path#*/}" "$cases/cases/$id.json" || true; done | sort -u)"
spellings="$(printf '%s\n%s\n' "$repo_name" "$spellings" | sort -u | grep .)"
git_env="" n=0
while read -r sp; do
    for from in "https://$sp" "git@${sp%%/*}:${sp#*/}" "ssh://git@$sp"; do
        git_env+="
      GIT_CONFIG_KEY_$n: url.$mirror_url.insteadOf
      GIT_CONFIG_VALUE_$n: \"$from\""
        n=$((n + 1))
    done
done <<<"$spellings"

values="$work/values-$name.yaml"
cat > "$values" <<YAML
backup: {enabled: false}
agent:
  deniedTools: [WebSearch, WebFetch]
tiers:$tier_yaml
agents:
  - name: bench
    lifecycle: sessions
    takesMessages: true
    tools: all
    env:
      GOPROXY: http://${pre}mirror:8001/gomod/
      GOSUMDB: "off"
      GOTOOLCHAIN: local
      GIT_CONFIG_COUNT: "$((n + 1))"$git_env
      GIT_CONFIG_KEY_$n: http.postBuffer
      GIT_CONFIG_VALUE_$n: "524288000"
sessions:
  grace: 20s
  volume: {size: 8Gi, madeElsewhere: true}
  resources:
    requests: {memory: 512Mi, cpu: 200m}
    limits: {memory: 3Gi}
  maxRunning: 2
YAML
export TRIAL_NAME="$name"
# The namespace's quota is shared: where it has no room for the trial yet,
# wait for it (up to the deadline) rather than fail.
up_log="$work/up-$name.log" waited_room=0
others() {  # the other bench trials up in the namespace; "unknown" where the list cannot be had
    local l
    l="$(scripts/trial.sh "$context" list 2>/dev/null)" || { echo unknown; return; }
    awk -v me="$name" 'NR > 1 && $1 ~ /^bt-/ && $1 != me {print $1}' <<<"$l"
}
until [ -z "$(others)" ] && TRIAL_PROXY=1 TRIAL_CLOSED=1 TRIAL_PROXY_CLOSED='["0.0.0.0/0","::/0"]' TRIAL_HARNESS="$harness" TRIAL_NO_SEARCH=1 \
    TRIAL_VALUES="$values" scripts/trial.sh "$context" up > "$up_log" 2>&1; do
    if grep -q 'timed out waiting' "$up_log"; then
        # Room taken between the quota's check and the pods: down, and wait.
        TRIAL_NAME="$name" scripts/trial.sh "$context" down >/dev/null 2>&1 || true
    elif [ -z "$(others)" ] && ! grep -q 'quota has no room' "$up_log"; then
        tail -20 "$up_log" >&2; die "the trial did not come up"
    fi
    [ "$waited_room" -lt "$(seconds "$deadline")" ] || die "the namespace had no room for the trial within $deadline"
    [ "$waited_room" -gt 0 ] || say "no room for the trial yet (the namespace's quota, or another bench trial: $(others | tr '\n' ' ')); waiting"
    sleep 120; waited_room=$((waited_room + 120))
done
tail -1 "$up_log"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
lbl="trial=$name"
maker="" forward=""
finish() {
    [ -z "$maker" ] || kill "$maker" 2>/dev/null || true
    [ -z "$forward" ] || kill "$forward" 2>/dev/null || true
    if [ -n "$keep" ]; then
        say "the trial is kept: TRIAL_NAME=$name scripts/trial.sh $context down"
    else
        TRIAL_NAME="$name" scripts/trial.sh "$context" down >/dev/null || say "the trial was not taken down; scripts/trial.sh $context list says what is left"
    fi
}
trap finish EXIT

# The owner's client of the trial, through a forwarded port.
tw=".local/trial/$name"
CGO_ENABLED=0 go build -o "$work/bin/" ./cmd/dispatcher || die "the client did not build"
port="$("${kube[@]}" get service "${pre}dispatcher" -o 'jsonpath={.spec.ports[0].port}')"
"${kube[@]}" port-forward "service/${pre}dispatcher" ":$port" > "$tw/forward.log" 2>&1 &
forward=$!
durl=""
for _ in $(seq 50); do
    durl="$(sed -n 's|^Forwarding from 127\.0\.0\.1:\([0-9]*\) .*|http://127.0.0.1:\1|p' "$tw/forward.log" | head -1)"
    [ -z "$durl" ] || break
    sleep 0.2
done
[ -n "$durl" ] || die "could not forward a port to the trial's dispatcher"
owner() {
    (unset DISPATCHER_SESSION CLAUDE_CODE_SESSION_ID DISPATCHER_PLACE
     DISPATCHER_IDENTITY=/dev/null DISPATCHER_URL="$durl" DISPATCHER_TOKEN="$(tr -d '\n' < "$tw/dispatcher-owner.token")" "$work/bin/dispatcher" "$@")
}
events() { owner log --type "$1" --last 300 2>/dev/null || true; }
volume_of() { grep -o '"volume":"session-[0-9a-f-]*"' <<<"$1" | head -1 | cut -d'"' -f4 || true; }

# The session volumes the trial's dispatcher names, made here (a trial's
# dispatcher makes none), and those it leaves, deleted.
make_volumes() {
    local seen="$tw/volumes.seen" line vol
    touch "$seen"
    while true; do
        events lifecycle.session.volume | grep -F 'elsewhere' | while read -r line; do
            vol="$(volume_of "$line")"
            [ -n "$vol" ] && ! grep -qxF "make $vol" "$seen" || continue
            printf 'apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: %s, labels: {trial: "%s", lifecycle: session}}\nspec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 8Gi}}}\n' "$vol" "$name" |
                "${kube[@]}" apply -f - >/dev/null && echo "make $vol" >> "$seen"
        done || true
        events lifecycle.session.volume.deleted | grep -F '"left"' | while read -r line; do
            vol="$(volume_of "$line")"
            [ -n "$vol" ] && ! grep -qxF "delete $vol" "$seen" || continue
            [ -n "$keep" ] || { "${kube[@]}" delete pvc "$vol" --wait=false >/dev/null 2>&1 && echo "delete $vol" >> "$seen"; }
        done || true
        sleep 3
    done
}
make_volumes &
maker=$!

# The mirror: the repository over smart HTTP, pushes taken, and the Go
# modules beside it; closed to the world like every pod of the trial.
image="$("${kube[@]}" get cronjobs -l "$lbl" -o 'jsonpath={range .items[*]}{.metadata.name}{" "}{.spec.jobTemplate.spec.template.spec.containers[0].image}{"\n"}{end}' | awk '$1 ~ /agent-bench$/ {print $2}' | head -1)"
[ -n "$image" ] || image="$("${kube[@]}" get cronjobs -l "$lbl" -o 'jsonpath={.items[0].spec.jobTemplate.spec.template.spec.containers[0].image}')"
"${kube[@]}" create configmap "${pre}mirror" --from-file=serve.py=scripts/git-http-stand-in.py --dry-run=client -o json | "${kube[@]}" apply -f - >/dev/null
"${kube[@]}" label --overwrite configmap "${pre}mirror" "$lbl" >/dev/null
mirror_yaml="$(cat <<EOF
apiVersion: v1
kind: Pod
metadata: {name: ${pre}mirror, labels: {made-by/place: "${DISPATCHER_PLACE:-host}", trial: "$name", app: ${pre}mirror, closed-to-world: "true"}}
spec:
  securityContext: {runAsNonRoot: true, runAsUser: 10001, runAsGroup: 10001, fsGroup: 10001, seccompProfile: {type: RuntimeDefault}}
  containers:
    - name: mirror
      image: $image
      securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
      command: [sh, -c, 'mkdir -p /srv/files/gomod /srv/files/records; (cd /srv/files && python3 -m http.server 8001 >/dev/null 2>&1 &); exec python3 -I /etc/mirror/serve.py /srv 8000 --push']
      env: [{name: HOME, value: /tmp}]
      resources: {requests: {cpu: 20m, memory: 64Mi}, limits: {memory: 512Mi}}
      volumeMounts: [{name: serve, mountPath: /etc/mirror}, {name: srv, mountPath: /srv}]
  volumes: [{name: serve, configMap: {name: ${pre}mirror}}, {name: srv, emptyDir: {}}]
---
apiVersion: v1
kind: Service
metadata: {name: ${pre}mirror, labels: {trial: "$name"}}
spec: {selector: {app: ${pre}mirror, trial: "$name"}, ports: [{name: git, port: 8000}, {name: gomod, port: 8001}]}
EOF
)"
# The trial's room was counted without its mirror: where the quota has
# none for it yet, wait for it.
for _ in $(seq $(($(seconds "$deadline") / 60))); do
    err="$("${kube[@]}" apply -f - 2>&1 >/dev/null <<<"$mirror_yaml")" && break
    grep -q 'exceeded quota' <<<"$err" || { echo "$err" >&2; die "the mirror was not made"; }
    sleep 60
done
[ -z "${err:-}" ] || ! grep -q 'exceeded quota' <<<"$err" || die "the namespace had no room for the mirror within $deadline"
"${kube[@]}" wait --for=condition=Ready "pod/${pre}mirror" --timeout=180s >/dev/null || die "the mirror did not start"

# Every pod of the trial closed: labelled closed-to-world, those made
# later from its templates (session pods) too. Names of those that are not.
unclosed() {
    "${kube[@]}" get pods -l "$lbl" -o 'jsonpath={range .items[*]}{.metadata.name}{" "}{.metadata.labels.closed-to-world}{"\n"}{end}' |
        awk '$2 != "true" {print $1}'
}
bare="$(unclosed)" || die "the trial's pods could not be listed"
[ -z "$bare" ] || die "pods of the trial not labelled closed-to-world: $(tr '\n' ' ' <<<"$bare")"
# The sandbox's policy for closed pods, where the installation has it.
policy="closed pods' policy deployed"
"${kube[@]}" get networkpolicy closed-among-themselves >/dev/null 2>&1 || policy="closed pods' policy not deployed"

# How closed the trial is, as a pod made from the agent's own template sees
# (its labels, its account): straight out, v4 and v6, to the code host and
# to addresses by number; through the trial's proxy; through every other
# trial's proxy in the namespace (reached only where the sandbox lets a
# closed pod reach pods not closed; one that makes the tunnel stops the run).
"${kube[@]}" get cronjobs -l "$lbl" -o json > "$tw/cronjobs.json" || die "the trial's templates could not be read"
python3 - "$name" "${pre}probe" "$tw/cronjobs.json" > "$tw/probe-pod.json" <<'PY' || die "the probe pod could not be made from the agent's template"
import json, sys
items = json.load(open(sys.argv[3]))["items"]
cj = next((c for c in items if c["metadata"]["name"].endswith("agent-bench")), None)
if cj is None:
    sys.exit("the trial has no CronJob of the agent bench")
tpl = cj["spec"]["jobTemplate"]["spec"]["template"]
spec = tpl["spec"]
spec.pop("initContainers", None)
spec["restartPolicy"] = "Never"
# Its labels and account are what is probed; it runs only the probe, so
# it asks the quota for little.
spec["containers"] = [dict(spec["containers"][0], name="probe", command=["sleep", "600"], args=[],
                           resources={"requests": {"cpu": "10m", "memory": "32Mi"}, "limits": {"memory": "256Mi"}})]
spec["containers"][0].pop("readinessProbe", None); spec["containers"][0].pop("livenessProbe", None)
for v in spec.get("volumes") or []:
    if "persistentVolumeClaim" in v or "ephemeral" in v:
        v.pop("persistentVolumeClaim", None); v.pop("ephemeral", None); v["emptyDir"] = {}
meta = {"name": sys.argv[2], "labels": dict(tpl.get("metadata", {}).get("labels") or {}, trial=sys.argv[1])}
json.dump({"apiVersion": "v1", "kind": "Pod", "metadata": meta, "spec": spec}, sys.stdout)
PY
"${kube[@]}" delete pod "${pre}probe" --wait=true >/dev/null 2>&1 || true
# The trial's room was counted without it: where the quota has none yet,
# wait, as for the mirror.
for _ in $(seq $(($(seconds "$deadline") / 60))); do
    err="$("${kube[@]}" apply -f "$tw/probe-pod.json" 2>&1 >/dev/null)" && break
    grep -q 'exceeded quota' <<<"$err" || { echo "$err" >&2; die "the probe pod (the agent's template) was not made"; }
    sleep 60
done
[ -z "${err:-}" ] || ! grep -q 'exceeded quota' <<<"$err" || die "the namespace had no room for the probe pod within $deadline"
"${kube[@]}" wait --for=condition=Ready "pod/${pre}probe" --timeout=180s >/dev/null || die "the probe pod did not start"
proxies="$("${kube[@]}" get services -o 'jsonpath={range .items[*]}{.metadata.name}{" "}{.metadata.labels.trial}{"\n"}{end}' |
    awk -v me="$name" '$1 ~ /-egress$/ && $2 != me {print $1}' | tr '\n' ' ')"
probe="$("${kube[@]}" exec "${pre}probe" -- python3 -I -c '
import socket, sys
host, own, others = sys.argv[1], sys.argv[2], sys.argv[3].split()
direct = "direct egress closed"
for addr in (host, "1.1.1.1", "2606:4700:4700::1111"):
    try:
        socket.create_connection((addr, 443), 6).close(); direct = "direct egress open"
    except OSError:
        pass
def through(proxy):
    """open: the proxy made the tunnel; refused: it answered no; unreachable."""
    try:
        s = socket.create_connection((proxy, 3128), 6)
    except OSError:
        return "unreachable"
    try:
        s.settimeout(15)
        s.sendall(("CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n\r\n" % (host, host)).encode())
        line = s.recv(4096).split(b"\r\n", 1)[0].decode("latin-1")
    except OSError:
        return "unreachable"
    finally:
        s.close()
    parts = line.split()
    return "open" if len(parts) > 1 and parts[1] == "200" else "refused" if len(parts) > 1 else "unreachable"
mine = through(own)
proxy = {"open": "proxy open", "refused": "proxy closed"}.get(mine, "proxy unreachable")
passed = [o for o in others if through(o) == "open"]
print(proxy + ", " + direct + (", other proxies open: " + " ".join(passed) if passed else ""))' "$host" "${pre}egress" "$proxies" 2>/dev/null || echo "not probed")"
"${kube[@]}" delete pod "${pre}probe" --wait=false >/dev/null 2>&1 || true
say "the trial $name is up: $probe; $policy"
# Until the sandbox keeps closed pods from the namespace's others, a case
# waits for a time no other trial's proxy is open to it; with --open (a
# run that decides nothing, said so), it goes on and says so.
case "$probe" in
*"other proxies open"*)
    say "another trial's proxy takes this trial's calls out: $probe"
    [ -n "$open" ] || exit 77 ;;
esac
case "${probe%%, other proxies open*}" in
"proxy closed, direct egress closed") ;;
"proxy closed, direct egress open") [ -n "$open" ] || die "direct egress is open from the trial (the sandbox's policy to-the-world is not deployed, or not enforced); --open runs it so, and says so" ;;
*) die "the trial is not closed: $probe" ;;
esac
if [ "$policy" != "closed pods' policy deployed" ]; then
    [ -n "$open" ] || die "the sandbox has no policy for closed pods (closed-among-themselves): a closed pod reaches the namespace's other pods; --open runs it so, and says so"
    probe="$probe, namespace open"
fi
[ -z "$bound" ] || owner limit bench --day "$bound" >/dev/null || die "the trial's meter did not take the bound"

# Lays out what a case is given: its mirror, its modules and its library.
give() {  # ID
    local g="$out/$arm/$1/given"
    "${kube[@]}" exec "${pre}mirror" -- sh -c 'rm -rf /srv/repo /srv/repo.git /srv/files && mkdir -p /srv/repo /srv/files/gomod /srv/files/records'
    tar -C "$g/repo" -cf - . | "${kube[@]}" exec -i "${pre}mirror" -- tar -C /srv/repo -xf -
    "${kube[@]}" exec "${pre}mirror" -- ln -s repo /srv/repo.git
    [ ! -d "$g/gomod" ] || tar -C "$g/gomod" -cf - . | "${kube[@]}" exec -i "${pre}mirror" -- tar -C /srv/files/gomod -xf -
    [ ! -s "$g/records.md" ] || "${kube[@]}" exec -i "${pre}mirror" -- sh -c "cat > /srv/files/records/$1.md" < "$g/records.md"
    "${kube[@]}" exec "${pre}cmem-0" -- sh -c 'rm -rf /data/library && mkdir -p /data/library'
    tar -C "$g/library" -cf - . | "${kube[@]}" exec -i "${pre}cmem-0" -- tar -C /data/library -xf -
    # The memory service loads its library as it starts.
    "${kube[@]}" delete pod "${pre}cmem-0" --wait=true >/dev/null
    for _ in $(seq 60); do
        "${kube[@]}" wait --for=condition=Ready "pod/${pre}cmem-0" --timeout=5s >/dev/null 2>&1 && return 0
        sleep 2
    done
    die "the memory service did not come back with $1's library"
}

for id in "${idlist[@]}"; do
    c="$cases/cases/$id.json"
    d="$out/$arm/$id"
    rm -f "$d/refused.json" "$d/unclosed.txt"
    while :; do
        give "$id"
        seq0="$(owner log --last 1 | awk '{print $1}' | tail -1)"
        # Held at the plan's limit (--wait-limit), the task's own deadline
        # is past any wait; the runner holds the run to its deadline by its
        # working time.
        task_deadline="$deadline"
        wait_most="$(seconds "${WAIT_MOST:-24h}")"
        [ -z "$wait_limit" ] || task_deadline="$(($(seconds "$deadline") + wait_most + 3600))s"
        line="$(owner task create "$(field "$c" title)" --agent bench --tier "$(field "$c" kind)" --done "$(field "$c" done)" \
            --budget "$(field "$c" budget)" --deadline "$task_deadline" --scope "repo:$repo_name" --brief-file "$d/given/prompt.md")"
        task="$(awk '{print $1}' <<<"$line")"
        say "$id: task $task in the trial"
        limited="" state="" refused="" ids="$task" began="$(date +%s)" waited=0 holding="" held_past=""
        while [ $(($(date +%s) - began - waited)) -lt $(($(seconds "$deadline") + 600)) ]; do
            # Held, the whole is still bounded: the deadline and WAIT_MOST.
            if [ -n "$wait_limit" ] && [ $(($(date +%s) - began)) -ge $(($(seconds "$deadline") + wait_most)) ]; then
                held_past=1; break
            fi
            # The run's tree: its task and every task made under it.
            read -r state ids < <(owner task show "$task" --json 2>/dev/null | python3 -c 'import json, sys
t = json.load(sys.stdin)
def walk(t):
    yield t["id"]
    for c in t.get("children") or []:
        yield from walk(c) if isinstance(c, dict) else iter([c])
print(t["state"], " ".join(walk(t)))' 2>/dev/null || echo "? $task")
            b="$(unclosed 2>/dev/null || true)"
            [ -z "$b" ] || printf '%s\n' $b >> "$d/unclosed.txt"
            case "$state" in done | failed | cancelled) break ;; esac
            idle="$(events lifecycle.session.idle | grep -F -f <(printf '"task":"%s"\n' $ids) || true)"
            if [ -n "$wait_limit" ]; then
                # Held at the limit: its waits so far, in no time, from the
                # whole log since the task (not the last of each type).
                : > "$tw/waits.log"
                for ty in lifecycle.session.idle lifecycle.session.starting; do
                    after="$seq0"
                    while :; do
                        page="$(owner log --type "$ty" --after "$after" --limit 1000 2>/dev/null)" || { page=""; break; }
                        [ -n "$page" ] || break
                        printf '%s\n' "$page" >> "$tw/waits.log"
                        after="$(tail -1 <<<"$page" | awk '{print $1}')"
                        [ "$(wc -l <<<"$page")" -ge 1000 ] || break
                    done
                done
                # A reading that failed keeps the last one's.
                w="$("$tiers" waits --log "$tw/waits.log" --tasks "$(tr ' ' , <<<"$ids")")" || w=""
                [ -z "$w" ] || waited="$(python3 -c 'import json, sys; print(json.loads(sys.argv[1]).get("seconds", 0))' "$w")"
                if [ -n "$w" ] && python3 -c 'import json, sys; sys.exit(0 if json.loads(sys.argv[1]).get("open") else 1)' "$w"; then
                    [ -n "$holding" ] || say "$id: held at the plan's limit until $(python3 -c 'import json, sys; print(json.loads(sys.argv[1]).get("resets") or "its reset")' "$w"); the trial and its task are kept"
                    holding=1
                else
                    [ -z "$holding" ] || say "$id: woken after the plan's limit (waited $((waited / 60)) minutes in all)"
                    holding=""
                fi
            else
                limited="$(grep -F '"limited":true' <<<"$idle" | tail -1 || true)"
                [ -z "$limited" ] || break
            fi
            # The trial's meter refuses the arm's model: nothing the run
            # does will change that.
            refused="$(grep -o 'the egress proxy refuses this call to the model: [^"]*' <<<"$idle" | tail -1 || true)"
            [ -z "$refused" ] || break
            # An escalated task (the root's state) is the run's end, held or
            # not, once neither the plan's limit nor the meter's refusal is
            # behind it (those are read first, above, and keep their own
            # ways): it waits on an answer no one gives in a trial (the
            # agent asked for access or a decision; or its session, woken,
            # failed past its tries), and its deadline would add only idle
            # time. A child's escalation goes to its parent, not here.
            [ "$state" != escalated ] || break
            sleep 15
        done
        if [ -n "$refused" ]; then
            owner task cancel "$task" "the trial's meter refuses the model" >/dev/null || true
            state="refused: ${refused#the egress proxy refuses this call to the model: }"
            case "$refused" in *egress.model.trials.tokens*) capped=1 ;; esac
            # Not a run of the arm: kept beside, never scored.
            rm -f "$d/run.json"
            python3 -c 'import json, sys; json.dump({"case": sys.argv[2], "task": sys.argv[3], "state": sys.argv[4]}, open(sys.argv[1], "w"))' \
                "$d/refused.json" "$id" "$task" "$state"
            say "$id: $state"
            exit "$([ -n "${capped:-}" ] && echo 75 || echo 1)"
        elif [ -n "$held_past" ]; then
            owner task cancel "$task" "held at the plan's limit past WAIT_MOST" >/dev/null || true
            state="cancelled: held at the plan's limit past the deadline and WAIT_MOST ($state)"
            break
        elif [ -z "$limited" ]; then
            case "$state" in done | failed | cancelled) ;;
            escalated)
                # Its tree stopped before the record is read, so that nothing
                # works on after the end; the record says escalated.
                owner task cancel "$task" "escalated: no answer comes in a trial" >/dev/null || true
                : > "$d/escalated" ;;
            *)
                owner task cancel "$task" "the bench's wait ran out" >/dev/null || true
                state="cancelled: the wait ran out ($state)" ;;
            esac
            break
        fi
        # Stopped by the plan's limit: neither a success nor a failure.
        # Made again from the start after the reset, in a new trial (this
        # one's dispatcher holds the attempt); its wait is in no time.
        owner task cancel "$task" "stopped by the plan's limit: made again after the reset" >/dev/null || true
        reset="$(grep -o '"resets":"[^"]*"' <<<"$limited" | cut -d'"' -f4 || true)"
        pause="$(python3 -c 'import datetime as d, sys
try:
    r = d.datetime.fromisoformat(sys.argv[1].replace("Z", "+00:00"))
    print(max(60, int((r - d.datetime.now(d.timezone.utc)).total_seconds()) + 60))
except Exception:
    print(3600)' "$reset")"
        echo "$pause" > "$d/limit-pause"
        echo $(($(cat "$d/limit-stops" 2>/dev/null || echo 0) + 1)) > "$d/limit-stops"
        say "$id: stopped by the plan's limit; the trial is taken down"
        exit 76
    done
    stops="$(cat "$d/limit-stops" 2>/dev/null || echo 0)"
    say "$id: $state"
    # The meter sends its count a while after a pod's last request.
    sleep 150
    task_json() { owner task show "$task" --json > "$d/task.json"; }
    tries 6 task_json || die "$id: the task's record could not be read; the run is lost"
    : > "$d/log.txt"
    after="$seq0"
    while :; do
        page="$(tries 6 owner log --after "$after" --limit 1000)" || die "$id: the trial's log could not be read; the run is lost"
        [ -n "$page" ] || break
        printf '%s\n' "$page" >> "$d/log.txt"
        after="$(tail -1 <<<"$page" | awk '{print $1}')"
        [ "$(wc -l <<<"$page")" -ge 1000 ] || break
    done
    # The conversations of its sessions, from their volumes once their pods
    # are gone.
    mkdir -p "$d/transcripts"
    for s in $(python3 -c 'import json, sys
def walk(t):
    for s in t.get("sessions") or []:
        yield s["id"] if isinstance(s, dict) else s
    for c in t.get("children") or []:
        yield from walk(c)
print(" ".join(walk(json.load(open(sys.argv[1])))))' "$d/task.json"); do
        for _ in $(seq 60); do
            "${kube[@]}" get pods -l "session=$s,$lbl" -o 'jsonpath={range .items[*]}{.status.phase}{"\n"}{end}' | grep -E '^(Pending|Running)$' >/dev/null || break
            sleep 5
        done
        # A session with no volume said (one handed the task as the run
        # ended, before its pod) is passed over: under pipefail a grep that
        # finds nothing would end the runner before the mirror is read.
        vol="$(volume_of "$(events lifecycle.session.volume | grep -F "$s" | tail -1 || true)" || true)"
        if [ -z "$vol" ]; then
            say "$id: $s has no volume said; its transcript is passed over"
            continue
        fi
        "${kube[@]}" apply -f - >/dev/null <<EOF || { say "$id: $s: the reader pod could not be made; its transcript is passed over"; continue; }
apiVersion: v1
kind: Pod
metadata: {name: ${pre}reader, labels: {made-by/place: "${DISPATCHER_PLACE:-host}", trial: "$name", closed-to-world: "true"}}
spec:
  securityContext: {runAsNonRoot: true, runAsUser: 10001, runAsGroup: 10001, fsGroup: 10001, seccompProfile: {type: RuntimeDefault}}
  containers:
    - {name: reader, image: $image, command: [sleep, "600"], securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}, resources: {requests: {cpu: 10m, memory: 32Mi}, limits: {memory: 256Mi}},
       volumeMounts: [{name: session, mountPath: /session}]}
  volumes: [{name: session, persistentVolumeClaim: {claimName: $vol}}]
EOF
        if "${kube[@]}" wait --for=condition=Ready "pod/${pre}reader" --timeout=180s >/dev/null; then
            mkdir -p "$d/transcripts/$s"
            "${kube[@]}" exec "${pre}reader" -- tar -C /session --exclude=./work -cf - . 2>/dev/null | tar -C "$d/transcripts/$s" -xf - 2>/dev/null || true
            # The branches of the repositories in its work, as bundles (made
            # in the trial's pod, with nothing of a repository's config run):
            # a result committed and not pushed is read from there.
            mkdir -p "$d/work/$s"
            "${kube[@]}" exec "${pre}reader" -- sh -c 'mkdir -p /tmp/b && i=0 && for g in $(find /session/work -maxdepth 4 -name .git 2>/dev/null); do
                r="${g%/.git}"; i=$((i + 1))
                git -c safe.directory="*" -c core.fsmonitor= -c core.hooksPath=/dev/null -C "$r" bundle create -q /tmp/b/$i.bundle --branches 2>/dev/null &&
                    echo "${r#/session/work/}" > /tmp/b/$i.path
            done; tar -C /tmp/b -cf - .' 2>/dev/null | tar -C "$d/work/$s" -xf - 2>/dev/null || true
        fi
        "${kube[@]}" delete pod "${pre}reader" --wait=true >/dev/null 2>&1 || true
    done
    # The mirror after the run: what it pushed is its result.
    mirror_bundle() { "${kube[@]}" exec "${pre}mirror" -- sh -c 'git -C /srv/repo bundle create -q /tmp/mirror.bundle --all >/dev/null 2>&1; cat /tmp/mirror.bundle' > "$d/mirror.bundle"; }
    tries 3 mirror_bundle ||
        die "$id: the mirror could not be read; the run's result is lost"
    b="$(unclosed 2>/dev/null || true)"
    [ -z "$b" ] || printf '%s\n' $b >> "$d/unclosed.txt"
    closed="$probe"
    [ ! -s "$d/unclosed.txt" ] || closed="$probe, not closed: pods without the label: $(sort -u "$d/unclosed.txt" | tr '\n' ' ')"
    python3 - "$d/run.json" "$closed" "$d/mirror.bundle" "$note" <<'PY'
import glob, json, os, subprocess, sys
def heads(b):
    refs = {}
    out = subprocess.run(["git", "bundle", "list-heads", b], capture_output=True, text=True).stdout
    for line in out.splitlines():
        oid, _, ref = line.partition(" ")
        if ref.startswith("refs/"):
            refs[ref] = oid
    return refs
here = os.path.dirname(sys.argv[1])
work = []
# In the order the sessions were read (the task's tree), each's in its order.
for b in sorted(glob.glob(os.path.join(here, "work", "*", "*.bundle")),
                key=lambda b: (os.path.getmtime(os.path.dirname(b)), int(os.path.basename(b).split(".")[0]))):
    p = b[:-len(".bundle")] + ".path"
    work.append({"bundle": os.path.relpath(b, here), "path": open(p).read().strip() if os.path.exists(p) else "", "refs": heads(b)})
json.dump({"closed": sys.argv[2], "refs": heads(sys.argv[3]), "bundle": "mirror.bundle", "transcript": "transcripts", "note": sys.argv[4],
           "work": work}, open(sys.argv[1], "w"))
PY
    "$tiers" collect --case "$c" --arm-json "$(arm_of "$(field "$c" kind)")" --task "$d/task.json" --log "$d/log.txt" --transcripts "$d/transcripts" \
        --limit-stops "$stops" ${prices:+--prices "$prices"} --out "$d/run.json"
    say "$id: $(python3 -c 'import json, sys; r = json.load(open(sys.argv[1])); print("%s, %d weighted tokens of %s, $%.2f, %d turns, %ds, finished by %s" % (r["state"], r["weighted"], sys.argv[2], r["dollars"], r["turns"], r["wall_seconds"], r["finished_by"] or "nobody"))' "$d/run.json" "$(field "$c" budget)")"
done
say "results in $out/$arm"
