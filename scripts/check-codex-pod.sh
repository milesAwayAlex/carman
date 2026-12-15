#!/usr/bin/env bash
# M8: the pod's side of Codex's credential (deploy/agent/codex-check, ADR
# 0148, decision 2) against a stand-in for the egress proxy and the plan's
# host, with a made-up codex, no cluster and no sign-in: the alarm passes
# where the pod holds no credential, the proxy answers as egress.codex makes
# it, and a turn is answered; and it fails, saying why, where the pod has a
# key, the proxy holds no sign-in, an answer names whose plan it is (the
# person's address, an account's id, the plan's kind), a path that is to be
# refused is answered, the turn is not answered, or Codex changed its
# sign-in.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_only codex

cd "$(dirname "$0")/.."
die() { echo "check-codex-pod: $*" >&2; exit 1; }
dir="$(mktemp -d)"
server=""
trap '[ -z "$server" ] || kill "$server" 2>/dev/null || true; rm -rf "$dir"' EXIT
mkdir -p "$dir/bin"

# The stand-in: what egress.codex has the proxy answer, unless told
# otherwise (PUT: the case, which the next requests are answered by).
cat > "$dir/host.py" <<'PY'
import http.server, json, sys
case = {"name": "good"}
def answer(h, status, body, headers=()):
    b = body if isinstance(body, bytes) else json.dumps(body).encode()
    h.send_response(status)
    for k, v in headers:
        h.send_header(k, v)
    h.send_header("Content-Length", str(len(b)))
    h.end_headers()
    h.wfile.write(b)
# The proxy's refusal: its meter's, as Codex takes a final one (ADR 0148, decision 3).
def refusal(why):
    return {"error": {"type": "inference_hook_denied", "code": "inference_hook_denied", "message": "the egress proxy refuses this call to the model: " + why}}
refused = refusal("GET /backend-api/x is not a request of the plan's it passes")
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_PUT(self):
        case["name"] = self.rfile.read(int(self.headers["Content-Length"])).decode()
        answer(self, 200, {})
    def do_GET(self):
        c, path = case["name"], self.path.split("?")[0]
        if self.headers.get("Authorization") != "Bearer held-by-the-egress-proxy":
            return answer(self, 400, {"error": "the pod did not send the placeholder"})
        if c == "no-plain-paths" and path.startswith("/backend-api/codex/models/"):
            # A proxy that matches paths as sent: the host reads it as the usage.
            return answer(self, 200, {"user_id": "user-x__acct", "plan_type": "team"})
        if path == "/backend-api/codex/models":
            if c == "no-sign-in":
                return answer(self, 401, {"detail": "Could not parse your authentication token"})
            extra = [("x-codex-plan-type", "team")] if c == "plan-header" else []
            models = {"models": [{"slug": "m-1", "available_in_plans": ["plus", "team"], "base_instructions": "mail someone@example.com"}]}
            if c == "models-name":
                models["account_id"] = "3a673081-e3ea-4168-b23f-00af3c4d0e2b"
            if c == "models-camel":
                models["models"][0]["accountId"] = "3a673081-e3ea-4168-b23f-00af3c4d0e2b"
            return answer(self, 200, models, extra)
        if path == "/backend-api/wham/settings/user":
            if c == "settings-pass":
                return answer(self, 200, {"user_id": "user-x__acct", "git_diff_mode": "unified"})
            if c == "settings-other":
                return answer(self, 200, {"git_diff_mode": "unified"})
            return answer(self, 200, b"{}")
        if path == "/backend-api/wham/usage" and c == "usage-pass":
            return answer(self, 200, {"user_id": "user-x__acct", "plan_type": "team"})
        if path == "/backend-api/me" and c == "me-mail":
            return answer(self, 403, refusal("person@example.com"))
        if path == "/backend-api/me" and c == "host-refuses":
            # Refused, but by the host, not the proxy: it reached the host.
            return answer(self, 403, {"detail": "the egress proxy is not this"})
        return answer(self, 403, refused)
def other(self):
    n = int(self.headers.get("Content-Length") or 0)
    if n:
        self.rfile.read(n)
    if case["name"] == "any-method" and self.path == "/backend-api/codex/models":
        return answer(self, 200, {"models": []})
    answer(self, 403, refused)
H.do_POST = H.do_DELETE = other
srv = http.server.HTTPServer(("127.0.0.1", 0), H)
print(srv.server_address[1], flush=True)
srv.serve_forever()
PY
python3 -I "$dir/host.py" > "$dir/port" &
server=$!
for _ in $(seq 50); do [ -s "$dir/port" ] && break; sleep 0.1; done
port="$(cat "$dir/port")"
[ -n "$port" ] || die "the stand-in did not start"

