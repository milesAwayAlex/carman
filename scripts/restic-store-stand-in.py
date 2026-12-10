"""A stand-in for a restic repository's store, for a trial: restic's REST
protocol (version 2) over a directory, as restic's own rest-server serves
it, with nothing else. For trials and checks only: no authentication, no
TLS, whole files in memory.

    python3 scripts/restic-store-stand-in.py DIR [PORT]

restic reaches it as rest:http://HOST:PORT/. With STORE_CONNECTIONS_LOG
set, each connection's opening and closing is a line of that file
("open PORT HOW-MANY-OPEN", "close PORT HOW-MANY-OPEN REQUESTS-IT-CARRIED"),
for a check of how many a client opens, and keeps alive. With STORE_HANG
set to a type (data, index, ...), the first request for a file of that
type is never answered: its connection is held open, sent nothing, until
the client closes it (as a connection stuck on its way to the store is),
and a line "held TYPE" is added to STORE_CONNECTIONS_LOG. With STORE_DELAY
set to seconds, each request is answered that much later, as a store far
away or behind a slow forwarder answers, to time what a client does.
"""
import http.server
import json
import os
import re
import sys
import threading
import time

root = sys.argv[1]
port = int(sys.argv[2]) if len(sys.argv) > 2 else 8000
connections_log = os.environ.get("STORE_CONNECTIONS_LOG")
connections = {"open": 0}
connections_lock = threading.Lock()
hang = {"type": os.environ.get("STORE_HANG", "")}
delay = float(os.environ.get("STORE_DELAY", "0") or 0)


def connection(what, peer, requests=None):
    if not connections_log:
        return
    with connections_lock:
        if what.startswith("held"):
            with open(connections_log, "a") as f:
                f.write(what + "\n")
            return
        connections["open"] += 1 if what == "open" else -1
        with open(connections_log, "a") as f:
            f.write("%s %s %d%s\n" % (what, peer[1], connections["open"], "" if requests is None else " %d" % requests))
TYPES = ("data", "keys", "locks", "snapshots", "index")


class Store(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def setup(self):
        super().setup()
        self.requests = 0
        connection("open", self.client_address)

    def handle_one_request(self):
        line = self.rfile.peek(256)[:256].split(b"\r\n")[0].split()
        if len(line) >= 2 and hang["type"]:
            parts = [p for p in line[1].decode(errors="replace").split("?")[0].split("/") if p]
            with connections_lock:
                held = len(parts) == 2 and parts[0] == hang["type"]
                if held:
                    hang["type"] = ""
            if held:
                connection("held " + parts[0], ("", ""))
                while self.rfile.read1(65536):
                    pass
                self.close_connection = True
                return
        if delay and line:
            time.sleep(delay)
        super().handle_one_request()
        if getattr(self, "command", None):
            self.requests += 1
            self.command = None

    def finish(self):
        try:
            super().finish()
        finally:
            connection("close", self.client_address, self.requests)

    def target(self):
        """The file a path names, or the type a listing names."""
        parts = [p for p in self.path.split("?")[0].split("/") if p]
        if parts == ["config"]:
            return os.path.join(root, "config"), None
        if len(parts) == 1 and parts[0] in TYPES:
            return None, parts[0]
        if len(parts) == 2 and parts[0] in TYPES and re.fullmatch(r"[0-9a-f]{1,64}", parts[1]):
            return os.path.join(root, parts[0], parts[1]), None
        return False, None

    def reply(self, code, body=b"", ctype="application/octet-stream", headers=None):
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(body)))
        for k, v in (headers or {}).items():
            self.send_header(k, v)
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(body)

    def body(self):
        if self.headers.get("Transfer-Encoding", "").lower() == "chunked":
            out = b""
            while True:
                size = int(self.rfile.readline().split(b";")[0], 16)
                if size == 0:
                    self.rfile.readline()
                    return out
                out += self.rfile.read(size)
                self.rfile.readline()
        return self.rfile.read(int(self.headers.get("Content-Length", 0)))

    def do_HEAD(self):
        self.do_GET()

    def do_GET(self):
        f, kind = self.target()
        if f is False:
            return self.reply(404)
        if kind:
            d = os.path.join(root, kind)
            names = sorted(n for n in os.listdir(d) if not n.endswith(".tmp")) if os.path.isdir(d) else []
            listing = [{"name": n, "size": os.path.getsize(os.path.join(d, n))} for n in names]
            return self.reply(200, json.dumps(listing).encode(), "application/vnd.x.restic.rest.v2")
        if not os.path.isfile(f):
            return self.reply(404)
        with open(f, "rb") as fh:
            data = fh.read()
        r = re.fullmatch(r"bytes=(\d+)-(\d*)", self.headers.get("Range", ""))
        if r:
            a = int(r.group(1))
            b = min(int(r.group(2)) if r.group(2) else len(data) - 1, len(data) - 1)
            return self.reply(206, data[a:b + 1], headers={"Content-Range": "bytes %d-%d/%d" % (a, b, len(data))})
        self.reply(200, data)

    def do_POST(self):
        if self.path.split("?")[0].strip("/") == "" and "create=true" in self.path:
            self.body()
            for t in TYPES:
                os.makedirs(os.path.join(root, t), exist_ok=True)
            return self.reply(200)
        f, _ = self.target()
        if not f:
            return self.reply(404 if f is False else 405)
        data = self.body()
        if os.path.exists(f):
            return self.reply(403)
        os.makedirs(os.path.dirname(f), exist_ok=True)
        with open(f + ".tmp", "wb") as fh:
            fh.write(data)
        os.rename(f + ".tmp", f)
        self.reply(200)

    def do_DELETE(self):
        f, _ = self.target()
        if not f:
            return self.reply(404)
        try:
            os.remove(f)
        except FileNotFoundError:
            return self.reply(404)
        self.reply(200)


http.server.ThreadingHTTPServer(("", port), Store).serve_forever()
