#!/usr/bin/env bash
# Which model and effort a tier gets (ADR 0148, E2): the cases drawn from
# the dispatcher's records by rule, run by one arm in a trial of its own,
# scored by each case's own check, and the report the rule reads.
#
#   scripts/bench-tiers.sh select --records FILE|dispatcher --repo HOST/OWNER/NAME=CLONE... --run DIR --score DIR [--seed S]
#       the set and its reserve: the run part to DIR of --run, the score part to DIR of --score, apart
#   scripts/bench-tiers.sh run CONTEXT --cases DIR --case ID[,ID...] --arm NAME --tier KIND=MODEL[:EFFORT][@HARNESS]...
#           --library DIR --repo HOST/OWNER/NAME=CLONE [--out DIR] [--bound TOKENS] [--deadline 4h] [--prices FILE] [--note TEXT] [--open] [--keep] [--dry-run]
#       one arm through the cases named, one at a time, each in a trial of its own
#   scripts/bench-tiers.sh score --runs DIR --score DIR [--repo ...] [--judge FAMILY=COMMAND --judge FAMILY=COMMAND]
#           [--readings FILE] --out FILE
#   scripts/bench-tiers.sh report --scores FILE --arms FILE [--margin KIND=POINTS]... [--factors FILE] --out DIR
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
#     are served beside it (GOPROXY), fetched here first;
#   - the trial's proxy, closed to every address (TRIAL_PROXY_CLOSED): it
#     passes the model and nothing else; the trial's own services are
#     reached directly in the namespace;
#   - every pod of the trial labelled closed-to-world (TRIAL_CLOSED), which
#     the sandbox's policy to-the-world lets out to nothing directly, where
#     the installation has deployed it. A probe from the trial (straight
#     out to the code host and to an address by number, and through the
#     proxy) must find it closed, or the run stops; --open lets a run go on
#     with direct egress open, and its record and the report say so
#     (`closed`). One bench trial in the namespace at a time: a closed pod
#     still reaches the namespace's other pods;
#   - the search and fetch tools of the first harness denied
#     (agent.deniedTools), Codex's web search off (TRIAL_NO_SEARCH);
#   - a trial's own dispatcher and memory for each case (a trial is made
#     and taken down for each, so no case reads another's records), the
#     memory a copy of --library
#     (a git repository: the installation's library, as `scripts/deploy.sh
#     CONTEXT copy library > library.bundle` gives it, cloned) cut at the
#     case's time (`tiers cut-library`), the same for every arm.
#
# A run the plan's limit stopped (its session idle and `limited`) is
# cancelled, waited out to the reset and made again from the start: it
# counts neither way and its wait is in no time. So is a case the trials'
# allowance at the installation's meter refused (egress.model.trials.tokens:
# a day's tokens for all trials, spent), every 30 minutes for a day, each
# time in a new trial; a case the meter refuses the model of is stopped. --bound holds the trial's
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
set -euo pipefail
cd "$(dirname "$0")/.."
die() { echo "bench-tiers: $*" >&2; exit 1; }
say() { echo "bench-tiers: $*"; }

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
run) ;;
*) die "say: select, run CONTEXT, score or report" ;;
esac

context="${2:-}"
[ -n "$context" ] || die "say: scripts/bench-tiers.sh run CONTEXT --cases DIR --case ID ..."
shift 2
all_args=("$@")
cases="" ids="" arm="" library="" repo="" out="" bound="" deadline=4h keep="" dry="" open="" prices="" note=""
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

# The tiers made for the arm: KIND=MODEL[:EFFORT][@HARNESS].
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
    for id in "${idlist[@]}"; do
        tries=0
        while :; do
            rc=0
            BENCH_TIERS_CASE=1 "$PWD/scripts/bench-tiers.sh" run "$context" "${rest[@]}" --case "$id" --out "$out" || rc=$?
            [ "$rc" -eq 75 ] || break
            tries=$((tries + 1))
            if [ "$tries" -ge 48 ]; then
                rc=1; say "$id: the trials' allowance did not come back within a day"; break
            fi
            say "$id: the trials' allowance at the meter is spent; again in 30 minutes (try $tries)"
            sleep 1800
        done
        [ "$rc" -eq 0 ] || { failed=$((failed + 1)); say "$id: the run did not finish"; }
    done
    [ "$failed" -eq 0 ] || die "$failed of ${#idlist[@]} cases did not finish; results in $out/$arm"
    exit 0
