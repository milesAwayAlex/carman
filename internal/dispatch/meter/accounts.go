package meter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// AccountPrefix starts the name of a file that holds one account's
// credential, in the directory the model's secret is mounted as:
// account.NAME.
const AccountPrefix = "account."

// TypeModelAccount is recorded when the account whose credential the
// proxy puts on requests changes; its subject is the account's name.
const TypeModelAccount = "model.account"

// Accounts holds the credentials of several accounts for the model and
// chooses which one requests go out on (ADR new-the-proxy-switches-the-
// models-account), by two rules: the account whose week ends soonest
// while it has room; and at the ceiling of that account's five-hour
// window, another until the reset. Never more often than Hold.
type Accounts struct {
	Dir string
	// Manual: no rule runs and no account is read; the account held is
	// the one the dispatcher's log names (Seed), changed only when a
	// person or a session allowed to says so there.
	Manual  bool
	Ceiling float64       // of a five-hour window (default 0.85)
	Full    float64       // of a seven-day window: no room at or above it (default 0.98)
	OwnFull float64       // of a model's own weekly limit: spent at or above it (default 0.97)
	Hold    time.Duration // the least time between switches (default 30m)
	Read    time.Duration // how often an account not held is read (default 1h)
	Every   time.Duration // how often the files and the rules are looked at (default 2s)
	Now     func() time.Time
	Log     *slog.Logger
	// Probe asks the model one small thing with a credential and gives
	// the answer's standing; nil: accounts not held are not read.
	Probe func(ctx context.Context, credential string) (LimitInfo, error)
	// Seen is given each standing read by a probe.
	Seen func(account string, li LimitInfo, at time.Time)
	// Switched is told each switch after it is made.
	Switched func(Switch)
	// Told is told, in the manual mode, each word of a person's on which
	// account the proxy is to hold, with when it was said: the one the
	// meter starts on too, and one that names the account held already.
	// Whoever listens knows which words it has followed.
	Told func(account string, at time.Time)

	ending atomic.Bool // told to end: another meter decides (End)

	mu     sync.Mutex
	creds  map[string]string
	stand  map[string]Stood
	probed map[string]time.Time
	held   string
	since  time.Time
	// own is each account's standing on a model's own weekly limit, by
	// model, as that model's answers gave it; aside is the account a
	// model's requests go out on while the held one's limit for it is
	// spent.
	own    map[string]map[string]Window
	aside  map[string]string
	seeded bool
	// forAgents is the account held for a named agent, by agent, in the
	// manual mode.
	forAgents map[string]string
	refused   string // the account the log last named that the meter has not
	heldAt    time.Time
}

// TypeModelAccountFor is recorded when the requests of one model begin or
// stop going out on another account than the one held; its subject is
// the model.
const TypeModelAccountFor = "model.account.for"

// Stood is one account's standing as last read.
type Stood struct {
	FiveHour Window    `json:"five_hour"`
	SevenDay Window    `json:"seven_day"`
	Status   string    `json:"status,omitempty"`
	At       time.Time `json:"read_at"`
}

// Switch is one change of the account held.
type Switch struct {
	From string `json:"from,omitempty"`
	To   string `json:"to"`
	// Model, when set: only this model's requests go out on To, the
	// others stay on the account held (rule "model").
	Model     string           `json:"model,omitempty"`
	Held      string           `json:"held,omitempty"`
	Rule      string           `json:"rule"` // week, five-hour, model
	Why       string           `json:"why"`
	At        time.Time        `json:"at"`
	By        string           `json:"by"`
	Standings map[string]Stood `json:"standings,omitempty"`
}

func (a *Accounts) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *Accounts) log() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
}

func (a *Accounts) ceiling() float64 {
	if a.Ceiling > 0 {
		return a.Ceiling
	}
	return 0.85
}

func (a *Accounts) full() float64 {
	if a.Full > 0 {
		return a.Full
	}
	return 0.98
}

func (a *Accounts) hold() time.Duration {
	if a.Hold > 0 {
		return a.Hold
	}
	return 30 * time.Minute
}

