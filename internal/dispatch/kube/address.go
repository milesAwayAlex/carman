package kube

import (
	"bufio"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"carman/internal/dispatch/message"
)

// Addresses says which pod of the namespace has an address, for the egress
// proxy's meter (ADR 0050): a request to the model comes from a pod's
// address, and the pod, while it runs, is the only one with it. The pods
// are listed once and then watched, so that a lookup is a map read.
type Addresses struct {
	Client *Client
	Log    *slog.Logger
	// Settle is how long an unknown address is looked for (5s when zero).
	Settle time.Duration
	// Trials reads the namespace as one where trial installations stand
	// (ADR 0054): a pod is an agent's only if it also says which trial it
	// is of (its label trial), and its agent is then TrialAgent(trial,
	// agent), which no agent of the installation's own can be called.
	Trials bool
	// Fresh is how lately the table must have been confirmed, by a list or
	// by word from the watch, for Sure to answer from it (3s when zero).
	Fresh time.Duration

	mu     sync.RWMutex
	byIP   map[string]podObject
	listed time.Time
	// shared are addresses more than one running pod is listed with.
	shared map[string]bool
	// confirmed is when the cluster's API last said the table is as it
	// is: a list, or any word from the watch (a change, a bookmark).
	confirmed time.Time
	// changes counts the watch's changes, so that a list that was under
	// way while one arrived does not put its older picture over it.
	changes int64
	ready   chan struct{}
	once    sync.Once
	relist  sync.Mutex
}

func (a *Addresses) init() {
	a.once.Do(func() { a.ready = make(chan struct{}) })
}

func (a *Addresses) log() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
}

// Ready is closed once the pods have been listed.
func (a *Addresses) Ready() <-chan struct{} {
	a.init()
	return a.ready
}

