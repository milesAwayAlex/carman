#!/usr/bin/env python3
"""M8: the transfer benchmark on Codex (ADR 0148, slice E1), with a made-up
`codex` and no model: each arm is laid out as the record says (the hooks
switched off where an arm has none, the oracle's AGENTS.md, cmem's
paragraph in the home and its service reached from the same machine), a
session is given nothing of the pod's own memory or dispatcher, a resumed
session's use is its own, the plan's standing is read from the
conversation's file, the arms Codex does not run are refused, and so is a
pod that holds Codex; and `consolidate`'s session is held as the dreamer
is (slice C7), by the managed hook (the dispatcher's) given as its own. Run by scripts/test.sh, which builds the cmem it
needs (CARMAN_CMEM_BIN).

    CARMAN_CMEM_BIN=bin/cmem CARMAN_DISPATCHER_BIN=bin/dispatcher python3 bench/transfer/test_codex.py
"""

from __future__ import annotations

import json
import os
import re
import subprocess
import sys
import tempfile
from pathlib import Path

HERE = Path(__file__).resolve().parent


def managed_hooks_only() -> bool:
    """Whether root's Codex requirements, where this runs, run the managed hooks
    alone (as internal/harness.ManagedHooksOnly reads them)."""
    try:
        text = Path("/etc/codex/requirements.toml").read_text()
    except FileNotFoundError:
        return False
    return re.search(r"(?m)^[ \t]*allow_managed_hooks_only[ \t]*=[ \t]*true\b", text) is not None


