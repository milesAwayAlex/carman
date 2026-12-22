package meter

// The meter's second provider (ADR 0148, decision 3; slice A5): the backend
// a ChatGPT plan's Codex asks, at the plan's host. The proxy ends TLS for
// that host as it does for the model's API and hands each request here
// with the caller's address, at a socket of its own; the trials' listener
// hands its requests under /backend-api/ here too. What the first
// provider's Proxy does for its API, Codex does for this one, apart from
// it, so that nothing of the first provider's way changes: the caller
// known by its pod and one that is no agent's refused, the paths that are
// counted and those that pass, the sign-in put on, the use read from the
// answer's stream and recorded with the provider, the plan's standing
// read from the answers' headers, an agent held to its limit, the
// session a request names kept to the agent that first named it.
//
// Several accounts, sessions bound to accounts and the proof switch are
// the first provider's alone: there is one Codex account (ADR 0148, "What
// stays with the first harness").

import (
	"bytes"
	"container/list"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"carman/internal/dispatch/message"
)

// ProviderCodex is the second provider's name in the records: Record's and
// Reading's Provider. The first provider's records say none.
const ProviderCodex = "codex"

// The plan's paths, as a request's path is made plain (plainPath).
const (
	CodexTurnPath     = "/backend-api/codex/responses"
	CodexModelsPath   = "/backend-api/codex/models"
	CodexSettingsPath = "/backend-api/wham/settings/user"
	CodexUsagePath    = "/backend-api/wham/usage"
	// CodexPrefix is what the trials' listener hands to Codex.
	CodexPrefix = "/backend-api/"
)

// CodexSessionHeader is the header in which Codex names its session on
// each request to the model (codex-api's requests/headers.rs): its
// session's id, or for a session of its own making (a review, a
// compaction's helper) a key made of its parent's.
const CodexSessionHeader = "Session-Id"

// CodexThreadHeader is where Codex names the conversation (its thread) a
// request is of (codex-api's build_session_headers). Session-Id is the
// session tree's: the root thread's id, which its subagents' requests
// name too (core's session.rs: "session_id is equal to the root thread's
// ID"); Thread-Id is each thread's own, the root's equal to Session-Id.
// The meter says a session's answers by conversation by this one, so that
// a subagent's are never taken for its main conversation's (ADR 0148,
// decision 8).
const CodexThreadHeader = "Thread-Id"

// Codex is the meter in front of the plan's backend.
type Codex struct {
	// Upstream is the plan's host, https://chatgpt.com, or what stands for
	// it in a trial (a stand-in, the installation's meter for trials).
	Upstream  *url.URL
	Transport http.RoundTripper
	// Credential is the token for Authorization ("Bearer ..." or the token
	// alone) and the account's id for ChatGPT-Account-ID (none: not sent),
	// asked for once per request.
	Credential func() (token, accountID string, err error)
	// Account is the installation's label for the account, in the records;
	// never read from the sign-in.
	Account string
	// Identify, CallerHeader, Direct, Admit, Ledger, Log, Shapes, Observer,
	// Budget and Spent are as the first provider's Proxy has them.
	Identify     func(ctx context.Context, ip string) (message.Caller, bool)
	CallerHeader string
	Direct       bool
	Admit        func(who message.Caller, model string, metered bool) error
	Ledger       *Ledger
	Log          *slog.Logger
	Shapes       bool
	Observer     *Observer
	Budget       *Budget
	Spent        func(who message.Caller, tokens map[string]int64)
	// ReadingAgent is the agent whose pod may ask the plan's standing
	// (CodexUsagePath), when Sure says the caller is its pod now; no other
	// pod may.
	ReadingAgent string
	Sure         func(ctx context.Context, ip string) (message.Caller, bool)
	// Sessions keeps each session a request names to the agent that named
	// it first; nil keeps none.
	Sessions *CodexSessions
	// Heads is the room turns' heads take while their model is read,
	// shared by the meter's listeners; nil: one of this Codex's own.
	Heads *CodexHeads
	// Renew asks the renewal beside the proxy to renew the sign-in when the
	// host refuses it, shared by the listeners that put the renewal's
	// sign-in on; nil asks nothing (a credential no renewal keeps).
	Renew *CodexRenew

	once sync.Once
	rp   *httputil.ReverseProxy
	own  CodexHeads
}

func (c *Codex) heads() *CodexHeads {
	if c.Heads != nil {
		return c.Heads
	}
	return &c.own
}

type codexRequest struct {
	who       message.Caller
	path      string
	token     string
	accountID string
	metered   bool
	model     string // the model the request asked for
	session   string
	thread    string     // the conversation the request is of (Thread-Id), where said
	usage     bool       // the plan's standing, asked by the reading agent
	body      *codexBody // the turn's body, scanned as it passes
	before    int64      // the bytes of the session's turn before, as the meter last saw it
}

func (c *Codex) log() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.Default()
}

// codexKind is what the meter does with a request to the plan's host: the
// turn is counted; the model list passes; the account's settings are
// answered here; the plan's standing passes for the reading agent; an
// upgrade of the connection is refused so that Codex asks over HTTP; and
// anything else is refused, with why.
type codexKind int

const (
	codexRefused codexKind = iota
	codexTurn
	codexOpen
	codexAnswered
	codexUsage
	codexUpgrade
)

func codexClassify(r *http.Request) (codexKind, string, string) {
	if r.Header.Get("Upgrade") != "" || strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") {
		return codexUpgrade, "", "an upgrade of the connection (a WebSocket) is not taken: the meter reads only what passes over HTTP"
	}
	p := plainPath(r)
	switch {
	case p == "":
		return codexRefused, "", "the path " + r.URL.EscapedPath() + " has dots or doubled slashes"
	case p == CodexTurnPath && r.Method == http.MethodPost:
		return codexTurn, p, ""
	case p == CodexModelsPath && r.Method == http.MethodGet:
		return codexOpen, p, ""
	case p == CodexSettingsPath && r.Method == http.MethodGet:
		return codexAnswered, p, ""
	case p == CodexUsagePath && r.Method == http.MethodGet:
		return codexUsage, p, ""
	}
	return codexRefused, p, r.Method + " " + p + " is not a request of the plan's it passes"
}

