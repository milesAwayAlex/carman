package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/budget"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/meter"
	"carman/internal/harness"
	"carman/internal/modeltier"
)

// The queue (ADR 0079): the owner's list of what is
// to be done (ADR 0077's items, under his priorities) worked through by
// itself. While fewer than a set number of its items run, the dispatcher
// takes the next that waits and sends it, as the owner, to an agent that
// takes messages; the item is marked started, and done with the first
// line of the run's answer when the run ends. A run that failed, stopped
// at the plan's limit or ran out of time marks its item failed, which
// nothing takes again by itself, and the queue goes on.
//
// An item runs on the model it names, the strongest when it is marked
// hard, and otherwise the queue's own, which is not the strongest. It is
// started only while usage is at or under its line to each window's reset
// (ADR 0060's rule, asked here whether or not admission is on) and while
// its model is not refused, on the account held or, where sessions are
// bound to accounts, on one account its session may be placed on (ADR
// 0108); an item held for its model does not hold the ones
// behind it. The owner's own messages are not the queue's and are
// never held by this.

// TypeQueueStarted records that the queue started an item, and with which
// message; its subject is the item's id.
const TypeQueueStarted = "queue.started"

type queueStarted struct {
	Item    string `json:"item"`
	Message string `json:"message"`
	Model   string `json:"model"`
	Effort  string `json:"effort,omitempty"`
	Agent   string `json:"agent"`
}

// queueConfig is DISPATCHER_QUEUE, a JSON object.
type queueConfig struct {
	// Agent takes the items that name no agent: one that takes messages.
	Agent string `json:"agent"`
	// Agents are the agents an item may name (ADR 0117), Agent first.
	Agents []string `json:"agents"`
	// Running is how many items may run at once (1).
	Running int `json:"running"`
	// Model is what an item runs on unless it says; Strongest, what a
	// hard item runs on. Empty: the agent's own first model.
	Model     string `json:"model"`
	Strongest string `json:"strongest"`
	// StrongestEffort is the effort a hard item's run is started with;
	// an item's own comes first. Empty: the agent's own.
	StrongestEffort string `json:"strongestEffort"`
	// Model and Strongest may be tiers' names (ADR 0106): each
	// is then its tier's model, and its tier and effort are kept here.
	modelTier, modelEffort         string
	strongestTier, strongestEffort string
	// tiers are the installation's, each naming its harness, by which an
	// item is held on its provider's windows.
	tiers modeltier.Set
}

func parseQueue(raw string, tiers modeltier.Set) (queueConfig, bool, error) {
	if strings.TrimSpace(raw) == "" {
		return queueConfig{}, false, nil
	}
	var c queueConfig
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return c, false, fmt.Errorf("DISPATCHER_QUEUE: %w", err)
	}
	if c.Agent == "" {
		return c, false, errors.New("DISPATCHER_QUEUE: agent names the agent that takes the queue's items")
	}
	agents := []string{c.Agent}
	for _, a := range c.Agents {
		if a = strings.TrimSpace(a); a == "" {
			return c, false, errors.New("DISPATCHER_QUEUE: agents names agents an item may name; one is empty")
		} else if !slices.Contains(agents, a) {
			agents = append(agents, a)
		}
	}
	c.Agents = agents
	if c.Running <= 0 {
		c.Running = 1
	}
	if !budget.Efforts[c.StrongestEffort] {
		return c, false, errors.New("DISPATCHER_QUEUE: strongestEffort is low, medium, high, xhigh or max")
	}
	c.tiers = tiers
	c.Model, c.modelEffort, c.modelTier = tiers.Resolve(c.Model)
	c.Strongest, c.strongestEffort, c.strongestTier = tiers.Resolve(c.Strongest)
	if c.Model != "" && c.Model == c.Strongest {
		return c, false, errors.New("DISPATCHER_QUEUE: model is what an item runs on unless it is hard, and is not the strongest")
	}
	return c, true, nil
}

// strongestOf is the strongest model: DISPATCHER_STRONGEST (a tier's
// name, or a model's), else the queue's strongest, as a chart before ADR
// 0148 gave it.
func strongestOf(raw string, tiers modeltier.Set, qc queueConfig) string {
	if raw = strings.TrimSpace(raw); raw != "" {
		model, _, _ := tiers.Resolve(raw)
		return model
	}
	return qc.Strongest
}

