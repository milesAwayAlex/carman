#!/usr/bin/env bash
# A trial installation in a namespace where whoever runs this may run
# workloads but not make accounts, roles or network policies: an agent's
# sandbox (ADR 0037). The dispatcher with its own Postgres and the memory
# service on an empty library, made from this checkout, with tokens made
# here and no credential of a real installation's (ADR 0054).
#
#   scripts/trial.sh CONTEXT up [--old-secret]   build, make the secrets, apply, wait until it answers;
#                                        --old-secret makes the dispatcher's token secret as a
#                                        build from before ADR 0051 did, for trying the move
#   scripts/trial.sh CONTEXT check       whether the memory service and the dispatcher answer,
#                                        and a task of the probe class run through the dispatcher
#   scripts/trial.sh CONTEXT deploy ...  scripts/deploy.sh against the trial (its secrets action,
#                                        its dispatch commands), with the trial's own owner token
#   scripts/trial.sh CONTEXT down [NAME] delete everything the trial made, and only that;
#                                        another's only when NAME is said
#   scripts/trial.sh CONTEXT list        which trials are up in the namespace, whose, since
#                                        when, and what of its quota each holds; and the claims
#                                        that belong to no trial that is up (a session's volume
#                                        with no trial's label, or one a trial left)
#   scripts/trial.sh CONTEXT list --claims   the names of those that nothing may still use, one a
#                                        line: none a pod that runs mounts, none an up trial may
#                                        have made, none where an installation runs
#   scripts/trial.sh CONTEXT name        this session's trial name
#   scripts/trial.sh CONTEXT allowance [claude|codex]
#                                        the models the installation's meter for trials
#                                        (TRIAL_MODEL) lets trials use, one a line, in the
#                                        order the installation lists them; with a harness,
#                                        only its provider's (claude-*, or the others for
#                                        codex), the first of which a check takes as the
#                                        cheapest. Asked from a pod of the trial's name made
#                                        from TRIAL_AGENT_BASE and gone after, by a model no
#                                        installation lists: the meter's refusal names them,
#                                        and nothing is counted or spent
#
# A check that calls the model through the meter for trials names no model
# of its own: it takes `allowance` (TRIAL_CLASSIFIER_MODEL and the checks'
# own variables say another), so that the installation's list, not a name
# written here, says which model it is (ADR 0157).
#
# TRIAL_DEFINITION=DIR, a git repository standing for an installation's
# definition: `up` puts its bundle in the trial as a deploy does, and runs a
# pod `definition-reader` that has it as an agent given it does (ADR 0056);
# `deploy definition apply ID` applies a proposal to DIR.
#
# TRIAL_TICK=1: a class tick that does nothing (true, in the dispatcher's
# image), its CronJob a suspended template on a schedule of every minute,
# which the dispatcher starts every minute as it starts a nightly job (ADR 0059).
# TRIAL_AFTER=1: two classes a minute apart, first every four minutes from
# minute 0 (its job sleeps TRIAL_AFTER_SLEEP seconds, 150 unless said, then
# exits TRIAL_AFTER_EXIT, 0 unless said) and second from minute 1, set after
# first (ADR 0062).
# TRIAL_AGENT_BASE=IMAGE and TRIAL_MODEL=URL: agents of the trial that reach
# the model (ADR 0065). IMAGE is one with
# the harness in it (the installation's warm image); this checkout's
# binaries, scripts and routines are laid over it. URL is the installation's
# meter for trials (http://egress.NAMESPACE.svc:3131, where the
# installation has egress.model.trials on): agents' pods get it as the
# model's address, a placeholder for a credential, and the label that lets
# them out to it. Without them a trial's agents have no model, as before.
#
# TRIAL_PROXY_HOSTS and TRIAL_PROXY_KEYS, with TRIAL_PROXY: hosts the trial's
# proxy holds credentials for (egress.credentials in TRIAL_VALUES) and the
# keys of those, each given a made-up value, "Bearer made-up-KEY".
# TRIAL_PROXY=1: the trial has an egress proxy and meter of its own, made from
# this checkout (ADR 0068), so that a change to
# the meter, the proxy's configuration, a budget or a credential's reload is
# tried without touching the installation's. Its agents leave through it as
# an installation's do. What the meter sends to: a stand-in for the model's
# API (`dispatcher stand-in`, made beside it: the API's shapes, no model, the
# word "ok"), with a made-up credential; or, with TRIAL_MODEL as well, the
# installation's meter for trials, so that a harness in the trial gets real
# answers, counted there as trial/NAME/proxy (the installation's meter knows
# a trial's proxy by its pod's labels trial and dispatcher-role: meter).
# TRIAL_FORWARD=1 with both: the meter sends to the stand-in, which scripts
# every session, and the stand-in sends on to TRIAL_MODEL only requests
# shaped as the harness's local auto-mode classifier's (its system prompt,
# no tools, a model of TRIAL_FORWARD_MODELS, its max_tokens at most),
# counted there as trial/NAME/classifier (ADR 0117). What bounds them is
# the installation's meter for trials. The harness picks its classifier's
# model itself (Sonnet 5 as of 2.1.323, whatever the session's model);
# the trial names it instead, to every agent as CLAUDE_CODE_AUTO_MODE_MODEL:
# TRIAL_CLASSIFIER_MODEL, or the first Claude model of `allowance` (which
# needs TRIAL_AGENT_BASE). TRIAL_FORWARD_MODELS is every Claude model of
# `allowance` unless said, and must name it. A harness that does not take
# the model named for its classifier (it refuses some, and an account's
# settings may name one above it) asks its own, which is answered where
# the trials may use it, and counted and not sent on where not: the checks
# say so. TRIAL_CLASSIFIER_MODEL without TRIAL_FORWARD names it all the
# same, for a trial on the real model whose harness may fall back to its
# local classifier.
#
# TRIAL_PROXY_CLOSED, with TRIAL_PROXY: the address ranges the trial's proxy
# takes nobody to (egress.closedTo, a JSON list; none unless said), as the
# proxy itself refuses them: a trial makes no network policy.
#
# TRIAL_HARNESS=claude|codex: the harness the trial's agents run (ADR 0148;
# claude, the first harness, unless said; a check passes on its HARNESS).
# With codex, which needs TRIAL_AGENT_BASE: the agent image gets, beside the
# first harness, the Codex CLI of the one release deploy/agent/codex-release
# names, fetched and held to the digests there, and what a run of it needs
# (deploy/codex-trial). The trial's tiers naming the harness, and the
# stand-in answering in its API's shapes, come with the slices that build
# them (ADR 0148: A1, A4). TRIAL_CODEX, which this replaces, is refused.
#
# With TRIAL_HARNESS=codex and TRIAL_PROXY, the plan's host Codex asks
# (chatgpt.com) is the trial's meter's, as an installation's is (egress.codex,
# ADR 0148, decision 3), and named in the trial's certificate: the meter
# sends it to the stand-in, which answers in the plan's backend's shapes
# and takes the meter's made-up credential, or, with TRIAL_MODEL (and not
# TRIAL_FORWARD), to the installation's meter for trials.
#
# TRIAL_CODEX_BESIDE=1, with TRIAL_AGENT_BASE: the pinned Codex and the
# image's managed layer for it (/etc/codex) laid over the agent image as
# TRIAL_HARNESS=codex lays them, the trial's agents staying on the first
# harness: for a check of what a Codex one of them starts is held to
# (scripts/check-lead-tasks.sh, part 8).
#
# TRIAL_CODEX_SIGNIN=1, with TRIAL_HARNESS=codex and TRIAL_PROXY: the trial
# of Codex under a person's plan (ADR 0147): the trial's meter sends the
# plan's host's requests to the plan's own host. The renewal `codex` beside the
# trial's proxy is given the secret TRIAL_CODEX_AUTH (codex-trial-auth
# unless said) to start from: a person's sign-in, put there by that person,
# which no agent's pod mounts. The secret is that one trial's from then on
# (the label codex-trial=NAME; `up` refuses one that is another's, and
# mounts only one it has labelled, so a sign-in put there after `up` is
# taken by the next `up`), and goes with it. Only this switch reads, labels
# or mounts the secret: a trial that is only on Codex never takes a
# sign-in. ADR 0147 records what the trial showed; scripts/check-codex.sh is
# the check of the installation's side (ADR 0148), not of a trial.
#
# TRIAL_CLOSED=1: every pod of the trial is labelled closed-to-world, which
# the sandbox's policy (to-the-world) lets reach nothing outside the cluster
# directly: with TRIAL_PROXY and TRIAL_PROXY_CLOSED='["0.0.0.0/0","::/0"]'
# the trial reaches the model and its own services and nothing else (ADR
# 0148, E2; scripts/bench-tiers.sh). An installation whose sandbox predates
# that policy lets the pods out all the same.
#
# TRIAL_NO_SEARCH=1, with TRIAL_HARNESS=codex: Codex's web search off in
# the image's managed settings (the first harness's is a deny rule of the
# values, agent.deniedTools: WebSearch); its search runs at the model's
# host, which a closed proxy still passes.
#
# TRIAL_VALUES=FILE: values on top of the trial's own (deploy/values/trial.yaml),
# for a trial of something they leave off.
#
# The namespace is the context's own unless TRIAL_NAMESPACE names one.
# Several trials stand side by side there. A trial's name is TRIAL_NAME, or
# made from the agent and session it is run from (AGENT_NAME and the
# dispatcher's session name), so that it is the same for the whole session.
# Every object's name is the chart's with the prefix NAME- (NAME-dispatcher,
# NAME-cmem-tokens), the deploy script is told the prefix
# (CARMAN_OBJECT_PREFIX), and the dispatcher lists and watches only what
# carries the label trial=NAME (DISPATCHER_SELECTOR). Everything made carries
# that label, and `down` deletes only what carries it. `up` refuses where an
# object of one of its names is there and is not the trial's, and where the
# namespace's quota has no room for it.
#
# Images are built with BuildKit (buildctl, BUILDKIT_HOST) and pushed to
# TRIAL_REGISTRY (localhost:5050), as TRIAL_NAME-memory and
# TRIAL_NAME-dispatcher, each under the one tag `trial`, which moves with
# every build; the trial runs them by digest. The registry keeps the latest
# after `down`, and the builds before it untagged, for its own clean-up.
# The trial's owner token is in .local/trial/NAME/dispatcher-owner.token,
# with what the builds made; `down` removes that directory.
set -euo pipefail

