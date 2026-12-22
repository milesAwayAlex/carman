package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"carman/internal/dispatch"
	"carman/internal/dispatch/api"
	"carman/internal/dispatch/harnessvet"
	"carman/internal/dispatch/maintenance"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/slots"
)

var topNow = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

func usageEvent(typ string, ago time.Duration, data string) api.Record {
	return api.Record{Event: dispatch.Event{Type: typ, Time: topNow.Add(-ago), Data: json.RawMessage(data)}}
}

// topInstallation is a dispatcher, a client and a kubectl that say a small
// installation: what gather reads. broken names what does not answer.
func topInstallation(t *testing.T, broken string) (config, func(context.Context, []string, ...string) ([]byte, error)) {
	t.Helper()
	at := func(m int) time.Time { return topNow.Add(-time.Duration(m) * time.Minute) }
	peers := []message.Peer{
		{Address: "session/aaaa1111-0000", Kind: "session", Agent: "desk", Name: "report", Named: "desk/report", Running: true, State: "idle", Pod: "agent-desk-0", Mode: "interactive", Standing: true, Seen: at(20), IdleSince: at(20), Visited: at(90)},
		{Address: "session/bbbb2222-0000", Kind: "session", Agent: "desk", Name: "vpn", Named: "desk/vpn", Running: true, State: "idle", Pod: "agent-desk-0", Mode: "interactive", Standing: true, Seen: at(200), IdleSince: at(200), Visited: at(100)},
		{Address: "session/cccc3333-0000", Kind: "session", Agent: "platform", Name: "build", Named: "platform/build", Running: true, State: "busy", Pod: "agent-platform-0", Mode: "interactive", Standing: true, Seen: at(1), ForOwner: 2},
		{Address: "session/dddd4444-0000-4444-8888-999999999999", Kind: "session", Agent: "review", State: "not running (kept)", Pod: "review-0-zzzzz", Mode: "headless", Seen: at(600)},
	}
	events := map[string][]api.Record{
		"run.usage": {
			usageEvent("run.usage", 2*time.Hour, `{"agent":"builder","cost_usd":1.25,"models":["claude-small-1","claude-big-1"],"effort":"high","kind":"queue"}`),
			usageEvent("run.usage", 30*time.Hour, `{"agent":"builder","cost_usd":10,"models":["claude-big-1"],"effort":"high","kind":"queue"}`),
			usageEvent("run.usage", 50*time.Hour, `{"agent":"dreamer","cost_usd":3.5}`),
			usageEvent("run.usage", 9*24*time.Hour, `{"agent":"dreamer","cost_usd":99}`),
		},
		"model.usage": {
			usageEvent("model.usage", 40*time.Hour, `{"agent":"desk","pod":"agent-desk-0","model":"claude-big-1","requests":4,"tokens":{"output_tokens":20000}}`),
			usageEvent("model.usage", 30*time.Minute, `{"agent":"builder","pod":"run-1","model":"claude-big-1","kind":"message","effort":"high","requests":3,"tokens":{"output_tokens":1500}}`),
			usageEvent("model.usage", 2*time.Minute, `{"agent":"builder","pod":"run-1","model":"claude-big-1","requests":2,"tokens":{"output_tokens":500}}`),
			usageEvent("model.usage", time.Minute, `{"agent":"trial/t1/worker","pod":"w-9","model":"claude-small-1","requests":7,"tokens":{"output_tokens":12000}}`),
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		say := func(v any) { json.NewEncoder(w).Encode(v) }
		part := strings.TrimPrefix(r.URL.Path, "/v1/")
		if part == broken {
			w.WriteHeader(http.StatusInternalServerError)
			say(map[string]string{"error": "the database is away"})
			return
		}
		switch part {
		case "peers":
			say(peers)
		case "tasks":
			if r.URL.Query().Get("state") == "running" {
				say([]api.Task{{ID: "message/m1", Class: "agent-builder", State: "running", Attempt: 2, Payload: json.RawMessage(`{"env":{"TASK_KIND":"queue","TASK_EFFORT":"high","TASK_MODEL":"big"}}`)}})
			} else if r.URL.Query().Get("state") == "waiting" {
				say([]api.Task{{ID: "nightly", Class: "agent-dreamer", State: "waiting", Reason: "after", Detail: "the backup"}})
			} else {
				say([]api.Task{})
			}
		case "events":
			say(events[r.URL.Query().Get("type")])
		case "budget/priorities":
			w.Write([]byte(`{"priorities":[{"name":"general","share":1,"default":true,"part":1,"done":4,"items":[
				{"id":"general-5","priority":"general","title":"Write the weekly report","state":"running","effort":"high","agent":"lead"},
				{"id":"general-6","priority":"general","title":"Look at the bill","state":"waiting","hard":true,"model":"big","held":"the five-hour window is at the ceiling"}]}]}`))
		case "slots":
			say(slots.View{Slots: 2, Mode: slots.ModeRecord, Now: topNow, Leases: []slots.Lease{
				{State: slots.Held, Agent: "lead", Session: "s-1", Pod: "p1", What: "pnpm run typecheck", Taken: at(3), Overheld: at(1)},
				{State: slots.Waiting, Agent: "desk", Pod: "agent-desk-0", What: "go test ./...", Asked: at(1)},
			}})
		case "harness":
			// The harness's vetting is off, as shipped.
			w.WriteHeader(http.StatusBadRequest)
			say(map[string]string{"error": harnessvet.ErrOff.Error()})
		case "maintenance":
			// "window": a maintenance window is open.
			v := api.MaintenanceView{Now: topNow}
			if broken == "window" {
				w := maintenance.Window{Opened: maintenance.Opened{ID: "2", By: "place/host", Reason: "the VM is given 8 CPUs", Expected: "10m0s",
					At: at(8), Ends: at(8).Add(maintenance.Cap)}}
				v.Open, v.Windows = &w, []maintenance.Window{w}
			}
			say(v)
		case "model/account":
			w.Write([]byte(`{"held":"a","since":"2026-11-29T06:06:00Z","by":"agent/platform","why":"sessions stay on a","for":{"trial":"b","assistant":"b"}}`))
		}
	}))
	t.Cleanup(srv.Close)
	file := filepath.Join(t.TempDir(), "owner.token")
	os.WriteFile(file, []byte("owner-secret\n"), 0o600)
	c := config{Context: "local", Namespace: "agents", Sandbox: "box", Kubectl: "kubectl", Dispatcher: "the-client", URL: srv.URL, Token: "machine-secret", OwnerTokenFile: file}
	run := func(_ context.Context, env []string, argv ...string) ([]byte, error) {
		line := strings.Join(argv, " ")
		switch {
		case line == "the-client plan --json":
			if broken == "plan" {
				return nil, errors.New("no client here")
			}
			return []byte(`{"accounts":[
				{"account":"a","held":true,"known":true,"five_hour":{"utilization":0.54,"resets_at":"2026-11-29T12:28:00Z","read_at":"2026-11-29T11:59:00Z"},
				 "seven_day":{"utilization":0.31,"resets_at":"2026-12-04T21:00:00Z","read_at":"2026-11-29T11:59:00Z"},
				 "own":{"claude-big-1":{"utilization":0.53,"resets_at":"2026-12-04T21:00:00Z"}}},
				{"account":"b","held":false,"known":false}],
				"advice":{"account":"b","why":"its week ends sooner","switch":true}}`), nil
		case strings.HasSuffix(line, "--namespace agents get pods -o json"):
			return []byte(`{"items":[
				{"metadata":{"name":"agent-desk-0"},"status":{"phase":"Running"},"spec":{"containers":[{"resources":{"limits":{"cpu":"2","memory":"4Gi"}}},{"resources":{"limits":{"memory":"64Mi"}}}]}},
				{"metadata":{"name":"old-run"},"status":{"phase":"Succeeded"},"spec":{"containers":[{}]}}]}`), nil
		case strings.HasSuffix(line, "--namespace box get pods -o json"):
			return []byte(`{"items":[{"metadata":{"name":"trial-db-0"},"status":{"phase":"Pending"},"spec":{"containers":[{"resources":{}}]}}]}`), nil
		case strings.Contains(line, "get --raw /apis/metrics.k8s.io/v1beta1/namespaces/agents/pods"):
			if broken == "metrics" {
				return nil, errors.New("the server could not find the requested resource")
			}
			return []byte(`{"items":[{"metadata":{"name":"agent-desk-0"},"containers":[{"usage":{"cpu":"250m","memory":"1Gi"}},{"usage":{"cpu":"250000000n","memory":"1048576Ki"}}]}]}`), nil
		case strings.Contains(line, "get --raw /apis/metrics.k8s.io/v1beta1/namespaces/box/pods"):
			if broken == "metrics" {
				return nil, errors.New("the server could not find the requested resource")
			}
			return []byte(`{"items":[]}`), nil
		}
		return nil, fmt.Errorf("not expected: %s", line)
	}
	return c, run
}

