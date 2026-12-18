package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"carman/internal/dispatch/limits"
	"carman/internal/dispatch/meter"
)

// The words the run's task is framed in, the same for every arm: where the
// repository is and what is not there. Only what is in the brief and the
// records it names is given; the frame adds no hint of an answer.
const frame = `This task is given again from an earlier day, in a place of its own. The repository {repo} is served at {mirror} (git fetches and pushes there; the code host itself, the web and the installation that first ran the task are not reachable), as it stood when the task was given. Checkouts and worktrees the brief names by a path outside /session/work are not here: make them by cloning from there, under /session/work. Branches you are asked to push go to that remote. Records of other tasks that the brief names are at its end, as they stood then.`

// briefLimit is the most a task's brief may hold in the dispatcher.
const briefLimit = 32 << 10

// prompt is the run's brief: the frame, the brief as given, and the
// records it names. Records that would take the brief over the
// dispatcher's limit are given as a file at recordsURL instead (the second
// value, empty when they fit), and the brief names it.
func prompt(c RunCase, mirror, recordsURL string) (string, string) {
	var b strings.Builder
	b.WriteString(strings.NewReplacer("{repo}", c.Repository, "{mirror}", mirror).Replace(frame))
	b.WriteString("\n\n---\n\n")
	b.WriteString(c.Brief)
	if len(c.Records) == 0 {
		return b.String(), ""
	}
	var r strings.Builder
	for _, x := range c.Records {
		r.WriteString("\n### " + x.ID + ": " + x.Title + "\n\nBrief:\n\n" + x.Brief + "\n")
		if x.Result != "" {
			r.WriteString("\nResult:\n\n" + x.Result + "\n")
		} else {
			r.WriteString("\n(not finished when this task was given)\n")
		}
	}
	const head = "\n\n---\n\nRecords this brief names (the installation's dispatcher is not reachable here):\n"
	if b.Len()+len(head)+r.Len() <= briefLimit {
		return b.String() + head + r.String(), ""
	}
	ids := make([]string, len(c.Records))
	for i, x := range c.Records {
		ids[i] = x.ID
	}
	b.WriteString("\n\n---\n\nRecords this brief names (the installation's dispatcher is not reachable here) are too long for a brief: " +
		strings.Join(ids, ", ") + ", as they stood then, are at " + recordsURL + " (fetch it with curl).\n")
	return b.String(), "# Records the brief names\n" + r.String()
}

// event is a line of `dispatcher log`: SEQ TIME TYPE SUBJECT SOURCE JSON.
type event struct {
	Time    time.Time
	Type    string
	Subject string
	Data    map[string]any
}

func readEvents(path string) ([]event, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		l := sc.Text()
		i := strings.IndexByte(l, '{')
		if i < 0 {
			continue
		}
		f := strings.Fields(l[:i])
		if len(f) < 4 {
			continue
		}
		t, _ := time.Parse(time.RFC3339, f[1])
		e := event{Time: t, Type: f[2], Subject: f[3]}
		if json.Unmarshal([]byte(l[i:]), &e.Data) != nil {
			continue
		}
		out = append(out, e)
	}
	return out, sc.Err()
}

// sessionRef is a task's session as `task show --json` gives it: an
// object with its id (or, from older records, the id alone).
type sessionRef string

func (s *sessionRef) UnmarshalJSON(b []byte) error {
	var id string
	if json.Unmarshal(b, &id) == nil {
		*s = sessionRef(id)
		return nil
	}
	var o struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return err
	}
	*s = sessionRef(o.ID)
	return nil
}

// trialTask is the run's task in the trial, as `task show --json` prints it.
type trialTask struct {
	ID        string       `json:"id"`
	Agent     string       `json:"agent"`
	State     string       `json:"state"`
	Usage     int64        `json:"usage"`
	TreeUsage int64        `json:"tree_usage"`
	Created   time.Time    `json:"created"`
	Finished  time.Time    `json:"finished"`
	Sessions  []sessionRef `json:"sessions"`
	Result    *struct {
		First  string `json:"first"`
		Report string `json:"report"`
	} `json:"result"`
	Children []trialTask `json:"children"`
}

