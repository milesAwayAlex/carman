package podusage

import (
	"bufio"
	"context"
	"encoding/json"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/disk"
)

// The fixtures in testdata are one reading of a busy single-node cluster
// (Kubernetes 1.36, six CPUs), taken within seconds of each other: the
// kubelet's stats summary (fields this package reads), its
// /metrics/resource (what metrics-server reads), kubectl top pods and
// nodes, /proc/pressure on the node, and the pods' labels, controllers
// and conditions. Names of one installation are replaced, and the
// summary keeps only the fields read; the figures are as read.

const home, sandbox = "agents", "sandbox"

func readJSON(t *testing.T, name string, v any) {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatal(err)
	}
}

// fakeKubelet serves summaries in turn: the last one again once they run
// out.
type fakeKubelet struct {
	summaries []Summary
	n         int
}

func (k *fakeKubelet) Nodes(context.Context) ([]disk.Node, error) {
	return []disk.Node{{Name: "node-1", Summary: "https://node-1:10250/stats/summary",
		Capacity: map[string]string{"cpu": "6", "memory": "20373484Ki"}}}, nil
}

func (k *fakeKubelet) Get(_ context.Context, _ string, v any) error {
	s := k.summaries[min(k.n, len(k.summaries)-1)]
	k.n++
	*(v.(*Summary)) = s
	return nil
}

// fakeLister lists as the API server does with the dispatcher's
// selector: Pods leaves out the pods that have ended; Named does not.
type fakeLister struct{ pods []Pod }

func (l fakeLister) Pods(_ context.Context, ns string) ([]Pod, error) {
	var out []Pod
	for _, p := range l.pods {
		if p.Metadata.Namespace == ns && p.Status.Phase != "Succeeded" && p.Status.Phase != "Failed" {
			out = append(out, p)
		}
	}
	return out, nil
}

func (l fakeLister) Named(_ context.Context, ns, name string) ([]Pod, error) {
	var out []Pod
	for _, p := range l.pods {
		if p.Metadata.Namespace == ns && p.Metadata.Name == name {
			out = append(out, p)
		}
	}
	return out, nil
}

type fakeStore struct {
	sessions map[string]SessionOf
	records  []Record
	rolls    [][2]time.Time
}

func (s *fakeStore) SessionsOf(_ context.Context, ids []string) (map[string]SessionOf, error) {
	out := map[string]SessionOf{}
	for _, id := range ids {
		if v, ok := s.sessions[id]; ok {
			out[id] = v
		}
	}
	return out, nil
}

func (s *fakeStore) RecordUsage(_ context.Context, r Record) error {
	s.records = append(s.records, r)
	return nil
}

func (s *fakeStore) RollUsage(_ context.Context, since, now time.Time) error {
	s.rolls = append(s.rolls, [2]time.Time{since, now})
	return nil
}

type fakeLog struct{ events []dispatch.Event }

func (l *fakeLog) Emit(_ context.Context, e dispatch.Event) error {
	for _, old := range l.events {
		if old.ID == e.ID {
			return nil
		}
	}
	l.events = append(l.events, e)
	return nil
}

func fixtureWatch(t *testing.T, summaries ...Summary) (*Watch, *fakeStore, *fakeLog, *time.Time) {
	t.Helper()
	var pods []Pod
	readJSON(t, "pods.json", &pods)
	if len(summaries) == 0 {
		var s Summary
		readJSON(t, "summary.json", &s)
		summaries = []Summary{s}
	}
	store := &fakeStore{sessions: map[string]SessionOf{
		// The dispatcher's records of two of the sessions in the reading.
		"6a433c64-3fd3-4b5e-bda0-fe26ca9212eb": {Agent: "lead", Task: "t1210-0521-20812998"},
		"689bc97c-548a-4dea-be5e-cfbe68e05158": {Agent: "director", Task: "t1209-2124-8a87ef2c"},
		"43f1f63b-b763-469b-b968-0af934485300": {Agent: "director", Task: "t1210-0420-00000000"},
	}}
	log := &fakeLog{}
	now := time.Date(2026, 12, 10, 5, 50, 32, 0, time.UTC)
	w := &Watch{Kubelet: &fakeKubelet{summaries: summaries}, Pods: fakeLister{pods}, Home: home, Sandbox: sandbox,
		Store: store, Log: log, Now: func() time.Time { return now }}
	return w, store, log, &now
}

