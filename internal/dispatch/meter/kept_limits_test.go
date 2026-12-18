package meter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/message"
)

// recorded is what a test's Keeper wrote to the dispatcher's log.
type recorded struct {
	mu   sync.Mutex
	evs  []recEvent
	fail error
}

type recEvent struct {
	typ, id, subject string
	at               time.Time
	data             string
}

func (r *recorded) record(_ context.Context, typ, id, subject string, at time.Time, v any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return r.fail
	}
	b, _ := json.Marshal(v)
	r.evs = append(r.evs, recEvent{typ, id, subject, at, string(b)})
	return nil
}

func (r *recorded) of(typ string) []recEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []recEvent
	for _, e := range r.evs {
		if e.typ == typ {
			out = append(out, e)
		}
	}
	return out
}

// limitedKeeper is a Keeper with a credential limited to two routes and a
// time, for desk and lead, on two hosts; another shared by two hosts; and
// one for a third host alone.
func limitedKeeper(t *testing.T, now *time.Time) (*Keeper, *recorded, *strings.Builder) {
	t.Helper()
	dir := t.TempDir()
	for _, k := range []string{"admin", "shared", "solo"} {
		os.WriteFile(filepath.Join(dir, k), []byte("Bearer the-owners-"+k+"\n"), 0o600)
	}
	kept, err := ParseKept(`[{"key":"admin","hosts":["a.example.com"],"for":["desk","lead"],"until":"2026-12-31T00:00:00Z",
		"allow":[{"method":"PUT","path":"/v1/apiKeyRateLimits"},{"method":"GET","path":"/v1/keys/*"}]},
		{"key":"shared","hosts":["b.example.com","c.example.com"],"for":["desk"],"allow":[{"method":"GET","path":"/v1/x"}]},
		{"key":"solo","host":"d.example.com","for":["desk"]}]`)
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorded{}
	var logged strings.Builder
	pods := map[string]message.Caller{"10.0.0.1": {Agent: "desk", Pod: "desk-0"}, "10.0.0.3": {Agent: "lead", Pod: "lead-0"}, "10.0.0.2": {Agent: "builder", Pod: "builder-0"}}
	k := &Keeper{Kept: kept, Dir: dir, Log: slog.New(slog.NewTextHandler(&logged, nil)), Record: rec.record,
		Now:      func() time.Time { return *now },
		Identify: func(_ context.Context, ip string) (message.Caller, bool) { c, ok := pods[ip]; return c, ok }}
	return k, rec, &logged
}

type keptAnswer struct {
	code       int
	header     http.Header
	why, grant string
}

// askKept puts the proxy's question for a request: the method and target
// as the proxy passes them (its prefix before the target), from an
// address, to a host, with headers.
func askKept(k *Keeper, method, target, host, from string, headers map[string]string) keptAnswer {
	r := httptest.NewRequest(method, "/kept/", nil)
	r.RequestURI = "/kept" + target // as it came, not cleaned
	r.Header.Set("x-egress-host", host)
	r.Header.Set("X-Forwarded-For", from)
	for h, v := range headers {
		r.Header.Set(h, v)
	}
	w := httptest.NewRecorder()
	k.ServeHTTP(w, r)
	k.send(context.Background()) // what waits in line, as Run would
	var body struct{ Error struct{ Message string } }
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return keptAnswer{w.Code, w.Header(), body.Error.Message, w.Header().Get(GrantHeader)}
}

func asking(key string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + AskPrefix + key}
}

