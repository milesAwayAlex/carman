package records

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/budget"
	"carman/internal/dispatch/message"
	"carman/internal/harness"
	"carman/internal/modeltier"
	"carman/internal/scopetag"
)

// Service keeps the records and says who may change them.
type Service struct {
	Store Store
	Now   func() time.Time
	// AwaitingTurn and ConfirmTurn read and confirm a session's typed
	// turn that awaits a key of its terminal (messaging's AwaitingTurn
	// and ConfirmTyped; ADR 0127). Nil: no turn awaits one.
	AwaitingTurn func(ctx context.Context, session string) (at time.Time, root string, ok bool, err error)
	ConfirmTurn  func(ctx context.Context, session string, at time.Time, root string) (bool, error)
	// Creators are the agents that may create top-level tasks on the
	// owner's behalf, each with how many in a day and how many of those
	// for the strongest model: the grant of addsItems and addsHardItems
	// on an agent's entry (ADR 0095). Nobody unless named; the owner and
	// his machine always may.
	Creators map[string]budget.Grant
	// Strong says whether a model is the strongest, which a grant's hard
	// count bounds; nil: none is.
	Strong func(model string) bool
	// HardChildren is how many children on the strongest model each
	// agent's sessions may make in any 24 hours beyond what each task
	// may (HardPerTask): the grant of hardChildren on its entry; none
	// unless named. The owner's and his machine's are not counted.
	HardChildren map[string]int
	// HardPerTask is how many children on the strongest model each task
	// not itself on it may make with no grant, to decide what its
	// session could not after gathering data (sessions.hardChildren; 1
	// when zero, none when negative). The owner raises a task's.
	HardPerTask int
	// Strongest is the strongest model's name, which a decision child
	// (NewTask.Decide) runs on; empty: none is named.
	Strongest     string
	StrongestTier string // strongest tier name, when configured as a tier
	// Tiers are the installation's tiers: a tier's name given for a task
	// stands for its model and effort (ADR 0106).
	Tiers  modeltier.Set
	Router *modeltier.Router
	// WarnAt is the share of a budget, or of the time to a deadline, at
	// which a task's session is told how much is left (80 when zero).
	WarnAt int
	// MaxChildren is how many children one task may have, all it ever
	// had counted (10 when zero); the owner or its parent's session
	// raises a task's (Task.ChildLimit).
	MaxChildren int
	// MaxLive is how many sessions of one agent may hold a pod (on the
	// tier pod or held) at once (5 when zero). Past it a new task waits
	// for room, and a wake is not started yet.
	MaxLive int
	// MaxLiveOf is, for an agent whose entry sets one (maxLive), its own
	// number of sessions with a pod at once, in place of MaxLive.
	MaxLiveOf map[string]int
	// MessageBudget is the budget, in weighted tokens, of a task the
	// dispatcher makes of a message, and of any task made by anyone but
	// the owner that names none and has no parent's to draw on (20M when
	// zero).
	MessageBudget int64
	// Writers are, for each agent, the agents that may write to it
	// (writtenBy; ADR 0047). A session makes children for its own agent,
	// or for one whose list names its agent (ADR 0115).
	Writers map[string][]string
	// FollowUpBudget is what one follow-up to a session of a finished
	// task may spend, in weighted tokens, from its start (5M when zero);
	// past it the dispatcher ends it and stops the session's pod.
	FollowUpBudget int64
	// Agents says whether an agent runs its sessions under the lifecycle
	// (lifecycle: sessions on its entry); nil takes any agent.
	Agents func(name string) bool
	// Attended are the attended agents (lifecycle: attended, ADR 0118),
	// each with the node directories a conversation's directory may be
	// in: their top-level tasks are the owner's conversations.
	Attended map[string][]string
	// AttendedDefault is the attended agent `carman go --new` takes
	// without --in (sessions.attended.default), or "".
	AttendedDefault string
	// SessionOf checks a session an agent names against what messaging
	// knows of it (messages.Act): its agent's, and not running in another
	// pod. Known says messaging knows it; a session of these records it
	// may not know yet, any other it must. Nil does not check.
	SessionOf func(ctx context.Context, c message.Caller, session string) (known bool, err error)
	// Grace is how long a child whose parent finished goes on before the
	// reconciler cancels it, so that the owner may take it (10 minutes
	// when zero).
	Grace time.Duration
	// StalledAfter is how long an unfinished task may go with nothing
	// happening to it before the owner's view shows it stalled (2 hours
	// when zero).
	StalledAfter time.Duration
	// Starter starts a task's first session, once the task is recorded
	// (the runner); nil starts none.
	Starter Starter
	// Tell sends a message from the dispatcher itself: a child's end to
	// its parent's session. Nil tells nobody.
	Tell func(ctx context.Context, to, body string) error
	// TellFor sends as Tell does, a notice an agent's own command caused
	// (an ask, a parent's extend): a run it starts counts against countsAs
	// (ADR 0120). It says why the limit held it, or "". An ask carries
	// itself in parts too, for the owner's notice of it; nil otherwise.
	// Nil: Tell, counted against nobody.
	TellFor func(ctx context.Context, to, body, countsAs string, ask *message.Ask) (string, error)
	// TellIfRunning sends a message from the dispatcher that never waits:
	// a top-level task's end to the session that made it, or added its
	// item (ADR 0117). One not running is not told. Nil tells nobody.
	TellIfRunning func(ctx context.Context, to, body string) error
	// TellCarrying sends a message from the dispatcher that carries a
	// request (ADR 0127): a child's end to its parent's session,
	// the child's own; with ifRunning, a top-level task's end to the
	// session that made it, never waiting. Nil: Tell and TellIfRunning,
	// which carry none.
	TellCarrying func(ctx context.Context, to, body string, r message.Request, ifRunning bool) error
	// OwnRequest is whose words a session's current turn traces to, as
	// messaging has the turn, given what these records know a session of
	// a task works on (base; nil for a session of no task) (messages'
	// OwnRequestOf). Nil: what these records know alone.
	OwnRequest func(ctx context.Context, c message.Caller, session string, base *message.Base) message.Request
	// Carried is what the turns of a session took in since it started,
	// but its task's own message (own) (messages' CarriedOf): a task's
	// end, and the session that takes a task over, carry it. Nil: not
	// known, which is never the owner's.
	Carried func(ctx context.Context, session, own string) ([]message.Request, error)
	// Standing says whether an agent is a standing one (interactive, in a
	// pod of a StatefulSet): its pod names its session to make a task
	// (ADR 0117). Nil asks none to.
	Standing func(ctx context.Context, agent string) (bool, error)
	// Waits says what a session waits on in messaging (messages' Waits):
	// a wake open, wakes lost, a message asked for it at a time. Nil says
	// nothing.
	Waits func(ctx context.Context, session string) (message.SessionWaits, error)
	// Queued says whether a message is an item of the owner's queue,
	// which reports a task of it that stalls itself. Nil says no.
	Queued func(ctx context.Context, message string) (bool, error)
	// Continued is told when a session takes over a task from one that
	// handed it over, so that messages that waited for the old one go on.
	Continued func(ctx context.Context, from, to string) error
	// HandoverAt is the compaction at which a session is asked to hand
	// its task over (2 when zero); HandoverWait how long it has to,
	// after which the dispatcher hands over with what it has (30 minutes
	// when zero).
	HandoverAt   int
	HandoverWait time.Duration
	// CutAfter is how long a session asked to hand over at a budget or a
	// deadline may go on in a turn before the dispatcher hands over for
	// it and stops its pod (5 minutes when zero).
	CutAfter time.Duration
	// MaxHandovers is how many hand-overs a task goes on from by itself
	// since the owner last let it; past it the task is escalated (5 when
	// zero).
	MaxHandovers int
	// Log says what went wrong where nobody is waiting on an answer.
	Log func(msg string, args ...any)
	// Kicks is told (without waiting) when a start or wake found room
	// that waits before it should have, for StartHeld at once rather than
	// at the minute (Kick); nil tells none.
	Kicks chan struct{}
}

// MessageWaits is what a session waits on in messaging (review M1, S1, S2).
func (s *Service) MessageWaits(ctx context.Context, session string) (message.SessionWaits, error) {
	if s.Waits == nil {
		return message.SessionWaits{}, nil
	}
	return s.Waits(ctx, session)
}

// QueuedTask says whether a task was made of an item of the owner's queue.
func (s *Service) QueuedTask(ctx context.Context, t Task) (bool, error) {
	if s.Queued == nil || t.Message == "" {
		return false, nil
	}
	return s.Queued(ctx, t.Message)
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) grace() time.Duration {
	if s.Grace > 0 {
		return s.Grace
	}
	return 10 * time.Minute
}

func (s *Service) maxChildren() int {
	if s.MaxChildren > 0 {
		return s.MaxChildren
	}
	return 10
}

// childrenCounted are the children counted against a task's limit: every
// child it ever had, so that cancelling frees no room; an owner's
// conversation, which never finishes, counts only those not yet ended,
// a child handed to the owner too (ADR 0119).
func childrenCounted(t Task, kids []Task) int {
	if !t.Conversation() {
		return len(kids)
	}
	n := 0
	for _, k := range kids {
		if !Finished(k.State) {
			n++
		}
	}
	return n
}

// childLimit is how many children a task may have.
func (s *Service) childLimit(t Task) int {
	if t.ChildLimit > 0 {
		return t.ChildLimit
	}
	return s.maxChildren()
}

// hardLimit is how many children on the strongest model a task may make
// with no grant: its own, raised by the owner, or the installation's,
// and none for a task on the strongest model itself.
func (s *Service) hardLimit(t Task) int {
	switch {
	case t.HardLimit > 0:
		return t.HardLimit
	case s.countsHard(t):
		return 0
	case s.HardPerTask < 0:
		return 0
	case s.HardPerTask == 0:
		return 1
	}
	return s.HardPerTask
}

func (s *Service) strong(model string) bool {
	return s.Strong != nil && model != "" && s.Strong(model)
}

func (s *Service) warnAt() int {
	if s.WarnAt > 0 && s.WarnAt < 100 {
		return s.WarnAt
	}
	return 80
}

// maxLive is how many sessions of the agent may hold a pod at once, and
// the setting that says so: its entry's maxLive, or sessions.maxLive.
func (s *Service) maxLive(agent string) (int, string) {
	if n := s.MaxLiveOf[agent]; n > 0 {
		return n, "maxLive on its entry"
	}
	if s.MaxLive > 0 {
		return s.MaxLive, "sessions.maxLive"
	}
	return 5, "sessions.maxLive"
}

func (s *Service) followUpBudget() int64 {
	if s.FollowUpBudget > 0 {
		return s.FollowUpBudget
	}
	return 5_000_000
}

func (s *Service) messageBudget() int64 {
	if s.MessageBudget > 0 {
		return s.MessageBudget
	}
	return budget.DefaultMessageBudget
}

