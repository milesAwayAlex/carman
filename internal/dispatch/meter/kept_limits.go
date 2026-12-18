package meter

// Limits on a kept credential (ADR new-kept-limits, hardening ADR 0085):
// the requests it may be put on (a method and a path, exact or a prefix),
// a time after which it is put on nothing, and a record of every request
// it was put on, in the dispatcher's log.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The events of a kept credential's use, written by the meter alone (the
// dispatcher refuses them from agents).
const (
	// KeptPrefix starts every type of them.
	KeptPrefix = "kept."
	// TypeKeptUsed is a request a kept credential was put on: once as it
	// is put on (step put: written before the meter says yes, or there is
	// no yes), and once with the host's answer (step answered).
	TypeKeptUsed = "kept.used"
	// TypeKeptRefused is a request that asked for a kept credential and
	// was refused, with why.
	TypeKeptRefused = "kept.refused"
	// TypeKeptEnded is a kept credential's until passed: the owner is told
	// once, so that its secret can be removed.
	TypeKeptEnded = "kept.ended"
)

// Route is a request a kept credential may be put on: a method, exactly,
// and a path, exactly or, written ending "/*", every path under it.
type Route struct {
	Method string `json:"method"`
	Path   string `json:"path"`
}

// KeptUse is what a kept.used says. Nothing of the request's headers or
// body, and not its query.
type KeptUse struct {
	Step   string `json:"step"` // put, answered
	Grant  string `json:"grant"`
	Key    string `json:"key"`
	Host   string `json:"host"`
	Agent  string `json:"agent"`
	Pod    string `json:"pod,omitempty"`
	Method string `json:"method"`
	Path   string `json:"path"`
	// PathSHA is a digest of the whole path where Path is cut (past 200
	// bytes), its length PathLen; Query the names of the query's
	// parameters (not their values) and QuerySHA a digest of the whole
	// query, so that two requests that differ only there are told apart.
	PathSHA  string    `json:"path_sha256,omitempty"`
	PathLen  int       `json:"path_len,omitempty"`
	Query    []string  `json:"query,omitempty"`
	QuerySHA string    `json:"query_sha256,omitempty"`
	Put      time.Time `json:"put"`
	// Status is the host's answer (answered); 0 where none was seen, and
	// Said says why.
	Status int    `json:"status,omitempty"`
	Said   string `json:"said,omitempty"`
}

// KeptRefusal is what a kept.refused says.
type KeptRefusal struct {
	Key    string `json:"key"`
	Host   string `json:"host"`
	Agent  string `json:"agent,omitempty"`
	Pod    string `json:"pod,omitempty"`
	From   string `json:"from,omitempty"`
	Method string `json:"method,omitempty"`
	Path   string `json:"path,omitempty"`
	Why    string `json:"why"`
	// Unrecorded is how many refusals before this one were in the meter's
	// log alone, past the bounds on these records, and UnrecordedBy whose
	// they were (an agent, or the address of a pod that is none).
	Unrecorded   int            `json:"unrecorded,omitempty"`
	UnrecordedBy map[string]int `json:"unrecorded_by,omitempty"`
}

// KeptEnded is what a kept.ended says.
type KeptEnded struct {
	Key   string    `json:"key"`
	Hosts []string  `json:"hosts"`
	For   []string  `json:"for"`
	Until time.Time `json:"until"`
}

// routeMethod is a method's shape; a route's path is checked by keptPathShape.
func routeMethod(m string) bool {
	if m == "" || len(m) > 20 {
		return false
	}
	for _, c := range m {
		if c < 'A' || c > 'Z' {
			return false
		}
	}
	return true
}