// TestR3KeptCredentialOnlyOnItsRoutesAndTime: a kept credential that
// names its routes is put on those requests alone (method exact, path
// exact or under a prefix, read after it is normalised, the query not
// part of it), and on none after its until; every other request that asks
// for it is refused with 403 and a body that says which key, method and
// path and why, recorded, and has no credential on it (ADR
// new-kept-limits). A key is put on its own hosts' requests alone.
func TestR3KeptCredentialOnlyOnItsRoutesAndTime(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	k, rec, logged := limitedKeeper(t, &now)
	// The pass: each route, by each agent it is kept for.
	for _, c := range []struct{ agent, method, target string }{
		{"10.0.0.1", "PUT", "/v1/apiKeyRateLimits"},
		{"10.0.0.3", "PUT", "/v1/apiKeyRateLimits"},
		{"10.0.0.1", "PUT", "/v1/apiKeyRateLimits?limit=5&_x=1"}, // the query is not part of the match
		{"10.0.0.1", "GET", "/v1/keys/k-1"},
		{"10.0.0.1", "GET", "/v1/keys/k-1/limits"},
		{"10.0.0.1", "GET", "/v1/keys/k%2D1"}, // an encoded letter is read as one
	} {
		a := askKept(k, c.method, c.target, "a.example.com", c.agent, asking("admin"))
		if a.code != 200 || a.header.Get("Authorization") != "Bearer the-owners-admin" || a.grant == "" {
			t.Errorf("%s %s from %s: %d %q", c.method, c.target, c.agent, a.code, a.why)
		}
	}
	// The refusals.
	for name, c := range map[string]struct{ method, target, why string }{
		"another path":                 {"PUT", "/v1/apiKeys", "PUT /v1/apiKeys: not among the requests admin may be put on"},
		"another method":               {"DELETE", "/v1/apiKeyRateLimits", "DELETE /v1/apiKeyRateLimits: not among the requests"},
		"GET of the PUT's path":        {"GET", "/v1/apiKeyRateLimits", "not among the requests"},
		"a method in lower case":       {"put", "/v1/apiKeyRateLimits", "not among the requests"},
		"PUT under the GET's prefix":   {"PUT", "/v1/keys/k-1", "not among the requests"},
		"the prefix itself":            {"GET", "/v1/keys/", "not among the requests"},
		"the prefix without its slash": {"GET", "/v1/keys", "not among the requests"},
		"a longer name":                {"PUT", "/v1/apiKeyRateLimitsX", "not among the requests"},
		"a trailing slash":             {"PUT", "/v1/apiKeyRateLimits/", "not among the requests"},
		"another case":                 {"PUT", "/V1/apiKeyRateLimits", "not among the requests"},
		"traversal":                    {"GET", "/v1/keys/../admin", "does not normalise: it has a segment of dots (..)"},
		"traversal at the end":         {"GET", "/v1/keys/a/..", "segment of dots"},
		"a dot segment":                {"GET", "/v1/keys/./a", "segment of dots (.)"},
		"three dots":                   {"GET", "/v1/keys/.../a", "segment of dots"},
		"encoded dots":                 {"GET", "/v1/keys/%2e%2e/admin", `it has an encoded "." (%2e)`},
		"encoded dots, capitals":       {"GET", "/v1/keys/%2E%2E/admin", `encoded "." (%2E)`},
		"one dot encoded":              {"GET", "/v1/keys/.%2e/admin", "encoded"},
		"an encoded slash":             {"GET", "/v1/keys/a%2f..%2fadmin", `encoded "/" (%2f)`},
		"an encoded slash, capital":    {"GET", "/v1/keys/a%2Fb", `encoded "/"`},
		"an encoded backslash":         {"GET", "/v1/keys/a%5c..%5cadmin", `encoded "\\"`},
		"double encoding":              {"GET", "/v1/keys/%252e%252e/admin", `encoded "%"`},
		"an encoded ;":                 {"GET", "/v1/keys/a%3b", `encoded ";"`},
		"an encoded NUL":               {"GET", "/v1/keys/a%00", "encoded"},
		"over ASCII, encoded":          {"GET", "/v1/keys/%c0%ae%c0%ae/admin", "encoded"},
		"a malformed %":                {"GET", "/v1/keys/a%zz", "a % that encodes nothing"},
		"a % at the end":               {"GET", "/v1/keys/a%2", "a % that encodes nothing"},
		"a double slash":               {"GET", "/v1/keys//admin", "an empty segment (//)"},
		"a double slash first":         {"PUT", "//v1/apiKeyRateLimits", "an empty segment"},
		"a backslash":                  {"GET", "/v1/keys/a\\..\\admin", "a backslash"},
		"path parameters":              {"GET", "/v1/keys/..;/admin", "a ; (path parameters)"},
		"path parameters on an exact":  {"PUT", "/v1/apiKeyRateLimits;x=1", "a ;"},
		"a fragment":                   {"PUT", "/v1/apiKeyRateLimits#x", "a fragment"},
		"not from /":                   {"PUT", "v1/apiKeyRateLimits", "does not start with /"},
		"over ASCII":                   {"GET", "/v1/keys/\xc3\xa9", "outside ASCII"},
		"a method override, query":     {"PUT", "/v1/apiKeyRateLimits?_method=DELETE", "names another method by the query parameter _method"},
		"a method override, encoded":   {"PUT", "/v1/apiKeyRateLimits?%5Fmethod=DELETE", "the query parameter _method"},
		"an override, partly encoded":  {"PUT", "/v1/apiKeyRateLimits?_%6dethod=DELETE", "the query parameter _method"},
		"an override, all encoded":     {"PUT", "/v1/apiKeyRateLimits?%5F%6D%65thod=DELETE", "the query parameter _method"},
		"an override, $httpMethod":     {"PUT", "/v1/apiKeyRateLimits?a=1&%24http%4Dethod=DELETE", "the query parameter $httpmethod"},
		"an override with a +":         {"PUT", "/v1/apiKeyRateLimits?_method+=DELETE", "the query parameter _method"},
		"a query name not decoding":    {"PUT", "/v1/apiKeyRateLimits?_%zzmethod=DELETE", "a query parameter whose name does not decode"},
		"an encoded space":             {"GET", "/v1/keys/k%201", `encoded " "`},
	} {
		now = now.Add(time.Minute) // past the bound on refusals recorded in a minute
		before := len(rec.of(TypeKeptRefused))
		a := askKept(k, c.method, c.target, "a.example.com", "10.0.0.1", asking("admin"))
		if a.code != 403 || !strings.HasPrefix(a.why, keptRefusal+"admin ") || !strings.Contains(a.why, c.why) {
			t.Errorf("%s: %d %q", name, a.code, a.why)
		}
		if a.header.Get("Authorization") != "" || a.grant != "" {
			t.Errorf("%s: a refusal carries a credential or a grant: %v", name, a.header)
		}
		if got := rec.of(TypeKeptRefused); len(got) != before+1 || !strings.Contains(got[len(got)-1].data, `"agent":"desk","pod":"desk-0"`) || !strings.Contains(got[len(got)-1].data, `"key":"admin"`) {
			t.Errorf("%s: the refusal is not on record: %v", name, got)
		}
	}
	// The body names the method and the path, and the record too.
	a := askKept(k, "PUT", "/v1/apiKeys?secret=no", "a.example.com", "10.0.0.1", asking("admin"))
	last := rec.of(TypeKeptRefused)
	if want := keptRefusal + "admin PUT /v1/apiKeys: not among the requests admin may be put on"; a.why != want ||
		!strings.Contains(last[len(last)-1].data, `"method":"PUT","path":"/v1/apiKeys","why":"not among its routes"`) || strings.Contains(last[len(last)-1].data, "secret=no") {
		t.Errorf("said %q, recorded %s", a.why, last[len(last)-1].data)
	}
	// A method override by header.
	for _, h := range []string{"X-HTTP-Method-Override", "X-HTTP-Method", "X-Method-Override"} {
		hs := asking("admin")
		hs[h] = "DELETE"
		if a := askKept(k, "GET", "/v1/keys/k", "a.example.com", "10.0.0.1", hs); a.code != 403 || !strings.Contains(a.why, "names another method by the header "+strings.ToLower(h)) {
			t.Errorf("%s: %d %q", h, a.code, a.why)
		}
	}
	// Another agent, and no placeholder: refused as before (saying little), and recorded.
	if a := askKept(k, "PUT", "/v1/apiKeyRateLimits", "a.example.com", "10.0.0.2", asking("admin")); a.code != 403 || a.why != keptRefusal+"admin is not a credential kept for agent builder at this host" {
		t.Errorf("another agent: %d %q", a.code, a.why)
	}
	if last := rec.of(TypeKeptRefused); !strings.Contains(last[len(last)-1].data, `"agent":"builder"`) || !strings.Contains(last[len(last)-1].data, `kept for desk, lead; this is a pod of agent builder`) {
		t.Errorf("another agent's refusal is not on record: %v", last[len(last)-1])
	}
	if a := askKept(k, "PUT", "/v1/apiKeyRateLimits", "a.example.com", "10.0.0.1", map[string]string{"Authorization": "Bearer a-token"}); a.code != 403 || !strings.Contains(a.why, "asks for none by name") {
		t.Errorf("no placeholder: %d %q", a.code, a.why)
	}
	// A key at a host it is not for: never put on, shared or not.
	for _, c := range []struct{ key, host string }{{"admin", "b.example.com"}, {"shared", "a.example.com"}, {"solo", "a.example.com"}, {"shared", "d.example.com"}} {
		if a := askKept(k, "GET", "/v1/x", c.host, "10.0.0.1", asking(c.key)); a.code != 403 || a.header.Get("Authorization") != "" {
			t.Errorf("%s at %s: %d %v", c.key, c.host, a.code, a.header)
		}
	}
	for _, host := range []string{"b.example.com", "c.example.com"} {
		if a := askKept(k, "GET", "/v1/x", host, "10.0.0.1", asking("shared")); a.code != 200 || a.header.Get("Authorization") != "Bearer the-owners-shared" {
			t.Errorf("shared at %s: %d %q", host, a.code, a.why)
		}
	}
	// With no routes named, any path passes, normalised or not (ADR 0085 as it was).
	if a := askKept(k, "DELETE", "/v1/a/%2e%2e/b", "d.example.com", "10.0.0.1", asking("solo")); a.code != 200 {
		t.Errorf("no routes named: %d %q", a.code, a.why)
	}
	// Its until: up to it, it passes; from it, it is put on nothing.
	now = time.Date(2026, 12, 30, 23, 59, 59, 0, time.UTC)
	if a := askKept(k, "PUT", "/v1/apiKeyRateLimits", "a.example.com", "10.0.0.1", asking("admin")); a.code != 200 {
		t.Errorf("a second before its until: %d %q", a.code, a.why)
	}
	now = time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	a = askKept(k, "PUT", "/v1/apiKeyRateLimits", "a.example.com", "10.0.0.1", asking("admin"))
	if a.code != 403 || a.why != keptRefusal+"admin PUT /v1/apiKeyRateLimits: it ended at 2026-12-31T00:00:00Z and is put on nothing since" || a.header.Get("Authorization") != "" {
		t.Errorf("at its until: %d %q", a.code, a.why)
	}
	if last := rec.of(TypeKeptRefused); !strings.Contains(last[len(last)-1].data, `"why":"ended: it ended at 2026-12-31T00:00:00Z`) {
		t.Errorf("its end's refusal is not on record: %v", last[len(last)-1])
	}
	// Another credential without an until goes on.
	if a := askKept(k, "GET", "/v1/x", "b.example.com", "10.0.0.1", asking("shared")); a.code != 200 {
		t.Errorf("another credential after the first's until: %d %q", a.code, a.why)
	}
	for _, e := range rec.evs {
		if strings.Contains(e.data, "the-owners-") {
			t.Errorf("a record holds a credential: %v", e)
		}
	}
	if strings.Contains(logged.String(), "the-owners-") {
		t.Errorf("the log holds a credential")
	}
}

