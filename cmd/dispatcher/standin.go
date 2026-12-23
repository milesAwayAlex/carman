package main

import (
	"bytes"
	"carman/internal/dispatch/meter"
	"carman/internal/modeltier"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A stand-in for the model's API (ADR 0068):
// it answers a message in the API's own shapes, streamed or whole, with the
// headers that carry the plan's standing (ADR 0064), so that a trial's
// proxy and meter can be tried end to end with no model and no credential.
// It knows nothing, and says so: every answer is the word "ok", unless the
// conversation's first message scripts it. A line there of the form
//
//	stand-in: use TOOL {"an": "input"}
//
// is a tool for it to ask for: the first such line in its first answer, the
// next once that tool's result is back, and "ok" when the lines are used
// up. It is how a check makes a real harness do what a run does (start a
// subagent, leave a command running behind it) with no model. With a line
//
//	stand-in: tell results
//
// its last answer is, in place of "ok", what each tool gave back, a line
// for each, so that a check reads what the harness let the tools do.
// A line
//
//	stand-in: when "TEXT" use TOOL {"an": "input"}
//
// scripts a later turn: once the newest message from the user that holds
// TEXT (its stand-in lines aside) is in the conversation, the tools of the
// lines whose TEXT it holds are asked for in order, one an answer. These
// lines are read from every message from the user, and a compaction's
// answer (the summary the conversation goes on from) is them, so that they
// script the conversation after it too.
//
// And a line
//
//	stand-in: slow SECONDS
//
// makes a streamed answer take that long (at most 120), for a check of
// what happens to an answer under way. And
//
//	stand-in: cut N
//
// drops the connection in the middle of the first N answers the stand-in
// gives to conversations with that line, after a part of the answer has
// gone out, as a proxy that restarts does. That line is read from every
// message from the user, not the first alone: a standing session on Codex
// begins with the platform's line (agent-open), and a check's message that
// cuts it comes after.
//
//	dispatcher stand-in                     the service
//	dispatcher stand-in compare --api URL --stand-in URL --model M [--harness claude|codex]
//	                                        the stand-in's shapes beside the API's (standin_compare.go)
//	dispatcher stand-in try --harness codex --stand-in URL
//	                                        a real harness completes a scripted turn against it (standin_try.go)
//	dispatcher stand-in ask [--model M] [--stream] [--url URL] [--say TEXT] [--session ID] [--hour] [--max-tokens N] [--account NAME]
//	                                        one message, as a harness would send it, through the
//	                                        proxy the environment names; prints the answer's status,
//	                                        text and usage
//
// The harness's auto-mode classifier, where an answer carries no verdict
// of the server's (the stand-in's never do), asks a model itself whether
// a session's act may run, by a request whose system prompt says it is a
// security monitor. The stand-in counts those by model, and answers them
// "ok" (which the harness takes for no answer, and refuses the act) or,
// with STAND_IN_FORWARD=URL, sends on to URL a request shaped as the
// classifier's: that system prompt, no tools, a model named in
// STAND_IN_FORWARD_MODELS (a list, by commas) and max_tokens of at most
// 16384 (its two stages ask 64 and 8192 of Sonnet 5, 64 and 10240 of
// Haiku 5.5, on 2.1.323). Any other is answered here. What
// it sends on is passed back without the account's standing (the
// anthropic-ratelimit- headers). The bound on what is sent is the
// address's: the installation's meter for trials.
//
// From the environment: STAND_IN_LISTEN (:8080); STAND_IN_TOKEN_FILE, the
// credential it takes (the token alone; read at every request, so that a
// changed credential is seen at once); without it any credential passes.
// STAND_IN_ACCOUNTS_DIR, a directory of files account.NAME, each an
// account's credential: it then takes any of them, and each account has a
// standing of its own (set with "account": "NAME").
//
// Beside the API's own paths it has two of its own, for whoever runs a
// check:
//
//	POST /stand-in/standing   {"status": "allowed|allowed_warning|rejected", "windows": {"5h": {"utilization": 0.4, "reset_in": 3600}, ...}}
//	                          with "account" and "overage": "allowed", that account is answered past a limit, each answer saying rejected;
//	                          with "provider": "codex", the second API's standing alone, apart from the first's from then on
//	GET  /stand-in/seen       what it has been asked: requests, by model, refused for the credential, the last caller's,
//	                          the skills Codex listed for the model
//	POST /stand-in/script     [{"when": "TEXT", "use": "TOOL", "input": {...}}]: when-lines given from outside the
//	                          conversation, so that its messages do not ask for the tools (a classifier reads them)
type standIn struct {
	tokenFile string
	// accountsDir holds a credential for each of several accounts, each
	// with its own standing.
	accountsDir    string
	accounts       map[string]*standAccount
	byAccount      map[string]int
	byAccountModel map[string]int
	cuts           int // answers cut or that would have been, of conversations that ask for it
	refuseReadings bool
	bare           int
	now            func() time.Time

	mu      sync.Mutex
	status  string
	windows map[string]standWindow
	// The second API's own standing, once one is set for it (provider
	// codex); until then it answers with the first's.
	codexStatus  string
	codexWindows map[string]standWindow
	requests     int
	byModel      map[string]int
	tokens       map[string]map[string]int // by model: input_tokens, output_tokens, as answered
	denied       int
	lastUA       string
	// What the harness says of its requests, as they arrive: how many of
	// each class (x-claude-code-request-class), the compactions by the
	// account they came on, and of the main thread's requests, in order,
	// whether each asked for the hour's cache (1) or not (0).
	byClass     map[string]int
	compactions map[string]int
	mainHour    string
	// The classifier's requests by model; those sent on, by model and
	// the status they were answered with.
	classifier map[string]int
	forwarded  map[string]int
	// keptWhy says, by model, why a classifier's request was not sent on.
	keptWhy map[string]int
	forward string
	models  []string // a model of the classifier's, to send on
	// when-lines given by POST /stand-in/script.
	given []standInWhen
	// What the second API was asked (responses, websocket_refused, models,
	// usage), and the session the last turn's request named.
	byAPI       map[string]int
	lastSession string
	bySession   map[string]int // tokens in, by the session a turn's request names
	// skills: the skills Codex's requests listed for the model, by name,
	// each the number of requests that listed it (ADR 0148, slice C5).
	skills map[string]int
}

// standInClassifier is what the system prompt of the auto-mode
// classifier's requests says (harness 2.1.332), and standInClassifierMax
// the most tokens its requests ask for: what a classifier's stage asks,
// with room for a model whose stage asks more (Haiku's second asks 10240,
// above Sonnet 5's 8192: 2026-12-16).
const (
	standInClassifier    = "security monitor for autonomous AI coding agents"
	standInClassifierMax = 16384
)

// standAccount is one account's standing, where there are several.
type standAccount struct {
	status  string
	windows map[string]standWindow
	// overage "allowed": past a limit the account is answered all the
	// same, on extra usage, each answer saying rejected.
	overage string
}

// account is the standing of the account named, made when first named.
func (s *standIn) account(name string) *standAccount {
	if s.accounts == nil {
		s.accounts = map[string]*standAccount{}
	}
	a, ok := s.accounts[name]
	if !ok {
		a = &standAccount{status: "allowed", windows: map[string]standWindow{"5h": {Utilization: 0.1, ResetIn: 3 * 3600}, "7d": {Utilization: 0.2, ResetIn: 4 * 86400}}}
		s.accounts[name] = a
	}
	return a
}

// accountOf is the account whose credential this is, by the directory.
func (s *standIn) accountOf(credential string) (string, bool) {
	entries, _ := os.ReadDir(s.accountsDir)
	for _, e := range entries {
		name, ok := strings.CutPrefix(e.Name(), meter.AccountPrefix)
		if !ok {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(s.accountsDir, e.Name())); err == nil && credential != "" && strings.TrimSpace(string(b)) == credential {
			return name, true
		}
	}
	return "", false
}

type standWindow struct {
	Utilization float64 `json:"utilization"`
	ResetIn     int64   `json:"reset_in"` // seconds from now
	Status      string  `json:"status,omitempty"`
}

func standInFromEnv() *standIn {
	s := newStandIn(os.Getenv("STAND_IN_TOKEN_FILE"))
	s.accountsDir = os.Getenv("STAND_IN_ACCOUNTS_DIR")
	s.refuseReadings = os.Getenv("STAND_IN_REFUSE_READINGS") == "on"
	s.forward = strings.TrimSuffix(os.Getenv("STAND_IN_FORWARD"), "/")
	for _, m := range strings.Split(os.Getenv("STAND_IN_FORWARD_MODELS"), ",") {
		if m = strings.TrimSpace(m); m != "" {
			s.models = append(s.models, m)
		}
	}
	return s
}

func newStandIn(tokenFile string) *standIn {
	return &standIn{tokenFile: tokenFile, now: time.Now, status: "allowed", byModel: map[string]int{}, tokens: map[string]map[string]int{},
		classifier: map[string]int{}, forwarded: map[string]int{}, keptWhy: map[string]int{},
		windows: map[string]standWindow{"5h": {Utilization: 0.1, ResetIn: 3 * 3600}, "7d": {Utilization: 0.2, ResetIn: 4 * 86400}}}
}

// headers are the plan's standing as the API sends it on every answer.
// A window named 7d_WORD is the own weekly limit of the models whose name
// has WORD in it: it is sent on their answers only, and where its status
// is rejected their requests are refused. headers says whether this one is.
func (s *standIn) headers(h http.Header, account, model string) bool {
	const p = "anthropic-ratelimit-unified-"
	now := s.now()
	status, windows, overage := s.status, s.windows, ""
	if account != "" {
		a := s.account(account)
		status, windows, overage = a.status, a.windows, a.overage
	}
	claim, soonest := "", int64(0)
	refused := status == "rejected"
	for name, w := range windows {
		if word, own := strings.CutPrefix(name, "7d_"); own {
			if !strings.Contains(model, word) {
				continue
			}
			if w.Status == "rejected" {
				refused, status = true, "rejected"
				h.Set(p+"representative-claim", "seven_day_"+word)
				h.Set(p+"reset", strconv.FormatInt(now.Unix()+w.ResetIn, 10))
			}
		}
		st := w.Status
		if st == "" {
			st = "allowed"
		}
		h.Set(p+name+"-utilization", strconv.FormatFloat(w.Utilization, 'f', -1, 64))
		h.Set(p+name+"-reset", strconv.FormatInt(now.Unix()+w.ResetIn, 10))
		h.Set(p+name+"-status", st)
		if claim == "" || w.Utilization > windows[claim].Utilization {
			claim, soonest = name, now.Unix()+w.ResetIn
		}
	}
	h.Set(p+"status", status)
	if c, ok := map[string]string{"5h": "five_hour", "7d": "seven_day"}[claim]; ok && h.Get(p+"representative-claim") == "" {
		h.Set(p+"representative-claim", c)
		h.Set(p+"reset", strconv.FormatInt(soonest, 10))
	}
	if overage != "" {
		h.Set(p+"overage-status", overage)
		if overage == "allowed" {
			// Extra usage: the request is answered, and the answer says
			// rejected (as seen of the API, 2026-12-03).
			return false
		}
	}
	return refused
}

func apiError(w http.ResponseWriter, code int, kind, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": kind, "message": msg}})
}

// refuseCredential refuses a credential the stand-in does not know, in the
// shape of the API asked.
func (s *standIn) refuseCredential(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/backend-api/") {
		codexError(w, http.StatusUnauthorized, "token_invalid", "the stand-in does not know this credential", nil)
		return
	}
	apiError(w, http.StatusUnauthorized, "authentication_error", "the stand-in does not know this credential")
}

