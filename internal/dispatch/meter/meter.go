// Package meter is what the egress proxy puts between an agent and the
// model's API (ADR 0050). For each request it says which agent's pod is
// asking, from the address the request came from, and refuses one that is
// no agent's; puts the installation's credential on it, so that no agent
// holds it; and adds up what the request used from the API's own answer,
// by agent, pod and model, as the answer passes. What it adds up reaches
// the dispatcher's log as model.usage events, a few per run, never one per
// request.
//
// Nothing here may slow an answer or fail a request for its own sake: the
// answer is passed on as it comes, each piece as soon as it arrives, and
// reading usage from it is a side look that gives up quietly.
package meter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"carman/internal/dispatch/message"
)

// TypeModelUsage is the event a meter emits: what one agent's pod used of
// one model over a stretch of time, as the API answered it.
const TypeModelUsage = "model.usage"

// Proxy is the meter in front of the model's API.
type Proxy struct {
	// Upstream is the model's API, for example https://api.anthropic.com.
	Upstream  *url.URL
	Transport http.RoundTripper
	// Credential is the value of the Authorization header to send, asked
	// for once per request: a request keeps the one it started with.
	Credential func() (string, error)
	// Accounts, when set, chooses the credential among several accounts'
	// in place of Credential, and is told each answer's standing.
	Accounts *Accounts
	// Identify says whose pod has an address now.
	Identify func(ctx context.Context, ip string) (message.Caller, bool)
	// CallerHeader is the header in which the proxy in front of the meter
	// says where the request came from. Whatever the agent sent in it is
	// replaced there, before the request reaches the meter.
	CallerHeader string
	// Direct takes the caller's address from the connection itself: for a
	// listener that callers reach with no proxy in front (trials, ADR
	// 0065). CallerHeader is then not read.
	Direct bool
	// Admit, when set, says whether this caller's request may go on, after
	// it is known whose it is and which model it asks for (empty when the
	// request names none); an error is the reason it may not.
	Admit  func(who message.Caller, model string, metered bool) error
	Ledger *Ledger
	Log    *slog.Logger
	// Shapes logs the names of what passes (headers, events, fields of
	// usage), never their values: how the harness and the API were looked
	// at when this was built.
	Shapes bool
	// Observer reads the account's standing from the answers' headers;
	// nil reads none.
	Observer *Observer
	// Budget holds agents to their limits at the proxy; nil holds none.
	Budget *Budget
	// Spent, when set, is told what each answer used: trials' limits.
	Spent func(who message.Caller, tokens map[string]int64)
	// Bindings, when set, binds sessions to accounts (ADR
	// 0088). In shadow it works out which account
	// each session would be on and records it, and changes nothing about
	// which account a request goes out on. Live, a session's requests go
	// out on its binding's account, and one the API refuses for a limit is
	// sent again on the account the session moves to.
	Bindings *Bindings
	// ReadingAgent is the agent whose requests may name the account they
	// go out on, in AccountHeader: the job that reads each account's
	// standing (ADR 0088). The agent is the one
	// the meter knows the caller's pod to be, never one a request claims.
	// Such a request binds no session and is placed nowhere; its answer's
	// standing is taken as any answer's. The header is taken off every
	// request, whoever sent it, and honoured for no other agent.
	ReadingAgent string
	// Sure is Identify for a decision that must not rest on an old table
	// of the pods: a request that names its account is followed only when
	// Sure says the caller is the reading agent's pod (a pod given the
	// address of a reading pod that has just ended is not it). Nil: no
	// request's word on the account is followed.
	Sure func(ctx context.Context, ip string) (message.Caller, bool)
	// AccountHeader is that header (X-Egress-Account when empty).
	AccountHeader string
	// Proofs, when set and armed, forges the standing on the answers of
	// one named session (the proof switch, proof.go). Nil, or nothing
	// armed: nothing.
	Proofs *Proofs
	// MostKept is the longest request kept whole to be sent again (4 MiB
	// when zero), and MostKeptAll how much is kept of all requests under
	// way together (64 MiB): beyond either a request is passed on as it
	// comes, and a refusal of it reaches the caller.
	MostKept, MostKeptAll int64

	kept atomic.Int64

	once sync.Once
	like atomic.Pointer[http.Header]
	rp   *httputil.ReverseProxy
}

type ctxKey struct{}

type request struct {
	account    string // the account whose credential it goes out on, when there are several
	who        message.Caller
	credential string
	metered    bool
	session    string
	sniff      *sniffer
	// would is the account the request goes out on by its session's
	// binding (in shadow: would have), and model the one it named at first.
	would, model string
	// asked is what the bindings were asked of it; body the request whole,
	// when it is kept to be sent again; noted says its answer's standing
	// was taken already; again that it was sent a second time.
	asked Asked
	body  []byte
	noted bool
	again bool
	// sent is when it was sent on, by the bindings' clock: an answer says
	// of an account's rest only what came after the rest began.
	sent time.Time
	// reading says it is a request of the reading agent that named its
	// account: no binding was asked for it.
	reading bool
	// side says it is not of its session's main thread (a subagent's, a
	// helper's, the compaction's own): the harness said so. class is what
	// it said the request is, where it said.
	side  bool
	class string
}

