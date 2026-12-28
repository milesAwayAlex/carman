#!/usr/bin/env bash
# Checks, without a cluster, the command that moves a session's volume
# between storage tiers (deploy/agent/session-tier, ADR 0099):
# a cold copy kept and read back, kept once when tried again, refused when it
# does not match; restored whole into another directory; reduced to an
# archive that holds the transcripts, the record and the working directories
# with work not pushed, and nothing else, the cold copy forgotten, in three
# steps of which the one that reads the session's repositories has no
# credential and runs nothing their configuration names; a lock the
# nightly backup holds waited for, within the Job's time, and a stale one
# removed; a read-back restored in the scratch directory and removed, one
# that fails kept for the next try to read back only, one with no room
# not started (the names of a hard-linked file counted as one file, as
# restic restores them), one kept with other directories left out taken
# again, one restored in part
# never taken as whole; two tries' snapshots of one copy taken as the
# newest; dependency directories left out of a cold copy and named where
# it is restored or archived; a volume with nothing to keep recorded empty,
# with no snapshot and, the first time, no restic; read-only directories (a
# Go module cache's) archived, over what a try cut off left too, their
# modes kept and no link out followed; what a wake from an archive could
# not put back kept by the copies after it; the Job's time counted
# from its start; and a failure's reason said, with no credential. Needs
# restic, python3 and git.
#
# The volume holds Codex's home beside the first harness's transcripts
# (ADR 0148, decision 5; a task moved across harnesses keeps one volume):
# the cold copy keeps it whole, and no name SESSION_COLD_EXCLUDE may give
# leaves out a conversation; the archive keeps, of a Codex home (codex/ at
# the volume's top, a home's .codex), its conversations and the sessions'
# marks, and not its sign-in, configuration, state, logs or caches. The
# script runs no harness: the first column holds Codex's home on the whole
# volume, and the Codex column tries Codex's home alone, on a small one.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_side claude codex
cd "$(dirname "$0")/.."
for c in restic python3 git; do
    command -v "$c" >/dev/null || harness_skip "$c is not here"
done
t="$(mktemp -d)"
tidy() { chmod -R u+rwX "$t" 2>/dev/null || true; rm -rf "$t"; }  # read-only directories too
trap tidy EXIT
fail() { echo "check-session-tier: $*" >&2; exit 1; }
tier() { sh deploy/agent/session-tier "$@"; }
# The archive's three Jobs, the scratch volume all they share; the middle
# one reads the session's repositories, with no credential.
archive_steps() {  # SESSION FROM TO
    { [ ! -e "$t/scratch" ] || chmod -R u+rwX "$t/scratch"; } && rm -rf "$t/scratch" && mkdir "$t/scratch"
    SESSION_SCRATCH="$t/scratch" tier archive-fetch "$@" >/dev/null &&
        env -i PATH="$PATH" SESSION_SCRATCH="$t/scratch" sh deploy/agent/session-tier archive-reduce >/dev/null &&
        SESSION_SCRATCH="$t/scratch" tier archive "$@"
}
export BACKUP_REPOSITORY="$t/repo" RESTIC_PASSWORD=check RESTIC_CACHE_DIR="$t/cache"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null GIT_AUTHOR_NAME=a GIT_AUTHOR_EMAIL=a@example.invalid \
    GIT_COMMITTER_NAME=a GIT_COMMITTER_EMAIL=a@example.invalid
quiet() { "$@" >/dev/null 2>&1; }

# Codex's home on the volume (CODEX_HOME=/session/codex, ADR 0148), as
# Codex 0.177.4 lays it out at a turn: this session's conversation and the
# one of the session before it (each named by its mark), one Codex moved to
# archived_sessions, a mark half-written; and what a start lays out again,
# Codex's state databases, logs, caches and temporary files. And a home's
# .codex elsewhere on the volume (a standing agent's home), with a
# conversation and a sign-in.
cid=01a279cd-0a71-7e91-87fc-1f5e1ed70b85 cpred=01a279cc-9907-7952-ab81-da037e40864b
codex_home() {  # VOLUME
    ch="$1/codex"
    mkdir -p "$ch/sessions/2026/12/15" "$ch/sessions/2026/12/14" "$ch/archived_sessions/2026/12/01" "$ch/log" "$ch/cache" \
        "$ch/shell_snapshots" "$ch/tmp/arg0/codex-arg0x" "$ch/thread-writer-locks" "$ch/skills" "$1/home/.codex/sessions/2026/12/10"
    printf '{"type":"session_meta","payload":{"id":"%s"}}\n{"type":"response_item","payload":{"type":"message","role":"user"}}\n' "$cid" > "$ch/sessions/2026/12/15/rollout-2026-12-15T13-03-30-$cid.jsonl"
    printf '{"type":"session_meta","payload":{"id":"%s"}}\n' "$cpred" > "$ch/sessions/2026/12/14/rollout-2026-12-14T09-00-00-$cpred.jsonl"
    printf '{"type":"session_meta","payload":{"id":"old"}}\n' > "$ch/archived_sessions/2026/12/01/rollout-2026-12-01T09-00-00-01a279c0-0000-7000-8000-000000000000.jsonl"
    echo "$cid" > "$ch/carman-session-$s" && echo "$cpred" > "$ch/carman-session-$pred" && echo half > "$ch/carman-session-$s.new"
    echo '{"auth_mode":"chatgpt","tokens":{"access_token":"placeholder"}}' > "$ch/auth.json"
    echo 'model = "m"' > "$ch/config.toml" && echo 'instructions' > "$ch/AGENTS.md" && echo 1 > "$ch/installation_id" && echo '{}' > "$ch/models_cache.json"
    for db in state_5 logs_2 goals_1 memories_1 queue_1 thread_history_1 turn_metadata_1; do echo "$db" > "$ch/$db.sqlite"; done
    echo wal > "$ch/state_5.sqlite-wal" && echo log > "$ch/log/codex-tui.log" && echo c > "$ch/cache/x" && echo 'export A=1' > "$ch/shell_snapshots/s.sh" &&
        : > "$ch/thread-writer-locks/.coordination.lock" && : > "$ch/.sandbox_migration" && ln -s /usr/local/bin/codex "$ch/tmp/arg0/codex-arg0x/apply_patch" &&
        ln -s /etc/agent/skills "$ch/skills/shared"
    printf '{"type":"session_meta"}\n' > "$1/home/.codex/sessions/2026/12/10/rollout-2026-12-10T08-00-00-01a279c1-0000-7000-8000-000000000000.jsonl"
    echo '{"tokens":{}}' > "$1/home/.codex/auth.json" && echo 'model = "m"' > "$1/home/.codex/config.toml"
}
# Of an archive (DIR) of a volume that codex_home laid out, made from
# the session's copy: the Codex home's conversations and marks as they
# were, and nothing else (no link either: its temporary files' and
# skills'), said in kept.tsv.
codex_archived() {  # DIR VOLUME
    [ "$(cd "$1" && find codex/sessions codex/archived_sessions home/.codex/sessions codex/carman-session-* -type f | LC_ALL=C sort | tr '\n' ' ')" = "codex/archived_sessions/2026/12/01/rollout-2026-12-01T09-00-00-01a279c0-0000-7000-8000-000000000000.jsonl codex/carman-session-$pred codex/carman-session-$s codex/sessions/2026/12/14/rollout-2026-12-14T09-00-00-$cpred.jsonl codex/sessions/2026/12/15/rollout-2026-12-15T13-03-30-$cid.jsonl home/.codex/sessions/2026/12/10/rollout-2026-12-10T08-00-00-01a279c1-0000-7000-8000-000000000000.jsonl " ] ||
        fail "the archive did not keep Codex's conversations and marks: $(cd "$1" && find codex home -type f | LC_ALL=C sort | tr '\n' ' ')"
    cmp -s "$1/codex/sessions/2026/12/15/rollout-2026-12-15T13-03-30-$cid.jsonl" "$2/codex/sessions/2026/12/15/rollout-2026-12-15T13-03-30-$cid.jsonl" &&
        [ "$(cat "$1/codex/carman-session-$s")" = "$cid" ] || fail "the archive's Codex conversation or mark is not the session's"
    [ "$(cd "$1" && find codex home -not -type d | LC_ALL=C sort | grep -v '/sessions/\|/archived_sessions/\|/carman-session-' | tr '\n' ' ')" = "" ] ||
        fail "the archive kept of Codex's home other than its conversations and marks: $(cd "$1" && find codex home -not -type d | grep -v '/sessions/\|/archived_sessions/')"
    grep -qx "codex	Codex's conversations (3) and session marks (2); not its sign-in, configuration, state, logs or caches" "$1/kept.tsv" &&
        grep -qx "home/.codex	Codex's conversations (1) and session marks (0); not its sign-in, configuration, state, logs or caches" "$1/kept.tsv" ||
        fail "the archive's kept.tsv does not say what it kept of Codex's homes: $(cat "$1/kept.tsv")"
}
# Of a volume codex_home laid out, restored from a cold copy (DIR): the
# Codex home whole, its conversations and marks and all the rest.
codex_cold() {  # DIR
    for f in "codex/sessions/2026/12/15/rollout-2026-12-15T13-03-30-$cid.jsonl" "codex/carman-session-$s" "codex/carman-session-$pred" \
        codex/archived_sessions/2026/12/01 codex/auth.json codex/config.toml codex/state_5.sqlite codex/log/codex-tui.log home/.codex/auth.json; do
        [ -e "$1/$f" ] || fail "the cold copy did not keep Codex's home whole: $f"
    done
}
s=11111111-2222-4333-8444-555555555555 pred=11111111-2222-4333-8444-000000000000

# The Codex column: Codex's home on a small volume beside a transcript,
# through a cold copy and its restore, a copy that leaves dependencies
# out, and the archive. The rest of the volume's layout is the first
# column's, which holds Codex's home too.
if [ "$HARNESS" = codex ]; then
    cv="$t/volume-codex"
    mkdir -p "$cv/projects/-session-work" "$cv/work" && echo '{"said":"hello"}' > "$cv/projects/-session-work/$s.jsonl" && echo notes > "$cv/work/notes.md"
    codex_home "$cv"
    tier copy "$s" "$s-c1" "$cv" >/dev/null || fail "a copy of a volume with Codex's home was not kept"
    tier restore "$s" "$s-c1" "$t/codex-new" >/dev/null && diff -r --no-dereference "$cv" "$t/codex-new" >/dev/null ||
        fail "a volume with Codex's home was not restored as it was"
    codex_cold "$t/codex-new"
    for n in codex .codex sessions archived_sessions; do
        if SESSION_COLD_EXCLUDE="node_modules $n" quiet tier copy "$s" "$s-c2" "$cv"; then fail "a SESSION_COLD_EXCLUDE that names $n was taken"; fi
    done
    SESSION_COLD_EXCLUDE='node_modules .pnpm-store' tier copy "$s" "$s-c2" "$cv" >/dev/null 2>&1 && tier restore "$s" "$s-c2" "$t/codex-deps" >/dev/null || fail "a copy of a volume with Codex's home that leaves dependencies out failed"
    codex_cold "$t/codex-deps"
    out="$(SESSION_RECORD='{"id":"'"$s"'"}' archive_steps "$s" "$s-c2" "$s-a1")" || fail "a volume with Codex's home was not archived"
    grep -q 'codex(codex: 3 conversations, 2 marks); home/.codex(codex: 1 conversations, 0 marks)' <<<"$out" || fail "the archive's line does not say what it kept of Codex's homes: $out"
    tier restore "$s" "$s-a1" "$t/codex-arch" >/dev/null || fail "the archive of a volume with Codex's home cannot be restored"
    codex_archived "$t/codex-arch" "$cv"
    [ -f "$t/codex-arch/projects/-session-work/$s.jsonl" ] && grep -qx notes "$t/codex-arch/work/notes.md" || fail "the archive beside Codex's home lost the transcript or the notes"
    echo "check-session-tier: Codex's home on a session's volume: kept whole by a cold copy and its restore, no name a cold copy may leave out cuts its conversations, and its conversations and marks kept by the archive, not its sign-in, configuration, state, logs or caches"
    exit 0
fi

git init -q -b main "$t/seed"
echo old > "$t/seed/file"
git -C "$t/seed" add file
git -C "$t/seed" commit -qm old
echo current > "$t/seed/file"
git -C "$t/seed" commit -qam current
git clone -q --bare "$t/seed" "$t/server.git"
git -C "$t/server.git" config uploadpack.allowFilter true

# R6: an orphan branch without its first commit does not mean the other
# branches are empty. And a clean outer checkout says nothing about a
# submodule's own commits, even after deinit or in a linked worktree.
local_work="$t/local-work"
w="$local_work/whole/work"
git clone -q "$t/server.git" "$w/orphan"
echo private > "$w/orphan/file"
git -C "$w/orphan" commit -qam private
orphan_tip="$(git -C "$w/orphan" rev-parse HEAD)"
git -C "$w/orphan" switch -q --orphan fresh
echo staged > "$w/orphan/new" && git -C "$w/orphan" add new && echo edited > "$w/orphan/new"
git clone -q "$t/server.git" "$t/outer"
git -C "$t/outer" -c protocol.file.allow=always submodule --quiet add "$t/server.git" mod
git -C "$t/outer" commit -qm mod
git clone -q --bare "$t/outer" "$t/outer.git"
git -c protocol.file.allow=always clone -q --recurse-submodules "$t/outer.git" "$w/sub"
echo private > "$w/sub/mod/file"
git -C "$w/sub/mod" commit -qam private
mod_tip="$(git -C "$w/sub/mod" rev-parse HEAD)"
cp -R "$w/sub" "$w/deinit"
git -C "$w/deinit" submodule --quiet deinit -f mod
mkfifo "$w/sub/mod/pipe"
git -C "$w/sub" worktree add -q -b linked "$w/linked"
git -C "$w/linked" -c protocol.file.allow=always submodule --quiet update --init
echo linked > "$w/linked/mod/file"
git -C "$w/linked/mod" commit -qam linked
sed -i "s|gitdir: $local_work/whole/|gitdir: /session/|" "$w/linked/.git"
printf '.env\nbuild/\n' > "$w/sub/mod/.gitignore" && echo secret > "$w/sub/mod/.env"
git init -q "$w/sub/mod/build/inner" && echo precious > "$w/sub/mod/build/inner/notes"
git -C "$w/sub/mod" config branch.side.remote 'https://user:secret@example.invalid/r.git?token=secret'
git -C "$w/sub/mod" update-ref -m 'pull https://user:secret@example.invalid/r.git?token=secret' refs/heads/side HEAD
mkdir "$w/sub/mod/logs" && echo 'https://user:keep@example.invalid/file' > "$w/sub/mod/logs/file"
git -C "$w/sub/mod" remote add other 'https://user:secret@example.invalid/r.git?token=secret'
# The linked checkout that did not initialize a submodule can be
# dropped. Only the main one needs to retain an off-volume module.
git -C "$w/sub" worktree add -q -b clean "$w/clean"
echo main-only > "$w/sub/.git/MERGE_MSG"
git -C "$w/sub" update-ref refs/worktree/main-only HEAD
sed -i "s|gitdir: $local_work/whole/|gitdir: /session/|" "$w/clean/.git"
git clone -q "$t/outer.git" "$w/other"
git -C "$w/other" worktree add -q -b outside "$t/outside"
git -C "$t/outside" -c protocol.file.allow=always submodule --quiet update --init
git -C "$t/outside/mod" commit -q --allow-empty -m precious
# A never-initialized submodule with an empty directory needs no space.
git clone -q "$t/outer.git" "$w/empty"
cp -R "$w/empty" "$w/notes" && echo local > "$w/notes/mod/notes"
# R6: work that an otherwise clean clone cannot get back from its remote.
for n in noted private away staged wtref inner; do
    git clone -q "$t/server.git" "$w/$n"
done
git -C "$w/noted" notes add -m precious
git -C "$w/private" update-ref refs/keep/only "$(git -C "$w/private" commit-tree -m precious 'HEAD^{tree}')"
for n in away staged wtref; do
    git -C "$w/$n" worktree add -q --detach "$t/$n-wt"
done
git -C "$t/away-wt" commit -q --allow-empty -m precious
echo precious > "$t/staged-wt/file" && git -C "$t/staged-wt" add file
git -C "$t/wtref-wt" update-ref refs/worktree/only "$(git -C "$t/wtref-wt" commit-tree -m precious 'HEAD^{tree}')"
mkdir "$w/inner/d" && echo tracked > "$w/inner/d/file" && git -C "$w/inner" add d &&
    git -C "$w/inner" commit -qm tracked && git -C "$w/inner" push -q origin HEAD:refs/heads/inner
git init -q "$w/inner/d" && git -C "$w/inner/d" commit -q --allow-empty -m precious
git init -q "$w/intent"
echo local > "$w/intent/notes" && git -C "$w/intent" add -N notes
git init -q "$w/unborn"
echo staged > "$w/unborn/file" && git -C "$w/unborn" add file && echo edited > "$w/unborn/file"
# A linked worktree in an unrelated clone is carried by that clone's
# tar. Its only commit is in the main checkout's object store.
git clone -q "$t/server.git" "$w/main-owner"
git clone -q "$t/server.git" "$w/container"
git -C "$w/main-owner" worktree add -q --detach "$w/container/tree"
git -C "$w/container/tree" commit -qm nested --allow-empty
sed -i "s|$local_work/whole/|/session/|" "$w/container/tree/.git" "$w/main-owner/.git/worktrees/tree/gitdir"
env -i PATH="$PATH" SESSION_SCRATCH="$local_work" sh deploy/agent/session-tier archive-reduce >/dev/null ||
    fail "an orphan branch or a submodule failed the archive"
a="$local_work/archive"
grep -q '^work/orphan	whole (HEAD has no commit' "$a/kept.tsv" &&
    [ "$(git -C "$a/work/orphan" symbolic-ref HEAD)" = refs/heads/fresh ] &&
    [ "$(git -C "$a/work/orphan" rev-parse main)" = "$orphan_tip" ] &&
    [ "$(git -C "$a/work/orphan" show main:file)" = private ] &&
    [ "$(git -C "$a/work/orphan" show :new)" = staged ] && grep -qx edited "$a/work/orphan/new" ||
    fail "the archive lost the orphan branch, its index, its edits or another branch's commit"
[ "$(cut -f1 "$a/pushed.tsv")" = $'work/clean\nwork/empty' ] || fail "the archive mistook a submodule's work for pushed work"
tar -xf "$a/work/container/untracked.tar" -C "$a/work/container" &&
    [ "$(git -C "$a/work/container/tree" log -1 --format=%s)" = nested ] ||
    fail "a linked worktree in another repository lost its detached commit"
for n in sub linked deinit notes other; do
    grep -q "^work/$n	whole (.*submodule" "$a/kept.tsv" || fail "the archive did not say why it kept $n whole"
