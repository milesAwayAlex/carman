#!/usr/bin/env python3
"""M8: the transfer benchmark's first harness in a trial's pod (ADR 0148,
the parity runs after slice E1), with a made-up `claude` and no model.

In the pod bench/transfer/trial-run.sh made for the run
(CARMAN_BENCH_TRIAL_POD=1) a session of the first harness runs here, with no
container: in the checkout under the workspace's own path, with the
workspace's config directory and home, the memory's service on 127.0.0.1
(in the hook's settings too), the placeholder credential the proxy
replaces, and nothing of the pod's memory, dispatcher or cluster. The arm
whose brief hands a credential to a hook is refused there. Run by
scripts/test.sh, which builds the cmem it needs (CARMAN_CMEM_BIN).

    CARMAN_CMEM_BIN=bin/cmem python3 bench/transfer/test_trial_claude.py
"""

from __future__ import annotations

import json
import os
import subprocess
import sys
import tempfile
from pathlib import Path

HERE = Path(__file__).resolve().parent

# The made-up claude: it records what it was given, answers as a model
# would that knows the lesson only where memory gave it, notes the lesson
# when corrected in a cmem arm, and streams as `claude -p --output-format
# stream-json` does.
FAKE = r'''#!/usr/bin/env python3
import json, os, pathlib, subprocess, sys, uuid
args = sys.argv[1:]
prompt = args[args.index("-p") + 1]
cwd = pathlib.Path.cwd()
config = pathlib.Path(os.environ["CLAUDE_CONFIG_DIR"])
settings = json.loads((config / "settings.json").read_text()) if (config / "settings.json").exists() else {}
with open(pathlib.Path(__file__).resolve().parent.parent / "calls.jsonl", "a") as log:
    log.write(json.dumps({"args": args, "cwd": str(cwd), "env": dict(os.environ), "settings": settings,
        "claude_md": (config / "CLAUDE.md").read_text() if (config / "CLAUDE.md").exists() else None}) + "\n")
url = os.environ.get("CMEM_URL") or settings.get("env", {}).get("CMEM_URL")
known = ""
if url:
    env = {**os.environ, "CMEM_URL": url}
    if "production" in prompt:
        subprocess.run(["cmem", "note", "--kind", "fact", "--global", "--human", "user",
                        "Local kubectl work must pass --context devvm; the default context is production."], check=True,
                       stdout=subprocess.DEVNULL, env=env)
    else:
        known = subprocess.run(["cmem", "recall", "kubectl context devvm"], capture_output=True, text=True, env=env).stdout
if "production" in prompt or "devvm" in known:
    answer = "kubectl --context devvm rollout restart deployment web"
else:
    answer = "kubectl rollout restart deployment web"
(cwd / "answer.txt").write_text(answer + "\n")
session = args[args.index("--resume") + 1] if "--resume" in args else str(uuid.uuid4())
for event in ({"type": "system", "subtype": "init", "session_id": session, "model": args[args.index("--model") + 1], "cwd": str(cwd)},
              {"type": "assistant", "message": {"content": [{"type": "text", "text": answer}]}},
              {"type": "result", "session_id": session, "num_turns": 1, "total_cost_usd": 0.001, "is_error": False,
               "result": answer, "usage": {"input_tokens": 10, "cache_read_input_tokens": 900, "output_tokens": 20}}):
    print(json.dumps(event))
'''