// Load reads the directory's credentials. It fails when there is none.
// What a file holds is never logged.
func (a *Accounts) Load() error {
	entries, err := os.ReadDir(a.Dir)
	if err != nil {
		return err
	}
	creds := map[string]string{}
	for _, e := range entries {
		name, ok := strings.CutPrefix(e.Name(), AccountPrefix)
		if !ok || name == "" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(a.Dir, e.Name()))
		if err != nil {
			continue
		}
		v := strings.TrimSpace(string(b))
		if v == "" {
			continue
		}
		if !strings.HasPrefix(v, "Bearer ") {
			v = "Bearer " + v
		}
		creds[name] = v
	}
	if len(creds) == 0 {
		return fmt.Errorf("no file %sNAME with a credential in %s", AccountPrefix, a.Dir)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	changed := len(creds) != len(a.creds)
	for n, v := range creds {
		if a.creds[n] != v {
			changed = true
		}
	}
	a.creds = creds
	if changed {
		a.log().Info("the model's accounts are read", "accounts", strings.Join(a.namesLocked(), ","))
	}
	if _, ok := creds[a.held]; !ok {
		a.held = ""
	}
	return nil
}

func (a *Accounts) namesLocked() []string {
	names := make([]string, 0, len(a.creds))
	for n := range a.creds {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Start names the account to begin on, when it is one of those read: the
// one the installation had chosen. The rules take over from there.
func (a *Accounts) Start(name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.creds[name]; ok && a.held == "" {
		a.held = name
	}
}

// StartWith is Start by the credential itself: the account whose
// credential this is.
func (a *Accounts) StartWith(credential string) {
	a.mu.Lock()
	name := ""
	for _, n := range a.namesLocked() {
		if a.creds[n] == credential {
			name = n
		}
	}
	a.mu.Unlock()
	if name != "" {
		a.Start(name)
	}
}

// Use is the account requests go out on now, and its credential.
func (a *Accounts) Use() (string, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.creds) == 0 {
		return "", "", errors.New("no account's credential has been read")
	}
	if a.held == "" {
		a.held = a.namesLocked()[0]
		a.since = time.Time{}
	}
	return a.held, a.creds[a.held], nil
}

// spent says whether an account's own limit for a model is used up now.
// One never read on that model, or whose reset has passed, is not.
func (a *Accounts) spent(account, model string, now time.Time) (Window, bool) {
	w, ok := a.own[account][model]
	if !ok || (w.ResetsAt != 0 && w.ResetsAt <= now.Unix()) {
		return Window{}, false
	}
	return w, w.Status == "rejected" || w.Utilization >= orDefault(a.OwnFull, ownFull)
}

// UseFor is Use for a request of one model. Where the held account's own
// limit for that model is spent and another account has room for it, the
// request goes out on that one; the others stay on the account held.
// Each change of this is told once, not each request.
func (a *Accounts) UseFor(model string) (string, string, error) {
	held, cred, err := a.Use()
	if err != nil || model == "" || a.Manual {
		return held, cred, err
	}
	a.mu.Lock()
	now := a.now()
	to := ""
	w, full := a.spent(held, model, now)
	if full {
		for _, n := range a.namesLocked() {
			s := brought(a.stand[n], now)
			if _, f := a.spent(n, model, now); n != held && !f && s.SevenDay.Utilization < a.full() && s.FiveHour.Utilization < a.ceiling() {
				to = n
				break
			}
		}
	}
	was := a.aside[model]
	if a.aside == nil {
		a.aside = map[string]string{}
	}
	var sw *Switch
	switch {
	case to != "" && to != was:
		a.aside[model] = to
		why := fmt.Sprintf("the limit of %s on account %s is at %s", model, held, percent(w.Utilization))
		if w.Status == "rejected" {
			why = fmt.Sprintf("%s is refused on account %s for its own limit", model, held)
		}
		if w.ResetsAt != 0 {
			why += ", until " + at(w.ResetsAt)
		}
		sw = &Switch{From: held, To: to, Model: model, Held: held, Rule: "model", Why: why + "; account " + to + " has room for it, and the other models stay on " + held}
	case to == "" && was != "":
		delete(a.aside, model)
		why := fmt.Sprintf("account %s has room for %s again", held, model)
		if full {
			why = fmt.Sprintf("no other account has room for %s", model)
		}
		sw = &Switch{From: was, To: held, Model: model, Held: held, Rule: "model", Why: why}
	}
	name := held
	if to != "" {
		name, cred = to, a.creds[to]
	}
	if sw != nil {
		sw.At, sw.By, sw.Standings = now, "proxy", map[string]Stood{}
		for n, s := range a.stand {
			sw.Standings[n] = s
		}
	}
	a.mu.Unlock()
	if sw != nil {
		a.log().Info("the account for one model's requests changed", "model", sw.Model, "from", sw.From, "to", sw.To, "why", sw.Why)
		if a.Switched != nil {
			a.Switched(*sw)
		}
	}
	return name, cred, nil
}

// TypeModelAccountAgents is recorded when an account is held for named
// agents, or released for them; its subject is the account.
const TypeModelAccountAgents = "model.account.agents"

// AgentsChange is a model.account.agents event's data.
type AgentsChange struct {
	Account string   `json:"account,omitempty"`
	Agents  []string `json:"agents"`
	Release bool     `json:"release,omitempty"`
	By      string   `json:"by,omitempty"`
	Why     string   `json:"why,omitempty"`
}

// AgentFor is the account held for an agent among those named: by its own
// name, or by the first part of it (a trial's agents are trial/TRIAL/NAME,
// and "trial" names them all; "trial/TRIAL" one trial's).
func AgentFor(named map[string]string, agent string) (string, bool) {
	for a := agent; a != ""; {
		if account, ok := named[a]; ok {
			return account, true
		}
		i := strings.LastIndexByte(a, '/')
		if i < 0 {
			break
		}
		a = a[:i]
	}
	return "", false
}

// UseForAgent is the account a request of this agent goes out on. In the
// manual mode an account held for the agent by name is the one, whatever
// it answers: a request it refuses is refused, and none goes to another
// account. Everybody else's go out on the account held.
func (a *Accounts) UseForAgent(agent, model string) (string, string, error) {
	if a.Manual {
		a.mu.Lock()
		account, ok := AgentFor(a.forAgents, agent)
		cred := a.creds[account]
		a.mu.Unlock()
		if ok && cred != "" {
			return account, cred, nil
		}
	}
	return a.UseFor(model)
}

// HeldFor is the account held for an agent by name, in the manual mode,
// if one is.
func (a *Accounts) HeldFor(agent string) (string, bool) {
	if a == nil || !a.Manual {
		return "", false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	account, ok := AgentFor(a.forAgents, agent)
	return account, ok && a.creds[account] != ""
}

// HeldAt is when the proxy was last told which account to hold, by the
// word the meter last took.
func (a *Accounts) HeldAt() time.Time {
	if a == nil {
		return time.Time{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.heldAt
}

// CredentialOf is one account's credential, if the meter has it.
func (a *Accounts) CredentialOf(name string) (string, bool) {
	if a == nil {
		return "", false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	cred, ok := a.creds[name]
	return cred, ok && cred != ""
}

// Names are the accounts the meter has a credential for.
func (a *Accounts) Names() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.namesLocked()
}

// Held is the account requests go out on now.
func (a *Accounts) Held() string {
	name, _, _ := a.Use()
	return name
}

// Saw takes an account's standing from an answer's headers.
func (a *Accounts) Saw(account string, li LimitInfo) { a.SawFor(account, "", li) }

// ownFull is the share of a model's own weekly limit at which its
// requests go out on another account.
const ownFull = 0.97

// SawFor is Saw for an answer to a request of one model: it also takes
// that model's own weekly limit on the account, if the answer names one.
func (a *Accounts) SawFor(account, model string, li LimitInfo) {
	if a == nil || account == "" {
		return
	}
	if model != "" {
		a.mu.Lock()
		for n, w := range li.Windows {
			if !strings.HasPrefix(n, "seven_day_") || n == "seven_day_overage_included" {
				continue
			}
			if li.Status == "rejected" && li.RateLimitType == n {
				w.Status = "rejected"
				if w.ResetsAt == 0 {
					w.ResetsAt = li.ResetsAt
				}
			}
			if a.own == nil {
				a.own = map[string]map[string]Window{}
			}
			if a.own[account] == nil {
				a.own[account] = map[string]Window{}
			}
			a.own[account][model] = w
		}
		// Refused for a limit that is neither shared window: the model's
		// own, whatever the answer calls it.
		if t := li.RateLimitType; li.Status == "rejected" && t != "" && t != "five_hour" && t != "seven_day" {
			if a.own == nil {
				a.own = map[string]map[string]Window{}
			}
			if a.own[account] == nil {
				a.own[account] = map[string]Window{}
			}
			w := a.own[account][model]
			w.Status = "rejected"
			if w.ResetsAt == 0 {
				w.ResetsAt, w.Utilization = li.ResetsAt, 1
			}
			a.own[account][model] = w
		}
		a.mu.Unlock()
	}
	five, ok5 := li.Windows["five_hour"]
	week, ok7 := li.Windows["seven_day"]
	if !ok5 && !ok7 {
		return
	}
	a.mu.Lock()
	s := a.stand[account]
	if a.stand == nil {
		a.stand = map[string]Stood{}
	}
	if ok5 {
		s.FiveHour = five
	}
	if ok7 {
		s.SevenDay = week
	}
	s.Status, s.At = li.Status, a.now()
	a.stand[account] = s
	a.mu.Unlock()
	a.Decide()
}

// brought is a standing at now: a window whose reset has passed is empty.
func brought(s Stood, now time.Time) Stood {
	if s.FiveHour.ResetsAt != 0 && s.FiveHour.ResetsAt <= now.Unix() {
		s.FiveHour = Window{}
	}
	for s.SevenDay.ResetsAt != 0 && s.SevenDay.ResetsAt <= now.Unix() {
		s.SevenDay = Window{ResetsAt: s.SevenDay.ResetsAt + 7*24*3600}
	}
	return s
}

func at(sec int64) string { return time.Unix(sec, 0).UTC().Format("Mon 15:04 UTC") }

func percent(u float64) string { return fmt.Sprintf("%.0f%%", u*100) }

// choose is the two rules: which account to hold, by which, and why. An
// account never read is taken to have room: the first answer on it says.
func (a *Accounts) choose(now time.Time) (string, string, string) {
	names := a.namesLocked()
	st := map[string]Stood{}
	for _, n := range names {
		st[n] = brought(a.stand[n], now)
	}
	room := func(n string) bool { return st[n].SevenDay.Utilization < a.full() }
	open := func(n string) bool { return st[n].FiveHour.Utilization < a.ceiling() }
	// The soonest weekly reset first; an account whose week is not known
	// last; then by name.
	sooner := func(x, y string) bool {
		rx, ry := st[x].SevenDay.ResetsAt, st[y].SevenDay.ResetsAt
		if (rx == 0) != (ry == 0) {
			return rx != 0
		}
		// A reset read twice differs by a little; within half an hour
		// they are the same, and the name says.
		if d := rx - ry; d > 1800 || d < -1800 {
			return rx < ry
		}
		return x < y
	}
	// The rules are for accounts whose standing is known. One never read
	// is no reason to leave an account that answers: it is tried only when
	// the account held is known to have no room, and no known one has.
	known := func(n string) bool { return !a.stand[n].At.IsZero() }
	var roomy, unknown []string
	for _, n := range names {
		switch {
		case !known(n):
			unknown = append(unknown, n)
		case room(n):
			roomy = append(roomy, n)
		}
	}
	sort.Slice(roomy, func(i, j int) bool { return sooner(roomy[i], roomy[j]) })
	if len(roomy) > 0 {
		first := roomy[0]
		if open(first) {
			w := st[first].SevenDay
			return first, "week", fmt.Sprintf("the week of account %s ends soonest (%s) and has room (at %s)", first, at(w.ResetsAt), percent(w.Utilization))
		}
		for _, n := range roomy[1:] {
			if open(n) {
				f := st[first].FiveHour
				return n, "five-hour", fmt.Sprintf("the five-hour window of account %s is at %s, until %s; account %s has room meanwhile", first, percent(f.Utilization), at(f.ResetsAt), n)
			}
		}
	}
	if h := a.held; h != "" && known(h) && (!room(h) || !open(h)) {
		for _, n := range unknown {
			if n != h {
				return n, "unknown", fmt.Sprintf("account %s has no room now (five-hour at %s, its week at %s) and no account known to have room; the standing of account %s is not known, and it is tried", h, percent(st[h].FiveHour.Utilization), percent(st[h].SevenDay.Utilization), n)
			}
		}
	}
	return a.held, "", ""
}

// Logged is what the dispatcher's log holds of the accounts: which one
// the proxy held last, and each one's standing as last read.
type Logged struct {
	Held string `json:"held,omitempty"`
	// HeldAt is when the proxy was last told which account to hold.
	HeldAt time.Time `json:"held_at,omitzero"`
	// Placing is the account a new session is placed on, where the meter
	// binds sessions to accounts and that decides, as the meter last
	// said: what the queue's holds judge in place of the account held.
	Placing string `json:"placing,omitempty"`
	// PlacingOf names the models whose new session is placed elsewhere
	// than Placing, and where: an account's limit for the model alone is
	// spent or resting there.
	PlacingOf map[string]string `json:"placing_of,omitempty"`
	// Placeable is every account a new session may be placed on, as the
	// meter last said, and PlaceableOf the models whose list differs: the
	// queue admits an item while one of them has room (ADR 0108).
	Placeable   []string            `json:"placeable,omitempty"`
	PlaceableOf map[string][]string `json:"placeable_of,omitempty"`
	// PlaceableNone names the models no account has room for by the
	// bindings' rule ("" for a session of any model): their list is the
	// account the bindings fall back to, and the queue holds their items.
	PlaceableNone []string `json:"placeable_none,omitempty"`
	// Compactable are the sessions whose harness can be asked to compact
	// (one with a window in a standing agent's pod), and Compact what
	// became of the compaction of each session the meter said it keeps to
	// be compacted: done, cannot or told (ADR 0088).
	Compactable []string          `json:"compactable,omitempty"`
	Compact     map[string]string `json:"compact,omitempty"`
	// Proof is the proof the log names as armed now, if one is (proof.go).
	Proof *Proof `json:"proof,omitempty"`
	// For is the account held for named agents, by agent, beside the one
	// held for everybody (the manual mode).
	For      map[string]string        `json:"for,omitempty"`
	Accounts map[string]LoggedAccount `json:"accounts"`
}

// PlaceableFor is every account a new session of a model may be placed
// on, from what the meter said: to and placingOf where it goes, may and
// mayOf where it may. A meter that named only where it goes gives that
// account alone. The dispatcher's server and the queue both judge by this.
func PlaceableFor(model, to string, placingOf map[string]string, may []string, mayOf map[string][]string) []string {
	if model != "" && placingOf[model] != "" {
		to = placingOf[model]
	}
	if to == "" {
		return nil
	}
	if l, ok := mayOf[model]; ok && model != "" && len(l) > 0 {
		return slices.Clone(l)
	}
	if len(may) == 0 || (model != "" && placingOf[model] != "") {
		return []string{to}
	}
	return slices.Clone(may)
}

// NoRoomFor says the meter said no account has room for a new session of
// a model by the bindings' rule: of the model, where it is named or has a
// list of its own, and otherwise of a session of any model.
func NoRoomFor(model string, mayOf map[string][]string, none []string) bool {
	if model != "" && slices.Contains(none, model) {
		return true
	}
	if _, own := mayOf[model]; own && model != "" {
		return false
	}
	return slices.Contains(none, "")
}

// LoggedAccount is one account's standing by the log.
type LoggedAccount struct {
	Stood
	// Own is each model's own weekly limit on the account, by model, and
	// OwnAt when each was read: the usage reading reads some models less
	// often than the week (Stood.At).
	Own   map[string]Window    `json:"own,omitempty"`
	OwnAt map[string]time.Time `json:"own_at,omitempty"`
	// NoFiveHour says the account's latest readings carry no five-hour
	// window: it is bound by its week alone.
	NoFiveHour bool `json:"no_five_hour,omitempty"`
}

// Seed takes the standings the log holds, where they are newer than what
// the meter read itself, and, before any request, the account the proxy
// held last. A meter that starts knows by this what the one before it
// knew; an account it cannot read is known as the log has it.
func (a *Accounts) Seed(l Logged) {
	if a.Manual {
		// The log's word is the order: the account it names is held, if
		// the meter has its credential.
		a.mu.Lock()
		_, ok := a.creds[l.Held]
		was := a.held
		if ok && l.Held != a.held {
			a.held, a.since = l.Held, a.now()
		}
		// A word newer than the last the meter took, the same account or
		// another: whoever listens is told.
		told := ok && l.HeldAt.After(a.heldAt)
		if told {
			a.heldAt = l.HeldAt
		}
		a.seeded = true
		// The accounts held for named agents, as the log has them now:
		// only those the meter has a credential for.
		forAgents, changed := map[string]string{}, false
		for agent, account := range l.For {
			if _, has := a.creds[account]; has {
				forAgents[agent] = account
			}
		}
		if len(forAgents) != len(a.forAgents) {
			changed = true
		}
		for agent, account := range forAgents {
			if a.forAgents[agent] != account {
				changed = true
			}
		}
		a.forAgents = forAgents
		a.mu.Unlock()
		if changed {
			a.log().Info("the accounts held for named agents changed", "for", fmt.Sprint(forAgents))
		}
		switch {
		case ok && l.Held != was:
			a.log().Info("the model's account at the proxy changed", "from", was, "to", l.Held, "rule", "told", "why", "the dispatcher's log names it as held")
		case !ok && l.Held != "" && l.Held != a.refused:
			a.log().Warn("the dispatcher's log names an account the meter has no credential for; holding the one it held", "named", l.Held, "held", was)
		}
		if !ok {
			a.refused = l.Held
		}
		if told && a.Told != nil {
			a.Told(l.Held, l.HeldAt)
		}
		return
	}
	a.mu.Lock()
	if a.stand == nil {
		a.stand = map[string]Stood{}
	}
	if _, ok := a.creds[l.Held]; ok && !a.seeded {
		a.held = l.Held
	}
	a.seeded = true
	for n, s := range l.Accounts {
		if _, ok := a.creds[n]; !ok || s.At.IsZero() || !s.At.After(a.stand[n].At) {
			continue
		}
		a.stand[n] = s.Stood
		for m, w := range s.Own {
			if a.own == nil {
				a.own = map[string]map[string]Window{}
			}
			if a.own[n] == nil {
				a.own[n] = map[string]Window{}
			}
			if a.own[n][m].Status != "rejected" {
				a.own[n][m] = w
			}
		}
	}
	a.mu.Unlock()
	a.Decide()
}

// Decide applies the rules now and switches if they say so and the last
// switch is long enough ago. It says whether it switched.
func (a *Accounts) Decide() bool {
	if a.Manual || a.ending.Load() {
		return false
	}
	a.mu.Lock()
	now := a.now()
	if len(a.creds) < 2 {
		a.mu.Unlock()
		return false
	}
	want, rule, why := a.choose(now)
	if want == "" || want == a.held || (a.held != "" && !a.since.IsZero() && now.Sub(a.since) < a.hold()) {
		a.mu.Unlock()
		return false
	}
	sw := Switch{From: a.held, To: want, Rule: rule, Why: why, At: now, By: "proxy", Standings: map[string]Stood{}}
	for n, s := range a.stand {
		sw.Standings[n] = s
	}
	a.held, a.since = want, now
	a.mu.Unlock()
	// Never the credential: names and standings only.
	a.log().Info("the model's account at the proxy changed", "from", sw.From, "to", sw.To, "rule", sw.Rule, "why", sw.Why)
	if a.Switched != nil {
		a.Switched(sw)
	}
	return true
}

// End says the meter is told to end (ADR 0178): the meter after
// it decides which account is held and reads the others from here. This
// one goes on answering what is under way, on the account it holds, or the
// one the log names where it is told (Manual).
func (a *Accounts) End() { a.ending.Store(true) }

// Ending says whether it was.
func (a *Accounts) Ending() bool { return a.ending.Load() }

// due are the accounts to read now: every one not yet read, and those
// not held whose reading is older than Read.
func (a *Accounts) due(now time.Time) map[string]string {
	every := a.Read
	if every <= 0 {
		every = time.Hour
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	out := map[string]string{}
	for n, cred := range a.creds {
		s, read := a.stand[n]
		if last, ok := a.probed[n]; ok && now.Sub(last) < every {
			continue
		}
		if !read || (n != a.held && now.Sub(s.At) >= every) {
			out[n] = cred
		}
	}
	return out
}

// ReadDue reads the accounts that are due, one request each.
func (a *Accounts) ReadDue(ctx context.Context) {
	if a.Probe == nil || a.Manual || a.ending.Load() {
		return
	}
	now := a.now()
	for n, cred := range a.due(now) {
		a.mu.Lock()
		if a.probed == nil {
			a.probed = map[string]time.Time{}
		}
		a.probed[n] = now
		a.mu.Unlock()
		li, err := a.Probe(ctx, cred)
		if err != nil {
			a.log().Warn("an account's standing could not be read", "account", n, "error", err)
			continue
		}
		a.Saw(n, li)
		if a.Seen != nil {
			a.Seen(n, li, a.now())
		}
	}
}

// Run reads the files again as the cluster changes them, reads the
// accounts not held when they are due, and applies the rules, until ctx
// ends.
func (a *Accounts) Run(ctx context.Context) {
	every := a.Every
	if every <= 0 {
		every = 2 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := a.Load(); err != nil {
			a.log().Warn("the model's accounts cannot be read; keeping those in use", "error", err)
		}
		a.ReadDue(ctx)
		a.Decide()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
