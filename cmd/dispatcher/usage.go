package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/api"
	"carman/internal/dispatch/meter"
)

// Usage readings in the log.
const (
	// TypeUsageObserved is a reading of the account's standing against its
	// limits; data a reading.
	TypeUsageObserved = "usage.observed"
	// TypeRunUsage is what one routine's run used (cmem routine).
	TypeRunUsage = "run.usage"
)

// reading is a usage.observed event's data: the harness's rate_limit_info
// as it came, the model that was asked, how often that model is read, and,
// when the harness refused the call for a limit, what it said.
type reading struct {
	Model string `json:"model,omitempty"`
	// Account is the account it was read on, where the proxy holds
	// several and says (ADR 0078).
	Account    string    `json:"account,omitempty"`
	EveryHours int       `json:"every_hours,omitempty"`
	Info       limitInfo `json:"rate_limit_info"`
	Refused    *refusal  `json:"refused,omitempty"`
	// Code is the answer's HTTP status, where the proxy read it; Over
	// says the answer was given past a limit, on extra usage.
	Code int  `json:"code,omitempty"`
	Over bool `json:"over,omitempty"`
}

// limitInfo is the part of the harness's rate_limit_info read here. The
// top-level fields describe the limit that binds the call; the windows are
// every window the response named.
type limitInfo struct {
	Status        string            `json:"status"`
	ResetsAt      float64           `json:"resetsAt"`
	RateLimitType string            `json:"rateLimitType"`
	Utilization   *float64          `json:"utilization"`
	Windows       map[string]window `json:"unifiedWindows"`
	// Whether the account has extra usage, paid for apart from the plan
	// (allowed: the API answers past a limit), as the proxy's readings
	// and the harness's both say it.
	OverageStatus string `json:"overageStatus"`
}

type window struct {
	Utilization float64 `json:"utilization"`
	ResetsAt    float64 `json:"resetsAt"` // epoch seconds
	Status      string  `json:"status,omitempty"`
}

// refusal is what the harness said when it refused a call for a limit.
type refusal struct {
	Limit    string  `json:"limit,omitempty"`     // rateLimitType, or the harness's kind of error
	ResetsAt float64 `json:"resets_at,omitempty"` // epoch seconds; 0 when it said none that could be read
	Message  string  `json:"message,omitempty"`
}

func epoch(sec float64) time.Time {
	s, frac := math.Modf(sec)
	return time.Unix(int64(s), int64(frac*1e9)).UTC()
}

func (w window) resets() time.Time { return epoch(w.ResetsAt) }

// sharedWindows are the plan's windows every model draws on. Any other
// window, or a binding limit of another type (seven_day_opus, a per-model
// bucket), is a model's own.
var sharedWindows = map[string]bool{"five_hour": true, "seven_day": true}

// windowName says a window's name as a person would: five_hour is "the
// five-hour window".
func windowName(n string) string {
	return "the " + strings.ReplaceAll(n, "_", "-") + " window"
}

