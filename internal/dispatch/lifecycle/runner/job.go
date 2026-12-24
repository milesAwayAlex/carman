package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	seam "carman/internal/harness"
	"carman/internal/modeltier"
)

// CacheMount is where the shared caches are, in a session's pod.
const CacheMount = "/var/cache/agent"

// Amend makes the Job the dispatcher's starter made from an agent's job
// template into a session's (kube.Starter.Amend): the session's volume at
// /session in place of the shared conversations, the supervisor as the
// first process, the session's model and effort (the image and the rest
// stay the template's, current at each wake), the pod's deadline. A Job
// that is not a session's is left as it is.
func (r *Runner) Amend(ctx context.Context, a dispatch.Attempt, job map[string]any) error {
	p, err := kube.ParsePayload(a.Task.Payload)
	if err != nil {
		return err
	}
	kind := p.Env[EnvLifecycle]
	if kind == "" {
		return nil
	}
	id := p.Env[EnvSession]
	// What can never start (no session, one these records do not have,
	// an agent no longer run here, an ended session) ends its attempt.
	if id == "" {
		return r.refuse(ctx, a, fmt.Errorf("%w: a session's Job names no session", dispatch.ErrInvalid))
	}
	s, err := r.session(ctx, id)
	if errors.Is(err, dispatch.ErrNotFound) {
		return r.refuse(ctx, a, err)
	} else if err != nil {
		return err
	}
	if !r.Runs(s.Agent) {
		return r.refuse(ctx, a, fmt.Errorf("%w: session %s is agent %s's", ErrNotRun, id, s.Agent))
	}
	if !s.Ended.IsZero() {
		return r.refuse(ctx, a, fmt.Errorf("session %s has ended (%s): no pod is started for it", id, s.EndReason))
	}
	// A wake past the agent's sessions with a pod is not started yet: the
	// dispatcher keeps it and tries again, and the session is told how
	// long it waited when it starts. A start was counted when its session
	// was made; a compaction is short and has its hour, and so is a
	// wrap-up turn at a limit, which is not held back either; nor is a
	// person's, who waits at his terminal (ADR 0104); nor an owner's
	// conversation's, which is not counted there (ADR 0118).
	// It takes its place in its agent's order of waits for room, from
	// when it was first held (ADR 0145).
	if kind == Woken && !s.Profile.Attended && s.Tier != records.TierPod && s.Tier != records.TierHeld && !records.WrappingUp(s) {
		if err := r.Records.WakeRoom(ctx, id); err != nil {
			return fmt.Errorf("session %s: %w", id, err)
		}
	}
	room, roomKnown := r.roomWait(ctx, s, kind)
	waited := r.waited(s, kind, room, p.Env[EnvAsked])
	vol := s.Volume
	if r.Tiers != nil {
		if vol, err = r.Tiers.Ensure(ctx, id); err != nil {
			return fmt.Errorf("session %s: its volume: %w", id, err)
		}
	}
	if vol == "" {
		return fmt.Errorf("session %s has no volume", id)
	}
	// On record as having a pod before the pod is there, so that the
	// tiers copy or delete no volume a pod is about to mount. A pod that
	// does not come is found by Reconcile.
	name, _ := kube.Dig(job, "metadata", "name").(string)
	detail := map[string]any{"job": name, "lifecycle": kind, "volume": vol}
	if roomKnown {
		// How long it waited for room among its agent's sessions with a
		// pod, for the waits' read (ADR 0132).
		detail["agent"], detail["room_ms"] = s.Agent, room.Milliseconds()
	}
	// A task whose time runs from its start (a schedule's routine) begins
	// it here: what held the start before (the disk, the pool, the
	// admission rule, room) is not counted against it.
	if _, err := r.Records.Starting(ctx, id, detail,
		func(x *Session) error {
			// As read above: a session that handed over meanwhile, its
			// volume passed on, is not given it back.
			if !x.Ended.IsZero() || x.PassedTo != "" {
				return fmt.Errorf("%w: session %s ended as its pod was to start (%s): no pod is started for it", errEnded, id, x.EndReason)
			}
			if x.Volume != "" && x.Volume != vol {
				return fmt.Errorf("session %s changed as its pod was to start (volume %q): no pod is started for it", id, x.Volume)
			}
			x.Tier, x.Activity, x.Volume = records.TierPod, records.NoHarn, vol
			x.RoomSince, x.RoomTried, x.DiskSince, x.DiskWaited = time.Time{}, time.Time{}, time.Time{}, 0
			if waited != "" {
				x.Waited = waited
			}
			return nil
		}); err != nil {
		if errors.Is(err, errEnded) {
			return r.refuse(ctx, a, err)
		}
		return err
	}
	// Supply current settings for setup. Commit them only when the pod
	// actually reports, so failed submissions cannot consume a change.
	r.Records.RefreshProfile(&s.Profile, r.ModelTiers)
	return r.amend(job, s, vol, kind)
}

