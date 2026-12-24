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
	"carman/internal/dispatch/message"
)

// What a session's supervisor reports (Report.Kind); each is appended as
// lifecycle.session.KIND.
const (
	KindLaunch     = "launch" // another harness process in a pod already up
	KindPod        = "pod"    // a pod for a wake has started; its reply is the wake's input
	KindTurn       = "turn"   // the harness runs a turn
	KindIdle       = "idle"   // the turn ended; the pod waits out its grace
	KindHeld       = "held"   // no harness; the pod stays for registered commands
	KindHot        = "hot"    // the pod ends; the volume stays
	KindRegistered = "command.registered"
	KindExited     = "command.exited"
	KindRefused    = "gate.refused" // the stop was blocked: something still ran
	KindEnded      = "gate.ended"   // at the second refusal, what ran was ended
	KindGateLeft   = "gate.left"    // at the second refusal at a person's terminal, the subagents that go on there
	KindFailed     = "failed"       // the supervisor could not go on
	// KindConversation: the harness chose its conversation's id, which is
	// kept (Codex: ADR 0148, decision 8).
	KindConversation = "conversation"
	// KindTaken asks, from a wake's pod that waits for the session's
	// volume, whether another pod has taken the session since the wake
	// was asked; recorded only when it has (lifecycle.session.wake.taken).
	KindTaken = "taken"
)

// Report is what a session's supervisor says.
type Report struct {
	Session string `json:"session"`
	Kind    string `json:"kind"`
	// Of pod: the wake's lifecycle (start, wake, compact), what the
	// harness and its set-up are (filled into the profile at the first
	// start), and the message the wake was started for.
	Lifecycle string   `json:"lifecycle,omitempty"`
	Harness   string   `json:"harness,omitempty"`
	Flags     []string `json:"flags,omitempty"`
	MCP       []string `json:"mcp,omitempty"`
	Message   string   `json:"message,omitempty"`
	// Of pod: the plugins (or their marketplaces) its set-up could not
	// install, which the session goes on without (ADR 0118).
	Missing []string `json:"missing,omitempty"`
	// Of pod: the tier whose release by the entry (permissionModeFor,
	// AGENT_MODE_RELEASED) gave the session's harness its bypass, where it
	// did (Codex, an entry in auto; ADR 0148, decisions 8 and 9): beside
	// the flag, why the session runs in bypass.
	ReleasedTier string `json:"released_tier,omitempty"`
	// Of command.registered and command.exited.
	Command *Command `json:"command,omitempty"`
	// Of gate.refused, gate.ended and gate.left: what ran, in words.
	What []string `json:"what,omitempty"`
	// Why, in words: of hot, failed, and the turn's messages; of idle
	// after a turn that failed, what it said.
	Reason string `json:"reason,omitempty"`
	// Of idle: the turn that ended failed (an error of the harness or the
	// model's API).
	Failed bool `json:"failed,omitempty"`
	// Of idle after a turn that failed, where the harness said how by a
	// code (Codex; ADR 0148, decision 8): Cut, it ended on an error of the
	// model's API; Limited, it was refused for the plan's usage limit,
	// which resets at Resets (zero where not said).
	Cut     bool      `json:"cut,omitempty"`
	Limited bool      `json:"limited,omitempty"`
	Resets  time.Time `json:"resets,omitzero"`
	// Of conversation: the id the harness chose for the conversation.
	Conversation string `json:"conversation,omitempty"`
	// Of pod, for a wake to compact: the try it was started for.
	Key string `json:"key,omitempty"`
	// Of turn: the messages it was given, and whether the conversation was
	// there to resume (else it began).
	Messages []string `json:"messages,omitempty"`
	Resume   bool     `json:"resume,omitempty"`
	// Of turn: it was told how the session was resumed (PodReply.Resumed).
	Resumed bool `json:"resumed,omitempty"`
	// Of turn: the scheduled routine it runs, as its session's first turn.
	Routine string `json:"routine,omitempty"`
	// Of idle, after a scheduled routine's run (the first turn of its
	// task's session): the task is finished so, done or failed, and
	// Result is what the run said (its report, or why it failed).
	Finish string `json:"finish,omitempty"`
	Result string `json:"result,omitempty"`
	// Of turn: it was told how long its start waited (PodReply.Waited).
	Waited bool `json:"waited,omitempty"`
	// Of idle: the tools the harness's permission mode refused in the
	// turn, by name (ADR 0117). A refusal does not fail the turn.
	Denials []string `json:"denials,omitempty"`
	// Of hot: what the session's volume holds as its pod ends (du of it),
	// in bytes; zero when it was not measured (ADR 0141).
	VolumeBytes int64 `json:"volume_bytes,omitempty"`
	// Of taken: the pod that holds the session's volume (as its lock
	// says), and when the wake this pod was started for was asked.
	Holder string    `json:"holder,omitempty"`
	Asked  time.Time `json:"asked,omitzero"`
}

