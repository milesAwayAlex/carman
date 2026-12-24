package runner

import (
	"context"

	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
	"carman/internal/modeltier"
)

// The records' types, as the runner names them.
type (
	Session = records.Session
	Profile = records.Profile
	Command = records.Command
	Wake    = records.Wake
	Task    = records.Task
)

// Records is what the runner needs of the session and task records
// (records.Service).
type Records interface {
	RefreshProfile(p *Profile, tiers modeltier.Set) string
	Session(ctx context.Context, id string) (Session, bool, error)
	Task(ctx context.Context, id string) (Task, bool, error)
	Children(ctx context.Context, taskID string) ([]Task, error)
	// Tasks are the tasks a filter chooses (zero: those not finished).
	Tasks(ctx context.Context, f records.TaskFilter) ([]Task, error)
	// Sessions are the sessions a filter chooses.
	Sessions(ctx context.Context, f records.SessionFilter) ([]Session, error)
	// StartSession makes a task's next session, with an id it chooses,
	// on the tier pod, with the profile given.
	StartSession(ctx context.Context, taskID string, p Profile) (Session, error)
	// SessionEvent appends lifecycle.session.KIND about a session and
	// changes its record, in one transaction.
	SessionEvent(ctx context.Context, id, kind string, detail any, change func(*Session) error) (Session, error)
	// Starting is SessionEvent's lifecycle.session.starting, as the
	// dispatcher starts a pod for the session, which also begins its
	// task's time where that runs from its start (Task.RunFor).
	Starting(ctx context.Context, id string, detail any, change func(*Session) error) (Session, error)
	// SessionNote appends lifecycle.session.KIND about a session and
	// changes no record.
	SessionNote(ctx context.Context, id, kind string, detail any) error
	// Compacted counts a compaction of a session's conversation.
	Compacted(ctx context.Context, id, trigger string) (Session, error)
	// EndFollowUp ends the follow-up a session answers, if one is on,
	// once its pod has gone (ADR 0101).
	EndFollowUp(ctx context.Context, id, outcome string) (bool, error)
	// FollowUpFor resumes a finished task's latest session for a
	// follow-up by whoever asks (ADR 0101): a person going into it.
	FollowUpFor(ctx context.Context, session, from string, owner, answer bool, msg string) (string, bool, error)
	// WakeRoom says whether a wake of a session may have a pod now, in
	// its agent's order of waits for room (records.ErrNoRoom when it may
	// not), and puts a held wake's wait on the session's record.
	WakeRoom(ctx context.Context, id string) error
	// CreateAs makes a task for the dispatcher itself (a schedule's
	// routine), once by its id; FinishAs finishes one for it (a routine's
	// run that failed or passed its time); FinishOwn finishes a routine's
	// task as its session does, for the session's pod.
	CreateAs(ctx context.Context, creator, onBehalf string, in records.NewTask) (Task, error)
	FinishAs(ctx context.Context, by, id, state string, r records.Result) (Task, error)
	FinishOwn(ctx context.Context, session, state string, r records.Result) (Task, error)
	// NotRun cancels, for the dispatcher, a routine's task whose run never
	// began, its result first, and records lifecycle.routine.not-run with
	// nr in the same transaction; refused once it has begun.
	NotRun(ctx context.Context, id, first string, nr records.NotRun) (Task, error)
	// MessageWaits is what a session waits on in messaging: a wake open,
	// wakes lost before its turn (review M1), a message asked for it at a
	// time; QueuedTask whether a task is an item of the owner's queue.
	MessageWaits(ctx context.Context, session string) (message.SessionWaits, error)
	QueuedTask(ctx context.Context, t Task) (bool, error)
}

var _ Records = (*records.Service)(nil)

// Tiers is what the runner needs of the storage tiers (the life-tiers
// slice): the volume a session's pod is to mount, restored first if the
// session is cold.
type Tiers interface {
	Ensure(ctx context.Context, sessionID string) (volume string, err error)
}