// checkRoute says what is wrong with a route as written, if anything.
func checkRoute(r Route) error {
	if !routeMethod(r.Method) {
		return fmt.Errorf("a route's method is a method in capitals (GET, PUT); got %q", r.Method)
	}
	p := strings.TrimSuffix(r.Path, "*")
	if strings.Contains(p, "*") || (p != r.Path && !strings.HasSuffix(p, "/")) {
		return fmt.Errorf("a route's path is exact, or a prefix written ending /* (no other *); got %q", r.Path)
	}
	if strings.ContainsAny(p, "%?#;\\") {
		return fmt.Errorf("a route's path is written plain: no %%, ?, #, ; or \\; got %q", r.Path)
	}
	if n, why := normalPath(p); why != "" || n != p {
		return fmt.Errorf("a route's path is a normal one (starting /, no // and no . or .. segment); got %q", r.Path)
	}
	return nil
}

// normalPath is the path a request asks for, read as a host would read it,
// or why it is refused: it does not normalise. raw is the request's target
// (the query, after ?, is not part of it and is cut here). Refused: a path
// not starting with /, a fragment, a byte outside printable ASCII, a
// backslash, a ; (a path's parameters, which some servers read as part of
// a segment), an encoded /, \, ., %, ;, ?, #, a control or a byte above
// ASCII, a malformed %, a // and a segment of dots alone (. .. ...).
// What it gives is the path decoded once.
func normalPath(raw string) (string, string) {
	path, _, _ := strings.Cut(raw, "?")
	if !strings.HasPrefix(path, "/") {
		return "", "it does not start with /"
	}
	var b strings.Builder
	for i := 0; i < len(path); i++ {
		c := path[i]
		switch {
		case c == '#':
			return "", "it has a fragment (#)"
		case c <= ' ' || c >= 0x7f:
			return "", "it has a control, a space or a byte outside ASCII"
		case c == '\\':
			return "", "it has a backslash"
		case c == ';':
			return "", "it has a ; (path parameters)"
		case c == '%':
			if i+2 >= len(path) {
				return "", "it has a % that encodes nothing"
			}
			v, err := strconv.ParseUint(path[i+1:i+3], 16, 8)
			if err != nil {
				return "", "it has a % that encodes nothing"
			}
			d := byte(v)
			if d <= ' ' || d >= 0x7f || strings.IndexByte(`/\.%;?#`, d) >= 0 {
				return "", fmt.Sprintf("it has an encoded %q (%s)", string(rune(d)), path[i:i+3])
			}
			b.WriteByte(d)
			i += 2
		default:
			b.WriteByte(c)
		}
	}
	p := b.String()
	if strings.Contains(p, "//") {
		return "", "it has an empty segment (//)"
	}
	for _, seg := range strings.Split(p, "/") {
		if seg != "" && strings.Trim(seg, ".") == "" {
			return "", "it has a segment of dots (" + seg + ")"
		}
	}
	return p, ""
}

// allows says whether a route lets a request with this method and
// (normal) path through.
func (r Route) allows(method, path string) bool {
	if method != r.Method {
		return false
	}
	if prefix, ok := strings.CutSuffix(r.Path, "*"); ok {
		return len(path) > len(prefix) && strings.HasPrefix(path, prefix)
	}
	return path == r.Path
}

// methodOverrides are the headers by which some servers take a request's
// method from the request instead of its line: a GET allowed must not be
// a DELETE to the host. A request that carries one, or a query parameter
// with "method" in its name, is refused where routes are named; and there
// the request's headers are held to keptHeaders besides.
var methodOverrides = []string{"x-http-method-override", "x-http-method", "x-method-override"}

