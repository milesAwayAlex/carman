#!/usr/bin/env bash
# Sessions bound to accounts, in shadow (ADR new-sessions-bound-to-accounts),
# end to end in a trial with its own proxy and meter in front of the
# stand-in for the model's API, and two made-up accounts there. The meter
# holds one account, as told; beside it, it works out where each session
# would be and records it. Tried:
#
#   1. a check of the quota (one token) binds nothing; a session's first
#      message places it: on the account whose week ends soonest, both
#      having a five-hour window;
#   2. the order: an account whose five-hour window is at its ceiling takes
#      no new session, and one whose answers carry no five-hour window
#      comes after one whose do;
#   3. the API refuses the bound account's five-hour window: the session
#      moves, once, the account rests until the reset the answer named and
#      takes no new session meanwhile, and does again after;
#   4. a binding lapses after its time, and the session is placed anew;
#   5. the meter is restarted: bindings and the rest are taken up;
#   6. all the while every request went out on the account held, and
#      `dispatch account` says what would have been done.
#
#   scripts/check-binding.sh CONTEXT      stands the trial up, checks, and leaves it up
#   scripts/trial.sh CONTEXT down         afterwards
#
# No model is asked and nothing is spent.
set -euo pipefail

cd "$(dirname "$0")/.."
die() { echo "check-binding: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: scripts/check-binding.sh CONTEXT"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
step() { echo "ok: $*"; }
has() { grep -qF -- "$2" <<<"$1" || die "expected \"$2\" in:
$1"; }

# Short times: a binding lapses after 45 seconds here, not an hour.
values="$(mktemp)"
cat > "$values" <<'YAML'
egress:
  model:
    idle: 5s
    longest: 20s
    accounts:
      enabled: true
      mode: manual
      binding: shadow
      bindingLapse: 45s
      bindingEvery: 5s
YAML
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_ACCOUNTS="second first" TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
rm -f "$values"
"${kube[@]}" rollout status "deployment/${pre}egress" --timeout=180s >/dev/null
"${kube[@]}" rollout status "deployment/${pre}model" --timeout=180s >/dev/null
image="$("${kube[@]}" get deployment "${pre}dispatcher" -o 'jsonpath={.spec.template.spec.containers[0].image}')"
"${kube[@]}" apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: ${pre}caller
  labels: {trial: "$name", app: "${pre}caller", agent: "caller"}
spec:
  containers:
    - name: main
      image: $image
      command: ["sleep", "3600"]
      resources: {requests: {cpu: 10m, memory: 16Mi}, limits: {memory: 64Mi}}
      env:
        - {name: HTTPS_PROXY, value: "http://${pre}egress:3128"}
        - {name: EGRESS_CA, value: /etc/agent/egress/ca.crt}
        - {name: CLAUDE_CODE_OAUTH_TOKEN, value: held-by-the-trial-proxy}
      volumeMounts: [{name: ca, mountPath: /etc/agent/egress, readOnly: true}]
  volumes:
    - name: ca
      configMap: {name: ${pre}egress-ca}
YAML
"${kube[@]}" wait --for=condition=ready "pod/${pre}caller" --timeout=120s >/dev/null
sleep 2   # the network knows a new pod a moment after it starts

owner() { scripts/trial.sh "$context" deploy dispatch "$@"; }
would() { owner log --type model.binding.would --last 200 2>/dev/null || true; }
# The latest thing told of a session, of a kind: waited for.
told() {  # SESSION KIND [SECONDS]
    local out
    for _ in $(seq "${3:-30}"); do
        out="$(would | grep -F "\"session\":\"$1\"" | grep -F "\"kind\":\"$2\"" | tail -1 || true)"
        if [ -n "$out" ]; then echo "$out"; return 0; fi
        sleep 2
    done
    die "nothing told of session $1 of kind $2; the log has:
$(would | cut -c1-300)
the meter's log:
$("${kube[@]}" logs "deployment/${pre}egress" -c meter --tail=20 2>&1)"
}
count() { would | grep -F "\"session\":\"$1\"" | grep -cF "\"kind\":\"$2\"" || true; }
to() { sed -n 's/.*"to":"\([^"]*\)".*/\1/p' <<<"$1"; }
message() { "${kube[@]}" exec "${pre}caller" -- dispatcher stand-in ask --hour --session "$@" 2>&1 || true; }
standin() { "${kube[@]}" exec "${pre}caller" -- sh -c "wget -q -O - $* http://${pre}model:8080$path" 2>&1 || true; }
seen() { path=/stand-in/seen standin; }
standing() { path=/stand-in/standing standin "--header 'content-type: application/json' --post-data '$1'"; }
asked_of() { seen | python3 -c 'import json,sys; print(json.load(sys.stdin).get("by_account", {}).get(sys.argv[1], 0))' "$1"; }
# A reading of the account the proxy does not hold, as the log has one of a
# time it was held.
reading() {  # ACCOUNT WINDOWS-JSON
    owner emit usage.observed --subject claude-haiku-5-5 --data "{\"model\":\"claude-haiku-5-5\",\"account\":\"$1\",\"rate_limit_info\":{\"status\":\"allowed\",\"unifiedWindows\":$2},\"seen\":\"$(date -u +%Y-%m-%dT%H:%M:%SZ)\"}" >/dev/null
    sleep 18   # the meter asks the log every quarter of a minute
}
now="$(date +%s)"

# The proxy is told to hold the second account; both have a five-hour
# window, and the first one's week ends sooner.
owner account hold second 'the trial of bindings' --now >/dev/null
standing '{"account":"second","windows":{"5h":{"utilization":0.2,"reset_in":9000},"7d":{"utilization":0.3,"reset_in":400000}}}'
reading first "{\"five_hour\":{\"utilization\":0.1,\"resetsAt\":$((now + 9000))},\"seven_day\":{\"utilization\":0.4,\"resetsAt\":$((now + 86400))}}"

# 1. The quota check binds nothing; the first message places the session.
out="$("${kube[@]}" exec "${pre}caller" -- dispatcher stand-in ask --session throwaway --max-tokens 1 2>&1 || true)"; has "$out" "status 200"
out="$(message one)"; has "$out" "status 200"
placed="$(told one placed)"
[ "$(to "$placed")" = first ] || die "a session was placed on $(to "$placed"), not on the account whose week ends soonest: $placed"
has "$placed" '"actual":"second"'; has "$placed" '"taking_turns":"'; has "$placed" '"readings":{'
[ "$(count throwaway placed)" = 0 ] || die "the quota check's session was placed: $(would | grep throwaway)"
step "the quota check bound nothing; the session's first message placed it on the account whose week ends soonest (first), and the request went out on the one held (second)"

# 2. The order. The first account's five-hour window at its ceiling: a new
# session goes to the second. Then the first with no five-hour window in
# its answers at all, and room: it comes after the second, which has one.
reading first "{\"five_hour\":{\"utilization\":0.9,\"resetsAt\":$((now + 9000))},\"seven_day\":{\"utilization\":0.4,\"resetsAt\":$((now + 86400))}}"
message two >/dev/null
[ "$(to "$(told two placed)")" = second ] || die "a session was placed on an account whose five-hour window is at its ceiling: $(told two placed)"
reading first "{\"seven_day\":{\"utilization\":0.4,\"resetsAt\":$((now + 86400))}}"
message three >/dev/null
[ "$(to "$(told three placed)")" = second ] || die "an account with no five-hour window was preferred to one with: $(told three placed)"
step "an account at its five-hour ceiling took no new session, and one with no five-hour window came after one with"

# 3. The API refuses the second account's five-hour window, for a minute.
standing '{"account":"second","status":"rejected","windows":{"5h":{"utilization":1,"reset_in":60,"status":"rejected"}}}'
out="$(message two)"; has "$out" "status 429"
moved="$(told two moved)"
[ "$(to "$moved")" = first ] || die "the refused session did not move to the other account: $moved"
has "$moved" '"limit":"five_hour"'; has "$moved" '"standing":{'
refused_at="$(date +%s)"
out="$(message two)"; has "$out" "status 429"
[ "$(count two moved)" = 1 ] || die "the session moved more than once: $(would | grep '"session":"two"')"
message four >/dev/null
[ "$(to "$(told four placed)")" = first ] || die "a new session was placed on the account that rests: $(told four placed)"
# The other session bound there moves at its next request, once.
message three >/dev/null
[ "$(to "$(told three moved)")" = first ] || die "the other session bound to the refused account did not move: $(would | grep '"session":"three"')"
standing '{"account":"second","status":"allowed","windows":{"5h":{"utilization":0.1,"reset_in":9000,"status":"allowed"}}}'
out="$(message two)"; has "$out" "status 200"
while [ $(( $(date +%s) - refused_at )) -lt 66 ]; do sleep 2; done
reading first "{\"five_hour\":{\"utilization\":0.9,\"resetsAt\":$((now + 9000))},\"seven_day\":{\"utilization\":0.4,\"resetsAt\":$((now + 86400))}}"
message five >/dev/null
[ "$(to "$(told five placed)")" = second ] || die "after its reset the account still takes no new session: $(told five placed)"
[ "$(count two moved)" = 1 ] || die "the moved session came back at the reset: $(would | grep '"session":"two"')"
step "at the API's refusal of its five-hour window the sessions bound to the second account moved to the first, once each; it took no new session until the reset the answer named, and did after; none came back"

# 4. A binding lapses 45 seconds after its session's last request here.
told one lapsed 40 >/dev/null
message one >/dev/null
[ "$(count one placed)" = 2 ] || die "a session whose binding lapsed was not placed anew: $(would | grep '"session":"one"')"
step "a binding lapsed after its time, and its session was placed anew at its next message"

# 5. The meter restarts: what it kept is taken up.
message kept >/dev/null
kept_on="$(to "$(told kept placed)")"
sleep 8   # the table is kept every five seconds here
"${kube[@]}" delete pod -l "app=egress,trial=$name" --wait=true >/dev/null
"${kube[@]}" rollout status "deployment/${pre}egress" --timeout=180s >/dev/null
sleep 6
out="$(message kept)"; has "$out" "status 200"
sleep 6
[ "$(count kept placed)" = 1 ] || die "after the meter's restart the session was placed again: $(would | grep '"session":"kept"')"
has "$("${kube[@]}" logs "deployment/${pre}egress" -c meter --tail=-1 2>&1)" "sessions are bound to accounts in shadow"
step "the meter was restarted and took up the bindings it had kept: the session bound to $kept_on was not placed again"

# 6. Every request went out on the account held, whatever would have been done.
[ "$(asked_of first)" = 0 ] && [ "$(asked_of second)" -ge 10 ] || die "a request went out on the account not held: $(seen)"
for _ in $(seq 20); do account="$(owner account 2>&1)"; grep -q "went out on:" <<<"$account" && break; sleep 3; done
has "$account" "sessions bound to accounts, in shadow"
has "$account" "would have gone out on:"; has "$account" "went out on:            second"
has "$account" "moves on the API's refusal: 2"
step "every request went out on the account held (second: $(asked_of second), first: 0); dispatch account says what would have been done:
$(sed -n '/sessions bound to accounts/,$p' <<<"$account" | sed 's/^/    /')"
echo "sessions are bound to accounts in shadow in the trial $name. Take it down with: scripts/trial.sh $context down"