// CodexUnpassed is the refusal of a request at the plan's host that the
// meter does not pass.
func CodexUnpassed(why string) string {
	return refusalPrefix + why + "; at the plan's host it passes a turn (POST " + CodexTurnPath + "), the model list, and the account's settings, which it answers itself"
}

func (c *Codex) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.once.Do(c.build)
	ip := strings.TrimSpace(r.Header.Get(c.CallerHeader))
	if c.Direct {
		ip, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	who, ok := message.Caller{}, false
	if ip != "" {
		who, ok = c.Identify(r.Context(), ip)
	}
	if !ok || who.Agent == "" {
		c.Ledger.refuseFor(ProviderCodex, ip, who.Pod)
		c.log().Warn("refused: not an agent's pod", "provider", ProviderCodex, "from", ip, "pod", who.Pod, "path", r.URL.Path)
		codexRefuse(w, NotAgents(ip))
		return
	}
	side := func(failed bool) {
		c.Ledger.addFor(ProviderCodex, who, "", "", func(t *Record) {
			t.Requests++
			t.Side++
			if failed {
				t.SideErrors++
			}
		})
	}
	kind, p, why := codexClassify(r)
	switch kind {
	case codexUpgrade:
		// Refused uncounted, with the answer on which Codex asks over HTTP
		// at once, for the rest of its session.
		side(true)
		codexRefuseAs(w, http.StatusUpgradeRequired, "websocket_refused", refusalPrefix+why)
		return
	case codexRefused:
		c.Ledger.addFor(ProviderCodex, who, "", "", func(t *Record) { t.Requests++; t.Unpassed++ })
		c.log().Warn("refused: not a request the meter passes", "provider", ProviderCodex, "agent", who.Agent, "pod", who.Pod, "method", r.Method, "path", r.URL.EscapedPath())
		codexRefuse(w, CodexUnpassed(why))
		return
	case codexAnswered:
		// The account's settings name the person (ADR 0148, decision 2):
		// answered here with the least Codex takes.
		side(false)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, "{}\n")
		return
	case codexUsage:
		sure, ok := message.Caller{}, false
		if c.Sure != nil && c.ReadingAgent != "" && who.Agent == c.ReadingAgent {
			sure, ok = c.Sure(r.Context(), ip)
		}
		if !ok || sure.Agent != c.ReadingAgent || sure.PodUID != who.PodUID {
			c.Ledger.addFor(ProviderCodex, who, "", "", func(t *Record) { t.Requests++; t.Unpassed++ })
			c.log().Warn("refused: the plan's standing, asked by a pod that is not the reading job's", "agent", who.Agent, "pod", who.Pod)
			codexRefuse(w, CodexUnpassed("the plan's standing is the reading job's to ask"))
			return
		}
	}
	rq := &codexRequest{who: who, path: p, metered: kind == codexTurn, usage: kind == codexUsage}
	if rq.metered {
		if enc := r.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
			c.Ledger.addFor(ProviderCodex, who, "", "", func(t *Record) { t.Requests++; t.Errors++ })
			codexRefuse(w, refusalPrefix+"a request in "+enc+" is not read here: Codex sends it plain with [features] enable_request_compression = false, as the image's managed configuration has it")
			return
		}
		if r.ContentLength > codexMostTurn {
			c.Ledger.addFor(ProviderCodex, who, "", "", func(t *Record) { t.Requests++; t.Errors++ })
			codexRefuse(w, refusalPrefix+string(errTooLarge))
			return
		}
		model, body, err := codexTurnBody(r.Body, r.ContentLength, c.heads(), codexHolder(who))
		if err == errNoRoom {
			c.Ledger.addFor(ProviderCodex, who, "", "", func(t *Record) { t.Requests++; t.Errors++ })
			c.log().Warn("asked again later: no room to read a turn", "provider", ProviderCodex, "agent", who.Agent, "pod", who.Pod)
			codexUnavailable(w, refusalPrefix+string(errNoRoom)+"; ask again")
			return
		}
		if err == nil {
			r.Body, rq.body = body, body
			defer body.Close()
		}
		rq.model = model
		if err == nil && c.Admit != nil {
			err = c.Admit(who, model, true)
		}
		if err != nil {
			c.Ledger.addFor(ProviderCodex, who, askedFor(model), "", func(t *Record) { t.Requests++; t.Errors++ })
			c.log().Warn("refused: not admitted", "provider", ProviderCodex, "agent", who.Agent, "pod", who.Pod, "reason", err)
			codexRefuse(w, NotAdmitted(err))
			return
		}
		if why, over := c.Budget.Over(who); over {
			c.Ledger.addFor(ProviderCodex, who, "", "", func(t *Record) { t.Requests++; t.OverBudget++ })
			c.log().Warn("refused: over its budget", "provider", ProviderCodex, "agent", who.Agent, "pod", who.Pod)
			codexRefuse(w, why)
			return
		}
		rq.session = strings.TrimSpace(r.Header.Get(CodexSessionHeader))
		if rq.session != "" && !codexSessionID(rq.session) {
			// Not a session as Codex names one: passed, but neither kept
			// nor recorded (Codex's are uuids, or keys derived from them).
			c.log().Warn("a request names a session not in Codex's form; not kept", "agent", who.Agent, "pod", who.Pod, "length", len(rq.session))
			rq.session = ""
		}
		if rq.session != "" && !c.Sessions.Name(rq.session, who) {
			c.Ledger.addFor(ProviderCodex, who, askedFor(model), "", func(t *Record) { t.Requests++; t.Errors++ })
			c.log().Warn("refused: a request names a session another agent's pod named first", "agent", who.Agent, "pod", who.Pod, "session", rq.session)
			codexRefuse(w, refusalPrefix+"the session this request names is another agent's")
			return
		}
		rq.before = c.Sessions.Before(rq.session)
		if th := strings.TrimSpace(r.Header.Get(CodexThreadHeader)); th != "" && codexSessionID(th) {
			rq.thread = th
		}
	}
	token, account, err := "", "", error(nil)
	if c.Credential != nil {
		token, account, err = c.Credential()
	}
	if err != nil || token == "" {
		c.log().Error("the plan's sign-in cannot be read", "error", err)
		if rq.metered {
			c.Ledger.addFor(ProviderCodex, who, askedFor(rq.model), "", func(t *Record) { t.Requests++; t.Errors++ })
		} else {
			side(true)
		}
		codexUnavailable(w, refusalPrefix+"the egress proxy holds no sign-in for the plan yet")
		return
	}
	if !strings.HasPrefix(token, "Bearer ") {
		token = "Bearer " + token
	}
	rq.token, rq.accountID = token, account
	if c.Shapes {
		c.log().Info("shape: request", "provider", ProviderCodex, "agent", who.Agent, "method", r.Method, "path", r.URL.Path,
			"query", names(r.URL.Query()), "headers", names(r.Header), "content_type", r.Header.Get("Content-Type"))
	}
	_ = http.NewResponseController(w).EnableFullDuplex()
	c.rp.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, rq)))
}

