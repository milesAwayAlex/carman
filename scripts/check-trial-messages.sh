#!/usr/bin/env bash
# Agents of a trial write to each other (ADR 0045, 0047), end to end with a
# real harness and no model: a trial with a proxy of its own in front of
# the stand-in (ADR 0068), whose answers a message's own words script. The
# agents are entries of the trial's values, their pods the chart's, each
# with the token the cluster gives it; nothing is made by hand.
#
#   asker      writes to answerer when told to
#   answerer   may be written to by asker (writtenBy), and answers
#   stranger   is in nobody's writtenBy
#   pusher     has every tool, and a deny rule of its entry's own
#
# Tried: the owner's message starts a run of asker; asker's own command
# reaches answerer, as asker; answerer's run answers; the answer comes back
# to asker's conversation, which is started again for it (in a new one,
# told so, where conversations are not kept: a trial keeps none); an
# exchange of answers ends by itself; stranger's message to answerer is
# refused and says why; and pusher's run is refused the command its entry
# denies, in a line with another, and runs a line no rule is about.
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-trial-messages.sh CONTEXT    stands the trial up, checks, and leaves it up
#   scripts/trial.sh CONTEXT down                                     afterwards
#
# TRIAL_AGENT_BASE is an image with the harness. Nothing is asked of a model.
#
# With HARNESS=codex (ADR 0148), in parts. Delivery between tool calls and
# at the end of a turn (slice B2): a trial whose agent image has the pinned
# Codex runs one job whose pod has Codex take a turn against the stand-in,
# as a session of the trial's dispatcher, with the image's managed hooks
# (deploy/codex-trial/codex-hook-try): a message sent during the turn must
# be handed after a tool call and one waiting at its end as a blocked Stop,
# both in the conversation Codex kept, and the dispatcher must have them
# delivered so (how tool, how stop) and the session registered and ended.
# Message runs (slice B4): then the same three agents as on the first
# harness, on a Codex tier of the trial's (its plan's host the trial
# meter's, in front of the stand-in, as TRIAL_HARNESS=codex with
# TRIAL_PROXY gives it), each run `cmem turn` through agent-resume; the
# same steps must hold. The entry under a deny rule (slice B5) is held
# there by the platform's hook before each of Codex's tool calls
# (decision 9), with Codex's requirements of its own in its pod.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_side claude codex

cd "$(dirname "$0")/.."
die() { echo "check-trial-messages: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-trial-messages.sh CONTEXT"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an image with the harness"
step() { echo "ok: $*"; }

if [ "$HARNESS" = codex ]; then
    part='delivery between tool calls and at the end of a turn (B2)'
    fail_part() { harness_part "$part" fail "$1"; die "$1"; }
    name="$(scripts/trial.sh "$context" name)"
    namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
    kube=(kubectl --context "$context" --namespace "$namespace")
    TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_VALUES=deploy/codex-trial/hook-values.yaml scripts/trial.sh "$context" up | tail -1
    owner() { scripts/trial.sh "$context" deploy dispatch "$@"; }
    # The job's pod, as the platform makes it, run once.
    pod="$name-codex-hook-try"
    "${kube[@]}" delete "pod/$pod" --ignore-not-found --wait=true --timeout=120s >/dev/null
    "${kube[@]}" get "cronjob/$name-agent-codex-hook" -o json | python3 -I -c '
import json, sys
job, name = json.load(sys.stdin), sys.argv[1]
t = job["spec"]["jobTemplate"]["spec"]["template"]
meta = t.get("metadata", {})
meta["name"] = name
spec = t["spec"]
spec["restartPolicy"] = "Never"
print(json.dumps({"apiVersion": "v1", "kind": "Pod", "metadata": meta, "spec": spec}))
' "$pod" | "${kube[@]}" apply -f - >/dev/null
    phase=""
    for _ in $(seq 200); do
        phase="$("${kube[@]}" get "pod/$pod" -o 'jsonpath={.status.phase}')"
        case "$phase" in Succeeded | Failed) break ;; esac
        sleep 3
    done
    out="$("${kube[@]}" logs "pod/$pod" --tail=-1 2>&1 || true)"
    grep '^codex-hook: ' <<<"$out" || true
    case "$phase" in Succeeded | Failed) ;; *) fail_part "the pod did not end ($phase)" ;; esac
    [ "$(grep '^codex-hook: ' <<<"$out" | tail -1)" = "codex-hook: ok" ] ||
        fail_part "the turn on Codex did not carry both messages (the pod's last lines: $(tail -5 <<<"$out" | tr '\n' ' '))"
    session="$(sed -n 's/^codex-hook: session //p' <<<"$out" | head -1)"
    [ -n "$session" ] || fail_part "the pod did not say its session"
    # The dispatcher's records of it.
    log="$(owner log --last 400 2>&1)" || fail_part "the trial's dispatcher log could not be read: $(tail -3 <<<"$log")"
    records="$(grep -F "$session" <<<"$log" || true)"
    for want in '"how":"tool"' '"how":"stop"'; do
        grep -F message.delivered <<<"$records" | grepq -F "$want" ||
            fail_part "the dispatcher has no delivery to session/$session with $want: $(grep -F message.delivered <<<"$records" | cut -c1-300)"
    done
    step "the dispatcher delivered to session/$session one message after a tool call (how tool) and one at the turn's end (how stop)"
    for want in session.started session.ended; do
        grep -qF "$want" <<<"$records" || fail_part "the dispatcher has no $want for session/$session: $(cut -c1-200 <<<"$records" | tail -5)"
    done
    step "the session was registered by its start's name for it, not Codex's id, and ended at SessionEnd"
    harness_part "$part" pass
    echo "a turn on Codex in the trial $name had a message handed between tool calls and one at its end"
    part='message runs (B4)'
    die() { harness_part "$part" fail "$*"; echo "check-trial-messages: $*" >&2; exit 1; }