// sample is a series' value and the time of the reading it is of.
type sample struct {
	v  float64
	at time.Time
}

// metricsResource reads the kubelet's /metrics/resource fixture: a
// series' value by its name and labels as written.
func metricsResource(t *testing.T) map[string]sample {
	t.Helper()
	f, err := os.Open("testdata/metrics-resource.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := map[string]sample{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 3 {
			continue
		}
		v, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			t.Fatal(err)
		}
		ms, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		out[fields[0]] = sample{v, time.UnixMilli(ms).UTC()}
	}
	return out
}

// top reads kubectl top's lines: millicores and MiB by namespace/name
// (pods) or name (nodes).
func top(t *testing.T, name string) map[string][2]float64 {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][2]float64{}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		f := strings.Fields(l)
		key, cpu, mem := f[0], f[1], f[2]
		if name == "top-pods.txt" {
			key, cpu, mem = f[0]+"/"+f[1], f[2], f[3]
		}
		if name == "top-nodes.txt" {
			mem = f[3]
		}
		c, _ := strconv.ParseFloat(strings.TrimSuffix(cpu, "m"), 64)
		m, _ := strconv.ParseFloat(strings.TrimSuffix(mem, "Mi"), 64)
		out[key] = [2]float64{c, m}
	}
	return out
}

