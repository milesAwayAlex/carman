package meter

import (
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// Sessions bound to accounts (ADR new-sessions-bound-to-accounts). In
// shadow the meter works out, for each session, which account it would be
// on, and records it, and changes nothing about which account a request
// goes out on. Live, a session's requests go out on the account it is
// bound to.
//
// A session (the harness's X-Claude-Code-Session-Id) is bound to one
// account for as long as its prompt cache can live: an hour and a little
// after its last request. Everything that carries the session's id follows
// the binding: its subagents and forks (a fork reads its parent's cached
// prefix) and its side requests. A session is placed by the accounts'
// last readings and moved only by the API's refusal of its account.

// The events of the shadow: what would be done (few a session), what
// went where against where it would have gone (every few minutes), and
// the table itself, from which a meter that starts takes up.
const (
	TypeBindingWould = "model.binding.would"
	TypeBindingTally = "model.binding.tally"
	TypeBindingTable = "model.binding.table"
	// TypeBinding is what was done to a binding, live: the same record as
	// what would have been done in shadow.
	TypeBinding = "model.binding"
)

// Would is one thing the meter would have done to a session's binding.
type Would struct {
	// Kind: placed (at first sight, or after a lapse), moved (its account
	// refused its model), diverted (requests of another model than the
	// session's own go elsewhere, the binding staying), lapsed; and of an
	// account, not a session: rested (the API refused it for a limit, From
	// being the account), held (every binding was put on To, the account
	// a person told the proxy to hold), adopted (the sessions at work when
	// bindings began to decide were bound to To, the account they were on).
	Kind string `json:"kind"`
	// Live says it was done, not only worked out.
	Live    bool   `json:"live,omitempty"`
	Session string `json:"session"`
	Agent   string `json:"agent,omitempty"`
	Model   string `json:"model,omitempty"`
	From    string `json:"from,omitempty"`
	To      string `json:"to,omitempty"`
	Why     string `json:"why"`
	// Turns is the account plain taking turns would have chosen at a
	// placement; Actual the account the request went out on.
	Turns  string `json:"taking_turns,omitempty"`
	Actual string `json:"actual,omitempty"`
	// Of a move: the limit refused, until when the account rests for it,
	// the answer's own standing, and the cached prompt the session would
	// have had to write again on the account it moves to.
	Limit       string     `json:"limit,omitempty"`
	Until       int64      `json:"until,omitempty"`
	Standing    *LimitInfo `json:"standing,omitempty"`
	CacheTokens int64      `json:"cache_tokens,omitempty"`
	// Of a placement: each account's reading as it was used.
	Readings map[string]BoundStanding `json:"readings,omitempty"`
	// Of a lapse: what the session asked while bound.
	Requests int64     `json:"requests,omitempty"`
	At       time.Time `json:"at"`
}

// BoundStanding is one account as the bindings know it.
type BoundStanding struct {
	Stood
	// FiveHourWindow says the account's latest answer carried a five-hour
	// window: learned, not configured.
	FiveHourWindow bool `json:"five_hour_window"`
	// Own is each model's own limit on the account, as that model's
	// answers gave it.
	Own map[string]Window `json:"own,omitempty"`
	// Rests is until when the account rests, by limit (five_hour,
	// seven_day, or own/MODEL).
	Rests map[string]int64 `json:"rests,omitempty"`
}

// Bound is one session's binding.
type Bound struct {
	Session string    `json:"session"`
	Account string    `json:"account"`
	Agent   string    `json:"agent,omitempty"`
	Model   string    `json:"model,omitempty"` // the session's main model
	Turns   string    `json:"taking_turns,omitempty"`
	Placed  time.Time `json:"placed"`
	Last    time.Time `json:"last"`
	Prefix  int64     `json:"prefix,omitempty"` // its cached prompt, in tokens, as last seen

	requests int64
	by       map[string]int64  // what it sent, by model: says which is its main one
	prefixes []int64           // of its main model's last answers
	aside    map[string]string // a model's requests sent elsewhere, by model
}

// BindingTable is the bindings as kept between two meters.
type BindingTable struct {
	At time.Time `json:"at"`
	// Live says the bindings decided where requests went: a table kept in
	// shadow says only where sessions would have been.
	Live     bool                        `json:"live,omitempty"`
	Bindings []Bound                     `json:"bindings"`
	Rests    map[string]map[string]int64 `json:"rests,omitempty"`
	Turn     string                      `json:"turn,omitempty"`
}

// BoundTally is what went out over a stretch, by where it would have gone
// (bound, and by taking turns) and where it went.
type BoundTally struct {
	Would    string           `json:"would"`
	Turns    string           `json:"taking_turns,omitempty"`
	Actual   string           `json:"actual"`
	Requests int64            `json:"requests"`
	Tokens   map[string]int64 `json:"tokens,omitempty"`
}

// Unbound is what a request with no binding is tallied under: it would go
// out as today, on the account held.
const Unbound = "(as held)"

// Bindings is the table of sessions and the accounts they would be on.
type Bindings struct {
	// Names are the accounts the meter has a credential for.
	Names func() []string
	// May is the accounts a session may use, among Names: every one when
	// nil. People and shared pools come in here, later.
	May func(session, agent string) []string
	// Order, when set, comes before the learned order: the accounts named,
	// in that order, then the rest.
	Order []string
	// Lapse is how long after a session's last request its binding lives:
	// its prompt cache's hour and a margin (65m when zero).
	Lapse time.Duration
	// Most is how many bindings are kept (2000 when zero): beyond it the
	// one longest silent goes.
	Most int
	// Ceiling, Full and OwnFull say when a window has no room for a new
	// session: the five-hour one, the week, a model's own limit (0.85,
	// 0.98, 0.97 when zero).
	Ceiling, Full, OwnFull float64
	Now                    func() time.Time
	Log                    *slog.Logger
	// Live says the bindings decide: whoever asks sends the request out on
	// the account Ask names. Otherwise they are a shadow.
	Live bool
	// Told is given each thing done (live) or that would have been done.
	Told func(Would)

	mu      sync.Mutex
	byID    map[string]*Bound
	stand   map[string]*BoundStanding
	turn    string
	tally   map[[3]string]*BoundTally
	changed bool
}

func (b *Bindings) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

func (b *Bindings) lapse() time.Duration {
	if b.Lapse > 0 {
		return b.Lapse
	}
	return 65 * time.Minute
}

func orDefault(v, d float64) float64 {
	if v > 0 {
		return v
	}
	return d
}

// Refused is one limit an answer refused for, and until when.
type Refused struct {
	// Limit is five_hour or seven_day, the account's for every model, or
	// the name the answer gives a model's own limit.
	Limit string `json:"limit"`
	// Own says the limit is the asked model's own: the account rests for
	// that model only.
	Own   bool  `json:"own,omitempty"`
	Until int64 `json:"until"`
}

// noReset is how long an account rests for a limit whose refusal named no
// reset.
const noReset = 5 * time.Minute

// Classify says whether an answer is the API's refusal of the account for
// a limit of the plan's, for which limits, and otherwise why not. Only a
// 429 whose own headers show a window rejected is one: the account's
// five-hour or seven-day window, or another, which is the asked model's
// own. Not one: any other status; a 429 that says nothing of the
// account's standing (the harness's own quota check is answered so while
// real requests pass); one whose windows are all allowed (a limit by the
// minute); and one refused for something that is no window of the answer
// (overage alone).
func Classify(status int, li LimitInfo, said bool, now time.Time) ([]Refused, string) {
	switch {
	case status != http.StatusTooManyRequests:
		return nil, fmt.Sprintf("status %d is not a refusal for a limit", status)
	case !said:
		return nil, "a 429 that says nothing of the account's standing"
	}
	rejected := map[string]bool{}
	for n, w := range li.Windows {
		if w.Status == "rejected" {
			rejected[n] = true
		}
	}
	// The limit the answer names as the one that decided, when it is a
	// window: one of the two shared ones, or one the answer carries.
	if t := li.RateLimitType; li.Status == "rejected" && t != "" {
		if _, carried := li.Windows[t]; carried || t == "five_hour" || t == "seven_day" {
			rejected[t] = true
		}
	}
	if len(rejected) == 0 {
		if li.Status == "rejected" {
			return nil, fmt.Sprintf("refused for %q, which is no window of the account's: not a limit of the plan's windows (overage alone)", li.RateLimitType)
		}
		return nil, "a 429 with every window allowed: a limit by the minute, not of the plan's windows"
	}
	names := make([]string, 0, len(rejected))
	for n := range rejected {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []Refused
	for _, n := range names {
		until := li.Windows[n].ResetsAt
		if until == 0 {
			until = li.ResetsAt
		}
		if until <= now.Unix() {
			until = now.Add(noReset).Unix()
		}
		out = append(out, Refused{Limit: n, Own: n != "five_hour" && n != "seven_day", Until: until})
	}
	return out, ""
}

// restKey is what an account rests under for a refused limit: the limit
// itself when it is the whole account's, the model when it is a model's own.
func (r Refused) restKey(model string) string {
	if r.Own {
		return "own/" + model
	}
	return r.Limit
}

func (b *Bindings) standing(account string) *BoundStanding {
	if b.stand == nil {
		b.stand = map[string]*BoundStanding{}
	}
	s := b.stand[account]
	if s == nil {
		s = &BoundStanding{Own: map[string]Window{}, Rests: map[string]int64{}}
		b.stand[account] = s
	}
	return s
}

// Seed takes what the dispatcher's log holds of the accounts, where it is
// newer than what the meter read itself: an account that requests do not
// go out on is known by this.
func (b *Bindings) Seed(l Logged) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for n, a := range l.Accounts {
		s := b.standing(n)
		if a.At.IsZero() || !a.At.After(s.At) {
			continue
		}
		s.Stood, s.FiveHourWindow = a.Stood, !a.NoFiveHour
		for m, w := range a.Own {
			if s.Own[m].Status != "rejected" {
				s.Own[m] = w
			}
		}
	}
}

// saw takes an account's standing from an answer to a request of model.
func (b *Bindings) saw(account, model string, li LimitInfo, now time.Time) {
	five, ok5 := li.Windows["five_hour"]
	week, ok7 := li.Windows["seven_day"]
	if !ok5 && !ok7 {
		return
	}
	s := b.standing(account)
	s.FiveHourWindow, s.FiveHour = ok5, five
	if ok7 {
		s.SevenDay = week
	}
	s.Status, s.At = li.Status, now
	if model == "" {
		return
	}
	// The model's own limit: whatever other window its answers carry.
	own, has := Window{}, false
	for n, w := range li.Windows {
		if n == "five_hour" || n == "seven_day" {
			continue
		}
		if !has || w.Status == "rejected" || (own.Status != "rejected" && w.Utilization > own.Utilization) {
			own, has = w, true
		}
	}
	if has {
		s.Own[model] = own
	} else {
		delete(s.Own, model)
	}
}

// resting is the limit an account rests for now, for a model, and until
// when: the latest of the whole account's limits and that model's own.
func (b *Bindings) resting(account, model string, now time.Time) (string, int64) {
	s := b.stand[account]
	if s == nil {
		return "", 0
	}
	limit, until := "", int64(0)
	for _, k := range []string{"five_hour", "seven_day", "own/" + model} {
		if u := s.Rests[k]; u > now.Unix() && u > until {
			limit, until = k, u
		}
	}
	return limit, until
}

// room says whether an account has room for a new session of a model, by
// its last reading, and whether anything is known of it.
func (b *Bindings) room(account, model string, now time.Time) (room, known bool) {
	s := b.stand[account]
	if s == nil || s.At.IsZero() {
		return false, false
	}
	st := brought(s.Stood, now)
	if s.FiveHourWindow && st.FiveHour.Utilization >= orDefault(b.Ceiling, 0.85) {
		return false, true
	}
	if st.SevenDay.Utilization >= orDefault(b.Full, 0.98) {
		return false, true
	}
	if w, ok := s.Own[model]; ok && (w.ResetsAt == 0 || w.ResetsAt > now.Unix()) {
		if w.Status == "rejected" || w.Utilization >= orDefault(b.OwnFull, ownFull) {
			return false, true
		}
	}
	return true, true
}

// candidates are the accounts a session may use, in the order of
// preference: those the installation named first, in its order; then
// accounts with a five-hour window before those without (a five-hour
// window that is not used is lost within hours, a week's room is not);
// then the one whose week ends soonest; then by name.
func (b *Bindings) candidates(session, agent string, now time.Time) []string {
	var names []string
	if b.Names != nil {
		names = b.Names()
	}
	if b.May != nil {
		may := map[string]bool{}
		for _, n := range b.May(session, agent) {
			may[n] = true
		}
		kept := names[:0:0]
		for _, n := range names {
			if may[n] {
				kept = append(kept, n)
			}
		}
		names = kept
	}
	names = append([]string(nil), names...)
	named := map[string]int{}
	for i, n := range b.Order {
		if _, ok := named[n]; !ok {
			named[n] = i + 1
		}
	}
	type of struct {
		five bool
		week int64
	}
	at := map[string]of{}
	for _, n := range names {
		if s := b.stand[n]; s != nil && !s.At.IsZero() {
			at[n] = of{five: s.FiveHourWindow, week: brought(s.Stood, now).SevenDay.ResetsAt}
		}
	}
	sort.SliceStable(names, func(i, j int) bool {
		x, y := names[i], names[j]
		if nx, ny := named[x], named[y]; nx != ny {
			return nx != 0 && (ny == 0 || nx < ny)
		}
		if at[x].five != at[y].five {
			return at[x].five
		}
		if wx, wy := at[x].week, at[y].week; (wx == 0) != (wy == 0) {
			return wx != 0
		} else if d := wx - wy; d > 1800 || d < -1800 {
			return wx < wy
		}
		return x < y
	})
	return names
}

// place is the account a session of a model would be put on, and why:
// the first in the order that does not rest for the model and has room
// by its last reading; with none, one never read (its first answer says);
// with none, the first that does not rest; and when every one rests, the
// one that is free again soonest.
func (b *Bindings) place(session, agent, model string, now time.Time) (string, string) {
	names := b.candidates(session, agent, now)
	if len(names) == 0 {
		return "", "no account the session may use"
	}
	var unknown, awake []string
	soonest, free := "", int64(0)
	for _, n := range names {
		if _, until := b.resting(n, model, now); until != 0 {
			if soonest == "" || until < free {
				soonest, free = n, until
			}
			continue
		}
		awake = append(awake, n)
		room, known := b.room(n, model, now)
		switch {
		case room:
			return n, b.describe(n, model, now) + ": the first in the order with room"
		case !known:
			unknown = append(unknown, n)
		}
	}
	switch {
	case len(unknown) > 0:
		return unknown[0], fmt.Sprintf("no account known to have room for %s; the standing of account %s is not known, and it is tried", orNone(model), unknown[0])
	case len(awake) > 0:
		return awake[0], fmt.Sprintf("no account has room for %s by its last reading; account %s is the first in the order that does not rest", orNone(model), awake[0])
	}
	return soonest, fmt.Sprintf("every account rests for %s; account %s is free again soonest (%s)", orNone(model), soonest, at(free))
}

// describe says an account's reading in words.
func (b *Bindings) describe(account, model string, now time.Time) string {
	s := b.stand[account]
	if s == nil || s.At.IsZero() {
		return "account " + account + " (not read)"
	}
	st := brought(s.Stood, now)
	five := "no five-hour window"
	if s.FiveHourWindow {
		five = "five-hour at " + percent(st.FiveHour.Utilization)
	}
	out := fmt.Sprintf("account %s (%s, its week at %s", account, five, percent(st.SevenDay.Utilization))
	if st.SevenDay.ResetsAt != 0 {
		out += ", ending " + at(st.SevenDay.ResetsAt)
	}
	if w, ok := s.Own[model]; ok {
		out += fmt.Sprintf(", %s's own limit at %s", model, percent(w.Utilization))
	}
	return out + ")"
}

// takeTurns is the account plain taking turns would give the next
// session: the one after the last it gave, by name, among those the
// session may use that do not rest for the model.
func (b *Bindings) takeTurns(session, agent, model string, now time.Time) string {
	names := b.candidates(session, agent, now)
	sort.Strings(names)
	var awake []string
	for _, n := range names {
		if _, until := b.resting(n, model, now); until == 0 {
			awake = append(awake, n)
		}
	}
	if len(awake) == 0 {
		awake = names
	}
	if len(awake) == 0 {
		return ""
	}
	i := sort.Search(len(awake), func(i int) bool { return awake[i] > b.turn })
	if i >= len(awake) {
		i = 0
	}
	b.turn = awake[i]
	return b.turn
}

func (b *Bindings) readings(now time.Time) map[string]BoundStanding {
	out := map[string]BoundStanding{}
	for n, s := range b.stand {
		c := BoundStanding{Stood: s.Stood, FiveHourWindow: s.FiveHourWindow}
		for m, w := range s.Own {
			if c.Own == nil {
				c.Own = map[string]Window{}
			}
			c.Own[m] = w
		}
		for k, u := range s.Rests {
			if u > now.Unix() {
				if c.Rests == nil {
					c.Rests = map[string]int64{}
				}
				c.Rests[k] = u
			}
		}
		out[n] = c
	}
	return out
}

func (b *Bindings) tell(w Would) {
	b.changed = true
	w.Live = b.Live
	if b.Log != nil {
		b.Log.Info("a session's binding", "live", b.Live, "kind", w.Kind, "session", w.Session, "agent", w.Agent, "model", w.Model, "from", w.From, "to", w.To, "why", w.Why)
	}
	if b.Told != nil {
		// Not under the lock for long: whoever is told only queues it.
		b.Told(w)
	}
}

// Asked is one request as the bindings are asked about it.
type Asked struct {
	Session, Agent, Model string
	// Message says the request is a real message of a conversation: not
	// the harness's check of its quota, nor a request that is no message.
	// Only such a request binds a session.
	Message bool
	// Hour says the request asks for the hour's prompt cache, as a
	// session's main thread does on every request: the model it asks on
	// is the session's own.
	Hour bool
	// Actual is the account the request goes out on.
	Actual string
	// Held says an account is held for the agent by name: a hold is above
	// a binding.
	Held bool
	// Again says the request was asked about before (it is sent a second
	// time, its first account having refused it): it is not counted twice.
	Again bool
}

// Ask says which account a request would go out on, were bindings live.
// It binds the session at its first real message, moves a binding whose
// account rests for the session's own model, and sends a request of
// another model elsewhere when the bound account has no room for that
// model. The answer is Unbound for a request that would go as today: one
// with no session, one of a session not bound yet, and any of an agent an
// account is held for.
func (b *Bindings) Ask(q Asked) string {
	if b == nil || q.Session == "" {
		return Unbound
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if b.byID == nil {
		b.byID = map[string]*Bound{}
	}
	s := b.byID[q.Session]
	if s != nil && now.Sub(s.Last) > b.lapse() {
		b.lapsed(s, now)
		s = nil
	}
	if q.Held {
		// A hold wins: the session is not placed and not moved while its
		// agent is held to an account. A binding it had is kept, and
		// lapses as any does.
		if s != nil {
			s.Last = now
		}
		return Unbound
	}
	if s == nil {
		if !q.Message || q.Model == "" {
			return Unbound
		}
		to, why := b.place(q.Session, q.Agent, q.Model, now)
		if to == "" {
			return Unbound
		}
		s = &Bound{Session: q.Session, Account: to, Agent: q.Agent, Model: q.Model, Placed: now, Last: now,
			Turns: b.takeTurns(q.Session, q.Agent, q.Model, now), by: map[string]int64{q.Model: 0}}
		b.byID[q.Session] = s
		b.bound()
		b.tell(Would{Kind: "placed", Session: s.Session, Agent: s.Agent, Model: s.Model, To: to, Why: why, Turns: s.Turns,
			Actual: q.Actual, Readings: b.readings(now), At: now})
	}
	s.Last = now
	if q.Model == "" {
		return s.Account
	}
	// The session's own model is the one its main thread asks on: the one
	// most of its requests for the hour's cache name. A title or a
	// helper's request on a small model comes first and counts little.
	if s.by == nil {
		s.by = map[string]int64{}
	}
	if !q.Again && (len(s.by) < 16 || s.by[q.Model] != 0) {
		s.by[q.Model]++
		if q.Hour {
			s.by[q.Model] += 1000
		}
	}
	if s.by[q.Model] > s.by[s.Model] && q.Model != s.Model {
		s.Model, s.prefixes, s.Prefix, b.changed = q.Model, nil, 0, true
	}
	if q.Model == s.Model {
		// Its account was refused for this model since (by its own
		// request or another session's): it moves, once.
		if limit, until := b.resting(s.Account, s.Model, now); limit != "" {
			b.move(s, limit, until, nil, q.Actual, now)
		}
		return s.Account
	}
	// A side request on another model: where the bound account rests or
	// has no room for that model, this request alone goes elsewhere.
	_, until := b.resting(s.Account, q.Model, now)
	room, known := b.room(s.Account, q.Model, now)
	if until == 0 && (room || !known) {
		if was := s.aside[q.Model]; was != "" {
			delete(s.aside, q.Model)
			b.tell(Would{Kind: "diverted", Session: s.Session, Agent: s.Agent, Model: q.Model, From: was, To: s.Account,
				Why: fmt.Sprintf("account %s has room for %s again: its requests are with the session's others", s.Account, q.Model), Actual: q.Actual, At: now})
		}
		return s.Account
	}
	to, why := b.place(q.Session, q.Agent, q.Model, now)
	if to == "" || to == s.Account {
		return s.Account
	}
	if s.aside == nil {
		s.aside = map[string]string{}
	}
	if s.aside[q.Model] != to {
		s.aside[q.Model] = to
		b.tell(Would{Kind: "diverted", Session: s.Session, Agent: s.Agent, Model: q.Model, From: s.Account, To: to,
			Why:    fmt.Sprintf("the session is bound to account %s, which has no room for %s; its requests of that model alone go to %s", s.Account, q.Model, why),
			Actual: q.Actual, At: now})
	}
	return to
}

// move puts a binding on another account: its own was refused for the
// session's model, and rests for that limit.
func (b *Bindings) move(s *Bound, limit string, until int64, standing *LimitInfo, actual string, now time.Time) {
	from := s.Account
	to, why := b.place(s.Session, s.Agent, s.Model, now)
	if to == "" || to == from {
		return
	}
	s.Account, s.aside = to, nil
	b.tell(Would{Kind: "moved", Session: s.Session, Agent: s.Agent, Model: s.Model, From: from, To: to,
		Why:   fmt.Sprintf("the API refused account %s for %s (%s), and it rests for that until %s; %s", from, s.Model, strings.TrimPrefix(limit, "own/"), at(until), why),
		Limit: limit, Until: until, Standing: standing, CacheTokens: s.Prefix, Actual: actual, At: now})
}

func (b *Bindings) lapsed(s *Bound, now time.Time) {
	delete(b.byID, s.Session)
	b.tell(Would{Kind: "lapsed", Session: s.Session, Agent: s.Agent, Model: s.Model, From: s.Account, Requests: s.requests,
		Why: fmt.Sprintf("nothing asked since %s: its prompt cache has gone, and it is placed anew at its next message", s.Last.UTC().Format("15:04 UTC")), At: now})
}

// bound keeps the table to its size: the binding longest silent goes.
func (b *Bindings) bound() {
	most := b.Most
	if most <= 0 {
		most = 2000
	}
	for len(b.byID) > most {
		var oldest *Bound
		for _, s := range b.byID {
			if oldest == nil || s.Last.Before(oldest.Last) {
				oldest = s
			}
		}
		delete(b.byID, oldest.Session)
	}
}

// Sweep lets the bindings whose time has passed lapse, and forgets rests
// that are over.
func (b *Bindings) Sweep() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	var gone []*Bound
	for _, s := range b.byID {
		if now.Sub(s.Last) > b.lapse() {
			gone = append(gone, s)
		}
	}
	sort.Slice(gone, func(i, j int) bool { return gone[i].Session < gone[j].Session })
	for _, s := range gone {
		b.lapsed(s, now)
	}
	for _, s := range b.stand {
		for k, u := range s.Rests {
			if u <= now.Unix() {
				delete(s.Rests, k)
			}
		}
	}
}

// Answered is one answer as the bindings are told of it.
type Answered struct {
	Session, Agent, Model string
	// Would is what Ask said of the request, Actual the account it went
	// out on.
	Would, Actual string
	Status        int
	// Info is the standing the answer's headers gave, if Said.
	Info LimitInfo
	Said bool
}

// Answered takes an answer's standing for the account it came from, and,
// when it is the API's refusal for a limit, rests that account for that
// limit until the reset the answer named. A session bound to that account
// whose own model was refused moves now; the others bound there move at
// their next request of a model the account rests for.
func (b *Bindings) Answered(a Answered) {
	if b == nil || a.Actual == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if a.Said {
		b.saw(a.Actual, a.Model, a.Info, now)
	}
	refused, _ := Classify(a.Status, a.Info, a.Said, now)
	if len(refused) == 0 {
		return
	}
	st := b.standing(a.Actual)
	for _, r := range refused {
		k := r.restKey(a.Model)
		if r.Own && a.Model == "" {
			continue
		}
		if r.Until > st.Rests[k] {
			st.Rests[k] = r.Until
			info := a.Info
			b.tell(Would{Kind: "rested", From: a.Actual, Model: a.Model, Limit: k, Until: r.Until, Standing: &info, Agent: a.Agent,
				Why: fmt.Sprintf("the API refused account %s for %s (asked on %s): it takes no session that the limit binds until %s", a.Actual, strings.TrimPrefix(k, "own/"), orNone(a.Model), at(r.Until)), At: now})
		}
	}
	s := b.byID[a.Session]
	if s == nil || s.Account != a.Actual || s.Model != a.Model {
		return
	}
	if limit, until := b.resting(s.Account, s.Model, now); limit != "" {
		info := a.Info
		b.move(s, limit, until, &info, a.Actual, now)
	}
}

// Counted takes what an answer said it used, for the tally and for the
// size of the session's cached prompt.
func (b *Bindings) Counted(session, model, would, actual string, tokens map[string]int64) {
	if b == nil || actual == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	turns := ""
	if s := b.byID[session]; s != nil {
		turns = s.Turns
		s.requests++
		if model == s.Model {
			// Its cached prompt: the most its last few answers read or wrote.
			s.prefixes = append(s.prefixes, tokens["cache_read_input_tokens"]+tokens["cache_creation_input_tokens"])
			if len(s.prefixes) > 4 {
				s.prefixes = s.prefixes[len(s.prefixes)-4:]
			}
			s.Prefix = 0
			for _, p := range s.prefixes {
				s.Prefix = max(s.Prefix, p)
			}
		}
	}
	if would == "" {
		would = Unbound
	}
	k := [3]string{would, turns, actual}
	if b.tally == nil {
		b.tally = map[[3]string]*BoundTally{}
	}
	t := b.tally[k]
	if t == nil {
		t = &BoundTally{Would: would, Turns: turns, Actual: actual, Tokens: map[string]int64{}}
		b.tally[k] = t
	}
	t.Requests++
	for n, v := range tokens {
		if len(t.Tokens) < 32 || t.Tokens[n] != 0 {
			t.Tokens[n] += v
		}
	}
}

// TakeTally gives what went where since the last time it was asked.
func (b *Bindings) TakeTally() []BoundTally {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]BoundTally, 0, len(b.tally))
	for _, t := range b.tally {
		out = append(out, *t)
	}
	b.tally = nil
	sort.Slice(out, func(i, j int) bool {
		x, y := out[i], out[j]
		return x.Would+"\x00"+x.Turns+"\x00"+x.Actual < y.Would+"\x00"+y.Turns+"\x00"+y.Actual
	})
	return out
}

