package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"carman/internal/dispatch"
	"carman/internal/dispatch/api"
	"carman/internal/dispatch/budget"
	"carman/internal/dispatch/disk"
	"carman/internal/dispatch/maintenance"
	"carman/internal/dispatch/slots"
)

// carman top: one screen of the installation, read again every few
// seconds. It changes nothing. What it shows is topData, read by gather
// and drawn by the pane functions; `carman top --once` prints every pane
// once, as text.

// topData is one reading. Each part has an error of its own, shown in its
// pane: a part that cannot be had does not take the screen with it.
type topData struct {
	At time.Time

	Sessions    []session
	SessionsErr error

	Tasks    []api.Task // running, pending and waiting
	Calls    []call     // who called the model lately, at the proxy
	TasksErr error
	CallsErr error

	Queue    budget.View
	QueueErr error

	Held        heldAccount
	HeldErr     error
	Accounts    []accountStanding
	Advice      string
	AccountsErr error

	Spend    []spendRow
	ByLabel  []labelRow // the runs of seven days by model, effort and kind
	Reach    time.Time  // how far back the proxy's records that were read go
	SpendErr error

	Pods       []podRow
	ClusterErr []string // one line for each namespace that could not be read
	MetricsErr string

	// Slots are the node's build slots (ADR 0133); nil where
	// none are kept.
	Slots    *slots.View
	SlotsErr error

	// Maintenance is the open maintenance window (ADR
	// 0135), if one is.
	Maintenance    *maintenance.Window
	MaintenanceErr error
	// DiskHold is the hold on new sessions for disk (ADR
	// 0141), where one is in force.
	DiskHold    *disk.Held
	DiskHoldErr error

	// Harness is the harness's versions and their vetting (ADR
	// 0176); nil where the vetting is off.
	Harness    *api.HarnessView
	HarnessErr error
}

// call is one pod's calls to the model as the proxy's meter recorded them
// within callsWithin: who, on which model, since when.
type call struct {
	Agent, Pod, Model string
	// Kind and Effort are the run's, when a record says them.
	Kind, Effort string
	First, Last  time.Time
	Requests     int64
	Out          int64 // output tokens
}

// callsWithin is how lately a pod must have called the model to be shown
// as at work.
const callsWithin = 5 * time.Minute

type heldAccount struct {
	Held  string            `json:"held"`
	Since time.Time         `json:"since"`
	By    string            `json:"by"`
	Why   string            `json:"why"`
	For   map[string]string `json:"for"`
}

type usageWindow struct {
	Utilization float64   `json:"utilization"`
	ResetsAt    time.Time `json:"resets_at"`
	ReadAt      time.Time `json:"read_at"`
}

// accountStanding is an account as `dispatcher plan --json` says it.
type accountStanding struct {
	Account  string                 `json:"account"`
	Held     bool                   `json:"held"`
	Known    bool                   `json:"known"`
	FiveHour usageWindow            `json:"five_hour"`
	SevenDay usageWindow            `json:"seven_day"`
	Own      map[string]usageWindow `json:"own"`
}

type planView struct {
	Accounts []accountStanding `json:"accounts"`
	Advice   struct {
		Account string `json:"account"`
		Why     string `json:"why"`
		Switch  bool   `json:"switch"`
	} `json:"advice"`
}

// spendRow is what one agent spent: its runs' cost as they reported it,
// and its calls at the proxy.
type spendRow struct {
	Agent              string
	Today, Week        float64 // dollars, of runs that ended
	RunsToday, RunsWk  int
	ReqToday, ReqWeek  int64
	OutToday, OutWeek  int64
	anything, hasCalls bool
}

// labelRow is the runs that ended on a model, started with an effort, of
// a kind, as their records (run.usage) say; what a record does not say is
// "unknown", never guessed.
type labelRow struct {
	Model, Effort, Kind string
	Cost                float64
	Runs                int
}

type podRow struct {
	Namespace, Name, Phase string
	CPU, CPULimit          float64 // cores; a limit of 0 is none
	Mem, MemLimit          float64 // bytes
	Metered                bool
}

