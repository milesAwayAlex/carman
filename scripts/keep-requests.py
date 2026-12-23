#!/usr/bin/env python3
# A door in front of a stand-in that keeps what is sent through it (ADR
# 0148): scripts/test.sh asks the pinned Codex for its tools through it.
#
#   keep-requests.py PORT UPSTREAM-PORT FILE
#
# Each request is passed on to 127.0.0.1:UPSTREAM-PORT and written to FILE
# as a line of JSON (method, path, body), as `dispatcher harness
# codex-tools` reads them.
import http.client, http.server, json, sys

port, up, keep = int(sys.argv[1]), int(sys.argv[2]), sys.argv[3]


class Door(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"  # what a WebSocket is asked over: refused by the stand-in, not by the door

    def _go(self):
        body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        with open(keep, "a") as f:
            f.write(json.dumps({"method": self.command, "path": self.path, "body": body.decode("utf-8", "replace")}) + "\n")
        c = http.client.HTTPConnection("127.0.0.1", up, timeout=60)
        headers = {k: v for k, v in self.headers.items() if k.lower() not in ("host", "content-length", "accept-encoding")}
        c.request(self.command, self.path, body=body or None, headers=headers)
        r = c.getresponse()
        data = r.read()
        self.send_response(r.status)
        for k, v in r.getheaders():
            if k.lower() not in ("transfer-encoding", "content-length", "connection"):
                self.send_header(k, v)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    do_GET = do_POST = _go

    def log_message(self, *a):
        pass


http.server.ThreadingHTTPServer(("127.0.0.1", port), Door).serve_forever()