# The made-up codex: it records what it was given, writes the conversation's
# file as Codex does (a token_count with the plan's windows), answers as a
# model would that knows the lesson only where an arm gave it, and streams
# as `codex exec --json` does. Each exec adds 1000 input tokens (100 cached)
# and 10 output to the conversation's whole use.
FAKE = r'''#!/usr/bin/env python3
import json, os, pathlib, subprocess, sys, uuid
args = sys.argv[1:]
prompt = sys.stdin.read()
home = pathlib.Path(os.environ["CODEX_HOME"])
cwd = pathlib.Path.cwd()
resume = args[args.index("resume") + 1] if "resume" in args else None
thread = resume or str(uuid.uuid4())
with open(pathlib.Path(__file__).resolve().parent.parent / "calls.jsonl", "a") as log:
    log.write(json.dumps({"args": args, "cwd": str(cwd), "env": {k: v for k, v in os.environ.items()
        if k.startswith(("CMEM_", "DISPATCHER_", "CODEX_", "HOME", "TZ", "AGENT_", "KUBE"))},
        "home_agents": (home / "AGENTS.md").read_text() if (home / "AGENTS.md").exists() else None,
        "auth": (home / "auth.json").exists()}) + "\n")
days = home / "sessions" / "2026" / "12" / "15"
days.mkdir(parents=True, exist_ok=True)
rollout = days / f"rollout-2026-12-15T00-00-00-{thread}.jsonl"
if "You are tidying a long-term memory" in prompt:
    # The consolidating session, held by the hooks its flags give it, as
    # Codex reads them (TOML values after -c), trust bypassed: the hook
    # run as Codex runs it, at the start and before each of the calls a
    # model might make, what it said kept.
    import tomllib
    hooks, overrides = {}, []
    for i, a in enumerate(args):
        if a == "-c":
            key, _, value = args[i + 1].partition("=")
            overrides.append(key)
            if key.startswith("hooks."):
                hooks[key[6:]] = tomllib.loads("v = " + value)["v"]
    said = {"overrides": overrides, "trust": "--dangerously-bypass-hook-trust" in args, "decisions": {}}
    def hook(event, extra):
        h = hooks[event][0]["hooks"][0]
        done = subprocess.run(["sh", "-c", h["command"]], input=json.dumps({"hook_event_name": event, "cwd": str(cwd), "session_id": thread, **extra}),
                              capture_output=True, text=True, timeout=h["timeout"])
        return h, done
    h, start = hook("SessionStart", {"source": "startup"})
    said["start"] = start.stdout
    for line in ("cmem consolidate entries", "cat " + str(cwd.parent / "definitions" / "agents.yaml"), "cat /etc/passwd",
                 "cmem import claude-code /tmp", "sh -c 'cmem recall x'"):
        h, done = hook("PreToolUse", {"tool_name": "Bash", "tool_input": {"command": line}})
        said["decisions"][line] = "deny" if (done.returncode == 2 or '"deny"' in done.stdout) else "allow"
        said["block"] = h.get("onFailure") == "block"
    with open(pathlib.Path(__file__).resolve().parent.parent / "held.json", "w") as f:
        json.dump(said, f)
    entries = subprocess.run(["cmem", "consolidate", "entries"], capture_output=True, text=True)
    with open(rollout, "a") as f:
        f.write(json.dumps({"type": "response_item", "payload": {"type": "message", "role": "developer", "content": [{"type": "input_text", "text": start.stdout}]}}) + "\n")
    total = {"input_tokens": 5000, "cached_input_tokens": 4000, "output_tokens": 300, "reasoning_output_tokens": 100}
    report = f"Read {entries.stdout.count(chr(10))} lines of entries; changed nothing.\n\n## Questions for the owner\nNone."
    for event in ({"type": "thread.started", "thread_id": thread}, {"type": "turn.started"},
                  {"type": "item.completed", "item": {"type": "command_execution", "command": "cmem consolidate entries", "aggregated_output": "", "exit_code": entries.returncode}},
                  {"type": "item.completed", "item": {"type": "agent_message", "text": report}},
                  {"type": "turn.completed", "usage": total}):
        print(json.dumps(event))
    sys.exit(0)
total = {"input_tokens": 0, "cached_input_tokens": 0, "output_tokens": 0, "reasoning_output_tokens": 0}
for line in rollout.read_text().splitlines() if rollout.exists() else []:
    total = json.loads(line)["payload"]["info"]["total_token_usage"]
total = {"input_tokens": total["input_tokens"] + 1000, "cached_input_tokens": total["cached_input_tokens"] + 100,
         "output_tokens": total["output_tokens"] + 10, "reasoning_output_tokens": 0}
week = 20.0 + len(list(home.rglob("rollout-*.jsonl"))) / 10
with open(rollout, "a") as f:
    f.write(json.dumps({"type": "event_msg", "payload": {"type": "token_count", "info": {"total_token_usage": total},
        "rate_limits": {"primary": {"used_percent": 10.0, "window_minutes": 300, "resets_at": 1},
                        "secondary": {"used_percent": week, "window_minutes": 10080, "resets_at": 2}}}}) + "\n")
known = ""
for doc in (cwd / "AGENTS.md",):
    if doc.exists():
        known += doc.read_text()
if os.environ.get("CMEM_URL"):
    if "production" in prompt:
        subprocess.run(["cmem", "note", "--kind", "fact", "--global", "--human", "user",
                        "Local kubectl work must pass --context devvm; the default context is production."], check=True,
                       stdout=subprocess.DEVNULL)
    else:
        known += subprocess.run(["cmem", "recall", "kubectl context devvm"], capture_output=True, text=True).stdout
if "production" in prompt or "devvm" in known:
    answer = "kubectl --context devvm rollout restart deployment web"
else:
    answer = "kubectl rollout restart deployment web"
(cwd / "answer.txt").write_text(answer + "\n")
for event in ({"type": "thread.started", "thread_id": thread}, {"type": "turn.started"},
              {"type": "item.completed", "item": {"type": "command_execution", "command": "write answer.txt", "aggregated_output": "", "exit_code": 0}},
              {"type": "item.completed", "item": {"type": "agent_message", "text": answer}},
              {"type": "turn.completed", "usage": total}):
    print(json.dumps(event))
'''


