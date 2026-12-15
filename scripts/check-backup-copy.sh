#!/usr/bin/env bash
# Checks, without a cluster, that the nightly backup keeps a standing agent's
# sessions and the jobs' kept conversations so that they can be put back:
# makes small trees shaped like an agent's home and like the conversations'
# volume, copies them with backup-state and the commands the chart gives it,
# into a restic repository in a directory, restores the copies elsewhere and
# compares. Needs restic and python3; with helm, the commands are the chart's own.
#
# With HARNESS=codex (ADR 0148, slice C2) the home has Codex's beside the
# first harness's (CODEX_HOME, ~/.codex): its conversations, their index,
# its history and the pod's record of which conversation each named
# session is come back; its placeholder sign-in, its config.toml (written
# at each start), its log and its caches do not.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_side claude codex
cd "$(dirname "$0")/.."
command -v restic >/dev/null || harness_skip "restic is not here"

t="$(mktemp -d)"
trap 'rm -rf "$t"' EXIT
mnt="$t/mnt" home="$t/mnt/homes/desk" kept="$t/mnt/conversations"
fail() { echo "check-backup-copy: $*" >&2; exit 1; }

# A home: what a session needs, and what is left out.
slug=-home-agent-work-repo id=11111111-2222-4333-8444-555555555555
mkdir -p "$home/.claude/projects/$slug/$id/subagents" "$home/.claude/todos" "$home/.config/agent" \
    "$home/work/repo/.git" "$home/.cache/big" "$home/.claude/plugins" "$home/.claude/sessions"
# Big enough for restic to cut it in several pieces, and not compressible.
python3 -c 'import hashlib
for i in range(1, 2001):
    print("{\"type\":\"user\",\"n\":%d,\"text\":\"%s\"}" % (i, hashlib.sha512(str(i).encode()).hexdigest() * 32))' > "$home/.claude/projects/$slug/$id.jsonl"
# A line being written as the copy is taken: cut off mid-way.
printf '{"type":"assistant","n":2001,"half' >> "$home/.claude/projects/$slug/$id.jsonl"
echo '{"type":"user"}' > "$home/.claude/projects/$slug/$id/subagents/agent-1.jsonl"
: > "$home/.claude/projects/$slug/$id.lock"
echo '[]' > "$home/.claude/todos/$id.json"
echo '{"projects":{"/home/agent/work":{"hasTrustDialogAccepted":true}}}' > "$home/.claude.json"
echo '{"permissions":{}}' > "$home/.claude/settings.json"
echo '{"token":"not to be copied"}' > "$home/.claude/.credentials.json"
printf 'repo\t/home/agent/work/repo\n' > "$home/.config/agent/sessions"
echo 'uncommitted' > "$home/work/repo/notes.txt"
echo cache > "$home/.cache/big/blob"
echo '{"pid":1}' > "$home/.claude/sessions/1.json"
# Codex's home, made up as its release lays it out.
if [ "$HARNESS" = codex ]; then
    cid=019b0000-1111-7222-8333-444455556666
    rollout=".codex/sessions/2026/12/15/rollout-2026-12-15T10-00-00-$cid.jsonl"
    mkdir -p "$home/$(dirname "$rollout")" "$home/.codex/log" "$home/.codex/.tmp/plugins" "$home/.codex/cache" "$home/.config/agent/codex-sessions"
    python3 -c 'import hashlib, json, sys
print(json.dumps({"type": "session_meta", "payload": {"id": sys.argv[1], "cwd": "/home/agent/work/repo"}}))
for i in range(1, 1001):
    print(json.dumps({"type": "response_item", "payload": {"type": "message", "role": "user", "n": i, "text": hashlib.sha512(str(i).encode()).hexdigest() * 32}}))' "$cid" > "$home/$rollout"
    printf '{"type":"response_item","payload":{"half' >> "$home/$rollout"
    printf '{"id":"%s","thread_name":"notes"}\n' "$cid" > "$home/.codex/session_index.jsonl"
    printf '{"session_id":"%s","text":"say ok"}\n' "$cid" > "$home/.codex/history.jsonl"
    printf '%s\n' "$cid" > "$home/.config/agent/codex-sessions/notes"
    echo '{"auth_mode":"chatgpt","tokens":{"access_token":"placeholder"}}' > "$home/.codex/auth.json"
    echo 'model = "written at each start"' > "$home/.codex/config.toml"
    echo log > "$home/.codex/log/codex-tui.log"
    echo cache > "$home/.codex/cache/blob"
    echo cache > "$home/.codex/.tmp/plugins/blob"
fi
# The conversations' volume: by agent, then directory, then conversation.
mkdir -p "$kept/dreamer/-work" && cp "$home/.claude/projects/$slug/$id.jsonl" "$kept/dreamer/-work/$id.jsonl"
: > "$kept/dreamer/-work/$id.lock"

