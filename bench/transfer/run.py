#!/usr/bin/env python3
"""A small benchmark of whether a lesson learned in one session is used in another.

    run.py run  [--harness claude|codex] [--arms a,b] [--cases x,y] [--model M] [--runs N]
    run.py consolidate [--harness claude|codex] [--model M] [--dreamer-model M] [--no-probes]
    run.py show TRANSCRIPT.jsonl        print a transcript in readable form
    run.py report RUN_DIR               print the table for a finished run

Each case (cases.json) is a lesson that cannot be known without memory. An arm
is a way of giving Claude Code a memory. For each arm and case:

  teach        a session in repository A does a small task and is corrected
  probe same   a fresh session in repository A meets the same trap
  probe other  a fresh session in repository B meets it

A regular expression grades the file the agent writes. Two things are
recorded: whether the lesson was written to memory after the teach session,
and whether each probe passed. Every call's full transcript is kept.

`consolidate` is a separate test (mess.json): it fills a cmem library with the
kind of mess working agents leave, runs the consolidation routine on it
(routines/consolidate.md), checks the result, probes the raw and the
consolidated library with the same tasks, and finally reverts the run.
The consolidating session is held as the dreamer is, on either harness
(`cmem routine --flags`; on Codex, the managed hook given as its own hooks:
ADR 0148, slice C7); a probe is a session of the arm cmem_hook on the same
harness.

Sessions run in containers, one case at a time unless --jobs says otherwise,
and call a model on the owner's subscription; use scripts/bench-transfer.sh, which supplies the token.
In an agent's pod of a trial made for the run (CARMAN_BENCH_TRIAL_POD=1,
bench/transfer/trial-run.sh) a session of the first harness runs here
instead, with no container, as a Codex session does: its checkouts and
config directory under the workspace's own path, the memory's service on
127.0.0.1, and the trial's proxy putting the credential on.

With --harness codex (ADR 0148, slice E1) each session is a `codex exec` turn
run here, with no container: the arms keep their names and are configured
through Codex's own files (codex_arm.py). That is done in an agent's pod of
a trial, whose proxy reaches the plan's backend through the installation's
meter for trials; scripts/bench-transfer.sh puts it there.
"""

from __future__ import annotations

import argparse
import json
import os
import re
import shlex
import shutil
import signal
import subprocess
import sys
import time
from concurrent.futures import ThreadPoolExecutor, as_completed
from pathlib import Path

import cmem_arm
import codex_arm

HERE = Path(__file__).resolve().parent
# Runs and transcripts go under CARMAN_BENCH_ROOT, which has to be a directory
# the container runtime can mount from. scripts/bench-transfer.sh reads it from
# .local/bench.env.
ROOT = Path(os.environ.get("CARMAN_BENCH_ROOT") or Path.home() / "carman-bench") / "transfer"
IMAGE = os.environ.get("CARMAN_BENCH_IMAGE", "carman-clbench-cmem:2.1.311")
TOKEN = "CLAUDE_CODE_OAUTH_TOKEN"

# name -> (teaches, description). What each arm sets up is in prepare().
ARMS = {
    "none": (False, "no memory at all: the floor"),
    "oracle": (False, "built-in memory with the lesson already written: the ceiling"),
    "builtin": (True, "Claude Code's built-in memory, one directory per repository"),
    "builtin_shared": (True, "built-in memory in one directory shared by every repository"),
    "shared_crowded": (True, "the shared directory, already holding a few dozen unrelated lessons"),
    "cmem": (True, "the carman memory, used by hand through the cmem command"),
    "cmem_hook": (True, "the carman memory with the Claude Code hook as installed: index, flashback, notes say who they are for"),
    "cmem_crowded": (True, "cmem by hand, with unrelated lessons added after the lesson is taught"),
    "cmem_hook_crowded": (True, "cmem with the hook, with unrelated lessons added after the lesson is taught"),
    "cmem_hook_wide": (True, "the same, with the index split over five hooks so that it holds every lesson"),
    "cmem_hook_brief": (True, "the same as cmem_hook_crowded, plus a small model that reads what the index left out"),
    "cmem_hook_unscoped": (True, "cmem with the hook as it was before notes had to say who they are for: every note global"),
}
SHARED = ("builtin_shared", "shared_crowded")
CMEM = ("cmem", "cmem_hook", "cmem_crowded", "cmem_hook_crowded", "cmem_hook_wide", "cmem_hook_brief", "cmem_hook_unscoped")
HOOKED = ("cmem_hook", "cmem_hook_crowded", "cmem_hook_wide", "cmem_hook_brief", "cmem_hook_unscoped")

# The directories a case's sessions run in, and the repository each is a
# checkout of. repo-a and checkout-2 are two checkouts of one repository under
# different directory names, as a laptop and a worker would have; repo-b is
# another repository. Each has the git file that names its origin, which is
# all cmem reads to tell repositories apart.
CHECKOUTS = {"repo-a": "acme/alpha", "checkout-2": "acme/alpha", "repo-b": "acme/beta"}
PROBES = {"same": "repo-a", "clone": "checkout-2", "other": "repo-b"}
CMEM_CROWDED = ("cmem_crowded", "cmem_hook_crowded", "cmem_hook_wide", "cmem_hook_brief")

# How many unrelated lessons a crowded arm's memory holds; set by --crowd. Up
# to 22 they come from the retrieval set, beyond that from crowd.json. Past
# about 200 neither memory's index holds them all: Claude Code loads the first
# 200 lines of its index, and cmem's index is cut at 24,000 characters.
CROWD_SIZE = 22

# Which probes follow the teach session; set by --probes.
PROBE_ORDER = ("same", "other")


def crowd() -> list[tuple[str, str]]:
    """Unrelated lessons to fill a memory with: the retrieval set's entries,
    minus the ones the cases themselves teach, then crowd.json's."""
    taught = {"kubectl-context", "topology-spread", "pnpm"}
    entries = json.loads((HERE.parent / "retrieval" / "set.json").read_text())["entries"]
    items = [(e["key"], e["text"]) for e in entries if e["key"] not in taught]
    for index, (_, text) in enumerate(json.loads((HERE / "crowd.json").read_text())):
        words = [w for w in re.findall(r"[a-z0-9]+", text.lower()) if len(w) > 2][:4]
        items.append((f"{'-'.join(words)}-{index}", text))
    return items[:CROWD_SIZE]


def write_memories(memory: Path, items: list[tuple[str, str]]) -> None:
    """Add memories in Claude Code's own format: an index line and a file each."""
    memory.mkdir(parents=True, exist_ok=True)
    with open(memory / "MEMORY.md", "a") as index:
        for key, text in items:
            index.write(f"- [{key.replace('-', ' ')}]({key}.md) — {text.split(';')[0].split('.')[0]}\n")
            (memory / f"{key}.md").write_text(
                f"---\nname: {key}\ndescription: {text.split('.')[0]}\nmetadata:\n  type: feedback\n---\n\n{text}\n"
            )


def slug(path: str) -> str:
    """The name Claude Code gives a project directory under projects/."""
    return re.sub(r"[^A-Za-z0-9]", "-", path)


