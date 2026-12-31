// Package message is messaging between sessions, agents and the owner
// (ADR 0045). A message is an event in the dispatcher's log, and so is what
// became of it: waiting, delivered into its session (and how), read,
// answered. Whoever it is for gets it whether its session is running, idle
// or not running at all: a session that is not running is started again as
// its agent, through a task, with the message as its next input.
//
// Addresses:
//
//	owner           the owner, through a notice
//	agent/NAME      an agent by its name: a new conversation of that agent
//	session/ID      a session: a conversation, wherever it is or is not running
//
// A sender may also write NAME for agent/NAME, and NAME/X for the session
// of agent NAME that calls itself X, or whose id starts with X.
package message

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"carman/internal/dispatch"
	"carman/internal/modeltier"
)

const (
	TypeSent      = "message.sent"      // subject the message's id; data a Message
	TypeDelivered = "message.delivered" // ID message.delivered/MSG; data a Delivery
	TypeRead      = "message.read"      // ID message.read/MSG; data a Delivery (who read it)
	// TypeUndelivered: a delivery by wake went to a harness that had gone
	// (ADR 0053). ID message.undelivered/MSG, so once for a message; the
	// message is then delivered once more, as message.delivered/MSG/again.
	TypeUndelivered = "message.undelivered"
	TypeWaiting     = "message.waiting" // ID message.waiting/MSG/KEY; data a Wait
	TypeRefused     = "message.refused" // a message that could not be addressed; data a Message and why

	TypeSessionStarted = "session.started" // subject the session's id; data a Session
	TypeSessionEnded   = "session.ended"   // subject the session's id; data a Session and why
	TypeSessionCut     = "session.cut"     // a turn ended on an error of the model's API; data which, how many running, and what was done
	TypeVisited        = "session.visited" // subject the session's id: the owner went to it (ADR 0057)
	TypeWatch          = "session.watch"   // subject the watched session; data who to tell
	TypeWatched        = "session.watched" // ID session.watched/WATCH: the watch was answered

	Source = "messages"
	Owner  = "owner"
	// Dispatcher is the sender of the dispatcher's own messages.
	Dispatcher = "dispatcher"

	// MaxDepth is how many answers one exchange between sessions may have.
	MaxDepth = 6

	// TaskPrefix starts the ID of every task a message becomes.
	TaskPrefix = "message/"
)

// Types are the event types of messaging, for their retention.
var Types = []string{TypeSent, TypeDelivered, TypeUndelivered, TypeRead, TypeWaiting, TypeRefused,
	TypeSessionStarted, TypeSessionEnded, TypeWatch, TypeWatched, TypeClientRefused, TypeClientRefusedEnded, TypeWaited,
	TypeSessionOpening, TypeSessionClosed, TypeModelSwitched, TypeModelBack, TypeModelSettled}

// Message is what a message.sent event carries.
type Message struct {
	ID      string    `json:"id"`
	From    string    `json:"from"`            // owner, agent/NAME or session/ID
	Agent   string    `json:"agent,omitempty"` // the sender's agent
	Name    string    `json:"name,omitempty"`  // the sending session's name
	Pod     string    `json:"pod,omitempty"`   // where the sender was
	To      string    `json:"to"`              // as resolved
	Given   string    `json:"given,omitempty"` // as the sender wrote it
	Body    string    `json:"body"`
	Answers string    `json:"answers,omitempty"` // the message this answers
	Sent    time.Time `json:"sent"`
	Reason  string    `json:"reason,omitempty"` // for a refused one: why
	Depth   int       `json:"depth,omitempty"`  // how many answers deep it is
	Host    bool      `json:"host,omitempty"`   // sent by a session on the owner's machine (ADR 0049)
	// Again is set on a message as it is handed over a second time, after
	// a wake that reached a harness that had gone; never in the log.
	Again bool `json:"again,omitempty"`
	// AgainAfterLimit: the sender asks that, if its run stops at the plan's
	// usage limit, the dispatcher send it again once after the reset.
	AgainAfterLimit bool `json:"again_after_limit,omitempty"`
	// Model is the model the run a message starts is to use, where the
	// dispatcher itself sends it for the owner's queue (ADR
	// 0079); a sender cannot say it.
	Model string `json:"model,omitempty"`
	// Effort is the effort that run is started with, said the same way.
	Effort string `json:"effort,omitempty"`
	// Tier is the tier the queue's item asked for, where it named one
	// (ADR 0106): Model and Effort are already its.
	Tier           string            `json:"tier,omitempty"`
	Split          *modeltier.Choice `json:"split,omitempty"`
	Queued         bool              `json:"queued,omitempty"`
	HardRequest    *bool             `json:"hard_request,omitempty"`
	EffortOverride bool              `json:"effort_override,omitempty"`
	// Kind is a short label of what the run it starts is for, as its
	// sender said; it goes on that run's record (run.usage).
	Kind string `json:"kind,omitempty"`
	// Scope is the repository the run it starts has its memory about
	// (CMEM_SCOPE), where the queue's item named one (ADR 0111).
	Scope string `json:"scope,omitempty"`
	// Budget is the budget, in weighted tokens, of the task a message to
	// a lifecycle agent becomes, where the queue's item named one (ADR
	// 0117); a sender cannot say it.
	Budget int64 `json:"budget,omitempty"`
	// Resends is the message this one sends again, after a limit.
	Resends string `json:"resends,omitempty"`
	// AddedBy, on an item of the owner's queue, is the agent that added
	// the item on the owner's behalf, with its session where it said one
	// (ADR 0095): its words, not the owner's.
	AddedBy      string `json:"added_by,omitempty"`
	AddedSession string `json:"added_session,omitempty"`
	// Because, on a message the dispatcher sends of its own, is the event
	// that made it send it.
	Because *Cause `json:"because,omitempty"`
	// CountsAs, on a message the dispatcher sends because of a sender's
	// own command (a forward, an ask, an extend, a watch), is that sender:
	// a run it starts counts against its limit.
	CountsAs string `json:"counts_as,omitempty"`
	// Vouched: an agent's message the dispatcher vouched for (SendVouched,
	// ADR 0058), which starts a task under no agent's grant.
	Vouched bool `json:"vouched,omitempty"`
	// IfRunning: the dispatcher's message that never waits (ADR 0117): a
	// session not running when it is routed is not told, and nothing
	// opens or starts one for it.
	IfRunning bool `json:"if_running,omitempty"`
	// Answerer, on the dreamer's questions for the owner, is the agent
	// they were sent to first (ADR 0121): the first answer
	// of the session of the task made of them resumes the dreamer's
	// session. Due is when that answer is due: the task's deadline, past
	// which the questions go on to the owner. Direct, on such questions
	// that went to the owner after all, says why; Instead, on the message
	// that carried them on to him, is the one sent to the answerer first.
	Answerer string    `json:"answerer,omitempty"`
	Due      time.Time `json:"due,omitzero"`
	Direct   string    `json:"direct,omitempty"`
	Instead  string    `json:"instead,omitempty"`
	// ClosesQuestions, set by the router and never kept, marks the
	// answering agent's answer that counts: it resumes the dreamer's
	// finished session charged to no open task (ADR 0121).
	ClosesQuestions bool `json:"-"`
	// Root is the request it carries (ADR 0127): a session's
	// message, the request of its sender's turn as it was sent; the
	// dispatcher's own, the request it was sent with (a child's end, an
	// item of the queue). Only the dispatcher sets it.
	Root *Request `json:"root,omitempty"`
	// Timed: sent at the time its sender asked for (ADR 0074).
	Timed bool `json:"timed,omitempty"`
	// Asks, on the dispatcher's message that carries a task's ask for
	// more (dispatcher task ask), is that ask in parts, for the owner's
	// notice of it. Only the dispatcher sets it.
	Asks *Ask `json:"asks,omitempty"`
	// Taken, on a message its sender wrote to the owner, is the maker of
	// its sender's task the dispatcher took it to instead (ADR
	// 0138). Only the dispatcher sets it.
	Taken *ToMaker `json:"taken,omitempty"`
	// Passed, on a message to the owner from a session of a task that
	// another session made, is why it came to him after all: each maker
	// above its task was gone. Only the dispatcher sets it.
	Passed []string `json:"passed,omitempty"`
}

// Ask is a task's ask for more in parts: the task, the session that
// asked, what it asks in words and as the flags of task extend that give
// it, and its own words of why.
type Ask struct {
	Task    string `json:"task"`
	Title   string `json:"title,omitempty"`
	Session string `json:"session"`
	What    string `json:"what"`
	Flags   string `json:"flags"`
	Words   string `json:"words,omitempty"`
	// Message is the id the message that carries it is sent under,
	// which the asker chose so that its task names the ask by it (ADR
	// 0162); the message's own ID, not kept twice.
	Message string `json:"-"`
}

// StartsUnderGrant says whether a message, to a lifecycle agent by name,
// makes a task under its sender agent's grant (ADR 0117): an agent's own
// message, not the owner's or his machine's, nor one the dispatcher
// vouched for or sent itself. An answer to an agent by name is one too: it
// would start a task as any message to it does.
func StartsUnderGrant(m Message) bool {
	return m.From != Owner && !m.Host && !m.Vouched && m.Agent != "" && m.Agent != "dispatcher" && m.Answerer == ""
}

// Cause is an event of the log that made the dispatcher do something: its
// ID, its type, and who wrote it.
type Cause struct {
	Event   string `json:"event"`
	Type    string `json:"type"`
	Source  string `json:"source,omitempty"`
	Subject string `json:"subject,omitempty"`
}

// CauseOf is the cause an event is.
func CauseOf(e dispatch.Event) Cause {
	return Cause{Event: e.ID, Type: e.Type, Source: e.Source, Subject: e.Subject}
}

