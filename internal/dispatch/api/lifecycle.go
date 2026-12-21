package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/owners"
)

// The session lifecycle's tasks (ADR 0099). Who may do
// what is the records package's to say.

func (s *Server) lifecycle(r *http.Request) (*records.Service, error) {
	if s.Lifecycle == nil {
		return nil, fmt.Errorf("%w: this dispatcher keeps no lifecycle tasks (no agent's entry says lifecycle: sessions)", errForbidden)
	}
	return s.Lifecycle, nil
}

func lifecycleErr(err error) error {
	if errors.Is(err, records.ErrForbidden) {
		return fmt.Errorf("%w: %v", errForbidden, err)
	}
	return err
}

// TaskChange is an act on a lifecycle task.
type TaskChange struct {
	// Action: finish, cancel, settle, progress, state, handover, move,
	// extend or ask.
	Action  string `json:"action"`
	Session string `json:"session,omitempty"`
	// State: of finish, done or failed; of state, open, waiting or
	// escalated.
	State string `json:"state,omitempty"`
	// How a child is settled: collect, cancel or hand.
	How string `json:"how,omitempty"`
	// Words: why it is cancelled, what it waits on, its
	// progress line, a note on settling, a hand-over, why it is moved.
	Words string `json:"words,omitempty"`
	// Tier: of handover, the tier the next session starts on (empty: the
	// one before's); of move, the tier it is moved to (ADR 0148,
	// decision 12).
	Tier   string          `json:"tier,omitempty"`
	Result *records.Result `json:"result,omitempty"`
	// Of extend and ask: the new budget (weighted tokens) and deadline.
	Budget   int64     `json:"budget,omitempty"`
	Deadline time.Time `json:"deadline,omitzero"`
	// Of extend and ask: how many children, and children on the strongest
	// model, the task may have.
	Children int `json:"children,omitempty"`
	Hard     int `json:"hard,omitempty"`
}

// Asked is what an ask for more says: where it went.
type Asked struct {
	To string `json:"to"`
	// Held: why the run limit held the ask's message, which waits for
	// the owner's lift (ADR 0120).
	Held string `json:"held,omitempty"`
}

// Extended is a task given more, and why the run limit held what tells
// its session so, where it did.
type Extended struct {
	records.Task
	Held string `json:"held,omitempty"`
}

func (s *Server) splitReport(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	l, err := s.lifecycle(r)
	if err != nil {
		return nil, err
	}
	d, err := time.ParseDuration(r.URL.Query().Get("since"))
	if err != nil || d <= 0 {
		return nil, fmt.Errorf("%w: since is a positive duration, such as 72h", errBadRequest)
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	out, err := l.SplitReport(r.Context(), callerOf(r), now.Add(-d))
	return out, lifecycleErr(err)
}

func (s *Server) lifecycleTasks(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	l, err := s.lifecycle(r)
	if err != nil {
		return nil, err
	}
	var since time.Time
	if v := r.URL.Query().Get("since"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			return nil, fmt.Errorf("%w: since is a duration, such as 72h", errBadRequest)
		}
		now := time.Now()
		if s.Now != nil {
			now = s.Now()
		}
		since = now.Add(-d)
	}
	out, err := l.Tree(r.Context(), callerOf(r), since)
	return out, lifecycleErr(err)
}

func (s *Server) lifecycleCreate(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	l, err := s.lifecycle(r)
	if err != nil {
		return nil, err
	}
	var in records.NewTask
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	out, err := l.Create(r.Context(), callerOf(r), in)
	return out, lifecycleErr(err)
}

// Opened is an owner's conversation just opened (ADR 0118): its task and
// its first session, which carman go then goes to as to any lifecycle
// session.
type Opened struct {
	Task    records.Task `json:"task"`
	Session string       `json:"session"`
	Tier    string       `json:"tier"`
}