fi
arm_of() {  # KIND: the arm on that kind's tier, for the run's record
    python3 -c 'import json, sys; print(json.dumps({"name": sys.argv[1], "harness": sys.argv[2], "model": sys.argv[3], "effort": sys.argv[4]}))' \
        "$arm" "$harness" "${tier_model[$1]}" "${tier_effort[$1]}"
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
        # A cache of the runner's own, kept between cases: what it serves is
        # dependencies only, of this commit and others.
        mods="$out/.gomod-cache"
        (cd "$tree" && GOFLAGS="-mod=mod -modcacherw" GOMODCACHE="$mods" GOTOOLCHAIN=local go mod download all >/dev/null 2>&1 ||
            GOFLAGS="-mod=mod -modcacherw" GOMODCACHE="$mods" GOTOOLCHAIN=local go mod download >/dev/null) || die "$id: its Go modules did not come"
        mkdir -p "$g/gomod" && cp -R "$mods/cache/download/." "$g/gomod/"
        rm -rf "$tree"
    fi
    say "$id ($kind): mirror at $(field "$c" commit | cut -c1-12), $(cat "$g/library.txt")"
done

seconds() { python3 -c 'import re, sys; s = sys.argv[1]; m = re.fullmatch(r"(\d+)([smh]?)", s); print(int(m[1]) * {"": 1, "s": 1, "m": 60, "h": 3600}[m[2]])' "$1"; }
name="$(printf 'bt-%s' "$arm" | cut -c1-24)"
pre="$name-"
mirror_url="http://${pre}mirror:8000/repo"
for id in "${idlist[@]}"; do "$tiers" prompt --case "$cases/cases/$id.json" --mirror "$mirror_url" > "$out/$arm/$id/given/prompt.md"; done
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
      GOPROXY: http://${pre}mirror:8001/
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
volume_of() { grep -o '"volume":"session-[0-9a-f-]*"' <<<"$1" | head -1 | cut -d'"' -f4; }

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
      command: [sh, -c, 'mkdir -p /srv/gomod; (cd /srv/gomod && python3 -m http.server 8001 >/dev/null 2>&1 &); exec python3 -I /etc/mirror/serve.py /srv 8000 --push']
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

# How closed the trial is, as a pod of it sees: straight out, and through
# the proxy, to the code host the repository is on.
probe="$("${kube[@]}" exec "${pre}mirror" -- python3 -I -c '
import socket, sys, urllib.request
host = sys.argv[1]
direct = "direct egress closed"
for addr in (host, "1.1.1.1"):
    try:
        socket.create_connection((addr, 443), 6).close(); direct = "direct egress open"
    except OSError:
        pass
import urllib.error
try:
    p = urllib.request.ProxyHandler({"https": sys.argv[2]})
    urllib.request.build_opener(p).open("https://" + host + "/", timeout=10); proxy = "proxy open"
except urllib.error.HTTPError:
    proxy = "proxy open"  # the host answered: the proxy let the call through
except Exception:
    proxy = "proxy closed"
print(proxy + ", " + direct)' "$host" "http://${pre}egress:3128" 2>/dev/null || echo "not probed")"
say "the trial $name is up: $probe"
case "$probe" in
"proxy closed, direct egress closed") ;;
"proxy closed, direct egress open") [ -n "$open" ] || die "direct egress is open from the trial (the sandbox's policy to-the-world is not deployed, or not enforced); --open runs it so, and says so" ;;
*) die "the trial is not closed: $probe" ;;
esac
[ -z "$bound" ] || owner limit bench --day "$bound" >/dev/null || die "the trial's meter did not take the bound"