// TestR10KeptCredentialUseOnRecord: every request a kept credential is put
// on is recorded in the dispatcher's log (kept.used) before the meter says
// yes, with the agent, the pod, the method and the path; with no record
// taken there is no yes. The host's answer, as the proxy says it, is
// recorded with its status; a use whose answer is never said is recorded
// with none after AnswerWait, or as the meter ends. An until that passes
// is told once (kept.ended). Refusals on record are bounded (ADR
// new-kept-limits).
func TestR10KeptCredentialUseOnRecord(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	k, rec, _ := limitedKeeper(t, &now)
	a := askKept(k, "PUT", "/v1/apiKeyRateLimits?limit=5", "a.example.com", "10.0.0.3", asking("admin"))
	put := rec.of(TypeKeptUsed)
	if a.code != 200 || len(put) != 1 || put[0].id != "kept/put/"+a.grant || put[0].subject != "admin" {
		t.Fatalf("the put: %d %v", a.code, put)
	}
	var u KeptUse
	json.Unmarshal([]byte(put[0].data), &u)
	if want := (KeptUse{Step: "put", Grant: a.grant, Key: "admin", Host: "a.example.com", Agent: "lead", Pod: "lead-0", Method: "PUT", Path: "/v1/apiKeyRateLimits",
		Query: []string{"limit"}, QuerySHA: digest("limit=5"), Put: now}); !reflect.DeepEqual(u, want) {
		t.Errorf("the put says %+v", u)
	}
	// The proxy says the host's answer.
	say := func(grant, status string) int {
		r := httptest.NewRequest(http.MethodPost, AnsweredPath, nil)
		r.Header.Set(GrantHeader, grant)
		r.Header.Set(StatusHeader, status)
		w := httptest.NewRecorder()
		k.ServeHTTP(w, r)
		return w.Code
	}
	if code := say(a.grant, "201"); code != 204 {
		t.Errorf("the answer said: %d", code)
	}
	if code := say(a.grant, "201"); code != 404 {
		t.Errorf("an answer said twice: %d", code)
	}
	if code := say("no-such", "200"); code != 404 {
		t.Errorf("an answer to no grant: %d", code)
	}
	if code := say(a.grant, "x"); code != 400 {
		t.Errorf("no status: %d", code)
	}
	k.send(context.Background())
	used := rec.of(TypeKeptUsed)
	if len(used) != 2 || used[1].id != "kept/answered/"+a.grant {
		t.Fatalf("the answer is not on record: %v", used)
	}
	json.Unmarshal([]byte(used[1].data), &u)
	if u.Step != "answered" || u.Status != 201 || u.Agent != "lead" || u.Pod != "lead-0" || u.Method != "PUT" || u.Path != "/v1/apiKeyRateLimits" {
		t.Errorf("the answer says %+v", u)
	}
	// No record taken, no credential put on.
	rec.mu.Lock()
	rec.fail = errors.New("the dispatcher is away")
	rec.mu.Unlock()
	if a := askKept(k, "PUT", "/v1/apiKeyRateLimits", "a.example.com", "10.0.0.1", asking("admin")); a.code != 429 || a.header.Get("Authorization") != "" || a.grant != "" || !strings.Contains(a.why, "could not be put on record") {
		t.Errorf("with no record taken: %d %v %q", a.code, a.header, a.why)
	}
	rec.mu.Lock()
	rec.fail = nil
	rec.mu.Unlock()
	k2, _, _ := limitedKeeper(t, &now)
	k2.Record = nil
	if a := askKept(k2, "PUT", "/v1/apiKeyRateLimits", "a.example.com", "10.0.0.1", asking("admin")); a.code != 429 || a.header.Get("Authorization") != "" {
		t.Errorf("with no dispatcher: %d %v", a.code, a.header)
	}
	// A use whose answer is never said: recorded with none after AnswerWait.
	b := askKept(k, "GET", "/v1/keys/k", "a.example.com", "10.0.0.1", asking("admin"))
	now = now.Add(AnswerWait - time.Second)
	k.sweep(false)
	k.send(context.Background())
	if len(rec.of(TypeKeptUsed)) != 3 {
		t.Errorf("recorded before AnswerWait: %v", rec.of(TypeKeptUsed))
	}
	now = now.Add(time.Second)
	k.sweep(false)
	k.send(context.Background())
	used = rec.of(TypeKeptUsed)
	if len(used) != 4 || used[3].id != "kept/answered/"+b.grant || !strings.Contains(used[3].data, `"said":"no answer seen within 6m0s: the request may have been done`) || strings.Contains(used[3].data, `"status"`) {
		t.Errorf("a use with no answer: %v", used)
	}
	// And as the meter ends.
	c := askKept(k, "GET", "/v1/keys/k", "a.example.com", "10.0.0.1", asking("admin"))
	k.sweep(true)
	k.send(context.Background())
	if used = rec.of(TypeKeptUsed); used[len(used)-1].id != "kept/answered/"+c.grant || !strings.Contains(used[len(used)-1].data, "the meter ended first") {
		t.Errorf("a use with no answer as the meter ends: %v", used[len(used)-1])
	}
	// Its until passes: told once in this process, under an ID of its own.
	k.sweep(false)
	if len(rec.of(TypeKeptEnded)) != 0 {
		t.Errorf("an end told before its until")
	}
	now = time.Date(2026, 12, 31, 0, 0, 1, 0, time.UTC)
	k.sweep(false)
	k.sweep(false)
	k.send(context.Background())
	ended := rec.of(TypeKeptEnded)
	if len(ended) != 1 || ended[0].id != "kept/ended/admin/2026-12-31T00:00:00Z" || ended[0].data != `{"key":"admin","hosts":["a.example.com"],"for":["desk","lead"],"until":"2026-12-31T00:00:00Z"}` {
		t.Errorf("its end: %v", ended)
	}
	// A record the dispatcher does not take waits in line, in order.
	rec.mu.Lock()
	rec.fail = errors.New("away")
	rec.mu.Unlock()
	d := askKept(k, "GET", "/v1/x", "b.example.com", "10.0.0.1", asking("shared"))
	if d.code != 429 {
		t.Errorf("a put with the dispatcher away: %d", d.code)
	}
	k.refused(KeptRefusal{Key: "shared", Why: "a test"})
	k.send(context.Background())
	rec.mu.Lock()
	rec.fail = nil
	rec.mu.Unlock()
	k.send(context.Background())
	if r := rec.of(TypeKeptRefused); r[len(r)-1].data != `{"key":"shared","host":"","why":"a test"}` {
		t.Errorf("a refusal that waited: %v", r[len(r)-1])
	}
	// Refusals on record are bounded: the rest are counted into the next minute's first.
	before := len(rec.of(TypeKeptRefused))
	for range RefusalsPerMinute + 5 {
		askKept(k, "GET", "/v1/x", "b.example.com", "10.0.0.2", asking("shared"))
	}
	k.send(context.Background())
	if got := len(rec.of(TypeKeptRefused)) - before; got > RefusalsPerMinute {
		t.Errorf("%d refusals recorded in a minute", got)
	}
	now = now.Add(time.Minute)
	askKept(k, "GET", "/v1/x", "b.example.com", "10.0.0.2", asking("shared"))
	k.send(context.Background())
	if r := rec.of(TypeKeptRefused); !strings.Contains(r[len(r)-1].data, `"unrecorded":`) {
		t.Errorf("the refusals not recorded are not counted: %v", r[len(r)-1])
	}
}

