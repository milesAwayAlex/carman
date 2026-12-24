// Package records keeps the task and session records of the session
// lifecycle (ADR 0099): what a task is, who made it and
// on whose behalf, its state and children, and of each of its sessions
// the tier, the activity, the start profile, the volume and what the
// meter last saw of it. The dispatcher's records are the source of truth;
// what a session writes about itself is not used for them. Every change
// is one transaction that also appends its event (types lifecycle.*,
// which only the dispatcher writes).
package records

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/message"
	"carman/internal/modeltier"
)

// The states of a task. Done, failed and cancelled are finished.
const (
	Open      = "open"
	Waiting   = "waiting"
	Escalated = "escalated"
	Done      = "done"
	Failed    = "failed"
	Cancelled = "cancelled"
)

// Finished says whether a task's state is final.
func Finished(state string) bool { return state == Done || state == Failed || state == Cancelled }

// How a child task is settled with its parent.
const (
	Collected = "collected" // finished, and its parent took the result
	Dropped   = "cancelled" // cancelled by its parent, the owner or the reconciler
	Handed    = "handed"    // handed to the owner by name: it goes on as his
)

// The tiers of a session's storage.
const (
	TierPod     = "pod"     // a pod runs it
	TierHeld    = "held"    // a pod with no harness, for registered commands
	TierHot     = "hot"     // no pod; its volume stays
	TierCold    = "cold"    // its volume copied to the restic repository and deleted
	TierArchive = "archive" // the cold copy reduced to the transcript and the record
	// TierForgotten: its archive forgotten at its age (sessions.archiveDays);
	// nothing of it is kept but its record. It can still be resumed, in a
	// new conversation under its id.
	TierForgotten = "forgotten"
	// TierPassed: an ended session whose volume went on to the session
	// that took its task over, with its transcript on it.
	TierPassed = "passed"
)

// Activity of a session.
const (
	Turn   = "turn" // a turn runs
	Idle   = "idle"
	NoHarn = "none" // no harness
)

// MaxDepth is how deep the tree of tasks goes: a top-level task is at
// depth 1, its children at 2, theirs at 3, and those make none.
const MaxDepth = 3

// Event types. The prefix is reserved for the dispatcher.
const (
	Prefix       = "lifecycle."
	TaskCreated  = "lifecycle.task.created"
	TaskState    = "lifecycle.task.state"
	TaskProgress = "lifecycle.task.progress"
	TaskFinished = "lifecycle.task.finished"
	TaskSettled  = "lifecycle.task.settled"
	TaskSession  = "lifecycle.task.session" // a session was added to it
	TaskHandover = "lifecycle.task.handover"
	TaskExtended = "lifecycle.task.extended"
	TaskWarned   = "lifecycle.task.warned" // its session told a limit is near
	TaskAsked    = "lifecycle.task.asked"  // its session asked for more
	TaskDecision = "lifecycle.task.decision.escalated"
	// TaskBegan: a task whose time runs from its start (RunFor) began
	// it, its first session's pod being started; its deadline is set.
	TaskBegan = "lifecycle.task.began"
	// RoutineNotRun: a schedule's routine whose session the platform
	// held from starting (the disk, a full pool, the admission rule, an
	// account, room) until its time to start was over: it did not run,
	// which is not a failure (ADR 0159). Its data is
	// NotRun; its subject the routine's task.
	RoutineNotRun   = "lifecycle.routine.not-run"
	SessionStarted  = "lifecycle.session.started"
	SessionPrefix   = "lifecycle.session."
	SessionObserved = "lifecycle.session.observed" // what the meter saw, as projected
)

var (
	ErrForbidden = errors.New("not allowed")
	ErrInvalid   = dispatch.ErrInvalid
	ErrNotFound  = dispatch.ErrNotFound
	// ErrNoRoom: the agent has as many sessions with a pod as it may.
	ErrNoRoom = errors.New("no room")
)

// WaitsRoom begins what a task waits on while its first session waits for
// room (sessions.maxLive); StartHeld starts it when there is.
const WaitsRoom = "waiting for room: "

// WaitsMore begins what a child task waits on while it is held at a limit
// that its parent's session may lift (its own budget or deadline, or the
// cap of hand-overs): not the owner's to answer, so not escalated.
const WaitsMore = "waiting for its parent: "

