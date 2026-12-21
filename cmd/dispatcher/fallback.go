package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/meter"
	"carman/internal/modeltier"
)

// The fallback by rule's reading of a provider (ADR 0148, decision 12,
// slice C8): whether every account a tier's work may go out on refuses the
// tier's model now. The first provider's accounts are those the log knows
// where it knows several (the meter's switch and bindings send work to any
// of them), else the one held; the second's is its one account, whose
// refusals are its plan's, of every model. An account with no reading of
// the model, or one answered past a limit on extra usage, answers: nothing
// moves while one account may.

// tierRefusal is runner.Runner's Refuses: first and second read the
// providers' refusals of a model now.
func tierRefusal(set modeltier.Set, first func(ctx context.Context, model string) (runner.Refusal, bool),
	second func(ctx context.Context) (runner.Refusal, bool)) func(context.Context, string) (runner.Refusal, bool) {
	return func(ctx context.Context, tier string) (runner.Refusal, bool) {
		t, ok := set[tier]
		if !ok {
			return runner.Refusal{}, false
		}
		if providerOfTier(set, tier) == meter.ProviderCodex {
			return second(ctx)
		}
		return first(ctx, t.Model)
	}
}

// firstRefusal is the first provider's: every account the log knows, where
// it knows two or more, each by its own readings; otherwise the readings of
// the one held.
func firstRefusal(accounts func(context.Context) (meter.Logged, error), readingsOn func(context.Context, string) ([]dispatch.Record, error),
	now func() time.Time) func(context.Context, string) (runner.Refusal, bool) {
	return func(ctx context.Context, model string) (runner.Refusal, bool) {
		l, err := accounts(ctx)
		if err != nil {
			return runner.Refusal{Why: "the accounts cannot be read: " + err.Error()}, false
		}
		// Every account work of the model may go out on: those the log
		// knows, the one held, and those the bindings may place it on
		// (review of slice C8, R1); one with no reading of it answers.
		names := make([]string, 0, len(l.Accounts)+len(l.Placeable)+1)
		for n := range l.Accounts {
			names = append(names, n)
		}
		names = append(names, l.Held)
		names = append(names, l.Placeable...)
		names = append(names, l.PlaceableOf[model]...)
		names = slices.DeleteFunc(names, func(n string) bool { return n == "" })
		slices.Sort(names)
		names = slices.Compact(names)
		if len(names) < 2 {
			names = []string{""}
		}
		at := now()
		var out runner.Refusal
		whys := make([]string, 0, len(names))
		for _, n := range names {
			rs, err := readingsOn(ctx, n)
			if err != nil {
				return runner.Refusal{Why: fmt.Sprintf("account %q's readings cannot be read: %v", n, err)}, false
			}
			until, limit, refused := refusedIn(rs, model, at)
			if !refused {
				// Not refused; Why says which answers, for the rule's log.
				return runner.Refusal{Why: fmt.Sprintf("account %q of %v answers %s (%s)", n, names, model, readSaid(len(rs)))}, false
			}
			if out.Until.IsZero() || until.Before(out.Until) {
				out.Until = until
			}
			on := ""
			if n != "" {
				on = "account " + n + ": "
			}
			whys = append(whys, fmt.Sprintf("%s%s until %s", on, limit, until.UTC().Format("2006-01-02 15:04 UTC")))
		}
		out.Why = fmt.Sprintf("the model's API refuses %s on every account (%s)", model, strings.Join(whys, "; "))
		return out, true
	}
}

// secondRefusal is the second provider's: its one account's latest reading,
// of any model or none, refused until a time to come (the plan's refusal).
func secondRefusal(readings func(context.Context) ([]dispatch.Record, error), now func() time.Time) func(context.Context) (runner.Refusal, bool) {
	return func(ctx context.Context) (runner.Refusal, bool) {
		rs, err := readings(ctx)
		if err != nil || len(rs) == 0 {
			return runner.Refusal{Why: fmt.Sprintf("Codex's plan has no reading (%v)", err)}, false
		}
		var rd reading
		_ = json.Unmarshal(rs[len(rs)-1].Data, &rd)
		until, refused := rd.refusedUntil()
		if !refused || !until.After(now()) {
			return runner.Refusal{Why: "Codex's plan answers"}, false
		}
		return runner.Refusal{Until: until, Why: fmt.Sprintf("Codex's plan refuses (%s)", rd.refusedLimit())}, true
	}
}