cd "$(dirname "$0")/.."
. scripts/egress-certs.sh
die() { echo "trial: $*" >&2; exit 1; }

context="${1:-}" action="${2:-}"
[ -n "$context" ] && [ -n "$action" ] || die "say: scripts/trial.sh CONTEXT up|check|deploy|down|list|name|allowance"
[ -z "${TRIAL_CODEX:-}" ] || die "TRIAL_CODEX is now TRIAL_HARNESS=codex (ADR 0148)"
harness="${TRIAL_HARNESS:-claude}"
case "$harness" in claude | codex) ;; *) die "TRIAL_HARNESS=$harness: say claude or codex" ;; esac
# A name of the session's own: its agent's and session's, else the user's
# and the checkout's. The whole of the session's name goes in: sessions of
# tasks made in the same minute share its first characters. A name too long
# for the chart's names to fit with it is cut, with a digest of the whole.
default_name() {
    local who what
    if [ -n "${AGENT_NAME:-}" ]; then
        who="$AGENT_NAME" what="${DISPATCHER_SESSION_NAME:-${DISPATCHER_SESSION:-${CLAUDE_CODE_SESSION_ID:-}}}"
    else
        who="$(id -un)" what="$(pwd -P | shasum -a 256 | cut -c1-6)"
    fi
    printf '%s-%s' "$who" "$what"
}
name="$(printf '%s' "${TRIAL_NAME:-$(default_name)}" | tr 'A-Z_./' 'a-z---' | tr -cd 'a-z0-9-' | sed 's/^-*//; s/-*$//')"
[ "${#name}" -le 24 ] || name="${name:0:17}-$(printf '%s' "$name" | shasum -a 256 | cut -c1-6)"
[ -n "$name" ] || die "no name for the trial; set TRIAL_NAME"
case "$name" in carman*) die "TRIAL_NAME may not start with the project's name" ;; esac
pre="$name-"
# Who has the trial, for `list`.
holder="${AGENT_NAME:+$AGENT_NAME/}${DISPATCHER_SESSION_NAME:-${DISPATCHER_SESSION:-$(id -un)}}"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
[ -n "$namespace" ] || die "the context $context names no namespace; set TRIAL_NAMESPACE"
kube=(kubectl --context "$context" --namespace "$namespace")
registry="${TRIAL_REGISTRY:-localhost:5050}"
label="trial=$name"
work=".local/trial/$name"
# What the chart makes that a sandbox lets nobody but the installation make
# (the admission policy is cluster-scoped; trial.yaml turns it off too).
refused='ServiceAccount Role RoleBinding NetworkPolicy ValidatingAdmissionPolicy ValidatingAdmissionPolicyBinding'
# The kinds a trial leaves, for `down`.
kinds=deployments,statefulsets,services,configmaps,secrets,cronjobs,jobs,pods,persistentvolumeclaims
# The secrets the deploy script makes, and the trial labels after.
made_secrets="${pre}cmem-tokens ${pre}dispatcher-tokens ${pre}dispatcher-db"
# The trial's dispatcher runs as the account the installation makes for it
# where agent.sandbox.trial is on (ADR 0054), and reaches the cluster's API;
# without it, as the namespace's default, which can do neither, so the
# dispatcher answers but starts nothing. Every other pod runs as the default.
account=default
! "${kube[@]}" get serviceaccount trial-dispatcher >/dev/null 2>&1 || account=trial-dispatcher
# TRIAL_SOURCE: another checkout to build and render from (an older commit,
# for trying a move from it); its secrets are still made by this one's.
src="${TRIAL_SOURCE:-.}"

deploy_sh() {
    CARMAN_NAMESPACE="$namespace" CARMAN_OBJECT_PREFIX="$pre" CARMAN_OWNER_TOKEN_FILE="$work/dispatcher-owner.token" CARMAN_INSTALLATION="${TRIAL_DEFINITION:-$work/no-definition}" scripts/deploy.sh "$context" "$@"
}

# Builds an image of a binary of this checkout with its own Dockerfile, and
# prints its name: a trial runs the images an installation would.
build_image() {  # NAME CMD DOCKERFILE
    local dir="$work/build/$1" arch
    rm -rf "$dir" && mkdir -p "$dir"
    arch="$(kubectl --context "$context" get --raw /version 2>/dev/null | sed -n 's/.*"platform": *"linux\/\([a-z0-9]*\)".*/\1/p')"
    [ -n "$arch" ] || arch="$(uname -m | sed 's/aarch64/arm64/; s/x86_64/amd64/')"
    (cd "$src" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -buildvcs=false -trimpath -o "$OLDPWD/$dir/$2-$arch" "./cmd/$2")
    cp "$3" "$dir/Dockerfile"
    push_image "$1" "$dir" "$arch" || die "$1's image did not build; the whole build is in $dir/build.log"
}

# Builds the image in a directory, pushes it under the one tag a trial's
# image of that name has, and prints its name by digest. The tag moves with
# each build, so the registry holds one tagged image for a trial's name and
# the ones before it are untagged there: what a registry's own clean-up
# removes (ADR 0054; deploy/README.md). The trial runs the digest, so a
# node never takes an older build for this one.
push_image() {  # NAME DIR ARCH
    local ref="$registry/$name-$1" log="$2/build.log" digest
    buildctl build --progress plain --frontend dockerfile.v0 --local context="$2" --local dockerfile="$2" \
        --opt platform="linux/$3" --output "type=image,name=$ref:trial,push=true" --metadata-file "$2/built.json" > "$log" 2>&1 ||
        { tail -20 "$log" >&2; return 1; }
    digest="$(sed -n 's/.*"containerimage.digest": *"\(sha256:[0-9a-f]*\)".*/\1/p' "$2/built.json" | head -1)"
    [ -n "$digest" ] || { echo "trial: the build of $ref did not say its digest ($2/built.json)" >&2; return 1; }
    echo "$ref@$digest"
}

# What a proxy of the trial's own needs before it starts: an authority and a
# certificate for the model's host, as a deploy makes them; a credential,
# made up here, which the stand-in takes; and no other credentials.
proxy_secrets() {
    local dir host=api.anthropic.com
    "${kube[@]}" get secret "${pre}egress-tls" >/dev/null 2>&1 && return 0
    # Codex's plan's host is the trial meter's too (egress.codex).
    [ "$harness" != codex ] || [[ " ${TRIAL_PROXY_HOSTS:-} " == *" chatgpt.com "* ]] || host="$host chatgpt.com"
    dir="$(mktemp -d)" && chmod 700 "$dir"
    egress_ca_make "$dir" "trial egress proxy" 30
    # TRIAL_PROXY_HOSTS: other hosts the trial's proxy answers for (its
    # values' egress.credentials), named in the certificate too.
    egress_leaf_make "$dir" "$host ${TRIAL_PROXY_HOSTS:-}" 30
    "${kube[@]}" create configmap "${pre}egress-ca" "--from-file=ca.crt=$dir/ca.crt" --dry-run=client -o yaml | "${kube[@]}" apply -f - >/dev/null
    "${kube[@]}" create secret generic "${pre}egress-tls" "--from-file=tls.crt=$dir/tls.crt" "--from-file=tls.key=$dir/tls.key" >/dev/null
    # TRIAL_PROXY_KEYS: a made-up value for each key those credentials
    # name, which says its key: "Bearer made-up-KEY".
    made=()
    for key in ${TRIAL_PROXY_KEYS:-}; do made+=("--from-literal=$key=Bearer made-up-$key"); done
    "${kube[@]}" create secret generic "${pre}egress-credentials" ${made[@]+"${made[@]}"} >/dev/null
    # With TRIAL_ACCOUNTS (names), a made-up credential for each as well,
    # under account.NAME: the first is the one the proxy starts on.
    accounts=() first=""
    for a in ${TRIAL_ACCOUNTS:-}; do
        v="stand-in-$a-$(openssl rand -hex 12)"
        accounts+=("--from-literal=account.$a=$v")
        [ -n "$first" ] || first="$v"
    done
    "${kube[@]}" create secret generic "${pre}model-credential" "--from-literal=token=${first:-stand-in-$(openssl rand -hex 12)}" ${accounts[@]+"${accounts[@]}"} >/dev/null
    "${kube[@]}" label --overwrite "configmap/${pre}egress-ca" "secret/${pre}egress-tls" "secret/${pre}egress-credentials" "secret/${pre}model-credential" "$label" >/dev/null
    rm -rf "$dir"
    echo "made the trial proxy's authority and certificate, and a made-up credential for the model"
}