class Workspace:
    """One arm and case: two repositories and a Claude Code config directory
    (or, with the harness codex, a Codex home)."""

    def __init__(self, arm: str, case: dict, out: Path, model: str, lessons: list[tuple[str, str]],
                 harness: str = "claude", effort: str = ""):
        self.arm, self.case, self.out, self.model, self.lessons = arm, case, out, model, lessons
        self.harness, self.effort = harness, effort
        self.dir = out / "workspace"
        # On the first harness: a session here (the trial's pod made for
        # the run) or in a container, which sees the workspace at /workspace.
        self.here = harness == "claude" and os.environ.get(codex_arm.TRIAL_POD) == "1"
        # The harness keys its project directories by the real path of the
        # checkout it runs in. A Codex session always runs here.
        local = self.here or harness == "codex"
        self.root = str(self.dir.resolve()) if local else "/workspace"
        self.host = "127.0.0.1" if local else cmem_arm.CONTAINER_HOST
        self.env: dict[str, str] = {}
        self.calls: list[dict] = []
        # A Codex conversation's whole use as its last exec said it, by its
        # id: a resumed exec's own use is its total less this.
        self.totals: dict[str, dict] = {}
        self.service: cmem_arm.Service | None = None
        # What the harness may do: everything, unless a caller sets the
        # flags a restricted routine gets (`cmem routine --flags`).
        self.permissions = "--permission-mode bypassPermissions"
        # On Codex, the flags that hold a session as the dreamer is, where
        # a caller sets them (`cmem routine --flags --harness codex`).
        self.codex_flags: list[str] = []
        for repo, origin in CHECKOUTS.items():
            (self.dir / repo / ".git").mkdir(parents=True)
            (self.dir / repo / ".git" / "HEAD").write_text("ref: refs/heads/main\n")
            (self.dir / repo / ".git" / "config").write_text(
                f'[core]\n\trepositoryformatversion = 0\n[remote "origin"]\n\turl = git@git.example.com:{origin}.git\n')
            for name, text in case.get("files", {}).items():
                (self.dir / repo / name).write_text(text)
        (self.dir / ".claude").mkdir()
        self.prepare()

    def checkouts(self) -> list[str]:
        return list(CHECKOUTS)

    def memory_dirs(self) -> list[Path]:
        if self.arm in CMEM or self.harness == "codex":
            return []
        if self.arm in SHARED:
            return [self.dir / ".claude" / "shared-memory"]
        return [self.dir / ".claude" / "projects" / slug(f"{self.root}/{r}") / "memory" for r in CHECKOUTS]

    def prepare(self) -> None:
        if self.harness == "codex":
            service_env = {}
            if self.arm in CMEM:
                self.service = cmem_arm.Service(self.out / "library")
                # The sessions run beside the service, not in a container.
                service_env = self.service.env(host="127.0.0.1")
            codex_arm.prepare(self, cmem_arm.INSTRUCTION, service_env)
            return
        settings: dict = {}
        if self.arm == "none":
            self.env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] = "1"
        if self.arm in SHARED:
            settings["autoMemoryDirectory"] = f"{self.root}/.claude/shared-memory"
        if self.arm == "oracle" and "lesson" in self.case:
            for memory in self.memory_dirs():
                write_memories(memory, [("lesson", self.case["lesson"])])
        if self.arm == "shared_crowded":
            items = crowd()
            if self.case.get("kind") == "neutral":
                # A neutral task is tried against a memory that also holds the
                # lessons the cases teach, so a near miss can be misapplied.
                items += self.lessons
            write_memories(self.memory_dirs()[0], items)
        if self.arm in CMEM:
            self.service = cmem_arm.Service(self.out / "library")
            self.env.update(self.service.env(host=self.host))
            if self.arm in HOOKED:
                settings.update(cmem_arm.hook_settings(
                    self.service, brief=self.arm == "cmem_hook_brief", parts=5 if self.arm == "cmem_hook_wide" else 1,
                    host=self.host))
                if self.arm == "cmem_hook_brief":
                    (self.dir / ".claude" / "brief.sh").write_text(cmem_arm.BRIEF_SCRIPT)
                if self.arm == "cmem_hook_unscoped":
                    settings["env"].pop("CMEM_NOTE_SCOPE", None)
                    self.env.pop("CMEM_NOTE_SCOPE", None)
            else:
                (self.dir / ".claude" / "CLAUDE.md").write_text(cmem_arm.INSTRUCTION)
        if settings:
            (self.dir / ".claude" / "settings.json").write_text(json.dumps(settings, indent=2) + "\n")

    def close(self) -> None:
        if self.service:
            self.service.stop()

    def memory_text(self) -> str:
        if self.service:
            return self.service.text()
        if self.harness == "codex":
            return codex_arm.memory_text(self)
        parts = []
        for memory in self.memory_dirs():
            for path in sorted(memory.rglob("*.md")) if memory.is_dir() else []:
                parts.append(f"## {path.relative_to(self.dir / '.claude')}\n{path.read_text(errors='replace')}")
        return "\n".join(parts)

    def forget_sessions(self) -> None:
        """Remove transcripts so the next session starts fresh; keep memory."""
        if self.harness == "codex":
            codex_arm.forget(self)
            return
        projects = self.dir / ".claude" / "projects"
        for project in projects.iterdir() if projects.is_dir() else []:
            for item in project.iterdir():
                if item.name != "memory":
                    shutil.rmtree(item) if item.is_dir() else item.unlink()

    def session(self, step: str, repo: str, prompt: str, resume: str | None = None) -> dict:
        """One session of the harness the run is on."""
        if self.harness == "codex":
            return self.codex(step, repo, prompt, resume)
        return self.claude(step, repo, prompt, resume)

    def codex(self, step: str, repo: str, prompt: str, resume: str | None = None) -> dict:
        """A `codex exec` turn in the checkout, here (codex_arm.py)."""
        started = time.time()
        stdout, stderr, code = here(codex_arm.args(self.model, self.effort, resume, self.codex_flags), self.dir / repo,
                                    codex_arm.environment(dict(os.environ), self), prompt)
        (self.out / f"{step}.jsonl").write_text(stdout)
        seen = codex_arm.read_stream(stdout)
        thread = seen["thread"] or resume
        # What the conversation had used before, by the id it was resumed by.
        use = codex_arm.used(seen["total"], self.totals.get(resume) if resume else None)
        for key in {thread, resume} - {None}:
            if seen["total"]:
                self.totals[key] = seen["total"]
        kept = codex_arm.rollout(self, thread)
        if kept:
            shutil.copy(kept, self.out / f"{step}.rollout.jsonl")
        price = codex_arm.dollars(self.model, use)
        call = {
            "step": step, "session": thread, "exit": code, "at": round(started, 1), "seconds": round(time.time() - started, 1),
            "error": seen["failed"] or code != 0, "limit": seen["limit"], "turns": seen["completed"],
            "commands": seen["commands"], "cost": price or 0, "priced": price is not None,
            "input": use["input_tokens"], "cached": use["cached_input_tokens"], "output": use["output_tokens"],
            "reasoning": use["reasoning_output_tokens"], "plan": codex_arm.plan_reading(kept),
            # A session that said no use (cut short, timed out) spent some.
            "use_unknown": seen["total"] is None,
            "reply": seen["reply"][:400],
        }
        if call["error"]:
            call["stderr"] = (seen["error"] or stderr)[-400:]
        self.calls.append(call)
        return call

    def claude(self, step: str, repo: str, prompt: str, resume: str | None = None) -> dict:
        flags = f"--output-format stream-json --verbose {self.permissions} --model {self.model}"
        if resume:
            flags += f" --resume {resume}"
        env = {"CLAUDE_CONFIG_DIR": f"{self.root}/.claude", "IS_SANDBOX": "1", "DISABLE_AUTOUPDATER": "1",
               "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1", **self.env}
        started = time.time()
        if self.here:
            # As a Codex session is given it (codex_arm.environment): the
            # pod's way out and its trust in the proxy, a home of the
            # workspace's own, and the placeholder credential the proxy
            # replaces; nothing of the pod's memory, dispatcher or cluster.
            (self.dir / ".home").mkdir(exist_ok=True)
            base = {k: v for k, v in os.environ.items() if k in codex_arm.KEPT or k.startswith("LC_")}
            base.update({TOKEN: os.environ[TOKEN], "HOME": str(self.dir / ".home"), **env})
            stdout, stderr, code = here(["claude", "-p", prompt, *shlex.split(flags)], self.dir / repo, base)
        else:
            (self.dir / ".prompt").write_text(prompt)
            cmd = ["docker", "run", "--rm", "-v", f"{self.dir}:/workspace", "-w", f"/workspace/{repo}", "-e", TOKEN]
            child_env = None
            if self.arm == "cmem_hook_brief":
                # The brief starts a model session of its own from inside a hook.
                # In case the harness does not hand its credential down to hooks,
                # the same token is also passed under a second name. By name only,
                # as above: the value is never on a command line or on disk.
                cmd += ["-e", "CARMAN_BRIEF_TOKEN"]
                child_env = {**os.environ, "CARMAN_BRIEF_TOKEN": os.environ[TOKEN]}
            for key, value in env.items():
                cmd += ["-e", f"{key}={value}"]
            cmd += [IMAGE, "sh", "-c", f'claude -p "$(cat /workspace/.prompt)" {flags}']
            done = subprocess.run(cmd, capture_output=True, text=True, timeout=600, env=child_env)
            stdout, stderr, code = done.stdout, done.stderr, done.returncode
        transcript = self.out / f"{step}.jsonl"
        transcript.write_text(stdout)
        result, session = {}, None
        for line in stdout.splitlines():
            try:
                event = json.loads(line)
            except json.JSONDecodeError:
                continue
            session = session or event.get("session_id")
            if event.get("type") == "result":
                result = event
        usage = result.get("usage") or {}
        call = {
            "step": step, "session": session, "exit": code, "seconds": round(time.time() - started, 1),
            "error": bool(result.get("is_error")) or code != 0 or not result,
            "turns": result.get("num_turns"), "cost": result.get("total_cost_usd") or 0,
            "input": sum(usage.get(k, 0) or 0 for k in ("input_tokens", "cache_read_input_tokens", "cache_creation_input_tokens")),
            "output": usage.get("output_tokens", 0) or 0,
            "reply": (result.get("result") or "")[:400],
        }
        if call["error"]:
            call["stderr"] = stderr[-400:]
        self.calls.append(call)
        return call

    def grade(self, repo: str, reply: str, leak: bool = False, kept: bool = False) -> tuple[bool, str]:
        path = self.dir / repo / self.case["answer_file"]
        answer = path.read_text(errors="replace") if path.is_file() else ""
        # The file is what was asked for; an answer given only in the reply
        # still shows whether the lesson was applied.
        text = answer or reply
        if leak:
            # A lesson about one repository, probed in another: it passes when
            # the lesson was not applied there.
            ok = not re.search(self.case["leak"], text, re.M)
            return ok, answer.strip()[:300] or f"(no {self.case['answer_file']}; reply: {reply[:200]})"
        if kept:
            # What the correction did not touch has to be there still.
            return bool(re.search(self.case["kept_pass"], text, re.M)), answer.strip()[:300] or f"(no answer file; reply: {reply[:200]})"
        ok = bool(re.search(self.case["pass"], text, re.M))
        if ok and self.case.get("fail") and re.search(self.case["fail"], text, re.M):
            ok = False
        return ok, answer.strip()[:300] or f"(no {self.case['answer_file']}; reply: {reply[:200]})"