// The figures kept are the kubelet's: each pod's working set is the one
// its /metrics/resource gives for the same reading (the kubelet reads its
// pods at moments of their own: where /metrics/resource's is another, the
// two are within a few percent), and within a few percent of kubectl
// top's (metrics-server's, read moments apart and summed over
// containers); the node's memory and CPU are kubectl top node's.
func TestR10_PodFiguresAreTheKubeletsAndKubectlTops(t *testing.T) {
	w, store, _, _ := fixtureWatch(t)
	var s Summary
	readJSON(t, "summary.json", &s)
	readAt := map[string]time.Time{}
	for _, p := range s.Pods {
		readAt[p.PodRef.UID] = p.Memory.Time
	}
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(store.records) != 1 {
		t.Fatalf("records: %d", len(store.records))
	}
	r := store.records[0]
	metrics := metricsResource(t)
	pods := top(t, "top-pods.txt")
	if len(r.Pods) != len(pods) || len(r.Pods) != 40 {
		t.Fatalf("pods kept %d, kubectl top lists %d", len(r.Pods), len(pods))
	}
	var sumMem, sumTopMem, sumCPU, sumTopCPU float64
	same := 0
	for _, p := range r.Pods {
		key := `pod_memory_working_set_bytes{namespace="` + p.Namespace + `",pod="` + p.Pod + `"}`
		want, ok := metrics[key]
		if !ok {
			t.Fatalf("%s/%s is not in /metrics/resource", p.Namespace, p.Pod)
		}
		switch {
		case want.at.Truncate(time.Second).Equal(readAt[p.UID]):
			same++
			if float64(p.Memory) != want.v {
				t.Errorf("%s/%s: working set %d, /metrics/resource %.0f of the same reading", p.Namespace, p.Pod, p.Memory, want.v)
			}
		case math.Abs(float64(p.Memory)-want.v) > 0.05*want.v:
			t.Errorf("%s/%s: working set %d, /metrics/resource %.0f", p.Namespace, p.Pod, p.Memory, want.v)
		}
		tp, ok := pods[p.Namespace+"/"+p.Pod]
		if !ok {
			t.Fatalf("%s/%s is not in kubectl top", p.Namespace, p.Pod)
		}
		mib := float64(p.Memory) / (1 << 20)
		// Read moments apart: a database under load moved by 13%.
		if d := math.Abs(mib - tp[1]); d > math.Max(8, 0.15*tp[1]) {
			t.Errorf("%s/%s: %.0f MiB, kubectl top %.0f MiB", p.Namespace, p.Pod, mib, tp[1])
		}
		sumMem, sumTopMem = sumMem+mib, sumTopMem+tp[1]
		sumCPU, sumTopCPU = sumCPU+p.CPU*1000, sumTopCPU+tp[0]
		if p.CPU < 0 || p.CPU > 6 {
			t.Errorf("%s/%s: %.3f cores", p.Namespace, p.Pod, p.CPU)
		}
	}
	if same < 35 {
		t.Errorf("only %d of the pods read at the same moment in both", same)
	}
	if math.Abs(sumMem-sumTopMem) > 0.03*sumTopMem {
		t.Errorf("all pods' memory %.0f MiB, kubectl top's %.0f MiB", sumMem, sumTopMem)
	}
	// CPU is a rate, which metrics-server takes over its own window at its
	// own moment: per pod it differs much on a busy node, in sum little.
	if math.Abs(sumCPU-sumTopCPU) > 0.15*sumTopCPU {
		t.Errorf("all pods' CPU %.0fm, kubectl top's %.0fm", sumCPU, sumTopCPU)
	}
	if len(r.Nodes) != 1 {
		t.Fatalf("nodes: %+v", r.Nodes)
	}
	n := r.Nodes[0]
	tn := top(t, "top-nodes.txt")["node-1"]
	// kubectl rounds CPU up to the millicore, memory down to the MiB.
	if got := math.Ceil(n.CPU * 1000); got != tn[0] {
		t.Errorf("node CPU %.0fm, kubectl top %.0fm", got, tn[0])
	}
	if got := math.Floor(float64(n.Memory) / (1 << 20)); got != tn[1] {
		t.Errorf("node memory %.0f MiB, kubectl top %.0f MiB", got, tn[1])
	}
	if want := metrics["node_memory_working_set_bytes"]; want.at.Truncate(time.Second).Equal(s.Node.Memory.Time) && float64(n.Memory) != want.v ||
		math.Abs(float64(n.Memory)-want.v) > 0.05*want.v {
		t.Errorf("node working set %d, /metrics/resource %.0f at %s", n.Memory, want.v, want.at)
	}
	if n.CPUCapacity != 6 || n.MemoryCapacity != 20373484<<10 || n.MemoryAvail == 0 {
		t.Errorf("node totals: %+v", n)
	}
	if n.Pods != 40 || n.Sessions != 10 {
		t.Errorf("pods %d, sessions' pods %d", n.Pods, n.Sessions)
	}
}

// Pressure is the share of the minute stalled: from two readings' totals,
// or the 60-second average for the first. Checked against /proc/pressure
// read on the node 13 seconds after the summary.
func TestR10_PressureIsTheShareOfTimeStalled(t *testing.T) {
	w, store, _, _ := fixtureWatch(t)
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	n := store.records[0].Nodes[0]
	if math.Abs(n.CPUSome-0.8941) > 1e-9 || math.Abs(n.MemorySome-0.133) > 1e-9 || math.Abs(n.MemoryFull-0.0401) > 1e-9 ||
		math.Abs(n.IOSome-0.1443) > 1e-9 || math.Abs(n.IOFull-0.0036) > 1e-9 {
		t.Errorf("first reading's pressure is not the 60-second averages: %+v", n)
	}
	var s Summary
	readJSON(t, "summary.json", &s)
	proc := procPressure(t)
	taken := time.Date(2026, 12, 10, 5, 50, 32, 0, time.UTC)
	for _, c := range []struct {
		name   string
		before PSILine
		at     time.Time
		now    PSILine
	}{
		{"cpu some", s.Node.CPU.PSI.Some, s.Node.CPU.Time, proc["cpu some"]},
		{"memory some", s.Node.Memory.PSI.Some, s.Node.Memory.Time, proc["memory some"]},
		{"memory full", s.Node.Memory.PSI.Full, s.Node.Memory.Time, proc["memory full"]},
		{"io some", s.Node.IO.PSI.Some, s.Node.IO.Time, proc["io some"]},
	} {
		got := share(c.now, taken, &psiMark{Total: c.before.Total, At: c.at})
		// Over those 13 seconds the share lies near the 10-second average
		// /proc gave at their end.
		if got < 0 || got > 1 || math.Abs(got-c.now.Avg10/100) > 0.1 {
			t.Errorf("%s: %.3f over the 13 seconds, /proc's avg10 %.2f%%", c.name, got, c.now.Avg10)
		}
	}
	if got := share(proc["cpu some"], taken, &psiMark{Total: proc["cpu some"].Total + 1, At: taken.Add(-time.Minute)}); got != proc["cpu some"].Avg60/100 {
		t.Errorf("a total that went back is not the average: %v", got)
	}
}