# An agent image for the trial: an image that has the harness (TRIAL_AGENT_BASE,
# the installation's own warm image) with this checkout's binaries, scripts
# and routines laid over it, so that a trial's agents run what the checkout
# has. Nothing is installed in the build: files are copied.
build_agent_image() {
    local dir="$work/build/agent" arch f
    rm -rf "$dir" && mkdir -p "$dir/bin" "$dir/lib"
    arch="$(kubectl --context "$context" get --raw /version 2>/dev/null | sed -n 's/.*"platform": *"linux\/\([a-z0-9]*\)".*/\1/p')"
    [ -n "$arch" ] || arch="$(uname -m | sed 's/aarch64/arm64/; s/x86_64/amd64/')"
    for f in cmem dispatcher; do
        (cd "$src" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -buildvcs=false -trimpath -o "$OLDPWD/$dir/bin/$f" "./cmd/$f")
    done
    # The scripts the agent image's own Dockerfile puts on the path.
    for f in $(sed -n 's/^COPY \(.*\) \/usr\/local\/bin\/$/\1/p' "$src/deploy/agent/Dockerfile"); do
        case "$f" in *'$'*) ;; *) cp "$src/deploy/agent/$f" "$dir/bin/" && chmod 0755 "$dir/bin/$f" ;; esac
    done
    cp "$src/deploy/agent/agent-env" "$dir/lib/agent-env"
    mkdir -p "$dir/lib/agent-notify" && cp "$src/deploy/agent/notify-owner" "$dir/lib/agent-notify/notify-owner" && chmod 0755 "$dir/lib/agent-notify/notify-owner"
    cp "$src/deploy/agent/attention.md" "$dir/lib/agent-attention.md"
    cp "$src/deploy/agent/settings.json" "$dir/lib/agent-settings.json"
    # Codex's pinned release and the placeholder sign-in (ADR 0148), from
    # this checkout whatever TRIAL_SOURCE is, as the agent image has them.
    mkdir -p "$dir/lib/codex" && cp deploy/agent/codex-release "$dir/lib/codex/release" && cp deploy/agent/codex-placeholder.json "$dir/lib/codex/auth.json"
    if [ "$harness" = codex ] || [ -n "${TRIAL_CODEX_BESIDE:-}" ]; then
        # Codex looks for its sandbox's helper beside itself. From this
        # checkout whatever TRIAL_SOURCE is: an older one has none of it.
        # The release's host for the model's tool calls (its "code mode"):
        # Codex looks for it beside itself and runs no command without it.
        # Held to the digests of deploy/agent/codex-release (codex-fetch),
        # kept under .local/trial/cache between builds.
        mkdir -p "$dir/bin/codex-resources" "$dir/lib/codex-trial"
        CODEX_RELEASE=deploy/agent/codex-release CODEX_FETCH_ARCH="$arch" CODEX_FETCH_CACHE="$PWD/.local/trial/cache" \
            deploy/agent/codex-fetch "$work/build/codex" >/dev/null || die "the Codex release did not come"
        cp "$work/build/codex/codex" "$work/build/codex/codex-code-mode-host" "$dir/bin/"
        cp "$work/build/codex/codex-resources/bwrap" "$dir/bin/codex-resources/bwrap"
        for f in codex-trial codex-hook-record codex-seccomp codex-config-try codex-hook-try codex-permit-try; do cp "deploy/codex-trial/$f" "$dir/bin/" && chmod 0755 "$dir/bin/$f"; done
        # The image's managed configuration of Codex (ADR 0148, slice B1),
        # as the agent image lays it, for a base that has none yet.
        # TRIAL_NO_SEARCH: Codex's web search off, above a home's settings
        # (a top-level key, so before the file's tables; ADR 0148, E2).
        mkdir -p "$dir/etc/codex" && { [ -z "${TRIAL_NO_SEARCH:-}" ] || echo 'web_search = "disabled"'; cat deploy/agent/codex-managed-config.toml; } > "$dir/etc/codex/managed_config.toml" &&
            cp deploy/agent/codex-hooks.json "$dir/etc/codex/hooks.json" && cp deploy/agent/codex-requirements.toml "$dir/etc/codex/requirements.toml" && chmod 0644 "$dir/etc/codex/"*
        cp deploy/codex-trial/config.toml deploy/codex-trial/AGENTS.md deploy/codex-trial/seccomp-default adapters/codex/hooks.json "$dir/lib/codex-trial/"
    fi
    cp -R "$src/routines" "$dir/routines"
    printf 'FROM %s\nCOPY bin/ /usr/local/bin/\nCOPY lib/ /usr/local/lib/\nCOPY routines/ /routines/\n' "$TRIAL_AGENT_BASE" > "$dir/Dockerfile"
    [ ! -d "$dir/etc" ] || printf 'COPY etc/ /etc/\n' >> "$dir/Dockerfile"
    push_image agent "$dir" "$arch" || die "the agent's image did not build on $TRIAL_AGENT_BASE; the whole build is in $dir/build.log"
}

