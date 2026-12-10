package runner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
)

// A person going into a session (ADR 0104): its
// wake, the dispatcher's task of it, and what its supervisor reports.
const (
	// Attach is the lifecycle kind of a wake for a person: no turn runs
	// for it; the pod waits for him and opens the harness at his terminal.
	Attach = records.WakeAttach
	// PriorityAttach puts it ahead of every other wake in the pool: he is
	// at a terminal, waiting.
	PriorityAttach = 200
	// KindAttached and KindLeft: the harness was opened at a person's
	// terminal in the pod, and was ended once he had left.
	KindAttached = "attached"
	KindLeft     = "left"
)

// attachAgain is how long a wake for a person is the one a second request
// gets: one asked within it is not asked again.
const attachAgain = time.Minute

// AttachTask is the dispatcher's task of a wake for a person.
func AttachTask(session string, at time.Time) string {
	return fmt.Sprintf("lifecycle-attach/%s/%d", session, at.Unix())
}

// AttachState is where a session is, for a person going to it.
type AttachState struct {
	Session   string `json:"session"`
	Agent     string `json:"agent"`
	Task      string `json:"task"`
	Title     string `json:"title,omitempty"`
	TaskState string `json:"task_state,omitempty"`
	Tier      string `json:"tier"`
	// Ready: its pod runs and its supervisor has said so: go to Pod.
	Ready bool   `json:"ready"`
	Pod   string `json:"pod,omitempty"`
	// Wake is the dispatcher's task of the wake started for a person,
	// while the pod comes; Since when it was asked.
	Wake  string    `json:"wake,omitempty"`
	Since time.Time `json:"since,omitzero"`
	// Doing says what the session waits for before it can be gone to.
	Doing string `json:"doing,omitempty"`
	// Bytes is the size of the copy its volume is restored from, if it is.
	Bytes int64 `json:"bytes,omitempty"`
	// FollowUp: its task had finished, and going to it is a follow-up by
	// whoever asked (ADR 0101), within Budget weighted tokens.
	FollowUp bool  `json:"follow_up,omitempty"`
	Budget   int64 `json:"budget,omitempty"`
	// PassedTo: it handed its task over, and that session has it now: go
	// there instead.
	PassedTo string `json:"passed_to,omitempty"`
}

// Attach is a person's request to go into a session (by is who, by the
// token: owner, or place/NAME): where it is, and, when it has no pod, a
// wake for him. Asked again while the pod comes, it starts nothing more.
func (r *Runner) Attach(ctx context.Context, id, by string) (AttachState, error) {
	return r.AttachWith(ctx, id, by, false)
}

