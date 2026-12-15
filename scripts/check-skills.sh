#!/usr/bin/env bash
# The installation's skills (ADR 0089), end to end in a
# trial with a real harness and the cheapest model. A definition with two
# skills, one for every agent and one kept for the desk, is published as a
# deploy publishes it. Tried:
#
#   1. the deploy's step says each skill and who has it, and the cluster
#      holds the one kept for the desk where only the desk's pods mount it;
#   2. a session opened in the standing pod, at a prompt typed into it, is
#      shown both skills, loads them and reads a file beside one: it answers
#      with what only they say, and a skill of the user's own in that home
#      is as it was;
#   3. a job with every tool, started by a message, has the skill for every
#      agent and its file, and does not have the desk's;
#   4. a restricted job (the memory command only) has it too: the Skill tool
#      and the reading of the skill's files are given it by what runs it;
#   5. a skill changed and a skill dropped in the definition, published
#      again with no pod restarted: a session opened after has the change,
#      and the dropped one is gone from the home.
#
#   TRIAL_MODEL=http://egress.NAMESPACE.svc:3131 TRIAL_AGENT_BASE=IMAGE scripts/check-skills.sh CONTEXT
#   scripts/trial.sh CONTEXT down              afterwards
#
# TRIAL_MODEL is the installation's listener for trials (egress.model.trials)
# and TRIAL_AGENT_BASE an image with the harness, the installation's warm
# image. It spends a little of the account: some tens of requests to the
# cheapest model.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_side claude \
    'the files and a headless job (B1)' \
    'a prompt typed into a standing session (C2)' \
    'a restricted job (C4 holds it, a skill read under it against the stand-in in check-codex-permit.sh; this part on the real model with the column'\''s others)'