# The chart, rendered for the trial and made fit for the namespace: without
# what only the installation may make, every pod as the trial's account,
# every name and reference to one prefixed, every object and pod labelled,
# and each selector narrowed to the label.
render() {
    local tick=()
    [ -z "${TRIAL_TICK:-}" ] ||
        tick=(--set-json 'dispatcher.schedules=[{"name":"tick","class":"tick","cron":"* * * * *","startWithin":"5m","timeout":"5m","priority":100}]')
    [ -z "${TRIAL_AFTER:-}" ] ||
        tick=(--set-json 'dispatcher.schedules=[{"name":"first","class":"first","cron":"0-59/4 * * * *","startWithin":"5m","timeout":"10m","priority":100},{"name":"second","class":"second","cron":"1-59/4 * * * *","startWithin":"10m","timeout":"5m","priority":100,"after":"first"}]')
    local proxy=()
    [ -z "${TRIAL_PROXY:-}" ] ||
        proxy=(--set egress.enabled=true --set agent.modelCredential=proxy --set-json "egress.closedTo=${TRIAL_PROXY_CLOSED:-[]}" --set "egress.model.upstream=$([ -n "${TRIAL_FORWARD:-}" ] && echo http://model:8080 || echo "${TRIAL_MODEL:-http://model:8080}")")
    # Ranges closed to the trial's proxy are refused by the proxy itself; the
    # chart then wants the cluster's API named for the policy that would
    # close them, which a trial does not make.
    [ -z "${TRIAL_PROXY_CLOSED:-}" ] || proxy+=(--set-json 'agent.sandbox.api.addresses=["192.0.2.1/32"]')
    # Codex's plan's host is the trial meter's (ADR 0148, decision 3): sent
    # where the model's requests go, a stand-in or the installation's meter
    # for trials, unless the trial holds a person's sign-in, whose renewal
    # the chart makes and which goes to the plan's own host.
    if [ -n "${TRIAL_PROXY:-}" ] && [ "$harness" = codex ]; then
        proxy+=(--set egress.codex.enabled=true)
        [ -n "${TRIAL_CODEX_SIGNIN:-}" ] ||
            proxy+=(--set "egress.codex.upstream=$([ -n "${TRIAL_FORWARD:-}" ] && echo http://model:8080 || echo "${TRIAL_MODEL:-http://model:8080}")")
    fi
    # The model the harness's classifier asks, named to every agent (`up`).
    [ -z "${classifier:-}" ] || proxy+=(--set-string "agent.env.CLAUDE_CODE_AUTO_MODE_MODEL=$classifier")
    helm template "$name" "$src/charts/carman" --namespace "$namespace" -f deploy/values/trial.yaml ${TRIAL_VALUES:+-f "$TRIAL_VALUES"} \
        --set trial=true --set "memory.image=$memory_image" --set "dispatcher.image=$dispatcher_image" --set "agent.image=${agent_image:-$dispatcher_image}" "${tick[@]}" "${proxy[@]}" |
        kubectl --context "$context" create --dry-run=client -o json -f - | python3 -I scripts/kube-list.py |
        TRIAL_CLOSED="${TRIAL_CLOSED:-}" TRIAL_PROXY="${TRIAL_PROXY:-}" TRIAL_MODEL="${TRIAL_MODEL:-}" TRIAL_FORWARD="${TRIAL_FORWARD:-}" TRIAL_FORWARD_MODELS="${forward_models:-}" TRIAL_REFUSED="$refused" TRIAL_LABEL="$name" TRIAL_PREFIX="$pre" TRIAL_OWNER="$holder" TRIAL_ACCOUNT="$account" TRIAL_ACCOUNTS="${TRIAL_ACCOUNTS:-}" TRIAL_REFUSE_READINGS="${TRIAL_REFUSE_READINGS:-}" TRIAL_IMAGE="$dispatcher_image" TRIAL_CODEX_SEED="${codex_seed:-}" python3 -c '
import json, os, re, sys
refused = os.environ["TRIAL_REFUSED"].split()
name, account, pre = os.environ["TRIAL_LABEL"], os.environ["TRIAL_ACCOUNT"], os.environ["TRIAL_PREFIX"]
out = json.load(sys.stdin)["items"]
# The class the trial runs through the dispatcher: a suspended CronJob whose
# job says what it was handed (its TASK_ variables) and ends well, in the
# dispatcher image.
out.append({"apiVersion": "batch/v1", "kind": "CronJob", "metadata": {"name": "probe"},
    "spec": {"schedule": "0 0 1 1 *", "suspend": True, "jobTemplate": {"spec": {"backoffLimit": 0, "template": {"spec": {
        "restartPolicy": "Never", "containers": [{"name": "probe", "image": os.environ["TRIAL_IMAGE"], "command": ["/bin/sh", "-c", "env | grep ^TASK_ | sort; true"]}]}}}}}})
if os.environ.get("TRIAL_TICK"):
    out.append({"apiVersion": "batch/v1", "kind": "CronJob", "metadata": {"name": "tick"},
        "spec": {"schedule": "* * * * *", "suspend": True, "jobTemplate": {"spec": {"backoffLimit": 0, "ttlSecondsAfterFinished": 600,
            "template": {"spec": {"restartPolicy": "Never", "containers": [{"name": "tick", "image": os.environ["TRIAL_IMAGE"], "command": ["/bin/true"]}]}}}}}})
if os.environ.get("TRIAL_AFTER"):
    run = "sleep %d; exit %d" % (int(os.environ.get("TRIAL_AFTER_SLEEP") or 150), int(os.environ.get("TRIAL_AFTER_EXIT") or 0))
    for cls, cmd in (("first", ["/bin/sh", "-c", run]), ("second", ["/bin/true"])):
        out.append({"apiVersion": "batch/v1", "kind": "CronJob", "metadata": {"name": cls},
            "spec": {"schedule": "0 0 1 1 *", "suspend": True, "jobTemplate": {"spec": {"backoffLimit": 0, "ttlSecondsAfterFinished": 1800,
                "template": {"spec": {"restartPolicy": "Never", "containers": [{"name": cls, "image": os.environ["TRIAL_IMAGE"], "command": cmd}]}}}}}})
forward = os.environ.get("TRIAL_FORWARD") and os.environ.get("TRIAL_MODEL")
if os.environ.get("TRIAL_PROXY") and (not os.environ.get("TRIAL_MODEL") or forward):
    # A stand-in for the model, which takes the credential the meter holds;
    # with TRIAL_FORWARD it sends the classifier on, as a caller of its own.
    labels = {"app": "model"}
    if forward:
        labels.update({"agent": "classifier", "reaches-the-model": "true"})
    out.append({"apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "model"},
        "spec": {"replicas": 1, "selector": {"matchLabels": {"app": "model"}}, "template": {"metadata": {"labels": labels}, "spec": {
            "containers": [{"name": "model", "image": os.environ["TRIAL_IMAGE"], "command": ["dispatcher", "stand-in"],
                "resources": {"requests": {"cpu": "10m", "memory": "16Mi"}, "limits": {"memory": "64Mi"}},
                "env": [{"name": "STAND_IN_TOKEN_FILE", "value": "/etc/stand-in/token"}] +
                    ([{"name": "STAND_IN_ACCOUNTS_DIR", "value": "/etc/stand-in"}] if os.environ.get("TRIAL_ACCOUNTS") else []) +
                    ([{"name": "STAND_IN_REFUSE_READINGS", "value": "on"}] if os.environ.get("TRIAL_REFUSE_READINGS") else []) +
                    ([{"name": "STAND_IN_FORWARD", "value": os.environ["TRIAL_MODEL"]},
                      {"name": "STAND_IN_FORWARD_MODELS", "value": os.environ["TRIAL_FORWARD_MODELS"]}] if forward else []),
                "volumeMounts": [{"name": "credential", "mountPath": "/etc/stand-in", "readOnly": True}]}],
            "volumes": [{"name": "credential", "secret": {"secretName": "model-credential"}}]}}}})
    out.append({"apiVersion": "v1", "kind": "Service", "metadata": {"name": "model"},
        "spec": {"selector": {"app": "model"}, "ports": [{"port": 8080}]}})
out = [o for o in out if o["kind"] not in refused]
services = {o["metadata"]["name"] for o in out if o["kind"] == "Service"}
classes = {o["metadata"]["name"] for o in out if o["kind"] == "CronJob"}
# A claim a StatefulSet makes from its template is named for the set, so
# with the prefix it is TEMPLATE-PREFIXSET-N, not PREFIX on the whole name
# (a standing home another agent mounts: workFrom).
set_claims = {}
for o in out:
    if o["kind"] == "StatefulSet":
        for c in o["spec"].get("volumeClaimTemplates", []):
            set_claims["%s-%s-" % (c["metadata"]["name"], o["metadata"]["name"])] = "%s-%s%s-" % (c["metadata"]["name"], pre, o["metadata"]["name"])
def claim_name(n):
    for was, now in set_claims.items():
        if n.startswith(was) and n[len(was):].isdigit():
            return now + n[len(was):]
    return pre + n
host = re.compile(r"(^|//)(" + "|".join(map(re.escape, sorted(services, key=len, reverse=True))) + r")(?=$|[.:/])")
def refs(v):
    # Every secret, config map and claim a pod names, and every service it
    # reaches by its name, gets the prefix.
    if isinstance(v, list):
        for x in v:
            refs(x)
    if not isinstance(v, dict):
        return
    for k in ("secretKeyRef", "configMapKeyRef", "secretRef", "configMapRef", "configMap", "secret"):
        ref = v.get(k)
        if isinstance(ref, dict):
            for f in ("name", "secretName"):
                if isinstance(ref.get(f), str) and ref[f] != "kube-root-ca.crt":
                    ref[f] = pre + ref[f]
    if isinstance(v.get("persistentVolumeClaim"), dict):
        v["persistentVolumeClaim"]["claimName"] = claim_name(v["persistentVolumeClaim"]["claimName"])
    if isinstance(v.get("value"), str) and "name" in v:
        n, val = v["name"], v["value"]
        if n == "DISPATCHER_SCHEDULES":
            s = json.loads(val)
            for e in s:
                if e.get("class") in classes:
                    e["class"] = pre + e["class"]
            v["value"] = json.dumps(s)
        elif n == "DISPATCHER_RULES":
            # A rule starts a class by its name here, and tells a template by it.
            s = json.loads(val)
            for e in s:
                if e.get("start") in classes:
                    e["start"] = pre + e["start"]
                where = e.get("when", {}).get("where") or {}
                if where.get("template") in classes:
                    where["template"] = pre + where["template"]
            v["value"] = json.dumps(s)
        elif n == "WARM_BASE" and os.environ.get("TRIAL_WARM_BASE"):
            # A registry of the trial in place of the node, which the
            # sandbox does not reach (check-harness-vetting.sh).
            v["value"] = os.environ["TRIAL_WARM_BASE"]
        elif n == "DISPATCHER_HARNESS_VETTING":
            # The class of the warm job, which a promotion starts.
            s = json.loads(val)
            if s.get("warmClass") in classes:
                s["warmClass"] = pre + s["warmClass"]
            v["value"] = json.dumps(s)
        elif n in ("DISPATCHER_NOTICE_CLASS", "DISPATCHER_SESSION_TIER_TEMPLATE", "DISPATCHER_SESSION_REDUCE_TEMPLATE") and val in classes:
            v["value"] = pre + val
        elif n == "DISPATCHER_SESSION_CACHE_CLAIM" and val:
            v["value"] = pre + val
        elif n in ("METER_UPSTREAM", "METER_CODEX_UPSTREAM", "STAND_IN_FORWARD") and val == os.environ.get("TRIAL_MODEL"):
            pass  # the installation meter, not a service of the trial
        elif services and ("//" in val or n.endswith("HOST")):
            v["value"] = host.sub(lambda m: m.group(1) + pre + m.group(2), val)
    for k, x in v.items():
        if k == "labelSelector" and "matchLabels" in x:
            x["matchLabels"]["trial"] = name  # its own pods, no other trials
        elif k not in ("metadata", "selector", "matchLabels"):
            refs(x)
kept = []
for o in out:
    o["metadata"]["name"] = pre + o["metadata"]["name"]
    o["metadata"].setdefault("labels", {})["trial"] = name
    o["metadata"].setdefault("annotations", {})["trial/owner"] = os.environ["TRIAL_OWNER"]
    spec = o.get("spec", {})
    pod = spec.get("template") or spec.get("jobTemplate", {}).get("spec", {}).get("template")
    if "jobTemplate" in spec:
        # The dispatcher gives a Job it starts the labels of this template.
        spec["jobTemplate"].setdefault("metadata", {}).setdefault("labels", {})["trial"] = name
    if pod is not None:
        pod.setdefault("metadata", {}).setdefault("labels", {})["trial"] = name
        if os.environ.get("TRIAL_CLOSED"):
            # The sandbox lets this pod reach nothing outside the cluster
            # but through the proxy of the trial (to-the-world, ADR 0148 E2).
            pod["metadata"]["labels"]["closed-to-world"] = "true"
        pod["spec"]["serviceAccountName"] = "default"
        if o["kind"] == "Deployment" and o["metadata"]["name"] == pre + "dispatcher" and account != "default":
            pod["spec"]["serviceAccountName"] = account
            pod["metadata"]["labels"]["reaches-the-api"] = "true"
    if pod is not None and os.environ.get("TRIAL_MODEL") and not os.environ.get("TRIAL_PROXY"):
        # An agent of the trial reaches the model at the installation meter
        # (TRIAL_MODEL), with a placeholder where the credential would be:
        # no credential comes into the sandbox. Its pod says so, for the
        # network policy, and says which agent it is.
        for c in pod["spec"]["containers"]:
            env = c.get("env", [])
            if any(e["name"] == "CLAUDE_CODE_OAUTH_TOKEN" for e in env):
                env[:] = [e for e in env if e["name"] not in ("CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_BASE_URL")]
                env += [{"name": "CLAUDE_CODE_OAUTH_TOKEN", "value": "held-by-the-installation-meter"},
                        {"name": "AGENT_MODEL_PLACEHOLDER", "value": "held-by-the-installation-meter"},
                        {"name": "ANTHROPIC_BASE_URL", "value": os.environ["TRIAL_MODEL"]}]
                pod["metadata"]["labels"]["reaches-the-model"] = "true"
                agent = next((e.get("value") for e in env if e["name"] == "AGENT_NAME"), "")
                if agent:
                    pod["metadata"]["labels"].setdefault("agent", agent)
    if pod is not None and o["kind"] == "Deployment" and o["metadata"]["name"] == pre + "egress":
        # The trial meter reads the sandbox pods, as the trial dispatcher
        # does; chained to the installation meter, its pod is the caller there.
        if account != "default":
            pod["spec"]["serviceAccountName"] = account
            pod["metadata"]["labels"]["reaches-the-api"] = "true"
        if os.environ.get("TRIAL_MODEL") and not forward:
            pod["metadata"]["labels"]["reaches-the-model"] = "true"
    if pod is not None:
        refs(pod["spec"])
        if o["kind"] == "Deployment" and o["metadata"]["name"] == pre + "dispatcher":
            for c in pod["spec"]["containers"]:
                c.setdefault("env", []).append({"name": "DISPATCHER_SELECTOR", "value": "trial=" + name})
    if pod is not None and o["metadata"]["name"] == pre + "egress":
        # The sign-in the Codex renewal starts from (seed-codex, of the chart):
        # a secret a person made, by its own name, not with the prefix of the
        # trial, for that container alone; mounted only once the trial has it.
        seed = os.environ.get("TRIAL_CODEX_SEED")
        for v in list(pod["spec"].get("volumes", [])):
            if v["name"] == "seed-codex":
                if seed:
                    v["secret"]["secretName"] = seed
                else:
                    pod["spec"]["volumes"].remove(v)
                    for c in pod["spec"]["containers"] + pod["spec"].get("initContainers", []):
                        c["volumeMounts"] = [m for m in c.get("volumeMounts", []) if m["name"] != "seed-codex"]
    if o["kind"] == "StatefulSet":
        spec["serviceName"] = pre + spec["serviceName"]
    if o["kind"] in ("Deployment", "StatefulSet"):
        spec["selector"].setdefault("matchLabels", {})["trial"] = name
    if o["kind"] == "Service" and spec.get("selector"):
        spec["selector"]["trial"] = name
    for claim in spec.get("volumeClaimTemplates", []):
        claim.setdefault("metadata", {}).setdefault("labels", {})["trial"] = name
    kept.append(o)
print(json.dumps({"apiVersion": "v1", "kind": "List", "items": kept}))
'
}

# Every object of a name the trial uses that is there and is not the trial's.
foreign() {  # MANIFEST-JSON
    python3 -c 'import json,sys; [print(o["kind"].lower()+"/"+o["metadata"]["name"]) for o in json.load(sys.stdin)["items"]]' < "$1" |
        while read -r obj; do
            have="$("${kube[@]}" get "$obj" -o 'jsonpath={.metadata.labels.trial}' 2>/dev/null)" || continue
            [ "$have" = "$name" ] || echo "$obj"
        done
}

# The models the installation's meter for trials lets trials use, one a
# line in the installation's order; with claude or codex, that provider's
# alone. A pod of the trial's (its labels, as an agent of it, are what the
# meter knows a caller by) asks for a model no installation lists; the
# meter refuses it before anything is counted, naming the models it allows
# (internal/dispatch/meter, TrialLimits.Admit). The pod asks again while
# the meter does not know it yet, and goes after.
allowance_probe=no-model-of-any-installation
allowance() {  # [claude|codex]
    local which="${1:-}" pod="${pre}allowance" said phase=""
    case "$which" in "" | claude | codex) ;; *) die "say: allowance [claude|codex]" ;; esac
    [ -n "${TRIAL_MODEL:-}" ] || die "allowance asks the installation's meter for trials: set TRIAL_MODEL"
    [ -n "${TRIAL_AGENT_BASE:-}" ] || die "allowance asks from a pod of TRIAL_AGENT_BASE, an image with python3: set it"
    local ask
    ask="$(base64 -w0 <<PY
import json, sys, time, urllib.error, urllib.request
body = json.dumps({"model": "$allowance_probe", "max_tokens": 1, "messages": [{"role": "user", "content": "x"}]}).encode()
last = ""
for _ in range(30):
    req = urllib.request.Request("${TRIAL_MODEL%/}/v1/messages", data=body, headers={"content-type": "application/json", "anthropic-version": "2023-06-01"})
    try:
        with urllib.request.urlopen(req, timeout=5) as r:
            last = "%d %s" % (r.status, r.read(600).decode("utf-8", "replace"))
    except urllib.error.HTTPError as e:
        last = "%d %s" % (e.code, e.read(4000).decode("utf-8", "replace"))
        if "a trial may use " in last:
            break
    except Exception as e:
        last = repr(e)
    time.sleep(2)
print(last)
PY
)"
    "${kube[@]}" delete pod "$pod" --ignore-not-found >/dev/null 2>&1 || true
    "${kube[@]}" apply -f - >/dev/null <<YAML || die "the pod that asks the meter for trials was not made"
apiVersion: v1
kind: Pod
metadata:
  name: $pod
  labels: {made-by/place: "${DISPATCHER_PLACE:-host}", trial: "$name", app: "$pod", agent: allowance, reaches-the-model: "true"}
  annotations: {trial/owner: "$holder"}
spec:
  restartPolicy: Never
  containers:
    - name: main
      image: $TRIAL_AGENT_BASE
      command: ["sh", "-c", "echo $ask | base64 -d | python3 -I -"]
      resources: {requests: {cpu: 10m, memory: 32Mi}, limits: {memory: 128Mi}}
YAML
    # Its own asking ends within 210s once it runs; a pull of the image first.
    for _ in $(seq 150); do
        phase="$("${kube[@]}" get pod "$pod" -o 'jsonpath={.status.phase}' 2>/dev/null || true)"
        case "$phase" in Succeeded | Failed) break ;; esac
        sleep 2
    done
    case "$phase" in
    Succeeded | Failed) said="$("${kube[@]}" logs "$pod" 2>&1 || true)" ;;
    *)
        said="$("${kube[@]}" get events --field-selector "involvedObject.name=$pod" -o 'jsonpath={range .items[*]}{.reason}: {.message}{"\n"}{end}' 2>/dev/null | tail -3 || true)"
        "${kube[@]}" delete pod "$pod" --wait=false >/dev/null 2>&1 || true
        die "the pod that asks the meter for trials was still ${phase:-not made} after 5 minutes: $said"
        ;;
    esac
    "${kube[@]}" delete pod "$pod" --wait=false >/dev/null 2>&1 || true
    TRIAL_ALLOWANCE_PROBE="$allowance_probe" python3 -I -c '