// keptHeaders are the headers a request may carry where its credential
// names its routes, beside the credential's own header, the other kept
// credentials' headers of its host, and those the entry names (headers):
// what says how a body is shaped, what is accepted, and the proxy's own.
// Any other is refused: a host may take a path, a host or a method from a
// header (X-Original-URL, X-Forwarded-Host, an override), and a list of
// what is allowed ends the guessing of what a host honours.
var keptHeaders = []string{"accept", "accept-charset", "accept-encoding", "accept-language", "cache-control", "connection", "content-encoding",
	"content-language", "content-length", "content-type", "date", "expect", "if-match", "if-modified-since", "if-none-match", "if-range",
	"if-unmodified-since", "keep-alive", "pragma", "te", "traceparent", "tracestate", "transfer-encoding", "user-agent",
	"x-forwarded-for", "x-forwarded-proto", "x-request-id", "x-egress-host",
	// The proxy's own, set by it from the connection (not the caller's
	// word), and on its question to the meter.
	"x-envoy-external-address", "x-envoy-internal", "x-envoy-expected-rq-timeout-ms"}

// strayHeader is the first header of a request not on the list, if any.
func strayHeader(h map[string][]string, more []string) string {
	var stray []string
	for name := range h {
		n := strings.ToLower(name)
		if !slices.Contains(keptHeaders, n) && !slices.Contains(more, n) {
			stray = append(stray, n)
		}
	}
	slices.Sort(stray)
	if len(stray) == 0 {
		return ""
	}
	return stray[0]
}

// overridden says which override a request carries, if any.
func overridden(header func(string) string, rawQuery string) string {
	for _, h := range methodOverrides {
		if header(h) != "" {
			return "the header " + h
		}
	}
	for _, kv := range strings.FieldsFunc(rawQuery, func(r rune) bool { return r == '&' || r == ';' }) {
		raw, _, _ := strings.Cut(kv, "=")
		// Read as a host's framework reads it: decoded whole, + a space.
		name, err := url.QueryUnescape(raw)
		if err != nil {
			return "a query parameter whose name does not decode (" + strconvQuoteIfOdd(raw) + ")"
		}
		name = strings.ToLower(name)
		// Any name with "method" in it, however spelled around it: a list
		// of exact names is a guess at what a host honours.
		if strings.Contains(name, "method") {
			return "the query parameter " + strconvQuoteIfOdd(name)
		}
	}
	return ""
}

// keptRecords keeps what is recorded of kept credentials after the
// answer to the proxy: a use's answer, a refusal, an end. The put of a
// use is written by the Keeper before it answers, and not here.
type keptRecords struct {
	mu      sync.Mutex
	pending map[string]KeptUse // put, not yet answered, by grant
	queue   []keptEvent
	wake    chan struct{}
	ended   map[string]bool // told in this process, by key and until
	// The bounds on kept.refused: in a minute, RefusalsPerMinute of each
	// caller and RefusalsPerMinuteAll of all; past them the first of each
	// caller, key and kind of reason all the same; the rest in the meter's
	// log alone, counted into the next recorded, by whose.
	windowStart time.Time
	inWindow    int
	byCaller    map[string]int
	firsts      map[string]bool
	unrecorded  map[string]int
}

type keptEvent struct {
	typ, id, subject string
	at               time.Time
	v                any
}

// RefusalsPerMinute bounds the refusals of one caller recorded in the
// dispatcher's log in a minute, RefusalsPerMinuteAll all of them: an agent
// that asks again and again fills the meter's log, not the dispatcher's,
// and cannot keep another's refusals out of it.
const (
	RefusalsPerMinute    = 30
	RefusalsPerMinuteAll = 300
)

// AnswerWait is how long a use put on a request waits for the host's
// answer to be said by the proxy: after it, it is recorded with none. The
// proxy ends a kept request after five minutes (the chart's
// max_stream_duration), so an answer comes within it or not at all.
const AnswerWait = 6 * time.Minute

func (k *Keeper) records() *keptRecords {
	k.once.Do(func() {
		k.rec = &keptRecords{pending: map[string]KeptUse{}, wake: make(chan struct{}, 1), ended: map[string]bool{}}
	})
	return k.rec
}

func (k *Keeper) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}
	return time.Now()
}

func (k *Keeper) log() *slog.Logger {
	if k.Log != nil {
		return k.Log
	}
	return slog.Default()
}