func (s *standIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/healthz":
		w.WriteHeader(http.StatusNoContent)
		return
	case r.URL.Path == "/stand-in/standing" && r.Method == http.MethodPost:
		var set struct {
			Account  string                 `json:"account"`
			Readings string                 `json:"readings"` // refused or allowed
			Status   string                 `json:"status"`
			Windows  map[string]standWindow `json:"windows"`
			Overage  *string                `json:"overage"` // allowed: answered past a limit, on extra usage
			// Provider codex: the standing of the second API alone (its
			// plan's), apart from the first's from then on (ADR 0148,
			// slice C6: each provider's windows hold its own work).
			Provider string `json:"provider"`
		}
		if err := json.NewDecoder(r.Body).Decode(&set); err != nil {
			apiError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
		s.mu.Lock()
		if set.Readings != "" {
			s.refuseReadings = set.Readings == "refused"
		}
		if set.Provider == "codex" {
			if s.codexWindows == nil {
				s.codexStatus, s.codexWindows = "allowed", map[string]standWindow{}
			}
			if set.Status != "" {
				s.codexStatus = set.Status
			}
			for k, v := range set.Windows {
				s.codexWindows[k] = v
			}
		} else if set.Account != "" {
			a := s.account(set.Account)
			if set.Status != "" {
				a.status = set.Status
			}
			if set.Overage != nil {
				a.overage = *set.Overage
			}
			for k, v := range set.Windows {
				a.windows[k] = v
			}
		} else {
			if set.Status != "" {
				s.status = set.Status
			}
			for k, v := range set.Windows {
				s.windows[k] = v
			}
		}
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	case r.URL.Path == "/stand-in/seen":
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"requests": s.requests, "by_model": s.byModel, "tokens": s.tokens, "refused_for_the_credential": s.denied, "last_user_agent": s.lastUA, "by_account": s.byAccount, "by_account_and_model": s.byAccountModel, "readings_refused": s.bare, "cut": s.cuts,
			"by_class": s.byClass, "compactions": s.compactions, "main_hour": s.mainHour,
			"classifier": s.classifier, "forwarded": s.forwarded, "kept_why": s.keptWhy, "by_api": s.byAPI, "last_session": s.lastSession, "input_tokens_by_session": s.bySession, "skills": s.skills})
		return
	case r.URL.Path == "/stand-in/script" && r.Method == http.MethodPost:
		var lines []struct {
			When  string          `json:"when"`
			Use   string          `json:"use"`
			Input json.RawMessage `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&lines); err != nil {
			apiError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
		var given []standInWhen
		for _, l := range lines {
			if l.When == "" || l.Use == "" {
				apiError(w, http.StatusBadRequest, "invalid_request_error", "a line names its when and its use")
				return
			}
			input := json.RawMessage("{}")
			if json.Valid(l.Input) && bytes.HasPrefix(bytes.TrimSpace(l.Input), []byte("{")) {
				input = l.Input
			}
			given = append(given, standInWhen{text: l.When, use: standInUse{tool: l.Use, input: input}})
		}
		s.mu.Lock()
		s.given = append(s.given, given...)
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// The API's own paths take the credential.
	account := ""
	if s.accountsDir != "" {
		name, ok := s.accountOf(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if !ok {
			s.mu.Lock()
			s.denied++
			s.mu.Unlock()
			s.refuseCredential(w, r)
			return
		}
		account = name
	} else if s.tokenFile != "" {
		want, err := os.ReadFile(s.tokenFile)
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if err != nil || got == "" || got != strings.TrimSpace(string(want)) {
			s.mu.Lock()
			s.denied++
			s.mu.Unlock()
			s.refuseCredential(w, r)
			return
		}
	}
	if strings.HasPrefix(r.URL.Path, "/backend-api/") {
		s.serveCodex(w, r, account)
		return
	}
	if r.Method != http.MethodPost || strings.TrimSuffix(r.URL.Path, "/") != "/v1/messages" {
		// What a harness asks beside messages (HEAD /api/hello, its
		// settings): an empty answer does.
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodHead {
			io.WriteString(w, "{}")
		}
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<20))
	var req struct {
		Model     string          `json:"model"`
		Stream    bool            `json:"stream"`
		MaxTokens int             `json:"max_tokens"`
		Tools     json.RawMessage `json:"tools"`
		System    json.RawMessage `json:"system"`
		Messages  []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &req) != nil || req.Model == "" {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "a message names its model")
		return
	}
	// A request of one token is a reading of the standing by something
	// that is no harness: refused, where said, as the API refuses those,
	// with nothing of the standing.
	s.mu.Lock()
	bare := s.refuseReadings && req.MaxTokens == 1
	if bare {
		s.bare++
	}
	s.mu.Unlock()
	if bare {
		apiError(w, http.StatusTooManyRequests, "rate_limit_error", "Error")
		return
	}
	classifier := bytes.Contains(req.System, []byte(standInClassifier))
	if classifier {
		s.mu.Lock()
		s.classifier[req.Model]++
		shaped := s.forward != "" && slices.Contains(s.models, req.Model) && req.MaxTokens > 0 && req.MaxTokens <= standInClassifierMax &&
			(len(req.Tools) == 0 || string(req.Tools) == "null" || string(req.Tools) == "[]")
		if s.forward != "" && !shaped {
			s.forwarded[req.Model+" kept"]++
			why := []string{}
			if !slices.Contains(s.models, req.Model) {
				why = append(why, "a model not named")
			}
			if req.MaxTokens <= 0 || req.MaxTokens > standInClassifierMax {
				why = append(why, fmt.Sprintf("max_tokens %d", req.MaxTokens))
			}
			if !(len(req.Tools) == 0 || string(req.Tools) == "null" || string(req.Tools) == "[]") {
				why = append(why, "tools")
			}
			s.keptWhy[req.Model+": "+strings.Join(why, ", ")]++
		}
		s.mu.Unlock()
		if shaped {
			s.sendOn(w, r, body, req.Model)
			return
		}
	}
	s.mu.Lock()
	s.requests++
	s.byModel[req.Model]++
	s.lastUA = r.Header.Get("User-Agent")
	if class := strings.ToLower(r.Header.Get("X-Claude-Code-Request-Class")); class != "" {
		if s.byClass == nil {
			s.byClass = map[string]int{}
		}
		s.byClass[class]++
		if class == "main" && len(s.mainHour) < 200 {
			hour := strings.Contains(strings.Join(r.Header.Values("Anthropic-Beta"), ","), "extended-cache-ttl")
			s.mainHour += map[bool]string{true: "1", false: "0"}[hour]
		}
	}
	if r.Header.Get("X-Claude-Code-Compaction") != "" {
		if s.compactions == nil {
			s.compactions = map[string]int{}
		}
		s.compactions[account]++
	}
	rejected := s.headers(w.Header(), account, req.Model)
	if account != "" {
		if s.byAccount == nil {
			s.byAccount = map[string]int{}
		}
		s.byAccount[account]++
		if s.byAccountModel == nil {
			s.byAccountModel = map[string]int{}
		}
		s.byAccountModel[account+"/"+req.Model]++
	}
	s.mu.Unlock()
	if rejected {
		// The plan's limit, as the API refuses for it: no retry asked for.
		w.Header().Set("x-should-retry", "false")
		apiError(w, http.StatusTooManyRequests, "rate_limit_error", "This request would exceed your account's rate limit. Please try again later.")
		return
	}
	// Counts that follow from the request, so that a check can know them:
	// a token for every four bytes asked, five answered. The fields are in
	// the API's own order, "type" first: what reads a stream as it passes
	// (the meter) tells an event by its first bytes.
	in := len(body) / 4
	s.mu.Lock()
	if s.tokens[req.Model] == nil {
		s.tokens[req.Model] = map[string]int{}
	}
	s.tokens[req.Model]["input_tokens"] += in
	s.tokens[req.Model]["output_tokens"] += 5
	s.mu.Unlock()
	id := "msg_standin_" + strconv.FormatInt(s.now().UnixNano(), 36)
	// The script, if the conversation has one: the tool to ask for now.
	msgs := make([]standInMsg, len(req.Messages))
	for i, m := range req.Messages {
		text, uses := standInContent(m.Content)
		msgs[i] = standInMsg{role: m.Role, text: text, uses: uses, results: standInResults(m.Content)}
	}
	compaction := r.Header.Get("X-Claude-Code-Compaction") != ""
	s.mu.Lock()
	given := s.given
	s.mu.Unlock()
	said, use := standInNext(msgs, given, compaction, compaction || classifier)
	first := standInFirst(msgs)
	quoted, _ := json.Marshal(said)
	block, blockStart, blockDelta, stop := `{"type":"text","text":`+string(quoted)+`}`, `{"type":"text","text":""}`, `{"type":"text_delta","text":`+string(quoted)+`}`, "end_turn"
	if use != nil {
		toolID := "toolu_standin_" + strconv.FormatInt(s.now().UnixNano(), 36)
		block = fmt.Sprintf(`{"type":"tool_use","id":%q,"name":%q,"input":%s}`, toolID, use.tool, use.input)
		blockStart = fmt.Sprintf(`{"type":"tool_use","id":%q,"name":%q,"input":{}}`, toolID, use.tool)
		partial, _ := json.Marshal(string(use.input))
		blockDelta = fmt.Sprintf(`{"type":"input_json_delta","partial_json":%s}`, partial)
		stop = "tool_use"
	}
	const usage = `{"input_tokens":%d,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"output_tokens":%d,"service_tier":"standard"}`
	if m := standInCut.FindStringSubmatch(standInFromUser(msgs)); m != nil && !req.Stream {
		// A whole answer is cut too: the harness asks for one when its
		// streams keep failing.
		n, _ := strconv.Atoi(m[1])
		s.mu.Lock()
		s.cuts++
		cut := s.cuts <= n
		s.mu.Unlock()
		if cut {
			panic(http.ErrAbortHandler)
		}
	}
	if !req.Stream {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":%q,"type":"message","role":"assistant","model":%q,"content":[%s],"stop_reason":%q,"stop_sequence":null,"usage":`+usage+"}\n", id, req.Model, block, stop, in, 5)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	event := func(name, data string) {
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
	// The order of a stream's fields is the API's as scripts/check-stand-in.sh
	// last read it (2026-11-28: the model first).
	event("message_start", fmt.Sprintf(`{"type":"message_start","message":{"model":%q,"id":%q,"type":"message","role":"assistant","content":[],"stop_reason":null,"stop_sequence":null,"usage":`+usage+`}}`, req.Model, id, in, 1))
	event("content_block_start", `{"type":"content_block_start","index":0,"content_block":`+blockStart+`}`)
	event("ping", `{"type":"ping"}`)
	time.Sleep(50 * time.Millisecond) // a stream comes in pieces
	if m := standInSlow.FindStringSubmatch(first); m != nil {
		if n, _ := strconv.Atoi(m[1]); n > 0 && n <= 120 {
			for i := 0; i < n; i++ { // a ping a second, as a long answer has
				select {
				case <-r.Context().Done():
					return
				case <-time.After(time.Second):
				}
				event("ping", `{"type":"ping"}`)
			}
		}
	}
	event("content_block_delta", `{"type":"content_block_delta","index":0,"delta":`+blockDelta+`}`)
	if m := standInCut.FindStringSubmatch(standInFromUser(msgs)); m != nil {
		// The connection is dropped with the answer under way, as a proxy
		// that restarts drops it: the first N answers of the conversation.
		n, _ := strconv.Atoi(m[1])
		s.mu.Lock()
		s.cuts++
		cut := s.cuts <= n
		s.mu.Unlock()
		if cut {
			panic(http.ErrAbortHandler)
		}
	}
	event("content_block_stop", `{"type":"content_block_stop","index":0}`)
	event("message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q,"stop_sequence":null},"usage":{"input_tokens":%d,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":5}}`, stop, in))
	event("message_stop", `{"type":"message_stop"}`)
}

var standInCut = regexp.MustCompile(`(?m)^stand-in: cut ([0-9]+)$`)

// standInFail is a line that has the second API refuse each request of the
// conversation it scripts, with an error Codex does not ask again after.
var standInFail = regexp.MustCompile(`(?m)^stand-in: fail$`)

var standInSlow = regexp.MustCompile(`(?m)^stand-in: slow ([0-9]+)$`)

// standInUse is one line of a conversation's script.
type standInUse struct {
	tool  string
	input json.RawMessage
}

// standInScript is the script in a conversation's first message.
func standInScript(text string) []standInUse {
	var script []standInUse
	for _, line := range strings.Split(text, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "stand-in: use ")
		if !ok {
			continue
		}
		tool, input, _ := strings.Cut(rest, " ")
		if input = strings.TrimSpace(input); !json.Valid([]byte(input)) || !strings.HasPrefix(input, "{") {
			input = "{}"
		}
		script = append(script, standInUse{tool: tool, input: json.RawMessage(input)})
	}
	return script
}

// sendOn sends a request on to the address forwarded to, whole, and passes
// back its answer as it comes, counting it by model and status.
func (s *standIn) sendOn(w http.ResponseWriter, r *http.Request, body []byte, model string) {
	out, err := http.NewRequestWithContext(r.Context(), r.Method, s.forward+r.URL.RequestURI(), bytes.NewReader(body))
	if err != nil {
		apiError(w, http.StatusBadGateway, "api_error", "the stand-in cannot send on: "+err.Error())
		return
	}
	for k, vs := range r.Header {
		switch http.CanonicalHeaderKey(k) {
		case "Connection", "Content-Length", "Keep-Alive", "Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade":
			continue
		}
		out.Header[k] = vs
	}
	resp, err := http.DefaultTransport.RoundTrip(out)
	status := "error"
	if err == nil {
		status = strconv.Itoa(resp.StatusCode)
	}
	s.mu.Lock()
	s.forwarded[model+" "+status]++
	s.mu.Unlock()
	if err != nil {
		apiError(w, http.StatusBadGateway, "api_error", "the stand-in could not send on: "+err.Error())
		return
	}
	defer resp.Body.Close()
	for k, vs := range resp.Header {
		switch k {
		case "Connection", "Content-Length", "Keep-Alive", "Transfer-Encoding":
			continue
		}
		if strings.HasPrefix(strings.ToLower(k), "anthropic-ratelimit-") {
			continue // the account's standing is not the trial's
		}
		w.Header()[k] = vs
	}
	w.WriteHeader(resp.StatusCode)
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
		if err != nil {
			return
		}
	}
}

// standInMsg is a message of a conversation as the stand-in reads it,
// whichever API it came in: who said it, its text, how many tools it asks
// for, and what the tools it carries back gave.
type standInMsg struct {
	role    string // user or assistant
	text    string
	uses    int
	results []string
}

// standInFirst is the text of a conversation's first message, where its
// script is.
// standInFromUser is the text of every message from the user, one after
// another.
func standInFromUser(msgs []standInMsg) string {
	var b strings.Builder
	for _, m := range msgs {
		if m.role == "user" {
			b.WriteString(m.text)
			b.WriteString("\n")
		}
	}
	return b.String()
}

func standInFirst(msgs []standInMsg) string {
	if len(msgs) == 0 {
		return ""
	}
	return msgs[0].text
}

// standInNext is what the stand-in answers a conversation with: its text,
// or the tool its script asks for now (nil for none). noTools says the
// answer is text whatever the script asks (a compaction's, the
// classifier's); compaction that the answer is a summary, which carries
// the conversation's when-lines on.
func standInNext(msgs []standInMsg, given []standInWhen, compaction, noTools bool) (string, *standInUse) {
	first := standInFirst(msgs)
	asked := 0
	var results []string
	for _, m := range msgs {
		if m.role == "assistant" {
			asked += m.uses
		}
		for _, r := range m.results {
			results = append(results, fmt.Sprintf("result %d: %s", len(results)+1, r))
		}
	}
	said := "ok"
	if strings.Contains(first, "\nstand-in: tell results") && len(results) > 0 {
		said = strings.Join(results, "\n")
	}
	whens, pending := standInWhens(msgs, given)
	if compaction && len(whens) > 0 {
		var lines []string
		for _, w := range whens {
			if w.line != "" { // a given line is the stand-in's, not the conversation's
				lines = append(lines, w.line)
			}
		}
		said = "ok\n" + strings.Join(lines, "\n")
	}
	script := standInScript(first)
	if pending != nil {
		script, asked = []standInUse{*pending}, 0
	}
	if noTools || asked >= len(script) {
		return said, nil
	}
	return said, &script[asked]
}

// standInWhen is a line `stand-in: when "TEXT" use TOOL {...}`, or one
// given from outside the conversation (no line).
type standInWhen struct {
	line, text string
	use        standInUse
}

var standInWhenLine = regexp.MustCompile(`^stand-in: when "([^"]+)" use (\S+)\s*(.*)$`)

