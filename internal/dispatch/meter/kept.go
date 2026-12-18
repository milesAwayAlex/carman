package meter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"carman/internal/dispatch/message"
)

// A credential kept for named agents (ADR
// 0085). The egress proxy puts a host's
// credential on every agent's request to that host. One that only some
// agents may use, the owner's own token for a service, say, is kept here
// and not by the proxy: the proxy asks the meter, for each request that
// asks for it, whether the pod the request came from is an agent the
// credential is kept for, and puts on the request what the meter answers.
//
// A request asks by sending, where the credential would be, a placeholder
// that names it: "Bearer held-by-the-egress-proxy.KEY". A request that
// does not ask is not shown to the meter and gets what every agent gets.

// AskPrefix starts the placeholder that asks for a kept credential; the
// credential's key follows.
const AskPrefix = "held-by-the-egress-proxy."

// Kept is one credential kept for named agents.
type Kept struct {
	// Key names it: in the placeholder, and its file in Dir.
	Key string `json:"key"`
	// Hosts are the hosts it is for: put on a request to one of them, and
	// never to another (ADR new-kept-limits: several hosts may share one
	// key).
	Hosts []string `json:"hosts"`
	// Host is one host, as the list was written before Hosts: taken as
	// Hosts of one.
	Host string `json:"host,omitempty"`
	// Header is the header it is put in; Authorization unless said.
	Header string `json:"header,omitempty"`
	// For are the agents whose pods may have it on a request.
	For []string `json:"for"`
	// Allow, where it names any, are the only requests it is put on
	// (ADR new-kept-limits).
	Allow []Route `json:"allow,omitempty"`
	// Until, where set, is when it ends: from then on it is put on
	// nothing.
	Until time.Time `json:"until,omitzero"`
	// Headers are header names, in lower case, a request may carry beside
	// keptHeaders where Allow names routes.
	Headers []string `json:"headers,omitempty"`
}

var keptKey = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ParseKept reads the meter's list of kept credentials, a JSON array.
func ParseKept(raw string) ([]Kept, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	// Read strictly: a word it does not know (allow mistyped) would make a
	// limited credential an unlimited one.
	var list []Kept
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&list); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for i, k := range list {
		if k.Host != "" && !slices.Contains(k.Hosts, k.Host) {
			k.Hosts = append(k.Hosts, k.Host)
		}
		k.Host = ""
		switch {
		case !keptKey.MatchString(k.Key):
			return nil, fmt.Errorf("a kept credential's key is lowercase letters, digits and dashes; got %q", k.Key)
		case seen[k.Key]:
			return nil, fmt.Errorf("two kept credentials have the key %s", k.Key)
		case len(k.Hosts) == 0 || slices.Contains(k.Hosts, ""):
			return nil, fmt.Errorf("the kept credential %s names no host", k.Key)
		case len(k.For) == 0:
			return nil, fmt.Errorf("the kept credential %s is kept for nobody", k.Key)
		}
		if k.Allow != nil && len(k.Allow) == 0 {
			return nil, fmt.Errorf("the kept credential %s names an empty list of routes (leave allow out for any)", k.Key)
		}
		for _, h := range k.Headers {
			if h == "" || h != strings.ToLower(h) || strings.ContainsAny(h, " :\r\n") {
				return nil, fmt.Errorf("the kept credential %s: headers are names in lower case; got %q", k.Key, h)
			}
		}
		for _, r := range k.Allow {
			if err := checkRoute(r); err != nil {
				return nil, fmt.Errorf("the kept credential %s: %w", k.Key, err)
			}
		}
		seen[k.Key] = true
		if k.Header == "" {
			k.Header = "Authorization"
		}
		list[i] = k
	}
	return list, nil
}