func grantID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// enqueue puts a record in line for the dispatcher; the line is bounded,
// and what falls off is in the meter's log.
func (k *Keeper) enqueue(e keptEvent) bool {
	rec := k.records()
	rec.mu.Lock()
	// An end is always taken: it is what tells the owner to remove the
	// secret, and there is one a credential.
	if len(rec.queue) >= QueueBound && e.typ != TypeKeptEnded {
		rec.mu.Unlock()
		k.log().Error("a kept credential's record was not kept: too many wait to be sent", "type", e.typ, "id", e.id)
		return false
	}
	rec.queue = append(rec.queue, e)
	rec.mu.Unlock()
	select {
	case rec.wake <- struct{}{}:
	default:
	}
	return true
}

// QueueBound bounds the records waiting for the dispatcher (an end is
// taken past it); PendingBound the uses put on and not yet answered, past
// which a request is refused as one that cannot be put on record.
const (
	QueueBound   = 5000
	PendingBound = 10000
)

// ErrRecordRefused is a record the dispatcher refused for what it is (not
// for being away): sending it again would be refused again, so it is
// dropped, said in the log, and the line goes on.
var ErrRecordRefused = errors.New("the dispatcher refused the record")

// refused records a refusal, within the bound.
func (k *Keeper) refused(r KeptRefusal) {
	if k.Record == nil {
		return
	}
	rec := k.records()
	now := k.now()
	caller := r.Agent
	if caller == "" {
		caller = "address " + r.From
	}
	kind, _, _ := strings.Cut(r.Why, ":")
	first := caller + "|" + r.Key + "|" + kind
	rec.mu.Lock()
	if now.Sub(rec.windowStart) >= time.Minute || rec.byCaller == nil {
		rec.windowStart, rec.inWindow, rec.byCaller, rec.firsts = now, 0, map[string]int{}, map[string]bool{}
	}
	if (rec.inWindow >= RefusalsPerMinuteAll || rec.byCaller[caller] >= RefusalsPerMinute) && (rec.firsts[first] || len(rec.firsts) >= 200) {
		if rec.unrecorded == nil {
			rec.unrecorded = map[string]int{}
		}
		if len(rec.unrecorded) < 100 || rec.unrecorded[caller] > 0 {
			rec.unrecorded[caller]++
		} else {
			rec.unrecorded["others"]++
		}
		rec.mu.Unlock()
		return
	}
	rec.inWindow++
	rec.byCaller[caller]++
	rec.firsts[first] = true
	for _, n := range rec.unrecorded {
		r.Unrecorded += n
	}
	r.UnrecordedBy, rec.unrecorded = rec.unrecorded, nil
	rec.mu.Unlock()
	k.enqueue(keptEvent{typ: TypeKeptRefused, id: "kept/refused/" + grantID(), subject: subjectOf(r.Key), at: now, v: r})
}

// subjectOf is a record's subject: the key, where it is a key's shape.
func subjectOf(key string) string {
	if keptKey.MatchString(key) {
		return key
	}
	return "-"
}

// answered records the host's answer to a use, said by the proxy.
func (k *Keeper) answered(grant string, status int, said string) bool {
	rec := k.records()
	rec.mu.Lock()
	u, ok := rec.pending[grant]
	delete(rec.pending, grant)
	rec.mu.Unlock()
	if !ok {
		return false
	}
	u.Step, u.Status, u.Said = "answered", status, said
	k.log().Info("a kept credential's request was answered", "key", u.Key, "host", u.Host, "agent", u.Agent, "pod", u.Pod, "method", u.Method, "path", u.Path, "status", status, "said", said)
	k.enqueue(keptEvent{typ: TypeKeptUsed, id: "kept/answered/" + grant, subject: u.Key, at: k.now(), v: u})
	return true
}

