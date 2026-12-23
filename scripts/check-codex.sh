#!/usr/bin/env bash
# M8: Codex under a ChatGPT plan through an installation's egress proxy (ADR
# 0148, decisions 2 and 3; egress.codex): the alarm against the real backend, run
# after every change of the pinned release (deploy/agent/codex-release) and,
# in the pod's part, on a schedule. What is tried:
#
#   - the renewal beside the proxy holds the sign-in: it took it from the
#     secret, its token has not run out, no renewal was refused;
#   - the secret is mounted in that one container and in no other pod's,
#     and in no pod's environment;
#   - a run of the agent CODEX_CHECK_AGENT (codex-check unless said; an
#     entry with `command: [codex-check]`) passes: the pod holds no
#     credential and learns no account from the plan's host, and a turn of
#     `codex exec` is answered (deploy/agent/codex-check says the rest); its
#     pod mounts and names no credential;
#   - the meter's records (model.usage of the agent, provider codex) have
#     the turn's requests, and what they say of their use is what Codex said
#     the turn used (input: input_tokens and cache_read_input_tokens; of it
#     cached: cache_read_input_tokens; output: output_tokens; of it
#     reasoning: output_tokens_details.reasoning_tokens); the plan's usage was
#     refused and the account's settings answered by the meter (ADR 0148,
#     decision 3), and the proxy's log of the plan's host has the plan's
#     kind on no answer.
#
# It spends a little of the plan: one short turn, two to four requests.
#
#   scripts/check-codex.sh CONTEXT          checks
#   scripts/check-codex.sh CONTEXT renew    renews the sign-in now (the refresh token is spent and
#                                           its successor kept), then checks
#
# Where egress.codex is not on in the installation, there is nothing to
# check: it says so and ends well. The namespace is carman unless
# CARMAN_NAMESPACE names another, as for scripts/deploy.sh.
#
# The sign-in is a person's own, made on their machine and put in the
# secret egress.codex.secret names (codex-sign-in) by them:
#
#   export CODEX_HOME="$(mktemp -d)"; codex login
#   kubectl --context CONTEXT -n NAMESPACE create secret generic codex-sign-in --from-file=auth.json=/dev/stdin < "$CODEX_HOME/auth.json"
#   rm -rf "$CODEX_HOME"
#
# or taken over from a renewal that holds one (ADR 0147, "The sign-in after
# the trial"); never put in two places that renew.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_only codex

cd "$(dirname "$0")/.."
die() { echo "check-codex: $*" >&2; exit 1; }
context="${1:-}" renew="${2:-}"
[ -n "$context" ] || die "say: scripts/check-codex.sh CONTEXT [renew]"
[ -z "$renew" ] || [ "$renew" = renew ] || die "say: scripts/check-codex.sh CONTEXT [renew]"
namespace="${CARMAN_NAMESPACE:-carman}"
kube=(kubectl --context "$context" --namespace "$namespace")
agent="${CODEX_CHECK_AGENT:-codex-check}"
step() { echo "ok: $*"; }
# Of the proxy's Deployment (JSON on stdin), the secret the renewal codex
# takes its sign-in from: nothing where there is no renewal codex, - where
# it has no volume for one. The renewals are sidecars (initContainers, ADR
# 0178) and were containers before it: looked for in both. scripts/test.sh
# runs this on the chart as rendered.
codex_seed() {
    python3 -I -c '
import json, sys
spec = json.load(sys.stdin)["spec"]["template"]["spec"]
if not any(c["name"] == "renew-codex" for c in spec.get("initContainers", []) + spec["containers"]):
    sys.exit(0)
print(next((v["secret"]["secretName"] for v in spec.get("volumes", []) if v["name"] == "seed-codex"), "-"))
'
}
field() { python3 -I -c 'import json,sys; print(json.loads(sys.argv[1]).get(sys.argv[2]))' "$1" "$2"; }
# The renewal's status as this says it: no plan's kind.
plainly() { python3 -I -c 'import json,sys; d=json.loads(sys.argv[1] or "{}"); d.pop("plan", None); print(json.dumps(d))' "$1" 2>/dev/null || echo "unreadable"; }

spec="$("${kube[@]}" get deployment egress -o json)" || die "no egress proxy in $namespace"
secret="$(codex_seed <<<"$spec")"
if [ -z "$secret" ]; then
    echo "check-codex: skipped: egress.codex is not on in $namespace (the proxy has no renewal codex)"
    exit 0
fi
[ "$secret" != - ] || die "the renewal codex has no secret to take the sign-in from (no volume seed-codex)"
credential() { "${kube[@]}" exec deployment/egress -c renew-codex -- codex-credential "$@"; }

# The renewal holds the sign-in: taken from the secret, handed to the proxy.
# Said without a token, and without the plan's kind: the installation's label.
status=""
for _ in $(seq 40); do
    status="$(credential status 2>/dev/null || true)"
    [ "$(field "${status:-{\}}" account_known 2>/dev/null)" = True ] && "${kube[@]}" logs deployment/egress -c renew-codex --tail=50 2>/dev/null | grepq "renewed at" && break
    sleep 5