fi

# The agents' tier: on Codex, one of the trial's naming that harness, with
# the model the stand-in answers as Codex's.
models='[claude-haiku-5-5]'
tiers=''
if [ "$HARNESS" = codex ]; then
    models='[work-codex]'
    tiers='tiers:
  work-codex: {model: gpt-5.6-luna, effort: low, harness: codex}'
fi
values="$(mktemp)"
cat > "$values" <<YAML
$tiers
agents:
  - name: asker
    takesMessages: true
    tools: all
    models: $models
    deadlineSeconds: 300
  - name: answerer
    takesMessages: true
    tools: all
    writtenBy: [asker]
    models: $models
    deadlineSeconds: 300
  - name: stranger
    takesMessages: true
    tools: all
    models: $models
    deadlineSeconds: 300
  - name: pusher
    takesMessages: true
    tools: all
    models: $models
    deadlineSeconds: 300
    permissions: {deny: ["Bash(git push *)"]}
dispatcher:
  maxRunning: 3
YAML
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
rm -f "$values"

owner() { scripts/trial.sh "$context" deploy dispatch "$@"; }
events() { owner log --type "$1" --last 100; }
mark=0
await() {  # TYPE WORDS... : the latest event of the type with every one of the words
    local type="$1" out; shift
    for _ in $(seq 60); do
        out="$(events "$type" 2>/dev/null | awk -v n="$mark" '$1 > n' || true)"
        for w in "$@"; do out="$(grep -F -- "$w" <<<"$out" || true)"; done
        [ -z "$out" ] || { tail -1 <<<"$out"; return 0; }
        sleep 2
    done
    die "no $type with $* came; the log has:
$(owner log --last 40 | cut -c1-300)"
}
field() { sed -n "s/.*\"$1\":\"\\([^\"]*\\)\".*/\\1/p" <<<"$2"; }

# What a trial kept from an earlier run logged is not this run's: the
# events read are those after this mark.
mark="$(owner log --last 1 2>/dev/null | awk '{print $1; exit}')"
mark="${mark:-0}"
# The owner tells asker; asker's run sends, with its own command.
owner send asker 'Do it.
stand-in: use Bash {"command":"dispatcher send answerer from-asker-to-answerer"}' >/dev/null
asked="$(await message.sent '"agent":"asker"' '"to":"agent/answerer"')"
question="$(field id "$asked")"
[ -n "$question" ] || die "asker's message has no id: $asked"
step "asker's run wrote to answerer as itself (message $question, from a pod of asker's)"