// Room says whether a session of a task of the agent's may have a pod
// now, as a wait for room that begins now (behind every wait before it):
// ErrNoRoom, with why, when it may not.
func (s *Service) Room(ctx context.Context, agent, task string) error {
	return s.roomAt(ctx, agent, task, s.now(), false)
}

func (s *Service) stalledAfter() time.Duration {
	if s.StalledAfter > 0 {
		return s.StalledAfter
	}
	return 2 * time.Hour
}

// Starter starts a task's session: freezes its profile, calls
// StartSession, makes its volume and its pod.
type Starter interface {
	Begin(ctx context.Context, taskID string) (Session, error)
}

// Stopper ends the pods of a session that has ended (the runner deletes
// its pods). A Starter that is one is asked to, for the sessions of a task
// finished or cancelled, those that ended before with it (handed over)
// too; a session that finished its own task ends its pod when its turn
// is over.
type Stopper interface {
	Stop(ctx context.Context, sessionID string) error
}

func (s *Service) log(msg string, args ...any) {
	if s.Log != nil {
		s.Log(msg, args...)
	}
}

// actor is who acts: the caller, as the token says, and the task whose
// session it acts in, if it names one of these records' sessions.
type actor struct {
	who     string
	owns    bool // the owner or his machine
	session string
	task    string
	// dispatcher: the dispatcher itself acts, for onBehalf.
	dispatcher bool
	onBehalf   string
	// budgetDefault: the dispatcher gave the task the default budget.
	budgetDefault bool
	// rule: the dispatcher acts by a tier's else (ADR 0148, decision 12,
	// slice C8), the owner's word for that tier written in the
	// installation's definition: it moves as he may, and its moves count
	// toward the hand-overs' cap as a session's do.
	rule bool
}

// ByRule is who a move or a start by a tier's else is recorded as made by.
const ByRule = "dispatcher"

func who(c message.Caller) string {
	switch {
	case c.Owner:
		return message.Owner
	case c.Host:
		return "place/" + c.Agent
	}
	return "agent/" + c.Agent
}