import os, re, sys
which, said = sys.argv[1], sys.argv[2]
m = re.search(r"a trial may use (.*?), not " + re.escape(os.environ["TRIAL_ALLOWANCE_PROBE"]) + r"\b", said)
if not m:
    sys.exit("trial: the meter for trials did not say which models it allows; it answered: " + said.strip()[-400:])
models = [] if m.group(1) == "no model" else [x.strip() for x in m.group(1).split(",") if x.strip()]
mine = [x for x in models if not which or x.startswith("claude-") == (which == "claude")]
if not mine:
    sys.exit("trial: the meter for trials lets trials use %s: no model for %s (the installation lists them, egress.model.trials.models)" %
             (", ".join(models) or "no model", which or "any harness"))
print("\n".join(mine))' "$which" "$said" || exit 1
}

# Quantities and the use of a namespace's quota, for `up` and `list`.
quota_py='
import json, re, sys
def qty(v):
    m = re.fullmatch(r"([0-9.]+)([a-zA-Z]*)", str(v))
    units = {"": 1, "m": 1e-3, "k": 1e3, "K": 1e3, "M": 1e6, "G": 1e9, "Ki": 2**10, "Mi": 2**20, "Gi": 2**30, "Ti": 2**40}
    return float(m.group(1)) * units[m.group(2)]
