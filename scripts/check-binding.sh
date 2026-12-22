#!/usr/bin/env bash
# Sessions bound to accounts (ADR 0088), end to
# end in a trial with its own proxy and meter in front of the stand-in for
# the model's API, and two made-up accounts there: first in shadow, then
# live. In shadow the meter holds one account, as told; beside it, it works
# out where each session would be and records it. Tried:
#
#   1. a check of the quota (one token) binds nothing; a session's first
#      message places it: on the account whose week ends soonest, both
#      having a five-hour window;
#   2. the order: an account whose five-hour window is at its ceiling takes
#      no new session, and one whose answers carry no five-hour window
#      comes after one whose do;
#   3. the API refuses the bound account's five-hour window: the session
#      moves, once, the account rests until the reset the answer named and
#      takes no new session meanwhile, and does again after; its rest ends
#      before that when its own answer shows the window allowed again;
#   4. a binding lapses after its time, and the session is placed anew;
#   5. the meter is restarted: bindings and the rest are taken up;
#   6. all the while every request went out on the account held, and
#      `dispatch account` says what would have been done.
#
# Then the same trial with the bindings deciding (live):
#
#   7. a session at work when they begin stays on the account held; a new
#      one is placed on the preferred account and its request really goes
#      out there; a request with no session goes out on the account held;
#   8. the API refuses the new session's account: the refused request is
#      sent again on the other and answered, and the session has moved;
#   9. told to hold an account, every session comes to it; an account held
#      for the agent by name is above its sessions' bindings;
#  10. the meter is restarted: the bindings are as they were;
#  11. the bindings are turned off for a while and then decide again: a
#      session that was at work meanwhile, on the account held, stays
#      there, and a new one is placed;
#  12. an account past its limit that the API answers all the same, on
#      extra usage (each answer saying rejected): the caller has its
#      answer, the account rests, and the session's next request goes out
#      on the other account.
#
#   scripts/check-binding.sh CONTEXT      stands the trial up, checks, and leaves it up
#   scripts/trial.sh CONTEXT down         afterwards
#
# No model is asked and nothing is spent.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_only claude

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
  labels: {made-by/place: "${DISPATCHER_PLACE:-host}", trial: "$name", app: "${pre}caller", agent: "caller"}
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
# What the bindings would have done (in shadow), or did (live).
records=model.binding.would
would() { owner log --type "$records" --last 200 2>/dev/null || true; }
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
message() { "${kube[@]}" exec "${pre}caller" -- dispatcher stand-in ask --model stand-in --hour --session "$@" 2>&1 || true; }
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
out="$("${kube[@]}" exec "${pre}caller" -- dispatcher stand-in ask --model stand-in --session throwaway --max-tokens 1 2>&1 || true)"; has "$out" "status 200"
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
# The account's own answer shows the window allowed again: its rest is
# over then, before the reset the refusal named.
woke="$(would | grep -F '"kind":"woke"' | tail -1)"
has "$woke" '"from":"second"'; has "$woke" '"limit":"five_hour"'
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

# Live. A session is at work on the account held when the bindings begin to
# decide; bindings live ten minutes here.
message atwork >/dev/null
values="$(mktemp)"
cat > "$values" <<'YAML'
egress:
  model:
    idle: 5s
    longest: 20s
    accounts:
      enabled: true
      mode: manual
      binding: live
      bindingLapse: 10m
      bindingEvery: 5s