// CodexRefusalCode is the code of the meter's refusals: the one Codex
// takes, with a 403, as a final refusal whose message it shows as it is,
// and does not ask again (codex-api's terminal provider errors). A 402, any
// other 403 and a 5xx it asks again, five times; a 401 sends it to renew
// a sign-in it does not hold; a 429 not the plan's it shows as a retry
// limit (ADR 0148, decision 3: "the shape of a refusal Codex takes as final").
const CodexRefusalCode = "inference_hook_denied"

// codexRefuse refuses in the shape the plan's backend answers an error with
// and Codex reads ({"error": {"type", "code", "message"}}), as final.
func codexRefuse(w http.ResponseWriter, msg string) {
	codexRefuseAs(w, http.StatusForbidden, CodexRefusalCode, msg)
}

// CodexUnavailableCode is the code of the meter's answer to what passes in
// a moment (no sign-in yet, the backend not reached, no room): a 503,
// which Codex asks again, for about half a minute, before it gives up.
const CodexUnavailableCode = "egress_unavailable"

func codexUnavailable(w http.ResponseWriter, msg string) {
	w.Header().Set("Retry-After", "5")
	codexRefuseAs(w, http.StatusServiceUnavailable, CodexUnavailableCode, msg)
}

func codexRefuseAs(w http.ResponseWriter, code int, kind, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"type": kind, "code": kind, "message": msg}})
}

// codexStrip are the headers of an answer that say whose plan it is, what
// it holds or what it is offered: taken off before the pod has the answer
// (ADR 0148, decision 2); and codexStripPrefixes the names whose every
// header is.
var (
	codexStrip         = []string{"X-Codex-Plan-Type", "X-Codex-Rate-Limit-Reached-Type", "Openai-Organization", "Openai-Project", "Set-Cookie"}
	codexStripPrefixes = []string{"X-Codex-Credits-", "X-Codex-Promo", "X-Codex-Plan-", "X-Openai-"}
)

// CodexStripHeaders takes them off h. The comparison of the stand-in with
// the plan's backend (dispatcher stand-in compare) takes them off the
// stand-in's answers too: it sees the backend's through the meter, and the
// stand-in stands behind one.
func CodexStripHeaders(h http.Header) {
	for _, n := range codexStrip {
		h.Del(n)
	}
	for n := range h {
		c := http.CanonicalHeaderKey(n)
		for _, p := range codexStripPrefixes {
			if strings.HasPrefix(c, p) {
				h.Del(n)
				break
			}
		}
	}
}

// codexSessionID is whether id is a session's id as Codex names one: at
// most 128 printable characters, none a space.
func codexSessionID(id string) bool {
	if len(id) > 128 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] <= ' ' || id[i] > '~' {
			return false
		}
	}
	return true
}