func (s *Service) actor(ctx context.Context, c message.Caller, session string) (actor, error) {
	a := actor{who: who(c), owns: c.Owner || c.Host, session: session}
	if !a.owns && (c.Agent == "" || c.Pod == "") {
		return a, fmt.Errorf("%w: tasks are for the owner, his machine and agents in their pods, by the pod's own token", ErrForbidden)
	}
	if session == "" || c.Owner {
		a.session = ""
		return a, nil
	}
	ss, ok, err := s.Store.Session(ctx, session)
	if err != nil {
		return a, err
	}
	if ok {
		if ss.Agent != c.Agent || c.Host {
			return a, fmt.Errorf("%w: session %s is not %s's", ErrForbidden, short(session), a.who)
		}
		if !ss.Ended.IsZero() {
			return a, fmt.Errorf("%w: session %s has ended (%s); it acts on its task no more", ErrForbidden, short(session), ss.EndReason)
		}
		a.task = ss.Task
	}
	if s.SessionOf != nil {
		known, err := s.SessionOf(ctx, c, session)
		if err == nil && !known && !ok {
			err = fmt.Errorf("no session %s is known to the dispatcher", short(session))
		}
		if err != nil {
			return a, fmt.Errorf("%w: %v", ErrForbidden, err)
		}
	}
	return a, nil
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// NewTask is what Create is given.
type NewTask struct {
	Title  string `json:"title"`
	Brief  string `json:"brief,omitempty"`
	Done   string `json:"done,omitempty"`
	Agent  string `json:"agent,omitempty"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	// Tier is a tier's name, in place of Model: its model, and its effort
	// unless Effort says one. A tier's name given as Model is the same.
	Tier      string `json:"tier,omitempty"`
	FixedTier bool   `json:"fixed_tier,omitempty"`
	// Only the queue can supply a choice already made.
	Split *modeltier.Choice `json:"-"`
	// Resolved: Model and Effort are Tier's as the dispatcher resolved
	// them when the work was made (a queue's item); kept as they are,
	// though the tier has changed since (CreateAs only).
	Resolved       bool      `json:"-"`
	EffortOverride bool      `json:"-"` // a queue effort given explicitly
	HardRequest    *bool     `json:"-"` // the queue's grant decision, CreateAs only
	Budget         int64     `json:"budget,omitempty"`
	Deadline       time.Time `json:"deadline,omitzero"`
	// Parent is given by the owner or his machine to make a child; a
	// session of a task makes children of its own task without it.
	Parent string `json:"parent,omitempty"`
	// Top: a task's session with the grant makes a top-level task, not
	// a child of its own.
	Top bool `json:"top,omitempty"`
	// Session is the caller's own session, its claim.
	Session string `json:"session,omitempty"`
	// ID is chosen by the dispatcher itself (CreateAs), to make a task
	// once: asked again with the same ID, it gives the task made then.
	// Nobody else chooses one.
	ID string `json:"-"`
	// Message is the message the dispatcher makes it of (CreateAs only).
	Message string `json:"-"`
	// AddedBy and AddedSession: the agent (agent/NAME), and its session,
	// that added the queue's item it is made of on the owner's behalf
	// (CreateAs only; ADR 0117).
	AddedBy      string `json:"-"`
	AddedSession string `json:"-"`
	// Request is whose words it traces to, where the dispatcher made it
	// of something that says (a message, an item of the queue; CreateAs
	// and CreateFor only); else the records work it out (ADR
	// 0127).
	Request *message.Request `json:"-"`
	// Routine and Scheduled: the routine a schedule's tick runs in it, and
	// that tick's task of the dispatcher (CreateAs only).
	Routine   string `json:"-"`
	Scheduled string `json:"-"`
	// RunFor: its deadline is this long after its first session's start,
	// set then (CreateAs only, with no Deadline; Task.RunFor).
	RunFor time.Duration `json:"-"`
	// Decide makes a decision child: on the strongest model, given in its
	// brief the data its parent's session gathered, to decide what that
	// session could not; it decides, or escalates to the owner.
	Decide bool `json:"decide,omitempty"`
	// Follows is a finished task this one goes on from: new work asked of
	// it after it finished (ADR 0101).
	Follows string `json:"follows,omitempty"`
	// Scope is the repository its sessions' memory is about, as `cmem
	// scope` names it; empty: its parent's, or the one it follows, or
	// its agent's (ADR 0111).
	Scope string `json:"scope,omitempty"`
	// Name and Dir: an owner's conversation's name and its sessions'
	// working directory (Open only; ADR 0118).
	Name string `json:"-"`
	Dir  string `json:"-"`
}

// tierOf reads a tier's name given for a task, as its Tier or its Model:
// Model becomes the tier's model and Effort its effort, unless one was
// said; the tier's name is what the task records it was asked for.
func (s *Service) tierOf(in *NewTask) (string, error) {
	if in.Resolved && in.Tier != "" && in.Model != "" {
		// Work already made keeps the model and effort it was given.
		return in.Tier, nil
	}
	if in.Tier != "" {
		if err := s.Tiers.Known(in.Tier); err != nil {
			return "", fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		if in.Model != "" && in.Model != in.Tier && !modeltier.SameModel(in.Model, s.Tiers[in.Tier].Model) {
			return "", fmt.Errorf("%w: name a tier or a model, not both", ErrInvalid)
		}
		in.Model = in.Tier
	}
	model, effort, tier := s.Tiers.Resolve(in.Model)
	in.Model = model
	if tier != "" && in.Effort == "" {
		in.Effort = effort
	}
	return tier, nil
}

// harnessNamed is a task's harness where it names a tier or a model: the
// tier's, the first harness for a model named directly; nothing where it
// names neither, and takes its agent's own, which its session's start
// says (its profile's harness_name, from the entry's tier).
func harnessNamed(k harness.Kind, tier, model string) string {
	if tier == "" && model == "" {
		return ""
	}
	return string(k)
}

// refusedOn says why a task of the agent on harness k is not made: its
// sessions, or an attended agent's, are a kind of start not built on k
// (ADR 0148, decision 1); nil where they are.
func (s *Service) refusedOn(k harness.Kind, agent string) error {
	starts := []harness.Start{harness.TaskSession}
	if _, ok := s.Attended[agent]; ok {
		starts = append(starts, harness.Attended)
	}
	if err := harness.Refused(k, starts...); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return nil
}

// tierOfModel is the tier whose model a model is (the first by name), or
// nothing.
func (s *Service) tierOfModel(model string) string {
	for _, n := range s.Tiers.Names() {
		if modeltier.SameModel(s.Tiers[n].Model, model) {
			return n
		}
	}
	return ""
}

// DecisionDone is a decision child's done-criterion when none is given.
const DecisionDone = "The decision is made and given as the result's first line, with its reasons in the report; or, if it is the owner's to make, it is escalated to him with the question, the options and a recommendation."

// Create makes a task: top-level by the owner, his machine or an agent
// with the grant (on the owner's behalf), or a child of the task whose
// session asks, at most MaxDepth deep, its budget reserved out of what its
// parent has left (what it asks, at most all of it; half when it asks
// none) and its deadline no later than its parent's.
func (s *Service) Create(ctx context.Context, c message.Caller, in NewTask) (Task, error) {
	a, err := s.actor(ctx, c, in.Session)
	if err != nil {
		return Task{}, err
	}
	if !a.owns && a.session == "" && s.Standing != nil {
		// Its creator session is told of its end, and may cancel it: a
		// standing pod's sessions are many, and the pod is none of them.
		standing, err := s.Standing(ctx, c.Agent)
		if err != nil {
			// Not known: refused, as a standing pod's would be.
			return Task{}, fmt.Errorf("%w: whether agent %s is a standing agent could not be read (%v); a pod makes a task as one of its sessions: name it (--session ID, or DISPATCHER_SESSION or CLAUDE_CODE_SESSION_ID in its environment)", ErrForbidden, c.Agent, err)
		}
		if standing {
			return Task{}, fmt.Errorf("%w: agent %s is a standing agent, and its pod makes a task as one of its sessions: name it (--session ID, or DISPATCHER_SESSION or CLAUDE_CODE_SESSION_ID in its environment)", ErrForbidden, c.Agent)
		}
	}
	in.Message, in.AddedBy, in.AddedSession, in.Name, in.Dir = "", "", "", "", ""
	// Whose words it traces to: the caller's token, and what began its
	// session's turn (ADR 0127).
	r := s.RequestOf(ctx, c, a.session)
	in.Request = &r
	return s.create(ctx, a, c.Agent, in)
}

// CreateFor makes a task of a message an agent sent to another agent by
// name (ADR 0117): top-level, on the owner's behalf, made by the sender
// agent (agent/SENDER, its session as the creator's session) and counted
// in its grant's day of tasks, its budget within the grant's ceiling. An
// agent with no grant starts none; one starts no task of its own agent.
func (s *Service) CreateFor(ctx context.Context, sender, session string, in NewTask) (Task, error) {
	if sender == "" {
		return Task{}, fmt.Errorf("%w: a task has a creator", ErrInvalid)
	}
	if in.Agent == sender {
		return Task{}, fmt.Errorf("%w: %s", ErrForbidden, OwnAgentWords(sender))
	}
	in.Top, in.Parent, in.AddedBy, in.AddedSession, in.Name, in.Dir = false, "", "", "", "", ""
	a := actor{who: "agent/" + sender, session: session, dispatcher: true}
	if in.ID != "" {
		// Made already (a message routed again): counted when it was made,
		// and not refused now by a grant changed since.
		had, ok, err := s.Store.Task(ctx, in.ID)
		if err != nil {
			return Task{}, err
		}
		if ok && had.Creator == a.who {
			a.owns = true
		}
	}
	return s.create(ctx, a, sender, in)
}

// OwnAgentWords is why a session does not start a task of its own agent
// by a message to it (ADR 0117).
func OwnAgentWords(agent string) string {
	return fmt.Sprintf("a message from agent %s to agent/%s would start a new top-level task of its own agent, outside the task tree its work is in. "+
		"For more work make a child of your task (dispatcher task create); for a reminder, write to your own session (session/ID, `dispatcher send --at TIME session/ID`)", agent, agent)
}

// MayStart says why an agent may not start a top-level task by a message
// to another agent now (ADR 0117): it has no grant (addsItems), or has
// made as many as its grant lets it in the last 24 hours. Nil: it may.
func (s *Service) MayStart(ctx context.Context, agent string) error {
	who := "agent/" + agent
	grant := s.Creators[agent]
	if grant.Items <= 0 {
		return fmt.Errorf("%w: a message to an agent whose work is tasks starts a top-level task on the owner's behalf, which only the owner, his machine or an agent the installation lets add work (addsItems on its entry) may; %s is none of them. Write to one of its sessions (session/ID) about its task, or ask the owner", ErrForbidden, who)
	}
	return s.Store.Update(ctx, func(tx Tx) error {
		made, err := tx.MadeBy(who, tx.Now().Add(-24*time.Hour))
		if err != nil {
			return err
		}
		if len(made) >= grant.Items {
			return fmt.Errorf("%w: %s has made %d top-level tasks in the last 24 hours, as many as the installation lets it (addsItems: %d); a message to an agent whose work is tasks would make one more", ErrForbidden, who, len(made), grant.Items)
		}
		return nil
	})
}

// CreateAs makes a task for the dispatcher itself (a message to an agent
// under the lifecycle becomes a task): creator is the sender's address,
// onBehalf whom it is for; no grant is asked. One that gives no budget
// gets MessageBudget.
func (s *Service) CreateAs(ctx context.Context, creator, onBehalf string, in NewTask) (Task, error) {
	if creator == "" {
		return Task{}, fmt.Errorf("%w: a task has a creator", ErrInvalid)
	}
	in.Name, in.Dir = "", ""
	defaulted := in.Budget == 0
	if defaulted {
		in.Budget = s.messageBudget()
	}
	t, err := s.create(ctx, actor{who: creator, owns: true, dispatcher: true, onBehalf: onBehalf, budgetDefault: defaulted}, "", in)
	return t, err
}

func (s *Service) create(ctx context.Context, a actor, agent string, in NewTask) (Task, error) {
	if !a.dispatcher {
		in.ID = ""
	}
	t, err := s.record(ctx, a, agent, in)
	if errors.Is(err, errMadeAlready) {
		// Made before (a message routed again): its session is started
		// if it has none yet, and nothing more.
		if Finished(t.State) || t.State == Escalated || s.Starter == nil {
			return t, nil
		}
		err = nil
	}
	if err != nil || s.Starter == nil {
		return t, err
	}
	s.begin(ctx, t)
	if u, ok, err := s.Store.Task(ctx, t.ID); err == nil && ok {
		t = u
	}
	return t, nil
}

// begin starts a task's first session: past the agent's limit the task
// waits for room, and a start that fails otherwise escalates it.
func (s *Service) begin(ctx context.Context, t Task) bool {
	ss, err := s.Starter.Begin(ctx, t.ID)
	switch {
	case errors.Is(err, ErrNoRoom):
		why := strings.TrimPrefix(err.Error(), ErrNoRoom.Error()+": ")
		if _, err := s.SetStateAs(ctx, "dispatcher", t.ID, Waiting, WaitsRoom+why); err != nil {
			s.log("a task waiting for room was not set waiting", "task", t.ID, "error", err)
		}
		return false
	case err != nil:
		s.log("a task's first session did not start", "task", t.ID, "error", err)
		if _, err := s.SetStateAs(ctx, "dispatcher", t.ID, Escalated, "its first session did not start: "+err.Error()); err != nil {
			s.log("a task whose session did not start was not escalated", "task", t.ID, "error", err)
		}
		return false
	}
	if u, ok, err := s.Store.Task(ctx, t.ID); err == nil && ok && u.State == Waiting && strings.HasPrefix(u.Waits, WaitsRoom) {
		if _, err := s.SetStateAs(ctx, "dispatcher", t.ID, Open, ""); err != nil {
			s.log("a task that found room was not set open", "task", t.ID, "error", err)
		}
	}
	if t.Message != "" && ss.Seq <= 1 {
		// Its first session answers the message it was made of (one after
		// a hand-over has it in the hand-over).
		if _, err := s.SessionEvent(ctx, ss.ID, "wake", Wake{Kind: "message", Ref: t.Message, At: s.now()}, func(x *Session) error {
			for _, w := range x.Wakes {
				if w.Kind == "message" && w.Ref == t.Message {
					return nil
				}
			}
			x.Wakes = append(x.Wakes, Wake{Kind: "message", Ref: t.Message, At: s.now()})
			return nil
		}); err != nil {
			s.log("a task's message was not given to its first session", "task", t.ID, "message", t.Message, "error", err)
		}
	}
	return true
}

// StartHeld starts the tasks whose session waits for room while their
// agents have room, each agent's in its order of waits for room (ADR
// 0145), and gives how many it started. A held wake of a
// session before them keeps its place: they wait behind it.
func (s *Service) StartHeld(ctx context.Context) (int, error) {
	if s.Starter == nil {
		return 0, nil
	}
	open, err := s.Store.Tasks(ctx, TaskFilter{})
	if err != nil {
		return 0, err
	}
	var held, storage []Task
	for _, t := range open {
		switch {
		case waitsForRoom(t):
			held = append(held, t)
		case waitsForStorage(t) && heldOver(t):
			storage = append(storage, t)
		}
	}
	slices.SortStableFunc(held, func(a, b Task) int {
		if c := roomSinceOf(a).Compare(roomSinceOf(b)); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	full := map[string]bool{}
	n := 0
	for _, t := range held {
		if full[t.Agent] {
			continue
		}
		if err := s.roomAt(ctx, t.Agent, t.ID, roomSinceOf(t), true); err != nil {
			if !errors.Is(err, ErrNoRoom) {
				return n, err
			}
			// Those after it wait behind it.
			full[t.Agent] = true
			continue
		}
		if heldOver(t) {
			// Held after a hand-over: the next session takes it over.
			ok, err := s.continueWaiting(ctx, t.ID)
			if err != nil {
				s.log("a task held after a hand-over was not continued", "task", t.ID, "error", err)
			} else if ok {
				n++
			} else if u, found, err := s.Store.Task(ctx, t.ID); err == nil && found && waitsForRoom(u) {
				full[t.Agent] = true
			}
			continue
		}
		if s.begin(ctx, t) {
			n++
		} else if u, ok, err := s.Store.Task(ctx, t.ID); err == nil && ok && waitsForRoom(u) {
			full[t.Agent] = true
		}
	}
	// Held for their storage: each goes on once its step is done, as a
	// wait for room that begins then, behind those waiting before it; it
	// holds nobody's place meanwhile.
	for _, t := range storage {
		// Read first: one whose step still runs is not written to (a
		// write wakes the pool).
		if ss, ok, err := s.Store.Session(ctx, latest(t)); err == nil && ok && storageBusy(ss) {
			continue
		}
		ok, err := s.continueWaiting(ctx, t.ID)
		if err != nil {
			s.log("a task held for its storage was not continued", "task", t.ID, "error", err)
		} else if ok {
			n++
		}
	}
	return n, nil
}

func (s *Service) record(ctx context.Context, a actor, agent string, in NewTask) (Task, error) {
	in.Title = strings.TrimSpace(in.Title)
	in.Done = strings.TrimSpace(in.Done)
	explicitEffort := in.Effort
	tierAsked, terr := s.tierOf(&in)
	if terr != nil {
		return Task{}, terr
	}
	// The harness is its tier's (ADR 0148, decision 1), and a kind of
	// start not built on it is refused here, at its making.
	kind := s.Tiers.Harness(tierAsked)
	if err := s.refusedOn(kind, in.Agent); err != nil {
		return Task{}, err
	}
	if in.Decide {
		switch {
		case s.Strongest == "":
			return Task{}, fmt.Errorf("%w: the installation names no strongest model for a decision child", ErrInvalid)
		case in.Model != "" && !modeltier.SameModel(in.Model, s.Strongest):
			return Task{}, fmt.Errorf("%w: a decision child runs on the strongest model (%s); name no other", ErrInvalid, s.Strongest)
		case in.Top || (in.Parent == "" && a.task == ""):
			return Task{}, fmt.Errorf("%w: a decision child is a child, made by the session whose decision it is (or by the owner under a task)", ErrInvalid)
		case strings.TrimSpace(in.Brief) == "":
			return Task{}, fmt.Errorf("%w: a decision child is given what was gathered: the question, the options, the data and what you weighed, in its brief", ErrInvalid)
		}
		in.Model = s.Strongest
		if tierAsked == "" {
			tierAsked = s.tierOfModel(s.Strongest)
		}
		// On the strongest tier's harness, refused where not built.
		kind = s.Tiers.Harness(tierAsked)
		if err := s.refusedOn(kind, in.Agent); err != nil {
			return Task{}, err
		}
		if in.Done == "" {
			in.Done = DecisionDone
		}
	}
	if in.Done == "" && a.dispatcher {
		in.Done = "What the brief asks is done, and its sender is answered."
	}
	switch {
	case in.Done == "":
		return Task{}, fmt.Errorf("%w: a task says before work starts how it is known to be done (its done-criterion)", ErrInvalid)
	case in.Title == "" || strings.Contains(in.Title, "\n") || len(in.Title) > 200:
		return Task{}, fmt.Errorf("%w: a task needs a title of one line, at most 200 bytes; the rest goes in its brief", ErrInvalid)
	case len(in.Brief) > 32<<10 || len(in.Done) > 4<<10:
		return Task{}, fmt.Errorf("%w: a brief is at most 32 KiB and a done-criterion 4 KiB; put more in a file or a repository and name it", ErrInvalid)
	case (in.Split != nil || in.Resolved || explicitEffort == "") && !kind.TakesEffort(in.Effort):
		return Task{}, fmt.Errorf("%w: effort on %s must be one of %s", ErrInvalid, kind, strings.Join(harness.Efforts[kind], ", "))
	case in.Split == nil && !in.Resolved && explicitEffort != "" && !budget.Efforts[explicitEffort]:
		// Explicit overrides use the shared vocabulary. Tier defaults use the harness's.
		return Task{}, fmt.Errorf("%w: effort is low, medium, high, xhigh or max", ErrInvalid)
	case in.Budget < 0:
		return Task{}, fmt.Errorf("%w: a budget is a number of weighted tokens", ErrInvalid)
	}
	if strings.TrimSpace(in.Scope) != "" {
		tag, err := scopetag.Repo(in.Scope)
		if err != nil {
			return Task{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		in.Scope = tag
	} else {
		in.Scope = ""
	}
	in.Follows = strings.TrimSpace(in.Follows)
	if in.Follows != "" {
		f, ok, err := s.Store.Task(ctx, in.Follows)
		if err != nil {
			return Task{}, err
		}
		if !ok {
			return Task{}, fmt.Errorf("%w: task %s, which it follows", ErrNotFound, in.Follows)
		}
		if !Finished(f.State) {
			return Task{}, fmt.Errorf("%w: task %s is %s; a task follows a finished one (work on an open task is its own, or its child)", ErrInvalid, f.ID, f.State)
		}
		// New work on a finished task is about what it was about.
		if in.Scope == "" {
			in.Scope = f.Scope
		}
	}
	parent := in.Parent
	if parent != "" && !a.owns {
		if parent != a.task {
			return Task{}, fmt.Errorf("%w: an agent's session makes children of its own task only", ErrForbidden)
		}
	}
	if parent == "" && !in.Top {
		parent = a.task
	}
	now := s.now()
	id := in.ID
	if id == "" {
		id = newTaskID(now)
	}
	t := Task{ID: id, Title: in.Title, Brief: in.Brief, Done: in.Done, Creator: a.who,
		CreatorSession: a.session, Agent: in.Agent, Model: in.Model, Effort: in.Effort, TierAsked: tierAsked, HarnessName: harnessNamed(kind, tierAsked, in.Model), Budget: in.Budget,
		Deadline: in.Deadline.UTC(), Follows: in.Follows, Scope: in.Scope, Name: in.Name, Dir: in.Dir, State: Open, Depth: 1, Created: now, Changed: now, Decision: in.Decide}
	if a.dispatcher {
		t.OnBehalf, t.Message = a.onBehalf, in.Message
		t.Routine, t.Scheduled = in.Routine, in.Scheduled
		if in.RunFor > 0 && !in.Deadline.IsZero() {
			return Task{}, fmt.Errorf("%w: a task's time runs from its start or ends at a deadline, not both", ErrInvalid)
		}
		t.RunFor = max(in.RunFor, 0)
		t.AddedBy, t.AddedSession = in.AddedBy, in.AddedSession
	}
	t.Request = requestMade(a, in, now)
	granted := parent == "" && !a.owns
	grant := s.Creators[agent]
	strong := s.strong
	if parent == "" {
		// No grant makes a top-level task of an attended agent: not an
		// agent's own, nor a queue item an agent added (ADR 0118).
		if _, ok := s.Attended[in.Agent]; ok && (granted || strings.HasPrefix(t.AddedBy, "agent/")) {
			by := a.who
			if !granted {
				by = t.AddedBy + " (a queue item it added)"
			}
			return Task{}, fmt.Errorf("%w: agent %s is attended (ADR 0118): its top-level tasks are the owner's conversations, which he opens (carman go --new NAME --in %s); %s makes none. Write to one of its sessions, or ask the owner", ErrForbidden, in.Agent, in.Agent, by)
		}
		if granted {
			if grant.Items <= 0 {
				return Task{}, fmt.Errorf("%w: a top-level task is made by the owner, his machine, or an agent the installation lets add work on his behalf (addsItems on its entry); %s is none of them", ErrForbidden, a.who)
			}
			if strong(t.Model) && grant.Hard <= 0 {
				return Task{}, fmt.Errorf("%w: %s may not make a top-level task on the strongest model: the installation gives it no hard items (addsHardItems on its entry). Name another model, or ask the owner", ErrForbidden, a.who)
			}
			// Its budget is within the agent's ceiling (addsBudget, ADR 0117).
			a.budgetDefault = a.budgetDefault || t.Budget == 0
			b, err := grant.Capped(t.Budget)
			if err != nil {
				return Task{}, fmt.Errorf("%w: %v", ErrForbidden, err)
			}
			t.Budget = b
			t.OnBehalf = message.Owner
		}
		if t.Agent == "" {
			return Task{}, fmt.Errorf("%w: a top-level task names the agent whose sessions do it", ErrInvalid)
		}
	}
	// A task runs as its agent, with that agent's credentials and tools:
	// an agent hands work, a child or a top-level task, only to an agent
	// it may write to.
	if !a.owns && in.Agent != "" && in.Agent != agent && !slices.Contains(s.Writers[in.Agent], agent) {
		return Task{}, fmt.Errorf("%w: an agent makes tasks for itself (%s), or for an agent whose writtenBy names %s; %s's does not. A child may name no agent and be your own; or ask the owner, or an agent that may write to %s", ErrForbidden, agent, agent, in.Agent, in.Agent)
	}
	if t.Agent != "" && s.Agents != nil && !s.Agents(t.Agent) {
		return Task{}, fmt.Errorf("%w: agent %s does not run its sessions under the lifecycle (lifecycle: sessions on its entry)", ErrInvalid, t.Agent)
	}
	// A queue decision is already durable. For a direct task choose
	// before taking the store lock (the entry and readings may need I/O).
	if s.Router != nil && !in.FixedTier && !in.Resolved && (tierAsked == "" || in.Decide && !s.Tiers[tierAsked].Routed()) && strong(t.Model) {
		tierAsked = s.Tiers.SplitForModel(t.Model)
	}
	if in.Split != nil {
		t.Split, t.TierAsked, t.TierAnswered = in.Split, in.Split.Asked, in.Split.Answered
	} else if s.Router != nil && !in.FixedTier && !in.Resolved && !t.Conversation() && t.Routine == "" && (tierAsked != "" || t.Model == "") {
		target := t.Agent
		if parent != "" {
			p, ok, err := s.Store.Task(ctx, parent)
			if err != nil {
				return Task{}, err
			}
			if ok {
				if target == "" {
					target = p.Agent
				}
				if target == p.Agent && t.Model == "" {
					target = "" // inherits in the transaction
				}
			}
		}
		if _, attended := s.Attended[target]; attended && parent == "" {
			target = ""
		}
		forbidden := ""
		if !a.owns && !strong(t.Model) {
			forbidden = s.Strongest
		}
		choice, release, err := s.Router.Choose(ctx, target, tierAsked, explicitEffort, harness.TaskSession, forbidden)
		if err != nil {
			return Task{}, err
		}
		defer release()
		if choice != nil {
			t.Split, t.TierAsked, t.TierAnswered = choice, choice.Asked, choice.Answered
			choice.Hard = strong(t.Model)
			side := s.Tiers[choice.Answered]
			t.Model, t.Effort, t.HarnessName = side.Model, cmp.Or(explicitEffort, side.Effort), string(s.Tiers.Harness(choice.Answered))
		}
	}
	if t.Split == nil && t.Model != "" {
		t.HardRequest = new(strong(t.Model))
		if a.dispatcher && a.owns && (in.Resolved || in.HardRequest != nil) {
			t.HardRequest = in.HardRequest
		}
	}
	t.Follow.Group = s.Tiers[t.AssignedTier()].Group
	if !in.Resolved || in.EffortOverride {
		t.Follow.Override = explicitEffort
	}
	var notInherited string
	var asked *int64 // what a child asked of a parent with a budget
	err := s.Store.Update(ctx, func(tx Tx) error {
		t.Created, t.Changed = tx.Now(), tx.Now()
		if !t.Deadline.IsZero() {
			t.DeadlineFrom = t.Created
		}
		if had, taken, err := tx.Task(t.ID); err != nil || taken {
			if err == nil && in.ID != "" && had.Creator == t.Creator {
				t = had
				return errMadeAlready
			}
			if err == nil {
				err = fmt.Errorf("%w: a task's id was drawn twice; say it again", ErrInvalid)
			}
			return err
		}
		// The grant's count, read in the transaction that adds to it: two
		// dispatchers at once do not both pass it.
		if granted {
			made, err := tx.MadeBy(a.who, t.Created.Add(-24*time.Hour))
			if err != nil {
				return err
			}
			hard := 0
			for _, m := range made {
				if s.countsHard(m) || m.RanStrong {
					hard++
				}
			}
			if len(made) >= grant.Items {
				return fmt.Errorf("%w: %s has made %d top-level tasks in the last 24 hours, as many as the installation lets it (addsItems: %d)", ErrForbidden, a.who, len(made), grant.Items)
			}
			if t.hardRequest(strong) && hard >= grant.Hard {
				return fmt.Errorf("%w: %s has made %d top-level tasks on the strongest model in the last 24 hours, as many as the installation lets it (addsHardItems: %d)", ErrForbidden, a.who, hard, grant.Hard)
			}
		}
		if parent != "" {
			p, ok, err := tx.Task(parent)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("%w: no task %s", ErrNotFound, parent)
			}
			if Finished(p.State) {
				return fmt.Errorf("%w: task %s is %s; a finished task makes no children", ErrInvalid, p.ID, p.State)
			}
			if p.Depth >= MaxDepth {
				return fmt.Errorf("%w: task %s is %d deep, the most there is (%d); do the work in it, or ask its parent", ErrInvalid, p.ID, p.Depth, MaxDepth)
			}
			kids, err := tx.Children(p.ID)
			if err != nil {
				return err
			}
			if n := childrenCounted(p, kids); n >= s.childLimit(p) {
				return fmt.Errorf("%w: %s", ErrForbidden, s.childLimitWords(tx, p, n))
			}
			t.Parent, t.Depth = p.ID, p.Depth+1
			if t.OnBehalf == "" {
				if t.OnBehalf = p.OnBehalf; t.OnBehalf == "" {
					t.OnBehalf = p.Creator
				}
			}
			if t.Agent == "" {
				t.Agent = p.Agent
			}
			// A child is about what its parent is about, unless it names
			// a repository of its own.
			if t.Scope == "" {
				t.Scope = p.Scope
			}
			inherited := t.Model == "" && t.Agent == p.Agent
			effortInherited := false
			if inherited {
				t.Model = p.Model
				t.Follow = p.Follow
				if explicitEffort != "" {
					t.Follow.Override = explicitEffort
				}
				// Inherit the request's charge too. An entry default
				// cost no grant before the split, even on a hard tier.
				if p.Split != nil || p.InheritedHard != nil {
					t.InheritedHard = new(s.countsHard(p))
				} else if p.Model != "" {
					t.HardRequest = new(s.countsHard(p))
				}
				// A parent's tier is inherited whole: its effort too.
				if t.TierAsked = p.AssignedTier(); t.TierAsked != "" && t.Effort == "" {
					t.Effort, effortInherited = p.Effort, true
				}
				// And its harness, as it was made: a tier redefined since
				// changes no work already made.
				t.HarnessName = p.HarnessName
				if t.HarnessName != "" {
					if err := s.refusedOn(harness.Kind(t.HarnessName), t.Agent); err != nil {
						return err
					}
				}
			}
			// An agent's session puts a child on the strongest model within
			// what its task may (HardPerTask, or what the owner raised it
			// to), then within its agent's grant; past both, one it did not
			// name takes its agent's own model.
			if !a.owns && t.hardRequest(strong) {
				own := s.hardMade(kids)
				if own >= s.hardLimit(p) {
					made, err := tx.ChildrenMadeBy(a.who, t.Created.Add(-24*time.Hour))
					if err != nil {
						return err
					}
					hard := 0
					for _, m := range made {
						if (s.countsHard(m) || m.RanStrong) && m.HardGrant {
							hard++
						}
					}
					if allowed := s.HardChildren[agent]; hard >= allowed {
						if !inherited {
							return fmt.Errorf("%w: %s", ErrForbidden, s.hardWords(p, own, a.who, hard, allowed))
						}
						notInherited, t.Model, t.Decision = t.Model, "", false
						t.InheritedHard, t.HardRequest = nil, nil
						if effortInherited {
							t.Effort = ""
						}
						// Its agent's own: its session's start says.
						t.TierAsked, t.HarnessName = "", ""
						t.Follow = modeltier.Follow{}
					} else {
						t.HardGrant = true
					}
				}
			}
			// Nothing is made under a tree over its budget or deadline.
			if _, words, over, err := s.limitOf(tx, p, tx.Now()); err != nil {
				return err
			} else if over != "" {
				return fmt.Errorf("%w: task %s makes no children: %s", ErrInvalid, p.ID, words)
			}
			// A child's budget is reserved out of what its parent has left:
			// what it asks, at most all of it, or half of it.
			if p.Budget > 0 {
				left, err := budgetLeft(tx, p)
				if err != nil {
					return err
				}
				if left <= 0 {
					return fmt.Errorf("%w: task %s has none of its budget left to give a child (%d weighted tokens, all used or reserved by its children)", ErrInvalid, p.ID, p.Budget)
				}
				ask := t.Budget
				asked = &ask
				if ask == 0 {
					t.Budget = (left + 1) / 2
				} else if ask > left {
					t.Budget = left
				}
			}
			if !p.Deadline.IsZero() && (t.Deadline.IsZero() || t.Deadline.After(p.Deadline)) {
				t.Deadline = p.Deadline
			}
		}
		// Only the owner makes a task with no budget; anyone else's that
		// names none and draws on no parent's is given the default.
		// A conversation has none: he is its guard while he is at it (ADR
		// 0118).
		defaulted := t.Budget == 0 && a.who != message.Owner && !t.Conversation()
		if defaulted {
			t.Budget = s.messageBudget()
		}
		if !t.Deadline.IsZero() && !t.Deadline.After(t.Created) {
			return fmt.Errorf("%w: the deadline %s has passed", ErrInvalid, t.Deadline.Format(time.RFC3339))
		}
		if err := tx.PutTask(t); err != nil {
			return err
		}
		data := map[string]any{"title": t.Title, "creator": t.Creator,
			"creator_session": t.CreatorSession, "on_behalf": t.OnBehalf, "parent": t.Parent, "agent": t.Agent,
			"budget": t.Budget, "deadline": t.Deadline}
		if notInherited != "" {
			data["model_not_inherited"] = notInherited
		}
		if defaulted || a.budgetDefault {
			data["budget_default"] = true
		}
		if t.RunFor > 0 {
			data["run_for"] = t.RunFor.String()
		}
		if t.Routine != "" {
			data["routine"], data["scheduled"] = t.Routine, t.Scheduled
		}
		if asked != nil && *asked != t.Budget {
			data["budget_asked"] = *asked
		}
		if t.Split != nil {
			data["tier_asked"], data["tier_answered"] = t.TierAsked, t.TierAnswered
			if in.Split == nil {
				data["split"] = t.Split
			}
		}
		return taskEvent(tx, TaskCreated, t, data)
	})
	return t, err
}

// hardRequest counts the original request on either side of a split.
// RanStrong keeps a prior charge after a move.
func (t Task) hardRequest(strong func(string) bool) bool {
	if t.HardRequest != nil {
		return *t.HardRequest || strong(t.Model)
	}
	if t.InheritedHard != nil {
		return *t.InheritedHard
	}
	if t.Split != nil && t.AssignedTier() == t.Split.Answered {
		return t.Split.Hard
	}
	return strong(t.Model) || !t.RanStrong && (t.Decision || t.HardGrant)
}

// countsHard also reserves a place for an old unsplit assignment whose
// pair now names the strongest model. That alone cannot authorize an
// upgrade. A split's original charge and entry defaults stay as recorded.
func (s *Service) countsHard(t Task) bool {
	if t.hardRequest(s.strong) {
		return true
	}
	if t.HardRequest != nil || t.InheritedHard != nil || t.AssignedTier() == "" || t.Split != nil && t.AssignedTier() == t.Split.Answered {
		return false
	}
	p := Profile{TierAsked: t.AssignedTier(), HarnessName: t.HarnessName, Model: t.Model, Follow: t.Follow}
	a, _ := s.Tiers.Refresh(p.Start())
	return s.strong(a.Model)
}

// hardMade counts a task's children on the strongest model made within
// what it may itself: not the owner's or his machine's, nor those its
// agent's grant gave.
func (s *Service) hardMade(kids []Task) int {
	n := 0
	for _, k := range kids {
		if (s.countsHard(k) || k.RanStrong) && !k.HardGrant && strings.HasPrefix(k.Creator, "agent/") {
			n++
		}
	}
	return n
}

// errMadeAlready: a task of the ID chosen was made before; record gives it.
var errMadeAlready = errors.New("the task was made already")

// treeUsage is what a task and all below it used.
func treeUsage(tx Tx, t Task) (int64, error) {
	sum := t.Usage
	kids, err := tx.Children(t.ID)
	if err != nil {
		return 0, err
	}
	for _, k := range kids {
		n, err := treeUsage(tx, k)
		if err != nil {
			return 0, err
		}
		sum += n
	}
	return sum, nil
}

// reserved is what a child holds of its parent's budget: its own budget
// while it is not finished (or what its tree used, if more), and only what
// its tree used once it is, the rest going back.
func reserved(tx Tx, k Task) (int64, error) {
	used, err := treeUsage(tx, k)
	if err != nil {
		return 0, err
	}
	if Finished(k.State) || used > k.Budget {
		return used, nil
	}
	return k.Budget, nil
}

// budgetLeft is what of a task's budget is neither used by its own
// sessions nor reserved by its children.
func budgetLeft(tx Tx, t Task) (int64, error) {
	left := t.Budget - t.Usage
	kids, err := tx.Children(t.ID)
	if err != nil {
		return 0, err
	}
	for _, k := range kids {
		n, err := reserved(tx, k)
		if err != nil {
			return 0, err
		}
		left -= n
	}
	return left, nil
}

func taskEvent(tx Tx, typ string, t Task, data map[string]any) error {
	if data == nil {
		data = map[string]any{}
	}
	data["state"] = t.State
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return tx.Append(dispatch.Event{ID: eventID(typ, t.ID), Type: typ, Source: dispatch.Source, Subject: t.ID, Time: tx.Now(), Data: b})
}

// act changes one task under its lock: may says whether the actor may,
// change makes the change and names the event.
func (s *Service) act(ctx context.Context, id string, change func(tx Tx, t *Task) (typ string, data map[string]any, err error)) (Task, error) {
	var out Task
	var told string
	var finished, byParent, own bool
	var ended, before []string
	err := s.Store.Update(ctx, func(tx Tx) error {
		t, ok, err := tx.Task(id)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: no task %s", ErrNotFound, id)
		}
		was := t.State
		typ, data, err := change(tx, &t)
		if err != nil || typ == "" {
			out = t
			return err
		}
		t.Changed = tx.Now()
		if err := tx.PutTask(t); err != nil {
			return err
		}
		out, told = t, typ
		byParent = data["by_parent"] == true
		own = data["own_session"] == true
		// A change that finished it (settle cancel too) ends its sessions
		// and is recorded as its finish, whatever else it records.
		finished = !Finished(was) && Finished(t.State)
		if finished {
			if ended, before, err = endSessions(tx, t); err != nil {
				return err
			}
			if typ != TaskFinished {
				if err := taskEvent(tx, TaskFinished, t, map[string]any{"first": t.Result.First, "parent": t.Parent, "by": data["by"]}); err != nil {
					return err
				}
			}
		}
		return taskEvent(tx, typ, t, data)
	})
	// Its pods are ended at once, those of sessions that ended before
	// (handed over, still in a turn) too, but not the pod of its own
	// session that finished it, which ends when the turn that did it is
	// over.
	if err == nil {
		if !own {
			before = append(before, ended...)
		}
		s.stop(ctx, before)
	}
	// Not when its parent's own session did it.
	if err == nil && out.Parent != "" && !byParent && (finished || told == TaskSettled && out.Settled == Handed) {
		s.tellParent(ctx, out)
	}
	if err == nil && out.Parent == "" && finished {
		s.tellCreator(ctx, out)
	}
	return out, err
}

// stop asks the Starter, if it is a Stopper, to end the pods of sessions
// that ended. One it could not is found again by the runner's reconciler.
func (s *Service) stop(ctx context.Context, sessions []string) {
	st, ok := s.Starter.(Stopper)
	if !ok {
		return
	}
	for _, id := range sessions {
		if err := st.Stop(ctx, id); err != nil {
			s.log("the pod of a session that ended was not ended", "session", id, "error", err)
		}
	}
}

// endSessions ends a finished task's sessions that have not ended: a
// session ends with its task. Their tiers stay; the tiers take them on
// to cold and archive. It gives those it ended, and those that had ended
// before and are on record with a pod.
func endSessions(tx Tx, t Task) (ended, before []string, err error) {
	for _, id := range t.Sessions {
		ss, ok, err := tx.Session(id)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			continue
		}
		if !ss.Ended.IsZero() {
			if ss.Tier == TierPod || ss.Tier == TierHeld {
				before = append(before, id)
			}
			continue
		}
		ss.Ended, ss.EndReason, ss.Changed = tx.Now(), "its task is "+t.State, tx.Now()
		if err := tx.PutSession(ss); err != nil {
			return nil, nil, err
		}
		if err := sessionEvent(tx, SessionPrefix+"ended", ss, map[string]any{"reason": ss.EndReason}); err != nil {
			return nil, nil, err
		}
		ended = append(ended, id)
	}
	return ended, before, nil
}

// tellCreator tells the session that made a top-level task, and the one
// that added the queue's item it is made of, that it ended (ADR 0117), by
// a message that never waits: a session not running is not told. A task
// made of a message tells its sender by its answer only.
func (s *Service) tellCreator(ctx context.Context, t Task) {
	if s.TellIfRunning == nil && s.TellCarrying == nil {
		return
	}
	var to []string
	if t.Message == "" && t.CreatorSession != "" {
		to = append(to, t.CreatorSession)
	}
	if t.AddedSession != "" && !slices.Contains(to, t.AddedSession) {
		to = append(to, t.AddedSession)
	}
	first := ""
	if t.Result != nil {
		first = t.Result.First
	}
	for _, session := range to {
		if slices.Contains(t.Sessions, session) {
			continue
		}
		how := "made (session " + short(session) + ")"
		if session == t.AddedSession {
			how = "added to the owner's queue (session " + short(session) + ")"
		}
		body := fmt.Sprintf("Task %s (%s), which you %s, is %s: %s\nIts report: dispatcher task show %s.", t.ID, t.Title, how, t.State, first, t.ID)
		// A wake of its own, which carries what the task did (ADR
		// 0127).
		r := s.woke(ctx, message.RootTaskEnd, "the end of task "+t.ID, t)
		if err := s.tellCarrying(ctx, message.SessionAddress(session), body, r, true); err != nil {
			s.log("a task's end was not told to the session that made it", "task", t.ID, "session", session, "error", err)
		}
	}
}

// tellParent tells the latest session of a child's parent that the child
// finished, or was handed to the owner: a wake for it.
func (s *Service) tellParent(ctx context.Context, t Task) {
	if s.Tell == nil && s.TellCarrying == nil {
		return
	}
	p, ok, err := s.Store.Task(ctx, t.Parent)
	if err != nil || !ok || len(p.Sessions) == 0 || Finished(p.State) {
		return
	}
	var body string
	if t.Settled == Handed {
		body = fmt.Sprintf("Your task %s's child %s (%s) was handed to the owner; it is settled and goes on as his.", p.ID, t.ID, t.Title)
	} else {
		first := ""
		if t.Result != nil {
			first = t.Result.First
		}
		body = fmt.Sprintf("Your task %s's child %s (%s) is %s: %s", p.ID, t.ID, t.Title, t.State, first)
		if t.Settled == "" {
			body += fmt.Sprintf("\nCollect it when you have taken its result: dispatcher task settle %s collect (dispatcher task show %s for its report).", t.ID, t.ID)
		}
	}
	to := message.SessionAddress(p.Sessions[len(p.Sessions)-1])
	// A wake of its own, which carries what the child did: its request
	// and what its turns took in, never its parent's (ADR 0127).
	r := s.woke(ctx, message.RootChildEnd, "the end of child "+t.ID, t)
	if err := s.tellCarrying(ctx, to, body, r, false); err != nil {
		s.log("a child's end was not told to its parent's session", "task", t.ID, "parent", p.ID, "error", err)
	}
}

func (a actor) intervene(t *Task, now time.Time, what string) {
	if a.task == t.ID {
		return
	}
	t.Interventions = append(t.Interventions, Intervention{At: now, Who: a.who, What: what})
}

// own says whether the actor may act on a task as its own: the owner,
// his machine, or a session of the task.
func (a actor) own(t Task) bool { return a.owns || (a.task != "" && a.task == t.ID) }

// unsettled are a task's children that are not settled.
func unsettled(tx Tx, id string) ([]Task, error) {
	kids, err := tx.Children(id)
	if err != nil {
		return nil, err
	}
	var out []Task
	for _, k := range kids {
		if k.Settled == "" {
			out = append(out, k)
		}
	}
	return out, nil
}

func childrenWords(kids []Task) string {
	var parts []string
	for _, k := range kids {
		parts = append(parts, fmt.Sprintf("%s (%s)", k.ID, k.State))
	}
	return strings.Join(parts, ", ")
}

// Finish ends a task done or failed, with its result. A task with
// children not settled is refused: each is collected, cancelled or
// handed to the owner first (Settle).
func (s *Service) Finish(ctx context.Context, c message.Caller, session, id, state string, r Result) (Task, error) {
	a, err := s.actor(ctx, c, session)
	if err != nil {
		return Task{}, err
	}
	return s.finish(ctx, a, id, state, r, false)
}

// FinishAs ends a task for the dispatcher itself (its runner: a deadline
// passed), whatever its children are: the reconciler cancels them after
// the grace.
func (s *Service) FinishAs(ctx context.Context, by, id, state string, r Result) (Task, error) {
	return s.finish(ctx, actor{who: by, owns: true}, id, state, r, true)
}

func (s *Service) finish(ctx context.Context, a actor, id, state string, r Result, force bool) (Task, error) {
	if state != Done && state != Failed {
		return Task{}, fmt.Errorf("%w: a task finishes done or failed (cancel is its own)", ErrInvalid)
	}
	r.First = strings.TrimSpace(r.First)
	if r.First == "" || strings.Contains(r.First, "\n") {
		return Task{}, fmt.Errorf("%w: a result has a first line that says it", ErrInvalid)
	}
	if len(r.Report) > 64<<10 {
		return Task{}, fmt.Errorf("%w: a report is at most 64 KiB; put more in a file or a repository and link it", ErrInvalid)
	}
	return s.act(ctx, id, func(tx Tx, t *Task) (string, map[string]any, error) {
		if t.Conversation() && !a.owns {
			// Only he closes his conversation (ADR 0118): its session
			// finishing it would end the pod he is in.
			return "", nil, fmt.Errorf("%w: task %s is the owner's conversation %s, which only he closes (carman go --close %s); it is not finished by its session or anyone else", ErrForbidden, t.ID, t.Name, t.Name)
		}
		if !a.own(*t) {
			return "", nil, fmt.Errorf("%w: task %s is finished by its own session or the owner", ErrForbidden, t.ID)
		}
		if Finished(t.State) {
			return "", nil, fmt.Errorf("%w: task %s is already %s", ErrInvalid, t.ID, t.State)
		}
		kids, err := unsettled(tx, t.ID)
		if err != nil {
			return "", nil, err
		}
		// The owner's close of his conversation leaves its children to the
		// reconciler, which cancels them after the grace (ADR 0118).
		if len(kids) > 0 && !force && !(t.Conversation() && a.owns) {
			return "", nil, fmt.Errorf("%w: task %s has children not settled: %s; collect each that finished, cancel or hand to the owner the others (dispatcher task settle ID collect|cancel|hand)", ErrInvalid, t.ID, childrenWords(kids))
		}
		t.State, t.Waits, t.Result, t.Finished = state, "", &r, tx.Now()
		a.intervene(t, tx.Now(), "finished it "+state)
		data := map[string]any{"first": r.First, "by": a.who, "parent": t.Parent, "unsettled": len(kids), "own_session": a.task == t.ID}
		if t.Routine != "" {
			// A scheduled routine's end, which the owner is told of when it
			// failed, as of a failed Job.
			data["routine"], data["agent"], data["scheduled"] = t.Routine, t.Agent, t.Scheduled
		}
		return TaskFinished, data, nil
	})
}

// FinishOwn ends a scheduled routine's task as its own session does, for
// the session's pod: its supervisor finishes it when the routine's run has
// ended, done or failed, since a routine's prompt says nothing of tasks
// and a restricted agent's session may not be able to. Only a task that
// runs a routine (Task.Routine), by its latest session that has not ended.
func (s *Service) FinishOwn(ctx context.Context, session, state string, r Result) (Task, error) {
	ss, ok, err := s.Store.Session(ctx, session)
	if err != nil {
		return Task{}, err
	}
	if !ok {
		return Task{}, fmt.Errorf("%w: no session %s", ErrNotFound, short(session))
	}
	if !ss.Ended.IsZero() {
		return Task{}, fmt.Errorf("%w: session %s has ended (%s); it finishes its task no more", ErrForbidden, short(session), ss.EndReason)
	}
	t, ok, err := s.Store.Task(ctx, ss.Task)
	if err != nil {
		return Task{}, err
	}
	if !ok || t.Routine == "" {
		return Task{}, fmt.Errorf("%w: only a scheduled routine's task is finished by its session's pod; task %s runs none", ErrInvalid, ss.Task)
	}
	if ss.HandoverAsked != nil && limited(ss.HandoverAsked.Why) {
		// Asked to hand over at a limit, the run ended without: what it
		// said is its hand-over, by the dispatcher, and the task is held
		// as any task at its limit (ADR 0102), not finished half-done.
		// A limit lifted since withdraws the request, and it finishes.
		text := strings.TrimSpace(r.Report)
		if text == "" {
			text = r.First
		}
		if len(text) > 30<<10 {
			text = text[:30<<10] + "\n\n(cut here: the rest is in the session's /session/routine.log)"
		}
		text = "The routine's run ended after it was asked to hand over at its task's limit, without a hand-over of its own; what it said:\n\n" + text
		held, err := s.handOver(ctx, actor{who: "dispatcher", owns: true}, ss.Task, session, text, false, nil)
		if !errors.Is(err, errWithdrawn) {
			return held, err
		}
	}
	// The run is over: nothing is left to settle its children, which the
	// reconciler cancels after the grace, as at a deadline.
	return s.finish(ctx, actor{who: message.AgentAddress(ss.Agent), session: session, task: ss.Task}, ss.Task, state, r, true)
}

// Cancel ends a task cancelled: by the owner, his machine, the session of
// its parent, or the agent's session that created it. Its children are
// cancelled by the reconciler after the grace.
func (s *Service) Cancel(ctx context.Context, c message.Caller, session, id, why string) (Task, error) {
	a, err := s.actor(ctx, c, session)
	if err != nil {
		return Task{}, err
	}
	return s.act(ctx, id, func(tx Tx, t *Task) (string, map[string]any, error) {
		creator := t.Creator == a.who && !a.owns && a.task != t.ID && (t.CreatorSession == "" || t.CreatorSession == a.session)
		if !a.owns && !(a.task != "" && a.task == t.Parent) && !creator {
			return "", nil, fmt.Errorf("%w: task %s is cancelled by the owner, its parent's session or whoever created it", ErrForbidden, t.ID)
		}
		if Finished(t.State) {
			return "", nil, fmt.Errorf("%w: task %s is already %s", ErrInvalid, t.ID, t.State)
		}
		cancel(t, tx.Now(), a, why)
		return TaskFinished, map[string]any{"first": t.Result.First, "by": a.who, "parent": t.Parent, "by_parent": t.Parent != "" && a.task == t.Parent}, nil
	})
}

// NotRun ends, for the dispatcher, a task whose run never began (a
// schedule's routine whose session the platform held from starting until
// its time to start was over): cancelled, not failed, its result first
// what it says (ADR 0159). A task whose run has begun
// meanwhile is refused (ErrInvalid), so that a run that started is not
// ended so. In the same transaction it records lifecycle.routine.not-run
// with what nr says (its ID the task's, so once), which the owner is told:
// so that no run that began is told as not run, and none ended so goes
// untold.
func (s *Service) NotRun(ctx context.Context, id, first string, nr NotRun) (Task, error) {
	first = strings.TrimSpace(strings.ReplaceAll(first, "\n", " "))
	if first == "" {
		return Task{}, fmt.Errorf("%w: a run not run says why", ErrInvalid)
	}
	return s.act(ctx, id, func(tx Tx, t *Task) (string, map[string]any, error) {
		if Finished(t.State) {
			return "", nil, fmt.Errorf("%w: task %s is already %s", ErrInvalid, t.ID, t.State)
		}
		if t.Begun() {
			return "", nil, fmt.Errorf("%w: task %s has begun its run", ErrInvalid, t.ID)
		}
		now := tx.Now()
		cancel(t, now, actor{who: dispatch.Source, owns: true}, "")
		t.Result.First = first
		data := map[string]any{"first": first, "by": dispatch.Source, "parent": t.Parent, "not_run": true}
		if t.Routine != "" {
			data["routine"], data["scheduled"], data["agent"] = t.Routine, t.Scheduled, t.Agent
		}
		b, err := json.Marshal(nr)
		if err != nil {
			return "", nil, err
		}
		if err := tx.Append(dispatch.Event{ID: RoutineNotRun + "/" + t.ID, Type: RoutineNotRun, Source: dispatch.Source, Subject: t.ID, Time: now, Data: b}); err != nil {
			return "", nil, err
		}
		return TaskFinished, data, nil
	})
}

func cancel(t *Task, now time.Time, a actor, why string) {
	first := "cancelled by " + a.who
	if why = strings.TrimSpace(why); why != "" {
		first += ": " + strings.ReplaceAll(why, "\n", " ")
	}
	t.State, t.Waits, t.Result, t.Finished = Cancelled, "", &Result{First: first}, now
	if t.Parent != "" && a.task == t.Parent {
		t.Settled = Dropped
	}
	a.intervene(t, now, first)
}

// Settle settles a child with its parent: collect one that finished,
// cancel one, or hand one to the owner, which it goes on as his. By the
// parent's session, the owner or his machine.
func (s *Service) Settle(ctx context.Context, c message.Caller, session, id, how, note string) (Task, error) {
	a, err := s.actor(ctx, c, session)
	if err != nil {
		return Task{}, err
	}
	return s.act(ctx, id, func(tx Tx, t *Task) (string, map[string]any, error) {
		if t.Parent == "" {
			return "", nil, fmt.Errorf("%w: task %s is top-level; only a child is settled with its parent", ErrInvalid, t.ID)
		}
		if !a.owns && a.task != t.Parent {
			return "", nil, fmt.Errorf("%w: a child is settled by its parent's session or the owner", ErrForbidden)
		}
		if t.Settled != "" {
			return "", nil, fmt.Errorf("%w: task %s is already settled (%s)", ErrInvalid, t.ID, t.Settled)
		}
		now := tx.Now()
		switch how {
		case "collect":
			if !Finished(t.State) {
				return "", nil, fmt.Errorf("%w: task %s is %s; only a finished child is collected (or cancel it, or hand it to the owner)", ErrInvalid, t.ID, t.State)
			}
			t.Settled = Collected
		case "cancel":
			if !Finished(t.State) {
				cancel(t, now, a, note)
			}
			t.Settled = Dropped
		case "hand":
			t.Settled = Handed
			t.Interventions = append(t.Interventions, Intervention{At: now, Who: a.who, What: "handed to the owner: " + note})
		default:
			return "", nil, fmt.Errorf("%w: a child is settled by collect, cancel or hand", ErrInvalid)
		}
		return TaskSettled, map[string]any{"settled": t.Settled, "by": a.who, "parent": t.Parent, "note": note, "by_parent": a.task == t.Parent}, nil
	})
}

// Progress is the line a task's session says of where it is.
func (s *Service) Progress(ctx context.Context, c message.Caller, session, id, line string) (Task, error) {
	a, err := s.actor(ctx, c, session)
	if err != nil {
		return Task{}, err
	}
	line = strings.TrimSpace(strings.ReplaceAll(line, "\n", " "))
	if r := []rune(line); len(r) > 300 {
		line = string(r[:300])
	}
	return s.act(ctx, id, func(tx Tx, t *Task) (string, map[string]any, error) {
		if !a.own(*t) {
			return "", nil, fmt.Errorf("%w: a task's progress is said by its own session", ErrForbidden)
		}
		if Finished(t.State) {
			return "", nil, fmt.Errorf("%w: task %s is %s", ErrInvalid, t.ID, t.State)
		}
		t.Progress = line
		t.ProgressLines = append(t.ProgressLines, ProgressLine{At: tx.Now(), Line: line})
		if n := len(t.ProgressLines); n > ProgressKept {
			t.ProgressLines = slices.Clone(t.ProgressLines[n-ProgressKept:])
		}
		return TaskProgress, map[string]any{"progress": line}, nil
	})
}

// SetState says a task is open, waiting (on what) or escalated (to the
// owner, why): by its own session or the owner; the dispatcher itself
// through SetStateAs.
func (s *Service) SetState(ctx context.Context, c message.Caller, session, id, state, waits string) (Task, error) {
	a, err := s.actor(ctx, c, session)
	if err != nil {
		return Task{}, err
	}
	return s.setState(ctx, a, id, state, waits)
}

// SetStateAs is SetState for the dispatcher itself (its runner).
func (s *Service) SetStateAs(ctx context.Context, by, id, state, waits string) (Task, error) {
	return s.setState(ctx, actor{who: by, owns: true}, id, state, waits)
}

func (s *Service) setState(ctx context.Context, a actor, id, state, waits string) (Task, error) {
	if state != Open && state != Waiting && state != Escalated {
		return Task{}, fmt.Errorf("%w: a task is set open, waiting or escalated (finish and cancel are their own)", ErrInvalid)
	}
	waits = strings.TrimSpace(strings.ReplaceAll(waits, "\n", " "))
	var decided bool
	var next string
	var waiting []Task
	if state == Open {
		waiting = s.waitingFor(ctx, id)
	}
	t, err := s.act(ctx, id, func(tx Tx, t *Task) (string, map[string]any, error) {
		if !a.own(*t) {
			return "", nil, fmt.Errorf("%w: a task's state is said by its own session or the owner", ErrForbidden)
		}
		if Finished(t.State) {
			return "", nil, fmt.Errorf("%w: task %s is %s", ErrInvalid, t.ID, t.State)
		}
		if state == Open {
			waits = ""
		}
		if t.State == state && t.Waits == waits {
			return "", nil, nil
		}
		from := t.State
		if state == Open && heldOver(*t) {
			// Held after its hand-over, no session after it: set open, it
			// goes on in a new one, unless a limit holds it (review M3).
			if why, words, over, err := s.limitOf(tx, *t, tx.Now()); err != nil {
				return "", nil, err
			} else if why != "" {
				return "", nil, fmt.Errorf("%w: task %s is held after its hand-over: %s; it goes on when given more: dispatcher task extend %s --budget N|--deadline T",
					ErrInvalid, t.ID, words, over)
			}
			n, err := s.continueHeld(tx, t, waiting)
			if err != nil {
				return "", nil, err
			}
			next = n
			a.intervene(t, tx.Now(), "let it go on")
			return TaskState, map[string]any{"from": from, "waits": t.Waits, "by": a.who, "next": n}, nil
		}
		if state == Escalated && from != Escalated {
			t.Escalations++
		}
		t.State, t.Waits = state, waits
		a.intervene(t, tx.Now(), state+" "+waits)
		// A decision child that its own session escalates goes to the
		// owner: he is told, and its parent's session.
		decided = t.Decision && state == Escalated && a.task == t.ID
		return TaskState, map[string]any{"from": from, "waits": waits, "by": a.who, "decision": decided}, nil
	})
	if err == nil && decided {
		s.tellDecision(ctx, t, waits)
	}
	if err == nil && next != "" {
		t = s.beginNext(ctx, t, next)
	}
	return t, err
}

// StartSession records a new session of a task, with an id the
// dispatcher chose, its profile frozen, in a pod.
func (s *Service) StartSession(ctx context.Context, task string, p Profile) (Session, error) {
	var out Session
	// A task's first session takes its place in its agent's order of
	// waits for room (ADR 0145); a later one (a hand-over's)
	// takes its task's own.
	var waiting []Task
	if t, ok, err := s.Store.Task(ctx, task); err != nil {
		return out, err
	} else if ok && len(t.Sessions) == 0 && !t.Conversation() {
		if waiting, err = s.waitingOf(ctx, t.Agent); err != nil {
			return out, err
		}
	}
	kick := false
	err := s.Store.Update(ctx, func(tx Tx) error {
		t, ok, err := tx.Task(task)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: no task %s", ErrNotFound, task)
		}
		if Finished(t.State) {
			return fmt.Errorf("%w: task %s is %s", ErrInvalid, t.ID, t.State)
		}
		// A conversation's session is opened for the owner at his terminal,
		// and is not held for room, as a wake for him is not (ADR 0104,
		// 0118).
		if !t.Conversation() {
			live, err := tx.LiveSessions(t.Agent)
			if err != nil {
				return err
			}
			var a ahead
			if len(t.Sessions) == 0 {
				a = aheadOf(roomOrder(waiting, live, tx.Now()), t.ID, roomSinceOf(t))
			}
			var why string
			if why, kick = s.roomWhy(live, t.Agent, t.ID, a); why != "" {
				return fmt.Errorf("%w: %s", ErrNoRoom, why)
			}
		}
		out, err = s.startIn(tx, &t, p, nil)
		if err != nil {
			return err
		}
		return tx.PutTask(t)
	})
	if kick {
		s.Kick()
	}
	return out, err
}

// startIn records the next session of a task in a transaction, on the
// tier pod, and adds it to the task, which the caller puts.
func (s *Service) startIn(tx Tx, t *Task, p Profile, data map[string]any) (Session, error) {
	now := tx.Now()
	p.Attended = t.Conversation()
	p.ChargeKnown = t.HardRequest != nil || t.InheritedHard != nil || t.Split != nil
	p.HardRequest = t.hardRequest(s.strong)
	// An entry default is authorized by the definition. It does not
	// charge a child's grant, even on the strongest tier.
	if t.Model == "" && !p.ChargeKnown && s.strong(p.Model) {
		p.HardRequest = true
	}
	out := Session{ID: NewSessionID(), Agent: t.Agent, Task: t.ID, Seq: len(t.Sessions) + 1, Tier: TierPod,
		Activity: NoHarn, Profile: p, Created: now, Changed: now}
	if err := tx.PutSession(out); err != nil {
		return out, err
	}
	t.Sessions = append(t.Sessions, out.ID)
	t.Changed = now
	if err := taskEvent(tx, TaskSession, *t, map[string]any{"session": out.ID, "seq": out.Seq}); err != nil {
		return out, err
	}
	if data == nil {
		data = map[string]any{}
	}
	data["profile"] = p
	return out, sessionEvent(tx, SessionStarted, out, data)
}

// SessionEvent changes a session's record and appends
// lifecycle.session.KIND with detail, in one transaction: the way the
// runner and the tiers say what they did.
func (s *Service) SessionEvent(ctx context.Context, id, kind string, detail any, change func(*Session) error) (Session, error) {
	if kind == "" || strings.ContainsAny(kind, " /") {
		return Session{}, fmt.Errorf("%w: a session event's kind is a word, dots between parts", ErrInvalid)
	}
	var out Session
	err := s.Store.Update(ctx, func(tx Tx) error {
		ss, ok, err := tx.Session(id)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: no session %s", ErrNotFound, id)
		}
		if change != nil {
			if err := change(&ss); err != nil {
				return err
			}
		}
		ss.ID = id
		ss.Changed = tx.Now()
		if err := tx.PutSession(ss); err != nil {
			return err
		}
		out = ss
		return sessionEvent(tx, SessionPrefix+kind, ss, map[string]any{"detail": detail})
	})
	return out, err
}

// Starting appends lifecycle.session.starting and changes the session's
// record as SessionEvent does, as the dispatcher starts a pod for it; in
// the same transaction, a task whose time runs from its start (RunFor)
// and has not begun it begins it: its deadline is now and RunFor
// (lifecycle.task.began, with how long it waited since its making).
func (s *Service) Starting(ctx context.Context, id string, detail any, change func(*Session) error) (Session, error) {
	var out Session
	err := s.Store.Update(ctx, func(tx Tx) error {
		ss, ok, err := tx.Session(id)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: no session %s", ErrNotFound, id)
		}
		if change != nil {
			if err := change(&ss); err != nil {
				return err
			}
		}
		now := tx.Now()
		ss.ID, ss.Changed = id, now
		if err := tx.PutSession(ss); err != nil {
			return err
		}
		out = ss
		if err := sessionEvent(tx, SessionPrefix+"starting", ss, map[string]any{"detail": detail}); err != nil {
			return err
		}
		t, ok, err := tx.Task(ss.Task)
		if err != nil || !ok || t.Begun() || Finished(t.State) {
			return err
		}
		t.Deadline, t.DeadlineFrom, t.Changed = now.Add(t.RunFor), now, now
		if err := tx.PutTask(t); err != nil {
			return err
		}
		return taskEvent(tx, TaskBegan, t, map[string]any{"session": id, "deadline": t.Deadline,
			"run_for": t.RunFor.String(), "waited": max(now.Sub(t.Created), 0).Round(time.Second).String()})
	})
	return out, err
}

