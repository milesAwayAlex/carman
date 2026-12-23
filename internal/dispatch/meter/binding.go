package meter

import (
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Sessions bound to accounts (ADR 0088). In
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
	// bindings began to decide were bound to To, the account they were on),
	// full (a reading showed From's week, or Model's own weekly limit, at
	// or past its line: Line).
	Kind string `json:"kind"`
	// Live says it was done, not only worked out.
	Live bool `json:"live,omitempty"`
	// Meter is the meter that says it: two run while one hands over to the
	// next (ADR 0178).
	Meter   string `json:"meter,omitempty"`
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
	// Of a placement: the rule that placed it, and where the shadow rule
	// (Bindings.Shadow) would have placed it, and why.
	Rule      string `json:"rule,omitempty"`
	OtherRule string `json:"other_rule,omitempty"`
	OtherTo   string `json:"other_to,omitempty"`
	OtherWhy  string `json:"other_why,omitempty"`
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
	Requests int64 `json:"requests,omitempty"`
	// Of a rest, and of a move from it: the account was not refused but
	// answered past its limit, on extra usage.
	Over bool `json:"over,omitempty"`
	// Of such a rest: what new sessions do about extra usage when every
	// account rests, avoid or use (Bindings.UseExtra).
	Extra string `json:"extra_usage,omitempty"`
	// Line says it is not for a refusal nor for an answer past a limit: a
	// reading showed the account's week, or the model's own weekly limit,
	// at or past its line (Bindings.Full, OwnFull), and its sessions leave
	// it (Bindings.LeaveFull). Of an account (kind full), of a session
	// that leaves it (leaving, moved) and of one that stays.
	Line bool `json:"line,omitempty"`
	// Of a move after a stay to be compacted: that it compacted first, or
	// why it did not. Of a stay to be compacted (leaving): until when the
	// session's harness is to be asked, after which its prompt may be in
	// no cache and a compaction would pay for all of it.
	Compacted string     `json:"compacted,omitempty"`
	AskBy     *time.Time `json:"ask_by,omitempty"`
	// Of a move after such a stay: how many of the session's answers were
	// passed on to it with the account's rejected standing made allowed.
	Withheld int `json:"withheld,omitempty"`
	// Of a rest: what found it (the session whose request was refused, or
	// a reading of the account by name: Reading, by Agent's job), and how
	// many sessions were bound to the account then, of those the limit
	// binds (of an account at its line too). Nil where a meter did not count.
	AskedBy string `json:"asked_by,omitempty"`
	Reading bool   `json:"reading,omitempty"`
	Bound   *int   `json:"bound,omitempty"`
	// Of a rest, and of an account at its line: whether no account has
	// room for a new session of Model then, by the bindings' rule (nil
	// where a meter did not judge), the accounts that have (Room), and
	// with none, which has room again first and when (RoomOn, RoomAt; 0
	// where not known). NoRoomSince is when an earlier rest or line found
	// none, none having had room since.
	NoRoom      *bool      `json:"no_room,omitempty"`
	Room        []string   `json:"room,omitempty"`
	RoomOn      string     `json:"room_on,omitempty"`
	RoomAt      int64      `json:"room_at,omitempty"`
	NoRoomSince *time.Time `json:"no_room_since,omitempty"`
	// Of a hold: when the proxy was told, which is before it was followed.
	Said *time.Time `json:"said,omitempty"`
	At   time.Time  `json:"at"`
}

// BoundStanding is one account as the bindings know it.
type BoundStanding struct {
	Stood
	// FiveHourWindow says the account's latest answer carried a five-hour
	// window: learned, not configured.
	FiveHourWindow bool `json:"five_hour_window"`
	// Own is each model's own limit on the account, as that model's
	// answers gave it. OwnAt is when each model's own limit was last read
	// (an answer of that model, or the log's reading of it), whether or
	// not it showed one: not the account's read time, which any model's
	// answer brings up.
	Own   map[string]Window    `json:"own,omitempty"`
	OwnAt map[string]time.Time `json:"own_at,omitempty"`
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
	prompts  []int64           // the same with what was not cached
	before   time.Time         // when it asked last before this request
	leftOver string            // the account it moved off because that one is past a limit and answered
	aside    map[string]string // a model's requests sent elsewhere, by model
	// trying says the session was placed on an account that rests, to
	// find out whether it still does: it stays until that account answers.
	trying bool
	// Leaving is set while the session stays on an account that is past
	// a limit, to be compacted before it moves; Asked is, by account and
	// limit (limitOf), the rest (its end) for which it was asked to
	// compact: once for each. Another account's limit is another, whatever
	// its reset.
	Leaving *Leaving         `json:"leaving,omitempty"`
	Asked   map[string]int64 `json:"asked_to_compact,omitempty"`
	// stayed is, by account and limit, the reset for which it was told
	// that it stays on an account at its line, no other having room: once
	// for each.
	stayed map[string]int64
}

// limitOf is what a session's Asked and stayed are kept under: an
// account's limit ("ACCOUNT LIMIT"). A table kept before they were by
// account has the limit alone, of the account the session is bound to.
func limitOf(account, limit string) string {
	return account + " " + limit
}

// copy is a stay of its own: what is given out to be kept is not the
// meter's to go on writing.
func (l *Leaving) copy() *Leaving {
	if l == nil {
		return nil
	}
	c := *l
	return &c
}

// Leaving is a session that stays on an account past a limit until its
// harness has compacted, or a bound is reached.
type Leaving struct {
	Limit    string    `json:"limit"`
	Until    int64     `json:"until"`
	Since    time.Time `json:"since"`
	Requests int       `json:"requests"` // sent on since, each paid for apart from the plan
	Prefix   int64     `json:"prefix"`   // its prompt then, in tokens
	// Next says it moves at its next request as it is, unless it has
	// compacted before: a person is at its window and was told. Done
	// says its harness has compacted.
	Next bool `json:"next,omitempty"`
	Done bool `json:"done,omitempty"`
	// AskBy is until when its prompt is surely cached on the account: a
	// compaction asked for later would pay for the whole of it as input.
	AskBy time.Time `json:"ask_by"`
	// Withheld is how many of its answers were passed on with the
	// account's rejected standing made allowed (withhold.go).
	Withheld int `json:"withheld,omitempty"`
	// Compactions is how many requests that said they were the
	// compaction went out on the account, and DoneAt when the first of
	// them was answered.
	Compactions int       `json:"compactions,omitempty"`
	DoneAt      time.Time `json:"done_at,omitzero"`
	// Line says it leaves an account at its line, not one past a limit.
	Line bool `json:"line,omitempty"`
}

// A request that says it is the session's compaction is kept on the
// account it leaves, whatever bound of requests has run out. That is the
// caller's own word, and each such request is paid for apart from the
// plan: so many for a stay and no more (the harness makes one, and was
// seen to make a second at once after the first was answered), within the
// stay's time, and after one has been answered only for a moment longer.
const (
	mostCompactions   = 4
	compactionsFollow = 30 * time.Second
)

// BindingTable is the bindings as kept between two meters.
type BindingTable struct {
	At time.Time `json:"at"`
	// Meter is the meter whose table it is.
	Meter string `json:"meter,omitempty"`
	// Live says the bindings decided where requests went: a table kept in
	// shadow says only where sessions would have been.
	Live     bool                        `json:"live,omitempty"`
	Bindings []Bound                     `json:"bindings"`
	Rests    map[string]map[string]int64 `json:"rests,omitempty"`
	// Over are the rests an account answers through, on extra usage.
	Over map[string]map[string]bool `json:"over,omitempty"`
	// Lines are the limits told to be at their line, by account, each
	// with the reset it was told for: told once.
	Lines map[string]map[string]int64 `json:"lines,omitempty"`
	// NoRoom is, by model, since when no account has had room for it.
	NoRoom map[string]NoRoom `json:"no_room,omitempty"`
	Turn   string            `json:"turn,omitempty"`
	// Held is when the proxy was told the latest word on which account to
	// hold that these bindings followed: the meter that takes the table up
	// follows a later one, and no other. Not the table's own time: a meter
	// keeps its last table after a word it has not heard yet.
	Held time.Time `json:"held"`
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
	// Rule is the learned order a new session's accounts are tried in
	// (ADR 0109): RuleFiveHourFirst when empty, or
	// RuleSoonestReset. Shadow, when set, is the other rule, worked out at
	// each placement and recorded beside it, deciding nothing.
	Rule, Shadow string
	// UseExtra says what a new session does when every account rests and
	// one of them is past its limit and answered all the same, on extra
	// usage, which is paid for apart from the plan. False (avoid): it goes
	// to one the API refuses, and waits, so that nothing new is paid for.
	// True (use): it goes to the one that answers. Either way a session
	// bound to such an account, with nowhere else to go, stays there.
	UseExtra bool
	// Compact: a session with a large prompt, bound to an account that
	// is past a limit and answered on extra usage, is not moved at once.
	// It stays, its harness is asked to compact (by whoever listens to
	// what is told: kind leaving), and it moves when that is done, so
	// that the other account writes a small prompt. New sessions are
	// placed as with avoid. CompactOver is the prompt, in tokens, above
	// which a session is large (200000 when zero); CompactWithin how many
	// requests, and CompactWait how long, it may go on past the limit
	// before it moves as it is (12 and ten minutes when zero): each such
	// request is paid for apart from the plan. CanCompact says whether a
	// session's harness can be asked at all: one with a window in a
	// standing agent's pod (none when nil).
	Compact       bool
	CompactOver   int64
	CompactWithin int
	CompactWait   time.Duration
	CanCompact    func(session, agent string) bool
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
	// LeaveFull: an account whose week is at Full or past it, by a
	// reading, is used up for the sessions bound to it as well, and a
	// model's own weekly limit at OwnFull for that model's: they leave it
	// before the API refuses it, as they leave one past a limit and
	// answered on extra usage (with Compact a large one is compacted
	// first), but only for an account with room by its reading. With none,
	// they stay, and it is told once. The account is told once (kind
	// full) for each reset. A session of an agent held to an account by
	// name (HeldFor) stays; so does one whose only way out is an account
	// read longer ago than Fresh (2h when zero): its room then is not
	// known.
	LeaveFull bool
	Fresh     time.Duration
	// HeldFor says whether an account is held for an agent by name now:
	// the proxy's own word (Accounts.HeldFor). Nil: none is.
	HeldFor func(agent string) bool
	Now     func() time.Time
	Log     *slog.Logger
	// Live says the bindings decide: whoever asks sends the request out on
	// the account Ask names. Otherwise they are a shadow.
	Live bool
	// Told is given each thing done (live) or that would have been done.
	Told func(Would)

	// Wait says the bindings are not to decide until what a meter before
	// this kept is taken up (Restore or Adopt): until then every request
	// goes as held, and nothing is placed that the table would place
	// otherwise.
	Wait bool
	// TryAfter is how long an account has rested, and how long since it
	// was last tried, before a new session's first message is sent to it
	// to find out whether it still rests (an hour when zero; live only,
	// and only a message that can be sent again elsewhere).
	TryAfter time.Duration

	mu   sync.Mutex
	byID map[string]*Bound
	// whose is the agent each session id was bound for, kept past its
	// binding's lapse (oldest first in whoseOrder, to a bound): an id is
	// that agent's alone. Not in the table: a meter that starts again
	// knows it of the bindings it takes up and the placements since.
	whose      map[string]string
	whoseOrder []string
	stand      map[string]*BoundStanding
	turn       string
	tally      map[[3]string]*BoundTally
	changed    bool
	// touched says a session asked since the table was last given; keptAt
	// when it was. taken says what was kept has been taken up.
	touched bool
	keptAt  time.Time
	taken   bool
	// since is when each rest began, and tried when a resting account was
	// last tried, by account and limit.
	since, tried map[string]map[string]time.Time
	// over says an account's rest for a limit is one it answers through:
	// past the limit, on extra usage.
	over map[string]map[string]bool
	// lines is, by account and limit, the reset for which the limit was
	// told to be at its line.
	lines map[string]map[string]int64
	// noRoom is, by model ("" for any), since when no account has had
	// room for a new session of it.
	noRoom map[string]NoRoom
	// heldSeen is the latest word on which account to hold that the
	// bindings have followed; pending one told before they were taken up.
	heldSeen    time.Time
	heldTo      string // the account it named, where these bindings heard it
	pendingHold string
	pendingAt   time.Time
}