// TestR2TopOneFrame: carman top --once prints every pane as text, from
// what the dispatcher, its client and the cluster say: the sessions with
// those that need the owner marked, what runs (the dispatcher's tasks and
// who is calling the model, with kind and effort where a record says them
// and unknown where not), the queue, the accounts held and their windows,
// the spend by agent today and in seven days, and the pods against their
// limits. No line is wider than the screen.
func TestR2TopOneFrame(t *testing.T) {
	c, run := topInstallation(t, "")
	d := gather(context.Background(), c, topNow, run)
	frame := d.frame(100)
	for _, want := range []string{
		"carman top | 12:00:00 | 2 need you | 2 at the model | 2 tasks | a: 5h 54% 28m, 7d 31% 5d9h",
		"== 1 sessions ==\n2 need you\n",
		"! platform/build                 busy, 2 unread for you                       heard from 1m ago",
		"! desk/report                    idle, finished 11:40, not seen               heard from 20m ago",
		"  desk/vpn                       idle, seen                                   heard from 3h ago",
		"  session/dddd4444               not running, a job's conversation            heard from 10h ago",
		"== 2 running ==\ntasks of the dispatcher: 2\n  running  agent-builder            message/m1 (kind queue, effort high, big), attempt 2\n  waiting  agent-dreamer            nightly (kind unknown, effort unknown): after the backup\n",
		"calling the model in the last 5m, at the proxy: 2 ",
		"  builder                            message   high     big-1                  30m      5    2000",
		"  trial/t1/worker                    unknown   unknown  small-1                 1m      7     12k",
		"== 3 queue ==\ngeneral: 100% of the usage; 2 not done, 4 done (the default)\n  general-5    running  Write the weekly report [effort high, for lead]\n  general-6    waiting  Look at the bill [hard, big, held: the five-hour window is at the ceiling]\n",
		"== 4 accounts ==\nheld for everybody: a, since 06:06, by agent/platform: sessions stay on a\nheld for named agents: assistant on b, trial on b\naccount a (held)\n  five-hour window    54%, resets in 28m\n  seven-day window    31%, resets in 5d9h\n  claude-big-1, its own limit    53%, resets in 5d9h\n  read 1m ago\naccount b: no reading yet\nthe plan's advice: account b: its week ends sooner\n",
		"OUT is of the proxy's latest records, which go back 1d16h: less than seven days",
		"builder                                $1.25     1    $11.25     2      2000     2000",
		"dreamer                                    -     0     $3.50     1         -        -",
		"desk                                       -     0         -     0         0      20k",
		"all                                    $1.25          $14.75",
		"runs by model, effort and kind, last seven days:\n  claude-big-1, effort high, queue: $11.25 (2 runs)\n  unknown, effort unknown, unknown: $3.50 (1 runs)\n",
		"== 6 cluster ==\nNAMESPACE  POD                                  PHASE    CPU                  MEMORY\nagents     agent-desk-0                         Running  500m of 2 (25%)      2.0Gi of 4.1Gi (49%)\nbox        trial-db-0                           Pending  ? of no limit        ? of no limit\nagents: succeeded, not listed: 1\nbuild slots: 1 held of 2 a node, 1 waiting (mode record)\n  held    lead/s-1                       pnpm run typecheck           3m past the longest hold\n  waiting desk                           go test ./...                1m\n",
	} {
		if !strings.Contains(frame, want) {
			t.Errorf("the frame lacks %q", want)
		}
	}
	if t.Failed() {
		t.Logf("the frame:\n%s", frame)
	}
	for _, l := range strings.Split(frame, "\n") {
		if utf8.RuneCountInString(l) > 100 {
			t.Errorf("a line of %d columns: %q", utf8.RuneCountInString(l), l)
		}
	}
	// The client is asked as the owner, the token by its environment.
	argv, env, err := clientCommand(c, "top", []string{"plan", "--json"}, true, nil)
	if err != nil || strings.Join(argv, " ") != "the-client plan --json" || !strings.Contains(strings.Join(env, " "), "DISPATCHER_TOKEN=owner-secret") {
		t.Errorf("how the client is asked: %v, %v, %v", argv, env, err)
	}
}

