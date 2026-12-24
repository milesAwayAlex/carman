// Package runner runs the sessions of agents whose entry says lifecycle:
// sessions (ADR 0099): each session in a pod of its own on
// a volume of its own, a Job for each wake made from the agent's own job
// template with the session's model and effort, with a supervisor as the pod's
// first process (cmd/dispatcher supervise).
//
// What it does for the dispatcher: Begin starts a task's first session,
// Wake starts a pod for a session that has none, Amend turns the Job the
// dispatcher's starter makes for a wake into the session's, Report takes
// what a session's supervisor says, and the volume calls make, find and
// remove a session's volume and run a job on it (for the storage tiers).
package runner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	seam "carman/internal/harness"
	"carman/internal/modeltier"
)

// The variables a wake's Job is given (beside the dispatcher's own TASK_ID,
// TASK_ATTEMPT and TASK_CLASS), and what the supervisor reads.
const (
	// EnvSession is the session's id.
	EnvSession = "TASK_SESSION"
	// EnvLifecycle says the Job is a session's: start (its first pod),
	// wake, or compact (a pod only to compact, which ends after it).
	EnvLifecycle = "TASK_LIFECYCLE"
	// EnvInput is what a compaction wake types: /compact, or what the
	// storage tiers ask.
	EnvInput = "TASK_INPUT"
	// EnvKey names a wake to compact: the try of the compaction the tiers
	// asked for, which the session's record says is still asked.
	EnvKey = "TASK_WAKE_KEY"
	// EnvMessage is the message a wake was started for, if one was.
	EnvMessage = "TASK_MESSAGE"
	// EnvProfile is the session's profile, JSON.
	EnvProfile = "SESSION_PROFILE"
	// EnvDir is where the session's volume is mounted.
	EnvDir = "SESSION_DIR"
	// EnvGrace is how long a pod waits, idle with nothing for its session,
	// before it ends.
	EnvGrace = "SESSION_GRACE"
	// EnvAsked is when a pod was asked for (RFC 3339): how long it waited
	// for a place among the sessions' pods is told to its session.
	EnvAsked = "TASK_ASKED"
)

// Lifecycle kinds of a wake's Job.
const (
	Start   = "start"
	Woken   = "wake"
	Compact = "compact"
)

// Pool is the dispatcher's pool a session's pods are counted in
// (dispatch.Config.Pools): apart from the installation's other work, so
// that pods that live for hours hold no place of DISPATCHER_MAX_RUNNING.
const Pool = "sessions"

// PoolAttended is the pool every pod of an owner's conversation is
// counted in (ADR 0118), an attach's and a headless wake's alike: his
// sessions wait behind no other agent's work, and it behind none of his.
const PoolAttended = "attended"

// Priorities within the pool: a wake to compact goes ahead of the others,
// which have their cache's window to keep (a message's wake is the message
// layer's, 50).
const (
	PriorityStart   = 0
	PriorityCompact = 100
)

// Labels on a session's Job and pod, and on a job run on its volume.
const (
	LabelSession   = kube.LabelSession
	LabelLifecycle = kube.LabelLifecycle
	LabelVolume    = "session-volume"
)

// Mount is where a session's volume is mounted in its pod. On it: projects
// (the harness's transcripts, linked as ~/.claude/projects), work (the
// working directory), commands (the registered commands' logs and exits)
// and supervisor.log.
const Mount = "/session"