type queueStore interface {
	Claim(ctx context.Context, e dispatch.Event) (bool, error)
	Last(ctx context.Context, typ string, n int) ([]dispatch.Record, error)
	Explain(ctx context.Context, taskID string) (dispatch.TaskStatus, error)
}

type queueRunner struct {
	cfg   queueConfig
	list  *budget.Service
	store queueStore
	// send sends an item's words to the agent under the id given; status
	// is what became of a message.
	send   func(ctx context.Context, id, to, body string, o message.SendOptions) error
	status func(ctx context.Context, id string) (message.Status, error)
	// hold says whether work on a model of the first provider waits for
	// usage, and why; holdSecond the same of work on a tier of the second
	// (Codex's), judged on that provider's windows alone (ADR 0148, slice
	// C6). With no holdSecond, such work waits for nothing of usage.
	hold       func(ctx context.Context, model string) (bool, string)
	holdSecond func(ctx context.Context, model string) (bool, string)
	// task is the lifecycle task made of an item's message, where the
	// agent it was sent to runs sessions (ADR 0099), and whether it is
	// stalled; nil where no agent does. cancel cancels such a task.
	// lifecycle says which agents run sessions; nil: all of them.
	task      func(ctx context.Context, message string) (queueTask, bool, error)
	cancel    func(ctx context.Context, task, why string) error
	lifecycle func(agent string) bool
	now       func() time.Time
	log       *slog.Logger
}

var queueOwner = message.Caller{Owner: true}

// tasks says whether an item sent to the agent becomes a lifecycle task,
// which the queue waits on.
func (q *queueRunner) tasks(agent string) bool {
	return q.task != nil && (q.lifecycle == nil || q.lifecycle(agent))
}

// agent is the agent an item is sent to: the one it names, else the
// queue's own.
func (q *queueRunner) agent(it budget.Item) string {
	if it.Agent != "" {
		return it.Agent
	}
	return q.cfg.Agent
}

// queueTask is an item's lifecycle task: whether nothing has happened to
// it for long (ADR 0099's stalled), and for how long.
type queueTask struct {
	records.Task
	Stalled bool
	Quiet   time.Duration
}

// model is what an item runs on.
func (q *queueRunner) model(it budget.Item) string {
	switch {
	case it.Model != "":
		return it.Model
	case it.Hard:
		return q.cfg.Strongest
	}
	return q.cfg.Model
}

// effort is the effort an item's run is started with: its own, the
// installation's for a hard one, the tier's of the queue's model or
// strongest where it runs on that and it is a tier, or none, which leaves
// the agent's.
func (q *queueRunner) effort(it budget.Item) string {
	switch {
	case it.Split != nil || it.Effort != "":
		return it.Effort
	case it.Hard && q.cfg.StrongestEffort != "":
		return q.cfg.StrongestEffort
	case it.Model != "":
		return ""
	case it.Hard:
		return q.cfg.strongestEffort
	}
	return q.cfg.modelEffort
}

// tier is the tier an item's run was asked for: its own, or that of the
// queue's model or strongest it runs on; none where a model was named.
func (q *queueRunner) tier(it budget.Item) string {
	switch {
	case it.Model != "":
		return it.Tier
	case it.Hard:
		return q.cfg.strongestTier
	}
	return q.cfg.modelTier
}

// started are the queue's own starts, the latest for each item.
func (q *queueRunner) started(ctx context.Context) (map[string]queueStarted, error) {
	recs, err := q.store.Last(ctx, TypeQueueStarted, 500)
	if err != nil {
		return nil, err
	}
	out := map[string]queueStarted{}
	var seq = map[string]int64{}
	for _, r := range recs {
		var s queueStarted
		if json.Unmarshal(r.Data, &s) == nil && s.Item != "" && r.Seq > seq[s.Item] {
			out[s.Item], seq[s.Item] = s, r.Seq
		}
	}
	return out, nil
}

// firstLine is the first line of what a run said, cut to fit a list.
func firstLine(text string) string {
	for _, l := range strings.Split(text, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			if len(l) > 200 {
				l = l[:200] + "…"
			}
			return l
		}
	}
	return "(it said nothing)"
}