// gather reads everything once. kubectl and the dispatcher's client are
// run through run, so that a test can stand in for them.
func gather(ctx context.Context, c config, now time.Time, run func(ctx context.Context, env []string, argv ...string) ([]byte, error)) topData {
	d := topData{At: now}
	var wg sync.WaitGroup
	part := func(f func()) { wg.Add(1); go func() { defer wg.Done(); f() }() }

	owner, ownerErr := asOwner(c)
	get := func(path string, q url.Values, out any) error {
		if ownerErr != nil {
			return ownerErr
		}
		return owner.Do(ctx, http.MethodGet, path, q, nil, out)
	}
	events := func(typ string, n int) ([]api.Record, error) {
		var rs []api.Record
		err := get("/v1/events", url.Values{"type": {typ}, "last": {strconv.Itoa(n)}}, &rs)
		return rs, err
	}

	part(func() {
		// The sessions: with the machine's token, as carman go has them,
		// or the owner's where there is no other.
		peers, err := fetchPeers(ctx, c)
		if err != nil && ownerErr == nil {
			err = owner.Do(ctx, http.MethodGet, "/v1/peers", nil, nil, &peers)
		}
		d.Sessions, d.SessionsErr = sessions(peers), err
	})
	part(func() {
		for _, state := range []string{"running", "pending", "waiting"} {
			var ts []api.Task
			if d.TasksErr = get("/v1/tasks", url.Values{"state": {state}}, &ts); d.TasksErr != nil {
				return
			}
			d.Tasks = append(d.Tasks, ts...)
		}
	})
	part(func() {
		runs, err := events("run.usage", 1000)
		if err != nil {
			d.SpendErr, d.CallsErr = err, err
			return
		}
		seen, err := events("model.usage", 1000)
		if err != nil {
			d.SpendErr, d.CallsErr = err, err
			return
		}
		d.Spend, d.Reach = spend(runs, seen, now)
		d.ByLabel = byLabel(runs, now)
		d.Calls = calls(seen, now)
	})
	part(func() {
		if d.QueueErr = get("/v1/budget/priorities", nil, &d.Queue); d.QueueErr != nil && c.Token != "" {
			// The queue is the machine's to read too.
			cl := &api.Client{URL: c.URL, Token: c.Token, HTTP: &http.Client{Timeout: 15 * time.Second}}
			d.QueueErr = cl.Do(ctx, http.MethodGet, "/v1/budget/priorities", nil, nil, &d.Queue)
		}
	})
	part(func() { d.HeldErr = get("/v1/model/account", nil, &d.Held) })
	part(func() {
		var v api.MaintenanceView
		err := get("/v1/maintenance", nil, &v)
		if err != nil && c.Token != "" {
			// The machine's to read too.
			cl := &api.Client{URL: c.URL, Token: c.Token, HTTP: &http.Client{Timeout: 15 * time.Second}}
			err = cl.Do(ctx, http.MethodGet, "/v1/maintenance", nil, nil, &v)
		}
		var refused *api.Refused
		switch {
		case errors.As(err, &refused) && (refused.Status == http.StatusNotFound || refused.Status == http.StatusBadRequest):
			// A dispatcher that keeps none.
		case err != nil:
			d.MaintenanceErr = err
		default:
			d.Maintenance = v.Open
		}
	})
	part(func() {
		var v api.HarnessView
		err := get("/v1/harness", nil, &v)
		if err != nil && c.Token != "" {
			cl := &api.Client{URL: c.URL, Token: c.Token, HTTP: &http.Client{Timeout: 15 * time.Second}}
			err = cl.Do(ctx, http.MethodGet, "/v1/harness", nil, nil, &v)
		}
		var refused *api.Refused
		switch {
		case errors.As(err, &refused) && (refused.Status == http.StatusNotFound || refused.Status == http.StatusBadRequest):
			// The vetting is off, or the dispatcher is older.
		case err != nil:
			d.HarnessErr = err
		default:
			d.Harness = &v
		}
	})
	part(func() {
		held, err := events(disk.TypeHeld, 1)
		if err != nil || len(held) == 0 {
			d.DiskHoldErr = err
			return
		}
		released, err := events(disk.TypeReleased, 1)
		if err != nil {
			d.DiskHoldErr = err
			return
		}
		if h, ok := disk.LastHold(logRecords(held), logRecords(released)); ok {
			d.DiskHold = &h
		}
	})
	part(func() {
		var v slots.View
		err := get("/v1/slots", nil, &v)
		var refused *api.Refused
		switch {
		case errors.As(err, &refused) && refused.Status == http.StatusNotFound:
			// None kept.
		case err != nil:
			d.SlotsErr = err
		default:
			d.Slots = &v
		}
	})
	part(func() {
		// The accounts' standing is the plan's arithmetic, which is the
		// dispatcher's client's: asked for as JSON.
		argv, env, err := clientCommand(c, "top", []string{"plan", "--json"}, true, os.Environ())
		if err != nil {
			d.AccountsErr = err
			return
		}
		out, err := run(ctx, env, argv...)
		if err != nil {
			d.AccountsErr = fmt.Errorf("%s plan --json: %w", c.Dispatcher, err)
			return
		}
		var p planView
		if err := json.Unmarshal(out, &p); err != nil {
			d.AccountsErr = fmt.Errorf("the plan as the client gave it: %w", err)
			return
		}
		d.Accounts = p.Accounts
		if p.Advice.Why != "" {
			d.Advice = "account " + p.Advice.Account + ": " + p.Advice.Why
		}
	})
	part(func() { d.Pods, d.ClusterErr, d.MetricsErr = cluster(ctx, c, run) })
	wg.Wait()
	return d
}

// runCommand runs a command and gives what it printed; its own words on
// an error are the error's.
func runCommand(ctx context.Context, env []string, argv ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = env
	out, err := cmd.Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if words := strings.TrimSpace(string(ee.Stderr)); words != "" {
			return out, errors.New(lastLine(words))
		}
	}
	return out, err
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