// standInWhens are the when-lines of a conversation's messages from the
// user, each once, and the tool to ask for now, if one is due: of the
// newest message from the user that holds the TEXT of one (its stand-in
// lines aside), the lines whose TEXT it holds, less those asked for since.
func standInWhens(msgs []standInMsg, given []standInWhen) ([]standInWhen, *standInUse) {
	whens := append([]standInWhen(nil), given...)
	seen := map[string]bool{}
	texts := make([]string, len(msgs))
	for i, m := range msgs {
		if m.role != "user" {
			continue
		}
		var plain []string
		for _, line := range strings.Split(m.text, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "stand-in:") {
				plain = append(plain, line)
				continue
			}
			w := standInWhenLine.FindStringSubmatch(line)
			if w == nil || seen[line] {
				continue
			}
			seen[line] = true
			input := strings.TrimSpace(w[3])
			if !json.Valid([]byte(input)) || !strings.HasPrefix(input, "{") {
				input = "{}"
			}
			whens = append(whens, standInWhen{line: line, text: w[1], use: standInUse{tool: w[2], input: json.RawMessage(input)}})
		}
		texts[i] = strings.Join(plain, "\n")
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].role != "user" {
			continue
		}
		var due []standInUse
		for _, w := range whens {
			if strings.Contains(texts[i], w.text) {
				due = append(due, w.use)
			}
		}
		if len(due) == 0 {
			continue
		}
		asked := 0
		for _, m := range msgs[i+1:] {
			if m.role == "assistant" {
				asked += m.uses
			}
		}
		if asked < len(due) {
			return whens, &due[asked]
		}
		return whens, nil
	}
	return whens, nil
}