func (p *Proxy) accountHeader() string {
	if p.AccountHeader != "" {
		return p.AccountHeader
	}
	return "X-Egress-Account"
}

func (p *Proxy) log() *slog.Logger {
	if p.Log != nil {
		return p.Log
	}
	return slog.Default()
}

// metered says whether a request's answer says what it used: a message,
// streamed or not, and the harness's keepalive of a prompt cache, which
// is counted as one. Counting tokens, batches and the rest do not.
func metered(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	p := plainPath(r)
	return p == "/v1/messages" || p == "/v1/messages/cache_touch"
}

// touch says a request is the harness's keepalive of a prompt cache: it
// binds no session and is not its main conversation.
func touch(r *http.Request) bool {
	return r.Method == http.MethodPost && plainPath(r) == "/v1/messages/cache_touch"
}

// plainPath is a request's path, decoded, with one trailing slash taken
// off, or "" when it has dots or doubled slashes and the API might read
// it as another. An escaped path is taken as it decodes.
func plainPath(r *http.Request) string {
	p := r.URL.Path
	if p == "" || path.Clean(p) != strings.TrimSuffix(p, "/") && p != "/" {
		return ""
	}
	if p != "/" {
		p = strings.TrimSuffix(p, "/")
	}
	return p
}

// unknown says why the meter does not pass a request, if it does not.
// It passes a message (metered), counting tokens (which spends nothing),
// the harness's own requests (under /api/), and reads. Anything else may
// spend without an answer the meter counts (batches, an older endpoint, a
// path the API reads as a message's in another spelling), so it is
// refused (ADR 0113).
func unknown(r *http.Request) string {
	p := plainPath(r)
	switch {
	case p == "":
		return "the path " + r.URL.EscapedPath() + " has dots or doubled slashes"
	case metered(r) || p == "/v1/messages/count_tokens" && r.Method == http.MethodPost:
		return ""
	case strings.EqualFold(p, "/v1/messages") || strings.HasPrefix(strings.ToLower(p), "/v1/messages/"):
		// Batches, or a message in another spelling or by another method.
		return r.Method + " " + p + " is not a message it counts"
	case r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions:
		return ""
	case strings.HasPrefix(p, "/api/"):
		return ""
	}
	return r.Method + " " + p + " is not a request it knows to spend nothing"
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.once.Do(p.build)
	ip := strings.TrimSpace(r.Header.Get(p.CallerHeader))
	if p.Direct {
		ip, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	who, ok := message.Caller{}, false
	if ip != "" {
		who, ok = p.Identify(r.Context(), ip)
	}
	if !ok || who.Agent == "" {
		p.Ledger.refuse(ip, who.Pod)
		p.log().Warn("refused: not an agent's pod", "from", ip, "pod", who.Pod, "path", r.URL.Path)
		refuse(w, http.StatusPaymentRequired, "permission_error", NotAgents(ip))
		return
	}
	// Who the account is: the meter's own fixed answer, never the API's,
	// in whatever case or method it is asked (identity.go); counted as
	// the API's refusal of it was.
	if scopes, ok := accountCall(r); ok {
		p.Ledger.add(who, "", func(t *Record) { t.Requests++; t.Side++; t.SideErrors++ })
		answerAccount(w, scopes)
		return
	}
	if why := unknown(r); why != "" {
		p.Ledger.add(who, "", func(t *Record) { t.Requests++; t.Unpassed++ })
		p.log().Warn("refused: not a request the meter passes", "agent", who.Agent, "pod", who.Pod, "method", r.Method, "path", r.URL.EscapedPath())
		refuse(w, http.StatusPaymentRequired, "permission_error", Unpassed(why))
		return
	}
	if p.Admit != nil {
		model, err := askedModel(r)
		if err == nil {
			err = p.Admit(who, model, metered(r))
		}
		if err != nil {
			if metered(r) {
				p.Ledger.add(who, askedFor(model), func(t *Record) { t.Requests++; t.Errors++ })
			} else {
				p.Ledger.add(who, "", func(t *Record) { t.Requests++; t.Side++; t.SideErrors++ })
			}
			p.log().Warn("refused: not admitted", "agent", who.Agent, "pod", who.Pod, "reason", err)
			refuse(w, http.StatusPaymentRequired, "permission_error", NotAdmitted(err))
			return
		}
	}
	if metered(r) {
		if why, over := p.Budget.Over(who); over {
			p.Ledger.add(who, "", func(t *Record) { t.Requests++; t.OverBudget++ })
			p.log().Warn("refused: over its budget", "agent", who.Agent, "pod", who.Pod)
			refuse(w, http.StatusPaymentRequired, "billing_error", why)
			return
		}
	}
	account, cred, err := "", "", error(nil)
	model, small := "", false
	// The account a request names: not sent on, and honoured only for the
	// agent that reads the accounts, as the meter knows the pod to be.
	named := strings.TrimSpace(r.Header.Get(p.accountHeader()))
	r.Header.Del(p.accountHeader())
	reading := false
	switch {
	case named == "":
	case p.Accounts == nil:
		// One credential: there is no account to name.
		named = ""
	case p.ReadingAgent == "" || who.Agent != p.ReadingAgent:
		p.log().Warn("a request named the account to go out on, which only the agent that reads the accounts may: it goes as any other", "agent", who.Agent, "pod", who.Pod)
		named = ""
	default:
		// The reading agent's, by the table of pods as it is: followed
		// only when the cluster says so now.
		sure, ok := message.Caller{}, false
		if p.Sure != nil {
			sure, ok = p.Sure(r.Context(), ip)
		}
		if !ok || sure.Agent != p.ReadingAgent || sure.PodUID != who.PodUID {
			p.log().Warn("a request named the account to go out on, and its pod is not surely the reading agent's now: it goes as any other", "agent", who.Agent, "pod", who.Pod)
			named = ""
		}
	}
	// The request's model: by it a model whose own limit is spent on the
	// account held goes out on another, and a refusal is counted as its.
	model, small = peekMessage(r)
	if p.Accounts != nil {
		if named != "" {
			c, known := p.Accounts.CredentialOf(named)
			if !known {
				p.Ledger.add(who, askedFor(model), func(t *Record) { t.Requests++; t.Errors++ })
				refuse(w, http.StatusBadRequest, "invalid_request_error", "the egress proxy has no account for the model named as this request names one")
				return
			}
			account, cred, reading = named, c, true
		} else {
			account, cred, err = p.Accounts.UseForAgent(who.Agent, model)
		}
	} else {
		cred, err = p.Credential()
	}
	if err != nil || cred == "" {
		p.log().Error("the model's credential cannot be read", "error", err)
		refuse(w, http.StatusBadGateway, "api_error", "the egress proxy has no credential for the model")
		return
	}
	if p.Shapes {
		p.log().Info("shape: request", "agent", who.Agent, "method", r.Method, "path", r.URL.Path,
			"query", names(r.URL.Query()), "headers", names(r.Header), "content_type", r.Header.Get("Content-Type"))
	}
	// The harness names its session on each request: the agent's own word,
	// kept beside the proxy's, to find a conversation by.
	rq := &request{who: who, credential: cred, account: account, metered: metered(r), session: r.Header.Get("X-Claude-Code-Session-Id"), model: model, reading: reading,
		class: strings.ToLower(r.Header.Get("X-Claude-Code-Request-Class"))}
	if p.Bindings.OfAnother(rq.session, who.Agent) {
		// Another agent's session: its binding is not this request's.
		p.log().Warn("a request names a session bound for another agent: it goes as if it named none", "agent", who.Agent, "session", rq.session)
		rq.session = ""
	}
	// A cache's keepalive is counted, as a side request of its session.
	rq.side = touch(r)
	if reading {
		// A reading: no session is bound by it and none is placed. Its
		// answer says how the account stands, a resting one too.
		rq.sent = p.Bindings.Sent()
	} else if p.Bindings != nil && p.Accounts != nil {
		_, held := p.Accounts.HeldFor(who.Agent)
		rq.asked = Asked{Session: rq.session, Agent: who.Agent, Model: model, Message: rq.metered && model != "" && !small && !touch(r),
			Hour: strings.Contains(strings.Join(r.Header.Values("Anthropic-Beta"), ","), "extended-cache-ttl"), Actual: account, Held: held,
			// What the harness says of the request itself, where it does.
			Compacting: strings.EqualFold(r.Header.Get("X-Claude-Code-Request-Class"), "compaction") || r.Header.Get("X-Claude-Code-Compaction") != "",
			Compacted:  r.Header.Get("X-Claude-Code-Context-Compacted") != "",
			Class:      strings.ToLower(r.Header.Get("X-Claude-Code-Request-Class"))}
		// A subagent's, a helper's or the compaction's own request has the
		// session's id and another prompt: the session's size is its main
		// thread's (the harness says which a request is; where it does
		// not, every request of the session's model counts).
		if class := strings.ToLower(r.Header.Get("X-Claude-Code-Request-Class")); class != "" && class != "main" {
			rq.side = true
		}
		if rq.asked.Compacting && rq.session != "" {
			p.log().Info("a session's harness is compacting: its request says so", "agent", who.Agent, "session", rq.session, "how", r.Header.Get("X-Claude-Code-Compaction"))
		}
		if p.Bindings.Live && rq.metered && rq.session != "" && !held {
			// Kept whole, where it is not too long, to be sent again if
			// the account it goes out on refuses it for a limit.
			defer p.keep(r, rq)()
			rq.asked.Kept = rq.body != nil
		}
		rq.sent = p.Bindings.Sent()
		rq.would = p.Bindings.Ask(rq.asked)
		if p.Bindings.Live && rq.would != Unbound {
			// Live: the request goes out on its session's account.
			if c, ok := p.Accounts.CredentialOf(rq.would); ok {
				rq.account, rq.credential = rq.would, c
			} else {
				rq.would = Unbound
			}
		}
	}
	if rq.metered && r.Body != nil && r.Body != http.NoBody {
		rq.sniff = &sniffer{body: r.Body}
		r.Body = rq.sniff
	}
	// The answer may start before the request is all sent on (its body's
	// last read, for its end, comes after the API has it): writing the
	// answer must not close the body under the meter, which cut the answer.
	_ = http.NewResponseController(w).EnableFullDuplex()
	p.rp.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, rq)))
}