// PodReply is what a pod is told at its start: the task, what to answer,
// the session's profile.
type PodReply struct {
	Session string  `json:"session"`
	Profile Profile `json:"profile"`
	// First is that the session has not had a pod before.
	First bool `json:"first"`
	// Task is the session's task, Children its children, as the manager
	// is shown them at each wake.
	Task     Task    `json:"task"`
	Children []Child `json:"children,omitempty"`
	// Conversation is the name of the owner's conversation the task is,
	// or is a child of, at any depth (ADR 0118); empty for any other.
	Conversation string `json:"conversation,omitempty"`
	// Answer are the messages the session was woken or started for that
	// its first turn answers, if it does not answer them itself.
	Answer []string `json:"answer,omitempty"`
	// Ended says why the session has ended (its task finished), when it
	// has: the pod ends, its turn over, and runs no other. Given in reply
	// to every report.
	Ended string `json:"ended,omitempty"`
	// Skip says why a wake to compact has nothing to do (the compaction
	// is no longer asked for): the pod ends with no turn.
	Skip string `json:"skip,omitempty"`
	// Resumed: the session was resumed for a follow-up; its first turn is told
	// how, and what an archive kept is put back first.
	Resumed *records.Resumed `json:"resumed,omitempty"`
	// Waited is what its next turn is told of how long its start waited.
	Waited string `json:"waited,omitempty"`
	// Taken, in reply to taken, says that another pod has the session,
	// taken since this pod's wake was asked: the wake is not needed (that
	// pod takes its message), and this pod ends well, with this note.
	Taken string `json:"taken,omitempty"`
	// HarnessConversation is the id its harness chose for its
	// conversation, as kept (Session.Conversation; Codex: ADR 0148,
	// decision 8): a turn resumes it where it is given.
	HarnessConversation string `json:"harness_conversation,omitempty"`
	// FirstPod is when the session's first pod started
	// (Session.FirstPod): a pod that recovers its conversation takes none
	// begun before.
	FirstPod time.Time `json:"first_pod,omitzero"`
}

// MaxCmd is how much of a command line goes on record, in its events and
// the session's record (record.json in an archive): a line may carry what
// should not be kept.
const MaxCmd = 200

// ClipCmd is a command line as it goes on record.
func ClipCmd(s string) string {
	if r := []rune(s); len(r) > MaxCmd {
		return string(r[:MaxCmd-3]) + "..."
	}
	return s
}

// Child is a child task, as its parent's session is shown it.
type Child struct {
	ID, Title, State, Agent string
	First                   string `json:",omitempty"` // its result's first line
	Settled                 string `json:",omitempty"`
}