def show(res, v):
    if res.endswith("cpu"):
        return "%dm" % round(v * 1000)
    if "memory" in res or "storage" in res:
        return "%dMi" % round(v / 2**20)
    return "%d" % v
def pod_use(spec, defaults):
    # What a pod counts against the quota, with the defaults of the namespace
    # where a container says nothing.
    # As the quota does: the containers and the sidecars (initContainers that
    # are restarted always, ADR 0178) together, or an init container with the
    # sidecars before it, where that asks more.
    def one(c):
        use = {}
        res = c.get("resources", {})
        for kind in ("requests", "limits"):
            given = dict(defaults.get(kind, {}))
            given.update(res.get(kind, {}))
            if kind == "requests":
                for k, v in res.get("limits", {}).items():
                    given.setdefault(k, v)
            for k, v in given.items():
                key = kind + "." + k
                use[key] = use.get(key, 0) + qty(v)
        return use
    sidecars, peak = {}, {}
    for c in spec.get("initContainers", []):
        if c.get("restartPolicy") == "Always":
            add(sidecars, one(c))
            continue
        alone = one(c)
        add(alone, sidecars)
        for k, v in alone.items():
            peak[k] = max(peak.get(k, 0), v)
    use = dict(sidecars)
    for c in spec.get("containers", []):
        add(use, one(c))
    for k, v in peak.items():
        use[k] = max(use.get(k, 0), v)
    use["pods"] = 1
    return use
def add(a, b, n=1):
    for k, v in b.items():
        a[k] = a.get(k, 0) + v * n
def quotas(text):
    out = {}
    for q in json.loads(text)["items"]:
        for k, v in q.get("status", {}).get("hard", {}).items():
            key = {"cpu": "requests.cpu", "memory": "requests.memory"}.get(k, k)
            out[key] = (qty(v), qty(q["status"].get("used", {}).get(k, 0)))
    return out
def defaults(text):
    d = {}
    for lr in json.loads(text)["items"]:
        for l in lr["spec"].get("limits", []):
            if l.get("type") == "Container":
                d.setdefault("requests", {}).update(l.get("defaultRequest", {}))
                d.setdefault("limits", {}).update(l.get("default", {}))
    return d
'

case "$action" in
name)
    echo "$name"
    ;;
allowance)
    allowance "${3:-}"
    ;;
list)
    # Every object of the kinds a trial leaves, not only those labelled; but
    # secrets and config maps only with a trial's label, since their data is
    # never needed and the namespace's others are not this script's to read.
    # A claim of a session's (lifecycle=session) that carries no trial's
    # label, or the label of a trial that is no longer up, belongs to no
    # trial that is up, and `down` will not take it. A dispatcher built
    # before ADR 0054's label went on its session volumes made such claims.
    # `list --claims` names only those that nothing can still be using: none
    # a pod that runs mounts, none an up trial's dispatcher may have made
    # (one built before the label makes them unlabelled too), and none at
    # all where an installation's dispatcher runs, whose volumes carry no
    # trial's label either.
    case "${3:-}" in "" | --claims) ;; *) die "say: list [--claims]" ;; esac
    { "${kube[@]}" get configmaps,secrets -l trial -o json && "${kube[@]}" get deployments,statefulsets,services,cronjobs,jobs,pods,persistentvolumeclaims -o json; } |
        TRIAL_QUOTA="$("${kube[@]}" get resourcequota -o json)" TRIAL_CLAIMS_ONLY="$([ "${3:-}" = --claims ] && echo 1)" TRIAL_SEE="kubectl --context $context --namespace $namespace" TRIAL_SCRIPT="scripts/trial.sh $context" python3 -c "$quota_py"'
import os
text, at, docs, dec = sys.stdin.read(), 0, [], json.JSONDecoder()
while True:
    while at < len(text) and text[at].isspace():
        at += 1
    if at >= len(text):
        break
    d, at = dec.raw_decode(text, at)
    docs.append(d)
if len(docs) != 2:
    sys.exit("trial.sh list: the namespace was not read whole")
objs = docs[0]["items"] + docs[1]["items"]
# The phases in which a pod may still be using what it mounts.
alive = ("Pending", "Running", "Unknown")
trials = {}
for o in objs:
    m = o["metadata"]
    t = m.get("labels", {}).get("trial")
    # A trial is up while it has more than claims: a claim stays only when
    # something did not take it down.
    if not t or o["kind"] == "PersistentVolumeClaim":
        continue
    t = trials.setdefault(t, {"since": m["creationTimestamp"], "owner": "", "use": {}})
    t["since"] = min(t["since"], m["creationTimestamp"])
    t["owner"] = t["owner"] or m.get("annotations", {}).get("trial/owner", "")
    if o["kind"] == "Pod" and o.get("status", {}).get("phase") in ("Pending", "Running"):
        add(t["use"], pod_use(o["spec"], {}))
# An installation runs here when its dispatcher does (the chart names it
# dispatcher; a trial renames its own and labels it): the volumes of its
# sessions carry no trial label, and are none of a trial.
installation = any(o["kind"] == "Deployment" and o["metadata"]["name"] == "dispatcher" and "trial" not in o["metadata"].get("labels", {}) for o in objs)
# A trial makes the volumes of its sessions after it came up: an unlabelled one
# made since the first trial that is up came up may be one of theirs, the
# idle volume of a session between its pods, if that trial runs a
# dispatcher built before the label.
first_up = min((t["since"] for t in trials.values()), default=None)
# Which pods mount each claim, and of which trial.
mounts = {}
for o in objs:
    if o["kind"] != "Pod":
        continue
    for v in o.get("spec", {}).get("volumes", []) or []:
        c = (v.get("persistentVolumeClaim") or {}).get("claimName")
        if c:
            mounts.setdefault(c, []).append((o["metadata"]["name"], o["metadata"].get("labels", {}).get("trial", ""), o.get("status", {}).get("phase", "")))
left, used, recent, installed = [], [], [], []
for o in objs:
    if o["kind"] != "PersistentVolumeClaim":
        continue
    m = o["metadata"]
    labels = m.get("labels", {})
    t = labels.get("trial", "")
    if t in trials:
        continue
    if not t and labels.get("lifecycle") != "session":
        continue  # not a trial claim: what else runs in the namespace
    pods = mounts.get(m["name"], [])
    if any(pt in trials for _, pt, _ in pods):
        continue  # a session of a trial that is up, made before the label
    if not t and installation:
        installed.append(m["name"])
        continue
    running = sorted({p for p, _, ph in pods if ph in alive})
    if running:
        used.append((m["name"], running))
        continue
    if not t and first_up and m["creationTimestamp"] >= first_up:
        recent.append(m["name"])
        continue
    size = o.get("spec", {}).get("resources", {}).get("requests", {}).get("storage", "0")
    left.append((t, m["creationTimestamp"], m["name"], qty(size)))
if os.environ.get("TRIAL_CLAIMS_ONLY"):
    for t, since, n, size in sorted(left, key=lambda x: x[1]):
        print(n)
    sys.exit(0)