// Every refusal of the meter's is a 402: the harness shows it once, as what
// it says (a 403 it shows as a failed login, a 429 as the plan's limit, and
// a 400 it tries again; ADR 0064). Its words start with refusalPrefix.
const refusalPrefix = "the egress proxy refuses this call to the model: "

// NotAgents is the refusal of a caller that is no agent's pod.
func NotAgents(ip string) string {
	return refusalPrefix + "the pod at " + orUnknown(ip) + " is not an agent's pod (the model's credential is not the fault: the proxy holds it)"
}

// Unpassed is the refusal of a request the meter does not pass: one that
// may spend and that it would not count.
func Unpassed(why string) string {
	return refusalPrefix + why + "; it passes messages (POST /v1/messages), counting tokens, the harness's own requests (/api/) and reads"
}

// NotAdmitted is the refusal of a request the installation does not allow.
func NotAdmitted(err error) string { return refusalPrefix + err.Error() }

func orUnknown(s string) string {
	if s == "" {
		return "an unknown address"
	}
	return s
}

// refuse answers as the model's API answers an error, so that the harness
// shows it as it would show the API's own.
func refuse(w http.ResponseWriter, code int, kind, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": kind, "message": msg}})
}

// Like are the headers by which the latest agent's call said what it is
// (the API's version, its betas, the harness), for a call of the meter's
// own to be taken as theirs are; nil before any.
func (p *Proxy) Like() http.Header {
	if h := p.like.Load(); h != nil {
		return h.Clone()
	}
	return nil
}

