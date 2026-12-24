package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/message"
)

// Messaging (ADR 0045). The owner's token speaks as the owner. An agent
// speaks with its pod's own token for the dispatcher, which says which pod
// and so which agent it is; the shared agent token says neither, and may
// not message.

type callerKey struct{}

func callerOf(r *http.Request) message.Caller {
	c, _ := r.Context().Value(callerKey{}).(message.Caller)
	return c
}

func (s *Server) messaging(r *http.Request) (*message.Service, message.Caller, error) {
	if s.Messages == nil {
		return nil, message.Caller{}, fmt.Errorf("%w: this dispatcher carries no messages", errForbidden)
	}
	c := callerOf(r)
	if !c.Owner && !c.Host && c.Pod == "" {
		return nil, c, fmt.Errorf("%w: messages need the pod's own token for the dispatcher (DISPATCHER_IDENTITY), not the shared agent token", errForbidden)
	}
	return s.Messages, c, nil
}

func messageErr(err error) error {
	switch {
	case errors.Is(err, message.ErrForbidden):
		return fmt.Errorf("%w: %v", errForbidden, err)
	case errors.Is(err, message.ErrUnknown):
		return fmt.Errorf("%w: %v", errBadRequest, err)
	}
	return err
}

type SendRequest struct {
	To      string `json:"to,omitempty"`
	Body    string `json:"body"`
	Answers string `json:"answers,omitempty"`
	Session string `json:"session,omitempty"` // the sender's own session, if it is one
	// AgainAfterLimit: send it again once after the reset if its run stops
	// at the plan's usage limit.
	AgainAfterLimit bool `json:"again_after_limit,omitempty"`
	// Failed, for an answer: the run did not finish.
	Failed bool `json:"failed,omitempty"`
	// At: send it at this time, not now (a clock time in UTC, a date and
	// time, or how long from now; message.ParseAt).
	At string `json:"at,omitempty"`
	// Kind: a short label of what the run it starts is for.
	Kind string `json:"kind,omitempty"`
}

func (s *Server) send(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	var req SendRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if req.To == "" && req.Answers == "" {
		return nil, fmt.Errorf("%w: say who it is to, or which message it answers", errBadRequest)
	}
	if req.At != "" {
		if req.Answers != "" {
			return nil, fmt.Errorf("%w: an answer is sent now; a message at a time is sent to an address", errBadRequest)
		}
		res, err := m.SendAt(r.Context(), c, req.Session, req.To, req.Body, req.At, message.SendOptions{AgainAfterLimit: req.AgainAfterLimit, Kind: req.Kind})
		return res, messageErr(err)
	}
	res, err := m.SendWith(r.Context(), c, req.Session, req.To, req.Body, req.Answers, message.SendOptions{AgainAfterLimit: req.AgainAfterLimit, Kind: req.Kind})
	return res, messageErr(err)
}

// timed lists the caller's messages that wait for their time.
func (s *Server) timed(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	out, err := m.Timed(r.Context(), c, r.URL.Query().Get("session"))
	return out, messageErr(err)
}

// cancelTimed cancels one of them.
func (s *Server) cancelTimed(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	out, err := m.CancelTimed(r.Context(), c, r.URL.Query().Get("session"), r.PathValue("id"))
	return out, messageErr(err)
}

func (s *Server) answer(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	var req SendRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	res, err := m.Answer(r.Context(), c, req.Session, r.PathValue("id"), req.Body, req.Failed)
	return res, messageErr(err)
}

func (s *Server) messageStatus(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	st, err := m.Status(r.Context(), c, r.PathValue("id"))
	return st, messageErr(err)
}

type TakeRequest struct {
	Session string   `json:"session"`
	How     string   `json:"how"`
	IDs     []string `json:"ids,omitempty"`
	Wait    string   `json:"wait,omitempty"`
}

func (s *Server) take(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	var req TakeRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	var wait time.Duration
	if req.Wait != "" {
		if wait, err = time.ParseDuration(req.Wait); err != nil || wait < 0 || wait > 48*time.Hour {
			return nil, fmt.Errorf("%w: wait is a duration up to 48h", errBadRequest)
		}
	}
	if req.How == "" {
		req.How = "inbox"
	}
	t, err := m.Take(r.Context(), c, req.Session, req.How, req.IDs, wait)
	return t, messageErr(err)
}

func (s *Server) inbox(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	items, err := m.Inbox(r.Context(), c, r.URL.Query().Get("session"), r.URL.Query().Get("from"))
	return items, messageErr(err)
}

