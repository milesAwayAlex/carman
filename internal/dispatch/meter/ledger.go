package meter

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"carman/internal/dispatch/message"
)

// Record is what one agent's pod used of one model over a stretch of time:
// the data of a model.usage event. A request for the model is counted
// under the model it asked for, refused or not; Model is empty for the
// harness's other requests (its settings, its limits: Side), for a request
// whose model could not be read, and for refusals of an address.
type Record struct {
	Agent  string `json:"agent"`
	Pod    string `json:"pod,omitempty"`
	PodUID string `json:"pod_uid,omitempty"`
	Model  string `json:"model,omitempty"`
	// Account is the account its answers went out on, where the proxy
	// holds several (ADR 0105): a pod's answers on two
	// accounts are two records.
	Account string `json:"account,omitempty"`
	// Provider is the model's provider where it is not the first one: the
	// plan's backend Codex asks (ProviderCodex; ADR 0148, decision 3). The
	// first provider's records say none.
	Provider string `json:"provider,omitempty"`
	Requests int64  `json:"requests"`
	// Requests for the model answered with an error (4xx or 5xx, the API's
	// or the meter's), or a stream that ended in one.
	Errors int64 `json:"errors,omitempty"`
	// Requests that were not for the model, counted in Requests too, and
	// those of them answered with an error: a harness's start is refused
	// some of these every time, which is not a fault.
	Side       int64 `json:"side,omitempty"`
	SideErrors int64 `json:"side_errors,omitempty"`
	// Requests refused because the address was no agent's pod; Agent is
	// then empty and Address is where they came from.
	Refused int64  `json:"refused,omitempty"`
	Address string `json:"address,omitempty"`
	// Calls the meter refused because the agent was over its budget at
	// the proxy (ADR 0064).
	OverBudget int64 `json:"over_budget,omitempty"`
	// Answers whose usage could not be read.
	Unread int64 `json:"unread,omitempty"`
	// Requests the meter did not pass: to a path of the API it does not
	// know to spend nothing, or to one in a form it does not count.
	Unpassed int64 `json:"unpassed,omitempty"`
	// Answers cut before the event that says their output, whose output
	// is counted from what was streamed (a token for every three bytes).
	Cut int64 `json:"cut,omitempty"`
	// Tokens by kind, as the API names them (input_tokens, output_tokens,
	// cache_creation_input_tokens, cache_read_input_tokens, and the cache's
	// breakdown as cache_creation.NAME), summed over the answers.
	Tokens      map[string]int64 `json:"tokens,omitempty"`
	ServerTools map[string]int64 `json:"server_tool_use,omitempty"`
	// The sessions the requests named (the harness's own word, not the
	// proxy's), at most a few.
	Sessions []string `json:"sessions,omitempty"`
	// Seen is, by session, its last answered request in the record: when
	// it ended, its prompt (input, cache written and cache read tokens)
	// and the weighted tokens of all its answers here; what the session
	// lifecycle's records take (ADR 0099). The session is the one the
	// pod was made for, never one a request names: a record of a pod made
	// for no session has none.
	Seen map[string]*SessionSeen `json:"seen,omitempty"`
	// SeenOver: answers of sessions past MaxSeen, not said by session.
	SeenOver int64     `json:"seen_over,omitempty"`
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	// The proxy's pod that saw it.
	Meter string `json:"meter,omitempty"`
}

func (t *Record) addTokens(tokens, tools map[string]int64) {
	for k, n := range tokens {
		if t.Tokens == nil {
			t.Tokens = map[string]int64{}
		}
		t.Tokens[k] += n
	}
	for k, n := range tools {
		if t.ServerTools == nil {
			t.ServerTools = map[string]int64{}
		}
		t.ServerTools[k] += n
	}
}

// SessionSeen is what one record saw of one session. Last is zero when
// it saw none of its main conversation's answers.
type SessionSeen struct {
	Last     time.Time `json:"last,omitzero"`
	Prompt   int64     `json:"prompt,omitempty"`
	Weighted int64     `json:"weighted,omitempty"`
	// Conversations are, by the conversation a request named where that is
	// not the session's own id (Codex's Session-Id, the id Codex chose for
	// its conversation: ADR 0148, decision 8), its last answer's time and
	// prompt in the record: which of them is the session's main
	// conversation the meter does not know, and the session's record does
	// (Session.Conversation). At most MaxConversations: a new one past
	// them takes the place of the one that answered longest ago, each so
	// put out counted in ConversationsOver. Their weight is in Weighted,
	// whatever the conversation.
	Conversations     map[string]*ConversationSeen `json:"conversations,omitempty"`
	ConversationsOver int64                        `json:"conversations_over,omitempty"`
}

// ConversationSeen is a conversation's last answer in a record: when it
// ended and its prompt.
type ConversationSeen struct {
	Last   time.Time `json:"last"`
	Prompt int64     `json:"prompt,omitempty"`
}