// Config is what an installation sets (the chart's sessions: block).
type Config struct {
	// Agents are the agents whose sessions this runs.
	Agents map[string]bool
	// Grace is how long a pod stays, idle with nothing for its session,
	// before it ends (90 s when zero).
	Grace time.Duration
	// PodDeadline is the longest a session's pod may run (12 h when zero).
	PodDeadline time.Duration
	// MaxRunning is how many sessions' pods may run (or be starting) at
	// once, counted apart from the dispatcher's other work (6 when zero).
	MaxRunning int
	// VolumeSize and StorageClass are a new session volume's.
	VolumeSize   string
	StorageClass string
	// CacheClaim is a volume of caches every session's pod shares (Go's
	// build and module caches, npm's), mounted at /var/cache/agent; empty
	// for none.
	CacheClaim string
	// Landing is how long a scheduled run waits past its routine's
	// deadline for the wrap-up turn and the hand-over at it (ADR 0102):
	// the turn's length before a cut, and five minutes; 15m when zero.
	Landing time.Duration
	// CacheAgents are the agents whose pods mount it: those whose tools
	// are all. A restricted agent's pod (the dreamer's) shares nothing
	// writable with the others'.
	CacheAgents map[string]bool
	// Labels go on every object the runner makes (the installation's
	// pod labels).
	Labels map[string]string
	// AttendedGrace, AttendedPodDeadline and AttendedRunning are Grace,
	// PodDeadline and MaxRunning for the pods of an owner's conversations
	// (sessions.attended; 10 minutes, 24 hours and 6 when zero).
	AttendedGrace       time.Duration
	AttendedPodDeadline time.Duration
	AttendedRunning     int
	// AttendedPool: the dispatcher has the attended pool (an attended
	// agent is in the installation); without it a conversation's pod
	// is counted in the sessions' pool, not in no pool.
	AttendedPool bool
	// VolumesElsewhere is for a trial whose dispatcher the cluster lets
	// make no volumes: refused, the runner takes the volume of the
	// session's name as made by someone who may (the trial's check), and
	// the pod waits for it. Off, a refusal is an error.
	VolumesElsewhere bool
}

func (c Config) grace() time.Duration {
	if c.Grace > 0 {
		return c.Grace
	}
	return 90 * time.Second
}

func (c Config) podDeadline() time.Duration {
	if c.PodDeadline > 0 {
		return c.PodDeadline
	}
	return 12 * time.Hour
}

// Running is how many sessions' pods may run at once: the pool's limit.
func (c Config) Running() int {
	if c.MaxRunning > 0 {
		return c.MaxRunning
	}
	return 6
}

// Timeout is how long an attempt of a wake may run: the pod's deadline and
// a margin, so that the Job's own failure is what is recorded.
func (c Config) Timeout() time.Duration { return c.podDeadline() + 10*time.Minute }

// Attended is how many pods of the owner's conversations may run at once:
// the attended pool's limit.
func (c Config) Attended() int {
	if c.AttendedRunning > 0 {
		return c.AttendedRunning
	}
	return 6
}

// graceOf, podDeadlineOf, PoolOf and TimeoutOf are a session's: its
// profile says whether it is an owner's conversation's.
func (c Config) graceOf(p Profile) time.Duration {
	switch {
	case !p.Attended:
		return c.grace()
	case c.AttendedGrace > 0:
		return c.AttendedGrace
	}
	return 10 * time.Minute
}

func (c Config) podDeadlineOf(p Profile) time.Duration {
	switch {
	case !p.Attended:
		return c.podDeadline()
	case c.AttendedPodDeadline > 0:
		return c.AttendedPodDeadline
	}
	return 24 * time.Hour
}

// PoolOf is the pool a session's pods are counted in.
func (c Config) PoolOf(p Profile) string {
	if p.Attended && c.AttendedPool {
		return PoolAttended
	}
	return Pool
}

// TimeoutOf is Timeout for a session's wake.
func (c Config) TimeoutOf(p Profile) time.Duration { return c.podDeadlineOf(p) + 10*time.Minute }

// placeWords names a session's pool and its limit.
func (c Config) placeWords(p Profile) string {
	if c.PoolOf(p) == PoolAttended {
		return fmt.Sprintf("the pods of the owner's conversations (sessions.attended.maxRunning: %d)", c.Attended())
	}
	return fmt.Sprintf("the installation's session pods (sessions.maxRunning: %d)", c.Running())
}