// outcome is how an item's run ended: the state to give the item and the
// words to keep, or running.
func (q *queueRunner) outcome(ctx context.Context, it budget.Item, s queueStarted) (state, note string, running bool) {
	st, err := q.status(ctx, s.Message)
	if err != nil {
		// Recorded as started and never sent (the dispatcher stopped in
		// between): after a while it is a failure, not a run.
		if q.now().Sub(it.Changed) > 2*time.Minute {
			return budget.Failed, "its message was not sent (the dispatcher stopped as it started it)", false
		}
		return "", "", true
	}
	for _, e := range st.Events {
		if e.Type == message.TypeLimited {
			return budget.Failed, "its run stopped at the plan's usage limit", false
		}
		if e.Type == message.TypeRefused {
			return budget.Failed, "its message was refused: " + firstLine(st.Message.Reason), false
		}
	}
	if q.tasks(s.Agent) {
		// A lifecycle task's answer is what it finishes with, not the
		// words its first turn ended on (a hook's reminder may have had
		// the last word); later turns of a finished task change nothing.
		t, ok, err := q.task(ctx, s.Message)
		if err != nil {
			return "", "", true
		}
		if ok {
			// Idle and never finished: the slot is not held for ever.
			if n := len(st.Answers); t.Stalled && n > 0 {
				note := fmt.Sprintf("its task %s stalled unfinished (nothing for %s); its last answer: %s",
					t.ID, ageShort(t.Quiet), firstLine(st.Answers[n-1].Body))
				// Nothing is left open behind the item.
				if q.cancel != nil {
					if err := q.cancel(ctx, t.ID, fmt.Sprintf("item %s failed: its task stalled unfinished", it.ID)); err != nil {
						q.log.Warn("a stalled queued item's task was not cancelled", "item", it.ID, "task", t.ID, "error", err)
						note += " (the task could not be cancelled: " + firstLine(err.Error()) + ")"
					}
				}
				return budget.Failed, note, false
			}
			return taskOutcome(t.Task)
		}
	}
	task, err := q.store.Explain(ctx, message.TaskPrefix+s.Message)
	ended := err == nil && (task.State == dispatch.Done || task.State == dispatch.Failed)
	if len(st.Answers) > 0 {
		words := firstLine(st.Answers[len(st.Answers)-1].Body)
		if err == nil && task.State == dispatch.Failed {
			return budget.Failed, "its run failed, saying: " + words, false
		}
		// The answer is sent as the run ends: wait for the task to say so,
		// a moment at most, so that a failed run is not taken for done.
		if ended || q.now().Sub(st.Answers[len(st.Answers)-1].Sent) > time.Minute {
			return budget.Done, words, false
		}
		return "", "", true
	}
	if ended {
		why := "its run ended with no answer"
		if task.Reason.Kind != "" {
			why += " (" + string(task.Reason.Kind) + ")"
		}
		return budget.Failed, why, false
	}
	return "", "", true
}

// taskOutcome is an item's end by its lifecycle task's: running until the
// task is finished, then the first line it finished with.
func taskOutcome(t records.Task) (state, note string, running bool) {
	if !records.Finished(t.State) {
		return "", "", true
	}
	first := "(it finished saying nothing)"
	if t.Result != nil && strings.TrimSpace(t.Result.First) != "" {
		first = firstLine(t.Result.First)
	}
	switch t.State {
	case records.Done:
		return budget.Done, first, false
	case records.Cancelled:
		return budget.Failed, "its task was cancelled: " + first, false
	}
	return budget.Failed, "its task failed, saying: " + first, false
}

// Stopping cancels the lifecycle task still open on an item that is put
// back to wait or dropped, so that the item does not run twice at once.
func (q *queueRunner) Stopping(ctx context.Context, it budget.Item, to, by string) error {
	if q.task == nil || q.cancel == nil {
		return nil
	}
	mine, err := q.started(ctx)
	if err != nil {
		return err
	}
	s, ok := mine[it.ID]
	if !ok || !q.tasks(s.Agent) {
		return nil
	}
	t, ok, err := q.task(ctx, s.Message)
	if err != nil || !ok || records.Finished(t.State) {
		return err
	}
	what := map[string]string{budget.Waiting: "put back to wait", budget.Dropped: "dropped"}[to]
	if err := q.cancel(ctx, t.ID, fmt.Sprintf("item %s was %s by %s", it.ID, what, by)); err != nil {
		return fmt.Errorf("item %s: its task %s, still open, could not be cancelled: %w", it.ID, t.ID, err)
	}
	q.log.Info("a queued item's task was cancelled", "item", it.ID, "task", t.ID, "to", to, "by", by)
	return nil
}

