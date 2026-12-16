// Package api is the dispatcher's HTTP interface and its client. Every
// caller presents a bearer token that maps to a role, and each route lists
// the roles allowed to use it, as the memory service does.
//
// The roles:
//   - owner: everything; submits work, reads the tasks and the log. The
//     service knows its token only by the token's SHA-256 (ADR 0051).
//   - agent: any agent or watcher. It may only emit events, and not of the
//     types the dispatcher and its job watcher write (task.*, job.*,
//     schedule.*): it can say what it saw, not that work started or ended.
//     Its events' IDs and sources are marked as an agent's, so that it
//     cannot take an ID the dispatcher will want.
//   - backup: reads a dump of the database, and nothing else.
//   - meter: the egress proxy's meter (ADR 0050), which emits what agents
//     used of the model as it saw them, and nothing else. It has no token
//     of its own: it is the proxy's pod, by the token the cluster makes
//     for that pod, and only it may emit model.* events.
package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/budget"
	"carman/internal/dispatch/improve"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/maintenance"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/meter"
	"carman/internal/dispatch/notice"
	"carman/internal/dispatch/slots"
	"carman/internal/dispatch/trigger"
)

type Role string

const (
	RoleOwner  Role = "owner"
	RoleAgent  Role = "agent"
	RoleBackup Role = "backup"
	// RoleHost is the owner's own machine, whose sessions run outside the
	// cluster (ADR 0049). It may only message.
	RoleHost  Role = "host"
	RoleMeter Role = "meter"
	// RoleRenewal is a container of the egress proxy's pod that renews a
	// credential, by the pod's token for its renewals (ADR
	// new-renewal-identity). It may only emit renewal.failed, which is
	// taken from nobody else but the owner.
	RoleRenewal Role = "renewal"
)

// RenewalPrefix is the prefix of the types of the renewals beside the
// egress proxy: renewal.failed, the renewal's alone to emit (and the
// owner's), and renewal.refused, the dispatcher's record of one it
// refused (ADR new-renewal-identity).
const (
	RenewalPrefix      = "renewal."
	TypeRenewalRefused = "renewal.refused"
)

var roles = []Role{RoleOwner, RoleAgent, RoleBackup, RoleHost}

// ParseTokens reads "role=token,role=token". A role may appear more than once.
func ParseTokens(s string) (map[string]Role, error) {
	tokens := map[string]Role{}
	for _, pair := range strings.Split(s, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		role, token, ok := strings.Cut(pair, "=")
		if !ok || token == "" || !slices.Contains(roles, Role(role)) {
			return nil, fmt.Errorf("token entries look like role=token with role one of owner, agent, backup, host; got %q", role)
		}
		tokens[token] = Role(role)
	}
	if len(tokens) == 0 {
		return nil, errors.New("no tokens configured")
	}
	return tokens, nil
}

// Store is the dispatcher and the reads the service shows.
type Store interface {
	dispatch.Dispatcher
	Tasks(ctx context.Context, state dispatch.State, limit int) ([]dispatch.TaskStatus, error)
	EventsOf(ctx context.Context, after int64, typ string, limit int) ([]dispatch.Record, error)
	Last(ctx context.Context, typ string, n int) ([]dispatch.Record, error)
}

type Server struct {
	Store  Store
	Tokens map[string]Role
	// OwnerSHA256 is the SHA-256 of the owner's token (ADR 0051): the
	// token itself stays on the owner's machine.
	OwnerSHA256 []byte
	// Check says whether a task can be started at all (its class names a
	// template, its payload is allowed); nil accepts every task.
	Check func(context.Context, dispatch.TaskSpec) error
	// Dump writes a dump of the database to the file; nil offers none.
	Dump func(context.Context, *os.File) error
	// Messages is messaging (ADR 0045), and Verify says which agent's pod a
	// token the cluster made for the dispatcher is; without them, there
	// are no messages.
	Messages *message.Service
	Verify   func(context.Context, string) (message.Caller, error)
	// ProxyLimits is each agent's limit at the proxy by its definition
	// (ADR 0064).
	ProxyLimits map[string]meter.Limit
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Improve is the list of improvements to the platform (ADR 0058).
	Improve *improve.Service
	// Readers are the agents that may read the log, the tasks and the
	// account's standing as the owner does, less the words of messages
	// that are not theirs.
	Readers []string
	// NoticeReaders are readers that also read the words of every notice
	// to the owner, and of each message to the owner a notice is of (ADR
	// 0134). One not among Readers reads nothing by it.
	NoticeReaders []string
	// ReadingAgent is the agent the usage reading's job is to the
	// platform: with the meter, the only writer of usage.observed, known
	// by its pod's own token (ADR 0116). Empty: none.
	ReadingAgent string
	// ProofAgents are the agents whose sessions the proof switch may be
	// armed for, and which may arm it beside the owner (ADR 0088). None:
	// it cannot be armed.
	ProofAgents []string
	// AccountAgents are the agents that may say which of the model's
	// accounts the proxy holds, beside the owner and the owner's machine.
	AccountAgents []string
	// What the proxy's meter last said of itself: the accounts it has a
	// credential for, and the one it holds.
	metered      sync.Mutex
	meterHas     []string
	meterHolds   string
	meterSaid    time.Time
	meterBinding string
	meterPlacing string
	// The renewal events refused lately, by who sent them and the type:
	// one is recorded a minute, with how many more came (renewalRefused).
	refusedMu sync.Mutex
	refused   map[string]*refusedCount
	// meterPlacingOf: the models whose new session goes elsewhere than
	// meterPlacing, and where.
	meterPlacingOf map[string]string
	// meterPlaceable: every account a new session may be placed on, and
	// the models whose list differs.
	meterPlaceable   []string
	meterPlaceableOf map[string][]string
	meterPlaceableNo []string
	// meterReads: the agent whose requests the meter sends out on the
	// account they name (the job that reads each account), if it says so.
	meterReads string
	// ModelAccounts is what the log holds of the model's accounts, for a
	// meter that switches between them (ADR 0078).
	ModelAccounts func(ctx context.Context) (meter.Logged, error)
	// Budget is the owner's priorities for the model's usage.
	Budget *budget.Service
	// Lifecycle is the session lifecycle's tasks and sessions (ADR
	// 0099); nil keeps none.
	Lifecycle *records.Service
	// Sandbox says what a task's sessions made in the sandbox and it
	// still has, for the answer to its finish (ADR 0130);
	// nil where the installation has no sandbox.
	Sandbox SandboxMade
	// Runner runs the lifecycle's sessions, each in a pod of its own; nil
	// where none is run.
	Runner *runner.Runner
	// Outside takes what watches saw and what hooks were told (ADR 0063).
	Outside *trigger.Outside
	// Slots are the node's build slots (ADR 0133); nil keeps
	// none.
	Slots *slots.Service
	// PodUsage reads what the node's pods used and the waits (ADR
	// 0132); nil where they are not kept.
	PodUsage PodUsage
	// Maintenance keeps the maintenance windows (ADR
	// 0135); nil where there are none.
	Maintenance *maintenance.Service
	Log         *slog.Logger
}