// standInContent is a message's text and how many tools it asks for; its
// content is a string or a list of blocks.
func standInContent(raw json.RawMessage) (text string, uses int) {
	if json.Unmarshal(raw, &text) == nil {
		return text, 0
	}
	var blocks []struct{ Type, Text string }
	_ = json.Unmarshal(raw, &blocks)
	for _, b := range blocks {
		switch b.Type {
		case "text":
			text += b.Text + "\n"
		case "tool_use":
			uses++
		}
	}
	return text, uses
}

// standInResults are what the tools of a message gave back, each on one
// line of at most 300 characters, an error marked as one.
func standInResults(raw json.RawMessage) []string {
	var blocks []struct {
		Type    string          `json:"type"`
		IsError bool            `json:"is_error"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	var out []string
	for _, b := range blocks {
		if b.Type != "tool_result" {
			continue
		}
		text, _ := standInContent(b.Content)
		text = strings.Join(strings.Fields(text), " ")
		if len(text) > 300 {
			text = text[:300]
		}
		if b.IsError {
			text = "ERROR " + text
		}
		out = append(out, text)
	}
	return out
}

func standInCmd(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "compare" {
		_, flags, err := parse(args[1:])
		if err != nil {
			return err
		}
		return standInCompare(ctx, flags)
	}
	if len(args) > 0 && args[0] == "try" {
		_, flags, err := parse(args[1:])
		if err != nil {
			return err
		}
		return standInTry(ctx, flags)
	}
	if len(args) > 0 && args[0] == "ask" {
		_, flags, err := parse(args[1:])
		if err != nil {
			return err
		}
		return standInAsk(ctx, flags)
	}
	listen := envOr("STAND_IN_LISTEN", ":8080")
	srv := &http.Server{Addr: listen, Handler: standInFromEnv(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	fmt.Fprintf(os.Stderr, "a stand-in for the model's API listens on %s; it answers \"ok\" to everything\n", listen)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// standInAsk sends one message as a harness would: to the model's API (or
// --url), through the proxy the environment names, with whatever stands in
// the environment for a credential. It prints what came back.
func standInAsk(ctx context.Context, flags map[string][]string) error {
	base := one(flags, "url", envOr("ANTHROPIC_BASE_URL", "https://api.anthropic.com"))
	model := one(flags, "model", "")
	if model == "" {
		// This is a direct API request. It needs a model ID even in
		// a trial's hand-made caller, which has no tiers.
		tiers, err := modeltier.Parse(os.Getenv("AGENT_TIERS"))
		if err != nil {
			return fmt.Errorf("AGENT_TIERS: %w", err)
		}
		check, ok := tiers["check"]
		if !ok || check.Harness == "codex" {
			return errors.New("stand-in ask: give --model when there is no Claude check tier")
		}
		model = check.Model
	}
	_, stream := flags["stream"]
	// As a harness's requests differ: the most to answer with (its check
	// of its quota asks for one token), the session it is of, and whether
	// it asks for the hour's prompt cache, as a main thread does.
	most, err := strconv.Atoi(one(flags, "max-tokens", "16"))
	if err != nil {
		return errors.New("--max-tokens is a number")
	}
	body, _ := json.Marshal(map[string]any{"model": model, "max_tokens": most, "stream": stream,
		"messages": []map[string]string{{"role": "user", "content": one(flags, "say", "Reply with the single word ok.")}}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("Authorization", "Bearer "+envOr("CLAUDE_CODE_OAUTH_TOKEN", "a-placeholder"))
	req.Header.Set("User-Agent", "stand-in-ask")
	if id := one(flags, "session", ""); id != "" {
		req.Header.Set("X-Claude-Code-Session-Id", id)
	}
	if account := one(flags, "account", ""); account != "" {
		// As the usage reading's job asks for one account by name.
		req.Header.Set("X-Egress-Account", account)
	}
	if _, hour := flags["hour"]; hour {
		req.Header.Set("anthropic-beta", "extended-cache-ttl-2025-04-11")
	}
	resp, err := sourceClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	text, usage := "", ""
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		for _, line := range strings.Split(string(raw), "\n") {
			data, ok := strings.CutPrefix(line, "data: ")
			if !ok {
				continue
			}
			var ev struct {
				Delta struct{ Text string } `json:"delta"`
				Usage json.RawMessage       `json:"usage"`
			}
			if json.Unmarshal([]byte(data), &ev) == nil {
				text += ev.Delta.Text
				if len(ev.Usage) > 0 {
					usage = string(ev.Usage)
				}
			}
		}
	} else {
		var m struct {
			Content []struct{ Text string }  `json:"content"`
			Usage   json.RawMessage          `json:"usage"`
			Error   struct{ Message string } `json:"error"`
		}
		_ = json.Unmarshal(raw, &m)
		for _, c := range m.Content {
			text += c.Text
		}
		usage = string(m.Usage)
		if m.Error.Message != "" {
			text = m.Error.Message
		}
	}
	fmt.Printf("status %d\ntext %s\nusage %s\nstanding %s, 5h at %s\n", resp.StatusCode, text, usage,
		resp.Header.Get("anthropic-ratelimit-unified-status"), resp.Header.Get("anthropic-ratelimit-unified-5h-utilization"))
	if _, all := flags["standing"]; all {
		// Every header of the standing, as the caller was given it.
		var lines []string
		for name, vs := range resp.Header {
			if short, ok := strings.CutPrefix(strings.ToLower(name), meter.StandingPrefix); ok && len(vs) > 0 {
				lines = append(lines, "header "+short+": "+vs[0])
			}
		}
		sort.Strings(lines)
		for _, l := range lines {
			fmt.Println(l)
		}
	}
	if resp.StatusCode/100 != 2 {
		os.Exit(3)
	}
	return nil
}