// MaxConversations is how many conversations of one session a record
// says: its main one, and a few of its subagents', reviews' and nested
// Codexes' (each a conversation of its own), which are never main. Past
// them the one that answered longest ago is put out: the main
// conversation answers again as soon as its subagents have, so a turn
// that starts more than these keeps it.
const MaxConversations = 8

// MaxSeen is how many sessions one record says what it saw of; the rest
// are counted in SeenOver. A record is one pod's, which is made for one
// session, so this only guards the record's size.
const MaxSeen = 16

var sessionIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// see counts one answer of a session, at the record's latest time: its
// weighted tokens always, its time and prompt where it was of the main
// conversation (not a subagent's, a helper's or a side request's). Only
// an id of the shape the harness and the lifecycle use is taken.
func (t *Record) see(id string, tokens map[string]int64, main bool) {
	if !sessionIDRe.MatchString(id) {
		return
	}
	s := t.Seen[id]
	if s == nil {
		if len(t.Seen) >= MaxSeen {
			t.SeenOver++
			return
		}
		if t.Seen == nil {
			t.Seen = map[string]*SessionSeen{}
		}
		s = &SessionSeen{}
		t.Seen[id] = s
	}
	if main {
		s.Last = t.To
		s.Prompt = promptOf(tokens)
	}
	s.Weighted += Weighted(tokens)
}

// seeIn says, for a session see has counted the answer of, the
// conversation the request named, where it is not the session's own id:
// its time and prompt, for the session's record to take as main where
// it is the conversation on record.
func (t *Record) seeIn(id, conversation string, tokens map[string]int64) {
	s := t.Seen[id]
	if s == nil || conversation == "" || conversation == id {
		return
	}
	c := s.Conversations[conversation]
	if c == nil {
		if len(s.Conversations) >= MaxConversations {
			oldest := ""
			for k, v := range s.Conversations {
				if oldest == "" || v.Last.Before(s.Conversations[oldest].Last) || (v.Last.Equal(s.Conversations[oldest].Last) && k < oldest) {
					oldest = k
				}
			}
			delete(s.Conversations, oldest)
			s.ConversationsOver++
		}
		if s.Conversations == nil {
			s.Conversations = map[string]*ConversationSeen{}
		}
		c = &ConversationSeen{}
		s.Conversations[conversation] = c
	}
	c.Last, c.Prompt = t.To, promptOf(tokens)
}

// promptOf is an answer's prompt: its input, cache written and cache read.
func promptOf(tokens map[string]int64) int64 {
	return tokens["input_tokens"] + tokens["cache_creation_input_tokens"] + tokens["cache_read_input_tokens"]
}

func (t *Record) addSession(id string) {
	if id == "" || len(t.Sessions) >= 8 || slices.Contains(t.Sessions, id) {
		return
	}
	t.Sessions = append(t.Sessions, id)
}

// String is the record as one line of the meter's own log.
func (t Record) String() string {
	var parts []string
	for _, k := range []string{"input_tokens", "output_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"} {
		parts = append(parts, fmt.Sprintf("%s=%d", strings.TrimSuffix(k, "_tokens"), t.Tokens[k]))
	}
	who := t.Agent
	if who == "" {
		who = "(refused " + t.Address + ")"
	}
	model := t.Model
	if t.Account != "" {
		model += " account=" + t.Account
	}
	if t.Provider != "" {
		model += " provider=" + t.Provider
	}
	return fmt.Sprintf("%s pod=%s model=%s requests=%d errors=%d side=%d side_errors=%d refused=%d over_budget=%d unread=%d unpassed=%d cut=%d %s from=%s to=%s",
		who, t.Pod, model, t.Requests, t.Errors, t.Side, t.SideErrors, t.Refused, t.OverBudget, t.Unread, t.Unpassed, t.Cut, strings.Join(parts, " "),
		t.From.UTC().Format(time.RFC3339), t.To.UTC().Format(time.RFC3339))
}

type key struct{ agent, pod, uid, model, account, address, provider string }

// Ledger adds up requests by agent, pod and model. A tally is closed, to be
// sent as one record, when its pod has asked nothing for Idle, or when it
// has been open for Longest: a run of a few minutes is one record per
// model, an hour's session a few.
type Ledger struct {
	Idle    time.Duration
	Longest time.Duration
	Now     func() time.Time

	mu   sync.Mutex
	open map[key]*Record
}

func (l *Ledger) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

func (l *Ledger) add(who message.Caller, model string, f func(*Record)) {
	l.tally(key{agent: who.Agent, pod: who.Pod, uid: who.PodUID, model: model}, f)
}

// addOn counts an answer of the model on an account.
func (l *Ledger) addOn(who message.Caller, model, account string, f func(*Record)) {
	l.tally(key{agent: who.Agent, pod: who.Pod, uid: who.PodUID, model: model, account: account}, f)
}

