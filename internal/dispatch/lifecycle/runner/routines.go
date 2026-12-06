package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// A schedule's tick for an agent under the lifecycle (ADR
// new-scheduled-sessions): the dispatcher's task of the tick carries these
// in its payload, and its start makes a lifecycle task for each routine in
// turn, in place of a Job.
const (
	// EnvRoutines are the tick's routines, in order, separated by commas.
	EnvRoutines = "TASK_ROUTINES"
	// EnvRoutineAgent is the agent whose routines they are.
	EnvRoutineAgent = "TASK_ROUTINE_AGENT"
	// EnvRoutineBudget is each routine's task's budget, in weighted
	// tokens; none: sessions.messageBudget.
	EnvRoutineBudget = "TASK_ROUTINE_BUDGET"
)

// RoutineEnv is a routine's name as run-routine puts it in a variable's
// name (CMEM_ROUTINE_MODELS_NAME): capitals, _ for -.
func RoutineEnv(routine string) string {
	return strings.ReplaceAll(strings.ToUpper(routine), "-", "_")
}

var notInID = regexp.MustCompile(`[^a-z0-9._-]+`)

// RoutineTask is the id of the task a tick's routine runs in: the same
// for the same tick and routine, however often its start is called, and
// made of what a session's name may hold (it is the session's name for
// messages).
func RoutineTask(scheduled, routine string) string {
	return "tr-" + strings.Trim(notInID.ReplaceAllString(strings.ToLower(scheduled), "-"), "-") + "-" + routine
}

// RoutineResult is a routine's run as its task's result: the first line
// that says something, then the whole.
func RoutineResult(said string) records.Result {
	said = strings.TrimSpace(said)
	first := ""
	for _, line := range strings.Split(said, "\n") {
		if line = strings.TrimSpace(strings.Trim(strings.TrimSpace(line), "#*")); line != "" {
			first = line
			break
		}
	}
	if first == "" {
		first = "the routine's run said nothing"
	}
	if len(said) > 60<<10 {
		said = said[:60<<10] + "\n\n(cut here: the rest is in the session's /session/routine.log)"
	}
	return records.Result{First: clip(first, 200), Report: said}
}

// RoutineRun is what a tick's task carries for a lifecycle agent.
type RoutineRun struct {
	Agent    string
	Routines []string
	Budget   int64
}

// RoutineRunOf reads a tick's routines from a task's environment; ok is
// false for any other task.
func RoutineRunOf(env map[string]string) (RoutineRun, bool, error) {
	if env[EnvRoutines] == "" {
		return RoutineRun{}, false, nil
	}
	run := RoutineRun{Agent: env[EnvRoutineAgent]}
	for _, r := range strings.Split(env[EnvRoutines], ",") {
		if r = strings.TrimSpace(r); r != "" {
			run.Routines = append(run.Routines, r)
		}
	}
	if run.Agent == "" || len(run.Routines) == 0 {
		return run, true, fmt.Errorf("%w: a scheduled routine's run names its agent and routines", dispatch.ErrInvalid)
	}
	if v := strings.TrimSpace(env[EnvRoutineBudget]); v != "" && v != "0" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return run, true, fmt.Errorf("%w: %s is a number of weighted tokens; got %q", dispatch.ErrInvalid, EnvRoutineBudget, v)
		}
		run.Budget = n
	}
	return run, true, nil
}

// TaskFinishedType is the event a waiting tick is woken by: the end of
// its routine's task.
const TaskFinishedType = records.TaskFinished