// SessionNote appends lifecycle.session.KIND with detail and changes no
// record: what was done to a session's objects that no record names (the
// tiers' sweep), the session's record there or not.
func (s *Service) SessionNote(ctx context.Context, id, kind string, detail any) error {
	if kind == "" || strings.ContainsAny(kind, " /") {
		return fmt.Errorf("%w: a session event's kind is a word, dots between parts", ErrInvalid)
	}
	b, err := json.Marshal(map[string]any{"detail": detail})
	if err != nil {
		return err
	}
	typ := SessionPrefix + kind
	return s.Store.Update(ctx, func(tx Tx) error {
		return tx.Append(dispatch.Event{ID: eventID(typ, id), Type: typ, Source: dispatch.Source, Subject: id, Time: tx.Now(), Data: b})
	})
}

func sessionEvent(tx Tx, typ string, ss Session, data map[string]any) error {
	data["task"], data["tier"], data["activity"] = ss.Task, ss.Tier, ss.Activity
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return tx.Append(dispatch.Event{ID: eventID(typ, ss.ID), Type: typ, Source: dispatch.Source, Subject: ss.ID, Time: tx.Now(), Data: b})
}

// Session is one session's record.
func (s *Service) Session(ctx context.Context, id string) (Session, bool, error) {
	return s.Store.Session(ctx, id)
}

