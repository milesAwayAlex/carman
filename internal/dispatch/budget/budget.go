// Package budget keeps what the model's usage is for (ADR
// 0077): the owner's priorities, each a name,
// a share of the usage and a list of what he wants done under it, in
// order. They are events in the dispatcher's log; the plan divides the
// room it finds by the shares.
package budget

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/message"
	"carman/internal/harness"
	"carman/internal/modeltier"
	"carman/internal/scopetag"
)

const (
	// TypePriority: a priority is set, changed or removed. Its subject is
	// the priority's name.
	TypePriority = "budget.priority"
	// TypeItem: something to be done under a priority is added or
	// changed. Its subject is the item's id.
	TypeItem = "budget.item"
	// TypeAdds guards an agent's add (ADR 0095): one per
	// agent and reading of the log, so that two adds made of one reading
	// are one, whatever priorities they are under, and the day's count
	// holds. Its subject is the agent.
	TypeAdds = "budget.adds"
)

// The states of an item.
const (
	Waiting = "waiting"
	Started = "started"
	Done    = "done"
	Dropped = "dropped"
	// Failed: begun and not finished (its run failed, stopped at a limit
	// or ran out of time). It is not taken again by itself; the owner
	// puts it back to waiting, or drops it.
	Failed = "failed"
)

// Efforts are the efforts a harness takes, and none.
var Efforts = map[string]bool{"": true, "low": true, "medium": true, "high": true, "xhigh": true, "max": true}

var (
	ErrForbidden = errors.New("not allowed")
	ErrInvalid   = dispatch.ErrInvalid
	ErrNotFound  = dispatch.ErrNotFound
)

// Priority is one stream of work and its share of the usage. Shares are
// in any unit; a priority's part is its share of their sum.
type Priority struct {
	Name    string  `json:"name"`
	Share   float64 `json:"share"`
	Default bool    `json:"default,omitempty"` // work that names no priority counts here
	Note    string  `json:"note,omitempty"`    // the owner's words on it
	Removed bool    `json:"removed,omitempty"`
	Who     string  `json:"who,omitempty"`
}

// Change adds an item (no ID) or changes one.
type Change struct {
	ID       string `json:"id,omitempty"`
	Priority string `json:"priority,omitempty"`
	Title    string `json:"title,omitempty"`
	// Hard: it is for the strongest model. Otherwise it runs on the
	// queue's model.
	Hard *bool `json:"hard,omitempty"`
	// HardRequest is the dispatcher's charge before routing. A client
	// cannot set it. Nil on changes made before it was recorded.
	HardRequest *bool  `json:"hard_request,omitempty"`
	Model       string `json:"model,omitempty"` // the model it must run on, when the owner says
	// Tier is a tier's name in place of Model (ADR 0106): its
	// model, and its effort unless Effort says one. Recorded resolved:
	// Model the tier's model, Tier its name.
	Tier         string            `json:"tier,omitempty"`
	Split        *modeltier.Choice `json:"split,omitempty"`
	TierAsked    string            `json:"tier_asked,omitempty"`
	TierAnswered string            `json:"tier_answered,omitempty"`
	FixedTier    bool              `json:"fixed_tier,omitempty"`
	// HarnessName is the harness its run is on (ADR 0148, decision 1):
	// its tier's, the first harness for a model named or none; set by the
	// dispatcher as it records an item added or its model changed.
	HarnessName string `json:"harness_name,omitempty"`
	// Effort is the effort its run is started with, when the owner says.
	Effort         string `json:"effort,omitempty"`
	EffortOverride bool   `json:"effort_override,omitempty"`
	// Kind is a short label of what it is, for its run's record.
	Kind string `json:"kind,omitempty"`
	// Scope is the repository its run's memory is about (ADR
	// 0111); set when it is added.
	Scope string `json:"scope,omitempty"`
	// Agent is the agent the queue sends it to (ADR 0117), named when it
	// is added: one of the queue's agents. Empty: the queue's default
	// agent when it starts.
	Agent string `json:"agent,omitempty"`
	// SentTo is the agent the queue sent it to, which only the queue
	// records, as it starts the item.
	SentTo string `json:"sent_to,omitempty"`
	// Budget is the budget, in weighted tokens, of the task its run is
	// (ADR 0117); named when it is added. Zero: the dispatcher's default.
	Budget int64  `json:"budget,omitempty"`
	State  string `json:"state,omitempty"`
	First  bool   `json:"first,omitempty"` // before the others of its priority
	Note   string `json:"note,omitempty"`
	Who    string `json:"who,omitempty"`
	// Session is the session that added an item, where an agent that may
	// add (ADR 0095) said one; checked to be its own.
	Session string `json:"session,omitempty"`
	// Root is whose words the item traces to, as the dispatcher found it
	// when the item was added, or when another than the owner's token
	// changed its words (ADR 0127); only it sets it.
	Root *message.Request `json:"root,omitempty"`
}