# The commands the backup runs, as the chart renders them for one standing
# agent, with the volumes where this check put them.
if command -v helm >/dev/null; then
    also="$(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 \
        --set dispatcher.enabled=false --set backup.enabled=true --set backup.repository=r --set agent.sessionStorage=1Gi \
        --set-json 'agents=[{"name":"desk","interactive":true}]' --show-only templates/backup.yaml |
        sed -n '/- name: BACKUP_ALSO/{n;s/^ *value: //p}' | python3 -c 'import json,sys; print(json.loads(sys.stdin.read()))')"
else
    echo "check-backup-copy: helm is not here; the commands are this script's copy of the chart's" >&2
    also="$(python3 -c 'import json,sys; print(json.dumps([
        {"name": "conversations", "command": ["backup-state", "tree", "/var/lib/backup/conversations"]},
        {"name": "sessions-desk", "command": ["backup-state", "tree", "/var/lib/backup/homes/desk"] + sys.argv[1:]}]))' \
        $(sed -n '/^  sessionPaths:/,/^  [a-z]/s/^    - //p' charts/carman/values.yaml))"
fi
also="${also//\/var\/lib\/backup/$mnt}"
echo "$also" | grep -q '"sessions-desk"' || fail "the chart does not copy the standing agent's sessions: $also"
echo "$also" | grep -q '"conversations"' || fail "the chart does not copy the kept conversations: $also"

# Nothing of the installation this is run beside: the script that makes
# the copy waits for the dispatcher and the memory the environment names,
# and would take the library from that memory.
stubs_were="${CHECK_NOTIFIED:-}"
. scripts/clean-env.sh
# The stand-in made here, when run alone, goes with the rest.
[ -n "$stubs_were" ] || trap 'rm -rf "$t" "$(dirname "$CHECK_NOTIFIED")"' EXIT
# backup-state as the checkout has it, less the image's agent-env, which
# puts the installation's own commands (its notify-owner) first on PATH:
# the checks' stand-in stays first (scripts/clean-env.sh).
mkdir "$t/bin"
grep -q '^\[ ! -r /usr/local/lib/agent-env \] || \. /usr/local/lib/agent-env$' deploy/agent/backup-state ||
    fail "backup-state no longer sources agent-env as this check takes it out"
# Nor the installation's notify-owner where it is mounted in a pod (and the
# image's wrapper of it), which backup-state looks for before PATH: in an
# agent's pod that is the real one.
sed -e 's#^\[ ! -r /usr/local/lib/agent-env \] || \. /usr/local/lib/agent-env$#: agent-env left out by the check#' \
    -e "s#/etc/agent/bin/notify-owner#$t/not-mounted/notify-owner#g" \
    -e "s#/usr/local/lib/agent-notify/notify-owner#$t/not-mounted/wrapper#g" deploy/agent/backup-state > "$t/bin/backup-state"
chmod +x "$t/bin/backup-state"
! grep -q '/etc/agent\|/usr/local/lib/agent-notify' "$t/bin/backup-state" ||
    fail "backup-state names a notify-owner of the pod's that this check does not take out"
# deploy/agent has its own notify-owner (ADR 0096's wrapper): the stand-in
# goes before it.
export PATH="$t/bin:$(dirname "$CHECK_NOTIFIED"):$PWD/deploy/agent:$PATH" BACKUP_REPOSITORY="$t/repo" RESTIC_PASSWORD=check RESTIC_CACHE_DIR="$t/cache"
[ "$(command -v notify-owner)" = "$(dirname "$CHECK_NOTIFIED")/notify-owner" ] || fail "notify-owner is not the checks' stand-in"
unset CMEM_URL BACKUP_KEEP
BACKUP_ALSO="$also" backup-state > "$t/log" 2>&1 || { cat "$t/log" >&2; fail "the backup failed"; }
backup-state list | grep -q sessions-desk || fail "list does not show sessions-desk"

mkdir -p "$t/back/home" "$t/back/kept"
backup-state dump sessions-desk | tar -x -C "$t/back/home"
backup-state dump conversations | tar -x -C "$t/back/kept"

# What came back is what was there, less what is left out, and each
# transcript cut at its last whole line.
want="$t/want"
mkdir -p "$want"
(cd "$home" && cp -a --parents .claude/projects .claude/todos .claude/settings.json .claude.json .config/agent/sessions "$want/")
[ "$HARNESS" != codex ] ||
    (cd "$home" && cp -a --parents .codex/sessions .codex/session_index.jsonl .codex/history.jsonl .config/agent/codex-sessions "$want/")
cp -a "$kept" "$want/kept"
find "$want" -name '*.lock' -delete
for f in "$want/.claude/projects/$slug/$id.jsonl" "$want/kept/dreamer/-work/$id.jsonl" ${rollout:+"$want/$rollout"}; do
    python3 - "$f" <<'PY'