// roomWait is how long a start or wake waited for room among its agent's
// sessions with a pod (sessions.maxLive), and whether that is known: a
// wake held for room, from when it was first held, and any other wake
// none; a task's first session, from its task's making to its own (it is
// made only when there is room). Not known for the session that takes
// over at a hand-over (its wait for room is not told apart from a wait
// for the owner), nor for a compaction, which is not held.
func (r *Runner) roomWait(ctx context.Context, s Session, kind string) (time.Duration, bool) {
	switch {
	case kind == Compact:
		return 0, false
	case !s.RoomSince.IsZero():
		return max(r.now().Sub(s.RoomSince), 0), true
	case kind == Start && s.Seq == 1:
		t, ok, err := r.Records.Task(ctx, s.Task)
		if err != nil || !ok {
			return 0, false
		}
		return max(s.Created.Sub(t.Created), 0), true
	case kind == Start:
		return 0, false
	}
	return 0, true
}

// waited says what a session's pod is to tell it of how long its start
// waited: for room among its agent's sessions with a pod
// (sessions.maxLive, roomWait), and for a place among the installation's
// sessions' pods (sessions.maxRunning); "" when neither was a minute or
// more.
func (r *Runner) waited(s Session, kind string, room time.Duration, asked string) string {
	if kind == Compact {
		return ""
	}
	now := r.now()
	// Held for disk (ADR 0141), until the hold let it go:
	// no place was sought meanwhile.
	held := s.DiskWaited
	if !s.DiskSince.IsZero() {
		held += max(now.Sub(s.DiskSince), 0)
	}
	var place time.Duration
	if at, err := time.Parse(time.RFC3339, asked); err == nil {
		// Asked once the session had room (a first start), or held for
		// room since (a wake): the rest is the pool's, but for its time
		// held for disk.
		place = now.Sub(at)
		if !s.RoomSince.IsZero() {
			place = s.RoomSince.Sub(at)
		}
		place = max(place-held, 0)
	}
	var parts []string
	if room >= time.Minute {
		parts = append(parts, fmt.Sprintf("%s for room, as its agent had as many sessions with a pod as the installation lets it at once (sessions.maxLive, or maxLive on its entry)", room.Round(time.Minute)))
	}
	if held >= time.Minute {
		parts = append(parts, fmt.Sprintf("%s for disk, as the disk where sessions' volumes are was under the line under which no new session starts (dispatcher.disk.admitBelow)", held.Round(time.Minute)))
	}
	if place >= time.Minute {
		parts = append(parts, fmt.Sprintf("%s for a place among %s", place.Round(time.Minute), r.placeWords(s.Profile)))
	}
	if len(parts) == 0 {
		return ""
	}
	what := "This wake of the session"
	if kind == Start {
		what = "This session's start"
	}
	return fmt.Sprintf("%s waited %s: nothing failed, it only waited. Mind any time it cost against a deadline.", what, strings.Join(parts, ", and "))
}

// errEnded is a session that ended as its pod was to start.
var errEnded = errors.New("ended")

// Source is the source of what the runner puts in the dispatcher's log.
const Source = "lifecycle"

// refuse ends the dispatcher's attempt of a pod that can never start (its
// session has ended, is unknown, or is not run here), failed with why, so
// that its start (a wake, a retry) is not tried again each second for
// ever; it gives why.
func (r *Runner) refuse(ctx context.Context, a dispatch.Attempt, why error) error {
	if r.Emit == nil {
		return why
	}
	data, _ := json.Marshal(dispatch.Finished{Attempt: a.Name, Outcome: dispatch.OutcomeFailed, Message: why.Error()})
	err := r.Emit(ctx, dispatch.Event{ID: "lifecycle.refused/" + a.Name, Type: dispatch.TypeFinished, Source: Source,
		Subject: a.Task.ID, Time: r.now(), Data: data})
	return errors.Join(why, err)
}