// Item is something to be done under a priority.
type Item struct {
	ID             string `json:"id"`
	Priority       string `json:"priority"`
	Title          string `json:"title"`
	Hard           bool   `json:"hard,omitempty"`
	HardRequest    *bool  `json:"hard_request,omitempty"`
	chargedHard    bool   // the original grant charge survives later edits
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	EffortOverride bool   `json:"effort_override,omitempty"`
	// Tier is the tier it was added for, where it named one: Model and
	// Effort are then that tier's as it was.
	Tier         string            `json:"tier,omitempty"`
	Split        *modeltier.Choice `json:"split,omitempty"`
	TierAsked    string            `json:"tier_asked,omitempty"`
	TierAnswered string            `json:"tier_answered,omitempty"`
	// HarnessName is the harness it runs on: its tier's as it was, claude
	// where it named none (ADR 0148). Empty on an item added before.
	HarnessName string `json:"harness_name,omitempty"`
	Kind        string `json:"kind,omitempty"`
	// Scope is the repository its run's memory is about, where it named
	// one: its session's CMEM_SCOPE.
	Scope string `json:"scope,omitempty"`
	// Agent is the agent it is for, where it named one, or where an
	// agent added it, the agent its grant was checked for (ADR 0117).
	// Empty: the queue's default agent when it starts.
	Agent string `json:"agent,omitempty"`
	// SentTo is the agent the queue last sent it to.
	SentTo string `json:"sent_to,omitempty"`
	// Budget is its task's budget in weighted tokens, where it named one.
	Budget int64  `json:"budget,omitempty"`
	State  string `json:"state"`
	Note   string `json:"note,omitempty"`
	By     string `json:"by,omitempty"` // who last changed its state
	// AddedBy is who added it: the owner, place/NAME, or agent/NAME for
	// an agent the installation lets add on the owner's behalf, with the
	// session it said (AddedSession).
	AddedBy      string `json:"added_by,omitempty"`
	AddedSession string `json:"added_session,omitempty"`
	// Root is whose words it traces to (ADR 0127): the owner's,
	// or the turn of the session that added it, and the weaker of that
	// and the turn of any but his token that changed its words since; nil
	// for an item added before it was recorded.
	Root    *message.Request `json:"root,omitempty"`
	Added   time.Time        `json:"added"`
	Changed time.Time        `json:"changed"`
	// Held is why the queue does not start it now, where it runs items by
	// itself and holds this one (cmd/dispatcher/queue.go); not kept.
	Held  string `json:"held,omitempty"`
	order int64
}

// Stream is a priority as it stands: its part of the usage, and its
// items that are not done or dropped, in the order they are to be taken.
type Stream struct {
	Priority
	Part  float64 `json:"part"` // of the usage, 0 to 1
	Items []Item  `json:"items"`
	Done  int     `json:"done"`
	// Recent are the latest items done, newest first, each with what it
	// ended with (its note).
	Recent []Item `json:"recent,omitempty"`
}

// View is every priority, the largest share first.
type View struct {
	Streams []Stream `json:"priorities"`
}

// Default is the priority that work naming none counts against: the one
// marked, else the first.
func (v View) Default() string {
	for _, s := range v.Streams {
		if s.Default {
			return s.Name
		}
	}
	if len(v.Streams) > 0 {
		return v.Streams[0].Name
	}
	return ""
}

// Store is what this needs from the log.
type Store interface {
	Claim(ctx context.Context, e dispatch.Event) (bool, error)
	EventsOfTypes(ctx context.Context, after int64, types []string, limit int) ([]dispatch.Record, error)
}

