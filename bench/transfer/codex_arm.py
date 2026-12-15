"""The transfer benchmark's arms on Codex (ADR 0148, slice E1; M8).

On Codex the arms keep their names and are configured through Codex's own
files (ADR 0148, "E1. M8: the transfer benchmark with a Codex arm"):

  none       no memory: no AGENTS.md paragraph, no hooks, Codex's own
             memories off
  oracle     the lesson written into the task's AGENTS.md (each checkout's)
  cmem       the instruction paragraph in $CODEX_HOME/AGENTS.md, no hooks:
             a shell and the CLI only. This is M8's arm
  cmem_hook  `cmem hook codex` on Codex's events, as the image's managed
             hooks run it

Codex's own memories (the ADR's `builtin`, reported and not part of M8) are
held off by the agent image's managed configuration, above any home's, so
that arm is refused here, as are the arms that exist for Claude Code's
built-in memory alone.

Each session is a `codex exec --json` turn started here, in bypass (Codex's
sandbox does not start in an unprivileged pod; ADR 0149), with a home of
the workspace's own (CODEX_HOME): its config.toml, the placeholder sign-in
the image carries (the proxy puts the real one on), and for `cmem` its
AGENTS.md. The image's hooks (/etc/codex/hooks.json) run in every session;
an arm with no hooks has them switched off by their own switches (CMEM_HOOK,
DISPATCHER_HOOK), and the dispatcher's hook is off in every arm.

What a session used is read from the stream (turn.completed's usage is the
conversation's whole use so far, so a resumed session's is less what the
conversation had used before it) and the plan's standing from the
rate_limits Codex keeps in its conversation's file. Dollars only where a
price is given (CODEX_PRICES, MODEL=IN/OUT/W5M/W1H/READ in dollars a
million tokens, as the dispatcher's own table is written): the second
provider's list prices are the installation's to say.
"""

from __future__ import annotations

import json
import os
import re
import shutil
import tomllib
from pathlib import Path

ARMS = ("none", "oracle", "cmem", "cmem_hook")
REFUSED = {
    "builtin": "Codex's own memories are held off by the image's managed configuration (features.memories)",
}

BIN = os.environ.get("CARMAN_CODEX_BIN", "codex")
MANAGED = Path(os.environ.get("CARMAN_CODEX_MANAGED", "/etc/codex"))
# The placeholder sign-in the agent image carries: it names no account,
# and the proxy's meter puts the plan's sign-in on each request.
PLACEHOLDERS = tuple(Path(p) for p in (os.environ.get("CARMAN_CODEX_PLACEHOLDER"), "/usr/local/lib/codex/auth.json") if p)
# The plan's "fast and affordable model for easier tasks" in its model list
# (asked of the plan's backend on 2026-12-15): the counterpart of the first
# harness's cheapest, the benchmark's default there. The installation's meter
# for trials must list it (egress.model.trials.models).
DEFAULT_MODEL = "gpt-6-luna"
# Set by bench/transfer/trial-run.sh in the pod of the trial it made for
# the run, and nowhere else: Codex runs in bypass only where it is said so.
TRIAL_POD = "CARMAN_BENCH_TRIAL_POD"

# What a session of the benchmark is given of the environment it is started
# in, and nothing else: the way out through the proxy and the trust in its
# authority, the locale and the path. Not the memory or the dispatcher of
# the pod, a credential, or the cluster the pod is in (kubectl's in-cluster
# configuration is read from KUBERNETES_SERVICE_*): the cases are about
# kubectl, and a session in bypass must reach no cluster, as Claude Code's,
# in a container, reached none. trial-run.sh also makes the pod with none
# of those in its own environment or volumes.
KEPT = ("PATH", "LANG", "LANGUAGE", "TERM", "USER", "LOGNAME", "SHELL", "TMPDIR",
        "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "no_proxy",
        "SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS", "CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE", "GIT_SSL_CAINFO")


