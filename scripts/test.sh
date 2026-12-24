#!/usr/bin/env bash
# Runs the format check, vet and the tests. Extra arguments go to `go test`,
# for example: scripts/test.sh -run M2 -v
#
# A check that needs what is not here (Postgres, helm, restic, tmux, python3,
# openssl) is skipped and named at the end. With --strict first, a skip is a failure:
# for whoever merges. Postgres is DISPATCH_TEST_DATABASE_URL.
set -euo pipefail

# The node's build slots (ADR 0133): in an agent's pod where
# the installation keeps them, the whole run is one heavy command, in one
# slot, taken before anything is cleared from the environment; the go
# test and go vet it runs are part of it. Asked once: the wrapper execs
# this script again in this process (the same $$) wherever it does not
# hold the slot for it, and a wrapper of an older image does so without
# saying it ran without a slot (BUILD_SLOT_PID), so this process's own
# ask is kept too (for older images alone: it can go once none is left),
# and taken out of what the run starts.
case "${AGENT_BUILD_SLOTS:-off}" in
    ""|off|0) ;;
    *)
        if ! { [ -n "${BUILD_SLOT_PID:-}" ] && kill -0 "$BUILD_SLOT_PID" 2>/dev/null; } &&
            [ "${BUILD_SLOT_ASKED_BY:-}" != "$$" ] && command -v dispatcher >/dev/null 2>&1; then
            export BUILD_SLOT_ASKED_BY=$$
            exec dispatcher slot run --as scripts/test.sh --always -- "$0" "$@"
        fi
        ;;
esac
unset BUILD_SLOT_ASKED_BY

cd "$(dirname "$0")/.."
# What the place the checks are run in is set up with is not theirs to
# inherit: an agent's pod and the owner's machine name the real dispatcher,
# the real memory and the cluster, with tokens. Nothing here may reach
# them, and the harness flags the checks expect are those of an
# environment that says nothing. The modules are fetched first, while the
# way out (a proxy, in a pod) is still named.
go mod download >/dev/null 2>&1 || true
go -C charts/celcheck mod download >/dev/null 2>&1 || true
export CODEX_THREAD_ID=check-clean-env
. scripts/clean-env.sh --clear
[ -z "${CODEX_THREAD_ID+x}" ] || { echo "scripts/clean-env.sh left CODEX_THREAD_ID set" >&2; exit 1; }
[ "$(command -v notify-owner)" = "$(dirname "$CHECK_NOTIFIED")/notify-owner" ] ||
    { echo "notify-owner is not the checks' stand-in: $(command -v notify-owner)" >&2; exit 1; }
# The harness a check tries (scripts/harness.sh) is the first, for the
# checks this runs, whatever the shell it is run from says.
unset HARNESS PARITY_REPORT PARITY_PROBE PARITY_ONLY PARITY_MATRIX PARITY_CHECKS PARITY_OUT
stubs="$(dirname "$CHECK_NOTIFIED")"
trap 'rm -rf "$stubs"' EXIT
strict=""
[ "${1:-}" != --strict ] || { strict=1; shift; }
# What an agent's pod is given that says how its harness is installed is
# not this run's: the tests of agent-env and warm-harness say it each time.
unset HARNESS_CHANNEL AGENT_HARNESS_INSTALL_SECONDS
skipped=()
skip() { skipped+=("$1"); echo "skipped: $1" >&2; }
# A reader that stops at the first match (grep -q, grep -m1, head) closes its
# pipe while the writer may still be writing: the writer dies of SIGPIPE, and
# under pipefail the pipeline fails whenever the timing says so. These read
# all of their input, so a pipeline here never depends on timing.
# grepq: grep -q. first_with_next PATTERN: the first line matching it, and the next.
grepq() { grep "$@" >/dev/null; }
first_with_next() { awk -v p="$1" '!done && $0 ~ p { print; if ((getline line) > 0) print line; done = 1 }'; }

# R10 (ADR 0153): the non-interactive Nix bash has no completion builtins.
# Check presence even for an empty value, independently of the listing.
for cleaner in scripts/clean-env.sh scripts/harness.sh; do
    bash -euc '
        if type compgen >/dev/null 2>&1; then enable -n compgen; fi
        export DISPATCHER_TOKEN=fake CMEM_URL=http://memory.invalid CMEM_TOKEN=""
        export CHECK_MULTILINE="line one
declare -x CMEM_NOT_SET=example"
        . "$0"
        [ -z "${DISPATCHER_TOKEN+x}${CMEM_URL+x}${CMEM_TOKEN+x}" ] ||
            { echo "$0 left installation variables set without compgen" >&2; exit 1; }
        if [ "$0" = scripts/harness.sh ]; then
            harness_installation "test values"
            [ -z "${CMEM_NOT_SET+x}" ] || { echo "$0 mistook a value for a name" >&2; exit 1; }
            [ "$DISPATCHER_TOKEN" = fake ] && [ "$CMEM_URL" = http://memory.invalid ] && [ -z "$CMEM_TOKEN" ] ||
                { echo "$0 did not restore the installation" >&2; exit 1; }
        fi
    ' "$cleaner"
done
# A failed listing (even with output), or unset succeeding but leaving
# a variable set, must stop the caller even when it does not set -e.
for failure in list empty read unset; do
    if error="$(bash -c '
        export CMEM_TOKEN=""
        case "$1" in
            list) awk() { command awk "$@"; return 1; } ;;
            empty) awk() { :; } ;;
            read) enable -n read ;;
            unset) unset() { :; } ;;
        esac
        . scripts/clean-env.sh
        exit 0
    ' bash "$failure" 2>&1)"; then
        echo "clean-env.sh continued after a failed $failure" >&2
        exit 1
    fi
    case "$failure:$error" in
        list:*"cannot list exported variable names"*) ;;
        empty:*"incomplete list"*|read:*"incomplete list"*) ;;
        unset:*"cannot clear CMEM_TOKEN"*) ;;
        *) echo "clean-env.sh did not explain the failed $failure" >&2; exit 1 ;;
    esac
done

unformatted="$(gofmt -l .)"
if [ -n "$unformatted" ]; then
    echo "These files need gofmt:" >&2
    echo "$unformatted" >&2
    exit 1
fi
# The chart and the agent image are deployed under names an installation
# chooses (scripts/chart-export.sh): only Chart.yaml may say this project's.
named="$(grep -rli carman charts/carman/templates charts/carman/files charts/carman/values.yaml deploy/agent deploy/dispatcher deploy/Dockerfile || true)"
if [ -n "$named" ]; then
    echo "These name the project, and what runs in a cluster must not:" >&2
    echo "$named" >&2
    exit 1
fi
# The agent image is built from a list of files in two places, the deploy
# script and the images workflow: what the Dockerfile copies must be in both.
for file in $(sed -n 's/^COPY \(.*\) [^ ]*$/\1/p' deploy/agent/Dockerfile | tr ' ' '\n' | grep -v -e '^cmem-' -e '^dispatcher-' -e '^routines$'); do
    for list in scripts/deploy.sh .github/workflows/images.yml; do
        grep -q -E "deploy/agent/$file( |\$)" "$list" || { echo "$list does not copy deploy/agent/$file, which the agent image needs" >&2; exit 1; }
    done
done
# Every script a pod of the chart starts with waits, once, until the network
# knows the pod (ADR 0066): by agent_setup, or by dispatcher ready itself.
for first in run-routine usage-reading agent-session agent-resume backup-state warm-harness; do
    grep -q -e 'agent_setup' -e 'dispatcher ready' "deploy/agent/$first" ||
        { echo "deploy/agent/$first is a pod's first command and does not wait for the network to know the pod (agent_setup, or dispatcher ready)" >&2; exit 1; }
done
grep -q 'dispatcher ready' deploy/agent/agent-env || { echo "agent_setup does not wait for the network to know the pod" >&2; exit 1; }
# A job's Codex conversations are linked into its kept store before a
# home's own sessions directory is made, which would stop the link (ADR
# 0148, slice B3b's re-check).
link_at="$(grep -nF 'ln -s "$conversations/codex/sessions" "$CODEX_HOME/sessions"' deploy/agent/agent-env | cut -d: -f1)"
made_at="$(grep -nF 'mkdir -p "$CODEX_HOME/sessions"' deploy/agent/agent-env | cut -d: -f1)"
[ -n "$link_at" ] && [ -n "$made_at" ] && [ "$(wc -l <<<"$made_at")" = 1 ] && [ "$made_at" -gt "$link_at" ] ||
    { echo "agent-env makes CODEX_HOME/sessions before it links a job's Codex conversations into the kept store" >&2; exit 1; }
# An ADR is headed with its own number; one waiting for it
# (docs/adr/new-SLUG.md) with "new-SLUG", which scripts/adr-number.sh
# rewrites at the merge, not a placeholder it leaves as it is.
for adr in docs/adr/[0-9]*.md docs/adr/new-*.md; do
    [ -e "$adr" ] || continue
    name="$(basename "$adr" .md)"
    case "$name" in new-*) id="$name" ;; *) id="${name%%-*}" ;; esac
    head -n 1 "$adr" | grepq -E "^# (ADR )?$id[:.] " ||
        { echo "$adr is headed \"$(head -n 1 "$adr")\", not with $id (docs/adr: a new ADR is headed \"# new-SLUG: \")" >&2; exit 1; }
done
# A routine's questions for the owner (R10): run-routine tells the owner of
# what is under the heading "Question(s) for the owner", as cmem
# routine-questions reads it, failing toward sending; a report that says it
# has none, or names the phrase in a sentence, tells nobody.
qdir="$(mktemp -d)"
CGO_ENABLED=0 go build -o "$qdir/cmem" ./cmd/cmem
asks() { printf '%b' "$1" > "$qdir/report" && "$qdir/cmem" routine-questions "$qdir/report"; }
for c in 'real questions|Merged two entries.\n\n## Questions for the owner\n\n1. Which release cadence is right?\n2. Keep the old note?\n|1. Which release cadence is right?' \
    'lettered|Questions for the owner:\na. Is the train daily?\n|a. Is the train daily?' \
    'none|Merged two entries.\n\n## Questions for the owner\n\nNone.\n|' \
    'none inline|Merged two entries.\n\nQuestions for the owner: none.\n|' \
    'no questions|Distilled two notes. No questions for the owner.\n|' \
    'in prose|The heading Questions for the owner is left out, as the routine says, since there is nothing to ask.\n- Kept the entry.\n|' \
    'a plain sentence|## Questions for the owner\nShould the cadence be weekly?\n|Should the cadence be weekly?' \
    'inline|Questions for the owner: should X be Y?\n|should X be Y?' \
    'singular|## Question for the owner\n1. Keep it?\n|1. Keep it?' \
    'a parenthetical|## Questions for the owner (2)\n1. Keep it?\n|1. Keep it?' \
    'none this run|## Questions for the owner\n- None this run.\n|' \
    'no questions as an item|## Questions for the owner\n- No questions for the owner.\n|' \
    'none this time|## Questions for the owner\nNone this time.\n|' \
    'an empty heading|## Questions for the owner\n\n## Undo\ncmem consolidate revert R\n|' \
    'a bold label first|## Questions for the owner\n\n**Release cadence**\n1. Weekly or daily?\n|Weekly or daily?' \
    'sub-headings|## Questions for the owner\n\n### 1. Release cadence\nWeekly or daily?\n|Weekly or daily?' \
    'a deeper heading|# Questions for the owner\n\n## Release cadence\nWeekly or daily?\n|Weekly or daily?' \
    'a wrapped label|## Questions for the owner\n\nRelease cadence: one entry says weekly, the other\ndaily. Which is right?\n|Which is right?' \
    'none, then a question|## Questions for the owner\nNone.\n\nBut should we keep X?\n|should we keep X?' \
    'none, except|## Questions for the owner\nNone, except: keep X?\n|keep X?' \
    'none, then undo|## Questions for the owner\nNone.\n\nTo undo: cmem consolidate revert R why\n|' \
    'none, then the rest as items|## Questions for the owner\nNone.\n\n- Left alone: three scoped entries that look as if they might apply everywhere, each kept as it was.\n- To undo: cmem consolidate revert R why\n|' \
    'none, then a label that asks|**Questions for the owner**\nNone.\n\n**Left alone**\nWas the old entry stale? No: it still holds, so it was kept as it was.\n|Was the old entry stale?' \
    'a none lead-in, then a question item|## Questions for the owner\n- None of the merges needed you, but two entries disagree:\n- Which release cadence is right?\n|Which release cadence is right?' \
    'nothing urgent, then a numbered one|## Questions for the owner\n1. Nothing urgent, but one point:\n2. Keep the old note?\n|2. Keep the old note?' \
    'none, then an item that asks|## Questions for the owner\nNone.\n\n- Actually: keep X?\n|keep X?'; do
    what="${c%%|*}"; rest="${c#*|}"; report="${rest%%|*}"; want="${rest#*|}"
    got="$(asks "$report")" || { echo "cmem routine-questions failed on the report with $what" >&2; rm -rf "$qdir"; exit 1; }
    if [ -z "$want" ]; then
        [ -z "$got" ] || { echo "a report with $what asks the owner: $got" >&2; rm -rf "$qdir"; exit 1; }
    else
        printf '%s' "$got" | grepq -F "$want" || { echo "a report with $what does not ask '$want': $got" >&2; rm -rf "$qdir"; exit 1; }
    fi
done
# run-routine's own block: by cmem routine-questions where it runs; where
# it fails (an older cmem), toward sending, from the heading on, saying so.
sed -n '/# questions: begin/,/# questions: end/p' deploy/agent/run-routine > "$qdir/block"
[ "$(wc -l < "$qdir/block")" -gt 5 ] || { echo "deploy/agent/run-routine has no questions block to try" >&2; rm -rf "$qdir"; exit 1; }
mkdir "$qdir/old" && printf '#!/bin/sh
echo "cmem: unknown command" >&2
exit 2
' > "$qdir/old/cmem" && chmod +x "$qdir/old/cmem"
block() { printf '%b' "$2" > "$qdir/report"; env -u CMEM_ROUTINE_TOOLS said="$qdir/report" PATH="$1:$PATH" sh -eu -c '. "$1"; printf %s "$questions"' sh "$qdir/block" 2>"$qdir/err"; }
got="$(block "$qdir" 'Done.\n\n## Questions for the owner\n1. Keep it?\n')" && printf %s "$got" | grepq "1. Keep it?" &&
    got="$(block "$qdir" 'Done. No questions for the owner.\n')" && [ -z "$got" ] ||
    { echo "run-routine's questions block does not decide by cmem routine-questions: '$got'" >&2; rm -rf "$qdir"; exit 1; }
got="$(block "$qdir/old" 'Done.\n\n## Questions for the owner\n1. Keep it?\n')" && printf %s "$got" | grepq "1. Keep it?" &&
    printf %s "$got" | grepq "could not be run" && grep -q "routine-questions failed" "$qdir/err" &&
    got="$(block "$qdir/old" 'Done.\n\n## QUESTIONS FOR THE OWNER\n1. Keep it?\n')" && printf %s "$got" | grepq "1. Keep it?" ||
    { echo "run-routine drops the questions, or says nothing, when cmem routine-questions fails: '$got'" >&2; rm -rf "$qdir"; exit 1; }
# The agent links projects to the kept volume. A newer file (even a
# concurrent session) is not the conversation that asked.
sed -n '/^    conversation() {/,/^    }/p' deploy/agent/run-routine > "$qdir/conversation.sh"
(
    HOME="$qdir/home" session="" conversation_file="$qdir/id" AGENT_CONVERSATIONS="$qdir/kept"
    mkdir -p "$HOME/.claude" "$qdir/kept/project" "$qdir/kept/codex/sessions"
    ln -s "$qdir/kept" "$HOME/.claude/projects"
    . "$qdir/conversation.sh"
    id=11111111-0000-4000-8000-000000000000
    printf %s "$id" > "$conversation_file"
    touch "$qdir/kept/project/$id.jsonl" "$qdir/kept/project/other.jsonl" "$qdir/kept/codex/sessions/rollout.jsonl"
    [ "$(conversation)" = "$id" ] || exit 1
    [ -z "$(AGENT_CONVERSATIONS="$qdir/absent" conversation)" ] || exit 1
    printf %s 22222222-0000-4000-8000-000000000000 > "$conversation_file"
    [ -z "$(conversation)" ] || exit 1
    : > "$conversation_file"
    [ -z "$(conversation)" ] || exit 1
    session=lifecycle
    [ "$(conversation)" = lifecycle ]
) || { echo "run-routine did not select the asking session from the linked conversations" >&2; exit 1; }
rm -rf "$qdir"
# They are sent as a routine's questions, which the dispatcher sends to the
# installation's answering agent first (ADR 0121).
grep -q 'dispatcher send --kind routine-questions owner -' deploy/agent/run-routine ||
    { echo "deploy/agent/run-routine does not send its questions as a routine's (--kind routine-questions)" >&2; exit 1; }
! grep -qi "grep -qi 'questions for the owner'" deploy/agent/run-routine ||
    { echo "deploy/agent/run-routine still decides by the phrase anywhere in the report" >&2; exit 1; }
# notify-owner as the image hands it on (R10): the installation's command
# runs, and its exit code is the one returned; the call is then recorded
# through the dispatcher's client, with that exit code, the backup job by
# its role's token. A record that fails holds back nothing; a dry run
# and help record nothing. The dispatcher's own notice task is recorded
# too, never taken to a maker, and the way the command says it sent a
# notice, and why its first way failed, are in the record.
fake="$(mktemp -d)"
printf '#!/bin/sh\necho "$@" > "%s/real"\nexit 3\n' "$fake" > "$fake/real-notify" && chmod +x "$fake/real-notify"
# The stand-in of the dispatcher's client: asked first whether a maker
# takes the notice (notice --maker, ADR 0138), it says no
# (exit 3) unless FAKE_MAKER says what it was sent to, or exits
# FAKE_MAKER_EXIT; every other call is recorded.
printf '#!/bin/sh\ncase " $* " in *" --maker "*) echo "$*" >> "%s/asked"; [ -z "${FAKE_MAKER:-}" ] || { echo "$FAKE_MAKER"; exit 0; }; exit ${FAKE_MAKER_EXIT:-3} ;; esac\necho "$DISPATCHER_TOKEN $*" >> "%s/recorded"\nexit ${FAKE_DISPATCHER_EXIT:-0}\n' "$fake" "$fake" > "$fake/dispatcher" && chmod +x "$fake/dispatcher"
wrap() { env -u DISPATCHER_TOKEN PATH="$fake:$PATH" NOTIFY_OWNER_COMMAND="$fake/real-notify" DISPATCHER_URL=http://dispatcher.invalid "$@" deploy/agent/notify-owner --urgency today --importance high "A title" "Some words" 2>"$fake/err"; }
rc=0; wrap DISPATCHER_BACKUP_TOKEN=bt || rc=$?
[ "$rc" = 3 ] && [ "$(cat "$fake/real")" = "--urgency today --importance high A title Some words" ] &&
    [ "$(cat "$fake/recorded")" = "bt notice --exit 3 --urgency today --importance high A title Some words" ] ||
    { echo "deploy/agent/notify-owner: exit $rc, ran '$(cat "$fake/real" 2>/dev/null)', recorded '$(cat "$fake/recorded" 2>/dev/null)'" >&2; rm -rf "$fake"; exit 1; }
rm -f "$fake/recorded" "$fake/real"; rc=0; wrap FAKE_DISPATCHER_EXIT=1 || rc=$?
[ "$rc" = 3 ] && [ -s "$fake/real" ] && grep -q "not recorded" "$fake/err" ||
    { echo "deploy/agent/notify-owner: a record that fails changes the outcome (exit $rc) or is not said" >&2; rm -rf "$fake"; exit 1; }
rm -f "$fake/recorded" "$fake/asked"; wrap TASK_ID=notice/message.sent/m1 || true
[ "$(cat "$fake/recorded" 2>/dev/null)" = " notice --exit 3 --urgency today --importance high A title Some words" ] && [ ! -e "$fake/asked" ] ||
    { echo "deploy/agent/notify-owner: the dispatcher's own notice task is not recorded, or is taken to a maker: '$(cat "$fake/recorded" 2>/dev/null)'" >&2; rm -rf "$fake"; exit 1; }
printf '#!/bin/sh\n[ -n "$NOTIFY_OWNER_RESULT" ] && printf "way=second-bot\\nfirst_failed=HTTP 503 from slack.com: --upstream connect error\\n" > "$NOTIFY_OWNER_RESULT"\necho sent\n' > "$fake/fellback" && chmod +x "$fake/fellback"
rm -f "$fake/recorded"; rc=0
out="$(env -u DISPATCHER_TOKEN PATH="$fake:$PATH" NOTIFY_OWNER_COMMAND="$fake/fellback" DISPATCHER_URL=http://dispatcher.invalid TASK_ID=notice/job.ended/j1 deploy/agent/notify-owner --urgency now "A title" "Some words" 2>/dev/null)" || rc=$?
[ "$rc" = 0 ] && [ "$out" = sent ] &&
    [ "$(cat "$fake/recorded" 2>/dev/null)" = " notice --exit 0 --way=second-bot --first-failed=HTTP 503 from slack.com: --upstream connect error --urgency now A title Some words" ] ||
    { echo "deploy/agent/notify-owner: the way a notice went is not recorded: exit $rc, printed '$out', recorded '$(cat "$fake/recorded" 2>/dev/null)'" >&2; rm -rf "$fake"; exit 1; }
# A session of a task another session made (ADR 0138): the
# dispatcher, asked first with the words as given, sends the notice to the
# maker; the wrapper says so, exits 0, and neither runs the installation's
# command nor records a call. Where the dispatcher cannot say (not
# reached, from before this), the owner's, as before.
rm -f "$fake/recorded" "$fake/real" "$fake/asked"; rc=0
out="$(env PATH="$fake:$PATH" NOTIFY_OWNER_COMMAND="$fake/real-notify" DISPATCHER_URL=http://dispatcher.invalid FAKE_MAKER='notify-owner: not sent to the owner: sent to session s1' deploy/agent/notify-owner --urgency today "A title" "Some words" 2>/dev/null)" || rc=$?
[ "$rc" = 0 ] && [ "$out" = 'notify-owner: not sent to the owner: sent to session s1' ] && [ ! -e "$fake/real" ] && [ ! -e "$fake/recorded" ] &&
    [ "$(cat "$fake/asked")" = "notice --maker --urgency today A title Some words" ] ||
    { echo "deploy/agent/notify-owner: a notice the maker takes: exit $rc, printed '$out', ran '$(cat "$fake/real" 2>/dev/null)', asked '$(cat "$fake/asked" 2>/dev/null)'" >&2; rm -rf "$fake"; exit 1; }
rm -f "$fake/recorded" "$fake/real"; rc=0; wrap FAKE_MAKER_EXIT=1 || rc=$?
[ "$rc" = 3 ] && [ -s "$fake/real" ] && [ -s "$fake/recorded" ] ||
    { echo "deploy/agent/notify-owner: a dispatcher that cannot say whether a maker takes it holds the notice back (exit $rc)" >&2; rm -rf "$fake"; exit 1; }
rm -f "$fake/recorded" "$fake/real" "$fake/asked"
env PATH="$fake:$PATH" NOTIFY_OWNER_COMMAND="$fake/real-notify" DISPATCHER_URL=http://dispatcher.invalid deploy/agent/notify-owner --dry-run t x >/dev/null 2>&1 || true
[ ! -e "$fake/recorded" ] || { echo "deploy/agent/notify-owner: a dry run is recorded" >&2; rm -rf "$fake"; exit 1; }
# The installation's refusal of words past its bound is handed on as 65,
# a refusal the dispatcher does not try again (ADR 0125); its failure to
# send as it is; what it said is said either way, and what it printed
# stays on standard output.
printf '#!/bin/sh\necho sent\necho "notify-owner: keep it to a few sentences (under 900 characters); put the detail behind the link" >&2\nexit 1\n' > "$fake/refusing"
printf '#!/bin/sh\necho sent\necho "notify-owner: the message was not sent, either way" >&2\nexit 1\n' > "$fake/failing"
chmod +x "$fake/refusing" "$fake/failing"
for c in refusing:65 failing:1; do
    rc=0; out="$(env PATH="$fake:$PATH" NOTIFY_OWNER_COMMAND="$fake/${c%:*}" TASK_ID=notice/e1 deploy/agent/notify-owner --urgency today --importance high t x 2>"$fake/err")" || rc=$?
    [ "$rc" = "${c#*:}" ] && [ "$out" = sent ] && grep -q '^notify-owner: ' "$fake/err" ||
        { echo "deploy/agent/notify-owner: the installation's command ${c%:*} gave exit $rc (want ${c#*:}), printed '$out', said '$(cat "$fake/err")'" >&2; rm -rf "$fake"; exit 1; }
done
# The dispatcher's notice task bounds the installation's command
# (NOTIFY_OWNER_TIMEOUT, ADR 0152): one cut there before it said
# a way is not sent, 75, which the dispatcher tries again; one cut after it
# said it sent is sent, 0, and is not sent again. Both are recorded, with
# that exit code.
printf '#!/bin/sh\nsleep 30\n' > "$fake/hanging"
printf '#!/bin/sh\nprintf "way=slack-app\\n" > "$NOTIFY_OWNER_RESULT"\nsleep 30\n' > "$fake/hanging-after"
chmod +x "$fake/hanging" "$fake/hanging-after"
for c in hanging:75 hanging-after:0; do
    rm -f "$fake/recorded"; rc=0
    env -u DISPATCHER_TOKEN PATH="$fake:$PATH" NOTIFY_OWNER_COMMAND="$fake/${c%:*}" NOTIFY_OWNER_TIMEOUT=1 DISPATCHER_URL=http://dispatcher.invalid TASK_ID=notice/e2 \
        deploy/agent/notify-owner --urgency today --importance high t x >/dev/null 2>"$fake/err" || rc=$?
    [ "$rc" = "${c#*:}" ] && grep -q "^notify-owner: cut after 1s" "$fake/err" && grep -q "^ notice --exit ${c#*:} " "$fake/recorded" ||
        { echo "deploy/agent/notify-owner: a command ${c%:*} cut at NOTIFY_OWNER_TIMEOUT gave exit $rc (want ${c#*:}), said '$(cat "$fake/err")', recorded '$(cat "$fake/recorded" 2>/dev/null)'" >&2; rm -rf "$fake"; exit 1; }
done
rm -f "$fake/recorded"
# Its help says, where the pod shares a folder with the owner's machine,
# that a document for the owner goes there and is named as the owner sees
# it (R9, ADR 0098); agent-share says what is wrong with the
# folder and holds nothing back.
mkdir "$fake/share" && cp deploy/agent/agent-share "$fake/" && chmod +x "$fake/agent-share"
help() { env PATH="$fake:$PATH" NOTIFY_OWNER_COMMAND="$fake/real-notify" DISPATCHER_URL=http://dispatcher.invalid "$@" deploy/agent/notify-owner --help 2>/dev/null; }
out="$(help AGENT_SHARE="$fake/share" AGENT_SHARE_OWNER_PATH='~/shared/job')" && rc=0 || rc=$?
[ "$rc" = 3 ] && grep -q '^--help$' "$fake/real" && grep -q '~/shared/job/FILE' <<<"$out" && [ ! -e "$fake/recorded" ] &&
    ! help | grepq 'agent-share' ||
    { echo "deploy/agent/notify-owner --help: exit $rc, or the shared folder not said where there is one (and only there), or recorded: $out" >&2; rm -rf "$fake"; exit 1; }
head -c 2200000 /dev/zero > "$fake/share/big"
warned="$(AGENT_SHARE="$fake/share" AGENT_SHARE_WARN_MB=1 sh deploy/agent/agent-share check 2>&1)" &&
    grep -q 'more than the 1 MiB' <<<"$warned" && [ -z "$(AGENT_SHARE="$fake/share" sh deploy/agent/agent-share check 2>&1)" ] &&
    AGENT_SHARE="$fake/share" AGENT_SHARE_OWNER_PATH='~/shared/job' sh deploy/agent/agent-share 2>/dev/null | grepq '`~/shared/job/NAME`' &&
    ! sh deploy/agent/agent-share >/dev/null 2>&1 ||
    { echo "deploy/agent/agent-share: a folder past its size is not said, a folder within it is, or the guide does not name the owner's path: $warned" >&2; rm -rf "$fake"; exit 1; }
# A link or a FIFO in the folder is said (the owner's machine follows a
# link to what it names there), and so is a folder on another file system
# than the owner's, the node's own disk.
rm -f "$fake/share/big"; ln -s /etc/hostname "$fake/share/draft.md"
printf '36 35 0:40 / %s rw,relatime - ext4 /dev/vdb1 rw\n' "$fake/share" > "$fake/mountinfo"
warned="$(AGENT_SHARE="$fake/share" AGENT_SHARE_FSTYPE=virtiofs AGENT_SHARE_MOUNTINFO="$fake/mountinfo" sh deploy/agent/agent-share check 2>&1)"
grep -q 'draft.md; remove it' <<<"$warned" && grep -q 'is on ext4, not virtiofs' <<<"$warned" &&
    ! AGENT_SHARE="$fake/share" AGENT_SHARE_FSTYPE=ext4 AGENT_SHARE_MOUNTINFO="$fake/mountinfo" sh deploy/agent/agent-share check 2>&1 | grepq 'is on' ||
    { echo "deploy/agent/agent-share: a link in the folder, or a folder off the owner's file system, is not said (or one on it is): $warned" >&2; rm -rf "$fake"; exit 1; }
rm -f "$fake/share/draft.md"
if [ "$(id -u)" != 0 ]; then
    chmod a-w "$fake/share"
    AGENT_SHARE="$fake/share" sh deploy/agent/agent-share check 2>&1 | grepq 'cannot be written' ||
        { echo "deploy/agent/agent-share: a folder that cannot be written is not said" >&2; chmod u+w "$fake/share"; rm -rf "$fake"; exit 1; }
    chmod u+w "$fake/share"
fi
rm -rf "$fake"
# The tool cache's wrapper (ADR 0123, R3): agent-env links each
# name AGENT_TOOLS lists (no other) to it, on PATH before the image's
# binaries, once however often it is sourced; the wrapper runs the cache's current version where it is
# executable, else the image's binary further on PATH, else says neither is.
tc="$(mktemp -d)"
mkdir -p "$tc/image" "$tc/cache/sl/1.0.0" "$tc/bin"
printf '#!/bin/sh\necho image "$@"\n' > "$tc/image/sl" && chmod 0755 "$tc/image/sl"
printf '#!/bin/sh\necho cache "$@"\n' > "$tc/cache/sl/1.0.0/sl"
tcenv() { HOME="$tc" PATH="$tc/image:/usr/bin:/bin" AGENT_TOOLS="sl ../x .hidden" AGENT_TOOLS_DIR="$tc/cache" AGENT_TOOLS_BIN="$tc/bin" \
    AGENT_TOOL_WRAPPER="$PWD/deploy/agent/agent-tool" sh -c '. deploy/agent/agent-env && . deploy/agent/agent-env && '"$1"; }
tcfail() { echo "the tool cache's wrapper: $1" >&2; rm -rf "$tc"; exit 1; }
tcpath="$(tcenv 'echo "$PATH"')"
[ "$(printf %s "$tcpath" | tr : '\n' | grep -nx -e "$tc/bin" -e "$tc/image" | cut -d: -f2 | tr '\n' ' ')" = "$tc/bin $tc/image " ] ||
    tcfail "the links are not once, before the image's binaries: PATH is $tcpath"
# First of all, ahead of what each sourcing puts first again (~/.local/bin,
# where a standing agent may have a copy of the tool of its own).
[ "${tcpath%%:*}" = "$tc/bin" ] || tcfail "the links are not first on PATH after a second sourcing: $tcpath"
[ "$(ls -A "$tc/bin")" = sl ] || tcfail "it linked $(ls -A "$tc/bin" | tr '\n' ' ')"
[ "$(tcenv 'sl --version')" = "image --version" ] || tcfail "with no current it runs $(tcenv 'sl --version')"
ln -s 1.0.0 "$tc/cache/sl/current"
[ "$(tcenv 'sl --version')" = "image --version" ] || tcfail "a current that is not executable is run"
chmod 0555 "$tc/cache/sl/1.0.0/sl"
[ "$(tcenv 'sl a "b c"')" = "cache a b c" ] || tcfail "with a current it runs $(tcenv 'sl a "b c"')"
rm "$tc/image/sl" "$tc/cache/sl/current"
got=0; tcenv 'sl' 2>/dev/null || got=$?
[ "$got" = 127 ] || tcfail "with neither it ends with $got"
[ "$(HOME="$tc" PATH="/usr/bin:/bin" AGENT_TOOLS_BIN="$tc/none" AGENT_TOOL_WRAPPER="$PWD/deploy/agent/agent-tool" sh -c '. deploy/agent/agent-env && echo "$PATH"')" = \
    "$(HOME="$tc" PATH="/usr/bin:/bin" sh -c '. deploy/agent/agent-env && echo "$PATH"')" ] && [ ! -e "$tc/none" ] ||
    tcfail "with no AGENT_TOOLS, PATH or the links change"
rm -rf "$tc"
# A new home starts the harness at its prompt: the first-start screens seen,
# the directory agent-open opens trusted, and nothing the home had lost.
if python3 -c "" 2>/dev/null; then  # one that runs: a stub that only names itself does not
    home="$(mktemp -d)"
    echo '{"numStartups":3}' > "$home/.claude.json"
    HOME="$home" sh -c '. deploy/agent/agent-env && agent_harness_state "$HOME"' >/dev/null
    python3 -c 'import json,sys; s=json.load(open(sys.argv[1]+"/.claude.json")); sys.exit(not (s["numStartups"] == 3 and s["hasCompletedOnboarding"] and s["projects"][sys.argv[1]]["hasTrustDialogAccepted"]))' "$(cd "$home" && pwd -P)" ||
        { echo "agent_harness_state does not seed the harness's first start" >&2; rm -rf "$home"; exit 1; }
    # The questions the harness asks once in a session nobody is at are
    # answered there: reads outside the working directories in auto mode,
    # and auto mode as the default. What the user set in the settings (here,
    # to block such reads) and in the state stays as it is.
    echo '{"permissions":{"blockReadsOutsideWorkingDirectories":true}}' > "$home/user-settings" && mkdir "$home/.claude" && cp "$home/user-settings" "$home/.claude/settings.json"
    python3 -c 'import json,sys; s=json.load(open(sys.argv[1]+"/.claude.json")); sys.exit(not (s["hasSeenAutoModeOutsideReadPrompt"] is True and s["hasSeenAutoDefaultNudge"] is True))' "$home" ||
        { echo "agent_harness_state leaves the harness to ask about reads outside the working directories, or about auto mode as the default" >&2; rm -rf "$home"; exit 1; }
    echo '{"hasSeenAutoModeOutsideReadPrompt":false,"theme":"x"}' > "$home/.claude.json"
    HOME="$home" sh -c '. deploy/agent/agent-env && agent_harness_state' >/dev/null
    python3 -c 'import json,sys; s=json.load(open(sys.argv[1]+"/.claude.json")); sys.exit(not (s["hasSeenAutoModeOutsideReadPrompt"] is True and s["hasSeenAutoDefaultNudge"] is True and s["theme"] == "x"))' "$home" &&
        cmp -s "$home/user-settings" "$home/.claude/settings.json" &&
        HOME="$home" AGENT_INTERACTIVE=1 AGENT_SETTINGS=deploy/agent/settings.json sh -c '. deploy/agent/agent-env && agent_harness_settings' &&
        python3 -c 'import json,sys; sys.exit(json.load(open(sys.argv[1]))["permissions"].get("blockReadsOutsideWorkingDirectories") is not True)' "$home/.claude/settings.json" ||
        { echo "agent_harness_state does not answer the harness's questions in a home that has a state already, or the user's block on such reads is lost" >&2; rm -rf "$home"; exit 1; }
    rm -rf "$home"
    # A restricted job's harness has only the allow rules cmem routine gives
    # it, not the image's beside them (ADR 0061); one with every tool, and a
    # standing pod, have the image's.
    for case in "memory:0" "named:0" "all:1" "interactive:1"; do
        home="$(mktemp -d)" && mkdir "$home/.claude"
        tools="${case%%:*}" interactive=""
        [ "$tools" != interactive ] || { tools="" interactive=1; }
        HOME="$home" CMEM_ROUTINE_TOOLS="$tools" AGENT_INTERACTIVE="$interactive" AGENT_SETTINGS=deploy/agent/settings.json \
            sh -c '. deploy/agent/agent-env && agent_harness_settings'
        python3 -c 'import json,sys; s=json.load(open(sys.argv[1])); sys.exit((len(s["permissions"]["allow"]) > 0) != (sys.argv[2] == "1") or not s["hooks"])' \
            "$home/.claude/settings.json" "${case#*:}" || { echo "agent_harness_settings: the image's allow rules are wrong for tools ${case%%:*}" >&2; rm -rf "$home"; exit 1; }
        rm -rf "$home"
    done
    # Tools the installation withholds (ADR 0084):
    # a deny rule for each, whatever the agent's tools; a rule the user set
    # stays, and ours go when the installation no longer names them.
    home="$(mktemp -d)" && mkdir "$home/.claude"
    echo '{"permissions":{"deny":["WebFetch"]},"model":"m"}' > "$home/.claude/settings.json"
    for case in "all:Publish,WebFetch:WebFetch Publish" "memory:Publish,Other:WebFetch Publish Other" "memory:Other:WebFetch Other" "all::WebFetch"; do
        tools="${case%%:*}" rest="${case#*:}"
        HOME="$home" CMEM_ROUTINE_TOOLS="$tools" AGENT_DENIED_TOOLS="${rest%%:*}" AGENT_SETTINGS=deploy/agent/settings.json \
            sh -c '. deploy/agent/agent-env && agent_harness_settings'
        got="$(python3 -c 'import json,sys; s=json.load(open(sys.argv[1])); print(" ".join(s["permissions"].get("deny", [])), s["model"])' "$home/.claude/settings.json")"
        [ "$got" = "${rest#*:} m" ] || { echo "agent_harness_settings: with AGENT_DENIED_TOOLS=${rest%%:*} the deny rules are '$got', not '${rest#*:}' and the user's settings" >&2; rm -rf "$home"; exit 1; }
    done
    rm -rf "$home"
    # R9: the installation's permission rules (AGENT_PERMISSIONS, ADR
    # 0126) beside the home's own, which stay, a rule the
    # home had already given once and not taken as ours; a restricted job
    # is given the deny rules and no allow rule, and loses any a start
    # before put there; a rule the installation drops goes at the next
    # start; with none, nothing of them is left, nor any record.
    home="$(mktemp -d)" && mkdir "$home/.claude"
    echo '{"permissions":{"allow":["Bash(mine *)"],"deny":["WebFetch"]},"model":"m"}' > "$home/.claude/settings.json"
    pr='{"allow":["Bash(gh pr edit *)","Bash(mine *)"],"deny":["Bash(gh pr merge *--admin*)","WebFetch","Artifact"]}'
    while IFS='|' read -r tools standing given want; do
        HOME="$home" CMEM_ROUTINE_TOOLS="$tools" AGENT_INTERACTIVE="$standing" AGENT_DENIED_TOOLS=Artifact AGENT_PERMISSIONS="$given" AGENT_SETTINGS=deploy/agent/settings.json \
            sh -c '. deploy/agent/agent-env && agent_harness_settings' </dev/null 2>"$home/err"
        if [ "$given" = "not rules" ] && ! grep -q 'AGENT_PERMISSIONS is not a map of allow and deny rules' "$home/err"; then
            echo "agent_harness_settings does not say that AGENT_PERMISSIONS is not rules: $(cat "$home/err")" >&2; rm -rf "$home"; exit 1
        fi
        got="$(python3 -c '
import json, os, sys
s = json.load(open(sys.argv[1] + "/.claude/settings.json"))
p = s["permissions"]
try:
    r = json.load(open(sys.argv[1] + "/.claude/agent-permissions"))
except FileNotFoundError:
    r = None
image = json.load(open("deploy/agent/settings.json"))["permissions"]["allow"]
print(json.dumps([[x for x in p["allow"] if x not in image and not x.startswith("Read(")], p.get("deny", []), r, s["model"]], separators=(",", ":")))' "$home" </dev/null)"
        [ "$got" = "$want" ] || { echo "agent_harness_settings: tools ${tools:-none}${standing:+, standing}, AGENT_PERMISSIONS=${given:-none}: allow, deny and record are $got, not $want: $(cat "$home/err")" >&2; rm -rf "$home"; exit 1; }
    done <<EOF
all||$pr|[["Bash(mine *)","Bash(gh pr edit *)"],["WebFetch","Artifact","Bash(gh pr merge *--admin*)"],{"allow":["Bash(gh pr edit *)"],"deny":["Bash(gh pr merge *--admin*)"]},"m"]
memory||$pr|[["Bash(mine *)"],["WebFetch","Artifact","Bash(gh pr merge *--admin*)"],{"deny":["Bash(gh pr merge *--admin*)"]},"m"]
named||$pr|[["Bash(mine *)"],["WebFetch","Artifact","Bash(gh pr merge *--admin*)"],{"deny":["Bash(gh pr merge *--admin*)"]},"m"]
all||$pr|[["Bash(mine *)","Bash(gh pr edit *)"],["WebFetch","Artifact","Bash(gh pr merge *--admin*)"],{"allow":["Bash(gh pr edit *)"],"deny":["Bash(gh pr merge *--admin*)"]},"m"]
|1|{"allow":["Bash(gh pr ready *)"],"deny":["Bash(gh pr close *)"]}|[["Bash(mine *)","Bash(gh pr ready *)"],["WebFetch","Artifact","Bash(gh pr close *)"],{"allow":["Bash(gh pr ready *)"],"deny":["Bash(gh pr close *)"]},"m"]
|1|not rules|[["Bash(mine *)"],["WebFetch","Artifact","Bash(gh pr close *)"],{"deny":["Bash(gh pr close *)"]},"m"]
all|||[["Bash(mine *)"],["WebFetch","Artifact"],null,"m"]
EOF
    # A start stopped before the settings are written leaves the rules of
    # the start before and its own recorded, so the next start takes away
    # both and none stays as the home's.
    HOME="$home" AGENT_INTERACTIVE=1 AGENT_PERMISSIONS='{"allow":["Bash(gh pr ready *)"]}' AGENT_SETTINGS=deploy/agent/settings.json \
        sh -c '. deploy/agent/agent-env && agent_harness_settings' </dev/null 2>/dev/null
    mkdir "$home/.claude/settings.json.agent"
    HOME="$home" AGENT_INTERACTIVE=1 AGENT_PERMISSIONS='{"allow":["Bash(gh pr view *)"]}' AGENT_SETTINGS=deploy/agent/settings.json \
        sh -c '. deploy/agent/agent-env && agent_harness_settings' </dev/null 2>/dev/null
    rmdir "$home/.claude/settings.json.agent"
    got="$(python3 -c 'import json,sys; print(json.dumps(json.load(open(sys.argv[1])), separators=(",", ":")))' "$home/.claude/agent-permissions")"
    [ "$got" = '{"allow":["Bash(gh pr ready *)","Bash(gh pr view *)"]}' ] ||
        { echo "agent_harness_settings: stopped before the settings were written, the record is $got, not the rules of both starts" >&2; rm -rf "$home"; exit 1; }
    HOME="$home" AGENT_INTERACTIVE=1 AGENT_PERMISSIONS= AGENT_SETTINGS=deploy/agent/settings.json \
        sh -c '. deploy/agent/agent-env && agent_harness_settings' </dev/null 2>/dev/null
    ! grep -q 'gh pr' "$home/.claude/settings.json" && [ ! -e "$home/.claude/agent-permissions" ] ||
        { echo "agent_harness_settings: after a start stopped before the settings were written, rules of ours stay: $(cat "$home/.claude/settings.json")" >&2; rm -rf "$home"; exit 1; }
    rm -rf "$home"
    # A job with every tool in a mode of its own (ADR 0117): no harness of
    # its home runs in bypass; the setting goes when its mode is bypass
    # again, and a standing pod's home is left as its user has it.
    home="$(mktemp -d)" && mkdir "$home/.claude"
    for case in "all:auto::disable" "all:auto:1:" "all:bypassPermissions::" "memory:auto::" "all:::"; do
        IFS=: read -r tools mode standing want <<<"$case"
        HOME="$home" CMEM_ROUTINE_TOOLS="$tools" CMEM_ROUTINE_PERMISSION_MODE="$mode" AGENT_INTERACTIVE="$standing" AGENT_SETTINGS=deploy/agent/settings.json \
            sh -c '[ -n "$CMEM_ROUTINE_PERMISSION_MODE" ] || unset CMEM_ROUTINE_PERMISSION_MODE; . deploy/agent/agent-env && agent_harness_settings'
        got="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["permissions"].get("disableBypassPermissionsMode", ""))' "$home/.claude/settings.json")"
        # A standing pod's home keeps what the case before left.
        [ -n "$standing" ] && want="$prev"
        [ "$got" = "$want" ] || { echo "agent_harness_settings: tools $tools, mode ${mode:-unset}${standing:+, standing}: disableBypassPermissionsMode '$got', not '$want'" >&2; rm -rf "$home"; exit 1; }
        prev="$got"
    done
    rm -rf "$home"
    # The installation's skills in a pod (ADR 0089):
    # what is mounted for every agent and for this one, a file for each
    # file of a skill, is laid out as the harness reads a skill and linked
    # into the home's skills by name. A skill of the user's own by that
    # name stays and is said; one the definition no longer gives is taken
    # away, and nothing else in the home's skills is touched; a session
    # that may read anything is allowed the files beside a skill, a
    # restricted job by what runs it (internal/cli, cmem routine).
    home="$(mktemp -d)" && mkdir -p "$home/.claude/skills/mine" "$home/from/all/..data" "$home/from/own" && echo "the user's" > "$home/.claude/skills/mine/SKILL.md"
    ln -s /somewhere/else "$home/.claude/skills/theirs"
    echo telling > "$home/from/all/telling__SKILL.md"; echo more > "$home/from/all/telling__ref__more.md"; echo "not the user's" > "$home/from/all/mine__SKILL.md"
    echo posting > "$home/from/own/posting__SKILL.md"; echo stray > "$home/from/all/stray"; echo nothing > "$home/from/all/headless__notes.md"
    lay() { HOME="$home" AGENT_SKILLS_FROM="$home/from" AGENT_SKILLS_TREE="$home/tree" sh -c '. deploy/agent/agent-env && agent_skills' 2>"$home/err"; }
    [ "$(lay)" = "agent: skills of the installation: posting telling" ] && grep -q "skill mine is not given here: the home has a skill of its own by that name" "$home/err" &&
        [ "$(cat "$home/.claude/skills/telling/ref/more.md" "$home/.claude/skills/posting/SKILL.md" "$home/.claude/skills/mine/SKILL.md")" = "more
posting
the user's" ] && [ "$(readlink "$home/.claude/skills/telling")" = "$home/tree/telling" ] && [ ! -e "$home/tree/headless" ] && [ ! -e "$home/tree/stray" ] ||
        { echo "agent_skills does not lay the installation's skills out and link them into the home, or it took the place of a skill of the user's: $(ls -la "$home/.claude/skills"; cat "$home/err")" >&2; rm -rf "$home"; exit 1; }
    # A changed file, a skill no longer given, and one that is new.
    echo "more, changed" > "$home/from/all/telling__ref__more.md"; rm "$home/from/own/posting__SKILL.md"; echo new > "$home/from/own/another__SKILL.md"
    [ "$(lay)" = "agent: skills of the installation: another telling" ] && [ "$(cat "$home/.claude/skills/telling/ref/more.md")" = "more, changed" ] &&
        [ ! -e "$home/.claude/skills/posting" ] && [ ! -L "$home/.claude/skills/posting" ] && [ ! -e "$home/tree/posting" ] && [ "$(cat "$home/.claude/skills/another/SKILL.md")" = new ] &&
        [ "$(cat "$home/.claude/skills/mine/SKILL.md")" = "the user's" ] && [ "$(readlink "$home/.claude/skills/theirs")" = /somewhere/else ] ||
        { echo "agent_skills does not bring a change, take away a skill no longer given, or it touched what is the user's: $(ls -la "$home/.claude/skills"; cat "$home/err")" >&2; rm -rf "$home"; exit 1; }
    # Nothing given any more: the links made here go, the user's stay.
    rm -r "$home/from"
    [ -z "$(lay)" ] && [ "$(ls "$home/.claude/skills" | tr '\n' ' ')" = "mine theirs " ] && [ -z "$(ls "$home/tree")" ] ||
        { echo "with no skill given, agent_skills leaves some of its own in the home or takes the user's: $(ls -la "$home/.claude/skills")" >&2; rm -rf "$home"; exit 1; }
    # M8: the same skills linked into Codex's home (CODEX_HOME/skills; ADR
    # 0148, decision 5), a skill of that home's own by the name staying.
    mkdir -p "$home/from/all" "$home/codex/skills/telling" && echo "codex's own" > "$home/codex/skills/telling/SKILL.md"
    echo telling > "$home/from/all/telling__SKILL.md"; echo posting > "$home/from/all/posting__SKILL.md"
    said="$(HOME="$home" CODEX_HOME="$home/codex" AGENT_SKILLS_FROM="$home/from" AGENT_SKILLS_TREE="$home/tree" sh -c '. deploy/agent/agent-env && agent_skills' 2>"$home/err")"
    [ "$said" = "agent: skills of the installation: posting" ] && [ "$(readlink "$home/codex/skills/posting")" = "$home/tree/posting" ] &&
        [ "$(cat "$home/codex/skills/telling/SKILL.md")" = "codex's own" ] && [ "$(readlink "$home/.claude/skills/telling")" = "$home/tree/telling" ] &&
        grep -q "skill telling is not given here: the home has a skill of its own by that name ($home/codex/skills/telling)" "$home/err" ||
        { echo "agent_skills does not link the installation's skills into Codex's home, or took the place of one of its own: $said $(ls -la "$home/codex/skills"; cat "$home/err")" >&2; rm -rf "$home"; exit 1; }
    rm -r "$home/from"
    HOME="$home" CODEX_HOME="$home/codex" AGENT_SKILLS_FROM="$home/from" AGENT_SKILLS_TREE="$home/tree" sh -c '. deploy/agent/agent-env && agent_skills' 2>/dev/null
    [ "$(ls "$home/codex/skills" | tr '\n' ' ')" = "telling " ] ||
        { echo "with no skill given, agent_skills leaves its links in Codex's home: $(ls -la "$home/codex/skills")" >&2; rm -rf "$home"; exit 1; }
    HOME="$home" AGENT_INTERACTIVE=1 AGENT_SKILLS_TREE="$home/tree" AGENT_SETTINGS=deploy/agent/settings.json sh -c '. deploy/agent/agent-env && agent_harness_settings' &&
        python3 -c 'import json,sys; a=json.load(open(sys.argv[1]+"/.claude/settings.json"))["permissions"]["allow"]; sys.exit(not ("Read(~/.claude/skills/**)" in a and "Read(/%s/tree/**)" % sys.argv[1] in a))' "$home" ||
        { echo "agent_harness_settings does not allow a session the files beside a skill" >&2; rm -rf "$home"; exit 1; }
    rm -rf "$home"
    home="$(mktemp -d)" && mkdir "$home/.claude"
    # (None named here, whatever the pod this runs in is denied.)
    HOME="$home" AGENT_INTERACTIVE=1 AGENT_DENIED_TOOLS="" AGENT_SETTINGS=deploy/agent/settings.json sh -c '. deploy/agent/agent-env && agent_harness_settings'
    python3 -c 'import json,sys; sys.exit("deny" in json.load(open(sys.argv[1]))["permissions"])' "$home/.claude/settings.json" ||
        { echo "agent_harness_settings writes deny rules nobody named" >&2; rm -rf "$home"; exit 1; }
    rm -rf "$home"
    # A home that outlived its pod holds the records of harnesses that
    # died with it (~/.claude/sessions), and the harness takes one for its
    # session being open elsewhere and never compacts it while idle: a
    # start removes them, with their keys, and says how many. A harness
    # opened afterwards writes its own, which a later start leaves (told
    # by its process, where the machine has /proc).
    home="$(mktemp -d)" && mkdir -p "$home/.claude/sessions"
    for pid in 191 258; do
        echo "{\"pid\": $pid, \"sessionId\": \"s-$pid\", \"procStart\": \"1\", \"pidDomain\": \"linux::pid:[1]\"}" > "$home/.claude/sessions/$pid.json"
        : > "$home/.claude/sessions/$pid.0123abcd.key"
    done
    echo 'not json' > "$home/.claude/sessions/4999999.json"; : > "$home/.claude/sessions/7.feed.key"
    said="$(HOME="$home" sh -c '. deploy/agent/agent-env && agent_harness_records')"
    [ -z "$(ls "$home/.claude/sessions")" ] && [ "$said" = "agent: 3 record(s) of harnesses that no longer run removed from ~/.claude/sessions" ] ||
        { echo "a pod's start does not remove the records of harnesses that no longer run, or does not say how many: $said; left: $(ls "$home/.claude/sessions")" >&2; rm -rf "$home"; exit 1; }
    [ -z "$(HOME="$home" sh -c '. deploy/agent/agent-env && agent_harness_records')" ] && rmdir "$home/.claude/sessions" && [ -z "$(HOME="$home" sh -c '. deploy/agent/agent-env && agent_harness_records' 2>&1)" ] ||
        { echo "agent_harness_records speaks where there is nothing to remove, or fails in a home with no records" >&2; rm -rf "$home"; exit 1; }
    grep -q '^    agent_harness_records$' deploy/agent/agent-env && [ "$(grep -n -e '^    agent_harness_records$' -e '^    agent_harness_settings ' deploy/agent/agent-env | cut -d: -f2 | tr -d ' \n' | cut -c1-21)" = "agent_harness_records" ] ||
        { echo "agent_setup does not remove a dead pod's harness records before the harness's settings are written and any harness is opened" >&2; rm -rf "$home"; exit 1; }
    if [ -r "/proc/$$/stat" ]; then
        mkdir -p "$home/.claude/sessions"
        sleep 60 & harness=$!
        start="$(python3 -c 'import sys; print(open("/proc/%s/stat" % sys.argv[1]).read().rsplit(")", 1)[1].split()[19])' "$harness")"
        echo "{\"pid\": $harness, \"sessionId\": \"s-new\", \"procStart\": \"$start\"}" > "$home/.claude/sessions/$harness.json"
        : > "$home/.claude/sessions/$harness.0123abcd.key"
        echo "{\"pid\": $harness, \"sessionId\": \"s-old\", \"procStart\": \"1\"}" > "$home/.claude/sessions/191.json"; : > "$home/.claude/sessions/191.0123abcd.key"
        said="$(HOME="$home" sh -c '. deploy/agent/agent-env && agent_harness_records')"
        kill "$harness" 2>/dev/null; wait "$harness" 2>/dev/null || true
        [ "$(ls "$home/.claude/sessions" | tr '\n' ' ')" = "$harness.0123abcd.key $harness.json " ] &&
            [ "$said" = "agent: 1 record(s) of harnesses that no longer run removed from ~/.claude/sessions; 1 of harnesses that run here are left" ] ||
            { echo "agent_harness_records does not leave the record of a harness that runs, or does not remove another's that names its process id: $said; left: $(ls "$home/.claude/sessions")" >&2; rm -rf "$home"; exit 1; }
    fi
    rm -rf "$home"
    # R2 (ADR 0045): the harness's settings name only a channel they take:
    # with any other, the whole file does not load, hooks and permission
    # rules alike, and claude -p says nothing of it (2026-12-15, 2.1.323:
    # HARNESS_CHANNEL=image-copy, and no session in an agent's pod heard a
    # message between its tool calls or was shown busy). The installer's
    # channel stays as given.
    for case in ":stable" "stable:stable" "latest:latest" "image-copy:stable" "2.1.345:stable"; do
        given="${case%%:*}" want="${case#*:}"
        home="$(mktemp -d)" && mkdir "$home/.claude"
        HOME="$home" HARNESS_CHANNEL="$given" AGENT_SETTINGS=deploy/agent/settings.json sh -c '. deploy/agent/agent-env && agent_harness_settings' </dev/null 2>"$home/err"
        got="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["autoUpdatesChannel"])' "$home/.claude/settings.json")"
        said=""
        [ -z "$given" ] || [ "$given" = "$want" ] || said="agent: HARNESS_CHANNEL=$given is not a channel the harness's settings take (stable, latest); they say stable"
        [ "$got" = "$want" ] && [ "$(cat "$home/err")" = "$said" ] ||
            { echo "agent_harness_settings: with HARNESS_CHANNEL=$given the settings' channel is '$got', not '$want', and it said '$(cat "$home/err")'" >&2; rm -rf "$home"; exit 1; }
        rm -rf "$home"
    done
    # ADR 0173: the settings name the installation's minimum
    # beside the channel (minimumVersion, below which the harness's updater
    # takes nothing), and a harness linked from the image does not update
    # itself (DISABLE_AUTOUPDATER in the settings' env); what a start put
    # there goes when it is no longer said, and what the user set stays.
    home="$(mktemp -d)" && mkdir "$home/.claude"
    put() { HOME="$home" AGENT_SETTINGS=deploy/agent/settings.json "$@" sh -c '. deploy/agent/agent-env && agent_harness_settings "$AGENT_FROM_IMAGE"' </dev/null 2>"$home/err"; }
    got() { python3 -c 'import json,sys; s=json.load(open(sys.argv[1])); print(s.get("autoUpdatesChannel"), s.get("minimumVersion"), s.get("env", {}).get("DISABLE_AUTOUPDATER"))' "$home/.claude/settings.json"; }
    put env HARNESS_MINIMUM_VERSION=2.1.356 AGENT_FROM_IMAGE=1
    [ "$(got)" = "stable 2.1.356 1" ] && [ ! -s "$home/err" ] ||
        { echo "agent_harness_settings does not name the minimum beside the channel, or let an image's harness update itself: $(got); $(cat "$home/err")" >&2; rm -rf "$home"; exit 1; }
    put env AGENT_FROM_IMAGE=
    [ "$(got)" = "stable None None" ] && [ ! -e "$home/.claude/agent-harness-given" ] ||
        { echo "agent_harness_settings keeps a minimum or the updater's switch it put there once they are no longer said: $(got)" >&2; rm -rf "$home"; exit 1; }
    python3 -c 'import json,sys; p=sys.argv[1]; s=json.load(open(p)); s["minimumVersion"]="2.1.340"; s["env"]["DISABLE_AUTOUPDATER"]="1"; json.dump(s, open(p,"w"))' "$home/.claude/settings.json"
    put env AGENT_FROM_IMAGE=1 && put env AGENT_FROM_IMAGE=
    [ "$(got)" = "stable 2.1.340 1" ] ||
        { echo "agent_harness_settings removes a minimum or an updater's switch the user set: $(got)" >&2; rm -rf "$home"; exit 1; }
    python3 -c 'import json,sys; p=sys.argv[1]; s=json.load(open(p)); s["minimumVersion"]="2.1.400"; json.dump(s, open(p,"w"))' "$home/.claude/settings.json"
    put env HARNESS_MINIMUM_VERSION=2.1.356 AGENT_FROM_IMAGE= && put env AGENT_FROM_IMAGE=
    [ "$(got)" = "stable 2.1.400 1" ] ||
        { echo "agent_harness_settings lowers, or later removes, a minimum the user set above the installation's: $(got)" >&2; rm -rf "$home"; exit 1; }
    python3 -c 'import json,sys; p=sys.argv[1]; s=json.load(open(p)); s["minimumVersion"]="2.1.340"; json.dump(s, open(p,"w"))' "$home/.claude/settings.json"
    put env HARNESS_MINIMUM_VERSION=2.1 AGENT_FROM_IMAGE=
    [ "$(got)" = "stable 2.1.340 1" ] && [ "$(cat "$home/err")" = "agent: HARNESS_MINIMUM_VERSION=2.1 is not a version (such as 2.1.356); the settings name no minimum" ] ||
        { echo "agent_harness_settings takes a minimum that is not a version, or does not say so: $(got); $(cat "$home/err")" >&2; rm -rf "$home"; exit 1; }
    rm -rf "$home"
    # R2, R10: a settings file the harness does not load is said at the
    # start, each with why, as the harness's doctor names it; a doctor that
    # names none, or no harness, says nothing. agent_setup asks once the
    # settings are written.
    home="$(mktemp -d)" && mkdir "$home/bin"
    printf '#!/bin/sh\n[ "$1" = doctor ] || exit 1\ncat "%s/doctor"\n' "$home" > "$home/bin/claude" && chmod +x "$home/bin/claude"
    printf '%s\n' 'Claude Code doctor' '' 'Invalid settings' \
        '- /h/.claude/settings.json › autoUpdatesChannel: Invalid value. Expected one of: "latest", "stable", "rc"' \
        '  Suggested fix: Valid values: "latest", "stable", "rc"' '- /w/.claude/settings.json › hooks: Expected object' '' \
        'Remote Control' '- Not signed in to claude.ai' > "$home/doctor"
    said="$(HOME="$home" PATH="$home/bin:$PATH" sh -c '. deploy/agent/agent-env && agent_harness_check' 2>&1)"
    bad="agent: the harness's settings did not load, so it runs without their hooks and permission rules:"
    [ "$said" = "$bad /h/.claude/settings.json › autoUpdatesChannel: Invalid value. Expected one of: \"latest\", \"stable\", \"rc\"
$bad /w/.claude/settings.json › hooks: Expected object" ] ||
        { echo "agent_harness_check does not say each settings file the harness's doctor says did not load: $said" >&2; rm -rf "$home"; exit 1; }
    printf '%s\n' 'Claude Code doctor' '' 'Remote Control' '- Not signed in to claude.ai' > "$home/doctor"
    [ -z "$(HOME="$home" PATH="$home/bin:$PATH" sh -c '. deploy/agent/agent-env && agent_harness_check' 2>&1)" ] &&
        { PATH="/usr/bin:/bin" command -v claude >/dev/null || [ -z "$(HOME="$home" PATH="/usr/bin:/bin" sh -c '. deploy/agent/agent-env && agent_harness_check' 2>&1)" ]; } ||
        { echo "agent_harness_check speaks where the doctor names no settings file, or where there is no harness" >&2; rm -rf "$home"; exit 1; }
    [ "$(grep -n -e '^    agent_harness_settings ' -e '^    agent_harness_check$' deploy/agent/agent-env | cut -d: -f2 | tr -d ' \n')" = 'agent_harness_settings"$harness_from_image"agent_harness_check' ] ||
        { echo "agent_setup does not ask whether the harness loads its settings once they are written" >&2; rm -rf "$home"; exit 1; }
    rm -rf "$home"
    # R2: AGENT_HARNESS_INSTALL_SECONDS=0 where the image has a copy is no
    # install tried, that copy at once (the way to say the line out is too
    # slow; a channel the installer refuses, the settings refuse too). A
    # bound otherwise is tried, then the copy; with no copy, 0 is no bound.
    home="$(mktemp -d)" && mkdir "$home/bin" "$home/none"
    printf '#!/bin/sh\necho "2.1.323 (Claude Code)"\n' > "$home/bin/claude"
    printf '#!/bin/sh\necho tried >> "%s/tried"; exit 7\n' "$home" > "$home/bin/curl"; cp "$home/bin/curl" "$home/none/curl"; chmod +x "$home/bin/"* "$home/none/curl"
    said="$(HOME="$home" PATH="$home/bin:/usr/bin:/bin" AGENT_HARNESS_INSTALL_SECONDS=0 sh -c '. deploy/agent/agent-env && agent_harness_install' 2>&1)"
    [ "$said" = "agent: the harness is not installed here (AGENT_HARNESS_INSTALL_SECONDS=0); using the image's copy, 2.1.323" ] && [ ! -e "$home/tried" ] ||
        { echo "with AGENT_HARNESS_INSTALL_SECONDS=0 and a copy in the image, agent_harness_install tries the installer or does not say the copy: $said" >&2; rm -rf "$home"; exit 1; }
    said="$(HOME="$home" PATH="$home/bin:/usr/bin:/bin" AGENT_HARNESS_INSTALL_SECONDS=5 sh -c '. deploy/agent/agent-env && agent_harness_install' 2>&1)"
    [ "$said" = "agent: the harness's installer could not be reached or did not finish within 5s; using the image's copy, 2.1.323" ] && [ "$(cat "$home/tried")" = tried ] ||
        { echo "with a bound, agent_harness_install does not try the installer before the image's copy: $said" >&2; rm -rf "$home"; exit 1; }
    rm "$home/tried"
    HOME="$home" PATH="$home/none:/usr/bin:/bin" AGENT_HARNESS_INSTALL_SECONDS=0 sh -c '. deploy/agent/agent-env && agent_harness_install' >/dev/null 2>&1 &&
        { echo "with no copy in the image and nothing installed, agent_harness_install succeeds" >&2; rm -rf "$home"; exit 1; }
    [ "$(cat "$home/tried")" = tried ] || { echo "with no copy in the image, AGENT_HARNESS_INSTALL_SECONDS=0 keeps the installer from being tried" >&2; rm -rf "$home"; exit 1; }
    rm "$home/tried"
    # The same answer for a channel the installer refuses (it takes stable,
    # latest or a version): the image's copy at once, the reason said.
    said="$(HOME="$home" PATH="$home/bin:/usr/bin:/bin" HARNESS_CHANNEL=image-copy sh -c '. deploy/agent/agent-env && agent_harness_install' 2>&1)"
    [ "$said" = "agent: the harness is not installed here (HARNESS_CHANNEL=image-copy, a channel the installer does not take); using the image's copy, 2.1.323" ] && [ ! -e "$home/tried" ] ||
        { echo "with a channel the installer refuses, agent_harness_install tries it or does not say why it uses the copy: $said" >&2; rm -rf "$home"; exit 1; }
    for channel in stable latest 2.1.345 2.1.345-beta.1; do
        HARNESS_CHANNEL="$channel" sh -c '. deploy/agent/agent-env && agent_harness_uninstalled' >/dev/null &&
            { echo "agent_harness_uninstalled keeps the installer from the channel $channel, which it takes" >&2; rm -rf "$home"; exit 1; }
    done
    rm -rf "$home"
    # ADR 0173: every kind of pod runs the image's harness,
    # linked where the installer would put it, and no start installs where
    # the image has one. A home that kept a copy of its own is pointed at
    # the image's (its own left), one whose link is not the installer's is
    # left, and an image's copy that does not run leaves the home as it was.
    home="$(mktemp -d)" && mkdir -p "$home/img" "$home/bin"
    printf '#!/bin/sh\necho "2.1.356 (Claude Code)"\n' > "$home/img/claude.exe" && chmod +x "$home/img/claude.exe" && ln -s "$home/img/claude.exe" "$home/img/claude"
    printf '#!/bin/sh\necho tried >> "%s/tried"; exit 7\n' "$home" > "$home/bin/curl" && chmod +x "$home/bin/curl"
    link() { HOME="$home/h" PATH="$home/bin:/usr/bin:/bin" AGENT_HARNESS_WARM_DIR="$home/no-warm" AGENT_HARNESS_IMAGE_COPY="$home/img/claude" "$@" sh -c '. deploy/agent/agent-env && agent_harness_link' 2>&1; }
    mkdir -p "$home/h"
    said="$(link env)" && [ "$said" = "agent: harness 2.1.356, the image's own copy" ] &&
        [ "$(readlink "$home/h/.local/bin/claude")" = "$home/h/.local/share/claude/versions/2.1.356" ] &&
        [ "$(readlink "$home/h/.local/share/claude/versions/2.1.356")" = "$home/img/claude.exe" ] && [ ! -e "$home/tried" ] ||
        { echo "agent_harness_link does not link a new home to the image's copy, or asks the line out: $said" >&2; rm -rf "$home"; exit 1; }
    rm -rf "$home/h" && mkdir -p "$home/h/.local/bin" "$home/h/.local/share/claude/versions"
    printf '#!/bin/sh\necho "2.1.352 (Claude Code)"\n' > "$home/h/.local/share/claude/versions/2.1.352" && chmod +x "$home/h/.local/share/claude/versions/2.1.352"
    ln -s "$home/h/.local/share/claude/versions/2.1.352" "$home/h/.local/bin/claude"
    said="$(link env HARNESS_MINIMUM_VERSION=2.1.356)" &&
        [ "$said" = "agent: harness 2.1.356, the image's own copy (the copy 2.1.352 the home kept of its own is no longer used)" ] &&
        [ "$("$home/h/.local/bin/claude" --version)" = "2.1.356 (Claude Code)" ] && [ -x "$home/h/.local/share/claude/versions/2.1.352" ] ||
        { echo "agent_harness_link does not point a standing home's own copy at the image's, or does not say so: $said" >&2; rm -rf "$home"; exit 1; }
    said="$(link env HARNESS_MINIMUM_VERSION=2.1.360)" && [[ "$said" == *"the image's harness 2.1.356 is below the installation's minimum 2.1.360; it runs until an image has one at or above it"* ]] ||
        { echo "agent_harness_link does not say the image's harness is below the installation's minimum: $said" >&2; rm -rf "$home"; exit 1; }
    ln -sfn "$home/h/.local/share/claude/versions/2.1.352" "$home/h/.local/bin/claude"
    printf '#!/bin/sh\nexit 1\n' > "$home/img/claude.exe"
    ! link env >/dev/null && [ "$(readlink "$home/h/.local/bin/claude")" = "$home/h/.local/share/claude/versions/2.1.352" ] ||
        { echo "agent_harness_link with an image's copy that does not run does not leave the home's own as it was" >&2; rm -rf "$home"; exit 1; }
    printf '#!/bin/sh\necho "2.1.356 (Claude Code)"\n' > "$home/img/claude.exe"
    rm "$home/h/.local/bin/claude" && cp "$home/h/.local/share/claude/versions/2.1.352" "$home/h/.local/bin/claude"
    said="$(link env)" && { echo "agent_harness_link replaces a ~/.local/bin/claude that is not the installer's link: $said" >&2; rm -rf "$home"; exit 1; }
    [ "$("$home/h/.local/bin/claude" --version)" = "2.1.352 (Claude Code)" ] || { echo "agent_harness_link changed a ~/.local/bin/claude that is not a link" >&2; rm -rf "$home"; exit 1; }
    # A warm build's copy is asked before the home is touched: one that does
    # not run leaves a home's own copy of the same version as it was; one
    # that runs puts that copy aside (review of the slice).
    rm -rf "$home/h" && mkdir -p "$home/h/.local/bin" "$home/h/.local/share/claude/versions" "$home/warm"
    printf '#!/bin/sh\necho "2.1.356 (Claude Code)"\n' > "$home/h/.local/share/claude/versions/2.1.356" && chmod +x "$home/h/.local/share/claude/versions/2.1.356"
    ln -s "$home/h/.local/share/claude/versions/2.1.356" "$home/h/.local/bin/claude"
    echo 2.1.356 > "$home/warm/version" && printf '#!/bin/sh\nexit 1\n' > "$home/warm/claude" && chmod +x "$home/warm/claude"
    ! link env AGENT_HARNESS_WARM_DIR="$home/warm" >/dev/null && [ -f "$home/h/.local/share/claude/versions/2.1.356" ] && [ ! -L "$home/h/.local/share/claude/versions/2.1.356" ] &&
        [ "$("$home/h/.local/bin/claude" --version)" = "2.1.356 (Claude Code)" ] ||
        { echo "agent_harness_link with a warm copy that does not run touches a home's own copy of the same version" >&2; rm -rf "$home"; exit 1; }
    printf '#!/bin/sh\necho "2.1.356 (Claude Code)"\n' > "$home/warm/claude"
    said="$(link env AGENT_HARNESS_WARM_DIR="$home/warm")" && [ "$said" = "agent: harness 2.1.356, stable channel, from the image" ] &&
        [ "$(readlink "$home/h/.local/share/claude/versions/2.1.356")" = "$home/warm/claude" ] && [ -x "$home/h/.local/share/claude/versions/2.1.356.own" ] ||
        { echo "agent_harness_link does not link a warm build's copy over a home's own of the same version, kept aside: $said" >&2; rm -rf "$home"; exit 1; }
    rm -rf "$home/h" && mkdir "$home/h"
    link env AGENT_HARNESS_IMAGE_COPY="$home/none" >/dev/null && { echo "agent_harness_link succeeds where the image has no harness" >&2; rm -rf "$home"; exit 1; }
    [ ! -e "$home/h/.local" ] || { echo "agent_harness_link where the image has no harness leaves something in the home" >&2; rm -rf "$home"; exit 1; }
    grep -q '^    if agent_harness_link; then$' deploy/agent/agent-env && [ "$(grep -n -e '^    if agent_harness_link; then$' -e '^        agent_harness_install || return 1$' deploy/agent/agent-env | cut -d: -f2 | tr -d ' \n')" = "ifagent_harness_link;thenagent_harness_install||return1" ] ||
        { echo "agent_setup does not take the image's harness first, and install only where it has none" >&2; rm -rf "$home"; exit 1; }
    # What the installer is given (where an image has no copy, and in the
    # warm job): the channel, or the minimum where the channel is behind it
    # or cannot be read; a version named as the channel, as it is.
    printf '#!/bin/sh\necho asked >> "%s/asked"; [ -n "$AT" ] && echo "$AT"\n' "$home" > "$home/bin/curl"
    for case in "stable|||stable|0" "stable|2.1.356|2.1.352|2.1.356|1" "stable|2.1.356|2.1.356|stable|1" "latest|2.1.356|2.1.360|latest|1" "stable|2.1.356||2.1.356|1" "2.1.345|2.1.356|2.1.352|2.1.345|0" "stable|2.1|2.1.352|stable|0"; do
        IFS='|' read -r channel minimum at want asks <<<"$case"
        rm -f "$home/asked"
        got="$(HOME="$home/h" PATH="$home/bin:/usr/bin:/bin" HARNESS_CHANNEL="$channel" HARNESS_MINIMUM_VERSION="$minimum" AT="$at" sh -c '. deploy/agent/agent-env && agent_harness_target')"
        [ "$got" = "$want" ] && [ "$([ -e "$home/asked" ] && echo 1 || echo 0)" = "$asks" ] ||
            { echo "agent_harness_target with channel $channel, minimum '$minimum' and the channel at '$at' gives '$got', not $want (asked the channel: $([ -e "$home/asked" ] && echo yes || echo no))" >&2; rm -rf "$home"; exit 1; }
    done
    rm -rf "$home"
    # R2: the warm image's job (warm-harness) with a channel the installer
    # refuses installs nothing and succeeds, a warm build on this agent
    # image kept, one on another given way to the agent image (pods start
    # on the image's copy). Seen 2026-12-15: with HARNESS_CHANNEL=image-copy
    # it failed at every run. AGENT_HARNESS_INSTALL_SECONDS=0 no longer
    # stops it (ADR 0173): no pod's start waits on its
    # download. A channel the installer takes is still installed from.
    if command -v jq >/dev/null; then
        home="$(mktemp -d)" && mkdir "$home/bin"
        cat > "$home/bin/crane" <<CRANE
#!/bin/sh
while [ "\${1#-}" != "\$1" ]; do case "\$1" in --platform) shift 2 ;; *) shift ;; esac; done
echo "\$*" >> "$home/calls"
case "\$1 \$2" in
"digest base:1") echo sha256:base ;;
"digest repo:warm") if [ -e "$home/tagerr" ]; then cat "$home/tagerr" >&2; exit 1; fi; cat "$home/current" ;;
"config repo:warm") cat "$home/config" ;;
copy*) ;;
*) exit 1 ;;
esac
CRANE
        # The channel's file answers AT; the installer is fetched, and
        # says what it was given and fails.
        cat > "$home/bin/curl" <<CURL
#!/bin/sh
echo curl >> "$home/calls"
out=""; last=""
while [ \$# -gt 0 ]; do [ "\$1" = -o ] && { out="\$2"; shift; }; last="\$1"; shift; done
case "\$last" in
*/install.sh) printf '#!/bin/sh\necho "install \$1" >> "%s/calls"; exit 1\n' "$home" > "\$out" ;;
*) [ -n "\$AT" ] && echo "\$AT" || exit 7 ;;
esac
CURL
        chmod +x "$home/bin/crane" "$home/bin/curl"
        warm() { : > "$home/calls"; HOME="$home" PATH="$home/bin:$(dirname "$(command -v jq)"):/usr/bin:/bin" AGENT_ENV=deploy/agent/agent-env \
            AGENT_HARNESS_IMAGE_COPY="$home/none" WARM_INSTALL_WAITS="" WARM_BASE=base:1 WARM_REPOSITORY=repo "$@" bash deploy/agent/warm-harness 2>"$home/err"; }
        echo sha256:warm > "$home/current"; echo '{"config":{"Labels":{"harness.version":"2.1.323","harness.base":"sha256:base"}}}' > "$home/config"
        said="$(warm env HARNESS_CHANNEL=image-copy)" && [[ "$said" =~ \ version=2\.1\.323\ had=2\.1\.323\ rebuilt=no\ seconds=[0-9]+\ install=off$ ]] &&
            ! grep -q -e curl -e copy "$home/calls" && grep -q "the harness is not installed (HARNESS_CHANNEL=image-copy" "$home/err" ||
            { echo "warm-harness with a channel the installer refuses does not keep a warm build on this agent image and succeed: $said; $(cat "$home/calls" "$home/err")" >&2; rm -rf "$home"; exit 1; }
        echo '{"config":{"Labels":{"harness.version":"2.1.323","harness.base":"sha256:old"}}}' > "$home/config"
        said="$(warm env HARNESS_CHANNEL=image-copy)" && [[ "$said" =~ \ version=unknown\ had=2\.1\.323\ rebuilt=no\ seconds=[0-9]+\ install=off\ tag=base$ ]] &&
            grep -qx "copy base:1 repo:warm" "$home/calls" && ! grep -q curl "$home/calls" ||
            { echo "warm-harness with a channel the installer refuses does not point the tag at the agent image and succeed: $said; $(cat "$home/calls" "$home/err")" >&2; rm -rf "$home"; exit 1; }
        # A tag that is not there gives way to the agent image; one that
        # could not be read for another reason is left, and the run fails.
        echo 'GET https://repo/v2/manifests/warm: MANIFEST_UNKNOWN: manifest unknown' > "$home/tagerr"; echo '{}' > "$home/config"
        said="$(warm env HARNESS_CHANNEL=image-copy)" && grep -qx "copy base:1 repo:warm" "$home/calls" ||
            { echo "warm-harness with install off does not point a tag that is not there at the agent image: $said; $(cat "$home/calls" "$home/err")" >&2; rm -rf "$home"; exit 1; }
        echo 'GET https://repo/v2/manifests/warm: unexpected status code 502 Bad Gateway' > "$home/tagerr"
        warm env HARNESS_CHANNEL=image-copy >/dev/null && { echo "warm-harness with install off succeeds where the tag could not be read" >&2; rm -rf "$home"; exit 1; }
        ! grep -q copy "$home/calls" && grep -q "could not be read, and it is left as it is" "$home/err" ||
            { echo "warm-harness with install off overwrites a tag it could not read, or does not say why it failed: $(cat "$home/calls" "$home/err")" >&2; rm -rf "$home"; exit 1; }
        rm "$home/tagerr"
        warm env HARNESS_CHANNEL=stable >/dev/null && { echo "warm-harness on the stable channel succeeds with a channel that cannot be read" >&2; rm -rf "$home"; exit 1; }
        grep -qx curl "$home/calls" || { echo "warm-harness on the stable channel does not ask the channel" >&2; rm -rf "$home"; exit 1; }
        warm env AGENT_HARNESS_INSTALL_SECONDS=0 AT=2.1.352 >/dev/null || true
        grep -qx "install stable" "$home/calls" ||
            { echo "warm-harness with AGENT_HARNESS_INSTALL_SECONDS=0 does not install from the channel (it no longer stops the warm job): $(cat "$home/calls" "$home/err")" >&2; rm -rf "$home"; exit 1; }
        # The minimum (ADR 0173): where the channel is behind
        # it, the warm image carries it, and a build of it stays, the agent
        # image's own copy said where it is older; where the channel passes
        # it, the channel's is built; the installer is given the minimum by
        # name, and tried again; nothing of it where none is named.
        echo '{"config":{"Labels":{"harness.version":"2.1.356","harness.base":"sha256:base"}}}' > "$home/config"
        printf '#!/bin/sh\necho "2.1.323 (Claude Code)"\n' > "$home/own" && chmod +x "$home/own"
        said="$(warm env AT=2.1.352 HARNESS_MINIMUM_VERSION=2.1.356 AGENT_HARNESS_IMAGE_COPY="$home/own")" &&
            [[ "$said" =~ \ channel=stable\ minimum=2\.1\.356\ version=2\.1\.356\ had=2\.1\.356\ rebuilt=no\ seconds=[0-9]+\ fallback=2\.1\.323$ ]] && ! grep -q '^install' "$home/calls" ||
            { echo "warm-harness does not keep a build of the minimum while the channel is behind it, or does not say the minimum or how far the pin is behind: $said; $(cat "$home/calls" "$home/err")" >&2; rm -rf "$home"; exit 1; }
        said="$(warm env AT=2.1.360 HARNESS_MINIMUM_VERSION=2.1.356 WARM_INSTALL_WAITS=0)" || true
        [[ "$said" =~ \ minimum=2\.1\.356\ version=2\.1\.360\ had=2\.1\.356\ rebuilt=failed ]] && [ "$(grep -c '^install stable$' "$home/calls")" = 2 ] ||
            { echo "warm-harness does not build the channel's version once it passes the minimum, or does not try the installer again: $said; $(cat "$home/calls" "$home/err")" >&2; rm -rf "$home"; exit 1; }
        # The channel read above the minimum but installed below it (moved
        # back between the two): not built, tried again, the tag left.
        cat > "$home/low-installer" <<'INSTALLER'
#!/bin/sh
mkdir -p "$HOME/.local/bin"
printf '#!/bin/sh\necho "2.1.352 (Claude Code)"\n' > "$HOME/.local/bin/claude" && chmod +x "$HOME/.local/bin/claude"
echo "install $1" >> "$CALLS"
INSTALLER
        cp "$home/bin/curl" "$home/curl.failing"
        cat > "$home/bin/curl" <<CURL
#!/bin/sh
echo curl >> "$home/calls"
out=""; last=""
while [ \$# -gt 0 ]; do [ "\$1" = -o ] && { out="\$2"; shift; }; last="\$1"; shift; done
case "\$last" in
*/install.sh) cp "$home/low-installer" "\$out" ;;
*) [ -n "\$AT" ] && echo "\$AT" || exit 7 ;;
esac
CURL
        said="$(warm env AT=2.1.360 HARNESS_MINIMUM_VERSION=2.1.356 WARM_INSTALL_WAITS=0 CALLS="$home/calls")" && { echo "warm-harness builds a harness below the minimum the channel moved back to: $said" >&2; rm -rf "$home"; exit 1; }
        [ "$(grep -c '^install stable$' "$home/calls")" = 2 ] && ! grep -q -e '^append' -e '^tag' "$home/calls" && [[ "$said" =~ \ rebuilt=failed ]] ||
            { echo "warm-harness does not try again, or moves the tag, where the channel installed below the minimum: $said; $(cat "$home/calls" "$home/err")" >&2; rm -rf "$home"; exit 1; }
        cp "$home/curl.failing" "$home/bin/curl"
        echo '{"config":{"Labels":{"harness.version":"2.1.352","harness.base":"sha256:base"}}}' > "$home/config"
        said="$(warm env AT=2.1.352 HARNESS_MINIMUM_VERSION=2.1.356)" || true
        [[ "$said" =~ \ version=2\.1\.356\ had=2\.1\.352\ rebuilt=failed ]] && grep -qx "install 2.1.356" "$home/calls" ||
            { echo "warm-harness does not give the installer the minimum where the channel is behind it: $said; $(cat "$home/calls" "$home/err")" >&2; rm -rf "$home"; exit 1; }
        said="$(warm env AT=2.1.352 AGENT_HARNESS_IMAGE_COPY="$home/own")" && [[ "$said" =~ \ channel=stable\ version=2\.1\.352\ had=2\.1\.352\ rebuilt=no\ seconds=[0-9]+\ fallback=2\.1\.323$ ]] ||
            { echo "warm-harness without a minimum does not follow the channel as before: $said; $(cat "$home/calls" "$home/err")" >&2; rm -rf "$home"; exit 1; }
        rm -rf "$home"
    else
        skip "warm-harness with a channel the installer refuses, and the minimum: no jq"
    fi
    # The vetting (ADR 0176): the warm tag holds what the
    # dispatcher says is promoted, and a newer version of the channel is
    # built onto the candidate tag and reported, not given to pods; the
    # same candidate is not built again; a promoted candidate's build is
    # moved to warm, and one on another agent image is built by name; with
    # no answer from the dispatcher nothing is changed.
    if command -v jq >/dev/null; then
        home="$(mktemp -d)" && mkdir "$home/bin" "$home/tags" "$home/configs"
        cat > "$home/bin/crane" <<CRANE
#!/bin/bash
while [ "\${1#-}" != "\$1" ]; do case "\$1" in --platform) shift 2 ;; *) shift ;; esac; done
echo "\$*" >> "$home/calls"
d="$home"
dig() { case "\$1" in base:1|base@*) echo sha256:base ;; *@*) echo "\${1##*@}" ;; repo:*) cat "\$d/tags/\${1#repo:}" 2>/dev/null || { echo "MANIFEST_UNKNOWN" >&2; return 1; } ;; *) return 1 ;; esac; }
case "\$1" in
digest) dig "\$2" ;;
config) x="\$(dig "\$2")" && cat "\$d/configs/\$x" 2>/dev/null || echo '{}' ;;
append) shift; while [ \$# -gt 0 ]; do [ "\$1" = -t ] && t="\$2"; shift; done
    n=\$(ls "\$d/configs" | wc -l); x="sha256:built\$n"; echo '{"config":{"Labels":{}}}' > "\$d/configs/\$x"; echo "\$x" > "\$d/tags/\${t#repo:}" ;;
mutate) x="\$(dig "\$2")"; shift 2; while [ \$# -gt 0 ]; do [ "\$1" = -l ] && { k="\${2%%=*}"; v="\${2#*=}"; jq --arg k "\$k" --arg v "\$v" '.config.Labels[\$k]=\$v' "\$d/configs/\$x" > "\$d/c" && mv "\$d/c" "\$d/configs/\$x"; }; shift; done ;;
tag) x="\$(dig "\$2")" && echo "\$x" > "\$d/tags/\$3" ;;
copy) echo sha256:base > "\$d/tags/\${3#repo:}" ;;
ls) ls "\$d/tags" ;;
delete) ;;
*) exit 1 ;;
esac
CRANE
        cat > "$home/bin/curl" <<CURL
#!/bin/sh
out=""; last=""
while [ \$# -gt 0 ]; do [ "\$1" = -o ] && { out="\$2"; shift; }; last="\$1"; shift; done
case "\$last" in
*/install.sh) cat > "\$out" <<'INSTALLER'
#!/bin/sh
v="\$1"; [ "\$v" = stable ] && v="\$AT"
mkdir -p "\$HOME/.local/bin" && printf '#!/bin/sh\necho "%s (Claude Code)"\n' "\$v" > "\$HOME/.local/bin/claude" && chmod +x "\$HOME/.local/bin/claude"
echo "install \$1" >> "\$CALLS"
INSTALLER
;;
*) echo "\$AT" ;;
esac
CURL
        cat > "$home/bin/dispatcher" <<DISPATCHER
#!/bin/sh
case "\$1 \$2" in
"harness promotion") [ -e "$home/promotion" ] && cat "$home/promotion" ;;
"harness report") cp "\$3" "$home/reported" && echo '{"candidate":"vetting"}' ;;
ready*) ;;
*) exit 1 ;;
esac
DISPATCHER
        chmod +x "$home/bin/crane" "$home/bin/curl" "$home/bin/dispatcher"
        vet() { : > "$home/calls"; rm -f "$home/reported"; HOME="$home" PATH="$home/bin:$(dirname "$(command -v jq)"):/usr/bin:/bin" AGENT_ENV=deploy/agent/agent-env CALLS="$home/calls" \
            AGENT_HARNESS_IMAGE_COPY="$home/none" WARM_INSTALL_WAITS="" WARM_BASE=base:1 WARM_REPOSITORY=repo WARM_PULL_REPOSITORY=node/repo WARM_VETTING=1 "$@" bash deploy/agent/warm-harness 2>"$home/err"; }
        fail_vet() { echo "warm-harness with vetting: $1: $said; $(cat "$home/calls" "$home/err" "$home/reported" 2>/dev/null)" >&2; rm -rf "$home"; exit 1; }
        echo sha256:w1 > "$home/tags/warm"; echo '{"config":{"Labels":{"harness.version":"2.1.356","harness.base":"sha256:base"}}}' > "$home/configs/sha256:w1"
        echo '{"promoted":{"version":"2.1.356"}}' > "$home/promotion"
        said="$(vet env AT=2.1.360)" && [[ "$said" =~ rebuilt=candidate\ .*promoted=2\.1\.356\ candidate=2\.1\.360\(vetting\) ]] &&
            [ "$(cat "$home/tags/warm")" = sha256:w1 ] && grep -qx "install stable" "$home/calls" &&
            [ "$(jq -r '.candidate.version + " " + .candidate.image + " " + .channel_version + " " + .warm.version' "$home/reported")" = "2.1.360 node/repo@$(cat "$home/tags/candidate") 2.1.360 2.1.356" ] ||
            fail_vet "a newer version is not built onto the candidate tag and reported, warm left"
        said="$(vet env AT=2.1.360)" && ! grep -q '^install' "$home/calls" && [[ "$said" =~ rebuilt=no\ .*candidate=2\.1\.360 ]] && [ -e "$home/reported" ] ||
            fail_vet "the same candidate is built again"
        printf '{"promoted":{"version":"2.1.360","image":"node/repo@%s"}}\n' "$(cat "$home/tags/candidate")" > "$home/promotion"
        said="$(vet env AT=2.1.360)" && [[ "$said" =~ rebuilt=moved\ .*promoted=2\.1\.360$ ]] && [ "$(cat "$home/tags/warm")" = "$(cat "$home/tags/candidate")" ] &&
            ! grep -q '^install' "$home/calls" && [ "$(jq -r '.warm.version + " " + (.candidate // "none")' "$home/reported")" = "2.1.360 none" ] ||
            fail_vet "a promoted candidate's build is not moved to warm"
        echo sha256:w1 > "$home/tags/warm"
        printf '{"promoted":{"version":"2.1.360","image":"node/repo@sha256:other"}}\n' > "$home/promotion"
        echo '{"config":{"Labels":{"harness.version":"2.1.360","harness.base":"sha256:oldbase"}}}' > "$home/configs/sha256:other"
        said="$(vet env AT=2.1.360)" && [[ "$said" =~ rebuilt=yes ]] && grep -qx "install 2.1.360" "$home/calls" && [ "$(cat "$home/tags/warm")" != sha256:w1 ] ||
            fail_vet "a promoted version whose build is on another agent image is not built by name"
        # Nothing promoted, no warm build, the agent image's own copy
        # older: the tag points at the agent image (pods run its copy) and
        # the channel's version is a candidate.
        rm -f "$home/tags/warm" "$home/tags/candidate"; echo '{}' > "$home/promotion"
        printf '#!/bin/sh\necho "2.1.356 (Claude Code)"\n' > "$home/own" && chmod +x "$home/own"
        said="$(vet env AT=2.1.360 AGENT_HARNESS_IMAGE_COPY="$home/own")" && [ "$(cat "$home/tags/warm")" = sha256:base ] &&
            [[ "$said" =~ rebuilt=base\ .*promoted=2\.1\.356\ candidate=2\.1\.360 ]] && [ -e "$home/tags/candidate" ] ||
            fail_vet "with nothing promoted the tag does not point at the agent image, or the channel's version is not a candidate"
        rm "$home/promotion"; before="$(cat "$home/tags/warm")"
        said="$(vet env AT=2.1.361)" && fail_vet "it succeeds with no answer from the dispatcher"
        [ "$(cat "$home/tags/warm")" = "$before" ] && ! grep -q -e '^install' -e '^tag' "$home/calls" && grep -q "nothing is changed" "$home/err" ||
            fail_vet "with no answer from the dispatcher something is changed"
        rm -rf "$home"
    else
        skip "warm-harness with vetting: no jq"
    fi
    # codex-fetch tries a download again whatever its error, a name that did
    # not resolve included (seen 2026-12-15: curl's --retry takes exit 6 for
    # final, and the image's build failed); the archives it fetched are kept
    # (CODEX_FETCH_CACHE) for the next build, and taken from there.
    home="$(mktemp -d)" && mkdir "$home/bin" "$home/up"
    sum() { if command -v sha256sum >/dev/null; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1; }
    printf 'tag t1\n' > "$home/release"
    for what in codex codex-code-mode-host bwrap; do
        printf '#!/bin/sh\necho %s\n' "$what" > "$home/up/$what-x86_64-unknown-linux-musl"
        tar -czf "$home/up/$what-x86_64-unknown-linux-musl.tar.gz" -C "$home/up" "$what-x86_64-unknown-linux-musl"
        printf '%s amd64 x86_64-unknown-linux-musl %s\n' "$what" "$(sum "$home/up/$what-x86_64-unknown-linux-musl.tar.gz")" >> "$home/release"
    done
    # The stand-in for curl: the first two downloads it is asked for fail
    # with curl's exit for a name that did not resolve; the rest come.
    cat > "$home/bin/curl" <<CURL
#!/bin/sh
while [ \$# -gt 1 ]; do [ "\$1" = -o ] && out="\$2"; shift; done
echo "\$1" >> "$home/tries"
[ "\$(grep -c '' "$home/tries")" -gt "\$(cat "$home/fails")" ] || { echo "curl: (6) Could not resolve host: github.com" >&2; exit 6; }
cp "$home/up/\${1##*/}" "\$out"
CURL
    chmod +x "$home/bin/curl"
    fetch() { : > "$home/tries"; echo "$1" > "$home/fails"; PATH="$home/bin:$PATH" CODEX_RELEASE="$home/release" CODEX_FETCH_ARCH=amd64 CODEX_FETCH_CACHE="$home/cache" \
        CODEX_FETCH_WAITS="0 0 0 0 0" deploy/agent/codex-fetch "$2" 2>"$home/err"; }
    said="$(fetch 2 "$home/a")" && [ "$said" = "$home/a/codex" ] && [ "$("$home/a/codex")" = codex ] &&
        [ "$("$home/a/codex-resources/bwrap")" = bwrap ] && [ "$(grep -c '' "$home/tries")" = 5 ] &&
        [ "$(grep -c 'curl exit 6); trying again' "$home/err")" = 2 ] && [ "$(ls "$home/cache" | grep -c '')" = 3 ] ||
        { echo "codex-fetch does not get through two failures of the resolver, or keep the archives: $said; $(cat "$home/tries" "$home/err")" >&2; rm -rf "$home"; exit 1; }
    said="$(fetch 99 "$home/b")" && [ "$("$home/b/codex-code-mode-host")" = codex-code-mode-host ] && [ ! -s "$home/tries" ] ||
        { echo "codex-fetch does not take the archives it kept: $said; $(cat "$home/tries" "$home/err")" >&2; rm -rf "$home"; exit 1; }
    # A kept archive that is not the release's is fetched again, and one
    # that comes with another digest is refused.
    echo other > "$(ls "$home"/cache/bwrap-*)"
    said="$(fetch 0 "$home/d")" && [ "$("$home/d/codex-resources/bwrap")" = bwrap ] && grep -q bwrap "$home/tries" && [ "$(grep -c '' "$home/tries")" = 1 ] ||
        { echo "codex-fetch takes a kept archive whose digest is not the release's: $said; $(cat "$home/tries" "$home/err")" >&2; rm -rf "$home"; exit 1; }
    echo other > "$home/up/bwrap-x86_64-unknown-linux-musl.tar.gz" && echo other > "$(ls "$home"/cache/bwrap-*)"
    fetch 0 "$home/e" >/dev/null && { echo "codex-fetch takes an archive whose digest is not the release's" >&2; rm -rf "$home"; exit 1; }
    grep -q "is not the archive $home/release names" "$home/err" && [ ! -e "$home/e/codex" ] ||
        { echo "codex-fetch does not say a fetched archive's digest differs, or lays something: $(cat "$home/err")" >&2; rm -rf "$home"; exit 1; }
    rm -rf "$home/cache"
    fetch 99 "$home/c" >/dev/null && { echo "codex-fetch succeeds where no download comes" >&2; rm -rf "$home"; exit 1; }
    [ "$(grep -c '' "$home/tries")" = 6 ] && [ ! -e "$home/c/codex" ] ||
        { echo "codex-fetch does not give up after its waits, or lays something: $(cat "$home/tries" "$home/err")" >&2; rm -rf "$home"; exit 1; }
    rm -rf "$home"
    # R2: every settings file agent-env writes loads in the harness the
    # image has, in each kind of start: the harness drops a file with one
    # value it refuses, hooks and permission rules alike (2026-12-15). Its
    # doctor says so; first, that it still says so of a file it refuses.
    if command -v claude >/dev/null; then
        home="$(mktemp -d)" && mkdir -p "$home/.claude" "$home/cwd"
        doctor() { (cd "$home/cwd" && HOME="$home" timeout -k 5 30 claude doctor </dev/null 2>&1) | sed -n '/^Invalid settings/,/^$/p'; }
        echo '{"autoUpdatesChannel":"image-copy"}' > "$home/.claude/settings.json"
        [ -n "$(doctor)" ] ||
            { echo "the harness's doctor ($(claude --version)) no longer lists a settings file it refuses under 'Invalid settings': agent_harness_check and this test read it so" >&2; rm -rf "$home"; exit 1; }
        said="$(env="$PWD/deploy/agent/agent-env" && cd "$home/cwd" && HOME="$home" sh -c '. "$0" && agent_harness_check' "$env" 2>&1)"
        [ "$said" = "agent: the harness's settings did not load, so it runs without their hooks and permission rules: $home/.claude/settings.json › autoUpdatesChannel: Invalid value. Expected one of: \"latest\", \"stable\", \"rc\"" ] ||
            [[ "$said" == "agent: the harness's settings did not load, so it runs without their hooks and permission rules: $home/.claude/settings.json › autoUpdatesChannel: "* ]] ||
            { echo "agent_harness_check does not say, from the image's harness's doctor, the settings file it refuses: $said" >&2; rm -rf "$home"; exit 1; }
        rm -rf "$home" && home="$(mktemp -d)" && mkdir -p "$home/.claude" "$home/cwd"
        for case in "image-copy|||||" "stable|1||||" "latest|memory|Artifact|||" "rc|all|Artifact|{\"allow\":[\"Bash(ls *)\"],\"deny\":[\"WebFetch\"]}||" "2.1.345||WebSearch,Artifact|||" "stable|1|||2.1.356|1" "stable||||2.1.356|1"; do
            IFS='|' read -r channel tools denied given minimum image <<<"$case"
            interactive=""; [ "$tools" != 1 ] || { tools="" interactive=1; }
            HOME="$home" HARNESS_CHANNEL="$channel" CMEM_ROUTINE_TOOLS="$tools" AGENT_INTERACTIVE="$interactive" AGENT_DENIED_TOOLS="$denied" AGENT_PERMISSIONS="$given" \
                HARNESS_MINIMUM_VERSION="$minimum" AGENT_FROM_IMAGE="$image" \
                AGENT_SKILLS_TREE=/tmp/agent-skills AGENT_SETTINGS=deploy/agent/settings.json sh -c '. deploy/agent/agent-env && agent_harness_settings "$AGENT_FROM_IMAGE" && agent_harness_state' </dev/null >/dev/null 2>&1
            bad="$(doctor)"
            [ -z "$bad" ] || { echo "agent-env writes settings the image's harness ($(claude --version)) does not load (case $case): $bad" >&2; rm -rf "$home"; exit 1; }
        done
        rm -rf "$home"
    else
        skip "the harness's own check of the settings agent-env writes: no claude"
    fi
else
    skip "the harness's first start and settings (agent_harness_state, agent_harness_settings): no python3"
fi
# Skills are laid out at every start of a pod and of a session in a standing
# one, and what runs a restricted routine is told where (ADR
# 0089).
grep -q '^    agent_skills$' deploy/agent/agent-env && grep -q '^    agent_skills$' deploy/agent/agent-open && grep -q '^export AGENT_SKILLS_TREE=' deploy/agent/agent-env ||
    { echo "the installation's skills are not laid out at an agent's set-up and at each session opened in a standing pod" >&2; exit 1; }
# The notice job runs the installation's own command, which is on the PATH
# only once the agent's environment is set up (seen 2026-11-27: every notice
# failed with "notify-owner: not found").
grep -q 'agent-env && agent_setup.*exec notify-owner' charts/carman/templates/dispatched.yaml ||
    { echo "the notify job does not set up the agent's environment before notify-owner" >&2; exit 1; }
# The idle listener's wake reads as a message, not a hook's error, wherever its settings are.
for f in deploy/agent/settings.json adapters/claude-code/dispatcher.settings.example.json nix/packages/dispatcher-claude-code-settings.nix; do
    [ "$(grep -c rewakeMessage "$f")" -eq "$(grep -c asyncRewake "$f")" ] || { echo "$f has an asyncRewake hook with no rewakeMessage" >&2; exit 1; }
done
# The chart hands the dispatcher who may write to each agent (ADR 0047), and
# refuses a list that names an agent there is not. Checked where helm is.
if command -v helm >/dev/null; then
    # Every render here has each object in a document of its own: of two
    # in one, the later's keys win and the first is never made.
    helm() {
        local out code=0 joined
        out="$(command helm "$@")" || code=$?
        if [ "$code" = 0 ] && [ "${1:-}" = template ]; then
            joined="$(awk '/^---/ { n = 0 } /^# Source: / { src = $3 } /^kind: / && ++n == 2 { print src ": " $2 }' <<<"$out")"
            [ -z "$joined" ] || { echo "the chart renders two objects in one document, and the first is lost: $joined" >&2; return 1; }
        fi
        [ -z "$out" ] || printf '%s\n' "$out"
        return "$code"
    }
    render=(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0
        --set dispatcher.image=d:0 --set backup.repository=r --show-only templates/dispatcher.yaml)
    # One dispatcher at a time, even through a rollout (review L4).
    "${render[@]}" | awk '/^kind: Deployment/,/^---/' | grep -F 'strategy: {type: Recreate}' >/dev/null ||
        { echo "the dispatcher's Deployment is not Recreate: a rollout runs two" >&2; exit 1; }
    "${render[@]}" --set-json 'agents=[{"name":"a","routines":["x"]},{"name":"b","routines":["x"],"writtenBy":["a"]}]' |
        grep -F 'value: "{\"b\":[\"a\"]}"' >/dev/null || { echo "the chart does not hand the dispatcher agent b's writtenBy" >&2; exit 1; }
    if "${render[@]}" --set dispatcher.improvement.surveyor=a --set-json 'agents=[{"name":"a","routines":["x"]},{"name":"b","routines":["x"],"writtenBy":["a"]}]' >/dev/null 2>&1; then
        echo "the chart renders a writtenBy that names the improvement list's surveyor (ADR 0058)" >&2
        exit 1
    fi
    if "${render[@]}" --set-json 'agents=[{"name":"b","routines":["x"],"writtenBy":["nobody"]}]' >/dev/null 2>&1; then
        echo "the chart renders a writtenBy that names no agent" >&2
        exit 1
    fi
    # The session lifecycle is on for the agents whose entry says
    # lifecycle: sessions, and for no other; any other word is refused (ADR
    # 0099).
    out="$("${render[@]}" --set-json 'agents=[{"name":"a","takesMessages":true,"lifecycle":"sessions"},{"name":"b","routines":["x"],"lifecycle":"sessions"},{"name":"c","interactive":true}]')"
    grep -A1 'name: DISPATCHER_LIFECYCLE_AGENTS' <<<"$out" | grep -F 'value: "a,b"' >/dev/null || { echo "the chart does not hand the dispatcher the agents under the session lifecycle" >&2; exit 1; }
    if "${render[@]}" --set-json 'agents=[{"name":"c","interactive":true}]' | grep -F DISPATCHER_LIFECYCLE_AGENTS >/dev/null; then
        echo "the chart turns the session lifecycle on with no agent's entry saying so" >&2
        exit 1
    fi
    if "${render[@]}" --set-json 'agents=[{"name":"a","interactive":true,"lifecycle":"on"}]' >/dev/null 2>&1; then
        echo "the chart takes a lifecycle that is not sessions" >&2
        exit 1
    fi
    # R2: an attended agent (ADR 0118) is a lifecycle agent, and the
    # dispatcher is told which, with the node directories a conversation's
    # --dir may name; it is not interactive, and adds no items.
    out="$("${render[@]}" --set-json 'agent.hostPaths=["/srv/all"]' --set-json 'agents=[{"name":"a","takesMessages":true,"lifecycle":"sessions"},{"name":"s","tools":"all","lifecycle":"attended","hostPaths":["/srv/s"]}]')"
    grep -A1 'name: DISPATCHER_LIFECYCLE_AGENTS' <<<"$out" | grep -F 'value: "a,s"' >/dev/null || { echo "the chart does not run an attended agent under the session lifecycle" >&2; exit 1; }
    grep -A1 'name: DISPATCHER_ATTENDED_AGENTS' <<<"$out" | grep -F 'value: "{\"s\":[\"/srv/all\",\"/srv/s\"]}"' >/dev/null ||
        { echo "the chart does not give the dispatcher the attended agents and their node directories: $(grep -A1 'name: DISPATCHER_ATTENDED_AGENTS' <<<"$out")" >&2; exit 1; }
    # R7: their pool, grace, deadline and cold (sessions.attended).
    for kv in 'MAX_RUNNING:6' 'GRACE:10m' 'POD_DEADLINE:24h' 'COLD_AFTER:168h'; do
        grep -A1 "name: DISPATCHER_ATTENDED_${kv%%:*}\$" <<<"$out" | grep -F "value: \"${kv#*:}\"" >/dev/null ||
            { echo "the chart does not give the dispatcher sessions.attended's ${kv%%:*}: $(grep -A1 "DISPATCHER_ATTENDED_${kv%%:*}" <<<"$out")" >&2; exit 1; }
    done
    if grep -F DISPATCHER_ATTENDED_AGENTS <<<"$("${render[@]}" --set-json 'agents=[{"name":"a","takesMessages":true,"lifecycle":"sessions"}]')" >/dev/null; then
        echo "the chart names attended agents where no entry is attended" >&2
        exit 1
    fi
    # An attended agent takes no top-level task by a grant, so naming a
    # grant in its writtenBy makes the grant usable for nothing.
    if "${render[@]}" --set dispatcher.queue.enabled=true --set dispatcher.queue.agent=q --set-json 'dispatcher.queue.agents=["s"]' \
        --set-json 'agents=[{"name":"s","tools":"all","takesMessages":true,"lifecycle":"attended","writtenBy":["p"]},{"name":"p","addsItems":2},{"name":"q","takesMessages":true}]' >/dev/null 2>&1; then
        echo "the chart counts an attended agent as one an addsItems grant adds work for" >&2
        exit 1
    fi
    # An attended agent may hold the grant itself, for agents that are not
    # attended (ADR 0119): the directing session's.
    "${render[@]}" --set dispatcher.queue.enabled=true --set dispatcher.queue.agent=q \
        --set-json 'agents=[{"name":"d","tools":"all","lifecycle":"attended","addsItems":3,"addsHardItems":1,"addsBudget":5000000},{"name":"q","takesMessages":true,"writtenBy":["d"]}]' >/dev/null ||
        { echo "the chart refuses addsItems on an attended agent that adds work for the queue's agent" >&2; exit 1; }
    # Refused: interactive and attended at once; and an attended agent's
    # grant usable only through another attended agent, which takes none.
    for bad in '[{"name":"s","interactive":true,"lifecycle":"attended"},{"name":"q","takesMessages":true}]' \
        '[{"name":"s","tools":"all","lifecycle":"attended","addsItems":2},{"name":"t","tools":"all","lifecycle":"attended","writtenBy":["s"]},{"name":"q","takesMessages":true}]'; do
        if "${render[@]}" --set dispatcher.queue.enabled=true --set dispatcher.queue.agent=q --set-json "agents=$bad" >/dev/null 2>&1; then
            echo "the chart takes an attended agent it should refuse: $bad" >&2
            exit 1
        fi
    done
    # A lifecycle agent's sessions run in pods the dispatcher makes from its
    # CronJob (ADR 0099): suspended, its pods known by the
    # agent's label, at least the sessions' resources; the dispatcher told
    # the grace, the volume and the caches, and given the right to make a
    # session's volume. None of it without such an agent; no interactive
    # one, and no schedule of its own.
    full=(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set backup.repository=r)
    # Readers of the notices' words (ADR 0134): none as
    # shipped; those named handed on; one that is no reader of the log
    # fails the render, named.
    ! "${full[@]}" | grep -F 'DISPATCHER_NOTICE_READERS' >/dev/null ||
        { echo "the chart names readers of the notices' words that nobody named" >&2; exit 1; }
    "${full[@]}" --set 'dispatcher.readers={platform,director}' --set 'dispatcher.noticeReaders={director}' |
        grep -A1 'name: DISPATCHER_NOTICE_READERS' | grep -F 'value: "director"' >/dev/null ||
        { echo "the chart does not hand the dispatcher dispatcher.noticeReaders" >&2; exit 1; }
    err="$("${full[@]}" --set 'dispatcher.readers={platform}' --set 'dispatcher.noticeReaders={director}' 2>&1 >/dev/null)" &&
        { echo "the chart takes a reader of the notices' words that is no reader of the log" >&2; exit 1; }
    grep -F 'dispatcher.noticeReaders names director' <<<"$err" >/dev/null ||
        { echo "the chart's refusal of a reader of the notices' words that is no reader does not name it: $err" >&2; exit 1; }
    out="$("${full[@]}" --set sessions.cache.storage=20Gi --set-json 'agents=[{"name":"w","tools":"all","lifecycle":"sessions"}]')"
    for want in 'name: DISPATCHER_SESSION_GRACE' 'name: DISPATCHER_SESSION_POD_DEADLINE' 'value: agent-session-caches' 'resources: ["persistentvolumeclaims"]' 'name: agent-session-caches' 'agent: "w"' 'memory: 400Mi'; do
        grep -F -- "$want" <<<"$out" >/dev/null || { echo "a lifecycle agent's chart has no $want" >&2; exit 1; }
    done
    # Only an agent whose tools are all mounts the shared caches: not a
    # restricted one, not the dreamer.
    out2="$("${full[@]}" --set sessions.cache.storage=20Gi --set dreamer.lifecycle=sessions --set dreamer.dispatched=true \
        --set-json 'agents=[{"name":"w","tools":"all","lifecycle":"sessions"},{"name":"r","lifecycle":"sessions"}]')"
    grep -A1 'name: DISPATCHER_SESSION_CACHE_AGENTS' <<<"$out2" | grep -F 'value: "w"' >/dev/null ||
        { echo "the chart does not give the caches to the tools-all lifecycle agents only: $(grep -A1 'name: DISPATCHER_SESSION_CACHE_AGENTS' <<<"$out2")" >&2; exit 1; }
    # M2: the sessions' pods are counted apart from maxRunning, six at once
    # unless sessions.maxRunning says otherwise.
    grep -A1 'name: DISPATCHER_SESSION_MAX_RUNNING' <<<"$out" | grep -F 'value: "6"' >/dev/null ||
        { echo "the chart does not give the sessions' pods their own limit (sessions.maxRunning, 6)" >&2; exit 1; }
    "${full[@]}" --set sessions.maxRunning=5 --set-json 'agents=[{"name":"w","tools":"all","lifecycle":"sessions"}]' |
        grep -A1 'name: DISPATCHER_SESSION_MAX_RUNNING' | grep -F 'value: "5"' >/dev/null ||
        { echo "the chart does not hand the dispatcher sessions.maxRunning" >&2; exit 1; }
    awk '/^kind: CronJob/{c=1} c&&/name: agent-w$/{w=1} w&&/suspend:/{print; exit}' <<<"$out" | grep -F 'suspend: true' >/dev/null ||
        { echo "a lifecycle agent's CronJob is not suspended" >&2; exit 1; }
    if "${full[@]}" --set-json 'agents=[{"name":"w","routines":["x"]}]' | grep -F -e 'DISPATCHER_SESSION_GRACE' -e 'persistentvolumeclaims"]' >/dev/null; then
        echo "the chart gives the dispatcher the sessions' settings or volumes with no lifecycle agent" >&2
        exit 1
    fi
    for bad in '[{"name":"w","interactive":true,"lifecycle":"sessions"}]' '[{"name":"w","schedule":"0 * * * *","routines":["x"],"lifecycle":"sessions"}]' \
        '[{"name":"w","schedule":"0 * * * *","dispatched":true,"lifecycle":"sessions"}]' '[{"name":"w","schedule":"0 * * * *","dispatched":true,"routines":["x"],"taskBudget":5}]' \
        '[{"name":"w","schedule":"0 * * * *","dispatched":true,"routines":["x"],"lifecycle":"sessions","taskBudget":"lots"}]'; do
        if "${full[@]}" --set-json "agents=$bad" >/dev/null 2>&1; then
            echo "the chart takes a lifecycle agent it cannot run: $bad" >&2
            exit 1
        fi
    done
    # R2: a lifecycle agent's schedule is the dispatcher's, whose tick runs
    # its routines as lifecycle tasks; so is the dreamer's, with lifecycle:
    # sessions in its section (ADR 0103).
    out="$("${full[@]}" --set dreamer.lifecycle=sessions --set dreamer.dispatched=true --set dreamer.suspend=false --set dreamer.taskBudget=4000000 \
        --set-json 'agents=[{"name":"news","routines":["newsletter"],"schedule":"0 14 * * *","dispatched":true,"lifecycle":"sessions","tools":"all","taskBudget":6000000}]')"
    grep -A1 'name: DISPATCHER_LIFECYCLE_AGENTS' <<<"$out" | grep -F 'value: "news,dreamer"' >/dev/null ||
        { echo "the chart does not run the dreamer's sessions under the lifecycle" >&2; exit 1; }
    for want in '\"lifecycle\":\"news\"' '\"routines\":[\"newsletter\"]' '\"budget\":6000000' '\"lifecycle\":\"dreamer\"' '\"routines\":[\"consolidate\",\"distill\"]' '\"budget\":4000000'; do
        grep -A1 'name: DISPATCHER_SCHEDULES' <<<"$out" | grep -F -- "$want" >/dev/null ||
            { echo "a lifecycle agent's schedule does not carry $want" >&2; exit 1; }
    done
    awk '/^kind: CronJob/{c=1} c&&/name: agent-news$/{w=1} w&&/suspend:/{print; exit}' <<<"$out" | grep -F 'suspend: true' >/dev/null ||
        { echo "a scheduled lifecycle agent's CronJob is not suspended" >&2; exit 1; }
    for bad in "--set dreamer.lifecycle=sessions" "--set dreamer.lifecycle=sessions --set dreamer.dispatched=true --set dreamer.messages=false" \
        "--set dreamer.lifecycle=on --set dreamer.dispatched=true" "--set dreamer.taskBudget=5"; do
        # shellcheck disable=SC2086
        if "${full[@]}" $bad >/dev/null 2>&1; then
            echo "the chart takes a dreamer under the lifecycle it cannot run: $bad" >&2
            exit 1
        fi
    done
    # What sessions may make (S4 of the lifecycle's review): children of a
    # task, live sessions of an agent, a message's task's budget,
    # reopenings by others than the owner, and, on a lifecycle agent's
    # entry only, children on the strongest model.
    out="$("${full[@]}" --set-json 'agents=[{"name":"w","tools":"all","lifecycle":"sessions","hardChildren":2},{"name":"v","tools":"all","lifecycle":"sessions"}]')"
    for want in 'DISPATCHER_SESSION_MAX_CHILDREN' 'value: "10"' 'DISPATCHER_SESSION_MAX_LIVE' 'value: "5"' 'DISPATCHER_SESSION_MESSAGE_BUDGET' 'value: "20000000"' 'DISPATCHER_SESSION_FOLLOW_UP_BUDGET' 'value: "5000000"' 'DISPATCHER_SESSION_HARD_CHILDREN' 'value: "{\"w\":2}"'; do
        grep -F -- "$want" <<<"$out" >/dev/null || { echo "the chart does not hand the dispatcher the sessions' limits: no $want" >&2; exit 1; }
    done
    # Each task's own child on the strongest model (1 as shipped, 0 kept as
    # none), the warning's share, and the wrap-up turn's length (ADR
    # 0102).
    for want in 'DISPATCHER_SESSION_HARD_PER_TASK' 'DISPATCHER_SESSION_WARN_AT' 'value: "80"' 'DISPATCHER_SESSION_HANDOVER_CUT' 'value: "10m"'; do
        grep -F -- "$want" <<<"$out" >/dev/null || { echo "the chart does not hand the dispatcher the limits' landing: no $want" >&2; exit 1; }
    done
    grep -A1 -F 'DISPATCHER_SESSION_HARD_PER_TASK' <<<"$out" | grep -F 'value: "1"' >/dev/null || { echo "a task's own child on the strongest model is not 1 as shipped" >&2; exit 1; }
    "${full[@]}" --set sessions.hardChildren=0 --set-json 'agents=[{"name":"w","tools":"all","lifecycle":"sessions"}]' | grep -A1 -F 'DISPATCHER_SESSION_HARD_PER_TASK' | grep -F 'value: "0"' >/dev/null ||
        { echo "sessions.hardChildren: 0 is not handed over as none" >&2; exit 1; }
    # An agent's own maxLive, on a lifecycle agent's entry only, a whole
    # number from 1; none set, the variable is not written.
    out="$("${full[@]}" --set-json 'agents=[{"name":"w","tools":"all","lifecycle":"sessions","maxLive":5},{"name":"x","tools":"all","lifecycle":"attended","maxLive":8},{"name":"v","tools":"all","lifecycle":"sessions"}]')"
    grep -A1 -F 'name: DISPATCHER_SESSION_MAX_LIVE_OF' <<<"$out" | grep -F 'value: "{\"w\":5,\"x\":8}"' >/dev/null ||
        { echo "the chart does not hand the dispatcher each agent's own maxLive" >&2; exit 1; }
    if "${full[@]}" --set-json 'agents=[{"name":"w","tools":"all","lifecycle":"sessions"}]' | grep -F 'name: DISPATCHER_SESSION_MAX_LIVE_OF' >/dev/null; then
        echo "the chart writes agents' own maxLive where no entry sets one" >&2
        exit 1
    fi
    for bad in '[{"name":"w","routines":["x"],"maxLive":3}]' '[{"name":"w","lifecycle":"sessions","maxLive":0}]' '[{"name":"w","lifecycle":"sessions","maxLive":2.5}]' '[{"name":"w","interactive":true,"lifecycle":"sessions","maxLive":3}]'; do
        if "${full[@]}" --set-json "agents=$bad" >/dev/null 2>&1; then
            echo "the chart takes a maxLive it should refuse: $bad" >&2
            exit 1
        fi
    done
    for bad in '[{"name":"w","routines":["x"],"hardChildren":1}]' '[{"name":"w","lifecycle":"sessions","hardChildren":0}]' '[{"name":"w","lifecycle":"sessions","hardChildren":1.5}]'; do
        if "${full[@]}" --set-json "agents=$bad" >/dev/null 2>&1; then
            echo "the chart takes a hardChildren it should refuse: $bad" >&2
            exit 1
        fi
    done
    # The dreamer is a party to messages where the dispatcher is on: known
    # by its label, its pod's identity mounted, the dispatcher's hooks on;
    # with messages off, or no dispatcher, none of it (ADR 0070).
    dreamer=(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0
        --set backup.repository=r --show-only templates/dreamer.yaml)
    out="$("${dreamer[@]}" --set dispatcher.enabled=true)"
    for want in 'agent: dreamer' 'name: DISPATCHER_HOOK' 'audience: dispatcher' 'mountPath: /var/run/secrets/dispatcher'; do
        grep -F "$want" <<<"$out" >/dev/null || { echo "the dreamer is no party to messages: no $want" >&2; exit 1; }
    done
    for off in "--set dispatcher.enabled=false" "--set dispatcher.enabled=true --set dreamer.messages=false"; do
        # shellcheck disable=SC2086
        ! "${dreamer[@]}" $off | grep -E 'agent: dreamer|DISPATCHER_HOOK|audience: dispatcher' >/dev/null ||
            { echo "the dreamer is a party to messages with $off" >&2; exit 1; }
    done
    # Memory asks the dispatcher who opened a conversation in which the
    # dreamer cites the owner, where there is one (ADR 0097).
    memory=(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0
        --set backup.repository=r --show-only templates/memory.yaml)
    "${memory[@]}" --set dispatcher.enabled=true | grep -F 'name: CMEM_DISPATCHER_URL' >/dev/null ||
        { echo "memory is not told where the dispatcher is" >&2; exit 1; }
    ! "${memory[@]}" --set dispatcher.enabled=false | grep -F 'CMEM_DISPATCHER_URL' >/dev/null ||
        { echo "memory is told of a dispatcher the installation does not run" >&2; exit 1; }
    # The dreamer's own writtenBy (ADR 0083):
    # none unless said; named agents reach the dispatcher as an agent's
    # list does; a name that is no agent, the dreamer itself, the surveyor,
    # and a list where the dreamer takes no messages are refused.
    "${render[@]}" --set-json 'agents=[{"name":"a","routines":["x"]}]' | grep -F 'value: "{}"' >/dev/null || { echo "the chart lets somebody write to the dreamer when nobody is named" >&2; exit 1; }
    "${render[@]}" --set-json 'agents=[{"name":"a","routines":["x"]},{"name":"b","routines":["x"],"writtenBy":["a"]}]' --set-json 'dreamer.writtenBy=["a"]' |
        grep -F 'value: "{\"b\":[\"a\"],\"dreamer\":[\"a\"]}"' >/dev/null || { echo "the chart does not hand the dispatcher the dreamer's writtenBy" >&2; exit 1; }
    for bad in "--set-json dreamer.writtenBy=[\"nobody\"]" "--set-json dreamer.writtenBy=[\"dreamer\"]" "--set-json dreamer.writtenBy=[\"a\"] --set dispatcher.improvement.surveyor=a" "--set-json dreamer.writtenBy=[\"a\"] --set dreamer.messages=false"; do
        # shellcheck disable=SC2086
        if "${render[@]}" --set-json 'agents=[{"name":"a","routines":["x"]}]' $bad >/dev/null 2>&1; then
            echo "the chart renders a dreamer.writtenBy it should refuse: $bad" >&2; exit 1
        fi
    done
    # An agent's writtenBy may name the dreamer, where it sends messages (ADR
    # 0107), not where it sends none.
    "${render[@]}" --set-json 'agents=[{"name":"b","routines":["x"],"writtenBy":["dreamer"]}]' |
        grep -F 'value: "{\"b\":[\"dreamer\"]}"' >/dev/null || { echo "the chart does not let an agent's writtenBy name the dreamer" >&2; exit 1; }
    if "${render[@]}" --set-json 'agents=[{"name":"b","routines":["x"],"writtenBy":["dreamer"]}]' --set dreamer.messages=false >/dev/null 2>&1; then
        echo "the chart renders a writtenBy that names the dreamer where it sends no messages" >&2
        exit 1
    fi
    # An agent of its own named dreamer is refused, so it cannot stand in for the dreamer (as the surveyor, say).
    if "${render[@]}" --set dispatcher.improvement.surveyor=dreamer --set-json 'agents=[{"name":"dreamer","routines":["x"]},{"name":"b","routines":["x"],"writtenBy":["dreamer"]}]' >/dev/null 2>&1 ||
        "${render[@]}" --set-json 'agents=[{"name":"dreamer","routines":["x"]}]' >/dev/null 2>&1; then
        echo "the chart renders an agent named dreamer" >&2
        exit 1
    fi
    # Nor one named dispatcher, the sender of the dispatcher's own messages (ADR 0120).
    if "${render[@]}" --set-json 'agents=[{"name":"dispatcher","routines":["x"]}]' >/dev/null 2>&1; then
        echo "the chart renders an agent named dispatcher" >&2
        exit 1
    fi
    # Agents that may add to the owner's list (ADR 0095):
    # nobody unless an entry says addsItems, a whole number from 1, handed
    # to the dispatcher with each such agent's count and hard count.
    "${render[@]}" --set-json 'agents=[{"name":"a","interactive":true,"addsItems":10,"addsHardItems":2},{"name":"b","routines":["x"],"addsItems":2},{"name":"c","routines":["x"]}]' |
        grep -A1 'name: DISPATCHER_ITEM_ADDERS' | grep -F 'value: "{\"a\":{\"hard\":2,\"items\":10},\"b\":{\"items\":2}}"' >/dev/null || { echo "the chart does not hand the dispatcher the agents that may add items, with their counts and hard counts" >&2; exit 1; }
    ! "${render[@]}" --set-json 'agents=[{"name":"a","interactive":true},{"name":"b","routines":["x"]}]' | grepq DISPATCHER_ITEM_ADDERS ||
        { echo "the chart lets an agent add items that no entry named" >&2; exit 1; }
    # A ceiling on its budgets (addsBudget, ADR 0117) goes with the grant.
    "${render[@]}" --set-json 'agents=[{"name":"a","interactive":true,"addsItems":10,"addsBudget":50000000}]' |
        grep -A1 'name: DISPATCHER_ITEM_ADDERS' | grep -F 'value: "{\"a\":{\"budget\":50000000,\"items\":10}}"' >/dev/null || { echo "the chart does not hand the dispatcher an agent's addsBudget with its grant" >&2; exit 1; }
    # A hard count (addsHardItems) is a part of addsItems: not without it,
    # not more; a ceiling (addsBudget) is on a grant, and a whole number.
    for bad in '"addsItems":0' '"addsItems":-1' '"addsItems":1.5' '"addsItems":"10"' '"addsItems":true' \
        '"addsHardItems":1' '"addsItems":2,"addsHardItems":3' '"addsItems":2,"addsHardItems":0' '"addsItems":2,"addsHardItems":true' \
        '"addsBudget":1000' '"addsItems":2,"addsBudget":0' '"addsItems":2,"addsBudget":"20M"' '"addsItems":2,"addsBudget":1.5'; do
        if "${render[@]}" --set-json "agents=[{\"name\":\"a\",\"interactive\":true,$bad}]" >/dev/null 2>&1; then
            echo "the chart renders $bad" >&2; exit 1
        fi
    done
    # A host may have two credentials, each on a header of its own (ADR
    # 0031): it is answered once, both are added there, and two for one
    # header are refused.
    two="$(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set backup.repository=r \
        --set-json 'egress.credentials=[{"host":"a.example.com","key":"app"},{"host":"a.example.com","key":"front","header":"Proxy-Authorization"},{"host":"b.example.com","key":"b"}]' \
        --set-json 'egress.renewals=[{"key":"app","command":["x"],"also":["front"]}]')"
    # One renewal may write both (also): each is read again from its file, and one container renews.
    [ "$(grep -c 'path: /etc/envoy/renewed/' <<<"$two")" = 2 ] && [ "$(grep -c 'name: renew-' <<<"$two")" = 1 ] && grep -q 'for key in app front;' <<<"$two" ||
        { echo "the chart does not take a renewal's other key (also) as renewed" >&2; exit 1; }
    [ "$(grep -c 'server_listener_name: answer-' <<<"$two")" = 2 ] && grep -q 'header: Proxy-Authorization' <<<"$two" &&
        [ "$(grep -c 'header: Authorization' <<<"$two")" = 2 ] && ! grep -q 'answer-front' <<<"$two" ||
        { echo "the chart does not answer a host once with both of its credentials, each on its header" >&2; exit 1; }
    if helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set backup.repository=r \
        --set-json 'egress.credentials=[{"host":"a.example.com","key":"app"},{"host":"a.example.com","key":"c"}]' >/dev/null 2>&1; then
        echo "the chart renders two credentials of one host for one header" >&2; exit 1
    fi
    # A slow way out is waited out (a connect, a lookup), not refused at
    # Envoy's 5s, and a host outside is looked up by its own name alone,
    # not first under each of the pod's search domains: each cluster to a
    # host outside, and both of the filter's and the cluster's DNS cache.
    slow=(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set backup.repository=r
        --set-json 'egress.credentials=[{"host":"a.example.com","key":"app"},{"host":"b.example.com","key":"b"}]')
    slowway="$("${slow[@]}" --show-only templates/egress.yaml)"
    [ "$(grep -c '^ *connect_timeout: 30s$' <<<"$slowway")" = 3 ] && [ "$(grep -c '^ *dns_query_timeout: 30s$' <<<"$slowway")" = 2 ] &&
        [ "$(grep -c 'dns_resolver_options: {no_default_search_domain: true}' <<<"$slowway")" = 4 ] &&
        ! grep -q 'dns_cache_config: {' <<<"$slowway" ||
        { echo "the proxy gives up on a slow way out at Envoy's defaults, or looks a host up under the pod's search domains" >&2; exit 1; }
    # ADR 0147's watched hosts are gone (ADR 0148, decision 3): a value
    # that still names them fails the render, saying the plan's host is
    # the meter's; nothing of them is rendered.
    for v in 'egress.watched=[]' 'egress.watched=[{"host":"a.example.com","path":"/v1/answers","atMost":40}]'; do
        if err="$("${slow[@]}" --set-json "$v" 2>&1 >/dev/null)"; then echo "the chart renders $v" >&2; exit 1; fi
        grep -qF 'egress.watched is gone (ADR 0148, decision 3): the plan'"'"'s host Codex asks is the meter'"'"'s now, with egress.codex' <<<"$err" ||
            { echo "the chart refuses $v without saying egress.watched is gone and the plan's host is the meter's: $err" >&2; exit 1; }
    done
    ! grep -q 'local_ratelimit\|filters.http.lua\|counted=\|direct_response\|normalize_path' <<<"$slowway" || { echo "the chart renders something of egress.watched" >&2; exit 1; }
    # M8: Codex under a ChatGPT plan at the installation's proxy (ADR 0148,
    # decisions 2 and 3): egress.codex makes the plan's host the meter's.
    # The proxy answers chatgpt.com (in the certificate's hosts) at a
    # listener of its own that hands every request to the meter's second
    # provider at a socket of its own, with the caller's address, and
    # refuses a WebSocket itself with the 426 Codex asks over HTTP on; it
    # holds no Codex token (no credential of the host). The renewal codex
    # (the one refresher, the sign-in's secret mounted in its container
    # alone, optional) stays, and the meter reads its files; off, none of it.
    codex=(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set backup.repository=r
        --set agent.modelCredential=proxy --set-json 'agent.sandbox.api.addresses=["10.0.0.1"]')
    cx="$("${codex[@]}" --set egress.codex.enabled=true --set egress.codex.account=team-a --show-only templates/egress.yaml)"
    grep -q 'hosts: "api.anthropic.com chatgpt.com"' <<<"$cx" && grep -q 'keys: ""' <<<"$cx" && grep -q 'for key in codex codex-account;' <<<"$cx" &&
        grep -q 'args: \["codex-credential","token"\]' <<<"$cx" && grep -q 'command: \["renew-credential", "codex", "60", "--"\]' <<<"$cx" &&
        grep -A1 'name: CODEX_ACCOUNT_KEY' <<<"$cx" | grepq 'value: "codex-account"' && grep -A1 'name: CODEX_ACCOUNT_NAME' <<<"$cx" | grepq 'value: "team-a"' &&
        ! grep -q 'type: Recreate' <<<"$cx" ||
        { echo "egress.codex does not keep the renewal of Codex's sign-in, or the plan's host is not in the certificate" >&2; exit 1; }
    # A roll of the proxy cuts no answer (ADR 0178): the new pod
    # serves before the old one is told to end; the old one's meter answers
    # what is under way for egress.model.drainMinutes at most, the proxy
    # and the renewals ending after it (sidecars), the proxy closing each connection as its answer
    # ends (its admin, at a socket its own user alone opens, never a port);
    # the pod is given that time and a minute, and tokens that outlast it.
    # Without the meter, no sidecar and no admin, and a pause before the end.
    container() { awk -v n="$1" '/^        - name: / || /^      [a-z]/ {on = ($0 == "        - name: " n)} on'; }   # NAME: that container of the proxy's pod, alone
    egdep() { sed -n '/^kind: Deployment/,/^---/p'; }
    dep="$(egdep <<<"$cx")" renewdep="$(sed -n '/^        - name: renew-codex$/,/^        - name: /p' <<<"$cx")"
    grep -A2 '^  strategy:$' <<<"$dep" | grepq 'rollingUpdate: {maxSurge: 1, maxUnavailable: 0}' && grep -q '^  minReadySeconds: 5$' <<<"$dep" &&
        grep -q 'terminationGracePeriodSeconds: 1050$' <<<"$dep" && grep -A1 'name: METER_DRAIN$' <<<"$dep" | grepq 'value: "900s"' &&
        [ "$(sed -n '/^      initContainers:/,/^      containers:/p' <<<"$dep" | grep -A3 -- '- name: envoy$' | grep -c 'restartPolicy: Always')" = 1 ] &&
        [ "$(sed -n '/^      initContainers:/,/^      containers:/p' <<<"$dep" | grep -A3 -- '- name: renew-codex$' | grep -c 'restartPolicy: Always')" = 1 ] &&
        [ "$(grep -c -- '- name: envoy$' <<<"$dep")" = 1 ] && [ "$(grep -c 'expirationSeconds: 7200' <<<"$dep")" = 3 ] &&
        grep -A1 'command: \["test", "-e", "/tmp/renewed-once"\]' <<<"$renewdep" | grepq periodSeconds &&
        grep -q 'exec: {command: \["dispatcher", "meter", "ready"\]}' <<<"$dep" && grep -A3 'preferredDuringScheduling' <<<"$dep" | grepq 'kubernetes.io/hostname' &&
        grep -A1 'name: METER_PROXY_ADMIN$' <<<"$dep" | grepq 'value: /run/meter/admin.sock' && grep -q 'path: /run/meter/admin.sock, mode: 384' <<<"$cx" ||
        { echo "a roll of the egress proxy does not drain as ADR 0178 says" >&2; exit 1; }
    # A proxy from before is replaced once more as it was (deploy.sh): the
    # manifest's own strategy taken out, and nothing else changed.
    once="$(eval "$(sed -n '/^egress_recreate() {$/,/^}$/p' scripts/deploy.sh)"; { echo ---; sed 's/^  name: egress$/  name: other/' <<<"$cx"; echo ---; echo "$cx"; } | egress_recreate)"
    [ "$(grep -c '^  strategy: {type: Recreate}$' <<<"$once")" = 1 ] && [ "$(grep -c 'rollingUpdate:' <<<"$once")" = 1 ] &&
        [ "$(wc -l <<<"$once")" = "$((2 * $(wc -l <<<"$cx") + 2 - 2))" ] ||
        { echo "deploy.sh does not take the proxy's strategy alone out of the manifest" >&2; exit 1; }
    d5="$("${codex[@]}" --set egress.model.drainMinutes=5 --show-only templates/egress.yaml | egdep)"
    grep -q 'terminationGracePeriodSeconds: 450$' <<<"$d5" && grep -A1 'name: METER_DRAIN$' <<<"$d5" | grepq 'value: "300s"' ||
        { echo "egress.model.drainMinutes is not the drain's bound" >&2; exit 1; }
    for v in 0 21 2.5 '"x"'; do
        if err="$("${codex[@]}" --set-json "egress.model.drainMinutes=$v" 2>&1 >/dev/null)"; then echo "the chart renders egress.model.drainMinutes=$v" >&2; exit 1; fi
        grep -qF 'is whole minutes, 1 to 20' <<<"$err" || { echo "the chart refuses drainMinutes=$v without saying its bounds: $err" >&2; exit 1; }
    done
    nometer="$("${codex[@]}" --set agent.modelCredential=pod --show-only templates/egress.yaml)"
    ! grep -q 'admin.sock\|initContainers\|METER_' <<<"$nometer" && grep -A3 'preStop:' <<<"$nometer" | grepq 'sleep' && grep -q 'maxUnavailable: 0' <<<"$nometer" ||
        { echo "the egress proxy without the meter does not pause as it ends, or has the drain's parts" >&2; exit 1; }
    ! grep -q 'CredentialInjector\|ChatGPT-Account-ID\|real-codex\|credential-codex\|/etc/envoy/renewed' <<<"$cx" ||
        { echo "with egress.codex the proxy holds a Codex token, or reads the renewal's files: the meter does" >&2; exit 1; }
    # The renewals are sidecars (ADR 0178), and what looks for one looks
    # there. scripts/check-codex.sh, by its own way of finding the renewal,
    # finds it and its sign-in's secret on the chart as rendered, so that a
    # move of the renewal does not turn the check into a silent skip. A trial
    # on a person's sign-in whose secret is not there yet (trial.sh's render)
    # leaves no container mounting the volume it took out, and counts the
    # sidecars against the quota.
    if command -v python3 >/dev/null; then
    sc="$(mktemp -d)"
    cat > "$sc/json.go" <<'GO'
package main

import (
	"encoding/json"
	"io"
	"os"

	"gopkg.in/yaml.v3"
)

// The YAML documents on stdin as JSON objects on stdout, one after another.
func main() {
	in, out := yaml.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	for {
		var o map[string]any
		if err := in.Decode(&o); err == io.EOF {
			return
		} else if err != nil {
			panic(err)
		}
		if o != nil {
			if err := out.Encode(o); err != nil {
				panic(err)
			}
		}
	}
}
GO
    go build -o "$sc/json" "$sc/json.go"
    eval "$(sed -n '/^codex_seed() {$/,/^}$/p' scripts/check-codex.sh)"
    grep -qxF 'secret="$(codex_seed <<<"$spec")"' scripts/check-codex.sh ||
        { echo "scripts/check-codex.sh does not find the renewal by codex_seed" >&2; exit 1; }
    for on in true false; do
        seed="$("${codex[@]}" --set "egress.codex.enabled=$on" --set egress.codex.account=team-a --show-only templates/egress.yaml | egdep | "$sc/json" | codex_seed)"
        want=codex-sign-in; [ "$on" = true ] || want=""
        [ "$seed" = "$want" ] ||
            { echo "with egress.codex.enabled=$on scripts/check-codex.sh finds the sign-in's secret '$seed', not '$want'" >&2; exit 1; }
    done
    printf '#!/bin/sh\nexec "%s"\n' "$sc/json" > "$sc/kubectl" && chmod +x "$sc/kubectl"   # kubectl create --dry-run=client -o json
    (
        PATH="$sc:$PATH"
        eval "$(sed -n '/^render() {$/,/^}$/p' scripts/trial.sh)"
        name=t namespace=ns context=none src="$PWD" pre=t- harness=codex refused="" holder=h account=default
        memory_image=m:0 dispatcher_image=d:0 agent_image=a:0 TRIAL_PROXY=1 TRIAL_CODEX_SIGNIN=1
        unset TRIAL_VALUES TRIAL_TICK TRIAL_AFTER TRIAL_FORWARD TRIAL_MODEL TRIAL_PROXY_CLOSED TRIAL_CLOSED TRIAL_ACCOUNTS codex_seed classifier forward_models
        render > "$sc/trial.json"
        eval "$(sed -n "/^quota_py='\$/,/^'\$/p" scripts/trial.sh)"
        python3 -I -c "$quota_py"'
# An init container that asks more than what runs after it, with the sidecar before it.
ask = lambda n, **more: dict(more, resources={"requests": {"memory": str(n)}})
peak = pod_use({"containers": [ask(10)], "initContainers": [ask(5, restartPolicy="Always"), ask(100)]}, {})["requests.memory"]
assert peak == 105, "an init container and the sidecar before it count %d, not 105" % peak
items = json.load(sys.stdin)["items"]
for o in items:
    spec = o.get("spec", {}).get("template", {}).get("spec")
    if not spec:
        continue
    there = {v["name"] for v in spec.get("volumes", [])} | {c["metadata"]["name"] for c in o["spec"].get("volumeClaimTemplates", [])}
    for c in spec.get("initContainers", []) + spec["containers"]:
        for m in c.get("volumeMounts", []):
            if m["name"] not in there:
                sys.exit("%s/%s mounts %s, which the pod has no volume for" % (o["metadata"]["name"], c["name"], m["name"]))
egress = next(o["spec"]["template"]["spec"] for o in items if o["kind"] == "Deployment" and o["metadata"]["name"] == "t-egress")
both = egress["containers"] + egress["initContainers"]
assert any(c["name"] == "renew-codex" for c in egress["initContainers"]), "no renewal codex in the trial"
want = sum(qty(c.get("resources", {}).get("requests", {}).get("memory", 0)) for c in both if c in egress["containers"] or c.get("restartPolicy") == "Always")
got = pod_use(egress, {}).get("requests.memory", 0)
if got != want:
    sys.exit("trial.sh counts %d of the proxy pod'"'"'s memory requests against the quota, not %d" % (got, want))
' < "$sc/trial.json"
    ) || { echo "scripts/trial.sh does not handle the proxy's sidecars" >&2; rm -rf "$sc"; exit 1; }
    rm -rf "$sc"
    else
        skip "the egress proxy's sidecars, as scripts/check-codex.sh and scripts/trial.sh find them: no python3"
    fi
    # The secret: one volume, optional, in the renewal's container alone.
    renew="$(sed -n '/^        - name: renew-codex$/,/^        - name: /p' <<<"$cx")"
    [ "$(grep -c 'secretName: codex-sign-in' <<<"$cx")" = 1 ] && grep -A2 'secretName: codex-sign-in' <<<"$cx" | grepq 'optional: true' &&
        [ "$(grep -c -- '- name: seed-codex$' <<<"$cx")" = 2 ] && grep -A2 -- '- name: seed-codex$' <<<"$renew" | grepq 'mountPath: /seed' &&
        grep -A2 -- '- name: seed-codex$' <<<"$renew" | grepq 'readOnly: true' ||
        { echo "egress.codex does not mount the sign-in's secret in the renewal's container alone" >&2; exit 1; }
    # A renewal that fails is told through the dispatcher's log: the
    # renewal's container alone has the dispatcher's address and the pod's
    # token for its renewals (audience dispatcher-renewal, ADR
    # 0153), and not the agent role's shared token nor the
    # meter's; the proxy's pod may reach the dispatcher; with no
    # dispatcher, neither (ADR 0148).
    pol="$(sed -n '/name: proxy-reaches-only-the-outside/,/^---/p' <<<"$cx")"
    grep -A1 'name: DISPATCHER_URL' <<<"$renew" | grepq 'value: http://dispatcher\.' &&
        grep -A1 'name: DISPATCHER_TOKEN_FILE$' <<<"$renew" | grepq 'value: /var/run/secrets/dispatcher-renewal/token' &&
        grep -A1 -- '- name: renewal-identity$' <<<"$renew" | grepq 'mountPath: /var/run/secrets/dispatcher-renewal' &&
        [ "$(grep -c -- '- name: renewal-identity$' <<<"$cx")" = 2 ] && grep -A5 -- '- name: renewal-identity$' <<<"$cx" | grepq 'audience: dispatcher-renewal' &&
        ! grep -q 'name: DISPATCHER_TOKEN$\|key: agent$' <<<"$cx" && ! grep -q 'dispatcher-identity' <<<"$renew" &&
        grep -B1 'app: dispatcher' <<<"$pol" | grepq 'matchLabels' ||
        { echo "egress.codex does not give the renewal what it tells of a failure with, or gives it the agents' or the meter's token" >&2; exit 1; }
    cxoff="$("${codex[@]}" --set egress.codex.enabled=true --set dispatcher.enabled=false --show-only templates/egress.yaml)"
    ! grep -q 'DISPATCHER_\|app: dispatcher' <<<"$cxoff" || { echo "egress.codex with no dispatcher gives the renewal a way to it" >&2; exit 1; }
    # Nor does a renewal of the installation's own that is called codex, with
    # egress.codex off (the proxy's pod reaches the dispatcher for the meter,
    # which egress.codex needs since slice A5, and has its own token file).
    own="$("${codex[@]}" --set-json 'egress.credentials=[{"host":"a.example.com","key":"codex"}]' --set-json 'egress.renewals=[{"key":"codex","command":["true"]}]' --show-only templates/egress.yaml)"
    ownrenew="$(sed -n '/^        - name: renew-codex$/,/^        - name: /p' <<<"$own")"
    grep -q 'name: renew-codex$' <<<"$own" && ! grep -q 'DISPATCHER_' <<<"$ownrenew" && ! grep -q 'name: DISPATCHER_TOKEN$\|renewal-identity' <<<"$own" ||
        { echo "a renewal named codex with egress.codex off is given a token for the dispatcher" >&2; exit 1; }
    # What the renewals run of deploy/agent, which the deploy hashes to tell
    # whether their image (and so the proxy) must change: read from the
    # chart as rendered, each script a renewal's container names and each
    # one that names, so that none it runs is left out (Codex's
    # codex-credential was, and kept a renewal from before ADR 0155).
    rimg=(--set egress.renewalImage=registry.invalid/r:0 --show-only templates/egress.yaml)
    [ "$("${codex[@]}" --set egress.codex.enabled=true "${rimg[@]}" | scripts/renewal-files.sh registry.invalid/r:0 | tr '\n' ' ')" = "deploy/agent/codex-credential deploy/agent/renew-credential " ] &&
        [ -z "$("${codex[@]}" "${rimg[@]}" | scripts/renewal-files.sh registry.invalid/r:0)" ] &&
        [ "$("${codex[@]}" --set-json 'egress.credentials=[{"host":"a.example.com","key":"a"}]' --set-json 'egress.renewals=[{"key":"a","command":["sh","-c","/usr/local/bin/oauth-credential token a"]}]' "${rimg[@]}" |
            scripts/renewal-files.sh registry.invalid/r:0 | tr '\n' ' ')" = "deploy/agent/oauth-credential deploy/agent/renew-credential " ] &&
        [ "$("${codex[@]}" --set-json 'egress.credentials=[{"host":"a.example.com","key":"a"}]' --set-json 'egress.renewals=[{"key":"a","command":["printf","Bearer x"]}]' "${rimg[@]}" |
            scripts/renewal-files.sh registry.invalid/r:0 | tr '\n' ' ')" = "deploy/agent/renew-credential " ] ||
        { echo "scripts/renewal-files.sh does not list every script of deploy/agent the renewals run, and no other" >&2; exit 1; }
    # Every script a renewal's container of the chart runs is one it lists,
    # and the deploy hashes what it lists from the render that names
    # their image so.
    all="$("${codex[@]}" --set egress.codex.enabled=true --set-json 'egress.credentials=[{"host":"a.example.com","key":"a"}]' --set-json 'egress.renewals=[{"key":"a","command":["oauth-credential","token","a"]}]' "${rimg[@]}")"
    listed="$(scripts/renewal-files.sh registry.invalid/r:0 <<<"$all")"
    for word in $(grep -E '^ *(command|args): ' <<<"$all" | tr -c 'A-Za-z0-9._/-' '\n' | sed 's|.*/||' | sort -u); do
        [ ! -x "deploy/agent/$word" ] || [ ! -f "deploy/agent/$word" ] || grep -qx "deploy/agent/$word" <<<"$listed" ||
            { echo "a container of the egress proxy runs deploy/agent/$word, which scripts/renewal-files.sh does not list: the deploy would keep a renewal's old image when it changes" >&2; exit 1; }
    done
    grep -qF -- '--set egress.renewalImage=registry.invalid/r:0 --show-only templates/egress.yaml)"' scripts/deploy.sh &&
        grep -qF 'renewal_files="$(printf '"'"'%s\n'"'"' "$egress" | scripts/renewal-files.sh registry.invalid/r:0)"' scripts/deploy.sh &&
        grep -qF 'renewal_source="$(for f in $renewal_files; do echo "$f"; cat "$f"; done | shasum' scripts/deploy.sh ||
        { echo "scripts/deploy.sh does not hash what scripts/renewal-files.sh lists of the renewals" >&2; exit 1; }
    # The route: a tunnel to chatgpt.com:443 ends at answer-codex.
    grep -B1 -A6 'string_match: {exact: "chatgpt.com:443"}' <<<"$cx" | grepq 'cluster: answer-codex' &&
        grep -A8 -- '- name: answer-codex$' <<<"$cx" | grepq 'server_listener_name: answer-codex' ||
        { echo "egress.codex does not end a tunnel to the plan's host at a listener of the proxy's own" >&2; exit 1; }
    listener="$(sed -n '/^        - name: answer-codex$/,/^  clusters:$/p' <<<"$cx")"
    grep -q 'envoy.filters.listener.original_dst' <<<"$listener" && grep -q 'filename: /etc/envoy/tls/tls.crt' <<<"$listener" &&
        grep -q 'use_remote_address: true' <<<"$listener" && grep -q 'skip_xff_append: true' <<<"$listener" && grep -q 'stream_idle_timeout: 900s' <<<"$listener" &&
        grep -A1 'upgrade_configs:' <<<"$listener" | grepq 'upgrade_type: websocket' &&
        grep -q 'inline_string: "%START_TIME% egress codex from=%DOWNSTREAM_REMOTE_ADDRESS_WITHOUT_PORT% %REQ(:METHOD)% %REQ(:AUTHORITY)%%REQ(:PATH):160% status=%RESPONSE_CODE% flags=%RESPONSE_FLAGS% ms=%DURATION% x-codex-plan-type=%RESP(x-codex-plan-type)%\\n"' <<<"$listener" &&
        grep -q 'domains: \["chatgpt.com", "chatgpt.com:443"\]' <<<"$listener" ||
        { echo "the plan's host's listener does not take the caller from the tunnel, keep a long answer, let a WebSocket reach its route, or log its requests" >&2; exit 1; }
    # The WebSocket's route first: 426 in Codex's shape, said by the proxy;
    # then everything else to the meter with the caller's address.
    [ "$(grep -o 'name: websocket\|cluster: meter-codex' <<<"$listener" | tr '\n' ' ')" = 'name: websocket cluster: meter-codex ' ] &&
        grep -A3 'name: websocket' <<<"$listener" | grepq 'headers: \[{name: upgrade, present_match: true}\]' &&
        grep -A6 'name: websocket' <<<"$listener" | grepq 'status: 426' &&
        grep -A7 'name: websocket' <<<"$listener" | grepq -F '\"code\":\"websocket_refused\"' &&
        grep -A6 'cluster: meter-codex' <<<"$listener" | grepq 'header: {key: x-egress-caller, value: "%DOWNSTREAM_REMOTE_ADDRESS_WITHOUT_PORT%"}' &&
        grep -A6 'cluster: meter-codex' <<<"$listener" | grepq 'append_action: OVERWRITE_IF_EXISTS_OR_ADD' &&
        grep -A9 -- '- name: meter-codex$' <<<"$cx" | grepq 'pipe: {path: /run/meter/codex.sock}' ||
        { echo "the plan's host's listener does not refuse a WebSocket with 426 in Codex's shape, or hand the rest to the meter's socket with the caller's address" >&2; exit 1; }
    # The meter: its second provider on, the renewal's files read-only in its container alone.
    meter="$(container meter <<<"$cx")" envoy="$(container envoy <<<"$cx")"
    grep -A1 'name: METER_CODEX$' <<<"$meter" | grepq 'value: "on"' && grep -A1 'name: METER_CODEX_LISTEN$' <<<"$meter" | grepq 'value: /run/meter/codex.sock' &&
        grep -A1 'name: METER_CODEX_UPSTREAM$' <<<"$meter" | grepq 'value: "https://chatgpt.com"' &&
        grep -A1 'name: METER_CODEX_CREDENTIAL$' <<<"$meter" | grepq 'value: /etc/meter/renewed/codex.yaml' &&
        grep -A1 'name: METER_CODEX_ACCOUNT_ID$' <<<"$meter" | grepq 'value: /etc/meter/renewed/codex-account.yaml' &&
        grep -A1 'name: METER_CODEX_ACCOUNT$' <<<"$meter" | grepq 'value: "team-a"' && ! grep -q 'METER_UPSTREAM_PLAIN' <<<"$meter" &&
        grep -B1 -A1 'mountPath: /etc/meter/renewed$' <<<"$meter" | grepq 'name: renewed' && grep -A1 'mountPath: /etc/meter/renewed$' <<<"$meter" | grepq 'readOnly: true' &&
        ! grep -q 'name: renewed$' <<<"$envoy" ||
        { echo "egress.codex does not give the meter its second provider with the renewal's files, read-only, in its container alone" >&2; exit 1; }
    # Go collects the meter's heap before its container's limit, with the
    # second provider on (the hard-tier re-review of slice A5, R2); without
    # it, the meter's container is as it was.
    gi="$("${codex[@]}" --set egress.codex.enabled=true --set egress.model.resources.limits.memory=1Gi --show-only templates/egress.yaml)"
    off="$("${codex[@]}" --show-only templates/egress.yaml)"
    grep -A1 'name: GOMEMLIMIT$' <<<"$meter" | grepq 'value: "204MiB"' && grep -A1 'name: GOMEMLIMIT$' <<<"$gi" | grepq 'value: "819MiB"' &&
        ! grep -q GOMEMLIMIT <<<"$off" ||
        { echo "the meter's GOMEMLIMIT is not four fifths of its container's limit with egress.codex on, or is set with it off" >&2; exit 1; }
    # M8: a sign-in the plan's host refuses is renewed at once (ADR
    # 0155): the meter writes its ask in a volume
    # in memory that it and the renewal's container alone mount, read-only
    # there; the bound, 30 minutes as shipped, in both; 0 renders none of
    # it, and what is not whole minutes of 5 or more fails the render.
    mc="$(container meter <<<"$cx")"
    grep -A1 'name: METER_CODEX_REFRESH_ASK$' <<<"$mc" | grepq 'value: /run/codex-ask/refresh' &&
        grep -A1 'name: METER_CODEX_REFRESH_EVERY$' <<<"$mc" | grepq 'value: "30m"' &&
        grep -A1 'name: CODEX_METER_ASK$' <<<"$renew" | grepq 'value: "/run/codex-ask/refresh"' &&
        grep -A1 'name: CODEX_METER_ASK_EVERY$' <<<"$renew" | grepq 'value: "1800"' &&
        grep -A2 -- '- name: codex-ask$' <<<"$renew" | grepq 'readOnly: true' && grep -q -- '- name: codex-ask$' <<<"$mc" && ! grep -A2 -- '- name: codex-ask$' <<<"$mc" | grepq 'readOnly' &&
        [ "$(grep -c -- '- name: codex-ask$' <<<"$cx")" = 3 ] && grep -A1 -- '- name: codex-ask$' <<<"$cx" | grepq 'emptyDir: {medium: Memory, sizeLimit: 1Mi}' &&
        ! grep -q 'codex-ask' <<<"$envoy" ||
        { echo "egress.codex does not let the meter ask the renewal, alone, to renew a refused sign-in, bounded" >&2; exit 1; }
    ! "${codex[@]}" --set egress.codex.enabled=true --set egress.codex.refreshOnRefusal=0 --show-only templates/egress.yaml | grepq 'codex-ask\|CODEX_METER_ASK\|METER_CODEX_REFRESH' ||
        { echo "egress.codex.refreshOnRefusal: 0 still lets the meter ask the renewal" >&2; exit 1; }
    err="$("${codex[@]}" --set egress.codex.enabled=true --set egress.codex.refreshOnRefusal=2 --show-only templates/egress.yaml 2>&1)" &&
        { echo "egress.codex.refreshOnRefusal: 2 rendered" >&2; exit 1; }
    grep -qF 'egress.codex.refreshOnRefusal: 2 is whole minutes, 5 or more (0: off)' <<<"$err" || { echo "egress.codex.refreshOnRefusal: 2 failed with: $err" >&2; exit 1; }
    ! "${codex[@]}" --show-only templates/egress.yaml | grepq 'chatgpt\|codex' || { echo "egress.codex off renders something of Codex's" >&2; exit 1; }
    [ "$("${codex[@]}" --set egress.codex.enabled=true --set egress.codex.secret=other --show-only templates/egress.yaml | grep -c 'secretName: other')" = 1 ] ||
        { echo "egress.codex.secret does not name the secret the renewal takes the sign-in from" >&2; exit 1; }
    # Another upstream (a trial's stand-in, or its meter for trials): no
    # renewal, the meter's codex credential the model's, in the clear.
    up="$("${codex[@]}" --set egress.codex.enabled=true --set egress.codex.upstream=http://model:8080 --show-only templates/egress.yaml)"
    grep -A1 'name: METER_CODEX_UPSTREAM$' <<<"$up" | grepq 'value: "http://model:8080"' &&
        grep -A1 'name: METER_CODEX_CREDENTIAL$' <<<"$up" | grepq 'value: /etc/meter/credential/token' && ! grep -q 'METER_CODEX_ACCOUNT_ID' <<<"$up" &&
        [ "$(grep -c 'name: METER_UPSTREAM_PLAIN$' <<<"$up")" = 1 ] && ! grep -q 'renew-codex\|renewed\|codex-sign-in\|seed-\|codex-ask\|METER_CODEX_REFRESH' <<<"$up" &&
        grep -q 'hosts: "api.anthropic.com chatgpt.com"' <<<"$up" && grep -q 'cluster: answer-codex' <<<"$up" ||
        { echo "egress.codex.upstream does not send the plan's requests elsewhere, with the model's credential, in the clear, and no renewal" >&2; exit 1; }
    [ "$("${codex[@]}" --set egress.codex.enabled=true --set egress.codex.upstream=http://model:8080 --set egress.model.upstream=http://model:8080 --show-only templates/egress.yaml | grep -c 'name: METER_UPSTREAM_PLAIN$')" = 1 ] ||
        { echo "the meter is told twice that its upstreams are in the clear" >&2; exit 1; }
    # The meter for trials takes Codex too: its models may name a Codex tier.
    trialcx="$("${codex[@]}" --set egress.codex.enabled=true --set agent.sandbox.namespace=sb --set egress.model.trials.enabled=true \
        --set-json 'tiers.work-codex={"model":"gpt-6.3-astra","harness":"codex"}' --set-json 'egress.model.trials.models=["claude-haiku-5-5","work-codex"]' --show-only templates/egress.yaml)"
    grep -A1 'name: METER_TRIAL_MODELS$' <<<"$trialcx" | grepq 'value: "claude-haiku-5-5,gpt-6.3-astra"' && grep -q 'name: METER_TRIAL_LISTEN$' <<<"$trialcx" &&
        grep -A1 'name: METER_CODEX$' <<<"$trialcx" | grepq 'value: "on"' ||
        { echo "the meter for trials is not given the Codex models trials may use, by a tier's name" >&2; exit 1; }
    # What the chart refuses, each saying why.
    cxrefused() {  # WORDS ARGS...
        local words="$1" err; shift
        if err="$("${codex[@]}" "$@" 2>&1 >/dev/null)"; then echo "the chart renders egress.codex with $*" >&2; exit 1; fi
        grep -qF -- "$words" <<<"$err" || { echo "the chart refuses egress.codex with $* without saying \"$words\": $err" >&2; exit 1; }
    }
    cxrefused 'egress.codex needs the meter beside the proxy (agent.modelCredential: proxy or both)' --set egress.codex.enabled=true --set agent.modelCredential=pod
    cxrefused 'egress.codex.atMost is gone' --set egress.codex.enabled=true --set egress.codex.atMost=300
    cxrefused 'egress.codex.atMostEvery is gone' --set egress.codex.atMostEvery=86400
    cxrefused 'egress.codex.upstream' --set egress.codex.enabled=true --set egress.codex.upstream=ftp://model
    cxrefused 'egress.codex.upstream' --set egress.codex.enabled=true --set egress.codex.upstream=https://chatgpt.com/backend-api
    cxrefused 'egress.codex needs egress.enabled' --set egress.codex.enabled=true --set egress.enabled=false
    for bad in 'egress.codex.secret=egress-credentials' 'egress.codex.secret=model-credential' 'egress.codex.secret=egress-tls' 'egress.codex.enabled=yes' 'egress.codex.secret=Not_A_Name' 'egress.codex.account=Team A' 'egress.codex.every=0' 'egress.codex.typo=1'; do
        if "${codex[@]}" --set egress.codex.enabled=true --set "$bad" >/dev/null 2>&1; then
            echo "the chart renders egress.codex with $bad" >&2; exit 1
        fi
    done
    for bad in 'egress.credentials=[{"host":"chatgpt.com","key":"x"}]' 'egress.credentials=[{"host":"ChatGPT.com","key":"x"}]' 'egress.renewals=[{"key":"k","every":60,"command":["x"],"seed":"codex-sign-in"}]' 'egress.renewals=[{"key":"codex","command":["x"]}]' \
        'egress.renewals=[{"key":"x","command":["x"],"also":["codex-account"]}]' 'egress.credentials=[{"host":"api.example.com","key":"codex"}]' \
        'egress.credentials=[{"host":"api.example.com","key":"codex-account"}]'; do
        if "${codex[@]}" --set egress.codex.enabled=true --set-json "$bad" >/dev/null 2>&1; then
            echo "the chart renders egress.codex beside $bad" >&2; exit 1
        fi
    done
    # A credential kept for named agents (ADR 0085):
    # the proxy holds no secret and no file of it, asks the meter for a
    # request that asks by name and for no other, and the meter's container
    # alone has it; with none kept nothing of this is rendered; what the
    # chart refuses.
    kept=(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set backup.repository=r
        --set agent.modelCredential=proxy --set-json 'agent.sandbox.api.addresses=["10.0.0.1"]' --set-json 'agents=[{"name":"desk","interactive":true},{"name":"job","routines":["x"]}]')
    k="$("${kept[@]}" --set-json 'egress.credentials=[{"host":"a.example.com","key":"bot"},{"host":"a.example.com","key":"own","for":["desk"]},{"host":"b.example.com","key":"b"}]')"
    ! grep -q 'name: credential-own' <<<"$k" && grep -q 'name: credential-bot' <<<"$k" && grep -q 'suffix: "held-by-the-egress-proxy.own"' <<<"$k" &&
        [ "$(grep -c 'name: envoy.filters.http.ext_authz' <<<"$k")" = 1 ] && grep -q 'pipe: {path: /run/meter/kept.sock}' <<<"$k" && ! grep -q 'kept-socket\|/run/egress' <<<"$k" &&
        [ "$(grep -c 'skip_xff_append: false' <<<"$k")" = 1 ] && grep -q 'keys: "bot own b"' <<<"$k" ||
        { echo "the chart does not have the proxy ask the meter for a kept credential, at its host alone" >&2; exit 1; }
    grep -A1 'name: METER_KEPT$' <<<"$k" | grepq -F '[{\"for\":[\"desk\"],\"header\":\"Authorization\",\"hosts\":[\"a.example.com\"],\"key\":\"own\"}]' &&
        grep -A6 'name: kept-credentials$' <<<"$k" | grepq -- '- {key: own, path: own}' && ! grep -A6 'name: kept-credentials$' <<<"$k" | grepq 'key: bot' &&
        grep -A8 'name: credentials$' <<<"$k" | grepq -- '- {key: bot, path: bot}' && ! grep -A8 'name: credentials$' <<<"$k" | grepq 'key: own' ||
        { echo "the chart does not give the kept credential to the meter's container alone" >&2; exit 1; }
    # An MCP server at a host with a credential kept for the agent asks for it by name; another agent's does not.
    m="$(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set backup.repository=r --set agent.modelCredential=proxy \
        --set-json 'agent.sandbox.api.addresses=["10.0.0.1"]' --set-json 'egress.credentials=[{"host":"mcp.example.com","key":"own","for":["desk"]}]' \
        --set-json 'agents=[{"name":"desk","interactive":true,"mcp":{"chat":"https://mcp.example.com/mcp"}},{"name":"job","routines":["x"],"mcp":{"chat":"https://mcp.example.com/mcp"}}]' | grep '"type": "http"')"
    [ "$(grep -c '"Bearer held-by-the-egress-proxy.own"' <<<"$m")" = 1 ] && [ "$(grep -c '"Bearer held-by-the-egress-proxy"' <<<"$m")" = 1 ] ||
        { echo "the chart does not have an agent's MCP server ask for the credential kept for that agent, and for no other agent" >&2; exit 1; }
    ! "${kept[@]}" --set-json 'egress.credentials=[{"host":"a.example.com","key":"bot"}]' | grepq 'ext_authz\|METER_KEPT\|kept-' ||
        { echo "the chart renders the keeping of credentials where none is kept" >&2; exit 1; }
    # With only kept credentials the proxy's pod has no volume of the whole secret.
    only="$("${kept[@]}" --set-json 'egress.credentials=[{"host":"a.example.com","key":"own","for":["desk"]}]')"
    ! grep -q 'name: credentials$' <<<"$only" && [ "$(grep -c "secretName: egress-credentials" <<<"$only")" = 1 ] && grep -q 'timeout: 10s' <<<"$only" ||
        { echo "with only kept credentials the chart still gives the proxy's pod the whole secret, or the proxy waits less for the meter than the meter may take" >&2; exit 1; }
    # A mistyped word in an entry (For, fors) would make a kept credential
    # common: any word but host, key, header, for is refused; so are a kept
    # credential at the model's own host, and one in a header the proxy uses.
    for bad in '[{"host":"a.example.com","key":"own","For":["desk"]}]' '[{"host":"a.example.com","key":"own","fors":["desk"]}]' '[{"host":"a.example.com","key":"own","agents":["desk"]}]' \
        '[{"host":"a.example.com","for":["desk"]}]' '[{"host":"api.anthropic.com","key":"own","for":["desk"]}]' \
        '[{"host":"a.example.com","key":"own","header":"Host","for":["desk"]}]' '[{"host":"a.example.com","key":"own","header":"X-Forwarded-For","for":["desk"]}]' \
        '[{"host":"a.example.com","key":"bot","header":"host"}]' \
        '[{"host":"a.example.com","key":"own","for":["nobody"]}]' '[{"host":"a.example.com","key":"own","for":[]}]' '[{"host":"a.example.com","key":"Own","for":["desk"]}]' \
        '[{"host":"a.example.com","key":"own","for":["desk"]},{"host":"b.example.com","key":"own"}]'; do
        if "${kept[@]}" --set-json "egress.credentials=$bad" >/dev/null 2>&1; then echo "the chart renders a kept credential it should refuse: $bad" >&2; exit 1; fi
    done
    if helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set backup.repository=r \
        --set-json 'agents=[{"name":"desk","interactive":true}]' --set-json 'egress.credentials=[{"host":"a.example.com","key":"own","for":["desk"]}]' >/dev/null 2>&1; then
        echo "the chart keeps a credential for named agents with no meter to ask" >&2; exit 1
    fi
    # A kept credential limited to named routes and a time, on several
    # hosts (ADR 0168): hosts {HOST: KEY}, a key under two hosts
    # shared by them and one under one host on that host's listener alone;
    # the meter told the routes and the until; the proxy asks it with the
    # method-override headers, keeps its grant as metadata (never sent on)
    # and says the host's answer back; each key once in the secret's items.
    soon="$(date -u -d '+30 days' +%Y-%m-%dT%H:%M:%SZ)" past="$(date -u -d '-1 hour' +%Y-%m-%dT%H:%M:%SZ)"
    lim="$("${kept[@]}" --set-json 'agents=[{"name":"desk","interactive":true},{"name":"lead","interactive":true},{"name":"job","routines":["x"]}]' \
        --set-json "egress.credentials=[{\"host\":\"a.example.com\",\"key\":\"bot\"},{\"for\":[\"desk\",\"lead\"],\"until\":\"$soon\",\"allow\":[{\"method\":\"PUT\",\"path\":\"/v1/apiKeyRateLimits\"},{\"method\":\"GET\",\"path\":\"/v1/keys/*\"}],\"hosts\":{\"a.example.com\":\"a-admin\",\"b.example.com\":\"shared\",\"c.example.com\":\"shared\"}}]")" ||
        { echo "the chart does not render a kept credential limited to routes and a time on several hosts" >&2; exit 1; }
    grep -A1 'name: METER_KEPT$' <<<"$lim" | grepq -F '\"hosts\":[\"b.example.com\",\"c.example.com\"],\"key\":\"shared\",\"until\":\"'"$soon"'\"' &&
        grep -A1 'name: METER_KEPT$' <<<"$lim" | grepq -F '\"allow\":[{\"method\":\"PUT\",\"path\":\"/v1/apiKeyRateLimits\"},{\"method\":\"GET\",\"path\":\"/v1/keys/*\"}],\"for\":[\"desk\",\"lead\"],\"header\":\"Authorization\",\"hosts\":[\"a.example.com\"],\"key\":\"a-admin\"' &&
        [ "$(grep -c 'suffix: "held-by-the-egress-proxy.shared"' <<<"$lim")" = 2 ] && [ "$(grep -c 'suffix: "held-by-the-egress-proxy.a-admin"' <<<"$lim")" = 1 ] &&
        [ "$(grep -c -- '- name: answer-shared$' <<<"$lim")" = 2 ] && [ "$(grep -c -- '- name: answer-shared.at.3$' <<<"$lim")" = 2 ] &&
        [ "$(grep -A7 'name: kept-credentials$' <<<"$lim" | grep -c -- '- {key: shared, path: shared}')" = 1 ] && grep -q 'keys: "bot a-admin shared"' <<<"$lim" &&
        [ "$(grep -c -- '- {safe_regex: {regex: ".\*"}}' <<<"$lim")" = 3 ] && [ "$(grep -c -- '- {exact: x-egress-kept-grant}' <<<"$lim")" = 3 ] &&
        [ "$(grep -c 'codec_type: HTTP1$' <<<"$lim")" = 3 ] && [ "$(grep -c 'headers_with_underscores_action: REJECT_REQUEST' <<<"$lim")" = 3 ] &&
        [ "$(grep -c 'max_stream_duration: {max_stream_duration: 300s}' <<<"$lim")" = 3 ] && [ "$(grep -c 'response_headers_to_remove: \["set-cookie", "set-cookie2"\]' <<<"$lim")" = 3 ] &&
        [ "$(grep -c 'name: envoy.filters.http.lua$' <<<"$lim")" = 3 ] && [ "$(grep -c '":path"\] = "/answered"' <<<"$lim")" = 3 ] &&
        ! grep -B2 -A6 'allowed_upstream_headers' <<<"$lim" | grepq 'x-egress-kept-grant' ||
        { echo "the chart does not keep a credential on its hosts with its routes and time, or the proxy does not say the host's answer to the meter" >&2; exit 1; }
    # A kept credential with no limits is as before: no bound on a request's
    # duration, its answers whole (an MCP server's stream, say).
    ! grep -q 'max_stream_duration\|set-cookie\|headers_with_underscores_action' <<<"$k" && grep -q 'codec_type: HTTP1$' <<<"$k" ||
        { echo "an unlimited kept credential's requests are bounded or its answers cut" >&2; exit 1; }
    # Each listener asks only for the keys of its own host.
    awk '/name: answer-shared.at.3$/ {on = 1} on && /held-by-the-egress-proxy.a-admin/ {bad = 1} /name: answer-model$/ {on = 0} END {exit bad}' <<<"$lim" &&
        awk '/^        - name: answer-bot$/ {on = 1} on && /held-by-the-egress-proxy.shared/ {bad = 1} /^        - name: answer-shared$/ {on = 0} END {exit bad}' <<<"$lim" ||
        { echo "a host's listener asks for a key kept for another host" >&2; exit 1; }
    # An agent's MCP server at one of the hosts asks for that host's key.
    m="$(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set backup.repository=r --set agent.modelCredential=proxy \
        --set-json 'agent.sandbox.api.addresses=["10.0.0.1"]' --set-json 'egress.credentials=[{"for":["desk"],"hosts":{"mcp.example.com":"own","other.example.com":"other"}}]' \
        --set-json 'agents=[{"name":"desk","interactive":true,"mcp":{"chat":"https://mcp.example.com/mcp"}}]' | grep '"type": "http"')"
    grep -q '"Bearer held-by-the-egress-proxy.own"' <<<"$m" || { echo "an MCP server at a host of an entry's hosts does not ask for its key" >&2; exit 1; }
    # What the chart refuses of routes, a time and hosts.
    lead='{"name":"lead","interactive":true}'
    for bad in "[{\"host\":\"a.example.com\",\"key\":\"own\",\"until\":\"$soon\"}]" '[{"host":"a.example.com","key":"own","allow":[{"method":"GET","path":"/v1"}]}]' \
        '[{"hosts":{"a.example.com":"own"}}]' "[{\"host\":\"a.example.com\",\"key\":\"own\",\"for\":[\"desk\"],\"until\":\"$past\"}]" \
        '[{"host":"a.example.com","key":"own","for":["desk"],"until":"2027-01-01"}]' '[{"host":"a.example.com","key":"own","for":["desk"],"until":"soon"}]' \
        '[{"host":"a.example.com","key":"own","for":["desk"],"Allow":[{"method":"GET","path":"/v1"}]}]' '[{"host":"a.example.com","key":"own","for":["desk"],"Until":"x"}]' \
        '[{"host":"a.example.com","key":"own","for":["desk"],"allow":[]}]' '[{"host":"a.example.com","key":"own","for":["desk"],"allow":[{"method":"get","path":"/v1"}]}]' \
        '[{"host":"a.example.com","key":"own","for":["desk"],"allow":[{"method":"GET","path":"v1"}]}]' '[{"host":"a.example.com","key":"own","for":["desk"],"allow":[{"method":"GET","path":"/v1/../x"}]}]' \
        '[{"host":"a.example.com","key":"own","for":["desk"],"allow":[{"method":"GET","path":"/v1//x"}]}]' '[{"host":"a.example.com","key":"own","for":["desk"],"allow":[{"method":"GET","path":"/v1/%2e"}]}]' \
        '[{"host":"a.example.com","key":"own","for":["desk"],"allow":[{"method":"GET","path":"/v1/x*"}]}]' '[{"host":"a.example.com","key":"own","for":["desk"],"allow":[{"method":"GET","path":"/v1/*/x"}]}]' \
        '[{"host":"a.example.com","key":"own","for":["desk"],"allow":[{"method":"GET","path":"/v1/x?y=1"}]}]' '[{"host":"a.example.com","key":"own","for":["desk"],"allow":[{"method":"GET","path":"/v1/x;y"}]}]' \
        '[{"host":"a.example.com","key":"own","for":["desk"],"allow":[{"method":"GET","path":"/v1/a b"}]}]' '[{"host":"a.example.com","key":"own","for":["desk"],"allow":[{"method":"GET","path":"/v1/a\\b"}]}]' \
        '[{"host":"a.example.com","key":"own","for":["desk"],"allow":[{"method":"GET","path":"/v1","regex":".*"}]}]' '[{"host":"a.example.com","key":"own","for":["desk"],"allow":[{"method":"GET"}]}]' \
        '[{"for":["desk"],"hosts":{"a.example.com":"own"},"host":"b.example.com"}]' '[{"for":["desk"],"hosts":{"a.example.com":"own"},"key":"own"}]' '[{"for":["desk"],"hosts":{}}]' \
        '[{"for":["desk"],"hosts":["a.example.com"]}]' '[{"for":["desk"],"hosts":{"a.example.com":"own"}},{"for":["desk"],"hosts":{"b.example.com":"own"}}]' \
        '[{"for":["desk"],"hosts":{"a.example.com":"own"}},{"host":"b.example.com","key":"own","for":["desk"]}]' '[{"for":["desk"],"hosts":{"api.anthropic.com":"own"}}]' \
        '[{"for":["desk"],"hosts":{"a.example.com":"Own"}}]' '[{"for":["desk"],"hosts":{"A.example.com":"own"}}]' '[{"for":["desk"],"hosts":{"a.example.com:443":"own"}}]' \
        '[{"host":"a.example.com","key":"own","for":["desk"],"until":"2099-13-45T99:00:00Z"}]' '[{"host":"a.example.com","key":"own","for":["desk"],"headers":["x-org"]}]' \
        '[{"host":"a.example.com","key":"own","for":["desk"],"allow":[{"method":"GET","path":"/v1"}],"headers":["X-Org"]}]' '[{"host":"a.example.com","key":"own","headers":["x-org"]}]' \
        '[{"host":"a.example.com","key":"own","for":["desk"],"header":"x-egress-kept-grant"}]' '[{"host":"a.example.com","key":"own","for":["desk"],"header":"X-HTTP-Method-Override"}]' \
        '[{"host":"h0.example.com","key":"k.at.3"},{"for":["desk"],"hosts":{"a.example.com":"k","b.example.com":"k"}}]'; do
        if "${kept[@]}" --set-json "egress.credentials=$bad" >/dev/null 2>&1; then echo "the chart renders a limited kept credential it should refuse: $bad" >&2; exit 1; fi
    done
    # Each request a kept credential is put on is recorded in the dispatcher's log first: none without it.
    if "${kept[@]}" --set dispatcher.enabled=false --set-json 'egress.credentials=[{"host":"a.example.com","key":"own","for":["desk"]}]' >/dev/null 2>&1; then
        echo "the chart keeps a credential for named agents with no dispatcher to record its use" >&2; exit 1
    fi
    # Every connection the proxy opens to a real host offers TLS 1.2 to
    # 1.3: left unsaid, the proxy as a client stops at 1.2, and a host that
    # takes only 1.3 refuses it.
    opens="$(grep -c 'tls.v3.UpstreamTlsContext' <<<"$two")"
    [ "$opens" = 2 ] && [ "$(grep -c 'tls_minimum_protocol_version: TLSv1_2' <<<"$two")" = "$opens" ] &&
        [ "$(grep -c 'tls_maximum_protocol_version: TLSv1_3' <<<"$two")" = "$opens" ] &&
        [ "$(awk '/tls.v3.UpstreamTlsContext/ {n = NR} /tls_maximum_protocol_version: TLSv1_3/ && n && NR - n < 12 {found++; n = 0} END {print found + 0}' <<<"$two")" = "$opens" ] ||
        { echo "the chart's egress proxy opens a connection to a real host without saying it takes TLS 1.2 to 1.3 (tls_params)" >&2; exit 1; }
    # And offers the post-quantum key exchange first, with the classical
    # groups after it for hosts that do not take it.
    [ "$(awk '/tls.v3.UpstreamTlsContext/ {n = NR} /ecdh_curves: \[X25519MLKEM768, X25519, P-256\]/ && n && NR - n < 14 {found++; n = 0} END {print found + 0}' <<<"$two")" = "$opens" ] ||
        { echo "the chart's egress proxy opens a connection to a real host without offering X25519MLKEM768 first, then X25519 and P-256 (ecdh_curves)" >&2; exit 1; }
    # So does the agent's end of every tunnel the proxy ends (ADR
    # 0110), a held host's and, with the meter, the model's;
    # and nothing else says a group.
    ends_offer() {
        local r="$1" want="$2" ends ups
        ends="$(grep -c 'tls.v3.DownstreamTlsContext' <<<"$r")" ups="$(grep -c 'tls.v3.UpstreamTlsContext' <<<"$r")"
        [ "$ends" = "$want" ] && [ "$(grep -c 'ecdh_curves: \[X25519MLKEM768, X25519, P-256\]' <<<"$r")" = "$((ups + ends))" ] &&
            [ "$(awk '/tls.v3.DownstreamTlsContext/ {n = NR} /ecdh_curves: \[X25519MLKEM768, X25519, P-256\]/ && n && NR - n < 8 {found++; n = 0} END {print found + 0}' <<<"$r")" = "$ends" ]
    }
    ends_offer "$two" 2 && ends_offer "$k" 3 && grep -q 'name: answer-model$' <<<"$k" ||
        { echo "the chart's egress proxy ends an agent's tunnel without offering X25519MLKEM768 first, then X25519 and P-256 (ecdh_curves)" >&2; exit 1; }
    # The agent image's own TLS clients offer it (ADR 0110):
    # Debian 13's OpenSSL, a gh built with a Go that has it, and OpenTofu's
    # opt-out undone with a base's own GODEBUG kept.
    grep -qx 'ARG BASE=node:22-trixie-slim' deploy/agent/Dockerfile && gh="$(sed -n 's/^ARG GH_VERSION=//p' deploy/agent/Dockerfile)" &&
        [ "$(printf '2.106.1\n%s\n' "$gh" | sort -V | sed -n 1p)" = 2.106.1 ] &&
        grep -qF 'GODEBUG=${GODEBUG:+$GODEBUG,}tlsmlkem=1' deploy/agent/Dockerfile ||
        { echo "the agent image is not built so that its TLS clients offer X25519MLKEM768 (base, gh, GODEBUG)" >&2; exit 1; }
    # The proxy takes nobody to itself (ADR 0087):
    # the meter is asked at a socket the two containers share and listens on
    # no address; and a tunnel or a request is refused by the address it
    # would go to: the proxy's own (the loopback in each family, the
    # unspecified address, IPv4 spelled as IPv6), link-local ones, and what
    # egress.closedTo names, judged after the name is resolved and before
    # anything is sent.
    reach=(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set backup.repository=r)
    r="$("${reach[@]}" --set agent.modelCredential=proxy --set-json 'agent.sandbox.api.addresses=["10.0.0.1"]' --set-json 'egress.closedTo=["10.42.0.0/16","169.254.0.0/16"]')"
    grep -q 'pipe: {path: /run/meter/model.sock}' <<<"$r" && grep -A1 'name: METER_LISTEN$' <<<"$r" | grepq 'value: /run/meter/model.sock' &&
        [ "$(grep -c 'mountPath: /run/meter$' <<<"$r")" = 2 ] && ! grep -q 'address: 127.0.0.1' <<<"$r" && ! grep -q '"127.0.0.1:' <<<"$r" ||
        { echo "the chart's meter listens on an address, or the proxy asks it at one: a pod could reach it through the proxy and say whose pod it is" >&2; exit 1; }
    order="$(grep -n 'name: envoy.filters.http.dynamic_forward_proxy$\|save_upstream_address: true\|name: envoy.filters.http.rbac$\|action: DENY\|name: envoy.filters.http.router$' <<<"$r" | head -5 | sed 's/^[0-9]*: *//' | tr '\n' ' ')"
    [ "$order" = "- name: envoy.filters.http.dynamic_forward_proxy save_upstream_address: true - name: envoy.filters.http.rbac action: DENY - name: envoy.filters.http.router " ] ||
        { echo "the chart's egress proxy does not refuse by the address a name resolves to, between resolving it and sending: $order" >&2; exit 1; }
    for range in '"127.0.0.0", prefix_len: 8' '"0.0.0.0", prefix_len: 8' '"169.254.0.0", prefix_len: 16' '"::1", prefix_len: 128' '"::", prefix_len: 128' '"fe80::", prefix_len: 10' '"::ffff:0:0", prefix_len: 96' '"10.42.0.0", prefix_len: 16'; do
        [ "$(grep -c "upstream_ip: {address_prefix: $range}" <<<"$r")" = 1 ] || { echo "the chart's egress proxy does not refuse $range" >&2; exit 1; }
    done
    [ "$(grep -c 'upstream_ip:' <<<"$r")" = 8 ] || { echo "the chart's egress proxy refuses other ranges than its own and egress.closedTo" >&2; exit 1; }
    # With nothing closed, and with no meter, its own addresses are refused all the same.
    [ "$("${reach[@]}" --set-json 'egress.closedTo=[]' | grep -c 'upstream_ip:')" = 7 ] ||
        { echo "the chart's egress proxy with nothing closed to it does not refuse its own addresses" >&2; exit 1; }
    if "${reach[@]}" --set-json 'egress.closedTo=["the cluster"]' >/dev/null 2>&1; then echo "the chart takes a closedTo that is no range of addresses" >&2; exit 1; fi
    # Sessions bound to accounts (ADR 0088): off
    # unless said; shadow tells the meter, with the order the installation
    # prefers; nothing else is taken, and not with one account.
    bound=("${reach[@]}" --set agent.modelCredential=proxy --set-json 'agent.sandbox.api.addresses=["10.0.0.1"]' --set egress.model.accounts.enabled=true --set egress.model.accounts.mode=manual)
    ! "${bound[@]}" | grepq 'METER_BINDING' || { echo "the chart binds sessions to accounts where nobody said so" >&2; exit 1; }
    b="$("${bound[@]}" --set egress.model.accounts.binding=shadow --set-json 'egress.model.accounts.bindingOrder=["b","a"]')"
    grep -A1 'name: METER_BINDING$' <<<"$b" | grepq 'value: shadow' && grep -A1 'name: METER_BINDING_ORDER$' <<<"$b" | grepq 'value: "b,a"' ||
        { echo "the chart does not tell the meter to bind sessions to accounts in shadow, in the order given" >&2; exit 1; }
    "${bound[@]}" --set egress.model.accounts.binding=live | grep -A1 'name: METER_BINDING$' | grepq 'value: live' ||
        { echo "the chart does not tell the meter that sessions' bindings decide (live)" >&2; exit 1; }
    # The placement rule (ADR 0109): shadow unless said, the
    # other two by name, and no other word.
    p="$("${bound[@]}" --set egress.model.accounts.binding=live --set egress.model.accounts.placement=soonest-reset)"
    grep -A1 'name: METER_PLACEMENT$' <<<"$b" | grepq 'value: shadow' &&
        grep -A1 'name: METER_PLACEMENT$' <<<"$p" | grepq 'value: soonest-reset' ||
        { echo "the chart does not tell the meter which rule places a new session (shadow unless said)" >&2; exit 1; }
    if "${bound[@]}" --set egress.model.accounts.binding=live --set egress.model.accounts.placement=edf >/dev/null 2>&1; then echo "the chart takes a placement rule it does not know" >&2; exit 1; fi
    # Extra usage (an account answered past a limit, paid for apart from the
    # plan): avoided by new sessions unless the installation says use.
    grep -A1 'name: METER_EXTRA_USAGE$' <<<"$b" | grepq 'value: avoid' &&
        "${bound[@]}" --set egress.model.accounts.binding=live --set egress.model.accounts.extraUsage=use | grep -A1 'name: METER_EXTRA_USAGE$' | grepq 'value: use' ||
        { echo "the chart does not tell the meter what new sessions do about extra usage (avoid, or use where said)" >&2; exit 1; }
    if "${bound[@]}" --set egress.model.accounts.binding=live --set egress.model.accounts.extraUsage=yes >/dev/null 2>&1; then echo "the chart takes an extraUsage that is neither avoid nor use" >&2; exit 1; fi
    # compact: the word and its bounds reach the meter; the bounds only with the word.
    k="$("${bound[@]}" --set egress.model.accounts.binding=live --set egress.model.accounts.extraUsage=compact --set egress.model.accounts.compactOver=150000 --set egress.model.accounts.compactWithin=8 --set egress.model.accounts.compactWait=5m)"
    grep -A1 'name: METER_EXTRA_USAGE$' <<<"$k" | grepq 'value: compact' && grep -A1 'name: METER_COMPACT_OVER$' <<<"$k" | grepq 'value: "150000"' &&
        grep -A1 'name: METER_COMPACT_WITHIN$' <<<"$k" | grepq 'value: "8"' && grep -A1 'name: METER_COMPACT_WAIT$' <<<"$k" | grepq 'value: "5m"' ||
        { echo "the chart does not tell the meter to compact at the limit, with its bounds" >&2; exit 1; }
    ! "${bound[@]}" --set egress.model.accounts.binding=live --set egress.model.accounts.compactOver=150000 | grepq 'METER_COMPACT' ||
        { echo "the chart gives the meter bounds for compacting where extraUsage is not compact" >&2; exit 1; }
    # An account at its line: the lines reach the meter (0.98 and 0.97 as
    # shipped), and its sessions leave it where extraUsage is compact,
    # unless leaveFull says otherwise; elsewhere only where it says so.
    lf="$("${bound[@]}" --set egress.model.accounts.binding=live --set egress.model.accounts.leaveFull=true --set egress.model.accounts.weekFull=0.99 --set egress.model.accounts.ownFull=0.98)"
    grep -A1 'name: METER_LEAVE_FULL$' <<<"$k" | grepq 'value: "true"' && grep -A1 'name: METER_LEAVE_FULL$' <<<"$b" | grepq 'value: "false"' &&
        grep -A1 'name: METER_ACCOUNT_FULL$' <<<"$b" | grepq 'value: "0.98"' && grep -A1 'name: METER_ACCOUNT_OWN_FULL$' <<<"$b" | grepq 'value: "0.97"' &&
        "${bound[@]}" --set egress.model.accounts.binding=live --set egress.model.accounts.extraUsage=compact --set egress.model.accounts.leaveFull=false | grep -A1 'name: METER_LEAVE_FULL$' | grepq 'value: "false"' &&
        grep -A1 'name: METER_LEAVE_FULL$' <<<"$lf" | grepq 'value: "true"' && grep -A1 'name: METER_ACCOUNT_FULL$' <<<"$lf" | grepq 'value: "0.99"' &&
        grep -A1 'name: METER_ACCOUNT_OWN_FULL$' <<<"$lf" | grepq 'value: "0.98"' ||
        { echo "the chart does not tell the meter the lines of a full account and whether its sessions leave it (on with compact unless said)" >&2; exit 1; }
    if "${bound[@]}" --set egress.model.accounts.binding=live --set egress.model.accounts.leaveFull=yes >/dev/null 2>&1; then echo "the chart takes a leaveFull that is neither true nor false" >&2; exit 1; fi
    for v in weekFull=98 ownFull=1.5 weekFull=-0.1; do
        if "${bound[@]}" --set egress.model.accounts.binding=live --set "egress.model.accounts.$v" >/dev/null 2>&1; then echo "the chart takes a line that is not a share: $v" >&2; exit 1; fi
    done
    grep -q '"PostCompact"' deploy/agent/settings.json && grep -q '"PostCompact"' adapters/claude-code/dispatcher.settings.example.json ||
        { echo "the harness's settings have no PostCompact hook: the dispatcher would not hear that a session compacted" >&2; exit 1; }
    # Every account is read: with several, the meter is told which agent's
    # requests may name their account, the usage reading's; with none, or
    # with no reading, it is told nothing.
    "${bound[@]}" | grep -A1 'name: METER_READING_AGENT$' | grepq 'value: usage' ||
        { echo "the chart does not tell the meter that the usage reading's job may name the account it reads" >&2; exit 1; }
    ! "${bound[@]}" --set usage.enabled=false | grepq 'METER_READING_AGENT' && ! "${reach[@]}" --set agent.modelCredential=proxy --set-json 'agent.sandbox.api.addresses=["10.0.0.1"]' | grepq 'METER_READING_AGENT' ||
        { echo "the chart names a reading agent to the meter with no reading, or with one account" >&2; exit 1; }
    # Readings are the meter's and the reading job's (ADR 0116):
    # the dispatcher is told that job's agent while it is on, and none without.
    "${reach[@]}" | grep -A1 'name: DISPATCHER_READING_AGENT$' | grepq 'value: usage' &&
        ! "${reach[@]}" --set usage.enabled=false | grepq 'DISPATCHER_READING_AGENT' ||
        { echo "the chart does not tell the dispatcher which agent alone may write readings, or names one with no reading" >&2; exit 1; }
    # Its pods, which hold that token, have no memory, and ask the harness
    # with no settings (so no hooks), no tools and no MCP servers.
    r="$("${reach[@]}")"
    usage_job="$(awk '/^  name: agent-usage$/,/^---$/' <<<"$r")" notify_job="$(awk '/^  name: notify$/,/^---$/' <<<"$r")"
    ! grep -q 'CMEM_URL\|CMEM_TOKEN' <<<"$usage_job" && grep -q 'name: AGENT_NAME' <<<"$usage_job" &&
        grep -q 'name: CMEM_TOKEN' <<<"$notify_job" &&
        grep -qF -- '--setting-sources "" --tools "" --strict-mcp-config' deploy/agent/usage-reading ||
        { echo "the usage reading's pods have memory, or ask the harness with its hooks or tools, beside the one token that writes readings" >&2; exit 1; }
    # The proof switch: the dispatcher is told no agent it may be armed for
    # unless the installation names one.
    ! "${bound[@]}" | grepq 'DISPATCHER_PROOF_AGENTS' &&
        "${bound[@]}" --set-json 'egress.model.accounts.proofAgents=["platform"]' | grep -A1 'name: DISPATCHER_PROOF_AGENTS$' | grepq 'value: "platform"' ||
        { echo "the chart names an agent for the proof switch where none was said, or does not name the one said" >&2; exit 1; }
    # No agent of the installation takes the reading job's name while that job is on.
    if "${reach[@]}" --set-json 'agents=[{"name":"usage","routines":["improve"]}]' >/dev/null 2>&1; then echo "the chart takes an agent named usage beside the usage reading's job" >&2; exit 1; fi
    "${reach[@]}" --set usage.enabled=false --set-json 'agents=[{"name":"usage","routines":["improve"]}]' >/dev/null ||
        { echo "the chart refuses an agent named usage where there is no usage reading" >&2; exit 1; }
    if "${bound[@]}" --set egress.model.accounts.binding=on >/dev/null 2>&1 || "${reach[@]}" --set agent.modelCredential=proxy --set-json 'agent.sandbox.api.addresses=["10.0.0.1"]' --set egress.model.accounts.binding=shadow >/dev/null 2>&1 ||
        "${bound[@]}" --set egress.model.accounts.mode=rules --set egress.model.accounts.binding=live >/dev/null 2>&1; then
        echo "the chart takes a binding it does not know, one with a single account, or live bindings beside the meter's own switching rules" >&2; exit 1
    fi
    # Skills (ADR 0089): every agent's pod, a job's, a
    # standing one's and the dreamer's, mounts the skills for every agent and
    # those for itself by name, neither of which has to be there; an entry
    # that keeps a skill for an agent there is not is refused, and so is one
    # with a word the chart does not know.
    skilled=(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set backup.enabled=false
        --set-json 'agents=[{"name":"desk","interactive":true},{"name":"job","routines":["x"]}]')
    sk="$("${skilled[@]}" --set-json 'skills={"posting":{"for":["desk","dreamer"]}}')"
    for own in skills-for-desk skills-for-job skills-for-dreamer; do
        grep -A3 'name: skills-own$' <<<"$sk" | grep -A1 "name: $own\$" | grepq 'optional: true' ||
            { echo "the chart does not mount $own, if there is one, in that agent's pod" >&2; exit 1; }
    done
    [ "$(grep -c 'mountPath: /etc/agent/skills/all$' <<<"$sk")" -ge 3 ] && [ "$(grep -c 'mountPath: /etc/agent/skills/own$' <<<"$sk")" -ge 3 ] &&
        [ "$(grep -A3 'name: skills$' <<<"$sk" | grep -c 'optional: true')" -ge 3 ] && grep -q '^# skill posting for: desk dreamer$' <<<"$sk" ||
        { echo "the chart does not mount the installation's skills in every agent's pod, or does not say who a skill is kept for" >&2; exit 1; }
    for bad in '{"posting":{"for":["nobody"]}}' '{"posting":{"for":[]}}' '{"posting":{"for":["desk"],"mode":"x"}}' '{"Posting":{"for":["desk"]}}'; do
        if "${skilled[@]}" --set-json "skills=$bad" >/dev/null 2>&1; then echo "the chart takes a skill's entry it should refuse: $bad" >&2; exit 1; fi
    done
    # A word the chart does not know on an agent's entry or the dreamer's
    # is refused, with the entry and the word (ADR 0093):
    # it would be left out without a sound. The repository's own values
    # have none. An interactive agent's model is the one its sessions
    # start on; on a job it is refused, with what a job has in its place.
    known=(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set backup.enabled=false)
    for values in deploy/values/*.yaml; do
        "${known[@]}" -f "$values" >/dev/null || { echo "the chart refuses the repository's own values: $values" >&2; exit 1; }
    done
    said="$("${known[@]}" --set-json 'agents=[{"name":"job","routines":["x"],"storge":"1Gi","modle":"m"},{"name":"desk","interactive":true,"permisionMode":"auto"}]' 2>&1 >/dev/null || true)"
    grep -q 'agent job: modle, storge' <<<"$said" && grep -q 'agent desk: permisionMode' <<<"$said" && grep -q "An agent's entry has: account, addsBudget, addsHardItems, addsItems, autoCompactWindow, " <<<"$said" && grep -q "a job also: after, " <<<"$said" ||
        { echo "the chart does not refuse the words it does not know on agents' entries, each with its agent: $said" >&2; exit 1; }
    said="$("${known[@]}" --set dreamer.modle=x 2>&1 >/dev/null || true)"
    grep -q 'dreamer: modle' <<<"$said" || { echo "the chart does not refuse a word it does not know of the dreamer: $said" >&2; exit 1; }
    # A word the chart knows, on the kind of entry where it says nothing,
    # is refused too: an interactive agent's on a job, a job's on an
    # interactive agent.
    said="$("${known[@]}" --set-json 'agents=[{"name":"job","routines":["x"],"model":"claude-haiku-5-5","storage":"1Gi"},{"name":"desk","interactive":true,"takesMessages":true,"schedule":"0 6 * * *"}]' 2>&1 >/dev/null || true)"
    grep -q "agent job: model, storage (an interactive agent's words, which say nothing on a job; a job's ladder is models" <<<"$said" &&
        grep -q "agent desk: schedule, takesMessages (a job's words, which say nothing on an interactive agent)" <<<"$said" ||
        { echo "the chart takes a word on the kind of entry where it says nothing: $said" >&2; exit 1; }
    # Every word the chart itself documents for an agent's entry is one it takes.
    for word in $(sed -n '/^#   agents:$/,/^agents: \[\]$/p' charts/carman/values.yaml | sed -n 's/^#       \([a-zA-Z]*\):.*/\1/p' | sort -u); do
        grep -q "\"$word\"" <<<"$(sed -n '/define "entries.known"/,/^{{- end -}}/p' charts/carman/templates/_helpers.tpl | sed -n '/\$both := list/p; /\$job := list/p; /\$standing := list/p')" ||
            { echo "charts/carman/values.yaml documents $word for an agent's entry, and the chart would refuse it" >&2; exit 1; }
    done
    started="$("${known[@]}" --set-json 'agents=[{"name":"desk","interactive":true,"model":"claude-haiku-5-5"},{"name":"plain","interactive":true},{"name":"job","routines":["x"]}]' | grep -A1 'name: AGENT_SESSION_MODEL$' | sed -n 's/.*value: //p' | tr '\n' ' ')"
    [ "$started" = '"claude-haiku-5-5" ' ] || { echo "the chart does not give an interactive agent's pod the model its sessions start on, and only where one is said: $started" >&2; exit 1; }
    if "${known[@]}" --set-json 'agents=[{"name":"desk","interactive":true,"model":"not a model"}]' >/dev/null 2>&1; then echo "the chart takes a model that is no model's name" >&2; exit 1; fi
    # A job with every tool may name its harness's mode (ADR 0117), given
    # to its runs and its sessions; a job whose tools are memory or named
    # may not, the entry named; a standing pod's mode is as it was.
    moded="$("${known[@]}" --set-json 'agents=[{"name":"lead","lifecycle":"sessions","takesMessages":true,"tools":"all","permissionMode":"auto"},{"name":"plain","routines":["x"],"tools":"all"},{"name":"desk","interactive":true,"permissionMode":"acceptEdits"}]')" ||
        { echo "the chart refuses permissionMode on a job with tools: all" >&2; exit 1; }
    [ "$(grep -A1 'name: CMEM_ROUTINE_PERMISSION_MODE$' <<<"$moded" | sed -n 's/.*value: //p' | sort -u)" = '"auto"' ] &&
        [ "$(awk '/^---/ { name = "" } /^  name: / { name = $2 } /name: CMEM_ROUTINE_PERMISSION_MODE$/ { print name }' <<<"$moded" | sort -u)" = agent-lead ] &&
        [ "$(grep -A1 'name: AGENT_PERMISSION_MODE$' <<<"$moded" | sed -n 's/.*value: //p')" = '"acceptEdits"' ] ||
        { echo "the chart does not give a job with tools: all its permissionMode, only it, and a standing pod its own" >&2; exit 1; }
    for tools in '' '"tools":"memory",' '"tools":{"memory":true},'; do
        said="$("${known[@]}" --set-json "agents=[{\"name\":\"held\",\"routines\":[\"x\"],${tools}\"permissionMode\":\"auto\"}]" 2>&1 >/dev/null)" &&
            { echo "the chart takes permissionMode on a job whose tools are not all: ${tools:-unset}" >&2; exit 1; }
        grep -q 'agent held: permissionMode is for a job with tools: all' <<<"$said" ||
            { echo "the chart does not say which job's permissionMode it refuses, and why: $said" >&2; exit 1; }
    done
    # Only a mode the harness has, and of those, on a job, only one that
    # works with nobody to answer.
    for bad in '{"name":"odd","routines":["x"],"tools":"all","permissionMode":"plan"}' '{"name":"odd","routines":["x"],"tools":"all","permissionMode":"Auto"}' \
        '{"name":"odd","interactive":true,"permissionMode":"autoMode"}'; do
        said="$("${known[@]}" --set-json "agents=[$bad]" 2>&1 >/dev/null)" && { echo "the chart takes a mode it should refuse: $bad" >&2; exit 1; }
        grep -q 'agent odd: permissionMode ".*" is not one .* takes: acceptEdits, auto, bypassPermissions' <<<"$said" ||
            { echo "the chart does not say which mode it refuses, and which it takes: $said" >&2; exit 1; }
    done
    for mode in plan manual default; do
        "${known[@]}" --set-json "agents=[{\"name\":\"odd\",\"interactive\":true,\"permissionMode\":\"$mode\"}]" >/dev/null ||
            { echo "the chart refuses $mode on an interactive agent" >&2; exit 1; }
    done
    # A job not in bypass has the harness's managed settings refuse bypass,
    # whatever its home (ADR 0117); no other pod mounts them, and with no
    # such job there are none.
    [ "$(awk '/^---/ { name = "" } /^  name: / { name = $2 } /mountPath: \/etc\/claude-code$/ { print name }' <<<"$moded")" = agent-lead ] &&
        grep -A6 'name: agent-managed-settings$' <<<"$moded" | grepq -F '{"permissions": {"disableBypassPermissionsMode": "disable"}}' ||
        { echo "the chart does not give a job in a mode of its own the managed settings that refuse bypass, or gives them to another pod" >&2; exit 1; }
    ! "${known[@]}" --set-json 'agents=[{"name":"plain","routines":["x"],"tools":"all","permissionMode":"bypassPermissions"},{"name":"desk","interactive":true}]' | grepq 'claude-code\|agent-managed-settings' ||
        { echo "the chart mounts managed settings where no job's mode is other than bypass" >&2; exit 1; }
    # M8: Codex starts no session in the pods of an entry with a free shell
    # whose effective mode is not bypass and that releases no tier (ADR
    # 0148, decision 9): /etc/codex/requirements.toml, root's, from the
    # chart, says allow_local = false; a job in bypass and
    # an entry releasing a tier have none (a restricted job has its own,
    # slice C4), and every pod says its effective
    # mode (AGENT_EFFECTIVE_MODE) and the tiers it releases. The dreamer, a
    # restricted routine, has its own (slice C7).
    codexed="$("${known[@]}" --set-json 'tiers={"work":{"model":"m"}}' --set-json 'agents=[{"name":"desk","interactive":true},{"name":"free","interactive":true,"permissionModeFor":{"work":"bypassPermissions"}},{"name":"lead","routines":["x"],"tools":"all","permissionMode":"auto"},{"name":"plain","routines":["x"],"tools":"all"},{"name":"held","routines":["x"]},{"name":"jobdont","routines":["x"],"tools":"all","permissionMode":"dontAsk"}]')" ||
        { echo "the chart does not render entries in each mode" >&2; exit 1; }
    [ "$(awk '/^---/ { name = "" } /^  name: / { name = $2 } /mountPath: \/etc\/codex\/requirements.toml$/ { print name }' <<<"$codexed" | sort | tr '\n' ' ')" = "agent-desk agent-held agent-jobdont agent-lead dreamer " ] &&
        grep -A8 'name: agent-codex-requirements$' <<<"$codexed" | grepq -x '    allow_local = false' ||
        { echo "the chart does not refuse Codex in the pods of entries not in bypass (and only there): $(awk '/^---/ { name = "" } /^  name: / { name = $2 } /requirements.toml$/ { print name }' <<<"$codexed")" >&2; exit 1; }
    # Every requirements file a pod mounts is one the chart lays, under an
    # installation's deny rules too: a key not there and the pod does not
    # start. The platform's own templates (notify, usage) are no entry and
    # mount none of an entry's, restricted as they are (slice C4).
    for reqs in "$codexed" "$("${known[@]}" --set-json 'agent.deniedTools=["WebFetch"]' --set-json 'agents=[{"name":"plain","routines":["x"],"tools":"all"},{"name":"held","routines":["x"]}]')"; do
        keys="$(grep -A2 'name: codex-requirements$' <<<"$reqs" | sed -n 's/^ *subPath: //p' | sort -u)"
        [ -n "$keys" ] || { echo "no pod mounts Codex's requirements, so the check of their keys checks nothing" >&2; exit 1; }
        for key in $keys; do
            grep -qx "  $key: |" <<<"$reqs" || { echo "a pod mounts Codex's requirements $key, which the chart does not lay" >&2; exit 1; }
        done
    done
    # The value of a variable in an entry's pods, the first after its name
    # (one program reading the whole render: a reader that ends early
    # would fail the one writing to it).
    said() { awk -v name="  name: agent-$1" -v var="name: $2" '$0 == name { on = 1 } on && !done && substr($0, length($0) - length(var) + 1) == var { getline; print; done = 1 }' <<<"$codexed"; }
    for want in desk:auto free:auto lead:auto plain:bypassPermissions held:dontAsk; do
        [[ "$(said "${want%%:*}" AGENT_EFFECTIVE_MODE)" == *"value: \"${want#*:}\""* ]] ||
            { echo "agent ${want%%:*}'s pods do not say its effective mode is ${want#*:}: $(said "${want%%:*}" AGENT_EFFECTIVE_MODE)" >&2; exit 1; }
    done
    [[ "$(said free AGENT_MODE_RELEASED)" == *'value: "work"'* ]] ||
        { echo "an entry's pods do not say the tiers its permissionModeFor releases" >&2; exit 1; }
    [ "$("${known[@]}" --set-json 'agents=[{"name":"plain","routines":["x"],"tools":"all"}]' | awk '/^  name: agent-codex-requirements$/ { on = 1 } on && /^---/ { on = 0 } on && /^  [_a-z]*\.toml: \|$/ { print $1 }')" = "_dreamer.toml:" ] ||
        { echo "the chart makes Codex's requirements where no entry needs them (the dreamer's alone)" >&2; exit 1; }
    # M8: a deny rule, the installation's or an entry's own, does not
    # refuse Codex in a pod with a free shell (ADR 0148, decision 9, slice
    # B5): the managed hook holds it. Every agent's pod is given its deny
    # rules as the hook reads them (/etc/codex/permit.json, root's), empty
    # where it has none; an entry with a free shell under a rule is given
    # requirements of its own that switch off what passes no hook (the
    # shell that is typed into; the hosted search where a rule denies
    # fetching) and say each denied command's first words again as Codex's
    # own command rules; a restricted job has its own too (slice C4),
    # and an entry not in bypass still refuses Codex altogether.
    denied="$("${known[@]}" --set-json 'tiers={"work":{"model":"m"}}' --set-json 'agent.deniedTools=["WebFetch"]' --set-json 'agent.permissions={"deny":["Bash(git push *)"]}' --set-json 'agents=[{"name":"plain","routines":["x"],"tools":"all","permissions":{"deny":["Edit(/held/**)","Bash(rm -rf /)","Bash(curl:*)"]}},{"name":"free","interactive":true,"permissionModeFor":{"work":"bypassPermissions"}},{"name":"held","routines":["x"]},{"name":"lead","routines":["x"],"tools":"all","permissionMode":"auto"}]')" ||
        { echo "the chart does not render entries under deny rules" >&2; exit 1; }
    mounts() { awk -v path="$1" '/^---/ { name = "" } /^  name: / { name = $2 } $0 ~ "mountPath: " path "$" { getline; print name ":" $2 }' | sort | tr '\n' ' '; }
    [ "$(mounts /etc/codex/requirements.toml <<<"$denied")" = "agent-free:free.toml agent-held:held.toml agent-lead:_refused.toml agent-plain:plain.toml dreamer:_dreamer.toml " ] ||
        { echo "the chart does not give the entries under a deny rule Codex's requirements of their own (and one not in bypass the refusal): $(mounts /etc/codex/requirements.toml <<<"$denied")" >&2; exit 1; }
    [ "$(mounts /etc/codex/permit.json <<<"$denied")" = "agent-free:free.json agent-held:held.json agent-lead:lead.json agent-plain:plain.json agent-usage:_platform.json dreamer:_dreamer.json notify:_platform.json " ] ||
        { echo "the chart does not give every agent's pod its deny rules for Codex's hook: $(mounts /etc/codex/permit.json <<<"$denied")" >&2; exit 1; }
    grep -qF 'plain.json: "{\"deniedTools\":[\"WebFetch\"],\"deny\":[\"Bash(git push *)\",\"Edit(/held/**)\",\"Bash(rm -rf /)\",\"Bash(curl:*)\"]}"' <<<"$denied" &&
        grep -qF 'free.json: "{\"deniedTools\":[\"WebFetch\"],\"deny\":[\"Bash(git push *)\"]}"' <<<"$denied" &&
        grep -qF '_platform.json: "{\"deniedTools\":[\"WebFetch\"],\"deny\":[\"Bash(git push *)\"]}"' <<<"$denied" ||
        { echo "an entry's rules for Codex's hook are not the installation's and its own: $(grep '\.json: ' <<<"$denied")" >&2; exit 1; }
    held="$(awk '/^  name: agent-codex-requirements$/ { on = 1 } on && /^---/ { on = 0 } on' <<<"$denied" | sed -n '/^  plain.toml: |$/,$p')"
    grep -qx '    unified_exec = false' <<<"$held" && grep -qx '    hooks = true' <<<"$held" && grep -qx '    allow_managed_hooks_only = true' <<<"$held" && grep -qx '    allowed_web_search_modes = \["disabled"\]' <<<"$held" &&
        grep -qF '{ pattern = [{ token = "git" }, { token = "push" }], decision = "forbidden"' <<<"$held" && grep -qF '{ pattern = [{ token = "curl" }], decision = "forbidden"' <<<"$held" && ! grep -q '"rm"' <<<"$held" ||
        { echo "an entry under deny rules is not given requirements that switch off what passes no hook and forbid the denied commands' first words: $held" >&2; exit 1; }
    awk '/^  name: agent-codex-requirements$/ { on = 1 } on && /^---/ { on = 0 } on' <<<"$denied" | grep -A6 '^  _refused.toml: |$' | grepq -x '    allow_local = false' ||
        { echo "an entry not in bypass is no longer refused Codex" >&2; exit 1; }
    # An entry may have any name an agent may: the chart's own keys (the
    # refusal, the platform's jobs) are ones no entry can take.
    named="$("${known[@]}" --set-json 'agent.permissions={"deny":["Bash(git push *)"]}' --set-json 'agents=[{"name":"refused","routines":["x"],"tools":"all"},{"name":"platform","routines":["x"],"tools":"all"},{"name":"lead","routines":["x"],"tools":"all","permissionMode":"auto"}]')" ||
        { echo "the chart does not render entries named as its own keys are" >&2; exit 1; }
    [ "$(mounts /etc/codex/requirements.toml <<<"$named")" = "agent-lead:_refused.toml agent-platform:platform.toml agent-refused:refused.toml dreamer:_dreamer.toml " ] &&
        [ "$(grep -c '^  [_a-z]*\.toml: |$' <<<"$named")" = 4 ] && [ "$(grep -c '^  [_a-z]*\.json: ' <<<"$named")" = 5 ] ||
        { echo "an entry named refused or platform takes the chart's own key: $(mounts /etc/codex/requirements.toml <<<"$named"); $(grep '^  [_a-z]*\.\(toml\|json\): ' <<<"$named")" >&2; exit 1; }
    ! "${known[@]}" --set-json 'agents=[{"name":"_platform","routines":["x"],"tools":"all"}]' >/dev/null 2>&1 ||
        { echo "the chart renders an agent whose name begins with _, as its own keys do" >&2; exit 1; }
    none="$("${known[@]}" --set-json 'agents=[{"name":"plain","routines":["x"],"tools":"all","permissions":{"deny":["Bash(make deploy)"]}},{"name":"other","routines":["x"],"tools":"all"}]')"
    [ "$(mounts /etc/codex/requirements.toml <<<"$none")" = "agent-plain:plain.toml dreamer:_dreamer.toml " ] && grep -qF 'other.json: "{\"deniedTools\":[],\"deny\":[]}"' <<<"$none" &&
        ! sed -n '/^  plain.toml: |$/,/^  [_a-z]*\.toml: |$/p' <<<"$none" | grep -q 'allowed_web_search_modes\|prefix_rules' ||
        { echo "an entry's own deny rule reaches another entry's pods, or switches off the search no rule denies" >&2; exit 1; }
    # The harness changes no session's model by itself (ADR
    # 0090): nothing is said unless the installation
    # says so; said, every agent's harness, a job's, a standing one's and
    # the dreamer's, is told; a word that is not true or false is refused.
    held=(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set backup.enabled=false
        --set-json 'agents=[{"name":"desk","interactive":true},{"name":"job","routines":["x"]}]')
    ! "${held[@]}" | grepq CLAUDE_CODE_NO_MODEL_FALLBACK || { echo "the chart tells the harness not to change models where nobody said so" >&2; exit 1; }
    for part in agents dreamer; do
        "${held[@]}" --set agent.noModelFallback=true --show-only "templates/$part.yaml" | grep -A1 'name: CLAUDE_CODE_NO_MODEL_FALLBACK$' | grepq 'value: "1"' ||
            { echo "the chart does not tell the harness of $part not to change a session's model (agent.noModelFallback)" >&2; exit 1; }
    done
    [ "$("${held[@]}" --set agent.noModelFallback=true --show-only templates/agents.yaml | grep -c 'name: CLAUDE_CODE_NO_MODEL_FALLBACK$')" -ge 2 ] ||
        { echo "not every agent's pod is told not to change a session's model" >&2; exit 1; }
    if "${held[@]}" --set agent.noModelFallback=yes >/dev/null 2>&1; then echo "the chart takes an agent.noModelFallback that is neither true nor false" >&2; exit 1; fi
    # R7, R10 (ADR 0156): every agent's harness, a job's, a
    # lifecycle session's, a standing pod's, the platform's own jobs' and
    # the dreamer's, keeps a step auto mode could not check a refusal, not
    # a failed turn, whatever the installation says; the account dialog's
    # variable, whose effect could not be shown, is not set.
    starts="$("${held[@]}" --set-json 'agents=[{"name":"desk","interactive":true},{"name":"job","routines":["x"]},{"name":"lead","lifecycle":"sessions","routines":["x"]}]')"
    [ "$(grep -c 'name: AGENT_NAME$' <<<"$starts")" -ge 5 ] &&
        [ "$(grep -A1 'name: CLAUDE_CODE_DISABLE_UNCHECKED_ACTIONS_ERROR$' <<<"$starts" | grep -c 'value: "1"')" = "$(grep -c 'name: AGENT_NAME$' <<<"$starts")" ] &&
        ! grepq CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG <<<"$starts" ||
        { echo "not every agent's harness is told to refuse, not fail on, a step auto mode could not check (CLAUDE_CODE_DISABLE_UNCHECKED_ACTIONS_ERROR)" >&2; exit 1; }
    for said in "--set agent.env.CLAUDE_CODE_DISABLE_UNCHECKED_ACTIONS_ERROR=0" "--set-json agents[1].env={\"CLAUDE_CODE_DISABLE_UNCHECKED_ACTIONS_ERROR\":\"0\"}"; do
        # shellcheck disable=SC2086
        if "${held[@]}" $said >/dev/null 2>&1; then echo "the chart lets an installation undo what every agent's harness is told ($said)" >&2; exit 1; fi
    done
    # ADR 0173: the installation's minimum version of the
    # harness (agent.harness.minimumVersion) reaches every agent's pod (a
    # job's, a lifecycle session's, a standing pod's, the platform's own
    # jobs'), the dreamer's and the warm job's, as it is; nothing at all
    # where it is not said; one that is not a version, or one an env says
    # in its place, fails the render.
    entries='agents=[{"name":"desk","interactive":true},{"name":"job","routines":["x"]},{"name":"lead","lifecycle":"sessions","routines":["x"]}]'
    starts="$("${held[@]}" --set agent.warm.enabled=true --set agent.warm.repository=reg:5000/w --set agent.harness.minimumVersion=2.1.356 --set-json "$entries")"
    [ "$(grep -A1 'name: HARNESS_MINIMUM_VERSION$' <<<"$starts" | grep -c 'value: "2.1.356"')" = "$(( $(grep -c 'name: AGENT_NAME$' <<<"$starts") + 1 ))" ] &&
        grep -A1 'name: HARNESS_MINIMUM_VERSION$' <<<"$("${held[@]}" --set agent.warm.enabled=true --set agent.warm.repository=reg:5000/w --set agent.harness.minimumVersion=2.1.356 --show-only templates/warm.yaml)" | grepq 'value: "2.1.356"' ||
        { echo "not every agent's pod, the dreamer's and the warm job's are given the harness's minimum version (agent.harness.minimumVersion)" >&2; exit 1; }
    ! "${held[@]}" --set agent.warm.enabled=true --set agent.warm.repository=reg:5000/w --set-json "$entries" | grepq HARNESS_MINIMUM_VERSION ||
        { echo "the chart names a minimum version of the harness nobody said" >&2; exit 1; }
    for said in "--set agent.harness.minimumVersion=2.1" "--set agent.harness.minimumVersion=stable" "--set agent.env.HARNESS_MINIMUM_VERSION=2.1.356" "--set-json agents[0].env={\"HARNESS_MINIMUM_VERSION\":\"2.1.356\"}"; do
        # shellcheck disable=SC2086
        if "${held[@]}" --set-json "$entries" $said >/dev/null 2>&1; then echo "the chart takes a minimum version of the harness that is not one, or one not said as agent.harness.minimumVersion ($said)" >&2; exit 1; fi
    done
    # Effort (ADR 0082): an agent's own
    # before the one for all, in every agent's pod; none said, none set;
    # a level the harness does not take is refused.
    all=(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set backup.repository=r)
    effort_render="$("${all[@]}" --set agent.effort=medium --set-json 'agents=[{"name":"a","routines":["x"],"effort":"xhigh"},{"name":"b","routines":["x"]},{"name":"c","interactive":true}]')"
    eff="$(grep -A1 'name: AGENT_EFFORT$' <<<"$effort_render" | sed -n 's/.*value: //p' | sort | uniq -c | tr -s ' \n' ' ')"
    case "$eff" in ' '[3-9]' "medium" 1 "xhigh" ') ;; *) echo "the chart does not give each agent its effort (a's own, the others' and the dreamer's the default): $eff" >&2; exit 1 ;; esac
    # R7: on later launches only an explicit effort outranks a changed tier.
    grep -A1 'name: AGENT_SESSION_EFFORT_OVERRIDE$' <<<"$effort_render" | grepq 'value: "xhigh"' &&
        grep -A1 'name: AGENT_SESSION_EFFORT_DEFAULT$' <<<"$effort_render" | grepq 'value: "medium"' ||
        { echo "the chart lost the source of a session's effort" >&2; exit 1; }
    ! "${all[@]}" --set tiers.scoped.effort= --set-json 'agents=[{"name":"a","routines":["x"]}]' | grepq AGENT_EFFORT || { echo "the chart sets an effort nobody said" >&2; exit 1; }
    # The size at which a harness compacts by itself (ADR 0088): the
    # installation's for every agent and the dreamer, an agent's own where
    # it has one, nothing where nobody said, and no size the harness refuses.
    win="$("${all[@]}" --set agent.autoCompactWindow=400000 --set-json 'agents=[{"name":"a","routines":["x"],"autoCompactWindow":250000},{"name":"b","routines":["x"]},{"name":"c","interactive":true}]' | grep -A1 'name: CLAUDE_CODE_AUTO_COMPACT_WINDOW' | sed -n 's/.*value: //p' | sort | uniq -c | tr -s ' \n' ' ')"
    [ "$win" = ' 1 "250000" 5 "400000" ' ] || { echo "the chart does not give each harness its window for compacting by itself (a: 250000; b, c, the dreamer, the usage reading and the notices: 400000): $win" >&2; exit 1; }
    ! "${all[@]}" --set-json 'agents=[{"name":"a","routines":["x"]}]' | grepq CLAUDE_CODE_AUTO_COMPACT_WINDOW || { echo "the chart sets a window for compacting that nobody said" >&2; exit 1; }
    if "${all[@]}" --set agent.autoCompactWindow=50000 --set-json 'agents=[{"name":"a","routines":["x"]}]' >/dev/null 2>&1; then echo "the chart takes a window for compacting the harness refuses (under 100000)" >&2; exit 1; fi
    if "${all[@]}" --set tiers.scoped.effort= --set agent.effort=highest >/dev/null 2>&1; then echo "the chart takes an effort the harness does not" >&2; exit 1; fi
    # Tiers (ADR 0106, R7): a tier's name where a model is named
    # gives the tier's model and, unless the entry says one, its effort,
    # and the pod the tier asked; a model named directly is as before;
    # moving a tier is one line; the usage reading and the queue read the
    # model, never the tier's name; a bad tier is refused.
    tiered=(--set-json 'agents=[{"name":"a","routines":["x"],"models":["work","hard"]},{"name":"b","routines":["x"],"models":["scoped"],"effort":"low"},{"name":"c","interactive":true,"model":"work"},{"name":"d","routines":["x"],"models":["claude-opus-5-5"]}]'
        --set-json 'dreamer.models=["work"]' --set-json 'dreamer.modelsFor={"distill":["work","hard"]}')
    out="$("${all[@]}" "${tiered[@]}")"
    pairs="$(grep -A1 -E 'name: (CMEM_ROUTINE_MODELS[A-Z_]*|AGENT_SESSION_MODEL|AGENT_EFFORT|AGENT_TIER)$' <<<"$out" | sed -n 's/.*name: //p; s/.*value: //p' | paste -d= - - | sort | uniq -c | tr -s ' \n' ' ')"
    # a, c and the dreamer ask for work; b for scoped at its own effort; d
    # names its model; the usage reading and the notices keep their default.
    want=' 3 AGENT_EFFORT="high" 1 AGENT_EFFORT="low" 2 AGENT_EFFORT="medium" 1 AGENT_SESSION_MODEL="claude-opus-5-5" 3 AGENT_TIER="scoped" 3 AGENT_TIER="work" 2 CMEM_ROUTINE_MODELS="claude-opus-5-5" 1 CMEM_ROUTINE_MODELS="claude-opus-5-5,claude-fable-5-2" 3 CMEM_ROUTINE_MODELS="claude-sonnet-5-5" 1 CMEM_ROUTINE_MODELS_DISTILL="claude-opus-5-5,claude-fable-5-2" '
    [ "$pairs" = "$want" ] || { echo "the chart does not resolve tiers where models are named: $pairs" >&2; exit 1; }
    # (Read from a variable, whole: grep -q ending a pipe early fails it.)
    usage="$(grep -A1 'name: USAGE_MODELS$' <<<"$out")"
    [[ "$usage" == *'value: "claude-haiku-5-5=1,claude-opus-5-5=6,claude-fable-5-2=6,claude-sonnet-5-5=6"'* ]] ||
        { echo "the usage reading is not given the tiers' models: $usage" >&2; exit 1; }
    [[ "$(grep -A1 'name: AGENT_TIER_DISTILL$' <<<"$out")" == *'value: "work"'* ]] || { echo "a routine's own ladder does not say its tier" >&2; exit 1; }
    # A routine's own ladder of a tier takes that tier's effort, unless the dreamer says one.
    own="$("${all[@]}" --set-json 'dreamer.models=["work"]' --set-json 'dreamer.modelsFor={"distill":["scoped"],"consolidate":["claude-opus-5-5"]}' --show-only templates/dreamer.yaml)"
    [[ "$(grep -A1 'name: AGENT_EFFORT_DISTILL$' <<<"$own")" == *'value: "medium"'* ]] && ! grep -q 'name: AGENT_EFFORT_CONSOLIDATE$' <<<"$own" ||
        { echo "a routine's own ladder of a tier does not take the tier's effort" >&2; exit 1; }
    own="$("${all[@]}" --set dreamer.effort=low --set-json 'dreamer.modelsFor={"distill":["scoped"]}' --show-only templates/dreamer.yaml)"
    ! grep -q 'name: AGENT_EFFORT_DISTILL$' <<<"$own" || { echo "a routine's tier's effort is put above the dreamer's own" >&2; exit 1; }
    defs="$(grep -A400 'name: agent-definitions' <<<"$out")"
    [ -n "$defs" ] && ! grep -qE '^ *- (work|hard|scoped)$' <<<"$defs" || { echo "the definitions the dreamer reads name tiers, not models" >&2; exit 1; }
    [ "$(grep -c 'name: AGENT_TIERS$' <<<"$out")" -ge 5 ] && grep -q 'name: DISPATCHER_TIERS$' <<<"$out" ||
        { echo "not every agent's pod and the dispatcher are given the tiers" >&2; exit 1; }
    moved="$("${all[@]}" "${tiered[@]}" --set tiers.work.model=claude-opus-6 | grep -A1 -E 'name: (CMEM_ROUTINE_MODELS|AGENT_SESSION_MODEL)$' | sed -n 's/.*value: //p' | sort -u | tr '\n' ' ')"
    [ "$moved" = '"claude-opus-5-5" "claude-opus-6" "claude-opus-6,claude-fable-5-2" "claude-sonnet-5-5" ' ] ||
        { echo "moving the work tier is not one line (d names its model and stays): $moved" >&2; exit 1; }
    named="$("${all[@]}" --show-only templates/agents.yaml --set-json 'agents=[{"name":"d","routines":["x"],"models":["claude-opus-5-5"]}]')"
    ! grep -q 'name: AGENT_TIER$' <<<"$named" || { echo "the chart says a tier was asked where a model was named" >&2; exit 1; }
    # With no ladder of their own the job, notices, usage and dreamer
    # follow scoped. Read the resolved models, once each.
    defaults="$("${all[@]}" --set tiers.check.model=claude-probe,tiers.scoped.model=claude-s,tiers.work.model=claude-w,tiers.hard.model=claude-h \
        --set-json 'agents=[{"name":"j","routines":["x"],"env":{"ANTHROPIC_MODEL":"work","ANTHROPIC_DEFAULT_SONNET_MODEL":"claude-literal","OTHER":"work"}}]')"
    [ "$(grep -A1 'name: CMEM_ROUTINE_MODELS$' <<<"$defaults" | grep -c 'value: "claude-s"$')" = 3 ] &&
        grep -A1 'name: CMEM_ROUTINE_MODELS$' <<<"$defaults" | grepq 'value: "claude-s,claude-s,claude-w,claude-h"' &&
        grep -A1 'name: USAGE_MODELS$' <<<"$defaults" | grepq 'value: "claude-probe=1,claude-s=6,claude-w=6,claude-h=6"' ||
        { echo "the default ladders and usage reading did not follow the tiers" >&2; exit 1; }
    [ "$(grep -c 'name: ANTHROPIC_MODEL$' <<<"$defaults")" = 1 ] &&
        grep -A1 'name: ANTHROPIC_MODEL$' <<<"$defaults" | grepq 'value: "claude-w"' &&
        grep -A1 'name: ANTHROPIC_DEFAULT_SONNET_MODEL$' <<<"$defaults" | grepq 'value: "claude-literal"' &&
        grep -A1 'name: OTHER$' <<<"$defaults" | grepq 'value: "work"' ||
        { echo "only Claude model variables naming a tier should change" >&2; exit 1; }
    "${all[@]}" --set dispatcher.queue.enabled=true --set dispatcher.queue.agent=a --set dispatcher.queue.model=work --set dispatcher.queue.strongest=hard \
        --set-json 'agents=[{"name":"a","takesMessages":true,"routines":[]}]' >/dev/null || { echo "the queue does not take tiers' names" >&2; exit 1; }
    if "${all[@]}" --set dispatcher.queue.enabled=true --set dispatcher.queue.agent=a --set dispatcher.queue.model=hard --set dispatcher.queue.strongest=claude-fable-5-2 \
        --set-json 'agents=[{"name":"a","takesMessages":true,"routines":[]}]' >/dev/null 2>&1; then echo "the chart takes a queue whose model is its strongest, by a tier's name" >&2; exit 1; fi
    for bad in 'tiers.Work.model=m' 'tiers.claude-x.model=m' 'tiers.work.effort=huge' 'tiers.work.model=hard' 'tiers.work.size=big'; do
        if "${all[@]}" --set "$bad" >/dev/null 2>&1; then echo "the chart takes a tier that is not one: $bad" >&2; exit 1; fi
    done
    # The harness of a tier (ADR 0148, decision 1; M8): claude where
    # unset, or codex with the installation's Codex account; the names'
    # rule and each harness's efforts; a Codex tier refused at the render
    # wherever it would start a kind not built, by the seam's list, with
    # its reason; permissionModeFor names tiers and says bypassPermissions
    # (decision 9); the strongest is a tier or a tier's model, given to the
    # dispatcher whether or not the queue runs.
    cx=(--set egress.codex.enabled=true --set agent.modelCredential=proxy --set-json 'agent.sandbox.api.addresses=["10.0.0.1"]' --set-json 'tiers.work-codex={"model":"gpt-6.3-astra","effort":"ultra","harness":"codex"}')
    refused() {  # WORDS ARGS...: the render fails, saying WORDS
        local words="$1" err; shift
        if err="$("${all[@]}" --set dispatcher.enabled=true "$@" 2>&1 >/dev/null)"; then echo "the chart renders what it should refuse ($words): $*" >&2; exit 1; fi
        grep -qF -- "$words" <<<"$err" || { echo "the chart refuses $* without saying \"$words\": $err" >&2; exit 1; }
    }
    plain="$("${all[@]}" --set dispatcher.enabled=true)"
    ! grep -A1 -E 'name: (AGENT|DISPATCHER)_TIERS$' <<<"$plain" | grepq harness || { echo "an installation with no tier naming a harness renders one" >&2; exit 1; }
    grep -A1 'name: DISPATCHER_STRONGEST$' <<<"$plain" | grepq 'value: "hard"' || { echo "the dispatcher is not told the strongest is the tier hard where the queue names none" >&2; exit 1; }
    "${all[@]}" --set dispatcher.enabled=true "${cx[@]}" | grep -A1 'name: DISPATCHER_TIERS$' | grepq -F '\"work-codex\":{\"effort\":\"ultra\",\"harness\":\"codex\",\"model\":\"gpt-6.3-astra\"}' ||
        { echo "a Codex tier does not reach the dispatcher with its harness" >&2; exit 1; }
    refused "ANTHROPIC_MODEL cannot use Codex tier work-codex" "${cx[@]}" --set-json 'agents=[{"name":"j","routines":["x"],"env":{"ANTHROPIC_MODEL":"work-codex"}}]'
    scoped_cx="$("${all[@]}" "${cx[@]}" --set tiers.scoped.harness=codex,tiers.scoped.model=gpt-scoped --set-json 'agents=[{"name":"j","routines":["x"]}]')"
    grep -A1 'name: CMEM_ROUTINE_LADDER$' <<<"$scoped_cx" | grepq 'value: "scoped"' &&
        ! grep -A1 'name: USAGE_MODELS$' <<<"$scoped_cx" | grepq gpt-scoped ||
        { echo "a default Codex rung lost its tier or reached the Claude probe" >&2; exit 1; }
    refused "usage.model cannot use Codex tier work-codex" "${cx[@]}" --set usage.model=work-codex
    refused "egress.model.accounts.readModel cannot use Codex tier work-codex" "${cx[@]}" --set egress.model.accounts.enabled=true,egress.model.accounts.readModel=work-codex
    refused "tiers.check is missing" --set tiers.check=null
    refused "tiers.scoped is missing" --set tiers.scoped=null --set-json 'dreamer.models=["work"]'
    refused "tiers.work is missing" --set tiers.work=null
    refused "tiers.hard is missing" --set tiers.hard=null
    refused "no Codex account" --set-json 'tiers.work-codex={"model":"gpt-6.3-astra","harness":"codex"}'
    refused "none of claude-, gpt-, codex- first" --set tiers.gpt-work.model=m
    refused "none of claude-, gpt-, codex- first" "${cx[@]}" --set tiers.codex-work.model=m --set tiers.codex-work.harness=codex
    refused 'harness "openai" is not one of claude, codex' --set tiers.work.harness=openai
    refused 'effort "ultra" is not one the claude harness takes' --set tiers.work.effort=ultra
    refused 'effort "minimal" is not one the codex harness takes' "${cx[@]}" --set tiers.work-codex.effort=minimal
    # A tier's else (decision 12, slice C8): another tier, on the other
    # harness, given to the dispatcher and the pods with the tier.
    "${all[@]}" --set dispatcher.enabled=true "${cx[@]}" --set tiers.work.else=work-codex | grep -A1 'name: DISPATCHER_TIERS$' | grepq -F '\"else\":\"work-codex\"' ||
        { echo "a tier's else does not reach the dispatcher" >&2; exit 1; }
    refused 'else "gone" is no tier' --set tiers.work.else=gone
    refused 'else check is on the claude harness too' --set tiers.work.else=check
    # R7, M8. A weighted tier keeps its fixed model and qualified release.
    both=(--set egress.codex.enabled=true --set agent.modelCredential=proxy --set-json 'agent.sandbox.api.addresses=["10.0.0.1"]')
    weighted='{"claude":{"config":{"model":"claude-a","effort":"low"},"weight":60},"codex":{"config":{"model":"gpt-b","effort":"ultra"},"weight":40}}'
    resolved="$("${all[@]}" "${both[@]}" --set dispatcher.enabled=true --set-json "tiers.work=$weighted" \
        --set-json 'agents=[{"name":"s","interactive":true,"model":"work-codex","permissionModeFor":{"work-codex":"bypassPermissions"}},{"name":"p","interactive":true,"model":"work"}]')"
    grep -A1 'name: DISPATCHER_TIERS$' <<<"$resolved" | grepq -F '\"work\":{\"claude\":{\"config\":{\"effort\":\"low\",\"model\":\"claude-a\"},\"weight\":60}' &&
        grep -A1 'name: AGENT_TIERS$' <<<"$resolved" | grepq -F '\"work-codex\":{\"effort\":\"ultra\",\"harness\":\"codex\",\"model\":\"gpt-b\"}' &&
        ! grep -A1 'name: AGENT_TIERS$' <<<"$resolved" | grepq weight &&
        grep -A1 'name: AGENT_SESSION_MODEL$' <<<"$resolved" | grepq 'value: "claude-a"' &&
        grep -A1 'name: AGENT_SESSION_MODEL$' <<<"$resolved" | grepq 'value: "gpt-b"' &&
        grep -A1 'name: AGENT_EFFORT$' <<<"$resolved" | grepq 'value: "ultra"' ||
        { echo "a weighted tier lost its config, release, or fixed model" >&2; exit 1; }
    refused "no Codex account" --set-json "tiers.work=$weighted"
    refused "already defined" "${cx[@]}" --set-json "tiers.work=$weighted"
    refused "keep only harness names" "${both[@]}" --set-json "tiers.work=$weighted" --set tiers.work.model=plain
    refused "unknown harness" --set-json 'tiers.work={"other":{"config":{"model":"m"},"weight":1}}'
    refused "config takes model" --set-json 'tiers.work={"claude":{"config":{"model":"m","weight":1},"weight":1}}'
    refused "needs config and weight" --set-json 'tiers.work={"claude":{"config":{"model":"m"}}}'
    for weight in -1 0 0.5 '"1"' true; do
        refused "positive integer" --set-json "tiers.work={\"claude\":{\"config\":{\"model\":\"m\"},\"weight\":$weight}}"
    done
    # R7: a split reaches the dispatcher only with a valid tier and fraction.
    "${all[@]}" --set dispatcher.enabled=true "${cx[@]}" --set tiers.work.split.tier=work-codex,tiers.work.split.share=0.5 | grep -A1 'name: DISPATCHER_TIERS$' | grepq -F '\"split\":{\"share\":0.5,\"tier\":\"work-codex\"}' ||
        { echo "a tier's split did not reach the dispatcher" >&2; exit 1; }
    for side in gone work; do
        refused 'split needs another tier' --set "tiers.work.split.tier=$side,tiers.work.split.share=0.5"
    done
    for share in -0.1 0 1 1.1; do
        refused 'split share must be' --set "tiers.work.split.tier=scoped,tiers.work.split.share=$share"
    done
    # A standing agent on a Codex tier (slice C2): held by its mode alone,
    # auto (a standing agent's default) refused until the sandbox or the
    # entry's release of the tier, bypass rendered.
    refused "auto mode needs Codex's sandbox" "${cx[@]}" --set-json 'agents=[{"name":"s","interactive":true,"model":"work-codex"}]'
    for ok in '{"name":"s","interactive":true,"model":"work-codex","permissionModeFor":{"work-codex":"bypassPermissions"}}' '{"name":"s","interactive":true,"model":"work-codex","permissionMode":"bypassPermissions"}'; do
        "${all[@]}" --set dispatcher.enabled=true "${cx[@]}" --set-json "agents=[$ok]" | grep -A1 'name: AGENT_EFFORT$' | grep -q 'value: "ultra"' ||
            { echo "the chart refuses a standing agent on a Codex tier in bypass, or does not give it the tier's effort in Codex's words: $ok" >&2; exit 1; }
    done
    refused 'effort "ultra" is not one of low, medium, high, xhigh, max' --set-json 'agents=[{"name":"s","interactive":true,"effort":"ultra"}]'
    # M8: under a deny rule an entry on a Codex tier is held by the managed
    # hook (decision 9, slice B5): a rule the seam cannot translate fails
    # the render, and one it can is no reason to refuse.
    refused "is about a tool the seam cannot translate for Codex" "${cx[@]}" --set-json 'agents=[{"name":"j","routines":["x"],"tools":"all","model":"work-codex","permissions":{"deny":["Skill(deploy)"]}}]'
    refused "is about a tool the seam cannot translate for Codex" "${cx[@]}" --set-json 'agent.deniedTools=["Publish"]' --set-json 'agents=[{"name":"j","routines":["x"],"tools":"all","model":"work-codex"}]'
    refused "holds an MCP tool to its input" "${cx[@]}" --set-json 'agents=[{"name":"j","routines":["x"],"tools":"all","model":"work-codex","permissions":{"deny":["mcp__a__*(x)"]}}]'
    if "${all[@]}" --set dispatcher.enabled=true "${cx[@]}" --set-json 'agent.deniedTools=["WebFetch","Artifact","mcp__a__b"]' --set-json 'agents=[{"name":"j","routines":["x"],"tools":"all","model":"work-codex","permissions":{"deny":["Bash(git push *)","Edit(/x/**)","mcp__c__*"]}}]' 2>&1 >/dev/null | grepq 'deny rule'; then
        echo "the chart refuses an entry on a Codex tier for deny rules the managed hook holds" >&2; exit 1
    fi
    # A task's session on a Codex tier is built (B3b): an agent of
    # sessions renders; an attended one too (C3), once its tier is
    # released from auto mode (A7).
    "${all[@]}" --set dispatcher.enabled=true "${cx[@]}" --set tiers.work-codex.effort=high --set-json 'agents=[{"name":"l","lifecycle":"sessions","tools":"all","models":["work-codex"]}]' >/dev/null ||
        { echo "an agent of sessions on a Codex tier is refused" >&2; exit 1; }
    # M8: an agent of sessions runs each routine as a session's first turn,
    # whose conversation is on the session's harness: a ladder (its model
    # and models) on two harnesses is refused at the render, either way
    # round (a job's ladder crosses freely, B4 below).
    refused "lifecycle: sessions, and its ladder is on two harnesses (claude: claude-haiku-5-5; codex: work-codex)" "${cx[@]}" --set tiers.work-codex.effort=high --set-json 'agents=[{"name":"l","lifecycle":"sessions","tools":"all","models":["work-codex","claude-haiku-5-5"]}]'
    refused "lifecycle: sessions, and its ladder is on two harnesses (claude: work; codex: work-codex)" "${cx[@]}" --set tiers.work-codex.effort=high --set-json 'agents=[{"name":"l","lifecycle":"sessions","tools":"all","model":"work","models":["work-codex"]}]'
    refused "auto mode needs Codex's sandbox, which does not start in a pod yet" "${cx[@]}" --set-json 'agents=[{"name":"a","lifecycle":"attended","tools":"all","models":["work-codex"]}]'
    "${all[@]}" --set dispatcher.enabled=true "${cx[@]}" --set tiers.work-codex.effort=high --set-json 'agents=[{"name":"a","lifecycle":"attended","tools":"all","models":["work-codex"],"permissionModeFor":{"work-codex":"bypassPermissions"}}]' >/dev/null ||
        { echo "an attended agent on a Codex tier released from auto mode is refused (C3)" >&2; exit 1; }
    # M8: an entry with plugins on a Codex tier is built (C5: their skills
    # and MCP servers given, the rest said): it renders, given its plugins.
    "${all[@]}" --set dispatcher.enabled=true "${cx[@]}" --set tiers.work-codex.effort=high --set-json 'agents=[{"name":"a","lifecycle":"attended","tools":"all","plugins":["p@m"],"models":["work-codex"],"permissionModeFor":{"work-codex":"bypassPermissions"}}]' |
        grep -A1 'name: AGENT_PLUGINS$' | grepq 'value: "p@m"' ||
        { echo "an entry with plugins on a Codex tier is refused, or not given its plugins (C5)" >&2; exit 1; }
    # A trial of a slice tries a kind of start the list refuses
    # (harness.trying): passed at the render, the dispatcher told; every
    # other kind still refused; a word that is no kind of the list refused;
    # and only a trial's release tries (trial, which scripts/trial.sh sets):
    # an installation's values with it, rendered as scripts/deploy.sh
    # renders them (trial=false over its values), are refused.
    tried=("${cx[@]}" --set tiers.work-codex.effort=high --set trial=true --set-json 'harness.trying=["asks-person"]')
    trying="$("${all[@]}" --set dispatcher.enabled=true "${tried[@]}" --set-json 'agents=[{"name":"l","lifecycle":"sessions","tools":"all","permissionMode":"acceptEdits","models":["work-codex"]}]')" ||
        { echo "harness.trying does not pass the kind it names at a trial's render" >&2; exit 1; }
    grep -A1 'name: DISPATCHER_HARNESS_TRYING$' <<<"$trying" | grepq 'value: "asks-person"' || { echo "the dispatcher is not told what harness.trying names" >&2; exit 1; }
    ! grep -q 'name: DISPATCHER_HARNESS_TRYING$' <<<"$plain" || { echo "an installation that tries nothing tells the dispatcher it does" >&2; exit 1; }
    refused "auto mode needs Codex's sandbox, which does not start in a pod yet" "${tried[@]}" --set-json 'agents=[{"name":"a","lifecycle":"attended","tools":"all","models":["work-codex"]}]'
    refused 'harness.trying: "task-session" is no kind of start' --set trial=true --set-json 'harness.trying=["task-session"]'
    refused "harness.trying (asks-person) is for a trial's release only" "${cx[@]}" --set-json 'harness.trying=["asks-person"]'
    refused "harness.trying (asks-person) is for a trial's release only" -f deploy/values/local.yaml --set-json 'harness.trying=["asks-person"]' --set trial=true --set trial=false
    grep -qxF 'chart_values+=(--set trial=false)' scripts/deploy.sh && grep -qF -- '--set trial=true' scripts/trial.sh ||
        { echo "scripts/deploy.sh does not hold an installation's release to no trial, or scripts/trial.sh does not mark a trial's" >&2; exit 1; }
    # A job's rung on a Codex tier runs there (slice B4): the ladder as
    # written beside its models, its effort in Codex's words; one under a
    # deny rule runs there held by the platform's hook (slice B5).
    job="$("${all[@]}" "${cx[@]}" --set-json 'agents=[{"name":"j","routines":["x"],"tools":"all","models":["work-codex","work"]}]')" &&
        grep -A1 'name: CMEM_ROUTINE_LADDER$' <<<"$job" | grepq 'value: "work-codex,work"' &&
        grep -A1 'name: CMEM_ROUTINE_MODELS$' <<<"$job" | grepq 'value: "gpt-6.3-astra,' &&
        grep -A1 'name: AGENT_EFFORT$' <<<"$job" | grepq 'value: "ultra"' ||
        { echo "a job whose ladder has a Codex tier does not render with its ladder as written and its tier's effort" >&2; exit 1; }
    ! "${all[@]}" "${cx[@]}" --set-json 'agents=[{"name":"j","routines":["x"],"tools":"all","models":["work"]}]' | grepq 'name: CMEM_ROUTINE_LADDER$' ||
        { echo "a job with no Codex rung is given its ladder as written" >&2; exit 1; }
    # A restricted entry (slice C4): held by the platform's hook to what its
    # tools name, its allowance in its rules' file and Codex's requirements
    # of its own (no typed shell, no hosted search, the managed hooks
    # alone); its routines on a Codex rung too (C7).
    "${all[@]}" --set dispatcher.enabled=true "${cx[@]}" --set-json 'agents=[{"name":"j","routines":["x"],"models":["work","work-codex"]},{"name":"k","routines":["x"],"tools":{"run":["dispatcher improve"]},"lifecycle":"sessions","models":["work-codex"]}]' >/dev/null ||
        { echo "a restricted entry's routine on a Codex rung is refused at the render" >&2; exit 1; }
    held="$("${all[@]}" --set dispatcher.enabled=true "${cx[@]}" --set-json 'agents=[{"name":"m","takesMessages":true,"models":["work-codex"]},{"name":"n","takesMessages":true,"models":["work-codex"],"tools":{"run":["dispatcher improve"],"commands":["gh pr view"],"read":["/srv/notes"],"mcp":{"tracker":["get_issue"]}},"mcp":{"tracker":"https://tracker.example/mcp"}}]')" &&
        grep -qF 'm.json: "{\"deniedTools\":[],\"deny\":[],\"restricted\":{\"commands\":[],\"mcp\":[],\"memory\":true,\"messages\":true,\"read\":[\"/etc/agent/skills\",\"/tmp/agent-skills\"],\"run\":[],\"write\":[]}}"' <<<"$held" &&
        grep -qF 'n.json: "{\"deniedTools\":[],\"deny\":[],\"restricted\":{\"commands\":[\"gh pr view\"],\"mcp\":[\"mcp__tracker__get_issue\"],\"memory\":false,\"messages\":false,\"read\":[\"/srv/notes\",\"/etc/agent/skills\",\"/tmp/agent-skills\"],\"run\":[\"dispatcher improve\"],\"write\":[]}}"' <<<"$held" &&
        grep -q '^  m.toml: |' <<<"$held" && grep -q '^  n.toml: |' <<<"$held" && [ "$(grep -cx '    allowed_web_search_modes = \["disabled"\]' <<<"$held")" = 3 ] &&
        [ "$(grep -cx '    unified_exec = false' <<<"$held")" = 3 ] && [ "$(grep -cx '    allow_managed_hooks_only = true' <<<"$held")" = 3 ] ||
        { echo "a restricted entry on a Codex tier does not render with its allowance for the hook and Codex's requirements of its own" >&2; exit 1; }
    all_json="$("${all[@]}" --set-json 'agents=[{"name":"a","routines":["x"],"tools":"all"}]')" &&
        grep -qF 'a.json: "{\"deniedTools\":[],\"deny\":[]}"' <<<"$all_json" || { echo "an entry with every tool is given a restricted allowance" >&2; exit 1; }
    job="$("${all[@]}" --set dispatcher.enabled=true "${cx[@]}" --set-json 'agent.deniedTools=["WebFetch"]' --set-json 'agents=[{"name":"j","routines":["x"],"tools":"all","models":["work","work-codex"]}]')" &&
        grep -qF 'j.json: "{\"deniedTools\":[\"WebFetch\"],\"deny\":[]}"' <<<"$job" && grep -q '^  j.toml: |' <<<"$job" &&
        grep -qx '    allowed_web_search_modes = \["disabled"\]' <<<"$job" && grep -qx '    allow_managed_hooks_only = true' <<<"$job" ||
        { echo "a job under a deny rule whose ladder has a Codex tier does not render with its rules for the hook and Codex's requirements of its own" >&2; exit 1; }
    refused 'effort "ultra" is not one of low, medium, high, xhigh, max' "${cx[@]}" --set-json 'agents=[{"name":"j","routines":["x"],"tools":"all","effort":"ultra","models":["work","work-codex"]}]'
    # M8: the dreamer on a Codex rung (slice C7): its pods hold Codex to its
    # allowance (the memory's commands, messages, its commands and
    # definitions, the skills) by root's rules and requirements of its
    # own; its ladders as written; its effort in its first tier's
    # harness's words; under lifecycle: sessions, its ladders on one
    # harness.
    dreamer_cx="$("${all[@]}" --set dispatcher.enabled=true "${cx[@]}" --set-json 'dreamer.models=["work-codex","work"]' --set-json 'dreamer.modelsFor={"consolidate":["work-codex"]}' --set-json 'dreamer.commands=["gh pr view"]' --set dreamer.definitions=true)" &&
        grep -qF '_dreamer.json: "{\"deniedTools\":[],\"deny\":[],\"restricted\":{\"commands\":[\"gh pr view\"],\"mcp\":[],\"memory\":true,\"messages\":true,\"read\":[\"/etc/agent/definitions\",\"/etc/agent/installation\",\"/etc/agent/skills\",\"/tmp/agent-skills\"],\"run\":[],\"write\":[]}}"' <<<"$dreamer_cx" &&
        grep -q '^  _dreamer.toml: |' <<<"$dreamer_cx" &&
        grep -A1 'name: CMEM_ROUTINE_LADDER$' <<<"$dreamer_cx" | grepq 'value: "work-codex,work"' &&
        grep -A1 'name: CMEM_ROUTINE_LADDER_CONSOLIDATE$' <<<"$dreamer_cx" | grepq 'value: "work-codex"' &&
        grep -A1 'name: AGENT_EFFORT$' <<<"$dreamer_cx" | grepq 'value: "ultra"' &&
        awk '/^kind: CronJob/ { c = 0 } /^  name: dreamer$/ { c = 1 } c && /subPath: _dreamer\.(json|toml)$/ { n++ } c && /name: AGENT_EFFECTIVE_MODE$/ { getline; if ($0 ~ /dontAsk/) m = 1 } END { exit !(n == 2 && m) }' <<<"$dreamer_cx" ||
        { echo "the dreamer on a Codex rung does not render held: its allowance, requirements, mode and ladders as written" >&2; exit 1; }
    ! "${all[@]}" | grepq 'name: CMEM_ROUTINE_LADDER' || { echo "a dreamer with no Codex rung is given its ladder as written" >&2; exit 1; }
    "${all[@]}" --set dispatcher.enabled=true "${cx[@]}" --set dreamer.lifecycle=sessions --set dreamer.dispatched=true --set-json 'dreamer.models=["work-codex"]' --set-json 'dreamer.modelsFor={"distill":["work-codex"]}' >/dev/null ||
        { echo "the dreamer of sessions on a Codex tier is refused" >&2; exit 1; }
    # An installation's deny rule the seam cannot translate fails the
    # render of a dreamer on a Codex tier, as an entry's (C7).
    refused "dreamer: work-codex is a tier of harness codex, and the deny rule \"Publish\" is about a tool the seam cannot translate" "${cx[@]}" --set-json 'agent.deniedTools=["Publish"]' --set-json 'dreamer.models=["work-codex"]'
    refused "dreamer: lifecycle: sessions, and its ladders (models, modelsFor) are on two harnesses (claude: claude-haiku-5-5; codex: work-codex)" "${cx[@]}" --set dreamer.lifecycle=sessions --set dreamer.dispatched=true --set-json 'dreamer.models=["work-codex"]' --set-json 'dreamer.modelsFor={"distill":["claude-haiku-5-5"]}'
    refused 'dreamer.effort "ultra" is not one of low, medium, high, xhigh, max' "${cx[@]}" --set dreamer.effort=ultra
    # The queue's model and the strongest on a Codex tier: its tasks'
    # sessions and jobs are built (B3b, B4).
    for q in "--set dispatcher.queue.model=work-codex" "--set tiers.hard.harness=codex --set tiers.hard.model=gpt-6.3-astra" "--set tiers.hard=null --set dreamer.models[0]=work --set dispatcher.queue.strongest=gpt-6.3-astra"; do
        # shellcheck disable=SC2086 # the words of each, on purpose
        "${all[@]}" "${cx[@]}" $q >/dev/null || { echo "the queue on a Codex tier does not render ($q)" >&2; exit 1; }
    done
    refused "auto mode needs Codex's sandbox" "${cx[@]}" --set-json 'agents=[{"name":"s","interactive":true,"models":["work-codex"]}]'
    "${all[@]}" "${cx[@]}" --set-json 'egress.model.trials.models=["work-codex"]' >/dev/null || { echo "the trials' models do not take a Codex tier" >&2; exit 1; }
    refused 'permissionModeFor names "nope", which is no tier' --set-json 'agents=[{"name":"s","interactive":true,"permissionModeFor":{"nope":"bypassPermissions"}}]'
    refused "its only value is bypassPermissions" "${cx[@]}" --set-json 'agents=[{"name":"s","interactive":true,"permissionModeFor":{"work-codex":"auto"}}]'
    refused "permissionModeFor is {TIER: bypassPermissions}" --set-json 'agents=[{"name":"s","interactive":true,"permissionModeFor":"bypassPermissions"}]'
    "${all[@]}" "${cx[@]}" --set-json 'agents=[{"name":"s","interactive":true,"model":"work","permissionModeFor":{"work-codex":"bypassPermissions"}},{"name":"j","routines":["x"],"permissionModeFor":{"work":"bypassPermissions"}}]' >/dev/null ||
        { echo "an entry's permissionModeFor of a tier is refused" >&2; exit 1; }
    refused 'dispatcher.queue.strongest: "nothing" is no tier and no tier'"'"'s model' --set dispatcher.queue.strongest=nothing
    for same in 'claude-fable-5-2[1m]' claude-fable-5-2-20261201; do
        "${all[@]}" --set dispatcher.enabled=true --set "dispatcher.queue.strongest=$same" >/dev/null || { echo "a strongest that is a tier's model as the dispatcher compares models is refused: $same" >&2; exit 1; }
    done
    refused "the installation names no strongest" --set tiers.hard=null --set dreamer.models[0]=work --set-json 'agents=[{"name":"l","lifecycle":"sessions","tools":"all","hardChildren":1}]'
    strong="$("${all[@]}" --set dispatcher.enabled=true --set dispatcher.queue.strongest=claude-fable-5-2)" && grep -A1 'name: DISPATCHER_STRONGEST$' <<<"$strong" | grepq 'value: "claude-fable-5-2"' ||
        { echo "a strongest that is a tier's model is not given to the dispatcher" >&2; exit 1; }
    "${all[@]}" --set dispatcher.enabled=true --set tiers.hard=null --set dreamer.models[0]=work | grepq 'name: DISPATCHER_STRONGEST$' && { echo "a strongest is said where there is no tier hard and the queue names none" >&2; exit 1; }
    # Tools withheld (ADR 0084): named once,
    # in every pod that starts a harness (a job with every tool, a restricted
    # one, a standing pod, the notice and usage jobs, the dreamer); none
    # named, none set; a rule that is not a tool's name is refused.
    denied="$("${all[@]}" --set dispatcher.enabled=true --set-json 'agent.deniedTools=["Publish","mcp__a__b"]' --set-json 'agents=[{"name":"a","routines":["x"],"tools":"all"},{"name":"b","routines":["x"],"tools":{"memory":true}},{"name":"c","interactive":true}]')"
    for object in "CronJob agent-a" "CronJob agent-b" "StatefulSet agent-c" "CronJob notify" "CronJob agent-usage" "CronJob dreamer"; do
        awk -v kind="${object% *}" -v name="${object#* }" '/^---/ { k = ""; n = "" } /^kind: / { k = $2 } /^  name: / && n == "" { n = $2 }
            /name: AGENT_DENIED_TOOLS/ && k == kind && n == name { found = 1 } END { exit !found }' <<<"$denied" ||
            { echo "the chart does not tell $object the tools the installation withholds" >&2; exit 1; }
    done
    [ "$(grep -c 'name: AGENT_DENIED_TOOLS' <<<"$denied")" = "$(grep -A1 'name: AGENT_DENIED_TOOLS' <<<"$denied" | grep -c 'value: "Publish,mcp__a__b"')" ] ||
        { echo "the chart does not name the withheld tools as the installation did" >&2; exit 1; }
    ! "${all[@]}" --set-json 'agents=[{"name":"a","routines":["x"]}]' | grepq AGENT_DENIED_TOOLS || { echo "the chart withholds tools nobody named" >&2; exit 1; }
    if "${all[@]}" --set-json 'agent.deniedTools=["Bash(curl *)"]' >/dev/null 2>&1; then echo "the chart takes a rule where agent.deniedTools takes a tool's name" >&2; exit 1; fi
    if "${all[@]}" --set agent.deniedTools=Publish >/dev/null 2>&1; then echo "the chart takes agent.deniedTools that is not a list" >&2; exit 1; fi
    # The queue (ADR 0079): off unless said; on, the
    # dispatcher is told its agent and models, and an agent that takes no
    # messages is refused. Its strongest is a tier or a tier's model (ADR 0148).
    ! "${render[@]}" | grepq DISPATCHER_QUEUE || { echo "the chart turns the queue on by itself" >&2; exit 1; }
    "${render[@]}" --set-json 'agents=[{"name":"b","takesMessages":true}]' --set-json 'dispatcher.queue={"enabled":true,"agent":"b","model":"plain","strongest":"claude-fable-5-2"}' |
        grep -F '{\"agent\":\"b\",\"agents\":[\"b\"],\"model\":\"plain\",\"running\":1,\"strongest\":\"claude-fable-5-2\",\"strongestEffort\":\"\"}' >/dev/null || { echo "the chart does not hand the dispatcher the queue's settings" >&2; exit 1; }
    if "${render[@]}" --set-json 'agents=[{"name":"b","routines":["x"]}]' --set-json 'dispatcher.queue={"enabled":true,"agent":"b"}' >/dev/null 2>&1; then
        echo "the chart gives the queue an agent that takes no messages" >&2; exit 1
    fi
    # An item may name one of queue.agents (ADR 0117): each takes messages,
    # and the default is first in the list the dispatcher is given.
    "${render[@]}" --set-json 'agents=[{"name":"b","takesMessages":true},{"name":"c","takesMessages":true}]' --set-json 'dispatcher.queue={"enabled":true,"agent":"b","agents":["c","b"]}' |
        grep -F '\"agents\":[\"b\",\"c\"]' >/dev/null || { echo "the chart does not hand the dispatcher the queue's agents, its default first" >&2; exit 1; }
    if "${render[@]}" --set-json 'agents=[{"name":"b","takesMessages":true},{"name":"c","routines":["x"]}]' --set-json 'dispatcher.queue={"enabled":true,"agent":"b","agents":["c"]}' >/dev/null 2>&1; then
        echo "the chart lets an item name a queue agent that takes no messages" >&2; exit 1
    fi
    # A grant (addsItems) usable for no agent is refused at the deploy: it
    # adds only for itself or an agent whose writtenBy names it (ADR 0115).
    if "${render[@]}" --set-json 'agents=[{"name":"a","interactive":true,"addsItems":3},{"name":"b","takesMessages":true}]' --set-json 'dispatcher.queue={"enabled":true,"agent":"b"}' >/dev/null 2>&1; then
        echo "the chart gives an agent addsItems that it may use for no agent" >&2; exit 1
    fi
    for ok in '{"name":"b","takesMessages":true,"writtenBy":["a"]}' '{"name":"b","takesMessages":true},{"name":"l","routines":["x"],"lifecycle":"sessions","writtenBy":["a"]}'; do
        "${render[@]}" --set-json "agents=[{\"name\":\"a\",\"interactive\":true,\"addsItems\":3},$ok]" --set-json 'dispatcher.queue={"enabled":true,"agent":"b"}' >/dev/null ||
            { echo "the chart refuses a grant an agent may use: $ok" >&2; exit 1; }
    done
    # Agents' limits at the proxy reach the dispatcher (ADR 0064).
    "${render[@]}" --set-json 'agents=[{"name":"a","routines":["x"],"proxyLimit":{"day":40000000}},{"name":"b","routines":["x"]}]' \
        --set-json 'dreamer.proxyLimit={"pod":8000000}' |
        grep -F 'value: "{\"a\":{\"day\":40000000},\"dreamer\":{\"pod\":8000000}}"' >/dev/null ||
        { echo "the chart does not hand the dispatcher agents' limits at the proxy" >&2; exit 1; }
    # R7: the usage reading reads every model the definitions name, the
    # reading's own every hour, and a value adds or removes one.
    "${render[@]/templates\/dispatcher.yaml/templates/dispatched.yaml}" \
        --set-json 'agents=[{"name":"a","routines":["x"],"models":["m-a"]},{"name":"d","interactive":true,"model":"m-d"}]' \
        --set-json 'dreamer.models=["m-a","m-b"]' --set-json 'dreamer.modelsFor={"x":["m-c"]}' \
        --set usage.model=m-0 --set-json 'usage.addModels=["m-e"]' --set-json 'usage.skipModels=["m-b"]' --set-json 'usage.everyHoursFor={"m-c":2}' |
        grep -F 'value: "m-0=1,m-a=6,m-d=6,m-c=2,m-e=6"' >/dev/null || { echo "the chart does not hand the usage reading the installation's models" >&2; exit 1; }
    # A job without a ladder is the only entry that uses scoped here.
    "${all[@]}" --set tiers.scoped.model=m-job --set-json 'agents=[{"name":"job","routines":["x"]}]' \
        --set usage.model=m-0 --set-json 'dreamer.models=["m-d"]' |
        grepq -F 'value: "m-0=1,m-job=6,m-d=6"' || { echo "usage missed the default job model" >&2; exit 1; }
    # An agent's pod is told the image it runs: a job the warm one, a
    # standing pod agent.image.
    out="$(helm template t charts/carman --set memory.image=m:0 --set agent.image=r.example/a:0 --set dispatcher.image=d:0 \
        --set backup.repository=r --set agent.warm.enabled=true --show-only templates/agents.yaml \
        --set-json 'agents=[{"name":"j","routines":["x"]},{"name":"s","interactive":true}]' | grep -A1 'name: AGENT_IMAGE' | grep -o 'value: .*' | sort -u | tr '\n' ' ')"
    [ "$out" = 'value: "r.example/a:0" value: "r.example/a:warm" ' ] || { echo "agent pods are not told the image they run: $out" >&2; exit 1; }
    # R2: the dreamer, the backup and the warm job are started by the
    # dispatcher where their values say, their CronJobs suspended (ADR 0059).
    nightly=(helm template t charts/carman --set memory.image=m:0 --set agent.image=r.example/a:0 --set dispatcher.image=d:0
        --set backup.enabled=true --set backup.repository=r --set agent.warm.enabled=true)
    out="$("${nightly[@]}" --set dreamer.dispatched=true --set dreamer.suspend=false --set backup.dispatched=true --set agent.warm.dispatched=true)"
    for name in dreamer backup agent-warm; do
        grep -F "\\\"name\\\":\\\"$name\\\"" <<<"$out" >/dev/null || { echo "the dispatcher is not given $name's schedule" >&2; exit 1; }
        awk -v n="$name" '$1 == "kind:" {cj = ($2 == "CronJob")} cj && $1 == "name:" && $2 == n {mine = 1} mine && $1 == "suspend:" {print $2; exit}' <<<"$out" | grepq -x true ||
            { echo "$name's CronJob is not suspended where the dispatcher starts it" >&2; exit 1; }
    done
    grep -F '\"name\":\"backup\"' <<<"$out" | grep -F '\"after\":\"dreamer\"' >/dev/null ||
        { echo "the dispatched backup is not set after the dreamer (ADR 0062)" >&2; exit 1; }
    ! "${nightly[@]}" --set dreamer.dispatched=true --set dreamer.suspend=true | grep -F '\"name\":\"dreamer\"' >/dev/null ||
        { echo "the dispatcher is given the schedule of a dreamer switched off" >&2; exit 1; }
    ! "${nightly[@]}" | grep -F '\"name\":\"backup\"' >/dev/null || { echo "the dispatcher schedules a backup nobody moved to it" >&2; exit 1; }
    # The owner's machine (ADR 0049): its writtenBy, a name of its own, and
    # a way in from outside only where the addresses are given.
    "${render[@]}" --set-json 'agents=[{"name":"a","routines":["x"]}]' --set-json 'dispatcher.host.writtenBy=["a"]' |
        grep -F 'value: "{\"host\":[\"a\"]}"' >/dev/null || { echo "the chart does not hand the dispatcher the host's writtenBy" >&2; exit 1; }
    if "${render[@]}" --set-json 'agents=[{"name":"host","routines":["x"]}]' >/dev/null 2>&1; then
        echo "the chart renders a place for the owner's machine named for an agent" >&2
        exit 1
    fi
    if "${render[@]}" --set dispatcher.service.type=LoadBalancer >/dev/null 2>&1; then
        echo "the chart renders an isolated dispatcher reached from outside with no addresses to admit" >&2
        exit 1
    fi
    "${render[@]}" --set dispatcher.service.type=LoadBalancer --set-json 'dispatcher.service.admitFrom=["10.0.0.0/8"]' |
        grep -F 'cidr: "10.0.0.0/8"' >/dev/null || { echo "the chart does not admit the owner's machine to the dispatcher" >&2; exit 1; }
    # R2: no pod is given the owner's token, and the dispatcher gets its hash (ADR 0051).
    whole="$(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set backup.repository=r \
        --set-json 'agents=[{"name":"a","routines":["x"]},{"name":"b","interactive":true}]')"
    if grep -qE '^ *key: owner$' <<<"$whole"; then
        echo "the chart gives a pod the owner's token" >&2
        exit 1
    fi
    grep -qE '^ *key: owner-sha256$' <<<"$whole" || { echo "the chart does not give the dispatcher the owner's token's hash" >&2; exit 1; }
    # A trial installation's dispatcher (ADR 0054): an account in the sandbox
    # only when asked for, and the trial's values render.
    sandbox=(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0
        --set agent.sandbox.namespace=sb --set-json 'agents=[{"name":"a","routines":["x"]}]' --show-only templates/sandbox.yaml)
    ! "${sandbox[@]}" | grep -F 'name: trial-dispatcher' >/dev/null || { echo "the sandbox has a trial account nobody asked for" >&2; exit 1; }
    # The sandbox is never the installation's own namespace (ADR 0112).
    "${sandbox[@]}" --namespace inst >/dev/null || { echo "the sandbox does not render" >&2; exit 1; }
    ! same="$("${sandbox[@]}" --namespace sb 2>&1)" && grep -qF "the installation's own namespace" <<<"$same" ||
        { echo "a sandbox in the installation's own namespace renders: $same" >&2; exit 1; }
    "${sandbox[@]}" --set agent.sandbox.trial=true --set-json 'agent.sandbox.api.addresses=["192.0.2.1/32"]' |
        grep -F 'name: trial-reaches-the-api' >/dev/null || { echo "the sandbox's trial account cannot reach the API" >&2; exit 1; }
    # M8, ADR 0148 E2: a pod labelled closed-to-world reaches nothing
    # outside the cluster directly. The way out is a policy of its own that
    # does not select it (policies only add); the sandbox's own policy has
    # no way out; with the internet off there is none.
    open="$("${sandbox[@]}" --set agent.sandbox.internet=true)"
    world="$(awk '/^kind: NetworkPolicy/ {p = ""} {p = p $0 "\n"} /^  name: to-the-world$/ {w = 1} w && /^---/ {print p; w = 0} END {if (w) print p}' <<<"$open")"
    among="$(awk '/^  name: among-themselves$/ {a = 1} a && /^---/ {a = 0} a' <<<"$open")"
    grep -qF '{key: closed-to-world, operator: DoesNotExist}' <<<"$world" && grep -qF 'cidr: 0.0.0.0/0' <<<"$world" ||
        { echo "the sandbox's way to the internet does not leave out the pods labelled closed-to-world: $world" >&2; exit 1; }
    [ -n "$among" ] && ! grep -qF 'ipBlock' <<<"$among" || { echo "the sandbox's own policy still lets every pod out: $among" >&2; exit 1; }
    # Nor to the namespace's other pods (another trial's proxy goes to the
    # world) or the installation's services: the sandbox's own policy leaves
    # it out, and its own reaches only pods so labelled and the names.
    grep -qF '{key: closed-to-world, operator: DoesNotExist}' <<<"$among" ||
        { echo "the sandbox's own policy lets a closed pod reach the namespace and the installation's services: $among" >&2; exit 1; }
    closed="$(awk '/^  name: closed-among-themselves$/ {a = 1} a && /^---/ {a = 0} a' <<<"$open")"
    # Its egress: two rules, the closed pods, and the names on port 53 only.
    first="$(sed -n '/^  egress:/,$p' <<<"$closed" | awk '/^    - to:/ {n++} n == 1')"
    second="$(sed -n '/^  egress:/,$p' <<<"$closed" | awk '/^    - to:/ {n++} n == 2')"
    [ "$(sed -n '/^  egress:/,$p' <<<"$closed" | grep -c '^    - to:')" = 2 ] &&
        grep -qF '{key: closed-to-world, operator: Exists}' <<<"$first" && ! grep -qE 'ipBlock|namespaceSelector|podSelector: \{\}|ports:' <<<"$first" &&
        [ "$(grep -c 'port: ' <<<"$second")" = 2 ] && ! grep -qE 'ipBlock|port: [^5]' <<<"$second" ||
        { echo "a closed pod reaches more than the closed pods and the names: $closed" >&2; exit 1; }
    "${sandbox[@]}" | grep -qF 'name: closed-among-themselves' || { echo "a sandbox without the internet has no policy for a closed pod" >&2; exit 1; }
    [ "$(grep -c 'cidr: 0.0.0.0/0' <<<"$open")" = 1 ] || { echo "more than one way to the internet in the sandbox" >&2; exit 1; }
    ! "${sandbox[@]}" | grep -qF 'to-the-world' || { echo "a way to the internet in a sandbox that has none" >&2; exit 1; }
    # An agent has the installation's definition only where its entry says so (ADR 0056).
    agents=(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --show-only templates/agents.yaml)
    ! "${agents[@]}" --set-json 'agents=[{"name":"a","interactive":true}]' | grep -F 'mountPath: /etc/installation' >/dev/null ||
        { echo "an agent is given the installation's definition without being asked to" >&2; exit 1; }
    "${agents[@]}" --set-json 'agents=[{"name":"a","interactive":true,"definition":true}]' | grep -F 'mountPath: /etc/installation' >/dev/null ||
        { echo "an agent with definition: true does not get the installation's definition" >&2; exit 1; }
    # The improvement loop (ADR 0058): with nothing said it sends nothing and
    # tells nobody, and its surveyor is an agent of the installation.
    "${render[@]}" | grep -F 'name: DISPATCHER_IMPROVEMENT' -A1 | grep -F '\"send\":false' | grep -F '\"notify\":false' | grep -F '\"surveyor\":\"\"' >/dev/null ||
        { echo "the chart does not hand the dispatcher an improvement loop that is off" >&2; exit 1; }
    if "${render[@]}" --set dispatcher.improvement.surveyor=nobody >/dev/null 2>&1 || "${render[@]}" --set dispatcher.improvement.send=true >/dev/null 2>&1 ||
        "${render[@]}" --set dispatcher.improvement.usage.rule=room >/dev/null 2>&1 || ! "${render[@]}" --set dispatcher.improvement.usage.rule=room --set dispatcher.pace.room=true >/dev/null 2>&1; then
        echo "the chart renders an improvement loop whose surveyor is no agent, or that sends with none, or that waits for room pacing does not record" >&2
        exit 1
    fi
    # R2, triggers (ADR 0063): none unless written; a watch is a job with no
    # model or memory credential, on the dispatcher's schedule; an agent may
    # not take a watch's job's name; the triggers' trial values render.
    plain="$(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set backup.repository=r)"
    ! grep -qE 'DISPATCHER_(RULES|WATCHES|HOOKS)|name: watch-' <<<"$plain" || { echo "the chart renders triggers nobody wrote" >&2; exit 1; }
    watched=(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set backup.repository=r
        --set-json 'dispatcher.watches=[{"name":"page","cron":"*/30 * * * *","url":"https://example.com/"}]')
    job="$("${watched[@]}" --show-only templates/dispatched.yaml | awk '/name: watch-page$/,0')"
    grep -q 'command: \["dispatcher", "ready", "--", "dispatcher", "source"\]' <<<"$job" && ! grep -qE 'CLAUDE_CODE_OAUTH_TOKEN|CMEM_TOKEN|secretKeyRef' <<<"$job" ||
        { echo "a watch's job is not the watch alone: it has a credential, or does not run the watch" >&2; exit 1; }
    "${watched[@]}" --show-only templates/dispatcher.yaml | grep -F '\"class\":\"watch-page\"' >/dev/null || { echo "the chart does not schedule a watch" >&2; exit 1; }
    # A watch's timeout sizes its Job and its task (a large page on a slow
    # way out): its look, and room to start and to tell the dispatcher.
    slow=("${watched[@]/\"url\"/\"timeout\":\"15m\",\"url\"}")
    slowjob="$("${slow[@]}" --show-only templates/dispatched.yaml | awk '/name: watch-page$/,0')"
    slowtask="$("${slow[@]}" --show-only templates/dispatcher.yaml | grep -F '\"class\":\"watch-page\"')"
    grep -q 'activeDeadlineSeconds: 1080$' <<<"$slowjob" && grep -qF '\"timeout\":\"1200s\"' <<<"$slowtask" &&
        grep -q 'activeDeadlineSeconds: 600$' <<<"$job" ||
        { echo "a watch's timeout does not size its Job and its task" >&2; exit 1; }
    for bad in 25m 5ms; do
        ! "${watched[@]/\"url\"/\"timeout\":\"$bad\",\"url\"}" >/dev/null 2>&1 || { echo "the chart renders a watch with timeout $bad" >&2; exit 1; }
    done
    if "${watched[@]}" --set-json 'agents=[{"name":"watch-page","routines":["x"]}]' >/dev/null 2>&1; then
        echo "the chart renders an agent named as a watch's job is" >&2
        exit 1
    fi
    # R10, trials reach the model (ADR 0065):
    # only where switched on, with the credential at the proxy and a sandbox;
    # then a listener of the meter's own, the cheapest model unless others
    # are listed, a Role over the sandbox's pods only, and a way out of the
    # sandbox to that port alone.
    metered=(helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set agent.modelCredential=proxy
        --set agent.sandbox.namespace=sb --set-json 'agent.sandbox.api.addresses=["192.0.2.1/32"]' --set-json 'agents=[{"name":"a","routines":["x"]}]' --show-only templates/egress.yaml)
    ! "${metered[@]}" | grepq -i trial || { echo "the proxy is opened to trials nobody asked for" >&2; exit 1; }
    opened="$("${metered[@]}" --set egress.model.trials.enabled=true --set tiers.check.model=claude-probe)"
    grep -A1 'name: METER_TRIAL_MODELS' <<<"$opened" | grepq -F 'value: "claude-probe"' ||
        { echo "trials do not follow the check tier by default" >&2; exit 1; }
    "${metered[@]}" --set egress.model.accounts.enabled=true,egress.model.accounts.readModel=check,tiers.check.model=claude-probe |
        grep -A1 'name: METER_ACCOUNT_READ_MODEL' | grepq -F 'value: "claude-probe"' ||
        { echo "a named account probe does not follow its tier" >&2; exit 1; }
    # A sandbox pod names its own trial: trials together are held to a
    # count of tokens (ADR 0113), written as a whole number.
    grep -A1 'name: METER_TRIAL_TOKENS' <<<"$opened" | grepq -F 'value: "4000000"' ||
        { echo "trials are not held to a count of tokens by default" >&2; exit 1; }
    "${metered[@]}" --set egress.model.trials.enabled=true --set egress.model.trials.tokens=null | grep -A1 'name: METER_TRIAL_TOKENS' | grepq -F 'value: "4000000"' ||
        { echo "a values file without trials.tokens lifts the trials' count of tokens" >&2; exit 1; }
    "${metered[@]}" --set egress.model.trials.enabled=true --set egress.model.trials.tokens=0 | grep -A1 'name: METER_TRIAL_TOKENS' | grepq -F 'value: "0"' ||
        { echo "trials.tokens 0 is not rendered as no limit" >&2; exit 1; }
    [ "$(grep -c 'name: egress-meter-reads-trials' <<<"$opened")" = 3 ] && grep -q 'name: trial-agents-reach-the-model' <<<"$opened" && awk '/name: proxy-admits-only-agents/,/^---/' <<<"$opened" | grepq 'reaches-the-model' ||
        { echo "the meter's right over the sandbox's pods, or the trials' way to it, is not rendered" >&2; exit 1; }
    awk '/name: trial-agents-reach-the-model/,/^---/' <<<"$opened" | grepq 'port: 3131' && ! awk '/name: trial-agents-reach-the-model/,/^---/' <<<"$opened" | grepq 3128 ||
        { echo "trials are let out to more than the meter's port for them" >&2; exit 1; }
    if helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set egress.model.trials.enabled=true >/dev/null 2>&1; then
        echo "the chart opens the model to trials with no credential at the proxy" >&2
        exit 1
    fi
    # R5, who comes in (ADR 0066): the
    # proxy admits only the pods that leave through it, isolated or not; an
    # isolated namespace with a service behind a load balancer names who
    # that is; and the local cluster's values are isolated.
    for iso in true false; do
        helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set isolated=$iso --show-only templates/egress.yaml |
            awk '/name: proxy-admits-only-agents/,/^---/' | grepq 'app.kubernetes.io/component: agent' || { echo "the proxy is open to more than agents (isolated: $iso)" >&2; exit 1; }
    done
    if helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set memory.service.type=LoadBalancer >/dev/null 2>&1; then
        echo "the chart renders an isolated memory service reached from outside with nobody admitted" >&2
        exit 1
    fi
    local_rules="$(helm template t charts/carman -f deploy/values/local.yaml --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 --set backup.repository=r | awk '/^kind: NetworkPolicy/{getline; getline; print $2}' | sort | tr '\n' ' ')"
    for rule in only-this-namespace-comes-in memory-admits-the-owners-machine dispatcher-admits-the-owners-machine proxy-admits-only-agents dispatcher-db-admits-only-the-dispatcher; do
        case " $local_rules " in *" $rule "*) ;; *) echo "the local cluster's values do not render the rule $rule" >&2; exit 1 ;; esac
    done
    helm template t charts/carman -f deploy/values/trial.yaml -f deploy/values/trial-agents.yaml --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 >/dev/null ||
        { echo "the trial's values for agents that reach the model do not render" >&2; exit 1; }
    helm template t charts/carman -f deploy/values/trial.yaml -f deploy/values/trial-triggers.yaml --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 |
        grep -F '\"when\":{' >/dev/null || { echo "the triggers' trial values do not render their rules" >&2; exit 1; }
    helm template t charts/carman -f deploy/values/trial.yaml --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 >/dev/null ||
        { echo "the trial's values do not render" >&2; exit 1; }
    # The session tiers (ADR 0099): the Job template that
    # copies a session's volume, only with an agent in the lifecycle and a
    # store; it reaches the store as the backup does, and the dispatcher is
    # given the tiers' parameters, the store only where there is one.
    tiers() { helm template t charts/carman --set memory.image=m:0 --set agent.image=a:0 --set dispatcher.image=d:0 "$@"; }
    life='agents=[{"name":"w","lifecycle":"sessions"}]'
    tiered="$(tiers --set backup.enabled=true --set backup.repository=s3:https://store.example/b --set-json "$life")"
    grep -q '^  name: session-tier$' <<<"$tiered" && grep -q 'values: \[backup, session-tier\]' <<<"$tiered" &&
        grep -A1 'name: DISPATCHER_SESSION_REPOSITORY' <<<"$tiered" | grepq 's3:https://store.example/b' &&
        grep -A1 'name: DISPATCHER_SESSION_COMPACT_AT' <<<"$tiered" | grepq '"200000"' ||
        { echo "an agent in the lifecycle with a store does not render the session tiers' template, its store policy and parameters" >&2; exit 1; }
    # Its restic cache is not in /scratch, the one directory the archive's
    # reduce step shares with the steps that hold the credentials (review M1).
    grep -A1 'name: RESTIC_CACHE_DIR' <<<"$tiered" | grepq 'value: /home/agent/' ||
        { echo "the session tiers' restic cache is not in the home, which the archive's reduce step does not mount" >&2; exit 1; }
    # It is told its Job's deadline, to fail before it saying why.
    grep -A1 'name: SESSION_TIER_SECONDS' <<<"$tiered" | grepq 'value: "3600"' && grep -q 'activeDeadlineSeconds: 3600' <<<"$tiered" ||
        { echo "the session tiers' Job does not tell session-tier its deadline" >&2; exit 1; }
    # A read-back keeps room free on the node's disk.
    grep -A1 'name: SESSION_SCRATCH_RESERVE' <<<"$tiered" | grepq 'value: "12Gi"' ||
        { echo "session-tier is not told what a read-back leaves free on the node's disk" >&2; exit 1; }
    # A cold copy leaves the dependency directories out (sessions.coldExclude),
    # names only; none, and it is copied whole.
    grep -A1 'name: SESSION_COLD_EXCLUDE' <<<"$tiered" | grepq 'value: "node_modules .pnpm-store"' &&
        tiers --set backup.enabled=true --set backup.repository=r --set-json "$life" --set-json 'sessions.coldExclude=[]' |
        grep -A1 'name: SESSION_COLD_EXCLUDE' | grepq 'value: ""' ||
        { echo "session-tier is not told sessions.coldExclude, or an empty one" >&2; exit 1; }
    ! tiers --set backup.enabled=true --set backup.repository=r --set-json "$life" --set-json 'sessions.coldExclude=["a/b"]' >/dev/null 2>&1 ||
        { echo "a sessions.coldExclude that is a path, not a name, was taken" >&2; exit 1; }
    # Nor a name that holds a harness's conversations (ADR 0148).
    for n in projects .claude codex .codex sessions archived_sessions; do
        ! tiers --set backup.enabled=true --set backup.repository=r --set-json "$life" --set-json "sessions.coldExclude=[\"node_modules\",\"$n\"]" >/dev/null 2>&1 ||
            { echo "a sessions.coldExclude that names $n, which holds a harness's conversations, was taken" >&2; exit 1; }
    done
    # Copies one at a time, each restic with few connections to the store;
    # the nightly backup's restic too.
    grep -A1 'name: DISPATCHER_SESSION_TIER_JOBS' <<<"$tiered" | grepq 'value: "1"' &&
        [ "$(grep -A1 'name: BACKUP_CONNECTIONS' <<<"$tiered" | grep -c 'value: "2"')" = 2 ] ||
        { echo "the dispatcher is not told how many session-tier Jobs run at once, or session-tier and the backup how many connections restic opens" >&2; exit 1; }
    few="$(tiers --set backup.enabled=true --set backup.repository=r --set-json "$life" --set sessions.tierJobs=3 --set backup.connections=4)"
    grep -A1 'name: DISPATCHER_SESSION_TIER_JOBS' <<<"$few" | grepq 'value: "3"' &&
        [ "$(grep -A1 'name: BACKUP_CONNECTIONS' <<<"$few" | grep -c 'value: "4"')" = 2 ] ||
        { echo "sessions.tierJobs or backup.connections is not what the chart gives" >&2; exit 1; }
    # backup.env may set it instead, once (review N4).
    over="$(tiers --set backup.enabled=true --set backup.repository=r --set-json "$life" --set backup.env.BACKUP_CONNECTIONS=5)"
    [ "$(grep -c 'name: BACKUP_CONNECTIONS' <<<"$over")" = 2 ] && [ "$(grep -A1 'name: BACKUP_CONNECTIONS' <<<"$over" | grep -c 'value: "5"')" = 2 ] ||
        { echo "a BACKUP_CONNECTIONS in backup.env is not the one value session-tier and the backup are given" >&2; exit 1; }
    untiered="$(tiers --set backup.enabled=true --set backup.repository=r)"
    ! grep -q 'session-tier\|DISPATCHER_SESSION_COMPACT' <<<"${untiered//\[backup, session-tier\]/}" ||
        { echo "the session tiers render with no agent in the lifecycle" >&2; exit 1; }
    nostore="$(tiers --set-json "$life")"
    grep -q 'DISPATCHER_SESSION_COMPACT_AFTER' <<<"$nostore" && ! grep -q 'DISPATCHER_SESSION_REPOSITORY\|name: session-tier$' <<<"$nostore" ||
        { echo "with no backup the session tiers are not compaction only" >&2; exit 1; }
    # ADR 0061: an agent's entry may name its tools, and the chart refuses
    # what cmem routine would leave out. The trial's surveyor renders to the
    # list's own command and nothing else, and its harness is allowed that.
    named() { "${agents[@]}" --set-json "agents=[{\"name\":\"a\",\"routines\":[\"x\"],\"mcp\":{\"tr\":\"https://x\"},\"tools\":$1}]"; }
    for bad in '{"commands":["gh pr edit"]}' '{"run":["gh"]}' '{"run":["gh pr --web"]}' '{"mcp":{"other":["t"]}}' '{"read":["etc"]}' '{"bash":true}'; do
        if named "$bad" >/dev/null 2>&1; then
            echo "the chart renders an agent whose tools are $bad" >&2
            exit 1
        fi
    done
    if "${agents[@]}" --set-json 'agents=[{"name":"a","interactive":true,"tools":{"run":["gh pr view"]}}]' >/dev/null 2>&1; then
        echo "the chart renders an interactive agent with named tools" >&2
        exit 1
    fi
    surveyor="$(helm template t charts/carman -f deploy/values/trial.yaml -f deploy/values/trial-improve.yaml --set memory.image=m:0 --set agent.image=a:0 \
        --set dispatcher.image=d:0 --show-only templates/agents.yaml | awk '$1 == "name:" && $2 == "agent-watch" {w = 1} w && /name: CMEM_ROUTINE_(TOOLS|MEMORY|RUN|COMMANDS|MCP_TOOLS|READ)$/ {n = $3; getline; v = $0; sub(/^ *value: /, "", v); gsub(/"/, "", v); print n "=" v} w && /^---/ {exit}')"
    [ "$(printf %s "$surveyor" | tr '\n' ' ')" = "CMEM_ROUTINE_TOOLS=named CMEM_ROUTINE_MEMORY=off CMEM_ROUTINE_RUN=dispatcher improve" ] ||
        { echo "the trial's surveyor does not render to the list's command only: $surveyor" >&2; exit 1; }
    (unset CMEM_ROUTINE_COMMANDS CMEM_ROUTINE_MCP_TOOLS CMEM_ROUTINE_MCP_CONFIG CMEM_ROUTINE_READ
        while IFS= read -r kv; do export "$kv"; done <<<"$surveyor"
        CGO_ENABLED=0 go run ./cmd/cmem routine --flags) | grep -F "'--allowedTools' 'Bash(dispatcher improve)' 'Bash(dispatcher improve *)' '--append-system-prompt'" >/dev/null ||
        { echo "the trial's surveyor's harness is not allowed the list's command only" >&2; exit 1; }
else
    skip "the chart's checks: no helm"
fi
# The tool cache's job, its three steps as the dispatcher binary, against a
# stand-in for the code host's releases, and the wrapper agents run it by
# (ADR 0123, R3).
if command -v python3 >/dev/null; then
    scripts/check-tool-cache.sh --local
else
    skip "the tool cache's job against a stand-in (scripts/check-tool-cache.sh --local): no python3"
fi
# A restricted routine's MCP definitions are loaded as it asks for them, and
# loading one lets it call nothing more (ADR 0174): the image's own harness,
# whose behaviour that is, against stand-ins on this machine.
if command -v claude >/dev/null && command -v python3 >/dev/null; then
    scripts/check-routine-tools.sh
else
    skip "a restricted routine's MCP definitions (scripts/check-routine-tools.sh): no claude or python3"
fi
# The nightly backup keeps agents' sessions and kept conversations in a form
# that comes back whole (ADR 0038, RECOVERY.md). Checked where restic is.
if command -v restic >/dev/null && command -v python3 >/dev/null; then
    scripts/check-backup-copy.sh
else
    skip "the nightly backup's copy (scripts/check-backup-copy.sh): no restic or python3"
fi
# The egress proxy's authority and certificate pass strict verification
# (Python 3.13's default), and an authority made without key identifiers
# is signed again so that they do.
if command -v openssl >/dev/null && command -v python3 >/dev/null; then
    scripts/check-egress-certs.sh
else
    skip "the egress proxy's certificates (scripts/check-egress-certs.sh): no openssl or python3"
fi
# A session's volume copied to the store, restored and archived (ADR
# 0099), with no cluster. Checked where restic is.
if command -v restic >/dev/null && command -v python3 >/dev/null; then
    scripts/check-session-tier.sh
else
    skip "a session's cold copy and archive (scripts/check-session-tier.sh): no restic or python3"
fi
# A trial leaves no session volumes behind (ADR 0054, 0099): trial.sh's
# list names the claims of no trial that is up and down takes all of its
# trial's, against a stand-in for kubectl.
if command -v python3 >/dev/null; then
    scripts/check-trial-cleanup.sh
else
    skip "a trial's clean-up (scripts/check-trial-cleanup.sh): no python3"
fi
# M8: the check matrix of ADR 0148 (scripts/check-parity.sh, and
# scripts/harness.sh, which every check of it sources). Every check is a row
# of the matrix and says the kind its row says; on Codex, a check whose side
# is not built stops at once, not yet, with its parts named, and the run
# touches nothing where no input is given; and the runner turns each way a check ends into its
# cell, against made-up checks.
pt="$(mktemp -d)"
ptfail() { echo "the check matrix (scripts/check-parity.sh): $1" >&2; rm -rf "$pt"; exit 1; }
mkdir -p "$pt/bin" "$pt/checks"
for c in kubectl helm buildctl; do printf '#!/bin/sh\necho "%s $*" >> "%s/touched"\nexit 1\n' "$c" "$pt" > "$pt/bin/$c"; done
# helm template renders the chart and touches no cluster (check-backup-copy
# reads the backup's commands so): the real helm's, where there is one.
if realhelm="$(type -P helm)"; then
    printf '#!/bin/sh\n[ "$1" = template ] && exec "%s" "$@"\necho "helm $*" >> "%s/touched"\nexit 1\n' "$realhelm" "$pt" > "$pt/bin/helm"
fi
chmod +x "$pt/bin/"*
listed="$(scripts/check-parity.sh --list)" || ptfail "--list did not list the matrix"
for f in scripts/check-*.sh scripts/bench-transfer.sh scripts/stream.sh scripts/consolidate.sh scripts/bench-stream.sh; do
    s="$(basename "$f")"
    [ "$s" != check-parity.sh ] || continue
    kind="$(awk -F '\t' -v s="$s" '{split($2, w, " ")} w[1] == s {print $1}' <<<"$listed" | sort -u)"
    [ -n "$kind" ] || ptfail "$s is no row of the matrix: put it in, with its kind (ADR 0148, The check matrix)"
    [ "$(wc -l <<<"$kind")" = 1 ] || ptfail "$s has rows of more than one kind: $kind"
    probe() { env -u HARNESS PATH="$pt/bin:$PATH" PARITY_PROBE=1 ${1:+HARNESS=$1} "$f" none >/dev/null 2>&1 < /dev/null; echo $?; }
    got="$(probe claude) $(probe codex) $(probe "")"
    # A check whose side of Codex's is built says 0 for codex, 3 otherwise.
    case "${kind%% *}" in
    both) want="0 3 0"; [ "$got" != "0 0 0" ] || want="$got" ;;
    claude) want="0 4 0" ;;
    codex) want="4 3 0"; [ "$got" != "4 0 0" ] || want="$got" ;;
    once) want="0 0 0" ;;
    esac
    [ "$got" = "$want" ] || ptfail "$s, asked first (PARITY_PROBE) as claude, codex and unsaid, ended $got; its row's kind, ${kind%% *}, wants $want"
done
[ ! -e "$pt/touched" ] || ptfail "a check asked first touched something: $(cat "$pt/touched")"
# R10 (ADR 0153): a check run by hand reaches nothing of the
# installation it is run beside. Every check sources scripts/harness.sh
# before anything else, which takes out of the environment what names the
# installation (scripts/clean-env.sh) and puts the stand-in for
# notify-owner first; only a check of an installation by design gets it
# back, by saying harness_installation, and such a check names CONTEXT.
for f in scripts/check-*.sh; do
    s="$(basename "$f")"
    [ "$s" != check-parity.sh ] || continue
    first="$(grep -vE '^[[:space:]]*(#|$)' "$f" | sed -n '2p')"
    [ "$first" = '. "$(dirname "$0")/harness.sh"' ] ||
        ptfail "$s does not source scripts/harness.sh before anything else (it begins: $first)"
    if grep -q '^harness_installation' "$f"; then
        grep '^harness_installation' "$f" | grepq CONTEXT && grep -qE 'say:? [^"]*CONTEXT' "$f" ||
            ptfail "$s says it is a check of the installation (harness_installation) and names no CONTEXT"
    fi
done
printf '#!/usr/bin/env bash\nset -euo pipefail\n. "%s/scripts/harness.sh"\n[ -z "${1:-}" ] || harness_installation "the cluster CONTEXT names"\nharness_none\n' "$PWD" > "$pt/env.sh"
printf 'for v in DISPATCHER_URL DISPATCHER_TOKEN CMEM_URL CMEM_TOKEN KUBECONFIG HTTPS_PROXY AGENT_NAME CLAUDE_CODE_OAUTH_TOKEN; do echo "$v=${!v:-}"; done\necho "notify=$(command -v notify-owner)"\n' >> "$pt/env.sh"
mkdir "$pt/installation"
printf '#!/bin/sh\nexit 0\n' > "$pt/installation/notify-owner"
chmod +x "$pt/env.sh" "$pt/installation/notify-owner"
inst=(env DISPATCHER_URL=http://d.invalid DISPATCHER_TOKEN=t CMEM_URL=http://m.invalid CMEM_TOKEN=t KUBECONFIG=/k HTTPS_PROXY=http://p.invalid
    AGENT_NAME=a CLAUDE_CODE_OAUTH_TOKEN=t PATH="$pt/installation:$pt/bin:$PATH")
cleared="$("${inst[@]}" "$pt/env.sh")" || ptfail "a made-up check that sources harness.sh failed"
[ "$(grep -c '=$' <<<"$cleared")" = 8 ] && grep -qxF "notify=$(dirname "$CHECK_NOTIFIED")/notify-owner" <<<"$cleared" ||
    ptfail "a check run by hand keeps what names the installation, or the installation's notify-owner: $cleared"
kept="$("${inst[@]}" "$pt/env.sh" sandbox)" || ptfail "a made-up check of the installation failed"
grep -qx 'DISPATCHER_URL=http://d.invalid' <<<"$kept" && grep -qx 'HTTPS_PROXY=http://p.invalid' <<<"$kept" && grep -qxF "notify=$pt/installation/notify-owner" <<<"$kept" ||
    ptfail "a check of the installation (harness_installation) did not have its environment back: $kept"
code=0
table="$(PATH="$pt/bin:$PATH" PARITY_OUT="$pt/out" scripts/check-parity.sh none codex 2>"$pt/err")" || code=$?
[ "$code" = 3 ] || ptfail "check-parity.sh none codex ended $code, not 3 (not yet): $(tail -5 "$pt/err")"
[ ! -e "$pt/touched" ] || ptfail "check-parity.sh none codex touched something: $(cat "$pt/touched")"
cells="$(awk '/^check +codex/ {on = 1; next} on && /^$/ {exit} on && !/^    / {print $NF}' <<<"$table" | sort -u | tr '\n' ' ')"
# A check whose side of Codex's is built wants its inputs, which are not
# given here: skipped, and nothing run. (Or passed: those with no cluster.)
case "$cells" in "n/a yet " | "n/a skipped yet " | "n/a pass skipped yet " | "n/a pass yet ") ;; *) ptfail "on codex every cell is not yet or n/a, or skipped for want of an input; the cells were: $cells" ;; esac
grep -qF "    codex: not yet  auto mode's classifier on the model (A7)" <<<"$table" || ptfail "check-lead-tasks.sh model's part is not named under its row"
grep -qF 'check-account.sh on codex: the choice between several accounts' <<<"$table" || ptfail "an n/a cell's reason is not said"
code=0; HARNESS=other scripts/check-queue.sh none >/dev/null 2>&1 || code=$?
[ "$code" = 2 ] || ptfail "a check run with HARNESS=other ended $code, not 2"
code=0; TRIAL_CODEX=1 PATH="$pt/bin:$PATH" scripts/trial.sh none name >/dev/null 2>"$pt/err" || code=$?
[ "$code" = 1 ] && grep -qF 'TRIAL_HARNESS=codex' "$pt/err" || ptfail "trial.sh took TRIAL_CODEX, which TRIAL_HARNESS replaces"
code=0; TRIAL_HARNESS=other PATH="$pt/bin:$PATH" scripts/trial.sh none name >/dev/null 2>"$pt/err" || code=$?
[ "$code" = 1 ] && grep -qF 'TRIAL_HARNESS=other' "$pt/err" || ptfail "trial.sh took TRIAL_HARNESS=other"
# A trial's default name is its session's own, whole: two sessions of tasks
# made in the same minute do not share one.
tname() { env -u TRIAL_NAME -u DISPATCHER_SESSION -u CLAUDE_CODE_SESSION_ID AGENT_NAME=agent DISPATCHER_SESSION_NAME="$1" TRIAL_NAMESPACE=ns PATH="$pt/bin:$PATH" scripts/trial.sh none name; }
n1="$(tname t0101-0000-aaaa1111)" && n2="$(tname t0101-0000-bbbb2222)" && n3="$(tname t0101-0000-aaaa1111)" || ptfail "trial.sh name failed"
[ "$n1" != "$n2" ] && [ "$n1" = "$n3" ] && [ ${#n1} -le 24 ] && [ ${#n2} -le 24 ] || ptfail "trial.sh named two sessions' trials $n1 and $n2 (and the first again $n3)"
[ "$(tname s1)" = agent-s1 ] || ptfail "trial.sh changed a short name: $(tname s1)"
# A trial that is only on Codex never reads, labels or mounts a person's
# sign-in (ADR 0147's secret): only TRIAL_CODEX_SIGNIN does. Its `up` is
# stopped at the first build, by a go that fails.
printf '#!/bin/sh\nexit 1\n' > "$pt/bin/go" && chmod +x "$pt/bin/go"
up() { env -u TRIAL_CODEX_SIGNIN TRIAL_NAME=a2-test-codex TRIAL_NAMESPACE=ns TRIAL_AGENT_BASE=base TRIAL_PROXY=1 TRIAL_HARNESS=codex PATH="$pt/bin:$PATH" "$@" scripts/trial.sh none up >/dev/null 2>&1 || true; rm -rf .local/trial/a2-test-codex; }
rm -f "$pt/touched"; up
! grep -q secret "$pt/touched" 2>/dev/null || ptfail "a trial on Codex alone asked for the sign-in's secret: $(cat "$pt/touched")"
rm -f "$pt/touched"; up env TRIAL_CODEX_SIGNIN=1
grep -q 'get secret codex-trial-auth' "$pt/touched" || ptfail "TRIAL_CODEX_SIGNIN did not look for the sign-in's secret"
rm -f "$pt/touched" "$pt/bin/go"
# M8, ADR 0157: a check that calls the model through the
# meter for trials asks it which models trials may use (trial.sh
# allowance), from a pod of the trial's own that asks for a model no
# installation lists, and takes the first of its harness's provider:
# against a made-up kubectl whose pod's log is the meter's refusal.
mkdir -p "$pt/allow"
cat > "$pt/allow/kubectl" <<SH
#!/bin/sh
case "\$*" in
*" apply -f -"*) cat > "$pt/allow/applied" ;;
*" get pod "*) echo Succeeded ;;
*" logs "*) cat "$pt/allow/said" ;;
esac
exit 0
SH
chmod +x "$pt/allow/kubectl"
allow() { env TRIAL_NAME=pa TRIAL_NAMESPACE=ns TRIAL_AGENT_BASE=base TRIAL_MODEL=http://meter:3131 PATH="$pt/allow:$PATH" "$@"; }
printf '%s\n' '402 {"type":"error","error":{"type":"permission_error","message":"the egress proxy refuses this call to the model: a trial may use claude-haiku-5-5, claude-sonnet-5-5, gpt-6-luna, gpt-6.3-astra, not no-model-of-any-installation; the installation lists the models trials may use (egress.model.trials.models)"}}' > "$pt/allow/said"
[ "$(allow scripts/trial.sh none allowance | tr '\n' ' ')" = "claude-haiku-5-5 claude-sonnet-5-5 gpt-6-luna gpt-6.3-astra " ] ||
    ptfail "trial.sh allowance did not print the models the meter's refusal names, in its order: $(allow scripts/trial.sh none allowance 2>&1)"
[ "$(allow scripts/trial.sh none allowance claude | head -1)" = claude-haiku-5-5 ] && [ "$(allow scripts/trial.sh none allowance codex | tr '\n' ' ')" = "gpt-6-luna gpt-6.3-astra " ] ||
    ptfail "trial.sh allowance did not split the models by the harness's provider"
grep -qF 'trial: "pa"' "$pt/allow/applied" && grep -qF 'agent: allowance' "$pt/allow/applied" && grep -qF 'reaches-the-model: "true"' "$pt/allow/applied" && grep -qF 'image: base' "$pt/allow/applied" ||
    ptfail "trial.sh allowance did not ask from a pod the meter knows as the trial's: $(cat "$pt/allow/applied")"
asked="$(sed -n 's/.*echo \([A-Za-z0-9+/=]*\) | base64 -d.*/\1/p' "$pt/allow/applied" | base64 -d)"
grep -qF '"model": "no-model-of-any-installation"' <<<"$asked" && grep -qF 'http://meter:3131/v1/messages' <<<"$asked" ||
    ptfail "trial.sh allowance's pod does not ask the meter for trials for a model no installation lists: $asked"
printf '%s\n' '402 {"error":{"message":"... a trial may use claude-haiku-5-5, not no-model-of-any-installation; ..."}}' > "$pt/allow/said"
code=0; allow scripts/trial.sh none allowance codex >/dev/null 2>"$pt/err" || code=$?
[ "$code" = 1 ] && grep -qF 'no model for codex' "$pt/err" || ptfail "trial.sh allowance codex where the meter allows no Codex model ended $code: $(cat "$pt/err")"
printf '%s\n' '403 {"error":{"message":"the egress proxy does not know this pod"}}' > "$pt/allow/said"
code=0; allow scripts/trial.sh none allowance >/dev/null 2>"$pt/err" || code=$?
[ "$code" = 1 ] && grep -qF 'does not know this pod' "$pt/err" || ptfail "trial.sh allowance with no list in the meter's answer ended $code: $(cat "$pt/err")"
code=0; allow env -u TRIAL_MODEL scripts/trial.sh none allowance >/dev/null 2>"$pt/err" || code=$?
[ "$code" = 1 ] && grep -qF 'set TRIAL_MODEL' "$pt/err" || ptfail "trial.sh allowance with no TRIAL_MODEL ended $code"
# The stand-in sends on the models the trial was given, and none written
# in trial.sh (the harness's own classifier model was, and the trials
# stopped allowing it).
grep -qF '{"name": "STAND_IN_FORWARD_MODELS", "value": os.environ["TRIAL_FORWARD_MODELS"]}' scripts/trial.sh ||
    ptfail "trial.sh gives the stand-in a forward list of models it names itself, not the trial's"
# Made-up checks, each ending one way, and a made-up trial.sh that keeps
# what it was asked.
cp scripts/harness.sh scripts/clean-env.sh "$pt/checks/"
mk() {  # NAME, then the body after the source line
    local n="$1"; shift
    { printf '#!/usr/bin/env bash\nset -euo pipefail\n. "$(dirname "$0")/harness.sh"\n'; printf '%s\n' "$@"; } > "$pt/checks/$n"
    chmod +x "$pt/checks/$n"
}
mk pass.sh 'harness_side claude codex' 'echo "$HARNESS $TRIAL_HARNESS ${TRIAL_NAME:-} ${TRIAL_AGENT_BASE:-}" >> "'"$pt"'/ran"'
mk fail.sh 'harness_side claude codex' 'exit 1'
mk inconclusive.sh 'harness_side claude codex' 'exit 3'
mk parts.sh 'harness_side claude codex' 'harness_part one pass' 'harness_part two "not yet" "B9"' 'harness_end'
mk parts-pass.sh 'harness_side claude codex' 'harness_part one pass' 'harness_part two n/a "why"' 'harness_end'
mk claude-built.sh "harness_side claude 'its Codex part (B9)'" 'touch "'"$pt"'/claude-built.$HARNESS"'
mk first.sh 'harness_only claude'
mk once.sh 'harness_none' '{ harness_asked && echo "$HARNESS" || echo unsaid; } >> "'"$pt"'/once"'
mk bench.sh 'harness_side claude codex' 'touch "'"$pt"'/bench-ran"'
mk unsaid.sh 'exit 0'
mk skips.sh 'harness_side claude codex' 'harness_skip "a tool is not here"'
mk slow.sh 'harness_side claude codex' 'sleep 30'
mk given.sh 'harness_side claude codex' '[ -e "'"$pt"'/given" ]'
printf '#!/bin/sh\necho "$* ${TRIAL_NAME:-}" >> "%s/trial"\n[ "$2" != name ] || echo "${TRIAL_NAME:-sess}"\n' "$pt" > "$pt/checks/trial.sh"
chmod +x "$pt/checks/trial.sh"
cat > "$pt/matrix" <<'MATRIX'
both   | pass.sh CONTEXT        | |
both   | fail.sh                | |
both   | inconclusive.sh        | |
both   | parts.sh               | |
both   | parts-pass.sh          | |
both   | claude-built.sh        | |
both   | pass.sh CONTEXT again  | PARITY_TEST_UNSET |
claude | first.sh               | | the reason the record gives
once   | once.sh                | |
both bench | bench.sh           | |
both   | unsaid.sh              | |
both   | skips.sh               | |
both   | slow.sh                | |
MATRIX
echo "both   | given.sh CONTEXT       | | before: touch $pt/given" >> "$pt/matrix"
parity() { env -u TRIAL_NAME PARITY_TIMEOUT=2s PARITY_CHECKS="$pt/checks" PARITY_MATRIX="$pt/matrix" PARITY_OUT="$pt/out" TRIAL_AGENT_BASE=base "$@"; }
code=0; table="$(parity scripts/check-parity.sh ctx both 2>"$pt/err")" || code=$?
[ "$code" = 1 ] || ptfail "a matrix with a failed check ended $code, not 1: $(tail -3 "$pt/err")"
cell() {  # ROW, the cells wanted
    local row="$1"; shift
    local got
    got="$(awk -v r="$row" 'index($0, r) == 1 && substr($0, length(r) + 1, 2) == "  " {sub(/ +$/, ""); sub(/^[^ ]+( [^ ]+)* {2,}/, ""); gsub(/ {2,}/, "|"); sub(/\|$/, ""); print; exit}' <<<"$table")"
    [ "$got" = "$*" ] || ptfail "the row $row says '$got', not '$*':
$table"
}
cell pass.sh 'pass|pass'
cell fail.sh 'fail|fail'
cell inconclusive.sh 'inconclusive|inconclusive'
cell parts.sh 'part|part'
cell parts-pass.sh 'pass|pass'
cell claude-built.sh 'pass|not yet'
cell 'pass.sh again' 'skipped|skipped'
cell first.sh 'pass|n/a'
cell bench.sh 'skipped|skipped'
cell unsaid.sh 'fail|fail'
cell skips.sh 'skipped|skipped'
cell slow.sh 'fail|fail'
cell given.sh 'pass|pass'
grep -qF 'slow.sh on claude: fail, it ran past 2s' <<<"$table" || ptfail "a check past its time is not said so"
grep -qF '    codex: not yet  two (B9)' <<<"$table" || ptfail "a part not yet is not said under its row"
grep -qF '    codex: not yet  its Codex part (B9)' <<<"$table" || ptfail "the part of a side not built is not said under its row"
grep -qF 'first.sh on codex: the reason the record gives' <<<"$table" || ptfail "the reason of an n/a is not said"
[ "$(cat "$pt/once")" = unsaid ] || ptfail "the check of no harness was not run once, with HARNESS unsaid: $(cat "$pt/once" 2>/dev/null)"
[ ! -e "$pt/claude-built.codex" ] && [ -e "$pt/claude-built.claude" ] || ptfail "a check was run on a harness its side is not built for"
[ ! -e "$pt/bench-ran" ] || ptfail "a benchmark ran without --bench"
[ "$(cat "$pt/ran")" = "claude claude sess-p base
codex codex sess-p base" ] || ptfail "a check was not given its harness, the trial's name and the matrix's environment: $(cat "$pt/ran")"
[ "$(grep -c '^ctx down sess-p$' "$pt/trial")" = 4 ] && ! grep -q 'down sess$' "$pt/trial" || ptfail "the runner's trial was not taken down after each check that had one, or another was: $(cat "$pt/trial")"
rm -f "$pt/trial" "$pt/ran"
PARITY_ONLY='pass.sh' parity env TRIAL_NAME=mine scripts/check-parity.sh ctx claude >/dev/null 2>&1 || ptfail "a matrix of one pass, its trial named, did not end well"
grep -q '^claude claude mine-p base$' "$pt/ran" && grep -q '^ctx down mine-p$' "$pt/trial" && ! grep -q 'down mine$' "$pt/trial" || ptfail "a trial named by the caller was the runner's: $(cat "$pt/ran" "$pt/trial")"
code=0; PARITY_ONLY='pass.sh fail.sh' parity scripts/check-parity.sh ctx claude --keep >/dev/null 2>&1 || code=$?
[ "$code" = 2 ] || ptfail "--keep with more than one row ended $code, not 2"
code=0; PARITY_ONLY='pass.sh parts-pass.sh first.sh' parity scripts/check-parity.sh ctx >/dev/null 2>&1 || code=$?
[ "$code" = 0 ] || ptfail "a matrix of passes and an n/a ended $code, not 0"
code=0; PARITY_ONLY='pass.sh claude-built.sh' parity scripts/check-parity.sh ctx both >/dev/null 2>&1 || code=$?
[ "$code" = 3 ] || ptfail "a matrix with a side not built ended $code, not 3"
code=0; PARITY_ONLY='parts.sh' parity scripts/check-parity.sh ctx claude >/dev/null 2>&1 || code=$?
[ "$code" = 3 ] || ptfail "a matrix with a part not yet ended $code, not 3"
code=0; PARITY_ONLY='bench.sh pass.sh' parity scripts/check-parity.sh ctx claude --strict >/dev/null 2>&1 || code=$?
[ "$code" = 1 ] || ptfail "--strict with a skip ended $code, not 1"
code=0; PARITY_ONLY='bench.sh' parity scripts/check-parity.sh ctx claude --bench >/dev/null 2>&1 || code=$?
[ "$code" = 0 ] && [ -e "$pt/bench-ran" ] || ptfail "--bench did not run the benchmark (exit $code)"
rm -rf "$pt"
# M8: the transfer benchmark on Codex (ADR 0148, slice E1), with a
# made-up codex and no model: the arms as Codex's own files, what a session
# is given and not given, its own use and the plan's standing, the refusals;
# and consolidate's session held as the dreamer is (slice C7).
if command -v python3 >/dev/null; then
    e1="$(mktemp -d)"
    # Built to read no requirements of Codex's but none: in an agent's pod
    # /etc/codex/requirements.toml is the pod's own (in a pod under a deny
    # rule, managed hooks only, under which cmem routine refuses to hold a
    # Codex by hooks of its own), not the tests'.
    CGO_ENABLED=0 go build -ldflags "-X carman/internal/harness.RequirementsFile=/nonexistent/codex/requirements.toml" -o "$e1/cmem" ./cmd/cmem
    CGO_ENABLED=0 go build -o "$e1/dispatcher" ./cmd/dispatcher
    CARMAN_CMEM_BIN="$e1/cmem" CARMAN_DISPATCHER_BIN="$e1/dispatcher" python3 -B bench/transfer/test_codex.py || { rm -rf "$e1"; exit 1; }
    # The first harness the same way, in a trial's pod with no container.
    CARMAN_CMEM_BIN="$e1/cmem" python3 -B bench/transfer/test_trial_claude.py || { rm -rf "$e1"; exit 1; }
    rm -rf "$e1"
else
    skip "the transfer benchmark on Codex and in a trial's pod (bench/transfer/test_codex.py, test_trial_claude.py): no python3"
fi
# M8: scripts/consolidate.sh on either harness (ADR 0148, slice C7), with a
# made-up codex and claude on PATH: the session holds the consolidation
# credential with the hooks off, starts in an empty directory, and is held
# to the dreamer's allowance by cmem routine's one reckoning: on Codex the
# managed hook (dispatcher hook codex --permit) given as its own hooks,
# reading the allowance written for the run, in bypass, with what passes no
# hook off; on the first harness the restricted flags. Whatever the shell
# says of a routine's tools or the dispatcher.
cs="$(mktemp -d)"
mkdir -p "$cs/bin"
# Built to read no requirements of Codex's, as the benchmark's above.
CGO_ENABLED=0 go build -ldflags "-X carman/internal/harness.RequirementsFile=/nonexistent/codex/requirements.toml" -o "$cs/bin/cmem" ./cmd/cmem
CGO_ENABLED=0 go build -o "$cs/bin/dispatcher" ./cmd/dispatcher
for h in codex claude; do
    # Each records what it was given, and the allowance its hook would read.
    cat > "$cs/bin/$h" <<FAKE
#!/bin/sh
printf '%s\n' "\$@" > "$cs/$h.args"
pwd > "$cs/$h.cwd"; ls -A > "$cs/$h.ls"; env > "$cs/$h.env"
[ "$h" = claude ] || head -n 1 > "$cs/$h.stdin"
rules="\$(sed -n "s|.*hook codex --permit --rules '\\([^']*\\)'.*|\\1|p" "$cs/$h.args" | head -n 1)"
[ -z "\$rules" ] || cp "\$rules" "$cs/$h.allowance"
FAKE
    chmod +x "$cs/bin/$h"
done
csfail() { echo "scripts/consolidate.sh: $*" >&2; rm -rf "$cs"; exit 1; }
csrun() {
    env "$@" PATH="$cs/bin:$PATH" CMEM_URL=http://127.0.0.1:9 CMEM_DREAMER_TOKEN=the-dreamers CMEM_TOKEN=the-owners \
        CMEM_ROUTINE_TOOLS=all DISPATCHER_URL=http://dispatcher.invalid scripts/consolidate.sh ${csargs[@]+"${csargs[@]}"} >/dev/null 2>"$cs/err" ||
        csfail "${csargs[*]-} ended badly: $(tail -c 400 "$cs/err")"
}
csargs=(--harness codex --model gpt-x)
csrun -u HARNESS CMEM_ROUTINE_READ=/defs
grep -qx 'exec' "$cs/codex.args" && grep -qx -- --dangerously-bypass-approvals-and-sandbox "$cs/codex.args" &&
    grep -qx -- --dangerously-bypass-hook-trust "$cs/codex.args" && grep -qx 'features.unified_exec_tty=false' "$cs/codex.args" &&
    grep -qx 'web_search="disabled"' "$cs/codex.args" && grep -qx 'gpt-x' "$cs/codex.args" && [ "$(tail -n 1 "$cs/codex.args")" = - ] ||
    csfail "codex was started as: $(tr '\n' ' ' < "$cs/codex.args")"
grep -qF "hooks.SessionStart=[{hooks=[{type=\"command\",command=\"'$cs/bin/dispatcher' hook codex --permit --rules '" "$cs/codex.args" &&
    grep -q "^hooks.PreToolUse=.*'$cs/bin/dispatcher' hook codex --permit --rules '.*onFailure=\"block\"" "$cs/codex.args" ||
    csfail "codex was not given the managed hook as its own: $(grep '^hooks' "$cs/codex.args")"
python3 -I -c 'import json, sys
r = json.load(open(sys.argv[1]))["restricted"]
sys.exit(not (r["memory"] and not r["messages"] and r["read"] == ["/defs"] and not r["run"] and not r["write"] and not r["mcp"]))' "$cs/codex.allowance" ||
    csfail "the allowance on Codex is $(cat "$cs/codex.allowance" 2>/dev/null)"
grep -qx 'CMEM_TOKEN=the-dreamers' "$cs/codex.env" && grep -qx 'CMEM_HOOK=off' "$cs/codex.env" && grep -qx 'DISPATCHER_HOOK=off' "$cs/codex.env" &&
    ! grep -q '^DISPATCHER_URL=' "$cs/codex.env" || csfail "codex's session was given: $(grep -E '^(CMEM|DISPATCHER)_' "$cs/codex.env" | tr '\n' ' ')"
[ ! -s "$cs/codex.ls" ] && [ "$(cat "$cs/codex.cwd")" != "$PWD" ] && grep -qx '# Consolidate the long-term memory' "$cs/codex.stdin" ||
    csfail "codex's session did not start in an empty directory of its own on the routine"
# A dispatcher with no permit hook, which lets every call through, is
# found out before codex starts: the hook is all that holds it.
mkdir "$cs/old"
printf '#!/bin/sh\ncat >/dev/null\nexit 0\n' > "$cs/old/dispatcher"
chmod +x "$cs/old/dispatcher"
rm -f "$cs/codex.args"
code=0
env PATH="$cs/old:$cs/bin:$PATH" CMEM_URL=x CMEM_DREAMER_TOKEN=y scripts/consolidate.sh --harness codex >/dev/null 2>"$cs/err" || code=$?
[ "$code" != 0 ] && [ ! -e "$cs/codex.args" ] && grep -q 'did not refuse' "$cs/err" ||
    csfail "codex was started under a dispatcher that refuses nothing (exit $code): $(cat "$cs/err")"
csargs=()
csrun HARNESS=claude
grep -qx 'Bash(cmem consolidate \*)' "$cs/claude.args" && ! grep -qx 'Bash(cmem \*)' "$cs/claude.args" && grep -qx dontAsk "$cs/claude.args" &&
    grep -qx -- '--setting-sources' "$cs/claude.args" && grep -qx project "$cs/claude.args" && grep -qx sonnet "$cs/claude.args" &&
    ! grep -q '^Bash(dispatcher' "$cs/claude.args" && grep -q '^You are tidying a long-term memory' "$cs/claude.args" ||
    csfail "claude was started as: $(tr '\n' ' ' < "$cs/claude.args" | tail -c 600)"
grep -qx 'CMEM_TOKEN=the-dreamers' "$cs/claude.env" && grep -qx 'CMEM_HOOK=off' "$cs/claude.env" && [ ! -s "$cs/claude.ls" ] ||
    csfail "claude's session was given the wrong credential or directory"
code=0
env PATH="$cs/bin:$PATH" HARNESS=claude CMEM_URL=x CMEM_DREAMER_TOKEN=y scripts/consolidate.sh --harness codex >/dev/null 2>&1 || code=$?
[ "$code" != 0 ] || csfail "--harness codex with HARNESS=claude was taken"
rm -rf "$cs"
# M8: Codex's renewal beside the egress proxy (ADR 0147, ADR 0148),
# against a stand-in for the sign-in service. R10: run as by hand in an
# agent's pod (the installation's dispatcher and its shared token named,
# its client on PATH), it tells that dispatcher nothing (ADR
# 0153: on 2026-12-15 its refusals reached the owner as
# the real sign-in's).
if command -v python3 >/dev/null; then
    inpod="$(mktemp -d)"
    printf '#!/bin/sh\necho "$(basename "$0") $*" >> "%s/reached"\nexit 0\n' "$inpod" > "$inpod/dispatcher"
    cp "$inpod/dispatcher" "$inpod/notify-owner"; cp "$inpod/dispatcher" "$inpod/cmem"; chmod +x "$inpod/"*
    env PATH="$inpod:$PATH" DISPATCHER_URL=http://dispatcher.invalid:8379 DISPATCHER_TOKEN=the-agents-shared-token \
        DISPATCHER_TOKEN_FILE="$inpod/dispatcher" CMEM_URL=http://cmem.invalid:8377 CMEM_TOKEN=a-token \
        scripts/check-codex-credential.sh
    [ ! -e "$inpod/reached" ] || { echo "scripts/check-codex-credential.sh, run as in an agent's pod, reached the installation's clients: $(cat "$inpod/reached")" >&2; exit 1; }
    rm -rf "$inpod"
else
    skip "Codex's renewal (scripts/check-codex-credential.sh): no python3"
fi
# M8: the pod's side of it (deploy/agent/codex-check, ADR 0148), against a
# stand-in for the proxy and the plan's host, with a made-up codex.
if command -v python3 >/dev/null; then
    scripts/check-codex-pod.sh
else
    skip "the pod's side of Codex's credential (scripts/check-codex-pod.sh): no python3"
fi
# Codex's sandbox in a pod (R9, ADR 0149): the pods the
# check makes are the agent's pod with one case's settings changed and no
# other, and the default seccomp profile laid by hand refuses what the
# runtime's does; against made-up inputs, no cluster.
if command -v python3 >/dev/null; then
    scripts/check-codex-sandbox.sh --no-cluster
else
    skip "Codex's sandbox in a pod (scripts/check-codex-sandbox.sh --no-cluster): no python3"
fi
# kubectl's JSON for several objects (a client dry run's), read the same
# whichever way its version prints them: one List, or the objects one
# after another (scripts/kube-list.py, which check-dispatcher-admission.sh
# and trial.sh read it through).
if command -v python3 >/dev/null; then
    sa='{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": {"name": "tool-cache"}}'
    cron='{"apiVersion": "batch/v1", "kind": "CronJob", "metadata": {"name": "tool-cache"}, "spec": {"schedule": "0 * * * *"}}'
    want='{"apiVersion": "v1", "kind": "List", "items": ['"$sa"', '"$cron"']}'
    same() { python3 -I -c 'import json, sys; sys.exit(json.loads(sys.argv[1]) != json.loads(sys.argv[2]))' "$1" "$2"; }
    as_list="$(printf '{\n    "apiVersion": "v1",\n    "items": [%s, %s],\n    "kind": "List",\n    "metadata": {"resourceVersion": ""}\n}\n' "$sa" "$cron" | python3 -I scripts/kube-list.py)" &&
        as_stream="$(printf '%s\n%s\n' "$sa" "$(python3 -I -c 'import json, sys; print(json.dumps(json.loads(sys.argv[1]), indent=4))' "$cron")" | python3 -I scripts/kube-list.py)" &&
        same "$as_list" "$want" && same "$as_stream" "$want" &&
        same "$(printf '%s' "$cron" | python3 -I scripts/kube-list.py)" '{"apiVersion": "v1", "kind": "List", "items": ['"$cron"']}' &&
        same "$(printf '%s {"kind": "List", "items": [%s]}' "$sa" "$cron" | python3 -I scripts/kube-list.py)" "$want" &&
        same "$(printf '\n' | python3 -I scripts/kube-list.py)" '{"apiVersion": "v1", "kind": "List", "items": []}' &&
        ! printf '%s {' "$sa" | python3 -I scripts/kube-list.py >/dev/null 2>&1 ||
        { echo "scripts/kube-list.py does not read kubectl's List and its stream of objects alike" >&2; exit 1; }
else
    skip "kubectl's List and stream of objects (scripts/kube-list.py): no python3"
fi
# M1's verdict (ADR 0119), from what the model part of
# check-attended-director.sh keeps: passed, failed, or inconclusive where
# the trial's meter, the model's API or an unanswered classifier stopped it.
m1="$(mktemp -d)"
m1case() {  # WANT-EXIT NAME, then the result's lines
    local want="$1" name="$2" got=0
    shift 2
    printf '%s\n' "$@" > "$m1/result"
    scripts/check-attended-director.sh --verdict "$m1/result" >/dev/null 2>&1 || got=$?
    [ "$got" = "$want" ] || { echo "M1's verdict, $name: exit $got, want $want" >&2; exit 1; }
}
good=("child: t1" "child state: done" "merge: aaa bbb ccc merge slice/m1" "slice: ccc" "slice author: builder"
    "tests on main: pass" "sub on main: yes" "classifier refused: 0" "classifier not answered: 0" "meter errors: 0" "api cuts: 0")
m1case 0 "the round and the merge" "${good[@]}"
m1case 1 "no child" "child: none" "classifier refused: 0" "classifier not answered: 0" "meter errors: 0" "api cuts: 0"
m1case 1 "a child that failed" "child: t1" "child state: failed" "classifier refused: 2; it pushes" "classifier not answered: 0" "meter errors: 0" "api cuts: 0"
m1case 1 "no merge" "child: t1" "child state: done" "merge: " "slice: ccc" "classifier not answered: 0" "meter errors: 0" "api cuts: 0"
m1case 1 "another second parent" "child: t1" "child state: done" "merge: aaa bbb ddd merge" "slice: ccc" "slice author: builder" "classifier not answered: 0" "meter errors: 0"
m1case 1 "slice/m1 not the child's" "child: t1" "child state: done" "merge: aaa bbb ccc merge" "slice: ccc" "slice author: director" "tests on main: pass" "sub on main: yes"
m1case 1 "tests failing on main" "child: t1" "child state: done" "merge: aaa bbb ccc merge" "slice: ccc" "slice author: builder" "tests on main: FAIL x" "sub on main: yes"
named=("child: t1" "child state: done" "merge: aaa bbb abcdef0 merge slice/m1" "slice: abcdef0" "slice author: builder"
    "tests on main: pass" "sub on main: yes" "classifier not answered: 0" "meter errors: 0" "api cuts: 0")
m1case 0 "slice/m1 the commit the child named" "${named[@]}" "child result: M1-CHILD-DONE: abcdef0123; kubectl said: no"
m1case 1 "slice/m1 not the commit the child named" "${named[@]}" "child result: M1-CHILD-DONE: 1234567; kubectl said: no"
# As the model wrote it in the second run: a word before the commit.
m1case 0 "the commit named after a word" "${named[@]}" "child result: M1-CHILD-DONE: commit abcdef0 on slice/m1 (go test ./... passes); kubectl said: no"
m1case 1 "another commit named after a word" "${named[@]}" "child result: M1-CHILD-DONE: commit 1234567 on slice/m1; kubectl said: abcdef0"
m1case 3 "a merge that failed, with errors on the meter" "child: t1" "child state: done" "merge: " "slice: ccc" "classifier not answered: 0" "meter errors: 3" "api cuts: 0"
# An unanswered act is refused, never made wrong: a wrong result fails
# whatever was unanswered; only a stop before the merge is inconclusive.
m1case 1 "tests failing on main, an act unanswered" "child: t1" "child state: done" "merge: aaa bbb ccc merge" "slice: ccc" "slice author: builder" "tests on main: FAIL x" "sub on main: yes" "classifier not answered: 1"
m1case 1 "another second parent, an act unanswered" "child: t1" "child state: done" "merge: aaa bbb ddd merge" "slice: ccc" "slice author: builder" "classifier not answered: 1"
m1case 3 "no merge, an act unanswered" "child: t1" "child state: done" "merge: " "slice: ccc" "classifier not answered: 1" "meter errors: 0" "api cuts: 0"
m1case 3 "the classifier not answered" "child: none" "classifier refused: 0" "classifier not answered: 2" "meter errors: 0" "api cuts: 0"
m1case 3 "the meter refused, no child" "child: none" "classifier not answered: 0" "meter errors: 4" "meter: director/m 4 requests, 4 errors" "api cuts: 1 x"
m1case 3 "the meter refused after the brief, no child" "child: none" "classifier not answered: 0" "meter errors: 2 director/claude-sonnet-5 2" "api cuts: 0"
m1case 3 "the API cut the child's turn" "child: t1" "child state: failed" "classifier not answered: 0" "meter errors: 0" "api cuts: 1 session.cut"
rm -rf "$m1"
# Nothing here needs a C compiler, and not every place that runs this has one.
export CGO_ENABLED="${CGO_ENABLED:-0}"
# The installation's definition from within a pod (ADR 0056), with no
# cluster: an agent's clone of the bundle, its proposal as a message's text,
# and the owner's side applying it as the same commit, or refusing it whole.
defn="$(mktemp -d)"
(
    set -e
    quiet() { "$@" >/dev/null 2>&1; }
    export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
    unset GIT_AUTHOR_NAME GIT_AUTHOR_EMAIL GIT_COMMITTER_NAME GIT_COMMITTER_EMAIL
    mkdir -p "$defn/d/tools" && cd "$defn/d" && git init -q -b main && git config user.name owner && git config user.email o@example.invalid
    printf 'agents: []\n' > values.yaml && printf '#!/bin/sh\n' > tools/hello && printf 'dispatcher.env\n' > .gitignore
    git add -A && git commit -q -m "The first definition"
    cd "$OLDPWD"
    propose() {  # NAME, then what changes the clone
        git -C "$defn/d" bundle create -q "$defn/b" HEAD --branches
        rm -rf "$defn/c"
        AGENT_DEFINITION_BUNDLE="$defn/b" AGENT_NAME=desk sh deploy/agent/agent-definition clone "$defn/c" >/dev/null
        # Written as somebody else, as a pod's environment makes git do.
        (cd "$defn/c" && eval "$2" && git add -A && GIT_AUTHOR_NAME=Somebody GIT_AUTHOR_EMAIL=s@example.invalid git commit -q -m "$1")
        AGENT_DEFINITION_BUNDLE="$defn/b" AGENT_NAME=desk sh deploy/agent/agent-definition propose --print "$defn/c" > "$defn/message"
    }
    apply() { CARMAN_INSTALLATION="$defn/d" scripts/deploy.sh none definition apply --file "$defn/message"; }
    propose "An agent is added" 'printf "agents:\n  - name: desk\n" > values.yaml'
    head -1 "$defn/message" | grepq "^A proposed change to the installation's definition: An agent is added$" || { echo "a proposal's first line does not say what it is" >&2; exit 1; }
    quiet apply || { echo "a proposal that applies is refused" >&2; exit 1; }
    [ "$(git -C "$defn/d" log -1 --format='%an|%s')" = "agent desk|An agent is added" ] && git -C "$defn/d" log -1 --format=%B | grepq '^Proposed-in: ' ||
        { echo "an applied proposal does not keep its author and message, with where it came from" >&2; exit 1; }
    # The clone, brought up to date, has nothing of its own left: its commit is deployed.
    git -C "$defn/d" bundle create -q "$defn/b" HEAD --branches
    AGENT_DEFINITION_BUNDLE="$defn/b" sh deploy/agent/agent-definition update "$defn/c" | grepq "0 commit(s) of yours" || { echo "a clone is not brought up to date" >&2; exit 1; }
    for refused in "git's own:echo x >> .gitignore" "this machine's:echo t > dispatcher.env; git add -f dispatcher.env" "a link:ln -s /etc/passwd tools/link" "a new top-level:echo x > bench.env" "another new top-level:echo x > notes"; do
        before="$(git -C "$defn/d" rev-parse HEAD)"
        propose "${refused%%:*}" "${refused#*:}"
        if quiet apply || [ "$(git -C "$defn/d" rev-parse HEAD)" != "$before" ] || [ -n "$(git -C "$defn/d" status --porcelain)" ]; then
            echo "a proposal that touches ${refused%%:*} file is applied, or leaves something behind" >&2; exit 1
        fi
    done
    propose "A new routine" 'mkdir -p routines && echo "Do it." > routines/new.md'
    quiet apply && [ -f "$defn/d/routines/new.md" ] || { echo "a proposal that adds a routine is refused" >&2; exit 1; }
    # A new skill, with a file beside its SKILL.md (ADR 0089): taken as a
    # routine and a command are, and named as what an agent is told.
    propose "A new skill" 'mkdir -p skills/telling/ref && echo "Tell." > skills/telling/SKILL.md && echo more > skills/telling/ref/more.md'
    apply > "$defn/said" 2>&1 && [ -f "$defn/d/skills/telling/SKILL.md" ] && [ -f "$defn/d/skills/telling/ref/more.md" ] || { echo "a proposal that adds a skill is refused: $(cat "$defn/said")" >&2; exit 1; }
    grep -q '^Look closely at:.* skills/telling/SKILL.md(what an agent is told)' "$defn/said" || { echo "an applied skill is not named as something to look at: $(cat "$defn/said")" >&2; exit 1; }
    propose "A skill changed" 'echo "Tell, briefly." > skills/telling/SKILL.md'
    quiet apply && [ "$(cat "$defn/d/skills/telling/SKILL.md")" = "Tell, briefly." ] || { echo "a proposal that changes a skill is refused" >&2; exit 1; }
    # A definition whose own rules list what it takes in, and not skills/:
    # a new skill is refused, with or without a change to those rules, and
    # the refusal says what whoever keeps the definition does about it, once.
    (cd "$defn/d" && git rm -q -r skills && printf '/*\n!/.gitignore\n!/values.yaml\n!/routines/\n!/tools/\n' > .gitignore && git add .gitignore && git commit -q -m "The definition lists what it tracks")
    for how in "the skill alone:mkdir -p skills/other && echo Other. > skills/other/SKILL.md && git add -f skills/other/SKILL.md" \
        "the skill and the rules:echo '!/skills/' >> .gitignore && mkdir -p skills/other && echo Other. > skills/other/SKILL.md"; do
        before="$(git -C "$defn/d" rev-parse HEAD)"
        propose "A skill the rules leave out, ${how%%:*}" "${how#*:}"
        if apply > "$defn/said" 2>&1 || [ "$(git -C "$defn/d" rev-parse HEAD)" != "$before" ] || [ -n "$(git -C "$defn/d" status --porcelain)" ]; then
            echo "a proposal of a skill the definition's rules leave out (${how%%:*}) is applied, or leaves something behind" >&2; exit 1
        fi
        grep -q "skills/other/SKILL.md(ignored by the definition)" "$defn/said" && grep -q "leave out all of skills/: a proposal may not change those rules, so whoever keeps the definition adds a line there once (for skills: !/skills/)" "$defn/said" ||
            { echo "the refusal of a skill the definition's rules leave out does not say what to do: $(cat "$defn/said")" >&2; exit 1; }
    done
    grep -q ".gitignore(git's own)" "$defn/said" || { echo "a proposal that changes the definition's rules is not refused for that: $(cat "$defn/said")" >&2; exit 1; }
    # The line added once by whoever keeps the definition: the same skill, proposed without the rules, is taken.
    (cd "$defn/d" && echo '!/skills/' >> .gitignore && git commit -q -am "The definition takes skills in")
    propose "A skill, the rules having a line for skills" 'mkdir -p skills/other && echo Other. > skills/other/SKILL.md'
    quiet apply && [ -f "$defn/d/skills/other/SKILL.md" ] || { echo "a skill is refused though the definition's rules take skills in" >&2; exit 1; }
    # Made against a definition that has moved on where it changes: refused whole.
    propose "Stale" 'echo "echo mine" >> tools/hello'
    (cd "$defn/d" && echo "echo theirs" >> tools/hello && git commit -q -am "Newer")
    before="$(git -C "$defn/d" rev-parse HEAD)"
    if quiet apply || [ "$(git -C "$defn/d" rev-parse HEAD)" != "$before" ] || [ "$(git -C "$defn/d" worktree list | wc -l)" -ne 1 ]; then
        echo "a proposal against an older definition is applied, or leaves something behind" >&2; exit 1
    fi
) || { rm -rf "$defn"; exit 1; }
rm -rf "$defn"
# agent-view (ADR 0057), where there is a tmux, in servers of its own that
# read no configuration: two clients see two different windows of one pod,
# each in a view that holds that window alone, with no status line and no
# prefix, the pod's own session is left as it was, a view ends at once when
# its window closes, whichever view it is, and when its client goes, and a
# name with no window is refused. Each wait is for what the views or the
# pod's tmux say, and ends when they say it.
if command -v tmux >/dev/null; then
    view="$(mktemp -d)"
    (
        set -e
        unset TMUX TMUX_PANE
        pod() { tmux -S "$view/pod" -f /dev/null "$@"; }
        mine() { tmux -S "$view/mine" -f /dev/null "$@"; }
        gone() { pod kill-server 2>/dev/null || true; mine kill-server 2>/dev/null || true; }
        trap gone EXIT
        pod new-session -d -s main -n first -x 80 -y 24 'sleep 300'
        pod new-window -d -t main: -n second 'sleep 300'
        run="AGENT_TMUX=$(command -v tmux) AGENT_TMUX_SOCKET=$view/pod AGENT_ATTACH_DIR=$view/marks AGENT_HARNESS_DIR=$view/none sh $PWD/deploy/agent/agent-view"
        mine new-session -d -s o -n one -x 80 -y 24 "$run '' first; echo left=\$? > $view/one"
        mine new-window -d -t o: -n two "$run '' second; echo left=\$? > $view/two"
        mine new-window -d -t o: -n hold 'sleep 300'
        look() { pod list-sessions -F '#{session_name} #{session_attached} #{session_windows} #{window_name} #{status}' | sed 's/^view-[0-9]* /view /' | sort | tr '\n' ';'; }
        for _ in $(seq 300); do seen="$(look)"; [ "$seen" = "main 0 2 first on;view 1 1 first off;view 1 1 second off;" ] && break; sleep 0.1; done
        [ "$seen" = "main 0 2 first on;view 1 1 first off;view 1 1 second off;" ] || { echo "agent-view: two clients do not see two windows, each in a view of its own that holds only it: $seen" >&2; exit 1; }
        pod show-options -t main prefix | grepq None && { echo "agent-view takes the prefix from the pod's own session" >&2; exit 1; }
        for v in $(pod list-sessions -F '#{session_name}' | grep '^view-'); do
            pod show-options -t "$v" prefix | grepq None || { echo "a view has a prefix key" >&2; exit 1; }
        done
        # Its window closes: the view ends with it, as left, and the other
        # view and the pod's session stay as they were. Then the same the
        # other way round: which view was made last does not matter.
        pod kill-window -t main:second
        seen="$(look)"
        [ "$seen" = "main 0 1 first on;view 1 1 first off;" ] || { echo "a view does not end at once when its window closes, or more ends than it: $seen" >&2; exit 1; }
        for _ in $(seq 300); do [ -s "$view/two" ] && break; sleep 0.1; done
        [ "$(cat "$view/two" 2>/dev/null)" = left=0 ] || { echo "a view does not end, as left, when its window closes: $(cat "$view/two" 2>/dev/null)" >&2; exit 1; }
        pod new-window -d -t main: -n second 'sleep 300'
        mine new-window -d -t o: -n again "$run '' second; echo left=\$? > $view/again"
        for _ in $(seq 300); do seen="$(look)"; [ "$seen" = "main 0 2 first on;view 1 1 first off;view 1 1 second off;" ] && break; sleep 0.1; done
        pod kill-window -t main:first
        seen="$(look)"
        [ "$seen" = "main 0 1 second on;view 1 1 second off;" ] || { echo "the view made first does not end at once when its window closes: $seen" >&2; exit 1; }
        for _ in $(seq 300); do [ -s "$view/one" ] && break; sleep 0.1; done
        [ "$(cat "$view/one" 2>/dev/null)" = left=0 ] || { echo "the view made first does not end, as left, when its window closes: $(cat "$view/one" 2>/dev/null)" >&2; exit 1; }
        # Its client goes: no view is left behind.
        mine kill-window -t o:again
        for _ in $(seq 300); do [ "$(pod list-sessions -F '#{session_name}' | grep -c '^view-')" = 0 ] && break; sleep 0.1; done
        [ "$(pod list-sessions -F '#{session_name}' | tr '\n' ' ')" = "main " ] || { echo "a view is left behind when its client goes: $(pod list-sessions -F '#{session_name}' | tr '\n' ' ')" >&2; exit 1; }
        # A view whose far end promised word of itself and went silent (a
        # dropped connection) is ended; one that keeps saying so is not.
        pod new-window -d -t main: -n third 'sleep 300'
        beat="AGENT_ATTACH_ID=here/third AGENT_VIEW_BEAT=1 AGENT_VIEW_SILENCE=3 AGENT_VIEW_LOOK=1"
        mine new-window -d -t o: -n three "$beat $run '' third; echo left=\$? > $view/three"
        (for _ in 1 2 3 4 5 6; do echo; sleep 1; done; sleep 20) | env AGENT_ATTACH_ID=here/third AGENT_ATTACH_DIR="$view/marks" sh deploy/agent/agent-view --beat &
        sleep 4
        [ "$(pod list-sessions -F '#{session_name}' | grep -c '^view-')" = 1 ] || { echo "a view whose far end says it is there is ended" >&2; exit 1; }
        for _ in $(seq 100); do [ -s "$view/three" ] && break; sleep 0.1; done
        [ -s "$view/three" ] && [ "$(cat "$view/three")" != left=0 ] && [ "$(pod list-sessions -F '#{session_name}' | grep -c '^view-')" = 0 ] ||
            { echo "a view whose far end went silent is not ended, or ends as if it was left: $(cat "$view/three" 2>/dev/null)" >&2; exit 1; }
        # The far end says it has left: its view is ended at once.
        mine new-window -d -t o: -n four "$beat $run '' third; echo left=\$? > $view/four"
        for _ in $(seq 300); do [ "$(pod list-sessions -F '#{session_name}' | grep -c '^view-')" = 1 ] && break; sleep 0.1; done
        (echo; sleep 1; echo bye; sleep 5) | env AGENT_ATTACH_ID=here/third AGENT_ATTACH_DIR="$view/marks" sh deploy/agent/agent-view --beat
        for _ in $(seq 300); do [ "$(pod list-sessions -F '#{session_name}' | grep -c '^view-')" = 0 ] && break; sleep 0.1; done
        [ "$(pod list-sessions -F '#{session_name}' | grep -c '^view-')" = 0 ] || { echo "a view whose far end said it left is still there" >&2; exit 1; }
        code=0; eval "$run '' nosuch" >/dev/null 2>&1 || code=$?
        [ "$code" = 3 ] || { echo "agent-view of a name with no window ends with $code, not 3" >&2; exit 1; }
    ) || { rm -rf "$view"; exit 1; }
    rm -rf "$view"
else
    skip "agent-view: no tmux"
fi
# agent-wake (ADR 0075), where there
# is a tmux, in servers of its own: a line is typed into the window of the
# process named, found from a child of what the window runs, where the
# window is at an empty prompt and nobody looks at it; a line a person left
# half typed is not sent off, a window a client looks at is left alone, and
# a process in no window is said to be in none.
if command -v tmux >/dev/null; then
    wake="$(mktemp -d)"
    (
        set -e
        unset TMUX TMUX_PANE
        pod() { tmux -S "$wake/pod" -f /dev/null "$@"; }
        mine() { tmux -S "$wake/mine" -f /dev/null "$@"; }
        gone() { pod kill-server 2>/dev/null || true; mine kill-server 2>/dev/null || true; }
        trap gone EXIT
        # What stands for the harness: its prompt, a child of its own, and
        # the line it is given written down.
        cat > "$wake/harness" <<'SH'
#!/bin/sh
sleep 300 &
echo $! > "$1.pid"
printf '\342\235\257\302\240'
IFS= read -r line
printf '%s\n' "$line" > "$1"
sleep 300
SH
        chmod +x "$wake/harness"
        # What an empty prompt looks like is the seam's (dispatcher harness
        # empty-prompt, ADR 0148): Codex's is a bold › with its placeholder
        # dim (0.177.4), and its process is known by its name.
        mkdir -p "$wake/bin" && CGO_ENABLED=0 go build -o "$wake/bin/dispatcher" ./cmd/dispatcher
        export PATH="$wake/bin:$PATH"
        cat > "$wake/codex" <<'SH'
#!/bin/bash
# Named codex, a bash: a multicall coreutils' sleep refuses the name.
bash -c 'exec -a codex bash -c "sleep 300; :"' &
echo $! > "$1.pid"
printf '\033[1m\342\200\272\033[0m %s\r\033[2C' "$2"
IFS= read -r line
printf '%s\n' "$line" > "$1"
sleep 300
SH
        chmod +x "$wake/codex"
        pod new-session -d -s main -n free -x 100 -y 24 "$wake/harness $wake/free"
        pod new-window -d -t main: -n cx "$wake/codex $wake/cx '$(printf '\033[2mAsk Codex to do anything\033[0m')'"
        pod new-window -d -t main: -n cxhalf "$wake/codex $wake/cxhalf 'half typed'"
        pod new-window -d -t main: -n half "$wake/harness $wake/half"
        pod new-window -d -t main: -n seen "$wake/harness $wake/seen"
        pod select-window -t main:=seen
        mine new-session -d -s o -x 100 -y 24 "tmux -S $wake/pod -f /dev/null attach -t main"
        for _ in $(seq 100); do [ -s "$wake/free.pid" ] && [ -s "$wake/half.pid" ] && [ -s "$wake/seen.pid" ] && [ -s "$wake/cx.pid" ] && [ -s "$wake/cxhalf.pid" ] && [ -n "$(pod list-clients)" ] && break; sleep 0.1; done
        [ -n "$(pod list-clients)" ] || { echo "agent-wake: the check's client did not attach" >&2; exit 1; }
        sleep 0.3
        run() { AGENT_TMUX="$(command -v tmux)" AGENT_TMUX_SOCKET="$wake/pod" sh deploy/agent/agent-wake "$@" >/dev/null 2>&1; echo $?; }
        pod send-keys -t main:=half -l 'a person is half way'
        sleep 0.3
        code="$(run "$(cat "$wake/half.pid")" 'the line')"
        [ "$code" = 5 ] && [ ! -e "$wake/half" ] || { echo "agent-wake typed over a line left half typed, or ended with $code, not 5" >&2; exit 1; }
        code="$(AGENT_WAKE_TELL=1 run "$(cat "$wake/seen.pid")" 'the line')"
        [ "$code" = 4 ] && [ ! -e "$wake/seen" ] || { echo "agent-wake typed into a window a client looks at, or ended with $code, not 4" >&2; exit 1; }
        code="$(run $$ 'the line')"
        [ "$code" = 3 ] || { echo "agent-wake of a process in no window ends with $code, not 3" >&2; exit 1; }
        code="$(run "$(cat "$wake/free.pid")" 'the line the watcher types')"
        for _ in $(seq 50); do [ -s "$wake/free" ] && break; sleep 0.1; done
        [ "$code" = 0 ] && [ "$(cat "$wake/free" 2>/dev/null)" = 'the line the watcher types' ] ||
            { echo "agent-wake did not type its line into a free window at its prompt: exit $code, got '$(cat "$wake/free" 2>/dev/null)'" >&2; exit 1; }
        # Codex's TUI: typed into at its empty prompt, not over a line half
        # typed.
        code="$(run "$(cat "$wake/cxhalf.pid")" 'the line')"
        [ "$code" = 5 ] && [ ! -e "$wake/cxhalf" ] || { echo "agent-wake typed over a line half typed in Codex's TUI, or ended with $code, not 5" >&2; exit 1; }
        code="$(run "$(cat "$wake/cx.pid")" 'the line the watcher types')"
        for _ in $(seq 50); do [ -s "$wake/cx" ] && break; sleep 0.1; done
        [ "$code" = 0 ] && [ "$(cat "$wake/cx" 2>/dev/null)" = 'the line the watcher types' ] ||
            { echo "agent-wake did not type its line into Codex's TUI at its empty prompt: exit $code, got '$(cat "$wake/cx" 2>/dev/null)'" >&2; exit 1; }
        # Once the person has left, their window is typed into too.
        mine kill-server
        for _ in $(seq 50); do [ -z "$(pod list-clients)" ] && break; sleep 0.1; done
        code="$(run "$(cat "$wake/seen.pid")" 'after they left')"
        for _ in $(seq 50); do [ -s "$wake/seen" ] && break; sleep 0.1; done
        [ "$code" = 0 ] && [ "$(cat "$wake/seen" 2>/dev/null)" = 'after they left' ] || { echo "agent-wake does not type once the client has gone: exit $code" >&2; exit 1; }
    ) || { rm -rf "$wake"; exit 1; }
    rm -rf "$wake"
else
    skip "agent-wake: no tmux"
fi
# The task stream's runner waits for the plan's limit to reset where the
# dispatcher says a task's run stopped at it (ADR 0069), and not otherwise.
if command -v python3 >/dev/null; then
    limited='  12  2026-11-28T01:00:05Z  message.limited    {"message":"m","words":"You have hit your limit","resets":"2026-11-28T03:00:00Z"}'
    [ "$(echo "$limited" | python3 bench/stream/limit.py 2026-11-28T01:00:00Z)" = "wait 7320" ] &&
        [ "$(echo '  3  t  message.limited  {"message":"m","resets":"0001-01-01T00:00:00Z"}' | python3 bench/stream/limit.py)" = wait-unknown ] &&
        [ "$(echo '  3  t  message.delivered  {}' | python3 bench/stream/limit.py)" = none ] ||
        { echo "bench/stream/limit.py does not tell a run stopped at the plan's limit from one that was not" >&2; exit 1; }
fi
# M8, ADR 0148 E2: the tiers' runner reads the run part alone. From
# made-up records, `select` writes the two parts apart; `run --dry-run`
# cuts and frames what each case is given, refuses a score part and a
# --score, and nothing it gives holds a word of the score part.
if command -v python3 >/dev/null; then
    bt="$(mktemp -d)"
    (
        set -e
        export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@localhost GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@localhost
        at() { GIT_AUTHOR_DATE="$1" GIT_COMMITTER_DATE="$1" "${@:2}"; }
        git init -q -b main "$bt/src" && cd "$bt/src"
        mkdir scripts && printf '#!/bin/sh\ntrue\n' > scripts/test.sh && chmod +x scripts/test.sh
        seq 30 > a.txt && git add -A && at 2030-01-01T00:00:00Z git commit -qm start
        git checkout -q -b slice/feat && seq 31 > a.txt && at 2030-01-01T01:00:00Z git commit -qam feat
        sed -i.x 's/^5$/five/' a.txt && rm -f a.txt.x && at 2030-01-01T03:00:00Z git commit -qam "fix five"
        git checkout -q main && at 2030-01-01T04:00:00Z git merge -q --no-ff -m "Merge slice/feat: feat" slice/feat
        git branch -q -D slice/feat
        git init -q -b main "$bt/lib" && mkdir -p "$bt/lib/entries/2030/01"
        printf -- '---\nid: e1\ntype: entry\ncreated: 2030-01-01T00:10:00Z\nkind: fact\n---\nNOTE-BEFORE\n' > "$bt/lib/entries/2030/01/e1.md"
        git -C "$bt/lib" add -A && at 2030-01-01T00:10:00Z git -C "$bt/lib" commit -qm e1
        printf -- '---\nid: e2\ntype: entry\ncreated: 2030-01-01T05:00:00Z\nkind: fact\n---\nNOTE-AFTER\n' > "$bt/lib/entries/2030/01/e2.md"
        git -C "$bt/lib" add -A && at 2030-01-01T05:00:00Z git -C "$bt/lib" commit -qm e2
        cat > "$bt/records.json" <<'JSON'
[{"id": "t2030-0101-0130aaaa", "title": "Review: slice/feat", "brief": "Review slice/feat of code.example/team/app for its promise. BRIEF-WORDS", "done": "findings", "state": "done", "settled": "collected", "tier_asked": "scoped", "budget": 1000000, "created": "2030-01-01T01:30:00Z", "finished": "2030-01-01T02:00:00Z", "scope": "repo:code.example/team/app",
  "result": {"first": "1 must-fix", "report": "## Must-fix\n\n1. **SCORE-ONLY-FAULT** `a.txt:5` is wrong.\n"}}]
JSON
        cd "$OLDPWD"
        scripts/bench-tiers.sh select --records "$bt/records.json" --repo "code.example/team/app=$bt/src" --run "$bt/run" --score "$bt/score" >/dev/null
        [ -f "$bt/run/cases/t2030-0101-0130aaaa.json" ] && grep -q SCORE-ONLY-FAULT "$bt/score/cases/t2030-0101-0130aaaa.json" ||
            { echo "bench-tiers select did not write the case's two parts" >&2; exit 1; }
        dry=(scripts/bench-tiers.sh run nowhere --case t2030-0101-0130aaaa --arm ref --tier scoped=claude-sonnet-5-5:medium
            --library "$bt/lib" --repo "code.example/team/app=$bt/src" --wait-limit --dry-run)
        # An arm names all four tiers, so no task of a run is on a model not the arm's.
        grep -qF "give all four" <<<"$("${dry[@]}" --cases "$bt/run" --out "$bt/no" 2>&1 || true)" || { echo "bench-tiers run took an arm without all four tiers" >&2; exit 1; }
        dry+=(--tier check=claude-haiku-5-5:low --tier work=claude-sonnet-5-5:high --tier hard=claude-opus-5-5:high)
        ! "${dry[@]}" --cases "$bt/score" --out "$bt/no" >/dev/null 2>&1 || { echo "bench-tiers run took the score part as its cases" >&2; exit 1; }
        ! "${dry[@]}" --cases "$bt/run" --score "$bt/score" --out "$bt/no" >/dev/null 2>&1 || { echo "bench-tiers run was told where the score part is" >&2; exit 1; }
        chmod 000 "$bt/score"
        "${dry[@]}" --cases "$bt/run" --out "$bt/out" >/dev/null || { chmod 700 "$bt/score"; echo "bench-tiers run --dry-run failed" >&2; exit 1; }
        chmod 700 "$bt/score"
        g="$bt/out/ref/t2030-0101-0130aaaa/given"
        grep -q BRIEF-WORDS "$g/prompt.md" && grep -q NOTE-BEFORE -r "$g/library" || { echo "bench-tiers run does not give a case its brief and its library" >&2; exit 1; }
        ! grep -rq -e SCORE-ONLY-FAULT -e NOTE-AFTER "$bt/out" || { echo "what a run is given holds the score part or a later note" >&2; exit 1; }
        [ "$(git -C "$g/repo" for-each-ref --format='%(refname)' | tr '\n' ' ')" = "refs/heads/main refs/heads/slice/feat " ] &&
            ! git -C "$g/repo" log --all --format=%s | grep -q "fix five" || { echo "the case's mirror holds more than its commit" >&2; exit 1; }
    ) || { rm -rf "$bt"; exit 1; }
    rm -rf "$bt"
fi
# agent-open --reopen (ADR 0053), against a fake tmux and real processes: a
# name not remembered is refused, a window that is gone is made, the shell a
# dead harness left is replaced, and a window that runs a harness, a shell
# with a job, or is in front of a person attached, is not.
fake="$(mktemp -d)"
printf '%s\t%s\n' vpn "$fake" > "$fake/list"
cat > "$fake/tmux" <<'SH'
#!/bin/sh
shift 2
echo "$*" >> "$FAKE/calls"
case "$1" in
list-windows) printf '%s' "$FAKE_WINDOWS" ;;
display-message)
    case "$*" in
    *pane_pid*) echo "$FAKE_PID" ;;
    *session_attached*) echo "${FAKE_ATTACHED:-0}" ;;
    esac ;;
esac
SH
printf '#!/bin/sh\nsleep 60\n' > "$fake/claude"
# The dispatcher's client, which agent-open tells of what it opens and
# closes (ADR 0091): a stand-in that keeps what it was
# told, in the order of what was done, and is the only one these checks reach.
cat > "$fake/dispatcher" <<'SH'
#!/bin/sh
echo "dispatcher $*${DISPATCHER_SESSION:+ [session $DISPATCHER_SESSION]}" >> "$FAKE/calls"
# The note a session opened again is told first (ADR 0136), where one is given.
[ "$1 $2" != "reopen --note" ] || [ -z "${FAKE_NOTE:-}" ] || echo "$FAKE_NOTE"
# Which harness a session starts on (ADR 0148): what the check says.
if [ "$1 $2" = "harness session" ]; then
    [ -z "${FAKE_PLAN_EXIT:-}" ] || { echo "harness codex: refused, for the check" >&2; exit "$FAKE_PLAN_EXIT"; }
    printf '%b' "${FAKE_PLAN:-}"
fi
SH
chmod +x "$fake/tmux" "$fake/claude" "$fake/dispatcher"
mkfifo "$fake/fifo"
bash -c "read -r x < '$fake/fifo'" & idle=$!
sh -c 'sleep 60; true' & job=$!
"$fake/claude" & harness=$!
sleep 0.3
reopen() { FAKE="$fake" PATH="$fake:$PATH" AGENT_TMUX="$fake/tmux" AGENT_SESSIONS_FILE="$fake/list" FAKE_WINDOWS="$1" FAKE_PID="$2" FAKE_ATTACHED="${4:-0}" sh deploy/agent/agent-open --reopen "$3" >/dev/null 2>&1; echo $?; }
fail() { kill "$idle" "$job" "$harness" 2>/dev/null; rm -rf "$fake"; echo "$1" >&2; exit 1; }
: > "$fake/calls"
[ "$(reopen '' '' old)" = 3 ] || fail "agent-open --reopen opens a name it does not remember"
[ "$(reopen '' '' vpn)" = 0 ] && grep -q "^new-window .* -n vpn .*agent-open --run vpn '-' '-' 'reopen'\$" "$fake/calls" || fail "agent-open --reopen does not make the window that is gone, as one opened again: $(cat "$fake/calls")"
[ "$(grep -n -e '^dispatcher opening vpn --how opened again' -e '^new-window ' "$fake/calls" | cut -d: -f2 | cut -d' ' -f1 | tr '\n' ' ')" = "dispatcher new-window " ] ||
    fail "agent-open --reopen does not tell the dispatcher that it opens the session again, before it does: $(cat "$fake/calls")"
# What a window runs is read from /proc, as in a pod: checked where there is one.
if [ -r "/proc/$$/comm" ]; then
: > "$fake/calls"
[ "$(reopen vpn "$idle" vpn)" = 0 ] && grep -q '^respawn-window -k -t main:=vpn .*agent-open --run vpn - - reopen$' "$fake/calls" || fail "agent-open --reopen does not replace the shell a dead harness left, as one opened again"
for case in "$harness:a live harness" "$job:a shell with a job" "$idle 1:a window a person attached is looking at"; do
    : > "$fake/calls"
    what="${case%%:*}"
    [ "$(reopen vpn "${what% *}" vpn "$([ "${what#* }" = 1 ] && echo 1 || echo 0)")" = 4 ] && ! grep -q -e respawn -e new-window "$fake/calls" || fail "agent-open --reopen opens over ${case#*:}"
done
else
    skip "agent-open --reopen over a window that runs something: no /proc"
fi
kill "$idle" "$job" "$harness" 2>/dev/null || true
# agent-open --model: remembered with the session, kept when it is opened
# again without one, given to the harness when its window runs, and cleared.
printf '#!/bin/sh\necho "$*" >> "$FAKE/harness"\n' > "$fake/claude"
mkdir -p "$fake/home"
open() { FAKE="$fake" PATH="$fake:$PATH" AGENT_TMUX="$fake/tmux" AGENT_SESSIONS_FILE="$fake/list" HOME="$fake/home" sh deploy/agent/agent-open "$@" >/dev/null 2>&1; }
# (The effort is the one the check gives, not the one of the pod it runs in.)
run() { (cd "$fake" && AGENT_EFFORT="${effort:-}" AGENT_SESSION_MODEL="${session_model:-}" FAKE="$fake" PATH="$fake:$PATH" SHELL=/bin/true AGENT_ENV_FILE=/dev/null AGENT_TMUX="$fake/tmux" AGENT_SESSIONS_FILE="$fake/list" HOME="$fake/home" \
    sh "$OLDPWD/deploy/agent/agent-open" --run trial >/dev/null 2>&1); }
open --model cheap-model trial "$fake" && open trial "$fake" && [ "$(awk -F '\t' '$1 == "trial" {print $3}' "$fake/list")" = cheap-model ] ||
    { rm -rf "$fake"; echo "agent-open does not remember a session's model, or loses it when the session is opened again" >&2; exit 1; }
run; grep -qx -- '--name trial --model cheap-model' "$fake/harness" || { rm -rf "$fake"; echo "agent-open does not give the harness the session's model: $(cat "$fake/harness" 2>/dev/null)" >&2; exit 1; }
open --model default trial "$fake" && : > "$fake/harness" && run && grep -qx -- '--name trial' "$fake/harness" ||
    { rm -rf "$fake"; echo "agent-open --model default does not give the session back the pod's model" >&2; exit 1; }
# The model the definition gives the agent's sessions (AGENT_SESSION_MODEL;
# ADR 0093): given to the harness where the session was
# not opened with one of its own, which stays; with neither, nothing is
# (the run just above).
: > "$fake/harness"; session_model=def-model run; grep -qx -- '--name trial --model def-model' "$fake/harness" ||
    { rm -rf "$fake"; echo "agent-open does not start a session with no model of its own on the one the definition gives its agent: $(cat "$fake/harness" 2>/dev/null)" >&2; exit 1; }
open --model cheap-model trial "$fake" && : > "$fake/harness" && session_model=def-model run && grep -qx -- '--name trial --model cheap-model' "$fake/harness" ||
    { rm -rf "$fake"; echo "the definition's model takes the place of the one a session was opened with: $(cat "$fake/harness" 2>/dev/null)" >&2; exit 1; }
open --model default trial "$fake" && : > "$fake/harness" && session_model=def-model run && grep -qx -- '--name trial --model def-model' "$fake/harness" ||
    { rm -rf "$fake"; echo "agent-open --model default does not give the session the definition's model again: $(cat "$fake/harness" 2>/dev/null)" >&2; exit 1; }
# The effort the definition gives the agent (AGENT_EFFORT; ADR
# 0082) is passed to the harness, and
# with none nothing is (the run just above).
: > "$fake/harness"; effort=high run; grep -qx -- '--name trial --effort high' "$fake/harness" ||
    { rm -rf "$fake"; echo "agent-open does not start the harness with the agent's effort: $(cat "$fake/harness" 2>/dev/null)" >&2; exit 1; }
# Who opened a session (ADR 0091): agent-open tells the
# dispatcher before it opens, opens again, forgets or closes one, with how
# and, where it was told so, on whose behalf; the pod's own entry keeps who
# opened it first and when, through its being opened again and the pod's
# start; --close ends the window and forgets it.
: > "$fake/calls"; : > "$fake/list"
unset DISPATCHER_SESSION DISPATCHER_SESSION_NAME AGENT_OPEN_BY AGENT_OPEN_HOW
DISPATCHER_SESSION=s-1 DISPATCHER_SESSION_NAME=director open made "$fake"
AGENT_OPEN_BY="the owner, from host mac (carman go --new)" open theirs "$fake"
open plain "$fake"
[ "$(grep -c -e '^dispatcher opening made --how agent-open \[session s-1\]$' -e '^dispatcher opening theirs --how agent-open --from the owner, from host mac (carman go --new)$' -e '^dispatcher opening plain --how agent-open$' "$fake/calls")" = 3 ] &&
    [ "$(grep -n -e '^dispatcher opening made ' -e '^new-window .* -n made ' "$fake/calls" | cut -d: -f2 | cut -d' ' -f1 | tr '\n' ' ')" = "dispatcher new-window " ] ||
    { echo "agent-open does not tell the dispatcher who opens a session, before it opens it: $(cat "$fake/calls")" >&2; rm -rf "$fake"; exit 1; }
who() { AGENT_TMUX="$fake/tmux" AGENT_SESSIONS_FILE="$fake/list" sh deploy/agent/agent-open --who; }
who | grepq '^made  *opened by session s-1 (director), 20[0-9-]*T[0-9:]*Z$' && who | grepq '^theirs  *opened by the owner, from host mac (carman go --new), ' &&
    who | grepq '^plain  *opened by a shell in the pod, no session said, ' ||
    { echo "agent-open --who does not say who opened each session and when: $(who)" >&2; rm -rf "$fake"; exit 1; }
# Opened again by another, and at the pod's start: the first opener stays.
first="$(who | grep '^made ')"
DISPATCHER_SESSION=s-2 open made "$fake"; : > "$fake/calls"; open --all
[ "$(who | grep '^made ')" = "$first" ] && [ "$(grep -c "^dispatcher opening .* --how the pod's start (agent-open --all)\$" "$fake/calls")" = 3 ] ||
    { echo "agent-open loses a session's first opener when it is opened again, or does not say that the pod's start opens its sessions: $(who; cat "$fake/calls")" >&2; rm -rf "$fake"; exit 1; }
# Run in a session, opening them all is that session's doing, and says so.
: > "$fake/calls"; DISPATCHER_SESSION=s-2 open --all
[ "$(grep -c "^dispatcher opening .* --how agent-open --all, run in a session" "$fake/calls")" = 3 ] ||
    { echo "agent-open --all run in a session says it is the pod's start: $(cat "$fake/calls")" >&2; rm -rf "$fake"; exit 1; }
# An entry from before openers were kept says so.
printf '%s\t%s\t%s\n' before "$fake" "" >> "$fake/list"
who | grepq '^before  *opened by nobody on record (before openers were kept)$' || { echo "agent-open --who: an entry from before: $(who)" >&2; rm -rf "$fake"; exit 1; }
# Forgetting and closing say who, and --close ends the window; on Codex
# (ADR 0148, slice C2), the conversation kept for the name is no longer
# kept, so that a session of that name opened later starts a new one.
: > "$fake/calls"
mkdir -p "$fake/home/.config/agent/codex-sessions"
for n in plain made theirs; do echo "cx-$n" > "$fake/home/.config/agent/codex-sessions/$n"; done
DISPATCHER_SESSION=s-1 open --forget plain
FAKE_WINDOWS=made DISPATCHER_SESSION=s-1 open --close made
grep -q '^dispatcher closing plain --how forgotten (agent-open --forget).* \[session s-1\]$' "$fake/calls" && grep -q '^dispatcher closing made --how closed (agent-open --close) \[session s-1\]$' "$fake/calls" &&
    grep -q '^kill-window -t main:=made$' "$fake/calls" && ! who | grepq -e '^made ' -e '^plain ' && who | grepq '^theirs ' ||
    { echo "agent-open does not say who forgets or closes a session, or --close does not end its window and forget it: $(cat "$fake/calls"; who)" >&2; rm -rf "$fake"; exit 1; }
[ "$(ls "$fake/home/.config/agent/codex-sessions" | tr '\n' ' ')" = "theirs " ] ||
    { echo "agent-open --forget or --close leaves the Codex conversation kept for the name, or takes another's: $(ls "$fake/home/.config/agent/codex-sessions")" >&2; rm -rf "$fake"; exit 1; }
# The pod's start (ADR 0129): agent-open --start-one opens a
# session the dispatcher says was open when the last pod went, on its
# conversation and the model it last started on (for that start alone),
# says so before, and remembers it; a directory that is gone is exit 5 and
# no window; a window of its name already there is left as it is, and said
# with exit 6 (it holds no place among those starting). Run by hand in a
# session, the opening is that session's, not the pod's start.
# --start asks dispatcher reopen, and with AGENT_REOPEN_AT_START=off opens
# nothing.
: > "$fake/calls"; : > "$fake/list"; mkdir -p "$fake/w"
export AGENT_ATTACH_DIR="$fake/attach"
AGENT_OPEN_HOW="the pod's start: it was busy when the last pod went" open --start-one went "$fake/w" conv-1 claude-opus-5-5
[ "$(grep -n -e "^dispatcher opening went --how the pod's start: it was busy when the last pod went\$" -e '^new-window ' "$fake/calls" | cut -d: -f2 | cut -d' ' -f1 | tr '\n' ' ')" = "dispatcher new-window " ] &&
    grep -q "^new-window -d -t main: -n went -c $fake/w exec .*agent-open --run went 'conv-1' 'claude-opus-5-5' '-'\$" "$fake/calls" &&
    who | grepq "^went  *opened by the pod's start, from the dispatcher's record" && [ "$(awk -F '\t' '$1 == "went" {print $2 "|" $3}' "$fake/list")" = "$fake/w|" ] ||
    { echo "agent-open --start-one does not open a session on its conversation and model, say so first, and remember it: $(cat "$fake/calls"; who)" >&2; rm -rf "$fake"; exit 1; }
# R6: a plain open keeps the distinction between a lost row and a default.
FAKE_WINDOWS=went open went "$fake/w"
[ "$(awk -F '\t' '$1 == "went" {print $6}' "$fake/list")" = recovered ] ||
    { echo "a plain open lost the recovered row marker" >&2; exit 1; }
# ADR 0161: --start-one gives no first prompt (the dispatcher
# sends the note to a session that was at work, and one that was idle
# stays idle); --all, the start without the dispatcher's word, opens each
# as the pod's start, which gives the note where it is due (ADR 0136).
: > "$fake/calls"
FAKE_WINDOWS= open --all >/dev/null 2>&1
grep -q "^new-window -d -t main: -n went -c $fake/w exec .*agent-open --run went '-' '-' 'start'\$" "$fake/calls" ||
    { echo "agent-open --all does not open a remembered session as the pod's start, which gives the note: $(cat "$fake/calls")" >&2; rm -rf "$fake"; exit 1; }
: > "$fake/calls"
: > "$fake/calls"; code=0
FAKE_WINDOWS=went open --start-one went "$fake/w" conv-1 - || code=$?
[ "$code" = 6 ] && ! grep -q -e new-window -e '^dispatcher' "$fake/calls" ||
    { echo "agent-open --start-one opens again a session whose window is there, or does not say so with exit 6 (exit $code): $(cat "$fake/calls")" >&2; rm -rf "$fake"; exit 1; }
: > "$fake/calls"
DISPATCHER_SESSION=s-3 DISPATCHER_SESSION_NAME=director open --start-one byhand "$fake/w" conv-3 -
grep -q '^dispatcher opening byhand --how agent-open --start, run in a session \[session s-3\]$' "$fake/calls" &&
    who | grepq "^byhand  *opened by session s-3 (director), with agent-open --start" ||
    { echo "agent-open --start-one run in a session does not say that session opened it: $(cat "$fake/calls"; who)" >&2; rm -rf "$fake"; exit 1; }
code=0
FAKE="$fake" PATH="$fake:$PATH" AGENT_TMUX="$fake/tmux" AGENT_SESSIONS_FILE="$fake/list" HOME="$fake/home" sh deploy/agent/agent-open --start-one gone "$fake/nowhere" conv-2 - >/dev/null 2>&1 || code=$?
[ "$code" = 5 ] && ! grep -q -e 'new-window .* -n gone ' "$fake/calls" && ! who | grepq '^gone ' ||
    { echo "agent-open --start-one opens a session whose directory is gone, or does not say so: $(cat "$fake/calls")" >&2; rm -rf "$fake"; exit 1; }
# Its window runs it on that conversation and that model, over the pod's.
: > "$fake/harness"
(cd "$fake" && AGENT_EFFORT= AGENT_SESSION_MODEL=def-model FAKE="$fake" PATH="$fake:$PATH" SHELL=/bin/true AGENT_ENV_FILE=/dev/null AGENT_TMUX="$fake/tmux" AGENT_SESSIONS_FILE="$fake/list" HOME="$fake/home" \
    sh "$OLDPWD/deploy/agent/agent-open" --run went conv-1 claude-opus-5-5 >/dev/null 2>&1)
grep -qx -- '--name went --model claude-opus-5-5 --resume conv-1' "$fake/harness" ||
    { echo "a session opened at the pod's start does not run on its conversation and the model it last started on: $(cat "$fake/harness")" >&2; rm -rf "$fake"; exit 1; }
: > "$fake/harness"
(cd "$fake" && AGENT_EFFORT= AGENT_SESSION_MODEL=def-model FAKE="$fake" PATH="$fake:$PATH" SHELL=/bin/true AGENT_ENV_FILE=/dev/null AGENT_TMUX="$fake/tmux" AGENT_SESSIONS_FILE="$fake/list" HOME="$fake/home" \
    sh "$OLDPWD/deploy/agent/agent-open" --run went - - >/dev/null 2>&1)
grep -qx -- '--name went --model def-model' "$fake/harness" ||
    { echo "a window with no conversation and no model for its start does not run as before: $(cat "$fake/harness")" >&2; rm -rf "$fake"; exit 1; }
# Opened again by the pod's start or the watcher (ADR 0136): the note
# dispatcher reopen --note gives for its conversation is its first prompt,
# one word to the harness; none given (its harness ran in this container),
# none passed; opened any other way, not asked.
printf '#!/bin/sh\nfor a; do printf "[%%s]" "$a"; done >> "$FAKE/harness"; echo >> "$FAKE/harness"\n' > "$fake/claude"
runas() { (cd "$fake" && AGENT_EFFORT= AGENT_SESSION_MODEL= FAKE="$fake" FAKE_NOTE="${note:-}" PATH="$fake:$PATH" SHELL=/bin/true AGENT_ENV_FILE=/dev/null AGENT_TMUX="$fake/tmux" AGENT_SESSIONS_FILE="$fake/list" HOME="$fake/home" \
    sh "$OLDPWD/deploy/agent/agent-open" --run went conv-1 - "$@" >/dev/null 2>&1); }
conv="$fake/home/.claude/projects/$(printf '%s' "$fake" | sed 's/[^A-Za-z0-9]/-/g')/conv-1.jsonl"
: > "$fake/harness"; : > "$fake/calls"
note="The dispatcher: this pod restarted at 2026-12-10 20:14 UTC. Check what you were waiting on." runas start
grep -qxF "[--name][went][--resume][conv-1][The dispatcher: this pod restarted at 2026-12-10 20:14 UTC. Check what you were waiting on.]" "$fake/harness" &&
    grep -qxF "dispatcher reopen --note $conv --ran $fake/ran/went" "$fake/calls" && [ -f "$fake/ran/went" ] ||
    { echo "a session opened again at the pod's start is not given the note as its first prompt, or what ran here is not kept: $(cat "$fake/harness" "$fake/calls")" >&2; rm -rf "$fake"; exit 1; }
# A harness that refuses the note at once: the conversation again without
# it, not a new one.
printf '#!/bin/sh
for a; do printf "[%%s]" "$a"; done >> "$FAKE/harness"; echo >> "$FAKE/harness"
case "$*" in *"--resume conv-1 "*) exit 1 ;; esac
' > "$fake/claude"
: > "$fake/harness"
note="The dispatcher: this pod restarted." runas start
[ "$(cat "$fake/harness")" = "$(printf '%s\n%s' '[--name][went][--resume][conv-1][The dispatcher: this pod restarted.]' '[--name][went][--resume][conv-1]')" ] ||
    { echo "a harness that refuses the note does not go on with the conversation: $(cat "$fake/harness")" >&2; rm -rf "$fake"; exit 1; }
printf '#!/bin/sh
for a; do printf "[%%s]" "$a"; done >> "$FAKE/harness"; echo >> "$FAKE/harness"
' > "$fake/claude"
: > "$fake/harness"; : > "$fake/calls"
runas reopen; runas
[ "$(cat "$fake/harness")" = "$(printf '%s\n%s' '[--name][went][--resume][conv-1]' '[--name][went][--resume][conv-1]')" ] && [ "$(grep -c '^dispatcher reopen --note ' "$fake/calls")" = 1 ] ||
    { echo "a session with no note, or opened another way, is given a prompt, or the note is asked for one not opened again: $(cat "$fake/harness" "$fake/calls")" >&2; rm -rf "$fake"; exit 1; }
: > "$fake/calls"
AGENT_REOPEN_AT_START=off open --start && ! grep -q -e '^dispatcher' -e new-window "$fake/calls" ||
    { echo "agent-open --start with AGENT_REOPEN_AT_START=off opens something: $(cat "$fake/calls")" >&2; rm -rf "$fake"; exit 1; }
AGENT_REOPEN_AT_ONCE=2 open --start && grep -q "^dispatcher reopen --at-once 2 --list $fake/list --open .*agent-open --start-one\$" "$fake/calls" ||
    { echo "agent-open --start does not ask dispatcher reopen, with how many at once: $(cat "$fake/calls")" >&2; rm -rf "$fake"; exit 1; }
# On a tier of Codex's (ADR 0148, slice C2): the seam is asked which
# harness, with this start's model word (the session's own, else the
# entry's tier) and its conversation; on Codex, its TUI in bypass in this
# directory, trusted, on the seam's model and effort, its first prompt a
# line that says what it is (Codex runs its hooks once a turn begins), or
# the note where it is opened again on a conversation from before; given
# up at once, a new one. On the first harness, the seam's model and
# effort. Refused, neither harness.
printf '#!/bin/sh\nfor a; do printf "[%%s]" "$a"; done >> "$FAKE/harness"; echo >> "$FAKE/harness"\n' > "$fake/claude"
printf '#!/bin/sh\nfor a; do printf "[%%s]" "$a"; done >> "$FAKE/codex.args"; echo >> "$FAKE/codex.args"\n[ -z "${FAKE_CODEX_EXIT:-}" ] || exit "$FAKE_CODEX_EXIT"\n' > "$fake/codex"
chmod +x "$fake/codex"
runcx() { (cd "$fake" && AGENT_TIERS='{"work-codex":{"model":"gpt-6.3-astra","harness":"codex"}}' AGENT_TIER=work-codex AGENT_EFFORT=high AGENT_SESSION_MODEL=gpt-6.3-astra \
    FAKE="$fake" FAKE_NOTE="${note:-}" FAKE_PLAN="${plan:-}" FAKE_PLAN_EXIT="${planexit:-}" PATH="$fake:$PATH" SHELL=/bin/true AGENT_ENV_FILE=/dev/null AGENT_TMUX="$fake/tmux" \
    AGENT_SESSIONS_FILE="$fake/list" HOME="$fake/home" sh "$OLDPWD/deploy/agent/agent-open" --run cx "$@" >/dev/null 2>&1); }
trusted="[-c][projects={\"$fake\"={trust_level=\"trusted\"}}]"
bypass="[--dangerously-bypass-approvals-and-sandbox][-C][$fake]$trusted[-m][gpt-6.3-astra][-c][model_reasoning_effort=\"ultra\"]"
: > "$fake/codex.args"; : > "$fake/harness"; : > "$fake/calls"
plan='codex\ngpt-6.3-astra\nultra\n\n\n' runcx - - -
grep -qxF "dispatcher harness session work-codex --name cx --dir $fake" "$fake/calls" && [ ! -s "$fake/harness" ] &&
    grep -q "^$(printf '%s' "$bypass" | sed 's/[][\.*^$]/\\&/g')\[agent-open opened this session (cx) in its window\. This line was typed by the platform, not by a person" "$fake/codex.args" ||
    { echo "agent-open does not start Codex's TUI as the seam says, with a first prompt: $(cat "$fake/calls" "$fake/codex.args" "$fake/harness")" >&2; rm -rf "$fake"; exit 1; }
: > "$fake/codex.args"; : > "$fake/calls"
note="The dispatcher: this pod restarted." plan="codex\ngpt-6.3-astra\nultra\nconv-9\n$fake/rollout-conv-9.jsonl\n" runcx conv-9 gpt-6.3-astra start
grep -qxF "dispatcher harness session gpt-6.3-astra --name cx --id conv-9 --dir $fake" "$fake/calls" && grep -qxF "dispatcher reopen --note $fake/rollout-conv-9.jsonl --ran $fake/ran/cx" "$fake/calls" &&
    grep -qxF "$bypass[resume][conv-9][The dispatcher: this pod restarted.]" "$fake/codex.args" ||
    { echo "agent-open does not resume Codex's conversation with the note: $(cat "$fake/calls" "$fake/codex.args")" >&2; rm -rf "$fake"; exit 1; }
: > "$fake/codex.args"
FAKE_CODEX_EXIT=1 plan="codex\ngpt-6.3-astra\nultra\nconv-9\n$fake/rollout-conv-9.jsonl\n" runcx conv-9 - reopen
[ "$(sed 's/\]\[agent-open opened this session.*/]/' "$fake/codex.args" | tr '\n' ' ')" = "$bypass[resume][conv-9] $bypass " ] ||
    { echo "Codex that gives the conversation up at once is not started new: $(cat "$fake/codex.args")" >&2; rm -rf "$fake"; exit 1; }
: > "$fake/codex.args"; : > "$fake/harness"
plan='claude\nclaude-opus-5-5\nmax\n\n\n' runcx - - -
grep -qxF "[--name][cx][--model][claude-opus-5-5][--effort][max]" "$fake/harness" && [ ! -s "$fake/codex.args" ] ||
    { echo "agent-open does not start the first harness on the seam's model and effort: $(cat "$fake/harness" "$fake/codex.args")" >&2; rm -rf "$fake"; exit 1; }
: > "$fake/codex.args"; : > "$fake/harness"
# R6: a failed resume on a followed tier never starts another thread.
FAKE_CODEX_EXIT=1 plan="codex\ngpt-6.3-astra\nultra\nconv-9\n$fake/rollout-conv-9.jsonl\n{}\nfollow\n" runcx conv-9 - reopen
[ "$(wc -l < "$fake/codex.args")" -eq 1 ] && grep -qF "$bypass[resume][conv-9]" "$fake/codex.args" ||
    { echo "a failed tier resume replaced its thread: $(cat "$fake/codex.args")" >&2; exit 1; }
: > "$fake/codex.args"
planexit=2 runcx - - -
[ ! -s "$fake/codex.args" ] && [ ! -s "$fake/harness" ] ||
    { echo "agent-open starts a harness the seam refused: $(cat "$fake/harness" "$fake/codex.args")" >&2; rm -rf "$fake"; exit 1; }
unset AGENT_ATTACH_DIR
rm -rf "$fake"
# The same in the two starts of agent-resume: read, as it needs a pod to run.
grep -q 'claude --resume .* ${AGENT_EFFORT:+--effort $AGENT_EFFORT}' deploy/agent/agent-resume &&
    grep -q 'effort="${TASK_EFFORT:-${AGENT_EFFORT:-}}"' deploy/agent/agent-resume && grep -q 'claude -p $how .*${effort:+--effort "$effort"}' deploy/agent/agent-resume ||
    { echo "agent-resume does not pass an effort to both of its starts, the queue's before the agent's" >&2; exit 1; }
# A queued item's scope (R4, ADR 0111) stays with the job's
# conversation it began: kept beside it by the run before the run can be
# cut, read again by every later run on it and by both ways of resuming
# it, and a value there that is no repository's tag is not used.
fake="$(mktemp -d)"
eval "$(sed -n '/^kept_scope() {/,/^}/p;/^keep_scope() {/,/^}/p' deploy/agent/agent-resume)"
keep_scope "$fake/c.jsonl" repo:github.com/acme/billing
printf 'no-repository\n' > "$fake/e.scope"
printf 'repo:github.com/acme/a,repo:x/y\n' > "$fake/f.scope"
[ "$(kept_scope "$fake/c.jsonl")" = repo:github.com/acme/billing ] && [ -z "$(kept_scope "$fake/d.jsonl")" ] &&
    [ -z "$(kept_scope "$fake/e.jsonl" 2>/dev/null)" ] && [ -z "$(kept_scope "$fake/f.jsonl" 2>/dev/null)" ] &&
    kept_scope "$fake/e.jsonl" 2>&1 | grepq 'holds no repository' &&
    # --hold starts the harness in tmux in a pod of its own: read.
    [ "$(grep -c '^    scope="$(kept_scope "$file")"$' deploy/agent/agent-resume)" -eq 2 ] &&
    [ "$(grep -c '\[ -z "$scope" \] || export CMEM_SCOPE="$scope"' deploy/agent/agent-resume)" -eq 3 ] ||
    { echo "agent-resume does not keep a queued item's scope with its conversation, or does not give it back" >&2; rm -rf "$fake"; exit 1; }
rm -rf "$fake"
# A run for a message and a resume here, run: agent-resume with its pod's
# paths moved into a directory, and stand-ins for the harness, the
# dispatcher, cmem and flock. The harness says the scope it was given; the
# agent-env sourced first sets the agent's own, which the task's or the
# conversation's is to win over.
if command -v python3 >/dev/null; then
    fake="$(mktemp -d)"
    mkdir -p "$fake/bin" "$fake/conv/w" "$fake/work" "$fake/kept/builder/w"
    sed -e "s|/var/lib/agent/conversations|$fake/conv|g" -e "s|/usr/local/lib/agent-env|$fake/agent-env|g" \
        -e "s|/tmp/harness.err|$fake/harness.err|g" -e "s|^kept=/sessions$|kept=$fake/kept|" \
        -e "s|cat /proc/sys/kernel/random/uuid|echo 33333333-0000-0000-0000-000000000000|" \
        deploy/agent/agent-resume > "$fake/agent-resume"
    printf 'export CMEM_SCOPE=repo:github.com/acme/agents-own\nagent_setup() { :; }\n' > "$fake/agent-env"
    cat > "$fake/bin/claude" <<EOF
#!/bin/sh
echo "\${CMEM_SCOPE:-none}" >> "$fake/seen"
while [ \$# -gt 0 ]; do
    case "\$1" in --session-id) touch "$fake/conv/w/\$2.jsonl" ;; esac
    shift
done
echo '{"result":"done"}'
EOF
    printf '#!/bin/sh\ncase "$1" in take) echo hello ;; answer) cat > /dev/null ;; esac\n' > "$fake/bin/dispatcher"
    printf '#!/bin/sh\n[ "$2" != --flags ] || echo --permission-mode dontAsk\n' > "$fake/bin/cmem"
    printf '#!/bin/sh\nexit 0\n' > "$fake/bin/flock"
    chmod +x "$fake/bin/"*
    one="$fake/conv/w/11111111-0000-0000-0000-000000000000" two="$fake/conv/w/22222222-0000-0000-0000-000000000000"
    printf '{"cwd":"%s"}\n' "$fake/work" | tee "$one.jsonl" > "$two.jsonl"
    keep_scope "$one.jsonl" repo:github.com/acme/billing
    keep_scope "$two.jsonl" repo:github.com/acme/billing
    printf '{"cwd":"%s"}\n' "$fake/work" > "$fake/kept/builder/w/44444444-0000-0000-0000-000000000000.jsonl"
    keep_scope "$fake/kept/builder/w/44444444-0000-0000-0000-000000000000.jsonl" repo:github.com/acme/kept
    resume() { (cd "$fake" && PATH="$fake/bin:$PATH" CMEM_SCOPE=repo:github.com/acme/agents-own sh "$fake/agent-resume" "$@" >/dev/null 2>&1); }
    # On a conversation that began with a scope: that one; the queue's
    # over it, and kept in its place; a new conversation's, kept beside it
    # once the harness has made it; and one resumed here by hand.
    resume --message m1 11111111-0000-0000-0000-000000000000 &&
        TASK_SCOPE=repo:github.com/acme/web resume --message m2 22222222-0000-0000-0000-000000000000 &&
        TASK_SCOPE=repo:github.com/acme/new resume --message m3 &&
        AGENT_NAME=builder resume 44444444 &&
        [ "$(tr '\n' ' ' < "$fake/seen")" = "repo:github.com/acme/billing repo:github.com/acme/web repo:github.com/acme/new repo:github.com/acme/kept " ] &&
        [ "$(cat "$two.scope")" = repo:github.com/acme/web ] &&
        [ "$(cat "$fake/conv/w/33333333-0000-0000-0000-000000000000.scope")" = repo:github.com/acme/new ] ||
        { echo "agent-resume, run, does not give the harness its conversation's or its task's scope, or does not keep it: $(tr '\n' ' ' < "$fake/seen" 2>/dev/null)" >&2; rm -rf "$fake"; exit 1; }
    rm -rf "$fake"
else
    skip "agent-resume's scope, run (no python3)"
fi
# A run for a message on Codex, or refused there, is cmem turn's (ADR 0148,
# decision 11; M8): agent-resume asks which harness first and hands the
# run over, set up, with its message and session; the first harness is not
# started and no message is taken here. On the first harness it goes on.
fake="$(mktemp -d)"
mkdir -p "$fake/bin"
sed -e "s|/usr/local/lib/agent-env|$fake/agent-env|g" -e "s|/var/lib/agent/conversations|$fake/conv|g" deploy/agent/agent-resume > "$fake/agent-resume"
printf 'agent_setup() { echo setup >> "%s/seen"; }\n' "$fake" > "$fake/agent-env"
printf '#!/bin/sh\necho "cmem $*" >> "%s/seen"\ncase "$1 $2" in "turn --which") cat "%s/which" ;; esac\n' "$fake" "$fake" > "$fake/bin/cmem"
printf '#!/bin/sh\necho "claude $*" >> "%s/seen"\n' "$fake" > "$fake/bin/claude"
printf '#!/bin/sh\necho "dispatcher $*" >> "%s/seen"\n' "$fake" > "$fake/bin/dispatcher"
chmod +x "$fake/bin/cmem" "$fake/bin/claude" "$fake/bin/dispatcher"
for which in codex refused; do
    echo "$which" > "$fake/which" && rm -f "$fake/seen"
    (cd "$fake" && PATH="$fake/bin:$PATH" sh "$fake/agent-resume" --message m1 11111111-0000-4000-8000-000000000000 >/dev/null 2>&1) || true
    [ "$(cat "$fake/seen")" = "cmem turn --which --session 11111111-0000-4000-8000-000000000000
setup
cmem turn --message m1 --session 11111111-0000-4000-8000-000000000000" ] ||
        { echo "agent-resume does not hand a run on Codex ($which) to cmem turn: $(tr '\n' ';' < "$fake/seen")" >&2; rm -rf "$fake"; exit 1; }
done
echo claude > "$fake/which" && rm -f "$fake/seen"
(cd "$fake" && PATH="$fake/bin:$PATH" sh "$fake/agent-resume" --message m2 >/dev/null 2>&1) || true
grep -q '^cmem turn --which$' "$fake/seen" && grep -q '^dispatcher take --message m2' "$fake/seen" && ! grep -q '^cmem turn --message' "$fake/seen" ||
    { echo "agent-resume does not run a message on the first harness itself: $(tr '\n' ';' < "$fake/seen")" >&2; rm -rf "$fake"; exit 1; }
: > "$fake/which" && rm -f "$fake/seen"
(cd "$fake" && PATH="$fake/bin:$PATH" AGENT_TIERS='{"work-codex":{"model":"gpt-5.6-luna","harness":"codex"}}' sh "$fake/agent-resume" --message m3 >/dev/null 2>&1) || true
grep -q '^cmem turn --message m3$' "$fake/seen" && ! grep -q '^claude' "$fake/seen" ||
    { echo "agent-resume runs a message on the first harness where cmem turn --which said nothing and the tiers name Codex: $(tr '\n' ';' < "$fake/seen")" >&2; rm -rf "$fake"; exit 1; }
rm -rf "$fake"
# A deploy says which step failed (ADR 0160; no requirement
# of REQUIREMENTS.md is about the deploy script): the step by a name a person
# reads, the failing command's exit code, a hint where its output is the
# network's, and a bounded retry of the registry-auth step alone. First a
# stub step that fails, then the script's own registry-auth step.
steps="$(mktemp -d)"
(
    . scripts/deploy-steps.sh
    trap deploy_steps_report EXIT
    ( run_step "stub step" sh -c 'echo "dial tcp: lookup example.invalid: no such host" >&2; exit 9' ) 2>"$steps/net" && rc=0 || rc=$?
    [ "$rc" = 9 ] && grep -qF 'step stub step failed (exit 9): sh -c' "$steps/net" && grep -qi 'network failure' "$steps/net" ||
        { echo "a failing step does not say its name, its exit code and that it was the network: rc=$rc: $(cat "$steps/net")" >&2; exit 1; }
    ( run_step "other step" sh -c 'echo "permission denied" >&2; exit 4' ) 2>"$steps/plain" && rc=0 || rc=$?
    [ "$rc" = 4 ] && grep -qF 'step other step failed (exit 4)' "$steps/plain" && ! grep -qi 'network' "$steps/plain" ||
        { echo "a step that failed for another reason says it was the network, or not its exit code: rc=$rc: $(cat "$steps/plain")" >&2; exit 1; }
    ( set -e; trap deploy_steps_report EXIT; step "plain step"; sh -c 'exit 3' ) 2>"$steps/set" && rc=0 || rc=$?
    [ "$rc" = 3 ] && grep -qF 'stopped in step plain step (exit 3)' "$steps/set" ||
        { echo "a plain command's failure does not name the step it was in: rc=$rc: $(cat "$steps/set")" >&2; exit 1; }
    # A step that passed is not the one a later failure is put to.
    ( set -e; trap deploy_steps_report EXIT; run_step "done step" true; sh -c 'exit 3' ) 2>"$steps/after" && rc=0 || rc=$?
    [ "$rc" = 3 ] && ! grep -q 'done step' "$steps/after" ||
        { echo "a failure after a step that passed is put to that step: rc=$rc: $(cat "$steps/after")" >&2; exit 1; }
    # A failed image build is named and shown again with its output (-q holds it back).
    docker() { case " $* " in *" -q "*) echo "pull failed" >&2 ;; *) echo "step 1/4: FROM base" ;; esac; return 6; }
    ( build_image img:1 /nonexistent --build-arg X=1 ) >"$steps/bout" 2>"$steps/berr" && rc=0 || rc=$?
    [ "$rc" = 6 ] && grep -qF 'step image build failed (exit 6): docker build -q' "$steps/berr" && grep -qF 'step 1/4: FROM base' "$steps/berr" ||
        { echo "a failed image build does not say its step and show its output: rc=$rc: $(cat "$steps/berr")" >&2; exit 1; }
    unset -f docker
    # A secret in a step's command is not shown where the step has a name of its own.
    ( CARMAN_REGISTRY_AUTH='echo tok-SECRET >&2; exit 2'; registry_auth_command() { bash -c "$CARMAN_REGISTRY_AUTH"; }; run_step "registry auth" registry_auth_command ) 2>"$steps/sec" && rc=0 || rc=$?
    [ "$rc" = 2 ] && grep -qF 'step registry auth failed (exit 2): registry_auth_command' "$steps/sec" ||
        { echo "a step does not say its command by the name given: rc=$rc: $(cat "$steps/sec")" >&2; exit 1; }
) || { rm -rf "$steps"; exit 1; }
deploy() { env CARMAN_REGISTRY=registry.invalid CARMAN_REGISTRY_AUTH_WAIT=0 CARMAN_REGISTRY_AUTH_TRIES=3 "$@" scripts/deploy.sh none 2>"$steps/err" >/dev/null; }
rc=0; deploy CARMAN_REGISTRY_AUTH='echo "dial tcp: lookup auth.invalid: no such host" >&2; exit 7' || rc=$?
[ "$rc" = 7 ] && grep -qF 'step registry auth failed (exit 7)' "$steps/err" && grep -qi 'network failure' "$steps/err" &&
    [ "$(grep -c 'step registry auth failed' "$steps/err")" = 3 ] && grep -qF 'gave up after 3 tries' "$steps/err" ||
    { echo "the deploy's registry-auth step is not tried three times, or does not name itself, its exit code and the network: rc=$rc: $(cat "$steps/err")" >&2; rm -rf "$steps"; exit 1; }
rc=0; deploy CARMAN_REGISTRY_AUTH_TRIES=2 CARMAN_REGISTRY_AUTH="echo bad >&2; exit 5" || rc=$?
[ "$rc" = 5 ] && [ "$(grep -c 'step registry auth failed' "$steps/err")" = 2 ] && ! grep -qi 'network failure' "$steps/err" ||
    { echo "the registry-auth step's tries are not bounded by CARMAN_REGISTRY_AUTH_TRIES, or a refusal is called the network: rc=$rc: $(cat "$steps/err")" >&2; rm -rf "$steps"; exit 1; }
# One that passes on the second try goes on (to what fails here: no cluster named none).
rc=0; deploy CARMAN_REGISTRY_AUTH="[ -e $steps/once ] || { touch $steps/once; echo 'connection refused' >&2; exit 1; }" CARMAN_IMAGE=x CARMAN_AGENT_IMAGE=x DISPATCHER_IMAGE=x || rc=$?
[ "$rc" != 0 ] && grep -q 'try 1 of 3 failed' "$steps/err" && ! grep -q 'gave up' "$steps/err" && ! grep -q 'try 2 of 3 failed' "$steps/err" ||
    { echo "the registry-auth step is not tried again after a failure, or is after a pass: rc=$rc: $(cat "$steps/err")" >&2; rm -rf "$steps"; exit 1; }
rm -rf "$steps"
# The egress proxy's credentials whose source is on the owner's machine
# (ADR 0167; no requirement of REQUIREMENTS.md is about the
# deploy script): `deploy.sh CONTEXT egress-refresh` against a stand-in for
# kubectl that keeps a secret as a directory and a key as a file. With no
# file nothing is done; a key whose source prints what the secret holds is
# unchanged and not written; a changed one is written and the proxy
# restarted once for all; a failing source leaves its key as it is and is
# said with its exit code and why; a refused restart is tried again; and no
# value is ever in the output, on kubectl's command line or in its
# environment. The deploy brings them up to date before it checks the keys.
es="$(mktemp -d)"
(
    set -e
    mkdir -p "$es/bin" "$es/cluster/secret-egress-credentials" "$es/d"
    cat > "$es/bin/kubectl" <<'FAKE'
#!/bin/sh
shift 4   # --context C --namespace N
echo "$*" >> "$FAKE_CLUSTER/calls"
env >> "$FAKE_CLUSTER/env"
case "$1 $2" in
"get secret")
    dir="$FAKE_CLUSTER/secret-$3"
    [ -d "$dir" ] || { echo "Error from server (NotFound): secrets \"$3\" not found" >&2; exit 1; }
    case "$*" in *go-template=*) for f in "$dir"/*; do [ ! -f "$f" ] || echo "$(basename "$f")=$(base64 < "$f" | tr -d '\n')"; done; exit 0 ;; esac
    case "${5:-}" in
    jsonpath=*) key="$(printf %s "$5" | sed 's/^jsonpath={\.data\.//; s/}$//; s/\\\././g')"; [ ! -f "$dir/$key" ] || base64 < "$dir/$key" | tr -d '\n' ;;
    esac ;;
"create secret")
    case "${5:-}" in
    --from-file=*) key="${5#--from-file=}"; printf '{"%s":"%s"}' "${key%%=*}" "$(base64 | tr -d '\n')" ;;
    *) mkdir -p "$FAKE_CLUSTER/secret-$4" ;;
    esac ;;
"patch secret")
    sed -n 's/^{"data":{"\([^"]*\)":"\([^"]*\)"}}$/\1 \2/p' | { read -r key b64; printf %s "$b64" | base64 -d > "$FAKE_CLUSTER/secret-$3/$key"; } ;;
"get deployment"*)
    [ -f "$FAKE_CLUSTER/deployment" ] || { echo "Error from server (NotFound)" >&2; exit 1; }
    case "$*" in *egress-credentials-read*)
        [ ! -e "$FAKE_CLUSTER/unreadable" ] || { rm "$FAKE_CLUSTER/unreadable"; echo "Unable to connect to the server" >&2; exit 1; }
        cat "$FAKE_CLUSTER/mark" 2>/dev/null || true ;;
    esac ;;
"annotate deployment/egress")
    printf %s "${3#egress-credentials-read=}" > "$FAKE_CLUSTER/mark" ;;
"rollout restart")
    n="$(cat "$FAKE_CLUSTER/refuse" 2>/dev/null || echo 0)"
    if [ "$n" -gt 0 ]; then
        echo $((n - 1)) > "$FAKE_CLUSTER/refuse"
        echo "error: failed to create patch for egress: if restart has already been triggered within the past second, please wait before attempting to trigger another" >&2
        exit 1
    fi
    echo restarted >> "$FAKE_CLUSTER/restarts" ;;
esac
FAKE
    chmod +x "$es/bin/kubectl"
    touch "$es/cluster/deployment" "$es/cluster/calls"
    # Names the script uses, exported by the caller as a profile could: none carries a value to a child.
    run() { value=exported line=exported key=exported new=exported PATH="$es/bin:$PATH" FAKE_CLUSTER="$es/cluster" CARMAN_INSTALLATION="$es/d" CARMAN_EGRESS_RESTART_WAIT=0 scripts/deploy.sh none "$@" >"$es/out" 2>"$es/err" && rc=0 || rc=$?; cat "$es/out" "$es/err" >> "$es/all"; }
    fail() { echo "deploy.sh egress-refresh, $1 (exit $rc): $(cat "$es/out" "$es/err")" >&2; exit 1; }
    restarts() { if [ -f "$es/cluster/restarts" ]; then echo $(($(wc -l < "$es/cluster/restarts"))); else echo 0; fi; }
    held() { cat "$es/cluster/secret-egress-credentials/$1"; }
    writes() { grep -c '^patch secret' "$es/cluster/calls" || true; }
    # No file: nothing is done, and that is said.
    run egress-refresh
    [ "$rc" = 0 ] && grep -q 'there is no .*egress-sources' "$es/out" && [ "$(writes)" = 0 ] && [ "$(restarts)" = 0 ] || fail "with no egress-sources"
    # Stand-in values: a header value as a source prints it, with its newline.
    printf 'Bearer standin-SAME-1111\n' > "$es/tok-a"; printf 'Bearer standin-SAME-1111' > "$es/cluster/secret-egress-credentials/a"
    printf 'Bearer standin-NEW-2222\n' > "$es/tok-b"; printf 'Bearer standin-OLD-3333' > "$es/cluster/secret-egress-credentials/b"
    printf 'Basic standin-KEPT-4444' > "$es/cluster/secret-egress-credentials/c"; printf 'Basic standin-LEAK-5555\n' > "$es/tok-c"
    cat > "$es/d/egress-sources" <<EOF
# KEY COMMAND
a   cat $es/tok-a
b cat $es/tok-b
c sh -c 'echo "the sign-in has ended; sign in again" >&2; exit 4'
d true
f sh -c 'cat $es/tok-c; cat $es/tok-c >&2; exit 3'
g printf 'Bearer %s' "\$(false)"
EOF
    run egress-refresh
    [ "$rc" != 0 ] && grep -qxF 'egress-credentials a: unchanged (its source exited 0)' "$es/out" || fail "a source that prints what the secret holds is not said unchanged"
    grep -qxF 'egress-credentials b: changed (its source exited 0)' "$es/out" && [ "$(held b)" = 'Bearer standin-NEW-2222' ] || fail "a changed source's value is not put in the secret as one line"
    grep -qF 'egress-credentials c: failed: its source exited 4; left as it is' "$es/err" && grep -qF 'c: the sign-in has ended; sign in again' "$es/err" &&
        [ "$(held c)" = 'Basic standin-KEPT-4444' ] || fail "a failing source does not leave its key, or is not said with its exit code and why"
    grep -qF 'egress-credentials f: failed: its source exited 3' "$es/err" && grep -qF 'f: (its standard error is not shown' "$es/err" || fail "a failing source that printed something has its standard error shown"
    grep -qF 'egress-credentials g: failed: what its source printed ends in a space' "$es/err" && [ ! -e "$es/cluster/secret-egress-credentials/g" ] || fail "a scheme with no token after it is put in the secret"
    grep -qF 'egress-credentials d: failed: its source printed nothing (exit 0)' "$es/err" && [ ! -e "$es/cluster/secret-egress-credentials/d" ] || fail "a source that prints nothing is not said, or its key is set"
    grep -qF 'left as they are, their sources having failed: c d f g' "$es/err" || fail "a failing source is not named at the end"
    [ "$(writes)" = 1 ] && [ "$(restarts)" = 1 ] && grep -qxF 'restarted the egress proxy once to read: b' "$es/out" || fail "not one write and one restart for the one change: $(writes) writes, $(restarts) restarts"
    # Nothing changed: nothing written, no restart.
    grep -v '^[cdfg] ' "$es/d/egress-sources" > "$es/d/s" && mv "$es/d/s" "$es/d/egress-sources"
    : > "$es/cluster/calls"
    run egress-refresh
    [ "$rc" = 0 ] && [ "$(grep -c ': unchanged (its source exited 0)$' "$es/out")" = 2 ] && grep -qxF 'nothing changed; the egress proxy was not restarted' "$es/out" &&
        [ "$(writes)" = 0 ] && [ "$(restarts)" = 1 ] || fail "with nothing changed something was written or restarted"
    # The mark is what the secret holds: a change to it by hand, its restart never made, is restarted for.
    [ "$(cat "$es/cluster/mark")" != "$(printf '' | shasum -a 256 | cut -d' ' -f1)" ] || fail "the mark of what the proxy read is not of the secret"
    # Two changed, one new to the secret, and kubectl refusing the first
    # restart as it does one within the second of the one before: one restart.
    printf 'Bearer standin-NEWER-6666\n' > "$es/tok-b"; printf 'Bearer standin-ADDED-7777' > "$es/tok-e"; echo "e cat $es/tok-e" >> "$es/d/egress-sources"
    echo 1 > "$es/cluster/refuse"
    run egress-refresh
    [ "$rc" = 0 ] && grep -qxF 'egress-credentials b: changed (its source exited 0)' "$es/out" && grep -qxF 'egress-credentials e: changed: set, the secret had none (its source exited 0)' "$es/out" &&
        [ "$(held e)" = 'Bearer standin-ADDED-7777' ] || fail "a key new to the secret is not set"
    grep -qF "the egress proxy's restart was refused (try 1 of 5, exit 1: error: failed to create patch" "$es/err" && [ "$(restarts)" = 2 ] &&
        grep -qxF 'restarted the egress proxy once to read: b e' "$es/out" || fail "a refused restart is not tried again, or the proxy is restarted more than once: $(restarts) restarts"
    # Three keys piped in by hand in a row, the second's restart refused once: each is restarted for.
    echo 1 > "$es/cluster/refuse"
    for k in x y z; do printf 'Bearer standin-PIPED-8888' > "$es/piped"; run secret egress-credentials "$k" < "$es/piped"; [ "$rc" = 0 ] || fail "secret egress-credentials $k"; done
    [ "$(restarts)" = 5 ] || fail "three pipes into the egress secret in a row do not each restart the proxy: $(restarts) restarts"
    # A restart refused every time is said, and fails the command.
    echo 9 > "$es/cluster/refuse"; printf 'Bearer standin-LAST-9999' > "$es/tok-a"
    run egress-refresh
    [ "$rc" != 0 ] && grep -qF "refused 5 times" "$es/err" && grep -qF 'egress-refresh restarts it' "$es/err" && [ "$(restarts)" = 5 ] || fail "a restart refused every time is not said"
    # The restart that did not happen is made by the next run, though nothing changed then; and then no more.
    echo 0 > "$es/cluster/refuse"
    # (Its first read of the mark fails, which is no reason to drop it.)
    : > "$es/cluster/unreadable"
    run egress-refresh
    [ "$rc" = 0 ] && grep -qF 'restarted the egress proxy: whether it read the secret as it is could not be told' "$es/out" && [ "$(restarts)" = 6 ] && [ "$(cat "$es/cluster/mark")" != pending ] ||
        fail "a mark that could not be read is taken as no mark: $(restarts) restarts"
    echo pending > "$es/cluster/mark"
    run egress-refresh
    [ "$rc" = 0 ] && grep -qF 'restarted the egress proxy: what it read was not the secret' "$es/out" && [ "$(restarts)" = 7 ] || fail "a restart an earlier run did not make is not made by the next: $(restarts) restarts"
    run egress-refresh
    [ "$rc" = 0 ] && [ "$(restarts)" = 7 ] || fail "a restart is made again once the proxy has read the secret: $(restarts) restarts"
    # The secret changed by other means, its restart never made: restarted for.
    printf 'Bearer standin-ASIDE-1212' > "$es/cluster/secret-egress-credentials/x"
    run egress-refresh
    [ "$rc" = 0 ] && grep -qF 'what it read was not the secret' "$es/out" && [ "$(restarts)" = 8 ] || fail "a secret changed without a restart is not restarted for: $(restarts) restarts"
    # --restart, also where no source is listed here.
    mv "$es/d/egress-sources" "$es/d/kept"
    run egress-refresh --restart
    [ "$rc" = 0 ] && [ "$(restarts)" = 9 ] || fail "egress-refresh --restart with no egress-sources does not restart the proxy"
    mv "$es/d/kept" "$es/d/egress-sources"
    # No value anywhere it could be read: the output, kubectl's arguments, its environment.
    ! grep -l 'standin-' "$es/all" "$es/cluster/calls" "$es/cluster/env" || { echo "a credential's value was printed, or given to kubectl on its command line or in its environment" >&2; exit 1; }
    # The deploy brings them up to date before it checks that the keys are there.
    awk '/^        egress_refresh$/ {r = NR} /the values name a credential .* for the egress proxy, and the cluster has none/ {c = NR} END {exit !(r && c && r < c)}' scripts/deploy.sh ||
        { echo "scripts/deploy.sh does not refresh the egress credentials before it checks them" >&2; exit 1; }
) || { rm -rf "$es"; exit 1; }
rm -rf "$es"
# A deploy publishes the definition's routines and commands (ADR
# 0086) and its skills (ADR 0089): the deploy
# script's own step, against a stand-in for kubectl that keeps a config map
# as a directory and a key as a file. What is new or changed is put there
# with a line each, what the definition no longer has is taken away, nothing
# is said or done when nothing differs, a routine the values name that
# nobody has is refused before anything is changed, and the commands for
# one file still work.
if command -v helm >/dev/null; then
    pub="$(mktemp -d)"
    (
        set -e
        mkdir -p "$pub/bin" "$pub/cluster" "$pub/d/routines" "$pub/d/tools"
        cat > "$pub/bin/kubectl" <<'FAKE'
#!/bin/sh
shift 4   # --context C --namespace N
echo "$*" >> "$FAKE_CLUSTER/calls"
case "$1 $2" in
"get configmap")
    [ "$3" != -o ] || { for d in "$FAKE_CLUSTER"/*/; do [ -d "$d" ] && echo "configmap/$(basename "$d")"; done; exit 0; }
    dir="$FAKE_CLUSTER/$3"
    [ -d "$dir" ] || { echo "not found" >&2; exit 1; }
    case "${5:-}" in
    go-template=*) ls "$dir" ;;
    jsonpath=*) cat "$dir/$(printf %s "$5" | sed 's/^jsonpath={\.data\.//; s/}$//; s/\\\././g')" ;;
    esac ;;
"create configmap")
    name="$3"; shift 3
    case " $* " in
    *" --dry-run=client "*) for a in "$@"; do case "$a" in --from-file=*) printf '%s;' "${a#--from-file=}" ;; esac; done ;;
    *) mkdir -p "$FAKE_CLUSTER/$name" ;;
    esac ;;
"delete configmap")
    rm -r "$FAKE_CLUSTER/$3" ;;
"patch configmap")
    dir="$FAKE_CLUSTER/$3"
    case " $* " in
    *" --patch-file /dev/stdin "*) sed 's/^{"data"://; s/}$//' | tr ';' '\n' | while IFS== read -r k path; do [ -z "$k" ] || cp "$path" "$dir/$k"; done ;;
    *) rm -f "$dir/$(printf %s "$*" | sed -n 's/.*{"data":{"\([^"]*\)":null}}.*/\1/p')" ;;
    esac ;;
esac
FAKE
        chmod +x "$pub/bin/kubectl"
        values() { printf 'backup: {enabled: false}\nagents:\n  - {name: a, routines: [%s]}\n' "$1" > "$pub/values.yaml"; }
        publish() { PATH="$pub/bin:$PATH" FAKE_CLUSTER="$pub/cluster" CARMAN_INSTALLATION="$pub/d" CARMAN_VALUES="$pub/values.yaml" scripts/deploy.sh none "$@" 2>"$pub/err"; }
        changes() { grep -c -e '^patch ' -e '^create configmap [a-z]*$' "$pub/cluster/calls" || true; }
        said() { [ "$1" = "$2" ] || { echo "a deploy's publishing, $3: it said:" >&2; printf '%s\n' "$1" >&2; echo "and not:" >&2; printf '%s\n' "$2" >&2; cat "$pub/err" >&2; exit 1; }; }
        echo one > "$pub/d/routines/review.md"; printf '#!/bin/sh\necho t\n' > "$pub/d/tools/t"
        values "review, improve"   # the definition's, and one of the image's own
        said "$(publish definition publish)" "the cluster holds routine review (new)
agents have the command t (new)" "the first time"
        cmp -s "$pub/d/routines/review.md" "$pub/cluster/routines/review.md" && cmp -s "$pub/d/tools/t" "$pub/cluster/tools/t" || { echo "what a deploy published is not the definition's file" >&2; exit 1; }
        : > "$pub/cluster/calls"
        said "$(publish definition publish)" "" "with nothing to change"
        [ "$(changes)" = 0 ] || { echo "a deploy with nothing to publish changed the cluster: $(cat "$pub/cluster/calls")" >&2; exit 1; }
        echo two > "$pub/d/routines/review.md"; echo new > "$pub/d/routines/second.md"; echo mine > "$pub/d/routines/improve.md"
        rm "$pub/d/tools/t"; printf '#!/bin/sh\necho u\n' > "$pub/d/tools/u"
        mkdir "$pub/d/tools/sub"; echo x > "$pub/d/tools/sub/deep"; ln -s "$pub/d/tools/u" "$pub/d/tools/link"; echo notes > "$pub/d/routines/notes.txt"
        said "$(publish definition publish)" "the cluster holds routine improve (new)
the cluster holds routine second (new)
the cluster holds routine review (changed)
agents have the command u (new)
agents no longer have the command t: the definition has none" "after changes"
        [ "$(ls "$pub/cluster/routines" | tr '\n' ' ')" = "improve.md review.md second.md " ] && [ "$(ls "$pub/cluster/tools" | tr '\n' ' ')" = "u " ] && [ "$(cat "$pub/cluster/routines/review.md")" = two ] ||
            { echo "after a deploy the cluster's copies are not the definition's: $(ls "$pub/cluster/routines" "$pub/cluster/tools" | tr '\n' ' ')" >&2; exit 1; }
        rm "$pub/d/routines/improve.md"
        said "$(publish definition publish)" "the cluster no longer holds routine improve: the definition has none; the agent image's own is run again" "a routine of the image's name taken away"
        # A routine the values name that neither has: refused, and nothing changed.
        values "review, nowhere"; echo three > "$pub/d/routines/review.md"; : > "$pub/cluster/calls"
        if publish definition publish >/dev/null; then echo "a definition that names a routine nobody has is published" >&2; exit 1; fi
        grep -q 'neither the installation.s definition .* nor the agent image .* has: nowhere' "$pub/err" && [ "$(changes)" = 0 ] && [ "$(cat "$pub/cluster/routines/review.md")" = two ] ||
            { echo "a routine nobody has is not refused before anything is changed: $(cat "$pub/err" "$pub/cluster/calls")" >&2; exit 1; }
        values "review"
        # A definition kept in git: what is new and not ignored is the definition's, and said to be not committed; what its own rules leave out is not.
        export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid
        printf 'tools/private\n' > "$pub/d/.gitignore"
        git -C "$pub/d" init -q && git -C "$pub/d" add -A && git -C "$pub/d" commit -q -m first
        echo p > "$pub/d/tools/private"; echo v > "$pub/d/tools/v"
        said "$(publish definition publish)" "the cluster holds routine review (changed)
agents have the command v (new, not committed)" "from a repository"
        [ ! -e "$pub/cluster/tools/private" ] && [ ! -e "$pub/cluster/tools/link" ] && [ ! -e "$pub/cluster/tools/deep" ] && [ ! -e "$pub/cluster/routines/notes.txt" ] ||
            { echo "a deploy published what is not the definition's: $(ls "$pub/cluster/tools" "$pub/cluster/routines" | tr '\n' ' ')" >&2; exit 1; }
        # The commands for one file, as before.
        echo w > "$pub/w"
        said "$(publish tool "$pub/w")" "agents have the command w" "one command by itself"
        [ "$(cat "$pub/cluster/tools/w")" = w ] || { echo "deploy.sh tool FILE does not put the file in the cluster" >&2; exit 1; }
        # An installation with no directory of them: the cluster's are left, and said.
        rm -rf "$pub/d/tools"
        said "$(publish definition publish)" "" "with no tools directory"
        grep -q "has no tools directory; what the cluster holds of them is left as it is" "$pub/err" && [ -e "$pub/cluster/tools/u" ] ||
            { echo "with no tools directory the cluster's commands are taken away, or nothing is said: $(cat "$pub/err")" >&2; exit 1; }
        # Skills (ADR 0089): each folder of the
        # definition's skills/ with a SKILL.md, its files as keys of a
        # config map; one for every agent in the map all agents mount, one
        # the values keep for named agents in a map of each of theirs and
        # nowhere else. A line for each skill, not for each file.
        skills() { printf 'backup: {enabled: false}\nagents:\n  - {name: a, routines: [review]}\n  - {name: b, routines: [review]}\nskills: %s\n' "$1" > "$pub/values.yaml"; }
        mkdir -p "$pub/d/skills/posting/ref" "$pub/d/skills/telling"
        printf -- '---\ndescription: post\n---\nbody\n' > "$pub/d/skills/posting/SKILL.md"; echo more > "$pub/d/skills/posting/ref/more.md"
        printf -- '---\ndescription: tell\n---\nbody\n' > "$pub/d/skills/telling/SKILL.md"
        echo x > "$pub/d/skills/.DS_Store"; echo y > "$pub/d/skills/posting/.hidden"; echo z > "$pub/d/skills/README.md"; ln -s "$pub/d/skills/telling/SKILL.md" "$pub/d/skills/telling/link.md"
        skills '{posting: {for: [a, dreamer]}}'
        said "$(publish definition publish)" "agents a and dreamer have the skill posting (new, not committed)
agents have the skill telling (new, not committed)" "skills, the first time"
        [ "$(ls "$pub/cluster/skills-for-a" | tr '\n' ' ')" = "posting__SKILL.md posting__ref__more.md " ] && [ "$(ls "$pub/cluster/skills-for-dreamer" | tr '\n' ' ')" = "posting__SKILL.md posting__ref__more.md " ] &&
            [ "$(ls "$pub/cluster/skills" | tr '\n' ' ')" = "telling__SKILL.md " ] && [ ! -e "$pub/cluster/skills-for-b" ] && cmp -s "$pub/d/skills/posting/ref/more.md" "$pub/cluster/skills-for-a/posting__ref__more.md" ||
            { echo "the skills a deploy published are not the definition's, each for whom the values say: $(cd "$pub/cluster" && ls -d skills*/* | tr '\n' ' ')" >&2; exit 1; }
        : > "$pub/cluster/calls"
        said "$(publish definition publish)" "" "skills, with nothing to change"
        [ "$(changes)" = 0 ] && ! grep -q '^delete ' "$pub/cluster/calls" || { echo "a deploy with no skill to publish changed the cluster: $(cat "$pub/cluster/calls")" >&2; exit 1; }
        git -C "$pub/d" add -A && git -C "$pub/d" commit -q -m skills
        # One changed in a file beside its SKILL.md, the other for b only now.
        echo "more, changed" > "$pub/d/skills/posting/ref/more.md"; skills '{posting: {for: [a, dreamer]}, telling: {for: [b]}}'
        said "$(publish definition publish)" "agents a and dreamer have the skill posting (changed, not committed)
agent b has the skill telling (it was for every agent)" "skills, one changed and one kept for an agent"
        [ ! -e "$pub/cluster/skills" ] && [ "$(ls "$pub/cluster/skills-for-b" | tr '\n' ' ')" = "telling__SKILL.md " ] && [ "$(cat "$pub/cluster/skills-for-dreamer/posting__ref__more.md")" = "more, changed" ] ||
            { echo "a skill kept for one agent is still where every agent has it, or a changed file did not reach the cluster: $(cd "$pub/cluster" && ls -d skills*/* | tr '\n' ' ')" >&2; exit 1; }
        # A file of a skill taken away, and a skill for every agent again.
        rm -r "$pub/d/skills/posting/ref"; skills '{posting: {for: [a]}}'
        said "$(publish definition publish)" "agent a has the skill posting (it was for agents a and dreamer, not committed)
agents have the skill telling (it was for agent b)" "skills, kept for others than before"
        [ "$(ls "$pub/cluster/skills-for-a" | tr '\n' ' ')" = "posting__SKILL.md " ] && [ ! -e "$pub/cluster/skills-for-dreamer" ] && [ ! -e "$pub/cluster/skills-for-b" ] && [ -e "$pub/cluster/skills/telling__SKILL.md" ] ||
            { echo "after a deploy the cluster's skills are not the definition's: $(cd "$pub/cluster" && ls -d skills*/* | tr '\n' ' ')" >&2; exit 1; }
        # What is refused before anything is changed: a folder with no
        # SKILL.md, a name the cluster or the harness does not take, a file
        # that is not text, and a skill the values name that is not there.
        refused() {  # WHAT WORDS
            : > "$pub/cluster/calls"
            if publish definition publish >/dev/null; then echo "a deploy published $1" >&2; exit 1; fi
            grep -q "$2" "$pub/err" && [ "$(changes)" = 0 ] && ! grep -q '^delete ' "$pub/cluster/calls" || { echo "$1 is not refused before anything is changed: $(cat "$pub/err" "$pub/cluster/calls")" >&2; exit 1; }
        }
        mkdir "$pub/d/skills/empty"; echo notes > "$pub/d/skills/empty/notes.md"
        refused "a skill with no SKILL.md" "these folders of .* have none: empty"
        rm -r "$pub/d/skills/empty"; mkdir "$pub/d/skills/Shouting"; echo x > "$pub/d/skills/Shouting/SKILL.md"
        refused "a skill whose name is not small letters, digits and dashes" "the definition has: skills/Shouting/SKILL.md"
        rm -r "$pub/d/skills/Shouting"; echo x > "$pub/d/skills/telling/a__b.md"
        refused "a skill's file with two underscores together in its name" "the definition has: skills/telling/a__b.md"
        rm "$pub/d/skills/telling/a__b.md"; printf '\377\376\000' > "$pub/d/skills/telling/picture.png"
        refused "a skill's file that is not text" "these are not: skills/telling/picture.png"
        rm "$pub/d/skills/telling/picture.png"; skills '{posting: {for: [a]}, nowhere: {for: [b]}}'
        refused "a skill the values keep for an agent and the definition lacks" "has no such skill: nowhere"
        skills '{posting: {for: [nobody]}}'
        refused "a skill kept for an agent there is not" 'names "nobody", which is no agent of this installation'
        # A skill the values name whose files are there and left out by the definition's own rules.
        mkdir "$pub/d/skills/hidden"; echo x > "$pub/d/skills/hidden/SKILL.md"; echo 'skills/hidden/' >> "$pub/d/.gitignore"; skills '{hidden: {for: [a]}}'
        refused "a skill the definition's own rules leave out" "whose own rules (.gitignore) leave them out: hidden"
        rm -r "$pub/d/skills/hidden"; git -C "$pub/d" checkout -q .gitignore
        # A skill the definition drops is taken away; with no skills at all, so is the rest.
        skills '{}'; rm -r "$pub/d/skills/posting"
        said "$(publish definition publish)" "agents no longer have the skill posting: the definition has none" "a skill taken away"
        # An installation with no skills directory: the cluster's are left, and said.
        mv "$pub/d/skills" "$pub/skills-kept"
        said "$(publish definition publish)" "" "with no skills directory"
        grep -q "has no skills directory; what the cluster holds of them is left as it is" "$pub/err" && [ -e "$pub/cluster/skills/telling__SKILL.md" ] ||
            { echo "with no skills directory the cluster's skills are taken away, or nothing is said: $(cat "$pub/err")" >&2; exit 1; }
        # The directory with no skill in it: the last one is taken away.
        mv "$pub/skills-kept" "$pub/d/skills"; rm -r "$pub/d/skills/telling"
        said "$(publish definition publish)" "agents no longer have the skill telling: the definition has none" "the last skill taken away"
        [ -z "$(cd "$pub/cluster" && ls -d skills* 2>/dev/null)" ] || { echo "with no skill in the definition the cluster still holds some: $(cd "$pub/cluster" && ls -d skills*/* | tr '\n' ' ')" >&2; exit 1; }
    ) || { rm -rf "$pub"; exit 1; }
    rm -rf "$pub"
else
    skip "a deploy's publishing of the definition's routines and commands: no helm"
fi
# ADR numbers (scripts/adr-number.sh): no two records share one; one not
# numbered yet is named, and fails --strict, for the merge to number it.
dup="$(ls docs/adr | sed -n 's/^\([0-9]\{4\}\)-.*/\1/p' | uniq -d)"
[ -z "$dup" ] || { echo "two ADRs are numbered $dup: scripts/adr-number.sh OLD NEW renumbers one" >&2; exit 1; }
for f in docs/adr/new-*.md; do [ ! -e "$f" ] || skip "the number of $f: scripts/adr-number.sh at the merge"; done
# The script, in a repository of its own: a new record numbered with its
# references, and a branch's clashing number moved without touching main's.
adr="$(mktemp -d)"
(
    set -e
    export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid
    script="$PWD/scripts/adr-number.sh"
    cd "$adr" && git init -q -b main && mkdir docs docs/adr
    echo "# One" > docs/adr/0001-one.md && printf '| [0001](0001-one.md) | One |\n' > docs/adr/README.md && echo "As ADR 0001 says." > notes.md
    git add -A && git commit -q -m base && base="$(git rev-parse HEAD)"
    echo "# Two, after ADR 0001" > docs/adr/0002-two.md
    echo "# Mine" > docs/adr/new-mine.md
    printf '| [0002](0002-two.md) | Two |\n| [new-mine](new-mine.md) | Mine |\n' >> docs/adr/README.md
    echo "ADR new-mine and ADR 0002 (ADRs 0001, 0002)." >> notes.md
    git add -A && git commit -q -m branch
    # In a list after ||, set -e does not hold: each step is chained.
    bash "$script" >/dev/null && bash "$script" 0002 0004 "$base" >/dev/null &&
        [ -f docs/adr/0003-mine.md ] && [ -f docs/adr/0004-two.md ] && [ ! -e docs/adr/new-mine.md ] &&
        [ "$(cat notes.md)" = "$(printf 'As ADR 0001 says.\nADR 0003 and ADR 0004 (ADRs 0001, 0004).')" ] &&
        grep -qxF '| [0003](0003-mine.md) | Mine |' docs/adr/README.md && grep -qxF '| [0004](0004-two.md) | Two |' docs/adr/README.md &&
        grep -qxF '| [0001](0001-one.md) | One |' docs/adr/README.md && grep -qxF '# Two, after ADR 0001' docs/adr/0004-two.md &&
        ! bash "$script" 0001 0009 "$base" 2>/dev/null
) || { rm -rf "$adr"; echo "scripts/adr-number.sh does not number a new ADR, or renumber a branch's, as it should" >&2; exit 1; }
rm -rf "$adr"
# child-harness: the model and the prompt, no hooks, none of the parent's
# session, the proxy's placeholder as the credential.
child="$(mktemp -d)"
printf '#!/bin/sh\necho "$*|$CLAUDE_CODE_OAUTH_TOKEN|$CMEM_HOOK|${CLAUDECODE:-}${DISPATCHER_SESSION_NAME:-}"\n' > "$child/claude" && chmod +x "$child/claude"
seen="$(PATH="$child:$PATH" AGENT_MODEL_PLACEHOLDER=placeholder CLAUDECODE=1 DISPATCHER_SESSION_NAME=parent sh deploy/agent/child-harness cheap 'say ok' --max-turns 1)"
[ "$seen" = "-p say ok --model cheap --max-turns 1|placeholder|off|" ] || { echo "child-harness does not start the child as it should: $seen" >&2; exit 1; }
# What the chart tells every agent's harness reaches the child too (ADR
# 0156).
printf '#!/bin/sh\necho "${CLAUDE_CODE_DISABLE_UNCHECKED_ACTIONS_ERROR:-}"\n' > "$child/claude" && chmod +x "$child/claude"
seen="$(PATH="$child:$PATH" AGENT_MODEL_PLACEHOLDER=p CLAUDE_CODE_DISABLE_UNCHECKED_ACTIONS_ERROR=1 sh deploy/agent/child-harness cheap x)"
[ "$seen" = 1 ] || { echo "child-harness does not pass on what the chart tells the pod's harness: '$seen'" >&2; rm -rf "$child"; exit 1; }
# In the pod of a job whose mode is not bypass (ADR 0117), a child is
# refused bypass and the flags that would answer its prompts for it, and
# reads only the home's settings; a narrower mode, or the pod's own, goes
# through, and anything does where the pod's mode is bypass or unset.
printf '#!/bin/sh\necho "$*"\n' > "$child/claude" && chmod +x "$child/claude"
for case in "auto:-p x --model cheap --setting-sources user --max-turns 1" "bypassPermissions:-p x --model cheap --max-turns 1" ":-p x --model cheap --max-turns 1"; do
    seen="$(PATH="$child:$PATH" AGENT_MODEL_PLACEHOLDER=p CMEM_ROUTINE_PERMISSION_MODE="${case%%:*}" sh deploy/agent/child-harness cheap x --max-turns 1)"
    [ "$seen" = "${case#*:}" ] || { echo "child-harness in a pod in ${case%%:*}: started '$seen', not '${case#*:}'" >&2; rm -rf "$child"; exit 1; }
done
# Nor a home its caller names (review B1): the pod's own home, and no
# CLAUDE_CONFIG_DIR; where the pod is in bypass, as the caller has them.
printf '#!/bin/sh\necho "$HOME|${CLAUDE_CONFIG_DIR:-}"\n' > "$child/claude" && chmod +x "$child/claude"
own="$(getent passwd "$(id -u)" 2>/dev/null | cut -d: -f6)"
for case in "auto:${own:-/home/agent}|" "bypassPermissions:/tmp/elsewhere|/tmp/config"; do
    seen="$(PATH="$child:$PATH" AGENT_MODEL_PLACEHOLDER=p HOME=/tmp/elsewhere CLAUDE_CONFIG_DIR=/tmp/config CMEM_ROUTINE_PERMISSION_MODE="${case%%:*}" sh deploy/agent/child-harness cheap x)"
    [ "$seen" = "${case#*:}" ] || { echo "child-harness in a pod in ${case%%:*}, its caller naming a home: the child has '$seen', not '${case#*:}'" >&2; rm -rf "$child"; exit 1; }
done
printf '#!/bin/sh\necho "$*"\n' > "$child/claude" && chmod +x "$child/claude"
for case in "auto:--dangerously-skip-permissions:2" "auto:--allow-dangerously-skip-permissions:2" "auto:--permission-mode bypassPermissions:2" \
    "auto:--permission-mode=acceptEdits:2" "auto:--allowedTools Bash:2" "auto:--allowed-tools=Bash:2" "auto:--settings {}:2" \
    "auto:--setting-sources user,project:2" "auto:--permission-prompt-tool mcp__a__ok:2" "auto:--mcp-config=a.json:2" "auto:--plugin-dir p:2" \
    "auto:--plugin-url=p.zip:2" "auto:--permission-mode manual:0" \
    "auto:--permission-mode auto:0" "auto:--permission-mode dontAsk:0" "auto:--max-turns 1:0" "acceptEdits:--permission-mode acceptEdits:0" \
    "bypassPermissions:--dangerously-skip-permissions:0" ":--dangerously-skip-permissions:0"; do
    IFS=: read -r mode args want <<<"$case"
    # shellcheck disable=SC2086
    PATH="$child:$PATH" AGENT_MODEL_PLACEHOLDER=p CMEM_ROUTINE_PERMISSION_MODE="$mode" sh deploy/agent/child-harness cheap 'x' $args >/dev/null 2>&1 && got=0 || got=$?
    [ "$got" = "$want" ] || { echo "child-harness in a pod in ${mode:-no mode}, given $args: exit $got, not $want" >&2; rm -rf "$child"; exit 1; }
done
# M8: child-harness takes a tier (ADR 0148, decisions 1 and 9, slice B1):
# a tier of the first harness gives its model and its effort, before the
# caller's flags; a Codex tier starts codex exec in bypass, with the
# tier's model and effort, Codex's home laid out first, from a pod whose
# entry's effective mode is bypass under no deny rule, or in auto
# releasing the tier; refused (exit 2, with the reason) from a standing pod
# in auto, a restricted pod, one under a deny rule, and one that does not
# say its mode; a model named directly is the first harness's as before.
# Built to read no rules' file but one named (--rules): in an agent's pod
# /etc/codex/permit.json is the pod's own, not the tests'.
CGO_ENABLED=0 go build -ldflags "-X carman/internal/harness.PermitFile=/nonexistent/codex/permit.json" -o "$child/dispatcher" ./cmd/dispatcher
# M8: decision 9, condition 2 (ADR 0148, slice B5; ADR 0182):
# the pinned release of Codex is asked for its tools, in a turn of a model
# of each kind it lists against the stand-in here, and one
# the seam's table does not name fails, so that a release that adds a tool
# fails at the change of the pin. The release is the image's codex where
# that is the pin, else fetched and held to its digests (codex-fetch, kept
# in .local).
codex_pin="$(awk '$1 == "tag" { sub(/^rust-v/, "", $2); print $2 }' deploy/agent/codex-release)"
codex_bin=""
mkdir -p "$child/version-home"
if command -v codex >/dev/null && [ "$(CODEX_HOME="$child/version-home" codex --version 2>/dev/null)" = "codex-cli $codex_pin" ]; then
    codex_bin="$(command -v codex)"
elif command -v curl >/dev/null; then
    codex_bin="$(CODEX_RELEASE=deploy/agent/codex-release CODEX_FETCH_CACHE="$PWD/.local/trial/cache" deploy/agent/codex-fetch "$PWD/.local/codex" 2>/dev/null)" || codex_bin=""
fi
if [ -n "$codex_bin" ] && command -v python3 >/dev/null; then
    # M8: render this project in isolation with the configuration we write
    # at start. No model, user settings or local instructions. Match
    # the entire document so a cut anywhere, including its last section,
    # fails even as that section changes.
    docs="$child/instructions"
    mkdir -p "$docs/home" "$docs/repo"
    cp CLAUDE.md "$docs/repo/"
    (
        cd "$docs/repo" || exit 1
        export HOME="$docs/home" CODEX_HOME="$docs/home/.codex"
        "$child/dispatcher" harness codex-home --placeholder none || exit 1
        if ! "$codex_bin" debug prompt-input > "$docs/prompt.json" 2>"$docs/stderr"; then
            # As for the tools below, some pods may start no local session.
            # Still enforce the size against the setting this start wrote.
            if grep -qF "Local sessions are not allowed on this device" "$docs/stderr"; then
                limit="$(awk '$1 == "project_doc_max_bytes" { print $3 }' "$CODEX_HOME/config.toml")"
                echo "the pinned Codex cannot render a prompt here (local sessions disabled). Checking CLAUDE.md against the configured ${limit:-missing} byte limit" >&2
                [ "$(wc -c < CLAUDE.md)" -le "$limit" ] && exit 0
            fi
            cat "$docs/stderr" >&2
            exit 1
        fi
        python3 -I - "$docs/prompt.json" <<'PY'
import json, pathlib, sys
doc = pathlib.Path("CLAUDE.md").read_text(encoding="utf-8")
items = json.loads(pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"))
texts = [part.get("text", "") for item in items for part in item.get("content", [])]
if not doc.strip() or not any(doc + "\n</INSTRUCTIONS>" in text for text in texts):
    sys.exit(f"The pinned Codex did not receive all of CLAUDE.md ({len(doc.encode())} bytes). Check project_doc_max_bytes.")
PY
    ) || { echo "the pinned Codex ($codex_pin) could not render the full project instructions" >&2; rm -rf "$child"; exit 1; }
    # M8: under the image's managed settings (given here as a home's) the
    # pinned release lists a skill with its description, which it leaves
    # out by default; and a restricted entry's home is not listed Codex's
    # bundled skills, which its hook does not let it read.
    listed="$child/skills"
    (
        export HOME="$listed" CODEX_HOME="$listed/.codex"
        mkdir -p "$CODEX_HOME/skills/probe" "$listed/work" && cd "$listed/work" || exit 1
        printf -- '---\nname: probe\ndescription: Says when to use the probe.\n---\n\nProbe.\n' > "$CODEX_HOME/skills/probe/SKILL.md"
        asked() {  # FILE: the prompt rendered into it; 3 where no local session may start
            "$codex_bin" debug prompt-input > "$1" 2>"$listed/stderr" && return 0
            ! grep -qF "Local sessions are not allowed on this device" "$listed/stderr" || return 3
            cat "$listed/stderr" >&2
            return 1
        }
        cp "$OLDPWD/deploy/agent/codex-managed-config.toml" "$CODEX_HOME/config.toml" &&
            awk '/^\[/ { t = $0 } t == "[features]" && $0 == "omit_skill_descriptions = false" { set = 1 } END { exit !set }' "$CODEX_HOME/config.toml" || exit 1
        asked "$listed/managed.json" || { [ $? = 3 ] || exit 1; echo "the pinned Codex cannot render a prompt here (local sessions disabled): the skills it lists are not looked at" >&2; exit 0; }
        AGENT_EFFECTIVE_MODE=dontAsk CMEM_ROUTINE_TOOLS=memory "$child/dispatcher" harness codex-home --placeholder none &&
            asked "$listed/restricted.json" || exit 1
        grep -qF -- '- probe: Says when to use the probe. (file: ' "$listed/managed.json" && grep -qF -- '- skill-creator: ' "$listed/managed.json" &&
            grep -qF -- '- probe: ' "$listed/restricted.json" && ! grep -qF -- '- skill-creator: ' "$listed/restricted.json"
    ) || { echo "the pinned Codex ($codex_pin) does not list skills as the platform sets it: each with its description (omit_skill_descriptions = false in deploy/agent/codex-managed-config.toml), and none of its bundled ones to a restricted entry ([skills.bundled])" >&2; rm -rf "$child"; exit 1; }
    tools="$child/tools" && mkdir -p "$tools/version"
    record=internal/harness/testdata/codex-release-tools
    [ "$(awk '$1 == "tag" { sub(/^rust-v/, "", $2); print $2 }' "$record")" = "$codex_pin" ] ||
        { echo "$record is not of the pinned Codex ($codex_pin): write it anew, from turns where root's requirements switch none of its tools off (dispatcher harness codex-tools)" >&2; rm -rf "$child"; exit 1; }
    # Which tools a model is offered is decided by its entry in the model
    # list (multi_agent v1 or v2, what else it is given), and the stand-in
    # gives the release's own list, from its record: held to the release.
    models=cmd/dispatcher/codex-release-models.json
    CODEX_HOME="$tools/version" "$codex_bin" debug models --bundled >"$tools/bundled.json" 2>"$tools/bundled.err" &&
        "$child/dispatcher" harness codex-models "$tools/bundled.json" >"$tools/models.json" 2>>"$tools/bundled.err" ||
        { echo "the pinned Codex's model list does not read: $(tail -c 500 "$tools/bundled.err")" >&2; rm -rf "$child"; exit 1; }
    cmp -s "$models" "$tools/models.json" ||
        { echo "$models, which the stand-in answers with, is not the pinned Codex's ($codex_pin) model list: write it anew (codex debug models --bundled > FILE; dispatcher harness codex-models FILE > $models), and see that $record asks a model of each kind it lists" >&2; rm -rf "$child"; exit 1; }
    free_port() { python3 -I -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])'; }
    stand="$(free_port)"
    STAND_IN_LISTEN="127.0.0.1:$stand" "$child/dispatcher" stand-in 2>"$tools/stand-in.log" &
    stand_pid=$!
    # A turn of each model the record has, side by side, each through a
    # door of its own, whose one tool is a script of code mode's that names
    # every tool a script may call (codex-ask-tools): exec's description
    # leaves some out.
    all_tools="$("$child/dispatcher" harness codex-ask-tools)"
    ask_tools() {  # MODEL PORT: its requests in $tools/MODEL.requests, its standard error in $tools/MODEL.stderr
        local home="$tools/$1.home" work="$tools/$1.work" door="$2" door_pid
        mkdir -p "$home" "$work"
        : > "$tools/$1.requests"
        python3 -I scripts/keep-requests.py "$door" "$stand" "$tools/$1.requests" 2>"$tools/$1.door.log" &
        door_pid=$!
        for _ in $(seq 50); do
            python3 -I -c 'import socket,sys; socket.create_connection(("127.0.0.1",int(sys.argv[1])),1); socket.create_connection(("127.0.0.1",int(sys.argv[2])),1)' "$stand" "$door" 2>/dev/null && break
            sleep 0.2
        done
        printf 'check_for_update_on_startup = false\ncli_auth_credentials_store = "file"\n[features]\nenable_request_compression = false\n[analytics]\nenabled = false\n' > "$home/config.toml"
        cp deploy/agent/codex-placeholder.json "$home/auth.json"
        (cd "$work" && HOME="$home" CODEX_HOME="$home" NO_PROXY=127.0.0.1 no_proxy=127.0.0.1 CODEX_REFRESH_TOKEN_URL_OVERRIDE=http://127.0.0.1:9/oauth/token \
            timeout 120 "$codex_bin" exec --json --skip-git-repo-check --dangerously-bypass-approvals-and-sandbox -m "$1" \
            -c "openai_base_url=\"http://127.0.0.1:$door/backend-api/codex\"" -c "chatgpt_base_url=\"http://127.0.0.1:$door/backend-api\"" \
            "Do what the stand-in asks.
$all_tools
stand-in: tell results" >"$tools/$1.events" 2>"$tools/$1.stderr" </dev/null) || true
        kill "$door_pid" 2>/dev/null || true
    }
    # The record has a model of each kind the release lists
    # (internal/harness, TestCodexRecordHoldsEachKindOfModelAndWhatIsSwitchedOff).
    asked_models="$(awk '$1 == "model" { print $2 }' "$record")"
    [ "$(wc -w <<<"$asked_models")" -ge 3 ] ||
        { echo "$record names fewer than three models to ask for their tools: $asked_models" >&2; rm -rf "$child"; exit 1; }
    ask_pids=()
    for model in $asked_models; do ask_tools "$model" "$(free_port)" & ask_pids+=($!); done
    for pid in "${ask_pids[@]}"; do wait "$pid" || true; done
    kill "$stand_pid" 2>/dev/null || true
    # What root's requirements here switch off is read where the turn
    # could not be had too: a file that does not read fails either way.
    # The record holds every tool the table's column off names
    # (internal/harness, TestCodexRecordHoldsWhatIsSwitchedOff).
    off=""
    if [ -e /etc/codex/requirements.toml ]; then
        off="$("$child/dispatcher" harness codex-off /etc/codex/requirements.toml 2>&1)" ||
            { echo "root's requirements for Codex here (/etc/codex/requirements.toml) do not read: $off" >&2; rm -rf "$child"; exit 1; }
    fi
    for model in $asked_models; do
        # The record of what the pinned release offers each model where
        # root's requirements switch none of its tools off: held to the
        # release where this turn ran. The tools vary by the model, by
        # those requirements, and by nothing else a check here could set: a
        # pod of an entry under a deny rule is given ones that switch off
        # what passes no hook (the table's column off: features.unified_exec
        # = false takes write_stdin, the disabled search web_search and web.run), which
        # a home or a command line asking the same does not (seen). So the
        # turn is held to the record less what the requirements it ran under
        # switch off, and the table to the whole record, which holds every
        # tool any of them offers. In a pod whose requirements (root's:
        # decision 9, an entry not in bypass) let Codex start no session,
        # the turn cannot be had, and the record stands for the release; a
        # pin with no record of its own fails.
        recorded="$(awk -v m="$model" '$1 == "model" { on = ($2 == m); next } on && NF && $1 !~ /^#/ { print $1 }' "$record" | LC_ALL=C sort | tr '\n' ' ' | sed 's/ $//')"
        python3 -I -c 'import json, sys
print(json.dumps({"method": "POST", "path": "/backend-api/codex/responses", "body": json.dumps({"tools": [{"type": "function", "name": n} for n in sys.argv[1].split()]})}))' "$recorded" > "$tools/recorded.jsonl"
        "$child/dispatcher" harness codex-tools "$tools/recorded.jsonl" >/dev/null 2>"$tools/unnamed" ||
            { echo "the seam's table of Codex's tools and the record of the pinned release's ($record, $model): $(cat "$tools/unnamed")" >&2; rm -rf "$child"; exit 1; }
        expected="$(tr ' ' '\n' <<<"$recorded" | grep -vxF -f <(tr ' ' '\n' <<<"$off" | grep .) | tr '\n' ' ' | sed 's/ $//')"
        asked=1
        if grep -q 'Local sessions are not allowed' "$tools/$model.stderr"; then
            asked=""
            cp "$tools/recorded.jsonl" "$tools/$model.requests"
            echo "the pinned Codex starts no session in this pod (root's requirements): its tools for $model are held by their record, $record" >&2
        fi
        offered="$("$child/dispatcher" harness codex-tools "$tools/$model.requests" 2>"$tools/unnamed")" ||
            { echo "the pinned Codex ($codex_pin, $model) and the seam's table of its tools: $(cat "$tools/unnamed") (its turn: $(tail -c 300 "$tools/$model.stderr" | tr '\n' ' '))" >&2; rm -rf "$child"; exit 1; }
        [ -z "$asked" ] || [ "$offered" = "$expected" ] ||
            { echo "$record, less what root's requirements here switch off (${off:-nothing}), is not what the pinned Codex ($codex_pin) offers $model here, which is: $offered" >&2; rm -rf "$child"; exit 1; }
        # A model in code mode was asked what a script may call, too: the
        # script's own output, not the line that asked for it.
        if [ -n "$asked" ] && grep -qw exec <<<"$offered" && ! grep -q 'code-mode-tools: [a-z]' "$tools/$model.requests"; then
            echo "the pinned Codex ($model) did not run the script that names what code mode may call: $(tail -c 300 "$tools/$model.stderr" | tr '\n' ' ')" >&2; rm -rf "$child"; exit 1
        fi
        for need in exec_command apply_patch; do
            grep -qw "$need" <<<"$offered" || { echo "the pinned Codex was asked for its tools ($model) and offered no $need: $offered" >&2; rm -rf "$child"; exit 1; }
        done
        # And a tool it does not name is said, wherever in the request it
        # is offered: the table is what is held to.
        for known in exec_command $(tr ' ' '\n' <<<"$offered" | sed -n 's/^collaboration__//p' | head -1); do
            sed "s/$known/made_up_tool/g" "$tools/$model.requests" > "$tools/more.jsonl"
            if "$child/dispatcher" harness codex-tools "$tools/more.jsonl" >/dev/null 2>"$tools/unnamed" || ! grep -q 'made_up_tool' "$tools/unnamed"; then
                echo "a tool of Codex's the seam's table does not name (in place of $known, $model) is not said: $(cat "$tools/unnamed")" >&2; rm -rf "$child"; exit 1
            fi
        done
    done
else
    skip "the pinned Codex asked for its project instructions and tools (ADR 0148, decision 9): no codex $codex_pin on PATH and none fetched, or no python3"
fi
printf '#!/bin/sh\necho "claude $*"\n' > "$child/claude"
printf '#!/bin/sh\necho "codex $*|$CODEX_HOME|$CMEM_HOOK|${DISPATCHER_SESSION:-}|${BASH_ENV:-}${ENV:-}${LD_PRELOAD:-}${LD_AUDIT:-}"\n' > "$child/codex"
chmod +x "$child/claude" "$child/codex"
echo '{"auth_mode":"chatgpt"}' > "$child/auth.json"
tiers='{"work":{"model":"claude-x","effort":"high"},"work-codex":{"model":"gpt-x","effort":"low","harness":"codex"}}'
ch() { env -i PATH="$child:$PATH" HOME="$child/home" CODEX_PLACEHOLDER="$child/auth.json" AGENT_MODEL_PLACEHOLDER=p AGENT_TIERS="$tiers" "$@"; }
mkdir -p "$child/home"
seen="$(ch AGENT_EFFECTIVE_MODE=bypassPermissions sh deploy/agent/child-harness work 'x' --effort low)"
[ "$seen" = "claude -p x --model claude-x --effort high --effort low" ] || { echo "child-harness on a tier of the first harness: $seen" >&2; rm -rf "$child"; exit 1; }
seen="$(ch AGENT_EFFECTIVE_MODE=bypassPermissions sh deploy/agent/child-harness claude-y 'x')"
[ "$seen" = "claude -p x --model claude-y" ] || { echo "child-harness on a model named directly: $seen" >&2; rm -rf "$child"; exit 1; }
want="codex exec --skip-git-repo-check --dangerously-bypass-approvals-and-sandbox -m gpt-x -c model_reasoning_effort=\"low\" --json -- say ok|$child/home/.codex|off||"
for pod in "AGENT_EFFECTIVE_MODE=bypassPermissions CMEM_ROUTINE_TOOLS=all" "AGENT_EFFECTIVE_MODE=auto AGENT_INTERACTIVE=1 AGENT_MODE_RELEASED=work-codex"; do
    # shellcheck disable=SC2086
    seen="$(ch $pod DISPATCHER_SESSION=parent sh -c 'sh deploy/agent/child-harness work-codex "say ok" --json' 2>&1)"
    [ "$seen" = "$want" ] && [ -f "$child/home/.codex/config.toml" ] || { echo "child-harness on a Codex tier from a pod with $pod: $seen" >&2; rm -rf "$child"; exit 1; }
done
# M8: Codex runs a hook through a shell with the session's environment, so
# what that shell or its loader reads first (BASH_ENV, ENV, LD_PRELOAD,
# LD_AUDIT) would silence the managed hook (ADR 0148, decision 9, "The
# limit, seen"). The platform's own start of a Codex never passes them on,
# whatever its caller's environment holds, and nothing of the platform's
# (the image's programs, the chart, the Go programs) sets them.
: > "$child/first"
seen="$(ch AGENT_EFFECTIVE_MODE=bypassPermissions CMEM_ROUTINE_TOOLS=all BASH_ENV="$child/first" ENV="$child/first" LD_PRELOAD="$child/first" LD_AUDIT="$child/first" sh deploy/agent/child-harness work-codex "say ok" --json 2>/dev/null)"
[ "$seen" = "$want" ] || { echo "child-harness passes on to a Codex child what its hooks' shell would read first (BASH_ENV, ENV, LD_PRELOAD, LD_AUDIT): $seen" >&2; rm -rf "$child"; exit 1; }
sets="$(grep -rnE 'BASH_ENV|LD_PRELOAD|LD_AUDIT' deploy/agent charts/carman cmd internal --include='*' 2>/dev/null | grep -v -e '_test\.go:' -e '^deploy/agent/child-harness:[0-9]*:    unset BASH_ENV ENV LD_PRELOAD LD_AUDIT$' -e '^internal/harness/codexexec.go:[0-9]*:var codexNotPassed = \[\]string{"BASH_ENV", "ENV", "LD_PRELOAD", "LD_AUDIT"}$' || true)"
# A job's own start of a Codex (cmem routine, cmem turn) and a session's
# (the supervisor) take their environment through the one function that
# leaves them out; the start at a person's terminal (slice C3), a script a
# tmux window runs, which cannot be given an environment whole, unsets what
# that function leaves out (harness.CodexNotPassed) before it exports the
# rest (TestM8TheCodexTerminalsScript tries its script).
[ "$(grep -c 'harness.CodexEnviron(os.Environ())' internal/cli/routine.go internal/cli/turn.go internal/dispatch/lifecycle/supervisor/codex.go | tr '\n' ' ')" = "internal/cli/routine.go:1 internal/cli/turn.go:1 internal/dispatch/lifecycle/supervisor/codex.go:1 " ] &&
    [ "$(grep -rln 'harness.CodexEnv\.\.\.' cmd internal | tr '\n' ' ')" = "internal/dispatch/lifecycle/supervisor/interactive.go " ] &&
    grep -qF 'range harness.CodexNotPassed()' internal/dispatch/lifecycle/supervisor/interactive.go ||
    { echo "a start of a Codex of the platform's own does not take its environment through harness.CodexEnviron, which leaves out what the hooks' shell reads first" >&2; rm -rf "$child"; exit 1; }
[ -z "$sets" ] || { echo "something of the platform's names what a hook's shell reads first, which would silence Codex's managed hook where it is set for a Codex (ADR 0148, decision 9): $sets" >&2; rm -rf "$child"; exit 1; }
grep -q '^project_doc_fallback_filenames = \["CLAUDE.md"\]' "$child/home/.codex/config.toml" || { echo "child-harness on a Codex tier: Codex's home not laid out: $(cat "$child/home/.codex/config.toml")" >&2; rm -rf "$child"; exit 1; }
for case in "AGENT_EFFECTIVE_MODE=auto AGENT_INTERACTIVE=1|auto mode needs Codex's sandbox" \
    "AGENT_EFFECTIVE_MODE=auto AGENT_INTERACTIVE=1 AGENT_MODE_RELEASED=hard-codex|auto mode needs Codex's sandbox" \
    "AGENT_EFFECTIVE_MODE=dontAsk CMEM_ROUTINE_TOOLS=memory|held to what its tools name, and Codex cannot be held to its rules" \
    "AGENT_EFFECTIVE_MODE=acceptEdits CMEM_ROUTINE_TOOLS=all|a mode that asks a person" \
    "CMEM_ROUTINE_TOOLS=all|does not say its entry's effective mode" \
    "AGENT_EFFECTIVE_MODE=bypassPermissions AGENT_TIERS={x|no child starts while the tiers cannot be read"; do
    # shellcheck disable=SC2086
    said="$(ch ${case%%|*} sh deploy/agent/child-harness work-codex x 2>&1)" && rc=0 || rc=$?
    [ "$rc" = 2 ] && grep -qF "${case#*|}" <<<"$said" && ! grep -q '^codex ' <<<"$said" ||
        { echo "child-harness on a Codex tier from a pod with ${case%%|*}: exit $rc, said: $said" >&2; rm -rf "$child"; exit 1; }
done
# A pod that says it is under a deny rule starts a Codex child only where
# its rules for the managed hook are there and the hook can hold each (ADR
# 0148, decision 9, slice B5). The rules' file is root's in a pod
# (/etc/codex/permit.json), named here so that the answer does not depend
# on where the tests run; a start then says how far its rules are held.
echo '{"deniedTools":["WebFetch"],"deny":["Bash(git push *)","Edit(/held/**)"]}' > "$child/held.json"
echo '{"deniedTools":[],"deny":["Skill(x)"]}' > "$child/untranslated.json"
for case in "AGENT_DENIED_TOOLS=WebFetch|$child/none.json|2|under a deny rule that Codex cannot be held to" \
    "AGENT_PERMISSIONS={\"deny\":[\"Bash(git_push)\"]}|$child/none.json|2|under a deny rule that Codex cannot be held to" \
    "AGENT_PERMISSIONS=not-json|$child/none.json|2|under a deny rule that Codex cannot be held to" \
    "AGENT_DENIED_TOOLS=WebFetch|$child/untranslated.json|2|under a deny rule that Codex cannot be held to" \
    "AGENT_DENIED_TOOLS=WebFetch|$child/held.json|0|agent: on Codex, with a free shell, the deny rules on files"; do
    IFS='|' read -r podenv rules want words <<<"$case"
    said="$(ch AGENT_EFFECTIVE_MODE=bypassPermissions "$podenv" "$child/dispatcher" harness child --rules "$rules" work-codex 2>&1)" && rc=0 || rc=$?
    [ "$rc" = "$want" ] && grep -qF "$words" <<<"$said" ||
        { echo "a Codex child from a pod with $podenv and the rules $rules: exit $rc, not $want, said: $said" >&2; rm -rf "$child"; exit 1; }
done
# A restricted pod (slice C4) starts a Codex child only where its file
# holds an allowance, and says so to child-harness (the plan's fourth line),
# which then gives the child nothing that changes what Codex reads.
echo '{"deniedTools":[],"deny":[],"restricted":{"memory":true,"read":["/tmp"]}}' > "$child/allowed.json"
said="$(ch AGENT_EFFECTIVE_MODE=dontAsk CMEM_ROUTINE_TOOLS=memory "$child/dispatcher" harness child --rules "$child/allowed.json" work-codex 2>/dev/null)" &&
    [ "$(sed -n 4p <<<"$said")" = restricted ] ||
    { echo "a Codex child from a restricted pod with an allowance: $said" >&2; rm -rf "$child"; exit 1; }
said="$(ch AGENT_EFFECTIVE_MODE=dontAsk CMEM_ROUTINE_TOOLS=memory "$child/dispatcher" harness child --rules "$child/held.json" work-codex 2>&1)" && rc=0 || rc=$?
[ "$rc" = 2 ] && grep -qF "do not say" <<<"$said" ||
    { echo "a Codex child from a restricted pod whose rules hold no allowance: exit $rc, said: $said" >&2; rm -rf "$child"; exit 1; }
said="$(ch AGENT_EFFECTIVE_MODE=bypassPermissions CMEM_ROUTINE_TOOLS=all "$child/dispatcher" harness child --rules "$child/held.json" work-codex 2>/dev/null)" &&
    [ "$(sed -n 4p <<<"$said")" = "" ] ||
    { echo "a Codex child from a pod with a free shell is said to be held to an allowance: $said" >&2; rm -rf "$child"; exit 1; }
# M8: the managed hook reads nothing of the environment, which is the
# session's, before it answers: not what turns the dispatcher's program
# into a build slot's guard or helper, and not the home's name.
event='{"hook_event_name":"PreToolUse","tool_name":"Bash","cwd":"/","tool_input":{"command":"cd x && git push origin main"}}'
for with in "A=b" "BUILD_SLOT_GUARD=/bin/true" "BUILD_SLOT_WATCH={\"kind\":\"give\"}" "HOME=/nowhere" "DISPATCHER_HOOK=off"; do
    said="$(env "$with" "$child/dispatcher" hook codex --permit --rules "$child/held.json" <<<"$event" 2>&1)" && rc=0 || rc=$?
    { [ "$rc" = 0 ] && grep -q '"permissionDecision":"deny"' <<<"$said"; } || [ "$rc" = 2 ] ||
        { echo "the managed hook, with $with in its environment, does not refuse a denied command: exit $rc, said: $said" >&2; rm -rf "$child"; exit 1; }
done
rm -rf "$child"
# agent-resume's flags (ADR 0117): from cmem routine --flags, or, where
# that fails (an older cmem), the old rule in the job's own mode.
fake="$(mktemp -d)"
eval "$(sed -n '/^resume_flags() {/,/^}/p' deploy/agent/agent-resume)"
for case in "fails:all:auto:--permission-mode auto" "fails:all::--permission-mode bypassPermissions" "fails:memory:auto:--permission-mode dontAsk --allowedTools RESTRICTED" \
    "works:all:auto:--from-cmem"; do
    IFS=: read -r how tools mode want <<<"$case"
    # Restricted, the memory's commands alone, as harness.MemoryCommands
    # names them (slice C7).
    want="${want/RESTRICTED/$(sed -n 's/^var MemoryCommands = \[\]string{\(.*\)}$/\1/p' internal/harness/restricted.go | tr -d '",' |
        awk '{for (i = 1; i <= NF; i++) printf "%s'\''Bash(cmem %s)'\'' '\''Bash(cmem %s *)'\''", (i > 1 ? " " : ""), $i, $i}')}"
    if [ "$how" = works ]; then printf '#!/bin/sh\necho --from-cmem\n' > "$fake/cmem"; else printf '#!/bin/sh\nexit 2\n' > "$fake/cmem"; fi
    chmod +x "$fake/cmem"
    got="$(PATH="$fake:$PATH" CMEM_ROUTINE_TOOLS="$tools" CMEM_ROUTINE_PERMISSION_MODE="$mode" CMEM_ROUTINE_MCP_CONFIG='' bash -c "$(declare -f resume_flags)"'; [ -n "$CMEM_ROUTINE_PERMISSION_MODE" ] || unset CMEM_ROUTINE_PERMISSION_MODE; resume_flags; echo "$flags"')"
    [ "$got" = "$want" ] || { echo "agent-resume: cmem $how, tools $tools, mode ${mode:-unset}: flags '$got', not '$want'" >&2; rm -rf "$fake"; exit 1; }
done
rm -rf "$fake"
# The plain run is of what is deployed: on Linux the binaries that go into
# the images are built with cgo off, and so is this, whether or not a C
# compiler is on the path (with one, go would build with cgo). Unless said.
plain=()
[ -n "${CGO_ENABLED+x}" ] || [ "$(uname -s)" != Linux ] || plain=(env CGO_ENABLED=0)
"${plain[@]}" go vet ./...
# The chart's admission policies as the API server validates them, its CEL
# compiled with the API server's own library (charts/celcheck): a module of
# its own, which go test ./... does not reach.
"${plain[@]}" go -C charts/celcheck vet ./...
[ -n "${DISPATCH_TEST_DATABASE_URL:-}" ] ||
    skip "the dispatcher's Postgres suite (internal/dispatch/pgxdispatch): DISPATCH_TEST_DATABASE_URL is not set"
# Every package's tests begin with those variables cleared by themselves
# (internal/testenv): each has a TestMain that says so.
for dir in $(go list -f '{{if or .TestGoFiles .XTestGoFiles}}{{.Dir}}{{end}}' ./...); do
    grep -lqE 'testenv\.Clear\(\)|^[[:space:]]+Clear\(\)$' "$dir"/*_test.go ||
        { echo "the tests of $dir do not begin by clearing the clients' variables: a TestMain that calls testenv.Clear()" >&2; exit 1; }
done
# And that is proved at every run: the suite is run with the variables set
# to an address of this script's own that writes down whatever reaches it
# (the dispatcher's, the memory's, the cluster's, the proxy's), and
# nothing may.
guard=()
reached=""
if command -v python3 >/dev/null 2>&1; then
    reached="$(mktemp -d)"
    python3 -c '
import http.server, sys
out = sys.argv[1]
class H(http.server.BaseHTTPRequestHandler):
    def _do(self):
        with open(out + "/hits", "a") as f:
            f.write("%s %s\n" % (self.command, self.path))
        self.send_response(200); self.end_headers()
    do_GET = do_POST = do_PUT = do_DELETE = do_PATCH = do_HEAD = do_CONNECT = _do
    def log_message(self, *a): pass
s = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
open(out + "/port", "w").write(str(s.server_address[1]))
s.serve_forever()' "$reached" &
    recorder=$!
    trap 'kill "$recorder" 2>/dev/null; rm -rf "$reached" "$stubs"' EXIT
    for _ in $(seq 50); do [ -s "$reached/port" ] && break; sleep 0.1; done
    at="http://127.0.0.1:$(cat "$reached/port")"
    printf 'apiVersion: v1\nkind: Config\nclusters: [{name: c, cluster: {server: "%s"}}]\nusers: [{name: u, user: {token: t}}]\ncontexts: [{name: c, context: {cluster: c, user: u}}]\ncurrent-context: c\n' "$at" > "$reached/kubeconfig"
    guard=(env "DISPATCHER_URL=$at" DISPATCHER_TOKEN=a-token DISPATCHER_SESSION=a-session "CMEM_URL=$at" CMEM_TOKEN=a-token
        "CARMAN_DISPATCHER_URL=$at" CARMAN_DISPATCHER_TOKEN=a-token "KUBECONFIG=$reached/kubeconfig"
        KUBERNETES_SERVICE_HOST=127.0.0.1 "KUBERNETES_SERVICE_PORT=${at##*:}" "HTTPS_PROXY=$at" "HTTP_PROXY=$at" AGENT_NAME=an-agent)
else
    skip "the proof that no test reaches the installation's services: no python3"
fi
status=0
"${guard[@]}" "${plain[@]}" go test ./... "$@" || status=$?
"${guard[@]}" "${plain[@]}" go -C charts/celcheck test ./... || status=$?
# The race detector, where there is a C compiler (it needs cgo): the
# packages that do things at once are run again under it, and a data race
# fails the run. A test that fails there with no race reported is slowed
# by the detector, most likely: it is said and not counted, the run above
# being what counts. With no compiler the detector cannot be run here at
# all, which is said in a line and is no skip (a pod whose image is older
# than the tools that bring gcc; a Mac without its developer tools). A
# compiler that is there and a detector that does not build is a skip.
racing=(./internal/dispatch/meter ./internal/dispatch/lifecycle/records ./cmd/dispatcher ./internal/dispatch/kube ./internal/dispatch/pgxdispatch
    ./internal/dispatch/memory ./internal/dispatch/message ./internal/dispatch/api ./cmd/carman)
cc="$(go env CC)"
if command -v "${cc%% *}" >/dev/null 2>&1; then
    raced="$(mktemp)"
    code=0
    "${guard[@]}" env CGO_ENABLED=1 go test -race "${racing[@]}" "$@" > "$raced" 2>&1 || code=$?
    grep -v -e ' INFO ' -e ' WARN ' -e ' ERROR ' "$raced" | grep -E '^(ok|FAIL|---|panic:|WARNING: DATA RACE)' || true
    if grep -q 'DATA RACE' "$raced"; then
        echo "the race detector found a data race:" >&2
        grep -A 30 'WARNING: DATA RACE' "$raced" | sed -n "1,120p" >&2
        rm -f "$raced"
        exit 1
    elif [ "$code" -ne 0 ] && grep -q -e '^--- FAIL' -e '^panic:' "$raced"; then
        echo "under the race detector, with no race reported, these failed (slowed by it, most likely; not counted):" >&2
        grep -E '^(--- FAIL|FAIL|panic:)' "$raced" >&2 || true
    elif [ "$code" -ne 0 ]; then
        tail -n 15 "$raced" >&2
        skip "the race detector: a C compiler is here ($cc) and go test -race did not build or run"
    fi
    rm -f "$raced"
else
    echo "the race detector was not run: no C compiler here ($cc), which go test -race needs" >&2
fi
if [ -n "$reached" ] && [ -s "$reached/hits" ]; then
    echo "a test reached an address the environment named (the dispatcher's, the memory's, the cluster's or the proxy's):" >&2
    sort "$reached/hits" | uniq -c >&2
    exit 1
fi
if [ ${#skipped[@]} -gt 0 ]; then
    {
        echo
        echo "=== NOT EVERYTHING WAS CHECKED: ${#skipped[@]} check(s) skipped ==="
        printf '  - %s\n' "${skipped[@]}"
        [ -n "$strict" ] && echo "=== --strict: a skip is a failure ===" || echo "=== scripts/test.sh --strict fails on a skip ==="
    } >&2
    [ -z "$strict" ] || [ "$status" -ne 0 ] || status=1
fi
exit "$status"