// Service keeps the priorities.
type Service struct {
	Store Store
	Now   func() time.Time
	// Adders are the agents the installation lets add items on the
	// owner's behalf, each with how many it may add in a day (ADR
	// 0095). Nobody unless named.
	Adders map[string]Grant
	// Strongest is the model the queue runs a hard item on: an agent's
	// item that names it is hard.
	Strongest string
	// Tiers are the installation's tiers, whose names an item may give
	// for its model (ADR 0106).
	Tiers                 modeltier.Set
	Router                *modeltier.Router
	DefaultTier, HardTier string
	// Session says whether a session is the calling agent's own, where
	// an agent names the session that adds an item; nil: not checked.
	Session func(ctx context.Context, c message.Caller, session string) error
	// RootOf is whose words the current turn of the session that adds an
	// item traces to (ADR 0127); nil: the owner's for his own,
	// else unknown.
	RootOf func(ctx context.Context, c message.Caller, session string) message.Request
	// Held says why an item that waits is not started now, where
	// something starts items by itself (the queue); empty when it would
	// be, or when nothing does.
	Held func(ctx context.Context, it Item) string
	// Stopping is told of an item that ran (started, or failed) as it is
	// put back to wait or dropped, before that is recorded: the queue
	// cancels a task still open on it. An error refuses the change.
	Stopping func(ctx context.Context, it Item, to, by string) error
	// QueueAgent is the agent the queue sends an item to that names
	// none. Empty: no queue runs.
	QueueAgent string
	// QueueAgents are the agents an item may name (queue.agents, ADR
	// 0117), QueueAgent among them; an item the queue started is the
	// work of the agent it was sent to, while that agent is listed here.
	QueueAgents []string
	// Tasks says whether an agent's runs are tasks (lifecycle: sessions,
	// ADR 0099), which an item's budget bounds; an item with a budget for
	// another agent is refused. Nil: any agent's are.
	Tasks func(agent string) bool
	// Writers are, for each agent, the agents that may write to it
	// (writtenBy, ADR 0047): an agent adds an item only for itself or an
	// agent whose writtenBy names it (ADR 0115).
	Writers map[string][]string
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,40}$`)

func who(c message.Caller) string {
	switch {
	case c.Owner:
		return message.Owner
	case c.Host:
		return "place/" + c.Agent
	}
	return "agent/" + c.Agent
}

// owns says whether the caller speaks for the owner: the owner, or a
// session on the owner's own machine, which is where he says in plain
// words what the usage is for.
func owns(c message.Caller) bool { return c.Owner || c.Host }

// ByQueue is the name the queue changes items under (ChangeAs).
const ByQueue = "the queue"

// ownWork says whether an agent, by its name as who, may say it started
// or finished an item (to): start one that waits that it added itself, or
// any that waits where no queue runs; finish one it started, or one the
// queue started and sent to it. One that waits is never finished at once.
func (s *Service) ownWork(it Item, who, to string) bool {
	switch it.State {
	case Waiting:
		return to == Started && (it.AddedBy == who || s.QueueAgent == "")
	case Started:
		sent := s.sentTo(it)
		return it.By == who || (it.By == ByQueue && sent != "" && who == "agent/"+sent)
	}
	return false
}

// sentTo is the agent the queue sent a started item to, while the queue
// still sends to it: the agent recorded on the item, or for an item
// started before the queue recorded one, its one agent. Empty: none.
func (s *Service) sentTo(it Item) string {
	agent := it.SentTo
	if agent == "" {
		agent = s.QueueAgent
	}
	if agent == "" || (agent != s.QueueAgent && !slices.Contains(s.QueueAgents, agent)) {
		return ""
	}
	return agent
}

// mayGive says whether an agent may add an item for another: itself, or
// one whose writtenBy names it (ADR 0115).
func (s *Service) mayGive(from, to string) bool {
	return to == "" || from == to || slices.Contains(s.Writers[to], from)
}

// queueAgents are the agents the queue sends to, its default first.
func (s *Service) queueAgents() []string {
	out := []string{s.QueueAgent}
	for _, a := range s.QueueAgents {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

func orElse(s, alt string) string {
	if s == "" {
		return alt
	}
	return s
}

func known(c message.Caller) bool { return owns(c) || (c.Agent != "" && c.Pod != "") }

// Grant is how many items an agent may add in any 24 hours, and how many
// of those may be hard (for the strongest model); Budget is the largest
// budget, in weighted tokens, of an item, top-level task or message's
// task it makes (addsBudget, ADR 0117), zero for no ceiling.
type Grant struct {
	Items  int   `json:"items"`
	Hard   int   `json:"hard,omitempty"`
	Budget int64 `json:"budget,omitempty"`
}

// DefaultMessageBudget is a message's task's budget where the
// installation names none (sessions.messageBudget).
const DefaultMessageBudget = 20_000_000

// Capped is the budget an agent with this grant gives what it makes,
// having asked for asked (zero: none): refused past the ceiling, and the
// ceiling where it asked none (ADR 0120). With no
// ceiling it is what was asked, and the caller gives the message budget.
// The error is the refusal's words, for the caller to wrap.
func (g Grant) Capped(asked int64) (int64, error) {
	if g.Budget <= 0 {
		return asked, nil
	}
	if asked > g.Budget {
		return 0, fmt.Errorf("a budget of %d weighted tokens is more than the installation lets this agent give what it makes on the owner's behalf (addsBudget: %d); name less, or ask the owner", asked, g.Budget)
	}
	if asked == 0 {
		return g.Budget, nil
	}
	return asked, nil
}

// strong says whether an item is for the strongest model: marked hard,
// or naming the model of the strongest tier (ADR 0148, decision 1: no
// family's word makes it so).
func (s *Service) strong(hard bool, model string) bool {
	model = strings.TrimPrefix(model, "-")
	return hard || message.SameModel(model, s.Strongest)
}

// countsHard uses the original decision where available. Older fixed
// assignments may have a stale model after a rename. Reserve a place
// if their tier now names the strongest, without authorizing a change.
func (s *Service) countsHard(it Item) bool {
	if it.Split != nil {
		return it.Split.Hard
	}
	if it.HardRequest != nil {
		return *it.HardRequest
	}
	return s.strong(it.Hard, it.Model) || it.Tier != "" && s.strong(false, s.Tiers[it.Tier].Model)
}

// tierOf reads a tier's name given for an item, as its Tier or its Model:
// Model becomes the tier's model and Effort its effort, unless one was
// said, and Tier the name. A model named is no tier.
//
// The item's harness is its tier's, and an item on a harness its run is
// not built on yet is refused (ADR 0148, decision 1): its run is a task's
// session or a message run, whichever its agent's work is (agent: the
// one it names, else the one it was named for, else the queue's).
func (s *Service) tierOf(ch *Change, agent string) error {
	ch.HarnessName = ""
	if err := s.resolveTier(ch); err != nil {
		return err
	}
	if ch.ID == "" || ch.Model != "" {
		k := s.Tiers.Harness(ch.Tier)
		if ch.Agent != "" {
			agent = ch.Agent
		}
		if agent == "" {
			agent = s.QueueAgent
		}
		start := harness.TaskSession
		if s.Tasks != nil && agent != "" && !s.Tasks(agent) {
			start = harness.Job
		}
		if err := harness.Refused(k, start); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		ch.HarnessName = string(k)
	}
	return nil
}

func (s *Service) resolveTier(ch *Change) error {
	if ch.Tier != "" {
		if err := s.Tiers.Known(ch.Tier); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		if ch.Model != "" && ch.Model != ch.Tier && !modeltier.SameModel(ch.Model, s.Tiers[ch.Tier].Model) {
			return fmt.Errorf("%w: name a tier or a model, not both", ErrInvalid)
		}
		ch.Model = ch.Tier
	}
	if strings.HasPrefix(ch.Model, "-") {
		ch.Tier = ""
		return nil
	}
	model, effort, tier := s.Tiers.Resolve(ch.Model)
	ch.Model, ch.Tier = model, tier
	if tier != "" && ch.Effort == "" {
		ch.Effort = effort
	}
	return nil
}

// AddedOnBehalf says whether an item was added by an agent on the owner's
// behalf, not by the owner or his machine.
func (it Item) AddedOnBehalf() bool { return strings.HasPrefix(it.AddedBy, "agent/") }

// AddedByWords is who added an item, said for a person: "agent platform
// (session 1234abcd)".
func (it Item) AddedByWords() string {
	s := "agent " + strings.TrimPrefix(it.AddedBy, "agent/")
	if it.AddedSession != "" {
		id := it.AddedSession
		if len(id) > 8 {
			id = id[:8]
		}
		s += " (session " + id + ")"
	}
	return s
}

type state struct {
	streams map[string]*Priority
	items   map[string]*Item
	count   map[string]int // items ever added, by priority
	seq     int64
}

func (s *Service) fold(ctx context.Context) (*state, error) {
	st := &state{streams: map[string]*Priority{}, items: map[string]*Item{}, count: map[string]int{}}
	var after int64
	for {
		recs, err := s.Store.EventsOfTypes(ctx, after, []string{TypePriority, TypeItem}, 1000)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			after, st.seq = r.Seq, r.Seq
			switch r.Type {
			case TypePriority:
				var p Priority
				if json.Unmarshal(r.Data, &p) != nil || p.Name == "" {
					continue
				}
				if p.Removed {
					delete(st.streams, p.Name)
					continue
				}
				if p.Default {
					for _, o := range st.streams {
						o.Default = false
					}
				}
				st.streams[p.Name] = &p
			case TypeItem:
				var c Change
				if json.Unmarshal(r.Data, &c) != nil || c.ID == "" {
					continue
				}
				it, ok := st.items[c.ID]
				if !ok {
					it = &Item{ID: c.ID, Priority: c.Priority, State: Waiting, Added: r.Time, AddedBy: c.Who, AddedSession: c.Session, Root: c.Root, order: r.Seq}
					st.items[c.ID] = it
					st.count[c.Priority]++
				}
				it.Changed = r.Time
				if c.Title != "" {
					it.Title = c.Title
				}
				if ok && c.Root != nil {
					// Its words changed by another than the owner's token
					// (Change): whose they are now is the weaker.
					was := message.Unknown("item " + it.ID + " was added before requests were recorded")
					if it.Root != nil {
						was = *it.Root
					}
					w := message.Weakest(was, *c.Root)
					it.Root = &w
				}
				if ok && c.Priority != "" {
					it.Priority = c.Priority
				}
				if c.Hard != nil {
					it.Hard = *c.Hard
				}
				if c.Model != "" {
					it.Model, it.Tier = strings.TrimPrefix(c.Model, "-"), c.Tier
					it.Split, it.TierAsked, it.TierAnswered = c.Split, c.TierAsked, c.TierAnswered
				}
				if !ok || c.Model != "" || c.Hard != nil {
					it.HardRequest = c.HardRequest
					if it.HardRequest == nil && it.Hard {
						it.HardRequest = new(true)
					}
					if !ok {
						it.chargedHard = s.countsHard(*it)
					}
				}
				if c.HarnessName != "" {
					it.HarnessName = c.HarnessName
				}
				if c.Effort != "" {
					it.Effort = c.Effort
					// Before the flag existed, a change without a tier
					// could only have obtained an effort explicitly.
					it.EffortOverride = c.EffortOverride || c.Tier == ""
				}
				if c.Kind != "" {
					it.Kind = c.Kind
				}
				if c.Scope != "" {
					it.Scope = c.Scope
				}
				if c.Agent != "" {
					it.Agent = c.Agent
				}
				if c.SentTo != "" {
					it.SentTo = c.SentTo
				}
				if c.Budget > 0 {
					it.Budget = c.Budget
				}
				if c.Note != "" {
					it.Note = c.Note
				}
				if c.State != "" {
					it.State, it.By = c.State, c.Who
				}
				if c.First {
					it.order = -r.Seq
				}
			}
		}
		if len(recs) < 1000 {
			return st, nil
		}
	}
}

// View is the priorities as they stand. Any caller the dispatcher knows
// may read them: a session is told what its work counts against.
func (s *Service) View(ctx context.Context, c message.Caller) (View, error) {
	if !known(c) {
		return View{}, fmt.Errorf("%w: the priorities are read by the owner, the owner's machine and agents in their pods", ErrForbidden)
	}
	st, err := s.fold(ctx)
	if err != nil {
		return View{}, err
	}
	v := st.view()
	if s.Held != nil {
		for i := range v.Streams {
			for j, it := range v.Streams[i].Items {
				if it.State == Waiting {
					v.Streams[i].Items[j].Held = s.Held(ctx, it)
				}
			}
		}
	}
	return v, nil
}

func (st *state) view() View {
	var v View
	var sum float64
	for _, p := range st.streams {
		sum += p.Share
	}
	for _, p := range st.streams {
		x := Stream{Priority: *p, Items: []Item{}}
		if sum > 0 {
			x.Part = p.Share / sum
		}
		for _, it := range st.items {
			if it.Priority != p.Name {
				continue
			}
			switch it.State {
			case Done:
				x.Done++
				x.Recent = append(x.Recent, *it)
			case Dropped:
			default:
				x.Items = append(x.Items, *it)
			}
		}
		// What was put first latest comes first; the rest as added.
		sort.Slice(x.Items, func(i, j int) bool {
			a, b := x.Items[i].order, x.Items[j].order
			if (a < 0) != (b < 0) {
				return a < 0
			}
			return a < b
		})
		sort.Slice(x.Recent, func(i, j int) bool { return x.Recent[i].Changed.After(x.Recent[j].Changed) })
		if len(x.Recent) > 5 {
			x.Recent = x.Recent[:5]
		}
		v.Streams = append(v.Streams, x)
	}
	sort.Slice(v.Streams, func(i, j int) bool {
		if v.Streams[i].Share != v.Streams[j].Share {
			return v.Streams[i].Share > v.Streams[j].Share
		}
		return v.Streams[i].Name < v.Streams[j].Name
	})
	return v
}

// Set makes or changes a priority, or removes it. Only the owner's: what
// the usage is for is his to say.
func (s *Service) Set(ctx context.Context, c message.Caller, p Priority) (View, error) {
	if !owns(c) {
		return View{}, fmt.Errorf("%w: a priority and its share are set by the owner or a session on the owner's machine; %s is neither", ErrForbidden, who(c))
	}
	if !nameRe.MatchString(p.Name) {
		return View{}, fmt.Errorf("%w: a priority's name is lower-case letters, digits and dashes, 2 to 41 of them", ErrInvalid)
	}
	st, err := s.fold(ctx)
	if err != nil {
		return View{}, err
	}
	old, exists := st.streams[p.Name]
	switch {
	case p.Removed && !exists:
		return View{}, fmt.Errorf("%w: no priority %s", ErrNotFound, p.Name)
	case p.Removed:
		for _, it := range st.items {
			if it.Priority == p.Name && (it.State == Waiting || it.State == Started) {
				return View{}, fmt.Errorf("%w: %s has items that are not done; move or drop them first (%s)", ErrInvalid, p.Name, it.ID)
			}
		}
	case p.Share < 0 || p.Share > 1000:
		return View{}, fmt.Errorf("%w: a share is a number from 0 to 1000; a priority's part is its share of the sum", ErrInvalid)
	case exists:
		if p.Note == "" {
			p.Note = old.Note
		}
		p.Default = p.Default || old.Default
	}
	p.Who = who(c)
	if err := s.record(ctx, TypePriority, p.Name, st.seq, p); err != nil {
		return View{}, err
	}
	return s.View(ctx, c)
}

// Change adds an item or changes one. Adding, moving and dropping are
// the owner's; an agent in its pod may say it started or finished one.
func (s *Service) Change(ctx context.Context, c message.Caller, ch Change) (Item, error) {
	return s.change(ctx, c, who(c), ch)
}

// ChangeAs is a change the dispatcher itself makes, with the owner's
// rights, under the name given: the queue, which starts and ends items.
func (s *Service) ChangeAs(ctx context.Context, by string, ch Change) (Item, error) {
	return s.change(ctx, message.Caller{Owner: true}, by, ch)
}

func (s *Service) change(ctx context.Context, c message.Caller, by string, ch Change) (Item, error) {
	if !known(c) {
		return Item{}, fmt.Errorf("%w: %s is not known to the dispatcher", ErrForbidden, who(c))
	}
	st, err := s.fold(ctx)
	if err != nil {
		return Item{}, err
	}
	ch.Who = by
	ch.HardRequest = nil
	ch.Split, ch.TierAsked, ch.TierAnswered = nil, "", "" // dispatcher only
	explicitEffort := ch.Effort
	ch.EffortOverride = explicitEffort != ""
	ch.Root = nil // the dispatcher's to say, as an item is added
	switch ch.State {
	case "", Waiting, Started, Done, Dropped, Failed:
	default:
		return Item{}, fmt.Errorf("%w: an item is %s, %s, %s, %s or %s", ErrInvalid, Waiting, Started, Done, Failed, Dropped)
	}
	if ch.Kind != "" && !message.KindRe.MatchString(ch.Kind) {
		return Item{}, fmt.Errorf("%w: a kind is a short lowercase word (letters, digits and dashes, at most 32)", ErrInvalid)
	}
	if !Efforts[ch.Effort] {
		return Item{}, fmt.Errorf("%w: an effort is low, medium, high, xhigh or max", ErrInvalid)
	}
	named := ""
	if it, ok := st.items[ch.ID]; ok && ch.ID != "" {
		named = it.Agent
	}
	if err := s.tierOf(&ch, named); err != nil {
		return Item{}, err
	}
	if ch.Scope = strings.TrimSpace(ch.Scope); ch.Scope != "" {
		if ch.ID != "" {
			return Item{}, fmt.Errorf("%w: an item's scope is named when it is added", ErrInvalid)
		}
		tag, err := scopetag.Repo(ch.Scope)
		if err != nil {
			return Item{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		ch.Scope = tag
	}
	if ch.Priority != "" {
		if _, ok := st.streams[ch.Priority]; !ok {
			return Item{}, fmt.Errorf("%w: no priority %s", ErrNotFound, ch.Priority)
		}
	}
	if ch.Budget < 0 {
		return Item{}, fmt.Errorf("%w: a budget is a number of weighted tokens", ErrInvalid)
	}
	if ch.SentTo != "" && ch.ID == "" {
		return Item{}, fmt.Errorf("%w: only the queue says where it sent an item, as it starts it", ErrInvalid)
	}
	if ch.Budget > 0 && ch.ID == "" && s.Tasks != nil {
		// A budget bounds a task; a job agent's run has none.
		if to := orElse(strings.TrimSpace(ch.Agent), s.QueueAgent); to != "" && !s.Tasks(to) {
			return Item{}, fmt.Errorf("%w: agent %s's runs are not tasks (lifecycle: sessions on its entry), so a budget would bound nothing; its run is bounded by its own budgetUSD and proxyLimit. Add it without --budget", ErrInvalid, to)
		}
	}
	if ch.Agent = strings.TrimSpace(ch.Agent); ch.Agent != "" && ch.ID == "" {
		if s.QueueAgent == "" {
			return Item{}, fmt.Errorf("%w: no queue runs here, so nothing sends an item to an agent; add it without --agent", ErrInvalid)
		}
		if ch.Agent != s.QueueAgent && !slices.Contains(s.QueueAgents, ch.Agent) {
			return Item{}, fmt.Errorf("%w: the queue does not send items to agent %s; it sends them to %s (queue.agents)", ErrInvalid, ch.Agent, strings.Join(s.queueAgents(), ", "))
		}
	}
	if ch.ID == "" || ch.Model != "" || ch.Hard != nil {
		hard := ch.Hard != nil && *ch.Hard
		model := ch.Model
		if it := st.items[ch.ID]; it != nil {
			if ch.Hard == nil {
				hard = it.Hard
			}
			model = orElse(model, it.Model)
		}
		ch.HardRequest = new(s.strong(hard, model))
	}
	if ch.ID == "" {
		// Whose words it traces to (ADR 0127), before the
		// session the owner's machine named is let go.
		r := s.rootOf(ctx, c, ch.Session)
		ch.Root = &r
		grant, adds := s.Adders[c.Agent]
		adds = adds && !owns(c) && grant.Items > 0
		if !owns(c) && !adds {
			return Item{}, fmt.Errorf("%w: what is to be done under a priority is said by the owner, a session on the owner's machine, or an agent the installation lets add items (addsItems on its entry); %s is none of them", ErrForbidden, ch.Who)
		}
		if ch.Priority == "" || strings.TrimSpace(ch.Title) == "" {
			return Item{}, fmt.Errorf("%w: a new item needs a priority and a title", ErrInvalid)
		}
		if len(ch.Title) > 2000 {
			return Item{}, fmt.Errorf("%w: a title is at most 2000 bytes; put more where the work is described and name that", ErrInvalid)
		}
		if adds {
			if ch.First {
				return Item{}, fmt.Errorf("%w: an agent's item goes after the others of its priority; the order is the owner's (priority first ID)", ErrForbidden)
			}
			if ch.Session != "" && s.Session != nil {
				if err := s.Session(ctx, c, ch.Session); err != nil {
					return Item{}, fmt.Errorf("%w: %v", ErrForbidden, err)
				}
			}
			to := orElse(ch.Agent, s.QueueAgent)
			if !s.mayGive(c.Agent, to) {
				return Item{}, fmt.Errorf("%w: %s adds an item only for itself or an agent whose writtenBy names it, and agent %s's does not (ADR 0115); add it for another agent, or ask the owner", ErrForbidden, ch.Who, to)
			}
			// It goes where it was let go, whatever the default is when it
			// starts.
			ch.Agent = to
			hard := *ch.HardRequest
			if hard && grant.Hard <= 0 {
				return Item{}, fmt.Errorf("%w: %s may not add an item for the strongest model (--hard, or --model naming it): the installation gives it no hard items (addsHardItems on its entry). Add it without, or ask the owner", ErrForbidden, ch.Who)
			}
			since, n, nHard := s.now().Add(-24*time.Hour), 0, 0
			for _, it := range st.items {
				if it.AddedBy == ch.Who && it.Added.After(since) {
					n++
					// The assignment may name a strongest model
					// that the maker never requested (or vice versa).
					if it.chargedHard || s.countsHard(*it) {
						nHard++
					}
				}
			}
			if n >= grant.Items {
				return Item{}, fmt.Errorf("%w: %s has added %d items in the last 24 hours, as many as the installation lets it (addsItems: %d)", ErrForbidden, ch.Who, n, grant.Items)
			}
			if hard && nHard >= grant.Hard {
				return Item{}, fmt.Errorf("%w: %s has added %d items for the strongest model in the last 24 hours, as many as the installation lets it (addsHardItems: %d); add it without --hard, or ask the owner", ErrForbidden, ch.Who, nHard, grant.Hard)
			}
			// Within its ceiling (addsBudget, ADR 0117), for an agent whose
			// runs are tasks: a job agent's run has no budget to give.
			if to == "" || s.Tasks == nil || s.Tasks(to) {
				if ch.Budget, err = grant.Capped(ch.Budget); err != nil {
					return Item{}, fmt.Errorf("%w: %v", ErrForbidden, err)
				}
			}
			if err := s.record(ctx, TypeAdds, ch.Who, st.seq, struct{}{}); err != nil {
				return Item{}, err
			}
		} else {
			ch.Session = ""
		}
		if s.Router != nil && !ch.FixedTier && (ch.Tier != "" || ch.Model == "" || s.strong(false, ch.Model)) {
			asked := ch.Tier
			if asked == "" {
				asked = s.DefaultTier
				if *ch.HardRequest {
					asked = s.HardTier
				}
			}
			agent := orElse(ch.Agent, s.QueueAgent)
			start := harness.TaskSession
			if s.Tasks != nil && !s.Tasks(agent) {
				start = harness.Job
			}
			forbidden := ""
			if adds && !*ch.HardRequest {
				forbidden = s.Strongest
			}
			if asked != "" {
				choice, release, err := s.Router.Choose(ctx, agent, asked, explicitEffort, start, forbidden)
				if err != nil {
					return Item{}, err
				}
				defer release()
				if choice != nil {
					choice.Hard = *ch.HardRequest
					if choice.Hard {
						hard := true
						ch.Hard = &hard
					}
					ch.Split, ch.TierAsked, ch.TierAnswered = choice, asked, choice.Answered
					ch.Tier = choice.Answered
					side := s.Tiers[ch.Tier]
					ch.Model, ch.Effort, ch.HarnessName = side.Model, orElse(explicitEffort, side.Effort), string(s.Tiers.Harness(ch.Tier))
				}
			}
		}
		ch.ID = fmt.Sprintf("%s-%d", ch.Priority, st.count[ch.Priority]+1)
		ch.State = ""
	} else {
		it, ok := st.items[ch.ID]
		if !ok {
			return Item{}, fmt.Errorf("%w: no item %s", ErrNotFound, ch.ID)
		}
		if strings.TrimSpace(ch.Title) != "" && !c.Owner {
			// New words by anyone but his token: the item is theirs too,
			// the latest that is not his (ADR 0127).
			r := s.rootOf(ctx, c, ch.Session)
			ch.Root = &r
		}
		ch.Session = ""
		if ch.Budget != 0 {
			return Item{}, fmt.Errorf("%w: an item's budget is named when it is added", ErrInvalid)
		}
		if ch.Agent != "" {
			return Item{}, fmt.Errorf("%w: an item's agent is named when it is added", ErrInvalid)
		}
		// The queue records the agent it sends an item to as it starts it.
		if ch.SentTo != "" && (by != ByQueue || ch.State != Started) {
			return Item{}, fmt.Errorf("%w: only the queue says where it sent an item, as it starts it", ErrInvalid)
		}
		bare := ch.Priority == "" && ch.Title == "" && ch.Hard == nil && ch.Model == "" && ch.Effort == "" && ch.Kind == "" && !ch.First
		onlyState := bare && (ch.State == Started || ch.State == Done)
		// An agent may take back an item it added, while it waits.
		takesBack := bare && ch.State == Dropped && it.State == Waiting && it.AddedBy == ch.Who && it.AddedOnBehalf()
		if !owns(c) && !onlyState && !takesBack {
			return Item{}, fmt.Errorf("%w: an agent may say it started or finished an item, and drop one it added that waits; the rest is the owner's. %s is an agent", ErrForbidden, ch.Who)
		}
		if !owns(c) && onlyState && !s.ownWork(*it, ch.Who, ch.State) {
			return Item{}, fmt.Errorf("%w: item %s is %s (by %s); an agent says it started or finished its own work only: it starts one it added, or any where no queue runs, and finishes one it started or the queue sent it", ErrForbidden, it.ID, it.State, orElse(it.By, "nobody"))
		}
		if ch.State == it.State {
			ch.State = ""
		}
		if s.Stopping != nil && (it.State == Started || it.State == Failed) && (ch.State == Waiting || ch.State == Dropped) {
			if err := s.Stopping(ctx, *it, ch.State, ch.Who); err != nil {
				return Item{}, err
			}
		}
	}
	if err := s.record(ctx, TypeItem, ch.ID, st.seq, ch); err != nil {
		return Item{}, err
	}
	st, err = s.fold(ctx)
	if err != nil {
		return Item{}, err
	}
	return *st.items[ch.ID], nil
}

// record appends one event after the log's seq as it was read: two
// changes made of the same reading are one, and the second is told.
func (s *Service) record(ctx context.Context, typ, subject string, seq int64, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	ok, err := s.Store.Claim(ctx, dispatch.Event{ID: fmt.Sprintf("%s/%s/%d", typ, subject, seq), Type: typ, Source: "dispatcher", Subject: subject, Time: s.now(), Data: b})
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: %s was changed by another at the same moment; look and say again", ErrInvalid, subject)
	}
	return nil
}

// rootOf is whose words an item added by the caller traces to: the
// owner's for his; for one his machine or an agent adds, the current turn
// of the session it names, where that session is the caller's own.
func (s *Service) rootOf(ctx context.Context, c message.Caller, session string) message.Request {
	now := s.now()
	if c.Owner {
		return message.OwnerToken(now)
	}
	if session != "" && s.Session != nil {
		if err := s.Session(ctx, c, session); err != nil {
			session = ""
		}
	}
	if s.RootOf != nil {
		return s.RootOf(ctx, c, session)
	}
	return message.Unknown("what began the turn that added it is not known here")
}