// Delivery is how a message reached a session, or who read it.
type Delivery struct {
	Session string `json:"session"`
	How     string `json:"how"` // prompt, tool, stop, wake, start, inbox, notice, reply
	Pod     string `json:"pod,omitempty"`
	Agent   string `json:"agent,omitempty"`
}

// Wait says why a message waits, and for what.
type Wait struct {
	Reason string `json:"reason"`
	Task   string `json:"task,omitempty"`
}

// Session is where a session is and what it is doing.
type Session struct {
	ID     string `json:"id"`
	Agent  string `json:"agent"`
	Name   string `json:"name,omitempty"`
	Pod    string `json:"pod,omitempty"`
	PodUID string `json:"pod_uid,omitempty"`
	Kind   string `json:"kind,omitempty"` // interactive or headless
	// Attended: its harness said a person is at its terminal (Presence).
	Attended bool      `json:"attended,omitempty"`
	State    string    `json:"state"` // busy, idle or ended
	Cwd      string    `json:"cwd,omitempty"`
	Started  time.Time `json:"started,omitzero"`
	Seen     time.Time `json:"seen,omitzero"`
	// Heard is when the session itself last said anything (Present):
	// unlike Seen, which every write of its record sets, the dispatcher's
	// own writes (a wake, a compaction asked, the sweep's end) leave it.
	// Zero on a record from before it was kept.
	Heard time.Time `json:"heard,omitzero"`
	// IdleAt is when it last went idle (a turn of its ended), kept while
	// it stays idle; zero for one that went idle before this was kept.
	IdleAt time.Time `json:"idle_at,omitzero"`
	// Woke are the messages a wake handed this session with no word from
	// it since: if its harness is then found gone, they were handed to
	// nobody (ADR 0053).
	Woke []string `json:"woke,omitempty"`
	// Cuts is how many turns in a row ended on an error of the model's
	// API (the harness's StopFailure hook said so), CutAt when the latest
	// did, and Resume that the session is still to be told to go on.
	Cuts   int       `json:"cuts,omitempty"`
	CutAt  time.Time `json:"cut_at,omitzero"`
	Resume bool      `json:"resume,omitempty"`
	// Compact is the compaction wanted of its harness, if one is or was
	// (ADR 0088): kept so that it is asked for once.
	Compact *Compaction `json:"compact,omitempty"`
	// Opened is who first opened it, how and when; Reopened who last
	// opened it again (its pod's start, somebody going to it, a message),
	// which does not replace the first; Closed who closed or forgot it,
	// until it is opened again (ADR 0091). A session
	// with no Opened was opened before openers were recorded.
	Opened   *Opening `json:"opened,omitempty"`
	Reopened *Opening `json:"reopened,omitempty"`
	Closed   *Opening `json:"closed,omitempty"`
	// Switched is the change of model its harness made by itself that it
	// has not come back from: asked for one model, answered by another
	// (ADR 0092). Nil: on the model it asked for, as
	// far as its harness said.
	Switched *ModelSwitch `json:"switched,omitempty"`
	// Model is the model that last answered its main conversation, as its
	// hook read it in the conversation's record and said when it changed
	// (ADR 0092); empty where its hook has not said.
	Model string `json:"model,omitempty"`
	// ModelAtStart is the model it started on: what its harness said at
	// its last start, or else the first that answered it since, or the
	// one a switch said it was moved off before any did. Model is emptied
	// at a start.
	ModelAtStart string          `json:"model_at_start,omitempty"`
	Selection    modeltier.Start `json:"selection,omitzero"` // standing session, separate from the harness answer
	// Turn is what began its latest turn and what came into it, and
	// Pending what it was handed while no turn ran (ADR
	// 0127): only its takes and words change them, through
	// AmendSession.
	Turn    *Turn  `json:"turn,omitempty"`
	Pending []Came `json:"pending,omitempty"`
	// Took is what began each of its turns and what came into them since
	// it was first seen (the latest, and always the latest that is not
	// the owner's): what its turns carried, for its task's end and the
	// session that takes the task over (ADR 0127).
	Took []Came `json:"took,omitempty"`
	// Prompts is when its harness, interactive, took at a prompt lately
	// (within Contested): each, whether it began a turn or came into
	// one, so that two prompts for one key show however the turns
	// between them went (ADR 0127).
	Prompts []time.Time `json:"prompts,omitempty"`
	// WentWithPod is what it was (busy or idle) when the dispatcher found
	// its pod gone and recorded its end: a session nobody ended, which its
	// pod's next start opens again (ADR 0129). Any word
	// from the session after clears it.
	WentWithPod string `json:"went_with_pod,omitempty"`
	// Waiting is what its harness left running behind its last turn (its
	// background shells and subagents, in words), as its hook said at the
	// turn's end: kept while it is idle, and through its pod's going, so
	// that the pod's next start knows it was at work (ADR
	// 0161).
	Waiting []string `json:"waiting,omitempty"`
	// Reroute is when its end's routing of what waits for it began, while
	// that routing has not been done: put on record with its end, so
	// that a routing that fails (the runner not ready, the database or
	// the cluster not answering) is tried again by the sweep, for
	// RerouteFor at most from the latest word of its end. Zero once done
	// or given up.
	Reroute time.Time `json:"reroute,omitzero"`
}

const (
	Busy  = "busy"
	Idle  = "idle"
	Ended = "ended"
)

// SessionAddress and AgentAddress are canonical addresses.
func SessionAddress(id string) string { return "session/" + id }
func AgentAddress(name string) string { return "agent/" + name }

// Split is an address's kind (owner, agent, session) and what follows it.
func Split(addr string) (kind, rest string) {
	if addr == Owner {
		return Owner, ""
	}
	k, r, ok := strings.Cut(addr, "/")
	if !ok {
		return "", addr
	}
	return k, r
}

// Store is what messaging needs from the log.
type Store interface {
	Emit(ctx context.Context, e dispatch.Event) error
	Claim(ctx context.Context, e dispatch.Event) (bool, error)
	// ClaimFor also requires the event being acted on to still be there.
	ClaimFor(ctx context.Context, e dispatch.Event, sourceID string) (bool, error)
	Unmarked(ctx context.Context, to []string, kind string, limit int) ([]dispatch.Record, error)
	// Unread are the messages to these addresses that are not read, the
	// latest limit of them, in order; from, when given, only that sender's.
	Unread(ctx context.Context, to []string, from string, limit int) ([]dispatch.Record, error)
	// UnreadFrom is how many messages to an address are not read, by
	// who sent each: all of them, however many there are.
	UnreadFrom(ctx context.Context, to string) (map[string]int, error)
	About(ctx context.Context, subject string) ([]dispatch.Record, error)
	Answers(ctx context.Context, id string) ([]dispatch.Record, error)
	OfTypeAbout(ctx context.Context, typ, subject string) ([]dispatch.Record, error)
	// PutSession records where a session is and what it is doing. Who
	// opened it, opened it again and closed it, the model its harness
	// moved it to, the models it started on and is answered by, and what
	// began its turns (Turn, Pending, Took), are
	// not its to change: of a session there is a record
	// of, they stay as the record has them, whatever s says, and only
	// AmendSession changes them. So a writer that read the record a
	// moment ago does not undo what was amended since.
	PutSession(ctx context.Context, s Session) (Session, bool, error)
	// AmendSession changes one thing of a session's record as it is then,
	// under the record's lock, and nothing else of it: not what it last
	// said it was doing, nor when it was last heard from. It gives the
	// record as changed, if there is one.
	AmendSession(ctx context.Context, id string, change func(*Session)) (Session, bool, error)
	GetSession(ctx context.Context, id string) (Session, bool, error)
	Sessions(ctx context.Context, agent string, since time.Time) ([]Session, error)
	// Correspondents are the session addresses that sent or were sent a
	// message since a time.
	Correspondents(ctx context.Context, since time.Time) ([]string, error)
	ForgetSessions(ctx context.Context, before time.Time, keep ...string) error
	Submit(ctx context.Context, t dispatch.TaskSpec) error
	Explain(ctx context.Context, taskID string) (dispatch.TaskStatus, error)
	EventsOfTypes(ctx context.Context, after int64, types []string, limit int) ([]dispatch.Record, error)
	Mark(ctx context.Context, name string, v any) (bool, error)
	SetMark(ctx context.Context, name string, v any) error
	Last(ctx context.Context, typ string, n int) ([]dispatch.Record, error)
	// Exclusive runs fn while holding the database's lock named key: one
	// holder at a time, across goroutines and dispatchers.
	Exclusive(ctx context.Context, key string, fn func(context.Context) error) error
}

// AgentInfo is an agent the cluster knows: the CronJob whose template
// starts a run of it, if it has one.
type AgentInfo struct {
	Name        string `json:"name"`
	Class       string `json:"class,omitempty"`
	Interactive bool   `json:"interactive,omitempty"`
	// Deadline is how long the agent's Job may run (its template's
	// activeDeadlineSeconds); zero when it has none.
	Deadline time.Duration `json:"deadline,omitempty"`
}