// The learned orders of the accounts a new session is placed on.
const (
	// RuleFiveHourFirst: accounts whose answers carry a five-hour window
	// before those whose do not, then the week that ends soonest (ADR 0088).
	RuleFiveHourFirst = "five-hour-first"
	// RuleSoonestReset: the account whose room for the session's model
	// expires soonest, the more room first among those expiring within an
	// hour of the first of them (ADR 0109).
	RuleSoonestReset = "soonest-reset"
)

// sameDeadline is how close two resets are to be taken for the same one:
// a reading's reset moves a little between answers, and two accounts
// whose room expires within an hour lose about as much either way.
const sameDeadline = int64(time.Hour / time.Second)

// sameReset says whether two resets of a limit are the same one: within
// sameDeadline of each other, or both not known.
func sameReset(a, b int64) bool {
	if a == 0 || b == 0 {
		return a == b
	}
	return a-b < sameDeadline && b-a < sameDeadline
}

// most is how many models' own limits are kept for an account, and how
// many models' requests sent elsewhere for a session: the names are the
// caller's to choose.
const mostModels = 64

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
	// Named says the answer named the reset: otherwise Until is a little
	// from now.
	Named bool `json:"named,omitempty"`
	// Over says the request was answered all the same: the account is
	// past the limit and goes on, on extra usage that is paid for apart
	// from the plan.
	Over bool `json:"over,omitempty"`
}

// noReset is how long an account rests for a limit whose refusal named no
// reset.
const noReset = 5 * time.Minute

// Classify says whether an answer is the API's refusal of the account for
// a limit of the plan's, for which limits, and otherwise why not. Only a
// 429 whose own status is rejected and whose headers show a window
// rejected is one: the account's five-hour or seven-day window, or
// another, which is the asked model's own. Not one: any other status; a
// 429 that says nothing of the account's standing (the harness's own
// quota check is answered so while real requests pass); one whose own
// status is allowed, whatever a window says (a limit by the minute, an
// account going on in overage); and one refused for something that is no
// window of the answer (overage alone).
func Classify(status int, li LimitInfo, said bool, now time.Time) ([]Refused, string) {
	// An answer (2xx) whose own status is rejected: the account is past a
	// limit of the plan's and the API answered on extra usage. Seen
	// 2026-12-03: an account at 100% of its five-hour window went on
	// answering for twenty minutes, every answer saying rejected.
	over := status/100 == 2 && said && li.Status == "rejected"
	switch {
	case over:
	case status != http.StatusTooManyRequests:
		return nil, fmt.Sprintf("status %d is not a refusal for a limit", status)
	case !said:
		return nil, "a 429 that says nothing of the account's standing"
	case li.Status != "" && li.Status != "rejected":
		return nil, fmt.Sprintf("a 429 whose own status is %q: a limit by the minute, not of the plan's windows", li.Status)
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
		named := until > now.Unix()
		if !named && over {
			// Answered, and the window it was past is over (an answer
			// given just before the reset arrives after it): nothing rests.
			continue
		}
		if !named {
			until = now.Add(noReset).Unix()
		}
		out = append(out, Refused{Limit: n, Own: n != "five_hour" && n != "seven_day", Until: until, Named: named, Over: over})
	}
	if len(out) == 0 {
		return nil, "answered past a limit whose reset has passed: the window is new"
	}
	return out, ""
}

// Shows says what an answer's standing shows of a limit an account rests
// for (five_hour, seven_day, or own/MODEL), the answer being to a request
// of model: whether it says anything of that limit, and if so whether the
// limit is allowed. A shared window that an answer with the other one no
// longer carries is gone, which is allowed; a model's own limit is said
// only by that model's answers, and is whatever window they carry beside
// the shared ones.
func Shows(li LimitInfo, limit, model string) (allowed, says bool) {
	_, five := li.Windows["five_hour"]
	_, week := li.Windows["seven_day"]
	if !five && !week {
		return false, false
	}
	if own, ok := strings.CutPrefix(limit, "own/"); ok {
		if model == "" || model != own {
			return false, false
		}
		for n, w := range li.Windows {
			if n != "five_hour" && n != "seven_day" && (w.Status == "rejected" || w.Utilization >= 1) {
				return false, true
			}
		}
		return true, true
	}
	w, ok := li.Windows[limit]
	if !ok {
		return true, true
	}
	return w.Status != "rejected" && w.Utilization < 1, true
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
	if s.OwnAt == nil {
		s.OwnAt = map[string]time.Time{}
	}
	return s
}

// Seed takes what the dispatcher's log holds of the accounts, where it is
// newer than what the meter read itself: an account that requests do not
// go out on is known by this. A reading newer than a rest's beginning that
// shows the limit with room again ends the rest.
func (b *Bindings) Seed(l Logged) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	for n, a := range l.Accounts {
		s := b.standing(n)
		// A model's own limit whose reading the log dates is taken where it
		// is newer than the meter's own of that model, whatever the week.
		for m, w := range a.Own {
			t, dated := a.OwnAt[m]
			if !dated || !t.After(s.OwnAt[m]) {
				continue
			}
			if _, known := s.Own[m]; !known && len(s.Own) >= mostModels {
				continue
			}
			if s.Own[m].Status != "rejected" {
				s.Own[m], s.OwnAt[m] = w, t
			}
		}
		if a.At.IsZero() || !a.At.After(s.At) {
			continue
		}
		s.Stood, s.FiveHourWindow = a.Stood, !a.NoFiveHour
		for m, w := range a.Own {
			if _, dated := a.OwnAt[m]; dated {
				continue
			}
			if _, known := s.Own[m]; !known && len(s.Own) >= mostModels {
				continue
			}
			if s.Own[m].Status != "rejected" {
				s.Own[m] = w // when it was read is not known: not as fresh
			}
		}
		// What the reading shows, as an answer's standing would.
		li := LimitInfo{Windows: map[string]Window{"seven_day": a.SevenDay}}
		if !a.NoFiveHour {
			li.Windows["five_hour"] = a.FiveHour
		}
		for k := range s.Rests {
			if !a.At.After(b.since[n][k]) {
				continue
			}
			shown := li
			if m, own := strings.CutPrefix(k, "own/"); own {
				w, read := a.Own[m]
				if !read {
					continue
				}
				shown = LimitInfo{Windows: map[string]Window{"seven_day": a.SevenDay, "own": w}}
			}
			if allowed, says := Shows(shown, k, strings.TrimPrefix(k, "own/")); says && allowed {
				b.wake(n, k, "a reading of the account newer than the refusal shows it with room", now)
			}
		}
	}
	// An account at its line, by a reading of the log's or an answer's:
	// its sessions leave it (LeaveFull), those that stayed when no other
	// had room as soon as one has.
	names := make([]string, 0, len(b.stand))
	for n := range b.stand {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		b.leaveLines(n, now)
	}
}

// wake ends an account's rest for a limit before its time: the account
// itself shows the limit allowed again.
func (b *Bindings) wake(account, limit, why string, now time.Time) {
	s := b.stand[account]
	if s == nil || s.Rests[limit] <= now.Unix() {
		return
	}
	until := s.Rests[limit]
	delete(s.Rests, limit)
	delete(b.since[account], limit)
	delete(b.over[account], limit)
	b.tell(Would{Kind: "woke", From: account, Limit: limit, Until: until, At: now,
		Why: fmt.Sprintf("account %s rested for %s until %s; %s: it rests no more", account, strings.TrimPrefix(limit, "own/"), at(until), why)})
}