func sortedWindows(ws map[string]window) []string {
	names := make([]string, 0, len(ws))
	for n := range ws {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// TypeModelAccount is recorded when the account whose credential the proxy
// holds is changed (its subject is the account's name): an installation may
// have more than one, and a reading taken on one says nothing of another.
const TypeModelAccount = "model.account"

// accountOf is the account a reading says it is of; none when it says none.
func accountOf(r dispatch.Record) string {
	var rd struct {
		Account string `json:"account"`
	}
	_ = json.Unmarshal(r.Data, &rd)
	return rd.Account
}

// firstNamed is where in the log readings begin to say which account they
// are of: the place of the first that does, and whether any does. From
// there a reading that says none is not the held account's by default: the
// meter says the account of every answer it reads, and what says none is
// the reading job's own word of an answer the meter read too, of whichever
// account that job's session went out on (ADR
// 0088).
func firstNamed(rs []dispatch.Record) (int64, bool) {
	for _, r := range rs {
		if accountOf(r) != "" {
			return r.Seq, true
		}
	}
	return 0, false
}

// sinceAccount is the readings of the account held, taken since the
// account was last changed: those that say they are of it, and, where no
// reading yet says which account it is of, those that say none.
func sinceAccount(rs, changed []dispatch.Record) []dispatch.Record {
	if len(changed) == 0 {
		return rs
	}
	at, held := changed[len(changed)-1].Seq, changed[len(changed)-1].Subject
	from, named := firstNamed(rs)
	var out []dispatch.Record
	for _, r := range rs {
		if r.Seq <= at {
			continue
		}
		if n := accountOf(r); (n != "" && n != held) || (n == "" && named && r.Seq > from) {
			continue
		}
		out = append(out, r)
	}
	return out
}

// ofAccount is the readings that say they are of one account, whenever
// they were taken: for an account the proxy does not hold, which sessions
// bound to it go out on (ADR 0088).
func ofAccount(rs []dispatch.Record, account string) []dispatch.Record {
	var out []dispatch.Record
	for _, r := range rs {
		if accountOf(r) == account {
			out = append(out, r)
		}
	}
	return out
}

// latestByModel is the newest reading of each model among records in the
// log's order (oldest first).
func latestByModel(rs []dispatch.Record) map[string]dispatch.Record {
	out := map[string]dispatch.Record{}
	for _, r := range rs {
		var rd reading
		_ = json.Unmarshal(r.Data, &rd)
		out[rd.Model] = r
	}
	return out
}

// latestShared is the newest record whose reading has the shared windows,
// with their resets: a refusal's reading names the windows without them.
func latestShared(rs []dispatch.Record) (dispatch.Record, reading, bool) {
	for i := len(rs) - 1; i >= 0; i-- {
		var rd reading
		if json.Unmarshal(rs[i].Data, &rd) != nil {
			continue
		}
		for n, w := range rd.Info.Windows {
			if sharedWindows[n] && w.ResetsAt > 0 {
				return rs[i], rd, true
			}
		}
	}
	return dispatch.Record{}, reading{}, false
}

// refusedUntil is when a reading says its model is refused until, if it
// says so: zero when it is not refused or names no time.
// answeredOver says a reading whose standing is rejected was of an answer
// all the same: the account was past a limit and the API answered on
// extra usage. The proxy says so; of its readings from before it did, one
// it did not mark as refused (a 429) was an answer.
func (rd reading) answeredOver(source string) bool {
	if rd.Over || (rd.Code/100 == 2 && rd.Info.Status == "rejected") {
		return true
	}
	return rd.Code == 0 && rd.Refused == nil && rd.Info.Status == "rejected" && strings.HasPrefix(source, "meter/")
}

func (rd reading) refusedUntil() (time.Time, bool) {
	if rd.Refused != nil {
		if rd.Refused.ResetsAt > 0 {
			return epoch(rd.Refused.ResetsAt), true
		}
		return time.Time{}, true
	}
	if rd.Info.Status == "rejected" {
		if rd.Info.ResetsAt > 0 {
			return epoch(rd.Info.ResetsAt), true
		}
		return time.Time{}, true
	}
	return time.Time{}, false
}

func (rd reading) refusedLimit() string {
	if rd.Refused != nil && rd.Refused.Limit != "" {
		return rd.Refused.Limit
	}
	if rd.Info.RateLimitType != "" {
		return rd.Info.RateLimitType
	}
	return "a usage limit"
}

// budgetRule is the admission rule (DISPATCHER_ADMISSION_*). A task whose
// class's ladder starts with a model the latest reading of it says is
// refused until a time to come is held until then, whatever its priority:
// a run would only meet the same refusal and wait or stop. A task whose
// priority is below Below is held while the latest reading of the shared
// windows has one at or above Above that has not yet reset. A shared
// reading older than MaxAge, or none, is unknown, and unknown admits; a
// refusal stands until the time it gave. With Mode "curve" a window is
// held against its line to Target at its reset instead of Above (ADR
// 0060, pace.go).
type budgetRule struct {
	Below    int
	Above    float64
	Mode     string // "threshold" (or empty), or "curve"
	Target   float64
	Soon     time.Duration
	MaxAge   time.Duration
	Readings func(ctx context.Context) ([]dispatch.Record, error)
	// ReadingsOf, when set, is asked in place of Readings for a task whose
	// ladder is known, with its first model: where sessions are bound to
	// accounts, the readings of the account a session of that model goes
	// out on.
	ReadingsOf func(ctx context.Context, model string) ([]dispatch.Record, error)
	// Models is the ladder a task starts with, first model first; nil, or an error,
	// and no model is looked at.
	Models func(ctx context.Context, task dispatch.TaskSpec) ([]string, error)
	// Judged, when set and it names more than one account, is every
	// account a session of the task's first model may be placed on, each
	// with its readings (ADR 0108): the task is admitted when
	// one of them would admit it. Otherwise ReadingsOf or Readings.
	Judged func(ctx context.Context, model string) ([]accountReadings, error)
	Now    func() time.Time
	// PlanWide: a refusal is the plan's, of every model, as the second
	// provider's are (Codex's limits are its plan's windows; ADR 0148,
	// slice C6): the latest reading of any model says whether the first
	// model of a ladder is refused.
	PlanWide bool
}

// providerRule is the admission rule per provider (ADR 0148, slice C6): a
// task whose first attempt is on a tier of the second harness is judged by
// second, on that provider's readings alone (its refusals the plan's, of
// every model), and every other task by first, on none of them.
type providerRule struct {
	first, second budgetRule
	// Provider is the provider of a task's first attempt: "" the first's.
	Provider func(ctx context.Context, task dispatch.TaskSpec) string
}

func (p providerRule) admit(ctx context.Context, task dispatch.TaskSpec, running []dispatch.TaskSpec) (bool, string) {
	provider := ""
	if p.Provider != nil {
		provider = p.Provider(ctx, task)
	}
	if provider == "" {
		return p.first.admit(ctx, task, running)
	}
	ok, why := p.second.admit(ctx, task, running)
	if !ok {
		why = "on " + providerName(provider) + ", " + why
	}
	return ok, why
}

// accountReadings is one account's readings, by its name.
type accountReadings struct {
	Account  string
	Readings []dispatch.Record
}

func (b budgetRule) admit(ctx context.Context, task dispatch.TaskSpec, _ []dispatch.TaskSpec) (bool, string) {
	var ladder []string
	if b.Models != nil {
		if l, err := b.Models(ctx, task); err == nil && len(l) > 0 {
			ladder = l
		}
	}
	now := time.Now()
	if b.Now != nil {
		now = b.Now()
	}
	if b.Judged != nil {
		first := ""
		if len(ladder) > 0 {
			first = ladder[0]
		}
		if on, err := b.Judged(ctx, first); err == nil && len(on) > 1 {
			// Several accounts a session may go to: one with room admits it.
			// An account the rule would judge on nothing read in MaxAge
			// admits only where none has more: nothing known is no room.
			fresh := func(a accountReadings) bool { return b.fresh(a.Readings, ladder, now) }
			read := slices.ContainsFunc(on, fresh)
			whys := make([]string, 0, len(on))
			for _, a := range on {
				if read && len(a.Readings) == 0 {
					whys = append(whys, "account "+a.Account+": no reading of it, and it is not counted while another's is known")
					continue
				}
				if read && !fresh(a) {
					whys = append(whys, "account "+a.Account+": no reading of it lately, and it is not counted while another's is known")
					continue
				}
				ok, why := b.admitOn(task, ladder, a.Readings, now)
				if ok {
					return true, ""
				}
				whys = append(whys, "account "+a.Account+": "+why)
			}
			return false, "no account a session may be placed on would admit it: " + strings.Join(whys, "; ")
		}
	}
	var rs []dispatch.Record
	var err error
	if b.ReadingsOf != nil && len(ladder) > 0 {
		rs, err = b.ReadingsOf(ctx, ladder[0])
	} else {
		rs, err = b.Readings(ctx)
	}
	if err != nil {
		return true, ""
	}
	return b.admitOn(task, ladder, rs, now)
}

// fresh says the rule judges one account's readings on a window read
// within MaxAge: the shared windows' latest reading (threshold), or any
// window the curve reads.
func (b budgetRule) fresh(rs []dispatch.Record, ladder []string, now time.Time) bool {
	if b.Mode == "curve" {
		for _, p := range paces(rs, now, b.Target) {
			if (p.Model == "" || len(ladder) > 0 && p.Model == ladder[0]) && now.Sub(p.ReadAt) <= b.MaxAge {
				return true
			}
		}
		return false
	}
	r, _, ok := latestShared(rs)
	return ok && now.Sub(r.Time) <= b.MaxAge
}

// admitOn is the rule on one account's readings.
func (b budgetRule) admitOn(task dispatch.TaskSpec, ladder []string, rs []dispatch.Record, now time.Time) (bool, string) {
	if len(rs) == 0 {
		return true, ""
	}
	if b.PlanWide {
		// The plan's refusal is of every model: judged whatever the ladder
		// says, a task whose class names none too.
		var rd reading
		_ = json.Unmarshal(rs[len(rs)-1].Data, &rd)
		if until, refused := rd.refusedUntil(); refused && until.After(now) {
			return false, fmt.Sprintf("the plan's limit (%s) is reached until %s; this task waits for it", rd.refusedLimit(), until.Format("2006-01-02 15:04 UTC"))
		}
	} else if len(ladder) > 0 {
		if r, ok := latestByModel(rs)[ladder[0]]; ok {
			var rd reading
			_ = json.Unmarshal(r.Data, &rd)
			if until, refused := rd.refusedUntil(); refused && until.After(now) {
				if rd.answeredOver(r.Source) {
					// Not refused: answered, and paid for apart from the plan.
					return false, fmt.Sprintf("%s, the first model of this task's ladder, is past its limit (%s) and answered only on extra usage until %s; this task waits for it",
						ladder[0], rd.refusedLimit(), until.Format("2006-01-02 15:04 UTC"))
				}
				return false, fmt.Sprintf("%s, the first model of this task's ladder, is refused (%s) until %s; this task waits for it",
					ladder[0], rd.refusedLimit(), until.Format("2006-01-02 15:04 UTC"))
			}
		}
	}
	if task.Priority >= b.Below {
		return true, ""
	}
	if b.Mode == "curve" {
		return b.curve(rs, ladder, now)
	}
	r, rd, ok := latestShared(rs)
	if !ok || now.Sub(r.Time) > b.MaxAge {
		return true, ""
	}
	for _, n := range sortedWindows(rd.Info.Windows) {
		w := rd.Info.Windows[n]
		if sharedWindows[n] && w.Utilization >= b.Above && w.resets().After(now) {
			return false, fmt.Sprintf("%s is at %.0f%% and resets at %s; this task can wait",
				windowName(n), w.Utilization*100, w.resets().Format("15:04 UTC"))
		}
	}
	return true, ""
}

// windowLine is one usage window as of now. A window whose reset has
// passed since the reading has reset, and its old percentage is not shown.
func windowLine(n string, w window, now time.Time) string {
	at := w.resets().Format("2006-01-02 15:04 UTC")
	if !w.resets().After(now) {
		return fmt.Sprintf("  %-22s reset at %s, %s ago; no reading since", windowName(n), at, now.Sub(w.resets()).Round(time.Minute))
	}
	return fmt.Sprintf("  %-22s %3.0f%%, resets %s (in %s)", windowName(n), w.Utilization*100, at, w.resets().Sub(now).Round(time.Minute))
}

// modelLines is each model's standing by its latest reading, most
// constrained first: refused, then those with a limit of their own (the
// fullest first), then the rest. A reading older than its model's
// schedule allows says so.
func modelLines(latest map[string]dispatch.Record, now time.Time) []string {
	type line struct {
		rank int
		used float64
		name string
		text string
	}
	var ls []line
	for model, r := range latest {
		var rd reading
		_ = json.Unmarshal(r.Data, &rd)
		name := model
		if name == "" {
			name = "(no model named)"
		}
		l := line{rank: 3, name: name}
		var own []string
		for _, n := range sortedWindows(rd.Info.Windows) {
			w := rd.Info.Windows[n]
			if sharedWindows[n] || !w.resets().After(now) {
				continue
			}
			own = append(own, fmt.Sprintf("%s %.0f%%, resets %s", strings.ReplaceAll(n, "_", "-"), w.Utilization*100, w.resets().Format("2006-01-02 15:04 UTC")))
			l.used = max(l.used, w.Utilization)
		}
		if t := rd.Info.RateLimitType; t != "" && !sharedWindows[t] && rd.Info.Windows[t] == (window{}) && rd.Info.Utilization != nil && epoch(rd.Info.ResetsAt).After(now) {
			own = append(own, fmt.Sprintf("%s %.0f%%, resets %s", strings.ReplaceAll(t, "_", "-"), *rd.Info.Utilization*100, epoch(rd.Info.ResetsAt).Format("2006-01-02 15:04 UTC")))
			l.used = max(l.used, *rd.Info.Utilization)
		}
		until, refused := rd.refusedUntil()
		switch {
		case refused && (until.IsZero() || until.After(now)):
			l.rank = 0
			when := "with no time given to reset"
			if !until.IsZero() {
				when = fmt.Sprintf("until %s (in %s)", until.Format("2006-01-02 15:04 UTC"), until.Sub(now).Round(time.Minute))
			}
			l.text = fmt.Sprintf("REFUSED: %s, %s", rd.refusedLimit(), when)
			if rd.answeredOver(r.Source) {
				// Not refused: the API answered, past the limit.
				l.text = fmt.Sprintf("OVER ITS LIMIT, answered on extra usage: %s, %s", rd.refusedLimit(), when)
			}
			if rd.Refused != nil && rd.Refused.Message != "" {
				l.text += fmt.Sprintf(`; "%s"`, rd.Refused.Message)
			}
		case refused:
			l.rank = 2
			l.text = fmt.Sprintf("was refused (%s) until %s, which has passed; no reading since", rd.refusedLimit(), until.Format("2006-01-02 15:04 UTC"))
		case len(own) > 0:
			l.rank = 1
			l.text = "allowed; its own limit: " + strings.Join(own, "; ")
		default:
			l.text = "allowed"
		}
		every := time.Duration(max(rd.EveryHours, 1)) * time.Hour
		age := now.Sub(r.Time)
		if strings.HasPrefix(r.Source, "meter/") {
			// Read from an answer at the proxy: the job reads it again
			// once it is older than the job's period.
			l.text += fmt.Sprintf(" (seen at the proxy %s ago)", age.Round(time.Minute))
		} else if age > every+time.Hour {
			l.text += fmt.Sprintf(" (read %s ago, OLD: it is read every %s)", age.Round(time.Minute), every)
		} else {
			l.text += fmt.Sprintf(" (read %s ago)", age.Round(time.Minute))
		}
		ls = append(ls, l)
	}
	sort.Slice(ls, func(i, j int) bool {
		if ls[i].rank != ls[j].rank {
			return ls[i].rank < ls[j].rank
		}
		if ls[i].used != ls[j].used {
			return ls[i].used > ls[j].used
		}
		return ls[i].name < ls[j].name
	})
	width := 0
	for _, l := range ls {
		width = max(width, len(l.name))
	}
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = fmt.Sprintf("    %-*s  %s", width, l.name, l.text)
	}
	return out
}

// usageLines is the account's standing: the shared windows once, from the
// latest reading that has them, then each model's.
func usageLines(rs []dispatch.Record, now time.Time) []string {
	if len(rs) == 0 {
		return []string{"usage: no reading yet"}
	}
	var out []string
	if r, rd, ok := latestShared(rs); ok {
		out = append(out, fmt.Sprintf("usage, as read %s ago (%s):", now.Sub(r.Time).Round(time.Minute), r.Time.UTC().Format("2006-01-02 15:04 UTC")))
		for _, n := range sortedWindows(rd.Info.Windows) {
			if sharedWindows[n] {
				out = append(out, windowLine(n, rd.Info.Windows[n], now))
			}
		}
	} else {
		out = append(out, "usage: no reading has the shared windows")
	}
	if l := extraUsageLine(rs, now); l != "" {
		out = append(out, l)
	}
	out = append(out, "  models, most constrained first:")
	return append(out, modelLines(latestByModel(rs), now)...)
}

// extraUsage is what the readings say of an account's extra usage: the
// latest word on whether it has it (allowed, rejected, or nothing said),
// and the limits it is past now and answered on all the same, by each
// model's latest reading.
func extraUsage(rs []dispatch.Record, now time.Time) (status string, past []pastLimit) {
	for _, r := range rs {
		var rd reading
		if json.Unmarshal(r.Data, &rd) == nil && rd.Info.OverageStatus != "" {
			status = rd.Info.OverageStatus
		}
	}
	return status, limitsAt(rs, now, true)
}

// refusedKinds splits refused limits into those of a shared window and
// those of a model's own week.
func refusedKinds(all []pastLimit) (shared, own []pastLimit) {
	for _, p := range all {
		if strings.HasSuffix(p.Limit, "'s own limit") {
			own = append(own, p)
		} else {
			shared = append(shared, p)
		}
	}
	return shared, own
}

// refusedLimits are the limits an account is at now and refused for (not
// answered on extra usage), until a time to come, by each model's latest
// reading. A refusal that names no reset says nothing of now.
func refusedLimits(rs []dispatch.Record, now time.Time) []pastLimit {
	return limitsAt(rs, now, false)
}

// limitsAt are the limits each model's latest reading says the account is
// at: those answered all the same (over), or those refused.
func limitsAt(rs []dispatch.Record, now time.Time, over bool) (at []pastLimit) {
	seen := map[string]bool{}
	for _, r := range latestByModel(rs) {
		var rd reading
		_ = json.Unmarshal(r.Data, &rd)
		until, refused := rd.refusedUntil()
		if !refused || rd.answeredOver(r.Source) != over || (!until.IsZero() && !until.After(now)) || (!over && until.IsZero()) {
			continue
		}
		p := pastLimit{Limit: strings.ReplaceAll(rd.refusedLimit(), "_", "-"), Until: until}
		if !sharedWindows[rd.refusedLimit()] {
			p.Limit = rd.Model + "'s own limit"
		}
		if !seen[p.String()] {
			seen[p.String()] = true
			at = append(at, p)
		}
	}
	sort.Slice(at, func(i, j int) bool { return at[i].String() < at[j].String() })
	return at
}

// pastLimit is a limit an account is past and answered on all the same,
// on extra usage, or is at and refused for, and until when (its reset),
// if the answer said.
type pastLimit struct {
	Limit string    `json:"limit"`
	Until time.Time `json:"until,omitzero"`
}

func (p pastLimit) String() string {
	if p.Until.IsZero() {
		return p.Limit
	}
	return p.Limit + " until " + p.Until.UTC().Format("01-02 15:04 UTC")
}

// pastLimits says them in words.
func pastLimits(past []pastLimit) string {
	out := make([]string, len(past))
	for i, p := range past {
		out[i] = p.String()
	}
	return strings.Join(out, "; ")
}

// extraUsageLine says it in a line of the standing, or nothing where the
// readings say nothing of it.
func extraUsageLine(rs []dispatch.Record, now time.Time) string {
	status, past := extraUsage(rs, now)
	switch {
	case len(past) > 0:
		return "  EXTRA USAGE IN USE (paid for apart from the plan): past " + pastLimits(past) + ", and answered all the same"
	case status == "allowed" || status == "allowed_warning":
		return "  extra usage: allowed (past a limit the API answers all the same, paid for apart from the plan)"
	case status != "":
		return "  extra usage: " + status + " (past a limit the API refuses)"
	}
	return ""
}

// readingsKept is how many readings are looked back over for each model's
// latest: a day of hourly readings of a dozen models.
const readingsKept = 300

// standing prints the account's standing: the shared windows and each
// model's, when each resets, and what runs cost lately, by agent.
func standing(ctx context.Context, c *api.Client) error {
	last, err := meter.LastOfFirst(readingsKept, func(n int) ([]api.Record, error) { return eventsOf(ctx, c, TypeUsageObserved, n) },
		func(r api.Record) []byte { return r.Data })
	if err != nil {
		return err
	}
	now := time.Now()
	rs := make([]dispatch.Record, len(last))
	for i, r := range last {
		rs[i] = dispatch.Record{Seq: r.Seq, Event: r.Event}
	}
	var account []api.Record
	if err := c.Do(ctx, http.MethodGet, "/v1/events", url.Values{"type": {TypeModelAccount}, "last": {"1"}}, nil, &account); err != nil {
		return err
	}
	if len(account) > 0 {
		a := account[len(account)-1]
		fmt.Printf("model account: %s, since %s; readings from before are of another account and are left out\n", a.Subject, a.Time.UTC().Format("2006-01-02 15:04 UTC"))
		all := rs
		rs = sinceAccount(rs, []dispatch.Record{{Seq: a.Seq, Event: a.Event}})
		defer func() {
			// The other accounts, by the readings that say they are
			// theirs: the usage reading's own request to each, and
			// whatever else went out on them.
			others := map[string][]dispatch.Record{}
			for _, r := range all {
				var rd reading
				if json.Unmarshal(r.Data, &rd) == nil && rd.Account != "" && rd.Account != a.Subject && r.Seq > a.Seq {
					others[rd.Account] = append(others[rd.Account], r)
				}
			}
			for _, n := range sortedKeys(others) {
				fmt.Printf("account %s, not the one held for everybody; by its own answers (the usage reading's, and whatever went out on it):\n", n)
				for _, l := range usageLines(others[n], now) {
					fmt.Println("  " + l)
				}
			}
		}()
	}
	for _, l := range usageLines(rs, now) {
		fmt.Println(l)
	}
	if pc, err := paceSettings(); err == nil {
		for _, l := range paceLines(rs, now, pc.target) {
			fmt.Println(l)
		}
	}
	var runs []api.Record
	if err := c.Do(ctx, http.MethodGet, "/v1/events", url.Values{"type": {TypeRunUsage}, "last": {"2000"}}, nil, &runs); err != nil {
		return err
	}
	type sum struct {
		cost float64
		n    int
	}
	five, seven := map[string]*sum{}, map[string]*sum{}
	for _, r := range runs {
		var u struct {
			Agent string  `json:"agent"`
			Cost  float64 `json:"cost_usd"`
		}
		_ = json.Unmarshal(r.Data, &u)
		if u.Agent == "" {
			u.Agent = r.Subject
		}
		for _, p := range []struct {
			m   map[string]*sum
			ago time.Duration
		}{{five, 5 * time.Hour}, {seven, 7 * 24 * time.Hour}} {
			if now.Sub(r.Time) <= p.ago {
				if p.m[u.Agent] == nil {
					p.m[u.Agent] = &sum{}
				}
				p.m[u.Agent].cost += u.Cost
				p.m[u.Agent].n++
			}
		}
	}
	for _, p := range []struct {
		name string
		m    map[string]*sum
	}{{"last five hours", five}, {"last seven days", seven}} {
		total := 0.0
		var parts []string
		for _, a := range slices.Sorted(maps.Keys(p.m)) {
			total += p.m[a].cost
			parts = append(parts, fmt.Sprintf("%s $%.2f (%d runs)", a, p.m[a].cost, p.m[a].n))
		}
		if len(parts) == 0 {
			parts = []string{"no runs"}
		}
		fmt.Printf("  runs, %s: $%.2f: %s\n", p.name, total, strings.Join(parts, ", "))
	}
	for _, l := range runsByLabel(now, runs) {
		fmt.Println(l)
	}
	// The runs the harness put on another model than the one asked for.
	for _, l := range runsSwitched(now, runs) {
		fmt.Println(l)
	}
	var seen []api.Record
	if err := c.Do(ctx, http.MethodGet, "/v1/events", url.Values{"type": {meter.TypeModelUsage}, "last": {"2000"}}, nil, &seen); err != nil {
		return err
	}
	for _, l := range modelStanding(now, runs, seen) {
		fmt.Println(l)
	}
	var limits meter.Standing
	if err := c.Do(ctx, http.MethodGet, "/v1/meter/standing", nil, nil, &limits); err != nil {
		return err
	}
	if len(limits.Agents) > 0 {
		for _, l := range limitLines(limits) {
			fmt.Println(l)
		}
	}
	return nil
}

// A refusal for a limit, in the harness's words, and the reset it names
// (as cmem routine reads them). Seen for real: "You've hit your individual
// spend limit · … · your Fable limit resets 6pm (UTC)".
var (
	usageLimit = regexp.MustCompile(`(?i)(hit|reached) your [a-z ]*limit|usage limit|spend limit`)
	limitReset = regexp.MustCompile(`(?i)resets\s+(?:at\s+)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)?\s*\(UTC\)`)
)

// resetIn is the next time of day a harness's message gives for a reset,
// or zero when it gives none that can be read.
func resetIn(text string, now time.Time) time.Time {
	m := limitReset.FindStringSubmatch(text)
	if m == nil {
		return time.Time{}
	}
	hour, _ := strconv.Atoi(m[1])
	minute, _ := strconv.Atoi(m[2])
	switch strings.ToLower(m[3]) {
	case "pm":
		hour = hour%12 + 12
	case "am":
		hour %= 12
	}
	now = now.UTC()
	t := time.Date(now.Year(), now.Month(), now.Day(), hour%24, minute, 0, 0, time.UTC)
	if !t.After(now) {
		t = t.Add(24 * time.Hour)
	}
	return t
}

// observation is what one harness stream says of the limits.
type observation struct {
	info    json.RawMessage // the last rate_limit_event's, or the refusal's
	cost    float64
	refused *refusal
}

// readStream reads a harness's stream-json output: the last
// rate_limit_event's rate_limit_info, the result's cost, and whether the
// call was refused for a limit. A refusal is seen in the assistant message
// that wraps the API's error (api_error usage_limit_reached, its
// api_error_params.rate_limit_info rejected), in a rejected
// rate_limit_event beside a failed result, or in the words of a failed
// result or error message.
func readStream(r io.Reader, now time.Time) (observation, error) {
	var (
		o                 observation
		last, refusedInfo json.RawMessage
		apiError, errText string
		failed, sawError  bool
		resultText        string
	)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var l struct {
			Type       string          `json:"type"`
			Info       json.RawMessage `json:"rate_limit_info"`
			Cost       float64         `json:"total_cost_usd"`
			IsError    bool            `json:"is_error"`
			Result     string          `json:"result"`
			Error      string          `json:"error"`
			IsAPIError bool            `json:"is_api_error_message"`
			APIError   string          `json:"api_error"`
			Params     struct {
				Info json.RawMessage `json:"rate_limit_info"`
			} `json:"api_error_params"`
			Message struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue
		}
		switch l.Type {
		case "rate_limit_event":
			last = l.Info
		case "assistant":
			if l.Error == "" && !l.IsAPIError && l.APIError == "" {
				continue
			}
			sawError = true
			if l.APIError != "" {
				apiError = l.APIError
			}
			if len(l.Params.Info) > 0 && string(l.Params.Info) != "null" {
				refusedInfo = l.Params.Info
			}
			for _, c := range l.Message.Content {
				if c.Type == "text" && c.Text != "" {
					errText = c.Text
				}
			}
		case "result":
			o.cost = l.Cost
			failed = l.IsError
			resultText = l.Result
		}
	}
	if err := sc.Err(); err != nil {
		return observation{}, err
	}
	statusOf := func(raw json.RawMessage) (li limitInfo) {
		_ = json.Unmarshal(raw, &li)
		return li
	}
	text := errText
	if text == "" || (!usageLimit.MatchString(text) && usageLimit.MatchString(resultText)) {
		text = resultText
	}
	lastInfo, refInfo := statusOf(last), statusOf(refusedInfo)
	refused := apiError == "usage_limit_reached" || refInfo.Status == "rejected" ||
		((failed || sawError) && (usageLimit.MatchString(text) || lastInfo.Status == "rejected"))
	if refused {
		rf := &refusal{Message: strings.TrimSpace(text)}
		if len(rf.Message) > 300 {
			rf.Message = rf.Message[:300] + "…"
		}
		for _, li := range []limitInfo{refInfo, lastInfo} {
			if li.Status != "rejected" {
				continue
			}
			if rf.Limit == "" {
				rf.Limit = li.RateLimitType
			}
			if rf.ResetsAt == 0 {
				rf.ResetsAt = li.ResetsAt
			}
		}
		if rf.Limit == "" {
			rf.Limit = apiError
		}
		if rf.ResetsAt == 0 {
			if t := resetIn(text, now); !t.IsZero() {
				rf.ResetsAt = float64(t.Unix())
			}
		}
		o.refused = rf
		o.info = last
		if o.info == nil {
			o.info = refusedInfo
		}
		return o, nil
	}
	if last == nil {
		if failed || sawError {
			return o, fmt.Errorf("the harness failed, not for a limit, and gave no rate_limit_event: %s", strings.TrimSpace(text))
		}
		return o, errors.New("the harness's stream has no rate_limit_event")
	}
	o.info = last
	return o, nil
}

