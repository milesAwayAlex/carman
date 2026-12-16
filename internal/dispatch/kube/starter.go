package kube

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"carman/internal/dispatch"
)

// What a Job the dispatcher made carries. The annotations hold the exact
// task and attempt; the labels, which allow only some characters, a form of
// them to select by.
const (
	AnnotationTask    = "dispatcher/task"
	AnnotationAttempt = "dispatcher/attempt"
	AnnotationClass   = "dispatcher/class"
	LabelTask         = "dispatcher/task"
	LabelAttempt      = "dispatcher/attempt"
)

// Payload is what a task's payload may say about its Job: environment
// variables for its first container, whose names start with TASK_, and
// arguments added after the template's own. It cannot replace anything the
// template sets.
type Payload struct {
	Env  map[string]string `json:"env,omitempty"`
	Args []string          `json:"args,omitempty"`
}

var (
	envName  = regexp.MustCompile(`^TASK_[A-Z0-9_]{1,60}$`)
	reserved = map[string]bool{"TASK_ID": true, "TASK_ATTEMPT": true, "TASK_CLASS": true, "TASK_WAKE": true}
)

// ParsePayload reads a task's payload and refuses what a Job may not be given.
func ParsePayload(raw json.RawMessage) (Payload, error) {
	var p Payload
	if len(raw) == 0 || string(raw) == "null" {
		return p, nil
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("%w: payload: %v", dispatch.ErrInvalid, err)
	}
	if len(p.Env) > 32 || len(p.Args) > 16 {
		return p, fmt.Errorf("%w: payload: at most 32 variables and 16 arguments", dispatch.ErrInvalid)
	}
	for k, v := range p.Env {
		if !envName.MatchString(k) || reserved[k] {
			return p, fmt.Errorf("%w: payload: a variable's name is TASK_ and capitals, and not one the dispatcher sets; got %q", dispatch.ErrInvalid, k)
		}
		if len(v) > 4096 {
			return p, fmt.Errorf("%w: payload: %s is longer than 4096 bytes", dispatch.ErrInvalid, k)
		}
	}
	for _, a := range p.Args {
		if len(a) > 1024 {
			return p, fmt.Errorf("%w: payload: an argument is longer than 1024 bytes", dispatch.ErrInvalid)
		}
	}
	return p, nil
}

var notName = regexp.MustCompile(`[^a-z0-9-]+`)

// JobName is the name of an attempt's Job: the task's ID and the attempt's
// number when the ID is already a valid name, and otherwise as much of it as
// is valid with a hash of the whole, so that two attempts never share a name.
func JobName(taskID string, number int) string {
	suffix := "-" + strconv.Itoa(number)
	clean := strings.Trim(notName.ReplaceAllString(strings.ToLower(taskID), "-"), "-")
	if clean != "" && clean == taskID && len(clean)+len(suffix) <= 63 && !strings.Contains(clean, "--") {
		return clean + suffix
	}
	sum := sha256.Sum256([]byte(taskID))
	hash := "x" + hex.EncodeToString(sum[:])[:8]
	if room := 63 - len(suffix) - len(hash) - 1; len(clean) > room {
		clean = strings.TrimRight(clean[:room], "-")
	}
	if clean == "" {
		return hash + suffix
	}
	return clean + "-" + hash + suffix
}

// labelValue is a form of s that a label may hold.
func labelValue(s string) string {
	v := regexp.MustCompile(`[^A-Za-z0-9._-]+`).ReplaceAllString(s, "-")
	if len(v) > 63 {
		sum := sha256.Sum256([]byte(s))
		v = v[:54] + "-" + hex.EncodeToString(sum[:])[:8]
	}
	return strings.Trim(v, "-._")
}

// Starter starts an attempt as a Job made from the job template of the
// CronJob its task's class names. It is idempotent by attempt: the Job is
// named for the attempt, and finding it there is success.
type Starter struct {
	Client *Client
	// Scheduled are the classes the dispatcher starts on a schedule. Their
	// CronJobs must be suspended, or the cluster would start them on its
	// own as well: a start of one that is not is refused.
	Scheduled map[string]bool
	// Amend, when set, is given every Job before it is made, and may
	// change it: the session runner puts a session's volume and frozen
	// profile on the Job of a wake. An error means the attempt did not
	// start.
	Amend func(ctx context.Context, a dispatch.Attempt, job map[string]any) error
	// KeepFinished, when more than 0, is how long in seconds the
	// installation keeps a finished run (agent.keepFinishedSeconds): every
	// Job the dispatcher makes is removed by the cluster that long after
	// it ends, or sooner where its template says so. A Job of the
	// dispatcher's has no owner, so no CronJob's history limit prunes it;
	// its pod keeps its image on the node for as long as it is kept (ADR
	// new-finished-pods-ttl).
	KeepFinished int64
}