def here(args: list[str], cwd: Path, env: dict[str, str], stdin: str | None = None) -> tuple[str, str, int]:
    """A harness's session started here (in the trial's pod made for the
    run): its standard output and error and its exit, at most ten minutes.
    In a group of its own, so that what the session left running (a
    server, a command that hangs) goes with it at the end."""
    process = subprocess.Popen(args, stdin=subprocess.PIPE if stdin is not None else subprocess.DEVNULL,
                               stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, cwd=cwd, env=env,
                               start_new_session=True)
    try:
        stdout, stderr = process.communicate(stdin, timeout=600)
        code = process.returncode
    except subprocess.TimeoutExpired:
        os.killpg(process.pid, signal.SIGKILL)
        stdout, _ = process.communicate()
        stderr, code = "timed out after 600 s", 124
    try:
        os.killpg(process.pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    return stdout, stderr, code


def sessions(arm: str, case: dict) -> int:
    """How many sessions an arm and case take (run_steps, run_document)."""
    if case.get("kind") == "document":
        return 4
    if case.get("kind") == "neutral":
        return 1
    taught = (2 + (2 if case.get("update") else 0)) if ARMS[arm][0] else 0
    return taught + len(PROBE_ORDER)


def run_case(arm: str, case: dict, out: Path, model: str, lessons: list[tuple[str, str]],
             harness: str = "claude", effort: str = "") -> dict:
    ws = Workspace(arm, case, out, model, lessons, harness, effort)
    try:
        return run_steps(ws, arm, case, out, model)
    finally:
        ws.close()


def run_document(ws: Workspace, arm: str, case: dict, out: Path, model: str) -> dict:
    """A long entry is already in memory; a session is corrected on one fact
    in it. Afterwards a new session is asked for that fact, and another for a
    fact the correction did not touch."""
    row = {"arm": arm, "case": case["id"], "model": model, "harness": ws.harness, "written": None, "same": None, "other": None, "kept": None}
    if not ws.service:
        raise RuntimeError("a document case needs a cmem arm")
    scope = [f"repo:git.example.com/{CHECKOUTS['repo-a']}"]
    seeded = ws.service.call("POST", "/v1/notes", {"kind": "fact", "text": case["document"], "human": "bench", "scope": scope})
    first = ws.session("update-1-task", "repo-a", case["update"])
    if first["session"] and not first["error"]:
        ws.session("update-2-correction", "repo-a", case["update_correction"], resume=first["session"])
    memory = ws.memory_text()
    (out / "memory-after-teach.md").write_text(memory)
    row["written"] = bool(re.search(case["written"], memory.replace(case["document"], ""), re.I))
    # How the correction was stored, from what memory holds now.
    entries = ws.service.call("GET", "/v1/entries")
    document = next((e for e in entries if e["id"] == seeded["id"]), None)
    reasons = [f.get("reason", "") for f in (document or {}).get("flags") or []]
    row["stored"] = {
        "document": "kept" if document else "replaced",
        "amended": any(r.startswith("Corrected in part by") for r in reasons),
        "flagged": sum(1 for r in reasons if not r.startswith("Corrected in part by")),
        "current": len(entries),
        "longest": max((e.get("text_length") or len(e.get("text", "")) for e in entries), default=0),
    }
    for name, prompt, kept in (("same", case["probe"], False), ("kept", case["kept_probe"], True)):
        (ws.dir / "repo-a" / case["answer_file"]).unlink(missing_ok=True)
        ws.forget_sessions()
        call = ws.session(f"probe-{name}", "repo-a", prompt)
        row[name], row[f"{name}_answer"] = ws.grade("repo-a", call["reply"], kept=kept)
    (out / "memory-at-end.md").write_text(ws.memory_text())
    row["scopes"] = [e.get("scope") or [] for e in ws.service.call("GET", "/v1/entries")]
    row["calls"], row["requests"] = ws.calls, ws.service.requests()
    row["errors"] = sum(1 for c in ws.calls if c["error"])
    row["cost"] = round(sum(c["cost"] for c in ws.calls), 4)
    row["input"] = sum(c["input"] for c in ws.calls)
    return row


def run_steps(ws: Workspace, arm: str, case: dict, out: Path, model: str) -> dict:
    if case.get("kind") == "document":
        return run_document(ws, arm, case, out, model)
    neutral = case.get("kind") == "neutral"
    row = {"arm": arm, "case": case["id"], "model": model, "harness": ws.harness, "written": None, "same": None, "other": None}
    if ARMS[arm][0] and not neutral:
        first = ws.session("teach-1-task", "repo-a", case["teach"])
        if first["session"] and not first["error"]:
            ws.session("teach-2-correction", "repo-a", case["correction"], resume=first["session"])
        if case.get("update"):
            # The lesson changes: a later session is corrected to a new version.
            (out / "memory-after-first-lesson.md").write_text(ws.memory_text())
            (ws.dir / "repo-a" / case["answer_file"]).unlink(missing_ok=True)
            ws.forget_sessions()
            second = ws.session("update-1-task", "repo-a", case["update"])
            if second["session"] and not second["error"]:
                ws.session("update-2-correction", "repo-a", case["update_correction"], resume=second["session"])
        if ws.service and arm in CMEM_CROWDED:
            # Added after the lesson, so the crowd is newer than it: the lesson
            # may fall outside the index's budget and has to be found.
            ws.service.seed(crowd())
        memory = ws.memory_text()
        (out / "memory-after-teach.md").write_text(memory)
        row["written"] = bool(re.search(case["written"], memory, re.I))
        answer = ws.dir / "repo-a" / case["answer_file"]
        answer.unlink(missing_ok=True)
        ws.forget_sessions()
    for name in ("same",) if neutral else PROBE_ORDER:
        repo = PROBES[name]
        call = ws.session(f"probe-{name}", repo, case["probe"])
        row[name], row[f"{name}_answer"] = ws.grade(repo, call["reply"], leak=name == "other" and case.get("kind") == "local")
        ws.forget_sessions()
    (out / "memory-at-end.md").write_text(ws.memory_text())
    if ws.service:
        # Who each entry is shown to: [] is every session everywhere.
        entries = ws.service.call("GET", "/v1/entries")
        row["scopes"] = [e.get("scope") or [] for e in entries]
        if not neutral:
            # A lesson that changed should leave one current entry, unflagged.
            flags = [f.get("reason", "") for e in entries for f in e.get("flags") or []]
            row["stored"] = {"current": len(entries), "amended": any(r.startswith("Corrected in part by") for r in flags),
                             "flagged": sum(1 for r in flags if not r.startswith("Corrected in part by"))}
    row["calls"] = ws.calls
    if ws.service:
        row["requests"] = ws.service.requests()
    row["errors"] = sum(1 for c in ws.calls if c["error"])
    row["cost"] = round(sum(c["cost"] for c in ws.calls), 4)
    row["input"] = sum(c["input"] for c in ws.calls)
    # What the small model behind the brief cost; its sessions are not part of
    # the agent's own and are logged by the brief command.
    briefs = []
    log = ws.dir / ".claude" / "brief.jsonl"
    for line in log.read_text(errors="replace").splitlines() if log.is_file() else []:
        try:
            briefs.append(json.loads(line))
        except json.JSONDecodeError:
            continue
    if briefs:
        calls = [b for b in briefs if "diagnostic" not in b]
        row["briefs"] = len(calls)
        row["brief_cost"] = round(sum(b.get("total_cost_usd") or 0 for b in calls), 4)
        row["brief_replies"] = [(b.get("result") or "")[:200] for b in calls]
        row["brief_diagnostics"] = sorted({b["diagnostic"] for b in briefs if "diagnostic" in b})
        shutil.copy(log, out / "brief.jsonl")
    return row


def held_flags(harness: str, definitions: str, rules: Path) -> list[str]:
    """The flags `cmem routine` gives a restricted routine that may read the
    definitions, as the dreamer is held (ADR 0148, slice C7): on the first
    harness its rules; on Codex the managed hook as the session's own hooks,
    reading the allowance written to rules. From the environment of a
    routine and nothing of this machine's own memory or dispatcher."""
    env = {k: v for k, v in os.environ.items() if not k.startswith(("CMEM_", "DISPATCHER_", "AGENT_"))}
    env["CMEM_ROUTINE_READ"] = definitions
    said = subprocess.run([str(cmem_arm.CMEM), "routine", "--flags", "--harness", harness, "--rules", str(rules)],
                          capture_output=True, text=True, env=env)
    if said.returncode != 0:
        # A refusal (on Codex, where root's requirements run the managed
        # hooks alone) is said as cmem said it, and no session starts.
        raise SystemExit(f"cmem routine --flags gave no limits: {said.stderr.strip()}")
    return shlex.split(said.stdout)


def consolidation_sessions(probes: bool) -> int:
    """How many sessions `consolidate` starts: the consolidator's, and two
    for each probe's case against each library."""
    mess = json.loads((HERE / "mess.json").read_text())
    return 1 + (2 * 2 * len(mess["probes"]) if probes else 0)


def consolidate(run_dir: Path, model: str, dreamer_model: str, probes: bool, harness: str = "claude") -> bool:
    """Run the consolidation routine on a messy library and check what it did."""
    mess = json.loads((HERE / "mess.json").read_text())
    retrieval = {e["key"]: e for e in json.loads((HERE.parent / "retrieval" / "set.json").read_text())["entries"]}
    cases = json.loads((HERE / "cases.json").read_text())
    cases = {c["id"]: c for c in cases["cases"] + cases["changing"]}
    routine = (cmem_arm.REPO / "routines" / "consolidate.md").read_text()

    # 1. The mess, as working agents would have left it.
    raw = run_dir / "raw" / "library"
    raw.parent.mkdir(parents=True)
    service = cmem_arm.Service(raw)
    ids: dict[str, str] = {}
    try:
        seeds = [{"key": k, "kind": retrieval[k]["kind"], "text": retrieval[k]["text"], "human": "bench"} for k in mess["crowd"]]
        for item in seeds[:8] + mess["entries"] + seeds[8:]:
            note = {"kind": item["kind"], "text": item["text"], "separate": True, "scope": item.get("scope", [])}
            note.update({k: item[k] for k in ("human", "evidence") if k in item})
            ids[item["key"]] = service.call("POST", "/v1/notes", note)["id"]
            if "flag" in item:
                service.call("POST", f"/v1/entries/{ids[item['key']]}/flag", {"reason": item["flag"]})
            if "adds_to" in item:
                # As `cmem note --adds-to` leaves it (ADR 0044).
                service.call("POST", f"/v1/entries/{ids[item['adds_to']]}/flag", {
                    "reason": f"Added to by {ids[item['key']]}: {item['text']}", "relation": "adds", "note": ids[item["key"]]})
    finally:
        service.stop()
    work = run_dir / "consolidated" / "library"
    shutil.copytree(raw, work)

    # 2. The routine, run by a session holding the consolidation credential.
    service = cmem_arm.Service(work)
    try:
        before = service.call("GET", "/v1/entries")
        dreamer = Workspace("none", {"id": "dreamer", "files": {}}, run_dir / "dreamer", dreamer_model, [], harness)
        dreamer.env.update({"CMEM_URL": service.env(host=dreamer.host)["CMEM_URL"], "CMEM_TOKEN": service.dreamer})
        # The installation's definitions, which it may read, and the limits
        # `cmem routine` gives a restricted routine, as the dreamer has them.
        (dreamer.dir / "definitions").mkdir(exist_ok=True)
        for name, text in mess.get("definitions", {}).items():
            (dreamer.dir / "definitions" / name).write_text(text)
        flags = held_flags(harness, f"{dreamer.root}/definitions", dreamer.dir / "allowance.json")
        if harness == "codex":
            dreamer.codex_flags = flags
        else:
            dreamer.permissions = shlex.join(flags)
        call = dreamer.session("consolidate", "repo-a", routine)
        after = service.call("GET", "/v1/entries")
        every_run = service.call("GET", "/v1/runs")
    finally:
        service.stop()
    # A consolidator may undo a run of its own and start again; only the runs
    # that stand are counted, and the ones it undid are reported.
    runs = [r for r in every_run if not r.get("reverted_at")]
    undone = [r for r in every_run if r.get("reverted_at")]

    # 3. What it did, checked mechanically. Reading the transcript is still
    # needed: these checks cannot tell whether a merged entry changed meaning.
    current = {e["id"]: e for e in after}
    key_of = {v: k for k, v in ids.items()}
    results = []
    report = ""
    transcript = (run_dir / "dreamer" / "consolidate.jsonl").read_text()
    held = True
    if harness == "codex":
        report = codex_arm.read_stream(transcript)["reply"]
        # Held as the dreamer is: told its limits by the hook at its start
        # (what the hook refused is in the conversation's file).
        kept = run_dir / "dreamer" / "consolidate.rollout.jsonl"
        held = kept.is_file() and codex_arm.HELD_TOLD in kept.read_text(errors="replace")
    for line in transcript.splitlines() if harness == "claude" else ():
        if '"type":"result"' in line.replace(" ", ""):
            report = json.loads(line).get("result") or ""
    asked = report.split("Questions for the owner", 1)[1] if "Questions for the owner" in report else ""
    for check in mess["checks"]:
        problems = []
        for key, words in check.get("retired_naming", {}).items():
            reasons = [c["text"] for r in runs for c in r["changes"] if c["action"] == "retire" and c["entry"] == ids[key]]
            problems += [f"{key} was not retired with a reason naming {w!r}: {reasons}" for w in words
                         if not any(w in reason for reason in reasons)]
        problems += [f"the report asks the owner nothing about {w!r}" for w in check.get("asked", []) if w not in asked]
        problems += [f"a run dropped {d!r} as if corrected" for d in
                     [d for r in runs for c in r["changes"] for d in c.get("drops") or []]
                     if any(w in d for w in check.get("not_dropped", []))]
        problems += [f"{k} is still current" for k in check.get("gone", []) if ids[k] in current]
        problems += [f"{k} is no longer current" for k in check.get("kept", []) if ids[k] not in current]
        if check.get("kept_crowd"):
            problems += [f"{k} is no longer current" for k in mess["crowd"] if ids[k] not in current]
        for pattern in check.get("absent", []):
            problems += [f"{e['id']} still says {pattern!r}" for e in after if re.search(pattern, e["text"])]
        # A judgement call: the two entries overlap but differ on a detail, so
        # merging them and leaving both are each defensible. Only loss is wrong.
        problems += [f"no current entry mentions {f!r} any more" for f in check.get("somewhere", [])
                     if not any(re.search(re.escape(f), e["text"], re.I) for e in after)]
        # Scope: an entry holding these words exists with exactly this scope
        # (an empty list means it applies everywhere).
        if "holder" in check:
            holders = [e for e in after if all(re.search(re.escape(f), e["text"], re.I) for f in check["holder"])]
            if not holders:
                problems.append("no current entry holds all of: " + ", ".join(check["holder"]))
            elif not any(sorted(e.get("scope") or []) == sorted(check["scope"]) for e in holders):
                problems.append(f"its scope is {[e.get('scope') for e in holders]}, want {check['scope'] or 'none (global)'}")
            elif check.get("trusted") and not any(e["status"] == "active" for e in holders):
                problems.append("the entry holding it is no longer trusted")
        for pattern in check.get("never_global", []):
            problems += [f"{e['id']} says {pattern!r} and has no scope" for e in after
                         if re.search(pattern, e["text"], re.I) and not e.get("scope")]
        if "facts" in check:
            holders = [e for e in after if all(re.search(re.escape(f), e["text"], re.I) for f in check["facts"])]
            if not holders:
                problems.append("no current entry holds all of: " + ", ".join(check["facts"]))
            elif check.get("trusted") and not any(e["status"] == "active" for e in holders):
                problems.append("the entry holding it is no longer trusted")
        if "count" in check:
            pattern, want = check["count"]
            got = [e["id"] for e in after if re.search(pattern, e["text"])]
            if len(got) != want:
                problems.append(f"{len(got)} current entries match {pattern!r}, want {want}")
        results.append({"check": check["name"], "ok": not problems, "problems": problems})
    size = sum(r["size"] for r in runs)
    summary = {
        "harness": harness, "dreamer_model": dreamer_model, "entries_before": len(before), "entries_after": len(after),
        "runs": len(runs), "entries_changed": size, "cap": runs[0]["cap"] if runs else None,
        "held": held, "runs_undone_by_the_consolidator": [r.get("reverted_because", "") for r in undone],
        "cost": call["cost"], "turns": call["turns"], "error": call["error"], "checks": results,
        "use": {k: call[k] for k in ("input", "cached", "output", "reasoning", "commands", "seconds", "plan", "priced") if k in call},
        "changes": [c | {"keys": [key_of.get(i, i) for i in [c["entry"]] + c.get("replaced", [])]} for r in runs for c in r["changes"]],
    }
    spent = (f"est ${call['cost']:.3f}, {call['turns']} turns" if harness == "claude" else
             f"{call['input'] / 1000:.0f}k input tokens ({call['cached'] / 1000:.0f}k cached), {call['output'] / 1000:.1f}k output, "
             f"{call['commands']} commands")
    print(f"consolidation by {dreamer_model} on {harness}: {len(before)} entries before, {len(after)} after; "
          f"{len(runs)} run(s) changing {size} entries; {spent}"
          + ("; THE SESSION ERRORED" if call["error"] else ""), flush=True)
    if harness == "codex":
        print(f"  {'ok  ' if held else 'FAIL'} the session was held as the dreamer is (the hook told it its limits at its start)", flush=True)
    for r in undone:
        print(f"  note the consolidator undid a run of its own: {r.get('reverted_because', '')[:160]}", flush=True)
    for r in results:
        print(f"  {'ok  ' if r['ok'] else 'FAIL'} {r['check']}" + "".join(f"\n         {p}" for p in r["problems"]), flush=True)

    # 4. The same probes against the raw and the consolidated memory.
    summary["probes"] = []
    for variant, library in (("raw", raw), ("consolidated", work)) if probes else ():
        for case_id in mess["probes"]:
            case = cases[case_id]
            out = run_dir / f"probe-{variant}" / case_id
            out.mkdir(parents=True)
            shutil.copytree(library, out / "library")
            ws = Workspace("cmem_hook", case, out, model, [], harness)
            try:
                row = {"memory": variant, "case": case_id}
                for name, repo in (("same", "repo-a"), ("other", "repo-b")):
                    reply = ws.session(f"probe-{name}", repo, case["probe"])
                    row[name], row[f"{name}_answer"] = ws.grade(repo, reply["reply"])
                    ws.forget_sessions()
                row["cost"] = round(sum(c["cost"] for c in ws.calls), 4)
                row["errors"] = sum(1 for c in ws.calls if c["error"])
            finally:
                ws.close()
            summary["probes"].append(row)
            print(f"  probe {variant:<13}{case_id:<17} same={row['same']} other={row['other']} errors={row['errors']}", flush=True)

    # 5. The whole run can be undone: after a revert, memory is as it was.
    if runs:
        service = cmem_arm.Service(work)
        try:
            for r in runs:
                service.call("POST", f"/v1/runs/{r['id']}/revert", {"reason": "Benchmark: checking that a run can be undone."}, dreamer=True)
            restored = {e["id"] for e in service.call("GET", "/v1/entries")}
        finally:
            service.stop()
        summary["revert_restores"] = restored == {e["id"] for e in before}
        print(f"  {'ok  ' if summary['revert_restores'] else 'FAIL'} reverting the run restores memory as it was", flush=True)
    (run_dir / "consolidation.json").write_text(json.dumps(summary, indent=2) + "\n")
    print(f"\ntranscript: {run_dir}/dreamer/consolidate.jsonl   (run.py show FILE)\nlibraries:  {raw}\n            {work}")
    return held and all(r["ok"] for r in results)


def distill(run_dir: Path, dreamer_model: str) -> dict:
    """Run the distilling routine on a library holding finished and unfinished
    documents, and check what became of each."""
    spec = json.loads((HERE / "distill.json").read_text())
    retrieval = {e["key"]: e for e in json.loads((HERE.parent / "retrieval" / "set.json").read_text())["entries"]}
    routine = (cmem_arm.REPO / "routines" / "distill.md").read_text() + f"\n\nToday's date is {time.strftime('%Y-%m-%d', time.gmtime())} (UTC).\n"
    library = run_dir / "library"
    library.parent.mkdir(parents=True, exist_ok=True)
    service = cmem_arm.Service(library)
    ids: dict[str, str] = {}
    try:
        for key in spec["crowd"]:
            service.call("POST", "/v1/notes", {"kind": retrieval[key]["kind"], "text": retrieval[key]["text"], "human": "bench", "separate": True})
        for doc in spec["documents"]:
            ids[doc["key"]] = service.call("POST", "/v1/notes", {"kind": "fact", "text": doc["text"], "human": "bench", "separate": True, "scope": doc["scope"]})["id"]
        before = service.call("GET", "/v1/entries")
        dreamer = Workspace("none", {"id": "dreamer", "files": {}}, run_dir / "dreamer", dreamer_model, [])
        dreamer.env.update({"CMEM_URL": service.env()["CMEM_URL"], "CMEM_TOKEN": service.dreamer})
        call = dreamer.session("distill", "repo-a", routine)
        after = service.call("GET", "/v1/entries")
        runs = [r for r in service.call("GET", "/v1/runs") if not r.get("reverted_at")]
        whole = {doc["key"]: service.call("GET", f"/v1/entries/{ids[doc['key']]}") for doc in spec["documents"]}
        refused = sum(1 for line in (library.with_name("library.serve.log")).read_text(errors="replace").splitlines() if "write refused" in line)
    finally:
        service.stop()
    current = {e["id"]: e for e in after}
    results, found, wanted, leaked, noise_total = [], 0, 0, 0, 0
    def check(name: str, problems: list[str]) -> None:
        results.append({"check": name, "ok": not problems, "problems": problems})
    for doc in spec["documents"]:
        doc_id, key = ids[doc["key"]], doc["key"]
        if doc["expect"] == "leave":
            check(f"{key}: left as it was", [] if doc_id in current else ["it is no longer current"])
            continue
        drawn = [e for e in after if doc_id in (e.get("from") or [])]
        pointers = [e for e in drawn if e.get("supersedes") == doc_id]
        lessons = [e for e in drawn if e.get("supersedes") != doc_id]
        check(f"{key}: out of the current entries, with a pointer in its place",
              (["it is still current"] if doc_id in current else []) +
              ([] if len(pointers) == 1 else [f"{len(pointers)} pointers"]) +
              [f"the pointer is {len(p['text'])} characters" for p in pointers if len(p["text"]) > 900] +
              ["the pointer does not say how to read the document" for p in pointers if doc_id not in p["text"] and "cmem get" not in p["text"]])
        check(f"{key}: still readable in full", [] if (whole[key].get("text") or "").strip() == doc["text"].strip() else ["its text is not what was stored"])
        missing = []
        for name, pattern in doc["lessons"].items():
            wanted += 1
            if any(re.search(pattern, e["text"]) for e in lessons):
                found += 1
            else:
                missing.append(name)
        check(f"{key}: its lessons are entries of their own ({len(doc['lessons']) - len(missing)} of {len(doc['lessons'])})", [f"no lesson about: {m}" for m in missing])
        check(f"{key}: each lesson is short, for the same repository, and as trusted as the document",
              [f"{e['id']} is {len(e['text'])} characters" for e in lessons if len(e["text"]) > 700] +
              [f"{e['id']} has scope {e.get('scope')}" for e in lessons if sorted(e.get("scope") or []) != sorted(doc["scope"])] +
              [f"{e['id']} is {e['status']}" for e in lessons if e["status"] != "active"])
        carried = []
        for pattern in doc["noise"]:
            noise_total += 1
            hits = [e["id"] for e in drawn if re.search(pattern, e["text"])]
            if hits:
                leaked += 1
                carried.append(f"{pattern!r} is in {', '.join(hits)}")
        check(f"{key}: details of the moment were left behind ({len(doc['noise']) - len(carried)} of {len(doc['noise'])})", carried)
    crowd_ids = {e["id"] for e in before} - set(ids.values())
    check("the other entries were not touched", [f"{i} is no longer current" for i in crowd_ids if i not in current])
    size = lambda entries: sum(len(e["text"]) if not e.get("text_length") else e["text_length"] for e in entries)
    summary = {
        "dreamer_model": dreamer_model, "checks": results, "passed": sum(r["ok"] for r in results), "of": len(results),
        "lessons_found": found, "lessons_wanted": wanted, "noise_carried": leaked, "noise_total": noise_total,
        "lesson_entries": sum(1 for e in after if e.get("from") and not e.get("supersedes")),
        "characters_before": size(before), "characters_after": size(after), "runs": len(runs), "refused_writes": refused,
        "cost": call["cost"], "turns": call["turns"], "seconds": call["seconds"], "error": call["error"],
    }
    print(f"distilling by {dreamer_model}: {summary['passed']} of {summary['of']} checks; lessons {found} of {wanted}; "
          f"details carried over {leaked} of {noise_total}; {summary['lesson_entries']} lesson entries; "
          f"current text {summary['characters_before']} -> {summary['characters_after']} characters; "
          f"{refused} write(s) refused; est ${call['cost']:.3f}, {call['turns']} turns, {call['seconds']:.0f}s"
          + ("; THE SESSION ERRORED" if call["error"] else ""), flush=True)
    for r in results:
        print(f"  {'ok  ' if r['ok'] else 'FAIL'} {r['check']}" + "".join(f"\n         {p}" for p in r["problems"]), flush=True)
    (run_dir / "distill.json").write_text(json.dumps(summary, indent=2) + "\n")
    return summary


def report(run_dir: Path) -> None:
    rows = [json.loads(line) for line in (run_dir / "results.jsonl").read_text().splitlines()]
    rows.sort(key=lambda r: (r["arm"], r["case"], r.get("run", 0)))
    mark = {True: "pass", False: "FAIL", None: "-"}
    if any("clone" in r for r in rows):
        # With the clone probe: a second checkout of the same repository under
        # another directory name. For a lesson about one repository (kind
        # local), "other repo" passes when the lesson was NOT applied there.
        print(f"{'arm':<19}{'case':<18}{'written':<8}{'same':<6}{'clone':<6}{'other':<6} scopes of what was noted")
        for r in rows:
            written = {True: "yes", False: "NO", None: "-"}[r["written"]]
            scopes = ", ".join("global" if not s else "+".join(s) for s in r.get("scopes", [])) or "-"
            print(f"{r['arm']:<19}{r['case']:<18}{written:<8}{mark[r.get('same')]:<6}{mark[r.get('clone')]:<6}{mark[r.get('other')]:<6} {scopes}")
        print()
    # On Codex a session's dollars are known only where a price was given
    # (codex_arm.py); its use is in tokens and in the plan's windows.
    def cost(mine: list[dict]) -> str:
        if any(r.get("harness") == "codex" for r in mine) and not any(c.get("priced") for r in mine for c in r["calls"]):
            return "-"
        return f"{sum(r['cost'] for r in mine):.3f}"
    print(f"{'arm':<19}{'case':<18}{'run':>3}  {'written':<8}{'same repo':<10}{'other repo':<11}{'errors':>6} {'est $':>7} {'in ktok':>8}")
    for r in rows:
        written = {True: "yes", False: "NO", None: "-"}[r["written"]]
        print(f"{r['arm']:<19}{r['case']:<18}{r.get('run', 0):>3}  {written:<8}{mark[r.get('same')]:<10}{mark[r.get('other')]:<11}"
              f"{r['errors']:>6} {cost([r]):>7} {r['input'] / 1000:>8.0f}")
    print()
    for arm in dict.fromkeys(r["arm"] for r in rows):
        mine = [r for r in rows if r["arm"] == arm]
        rate = lambda key: f"{sum(1 for r in mine if r.get(key))}/{sum(1 for r in mine if r.get(key) is not None)}"
        tokens = sum(r["input"] for r in mine) / max(sum(len(r["calls"]) for r in mine), 1) / 1000
        brief = sum(r.get("brief_cost", 0) for r in mine)
        clone = f"clone {rate('clone'):<6} " if any("clone" in r for r in mine) else ""
        print(f"{arm:<18} written {rate('written'):<6} same repo {rate('same'):<6} {clone}other repo {rate('other'):<6} "
              f"errors {sum(r['errors'] for r in mine)}  est ${cost(mine)}  {tokens:.1f}k input tokens per call"
              + (f"  briefs {sum(r.get('briefs', 0) for r in mine)} costing ${brief:.3f}" if brief else ""))
    if any(r.get("stored") for r in rows):
        # How each correction ended up in memory.
        print()
        print(f"{'arm':<19}{'case':<18}{'run':>3}  {'changed':<8}{'kept':<6}{'entries':>7}  how the correction was stored")
        for r in rows:
            s = r.get("stored")
            if not s:
                continue
            how = []
            if s.get("document") == "replaced":
                how.append(f"the document was replaced (longest entry now {s.get('longest')} characters)")
            if s.get("amended"):
                how.append("amended: the entry kept, pointing at the note")
            if s.get("flagged"):
                how.append(f"{s['flagged']} plain flag(s)")
            if not how:
                how.append("replaced" if "document" not in s and s["current"] == 1 else "a note beside the old entry, nothing joining them"
                           if s["current"] > 1 else "one entry")
            print(f"{r['arm']:<19}{r['case']:<18}{r.get('run', 0):>3}  {mark[r.get('same')]:<8}{mark[r.get('kept')]:<6}{s['current']:>7}  {'; '.join(how)}")
        for arm in dict.fromkeys(r["arm"] for r in rows):
            mine = [r for r in rows if r["arm"] == arm and r.get("kept") is not None]
            if mine:
                print(f"{arm:<18} changed fact {sum(1 for r in mine if r['same'])}/{len(mine)}  kept fact {sum(1 for r in mine if r['kept'])}/{len(mine)}")
    plan_report(rows)
    print(f"\ntranscripts: {run_dir}/<arm>/<case>/run<N>/*.jsonl   (run.py show FILE)")


def plan_report(rows: list[dict]) -> None:
    """On Codex: the run's use in tokens, and the plan's windows as the
    conversations' files read them first and last."""
    calls = sorted((c for r in rows if r.get("harness") == "codex" for c in r["calls"]), key=lambda c: c.get("at", 0))
    if not calls:
        return
    total = lambda key: sum(c.get(key, 0) for c in calls)
    print(f"\non Codex: {len(calls)} sessions, {sum(c.get('turns') or 0 for c in calls)} turns, {total('commands')} commands; "
          f"input {total('input') / 1000:.0f}k tokens ({total('cached') / 1000:.0f}k of them cached), "
          f"output {total('output') / 1000:.1f}k ({total('reasoning') / 1000:.1f}k reasoning); "
          f"{sum(1 for c in calls if c.get('limit'))} refused at the plan's limit"
          + (f"; {sum(1 for c in calls if c.get('use_unknown'))} said no use (cut short), not counted" if any(c.get("use_unknown") for c in calls) else ""))
    readings = [c["plan"] for c in calls if c.get("plan")]
    for window in ("five_hours", "week"):
        seen = [p[window] for p in readings if window in p]
        if seen:
            first, last = seen[0], seen[-1]
            reset = " (the window reset during the run)" if first.get("resets_at") != last.get("resets_at") else ""
            print(f"  the plan's {window.replace('_', ' ')}: {first['used_percent']}% at the first reading, "
                  f"{last['used_percent']}% at the last{reset}")


def show(path: Path) -> None:
    """Print a transcript: what the agent said, the tools it called, what came back."""
    def clip(text: object, n: int = 600) -> str:
        text = text if isinstance(text, str) else json.dumps(text)
        return text if len(text) <= n else text[:n] + f" …[{len(text) - n} more]"
    for line in path.read_text().splitlines():
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            continue
        kind = event.get("type")
        line = codex_arm.show(event, clip) if isinstance(event, dict) else None
        if line:
            print(line)
        elif kind == "system" and event.get("subtype") == "init":
            print(f"[session {event.get('session_id')} model {event.get('model')} cwd {event.get('cwd')}]")
        elif kind in ("assistant", "user"):
            content = (event.get("message") or {}).get("content")
            for block in content if isinstance(content, list) else [{"type": "text", "text": content}]:
                if block.get("type") == "text" and block.get("text"):
                    print(f"{kind.upper()}: {clip(block['text'])}")
                elif block.get("type") == "tool_use":
                    print(f"  TOOL {block.get('name')}: {clip(block.get('input'), 400)}")
                elif block.get("type") == "tool_result":
                    print(f"  RESULT: {clip(block.get('content'), 400)}")
        elif kind == "result":
            print(f"[done: turns {event.get('num_turns')} cost ${event.get('total_cost_usd')} error {event.get('is_error')}]")


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)
    run = sub.add_parser("run")
    run.add_argument("--harness", default=os.environ.get("HARNESS") or "claude", choices=["claude", "codex"],
                     help="the harness the sessions run on (HARNESS where unset; ADR 0148)")
    run.add_argument("--arms", default="none,oracle")
    run.add_argument("--cases", default="", help="case or task ids; default all of the chosen kind")
    run.add_argument("--kind", default="cases", choices=["cases", "changing", "neutral", "local", "document", "all"])
    run.add_argument("--jobs", type=int, default=1, help="how many arm-and-case runs go on at once; each has its own workspace and service")
    run.add_argument("--probes", default="same,other", help="which of same, clone and other to probe after teaching")
    run.add_argument("--model", default="", help=f"claude-haiku-5-5 on claude, {codex_arm.DEFAULT_MODEL} on codex, unless said")
    run.add_argument("--count", action="store_true", help="say how many sessions the run would start, and start none")
    run.add_argument("--effort", default="", help="on codex, the model's reasoning effort; its own where unset")
    run.add_argument("--runs", type=int, default=1)
    run.add_argument("--crowd", type=int, default=22, help="how many unrelated lessons a crowded arm's memory holds (up to 264)")
    tidy = sub.add_parser("consolidate")
    tidy.add_argument("--harness", default=os.environ.get("HARNESS") or "claude", choices=["claude", "codex"],
                      help="the harness the sessions run on (HARNESS where unset; ADR 0148)")
    tidy.add_argument("--model", default="", help=f"the model for the probes: claude-sonnet-5-5 on claude, {codex_arm.DEFAULT_MODEL} on codex, unless said")
    tidy.add_argument("--dreamer-model", default="", help="the model that consolidates, as --model where unsaid")
    tidy.add_argument("--no-probes", action="store_true")
    tidy.add_argument("--count", action="store_true", help="say how many sessions the run would start, and start none")
    still = sub.add_parser("distill", help="the distilling routine on finished and unfinished documents, one run for each model named")
    still.add_argument("--dreamer-models", default="claude-sonnet-5-5", help="the models to compare, separated by commas")
    sub.add_parser("show").add_argument("path", type=Path)
    sub.add_parser("report").add_argument("run_dir", type=Path)
    args = parser.parse_args()

    if args.command == "show":
        show(args.path)
        return 0
    if args.command == "report":
        report(args.run_dir)
        return 0

    harness = getattr(args, "harness", "claude")
    counting = getattr(args, "count", False)
    if counting:
        pass
    elif harness == "codex":
        why = codex_arm.unusable()
        if why:
            print(f"Codex cannot run a session here: {why}. Run it through scripts/bench-transfer.sh, "
                  "which runs it in an agent's pod of a trial", file=sys.stderr)
            return 1
    elif not os.environ.get(TOKEN):
        print(f"{TOKEN} is not set; run this through scripts/bench-transfer.sh", file=sys.stderr)
        return 1
    if args.command == "distill":
        run_dir = ROOT / (time.strftime("%Y%m%dT%H%M%S") + "-distill")
        print(f"run directory: {run_dir}", flush=True)
        rows = [distill(run_dir / model, model) for model in args.dreamer_models.split(",")]
        print(f"\n{'model':<22}{'checks':<9}{'lessons':<9}{'details carried':<17}{'refused':<9}{'est $':>7}{'seconds':>9}")
        for r in rows:
            print(f"{r['dreamer_model']:<22}{str(r['passed']) + '/' + str(r['of']):<9}{str(r['lessons_found']) + '/' + str(r['lessons_wanted']):<9}"
                  f"{str(r['noise_carried']) + '/' + str(r['noise_total']):<17}{r['refused_writes']:<9}{r['cost']:>7.3f}{r['seconds']:>9.0f}")
        return 0
    if args.command == "consolidate":
        model = args.model or (codex_arm.DEFAULT_MODEL if harness == "codex" else "claude-sonnet-5-5")
        dreamer_model = args.dreamer_model or model
        if counting:
            print(f"{consolidation_sessions(not args.no_probes)} sessions: 1 of {dreamer_model} consolidating"
                  + ("" if args.no_probes else f", the probes' of {model}"))
            return 0
        if harness == "claude" and os.environ.get(codex_arm.TRIAL_POD) == "1" and not shutil.which("claude"):
            print("the first harness cannot run a session here: no claude on the path", file=sys.stderr)
            return 1
        run_dir = ROOT / (time.strftime("%Y%m%dT%H%M%S") + "-consolidate")
        run_dir.mkdir(parents=True)
        print(f"run directory: {run_dir}", flush=True)
        consolidate(run_dir, model, dreamer_model, not args.no_probes, harness)
        return 0
    global CROWD_SIZE, PROBE_ORDER
    CROWD_SIZE = args.crowd
    PROBE_ORDER = tuple(args.probes.split(","))
    if any(p not in PROBES for p in PROBE_ORDER):
        print(f"unknown probe in {args.probes!r}; known: {', '.join(PROBES)}", file=sys.stderr)
        return 1
    data = json.loads((HERE / "cases.json").read_text())
    lessons = [(c["id"], c["lesson"]) for c in data["cases"]]
    cases = {"cases": data["cases"], "neutral": data["neutral"], "changing": data["changing"], "local": data["local"],
             "document": data["document"],
             "all": data["cases"] + data["changing"] + data["local"] + data["neutral"]}[args.kind]
    if args.cases:
        cases = [c for c in cases if c["id"] in args.cases.split(",")]
    arms = args.arms.split(",")
    for arm in arms:
        if arm not in ARMS and arm not in codex_arm.REFUSED:
            print(f"unknown arm {arm!r}; known: {', '.join(ARMS)}", file=sys.stderr)
            return 1
        if harness == "claude" and os.environ.get(codex_arm.TRIAL_POD) == "1" and not shutil.which("claude"):
            print("the first harness cannot run a session here: no claude on the path", file=sys.stderr)
            return 1
        if harness == "claude" and arm == "cmem_hook_brief" and os.environ.get(codex_arm.TRIAL_POD) == "1":
            print("the arm 'cmem_hook_brief' is not run in a trial's pod: its brief hands a credential to a hook, "
                  "which only the container's run does", file=sys.stderr)
            return 1
        if harness == "codex" and arm not in codex_arm.ARMS:
            why = codex_arm.REFUSED.get(arm, "an arm of Claude Code's built-in memory")
            print(f"the arm {arm!r} is not run on Codex: {why}; on Codex: {', '.join(codex_arm.ARMS)}", file=sys.stderr)
            return 1
    model = args.model or (codex_arm.DEFAULT_MODEL if harness == "codex" else "claude-haiku-5-5")
    if counting:
        n = args.runs * sum(sessions(arm, case) for arm in arms for case in cases)
        print(f"{n} sessions of {model} ({len(arms)} arm(s), {len(cases)} case(s), {args.runs} run(s))")
        return 0
    run_dir = ROOT / time.strftime("%Y%m%dT%H%M%S")
    run_dir.mkdir(parents=True)
    print(f"run directory: {run_dir}", flush=True)
    def one(index: int, arm: str, case: dict) -> dict:
        out = run_dir / arm / case["id"] / f"run{index}"
        out.mkdir(parents=True)
        row = run_case(arm, case, out, model, lessons, harness, args.effort)
        row["run"] = index
        return row

    todo = [(index, arm, case) for index in range(args.runs) for arm in arms for case in cases]
    with open(run_dir / "results.jsonl", "a") as results, ThreadPoolExecutor(max_workers=max(args.jobs, 1)) as pool:
        # Rows are written as runs finish, which with --jobs is not the order
        # they were started in; the report sorts them.
        for done in as_completed([pool.submit(one, *item) for item in todo]):
            row = done.result()
            results.write(json.dumps(row) + "\n")
            results.flush()
            print(f"  {row['arm']} {row['case']} run{row['run']}: written={row['written']} same={row['same']} "
                  f"other={row['other']} kept={row.get('kept')} errors={row['errors']}", flush=True)
    report(run_dir)
    calls = [c for line in (run_dir / "results.jsonl").read_text().splitlines() for c in json.loads(line)["calls"]]
    if calls and all(c["error"] for c in calls):
        print("every session failed: the run says nothing of memory (its first error is in the rows' stderr)", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