q = quotas(os.environ["TRIAL_QUOTA"])
cols = [k for k in ("pods", "requests.cpu", "requests.memory", "limits.memory") if k in q]
print("%-26s %-28s %-21s %s" % ("TRIAL", "WHOSE", "SINCE", "  ".join(cols)))
for n, t in sorted(trials.items(), key=lambda x: x[1]["since"]):
    print("%-26s %-28s %-21s %s" % (n, t["owner"] or "(not said)", t["since"], "  ".join(show(k, t["use"].get(k, 0)).rjust(len(k)) for k in cols)))
if q:
    print("the quota, used of all:  " + ", ".join("%s %s of %s" % (k, show(k, q[k][1]), show(k, q[k][0])) for k in sorted(q)))
if not trials:
    print("no trial is up in this namespace")
see, script = os.environ["TRIAL_SEE"], os.environ["TRIAL_SCRIPT"]
if left:
    gi = lambda v: "%gGi" % round(v / 2**30, 1)
    print("%d claim(s) belong to no trial that is up, %s asked in all:" % (len(left), gi(sum(x[3] for x in left))))
    groups = {}
    for t, since, n, size in left:
        g = groups.setdefault((t, since[:10]), [0, 0])
        g[0] += 1
        g[1] += size
    for (t, day), (count, size) in sorted(groups.items(), key=lambda x: (x[0][1], x[0][0])):
        print("  %-26s %s  %4d  %s" % (t or "(no trial label)", day, count, gi(size)))
    for t in sorted({t for t, *_ in left if t}):
        print("  %s down %s takes those of %s" % (script, t, t))
    print("  their names: %s list --claims" % script)
if used or recent or installed:
    print("%d claim(s) of no trial that is up may still be in use, and list --claims does not name them:" % (len(used) + len(recent) + len(installed)))
    for n, pods in used:
        print("  %s, mounted by pods that run: %s" % (n, " ".join(pods)))
    if recent:
        print("  %d with no trial label, made since %s, when a trial that is up came up: the idle volumes of its sessions, if its dispatcher was built before it labelled them" % (len(recent), first_up))
    if installed:
        print("  %d with no trial label in a namespace where an installation runs (deployment/dispatcher): the volumes of its sessions" % len(installed))
# The Jobs on a session or its volume that a dispatcher built before the
# label made: down takes none of them. A finished one goes when its time to
# be kept is out; one that runs is a session or a copy at work.
if not installation:
    jobs = [o for o in objs if o["kind"] == "Job" and not o["metadata"].get("labels", {}).get("trial") and o["metadata"].get("labels", {}).get("lifecycle") in ("session", "volume-job")]
    if jobs:
        active = sum(1 for o in jobs if o.get("status", {}).get("active"))
        print("%d Job(s) of sessions or their volumes carry no trial label (made by a dispatcher built before it labelled them), %d of them running; down takes none of them, and a finished one goes when its time to be kept is out:" % (len(jobs), active))
        print("  %s get jobs -l %s" % (see, chr(39) + "lifecycle in (session,volume-job),!trial" + chr(39)))
'
    ;;
up)
    if [ "$harness" = codex ]; then
        [ -n "${TRIAL_AGENT_BASE:-}" ] || die "TRIAL_HARNESS=codex needs TRIAL_AGENT_BASE, the image Codex is laid over"
    fi
    if [ -n "${TRIAL_CODEX_SIGNIN:-}" ]; then
        [ "$harness" = codex ] && [ -n "${TRIAL_PROXY:-}" ] || die "TRIAL_CODEX_SIGNIN needs TRIAL_HARNESS=codex and TRIAL_PROXY=1, whose proxy holds the sign-in"
        # The sign-in a person put there is one trial's, and goes with it: a
        # second trial on it would be a second refresher. The label is its
        # own, so that `list`, which reads what carries `trial`, never reads it.
        codex_auth="${TRIAL_CODEX_AUTH:-codex-trial-auth}"
        there="$("${kube[@]}" get secret "$codex_auth" --ignore-not-found -o 'jsonpath={.metadata.name}/{.metadata.labels.codex-trial}')" || die "the cluster did not say whether the secret $codex_auth is there"
        if [ -n "$there" ]; then
            whose="${there#*/}"
            [ -z "$whose" ] || [ "$whose" = "$name" ] || die "the sign-in in the secret $codex_auth is the trial $whose's, and a sign-in has one refresher; take that trial down, or put a sign-in of this trial's own in another secret (TRIAL_CODEX_AUTH)"
            [ -n "$whose" ] || "${kube[@]}" label secret "$codex_auth" "codex-trial=$name" >/dev/null
            # Mounted only once it is this trial's: one put there later is
            # taken by the next `up`, which labels it first.
            codex_seed="$codex_auth"
        fi
    fi
    # The model the harness's local classifier asks, where the stand-in
    # sends its requests on: named, not the harness's own (ADR
    # 0157). Asked before the builds, which take minutes.
    classifier="${TRIAL_CLASSIFIER_MODEL:-}" forward_models="${TRIAL_FORWARD_MODELS:-}"
    if [ -n "${TRIAL_PROXY:-}" ] && [ -n "${TRIAL_FORWARD:-}" ] && [ -n "${TRIAL_MODEL:-}" ]; then
        # Sent on: every Claude model the trials may use, so that one the
        # harness asks of its own choosing is answered too where allowed.
        if [ -z "$classifier" ] || [ -z "$forward_models" ]; then
            allowed="$(allowance claude)" || die "no model for the harness's classifier (above); name one with TRIAL_CLASSIFIER_MODEL and TRIAL_FORWARD_MODELS"
            classifier="${classifier:-${allowed%%$'\n'*}}"
            forward_models="${forward_models:-$(tr '\n' ',' <<<"$allowed" | sed 's/,$//')}"
        fi
        [[ ",$forward_models," == *",$classifier,"* ]] || die "TRIAL_FORWARD_MODELS ($forward_models) does not name $classifier, the model the classifier is named: none of its requests would be sent on"
        echo "the harness's classifier on $classifier (CLAUDE_CODE_AUTO_MODE_MODEL); its requests of $forward_models sent on to $TRIAL_MODEL"
    fi
    mkdir -p "$work"
    started=$(date +%s)
    memory_image="$(build_image memory cmem "$src/deploy/Dockerfile")"
    dispatcher_image="$(build_image dispatcher dispatcher "$src/deploy/dispatcher/Dockerfile")"
    agent_image=""
    [ -z "${TRIAL_AGENT_BASE:-}" ] || agent_image="$(build_agent_image)"
    echo "built $memory_image and $dispatcher_image in $(( $(date +%s) - started ))s"
    render > "$work/manifest.json"
    # A trial's dispatcher sees its own trial and no other (ADR 0054).
    grep -q '"name": "DISPATCHER_SELECTOR", "value": "trial='"$name"'"' "$work/manifest.json" ||
        die "the rendered dispatcher is not held to trial=$name (DISPATCHER_SELECTOR); nothing was applied"
    clash="$(foreign "$work/manifest.json")"
    for s in $made_secrets; do
        have="$("${kube[@]}" get "secret/$s" -o 'jsonpath={.metadata.labels.trial}' 2>/dev/null)" || continue
        [ "$have" = "$name" ] || clash="$clash secret/$s"
    done
    [ -z "$(echo "$clash" | tr -d ' \n')" ] || die "these are in $namespace and are not this trial's, so it does not start: $(echo $clash)"
    # Room in the quota for the trial's pods and one task's, unless it is up already.
    if ! "${kube[@]}" get "deployment/${pre}dispatcher" >/dev/null 2>&1; then
        short="$(TRIAL_QUOTA="$("${kube[@]}" get resourcequota -o json)" TRIAL_LIMITS="$("${kube[@]}" get limitrange -o json)" python3 -c "$quota_py"'
import os
d = defaults(os.environ["TRIAL_LIMITS"])
need = {}
for o in json.load(sys.stdin)["items"]:
    spec = o.get("spec", {})
    if o["kind"] in ("Deployment", "StatefulSet"):
        add(need, pod_use(spec["template"]["spec"], d), spec.get("replicas", 1))
    elif o["kind"] == "CronJob" and o["metadata"]["name"].endswith("-probe"):
        add(need, pod_use(spec["jobTemplate"]["spec"]["template"]["spec"], d))
for k, (hard, used) in sorted(quotas(os.environ["TRIAL_QUOTA"]).items()):
    if need.get(k, 0) > hard - used:
        print("%s: it needs %s, and %s of %s is free" % (k, show(k, need[k]), show(k, max(hard - used, 0)), show(k, hard)))