# A run of answerer is started for it and answers.
answer="$(await message.sent '"agent":"answerer"' "\"answers\":\"$question\"")"
reply="$(field id "$answer")"
step "a run of answerer was started for it and answered (message $reply)"

# The answer goes back to asker's conversation, which is started again for it.
back="$(await message.delivered "$reply")"
grep -qF '"agent":"asker"' <<<"$back" || die "the answer was not delivered to asker: $back"
step "the answer reached asker: $(sed -n 's/.*\("how":"[a-z]*"\).*/\1/p' <<<"$back"), in a pod of asker's"

# With the stand-in every run's last word is an answer to the one before,
# so the two would answer each other for ever: the dispatcher ends an
# exchange at its sixth answer.
for _ in $(seq 60); do owner status | grepq '^running: 0' && break; sleep 3; done
between="$(events message.sent | awk -v n="$mark" '$1 > n' | grep '"to":"session/' | grep -cE '"agent":"(asker|answerer)"' || true)"
[ "$between" -le 6 ] || die "the two agents' exchange went on to $between answers"
step "left to answer each other, the two stopped after $between answers: the dispatcher ends an exchange at six"

# Stranger is in nobody's writtenBy: its message to answerer is refused.
owner send stranger 'Do it.
stand-in: tell results
stand-in: use Bash {"command":"dispatcher send answerer from-a-stranger"}' >/dev/null
refused="$(await message.refused '"agent":"stranger"')"
grep -qF 'answerer' <<<"$refused" || die "the refusal is not of the message to answerer: $refused"
! events message.sent | grep -F '"agent":"stranger"' | grepq -F '"to":"agent/answerer"' || die "stranger's message to answerer was sent"
step "stranger's message to answerer was refused: $(field reason "$refused" | cut -c1-140)"

# A job with every tool is refused a command its entry denies, written in
# a line with another (ADR 0148, decision 9): on the first harness by the
# harness's own rules, on Codex by the platform's hook. The line's last
# word is worked out by the shell, so that a refusal that repeats the line
# is told from the line having run.
run="run-$(date +%s)"
owner send pusher "Do it.
stand-in: use Bash {\"command\":\"cd /tmp && git push origin main; echo pushed-$run-\$((40 + 2))\"}
stand-in: tell results" >/dev/null
told="$(await message.sent '"agent":"pusher"')"
! grep -qF "pushed-$run-42" <<<"$told" || die "a job with every tool ran a line with a command its entry denies: $told"
if [ "$HARNESS" = codex ]; then
    grep -qF 'Bash(git push *)' <<<"$told" || die "the job on Codex was not told the rule that refused its line: $told"
else
    grep -qi -e 'denied' -e 'denies' -e 'not allowed' -e 'blocked' <<<"$told" || die "the job answered neither that the line ran nor that it was refused: $told"
fi
step "a job with every tool was refused a line with a command its entry denies (Bash(git push *)): $(sed -n 's/.*"body":"\([^"]\{0,200\}\).*/\1/p' <<<"$told")"
# And its shell is there: a line no rule is about runs.
owner send pusher "Do it.
stand-in: use Bash {\"command\":\"echo ran-$run-\$((40 + 2))\"}
stand-in: tell results" >/dev/null
await message.sent '"agent":"pusher"' "ran-$run-42" >/dev/null
step "the same job ran a line no rule is about"
if [ "$HARNESS" = codex ]; then
    # Each run was on Codex: its record says so (this run's, after the
    # mark: the trial may keep the records of a run on the first harness).
    runs="$(events run.usage | awk -v n="$mark" '$1 > n' | grep -F '"routine":"message"' || true)"
    [ -n "$runs" ] && ! grep -vqF '"harness_name":"codex"' <<<"$runs" ||
        die "a message run of the trial's was not on Codex: $(grep -vF '"harness_name":"codex"' <<<"$runs" | head -2 | cut -c1-300)"
    step "every message run recorded its use as Codex's ($(grep -c . <<<"$runs") runs)"
    harness_part "$part" pass
fi
echo "a trial's agents write to each other, in the trial $(scripts/trial.sh "$context" name). Take it down with: scripts/trial.sh $context down"
harness_end