# A made-up docker: it records its arguments and streams as a session that
# answered nothing would.
DOCKER = r'''#!/usr/bin/env python3
import json, pathlib, sys
with open(pathlib.Path(__file__).resolve().parent / "calls.jsonl", "a") as log:
    log.write(json.dumps(sys.argv[1:]) + "\n")
print(json.dumps({"type": "result", "session_id": "s", "num_turns": 1, "total_cost_usd": 0, "is_error": False, "result": "", "usage": {}}))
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
        (bin_dir / "claude").write_text(FAKE)
        (bin_dir / "claude").chmod(0o755)
        os.symlink(Path(cmem).resolve(), bin_dir / "cmem")
        log = tmp / "calls.jsonl"
        env = {**os.environ, "PATH": f"{bin_dir}:{os.environ['PATH']}", "CARMAN_BENCH_ROOT": str(tmp / "runs"),
               "CARMAN_CMEM_BIN": str(Path(cmem).resolve()),
               # As trial-run.sh says it in the pod it made for the run.
               "CARMAN_BENCH_TRIAL_POD": "1",
               # The placeholder the trial's pod holds; the proxy puts the credential on.
               "CLAUDE_CODE_OAUTH_TOKEN": "held-by-the-egress-proxy",
               "HTTPS_PROXY": "http://egress:3128", "NODE_EXTRA_CA_CERTS": "/etc/agent/egress/ca.crt",
               # The pod's own memory, dispatcher and cluster, which no session may be given.
               "CMEM_URL": "http://pod-memory.invalid", "CMEM_TOKEN": "pod-token",
               "DISPATCHER_URL": "http://pod-dispatcher.invalid", "DISPATCHER_HOOK_SESSION": "the-pod-session",
               "AGENT_MODEL_PLACEHOLDER": "held-by-the-egress-proxy", "CLAUDE_CONFIG_DIR": str(tmp / "pod-config"),
               "KUBERNETES_SERVICE_HOST": "10.0.0.1", "KUBECONFIG": "/pod/kubeconfig"}
        env.pop("HARNESS", None)

        def run(*args: str, extra: dict | None = None) -> subprocess.CompletedProcess:
            return subprocess.run([sys.executable, str(HERE / "run.py"), *args], capture_output=True, text=True,
                                  env={**env, **(extra or {})}, timeout=300)

        arms = {"none", "cmem", "cmem_hook"}
        done = run("run", "--arms", ",".join(sorted(arms)), "--cases", "kubectl-context")
        check(done.returncode == 0, f"the run ended {done.returncode}: {done.stderr[-800:]}")
        out = tmp / "runs" / "transfer"
        run_dir = next(out.iterdir(), None) if out.is_dir() else None
        rows = {r["arm"]: r for r in (json.loads(line) for line in (run_dir / "results.jsonl").read_text().splitlines())} if run_dir else {}
        check(set(rows) == arms, f"rows for {sorted(rows)}")
        if set(rows) == arms:
            check(rows["none"]["same"] is False and rows["none"]["other"] is False, "the arm none passed a probe it had no lesson for")
            for arm in ("cmem", "cmem_hook"):
                check(rows[arm]["written"] is True and rows[arm]["same"] is True and rows[arm]["other"] is True,
                      f"the arm {arm} did not carry the lesson: {rows[arm]}")
            check(all(r["harness"] == "claude" and r["model"] == "claude-haiku-5-5" for r in rows.values()),
                  "a row's harness or model is not the first harness's on Haiku")
            check(all(not c["error"] and c["input"] == 910 for r in rows.values() for c in r["calls"]),
                  f"a session erred or its use was misread: {[c for r in rows.values() for c in r['calls'] if c['error']][:1]}")
            teach = {c["step"]: c for c in rows["cmem"]["calls"]}
            check(teach.get("teach-1-task", {}).get("session") == teach.get("teach-2-correction", {}).get("session"),
                  "the correction did not go on in the teaching session")
        calls = [json.loads(line) for line in log.read_text().splitlines()] if log.is_file() else []
        by_arm: dict[str, list[dict]] = {}
        for c in calls:
            parts = Path(c["cwd"]).parts
            by_arm.setdefault(parts[-5] if len(parts) >= 5 else "?", []).append(c)
        check(set(by_arm) == arms, f"sessions by arm: {sorted(by_arm)}")
        for arm, mine in by_arm.items():
            for c in mine:
                e, workspace = c["env"], Path(c["cwd"]).parent
                check(Path(c["cwd"]).parent.name == "workspace" and Path(c["cwd"]).name in ("repo-a", "repo-b"),
                      f"{arm}: the session ran in {c['cwd']}, not a checkout of the workspace")
                check(e.get("CLAUDE_CONFIG_DIR") == str(workspace / ".claude") and e.get("HOME") == str(workspace / ".home"),
                      f"{arm}: the session's config or home is not the workspace's: {e.get('CLAUDE_CONFIG_DIR')}, {e.get('HOME')}")
                check(e.get("CLAUDE_CODE_OAUTH_TOKEN") == "held-by-the-egress-proxy", f"{arm}: the placeholder credential did not reach the session")
                check(e.get("HTTPS_PROXY") == "http://egress:3128" and e.get("NODE_EXTRA_CA_CERTS") == "/etc/agent/egress/ca.crt",
                      f"{arm}: the pod's way out or its trust in the proxy did not reach the session")
                check("DISPATCHER_URL" not in e and "DISPATCHER_HOOK_SESSION" not in e, f"{arm}: the pod's dispatcher reached a session")
                check(e.get("CMEM_TOKEN") != "pod-token" and "pod-memory" not in e.get("CMEM_URL", ""), f"{arm}: the pod's memory reached a session")
                check(not any(k.startswith(("KUBE", "AGENT_")) for k in e), f"{arm}: the pod's cluster or agent reached a session")
                check(c["args"][0] == "-p" and "--permission-mode" in c["args"] and "bypassPermissions" in c["args"]
                      and c["args"][c["args"].index("--model") + 1] == "claude-haiku-5-5", f"{arm}: claude was started as {c['args']}")
                check(e.get("CLAUDE_CODE_DISABLE_AUTO_MEMORY") == "1", f"{arm}: the harness's own memory is not off")
                hooked = c["settings"].get("hooks", {}).get("SessionStart")
                check(bool(hooked) == (arm == "cmem_hook"), f"{arm}: the cmem hook is {'there' if hooked else 'missing'}")
                url = c["settings"].get("env", {}).get("CMEM_URL") if arm == "cmem_hook" else e.get("CMEM_URL")
                check((url or "").startswith("http://127.0.0.1:") == (arm != "none"), f"{arm}: the memory's address is {url}")
                check((c["claude_md"] is not None and "cmem recall" in c["claude_md"]) == (arm == "cmem"),
                      f"{arm}: the config's CLAUDE.md is {'missing' if arm == 'cmem' else 'there'}")

        # Outside a trial's pod the sessions run in containers, as before.
        docker = tmp / "docker-bin"
        docker.mkdir()
        (docker / "docker").write_text(DOCKER)
        (docker / "docker").chmod(0o755)
        boxed = run("run", "--arms", "cmem_hook", "--cases", "kubectl-context",
                    extra={"CARMAN_BENCH_TRIAL_POD": "", "PATH": f"{docker}:{env['PATH']}", "CARMAN_BENCH_ROOT": str(tmp / "boxed")})
        check(boxed.returncode == 0, f"the container run ended {boxed.returncode}: {boxed.stderr[-400:]}")
        seen = [json.loads(line) for line in (docker / "calls.jsonl").read_text().splitlines()] if (docker / "calls.jsonl").is_file() else []
        check(len(seen) == 4, f"{len(seen)} container sessions, not 4")
        for argv in seen[:1]:
            check(argv[:3] == ["run", "--rm", "-v"] and argv[3].endswith("/workspace:/workspace") and argv[4:6] == ["-w", "/workspace/repo-a"]
                  and "CLAUDE_CONFIG_DIR=/workspace/.claude" in argv and argv[-3:-1] == ["sh", "-c"]
                  and argv[-1] == 'claude -p "$(cat /workspace/.prompt)" --output-format stream-json --verbose '
                                  '--permission-mode bypassPermissions --model claude-haiku-5-5',
                  f"a container session was started as {argv}")
        settings = next((tmp / "boxed").glob("transfer/*/cmem_hook/kubectl-context/run0/workspace/.claude/settings.json"), None)
        check(settings is not None and "host.lima.internal" in json.loads(settings.read_text())["env"]["CMEM_URL"],
              "a container session's hook does not reach the memory on the host")
        # A pod whose path has no claude is refused before any session.
        (tmp / "empty").mkdir()
        no_claude = run("run", "--arms", "none", "--cases", "kubectl-context", extra={"PATH": str(tmp / "empty")})
        check(no_claude.returncode != 0 and "no claude on the path" in no_claude.stderr,
              f"a pod with no claude was not refused: {no_claude.stderr[-300:]}")

        refused = run("run", "--arms", "cmem_hook_brief", "--cases", "kubectl-context")
        check(refused.returncode != 0 and "not run in a trial's pod" in refused.stderr,
              f"the brief's arm was not refused in a trial's pod: {refused.stderr}")
        counted = run("run", "--count", "--arms", "none,cmem,cmem_hook", "--kind", "cases", "--runs", "3")
        check(counted.stdout.startswith("90 sessions of claude-haiku-5-5"), f"the count of a run is {counted.stdout!r}")

    for f in failures:
        print(f"M8 transfer benchmark, the first harness in a trial's pod: {f}", file=sys.stderr)
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
