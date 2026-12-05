#!/usr/bin/env bash
# Checks, without a cluster, the command that moves a session's volume
# between storage tiers (deploy/agent/session-tier, ADR new-session-lifecycle):
# a cold copy kept and read back, kept once when tried again, refused when it
# does not match; restored whole into another directory; reduced to an
# archive that holds the transcripts, the record and the working directories
# with work not pushed, and nothing else, the cold copy forgotten. Needs
# restic, python3 and git.
set -euo pipefail
cd "$(dirname "$0")/.."
for c in restic python3 git; do
    command -v "$c" >/dev/null || { echo "check-session-tier: $c is not here; skipped" >&2; exit 0; }
done
t="$(mktemp -d)"
trap 'rm -rf "$t"' EXIT
fail() { echo "check-session-tier: $*" >&2; exit 1; }
tier() { sh deploy/agent/session-tier "$@"; }
export BACKUP_REPOSITORY="$t/repo" RESTIC_PASSWORD=check RESTIC_CACHE_DIR="$t/cache" SESSION_SCRATCH="$t"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null GIT_AUTHOR_NAME=a GIT_AUTHOR_EMAIL=a@example.invalid \
    GIT_COMMITTER_NAME=a GIT_COMMITTER_EMAIL=a@example.invalid
quiet() { "$@" >/dev/null 2>&1; }
s=11111111-2222-4333-8444-555555555555

# A session's volume as a session's pod lays it out: the harness's projects
# directory, the working directory with checkouts in it (one with everything
# pushed, four with something that is not), the registered commands' logs.
v="$t/volume"
mkdir -p "$v/projects/-session-work" "$v/commands" "$v/work"
echo 'ran' > "$v/commands/1.log" && echo 0 > "$v/commands/1.exit" && echo started > "$v/supervisor.log"
python3 -c 'import hashlib
for i in range(1, 3001):
    print("{\"n\":%d,\"t\":\"%s\"}" % (i, hashlib.sha512(str(i).encode()).hexdigest() * 8))' > "$v/projects/-session-work/$s.jsonl"
ln -s "$s.jsonl" "$v/projects/-session-work/latest"
git init -q --bare "$t/remote.git"
mk() {  # NAME: a working directory with one commit, pushed
    git init -q -b main "$v/work/$1" && echo "$1" > "$v/work/$1/README" && git -C "$v/work/$1" add README &&
        git -C "$v/work/$1" commit -q -m "$1" && git -C "$v/work/$1" remote add origin "$t/remote.git" &&
        git -C "$v/work/$1" push -q origin "main:$1" && git -C "$v/work/$1" fetch -q origin
}
mk pushed && echo 'build/' > "$v/work/pushed/.gitignore" && git -C "$v/work/pushed" add .gitignore &&
    git -C "$v/work/pushed" commit -q -m ignore && git -C "$v/work/pushed" push -q origin "main:pushed" &&
    git -C "$v/work/pushed" fetch -q origin && mkdir "$v/work/pushed/build" && echo out > "$v/work/pushed/build/x"
mk ahead && echo more >> "$v/work/ahead/README" && git -C "$v/work/ahead" commit -q -am "not pushed"
mk dirty && echo changed >> "$v/work/dirty/README" && echo new > "$v/work/dirty/new.txt"
git init -q -b main "$v/work/local" && echo l > "$v/work/local/f" && git -C "$v/work/local" add f && git -C "$v/work/local" commit -q -m local
mk stashed && echo s >> "$v/work/stashed/README" && git -C "$v/work/stashed" stash -q
# A worktree of a checkout with all pushed, with a change and a new file; its
# .git names its gitdir by the pod's path, /session/..., as in a session's pod.
mk main && git -C "$v/work/main" worktree add -q "$v/work/main-wt" -b feat origin/main 2>/dev/null &&
    echo wip >> "$v/work/main-wt/README" && echo new > "$v/work/main-wt/new.txt" &&
    sed -i "s|gitdir: $v/|gitdir: /session/|" "$v/work/main-wt/.git"