// TestR3KeptRoutesAsWritten: what a route and a list of kept credentials
// may say, and what they are refused for.
func TestR3KeptRoutesAsWritten(t *testing.T) {
	for _, good := range []Route{{"GET", "/"}, {"GET", "/*"}, {"PUT", "/v1/apiKeyRateLimits"}, {"GET", "/v1/x/*"}, {"DELETE", "/v1/x/"}, {"GET", "/v1/a-b_c.d~e:f@g"}} {
		if err := checkRoute(good); err != nil {
			t.Errorf("%v: %v", good, err)
		}
	}
	for _, bad := range []Route{{"get", "/v1"}, {"", "/v1"}, {"GET", "v1"}, {"GET", "/v1/x*"}, {"GET", "/v1/*/x"}, {"GET", "/v1/**"}, {"GET", "/v1//x"},
		{"GET", "/v1/../x"}, {"GET", "/v1/./x"}, {"GET", "/v1/%2e"}, {"GET", "/v1/x?y"}, {"GET", "/v1/x#y"}, {"GET", "/v1/x;y"}, {"GET", "/v1/x\\y"}, {"GET", "/v1/a b"}, {"GET", ""}} {
		if err := checkRoute(bad); err == nil {
			t.Errorf("taken: %v", bad)
		}
	}
	for _, bad := range []string{
		`[{"key":"a","hosts":["h"],"for":["d"],"allow":[{"method":"GET","path":"/v1/../x"}]}]`,
		`[{"key":"a","hosts":[""],"for":["d"]}]`,
		`[{"key":"a","hosts":[],"for":["d"]}]`,
		`[{"key":"a","hosts":["h"],"for":["d"],"until":"tomorrow"}]`,
		`[{"key":"a","hosts":["h"],"for":["d"]},{"key":"a","hosts":["g"],"for":["d"]}]`,
	} {
		if _, err := ParseKept(bad); err == nil {
			t.Errorf("taken: %s", bad)
		}
	}
	l, err := ParseKept(`[{"key":"a","host":"h","hosts":["g"],"for":["d"]}]`)
	if err != nil || len(l[0].Hosts) != 2 || l[0].Host != "" {
		t.Errorf("host beside hosts: %+v, %v", l, err)
	}
}