// Lifecycle is what messaging needs of the session lifecycle: a message
// to such an agent by name becomes a task whose session takes it, and a
// message to one of its sessions that has no pod wakes it in a new one.
type Lifecycle interface {
	// Runs says whether an agent's sessions are run under it.
	Runs(agent string) bool
	// Place marks the wake with its session's profile and returns its pool
	// (dispatch.Config.Pools), apart from the work that is not a session's,
	// and how long its attempt may run: an owner's conversation's are
	// its own (ADR 0118).
	Place(ctx context.Context, session string, env map[string]string) (pool string, timeout time.Duration)
	// Wakeable says why a session cannot be woken (it ended with its
	// task), or nil.
	Wakeable(ctx context.Context, session string) error
	// FromMessage makes a task of a message to an agent by name and
	// starts its session, and gives the session and the task; no session
	// while the task waits for room to start. Asked again for the same
	// message it gives the same task. An error that wraps ErrRetry is not
	// final: the message is routed again later.
	FromMessage(ctx context.Context, m Message, agent string) (session, task string, err error)
	// Successor is the session that took a task over from one that
	// handed it over, whose messages go to it.
	Successor(ctx context.Context, session string) (string, bool, error)
	// Held is the task a session handed over that no session has taken
	// yet: its messages wait, and go on once one has (RouteWaiting).
	Held(ctx context.Context, session string) (string, bool, error)
	// Yielding is what a session's idle pod is asked: to end for the
	// owner's attach to a full pool, and why; "" for nothing (ADR 0118).
	Yielding(ctx context.Context, session string) (string, error)
	// Claim says whether a pod of an agent it runs may act as a session:
	// a session's pod as its own only, its sessions from their pods only.
	Claim(ctx context.Context, c Caller, session string) error
	// FollowUp resumes, for a message to a session whose task finished,
	// the session that answers it as a follow-up (the task's latest; the
	// task stays finished), and gives it; false, nil: the session's task
	// is not finished. An error says why no session is resumed (the
	// message waits, saying so), or wraps ErrRetry.
	FollowUp(ctx context.Context, session string, m Message) (string, bool, error)
}

// ErrRetry marks an error that is not final: what was asked is asked again
// later (the router stops its pass there and routes the message again).
var ErrRetry = errors.New("not yet; to be tried again")

// Overrun is how long an attempt of an agent's run may go on beyond its
// Job's deadline, so that the Job's failure, not an overrun, is what the
// owner hears of (ADR 0043).
const Overrun = 10 * time.Minute

// Cluster is what messaging needs from the cluster.
type Cluster interface {
	// PodAlive says whether the pod of that name and UID is there and has
	// not ended.
	PodAlive(ctx context.Context, name, uid string) (bool, error)
	// Agents are the agents of the installation, by name.
	Agents(ctx context.Context) (map[string]AgentInfo, error)
}

// Caller is who is asking: the owner, an agent's pod, as the cluster
// vouches for it, or the owner's own machine (Host, ADR 0049), whose Agent
// is the place's name. The session a caller names is its own claim.
type Caller struct {
	Owner bool
	Host  bool
	// Meter is the egress proxy's pod (ADR 0050), which may only say what
	// agents used of the model.
	Meter bool
	// Renewal is a container of the egress proxy's pod that renews a
	// credential, by the pod's token for its renewals (ADR
	// 0153): it may only say that a renewal failed.
	Renewal bool
	Agent   string
	Pod     string
	PodUID  string
	// Session is the lifecycle session the pod was made for, by its labels
	// (ADR 0099): what the meter charges all the pod's use to.
	Session string
	// PodSession is the lifecycle session a pod that showed its own token
	// was made for, by the session runner's labels on the pod: whose
	// verdict on a harness candidate it may give (ADR 0176).
	// Set by the token's verifier alone; nothing else reads it.
	PodSession string
}

func (c Caller) String() string {
	if c.Owner {
		return Owner
	}
	if c.Host {
		return "place " + c.Agent + " (the owner's machine)"
	}
	if c.Renewal {
		return "the renewal beside the egress proxy (pod " + c.Pod + ")"
	}
	return fmt.Sprintf("agent %s (pod %s)", c.Agent, c.Pod)
}

var (
	ErrUnknown   = errors.New("no such addressee")
	ErrForbidden = errors.New("not yours")
	ErrInvalid   = dispatch.ErrInvalid
)