// observe records one reading: the harness's stream on stdin, emitted as
// usage.observed through the client's role (the agent's). A refusal for a
// limit is a reading, recorded with what the harness said.
func observe(ctx context.Context, c *api.Client, flags map[string][]string) error {
	model := one(flags, "model", "")
	o, err := readStream(os.Stdin, time.Now())
	if err != nil {
		return fmt.Errorf("%s: %w", model, err)
	}
	every, _ := strconv.Atoi(one(flags, "every", "0"))
	ev := map[string]any{"model": model, "rate_limit_info": o.info, "cost_usd": o.cost}
	if every > 0 {
		ev["every_hours"] = every
	}
	if o.refused != nil {
		ev["refused"] = o.refused
	}
	data, _ := json.Marshal(ev)
	if err := c.Do(ctx, http.MethodPost, "/v1/events", nil, api.EmitRequest{Type: TypeUsageObserved, Source: "usage-reading", Subject: model, Data: data}, nil); err != nil {
		return err
	}
	var rd reading
	_ = json.Unmarshal(data, &rd)
	var parts []string
	if until, refused := rd.refusedUntil(); refused {
		when := "no reset given"
		if !until.IsZero() {
			when = "until " + until.Format("2006-01-02 15:04 UTC")
		}
		parts = append(parts, fmt.Sprintf("REFUSED (%s), %s", rd.refusedLimit(), when))
	}
	for _, n := range sortedWindows(rd.Info.Windows) {
		w := rd.Info.Windows[n]
		when := "no reset given"
		if w.ResetsAt > 0 {
			when = "resets " + w.resets().Format("2006-01-02 15:04 UTC")
		}
		parts = append(parts, fmt.Sprintf("%s %.0f%% (%s)", n, w.Utilization*100, when))
	}
	fmt.Printf("recorded usage.observed for %s: %s; the reading cost $%.4f\n", model, strings.Join(parts, ", "), o.cost)
	return nil
}