// Keeper answers the proxy's question about a request that asks for a
// kept credential. It is asked over a socket only the proxy's container
// shares, in the shape of the proxy's own check (an HTTP request with the
// asking request's headers): what it answers with 200 carries the
// credential in the header the proxy is to set; anything else refuses,
// and its words go back to the caller.
type Keeper struct {
	Kept []Kept
	// Dir holds each credential's value in a file named for its key: the
	// whole header value, read at every question, so that a changed one
	// is taken up at once.
	Dir string
	// Identify says whose pod has an address now.
	Identify func(ctx context.Context, ip string) (message.Caller, bool)
	// HostHeader is where the proxy says which host the request is to
	// (x-egress-host): the listener's own, not what the request claims.
	HostHeader string
	// PathPrefix is what the proxy puts before the request's own path in
	// its question (/kept unless said).
	PathPrefix string
	// Record writes an event to the dispatcher's log. A use is written
	// before the credential is put on, and with no Record, or a Record
	// that fails, it is not put on (ADR new-kept-limits).
	Record func(ctx context.Context, typ, id, subject string, at time.Time, v any) error
	Now    func() time.Time
	Log    *slog.Logger

	once sync.Once
	rec  *keptRecords
}

const keptRefusal = "the egress proxy refuses to put a credential on this request: "

// KeptWait is how long the meter takes at most to know whose pod asks: a
// pod that has just started is waited for. The proxy waits longer for the
// answer (the chart: ten seconds).
const KeptWait = 8 * time.Second

// RecordWait is how long the meter waits for the dispatcher to take a
// use's record before it refuses the request (within the proxy's ten
// seconds, after KeptWait at most).
const RecordWait = 1500 * time.Millisecond

// The proxy says a host's answer to a request a kept credential was put
// on at AnsweredPath, with the grant the meter gave in GrantHeader and the
// status in StatusHeader. GrantHeader is in the meter's yes, and the proxy
// keeps it as the request's metadata, never on the request it sends.
const (
	AnsweredPath = "/answered"
	GrantHeader  = "x-egress-kept-grant"
	StatusHeader = "x-egress-status"
)