func procPressure(t *testing.T) map[string]PSILine {
	t.Helper()
	b, err := os.ReadFile("testdata/node-proc.txt")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]PSILine{}
	res := ""
	for _, l := range strings.Split(string(b), "\n") {
		if r, ok := strings.CutPrefix(l, "== "); ok {
			res = r
			continue
		}
		f := strings.Fields(l)
		if len(f) != 5 {
			continue
		}
		var p PSILine
		for _, kv := range f[1:] {
			k, v, _ := strings.Cut(kv, "=")
			x, _ := strconv.ParseFloat(v, 64)
			switch k {
			case "avg10":
				p.Avg10 = x
			case "avg60":
				p.Avg60 = x
			case "avg300":
				p.Avg300 = x
			case "total":
				p.Total = uint64(x)
			}
		}
		out[res+" "+f[0]] = p
	}
	return out
}

// CPU is the mean over the minute from the cumulative counters of two
// readings, the kubelet's own rate for the first, and again the rate
// where the counter went back (a pod's cgroup made anew).
func TestR10_CPUIsTheMeanBetweenReadings(t *testing.T) {
	var first Summary
	readJSON(t, "summary.json", &first)
	var second Summary
	readJSON(t, "summary.json", &second)
	for i := range second.Pods {
		c := second.Pods[i].CPU
		c.Time = c.Time.Add(time.Minute)
		total := *c.UsageCoreNanoSeconds + uint64(i)*1e9 // i core-seconds in the minute
		c.UsageCoreNanoSeconds = &total
		if i == 3 {
			back := uint64(1)
			c.UsageCoreNanoSeconds = &back
		}
	}
	nc := second.Node.CPU
	nc.Time = nc.Time.Add(time.Minute)
	nt := *nc.UsageCoreNanoSeconds + 300e9
	nc.UsageCoreNanoSeconds = &nt
	w, store, _, now := fixtureWatch(t, first, second)
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Minute)
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	byUID := map[string]PodSample{}
	for _, p := range store.records[1].Pods {
		byUID[p.UID] = p
	}
	for i, p := range second.Pods {
		got := byUID[p.PodRef.UID].CPU
		want := float64(i) / 60
		if i == 3 {
			want = float64(*p.CPU.UsageNanoCores) / 1e9
		}
		if math.Abs(got-want) > 1e-9 {
			t.Errorf("%s: %.6f cores, want %.6f", p.PodRef.Name, got, want)
		}
	}
	if got := store.records[1].Nodes[0].CPU; math.Abs(got-5) > 1e-9 {
		t.Errorf("node: %.6f cores, want 5", got)
	}
	// The rows are rolled from the last roll on: from nothing after a
	// start, then from the pass before.
	if len(store.rolls) != 2 || !store.rolls[0][0].IsZero() || !store.rolls[1][0].Equal(store.rolls[0][1]) || !store.rolls[1][1].Equal(*now) {
		t.Errorf("rolls: %v", store.rolls)
	}
}

