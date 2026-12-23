#!/usr/bin/env bash
# M8: Codex's renewal beside the egress proxy (deploy/agent/codex-credential,
# ADR 0147, ADR 0148) against a stand-in for the sign-in service, with no
# cluster and no sign-in: it takes a sign-in from the secret's file once,
# hands on the token and the account's id, renews when little time is left
# and when asked, keeps the refresh token that comes back, and says what a
# refusal was without repeating a token or offering the refused one again
# unless a person asks; it takes a sign-in from the secret only when it is
# newer than the one kept, and keeps the one it replaces aside; as shipped it
# renews two days before the token runs out. Its part `refusal`: a refused
# renewal is told to the owner once, with the time left and no secret, by
# the token for the renewals alone (ADR 0153). Its part `meter`: the
# meter's ask, the plan's host having refused the token (ADR
# 0155), renews once at once whatever time is left,
# at most once in the bound, and never offers a refused refresh token again;
# a refusal at that ask is told once, by the renewal's own alarm.
#
# It reaches nothing of the installation it is run beside: harness.sh
# clears the environment that names it (scripts/clean-env.sh), and the
# dispatcher's client every renewal here may call is a stand-in, first on
# PATH from the start, that writes down what it was asked. (Run by hand in
# an agent's pod before both, its refusals were told to the owner as the
# real sign-in's, 2026-12-15.)
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_only codex

cd "$(dirname "$0")/.."
die() { echo "check-codex-credential: $*" >&2; exit 1; }
dir="$(mktemp -d)"
server=""
trap '[ -z "$server" ] || kill "$server" 2>/dev/null || true; rm -rf "$dir"' EXIT
mkdir -p "$dir/bin" "$dir/seed"
# The dispatcher's client, a stand-in: what a renewal tells is written
# down (with the token it was told with), never sent.
cat > "$dir/bin/dispatcher" <<SH
#!/bin/sh
echo try >> "$dir/emit-tries"
[ ! -e "$dir/dispatcher-down" ] || { echo "dispatcher: connection refused" >&2; exit 1; }
python3 -I -c 'import json, os, sys; print(json.dumps(sys.argv[1:] + ["token=" + os.environ.get("DISPATCHER_TOKEN", "")]))' "\$@" >> "$dir/emitted"
SH
chmod +x "$dir/bin/dispatcher"
# renew-credential's --write, kept: what the proxy would be handed.
printf '#!/bin/sh\n[ "$1" = --write ] && printf "%%s" "$3" > "%s/written.$2"\n' "$dir" > "$dir/bin/renew-credential"
chmod +x "$dir/bin/renew-credential"

# The stand-in: a refresh token is good once; each answer gives the next.
cat > "$dir/service.py" <<'PY'
import base64, http.server, json, sys, time
def jwt(claims):
    part = lambda d: base64.urlsafe_b64encode(json.dumps(d).encode()).rstrip(b"=").decode()
    return ".".join([part({"alg": "none"}), part(claims), "sig"])
state = {"good": "refresh-0", "n": 0, "asked": [], "next": None}
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        body = json.dumps(state).encode()
        self.send_response(200); self.end_headers(); self.wfile.write(body)
    def do_PUT(self):
        # The next answer, once: a status and a body, for a service that is busy or says odd things.
        state["next"] = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        self.send_response(200); self.end_headers()
    def do_POST(self):
        asked = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        if state["next"]:
            status, body = state["next"]; state["next"] = None
            state["asked"].append({})
            self.send_response(status); self.end_headers(); self.wfile.write(json.dumps(body).encode()); return
        state["asked"].append({k: v for k, v in asked.items() if k != "refresh_token"})
        if asked.get("refresh_token") != state["good"]:
            body = json.dumps({"error": {"code": "refresh_token_reused", "message": "was " + str(asked.get("refresh_token"))}}).encode()
            self.send_response(401); self.end_headers(); self.wfile.write(body); return
        state["n"] += 1; state["good"] = "refresh-%d" % state["n"]
        body = json.dumps({"access_token": jwt({"exp": int(time.time()) + 3600, "iat": int(time.time()) - 7200, "n": state["n"]}), "refresh_token": state["good"]}).encode()
        self.send_response(200); self.end_headers(); self.wfile.write(body)
