package runner

import (
	"context"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/disk"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
)

// DiskGate is the hold on new sessions the disk watch keeps (disk.Gate).
type DiskGate interface {
	Held() (disk.Hold, bool)
}

// AdmitDisk is the dispatcher's admission of a session's pod while a
// node's free space is under dispatcher.disk.admitBelow (ADR
// new-disk-admission): what would put a new volume on the node waits
// "for disk", as a task waits for a place in its pool, and starts in
// order once the hold ends; what runs is let finish.
//
// Held: a task's start (a new session, not one that takes over its
// predecessor's volume), and a wake of a session whose volume is not on
// the node (cold or archived, to be restored; forgotten, to be made
// anew). Not held: a wake of a session whose volume is there, a wake to
// compact, a person's wake at his terminal (attach), every pod of the
// owner's conversations (attended), and anything not a session's. Held
// for the first time, the session's record says since when, for its task
// to show.
func (r *Runner) AdmitDisk(ctx context.Context, task dispatch.TaskSpec, gate DiskGate) (bool, string) {
	if gate == nil {
		return true, ""
	}
	h, held := gate.Held()
	if task.Pool == PoolAttended {
		return true, ""
	}
	p, err := kube.ParsePayload(task.Payload)
	if err != nil {
		return true, ""
	}
	kind, id := p.Env[EnvLifecycle], p.Env[EnvSession]
	if id == "" || (kind != Start && kind != Woken) {
		return true, ""
	}
	s, err := r.session(ctx, id)
	if err != nil {
		// What cannot be read is Amend's to refuse or say.
		return true, ""
	}
	if !held || s.Profile.Attended || !NeedsDisk(s, kind) {
		if !s.DiskSince.IsZero() {
			// Let go by the hold: how long it was held is kept for its
			// turn, and its task no longer shows it waiting for disk.
			now := r.now()
			_, _ = r.Records.SessionEvent(ctx, id, "disk.released", map[string]any{"task": task.ID},
				func(x *Session) error {
					if !x.DiskSince.IsZero() {
						x.DiskWaited += max(now.Sub(x.DiskSince), 0)
						x.DiskSince = time.Time{}
					}
					return nil
				})
		}
		return true, ""
	}
	why := h.Words()
	if h.Pending {
		// The seconds before the watch's first pass since the
		// dispatcher started: held, and not recorded as a wait.
		return false, why
	}
	if s.DiskSince.IsZero() {
		now := r.now()
		// Said once; a failure to say it holds the start all the same.
		_, _ = r.Records.SessionEvent(ctx, id, "disk.waiting", map[string]any{"why": why, "lifecycle": kind, "task": task.ID},
			func(x *Session) error {
				if x.DiskSince.IsZero() {
					x.DiskSince = now
				}
				return nil
			})
	}
	return false, why
}

// NeedsDisk says whether a session's pod, started for kind, puts a new
// volume on the node: its task's start in a new session that never had a
// pod (its claim, made at its beginning, takes no room until a pod uses
// it), or a wake of a session whose volume left the node.
func NeedsDisk(s Session, kind string) bool {
	switch s.Tier {
	case records.TierCold, records.TierArchive, records.TierForgotten:
		return true
	}
	// A new session is on the tier pod from its making, before its pod.
	return kind == Start && len(s.VolumeFrom) == 0 && s.PodKind == "" && s.Profile.Harness == ""
}

// DiskWaitWords is what a session held for disk shows in its task: since
// when, and where to read why.
func DiskWaitWords(since time.Time) string {
	return "for disk since " + since.UTC().Format("15:04 UTC") +
		": no new session starts while the disk where sessions' volumes are is under dispatcher.disk.admitBelow (dispatcher status says how much is free)"
}