// Lookup says whose pod has the address now: its agent, name and UID. A
// pod that is no agent's (no label agent, no AGENT_NAME) is found with an
// empty Agent.
//
// An address not seen yet may be a pod that has just started: its first
// request can come before the cluster's API has its address (seen: a job's
// harness asking three seconds after its pod was made). So an unknown
// address is looked for again, by the watch and by listing at most twice
// a second, for up to Settle (5s), before it is nobody's.
func (a *Addresses) Lookup(ctx context.Context, ip string) (message.Caller, bool) {
	if c, ok := a.find(ip); ok {
		return c, true
	}
	settle := a.Settle
	if settle == 0 {
		settle = 5 * time.Second
	}
	deadline := time.Now().Add(settle)
	for {
		a.relist.Lock()
		a.mu.RLock()
		recent := time.Since(a.listed) < 500*time.Millisecond
		a.mu.RUnlock()
		if !recent {
			if _, err := a.list(ctx); err != nil {
				a.log().Warn("listing pods to find an address", "address", ip, "error", err)
			}
		}
		a.relist.Unlock()
		if c, ok := a.find(ip); ok {
			return c, true
		}
		if !time.Now().Before(deadline) {
			return message.Caller{}, false
		}
		select {
		case <-ctx.Done():
			return message.Caller{}, false
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (a *Addresses) find(ip string) (message.Caller, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	p, ok := a.byIP[ip]
	if !ok {
		return message.Caller{}, false
	}
	agent := p.agent()
	if a.Trials {
		trial := p.Metadata.Labels["trial"]
		switch {
		case trial != "" && agent != "":
			agent = TrialAgent(trial, agent)
		case trial != "" && p.Metadata.Labels[RoleLabel] == "meter":
			// A trial's own proxy, whose meter sends on to this one: the
			// whole trial's use, under one name here; the trial's meter
			// has each agent's.
			agent = TrialAgent(trial, "proxy")
		default:
			agent = ""
		}
	}
	c := message.Caller{Agent: agent, Pod: p.Metadata.Name, PodUID: p.Metadata.UID}
	// A pod the session runner made for one session (labels it sets, in a
	// namespace agents make no pods in): its use is that session's. Not in
	// the sandbox, whose pods say what they like.
	if !a.Trials && p.Metadata.Labels[LabelLifecycle] == "session" {
		c.Session = p.Metadata.Labels[LabelSession]
	}
	return c, true
}

// The labels of a pod made for a lifecycle session (the session runner's).
const (
	LabelSession   = "session"
	LabelLifecycle = "lifecycle"
	// LifecycleVolumeJob is the lifecycle label of a Job the session tiers
	// run on a session's volume or the store (its copy, restore, archive,
	// forget).
	LifecycleVolumeJob = "volume-job"
)

// Sure is Lookup for a decision that must not rest on an old table (a
// credential kept for named agents): it answers only from a table the
// cluster's API confirmed within Fresh, listing the pods again if not, and
// says nobody when the API cannot be read or when more than one running
// pod is listed with the address.
func (a *Addresses) Sure(ctx context.Context, ip string) (message.Caller, bool) {
	if _, ok := a.Lookup(ctx, ip); !ok {
		return message.Caller{}, false
	}
	fresh := a.Fresh
	if fresh == 0 {
		fresh = 3 * time.Second
	}
	a.mu.RLock()
	stale, shared := time.Since(a.confirmed) > fresh, a.shared[ip]
	a.mu.RUnlock()
	if stale || shared {
		a.relist.Lock()
		_, err := a.list(ctx)
		a.relist.Unlock()
		if err != nil {
			a.log().Warn("the pods could not be listed to be sure of an address; it is nobody's", "address", ip, "error", err)
			return message.Caller{}, false
		}
	}
	a.mu.RLock()
	shared = a.shared[ip]
	a.mu.RUnlock()
	if shared {
		a.log().Warn("more than one running pod is listed with an address; it is nobody's", "address", ip)
		return message.Caller{}, false
	}
	return a.find(ip)
}

// TrialAgent is what an agent of a trial is called in the meter's record:
// trial/TRIAL/AGENT. A trial's name says whose it is (the session that
// stood it up, unless it chose another).
func TrialAgent(trial, agent string) string { return "trial/" + trial + "/" + agent }

type podList struct {
	Metadata struct {
		ResourceVersion string `json:"resourceVersion"`
	} `json:"metadata"`
	Items []podObject `json:"items"`
}

// list reads every pod of the namespace and replaces the index.
func (a *Addresses) list(ctx context.Context) (string, error) {
	a.init()
	a.mu.RLock()
	before := a.changes
	a.mu.RUnlock()
	var l podList
	if err := a.Client.do(ctx, http.MethodGet, a.Client.path("pods"), nil, &l); err != nil {
		return "", err
	}
	idx, shared := map[string]podObject{}, map[string]bool{}
	for _, p := range l.Items {
		for _, ip := range p.addresses() {
			if q, ok := idx[ip]; ok && q.Metadata.UID != p.Metadata.UID {
				shared[ip] = true
			}
			idx[ip] = p
		}
	}
	a.mu.Lock()
	// A change the watch brought while this list was read is newer than
	// the list may be: the table stays as the watch has it, which is
	// alive, and the list is not put over it.
	if a.changes == before || a.byIP == nil {
		a.byIP, a.shared = idx, shared
	}
	a.listed, a.confirmed = time.Now(), time.Now()
	a.mu.Unlock()
	select {
	case <-a.ready:
	default:
		close(a.ready)
	}
	return l.Metadata.ResourceVersion, nil
}

// apply is one change the watch reported.
func (a *Addresses) apply(kind string, p podObject) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.changes++
	a.confirmed = time.Now()
	for ip, q := range a.byIP {
		if q.Metadata.UID == p.Metadata.UID {
			delete(a.byIP, ip)
		}
	}
	if kind == "DELETED" {
		return
	}
	if a.shared == nil {
		a.shared = map[string]bool{}
	}
	for _, ip := range p.addresses() {
		// Another pod still listed with it: nobody's for Sure, until a
		// list shows one pod with it.
		if q, ok := a.byIP[ip]; ok && q.Metadata.UID != p.Metadata.UID {
			a.shared[ip] = true
		}
		a.byIP[ip] = p
	}
}

// Run keeps the index up to date until ctx ends: a list, then a watch from
// where the list was, and a list again whenever the watch ends.
func (a *Addresses) Run(ctx context.Context) {
	a.init()
	wait := 2 * time.Second
	listing := false
	for ctx.Err() == nil {
		rv, err := a.list(ctx)
		if err == nil && listing {
			// No watch here: the list is read again every few seconds.
			select {
			case <-ctx.Done():
			case <-time.After(3 * time.Second):
			}
			continue
		}
		if err == nil {
			wait = 2 * time.Second
			err = a.watch(ctx, rv)
			// An account that may list pods and not watch them (a trial's,
			// in the sandbox): said once, and the list does instead.
			if err != nil && strings.Contains(err.Error(), "403") {
				a.log().Warn("pods cannot be watched here; listing them every few seconds instead", "error", err)
				listing = true
				continue
			}
		}
		if err != nil && ctx.Err() == nil {
			a.log().Warn("watching pods", "error", err, "again in", wait)
			select {
			case <-ctx.Done():
			case <-time.After(wait):
			}
			wait = min(2*wait, 30*time.Second)
		}
	}
}

func (a *Addresses) watch(ctx context.Context, rv string) error {
	q := url.Values{"watch": {"1"}, "resourceVersion": {rv}, "allowWatchBookmarks": {"true"}, "timeoutSeconds": {"300"}}
	resp, err := a.Client.request(ctx, http.MethodGet, a.Client.path("pods")+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var ev struct {
			Type   string          `json:"type"`
			Object json.RawMessage `json:"object"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "ADDED", "MODIFIED", "DELETED":
			var p podObject
			if json.Unmarshal(ev.Object, &p) == nil {
				a.apply(ev.Type, p)
			}
		case "BOOKMARK":
			// Nothing changed: the watch is alive and the table is as it is.
			a.mu.Lock()
			a.confirmed = time.Now()
			a.mu.Unlock()
		case "ERROR":
			// Most often: the place in the log the watch started from is
			// gone. A new list starts again from now.
			return nil
		}
	}
	return sc.Err()
}

// addresses are the pod's while it runs; none once it has ended.
func (p podObject) addresses() []string {
	if p.ended() || p.Spec.HostNetwork {
		return nil
	}
	var out []string
	for _, a := range p.Status.PodIPs {
		if a.IP != "" {
			out = append(out, a.IP)
		}
	}
	if len(out) == 0 && p.Status.PodIP != "" {
		out = append(out, p.Status.PodIP)
	}
	return out
}
