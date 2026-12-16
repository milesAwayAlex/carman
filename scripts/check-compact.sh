#!/usr/bin/env bash
# Compaction at the limit (ADR 0088), end to
# end in a trial with a real harness and no model: a standing agent's pod
# with two sessions, a proxy and meter of the trial's own in front of the
# stand-in for the model's API with two made-up accounts, sessions bound to
# accounts (live), and extra usage put to compacting. The meter holds the
# second account; the first is the preferred one, and both sessions are
# placed on it.
#
#   1. the first account passes its five-hour window and is answered all
#      the same (200, saying rejected, on extra usage). The session whose
#      answer says so is large: it stays there, the pod's watcher types
#      /compact into its window, its harness compacts (the compaction's own
#      request goes out on the first account), the hook says it is done,
#      and the session moves; its next request goes out on the second;
#   2. while it was kept there its harness was shown allowed: every
#      request of its main thread asked for the hour's cache; the meter's
#      own reading of those answers says rejected, answered past the limit;
#   3. the other session has a person's terminal at its window: nothing is
#      typed there, the person is told, and the session moves as it is at
#      its next request;
#   4. it was asked once: the record holds one "typed" for the first
#      session and none for the second, and nothing more is typed after.
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-compact.sh CONTEXT   stands the trial up, checks, leaves it up (about four minutes)
#   scripts/trial.sh CONTEXT down                             afterwards
#
# TRIAL_AGENT_BASE is an image with the harness. Nothing is asked of a
# model and nothing is spent.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_only claude