// keep reads a request whole, to be sent again, unless it is too long or
// too much is kept already; it gives what forgets it when the request is
// over.
func (p *Proxy) keep(r *http.Request, rq *request) func() {
	most, all := p.MostKept, p.MostKeptAll
	if most <= 0 {
		most = 4 << 20
	}
	if all <= 0 {
		all = 64 << 20
	}
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength > most {
		return func() {}
	}
	// Room for it is taken before it is read, as long as it says it is,
	// or the longest it may be: requests that come together cannot all
	// find room that only one of them has.
	room := r.ContentLength
	if room <= 0 {
		room = most
	}
	if p.kept.Add(room) > all {
		p.kept.Add(-room)
		return func() {}
	}
	buf, err := io.ReadAll(io.LimitReader(r.Body, most+1))
	body := r.Body
	if err != nil || int64(len(buf)) > most {
		// Too long, or it did not all come: passed on as it comes.
		p.kept.Add(-room)
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(buf), body), body}
		return func() {}
	}
	_ = body.Close()
	r.Body, r.ContentLength, r.TransferEncoding = io.NopCloser(bytes.NewReader(buf)), int64(len(buf)), nil
	rq.body = buf
	p.kept.Add(int64(len(buf)) - room)
	return func() { p.kept.Add(-int64(len(buf))) }
}

// note takes an answer's standing: for the readings, for the accounts,
// and for the bindings, which rest an account the API refused and move
// the session.
func (p *Proxy) note(rq *request, status int, h http.Header) {
	asked := rq.sniff.model()
	if rq.metered && (asked != "" || status/100 != 2) {
		p.Observer.ObserveOn(rq.account, asked, rq.who.Agent, status, h)
	}
	if rq.metered && p.Accounts != nil {
		li, ok := ReadHeaders(h)
		if ok {
			p.Accounts.SawFor(rq.account, asked, li)
		}
		p.Bindings.Answered(Answered{Session: rq.session, Agent: rq.who.Agent, Model: or(asked, rq.model), Would: rq.would,
			Actual: rq.account, Status: status, Info: li, Said: ok, Sent: rq.sent, Reading: rq.reading, Compacting: rq.asked.Compacting})
	}
}

// sendingAgain is the meter's way out to the API, with one thing added
// where bindings decide: a request the API refuses for a limit of its
// account is sent once more, on the account its session moves to (or, a
// side request, goes to for that model), so that the caller sees the
// answer and not the refusal. Only a request kept whole is sent again.
type sendingAgain struct{ p *Proxy }

