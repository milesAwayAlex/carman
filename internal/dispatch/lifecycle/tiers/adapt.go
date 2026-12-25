package tiers

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
)

// Records is the Store over the lifecycle's records.
type Records struct {
	Service *records.Service
}

var _ Store = Records{}

func (a Records) Sessions(ctx context.Context, tier string) ([]Session, error) {
	ss, err := a.Service.Sessions(ctx, records.SessionFilter{Tier: tier, Ended: true})
	if err != nil {
		return nil, err
	}
	tasks := map[string]*records.Task{}
	out := make([]Session, 0, len(ss))
	for _, s := range ss {
		t, ok := tasks[s.Task]
		if !ok {
			t, err = a.task(ctx, s.Task)
			if err != nil {
				return nil, err
			}
			tasks[s.Task] = t
		}
		out = append(out, view(s, t))
	}
	return out, nil
}

func (a Records) task(ctx context.Context, id string) (*records.Task, error) {
	t, ok, err := a.Service.Task(ctx, id)
	if err != nil || !ok {
		return nil, err
	}
	return &t, nil
}

func (a Records) Session(ctx context.Context, id string) (Session, error) {
	s, ok, err := a.Service.Session(ctx, id)
	if err != nil {
		return Session{}, err
	}
	if !ok {
		return Session{}, fmt.Errorf("%w: no session %s", records.ErrNotFound, id)
	}
	t, err := a.task(ctx, s.Task)
	if err != nil {
		return Session{}, err
	}
	return view(s, t), nil
}

func (a Records) Note(ctx context.Context, id, kind string, detail any) error {
	return a.Service.SessionNote(ctx, id, kind, detail)
}

// Change reads the session's task first: what a change checks of the task
// is as it was a moment before, which only delays a step by one look.
func (a Records) Change(ctx context.Context, id, kind string, detail any, change func(*Session) error) (Session, error) {
	cur, ok, err := a.Service.Session(ctx, id)
	if err != nil {
		return Session{}, err
	}
	if !ok {
		return Session{}, fmt.Errorf("%w: no session %s", records.ErrNotFound, id)
	}
	t, err := a.task(ctx, cur.Task)
	if err != nil {
		return Session{}, err
	}
	var out Session
	_, err = a.Service.SessionEvent(ctx, id, kind, detail, func(rs *records.Session) error {
		v := view(*rs, t)
		if err := change(&v); err != nil {
			return err
		}
		apply(v, rs)
		out = view(*rs, t)
		return nil
	})
	return out, err
}

// view is what the tiers read of a session's record and its task's.
func view(s records.Session, t *records.Task) Session {
	v := Session{ID: s.ID, Agent: s.Agent, Task: s.Task, Tier: s.Tier, Activity: s.Activity, Volume: s.Volume,
		LastRequest: s.LastRequest, PromptTokens: s.PromptTokens, HarnessCompacted: s.CompactedAt, LastWake: s.LastWake, Created: s.Created, Ended: !s.Ended.IsZero(),
		Cold: copyOf(s.Cold), Archive: copyOf(s.Archive), From: s.VolumeFrom, VolumeBytes: s.VolumeBytes, HarnessConversation: s.Conversation}
	if s.Tiering != nil {
		v.Tiering = &Tiering{Op: s.Tiering.Op, Ref: s.Tiering.Ref, Started: s.Tiering.Started, Tries: s.Tiering.Tries,
			LastError: s.Tiering.LastError, CompactedFor: s.Tiering.CompactedFor, CompactAsked: s.Tiering.CompactAsked, Archive: s.Tiering.Archive, Copy: s.Tiering.Copy,
			Wait: s.Tiering.Wait, Waiting: s.Tiering.Waiting}
	}
	record := map[string]any{"session": s}
	if t != nil {
		v.TaskState, v.TaskFinished, v.TaskEnded = t.State, records.Finished(t.State), t.Finished
		if v.TaskFinished && s.Ended.After(t.Finished) {
			// Its follow-up ended since: the archive's clock starts again.
			v.TaskEnded = s.Ended
		}
		v.HeldOver = records.HeldFrom(*t, s.ID)
		v.Conversation = t.Conversation()
		record["task"] = map[string]any{"id": t.ID, "title": t.Title, "name": t.Name, "dir": t.Dir, "done": t.Done, "creator": t.Creator,
			"on_behalf": t.OnBehalf, "parent": t.Parent, "agent": t.Agent, "state": t.State, "result": t.Result,
			"usage": t.Usage, "created": t.Created, "finished": t.Finished, "follows": t.Follows, "follow_ups": t.FollowUps}
	}
	v.Record = record
	return v
}

func copyOf(c *records.Copy) *Copy {
	if c == nil {
		return nil
	}
	return &Copy{Repository: c.Repository, Snapshot: c.Snapshot, Bytes: c.Bytes, At: c.At, Kept: c.Kept, Session: c.Session, Forgotten: c.Forgotten, Empty: c.Empty}
}