// Service is messaging: sending, taking, reading, where sessions are.
type Service struct {
	// timed: the messages asked for at a time (timed.go).
	timed timing

	Tiers   modeltier.Set
	Store   Store
	Cluster Cluster
	// Context and Namespace name the cluster in what the owner is told.
	Context, Namespace string
	// Priority is that of the tasks a message becomes. Timeout limits
	// their attempts where the agent's job has no deadline of its own
	// (thirty minutes when zero).
	Priority int
	Timeout  time.Duration
	// Retention is how long a session that has ended is remembered.
	Retention time.Duration
	// RunsPerSender is how many runs one sender's new messages may start in
	// RunsPeriod (DefaultRunsPerSender in DefaultRunsPeriod when zero; below
	// zero, no limit).
	RunsPerSender int
	RunsPeriod    time.Duration
	// AgainAfterLimit sends every message whose run stops at the plan's
	// usage limit again once after the reset, as if its sender had asked.
	AgainAfterLimit bool
	// Writers are, for each agent, the other agents that may write to it
	// and its sessions (ADR 0047). An agent not here has none.
	Writers map[string][]string
	// Place is the name of the owner's own machine, whose sessions run
	// outside the cluster (ADR 0049); empty when there is none.
	Place string
	// JobName is the name of the Job the dispatcher starts for an attempt
	// of a task: by it a session's pod is known to be a job's of the
	// dispatcher's own (ADR 0091), and a wake whose pod has ended is not
	// taken as open (openTaskFor). Nil: none is.
	JobName func(taskID string, number int) string
	// WaitNotice is how long a message may wait undelivered before its
	// sender is told why, once (DefaultWaitNotice when zero; below zero,
	// never).
	WaitNotice time.Duration
	// Kept are the agents and names whose latest session the peers list
	// keeps however long ago it was seen: the owner's open conversations
	// (ADR 0118). Nil: none.
	Kept func(ctx context.Context) (map[[2]string]bool, error)
	// Lifecycle runs the sessions of the agents whose entry says
	// lifecycle: sessions (ADR 0099); nil: none does.
	Lifecycle Lifecycle
	// MayStart says why an agent may not start a top-level task by a
	// message to another agent whose work is tasks (its grant, and its
	// day of tasks; ADR 0117), or nil. Nil: any agent may.
	MayStart func(ctx context.Context, agent string) error
	// OwnAgent is why a session of an agent whose work is tasks does not
	// write to its own agent by name (ADR 0117).
	OwnAgent func(agent string) string
	// Attended says whether an agent's top-level tasks are the owner's
	// conversations: a message to it by name is refused but from the
	// owner and his machine (ADR 0118). Nil: none is.
	Attended func(agent string) bool
	// Questions says where the dreamer's questions for the owner go
	// first (dreamer.questions; ADR 0121). No answerer:
	// to the owner.
	Questions Questions
	// RootOf is whose words a caller's session's current turn traces to
	// (ADR 0127), from what the lifecycle knows of the session
	// besides (its task, who is at its terminal). Nil: messaging's own
	// reading, which knows no task.
	RootOf func(ctx context.Context, c Caller, session string) Request
	// Typist says who the dispatcher knows typed the prompt a session's
	// harness takes now at its terminal: owner or owner-machine (an
	// attach he, or his machine, asked for, whose terminal said the key
	// that submitted it), or nobody, with why. Nil: nobody is known.
	Typist func(ctx context.Context, session string) Typing
	// Confirm is asked, once a typed turn that awaits its key is
	// recorded, to confirm it with a key already said (the lifecycle's
	// ConfirmTyped). Nil: none is.
	Confirm func(ctx context.Context, session string) error
	// Spend is asked once prompts taken at a session contest each other
	// (Session.took): the keys of its terminal that fit any prompt taken
	// from from to to are spent, those said already and those said later,
	// so that none is left for a prompt (ADR 0127).
	Spend func(ctx context.Context, session string, from, to time.Time) error
	// MayBeInteractive says whether a pod's session may say its harness
	// runs at a terminal (the lifecycle: only where a terminal the
	// dispatcher gave is open at it, or about to). Nil: any may.
	MayBeInteractive func(ctx context.Context, session, pod string) error
	// Makers are the sessions above a session's task, the nearest first
	// (ADR 0138): the session that made it, where an agent's
	// session made it at the top, or its parent task's latest session,
	// then the same of that session's task, up to a task the owner made,
	// his conversation, or one no session made. What the session writes
	// to the owner goes to the first that is not gone. Nil, or none:
	// to the owner.
	Makers func(ctx context.Context, session string) ([]Maker, error)
	// OpenChildren are a session's child tasks that are not finished (made
	// by it), each in words: work it waited on when its pod went (ADR
	// 0161). Nil: none is known.
	OpenChildren func(ctx context.Context, session string) ([]string, error)
	Log          *slog.Logger
	Now          func() time.Time

	// refused are the pods whose client is being refused.
	refused refusals
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func newID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return time.Now().UTC().Format("0102-1504") + "-" + hex.EncodeToString(b)
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

// Resolve turns what a sender wrote into an address.
func (s *Service) Resolve(ctx context.Context, given string) (string, error) {
	given = strings.TrimSpace(given)
	kind, rest := Split(given)
	switch {
	case kind == Owner:
		return Owner, nil
	case kind == "" && nameRe.MatchString(rest):
		kind = "agent"
	}
	switch kind {
	case "agent":
		agents, err := s.agents(ctx)
		if err != nil {
			return "", err
		}
		if _, ok := agents[rest]; ok {
			return AgentAddress(rest), nil
		}
		names := make([]string, 0, len(agents))
		for n := range agents {
			names = append(names, n)
		}
		slices.Sort(names)
		return "", fmt.Errorf("%w: there is no agent %q; the agents are %s, and the owner is owner", ErrUnknown, rest, strings.Join(names, ", "))
	case "session":
		return s.resolveSession(ctx, "", rest)
	case "":
		return "", fmt.Errorf("%w: %q is not an address: write owner, an agent's name, AGENT/SESSION-NAME or session/ID", ErrUnknown, given)
	default:
		return s.resolveSession(ctx, kind, rest)
	}
}

func (s *Service) resolveSession(ctx context.Context, agent, ref string) (string, error) {
	if ref == "" {
		return "", fmt.Errorf("%w: name a session", ErrUnknown)
	}
	if agent == "" {
		if _, ok, err := s.Store.GetSession(ctx, ref); err != nil || ok {
			return SessionAddress(ref), err
		}
	}
	all, err := s.Store.Sessions(ctx, agent, time.Time{})
	if err != nil {
		return "", err
	}
	var byName, byID []Session
	for _, x := range all {
		if x.Name == ref {
			byName = append(byName, x)
		} else if strings.HasPrefix(x.ID, ref) {
			byID = append(byID, x)
		}
	}
	// A name that several sessions had is the one that was seen last:
	// the harness gives a reopened session a new conversation.
	if len(byName) > 0 {
		return SessionAddress(byName[0].ID), nil
	}
	if len(byID) == 1 {
		return SessionAddress(byID[0].ID), nil
	}
	where := "known"
	if agent != "" {
		where = "of agent " + agent
	}
	if len(byID) > 1 {
		return "", fmt.Errorf("%w: more than one session %s starts with %q", ErrUnknown, where, ref)
	}
	return "", fmt.Errorf("%w: no session %s is called %q or has an id that starts with it", ErrUnknown, where, ref)
}

// Act is the session a caller acts as, checked against what is known of
// it: a session belongs to the agent whose pod first named it, and while
// it runs in one pod, no other pod may act as it. Which session of its own
// pod a caller is, is the caller's word, except for an agent under the
// session lifecycle, whose pods are each made for one session.
func (s *Service) Act(ctx context.Context, c Caller, session string) (Session, bool, error) {
	return s.act(ctx, c, session, false)
}

// act is Act. asked: the caller proved it was the session when it asked
// for what is done now (a message at a time, which the dispatcher sends at
// its time): its pod then is not asked about again, nor whether another
// pod of the session runs, since the session may be in any pod by now, or
// in none.
func (s *Service) act(ctx context.Context, c Caller, session string, asked bool) (Session, bool, error) {
	if c.Owner {
		return Session{}, false, fmt.Errorf("%w: the owner is not a session", ErrForbidden)
	}
	if !c.Host && s.isPlace(c.Agent) {
		return Session{}, false, fmt.Errorf("%w: %s is the owner's machine, and a pod is not", ErrForbidden, c.Agent)
	}
	if session == "" {
		return Session{}, false, nil
	}
	if s.Lifecycle != nil && !c.Host && !asked && s.Lifecycle.Runs(c.Agent) {
		if err := s.Lifecycle.Claim(ctx, c, session); err != nil {
			return Session{ID: session, Agent: c.Agent}, false, err
		}
	}
	known, ok, err := s.Store.GetSession(ctx, session)
	if err != nil || !ok {
		return Session{ID: session, Agent: c.Agent}, false, err
	}
	if known.Agent != c.Agent {
		return known, true, fmt.Errorf("%w: session %s is agent %s's, and this pod is agent %s's", ErrForbidden, short(session), known.Agent, c.Agent)
	}
	if !asked && known.State != Ended && known.PodUID != "" && known.PodUID != c.PodUID {
		alive, err := s.Cluster.PodAlive(ctx, known.Pod, known.PodUID)
		if err != nil {
			return known, true, err
		}
		if alive {
			return known, true, fmt.Errorf("%w: session %s is running in pod %s, not in this one", ErrForbidden, short(session), known.Pod)
		}
	}
	return known, true, nil
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// from is the address a caller sends as.
func from(c Caller, session string) string {
	switch {
	case c.Owner:
		return Owner
	case session != "":
		return SessionAddress(session)
	}
	return AgentAddress(c.Agent)
}

// Result is what a sender is told.
type Result struct {
	ID     string `json:"id"`
	To     string `json:"to,omitempty"`
	State  string `json:"state"` // delivered, waiting, refused
	Detail string `json:"detail"`
}

// Send sends a message as the caller, from the session it names (if any).
func (s *Service) Send(ctx context.Context, c Caller, session, given, body, answers string) (Result, error) {
	return s.send(ctx, c, session, given, body, answers, false, SendOptions{})
}

// SendOptions are what a sender may ask beside the message.
type SendOptions struct {
	// AgainAfterLimit: sent again once after the reset if its run stops at
	// the plan's usage limit.
	AgainAfterLimit bool
	// id: the id it is sent under, for a message asked for at a time.
	id string
	// Model: the model its run is to use (SendQueued only); Effort, its effort.
	Model  string
	Effort string
	// Tier: the tier Model and Effort are of, where the item named one.
	Tier           string
	Split          *modeltier.Choice
	queued         bool
	HardRequest    *bool // decision at item creation, SendQueued only
	EffortOverride bool
	// Kind: a short lowercase label of what the run it starts is for.
	Kind string
	// Scope: the repository its run's memory is about (SendQueued only).
	Scope string
	// Budget: its task's budget in weighted tokens, where it becomes a
	// lifecycle task (SendQueued only).
	Budget int64
	// AddedBy and AddedSession: the agent, and its session, that added the
	// queue's item on the owner's behalf (SendQueued only).
	AddedBy      string
	AddedSession string
	// Root: the request it carries, where the dispatcher sends it for
	// another (an item of the queue: the item's; a timed message: its
	// sender's turn's when it was asked for).
	Root *Request
	// timed: a message asked for at a time, sent now.
	timed bool
	// via: a call of notify-owner, sent only where a maker takes it
	// (NoticeToMaker).
	via string
}

// SendQueued sends an item of the owner's queue to an agent, as the owner,
// for the dispatcher itself (ADR 0079): the run it
// starts uses the model given, and its answer goes to the owner like any
// answer to him. The id is the message's, made by the caller, which has
// recorded it before sending. An item an agent added on the owner's
// behalf says so (o.AddedBy), and is shown as that agent's request, not
// as the owner's word.
func (s *Service) SendQueued(ctx context.Context, id, to, body string, o SendOptions) (Result, error) {
	o.queued = true
	o.id = id
	return s.send(ctx, Caller{Owner: true}, "", to, body, "", true, o)
}

// SendWith is Send with options.
func (s *Service) SendWith(ctx context.Context, c Caller, session, given, body, answers string, o SendOptions) (Result, error) {
	return s.send(ctx, c, session, given, body, answers, false, o)
}

// SendVouched sends a message as the caller to an addressee the dispatcher
// itself vouches for: a brief that passed the improvement loop's gate, or
// its one line for the owner (ADR 0058). The lists of who may write to an
// agent (ADR 0047) are not asked; every other rule of Send holds.
func (s *Service) SendVouched(ctx context.Context, c Caller, session, to, body string) (Result, error) {
	return s.send(ctx, c, session, to, body, "", true, SendOptions{})
}

// KindRe is what a kind is: a short lowercase word.
var KindRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// NewID is an id for something in the log: when, and six random bytes.
func NewID() string { return newID() }

func (s *Service) send(ctx context.Context, c Caller, session, given, body, answers string, vouched bool, o SendOptions) (Result, error) {
	if strings.TrimSpace(body) == "" {
		return Result{}, fmt.Errorf("%w: a message needs a body", ErrInvalid)
	}
	if len(body) > 64<<10 {
		return Result{}, fmt.Errorf("%w: a message is at most 64 KiB; put more in a file or a repository and send where it is", ErrInvalid)
	}
	m := Message{ID: newID(), Given: given, Body: body, Answers: answers, Sent: s.now().UTC(), AgainAfterLimit: o.AgainAfterLimit, Model: o.Model, Effort: o.Effort, Tier: o.Tier, Split: o.Split, Queued: o.queued, EffortOverride: o.queued && o.EffortOverride, Kind: o.Kind, Scope: o.Scope, Budget: o.Budget, AddedBy: o.AddedBy, AddedSession: o.AddedSession, Root: o.Root, Timed: o.timed}
	if o.queued {
		m.HardRequest = o.HardRequest
	}
	if m.Kind != "" && !KindRe.MatchString(m.Kind) {
		return Result{}, fmt.Errorf("%w: a kind is a short lowercase word (letters, digits and dashes, at most 32)", ErrInvalid)
	}
	if o.id != "" {
		m.ID = o.id
	}
	if session == "" && !c.Owner && !c.Host && c.Session != "" && answers == "" && strings.TrimSpace(given) == Owner {
		// A pod made for one session (its token's labels) writes to the
		// owner as that session, so that its maker is found (ADR
		// 0138) whatever its environment names.
		session = c.Session
	}
	if c.Host && session == "" {
		// The place is not an agent that a message starts: an answer to
		// "the place" would wait for whichever session there read it first.
		return Result{}, fmt.Errorf("%w: say which session sends this (--session ID, or DISPATCHER_SESSION): an answer has to find it", ErrInvalid)
	}
	if !c.Owner {
		me, _, err := s.act(ctx, c, session, o.timed)
		if err != nil {
			return Result{}, err
		}
		m.Agent, m.Name, m.Pod, m.Host = c.Agent, me.Name, c.Pod, c.Host
		if m.Root == nil {
			// The request its sender's turn has as it sends it.
			r := s.RequestOf(ctx, c, session)
			m.Root = &r
		}
	}
	m.From = from(c, session)
	if answers != "" && given == "" {
		orig, ok, err := s.message(ctx, answers)
		if err != nil {
			return Result{}, err
		}
		if !ok {
			return Result{}, fmt.Errorf("%w: no message %s to answer", ErrUnknown, answers)
		}
		given = orig.From
		m.Given = given
		if orig.From == Dispatcher {
			// The dispatcher's own note (a restart, a wait, a limit) has
			// nobody to read an answer: refused, in words that say so,
			// rather than as an unknown addressee (ADR
			// 0165).
			m.To = Dispatcher
			return s.refuse(ctx, m, DispatcherNoAnswer(orig))
		}
	}
	if answers != "" {
		orig, ok, err := s.message(ctx, answers)
		if err != nil {
			return Result{}, err
		}
		if ok {
			m.Depth = orig.Depth + 1
		}
		// Two sessions that answer each other's answers would go on for
		// ever, each woken by the other.
		if m.Depth > MaxDepth && !c.Owner && orig.From != Owner {
			return Result{}, fmt.Errorf("%w: this would be answer %d in one exchange between sessions; the most is %d. Send a new message if there is something new to say", ErrInvalid, m.Depth, MaxDepth)
		}
	}
	to, err := s.Resolve(ctx, given)
	if err != nil {
		if !errors.Is(err, ErrUnknown) {
			return Result{}, err
		}
		return s.refuse(ctx, m, err.Error())
	}
	if to == Owner && answers == "" && !c.Owner && !c.Host && c.Agent == Dreamer && m.Kind == KindQuestions && s.Questions.Answerer != "" {
		if why := s.toAnswerer(ctx, c, &m); why == "" {
			to = AgentAddress(s.Questions.Answerer)
		} else {
			m.Direct, m.Body = why, withDirect(m.Body, why)
		}
	}
	// A session of a task another session made asks that session, not
	// the owner (ADR 0138).
	toMaker := false
	if to == Owner {
		k, passed, err := s.makerHop(ctx, c, session, answers)
		if err != nil {
			return Result{}, err
		}
		if k != nil {
			m.Taken = &ToMaker{Meant: Owner, Via: o.via, Maker: *k, Passed: passed}
			to, toMaker = SessionAddress(k.Session), true
		} else {
			m.Passed = passed
		}
	}
	if o.via != "" && !toMaker {
		// notify-owner with no maker to take it: its caller sends it.
		return Result{State: ForOwner, To: Owner, Detail: "for the owner"}, nil
	}
	if why := s.attendedRule(c, to); why != "" {
		m.To = to
		return s.refuse(ctx, m, why)
	}
	if !c.Owner && !vouched && !toMaker {
		target, err := s.targetAgent(ctx, to)
		if err != nil {
			return Result{}, err
		}
		if !s.mayWrite(c.Agent, target) {
			ok, err := s.answering(ctx, c, to, answers)
			if err != nil {
				return Result{}, err
			}
			if !ok {
				// The session that made its task, whoever may write to
				// that session's agent (ADR 0138).
				if ok, err = s.inMakers(ctx, c, session, to); err != nil {
					return Result{}, err
				}
			}
			if !ok {
				m.To = to
				return s.refuse(ctx, m, s.refusal(c.Agent, target))
			}
		}
		// The questions sent on to the answering agent are counted by
		// their own day (dreamer.questions.perDay), under no agent's grant.
		if m.Answerer == "" {
			if why, err := s.startRule(ctx, c, to, answers); err != nil {
				return Result{}, err
			} else if why != "" {
				m.To = to
				return s.refuse(ctx, m, why)
			}
		}
	}
	m.Vouched = vouched && !c.Owner
	m.To = to
	data, _ := json.Marshal(m)
	if err := s.Store.Emit(ctx, dispatch.Event{ID: TypeSent + "/" + m.ID, Type: TypeSent, Source: Source, Subject: m.ID, Data: data}); err != nil {
		return Result{}, err
	}
	if m.Answerer != "" {
		if err := s.routedQuestions(ctx, m); err != nil {
			return Result{}, err
		}
	}
	if answers != "" && !c.Owner {
		// Answering a message is having read it.
		_, _ = s.Store.Claim(ctx, s.mark(TypeRead, answers, Delivery{Session: m.From, How: "reply", Pod: c.Pod, Agent: c.Agent}))
	}
	detail, err := s.Route(ctx, m)
	if errors.Is(err, ErrRetry) {
		// Sent: the router takes it again in a moment.
		detail := "sent; it is routed again in a moment (" + err.Error() + ")"
		if m.Taken != nil {
			detail = takenDetail(m.Taken.Maker, detail)
		}
		return Result{ID: m.ID, To: to, State: "waiting", Detail: detail}, nil
	}
	if err != nil {
		return Result{}, err
	}
	if strings.HasPrefix(detail, refusedRouted) {
		return Result{ID: m.ID, To: to, State: "refused", Detail: strings.TrimPrefix(detail, refusedRouted)}, nil
	}
	if m.Taken != nil {
		detail = takenDetail(m.Taken.Maker, detail)
	}
	return Result{ID: m.ID, To: to, State: "waiting", Detail: detail}, nil
}

// DispatcherNoAnswer is why an answer to a message the dispatcher sent of
// its own is refused: nobody reads it, and the note needs none.
func DispatcherNoAnswer(orig Message) string {
	why := "message " + orig.ID + " is the dispatcher's own note, which needs no answer: nobody reads an answer to it, so none is sent. Do what it says, if anything"
	if strings.HasPrefix(orig.ID, "fwd-") {
		// A message sent on for a session that handed its task over
		// (once or more): its sender is answered by the original's id,
		// as forward says.
		return why + "; to answer the message it brings, answer that one: dispatcher reply " + strings.ReplaceAll(orig.ID, "fwd-", "") + " 'YOUR ANSWER'"
	}
	return why + "; to tell someone something, send it to them (dispatcher send TO 'TEXT')"
}

// tellSender tells a message's sender something of it where telling costs
// no run, as tellWaited does: a session that runs, or an interactive one
// (opened for it, or taking it when next opened); a run that sent it and
// ended is not started again, nor anything for a sender with no session.
// It is on the message's record either way.
func (s *Service) tellSender(ctx context.Context, m Message, body string) error {
	kind, id := Split(m.From)
	if kind != "session" {
		return nil
	}
	x, ok, err := s.Store.GetSession(ctx, id)
	if err != nil || !ok {
		return err
	}
	if x.Kind == "interactive" {
		return s.fromDispatcher(ctx, m.From, body, Cause{})
	}
	return s.fromDispatcherOf(ctx, Message{To: m.From, Body: body, IfRunning: true}, Cause{})
}

// refusedRouted begins what a message refused as it was routed says.
const refusedRouted = "refused as it was routed: "

// startRule is why an agent's message to an agent whose work is tasks,
// by name, may not start one (ADR 0117), or "": a session of that agent
// writes to it by name never, and another agent within its grant only,
// an answer to it by name as well. The owner and his machine are not
// asked.
func (s *Service) startRule(ctx context.Context, c Caller, to, answers string) (string, error) {
	kind, agent := Split(to)
	if c.Owner || c.Host || kind != "agent" || s.Lifecycle == nil || !s.Lifecycle.Runs(agent) {
		return "", nil
	}
	if c.Agent == agent {
		if s.OwnAgent != nil {
			return s.OwnAgent(agent), nil
		}
		return fmt.Sprintf("agent %s's sessions do not start a task of their own agent by message; make a child of your task, or write to your own session", agent), nil
	}
	if s.MayStart == nil {
		return "", nil
	}
	err := s.MayStart(ctx, c.Agent)
	if err == nil {
		return "", nil
	}
	if !errors.Is(err, ErrForbidden) {
		return "", err
	}
	return strings.TrimPrefix(err.Error(), ErrForbidden.Error()+": "), nil
}

// refuse records a message that is not sent, and why.
func (s *Service) refuse(ctx context.Context, m Message, why string) (Result, error) {
	m.Reason = why
	data, _ := json.Marshal(m)
	if err := s.Store.Emit(ctx, dispatch.Event{ID: TypeRefused + "/" + m.ID, Type: TypeRefused, Source: Source, Subject: m.ID, Data: data}); err != nil {
		return Result{}, err
	}
	return Result{ID: m.ID, To: m.To, State: "refused", Detail: why}, nil
}

func (s *Service) mark(typ, msg string, d Delivery) dispatch.Event {
	data, _ := json.Marshal(d)
	return dispatch.Event{ID: typ + "/" + msg, Type: typ, Source: Source, Subject: msg, Data: data}
}

// message is one message, by its id.
func (s *Service) message(ctx context.Context, id string) (Message, bool, error) {
	recs, err := s.Store.OfTypeAbout(ctx, TypeSent, id)
	if err != nil || len(recs) == 0 {
		return Message{}, false, err
	}
	var m Message
	return m, true, json.Unmarshal(recs[0].Data, &m)
}

// Running says whether a session is running now: its last word was not
// that it ended, and the pod it last ran in is there.
func (s *Service) Running(ctx context.Context, x Session) (bool, error) {
	if s.isPlace(x.Agent) {
		return s.hostRunning(x), nil
	}
	if x.State == Ended || x.Pod == "" {
		return false, nil
	}
	return s.Cluster.PodAlive(ctx, x.Pod, x.PodUID)
}

// Route does what a message needs done for it to reach its addressee, and
// says what that is. Doing it again does nothing more.
func (s *Service) Route(ctx context.Context, m Message) (string, error) {
	return s.route(ctx, m, false)
}

func (s *Service) route(ctx context.Context, m Message, lifted bool) (string, error) {
	kind, rest := Split(m.To)
	switch kind {
	case Owner:
		return "for the owner: a notice, sent unless notices are off, when it is withheld; the owner reads it with dispatch inbox", nil
	case "agent":
		return s.start(ctx, m, rest, "", "", lifted)
	}
	x, ok, err := s.Store.GetSession(ctx, rest)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("%w: session %s", ErrUnknown, rest)
	}
	if m.IfRunning {
		// It never waits (ADR 0117): told to a session running, and to one
		// that is not, not told.
		running, err := s.Running(ctx, x)
		if err != nil {
			return "", err
		}
		if running {
			return s.toRunning(ctx, m, x)
		}
		reason := fmt.Sprintf("session %s was not running, and this message is not kept for it", short(x.ID))
		_, err = s.Store.Claim(ctx, s.mark(TypeDelivered, m.ID, Delivery{Session: m.To, How: NotTold}))
		return reason, err
	}
	if s.Lifecycle != nil && s.Lifecycle.Runs(x.Agent) {
		// A session whose task finished: the message is a follow-up, which
		// resumes the session (or, for one that handed it over, the
		// task's latest, to which it goes on) from whatever tier it is
		// on; the task stays finished.
		// The answering agent's first answer to the dreamer's questions
		// resumes the dreamer's session, as a new message would, charged
		// to the dreamer's own follow-up (ADR 0121).
		asked := m
		orig, counts, err := s.answersQuestions(ctx, m)
		if err != nil {
			return "", err
		}
		asked.ClosesQuestions = counts
		if to, ok, err := s.Lifecycle.FollowUp(ctx, x.ID, asked); errors.Is(err, ErrRetry) {
			return "", err
		} else if err != nil {
			reason := fmt.Sprintf("for session %s, whose task has finished; it is not resumed: %v", short(x.ID), err)
			if counts {
				// Nobody would act on the answer: the questions go on to
				// the owner as the dreamer wrote them.
				if err := s.questionsToOwner(ctx, orig, "the answering agent's answer did not resume the dreamer's session: "+err.Error()); err != nil {
					return "", err
				}
				reason += "; the questions went on to the owner"
			} else if m.Taken != nil {
				// The maker cannot take what its task's session wrote to
				// the owner: it goes on to him (ADR 0138).
				if err := s.takenOnToOwner(ctx, m, "its task has finished, and its session was not resumed: "+err.Error()); err != nil {
					return "", err
				}
				reason += "; it went on to the owner, as its sender wrote it"
			}
			_, err := s.Store.Claim(ctx, s.waiting(m.ID, "ended", Wait{Reason: reason}))
			return reason, err
		} else if ok && to != x.ID {
			return s.forward(ctx, m, x.ID, to)
		}
		// A session that handed its task over: its messages go to the
		// session that took it, whether or not its pod is still there.
		if next, ok, err := s.Lifecycle.Successor(ctx, x.ID); err != nil {
			return "", err
		} else if ok {
			return s.forward(ctx, m, x.ID, next)
		}
		if task, held, err := s.Lifecycle.Held(ctx, x.ID); err != nil {
			return "", err
		} else if held {
			reason := fmt.Sprintf("for session %s, which handed task %s over; no session has taken it yet (it waits for more: its parent's session gives a child more, the owner (or the agent that made it) a top-level task, with dispatcher task extend %s): it is sent on to the session that does",
				short(x.ID), task, task)
			_, err := s.Store.Claim(ctx, s.waiting(m.ID, "handed-over", Wait{Reason: reason}))
			return reason, err
		}
	}
	running, err := s.Running(ctx, x)
	if err != nil {
		return "", err
	}
	if running {
		return s.toRunning(ctx, m, x)
	}
	if s.isPlace(x.Agent) {
		return s.waitForHost(ctx, m, x)
	}
	if x.Kind == "interactive" && x.Name != "" {
		agents, err := s.agents(ctx)
		if err != nil {
			return "", err
		}
		if agents[x.Agent].Class == "" {
			// A standing agent: its pod opens the session again (ADR 0053).
			return s.waitForOpen(ctx, m, x)
		}
	}
	return s.start(ctx, m, x.Agent, x.ID, x.Pod, lifted)
}

// toRunning is a message for a session that runs: it takes it, and the
// sender is told how.
func (s *Service) toRunning(ctx context.Context, m Message, x Session) (string, error) {
	listening.tell(x.ID, "message")
	words, key := s.hearing(ctx, x)
	if key != "" {
		// It does not reach the session by itself: the message says why.
		if _, err := s.Store.Claim(ctx, s.waiting(m.ID, key, Wait{Reason: words})); err != nil {
			return "", err
		}
	}
	return words, nil
}

// start submits the task that has the message taken: the session resumed
// as its agent, or a new conversation of the agent. lastPod is the pod the
// session last ran in, which has ended or is ending.
func (s *Service) start(ctx context.Context, m Message, agent, session, lastPod string, lifted bool) (string, error) {
	agents, err := s.agents(ctx)
	if err != nil {
		return "", err
	}
	info := agents[agent]
	what := "a new conversation of agent " + agent
	if session != "" {
		what = fmt.Sprintf("session %s, which is not running, resumed as agent %s", short(session), agent)
	}
	if info.Class == "" {
		reason := fmt.Sprintf("for %s; agent %s has no job to run it in, so it waits until one of its sessions takes it", what, agent)
		if m.Scope != "" {
			// A standing session keeps the scope it was opened with.
			reason += fmt.Sprintf("; its scope (%s) is not given to that session, whose memory keeps its own", m.Scope)
		}
		_, err := s.Store.Claim(ctx, s.waiting(m.ID, "no-job", Wait{Reason: reason}))
		return reason, err
	}
	if session == "" {
		return s.startOne(ctx, m, agent, session, lifted, info, what)
	}
	// One task at a time takes a session's messages: a second message
	// while the first's task is open is taken by that task. Two messages
	// routed at once (two goroutines, or two dispatchers) take turns on
	// the session's lock in the database, from the look for an open task
	// to the record of the one submitted, so that the second finds the
	// first's and waits on it before any Job is made.
	var reason string
	err = s.Store.Exclusive(ctx, WakeLock(session), func(ctx context.Context) error {
		open, ok, err := s.openTaskFor(ctx, session, lastPod)
		if err != nil {
			return err
		}
		if ok {
			reason = fmt.Sprintf("for %s, by the task already open for it (%s)", what, open)
			_, err := s.Store.Claim(ctx, s.waiting(m.ID, open, Wait{Reason: reason, Task: open}))
			return err
		}
		reason, err = s.startOne(ctx, m, agent, session, lifted, info, what)
		return err
	})
	return reason, err
}

// WakeLock is the name of the database's lock a session's wake by a
// message is made under (Store.Exclusive).
func WakeLock(session string) string { return "message.wake/" + session }

// startOne submits the task that takes the message, no task being open
// for its session (start holds the session's lock).
func (s *Service) startOne(ctx context.Context, m Message, agent, session string, lifted bool, info AgentInfo, what string) (string, error) {
	task := TaskPrefix + m.ID
	if limited, why, err := s.overLimit(ctx, m, task, lifted); err != nil {
		return "", err
	} else if limited {
		reason := fmt.Sprintf("for %s%s%s", what, heldMark, why)
		if _, err := s.Store.Claim(ctx, s.waiting(m.ID, "limit", Wait{Reason: reason})); err != nil {
			return "", err
		}
		data, _ := json.Marshal(map[string]string{"message": m.ID})
		_, err := s.Store.Claim(ctx, dispatch.Event{ID: TypeHeld + "/" + m.ID, Type: TypeHeld, Source: Source, Subject: runSender(m), Data: data})
		return reason, err
	}
	lifecycle := s.Lifecycle != nil && s.Lifecycle.Runs(agent)
	if lifecycle && session == "" {
		return s.startTask(ctx, m, agent)
	}
	if lifecycle {
		if err := s.Lifecycle.Wakeable(ctx, session); errors.Is(err, ErrRetry) {
			return "", err
		} else if err != nil {
			reason := fmt.Sprintf("for %s; it is not woken: %v", what, err)
			_, err := s.Store.Claim(ctx, s.waiting(m.ID, "ended", Wait{Reason: reason}))
			return reason, err
		}
	}
	env := map[string]string{"TASK_MESSAGE": m.ID}
	if m.Model != "" {
		env["TASK_MODEL"] = m.Model
	}
	if m.Effort != "" {
		env["TASK_EFFORT"] = m.Effort
	}
	if m.Split != nil {
		env["TASK_SPLIT"] = m.Split.String()
		env["TASK_TIER_ASKED"] = m.Split.Asked
	}
	if m.Tier != "" {
		env["TASK_TIER"] = m.Tier
	}
	if m.Kind != "" {
		env["TASK_KIND"] = m.Kind
	}
	if m.Scope != "" {
		env["TASK_SCOPE"] = m.Scope
	}
	if session != "" {
		env["TASK_SESSION"] = session
	}
	// The agent's own time limit: its Job's deadline, as for its scheduled runs.
	timeout, pool := s.Timeout, ""
	if info.Deadline > 0 {
		timeout = info.Deadline + Overrun
	} else if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	if lifecycle {
		// A session's pod, on its own volume, for as long as its pod may run.
		pool, timeout = s.Lifecycle.Place(ctx, session, env)
	}
	payload, _ := json.Marshal(map[string]any{"env": env})
	spec := dispatch.TaskSpec{ID: task, Class: info.Class, Priority: s.Priority, Payload: payload, AttemptTimeout: timeout}
	if lifecycle {
		spec.Pool = pool
	}
	if err := s.Store.Submit(ctx, spec); err != nil {
		return "", err
	}
	if counted(m) {
		if _, err := s.Store.Claim(ctx, dispatch.Event{ID: TypeRun + "/" + m.ID, Type: TypeRun, Source: Source, Subject: runSender(m),
			Data: json.RawMessage(fmt.Sprintf(`{"task":%q}`, task))}); err != nil {
			return "", err
		}
	}
	if session != "" {
		if err := s.Store.Emit(ctx, dispatch.Event{ID: "message.task/" + session + "/" + task, Type: "message.task", Source: Source, Subject: SessionAddress(session), Data: json.RawMessage(fmt.Sprintf(`{"task":%q}`, task))}); err != nil {
			return "", err
		}
	}
	reason := fmt.Sprintf("for %s: task %s, from %s", what, task, info.Class)
	if st, err := s.Store.Explain(ctx, task); err == nil && st.State == dispatch.Pending && st.Reason.Kind != "" {
		reason += fmt.Sprintf("; it waits to start (%s%s)", st.Reason.Kind, prefixed(st.Reason.Detail))
	}
	_, err := s.Store.Claim(ctx, s.waiting(m.ID, task, Wait{Reason: reason, Task: task}))
	return reason, err
}

// TypeForwarded marks a message for a session that handed its task over,
// sent on to the session that took it.
const TypeForwarded = "message.forwarded"

// forward sends a message for a session that handed its task over to the
// session that took it, as a message from the dispatcher that quotes it;
// the original is delivered there.
func (s *Service) forward(ctx context.Context, m Message, from, to string) (string, error) {
	reason := fmt.Sprintf("for session %s, which handed its task over: sent on to session %s, which took it", short(from), short(to))
	// Answered by the original's id: its sender gets it, and an answer
	// to the owner's own message stays his (ADR 0138).
	body := fmt.Sprintf("A message for session %s, which handed this task over to you, from %s (message %s, sent %s):\n\n%s\n\n"+
		"It is yours to act on; to answer, answer the message itself: dispatcher reply %s 'YOUR ANSWER' (its sender, %s, gets it).",
		from, m.From, m.ID, m.Sent.UTC().Format(time.RFC3339), m.Body, strings.ReplaceAll(m.ID, "fwd-", ""), m.From)
	if m.Taken != nil {
		// Written to the owner, brought to the maker (ADR 0138).
		body += "\n\n" + strings.TrimSpace(takenWords(*m.Taken, m.From))
	}
	// The forwarded message is sent once, by an id of the original's: a
	// retry finds it sent (the router routes it if this pass did not),
	// and the original is marked delivered only after.
	fm := Message{ID: "fwd-" + m.ID, From: Dispatcher, Agent: Dispatcher, To: SessionAddress(to), Sent: s.now().UTC(), Body: body}
	if counted(m) {
		fm.CountsAs = runSender(m)
	}
	data, _ := json.Marshal(fm)
	sent, err := s.Store.Claim(ctx, dispatch.Event{ID: TypeSent + "/" + fm.ID, Type: TypeSent, Source: Source, Subject: fm.ID, Data: data})
	if err != nil {
		return "", err
	}
	if sent {
		detail, err := s.Route(ctx, fm)
		if err != nil {
			return "", err
		}
		if _, why, further := strings.Cut(detail, heldThere); further {
			// Sent on again and held there, its sender told there.
			reason += heldThere + why
		} else if _, why, held := strings.Cut(detail, heldMark); held {
			// Held on the original sender's count: told, so it can ask for a
			// lift. A forward of a forward is told once, where it is held.
			reason += heldThere + why
			orig := m.ID
			for strings.HasPrefix(orig, "fwd-") {
				orig = strings.TrimPrefix(orig, "fwd-")
			}
			body := fmt.Sprintf("Your message %s was sent on to session %s, which took its task over, and is held there: %s\n\nIt began: %s",
				orig, short(to), why, firstWords(m.Body, 200))
			if err := s.tellSender(ctx, Message{ID: orig, From: fm.CountsAs}, body); err != nil && s.Log != nil {
				s.Log.Warn("the sender of a held forward was not told", "message", m.ID, "error", err)
			}
		}
	}
	if _, err := s.Store.Claim(ctx, dispatch.Event{ID: TypeForwarded + "/" + m.ID, Type: TypeForwarded, Source: Source, Subject: m.ID,
		Data: json.RawMessage(fmt.Sprintf(`{"from":%q,"to":%q,"as":%q}`, from, to, fm.ID))}); err != nil {
		return "", err
	}
	if _, err := s.Store.Claim(ctx, s.mark(TypeDelivered, m.ID, Delivery{Session: SessionAddress(to), How: "forward"})); err != nil {
		return "", err
	}
	return reason, nil
}

// TypeLifecycle marks a message to an agent under the session lifecycle
// that a task was made of, so that it is made once.
const TypeLifecycle = "message.lifecycle"

// startTask makes a task of a message to an agent under the session
// lifecycle by name; the task's session takes the message as its brief.
func (s *Service) startTask(ctx context.Context, m Message, agent string) (string, error) {
	if made, err := s.Store.OfTypeAbout(ctx, TypeLifecycle, m.ID); err != nil {
		return "", err
	} else if len(made) > 0 {
		return fmt.Sprintf("for agent %s: a task is made of it already", agent), nil
	}
	if m.Answerer != "" {
		// The dreamer's questions held (no job, the run limit) until they
		// went on to the owner: no task answers them now.
		if by, closed, err := s.questionsClosedBy(ctx, m.ID); err != nil {
			return "", err
		} else if closed && by.Owner != "" {
			reason := fmt.Sprintf("for agent %s: the questions went on to the owner (%s) before a task could be made of them; none is made", agent, by.Owner)
			_, err := s.Store.Claim(ctx, s.waiting(m.ID, "ended", Wait{Reason: reason}))
			return reason, err
		}
	}
	// The task is made idempotently, by the message's id: a restart, or
	// a runner not ready yet, only has it made (or found) again.
	session, task, err := s.Lifecycle.FromMessage(ctx, m, agent)
	if errors.Is(err, ErrRetry) {
		return "", err
	}
	if _, cerr := s.Store.Claim(ctx, dispatch.Event{ID: TypeLifecycle + "/" + m.ID, Type: TypeLifecycle, Source: Source, Subject: m.ID,
		Data: json.RawMessage(fmt.Sprintf(`{"task":%q}`, task))}); cerr != nil {
		return "", cerr
	}
	if err != nil && errors.Is(err, ErrForbidden) && StartsUnderGrant(m) {
		// Past its sender's grant now (ADR 0117): refused, and the sender
		// told, as at the send.
		why := strings.TrimPrefix(err.Error(), ErrForbidden.Error()+": ")
		if _, rerr := s.refuse(ctx, m, why); rerr != nil {
			return "", rerr
		}
		body := fmt.Sprintf("Your message %s to %s was refused as it was routed, and started no task: %s\n\nIt began: %s", m.ID, m.To, why, firstWords(m.Body, 200))
		if terr := s.tellSender(ctx, m, body); terr != nil {
			return "", terr
		}
		return refusedRouted + why, nil
	}
	if err != nil && m.Answerer != "" {
		// No task of the answering agent: the questions go on to the owner.
		if closed, cerr := s.closeQuestions(ctx, m.ID, questionsClosed{Owner: "refused"}); cerr != nil {
			return "", cerr
		} else if closed {
			if oerr := s.questionsToOwner(ctx, m, "no task of the answering agent could be made of them: "+err.Error()); oerr != nil {
				return "", oerr
			}
		}
		return fmt.Sprintf("for agent %s: no task could be made of it (%v); the questions went on to the owner", agent, err), nil
	}
	if err != nil {
		reason := fmt.Sprintf("for agent %s, whose sessions live apart from pods; no task could be made of it: %v", agent, err)
		_, cerr := s.Store.Claim(ctx, s.waiting(m.ID, "lifecycle", Wait{Reason: reason}))
		return reason, cerr
	}
	if _, err := s.Store.Claim(ctx, s.mark(TypeDelivered, m.ID, Delivery{Session: session, How: "start", Agent: agent})); err != nil {
		return "", err
	}
	if session == "" {
		return fmt.Sprintf("for agent %s: task %s, which waits for room to start; its session takes it as its brief", agent, task), nil
	}
	return fmt.Sprintf("for agent %s: task %s, whose session %s takes it as its brief", agent, task, short(session)), nil
}

func prefixed(s string) string {
	if s == "" {
		return ""
	}
	return ": " + s
}

func (s *Service) waiting(msg, key string, w Wait) dispatch.Event {
	data, _ := json.Marshal(w)
	return dispatch.Event{ID: TypeWaiting + "/" + msg + "/" + key, Type: TypeWaiting, Source: Source, Subject: msg, Data: data}
}

// openTaskFor is a task that is taking a session's messages and has not
// ended. A wake whose attempt's pod is ended, the session's last (its
// pod says the session has ended while its Job runs on, or it is found
// gone before its Job's end is), is not: it takes nothing more, and a
// message that waited for it would wait for nothing (a new pod, which
// waits for the ending one's volume, takes it).
func (s *Service) openTaskFor(ctx context.Context, session, ended string) (string, bool, error) {
	recs, err := s.Store.OfTypeAbout(ctx, "message.task", SessionAddress(session))
	if err != nil {
		return "", false, err
	}
	for i := len(recs) - 1; i >= 0; i-- {
		var t struct{ Task string }
		if json.Unmarshal(recs[i].Data, &t) != nil {
			continue
		}
		st, err := s.Store.Explain(ctx, t.Task)
		if errors.Is(err, dispatch.ErrNotFound) {
			continue
		}
		if err != nil {
			return "", false, err
		}
		if st.State == dispatch.Running && ended != "" && s.jobOf(ended, t.Task, dispatch.AttemptName(t.Task, st.Attempt)) {
			continue
		}
		if st.State == dispatch.Pending || st.State == dispatch.Running || st.State == dispatch.Waiting {
			return t.Task, true, nil
		}
	}
	return "", false, nil
}

// SessionWaits is what a session waits on in messaging: a wake of it open
// (pending, waiting for a place or a restore, running), the messages a
// wake was started for and never handed it (Lost), and the earliest
// message asked for it at a time (Timer), not yet sent.
type SessionWaits struct {
	Open  bool
	Lost  []string
	Timer time.Time
}

// Waits says what a session waits on in messaging. Lost: a message whose
// own wake's task ended (its pod failed, was evicted, or gave up waiting
// for the volume, before a turn) undelivered, while no wake of the
// session is open (review M1); the runner wakes it again.
func (s *Service) Waits(ctx context.Context, session string) (SessionWaits, error) {
	var w SessionWaits
	timed, err := s.pendingTimed(ctx)
	if err != nil {
		return w, err
	}
	for _, t := range timed {
		if t.To == SessionAddress(session) && (w.Timer.IsZero() || t.At.Before(w.Timer)) {
			w.Timer = t.At
		}
	}
	if _, w.Open, err = s.openTaskFor(ctx, session, ""); err != nil || w.Open {
		return w, err
	}
	recs, err := s.Store.Unmarked(ctx, []string{SessionAddress(session)}, "delivered", 50)
	if err != nil {
		return w, err
	}
	for _, r := range recs {
		var m Message
		if json.Unmarshal(r.Data, &m) != nil || m.To != SessionAddress(session) {
			continue
		}
		st, err := s.Store.Explain(ctx, TaskPrefix+m.ID)
		if errors.Is(err, dispatch.ErrNotFound) {
			// No wake of its own: it waited for another's, which has
			// ended (no wake of the session is open) without its pod
			// taking it, as a pod gone after its first message was
			// taken (ADR 0136), or its routing was given up; or it is
			// held, and waits.
			if lost, err := s.waitedForAWake(ctx, m.ID); err != nil {
				return w, err
			} else if lost {
				w.Lost = append(w.Lost, m.ID)
			}
			continue
		}
		if err != nil {
			return w, err
		}
		if st.State == dispatch.Done || st.State == dispatch.Failed {
			w.Lost = append(w.Lost, m.ID)
		}
	}
	return w, nil
}

// waitedForAWake says whether a message waited for another's wake of its
// session (start: the task already open for it) that has since ended, or
// its routing was given up (the router's tries, or the sweep's after its
// session's end): no pod is on its way to it.
func (s *Service) waitedForAWake(ctx context.Context, msg string) (bool, error) {
	recs, err := s.Store.OfTypeAbout(ctx, TypeWaiting, msg)
	if err != nil {
		return false, err
	}
	for _, r := range recs {
		// Read only for a message with no wake of its own and none open:
		// a routing that worked since would have made one.
		if r.ID == TypeWaiting+"/"+msg+"/routing" {
			return true, nil
		}
		var wt Wait
		if json.Unmarshal(r.Data, &wt) != nil || wt.Task == "" {
			continue
		}
		st, err := s.Store.Explain(ctx, wt.Task)
		if errors.Is(err, dispatch.ErrNotFound) {
			continue
		}
		if err != nil {
			return false, err
		}
		if st.State == dispatch.Done || st.State == dispatch.Failed {
			return true, nil
		}
	}
	return false, nil
}

// Answer sends what a run started for a message ended with, as the answer
// to it, unless the session answered it by itself. A failed run whose last
// words are the plan's usage limit is told as that (limited).
func (s *Service) Answer(ctx context.Context, c Caller, session, id, body string, failed bool) (Result, error) {
	answers, err := s.Store.Answers(ctx, id)
	if err != nil {
		return Result{}, err
	}
	for _, r := range answers {
		var m Message
		if json.Unmarshal(r.Data, &m) == nil && m.Agent == c.Agent {
			return Result{ID: m.ID, To: m.To, State: "answered", Detail: "the session answered it by itself"}, nil
		}
	}
	if failed {
		if reset, ok := LimitReset(body, s.now()); ok {
			return s.limited(ctx, c, session, id, body, reset)
		}
	}
	said := strings.TrimSpace(body) != "" && body != TurnSaidNothing
	if failed || !said {
		// The answering agent's run that gave no answer: its words are
		// not one (ADR 0121).
		if orig, ok, err := s.message(ctx, id); err != nil {
			return Result{}, err
		} else if ok && orig.Answerer != "" {
			return s.notAnswered(ctx, orig, failed)
		}
	}
	if strings.TrimSpace(body) == "" {
		body = "(The run started for this message ended without saying anything.)"
	}
	return s.Send(ctx, c, session, "", body, id)
}

// TurnSaidNothing is what a lifecycle session's supervisor answers for a
// turn that ended without a word.
const TurnSaidNothing = "(The session's turn ended without saying anything.)"

// agents are the agents by name: those the cluster has a job for, and those
// that have had a session here (an interactive agent has no job).
func (s *Service) agents(ctx context.Context) (map[string]AgentInfo, error) {
	jobs, err := s.Cluster.Agents(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]AgentInfo, len(jobs))
	for n, a := range jobs {
		out[n] = a
	}
	seen, err := s.Store.Sessions(ctx, "", s.now().Add(-30*24*time.Hour))
	if err != nil {
		return nil, err
	}
	for _, x := range seen {
		if _, ok := out[x.Agent]; !ok {
			out[x.Agent] = AgentInfo{Name: x.Agent, Interactive: x.Kind == "interactive"}
		}
	}
	return out, nil
}

