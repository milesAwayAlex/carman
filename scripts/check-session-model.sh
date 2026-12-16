#!/usr/bin/env bash
# The model an interactive agent's sessions start on (ADR
# 0093), end to end in a trial with a real harness and no
# model: two standing agents in front of the stand-in, which answers as
# whichever model it is asked for, so that a session's record says which
# model its harness asked. One agent's entry says a model; the other's
# says none. In both homes the harness's saved default is set to a third
# model, as a /model in some session, or the harness itself, leaves it.
#
#   1. a session of the agent whose entry says a model asks for that
#      model, not for the home's saved default;
#   2. a session opened there with a model of its own asks for its own;
#   3. a session of the agent whose entry says none asks for the home's
#      saved default, as before.
#
#   TRIAL_AGENT_BASE=IMAGE scripts/check-session-model.sh CONTEXT   stands the trial up, checks, leaves it up
#   scripts/trial.sh CONTEXT down                                   afterwards
#
# TRIAL_AGENT_BASE is an image with the harness. Nothing is asked of a
# model and nothing is spent.
#
# With HARNESS=codex (M8; ADR 0148, decisions 1 and 4, slice C2) the desk's
# entry names a Codex tier (released from auto mode for it), and Codex's
# saved default in its home (the model a /model leaves in config.toml) is
# a third model. Part 1 is a session of the entry's tier, part 2 one opened
# with `agent-open --model` on another Codex tier; each is asked for its
# tier's model, read from its conversation through the harness seam
# (`dispatcher harness conversation`), not from Codex's files. Every open
# on Codex is a turn, so no message is needed for one. Part 3 has no Codex
# side: an entry that names no tier is on the first harness.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_installation 'the cluster CONTEXT names, by design'
harness_side claude codex

cd "$(dirname "$0")/.."
die() { echo "check-session-model: $*" >&2; exit 1; }
context="${1:-}"
[ -n "$context" ] || die "say: TRIAL_AGENT_BASE=IMAGE scripts/check-session-model.sh CONTEXT"
[ -n "${TRIAL_AGENT_BASE:-}" ] || die "set TRIAL_AGENT_BASE, an image with the harness"
name="$(scripts/trial.sh "$context" name)"
pre="$name-"
namespace="${TRIAL_NAMESPACE:-$(kubectl config view --minify --context "$context" -o 'jsonpath={..namespace}')}"
kube=(kubectl --context "$context" --namespace "$namespace")
step() { echo "ok: $*"; }

said=claude-haiku-5-5 own=claude-sonnet-5-5 saved=claude-opus-5-5 agents="desk plain"
values="$(mktemp)"
if [ "$HARNESS" = codex ]; then
    # Each tier's model, and Codex's saved default: three apart.
    said=gpt-5.6-luna own=gpt-5.6-luna-mini saved=gpt-5.5-saved agents=desk
    cat > "$values" <<YAML
tiers:
  work-codex: {model: $said, effort: low, harness: codex}
  check-codex: {model: $own, effort: low, harness: codex}
agents:
  - name: desk
    interactive: true
    model: work-codex
    permissionModeFor: {work-codex: bypassPermissions, check-codex: bypassPermissions}
    storage: 1Gi
    resources:
      requests: {cpu: 100m, memory: 256Mi}
      limits: {memory: 768Mi}
YAML
else
cat > "$values" <<YAML
agents:
  - name: desk
    interactive: true
    model: $said
    storage: 1Gi
    resources:
      requests: {cpu: 100m, memory: 256Mi}
      limits: {memory: 768Mi}
  - name: plain
    interactive: true
    storage: 1Gi
    resources:
      requests: {cpu: 100m, memory: 256Mi}
      limits: {memory: 768Mi}
YAML
fi
TRIAL_PROXY=1 TRIAL_MODEL="" TRIAL_VALUES="$values" scripts/trial.sh "$context" up | tail -1
rm -f "$values"
in_pod() { "${kube[@]}" exec "${pre}agent-$1-0" -- sh -c "$2"; }
# The same, given what to read on its standard input.
fed() { "${kube[@]}" exec -i "${pre}agent-$1-0" -- sh -c "$2"; }
owner() { scripts/trial.sh "$context" deploy dispatch "$@"; }
for a in $agents; do
    for _ in $(seq 60); do "${kube[@]}" get pod "${pre}agent-$a-0" >/dev/null 2>&1 && break; sleep 2; done
    "${kube[@]}" wait --for=condition=ready "pod/${pre}agent-$a-0" --timeout=300s >/dev/null
    for _ in $(seq 90); do in_pod "$a" 'test -e /tmp/agent-session-ready' 2>/dev/null && break; sleep 2; done
    in_pod "$a" 'test -e /tmp/agent-session-ready' || die "the sessions of $a's pod were not ready; its log: $("${kube[@]}" logs "${pre}agent-$a-0" --tail=20 2>&1)"
    # The harness's saved default in the home: what a /model leaves there.
    if [ "$HARNESS" = codex ]; then
        in_pod "$a" "mkdir -p \"\${CODEX_HOME:-\$HOME/.codex}\" && printf 'model = \"%s\"\\n' '$saved' >> \"\${CODEX_HOME:-\$HOME/.codex}/config.toml\"" ||
            die "Codex's home of $a could not be given a saved default"
        continue
    fi
    fed "$a" "python3 - '$saved'" <<'PY' >/dev/null || die "the home's settings of $a could not be given a saved default"
