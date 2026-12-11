package runner

import (
	"context"
	"fmt"

	"carman/internal/dispatch/lifecycle/records"
)

// taken answers a wake's pod that waits for its session's volume, held by
// another pod: whether that pod has the session, taken since this pod's
// wake was asked (two wakes made at once, a race; one wake per session,
// 2026-12-11). It has when the record says the session runs in the
// holder (in a pod or held there, not ended) and that pod's wake came no
// earlier than this one was asked: a pod that took the session after the
// wake's message was sent takes that message (at its start, or as it
// listens), so this pod's wake is not needed, and it ends well, not as a
// failed Job; the note is on record (lifecycle.session.wake.taken). A
// holder that is the pod before, still ending, has not: the pod waits for
// it as before. Its message, if no pod took it after all, is a lost one,
// and the runner wakes the session again with it (Revive).
func (r *Runner) taken(ctx context.Context, pod string, s Session, rep Report) (any, error) {
	if err := r.ours(ctx, pod, s.ID); err != nil {
		return nil, err
	}
	reply := PodReply{Session: s.ID}
	if !s.Ended.IsZero() {
		reply.Ended = s.EndReason
		return reply, nil
	}
	if rep.Holder == "" || rep.Holder == pod || s.Pod != rep.Holder ||
		(s.Tier != records.TierPod && s.Tier != records.TierHeld) || rep.Asked.IsZero() || s.LastWake.Before(rep.Asked) {
		return reply, nil
	}
	reply.Taken = fmt.Sprintf("session %s runs in pod %s, woken at %s, after this pod's wake was asked (%s): that pod takes its messages, and this wake is not needed",
		short(s.ID), s.Pod, s.LastWake.UTC().Format("15:04:05"), rep.Asked.UTC().Format("15:04:05"))
	detail := map[string]any{"pod": pod, "holder": s.Pod, "asked": rep.Asked, "holder_woken": s.LastWake, "message": rep.Message, "note": reply.Taken}
	if err := r.Records.SessionNote(ctx, s.ID, "wake.taken", detail); err != nil {
		return nil, err
	}
	return reply, nil
}