// Reserved are the prefixes of the types only the dispatcher, its job
// watcher and the owner write (installation.*: what a deploy says it
// deployed; lifecycle.*: the lifecycle's records, ADR
// 0099; notice.*: the records of notices, which a caller
// of notify-owner makes through /v1/notices; limits.*: the prices of a
// point and the strongest model's pace, ADR 0105); and,
// for model.*, the meter. Also what the dispatcher acts on as its own
// word: messages (a message.sent is routed, and makes a task, as its
// sender says), the queue and the owner's list, sessions, the
// improvement list's decisions, refused clients and missed runs, the
// room a window leaves, and the build slots' records (slot.*); pod.*:
// what the dispatcher saw of the cluster's pods (ADR 0132); maintenance.*:
// the maintenance windows, which nobody emits by hand. An agent
// writes run.usage and routine.report;
// usage.observed is the meter's, the reading job's (readingJob) and the
// owner's.
var Reserved = []string{"task.", "job.", "schedule.", "installation.", records.Prefix, MeterPrefix, "notice.", "limits.",
	"message.", "queue.", "budget.", "session.", "improvement.", "client.", "run.missed", "usage.room", "pod.", slots.Prefix, maintenance.Prefix}

// MeterPrefix is the prefix of the types the meter writes, and the only
// ones it may.
const MeterPrefix = "model."

type route struct {
	method, pattern string
	roles           []Role
	handle          func(w http.ResponseWriter, r *http.Request, role Role) (any, error)
}

// readable says a route is also for an agent the installation names as a
// reader (Server.Readers), known by its pod's own token: what the owner
// reads of the log, the tasks and the account's standing.
func (rt route) readable() bool {
	return rt.method == http.MethodGet && slices.Contains([]string{"/v1/events", "/v1/tasks", "/v1/tasks/{id}", "/v1/meter/standing",
		"/v1/usage/pods", "/v1/usage/pressure", "/v1/usage/waits"}, rt.pattern)
}

// readingJob says whether the caller is a pod of the usage reading's job,
// as its own token proves; the shared agent token never is.
func (s *Server) readingJob(role Role, c message.Caller) bool {
	return role == RoleAgent && s.ReadingAgent != "" && c.Agent == s.ReadingAgent && c.Pod != ""
}

// renewalRefused records a renewal.* event refused from a caller that is
// not the renewal (ADR new-renewal-identity): who sent it, and what it
// said, for whoever reads the log; nobody is told. A record that cannot be
// written is logged, and the refusal stands.
func (s *Server) renewalRefused(r *http.Request, role Role, e dispatch.Event) {
	c := callerOf(r)
	by := string(role)
	switch {
	case c.Pod != "":
		by = c.String()
	case role == RoleAgent:
		by = "the agents' shared token"
	}
	// One record a minute for each sender and type, with how many were
	// refused since the last: a caller that sends again and again fills
	// neither the log nor the database.
	now := s.now()
	key := by + "\x00" + clip(e.Type, 200)
	s.refusedMu.Lock()
	if s.refused == nil || len(s.refused) > 1000 {
		s.refused = map[string]*refusedCount{}
	}
	rc := s.refused[key]
	if rc != nil && now.Sub(rc.at) < time.Minute {
		rc.more++
		s.refusedMu.Unlock()
		return
	}
	more := 0
	if rc != nil {
		more = rc.more
	}
	s.refused[key] = &refusedCount{at: now}
	s.refusedMu.Unlock()
	rec := map[string]any{"type": clip(e.Type, 200), "by": by, "role": role, "agent": c.Agent, "pod": c.Pod, "id": clip(e.ID, 200), "source": clip(e.Source, 200)}
	if more > 0 {
		rec["more_refused"] = more
	}
	if len(e.Data) > 0 && len(e.Data) <= 4096 && json.Valid(e.Data) {
		rec["data"] = e.Data
	}
	data, _ := json.Marshal(rec)
	ev := dispatch.Event{ID: "dispatcher/renewal-refused/" + randomID(), Type: TypeRenewalRefused, Subject: clip(e.Subject, 200), Source: "dispatcher", Data: data}
	if err := s.Store.Emit(context.WithoutCancel(r.Context()), ev); err != nil && s.Log != nil {
		s.Log.Warn("a refused renewal event was not recorded", "by", by, "type", e.Type, "error", err)
	}
	if s.Log != nil {
		s.Log.Warn("an event of a renewal from a caller that is not the renewal was refused", "by", by, "type", e.Type, "id", e.ID)
	}
}

// refusedCount is when a refused renewal event of a sender and type was
// last recorded, and how many have been refused since.
type refusedCount struct {
	at   time.Time
	more int
}

// reader says whether the caller is an agent named as a reader.
func (s *Server) reader(role Role, c message.Caller) bool {
	return role == RoleAgent && c.Agent != "" && c.Pod != "" && slices.Contains(s.Readers, c.Agent)
}

// noticeReader says whether the caller is a reader named also as a reader
// of the notices' words (ADR 0134).
func (s *Server) noticeReader(role Role, c message.Caller) bool {
	return s.reader(role, c) && slices.Contains(s.NoticeReaders, c.Agent)
}