import json, os, sys
p = os.path.expanduser("~/.claude/settings.json")
s = json.load(open(p)) if os.path.exists(p) else {}
s["model"] = sys.argv[1]
json.dump(s, open(p, "w"), indent=2)
PY
done
if [ "$HARNESS" = codex ]; then
    [ "$(in_pod desk 'echo "$AGENT_TIER $AGENT_SESSION_MODEL"')" = "work-codex $said" ] || die "desk's pod does not have the tier its entry says, and its model"
else
    [ "$(in_pod desk 'echo "$AGENT_SESSION_MODEL"')" = "$said" ] || die "desk's pod does not have the model its entry says"
    [ -z "$(in_pod plain 'echo "${AGENT_SESSION_MODEL:-}"')" ] || die "plain's pod has a model its entry does not say"
fi

await_idle() {  # AGENT NAME [SECONDS]
    local line
    for _ in $(seq "${3:-60}"); do
        line="$(owner peers 2>/dev/null | grep -E "^$1/$2 " || true)"
        # A session on Codex never has a listener: idle is all peers says.
        if grep -qF "idle" <<<"$line" && { [ "$HARNESS" = codex ] || ! grep -qF "not listening" <<<"$line"; }; then return 0; fi
        sleep 2
    done
    die "$1/$2 did not come to be idle$([ "$HARNESS" = codex ] || echo " and listening"); peers says: $line"
}
# The model the harness of a session asked for: the model of the last
# answer in its conversation's record, which the stand-in gives back as
# it was asked. The harness writes a turn's answer a moment after the
# turn's end.
asked() {  # AGENT NAME
    local m=""
    for _ in $(seq 15); do
        m="$(fed "$1" "python3 - '$2'" <<'PY' 2>/dev/null || true
import glob, json, os, sys
last = ""
for f in glob.glob(os.path.expanduser("~/.claude/projects/*/*.jsonl")):
    lines = open(f, errors="replace").read().splitlines()
    if not any('"customTitle":"%s"' % sys.argv[1] in l for l in lines):
        continue
    for l in lines:
        try:
            e = json.loads(l)
        except ValueError:
            continue
        m = (e.get("message") or {}).get("model", "") if e.get("type") == "assistant" and not e.get("isSidechain") else ""
        if m and not m.startswith("<"):
            last = m
print(last)
PY
)"
        [ -z "$m" ] || break
        sleep 2
    done
    echo "$m"
}
# On Codex: the model of the conversation's last turn, as the harness seam
# reads it (its lines: the harness, the file, the directory, the model, the
# title), of the conversation the pod's record names for the session.
asked_codex() {  # AGENT NAME
    local out=""
    for _ in $(seq 15); do
        out="$(in_pod "$1" 'id="$(cat "$HOME/.config/agent/codex-sessions/'"$2"'" 2>/dev/null)" && [ -n "$id" ] && dispatcher harness conversation "$id"' 2>/dev/null || true)"
        [ -z "$out" ] || break
        sleep 2
    done
    [ "$(sed -n 1p <<<"$out")" = codex ] || die "the seam does not read $1/$2's conversation as Codex's: $out"
    sed -n 4p <<<"$out"
}
turn() {  # AGENT NAME
    await_idle "$1" "$2" 90
    grep -qF " delivered" <<<"$(owner send "$1/$2" 'Say ok.')" || die "a message to $1/$2 was not delivered"
    sleep 3
    await_idle "$1" "$2" 60
}

if [ "$HARNESS" = codex ]; then
    # 1. The entry's tier, above Codex's saved default.
    in_pod desk 'agent-open first "$HOME/work"' >/dev/null
    await_idle desk first 90
    got="$(asked_codex desk first)"
    [ "$got" = "$said" ] || die "a session of the agent whose entry says the tier work-codex ($said) asked for \"$got\" (Codex's saved default is $saved)"
    step "a session of the agent whose entry says the tier work-codex started on Codex and asked for $said, though Codex's saved default is $saved"
    # 2. A session opened with a tier of its own.
    in_pod desk 'agent-open --model check-codex second "$HOME/work"' >/dev/null
    await_idle desk second 90
    got="$(asked_codex desk second)"
    [ "$got" = "$own" ] || die "a session opened with the tier check-codex ($own) asked for \"$got\""
    step "a session opened there with agent-open --model check-codex asked for that tier's model, $own"
    echo "check-session-model: all passed on codex (part 3 is the first harness's); scripts/trial.sh $context down takes the trial down"
    exit 0
fi

# 1. The entry's model, above the home's saved default.
in_pod desk 'agent-open first "$HOME/work"' >/dev/null
turn desk first
got="$(asked desk first)"
[ "$got" = "$said" ] || die "a session of the agent whose entry says $said asked for \"$got\" (the home's saved default is $saved)"
step "a session of the agent whose entry says $said asked for $said, though the home's saved default is $saved"

# 2. A session opened with a model of its own.
in_pod desk "agent-open --model $own second \"\$HOME/work\"" >/dev/null
turn desk second
got="$(asked desk second)"
[ "$got" = "$own" ] || die "a session opened with $own, of the agent whose entry says $said, asked for \"$got\""
step "a session opened there with a model of its own ($own) asked for its own"

# 3. No word in the entry: the home's saved default, as before.
in_pod plain 'agent-open first "$HOME/work"' >/dev/null
turn plain first
got="$(asked plain first)"
[ "$got" = "$saved" ] || die "a session of the agent whose entry says no model asked for \"$got\"; the home's saved default is $saved"
step "a session of the agent whose entry says no model asked for the home's saved default ($saved), as before"
echo "check-session-model: all passed; scripts/trial.sh $context down takes the trial down"