# Commits on a detached HEAD; notes in no repository; a file its repository
# ignores (a machine's settings), which the archive does not keep.
mk detached && git -C "$v/work/detached" checkout -q --detach && echo d >> "$v/work/detached/README" &&
    git -C "$v/work/detached" commit -q -am "on no branch"
echo "my report" > "$v/work/report.md"
mkdir "$v/work/pushed/.local" && echo 'token: secret' > "$v/work/pushed/.local/values.yaml" && echo '.local/' >> "$v/work/pushed/.gitignore" &&
    git -C "$v/work/pushed" commit -q -am "ignore .local" && git -C "$v/work/pushed" push -q origin "main:pushed" && git -C "$v/work/pushed" fetch -q origin

# A cold copy: kept, read back, said.
out="$(tier copy "$s" "$s-c1" "$v")" || fail "a copy was not kept"
snap="$(echo "$out" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d["copy"]=="'"$s-c1"'" and d["files"]>5 and d["bytes"]>100000, d; print(d["snapshot"])')" ||
    fail "a copy's line does not say what was kept: $out"
restic -r "$t/repo" snapshots --json --tag "session=$s,copy=$s-c1,tier=cold" --host sessions | grep -q "\"$snap" || fail "the copy is not tagged with its session, name and tier"
# Tried again (a Job's pod retried): the same snapshot, read back again.
again="$(tier copy "$s" "$s-c1" "$v")" && [ "$(echo "$again" | python3 -c 'import json,sys; print(json.load(sys.stdin)["snapshot"])')" = "$snap" ] ||
    fail "a copy tried again was kept twice, or failed: $again"
# A copy that does not hold what the directory holds is refused.
echo changed >> "$v/supervisor.log"
if quiet tier copy "$s" "$s-c1" "$v"; then fail "a copy that differs from its directory was taken as good"; fi
echo started > "$v/supervisor.log"

# Restored into a new volume: the same tree, byte for byte, links and modes.
tier restore "$s" "$s-c1" "$t/new" >/dev/null || fail "the copy was not restored"
diff -r --no-dereference "$v" "$t/new" >/dev/null || fail "what was restored differs from the volume: $(diff -r --no-dereference "$v" "$t/new" | head -5)"
[ "$(readlink "$t/new/projects/-session-work/latest")" = "$s.jsonl" ] || fail "a link was not restored as a link"
# Restored again over a try that was cut off.
echo partial > "$t/new/leftover"
tier restore "$s" "$s-c1" "$t/new" >/dev/null && [ ! -e "$t/new/leftover" ] || fail "a restore over a cut-off try kept what that left"
if quiet tier restore "$s" "$s-none" "$t/none"; then fail "a copy that is not there was restored"; fi
# By its snapshot's ID, as the dispatcher's record keeps it; and not as another session's.
tier restore "$s" "$snap" "$t/byid" >/dev/null && diff -r --no-dereference "$v" "$t/byid" >/dev/null || fail "the copy was not restored by its snapshot's ID"
if quiet tier restore 99999999-2222-4333-8444-555555555555 "$snap" "$t/other"; then fail "a session's copy was restored as another session's"; fi

# A second round's cold copy forgets the one it replaces once it reads back.
echo more >> "$v/supervisor.log"
out2="$(tier copy "$s" "$s-c2" "$v")" || fail "a second cold copy was not kept"
snap2="$(echo "$out2" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d["forgot"]=="'"$snap"'", d; print(d["snapshot"])')" ||
    fail "a second cold copy did not forget the first: $out2"
snap="$snap2"
# The archive Job has no volume: the pod's paths are not there.
mv "$v" "$t/volume-gone" && v="$t/volume-gone"
# Archived: the transcripts, the record, and what was not pushed.
out="$(SESSION_RECORD='{"id":"'"$s"'","task":"t1"}' tier archive "$s" "$snap" "$s-a1")" || fail "the copy was not archived"
echo "$out" | python3 -c 'import json,sys
d = json.load(sys.stdin)
assert d["copy"] == "'"$s-a1"'" and d["forgot"] == "'"$snap"'", d
for w in ("ahead(commits)", "dirty(changes untracked)", "local(", "stashed(stash)", "main-wt(changes untracked)",
          "detached(commits)", "4 files in no repository", "ignored, not kept: 2 paths"):
    assert w in d["kept"], (w, d["kept"])