func (c *Codex) build() {
	c.rp = &httputil.ReverseProxy{
		Transport:     c.Transport,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			rq := pr.In.Context().Value(ctxKey{}).(*codexRequest)
			pr.SetURL(c.Upstream)
			pr.Out.Host = c.Upstream.Host
			// The path asked for is the plain one it was passed as, under
			// the upstream's own.
			pr.Out.URL.Path = strings.TrimSuffix(c.Upstream.Path, "/") + rq.path
			pr.Out.URL.RawPath = ""
			h := pr.Out.Header
			for name := range h {
				if strings.HasPrefix(strings.ToLower(name), "x-envoy-") {
					h.Del(name)
				}
			}
			h.Del(c.CallerHeader)
			h.Del("X-Api-Key")
			h.Del("Proxy-Authorization")
			h.Del("Cookie")
			h.Set("Authorization", rq.token)
			h.Del("Chatgpt-Account-Id")
			if rq.accountID != "" {
				h.Set("ChatGPT-Account-ID", rq.accountID)
			}
			h.Del("Accept-Encoding")
		},
		ModifyResponse: func(resp *http.Response) error {
			rq := resp.Request.Context().Value(ctxKey{}).(*codexRequest)
			if c.Shapes {
				c.log().Info("shape: response", "provider", ProviderCodex, "agent", rq.who.Agent, "path", rq.path, "status", resp.StatusCode,
					"content_type", resp.Header.Get("Content-Type"), "headers", names(resp.Header))
			}
			header := resp.Header.Clone()
			CodexStripHeaders(resp.Header)
			var refusal *Refusal
			if resp.StatusCode >= 400 {
				var signIn bool
				status, code := resp.StatusCode, ""
				refusal, signIn, code = codexCleanError(resp, header)
				if signIn {
					// The host refuses the sign-in itself: the renewal is
					// asked to renew it (ADR 0155).
					c.log().Warn("the plan's host refused the sign-in", "status", status, "code", code, "path", rq.path, "agent", rq.who.Agent)
					c.Renew.Refused(rq.token, status, code, rq.path)
				}
			} else if resp.StatusCode/100 == 2 {
				c.Renew.Passed(rq.token, rq.path)
			}
			if rq.usage {
				// The plan's standing, for the reading job: its windows,
				// and nothing that names the person, the account or the plan.
				c.Ledger.addFor(ProviderCodex, rq.who, "", "", func(t *Record) {
					t.Requests++
					t.Side++
					if resp.StatusCode >= 400 {
						t.SideErrors++
					}
				})
				return codexOnlyWindows(resp, func(li LimitInfo, refusal *Refusal) {
					c.Observer.ObserveCodexPlan(c.Account, rq.who.Agent, li, refusal)
				})
			}
			if !rq.metered {
				c.Ledger.addFor(ProviderCodex, rq.who, "", "", func(t *Record) {
					t.Requests++
					t.Side++
					if resp.StatusCode >= 400 {
						t.SideErrors++
					}
				})
				return nil
			}
			li, said := CodexStanding(header)
			if resp.StatusCode/100 != 2 {
				// Refused: the plan's limit passes as the backend said it, but
				// for the plan's kind, and is a reading; anything else is an
				// error of the model asked for.
				if refusal != nil {
					li.Status = "rejected"
					said = true
				}
				if said && askedFor(rq.model) != "" {
					c.Observer.ObserveCodex(c.Account, rq.model, rq.who.Agent, resp.StatusCode, li, refusal)
				}
				c.Ledger.addFor(ProviderCodex, rq.who, askedFor(rq.model), c.Account, func(t *Record) {
					t.Requests++
					if resp.StatusCode >= 400 {
						t.Errors++
					}
				})
				return nil
			}
			if said && askedFor(rq.model) != "" {
				c.Observer.ObserveCodex(c.Account, rq.model, rq.who.Agent, resp.StatusCode, li, nil)
			}
			sse := strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
			served := askedFor(strings.TrimSpace(header.Get("Openai-Model")))
			resp.Body = &responsesReading{body: resp.Body, said: sse, shapes: c.Shapes, log: c.log(), cutInput: rq.cutInput, done: func(u answer) {
				if rq.body != nil {
					c.Sessions.Turned(rq.session, rq.body.sent.Load())
				}
				// The model that answered: the stream's word, else the
				// answer's header, else the one asked for.
				if u.model == "unknown" && served != "" {
					u.model = served
				}
				if u.model == "unknown" && askedFor(rq.model) != "" {
					u.model = rq.model
				}
				if u.model != rq.model && askedFor(rq.model) != "" && u.model != "unknown" {
					c.log().Info("a request to the plan was answered by another model than it asked for", "agent", rq.who.Agent, "asked", askedFor(rq.model), "answered", u.model)
				}
				c.Budget.Count(rq.who, u.tokens)
				if c.Spent != nil {
					c.Spent(rq.who, u.tokens)
				}
				c.Ledger.addFor(ProviderCodex, rq.who, u.model, c.Account, func(t *Record) {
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
					t.addTokens(u.tokens, nil)
					t.addSession(rq.session)
					if rq.who.Session != "" {
						// The session's main conversation is the one Codex
						// chose, which the session's record knows and the
						// meter does not: the record says each one's last
						// answer (seeIn), by its thread (a subagent's
						// requests name the root's Session-Id too), and the
						// lifecycle's records pick.
						t.see(rq.who.Session, u.tokens, rq.session == rq.who.Session)
						t.seeIn(rq.who.Session, or(rq.thread, rq.session), u.tokens)
					}
				})
			}}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			rq := r.Context().Value(ctxKey{}).(*codexRequest)
			if rq.body != nil {
				if cut := rq.body.cut(); cut != nil {
					// The body showed on its way what the meter does not
					// pass, and was cut before its end.
					c.Ledger.addFor(ProviderCodex, rq.who, askedFor(rq.model), "", func(t *Record) { t.Requests++; t.Errors++ })
					c.log().Warn("refused: a turn's body, cut on its way", "provider", ProviderCodex, "agent", rq.who.Agent, "pod", rq.who.Pod, "reason", cut)
					codexRefuse(w, refusalPrefix+cut.Error())
					return
				}
			}
			if rq.metered {
				c.Ledger.addFor(ProviderCodex, rq.who, askedFor(rq.model), "", func(t *Record) { t.Requests++; t.Errors++ })
			} else {
				c.Ledger.addFor(ProviderCodex, rq.who, "", "", func(t *Record) { t.Requests++; t.Side++; t.SideErrors++ })
			}
			if r.Context().Err() == nil {
				c.log().Warn("the plan's backend could not be reached", "agent", rq.who.Agent, "error", err)
			}
			codexUnavailable(w, refusalPrefix+"the egress proxy could not reach the plan's backend")
		},
	}
}

// codexErrorKeys are what of an error's body passes to the pod: what
// Codex reads (the kind, the words, the plan's limit's reset and window),
// and nothing else the backend may say of the account.
var codexErrorKeys = []string{"type", "code", "message", "param", "resets_at", "limit_window_minutes", "resets_in_seconds"}