// AttachWith is Attach from a terminal that says, with the asker's token,
// each key at it that submits a prompt (keys: carman go, ADR
// 0127): only then is a prompt typed there known to be the
// asker's.
func (r *Runner) AttachWith(ctx context.Context, id, by string, keys bool) (AttachState, error) {
	s, err := r.session(ctx, id)
	if err != nil {
		return AttachState{}, err
	}
	if !r.Runs(s.Agent) {
		return AttachState{}, fmt.Errorf("%w: session %s is agent %s's", ErrNotRun, s.ID, s.Agent)
	}
	st := AttachState{Session: s.ID, Agent: s.Agent, Task: s.Task, Tier: s.Tier}
	t, ok, err := r.Records.Task(ctx, s.Task)
	if err != nil {
		return st, err
	}
	if !ok {
		return st, fmt.Errorf("%w: session %s's task %s", dispatch.ErrNotFound, s.ID, s.Task)
	}
	st.Title, st.TaskState = t.Title, t.State
	latest := ""
	if n := len(t.Sessions); n > 0 {
		latest = t.Sessions[n-1]
	}
	switch {
	case !records.Finished(t.State) && !s.Ended.IsZero():
		// It handed its task over: the task's latest session has it.
		if latest == "" || latest == s.ID {
			return st, fmt.Errorf("session %s has ended (%s) and its task %s has no session after it yet", s.ID, s.EndReason, t.ID)
		}
		st.PassedTo = latest
		return st, nil
	case records.Finished(t.State):
		// A follow-up by whoever goes to it, of the task's latest session,
		// which holds the earlier ones' transcripts (ADR 0101).
		to, resumed, err := r.Records.FollowUpFor(ctx, s.ID, by, by == "owner", false, "")
		if err != nil {
			return st, err
		}
		if !resumed {
			return st, fmt.Errorf("session %s's task %s is %s and its session could not be resumed", s.ID, t.ID, t.State)
		}
		if to != s.ID {
			st.PassedTo = to
			return st, nil
		}
		if s, err = r.session(ctx, id); err != nil {
			return st, err
		}
		st.Tier = s.Tier
	}
	if s.FollowUp != nil {
		st.FollowUp, st.Budget = true, s.FollowUp.Budget
	}
	if s.Tier == records.TierPod || s.Tier == records.TierHeld {
		switch {
		case s.Pod != "" && s.PodKind == Compact && r.podRuns(ctx, s.Pod):
			// It opens nothing at a terminal: he waits for it to go.
			st.Doing = "its pod " + s.Pod + " is compacting it; it is woken for you once that is done"
		case s.Pod != "" && r.podRuns(ctx, s.Pod):
			st.Ready, st.Pod = true, s.Pod
			// He goes to it now: the terminal this pod opens next is
			// taken to be his (ADR 0127).
			if err := r.askedToAttach(ctx, s, by, keys); err != nil {
				return st, err
			}
		case s.Pod != "":
			st.Doing = "its pod " + s.Pod + " is ending; it is woken again once it has gone"
		case t.Conversation() && s.Seq <= 1 && s.Profile.Harness == "":
			// A conversation whose first pod has not come: its only start
			// is a wake for the owner, again if that one has gone (ADR
			// 0118).
			return r.attachWake(ctx, s, st, by)
		default:
			st.Doing = "its pod is starting"
		}
		return st, nil
	}
	return r.attachWake(ctx, s, st, by)
}

// askedToAttach records who asked to go to a session, as the dispatcher
// gives him its pod to go to (ADR 0127): the terminal that pod
// opens next, within AttachAskedFor, is taken to be theirs, and a prompt
// typed there theirs where that terminal says the key that submitted it
// (keys). Not before: an ask for a pod still to come, or one he gave up
// on, leaves nothing a pod could take. Asked again by the same for the
// same pod within a minute, nothing more is recorded.
func (r *Runner) askedToAttach(ctx context.Context, s Session, by string, keys bool) error {
	now := r.now()
	if a := s.AttachAsked; a != nil && a.By == by && a.Pod == s.Pod && a.Keys == keys && now.Sub(a.At) < attachAgain && !a.At.After(now) {
		return nil
	}
	_, err := r.Records.SessionEvent(ctx, s.ID, "attach.asked", map[string]any{"by": by, "pod": s.Pod, "keys": keys}, func(x *Session) error {
		x.AttachAsked = &records.Asked{By: by, At: now, Pod: s.Pod, Keys: keys}
		// Asked again from a terminal that does not say its keys (one
		// that said it would and then could not): the terminal of that
		// asker open there says none from now on either, so that what is
		// typed there is not taken for a prompt no key of it submitted.
		if a := x.Attached; !keys && a != nil && a.By == by && a.Pod == s.Pod {
			a.Keys, a.Pressed = false, nil
		}
		return nil
	})
	return err
}