done
[ "$(field "${status:-{\}}" account_known 2>/dev/null)" = True ] ||
    die "the renewal beside the proxy holds no sign-in (status: $(plainly "$status")); the head of this script says how one is put in the secret $secret"
[ -z "$(field "$status" failed)" ] || die "a renewal of the sign-in was refused, and it may be spent (a new one is then needed): $(field "$status" failed)"
[ "$(field "$status" seconds_left)" -gt 0 ] 2>/dev/null || die "the sign-in's token has run out and was not renewed: $(plainly "$status")"
step "the proxy's renewal holds the sign-in (account $(field "$status" account), taken $(field "$status" taken), its token good until $(field "$status" expires), renewed $(field "$status" refreshes) time(s) here)"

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
    [ "$(field "$status" refreshes)" -gt "$before" ] || die "the renewal did not renew in five minutes: $("${kube[@]}" logs deployment/egress -c renew-codex --tail=5 2>&1)"
    sleep 5  # the proxy reads the new token's file within a moment
    step "the renewal renewed the sign-in when asked: a new token good until $(field "$status" expires) (it was $was), a new refresh token kept: $(field "$status" rotated)"
fi

# The secret: in the renewal's container, and in no other container or
# pod's environment in the namespace.
python3 -I -c '
import json, sys
secret = sys.argv[1]
wrong = []
for pod in json.load(sys.stdin)["items"]:
    name, spec = pod["metadata"]["name"], pod["spec"]
    vols = set()
    for v in spec.get("volumes", []):
        named = [(v.get("secret") or {}).get("secretName")] + [(s.get("secret") or {}).get("name") for s in (v.get("projected") or {}).get("sources", [])]
        if secret in named:
            vols.add(v["name"])
    egress = (pod["metadata"].get("labels") or {}).get("app") == "egress"
    for c in spec["containers"] + spec.get("initContainers", []) + spec.get("ephemeralContainers", []):
        mounts = [m["name"] for m in c.get("volumeMounts", []) if m["name"] in vols]
        if mounts and not (egress and c["name"] == "renew-codex"):
            wrong.append("%s/%s mounts it" % (name, c["name"]))
        if any((f.get("secretRef") or {}).get("name") == secret for f in c.get("envFrom", [])) or \
           any(((e.get("valueFrom") or {}).get("secretKeyRef") or {}).get("name") == secret for e in c.get("env", [])):
            wrong.append("%s/%s has it in its environment" % (name, c["name"]))
if wrong:
    sys.exit("the sign-in is where it should not be: " + "; ".join(wrong))
' "$secret" <<<"$("${kube[@]}" get pods -o json)" || die "the secret $secret is not held to the renewal"
step "the secret $secret is mounted in the renewal's container alone, and in no pod's environment"

# The pod's part: a run of the agent that runs codex-check, as its schedule runs it.
"${kube[@]}" get cronjob "agent-$agent" >/dev/null 2>&1 ||
    die "no agent $agent here (cronjob/agent-$agent): an entry with command: [codex-check] runs the pod's part (CODEX_CHECK_AGENT names another)"
since="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
job="agent-$(printf %s "$agent" | cut -c1-40)-check-$(date -u +%H%M%S)"
"${kube[@]}" create job "$job" "--from=cronjob/agent-$agent" >/dev/null
ended=""
for _ in $(seq 360); do
    ended="$("${kube[@]}" get "job/$job" -o 'jsonpath={.status.conditions[?(@.status=="True")].type}')"
    case " $ended " in *" Complete "*|*" Failed "*) break ;; esac
    sleep 5
done
case " $ended " in *" Complete "*|*" Failed "*) ;; *) die "the run $job neither ended nor failed in thirty minutes" ;; esac
out="$("${kube[@]}" logs "job/$job" --tail=-1 | grep '^codex-check: ' || true)"
[ -n "$out" ] || die "the run $job said nothing: $("${kube[@]}" logs "job/$job" --tail=20 2>&1)"
python3 -I -c '
import json, sys
auth = sys.argv[1]
for pod in json.load(sys.stdin)["items"]:
    for v in pod["spec"].get("volumes", []):
        named = [(v.get("secret") or {}).get("secretName")] + [(s.get("secret") or {}).get("name") for s in (v.get("projected") or {}).get("sources", [])]
        if auth in named:
            sys.exit("the pod mounts the sign-in")
    for c in pod["spec"]["containers"] + pod["spec"].get("initContainers", []):
        for e in c.get("env", []):
            if e["name"] in ("OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_ACCESS_TOKEN"):
                sys.exit("the pod has %s in its environment" % e["name"])
' "$secret" <<<"$("${kube[@]}" get pods -l "job-name=$job" -o json)" || die "a credential is in the pod of $job"
last="$(tail -1 <<<"$out")"
[ "${last#codex-check: ok:}" != "$last" ] && [[ " $ended " != *" Failed "* ]] || die "the pod's part failed ($job):
$out"
step "the pod's part passed in $job:
$(sed 's/^codex-check: /      /' <<<"$out")"

