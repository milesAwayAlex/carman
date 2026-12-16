package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch"
)

// fakeAPI is the part of the Kubernetes API the starter and the watcher
// use, for one namespace.
type fakeAPI struct {
	mu       sync.Mutex
	jobs     map[string]map[string]any
	cronjobs map[string]map[string]any
	pods     []any
	logs     map[string]string // a pod's log, by its name
	logQuery url.Values
	creates  int
	watch    chan string // lines a watch sends, then it ends
}

func newFakeAPI(t *testing.T) (*fakeAPI, *Client) {
	f := &fakeAPI{jobs: map[string]map[string]any{}, cronjobs: map[string]map[string]any{}, watch: make(chan string, 16)}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, &Client{Base: srv.URL, Namespace: "ns", HTTP: srv.Client(), Token: func() (string, error) { return "t", nil }}
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer t" {
		http.Error(w, `{"reason":"Unauthorized"}`, http.StatusUnauthorized)
		return
	}
	notFound := func() {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"reason":"NotFound","message":"not found"}`)
	}
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/namespaces/ns/pods/") && strings.HasSuffix(path, "/log"):
		text, ok := f.logs[strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/namespaces/ns/pods/"), "/log")]
		if !ok {
			notFound()
			return
		}
		f.logQuery = r.URL.Query()
		io.WriteString(w, text)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/apis/batch/v1/namespaces/ns/cronjobs/"):
		cj, ok := f.cronjobs[strings.TrimPrefix(path, "/apis/batch/v1/namespaces/ns/cronjobs/")]
		if !ok {
			notFound()
			return
		}
		json.NewEncoder(w).Encode(cj)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/apis/batch/v1/namespaces/ns/jobs/"):
		job, ok := f.jobs[strings.TrimPrefix(path, "/apis/batch/v1/namespaces/ns/jobs/")]
		if !ok {
			notFound()
			return
		}
		json.NewEncoder(w).Encode(job)
	case r.Method == http.MethodPost && path == "/apis/batch/v1/namespaces/ns/jobs":
		var job map[string]any
		json.NewDecoder(r.Body).Decode(&job)
		name := dig(job, "metadata", "name").(string)
		if _, ok := f.jobs[name]; ok {
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"reason":"AlreadyExists"}`)
			return
		}
		f.creates++
		job["metadata"].(map[string]any)["uid"] = "uid-" + name
		f.jobs[name] = job
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(job)
	case r.Method == http.MethodGet && path == "/apis/batch/v1/namespaces/ns/jobs" && r.URL.Query().Get("watch") == "1":
		f.mu.Unlock()
		for {
			select {
			case line := <-f.watch:
				io.WriteString(w, line+"\n")
				w.(http.Flusher).Flush()
			case <-time.After(200 * time.Millisecond):
				f.mu.Lock()
				return
			}
		}
	case r.Method == http.MethodGet && path == "/apis/batch/v1/namespaces/ns/jobs":
		items := []any{}
		sel := &Client{Selector: r.URL.Query().Get("labelSelector")}
		for _, j := range f.jobs {
			if l, _ := dig(j, "metadata", "labels").(map[string]any); sel.Selects(stringMap(l)) {
				items = append(items, j)
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]any{"resourceVersion": "7"}, "items": items})
	case r.Method == http.MethodGet && path == "/api/v1/namespaces/ns/pods":
		items := []any{}
		for _, p := range f.pods {
			if r.URL.Query().Get("labelSelector") == "job-name="+dig(p.(map[string]any), "metadata", "labels", "job-name").(string) {
				items = append(items, p)
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"items": items})
	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.String(), http.StatusTeapot)
	}
}

func cronJob(name string) map[string]any {
	var cj map[string]any
	json.Unmarshal([]byte(`{"metadata":{"name":"`+name+`"},"spec":{"jobTemplate":{
		"metadata":{"labels":{"app":"`+name+`"}},
		"spec":{"backoffLimit":0,"template":{"metadata":{"labels":{"app":"`+name+`"}},"spec":{"restartPolicy":"Never",
			"containers":[{"name":"main","image":"busybox","args":["run"],"env":[{"name":"SECRET_THING","value":"x"}]}]}}}}}}`), &cj)
	return cj
}

func attempt(id string, n int, payload string) dispatch.Attempt {
	spec := dispatch.TaskSpec{ID: id, Class: "sleeper", AttemptTimeout: time.Minute}
	if payload != "" {
		spec.Payload = json.RawMessage(payload)
	}
	return dispatch.Attempt{Task: spec, Number: n, Name: dispatch.AttemptName(id, n)}
}