var _ dispatch.Starter = (*Starter)(nil)

func (s *Starter) Start(ctx context.Context, a dispatch.Attempt) error {
	name := JobName(a.Task.ID, a.Number)
	var existing object
	err := s.Client.do(ctx, http.MethodGet, s.Client.path("jobs")+"/"+name, nil, &existing)
	if err == nil {
		return s.same(existing, a, name)
	}
	if !IsStatus(err, http.StatusNotFound) {
		return err
	}
	job, err := s.job(ctx, a, name)
	if err != nil {
		return err
	}
	err = s.Client.do(ctx, http.MethodPost, s.Client.path("jobs"), job, nil)
	if IsStatus(err, http.StatusConflict) {
		if err := s.Client.do(ctx, http.MethodGet, s.Client.path("jobs")+"/"+name, nil, &existing); err != nil {
			return err
		}
		return s.same(existing, a, name)
	}
	return err
}

// same says whether the Job found under the attempt's name is the attempt's.
func (s *Starter) same(job object, a dispatch.Attempt, name string) error {
	if job.Metadata.Annotations[AnnotationAttempt] != a.Name {
		return fmt.Errorf("a job named %s exists and is not attempt %s's", name, a.Name)
	}
	return nil
}

// Check says whether a task could be started: its class names a CronJob
// here and its payload is one a Job may be given.
func (s *Starter) Check(ctx context.Context, t dispatch.TaskSpec) error {
	if _, err := ParsePayload(t.Payload); err != nil {
		return err
	}
	_, _, err := s.template(ctx, t.Class)
	return err
}

// CheckSuspended says whether a class can be scheduled: its CronJob is
// here, and suspended, so that only the dispatcher starts it.
func (s *Starter) CheckSuspended(ctx context.Context, class string) error {
	_, suspended, err := s.template(ctx, class)
	if err == nil && !suspended {
		err = fmt.Errorf("the CronJob %s is not suspended, so the cluster starts it on its own schedule as well", class)
	}
	return err
}

// Models is the ladder of models task's Job starts with, first model first:
// that of the first routine the Job runs (its CronJob's first argument, or
// else the payload's), which is CMEM_ROUTINE_MODELS_ROUTINE (the name in
// capitals, _ for -) where the CronJob's first container sets one, and else
// its CMEM_ROUTINE_MODELS (ADR 0062). A run for a message runs no routine
// and starts with the latter. None when the CronJob gives none.
func (s *Starter) Models(ctx context.Context, task dispatch.TaskSpec) ([]string, error) {
	tmpl, _, err := s.template(ctx, task.Class)
	if err != nil {
		return nil, err
	}
	containers, _ := dig(tmpl, "spec", "template", "spec", "containers").([]any)
	if len(containers) == 0 {
		return nil, nil
	}
	c, _ := containers[0].(map[string]any)
	var p Payload
	_ = json.Unmarshal(task.Payload, &p)
	routine := ""
	if args, _ := c["args"].([]any); len(args) > 0 {
		routine = fmt.Sprint(args[0])
	} else if len(p.Args) > 0 {
		routine = p.Args[0]
	}
	if p.Env["TASK_MESSAGE"] != "" {
		routine = ""
	}
	own := ""
	if routine != "" {
		own = "CMEM_ROUTINE_MODELS_" + strings.ToUpper(strings.ReplaceAll(routine, "-", "_"))
	}
	var class, mine []string
	env, _ := c["env"].([]any)
	for _, e := range env {
		m, _ := e.(map[string]any)
		switch m["name"] {
		case "CMEM_ROUTINE_MODELS":
			class = splitModels(fmt.Sprint(m["value"]))
		case own:
			mine = splitModels(fmt.Sprint(m["value"]))
		}
	}
	if own != "" && len(mine) > 0 {
		return mine, nil
	}
	return class, nil
}