YAML
sleep 8   # its use is recorded: the meter's tallies close after five seconds here
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_ACCOUNTS="second first" TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
rm -f "$values"
"${kube[@]}" rollout status "deployment/${pre}egress" --timeout=180s >/dev/null
sleep 8
records=model.binding
now="$(date +%s)"
# The first account is the preferred one: a five-hour window with room, and
# its week ends sooner.
standing '{"account":"first","status":"allowed","windows":{"5h":{"utilization":0.1,"reset_in":9000,"status":"allowed"},"7d":{"utilization":0.4,"reset_in":86400}}}'
standing '{"account":"second","status":"allowed","windows":{"5h":{"utilization":0.2,"reset_in":9000,"status":"allowed"},"7d":{"utilization":0.3,"reset_in":400000}}}'
reading first "{\"five_hour\":{\"utilization\":0.1,\"resetsAt\":$((now + 9000))},\"seven_day\":{\"utilization\":0.4,\"resetsAt\":$((now + 86400))}}"
has "$("${kube[@]}" logs "deployment/${pre}egress" -c meter --tail=-1 2>&1)" "a session's requests go out on its account"
# Where the next request goes out: the account whose count rises.
goes() {  # what to run
    local f s
    f="$(asked_of first)" s="$(asked_of second)"
    out="$("$@")"
    case "$(( $(asked_of first) - f )),$(( $(asked_of second) - s ))" in
    1,0) echo first ;; 0,1) echo second ;; *) echo "first +$(( $(asked_of first) - f )), second +$(( $(asked_of second) - s ))" ;;
    esac
}

# 7. The session at work stays; a new one is placed and goes out there.
[ "$(goes message atwork)" = second ] || die "a session at work when bindings began to decide was moved off the account held: $(would | cut -c1-300)"
[ "$(goes message fresh)" = first ] || die "a new session's request did not go out on the preferred account: $(would | cut -c1-300)"
placed="$(told fresh placed)"; [ "$(to "$placed")" = first ] || die "placed: $placed"
has "$placed" '"live":true'
[ "$(goes "${kube[@]}" exec "${pre}caller" -- dispatcher stand-in ask --model stand-in)" = second ] || die "a request with no session did not go out on the account held"
has "$(would)" '"kind":"adopted"'
step "live: the session at work stayed on the account held (second); a new session was placed on the preferred account (first) and its request went out there; one with no session went out on the account held"

# 8. The API refuses the first account's five-hour window: the request is
# sent again on the second, and the caller sees an answer.
standing '{"account":"first","status":"rejected","windows":{"5h":{"utilization":1,"reset_in":600,"status":"rejected"}}}'
f="$(asked_of first)" s="$(asked_of second)"
out="$(message fresh)"; has "$out" "status 200"
[ "$(( $(asked_of second) - s ))" = 1 ] || die "the refused request was not answered by the other account: $(seen)"
moved="$(told fresh moved)"; [ "$(to "$moved")" = second ] || die "moved: $moved"
[ "$(goes message fresh)" = second ] || die "after the move the session's next request did not go out on its new account"
step "live: the API refused the first account; the refused request was sent again on the second and answered (status 200), and the session is bound there"

# 9. A hold. The first account answers again; told to hold it, every
# session comes to it. Then the second is held for the agent by name, which
# is above its sessions' bindings, until that is released.
standing '{"account":"first","status":"allowed","windows":{"5h":{"utilization":0.1,"reset_in":9000,"status":"allowed"}}}'
owner account hold first 'everybody on the first' --now >/dev/null
for _ in $(seq 20); do grep -q '"kind":"held"' <<<"$(would)" && break; sleep 2; done
has "$(would)" '"kind":"held"'
[ "$(goes message fresh)" = first ] && [ "$(goes message atwork)" = first ] || die "told to hold the first account, the sessions did not come to it: $(would | tail -3 | cut -c1-300)"
owner account hold second --for caller 'the agent on the second' >/dev/null
sleep 18
[ "$(goes message fresh)" = second ] || die "an account held for the agent by name did not win over its session's binding"
owner account release --for caller >/dev/null
sleep 18
[ "$(goes message fresh)" = first ] || die "the hold released, the session did not go on where it was bound"
step "live: told to hold the first account, every session came to it; an account held for the agent by name won over its sessions' bindings, and they went on where they were bound when it was released"