srv = http.server.HTTPServer(("127.0.0.1", 0), H)
print(srv.server_address[1], flush=True)
srv.serve_forever()
PY
python3 -I "$dir/service.py" > "$dir/port" &
server=$!
for _ in $(seq 50); do [ -s "$dir/port" ] && break; sleep 0.1; done
port="$(cat "$dir/port")"
[ -n "$port" ] || die "the stand-in did not start"

seed() {  # SECONDS-LEFT REFRESH-TOKEN [ISSUED-IN-SECONDS]
    python3 -I -c '
import base64, json, sys, time
part = lambda d: base64.urlsafe_b64encode(json.dumps(d).encode()).rstrip(b"=").decode()
jwt = lambda c: ".".join([part({"alg": "none"}), part(c), "sig"])
print(json.dumps({"auth_mode": "chatgpt", "tokens": {"id_token": jwt({"https://api.openai.com/auth": {"chatgpt_account_id": "acct-1", "chatgpt_plan_type": "plus"}}),
    "access_token": jwt({"exp": int(time.time()) + int(sys.argv[1]), "iat": int(time.time()) + int(sys.argv[3]), "n": 0, "https://api.openai.com/auth": {"chatgpt_plan_type": "plus"}}), "refresh_token": sys.argv[2]}}))' "$1" "$2" "${3:-0}" > "$dir/seed/auth.json"
}
run() { PATH="$dir/bin:$PATH" CODEX_METER_ASK="$dir/ask/refresh" CODEX_METER_ASK_EVERY=1800 CODEX_STORE="$dir/store" CODEX_SEED="$dir/seed/auth.json" CODEX_ACCOUNT_KEY=codex-account CODEX_ACCOUNT_NAME=team-a CODEX_RENEW_MARGIN="${MARGIN:-600}" CODEX_REFRESH_URL="${URL:-http://127.0.0.1:$port/oauth/token}" python3 -I deploy/agent/codex-credential "$@"; }
n_of() { python3 -I -c 'import base64, json, sys; p = sys.argv[1].split(".")[1]; print(json.loads(base64.urlsafe_b64decode(p + "=" * (-len(p) % 4)))["n"])' "${1#Bearer }"; }
next_answer() { python3 -I -c 'import sys, urllib.request; urllib.request.urlopen(urllib.request.Request("http://127.0.0.1:%s/" % sys.argv[1], data=sys.argv[2].encode(), method="PUT"))' "$port" "$1"; }
asked() { python3 -I -c 'import json, sys, urllib.request; print(len(json.load(urllib.request.urlopen("http://127.0.0.1:%s/" % sys.argv[1]))["asked"]))' "$port"; }

out="$(run token 2>&1)" && die "a token came with no sign-in: $out"
grep -q "not signed in yet" <<<"$out" || die "with no sign-in it said: $out"
[ "$(run status)" = "not signed in" ] || die "status with no sign-in: $(run status)"

# A sign-in with an hour left: handed on as it is, the account's id written, nothing renewed.
seed 3600 refresh-0
value="$(run token)"
[ "${value#Bearer }" != "$value" ] && [ "$(n_of "$value")" = 0 ] || die "the sign-in's own token was not handed on"
[ "$(cat "$dir/written.codex-account")" = acct-1 ] || die "the account's id was not handed to the proxy"
# The proxy's pod made again has lost its file for the id: it is handed over each time.
rm "$dir/written.codex-account"; run token >/dev/null
[ "$(cat "$dir/written.codex-account" 2>/dev/null)" = acct-1 ] || die "the account's id was not handed to a proxy made again"
[ "$(asked)" = 0 ] || die "a token with an hour left was renewed"
status="$(run status)"
grep -q '"plan": "plus"' <<<"$status" && grep -q '"refreshes": 0' <<<"$status" && grep -q '"account": "team-a"' <<<"$status" && ! grep -q 'acct-1' <<<"$status" && ! grep -q "refresh-0\|eyJ" <<<"$status" || die "status says a secret or not the plan: $status"

