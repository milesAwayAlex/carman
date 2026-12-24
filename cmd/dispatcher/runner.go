package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/pgxdispatch"
)

// sessionRunning is the session runner's place in the dispatcher (ADR
// 0099): known from the start, so that the starter and
// messaging treat a lifecycle agent's work as a session's from their first
// moment, and filled once the records are there.
type sessionRunning struct {
	cfg     runner.Config
	run     atomic.Pointer[runner.Runner]
	records atomic.Pointer[records.Service]
	// none: wire found no records or no cluster, and the runner will not
	// come in this process; what waits for it is refused, not kept.
	none atomic.Bool
	// refuses is the fallback by rule's reading of a tier's provider (ADR
	// 0148, decision 12, slice C8), given to the runner: nil where no tier
	// names an else.
	refuses func(context.Context, string) (runner.Refusal, bool)
}

// sessionRunningOf is the runner's configuration from the environment the
// chart gives; nil when no agent's entry says lifecycle: sessions.
func sessionRunningOf(getenv func(string) string) (*sessionRunning, error) {
	agents := lifecycleAgents(getenv)
	if len(agents) == 0 {
		return nil, nil
	}
	cfg := runner.Config{Agents: map[string]bool{}, VolumeSize: getenv("DISPATCHER_SESSION_VOLUME_SIZE"),
		StorageClass: getenv("DISPATCHER_SESSION_VOLUME_CLASS"), CacheClaim: getenv("DISPATCHER_SESSION_CACHE_CLAIM"),
		// A trial's: volumes made by its check (sessions.volume.madeElsewhere).
		VolumesElsewhere: getenv("DISPATCHER_SESSION_VOLUMES_ELSEWHERE") == "true"}
	for _, a := range agents {
		cfg.Agents[a] = true
	}
	// A scheduled run waits past its routine's deadline for the wrap-up
	// turn (its length before a cut) and the hand-over (ADR 0102).
	if v := strings.TrimSpace(getenv("DISPATCHER_SESSION_HANDOVER_CUT")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("DISPATCHER_SESSION_HANDOVER_CUT: a positive duration, for example 10m; got %q", v)
		}
		cfg.Landing = d + 5*time.Minute
	}
	if cfg.CacheClaim != "" {
		cfg.CacheAgents = map[string]bool{}
		for _, a := range strings.Split(getenv("DISPATCHER_SESSION_CACHE_AGENTS"), ",") {
			if a = strings.TrimSpace(a); a != "" {
				cfg.CacheAgents[a] = true
			}
		}
	}
	if v := strings.TrimSpace(getenv("DISPATCHER_SESSION_MAX_RUNNING")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("DISPATCHER_SESSION_MAX_RUNNING: a positive number of sessions' pods; got %q", v)
		}
		cfg.MaxRunning = n
	}
	if v := strings.TrimSpace(getenv("DISPATCHER_ATTENDED_MAX_RUNNING")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("DISPATCHER_ATTENDED_MAX_RUNNING: a positive number of conversations' pods; got %q", v)
		}
		cfg.AttendedRunning = n
	}
	for name, d := range map[string]*time.Duration{"DISPATCHER_SESSION_GRACE": &cfg.Grace, "DISPATCHER_SESSION_POD_DEADLINE": &cfg.PodDeadline,
		"DISPATCHER_ATTENDED_GRACE": &cfg.AttendedGrace, "DISPATCHER_ATTENDED_POD_DEADLINE": &cfg.AttendedPodDeadline} {
		if v := strings.TrimSpace(getenv(name)); v != "" {
			x, err := time.ParseDuration(v)
			if err != nil || x <= 0 {
				return nil, fmt.Errorf("%s: a positive duration, for example 90s; got %q", name, v)
			}
			*d = x
		}
	}
	// Some agent's top-level tasks are the owner's conversations, whose
	// pods have a pool of their own (ADR 0118).
	cfg.AttendedPool = strings.TrimSpace(getenv("DISPATCHER_ATTENDED_AGENTS")) != ""
	return &sessionRunning{cfg: cfg}, nil
}