// visited records that the owner went to a session.
func (s *Server) visited(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	return map[string]string{"visited": r.PathValue("id")}, messageErr(m.Visit(r.Context(), c, r.PathValue("id")))
}

type ReadRequest struct {
	Session string   `json:"session,omitempty"`
	IDs     []string `json:"ids"`
}

func (s *Server) read(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	var req ReadRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	done, err := m.Read(r.Context(), c, req.Session, req.IDs)
	return map[string]any{"read": done}, messageErr(err)
}

func (s *Server) presence(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	var p message.Presence
	if err := decode(r, &p); err != nil {
		return nil, err
	}
	if err := m.Present(r.Context(), c, p); err != nil {
		return nil, messageErr(err)
	}
	// A lifecycle session's compactions are counted, for its hand-over at
	// the second (ADR 0099): from its PostCompact hook,
	// not the SessionStart that follows a compaction (message.CompactStart).
	if s.Runner != nil && p.Compacted != "" && p.Compacted != message.CompactStart && c.Pod != "" && !c.Owner && !c.Host {
		if err := s.Runner.Compacted(r.Context(), c.Agent, c.Pod, p.Session, p.Compacted); err != nil && !errors.Is(err, runner.ErrNotRun) && !errors.Is(err, dispatch.ErrNotFound) && s.Log != nil {
			s.Log.Warn("a session's compaction was not counted", "session", p.Session, "error", err)
		}
	}
	out := map[string]string{"session": p.Session}
	// A session of the owner's conversation is told how it lives at each
	// start of its harness (ADR 0118): it may have had no first turn.
	if w := s.conversationWords(r.Context(), c, p); w != "" {
		out["context"] = w
	}
	return out, nil
}

// conversationWords are what a session of an owner's conversation is told
// as its harness starts, from its own pod; nothing for any other.
func (s *Server) conversationWords(ctx context.Context, c message.Caller, p message.Presence) string {
	if s.Lifecycle == nil || c.Pod == "" || c.Owner || c.Host || p.Session == "" {
		return ""
	}
	if _, ok := s.Lifecycle.Attended[c.Agent]; !ok {
		return ""
	}
	ss, ok, err := s.Lifecycle.Session(ctx, p.Session)
	if err != nil || !ok || ss.Agent != c.Agent {
		return ""
	}
	t, ok, err := s.Lifecycle.Task(ctx, ss.Task)
	if err != nil || !ok || !t.Conversation() {
		return ""
	}
	return records.ConversationWords(t)
}

// opening and closing: whoever opens (or opens again) a session, or closes
// or forgets one, says so (ADR 0091).
func (s *Server) opening(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	var req message.OpeningRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	return map[string]string{"opening": req.Name + req.Session}, messageErr(m.Opening(r.Context(), c, req))
}

// modelReported: a session's hook says what its harness wrote into the
// conversation's record about changing the model by itself (ADR
// 0092).
func (s *Server) modelReported(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	var req message.ModelReport
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	return map[string]int{"switches": len(req.Switches)}, messageErr(m.ModelReported(r.Context(), c, req))
}

func (s *Server) closing(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	var req message.ClosingRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	return map[string]string{"closing": req.Name + req.Session}, messageErr(m.Closing(r.Context(), c, req))
}

type WatchRequest struct {
	Session string `json:"session,omitempty"`
	Target  string `json:"target"`
}

func (s *Server) watch(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	var req WatchRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	id, err := m.Watch(r.Context(), c, req.Session, req.Target)
	return map[string]string{"watch": id}, messageErr(err)
}

func (s *Server) peers(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	since := 7 * 24 * time.Hour
	if v := r.URL.Query().Get("since"); v != "" {
		if since, err = time.ParseDuration(v); err != nil {
			return nil, fmt.Errorf("%w: since is a duration", errBadRequest)
		}
	}
	all := r.URL.Query().Get("all") != ""
	peers, err := m.Peers(r.Context(), c, since, all)
	if err != nil || s.Lifecycle == nil {
		return peers, err
	}
	// A lifecycle session says its task and tier (ADR
	// 0104).
	for i, p := range peers {
		if p.Kind == "agent" {
			_, peers[i].Attended = s.Lifecycle.Attended[p.Agent]
			peers[i].AttendedDefault = peers[i].Attended && p.Agent == s.Lifecycle.AttendedDefault
		}
		if p.Kind != "session" {
			continue
		}
		_, id := message.Split(p.Address)
		ss, ok, err := s.Lifecycle.Session(r.Context(), id)
		if err != nil || !ok {
			continue
		}
		lp := &message.LifecyclePeer{Task: ss.Task, Tier: ss.Tier, PassedTo: ss.PassedTo, Attached: ss.Attached != nil}
		if t, ok, err := s.Lifecycle.Task(r.Context(), ss.Task); err == nil && ok {
			lp.TaskState = t.State
			lp.Conversation = t.Name
			if c.Owner || c.Host {
				lp.Title = t.Title
				if t.Split != nil {
					lp.Split = t.Split.String()
				}
				if t.Request != nil {
					lp.Request = t.Request.Root
				}
				// When he last went to an owner's conversation, which is
				// shown whether or not it runs (ADR 0118): any of its
				// sessions.
				if t.Conversation() {
					// His own conversation, whoever started its session:
					// what it finishes is his to see.
					peers[i].NotHis = ""
					if v, err := m.LastVisit(r.Context(), t.Sessions...); err == nil && v.After(p.Visited) {
						peers[i].Visited = v
					}
				}
			}
		}
		peers[i].Lifecycle = lp
		peers[i].TierSettings = ss.Profile.Start().Words()
	}
	return peers, nil
}