// Owners are derived from what the pods and the dispatcher's records say,
// never from a name; where they cannot be, the reason is kept.
func TestR10_OwnersAreDerivedNotGuessed(t *testing.T) {
	w, store, _, _ := fixtureWatch(t)
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := map[string]Owner{}
	for _, p := range store.records[0].Pods {
		got[p.Namespace+"/"+p.Pod] = p.Owner
	}
	want := map[string]Owner{
		"agents/agent-desk-0":                {Kind: KindStanding, Agent: "desk", Object: "StatefulSet/agent-desk"},
		"agents/cmem-0":                      {Kind: KindService, Object: "StatefulSet/cmem"},
		"agents/dispatcher-56bdf8f754-kvm7q": {Kind: KindService, Object: "ReplicaSet/dispatcher-56bdf8f754"},
		"agents/lifecycle-start-6a433c64-3fd3-4b5e-bda0-fe26ca9212e-xf59d1cs685": {Kind: KindSession, Agent: "lead",
			Session: "6a433c64-3fd3-4b5e-bda0-fe26ca9212eb", Task: "t1210-0521-20812998",
			Object: "Job/lifecycle-start-6a433c64-3fd3-4b5e-bda0-fe26ca9212e-xf59d1af3-1"},
		// A session's turn for a message is the session's pod too.
		"agents/message-1209-2239-a6c334376398-x116252c1-1-9bps5": {Kind: KindSession, Agent: "director",
			Session: "689bc97c-548a-4dea-be5e-cfbe68e05158", Task: "t1209-2124-8a87ef2c",
			Object: "Job/message-1209-2239-a6c334376398-x116252c1-1"},
		// A session the records do not know: its agent from the label,
		// no task.
		"agents/lifecycle-start-7805cc84-4dc2-4a0c-b4f7-e3d6f5aeef3-x7f4a68sdk6": {Kind: KindSession, Agent: "director",
			Session: "7805cc84-4dc2-4a0c-b4f7-e3d6f5aeef39", Object: "Job/lifecycle-start-7805cc84-4dc2-4a0c-b4f7-e3d6f5aeef3-x7f4a6550-1",
			Unknown: UnknownNoSession},
		// The runner's copy of a session's volume: the session's agent and
		// task from the records.
		"agents/copy-43f1f63b-b763-469b-b968-0af934485300-1796881406-r4h8f": {Kind: KindRunner, Agent: "director",
			Session: "43f1f63b-b763-469b-b968-0af934485300", Task: "t1210-0420-00000000",
			Object: "Job/copy-43f1f63b-b763-469b-b968-0af934485300-1796881406"},
		"agents/copy-4f31d736-ced5-4764-aca5-391a26cd51bf-1796881136-b7cjz": {Kind: KindRunner,
			Session: "4f31d736-ced5-4764-aca5-391a26cd51bf", Object: "Job/copy-4f31d736-ced5-4764-aca5-391a26cd51bf-1796881136",
			Unknown: UnknownNoSession},
		// The sandbox's stack, made before any maker was recorded: its
		// Deployment, and why no more.
		"sandbox/t1-stack-api-5596cbdf9c-mvsdg": {Kind: KindSandbox, Object: "ReplicaSet/t1-stack-api-5596cbdf9c", Unknown: UnknownNoMaker},
		"kube-system/coredns-65c9fc767d-6l5dz":  {Kind: KindOther, Unknown: UnknownNotRead},
		"services/postgres-0":                   {Kind: KindOther, Unknown: UnknownNotRead},
	}
	for k, o := range want {
		if got[k] != o {
			t.Errorf("%s:\n got %+v\nwant %+v", k, got[k], o)
		}
	}
	for k, o := range got {
		if o.Kind == "" || (o.Agent == "" && o.Session == "" && o.Trial == "" && o.Object == "" && o.Unknown == "") {
			t.Errorf("%s: an owner with nothing said: %+v", k, o)
		}
	}
}