// codexCleanError cuts an error the backend answered to what Codex reads
// of it, and reads the plan's own refusal from it: nil when it is not one;
// and says whether it is the host's refusal of the sign-in
// (codexCredentialRefused, by the answer's own headers, before they are
// cut) and its code. A refused sign-in (a 401, or a 403 that is the
// sign-in's) is the meter's own final refusal: Codex would renew a sign-in
// its pod does not hold, or ask a 403 again five times.
func codexCleanError(resp *http.Response, header http.Header) (*Refusal, bool, string) {
	put := func(v any) {
		b, _ := json.Marshal(v)
		resp.Body = io.NopCloser(bytes.NewReader(b))
		resp.ContentLength = int64(len(b))
		resp.Header.Set("Content-Length", strconv.Itoa(len(b)))
		resp.Header.Set("Content-Type", "application/json")
		resp.Header.Del("Content-Encoding")
		resp.TransferEncoding = nil
	}
	var raw []byte
	if resp.Body != nil {
		raw, _ = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
	}
	if signIn, code := codexCredentialRefused(resp.StatusCode, header, raw); signIn {
		resp.StatusCode, resp.Status = http.StatusForbidden, "403 Forbidden"
		put(map[string]any{"error": map[string]string{"type": CodexRefusalCode, "code": CodexRefusalCode,
			"message": refusalPrefix + "the plan's backend refused the egress proxy's sign-in; the proxy's renewal holds it, and no pod can renew it"}})
		return nil, true, code
	}
	var body struct {
		Error map[string]any `json:"error"`
	}
	e := map[string]any{}
	if json.Unmarshal(raw, &body) == nil {
		for _, k := range codexErrorKeys {
			if v, ok := body.Error[k]; ok {
				e[k] = v
			}
		}
	}
	if len(e) == 0 {
		e = map[string]any{"type": "upstream_error", "code": "upstream_error", "message": "the plan's backend answered " + strconv.Itoa(resp.StatusCode)}
	}
	put(map[string]any{"error": e})
	if resp.StatusCode != http.StatusTooManyRequests {
		return nil, false, ""
	}
	kind, _ := e["type"].(string)
	if kind == "" {
		kind, _ = e["code"].(string)
	}
	if kind != "usage_limit_reached" {
		return nil, false, ""
	}
	ref := &Refusal{Limit: "a usage limit", Message: "refused by the plan's backend (429 usage_limit_reached), as seen at the egress proxy"}
	if m, ok := e["limit_window_minutes"].(float64); ok && m > 0 {
		ref.Limit = CodexWindowName(int64(m))
	}
	if at, ok := e["resets_at"].(float64); ok {
		ref.ResetsAt = int64(at)
	}
	return ref, false, ""
}

// codexOnlyWindows cuts the plan's standing to its windows: what the
// reading job needs, and nothing that names the person, the account or the
// plan (the answer names all three). The windows it says are the plan's
// standing, given to observe (ADR 0148, slice C6: the reading of an account
// that no model is asked of).
func codexOnlyWindows(resp *http.Response, observe func(LimitInfo, *Refusal)) error {
	if resp.StatusCode/100 != 2 || resp.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	var body struct {
		RateLimit json.RawMessage `json:"rate_limit"`
	}
	out := []byte("{}")
	if err == nil && json.Unmarshal(raw, &body) == nil && len(body.RateLimit) > 0 {
		out, _ = json.Marshal(map[string]json.RawMessage{"rate_limit": body.RateLimit})
		if li, refusal, ok := CodexUsageStanding(body.RateLimit); ok && observe != nil {
			observe(li, refusal)
		}
	}
	resp.Body = io.NopCloser(bytes.NewReader(out))
	resp.ContentLength = int64(len(out))
	resp.Header.Set("Content-Length", strconv.Itoa(len(out)))
	resp.Header.Set("Content-Type", "application/json")
	return nil
}

// CodexUsageStanding is the plan's standing as its usage path says it
// (rate_limit: allowed, limit_reached, and a primary and a secondary
// window, each its used percent, its length in seconds and its reset in
// Unix seconds), in the form the answers' headers give it (CodexStanding),
// and whether it says any window. A limit reached is a refusal until the
// reset of the fullest window: the plan's, of every model.
func CodexUsageStanding(raw json.RawMessage) (LimitInfo, *Refusal, bool) {
	return codexUsageStanding(raw, time.Now)
}

func codexUsageStanding(raw json.RawMessage, now func() time.Time) (LimitInfo, *Refusal, bool) {
	type window struct {
		Used    *float64 `json:"used_percent"`
		Seconds int64    `json:"limit_window_seconds"`
		ResetAt int64    `json:"reset_at"`
		After   int64    `json:"reset_after_seconds"`
	}
	var rl struct {
		Allowed   *bool   `json:"allowed"`
		Reached   bool    `json:"limit_reached"`
		Primary   *window `json:"primary_window"`
		Secondary *window `json:"secondary_window"`
	}
	if json.Unmarshal(raw, &rl) != nil {
		return LimitInfo{}, nil, false
	}
	var li LimitInfo
	fullest := -1.0
	for _, w := range []*window{rl.Primary, rl.Secondary} {
		if w == nil || w.Used == nil || w.Seconds < 60 || math.IsNaN(*w.Used) || math.IsInf(*w.Used, 0) {
			continue
		}
		if li.Windows == nil {
			li.Windows = map[string]Window{}
		}
		name := CodexWindowName(w.Seconds / 60)
		reset := w.ResetAt
		if reset <= 0 && w.After > 0 {
			reset = now().Unix() + w.After // the reset said only as seconds from now
		}
		li.Windows[name] = Window{Utilization: *w.Used / 100, ResetsAt: reset}
		// The fullest window names the limit; of windows equally full (a
		// week spent leaves its five hours full too) the one that resets
		// last, so that a limit reached holds until it is lifted.
		if u := *w.Used / 100; u > fullest || (u == fullest && reset > li.ResetsAt) {
			fullest = u
			li.RateLimitType, li.ResetsAt = name, reset
		}
	}
	if len(li.Windows) == 0 {
		return LimitInfo{}, nil, false
	}
	u := fullest
	li.Utilization, li.Status = &u, "allowed"
	if rl.Reached || (rl.Allowed != nil && !*rl.Allowed) {
		li.Status = "rejected"
		return li, &Refusal{Limit: li.RateLimitType, ResetsAt: li.ResetsAt, Message: "the plan's usage says its limit is reached, as read at the egress proxy"}, true
	}
	return li, nil, true
}