// StartRoutines is the start of a tick's task for an agent under the
// lifecycle (the dispatcher's Starter, for such a task): the first of its
// routines whose task has not finished is made a task, once, owner-made
// (the owner's definition schedules it), its brief the routine, its budget
// the run's; and the attempt ends waiting for that task's end, by the
// run's deadline. Woken by it, the next routine's task is made; once all
// have finished, the attempt ends done, or failed if any did not finish
// done. Woken by the deadline, the routine's task is finished failed, its
// pods ended, and the attempt fails, as a Job past its deadline does. So
// a missed or held tick, an `after` on it, and its notices are the
// dispatcher's as for any scheduled task, and the tick holds no place of
// the installation's work while its routines run (a waiting task does
// not count as running): their sessions' pods are in the sessions' pool.
func (r *Runner) StartRoutines(ctx context.Context, a dispatch.Attempt, run RoutineRun) error {
	if r.Emit == nil {
		return errors.New("the runner cannot end a scheduled run's attempt")
	}
	if !r.Runs(run.Agent) {
		return fmt.Errorf("%w: agent %s", ErrNotRun, run.Agent)
	}
	deadline := r.now().Add(a.Task.AttemptTimeout)
	if t, ok, err := r.Records.Task(ctx, RoutineTask(a.Task.ID, run.Routines[0])); err != nil {
		return err
	} else if ok {
		deadline = t.Created.Add(a.Task.AttemptTimeout)
	}
	var failed []string
	for i, name := range run.Routines {
		id := RoutineTask(a.Task.ID, name)
		t, ok, err := r.Records.Task(ctx, id)
		if err != nil {
			return err
		}
		if ok && records.Finished(t.State) {
			if t.State != records.Done {
				failed = append(failed, fmt.Sprintf("%s %s: %s", name, t.State, resultFirst(t)))
			}
			continue
		}
		if ok && a.Wake != nil && a.Wake.Event == nil && t.State == records.Escalated {
			// Held at a limit, its hand-over written (ADR 0102): the owner,
			// told, extends it or cancels it; the run is over.
			rest := ""
			if later := run.Routines[i+1:]; len(later) > 0 {
				rest = "; " + strings.Join(later, ", ") + " does not run in this tick"
			}
			return r.endAttempt(ctx, a, dispatch.OutcomeFailed, nil, fmt.Sprintf("the routine %s reached a limit and its task %s is held for the owner, with its hand-over: dispatcher task extend %s, or cancel it%s (%s)", name, id, id, rest, t.Waits))
		}
		if ok && a.Wake != nil && a.Wake.Event == nil {
			// Its time and the wrap-up's are over: as a Job at its
			// deadline, it fails.
			why := fmt.Sprintf("the scheduled run %s passed its time (%s) with the routine %s unfinished", a.Task.ID, a.Task.AttemptTimeout, name)
			if _, err := r.Records.FinishAs(ctx, "dispatcher", id, records.Failed, records.Result{First: why}); err != nil && !errors.Is(err, dispatch.ErrInvalid) {
				return err
			}
			return r.endAttempt(ctx, a, dispatch.OutcomeFailed, nil, why)
		}
		if !ok && !r.now().Before(deadline) {
			// No pod for a routine that could not run before the end.
			return r.endAttempt(ctx, a, dispatch.OutcomeFailed, nil, fmt.Sprintf("the scheduled run %s passed its time (%s) before the routine %s began", a.Task.ID, a.Task.AttemptTimeout, name))
		}
		if !ok {
			brief := fmt.Sprintf("Run the routine %s of agent %s, for the schedule's run %s (routine %d of %d). "+
				"Its first turn is the routine itself, run as every scheduled run of it is (cmem routine, with the agent's models and limits); "+
				"the session's pod finishes this task when that run ends. A session that takes it over after a hand-over runs the routine again, "+
				"given the hand-over to go on from.", name, run.Agent, a.Task.ID, i+1, len(run.Routines))
			if _, err := r.Records.CreateAs(ctx, message.Owner, "", records.NewTask{ID: id, Title: "the routine " + name + " (" + a.Task.ID + ")",
				Brief: brief, Done: "The routine " + name + " has run to its end.", Agent: run.Agent, Budget: run.Budget, Deadline: deadline,
				Routine: name, Scheduled: a.Task.ID}); err != nil {
				return err // not started: the dispatcher starts it again
			}
		}
		// Woken past the deadline by the wrap-up's length too: at its
		// deadline the routine is warned, wraps up and hands over first.
		return r.endAttempt(ctx, a, dispatch.OutcomeWaiting, &dispatch.Wait{Type: TaskFinishedType, Subject: id, Deadline: deadline.Add(r.landing())},
			fmt.Sprintf("the routine %s runs in task %s", name, id))
	}
	if len(failed) > 0 {
		return r.endAttempt(ctx, a, dispatch.OutcomeFailed, nil, "not every routine finished done: "+strings.Join(failed, "; "))
	}
	return r.endAttempt(ctx, a, dispatch.OutcomeDone, nil, fmt.Sprintf("%d routine(s) done", len(run.Routines)))
}

func (r *Runner) landing() time.Duration {
	if r.Landing > 0 {
		return r.Landing
	}
	return 15 * time.Minute
}

// RoutineEvent is the id of the event that ends a tick's attempt.
func RoutineEvent(attempt string) string { return "lifecycle.routine/" + attempt }

func (r *Runner) endAttempt(ctx context.Context, a dispatch.Attempt, outcome dispatch.Outcome, wait *dispatch.Wait, why string) error {
	data, _ := json.Marshal(dispatch.Finished{Attempt: a.Name, Outcome: outcome, Wait: wait, Message: clip(why, 500)})
	return r.Emit(ctx, dispatch.Event{ID: RoutineEvent(a.Name), Type: dispatch.TypeFinished, Source: Source,
		Subject: a.Task.ID, Time: r.now(), Data: data})
}

func resultFirst(t Task) string {
	if t.Result == nil {
		return "no result"
	}
	return t.Result.First
}