// TestR10KeptRecordsUnderLoad: the bounds on what waits do not lose what
// matters (ADR new-kept-limits): an end is taken past the line's bound,
// and told once it is; a record the dispatcher refuses for what it is is
// dropped and the line goes on; past the bound on uses waiting for their
// answers, a request is refused, neither put on nor on record.
func TestR10KeptRecordsUnderLoad(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	k, rec, _ := limitedKeeper(t, &now)
	for i := range QueueBound {
		if !k.enqueue(keptEvent{typ: TypeKeptRefused, id: "filler/" + strconv.Itoa(i)}) {
			t.Fatalf("the line refused its %dth record", i)
		}
	}
	if k.enqueue(keptEvent{typ: TypeKeptRefused, id: "one-too-many"}) {
		t.Error("the line took a record past its bound")
	}
	now = time.Date(2026, 12, 31, 0, 0, 1, 0, time.UTC)
	k.sweep(false)
	k.sweep(false)
	k.send(context.Background())
	if ended := rec.of(TypeKeptEnded); len(ended) != 1 {
		t.Errorf("an end past the line's bound: %v", ended)
	}
	// A record refused for what it is is dropped; the next is sent.
	rec.mu.Lock()
	rec.evs = nil
	rec.mu.Unlock()
	refusing := &recorded{}
	k.Record = func(ctx context.Context, typ, id, subject string, at time.Time, v any) error {
		if id == "bad" {
			return fmt.Errorf("%w: 400", ErrRecordRefused)
		}
		return refusing.record(ctx, typ, id, subject, at, v)
	}
	k.enqueue(keptEvent{typ: TypeKeptRefused, id: "bad"})
	k.enqueue(keptEvent{typ: TypeKeptRefused, id: "good"})
	k.send(context.Background())
	if got := refusing.of(TypeKeptRefused); len(got) != 1 || got[0].id != "good" {
		t.Errorf("after a refused record: %v", got)
	}
	// Past the bound on uses waiting for their answers.
	now = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	r := k.records()
	r.mu.Lock()
	for i := range PendingBound {
		r.pending["g"+strconv.Itoa(i)] = KeptUse{Put: now}
	}
	r.mu.Unlock()
	before := len(refusing.of(TypeKeptUsed))
	if a := askKept(k, "PUT", "/v1/apiKeyRateLimits", "a.example.com", "10.0.0.1", asking("admin")); a.code != 429 || a.header.Get("Authorization") != "" || !strings.Contains(a.why, "too many of its uses wait") {
		t.Errorf("past the bound on waiting uses: %d %q", a.code, a.why)
	}
	if len(refusing.of(TypeKeptUsed)) != before {
		t.Error("a use past the bound is on record")
	}
}