func (k *Keeper) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.RequestURI == AnsweredPath {
		k.serveAnswered(w, r)
		return
	}
	log := k.log()
	hostHeader := k.HostHeader
	if hostHeader == "" {
		hostHeader = "x-egress-host"
	}
	host := r.Header.Get(hostHeader)
	// The proxy appends the address the tunnel came from; whatever the
	// request itself claimed is before it: the last element of the last
	// line, should there be more than one.
	from := ""
	if lines := r.Header.Values("X-Forwarded-For"); len(lines) > 0 {
		from = lines[len(lines)-1]
		if i := strings.LastIndex(from, ","); i >= 0 {
			from = from[i+1:]
		}
		from = strings.TrimSpace(from)
	}
	// The request's own method and target, as the proxy passed them: the
	// prefix taken off, never decoded or cleaned by this server.
	prefix := k.PathPrefix
	if prefix == "" {
		prefix = "/kept"
	}
	method := r.Method
	target, prefixed := strings.CutPrefix(r.RequestURI, prefix)
	if !prefixed {
		target = ""
	}
	said := func(p string) string { // a path as it is said back and recorded
		if len(p) > 200 {
			p = p[:200] + "..."
		}
		return strconvQuoteIfOdd(p)
	}
	rawPath, rawQuery, _ := strings.Cut(target, "?")
	refusal := KeptRefusal{Host: host, From: from, Method: said(method), Path: said(rawPath)}
	// A refusal tells the caller little: not which keys are kept, nor for
	// whom. The meter's log has the whole of it, and the dispatcher's
	// log a record (bounded).
	deny := func(key, says, why string) {
		log.Warn("a kept credential was refused", "key", key, "host", host, "from", from, "agent", refusal.Agent, "method", refusal.Method, "path", refusal.Path, "why", why)
		refusal.Key, refusal.Why = key, why
		k.refused(refusal)
		refuse(w, http.StatusForbidden, "permission_error", keptRefusal+says)
	}
	// Which one is asked for: the placeholder, in any header a kept
	// credential of this host goes in.
	var kept *Kept
	asked := ""
	for i := range k.Kept {
		if !slices.Contains(k.Kept[i].Hosts, host) {
			continue
		}
		v := strings.TrimSpace(r.Header.Get(k.Kept[i].Header))
		if rest, ok := strings.CutPrefix(v, "Bearer "); ok {
			v = strings.TrimSpace(rest)
		}
		key, ok := strings.CutPrefix(v, AskPrefix)
		if !ok {
			continue
		}
		asked = key
		if key == k.Kept[i].Key {
			kept = &k.Kept[i]
			break
		}
	}
	// What was asked for, as it is said back and logged: a key's shape, or not at all.
	name := asked
	if !keptKey.MatchString(name) {
		name = "(not a key's name)"
	}
	switch {
	case host == "":
		deny(name, "the proxy did not say which host it is for", "no host")
		return
	case asked == "":
		deny("", "it asks for none by name (a placeholder "+AskPrefix+"KEY where the credential goes)", "no key asked for")
		return
	}
	// The same words whether no such key is kept or it is kept for others.
	notYours := func(agent string) string {
		return fmt.Sprintf("%s is not a credential kept for agent %s at this host", name, agent)
	}
	who, ok := message.Caller{}, false
	if net.ParseIP(from) != nil && k.Identify != nil {
		// Less than the proxy waits for this answer.
		ctx, cancel := context.WithTimeout(r.Context(), KeptWait)
		who, ok = k.Identify(ctx, from)
		cancel()
	}
	if !ok || who.Agent == "" {
		deny(name, "the pod at "+orUnknown(from)+" is not known to be an agent's pod", "not an agent's pod, or not surely")
		return
	}
	refusal.Agent, refusal.Pod = who.Agent, who.Pod
	if kept == nil {
		deny(name, notYours(who.Agent), "no such key is kept for "+host)
		return
	}
	if !slices.Contains(kept.For, who.Agent) {
		deny(name, notYours(who.Agent), fmt.Sprintf("kept for %s; this is a pod of agent %s", strings.Join(kept.For, ", "), who.Agent))
		return
	}
	// Its own agent asks: from here a refusal says which key, method and
	// path, and why (ADR new-kept-limits).
	now := k.now()
	if !kept.Until.IsZero() && !now.Before(kept.Until) {
		why := "it ended at " + kept.Until.UTC().Format(time.RFC3339) + " and is put on nothing since"
		deny(kept.Key, fmt.Sprintf("%s %s %s: %s", kept.Key, refusal.Method, refusal.Path, why), "ended: "+why)
		return
	}
	path := rawPath
	if !prefixed {
		deny(kept.Key, kept.Key+": the proxy's question has no path", "the question's path is not under "+prefix)
		return
	}
	if len(kept.Allow) > 0 {
		n, bad := normalPath(rawPath)
		if bad != "" {
			deny(kept.Key, fmt.Sprintf("%s %s %s: the path does not normalise: %s", kept.Key, refusal.Method, refusal.Path, bad), "the path does not normalise: "+bad)
			return
		}
		path = n
		refusal.Path = said(n)
		if o := overridden(r.Header.Get, rawQuery); o != "" {
			deny(kept.Key, fmt.Sprintf("%s %s %s: the request names another method by %s", kept.Key, refusal.Method, refusal.Path, o), "a method override: "+o)
			return
		}
		// The credentials' own headers of this host, and the entry's own.
		more := slices.Clone(kept.Headers)
		for _, c := range k.Kept {
			if slices.Contains(c.Hosts, host) {
				more = append(more, strings.ToLower(c.Header))
			}
		}
		if h := strayHeader(r.Header, more); h != "" {
			deny(kept.Key, fmt.Sprintf("%s %s %s: the request carries the header %s, which is not among those it may (the entry's headers names more)", kept.Key, refusal.Method, refusal.Path, strconvQuoteIfOdd(h)), "a header not allowed: "+strconvQuoteIfOdd(h))
			return
		}
		if !slices.ContainsFunc(kept.Allow, func(a Route) bool { return a.allows(method, n) }) {
			deny(kept.Key, fmt.Sprintf("%s %s %s: not among the requests %s may be put on", kept.Key, refusal.Method, refusal.Path, kept.Key), "not among its routes")
			return
		}
	}
	value, err := os.ReadFile(filepath.Join(k.Dir, kept.Key))
	held := strings.TrimSpace(string(value))
	if err != nil || held == "" || strings.ContainsAny(held, "\r\n") {
		if err == nil {
			err = errors.New("its file is empty, or more than one line")
		}
		log.Error("a kept credential could not be read", "key", kept.Key, "error", err)
		refuse(w, http.StatusForbidden, "permission_error", keptRefusal+"the proxy has no value for "+kept.Key+" (the installation's secret lacks it)")
		return
	}
	// On record before it is put on: no record, no use.
	use := KeptUse{Step: "put", Grant: grantID(), Key: kept.Key, Host: host, Agent: who.Agent, Pod: who.Pod, Method: refusal.Method, Path: said(path), Put: now,
		Query: queryNames(rawQuery)}
	if use.Path != path {
		use.PathSHA, use.PathLen = digest(path), len(path)
	}
	if rawQuery != "" {
		use.QuerySHA = digest(rawQuery)
	}
	if k.Record == nil {
		log.Error("a kept credential was not put on a request: its use cannot be put on record (no dispatcher)", "key", kept.Key, "agent", who.Agent)
		refuse(w, http.StatusTooManyRequests, "rate_limit_error", keptRefusal+"its use cannot be put on record here (the meter has no dispatcher)")
		return
	}
	rec := k.records()
	rec.mu.Lock()
	waiting := len(rec.pending)
	rec.mu.Unlock()
	if waiting >= PendingBound {
		log.Error("a kept credential was not put on a request: too many uses wait for their answers", "key", kept.Key, "agent", who.Agent, "pending", waiting)
		refuse(w, http.StatusTooManyRequests, "rate_limit_error", keptRefusal+"too many of its uses wait for their answers to be put on record; asked again later, it may pass")
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), RecordWait)
	err = k.Record(rctx, TypeKeptUsed, "kept/put/"+use.Grant, kept.Key, now, use)
	cancel()
	if err != nil {
		log.Error("a kept credential was not put on a request: the dispatcher did not take the record of its use", "key", kept.Key, "agent", who.Agent, "error", err)
		refuse(w, http.StatusTooManyRequests, "rate_limit_error", keptRefusal+"its use could not be put on record just now (the dispatcher did not answer); asked again, it may pass")
		return
	}
	rec.mu.Lock()
	rec.pending[use.Grant] = use
	rec.mu.Unlock()
	log.Info("a kept credential was put on a request", "key", kept.Key, "host", host, "agent", who.Agent, "pod", who.Pod, "method", use.Method, "path", use.Path, "grant", use.Grant)
	w.Header().Set(kept.Header, held)
	w.Header().Set(GrantHeader, use.Grant)
	w.WriteHeader(http.StatusOK)
}

// serveAnswered takes the proxy's word of a host's answer to a request a
// kept credential was put on: the grant the meter gave, and the status.
func (k *Keeper) serveAnswered(w http.ResponseWriter, r *http.Request) {
	grant := r.Header.Get(GrantHeader)
	status, err := strconv.Atoi(r.Header.Get(StatusHeader))
	if r.Method != http.MethodPost || err != nil || status < 100 || status > 599 {
		http.Error(w, "a grant and a status", http.StatusBadRequest)
		return
	}
	if !k.answered(grant, status, "") {
		k.log().Warn("the proxy said an answer to a grant the meter does not hold (given before the meter started, or said twice)", "grant", strconvQuoteIfOdd(grant), "status", status)
		http.Error(w, "no such grant", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// strconvQuoteIfOdd is a string as it is said and recorded: as it is
// where it is printable ASCII, quoted where it is not.
func strconvQuoteIfOdd(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] < ' ' || s[i] >= 0x7f || s[i] == '"' {
			return strconv.QuoteToASCII(s)
		}
	}
	return s
}