// Tier is the tier a task's first attempt is asked for, where a tier is
// named, by which what plans knows whose windows hold it (ADR 0148, slice
// C6): its payload's TASK_TIER (a message's, a queue item's); none where
// its payload names a model (TASK_MODEL); else, for a routine with a
// ladder of its own, that ladder's tier (AGENT_TIER_ROUTINE); else the
// first rung of its class's ladder as written (CMEM_ROUTINE_LADDER, which
// the chart gives where a rung is a tier of the second harness), else its
// class's own tier (AGENT_TIER). "" where none is named: a model alone,
// the first harness's.
func (s *Starter) Tier(ctx context.Context, task dispatch.TaskSpec) (string, error) {
	var p Payload
	_ = json.Unmarshal(task.Payload, &p)
	switch {
	case p.Env["TASK_TIER"] != "":
		return p.Env["TASK_TIER"], nil
	case p.Env["TASK_MODEL"] != "":
		return "", nil
	}
	tmpl, _, err := s.template(ctx, task.Class)
	if err != nil {
		return "", err
	}
	containers, _ := dig(tmpl, "spec", "template", "spec", "containers").([]any)
	if len(containers) == 0 {
		return "", nil
	}
	c, _ := containers[0].(map[string]any)
	routine := ""
	if args, _ := c["args"].([]any); len(args) > 0 {
		routine = fmt.Sprint(args[0])
	} else if len(p.Args) > 0 {
		routine = p.Args[0]
	}
	if p.Env["TASK_MESSAGE"] != "" {
		routine = ""
	}
	env := map[string]string{}
	list, _ := c["env"].([]any)
	for _, e := range list {
		m, _ := e.(map[string]any)
		if n, ok := m["name"].(string); ok {
			if v, ok := m["value"]; ok {
				env[n] = fmt.Sprint(v)
			}
		}
	}
	if routine != "" {
		key := strings.ToUpper(strings.ReplaceAll(routine, "-", "_"))
		if len(splitModels(env["CMEM_ROUTINE_MODELS_"+key])) > 0 {
			return env["AGENT_TIER_"+key], nil
		}
	}
	if written := splitModels(env["CMEM_ROUTINE_LADDER"]); len(written) > 0 {
		return written[0], nil
	}
	return env["AGENT_TIER"], nil
}

func splitModels(v string) []string {
	var out []string
	for _, model := range strings.Split(v, ",") {
		if model = strings.TrimSpace(model); model != "" {
			out = append(out, model)
		}
	}
	return out
}

func (s *Starter) template(ctx context.Context, class string) (map[string]any, bool, error) {
	var cj map[string]any
	err := s.Client.do(ctx, http.MethodGet, s.Client.path("cronjobs")+"/"+class, nil, &cj)
	if IsStatus(err, http.StatusNotFound) {
		return nil, false, fmt.Errorf("%w: no template: there is no CronJob %q in namespace %s", dispatch.ErrInvalid, class, s.Client.Namespace)
	}
	if err != nil {
		return nil, false, err
	}
	if !s.Client.Selects(stringMap(dig(cj, "metadata", "labels"))) {
		return nil, false, fmt.Errorf("%w: no template: the CronJob %q is not this dispatcher's (%s)", dispatch.ErrInvalid, class, s.Client.Selector)
	}
	tmpl, _ := dig(cj, "spec", "jobTemplate").(map[string]any)
	if tmpl == nil {
		return nil, false, fmt.Errorf("the CronJob %s has no job template", class)
	}
	suspended, _ := dig(cj, "spec", "suspend").(bool)
	return tmpl, suspended, nil
}

