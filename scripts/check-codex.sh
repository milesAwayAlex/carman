#!/usr/bin/env bash
# Codex under a ChatGPT plan, in a trial and nowhere else (ADR
# new-codex-trial): the trial's egress proxy holds a person's sign-in and
# renews it, a pod of the trial runs `codex exec` with a placeholder, and the
# proxy caps and records what goes to the plan's backend. What is tried:
# the proxy has the sign-in and the pod has none; a turn with memory by
# AGENTS.md completes (a word put in memory is found and written); a turn
# with today's two hooks completes, and which of their calls Codex took is
# said; whether Codex's own sandbox starts in the pod is said; and the
# requests were seen at the proxy, each with its use and the plan's standing.
# It spends a little of the plan: two short turns, some ten requests.
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-codex.sh CONTEXT          stands the trial up, checks, and leaves it up
#   TRIAL_AGENT_BASE=IMAGE scripts/check-codex.sh CONTEXT renew    renews the sign-in now (the refresh token is
#                                                                  spent and its successor kept), then checks
#   scripts/trial.sh CONTEXT down                                  afterwards; the sign-in goes with the trial
#
# The sign-in is a person's own, made on their machine and put in the secret
# codex-trial-auth (TRIAL_CODEX_AUTH) of the trial's namespace by them:
#
#   export CODEX_HOME="$(mktemp -d)"; codex login
#   kubectl --context CONTEXT -n NAMESPACE create secret generic codex-trial-auth --from-file=auth.json=/dev/stdin < "$CODEX_HOME/auth.json"
#   rm -rf "$CODEX_HOME"
#
# Without that secret there is nothing to check, and this says so and ends well.
set -euo pipefail

cd "$(dirname "$0")/.."
die() { echo "check-codex: $*" >&2; exit 1; }
context="${1:-}" renew="${2:-}"
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-codex.sh CONTEXT [renew]"
[ -z "$renew" ] || [ "$renew" = renew ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-codex.sh CONTEXT [renew]"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
auth="${TRIAL_CODEX_AUTH:-codex-trial-auth}"
step() { echo "ok: $*"; }
has() { grep -qF -- "$2" <<<"$1" || die "expected \"$2\" in:
$1"; }

there="$("${kube[@]}" get secret "$auth" --ignore-not-found -o 'jsonpath={.metadata.name}/{.metadata.labels.codex-trial}')" || die "the cluster did not say whether the secret $auth is in $namespace"
if [ -z "$there" ]; then
    echo "check-codex: skipped: no sign-in to try with (no secret $auth in $namespace); the head of this script says how one is put there"
    exit 0
fi
# A sign-in has one refresher: another trial's is not taken.
whose="${there#*/}"
[ -z "$whose" ] || [ "$whose" = "$name" ] || die "the sign-in in the secret $auth is the trial $whose's; a sign-in has one refresher, so this trial ($name) does not take it"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an agent image for Codex to be laid over"

TRIAL_CODEX=1 TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_PROXY_HOSTS=chatgpt.com TRIAL_VALUES=deploy/codex-trial/values.yaml scripts/trial.sh "$context" up | tail -1
"${kube[@]}" rollout status "deployment/${pre}egress" --timeout=240s >/dev/null
# The memory the turns ask: `up` may have made it again with this build.
"${kube[@]}" rollout status "statefulset/${pre}cmem" --timeout=240s >/dev/null
credential() { "${kube[@]}" exec "deployment/${pre}egress" -c renew-codex -- codex-credential "$@"; }
field() { python3 -I -c 'import json,sys; print(json.loads(sys.argv[1]).get(sys.argv[2]))' "$1" "$2"; }

# The proxy has the sign-in: the renewal took it from the secret and handed
# the proxy its token and the account's id. Said without either.
status=""
for _ in $(seq 60); do
    status="$(credential status 2>/dev/null || true)"
    [ "$(field "${status:-{\}}" account_known 2>/dev/null)" = True ] && "${kube[@]}" logs "deployment/${pre}egress" -c renew-codex --tail=50 2>/dev/null | grep -q "renewed at" && break
    sleep 3
done
"${kube[@]}" logs "deployment/${pre}egress" -c renew-codex --tail=50 | grep -q "renewed at" ||
    die "the renewal beside the proxy has no sign-in to hand it: $("${kube[@]}" logs "deployment/${pre}egress" -c renew-codex --tail=5 2>&1)"
[ "$(field "$status" seconds_left)" -gt 0 ] 2>/dev/null || die "the sign-in's token has run out and was not renewed: $status"
step "the trial's proxy holds the sign-in (plan $(field "$status" plan), its token good until $(field "$status" expires), renewed $(field "$status" refreshes) time(s) here)"

if [ "$renew" = renew ]; then
    # The refresh token is spent and what comes back is kept: one refresher.
    before="$(field "$status" refreshes)" was="$(field "$status" expires)"
    credential refresh >/dev/null
    for _ in $(seq 60); do
        status="$(credential status)"
        [ "$(field "$status" refreshes)" -gt "$before" ] && break
        [ -z "$(field "$status" failed)" ] || die "the renewal was refused, and the sign-in may be spent (a new one is then needed): $(field "$status" failed)"
        sleep 5
    done
    [ "$(field "$status" refreshes)" -gt "$before" ] || die "the renewal did not renew in five minutes: $("${kube[@]}" logs "deployment/${pre}egress" -c renew-codex --tail=5 2>&1)"
    sleep 5  # the proxy reads the new token's file within a moment
    step "the renewal renewed the sign-in when asked: a new token good until $(field "$status" expires) (it was $was), a new refresh token kept: $(field "$status" rotated)"
fi

# The runs, in a pod of the trial's agent: a job, as an agent's run is.
since="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
job="${pre}agent-codex-$(date -u +%H%M%S)"
"${kube[@]}" create job "$job" "--from=cronjob/${pre}agent-codex" >/dev/null
ended=""
for _ in $(seq 180); do
    ended="$("${kube[@]}" get "job/$job" -o 'jsonpath={.status.conditions[?(@.status=="True")].type}')"
    case " $ended " in *" Complete "*|*" Failed "*) break ;; esac
    sleep 5
done
case " $ended " in *" Complete "*|*" Failed "*) ;; *) die "the run $job neither ended nor failed in fifteen minutes" ;; esac
out="$("${kube[@]}" logs "job/$job" --tail=-1 | grep '^codex-trial: ' || true)"
[ -n "$out" ] || die "the run $job said nothing: $("${kube[@]}" logs "job/$job" --tail=20 2>&1)"
said() { grep -F -- "codex-trial: $1: " <<<"$out" | sed "s/^codex-trial: $1: //"; }