// TestR3KeptCredentialHeldToItsHeaders: where a kept credential names its
// routes, a request carries only the headers that say how its body is
// shaped and what it accepts, the credentials' own and those its entry
// names: a host may take a path, a host or a method from another
// (X-Original-URL, X-Forwarded-Host, an override, spelled with _). And the
// list of kept credentials is read strictly (ADR new-kept-limits).
func TestR3KeptCredentialHeldToItsHeaders(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	k, _, _ := limitedKeeper(t, &now)
	with := func(extra map[string]string) keptAnswer {
		h := asking("admin")
		for n, v := range extra {
			h[n] = v
		}
		return askKept(k, "PUT", "/v1/apiKeyRateLimits", "a.example.com", "10.0.0.1", h)
	}
	ordinary := map[string]string{"Content-Type": "application/json", "Content-Length": "12", "Accept": "*/*", "User-Agent": "curl/8", "Accept-Encoding": "gzip",
		"X-Request-Id": "r", "X-Forwarded-Proto": "https", "Expect": "100-continue", "If-Match": "e"}
	if a := with(ordinary); a.code != 200 {
		t.Errorf("ordinary headers: %d %q", a.code, a.why)
	}
	for _, h := range []string{"X-Original-URL", "X-Rewrite-URL", "X-Forwarded-Host", "Forwarded", "X-Host", "X-Forwarded-Prefix", "X_HTTP_Method_Override", "Cookie", "X-Envoy-Original-Path"} {
		a := with(map[string]string{h: "/v1/admin"})
		if a.code != 403 || !strings.Contains(a.why, "carries the header "+strings.ToLower(h)) || a.header.Get("Authorization") != "" {
			t.Errorf("%s: %d %q", h, a.code, a.why)
		}
	}
	// Named in the entry, a header passes.
	k.Kept[0].Headers = []string{"x-org"}
	if a := with(map[string]string{"X-Org": "o"}); a.code != 200 {
		t.Errorf("a header the entry names: %d %q", a.code, a.why)
	}
	// With no routes named, headers are not held.
	if a := askKept(k, "GET", "/x", "d.example.com", "10.0.0.1", map[string]string{"Authorization": "Bearer " + AskPrefix + "solo", "X-Original-URL": "/y"}); a.code != 200 {
		t.Errorf("no routes named: %d %q", a.code, a.why)
	}
	// A path past 200 bytes is on record cut, with its length and digest.
	long := "/v1/keys/" + strings.Repeat("a", 300)
	k2, rec, _ := limitedKeeper(t, &now)
	if a := askKept(k2, "GET", long+"?b=1&a=2&b=3", "a.example.com", "10.0.0.1", asking("admin")); a.code != 200 {
		t.Fatalf("a long path: %d %q", a.code, a.why)
	}
	var u KeptUse
	json.Unmarshal([]byte(rec.of(TypeKeptUsed)[0].data), &u)
	if u.PathLen != len(long) || u.PathSHA != digest(long) || len(u.Path) > 210 || !reflect.DeepEqual(u.Query, []string{"b", "a"}) || u.QuerySHA != digest("b=1&a=2&b=3") {
		t.Errorf("a long path on record: %+v", u)
	}
	for _, bad := range []string{
		`[{"key":"a","hosts":["h"],"for":["d"],"alow":[{"method":"GET","path":"/v1"}]}]`,
		`[{"key":"a","hosts":["h"],"for":["d"],"allow":[]}]`,
		`[{"key":"a","hosts":["h"],"for":["d"],"allow":[{"method":"GET","path":"/v1","regex":"x"}]}]`,
		`[{"key":"a","hosts":["h"],"for":["d"],"headers":["X-Org"]}]`,
	} {
		if _, err := ParseKept(bad); err == nil {
			t.Errorf("taken: %s", bad)
		}
	}
}