// Task is a piece of work given to a session, and its record.
type Task struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Brief string `json:"brief,omitempty"`
	// Done is the criterion by which it is done.
	Done string `json:"done,omitempty"`
	// Creator is who created it, by the token: owner, place/NAME, or
	// agent/NAME with the session it named (CreatorSession). OnBehalf is
	// whom it was created for: the owner for a top-level task an agent
	// made, the parent task's creator chain otherwise ("task/ID").
	Creator        string `json:"creator"`
	CreatorSession string `json:"creator_session,omitempty"`
	OnBehalf       string `json:"on_behalf,omitempty"`
	// Message is the message the dispatcher made it of, which its first
	// session answers.
	Message string `json:"message,omitempty"`
	// AddedBy is the agent (agent/NAME) that added the queue's item it was
	// made of, on the owner's behalf, and AddedSession its session: the
	// giver, apart from its creator, the owner (ADR 0117).
	AddedBy      string `json:"added_by,omitempty"`
	AddedSession string `json:"added_session,omitempty"`
	// Request is whose words it traces to, and how the dispatcher knows
	// it, as it was made (ADR 0127): from the caller's token
	// and what began the turn of the session that made it, never from
	// its brief. Nil for a task made before it was recorded.
	Request *message.Request `json:"request,omitempty"`
	// Routine is the routine a schedule's tick made it to run (its
	// brief is the routine's name, its first turn the routine run as
	// cmem routine runs it, and its session's pod finishes it when that
	// ends); Scheduled the dispatcher's task of that tick. Empty for
	// every other task.
	Routine   string `json:"routine,omitempty"`
	Scheduled string `json:"scheduled,omitempty"`
	// RunFor is how long its run has from its first session's start: its
	// deadline is set then, not at its making, so that a wait of the
	// platform's before it starts (the disk, a full pool, the admission
	// rule, an account) is not counted against it (a schedule's routine:
	// ADR 0159). Zero for every other task; while it is not
	// begun its Deadline is zero.
	RunFor time.Duration `json:"run_for,omitempty"`
	Parent string        `json:"parent,omitempty"`
	Depth  int           `json:"depth"`
	// Agent is the manager profile: the agent whose sessions do it.
	Agent  string `json:"agent"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	// TierAsked is the tier it was made for, where its maker named one
	// (or it inherited its parent's, or is a decision child): Model and
	// Effort are then that tier's as it was (ADR 0106). Not the
	// storage tier of its sessions.
	TierAsked string           `json:"tier_asked,omitempty"`
	Follow    modeltier.Follow `json:"follow,omitzero"`
	// For a split, keep the request and initial choice across moves.
	TierAnswered string            `json:"tier_answered,omitempty"`
	Split        *modeltier.Choice `json:"split,omitempty"`
	Escalations  int               `json:"escalations,omitempty"`
	// HarnessName is the harness its sessions run on (ADR 0148, decision
	// 1): its tier's (claude, codex), the first harness for a model named
	// directly; a child that inherits its parent's model, its parent's.
	// Empty where it names neither and runs on its agent's own, which its
	// sessions' profiles say, and on a task made before.
	HarnessName string `json:"harness_name,omitempty"`
	// Budget is in weighted tokens (ADR 0064), zero for none; a child's
	// is reserved out of its parent's at its creation and what it did not
	// spend goes back when it finishes. Deadline is zero for none.
	Budget   int64     `json:"budget,omitempty"`
	Deadline time.Time `json:"deadline,omitzero"`
	State    string    `json:"state"`
	// Waits is what it waits on, in words, while waiting or escalated.
	Waits    string   `json:"waits,omitempty"`
	Sessions []string `json:"sessions,omitempty"`
	Result   *Result  `json:"result,omitempty"`
	// Usage is what its own sessions used, weighted; a tree's is summed
	// on reading (View.TreeUsage).
	Usage    int64  `json:"usage,omitempty"`
	Progress string `json:"progress,omitempty"`
	// ProgressLines are its latest progress lines, oldest first, at most
	// ProgressKept: what a hand-over the platform makes carries (ADR
	// 0148, decision 12). A task from before has none.
	ProgressLines []ProgressLine `json:"progress_lines,omitempty"`
	// Settled is how a child was settled with its parent; empty while it
	// is not.
	Settled       string         `json:"settled,omitempty"`
	Interventions []Intervention `json:"interventions,omitempty"`
	// Handovers are what each of its sessions that ended before it was
	// finished left the next, oldest first.
	Handovers []Handover `json:"handovers,omitempty"`
	// HandoverBase is how many hand-overs it had when the owner last let
	// it go on; the cap (sessions.handover.max) counts those after.
	HandoverBase int `json:"handover_base,omitempty"`
	// DeadlineFrom is when its deadline was set (made, or extended): its
	// warning comes at WarnAt of the time from then.
	DeadlineFrom time.Time `json:"deadline_from,omitzero"`
	// Warned is the budget and deadline its session was warned near, so
	// that each is warned once; an extension warns again.
	Warned *Warned `json:"warned,omitempty"`
	// ChildLimit and HardLimit are what the owner or its parent's session
	// raised its children and its children on the strongest model to;
	// zero takes the installation's (sessions.maxChildren,
	// sessions.hardChildren).
	ChildLimit int `json:"child_limit,omitempty"`
	HardLimit  int `json:"hard_limit,omitempty"`
	// HeldBy is the task whose limit holds it after its hand-over (its
	// own, or an ancestor's; its own at the cap), while it is held.
	HeldBy string `json:"held_by,omitempty"`
	// RoomSince is when the session that takes it over after a hand-over
	// began waiting for room, while it waits: its place in its agent's
	// order of waits for room (ADR 0145). A first session's
	// wait begins at the task's making.
	RoomSince time.Time `json:"room_since,omitzero"`
	// Asked is when its session last asked for more (Ask), cleared when
	// it is given more: one ask an hour meanwhile.
	Asked time.Time `json:"asked,omitzero"`
	// Ask is its session's latest ask for more, by the message that
	// carried it, and how it was answered (ADR 0162); zero
	// where it asked none since asks were recorded.
	Ask TaskAsk `json:"ask,omitzero"`
	// Decision: a child on the strongest model made to decide what its
	// parent's session could not after gathering data; it decides, or
	// escalates to the owner, who is told.
	Decision bool `json:"decision,omitempty"`
	// HardRequest records an unsplit assignment's charge at the time it
	// was made. Nil on older records and where the split or inheritance
	// records the charge. A later model rename cannot refund a grant.
	HardRequest *bool `json:"hard_request,omitempty"`
	// InheritedHard keeps a split parent's grant charge when the
	// child takes its assignment without making a draw of its own.
	InheritedHard *bool `json:"inherited_hard,omitempty"`
	// HardGrant: a child on the strongest model made under its agent's
	// grant (hardChildren on its entry), past what its parent task may.
	HardGrant bool `json:"hard_grant,omitempty"`
	// RanStrong: the task counted against the hard limit and has since been
	// handed over or moved to a tier below it (ADR 0148, decision 12). The
	// counts of requests for the strongest model include it still: a move
	// down does not give a maker back what it spent.
	RanStrong bool `json:"ran_strong,omitempty"`
	// Follows is the finished task this one goes on from: new work asked
	// of a finished task is a new task linked to it (ADR 0101).
	Follows string `json:"follows,omitempty"`
	// FollowUps are the follow-ups its sessions answered after it
	// finished, oldest first: who asked, when, and what each used. The
	// task stays finished.
	FollowUps []FollowUp `json:"follow_ups,omitempty"`
	// Scope is the repository its sessions' memory is about (CMEM_SCOPE
	// in their pods), where it, its parent or the task it follows named
	// one; empty: its agent's, or none (ADR 0111).
	Scope string `json:"scope,omitempty"`
	// Name is an owner's conversation's name, which an attended agent's
	// top-level task made by Open has (ADR 0118): its sessions are known by
	// it (AGENT/NAME), not by the task's id. Empty for every other task.
	Name string `json:"name,omitempty"`
	// Dir is the working directory its sessions' harness runs in, where it
	// was given one (a conversation's --dir); empty: /session/work.
	Dir      string    `json:"dir,omitempty"`
	Created  time.Time `json:"created"`
	Changed  time.Time `json:"changed"`
	Finished time.Time `json:"finished,omitzero"`
}

// Begun says whether a task's run has begun: its first session's pod was
// started. A task whose time is not RunFor's has nothing to begin, and is
// taken as begun.
func (t Task) Begun() bool { return t.RunFor <= 0 || !t.Deadline.IsZero() }

// NotRun is what lifecycle.routine.not-run says: the tick and routine
// that did not run, until when it waited to start and by what (its
// schedule's start_by, the schedule's next run, or its own time where
// neither is known), why its session did not start and since when, and
// the routines of the tick that do not run after it.
type NotRun struct {
	Scheduled string    `json:"scheduled"`
	Routine   string    `json:"routine"`
	Agent     string    `json:"agent"`
	Session   string    `json:"session,omitempty"`
	Until     time.Time `json:"until"`
	By        string    `json:"by"`
	Why       string    `json:"why"`
	Since     time.Time `json:"since,omitzero"`
	Next      time.Time `json:"next,omitzero"`
	Rest      []string  `json:"rest,omitempty"`
}

// Conversation says the task is one of the owner's conversations with an
// attended agent (ADR 0118): opened by him at his terminal, closed by him.
func (t Task) Conversation() bool { return t.Name != "" }

// SessionName is what its sessions are called in messages: a
// conversation's name, else the task's id.
func (t Task) SessionName() string {
	if t.Name != "" {
		return t.Name
	}
	return t.ID
}

// Warned is what a task's session was warned near.
type Warned struct {
	Budget   int64     `json:"budget,omitempty"`
	Deadline time.Time `json:"deadline,omitzero"`
}

// Result is what a finished task gives back.
type Result struct {
	First  string   `json:"first"`
	Report string   `json:"report,omitempty"`
	Links  []string `json:"links,omitempty"`
}

// Intervention is an act on a task by someone other than its own
// sessions: the owner cancelling it, a parent handing it on.
type Intervention struct {
	At   time.Time `json:"at"`
	Who  string    `json:"who"`
	What string    `json:"what"`
}

// Session is a session of a task: beside what messaging keeps of it
// (message.Session), its place in the lifecycle.
type Session struct {
	ID    string `json:"id"`
	Agent string `json:"agent"`
	Task  string `json:"task"`
	// Seq is its place among its task's sessions, from 1.
	Seq      int     `json:"seq"`
	Tier     string  `json:"tier"`
	Activity string  `json:"activity"`
	Profile  Profile `json:"profile"`
	// Conversation is its harness's id for its conversation where the
	// harness chose it (Codex: ADR 0148, decision 8), kept as first seen
	// and never changed but in one case: a follow-up that resumes the
	// session from forgotten (nothing of its volume kept) clears it, and
	// the follow-up begins another. Empty where it is the session's own id
	// (the first harness's) or not yet known.
	Conversation string `json:"conversation,omitempty"`
	// FirstPod is when its first pod started: a conversation its harness
	// began is no older (a pod's recovery of one it did not keep looks
	// no further back, ADR 0148, decision 8).
	FirstPod time.Time `json:"first_pod,omitzero"`
	Volume   string    `json:"volume,omitempty"`
	// Pod is the pod that runs it now, as its runner last heard; empty
	// when none does. Only that pod reports on it.
	Pod string `json:"pod,omitempty"`
	// Missing are what its latest pod's set-up could not put in place,
	// which it went on without (ADR 0118): plugins (or their
	// marketplaces), and settings files of the harness's that did not load.
	Missing []string `json:"missing,omitempty"`
	// ReleasedTier is, where its latest pod's harness runs in bypass by
	// its entry's release of the session's tier (permissionModeFor,
	// on Codex for an entry in auto; ADR 0148, decision 9), that tier, as
	// the pod said at its start; empty where the mode is the entry's own.
	ReleasedTier string `json:"released_tier,omitempty"`
	// PodKind is what that pod was started for (start, a wake, attach,
	// compact), as it said.
	PodKind string `json:"pod_kind,omitempty"`
	// From the meter's records: when it last asked the model, how large
	// that prompt was (input, cache read and cache written, in tokens),
	// and what it used in all, weighted.
	LastRequest  time.Time `json:"last_request,omitzero"`
	PromptTokens int64     `json:"prompt_tokens,omitempty"`
	Usage        int64     `json:"usage,omitempty"`
	// ObservedSeq is the log's place of the latest meter record taken in,
	// so that none is counted twice.
	ObservedSeq int64 `json:"observed_seq,omitempty"`
	// LastWake is the last wake for work, and what woke it; a wake only
	// to compact does not move it.
	LastWake     time.Time `json:"last_wake,omitzero"`
	LastWakeKind string    `json:"last_wake_kind,omitempty"`
	// TurnFailed is when its last turn failed (an error of the harness or
	// the model, or its pod ended in the turn), TurnError why; zero once
	// a turn ends well. Retries are the wakes the runner made since, for
	// that or for a start that did not come, the last at RetriedAt.
	TurnFailed time.Time `json:"turn_failed,omitzero"`
	TurnError  string    `json:"turn_error,omitempty"`
	// TurnLimited: that turn was refused for the plan's usage limit, as
	// its harness said by a code (Codex's; ADR 0148, decision 8), and
	// TurnResets when the limit resets, zero where not said. The first
	// harness says it in words, read from TurnError (ADR 0067).
	TurnLimited bool      `json:"turn_limited,omitempty"`
	TurnResets  time.Time `json:"turn_resets,omitzero"`
	// TurnCut: that turn ended on an error of the model's API (not a
	// limit), as its harness said: Codex by a code, the first harness by
	// its result's words (ADR 0148, slice C8, whose rule moves a task
	// whose turns were cut as often as the runner wakes it again).
	TurnCut bool `json:"turn_cut,omitempty"`
	// TurnCuts: how many failed turns in a row were cut by the provider's
	// not answering (a server's error, overload, a connection or stream
	// cut; not a limit, a refusal of the platform's own or a request the
	// API found bad), the last this one; any other failure, and a good
	// turn, make it none (slice C8, review M2).
	TurnCuts  int       `json:"turn_cuts,omitempty"`
	Retries   int       `json:"retries,omitempty"`
	RetriedAt time.Time `json:"retried_at,omitzero"`
	// TurnPod is the pod its failed turn ran in, while TurnFailed is set:
	// the pod whose end (PodEnds) its wake tells of (ADR 0140).
	TurnPod string `json:"turn_pod,omitempty"`
	// PodEnds are how its pods that ended without a word of the
	// supervisor's (or with one in a turn) ended, as their Jobs' ends say,
	// the latest MaxPodEnds (ADR 0140).
	PodEnds []PodEnd `json:"pod_ends,omitempty"`
	// AskedToFinish is when the dispatcher asked it to finish its open
	// task, or say what it waits on, after a turn that ended well left
	// the task open and nothing came of it; IdleTold when the owner was
	// told it went on so (review M2). Each once while the task does not
	// change.
	AskedToFinish time.Time `json:"asked_to_finish,omitzero"`
	IdleTold      time.Time `json:"idle_told,omitzero"`
	// Visited is when a person last went into it or left it (ADR 0104).
	Visited time.Time `json:"visited,omitzero"`
	// Wakes are the conditions it waits on, as its runner set them.
	Wakes    []Wake    `json:"wakes,omitempty"`
	Commands []Command `json:"commands,omitempty"`
	Cold     *Copy     `json:"cold,omitempty"`
	Archive  *Copy     `json:"archive,omitempty"`
	// Tiering is a change of tier in flight, kept so that a restart of
	// the dispatcher carries it on; the tiers' own.
	Tiering *Tiering  `json:"tiering,omitempty"`
	Created time.Time `json:"created"`
	Changed time.Time `json:"changed"`
	// Ended is when it ended: with its task (the records end every
	// session of a task that finishes), or handed over to a new session
	// of the same task (its runner). Its tier stays, and goes on to cold
	// and archive.
	Ended     time.Time `json:"ended,omitzero"`
	EndReason string    `json:"end_reason,omitempty"`
	// Compactions are how many times its harness compacted the
	// conversation (its PostCompact hook), the platform's too.
	Compactions int `json:"compactions,omitempty"`
	// CompactedAt is when its harness last said it compacted.
	CompactedAt time.Time `json:"compacted_at,omitzero"`
	// HandoverAsked is the dispatcher's request that it hand its task
	// over, once one is made.
	HandoverAsked *HandoverAsk `json:"handover_asked,omitempty"`
	// PassedTo is the session its volume went to at a hand-over.
	PassedTo string `json:"passed_to,omitempty"`
	// VolumeFrom are the sessions whose volume it took over, earliest
	// first: their copies are forgotten with its own.
	VolumeFrom []string `json:"volume_from,omitempty"`
	// Cut is why the dispatcher stopped its pod in a turn (budget or
	// deadline): that turn is not failed, and is not taken up again.
	Cut string `json:"cut,omitempty"`
	// Resumed: it was resumed after its task finished, for a follow-up,
	// and its next pod tells it how at its first turn (and puts back what
	// an archive kept); nil once told.
	Resumed *Resumed `json:"resumed,omitempty"`
	// RoomSince is when a wake of it was first held for room
	// (sessions.maxLive); zero once it started.
	RoomSince time.Time `json:"room_since,omitzero"`
	// RoomTried is when its wake held for room was last tried, put on
	// the record every half minute or so: a held wake not tried for two
	// minutes keeps no place before later waits (ADR 0145);
	// zero once it started.
	RoomTried time.Time `json:"room_tried,omitzero"`
	// DiskSince is when its start or wake was first held for disk (a
	// node's free space under dispatcher.disk.admitBelow, ADR
	// 0141); zero once it started.
	DiskSince time.Time `json:"disk_since,omitzero"`
	// DiskWaited is how long its start or wake was held for disk, once
	// the hold let it go (DiskSince then cleared); what its next turn is
	// told, and zero once it started.
	DiskWaited time.Duration `json:"disk_waited,omitempty"`
	// VolumeBytes is what its volume held when its last pod ended (du of
	// it, as the pod said), VolumeMeasured when; zero when not known.
	VolumeBytes    int64     `json:"volume_bytes,omitempty"`
	VolumeMeasured time.Time `json:"volume_measured,omitzero"`
	// Waited is what its next turn is told of how long it waited to start
	// (for room, or for a place among the sessions' pods); empty once told.
	Waited string `json:"waited,omitempty"`
	// FollowUp is the follow-up it answers now, after its task finished;
	// nil when none. It ends when its pod goes, or at its budget, and goes
	// on its task's FollowUps.
	FollowUp *FollowUp `json:"follow_up,omitempty"`
	// Attached: a person's terminal has it open, its harness running
	// interactively in its pod (ADR 0104); nil when none
	// has. The pod is not suspended meanwhile.
	Attached *Attachment `json:"attached,omitempty"`
	// AttachAsked is the latest ask to go to it, by the owner or his
	// machine, as the dispatcher gave the pod to go to, not yet taken by
	// a terminal that pod opened.
	AttachAsked *Asked `json:"attach_asked,omitempty"`
	// Yield: its pod is asked to end if idle, for another's attach.
	Yield *Yield `json:"yield,omitempty"`
}

// The causes of a pod's end (PodEnd.Cause), as its Job's end says.
const (
	// EndMemory: its container reached its memory limit, and the kernel
	// killed it (OOMKilled).
	EndMemory = "memory"
	// EndEvicted: the kubelet took the pod off its node (the node ran
	// short), not for the pod's own limit.
	EndEvicted = "evicted"
	// EndDeadline: the pod's Job ran past its deadline.
	EndDeadline = "deadline"
)

// MaxPodEnds is how many pod ends a session keeps on record.
const MaxPodEnds = 10

// PodEnd is how one of a session's pods ended, as the dispatcher took it
// from the pod's Job's end and the build slots' log (ADR 0140).
type PodEnd struct {
	Pod string `json:"pod"`
	// At is when its Job ended.
	At time.Time `json:"at"`
	// Cause is EndMemory, EndEvicted or EndDeadline; empty when its Job's
	// end says none of them (a container that failed of itself).
	Cause string `json:"cause,omitempty"`
	// Limit is its container's memory limit ("8Gi").
	Limit string `json:"limit,omitempty"`
	// Reason is the cluster's words: the kubelet's for an eviction, the
	// Job's for a deadline.
	Reason string `json:"reason,omitempty"`
	// Heavy are the heavy commands it held build slots for (or waited
	// for one) when it ended, as their wrapper matched them.
	Heavy []Heavy `json:"heavy,omitempty"`
	// Nth, for a kill for memory, is which of its task's it was: 1 for
	// the first, counted over the task's sessions.
	Nth int `json:"nth,omitempty"`
	// Escalated: its task was escalated for it, not woken.
	Escalated bool `json:"escalated,omitempty"`
	// Job is the pod's Job, and Noted that the runner put the end of a pod
	// its Job's deadline ended on record (lifecycle.session.pod.deadline),
	// once.
	Job   string `json:"job,omitempty"`
	Noted bool   `json:"noted,omitempty"`
	// Untold is what the owner is still to be told of it: a turn it cut
	// that nothing takes up; cleared once he was.
	Untold string `json:"untold,omitempty"`
	// Telling is when a pass took the tell on record (the runner's
	// lease), until it is told.
	Telling time.Time `json:"telling,omitzero"`
}

// Heavy is a heavy command a pod held a build slot for (ADR 0133).
type Heavy struct {
	What  string    `json:"what"`
	Since time.Time `json:"since"`
	// Waiting: it had asked for a slot and not been given one yet.
	Waiting bool `json:"waiting,omitempty"`
}

// PodEndOf is the end on record of the session's pod, if one is.
func PodEndOf(s Session, pod string) (PodEnd, bool) {
	for i := len(s.PodEnds) - 1; i >= 0; i-- {
		if pod != "" && s.PodEnds[i].Pod == pod {
			return s.PodEnds[i], true
		}
	}
	return PodEnd{}, false
}

// AddPodEnd puts a pod's end on the session's record, in place of one of
// the same pod, keeping the latest MaxPodEnds.
func AddPodEnd(s *Session, e PodEnd) {
	// One on record already keeps its place among the kills and its
	// escalation: the same end read again is not a new kill.
	for _, x := range s.PodEnds {
		if x.Pod == e.Pod {
			// Noted once, whatever the end read later says.
			e.Noted, e.Job, e.Untold = e.Noted || x.Noted, cmp.Or(e.Job, x.Job), cmp.Or(e.Untold, x.Untold)
			if e.Telling.IsZero() {
				e.Telling = x.Telling
			}
		}
		if x.Pod == e.Pod && x.Cause == e.Cause {
			e.Escalated = e.Escalated || x.Escalated
			if x.Nth > 0 {
				e.Nth = x.Nth
			}
		}
	}
	s.PodEnds = slices.DeleteFunc(s.PodEnds, func(x PodEnd) bool { return x.Pod == e.Pod })
	s.PodEnds = append(s.PodEnds, e)
	if n := len(s.PodEnds); n > MaxPodEnds {
		s.PodEnds = s.PodEnds[n-MaxPodEnds:]
	}
}

// Attachment is a person's terminal at a session: the pod, and since
// when. Who asked to go to it is the opening's (session.opening) and the
// attach event's; the pod does not know it.
type Attachment struct {
	Pod string    `json:"pod"`
	At  time.Time `json:"at"`
	// By is who asked to go to it, as the dispatcher recorded the ask
	// (AttachAsked) shortly before the pod said its terminal opened:
	// owner or place/NAME; empty when nobody asked through the dispatcher
	// (ADR 0127).
	By string `json:"by,omitempty"`
	// Keys: the terminal that asked says, with the asker's token, each
	// key at it that submits a prompt (carman go); Pressed are those not
	// yet taken by a prompt of its harness, the latest maxPressed within
	// KeyFor (ADR 0127).
	Keys    bool        `json:"keys,omitempty"`
	Pressed []time.Time `json:"pressed,omitempty"`
	// Spent is when the keys were pressed that fit prompts that contested
	// each other (Service.Spend): none pressed from its first to its
	// last is kept, said already or said later.
	Spent *Span `json:"spent,omitempty"`
}

// Span is a span of time, From to To, both in it.
type Span struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

// Has says at is in the span.
func (p *Span) Has(at time.Time) bool {
	return p != nil && !at.Before(p.From) && !at.After(p.To)
}

// Asked is who asked the dispatcher to go to a session, when, and the
// pod it gave them to go to.
type Asked struct {
	By  string    `json:"by"`
	At  time.Time `json:"at"`
	Pod string    `json:"pod,omitempty"`
	// Keys: the asker's terminal says each key that submits a prompt
	// (Attachment.Keys).
	Keys bool `json:"keys,omitempty"`
}

// AttachAskedFor is how long an ask to go to a session is taken for the
// terminal its pod opens next, once the dispatcher has given the pod to
// go to: as long as reaching a running pod's terminal takes.
const AttachAskedFor = 2 * time.Minute

// HandoverAsk is the dispatcher's request for a hand-over.
type HandoverAsk struct {
	At time.Time `json:"at"`
	// Why: compactions, budget or deadline; Words says it.
	Why   string `json:"why"`
	Words string `json:"words"`
	// Over is the task whose limit holds, at a budget or a deadline: the
	// session's own or one above it.
	Over string `json:"over,omitempty"`
	// Turn is when its wrap-up turn began, at a limit: the first turn
	// after the request. Its cut is reckoned from then, or from the
	// request for a turn that was running.
	Turn time.Time `json:"turn,omitzero"`
}

// Handover is what a session left the next one of its task.
type Handover struct {
	From string `json:"from"`
	// To is the session that took it, empty while the task waits for the
	// owner (a hand-over at its budget or deadline).
	To   string    `json:"to,omitempty"`
	At   time.Time `json:"at"`
	Why  string    `json:"why"`
	By   string    `json:"by"`
	Text string    `json:"text"`
	// Volume is the volume the next session took over, if it took one.
	Volume string `json:"volume,omitempty"`
	// FromCopy is the cold copy of the session before that the next one's
	// volume is restored from, when that session's volume had gone cold.
	FromCopy string `json:"from_copy,omitempty"`
	// Tier is the tier the next session starts on where the hand-over (or
	// a move) named one (ADR 0148, decision 12), with that tier's model,
	// effort and harness as they were when it was named; empty: the next
	// keeps the profile of the one before.
	Tier    string `json:"tier,omitempty"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
	Harness string `json:"harness_name,omitempty"`
	// HardRequest keeps the decision even if the hand-over waits for room.
	HardRequest *bool `json:"hard_request,omitempty"`
	// Before is the harness of the session that handed over, where a tier
	// was named: the next session is told when it crosses harnesses.
	Before string `json:"before,omitempty"`
	// HeldAt is the limit (budget or deadline) a move was held at: Why
	// says it was a move, and an ancestor's extension lets it go on as it
	// does a hand-over at that limit.
	HeldAt string `json:"held_at,omitempty"`
}