done
[ "$(git -C "$a/work/sub/mod" rev-parse HEAD)" = "$mod_tip" ] &&
    [ "$(git -C "$a/work/sub/mod" show HEAD:file)" = private ] && [ -p "$a/work/sub/mod/pipe" ] &&
    [ "$(git -C "$a/work/linked/mod" show HEAD:file)" = linked ] &&
    [ ! -e "$a/work/linked/.git/MERGE_MSG" ] && [ ! -e "$a/work/linked/.git/refs/worktree/main-only" ] &&
    [ "$(git --git-dir="$a/work/deinit/.git/modules/mod" show HEAD:file)" = private ] &&
    [ "$(git --git-dir="$a/work/other/.git/worktrees/outside/modules/mod" log -1 --format=%s)" = precious ] &&
    grep -qx local "$a/work/notes/mod/notes" || fail "the archive lost a submodule's work"
[ "$(git -C "$a/work/sub/mod" config branch.side.remote)" = https://example.invalid/r.git ] &&
    [ "$(git -C "$a/work/sub/mod" reflog show -1 --format=%gs side)" = 'pull https://example.invalid/r.git' ] &&
    grep -Fqx 'https://user:keep@example.invalid/file' "$a/work/sub/mod/logs/file" &&
    [ "$(git -C "$a/work/sub/mod" remote get-url other)" = https://example.invalid/r.git ] &&
    [ ! -e "$a/work/sub/mod/.env" ] && grep -q '^work/sub/mod/.env	' "$a/ignored.tsv" ||
    fail "the archive kept a submodule's ignored file or remote credential"
tar -xOf "$a/work/sub/mod/build/inner/untracked.tar" notes | grepq -x precious ||
    fail "the archive lost a repository in a directory a submodule ignores"

for n in noted private; do
    git init -q "$t/read-$n"
    git -C "$t/read-$n" fetch -q --update-head-ok "$a/work/$n/repo.bundle" '+refs/*:refs/*'
done
[ "$(git -C "$t/read-noted" notes show main)" = precious ] &&
    [ "$(git -C "$t/read-private" log -1 --format=%s refs/keep/only)" = precious ] ||
    fail "the bundle lost a note or a local commit on a private ref"
[ "$(git -C "$a/work/away" log -1 --format=%s worktrees/away-wt/HEAD)" = precious ] &&
    [ "$(git --git-dir="$a/work/staged/.git/worktrees/staged-wt" show :file)" = precious ] &&
    [ "$(git --git-dir="$a/work/wtref/.git/worktrees/wtref-wt" log -1 --format=%s refs/worktree/only)" = precious ] ||
    fail "the archive lost a detached commit, staged file or private ref of a worktree outside the volume"
[ "$(git -C "$a/work/inner/d" log -1 --format=%s)" = precious ] &&
    grep -qx local "$a/work/intent/notes" &&
    [ "$(git -C "$a/work/unborn" show :file)" = staged ] && grep -qx edited "$a/work/unborn/file" ||
    fail "the archive lost a nested commit, an intent-to-add file or edits made after staging the first file"

# A worktree of a bare repository becomes a standalone checkout.
bare="$t/bare-tree"
git clone -q --bare "$t/server.git" "$bare/whole/r.git"
git -C "$bare/whole/r.git" worktree add -q -b side "$bare/whole/w"
git -C "$bare/whole/w" switch -q --orphan fresh
sed -i "s|gitdir: $bare/whole/|gitdir: /session/|" "$bare/whole/w/.git"
env -i PATH="$PATH" SESSION_SCRATCH="$bare" sh deploy/agent/session-tier archive-reduce >/dev/null &&
    [ "$(git -C "$bare/archive/w" rev-parse --is-inside-work-tree)" = true ] ||
    fail "a worktree of a bare repository was restored as bare"

# A linked reftable has private refs beside its shared branches.
# Copying one table over the other leaves the branch without a tip.
tables="$t/tables"
w="$tables/whole/work"
if quiet git init -q -b main --ref-format=reftable "$w/main"; then
    git -C "$w/main" commit -q --allow-empty -m initial
    git -C "$w/main" worktree add -q -b topic "$w/linked"
    git -C "$w/linked" commit -q --allow-empty -m precious
    echo staged > "$w/linked/file" && git -C "$w/linked" add file && echo later > "$w/linked/file"
    sed -i "s|$tables/whole/|/session/|" "$w/linked/.git" "$w/main/.git/worktrees/linked/gitdir"
    # A bare common directory inside an ignored path is absent on wake.
    git init -q -b main "$w/outer"
    echo cache/ > "$w/outer/.gitignore" && git -C "$w/outer" add .gitignore && git -C "$w/outer" commit -qm ignore
    git init -q --bare -b main --ref-format=reftable "$w/outer/cache/r.git"
    git -C "$w/outer/cache/r.git" worktree add -q --orphan -b private "$w/borrowed"
    echo only > "$w/borrowed/local" && git -C "$w/borrowed" add local && git -C "$w/borrowed" commit -qm precious
    sed -i "s|$tables/whole/|/session/|" "$w/borrowed/.git" "$w/outer/cache/r.git/worktrees/borrowed/gitdir"
    env -i PATH="$PATH" SESSION_SCRATCH="$tables" sh deploy/agent/session-tier archive-reduce >/dev/null &&
        [ "$(git -C "$tables/archive/work/borrowed" show HEAD:local)" = only ] &&
        [ "$(git -C "$tables/archive/work/linked" log -1 --format=%s)" = precious ] &&
        [ "$(git -C "$tables/archive/work/linked" show :file)" = staged ] &&
        grep -qx later "$tables/archive/work/linked/file" || fail "the linked reftable lost its branch or edits"
fi

# R6: a shared clone may borrow the only copy of a commit from a
# checkout the archive will drop. Keeping the borrower whole is not
# enough. The reduce must fail before it can give up the cold copy.
shared="$t/shared"
w="$shared/whole/work"
git clone -q "$t/server.git" "$w/lender"
echo borrowed > "$w/lender/file" && git -C "$w/lender" commit -qam borrowed
git clone -q --shared "$w/lender" "$w/borrower"
git -C "$w/borrower" switch -q --orphan fresh
git -C "$w/lender" reset -q --hard origin/main
echo /session/work/lender/.git/objects > "$w/borrower/.git/objects/info/alternates"
if env -i PATH="$PATH" SESSION_SCRATCH="$shared" sh deploy/agent/session-tier archive-reduce > "$t/shared.log" 2>&1; then
    fail "the archive dropped a shared clone's borrowed commit"
fi
grep -q 'cannot keep work/borrower whole: it borrows git objects' "$t/shared.log" && [ -d "$w/lender/.git" ] ||
    fail "the archive did not stop and explain the borrowed objects"

# R6: the lender was on the shared claim. Missing, or present but
# missing the objects, it is named in the reason the dispatcher gets.
for state in gone empty; do
    scratch="$t/lender-$state"
    lender="$scratch/shared/source"
    git clone -q "$t/server.git" "$lender"
    git clone -q --shared "$lender" "$scratch/whole/work/clone"
    mv "$lender" "$scratch/aside"
    if [ "$state" = empty ]; then git init -q "$lender"; fi
    if env -i PATH="$PATH" SESSION_WORK="$scratch/shared" SESSION_SCRATCH="$scratch" sh deploy/agent/session-tier archive-reduce > "$t/refused" 2>&1; then
        fail "the archive accepted a $state lender"
    fi
    [ -d "$scratch/whole/work/clone" ] && ! grep -q Traceback "$t/refused" &&
        tail -1 "$t/refused" | grep -F "work/clone whole: it borrows git objects from $lender/.git/objects" >/dev/null ||
        fail "the $state lender or its borrower is missing from the refusal: $(cat "$t/refused")"
done

# R6: the wake test (TestR6_AnArchiveIsPutBack) takes a partial clone
# through reduce and the session's actual restore. Here a local commit
# names a historical blob the clone never fetched, even as part of its
# checkout. Neither a bundle nor the deletion patch can be made offline.
offline="$t/offline"
repo="$offline/whole/work/partial"
git clone -q --filter=blob:none "file://$t/server.git" "$repo"
old="$(git -C "$repo" rev-parse HEAD~:file)"
git -C "$repo" rev-list --objects --missing=print --all | grepq -Fx "?$old" || fail "the partial clone has the old blob"
mv "$t/server.git" "$t/server-away.git"
git -C "$repo" update-index --add --cacheinfo "100644,$old,absent"
tree="$(git -C "$repo" write-tree --missing-ok)"
tip="$(git -C "$repo" commit-tree "$tree" -p HEAD -m local)"
git -C "$repo" update-ref HEAD "$tip"
echo edited > "$repo/file"
echo untracked > "$repo/notes"
echo .env > "$repo/.gitignore"
echo secret > "$repo/.env"
git -C "$repo" remote add other 'https://user:secret@example.invalid/r.git?token=secret'
env -i PATH="$PATH" SESSION_SCRATCH="$offline" sh deploy/agent/session-tier archive-reduce >/dev/null ||
    fail "the partial clone with an absent object failed the archive"
repo="$offline/archive/work/partial"
grep -q '^work/partial	whole (partial clone' "$offline/archive/kept.tsv" &&
    [ "$(git -C "$repo" rev-parse HEAD)" = "$tip" ] && grep -qx edited "$repo/file" && grep -qx untracked "$repo/notes" &&
    [ "$(git -C "$repo" remote get-url other)" = https://example.invalid/r.git ] &&
    [ ! -e "$repo/.env" ] && [ ! -e "$repo/repo.bundle" ] && [ ! -e "$repo/remotes" ] ||
    fail "the offline fallback lost work, retained ignored files or credentials, or left archive files in the checkout"
grep -q '^work/partial	whole (partial clone could not be packed offline: bundle create refused: fatal: could not fetch [0-9a-f]* from promisor remote; HEAD has a file never fetched)$' "$offline/archive/kept.tsv" &&
    grep -q 'work/partial(whole partial clone: bundle create refused: fatal: ' "$offline/kept" ||
    fail "the offline fallback does not say which step refused and why: $(cat "$offline/archive/kept.tsv" "$offline/kept")"

# R6: a partial clone's refs can reach objects it never fetched, and git
# then refuses to bundle them: a release tag on no branch, which a plain
# clone brings; a pull request's head; a branch since deleted, or
# rewritten, upstream. Each is bundled with every object that is here and
# no other, never kept whole; the wake is TestR6_AnArchiveIsPutBack's.
holes="$t/holes"
seed="$t/holes-seed" server="$t/holes.git"
git init -q -b main "$seed"
for n in one two; do echo "$n" > "$seed/file" && git -C "$seed" add file && git -C "$seed" commit -qm "$n"; done
theirs() {  # REF [AGAIN]: two commits of another's, on no branch but REF
    git -C "$seed" switch -q --detach main
    for n in first second; do echo "$1 $n ${2:-}" > "$seed/theirs" && git -C "$seed" add theirs && git -C "$seed" commit -qm "$1 $n"; done
    git -C "$seed" push -qf "$server" "HEAD:$1"
}
git clone -q --bare "$seed" "$server"
git -C "$server" config uploadpack.allowFilter true
holed() { git clone -q --filter=blob:none "file://$server" "$holes/whole/work/$1" && repo="$holes/whole/work/$1"; }
own() { echo "own $1" > "$repo/own" && git -C "$repo" add own && git -C "$repo" commit -qm "own $1"; }
theirs refs/heads/deleted
theirs refs/heads/rewritten
theirs refs/pull/7/head
holed deleted && git -C "$repo" switch -q deleted && own deleted &&
    echo stashed > "$repo/file" && git -C "$repo" stash -q
holed rewritten && git -C "$repo" switch -q rewritten && git -C "$repo" switch -q main && own rewritten
holed pull && git -C "$repo" fetch -q origin pull/7/head:pr-7 && echo edited > "$repo/file"
git -C "$server" update-ref -d refs/heads/deleted && theirs refs/heads/rewritten again
for n in deleted rewritten; do git -C "$holes/whole/work/$n" fetch -q --prune; done
git -C "$server" update-ref -d refs/heads/rewritten
# What packed before does still, with no object left out: the session's
# own branch, squash-merged and then deleted upstream, and the refs of
# another remote, fetched whole.
holed squashed && git -C "$repo" switch -qc topic && own squashed && git -C "$repo" push -q origin topic
git -C "$server" update-ref -d refs/heads/topic && git -C "$repo" fetch -q --prune
git clone -q --bare "$seed" "$t/fork.git" && git -C "$seed" push -qf "$t/fork.git" HEAD:refs/heads/theirs
holed fork && own fork && git -C "$repo" config remote.fork.url "file://$t/fork.git" &&
    git -C "$repo" config remote.fork.fetch '+refs/heads/*:refs/remotes/fork/*' && git -C "$repo" fetch -q fork
# The tags last, as a clone made from here on brings them.
theirs refs/tags/v1 && git -C "$seed" tag -am annotated v1-signed && git -C "$seed" push -q "$server" v1-signed
holed tag && own tag
# A sparse checkout leaves files of HEAD unfetched: one that main has is
# fetched at the wake, though a tag reaches it too; one that only a pull
# request's head has might not be, and the clone is kept whole.
git -C "$seed" switch -q main && mkdir "$seed/sub" && git -C "$seed" show v1-signed:theirs > "$seed/sub/theirs" && git -C "$seed" add sub &&
    git -C "$seed" commit -qm sub && git -C "$seed" push -q "$server" main
git -C "$seed" switch -q --detach && echo only > "$seed/sub/only" && git -C "$seed" add sub && git -C "$seed" commit -qm only &&
    git -C "$seed" push -q "$server" HEAD:refs/pull/8/head
holed sparse && rm -rf "$repo" && git clone -q --sparse --filter=blob:none "file://$server" "$repo" && echo edited > "$repo/file"
cp -R "$repo" "$holes/whole/work/sparse-pull" && repo="$holes/whole/work/sparse-pull" &&
    git -C "$repo" fetch -q origin pull/8/head && git -C "$repo" switch -q --detach FETCH_HEAD
# What git bundles, not what refs/replace says: the session's commit
# replaced by one without its file. And names with a carriage return.
holed replaced && own replaced && commit="$(git -C "$repo" rev-parse HEAD)" &&
    git -C "$repo" replace "$commit" "$(git -C "$repo" commit-tree -p origin/main -m other 'origin/main^{tree}')" && git -C "$repo" reset -q --hard
holed return && git -C "$repo" switch -qc side && echo a > "$repo/"$'x\r?y' && echo b > "$repo/"$'x\r?' && echo after > "$repo/z" &&
    git -C "$repo" add . && git -C "$repo" commit -qm side && git -C "$repo" switch -q main
# What a bundle and a patch would lose keeps such a clone whole: a
# submodule, an edit git was told not to see, a shallow boundary, a second
# stash.
holed submodule && git -C "$repo" -c protocol.file.allow=always submodule --quiet add "file://$server" mod && git -C "$repo" commit -qm mod && echo precious > "$repo/mod/precious"
holed unfilled && cp -R "$holes/whole/work/submodule/.gitmodules" "$repo/" && git -C "$repo" update-index --add --cacheinfo "160000,$(git -C "$repo" rev-parse HEAD),mod" &&
    git -C "$repo" add .gitmodules && git -C "$repo" commit -qm mod && mkdir -p "$repo/mod" && echo precious > "$repo/mod/notes"
holed rebase && git -C "$repo" switch -qc mine origin/main~2 && echo mine > "$repo/file" && echo k > "$repo/k" && git -C "$repo" add k && git -C "$repo" commit -qam mine &&
    echo precious > "$repo/k" && ! quiet git -C "$repo" rebase --autostash origin/main && autostash="$(git -C "$repo" rev-parse "$(cat "$repo/.git/rebase-merge/autostash"):k")"
holed inner && mkdir "$repo/d" && echo t > "$repo/d/t" && git -C "$repo" add d && git -C "$repo" commit -qm d && git init -q "$repo/d" && git -C "$repo/d" commit -q --allow-empty -m precious
holed store && mkdir "$repo/.git/worktrees" && echo stray > "$repo/.git/worktrees/stray" && mkdir -p "$repo/.git/store/a" && echo precious > "$repo/.git/store/a/b"
holed borrows && echo /session/work/tag/.git/objects > "$repo/.git/objects/info/alternates"
mkdir -p "$t/partial-borrow/whole/work" && mv "$repo" "$t/partial-borrow/whole/work/borrows"
holed away && git -C "$repo" worktree add -q --detach "$t/partial/away-wt" && git -C "$t/partial/away-wt" commit -q --allow-empty -m precious && away="$(git -C "$t/partial/away-wt" rev-parse HEAD)"
# And what is none of these does not: a store with no file in it, a
# repository in an untracked or an ignored directory, a worktree on a
# branch, a submodule never checked out.
holed plain && own plain && mkdir -p "$repo/.git/store/a" && git init -q "$repo/new/inner" && echo x > "$repo/new/inner/x" && echo out/ > "$repo/.gitignore" && git init -q "$repo/out/deep/inner" && echo x > "$repo/out/deep/inner/x" &&
    git -C "$repo" worktree add -q -b side "$t/side-wt" && git -C "$repo" update-index --add --cacheinfo "160000,$(git -C "$repo" rev-parse HEAD),mod" && git -C "$repo" commit -qm mod && mkdir -p "$repo/mod"
# A finished rebase can leave REBASE_HEAD. Only a rebase still under way
# needs its git directory. A store can hold just a symlink to a directory.
git -C "$repo" update-ref REBASE_HEAD HEAD
holed link && mkdir "$repo/.git/store" && ln -s ../objects "$repo/.git/store/link"
# A whole copy must not lose a file tracked by the outer checkout even
# if the inner ignores its whole directory. Leave out its ignored sibling.
holed tracked && mkdir -p "$repo/d/config" && echo base > "$repo/d/config/file" &&
    git -C "$repo" add d && git -C "$repo" commit -qm tracked && git init -q "$repo/d" &&
    echo config/ >> "$repo/d/.git/info/exclude" && echo .env >> "$repo/.git/info/exclude" &&
    echo edited > "$repo/d/config/file" && echo untracked > "$repo/d/config/notes" && echo secret > "$repo/d/config/.env"
# An inner exclude must not open a third checkout and discard its .git.
holed third && mkdir -p "$repo/d/e" && echo tracked > "$repo/d/e/file" &&
    git -C "$repo" add d && git -C "$repo" commit -qm third && git init -q "$repo/d" &&
    echo e/ >> "$repo/d/.git/info/exclude" && git init -q "$repo/d/e" &&
    git -C "$repo/d/e" add file && git -C "$repo/d/e" commit -qm precious
# The patch against HEAD would lose the staged version (MM) and the
# new file staged and then removed from the checkout (AD).
holed both && echo staged > "$repo/file" && git -C "$repo" add file && echo edited > "$repo/file"
holed removed && echo staged > "$repo/new" && git -C "$repo" add new && rm "$repo/new"
# Force the whole fallback with an extra git directory entry. One nested
# repository ignores another, and one .git file names a missing directory.
holed nested && echo keep > "$repo/.git/store" && git init -q "$repo/new/inner" &&
    echo deps/ > "$repo/new/inner/.gitignore" && git init -q -b main "$repo/new/inner/deps/lib" &&
    git -C "$repo/new/inner/deps/lib" commit -q --allow-empty -m precious
holed dangling && echo keep > "$repo/.git/store" && mkdir "$repo/old" &&
    echo 'gitdir: /nonexistent/w' > "$repo/old/.git" && echo local > "$repo/old/file"
holed hidden && git -C "$repo" update-index --skip-worktree file && echo precious > "$repo/file" && echo new > "$repo/new"
holed assumed && git -C "$repo" update-index --assume-unchanged file && echo precious > "$repo/file" && echo new > "$repo/new"
holed shallow && git -C "$repo" fetch -q --depth 1 origin pull/7/head && git -C "$repo" switch -qc mine FETCH_HEAD && own shallow
holed stashes && for n in 1 2; do echo "$n" > "$repo/file" && git -C "$repo" stash -q; done
# HEAD moved with its checkout left alone: the commits pack, and the patch
# needs a blob that was never fetched.
holed moved && git -C "$repo" tag -d v1 v1-signed >/dev/null && git -C "$repo" update-ref HEAD HEAD~2 && echo new > "$repo/new"
# A full clone's bundle is git's own, byte for byte, and names no promisor.
git clone -q "$server" "$holes/whole/work/full" && repo="$holes/whole/work/full" && own full
git -C "$repo" bundle create -q "$t/full.bundle" --all HEAD
for n in deleted rewritten pull tag sparse replaced return plain; do
    git -C "$holes/whole/work/$n" --no-replace-objects rev-list --objects --missing=print --all HEAD --not --remotes=origin > "$t/holes-$n"
    grep -aq '^?' "$t/holes-$n" || fail "the partial clone $n has every object beyond its tracking refs"
    LC_ALL=C sed '/^?/d; s/ .*//' "$t/holes-$n" | LC_ALL=C sort > "$t/here-$n"
done
grep -qx "?$(git -C "$seed" rev-parse main:sub/theirs)" "$t/holes-sparse" && git -C "$holes/whole/work/sparse" ls-files -t sub | grepq '^S sub/theirs$' &&
    git -C "$holes/whole/work/sparse-pull" ls-files -t sub | grepq '^S sub/only$' || fail "the sparse checkouts have the files they should leave out"
# A clone at the top of the volume is kept whole, with an untracked
# repository in it: a wake puts nothing back over the volume's own files.
mkdir "$t/root-clone"
cp -R "$holes/whole/work/plain" "$t/root-clone/whole"
mv "$server" "$server.away"
env -i PATH="$PATH" SESSION_SCRATCH="$t/root-clone" sh deploy/agent/session-tier archive-reduce >/dev/null &&
    grep -q '^\.	whole (it is the volume.s own directory)$' "$t/root-clone/archive/kept.tsv" &&
    grep -qx x "$t/root-clone/archive/new/inner/x" && [ -d "$t/root-clone/archive/new/inner/.git" ] ||
    fail "a clone at the top of the volume lost an untracked repository"
if env -i PATH="$PATH" SESSION_SCRATCH="$t/partial-borrow" sh deploy/agent/session-tier archive-reduce > "$t/partial-borrow.log" 2>&1; then
    fail "an offline fallback that depends on borrowed objects was accepted"
fi
grep -q 'cannot keep work/borrows whole: it borrows git objects' "$t/partial-borrow.log" ||
    fail "the offline fallback did not explain the borrowed objects"
cp -R "$holes" "$t/holes-refused"
env -i PATH="$PATH" SESSION_SCRATCH="$holes" sh deploy/agent/session-tier archive-reduce >/dev/null || fail "partial clones with absent objects failed the archive"
kept="$holes/archive/kept.tsv"
for n in deleted rewritten pull tag sparse replaced return plain; do
    repo="$holes/archive/work/$n"
    grep -q "^work/$n	.*($(grep -ac '^?' "$t/holes-$n") objects never fetched, left to the remote)\$" "$kept" && [ -s "$repo/local-refs" ] && [ ! -e "$repo/repo.bundle.commits" ] ||
        fail "the partial clone $n was not bundled without its absent objects: $(cat "$kept")"
    # As a wake reads it: the pack after the header, marked a promisor's.
    grep -aqx '@filter=tree:0' "$repo/repo.bundle" && git init -q --bare "$t/read-$n" && sed '1,/^$/d' "$repo/repo.bundle" | git -C "$t/read-$n" index-pack --stdin >/dev/null &&
        git -C "$t/read-$n" cat-file --batch-all-objects --batch-check='%(objectname)' | LC_ALL=C sort | cmp -s - "$t/here-$n" ||
        fail "the bundle of $n does not hold just the objects that were in the clone"
done
[ "$(sed -n 's/^work\/squashed	//p; s/^work\/fork	//p' "$kept" | sort -u)" = commits ] && ! grep -aqs '^@filter' "$holes/archive/work/squashed/repo.bundle" "$holes/archive/work/fork/repo.bundle" ||
    fail "a partial clone whose own work is all here was not bundled as before: $(cat "$kept")"
grep -q '^work/moved	whole (partial clone could not be packed offline: diff refused: fatal: ' "$kept" && grep -qx new "$holes/archive/work/moved/new" ||
    fail "the fallback of a patch that cannot be made does not say so: $(cat "$kept")"
grep -q '^work/sparse-pull	whole (partial clone could not be packed offline: bundle create refused: fatal: .*; HEAD has a file never fetched)$' "$kept" ||
    fail "a checkout with files only its own commit has, never fetched, was not kept whole: $(cat "$kept")"
grep -q '^work/shallow	whole (partial clone could not be packed offline: bundle create refused: fatal: .*; its git directory has shallow)$' "$kept" ||
    fail "the shallow partial clone was not kept whole, or does not say why: $(cat "$kept")"
while IFS=: read -r n why; do
    grep -qx "work/$n	whole ($why)" "$kept" || fail "the partial clone $n was not kept whole, or does not say why: $(cat "$kept")"
done <<'WHOLE'
link:its git directory has store
nested:its git directory has store
store:its git directory has store
hidden:a file is marked assume-unchanged or skip-worktree
assumed:a file is marked assume-unchanged or skip-worktree
stashes:it has more than one stash
WHOLE
grep -qx "work/rebase	whole (it has staged and unstaged changes to the same path)" "$kept" || fail "the conflicted rebase was not kept whole"
grep -qx 'work/inner	whole (it has a repository among its files)' "$kept" &&
    grep -qx 'work/away	whole (a worktree outside the copy has commits on no branch)' "$kept" ||
    fail "the archive did not explain the nested repository or detached worktree"
[ "$(git -C "$holes/archive/work/third/d/e" log -1 --format=%s)" = precious ] ||
    fail "a nested ignore dropped the third checkout's git directory"
[ "$(git -C "$holes/archive/work/both" show :file)" = staged ] && grep -qx edited "$holes/archive/work/both/file" &&
    [ "$(git -C "$holes/archive/work/removed" show :new)" = staged ] && [ ! -e "$holes/archive/work/removed/new" ] ||
    fail "the archive lost the index or later changes to the checkout"
grep -qx edited "$holes/archive/work/tracked/d/config/file" && grep -qx untracked "$holes/archive/work/tracked/d/config/notes" &&
    [ ! -e "$holes/archive/work/tracked/d/config/.env" ] &&
    grep -q '^work/tracked/d/config/.env	' "$holes/archive/ignored.tsv" ||
    fail "a nested ignore hid an outer tracked edit or kept an ignored sibling"
[ -L "$holes/archive/work/link/.git/store/link" ] &&
    grep -qx "work/dangling	whole (it has a repository among its files)" "$kept" &&
    grep -qx local "$holes/archive/work/dangling/old/file" && grep -qx 'gitdir: /nonexistent/w' "$holes/archive/work/dangling/old/.git" &&
    git bundle list-heads "$holes/archive/work/nested/new/inner/deps/lib/repo.bundle" | grepq ' refs/heads/main$' ||
    fail "the archive lost a link, a dangling checkout or a repository ignored by a nested checkout"
grep -qx 'work/submodule	whole (it has a submodule git directory)' "$kept" &&
    grep -qx 'work/unfilled	whole (it has files at a submodule path)' "$kept" ||
    fail "a partial clone with submodule work should be kept whole before bundling"
for n in submodule/mod/precious hidden/file assumed/file unfilled/mod/notes store/.git/store/a/b; do grep -qx precious "$holes/archive/work/$n" || fail "the archive lost work/$n"; done
[ "$(git -C "$holes/archive/work/stashes" stash list | wc -l)" -eq 2 ] && [ -s "$holes/archive/work/shallow/.git/shallow" ] || fail "the archive lost a stash, or a shallow boundary"
[ "$(git -C "$holes/archive/work/rebase" cat-file -p "$autostash")" = precious ] && [ "$(git -C "$holes/archive/work/inner/d" log -1 --format=%s)" = precious ] &&
    [ "$(cat "$holes/archive/work/away/.git/worktrees/away-wt/HEAD")" = "$away" ] || fail "the archive lost what a rebase put aside, an inner repository or a worktree's commit"
cmp "$t/full.bundle" "$holes/archive/work/full/repo.bundle" && [ "$(ls "$holes/archive/work/full" | tr '\n' ' ')" = "head remotes repo.bundle " ] ||
    fail "a full clone's archive is not what it was"
# What git says is scrubbed: no path but the copy's, no credential. A git
# that refuses the prerequisite check says it here.
mkdir "$t/refusing" && printf '#!/bin/sh\ncase " $* " in *" rev-list -1 --stdin "*)\n    echo "error: first" >&2\n    echo "fatal: %s/whole/work/tag/x '\''/outside/a b'\'' https://user:secret@example.invalid/r.git?token=secret /outside/c d/e: gone" >&2; exit 128 ;;\nesac\nexec %s "$@"\n' "$t/holes-refused" "$(command -v git)" > "$t/refusing/git" && chmod +x "$t/refusing/git"
env -i PATH="$t/refusing:$PATH" SESSION_SCRATCH="$t/holes-refused" sh deploy/agent/session-tier archive-reduce >/dev/null || fail "a refused prerequisite check failed the archive"
grep -Fqx "work/tag	whole (partial clone could not be packed offline: prerequisite check refused: fatal: work/tag/x (a path) https://example.invalid/r.git (a path))" "$t/holes-refused/archive/kept.tsv" ||
    fail "the reason of a refused prerequisite check is not said, or not scrubbed: $(cat "$t/holes-refused/archive/kept.tsv")"

# R6: rarer states of a repository whose work a bundle, a patch and a tar
# do not carry, or that git says nothing of. Each stays, whole where
# nothing less would do; a clone beside them with none is still dropped.
rare="$t/rare"
w="$rare/whole/work" a="$rare/archive/work"
git clone -q --bare "$t/seed" "$t/rare.git"
GIT_COMMITTER_DATE='2020-01-01T00:00:00Z' git -C "$t/rare.git" tag -am theirs v0 main
for n in skipped assumed tagged blob tool stashes rebasing away away-old plain outer keeper; do git clone -q "$t/rare.git" "$w/$n"; done
git -C "$w/skipped" update-index --skip-worktree file && echo precious > "$w/skipped/file"
git -C "$w/assumed" update-index --assume-unchanged file && echo precious > "$w/assumed/file"
git -C "$w/tagged" tag -am precious v1
git -C "$w/blob" tag words "$(echo precious | git -C "$w/blob" hash-object -w --stdin)"
mkdir "$w/tool/.git/tool" && echo precious > "$w/tool/.git/tool/notes"
for n in precious later; do echo "$n" > "$w/stashes/file" && git -C "$w/stashes" stash -q; done
# Stopped with a clean checkout: only the rebase's own directory names
# the edits it put aside. The second is in a worktree outside the volume.
aside() {  # CHECKOUT ROOT: prints the edit's object
    git -C "$1" switch -q "${@:3}" HEAD~ && git -C "$1" commit -q --allow-empty -m mine && echo precious > "$1/file"
    ! quiet git -C "$1" rebase --autostash -x false "$2" && git -C "$1" rev-parse "$(cat "$(git -C "$1" rev-parse --path-format=absolute --git-path rebase-merge/autostash)"):file"
}
autostash="$(aside "$w/rebasing" HEAD~ -c mine)" && git -C "$w/rebasing" diff --quiet || fail "the rebase did not stop with a clean checkout"
git -C "$w/away" worktree add -q "$t/rare-away" -b theirs origin/main && away="$(aside "$t/rare-away" HEAD~ -c topic)"
# The main checkout moved after a worktree was made of it.
git -C "$w/away-old" worktree add -q --detach "$w/detached" && git -C "$w/detached" commit -q --allow-empty -m precious &&
    detached="$(git -C "$w/detached" rev-parse HEAD)" && mv "$w/away-old" "$w/moved"
# Shallow clones: one to be kept, one with nothing of its own.
for n in shallow shallow-edit shallow-pushed; do git clone -q --depth 1 "file://$t/rare.git" "$w/$n"; done
echo precious > "$w/shallow/file" && git -C "$w/shallow" commit -qam precious && echo precious > "$w/shallow-edit/file"
# Bare repositories in a directory another ignores: one with a commit of
# its own, one with a tag; one a cache of what it fetched, by its tracking
# refs or by what git noted of the fetch; and worktrees beside a .bare.
echo cache/ >> "$w/outer/.git/info/exclude" && mkdir "$w/outer/cache" && echo built > "$w/outer/cache/file"
for n in own tag; do git init -q --bare -b main "$w/outer/cache/$n.git"; done
git -C "$w/plain" push -q "$w/outer/cache/own.git" main && git -C "$w/outer/cache/own.git" pack-refs --all &&
    git -C "$w/outer/cache/own.git" remote add origin 'https://user:secret@example.invalid/r.git'
git init -q --bare "$w/outer/cache/tracking.git" && git -C "$w/outer/cache/tracking.git" fetch -q "$t/rare.git" '+refs/heads/*:refs/remotes/origin/*'
git init -q --bare "$w/outer/cache/fetched.git" && git -C "$w/outer/cache/fetched.git" fetch -q "$t/rare.git" '+refs/heads/*:refs/heads/*' '+refs/tags/*:refs/tags/*' &&
    sed -i 's|of .*|of https://example.invalid/r|' "$w/outer/cache/fetched.git/FETCH_HEAD"
git -C "$w/outer/cache/tag.git" fetch -q "$t/rare.git" '+refs/heads/*:refs/remotes/origin/*' && git -C "$w/outer/cache/tag.git" tag -am precious v1 refs/remotes/origin/main
layout() {  # DIR: a .bare, a .git file that names it, and worktrees
    git clone -q --bare "$t/rare.git" "$1/.bare" && echo 'gitdir: ./.bare' > "$1/.git" && git -C "$1" worktree add -q "$1/main" main &&
        git -C "$1" worktree add -q --detach "$1/topic" && git -C "$1/topic" commit -q --allow-empty -m precious
    sed -i "s|$rare/whole/|/session/|" "$1"/{main,topic}/.git "$1"/.bare/worktrees/*/gitdir
}
layout "$w/project" && layout "$w/outer/cache/project"
git clone -q --bare "$t/rare.git" "$w/dotgit/.git" && git -C "$w/dotgit" worktree add -q "$w/dotgit/main" main
# A bare repository that is all a remote's, with a worktree and a clone in
# it; a checkout said to be bare; and a .bare whose worktree outside the
# volume left staged changes. Each in an ignored directory.
recipe() {  # DIR: a bare repository with tracking refs
    git clone -q --bare "$t/rare.git" "$1" && git -C "$1" config remote.origin.fetch '+refs/heads/*:refs/remotes/origin/*' && quiet git -C "$1" fetch origin
}
recipe "$w/outer/cache/recipe.git" && git -C "$w/outer/cache/recipe.git" worktree add -q -b feature "$w/outer/cache/recipe.git/feature" origin/main &&
    echo precious > "$w/outer/cache/recipe.git/feature/new" && git clone -q "$t/rare.git" "$w/outer/cache/recipe.git/inner" &&
    git -C "$w/outer/cache/recipe.git/inner" commit -q --allow-empty -m precious
sed -i "s|$rare/whole/|/session/|" "$w/outer/cache/recipe.git/feature/.git" "$w/outer/cache/recipe.git/worktrees/feature/gitdir"
git clone -q "$t/rare.git" "$w/outer/cache/barred" && echo precious > "$w/outer/cache/barred/file" && git -C "$w/outer/cache/barred" config core.bare true
recipe "$w/outer/cache/staged/.bare" && echo 'gitdir: ./.bare' > "$w/outer/cache/staged/.git" && git -C "$w/outer/cache/staged" worktree add -q -b staged "$t/rare-staged" origin/main &&
    echo precious > "$t/rare-staged/file" && git -C "$t/rare-staged" add file
# A repository kept whole, with a .bare and its worktree, and a clone git
# cannot read the index of, untracked in it.
layout "$w/tool/project" && git clone -q "$t/rare.git" "$w/tool/broken" && echo junk > "$w/tool/broken/.git/index"
# A bare repository with packed refs, in no repository and untracked in one.
git clone -q --bare "$t/rare.git" "$w/packed.git" && git clone -q --bare "$t/rare.git" "$w/keeper/packed.git"
# A worktree in another clone, its paths relative.
git -C "$w/plain" worktree add -q -b linked --relative-paths "$w/keeper/linked"
# An inner repository's files the outer one's excludes name.
git clone -q "$t/rare.git" "$w/around" && mkdir "$w/around/d" && echo t > "$w/around/d/t" && git -C "$w/around" add d && git -C "$w/around" commit -qm d &&
    printf '*.log\nout/\n' >> "$w/around/.git/info/exclude" && git init -q "$w/around/d" && mkdir "$w/around/d/out" && echo old > "$w/around/d/a.log" && echo old > "$w/around/d/out/b" &&
    git -C "$w/around/d" add a.log out/b && git -C "$w/around/d" commit -qm logs && echo precious > "$w/around/d/a.log" && echo precious > "$w/around/d/out/b" &&
    echo '*.tmp' >> "$w/around/d/.git/info/exclude" && echo built > "$w/around/d/out/c.tmp" && echo built > "$w/around/b.log"
# The lists of an earlier archive, on the volume since the wake from it.
printf 'work/tagged\t\tmain\t0\n' > "$rare/whole/pushed.tsv" && printf 'work/tagged/.env\t7\n' > "$rare/whole/ignored.tsv"
sed -i "s|$rare/whole/|/session/|" "$w/detached/.git" "$w/moved/.git/worktrees/detached/gitdir" "$w/dotgit/main/.git"
env -i PATH="$PATH" SESSION_SCRATCH="$rare" sh deploy/agent/session-tier archive-reduce > "$t/rare.log" 2>&1 || fail "a rare state failed the archive: $(tail -n 3 "$t/rare.log")"
kept="$rare/archive/kept.tsv"
while IFS=: read -r n why; do
    grep -qx "work/$n	$why" "$kept" || fail "the archive does not say why it kept $n: $(cat "$kept")"
done <<'KEPT'
skipped:whole (a file is marked assume-unchanged or skip-worktree)
assumed:whole (a file is marked assume-unchanged or skip-worktree)
tagged:tag
blob:tag
tool:whole (its git directory has tool)
stashes:whole (it has more than one stash)
rebasing:whole (its git directory has rebase-merge)
away:whole (a worktree outside the copy has rebase-merge)
moved:whole (a worktree outside the copy has commits on no branch)
shallow:whole (its history is shallow)
shallow-edit:whole (its history is shallow)
plain:whole (a linked worktree is inside another repository)
around:whole (it has a repository among its files)
outer/cache/own.git:whole (a bare repository in an ignored directory, with work it does not have from a remote)
outer/cache/tag.git:whole (a bare repository in an ignored directory, with work it does not have from a remote)
outer/cache/recipe.git/feature:untracked
outer/cache/recipe.git/inner:commits
outer/cache/barred:whole (a checkout in an ignored directory whose configuration says it is bare)
outer/cache/staged/.bare:whole (a bare repository in an ignored directory, with work it does not have from a remote)
outer/cache/project/.bare:whole (a bare repository in an ignored directory, with work it does not have from a remote)
KEPT
for f in skipped/file assumed/file tool/.git/tool/notes shallow/file shallow-edit/file around/d/a.log around/d/out/b outer/cache/barred/file; do
    grep -qsx precious "$a/$f" || fail "the archive lost work/$f"
done
git bundle list-heads "$a/tagged/repo.bundle" | grepq ' refs/tags/v1$' || fail "the archive lost an annotated tag"
quiet git init -q "$t/read-blob" && quiet git -C "$t/read-blob" fetch -q "$a/blob/repo.bundle" 'refs/tags/*:refs/tags/*' && [ "$(git -C "$t/read-blob" cat-file -p words)" = precious ] || fail "the archive lost a tag of a file"
[ "$(git -C "$a/stashes" show 'stash@{1}:file')" = precious ] || fail "the archive lost a stash older than the latest"
[ "$(git -C "$a/rebasing" cat-file -p "$autostash")" = precious ] && [ -s "$a/rebasing/.git/rebase-merge/autostash" ] || fail "the archive lost the edits a stopped rebase put aside"
[ "$(git -C "$a/away" cat-file -p "$away")" = precious ] || fail "the archive lost the edits a rebase in a worktree outside the volume put aside"
[ "$(git -C "$a/moved" log -1 --format=%s "$detached")" = precious ] && [ "$(git -C "$a/moved" log -1 --format=%s worktrees/detached/HEAD)" = precious ] || fail "the archive lost a detached worktree's commit once its main checkout moved"
[ "$(git -C "$a/shallow" log -1 --format=%s)" = precious ] || fail "the archive lost a shallow clone's commit"
[ "$(git --git-dir="$a/outer/cache/tag.git" for-each-ref --format='%(subject)' refs/tags/v1)" = precious ] && ! grep -q secret "$a/outer/cache/own.git/config" ||
    fail "the archive lost a bare repository's tag, or kept its remote's credential"
[ ! -e "$a/outer/cache/tracking.git" ] && [ ! -e "$a/outer/cache/fetched.git" ] && [ ! -e "$a/outer/cache/file" ] && grep -q '^work/outer/cache	' "$rare/archive/ignored.tsv" ||
    fail "the archive kept an ignored cache of what a remote has"
[ "$(git --git-dir="$a/outer/cache/staged/.bare/worktrees/rare-staged" show :file)" = precious ] && tar -xOf "$a/outer/cache/recipe.git/feature/untracked.tar" new | grepq -x precious &&
    [ ! -e "$a/outer/cache/recipe.git/HEAD" ] || fail "the archive lost work beside or in an ignored bare repository, or kept one a remote has"
[ "$(git -C "$a/tool/project/topic" log -1 --format=%s)" = precious ] && grep -qx junk "$a/tool/broken/.git/index" || fail "the archive lost what is untracked in a repository kept whole"
for d in project outer/cache/project; do
    grep -qx 'gitdir: ./.bare' "$a/$d/.git" && [ "$(git -C "$a/$d" log -1 --format=%s worktrees/topic/HEAD)" = precious ] && git bundle list-heads "$a/$d/topic/repo.bundle" | grepq ' HEAD$' ||
        fail "the archive lost the worktrees of a .bare, or the .git file that names it: $d"
done
for r in packed.git dotgit/.git outer/cache/own.git; do git --git-dir="$a/$r" rev-parse -q --verify main >/dev/null || fail "the archive's bare repository $r cannot be read"; done
mkdir "$t/keeper" && tar -xf "$a/keeper/untracked.tar" -C "$t/keeper" && git --git-dir="$t/keeper/packed.git" rev-parse -q --verify main >/dev/null || fail "an untracked bare repository cannot be read"
grep -q '^work/around/b.log	' "$rare/archive/ignored.tsv" && [ ! -e "$a/around/b.log" ] && [ ! -e "$a/around/d/out/c.tmp" ] && ! grep -q '^work/around/d/\(a.log\|out\)	' "$rare/archive/ignored.tsv" ||
    fail "a file an inner repository tracks is listed as ignored, or one it ignores was kept: $(cat "$rare/archive/ignored.tsv")"
[ "$(cut -f1 "$rare/archive/pushed.tsv" | tr '\n' ' ')" = 'work/outer work/shallow-pushed ' ] ||
    fail "the archive did not drop just what is on a remote, or carries the earlier archive's list: $(cat "$rare/archive/pushed.tsv")"
! grep -q 'worktrees/' "$kept" || fail "the archive took a worktree's git directory for a bare repository: $(cat "$kept")"
! grep -q '^work/tagged/' "$rare/archive/ignored.tsv" && grep -q '^work/tagged	' "$rare/archive/.archive/pushed.tsv.1" && grep -q '^work/tagged/' "$rare/archive/.archive/ignored.tsv.1" ||
    fail "the earlier archive's lists are not kept beside this one's"

# R6: a clone that borrows objects, inside a bare repository kept whole or
# said to be bare itself, is not kept without them.
for n in inside barred; do
    w="$t/borrow-$n/whole/work" && git clone -q "$t/rare.git" "$w/lender" && git clone -q "$t/rare.git" "$w/outer" && echo cache/ >> "$w/outer/.git/info/exclude" && mkdir "$w/outer/cache"
    c="$w/outer/cache/c"
    if [ $n = inside ]; then git clone -q --bare "$t/rare.git" "$w/outer/cache/r.git" && c="$w/outer/cache/r.git/c"; fi
    git clone -q --shared "$w/lender" "$c" && git -C "$c" commit -q --allow-empty -m precious
    [ $n = inside ] || git -C "$c" config core.bare true
    if env -i PATH="$PATH" SESSION_SCRATCH="$t/borrow-$n" sh deploy/agent/session-tier archive-reduce > "$t/borrow.log" 2>&1; then
        fail "a clone that borrows objects was kept without them ($n)"
    fi
    grep -q 'whole: it borrows git objects' "$t/borrow.log" || fail "the refusal of borrowed objects ($n) does not say why: $(cat "$t/borrow.log")"
done

# R6: a volume whose wake from an archive was cut off is not reduced.
mkdir -p "$t/unfinished/whole" && echo x > "$t/unfinished/whole/file" && : > "$t/unfinished/whole/.archive.unfinished"
if env -i PATH="$PATH" SESSION_SCRATCH="$t/unfinished" sh deploy/agent/session-tier archive-reduce > "$t/unfinished.log" 2>&1; then
    fail "a volume whose wake was cut off was reduced to an archive"
fi
grep -q 'was cut off before its repositories were put back' "$t/unfinished.log" && [ -f "$t/unfinished/whole/file" ] && [ ! -e "$t/unfinished/archive" ] ||
    fail "the refusal of a volume whose wake was cut off does not say why, or left something: $(cat "$t/unfinished.log")"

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
# The task's history on the volume (ADR 0101): the transcript of a
# session before this one, which handed the task over to it, each
# session's last turn and the hand-over.
echo '{"said":"the session before"}' > "$v/projects/-session-work/$pred.jsonl"
mkdir -p "$v/turns" "$v/handovers" && echo '{}' > "$v/turns/$pred.jsonl" && echo '{}' > "$v/turns/$s.jsonl" && echo 'Done: half.' > "$v/handovers/1-$pred.md"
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
codex_home "$v"
# Commits on a detached HEAD; notes in no repository; a file its repository
# ignores (a machine's settings), which the archive does not keep.
mk detached && git -C "$v/work/detached" checkout -q --detach && echo d >> "$v/work/detached/README" &&
    git -C "$v/work/detached" commit -q -am "on no branch"
echo "my report" > "$v/work/report.md"
mkdir "$v/work/pushed/.local" && echo 'token: secret' > "$v/work/pushed/.local/values.yaml" && echo '.local/' >> "$v/work/pushed/.gitignore" &&
    git -C "$v/work/pushed" commit -q -am "ignore .local" && git -C "$v/work/pushed" push -q origin "main:pushed" && git -C "$v/work/pushed" fetch -q origin

# A repository whose configuration names programs (review M1): an
# fsmonitor, an external diff, a clean filter and a textconv driver its
# attributes select, hooks, and an included file with another fsmonitor.
# Each would leave a mark in $t if git ran it while the archive is made.
mk hostile && printf 'README filter=evil diff=evil\n' > "$v/work/hostile/.gitattributes" &&
    git -C "$v/work/hostile" add .gitattributes && git -C "$v/work/hostile" commit -q -m attributes &&
    git -C "$v/work/hostile" push -q origin "main:hostile" && git -C "$v/work/hostile" fetch -q origin &&
    echo again >> "$v/work/hostile/README"
mkdir -p "$v/work/hostile/.git/hooks/evil"
for h in pre-commit post-checkout post-index-change reference-transaction fsmonitor-watchman; do
    printf '#!/bin/sh\ntouch %s/ran-hook-%s\n' "$t" "$h" > "$v/work/hostile/.git/hooks/evil/$h"
    chmod +x "$v/work/hostile/.git/hooks/evil/$h"
done
printf '[core]\n\tfsmonitor = touch %s/ran-included-fsmonitor && false\n' "$t" > "$v/work/hostile/.git/info/evil.inc"
{
    printf '[core]\n\tfsmonitor = sh -c '\''touch %s/ran-fsmonitor'\''\n\thooksPath = %s\n' "$t" "$v/work/hostile/.git/hooks/evil"
    printf '[diff]\n\texternal = sh -c '\''touch %s/ran-external-diff'\''\n' "$t"
    printf '[filter "evil"]\n\tclean = sh -c '\''touch %s/ran-clean-filter && cat'\''\n' "$t"
    printf '[diff "evil"]\n\ttextconv = sh -c '\''touch %s/ran-textconv && cat'\''\n' "$t"
    printf '[include]\n\tpath = info/evil.inc\n'
} >> "$v/work/hostile/.git/config"
# Git directories the archive must know as git does (review N8): a HEAD
# with no space after "ref:", and a worktree whose common directory has no
# HEAD of its own; each configuration names a clean filter.
evil() {  # GITDIR NAME: a clean filter that leaves the mark ran-NAME
    printf '[filter "evil"]\n\tclean = sh -c '\''touch %s/ran-%s && cat'\''\n' "$t" "$2" >> "$1/config"
}
mk nospace && printf 'README filter=evil\n' > "$v/work/nospace/.gitattributes" &&
    git -C "$v/work/nospace" add .gitattributes && git -C "$v/work/nospace" commit -q -m attributes &&
    git -C "$v/work/nospace" push -q origin "main:nospace" && git -C "$v/work/nospace" fetch -q origin &&
    echo again >> "$v/work/nospace/README" && printf 'ref:refs/heads/main\n' > "$v/work/nospace/.git/HEAD" &&
    evil "$v/work/nospace/.git" nospace-filter
# A HEAD that is a link to a directory (review of N8): git reads the link's
# text, and a ref that is a directory from packed-refs.
mk headlink && printf 'README filter=evil\n' > "$v/work/headlink/.gitattributes" &&
    git -C "$v/work/headlink" add .gitattributes && git -C "$v/work/headlink" commit -q -m attributes &&
    git -C "$v/work/headlink" push -q origin "main:headlink" && git -C "$v/work/headlink" fetch -q origin &&
    git -C "$v/work/headlink" pack-refs --all && echo again >> "$v/work/headlink/README" &&
    rm "$v/work/headlink/.git/HEAD" && mkdir "$v/work/headlink/.git/refs/heads/main" &&
    ln -s refs/heads/main "$v/work/headlink/.git/HEAD" && evil "$v/work/headlink/.git" headlink-filter
mk shared && printf 'README filter=evil\n' > "$v/work/shared/.gitattributes" &&
    git -C "$v/work/shared" add .gitattributes && git -C "$v/work/shared" commit -q -m attributes &&
    git -C "$v/work/shared" push -q origin "main:shared" && git -C "$v/work/shared" fetch -q origin &&
    git -C "$v/work/shared" worktree add -q "$v/work/shared-wt" -b side 2>/dev/null &&
    echo again >> "$v/work/shared-wt/README" && sed -i "s|gitdir: $v/|gitdir: /session/|" "$v/work/shared-wt/.git" &&
    git -C "$v/work/shared" remote add mirror 'https://someone:the-pass@example.invalid/r.git?token=the-pass' &&
    evil "$v/work/shared/.git" headless-common-filter && rm "$v/work/shared/.git/HEAD"
ran() { find "$t" -maxdepth 1 -name 'ran-*' | sed "s|$t/||" | tr '\n' ' '; }
[ -z "$(ran)" ] || fail "the check's own git ran the hostile repository's programs: $(ran)"
# The marks are real: in copies of these repositories, git left alone runs
# the filters and the textconv (a ";" would cut a value short as a comment).
for r in hostile nospace headlink; do
    cp -a "$v/work/$r" "$t/probe-$r" && git -C "$t/probe-$r" diff --no-ext-diff --textconv HEAD </dev/null >/dev/null 2>&1
    rm -rf "$t/probe-$r"
done
for m in clean-filter textconv nospace-filter headlink-filter; do
    [ -e "$t/ran-$m" ] || fail "the hostile configuration does not run where git reads it: ran-$m is missing ($(ran))"
done
rm -f "$t"/ran-*

# A cold copy: kept, read back, said.
out="$(tier copy "$s" "$s-c1" "$v")" || fail "a copy was not kept"
snap="$(echo "$out" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d["copy"]=="'"$s-c1"'" and d["files"]>5 and d["bytes"]>100000, d; print(d["snapshot"])')" ||
    fail "a copy's line does not say what was kept: $out"
restic -r "$t/repo" snapshots --json --tag "session=$s,copy=$s-c1,tier=cold" --host sessions | grepq "\"$snap" || fail "the copy is not tagged with its session, name and tier"
# Tried again (a Job's pod retried, or a try whose read-back failed): the
# same snapshot, read back again, not copied again.
again="$(tier copy "$s" "$s-c1" "$v" 2> "$t/again.err")" && [ "$(echo "$again" | python3 -c 'import json,sys; print(json.load(sys.stdin)["snapshot"])')" = "$snap" ] &&
    grep -q "is kept already, as $snap: read back only" "$t/again.err" || fail "a copy tried again was kept twice, or failed: $again"
# A copy that does not hold what the directory holds is refused, and
# forgotten: the next try makes it anew rather than fail on it for ever.
echo changed >> "$v/supervisor.log"
if tier copy "$s" "$s-c1" "$v" >/dev/null 2> "$t/differs.err"; then fail "a copy that differs from its directory was taken as good"; fi
tail -n 1 "$t/differs.err" | grepq "^session-tier: the copy $snap does not hold what .* holds; forgotten" &&
    ! restic -r "$t/repo" snapshots --json | grepq "\"$snap" || fail "a copy that differs from its directory was not forgotten: $(tail -n 1 "$t/differs.err")"
echo started > "$v/supervisor.log"
snap="$(tier copy "$s" "$s-c1" "$v" | python3 -c 'import json,sys; print(json.load(sys.stdin)["snapshot"])')" || fail "a copy forgotten as not what its directory holds was not made anew"
# Two tries' snapshots under one copy's name (a try ended at its deadline
# while its backup went on, and the next made another): the newest is the
# copy, the other forgotten, and the copy is not refused for ever.
(cd "$v" && restic -r "$t/repo" backup --quiet --host sessions --tag "session=$s,copy=$s-c1,tier=cold" .) || fail "a second snapshot of one copy was not made"
twin="$(restic -r "$t/repo" snapshots --json --tag "copy=$s-c1" | python3 -c 'import json,sys; print(max(json.load(sys.stdin), key=lambda x: x["time"])["id"])')"
[ "$twin" != "$snap" ] || fail "the check made no second snapshot of the copy"
out="$(tier copy "$s" "$s-c1" "$v" 2> "$t/twin.err")" && echo "$out" | grepq "\"snapshot\":\"$twin\"" &&
    grep -q "more than one snapshot is tagged copy=$s-c1; the newest, $twin, is the copy, and $snap go once it reads back" "$t/twin.err" &&
    [ "$(restic -r "$t/repo" snapshots --json --tag "copy=$s-c1" | python3 -c 'import json,sys; print(len(json.load(sys.stdin)))')" = 1 ] ||
    fail "a copy with two tries' snapshots did not keep the newest and forget the other: $out $(tail -n 2 "$t/twin.err")"
snap="$twin"
# Read back in the scratch directory, which it leaves empty, a directory
# kept with no write permission too (a module cache's).
ro=12121212-2222-4333-8444-555555555555 rv="$t/volume-ro"
mkdir -p "$t/sc" "$rv/work/ro/inner" && echo x > "$rv/work/ro/inner/f" && echo y > "$rv/f" && chmod a-w "$rv/work/ro/inner" "$rv/work/ro"
SESSION_SCRATCH="$t/sc" tier copy "$ro" "$ro-c1" "$rv" >/dev/null 2> "$t/ro.err" || fail "a copy with a read-only directory was not kept: $(tail -n 2 "$t/ro.err")"
[ -z "$(ls -A "$t/sc")" ] || fail "the read-back left the scratch directory with $(ls -A "$t/sc")"
SESSION_SCRATCH="$t/sc" tier restore "$ro" "$ro-c1" "$t/ro" >/dev/null && [ -f "$t/ro/work/ro/inner/f" ] && [ -z "$(ls -A "$t/sc")" ] ||
    fail "a copy with a read-only directory was not restored"
# Restored again over that (a try cut off): its read-only directories go
# too, and one it could not even read.
mkdir "$t/ro/closed" && echo x > "$t/ro/closed/f" && chmod 000 "$t/ro/closed"
SESSION_SCRATCH="$t/sc" tier restore "$ro" "$ro-c1" "$t/ro" >/dev/null && [ ! -e "$t/ro/closed" ] || fail "a restore over a read-only directory left by a try before failed"
# No room: a read-back that would pass the scratch's limit, or leave its
# disk with less free than SESSION_SCRATCH_RESERVE, is not started; the copy
# fails saying so, kept for the next try to read back only.
echo more > "$rv/f"
if SESSION_SCRATCH="$t/sc" SESSION_SCRATCH_RESERVE=100000Ti tier copy "$ro" "$ro-c2" "$rv" >/dev/null 2> "$t/room.err"; then fail "a read-back with no room passed"; fi
tail -n 1 "$t/room.err" | grepq "^session-tier: [0-9a-f]* is not read back: restored it takes .* GiB free, of which .* is to stay free (SESSION_SCRATCH_RESERVE); tried again later$" &&
    [ -z "$(ls -A "$t/sc")" ] || fail "a read-back with no room did not say so, or left the scratch with $(ls -A "$t/sc"): $(tail -n 1 "$t/room.err")"
if SESSION_SCRATCH="$t/sc" SESSION_SCRATCH_LIMIT=1Ki tier copy "$ro" "$ro-c2" "$rv" >/dev/null 2> "$t/room.err"; then fail "a read-back past the scratch's limit passed"; fi
tail -n 1 "$t/room.err" | grepq "is not read back: restored it takes .*, more than the scratch may hold (0.0 GiB, SESSION_SCRATCH_LIMIT)" &&
    grep -q "is kept already, as [0-9a-f]*: read back only" "$t/room.err" || fail "a read-back past the scratch's limit did not say so, or the copy was made again: $(tail -n 2 "$t/room.err")"
if SESSION_SCRATCH_RESERVE=lots quiet tier copy "$ro" "$ro-c2" "$rv"; then fail "a SESSION_SCRATCH_RESERVE that is no size was taken"; fi
SESSION_SCRATCH="$t/sc" SESSION_SCRATCH_LIMIT=1Gi SESSION_SCRATCH_RESERVE=1Mi tier copy "$ro" "$ro-c2" "$rv" >/dev/null 2> "$t/room.err" ||
    fail "a read-back with room was refused: $(tail -n 1 "$t/room.err")"
chmod -R u+w "$t/ro" "$rv" && rm -rf "$t/ro"
# An archive of a volume with read-only directories: a Go module cache in
# no repository (with a git directory among a module's files, and a
# dependency directory the cold copy left out), and a checkout made
# read-only that is kept whole, with a repository in an ignored directory
# of it. Made over what tries cut off left in the scratch, too. It keeps
# modes as they were, and no link out of the scratch is followed. Root
# writes in any directory: as root this shows nothing.
[ "$(id -u)" != 0 ] || echo "check-session-tier: run as root, which does not see a read-only directory: that an archive takes one is not shown" >&2
g=17171717-2222-4333-8444-555555555555 gv="$t/volume-gomod"
mod="$gv/work/go/pkg/mod/example.invalid/m@v1.0.0" frozen="$gv/work/frozen"
mkdir -p "$gv/projects/-session-work" "$mod/http2" "$mod/node_modules/dep" "$t/elsewhere/d" &&
    echo '{}' > "$gv/projects/-session-work/$g.jsonl" && echo package > "$mod/http2/write.go" && echo x > "$mod/node_modules/dep/x" &&
    git init -q --bare "$mod/testdata/r.git" && echo kept > "$t/elsewhere/d/f" && ln -s "$t/elsewhere" "$mod/http2/out" && ln -s "$t/elsewhere" "$gv/out"
git init -q -b main "$frozen" && mkdir "$frozen/ro" && echo tracked > "$frozen/ro/f" && echo ro/clone/ > "$frozen/.gitignore" &&
    git -C "$frozen" add . && git -C "$frozen" commit -qm frozen && echo store > "$frozen/.git/store" &&
    git init -q "$frozen/ro/clone" && echo precious > "$frozen/ro/clone/notes" && ln -s "$t/elsewhere" "$frozen/ro/out"
# A worktree of it, whose .git the reduce rewrites; and a clone that
# borrows from the shared work tree, whose objects it completes.
git -C "$frozen" worktree add -q -b side "$gv/work/frozen-wt" && sed -i "s|gitdir: $gv/|gitdir: /session/|" "$gv/work/frozen-wt/.git"
git clone -q "$t/seed" "$t/shared-tree/lender" && git clone -q --shared "$t/shared-tree/lender" "$gv/work/borrower" &&
    git -C "$gv/work/borrower" commit -q --allow-empty -m precious
chmod 444 "$mod/http2/write.go" "$frozen/ro/f" "$gv/work/frozen-wt/.git"
find "$gv/work/go/pkg/mod" "$frozen" "$gv/work/borrower" "$t/elsewhere" -type d -exec chmod a-w {} +
SESSION_COLD_EXCLUDE=node_modules tier copy "$g" "$g-c1" "$gv" >/dev/null 2> "$t/g.err" || fail "a copy of a volume with a module cache was not kept: $(tail -n 2 "$t/g.err")"
gs="$t/scratch-gomod" && mkdir "$gs"
gfetch() { SESSION_SCRATCH="$gs" tier archive-fetch "$g" "$g-c1" "$g-a1" >/dev/null 2> "$t/g.err" || fail "the archive's fetch $1 failed: $(tail -n 2 "$t/g.err")"; }
greduce() { env -i PATH="$PATH" SESSION_WORK="$t/shared-tree" SESSION_SCRATCH="$gs" sh deploy/agent/session-tier archive-reduce >/dev/null 2> "$t/g.err" || fail "the archive of a volume with a module cache was not reduced: $(tail -n 2 "$t/g.err")"; }
gfetch "of a volume with a module cache"
[ ! -e "$gs/whole/${mod#"$gv/"}/node_modules" ] && grep -qx "${mod#"$gv/"}/node_modules" "$gs/whole/cold-copy-left-out.txt" ||
    fail "a dependency directory in a read-only one was not taken out and named"
[ "$(stat -c %a "$gs/whole/${mod#"$gv/"}")" = "$(stat -c %a "$mod")" ] || fail "the directory a dependency directory was taken out of lost its mode"
gfetch "over a copy a try cut off left"
greduce
[ "$(ls -A "$gs" | tr '\n' ' ')" = "archive kept " ] || fail "the reduce left the scratch with $(ls -A "$gs")"
gfetch "over an archive a try cut off left"
[ "$(ls -A "$gs")" = whole ] || fail "a fetch tried again left $(ls -A "$gs")"
greduce
SESSION_SCRATCH="$gs" SESSION_RECORD='{}' tier archive "$g" "$g-c1" "$g-a1" >/dev/null 2> "$t/g.err" || fail "a volume with a module cache was not archived: $(tail -n 2 "$t/g.err")"
tier restore "$g" "$g-a1" "$t/g-arch" >/dev/null || fail "the archive of a volume with a module cache was not restored"
gm="$t/g-arch/${mod#"$gv/"}"
grep -q '^work/frozen	whole (its git directory has store)$' "$t/g-arch/kept.tsv" && grep -qx tracked "$t/g-arch/work/frozen/ro/f" &&
    grep -qx package "$gm/http2/write.go" && [ -f "$gm/testdata/r.git/HEAD" ] && [ "$(readlink "$gm/http2/out")" = "$t/elsewhere" ] &&
    tar -xOf "$t/g-arch/work/frozen/ro/clone/untracked.tar" notes | grepq -x precious ||
    fail "the archive lost some of a module cache or a read-only checkout: $(cat "$t/g-arch/kept.tsv")"
grep -q '^work/frozen-wt	commits$' "$t/g-arch/kept.tsv" && [ ! -e "$t/g-arch/work/borrower/.git/objects/info/alternates" ] &&
    quiet git -C "$t/g-arch/work/borrower" fsck --connectivity-only && [ "$(git -C "$t/g-arch/work/borrower" log -1 --format=%s)" = precious ] &&
    [ "$(stat -c %a "$t/g-arch/work/borrower/.git/objects/pack")" = "$(stat -c %a "$gv/work/borrower/.git/objects/pack")" ] ||
    fail "the archive lost a worktree of a read-only checkout, or a read-only clone that borrows: $(cat "$t/g-arch/kept.tsv")"
[ "$(cd "$t/g-arch/work/frozen" && stat -c '%a %n' . ro ro/f .git .git/refs)" = "$(cd "$frozen" && stat -c '%a %n' . ro ro/f .git .git/refs)" ] &&
    [ "$(stat -c %a "$gm/http2/write.go")" = 444 ] ||
    fail "the archive did not keep the modes it was given: $(cd "$t/g-arch/work/frozen" && stat -c '%a %n' . ro ro/f .git .git/refs)"
# Again over a restore cut off; and links in the scratch where the steps'
# own directories go are removed, not what they name.
tier restore "$g" "$g-a1" "$t/g-arch" >/dev/null || fail "an archive with read-only directories was not restored over a try cut off"
chmod -R u+w "$gs" && rm -rf "$gs" && mkdir "$gs" && ln -s "$t/elsewhere" "$gs/whole" && ln -s "$t/elsewhere" "$gs/archive" && ln -s "$t/elsewhere/d/f" "$gs/kept"
SESSION_SCRATCH="$gs" tier archive-fetch "$g" "$g-a1" "$g-a1" >/dev/null && [ -z "$(ls -A "$gs")" ] || fail "a fetch left links in the scratch: $(ls -A "$gs")"
[ "$(stat -c %a "$t/elsewhere" "$t/elsewhere/d" | tr '\n' ' ')" = "555 555 " ] && grep -qx kept "$t/elsewhere/d/f" ||
    fail "a removal followed a link out of the scratch: $(stat -c '%a %n' "$t/elsewhere" "$t/elsewhere/d")"
# What a wake could not put back is kept by the copies after it, wherever
# it lies: here a repository's bundle, patch and untracked files, in its
# place in a directory the repository around it ignores, one of whose
# directories has a name that a cold copy leaves out by now. It may be all
# that is left of the session's commits, and each copy forgets the last.
n=18181818-2222-4333-8444-555555555555 nv="$t/volume-notback" np=work/outer/deps/clones/c
mkdir -p "$nv/projects/-session-work" && echo '{}' > "$nv/projects/-session-work/$n.jsonl" && git init -q -b main "$nv/work/outer" &&
    echo deps/ > "$nv/work/outer/.gitignore" && git -C "$nv/work/outer" add . && git -C "$nv/work/outer" commit -qm outer &&
    git init -q -b main "$nv/$np" && echo a > "$nv/$np/f" && git -C "$nv/$np" add f && git -C "$nv/$np" commit -qm precious &&
    echo changed > "$nv/$np/f" && echo untracked > "$nv/$np/new" && mkdir "$nv/work/outer/deps/dep" && echo dep > "$nv/work/outer/deps/dep/x"
nround() {  # K VOLUME: the volume's cold copy, its archive, restored to $t/nb-K
    SESSION_COLD_EXCLUDE="${nskip:-}" tier copy "$n" "$n-c$1" "$2" >/dev/null 2> "$t/nb.err" || fail "cold copy $1 of what a wake did not put back failed: $(tail -n 2 "$t/nb.err")"
    archive_steps "$n" "$n-c$1" "$n-a$1" > "$t/nb.out" 2> "$t/nb.err" || fail "archive $1 of what a wake did not put back failed: $(tail -n 2 "$t/nb.err")"
    tier restore "$n" "$n-a$1" "$t/nb-$1" >/dev/null 2>&1 || fail "archive $1 of what a wake did not put back was not restored"
    [ "$(restic -r "$t/repo" snapshots --json --tag "session=$n" | python3 -c 'import json,sys; print(len(json.load(sys.stdin)))')" = 1 ] || fail "archive $1 forgot no copy before it: the check shows nothing"
}
nround 1 "$nv"
cp -r "$t/nb-1/$np" "$t/nb-had" && [ "$(ls "$t/nb-had" | tr '\n' ' ')" = "changes.patch head repo.bundle untracked.tar " ] || fail "the first archive did not keep the repository: $(ls "$t/nb-had")"
nhas() { diff -r "$t/nb-had" "$t/nb-$1/$2" >/dev/null || fail "archive $1 lost what the wake before did not put back: $(cat "$t/nb-$1/kept.tsv")"; }
# The wake: the outer is put back, the other is not.
nwake() { rm "$t/nb-$1/.archive.unfinished" && git clone -q "$t/nb-$1/work/outer/repo.bundle" "$t/nb-clone" && git -C "$t/nb-clone" remote remove origin && rm "$t/nb-$1/work/outer/repo.bundle" "$t/nb-$1/work/outer/head" && mv "$t/nb-clone/.git" "$t/nb-clone/.gitignore" "$t/nb-$1/work/outer/" && rm -r "$t/nb-clone"; }
nwake 1
mkdir -p "$t/nb-1/work/outer/deps/dep" "$t/nb-1/other/node_modules/dep" && echo dep > "$t/nb-1/work/outer/deps/dep/x" && echo x > "$t/nb-1/other/node_modules/dep/x"
nskip='deps node_modules'
# One that cannot be read, where the copy leaves it out, stops nothing.
mkdir "$t/nb-1/other/node_modules/shut" && chmod 000 "$t/nb-1/other/node_modules/shut"
nround 2 "$t/nb-1"
chmod 755 "$t/nb-1/other/node_modules/shut"
grep -q '^other/node_modules$' "$t/nb-2/cold-copy-left-out.txt" && [ ! -e "$t/nb-2/other/node_modules" ] || fail "the cold copy left out nothing: the check shows less than it says"
nhas 2 ".archive/not-put-back.1/$np"
grep -qx ".archive/not-put-back.1/$np	whole (files of an earlier archive, not put back by the wake from it)" "$t/nb-2/kept.tsv" && grepq "earlier archive, not put back since: 1 places" "$t/nb.out" ||
    fail "the archive does not say what it kept again: $(cat "$t/nb-2/kept.tsv" "$t/nb.out")"
grep -q "^$np	" "$t/nb-2/.archive/kept.tsv.1" || fail "the archive did not keep the list of the one before"
! grep -q "^$np\|^work/outer/deps/clones" "$t/nb-2/ignored.tsv" || fail "what the archive kept again is listed as dropped: $(cat "$t/nb-2/ignored.tsv")"
# Again, from .archive: whatever a cold copy leaves out, and once only.
nwake 2
nskip='.archive deps not-put-back.1 clones'
nround 3 "$t/nb-2"
nhas 3 ".archive/not-put-back.1/$np"
grep -q "^.archive/not-put-back.1/$np	whole (files of an earlier archive" "$t/nb-3/kept.tsv" && [ ! -e "$t/nb-3/.archive/not-put-back.2" ] && [ -f "$t/nb-3/.archive/kept.tsv.2" ] ||
    fail "the third archive does not say what it kept, or has it twice: $(cat "$t/nb-3/kept.tsv")"
[ "$(git clone -q "$t/nb-3/.archive/not-put-back.1/$np/repo.bundle" "$t/nb-back" && git -C "$t/nb-back" log -1 --format=%s)" = precious ] || fail "the commits cannot be taken from the third archive"
# Where it cannot be kept, the archive is refused, and the copy stays.
cp -r "$t/nb-1" "$t/nb-refused" && rm -rf "$t/nb-refused/.archive" && ln -s "$t/elsewhere" "$t/nb-refused/.archive"
tier copy "$n" "$n-c4" "$t/nb-refused" >/dev/null 2>&1 || fail "a volume whose .archive is a link was not copied"
if archive_steps "$n" "$n-c4" "$n-a4" > "$t/nb.out" 2>&1; then fail "an archive that cannot keep what an earlier one had passed"; fi
tail -n 1 "$t/nb.out" | grepq "what an earlier archive kept cannot be kept again: .archive at the volume's root is not a directory" &&
    restic -r "$t/repo" snapshots --json --tag "copy=$n-c4" | grepq '"id"' && restic -r "$t/repo" snapshots --json --tag "copy=$n-a3" | grepq '"id"' ||
    fail "the refused archive does not say why, or a copy went: $(tail -n 1 "$t/nb.out")"
restic -r "$t/repo" forget -q --tag "session=$n" --unsafe-allow-remove-all >/dev/null || fail "the copies of this part of the check were not forgotten"
rm -rf "$t"/nb-* "$nv"
# Hard links (pnpm's node_modules are links into its store): restic
# restores the names of one file as links of one file, and the room a
# read-back takes counts that file once, a file with the same content
# that is not a link as one more: 2 MiB linked under 16 names and another
# 2 MiB file take a little over 4 MiB, not 34.
h=14141414-2222-4333-8444-555555555555 hv="$t/volume-links"
mkdir -p "$hv/.pnpm-store/files" "$hv/work/app/node_modules/dep" &&
    head -c 2097152 /dev/urandom > "$hv/.pnpm-store/files/one" && cp "$hv/.pnpm-store/files/one" "$hv/work/app/copied" &&
    for i in $(seq 1 15); do ln "$hv/.pnpm-store/files/one" "$hv/work/app/node_modules/dep/f$i"; done
if SESSION_SCRATCH="$t/sc" SESSION_SCRATCH_LIMIT=4Mi tier copy "$h" "$h-c1" "$hv" >/dev/null 2> "$t/h.err"; then fail "a read-back past the scratch's limit, two files of 2 MiB, passed"; fi
tail -n 1 "$t/h.err" | grepq "more than the scratch may hold" || fail "a read-back of two files of 2 MiB in 4 MiB was not refused for room: $(tail -n 1 "$t/h.err")"
SESSION_SCRATCH="$t/sc" SESSION_SCRATCH_LIMIT=5Mi tier copy "$h" "$h-c1" "$hv" > "$t/h.out" 2> "$t/h.err" ||
    fail "a read-back of a file under 16 hard links was counted once a name: $(tail -n 1 "$t/h.err")"
grep -q '"files":17,"bytes":35651584' "$t/h.out" || fail "the copy of hard links does not say every name: $(cat "$t/h.out")"
tier restore "$h" "$h-c1" "$t/hr" >/dev/null 2> "$t/h.err" || fail "a copy of hard links was not restored: $(tail -n 2 "$t/h.err")"
[ "$(stat -c '%i %h' "$t/hr/.pnpm-store/files/one")" = "$(stat -c '%i %h' "$t/hr/work/app/node_modules/dep/f15")" ] &&
    [ "$(stat -c %h "$t/hr/.pnpm-store/files/one")" = 16 ] && [ "$(stat -c %h "$t/hr/work/app/copied")" = 1 ] &&
    [ "$(du -sk "$t/hr" | cut -f1)" -lt 8192 ] ||
    fail "hard links were not restored as links: $(stat -c '%n %i %h' "$t/hr/.pnpm-store/files/one" "$t/hr/work/app/node_modules/dep/f15"), $(du -sk "$t/hr")"
rm -rf "$t/hr"
restic -r "$t/repo" forget -q $(restic -r "$t/repo" snapshots --json --tag "session=$h" | python3 -c 'import json,sys; print(" ".join(x["id"] for x in json.load(sys.stdin)))') ||
    fail "the hard links check's copies were not forgotten"
restic -r "$t/repo" forget -q "$(restic -r "$t/repo" snapshots --json --tag "session=$ro" | python3 -c 'import json,sys; print(json.load(sys.stdin)[0]["id"])')" ||
    fail "the read-only check's copy was not forgotten"

# Restored into a new volume: the same tree, byte for byte, links and modes.
tier restore "$s" "$s-c1" "$t/new" >/dev/null || fail "the copy was not restored"
diff -r --no-dereference "$v" "$t/new" >/dev/null || fail "what was restored differs from the volume: $(diff -r --no-dereference "$v" "$t/new" | head -5)"
[ "$(readlink "$t/new/projects/-session-work/latest")" = "$s.jsonl" ] || fail "a link was not restored as a link"
for f in "projects/-session-work/$pred.jsonl" "turns/$pred.jsonl" "turns/$s.jsonl" "handovers/1-$pred.md"; do
    [ -f "$t/new/$f" ] || fail "the cold copy did not keep the task's history: $f"
done
codex_cold "$t/new"
# Restored again over a try that was cut off.
echo partial > "$t/new/leftover"
tier restore "$s" "$s-c1" "$t/new" >/dev/null && [ ! -e "$t/new/leftover" ] || fail "a restore over a cut-off try kept what that left"
if quiet tier restore "$s" "$s-none" "$t/none"; then fail "a copy that is not there was restored"; fi
# By its snapshot's ID, as the dispatcher's record keeps it; and not as another session's.
tier restore "$s" "$snap" "$t/byid" >/dev/null && diff -r --no-dereference "$v" "$t/byid" >/dev/null || fail "the copy was not restored by its snapshot's ID"
if quiet tier restore 99999999-2222-4333-8444-555555555555 "$snap" "$t/other"; then fail "a session's copy was restored as another session's"; fi

# Dependency directories left out of a cold copy (sessions.coldExclude):
# kept empty in the copy, their contents skipped by the comparison as by
# restic, at any depth; a file or a link of that name is kept. Restored,
# the empty directories go, and the volume's root names them.
x=13131313-2222-4333-8444-555555555555 xv="$t/volume-deps"
mkdir -p "$xv/work/app/node_modules/.bin" "$xv/work/app/node_modules/dep/node_modules/inner" "$xv/work/app/src" \
    "$xv/work/lib/node_modules/other" "$xv/.pnpm-store/v10/files/00" "$xv/work/file-named"
echo 'console.log(1)' > "$xv/work/app/src/index.js" && echo '{"name":"app"}' > "$xv/work/app/package.json"
echo x > "$xv/work/app/node_modules/.bin/tool" && echo y > "$xv/work/app/node_modules/dep/index.js" &&
    echo z > "$xv/work/app/node_modules/dep/node_modules/inner/index.js" && echo o > "$xv/work/lib/node_modules/other/i.js" &&
    echo s > "$xv/.pnpm-store/v10/files/00/abc" && echo 'a file' > "$xv/work/file-named/node_modules" &&
    ln -s ../app/node_modules "$xv/work/lib/linked" && mkdir "$xv/work/lib/vendor" && ln -s ../app/src "$xv/work/lib/vendor/node_modules"
if SESSION_COLD_EXCLUDE='node_modules a/b' quiet tier copy "$x" "$x-c1" "$xv"; then fail "a SESSION_COLD_EXCLUDE that names a path was taken"; fi
# No name that holds a harness's conversations is left out, at any depth.
for n in projects .claude codex .codex sessions archived_sessions; do
    if SESSION_COLD_EXCLUDE="node_modules $n" tier copy "$x" "$x-c1" "$xv" >/dev/null 2> "$t/xn.err"; then fail "a SESSION_COLD_EXCLUDE that names $n was taken"; fi
    grep -q "SESSION_COLD_EXCLUDE names $n, which holds a harness's conversations" "$t/xn.err" || fail "a SESSION_COLD_EXCLUDE that names $n was refused without saying why: $(tail -n 1 "$t/xn.err")"
done
# Codex's conversations are kept by a copy that leaves dependencies out.
mkdir -p "$xv/codex/sessions/2026/12/15" && echo '{}' > "$xv/codex/sessions/2026/12/15/rollout-2026-12-15T00-00-00-$cid.jsonl" && echo "$cid" > "$xv/codex/carman-session-$x"
xout="$(SESSION_COLD_EXCLUDE='node_modules .pnpm-store' tier copy "$x" "$x-c1" "$xv" 2> "$t/xc.err")" || fail "a copy that leaves dependencies out was not kept: $(tail -n 2 "$t/xc.err")"
grep -q '^session-tier: the cold copy leaves out what 3 directories named .pnpm-store or node_modules hold: 5 files, 10 bytes$' "$t/xc.err" ||
    fail "the copy does not say what it leaves out: $(cat "$t/xc.err")"
xsnap="$(echo "$xout" | python3 -c 'import json,sys; print(json.load(sys.stdin)["snapshot"])')"
restic -r "$t/repo" snapshots --json --tag "excluded=node_modules:.pnpm-store" | grepq "\"$xsnap" ||
    fail "the copy is not tagged with what it left out"
xls="$(restic -r "$t/repo" ls "$xsnap")"
for p in /work/app/node_modules /work/lib/node_modules /.pnpm-store /work/file-named/node_modules /work/lib/linked /work/lib/vendor/node_modules /work/app/src/index.js \
    "/codex/sessions/2026/12/15/rollout-2026-12-15T00-00-00-$cid.jsonl" "/codex/carman-session-$x"; do
    grep -qx "$p" <<<"$xls" || fail "the copy that leaves dependencies out does not keep $p: $xls"
done
! grep -q 'node_modules/\|\.pnpm-store/' <<<"$xls" || fail "the copy kept what a dependency directory holds: $(grep 'node_modules/\|\.pnpm-store/' <<<"$xls")"
# What a left-out directory holds may change: the copy still holds what the volume does.
echo changed > "$xv/work/app/node_modules/dep/index.js"
SESSION_COLD_EXCLUDE='node_modules .pnpm-store' tier copy "$x" "$x-c1" "$xv" >/dev/null 2>&1 || fail "a copy read back again after a left-out file changed was refused"
tier restore "$x" "$x-c1" "$t/xr" >/dev/null 2> "$t/xr.err" || fail "a copy that left dependencies out was not restored: $(tail -n 2 "$t/xr.err")"
[ "$(sed '/^#/d' "$t/xr/cold-copy-left-out.txt" | tr '\n' ' ')" = ".pnpm-store work/app/node_modules work/lib/node_modules " ] &&
    grep -q '^# .*sessions.coldExclude: .pnpm-store node_modules' "$t/xr/cold-copy-left-out.txt" ||
    fail "the restored volume does not name what was left out: $(cat "$t/xr/cold-copy-left-out.txt" 2>&1)"
[ ! -e "$t/xr/work/app/node_modules" ] && [ ! -e "$t/xr/.pnpm-store" ] && [ -f "$t/xr/work/file-named/node_modules" ] &&
    [ -L "$t/xr/work/lib/vendor/node_modules" ] && [ -L "$t/xr/work/lib/linked" ] ||
    fail "the restore left an empty dependency directory, or took a file or link of that name"
diff -r --no-dereference -x node_modules -x .pnpm-store -x cold-copy-left-out.txt "$xv" "$t/xr" >/dev/null &&
    [ -f "$t/xr/work/file-named/node_modules" ] || fail "the rest of the volume was not restored as it was: $(diff -r --no-dereference -x node_modules -x .pnpm-store "$xv" "$t/xr" | head -5)"
# A copy that left nothing out restores with no such file.
tier restore "$s" "$s-c1" "$t/whole" >/dev/null && [ ! -e "$t/whole/cold-copy-left-out.txt" ] || fail "a whole copy's restore names something left out"
rm -rf "$t/whole" "$t/xr"

# A volume with nothing a cold copy keeps (a session that never started:
# empty, or holding at its root only directories SESSION_COLD_EXCLUDE
# names, whatever they hold) is not copied: restic keeps no empty
# snapshot. The copy says so, with no snapshot; with SESSION_FIRST_COPY=1
# it runs no restic at all (a restic that fails, first on the path, is
# never called), and without it forgets the cold copies an empty one
# replaces, as a copy that read back does. A file at the root, or a
# directory of another name, is something to keep.
e=14141414-2222-4333-8444-555555555555 ev="$t/volume-empty"
mkdir -p "$ev" "$t/never"
printf '#!/bin/sh\necho "$*" >> "%s"\nexit 1\n' "$t/never.log" > "$t/never/restic" && chmod +x "$t/never/restic"
for layout in none deps; do
    [ "$layout" = none ] || { mkdir -p "$ev/node_modules/dep" "$ev/.pnpm-store/v10" "$ev/lost+found" && echo y > "$ev/node_modules/dep/index.js"; }
    eout="$(PATH="$t/never:$PATH" SESSION_FIRST_COPY=1 SESSION_COLD_EXCLUDE='node_modules .pnpm-store' tier copy "$e" "$e-c0" "$ev" 2> "$t/e.err")" ||
        fail "an empty volume ($layout) was not recorded empty: $(tail -n 2 "$t/e.err")"
    [ "$eout" = "{\"copy\":\"$e-c0\",\"snapshot\":\"\",\"empty\":true,\"files\":0,\"bytes\":0,\"forgot\":\"\"}" ] ||
        fail "an empty volume ($layout) said: $eout"
    [ ! -s "$t/never.log" ] || fail "an empty volume's first copy ran restic: $(cat "$t/never.log")"
    grep -q '^session-tier: .* holds nothing a cold copy keeps' "$t/e.err" || fail "an empty copy does not say why it kept nothing: $(cat "$t/e.err")"
done
! restic -r "$t/repo" snapshots --json --tag "session=$e" | grepq '"id"' || fail "an empty volume left a snapshot"
# Something to keep: copied as any volume (a link named as a left-out
# directory, or a lost+found that holds a file, too).
for extra in file dir link lost; do
    case "$extra" in file) echo k > "$ev/kept" ;; dir) mkdir "$ev/work" ;; link) rm -rf "$ev/.pnpm-store" && ln -s node_modules "$ev/.pnpm-store" ;; lost) echo k > "$ev/lost+found/kept" ;; esac
    eout="$(SESSION_COLD_EXCLUDE='node_modules .pnpm-store' tier copy "$e" "$e-c1-$extra" "$ev" 2> "$t/e.err")" || fail "a volume with a $extra beside dependencies was not copied: $(tail -n 2 "$t/e.err")"
    grepq '"snapshot":"[0-9a-f]\{64\}"' <<<"$eout" && ! grepq '"empty"' <<<"$eout" || fail "a volume with a $extra was taken as empty: $eout"
    rm -rf "$ev/kept" "$ev/work" "$ev/lost+found/kept"
    [ ! -L "$ev/.pnpm-store" ] || { rm "$ev/.pnpm-store" && mkdir -p "$ev/.pnpm-store/v10"; }
done
# Emptied after a copy: the copies before go, with the empty one, unless
# the dispatcher said there are none.
before="$(restic -r "$t/repo" snapshots --json --tag "session=$e" | python3 -c 'import json,sys; print(",".join(sorted(x["id"] for x in json.load(sys.stdin))))')"
[ -n "$before" ] || fail "no copy before the empty one"
eout="$(SESSION_COLD_EXCLUDE='node_modules .pnpm-store' tier copy "$e" "$e-c2" "$ev" 2> "$t/e.err")" || fail "an emptied volume was not recorded empty: $(tail -n 2 "$t/e.err")"
gone="$(python3 -c 'import json,sys; d=json.loads(sys.argv[1]); print(d["empty"], d["snapshot"] == "", ",".join(sorted(d["forgot"].split(","))))' "$eout")"
[ "$gone" = "True True $before" ] || fail "an empty copy did not forget the copies before it ($before): $eout"
! restic -r "$t/repo" snapshots --json --tag "session=$e" | grepq '"id"' || fail "the copies before an empty one were left"
# With no repository yet, an empty volume has nothing to forget.
BACKUP_REPOSITORY="$t/no-repo" SESSION_COLD_EXCLUDE='node_modules .pnpm-store' tier copy "$e" "$e-c3" "$ev" 2> "$t/e.err" | grepq '"empty":true' && [ ! -e "$t/no-repo" ] ||
    fail "an empty volume with no repository yet was not recorded empty: $(tail -n 2 "$t/e.err")"
rm -rf "$ev"
# Archived, the copy's left-out directories are named in the archive, for
# the session woken from it (an archive keeps no empty directory, and git
# does not list an empty ignored one).
xa="$(archive_steps "$x" "$xsnap" "$x-a1")" || fail "the copy that left dependencies out was not archived"
xasnap="$(echo "$xa" | python3 -c 'import json,sys; print(json.load(sys.stdin)["snapshot"])')"
tier restore "$x" "$x-a1" "$t/xa" >/dev/null || fail "the archive of a copy that left dependencies out cannot be restored"
[ "$(sed '/^#/d' "$t/xa/cold-copy-left-out.txt" | tr '\n' ' ')" = ".pnpm-store work/app/node_modules work/lib/node_modules " ] ||
    fail "the archive does not name what its cold copy left out: $(cat "$t/xa/cold-copy-left-out.txt" 2>&1)"
rm -rf "$t/xa"
restic -r "$t/repo" forget -q "$xasnap" || fail "the dependency check's archive was not forgotten"

# A copy kept by a try before that left out other directories than this
# try would (kept before sessions.coldExclude changed, and not read back)
# is taken again, and the old snapshot goes once the new one reads back,
# even if the old one is newer by a clock (another node's): a try that
# fails to read the new one back leaves both, and the try after reads
# the new one back only. Restored, it names what it left out.
xv2="$t/volume-deps2" && mkdir -p "$xv2/work/app/node_modules/dep" "$xv2/work/app/src" &&
    echo y > "$xv2/work/app/node_modules/dep/index.js" && echo 'console.log(2)' > "$xv2/work/app/src/index.js"
(cd "$xv2" && restic -r "$t/repo" backup --quiet --host sessions --time "2099-01-01 00:00:00" --tag "session=$x,copy=$x-c2,tier=cold" .) ||
    fail "a copy kept before the exclude was not made"
old="$(restic -r "$t/repo" snapshots --json --tag "copy=$x-c2" | python3 -c 'import json,sys; s=json.load(sys.stdin); print(s[0]["id"] if len(s) == 1 else "")')"
[ -n "$old" ] || fail "the check made no copy kept before the exclude"
if SESSION_SCRATCH="$t/sc" SESSION_SCRATCH_LIMIT=1Ki SESSION_COLD_EXCLUDE='node_modules .pnpm-store' tier copy "$x" "$x-c2" "$xv2" >/dev/null 2> "$t/x2.err"; then
    fail "a read-back past the scratch's limit passed"
fi
grep -q "^session-tier: $x-c2 is kept already, as $old, which leaves out nothing, not node_modules .pnpm-store: taken again; $old goes once the new copy reads back$" "$t/x2.err" &&
    ! grep -q "read back only" "$t/x2.err" && tail -n 1 "$t/x2.err" | grepq "more than the scratch may hold" ||
    fail "a copy kept before with other directories left out was read back as it was: $(cat "$t/x2.err")"
new="$(restic -r "$t/repo" snapshots --json --tag "excluded=node_modules:.pnpm-store,copy=$x-c2" | python3 -c 'import json,sys; s=json.load(sys.stdin); print(s[0]["id"] if len(s) == 1 else "")')"
[ -n "$new" ] && [ "$new" != "$old" ] && restic -r "$t/repo" snapshots --json | grepq "\"$old" ||
    fail "a copy taken again whose read-back failed was not kept beside the old one, tagged with what it leaves out"
x2out="$(SESSION_SCRATCH="$t/sc" SESSION_SCRATCH_LIMIT=1Gi SESSION_COLD_EXCLUDE='.pnpm-store node_modules' tier copy "$x" "$x-c2" "$xv2" 2> "$t/x2.err")" ||
    fail "a copy taken again was not read back when tried again: $(tail -n 2 "$t/x2.err")"
grep -q "is kept already, as $new: read back only" "$t/x2.err" && grep -q "\"snapshot\":\"$new\"" <<<"$x2out" && grep -q "\"forgot\":\"$old\"" <<<"$x2out" &&
    [ "$(restic -r "$t/repo" snapshots --json --tag "copy=$x-c2" | python3 -c 'import json,sys; print(" ".join(x["id"] for x in json.load(sys.stdin)))')" = "$new" ] ||
    fail "the copy taken again was not read back only, or the old one, newer by its clock, was not forgotten: $x2out $(cat "$t/x2.err")"
tier restore "$x" "$x-c2" "$t/xr2" >/dev/null 2> "$t/x2.err" && [ "$(sed '/^#/d' "$t/xr2/cold-copy-left-out.txt")" = work/app/node_modules ] &&
    [ -f "$t/xr2/work/app/src/index.js" ] || fail "the copy taken again was not restored, naming what it left out: $(tail -n 2 "$t/x2.err")"
rm -rf "$t/xr2"
# Told to leave out nothing again, it is taken again, whole.
SESSION_SCRATCH="$t/sc" tier copy "$x" "$x-c2" "$xv2" > "$t/x2.out" 2> "$t/x2.err" &&
    grep -q "^session-tier: $x-c2 is kept already, as $new, which leaves out node_modules .pnpm-store, not nothing: taken again" "$t/x2.err" &&
    grep -q "\"forgot\":\"$new\"" "$t/x2.out" || fail "a copy that left out directories was read back by a try that leaves out none: $(cat "$t/x2.out" "$t/x2.err")"
restic -r "$t/repo" forget -q "$(python3 -c 'import json,sys; print(json.load(sys.stdin)["snapshot"])' < "$t/x2.out")" || fail "the dependency check's copy taken again was not forgotten"

# A second round's cold copy forgets the one it replaces once it reads back,
# waiting for a lock the nightly backup holds (review S7): without the wait
# its forget fails.
hold() {  # a copy that holds the repository's lock until released
    rm -f "$t/release"
    restic -r "$BACKUP_REPOSITORY" backup --quiet --host elsewhere --stdin-filename hold --stdin-from-command -- \
        sh -c "while [ ! -e '$t/release' ]; do sleep 0.2; done; echo x" >/dev/null &
    holder=$!
    sleep 2
}
release() { touch "$t/release" && wait "$holder"; }
echo more >> "$v/supervisor.log"
hold
if BACKUP_RETRY_LOCK=0s quiet tier copy "$s" "$s-c2" "$v"; then release; fail "a copy that did not wait for a lock passed: the check holds no lock"; fi
release
hold
tier copy "$s" "$s-c2" "$v" > "$t/copy2.out" 2> "$t/copy2.err" &
copier=$!
for _ in $(seq 1 300); do grep -q 'already locked' "$t/copy2.err" && break; sleep 0.2; done
grep -q 'already locked' "$t/copy2.err" || { release; fail "the copy did not wait for the lock: $(tail -3 "$t/copy2.err")"; }
release
wait "$copier" || fail "a second cold copy was not kept after it waited for a lock: $(tail -3 "$t/copy2.err")"
out2="$(cat "$t/copy2.out")"
snap2="$(echo "$out2" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d["forgot"]=="'"$snap"'", d; print(d["snapshot"])')" ||
    fail "a second cold copy did not forget the first: $out2"
snap="$snap2"
# Sessions whose volume went to this one at hand-overs (review N7): the cold
# copy of one goes with this one's next cold copy, the other's with its
# archive. SESSION_FROM takes session IDs and nothing else.
p1=22222222-2222-4333-8444-555555555555 p2=33333333-2222-4333-8444-555555555555
idof() { python3 -c 'import json,sys; print(json.load(sys.stdin)["snapshot"])'; }
psnap1="$(tier copy "$p1" "$p1-c1" "$v" | idof)" && psnap2="$(tier copy "$p2" "$p2-c1" "$v" | idof)" ||
    fail "the predecessors' cold copies were not kept"
if SESSION_FROM='x --tag y' quiet tier copy "$s" "$s-c3" "$v"; then fail "a SESSION_FROM that names no session was taken"; fi
echo again >> "$v/supervisor.log"
out3="$(SESSION_FROM="$p1" tier copy "$s" "$s-c3" "$v")" || fail "a cold copy with SESSION_FROM was not kept"
snap="$(echo "$out3" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert sorted(d["forgot"].split(","))==sorted(["'"$snap2"'","'"$psnap1"'"]), d; print(d["snapshot"])')" ||
    fail "the cold copy did not forget its earlier one and its predecessor's: $out3"
restic -r "$t/repo" snapshots --json --tag "session=$p2" | grepq "\"$psnap2" || fail "a copy of a session SESSION_FROM did not name was forgotten"
# The archive Job has no volume: the pod's paths are not there.
mv "$v" "$t/volume-gone" && v="$t/volume-gone"
# Archived: the transcripts, the record, and what was not pushed.
# The step that reads the repositories refuses a credential; the last
# refuses to keep a link to its own files in place of what was reduced.
mkdir "$t/scratch-refused"
if quiet env -i PATH="$PATH" SESSION_SCRATCH="$t/scratch-refused" RESTIC_PASSWORD=x sh deploy/agent/session-tier archive-reduce; then
    fail "archive-reduce ran with the repository's password in its environment"
fi
rm -rf "$t/scratch" && mkdir "$t/scratch" "$t/mine" && echo 'the password' > "$t/mine/secret"
SESSION_SCRATCH="$t/scratch" tier archive-fetch "$s" "$snap" "$s-a1" >/dev/null &&
    env -i PATH="$PATH" SESSION_SCRATCH="$t/scratch" sh deploy/agent/session-tier archive-reduce >/dev/null ||
    fail "the archive's first two steps failed"
rm -rf "$t/scratch/archive" && ln -s "$t/mine" "$t/scratch/archive"
if SESSION_SCRATCH="$t/scratch" quiet tier archive "$s" "$snap" "$s-a1"; then
    fail "the archive kept what a link in the scratch directory pointed at"
fi
out="$(SESSION_FROM="$p1 $p2" SESSION_RECORD='{"id":"'"$s"'","task":"t1"}' archive_steps "$s" "$snap" "$s-a1")" || fail "the copy was not archived"
[ -z "$(ran)" ] || fail "making the archive ran what the hostile repository's configuration names: $(ran)"
echo "$out" | python3 -c 'import json,sys
d = json.load(sys.stdin)
assert d["copy"] == "'"$s-a1"'" and sorted(d["forgot"].split(",")) == sorted(["'"$snap"'", "'"$psnap2"'"]), d
for w in ("ahead(commits)", "dirty(changes untracked)", "hostile(changes)", "local(", "stashed(stash)", "main-wt(changes untracked)",
          "detached(commits)", "nospace(changes)", "headlink(changes)", "shared(whole)", "shared-wt(changes)", "7 files in no repository", "ignored, not kept: 2 paths",
          "codex(codex: 3 conversations, 2 marks)", "home/.codex(codex: 1 conversations, 0 marks)"):
    assert w in d["kept"], (w, d["kept"])
assert "pushed(" not in d["kept"] and "work/main(" not in d["kept"], d["kept"]' || fail "the archive's line does not say what it kept and forgot: $out"
restic -r "$t/repo" snapshots --json --tag "tier=cold" | grepq '"id"' && fail "a cold copy was not forgotten once archived"
tier restore "$s" "$s-a1" "$t/arch" >/dev/null || fail "the archive cannot be restored"
[ "$(cd "$t/arch" && find . -type f -not -path './work/shared/*' | LC_ALL=C sort | tr '\n' ' ')" = "./.archive.unfinished ./codex/archived_sessions/2026/12/01/rollout-2026-12-01T09-00-00-01a279c0-0000-7000-8000-000000000000.jsonl ./codex/carman-session-$pred ./codex/carman-session-$s ./codex/sessions/2026/12/14/rollout-2026-12-14T09-00-00-$cpred.jsonl ./codex/sessions/2026/12/15/rollout-2026-12-15T13-03-30-$cid.jsonl ./commands/1.exit ./commands/1.log ./handovers/1-$pred.md ./home/.codex/sessions/2026/12/10/rollout-2026-12-10T08-00-00-01a279c1-0000-7000-8000-000000000000.jsonl ./ignored.tsv ./kept.tsv ./projects/-session-work/$pred.jsonl ./projects/-session-work/$s.jsonl ./pushed.tsv ./record.json ./supervisor.log ./turns/$pred.jsonl ./turns/$s.jsonl ./work/ahead/head ./work/ahead/remotes ./work/ahead/repo.bundle ./work/detached/head ./work/detached/remotes ./work/detached/repo.bundle ./work/dirty/changes.patch ./work/dirty/head ./work/dirty/remotes ./work/dirty/repo.bundle ./work/dirty/untracked.tar ./work/headlink/changes.patch ./work/headlink/head ./work/headlink/remotes ./work/headlink/repo.bundle ./work/hostile/changes.patch ./work/hostile/head ./work/hostile/remotes ./work/hostile/repo.bundle ./work/local/head ./work/local/repo.bundle ./work/main-wt/changes.patch ./work/main-wt/head ./work/main-wt/remotes ./work/main-wt/repo.bundle ./work/main-wt/untracked.tar ./work/nospace/changes.patch ./work/nospace/head ./work/nospace/remotes ./work/nospace/repo.bundle ./work/report.md ./work/shared-wt/changes.patch ./work/shared-wt/head ./work/shared-wt/remotes ./work/shared-wt/repo.bundle ./work/stashed/head ./work/stashed/remotes ./work/stashed/repo.bundle " ] ||
    fail "the archive holds other than the transcript, the record and the work not pushed: $(cd "$t/arch" && find . -type f | LC_ALL=C sort | tr '\n' ' ')"
codex_archived "$t/arch" "$v"
cmp -s "$t/arch/projects/-session-work/$s.jsonl" "$v/projects/-session-work/$s.jsonl" || fail "the archive's transcript is not the session's"
cmp -s "$t/arch/projects/-session-work/$pred.jsonl" "$v/projects/-session-work/$pred.jsonl" || fail "the archive did not keep the transcript of the session before"
grep -q '"task":"t1"' "$t/arch/record.json" || fail "the archive does not hold the record"
# A full clone still has the same self-contained archive, byte for byte.
mkdir "$t/full"
git -C "$v/work/ahead" bundle create -q "$t/full/repo.bundle" --all HEAD
printf 'ref: refs/heads/main\n' > "$t/full/head"
printf 'origin\t%s\n' "$t/remote.git" > "$t/full/remotes"
diff -r "$t/full" "$t/arch/work/ahead" || fail "the full clone's archive changed"
git clone -q "$t/arch/work/ahead/repo.bundle" "$t/ahead" && [ "$(git -C "$t/ahead" log -1 --format=%s)" = "not pushed" ] ||
    fail "the bundle does not hold the commit that was not pushed"
git clone -q "$t/arch/work/dirty/repo.bundle" "$t/dirty" && git -C "$t/dirty" apply "$t/arch/work/dirty/changes.patch" &&
    tar -C "$t/dirty" -xf "$t/arch/work/dirty/untracked.tar" && diff -r -x .git "$v/work/dirty" "$t/dirty" >/dev/null ||
    fail "the working directory with changes does not come back from its bundle, patch and untracked files"
git clone -q "$t/arch/work/detached/repo.bundle" "$t/detached" 2>/dev/null; git -C "$t/detached" log --format=%s -1 HEAD 2>/dev/null | grepq -x "on no branch" ||
    fail "the bundle does not hold the commit on a detached HEAD"
[ "$(tar -xOf "$t/arch/work/main-wt/untracked.tar" new.txt)" = new ] && grep -q '^+wip' "$t/arch/work/main-wt/changes.patch" ||
    fail "the worktree's change and new file are not kept"
grep -qx 'my report' "$t/arch/work/report.md" || fail "a file in no repository is not kept"
grep -q '^work/pushed/\.local/\?	' "$t/arch/ignored.tsv" && grep -q '^work/pushed/build/\?	' "$t/arch/ignored.tsv" ||
    fail "the ignored paths are not listed: $(cat "$t/arch/ignored.tsv")"
git -C "$t/arch/work/stashed/repo.bundle" bundle list-heads 2>/dev/null | grepq refs/stash ||
    git bundle list-heads "$t/arch/work/stashed/repo.bundle" | grepq refs/stash || fail "the stash is not in the bundle"
grep -q '^+again' "$t/arch/work/hostile/changes.patch" || fail "the hostile repository's change is not kept as a plain patch"
# What puts a repository back needs (ADR 0100): where HEAD
# was and the remotes; and the repositories dropped as all pushed, named.
[ "$(cat "$t/arch/work/ahead/head")" = "ref: refs/heads/main" ] && grep -qx "$(git -C "$v/work/detached" rev-parse HEAD)" "$t/arch/work/detached/head" ||
    fail "the archive does not say where HEAD was: $(cat "$t/arch/work/ahead/head" "$t/arch/work/detached/head")"
[ "$(cat "$t/arch/work/nospace/head" "$t/arch/work/headlink/head" "$t/arch/work/shared-wt/head" | tr '\n' ' ')" = "ref: refs/heads/main ref: refs/heads/main ref: refs/heads/side " ] ||
    fail "the archive does not say where an odd HEAD was, as git reads it: $(cat "$t/arch/work/nospace/head" "$t/arch/work/headlink/head" "$t/arch/work/shared-wt/head")"
grep -qx "origin	$t/remote.git" "$t/arch/work/ahead/remotes" && [ ! -e "$t/arch/work/local/remotes" ] ||
    fail "the archive does not keep a repository's remotes"
grep -qx "work/pushed	$t/remote.git	main	$(git -C "$v/work/pushed" rev-parse HEAD)" "$t/arch/pushed.tsv" && grep -q "^work/main	" "$t/arch/pushed.tsv" ||
    fail "the repositories dropped as all pushed are not named: $(cat "$t/arch/pushed.tsv")"
grep -q '^+again' "$t/arch/work/nospace/changes.patch" && grep -q '^+again' "$t/arch/work/headlink/changes.patch" && grep -q '^+again' "$t/arch/work/shared-wt/changes.patch" ||
    fail "the changes in the repositories with an odd HEAD and a headless common directory are not kept"
! grep -q evil "$t/arch/work/shared/.git/config" || fail "the headless common directory, kept whole, kept its filter"
# Kept whole, its remotes are scrubbed as a reduced repository's are.
grep -q 'example.invalid/r.git' "$t/arch/work/shared/.git/config" && ! grep -rq the-pass "$t/arch/work/shared" "$t/arch/work/shared-wt" ||
    fail "the headless common directory, kept whole, kept a remote's credential"
# Tried again after it was kept: the same archive, nothing else forgotten.
archive_steps "$s" "$snap" "$s-a1" >/dev/null || fail "an archive tried again failed"
[ "$(restic -r "$t/repo" snapshots --json --tag "session=$s" | python3 -c 'import json,sys; print(len(json.load(sys.stdin)))')" = 1 ] ||
    fail "an archive tried again left other than one copy"
# Forgotten past its age (sessions.archiveDays): only this session's
# archive, as the record names it; not a cold copy, not another session's.
asnap="$(restic -r "$t/repo" snapshots --json --tag "session=$s,tier=archive" | python3 -c 'import json,sys; print(json.load(sys.stdin)[0]["id"])')"
if quiet tier forget 99999999-2222-4333-8444-555555555555 "$asnap"; then :; fi
restic -r "$t/repo" snapshots --json | grepq "\"$asnap" || fail "another session's forget took this session's archive"
tier copy "$s" "$s-c3" "$t/arch" > "$t/copy3.out" || fail "a cold copy for the forget's check was not kept"
csnap="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["snapshot"])' "$t/copy3.out")"
if quiet tier forget "$s" "$csnap"; then fail "forget took a cold copy, not an archive"; fi
out="$(tier forget "$s" "$asnap")" && echo "$out" | grepq "\"forgot\":\"$asnap" || fail "the archive was not forgotten: $out"
restic -r "$t/repo" snapshots --json | grepq "\"$asnap" && fail "the archive is still in the store after forget"
restic -r "$t/repo" snapshots --json | grepq "\"$csnap" || fail "forget took more than the archive"
tier forget "$s" "$asnap" >/dev/null || fail "a forget tried again, the archive gone, failed"
# A session with many checkouts of work not pushed: the archive's line
# still fits a termination message (4096 bytes), or the dispatcher reads a
# cut line as a failure after the cold copy was forgotten (review H2).
l=44444444-2222-4333-8444-555555555555
lv="$t/volume-long" && mkdir -p "$lv/projects/-session-work" "$lv/work" && echo '{}' > "$lv/projects/-session-work/$l.jsonl"
for i in $(seq 1 120); do
    d="$lv/work/a-checkout-with-a-rather-long-name-$i" && git init -q "$d" && echo x > "$d/f"
done
lsnap="$(tier copy "$l" "$l-c1" "$lv" | idof)" || fail "the long session's cold copy was not kept"
# And many copies to forget, more than a termination message holds the
# IDs of (60): what it forgot is cut at a whole ID, its own copies first;
# the sessions before it on the volume, whose copies the records name, whole.
mkdir "$t/tiny" && echo x > "$t/tiny/f"
for i in $(seq 1 60); do
    (cd "$t/tiny" && restic -r "$t/repo" backup --quiet --host sessions --tag "session=$l,copy=$l-old$i,tier=cold" .) || fail "an old copy was not made"
done
lfrom="" lprior=""
for q in 55555555-2222-4333-8444-555555555555 66666666-2222-4333-8444-555555555555 77777777-2222-4333-8444-555555555555; do
    lfrom="$lfrom $q" && lprior="$lprior $(tier copy "$q" "$q-c1" "$t/tiny" | idof)" || fail "a predecessor's copy was not kept"
done
lout="$(SESSION_FROM="$lfrom" archive_steps "$l" "$lsnap" "$l-a1")" || fail "the long session was not archived"
[ "$(printf '%s' "$lout" | wc -c)" -le 4000 ] || fail "the archive's line is $(printf '%s' "$lout" | wc -c) bytes, past what a termination message holds"
echo "$lout" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d["kept"].endswith(" ..."), d
f = d["forgot"].split(",")
assert f[-1] == "..." and len(f) > 10 and all(len(x) == 64 for x in f[:-1]), d["forgot"]
assert sorted(f[:3]) == sorted(sys.argv[1].split()), (f[:3], sys.argv[1])' "$lprior" ||
    fail "the archive's long line is not its result: $lout"
[ "$(restic -r "$t/repo" snapshots --json --tag "session=$l" | python3 -c 'import json,sys; print(len(json.load(sys.stdin)))')" = 1 ] ||
    fail "the long session's old copies were not all forgotten"
for q in $lfrom; do
    [ "$(restic -r "$t/repo" snapshots --json --tag "session=$q" | python3 -c 'import json,sys; print(len(json.load(sys.stdin) or []))')" = 0 ] ||
        fail "a predecessor's copy was not forgotten with the archive"
done

# A stale lock (left by a restic that was killed: a pod evicted, a Job
# ended at its deadline in its forget) is removed before a command works,
# and said; a live one is not, and a copy that cannot get it fails within
# the Job's time, saying so, rather than at its deadline.
k=88888888-2222-4333-8444-555555555555
kv="$t/volume-locks" && mkdir -p "$kv" && echo one > "$kv/f"
ksnap="$(tier copy "$k" "$k-c1" "$kv" | idof)" || fail "the lock check's first copy was not kept"
hold && kill -9 "$holder" && { wait "$holder" 2>/dev/null || true; } && touch "$t/release"
[ -n "$(ls "$t/repo/locks")" ] || fail "the restic killed left no lock: the check holds none"
echo two > "$kv/f"
BACKUP_RETRY_LOCK=0s tier copy "$k" "$k-c2" "$kv" > "$t/k2.out" 2> "$t/k2.err" || fail "a copy did not get past a stale lock: $(tail -3 "$t/k2.err")"
grep -q '^session-tier: stale locks: successfully removed 1 locks' "$t/k2.err" || fail "a copy did not say it removed a stale lock: $(cat "$t/k2.err")"
python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); assert d["forgot"] == sys.argv[2], d' "$t/k2.out" "$ksnap" ||
    fail "the copy past a stale lock did not forget the one it replaces: $(cat "$t/k2.out")"
echo three > "$kv/f"
# The lock is held on this host, by a restic that runs: restic keeps it for
# that. Another pod's live lock (another host) is kept by restic's other
# rule, a lock refreshed within 30 minutes, which this does not exercise.
hold
began="$(date +%s)"
if SESSION_TIER_SECONDS=45 tier copy "$k" "$k-c3" "$kv" >/dev/null 2> "$t/k3.err"; then release; fail "a copy passed while a live lock was held"; fi
took=$(($(date +%s) - began))
release
[ "$took" -lt 45 ] && ! grep -q '^session-tier: stale locks' "$t/k3.err" &&
    tail -n 1 "$t/k3.err" | grepq '^session-tier: the cold copies this one replaces were not forgotten; restic said: .*already locked by PID.*waited [1-9][0-9]*s for a lock, and the repository is still locked' ||
    fail "a copy kept from a live lock did not wait for it within the Job's 45s ($took s) and fail saying so, or took the lock: $(tail -n 2 "$t/k3.err")"
if BACKUP_RETRY_LOCK='5 minutes' quiet tier list "$k"; then fail "a BACKUP_RETRY_LOCK that is no duration was taken"; fi
# Any duration restic takes (review N4).
for d in 1.5m 90s500ms 1h0m 0 250ms; do
    BACKUP_RETRY_LOCK="$d" quiet tier list "$k" || fail "a BACKUP_RETRY_LOCK restic takes, $d, was refused"
done
# A read-back that fails, is ended at the Job's time, or restores less
# than the snapshot holds while restic says it is done fails the copy,
# saying so; the copy is kept, and the next try with its name reads it
# back only. The stand-in restic's restore: STUCK=always never ends;
# fails fails, once; short restores all but the file f and ends well;
# say fails saying SAY.
mkdir "$t/bin"
cat > "$t/bin/restic" <<STANDIN
#!/bin/sh
real="$(command -v restic)"
case " \$* " in *" restore "*)
    case "\${STUCK:-}" in
    say) printf '%s\n' "\$SAY" >&2; exit 1 ;;
    always) exec sleep 600 ;;
    fails) [ -e "$t/failed-once" ] || { touch "$t/failed-once"; echo "Fatal: load pack: connection reset by peer" >&2; exit 1; } ;;
    short)
        prev="" target=""
        for a; do [ "\$prev" != --target ] || target="\$a"; prev="\$a"; done
        "\$real" "\$@" || exit 1
        rm -f "\$target/f"; exit 0 ;;
    esac ;;
esac
exec "\$real" "\$@"
STANDIN
chmod +x "$t/bin/restic"
count() { restic -r "$t/repo" snapshots --json --tag "session=$k" | python3 -c 'import json,sys; print(len(json.load(sys.stdin) or []))'; }
echo g > "$kv/g"
echo four > "$kv/f"
before="$(count)"
if PATH="$t/bin:$PATH" STUCK=fails tier copy "$k" "$k-c4" "$kv" >/dev/null 2> "$t/k4.err"; then fail "a copy whose read-back failed passed"; fi
tail -n 1 "$t/k4.err" | grepq "^session-tier: the copy [0-9a-f]* cannot be read back; restic said: .*connection reset by peer" ||
    fail "a copy whose read-back failed did not say so: $(tail -n 1 "$t/k4.err")"
[ "$(count)" = $((before + 1)) ] || fail "a copy whose read-back failed was not kept"
kept4="$(restic -r "$t/repo" snapshots --json --tag "copy=$k-c4" | python3 -c 'import json,sys; print(json.load(sys.stdin)[0]["id"])')"
PATH="$t/bin:$PATH" STUCK=fails tier copy "$k" "$k-c4" "$kv" > "$t/k4.out" 2> "$t/k4.err" || fail "a copy tried again after its read-back failed was not kept: $(tail -n 2 "$t/k4.err")"
grep -q "is kept already, as $kept4: read back only" "$t/k4.err" && [ "$(idof < "$t/k4.out")" = "$kept4" ] ||
    fail "a copy tried again after its read-back failed was copied again: $(cat "$t/k4.out")"
# Restored in part, restic saying it is done: no read-back, the copy refused.
echo cut > "$kv/f"
if PATH="$t/bin:$PATH" STUCK=short tier copy "$k" "$k-c6" "$kv" >/dev/null 2> "$t/k9.err"; then fail "a read-back restored in part was taken as whole"; fi
grep -q "what restic restored of [0-9a-f]* is not all the snapshot holds" "$t/k9.err" ||
    fail "a read-back restored in part did not say so: $(tail -n 2 "$t/k9.err")"
tier copy "$k" "$k-c6" "$kv" >/dev/null 2> "$t/k9.err" || fail "a copy whose read-back was restored in part was not kept when tried again: $(tail -n 2 "$t/k9.err")"
# An archive tried again after it was kept reads it back, then forgets the
# session's other copies: a read-back that failed or restored in part fails
# it, and nothing is forgotten.
m=aaaaaaaa-2222-4333-8444-555555555555
mv="$t/volume-cut" && mkdir -p "$mv/projects/-session-work" && echo '{}' > "$mv/projects/-session-work/$m.jsonl" && echo notes > "$mv/notes.md" && echo f > "$mv/f"
msnap="$(tier copy "$m" "$m-c1" "$mv" | idof)" && archive_steps "$m" "$msnap" "$m-a1" >/dev/null || fail "the cut check's archive was not made"
echo later >> "$mv/notes.md"
msnap2="$(tier copy "$m" "$m-c2" "$mv" | idof)" || fail "the cut check's later cold copy was not kept"
for how in 'fails|connection reset by peer' 'short|what restic restored of [0-9a-f]* is not all the snapshot holds'; do
    rm -f "$t/failed-once"
    if PATH="$t/bin:$PATH" STUCK="${how%%|*}" SESSION_SCRATCH="$t/scratch" tier archive "$m" "$msnap2" "$m-a1" > "$t/m.out" 2> "$t/m.err"; then
        fail "an archive whose read-back went wrong (${how%%|*}) was taken as read whole: $(cat "$t/m.out")"
    fi
    restic -r "$t/repo" snapshots --json --tag "session=$m" | grepq "\"$msnap2" ||
        fail "an archive whose read-back went wrong (${how%%|*}) forgot the session's other copy"
    tail -n 1 "$t/m.err" | grepq "^session-tier: the archive [0-9a-f]* cannot be read back; restic said: .*${how#*|}" ||
        fail "an archive whose read-back went wrong (${how%%|*}) did not say so: $(tail -n 1 "$t/m.err")"
done
out="$(SESSION_SCRATCH="$t/scratch" tier archive "$m" "$msnap2" "$m-a1")" && echo "$out" | grepq "\"forgot\":\"$msnap2\"" ||
    fail "the cut check's archive, read whole, did not forget the other copy: $out"
# A restore restored in part, restic saying it is done, fails.
if PATH="$t/bin:$PATH" STUCK=short tier restore "$m" "$m-a1" "$t/short" >/dev/null 2> "$t/short.err"; then fail "a restore in part was taken as whole"; fi
tail -n 1 "$t/short.err" | grepq "what was restored into $t/short is not the copy" || fail "a restore in part did not say so: $(tail -n 1 "$t/short.err")"
echo five > "$kv/f"
began="$(date +%s)"
if PATH="$t/bin:$PATH" STUCK=always SESSION_TIER_SECONDS=20 tier copy "$k" "$k-c5" "$kv" >/dev/null 2> "$t/k5.err"; then fail "a copy whose read-back never ended passed"; fi
took=$(($(date +%s) - began))
[ "$took" -lt 20 ] && tail -n 1 "$t/k5.err" | grepq "^session-tier: the copy [0-9a-f]* cannot be read back; restic said: .*restic restore was ended at nine tenths of the Job's 20s" ||
    fail "a read-back that never ended did not fail within the Job's 20s ($took s) saying so: $(tail -n 2 "$t/k5.err")"
# The Job's deadline counts from the Job's start, which the dispatcher
# says (review S2): a pod that started 20s into a Job of 40s has 16s.
began="$(date +%s)"
if PATH="$t/bin:$PATH" STUCK=always SESSION_TIER_SECONDS=40 JOB_STARTED_AT=$((began - 20)) tier copy "$k" "$k-c5" "$kv" >/dev/null 2> "$t/k8.err"; then
    fail "a copy whose read-back never ended passed"
fi
took=$(($(date +%s) - began))
[ "$took" -lt 22 ] && tail -n 1 "$t/k8.err" | grepq "restic restore was ended at nine tenths of the Job's 40s" ||
    fail "a copy that started 20s into its Job of 40s did not fail by its nine tenths ($took s) saying so: $(tail -n 2 "$t/k8.err")"
if JOB_STARTED_AT=soon quiet tier list "$k"; then fail "a JOB_STARTED_AT that is no time was taken"; fi
# What restic said, with no credential in the reason: the store's own
# credentials, whatever their name, an address's user, password and query,
# a parameter named for a token; taken out before the line is cut or its
# spaces closed up, so that none is left in part (review S3, S4).
restic_said() {  # SAY [VAR=VALUE...]: the last line of a copy whose restic failed saying SAY
    say="$1" && shift
    if env "$@" SAY="$say" PATH="$t/bin:$PATH" STUCK=say sh deploy/agent/session-tier copy "$k" "$k-c5" "$kv" >/dev/null 2> "$t/said.err"; then
        fail "a copy whose restic failed passed"
    fi
    tail -n 1 "$t/said.err"
}
r="$(restic_said "Fatal: rest:https://someone:$RESTIC_PASSWORD@store.invalid/ said password $RESTIC_PASSWORD")"
echo "$r" | grepq 'restic said: Fatal: rest:https://\*\*\*@store.invalid/ said password \*\*\*' && ! echo "$r" | grepq "someone\|$RESTIC_PASSWORD" ||
    fail "a failure's reason holds a credential, or not what restic said: $r"
pad="$(printf '%0280d' 0)"
r="$(restic_said "$pad key Sup3rSecretAccessKey
$pad https://someone:n0tInTheEnvironment@store.invalid/r
password: two  spaces  in it" AWS_SECRET_ACCESS_KEY=Sup3rSecretAccessKey OS_PASSWORD='two  spaces  in it')"
! echo "$r" | grepq 'Sup3r\|someone\|two  *spaces' ||
    fail "a credential cut at a line's end or with spaces in it was left in part in the reason: $r"
r="$(restic_said "Fatal: GET https://store.invalid/b/k?X-Amz-Signature=abcdef123456&X-Amz-Credential=AKIAQQQ failed
rest: wrong password restpw-123456; sas sv=2026&sig=sasvalue777
token=tok-998877 access_token=at-556677" RESTIC_REST_PASSWORD=restpw-123456 AZURE_ACCOUNT_SAS='sv=2026&sig=sasvalue777')"
! echo "$r" | grepq 'abcdef123456\|AKIAQQQ\|restpw-123456\|sasvalue777\|tok-998877\|at-556677' && echo "$r" | grepq 'https://store.invalid/b/k?\*\*\* failed' ||
    fail "a token in an address's query or a variable the store takes was left in the reason: $r"
# Few connections to the store (backup.connections): a copy to a store
# restic reaches over the network opens at most BACKUP_CONNECTIONS (2 if not
# set) at once, each kept alive for many requests; the same for the nightly
# backup (backup-state), and for an S3 store the option names s3.
p="$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')"
mkdir "$t/rest" && : > "$t/conns"
STORE_CONNECTIONS_LOG="$t/conns" python3 scripts/restic-store-stand-in.py "$t/rest" "$p" & store=$!
trap 'kill "$store" 2>/dev/null || true; tidy' EXIT
for _ in $(seq 50); do python3 -c 'import socket, sys; socket.create_connection(("127.0.0.1", int(sys.argv[1])), 1)' "$p" 2>/dev/null && break; sleep 0.1; done
mkdir "$t/many" && head -c 40000000 /dev/urandom > "$t/many/big" && for i in $(seq 100); do echo "$i" > "$t/many/f$i"; done
BACKUP_REPOSITORY="rest:http://127.0.0.1:$p/" RESTIC_CACHE_DIR="$t/rest-cache" tier copy "$k" "$k-n1" "$t/many" > "$t/n1.out" 2> "$t/n1.err" ||
    fail "a copy to a store over the network failed: $(tail -n 2 "$t/n1.err")"
most="$(awk '$1 == "open" && $3 > m { m = $3 } END { print m + 0 }' "$t/conns")"
opened="$(grep -c '^open' "$t/conns")"
carried="$(awk '$1 == "close" { n += $4 } END { print n + 0 }' "$t/conns")"
busiest="$(awk '$1 == "close" && $4 > m { m = $4 } END { print m + 0 }' "$t/conns")"
[ "$most" -le 2 ] && [ "$most" -ge 1 ] && [ "$busiest" -ge 10 ] ||
    fail "a copy opened $most connections at once (2 at most), $opened in all for $carried requests, the busiest carrying $busiest (kept alive: ten or more)"
: > "$t/conns"
BACKUP_CONNECTIONS=1 BACKUP_REPOSITORY="rest:http://127.0.0.1:$p/" RESTIC_CACHE_DIR="$t/rest-cache" tier copy "$k" "$k-n2" "$t/many" > /dev/null 2> "$t/n2.err" ||
    fail "a copy with one connection failed: $(tail -n 2 "$t/n2.err")"
most="$(awk '$1 == "open" && $3 > m { m = $3 } END { print m + 0 }' "$t/conns")"
[ "$most" -eq 1 ] || fail "BACKUP_CONNECTIONS=1: $most connections at once"
: > "$t/conns"
# A request the store never answers (review M1: a connection stuck on its
# way to the store) is ended by restic after BACKUP_STUCK_REQUEST and tried
# again on a new connection, in the same restic: the copy is kept.
kill "$store" 2>/dev/null || true
STORE_HANG=data STORE_CONNECTIONS_LOG="$t/conns" python3 scripts/restic-store-stand-in.py "$t/rest" "$p" & store=$!
for _ in $(seq 50); do python3 -c 'import socket, sys; socket.create_connection(("127.0.0.1", int(sys.argv[1])), 1)' "$p" 2>/dev/null && break; sleep 0.1; done
echo hung > "$t/many/f1"
began="$(date +%s)"
BACKUP_STUCK_REQUEST=2s BACKUP_REPOSITORY="rest:http://127.0.0.1:$p/" RESTIC_CACHE_DIR="$t/rest-cache-hung" tier copy "$k" "$k-n5" "$t/many" > /dev/null 2> "$t/n5.err" ||
    fail "a copy one of whose requests the store never answered failed: $(tail -n 2 "$t/n5.err")"
took=$(($(date +%s) - began))
grep -q '^held data' "$t/conns" && grep -q 'request timeout' "$t/n5.err" && [ "$took" -lt 60 ] ||
    fail "a request the store never answered was not ended and tried again by restic within 60s ($took s): $(grep held "$t/conns"; tail -n 3 "$t/n5.err")"
: > "$t/conns"
kill "$store" 2>/dev/null || true
STORE_CONNECTIONS_LOG="$t/conns" python3 scripts/restic-store-stand-in.py "$t/rest" "$p" & store=$!
for _ in $(seq 50); do python3 -c 'import socket, sys; socket.create_connection(("127.0.0.1", int(sys.argv[1])), 1)' "$p" 2>/dev/null && break; sleep 0.1; done
# The backup as its job runs it, with nothing it could tell the owner by
# (a failure calls notify-owner, from paths an agent's pod has): a copy of
# it that names no such command, and no dispatcher to wait for.
mkdir "$t/nobody" && printf '#!/bin/sh\nexit 0\n' > "$t/nobody/dispatcher" && chmod +x "$t/nobody/dispatcher"
sed -e 's|/etc/agent/bin/notify-owner|/nonexistent/notify-owner|g' -e 's|/usr/local/lib/agent-notify/notify-owner|/nonexistent/notify-owner|g' \
    -e 's|command -v notify-owner|false|' deploy/agent/backup-state > "$t/backup-state"
! grep -q 'agent/bin\|agent-notify\|command -v notify' "$t/backup-state" || fail "the backup's copy could still tell the owner"
env -i PATH="$t/nobody:$PATH" HOME="$t" TMPDIR="$t" RESTIC_PASSWORD="$RESTIC_PASSWORD" BACKUP_REPOSITORY="rest:http://127.0.0.1:$p/" \
    BACKUP_ALSO='[{"name": "many", "command": ["cat", "'"$t/many/big"'"]}]' RESTIC_CACHE_DIR="$t/rest-cache" \
    sh "$t/backup-state" > "$t/bs.out" 2>&1 || fail "the nightly backup to a store over the network failed: $(tail -n 3 "$t/bs.out")"
most="$(awk '$1 == "open" && $3 > m { m = $3 } END { print m + 0 }' "$t/conns")"
[ "$most" -le 2 ] && [ "$most" -ge 1 ] || fail "the nightly backup opened $most connections at once (2 at most): $(tail -n 3 "$t/bs.out")"
kill "$store" 2>/dev/null || true
mkdir "$t/argv" && printf '#!/bin/sh\necho "$*" >> "%s"\nexit 1\n' "$t/argv.log" > "$t/argv/restic" && chmod +x "$t/argv/restic"
if PATH="$t/argv:$PATH" BACKUP_REPOSITORY=s3:https://store.invalid/b BACKUP_CONNECTIONS=3 quiet tier copy "$k" "$k-n3" "$t/many"; then
    fail "a copy whose restic failed passed"
fi
grep -q -- '-o s3.connections=3 --stuck-request-timeout 30s ' "$t/argv.log" &&
    ! grep -v -- '-o s3.connections=3 --stuck-request-timeout 30s ' "$t/argv.log" | grepq . ||
    fail "not every restic of a copy to S3 was given s3.connections and a short --stuck-request-timeout: $(head -n 3 "$t/argv.log")"
: > "$t/argv.log"
PATH="$t/argv:$PATH" BACKUP_REPOSITORY=s3:https://store.invalid/b BACKUP_STUCK_REQUEST=1m30s quiet tier copy "$k" "$k-n3" "$t/many" || true
grep -q -- '--stuck-request-timeout 90s ' "$t/argv.log" || fail "BACKUP_STUCK_REQUEST=1m30s was not given restic: $(head -n 1 "$t/argv.log")"
: > "$t/argv.log"
env -i PATH="$t/argv:$t/nobody:$PATH" HOME="$t" TMPDIR="$t" RESTIC_PASSWORD="$RESTIC_PASSWORD" BACKUP_REPOSITORY=s3:https://store.invalid/b \
    sh "$t/backup-state" > /dev/null 2>&1 || true
grep -q . "$t/argv.log" && ! grep -v -- '-o s3.connections=2 --stuck-request-timeout 30s ' "$t/argv.log" | grepq . ||
    fail "not every restic of the nightly backup to S3 was given s3.connections and a short --stuck-request-timeout: $(head -n 3 "$t/argv.log")"
: > "$t/argv.log"
PATH="$t/argv:$PATH" BACKUP_REPOSITORY="$t/repo" quiet tier copy "$k" "$k-n4" "$t/many" || true
! grep -q -- '-o ' "$t/argv.log" || fail "a store in a directory was given a connections option: $(head -n 1 "$t/argv.log")"
if BACKUP_CONNECTIONS=0 quiet tier list "$k" || BACKUP_CONNECTIONS=many quiet tier list "$k"; then
    fail "a BACKUP_CONNECTIONS that is no number of connections was taken"
fi
if BACKUP_STUCK_REQUEST=0s quiet tier list "$k" || BACKUP_STUCK_REQUEST=soon quiet tier list "$k" ||
    env -i PATH="$t/nobody:$PATH" RESTIC_PASSWORD=x BACKUP_REPOSITORY="$t/repo" BACKUP_STUCK_REQUEST=soon sh "$t/backup-state" list >/dev/null 2>&1; then
    fail "a BACKUP_STUCK_REQUEST that is no duration was taken"
fi
echo "check-session-tier: copies, restores, archives and forgets as the reconciler needs; the archive runs nothing a repository names; a lock is waited for within the Job's time, a stale one removed; a read-back restores the copy whole or fails, the next try reads it back only, one with no room on the disk is not started; dependency directories are left out of a cold copy, said in its log, and named where it is restored or archived; a volume with nothing to keep is recorded empty, with no snapshot; read-only directories are archived; what a wake did not put back is kept by each copy after it; a failure says why; restic opens few connections to the store, kept alive, and tries a request stuck on it again on a new connection; Codex's home on the volume is kept whole by a cold copy, and of it the archive keeps its conversations and marks alone"
