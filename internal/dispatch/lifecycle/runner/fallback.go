package runner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"carman/internal/dispatch"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
	"carman/internal/modeltier"
)

// The fallback by rule (ADR 0148, decision 12, slice C8). A tier may name
// the tier that takes its work when its provider refuses (its else, in
// the installation's definition: the owner's word for that tier, and
// nothing else makes the rule send work anywhere). The runner moves a task
// of such a tier whose session's last turn failed while every account of
// its provider refuses its model past that session's next wake, or whose
// turns were cut by errors of the model's API as often as Revive wakes a
// failed turn again; and it starts a new task of that tier on the else
// while the refusal lasts. Nothing moves where the else's provider refuses
// too, or while one account of the provider answers. Each act is recorded
// and the owner told in a line.

// Refusal is what the rule reads of a tier's provider: every account its
// work may go out on refuses the tier's model, until Until (the earliest
// reset among them; zero where none said one), Why in words. Where it does
// not refuse, Why may say why not (which account answers), for the log.
type Refusal struct {
	Until time.Time
	Why   string
}

// fallbackRecords is what the rule asks of the records beyond Records:
// the move it makes, and the first start on the else.
type fallbackRecords interface {
	MoveByRule(ctx context.Context, id, from, tier, why string) (Task, error)
	StartOnElse(ctx context.Context, id, asked, from, tier, why string) (Task, error)
}

// refusals reads each tier's provider once in a pass.
type refusals struct {
	r    *Runner
	seen map[string]*Refusal
	not  map[string]string // why a tier's provider does not refuse
}

func (r *Runner) refusals() *refusals {
	return &refusals{r: r, seen: map[string]*Refusal{}, not: map[string]string{}}
}

// of is the refusal of a tier's provider, nil where one account answers or
// nothing is known.
func (f *refusals) of(ctx context.Context, tier string) *Refusal {
	if x, ok := f.seen[tier]; ok {
		return x
	}
	var out *Refusal
	ref, refused := f.r.Refuses(ctx, tier)
	if refused {
		out = &ref
	} else {
		f.not[tier] = cmp.Or(ref.Why, "its provider answers")
	}
	f.seen[tier] = out
	return out
}

// elseNow is where work asked on tier goes by the rule now: its else and
// the refusal of its provider, or "" where it stays (the rule is off, the
// tier names no else, its provider answers, or the else's refuses too).
func (f *refusals) elseNow(ctx context.Context, tier string) (string, *Refusal) {
	if f.r.Refuses == nil || tier == "" || tier == modeltier.None {
		return "", nil
	}
	other := f.r.ModelTiers.Else(tier)
	if other == "" {
		return "", nil
	}
	ref := f.of(ctx, tier)
	if ref == nil || f.of(ctx, other) != nil {
		return "", nil
	}
	return other, ref
}

// until says a refusal's end as a reason does.
func (x Refusal) until() string {
	if x.Until.IsZero() {
		return "with no reset said"
	}
	return "until " + x.Until.UTC().Format("2006-01-02 15:04 UTC")
}

// startOnElse puts a task whose first session is to be made on its tier's
// else where the rule says so, recorded and told, and gives the task as it
// is then. Its tier is the one it asked, else its agent's entry's (where
// it names no model). Where the records refuse it (an agent whose pods do
// not run the else's harness), the task starts on its own tier, as without
// the rule, and the refusal is recorded once (fallback.held).
func (r *Runner) startOnElse(ctx context.Context, class string, t Task) Task {
	fr, ok := r.Records.(fallbackRecords)
	if r.Refuses == nil || !ok || t.Routine != "" || t.Conversation() || len(t.Sessions) > 0 {
		return t
	}
	tier := t.AssignedTier()
	if tier == "" && t.Model == "" && r.Starter != nil {
		if env, err := r.templateEnv(ctx, class); err == nil {
			tier = env["AGENT_TIER"]
		}
	}
	if t.HarnessName != "" && string(r.ModelTiers.Harness(tier)) != t.HarnessName {
		return t // an else on a replacement harness is not this task's
	}
	other, ref := r.refusals().elseNow(ctx, tier)
	if other == "" {
		return t
	}
	why := fmt.Sprintf("tier %s's provider refuses: %s", tier, ref.Why)
	u, err := fr.StartOnElse(ctx, t.ID, t.AssignedTier(), tier, other, why)
	if err != nil {
		r.fallbackHeld(ctx, t.ID, tier, other, err)
		return t
	}
	r.tellOwner(ctx, fmt.Sprintf("The dispatcher put task %s (%s) on tier %s, its tier %s's else (ADR 0148), to start there: %s, %s.",
		t.ID, clip(t.Title, 80), other, tier, ref.Why, ref.until()))
	return u
}