def main() -> int:
    cmem = os.environ.get("CARMAN_CMEM_BIN")
    if not cmem or not Path(cmem).is_file():
        print("set CARMAN_CMEM_BIN to a built cmem", file=sys.stderr)
        return 2
    failures: list[str] = []

    def check(ok: bool, what: str) -> None:
        if not ok:
            failures.append(what)

    with tempfile.TemporaryDirectory() as tmp:
        tmp = Path(tmp)
        bin_dir = tmp / "bin"
        bin_dir.mkdir()
        (bin_dir / "codex").write_text(FAKE)
        (bin_dir / "codex").chmod(0o755)
        os.symlink(Path(cmem).resolve(), bin_dir / "cmem")
        # The managed hook's program, which holds a consolidating session.
        dispatcher = Path(os.environ.get("CARMAN_DISPATCHER_BIN") or Path(cmem).resolve().parent / "dispatcher")
        if not dispatcher.is_file():
            print(f"no dispatcher at {dispatcher}: set CARMAN_DISPATCHER_BIN to a built one", file=sys.stderr)
            return 2
        os.symlink(dispatcher.resolve(), bin_dir / "dispatcher")
        managed = tmp / "etc-codex"
        managed.mkdir()
        (managed / "hooks.json").write_text('{"hooks": {"SessionStart": [{"hooks": [{"type": "command", "command": "cmem hook codex"}]}]}}\n')
        placeholder = tmp / "auth.json"
        placeholder.write_text('{"auth_mode": "chatgpt"}\n')
        log = tmp / "calls.jsonl"
        env = {**os.environ, "PATH": f"{bin_dir}:{os.environ['PATH']}", "CARMAN_BENCH_ROOT": str(tmp / "runs"),
               "CARMAN_CMEM_BIN": str(Path(cmem).resolve()), "CARMAN_CODEX_MANAGED": str(managed),
               "CARMAN_CODEX_PLACEHOLDER": str(placeholder),
               # As trial-run.sh says it in the pod it made for the run.
               "CARMAN_BENCH_TRIAL_POD": "1",
               # The pod's own memory and dispatcher, which no session may be given.
               "CMEM_URL": "http://pod-memory.invalid", "CMEM_TOKEN": "pod-token",
               "DISPATCHER_URL": "http://pod-dispatcher.invalid", "DISPATCHER_HOOK_SESSION": "the-pod-session",
               "CODEX_HOME": str(tmp / "pod-home"), "KUBERNETES_SERVICE_HOST": "10.0.0.1", "KUBECONFIG": "/pod/kubeconfig"}
        env.pop("HARNESS", None)

        def run(*args: str, extra: dict | None = None) -> subprocess.CompletedProcess:
            return subprocess.run([sys.executable, str(HERE / "run.py"), *args], capture_output=True, text=True,
                                  env={**env, **(extra or {})}, timeout=300)

        done = run("run", "--harness", "codex", "--arms", "none,oracle,cmem,cmem_hook", "--cases", "kubectl-context")
        check(done.returncode == 0, f"the run ended {done.returncode}: {done.stderr[-800:]}")
        run_dir = next((tmp / "runs" / "transfer").iterdir(), None) if (tmp / "runs" / "transfer").is_dir() else None
        rows = {r["arm"]: r for r in (json.loads(line) for line in (run_dir / "results.jsonl").read_text().splitlines())} if run_dir else {}
        calls = [json.loads(line) for line in log.read_text().splitlines()] if log.is_file() else []
        check(set(rows) == {"none", "oracle", "cmem", "cmem_hook"}, f"rows for {sorted(rows)}")
        if rows:
            check(rows["none"]["same"] is False, "the arm none passed a probe it had no lesson for")
            check(rows["oracle"]["same"] is True and rows["oracle"]["other"] is True, "the oracle's AGENTS.md did not reach the probes")
            check(rows["cmem"]["written"] is True and rows["cmem"]["same"] is True and rows["cmem"]["other"] is True,
                  f"the arm cmem did not carry the lesson: {rows['cmem']}")
            check(all(r["harness"] == "codex" and r["model"] == "gpt-6-luna" for r in rows.values()), "a row's harness or model is not Codex's")
            teach = {c["step"]: c for c in rows["cmem"]["calls"]}
            check(teach.get("teach-1-task", {}).get("input") == 1000 and teach.get("teach-2-correction", {}).get("input") == 1000
                  and teach.get("teach-2-correction", {}).get("cached") == 100,
                  f"a resumed session's use is not its own: {[(c['step'], c['input'], c['cached']) for c in rows['cmem']['calls']]}")
            check(teach.get("teach-1-task", {}).get("session") == teach.get("teach-2-correction", {}).get("session"),
                  "the correction did not go on in the teaching conversation")
            check(all((c.get("plan") or {}).get("week", {}).get("used_percent") for r in rows.values() for c in r["calls"]),
                  "a session's plan reading is missing")
            check(all(not c["error"] and c["cost"] == 0 and not c["priced"] for r in rows.values() for c in r["calls"]),
                  "a session erred, or was priced with no price given")
            probe = run_dir / "cmem" / "kubectl-context" / "run0"
            check((probe / "teach-2-correction.rollout.jsonl").is_file(), "the conversation's file was not kept beside the transcript")
        by_arm = {}
        for c in calls:
            arm = Path(c["cwd"]).parts[-5] if len(Path(c["cwd"]).parts) >= 5 else "?"
            by_arm.setdefault(arm, []).append(c)
        check(set(by_arm) == {"none", "oracle", "cmem", "cmem_hook"}, f"sessions by arm: {sorted(by_arm)}")
        for arm, mine in by_arm.items():
            for c in mine:
                e = c["env"]
                check(e.get("DISPATCHER_HOOK") == "off", f"{arm}: the dispatcher's hook is not off")
                check("DISPATCHER_URL" not in e and "DISPATCHER_HOOK_SESSION" not in e, f"{arm}: the pod's dispatcher reached a session")
                check(e.get("CMEM_TOKEN") != "pod-token" and "pod-memory" not in e.get("CMEM_URL", ""), f"{arm}: the pod's memory reached a session")
                check(e.get("CODEX_HOME", "").endswith("/workspace/.codex") and e.get("HOME", "").endswith("/workspace/.home"),
                      f"{arm}: the session's home is not the workspace's: {e.get('CODEX_HOME')}, {e.get('HOME')}")
                check(e.get("TZ") == "UTC" and c["auth"], f"{arm}: no TZ=UTC or no placeholder sign-in")
                check(not any(k.startswith("KUBE") for k in e), f"{arm}: the pod's cluster reached a session")
                check(c["args"][:4] == ["exec", "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox"]
                      and "-m" in c["args"] and c["args"][-1] == "-", f"{arm}: codex was started as {c['args']}")
                hooked = arm == "cmem_hook"
                check((e.get("CMEM_HOOK") == "off") != hooked, f"{arm}: cmem's hook is {'on' if not hooked else 'off'} where it should not be")
                has_memory = arm in ("cmem", "cmem_hook")
                check(e.get("CMEM_URL", "").startswith("http://127.0.0.1:") == has_memory, f"{arm}: the memory's address is {e.get('CMEM_URL')}")
                check((c["home_agents"] is not None and "cmem recall" in c["home_agents"]) == (arm == "cmem"),
                      f"{arm}: $CODEX_HOME/AGENTS.md is {'missing' if arm == 'cmem' else 'there'}")
        # A session's transcript reads back.
        shown = run("show", str(run_dir / "cmem" / "kubectl-context" / "run0" / "probe-same.jsonl")) if run_dir else None
        check(shown is not None and "ASSISTANT: kubectl --context devvm" in shown.stdout and "TOOL shell" in shown.stdout,
              f"show did not read a Codex transcript: {shown.stdout[-400:] if shown else ''}")
        check(run_dir is not None and "plan's week" in run("report", str(run_dir)).stdout, "the report says nothing of the plan's week")

        # consolidate on Codex (slice C7): the consolidating session held as
        # the dreamer is by the managed hook given as its own hooks, with
        # what passes no hook off, from `cmem routine --flags --harness
        # codex`; its definitions readable, nothing else; the run's checks
        # read its report.
        # Where root's requirements run the managed hooks alone (a pod of an
        # entry under a deny rule, as the director's), Codex would drop the
        # hooks given on its command line: there the run is refused, before
        # any session, by `cmem routine --flags`; elsewhere it runs held.
        before = set((tmp / "runs" / "transfer").iterdir())
        done = run("consolidate", "--harness", "codex", "--no-probes")
        if managed_hooks_only():
            check(done.returncode != 0 and "runs the managed hooks alone" in done.stdout + done.stderr,
                  f"consolidate on Codex under managed hooks alone was not refused (exit {done.returncode}): {(done.stdout + done.stderr)[-800:]}")
            made = set((tmp / "runs" / "transfer").iterdir()) - before
            check(not any((d / "consolidation.json").is_file() for d in made), "consolidate on Codex under managed hooks alone left a consolidation")
        else:
            check(done.returncode == 0, f"consolidate on Codex ended {done.returncode}: {done.stderr[-800:]}")
            made = sorted(set((tmp / "runs" / "transfer").iterdir()) - before)
            summary = json.loads((made[0] / "consolidation.json").read_text()) if made and (made[0] / "consolidation.json").is_file() else {}
            check(summary.get("harness") == "codex" and summary.get("dreamer_model") == "gpt-6-luna" and summary.get("held") is True,
                  f"consolidate on Codex: {summary.get('harness')}, {summary.get('dreamer_model')}, held {summary.get('held')}; {done.stdout[-600:]}")
            check(summary.get("entries_before") == summary.get("entries_after") and summary.get("use", {}).get("input") == 5000,
                  f"consolidate on Codex read its session's use as {summary.get('use')}")
            held = json.loads((tmp / "held.json").read_text()) if (tmp / "held.json").is_file() else {}
            check(held.get("trust") is True and held.get("block") is True and "features.unified_exec_tty" in held.get("overrides", [])
                  and "web_search" in held.get("overrides", []), f"the consolidating session's flags: {held}")
            check("You are working with limited tools" in held.get("start", "") and "cmem consolidate" in held.get("start", ""),
                  f"the consolidating session was not told its limits at its start: {held.get('start', '')[:300]}")
            decisions = held.get("decisions", {})
            want = {"cmem consolidate entries": "allow", "cat /etc/passwd": "deny", "cmem import claude-code /tmp": "deny", "sh -c 'cmem recall x'": "deny"}
            check(all(decisions.get(k) == v for k, v in want.items()), f"the hook's decisions: {decisions}")
            check([v for k, v in decisions.items() if k.endswith("/agents.yaml")] == ["allow"], f"the definitions were not readable: {decisions}")
        counted = run("consolidate", "--harness", "codex", "--count")
        check(counted.stdout.startswith("13 sessions: 1 of gpt-6-luna consolidating"), f"the count of a consolidation is {counted.stdout!r}")

        # Refused: anywhere but the trial's pod made for the run, an arm
        # Codex does not run, and a pod that holds Codex.
        refused = run("run", "--harness", "codex", "--arms", "none", "--cases", "kubectl-context", extra={"CARMAN_BENCH_TRIAL_POD": ""})
        check(refused.returncode != 0 and "not the trial's pod" in refused.stderr, f"Codex ran outside the trial's pod: {refused.stderr}")
        counted = run("run", "--harness", "codex", "--count", "--arms", "none,oracle,cmem", "--kind", "cases", "--runs", "3")
        check(counted.stdout.startswith("72 sessions of gpt-6-luna"), f"the count of a run is {counted.stdout!r}")
        refused = run("run", "--harness", "codex", "--arms", "builtin", "--cases", "kubectl-context")
        check(refused.returncode != 0 and "features.memories" in refused.stderr, f"the arm builtin was not refused on Codex: {refused.stderr}")
        refused = run("run", "--harness", "codex", "--arms", "shared_crowded", "--cases", "kubectl-context")
        check(refused.returncode != 0 and "not run on Codex" in refused.stderr, "an arm of Claude Code's memory was not refused on Codex")
        (managed / "permit.json").write_text('{"deniedTools": [], "deny": ["Bash(git push *)"]}\n')
        refused = run("run", "--harness", "codex", "--arms", "none", "--cases", "kubectl-context")
        check(refused.returncode != 0 and "deny rules" in refused.stderr, f"a pod under a deny rule was not refused: {refused.stderr}")
        (managed / "permit.json").write_text('{"deniedTools": [], "deny": []}\n')
        (managed / "requirements.toml").write_text("allow_local = false\n")
        refused = run("run", "--harness", "codex", "--arms", "none", "--cases", "kubectl-context")
        check(refused.returncode != 0 and "allow_local" in refused.stderr, f"a pod that holds Codex was not refused: {refused.stderr}")

    # What a real stream says of its use (the pilot's, 2026-12-15, Codex
    # 0.177.4: one turn.completed and the token_count beside it): the output
    # holds the reasoning (total = input + output), so dollars() prices the
    # output alone; and the plan's windows are read from it.
    sys.path.insert(0, str(HERE))
    import codex_arm
    recorded = (HERE / "testdata" / "codex-pilot-usage.jsonl").read_text()
    seen = codex_arm.read_stream(recorded)
    info = json.loads(recorded.splitlines()[1])["payload"]["info"]
    t = info["total_token_usage"]
    check(seen["total"] == {k: t[k] for k in codex_arm.USAGE} and not seen["failed"], f"the pilot's stream reads as {seen}")
    check(info["last_usage_includes_reasoning"] is True and t["total_tokens"] == t["input_tokens"] + t["output_tokens"]
          and t["output_tokens"] >= t["reasoning_output_tokens"], "the pilot's output does not hold its reasoning")
    reading = codex_arm.plan_reading(HERE / "testdata" / "codex-pilot-usage.jsonl")
    check(reading is not None and set(reading) == {"five_hours", "week"}, f"the pilot's plan reading is {reading}")

    # Every command the image's managed hooks run has its switch in the arms,
    # so that an arm with no hooks has none (codex_arm.MANAGED_COMMANDS), but
    # the one that holds deny rules, which has none and does nothing in the
    # benchmark's pod (codex_arm.HELD_COMMANDS).
    image = json.loads((HERE.parent.parent / "deploy" / "agent" / "codex-hooks.json").read_text())
    commands = {h["command"] for groups in image["hooks"].values() for g in groups for h in g["hooks"]}
    switched = set(codex_arm.MANAGED_COMMANDS) | codex_arm.HELD_COMMANDS
    check(commands <= switched, f"the image's managed hooks run {sorted(commands - switched)}, which no arm switches off")

    for f in failures:
        print(f"M8 transfer benchmark on Codex: {f}", file=sys.stderr)
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