// usageData is what a run.usage or model.usage record carries that is read here.
type usageData struct {
	Agent    string           `json:"agent"`
	Pod      string           `json:"pod"`
	Model    string           `json:"model"`
	Models   []string         `json:"models"`
	Kind     string           `json:"kind"`
	Effort   string           `json:"effort"`
	Requests int64            `json:"requests"`
	Cost     float64          `json:"cost_usd"`
	Tokens   map[string]int64 `json:"tokens"`
}

// spend adds up, by agent, what runs that ended say they cost and what
// the proxy's meter saw, today (the owner's day) and in the last seven
// days. reach is how far back the meter's records that were read go: they
// are the latest so many, and may not cover the seven days.
func spend(runs, seen []api.Record, now time.Time) (rows []spendRow, reach time.Time) {
	y, m, day := now.Date()
	today := time.Date(y, m, day, 0, 0, 0, 0, now.Location())
	week := now.Add(-7 * 24 * time.Hour)
	by := map[string]*spendRow{}
	row := func(agent string) *spendRow {
		if by[agent] == nil {
			by[agent] = &spendRow{Agent: agent}
		}
		return by[agent]
	}
	for _, r := range runs {
		var u usageData
		if json.Unmarshal(r.Data, &u) != nil || u.Agent == "" || r.Time.Before(week) {
			continue
		}
		x := row(u.Agent)
		x.Week, x.RunsWk, x.anything = x.Week+u.Cost, x.RunsWk+1, true
		if !r.Time.Before(today) {
			x.Today, x.RunsToday = x.Today+u.Cost, x.RunsToday+1
		}
	}
	for _, r := range seen {
		var u usageData
		if json.Unmarshal(r.Data, &u) != nil || u.Agent == "" {
			continue
		}
		if reach.IsZero() || r.Time.Before(reach) {
			reach = r.Time
		}
		if r.Time.Before(week) {
			continue
		}
		x := row(u.Agent)
		x.ReqWeek, x.OutWeek, x.anything, x.hasCalls = x.ReqWeek+u.Requests, x.OutWeek+u.Tokens["output_tokens"], true, true
		if !r.Time.Before(today) {
			x.ReqToday, x.OutToday = x.ReqToday+u.Requests, x.OutToday+u.Tokens["output_tokens"]
		}
	}
	for _, x := range by {
		if x.anything {
			rows = append(rows, *x)
		}
	}
	// The most spent first: by dollars, then by what the proxy saw.
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Week != b.Week {
			return a.Week > b.Week
		}
		if a.OutWeek != b.OutWeek {
			return a.OutWeek > b.OutWeek
		}
		return a.Agent < b.Agent
	})
	return rows, reach
}

// byLabel groups the last seven days' runs by the model each ended on, its
// effort and its kind, the dearest first: as `dispatcher status` does.
func byLabel(runs []api.Record, now time.Time) []labelRow {
	by := map[[3]string]*labelRow{}
	for _, r := range runs {
		var u usageData
		if json.Unmarshal(r.Data, &u) != nil || now.Sub(r.Time) > 7*24*time.Hour {
			continue
		}
		model := "unknown"
		if n := len(u.Models); n > 0 && u.Models[n-1] != "" {
			model = u.Models[n-1]
		}
		key := [3]string{model, or(u.Effort, "unknown"), or(u.Kind, "unknown")}
		if by[key] == nil {
			by[key] = &labelRow{Model: key[0], Effort: key[1], Kind: key[2]}
		}
		by[key].Cost, by[key].Runs = by[key].Cost+u.Cost, by[key].Runs+1
	}
	var rows []labelRow
	for _, x := range by {
		rows = append(rows, *x)
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Cost != b.Cost {
			return a.Cost > b.Cost
		}
		return a.Model+" "+a.Effort+" "+a.Kind < b.Model+" "+b.Effort+" "+b.Kind
	})
	return rows
}

// taskLabels are a task's kind, effort and model as the dispatcher gave
// them to its run (TASK_KIND, TASK_EFFORT, TASK_MODEL in its payload);
// "unknown" for what the task was not given.
func taskLabels(t api.Task) string {
	var p struct {
		Env map[string]string `json:"env"`
	}
	_ = json.Unmarshal(t.Payload, &p)
	l := "kind " + or(p.Env["TASK_KIND"], "unknown") + ", effort " + or(p.Env["TASK_EFFORT"], "unknown")
	if m := p.Env["TASK_MODEL"]; m != "" {
		l += ", " + m
	}
	if t.Split != "" {
		l += ", " + t.Split
	}
	return l
}

