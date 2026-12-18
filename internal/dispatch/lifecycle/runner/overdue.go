package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
)

// A session's pod is ended by its Job's deadline (activeDeadlineSeconds,
// the pod's podDeadline), and the dispatcher's limit of the attempt that
// runs it is that deadline and ten minutes (TimeoutOf). The cluster
// applies the deadline when its Job controller next looks at the Job: at
// a timer it set for it (which does not count time the node was
// suspended), at a change of the Job or its pods, or when it starts
// again. Its end can then
// come long after the deadline by the clock (two hours, 2026-12-17), and
// the dispatcher's limit pass first: the attempt was told "ran too long"
// and failed, the dispatcher "never heard that its Job ended", while the
// Job ran on and its end, when it came, was an ordinary end (ADR 0146).
//
// So the runner holds the attempt while the cluster says its Job still
// runs at and past the deadline (ADR new-session-overran): a task.overdue
// each overdueHold, which the dispatcher takes as the attempt's limit. The
// Job's end, when the cluster gets to it, is then the one end told, as
// ADR 0146 says. A Job the cluster no longer has, or has ended without
// the dispatcher hearing, is not held: its attempt is overrun at its
// limit and told, as is one still running at twice its deadline.
const (
	// overdueFrom is when, against its Job's deadline, an attempt whose
	// Job still runs is first held: five minutes before it, so that the
	// hold is in the log well before the attempt's limit (ten minutes
	// after it) even if a pass or two is late. A hold of a Job the
	// cluster then ends on time does nothing: the Job's end comes first.
	overdueFrom = -5 * time.Minute
	// overdueHold is how far ahead each hold goes; a hold is renewed
	// once less than half of it is left.
	overdueHold = 20 * time.Minute
)

// HoldOverdue holds the dispatcher's limit of each attempt whose session's
// pod's Job the cluster still runs past its own deadline, and says how
// many it held.
func (r *Runner) HoldOverdue(ctx context.Context) (int, error) {
	if r.Kube == nil || r.Emit == nil {
		return 0, nil
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name        string            `json:"name"`
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
			Spec struct {
				ActiveDeadlineSeconds *int64 `json:"activeDeadlineSeconds"`
			} `json:"spec"`
			Status struct {
				StartTime  *time.Time `json:"startTime"`
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := r.Kube.Do(ctx, http.MethodGet, r.Kube.List("jobs", LabelLifecycle+"=session"), nil, &list); err != nil {
		return 0, err
	}
	now := r.now()
	r.overdueMu.Lock()
	defer r.overdueMu.Unlock()
	listed := map[string]bool{}
	n := 0
	var errs []error
	for _, j := range list.Items {
		task, attempt := j.Metadata.Annotations[kube.AnnotationTask], j.Metadata.Annotations[kube.AnnotationAttempt]
		if task == "" || attempt == "" || j.Spec.ActiveDeadlineSeconds == nil || *j.Spec.ActiveDeadlineSeconds <= 0 || j.Status.StartTime == nil {
			continue
		}
		ended := false
		for _, c := range j.Status.Conditions {
			ended = ended || (c.Status == "True" && (c.Type == "Complete" || c.Type == "Failed"))
		}
		if ended {
			continue // its end is the watcher's to record
		}
		listed[attempt] = true
		allowed := time.Duration(*j.Spec.ActiveDeadlineSeconds) * time.Second
		deadline := j.Status.StartTime.Add(allowed)
		past := now.Sub(deadline)
		if past < overdueFrom || past >= allowed {
			continue // not near its deadline yet; or so long past that it is told
		}
		if held, ok := r.overdue[attempt]; ok && held.Sub(now) > overdueHold/2 {
			continue
		}
		until := now.Add(overdueHold)
		data, _ := json.Marshal(dispatch.Overdue{Attempt: attempt, Until: until,
			Why: fmt.Sprintf("its Job %s still runs, %s past its deadline (%s by the cluster's clock, %s after its start; negative: before it): the cluster has not ended it yet",
				j.Metadata.Name, past.Round(time.Second), deadline.UTC().Format(time.RFC3339), allowed)})
		err := r.Emit(ctx, dispatch.Event{ID: dispatch.TypeOverdue + "/" + attempt + "/" + until.UTC().Format(time.RFC3339Nano),
			Type: dispatch.TypeOverdue, Source: Source, Subject: task, Time: now, Data: data})
		if err != nil {
			errs = append(errs, fmt.Errorf("Job %s: %w", j.Metadata.Name, err))
			continue
		}
		if r.overdue == nil {
			r.overdue = map[string]time.Time{}
		}
		r.overdue[attempt] = until
		n++
	}
	for a := range r.overdue {
		if !listed[a] {
			delete(r.overdue, a)
		}
	}
	return n, errors.Join(errs...)
}