def unusable() -> str:
    """Why Codex cannot run a session here, or "" where it can: only in the
    trial's pod made for the run (TRIAL_POD), a job with every tool, and
    never where the image's requirements hold Codex (ADR 0148, decision 9).
    Never on a person's machine or in another agent's pod."""
    if os.environ.get(TRIAL_POD) != "1":
        return "this is not the trial's pod made for the run (bench/transfer/trial-run.sh)"
    if not shutil.which(BIN):
        return f"no {BIN} on the path"
    requirements = MANAGED / "requirements.toml"
    if requirements.exists():
        try:
            held = tomllib.loads(requirements.read_text()).get("allow_local") is False
        except (OSError, tomllib.TOMLDecodeError):
            held = True
        if held:
            return f"{requirements} holds Codex here (allow_local = false: this pod's entry may not run it in bypass)"
    # Under a deny rule the managed hook (HELD_COMMANDS) would hold the
    # benchmark's sessions to it, in every arm.
    permit = MANAGED / "permit.json"
    if permit.exists():
        try:
            rules = json.loads(permit.read_text())
            held = bool(rules.get("deny") or rules.get("deniedTools"))
        except (OSError, ValueError, AttributeError):
            held = True
        if held:
            return f"{permit} holds a Codex in this pod to deny rules, which the benchmark's sessions would be under"
    return ""


# The commands the image's managed hooks run, each switched off by its own
# variable in an arm that has none (CMEM_HOOK, DISPATCHER_HOOK). A hook added
# there needs its own switch here, or `cmem` is no longer `cmem` alone
# (bench/transfer/test_codex.py holds deploy/agent/codex-hooks.json to it).
MANAGED_COMMANDS = {"cmem hook codex": "CMEM_HOOK", "dispatcher hook codex": "DISPATCHER_HOOK"}

# The managed hook that holds a pod's Codex to its entry's deny rules (ADR
# 0148, decision 9; slice B5) has no switch, and must have none: nothing a
# session sets may silence it. In a pod under no rule it asks and says
# nothing, in any arm, and the benchmark runs in no other (unusable()).
HELD_COMMANDS = {"/usr/local/bin/dispatcher hook codex --permit"}


# The first words the managed hook tells a restricted session at its start
# (internal/harness, Permit.LimitsText): a session held as the dreamer is.
HELD_TOLD = "You are working with limited tools, set when you were started"


def managed_hook() -> bool:
    """Whether the image's managed hooks run `cmem hook codex`."""
    try:
        return "cmem hook codex" in (MANAGED / "hooks.json").read_text()
    except OSError:
        return False


def placeholder() -> Path | None:
    for path in PLACEHOLDERS + (Path(os.environ.get("CODEX_HOME", "~/.codex")).expanduser() / "auth.json",):
        if path.is_file():
            return path
    return None


def config(model: str, effort: str) -> str:
    """The home's config.toml. What the image pins (hooks on, Codex's own
    memories off, no compression) is above it in /etc/codex."""
    lines = [
        "# The transfer benchmark's home for Codex (bench/transfer, --harness codex).",
        f"model = {json.dumps(model)}",
        "project_doc_fallback_filenames = []",
        "check_for_update_on_startup = false",
        'cli_auth_credentials_store = "file"',
    ]
    if effort:
        lines.append(f"model_reasoning_effort = {json.dumps(effort)}")
    lines += ["", "[features]", "memories = false", "", "[analytics]", "enabled = false", ""]
    return "\n".join(lines)


def prepare(ws, instruction: str, service_env: dict[str, str]) -> None:
    """Lay out the workspace's Codex home and the arm's files and switches."""
    home = ws.dir / ".codex"
    home.mkdir(exist_ok=True)
    (ws.dir / ".home").mkdir(exist_ok=True)
    (home / "config.toml").write_text(config(ws.model, ws.effort))
    auth = placeholder()
    if auth is None:
        raise RuntimeError("no placeholder sign-in for Codex (the agent image's /usr/local/lib/codex/auth.json)")
    shutil.copy(auth, home / "auth.json")
    os.chmod(home / "auth.json", 0o600)
    # The dispatcher's hook never runs here: the sessions are the
    # benchmark's, not the pod's.
    ws.env["DISPATCHER_HOOK"] = "off"
    if ws.arm != "cmem_hook":
        ws.env["CMEM_HOOK"] = "off"
    if ws.arm == "oracle" and "lesson" in ws.case:
        for repo in ws.checkouts():
            (ws.dir / repo / "AGENTS.md").write_text(f"# What you were told before\n\n{ws.case['lesson']}\n")
    if ws.arm in ("cmem", "cmem_hook"):
        ws.env.update(service_env)
        ws.env.pop("CLAUDE_CODE_DISABLE_AUTO_MEMORY", None)
    if ws.arm == "cmem":
        (home / "AGENTS.md").write_text(instruction)
    if ws.arm == "cmem_hook" and not managed_hook():
        raise RuntimeError(f"the arm cmem_hook needs the image's managed hooks ({MANAGED}/hooks.json running cmem hook codex)")