// FallBack moves, once a minute before Revive, each open task the rule
// says to: its session live and started, not in a turn, its last turn
// failed, its tier naming an else whose provider does not refuse, and
// either every account of its provider refusing its model past the
// session's next wake (the one Revive would make for its failed turn,
// were no limit holding it), or its turns cut by errors of the model's API
// as many times as Revive tries (Retries), so that it is moved where Revive
// would escalate it. It gives how many it moved.
func (r *Runner) FallBack(ctx context.Context) (int, error) {
	fr, ok := r.Records.(fallbackRecords)
	if r.Refuses == nil || !ok {
		return 0, nil
	}
	tasks, err := r.Records.Tasks(ctx, records.TaskFilter{})
	if err != nil {
		return 0, err
	}
	pass := r.refusals()
	n := 0
	var errs []error
	defer r.passedOnly(tasks)
	for _, t := range tasks {
		if !r.Runs(t.Agent) || t.State != records.Open || t.Routine != "" || t.Conversation() || len(t.Sessions) == 0 {
			continue
		}
		s, ok, err := r.Records.Session(ctx, t.Sessions[len(t.Sessions)-1])
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !ok || !s.Ended.IsZero() || s.Profile.Harness == "" || s.TurnFailed.IsZero() || s.Cut != "" ||
			s.Activity == records.Turn || s.FollowUp != nil || s.Attached != nil {
			continue
		}
		tier := cmp.Or(s.Profile.AssignedTier(), t.AssignedTier())
		if s.Profile.HarnessName != "" && string(r.ModelTiers.Harness(tier)) != s.Profile.HarnessName {
			continue
		}
		other, ref := pass.elseNow(ctx, tier)
		why := ""
		if other == "" && !cutOut(s) && r.ModelTiers.Else(tier) != "" {
			// A failed turn of a tier with an else that stays: said once
			// for each reason, so that an operator sees why.
			r.fallbackPassed(s.ID, fmt.Sprintf("tier %s: %s; its else %s: %s", tier, cmp.Or(pass.not[tier], "refused"),
				r.ModelTiers.Else(tier), cmp.Or(pass.not[r.ModelTiers.Else(tier)], "refused, or not read")))
		}
		switch {
		case other != "" && (ref.Until.IsZero() || ref.Until.After(nextWake(s))):
			why = fmt.Sprintf("its last turn failed and tier %s's provider refuses past its next wake: %s, %s", tier, ref.Why, ref.until())
		case cutOut(s):
			// Cut, not refused: the provider does not answer, and the
			// else's must not refuse.
			if other = r.ModelTiers.Else(tier); other == "" || tier == modeltier.None || pass.of(ctx, other) != nil {
				continue
			}
			why = fmt.Sprintf("its turns on tier %s were cut by the model's API not answering %d times in a row: %s", tier, s.TurnCuts, clip(s.TurnError, 200))
		default:
			continue
		}
		moved, err := fr.MoveByRule(ctx, t.ID, tier, other, why)
		if err != nil {
			r.fallbackHeld(ctx, t.ID, tier, other, err)
			continue
		}
		// What came of it: a session on the else, one waiting for room or
		// storage, or none (its start failed and the task was escalated).
		outcome := ""
		switch k := len(moved.Sessions); {
		case moved.State != records.Open && moved.State != records.Waiting:
			// Its next session did not start: escalated (review of slice
			// C8, F2).
			r.tellOwner(ctx, fmt.Sprintf("The dispatcher moved task %s (%s) from tier %s to %s, its else (ADR 0148), and no session started there: the task is %s%s. Why it moved: %s.",
				t.ID, clip(t.Title, 80), tier, other, moved.State, waitsOf(moved), why))
			continue
		case k > 0 && moved.Sessions[k-1] != s.ID:
			n++
			outcome = ", session " + short(moved.Sessions[k-1])
		case moved.State == records.Waiting && moved.Waits != "":
			n++
			outcome = ", its session there to start when there is room (" + clip(moved.Waits, 120) + ")"
		default:
			r.tellOwner(ctx, fmt.Sprintf("The dispatcher moved task %s (%s) from tier %s to %s, its else (ADR 0148), and no session started there: the task is %s%s. Why it moved: %s.",
				t.ID, clip(t.Title, 80), tier, other, moved.State, waitsOf(moved), why))
			continue
		}
		r.tellOwner(ctx, fmt.Sprintf("The dispatcher moved task %s (%s) from tier %s to %s%s, its else (ADR 0148): %s.",
			t.ID, clip(t.Title, 80), tier, other, outcome, why))
	}
	return n, errors.Join(errs...)
}

