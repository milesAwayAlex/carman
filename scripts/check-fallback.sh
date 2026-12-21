#!/usr/bin/env bash
# The fallback by rule (ADR 0148, decision 12, slice C8), in one sandbox
# trial with both harnesses: the trial's own proxy and meter in front of
# the stand-in, two made-up accounts of the first provider, each with a
# standing of its own, and Codex's plan; an agent of sessions whose tier
# `work` (the first harness) names `work-codex` as its else. No model is
# asked: the stand-in answers both harnesses, scripted by each task's brief.
#
#   1. one account of the first provider refuses the tier's model, the
#      other answers: a new task starts on its own tier, runs a turn there,
#      and nothing is moved or started on the else;
#   2. both accounts refuse: the task's next turn fails, and the dispatcher
#      moves it to the else by itself (a hand-over it made, by the rule),
#      where its Codex session finishes it;
#   3. while they refuse, a new task of the tier starts on the else
#      (lifecycle.task.fallback) and finishes there;
#   4. each act is on record and the owner was told each in a line.
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-fallback.sh CONTEXT [--keep]
#
# IMAGE is an agent image with the harness, python3 and git. The trial is
# taken down at the end unless --keep. As the lifecycle's checks do, it
# says the trial's volumes are made elsewhere and makes each one the
# dispatcher names.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_only codex
cd "$(dirname "$0")/.."
context="${1:-}" keep="${2:-}"
die() { echo "check-fallback: $*" >&2; exit 1; }
step() { echo "ok $(date -u +%H:%M:%S): $*"; }
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-fallback.sh CONTEXT [--keep]"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an agent image with the harness"
for c in go python3 openssl base64; do command -v "$c" >/dev/null || die "$c is not here"; done
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
work=".local/trial/$name/fallback"
mkdir -p "$work"

# The meter holds both accounts and reads the one it does not hold every
# 15 s, so that the log knows each one's standing; a pod ends 20 s after a
# turn.
cat > "$work/values.yaml" <<'EOF'
egress:
  model:
    idle: 5s
    longest: 20s
    accounts:
      enabled: true
      readModel: claude-haiku-5-5
      hold: 20s
      readEvery: 15s
agents:
  - name: worker
    lifecycle: sessions
    tools: all
    models: [work]
sessions:
  grace: 20s
  volume: {size: 1Gi, madeElsewhere: true}
  resources:
    requests: {memory: 256Mi, cpu: 50m}
    limits: {memory: 768Mi}
  maxRunning: 4
tiers:
  work: {model: claude-haiku-5-5, effort: low, else: work-codex}
  work-codex: {model: gpt-5.6-luna, effort: low, harness: codex}
EOF
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_ACCOUNTS="first second" TRIAL_VALUES="$work/values.yaml" scripts/trial.sh "$context" up | tail -1
. scripts/tier-trial.sh
[ -n "$("${kube[@]}" get secret "${pre}model-credential" -o 'jsonpath={.data.account\.second}')" ] ||
    die "the trial's secret has no credential for a second account: it was made before this check; take the trial down and run again"

sessions_of() { owner task show "$1" --json | python3 -c 'import json, sys; print(" ".join(s["id"] for s in json.load(sys.stdin).get("sessions") or []))'; }
reading_of() {  # ACCOUNT WORDS: a reading of the first provider's model on the account, with the words, since the check began
    await 180 usage.observed '"model":"claude-haiku-5-5"' "\"account\":\"$1\"" "$2" >/dev/null
}