// dueModels are the models to read this hour, from USAGE_MODELS
// (MODEL=HOURS,...): a model read every n hours is read in the hours whose
// number, plus an offset of its own from its name, is a multiple of n, so
// that the less frequent readings spread over the day.
func dueModels(spec string, hour int) ([]string, error) {
	var due []string
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		model, hours, ok := strings.Cut(part, "=")
		n, err := strconv.Atoi(hours)
		if !ok || err != nil || n < 1 || model == "" {
			return nil, fmt.Errorf("USAGE_MODELS: %q is not MODEL=HOURS", part)
		}
		h := fnv.New32a()
		h.Write([]byte(model))
		// USAGE_ALL: every model now, whatever the hour (a reading taken
		// by hand, or after the account at the proxy was changed).
		if os.Getenv("USAGE_ALL") != "" || (hour+int(h.Sum32()%uint32(n)))%n == 0 {
			due = append(due, model+"="+hours)
		}
	}
	return due, nil
}

// tokenKinds are the kinds of token a run reports and the proxy records,
// as the model's API names them, with a short name for a line.
var tokenKinds = [][2]string{
	{"input_tokens", "in"}, {"output_tokens", "out"},
	{"cache_creation_input_tokens", "cache write"}, {"cache_read_input_tokens", "cache read"},
}