// calls are the pods that called the model within callsWithin, the one
// that began first first.
func calls(seen []api.Record, now time.Time) []call {
	by := map[string]*call{}
	for _, r := range seen {
		var u usageData
		if json.Unmarshal(r.Data, &u) != nil || u.Agent == "" {
			continue
		}
		// By agent and model: a trial's agent runs in a pod for each
		// message, and is one line.
		key := u.Agent + "\x00" + u.Model
		x := by[key]
		if x == nil {
			x = &call{Agent: u.Agent, Pod: u.Pod, Model: u.Model, First: r.Time, Last: r.Time}
			by[key] = x
		}
		if r.Time.Before(x.First) {
			x.First = r.Time
		}
		if r.Time.After(x.Last) {
			x.Last = r.Time
		}
		x.Kind, x.Effort = or(u.Kind, x.Kind), or(u.Effort, x.Effort)
		x.Requests, x.Out = x.Requests+u.Requests, x.Out+u.Tokens["output_tokens"]
	}
	var out []call
	for _, x := range by {
		if now.Sub(x.Last) <= callsWithin {
			out = append(out, *x)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].First.Equal(out[j].First) {
			return out[i].First.Before(out[j].First)
		}
		return out[i].Agent+out[i].Model < out[j].Agent+out[j].Model
	})
	return out
}

// cluster reads the pods of the installation's namespace and of the
// sandbox, and what each uses from the metrics API, with kubectl. A
// namespace that cannot be read is a line; no metrics is said once.
func cluster(ctx context.Context, c config, run func(context.Context, []string, ...string) ([]byte, error)) (pods []podRow, errs []string, noMetrics string) {
	if c.Context == "" {
		return nil, []string{"CARMAN_CONTEXT is not set: the kubectl context of the installation's cluster"}, ""
	}
	spaces := []string{c.Namespace}
	if c.Sandbox != "" && c.Sandbox != c.Namespace {
		spaces = append(spaces, c.Sandbox)
	}
	for _, ns := range spaces {
		kube := []string{c.Kubectl, "--context", c.Context, "--namespace", ns}
		out, err := run(ctx, os.Environ(), append(kube, "get", "pods", "-o", "json")...)
		if err != nil {
			errs = append(errs, fmt.Sprintf("the pods of %s: %v", ns, err))
			continue
		}
		var list struct {
			Items []struct {
				Metadata struct{ Name string }
				Status   struct{ Phase string }
				Spec     struct {
					Containers []struct {
						Resources struct{ Limits map[string]string }
					}
				}
			}
		}
		if err := json.Unmarshal(out, &list); err != nil {
			errs = append(errs, fmt.Sprintf("the pods of %s: %v", ns, err))
			continue
		}
		used := map[string][2]float64{}
		metered := false
		out, err = run(ctx, os.Environ(), append(kube, "get", "--raw", "/apis/metrics.k8s.io/v1beta1/namespaces/"+ns+"/pods")...)
		var metrics struct {
			Items []struct {
				Metadata   struct{ Name string }
				Containers []struct{ Usage map[string]string }
			}
		}
		if err == nil {
			err = json.Unmarshal(out, &metrics)
		}
		if err != nil {
			if noMetrics == "" {
				noMetrics = fmt.Sprintf("no metrics, so not what is in use: %v", err)
			}
		} else {
			metered = true
			for _, m := range metrics.Items {
				var u [2]float64
				for _, ct := range m.Containers {
					u[0] += quantity(ct.Usage["cpu"])
					u[1] += quantity(ct.Usage["memory"])
				}
				used[m.Metadata.Name] = u
			}
		}
		for _, p := range list.Items {
			row := podRow{Namespace: ns, Name: p.Metadata.Name, Phase: p.Status.Phase}
			for _, ct := range p.Spec.Containers {
				row.CPULimit += quantity(ct.Resources.Limits["cpu"])
				row.MemLimit += quantity(ct.Resources.Limits["memory"])
			}
			if u, ok := used[p.Metadata.Name]; ok && metered {
				row.CPU, row.Mem, row.Metered = u[0], u[1], true
			}
			pods = append(pods, row)
		}
	}
	if c.Sandbox == "" {
		errs = append(errs, "the sandbox is not shown: CARMAN_SANDBOX names its namespace")
	}
	return pods, errs, noMetrics
}