func (t sendingAgain) RoundTrip(out *http.Request) (*http.Response, error) {
	p := t.p
	way := p.Transport
	if way == nil {
		way = http.DefaultTransport
	}
	resp, err := way.RoundTrip(out)
	rq, _ := out.Context().Value(ctxKey{}).(*request)
	if err != nil || rq == nil || rq.body == nil || rq.again || p.Bindings == nil || !p.Bindings.Live || resp.StatusCode != http.StatusTooManyRequests {
		return resp, err
	}
	// The refusal is taken for what it says: its account rests, and the
	// session moves if it is the refusal of its own model.
	p.note(rq, resp.StatusCode, resp.Header)
	rq.noted = true
	q := rq.asked
	q.Again, q.Actual = true, rq.account
	to := p.Bindings.Ask(q)
	cred, ok := p.Accounts.CredentialOf(to)
	if to == Unbound || to == rq.account || !ok {
		return resp, nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	p.Ledger.add(rq.who, askedFor(or(rq.sniff.model(), rq.model)), func(t *Record) { t.Requests++; t.Errors++ })
	p.log().Info("a request refused for a limit is sent again on another account", "agent", rq.who.Agent, "session", rq.session, "from", rq.account, "to", to)
	again := out.Clone(out.Context())
	again.Body, again.ContentLength = io.NopCloser(bytes.NewReader(rq.body)), int64(len(rq.body))
	again.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(rq.body)), nil }
	again.Header.Set("Authorization", cred)
	rq.account, rq.credential, rq.would, rq.again, rq.noted = to, cred, to, true, false
	rq.sent = p.Bindings.Sent()
	return way.RoundTrip(again)
}

func (p *Proxy) build() {
	p.rp = &httputil.ReverseProxy{
		Transport: sendingAgain{p},
		// Each piece of an answer goes on as soon as it arrives.
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			rq := pr.In.Context().Value(ctxKey{}).(*request)
			pr.SetURL(p.Upstream)
			pr.Out.Host = p.Upstream.Host
			h := pr.Out.Header
			for name := range h {
				if strings.HasPrefix(strings.ToLower(name), "x-envoy-") {
					h.Del(name)
				}
			}
			h.Del(p.CallerHeader)
			// Whatever the agent sent in place of a credential is not sent on.
			h.Del("X-Api-Key")
			h.Del("Proxy-Authorization")
			h.Set("Authorization", rq.credential)
			if rq.metered {
				like := http.Header{}
				for _, n := range []string{"Anthropic-Version", "Anthropic-Beta", "User-Agent", "X-App"} {
					if v := h.Values(n); len(v) > 0 {
						like[n] = append([]string(nil), v...)
					}
				}
				p.like.Store(&like)
			}
			// An answer that is not compressed is one the meter can read as
			// it passes; it is compressed again by nobody, inside the cluster.
			h.Del("Accept-Encoding")
		},
		ModifyResponse: func(resp *http.Response) error {
			rq := resp.Request.Context().Value(ctxKey{}).(*request)
			if p.Shapes {
				p.log().Info("shape: response", "agent", rq.who.Agent, "path", resp.Request.URL.Path, "status", resp.StatusCode,
					"content_type", resp.Header.Get("Content-Type"), "headers", names(resp.Header))
			}
			asked := rq.sniff.model()
			if !rq.noted {
				p.note(rq, resp.StatusCode, resp.Header)
			}
			// What the API said, for whatever reads the standing when the
			// answer ends: taken before anything is withheld from the caller.
			header := resp.Header.Clone()
			// The standing is read; what the caller is shown of it may
			// differ, for a session that leaves the account it is of.
			if resp.StatusCode/100 == 2 && !rq.reading && saysRejected(resp.Header) && p.Bindings.Withholds(rq.session, rq.account) {
				withhold(resp.Header)
			}
			// The proof switch: for the one session a proof is armed for,
			// the standing the caller is shown is forged (proof.go).
			if rq.metered && !rq.reading {
				p.Proofs.Forge(rq.session, rq.who.Agent, rq.class, rq.account, or(asked, rq.model), resp.StatusCode, resp.Header)
			}
			if !rq.metered {
				p.Ledger.add(rq.who, "", func(t *Record) {
					t.Requests++
					t.Side++
					// A 304 (the harness asking whether what it has is
					// still good) is an answer, not a failure.
					if resp.StatusCode >= 400 {
						t.SideErrors++
					}
				})
				return nil
			}
			if resp.StatusCode/100 != 2 {
				// Refused (a limit, an overload): the model's, as asked.
				p.Ledger.add(rq.who, askedFor(or(asked, rq.model)), func(t *Record) {
					t.Requests++
					if resp.StatusCode >= 400 {
						t.Errors++
					}
				})
				return nil
			}
			sse := strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
			resp.Body = &reading{body: resp.Body, sse: sse, shapes: p.Shapes, log: p.log(), done: func(u answer) {
				if asked == "" && u.model != "unknown" {
					p.Observer.ObserveOn(rq.account, u.model, rq.who.Agent, resp.StatusCode, header)
				}
				p.Budget.Count(rq.who, u.tokens)
				if p.Spent != nil {
					p.Spent(rq.who, u.tokens)
				}
				if !rq.reading {
					p.Bindings.Counted(rq.session, or(asked, rq.model, u.model), rq.would, rq.account, u.tokens, rq.side)
				}
				p.Ledger.addOn(rq.who, u.model, rq.account, func(t *Record) {
					t.Requests++
					if u.failed {
						t.Errors++
					}
					if !u.read {
						t.Unread++
					}
					if u.cut {
						t.Cut++
					}
					t.addTokens(u.tokens, u.tools)
					t.addSession(rq.session)
					// A lifecycle session's use is its pod's, whatever a
					// request names (a child harness has an id of its own);
					// the id it names says only whether it is the session's
					// main conversation (ADR 0113).
					if rq.who.Session != "" {
						t.see(rq.who.Session, u.tokens, !rq.side && rq.session == rq.who.Session)
					}
				})
			}}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			rq := r.Context().Value(ctxKey{}).(*request)
			if rq.metered {
				p.Ledger.add(rq.who, askedFor(or(rq.sniff.model(), rq.model)), func(t *Record) { t.Requests++; t.Errors++ })
			} else {
				p.Ledger.add(rq.who, "", func(t *Record) { t.Requests++; t.Side++; t.SideErrors++ })
			}
			if r.Context().Err() == nil {
				p.log().Warn("the model's API could not be reached", "agent", rq.who.Agent, "error", err)
			}
			refuse(w, http.StatusBadGateway, "api_error", "the egress proxy could not reach the model's API")
		},
	}
}