// Table gives the bindings as they are, to be kept, and whether they
// changed since they were last given.
func (b *Bindings) Table() (BindingTable, bool) {
	if b == nil {
		return BindingTable{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	t := BindingTable{At: now, Live: b.Live, Turn: b.turn, Bindings: make([]Bound, 0, len(b.byID))}
	for _, s := range b.byID {
		t.Bindings = append(t.Bindings, Bound{Session: s.Session, Account: s.Account, Agent: s.Agent, Model: s.Model, Turns: s.Turns, Placed: s.Placed, Last: s.Last, Prefix: s.Prefix})
	}
	sort.Slice(t.Bindings, func(i, j int) bool { return t.Bindings[i].Session < t.Bindings[j].Session })
	for n, s := range b.stand {
		for k, u := range s.Rests {
			if u > now.Unix() {
				if t.Rests == nil {
					t.Rests = map[string]map[string]int64{}
				}
				if t.Rests[n] == nil {
					t.Rests[n] = map[string]int64{}
				}
				t.Rests[n][k] = u
			}
		}
	}
	changed := b.changed
	b.changed = false
	return t, changed
}

// Restore takes up the bindings a meter before this kept: the table, and
// what was told since it was kept. Bindings whose time has passed and
// rests that are over are left out.
func (b *Bindings) Restore(t *BindingTable, since []Would) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if b.byID == nil {
		b.byID = map[string]*Bound{}
	}
	rest := func(account, limit string, until int64) {
		if account != "" && limit != "" && until > now.Unix() && until > b.standing(account).Rests[limit] {
			b.standing(account).Rests[limit] = until
		}
	}
	if t != nil {
		b.turn = t.Turn
		for _, s := range t.Bindings {
			if s.Session == "" || s.Account == "" || now.Sub(s.Last) > b.lapse() {
				continue
			}
			c := s
			c.by = map[string]int64{}
			b.byID[s.Session] = &c
		}
		for n, rs := range t.Rests {
			for k, u := range rs {
				rest(n, k, u)
			}
		}
	}
	for _, w := range since {
		switch w.Kind {
		case "placed":
			if now.Sub(w.At) <= b.lapse() && w.To != "" {
				b.byID[w.Session] = &Bound{Session: w.Session, Account: w.To, Agent: w.Agent, Model: w.Model, Turns: w.Turns, Placed: w.At, Last: w.At, by: map[string]int64{}}
				if w.Turns != "" {
					b.turn = w.Turns
				}
			}
		case "moved":
			rest(w.From, w.Limit, w.Until)
			if s := b.byID[w.Session]; s != nil && w.To != "" {
				s.Account = w.To
				if w.At.After(s.Last) {
					s.Last = w.At
				}
			}
		case "lapsed":
			delete(b.byID, w.Session)
		case "rested":
			rest(w.From, w.Limit, w.Until)
		case "held":
			for _, s := range b.byID {
				s.Account = w.To
			}
			if st := b.stand[w.To]; st != nil {
				st.Rests = map[string]int64{}
			}
		}
	}
	b.bound()
}

// Adopt binds the sessions at work when bindings begin to decide to the
// account they are on, each from when it last asked: going live moves no
// session and costs no prompt cache. One bound already is left as it is.
func (b *Bindings) Adopt(sessions map[string]time.Time, account string) {
	if b == nil || account == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if b.byID == nil {
		b.byID = map[string]*Bound{}
	}
	n := int64(0)
	for id, last := range sessions {
		if id == "" || b.byID[id] != nil || now.Sub(last) > b.lapse() {
			continue
		}
		if last.After(now) {
			last = now
		}
		b.byID[id] = &Bound{Session: id, Account: account, Placed: last, Last: last, by: map[string]int64{}}
		n++
	}
	b.bound()
	if n > 0 {
		b.tell(Would{Kind: "adopted", To: account, Requests: n, At: now,
			Why: fmt.Sprintf("%d sessions at work when bindings began to decide are bound to account %s, which they were on: none is moved", n, account)})
	}
}

// Gather puts every binding on one account: a person told the proxy to
// hold it, which is above the bindings. That account's rests are
// forgotten: the next refusal of the API's says if it still rests. A
// session new after this is placed as any is.
func (b *Bindings) Gather(account string) {
	if b == nil || account == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	n := int64(0)
	for _, s := range b.byID {
		if s.Account != account {
			s.Account, s.aside = account, nil
			n++
		}
	}
	if st := b.stand[account]; st != nil {
		st.Rests = map[string]int64{}
	}
	b.tell(Would{Kind: "held", To: account, Requests: n, At: b.now(),
		Why: fmt.Sprintf("the proxy was told to hold account %s: every session bound elsewhere (%d) is on it from its next request", account, n)})
}

// Bound says the account a session is bound to now, if it is.
func (b *Bindings) Bound(session string) (Bound, bool) {
	if b == nil {
		return Bound{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.byID[session]
	if s == nil {
		return Bound{}, false
	}
	return *s, true
}