type tokens map[string]int64

func (t tokens) add(o map[string]int64) {
	for _, k := range tokenKinds {
		t[k[0]] += o[k[0]]
	}
}

func (t tokens) String() string {
	var parts []string
	for _, k := range tokenKinds {
		parts = append(parts, fmt.Sprintf("%s %s", k[1], count(t[k[0]])))
	}
	return strings.Join(parts, ", ")
}

func count(n int64) string {
	switch {
	case n >= 10_000_000:
		return fmt.Sprintf("%.0fM", float64(n)/1e6)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 10_000:
		return fmt.Sprintf("%.0fk", float64(n)/1e3)
	}
	return strconv.FormatInt(n, 10)
}

// agrees says whether a run's own count and the proxy's are the same, to
// within a token in a thousand.
func agrees(run, seen tokens) bool {
	for _, k := range tokenKinds {
		a, b := run[k[0]], seen[k[0]]
		d := a - b
		if d < 0 {
			d = -d
		}
		if d > max(a, b)/1000 {
			return false
		}
	}
	return true
}

func (t tokens) total() int64 {
	var n int64
	for _, k := range tokenKinds {
		n += t[k[0]]
	}
	return n
}

// differs says what kind of difference there is between a run's own count
// and the proxy's record of its pod, and whether that kind is known: one
// that follows from how the run's count was made (its basis, as the run
// says it: whole, results, stream, or nothing for a run recorded before
// runs said), and not from a fault. The proxy's record is the one to trust.
func differs(run, seen tokens, basis string, finished bool) (kind string, known bool) {
	more := ""
	if r, s := run.total(), seen.total(); s > r && r > 0 {
		if pct := float64(s-r) / float64(r) * 100; pct < 1 {
			more = "under 1% more"
		} else {
			more = fmt.Sprintf("%.0f%% more", pct)
		}
	}
	over := false
	for _, k := range tokenKinds {
		if a, b := run[k[0]], seen[k[0]]; a > b && a-b > max(a, b)/1000 {
			over = true
		}
	}
	switch {
	case over:
		return "the run counted more than the proxy saw: the proxy's record of this pod is not whole", false
	case run.total() == 0 && !finished:
		return "the run was cut short and counted nothing; the proxy's record is what it used", true
	case run.total() == 0:
		return "the run counted nothing; the proxy's record is what it used", true
	case basis == "stream":
		return "the run was cut short: it counted what its stream had shown, and the proxy saw " + more, true
	case basis == "whole":
		return "the harness counted every call it made, and the proxy saw " + more + ": a request the harness gave up on, or another process in the pod", false
	case run.total()*2 < seen.total():
		return "counted the old way, from the last result alone: the harness went on after an earlier result, and this is the last part only", true
	}
	return "counted the old way, from the result's own usage, which leaves out a subagent's calls and the harness's small ones: the proxy saw " + more, true
}