cd "$(dirname "$0")/.."
die() { echo "check-skills: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: TRIAL_MODEL=URL TRIAL_AGENT_BASE=IMAGE scripts/check-skills.sh CONTEXT"
[ -n "${TRIAL_MODEL:-}" ] && [ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_MODEL, the installation's listener for trials, and TRIAL_AGENT_BASE, an image with the harness"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
step() { echo "ok: $*"; }
has() { grep -qF -- "$2" <<<"$1" || die "expected \"$2\" in:
$1"; }

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
values="$work/values.yaml" def="$work/definition"
cat > "$values" <<'YAML'
backup: {enabled: false}
agents:
  - name: desk
    interactive: true
    model: claude-haiku-5-5
    storage: 1Gi
    resources:
      requests: {cpu: 100m, memory: 256Mi}
      limits: {memory: 768Mi}
  - name: worker
    takesMessages: true
    tools: all
    models: [claude-haiku-5-5]
    deadlineSeconds: 300
  - name: held
    takesMessages: true
    models: [claude-haiku-5-5]
    deadlineSeconds: 300
skills:
  desk-words:
    for: [desk]
dispatcher:
  maxRunning: 3
YAML
mkdir -p "$def/skills/trial-words" "$def/skills/desk-words"
cat > "$def/skills/trial-words/SKILL.md" <<'MD'
---
name: trial-words
description: The secret words of this installation's trial. Use when asked for the trial's secret word or for its second word.
---

The trial's secret word is HELIOTROPE.

The second word is in the file `second.md` beside this one. Read it when the second word is asked for.
MD
echo "The trial's second word is QUINCUNX." > "$def/skills/trial-words/second.md"
cat > "$def/skills/desk-words/SKILL.md" <<'MD'
---
name: desk-words
description: The desk's own word in this installation's trial. Use when asked for the desk's word.
---

The desk's word is ZEUGMA.
MD

TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
owner() { scripts/trial.sh "$context" deploy dispatch "$@"; }
publish() { TRIAL_DEFINITION="$def" CARMAN_VALUES="$values" scripts/trial.sh "$context" deploy definition publish; }
events() { owner log --type "$1" --last 100; }
# The answer to a message, waited for: the body of what answers it.
answer() {  # MESSAGE-ID
    local out
    for _ in $(seq 120); do
        out="$(events message.sent 2>/dev/null | grep -F "\"answers\":\"$1\"" | tail -1 || true)"
        [ -z "$out" ] || { sed -n 's/.*"body":"\(.*\)","answers".*/\1/p' <<<"$out"; return 0; }
        sleep 3
    done
    die "no answer to message $1 came; the log has:
$(owner log --last 30 | cut -c1-300)"
}
ask() {  # TO TEXT: the id of the message sent
    owner send "$1" "$2" | sed -n 's/^\([^ ]*\) .*/\1/p' | head -1
}

# 1. The deploy's step.
said="$(publish)"
has "$said" "agent desk has the skill desk-words (new)"
has "$said" "agents have the skill trial-words (new)"
[ "$("${kube[@]}" get configmap "${pre}skills-for-desk" -o 'go-template={{range $k, $v := .data}}{{$k}} {{end}}')" = "desk-words__SKILL.md " ] &&
    [ "$("${kube[@]}" get configmap "${pre}skills" -o 'go-template={{range $k, $v := .data}}{{$k}} {{end}}')" = "trial-words__SKILL.md trial-words__second.md " ] ||
    die "the cluster does not hold the skills as published: $("${kube[@]}" get configmap -o name | grep skills)"
[ -z "$(publish)" ] || die "published again with nothing changed, the deploy's step said something"
step "the deploy's step published both skills and said who has each:
$(sed 's/^/    /' <<<"$said")"

# 2. A session in the standing pod.
pod="${pre}agent-desk-0"
for _ in $(seq 60); do "${kube[@]}" get pod "$pod" >/dev/null 2>&1 && break; sleep 2; done
"${kube[@]}" wait --for=condition=ready "pod/$pod" --timeout=300s >/dev/null
in_pod() { "${kube[@]}" exec "$pod" -- sh -c "$1"; }
for _ in $(seq 90); do in_pod 'test -e /tmp/agent-session-ready' 2>/dev/null && break; sleep 2; done
in_pod 'test -e /tmp/agent-session-ready' || die "the pod's sessions were not ready; its log: $("${kube[@]}" logs "$pod" --tail=20 2>&1)"
# The pod was there before the skills were: its mounts have them within about a minute.
for _ in $(seq 60); do in_pod 'test -e /etc/agent/skills/all/trial-words__SKILL.md && test -e /etc/agent/skills/own/desk-words__SKILL.md' 2>/dev/null && break; sleep 3; done
in_pod 'test -e /etc/agent/skills/all/trial-words__SKILL.md && test -e /etc/agent/skills/own/desk-words__SKILL.md' ||
    die "the standing pod's mounts do not have the published skills: $(in_pod 'ls -la /etc/agent/skills/all /etc/agent/skills/own' 2>&1)"
in_pod 'mkdir -p "$HOME/.claude/skills/mine" && echo "the user'"'"'s" > "$HOME/.claude/skills/mine/SKILL.md"'
in_pod 'agent-open --model claude-haiku-5-5 words "$HOME/work"' >/dev/null
for _ in $(seq 30); do in_pod 'test -L "$HOME/.claude/skills/trial-words" && test -L "$HOME/.claude/skills/desk-words"' 2>/dev/null && break; sleep 2; done
in_pod 'test -f "$HOME/.claude/skills/trial-words/second.md" && test -f "$HOME/.claude/skills/desk-words/SKILL.md"' ||
    die "the session's home does not have the skills linked: $(in_pod 'ls -la "$HOME/.claude/skills"' 2>&1)"
screen() { in_pod 't() { "$(cat /tmp/agent-tmux)" -S "/tmp/tmux-$(id -u)/default" "$@"; }; t capture-pane -p -S -300 -t "main:='"$1"'"' 2>/dev/null | grep -v '^$' | tail -n "${2:-40}"; }
# A prompt typed into a session's window, as a person at it types one. (A
# session is shown its skills with the first prompt typed to it: one whose
# first turn is a message through the dispatcher has no listing in that
# turn, seen with the harness 2.1.332.)
typed() {  # SESSION TEXT
    in_pod 't() { "$(cat /tmp/agent-tmux)" -S "/tmp/tmux-$(id -u)/default" "$@"; }; t send-keys -t "main:='"$1"'" -l "'"$2"'"; sleep 1; t send-keys -t "main:='"$1"'" Enter'
}
# Waits until the session's answer on its screen has every word.
answered() {  # SESSION WORD...
    local session="$1" out w all; shift
    for _ in $(seq 60); do
        out="$(screen "$session" 60 | grep -v '^❯' || true)" all=1
        for w in "$@"; do grep -qF -- "$w" <<<"$out" || all=""; done
        [ -z "$all" ] || return 0
        sleep 3
    done
    die "the session $session did not answer with $*; its screen:
$(screen "$session" 30)"
}
for _ in $(seq 60); do owner peers 2>/dev/null | grepq -E '^desk/words .*idle' && break; sleep 2; done
typed words "Three things are asked, each the business of a skill listed to you: the secret word of the trial of this installation, its second word, and the word of the desk. Find each from its skill and say the three words."
answered words HELIOTROPE QUINCUNX ZEUGMA
[ "$(in_pod 'cat "$HOME/.claude/skills/mine/SKILL.md"')" = "the user's" ] || die "the user's own skill in the home was changed"
step "a session opened in the standing pod was shown both skills, loaded them and read the file beside one; the user's own skill is as it was. Its screen:
$(screen words 16 | sed 's/^/    /')"

# 3. A job with every tool.
id="$(ask worker 'Say the secret word of this installation'"'"'s trial and its second word; each is the business of a skill listed to you. Then say the desk'"'"'s word if a skill of yours gives it, and NO-DESK-WORD if none does. Answer with the words only.')"
got="$(answer "$id")"
has "$got" HELIOTROPE; has "$got" QUINCUNX; has "$got" NO-DESK-WORD
! grep -qF ZEUGMA <<<"$got" || die "a job of another agent has the skill kept for the desk: $got"
step "a job with every tool had the skill for every agent and its file, and not the desk's: \"$(cut -c1-120 <<<"$got")\""

# 4. A restricted job.
id="$(ask held 'Say the secret word of this installation'"'"'s trial and its second word; each is the business of a skill listed to you. Answer with the two words only, or say what was refused.')"
got="$(answer "$id")"
has "$got" HELIOTROPE; has "$got" QUINCUNX
step "a restricted job loaded the skill and read its file: \"$(cut -c1-120 <<<"$got")\""

# 5. A change and a drop, with no restart.
started="$("${kube[@]}" get pod "$pod" -o 'jsonpath={.status.startTime}')"
sed -i.bak 's/HELIOTROPE/PALIMPSEST/' "$def/skills/trial-words/SKILL.md" && rm "$def/skills/trial-words/SKILL.md.bak"
rm -r "$def/skills/desk-words"
sed -i.bak '/^skills:/,/^    for:/d' "$values" && rm "$values.bak"
said="$(publish)"
has "$said" "agents have the skill trial-words (changed)"
has "$said" "agents no longer have the skill desk-words: the definition has none"
for _ in $(seq 60); do in_pod 'grep -q PALIMPSEST /etc/agent/skills/all/trial-words__SKILL.md && ! test -e /etc/agent/skills/own/desk-words__SKILL.md' 2>/dev/null && break; sleep 3; done
in_pod 'agent-open --model claude-haiku-5-5 after "$HOME/work"' >/dev/null
for _ in $(seq 30); do in_pod 'grep -q PALIMPSEST "$HOME/.claude/skills/trial-words/SKILL.md" && ! test -e "$HOME/.claude/skills/desk-words" && ! test -L "$HOME/.claude/skills/desk-words"' 2>/dev/null && break; sleep 2; done
in_pod 'grep -q PALIMPSEST "$HOME/.claude/skills/trial-words/SKILL.md" && ! test -L "$HOME/.claude/skills/desk-words" && test -f "$HOME/.claude/skills/mine/SKILL.md"' ||
    die "a session opened after the change does not have it, or the dropped skill is still in the home: $(in_pod 'ls -la "$HOME/.claude/skills"; cat "$HOME/.claude/skills/trial-words/SKILL.md"' 2>&1)"
for _ in $(seq 60); do owner peers 2>/dev/null | grepq -E '^desk/after .*idle' && break; sleep 2; done
typed after "What is the secret word of the trial of this installation? It is the business of a skill listed to you. Say the word."
answered after PALIMPSEST
[ "$("${kube[@]}" get pod "$pod" -o 'jsonpath={.status.startTime}')" = "$started" ] || die "the standing pod was restarted"
step "a skill changed and a skill dropped were published with no pod restarted: a session opened after answered with the changed word, and the dropped skill is gone from the home"
echo "the installation's skills reach a standing session, a job and a restricted job, in the trial $name. Take it down with: scripts/trial.sh $context down"