# Lays out what a case is given: its mirror, its modules and its library.
give() {  # ID
    local g="$out/$arm/$1/given"
    "${kube[@]}" exec "${pre}mirror" -- sh -c 'rm -rf /srv/repo /srv/repo.git /srv/gomod && mkdir -p /srv/repo /srv/gomod'
    tar -C "$g/repo" -cf - . | "${kube[@]}" exec -i "${pre}mirror" -- tar -C /srv/repo -xf -
    "${kube[@]}" exec "${pre}mirror" -- ln -s repo /srv/repo.git
    [ ! -d "$g/gomod" ] || tar -C "$g/gomod" -cf - . | "${kube[@]}" exec -i "${pre}mirror" -- tar -C /srv/gomod -xf -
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
    stops=0
    while :; do
        give "$id"
        seq0="$(owner log --last 1 | awk '{print $1}' | tail -1)"
        line="$(owner task create "$(field "$c" title)" --agent bench --tier "$(field "$c" kind)" --done "$(field "$c" done)" \
            --budget "$(field "$c" budget)" --deadline "$deadline" --scope "repo:$repo_name" --brief-file "$d/given/prompt.md")"
        task="$(awk '{print $1}' <<<"$line")"
        say "$id: task $task in the trial"
        limited="" state="" refused=""
        for _ in $(seq $(($(seconds "$deadline") / 15 + 40))); do
            state="$(owner task show "$task" --json 2>/dev/null | python3 -c 'import json, sys; print(json.load(sys.stdin)["state"])' 2>/dev/null || true)"
            case "$state" in done | failed | cancelled) break ;; esac
            idle="$(events lifecycle.session.idle | grep -F "\"task\":\"$task\"" || true)"
            limited="$(grep -F '"limited":true' <<<"$idle" | tail -1 || true)"
            [ -z "$limited" ] || break
            # The trial's meter refuses the arm's model: nothing the run
            # does will change that.
            refused="$(grep -o 'the egress proxy refuses this call to the model: [^"]*' <<<"$idle" | tail -1 || true)"
            [ -z "$refused" ] || break
            sleep 15
        done
        if [ -n "$refused" ]; then
            owner task cancel "$task" "the trial's meter refuses the model" >/dev/null || true
            state="refused: ${refused#the egress proxy refuses this call to the model: }"
            case "$refused" in *egress.model.trials.tokens*) capped=1 ;; esac
            break
        elif [ -z "$limited" ]; then
            case "$state" in done | failed | cancelled) ;; *)
                owner task cancel "$task" "the bench's wait ran out" >/dev/null || true
                state="cancelled: the wait ran out ($state)" ;;
            esac
            break
        fi
        # Stopped by the plan's limit: neither a success nor a failure.
        # Made again from the start after the reset; its wait is in no time.
        owner task cancel "$task" "stopped by the plan's limit: made again after the reset" >/dev/null || true
        reset="$(grep -o '"resets":"[^"]*"' <<<"$limited" | cut -d'"' -f4 || true)"
        pause="$(python3 -c 'import datetime as d, sys
try:
    r = d.datetime.fromisoformat(sys.argv[1].replace("Z", "+00:00"))
    print(max(60, int((r - d.datetime.now(d.timezone.utc)).total_seconds()) + 60))
except Exception:
    print(3600)' "$reset")"
        stops=$((stops + 1))
        say "$id: stopped by the plan's limit; again in $((pause / 60)) minutes"
        sleep "$pause"
    done
    say "$id: $state"
    # The meter sends its count a while after a pod's last request.
    sleep 150
    owner task show "$task" --json > "$d/task.json"
    : > "$d/log.txt"
    after="$seq0"
    while :; do
        page="$(owner log --after "$after" --limit 1000)"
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
            "${kube[@]}" get pods -l "session=$s,$lbl" -o 'jsonpath={range .items[*]}{.status.phase}{"\n"}{end}' | grep -qE '^(Pending|Running)$' || break
            sleep 5
        done
        vol="$(volume_of "$(events lifecycle.session.volume | grep -F "$s" | tail -1)")"
        [ -n "$vol" ] || continue
        "${kube[@]}" apply -f - >/dev/null <<EOF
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
        fi
        "${kube[@]}" delete pod "${pre}reader" --wait=true >/dev/null 2>&1 || true
    done
    # The mirror after the run: what it pushed is its result.
    "${kube[@]}" exec "${pre}mirror" -- sh -c 'git -C /srv/repo bundle create -q /tmp/mirror.bundle --all >/dev/null 2>&1; cat /tmp/mirror.bundle' > "$d/mirror.bundle"
    python3 - "$d/run.json" "$probe" "$d/mirror.bundle" "$note" <<'PY'
import json, subprocess, sys
refs = {}
out = subprocess.run(["git", "bundle", "list-heads", sys.argv[3]], capture_output=True, text=True).stdout
for line in out.splitlines():
    oid, _, ref = line.partition(" ")
    if ref.startswith("refs/"):
        refs[ref] = oid
json.dump({"closed": sys.argv[2], "refs": refs, "bundle": "mirror.bundle", "transcript": "transcripts", "note": sys.argv[4]}, open(sys.argv[1], "w"))
PY
    "$tiers" collect --case "$c" --arm-json "$(arm_of "$(field "$c" kind)")" --task "$d/task.json" --log "$d/log.txt" --transcripts "$d/transcripts" \
        --limit-stops "$stops" ${prices:+--prices "$prices"} --out "$d/run.json"
    say "$id: $(python3 -c 'import json, sys; r = json.load(open(sys.argv[1])); print("%s, %d weighted tokens of %s, $%.2f, %d turns, %ds, finished by %s" % (r["state"], r["weighted"], sys.argv[2], r["dollars"], r["turns"], r["wall_seconds"], r["finished_by"] or "nobody"))' "$d/run.json" "$(field "$c" budget)")"
done
say "results in $out/$arm"
[ -z "${capped:-}" ] || exit 75