// limitOf is the limit of a session's pool.
func (c Config) limitOf(p Profile) int {
	if c.PoolOf(p) == PoolAttended {
		return c.Attended()
	}
	return c.Running()
}

// Runs says whether an agent's sessions are run here.
func (c Config) Runs(agent string) bool { return c.Agents[agent] }

// Runner runs lifecycle sessions.
type Runner struct {
	Config
	Records Records
	// Tiers gives the volume a wake mounts; nil: the session's record's.
	Tiers Tiers
	// ModelTiers are the installation's tiers of model and effort, as the
	// dispatcher has them, and Refuses whether every account of a tier's
	// provider refuses its model now: the fallback by rule (ADR 0148,
	// decision 12, slice C8; fallback.go), off where Refuses is nil.
	ModelTiers modeltier.Set
	Refuses    func(ctx context.Context, tier string) (Refusal, bool)
	// Log is where the rule says why it leaves a failed turn where it is
	// (nil: not said); passed, what it said last of each session.
	Log      *slog.Logger
	passedMu sync.Mutex
	passed   map[string]string
	// Kube is the dispatcher's client, Starter its starter (for an agent's
	// job template).
	Kube    *kube.Client
	Starter *kube.Starter
	// Submit submits a task to the dispatcher.
	Submit func(ctx context.Context, t dispatch.TaskSpec) error
	// Explain says where a task is.
	Explain func(ctx context.Context, id string) (dispatch.TaskStatus, error)
	// Emit appends to the dispatcher's log (the end of a wake's attempt
	// for a session that has ended).
	Emit func(ctx context.Context, e dispatch.Event) error
	// Tell sends a message from the dispatcher itself (Revive's to a
	// session whose turn failed); Escalate escalates a task to the owner
	// (when Revive gives up on it).
	Tell     func(ctx context.Context, to, body string) error
	Escalate func(ctx context.Context, task, why string) error
	// JobEnds are the latest Jobs' ends in the dispatcher's log, and
	// SlotRecords the build slots' events since a time: how a session's
	// pod ended, and the heavy commands it held slots for (ADR
	// 0140). Nil: not known.
	JobEnds     func(ctx context.Context) ([]kube.JobEnded, error)
	SlotRecords func(ctx context.Context, since time.Time) ([]dispatch.Event, error)
	// Class is the class (the CronJob) that runs an agent; "agent-NAME"
	// when nil.
	Class func(ctx context.Context, agent string) (string, error)
	Now   func() time.Time

	// claims are pods' labels as Claim read them, by the pod's UID.
	claimsMu sync.Mutex
	claims   map[string]map[string]string

	// toldEnded are sessions Reconcile told what ended with their pod
	// whose record did not take it yet (a store error), so that the next
	// pass does not tell them again; by session, the commands told of.
	toldMu    sync.Mutex
	toldEnded map[string]string
	// gone are when Reconcile first found a session's pod gone, its Job's
	// end not yet in the log (ADR 0140); by session.
	gone map[string]goneAt
	// deadlineTold are Jobs whose deadline's cut the owner was told of at
	// a pass whose record did not take it (PodDeadlines).
	deadlineTold map[string]bool
	// overdue are the attempts HoldOverdue held, each until when, while
	// their Jobs are listed.
	overdueMu sync.Mutex
	overdue   map[string]time.Time
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Clock is the runner's time.
func (r *Runner) Clock() time.Time { return r.now() }

func (r *Runner) class(ctx context.Context, agent string) (string, error) {
	if r.Class != nil {
		return r.Class(ctx, agent)
	}
	return "agent-" + agent, nil
}

// ErrNotRun is a session or task this runner does not run.
var ErrNotRun = errors.New("not run under the session lifecycle")

// Begin starts a task's first session (records.Starter): it freezes the
// profile from the agent's job template and the task, makes the session's
// record and its volume, and submits the start of its pod. Begun again, it
// gives the session it started and submits nothing more.
func (r *Runner) Begin(ctx context.Context, taskID string) (Session, error) {
	s, t, err := r.prepare(ctx, taskID)
	if err != nil {
		return s, err
	}
	if t.Conversation() && s.Seq <= 1 {
		// Its first start is the owner's, at his terminal (Open); one
		// after a hand-over starts as any.
		return s, fmt.Errorf("task %s is the owner's conversation %s: its session starts when he goes to it", t.ID, t.Name)
	}
	return s, r.submitStart(ctx, s)
}

// Open starts an owner's conversation's first session (records.Opener):
// its record and volume, as Begin makes them, and a wake of it for him at
// his terminal, where no turn of a brief runs (ADR 0118). Opened again,
// it starts no second wake while the first is on its way.
func (r *Runner) Open(ctx context.Context, taskID, by string) (Session, error) {
	s, t, err := r.prepare(ctx, taskID)
	if err != nil {
		return s, err
	}
	if !t.Conversation() {
		return s, fmt.Errorf("task %s is no conversation: its first session starts with its brief", t.ID)
	}
	if _, err := r.attachWake(ctx, s, AttachState{Session: s.ID, Agent: s.Agent, Task: t.ID, Tier: s.Tier}, by); err != nil {
		return s, err
	}
	if u, err := r.session(ctx, s.ID); err == nil {
		s = u
	}
	return s, nil
}

// prepare makes a task's first session's record and volume, or gives the
// ones made before.
func (r *Runner) prepare(ctx context.Context, taskID string) (Session, Task, error) {
	t, ok, err := r.Records.Task(ctx, taskID)
	if err != nil {
		return Session{}, t, err
	}
	if !ok {
		return Session{}, t, fmt.Errorf("%w: task %s", dispatch.ErrNotFound, taskID)
	}
	if !r.Runs(t.Agent) {
		return Session{}, t, fmt.Errorf("%w: task %s is for agent %s, whose entry does not say lifecycle: sessions", ErrNotRun, taskID, t.Agent)
	}
	if records.Finished(t.State) {
		return Session{}, t, fmt.Errorf("task %s is %s: no session is started for it", taskID, t.State)
	}
	var s Session
	if n := len(t.Sessions); n > 0 {
		if last, ok, err := r.Records.Session(ctx, t.Sessions[n-1]); err != nil {
			return Session{}, t, err
		} else if ok && last.Ended.IsZero() {
			s = last
		}
	}
	if s.ID == "" {
		class, err := r.class(ctx, t.Agent)
		if err != nil {
			return Session{}, t, err
		}
		// A first session of a tier whose provider refuses starts on its
		// else (ADR 0148, decision 12).
		t = r.startOnElse(ctx, class, t)
		p, err := r.freeze(ctx, class, t)
		if err != nil {
			return Session{}, t, err
		}
		if s, err = r.Records.StartSession(ctx, taskID, p); err != nil {
			return Session{}, t, err
		}
	}
	// One that takes a task over from a session whose volume went cold is
	// restored from that copy when its pod is to start (Amend's Ensure).
	if s.Volume == "" && s.Tier != records.TierCold {
		// Its first volume may be there from a Begin that did not finish.
		vol := "session-" + s.ID
		detail := map[string]any{"volume": vol}
		err := r.Kube.Do(ctx, http.MethodGet, r.Kube.Path("persistentvolumeclaims")+"/"+vol, nil, nil)
		if kube.IsStatus(err, http.StatusNotFound) {
			vol, err = r.NewVolume(ctx, s.ID)
			detail["volume"] = vol
		}
		if r.VolumesElsewhere && kube.IsStatus(err, http.StatusForbidden) {
			// A dispatcher the cluster lets make no volumes (a trial's, where
			// the installation has not given it the right): the volume of
			// the session's name is to be made by someone who may, and its
			// pod waits for it.
			vol, err = "session-"+s.ID, nil
			detail["volume"], detail["made"] = vol, "elsewhere: the cluster lets this dispatcher make no volumes"
		}
		if err != nil {
			return s, t, fmt.Errorf("session %s: its volume: %w", s.ID, err)
		}
		s, err = r.Records.SessionEvent(ctx, s.ID, "volume", detail,
			func(x *Session) error { x.Volume = vol; return nil })
		if err != nil {
			return s, t, err
		}
	}
	return s, t, nil
}

func (r *Runner) submitStart(ctx context.Context, s Session) error {
	class, err := r.class(ctx, s.Agent)
	if err != nil {
		return err
	}
	return r.submit(ctx, s, class, startTask(s), PriorityStart, map[string]string{EnvLifecycle: Start})
}

// freeze is the profile a task's session starts on: the task's model and
// effort or else the agent's, and, for the record, the
// agent's image as its job template names it (its digest is read from the
// first pod), the session's working directory and home. The harness's
// version, its flags and MCP servers are filled in at the first start.
// Its memory's scope is its task's, else its agent's (CMEM_SCOPE in the
// template).
func (r *Runner) freeze(ctx context.Context, class string, t Task) (Profile, error) {
	p := Profile{Follow: t.Follow, TierAsked: t.TierAsked, TierAnswered: t.TierAnswered, Split: t.Split, HarnessName: t.HarnessName, Model: t.Model, Effort: t.Effort, Cwd: cmp.Or(t.Dir, Mount+"/work"), Home: "/home/agent", Scope: t.Scope, Attended: t.Conversation()}
	if r.Starter == nil {
		return p, nil
	}
	env, err := r.templateEnv(ctx, class)
	if err != nil {
		return p, err
	}
	p.Image = env[templateImage]
	if p.Scope == "" {
		p.Scope = env["CMEM_SCOPE"]
	}
	// A routine's session starts on the first model of its routine's own
	// ladder, where the agent has one, as run-routine takes it.
	if p.Model == "" && t.Routine != "" {
		p.Model, _, _ = strings.Cut(env["CMEM_ROUTINE_MODELS_"+RoutineEnv(t.Routine)], ",")
		p.Model = strings.TrimSpace(p.Model)
	}
	if p.Model == "" {
		p.Model, _, _ = strings.Cut(env["CMEM_ROUTINE_MODELS"], ",")
		p.Model = strings.TrimSpace(p.Model)
	}
	if p.Effort == "" {
		p.Effort = env["AGENT_EFFORT"]
		// A routine with a ladder of its own, of a tier, takes that tier's
		// effort where the entry says none (AGENT_EFFORT_ROUTINE).
		if e := env["AGENT_EFFORT_"+RoutineEnv(t.Routine)]; t.Routine != "" && t.Model == "" && e != "" {
			p.Effort = e
		}
	}
	// The harness (ADR 0148, decision 1): its task's, else its tier's;
	// a kind of start not built on it is not started.
	tiers, _ := modeltier.Parse(env["AGENT_TIERS"])
	asked := t.AssignedTier()
	if asked == "" && t.Model == "" {
		asked = env["AGENT_TIER"]
		// A routine with a ladder of its own asks for that ladder's tier
		// (the dreamer's modelsFor), as its record says below.
		if t.Routine != "" && env["CMEM_ROUTINE_MODELS_"+RoutineEnv(t.Routine)] != "" {
			asked = env["AGENT_TIER_"+RoutineEnv(t.Routine)]
		}
	}
	p.HarnessName = cmp.Or(t.HarnessName, string(tiers.Harness(asked)))
	if err := seam.Refused(seam.Kind(p.HarnessName), seam.TaskSession); err != nil {
		return p, err
	}
	// One that takes the task over from a session before on another
	// harness (its tier changed harness since) starts afresh on its own,
	// as a hand-over to another tier does (ADR 0148, decision 12).
	//
	// The mode its entry's pods would run Codex in (decision 9), refused at
	// its making with the reason, rather than in each pod it would start
	// (the pod holds it too).
	if err := modeRefused(env, seam.Kind(p.HarnessName), asked); err != nil {
		return p, err
	}
	// The tier asked and the tier that answered (ADR 0106).
	if len(tiers) > 0 || asked != "" {
		if p.TierAsked = t.TierAsked; p.TierAsked == "" && t.Model == "" {
			p.TierAsked = env["AGENT_TIER"]
			// A routine with a ladder of its own asks for that ladder's tier.
			if t.Routine != "" && env["CMEM_ROUTINE_MODELS_"+RoutineEnv(t.Routine)] != "" {
				p.TierAsked = env["AGENT_TIER_"+RoutineEnv(t.Routine)]
			}
		}
		if asked != "" {
			if t.Model == "" && p.Follow.Override == "" {
				p.Follow.Override = env["AGENT_SESSION_EFFORT_OVERRIDE"]
			}
			p.Follow.Default = cmp.Or(env["AGENT_SESSION_EFFORT_OVERRIDE"], env["AGENT_SESSION_EFFORT_DEFAULT"])
			if p.Follow.Default == "" && tiers[asked].Effort == "" {
				p.Follow.Default = env["AGENT_EFFORT"]
			}
			if p.Follow.Group == "" {
				p.Follow.Group = r.ModelTiers[asked].Group
			}
		}
		p.TierAnswered = tiers.Answered(p.Model, p.Effort, asked)
		if t.Split != nil {
			p.Split = t.Split
			p.TierAnswered = asked
		}
		if p.TierAsked == "" {
			p.TierAsked = modeltier.None
		}
	}
	return p, nil
}

// modeRefused says why the pods of an entry, whose job template's
// environment env is, would not run a session on harness k for the tier
// asked (ADR 0148, decision 9); nil where they would, or where the
// template does not say its entry's mode (left to the pod).
func modeRefused(env map[string]string, k seam.Kind, asked string) error {
	if k != seam.Codex || env["AGENT_EFFECTIVE_MODE"] == "" {
		return nil
	}
	pod := seam.PodFromEnv(func(name string) string { return env[name] })
	// A deny rule is held by the managed hook from root's file of the
	// entry's rules (slice B5), which is in its pods and not here:
	// whether it reads is the pod's to say.
	pod.DenyRules = false
	// So is a restricted entry's allowance (slice C4).
	pod.RulesElsewhere = true
	_, err := seam.SessionMode(k, asked, pod)
	return err
}

// AdmitsTier says why a session of the agent would not start on the tier
// on harness k, as its entry's job template has its mode (records.Admitter): a hand-over
// or a move to it is refused before the session it ends has ended.
func (r *Runner) AdmitsTier(ctx context.Context, agent, tier string, k seam.Kind) error {
	if r.Starter == nil {
		return nil
	}
	class, err := r.class(ctx, agent)
	if err != nil {
		return err
	}
	env, err := r.templateEnv(ctx, class)
	if err != nil {
		return err
	}
	// The harness is the one the dispatcher's tiers give, which the
	// session starts on; the entry's template says its mode.
	return modeRefused(env, k, tier)
}

var _ records.Admitter = (*Runner)(nil)

// templateImage is where templateEnv gives the container's image, under
// a name no variable has.
const templateImage = "=image"

// templateEnv is the plain environment of the first container of the
// job template of the CronJob class names, and its image (templateImage).
func (r *Runner) templateEnv(ctx context.Context, class string) (map[string]string, error) {
	return TemplateEnv(ctx, r.Starter, class)
}

// TemplateEnv reads the same job entry for the queue and for sessions.
func TemplateEnv(ctx context.Context, starter *kube.Starter, class string) (map[string]string, error) {
	tmpl, _, err := starter.Template(ctx, class)
	if err != nil {
		return nil, err
	}
	containers, _ := kube.Dig(tmpl, "spec", "template", "spec", "containers").([]any)
	if len(containers) == 0 {
		return nil, fmt.Errorf("the CronJob %s's job template has no container", class)
	}
	c, _ := containers[0].(map[string]any)
	env := map[string]string{}
	env[templateImage], _ = c["image"].(string)
	for _, e := range asList(c["env"]) {
		if m, ok := e.(map[string]any); ok {
			if v, ok := m["value"].(string); ok {
				env[fmt.Sprint(m["name"])] = v
			}
		}
	}
	return env, nil
}

// Wake starts a pod for a session that has none, for a reason other than
// a message (a message's wake is the message layer's: Lifecycle.Payload):
// kind compact, with the input the pod types, which ends the pod after
// that one turn and does not count as the session woken for work. The
// wake is named by key (the tiers' name for this try): asked again with
// the same key, it starts nothing more.
func (r *Runner) Wake(ctx context.Context, sessionID, kind, input, key string) (string, error) {
	if kind != Compact {
		return "", fmt.Errorf("%w: a session is woken here only to compact; a message wakes it otherwise", dispatch.ErrInvalid)
	}
	if key == "" {
		return "", fmt.Errorf("%w: a wake to compact is named", dispatch.ErrInvalid)
	}
	s, err := r.session(ctx, sessionID)
	if err != nil {
		return "", err
	}
	if !s.Ended.IsZero() {
		return "", fmt.Errorf("session %s has ended: it is not woken", sessionID)
	}
	if s.Tier == records.TierPod || s.Tier == records.TierHeld {
		return "", fmt.Errorf("session %s has a pod (%s): it compacts there, not in another", sessionID, s.Tier)
	}
	class, err := r.class(ctx, s.Agent)
	if err != nil {
		return "", err
	}
	id := CompactTask(sessionID, key)
	if err := r.submit(ctx, s, class, id, PriorityCompact, map[string]string{EnvLifecycle: Compact, EnvInput: input, EnvKey: key}); err != nil {
		return "", err
	}
	if _, err := r.Records.SessionEvent(ctx, sessionID, "wake", Wake{Kind: Compact, Ref: id, At: r.now()}, nil); err != nil {
		return id, err
	}
	return id, nil
}

// CompactTask is the dispatcher's task of a wake to compact.
func CompactTask(session, key string) string { return "lifecycle-compact/" + session + "/" + key }

// WakeState is where the wake to compact of that key is: "" when the
// dispatcher has no task of it, else its task's state.
func (r *Runner) WakeState(ctx context.Context, sessionID, key string) (string, error) {
	if r.Explain == nil {
		return "", errors.New("the runner cannot ask the dispatcher where a task is")
	}
	st, err := r.Explain(ctx, CompactTask(sessionID, key))
	if errors.Is(err, dispatch.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return string(st.State), nil
}

func (r *Runner) submit(ctx context.Context, s Session, class, id string, priority int, env map[string]string) error {
	env[EnvSession] = s.ID
	if s.Profile.Split != nil {
		env["TASK_SPLIT"] = s.Profile.Split.String()
	}
	if env[EnvAsked] == "" {
		env[EnvAsked] = r.now().UTC().Format(time.RFC3339)
	}
	payload, _ := json.Marshal(map[string]any{"env": env})
	return r.Submit(ctx, dispatch.TaskSpec{ID: id, Class: class, Priority: priority, Pool: r.PoolOf(s.Profile), Payload: payload, AttemptTimeout: r.TimeoutOf(s.Profile)})
}

// Payload is what a message's wake of a session adds to the task the
// message layer submits: that the Job is a session's, so that Amend makes
// it one.
func Payload(env map[string]string) {
	if env[EnvSession] == "" {
		return
	}
	env[EnvLifecycle] = Woken
	if env[EnvAsked] == "" {
		env[EnvAsked] = time.Now().UTC().Format(time.RFC3339)
	}
}

func (r *Runner) session(ctx context.Context, id string) (Session, error) {
	s, ok, err := r.Records.Session(ctx, id)
	if err == nil && !ok {
		err = fmt.Errorf("%w: session %s", dispatch.ErrNotFound, id)
	}
	return s, err
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}