// TestR6StartTwiceMakesOneJob: a start of the same attempt again (after a
// crash, or a retry) finds the Job and is a success; it makes no second.
func TestR6StartTwiceMakesOneJob(t *testing.T) {
	f, c := newFakeAPI(t)
	f.cronjobs["sleeper"] = cronJob("sleeper")
	s := &Starter{Client: c}
	ctx := context.Background()
	a := attempt("trial-1", 1, `{"env":{"TASK_NOTE":"hello"},"args":["--quick"]}`)
	for range 2 {
		if err := s.Start(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	if f.creates != 1 || len(f.jobs) != 1 {
		t.Fatalf("%d creates, %d jobs", f.creates, len(f.jobs))
	}
	job := f.jobs["trial-1-1"]
	if job == nil {
		t.Fatalf("no job named trial-1-1: %v", f.jobs)
	}
	if got := dig(job, "metadata", "annotations", AnnotationAttempt); got != "trial-1#1" {
		t.Errorf("attempt annotation %v", got)
	}
	if got := dig(job, "metadata", "labels", LabelTask); got != "trial-1" {
		t.Errorf("task label %v", got)
	}
	if got := dig(job, "spec", "template", "metadata", "labels", LabelAttempt); got != "1" {
		t.Errorf("pod's attempt label %v", got)
	}
	c0 := dig(job, "spec", "template", "spec", "containers").([]any)[0].(map[string]any)
	env, _ := json.Marshal(c0["env"])
	for _, want := range []string{`"SECRET_THING"`, `"TASK_ID","value":"trial-1"`, `"TASK_ATTEMPT","value":"trial-1#1"`, `"TASK_NOTE","value":"hello"`} {
		if !strings.Contains(string(env), want) {
			t.Errorf("env %s lacks %s", env, want)
		}
	}
	if args, _ := json.Marshal(c0["args"]); string(args) != `["run","--quick"]` {
		t.Errorf("args %s", args)
	}

	// Made by an earlier start that never heard back: a success too.
	f.jobs["trial-2-1"] = map[string]any{"metadata": map[string]any{"name": "trial-2-1", "annotations": map[string]any{AnnotationAttempt: "trial-2#1"}}}
	if err := s.Start(ctx, attempt("trial-2", 1, "")); err != nil || f.creates != 1 {
		t.Errorf("an existing job: %v, %d creates", err, f.creates)
	}
	// A Job of that name that is someone else's is not.
	f.jobs["trial-3-1"] = map[string]any{"metadata": map[string]any{"name": "trial-3-1"}}
	if err := s.Start(ctx, attempt("trial-3", 1, "")); err == nil {
		t.Error("a job that is not the attempt's counted as started")
	}
}

// TestR6StartRefuses: a class with no template, and a payload that would
// replace what the template sets, start nothing.
func TestR6StartRefuses(t *testing.T) {
	f, c := newFakeAPI(t)
	f.cronjobs["sleeper"] = cronJob("sleeper")
	s := &Starter{Client: c}
	ctx := context.Background()
	bad := []dispatch.Attempt{
		{Task: dispatch.TaskSpec{ID: "x", Class: "nothing"}, Number: 1, Name: "x#1"},
		attempt("x", 1, `{"env":{"PATH":"/tmp"}}`),
		attempt("x", 1, `{"env":{"TASK_ID":"other"}}`),
		attempt("x", 1, `{"image":"evil"}`),
	}
	for _, a := range bad {
		if err := s.Start(ctx, a); err == nil {
			t.Errorf("started %s with %s", a.Task.Class, a.Task.Payload)
		}
		if err := s.Check(ctx, a.Task); err == nil {
			t.Errorf("checked %s with %s as fine", a.Task.Class, a.Task.Payload)
		}
	}
	if f.creates != 0 {
		t.Errorf("%d jobs made", f.creates)
	}
}

func TestJobName(t *testing.T) {
	seen := map[string]string{}
	for _, c := range []struct {
		id string
		n  int
	}{{"a", 1}, {"a", 11}, {"a-1", 1}, {"A", 1}, {"nightly@2026-11-24T10:00:00Z", 1}, {"nightly@2026-11-24T10:00:01Z", 1}, {strings.Repeat("x", 80), 2}, {"", 1}} {
		name := JobName(c.id, c.n)
		if len(name) > 63 || notName.MatchString(name) || strings.HasPrefix(name, "-") {
			t.Errorf("%q#%d gives an invalid name %q", c.id, c.n, name)
		}
		key := dispatch.AttemptName(c.id, c.n)
		if other, ok := seen[name]; ok {
			t.Errorf("%s and %s share %s", key, other, name)
		}
		seen[name] = key
	}
	if got := JobName("trial-1", 1); got != "trial-1-1" {
		t.Errorf("a valid name is kept as it is: %s", got)
	}
}

type log struct {
	mu     sync.Mutex
	ids    map[string]bool
	events []dispatch.Event
}

// emit appends like the dispatcher's log: an ID it has is refused quietly.
func (l *log) emit(_ context.Context, e dispatch.Event) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ids == nil {
		l.ids = map[string]bool{}
	}
	if !l.ids[e.ID] {
		l.ids[e.ID] = true
		l.events = append(l.events, e)
	}
	return nil
}

func (l *log) all() []dispatch.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]dispatch.Event(nil), l.events...)
}