// quantity reads a Kubernetes quantity (250m, 2, 1500000n, 64Mi, 1Gi,
// 129M): cores or bytes. What it cannot read is 0.
func quantity(s string) float64 {
	units := []struct {
		suffix string
		by     float64
	}{{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40}, {"n", 1e-9}, {"u", 1e-6}, {"m", 1e-3}, {"k", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12}}
	by := 1.0
	for _, u := range units {
		if strings.HasSuffix(s, u.suffix) {
			s, by = strings.TrimSuffix(s, u.suffix), u.by
			break
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return v * by
}

// The panes, in the order of their numbers.
var paneNames = []string{"sessions", "running", "queue", "accounts", "spend", "cluster"}

// pane is a pane's lines, for a screen so many columns wide. cursor is
// the session the cursor is on in the sessions' pane, -1 for none.
func (d topData) pane(i int, width, cursor int) []string {
	var lines []string
	switch paneNames[i] {
	case "sessions":
		lines = d.sessionLines(cursor)
	case "running":
		lines = d.runningLines()
	case "queue":
		lines = d.queueLines()
	case "accounts":
		lines = d.accountLines()
	case "spend":
		lines = d.spendLines()
	case "cluster":
		lines = d.clusterLines()
	}
	for j, l := range lines {
		lines[j] = cut(l, width)
	}
	return lines
}

// cut shortens a line to a width, saying that it did.
func cut(l string, width int) string {
	if r := []rune(l); width > 1 && len(r) > width {
		return string(r[:width-1]) + "…"
	}
	return l
}

func problem(what string, err error) string { return what + ": not shown: " + err.Error() }

func (d topData) sessionLines(cursor int) []string {
	if d.SessionsErr != nil {
		return []string{problem("the sessions", d.SessionsErr)}
	}
	if len(d.Sessions) == 0 {
		return []string{"no session to go to"}
	}
	lines := []string{needing(d.Sessions)}
	for i, s := range d.Sessions {
		mark := "  "
		switch {
		case i == cursor:
			mark = "> "
		case s.needs():
			mark = "! "
		}
		lines = append(lines, mark+s.row(d.At))
	}
	return lines
}

// row is a session's line on the screen: as in carman go's list, with a
// long id cut to its start and without the pod, to fit a hundred columns.
func (s session) row(now time.Time) string {
	by := s.By()
	if id, ok := strings.CutPrefix(by, "session/"); ok {
		by = "session/" + short(id)
	}
	heard := ""
	if !s.Seen.IsZero() {
		heard = "heard from " + ago(now.Sub(s.Seen))
	}
	// Whose words its task traces to, first in what is not cut (ADR
	// 0127).
	if r := s.request(); r != "" {
		heard = r + prefixedBy(heard) + heard
	}
	if s.Lifecycle != nil && s.Lifecycle.Split != "" {
		heard = s.Lifecycle.Split + prefixedBy(heard) + heard
	}
	// Who opened it, in the words there is room for.
	if s.OpenedBy != "" {
		heard += prefixedBy(heard) + "opened by " + s.OpenedBy
	}
	if s.TierSettings != "" {
		heard = s.TierSettings + prefixedBy(heard) + heard
	}
	// The model its harness put it on, before who opened it: it is what
	// there is to do something about.
	switch {
	case s.Switched != "" && s.Running:
		heard = "its harness changed its model: " + s.Switched + prefixedBy(heard) + heard
	case s.models() != "":
		heard += prefixedBy(heard) + s.models()
	}
	return fmt.Sprintf("%-30s %-44s %s", cut(by, 30), cut(s.what(now), 44), heard)
}

func prefixedBy(before string) string {
	if before == "" {
		return ""
	}
	return ", "
}

func (d topData) runningLines() []string {
	var lines []string
	// An open maintenance window first: what fails now that a stop
	// explains is held, and told at its end.
	switch w := d.Maintenance; {
	case w != nil:
		lines = append(lines, fmt.Sprintf("MAINTENANCE window %s, opened by %s at %s for %s (expected %s): until %s at the latest, %s left; the notices a stop explains are held until its end",
			w.ID, w.By, w.At.In(d.At.Location()).Format("15:04"), w.Reason, strings.TrimSuffix(w.Expected, "0s"), w.End().In(d.At.Location()).Format("15:04"), span(w.End().Sub(d.At))))
	case d.MaintenanceErr != nil:
		lines = append(lines, problem("whether a maintenance window is open", d.MaintenanceErr))
	}
	if d.DiskHoldErr != nil {
		lines = append(lines, problem("the hold for disk", d.DiskHoldErr))
	} else if d.DiskHold != nil {
		waiting := 0
		for _, t := range d.Tasks {
			if t.State == "pending" && t.Reason == "admission" && disk.WaitsForDisk(t.Detail) {
				waiting++
			}
		}
		h := *d.DiskHold
		lines = append(lines, fmt.Sprintf("disk: new sessions held since %s, %d wait for disk", h.Since.UTC().Format("01-02 15:04 UTC"), waiting))
		lines = append(lines, wrapped("  as "+h.UnderWords(), "    ", 100)...)
		lines = append(lines, "  they start, in order, once it is back above "+h.AboveWords())
	}
	if d.TasksErr != nil {
		lines = append(lines, problem("the dispatcher's tasks", d.TasksErr))
	} else if len(d.Tasks) == 0 {
		lines = append(lines, "tasks of the dispatcher: none running, pending or waiting")
	} else {
		lines = append(lines, fmt.Sprintf("tasks of the dispatcher: %d", len(d.Tasks)))
		for _, t := range d.Tasks {
			l := fmt.Sprintf("  %-8s %-24s %s (%s)", t.State, t.Class, t.ID, taskLabels(t))
			if t.Attempt > 1 {
				l += fmt.Sprintf(", attempt %d", t.Attempt)
			}
			switch {
			case t.Reason == string(dispatch.ReasonAdmission) && disk.WaitsForDisk(t.Detail):
				// It waits for disk as for a place (ADR 0141).
				l += ": " + t.Detail
			case t.Reason != "":
				l += ": " + strings.TrimSpace(t.Reason+" "+t.Detail)
			}
			lines = append(lines, l)
		}
	}
	if d.CallsErr != nil {
		return append(lines, problem("who is calling the model", d.CallsErr))
	}
	if len(d.Calls) == 0 {
		return append(lines, fmt.Sprintf("calling the model in the last %s, at the proxy: nobody", span(callsWithin)))
	}
	lines = append(lines, fmt.Sprintf("calling the model in the last %s, at the proxy: %d (their kind and effort are not known there)", span(callsWithin), len(d.Calls)),
		fmt.Sprintf("  %-34s %-9s %-8s %-18s %7s %6s %7s", "AGENT", "KIND", "EFFORT", "MODEL", "FOR", "CALLS", "OUT"))
	for _, x := range d.Calls {
		lines = append(lines, fmt.Sprintf("  %-34s %-9s %-8s %-18s %7s %6d %7s", cut(x.Agent, 34), or(x.Kind, "unknown"), or(x.Effort, "unknown"),
			cut(or(strings.TrimPrefix(x.Model, "claude-"), "(none said)"), 18), d.since(x.First), x.Requests, count(x.Out)))
	}
	return lines
}

// since is how long ago a caller was first seen; one seen in the oldest
// of the records read may have begun before them.
func (d topData) since(first time.Time) string {
	if !d.Reach.IsZero() && first.Sub(d.Reach) < time.Minute {
		return ">" + span(d.At.Sub(first))
	}
	return span(d.At.Sub(first))
}

func (d topData) queueLines() []string {
	if d.QueueErr != nil {
		return []string{problem("the queue", d.QueueErr)}
	}
	if len(d.Queue.Streams) == 0 {
		return []string{"no priorities are set"}
	}
	var lines []string
	for _, st := range d.Queue.Streams {
		head := fmt.Sprintf("%s: %.0f%% of the usage; %d not done, %d done", st.Name, st.Part*100, len(st.Items), st.Done)
		if st.Name == d.Queue.Default() {
			head += " (the default)"
		}
		lines = append(lines, head)
		for _, it := range st.Items {
			l := fmt.Sprintf("  %-12s %-8s %s", it.ID, it.State, it.Title)
			var more []string
			if it.Hard {
				more = append(more, "hard")
			}
			if it.Model != "" {
				more = append(more, it.Model)
			}
			if it.Effort != "" {
				more = append(more, "effort "+it.Effort)
			}
			if it.Agent != "" {
				more = append(more, "for "+it.Agent)
			}
			if it.AddedOnBehalf() {
				more = append(more, "added by "+it.AddedByWords())
			}
			if it.Held != "" {
				more = append(more, "held: "+it.Held)
			}
			if len(more) > 0 {
				l += " [" + strings.Join(more, ", ") + "]"
			}
			lines = append(lines, l)
		}
	}
	return lines
}

func (w usageWindow) say(now time.Time) string {
	if w.ResetsAt.IsZero() {
		return "not known"
	}
	return fmt.Sprintf("%3.0f%%, resets in %s", w.Utilization*100, span(w.ResetsAt.Sub(now)))
}

func (d topData) accountLines() []string {
	var lines []string
	switch {
	case d.HeldErr != nil:
		lines = append(lines, problem("which account is held", d.HeldErr))
	case d.Held.Held == "":
		lines = append(lines, "held for everybody: not said (one account, or the proxy's own choice)")
	default:
		l := "held for everybody: " + d.Held.Held
		if !d.Held.Since.IsZero() {
			l += ", since " + clock(d.Held.Since, d.At)
		}
		if d.Held.By != "" {
			l += ", by " + d.Held.By
		}
		if d.Held.Why != "" {
			l += ": " + d.Held.Why
		}
		lines = append(lines, l)
		if len(d.Held.For) == 0 {
			lines = append(lines, "held for named agents: none")
		} else {
			var named []string
			for agent, account := range d.Held.For {
				named = append(named, agent+" on "+account)
			}
			sort.Strings(named)
			lines = append(lines, "held for named agents: "+strings.Join(named, ", "))
		}
	}
	if d.AccountsErr != nil {
		return append(lines, problem("the accounts' windows", d.AccountsErr))
	}
	for _, a := range d.Accounts {
		name := "account " + or(a.Account, "(the only one)")
		if a.Held {
			name += " (held)"
		}
		if !a.Known {
			lines = append(lines, name+": no reading yet")
			continue
		}
		lines = append(lines, name,
			"  five-hour window   "+a.FiveHour.say(d.At),
			"  seven-day window   "+a.SevenDay.say(d.At))
		var models []string
		for m := range a.Own {
			models = append(models, m)
		}
		sort.Strings(models)
		for _, m := range models {
			lines = append(lines, fmt.Sprintf("  %s, its own limit   %s", m, a.Own[m].say(d.At)))
		}
		if !a.FiveHour.ReadAt.IsZero() {
			lines = append(lines, "  read "+ago(d.At.Sub(a.FiveHour.ReadAt)))
		}
	}
	if d.Advice != "" {
		lines = append(lines, "the plan's advice: "+d.Advice)
	}
	return lines
}

func dollars(v float64, runs int) string {
	if runs == 0 {
		return "-"
	}
	return fmt.Sprintf("$%.2f", v)
}

func (d topData) spendLines() []string {
	if d.SpendErr != nil {
		return []string{problem("the spend", d.SpendErr)}
	}
	if len(d.Spend) == 0 {
		return []string{"nothing spent in the last seven days that the dispatcher's log says"}
	}
	lines := []string{"dollars: what runs that ended reported. OUT: output tokens at the proxy (sessions have no cost)"}
	if !d.Reach.IsZero() && d.At.Sub(d.Reach) < 7*24*time.Hour {
		lines = append(lines, fmt.Sprintf("OUT is of the proxy's latest records, which go back %s: less than seven days", span(d.At.Sub(d.Reach))))
	}
	lines = append(lines, fmt.Sprintf("%-34s %9s %5s %9s %5s  %8s %8s", "AGENT", "TODAY", "RUNS", "7 DAYS", "RUNS", "OUT TDY", "OUT 7D"))
	var today, week float64
	for _, x := range d.Spend {
		today, week = today+x.Today, week+x.Week
		out := func(n int64) string {
			if !x.hasCalls {
				return "-"
			}
			return count(n)
		}
		lines = append(lines, fmt.Sprintf("%-34s %9s %5d %9s %5d  %8s %8s", cut(x.Agent, 34), dollars(x.Today, x.RunsToday), x.RunsToday,
			dollars(x.Week, x.RunsWk), x.RunsWk, out(x.OutToday), out(x.OutWeek)))
	}
	lines = append(lines, fmt.Sprintf("%-34s %9s %5s %9s", "all", fmt.Sprintf("$%.2f", today), "", fmt.Sprintf("$%.2f", week)))
	if len(d.ByLabel) > 0 {
		lines = append(lines, "", "runs by model, effort and kind, last seven days:")
		for _, x := range d.ByLabel {
			lines = append(lines, fmt.Sprintf("  %s, effort %s, %s: $%.2f (%d runs)", x.Model, x.Effort, x.Kind, x.Cost, x.Runs))
		}
	}
	return lines
}

func cores(v float64) string {
	if v < 1 {
		return fmt.Sprintf("%.0fm", v*1000)
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func bytesOf(v float64) string {
	switch {
	case v >= 1<<30:
		return fmt.Sprintf("%.1fGi", v/(1<<30))
	case v >= 1<<20:
		return fmt.Sprintf("%.0fMi", v/(1<<20))
	}
	return fmt.Sprintf("%.0fKi", v/(1<<10))
}

func against(used, limit float64, metered bool, say func(float64) string) string {
	u, l := "?", "no limit"
	if metered {
		u = say(used)
	}
	if limit > 0 {
		l = say(limit)
		if metered {
			return fmt.Sprintf("%s of %s (%.0f%%)", u, l, used/limit*100)
		}
	}
	return u + " of " + l
}

func (d topData) clusterLines() []string {
	lines := append([]string{}, d.ClusterErr...)
	if d.MetricsErr != "" {
		lines = append(lines, d.MetricsErr)
	}
	ended := map[string]int{}
	var shown []podRow
	for _, p := range d.Pods {
		if p.Phase == "Succeeded" || p.Phase == "Failed" {
			ended[p.Namespace+": "+strings.ToLower(p.Phase)]++
			continue
		}
		shown = append(shown, p)
	}
	if len(shown) > 0 {
		lines = append(lines, fmt.Sprintf("%-10s %-36s %-8s %-20s %s", "NAMESPACE", "POD", "PHASE", "CPU", "MEMORY"))
	}
	for _, p := range shown {
		lines = append(lines, fmt.Sprintf("%-10s %-36s %-8s %-20s %s", cut(p.Namespace, 10), cut(p.Name, 36), p.Phase,
			against(p.CPU, p.CPULimit, p.Metered, cores), against(p.Mem, p.MemLimit, p.Metered, bytesOf)))
	}
	var kinds []string
	for k := range ended {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		lines = append(lines, fmt.Sprintf("%s, not listed: %d", k, ended[k]))
	}
	lines = append(lines, d.slotLines()...)
	if len(lines) == 0 {
		lines = append(lines, "no pods")
	}
	return lines
}

// slotLines are the build slots: how many, who holds and who waits.
func (d topData) slotLines() []string {
	if d.SlotsErr != nil {
		return []string{"build slots: " + d.SlotsErr.Error()}
	}
	if d.Slots == nil {
		return nil
	}
	held, waiting := d.Slots.Count()
	head := fmt.Sprintf("build slots: %d held of %d a node, %d waiting", held, d.Slots.Slots, waiting)
	if d.Slots.Mode != "" && d.Slots.Mode != slots.ModeOn {
		head += " (mode " + d.Slots.Mode + ")"
	}
	lines := []string{head}
	for _, l := range d.Slots.Leases {
		since := l.Asked
		if l.State == slots.Held {
			since = l.Taken
		}
		who := l.Agent
		if l.Session != "" {
			who += "/" + l.Session
		}
		mark := ""
		if !l.Overheld.IsZero() {
			mark = " past the longest hold"
		}
		lines = append(lines, fmt.Sprintf("  %-7s %-30s %-28s %s%s", l.State, cut(who, 30), cut(l.What, 28), span(d.Slots.Now.Sub(since)), mark))
	}
	return lines
}

// summary is the line above every pane: what needs the owner, what is at
// work, and the account held.
func (d topData) summary() string {
	parts := []string{d.At.Format("15:04:05")}
	if w := d.Maintenance; w != nil {
		parts = append(parts, "MAINTENANCE until "+w.End().In(d.At.Location()).Format("15:04"))
	}
	if d.SessionsErr == nil {
		parts = append(parts, needing(d.Sessions))
	}
	if d.CallsErr == nil {
		parts = append(parts, fmt.Sprintf("%d at the model", len(d.Calls)))
	}
	if d.TasksErr == nil {
		parts = append(parts, fmt.Sprintf("%d tasks", len(d.Tasks)))
	}
	if h := d.harnessWords(); h != "" {
		parts = append(parts, h)
	}
	for _, a := range d.Accounts {
		if a.Held && a.Known {
			parts = append(parts, fmt.Sprintf("%s: 5h %.0f%% %s, 7d %.0f%% %s", or(a.Account, "account"), a.FiveHour.Utilization*100, span(a.FiveHour.ResetsAt.Sub(d.At)),
				a.SevenDay.Utilization*100, span(a.SevenDay.ResetsAt.Sub(d.At))))
		}
	}
	return strings.Join(parts, " | ")
}

// frame is every pane, one after another: what --once prints.
func (d topData) frame(width int) string {
	var b strings.Builder
	b.WriteString(cut("carman top | "+d.summary(), width) + "\n")
	for i, name := range paneNames {
		fmt.Fprintf(&b, "\n== %d %s ==\n", i+1, name)
		for _, l := range d.pane(i, width, -1) {
			b.WriteString(l + "\n")
		}
	}
	return b.String()
}

// span is a length of time in a few characters: 40s, 28m, 2h28m, 5d9h.
func span(d time.Duration) string {
	switch {
	case d < 0:
		return "now"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dd%dh", int(d.Hours())/24, int(d.Hours())%24)
}

// count is a number of tokens in a few characters: 950, 15k, 1.7M.
func count(n int64) string {
	switch {
	case n >= 1e7:
		return fmt.Sprintf("%.0fM", float64(n)/1e6)
	case n >= 1e6:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1e4:
		return fmt.Sprintf("%.0fk", float64(n)/1e3)
	}
	return strconv.FormatInt(n, 10)
}

// logRecords are the API's records as the log's.
func logRecords(rs []api.Record) []dispatch.Record {
	out := make([]dispatch.Record, len(rs))
	for i, r := range rs {
		out[i] = dispatch.Record{Seq: r.Seq, Event: r.Event}
	}
	return out
}

// wrapped is s in lines of at most width columns, at spaces, the lines
// after the first led by indent.
func wrapped(s, indent string, width int) []string {
	var out []string
	cur := ""
	for _, w := range strings.Fields(s) {
		lead := ""
		if len(out) == 0 && cur == "" {
			lead = s[:len(s)-len(strings.TrimLeft(s, " "))]
		}
		switch {
		case cur == "":
			cur = lead + w
			if len(out) > 0 {
				cur = indent + w
			}
		case utf8.RuneCountInString(cur)+1+utf8.RuneCountInString(w) > width:
			out = append(out, cur)
			cur = indent + w
		default:
			cur += " " + w
		}
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

// harnessWords say the harness's versions in a few words (ADR
// 0176): the version promoted, the channel's where pods
// are behind it and for how long, and a candidate and its state.
func (d topData) harnessWords() string {
	if d.HarnessErr != nil {
		return "harness: " + d.HarnessErr.Error()
	}
	h := d.Harness
	if h == nil {
		return ""
	}
	out := "harness " + or(h.Promoted, "?")
	if r := h.Report; r != nil && r.ChannelVersion != "" && r.ChannelVersion != h.Promoted {
		out += ", " + r.Channel + " " + r.ChannelVersion
	}
	if !h.BehindSince.IsZero() {
		out += " (behind " + span(d.At.Sub(h.BehindSince)) + ")"
	}
	if c := h.Candidate; c != nil && c.Version != h.Promoted {
		out += ", candidate " + c.Version + " " + strings.ReplaceAll(c.State, "-", " ")
	}
	return out
}