// apply writes back what the tiers own of a record.
func apply(v Session, rs *records.Session) {
	rs.Tier, rs.Volume = v.Tier, v.Volume
	rs.Cold, rs.Archive = recordCopy(v.Cold), recordCopy(v.Archive)
	rs.Tiering = nil
	if v.Tiering != nil {
		rs.Tiering = &records.Tiering{Op: v.Tiering.Op, Ref: v.Tiering.Ref, Started: v.Tiering.Started, Tries: v.Tiering.Tries,
			LastError: v.Tiering.LastError, CompactedFor: v.Tiering.CompactedFor, CompactAsked: v.Tiering.CompactAsked, Archive: v.Tiering.Archive, Copy: v.Tiering.Copy,
			Wait: v.Tiering.Wait, Waiting: v.Tiering.Waiting}
	}
	if v.HarnessConversation == "" && rs.Conversation != "" {
		// Cleared (fresh), and what was the lost conversation's with it.
		rs.Conversation, rs.LastRequest, rs.PromptTokens = "", v.LastRequest, v.PromptTokens
	}
	if v.RestoredFrom != "" {
		// Where its storage came back from, for its next pod to tell it.
		if rs.Resumed == nil {
			rs.Resumed = &records.Resumed{At: rs.Changed}
		}
		rs.Resumed.From, rs.Resumed.Archive = v.RestoredFrom, recordCopy(v.RestoredCopy)
	}
}

func recordCopy(c *Copy) *records.Copy {
	if c == nil {
		return nil
	}
	return &records.Copy{Repository: c.Repository, Snapshot: c.Snapshot, Bytes: c.Bytes, At: c.At, Kept: c.Kept, Session: c.Session, Forgotten: c.Forgotten, Empty: c.Empty}
}

// ErrRefused is a volume or Job the runner would not delete: it is not
// labelled as a session's.
var ErrRefused = runner.ErrNotOurs

// Pods is the Runner over the lifecycle's runner. Template is the CronJob
// the volume Jobs are made from ("session-tier" if empty), ReduceTemplate
// the bare one the archive's reduce is ("session-reduce" if empty).
type Pods struct {
	Runner         *runner.Runner
	Template       string
	ReduceTemplate string
}

var _ Runner = Pods{}

func (p Pods) WakeState(ctx context.Context, session, key string) (string, error) {
	return p.Runner.WakeState(ctx, session, key)
}

func (p Pods) Wake(ctx context.Context, session, kind, input, key string) error {
	_, err := p.Runner.Wake(ctx, session, kind, input, key)
	return err
}

func (p Pods) RunOnVolume(ctx context.Context, j Job) error {
	tmpl := p.Template
	if tmpl == "" {
		tmpl = "session-tier"
	}
	if j.Bare {
		tmpl = p.ReduceTemplate
		if tmpl == "" {
			tmpl = "session-reduce"
		}
	}
	return p.Runner.RunOnVolume(ctx, runner.VolumeJob{Template: tmpl, Name: j.Name, Session: j.Session, Volume: j.Volume,
		ReadOnly: j.ReadOnly, Env: j.Env, Command: j.Command, Scratch: j.Scratch, Bare: j.Bare, WorkAgent: j.WorkAgent})
}

func (p Pods) VolumeJobResult(ctx context.Context, name string) (JobResult, error) {
	done, code, last, err := p.Runner.VolumeJobResult(ctx, name)
	if errors.Is(err, runner.ErrNoJob) {
		return JobResult{}, nil
	}
	if err != nil {
		return JobResult{}, err
	}
	return JobResult{Exists: true, Done: done, Code: code, Last: last}, nil
}

// NewVolume makes a volume to restore onto. Where the cluster lets the
// dispatcher make none and the installation says volumes are made
// elsewhere (a trial's), it names one for its maker, unique by the time,
// and the restore's Job waits for it.
func (p Pods) NewVolume(ctx context.Context, session string) (string, error) {
	name, err := p.Runner.NewVolume(ctx, session)
	if p.Runner.VolumesElsewhere && kube.IsStatus(err, http.StatusForbidden) {
		return fmt.Sprintf("session-%s-%d", session, p.Runner.Clock().Unix()), nil
	}
	return name, err
}

func (p Pods) NewScratch(ctx context.Context, session, name string) error {
	return p.Runner.NewScratch(ctx, session, name)
}

func (p Pods) DeleteVolume(ctx context.Context, name string) error {
	err := p.Runner.DeleteVolume(ctx, name)
	if p.Runner.VolumesElsewhere && kube.IsStatus(err, http.StatusForbidden) {
		return ErrLeftElsewhere
	}
	return err
}

func (p Pods) DeleteJob(ctx context.Context, name string) error {
	return p.Runner.DeleteJob(ctx, name)
}

func (p Pods) Objects(ctx context.Context) ([]Object, error) {
	vs, err := p.Runner.Objects(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Object, 0, len(vs))
	for _, o := range vs {
		kind := ObjectJob
		if o.Volume {
			kind = ObjectVolume
		}
		out = append(out, Object{Kind: kind, Name: o.Name, Session: o.Session, Created: o.Created})
	}
	return out, nil
}

func (p Pods) PodOnVolume(ctx context.Context, volume string) (string, error) {
	return p.Runner.PodOnVolume(ctx, volume)
}