// pools are the dispatcher's pools for the sessions' pods: counted apart
// from DISPATCHER_MAX_RUNNING, with a limit of their own.
func (w *sessionRunning) pools() map[string]int {
	if w == nil {
		return nil
	}
	pools := map[string]int{runner.Pool: w.cfg.Running()}
	if w.cfg.AttendedPool {
		pools[runner.PoolAttended] = w.cfg.Attended()
	}
	return pools
}

// wire makes the runner, once the records are there, and starts its
// minute's work.
func (w *sessionRunning) wire(work context.Context, rec *records.Service, starter *kube.Starter, d *pgxdispatch.Dispatcher, agents *kube.Agents, logger *slog.Logger) *runner.Runner {
	if w == nil {
		return nil
	}
	if rec == nil || starter == nil {
		w.none.Store(true)
		return nil
	}
	r := &runner.Runner{Config: w.cfg, Records: rec, Kube: starter.Client, Starter: starter, Submit: d.Submit, Explain: d.Explain, Emit: d.Emit,
		Tell: rec.Tell,
		Escalate: func(ctx context.Context, task, why string) error {
			_, err := rec.SetStateAs(ctx, "dispatcher", task, records.Escalated, why)
			return err
		},
		// How a session's pod ended (ADR 0140): the latest Jobs'
		// ends, and the build slots' records, whose absence (no slots
		// here) only leaves the heavy commands unsaid.
		JobEnds: func(ctx context.Context) ([]kube.JobEnded, error) {
			recs, err := d.Last(ctx, kube.TypeJobEnded, jobEndsRead)
			if err != nil {
				return nil, err
			}
			out := make([]kube.JobEnded, 0, len(recs))
			for _, rc := range recs {
				var j kube.JobEnded
				if json.Unmarshal(rc.Data, &j) == nil {
					out = append(out, j)
				}
			}
			return out, nil
		},
		SlotRecords: func(ctx context.Context, since time.Time) ([]dispatch.Event, error) {
			recs, err := d.Slots().Records(ctx, since)
			if err != nil {
				logger.Warn("the build slots' records were not read for a pod's end", "error", err)
				return nil, nil
			}
			return recs, nil
		}}
	if agents != nil {
		r.Class = func(ctx context.Context, agent string) (string, error) {
			all, err := agents.Agents(ctx)
			if err != nil {
				return "", err
			}
			if a, ok := all[agent]; ok && a.Class != "" {
				return a.Class, nil
			}
			return "", fmt.Errorf("agent %s has no CronJob here to make its sessions' Jobs from", agent)
		}
	}
	r.ModelTiers, r.Refuses, r.Log = rec.Tiers, w.refuses, logger
	rec.Starter = r
	w.records.Store(rec)
	w.run.Store(r)
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-work.Done():
				return
			case <-t.C:
			}
			// A pod whose Job the cluster runs on at its deadline is held,
			// not overrun: its Job's end, when the cluster gets to it, is
			// the one told (ADR 0166). First, so that a slow
			// pass of the rest does not put it off.
			if n, err := r.HoldOverdue(work); err != nil && work.Err() == nil {
				logger.Error("sessions' pods past their Job's deadline were not all held", "error", err, "held", n)
			} else if n > 0 {
				logger.Info("sessions' pods whose Jobs run past their deadline, held: the cluster has not ended them yet", "pods", n)
			}
			// Those with a pod on record, ended ones too: a pod gone without
			// a word, or one a session that ended still has.
			var live []records.Session
			var err error
			for _, tier := range []string{records.TierPod, records.TierHeld} {
				ss, lerr := rec.Sessions(work, records.SessionFilter{Tier: tier, Ended: true})
				live, err = append(live, ss...), errors.Join(err, lerr)
			}
			if err == nil {
				var n int
				n, err = r.Reconcile(work, live)
				if n > 0 {
					logger.Info("sessions whose pod went without a word are hot, or whose ended session's pod was ended", "sessions", n)
				}
			}
			if err != nil && work.Err() == nil {
				logger.Error("the sessions' pods were not reconciled", "error", err)
			}
			// A pod its Job's deadline ended is an ordinary end: on record,
			// told to the owner only where cut work is not taken up.
			if n, err := r.PodDeadlines(work); err != nil && work.Err() == nil {
				logger.Error("sessions' pods ended by their deadline were not put on record", "error", err, "recorded", n)
			} else if n > 0 {
				logger.Info("sessions' pods ended by their deadline, on record", "pods", n)
			}
			// The fallback by rule first: a task it moves is not woken
			// again, nor escalated, on the tier its provider refuses.
			if n, err := r.FallBack(work); err != nil && work.Err() == nil {
				logger.Error("the fallback by rule did not look at every open task", "error", err, "moved", n)
			} else if n > 0 {
				logger.Info("tasks moved to their tier's else, its provider refusing (ADR 0148)", "tasks", n)
			}
			if n, err := r.Revive(work); err != nil && work.Err() == nil {
				logger.Error("open tasks were not kept going", "error", err, "acted", n)
			} else if n > 0 {
				logger.Info("open tasks kept going: begun, started or woken again, or escalated", "tasks", n)
			}
		}
	}()
	logger.Info("running lifecycle sessions", "agents", w.cfg.Agents, "grace", w.cfg.Grace, "volume", w.cfg.VolumeSize, "cache", w.cfg.CacheClaim, "max_running", w.cfg.Running())
	return r
}