// Sessions are the sessions a filter chooses.
func (s *Service) Sessions(ctx context.Context, f SessionFilter) ([]Session, error) {
	return s.Store.Sessions(ctx, f)
}

// Task is one task's record, for the dispatcher itself.
func (s *Service) Task(ctx context.Context, id string) (Task, bool, error) {
	return s.Store.Task(ctx, id)
}

// Tasks are the tasks a filter chooses, for the dispatcher itself.
func (s *Service) Tasks(ctx context.Context, f TaskFilter) ([]Task, error) {
	return s.Store.Tasks(ctx, f)
}

// Children are a task's children, for the dispatcher itself.
func (s *Service) Children(ctx context.Context, id string) ([]Task, error) {
	return s.Store.Tasks(ctx, TaskFilter{Parent: id})
}

// Reconcile cancels the children whose parent finished more than the
// grace ago and that are not settled, on record, and gives how many.
func (s *Service) Reconcile(ctx context.Context) (int, error) {
	open, err := s.Store.Tasks(ctx, TaskFilter{})
	if err != nil {
		return 0, err
	}
	unfinished := map[string]bool{}
	for _, t := range open {
		unfinished[t.ID] = true
	}
	n := 0
	for _, t := range open {
		if t.Parent == "" || t.Settled != "" || unfinished[t.Parent] {
			continue
		}
		var did bool
		_, err := s.act(ctx, t.ID, func(tx Tx, t *Task) (string, map[string]any, error) {
			if t.Settled != "" || Finished(t.State) {
				return "", nil, nil
			}
			p, ok, err := tx.Task(t.Parent)
			if err != nil || !ok || !Finished(p.State) || tx.Now().Sub(p.Finished) < s.grace() {
				return "", nil, err
			}
			a := actor{who: "dispatcher", owns: true}
			cancel(t, tx.Now(), a, fmt.Sprintf("its parent %s was %s at %s and it was not settled within %s", p.ID, p.State, p.Finished.Format("15:04"), s.grace()))
			t.Settled = Dropped
			did = true
			return TaskFinished, map[string]any{"first": t.Result.First, "by": a.who, "parent": t.Parent, "reconciled": true}, nil
		})
		if err != nil {
			return n, err
		}
		if did {
			n++
		}
	}
	return n, nil
}