# Asked to renew while the service is busy, or its edge refuses: said, with
# nothing of the answer but a plain code; the sign-in is not given up, and
# the ask stands until a renewal gets through.
run refresh >/dev/null
next_answer '[503, {"error": "invalid_grant: refresh-0 is busy"}]'
out="$(run token 2>&1)" && die "a renewal the service did not answer handed on a token"
grep -q "not answered: status 503" <<<"$out" && ! grep -q "refresh-0\|busy" <<<"$out" || die "a busy service was said as: $out"
grep -q '"failed": ""' <<<"$(run status)" || die "a busy service ended the sign-in: $(run status)"
# The next token renews once, and the new refresh token is kept.
[ "$(n_of "$(run token)")" = 1 ] && [ "$(asked)" = 2 ] || die "asked to renew, it did not renew when the service answered"
[ "$(n_of "$(run token)")" = 1 ] && [ "$(asked)" = 2 ] || die "it renewed again with an hour left"
grep -q '"refresh_token": "refresh-1"' "$dir/store/auth.json" || die "the refresh token that came back was not kept"
grep -q '"last_refresh"' "$dir/store/auth.json" || die "the kept file does not say when it was renewed, as Codex's own does"
grep -q '"refreshes": 1' <<<"$(run status)" && grep -q '"rotated": true' <<<"$(run status)" || die "status does not say the renewal: $(run status)"
# The secret's file is as it was: it is not taken again, though its refresh token is spent.
[ "$(n_of "$(run token)")" = 1 ] || die "the spent sign-in was taken from the secret again"

# Little time left: renewed without being asked, with the kept refresh token.
python3 -I -c '
import base64, json, sys, time
part = lambda d: base64.urlsafe_b64encode(json.dumps(d).encode()).rstrip(b"=").decode()
a = json.load(open(sys.argv[1])); a["tokens"]["access_token"] = ".".join([part({"alg": "none"}), part({"exp": int(time.time()) + 60, "n": 1}), "sig"])
json.dump(a, open(sys.argv[1], "w"))' "$dir/store/auth.json"
[ "$(n_of "$(run token)")" = 2 ] && [ "$(asked)" = 3 ] || die "a token with a minute left was not renewed"

# A secret written again or from an older copy (different bytes, issued no
# later than what is kept) is not taken: the live refresh token stays.
seed 60 refresh-old -100000
out="$(run token 2>&1)"
grep -q "not newer than the one kept" <<<"$out" && [ "$(n_of "$(tail -1 <<<"$out")")" = 2 ] || die "an older sign-in in the secret replaced the kept one: $out"
grep -q '"refresh_token": "refresh-2"' "$dir/store/auth.json" || die "the kept refresh token was put aside for an older one"
# A new sign-in in the secret replaces the kept one, which is kept aside;
# one whose refresh token the service refuses says so, with the code and no
# token, and hands on nothing. (the new sign-in's own token has n 0 again)
seed 60 refresh-stale -1000
out="$(run token 2>&1)" && die "a refused renewal handed on a token"
grep -q "status 401 refresh_token_reused" <<<"$out" || die "a refused renewal said: $out"
! grep -q "refresh-stale" <<<"$out" || die "the refusal repeats the refresh token: $out"
# Refused once, the refresh token is not offered again; the token kept serves while it lasts.
was="$(asked)"
out="$(run token)"
[ "${out#Bearer }" != "$out" ] && [ "$(n_of "$out")" = 0 ] && [ "$(asked)" = "$was" ] || die "a refused refresh token was offered again, or the token kept was not handed on"
grep -q 'status 401 refresh_token_reused' <<<"$(run status)" || die "status does not say the refusal: $(run status)"
ls "$dir/store/" | grepq '^auth.json.replaced-' || die "the sign-in a newer one replaced was not kept aside"
# A person's ask offers the refused token once more, and only once.
run refresh >/dev/null
was="$(asked)"
out="$(run token 2>&1)" && die "a refused renewal asked again handed on a token: $out"
[ "$(asked)" = $((was + 1)) ] || die "asked to renew after a refusal, it did not offer the token once more"
run token >/dev/null 2>&1
[ "$(asked)" = $((was + 1)) ] || die "a refusal after a person's ask was offered again without one"
good() { python3 -I -c 'import json,sys,urllib.request; print(json.load(urllib.request.urlopen("http://127.0.0.1:%s/" % sys.argv[1]))["good"])' "$port"; }
# As shipped, a renewal is two days before a ten-day token runs out: an hour left renews.
rm -rf "$dir/store"; seed 3600 "$(good)" -860400
was="$(asked)"
MARGIN=172800 run token >/dev/null || die "with the shipped margin, a token with an hour left was not handed on"
[ "$(asked)" = $((was + 1)) ] || die "with the shipped margin, a token with an hour left was not renewed"
# A token living less than the margin is renewed with a fifth of its life
# left, not every round: an hour's token with 50 minutes left is not.
rm -rf "$dir/store"; seed 3000 "$(good)" -600
was="$(asked)"
MARGIN=172800 run token >/dev/null && [ "$(asked)" = "$was" ] || die "a short-lived token was renewed with most of its life left"