// Report takes what a session's supervisor says, from a pod of the agent
// named, and records it. A session is reported on only from its agent's
// pods, and its pod's start only from a pod the runner made for it.
func (r *Runner) Report(ctx context.Context, agent, pod string, rep Report) (any, error) {
	s, err := r.session(ctx, rep.Session)
	if err != nil {
		return nil, err
	}
	if !r.Runs(s.Agent) {
		return nil, fmt.Errorf("%w: session %s", ErrNotRun, s.ID)
	}
	if agent != s.Agent {
		return nil, fmt.Errorf("%w: session %s is agent %s's, and this pod is agent %s's", ErrForbidden, s.ID, s.Agent, agent)
	}
	if rep.Kind == KindPod {
		return r.pod(ctx, pod, s, rep)
	}
	if rep.Kind == KindTaken {
		return r.taken(ctx, pod, s, rep)
	}
	// Every other report only from the pod that runs the session now: not
	// another session's, nor one of its own that a later pod replaced.
	if err := r.ours(ctx, pod, s.ID); err != nil {
		return nil, err
	}
	if s.Pod != "" && s.Pod != pod {
		return nil, fmt.Errorf("%w: pod %s no longer runs session %s (%s does)", ErrForbidden, pod, s.ID, s.Pod)
	}
	detail := map[string]any{"pod": pod}
	var change func(*Session) error
	now := r.now()
	switch rep.Kind {
	case KindLaunch:
		change = func(x *Session) error {
			if x.Pod != pod || !x.Ended.IsZero() {
				return fmt.Errorf("%w: session no longer in pod %s", ErrForbidden, pod)
			}
			r.refresh(x, detail)
			return nil
		}
	case KindTurn:
		detail["messages"], detail["resume"] = rep.Messages, rep.Resume
		if rep.Resumed {
			detail["resumed"] = true
		}
		if rep.Routine != "" {
			detail["routine"] = rep.Routine
		}
		if rep.Waited {
			detail["waited"] = true
		}
		change = func(x *Session) error {
			x.Tier, x.Activity = records.TierPod, records.Turn
			if rep.Resumed {
				x.Resumed = nil
			}
			if rep.Waited {
				x.Waited = ""
			}
			// At a limit, its wrap-up turn's start: its cut is reckoned
			// from here.
			records.TurnStarted(x, now)
			// The messages it was woken or started for are given to this
			// turn, which answers them: they are no longer waited on.
			x.Wakes = slices.DeleteFunc(x.Wakes, func(w Wake) bool { return w.Kind == "message" && slices.Contains(rep.Messages, w.Ref) })
			return nil
		}
	case KindIdle:
		if rep.Finish != "" && rep.Finish != records.Done && rep.Finish != records.Failed {
			return nil, fmt.Errorf("%w: a routine's run finishes its task done or failed; got %q", dispatch.ErrInvalid, rep.Finish)
		}
		if rep.Finish != "" {
			detail["finish"] = rep.Finish
		}
		if rep.Failed {
			detail["failed"], detail["reason"] = true, clip(rep.Reason, 300)
			if rep.Cut {
				detail["cut"] = true
			}
			if rep.Limited {
				detail["limited"] = true
				if !rep.Resets.IsZero() {
					detail["resets"] = rep.Resets.UTC()
				}
			}
		}
		if n := len(rep.Denials); n > 0 {
			// At most twenty, each name clipped, and how many there were.
			names := make([]string, 0, min(n, 20))
			for _, d := range rep.Denials[:min(n, 20)] {
				names = append(names, clip(d, 80))
			}
			detail["denials"] = names
			if n > 20 {
				detail["denials_all"] = n
			}
		}
		change = func(x *Session) error {
			x.Tier, x.Activity = records.TierPod, records.Idle
			if rep.Failed {
				// Woken again by Revive, a few times, then escalated; not a
				// turn the dispatcher cut at a limit, nor one of a session
				// that has ended (its pod stopped after its task finished
				// or it handed over).
				// Nor one of a follow-up: its task is finished, and the
				// follow-up ends failed when its pod goes.
				if x.Cut == "" && x.Ended.IsZero() && !records.NoteFollowUpFailure(x, clip(rep.Reason, 300)) {
					x.TurnFailed, x.TurnError, x.TurnPod = now, clip(rep.Reason, 300), pod
					x.TurnLimited, x.TurnResets, x.TurnCut = rep.Limited, rep.Resets, rep.Cut
					// Cuts in a row, the provider's alone (the fallback by
					// rule's count, slice C8): any other failure starts it
					// again.
					if rep.Cut && !rep.Limited && providerCut(x.TurnError) {
						x.TurnCuts++
					} else {
						x.TurnCuts = 0
					}
				}
			} else {
				x.TurnFailed, x.TurnError, x.Retries, x.TurnPod = time.Time{}, "", 0, ""
				x.TurnLimited, x.TurnResets, x.TurnCut, x.TurnCuts = false, time.Time{}, false, 0
			}
			return nil
		}
	case KindHeld:
		change = func(x *Session) error { x.Tier, x.Activity = records.TierHeld, records.NoHarn; return nil }
	case KindAttached:
		// A person's terminal has the session open in its pod: not
		// suspended while it does (ADR 0104).
		detail["by"] = rep.Reason
		change = func(x *Session) error {
			x.Tier, x.Activity = records.TierPod, records.Idle
			// Whose terminal it is: who asked the dispatcher to go to it,
			// lately; the pod's own word says only that one opened.
			at := records.Attaching(x, pod, now)
			detail["asked_by"], detail["keys"] = at.By, at.Keys
			records.Attach(x, at)
			x.Visited = now
			return nil
		}
	case KindLeft:
		detail["reason"] = clip(rep.Reason, 300)
		change = func(x *Session) error { x.Attached, x.Activity, x.Visited = nil, records.Idle, now; return nil }
	case KindHot:
		detail["reason"] = rep.Reason
		if rep.VolumeBytes > 0 {
			detail["volume_bytes"] = rep.VolumeBytes
		}
		change = func(x *Session) error {
			if x.Tier == records.TierPod || x.Tier == records.TierHeld {
				x.Tier = offPod(*x)
			}
			x.Activity, x.Pod, x.Attached, x.Yield = records.NoHarn, "", nil, nil
			// The volume's size as the pod leaves it, for the tiers'
			// notice of a copy that cannot leave and the tasks' list.
			if rep.VolumeBytes > 0 {
				x.VolumeBytes, x.VolumeMeasured = rep.VolumeBytes, now
			}
			return nil
		}
	case KindRegistered, KindExited:
		if rep.Command == nil || rep.Command.ID == "" {
			return nil, fmt.Errorf("%w: %s says which command", dispatch.ErrInvalid, rep.Kind)
		}
		cmd := *rep.Command
		cmd.Cmd = ClipCmd(cmd.Cmd)
		detail["command"] = cmd
		change = func(x *Session) error {
			i := slices.IndexFunc(x.Commands, func(c Command) bool { return c.ID == cmd.ID })
			if i < 0 {
				x.Commands = append(x.Commands, cmd)
			} else {
				x.Commands[i] = cmd
			}
			// What a session keeps on record of its commands: those that
			// run, and the last twenty that ended.
			x.Commands = trimCommands(x.Commands, 20)
			return nil
		}
	case KindRefused, KindEnded, KindGateLeft:
		what := make([]string, len(rep.What))
		for i, w := range rep.What {
			what[i] = ClipCmd(w)
		}
		detail["what"] = what
	case KindConversation:
		id := strings.TrimSpace(rep.Conversation)
		if id == "" || len(id) > 200 || strings.ContainsAny(id, "/\\ \t\n") {
			return nil, fmt.Errorf("%w: a conversation's id is a word of at most 200 characters; got %q", dispatch.ErrInvalid, clip(id, 80))
		}
		if s.Conversation == id {
			// Said again (a report tried again, a pod that found it
			// again): already kept, nothing recorded.
			return map[string]string{"session": s.ID, "kind": rep.Kind}, nil
		}
		if s.Conversation != "" {
			return nil, fmt.Errorf("%w: session %s's conversation is %s; a session has one conversation (a hand-over makes another session)", dispatch.ErrInvalid, s.ID, s.Conversation)
		}
		detail["conversation"] = id
		change = func(x *Session) error {
			if x.Conversation != "" && x.Conversation != id {
				return fmt.Errorf("%w: session %s's conversation is %s", dispatch.ErrInvalid, x.ID, x.Conversation)
			}
			x.Conversation = id
			return nil
		}
	case KindFailed:
		detail["reason"] = rep.Reason
		if s.Profile.Harness != "" && s.Cut == "" && s.Ended.IsZero() {
			// A session that had begun: its wake failed as a turn would.
			change = func(x *Session) error {
				if x.Cut == "" && x.Ended.IsZero() && !records.NoteFollowUpFailure(x, clip("its pod failed: "+rep.Reason, 300)) {
					x.TurnFailed, x.TurnError, x.TurnPod = now, clip("its pod failed: "+rep.Reason, 300), pod
					x.TurnCut, x.TurnCuts = false, 0
					// Not the plan's limit (a mark of an earlier turn's goes).
					x.TurnLimited, x.TurnResets = false, time.Time{}
				}
				return nil
			}
		}
	default:
		return nil, fmt.Errorf("%w: a supervisor says pod, launch, turn, idle, held, attached, left, hot, command.registered, command.exited, gate.refused, gate.ended, gate.left, conversation or failed; got %q", dispatch.ErrInvalid, rep.Kind)
	}
	ss, err := r.Records.SessionEvent(ctx, s.ID, rep.Kind, detail, change)
	if err == nil && rep.Kind == KindLaunch {
		return PodReply{Session: ss.ID, Profile: ss.Profile}, nil
	}
	if err == nil && rep.Kind == KindIdle && rep.Finish != "" {
		// The routine's run has ended: its task is finished as its own
		// session would finish it, and the session ends with it.
		if _, err = r.Records.FinishOwn(ctx, s.ID, rep.Finish, RoutineResult(rep.Result)); err == nil {
			ss, _, err = r.Records.Session(ctx, s.ID)
		}
	}
	if err == nil && rep.Kind == KindHot && ss.FollowUp != nil && ss.Pod == "" {
		// Its pod has gone: the follow-up it answered ends.
		// Not ended: the report fails, and is made again.
		if _, err := r.Records.EndFollowUp(ctx, s.ID, ""); err != nil {
			return nil, err
		}
		ss, _, _ = r.Records.Session(ctx, s.ID)
	}
	reply := map[string]string{"session": s.ID, "kind": rep.Kind}
	if err == nil && !ss.Ended.IsZero() {
		reply["ended"] = ss.EndReason
	}
	return reply, err
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

// offPod is a session's tier once its pod has gone: hot, or passed for
// one whose volume went to the session that took its task over.
func offPod(x Session) string {
	if x.PassedTo != "" {
		return records.TierPassed
	}
	return records.TierHot
}

// Compacted counts a compaction of a session's conversation, as its
// harness's PostCompact hook says it from the pod that runs the session.
func (r *Runner) Compacted(ctx context.Context, agent, pod, session, trigger string) error {
	s, err := r.session(ctx, session)
	if err != nil {
		return err
	}
	if !r.Runs(s.Agent) {
		return fmt.Errorf("%w: session %s", ErrNotRun, s.ID)
	}
	if agent != s.Agent {
		return fmt.Errorf("%w: session %s is agent %s's", ErrForbidden, s.ID, s.Agent)
	}
	if err := r.ours(ctx, pod, s.ID); err != nil {
		return err
	}
	if s.Pod != "" && s.Pod != pod {
		return fmt.Errorf("%w: pod %s no longer runs session %s", ErrForbidden, pod, s.ID)
	}
	_, err = r.Records.Compacted(ctx, s.ID, trigger)
	return err
}

func trimCommands(cs []Command, keep int) []Command {
	var running, ended []Command
	for _, c := range cs {
		if c.Exited == nil {
			running = append(running, c)
		} else {
			ended = append(ended, c)
		}
	}
	if len(ended) > keep {
		ended = ended[len(ended)-keep:]
	}
	return append(ended, running...)
}

// pod records a wake's pod: its harness's version, flags, MCP servers and
// image digest, which are the agent's current ones at each wake. The
// profile keeps what the first start said, for the record.
func (r *Runner) pod(ctx context.Context, pod string, s Session, rep Report) (any, error) {
	if err := r.ours(ctx, pod, s.ID); err != nil {
		return nil, err
	}
	digest := ""
	if pod != "" {
		digest = r.imageID(ctx, pod)
	}
	first := s.Profile.Harness == ""
	wake := rep.Lifecycle
	if wake == "" {
		wake = Woken
	}
	now := r.now()
	missing := make([]string, 0, min(len(rep.Missing), 20))
	for _, m := range rep.Missing[:min(len(rep.Missing), 20)] {
		missing = append(missing, clip(m, 120))
	}
	detail := map[string]any{"pod": pod, "lifecycle": wake, "harness": rep.Harness, "flags": rep.Flags, "mcp": rep.MCP, "message": rep.Message, "image": digest}
	if len(missing) > 0 {
		detail["missing"] = missing
	}
	// A release is of the session's own tier, the only one its pod runs:
	// another is no word of its, and not kept.
	released := ""
	if rep.ReleasedTier != "" && rep.ReleasedTier == s.Profile.AssignedTier() {
		released = rep.ReleasedTier
		detail["released_tier"] = released
	}
	ss, err := r.Records.SessionEvent(ctx, s.ID, KindPod, detail,
		func(x *Session) error {
			r.refresh(x, detail)
			x.Tier, x.Activity, x.Pod, x.PodKind = records.TierPod, records.NoHarn, pod, wake
			x.Attached, x.Yield = nil, nil
			// What this pod's set-up could not install; the pod before's
			// no longer holds.
			x.Missing = nil
			if len(missing) > 0 {
				x.Missing = missing
			}
			// Each pod's word on why it runs in bypass.
			x.ReleasedTier = released
			if first && x.FirstPod.IsZero() {
				x.FirstPod = now
			}
			if wake == Attach {
				// The wake a person asked for has come.
				x.Wakes = slices.DeleteFunc(x.Wakes, func(w Wake) bool { return w.Kind == Attach })
			}
			// What the session began on, for the record; each pod's is
			// in its event.
			if x.Profile.Harness == "" {
				x.Profile.Harness = rep.Harness
				x.Profile.Flags = rep.Flags
				x.Profile.MCP = rep.MCP
			}
			if x.Profile.ImageDigest == "" {
				x.Profile.ImageDigest = digest
			}
			// A wake only to compact does not count as one for work: the
			// session's going cold is reckoned from the last that did.
			if wake != Compact {
				x.LastWake = now
				x.LastWakeKind = map[string]string{Start: "start", Attach: "attach"}[wake]
				if x.LastWakeKind == "" {
					x.LastWakeKind = "message"
				}
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	reply := PodReply{Session: ss.ID, Profile: ss.Profile, First: first, HarnessConversation: ss.Conversation, FirstPod: ss.FirstPod}
	if t, ok, err := r.Records.Task(ctx, ss.Task); err == nil && ok {
		reply.Task = t
		reply.Conversation = r.conversationOf(ctx, t)
		if kids, err := r.Records.Children(ctx, t.ID); err == nil {
			for _, k := range kids {
				c := Child{ID: k.ID, Title: k.Title, State: k.State, Agent: k.Agent, Settled: k.Settled}
				if k.Result != nil {
					c.First = k.Result.First
				}
				reply.Children = append(reply.Children, c)
			}
		}
	}
	for _, w := range ss.Wakes {
		if w.Kind == "message" && w.Ref != "" {
			reply.Answer = append(reply.Answer, w.Ref)
		}
	}
	if !ss.Ended.IsZero() {
		reply.Ended = ss.EndReason
	}
	if wake != Compact {
		reply.Resumed = ss.Resumed
		reply.Waited = ss.Waited
	}
	if wake == Compact && (ss.Tiering == nil || ss.Tiering.Op != Compact || (rep.Key != "" && ss.Tiering.Ref != rep.Key)) {
		reply.Skip = "the compaction it was started for is no longer asked for (done, failed, or another try)"
	}
	return reply, nil
}

// conversationOf is the name of the owner's conversation a task is, or is
// under at any depth; "" for any other.
func (r *Runner) conversationOf(ctx context.Context, t Task) string {
	for range records.MaxDepth + 1 {
		if t.Conversation() {
			return t.Name
		}
		if t.Parent == "" {
			return ""
		}
		p, ok, err := r.Records.Task(ctx, t.Parent)
		if err != nil || !ok {
			return ""
		}
		t = p
	}
	return ""
}

// ErrForbidden is a report from a pod that is not the session's.
var ErrForbidden = errors.New("not this pod's session")

// ours says whether a pod is one the runner made for the session: it bears
// the session's label.
func (r *Runner) ours(ctx context.Context, pod, session string) error {
	if r.Kube == nil {
		return nil
	}
	var p struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
	}
	if err := r.Kube.Do(ctx, http.MethodGet, r.Kube.Path("pods")+"/"+pod, nil, &p); err != nil {
		return fmt.Errorf("pod %s: %w", pod, err)
	}
	if p.Metadata.Labels[LabelSession] != kube.LabelValue(session) || p.Metadata.Labels[LabelLifecycle] != "session" {
		return fmt.Errorf("%w: pod %s was not made for session %s", ErrForbidden, pod, session)
	}
	return nil
}

// Claim says whether a pod may act as a session (the tasks API,
// messaging): a pod made for a session acts as that session only, and a
// session of these records only from a pod made for it. uid, when given,
// must be the pod's, and keeps its labels, which do not change.
func (r *Runner) Claim(ctx context.Context, pod, uid, session string) error {
	if r.Kube == nil {
		return nil
	}
	labels, err := r.labels(ctx, pod, uid)
	if err != nil {
		return err
	}
	if labels[LabelLifecycle] == "session" {
		if labels[LabelSession] != session {
			return fmt.Errorf("%w: pod %s was made for session %s, and acts as no other", ErrForbidden, pod, labels[LabelSession])
		}
		return nil
	}
	if _, ok, err := r.Records.Session(ctx, session); err != nil || ok {
		if err == nil {
			err = fmt.Errorf("%w: session %s is acted as only from a pod made for it, and pod %s was not", ErrForbidden, session, pod)
		}
		return err
	}
	return nil
}

func (r *Runner) labels(ctx context.Context, pod, uid string) (map[string]string, error) {
	r.claimsMu.Lock()
	l, ok := r.claims[uid]
	r.claimsMu.Unlock()
	if ok && uid != "" {
		return l, nil
	}
	var p struct {
		Metadata struct {
			UID    string            `json:"uid"`
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
	}
	if err := r.Kube.Do(ctx, http.MethodGet, r.Kube.Path("pods")+"/"+pod, nil, &p); err != nil {
		return nil, fmt.Errorf("pod %s: %w", pod, err)
	}
	if uid == "" {
		return p.Metadata.Labels, nil
	}
	if p.Metadata.UID != uid {
		return nil, fmt.Errorf("%w: pod %s is not the one the caller's token is of", ErrForbidden, pod)
	}
	r.claimsMu.Lock()
	if r.claims == nil || len(r.claims) >= 1024 {
		r.claims = map[string]map[string]string{}
	}
	r.claims[uid] = p.Metadata.Labels
	r.claimsMu.Unlock()
	return p.Metadata.Labels, nil
}

// imageID is the digest of the image a pod's first container runs, as the
// cluster says it; "" when it does not yet.
func (r *Runner) imageID(ctx context.Context, pod string) string {
	if r.Kube == nil {
		return ""
	}
	var p struct {
		Status struct {
			ContainerStatuses []struct {
				ImageID string `json:"imageID"`
			} `json:"containerStatuses"`
		} `json:"status"`
	}
	if err := r.Kube.Do(ctx, http.MethodGet, r.Kube.Path("pods")+"/"+pod, nil, &p); err != nil {
		return ""
	}
	for _, c := range p.Status.ContainerStatuses {
		if c.ImageID != "" {
			return strings.TrimPrefix(c.ImageID, "docker-pullable://")
		}
	}
	return ""
}

// Reconcile puts on record as hot a session the record says has a pod
// whose pod is gone without saying so (ended from outside, the node lost):
// none of its pods is pending or running, its record has not changed for
// a minute, and it is not one that never started whose start the
// dispatcher still has (review N4); one that was in a turn has that turn
// on record as failed, for Revive. It ends the pods of a session that ended more than StopAfter
// ago and still has one (its own task finished in a turn that went on, or
// a Stop that did not go through, as at a cut), HandoverStopAfter for one
// that handed its task over, however recently its record changed (the
// meter's records change a spending one each minute). It gives how many
// it changed.
func (r *Runner) Reconcile(ctx context.Context, sessions []Session) (int, error) {
	if r.Kube == nil {
		return 0, nil
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Status struct {
				Phase string `json:"phase"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := r.Kube.Do(ctx, http.MethodGet, r.Kube.List("pods", LabelLifecycle+"=session"), nil, &list); err != nil {
		return 0, err
	}
	alive := map[string]bool{}
	for _, p := range list.Items {
		if p.Status.Phase == "Pending" || p.Status.Phase == "Running" || p.Status.Phase == "" {
			alive[p.Metadata.Labels[LabelSession]] = true
		}
	}
	n := 0
	now := r.now()
	var untold []error
	for _, s := range sessions {
		if s.Tier != records.TierPod && s.Tier != records.TierHeld {
			continue
		}
		if alive[kube.LabelValue(s.ID)] {
			r.goneDone(s.ID)
			if !s.Ended.IsZero() && now.Sub(s.Ended) >= r.stopAfter(ctx, s) {
				if err := r.Stop(ctx, s.ID); err != nil {
					return n, err
				}
				n++
			}
			continue
		}
		// A pod not listed yet, or just gone with its last report on the way.
		if now.Sub(s.Changed) < time.Minute {
			continue
		}
		// A session that never started, its start waiting in the pool, has
		// no pod yet and keeps its place under sessions.maxLive.
		if s.Profile.Harness == "" {
			if st, err := r.startState(ctx, s); err != nil {
				return n, err
			} else if st == string(dispatch.Pending) || st == string(dispatch.Running) || st == string(dispatch.Waiting) {
				continue
			}
		}
		// Why the pod went, from its Job's end (ADR 0140): waited
		// for a little, as the Job ends just after its pod; the kills for
		// memory counted over the task.
		end, known, settled, err := r.podEnd(ctx, s.ID, s.Pod)
		if err != nil {
			untold = append(untold, fmt.Errorf("session %s: how its pod %s ended was not read: %w", s.ID, s.Pod, err))
		} else if !settled && s.Pod != "" && r.JobEnds != nil && now.Sub(r.foundGone(s.ID, s.Pod, now)) < PodEndWait {
			continue
		}
		if known {
			if end, _, err = r.counted(ctx, s.Task, end); err != nil {
				untold = append(untold, fmt.Errorf("session %s: its task's kills for memory were not counted: %w", s.ID, err))
			}
		}
		// The commands it registered that ran ended with the pod, and no
		// exit of theirs will wake it: the session is told which (ADR
		// 0136), and why its pod went, and then they are on record as
		// ended. Told first, so that a message that could not be sent is
		// tried again at the next pass, the pod not yet on record as gone.
		// One told at an earlier pass whose record did not take it is not
		// told again. Not at the kill for memory that escalates its task:
		// it is not woken (below).
		if ran := r.endedWithPod(ctx, s); len(ran) > 0 && !r.toldOf(s.ID, ran) && !escalates(end) {
			note := message.EndedNote("your pod ended without saying so (found gone at "+message.NoteTime(now)+
				"); this message wakes you in a new one, on your conversation", ran)
			if words := PodEndWords(s.Task, end); words != "" {
				note += " " + words
			}
			if err := r.Tell(ctx, message.SessionAddress(s.ID), note); err != nil {
				untold = append(untold, fmt.Errorf("session %s was not told the commands that ended with its pod (tried again): %w", s.ID, err))
				continue
			}
			r.told(s.ID, ran)
		}
		hot := map[string]any{"reason": "its pod ended without saying so", "activity": s.Activity}
		if known {
			hot["end"] = end
		}
		_, err = r.Records.SessionEvent(ctx, s.ID, KindHot, hot, func(x *Session) error {
			if x.Tier == records.TierPod || x.Tier == records.TierHeld {
				if x.Activity == records.Turn && x.Ended.IsZero() && x.Cut == "" && !records.NoteFollowUpFailure(x, "its pod ended during the turn") {
					x.TurnFailed, x.TurnError, x.TurnPod = now, "its pod ended during the turn", x.Pod
					x.TurnCut, x.TurnCuts = false, 0
					// Not the plan's limit (a mark of an earlier turn's goes).
					x.TurnLimited, x.TurnResets = false, time.Time{}
				} else if known && escalates(end) && x.Ended.IsZero() && x.Cut == "" && x.FollowUp == nil {
					// Its task's third kill for memory between turns: on
					// record as a failed turn, so that Revive escalates the
					// task with the facts instead of the note waking it,
					// and wakes it, told, when the owner sets it open.
					x.TurnFailed, x.TurnError, x.TurnPod = now, "its pod was killed for memory between turns", x.Pod
					x.TurnCut, x.TurnCuts = false, 0
					// Not the plan's limit (a mark of an earlier turn's goes).
					x.TurnLimited, x.TurnResets = false, time.Time{}
				} else if !x.TurnFailed.IsZero() && x.Ended.IsZero() && x.Cut == "" && x.Pod != "" {
					// A failed turn's wake whose pod went before a turn
					// began in it: the failed turn's pod is now this one,
					// so that Revive tells of its end, and escalates at
					// its task's third kill (review of ADR 0140, 2).
					x.TurnPod = x.Pod
				}
				if known {
					records.AddPodEnd(x, end)
				}
				x.Tier, x.Activity, x.Pod = offPod(*x), records.NoHarn, ""
				for i, c := range x.Commands {
					if c.Exited == nil {
						x.Commands[i].Exited = &now
					}
				}
			}
			x.Attached, x.Yield = nil, nil // nobody is at a pod that is gone
			return nil
		})
		if err != nil {
			return n, err
		}
		r.told(s.ID, nil)
		r.goneDone(s.ID)
		if _, err := r.Records.EndFollowUp(ctx, s.ID, ""); err != nil {
			return n, err
		}
		n++
	}
	return n, errors.Join(untold...)
}

// foundGone is when the reconciler first found the session's pod gone
// (this process), for the wait for its Job's end.
func (r *Runner) foundGone(session, pod string, now time.Time) time.Time {
	r.toldMu.Lock()
	defer r.toldMu.Unlock()
	if r.gone == nil {
		r.gone = map[string]goneAt{}
	}
	g, ok := r.gone[session]
	if !ok || g.pod != pod {
		g = goneAt{pod: pod, at: now}
		r.gone[session] = g
	}
	return g.at
}

// goneDone forgets when a session's pod was found gone, once on record.
func (r *Runner) goneDone(session string) {
	r.toldMu.Lock()
	defer r.toldMu.Unlock()
	delete(r.gone, session)
}

type goneAt struct {
	pod string
	at  time.Time
}

// toldOf says whether Reconcile told a session of these commands ended
// with its pod, at a pass whose record of it did not go through.
func (r *Runner) toldOf(session string, ran []message.RanCommand) bool {
	r.toldMu.Lock()
	defer r.toldMu.Unlock()
	k, ok := r.toldEnded[session]
	return ok && k == ranKey(ran)
}

// told remembers that a session was told of these commands (none: its
// record took it, and nothing is remembered).
func (r *Runner) told(session string, ran []message.RanCommand) {
	r.toldMu.Lock()
	defer r.toldMu.Unlock()
	if ran == nil {
		delete(r.toldEnded, session)
		return
	}
	if r.toldEnded == nil {
		r.toldEnded = map[string]string{}
	}
	r.toldEnded[session] = ranKey(ran)
}

func ranKey(ran []message.RanCommand) string {
	var b strings.Builder
	for _, c := range ran {
		fmt.Fprintf(&b, "%s\x00%s\n", c.Started.UTC().Format(time.RFC3339Nano), c.Cmd)
	}
	return b.String()
}

// endedWithPod are the registered commands of a session whose pod went
// without a word that ran when it went, to tell it of: none for one no
// longer on record in a pod (told at an earlier pass), one that
// has ended, a follow-up's (it ends with its pod: a message would resume
// it for another), or a scheduled routine's run (not taken up again in its
// conversation: Revive fails it).
func (r *Runner) endedWithPod(ctx context.Context, listed Session) []message.RanCommand {
	if r.Tell == nil {
		return nil
	}
	// As its record is now: the list may be from before an earlier pass.
	s, ok, err := r.Records.Session(ctx, listed.ID)
	if err != nil || !ok || (s.Tier != records.TierPod && s.Tier != records.TierHeld) || !s.Ended.IsZero() || s.FollowUp != nil {
		return nil
	}
	var ran []message.RanCommand
	for _, c := range s.Commands {
		if c.Exited == nil {
			ran = append(ran, message.RanCommand{Cmd: c.Cmd, Started: c.Started})
		}
	}
	if len(ran) == 0 {
		return nil
	}
	if t, ok, err := r.Records.Task(ctx, s.Task); err == nil && ok && t.Routine != "" {
		return nil
	}
	return ran
}

// stopAfter is how long an ended session may keep its pod: shorter for
// one that handed its task over, whose successor waits for the volume.
func (r *Runner) stopAfter(ctx context.Context, s Session) time.Duration {
	t, ok, err := r.Records.Task(ctx, s.Task)
	if err == nil && ok && len(t.Sessions) > 0 && t.Sessions[len(t.Sessions)-1] != s.ID {
		return HandoverStopAfter
	}
	return StopAfter
}

// refresh runs under the session lock, before its event is appended.
// Retried reports therefore cannot announce the same transition twice.
func (r *Runner) refresh(x *Session, detail map[string]any) {
	if note := r.Records.RefreshProfile(&x.Profile, r.ModelTiers); note != "" {
		detail["tier_change"] = x.Profile.Start().Words()
	}
}