' < "$work/manifest.json")"
        [ -z "$short" ] || { "$0" "$context" list >&2 || true; die "the namespace's quota has no room for this trial, so it does not start: $(echo $short). Take down a trial of your own (down), or wait for another to go"; }
    fi
    # The secrets as a deploy makes them, by the same code; and the move of
    # an old-style one, which a deploy does before it applies.
    secret_was="$("${kube[@]}" get secret ${pre}dispatcher-tokens -o 'jsonpath={.metadata.resourceVersion}' 2>/dev/null || true)"
    # From another checkout, what is there is left as it is: that checkout's
    # deploy would not move it (the way back of deploy/RECOVERY.md).
    if [ "$src" = . ] || ! "${kube[@]}" get secret ${pre}dispatcher-tokens >/dev/null 2>&1; then
        deploy_sh secrets
    fi
    [ -z "${TRIAL_PROXY:-}" ] || proxy_secrets
    if [ "${3:-}" = --old-secret ]; then
        # In its place, one in the form a deploy made before ADR 0051: the
        # owner's token in the clear, and in the file, as the owner had it.
        owner="$(openssl rand -hex 24)" agent="$(openssl rand -hex 24)" backup="$(openssl rand -hex 24)" host="$(openssl rand -hex 24)"
        (umask 077 && printf '%s\n' "$owner" > "$work/dispatcher-owner.token")
        "${kube[@]}" delete secret ${pre}dispatcher-tokens >/dev/null
        "${kube[@]}" apply -f - >/dev/null <<EOF
apiVersion: v1
kind: Secret
metadata:
  name: ${pre}dispatcher-tokens
  namespace: $namespace
  labels: {trial: "$name"}
stringData:
  DISPATCHER_TOKENS: "owner=$owner,agent=$agent,backup=$backup"
  owner: "$owner"
  agent: "$agent"
  backup: "$backup"
  host: "$host"
EOF
        echo "made the dispatcher's token secret in its form from before ADR 0051"
    fi
    for s in $made_secrets; do
        "${kube[@]}" label --overwrite "secret/$s" "$label" >/dev/null
        "${kube[@]}" annotate --overwrite "secret/$s" "trial/owner=$holder" >/dev/null
    done
    "${kube[@]}" apply -f "$work/manifest.json" >/dev/null
    # As a deploy does: a dispatcher that was running reads a changed secret only when it starts again.
    if [ "$secret_was" != "$("${kube[@]}" get secret ${pre}dispatcher-tokens -o 'jsonpath={.metadata.resourceVersion}')" ] && [ -n "$secret_was" ]; then
        "${kube[@]}" rollout restart deployment/${pre}dispatcher >/dev/null
    fi
    "${kube[@]}" rollout status statefulset/${pre}cmem --timeout=180s >/dev/null
    "${kube[@]}" rollout status statefulset/${pre}dispatcher-db --timeout=180s >/dev/null
    "${kube[@]}" rollout status deployment/${pre}dispatcher --timeout=180s >/dev/null ||
        { "${kube[@]}" logs deployment/${pre}dispatcher --tail=20 >&2 || true; die "the dispatcher did not start"; }
    if [ -n "${TRIAL_DEFINITION:-}" ]; then
        # The definition's bundle, as a deploy puts it, and a pod that has
        # it as an agent given it does (definition: true, ADR 0056): the
        # memory service's image, which has git and a shell.
        have="$("${kube[@]}" get configmap ${pre}installation -o 'jsonpath={.metadata.labels.trial}' 2>/dev/null)" && [ "$have" != "$name" ] &&
            die "a config map ${pre}installation is in $namespace and is not this trial's"
        deploy_sh definition put
        "${kube[@]}" label --overwrite configmap/${pre}installation "$label" >/dev/null
        # Its routines and commands, as a deploy publishes them.
        deploy_sh definition publish
        for map in routines tools $("${kube[@]}" get configmap -o name 2>/dev/null | sed -n "s|^configmap/${pre}\\(skills.*\\)\$|\\1|p"); do
            ! "${kube[@]}" get configmap "${pre}$map" >/dev/null 2>&1 || "${kube[@]}" label --overwrite "configmap/${pre}$map" "$label" >/dev/null
        done
        "${kube[@]}" apply -f - >/dev/null <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: ${pre}definition-reader
  namespace: $namespace
  labels: {made-by/place: "${DISPATCHER_PLACE:-host}", trial: "$name"}
spec:
  restartPolicy: Never
  containers:
    - name: reader
      image: $memory_image
      command: ["sleep", "86400"]
      env: [{name: HOME, value: /tmp}, {name: AGENT_NAME, value: trial}]
      volumeMounts: [{name: definition, mountPath: /etc/installation, readOnly: true}]
  volumes:
    - name: definition
      configMap: {name: ${pre}installation, optional: true}
EOF
        "${kube[@]}" wait --for=condition=ready pod/${pre}definition-reader --timeout=120s >/dev/null
        echo "the trial has the definition at $TRIAL_DEFINITION, and the pod ${pre}definition-reader has it at /etc/installation"
    fi
    echo "the trial is up in $namespace after $(( $(date +%s) - started ))s"
    ;;
check)
    # The memory service answers, through a port forwarded for the check.
    log="$(mktemp)"
    "${kube[@]}" port-forward service/${pre}cmem :8377 > "$log" 2>&1 &
    forward=$!
    for _ in $(seq 50); do grep -q '^Forwarding from 127' "$log" && break; sleep 0.2; done
    port="$(sed -n 's/^Forwarding from 127\.0\.0\.1:\([0-9]*\) .*/\1/p' "$log" | head -1)"
    ok=0; curl -fsS -m 5 -o /dev/null "http://127.0.0.1:$port/healthz" && ok=1
    kill "$forward" 2>/dev/null; wait "$forward" 2>/dev/null || true; rm -f "$log"
    [ "$ok" = 1 ] || die "the memory service does not answer"
    echo "the memory service answers"
    deploy_sh dispatch status >/dev/null && echo "the dispatcher answers the owner's client"
    id="${pre}probe-$(date +%H%M%S)"
    if ! out="$(deploy_sh dispatch submit "${pre}probe" "$id" 2>&1)"; then
        echo "$out" >&2
        [ "$account" != default ] || die "the dispatcher cannot start a Job here: it runs as the namespace's default account, which may not, and cannot reach the cluster's API (agent.sandbox.trial, ADR 0054)"
        die "the dispatcher did not take the probe task"
    fi
    for _ in $(seq 60); do
        state="$(deploy_sh dispatch status "$id" 2>/dev/null | head -1 || true)"
        case "$state" in *": done"* | *": failed"*) break ;; esac
        sleep 2
    done
    echo "the probe task: ${state:-no answer}"
    ;;
deploy)
    status=0; deploy_sh "${@:3}" || status=$?
    # What the deploy script made with the prefix (a secret, the definition's
    # config map) becomes the trial's, for `down`.
    for obj in $("${kube[@]}" get secrets,configmaps -l '!trial' -o name 2>/dev/null | grep "/$pre" || true); do
        "${kube[@]}" label "$obj" "$label" >/dev/null && "${kube[@]}" annotate --overwrite "$obj" "trial/owner=$holder" >/dev/null
    done
    exit "$status"
    ;;
down)
    # Another's trial only when its name is said.
    if [ -n "${3:-}" ] && [ "$3" != "$name" ]; then
        name="$3" label="trial=$3" work=".local/trial/$3"
        "${kube[@]}" get "$kinds" -l "$label" -o name 2>/dev/null | grep -q . || die "no trial $name is up in $namespace"
        echo "taking down the trial $name, which is not this session's"
    fi
    started=$(date +%s)
    # The trial's dispatcher goes first, with its pods, so that none makes
    # another volume while the rest is labelled and deleted.
    "${kube[@]}" delete deployments -l "$label" --cascade=foreground --wait=true --timeout=120s >/dev/null
    # A session's volume made by a dispatcher built before it labelled them
    # (ADR 0099) is known by the trial's pods that mount it: it is the trial's.
    for claim in $("${kube[@]}" get pods -l "$label" -o 'jsonpath={range .items[*]}{range .spec.volumes[*]}{.persistentVolumeClaim.claimName}{"\n"}{end}{end}' 2>/dev/null | grep '^session-' | sort -u); do
        [ "$("${kube[@]}" get persistentvolumeclaim "$claim" -o 'jsonpath={.metadata.labels.lifecycle}/{.metadata.labels.trial}' 2>/dev/null)" = session/ ] || continue
        "${kube[@]}" label persistentvolumeclaim "$claim" "$label" >/dev/null || true
    done
    "${kube[@]}" delete "$kinds" -l "$label" --wait=true --timeout=120s >/dev/null
    # A sign-in the trial was given (TRIAL_CODEX_SIGNIN) goes with it.
    "${kube[@]}" delete secrets -l "codex-$label" --ignore-not-found >/dev/null 2>&1 || true
    left="$("${kube[@]}" get "$kinds" -l "$label" -o name 2>/dev/null)"
    [ -z "$left" ] || die "still there: $(echo $left)"
    rm -rf "$work"
    echo "took the trial down in $(( $(date +%s) - started ))s, and removed $work; its latest images stay in $registry, as $name-NAME:trial"
    ;;
*)
    die "say: up [--old-secret], check, deploy ..., down [NAME], list or name"
    ;;
esac