# No credential in the pod: nothing of the sign-in is mounted or in its
# environment, and Codex's own file there held the placeholder before and after.
spec="$("${kube[@]}" get pods -l "job-name=$job" -o json)"
python3 -I -c '
import json, sys
auth = sys.argv[1]
for pod in json.load(sys.stdin)["items"]:
    for v in pod["spec"].get("volumes", []):
        named = [(v.get("secret") or {}).get("secretName")] + [(s.get("secret") or {}).get("name") for s in (v.get("projected") or {}).get("sources", [])]
        if auth in named:
            sys.exit("the pod mounts the sign-in")
    for c in pod["spec"]["containers"] + pod["spec"].get("initContainers", []):
        if any((f.get("secretRef") or {}).get("name") == auth for f in c.get("envFrom", [])):
            sys.exit("the pod has the sign-in in its environment (envFrom)")
        for e in c.get("env", []):
            if e["name"] in ("OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_ACCESS_TOKEN") or (e.get("valueFrom", {}).get("secretKeyRef") or {}).get("name") == auth:
                sys.exit("the pod has %s in its environment" % e["name"])
' "$auth" <<<"$spec" || die "a credential is in the pod"
# A run that could not put its word in memory asked for no turn, and says so.
none="$(grep -F "codex-trial: the word was not put in memory" <<<"$out" || true)"
[ -z "$none" ] || die "the run $job made no turn: $none"
has "$(said agents)" "sign-in-in-the-pod=placeholder"
has "$(said hooks)" "sign-in-in-the-pod=placeholder"
step "the pod has no credential: the sign-in is not mounted or in its environment, and Codex's own file there is the placeholder before and after the turns"

has "$(said agents)" "exit=0 completed=1"
has "$(said agents)" "word-written=yes"
recalled="$(said agents | sed -n 's/^memory //p')"
grep -q "cmem-recall=[1-9]" <<<"$recalled" || die "the word was written, but no command of the turn asked memory for it: $recalled"
step "a turn of codex exec with memory by AGENTS.md completed: the word the run put in memory was asked of cmem in the shell and written ($recalled; $(said agents | grep '^usage ' || echo 'no usage said'))"