// The limit on runs started by messages (RunsPerSender in RunsPeriod): a
// session in a loop, or one told to by text it read, could otherwise start
// runs until the plan's limit. The owner is not limited, nor an answer
// (an exchange has its own cap, MaxDepth), nor the dispatcher's own
// messages, which its own rules bound (ADR 0120); one an
// agent's command caused counts against that command's session (CountsAs).
const (
	// TypeRun records a run started by a message, about its sender.
	TypeRun = "message.run"
	// TypeHeld records a message held by the limit, about its sender.
	TypeHeld = "message.held"
	// TypeLifted records that the owner lifted a sender's limit.
	TypeLifted = "message.limit.lifted"
	// DefaultRunsPerSender and DefaultRunsPeriod are the limit when the
	// installation sets none: a busy evening's session started a dozen.
	DefaultRunsPerSender = 24
	DefaultRunsPeriod    = 3 * time.Hour
)

// heldMark is where what start says of a message held by the limit
// gives the reason.
const heldMark = "; held: "

// heldThere is how a forward says the message it sent on was held.
const heldThere = "; held there: "

func counted(m Message) bool {
	return m.Answers == "" && runSender(m) != "" && runSender(m) != Owner
}

// runSender is the sender whose limit a run a message starts counts
// against: its own, or, for the dispatcher's, the one it was sent on for.
func runSender(m Message) string {
	if m.From == Dispatcher {
		return m.CountsAs
	}
	return m.From
}