// Seen is what the meter saw of one session: its last request, that
// request's prompt, and what it used since the last record, weighted.
type Seen struct {
	// Seq is the meter record's place in the log; zero for none.
	Seq int64 `json:"seq,omitempty"`
	// Agent is the agent whose pod the meter saw: a session of another
	// agent's is not charged with it.
	Agent    string    `json:"agent"`
	Last     time.Time `json:"last"`
	Prompt   int64     `json:"prompt,omitempty"`
	Weighted int64     `json:"weighted,omitempty"`
	// Conversations are, by a conversation the harness chose its id for
	// (Codex's), its last request and that request's prompt: the one that
	// is the session's record's Conversation is its main conversation,
	// taken as Last and Prompt are (ADR 0148, decision 8); the others (a
	// subagent's, a nested Codex's) are not.
	Conversations map[string]SeenAt `json:"conversations,omitempty"`
}

// latest is the last answer the meter saw of the session in the record,
// of whatever conversation: when the use it weighs was spent, near enough
// to tell a follow-up's from before it.
func (v Seen) latest() time.Time {
	last := v.Last
	for _, c := range v.Conversations {
		if c.Last.After(last) {
			last = c.Last
		}
	}
	return last
}

// SeenAt is a conversation's last request in a meter record, and its
// prompt.
type SeenAt struct {
	Last   time.Time `json:"last"`
	Prompt int64     `json:"prompt,omitempty"`
}