// runLabels are a run's labels as its record (run.usage) has them: the
// model it ended on, the effort it was started with and its kind. One the
// record does not say reads "unknown": a record from before runs said
// them, or a run nothing told. It is never guessed.
type runLabels struct {
	Model, Effort, Kind string
}

func labelsOf(data json.RawMessage) (runLabels, float64) {
	var u struct {
		Models []string `json:"models"`
		Effort string   `json:"effort"`
		Kind   string   `json:"kind"`
		Cost   float64  `json:"cost_usd"`
	}
	_ = json.Unmarshal(data, &u)
	l := runLabels{Model: "unknown", Effort: or(u.Effort, "unknown"), Kind: or(u.Kind, "unknown")}
	if len(u.Models) > 0 && u.Models[len(u.Models)-1] != "" {
		l.Model = u.Models[len(u.Models)-1]
	}
	return l, u.Cost
}

// runsByLabel is the last seven days' runs by model, effort and kind, the
// dearest first: what a view groups spend by. The same labels are on each
// run.usage record of GET /v1/events?type=run.usage.
func runsByLabel(now time.Time, runs []api.Record) []string {
	type sum struct {
		cost float64
		n    int
	}
	by := map[runLabels]*sum{}
	for _, r := range runs {
		if now.Sub(r.Time) > 7*24*time.Hour {
			continue
		}
		l, cost := labelsOf(r.Data)
		if by[l] == nil {
			by[l] = &sum{}
		}
		by[l].cost += cost
		by[l].n++
	}
	if len(by) == 0 {
		return nil
	}
	keys := slices.SortedFunc(maps.Keys(by), func(a, b runLabels) int {
		if c := cmp.Compare(by[b].cost, by[a].cost); c != 0 {
			return c
		}
		return cmp.Compare(a.Model+" "+a.Effort+" "+a.Kind, b.Model+" "+b.Effort+" "+b.Kind)
	})
	out := []string{"  runs by model, effort and kind, last seven days:"}
	for _, k := range keys {
		out = append(out, fmt.Sprintf("    %s, effort %s, %s: $%.2f (%d runs)", k.Model, k.Effort, k.Kind, by[k].cost, by[k].n))
	}
	return out
}