// attachWake starts a wake for a person, or says where the one started
// already is.
func (r *Runner) attachWake(ctx context.Context, s Session, st AttachState, by string) (AttachState, error) {
	now := r.now()
	var last *Wake
	for i := range s.Wakes {
		if s.Wakes[i].Kind == Attach {
			last = &s.Wakes[i]
		}
	}
	if last != nil {
		state := ""
		var reason dispatch.Reason
		if r.Explain != nil {
			if ts, err := r.Explain(ctx, last.Ref); err == nil {
				state, reason = string(ts.State), ts.Reason
			} else if !errors.Is(err, dispatch.ErrNotFound) {
				return st, err
			}
		}
		live := state == string(dispatch.Pending) || state == string(dispatch.Running) || (state == "" && now.Sub(last.At) < attachAgain)
		if live {
			st.Wake, st.Since = last.Ref, last.At
			st.Doing, st.Bytes = r.waitingFor(s, reason)
			if r.PoolOf(s.Profile) == PoolAttended && reason.Kind == dispatch.ReasonLimit {
				words, err := r.makeRoom(ctx, s, *last)
				if err != nil {
					return st, err
				}
				st.Doing = words
			}
			return st, nil
		}
	}
	class, err := r.class(ctx, s.Agent)
	if err != nil {
		return st, err
	}
	id := AttachTask(s.ID, now)
	if err := r.submit(ctx, s, class, id, PriorityAttach, map[string]string{EnvLifecycle: Attach}); err != nil {
		return st, err
	}
	if _, err := r.Records.SessionEvent(ctx, s.ID, "attach", map[string]any{"by": by, "tier": s.Tier, "wake": id},
		func(x *Session) error {
			// One wake for a person on record at a time: the latest.
			x.Wakes = slices.DeleteFunc(x.Wakes, func(w Wake) bool { return w.Kind == Attach })
			x.Wakes = append(x.Wakes, Wake{Kind: Attach, Ref: id, At: now})
			return nil
		}); err != nil {
		return st, err
	}
	st.Wake, st.Since = id, now
	st.Doing, st.Bytes = r.waitingFor(s, dispatch.Reason{})
	return st, nil
}

// makeRoom is an owner's wake waiting for a place in the full attended
// pool (ADR 0118): the pod of that pool woken longest ago that nobody is
// attached to, in no turn and holding no registered command, is asked to
// end, as its grace's end would; its supervisor ends it only if it is
// still idle. One per wake, recorded on it: another is asked only when
// the one asked did not end (it was given a turn, a command, a person).
// It says what the wake waits for.
func (r *Runner) makeRoom(ctx context.Context, s Session, wake Wake) (string, error) {
	place := "a place among " + r.placeWords(s.Profile)
	refused := ""
	if wake.Room != "" {
		x, ok, err := r.Records.Session(ctx, wake.Room)
		if err != nil {
			return "", err
		}
		switch {
		case !ok || x.Tier != records.TierPod || x.Pod == "":
			// It ended for this wake: its place comes when its Job has.
			return place + ": the pod of " + r.sessionWords(ctx, x) + " ended for it, and its place is freed once its Job has ended", nil
		case x.Yield != nil && x.Yield.For == s.ID && idleForRoom(x):
			// He still waits: the ask is kept fresh (records.YieldFor).
			if now := r.now(); now.Sub(x.Yield.At) > time.Minute {
				if _, err := r.Records.SessionEvent(ctx, x.ID, "yield.asked", map[string]any{"for": s.ID, "again": true},
					func(y *Session) error {
						if y.Yield != nil {
							y.Yield.At = now
						}
						return nil
					}); err != nil {
					return "", err
				}
			}
			return place + ": the pod of " + r.sessionWords(ctx, x) + ", idle, is asked to end for it", nil
		}
		// Not idle now, or a person went to it: it is not ended, and
		// another is asked.
		refused = x.ID
		if x.Yield != nil {
			if _, err := r.Records.SessionEvent(ctx, x.ID, "yield.void", map[string]any{"for": s.ID, "why": "not idle when asked"},
				func(y *Session) error { y.Yield = nil; return nil }); err != nil {
				return "", err
			}
		}
	}
	pods, err := r.Records.Sessions(ctx, records.SessionFilter{Tier: records.TierPod})
	if err != nil {
		return "", err
	}
	var held []string
	var oldest *Session
	for i, x := range pods {
		if !x.Profile.Attended || x.ID == s.ID || x.ID == refused || x.Pod == "" || !x.Ended.IsZero() {
			continue
		}
		if !idleForRoom(x) {
			held = append(held, r.sessionWords(ctx, x))
			continue
		}
		if oldest == nil || x.LastWake.Before(oldest.LastWake) {
			oldest = &pods[i]
		}
	}
	if oldest == nil {
		slices.Sort(held)
		return place + "; every pod there is attached, in a turn or running a command: " + strings.Join(held, ", "), nil
	}
	now := r.now()
	if _, err := r.Records.SessionEvent(ctx, oldest.ID, "yield.asked", map[string]any{"for": s.ID, "why": "the attended pool was full"},
		func(y *Session) error { y.Yield = &records.Yield{For: s.ID, At: now}; return nil }); err != nil {
		return "", err
	}
	if _, err := r.Records.SessionEvent(ctx, s.ID, "room", map[string]any{"wake": wake.Ref, "asked": oldest.ID}, func(y *Session) error {
		for i := range y.Wakes {
			if y.Wakes[i].Ref == wake.Ref {
				y.Wakes[i].Room = oldest.ID
			}
		}
		return nil
	}); err != nil {
		return "", err
	}
	return place + ": the pod of " + r.sessionWords(ctx, *oldest) + ", idle, is asked to end for it", nil
}