// TestR2TopAPartThatCannotBeHad: what cannot be read is said in its own
// pane, and the others are shown: no metrics API, no client for the plan,
// a dispatcher that fails for one thing, no owner's token at all.
func TestR2TopAPartThatCannotBeHad(t *testing.T) {
	c, run := topInstallation(t, "metrics")
	frame := gather(context.Background(), c, topNow, run).frame(100)
	for _, want := range []string{
		"no metrics, so not what is in use: the server could not find the requested resource",
		"agents     agent-desk-0                         Running  ? of 2               ? of 4.1Gi",
		"== 1 sessions ==\n2 need you\n",
	} {
		if !strings.Contains(frame, want) {
			t.Errorf("with no metrics, the frame lacks %q:\n%s", want, frame)
		}
	}
	c, run = topInstallation(t, "plan")
	frame = gather(context.Background(), c, topNow, run).frame(100)
	if !strings.Contains(frame, "the accounts' windows: not shown: the-client plan --json: no client here") || !strings.Contains(frame, "held for everybody: a") {
		t.Errorf("with no client:\n%s", frame)
	}
	c, run = topInstallation(t, "tasks")
	frame = gather(context.Background(), c, topNow, run).frame(100)
	if !strings.Contains(frame, "the dispatcher's tasks: not shown: ") || !strings.Contains(frame, "calling the model in the last 5m, at the proxy: 2 ") {
		t.Errorf("with the tasks failing:\n%s", frame)
	}
	// With no owner's token: the sessions and the queue, which the
	// machine's token reads, and the cluster; the rest says what it lacks.
	c, run = topInstallation(t, "")
	c.OwnerTokenFile = ""
	frame = gather(context.Background(), c, topNow, run).frame(100)
	for _, want := range []string{"== 1 sessions ==\n2 need you\n", "general-5    running", "agent-desk-0", "the spend: not shown: CARMAN_OWNER_TOKEN_FILE is not set", "which account is held: not shown: CARMAN_OWNER_TOKEN_FILE"} {
		if !strings.Contains(frame, want) {
			t.Errorf("with no owner's token, the frame lacks %q:\n%s", want, frame)
		}
	}
	c.Sandbox, c.Context = "", ""
	frame = gather(context.Background(), c, topNow, run).frame(100)
	if !strings.Contains(frame, "== 6 cluster ==\nCARMAN_CONTEXT is not set") {
		t.Errorf("with no context:\n%s", frame)
	}
}

