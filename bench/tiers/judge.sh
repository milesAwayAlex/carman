#!/usr/bin/env bash
# A judge of the tiers' evaluation (ADR 0148, E2; wired in E3): the seam's
# command (`tiers score --judge FAMILY=COMMAND`), which reads a question as
# JSON on its standard input and prints {"verdict": "yes"|"no", "reason": ...}.
#
#   bench/tiers/judge.sh claude|codex MODEL-OR-TIER [CLONE]
#
# It asks one model, by the agent pod's child-harness (a tier's name, or a
# model of the first harness), with no tools: on the first harness none
# are given (--tools ""), on Codex its shell and the rest are switched
# off and it runs in an empty directory of its own. The candidate is the
# run's words, fenced and called untrusted by the scorer; a judge given no
# tool cannot act on what they say. Where CLONE is given and the question
# names a commit, the lines the candidate cites (PATH:LINE) are given from
# the clone at that commit, forty either side, so that the judge reads the
# code as reviewed and not the claim alone.
set -euo pipefail
family="${1:-}" model="${2:-}" clone="${3:-}"
case "$family" in claude | codex) ;; *) echo "judge: say claude|codex MODEL-OR-TIER [CLONE]" >&2; exit 2 ;; esac
[ -n "$model" ] || { echo "judge: say the model or tier" >&2; exit 2; }
here="$(mktemp -d)"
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
if [ "$family" = claude ]; then
    child-harness "$model" - --tools "" --output-format text < "$here/prompt.md" > "$here/answer.txt" 2> "$here/err.txt" ||
        { tail -5 "$here/err.txt" >&2; exit 1; }
else
    mkdir -p "$here/empty"
    (cd "$here/empty" && child-harness "$model" - --disable shell_tool --disable unified_exec --disable view_image --disable sleep_tool \
        --ephemeral --output-last-message "$here/answer.txt" < "$here/prompt.md" > "$here/out.txt" 2> "$here/err.txt") ||
        { tail -5 "$here/err.txt" >&2; exit 1; }
fi
# The last JSON object of the answer that has a verdict.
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
if found is None:
    sys.exit("judge: no verdict in the answer: " + text[:300])
print(json.dumps(found))
PY