// TestR10KeptRefusalsNotCrowdedOut: one caller's refusals do not keep
// another's out of the dispatcher's log, and the first of each kind is on
// record past the bound; what is not is counted by whose (ADR
// new-kept-limits).
func TestR10KeptRefusalsNotCrowdedOut(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	k, rec, _ := limitedKeeper(t, &now)
	for range 2 * RefusalsPerMinute {
		askKept(k, "GET", "/v1/x", "b.example.com", "10.0.0.2", asking("nothing"))
	}
	before := len(rec.of(TypeKeptRefused))
	askKept(k, "DELETE", "/v1/admin/users", "a.example.com", "10.0.0.1", asking("admin"))
	if len(rec.of(TypeKeptRefused)) != before+1 {
		t.Error("a named agent's refusal is kept out of the log by another's flood")
	}
	// The flooder's first of another kind is on record past its bound.
	askKept(k, "GET", "/v1/x", "b.example.com", "10.0.0.2", asking("shared"))
	got := rec.of(TypeKeptRefused)
	if len(got) != before+2 || !strings.Contains(got[len(got)-1].data, `"agent":"builder"`) {
		t.Errorf("the first of another kind: %v", got[len(got)-1])
	}
	// The next recorded carries the count of those that were not, by whose.
	if !strings.Contains(got[len(got)-2].data, `"unrecorded":`+strconv.Itoa(RefusalsPerMinute)+`,"unrecorded_by":{"builder":`+strconv.Itoa(RefusalsPerMinute)+`}`) {
		t.Errorf("the count of what was not recorded: %v", got[len(got)-2].data)
	}
}