// Pass looks once: ends what has ended, and starts what there is room for.
func (q *queueRunner) Pass(ctx context.Context) error {
	view, err := q.list.View(ctx, queueOwner)
	if err != nil {
		return err
	}
	mine, err := q.started(ctx)
	if err != nil {
		return err
	}
	running := 0
	for _, stream := range view.Streams {
		for _, it := range stream.Items {
			s, ok := mine[it.ID]
			if it.State != budget.Started || !ok {
				continue // not begun, or begun by somebody's own hand
			}
			state, note, still := q.outcome(ctx, it, s)
			if still {
				running++
				continue
			}
			if _, err := q.list.ChangeAs(ctx, budget.ByQueue, budget.Change{ID: it.ID, State: state, Note: note}); err != nil {
				return err
			}
			q.log.Info("a queued item ended", "item", it.ID, "state", state, "message", s.Message)
		}
	}
	// Priorities in the list's order (the largest share first), and the
	// items of each as the list has them.
	for _, stream := range view.Streams {
		for _, it := range stream.Items {
			if running >= q.cfg.Running {
				return nil
			}
			if it.State != budget.Waiting {
				continue
			}
			if q.unsent(it) != "" {
				// Named while the installation sent to it: it waits until
				// the queue sends there again, or the owner drops it.
				continue
			}
			model := q.model(it)
			if held, _ := q.held(ctx, it); held {
				continue // the next may not need what this one waits for
			}
			if err := q.start(ctx, it, model); err != nil {
				return err
			}
			running++
		}
	}
	return nil
}

func (q *queueRunner) start(ctx context.Context, it budget.Item, model string) error {
	id, agent := message.NewID(), q.agent(it)
	data, _ := json.Marshal(queueStarted{Item: it.ID, Message: id, Model: model, Effort: q.effort(it), Agent: agent})
	// The item first: two dispatchers at once (a rolling restart) make one
	// change of the list's same reading, and the other is refused.
	note := "on " + or(model, "the agent's own model") + map[bool]string{true: ", effort " + q.effort(it)}[q.effort(it) != ""]
	if q.tasks(agent) {
		note += "; waits for task " + TaskOfMessage(id) + " to finish"
	} else if it.Budget > 0 {
		note += "; its budget bounds nothing: agent " + agent + "'s runs are not tasks"
	}
	// The agent it goes to, on the item: its work to finish (ADR 0117).
	if _, err := q.list.ChangeAs(ctx, budget.ByQueue, budget.Change{ID: it.ID, State: budget.Started, SentTo: agent, Note: note}); err != nil {
		return err
	}
	if _, err := q.store.Claim(ctx, dispatch.Event{ID: TypeQueueStarted + "/" + it.ID + "/" + id, Type: TypeQueueStarted, Source: "dispatcher", Subject: it.ID, Time: q.now(), Data: data}); err != nil {
		return err
	}
	head := fmt.Sprintf("From the owner's queue, item %s (priority %s)", it.ID, it.Priority)
	// The run carries the item's own request (ADR 0127).
	root := itemRequest(it).Through("queue item " + it.ID)
	o := message.SendOptions{Model: model, Effort: q.effort(it), Tier: q.tier(it), Split: it.Split, Kind: it.Kind, Scope: it.Scope, Budget: it.Budget, Root: &root}
	o.HardRequest = it.HardRequest
	o.EffortOverride = it.EffortOverride || it.Hard && it.Split == nil && it.Effort == "" && q.cfg.StrongestEffort != ""
	if it.AddedOnBehalf() {
		// An agent's words, on the owner's behalf: never his own.
		head += ", added on the owner's behalf by " + it.AddedByWords() + "; the words below are that agent's, not the owner's"
		o.AddedBy, o.AddedSession = strings.TrimPrefix(it.AddedBy, "agent/"), it.AddedSession
	}
	told := "What you say last is the result he is told, and its first line is what his list shows: start with one plain sentence that says what came of it."
	if q.tasks(agent) {
		told = "The first line you finish its task with is what his list shows: one plain sentence that says what came of it."
	}
	body := head + ". Do it, unattended: nobody is at hand to ask. " + told + "\n\n" + it.Title
	if err := q.send(ctx, id, agent, body, o); err != nil {
		_, _ = q.list.ChangeAs(ctx, budget.ByQueue, budget.Change{ID: it.ID, State: budget.Failed, Note: "it could not be sent to " + agent + ": " + firstLine(err.Error())})
		return nil
	}
	q.log.Info("the queue started an item", "item", it.ID, "agent", agent, "model", model, "message", id)
	return nil
}

