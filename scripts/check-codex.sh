#!/usr/bin/env bash
# M8: Codex under a ChatGPT plan through an installation's egress proxy (ADR
# 0148, decision 2; egress.codex): the alarm against the real backend, run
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
#   - the proxy's log has the turn's requests, counted, and what it read of
#     their use is what Codex said the turn used; the plan's usage was
#     refused, the account's settings answered by the proxy itself, and the
#     plan's kind taken off every answer.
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
field() { python3 -I -c 'import json,sys; print(json.loads(sys.argv[1]).get(sys.argv[2]))' "$1" "$2"; }
# The renewal's status as this says it: no plan's kind.
plainly() { python3 -I -c 'import json,sys; d=json.loads(sys.argv[1] or "{}"); d.pop("plan", None); print(json.dumps(d))' "$1" 2>/dev/null || echo "unreadable"; }

spec="$("${kube[@]}" get deployment egress -o json)" || die "no egress proxy in $namespace"
secret="$(python3 -I -c '
import json, sys
spec = json.load(sys.stdin)["spec"]["template"]["spec"]
if not any(c["name"] == "renew-codex" for c in spec["containers"]):
    sys.exit(0)
print(next((v["secret"]["secretName"] for v in spec.get("volumes", []) if v["name"] == "seed-codex"), "-"))
' <<<"$spec")"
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
    [ "$(field "${status:-{\}}" account_known 2>/dev/null)" = True ] && "${kube[@]}" logs deployment/egress -c renew-codex --tail=50 2>/dev/null | grep -q "renewed at" && break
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

# At the proxy: the turn's requests counted, their use as Codex said it, the
# plan's usage refused, the account's settings answered here.
said="$(grep -F 'codex-check: a turn of codex exec was answered' <<<"$out" | sed 's/.*usage //')"
tmp="${TMPDIR:-/tmp}/check-codex.$$"
reckon() {
    python3 -I -c '
import re, sys
lines = [l for l in sys.stdin.read().splitlines() if l]
field = lambda l, k: (re.search(r" %s=(\S+)" % re.escape(k), l) or [None, "-"])[1]
counted = [l for l in lines if " counted=yes " in l and " status=200 " in l]
used = [l for l in counted if field(l, "input_tokens").isdigit() and field(l, "output_tokens").isdigit()]
if not used:
    sys.exit("no counted answer carried its use (input_tokens, output_tokens)")
if not any(" GET chatgpt.com/backend-api/wham/usage " in l and " status=403 " in l for l in lines):
    sys.exit("the plan%ss usage was not refused" % chr(39))
if not any(" GET chatgpt.com/backend-api/wham/settings/user " in l and " counted=answered " in l and " status=200 " in l for l in lines):
    sys.exit("the account%ss settings were not answered by the proxy itself" % chr(39))
if any(field(l, "x-codex-plan-type") != "-" for l in lines):
    sys.exit("an answer reached a pod with the plan%ss kind (x-codex-plan-type): the proxy did not take it off" % chr(39))
total = lambda k: sum(int(field(l, k)) for l in used if field(l, k).isdigit())
names = {"input_tokens": "input_tokens", "cached_tokens": "cached_input_tokens", "output_tokens": "output_tokens", "reasoning_tokens": "reasoning_output_tokens"}
for k, theirs in names.items():
    n = sum(int(x) for x in re.findall(r"\b%s=(\d+)" % theirs, sys.argv[1]))
    if total(k) != n:
        sys.exit("the proxy read %s=%d from the answers, and Codex said its turn used %d" % (k, total(k), n))
print("%d counted request(s) to the model answered, which used what Codex said: input %d (of it cached %d), output %d (of it reasoning %d); the plan%ss usage refused, the account%ss settings answered by the proxy, the plan%ss kind on no answer" % (
    len(used), total("input_tokens"), total("cached_tokens"), total("output_tokens"), total("reasoning_tokens"), chr(39), chr(39), chr(39)))
' "$said" <<<"$seen" > "$tmp" 2>&1
}
# The proxy writes its log out every ten seconds: asked until it agrees, for half a minute.
seen="" agreed=""
for _ in 1 2 3 4 5 6; do
    sleep 6
    seen="$("${kube[@]}" logs deployment/egress -c envoy --since-time="$since" | grep "egress credential=codex " || true)"
    if [ -n "$seen" ] && reckon; then agreed=1; break; fi
done
[ -n "$agreed" ] || { why="$(cat "$tmp" 2>/dev/null)"; rm -f "$tmp"; die "the proxy's log does not say what was asked for: $why; its lines:
$(tail -8 <<<"$seen")"; }
step "seen at the proxy: $(cat "$tmp")"
rm -f "$tmp"
echo "Codex runs under the plan through the proxy of $namespace: the renewal holds the sign-in, a pod holds none and learns no account, and a turn is answered"