func (r *Runner) amend(job map[string]any, s Session, vol, kind string) error {
	spec, _ := job["spec"].(map[string]any)
	podSpec, _ := kube.Dig(spec, "template", "spec").(map[string]any)
	containers := asList(kube.Dig(podSpec, "containers"))
	if spec == nil || podSpec == nil || len(containers) == 0 {
		return fmt.Errorf("the Job for session %s has no pod or container", s.ID)
	}
	spec["activeDeadlineSeconds"] = int64(r.podDeadlineOf(s.Profile).Seconds())
	spec["backoffLimit"] = 0
	caches := r.CacheClaim != "" && r.CacheAgents[s.Agent]
	labels := map[string]any{LabelSession: kube.LabelValue(s.ID), LabelLifecycle: "session"}
	r.addOwnLabels(labels)
	addLabels(job, labels)
	if pm, ok := kube.Dig(spec, "template").(map[string]any); ok {
		addLabels(pm, labels)
	}
	// Time for the supervisor to say the session is hot when the pod is
	// ended from outside.
	podSpec["terminationGracePeriodSeconds"] = 60
	podSpec["restartPolicy"] = "Never"

	var volumes []any
	for _, v := range asList(podSpec["volumes"]) {
		if m, ok := v.(map[string]any); ok && m["name"] == "sessions" {
			continue // the agents' shared conversations: a session has its own
		}
		volumes = append(volumes, v)
	}
	volumes = append(volumes, map[string]any{"name": "session", "persistentVolumeClaim": map[string]any{"claimName": vol}})
	if caches {
		volumes = append(volumes, map[string]any{"name": "caches", "persistentVolumeClaim": map[string]any{"claimName": r.CacheClaim}})
	}
	podSpec["volumes"] = volumes

	// The image and the harness are the agent's current ones at each wake:
	// a change of either keeps the conversation's prompt cache. The
	// session's model and effort are its own.
	c, _ := containers[0].(map[string]any)
	c["command"] = []any{"dispatcher", "supervise"}
	delete(c, "args")
	c["workingDir"] = Mount
	var mounts []any
	for _, m := range asList(c["volumeMounts"]) {
		if mm, ok := m.(map[string]any); ok && mm["name"] == "sessions" {
			continue
		}
		mounts = append(mounts, m)
	}
	mounts = append(mounts, map[string]any{"name": "session", "mountPath": Mount})
	if caches {
		mounts = append(mounts, map[string]any{"name": "caches", "mountPath": CacheMount})
	}
	c["volumeMounts"] = mounts

	profile, _ := json.Marshal(s.Profile)
	env := map[string]string{
		EnvDir:     Mount,
		EnvGrace:   r.graceOf(s.Profile).String(),
		EnvProfile: string(profile),
		// The harness keeps its transcripts on the session's volume.
		"AGENT_CONVERSATIONS":     Mount + "/projects",
		"DISPATCHER_SESSION_KIND": "headless",
		"DISPATCHER_SUPERVISED":   "1",
		"SESSION_SUPERVISOR":      "/tmp/session-supervisor.sock",
	}
	// Codex's home is on the session's volume too, beside the first
	// harness's conversations (ADR 0148, decision 5): its conversation
	// files, its state, and what each start lays out there.
	if s.Profile.HarnessName == string(seam.Codex) {
		env["CODEX_HOME"] = Mount + "/codex"
	}
	if caches {
		env["GOCACHE"] = CacheMount + "/go-build"
		env["GOMODCACHE"] = CacheMount + "/go-mod"
		env["npm_config_cache"] = CacheMount + "/npm"
	}
	if s.Profile.Effort != "" || s.Profile.Start().Follows() {
		env["AGENT_EFFORT"] = s.Profile.Effort
	}
	// Its memory's scope: its task's, over its agent's (ADR 0111).
	if s.Profile.Scope != "" {
		env["CMEM_SCOPE"] = s.Profile.Scope
	}
	// The harness needs the assignment for permission checks. A run's
	// usage records the original request separately.
	if s.Profile.Split != nil {
		env["TASK_TIER_ASKED"] = s.Profile.TierAsked
	}
	if asked := s.Profile.AssignedTier(); asked == modeltier.None {
		env["AGENT_TIER"] = ""
	} else if asked != "" {
		env["AGENT_TIER"] = asked
	}
	setEnv(c, env)
	return nil
}

func addLabels(obj map[string]any, labels map[string]any) {
	meta, _ := obj["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
		obj["metadata"] = meta
	}
	out := map[string]any{}
	if m, ok := meta["labels"].(map[string]any); ok {
		for k, v := range m {
			out[k] = v
		}
	}
	for k, v := range labels {
		out[k] = v
	}
	meta["labels"] = out
}

// setEnv sets variables of a container, in place of any of the same name.
func setEnv(c map[string]any, vars map[string]string) {
	var env []any
	for _, e := range asList(c["env"]) {
		if m, ok := e.(map[string]any); ok {
			if _, mine := vars[fmt.Sprint(m["name"])]; mine {
				continue
			}
		}
		env = append(env, e)
	}
	for _, k := range slices.Sorted(maps.Keys(vars)) {
		env = append(env, map[string]any{"name": k, "value": vars[k]})
	}
	c["env"] = env
}