// addFor counts a request of a provider other than the first.
func (l *Ledger) addFor(provider string, who message.Caller, model, account string, f func(*Record)) {
	l.tally(key{agent: who.Agent, pod: who.Pod, uid: who.PodUID, model: model, account: account, provider: provider}, f)
}

// refuseFor counts a request refused at a provider other than the first's
// socket, from a pod that is no agent's.
func (l *Ledger) refuseFor(provider, address, pod string) {
	l.tally(key{pod: pod, address: address, provider: provider}, func(t *Record) { t.Requests++; t.Refused++ })
}

func (l *Ledger) refuse(address, pod string) {
	l.tally(key{pod: pod, address: address}, func(t *Record) { t.Requests++; t.Refused++ })
}

func (l *Ledger) tally(k key, f func(*Record)) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.open == nil {
		l.open = map[key]*Record{}
	}
	t := l.open[k]
	if t == nil {
		t = &Record{Agent: k.agent, Pod: k.pod, PodUID: k.uid, Model: k.model, Account: k.account, Provider: k.provider, Address: k.address, From: now}
		l.open[k] = t
	}
	t.To = now
	f(t)
}

// Due closes the tallies that are idle or old enough, or all of them, and
// returns them oldest first.
func (l *Ledger) Due(all bool) []Record {
	now := l.now()
	l.mu.Lock()
	var out []Record
	for k, t := range l.open {
		if all || now.Sub(t.To) >= l.Idle || now.Sub(t.From) >= l.Longest {
			out = append(out, *t)
			delete(l.open, k)
		}
	}
	l.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].From.Before(out[j].From) })
	return out
}

// Sender sends the ledger's closed records, every so often and, with
// Final, all of them when it stops. A record that cannot be sent is kept and tried again, up
// to a limit; each is also a line of the meter's own log, so that what the
// proxy saw is on record even where the dispatcher is not.
type Sender struct {
	Ledger *Ledger
	Every  time.Duration
	// Emit sends one record; nil keeps the records in the log only.
	Emit  func(ctx context.Context, r Record) error
	Meter string
	Log   *slog.Logger
	// Keep is how many unsent records are kept for another try.
	Keep int
	// Retry is how often Final tries again (2s when zero).
	Retry time.Duration

	pending []Record
}

func (s *Sender) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Run sends what is due until ctx ends. What is open then is sent by
// Final, once whatever was still being answered has been counted.
func (s *Sender) Run(ctx context.Context) {
	t := time.NewTicker(s.Every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Flush(ctx, false)
		}
	}
}

// Final closes every tally and sends what is unsent, trying again every
// retry until all is sent or ctx ends: at the meter's end, when the
// dispatcher may be restarting too. What is not sent by then is in the
// meter's log only.
func (s *Sender) Final(ctx context.Context) {
	retry := s.Retry
	if retry <= 0 {
		retry = 2 * time.Second
	}
	s.Flush(ctx, true)
	for len(s.pending) > 0 && s.Emit != nil {
		select {
		case <-ctx.Done():
			s.log().Error("model use not recorded in the dispatcher's log: the meter is ending", "records", len(s.pending))
			return
		case <-time.After(retry):
		}
		s.Flush(ctx, true)
	}
}

// Flush sends what is due (everything, with all).
func (s *Sender) Flush(ctx context.Context, all bool) {
	for _, r := range s.Ledger.Due(all) {
		r.Meter = s.Meter
		s.log().Info("model use: " + r.String())
		s.pending = append(s.pending, r)
	}
	if s.Emit == nil {
		s.pending = nil
		return
	}
	var kept []Record
	for i, r := range s.pending {
		if err := s.Emit(ctx, r); err != nil {
			s.log().Warn("model use not recorded in the dispatcher's log yet", "agent", r.Agent, "pod", r.Pod, "error", err)
			kept = append(kept, s.pending[i:]...)
			break
		}
	}
	if keep := s.Keep; keep > 0 && len(kept) > keep {
		s.log().Error("model use dropped: the dispatcher has not taken it for too long", "records", len(kept)-keep)
		kept = kept[len(kept)-keep:]
	}
	s.pending = kept
}

// EventID is the ID of a record's event: the same record sent twice is
// one event.
func EventID(r Record) string {
	who := r.Agent
	if who == "" {
		who = "refused/" + r.Address
	}
	model := r.Model
	if model == "" {
		model = "-"
	}
	if r.Account != "" {
		model += "@" + r.Account
	}
	if r.Provider != "" {
		model = r.Provider + ":" + model
	}
	return fmt.Sprintf("%s/%s/%s/%s/%s", TypeModelUsage, r.Meter, who, r.Pod, model) + "/" + r.From.UTC().Format(time.RFC3339Nano)
}