func (s *Server) routes() []route {
	owner, emitters, dumpers := []Role{RoleOwner}, []Role{RoleOwner, RoleAgent, RoleMeter, RoleRenewal}, []Role{RoleOwner, RoleBackup}
	messengers := []Role{RoleOwner, RoleAgent, RoleHost}
	return []route{
		{http.MethodPost, "/v1/events", emitters, s.emit},
		{http.MethodGet, "/v1/events", owner, s.events},
		{http.MethodPost, "/v1/tasks", owner, s.submit},
		{http.MethodGet, "/v1/tasks", owner, s.tasks},
		{http.MethodGet, "/v1/tasks/{id}", owner, s.task},
		{http.MethodGet, "/v1/dump", dumpers, s.dump},
		{http.MethodGet, "/v1/meter/standing", []Role{RoleOwner, RoleMeter}, s.standing},
		{http.MethodGet, "/v1/meter/trials", []Role{RoleOwner, RoleMeter}, s.trialsUsed},
		{http.MethodGet, "/v1/meter/accounts", []Role{RoleOwner, RoleMeter}, s.modelAccounts},
		{http.MethodGet, "/v1/meter/bindings", []Role{RoleOwner, RoleMeter}, s.modelBindings},
		{http.MethodGet, "/v1/model/account", messengers, s.accountHeld},
		{http.MethodPost, "/v1/model/account", messengers, s.accountHold},
		{http.MethodGet, "/v1/model/proof", messengers, s.proofShown},
		{http.MethodPost, "/v1/model/proof", messengers, s.proofArm},
		{http.MethodGet, "/v1/usage/latest", []Role{RoleOwner, RoleAgent}, s.usageLatest},
		{http.MethodGet, "/v1/usage/pods", owner, s.usagePods},
		{http.MethodGet, "/v1/usage/pressure", owner, s.usagePressure},
		{http.MethodGet, "/v1/usage/waits", owner, s.usageWaits},
		{http.MethodGet, "/v1/deployed", messengers, s.deployed},
		{http.MethodGet, "/v1/whoami", messengers, s.whoami},
		{http.MethodGet, "/v1/peers", messengers, s.peers},
		{http.MethodPost, "/v1/sessions/{id}/visited", owner, s.visited},
		{http.MethodPost, "/v1/notices", []Role{RoleOwner, RoleAgent, RoleHost, RoleBackup}, s.noticeCalled},
		{http.MethodPost, "/v1/notices/maker", messengers, s.noticeToMaker},
		{http.MethodPost, "/v1/messages", messengers, s.send},
		{http.MethodGet, "/v1/messages/{id}", messengers, s.messageStatus},
		{http.MethodPost, "/v1/messages/{id}/answer", messengers, s.answer},
		{http.MethodGet, "/v1/timed", messengers, s.timed},
		{http.MethodPost, "/v1/timed/{id}/cancel", messengers, s.cancelTimed},
		{http.MethodGet, "/v1/inbox", messengers, s.inbox},
		{http.MethodPost, "/v1/inbox/take", messengers, s.take},
		{http.MethodPost, "/v1/inbox/read", messengers, s.read},
		{http.MethodPost, "/v1/sessions", messengers, s.presence},
		{http.MethodPost, "/v1/sessions/opening", messengers, s.opening},
		{http.MethodPost, "/v1/sessions/closing", messengers, s.closing},
		{http.MethodPost, "/v1/sessions/model", messengers, s.modelReported},
		{http.MethodPost, "/v1/lifecycle/report", []Role{RoleAgent}, s.sessionReport},
		{http.MethodPost, "/v1/lifecycle/attach", []Role{RoleOwner, RoleHost}, s.sessionAttach},
		{http.MethodPost, "/v1/lifecycle/key", []Role{RoleOwner, RoleHost}, s.sessionKey},
		{http.MethodPost, "/v1/lifecycle/open", []Role{RoleOwner, RoleHost}, s.lifecycleOpen},
		{http.MethodPost, "/v1/watch", messengers, s.watch},
		{http.MethodPost, "/v1/senders/lift", owner, s.lift},
		{http.MethodGet, "/v1/attend", []Role{RoleAgent, RoleHost}, s.attending},
		{http.MethodPost, "/v1/attend/gone", []Role{RoleAgent, RoleHost}, s.gone},
		{http.MethodGet, "/v1/attend/reopen", []Role{RoleAgent}, s.reopening},
		{http.MethodPost, "/v1/attend/hold", []Role{RoleAgent, RoleHost}, s.hold},
		{http.MethodPost, "/v1/attend/limited", []Role{RoleAgent}, s.limited},
		{http.MethodPost, "/v1/attend/compact", []Role{RoleAgent}, s.compactAsked},
		{http.MethodPost, "/v1/watches/{name}", []Role{RoleOwner, RoleAgent}, s.observed},
		{http.MethodGet, "/v1/budget/priorities", messengers, s.priorities},
		{http.MethodPost, "/v1/budget/priorities", messengers, s.prioritySet},
		{http.MethodPost, "/v1/budget/items", messengers, s.priorityItem},
		{http.MethodGet, "/v1/lifecycle/tasks", messengers, s.lifecycleTasks},
		{http.MethodPost, "/v1/lifecycle/tasks", messengers, s.lifecycleCreate},
		{http.MethodGet, "/v1/lifecycle/tasks/{id}", messengers, s.lifecycleTask},
		{http.MethodPost, "/v1/lifecycle/tasks/{id}", messengers, s.lifecycleChange},
		{http.MethodGet, "/v1/improvements", messengers, s.improvements},
		{http.MethodPost, "/v1/improvements", messengers, s.improvementAdd},
		{http.MethodGet, "/v1/improvements/evidence", messengers, s.evidence},
		{http.MethodPost, "/v1/improvements/survey", messengers, s.surveyed},
		{http.MethodGet, "/v1/improvements/{id}", messengers, s.improvement},
		{http.MethodPost, "/v1/improvements/{id}", messengers, s.improvementChange},
		{http.MethodPost, "/v1/improvements/{id}/brief", messengers, s.improvementBrief},
		{http.MethodGet, "/v1/slots", messengers, s.slotsShown},
		{http.MethodGet, "/v1/slots/summary", messengers, s.slotsSummary},
		{http.MethodPost, "/v1/slots/mode", []Role{RoleOwner}, s.slotsMode},
		{http.MethodPost, "/v1/slots", []Role{RoleAgent}, s.slotTake},
		{http.MethodPost, "/v1/slots/unslotted", []Role{RoleAgent}, s.slotUnslotted},
		{http.MethodPost, "/v1/slots/{id}/give", []Role{RoleAgent}, s.slotGive},
		{http.MethodGet, "/v1/maintenance", messengers, s.maintenanceShown},
		{http.MethodPost, "/v1/maintenance", []Role{RoleOwner, RoleHost}, s.maintenanceChange},
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	for _, rt := range s.routes() {
		mux.HandleFunc(rt.method+" "+rt.pattern, s.serve(rt))
	}
	// A hook's caller has no token of ours: it is checked by its signature.
	mux.HandleFunc("POST /v1/hooks/{name}", s.hook)
	return mux
}

var (
	errUnauthorized = errors.New("missing or unknown token")
	errForbidden    = errors.New("this role may not do that")
	errBadRequest   = errors.New("bad request")
	errWritten      = errors.New("the answer was written")
	// errHeld: a rule holds back what was asked, for now (409).
	errHeld = errors.New("held")
)

func (s *Server) serve(rt route) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		role, caller, err := s.authenticate(r)
		r = r.WithContext(context.WithValue(r.Context(), callerKey{}, caller))
		if err == nil && !slices.Contains(rt.roles, role) && !(rt.readable() && s.reader(role, caller)) {
			err = fmt.Errorf("%w: %s %s is for %v", errForbidden, rt.method, rt.pattern, rt.roles)
			if rt.readable() {
				err = fmt.Errorf("%w, and for the agents the installation names as readers of the log (dispatcher.readers), by their pod's own token", err)
			}
		}
		var body any
		if err == nil {
			body, err = rt.handle(w, r, role)
		}
		if errors.Is(err, errWritten) {
			return
		}
		status := http.StatusOK
		if err != nil {
			status = statusFor(err)
			if status == http.StatusInternalServerError {
				s.Log.Error("request failed", "method", r.Method, "path", r.URL.Path, "role", role, "error", err)
			}
			body = map[string]string{"error": err.Error()}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(body)
	}
}