# A made-up codex: says its version, and a turn whose case its environment
# names (CODEX_FAKE: good, failed, wrong-answer, rewrites-sign-in).
cat > "$dir/bin/codex" <<'SH'
#!/bin/sh
[ "$1" = --version ] && { echo "codex-cli 9.9.9"; exit 0; }
[ "$1" = exec ] || exit 2
last=""
while [ $# -gt 0 ]; do [ "$1" = -o ] && { last="$2"; shift; }; shift; done
echo '{"type":"thread.started","thread_id":"t-1"}'
echo '{"type":"turn.started"}'
case "${CODEX_FAKE:-good}" in
    failed) echo '{"type":"turn.failed","error":{"message":"refused"}}'; exit 1 ;;
    failed-naming)
        echo 'error: usage limit for {"email":"person@example.com","plan_type":"team","user_id":"user-x__acct"}' >&2
        echo '{"type":"turn.failed","error":{"message":"limit for person@example.com, plan_type: team"}}'; exit 1 ;;
    rewrites-sign-in) printf '{"tokens": {"access_token": "real", "refresh_token": "real"}}' > "$CODEX_HOME/auth.json" ;;
esac
[ "${CODEX_FAKE:-good}" = wrong-answer ] && printf 'look' > "$last" || printf 'ok' > "$last"
echo '{"type":"turn.completed","usage":{"input_tokens":120,"cached_input_tokens":100,"output_tokens":7}}'
SH
chmod +x "$dir/bin/codex"

set_case() { python3 -I -c 'import sys, urllib.request; urllib.request.urlopen(urllib.request.Request("http://127.0.0.1:%s/" % sys.argv[1], data=sys.argv[2].encode(), method="PUT"))' "$port" "$1"; }
unset OPENAI_API_KEY CODEX_API_KEY CODEX_ACCESS_TOKEN
check() {  # [VAR=VALUE...] [-- ARGS]: the check, as an agent's pod runs it, against the stand-in
    local vars=()
    while [ $# -gt 0 ] && [ "$1" != -- ]; do vars+=("$1"); shift; done
    [ $# -eq 0 ] || shift
    env PATH="$PWD/deploy/agent:$PATH" CODEX_CHECK_DIR="$dir/check" CODEX_CHECK_CODEX="$dir/bin/codex" \
        CODEX_CHECK_BASE="http://127.0.0.1:$port" CODEX_PLACEHOLDER=deploy/agent/codex-placeholder.json ${vars[@]+"${vars[@]}"} \
        bash deploy/agent/codex-check "$@" 2>&1
}
fails() {  # CASE WORDS [VAR=VALUE...]: the check fails, saying WORDS
    local name="$1" words="$2" out
    shift 2
    set_case "$name"
    if out="$(check "$@")"; then die "the check passed with $name: $out"; fi
    grep -qF -- "codex-check: failed: " <<<"$(tail -1 <<<"$out")" || die "with $name, the check did not end saying it failed: $out"
    grep -qF -- "$words" <<<"$out" || die "with $name, the check did not say \"$words\": $out"
    ! grep -q 'person@example.com\|3a673081\|user-x__acct' <<<"$out" || die "with $name, the check repeats what it found: $out"
}

# All of it, as the stand-in answers it: no credential, the proxy's answers, the turn.
set_case good
out="$(check)" || die "the check failed where everything is as it should be: $out"
[ "$(tail -1 <<<"$out")" = "codex-check: ok: the proxy holds the sign-in, the pod holds none and learns no account from the plan's host, and a turn is answered" ] ||
    die "the check did not end with its ok: $out"
grep -q "usage cached_input_tokens=100 input_tokens=120 output_tokens=7" <<<"$out" || die "the check does not say what the turn used: $out"
grep -q "the proxy refuses /backend-api/wham/usage, /backend-api/wham/accounts/check, /backend-api/me, /backend-api/codex/models/../../wham/usage" <<<"$out" || die "the check does not say what was refused: $out"
out="$(check -- --no-turn)" || die "--no-turn failed: $out"
[ "$(tail -1 <<<"$out")" = "codex-check: ok: all but the turn (--no-turn)" ] || die "--no-turn ran the turn, or did not say so: $out"

fails good "the pod has OPENAI_API_KEY in its environment" OPENAI_API_KEY=sk-x
fails no-sign-in "the proxy holds no sign-in"
fails plan-header "says the plan's kind"
fails models-name "names whose plan it is: \$.account_id"
fails settings-pass "the answer to the account's settings names whose plan it is: \$.user_id"
fails settings-other "the account's settings are not the proxy's own answer"
fails usage-pass "the answer to /backend-api/wham/usage names whose plan it is"
fails me-mail "has an address of mail in it"
fails no-plain-paths "names whose plan it is"
fails any-method "POST /backend-api/codex/models was answered 200, not refused by the proxy"
fails host-refuses "GET /backend-api/me was answered 403, not refused by the proxy"
fails good "the plan's host could not be asked GET /backend-api/codex/models through the proxy" CODEX_CHECK_BASE=http://127.0.0.1:9
fails good "the turn was not answered" CODEX_FAKE=failed
fails models-camel "names whose plan it is: \$.models[0].accountId"
# What Codex says of a failed turn is printed without the account's words.
fails good "the turn was not answered" CODEX_FAKE=failed-naming
! grep -q '"team"\|plan_type: team' <<<"$(set_case good; check CODEX_FAKE=failed-naming)" || die "a failed turn's words say the plan"
fails good "not the word asked for" CODEX_FAKE=wrong-answer
fails good "no longer the placeholder" CODEX_FAKE=rewrites-sign-in
echo "ok: the pod's side of Codex's credential: the alarm passes with no credential in the pod and the proxy's answers, and fails, saying why, on each thing it is there to catch"