func (t trialTask) all() []trialTask {
	out := []trialTask{t}
	for _, c := range t.Children {
		out = append(out, c.all()...)
	}
	return out
}

// collectRun makes a run's record from what the trial said of it: its
// task, its dispatcher's log over the run, the conversations of its
// sessions, and the mirror's refs after it.
func collectRun(arm Arm, c RunCase, taskPath, logPath, transcripts string, waited time.Duration, limitStops int, prices map[string]limits.Price) (Run, error) {
	var t trialTask
	if err := readJSON(taskPath, &t); err != nil {
		return Run{}, err
	}
	evs, err := readEvents(logPath)
	if err != nil {
		return Run{}, err
	}
	r := Run{Case: c.ID, Arm: arm.Name, Harness: arm.Harness, Model: arm.Model, Effort: arm.Effort, Task: t.ID,
		State: stateOf(t.State, filepath.Dir(taskPath)), Weighted: max(t.TreeUsage, t.Usage), Tokens: map[string]map[string]int64{}, DollarsByKind: map[string]float64{},
		LimitStops: limitStops}
	if t.Result != nil {
		r.Result = strings.TrimSpace(t.Result.First + "\n\n" + t.Result.Report)
	}
	tasks, sessions := map[string]bool{}, map[string]bool{}
	for _, x := range t.all() {
		tasks[x.ID] = true
		for _, s := range x.Sessions {
			sessions[string(s)] = true
		}
	}
	end := t.Finished
	for _, e := range evs {
		task, _ := e.Data["task"].(string)
		switch e.Type {
		case "lifecycle.session.turn":
			if tasks[task] || sessions[e.Subject] {
				r.Turns++
			}
		case "session.cut":
			if sessions[e.Subject] {
				r.Cuts++
			}
		case "lifecycle.task.handover":
			if tasks[e.Subject] {
				r.Handovers++
			}
		case "lifecycle.task.progress":
			if e.Subject == t.ID {
				r.Progress++
			}
		case "lifecycle.task.finished":
			if e.Subject == t.ID {
				by, _ := e.Data["by"].(string)
				if strings.HasPrefix(by, "agent/") {
					r.FinishedBy = "session"
				} else {
					r.FinishedBy = by
				}
				if end.IsZero() {
					end = e.Time
				}
			}
		case "model.usage":
			model, _ := e.Data["model"].(string)
			provider, _ := e.Data["provider"].(string)
			toks, _ := e.Data["tokens"].(map[string]any)
			if model == "" || toks == nil || !usageOf(e, sessions, t.Agent) {
				continue
			}
			if _, own := prices[model]; provider != "" && !own && !strings.Contains(r.PriceNote, model) {
				r.PriceNote += fmt.Sprintf("%s (%s) has no price of its own given (--prices): priced as the dearest known; ", model, provider)
			}
			if r.Tokens[model] == nil {
				r.Tokens[model] = map[string]int64{}
			}
			one := map[string]int64{}
			for k, v := range toks {
				if f, ok := v.(float64); ok {
					r.Tokens[model][k] += int64(f)
					one[k] = int64(f)
				}
			}
			if !arm.ownModel(model) && !slices.Contains(r.OtherModels, model) {
				r.OtherModels = append(r.OtherModels, model)
			}
			if tools, _ := e.Data["server_tool_use"].(map[string]any); tools != nil {
				for k, v := range tools {
					if f, ok := v.(float64); ok && f > 0 {
						if r.ServerTools == nil {
							r.ServerTools = map[string]int64{}
						}
						r.ServerTools[k] += int64(f)
					}
				}
			}
			r.Dollars += limits.DollarsOf(provider, model, one, prices)
			for k, d := range dollarsByKind(provider, model, one, prices) {
				r.DollarsByKind[k] += d
			}
		}
	}
	sort.Strings(r.OtherModels)
	if r.Weighted == 0 {
		for _, toks := range r.Tokens {
			r.Weighted += meter.Weighted(toks)
		}
	}
	// Its waits at the plan's limit, held through (ADR 0164): in no time,
	// each with the first call after it.
	if !end.IsZero() {
		r.LimitWaits = limitWaits(evs, tasks, end)
		firstCalls(r.LimitWaits, transcripts)
		r.WaitSeconds = waitedSeconds(r.LimitWaits)
	}
	if !end.IsZero() && !t.Created.IsZero() {
		r.WallSeconds = end.Sub(t.Created).Seconds() - waited.Seconds() - r.WaitSeconds
	}
	if transcripts != "" {
		r.Compactions = compactions(transcripts)
		// The harness's own hosted search or fetch, as its conversation
		// keeps it: the meter counts the first provider's, not Codex's
		// (review S10, re-review 2).
		for k, n := range hostedTools(transcripts) {
			if r.ServerTools == nil {
				r.ServerTools = map[string]int64{}
			}
			r.ServerTools[k] += n
		}
	}
	return r, nil
}