// job is the Job for an attempt: the template's metadata and spec as they
// are, with the task's labels, annotations, variables and arguments added.
func (s *Starter) job(ctx context.Context, a dispatch.Attempt, name string) (map[string]any, error) {
	p, err := ParsePayload(a.Task.Payload)
	if err != nil {
		return nil, err
	}
	tmpl, suspended, err := s.template(ctx, a.Task.Class)
	if err != nil {
		return nil, err
	}
	if s.Scheduled[a.Task.Class] && !suspended {
		return nil, fmt.Errorf("not starting %s: the dispatcher schedules it, and its CronJob is not suspended, so the cluster starts it as well", a.Task.Class)
	}
	meta, _ := tmpl["metadata"].(map[string]any)
	spec, _ := tmpl["spec"].(map[string]any)
	if spec == nil {
		return nil, fmt.Errorf("the CronJob %s's job template has no spec", a.Task.Class)
	}
	labels := map[string]any{LabelTask: labelValue(a.Task.ID), LabelAttempt: strconv.Itoa(a.Number)}
	annotations := map[string]any{AnnotationTask: a.Task.ID, AnnotationAttempt: a.Name, AnnotationClass: a.Task.Class}
	jobMeta := map[string]any{
		"name":        name,
		"namespace":   s.Client.Namespace,
		"labels":      merge(meta["labels"], labels),
		"annotations": merge(meta["annotations"], annotations),
	}
	podMeta, _ := dig(spec, "template", "metadata").(map[string]any)
	if podMeta == nil {
		podMeta = map[string]any{}
		tpl, _ := spec["template"].(map[string]any)
		if tpl == nil {
			return nil, fmt.Errorf("the CronJob %s's job template has no pod template", a.Task.Class)
		}
		tpl["metadata"] = podMeta
	}
	podMeta["labels"] = merge(podMeta["labels"], labels)
	podMeta["annotations"] = merge(podMeta["annotations"], annotations)

	containers, _ := dig(spec, "template", "spec", "containers").([]any)
	if len(containers) == 0 {
		return nil, fmt.Errorf("the CronJob %s's job template has no container", a.Task.Class)
	}
	c, _ := containers[0].(map[string]any)
	env, _ := c["env"].([]any)
	set := map[string]bool{}
	for _, e := range env {
		if m, ok := e.(map[string]any); ok {
			set[fmt.Sprint(m["name"])] = true
		}
	}
	vars := map[string]string{"TASK_ID": a.Task.ID, "TASK_ATTEMPT": a.Name, "TASK_CLASS": a.Task.Class}
	if a.Wake != nil {
		b, _ := json.Marshal(a.Wake)
		vars["TASK_WAKE"] = string(b)
	}
	for k, v := range p.Env {
		if set[k] {
			return nil, fmt.Errorf("%w: payload: the template sets %s itself", dispatch.ErrInvalid, k)
		}
		vars[k] = v
	}
	for _, k := range slices.Sorted(maps.Keys(vars)) {
		env = append(env, map[string]any{"name": k, "value": vars[k]})
	}
	c["env"] = env
	if len(p.Args) > 0 {
		args, _ := c["args"].([]any)
		for _, arg := range p.Args {
			args = append(args, arg)
		}
		c["args"] = args
	}
	job := map[string]any{"apiVersion": "batch/v1", "kind": "Job", "metadata": jobMeta, "spec": spec}
	if s.Amend != nil {
		if err := s.Amend(ctx, a, job); err != nil {
			return nil, err
		}
	}
	s.HoldFinished(spec)
	return job, nil
}

// HoldFinished gives a Job's spec the installation's time to keep a
// finished run (KeepFinished) where it has none or a longer one, and
// leaves a shorter one as it is.
func (s *Starter) HoldFinished(spec map[string]any) {
	if s == nil || s.KeepFinished <= 0 || spec == nil {
		return
	}
	switch ttl := spec["ttlSecondsAfterFinished"].(type) {
	case float64:
		if ttl >= 0 && ttl <= float64(s.KeepFinished) {
			return
		}
	case int64:
		if ttl >= 0 && ttl <= s.KeepFinished {
			return
		}
	case int:
		if ttl >= 0 && int64(ttl) <= s.KeepFinished {
			return
		}
	}
	spec["ttlSecondsAfterFinished"] = s.KeepFinished
}

// Template is the job template of the CronJob a class names, as the
// cluster has it, and whether that CronJob is suspended.
func (s *Starter) Template(ctx context.Context, class string) (map[string]any, bool, error) {
	return s.template(ctx, class)
}

// Dig is a value inside decoded JSON, by its keys; nil where there is none.
func Dig(m map[string]any, keys ...string) any { return dig(m, keys...) }

func dig(m map[string]any, keys ...string) any {
	var v any = m
	for _, k := range keys {
		mm, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = mm[k]
	}
	return v
}

func merge(base any, add map[string]any) map[string]any {
	out := map[string]any{}
	if m, ok := base.(map[string]any); ok {
		for k, v := range m {
			out[k] = v
		}
	}
	for k, v := range add {
		out[k] = v
	}
	return out
}

func stringMap(v any) map[string]string {
	m, _ := v.(map[string]any)
	out := make(map[string]string, len(m))
	for k, x := range m {
		out[k], _ = x.(string)
	}
	return out
}

// LabelValue is a form of s that a label may hold.
func LabelValue(s string) string { return labelValue(s) }