// refusedIn says whether one account's readings, oldest first, refuse
// model now: its latest reading that speaks of it, a reading of the model
// itself or a refusal of a window every model shares (five-hour, seven-day)
// with no answer of the account after it. A refusal stands until the time
// it gave, and one with none, or one answered on extra usage, refuses
// nothing, as the admission rule has it; only an answer of another model
// says the shared windows have room.
func refusedIn(rs []dispatch.Record, model string, at time.Time) (time.Time, string, bool) {
	answered := false // an answer of another model came after: the shared windows have room
	for i := len(rs) - 1; i >= 0; i-- {
		var rd reading
		if json.Unmarshal(rs[i].Data, &rd) != nil {
			continue
		}
		until, refused := rd.refusedUntil()
		refused = refused && until.After(at) && !rd.answeredOver(rs[i].Source)
		shared := sharedWindows[rd.refusedLimit()]
		switch {
		case modeltier.SameModel(rd.Model, model):
			if refused && !(shared && answered) {
				return until, rd.refusedLimit(), true
			}
			return time.Time{}, "", false
		case refused && shared && !answered:
			return until, rd.refusedLimit(), true
		case rd.Info.Status != "rejected" && rd.Refused == nil, rd.answeredOver(rs[i].Source):
			// An answer (on extra usage too): the shared windows had room
			// then. A refusal past its time, or with none said, is no
			// answer (review of slice C8, R2).
			answered = true
		}
	}
	return time.Time{}, "", false
}

// sessionTier is the tier of the session a task starts or wakes, as its
// profile says, where the task is a session's and the records are there;
// "" otherwise. The admission rule judges such a task on that tier's
// provider, not its class's: a session the rule moved, or started on a
// tier's else, is on the else's (review of slice C8, S1).
func sessionTier(ctx context.Context, sessions *sessionRunning, task dispatch.TaskSpec) string {
	if sessions == nil {
		return ""
	}
	rec := sessions.records.Load()
	if rec == nil {
		return ""
	}
	var p struct {
		Env map[string]string `json:"env"`
	}
	if json.Unmarshal(task.Payload, &p) != nil || p.Env[runner.EnvSession] == "" || p.Env["TASK_TIER"] != "" {
		return ""
	}
	s, ok, err := rec.Session(ctx, p.Env[runner.EnvSession])
	if err != nil || !ok {
		return ""
	}
	return s.Profile.AssignedTier()
}

// ruleReadings are one account's readings for the rule, oldest first:
// every reading that names it, whenever it was taken (an account's latest
// reading is its standing, whether or not the meter has held it since),
// and, for the account held now, those that name none since it was held
// (a meter's from before readings named their account). Where no change
// of hold is recorded, a reading that names none is no account's: it
// could not make one that answers refuse (review of slice C8's late
// fixes, which found the case; the cautious way is kept). With no account
// named, the readings of the one held, as readingsOn has them.
// readingsOn itself keeps only those since the hold changed for the held
// account, so that a refusal read just before the meter moved its hold to
// an account that refuses was not seen, and the rule took it for one that
// answers (the trial of slice C8).
func ruleReadings(rs, changed []dispatch.Record, account string) []dispatch.Record {
	if account == "" {
		return sinceAccount(rs, changed)
	}
	since := map[int64]bool{}
	if len(changed) > 0 && changed[len(changed)-1].Subject == account {
		for _, r := range sinceAccount(rs, changed) {
			since[r.Seq] = true
		}
	}
	var out []dispatch.Record
	for _, r := range rs {
		if accountOf(r) == account || since[r.Seq] {
			out = append(out, r)
		}
	}
	return out
}

// readSaid says whether an account has readings, without their number:
// the rule's log says a reason once, and a count would make it new at
// each reading (review of slice C8's late fixes).
func readSaid(n int) string {
	if n == 0 {
		return "no reading of it"
	}
	return "by its latest reading"
}