// jobEndsRead is how many of the latest Jobs' ends are read for a pod's.
const jobEndsRead = 500

// errNotReady is not final: what asked is asked again.
var errNotReady = fmt.Errorf("the session runner is not ready yet: %w", message.ErrRetry)

// errNoRunner is final: this dispatcher runs no sessions (no cluster).
var errNoRunner = errors.New("this dispatcher runs no sessions' pods (it has no cluster to make them in)")

// notReady is why the runner is not there: for now, or for good.
func (w *sessionRunning) notReady() error {
	if w.none.Load() {
		return errNoRunner
	}
	return errNotReady
}

// taskOfMessage is the task made of a message, if one was: none where no
// runner comes in this process, an error until the records are there.
func (w *sessionRunning) taskOfMessage(ctx context.Context, id string) (queueTask, bool, error) {
	rec := w.records.Load()
	if rec == nil {
		if w.none.Load() {
			return queueTask{}, false, nil
		}
		return queueTask{}, false, errNotReady
	}
	t, ok, err := rec.Task(ctx, TaskOfMessage(id))
	if err != nil || !ok {
		return queueTask{}, ok, err
	}
	stalled, quiet, err := rec.Stalled(ctx, t)
	return queueTask{Task: t, Stalled: stalled, Quiet: quiet}, true, err
}

// cancelTask cancels a task as the owner would, for the queue.
func (w *sessionRunning) cancelTask(ctx context.Context, id, why string) error {
	rec := w.records.Load()
	if rec == nil {
		return w.notReady()
	}
	_, err := rec.Cancel(ctx, message.Caller{Owner: true}, "", id, why)
	return err
}

// TaskOfMessage is the id of the task made of a message, so that it is
// made once however often the message is routed.
func TaskOfMessage(id string) string { return "tm" + id }

// Amend is the starter's: a session's Job made the session's way, or not
// started until the runner is there.
func (w *sessionRunning) Amend(ctx context.Context, a dispatch.Attempt, job map[string]any) error {
	p, err := kube.ParsePayload(a.Task.Payload)
	if err != nil || p.Env[runner.EnvLifecycle] == "" {
		return err
	}
	r := w.run.Load()
	if r == nil {
		return w.notReady()
	}
	return r.Amend(ctx, a, job)
}

// The message layer's view (message.Lifecycle).

func (w *sessionRunning) Runs(agent string) bool { return w.cfg.Runs(agent) }