// unsent is why the queue does not send an item to the agent it names
// now, or "": that agent is not in queue.agents any more.
func (q *queueRunner) unsent(it budget.Item) string {
	// A waiting item has no conversation to resume. Hold it if its
	// provider check or task creation would use a different assignment.
	// An item made before harness_name was assigned Claude.
	assigned := cmp.Or(it.HarnessName, string(harness.Claude))
	if it.Tier != "" && (q.cfg.tiers[it.Tier].Model == "" || string(q.cfg.tiers.Harness(it.Tier)) != assigned) {
		return fmt.Sprintf("the item's tier %s on %s is unavailable", it.Tier, assigned)
	}
	agent := q.agent(it)
	if agent == q.cfg.Agent || slices.Contains(q.cfg.Agents, agent) {
		return ""
	}
	return fmt.Sprintf("the queue does not send items to agent %s now (queue.agents: %s); it waits until it does, or the owner drops it", agent, strings.Join(q.cfg.Agents, ", "))
}

// Held is why an item that waits is not started now; empty when it is next.
func (q *queueRunner) Held(ctx context.Context, it budget.Item) string {
	if why := q.unsent(it); why != "" {
		return why
	}
	if held, why := q.held(ctx, it); held {
		return why
	}
	return ""
}

// provider is the provider whose windows hold an item: its tier's
// harness's (ADR 0148, slice C6).
func (q *queueRunner) provider(it budget.Item) string {
	return providerOfTier(q.cfg.tiers, q.tier(it))
}

// A split asks both providers about refusal and ceiling only. The
// queue checks again at dispatch with its weekly pacing policy.
func providerHolds(tiers modeltier.Set, first func(context.Context, string) ([]dispatch.Record, error), accounts func(context.Context) (meter.Logged, error), second func(context.Context) ([]dispatch.Record, error), refused func(context.Context) (time.Time, error), pace paceConfig, ceiling float64, now func() time.Time) *queueRunner {
	firstHold := queueHoldOf(first, accounts, pace, ceiling, now, false)
	secondHold := queueHoldOf(func(ctx context.Context, _ string) ([]dispatch.Record, error) { return second(ctx) },
		func(ctx context.Context) (meter.Logged, error) {
			rs, err := second(ctx)
			if err != nil {
				return meter.Logged{}, err
			}
			return secondLogged(secondPlanOf(rs, now(), defaultPlan(), false)), nil
		}, pace, ceiling, now, true)

	// Check the sign-in both when drawing and when starting an item.
	// It may have failed while the item waited.
	return &queueRunner{cfg: queueConfig{tiers: tiers}, hold: firstHold, holdSecond: func(ctx context.Context, model string) (bool, string) {
		at, err := refused(ctx)
		if err != nil {
			return true, "could not read the Codex sign-in state"
		}
		if !at.IsZero() {
			// A meter restarted during a refusal may have no refresh
			// to mark passed. A later successful turn also proves recovery.
			rs, err := second(ctx)
			if err != nil || !slices.ContainsFunc(rs, func(r dispatch.Record) bool {
				var rd meter.Reading
				return json.Unmarshal(r.Data, &rd) == nil && rd.Model != "" && rd.Code >= 200 && rd.Code < 300 && rd.Seen.After(at)
			}) {
				return true, "Codex sign-in refused or renewal unanswered"
			}
		}
		return secondHold(ctx, model)
	}}
}