func endedJob(name, uid, outcome string, annotations map[string]any) map[string]any {
	cond := "Complete"
	if outcome == "failed" {
		cond = "Failed"
	}
	return map[string]any{
		"metadata": map[string]any{"name": name, "uid": uid, "annotations": annotations,
			"ownerReferences": []any{map[string]any{"kind": "CronJob", "name": "nightly"}}},
		"status": map[string]any{"startTime": "2026-11-24T10:00:00Z", "conditions": []any{map[string]any{
			"type": cond, "status": "True", "reason": "BackoffLimitExceeded", "lastTransitionTime": "2026-11-24T10:03:00Z"}}},
	}
}

// TestR6JobEndedOnce: a Job that ended while nothing watched is reported
// when the watcher starts; seen again, by this process or the next, it
// adds nothing; a Job the dispatcher started also finishes its attempt.
func TestR6JobEndedOnce(t *testing.T) {
	f, c := newFakeAPI(t)
	f.jobs["nightly-1"] = endedJob("nightly-1", "u1", "succeeded", nil)
	f.jobs["trial-1-1"] = endedJob("trial-1-1", "u2", "failed", map[string]any{
		AnnotationTask: "trial-1", AnnotationAttempt: "trial-1#1", AnnotationClass: "sleeper"})
	f.jobs["running"] = map[string]any{"metadata": map[string]any{"name": "running", "uid": "u3"}}
	f.pods = []any{map[string]any{"metadata": map[string]any{"name": "trial-1-1-abc", "labels": map[string]any{"job-name": "trial-1-1"},
		"creationTimestamp": "2026-11-24T10:00:01Z"},
		"status": map[string]any{"containerStatuses": []any{map[string]any{"state": map[string]any{"terminated": map[string]any{"exitCode": 3}}}}}}}
	var l log
	ctx := context.Background()
	newWatcher := func() *Watcher {
		return &Watcher{Client: c, Emit: l.emit, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	}
	w := newWatcher()
	for range 2 {
		if _, err := w.Sync(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := newWatcher().Sync(ctx); err != nil { // the service restarted
		t.Fatal(err)
	}
	events := l.all()
	if len(events) != 3 {
		t.Fatalf("%d events: %+v", len(events), events)
	}
	byID := map[string]dispatch.Event{}
	for _, e := range events {
		byID[e.ID] = e
	}
	var cron, mine JobEnded
	json.Unmarshal(byID["job.ended/u1"].Data, &cron)
	json.Unmarshal(byID["job.ended/u2"].Data, &mine)
	if cron.Outcome != "succeeded" || cron.Template != "nightly" || cron.By != "cronjob" || byID["job.ended/u1"].Subject != "nightly" {
		t.Errorf("the CronJob's run: %+v", cron)
	}
	if mine.Outcome != "failed" || mine.Template != "sleeper" || mine.By != "dispatcher" || mine.ExitCode == nil || *mine.ExitCode != 3 ||
		mine.Started == nil || !mine.Ended.Equal(time.Date(2026, 11, 24, 10, 3, 0, 0, time.UTC)) {
		t.Errorf("the dispatcher's run: %+v", mine)
	}
	fin, ok := byID["task.finished/u2"]
	var data dispatch.Finished
	json.Unmarshal(fin.Data, &data)
	if !ok || fin.Subject != "trial-1" || data.Attempt != "trial-1#1" || data.Outcome != dispatch.OutcomeFailed {
		t.Errorf("task.finished: %+v %+v", fin, data)
	}
}

// TestR6FailedJobSaysWhy: a failed Job's end records why, as far as the
// cluster knows: the container's reason and message, killed for memory, and
// its log's last lines, bounded, a line shaped like a credential withheld.
func TestR6FailedJobSaysWhy(t *testing.T) {
	f, c := newFakeAPI(t)
	job := endedJob("trial-2-1", "u5", "failed", map[string]any{
		AnnotationTask: "trial-2", AnnotationAttempt: "trial-2#1", AnnotationClass: "sleeper"})
	dig(job, "status", "conditions").([]any)[0].(map[string]any)["message"] = "Job has reached the specified backoff limit"
	f.jobs["trial-2-1"] = job
	f.pods = []any{map[string]any{"metadata": map[string]any{"name": "trial-2-1-xyz", "labels": map[string]any{"job-name": "trial-2-1"},
		"creationTimestamp": "2026-11-24T10:00:01Z"},
		"status": map[string]any{"containerStatuses": []any{map[string]any{"name": "main", "state": map[string]any{"terminated": map[string]any{
			"exitCode": 137, "reason": "OOMKilled", "message": "out of room " + strings.Repeat("x", 500)}}}}}}}
	var text strings.Builder
	for i := range 30 {
		fmt.Fprintf(&text, "line %d\n", i)
	}
	text.WriteString("token=" + "ab12cd34ef56gh78ij90\n")
	f.logs = map[string]string{"trial-2-1-xyz": text.String()}
	var l log
	w := &Watcher{Client: c, Emit: l.emit, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if _, err := w.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	var ended JobEnded
	var fin dispatch.Finished
	for _, e := range l.all() {
		switch e.Type {
		case TypeJobEnded:
			json.Unmarshal(e.Data, &ended)
		case dispatch.TypeFinished:
			json.Unmarshal(e.Data, &fin)
		}
	}
	why := ended.Why
	if why == nil || why.Termination != "OOMKilled" || why.Killed != "memory" || why.Pod != "trial-2-1-xyz" ||
		why.Message != "Job has reached the specified backoff limit" || len(why.TerminationMessage) > lineMax+len("…") {
		t.Fatalf("why: %+v", why)
	}
	if f.logQuery.Get("container") != "main" || f.logQuery.Get("tailLines") == "" || f.logQuery.Get("limitBytes") == "" {
		t.Errorf("the log is read unbounded, or not the container's: %v", f.logQuery)
	}
	tail := why.LogTail
	if len(tail) != logTailLines || tail[0] != "line 11" || !strings.HasPrefix(tail[len(tail)-1], "[withheld") || strings.Contains(strings.Join(tail, ""), "ab12cd") {
		t.Errorf("the log's tail: %q", tail)
	}
	if !strings.Contains(fin.Message, "killed for its memory") || strings.Contains(fin.Message, "line") {
		t.Errorf("task.finished: %q", fin.Message)
	}
	// A Job past its deadline, its pod gone: killed for its deadline.
	f.pods, f.logs = nil, nil
	late := endedJob("late-1", "u6", "failed", nil)
	dig(late, "status", "conditions").([]any)[0].(map[string]any)["reason"] = "DeadlineExceeded"
	f.jobs = map[string]map[string]any{"late-1": late}
	w.Sync(context.Background())
	ended = JobEnded{}
	for _, e := range l.all() {
		if e.ID == "job.ended/u6" {
			json.Unmarshal(e.Data, &ended)
		}
	}
	if ended.Job != "late-1" || ended.Why == nil || ended.Why.Killed != "deadline" || ended.ExitCode != nil {
		t.Errorf("a Job past its deadline: %+v %+v", ended, ended.Why)
	}
}

// TestR6_AFailedJobThatMayHaveWorkedSaysSo: a failed Job's task.finished
// says its work may be done when its command exited 0 (the Job's deadline
// passed as it ended) or its deadline killed it once it ran or with no pod
// left to say; not when the command failed on its own, was killed for its
// memory, or never started. The dispatcher tries only the latter again: a
// notice that went out is not sent twice. One whose command exited 65 says
// it refused what it was given, and is not tried again either.
func TestR6_AFailedJobThatMayHaveWorkedSaysSo(t *testing.T) {
	terminated := func(code int, reason string) any {
		return map[string]any{"name": "main", "state": map[string]any{"terminated": map[string]any{"exitCode": code, "reason": reason}}}
	}
	for _, c := range []struct {
		name      string
		reason    string // the Job's
		container any    // its last pod's first container's status; nil for no pod
		noStatus  bool   // a pod without container statuses
		want      bool
		refused   bool
	}{
		{"exited 0, its deadline passed as it ended", "DeadlineExceeded", terminated(0, "Completed"), false, true, false},
		{"killed for its deadline as it ran", "DeadlineExceeded", terminated(143, "Error"), false, true, false},
		{"running when its deadline came", "DeadlineExceeded", map[string]any{"name": "main", "state": map[string]any{"running": map[string]any{}}}, false, true, false},
		{"its deadline passed, no pod left to say", "DeadlineExceeded", nil, false, true, false},
		{"its deadline passed while its image was pulled", "DeadlineExceeded", map[string]any{"name": "main", "state": map[string]any{"waiting": map[string]any{"reason": "ImagePullBackOff"}}}, false, false, false},
		{"its deadline passed before it was placed", "DeadlineExceeded", nil, true, false, false},
		{"failed on its own (connection refused)", "BackoffLimitExceeded", terminated(1, "Error"), false, false, false},
		{"killed for its memory", "BackoffLimitExceeded", terminated(137, "OOMKilled"), false, false, false},
		{"refused what it was given (a notice past the bound)", "BackoffLimitExceeded", terminated(65, "Error"), false, false, true},
		{"exited 65 as its deadline passed", "DeadlineExceeded", terminated(65, "Error"), false, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, cl := newFakeAPI(t)
			job := endedJob("notice-1", "u9", "failed", map[string]any{
				AnnotationTask: "notice/e1", AnnotationAttempt: "notice/e1#1", AnnotationClass: "notify"})
			dig(job, "status", "conditions").([]any)[0].(map[string]any)["reason"] = c.reason
			f.jobs["notice-1"] = job
			pod := map[string]any{"metadata": map[string]any{"name": "notice-1-abc", "labels": map[string]any{"job-name": "notice-1"},
				"creationTimestamp": "2026-11-24T10:00:01Z"}, "status": map[string]any{}}
			switch {
			case c.container != nil:
				pod["status"] = map[string]any{"containerStatuses": []any{c.container}}
				f.pods = []any{pod}
			case c.noStatus:
				pod["status"] = map[string]any{"phase": "Pending"}
				f.pods = []any{pod}
			}
			f.logs = map[string]string{"notice-1-abc": ""}
			var l log
			w := &Watcher{Client: cl, Emit: l.emit, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			if _, err := w.Sync(context.Background()); err != nil {
				t.Fatal(err)
			}
			var fin dispatch.Finished
			for _, e := range l.all() {
				if e.Type == dispatch.TypeFinished {
					json.Unmarshal(e.Data, &fin)
				}
			}
			if fin.Outcome != dispatch.OutcomeFailed || fin.MayHaveWorked != c.want || strings.Contains(fin.Message, "may be done") != c.want ||
				fin.Refused != c.refused || strings.Contains(fin.Message, "refused what it was given") != c.refused {
				t.Errorf("task.finished %+v, want failed, may have worked %v, refused %v", fin, c.want, c.refused)
			}
		})
	}
}

// TestR6WatchSeesAnEnd: a Job that ends while the watch is open is
// recorded, once, though the watch reports it twice.
func TestR6WatchSeesAnEnd(t *testing.T) {
	f, c := newFakeAPI(t)
	var l log
	w := &Watcher{Client: c, Emit: l.emit, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Retry: 10 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)
	b, _ := json.Marshal(map[string]any{"type": "MODIFIED", "object": endedJob("nightly-2", "u9", "succeeded", nil)})
	f.watch <- string(b)
	f.watch <- string(b)
	deadline := time.Now().Add(3 * time.Second)
	for len(l.all()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if events := l.all(); len(events) != 1 || events[0].ID != "job.ended/u9" {
		t.Fatalf("%+v", events)
	}
}

// TestR7ClassModels: a task's ladder is that of the first routine its Job
// runs (CMEM_ROUTINE_MODELS_ROUTINE), else its CronJob's
// CMEM_ROUTINE_MODELS, first model first; none when it sets none.
func TestR7ClassModels(t *testing.T) {
	f, c := newFakeAPI(t)
	f.cronjobs["sleeper"] = cronJob("sleeper")
	cj := cronJob("ladder")
	ct := dig(cj, "spec", "jobTemplate", "spec", "template", "spec", "containers").([]any)[0].(map[string]any)
	ct["env"] = append(ct["env"].([]any), map[string]any{"name": "CMEM_ROUTINE_MODELS", "value": "strong, cheap,cheap"})
	f.cronjobs["ladder"] = cj
	own := cronJob("own")
	ct = dig(own, "spec", "jobTemplate", "spec", "template", "spec", "containers").([]any)[0].(map[string]any)
	ct["args"] = []any{"tidy-up", "distill"}
	ct["env"] = append(ct["env"].([]any), map[string]any{"name": "CMEM_ROUTINE_MODELS", "value": "cheap"},
		map[string]any{"name": "CMEM_ROUTINE_MODELS_DISTILL", "value": "middle"},
		map[string]any{"name": "CMEM_ROUTINE_MODELS_TIDY_UP", "value": "strong,cheap"})
	f.cronjobs["own"] = own
	s := &Starter{Client: c}
	ctx := context.Background()
	task := func(class, payload string) dispatch.TaskSpec {
		return dispatch.TaskSpec{Class: class, Payload: json.RawMessage(payload)}
	}
	for _, tc := range []struct{ class, payload, want string }{
		{"ladder", "", "strong,cheap,cheap"},
		{"own", "", "strong,cheap"},
		{"own", `{"env":{"TASK_MESSAGE":"m1"}}`, "cheap"},
		{"sleeper", "", ""},
	} {
		got, err := s.Models(ctx, task(tc.class, tc.payload))
		if err != nil || strings.Join(got, ",") != tc.want {
			t.Errorf("%s %s: %v, %v; want %s", tc.class, tc.payload, got, err, tc.want)
		}
	}
	if _, err := s.Models(ctx, task("nothing", "")); err == nil {
		t.Error("a class with no CronJob has a ladder")
	}
}

// TestR7M8ClassTier: the tier a task's first attempt is asked for, by
// which what plans knows whose windows hold it (ADR 0148, slice C6): its
// payload's TASK_TIER, none for a TASK_MODEL, a routine's own ladder's
// tier, else its class's ladder as written, else its class's tier.
func TestR7M8ClassTier(t *testing.T) {
	f, c := newFakeAPI(t)
	cj := cronJob("job")
	ct := dig(cj, "spec", "jobTemplate", "spec", "template", "spec", "containers").([]any)[0].(map[string]any)
	ct["args"] = []any{"tidy-up"}
	ct["env"] = append(ct["env"].([]any), map[string]any{"name": "CMEM_ROUTINE_MODELS", "value": "gpt-5.6-luna,claude-haiku-5-5"},
		map[string]any{"name": "CMEM_ROUTINE_LADDER", "value": "work-codex,claude-haiku-5-5"},
		map[string]any{"name": "AGENT_TIER", "value": "work-codex"},
		map[string]any{"name": "CMEM_ROUTINE_MODELS_DISTILL", "value": "claude-haiku-5-5"},
		map[string]any{"name": "AGENT_TIER_DISTILL", "value": "work"})
	f.cronjobs["job"] = cj
	plain := cronJob("plain")
	ct = dig(plain, "spec", "jobTemplate", "spec", "template", "spec", "containers").([]any)[0].(map[string]any)
	ct["env"] = append(ct["env"].([]any), map[string]any{"name": "AGENT_TIER", "value": "work"})
	f.cronjobs["plain"] = plain
	s := &Starter{Client: c}
	ctx := context.Background()
	for _, tc := range []struct{ class, payload, want string }{
		{"job", "", "work-codex"},
		{"job", `{"args":["distill"]}`, "work-codex"},
		{"job", `{"env":{"TASK_TIER":"hard"}}`, "hard"},
		{"job", `{"env":{"TASK_MODEL":"claude-opus-5-5"}}`, ""},
		{"job", `{"env":{"TASK_MESSAGE":"m1"}}`, "work-codex"},
		{"plain", "", "work"},
	} {
		got, err := s.Tier(ctx, dispatch.TaskSpec{Class: tc.class, Payload: json.RawMessage(tc.payload)})
		if err != nil || got != tc.want {
			t.Errorf("%s %s: %q, %v; want %q", tc.class, tc.payload, got, err, tc.want)
		}
	}
	own := cronJob("own")
	ct = dig(own, "spec", "jobTemplate", "spec", "template", "spec", "containers").([]any)[0].(map[string]any)
	ct["args"] = []any{"distill"}
	ct["env"] = append(ct["env"].([]any), map[string]any{"name": "CMEM_ROUTINE_LADDER", "value": "work-codex"},
		map[string]any{"name": "CMEM_ROUTINE_MODELS_DISTILL", "value": "claude-haiku-5-5"}, map[string]any{"name": "AGENT_TIER_DISTILL", "value": "work"})
	f.cronjobs["own"] = own
	if got, err := s.Tier(ctx, dispatch.TaskSpec{Class: "own"}); err != nil || got != "work" {
		t.Errorf("a routine with a ladder of its own: %q, %v", got, err)
	}
	if _, err := s.Tier(ctx, dispatch.TaskSpec{Class: "nothing"}); err == nil {
		t.Error("a class with no CronJob has a tier")
	}
}

// TestR6SelectorKeepsTrialsApart: with a selector, a dispatcher records the
// ends of its own Jobs only, and starts nothing from another's CronJob.
func TestR6SelectorKeepsTrialsApart(t *testing.T) {
	f, c := newFakeAPI(t)
	c.Selector = "trial=a"
	mine, theirs := endedJob("a-1", "u1", "succeeded", nil), endedJob("b-1", "u2", "succeeded", nil)
	mine["metadata"].(map[string]any)["labels"] = map[string]any{"trial": "a"}
	theirs["metadata"].(map[string]any)["labels"] = map[string]any{"trial": "b"}
	f.jobs["a-1"], f.jobs["b-1"] = mine, theirs
	var l log
	w := &Watcher{Client: c, Emit: l.emit, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if _, err := w.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if events := l.all(); len(events) != 1 || events[0].ID != "job.ended/u1" {
		t.Errorf("events: %+v", events)
	}
	f.cronjobs["sleeper"] = cronJob("sleeper")
	if err := (&Starter{Client: c}).Start(context.Background(), attempt("x", 1, "")); err == nil || f.creates != 0 {
		t.Errorf("started from a CronJob outside the selector: %v", err)
	}
	f.cronjobs["sleeper"]["metadata"].(map[string]any)["labels"] = map[string]any{"trial": "a"}
	if err := (&Starter{Client: c}).Start(context.Background(), attempt("x", 1, "")); err != nil {
		t.Errorf("its own CronJob: %v", err)
	}
}

// TestR6_ASelectorIsLabelsTheDispatcherCanPutOn: the dispatcher puts its
// selector's labels on what it makes, so it starts only with a selector of
// k=v terms that Kubernetes takes as labels; one like k!=v or k==v would
// have every volume and Job refused.
func TestR6_ASelectorIsLabelsTheDispatcherCanPutOn(t *testing.T) {
	for _, sel := range []string{"", "trial=t1", "trial=a-b.c_d,app=x", "example.com/trial=t1", "trial="} {
		if err := CheckSelector(sel); err != nil {
			t.Errorf("%q: %v", sel, err)
		}
	}
	for _, sel := range []string{"trial!=t1", "trial==t1", "trial", "trial in (a,b)", "=t1", "trial=t1,", "trial=-t1", "Trial/x=t1", "trial=" + strings.Repeat("a", 64)} {
		if err := CheckSelector(sel); err == nil {
			t.Errorf("%q is taken", sel)
		}
	}
	c := &Client{Selector: "trial=t1,app=x"}
	if l := c.SelectorLabels(); len(l) != 2 || l["trial"] != "t1" || l["app"] != "x" || !c.Selects(l) {
		t.Errorf("the selector's labels: %v", l)
	}
}

// TestOOM_ASessionsJobEndSaysItsSessionAndMemoryLimit: the end of a
// lifecycle session's Job names the session (its labels) and, when it
// failed, its container's memory limit, what a kill for memory was at
// (ADR 0140).
func TestOOM_ASessionsJobEndSaysItsSessionAndMemoryLimit(t *testing.T) {
	f, c := newFakeAPI(t)
	job := endedJob("lifecycle-start-s1-1", "u9", "failed", map[string]any{
		AnnotationTask: "lifecycle-start/s1", AnnotationAttempt: "lifecycle-start/s1#1", AnnotationClass: "agent-lead"})
	dig(job, "metadata").(map[string]any)["labels"] = map[string]any{LabelSession: "0f2b9a6e-1c1d-4e55-9a77-2f4c8d1e0b31", LabelLifecycle: "session"}
	f.jobs["lifecycle-start-s1-1"] = job
	f.pods = []any{map[string]any{"metadata": map[string]any{"name": "lifecycle-start-s1-1-abc", "labels": map[string]any{"job-name": "lifecycle-start-s1-1"},
		"creationTimestamp": "2026-11-24T10:00:01Z"},
		"spec": map[string]any{"containers": []any{
			map[string]any{"name": "sidecar", "resources": map[string]any{"limits": map[string]any{"memory": "64Mi"}}},
			map[string]any{"name": "agent", "resources": map[string]any{"limits": map[string]any{"memory": "8Gi", "cpu": "4"}}}}},
		"status": map[string]any{"containerStatuses": []any{map[string]any{"name": "agent", "state": map[string]any{"terminated": map[string]any{
			"exitCode": 137, "reason": "OOMKilled"}}}}}}}
	var l log
	w := &Watcher{Client: c, Emit: l.emit, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if _, err := w.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	var ended JobEnded
	for _, e := range l.all() {
		if e.Type == TypeJobEnded {
			json.Unmarshal(e.Data, &ended)
		}
	}
	if ended.Session != "0f2b9a6e-1c1d-4e55-9a77-2f4c8d1e0b31" || ended.Why == nil || ended.Why.Killed != "memory" || ended.Why.MemoryLimit != "8Gi" {
		t.Fatalf("the Job's end: %+v, why %+v", ended, ended.Why)
	}
}

// TestR10AStorageStepsJobEndSaysItsSession: the end of a Job of the
// session tiers (a volume Job) names the session it was a step of, apart
// from a session's own pod (ADR 0143).
func TestR10AStorageStepsJobEndSaysItsSession(t *testing.T) {
	f, c := newFakeAPI(t)
	job := endedJob("copy-0f2b9a6e-1c1d-4e55-9a77-2f4c8d1e0b31-1796956356", "u9", "failed", nil)
	dig(job, "metadata").(map[string]any)["labels"] = map[string]any{LabelSession: "0f2b9a6e-1c1d-4e55-9a77-2f4c8d1e0b31", LabelLifecycle: LifecycleVolumeJob}
	f.jobs["copy-0f2b9a6e-1c1d-4e55-9a77-2f4c8d1e0b31-1796956356"] = job
	var l log
	w := &Watcher{Client: c, Emit: l.emit, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if _, err := w.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	var ended JobEnded
	for _, e := range l.all() {
		if e.Type == TypeJobEnded {
			json.Unmarshal(e.Data, &ended)
		}
	}
	if ended.StepOf != "0f2b9a6e-1c1d-4e55-9a77-2f4c8d1e0b31" || ended.Session != "" {
		t.Fatalf("the Job's end: %+v", ended)
	}
}

// TestR6_AJobTheDispatcherMakesIsKeptNoLongerThanTheInstallationSays: a Job
// made from a template that sets no ttlSecondsAfterFinished, or a longer
// one than KeepFinished (agent.keepFinishedSeconds), is given
// KeepFinished; a shorter one (a watch's hour) and 0 stay as they are; and
// a Job a starter with no KeepFinished makes is its template's, as before.
// The dispatcher's Jobs have no owner: without a TTL nothing removes them
// or their pods, which keep their images on the node (ADR
// new-finished-pods-ttl).
func TestR6_AJobTheDispatcherMakesIsKeptNoLongerThanTheInstallationSays(t *testing.T) {
	ctx := context.Background()
	for i, c := range []struct {
		template any // nil: the template sets none
		keep     int64
		want     any
	}{
		{nil, 43200, float64(43200)},
		{1209600, 43200, float64(43200)},
		{86400, 43200, float64(43200)},
		{43200, 43200, float64(43200)},
		{3600, 43200, float64(3600)},
		{0, 43200, float64(0)},
		{-5, 43200, float64(43200)},
		{1209600, 0, float64(1209600)},
		{nil, 0, nil},
	} {
		f, cl := newFakeAPI(t)
		cj := cronJob("sleeper")
		if c.template != nil {
			cj["spec"].(map[string]any)["jobTemplate"].(map[string]any)["spec"].(map[string]any)["ttlSecondsAfterFinished"] = c.template
		}
		f.cronjobs["sleeper"] = cj
		s := &Starter{Client: cl, KeepFinished: c.keep}
		if err := s.Start(ctx, attempt("t", 1, "")); err != nil {
			t.Fatal(err)
		}
		if got := dig(f.jobs["t-1"], "spec", "ttlSecondsAfterFinished"); got != c.want {
			t.Errorf("%d: template %v, keep %d: the Job is kept %v after it ends, not %v", i, c.template, c.keep, got, c.want)
		}
	}

	// What an Amend gives the Job (a session's) is held to it too.
	f, cl := newFakeAPI(t)
	f.cronjobs["sleeper"] = cronJob("sleeper")
	s := &Starter{Client: cl, KeepFinished: 600, Amend: func(_ context.Context, _ dispatch.Attempt, job map[string]any) error {
		job["spec"].(map[string]any)["ttlSecondsAfterFinished"] = 86400
		return nil
	}}
	if err := s.Start(ctx, attempt("a", 1, "")); err != nil {
		t.Fatal(err)
	}
	if got := dig(f.jobs["a-1"], "spec", "ttlSecondsAfterFinished"); got != float64(600) {
		t.Errorf("an amended Job is kept %v after it ends, not 600", got)
	}
}