func names[T ~map[string][]string](m T) string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, strings.ToLower(k))
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// answer is what one answer said it used.
type answer struct {
	model  string
	tokens map[string]int64
	tools  map[string]int64
	read   bool // its usage was found
	failed bool // a stream that ended in an error event
	cut    bool // ended before its output was said; counted from what came
}

// most is the most of an unstreamed answer that is kept to be read, and of
// one line of a stream.
const (
	mostBody = 32 << 20
	mostLine = 4 << 20
)

// reading passes an answer on unchanged and reads its usage on the side:
// in a stream, from the message_start and message_delta events (whose
// counts are totals so far, so the last one wins); in a whole answer, from
// its usage. Whatever goes wrong while reading only means the usage is
// not known.
type reading struct {
	body   io.ReadCloser
	sse    bool
	shapes bool
	log    *slog.Logger
	done   func(answer)

	buf    []byte
	skip   bool // the rest of a line too long to keep
	broken bool
	ended  bool
	eof    bool
	// delta says a message_delta's usage was read: the output is said.
	// streamed is the bytes of content the stream's deltas carried.
	delta    bool
	streamed int64
	u        answer
	events   map[string]bool
	usageAt  map[string]bool
}

func (r *reading) Read(b []byte) (int, error) {
	n, err := r.body.Read(b)
	if n > 0 && !r.broken {
		r.feed(b[:n])
	}
	if err == io.EOF {
		r.eof = true
		r.end()
	}
	return n, err
}

func (r *reading) Close() error {
	r.end()
	return r.body.Close()
}

func (r *reading) feed(b []byte) {
	defer func() {
		if recover() != nil {
			r.broken, r.buf = true, nil
		}
	}()
	if !r.sse {
		if len(r.buf)+len(b) > mostBody {
			r.broken, r.buf = true, nil
			return
		}
		r.buf = append(r.buf, b...)
		return
	}
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			if !r.skip {
				r.buf = append(r.buf, b...)
				if len(r.buf) > mostLine {
					r.buf, r.skip = r.buf[:0], true
				}
			}
			return
		}
		if !r.skip {
			r.buf = append(r.buf, b[:i]...)
			r.line(r.buf)
		}
		r.buf, r.skip = r.buf[:0], false
		b = b[i+1:]
	}
}

