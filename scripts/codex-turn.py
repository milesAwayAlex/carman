"""What Codex's own files say of one turn of a session, for the gate's cases
of scripts/check-session-runner.sh:

    python3 -I codex-turn.py SESSIONS CASE LINE...

The turn is the one whose message holds the line "Case CASE." in the
session's own conversation. It is told in lines of words: `root` and what
that turn did, then for each subagent with a turn of its own under it (by
the turn Codex says it came from) its path (`-` where it has none) and what
those turns did. The words, in the order of the file:

- a tool's name for a call that was answered; NAME-aborted for one that was
  cut, NAME-unanswered for one with no answer, and NAME-nothing for a call
  on a subagent that reached none;
- `refused`: the Stop's refusal; `forked`: the subagent has the
  conversation's earlier turns before its own;
- `began` for each of a subagent's turns, and how a turn ended: `complete`,
  `failed` or `aborted`.

Each LINE is a line of that, in any order, `...` at its end standing for
whatever follows. It exits 1, and says what it found, where they differ.
"""
import glob
import json
import sys

ON_A_SUBAGENT = ("spawn_agent", "send_message", "followup_task", "interrupt_agent")


def read(path):
    records = []
    for line in open(path):
        if line.endswith("\n"):
            r = json.loads(line)
            records.append((r["type"], r["payload"]))
    return records


def attributed(p):
    """The turn a turn is part of: the session's own, for a subagent's."""
    return p.get("root_turn_id") or (p.get("turn_attribution") or {}).get("root_turn_id")


def words(records, within):
    """What the turns within took to do, in words."""
    outputs = {p["call_id"]: p["output"] for _, p in records if p.get("type") in ("function_call_output", "custom_tool_call_output")}
    items = [p["item"] for _, p in records if p.get("type") == "item_completed"]
    reached = {i["id"] for i in items if i["type"] == "SubAgentActivity"}
    calls = {p["call_id"] for _, p in records if "call_id" in p}
    said, at = [], False
    for _, p in records:
        kind = p.get("type")
        if kind == "task_started":
            at = p["turn_id"] in within
            if at:
                said.append("began")
        if not at:
            continue
        if kind in ("function_call", "custom_tool_call"):
            out = outputs.get(p["call_id"])
            how = ""
            if out is None:
                how = "-unanswered"
            elif str(out).startswith("aborted"):
                how = "-aborted"
            elif p.get("namespace") == "collaboration" and p["name"] in ON_A_SUBAGENT and p["call_id"] not in reached:
                how = "-nothing"
            said.append(p["name"] + how)
        elif kind == "item_completed" and p["item"]["type"] == "CollabAgentToolCall" and p["item"]["id"] not in calls:
            # v1's, called by a script; v2's say the same as their calls.
            done = p["item"].get("status") == "completed"
            said.append(p["item"]["tool"] + ("" if done else "-nothing"))
        elif kind == "item_completed" and p["item"]["type"] == "HookPrompt":
            said.append("refused")
        elif kind == "task_complete":
            said.append("failed" if p.get("error") else "complete")
        elif kind == "turn_aborted":
            said.append("aborted")
    return said


def turn(sessions, case):
    own, subagents = [], []
    for path in sorted(glob.glob(sessions + "/*/*/*/rollout-*.jsonl")):
        records = read(path)
        if not records or records[0][0] != "session_meta":
            continue
        (subagents if isinstance(records[0][1].get("source"), dict) else own).append(records)
    found = []
    for records in own:
        for _, p in records:
            item = p.get("item") if p.get("type") == "item_completed" else None
            if item and item["type"] == "UserMessage" and any(
                    "Case %s." % case in c.get("text", "").split("\n") for c in item["content"]):
                found.append((records, p["turn_id"]))
    if len(found) != 1:
        sys.exit("the message of case %s is in %d turns, not in one" % (case, len(found)))
    records, root = found[0]
    lines = [["root"] + words(records, {root})[1:]]
    for records in subagents:
        meta = records[0][1]
        turns = {p["turn_id"] for _, p in records if p.get("type") == "task_started" and attributed(p) == root}
        # A fork begins with the session's own turns, this one among them.
        turns.discard(root)
        if turns:
            spawned = meta["source"]["subagent"]["thread_spawn"]
            forked = ["forked"] if meta.get("subagent_history_start_ordinal") else []
            lines.append([spawned.get("agent_path") or "-"] + forked + words(records, turns))
    return lines


def same(want, got):
    if want[-1:] == ["..."]:
        return got[:len(want) - 1] == want[:-1]
    return got == want


if __name__ == "__main__":
    lines = turn(sys.argv[1], sys.argv[2])
    want = sorted(w.split() for w in sys.argv[3:])
    if len(want) != len(lines) or not all(map(same, want, sorted(lines))):
        sys.exit("the turn was:\n  " + "\n  ".join(map(" ".join, lines)) + "\nand not:\n  " + "\n  ".join(map(" ".join, want)))