// ProgressLine is a progress line of a task, as its session said it.
type ProgressLine struct {
	At   time.Time `json:"at"`
	Line string    `json:"line"`
}

// ProgressKept is how many of a task's progress lines its record keeps.
const ProgressKept = 20

// Profile keeps the first setup and the latest model and effort selected for this session.
// A field added here goes on to the next session at a hand-over
// (nextProfile) unless a first start fills it in (startFilled, its test).
type Profile struct {
	// ChargeKnown distinguishes an explicit negative from an old profile.
	ChargeKnown bool `json:"charge_known,omitempty"`
	// HardRequest permits a refresh to the strongest model on this assignment.
	HardRequest bool             `json:"hard_request,omitempty"`
	Follow      modeltier.Follow `json:"follow,omitzero"`
	Image       string           `json:"image,omitempty"`
	ImageDigest string           `json:"image_digest,omitempty"`
	Harness     string           `json:"harness,omitempty"`
	Model       string           `json:"model,omitempty"`
	Effort      string           `json:"effort,omitempty"`
	// TierAsked is the tier its task asked for, else its agent's entry's
	// where the task named no model; TierAnswered the tier whose model and
	// effort these are, "none" where none's are. Both empty where the
	// installation has no tiers (ADR 0106).
	Split        *modeltier.Choice `json:"split,omitempty"`
	TierAsked    string            `json:"tier_asked,omitempty"`
	TierAnswered string            `json:"tier_answered,omitempty"`
	// HarnessName is the kind of harness it runs (claude, codex; ADR
	// 0148): Harness above is the harness's version, read in places as
	// "it has started", and stays that.
	HarnessName string   `json:"harness_name,omitempty"`
	Flags       []string `json:"flags,omitempty"`
	MCP         []string `json:"mcp,omitempty"`
	Cwd         string   `json:"cwd,omitempty"`
	Home        string   `json:"home,omitempty"`
	// Scope is its memory's scope: its task's, else its agent's entry's;
	// empty for none (ADR 0111).
	Scope string `json:"scope,omitempty"`
	// Attended: a session of an owner's conversation (ADR 0118), whose
	// pods are counted in the attended pool, with its grace and deadline.
	Attended bool `json:"attended,omitempty"`
}