// runsSwitched are the last seven days' runs in which the harness changed
// the model by itself, or would have and was not allowed to (ADR
// 0090), the latest first: each by its agent and
// kind, with what its record says. Nothing where there were none.
func runsSwitched(now time.Time, runs []api.Record) []string {
	var out []string
	for i := len(runs) - 1; i >= 0; i-- {
		r := runs[i]
		if now.Sub(r.Time) > 7*24*time.Hour {
			continue
		}
		var u struct {
			Agent    string   `json:"agent"`
			Routine  string   `json:"routine"`
			Switched []string `json:"switched"`
			Held     []string `json:"switch_refused"`
		}
		if json.Unmarshal(r.Data, &u) != nil || len(u.Switched)+len(u.Held) == 0 {
			continue
		}
		what := strings.Join(u.Switched, "; ")
		if len(u.Held) > 0 {
			if what != "" {
				what += "; "
			}
			what += "the harness would have changed the model from " + strings.Join(u.Held, ", ") + " and was not allowed to"
		}
		out = append(out, fmt.Sprintf("    %s %s %s: %s", r.Time.UTC().Format("01-02 15:04"), or(u.Agent, "routine"), u.Routine, what))
		if len(out) == 8 {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return append([]string{"  runs whose model the harness changed by itself, or would have, last seven days:"}, out...)
}

// modelStanding is what the egress proxy saw of the model (ADR 0050), by
// agent, beside what the runs said of themselves: model.usage records are
// the proxy's, run.usage the runs'. A run is set against the proxy's
// record of the pod it ran in; where they differ, both are shown with the
// kind of difference it is (differs), and DISAGREES is kept for a kind
// that is not known. The proxy's record of a pod comes a few minutes after
// its last request.
func modelStanding(now time.Time, runs, seen []api.Record) []string {
	type use struct {
		tokens   tokens
		requests int64
		refused  int64
	}
	five, seven := map[string]*use{}, map[string]*use{}
	byPod := map[string]tokens{}
	lastSeen := map[string]time.Time{}
	var refused int64
	refusedFrom := map[string]bool{}
	for _, r := range seen {
		var u struct {
			Agent    string           `json:"agent"`
			Pod      string           `json:"pod"`
			Requests int64            `json:"requests"`
			Refused  int64            `json:"refused"`
			Address  string           `json:"address"`
			Tokens   map[string]int64 `json:"tokens"`
		}
		_ = json.Unmarshal(r.Data, &u)
		if now.Sub(r.Time) > 7*24*time.Hour {
			continue
		}
		if u.Agent == "" {
			refused += u.Refused
			refusedFrom[u.Address] = true
			continue
		}
		for _, p := range []struct {
			m   map[string]*use
			ago time.Duration
		}{{five, 5 * time.Hour}, {seven, 7 * 24 * time.Hour}} {
			if now.Sub(r.Time) <= p.ago {
				if p.m[u.Agent] == nil {
					p.m[u.Agent] = &use{tokens: tokens{}}
				}
				p.m[u.Agent].tokens.add(u.Tokens)
				p.m[u.Agent].requests += u.Requests
			}
		}
		if u.Pod != "" {
			if byPod[u.Pod] == nil {
				byPod[u.Pod] = tokens{}
			}
			byPod[u.Pod].add(u.Tokens)
			if r.Time.After(lastSeen[u.Pod]) {
				lastSeen[u.Pod] = r.Time
			}
		}
	}
	var out []string
	if len(seen) == 0 {
		return []string{"  model use at the proxy: no record (agent.modelCredential is pod, or nothing has asked yet)"}
	}
	for _, p := range []struct {
		name string
		m    map[string]*use
	}{{"last five hours", five}, {"last seven days", seven}} {
		var parts []string
		for _, a := range slices.Sorted(maps.Keys(p.m)) {
			parts = append(parts, fmt.Sprintf("%s (%s; %d requests)", a, p.m[a].tokens, p.m[a].requests))
		}
		if len(parts) == 0 {
			parts = []string{"none"}
		}
		out = append(out, fmt.Sprintf("  model use at the proxy, %s: %s", p.name, strings.Join(parts, "; ")))
	}
	if refused > 0 {
		out = append(out, fmt.Sprintf("  refused at the proxy, last seven days: %d requests, from %s (no agent's pod)",
			refused, strings.Join(slices.Sorted(maps.Keys(refusedFrom)), ", ")))
	}
	// Runs, by the pod they ran in, against the proxy's record of it.
	type run struct {
		agent    string
		routines []string
		tokens   tokens
		ended    time.Time
		basis    string // the least whole of its runs'
		finished bool
	}
	whole := map[string]int{"": 0, "whole": 1, "results": 2, "stream": 3}
	pods := map[string]*run{}
	for _, r := range runs {
		var u struct {
			Agent   string           `json:"agent"`
			Pod     string           `json:"pod"`
			Routine string           `json:"routine"`
			Tokens  map[string]int64 `json:"tokens"`
			Ended   time.Time        `json:"ended"`
			Basis   string           `json:"basis"`
			Outcome string           `json:"outcome"`
		}
		_ = json.Unmarshal(r.Data, &u)
		if u.Pod == "" || now.Sub(r.Time) > 7*24*time.Hour {
			continue
		}
		if pods[u.Pod] == nil {
			pods[u.Pod] = &run{agent: u.Agent, tokens: tokens{}, basis: u.Basis, finished: true}
		}
		p := pods[u.Pod]
		// A run recorded before runs said how they counted (no basis) is
		// the old way, whatever a later run in the pod says.
		if u.Basis == "" || (p.basis != "" && whole[u.Basis] > whole[p.basis]) {
			p.basis = u.Basis
		}
		if u.Outcome == "not finished" {
			p.finished = false
		}
		p.routines = append(p.routines, u.Routine)
		p.tokens.add(u.Tokens)
		if u.Ended.After(p.ended) {
			p.ended = u.Ended
		}
	}
	agree, unseen, knownKind, unknown := 0, 0, 0, 0
	var differ []string
	for _, name := range slices.Sorted(maps.Keys(pods)) {
		p := pods[name]
		s, ok := byPod[name]
		switch {
		case !ok && now.Sub(p.ended) < 5*time.Minute:
			differ = append(differ, fmt.Sprintf("    %s (%s: %s): ended %s ago; the proxy's record of it is not in yet",
				name, p.agent, strings.Join(p.routines, ", "), now.Sub(p.ended).Round(time.Second)))
		case !ok:
			unseen++
		case agrees(p.tokens, s):
			agree++
		default:
			note := ""
			if now.Sub(lastSeen[name]) < 5*time.Minute {
				note = " (the proxy's record may not be complete yet)"
			}
			kind, known := differs(p.tokens, s, p.basis, p.finished)
			word := "DISAGREES"
			if known {
				word = "differs"
				knownKind++
			} else {
				unknown++
			}
			differ = append(differ, fmt.Sprintf("    %s (%s: %s) %s%s: %s\n      the run says  %s\n      the proxy saw %s",
				name, p.agent, strings.Join(p.routines, ", "), word, note, kind, p.tokens, s))
		}
	}
	if len(pods) > 0 {
		line := fmt.Sprintf("  runs against the proxy's record, last seven days: %d agree", agree)
		if knownKind > 0 {
			line += fmt.Sprintf(", %d differ in a way that is known", knownKind)
		}
		if unknown > 0 {
			line += fmt.Sprintf(", %d DISAGREE", unknown)
		}
		if unseen > 0 {
			line += fmt.Sprintf(", %d ran where the proxy recorded nothing (before ADR 0050, or with the credential in the pod)", unseen)
		}
		out = append(out, line)
		out = append(out, differ...)
	}
	return out
}