func statusFor(err error) int {
	switch {
	case errors.Is(err, errUnauthorized):
		return http.StatusUnauthorized
	case errors.Is(err, errForbidden):
		return http.StatusForbidden
	case errors.Is(err, dispatch.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, errHeld):
		return http.StatusConflict
	case errors.Is(err, errBadRequest), errors.Is(err, dispatch.ErrInvalid):
		return http.StatusBadRequest
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusInternalServerError
}

func (s *Server) authenticate(r *http.Request) (Role, message.Caller, error) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return "", message.Caller{}, errUnauthorized
	}
	if sum := sha256.Sum256([]byte(token)); len(s.OwnerSHA256) == sha256.Size && subtle.ConstantTimeCompare(sum[:], s.OwnerSHA256) == 1 {
		return RoleOwner, message.Caller{Owner: true}, nil
	}
	for known, role := range s.Tokens {
		if subtle.ConstantTimeCompare([]byte(known), []byte(token)) == 1 {
			if role == RoleHost {
				if s.Messages == nil || s.Messages.Place == "" {
					return "", message.Caller{}, fmt.Errorf("%w: this dispatcher names no place for the owner's machine (DISPATCHER_PLACE)", errUnauthorized)
				}
				return role, message.Caller{Host: true, Agent: s.Messages.Place}, nil
			}
			return role, message.Caller{Owner: role == RoleOwner}, nil
		}
	}
	// A pod's own token for the dispatcher: an agent, and which one.
	if s.Verify != nil && strings.Count(token, ".") == 2 {
		c, err := s.Verify(r.Context(), token)
		if err != nil {
			s.Log.Warn("a token was refused", "error", err)
			// One that still names its pod is counted: refused again and
			// again, it is recorded once and shown (message.Refused).
			var rc *message.RefusedCaller
			if errors.As(err, &rc) && s.Messages != nil {
				// Not on the request's own context: a client that hangs up
				// would leave it recorded and the owner not told.
				s.Messages.Refused(context.WithoutCancel(r.Context()), rc.Pod, rc.PodUID, rc.Why)
			}
			return "", message.Caller{}, fmt.Errorf("%w: %v", errUnauthorized, err)
		}
		if c.Meter {
			return RoleMeter, c, nil
		}
		if c.Renewal {
			return RoleRenewal, c, nil
		}
		return RoleAgent, c, nil
	}
	return "", message.Caller{}, errUnauthorized
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %v", errBadRequest, err)
	}
	return nil
}

