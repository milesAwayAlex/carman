"""A code host's releases, as its API serves them, for a trial of the tool
cache (ADR new-tool-cache) and its check in scripts/test.sh.

Each directory of ROOT is a release named by its tag, and its files are
the release's assets. A file .published in it holds the time it was
published (RFC 3339); without one, the directory's own time. Any
OWNER/REPO is answered from the same ROOT. Asset addresses are on the
host the request named, as the real API's are, and an asset is sent only
to a request that asks for application/octet-stream.

    python3 -I scripts/release-stand-in.py ROOT PORT
"""

import datetime
import http.server
import json
import os
import sys

ROOT, PORT = sys.argv[1], int(sys.argv[2])


def release(base, tag):
    d = os.path.join(ROOT, tag)
    try:
        with open(os.path.join(d, ".published")) as f:
            published = f.read().strip()
    except FileNotFoundError:
        published = datetime.datetime.fromtimestamp(os.stat(d).st_mtime, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    assets = [{"name": n, "url": f"{base}/assets/{tag}/{n}"} for n in sorted(os.listdir(d)) if not n.startswith(".")]
    return {"tag_name": tag, "draft": False, "prerelease": False, "published_at": published, "assets": assets}


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        path = self.path.split("?", 1)[0]
        parts = path.strip("/").split("/")
        if len(parts) < 4 or parts[0] != "repos" or parts[3] != "releases":
            return self.send_error(404)
        base = f"http://{self.headers.get('Host')}/repos/{parts[1]}/{parts[2]}/releases"
        tags = sorted((t for t in os.listdir(ROOT) if os.path.isdir(os.path.join(ROOT, t))),
                      key=lambda t: os.stat(os.path.join(ROOT, t)).st_mtime, reverse=True)
        rest = parts[4:]
        if not rest:
            return self.json([release(base, t) for t in tags])
        if rest[0] == "tags" and len(rest) == 2 and rest[1] in tags:
            return self.json(release(base, rest[1]))
        if rest[0] == "assets" and len(rest) == 3 and rest[1] in tags and not rest[2].startswith("."):
            if self.headers.get("Accept") != "application/octet-stream":
                return self.send_error(415, "ask for application/octet-stream")
            f = os.path.join(ROOT, rest[1], rest[2])
            if os.path.isfile(f):
                with open(f, "rb") as fh:
                    body = fh.read()
                self.send_response(200)
                self.send_header("Content-Type", "application/octet-stream")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)
                return
        self.send_error(404)

    def json(self, v):
        body = json.dumps(v).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


http.server.ThreadingHTTPServer(("", PORT), Handler).serve_forever()