# 1. Codex's plan answers; of the first provider's accounts, `second`
# refuses the tier's model by its own weekly limit and `first` answers.
# The meter holds `first` (the account it was given) and reads `second`, which it
# does not hold, every 15 s; the one it holds is read by the turns that go
# out on it, so its readings are awaited after a turn.
codex_allowed='{"provider":"codex","status":"allowed","windows":{"5h":{"utilization":0.1,"reset_in":9000},"7d":{"utilization":0.1,"reset_in":300000}}}'
refused='{"windows":{"7d_haiku":{"utilization":1.0,"reset_in":7200,"status":"rejected"}}}'
allowed='{"windows":{"7d_haiku":{"utilization":0.1,"reset_in":7200,"status":"allowed"}}}'
standing "$codex_allowed"
standing "{\"account\":\"second\",${refused#\{}"
standing "{\"account\":\"first\",${allowed#\{}"
reading_of second '"rejected"'
step "the log reads account second refusing claude-haiku-5-5"
abrief="A task of tier work, moved to its else by the rule, scripted for the stand-in.
$(cat <<'EOF' | use "given a task by the dispatcher"
set -e
dispatcher task progress "$DISPATCHER_SESSION_NAME" 'FALLBACK A leg 1, on the first harness'
EOF
)
$(cat <<'EOF' | use "moved it to this session, on harness codex"
set -e
# The made hand-over's text is in its file; the .made.md beside it holds
# what the volume holds.
rule=no; for h in /session/handovers/*.md; do case "$h" in *.made.md) ;; *) grep -qs 'at the word of dispatcher' "$h" && rule=yes ;; esac; done
dispatcher task finish "$DISPATCHER_SESSION_NAME" done "FALLBACK-A-DONE: rule=$rule"
EOF
)"
made="$(owner task create 'moved by the rule' --agent worker --tier work --done 'its last session says it is finished' --brief "$abrief")"
a="$(task_of "$made")"
[ -n "$a" ] || die "no task was made: $made"
await 420 lifecycle.task.progress "$a" 'FALLBACK A leg 1, on the first harness' >/dev/null
a1="$(sessions_of "$a")"
await 180 lifecycle.session.idle "$a1" >/dev/null
reading_of first '"allowed"'
sleep 75 # a pass of the rule, at least
[ -z "$(events lifecycle.task.fallback | grep -F "$a" || true)" ] && [ -z "$(events lifecycle.task.handover | grep -F "$a" || true)" ] ||
    die "the task was sent to the else while one account answers: $(events lifecycle.task.handover | grep -F "$a")"
step "while one account answers: task $a started on tier work, ran its turn there (session $a1), and nothing moved"

# 2. Both accounts refuse: the task's next turn fails, and the dispatcher
# moves it to work-codex by itself.
standing "{\"account\":\"first\",${refused#\{}"
owner send "session/$a1" 'FALLBACK-WAKE: go on' >/dev/null
await 600 lifecycle.session.idle "$a1" '"failed":true' >/dev/null
reading_of first '"rejected"'
step "both accounts refuse: its next turn failed"
moved="$(await 240 lifecycle.task.handover "$a" "\"from\":\"$a1\"" '"why":"move"' '"by":"dispatcher"' '"rule":true' '"tier":"work-codex"')"
step "the dispatcher moved it to tier work-codex by the rule: $(cut -c1-200 <<<"$moved")"
await 600 lifecycle.task.finished "$a" 'FALLBACK-A-DONE: rule=yes' >/dev/null
step "its session on Codex read the hand-over the dispatcher made and finished the task"

# 3. While they refuse, a new task of the tier starts on its else.
cbrief="A new task of tier work while its provider refuses, scripted for the stand-in.
$(cat <<'EOF' | use "given a task by the dispatcher"
set -e
dispatcher task finish "$DISPATCHER_SESSION_NAME" done "FALLBACK-C-DONE on $(dispatcher task show "$DISPATCHER_SESSION_NAME" --json | python3 -c 'import json, sys; print(json.load(sys.stdin)["tier_asked"])')"
EOF
)"
made="$(owner task create 'started on the else' --agent worker --tier work --done 'its session says it is finished' --brief "$cbrief")"
c="$(task_of "$made")"
[ -n "$c" ] || die "no task was made: $made"
await 120 lifecycle.task.fallback "$c" '"from":"work"' '"tier":"work-codex"' '"rule":true' >/dev/null
await 600 lifecycle.task.finished "$c" 'FALLBACK-C-DONE on work-codex' >/dev/null
step "task $c, made on tier work while its provider refuses, started on work-codex and finished there"

# 4. The records, and what the owner was told.
python3 - "$(owner task show "$a" --json)" "$(owner task show "$c" --json)" <<'PY' || die "the records of the tasks"
import json, sys
a, c = json.loads(sys.argv[1]), json.loads(sys.argv[2])
assert a["state"] == "done" and c["state"] == "done", (a["state"], c["state"])
assert [(s.get("profile") or {}).get("harness_name") for s in a["sessions"]] == ["claude", "codex"], a["sessions"]
h = a["handovers"][-1]
assert (h["why"], h["by"], h.get("tier"), h.get("before"), h.get("harness_name")) == ("move", "dispatcher", "work-codex", "claude", "codex"), h
assert "provider refuses past its next wake" in h["text"] and "on every account" in h["text"], h["text"]
assert [(s.get("profile") or {}).get("harness_name") for s in c["sessions"]] == ["codex"], c["sessions"]
assert c["tier_asked"] == "work-codex" and any(i["who"] == "dispatcher" and "its tier work's else" in i["what"] for i in c.get("interventions") or []), c
PY
told="$(owner log --type message.sent --last 300)"
grep -F "The dispatcher moved task $a" <<<"$told" >/dev/null || die "the owner was not told of the move: $told"
grep -F "The dispatcher put task $c" <<<"$told" >/dev/null || die "the owner was not told of the start on the else: $told"
step "each act is on the tasks' records and the owner was told each in a line"
echo "check-fallback: the fallback by rule, in the trial $name"