# A renewal that does not get through is not tried again for a while: the
# kept token serves; once the wait is over it is tried again.
rm -rf "$dir/store"; seed 60 "$(good)" -3540
next_answer '[502, {}]'
was="$(asked)"
out="$(run token 2>&1)" && die "a renewal that did not get through handed on a token: $out"
grep -q "not answered: status 502" <<<"$out" && [ "$(asked)" = $((was + 1)) ] || die "a failed renewal said: $out"
out="$(run token 2>&1)" && [ "$(n_of "$out")" = 0 ] && [ "$(asked)" = $((was + 1)) ] || die "a renewal was tried again at once, or the kept token not handed on: $out"
grep -q '"retry_after": "20' <<<"$(run status)" || die "status does not say when it tries again: $(run status)"
python3 -I -c 'import json, sys; p = sys.argv[1]; s = json.load(open(p)); s["retry_after"] -= 601; json.dump(s, open(p, "w"))' "$dir/store/state.json"
[ "$(n_of "$(run token)")" -ge 1 ] && [ "$(asked)" = $((was + 2)) ] || die "after the wait the renewal was not tried again"

# A secret that is not a sign-in is said once and passed by: the kept sign-in serves.
echo '{"not": "a sign-in"}' > "$dir/seed/auth.json"
out="$(run token 2>&1)" && grep -q "it is not taken" <<<"$out" && [ "${out##*Bearer }" != "$out" ] || die "a bad secret stopped the kept sign-in: $out"
out="$(run token 2>&1)" && ! grep -q "not taken" <<<"$out" || die "a bad secret was said again: $out"