// CodexWindowName names a window of the plan by its length: 300 minutes is
// the five-hour window and 10 080 the week, as the first provider's are
// named; a window of another length is named by its minutes, and used by
// no rule until one names it.
func CodexWindowName(minutes int64) string {
	switch minutes {
	case 300:
		return "five_hour"
	case 10080:
		return "seven_day"
	}
	return strconv.FormatInt(minutes, 10) + "_minutes"
}

// CodexStanding is the plan's standing an answer's headers say
// (x-codex-primary-* and x-codex-secondary-*: the used percent, the
// window's minutes, its reset in Unix seconds), as the first provider's
// LimitInfo, and whether they say any. Status is allowed; a refusal says
// otherwise.
func CodexStanding(h http.Header) (LimitInfo, bool) {
	var li LimitInfo
	fullest := -1.0
	for _, slot := range []string{"primary", "secondary"} {
		used := strings.TrimSpace(h.Get("X-Codex-" + slot + "-Used-Percent"))
		if used == "" {
			continue
		}
		pct, err := strconv.ParseFloat(used, 64)
		if err != nil || math.IsNaN(pct) || math.IsInf(pct, 0) {
			continue
		}
		minutes, err := strconv.ParseInt(strings.TrimSpace(h.Get("X-Codex-"+slot+"-Window-Minutes")), 10, 64)
		if err != nil || minutes <= 0 {
			continue
		}
		reset, _ := strconv.ParseInt(strings.TrimSpace(h.Get("X-Codex-"+slot+"-Reset-At")), 10, 64)
		if li.Windows == nil {
			li.Windows = map[string]Window{}
		}
		name := CodexWindowName(minutes)
		li.Windows[name] = Window{Utilization: pct / 100, ResetsAt: reset}
		if pct/100 > fullest {
			fullest = pct / 100
			li.RateLimitType, li.ResetsAt = name, reset
		}
	}
	if len(li.Windows) == 0 {
		return LimitInfo{}, false
	}
	li.Status = "allowed"
	u := fullest
	li.Utilization = &u
	return li, true
}

// CodexSessions keeps which agent named each session first, for a day
// after it was last named, and at most Most of them (the one named least
// lately forgotten first).
type CodexSessions struct {
	Most int
	Keep time.Duration
	Now  func() time.Time

	mu    sync.Mutex
	seen  map[string]*list.Element
	order *list.List // of *codexSession, the one named last at the front
}

type codexSession struct {
	id    string
	agent string
	last  time.Time
	sent  int64 // the bytes of its last turn's body
}