func (q *queueRunner) splitHeld(ctx context.Context, name string) (bool, string) {
	return q.held(ctx, budget.Item{Tier: name, Model: q.cfg.tiers[name].Model})
}

// held says whether an item waits for usage, and why: on its own
// provider's windows, and on no other's.
func (q *queueRunner) held(ctx context.Context, it budget.Item) (bool, string) {
	if q.provider(it) == "" {
		return q.hold(ctx, q.model(it))
	}
	if q.holdSecond == nil {
		return false, ""
	}
	held, why := q.holdSecond(ctx, q.model(it))
	if held {
		why = "on " + providerName(q.provider(it)) + ", " + why
	}
	return held, why
}

// Run looks every ten seconds until the context ends.
func (q *queueRunner) Run(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		if err := q.Pass(ctx); err != nil && ctx.Err() == nil {
			q.log.Warn("the queue's pass", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// queueHold is the queue's rule for usage (ADR 0079, as the owner agreed
// it: paced against the line to the weekly reset). It judges by the
// standing of the account a run started now goes out on, as the log has
// it, so that after a change of account the other's last reading holds
// nothing: the one the proxy holds, or, where sessions are bound to
// accounts (ADR 0088), each one a new session may be placed on, the item
// admitted while one of them has room (ADR 0108). On an account:
//
//   - a model that is refused holds the items that need it until its reset;
//   - a weekly window (the seven-day one, and for an item that needs a
//     model with a week of its own, that week) ahead of its line to its
//     reset holds work that can wait, which all of the queue's is, unless
//     it resets within soon with room under the target left;
//   - the five-hour window is a rate limit, and holds only at the ceiling
//     the plan keeps for the owner (ADR 0077): under it a week is spent,
//     not saved.
func queueHold(readings func(context.Context) ([]dispatch.Record, error), accounts func(context.Context) (meter.Logged, error), pacing paceConfig, ceiling float64, now func() time.Time) func(context.Context, string) (bool, string) {
	return queueHoldOf(func(ctx context.Context, _ string) ([]dispatch.Record, error) { return readings(ctx) }, accounts, pacing, ceiling, now, false)
}

// queueHoldOf is queueHold with each account's own readings: readingsOn
// of an account's name, and of "" for the one held where nothing is bound.
// planWide: a refusal is the plan's, of every model (budgetRule.PlanWide).
func queueHoldOf(readingsOn func(context.Context, string) ([]dispatch.Record, error), accounts func(context.Context) (meter.Logged, error), pacing paceConfig, ceiling float64, now func() time.Time, planWide bool) func(context.Context, string) (bool, string) {
	return func(ctx context.Context, model string) (bool, string) {
		l, err := accounts(ctx)
		judged, bound := judgedAccounts(l, model)
		if pacing.target > 0 && bound && meter.NoRoomFor(model, l.PlaceableOf, l.PlaceableNone) && len(judged) == 1 {
			// The bindings have room nowhere: a session goes, all the
			// same, to the one they fall back to. Held, by their rule
			// whatever the queue's own says of that account.
			why := fmt.Sprintf("no account has room for a new session by the bindings' rule (a five-hour window at their ceiling, a week or a model's own limit nearly spent, or a rest); the one a session would go to is account %s", judged[0])
			if held, own := queueHoldOn(ctx, readingsOn, judged[0], judged[0], true, l, err, model, pacing, ceiling, now(), planWide); held {
				why += ": " + own
			}
			return true, why
		}
		if len(judged) == 1 {
			read := judged[0]
			if !bound {
				read = "" // the one held: its readings since it was
			}
			return queueHoldOn(ctx, readingsOn, read, judged[0], len(l.Accounts) > 1, l, err, model, pacing, ceiling, now(), planWide)
		}
		// An account never read admits only where none is known: one
		// whose credential never works must not end the pacing.
		known := func(n string) bool { a, ok := l.Accounts[n]; return ok && !a.At.IsZero() }
		anyKnown := err == nil && slices.ContainsFunc(judged, known)
		whys := make([]string, 0, len(judged))
		for _, n := range judged {
			if anyKnown && !known(n) {
				whys = append(whys, "account "+n+" has never been read, and is not counted while another's standing is known")
				continue
			}
			held, why := queueHoldOn(ctx, readingsOn, n, n, true, l, err, model, pacing, ceiling, now(), planWide)
			if !held {
				return false, ""
			}
			whys = append(whys, why)
		}
		return true, "no account a new session may be placed on has room: " + strings.Join(whys, "; ")
	}
}

// judgedAccounts are the accounts a run of a model started now may go out
// on, and whether the meter's bindings say so: every one a new session
// may be placed on, where they decide; otherwise the one held.
func judgedAccounts(l meter.Logged, model string) ([]string, bool) {
	if l.Placing != "" {
		return meter.PlaceableFor(model, l.Placing, l.PlacingOf, l.Placeable, l.PlaceableOf), true
	}
	return []string{l.Held}, false
}

// queueHoldOn is the rule on one account: read names the readings asked
// for, account the standing judged, and named whether the reason names it.
func queueHoldOn(ctx context.Context, readingsOn func(context.Context, string) ([]dispatch.Record, error), read, account string, named bool, l meter.Logged, err error, model string, pacing paceConfig, ceiling float64, at time.Time, planWide bool) (bool, string) {
	const week = 7 * 24 * time.Hour
	of := ""
	if named {
		of = " of account " + account
	}
	if model != "" {
		// Only the refusal: no priority is below nothing.
		rs := func(ctx context.Context) ([]dispatch.Record, error) { return readingsOn(ctx, read) }
		rule := budgetRule{Readings: rs, Now: func() time.Time { return at }, Models: func(context.Context, dispatch.TaskSpec) ([]string, error) { return []string{model}, nil }, PlanWide: planWide}
		if ok, why := rule.admit(ctx, dispatch.TaskSpec{}, nil); !ok {
			why = strings.NewReplacer(", the first model of this task's ladder,", "", "; this task waits for it", "").Replace(why)
			if named {
				why = "on account " + account + ", " + why
			}
			return true, why
		}
	}
	a, known := l.Accounts[account]
	if err != nil || !known || a.At.IsZero() {
		return false, "" // nothing is known of that account: nothing is held for it
	}
	if w := a.FiveHour; ceiling > 0 && w.Utilization >= ceiling && time.Unix(w.ResetsAt, 0).After(at) {
		return true, fmt.Sprintf("the five-hour window%s is at %s, at the ceiling of %s above which only the owner's own work runs; it resets at %s",
			of, pct(w.Utilization), pct(ceiling), time.Unix(w.ResetsAt, 0).UTC().Format("15:04 UTC"))
	}
	if pacing.target == 0 {
		return false, ""
	} // only the queue waits for its weekly line
	weeks := []struct {
		name string
		w    meter.Window
	}{{"the seven-day window", a.SevenDay}}
	if own, ok := a.Own[model]; ok && model != "" {
		weeks = append(weeks, struct {
			name string
			w    meter.Window
		}{model + "'s own week", own})
	}
	for _, x := range weeks {
		reset := time.Unix(x.w.ResetsAt, 0)
		if x.w.ResetsAt == 0 || !reset.After(at) {
			continue // a window whose reset has passed is new
		}
		start := reset.Add(-week)
		line := pacing.target * float64(at.Sub(start)) / float64(week)
		if x.w.Utilization <= line || (reset.Sub(at) <= pacing.soon && x.w.Utilization < pacing.target) {
			continue
		}
		until := reset
		if x.w.Utilization < pacing.target {
			until = start.Add(time.Duration(x.w.Utilization / pacing.target * float64(week)))
		}
		return true, fmt.Sprintf("%s%s is at %s, ahead of its line to the weekly reset (%s now, %s at its reset at %s); it is expected to start about %s",
			x.name, of, pct(x.w.Utilization), pct(line), pct(pacing.target), reset.UTC().Format("2006-01-02 15:04 UTC"), until.UTC().Format("2006-01-02 15:04 UTC"))
	}
	return false, ""
}

// itemRequest is whose words an item traces to: as it was added, or, for
// one added before that was recorded, the owner's where he added it.
func itemRequest(it budget.Item) message.Request {
	switch {
	case it.Root != nil:
		return *it.Root
	case it.AddedBy == message.Owner:
		return message.OwnerToken(it.Added)
	}
	return message.Unknown("item " + it.ID + " was added by " + or(it.AddedBy, "nobody on record") + " before requests were recorded")
}