// overLimit says whether starting this message's run would pass its
// sender's limit, and why, as the sender is told.
func (s *Service) overLimit(ctx context.Context, m Message, task string, lifted bool) (bool, string, error) {
	if lifted || !counted(m) || s.RunsPerSender < 0 {
		return false, "", nil
	}
	if _, err := s.Store.Explain(ctx, task); err == nil {
		return false, "", nil // started already: routing again starts nothing
	} else if !errors.Is(err, dispatch.ErrNotFound) {
		return false, "", err
	}
	max, period := s.RunsPerSender, s.RunsPeriod
	if max == 0 {
		max = DefaultRunsPerSender
	}
	if period <= 0 {
		period = DefaultRunsPeriod
	}
	sender := runSender(m)
	n, err := s.runsSince(ctx, sender, s.now().Add(-period))
	if err != nil || n < max {
		return false, "", err
	}
	return true, fmt.Sprintf("%s has started %d runs by messages in the last %s, the most this installation allows (dispatcher.messages.runsPerSender); "+
		"it starts when the owner lifts the limit (dispatch lift %s), and the sender's next message after the period is not held", sender, n, period, sender), nil
}

// runsSince counts the runs a sender's messages started since a time, and
// since the owner last lifted its limit.
func (s *Service) runsSince(ctx context.Context, sender string, since time.Time) (int, error) {
	lifts, err := s.Store.OfTypeAbout(ctx, TypeLifted, sender)
	if err != nil {
		return 0, err
	}
	var after int64
	for _, l := range lifts {
		after = max(after, l.Seq)
	}
	runs, err := s.Store.OfTypeAbout(ctx, TypeRun, sender)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range runs {
		if r.Seq > after && !r.Time.Before(since) {
			n++
		}
	}
	return n, nil
}

// Lift is the owner lifting a sender's limit: its count starts again, and
// the messages it held start now. It says how many.
func (s *Service) Lift(ctx context.Context, c Caller, sender string) (int, error) {
	if !c.Owner {
		return 0, fmt.Errorf("%w: only the owner lifts a sender's limit", ErrForbidden)
	}
	if strings.TrimSpace(sender) == "" {
		return 0, fmt.Errorf("%w: say whose limit: the sender's address, as the hold names it", ErrInvalid)
	}
	if err := s.Store.Emit(ctx, dispatch.Event{ID: TypeLifted + "/" + newID(), Type: TypeLifted, Source: Source, Subject: sender, Data: json.RawMessage(`{}`)}); err != nil {
		return 0, err
	}
	held, err := s.Store.OfTypeAbout(ctx, TypeHeld, sender)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, h := range held {
		var d struct{ Message string }
		if json.Unmarshal(h.Data, &d) != nil {
			continue
		}
		if _, err := s.Store.Explain(ctx, TaskPrefix+d.Message); err == nil {
			continue // started already
		}
		m, ok, err := s.message(ctx, d.Message)
		if err != nil {
			return n, err
		}
		if !ok {
			continue
		}
		if _, err := s.route(ctx, m, true); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