// Place is a wake's pool and time: an owner's conversation's are the
// attended pool's (ADR 0118), as its profile says.
func (w *sessionRunning) Place(ctx context.Context, session string, env map[string]string) (string, time.Duration) {
	runner.Payload(env)
	var p records.Profile
	if rec := w.records.Load(); rec != nil {
		if s, ok, err := rec.Session(ctx, session); err == nil && ok {
			p = s.Profile
		}
	}
	if p.Split != nil {
		env["TASK_SPLIT"] = p.Split.String()
	}
	return w.cfg.PoolOf(p), w.cfg.TimeoutOf(p)
}

func (w *sessionRunning) Wakeable(ctx context.Context, session string) error {
	rec := w.records.Load()
	if rec == nil {
		return w.notReady()
	}
	s, ok, err := rec.Session(ctx, session)
	if err != nil || !ok {
		return retryable(err) // a session the records do not have is woken as any other
	}
	if !s.Ended.IsZero() {
		return fmt.Errorf("session %s ended with its task (%s)", session, s.EndReason)
	}
	return nil
}

func (w *sessionRunning) Successor(ctx context.Context, session string) (string, bool, error) {
	rec := w.records.Load()
	if rec == nil {
		return "", false, nil
	}
	return rec.Successor(ctx, session)
}

func (w *sessionRunning) Held(ctx context.Context, session string) (string, bool, error) {
	rec := w.records.Load()
	if rec == nil {
		return "", false, nil
	}
	return rec.Held(ctx, session)
}

func (w *sessionRunning) Yielding(ctx context.Context, session string) (string, error) {
	rec := w.records.Load()
	if rec == nil {
		return "", nil
	}
	return rec.Yielding(ctx, session)
}

func (w *sessionRunning) FollowUp(ctx context.Context, session string, m message.Message) (string, bool, error) {
	rec := w.records.Load()
	if rec == nil {
		return "", false, w.notReady()
	}
	if m.ClosesQuestions {
		// The answering agent's answer to the dreamer's questions: the
		// dreamer's own follow-up, charged to no open task (ADR
		// 0121).
		to, ok, err := rec.AnswerFor(ctx, session, m.From, m.ID)
		return to, ok, retryable(err)
	}
	to, ok, err := rec.FollowUpFor(ctx, session, m.From, m.From == message.Owner && !m.Host, m.Answers != "", m.ID)
	return to, ok, retryable(err)
}

// OfMessage says whether a session is of the task made of a message (ADR
// 0121: only its answer to the dreamer's questions counts).
func (w *sessionRunning) OfMessage(ctx context.Context, session, msg string) (bool, error) {
	rec := w.records.Load()
	if rec == nil {
		return false, w.notReady()
	}
	ss, ok, err := rec.Session(ctx, session)
	if err != nil || !ok {
		return false, retryable(err)
	}
	return ss.Task == TaskOfMessage(msg), nil
}

// AnswerFollowUp says how the dreamer's work on the answer that counted
// went (ADR 0121): the follow-up of its session's task that
// took the answer, on ("") or how it ended (answered, cut, failed) and why
// where it was cut or failed; false where none took it.
func (w *sessionRunning) AnswerFollowUp(ctx context.Context, session, answer string, at time.Time) (string, string, bool, error) {
	rec := w.records.Load()
	if rec == nil {
		return "", "", false, w.notReady()
	}
	fu, ok, err := rec.FollowUpOf(ctx, session, answer, at)
	if err != nil || !ok || fu.Ended.IsZero() {
		return "", "", ok, err
	}
	return fu.Outcome, cmp.Or(fu.Cut, fu.Failed), true, nil
}

// EndQuestions ends the answering agent's task made of the dreamer's
// questions, where it is still open once its time to answer has passed
// (ADR 0121): done where its answer was taken, failed
// where the questions went on to the owner.
func (w *sessionRunning) EndQuestions(ctx context.Context, msg string, answered bool, why string) error {
	rec := w.records.Load()
	if rec == nil {
		return w.notReady()
	}
	t, ok, err := rec.Task(ctx, TaskOfMessage(msg))
	if err != nil || !ok || records.Finished(t.State) {
		return err
	}
	state := records.Failed
	if answered {
		state = records.Done
	}
	_, err = rec.FinishAs(ctx, "dispatcher", t.ID, state, records.Result{First: why})
	if errors.Is(err, records.ErrInvalid) {
		return nil // finished meanwhile
	}
	return err
}