def environment(base: dict[str, str], ws) -> dict[str, str]:
    """A session's environment: the pod's (its proxy and certificates),
    less what is the pod's own, with the workspace's home and the arm's."""
    env = {k: v for k, v in base.items() if k in KEPT or k.startswith("LC_")}
    env.update({"CODEX_HOME": str(ws.dir / ".codex"), "HOME": str(ws.dir / ".home"), "TZ": "UTC"})
    env.update(ws.env)
    return env


def args(model: str, effort: str, resume: str | None, held: list[str] | None = None) -> list[str]:
    """`codex exec`'s arguments, the prompt to come on standard input, as
    the platform starts a headless turn (internal/harness CodexExec); held,
    the flags that hold a restricted routine's session where no pod's
    managed hook does (`cmem routine --flags --harness codex`)."""
    out = [BIN, "exec", "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "-m", model]
    if effort:
        out += ["-c", f"model_reasoning_effort={json.dumps(effort)}"]
    out += held or []
    if resume:
        if not re.fullmatch(r"[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}", resume):
            raise ValueError(f"{resume!r} is not a conversation's id of Codex's")
        out += ["resume", resume]
    return out + ["-"]


USAGE = ("input_tokens", "cached_input_tokens", "output_tokens", "reasoning_output_tokens")
LIMIT = re.compile(r"(?i)hit your usage limit")


def read_stream(text: str) -> dict:
    """What a `codex exec --json` stream says: the conversation's id, the
    last answer, the conversation's whole use as the last turn.completed
    says it, and whether it failed (and on the plan's limit)."""
    out = {"thread": None, "reply": "", "total": None, "completed": 0, "failed": False, "error": "", "limit": False, "commands": 0}
    for line in text.splitlines():
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            continue
        kind = event.get("type") if isinstance(event, dict) else None
        item = event.get("item") or {} if kind else {}
        if kind == "thread.started":
            out["thread"] = out["thread"] or event.get("thread_id")
        elif kind == "turn.started":
            out["failed"], out["error"] = False, ""
        elif kind == "turn.completed":
            out["completed"] += 1
            out["failed"], out["error"] = False, ""
            if isinstance(event.get("usage"), dict):
                out["total"] = {k: int(event["usage"].get(k) or 0) for k in USAGE}
        elif kind == "turn.failed":
            out["failed"], out["error"] = True, ((event.get("error") or {}).get("message") or "")
        elif kind == "item.completed" and item.get("type") == "agent_message":
            out["reply"] = item.get("text") or ""
        elif kind == "item.completed" and item.get("type") == "command_execution":
            out["commands"] += 1
    if not out["completed"] and not out["failed"]:
        out["failed"], out["error"] = True, "the stream ended with no turn completed"
    out["limit"] = out["failed"] and bool(LIMIT.search(out["error"]))
    return out


def used(total: dict | None, before: dict | None) -> dict:
    """A session's own use: the conversation's total less what it had
    used before this exec (a resumed conversation's total counts both)."""
    total, before = total or {}, before or {}
    return {k: max(int(total.get(k, 0)) - int(before.get(k, 0)), 0) for k in USAGE}


def rollout(ws, thread: str | None) -> Path | None:
    """The file Codex keeps of a conversation, in the workspace's home."""
    if not thread:
        return None
    found = sorted((ws.dir / ".codex" / "sessions").rglob(f"rollout-*{thread}.jsonl"))
    return found[-1] if found else None


def plan_reading(path: Path | None) -> dict | None:
    """The plan's standing as the last token_count in a conversation's file
    says it: each window's used percent and when it resets."""
    last = None
    for line in path.read_text(errors="replace").splitlines() if path else []:
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            continue
        payload = event.get("payload") or {} if isinstance(event, dict) else {}
        limits = payload.get("rate_limits") if payload.get("type") == "token_count" else None
        if isinstance(limits, dict) and limits.get("limit_id", "codex") in ("codex", None):
            last = limits
    if not last:
        return None
    # Each window by its length, not its place: a plan may have one.
    names = {300: "five_hours", 10080: "week"}
    reading = {}
    for w in (last.get("primary"), last.get("secondary")):
        if isinstance(w, dict) and w.get("used_percent") is not None and w.get("window_minutes") in names:
            reading[names[w["window_minutes"]]] = {"used_percent": w["used_percent"], "window_minutes": w["window_minutes"], "resets_at": w.get("resets_at")}
    return reading or None


def prices() -> dict[str, tuple[float, ...]]:
    """CODEX_PRICES: MODEL=IN/OUT/W5M/W1H/READ, dollars a million tokens."""
    out = {}
    for field in re.split(r"[,\s]+", os.environ.get("CODEX_PRICES", "").strip()):
        model, _, values = field.partition("=")
        parts = values.split("/")
        if model and len(parts) == 5:
            try:
                out[model] = tuple(float(p) for p in parts)
            except ValueError:
                continue
    return out


def dollars(model: str, use: dict) -> float | None:
    """What a session's use costs at the price given for its model, or
    None where none is given. Cached input at the cache-read price, as the
    meter records the second provider's use (no cache write). The output
    holds the reasoning: the pilot's real stream (Codex 0.177.4, 2026-12-15;
    testdata/codex-pilot-usage.jsonl) says last_usage_includes_reasoning
    true, and its total is input and output, the reasoning among the output.
    (A recording against the stand-in, internal/harness/testdata, says false:
    the stand-in's, not the backend's.)"""
    price = prices().get(model)
    if price is None:
        return None
    cached = use.get("cached_input_tokens", 0)
    fresh = max(use.get("input_tokens", 0) - cached, 0)
    return round((fresh * price[0] + use.get("output_tokens", 0) * price[1] + cached * price[4]) / 1e6, 6)


def forget(ws) -> None:
    """Remove what Codex kept of the sessions so the next starts fresh; keep
    the home's configuration, sign-in and instructions."""
    home = ws.dir / ".codex"
    for item in home.iterdir() if home.is_dir() else []:
        if item.name in ("config.toml", "auth.json", "AGENTS.md"):
            continue
        shutil.rmtree(item) if item.is_dir() else item.unlink()


def memory_text(ws) -> str:
    """What an arm with no service holds: the oracle's AGENTS.md files."""
    parts = []
    for repo in ws.checkouts():
        path = ws.dir / repo / "AGENTS.md"
        if path.is_file():
            parts.append(f"## {repo}/AGENTS.md\n{path.read_text(errors='replace')}")
    return "\n".join(parts)


def show(event: dict, clip) -> str | None:
    """A line of a `codex exec --json` stream, or of a conversation's file,
    in readable form; None for one that is not Codex's."""
    kind = event.get("type")
    item = event.get("item") or {}
    if kind == "thread.started":
        return f"[conversation {event.get('thread_id')}]"
    if kind in ("item.completed",) and item.get("type") == "agent_message":
        return f"ASSISTANT: {clip(item.get('text') or '')}"
    if kind == "item.completed" and item.get("type") == "reasoning":
        return f"  (reasoning) {clip(item.get('text') or '', 300)}"
    if kind == "item.completed" and item.get("type") == "command_execution":
        return f"  TOOL shell: {clip(item.get('command'), 400)}\n  RESULT ({item.get('exit_code')}): {clip(item.get('aggregated_output') or '', 400)}"
    if kind == "item.completed" and item.get("type") == "file_change":
        return f"  EDIT: {clip(item.get('changes'), 400)}"
    if kind == "item.completed":
        return f"  ({item.get('type')}) {clip(item, 300)}"
    if kind == "turn.completed":
        return f"[turn done: {event.get('usage')}]"
    if kind in ("turn.failed", "error"):
        return f"[{kind}: {clip(event.get('message') or (event.get('error') or {}).get('message') or '')}]"
    if kind == "response_item":
        p = event.get("payload") or {}
        if p.get("type") == "message":
            text = " ".join(c.get("text", "") for c in p.get("content") or [] if isinstance(c, dict))
            return f"{(p.get('role') or '?').upper()}: {clip(text)}"
        if p.get("type") in ("function_call", "custom_tool_call"):
            return f"  TOOL {p.get('name')}: {clip(p.get('arguments') or p.get('input'), 400)}"
        if p.get("type") in ("function_call_output", "custom_tool_call_output"):
            return f"  RESULT: {clip(p.get('output'), 400)}"
        return None
    if kind in ("session_meta", "turn_context", "event_msg", "turn.started"):
        return None
    return None