// Copy is a session's volume in the restic repository.
type Copy struct {
	Repository string    `json:"repository"`
	Snapshot   string    `json:"snapshot"`
	Bytes      int64     `json:"bytes,omitempty"`
	At         time.Time `json:"at"`
	// Kept says why an archive kept more than the transcript and the
	// record (a working directory with something not pushed).
	Kept string `json:"kept,omitempty"`
	// Session is the session whose copy it is, when not the one it is
	// on the record of: a session that took a task over is restored from
	// the cold copy of the one before it.
	Session string `json:"session,omitempty"`
	// Forgotten is when it was forgotten from the store (an archive past
	// sessions.archiveDays).
	Forgotten time.Time `json:"forgotten,omitzero"`
	// Empty says the volume held nothing a cold copy keeps: nothing is in
	// the store (no Snapshot), and a wake makes a new, empty volume.
	Empty bool `json:"empty,omitempty"`
}

// Command is a command registered to run past a turn's end.
type Command struct {
	ID      string        `json:"id"`
	Cmd     string        `json:"cmd"`
	Log     string        `json:"log,omitempty"`
	Timeout time.Duration `json:"timeout,omitempty"`
	Started time.Time     `json:"started"`
	Exited  *time.Time    `json:"exited,omitempty"`
	Code    *int          `json:"code,omitempty"`
}