// Before is the bytes of the session's last turn's body, as Turned said
// them; 0 where none is kept.
func (s *CodexSessions) Before(id string) int64 {
	if s == nil || id == "" {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.seen[id]; ok {
		return e.Value.(*codexSession).sent
	}
	return 0
}

// Turned keeps the bytes of a turn's body for the session it named.
func (s *CodexSessions) Turned(id string, sent int64) {
	if s == nil || id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.seen[id]; ok {
		e.Value.(*codexSession).sent = sent
	}
}

// Name says whether who may name the session: it was not named yet, or
// was by the same agent. A nil CodexSessions lets every request name any.
func (s *CodexSessions) Name(id string, who message.Caller) bool {
	if s == nil || id == "" {
		return true
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	keep, most := s.Keep, s.Most
	if keep <= 0 {
		keep = 24 * time.Hour
	}
	if most <= 0 {
		most = 20000
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen, s.order = map[string]*list.Element{}, list.New()
	}
	// Forget what was last named longer ago than keep, and what is more
	// than most where a new one is to be kept.
	_, known := s.seen[id]
	for e := s.order.Back(); e != nil; e = s.order.Back() {
		x := e.Value.(*codexSession)
		if now.Sub(x.last) < keep && (known || s.order.Len() < most) {
			break
		}
		s.order.Remove(e)
		delete(s.seen, x.id)
	}
	if e, ok := s.seen[id]; ok {
		x := e.Value.(*codexSession)
		if x.agent != who.Agent {
			return false
		}
		x.last = now
		s.order.MoveToFront(e)
		return true
	}
	s.seen[id] = s.order.PushFront(&codexSession{id: id, agent: who.Agent, last: now})
	return true
}

// CodexCredential reads the plan's sign-in where the renewal beside the
// proxy writes it (renew-credential: the proxy's form, JSON whose secret
// holds the value), or a file that holds the value alone; and the
// account's id beside it, where there is one. Each is read again when it
// changes, and the value kept while a file cannot be read. A value the
// renewal writes before it has one ("not-renewed-yet") is none.
type CodexCredential struct {
	TokenFile, AccountFile string
	Log                    *slog.Logger
	// Renewed records a replacement before a request can use it.
	// The first read after a restart proves no change.
	Renewed func()

	mu                sync.Mutex
	token, account    string
	tokenSig, acctSig string
}

// Get is the token and the account's id in use now.
func (c *CodexCredential) Get() (string, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	old := c.token
	c.token, c.tokenSig = c.reread(c.TokenFile, c.token, c.tokenSig)
	if c.AccountFile != "" {
		c.account, c.acctSig = c.reread(c.AccountFile, c.account, c.acctSig)
	}
	if c.token == "" || strings.Contains(c.token, notRenewed) {
		return "", "", errNoSignIn
	}
	if c.Renewed != nil && old != "" && !strings.Contains(old, notRenewed) && old != c.token {
		c.Renewed()
	}
	if strings.Contains(c.account, notRenewed) {
		return c.token, "", nil
	}
	return c.token, c.account, nil
}

type codexError string

func (e codexError) Error() string { return string(e) }

const errNoSignIn = codexError("no sign-in for the plan has been read")

// notRenewed is what the renewal writes before it holds a value.
const notRenewed = "not-renewed-yet"

func (c *CodexCredential) reread(path, old, oldSig string) (string, string) {
	fi, err := os.Stat(path)
	if err != nil {
		return old, oldSig
	}
	sig := fi.ModTime().String() + "|" + strconv.FormatInt(fi.Size(), 10)
	if sig == oldSig && old != "" {
		return old, oldSig
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return old, oldSig
	}
	v := RenewedValue(b)
	if v == "" {
		return old, oldSig
	}
	if old != "" && v != old && c.Log != nil {
		c.Log.Info("the plan's sign-in changed", "file", path)
	}
	return v, sig
}

// RenewedValue is the value a renewal's file holds (the proxy's form for a
// secret it reads again, written by renew-credential), or the file's
// content where it is not JSON. A file that is JSON but not that form, or
// is that form half written, or a value of more than one line, holds none:
// "" (the one read before is kept).
func RenewedValue(b []byte) string {
	t := bytes.TrimSpace(b)
	if len(t) > 0 && (t[0] == '{' || t[0] == '[' || t[0] == '"') {
		return oneLine(renewedJSON(t))
	}
	return oneLine(string(t))
}

func oneLine(v string) string {
	v = strings.TrimSpace(v)
	if strings.ContainsAny(v, "\r\n\x00") {
		return ""
	}
	return v
}

func renewedJSON(b []byte) string {
	var f struct {
		Resources []struct {
			GenericSecret struct {
				Secret struct {
					InlineString string `json:"inline_string"`
				} `json:"secret"`
			} `json:"generic_secret"`
		} `json:"resources"`
	}
	if json.Unmarshal(b, &f) != nil || len(f.Resources) == 0 {
		return ""
	}
	return f.Resources[0].GenericSecret.Secret.InlineString
}

// responsesReading passes an answer of the Responses API on unchanged and
// reads its use on the side: in a stream, from the response of its last
// event that carries one (response.completed, response.incomplete,
// response.failed), the model from any; in a whole answer, from it. As
// reading does for the first API, what goes wrong only means the use is
// not known, and an answer cut before its use is said is counted from
// what came.
//
// An answer is a stream when its first bytes are a stream's, whatever its
// Content-Type says (Codex reads any answer as one; the plan's backend
// sends none), and one JSON when they open one; its Content-Type decides
// only what its first bytes do not. A stream's use is read from its
// events as they pass, so a stream the client closes after its last event
// has its use read all the same.
type responsesReading struct {
	body   io.ReadCloser
	said   bool // its Content-Type says it is a stream
	sse    bool // a stream: by its first bytes, or its Content-Type
	whole  bool // one JSON: by its first bytes, or its Content-Type
	shapes bool
	log    *slog.Logger
	// cutInput is the input of an answer cut before it said its use: not
	// cached, and cached.
	cutInput func() (input, cached int64)
	done     func(answer)

	buf      []byte
	skip     bool
	broken   bool
	ended    bool
	eof      bool
	final    bool // the event that ends the response was read
	streamed int64
	u        answer
	events   map[string]bool
}

func (r *responsesReading) Read(b []byte) (int, error) {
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

func (r *responsesReading) Close() error {
	r.end()
	return r.body.Close()
}

func (r *responsesReading) feed(b []byte) {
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
		if r.whole {
			return
		}
		// Its first bytes say which it is; past a few blank ones, its
		// Content-Type.
		stream, sure := streamStart(r.buf, r.said)
		if !sure {
			if len(r.buf) < mostUnsure {
				return
			}
			stream = r.said
		}
		if !stream {
			r.whole = true
			return
		}
		r.sse = true
		b, r.buf = r.buf, nil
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

// codexResponse is a response object as the events carry it.
type codexResponse struct {
	Model string          `json:"model"`
	Usage json.RawMessage `json:"usage"`
}

// streamFields are how a line of a stream begins (the fields of
// server-sent events, and a comment).
var streamFields = [][]byte{[]byte("data:"), []byte("event:"), []byte("id:"), []byte("retry:"), []byte(":")}

// mostUnsure is the most of an answer's first bytes, all blank, that are
// held before its Content-Type decides what it is.
const mostUnsure = 4 << 10

// streamStart says whether an answer's first bytes are a stream's, and
// whether they are enough to say: a stream's first line, after any blank
// ones, is one of its fields; one JSON opens with { or [; anything else is
// what its Content-Type says (said).
func streamStart(b []byte, said bool) (stream, sure bool) {
	b = bytes.TrimLeft(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")), " \t\r\n")
	if len(b) == 0 {
		return false, false
	}
	for _, f := range streamFields {
		if bytes.HasPrefix(b, f) {
			return true, true
		}
		if len(b) < len(f) && bytes.HasPrefix(f, b) {
			return false, false
		}
	}
	if b[0] == '{' || b[0] == '[' {
		return false, true
	}
	return said, true
}

// eventKind is an event's type: its top-level "type", however the JSON is
// spaced and wherever the key is. The first bytes are scanned for it; an
// event whose type is not among them is decoded whole.
func eventKind(data []byte) string {
	head := data[:min(len(data), 256)]
	depth, key := 0, false
	for i := 0; i < len(head); i++ {
		switch head[i] {
		case '{', '[':
			depth++
			key = depth == 1 && head[i] == '{'
		case '}', ']':
			depth--
		case ',':
			key = depth == 1
		case '"':
			j := i + 1
			for j < len(head) && head[j] != '"' {
				if head[j] == '\\' {
					j++
				}
				j++
			}
			if j >= len(head) {
				i = len(head)
				break
			}
			s := head[i+1 : j]
			i = j
			if !key {
				continue
			}
			key = false
			if string(s) != "type" {
				continue
			}
			rest := bytes.TrimLeft(head[j+1:], " \t\r\n")
			if rest, ok := bytes.CutPrefix(rest, []byte(":")); ok {
				rest = bytes.TrimLeft(rest, " \t\r\n")
				if rest, ok := bytes.CutPrefix(rest, []byte(`"`)); ok {
					if k := bytes.IndexAny(rest, `"\`); k >= 0 && rest[k] == '"' {
						return string(rest[:k])
					}
				}
			}
			i = len(head) // a type not plainly a string: decode it whole
		}
	}
	var ev struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(data, &ev) != nil {
		return ""
	}
	return ev.Type
}

func (r *responsesReading) line(l []byte) {
	data, ok := bytes.CutPrefix(bytes.TrimRight(l, "\r"), []byte("data:"))
	if !ok {
		return
	}
	data = bytes.TrimSpace(data)
	kind := eventKind(data)
	if r.shapes && kind != "" && len(kind) <= 64 && len(r.events) < 64 {
		if r.events == nil {
			r.events = map[string]bool{}
		}
		r.events[kind] = true
	}
	switch {
	case kind == "response.created" || kind == "response.in_progress":
		var ev struct {
			Response codexResponse `json:"response"`
		}
		if json.Unmarshal(data, &ev) == nil && ev.Response.Model != "" {
			r.u.model = ev.Response.Model
		}
	case kind == "response.completed" || kind == "response.incomplete" || kind == "response.failed":
		var ev struct {
			Response codexResponse `json:"response"`
		}
		if json.Unmarshal(data, &ev) == nil {
			if ev.Response.Model != "" {
				r.u.model = ev.Response.Model
			}
			if r.usage(ev.Response.Usage) {
				r.final = true
			}
		}
		if kind == "response.failed" {
			r.u.failed = true
		}
	case kind == "error":
		r.u.failed = true
	case strings.HasSuffix(kind, ".delta"):
		// What the model wrote, for an answer cut before its use is said.
		var ev struct {
			Delta string `json:"delta"`
		}
		if json.Unmarshal(data, &ev) == nil {
			r.streamed += int64(len(ev.Delta))
		}
	}
}

// usage takes a Responses API usage object, in the first provider's names
// so that what reads the records reads both: the input not cached as
// input_tokens, the cached as cache_read_input_tokens, the output
// (reasoning included, as the API counts it) as output_tokens, and the
// reasoning beside it, which no weight counts.
func (r *responsesReading) usage(raw json.RawMessage) bool {
	var u struct {
		Input        *int64 `json:"input_tokens"`
		InputDetails struct {
			Cached int64 `json:"cached_tokens"`
		} `json:"input_tokens_details"`
		Output        *int64 `json:"output_tokens"`
		OutputDetails struct {
			Reasoning int64 `json:"reasoning_tokens"`
		} `json:"output_tokens_details"`
	}
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &u) != nil || u.Input == nil && u.Output == nil {
		return false
	}
	in, out := int64(0), int64(0)
	if u.Input != nil {
		in = *u.Input
	}
	if u.Output != nil {
		out = *u.Output
	}
	cached := min(max(u.InputDetails.Cached, 0), in)
	r.u.tokens = map[string]int64{"input_tokens": in - cached, "cache_read_input_tokens": cached, "output_tokens": out}
	if u.OutputDetails.Reasoning > 0 {
		r.u.tokens["output_tokens_details.reasoning_tokens"] = u.OutputDetails.Reasoning
	}
	r.u.read = true
	return true
}

func (r *responsesReading) end() {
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
		switch {
		case r.broken:
		case r.sse:
			// A last line the stream did not end.
			if !r.skip && len(r.buf) > 0 {
				r.line(r.buf)
			}
		default:
			// One JSON (or too little to tell). Its bytes are never
			// counted as output, read or not: they are the whole answer
			// with its shape, not what the model wrote.
			var whole codexResponse
			if json.Unmarshal(r.buf, &whole) == nil {
				r.u.model = whole.Model
				r.final = r.usage(whole.Usage)
			}
		}
	}()
	if !r.final {
		// No use said. A turn the backend ended as failed counts what
		// came of it; one cut before its end counts its input too, from
		// the request (what the session's turn before sent as cached),
		// at about four bytes a token, and what came at three: an
		// estimate, marked cut.
		out := (r.streamed + 2) / 3
		in, cached := int64(0), int64(0)
		if !r.u.failed && r.cutInput != nil {
			in, cached = r.cutInput()
		}
		if in > 0 || cached > 0 || out > 0 {
			if r.u.tokens == nil {
				r.u.tokens = map[string]int64{}
			}
			r.u.tokens["input_tokens"] = max(r.u.tokens["input_tokens"], in)
			if cached > 0 {
				r.u.tokens["cache_read_input_tokens"] = max(r.u.tokens["cache_read_input_tokens"], cached)
			}
			r.u.tokens["output_tokens"] = max(r.u.tokens["output_tokens"], out)
			r.u.cut = !r.u.failed
		}
	}
	r.buf = nil
	if r.shapes {
		r.log.Info("shape: answer", "provider", ProviderCodex, "stream", r.sse, "model_found", r.u.model != "", "events", keys(r.events))
	}
	if r.u.model == "" {
		r.u.model = "unknown"
	}
	r.done(r.u)
}

// Trials is the handler of the trials' listener where the meter knows the
// second provider: a request under CodexPrefix is the plan's, anything
// else the first provider's, as before.
func Trials(first http.Handler, codex *Codex) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, CodexPrefix) {
			codex.ServeHTTP(w, r)
			return
		}
		first.ServeHTTP(w, r)
	})
}

// cutInput is the input of the request's turn where its answer is cut
// before it says its use: the bytes sent, at four a token, the part the
// session's turn before sent counted as cached.
func (rq *codexRequest) cutInput() (int64, int64) {
	if rq.body == nil {
		return 0, 0
	}
	sent := rq.body.sent.Load()
	cached := min(rq.before, sent)
	return (sent - cached + 3) / 4, cached / 4
}

// codexHolder is whose share of the room for heads a caller's turn takes:
// its pod's, or its agent's where the pod is not named.
func codexHolder(who message.Caller) string {
	if who.Pod != "" {
		return "pod/" + who.Pod
	}
	return "agent/" + who.Agent
}