// main is the last request of the session's main conversation the
// meter saw and its prompt: the session's own id's (the first harness's),
// or the conversation's on its record (Codex's), whichever is later. A
// conversation not yet on record is not main.
func (v Seen) main(conversation string) (time.Time, int64) {
	last, prompt := v.Last, v.Prompt
	if c, ok := v.Conversations[conversation]; ok && conversation != "" && c.Last.After(last) {
		last, prompt = c.Last, c.Prompt
	}
	return last, prompt
}

// Observe takes what the meter saw of sessions into their records and
// their tasks' usage. A session that is not one of these records is
// passed by.
func (s *Service) Observe(ctx context.Context, seen map[string]Seen) error {
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		v := seen[id]
		if ss, ok, err := s.Store.Session(ctx, id); err != nil || !ok || ss.Agent != v.Agent {
			if err != nil {
				return err
			}
			if ok {
				s.log("a meter record names another agent's session; not charged", "session", id, "session_agent", ss.Agent, "record_agent", v.Agent)
			}
			continue
		}
		err := s.Store.Update(ctx, func(tx Tx) error {
			ss, ok, err := tx.Session(id)
			if err != nil || !ok || ss.Agent != v.Agent {
				return err
			}
			if v.Seq != 0 {
				if v.Seq <= ss.ObservedSeq {
					return nil
				}
				ss.ObservedSeq = v.Seq
			}
			if last, prompt := v.main(ss.Conversation); last.After(ss.LastRequest) {
				ss.LastRequest, ss.PromptTokens = last.UTC(), prompt
			}
			ss.Usage += v.Weighted
			ss.Changed = tx.Now()
			if v.Weighted > 0 {
				t, ok, err := tx.Task(ss.Task)
				if err != nil {
					return err
				}
				// A finished task's session spends for a follow-up: to its
				// asker's task, or to no open tree (ADR 0101).
				followUp := false
				if ok && Finished(t.State) {
					if followUp, err = chargeFollowUp(tx, &ss, &t, v.latest(), v.Weighted); err != nil {
						return err
					}
				}
				if ok && !followUp {
					t.Usage += v.Weighted
					if err := tx.PutTask(t); err != nil {
						return err
					}
				}
			}
			if err := tx.PutSession(ss); err != nil {
				return err
			}
			return sessionEvent(tx, SessionObserved, ss, map[string]any{"last_request": ss.LastRequest,
				"prompt_tokens": ss.PromptTokens, "weighted": v.Weighted})
		})
		if err != nil {
			return err
		}
	}
	return nil
}