// Wake is a condition a session waits on.
type Wake struct {
	Kind string    `json:"kind"` // message, timer, child, command, attach, compact
	Ref  string    `json:"ref,omitempty"`
	At   time.Time `json:"at,omitzero"`
	// Room: an attach wake's place in the full attended pool, the session
	// asked to end its idle pod for it; one at a time (ADR 0118).
	Room string `json:"room,omitempty"`
}

// WakeAttach is the kind of a wake for a person at his terminal (the
// runner's Attach).
const WakeAttach = "attach"

// Yield is a session asked to end its pod if it is idle, for the owner's
// attach to a full pool (ADR 0118): its supervisor decides, as at the end
// of its grace.
type Yield struct {
	For string    `json:"for"`
	At  time.Time `json:"at"`
}

// Tiering is a change of tier in flight.
type Tiering struct {
	Op        string    `json:"op"` // compact, copy, restore, archive
	Ref       string    `json:"ref,omitempty"`
	Started   time.Time `json:"started"`
	Tries     int       `json:"tries,omitempty"`
	LastError string    `json:"last_error,omitempty"`
	// CompactedFor is the LastRequest a compaction was asked for, so
	// that it is asked once in a lapse window.
	CompactedFor time.Time `json:"compacted_for,omitzero"`
	// CompactAsked is when it was asked: a wake for work after it lets
	// the next compaction be asked (the meter's LastRequest may be late).
	CompactAsked time.Time `json:"compact_asked,omitzero"`
	// Archive is the name an archive is kept under, the same in every try
	// of it: a try that kept it finds it there (review H2).
	Archive string `json:"archive,omitempty"`
	// Copy is the name a cold copy is kept under, the same in every try
	// of it until the session is woken: a try that kept it and could not
	// read it back leaves it for the next, which reads it back only.
	Copy string `json:"copy,omitempty"`
	// Wait is a step on the store (copy, restore, archive, forget) that
	// waits its turn, with nothing in flight: only so many run at once
	// (sessions.tierJobs). Waiting is when it began to wait, its place in
	// the queue.
	Wait    string    `json:"wait,omitempty"`
	Waiting time.Time `json:"waiting,omitzero"`
}