// lifecycleOpen: the owner, or his machine, opens a conversation with an
// attended agent.
func (s *Server) lifecycleOpen(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	l, err := s.lifecycle(r)
	if err != nil {
		return nil, err
	}
	var in records.NewConversation
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	t, ss, err := l.Open(r.Context(), callerOf(r), in)
	if err != nil {
		return nil, lifecycleErr(err)
	}
	return Opened{Task: t, Session: ss.ID, Tier: ss.Tier}, nil
}

func (s *Server) lifecycleTask(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	l, err := s.lifecycle(r)
	if err != nil {
		return nil, err
	}
	out, err := l.Show(r.Context(), callerOf(r), r.PathValue("id"))
	return out, lifecycleErr(err)
}

// SandboxMade is what a task's sessions made in the sandbox and it still
// has (owners.Watch.MadeFor).
type SandboxMade interface {
	MadeFor(ctx context.Context, task string) ([]owners.Entry, error)
}

// Finished is a finished task, with what its sessions left in the sandbox
// (ADR 0130): the task's own fields, and sandbox beside
// them, so that a client that reads a task reads it as before.
type Finished struct {
	records.Task
	Sandbox []owners.Entry `json:"sandbox,omitempty"`
}

// leftInSandbox lists the sandbox for a task that just finished. It does
// not hold the finish up for long, nor fail it: the task is finished
// either way, and what it left is told to the owner later.
func (s *Server) leftInSandbox(ctx context.Context, task string) []owners.Entry {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	left, err := s.Sandbox.MadeFor(ctx, task)
	if err != nil {
		if s.Log != nil {
			s.Log.Warn("listing what a finished task left in the sandbox", "task", task, "error", err)
		}
		return nil
	}
	return left
}

func (s *Server) lifecycleChange(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	l, err := s.lifecycle(r)
	if err != nil {
		return nil, err
	}
	var ch TaskChange
	if err := decode(r, &ch); err != nil {
		return nil, err
	}
	ctx, c, id := r.Context(), callerOf(r), r.PathValue("id")
	var out records.Task
	switch ch.Action {
	case "finish":
		var res records.Result
		if ch.Result != nil {
			res = *ch.Result
		}
		out, err = l.Finish(ctx, c, ch.Session, id, ch.State, res)
		if err == nil && s.Sandbox != nil && records.Finished(out.State) {
			return Finished{Task: out, Sandbox: s.leftInSandbox(ctx, out.ID)}, nil
		}
	case "cancel":
		out, err = l.Cancel(ctx, c, ch.Session, id, ch.Words)
	case "settle":
		out, err = l.Settle(ctx, c, ch.Session, id, ch.How, ch.Words)
	case "progress":
		out, err = l.Progress(ctx, c, ch.Session, id, ch.Words)
	case "state":
		out, err = l.SetState(ctx, c, ch.Session, id, ch.State, ch.Words)
	case "handover":
		out, err = l.Handover(ctx, c, ch.Session, id, ch.Words, ch.Tier)
	case "move":
		out, err = l.Move(ctx, c, ch.Session, id, ch.Tier, ch.Words)
	case "extend":
		out, err = l.Grant(ctx, c, ch.Session, id, records.More{Budget: ch.Budget, Deadline: ch.Deadline, Children: ch.Children, Hard: ch.Hard})
		if h := (*records.Held)(nil); errors.As(err, &h) {
			return Extended{Task: out, Held: h.Why}, nil
		}
	case "ask":
		to, err := l.Ask(ctx, c, ch.Session, id, records.More{Budget: ch.Budget, Deadline: ch.Deadline, Children: ch.Children, Hard: ch.Hard}, ch.Words)
		if h := (*records.Held)(nil); errors.As(err, &h) {
			return Asked{To: to, Held: h.Why}, nil
		}
		return Asked{To: to}, lifecycleErr(err)
	case "reopen":
		return nil, fmt.Errorf("%w: a finished task is not reopened (ADR 0101): a message to its session is a follow-up, answered with the task left finished; new work is a new task that follows it (task create --follows %s)", errBadRequest, id)
	default:
		return nil, fmt.Errorf("%w: an action on a task is finish, cancel, settle, progress, state, handover, move, extend or ask", errBadRequest)
	}
	return out, lifecycleErr(err)
}