has "$(said hooks)" "exit=0 completed=1"
calls="$(said hooks | grep '^hook ' || true)"
has "$calls" "hook SessionStart"
step "a turn with today's two hooks completed (the word written: $(said hooks | sed -n 's/.*word-written=\([a-z]*\).*/\1/p'); $(said hooks | sed -n 's/^memory //p')); each hook's calls and whether what it printed reached the model, then the fields each event handed a hook:
$(sed 's/^hook /      /' <<<"$calls")
$(said hooks | sed -n 's/^handed /      /p')"
step "Codex's own sandbox in the pod: $(said sandbox | tr '\n' ' ')"

# At the proxy: each request to the model in the log, with the use its
# answer carried and the plan's standing from its headers.
tmp="${TMPDIR:-/tmp}/check-codex.$$"
reckon() {
    python3 -I -c '
import re, sys
lines = [l for l in sys.stdin.read().splitlines() if l]
field = lambda l, k: (re.search(r" %s=(\S+)" % re.escape(k), l) or [None, "-"])[1]
used = [l for l in lines if field(l, "input_tokens").isdigit() and field(l, "output_tokens").isdigit()]
stood = [l for l in lines if re.fullmatch(r"[0-9.]+", field(l, "x-codex-primary-used-percent"))]
if not used:
    sys.exit("no answer carried its use (input_tokens, output_tokens)")
if not stood:
    sys.exit("no answer carried the plan%ss standing (x-codex-primary-used-percent)" % chr(39))
total = lambda k: sum(int(field(l, k)) for l in used if field(l, k).isdigit())
last = stood[-1]
# What the proxy read is what Codex was told: the sums of its turns, under
# the names each gives them.
names = {"input_tokens": "input_tokens", "cached_tokens": "cached_input_tokens", "output_tokens": "output_tokens", "reasoning_tokens": "reasoning_output_tokens"}
for k, theirs in names.items():
    said = sum(int(n) for n in re.findall(r"\b%s=(\d+)" % theirs, sys.argv[1]))
    if total(k) != said:
        sys.exit("the proxy read %s=%d from the answers, and Codex said its turns used %d" % (k, total(k), said))
print("%d answered request(s) to the model, %d with their use, which is what Codex said its turns used: input %d (of it cached %d), output %d (of it reasoning %d)" % (
    len(lines), len(used), total("input_tokens"), total("cached_tokens"), total("output_tokens"), total("reasoning_tokens")))
print("the plan%ss standing on the last: %s%% of a window of %s minutes, %s%% of one of %s minutes" % (chr(39),
    field(last, "x-codex-primary-used-percent"), field(last, "x-codex-primary-window-minutes"),
    field(last, "x-codex-secondary-used-percent"), field(last, "x-codex-secondary-window-minutes")))
' "$(said agents | grep '^usage '; said hooks | grep '^usage ')" <<<"$counted" > "$tmp" 2>&1
}
# The proxy writes its log out every ten seconds: it is asked until its
# sums are Codex's, for half a minute.
seen="" counted="" agreed=""
for _ in 1 2 3 4 5 6; do
    sleep 6
    seen="$("${kube[@]}" logs "deployment/${pre}egress" -c envoy --since-time="$since" | grep "egress credential=codex " || true)"
    counted="$(grep " status=200 .* counted=yes " <<<"$seen" || true)"
    if [ -n "$counted" ] && reckon; then agreed=1; break; fi
done
[ -n "$counted" ] || die "the proxy's log has no answered request to the model since $since; it has:
$(tail -20 <<<"$seen")"
[ -n "$agreed" ] || { why="$(cat "$tmp")"; rm -f "$tmp"; die "the proxy's log does not say what was asked for: $why; its lines:
$(tail -5 <<<"$counted")"; }
step "seen at the proxy: $(sed -n 1p "$tmp"); $(sed -n 2p "$tmp")"
rm -f "$tmp"
other="$(grep -v " counted=yes " <<<"$seen" | sed -n 's/.* \([A-Z]*\) chatgpt.com\(\/[^ ?]*\).* status=\([0-9]*\) .*/\1 \2 \3/p' | sort | uniq -c | tr '\n' ';' || true)"
refused="$(grep -c " status=429 .* counted=yes " <<<"$seen" || true)"
echo "    also asked of the plan's host, and not counted: ${other:-nothing}; refused by the proxy's cap: $refused"
echo "Codex ran under the plan through the trial $name's proxy; take it down, and the sign-in with it, with: scripts/trial.sh $context down"