func randomID() string {
	b := make([]byte, 12)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// EmitRequest is an event as a caller sends it. ID and Source may be empty.
type EmitRequest struct {
	ID      string          `json:"id,omitempty"`
	Type    string          `json:"type"`
	Subject string          `json:"subject,omitempty"`
	Source  string          `json:"source,omitempty"`
	Time    time.Time       `json:"time,omitzero"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (s *Server) emit(_ http.ResponseWriter, r *http.Request, role Role) (any, error) {
	var req EmitRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if req.Type == "" {
		return nil, fmt.Errorf("%w: an event needs a type", errBadRequest)
	}
	e := dispatch.Event{ID: req.ID, Type: req.Type, Subject: req.Subject, Source: req.Source, Time: req.Time, Data: req.Data}
	if e.ID == "" {
		e.ID = randomID()
	}
	// A renewal that failed is an alarm to the owner (a person must sign
	// in again): it is taken from the renewal beside the egress proxy, by
	// that pod's token for its renewals, and from the owner; from anyone
	// else (an agent's pod with the shared token or its own, the meter)
	// it is refused and the refusal recorded (ADR new-renewal-identity).
	// The renewal says nothing else.
	if role == RoleRenewal && e.Type != notice.TypeRenewalFailed {
		return nil, fmt.Errorf("%w: the renewal emits only events of type %s", errForbidden, notice.TypeRenewalFailed)
	}
	if strings.HasPrefix(e.Type, RenewalPrefix) && role != RoleOwner && role != RoleRenewal {
		s.renewalRefused(r, role, e)
		return nil, fmt.Errorf("%w: events of type %s* are taken from the renewal beside the egress proxy, by its pod's token for the renewals, and from the owner", errForbidden, RenewalPrefix)
	}
	// The meter writes what it saw, and readings of the account's standing
	// from the answers' headers; an agent's limit is the owner's word.
	if role == RoleMeter && (!strings.HasPrefix(e.Type, MeterPrefix) || e.Type == meter.TypeModelLimit || e.Type == meter.TypeModelProof) && e.Type != meter.TypeUsageObserved {
		return nil, fmt.Errorf("%w: the meter emits only events of type %s* and %s, and not %s or %s", errForbidden, MeterPrefix, meter.TypeUsageObserved, meter.TypeModelLimit, meter.TypeModelProof)
	}
	// A maintenance window holds notices: it is opened and closed only
	// by its rules (dispatcher maintenance), the owner's emit included.
	if strings.HasPrefix(e.Type, maintenance.Prefix) {
		return nil, fmt.Errorf("%w: events of type %s* are the dispatcher's own: dispatcher maintenance open|close", errForbidden, maintenance.Prefix)
	}
	// The lifecycle's records change only with their events, written by
	// the dispatcher in one transaction: nobody emits those by hand.
	if strings.HasPrefix(e.Type, records.Prefix) {
		return nil, fmt.Errorf("%w: events of type %s* are the dispatcher's own, written with the records they change (dispatcher task ...)", errForbidden, records.Prefix)
	}
	// Admission, the queue, the plan and limits act on readings: only the
	// meter, the reading job's pods and the owner write them (ADR
	// 0116).
	if e.Type == meter.TypeUsageObserved && role != RoleOwner && role != RoleMeter && !s.readingJob(role, callerOf(r)) {
		return nil, fmt.Errorf("%w: events of type %s are written by the meter, the owner, and the usage reading's job by its pod's own token for the dispatcher", errForbidden, e.Type)
	}
	if role != RoleOwner && role != RoleMeter {
		for _, p := range append(slices.Clone(Reserved), trigger.Reserved...) {
			if strings.HasPrefix(e.Type, p) {
				return nil, fmt.Errorf("%w: events of type %s* are not this role's to emit", errForbidden, p)
			}
		}
	}
	if role != RoleOwner {
		prefix := string(role)
		if c := callerOf(r); c.Agent != "" {
			prefix += "/" + c.Agent
		}
		e.ID = prefix + "/" + e.ID
		e.Source = strings.TrimSuffix(prefix+"/"+e.Source, "/")
	} else if e.Source == "" {
		e.Source = string(RoleOwner)
	}
	if err := s.Store.Emit(r.Context(), e); err != nil {
		return nil, err
	}
	if role == RoleMeter && e.Type == meter.TypeModelAccountFor && s.Messages != nil {
		var sw meter.Switch
		_ = json.Unmarshal(e.Data, &sw)
		line := fmt.Sprintf("The proxy now sends requests of %s on the model's account %s", e.Subject, sw.To)
		if sw.To == sw.Held {
			line = fmt.Sprintf("The proxy sends requests of %s on the account it holds again (%s)", e.Subject, sw.To)
		}
		if sw.Why != "" {
			line += ": " + sw.Why
		}
		if err := s.Messages.FromDispatcher(r.Context(), message.Owner, line+".", message.CauseOf(e)); err != nil && s.Log != nil {
			s.Log.Warn("the owner was not told of a change of a model's account", "error", err)
		}
	}
	if role == RoleMeter && (e.Type == meter.TypeBinding || e.Type == meter.TypeBindingWould) && s.Messages != nil {
		// A session the meter keeps on an account to be compacted (ADR
		// 0088): its pod's watcher is to ask its harness. And one the
		// meter stopped waiting for.
		var w meter.Would
		if json.Unmarshal(e.Data, &w) == nil && w.Session != "" {
			var err error
			switch {
			case w.Kind == "leaving":
				want := message.Compaction{Account: w.From, Limit: w.Limit, Rest: w.Until, Shadow: !w.Live, Reason: compactReason(w)}
				if w.AskBy != nil {
					want.AskBy = *w.AskBy
				}
				_, err = s.Messages.WantCompaction(r.Context(), w.Session, want)
			case (w.Kind == "moved" || w.Kind == "stays") && strings.HasPrefix(w.Compacted, "not compacted"):
				err = s.Messages.LeftUncompacted(r.Context(), w.Session, w.Compacted)
			case w.Kind == "lapsed":
				err = s.Messages.LeftUncompacted(r.Context(), w.Session, "not compacted: its binding lapsed")
			}
			if err != nil && s.Log != nil {
				s.Log.Warn("a session's compaction was not recorded", "session", w.Session, "kind", w.Kind, "error", err)
			}
		}
	}
	if role == RoleMeter && e.Type == meter.TypeBinding && s.Messages != nil {
		// Where sessions are bound to accounts and that decides: the owner
		// is told when the API refuses an account, once for each limit. Not
		// when a reading of the account found it and no session was bound
		// there: nothing moves, and the event is the record.
		var w meter.Would
		if json.Unmarshal(e.Data, &w) == nil && w.Kind == "rested" && w.Live && !w.Over && w.Reading && w.Bound != nil && *w.Bound == 0 {
			if s.Log != nil {
				s.Log.Info("an account rests, found by a reading with no session bound to it: recorded, not told", "account", w.From, "limit", w.Limit, "event", e.ID)
			}
		} else if w.Kind == "rested" && w.Live || w.Kind == "full" && w.Live && w.Bound != nil && *w.Bound > 0 {
			line := restedLine(w)
			if err := s.Messages.FromDispatcher(r.Context(), message.Owner, line+".", message.CauseOf(e)); err != nil && s.Log != nil {
				s.Log.Warn("the owner was not told that an account rests", "error", err)
			}
		}
	}
	if role == RoleMeter && e.Type == meter.TypeModelAccount && s.Messages != nil {
		// The proxy changed the model's account by itself: the owner is
		// told, in one line.
		var sw meter.Switch
		_ = json.Unmarshal(e.Data, &sw)
		line := fmt.Sprintf("The proxy now holds the model's account %s", e.Subject)
		if sw.From != "" {
			line += " (it held " + sw.From + ")"
		}
		if sw.Why != "" {
			line += ": " + sw.Why
		}
		if err := s.Messages.FromDispatcher(r.Context(), message.Owner, line+".", message.CauseOf(e)); err != nil && s.Log != nil {
			s.Log.Warn("the owner was not told of a change of the model's account", "error", err)
		}
	}
	return map[string]string{"id": e.ID}, nil
}

// compactReason is why a session the meter keeps to be compacted is to
// compact: its account is past a limit, or at its weekly line.
func compactReason(w meter.Would) string {
	if w.Line {
		return message.CompactAtLine
	}
	return message.CompactAtLimit
}

// restedLine is what the owner is told when an account begins to rest
// where bindings decide: refused by the API, or answered past its limit on
// extra usage, which is not a refusal and is paid for apart from the plan.
func restedLine(w meter.Would) string {
	limit, until := strings.TrimPrefix(w.Limit, "own/"), time.Unix(w.Until, 0).UTC().Format("2006-01-02 15:04 UTC")
	if w.Kind == "full" {
		// Not refused: a reading shows it at its line, and its sessions
		// leave it before it is.
		return "The model's account " + w.From + " is at its line, short of its limit: " + w.Why
	}
	if w.Over {
		line := fmt.Sprintf("The model's account %s is past its limit for %s and the API answers it on extra usage, which is paid for apart from the plan. The sessions bound to it move to another account as they ask, where one has room; where none has, they stay and go on being answered on extra usage until %s",
			w.From, limit, until)
		if w.Extra == "use" {
			return line + ". New sessions are placed elsewhere while another account has room, and on it, on extra usage, when every account rests (extraUsage: use). " + restedBy(w)
		}
		if strings.HasPrefix(w.Extra, "compact") {
			// What it does, at its honest size.
			return fmt.Sprintf("The model's account %s is past its limit for %s and the API answers it on extra usage, which is paid for apart from the plan, until %s. "+
				"A session with a large prompt there is asked to compact first, which those usage credits pay for, and moves to another account after, small: one that is idle, and one whose turn in flight ends within the bound; "+
				"a longer turn moves as it is, and so does a small session, at once. No new session is placed on it (extraUsage: %s). %s",
				w.From, limit, until, w.Extra, restedBy(w))
		}
		return line + ". No new session is placed on it: when every other account is refused, new work waits (extraUsage: avoid). " + restedBy(w)
	}
	if w.Bound != nil && *w.Bound == 0 {
		return fmt.Sprintf("The model's account %s was refused by the API for %s and takes no new session that limit binds until %s. %s, so none moves",
			w.From, limit, until, restedBy(w))
	}
	return fmt.Sprintf("The model's account %s was refused by the API for %s and takes no new session that limit binds until %s; the sessions bound to it move to another account as they ask. %s",
		w.From, limit, until, restedBy(w))
}

// restedBy says what found an account resting and how many sessions were
// bound to it then.
func restedBy(w meter.Would) string {
	agent := orWord(w.Agent, "unknown")
	by := "a request of agent " + agent
	switch {
	case w.Reading:
		by = "the usage reading, which asks each account by name (agent " + agent + ")"
	case w.AskedBy != "":
		id := w.AskedBy
		if len(id) > 8 {
			id = id[:8]
		}
		by = fmt.Sprintf("a request of session %s (agent %s)", id, agent)
	}
	switch {
	case w.Bound == nil:
		return "Found by " + by
	case *w.Bound == 0:
		return fmt.Sprintf("Found by %s; no session was bound to it", by)
	case *w.Bound == 1:
		return fmt.Sprintf("Found by %s; 1 session was bound to it", by)
	}
	return fmt.Sprintf("Found by %s; %d sessions were bound to it", by, *w.Bound)
}

func orWord(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// Placing is the account a session new now is placed on, where the meter's
// bindings decide and it has said so within the last minutes: what the
// queue and the admission rule judge, in place of the account held.
func (s *Server) Placing() (string, bool) {
	return s.PlacingOf("")
}

// PlacingOf is the same for a session of a model: an account's limit for
// that model alone may send it elsewhere than a session of any other.
func (s *Server) PlacingOf(model string) (string, bool) {
	s.metered.Lock()
	defer s.metered.Unlock()
	if s.meterBinding != "live" || s.meterPlacing == "" || time.Since(s.meterSaid) > 5*time.Minute {
		return "", false
	}
	if to := s.meterPlacingOf[model]; to != "" && model != "" {
		return to, true
	}
	return s.meterPlacing, true
}

// PlacingElsewhere is the models whose new session is placed elsewhere
// than Placing says, and where each goes.
func (s *Server) PlacingElsewhere() map[string]string {
	if _, live := s.Placing(); !live {
		return nil
	}
	s.metered.Lock()
	defer s.metered.Unlock()
	return maps.Clone(s.meterPlacingOf)
}

// PlaceableOf is every account a session of a model new now may be
// placed on, where the meter's bindings decide and it has said so within
// the last minutes (ADR 0108): the queue and the admission rule
// admit work while one of them has room. A meter that names only where
// a session goes gives that account alone.
func (s *Server) PlaceableOf(model string) ([]string, bool) {
	if _, live := s.Placing(); !live {
		return nil, false
	}
	s.metered.Lock()
	defer s.metered.Unlock()
	return meter.PlaceableFor(model, s.meterPlacing, s.meterPlacingOf, s.meterPlaceable, s.meterPlaceableOf), true
}

// Placement is all the meter last said of where a new session goes and
// may go, in one look, where its bindings decide (ADR 0108).
func (s *Server) Placement() (meter.Placement, bool) {
	s.metered.Lock()
	defer s.metered.Unlock()
	if s.meterBinding != "live" || s.meterPlacing == "" || time.Since(s.meterSaid) > 5*time.Minute {
		return meter.Placement{}, false
	}
	p := meter.Placement{To: s.meterPlacing, Of: maps.Clone(s.meterPlacingOf),
		May: meter.PlaceableFor("", s.meterPlacing, s.meterPlacingOf, s.meterPlaceable, s.meterPlaceableOf), NoRoom: slices.Clone(s.meterPlaceableNo)}
	for m, may := range s.meterPlaceableOf {
		if p.MayOf == nil {
			p.MayOf = map[string][]string{}
		}
		p.MayOf[m] = slices.Clone(may)
	}
	return p, true
}

// accountList is a list of accounts' names, comma-separated, of so many
// and no more.
func accountList(s string) []string {
	var out []string
	for _, n := range strings.Split(s, ",") {
		if n = strings.TrimSpace(n); n != "" && len(out) < 64 {
			out = append(out, n)
		}
	}
	return out
}

// KeptBindings is what the log holds of sessions bound to accounts (ADR
// 0088): the table as a meter last kept it, and
// what was told since. A meter that starts takes up from it.
type KeptBindings struct {
	Table *meter.BindingTable `json:"table,omitempty"`
	Since []meter.Would       `json:"since,omitempty"`
	// Active are the sessions that asked the model within the last hour
	// and a little, by the meter's records of use: the ones at work, for
	// a meter whose bindings begin to decide, and when each last asked,
	// for one that takes a table up.
	Active map[string]ActiveSession `json:"active,omitempty"`
}

// ActiveSession is a session at work, by the meter's records of use: when
// it last asked, its agent, and the model it read the most cached prompt
// on, which is its main thread's.
type ActiveSession struct {
	Last  time.Time `json:"last"`
	Agent string    `json:"agent,omitempty"`
	Model string    `json:"model,omitempty"`
}

func (s *Server) modelBindings(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	var out KeptBindings
	after := int64(0)
	last, err := s.Store.Last(r.Context(), meter.TypeBindingTable, 1)
	if err != nil {
		return nil, err
	}
	if len(last) == 1 {
		var t meter.BindingTable
		if json.Unmarshal(last[0].Data, &t) == nil {
			out.Table, after = &t, last[0].Seq
		}
	}
	var told []dispatch.Record
	for _, typ := range []string{meter.TypeBindingWould, meter.TypeBinding} {
		var recs []dispatch.Record
		if out.Table != nil {
			recs, err = s.Store.EventsOf(r.Context(), after, typ, 1000)
		} else {
			// No table kept yet: what was told lately says the same, less well.
			recs, err = s.Store.Last(r.Context(), typ, 1000)
		}
		if err != nil {
			return nil, err
		}
		told = append(told, recs...)
	}
	sort.SliceStable(told, func(i, j int) bool { return told[i].Seq < told[j].Seq })
	for _, rec := range told {
		var w meter.Would
		if json.Unmarshal(rec.Data, &w) == nil && w.Kind != "" {
			out.Since = append(out.Since, w)
		}
	}
	// The sessions at work, by what the meter recorded of use.
	used, err := s.Store.Last(r.Context(), meter.TypeModelUsage, 2000)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	most := map[string]int64{}
	for _, rec := range used {
		var u meter.Record
		if json.Unmarshal(rec.Data, &u) != nil || now.Sub(u.To) > 70*time.Minute || u.Provider != "" {
			continue
		}
		cached := u.Tokens["cache_read_input_tokens"] + u.Tokens["cache_creation_input_tokens"]
		for _, id := range u.Sessions {
			if out.Active == nil {
				out.Active = map[string]ActiveSession{}
			}
			a := out.Active[id]
			if u.To.After(a.Last) {
				a.Last = u.To
			}
			if a.Agent == "" {
				a.Agent = u.Agent
			}
			if u.Model != "" && (a.Model == "" || cached > most[id]) {
				a.Model, most[id] = u.Model, cached
			}
			out.Active[id] = a
		}
	}
	return out, nil
}

func (s *Server) modelAccounts(_ http.ResponseWriter, r *http.Request, role Role) (any, error) {
	if q := r.URL.Query(); role == RoleMeter && q.Has("have") {
		s.metered.Lock()
		s.meterHas, s.meterHolds, s.meterSaid, s.meterBinding, s.meterPlacing = nil, q.Get("holding"), time.Now(), q.Get("binding"), q.Get("placing")
		s.meterPlacingOf, s.meterReads = nil, q.Get("reading")
		s.meterPlaceable, s.meterPlaceableOf, s.meterPlaceableNo = accountList(q.Get("placeable")), nil, nil
		for _, m := range q["placeable_none"] {
			if m == "*" {
				m = ""
			}
			if len(s.meterPlaceableNo) < 65 && !slices.Contains(s.meterPlaceableNo, m) {
				s.meterPlaceableNo = append(s.meterPlaceableNo, m)
			}
		}
		for _, of := range q["placeable_of"] {
			// MODEL=ACCOUNT,ACCOUNT, of so many models and no more.
			if m, to, ok := strings.Cut(of, "="); ok && m != "" && len(accountList(to)) > 0 && len(s.meterPlaceableOf) < 64 {
				if s.meterPlaceableOf == nil {
					s.meterPlaceableOf = map[string][]string{}
				}
				s.meterPlaceableOf[m] = accountList(to)
			}
		}
		for _, of := range q["placing_of"] {
			// MODEL=ACCOUNT, of so many models and no more.
			if m, to, ok := strings.Cut(of, "="); ok && m != "" && to != "" && len(s.meterPlacingOf) < 64 {
				if s.meterPlacingOf == nil {
					s.meterPlacingOf = map[string]string{}
				}
				s.meterPlacingOf[m] = to
			}
		}
		for _, n := range strings.Split(q.Get("have"), ",") {
			if n != "" {
				s.meterHas = append(s.meterHas, n)
			}
		}
		s.metered.Unlock()
	}
	l := meter.Logged{Accounts: map[string]meter.LoggedAccount{}}
	if s.ModelAccounts != nil {
		var err error
		if l, err = s.ModelAccounts(r.Context()); err != nil {
			return nil, err
		}
	}
	if role == RoleMeter {
		// The proof switch: what is armed now, if anything is.
		if now, err := s.proofNow(r); err == nil {
			l.Proof = now.Armed
		}
	}
	if role == RoleMeter && s.Messages != nil {
		// Compaction at the limit: whose harness can be asked, and what
		// became of the compactions the meter waits for.
		if ids, err := s.Messages.Compactable(r.Context()); err == nil {
			l.Compactable = ids
		}
		for _, id := range r.URL.Query()["leaving"] {
			state, err := s.Messages.CompactionOf(r.Context(), id)
			if err != nil || state == "" {
				continue
			}
			if l.Compact == nil {
				l.Compact = map[string]string{}
			}
			l.Compact[id] = state
		}
	}
	var err error
	l.For, err = s.heldFor(r.Context())
	return l, err
}

// Record is a log entry as the API shows it.
type Record struct {
	Seq int64 `json:"seq"`
	dispatch.Event
}

func intParam(r *http.Request, name string, def, most int64) (int64, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%w: %s is a number", errBadRequest, name)
	}
	if most > 0 && n > most {
		n = most
	}
	return n, nil
}

// events is the log: after a sequence number (?after=, ?type=, ?limit=),
// or its last records (?last=, ?type=).
func (s *Server) events(_ http.ResponseWriter, r *http.Request, role Role) (any, error) {
	typ := r.URL.Query().Get("type")
	limit, err := intParam(r, "limit", 100, 1000)
	if err != nil {
		return nil, err
	}
	var recs []dispatch.Record
	if r.URL.Query().Has("last") {
		last, err := intParam(r, "last", 20, 1000)
		if err != nil {
			return nil, err
		}
		recs, err = s.Store.Last(r.Context(), typ, int(last))
		if err != nil {
			return nil, err
		}
	} else {
		after, err := intParam(r, "after", 0, 0)
		if err != nil {
			return nil, err
		}
		if typ == "" {
			recs, err = s.Store.Events(r.Context(), after, int(limit))
		} else {
			recs, err = s.Store.EventsOf(r.Context(), after, typ, int(limit))
		}
		if err != nil {
			return nil, err
		}
	}
	out := make([]Record, len(recs))
	c := callerOf(r)
	notices := s.noticeReader(role, c)
	mine := map[string]bool{}
	for i, rec := range recs {
		out[i] = Record{Seq: rec.Seq, Event: rec.Event}
		if role != RoleOwner {
			out[i].Data = s.withoutWords(r, c.Agent, notices, rec.Event, mine)
		}
	}
	return out, nil
}

// Withheld stands in a message's event for its words, for a reader that is
// neither its sender's agent nor its addressee's.
const Withheld = "[withheld: a message between others; its sender, addressee and time are here, its words are theirs]"

// withoutWords is an event's data as a named reader sees it: a message's
// words (message.sent, message.timed, message.refused) only where the
// reader's agent sent it or it is for that agent or a session of its. A
// reader of the notices' words (notices: ADR 0134) reads
// every notice's words, and those of every message sent to the owner,
// which is what a notice of a message is of; not a message the owner
// sent, nor one to the owner that was refused or is still timed.
func (s *Server) withoutWords(r *http.Request, agent string, notices bool, e dispatch.Event, mine map[string]bool) json.RawMessage {
	if strings.HasPrefix(e.Type, "notice.") {
		if notices {
			return e.Data
		}
		return s.noticeWithoutWords(r, agent, e, mine)
	}
	if !strings.HasPrefix(e.Type, "message.") {
		return e.Data
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(e.Data, &m) != nil {
		return e.Data
	}
	if _, has := m["body"]; !has {
		return e.Data
	}
	str := func(k string) string {
		var v string
		_ = json.Unmarshal(m[k], &v)
		return v
	}
	if str("agent") == agent || s.party(r, agent, str("to"), mine) || s.party(r, agent, str("from"), mine) ||
		notices && e.Type == message.TypeSent && str("to") == message.Owner {
		return e.Data
	}
	m["body"], _ = json.Marshal(Withheld)
	out, err := json.Marshal(m)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return out
}

// party says whether an address is the reader's agent or a session of it.
func (s *Server) party(r *http.Request, agent, addr string, mine map[string]bool) bool {
	if addr == message.AgentAddress(agent) {
		return true
	}
	id, ok := strings.CutPrefix(addr, "session/")
	if !ok || s.Messages == nil {
		return false
	}
	if known, seen := mine[id]; seen {
		return known
	}
	x, found, err := s.Messages.Store.GetSession(r.Context(), id)
	mine[id] = err == nil && found && x.Agent == agent
	return mine[id]
}

// WithheldNotice stands in a notice's record for its words, for a reader
// whose agent did not raise it.
const WithheldNotice = "[withheld: a notice raised by another; who raised it, why, and when are here, its words are theirs]"

// noticeWithoutWords is a record of a notice as a named reader sees it:
// its title and text only where the reader's agent raised it (its call of
// notify-owner, its message to the owner), or where it is the dispatcher's
// about its own log (a job's end, a miss), which the reader reads anyway.
// A notice of a message the dispatcher sent is that message's words, which
// a reader does not read either. Who raised it and why stay.
func (s *Server) noticeWithoutWords(r *http.Request, agent string, e dispatch.Event, mine map[string]bool) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(e.Data, &m) != nil {
		return json.RawMessage(`{}`)
	}
	_, title := m["title"]
	_, text := m["text"]
	if !title && !text {
		return e.Data // notice.replaced: which event, and why; no words
	}
	str := func(k string) string {
		var v string
		_ = json.Unmarshal(m[k], &v)
		return v
	}
	keep := false
	switch e.Type {
	case notice.TypeCalled:
		keep = str("agent") != "" && str("agent") == agent
	default:
		about := str("about")
		if about == "" { // a record from before it said: by the event's ID
			about, _, _ = strings.Cut(str("event"), "/")
		}
		switch {
		case about == "":
		case about != notice.TypeMessage:
			keep = true
		default:
			keep = str("from") != "dispatcher" && (str("agent") != "" && str("agent") == agent || s.party(r, agent, str("from"), mine))
		}
	}
	if keep {
		return e.Data
	}
	for _, k := range []string{"title", "text", "link"} {
		if _, has := m[k]; has {
			m[k], _ = json.Marshal(WithheldNotice)
		}
	}
	out, err := json.Marshal(m)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return out
}

// SubmitRequest is a task as a caller sends it; the timeout is a duration
// such as "1h".
type SubmitRequest struct {
	ID             string          `json:"id"`
	Class          string          `json:"class"`
	Priority       int             `json:"priority,omitempty"`
	Payload        json.RawMessage `json:"payload,omitempty"`
	StartBy        time.Time       `json:"start_by,omitzero"`
	AttemptTimeout string          `json:"attempt_timeout"`
	// After is a class the task starts after (dispatch.TaskSpec.After);
	// AfterWithin a duration, such as 1h.
	After       string `json:"after,omitempty"`
	AfterWithin string `json:"after_within,omitempty"`
}

// Task is a task's status as the API shows it.
type Task struct {
	ID             string          `json:"id"`
	Class          string          `json:"class"`
	Priority       int             `json:"priority"`
	Payload        json.RawMessage `json:"payload,omitempty"`
	StartBy        time.Time       `json:"start_by,omitzero"`
	AttemptTimeout string          `json:"attempt_timeout"`
	State          dispatch.State  `json:"state"`
	Attempt        int             `json:"attempt"`
	Reason         string          `json:"reason,omitempty"`
	Detail         string          `json:"detail,omitempty"`
	Wait           *dispatch.Wait  `json:"wait,omitempty"`
	After          string          `json:"after,omitempty"`
	AfterWithin    string          `json:"after_within,omitempty"`
}

func view(st dispatch.TaskStatus) Task {
	return Task{
		ID: st.Spec.ID, Class: st.Spec.Class, Priority: st.Spec.Priority, Payload: st.Spec.Payload,
		StartBy: st.Spec.StartBy, AttemptTimeout: st.Spec.AttemptTimeout.String(),
		State: st.State, Attempt: st.Attempt, Reason: string(st.Reason.Kind), Detail: st.Reason.Detail, Wait: st.Reason.Wait,
		After: st.Spec.After, AfterWithin: afterWithin(st.Spec),
	}
}

func afterWithin(t dispatch.TaskSpec) string {
	if t.After == "" {
		return ""
	}
	return t.AfterWithin.String()
}

func (s *Server) submit(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	var req SubmitRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	timeout, err := time.ParseDuration(req.AttemptTimeout)
	if err != nil || timeout <= 0 {
		return nil, fmt.Errorf("%w: attempt_timeout is a positive duration, such as 1h", errBadRequest)
	}
	spec := dispatch.TaskSpec{ID: req.ID, Class: req.Class, Priority: req.Priority, Payload: req.Payload,
		StartBy: req.StartBy, AttemptTimeout: timeout, After: req.After}
	if spec.ID == "" || spec.Class == "" {
		return nil, fmt.Errorf("%w: a task needs an id and a class", errBadRequest)
	}
	if req.After != "" || req.AfterWithin != "" {
		if spec.AfterWithin, err = time.ParseDuration(req.AfterWithin); err != nil || spec.After == "" || spec.AfterWithin <= 0 {
			return nil, fmt.Errorf("%w: after names a class and after_within is a positive duration, such as 1h", errBadRequest)
		}
	}
	if s.Check != nil {
		if err := s.Check(r.Context(), spec); err != nil {
			return nil, err
		}
	}
	if err := s.Store.Submit(r.Context(), spec); err != nil {
		return nil, err
	}
	st, err := s.Store.Explain(r.Context(), spec.ID)
	if err != nil {
		return nil, err
	}
	return view(st), nil
}

func (s *Server) tasks(_ http.ResponseWriter, r *http.Request, role Role) (any, error) {
	state := dispatch.State(r.URL.Query().Get("state"))
	limit, err := intParam(r, "limit", 100, 1000)
	if err != nil {
		return nil, err
	}
	sts, err := s.Store.Tasks(r.Context(), state, int(limit))
	if err != nil {
		return nil, err
	}
	out := make([]Task, len(sts))
	for i, st := range sts {
		out[i] = s.taskView(r, role, st)
	}
	return out, nil
}

func (s *Server) task(_ http.ResponseWriter, r *http.Request, role Role) (any, error) {
	st, err := s.Store.Explain(r.Context(), r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	return s.taskView(r, role, st), nil
}

// taskView is a task as its caller sees it: a notice's task carries the
// notice's words (TASK_TITLE, TASK_TEXT), which a reader of the log reads
// only where it reads them in the log too, as a reader of the notices'
// words (ADR 0134); others see them withheld, as in the
// notice's record (ADR 0096).
func (s *Server) taskView(r *http.Request, role Role, st dispatch.TaskStatus) Task {
	t := view(st)
	if role == RoleOwner || !strings.HasPrefix(t.ID, notice.TaskID("")) || s.noticeReader(role, callerOf(r)) {
		return t
	}
	var p map[string]json.RawMessage
	var env map[string]string
	if json.Unmarshal(t.Payload, &p) != nil || json.Unmarshal(p["env"], &env) != nil {
		t.Payload = nil
		return t
	}
	for _, k := range []string{"TASK_TITLE", "TASK_TEXT"} {
		if _, has := env[k]; has {
			env[k] = WithheldNotice
		}
	}
	p["env"], _ = json.Marshal(env)
	t.Payload, _ = json.Marshal(p)
	return t
}

// dump makes the whole dump in a file first, so that the answer has a
// length and a dump that failed half way is never taken for a whole one.
func (s *Server) dump(w http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	if s.Dump == nil {
		return nil, fmt.Errorf("%w: this service makes no dumps", dispatch.ErrNotFound)
	}
	f, err := os.CreateTemp("", "dump-*.sql")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := s.Dump(r.Context(), f); err != nil {
		return nil, err
	}
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	w.Header().Set("Content-Type", "application/sql")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	if _, err := io.Copy(w, f); err != nil {
		s.Log.Error("sending a dump", "error", err)
	}
	return nil, errWritten
}