func (w *sessionRunning) Claim(ctx context.Context, c message.Caller, session string) error {
	r := w.run.Load()
	if r == nil {
		return errNotReady
	}
	err := r.Claim(ctx, c.Pod, c.PodUID, session)
	if errors.Is(err, runner.ErrForbidden) {
		err = fmt.Errorf("%w: %v", message.ErrForbidden, err)
	}
	return err
}

func (w *sessionRunning) FromMessage(ctx context.Context, m message.Message, agent string) (string, string, error) {
	rec := w.records.Load()
	if rec == nil {
		return "", "", w.notReady()
	}
	title, _, _ := strings.Cut(strings.TrimSpace(m.Body), "\n")
	if r := []rune(title); len(r) > 100 {
		title = string(r[:100]) + "..."
	}
	// Its first session answers the message at its first turn (the
	// records give it the message when it starts).
	in := records.NewTask{ID: TaskOfMessage(m.ID), Title: title, Brief: m.Body, Agent: agent, Model: m.Model, Effort: m.Effort, Tier: m.Tier, Split: m.Split, FixedTier: m.Queued, EffortOverride: m.EffortOverride, Resolved: m.Tier != "" && m.Model != "", Scope: m.Scope, Budget: m.Budget, Message: m.ID}
	if m.Queued && m.From == message.Owner {
		in.HardRequest = m.HardRequest
	}
	// Whose words it traces to: its sender's turn's as it sent it, an
	// item's of the queue, the owner's for his (ADR 0127).
	req := m.MakerRequest()
	in.Request = &req
	var t records.Task
	var err error
	if m.Answerer != "" {
		// The dreamer's questions sent to the answering agent first (ADR
		// 0121): the dispatcher's own task, under no
		// agent's grant (its count is the questions' own, perDay), with
		// the budget the installation gives and a deadline, past which
		// the questions go on to the owner.
		in.Deadline = m.Due
		t, err = rec.CreateAs(ctx, m.From, "", in)
	} else if message.StartsUnderGrant(m) {
		// Another agent's message: a task under the sender's grant, made by
		// it on the owner's behalf (ADR 0117).
		session := ""
		if kind, rest := message.Split(m.From); kind == "session" {
			session = rest
		}
		t, err = rec.CreateFor(ctx, m.Agent, session, in)
		if errors.Is(err, records.ErrForbidden) {
			// Past the sender's grant: the message is refused, its sender told.
			return "", "", fmt.Errorf("%w: %s", message.ErrForbidden, strings.TrimPrefix(err.Error(), records.ErrForbidden.Error()+": "))
		}
	} else {
		if m.From == message.Owner && m.AddedBy != "" {
			// An item an agent added: the owner's queue gave it, the agent asked.
			in.AddedBy, in.AddedSession = message.AgentAddress(m.AddedBy), m.AddedSession
		}
		t, err = rec.CreateAs(ctx, m.From, "", in)
	}
	if err != nil {
		return "", "", retryable(err)
	}
	t, _, err = rec.Task(ctx, t.ID)
	if err != nil {
		return "", t.ID, retryable(err)
	}
	if len(t.Sessions) == 0 {
		if t.State == records.Waiting && strings.HasPrefix(t.Waits, records.WaitsRoom) {
			return "", t.ID, nil
		}
		return "", t.ID, fmt.Errorf("task %s was made and its session did not start (%s)", t.ID, t.Waits)
	}
	return t.Sessions[len(t.Sessions)-1], t.ID, nil
}

// retryable is an error of the records that is not a refusal, as one the
// message layer tries again (a database that did not answer).
func retryable(err error) error {
	if err == nil || errors.Is(err, dispatch.ErrInvalid) || errors.Is(err, dispatch.ErrNotFound) || errors.Is(err, records.ErrForbidden) {
		return err
	}
	return fmt.Errorf("%w (%w)", err, message.ErrRetry)
}