// Run sends the records in line to the dispatcher, records with no answer
// the uses the proxy never said the answer of within AnswerWait, and tells
// of each kept credential whose until has passed, once in this process
// (the dispatcher's log takes it once: its ID is the key's and the
// until's). Until ctx ends, which the meter does after its listeners have
// drained (answers the proxy says while they drain are taken); then what
// is pending is recorded with no answer, and the line is sent for a few
// seconds more before Run returns.
func (k *Keeper) Run(ctx context.Context) {
	rec := k.records()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		k.sweep(false)
		k.send(ctx)
		select {
		case <-ctx.Done():
			k.sweep(true)
			fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			k.send(fctx)
			cancel()
			return
		case <-tick.C:
		case <-rec.wake:
		}
	}
}

// sweep records the uses with no answer past AnswerWait (all of them, when
// the meter ends) and the ends of kept credentials.
func (k *Keeper) sweep(ending bool) {
	rec := k.records()
	now := k.now()
	var lapsed []string
	rec.mu.Lock()
	for g, u := range rec.pending {
		if ending || now.Sub(u.Put) >= AnswerWait {
			lapsed = append(lapsed, g)
		}
	}
	rec.mu.Unlock()
	said := fmt.Sprintf("no answer seen within %s: the request may have been done (the caller went before the answer, or it was cut)", AnswerWait)
	if ending {
		said = "no answer seen: the meter ended first; the request may have been done"
	}
	for _, g := range lapsed {
		k.answered(g, 0, said)
	}
	for _, c := range k.Kept {
		if c.Until.IsZero() || now.Before(c.Until) {
			continue
		}
		id := "kept/ended/" + c.Key + "/" + c.Until.UTC().Format(time.RFC3339)
		rec.mu.Lock()
		told := rec.ended[id]
		rec.mu.Unlock()
		if !told && k.enqueue(keptEvent{typ: TypeKeptEnded, id: id, subject: c.Key, at: c.Until, v: KeptEnded{Key: c.Key, Hosts: c.Hosts, For: c.For, Until: c.Until.UTC()}}) {
			rec.mu.Lock()
			rec.ended[id] = true
			rec.mu.Unlock()
			k.log().Warn("a kept credential has ended: it is put on nothing now, and the owner is told", "key", c.Key, "until", c.Until.UTC().Format(time.RFC3339))
		}
	}
}

// send writes the line to the dispatcher, in order, until it fails.
func (k *Keeper) send(ctx context.Context) {
	if k.Record == nil {
		return
	}
	rec := k.records()
	for ctx.Err() == nil {
		rec.mu.Lock()
		if len(rec.queue) == 0 {
			rec.mu.Unlock()
			return
		}
		e := rec.queue[0]
		rec.mu.Unlock()
		if err := k.Record(ctx, e.typ, e.id, e.subject, e.at, e.v); err != nil {
			if !errors.Is(err, ErrRecordRefused) {
				k.log().Warn("a kept credential's record waits for the dispatcher", "type", e.typ, "id", e.id, "error", err)
				return
			}
			k.log().Error("a kept credential's record was refused by the dispatcher and is dropped", "type", e.typ, "id", e.id, "error", err)
		}
		rec.mu.Lock()
		rec.queue = rec.queue[1:]
		rec.mu.Unlock()
	}
}

// queryNames are the names of a query's parameters, decoded where they
// decode, each once, at most twenty, each cut to forty bytes.
func queryNames(rawQuery string) []string {
	var names []string
	for _, kv := range strings.FieldsFunc(rawQuery, func(r rune) bool { return r == '&' || r == ';' }) {
		raw, _, _ := strings.Cut(kv, "=")
		name, err := url.QueryUnescape(raw)
		if err != nil {
			name = raw
		}
		if len(name) > 40 {
			name = name[:40]
		}
		name = strconvQuoteIfOdd(name)
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
		if len(names) == 20 {
			break
		}
	}
	return names
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