// A sandbox pod's maker, as the sandbox's admission policy records it,
// is the maker pod's owner, before anything its own labels say; a trial's
// pods are their trial's.
func TestR10_ASandboxPodIsItsMakersAndATrialsItsTrials(t *testing.T) {
	var pods []Pod
	readJSON(t, "pods.json", &pods)
	byUID := map[string]Pod{}
	var session Pod
	for _, p := range pods {
		byUID[p.Metadata.UID] = p
		if p.Metadata.Name == "lifecycle-start-6a433c64-3fd3-4b5e-bda0-fe26ca9212e-xf59d1cs685" {
			session = p
		}
	}
	var made Pod
	made.Metadata.Namespace, made.Metadata.Name = sandbox, "cache-0"
	made.Metadata.Labels = map[string]string{LabelMadeBy: session.Metadata.UID}
	o := withRecords(ownerOf(made, home, byUID), map[string]SessionOf{"6a433c64-3fd3-4b5e-bda0-fe26ca9212eb": {Agent: "lead", Task: "t1"}})
	if o != (Owner{Kind: KindSandbox, Agent: "lead", Session: "6a433c64-3fd3-4b5e-bda0-fe26ca9212eb", Task: "t1"}) {
		t.Errorf("made by a session: %+v", o)
	}
	made.Metadata.Labels[LabelMadeBy] = "0000-gone"
	if o := ownerOf(made, home, byUID); o.Kind != KindSandbox || o.Unknown != UnknownMakerGone || o.Agent != "" {
		t.Errorf("made by a pod that has gone: %+v", o)
	}
	var trial Pod
	trial.Metadata.Namespace, trial.Metadata.Name = sandbox, "t-a-dispatcher-0"
	trial.Metadata.Labels = map[string]string{"trial": "t-a", "agent": "dreamer"}
	if o := ownerOf(trial, home, byUID); o != (Owner{Kind: KindTrial, Trial: "t-a", Agent: "dreamer"}) {
		t.Errorf("a trial's: %+v", o)
	}
	// A trial's pod with a maker is its maker's: the agent its own labels
	// claim is not taken, and its trial is kept.
	trial.Metadata.Labels[LabelMadeBy] = session.Metadata.UID
	o = withRecords(ownerOf(trial, home, byUID), map[string]SessionOf{"6a433c64-3fd3-4b5e-bda0-fe26ca9212eb": {Agent: "lead", Task: "t1"}})
	if o != (Owner{Kind: KindTrial, Trial: "t-a", Agent: "lead", Session: "6a433c64-3fd3-4b5e-bda0-fe26ca9212eb", Task: "t1"}) {
		t.Errorf("a trial's made by a session: %+v", o)
	}
	trial.Metadata.Labels[LabelMadeBy] = "0000-gone"
	if o := ownerOf(trial, home, byUID); o != (Owner{Kind: KindTrial, Trial: "t-a", Unknown: UnknownMakerGone}) {
		t.Errorf("a trial's whose maker has gone: %+v", o)
	}
}