# Only the latest few sign-ins put aside are kept.
for i in 1 2 3 4 5; do touch "$dir/store/auth.json.replaced-2026010${i}T000000Z"; done
seed 3600 "$(good)" 100
run token >/dev/null
[ "$(ls "$dir/store" | grep -c '^auth.json.replaced-')" = 3 ] && ! ls "$dir/store" | grepq 'replaced-20260101' || die "the sign-ins put aside were not trimmed: $(ls "$dir/store")"
# Refusal: a refused renewal is told to the owner through the dispatcher's
# log (a stand-in for its client), once for each kind in a row of
# failures, with when the token runs out and nothing of the token or the
# account: a refusal of the sign-in at once, a failure that is not one only
# once it has kept on; repeated tries, a person's ask and a dispatcher that
# did not take it the first time tell nothing twice.
# Told with the token for the renewals, in the file DISPATCHER_TOKEN_FILE
# names (the egress proxy's pod's, ADR 0153).
printf 'renewal-token\n' > "$dir/renewal-token"
told() { DISPATCHER_URL=http://dispatcher.invalid DISPATCHER_TOKEN_FILE="$dir/renewal-token" run "$@"; }
emitted() { [ -e "$dir/emitted" ] && wc -l < "$dir/emitted" | tr -d ' ' || echo 0; }
tries() { [ -e "$dir/emit-tries" ] && wc -l < "$dir/emit-tries" | tr -d ' ' || echo 0; }
shift_state() {  # KEY SECONDS: a time in the row of failures moved back (since: the row's and each kind's first)
    python3 -I -c 'import json, sys; p = sys.argv[1]; s = json.load(open(p)); r = s["failing"]
r[sys.argv[2]] = r.get(sys.argv[2], 0) - int(sys.argv[3])
for k in r["kinds"].values():
    k["first"] -= int(sys.argv[3]) if sys.argv[2] == "since" else 0
json.dump(s, open(p, "w"))' "$dir/store/state.json" "$1" "$2"
}
# The refusals above, made with no DISPATCHER_URL, told nobody; nor does
# one made with only the agents' shared token at hand (DISPATCHER_TOKEN,
# what an agent's pod has), which the dispatcher would refuse it from.
[ "$(tries)" = 0 ] || die "a renewal with no dispatcher named told one: $(cat "$dir/emitted" 2>/dev/null)"
rm -rf "$dir/store"; seed 300 refresh-gone -3300
out="$(DISPATCHER_URL=http://dispatcher.invalid DISPATCHER_TOKEN=shared-agent-token run token 2>&1)" && die "a refused renewal handed on a token: $out"
[ "$(tries)" = 0 ] || die "a renewal told the dispatcher with the agents' shared token: $(cat "$dir/emitted" 2>/dev/null)"
# That is said, once in the row, not passed over.
grep -q '^log: codex-credential: the owner is not told of the failed renewal: DISPATCHER_URL is set and DISPATCHER_TOKEN_FILE is not' <<<"$out" ||
    die "a renewal with a dispatcher named and no token for the renewals said: $out"
out="$(DISPATCHER_URL=http://dispatcher.invalid DISPATCHER_TOKEN=shared-agent-token run token 2>&1)" || true
! grep -q 'DISPATCHER_TOKEN_FILE is not' <<<"$out" || die "a renewal with no token for the renewals said so twice: $out"
# A token file that is not there: said, and the owner not told.
rm -rf "$dir/store"; seed 300 refresh-gone -3300
out="$(DISPATCHER_URL=http://dispatcher.invalid DISPATCHER_TOKEN_FILE="$dir/no-token" run token 2>&1)" && die "a refused renewal handed on a token: $out"
grep -q "could not be told of the failed renewal (ended): no token for the renewals (FileNotFoundError)" <<<"$out" && [ "$(tries)" = 0 ] ||
    die "a renewal with no token for the renewals was said as: $out"
rm -rf "$dir/store"; seed 300 refresh-gone -3300
was="$(asked)"
out="$(DISPATCHER_TOKEN=shared-agent-token told token 2>&1)" && die "a refused renewal handed on a token: $out"
[ "$(asked)" = $((was + 1)) ] && [ "$(emitted)" = 1 ] || die "a refusal of the sign-in was not told at once: $out"
status="$(told status)"
grep -q '"failed": "20[^"]* status 401 refresh_token_reused"' <<<"$status" && grep -q '"kinds": \["ended"\], "told": \["ended"\]' <<<"$status" ||
    die "the refusal is not recorded: $status"
python3 -I -c '
import json, sys, time
a = json.loads(open(sys.argv[1]).readline())
assert a[:2] == ["emit", "renewal.failed"] and a[-1] == "token=renewal-token", a
f = dict(zip(a[2:-1:2], a[3:-1:2]))
assert f["--source"] == "codex-credential" and f["--subject"] == "codex", f
assert f["--id"].startswith("codex/20") and f["--id"].endswith("/ended"), f["--id"]
d = json.loads(f["--data"])
assert set(d) == {"key", "kind", "said", "since", "expires"}, d
assert d["key"] == "codex" and d["kind"] == "ended" and d["said"] == "status 401 refresh_token_reused", d
left = time.mktime(time.strptime(d["expires"], "%Y-%m-%dT%H:%M:%SZ")) - time.mktime(time.gmtime())
assert 200 < left <= 300, (d["expires"], left)
' "$dir/emitted" || die "the event said: $(cat "$dir/emitted")"
! grep -q 'refresh-gone\|eyJ\|acct-1\|team-a\|plus' "$dir/emitted" || die "the event says a token or the account: $(cat "$dir/emitted")"
# Tried again and again, and asked again by a person: refused once more, told no more.
for _ in 1 2 3; do told token >/dev/null 2>&1 || true; done
told refresh >/dev/null
told token >/dev/null 2>&1 && die "a refused renewal asked again handed on a token"
[ "$(asked)" = $((was + 2)) ] && [ "$(emitted)" = 1 ] || die "a refusal was told more than once, or offered again unasked: $(cat "$dir/emitted")"

# A dispatcher that does not take it: said, asked again after the wait, then told once.
rm -rf "$dir/store" "$dir/emitted" "$dir/emit-tries"; seed 300 refresh-gone -3300; touch "$dir/dispatcher-down"
out="$(told token 2>&1)" && die "a refused renewal handed on a token: $out"
grep -q "could not be told" <<<"$out" && [ "$(emitted)" = 0 ] && [ "$(tries)" = 1 ] || die "a dispatcher that did not take it was said as: $out"
grep -q '"tell_failed": "20[^"]* ended: dispatcher: connection refused"' <<<"$(told status)" || die "status does not say the owner was not told: $(told status)"
told token >/dev/null 2>&1 || true
[ "$(tries)" = 1 ] || die "the dispatcher was asked again at once"
# Where the kept token serves, a tell that fails is said all the same: marked
# for renew-credential's log (checked below), and in status.
shift_state tell_after 601
out="$(told token 2>&1)" || die "the kept token was not handed on while the owner could not be told: $out"
grep -q '^log: codex-credential: the owner could not be told of the failed renewal (ended)' <<<"$out" && [ "$(tries)" = 2 ] ||
    die "a tell that failed where the token serves was said as: $out"
rm "$dir/dispatcher-down"
told token >/dev/null 2>&1 || true
[ "$(tries)" = 2 ] || die "the dispatcher was asked again at once"
shift_state tell_after 601
told token >/dev/null 2>&1 || true
told token >/dev/null 2>&1 || true
[ "$(emitted)" = 1 ] && [ "$(tries)" = 3 ] || die "after the wait it was not told, or told twice: $(tries) tries"
grep -q '"tell_failed": ""' <<<"$(told status)" || die "status still says the owner was not told: $(told status)"

# A 401 that says no more is told at once, as most likely the sign-in (denied).
rm -rf "$dir/store" "$dir/emitted"; seed 300 "$(good)" -3300
next_answer '[401, {}]'
told token >/dev/null 2>&1 && die "a refused renewal handed on a token"
[ "$(emitted)" = 1 ] && grep -q '\\"kind\\": \\"denied\\", \\"said\\": \\"status 401\\"' "$dir/emitted" || die "a 401 with no code was told as: $(cat "$dir/emitted" 2>/dev/null)"

# A service that does not answer: not told while it is young, told once when
# it has kept on, and the row ends with a renewal that gets through.
rm -rf "$dir/store" "$dir/emitted"; seed 500 "$(good)" -3100
next_answer '[503, {}]'
out="$(told token 2>&1)" && die "a renewal the service did not answer handed on a token: $out"
told token >/dev/null || die "the kept token was not handed on while it waits"
[ "$(emitted)" = 0 ] || die "a failure of a moment was told: $(cat "$dir/emitted")"
shift_state since 21601
for _ in 1 2; do told token 2>/dev/null >/dev/null || die "the kept token was not handed on while it waits"; done
[ "$(emitted)" = 1 ] && grep -q '\\"kind\\": \\"unanswered\\", \\"said\\": \\"status 503\\"' "$dir/emitted" || die "a failure that kept on was not told once: $(cat "$dir/emitted" 2>/dev/null)"
# Another kind in the old row is not told at its first time: it has not kept on. Its
# code, shaped as no OAuth code is (a token's shape), is said nowhere.
python3 -I -c 'import json, sys; p = sys.argv[1]; s = json.load(open(p)); s["retry_after"] = 0; json.dump(s, open(p, "w"))' "$dir/store/state.json"
next_answer '[400, {"error": "eyJTokenShaped_Code9"}]'
told token >/dev/null 2>&1 && die "a refused renewal handed on a token"
[ "$(emitted)" = 1 ] || die "a new kind in an old row was told at its first time: $(cat "$dir/emitted")"
! grep -rq 'TokenShaped' "$dir/store/state.json" <(told status) || die "a code shaped as a token was kept"
grep -q '"kinds": \["refused", "unanswered"\]' <<<"$(told status)" || die "the new kind is not in the row: $(told status)"
python3 -I -c 'import json, sys; p = sys.argv[1]; s = json.load(open(p)); s["retry_after"] = 0; json.dump(s, open(p, "w"))' "$dir/store/state.json"
[ "$(n_of "$(told token)")" -ge 1 ] && grep -q '"failing": null' <<<"$(told status)" || die "a renewal that got through did not end the row: $(told status)"
# Half the margin left: a failure is told at once, as a refusal of the renewal.
rm -rf "$dir/store" "$dir/emitted"; seed 200 "$(good)" -3400
next_answer '[403, {"error": "unsupported_country"}]'
told token >/dev/null 2>&1 && die "a refused renewal handed on a token"
[ "$(emitted)" = 1 ] && grep -q '\\"kind\\": \\"refused\\", \\"said\\": \\"status 403 unsupported_country\\"' "$dir/emitted" ||
    die "a failure with half the margin left was not told: $(cat "$dir/emitted" 2>/dev/null)"
# A service not reached, half the margin left: told at once, by the error's name.
rm -rf "$dir/store" "$dir/emitted"; seed 200 "$(good)" -3400
URL=http://127.0.0.1:1/oauth/token told token >/dev/null 2>&1 && die "a renewal that did not get through handed on a token"
[ "$(emitted)" = 1 ] && grep -q '\\"kind\\": \\"unreachable\\", \\"said\\": \\"URLError\\"' "$dir/emitted" ||
    die "a service not reached was told as: $(cat "$dir/emitted" 2>/dev/null)"
# renew-credential logs, beside a value, the lines a command marks `log: `, once
# while they are the same, and none of its other words; on a failure, all it said.
command -v jq >/dev/null || die "jq is needed (renew-credential writes the proxy's file with it)"
mkdir -p "$dir/renewed"
sed "s#/tmp/#$dir/#g; s#/renewed/#$dir/renewed/#g" deploy/agent/renew-credential > "$dir/renew-copy"
printf '#!/bin/sh\necho "Bearer v1"\necho "log: codex-credential: the owner could not be told" >&2\necho "verbose: a tool says more" >&2\n' > "$dir/works"
printf '#!/bin/sh\necho "log: codex-credential: the owner could not be told" >&2\necho "the renewal did not get through" >&2\nexit 1\n' > "$dir/fails"
chmod +x "$dir/works" "$dir/fails"
for cmd in works fails; do
    HOME="$dir" sh "$dir/renew-copy" k 1 -- "$dir/$cmd" > "$dir/$cmd.log" 2>&1 & rc=$!
    sleep 2.5; kill "$rc"; wait "$rc" 2>/dev/null || true
done
[ "$(grep -c 'renew-credential: k: codex-credential: the owner could not be told' "$dir/works.log")" = 1 ] && ! grep -q 'verbose' "$dir/works.log" &&
    grep -q '"inline_string": *"Bearer v1"' "$dir/renewed/k.yaml" || die "renew-credential beside a value logged: $(cat "$dir/works.log")"
[ "$(grep -c 'renew-credential: k: not renewed: codex-credential: the owner could not be told the renewal did not get through' "$dir/fails.log")" = 1 ] ||
    die "renew-credential on a failure logged: $(cat "$dir/fails.log")"
# Two pods' renewals at once, while the proxy hands over (ADR
# 0178): with one home they take turns at the command, which a
# sign-in good for one use needs; each hands on its value, and says that its
# first round is over.
if command -v flock >/dev/null; then
    mkdir -p "$dir/shared"
    printf '#!/bin/sh\nmkdir "%s/shared/busy" 2>/dev/null || { echo both >> "%s/shared/both"; exit 1; }\nsleep 0.2; echo ran >> "%s/shared/ran"; rmdir "%s/shared/busy"; echo "Bearer v1"\n' "$dir" "$dir" "$dir" "$dir" > "$dir/once"
    chmod +x "$dir/once"
    pods=""
    for pod in one two; do
        mkdir -p "$dir/$pod/renewed"
        sed "s#/tmp/#$dir/$pod/#g; s#/renewed/#$dir/$pod/renewed/#g" deploy/agent/renew-credential > "$dir/$pod/renew"
        HOME="$dir/shared" sh "$dir/$pod/renew" k 0 -- "$dir/once" > "$dir/$pod/log" 2>&1 & pods="$pods $!"
    done
    sleep 3
    for pod in $pods; do kill "$pod"; wait "$pod" 2>/dev/null || true; done
    [ ! -e "$dir/shared/both" ] && [ "$(wc -l < "$dir/shared/ran")" -ge 4 ] || die "two pods' renewals ran their command at once, or not in turns: $(cat "$dir/one/log" "$dir/two/log")"
    for pod in one two; do
        [ -e "$dir/$pod/renewed-once" ] && [ -e "$dir/$pod/renewed/k.yaml" ] || die "the renewal of pod $pod did not hand on a value, or say its first round is over: $(cat "$dir/$pod/log")"
    done
fi
harness_part refusal pass
# The meter's ask: the plan's host refused a token with days left. The next
# round renews once, at once, with Codex's own reason for a renewal on a
# refusal; the same ask is not taken twice; a new one within the bound is
# not taken, and one past it is; what the meter says is held to a status and
# a plain code. Nothing of it is told.
mkdir -p "$dir/ask"
meter_ask() {  # [SAID] [ASKED]
    printf '{"asked": "%s", "said": "%s"}\n' "${2:-$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)}" "${1:-status 401 token_invalid}" > "$dir/ask/.refresh.new" &&
        mv "$dir/ask/.refresh.new" "$dir/ask/refresh"
}
reason() { python3 -I -c 'import json,sys,urllib.request; print(json.load(urllib.request.urlopen("http://127.0.0.1:%s/" % sys.argv[1]))["asked"][-1].get("refresh_reason"))' "$port"; }
rm -rf "$dir/store" "$dir/emitted" "$dir/emit-tries"; seed 600000 "$(good)" -100
was="$(asked)"
[ "$(n_of "$(told token)")" = 0 ] && [ "$(asked)" = "$was" ] || die "a token with days left was renewed with no ask"
# (Made a minute before this round takes it: the bound counts from the ask.)
stamp="$(date -u -d '-60 seconds' +%Y-%m-%dT%H:%M:%SZ)"
meter_ask "status 401 token_invalid" "$stamp"
out="$(told token 2>&1)" || die "the meter's ask: $out"
[ "$(asked)" = $((was + 1)) ] && [ "$(n_of "$(tail -1 <<<"$out")")" -ge 1 ] && [ "$(reason)" = unauthorized_recovery ] ||
    die "the meter's ask did not renew at once: $out"
grep -q "^log: codex-credential: renewing at the meter's ask: the plan's host refused the token (status 401 token_invalid)" <<<"$out" ||
    die "the meter's ask was said as: $out"
told token >/dev/null && [ "$(asked)" = $((was + 1)) ] || die "the meter's ask was taken twice"
grep -q "\"meter_ask_taken\": \"$stamp\"" <<<"$(told status)" || die "status does not say the meter's ask by its own time: $(told status)"
meter_ask 'eyJToken.Shaped'
out="$(told token 2>&1)" || die "an ask within the bound: $out"
[ "$(asked)" = $((was + 1)) ] && grep -q "the meter's ask (a refusal) is not taken: one was taken less than 1800s before it" <<<"$out" && ! grep -q eyJToken <<<"$out" ||
    die "an ask within the bound was taken, or said as: $out"
# The bound is kept by the asks' own times: an ask made 1800 s after the one
# taken is taken, though this round takes it at once and the last was taken
# a round after its ask (the review's S1).
python3 -I -c 'import json, sys; p = sys.argv[1]; s = json.load(open(p)); s["meter_taken"] -= 1801; json.dump(s, open(p, "w"))' "$dir/store/state.json"
meter_ask "status 401 token_invalid" "$(date -u -d '-1 second' +%Y-%m-%dT%H:%M:%SZ)"
told token >/dev/null 2>&1 && [ "$(asked)" = $((was + 2)) ] || die "an ask past the bound was not taken"
[ "$(emitted)" = 0 ] || die "a renewal at the meter's ask told the owner: $(cat "$dir/emitted")"
# Refused at the meter's ask: told once, at once, by the renewal's alarm;
# a later ask does not offer the refused refresh token again.
python3 -I -c 'import json, sys; p = sys.argv[1]; s = json.load(open(p)); s["meter_taken"] -= 1801; json.dump(s, open(p, "w"))' "$dir/store/state.json"
next_answer '[401, {"error": {"code": "refresh_token_invalidated"}}]'
meter_ask
out="$(told token 2>&1)" && die "a renewal refused at the meter's ask handed on a token: $out"
[ "$(asked)" = $((was + 3)) ] && [ "$(emitted)" = 1 ] && grep -q '\\"kind\\": \\"ended\\", \\"said\\": \\"status 401 refresh_token_invalidated\\"' "$dir/emitted" ||
    die "a renewal refused at the meter's ask was told as: $(cat "$dir/emitted" 2>/dev/null) / $out"
python3 -I -c 'import json, sys; p = sys.argv[1]; s = json.load(open(p)); s["meter_taken"] -= 1801; json.dump(s, open(p, "w"))' "$dir/store/state.json"
meter_ask
out="$(told token 2>&1)" || true
[ "$(asked)" = $((was + 3)) ] && [ "$(emitted)" = 1 ] && grep -q "the meter's ask (status 401 token_invalid) is not taken: the refresh token was refused" <<<"$out" ||
    die "after a refusal the meter's ask offered the refresh token again, or told twice: $out"
harness_part meter pass
echo "ok: Codex's renewal takes a sign-in once, renews when due, when asked and at the meter's ask, keeps what comes back, and says a refusal without a token"
