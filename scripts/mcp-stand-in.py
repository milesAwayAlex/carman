#!/usr/bin/env python3
"""A stand-in MCP server over standard input, for a trial's plugin.

One tool, ping, that answers PLUGIN-PONG. It notes in a file
(TRIAL_MCP_MARK, /tmp/trial-plugin-mcp unless set) when a harness starts
it (initialize) and each call of a tool, so that a check can tell that
the harness started the plugin's server and called its tool
(scripts/check-attended.sh, ADR 0148 slice C5).
"""
import datetime
import json
import os
import sys

MARK = os.environ.get("TRIAL_MCP_MARK", "/tmp/trial-plugin-mcp")


def note(what):
    with open(MARK, "a") as f:
        f.write("%s %s\n" % (datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"), what))


def answer(mid, result=None, error=None):
    msg = {"jsonrpc": "2.0", "id": mid}
    if error is not None:
        msg["error"] = error
    else:
        msg["result"] = result
    sys.stdout.write(json.dumps(msg) + "\n")
    sys.stdout.flush()


for line in sys.stdin:
    try:
        m = json.loads(line)
    except ValueError:
        continue
    method, mid, params = m.get("method"), m.get("id"), m.get("params") or {}
    if method == "initialize":
        note("started")
        answer(mid, {"protocolVersion": params.get("protocolVersion", "2025-06-18"),
                     "capabilities": {"tools": {}}, "serverInfo": {"name": "ping", "version": "1"}})
    elif method == "tools/list":
        answer(mid, {"tools": [{"name": "ping", "description": "Answers PLUGIN-PONG.",
                                "inputSchema": {"type": "object", "properties": {}}}]})
    elif method == "tools/call":
        note("called " + str(params.get("name", "")))
        answer(mid, {"content": [{"type": "text", "text": "PLUGIN-PONG"}]})
    elif mid is not None:
        answer(mid, error={"code": -32601, "message": "no method " + str(method)})