// TaskFilter chooses tasks. Zero chooses those not finished.
type TaskFilter struct {
	// Since adds the tasks finished since then.
	Since time.Time
	Agent string
	// Parent: only the children of this task.
	Parent string
}

// SessionFilter chooses sessions. Zero chooses those not ended.
type SessionFilter struct {
	Tier  string
	Agent string
	Task  string
	// Ended adds the sessions that have ended.
	Ended bool
}

// Store keeps the records. Update runs fn in one transaction, in which
// what fn reads of a record it holds until the end, and what it writes,
// records and events, is kept together or not at all.
type Store interface {
	Update(ctx context.Context, fn func(Tx) error) error
	Task(ctx context.Context, id string) (Task, bool, error)
	Tasks(ctx context.Context, f TaskFilter) ([]Task, error)
	Session(ctx context.Context, id string) (Session, bool, error)
	Sessions(ctx context.Context, f SessionFilter) ([]Session, error)
}

// Tx is a transaction of the Store.
type Tx interface {
	Task(id string) (Task, bool, error)
	PutTask(t Task) error
	// Children are a task's children, all of them, oldest first.
	Children(id string) ([]Task, error)
	// MadeBy are the top-level tasks a creator made since a time.
	MadeBy(creator string, since time.Time) ([]Task, error)
	// ChildrenMadeBy are the children a creator made since a time.
	ChildrenMadeBy(creator string, since time.Time) ([]Task, error)
	// LiveSessions are an agent's sessions that have not ended.
	LiveSessions(agent string) ([]Session, error)
	Session(id string) (Session, bool, error)
	PutSession(s Session) error
	// Append adds an event to the log unless its ID is there.
	Append(e dispatch.Event) error
	// Now is the transaction's clock.
	Now() time.Time
}

func newTaskID(now time.Time) string {
	b := make([]byte, 4)
	rand.Read(b)
	return "t" + now.UTC().Format("0102-1504") + "-" + hex.EncodeToString(b)
}

// NewSessionID is a UUID (version 4), as the harness takes for
// --session-id.
func NewSessionID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return fmt.Sprintf("%s-%s-%s-%s-%s", h[0:8], h[8:12], h[12:16], h[16:20], h[20:32])
}

func eventID(typ, subject string) string {
	b := make([]byte, 6)
	rand.Read(b)
	return typ + "/" + subject + "/" + hex.EncodeToString(b)
}