// nextWake is when Revive would next wake a session whose turn failed,
// were no limit holding it: its wait after the last try.
func nextWake(s Session) time.Time {
	return latest(s.TurnFailed, s.RetriedAt).Add(RetryWait(min(s.Retries, Retries-1)))
}

// cutOut says a session's turns were cut by the provider's not answering
// once and then on each of Revive's tries (TurnCuts, counted as each
// failed turn is reported; any other failure between starts it again),
// the last since its last try.
func cutOut(s Session) bool {
	if s.TurnLimited || s.TurnCuts <= Retries || s.TurnFailed.Before(s.RetriedAt) {
		return false
	}
	_, limited := message.LimitReset(s.TurnError, s.TurnFailed)
	return !limited && providerCut(s.TurnError)
}

// providerCut says the words of a turn its harness said was cut were the
// provider's not answering: a server's error (5xx), a request timed out,
// overload, a connection or stream cut. Not the task's own (a prompt too
// long, a request the API found bad, a credential refused: a 4xx), not a
// rate or limit refused (429: the meter's switch and the owner's are for
// those, and the refusal reading), and not the platform's own refusal (the
// egress proxy's words, its 402 and its 502 for a credential it has not,
// Codex's inference_hook_denied; its 502 for an API it could not reach is
// a cut): the
// first harness's "API Error: STATUS" and Codex's code, as the supervisor
// puts it in brackets after its words (review of slice C8, A1 and M2).
func providerCut(words string) bool {
	if strings.Contains(words, "the egress proxy ") && !strings.Contains(words, "the egress proxy could not reach the model's API") {
		return false
	}
	return providerSide.MatchString(words)
}

var providerSide = regexp.MustCompile(`^\s*API Error(: (5[0-9][0-9]|408)\b|: (Connection error|Request timed out|terminated|Overloaded))|\((http_connection_failed|response_stream_connection_failed|response_stream_disconnected|internal_server_error|server_overloaded|response_too_many_failed_attempts)\)`)

// fallbackHeld records, once for a task and its else, that the rule could
// not send it there, and why: the records refused (the agent's pods do not
// run the else's harness, a kind of start not built on it, the hand-overs'
// cap).
func (r *Runner) fallbackHeld(ctx context.Context, task, tier, other string, err error) {
	if r.Emit == nil {
		return
	}
	data, _ := json.Marshal(map[string]any{"task": task, "tier": tier, "else": other, "error": clip(err.Error(), 300)})
	_ = r.Emit(ctx, dispatch.Event{ID: TypeFallbackHeld + "/" + task + "/" + other, Type: TypeFallbackHeld, Source: "dispatcher", Subject: task, Data: data})
}

// TypeFallbackHeld is the rule's record of work it could not send to a
// tier's else.
const TypeFallbackHeld = "fallback.held"

// fallbackPassed logs, once for each session and reason, why the rule
// leaves a failed turn of a tier with an else where it is.
func (r *Runner) fallbackPassed(session, why string) {
	if r.Log == nil {
		return
	}
	r.passedMu.Lock()
	defer r.passedMu.Unlock()
	if r.passed == nil {
		r.passed = map[string]string{}
	}
	if r.passed[session] == why {
		return
	}
	r.passed[session] = why
	r.Log.Info("the fallback by rule leaves a failed turn where it is", "session", session, "why", why)
}

// passedOnly forgets what the log said of sessions no longer the latest
// of an open task, so that what it keeps stays small.
func (r *Runner) passedOnly(tasks []Task) {
	r.passedMu.Lock()
	defer r.passedMu.Unlock()
	if len(r.passed) == 0 {
		return
	}
	live := map[string]bool{}
	for _, t := range tasks {
		if t.State == records.Open && len(t.Sessions) > 0 {
			live[t.Sessions[len(t.Sessions)-1]] = true
		}
	}
	for s := range r.passed {
		if !live[s] {
			delete(r.passed, s)
		}
	}
}

// tellOwner tells the owner a line from the dispatcher.
func (r *Runner) tellOwner(ctx context.Context, line string) {
	if r.Tell != nil {
		// One line: nothing a title or an error says starts another.
		line = strings.Map(func(c rune) rune {
			if unicode.IsControl(c) {
				return ' '
			}
			return c
		}, line)
		_ = r.Tell(ctx, message.Owner, line)
	}
}

// waitsOf is a task's wait in words after a colon, "" where it says none.
func waitsOf(t Task) string {
	if t.Waits == "" {
		return ""
	}
	return ": " + clip(t.Waits, 160)
}