// idleForRoom says a pod may be ended for another's attach: nobody at it,
// its harness idle, no registered command running.
func idleForRoom(x Session) bool {
	return x.Attached == nil && x.Activity == records.Idle && !runningCommands(x)
}

// sessionWords names a session for the owner: its conversation, else its id.
func (r *Runner) sessionWords(ctx context.Context, x Session) string {
	if t, ok, err := r.Records.Task(ctx, x.Task); err == nil && ok && t.Conversation() {
		return x.Agent + "/" + t.Name
	}
	return "session " + short(x.ID)
}

// runningCommands says whether a session holds a registered command that
// has not exited.
func runningCommands(x Session) bool {
	return slices.ContainsFunc(x.Commands, func(c Command) bool { return c.Exited == nil })
}

// waitingFor says what a session woken for a person waits for, and the size
// of the copy it is restored from when it is.
func (r *Runner) waitingFor(s Session, reason dispatch.Reason) (string, int64) {
	var bytes int64
	if c := restoredFrom(s); c != nil {
		bytes = c.Bytes
	}
	switch {
	case s.Tiering != nil && s.Tiering.Op == "restore":
		return "its volume is being restored from the store, since " + s.Tiering.Started.UTC().Format("15:04:05") + " UTC", bytes
	case s.Tiering != nil && s.Tiering.Op == "" && s.Tiering.Wait == "restore":
		return "its turn to be restored from the store (only so many copies and restores run at once; a restore goes first), since " +
			s.Tiering.Waiting.UTC().Format("15:04:05") + " UTC", bytes
	case reason.Kind == dispatch.ReasonLimit:
		return "a place among " + r.placeWords(s.Profile), bytes
	case reason.Kind == dispatch.ReasonStartFailed && strings.Contains(reason.Detail, "restor"):
		return "its volume is being restored from the store", bytes
	case reason.Kind == dispatch.ReasonStartFailed:
		return "its pod's start, tried again: " + clip(reason.Detail, 200), bytes
	case s.Tier == records.TierCold || s.Tier == records.TierArchive:
		return "its volume is to be restored from the store (it is " + s.Tier + ")", bytes
	case s.Tier == records.TierForgotten:
		return "a new volume for it (it is forgotten: nothing of it was kept)", 0
	}
	return "its pod is starting on its volume", bytes
}

// restoredFrom is the copy a session's volume comes back from, if it has none.
func restoredFrom(s Session) *records.Copy {
	switch {
	case s.Tier == records.TierArchive && s.Archive != nil:
		return s.Archive
	case s.Cold != nil:
		return s.Cold
	}
	return nil
}

// podRuns says the pod is there and running, not being deleted.
func (r *Runner) podRuns(ctx context.Context, pod string) bool {
	if r.Kube == nil {
		return true
	}
	var p struct {
		Metadata struct {
			DeletionTimestamp string `json:"deletionTimestamp"`
		} `json:"metadata"`
		Status struct {
			Phase string `json:"phase"`
		} `json:"status"`
	}
	if err := r.Kube.Do(ctx, http.MethodGet, r.Kube.Path("pods")+"/"+pod, nil, &p); err != nil {
		// Not known to be gone: going there says what is wrong.
		return !kube.IsStatus(err, http.StatusNotFound)
	}
	return p.Status.Phase == "Running" && p.Metadata.DeletionTimestamp == ""
}