cd "$(dirname "$0")/.."
die() { echo "check-compact: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-compact.sh CONTEXT"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an image with the harness"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
step() { echo "ok: $*"; }
has() { grep -qF -- "$2" <<<"$1" || die "expected \"$2\" in:
$1"; }

# A session is large here above a thousand tokens: every harness session is.
values="$(mktemp)"
cat > "$values" <<'YAML'
agents:
  - name: desk
    interactive: true
    model: claude-haiku-5-5
    storage: 1Gi
    resources:
      requests: {cpu: 100m, memory: 256Mi}
      limits: {memory: 1Gi}
egress:
  model:
    idle: 5s
    longest: 20s
    accounts:
      enabled: true
      mode: manual
      binding: live
      bindingLapse: 30m
      bindingEvery: 5s
      extraUsage: compact
      compactOver: 1000
      compactWithin: 12
      compactWait: 5m
YAML
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_ACCOUNTS="second first" TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
rm -f "$values"
"${kube[@]}" rollout status "deployment/${pre}egress" --timeout=180s >/dev/null
"${kube[@]}" rollout status "deployment/${pre}model" --timeout=180s >/dev/null
pod="${pre}agent-desk-0"
for _ in $(seq 60); do "${kube[@]}" get pod "$pod" >/dev/null 2>&1 && break; sleep 2; done
"${kube[@]}" wait --for=condition=ready "pod/$pod" --timeout=300s >/dev/null
in_pod() { "${kube[@]}" exec "$pod" -- sh -c "$1"; }
owner() { scripts/trial.sh "$context" deploy dispatch "$@"; }
for _ in $(seq 90); do in_pod 'test -e /tmp/agent-session-ready' 2>/dev/null && break; sleep 2; done
in_pod 'test -e /tmp/agent-session-ready' || die "the pod's sessions were not ready; its log: $("${kube[@]}" logs "$pod" --tail=20 2>&1)"
in_pod 'grep -q PostCompact "$HOME/.claude/settings.json"' || die "the pod's settings have no PostCompact hook: its image is from before this check; take the trial down and run again"

tmux_pod='t() { "$(cat /tmp/agent-tmux)" -S "/tmp/tmux-$(id -u)/default" "$@"; }'
screen() { in_pod "$tmux_pod; t capture-pane -p -S -200 -t main:=$1" 2>/dev/null | grep -v '^$' | tail -n "${2:-14}"; }
peer() { owner peers 2>/dev/null | grep -E "^desk/$1 " || true; }
await_idle() {  # NAME [SECONDS]
    local line
    for _ in $(seq "${2:-60}"); do
        line="$(peer "$1")"
        if grep -qF "idle" <<<"$line" && ! grep -qF "not listening" <<<"$line"; then return 0; fi
        sleep 2
    done
    die "desk/$1 did not come to be idle and listening; peers says: $(peer "$1"); its window shows:
$(screen "$1")"
}
sid() { owner peers 2>/dev/null | sed -n "s|^desk/$1 *session/\([0-9a-f]*\).*|\1|p" | head -1; }
did() { owner log --type model.binding --last 200 2>/dev/null || true; }
steps() { owner log --type session.compact --last 100 2>/dev/null || true; }
seen() { in_pod "curl -s http://${pre}model:8080/stand-in/seen" 2>&1 || true; }
standing() { in_pod "curl -s -H 'content-type: application/json' -d '$1' http://${pre}model:8080/stand-in/standing" >/dev/null 2>&1 || die "the stand-in's standing could not be set"; }
of() { seen | python3 -c 'import json,sys; d=json.load(sys.stdin); v=d
for k in sys.argv[1:]:
    v=(v or {}).get(k) if isinstance(v, dict) else v
print(v if v is not None else 0)' "$@"; }
await() {  # WHAT, a command that prints something once it is so
    local out
    for _ in $(seq "${2:-45}"); do out="$(eval "$1" 2>/dev/null || true)"; [ -n "$out" ] && { echo "$out"; return 0; }; sleep 2; done
    return 1
}

owner account hold second 'the trial begins on the second' >/dev/null
standing '{"account":"first","status":"allowed","windows":{"5h":{"utilization":0.1,"reset_in":9000,"status":"allowed"},"7d":{"utilization":0.4,"reset_in":86400}}}'
standing '{"account":"second","status":"allowed","windows":{"5h":{"utilization":0.2,"reset_in":9000,"status":"allowed"},"7d":{"utilization":0.3,"reset_in":400000}}}'
in_pod 'agent-open work "$HOME/work"' >/dev/null
in_pod 'agent-open side "$HOME/work"' >/dev/null
await_idle work 90
await_idle side 90
# A reading of the account the proxy does not hold, as the log has one of a
# time it was held: the first is the preferred one, with room.
now="$(date +%s)"
owner emit usage.observed --subject claude-haiku-5-5 --data "{\"model\":\"claude-haiku-5-5\",\"account\":\"first\",\"rate_limit_info\":{\"status\":\"allowed\",\"unifiedWindows\":{\"five_hour\":{\"utilization\":0.1,\"resetsAt\":$((now + 9000))},\"seven_day\":{\"utilization\":0.4,\"resetsAt\":$((now + 86400))}}},\"seen\":\"$(date -u +%Y-%m-%dT%H:%M:%SZ)\"}" >/dev/null
sleep 18   # the meter hears which account is held, how the first stands, and whose harness can be asked
work="$(sid work)"; side="$(sid side)"
[ -n "$work" ] && [ -n "$side" ] || die "the sessions are not known to the dispatcher: $(owner peers 2>&1)"

# Both sessions work once: placed on the first account, the preferred one.
has "$(owner send desk/work 'Say ok.')" " delivered"
has "$(owner send desk/side 'Say ok.')" " delivered"
await_idle work; await_idle side
for s in "$work" "$side"; do
    placed="$(await "did | grep -F '\"kind\":\"placed\"' | grep -F '\"session\":\"$s' | tail -1")" || die "session $s was not placed: $(did | cut -c1-300)"
    has "$placed" '"to":"first"'
done
[ "$(of by_class main)" -ge 2 ] || die "the harness's requests do not say what they are (x-claude-code-request-class) at the stand-in: $(seen)"
step "two sessions of a real harness were placed on the preferred account (first); their requests say what they are (main: $(of by_class main), others: $(seen | python3 -c 'import json,sys; print(json.load(sys.stdin).get("by_class"))'))"

# A person's terminal at the second session's window, for step 3.
in_pod "$tmux_pod"'; "$(cat /tmp/agent-tmux)" -L person -f /dev/null new-session -d -x 120 -y 40 "$(cat /tmp/agent-tmux) -S /tmp/tmux-$(id -u)/default attach -t main \; select-window -t main:=side"'
for _ in $(seq 30); do [ -n "$(in_pod "$tmux_pod"'; t list-clients' 2>/dev/null)" ] && break; sleep 1; done

# 1. The first account passes its five-hour window and is answered all the same.
standing '{"account":"first","overage":"allowed","status":"rejected","windows":{"5h":{"utilization":1,"reset_in":1800,"status":"rejected"}}}'
hour_before="$(of main_hour)"
first_before="$(of by_account first)"
has "$(owner send desk/work 'Say ok again.')" " delivered"
leaving="$(await "did | grep -F '\"kind\":\"leaving\"' | grep -F '\"session\":\"$work'")" || die "the session whose answer was past the limit was not kept to be compacted: $(did | tail -4 | cut -c1-400)"
has "$leaving" '"over":true'
typed="$(await "steps | grep -F '\"session\":\"$work' | grep -F '\"state\":\"typed\"'")" || die "/compact was not typed into its window: $(steps | cut -c1-300)
the watcher's log: $(in_pod 'tail -5 /tmp/agent-attend.log' 2>&1)
its window: $(screen work)"
done_="$(await "steps | grep -F '\"session\":\"$work' | grep -F '\"state\":\"done\"'" 60)" || die "the harness did not say it compacted: $(steps | cut -c1-300)
its window: $(screen work 25)"
moved="$(await "did | grep -F '\"kind\":\"moved\"' | grep -F '\"session\":\"$work'")" || die "the session did not move after it compacted: $(did | tail -4 | cut -c1-400)"
has "$moved" '"to":"second"'
has "$moved" 'compacted first'
[ "$(of compactions first)" -ge 1 ] || die "the compaction's own request did not go out on the first account: $(seen)"
[ "$(of compactions second)" = 0 ] || die "a compaction went out on the second account: $(seen)"
has "$("${kube[@]}" logs "deployment/${pre}egress" -c meter --tail=-1 2>&1)" "a session's harness is compacting: its request says so"
has "$(screen work 40)" "Compacted"
await_idle work
second_before="$(of by_account second)"
has "$(owner send desk/work 'Say ok a third time.')" " delivered"
await_idle work
[ "$(of by_account second)" -gt "$second_before" ] || die "after it compacted the session's request did not go out on the second account: $(seen)"
step "the first account passed its limit and was answered all the same; the session whose answer said so stayed, /compact was typed into its window, its harness compacted (that request went out on the first account: $(( $(of by_account first) - first_before )) requests there since), and it moved: its next request went out on the second"

# 2. Its harness was shown allowed meanwhile, and kept asking for the hour's cache.
hour="$(of main_hour)"
case "${hour#"$hour_before"}" in *0*) die "a request of a main thread did not ask for the hour's cache after the limit: $hour (before: $hour_before)" ;; esac
has "$moved" '"withheld":'
reading="$(owner log --type usage.observed --last 60 2>/dev/null | grep -F '"account":"first"' | grep -F '"over":true' | tail -1)"
has "$reading" '"status":"rejected"'
step "while it was kept its harness was shown allowed and every main request went on asking for the hour's cache ($hour); the meter's own reading of those answers says rejected, answered past the limit"

# 3. A person is at the other session's window: nothing typed, told, moved as it is.
has "$(owner send desk/side 'Say ok again.')" " delivered"
told="$(await "steps | grep -F '\"session\":\"$side' | grep -F '\"state\":\"told\"'")" || die "the dispatcher was not told that a person is at the window: $(steps | cut -c1-400)"
await_idle side
sleep 6   # the meter hears, at its next asking, that the person was told
! grep -qF "/compact" <<<"$(screen side 60)" || die "/compact was typed into a window a person is at:
$(screen side 30)"
second_before="$(of by_account second)"
has "$(owner send desk/side 'Say ok a third time.')" " delivered"
moved="$(await "did | grep -F '\"kind\":\"moved\"' | grep -F '\"session\":\"$side'")" || die "the session with a person at its window did not move: $(did | tail -4 | cut -c1-400)"
has "$moved" 'not compacted: a person is at its window and went on'
await_idle side
[ "$(of by_account second)" -gt "$second_before" ] || die "its request did not go out on the second account: $(seen)"
in_pod '"$(cat /tmp/agent-tmux)" -L person kill-server' || true
step "with a person's terminal at its window nothing was typed into the other session; the person was told there, and it moved as it was at its next request"

# 4. Asked once.
sleep 25   # more passes of the watcher
[ "$(steps | grep -F "\"session\":\"$work" | grep -cF '"state":"typed"')" = 1 ] || die "/compact was typed more than once: $(steps | cut -c1-400)"
[ "$(steps | grep -F "\"session\":\"$side" | grep -cF '"state":"typed"' || true)" = 0 ] || die "/compact was typed for the session a person was at: $(steps | cut -c1-400)"
# One compaction: the harness's hook said so once. (Its requests are the
# harness's to count: with the stand-in's one-word summary it asks twice.)
[ "$(steps | grep -F "\"session\":\"$work" | grep -cF '"state":"done"')" = 1 ] || die "more than one compaction was made: $(steps | cut -c1-400)"
[ "$(of compactions second)" = 0 ] || die "a compaction's request went out on the second account: $(seen)"
account="$(owner account 2>&1)"
has "$account" "compacted first"
step "each was asked once: one /compact typed in all, one compaction made (its requests on the first account: $(of compactions first)); dispatch account says:
$(grep -F 'compact' <<<"$account" | sed 's/^/    /')"
echo "check-compact: all passed; scripts/trial.sh $context down takes the trial down"