// who is the caller, for a client that wants to know what the dispatcher
// makes of its token; with ?session=ID, also who opened the present start
// of that session of the caller's pod (ADR 0097).
func (s *Server) whoami(_ http.ResponseWriter, r *http.Request, role Role) (any, error) {
	c := callerOf(r)
	out := map[string]any{"role": role, "owner": c.Owner, "host": c.Host, "agent": c.Agent, "pod": c.Pod}
	if id := r.URL.Query().Get("session"); id != "" {
		m, c, err := s.messaging(r)
		if err != nil {
			return nil, err
		}
		start, err := m.StartOf(r.Context(), c, id)
		if err != nil {
			return nil, messageErr(err)
		}
		out["session"] = start
	}
	return out, nil
}

var _ = context.Background

// A standing agent's pod attending to its own sessions (ADR 0053).

type GoneRequest struct {
	Session string `json:"session"`
	Why     string `json:"why,omitempty"`
}

// CompactRequest: what became of asking a session's harness to compact
// (ADR 0088): typed, told, cannot, or would.
type CompactRequest struct {
	Session string `json:"session"`
	State   string `json:"state"`
	Why     string `json:"why,omitempty"`
}

func (s *Server) compactAsked(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	var req CompactRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	return map[string]string{"session": req.Session}, messageErr(m.CompactAsked(r.Context(), c, req.Session, req.State, req.Why))
}

// LimitedRequest: a session's harness stopped at the plan's usage limit.
type LimitedRequest struct {
	Session string `json:"session"`
	Key     string `json:"key"`
	Words   string `json:"words"`
}

func (s *Server) limited(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	var req LimitedRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	n, err := m.HarnessLimited(r.Context(), c, req.Session, req.Key, req.Words)
	return map[string]int{"told": n}, messageErr(err)
}

type HoldRequest struct {
	Message string `json:"message"`
	Key     string `json:"key"`
	Reason  string `json:"reason"`
}

func (s *Server) attending(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	a, err := m.Attending(r.Context(), c)
	return a, messageErr(err)
}

// reopening: which sessions a standing agent's pod, at its start, opens
// again (ADR 0129). started, where given, is when the
// pod's container started (RFC 3339): what its own pod had before then
// is opened again too, as after a restart of the container.
func (s *Server) reopening(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	var started time.Time
	if v := r.URL.Query().Get("started"); v != "" {
		if started, err = time.Parse(time.RFC3339Nano, v); err != nil {
			return nil, fmt.Errorf("%w: started is a time (RFC 3339)", errBadRequest)
		}
	}
	o, err := m.Reopening(r.Context(), c, started)
	return o, messageErr(err)
}

func (s *Server) gone(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	var req GoneRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	return map[string]string{"session": req.Session}, messageErr(m.HarnessGone(r.Context(), c, req.Session, req.Why))
}

func (s *Server) hold(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	var req HoldRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	return map[string]string{"message": req.Message}, messageErr(m.Hold(r.Context(), c, req.Message, req.Key, req.Reason))
}

// LiftRequest names the sender whose limit on runs the owner lifts.
type LiftRequest struct {
	Sender string `json:"sender"`
}

func (s *Server) lift(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	var req LiftRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	n, err := m.Lift(r.Context(), c, req.Sender)
	return map[string]int{"started": n}, messageErr(err)
}

func (s *Server) standingSettings(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	m, c, err := s.messaging(r)
	if err != nil {
		return nil, err
	}
	out, err := m.StandingSettings(r.Context(), c, r.URL.Query().Get("session"))
	return out, messageErr(err)
}