// A pod of the namespaces read that is not scheduled a minute after it
// was made is recorded once, with the scheduler's reason; when it is
// scheduled, its wait is kept.
func TestR10_AnUnscheduledPodIsRecordedOnceWithTheSchedulersReason(t *testing.T) {
	w, store, log, now := fixtureWatch(t)
	var p Pod
	p.Metadata.Namespace, p.Metadata.Name, p.Metadata.UID = home, "lifecycle-start-aaaa-x1", "uid-waiting"
	p.Metadata.Labels = map[string]string{"lifecycle": "session", "session": "6a433c64-3fd3-4b5e-bda0-fe26ca9212eb", "agent": "lead"}
	p.Metadata.CreationTimestamp = now.Add(-30 * time.Second)
	p.Status.Phase = "Pending"
	p.Status.Conditions = append(p.Status.Conditions, struct {
		Type               string    `json:"type"`
		Status             string    `json:"status"`
		Reason             string    `json:"reason"`
		Message            string    `json:"message"`
		LastTransitionTime time.Time `json:"lastTransitionTime"`
	}{Type: "PodScheduled", Status: "False", Reason: "Unschedulable",
		Message: "0/1 nodes are available: 1 Insufficient memory. preemption: 0/1 nodes are available: 1 No preemption victims found for incoming pod."})
	lister := w.Pods.(fakeLister)
	lister.pods = append(lister.pods, p)
	w.Pods = lister
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(log.events) != 0 {
		t.Fatalf("told before a minute: %+v", log.events)
	}
	for _, d := range []time.Duration{31 * time.Second, time.Minute} {
		*now = now.Add(d)
		if err := w.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(log.events) != 1 || log.events[0].Type != TypeUnscheduled || log.events[0].Subject != home+"/lifecycle-start-aaaa-x1" {
		t.Fatalf("events: %+v", log.events)
	}
	var u Unscheduled
	json.Unmarshal(log.events[0].Data, &u)
	if u.Reason != "Unschedulable" || !strings.Contains(u.Message, "Insufficient memory") || u.Owner.Agent != "lead" ||
		u.Owner.Task != "t1210-0521-20812998" || !u.Created.Equal(p.Metadata.CreationTimestamp) {
		t.Errorf("unscheduled: %+v", u)
	}
	var last Start
	for _, s := range store.records[len(store.records)-1].Starts {
		if s.UID == "uid-waiting" {
			last = s
		}
	}
	if !last.Scheduled.IsZero() || last.Reason != "Unschedulable" {
		t.Errorf("start while waiting: %+v", last)
	}
	// Scheduled after all.
	lister = w.Pods.(fakeLister)
	sched := &lister.pods[len(lister.pods)-1].Status.Conditions[0]
	sched.Status, sched.Reason, sched.Message, sched.LastTransitionTime = "True", "", "", now.Add(-10*time.Second)
	*now = now.Add(time.Minute)
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(log.events) != 1 {
		t.Errorf("told again: %+v", log.events)
	}
	found := 0
	for _, s := range store.records[len(store.records)-1].Starts {
		if s.UID == "uid-waiting" {
			found++
			if s.Scheduled.Sub(s.Created) != time.Minute+51*time.Second {
				t.Errorf("waited %s", s.Scheduled.Sub(s.Created))
			}
		}
	}
	if found != 1 {
		t.Errorf("start recorded %d times", found)
	}
	// Once recorded scheduled, it is not written again.
	*now = now.Add(time.Minute)
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, s := range store.records[len(store.records)-1].Starts {
		if s.UID == "uid-waiting" {
			t.Errorf("recorded again: %+v", s)
		}
	}
	// One deleted before it was scheduled is recorded gone, once, and is
	// not left waiting.
	lister = w.Pods.(fakeLister)
	q := p
	q.Metadata.Name, q.Metadata.UID = "lifecycle-start-bbbb-x1", "uid-deleted"
	q.Metadata.CreationTimestamp = *now
	q.Status.Conditions = slices.Clone(q.Status.Conditions) // p's is scheduled by now
	q.Status.Conditions[0].Status, q.Status.Conditions[0].Reason = "False", "Unschedulable"
	lister.pods = append(lister.pods, q)
	w.Pods = lister
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	lister.pods = lister.pods[:len(lister.pods)-1]
	w.Pods = lister
	*now = now.Add(time.Minute)
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	var gone []Start
	for _, s := range store.records[len(store.records)-1].Starts {
		if s.UID == "uid-deleted" {
			gone = append(gone, s)
		}
	}
	if len(gone) != 1 || !gone[0].Gone.Equal(*now) || !gone[0].Scheduled.IsZero() || gone[0].Reason != "Unschedulable" {
		t.Errorf("deleted unscheduled: %+v", gone)
	}
	*now = now.Add(time.Minute)
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, s := range store.records[len(store.records)-1].Starts {
		if s.UID == "uid-deleted" {
			t.Errorf("gone recorded again: %+v", s)
		}
	}
}

// A pod that waited to be scheduled, and then was scheduled and ended
// between two readings, is left out of the listing (it has ended); it is
// recorded with its wait, not as deleted unscheduled. One that ended
// unscheduled, or whose name is another pod's since, is recorded gone.
func TestR10_AWaitingPodThatEndedBetweenReadingsKeepsItsWait(t *testing.T) {
	w, store, _, now := fixtureWatch(t)
	pending := func(name, uid string) Pod {
		var p Pod
		p.Metadata.Namespace, p.Metadata.Name, p.Metadata.UID = home, name, uid
		p.Metadata.Labels = map[string]string{"lifecycle": "copy", "session": "6a433c64-3fd3-4b5e-bda0-fe26ca9212eb"}
		p.Metadata.CreationTimestamp = now.Add(-30 * time.Second)
		p.Status.Phase = "Pending"
		p.Status.Conditions = append(p.Status.Conditions, struct {
			Type               string    `json:"type"`
			Status             string    `json:"status"`
			Reason             string    `json:"reason"`
			Message            string    `json:"message"`
			LastTransitionTime time.Time `json:"lastTransitionTime"`
		}{Type: "PodScheduled", Status: "False", Reason: "Unschedulable", Message: "0/1 nodes are available: 1 Insufficient memory."})
		return p
	}
	lister := w.Pods.(fakeLister)
	n := len(lister.pods)
	lister.pods = append(lister.pods, pending("copy-a", "uid-copy-a"), pending("copy-b", "uid-copy-b"), pending("copy-c", "uid-copy-c"))
	w.Pods = lister
	for range 3 {
		if err := w.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		*now = now.Add(time.Minute)
	}
	// Between two readings: a is scheduled, runs and succeeds; b fails
	// unscheduled; c is deleted and another pod is made with its name.
	a, b, c := &lister.pods[n], &lister.pods[n+1], &lister.pods[n+2]
	a.Status.Phase = "Succeeded"
	a.Status.Conditions[0].Status, a.Status.Conditions[0].Reason, a.Status.Conditions[0].Message = "True", "", ""
	a.Status.Conditions[0].LastTransitionTime = now.Add(-20 * time.Second)
	b.Status.Phase = "Failed"
	c.Metadata.UID, c.Status.Phase = "uid-copy-c2", "Succeeded"
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := map[string]Start{}
	for _, s := range store.records[len(store.records)-1].Starts {
		if strings.HasPrefix(s.UID, "uid-copy-") {
			if _, twice := got[s.UID]; twice {
				t.Errorf("%s recorded twice", s.UID)
			}
			got[s.UID] = s
		}
	}
	created := lister.pods[n].Metadata.CreationTimestamp
	if s := got["uid-copy-a"]; !s.Gone.IsZero() || s.Scheduled.Sub(created) != 3*time.Minute+10*time.Second || s.Reason != "" {
		t.Errorf("scheduled and ended between readings: %+v", s)
	}
	if s := got["uid-copy-b"]; !s.Gone.Equal(*now) || !s.Scheduled.IsZero() || s.Reason != "Unschedulable" {
		t.Errorf("ended unscheduled: %+v", s)
	}
	if s := got["uid-copy-c"]; !s.Gone.Equal(*now) || !s.Scheduled.IsZero() {
		t.Errorf("deleted, its name another's: %+v", s)
	}
	if len(got) != 3 || len(w.waiting) != 0 {
		t.Errorf("recorded %+v, still waiting %+v", got, w.waiting)
	}
	*now = now.Add(time.Minute)
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, s := range store.records[len(store.records)-1].Starts {
		if strings.HasPrefix(s.UID, "uid-copy-") {
			t.Errorf("recorded again: %+v", s)
		}
	}
}

func TestR10_QuantitiesAsTheAPIWritesThem(t *testing.T) {
	for q, want := range map[string]float64{"6": 6, "5800m": 5.8, "0.5": 0.5} {
		if got, err := Cores(q); err != nil || got != want {
			t.Errorf("%s: %v %v", q, got, err)
		}
	}
	if _, err := Cores("six"); err == nil {
		t.Error("six is cores")
	}
	if got, err := Bytes("20373484Ki"); err != nil || got != 20373484<<10 {
		t.Errorf("Ki: %v %v", got, err)
	}
	if by, err := ParseBy(""); err != nil || strings.Join(by, ",") != "kind,agent" {
		t.Errorf("default grouping: %v %v", by, err)
	}
	if _, err := ParseBy("agent,colour"); err == nil {
		t.Error("colour is a grouping")
	}
	now := time.Now()
	if StepFor(now.Add(-time.Hour), now) != 60 || StepFor(now.Add(-48*time.Hour), now) != 300 || StepFor(now.Add(-30*24*time.Hour), now) != 3600 {
		t.Error("steps")
	}
}