// TestR10TopShowsAnOpenMaintenanceWindow: an open maintenance window
// (ADR 0135) is on the line above every pane, and
// first among what runs, with who opened it, why and until when; with
// none open, nothing is said of it; a dispatcher that cannot say is
// said in the pane.
func TestR10TopShowsAnOpenMaintenanceWindow(t *testing.T) {
	c, run := topInstallation(t, "window")
	frame := gather(context.Background(), c, topNow, run).frame(200)
	for _, want := range []string{
		"carman top | 12:00:00 | MAINTENANCE until 12:22 | 2 need you",
		"== 2 running ==\nMAINTENANCE window 2, opened by place/host at 11:52 for the VM is given 8 CPUs (expected 10m): until 12:22 at the latest, 22m left;",
	} {
		if !strings.Contains(frame, want) {
			t.Errorf("the frame lacks %q:\n%s", want, frame)
		}
	}
	c, run = topInstallation(t, "")
	if frame := gather(context.Background(), c, topNow, run).frame(200); strings.Contains(frame, "MAINTENANCE") || strings.Contains(frame, "maintenance") {
		t.Errorf("with no window open:\n%s", frame)
	}
	c, run = topInstallation(t, "maintenance")
	if frame := gather(context.Background(), c, topNow, run).frame(200); !strings.Contains(frame, "whether a maintenance window is open: not shown: ") {
		t.Errorf("with the dispatcher failing to say:\n%s", frame)
	}
}