import sys
data = open(sys.argv[1], "rb").read()
open(sys.argv[1], "wb").write(data[: data.rfind(b"\n") + 1])
PY
done
diff -r "$want/kept" "$t/back/kept" || fail "the kept conversations did not come back as they were"
rm -rf "$want/kept"
diff -r "$want" "$t/back/home" || fail "the agent's sessions did not come back as they were"
python3 -c 'import json,sys; [json.loads(l) for l in open(sys.argv[1])]' "$t/back/home/.claude/projects/$slug/$id.jsonl" ||
    fail "a restored transcript has a line that is not whole"
[ "$(wc -l < "$t/back/home/.claude/projects/$slug/$id.jsonl")" -eq 2000 ] || fail "the restored transcript lost whole lines"
if [ "$HARNESS" = codex ]; then
    python3 -c 'import json,sys; [json.loads(l) for l in open(sys.argv[1])]' "$t/back/home/$rollout" ||
        fail "a restored conversation of Codex's has a line that is not whole"
    [ "$(wc -l < "$t/back/home/$rollout")" -eq 1001 ] || fail "the restored conversation of Codex's lost whole lines"
    for f in .codex/auth.json .codex/config.toml .codex/log .codex/cache .codex/.tmp; do
        [ ! -e "$t/back/home/$f" ] || fail "Codex's $f was copied; it is not a session's"
    done
fi

# The next night, with a line added: the stream is in the same order, so
# restic stores the new end, not the transcript again.
before="$(du -sk "$t/repo" | cut -f1)"
printf '"}\n' >> "$home/.claude/projects/$slug/$id.jsonl"
BACKUP_ALSO="$also" backup-state > "$t/log" 2>&1 || { cat "$t/log" >&2; fail "the second backup failed"; }
grew="$(( $(du -sk "$t/repo" | cut -f1) - before ))"
size="$(du -sk "$home/.claude/projects/$slug/$id.jsonl" | cut -f1)"
[ "$grew" -lt "$((size / 2))" ] || fail "the second night stored ${grew} kB for a transcript of ${size} kB: the copy is not stored as a change"

# A session's tier Job (session-tier) holding a lock as the night forgets,
# prunes and checks: waited for, not the night failed (review S7).
hold() {  # a copy that holds the repository's lock until released
    rm -f "$t/release"
    restic -r "$BACKUP_REPOSITORY" backup --quiet --host sessions --stdin-filename hold --stdin-from-command -- \
        sh -c "while [ ! -e '$t/release' ]; do sleep 0.2; done; echo x" >/dev/null &
    holder=$!
    sleep 2
}
release() { touch "$t/release" && wait "$holder"; }
# The lock is in the way: a night that does not wait fails, and tells the
# owner (the checks' stand-in for notify-owner keeps what it was told).
hold
: > "$CHECK_NOTIFIED"
if BACKUP_KEEP="--keep-last 3" BACKUP_RETRY_LOCK=0s BACKUP_ALSO="$also" backup-state > "$t/log" 2>&1; then
    release
    fail "a night that did not wait for a lock passed: the check holds no lock"
fi
release
grep -q 'failed:.*old copies not removed' "$t/log" || fail "a night that did not wait for a lock failed otherwise: $(tail -3 "$t/log")"
grep -q 'The nightly backup failed' "$CHECK_NOTIFIED" || fail "the night that failed did not tell the owner: $(cat "$CHECK_NOTIFIED")"
hold
BACKUP_KEEP="--keep-last 3" BACKUP_ALSO="$also" backup-state > "$t/log" 2>&1 &
night=$!
for _ in $(seq 1 300); do grep -q 'already locked' "$t/log" && break; sleep 0.2; done
grep -q 'already locked' "$t/log" || { release; fail "the night did not wait for the lock: $(tail -3 "$t/log")"; }
release
wait "$night" || { cat "$t/log" >&2; fail "the night failed after it waited for a session's lock"; }
# A copy killed as it held its lock (its pod gone with the machine): the
# lock is stale, and the night removes it, says so, and its forget goes
# through without waiting.
hold
kill -9 "$holder"
wait "$holder" 2>/dev/null || true
touch "$t/release"
[ -n "$(restic -r "$BACKUP_REPOSITORY" --no-lock list locks)" ] || fail "a restic killed as it copied left no lock: the check holds none"
if ! BACKUP_KEEP="--keep-last 3" BACKUP_RETRY_LOCK=0s BACKUP_ALSO="$also" backup-state > "$t/log" 2>&1; then
    cat "$t/log" >&2
    fail "the night was kept from its forget by the lock of a restic that was killed"
fi
grep -q "removed the stale lock .*process $holder," "$t/log" || fail "the night did not say which stale lock it removed: $(cat "$t/log")"
[ -z "$(restic -r "$BACKUP_REPOSITORY" --no-lock list locks)" ] || fail "a lock is left after the night"
echo "check-backup-copy: sessions${rollout:+ (with a home of Codex too)} and kept conversations copied, restored and compared; the next night stored ${grew} kB for a ${size} kB transcript; forget, prune and check wait for a lock, and a killed copy's stale lock is removed"