// usageOf says whether a record of the meter is the run's: one of its
// sessions', or its agent's (the trial is the case's alone, and the
// second harness's records name its own conversations, not the
// dispatcher's sessions); a record that names neither, any.
func usageOf(e event, sessions map[string]bool, agent string) bool {
	if a, _ := e.Data["agent"].(string); agent != "" && a != "" {
		if a == agent {
			return true
		}
	}
	ss, ok := e.Data["sessions"].([]any)
	if !ok || len(ss) == 0 {
		a, _ := e.Data["agent"].(string)
		return agent == "" || a == ""
	}
	for _, s := range ss {
		if id, _ := s.(string); sessions[id] {
			return true
		}
	}
	return false
}

// dollarsByKind is an answer's list price split by the kind of token.
func dollarsByKind(provider, model string, toks map[string]int64, prices map[string]limits.Price) map[string]float64 {
	out := map[string]float64{}
	for _, k := range []string{"input_tokens", "output_tokens", "cache_read_input_tokens"} {
		out[k] = limits.DollarsOf(provider, model, map[string]int64{k: toks[k]}, prices)
	}
	if provider != "" {
		return out
	}
	w := map[string]int64{"cache_creation_input_tokens": toks["cache_creation_input_tokens"]}
	if v, ok := toks["cache_creation.ephemeral_1h_input_tokens"]; ok {
		w["cache_creation.ephemeral_1h_input_tokens"] = v
	}
	if v, ok := toks["cache_creation.ephemeral_5m_input_tokens"]; ok {
		w["cache_creation.ephemeral_5m_input_tokens"] = v
	}
	out["cache_creation_input_tokens"] = limits.Dollars(model, w, prices)
	return out
}

// compactions counts the harness's compactions in the conversations kept:
// the first harness's boundary records, Codex's compacted items.
func compactions(dir string) int {
	n := 0
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".jsonl") {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		for sc.Scan() {
			l := sc.Text()
			if strings.Contains(l, `"subtype":"compact_boundary"`) || strings.Contains(l, `"type":"compacted"`) {
				n++
			}
		}
		return nil
	})
	return n
}

// hostedTools counts, in the conversations kept, the model provider's
// hosted tools a harness used: Codex's web_search_call items, the first
// harness's server_tool_use blocks (search, fetch).
var reHosted = regexp.MustCompile(`"type":\s*"(web_search_call|server_tool_use)"`)

func hostedTools(dir string) map[string]int64 {
	n := map[string]int64{}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".jsonl") {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		for sc.Scan() {
			for _, m := range reHosted.FindAllStringSubmatch(sc.Text(), -1) {
				n[m[1]+" (conversation)"]++
			}
		}
		return nil
	})
	return n
}

// stateOf is the run's end as the record says it: the trial's task's
// state, or escalated where the runner ended the run on its escalation
// (a file "escalated" beside the task; the task itself then cancelled, so
// that nothing worked on after the end).
func stateOf(state, dir string) string {
	if _, err := os.Stat(filepath.Join(dir, "escalated")); err == nil {
		return "escalated"
	}
	return state
}