assert "pushed(" not in d["kept"] and "work/main(" not in d["kept"], d["kept"]' || fail "the archive's line does not say what it kept and forgot: $out"
restic -r "$t/repo" snapshots --json --tag "tier=cold" | grep -q '"id"' && fail "a cold copy was not forgotten once archived"
tier restore "$s" "$s-a1" "$t/arch" >/dev/null || fail "the archive cannot be restored"
[ "$(cd "$t/arch" && find . -type f | LC_ALL=C sort | tr '\n' ' ')" = "./commands/1.exit ./commands/1.log ./ignored.tsv ./kept.tsv ./projects/-session-work/$s.jsonl ./record.json ./supervisor.log ./work/ahead/repo.bundle ./work/detached/repo.bundle ./work/dirty/changes.patch ./work/dirty/repo.bundle ./work/dirty/untracked.tar ./work/local/repo.bundle ./work/main-wt/changes.patch ./work/main-wt/repo.bundle ./work/main-wt/untracked.tar ./work/report.md ./work/stashed/repo.bundle " ] ||
    fail "the archive holds other than the transcript, the record and the work not pushed: $(cd "$t/arch" && find . -type f | LC_ALL=C sort | tr '\n' ' ')"
cmp -s "$t/arch/projects/-session-work/$s.jsonl" "$v/projects/-session-work/$s.jsonl" || fail "the archive's transcript is not the session's"
grep -q '"task":"t1"' "$t/arch/record.json" || fail "the archive does not hold the record"
git clone -q "$t/arch/work/ahead/repo.bundle" "$t/ahead" && [ "$(git -C "$t/ahead" log -1 --format=%s)" = "not pushed" ] ||
    fail "the bundle does not hold the commit that was not pushed"
git clone -q "$t/arch/work/dirty/repo.bundle" "$t/dirty" && git -C "$t/dirty" apply "$t/arch/work/dirty/changes.patch" &&
    tar -C "$t/dirty" -xf "$t/arch/work/dirty/untracked.tar" && diff -r -x .git "$v/work/dirty" "$t/dirty" >/dev/null ||
    fail "the working directory with changes does not come back from its bundle, patch and untracked files"
git clone -q "$t/arch/work/detached/repo.bundle" "$t/detached" 2>/dev/null; git -C "$t/detached" log --format=%s -1 HEAD 2>/dev/null | grep -qx "on no branch" ||
    fail "the bundle does not hold the commit on a detached HEAD"
[ "$(tar -xOf "$t/arch/work/main-wt/untracked.tar" new.txt)" = new ] && grep -q '^+wip' "$t/arch/work/main-wt/changes.patch" ||
    fail "the worktree's change and new file are not kept"
grep -qx 'my report' "$t/arch/work/report.md" || fail "a file in no repository is not kept"
grep -q '^work/pushed/\.local/\?	' "$t/arch/ignored.tsv" && grep -q '^work/pushed/build/\?	' "$t/arch/ignored.tsv" ||
    fail "the ignored paths are not listed: $(cat "$t/arch/ignored.tsv")"
git -C "$t/arch/work/stashed/repo.bundle" bundle list-heads 2>/dev/null | grep -q refs/stash ||
    git bundle list-heads "$t/arch/work/stashed/repo.bundle" | grep -q refs/stash || fail "the stash is not in the bundle"
# Tried again after it was kept: the same archive, nothing else forgotten.
tier archive "$s" "$snap" "$s-a1" >/dev/null || fail "an archive tried again failed"
[ "$(restic -r "$t/repo" snapshots --json --tag "session=$s" | python3 -c 'import json,sys; print(len(json.load(sys.stdin)))')" = 1 ] ||
    fail "an archive tried again left other than one copy"
echo "check-session-tier: copies, restores and archives as the reconciler needs"
