package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// TestR10AddressesSayWhoseIsAnAddress: the meter's index (ADR 0050) finds
// a running pod by its address, its agent by label or AGENT_NAME; a pod
// that has ended, a pod on the node's network and an unknown address are
// nobody; a pod that started after the list is found by listing again;
// the watch's changes move an address from a pod that ended to the next.
func TestR10AddressesSayWhoseIsAnAddress(t *testing.T) {
	pods := `{"metadata":{"resourceVersion":"7"},"items":[
		{"metadata":{"name":"a","uid":"u-a","labels":{"agent":"dreamer"}},"status":{"phase":"Running","podIP":"10.0.0.1","podIPs":[{"ip":"10.0.0.1"}]}},
		{"metadata":{"name":"e","uid":"u-e"},"spec":{"containers":[{"env":[{"name":"AGENT_NAME","value":"usage"}]}]},"status":{"phase":"Running","podIP":"10.0.0.2"}},
		{"metadata":{"name":"done","uid":"u-d","labels":{"agent":"old"}},"status":{"phase":"Succeeded","podIP":"10.0.0.3"}},
		{"metadata":{"name":"host","uid":"u-h","labels":{"agent":"x"}},"spec":{"hostNetwork":true},"status":{"phase":"Running","podIP":"192.168.0.9"}},
		{"metadata":{"name":"svc","uid":"u-s"},"status":{"phase":"Running","podIP":"10.0.0.5"}}%s]}`
	var lists atomic.Int32
	late := make(chan struct{})
	events := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/namespaces/carman/pods" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.Query().Get("watch") == "1" {
			w.(http.Flusher).Flush()
			for {
				select {
				case ev := <-events:
					fmt.Fprintln(w, ev)
					w.(http.Flusher).Flush()
				case <-r.Context().Done():
					return
				}
			}
		}
		lists.Add(1)
		extra := ""
		select {
		case <-late:
			extra = `,{"metadata":{"name":"new","uid":"u-n","labels":{"agent":"desk"}},"status":{"phase":"Running","podIP":"10.0.0.7"}}`
		default:
		}
		fmt.Fprintf(w, pods, extra)
	}))
	defer srv.Close()
	a := &Addresses{Client: &Client{Base: srv.URL, Namespace: "carman", HTTP: srv.Client()}, Settle: 1200 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.Run(ctx)
	<-a.Ready()

	if c, ok := a.Lookup(ctx, "10.0.0.1"); !ok || c.Agent != "dreamer" || c.Pod != "a" || c.PodUID != "u-a" {
		t.Errorf("by label: %+v %v", c, ok)
	}
	if c, ok := a.Lookup(ctx, "10.0.0.2"); !ok || c.Agent != "usage" {
		t.Errorf("by AGENT_NAME: %+v %v", c, ok)
	}
	if c, ok := a.Lookup(ctx, "10.0.0.5"); !ok || c.Agent != "" {
		t.Errorf("a pod that is no agent's is found with no agent: %+v %v", c, ok)
	}
	for _, ip := range []string{"10.0.0.3", "192.168.0.9", "10.9.9.9"} {
		if c, ok := a.Lookup(ctx, ip); ok {
			t.Errorf("%s: %+v", ip, c)
		}
	}
	// A pod the API does not show yet when its first request comes is
	// found once it does, within the settling time.
	go func() { time.Sleep(150 * time.Millisecond); close(late) }()
	if c, ok := a.Lookup(ctx, "10.0.0.7"); !ok || c.Agent != "desk" {
		t.Errorf("a pod that started after the list: %+v %v (lists: %d)", c, ok, lists.Load())
	}
	events <- `{"type":"MODIFIED","object":{"metadata":{"name":"a","uid":"u-a","labels":{"agent":"dreamer"}},"status":{"phase":"Succeeded","podIP":"10.0.0.1"}}}`
	events <- `{"type":"ADDED","object":{"metadata":{"name":"b","uid":"u-b","labels":{"agent":"builder"}},"status":{"phase":"Running","podIP":"10.0.0.1"}}}`
	deadline := time.Now().Add(2 * time.Second)
	for {
		c, ok := a.find("10.0.0.1")
		if ok && c.Agent == "builder" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after the watch: 10.0.0.1 is %+v %v", c, ok)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// In a namespace where trials stand, a pod is a trial's agent only if it
// says which trial it is of, and is named for the trial.
func TestAddressesOfTrials(t *testing.T) {
	pod := func(name, ip string, labels map[string]string) podObject {
		var p podObject
		p.Metadata.Name, p.Metadata.UID, p.Metadata.Labels = name, name+"-uid", labels
		p.Status.Phase, p.Status.PodIP = "Running", ip
		return p
	}
	a := &Addresses{Trials: true, byIP: map[string]podObject{
		"10.1.0.1": pod("t1-agent", "10.1.0.1", map[string]string{"trial": "t1", "agent": "surveyor"}),
		"10.1.0.2": pod("database", "10.1.0.2", map[string]string{"trial": "t1"}),
		"10.1.0.3": pod("stray", "10.1.0.3", map[string]string{"agent": "surveyor"}),
		"10.1.0.4": pod("t1-egress", "10.1.0.4", map[string]string{"trial": "t1", RoleLabel: "meter"}),
	}}
	for ip, want := range map[string]string{"10.1.0.1": "trial/t1/surveyor", "10.1.0.2": "", "10.1.0.3": "", "10.1.0.4": "trial/t1/proxy"} {
		if c, ok := a.find(ip); !ok || c.Agent != want {
			t.Errorf("%s is %q (found %v), want %q", ip, c.Agent, ok, want)
		}
	}
}

// TestR10AddressesAreSureOrSayNobody: for a credential kept for named
// agents (ADR 0085) the meter answers
// only from a table the cluster's API confirmed lately. When the API
// cannot be read and the table is old, an address is nobody's; so is one
// that two running pods are listed with; and a list that was being read
// while the watch brought a change is not put over the change.
func TestR10AddressesAreSureOrSayNobody(t *testing.T) {
	one := `{"metadata":{"name":"desk-0","uid":"u-1","labels":{"agent":"desk"}},"status":{"phase":"Running","podIP":"10.0.0.1"}}`
	other := `{"metadata":{"name":"job-1","uid":"u-2","labels":{"agent":"job"}},"status":{"phase":"Running","podIP":"10.0.0.1"}}`
	var items atomic.Value
	items.Store(one)
	var down atomic.Bool
	var lists atomic.Int32
	hold, held := make(chan struct{}), make(chan struct{}, 1)
	var holding atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		lists.Add(1)
		body := fmt.Sprintf(`{"metadata":{"resourceVersion":"1"},"items":[%s]}`, items.Load())
		if holding.Load() {
			held <- struct{}{}
			<-hold
		}
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	a := &Addresses{Client: &Client{Base: srv.URL, Namespace: "carman", HTTP: srv.Client()}, Settle: 300 * time.Millisecond, Fresh: 150 * time.Millisecond}
	ctx := context.Background()
	if _, err := a.list(ctx); err != nil {
		t.Fatal(err)
	}
	// Confirmed just now: answered from the table, with no list.
	n := lists.Load()
	if c, ok := a.Sure(ctx, "10.0.0.1"); !ok || c.Agent != "desk" || lists.Load() != n {
		t.Fatalf("a fresh table: %+v, %v, %d lists", c, ok, lists.Load()-n)
	}
	// Old: the pods are listed again before it answers.
	time.Sleep(200 * time.Millisecond)
	if c, ok := a.Sure(ctx, "10.0.0.1"); !ok || c.Agent != "desk" || lists.Load() != n+1 {
		t.Fatalf("an old table: %+v, %v, %d lists", c, ok, lists.Load()-n)
	}
	// Old, and the API does not answer: nobody, though the table has it.
	time.Sleep(200 * time.Millisecond)
	down.Store(true)
	if c, ok := a.Sure(ctx, "10.0.0.1"); ok {
		t.Errorf("an old table and no API: %+v", c)
	}
	if c, ok := a.Lookup(ctx, "10.0.0.1"); !ok || c.Agent != "desk" {
		t.Errorf("Lookup, for the model, still answers from the table: %+v, %v", c, ok)
	}
	down.Store(false)
	// Word from the watch confirms the table as a list does.
	a.mu.Lock()
	a.confirmed = time.Now()
	a.mu.Unlock()
	n = lists.Load()
	if _, ok := a.Sure(ctx, "10.0.0.1"); !ok || lists.Load() != n {
		t.Errorf("confirmed by the watch: %v, %d lists", ok, lists.Load()-n)
	}
	// Two running pods listed with the address: nobody's.
	items.Store(one + "," + other)
	time.Sleep(200 * time.Millisecond)
	if c, ok := a.Sure(ctx, "10.0.0.1"); ok {
		t.Errorf("an address two pods are listed with: %+v", c)
	}
	// The same seen by the watch: the second pod comes while the first is still listed.
	items.Store(one)
	if _, err := a.list(ctx); err != nil {
		t.Fatal(err)
	}
	var second podObject
	json.Unmarshal([]byte(other), &second)
	a.apply("ADDED", second)
	items.Store(one + "," + other)
	if c, ok := a.Sure(ctx, "10.0.0.1"); ok {
		t.Errorf("a second pod with the address, by the watch: %+v", c)
	}
	// A list read while the watch brought a change: the first pod went and
	// the second has the address; the list, which still has the first, is
	// not put over that.
	items.Store(one)
	if _, err := a.list(ctx); err != nil {
		t.Fatal(err)
	}
	var first podObject
	json.Unmarshal([]byte(one), &first)
	holding.Store(true)
	done := make(chan error, 1)
	go func() { _, err := a.list(ctx); done <- err }()
	<-held
	holding.Store(false)
	a.apply("DELETED", first)
	a.apply("ADDED", second)
	close(hold)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if c, ok := a.find("10.0.0.1"); !ok || c.Agent != "job" {
		t.Errorf("an older list was put over the watch's change: %+v, %v", c, ok)
	}
}

// TestR10AddressesSayThePodsSession: a pod the session runner made for a
// lifecycle session is found with that session, which the meter charges
// its use to (ADR new-meter-attribution); a pod made for none, a volume's
// job, and any pod where trials stand, whose labels are its own word, are
// found with none.
func TestR10AddressesSayThePodsSession(t *testing.T) {
	const s = "0f8fad5b-d9cb-469f-a165-70867728950e"
	pod := func(name, ip string, labels map[string]string) podObject {
		var p podObject
		p.Metadata.Name, p.Metadata.UID, p.Metadata.Labels = name, name+"-uid", labels
		p.Status.Phase, p.Status.PodIP = "Running", ip
		return p
	}
	pods := map[string]podObject{
		"10.1.0.1": pod("lifecycle-start", "10.1.0.1", map[string]string{"agent": "news", LabelLifecycle: "session", LabelSession: s}),
		"10.1.0.2": pod("agent-news-0", "10.1.0.2", map[string]string{"agent": "news", LabelSession: s}),
		"10.1.0.3": pod("volume-job", "10.1.0.3", map[string]string{"agent": "news", LabelLifecycle: "volume-job", LabelSession: s}),
	}
	a := &Addresses{byIP: pods}
	for ip, want := range map[string]string{"10.1.0.1": s, "10.1.0.2": "", "10.1.0.3": ""} {
		if c, ok := a.find(ip); !ok || c.Session != want || c.Agent != "news" {
			t.Errorf("%s: %+v (found %v), want session %q", ip, c, ok, want)
		}
	}
	trials := &Addresses{Trials: true, byIP: map[string]podObject{
		"10.1.0.1": pod("t1-agent", "10.1.0.1", map[string]string{"trial": "t1", "agent": "news", LabelLifecycle: "session", LabelSession: s}),
	}}
	if c, _ := trials.find("10.1.0.1"); c.Session != "" {
		t.Errorf("a sandbox pod's own word on its session was taken: %+v", c)
	}
}