# 10. The meter restarts: nothing is placed again, and requests go where they did.
sleep 8
"${kube[@]}" delete pod -l "app=egress,trial=$name" --wait=true >/dev/null
"${kube[@]}" rollout status "deployment/${pre}egress" --timeout=180s >/dev/null
sleep 8
[ "$(goes message fresh)" = first ] || die "after the meter's restart the session's request went out elsewhere"
sleep 6
[ "$(count fresh placed)" = 1 ] || die "after the meter's restart the session was placed again: $(would | grep '"session":"fresh"' | cut -c1-200)"
for _ in $(seq 20); do account="$(owner account 2>&1)"; grep -q "went out on:" <<<"$account" && break; sleep 3; done
has "$account" "sessions are bound to accounts: a session's requests go out on its own account"
has "$account" "sessions bound to accounts (each session's requests go out on its account"
has "$account" "bindings began to decide"; has "$account" "the proxy was told to hold account first"
step "live: the meter was restarted and the bindings were as they had been; dispatch account says what was done:
$(sed -n '/sessions bound to accounts (each/,$p' <<<"$account" | sed 's/^/    /')"
# 11. Off for a while, then deciding again. The second account is held and
# the first is where a new session is placed: a session that began while
# the bindings were off is on the second, and stays.
owner account hold second 'everybody on the second' --now >/dev/null
for _ in $(seq 20); do [ "$(would | grep -cF '"kind":"held"')" -ge 2 ] && break; sleep 2; done
[ "$(goes message fresh)" = second ] || die "told to hold the second account, the session did not come to it"
sleep 8   # the table is kept
adopted="$(would | grep -cF '"kind":"adopted"')"
turn() {  # off|live
    values="$(mktemp)"
    cat > "$values" <<YAML
egress:
  model:
    idle: 5s
    longest: 20s
    accounts:
      enabled: true
      mode: manual
      binding: $1
      bindingLapse: 10m
      bindingEvery: 5s
YAML
    TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_ACCOUNTS="second first" TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
    rm -f "$values"
    "${kube[@]}" rollout status "deployment/${pre}egress" --timeout=180s >/dev/null
    sleep 8
}
turn off
[ "$(goes message meanwhile)" = second ] || die "with bindings off a request did not go out on the account held"
sleep 8   # its use is recorded
turn live
[ "$(goes message meanwhile)" = second ] || die "bindings decide again: a session at work on the account held was moved off it: $(would | tail -3 | cut -c1-300)"
sleep 6
[ "$(count meanwhile placed)" = 0 ] || die "bindings decide again: a session at work was placed anew: $(would | grep '"session":"meanwhile"' | cut -c1-200)"
[ "$(would | grep -cF '"kind":"adopted"')" -gt "$adopted" ] || die "bindings decide again: no session at work was adopted: $(would | tail -3 | cut -c1-300)"
[ "$(goes message fresh)" = second ] || die "bindings decide again: a session the table binds went out elsewhere"
[ "$(goes message later)" = first ] || die "bindings decide again: a new session was not placed on the preferred account: $(would | tail -3 | cut -c1-300)"
step "live again after the bindings were off: the session that began meanwhile stayed on the account held (second), the one the table bound stayed, and a new one was placed on the preferred account (first)"
# 12. The first account is past its five-hour window and has extra usage:
# the API answers, 200, and says rejected. The session bound there (later)
# has its answer, and moves.
standing '{"account":"first","overage":"allowed","status":"rejected","windows":{"5h":{"utilization":1,"reset_in":600,"status":"rejected"}}}'
[ "$(goes message later)" = first ] || die "the request of a session bound to the first account did not go out on it: $out"
has "$out" "status 200"
moved="$(told later moved)"; [ "$(to "$moved")" = second ] || die "moved: $moved"
has "$moved" '"over":true'
has "$(would | grep -F '"kind":"rested"' | tail -1)" '"over":true'
[ "$(goes message later)" = second ] || die "after an answer past the limit the session's next request did not go out on the other account"
[ "$(goes message newest)" = second ] || die "a new session was placed on an account that is past its limit"
for _ in $(seq 20); do account="$(owner account 2>&1)"; grep -q "extra usage" <<<"$account" && break; sleep 3; done
has "$account" "extra usage"
standing '{"account":"first","overage":"","status":"allowed","windows":{"5h":{"utilization":0.1,"reset_in":9000,"status":"allowed"}}}'
step "live: the first account, past its five-hour window, was answered all the same (status 200, saying rejected): it rests, as on extra usage; the session bound to it moved to the second for its next request, and a new one was placed there"
echo "sessions are bound to accounts, in shadow and then live, in the trial $name. Take it down with: scripts/trial.sh $context down"