// line is one line of a stream. Only the few events that carry usage are
// decoded; the many that carry text are passed over by their first bytes.
func (r *reading) line(l []byte) {
	data, ok := bytes.CutPrefix(bytes.TrimRight(l, "\r"), []byte("data:"))
	if !ok {
		return
	}
	data = bytes.TrimSpace(data)
	head := data
	if len(head) > 48 {
		head = head[:48]
	}
	if r.shapes {
		var t struct{ Type string }
		if json.Unmarshal(data, &t) == nil && t.Type != "" {
			if r.events == nil {
				r.events = map[string]bool{}
			}
			r.events[t.Type] = true
		}
	}
	switch {
	case bytes.Contains(head, []byte(`"message_start"`)):
		var ev struct {
			Message struct {
				Model string          `json:"model"`
				Usage json.RawMessage `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(data, &ev) == nil {
			r.u.model = ev.Message.Model
			r.usage(ev.Message.Usage)
		}
	case bytes.Contains(head, []byte(`"message_delta"`)):
		var ev struct {
			Usage json.RawMessage `json:"usage"`
		}
		if json.Unmarshal(data, &ev) == nil && len(ev.Usage) > 0 {
			r.usage(ev.Usage)
			r.delta = true
		}
	case bytes.Contains(head, []byte(`"content_block_delta"`)):
		// What the model wrote, for an answer cut before its output is said.
		var ev struct {
			Delta struct {
				Text        string `json:"text"`
				PartialJSON string `json:"partial_json"`
				Thinking    string `json:"thinking"`
			} `json:"delta"`
		}
		if json.Unmarshal(data, &ev) == nil {
			r.streamed += int64(len(ev.Delta.Text) + len(ev.Delta.PartialJSON) + len(ev.Delta.Thinking))
		}
	case bytes.Contains(head, []byte(`"type":"error"`)) || bytes.Contains(head, []byte(`"type": "error"`)):
		r.u.failed = true
	}
}

// usage takes the counts of a usage object: every number whose name ends
// in _tokens, at the top or one level down (the cache's breakdown), and
// the counts of the server's own tools.
func (r *reading) usage(raw json.RawMessage) {
	var m map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil {
		return
	}
	if r.u.tokens == nil {
		r.u.tokens, r.u.tools = map[string]int64{}, map[string]int64{}
	}
	r.u.read = true
	for k, v := range m {
		if r.shapes {
			if r.usageAt == nil {
				r.usageAt = map[string]bool{}
			}
			r.usageAt[k] = true
		}
		switch x := v.(type) {
		case float64:
			if strings.HasSuffix(k, "_tokens") {
				r.u.tokens[k] = int64(x)
			}
		case map[string]any:
			for k2, v2 := range x {
				n, ok := v2.(float64)
				if !ok {
					continue
				}
				if k == "server_tool_use" {
					r.u.tools[k2] = int64(n)
				} else if strings.HasSuffix(k2, "_tokens") {
					r.u.tokens[k+"."+k2] = int64(n)
				}
			}
		}
	}
}

func (r *reading) end() {
	if r.ended {
		return
	}
	r.ended = true
	func() {
		defer func() {
			if recover() != nil {
				r.broken = true
			}
		}()
		if !r.sse && !r.broken {
			var whole struct {
				Model string          `json:"model"`
				Usage json.RawMessage `json:"usage"`
			}
			if json.Unmarshal(r.buf, &whole) == nil {
				r.u.model = whole.Model
				r.usage(whole.Usage)
			} else if !r.eof {
				// Cut before its end: what came is counted as output.
				r.streamed = int64(len(r.buf))
			}
		}
	}()
	// An answer cut before it said its output (a stream before its
	// message_delta, a whole answer before its end): what came of it is
	// counted as output (ADR 0113).
	if r.sse && !r.delta || !r.sse && !r.u.read {
		if est := (r.streamed + 2) / 3; est > 0 {
			if r.u.tokens == nil {
				r.u.tokens, r.u.tools = map[string]int64{}, map[string]int64{}
			}
			r.u.tokens["output_tokens"] = max(r.u.tokens["output_tokens"], est)
			r.u.cut = true
		}
	}
	r.buf = nil
	if r.shapes {
		r.log.Info("shape: answer", "stream", r.sse, "model_found", r.u.model != "", "events", keys(r.events), "usage_fields", keys(r.usageAt))
	}
	if r.u.model == "" {
		r.u.model = "unknown"
	}
	r.done(r.u)
}

func keys(m map[string]bool) string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// peekModel is the model a request names in its first bytes, with the
// body left whole for what reads it next; nothing when it is not there.
func peekModel(r *http.Request) string {
	model, _ := peekMessage(r)
	return model
}

// smallAnswer finds the most tokens a message asks to be answered with,
// where its first bytes say.
var smallAnswer = regexp.MustCompile(`"max_tokens"\s*:\s*([0-9]+)`)

// peekMessage is peekModel, and whether the message asks for an answer of
// one token at most: the harness's check of its quota, which is no
// message of a conversation.
func peekMessage(r *http.Request) (model string, small bool) {
	if !metered(r) || r.Body == nil || r.Body == http.NoBody {
		return "", false
	}
	buf := make([]byte, mostSniffed)
	n, _ := io.ReadFull(r.Body, buf)
	buf = buf[:n]
	body := r.Body
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(buf), body), body}
	if m := smallAnswer.FindSubmatch(buf); m != nil {
		most, err := strconv.Atoi(string(m[1]))
		small = err == nil && most <= 1
	}
	return modelIn(buf), small
}

func or(vs ...string) string {
	for _, v := range vs {
		if v != "" && v != "unknown" {
			return v
		}
	}
	return ""
}

// modelWord is what a model's name looks like.
var modelWord = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// askedFor is the model a refused request is counted under: the one it
// asked for, if that looks like a model's name, else none. Whatever a
// request says becomes a record's key and its event's id.
func askedFor(model string) string {
	if !modelWord.MatchString(model) {
		return ""
	}
	return model
}

// askedModel reads which model a message asks for, and puts the body back.
// Other requests name none.

func askedModel(r *http.Request) (string, error) {
	if !metered(r) || r.Body == nil {
		return "", nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
	if err != nil {
		return "", err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var m struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(body, &m) != nil || m.Model == "" {
		return "", errors.New("the request does not say which model it is for")
	}
	return m.Model, nil
}

// TrialLimits is what trials may use of the model: which models, how
// many messages and how many weighted tokens in a period, all trials
// together. The count is this process's own, and what the log says trials
// used before it (SetLogged): a restarted meter does not give trials their
// day again. A trial's pod names its trial and agent itself, so these
// limits, and not the agent's own, are what holds whatever runs there
// (ADR 0113).
type TrialLimits struct {
	// Models may be asked for; none listed, none may.
	Models []string
	// Requests is how many messages pass in Per (24h when zero).
	Requests int
	// Tokens is how many weighted tokens (Weighted) trials may use in Per;
	// zero is no limit on tokens.
	Tokens int64
	Per    time.Duration
	Now    func() time.Time

	mu     sync.Mutex
	passed []time.Time
	spent  []TrialPass
	logged []TrialPass
}

// TrialPass is what trials asked of the model in one record of the log:
// the answers that said what they used, and their weighted tokens, at the
// record's end.
type TrialPass struct {
	At       time.Time `json:"at"`
	Requests int64     `json:"requests"`
	Weighted int64     `json:"weighted,omitempty"`
}

// TrialsUsed is what the log says trials used in the last day, leaving out
// what the meter that asks counted itself.
type TrialsUsed struct {
	Passed []TrialPass `json:"passed"`
}

// TrialsTally is TrialsUsed from the log's records: a trial's agent's, of
// a model, that ended within per of now, and not skipped.
func TrialsTally(records []Record, now time.Time, per time.Duration, skip func(Record) bool) TrialsUsed {
	out := TrialsUsed{Passed: []TrialPass{}}
	for _, r := range records {
		if !strings.HasPrefix(r.Agent, "trial/") || r.Model == "" || r.Requests <= 0 || now.Sub(r.To) >= per || skip(r) {
			continue
		}
		out.Passed = append(out.Passed, TrialPass{At: r.To, Requests: r.Requests, Weighted: Weighted(r.Tokens)})
	}
	return out
}

// SetLogged takes what the log says trials used before this meter counted.
func (l *TrialLimits) SetLogged(u TrialsUsed) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.logged = u.Passed
}

// Admit is a Proxy's Admit.
func (l *TrialLimits) Admit(who message.Caller, model string, metered bool) error {
	if !metered {
		return nil
	}
	allowed := false
	for _, m := range l.Models {
		// A model's name may carry a date or a context size after it.
		allowed = allowed || model == m || strings.HasPrefix(model, m+"-") || strings.HasPrefix(model, m+"[")
	}
	if !allowed {
		// Before anything is counted, and in this form: scripts/trial.sh
		// allowance reads which models a check may ask from it.
		return fmt.Errorf("a trial may use %s, not %s; the installation lists the models trials may use (egress.model.trials.models)", orNone(strings.Join(l.Models, ", ")), model)
	}
	now, per := time.Now(), l.Per
	if l.Now != nil {
		now = l.Now()
	}
	if per <= 0 {
		per = 24 * time.Hour
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.overTokens(now, per); err != nil {
		return err
	}
	keep := l.passed[:0]
	for _, t := range l.passed {
		if now.Sub(t) < per {
			keep = append(keep, t)
		}
	}
	l.passed = keep
	count, oldest := int64(len(l.passed)), time.Time{}
	if len(l.passed) > 0 {
		oldest = l.passed[0]
	}
	for _, p := range l.logged {
		if now.Sub(p.At) < per {
			count += p.Requests
			if oldest.IsZero() || p.At.Before(oldest) {
				oldest = p.At
			}
		}
	}
	if count >= int64(l.Requests) {
		if oldest.IsZero() {
			return fmt.Errorf("trials may make no requests to the model (egress.model.trials.requests)")
		}
		return fmt.Errorf("trials have had their %d requests to the model in %s (egress.model.trials.requests); the oldest was at %s", l.Requests, per, oldest.UTC().Format("15:04 UTC"))
	}
	l.passed = append(l.passed, now)
	return nil
}

// overTokens says why trials may not ask more, if they have had their
// tokens of the period. Called with mu held.
func (l *TrialLimits) overTokens(now time.Time, per time.Duration) error {
	if l.Tokens <= 0 {
		return nil
	}
	keep := l.spent[:0]
	for _, p := range l.spent {
		if now.Sub(p.At) < per {
			keep = append(keep, p)
		}
	}
	l.spent = keep
	var used int64
	for _, ps := range [][]TrialPass{l.spent, l.logged} {
		for _, p := range ps {
			if now.Sub(p.At) < per {
				used += p.Weighted
			}
		}
	}
	if used >= l.Tokens {
		return fmt.Errorf("trials have used %s of their %s weighted tokens in %s (egress.model.trials.tokens)", Count(used), Count(l.Tokens), per)
	}
	return nil
}

// Spent is a Proxy's Spent: what a trial's answer used.
func (l *TrialLimits) Spent(_ message.Caller, tokens map[string]int64) {
	n := Weighted(tokens)
	if n == 0 {
		return
	}
	now := time.Now()
	if l.Now != nil {
		now = l.Now()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.spent = append(l.spent, TrialPass{At: now, Weighted: n})
}

func orNone(s string) string {
	if s == "" {
		return "no model"
	}
	return s
}
