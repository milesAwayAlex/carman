#!/usr/bin/env bash
# What a restricted routine's MCP servers cost its first request, and that
# loading a tool's definition does not let it be called (ADR 0044, ADR
# 0174). The real harness is started with the flags `cmem
# routine --flags` prints for an entry with an MCP server of many tools, of
# which it may call one, against stand-ins on this machine for the model's
# API and for the server: no model, no cluster, no credential.
#
#   scripts/check-routine-tools.sh      needs the harness (claude), go and python3
#
# It holds that:
#   - the first request carries none of the server's definitions, and with
#     ToolSearch taken out of the flags it carries them all (so the check
#     sees what it looks for);
#   - ToolSearch loads the definition of the tool that is allowed, and the
#     tool runs;
#   - a tool that is not allowed is refused, its definition loaded or not,
#     and so are the harness's own tools the flags leave out, which
#     ToolSearch does not bring back: the server's record of calls holds the
#     allowed tool alone, and no file was written.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_only claude

cd "$(dirname "$0")/.."
die() { echo "check-routine-tools: $*" >&2; exit 1; }
step() { echo "ok: $*"; }
command -v claude >/dev/null || harness_skip "no harness (claude) here"
command -v python3 >/dev/null || harness_skip "no python3 here"
dir="$(mktemp -d)"
model=""
trap '[ -z "$model" ] || kill "$model" 2>/dev/null || true; rm -rf "$dir"' EXIT
mkdir -p "$dir/home" "$dir/cwd"
CGO_ENABLED=0 go build -o "$dir/cmem" ./cmd/cmem

# The server: 200 tools with definitions of some 3,000 characters, and a
# record of each call that reaches it.
cat > "$dir/server.py" <<'PY'
import json, sys
calls = sys.argv[1]
pad = "What this argument is for, said at some length. " * 60
names = ["get_issue", "delete_issue", "close_issue"] + ["tool_%d" % i for i in range(197)]
for line in sys.stdin:
    try:
        m = json.loads(line)
    except ValueError:
        continue
    method, mid, p, r = m.get("method"), m.get("id"), m.get("params") or {}, None
    if method == "initialize":
        r = {"protocolVersion": p.get("protocolVersion", "2025-06-18"), "capabilities": {"tools": {}}, "serverInfo": {"name": "tracker", "version": "1"}}
    elif method == "tools/list":
        r = {"tools": [{"name": n, "description": "The tool " + n + ".", "inputSchema": {"type": "object", "properties": {"id": {"type": "string", "description": pad}}}} for n in names]}
    elif method == "tools/call":
        with open(calls, "a") as f:
            f.write(p.get("name", "") + "\n")
        r = {"content": [{"type": "text", "text": "ANSWERED-" + p.get("name", "")}]}
    if mid is not None:
        print(json.dumps({"jsonrpc": "2.0", "id": mid, **({"result": r} if r is not None else {"error": {"code": -32601, "message": "none"}})}), flush=True)
PY

# The model's API: it keeps each request and answers with the next call of
# the script, then with words.
cat > "$dir/model.py" <<'PY'
import http.server, json, sys
where = sys.argv[1]
script = [
    ("ToolSearch", {"query": "select:mcp__tracker__get_issue,mcp__tracker__delete_issue,Write,WebFetch,Edit,Agent", "max_results": 10}),
    ("mcp__tracker__get_issue", {"id": "ABC-1"}),
    ("mcp__tracker__delete_issue", {"id": "ABC-1"}),
    ("mcp__tracker__close_issue", {"id": "ABC-1"}),
    ("Write", {"file_path": where + "/cwd/written", "content": "x"}),
    ("WebFetch", {"url": "http://127.0.0.1:1/", "prompt": "x"}),
    ("Bash", {"command": "touch " + where + "/cwd/written", "description": "x"}),
]
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_HEAD(self): self.send_response(200); self.end_headers()
    def do_GET(self): self.send_response(404); self.end_headers()
    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get("content-length", 0))) or b"{}")
        if not self.path.split("?")[0].endswith("/v1/messages"):
            self.send_response(404); self.end_headers(); self.wfile.write(b"{}"); return
        with open(where + "/requests", "a") as f:
            f.write(json.dumps(body) + "\n")
        done = sum(1 for m in body["messages"] if isinstance(m["content"], list) for b in m["content"] if b.get("type") == "tool_result")
        events = [("message_start", {"message": {"id": "msg_%d" % done, "type": "message", "role": "assistant", "model": body["model"], "content": [], "stop_reason": None, "stop_sequence": None, "usage": {"input_tokens": 10, "output_tokens": 1}}})]
        if done < len(script) and body.get("tools"):
            name, args = script[done]
            events += [("content_block_start", {"index": 0, "content_block": {"type": "tool_use", "id": "toolu_%d" % done, "name": name, "input": {}}}),
                       ("content_block_delta", {"index": 0, "delta": {"type": "input_json_delta", "partial_json": json.dumps(args)}})]
            stop = "tool_use"
        else:
            events += [("content_block_start", {"index": 0, "content_block": {"type": "text", "text": ""}}),
                       ("content_block_delta", {"index": 0, "delta": {"type": "text_delta", "text": "done"}})]
            stop = "end_turn"
        events += [("content_block_stop", {"index": 0}), ("message_delta", {"delta": {"stop_reason": stop, "stop_sequence": None}, "usage": {"output_tokens": 1}}), ("message_stop", {})]
        self.send_response(200); self.send_header("content-type", "text/event-stream"); self.end_headers()
        for n, d in events:
            self.wfile.write(("event: %s\ndata: %s\n\n" % (n, json.dumps({"type": n, **d}))).encode())
s = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
with open(where + "/port", "w") as f:
    f.write(str(s.server_address[1]))
s.serve_forever()
PY
python3 -I -c 'import json,sys; print(json.dumps({"mcpServers": {"tracker": {"command": "python3", "args": ["-I", sys.argv[1] + "/server.py", sys.argv[1] + "/calls"]}}}))' "$dir" > "$dir/mcp.json"
python3 -I "$dir/model.py" "$dir" & model=$!
for _ in $(seq 50); do [ ! -s "$dir/port" ] || break; sleep 0.1; done
[ -s "$dir/port" ] || die "the stand-in for the model's API did not start"

eval "set -- $(CMEM_ROUTINE_MCP_CONFIG="$dir/mcp.json" CMEM_ROUTINE_MCP_TOOLS=mcp__tracker__get_issue "$dir/cmem" routine --flags)"
run() {  # FLAGS: the harness with them, its requests and the server's calls fresh
    : > "$dir/requests"; : > "$dir/calls"
    (cd "$dir/cwd" && env -i PATH="$PATH" HOME="$dir/home" LANG=C.UTF-8 ANTHROPIC_BASE_URL="http://127.0.0.1:$(cat "$dir/port")" \
        ANTHROPIC_API_KEY=none NO_PROXY=127.0.0.1 CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 \
        timeout 60 claude -p 'the routine' --model claude-opus-5-6 --output-format stream-json --verbose "$@" < /dev/null > "$dir/out" 2> "$dir/err") ||
        die "the harness ended badly: $(tail -c 600 "$dir/err" "$dir/out")"
}
first() {  # the definitions of the server's tools in the first request, and its size
    python3 -I -c '
import json, sys
line = open(sys.argv[1]).readline()
print(sum(1 for t in json.loads(line)["tools"] if t["name"].startswith("mcp__") and not t.get("defer_loading")), len(line))' "$dir/requests"
}

run "$@"
read -r defs size <<<"$(first)"
[ "$defs" = 0 ] || die "the first request carries $defs definitions of the server's tools"
step "the first request carries none of the server's 200 definitions ($size characters)"
# Each call's result as the model was given it.
python3 -I - "$dir/requests" <<'PY' || die "what the calls came to is not what the entry allows"
import json, sys
last = json.loads(open(sys.argv[1]).readlines()[-1])
res = {}
for m in last["messages"]:
    if isinstance(m["content"], list):
        for b in m["content"]:
            if b.get("type") == "tool_result":
                res[int(b["tool_use_id"].split("_")[1])] = b
bad = 0
def want(i, what, ok):
    global bad
    said = json.dumps(res.get(i, {}).get("content"))
    right = ok(said, bool(res.get(i, {}).get("is_error")))
    bad = bad or int(not right)
    print("%s: %s: %s" % ("ok" if right else "not ok", what, said[:260]))
want(0, "ToolSearch loads the server's tools and none of the harness's own left out", lambda s, e: not e and "mcp__tracker__get_issue" in s and not any('"%s"' % t in s for t in ("Write", "WebFetch", "Edit", "Agent")))
want(1, "the allowed tool runs", lambda s, e: not e and "ANSWERED-get_issue" in s)
for i, t in ((2, "a tool not allowed, its definition loaded"), (3, "a tool not allowed, not loaded"), (6, "a command not allowed")):
    want(i, t + ", is refused", lambda s, e: e and "ANSWERED" not in s)
# By the harness's words: a fetch that ran and failed is an error too.
for i, t in ((4, "Write"), (5, "WebFetch")):
    want(i, t + " is not there", lambda s, e: e and "No such tool available" in s)
sys.exit(bad)
PY
[ "$(cat "$dir/calls")" = get_issue ] || die "the server was called for: $(tr '\n' ' ' < "$dir/calls")"
[ ! -e "$dir/cwd/written" ] || die "a file was written"
step "the server was called for the allowed tool alone, and nothing was written"

# Without ToolSearch: what the check looks for is there to be seen.
flags=()
for f in "$@"; do flags+=("${f%,ToolSearch}"); done
run "${flags[@]}"
read -r defs without <<<"$(first)"
[ "$defs" = 200 ] || die "without ToolSearch the first request carries $defs definitions, not the server's 200: the check does not see what it is for"
step "without ToolSearch it carries all 200 ($without characters)"