// saw takes an account's standing from an answer to a request of model.
// An answer that shows a limit the account rests for allowed again ends
// that rest: the reset a refusal named is not the last word (seen
// 2026-12-01: a limit refused until three days later was allowed again
// eight minutes on, its owner having reset it). Only an answer to a request
// sent after the rest began: one that was under way when the refusal came
// was let in before the limit, and arrives after it showing the limit
// allowed still (a long prompt's first byte takes seconds, a refusal none).
func (b *Bindings) saw(account, model string, li LimitInfo, sent, now time.Time) {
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
	for k := range s.Rests {
		if !sent.After(b.since[account][k]) {
			continue
		}
		if allowed, says := Shows(li, k, model); says && allowed {
			b.wake(account, k, "its own answer shows the limit allowed again", now)
		}
	}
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
	switch _, known := s.Own[model]; {
	case !has:
		delete(s.Own, model)
	case known || len(s.Own) < mostModels:
		s.Own[model] = own
	}
	if _, known := s.OwnAt[model]; known || len(s.OwnAt) < mostModels {
		s.OwnAt[model] = now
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

// lineOf is the limit of an account a session of a model is at its line
// for, by the account's last reading, and when it resets: the week at
// Full or past it, or else the model's own weekly limit at OwnFull or
// past it (or refused). Nothing for an account never read, nor for a
// limit the account rests for already (refused, or answered past it):
// that is a rest, told and left as one.
func (b *Bindings) lineOf(account, model string, now time.Time) (string, int64) {
	s := b.stand[account]
	if s == nil || s.At.IsZero() {
		return "", 0
	}
	if week := brought(s.Stood, now).SevenDay; week.Utilization >= orDefault(b.Full, 0.98) && s.Rests["seven_day"] <= now.Unix() {
		return "seven_day", week.ResetsAt
	}
	if w, ok := s.Own[model]; ok && model != "" && (w.ResetsAt == 0 || w.ResetsAt > now.Unix()) && s.Rests["own/"+model] <= now.Unix() {
		if w.Status == "rejected" || w.Utilization >= orDefault(b.OwnFull, ownFull) {
			return "own/" + model, w.ResetsAt
		}
	}
	return "", 0
}

// lineWords says a limit at its line in words: "week at 98%, its line 98%".
func (b *Bindings) lineWords(account, limit string, now time.Time) string {
	s := b.stand[account]
	if s == nil {
		return limit
	}
	if m, own := strings.CutPrefix(limit, "own/"); own {
		return fmt.Sprintf("%s's own weekly limit at %s, its line %s", m, percent(s.Own[m].Utilization), percent(orDefault(b.OwnFull, ownFull)))
	}
	return fmt.Sprintf("week at %s, its line %s", percent(brought(s.Stood, now).SevenDay.Utilization), percent(orDefault(b.Full, 0.98)))
}

// untilWords says a reset, or that it is not known.
func untilWords(until int64) string {
	if until == 0 {
		return "its reset (not known)"
	}
	return at(until)
}

// leaveLines tells, once for each reset, a limit of an account that its
// last reading shows at its line, and moves the sessions bound to it off
// it as a session leaves an account past a limit (move): a large one is
// asked to compact first, a small one moves at once, to an account with
// room; with none, it stays. A session kept to be compacted, or one sent
// to find out whether an account still rests, is left to its requests.
func (b *Bindings) leaveLines(account string, now time.Time) {
	s := b.stand[account]
	if !b.LeaveFull || (b.Wait && !b.taken) || s == nil || s.At.IsZero() {
		return
	}
	models := []string{""}
	for m := range s.Own {
		models = append(models, m)
	}
	slices.Sort(models)
	atLine := false
	for _, m := range models {
		limit, until := b.lineOf(account, m, now)
		if limit == "" || (m != "" && limit == "seven_day") {
			continue
		}
		atLine = true
		if was, told := b.lines[account][limit]; told && sameReset(was, until) {
			continue
		}
		if _, known := b.lines[account][limit]; !known && len(b.lines[account]) >= mostModels+1 {
			continue
		}
		b.lined(account, limit, until)
		bound := 0
		for _, x := range b.byID {
			if x.Account == account && (m == "" || x.Model == m) {
				bound++
			}
		}
		w := Would{Kind: "full", From: account, Model: m, Limit: limit, Until: until, Line: true, Bound: &bound, At: now,
			Why: fmt.Sprintf("a reading shows account %s's %s: it takes no new session that the limit binds, and of the %d sessions bound to it that it binds, those not held there by name leave it for an account with room (a large one compacted first), until %s",
				account, b.lineWords(account, limit, now), bound, untilWords(until))}
		b.judgeRoom(&w, m, now)
		b.tell(w)
	}
	if !atLine {
		return
	}
	var on []*Bound
	for _, x := range b.byID {
		if x.Account == account && x.Leaving != nil && b.heldNow(x.Agent) {
			b.heldAtLine(x, "", now) // held since it was asked to compact
		}
		if x.Account == account && x.Leaving == nil && !x.trying && !b.heldNow(x.Agent) {
			on = append(on, x)
		}
	}
	sort.Slice(on, func(i, j int) bool { return on[i].Session < on[j].Session })
	for _, x := range on {
		if rests, _ := b.resting(account, x.Model, now); rests != "" {
			continue // its requests move it, for the rest
		}
		if limit, until := b.lineOf(account, x.Model, now); limit != "" {
			b.move(x, limit, until, nil, "", now, true)
		}
	}
}

// lineTo is the account a session leaving one at its line for limit would
// go to: the first in the order (as place has it) that does not rest for
// the session's model and has room by a reading no older than Fresh. Where
// its room depends on the model's own limit (the session is at that one's
// line, or the account has one for the model), that limit's own reading
// is to be no older than Fresh too: an answer of another model brings the
// account's reading up, not that one. With none, it says why not.
func (b *Bindings) lineTo(s *Bound, limit string, now time.Time) (to, why, not string) {
	stale := ""
	for _, n := range b.candidates(s.Session, s.Agent, s.Model, "", now) {
		if n == s.Account {
			continue
		}
		if _, rests := b.resting(n, s.Model, now); rests != 0 {
			continue
		}
		if room, _ := b.room(n, s.Model, now); !room {
			continue
		}
		if age := now.Sub(b.stand[n].At); age > b.fresh() {
			if stale == "" {
				stale = fmt.Sprintf("account %s was last read %s ago (more than %s), and its room now is not known", n, age.Round(time.Second), b.fresh())
			}
			continue
		}
		if age, read := b.ownAge(n, s.Model, limit, now); !read || age > b.fresh() {
			if stale == "" {
				stale = fmt.Sprintf("account %s's own limit for %s was never read", n, s.Model)
				if read {
					stale = fmt.Sprintf("account %s's own limit for %s was last read %s ago (more than %s), and its room for %s now is not known", n, s.Model, age.Round(time.Second), b.fresh(), s.Model)
				}
			}
			continue
		}
		return n, b.describe(n, s.Model, now) + ": the first in the order with room", ""
	}
	if stale != "" {
		return "", "", fmt.Sprintf("no other account has room for %s by a recent reading: %s", orNone(s.Model), stale)
	}
	return "", "", fmt.Sprintf("no other account has room for %s by its reading", orNone(s.Model))
}

// ownAge is how long ago an account's own limit for a model was read,
// where its room for a session leaving at limit depends on it: the session
// is at the model's own line, or the account has an own limit for the
// model that has not reset. Nothing (0, read) where it does not depend on it.
func (b *Bindings) ownAge(account, model, limit string, now time.Time) (time.Duration, bool) {
	st := b.stand[account]
	if model == "" || st == nil {
		return 0, true
	}
	w, has := st.Own[model]
	if limit != "own/"+model && (!has || (w.ResetsAt != 0 && w.ResetsAt <= now.Unix())) {
		return 0, true
	}
	t, read := st.OwnAt[model]
	if !read {
		return 0, false
	}
	return now.Sub(t), true
}

// fresh is how old a reading of an account may be for a session to leave
// an account at its line for it.
func (b *Bindings) fresh() time.Duration {
	if b.Fresh > 0 {
		return b.Fresh
	}
	return 2 * time.Hour
}

// heldNow says whether an account is held for an agent by name now: its
// sessions are above the bindings, and do not leave an account at its line.
func (b *Bindings) heldNow(agent string) bool {
	return b.HeldFor != nil && agent != "" && b.HeldFor(agent)
}

// heldAtLine ends the stay of a session kept at the line to be compacted
// whose agent an account is held for by name now: it is not moved, and
// its compaction is not waited for. Asked again when the hold is gone.
func (b *Bindings) heldAtLine(s *Bound, actual string, now time.Time) {
	l := s.Leaving
	if l == nil || !l.Line {
		return
	}
	s.Leaving, b.changed = nil, true
	compacted := "compacted"
	if !l.Done {
		compacted = "not compacted: its agent is held to an account by name"
		delete(s.Asked, limitOf(s.Account, l.Limit))
	}
	b.tell(Would{Kind: "stays", Session: s.Session, Agent: s.Agent, Model: s.Model, From: s.Account, Line: true, Limit: l.Limit, Until: l.Until,
		Compacted: compacted, Requests: int64(l.Requests), Actual: actual, At: now,
		Why: compacted + fmt.Sprintf("; account %s is at its line, and its agent is held to an account by name, which is above the bindings: it stays bound to account %s and is not moved while the hold lasts", s.Account, s.Account)})
}

// candidates are the accounts a session of a model may use, in the order
// of preference: those the installation named first, in its order; then
// by the rule (Bindings.Rule, or the rule given); then by name. Accounts
// never read come after those read.
//
// RuleFiveHourFirst: accounts with a five-hour window before those
// without, then the one whose week ends soonest.
//
// RuleSoonestReset: the one whose room for the model expires soonest:
// the reset of its week, or of the model's own limit where that comes
// first. Deadlines are grouped in order, each within an hour of its
// group's first; within a group, the one with more of that window left,
// then by name. The replay of the log behind ADR
// 0109 found it to lose the least room at resets, whatever
// window an account has.
func (b *Bindings) candidates(session, agent, model, rule string, now time.Time) []string {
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
	if rule == "" {
		rule = b.Rule
	}
	type of struct {
		five bool
		week int64
		// The reset that ends the account's room for the model, and how
		// much of that window is used.
		ends int64
		used float64
	}
	at := map[string]of{}
	for _, n := range names {
		if s := b.stand[n]; s != nil && !s.At.IsZero() {
			week := brought(s.Stood, now).SevenDay
			o := of{five: s.FiveHourWindow, week: week.ResetsAt, ends: week.ResetsAt, used: week.Utilization}
			if w, ok := s.Own[model]; ok && w.ResetsAt > now.Unix() && (o.ends == 0 || w.ResetsAt < o.ends) {
				o.ends, o.used = w.ResetsAt, w.Utilization
			}
			at[n] = o
		}
	}
	// The deadlines taken for one: in the order they come, each within an
	// hour of its group's first. A tie by distance alone would not be
	// transitive, and the order would then follow the accounts' names.
	group := map[string]int64{}
	if rule == RuleSoonestReset {
		var ends []int64
		for _, o := range at {
			if o.ends != 0 {
				ends = append(ends, o.ends)
			}
		}
		slices.Sort(ends)
		first := map[int64]int64{}
		for i, e := range ends {
			if i == 0 || e-first[ends[i-1]] >= sameDeadline {
				first[e] = e
			} else {
				first[e] = first[ends[i-1]]
			}
		}
		for n, o := range at {
			group[n] = first[o.ends]
		}
	}
	sort.SliceStable(names, func(i, j int) bool {
		x, y := names[i], names[j]
		if nx, ny := named[x], named[y]; nx != ny {
			return nx != 0 && (ny == 0 || nx < ny)
		}
		if rule == RuleSoonestReset {
			gx, gy := group[x], group[y]
			if (gx == 0) != (gy == 0) {
				return gx != 0
			}
			if gx != gy {
				return gx < gy
			}
			if at[x].used != at[y].used {
				return at[x].used < at[y].used
			}
			return x < y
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
//
// With try (live, and the request can be sent again elsewhere): an account
// that has rested for a while, and comes before the one chosen, is tried
// with this session's message, once in a while. Nothing else ever asks an
// account that rests, so nothing else would find out that it rests no
// more; refused, the message is sent again where the session is placed
// then, and the rest stands.
func (b *Bindings) place(session, agent, model string, now time.Time, try bool) (string, string) {
	return b.placeBy(session, agent, model, "", now, try)
}

// placeBy is place by a rule: the bindings' own when empty.
func (b *Bindings) placeBy(session, agent, model, rule string, now time.Time, try bool) (string, string) {
	names := b.candidates(session, agent, model, rule, now)
	if len(names) == 0 {
		return "", "no account the session may use"
	}
	var unknown, awake []string
	soonest, free := "", int64(0)
	answering, paidUntil := "", int64(0)
	refusing, refusedUntil := "", int64(0)
	for _, n := range names {
		if limit, until := b.resting(n, model, now); until != 0 {
			if b.answers(n, model, now) {
				if answering == "" || until < paidUntil {
					answering, paidUntil = n, until
				}
			} else if refusing == "" || until < refusedUntil {
				refusing, refusedUntil = n, until
			}
			if try && b.due(n, limit, now) {
				if b.tried == nil {
					b.tried = map[string]map[string]time.Time{}
				}
				if b.tried[n] == nil {
					b.tried[n] = map[string]time.Time{}
				}
				b.tried[n][limit] = now
				return n, fmt.Sprintf("account %s has rested for %s since %s, until %s: it is asked once whether it still does (refused, this message is sent again elsewhere)",
					n, strings.TrimPrefix(limit, "own/"), b.since[n][limit].UTC().Format("15:04 UTC"), at(until))
			}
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
	// One of them is past its limit and answered all the same: a session
	// there is answered, on extra usage; on one the API refuses it is
	// refused, and waits.
	switch {
	case answering != "" && b.UseExtra:
		return answering, fmt.Sprintf("every account rests for %s; account %s is past its limit and answers still, on extra usage, until %s", orNone(model), answering, at(paidUntil))
	case answering != "" && refusing != "":
		return refusing, fmt.Sprintf("every account rests for %s; account %s is refused until %s, and account %s, which answers still on extra usage, takes no new session", orNone(model), refusing, at(refusedUntil), answering)
	}
	return soonest, fmt.Sprintf("every account rests for %s; account %s is free again soonest (%s)", orNone(model), soonest, at(free))
}

// answers says an account that rests for a model is answered all the
// same: every limit it rests for is one it is past on extra usage, and
// none one the API refuses for.
func (b *Bindings) answers(account, model string, now time.Time) bool {
	s := b.stand[account]
	if s == nil {
		return false
	}
	rests := false
	for _, k := range []string{"five_hour", "seven_day", "own/" + model} {
		if s.Rests[k] > now.Unix() {
			if !b.over[account][k] {
				return false
			}
			rests = true
		}
	}
	return rests
}

// due says a resting account is to be tried now: it has rested, and has
// not been tried, for TryAfter.
func (b *Bindings) due(account, limit string, now time.Time) bool {
	after := b.TryAfter
	if after <= 0 {
		after = time.Hour
	}
	if b.over[account][limit] {
		// It answers, on extra usage: a message sent to find out would be
		// answered and paid for. Its readings and its reset end the rest.
		return false
	}
	began, ok := b.since[account][limit]
	return ok && now.Sub(began) >= after && now.Sub(b.tried[account][limit]) >= after
}

// setOver notes whether an account's rest for a limit is one it answers
// through, on extra usage.
func (b *Bindings) setOver(account, limit string, over bool) {
	if !over {
		delete(b.over[account], limit)
		return
	}
	if b.over == nil {
		b.over = map[string]map[string]bool{}
	}
	if b.over[account] == nil {
		b.over[account] = map[string]bool{}
	}
	b.over[account][limit] = true
}

// Placing is the account a session new now would be placed on: what the
// queue and the admission rule judge where bindings decide. The first is
// for a session of any model; the second names the models whose session
// would go elsewhere, an account's limit for that model alone being spent
// or resting. Nothing is said before what a meter before this kept is
// taken up: everything goes as held until then.
func (b *Bindings) Placing() (string, map[string]string) {
	p := b.Placement()
	return p.To, p.Of
}

// Placement is where a session new now goes, and every account it may
// be placed on (ADR 0108).
type Placement struct {
	// To is the account a session of any model is placed on; Of the
	// models whose session goes elsewhere, and where.
	To string
	Of map[string]string
	// May is each account a session of any model may be placed on: the
	// ones that do not rest and have room by their last reading, then the
	// ones never read, in the order they are chosen; with none, To
	// alone. MayOf is the same for the models whose list differs.
	May   []string
	MayOf map[string][]string
	// NoRoom names the models whose list is that fallback, no account
	// having room for a session of it by the bindings' rule: "" for a
	// session of any model.
	NoRoom []string
}

// Placement is Placing, with every account a session may be placed on:
// what the queue and the admission rule judge, admitting work while one
// of them has room.
func (b *Bindings) Placement() Placement {
	if b == nil {
		return Placement{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.Wait && !b.taken {
		return Placement{}
	}
	now := b.now()
	to, _ := b.place("", "", "", now, false)
	if to == "" {
		return Placement{}
	}
	p := Placement{To: to}
	var none bool
	if p.May, none = b.placeable("", now); none {
		p.NoRoom = append(p.NoRoom, "")
	}
	// The models an account knows a limit of their own for.
	models := map[string]bool{}
	for _, s := range b.stand {
		for m := range s.Own {
			models[m] = true
		}
		for k := range s.Rests {
			if m, own := strings.CutPrefix(k, "own/"); own {
				models[m] = true
			}
		}
	}
	names := make([]string, 0, len(models))
	for m := range models {
		names = append(names, m)
	}
	sort.Strings(names)
	for _, m := range names {
		if other, _ := b.place("", "", m, now, false); other != "" && other != to && len(p.Of) < mostModels {
			if p.Of == nil {
				p.Of = map[string]string{}
			}
			p.Of[m] = other
		}
		may, none := b.placeable(m, now)
		if !slices.Equal(may, p.May) && len(p.MayOf) < mostModels {
			if p.MayOf == nil {
				p.MayOf = map[string][]string{}
			}
			p.MayOf[m] = may
		}
		if none && len(p.NoRoom) <= mostModels {
			p.NoRoom = append(p.NoRoom, m)
		}
	}
	return p
}

// placeable is each account a new session of a model may be placed on,
// by place's rule: those that do not rest for it and have room, then
// those never read, in the order of preference; with none, the one place
// falls back to, and that it is. The first is the one place chooses (not
// trying).
func (b *Bindings) placeable(model string, now time.Time) ([]string, bool) {
	var room, unknown []string
	for _, n := range b.candidates("", "", model, "", now) {
		if _, until := b.resting(n, model, now); until != 0 {
			continue
		}
		switch has, known := b.room(n, model, now); {
		case has:
			room = append(room, n)
		case !known:
			unknown = append(unknown, n)
		}
	}
	if out := append(room, unknown...); len(out) > 0 {
		return out, false
	}
	if to, _ := b.place("", "", model, now, false); to != "" {
		return []string{to}, true
	}
	return nil, true
}

// Sent is the time to say an answer's request was sent at (Answered), by
// the bindings' own clock: asked before the request goes out.
func (b *Bindings) Sent() time.Time {
	if b == nil {
		return time.Time{}
	}
	return b.now()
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

// rule is the rule that places: the bindings' own, five-hour first when
// none is named.
func (b *Bindings) rule() string {
	if b.Rule == "" {
		return RuleFiveHourFirst
	}
	return b.Rule
}

// takeTurns is the account plain taking turns would give the next
// session: the one after the last it gave, by name, among those the
// session may use that do not rest for the model.
func (b *Bindings) takeTurns(session, agent, model string, now time.Time) string {
	names := b.candidates(session, agent, model, "", now)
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
	// Kept says the request is kept whole and can be sent again on
	// another account if the one it goes out on refuses it.
	Kept bool
	// Compacting says the request is the harness's own compaction of the
	// session (it says so in a header), and Compacted that it is the
	// first of the session's main thread after one.
	Compacting, Compacted bool
	// Class is what the harness says the request is, where it says: main,
	// subagent, workflow, compaction or auxiliary.
	Class string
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
	if b.Wait && !b.taken {
		// What a meter before this kept is not taken up yet: nothing is
		// decided that it might decide otherwise.
		return Unbound
	}
	now := b.now()
	if b.byID == nil {
		b.byID = map[string]*Bound{}
	}
	b.touched = true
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
			b.heldAtLine(s, q.Actual, now)
		}
		return Unbound
	}
	if s == nil {
		if !q.Message || q.Model == "" {
			return Unbound
		}
		to, why := b.place(q.Session, q.Agent, q.Model, now, b.Live && q.Kept)
		if to == "" {
			return Unbound
		}
		s = &Bound{Session: q.Session, Account: to, Agent: q.Agent, Model: q.Model, Placed: now, Last: now,
			Turns: b.takeTurns(q.Session, q.Agent, q.Model, now), by: map[string]int64{q.Model: 0}}
		limit, until := b.resting(to, q.Model, now)
		s.trying = until != 0 && b.Live && q.Kept
		// A resting account asked once whether it still rests: no rule's
		// order chose it, so the other rule's choice is not set beside it.
		probe := s.trying && b.tried[to][limit].Equal(now)
		b.byID[q.Session] = s
		b.claim(q.Session, q.Agent)
		b.bound()
		w := Would{Kind: "placed", Session: s.Session, Agent: s.Agent, Model: s.Model, To: to, Why: why, Turns: s.Turns,
			Actual: q.Actual, Readings: b.readings(now), Rule: b.rule(), At: now}
		if b.Shadow != "" && b.Shadow != w.Rule && !probe {
			// Not trying: the shadow rule only says where it would go.
			w.OtherRule = b.Shadow
			w.OtherTo, w.OtherWhy = b.placeBy(q.Session, q.Agent, q.Model, b.Shadow, now, false)
		}
		b.tell(w)
	}
	if !q.Again {
		s.before = s.Last
	}
	s.Last = now
	if l := s.Leaving; l != nil && !q.Again {
		switch {
		case q.Compacting && l.Compactions < mostCompactions && now.Sub(l.Since) < b.compactWait() && (l.DoneAt.IsZero() || now.Sub(l.DoneAt) < compactionsFollow):
			// The one request worth paying for: it reads the prompt where
			// it is cached, whatever bound of requests has run out
			// meanwhile. Until one has been answered, and what follows it
			// at once; of so many and no more, and within the stay's time.
			l.Compactions++
			return s.Account
		case q.Compacted || l.Done:
			// It has compacted (its compaction was answered, or the
			// harness says this is the first request after one): this
			// request is the first to go out elsewhere.
			l.Done = true
			b.move(s, l.Limit, l.Until, nil, q.Actual, now, false)
			return s.Account
		}
	}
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
		switch {
		case q.Class == "main":
			// The harness's own word: its main thread asks on this model.
			s.by[q.Model] += 1001
		case q.Class != "":
			s.by[q.Model] += 0 // a subagent's, a helper's: not the session's own
		default:
			s.by[q.Model]++
			if q.Hour {
				s.by[q.Model] += 1000
			}
		}
	}
	if s.by[q.Model] > s.by[s.Model] && q.Model != s.Model {
		s.Model, s.prefixes, s.Prefix, b.changed = q.Model, nil, 0, true
	}
	if q.Model == s.Model {
		// Its account was refused for this model since (by its own
		// request or another session's): it moves, once. Not while it is
		// the one sent to find out whether the account still rests.
		limit, until := b.resting(s.Account, s.Model, now)
		if limit == "" && s.Leaving != nil && !s.Leaving.Line {
			// The rest is over: there is nothing to leave.
			s.Leaving, b.changed = nil, true
			b.tell(Would{Kind: "stays", Session: s.Session, Agent: s.Agent, Model: s.Model, From: s.Account, Actual: q.Actual, At: now,
				Why: fmt.Sprintf("account %s rests no more: the session stays, and need not be compacted for that", s.Account)})
		}
		if limit == "" && b.LeaveFull {
			// Or its account is at its line, by a reading (LeaveFull).
			limit, until = b.lineOf(s.Account, s.Model, now)
		}
		if limit != "" && !s.trying {
			b.move(s, limit, until, nil, q.Actual, now, false)
			if s.Leaving != nil && !q.Again {
				s.Leaving.Requests++ // this one goes out past the limit
			}
		} else if s.Leaving != nil && limit == "" {
			// Under its line again: there is nothing to leave. Asked again
			// if the line comes back.
			delete(s.Asked, limitOf(s.Account, s.Leaving.Limit))
			s.Leaving, b.changed = nil, true
			b.tell(Would{Kind: "stays", Session: s.Session, Agent: s.Agent, Model: s.Model, From: s.Account, Line: true, Actual: q.Actual, At: now,
				Compacted: fmt.Sprintf("not compacted: account %s is under its line again", s.Account),
				Why:       fmt.Sprintf("account %s is under its line again: the session stays, and need not be compacted for that", s.Account)})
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
	to, why := b.place(q.Session, q.Agent, q.Model, now, false)
	if to == "" || to == s.Account {
		return s.Account
	}
	if s.aside == nil {
		s.aside = map[string]string{}
	}
	if _, known := s.aside[q.Model]; !known && len(s.aside) >= mostModels {
		return to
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
// session's model, and rests for that limit; or (LeaveFull) the account's
// last reading shows that limit at its line, and the account does not rest
// for it: it is left as one past a limit and answered on extra usage, but
// only for an account with room. reading says it is not at the session's
// own request: an answer, a reading, a look at the log, or its harness's
// word on its compaction.
func (b *Bindings) move(s *Bound, limit string, until int64, standing *LimitInfo, actual string, now time.Time, reading bool) {
	from := s.Account
	over := b.over[from][limit]
	line := false
	if st := b.stand[from]; !over && (st == nil || st.Rests[limit] <= now.Unix()) {
		// Not a rest: a line, the one it is kept for or one a reading shows.
		line = s.Leaving != nil && s.Leaving.Line || s.Leaving == nil && b.LeaveFull
	}
	past := "past the limit"
	if line {
		past = "at the line"
		if b.heldNow(s.Agent) {
			// Its agent is held to an account by name: above the bindings.
			b.heldAtLine(s, actual, now)
			return
		}
	}
	// To be compacted first: it stays, and whoever listens asks its
	// harness to compact. Once for a rest.
	compacted := ""
	switch l := s.Leaving; {
	case l != nil && !over && !line:
		// Refused now: the extra usage is spent. It leaves as it is.
		compacted = fmt.Sprintf("not compacted: the API refuses the account now, after %d requests past the limit", l.Requests)
	case l != nil && l.Done:
		// Compacted: it leaves with a small prompt.
	case l != nil:
		within, wait := b.compactWithin(), b.compactWait()
		switch {
		case l.Requests >= within:
			compacted = fmt.Sprintf("not compacted: its turn went on for %d requests %s without ending", l.Requests, past)
		case now.Sub(l.Since) >= wait:
			compacted = fmt.Sprintf("not compacted: %s %s, and its harness has not compacted", now.Sub(l.Since).Round(time.Second), past)
		case l.Next && l.Requests > 0:
			compacted = "not compacted: a person is at its window and went on"
		default:
			return // it stays, to be compacted
		}
	case line && func() bool { to, _, _ := b.lineTo(s, limit, now); return to == "" }():
		// At the line with no account to go to that has room: it stays,
		// and is not asked to compact for nothing. Told once.
		if was, told := s.stayed[limitOf(from, limit)]; !told || !sameReset(was, until) {
			if s.stayed == nil {
				s.stayed = map[string]int64{}
			}
			s.stayed[limitOf(from, limit)] = until
			_, _, not := b.lineTo(s, limit, now)
			b.tell(Would{Kind: "stays", Session: s.Session, Agent: s.Agent, Model: s.Model, From: from, Line: true, Limit: limit, Until: until, Actual: actual, At: now,
				Why: fmt.Sprintf("account %s is at its line (%s), and %s: it stays on account %s, and leaves when one has", from, b.lineWords(from, limit, now), not, from)})
		}
		return
	case (over || line) && b.Compact && !b.asked(s, limit, until) && s.prompt() >= b.compactOver() && b.CanCompact != nil && b.CanCompact(s.Session, s.Agent) && b.cached(s, standing != nil, reading, now).After(now):
		if s.Asked == nil {
			s.Asked = map[string]int64{}
		}
		s.Asked[limitOf(from, limit)] = until
		s.Leaving = &Leaving{Limit: limit, Until: until, Since: now, Prefix: s.prompt(), AskBy: b.cached(s, standing != nil, reading, now), Line: line}
		b.changed = true
		why := fmt.Sprintf("account %s is past its limit for %s (%s) and answers on extra usage", from, s.Model, strings.TrimPrefix(limit, "own/"))
		if line {
			why = fmt.Sprintf("account %s is at its line for %s (%s)", from, s.Model, b.lineWords(from, limit, now))
		}
		b.tell(Would{Kind: "leaving", Session: s.Session, Agent: s.Agent, Model: s.Model, From: from, Over: over, Line: line, Limit: limit, Until: until,
			CacheTokens: s.prompt(), Actual: actual, At: now, AskBy: &s.Leaving.AskBy,
			Why: fmt.Sprintf("%s; the session's prompt is %s tokens, so it stays to be compacted, and moves when that is done: at most %d more requests or %s",
				why, tokens(s.prompt()), b.compactWithin(), b.compactWait())})
		return
	}
	left := s.Leaving
	s.Leaving = nil
	if left != nil {
		b.changed = true
		if compacted == "" {
			compacted = fmt.Sprintf("compacted first: its prompt was %s tokens", tokens(left.Prefix))
			// What it writes from here is not known until it asks.
			s.Prefix, s.prefixes, s.prompts = 0, nil, nil
		}
	}
	// stays says it is not moved after all, having been held to compact.
	stays := func(why string) {
		if left != nil {
			b.tell(Would{Kind: "stays", Session: s.Session, Agent: s.Agent, Model: s.Model, From: from, Over: over, Line: line, Limit: limit, Until: until,
				Compacted: compacted, Requests: int64(left.Requests), Actual: actual, At: now, Why: compacted + "; " + why})
		}
	}
	to, why := b.place(s.Session, s.Agent, s.Model, now, false)
	if line {
		var not string
		if to, why, not = b.lineTo(s, limit, now); to == "" {
			stays(fmt.Sprintf("%s: it stays on account %s", not, from))
			return
		}
	}
	if to == "" || to == from {
		stays(fmt.Sprintf("no other account to go to: it stays on account %s", from))
		return
	}
	if over {
		// Its account answers still, on extra usage: it moves only to an
		// account that does not rest for its model.
		if _, rests := b.resting(to, s.Model, now); rests != 0 {
			stays(fmt.Sprintf("every other account rests for %s: it stays on account %s, where it is answered on extra usage", s.Model, from))
			return
		}
	}
	s.Account, s.aside, s.leftOver = to, nil, ""
	if over {
		s.leftOver = from
	}
	said := fmt.Sprintf("the API refused account %s for %s (%s), and it rests for that until %s; %s", from, s.Model, strings.TrimPrefix(limit, "own/"), at(until), why)
	switch {
	case over:
		said = fmt.Sprintf("account %s is past its limit for %s (%s) and answers on extra usage, and rests for that until %s; %s", from, s.Model, strings.TrimPrefix(limit, "own/"), at(until), why)
	case line:
		said = fmt.Sprintf("account %s is at its line for %s (%s) until %s, and is used up for its sessions; %s", from, s.Model, b.lineWords(from, limit, now), untilWords(until), why)
	}
	w := Would{Kind: "moved", Session: s.Session, Agent: s.Agent, Model: s.Model, From: from, To: to, Why: said, Over: over, Line: line,
		Limit: limit, Until: until, Standing: standing, CacheTokens: s.Prefix, Actual: actual, At: now}
	if left != nil {
		w.Why, w.Compacted, w.Requests, w.Withheld = said+"; "+compacted, compacted, int64(left.Requests), left.Withheld
	}
	b.tell(w)
}

// cached is until when a session's prompt is surely in the cache of the
// account it is on. Past a limit, on extra usage, the harness asks for the
// five-minute cache only (seen in its documentation, not tried): a session
// answered past the limit (own) has four minutes from now. One that was
// quiet when the limit came wrote its prompt for the hour at its last
// request before: it has what is left of that hour. Outside a request
// of its own (reading: an answer's or a look's reading moves it), its
// last request wrote it: it has what is left of that one's hour.
func (b *Bindings) cached(s *Bound, own, reading bool, now time.Time) time.Time {
	wrote := s.before
	if reading {
		wrote = s.Last
	}
	if own || wrote.IsZero() {
		return now.Add(4 * time.Minute)
	}
	return wrote.Add(55 * time.Minute)
}

// asked says whether a session was asked to compact for its account's
// limit's reset already: once for each (a reset that moves by seconds is
// the same; another account's is another).
func (b *Bindings) asked(s *Bound, limit string, until int64) bool {
	was, ok := s.Asked[limitOf(s.Account, limit)]
	return ok && sameReset(was, until)
}

// prompt is the session's prompt, in tokens: the largest its main model's
// last answers were asked with.
func (s *Bound) prompt() int64 {
	n := s.Prefix
	for _, p := range s.prompts {
		n = max(n, p)
	}
	return n
}

func (b *Bindings) compactOver() int64 {
	if b.CompactOver > 0 {
		return b.CompactOver
	}
	return 200000
}

func (b *Bindings) compactWithin() int {
	if b.CompactWithin > 0 {
		return b.CompactWithin
	}
	return 12
}

func (b *Bindings) compactWait() time.Duration {
	if b.CompactWait > 0 {
		return b.CompactWait
	}
	return 10 * time.Minute
}

// tokens says a count of tokens shortly.
func tokens(n int64) string {
	if n >= 1000 {
		return fmt.Sprintf("%dk", (n+500)/1000)
	}
	return fmt.Sprintf("%d", n)
}

// Withholds says an answer of an account to a session is to be passed on
// with the account's rejected standing made allowed (withhold.go). It is,
// where the bindings decide, for a session that leaves that account
// because it is past a limit and answered all the same: one kept there a
// little longer to be compacted, and one that has just moved off it (the
// answer that set off the move, and any still on its way from there). It
// is not for a session that stays on such an account, having nowhere to
// go. It counts the answers of a stay.
func (b *Bindings) Withholds(session, account string) bool {
	if b == nil || !b.Live || session == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.byID[session]
	switch {
	case s == nil:
		return false
	case s.Leaving != nil && s.Account == account:
		s.Leaving.Withheld++
		return true
	}
	// Moved off that account because it is past a limit: what still comes
	// from there is not this session's standing any more.
	return s.leftOver == account && s.Account != account
}

// LeavingSessions are the sessions kept on an account to be compacted.
func (b *Bindings) LeavingSessions() []string {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for id, s := range b.byID {
		if s.Leaving != nil {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// Compacted is told what became of asking a session's harness to compact:
// "done" (it has compacted: the session moves now), "cannot" (it cannot be
// asked: it moves now, as it is), or "told" (a person is at its window and
// was told: it moves at its next request as it is, unless it compacts
// before). A session that is not leaving is left alone.
func (b *Bindings) Compacted(session, outcome string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.byID[session]
	if s == nil || s.Leaving == nil {
		return
	}
	now, l := b.now(), s.Leaving
	switch outcome {
	case "told":
		l.Next, b.changed = true, true
		return
	case "done":
		l.Done = true
	case "cannot":
		// As the bound of requests would: it leaves as it is.
		l.Requests = max(l.Requests, b.compactWithin())
	default:
		return
	}
	b.move(s, l.Limit, l.Until, nil, s.Account, now, true)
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
	for n, s := range b.stand {
		for k, u := range s.Rests {
			if u <= now.Unix() {
				delete(s.Rests, k)
				delete(b.since[n], k)
				delete(b.tried[n], k)
				delete(b.over[n], k)
			}
		}
	}
	for n, ls := range b.lines {
		for k, u := range ls {
			if u != 0 && u <= now.Unix() {
				delete(ls, k)
			}
		}
		if len(ls) == 0 {
			delete(b.lines, n)
		}
	}
	b.sweepNoRoom(now)
}

// lined notes a limit of an account told to be at its line, for a reset.
func (b *Bindings) lined(account, limit string, until int64) {
	if account == "" || limit == "" {
		return
	}
	if b.lines == nil {
		b.lines = map[string]map[string]int64{}
	}
	if b.lines[account] == nil {
		b.lines[account] = map[string]int64{}
	}
	if _, known := b.lines[account][limit]; !known && len(b.lines[account]) >= mostModels+1 {
		return
	}
	b.lines[account][limit] = until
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
	// Sent is when the request was sent (Sent of the bindings, asked then).
	// An answer that does not say ends no rest.
	Sent time.Time
	// Compacting says the request was the harness's compaction of the
	// session: answered, the session has compacted.
	Compacting bool
	// Reading says the request was a reading of the account, sent to it
	// by name whether it rests or not: refused, it has asked the account
	// whether it still rests, as a session's first message would be sent
	// to (TryAfter), and none is for a while.
	Reading bool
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
		b.saw(a.Actual, a.Model, a.Info, a.Sent, now)
	}
	if s := b.byID[a.Session]; a.Compacting && a.Status/100 == 2 && s != nil && s.Leaving != nil && s.Account == a.Actual {
		// Its compaction is answered: whatever it asks next goes out
		// elsewhere (its move is made when it asks, or when a hook says
		// the compaction is done, whichever is first).
		s.Leaving.Done, b.changed = true, true
		if s.Leaving.DoneAt.IsZero() {
			s.Leaving.DoneAt = now
		}
		return
	}
	refused, _ := Classify(a.Status, a.Info, a.Said, now)
	if len(refused) == 0 {
		if s := b.byID[a.Session]; s != nil && s.Account == a.Actual {
			s.trying = false
		}
		if a.Said {
			b.leaveLines(a.Actual, now)
		}
		return
	}
	st := b.standing(a.Actual)
	for _, r := range refused {
		k := r.restKey(a.Model)
		if r.Own && a.Model == "" {
			continue
		}
		// A model's own limit rests the account under the model's name,
		// which the caller chose: of so many models and no more.
		if _, known := st.Rests[k]; !known && len(st.Rests) >= mostModels+2 {
			continue
		}
		if a.Reading {
			if b.tried == nil {
				b.tried = map[string]map[string]time.Time{}
			}
			if b.tried[a.Actual] == nil {
				b.tried[a.Actual] = map[string]time.Time{}
			}
			b.tried[a.Actual][k] = now
		}
		resting := st.Rests[k] > now.Unix()
		switch {
		case !resting:
			// A rest begins: told once.
			st.Rests[k] = r.Until
			if b.since == nil {
				b.since = map[string]map[string]time.Time{}
			}
			if b.since[a.Actual] == nil {
				b.since[a.Actual] = map[string]time.Time{}
			}
			b.since[a.Actual][k] = now
			b.setOver(a.Actual, k, r.Over)
			info := a.Info
			why := fmt.Sprintf("the API refused account %s for %s (asked on %s): it takes no session that the limit binds until %s", a.Actual, strings.TrimPrefix(k, "own/"), orNone(a.Model), at(r.Until))
			if r.Over {
				why = fmt.Sprintf("account %s is past its limit for %s and the API answers it on extra usage (asked on %s): it takes no session that the limit binds until %s, and those bound to it move where another account has room", a.Actual, strings.TrimPrefix(k, "own/"), orNone(a.Model), at(r.Until))
			}
			extra := ""
			if r.Over {
				extra = map[bool]string{false: "avoid", true: "use"}[b.UseExtra]
				if b.Compact {
					extra = fmt.Sprintf("compact, over %s tokens, within %d requests or %s", tokens(b.compactOver()), b.compactWithin(), b.compactWait())
				}
			}
			bound := 0
			for _, x := range b.byID {
				if x.Account == a.Actual && (!r.Own || x.Model == a.Model) {
					bound++
				}
			}
			w := Would{Kind: "rested", From: a.Actual, Model: a.Model, Limit: k, Until: r.Until, Standing: &info, Agent: a.Agent, Over: r.Over, Extra: extra, Why: why, At: now,
				AskedBy: a.Session, Reading: a.Reading, Bound: &bound}
			// An agent held to an account by name does not move with the
			// bindings: room elsewhere is none of its, and its rest is told
			// as before.
			if !b.heldNow(a.Agent) {
				b.judgeRoom(&w, a.Model, now)
			}
			b.tell(w)
		case r.Named && r.Until > st.Rests[k]:
			// Refused again while it rests, naming a later reset: the rest
			// is the longer; not a new one.
			st.Rests[k], b.changed = r.Until, true
		}
		if resting && b.over[a.Actual][k] && !r.Over {
			// It answered past the limit, and refuses now: the rest is one
			// that nothing is to be asked through.
			b.setOver(a.Actual, k, false)
		}
	}
	s := b.byID[a.Session]
	if s == nil || s.Account != a.Actual {
		return
	}
	// A limit that is the account's (its five-hour window, its week) is
	// every model's: the answer to a title's or a helper's request says it
	// as the main thread's would, and the session leaves on it whatever
	// model was asked. A model's own limit moves the sessions of that model.
	shared := false
	for _, r := range refused {
		shared = shared || !r.Own
	}
	if s.Model != a.Model && !shared {
		return
	}
	s.trying = false
	if limit, until := b.resting(s.Account, s.Model, now); limit != "" {
		info := a.Info
		b.move(s, limit, until, &info, a.Actual, now, true)
	}
}

// Counted takes what an answer said it used, for the tally and for the
// size of the session's cached prompt.
func (b *Bindings) Counted(session, model, would, actual string, tokens map[string]int64, side ...bool) {
	if b == nil || actual == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	turns := ""
	if s := b.byID[session]; s != nil {
		turns = s.Turns
		s.requests++
		if model == s.Model && !(len(side) > 0 && side[0]) {
			// Its cached prompt: the most its last few answers read or wrote.
			s.prefixes = append(s.prefixes, tokens["cache_read_input_tokens"]+tokens["cache_creation_input_tokens"])
			if len(s.prefixes) > 4 {
				s.prefixes = s.prefixes[len(s.prefixes)-4:]
			}
			s.Prefix = 0
			for _, p := range s.prefixes {
				s.Prefix = max(s.Prefix, p)
			}
			// Its whole prompt, what was not cached too: what the harness
			// counts when it decides to compact.
			s.prompts = append(s.prompts, tokens["input_tokens"]+tokens["cache_read_input_tokens"]+tokens["cache_creation_input_tokens"])
			if len(s.prompts) > 4 {
				s.prompts = s.prompts[len(s.prompts)-4:]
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

// Table gives the bindings as they are, to be kept, and whether they are
// to be kept again: something was done to one, or sessions went on asking
// and the table as kept is a quarter of a binding's life old, so that a
// meter that is killed takes up times fresh enough to keep the bindings
// of sessions at work.
func (b *Bindings) Table() (BindingTable, bool) {
	if b == nil {
		return BindingTable{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.Wait && !b.taken {
		// Nothing of its own to keep yet, and nothing to put over what
		// the meter before this kept.
		return BindingTable{}, false
	}
	now := b.now()
	t := BindingTable{At: now, Live: b.Live, Turn: b.turn, Held: b.heldSeen, Bindings: make([]Bound, 0, len(b.byID))}
	for _, s := range b.byID {
		t.Bindings = append(t.Bindings, Bound{Session: s.Session, Account: s.Account, Agent: s.Agent, Model: s.Model, Turns: s.Turns, Placed: s.Placed, Last: s.Last, Prefix: s.Prefix, Leaving: s.Leaving.copy(), Asked: maps.Clone(s.Asked)})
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
				if b.over[n][k] {
					if t.Over == nil {
						t.Over = map[string]map[string]bool{}
					}
					if t.Over[n] == nil {
						t.Over[n] = map[string]bool{}
					}
					t.Over[n][k] = true
				}
			}
		}
	}
	for n, ls := range b.lines {
		for k, u := range ls {
			if t.Lines == nil {
				t.Lines = map[string]map[string]int64{}
			}
			if t.Lines[n] == nil {
				t.Lines[n] = map[string]int64{}
			}
			t.Lines[n][k] = u
		}
	}
	if len(b.noRoom) > 0 {
		t.NoRoom = maps.Clone(b.noRoom)
	}
	changed := b.changed || (b.touched && now.Sub(b.keptAt) >= b.lapse()/4)
	if changed {
		b.changed, b.touched, b.keptAt = false, false, now
	}
	return t, changed
}

// Restore takes up the bindings a meter before this kept: the table, and
// what was told since it was kept. Bindings whose time has passed and
// rests that are over are left out. A session's own model is taken as the
// table had it: a helper's request on another model does not make that
// the session's.
func (b *Bindings) Restore(t *BindingTable, since []Would) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.restore(t, since, nil)
	b.takenUp()
	b.sweepNoRoom(b.now())
}

// Resume takes up what a meter before this kept, as Restore does, with
// when each session last asked by the records of use, and then binds the
// sessions at work that the table does not bind to the accounts they are
// on (Adopt; none where atWork is nil). A binding's time is brought up
// before it is judged to have lapsed: a table is kept every few minutes at
// best, and a session that went on asking after it is at work still.
// Bindings that decided, were off for a while and decide again find a
// table whose bindings have lapsed, and every session at work on the
// account held: none of them is placed anew.
func (b *Bindings) Resume(t *BindingTable, since []Would, last map[string]time.Time, atWork map[string]Adopted) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.restore(t, since, last)
	b.adopt(atWork)
	b.takenUp()
	b.sweepNoRoom(b.now())
}

// Join takes in what another meter did after these bindings took up what
// was kept (ADR 0178): the meter before this one goes on until
// its answers are done, and places and moves sessions meanwhile. A session
// these bindings do not know is taken as the other has it; one they know
// is theirs, but for a move off the very account they have it on. Of the
// accounts, the rests the other met are kept. t is the other's table, if
// it kept one since, and told what it did, each given once. It says
// whether anything was new.
func (b *Bindings) Join(t *BindingTable, told []Would) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.Wait && !b.taken {
		return false
	}
	now, news := b.now(), false
	take := func(s Bound) {
		if s.Session == "" || s.Account == "" || s.Account == skipped || b.byID[s.Session] != nil || now.Sub(s.Last) > b.lapse() {
			return
		}
		b.claim(s.Session, s.Agent)
		s.by = map[string]int64{}
		if s.Model != "" {
			s.by[s.Model] = 1000 // as its main thread's one request would
		}
		if b.byID == nil {
			b.byID = map[string]*Bound{}
		}
		b.byID[s.Session] = &s
		news = true
	}
	// What the other said before the last word on which account to hold: that
	// word put every session on its account, whose rests it ended.
	gathered := func(before bool, account string) string {
		if !before {
			return account
		} else if b.heldTo == "" {
			return skipped
		}
		return b.heldTo
	}
	rest := func(account, limit string, until int64, began time.Time, over, before bool) {
		if before && account == b.heldTo || account == "" || limit == "" || until <= now.Unix() || until <= b.standing(account).Rests[limit] {
			return
		}
		b.rests(account, limit, until, began, over, now)
		news = true
	}
	if t != nil && t.Live == b.Live {
		before := t.Held.Before(b.heldSeen)
		for _, s := range t.Bindings {
			s.Account = gathered(before, s.Account)
			take(s)
		}
		for n, rs := range t.Rests {
			for k, u := range rs {
				rest(n, k, u, t.At, t.Over[n][k], before)
			}
		}
	}
	for _, w := range told {
		if w.Live != b.Live {
			continue
		}
		switch w.Kind {
		case "placed":
			take(Bound{Session: w.Session, Account: gathered(w.At.Before(b.heldSeen), w.To), Agent: w.Agent, Model: w.Model, Turns: w.Turns, Placed: w.At, Last: w.At})
		case "moved":
			if !w.Line {
				rest(w.From, w.Limit, w.Until, w.At, w.Over, w.At.Before(b.heldSeen))
			}
			if s := b.byID[w.Session]; s != nil && w.To != "" && s.Account == w.From && !s.Last.After(w.At) && !w.At.Before(b.heldSeen) {
				s.Account, s.Leaving, s.aside, s.trying, news = w.To, nil, nil, false, true
			}
		case "rested":
			rest(w.From, w.Limit, w.Until, w.At, w.Over, w.At.Before(b.heldSeen))
		}
	}
	if news {
		b.bound()
		// Kept at the next occasion as these bindings have it now.
		b.changed = true
	}
	return news
}

// skipped is no account's name: a session put on it is not taken in.
const skipped = "\x00"

// rests puts an account to rest for a limit; the caller holds mu.
func (b *Bindings) rests(account, limit string, until int64, began time.Time, over bool, now time.Time) {
	b.standing(account).Rests[limit] = until
	b.setOver(account, limit, over)
	if b.since == nil {
		b.since = map[string]map[string]time.Time{}
	}
	if b.since[account] == nil {
		b.since[account] = map[string]time.Time{}
	}
	if began.IsZero() || began.After(now) {
		began = now
	}
	b.since[account][limit] = began
}

func (b *Bindings) restore(t *BindingTable, since []Would, last map[string]time.Time) {
	now := b.now()
	// When a session last asked: as kept, or later by the records of use.
	asked := func(session string, kept time.Time) time.Time {
		if at := last[session]; at.After(kept) && !at.After(now) {
			return at
		}
		return kept
	}
	if b.byID == nil {
		b.byID = map[string]*Bound{}
	}
	rest := func(account, limit string, until int64, began time.Time, over bool) {
		if account == "" || limit == "" || until <= now.Unix() || until <= b.standing(account).Rests[limit] {
			return
		}
		b.rests(account, limit, until, began, over, now)
	}
	weigh := func(s *Bound) {
		s.by = map[string]int64{}
		if s.Model != "" {
			s.by[s.Model] = 1000 // as its main thread's one request would
		}
	}
	if t != nil {
		b.turn = t.Turn
		// The last word it followed, not when it was kept: a word told
		// between the two is this meter's to follow.
		if t.Held.After(b.heldSeen) {
			b.heldSeen = t.Held
		}
		for _, s := range t.Bindings {
			b.claim(s.Session, s.Agent)
			s.Last = asked(s.Session, s.Last)
			if s.Session == "" || s.Account == "" || now.Sub(s.Last) > b.lapse() {
				continue
			}
			c := s
			weigh(&c)
			if len(c.Asked) > 0 {
				// Kept by limit alone: of the account it is bound to.
				asked := map[string]int64{}
				for k, u := range c.Asked {
					if !strings.Contains(k, " ") {
						k = limitOf(c.Account, k)
					}
					asked[k] = u
				}
				c.Asked = asked
			}
			b.byID[s.Session] = &c
		}
		for n, rs := range t.Rests {
			for k, u := range rs {
				rest(n, k, u, t.At, t.Over[n][k])
			}
		}
		for n, ls := range t.Lines {
			for k, u := range ls {
				b.lined(n, k, u)
			}
		}
		for m, nr := range t.NoRoom {
			if (nr.Until == 0 || nr.Until > now.Unix()) && len(b.noRoom) <= mostModels {
				if b.noRoom == nil {
					b.noRoom = map[string]NoRoom{}
				}
				b.noRoom[m] = nr
			}
		}
	}
	for _, w := range since {
		switch w.Kind {
		case "placed":
			b.claim(w.Session, w.Agent)
			if at := asked(w.Session, w.At); now.Sub(at) <= b.lapse() && w.To != "" {
				c := &Bound{Session: w.Session, Account: w.To, Agent: w.Agent, Model: w.Model, Turns: w.Turns, Placed: w.At, Last: at}
				weigh(c)
				b.byID[w.Session] = c
				if w.Turns != "" {
					b.turn = w.Turns
				}
			}
		case "moved":
			if !w.Line {
				rest(w.From, w.Limit, w.Until, w.At, w.Over)
			}
			if s := b.byID[w.Session]; s != nil && w.To != "" {
				s.Account = w.To
				if w.At.After(s.Last) {
					s.Last = w.At
				}
			}
		case "lapsed":
			delete(b.byID, w.Session)
		case "rested":
			rest(w.From, w.Limit, w.Until, w.At, w.Over)
			b.restoreNoRoom(w, now)
		case "full":
			b.lined(w.From, w.Limit, w.Until)
			b.restoreNoRoom(w, now)
		case "woke":
			if st := b.stand[w.From]; st != nil {
				delete(st.Rests, w.Limit)
				delete(b.since[w.From], w.Limit)
				delete(b.over[w.From], w.Limit)
			}
		case "held":
			for _, s := range b.byID {
				s.Account = w.To
			}
			if st := b.stand[w.To]; st != nil {
				st.Rests = map[string]int64{}
			}
			// Followed then: the word itself was said at Said (a record of
			// a meter before these were kept says only when it followed).
			said := w.At
			if w.Said != nil {
				said = *w.Said
			}
			if said.After(b.heldSeen) {
				b.heldSeen, b.heldTo = said, w.To
			}
		}
	}
	b.bound()
}

// takenUp says what was kept has been taken up: the bindings decide from
// here, and a word on which account to hold that came before is followed
// now if it is newer than what the table knew.
func (b *Bindings) takenUp() {
	// The table is this meter's from here, and is kept as it is now at
	// the next occasion: the one in the log is the meter's before it,
	// without what was adopted or followed since.
	b.taken, b.keptAt, b.changed = true, b.now(), true
	if b.pendingHold != "" {
		account, at := b.pendingHold, b.pendingAt
		b.pendingHold = ""
		b.gatherIfAfter(account, at)
	}
}

// Taken says what a meter before this kept has been taken up, or that the
// bindings do not wait for it.
func (b *Bindings) Taken() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.Wait || b.taken
}

// Touch takes when sessions last asked, by the meter's own records of
// use: a table is kept every few minutes at best, and a session that went
// on asking after it is at work still.
func (b *Bindings) Touch(last map[string]time.Time) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.touch(last)
}

func (b *Bindings) touch(last map[string]time.Time) {
	now := b.now()
	for id, at := range last {
		if s := b.byID[id]; s != nil && at.After(s.Last) && !at.After(now) {
			s.Last = at
		}
	}
}

// Adopted is one session at work when bindings begin to decide: when it
// last asked, the account it is on, and, where the records say, its agent
// and its own model.
type Adopted struct {
	Last         time.Time
	Account      string
	Agent, Model string
}

// Adopt binds the sessions at work when bindings begin to decide to the
// accounts they are on, each from when it last asked: going live moves no
// session and costs no prompt cache. One bound already is left as it is.
func (b *Bindings) Adopt(sessions map[string]Adopted) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.adopt(sessions)
	// Every session is where the last word heard said: that word is not
	// followed again, and one said after it is.
	if b.pendingHold != "" {
		if b.pendingAt.After(b.heldSeen) {
			b.heldSeen, b.heldTo = b.pendingAt, b.pendingHold
		}
		b.pendingHold = ""
	}
	b.takenUp()
}

func (b *Bindings) adopt(sessions map[string]Adopted) {
	now := b.now()
	if b.byID == nil {
		b.byID = map[string]*Bound{}
	}
	on := map[string]int64{}
	for id, a := range sessions {
		if id == "" || a.Account == "" || b.byID[id] != nil || now.Sub(a.Last) > b.lapse() {
			continue
		}
		if a.Last.After(now) {
			a.Last = now
		}
		s := &Bound{Session: id, Account: a.Account, Agent: a.Agent, Model: a.Model, Placed: a.Last, Last: a.Last, by: map[string]int64{}}
		if a.Model != "" {
			s.by[a.Model] = 1000
		}
		b.byID[id] = s
		b.claim(id, a.Agent)
		on[a.Account]++
	}
	b.bound()
	names := make([]string, 0, len(on))
	for n := range on {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		b.tell(Would{Kind: "adopted", To: n, Requests: on[n], At: now,
			Why: fmt.Sprintf("%d sessions at work when bindings began to decide are bound to account %s, which they were on: none is moved", on[n], n)})
	}
}

// Gather puts every binding on one account: a person told the proxy to
// hold it, at a time, which is above the bindings. A word no newer than
// the last one followed is not followed again; one that comes before what
// a meter kept is taken up waits for that. The account's rests are
// forgotten: the next refusal of the API's says if it still rests. A
// session new after this is placed as any is.
func (b *Bindings) Gather(account string, at time.Time) {
	if b == nil || account == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.Wait && !b.taken {
		if at.After(b.pendingAt) {
			b.pendingHold, b.pendingAt = account, at
		}
		return
	}
	b.gatherIfAfter(account, at)
}

func (b *Bindings) gatherIfAfter(account string, at time.Time) {
	if !at.After(b.heldSeen) {
		return
	}
	b.heldSeen, b.heldTo = at, account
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
	delete(b.since, account)
	delete(b.over, account)
	b.tell(Would{Kind: "held", To: account, Requests: n, At: b.now(), Said: &at,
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

// OfAnother says a session was bound for another agent than the one
// named: its id, the harness's word, is not this agent's to act on, its
// binding live or lapsed.
func (b *Bindings) OfAnother(session, agent string) bool {
	if b == nil || session == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if s := b.byID[session]; s != nil && s.Agent != "" {
		return s.Agent != agent
	}
	whose := b.whose[session]
	return whose != "" && whose != agent
}

// claim records the agent a session id is bound for, the first that is.
func (b *Bindings) claim(session, agent string) {
	if session == "" || agent == "" || b.whose[session] != "" {
		return
	}
	if b.whose == nil {
		b.whose = map[string]string{}
	}
	b.whose[session] = agent
	b.whoseOrder = append(b.whoseOrder, session)
	most := b.Most
	if most <= 0 {
		most = 2000
	}
	for len(b.whoseOrder) > 8*most {
		delete(b.whose, b.whoseOrder[0])
		b.whoseOrder = b.whoseOrder[1:]
	}
}