# At the meter (ADR 0148, decision 3): the turn's requests counted to the
# agent as the second provider's, their use what Codex said the turn used;
# the plan's usage refused and the account's settings answered by the meter
# (it says so in the pod's part, and its records count them aside); and,
# in the proxy's log of the plan's host, the plan's kind on no answer.
said="$(grep -F 'codex-check: a turn of codex exec was answered' <<<"$out" | sed 's/.*usage //')"
tmp="${TMPDIR:-/tmp}/check-codex.$$"
reckon() {
    python3 -I -c '
import json, re, sys
said, agent, since, records, lines = sys.argv[1], sys.argv[2], sys.argv[3], sys.stdin.read().splitlines(), sys.argv[4].splitlines()
ours = []
for l in records:
    f = l.split(None, 5)
    if len(f) < 6 or f[2] != "model.usage" or f[1] < since:
        continue
    try:
        d = json.loads(f[5])
    except ValueError:
        continue
    if d.get("agent") == agent and d.get("provider") == "codex":
        ours.append(d)
turns = [d for d in ours if d.get("model") and d.get("tokens")]
if not turns:
    sys.exit("no model.usage of the agent %s with provider codex and its use since %s" % (agent, since))
total = lambda k: sum(int((d.get("tokens") or {}).get(k, 0)) for d in turns)
theirs = lambda k: sum(int(x) for x in re.findall(r"\b%s=(\d+)" % k, said))
mine = {"input": total("input_tokens") + total("cache_read_input_tokens"), "cached": total("cache_read_input_tokens"),
        "output": total("output_tokens"), "reasoning": total("output_tokens_details.reasoning_tokens")}
codex = {"input": theirs("input_tokens"), "cached": theirs("cached_input_tokens"), "output": theirs("output_tokens"), "reasoning": theirs("reasoning_output_tokens")}
for k in mine:
    if mine[k] != codex[k]:
        sys.exit("the meter recorded %s %d of the turn, and Codex said its turn used %d (the meter: %s)" % (k, mine[k], codex[k], json.dumps([d.get("tokens") for d in turns])))
requests = sum(int(d.get("requests", 0)) for d in turns)
unpassed = sum(int(d.get("unpassed", 0)) for d in ours)
side = sum(int(d.get("side", 0)) for d in ours)
if unpassed < 1:
    sys.exit("the meter recorded no request of the agent%ss refused at the plan%ss host (unpassed), and the pod%ss part asked the plan%ss usage" % ((chr(39),) * 4))
if side < 2:
    sys.exit("the meter recorded %d request(s) of the agent%ss aside (side: the model list, the account%ss settings), not 2 or more" % (side, chr(39), chr(39)))
# The proxy hands the plan%ss host to the meter; its log of it says the answers as the pod had them.
if not any(" GET chatgpt.com/backend-api/wham/usage " in l and " status=403 " in l for l in lines):
    sys.exit("the proxy%ss log of the plan%ss host has no refusal of the plan%ss usage" % ((chr(39),) * 3))
if not any(" GET chatgpt.com/backend-api/wham/settings/user " in l and " status=200 " in l for l in lines):
    sys.exit("the proxy%ss log of the plan%ss host has no answer of the account%ss settings" % ((chr(39),) * 3))
if any(" x-codex-plan-type=-" not in l for l in lines):
    sys.exit("an answer reached a pod with the plan%ss kind (x-codex-plan-type): the meter did not take it off" % chr(39))
print("the meter counted %d request(s) of the turn to %s as the second provider%ss, which used what Codex said: input %d (of it cached %d), output %d (of it reasoning %d); %d refused and %d aside (the model list, the account%ss settings, which it answered); the plan%ss kind on none of the %d answers at the plan%ss host" % (
    requests, agent, chr(39), mine["input"], mine["cached"], mine["output"], mine["reasoning"], unpassed, side, chr(39), chr(39), len(lines), chr(39)))
' "$said" "$agent" "$since" "$seen" <<<"$records" > "$tmp" 2>&1
}
# The meter sends a tally when its agent's pod is idle a while (two
# minutes as shipped, five at most): asked until it agrees, for eight minutes.
records="" seen="" agreed=""
for _ in $(seq 48); do
    sleep 10
    records="$(scripts/deploy.sh "$context" dispatch log --type model.usage --last 300 2>/dev/null || true)"
    seen="$("${kube[@]}" logs deployment/egress -c envoy --since-time="$since" | grep " egress codex " || true)"
    if reckon; then agreed=1; break; fi
done
[ -n "$agreed" ] || { why="$(cat "$tmp" 2>/dev/null)"; rm -f "$tmp"; die "the meter's records do not say what was asked for: $why; the proxy's lines of the plan's host:
$(tail -8 <<<"$seen")"; }
step "seen at the meter: $(cat "$tmp")"
rm -f "$tmp"
echo "Codex runs under the plan through the proxy of $namespace: the renewal holds the sign-in, a pod holds none and learns no account, and a turn is answered"