// TestR2TopQuantities: what the cluster says of CPU and memory is read.
func TestR2TopQuantities(t *testing.T) {
	for in, want := range map[string]float64{"250m": 0.25, "2": 2, "1500000n": 0.0015, "64Mi": 64 << 20, "1Gi": 1 << 30, "129M": 129e6, "1048576Ki": 1 << 30, "": 0, "x": 0} {
		if got := quantity(in); got < want*0.999 || got > want*1.001 {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}

// TestR2TopScreen: the live screen at a hundred columns: the line of what
// matters, the panes' names with the one shown marked, that pane cut to
// the screen's height with what is left said, and the keys. tab and the
// numbers change the pane, j and k move the cursor among the sessions,
// enter there goes to one, q leaves.
func TestR2TopScreen(t *testing.T) {
	c, run := topInstallation(t, "")
	d := gather(context.Background(), c, topNow, run)
	st := &screenState{}
	lines := draw(d, st, 9, 100, "read 2s ago")
	if len(lines) != 9 || !strings.HasPrefix(lines[0], "carman top | 12:00:00 | 2 need you") || lines[1] != "[1 sessions]  2 running  3 queue  4 accounts  5 spend  6 cluster" ||
		lines[3] != "2 need you" || !strings.HasPrefix(lines[4], "> platform/build ") || !strings.HasPrefix(lines[5], "! desk/report ") ||
		lines[7] != "read 2s ago  (1 more lines: j)" || !strings.Contains(lines[8], "enter go to the session") {
		t.Errorf("the screen:\n%s", strings.Join(lines, "\n"))
	}
	for _, l := range lines {
		if utf8.RuneCountInString(l) > 100 {
			t.Errorf("a line of %d columns: %q", utf8.RuneCountInString(l), l)
		}
	}
	press := func(keys ...string) (quit, enter bool) {
		for _, k := range keys {
			quit, enter = st.key(k, d)
		}
		return
	}
	// Down past the end stays on the last; the pane follows the cursor.
	press("j", "j", "j", "j", "j")
	lines = draw(d, st, 9, 100, "")
	if st.Cursor != 3 || !strings.HasPrefix(lines[6], "> session/dddd4444") {
		t.Errorf("the cursor at %d:\n%s", st.Cursor, strings.Join(lines, "\n"))
	}
	if _, enter := press("k", "\r"); !enter || d.Sessions[st.Cursor].By() != "desk/vpn" {
		t.Errorf("enter on a session: %v, at %s", enter, d.Sessions[st.Cursor].By())
	}
	press("\t")
	if lines = draw(d, st, 30, 100, ""); lines[1] != "1 sessions  [2 running]  3 queue  4 accounts  5 spend  6 cluster" || !strings.HasPrefix(lines[3], "tasks of the dispatcher: 2") || strings.Contains(lines[29], "enter") {
		t.Errorf("after tab:\n%s", strings.Join(lines, "\n"))
	}
	if _, enter := press("\r"); enter {
		t.Error("enter outside the sessions goes somewhere")
	}
	press("6")
	if lines = draw(d, st, 30, 100, ""); !strings.Contains(lines[1], "[6 cluster]") || !strings.HasPrefix(lines[3], "NAMESPACE") {
		t.Errorf("after 6:\n%s", strings.Join(lines, "\n"))
	}
	press("\x1b[Z", "\x1b[Z")
	if st.Pane != 3 {
		t.Errorf("shift+tab twice from the sixth: pane %d", st.Pane+1)
	}
	for _, k := range []string{"q", "\x03"} {
		if quit, _ := press(k); !quit {
			t.Errorf("%q does not leave", k)
		}
	}
}

func TestR10TopShowsSplitOnSessionsAndRuns(t *testing.T) {
	reason := "split work -> other (other share 0.4, prior 1/0 on work/other, share)"
	s := session{Lifecycle: &message.LifecyclePeer{Task: "t1", Split: reason}}
	if !strings.Contains(s.row(topNow), reason) || !strings.Contains(taskLabels(api.Task{Split: reason}), reason) {
		t.Fatal(s.row(topNow))
	}
}

// TestR10_TopSaysTheHarnessVersionsAndTheGap (ADR new-harness-vetting).
func TestR10_TopSaysTheHarnessVersionsAndTheGap(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	v := &api.HarnessView{Promoted: "2.1.356"}
	v.Report = &harnessvet.Report{Channel: "stable", ChannelVersion: "2.1.360"}
	v.BehindSince = now.Add(-3 * 24 * time.Hour)
	v.Candidate = &harnessvet.CandidateState{Candidate: harnessvet.Candidate{Build: harnessvet.Build{Version: "2.1.360"}}, State: harnessvet.Held}
	d := topData{At: now, Harness: v}
	if got := d.harnessWords(); got != "harness 2.1.356, stable 2.1.360 (behind 3d0h), candidate 2.1.360 held" {
		t.Fatalf("%q", got)
	}
	if !strings.Contains(d.summary(), "harness 2.1.356") {
		t.Fatalf("the summary does not say it: %s", d.summary())
	}
	v.Candidate.State = harnessvet.SetAside
	if got := d.harnessWords(); !strings.HasSuffix(got, "candidate 2.1.360 set aside") {
		t.Fatalf("%q", got)
	}
	if (topData{At: now}).harnessWords() != "" {
		t.Fatal("said with the vetting off")
	}
}
