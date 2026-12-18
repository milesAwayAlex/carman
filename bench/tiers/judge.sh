#!/usr/bin/env bash
# A judge of the tiers' evaluation (ADR 0148, E2; wired in E3): the seam's
# command (`tiers score --judge FAMILY=COMMAND`), which reads a question as
# JSON on its standard input and prints {"verdict": "yes"|"no", "reason": ...}.
#
#   bench/tiers/judge.sh claude|codex MODEL-OR-TIER [CLONE]
#
# It asks one model with nothing to act with. On the first harness, by
# the agent pod's child-harness (a tier's name, or a model): no built-in
# tool (--tools ""), no MCP server (--strict-mcp-config with none), no
# slash command. On Codex, by codex exec itself in a home of the judge's
# own (no MCP server, no instructions; the placeholder sign-in the egress
# proxy replaces, as child-harness lays it out), the tier's model and
# effort asked of the seam, in a read-only sandbox (which a pod cannot
# start: any command it would run fails) with its shell, code mode,
# agents, web search and the rest switched off, in an empty directory.
# Its patch tool is still offered, and the read-only sandbox refuses what
# it would write. The candidate is the run's words, fenced and called
# untrusted by the scorer; a judge that cannot act cannot be made to. Where CLONE is given and the question
# names a commit, the lines the candidate cites (PATH:LINE) are given from
# the clone at that commit, forty either side, so that the judge reads the
# code as reviewed and not the claim alone.
set -euo pipefail
family="${1:-}" model="${2:-}" clone="${3:-}"
case "$family" in claude | codex) ;; *) echo "judge: say claude|codex MODEL-OR-TIER [CLONE]" >&2; exit 2 ;; esac
[ -n "$model" ] || { echo "judge: say the model or tier" >&2; exit 2; }
mkdir -p "${XDG_CACHE_HOME:-$HOME/.cache}"
here="$(mktemp -d "${XDG_CACHE_HOME:-$HOME/.cache}/judge.XXXXXX")"
trap 'rm -rf "$here"' EXIT
cat > "$here/question.json"
python3 -I - "$here/question.json" "$clone" > "$here/prompt.md" <<'PY'
import json, re, subprocess, sys
q = json.load(open(sys.argv[1]))
clone = sys.argv[2]
parts = [
    "You are one of two independent judges in an evaluation of code reviews and decisions. "
    "Answer the question about the candidate below. Reply with one JSON object and nothing else: "
    '{"verdict": "yes" or "no", "reason": "one or two sentences"}.',
    q.get("untrusted", ""),
    "Question: " + q.get("question", ""),
]
if q.get("repository"):
    parts.append("Repository: %s, at commit %s." % (q["repository"], q.get("commit", "")))
if q.get("reference"):
    parts.append("Reference (what is already known, for comparison):\n" + q["reference"])
cand = q.get("candidate", "")
if clone and q.get("commit"):
    seen, shown, total = set(), [], 0
    for path, line in re.findall(r"([\w./-]+\.[A-Za-z0-9]+):(\d+)", cand):
        path = path.lstrip("./")
        key = (path, int(line) // 40)
        if key in seen or len(shown) >= 8:
            continue
        seen.add(key)
        try:
            text = subprocess.run(["git", "-C", clone, "-c", "core.fsmonitor=", "show", "%s:%s" % (q["commit"], path)],
                                  capture_output=True, text=True, timeout=30, check=True).stdout
        except Exception:
            continue
        lines = text.splitlines()
        n = int(line)
        lo, hi = max(1, n - 40), min(len(lines), n + 40)
        if lo > len(lines) or total > 600:
            continue
        total += hi - lo + 1
        body = "\n".join("%5d  %s" % (i, lines[i - 1]) for i in range(lo, hi + 1))
        shown.append("%s, lines %d to %d, at the commit reviewed:\n```\n%s\n```" % (path, lo, hi, body))
    if shown:
        parts.append("The code the candidate cites, as it stood:\n\n" + "\n\n".join(shown))
parts.append(cand)
parts.append('Reply with the JSON object only: {"verdict": "yes" or "no", "reason": "..."}.')
print("\n\n".join(p for p in parts if p))
PY
cd "$here"
echo '{"mcpServers": {}}' > "$here/mcp.json"
if [ "$family" = claude ]; then
    child-harness "$model" - --tools "" --strict-mcp-config --disable-slash-commands \
        --output-format text < "$here/prompt.md" > "$here/answer.txt" 2> "$here/err.txt" ||
        { tail -5 "$here/err.txt" >&2; exit 1; }
else
    # The tier's model and effort, as child-harness asks the seam; a model
    # named directly at its default effort.
    effort=""
    # The seam is asked as child-harness asks it, and its refusal (a pod
    # that may not start a Codex child) is kept: the judge runs codex exec
    # itself, in a read-only sandbox narrower than child-harness's bypass,
    # but not past a refusal.
    if python3 -c 'import json, os, sys; sys.exit(0 if sys.argv[1] in json.loads(os.environ.get("AGENT_TIERS") or "{}") else 1)' "$model"; then
        plan="$(dispatcher harness child "$model")" || { echo "judge: the harness seam refuses a Codex child here (exit $?)" >&2; exit 2; }
        [ "$(sed -n 1p <<<"$plan")" = codex ] || { echo "judge: $model is not a Codex tier" >&2; exit 2; }
        [ "$(sed -n 4p <<<"$plan")" != restricted ] || { echo "judge: this pod is held to what its tools name; no Codex judge here" >&2; exit 2; }
        model="$(sed -n 2p <<<"$plan")" effort="$(sed -n 3p <<<"$plan")"
    fi
    mkdir -p "$here/empty" "$here/home"
    dispatcher harness codex-home --home "$here/home" --mcp "$here/mcp.json" >/dev/null || { echo "judge: Codex's home was not laid out" >&2; exit 1; }
    (cd "$here/empty" && env -u CLAUDECODE -u DISPATCHER_SESSION -u CODEX_THREAD_ID -u BASH_ENV -u ENV \
        CMEM_HOOK=off DISPATCHER_HOOK=off CODEX_HOME="$here/home" \
        codex exec --skip-git-repo-check --sandbox read-only -m "$model" ${effort:+-c "model_reasoning_effort=\"$effort\""} \
        -c 'web_search="disabled"' --disable shell_tool --disable unified_exec --disable code_mode_host --disable multi_agent \
        --disable collaboration_modes --disable goals --disable image_generation --disable view_image --disable sleep_tool \
        --disable browser_use --disable computer_use --disable in_app_browser \
        --ephemeral --output-last-message "$here/answer.txt" - < "$here/prompt.md" > "$here/out.txt" 2> "$here/err.txt") ||
        { tail -5 "$here/err.txt" >&2; exit 1; }
fi
# The first JSON object of the answer that has a verdict: the answer is
# asked to be that object alone, and a candidate quoted back after it
# does not set it.
python3 -I - "$here/answer.txt" <<'PY'
import json, re, sys
text = open(sys.argv[1]).read()
found = None
for m in re.finditer(r"\{[^{}]*\}", text):
    try:
        o = json.loads(m.group(0))
    except ValueError:
        continue
    if isinstance(o, dict) and str(o.get("verdict", "")).lower() in ("yes", "no"):
        found = {"verdict": str(o["verdict"]).lower(), "reason": str(o.get("reason", ""))[:1000]}
        break
if found is None:
    sys.exit("judge: no verdict in the answer: " + text[:300])
print(json.dumps(found))
PY
