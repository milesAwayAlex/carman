package meter

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"carman/internal/dispatch/message"
)

// slowly is a server whose /slow answers go on until they are let go.
func slowly(t *testing.T, d *Drain, s *Sender) (addr string, let chan struct{}, end func(), ended chan error) {
	t.Helper()
	let = make(chan struct{})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "begun\n")
		w.(http.Flusher).Flush()
		if r.URL.Path == "/slow" {
			<-let
		}
		io.WriteString(w, "done\n")
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	ended = make(chan error, 1)
	go func() {
		ended <- Serve(ctx, s, d, time.Second, Listener{Server: &http.Server{Handler: h}, Listener: ln})
	}()
	return ln.Addr().String(), let, cancel, ended
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// TestR10MeterDrains: a meter told to end answers what is under way to its
// end, however long after, and goes on taking requests meanwhile, each on
// a connection it then closes, so that the next goes to the pod after it;
// and it ends as the last answer does, not at its bound.
func TestR10MeterDrains(t *testing.T) {
	d := &Drain{Most: time.Minute, Quiet: 50 * time.Millisecond, Log: quiet()}
	addr, let, end, ended := slowly(t, d, &Sender{Ledger: &Ledger{}, Every: time.Hour, Log: quiet()})
	slow, err := http.Get("http://" + addr + "/slow")
	must(t, err)
	defer slow.Body.Close()
	body := bufio.NewReader(slow.Body)
	if l, _ := body.ReadString('\n'); l != "begun\n" {
		t.Fatalf("the answer began with %q", l)
	}
	before, err := http.Get("http://" + addr + "/")
	must(t, err)
	io.Copy(io.Discard, before.Body)
	before.Body.Close()
	if before.Close {
		t.Error("a connection was closed before the meter was told to end")
	}

	end()
	time.Sleep(300 * time.Millisecond) // well past Quiet: the answer under way holds it
	during, err := http.Get("http://" + addr + "/")
	if err != nil {
		t.Fatalf("a request that came while it drained: %v", err)
	}
	b, _ := io.ReadAll(during.Body)
	during.Body.Close()
	if string(b) != "begun\ndone\n" || !during.Close {
		t.Errorf("a request that came while it drained: %q, its connection closed: %v", b, during.Close)
	}
	select {
	case err := <-ended:
		t.Fatalf("the meter ended with an answer under way: %v", err)
	default:
	}
	close(let)
	if l, err := body.ReadString('\n'); l != "done\n" {
		t.Errorf("the answer under way was cut: %q %v", l, err)
	}
	select {
	case err := <-ended:
		must(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the meter did not end once nothing was under way")
	}
}

// TestR10MeterDrainIsBounded: what is under way at the bound is cut; and
// a meter with nothing under way stays for Least.
func TestR10MeterDrainIsBounded(t *testing.T) {
	d := &Drain{Most: 200 * time.Millisecond, Log: quiet()}
	addr, let, end, ended := slowly(t, d, &Sender{Ledger: &Ledger{}, Every: time.Hour, Log: quiet()})
	defer close(let)
	slow, err := http.Get("http://" + addr + "/slow")
	must(t, err)
	defer slow.Body.Close()
	start := time.Now()
	end()
	select {
	case <-ended:
	case <-time.After(lastMoment + 5*time.Second):
		t.Fatal("the meter went on past its bound")
	}
	if took := time.Since(start); took < d.Most {
		t.Errorf("the meter ended after %s with an answer under way", took)
	}

	d = &Drain{Most: time.Minute, Least: 300 * time.Millisecond, Log: quiet()}
	_, _, end, ended = slowly(t, d, &Sender{Ledger: &Ledger{}, Every: time.Hour, Log: quiet()})
	start = time.Now()
	end()
	must(t, <-ended)
	if took := time.Since(start); took < d.Least || took > 5*time.Second {
		t.Errorf("the meter with nothing under way ended after %s", took)
	}
}

// TestR10MeterCountsWhatItCuts: an answer still under way at the bound is
// cut by the meter, and is in its last records with what had come of it: a limit is not passed by what outlasts a drain.
func TestR10MeterCountsWhatItCuts(t *testing.T) {
	got, more := make(chan seen, 4), make(chan struct{})
	srv := model(t, got, more)
	defer close(more)
	up, _ := url.Parse(srv.URL)
	ledger := &Ledger{Idle: time.Hour, Longest: time.Hour}
	p := &Proxy{Upstream: up, Transport: srv.Client().Transport, CallerHeader: "X-Egress-Caller", Ledger: ledger,
		Credential: func() (string, error) { return "Bearer the-real-one", nil },
		Identify: func(context.Context, string) (message.Caller, bool) {
			return message.Caller{Agent: "desk", Pod: "desk-1"}, true
		}}
	var sent []Record
	s := &Sender{Ledger: ledger, Every: time.Hour, Meter: "egress-1", Log: quiet(), Emit: func(_ context.Context, r Record) error {
		sent = append(sent, r)
		return nil
	}}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	ctx, end := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() {
		ended <- Serve(ctx, s, &Drain{Most: 100 * time.Millisecond, Log: quiet()}, time.Second, Listener{Server: &http.Server{Handler: p}, Listener: ln})
	}()
	req, _ := http.NewRequest(http.MethodPost, "http://"+ln.Addr().String()+"/v1/messages", strings.NewReader(`{"model":"claude-haiku-5-5"}`))
	req.Header.Set("X-Egress-Caller", "10.0.0.1")
	resp, err := http.DefaultTransport.RoundTrip(req)
	must(t, err)
	defer resp.Body.Close()
	<-got
	end()
	select {
	case <-ended:
	case <-time.After(3 * lastMoment):
		t.Fatal("the meter did not end")
	}
	if len(sent) != 1 || sent[0].Requests != 1 || sent[0].Tokens["output_tokens"] == 0 {
		t.Errorf("an answer cut at the bound is recorded as %+v", sent)
	}
}

// TestR10MeterServesWhileItSends: the dispatcher restarting as the meter
// ends keeps it sending for a while; a request that comes then is
// answered and counted, not refused.
func TestR10MeterServesWhileItSends(t *testing.T) {
	ledger := &Ledger{Idle: time.Hour, Longest: time.Hour}
	count := func() {
		ledger.add(message.Caller{Agent: "desk", Pod: "desk-0"}, "claude-haiku-5-5", func(r *Record) { r.Requests++ })
	}
	count()
	var up atomic.Bool
	var requests atomic.Int64
	trying := make(chan struct{}, 100)
	s := &Sender{Ledger: ledger, Every: time.Hour, Meter: "egress-1", Retry: 10 * time.Millisecond, Log: quiet(),
		Emit: func(_ context.Context, r Record) error {
			trying <- struct{}{}
			if !up.Load() {
				return errors.New("the dispatcher is restarting")
			}
			requests.Add(r.Requests)
			return nil
		}}
	addr, _, end, ended := slowly(t, &Drain{Most: time.Minute, Log: quiet()}, s)
	end()
	<-trying
	resp, err := http.Get("http://" + addr + "/")
	if err != nil {
		t.Fatalf("a request that came while the meter sent its records: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.HasSuffix(string(b), "done\n") {
		t.Errorf("its answer: %q", b)
	}
	count()
	up.Store(true)
	must(t, <-ended)
	if n := requests.Load(); n != 2 {
		t.Errorf("%d requests recorded, not 2", n)
	}
}

// TestR10MeterEndingLeavesTheAccounts: a meter told to end switches no
// account by its rules any more and reads none, and still follows the
// log's word where it is told.
func TestR10MeterEndingLeavesTheAccounts(t *testing.T) {
	now := time.Now()
	a := &Accounts{creds: map[string]string{"one": "Bearer 1", "two": "Bearer 2"}, held: "one", Log: quiet(),
		stand: map[string]Stood{"one": {At: now, SevenDay: Window{Utilization: 1, ResetsAt: now.Add(time.Hour).Unix()}}, "two": {At: now}},
		Probe: func(context.Context, string) (LimitInfo, error) {
			t.Error("a meter told to end read an account")
			return LimitInfo{}, nil
		}}
	a.End()
	a.Read = time.Nanosecond
	a.ReadDue(context.Background())
	if a.Decide() || a.Held() != "one" {
		t.Error("a meter told to end switched accounts")
	}
	m := &Accounts{Manual: true, creds: a.creds, held: "one", Log: quiet()}
	m.End()
	m.Seed(Logged{Held: "two", HeldAt: now})
	if m.Held() != "two" {
		t.Errorf("a meter told to end holds %s, and the log says two", m.Held())
	}
}

// TestR10RenewalNotAskedByAnEndingMeter: the renewal beside a meter told
// to end is gone, so it asks nothing of it and tells the owner nothing.
func TestR10RenewalNotAskedByAnEndingMeter(t *testing.T) {
	var after func()
	file := t.TempDir() + "/refresh"
	told := 0
	r := &CodexRenew{AskFile: file, Every: time.Hour, Log: quiet(), Token: func() string { return "Bearer a" },
		Emit:  func(typ, _ string, _ time.Time, _ CodexRefusal) { told++ },
		After: func(_ time.Duration, f func()) { after = f }}
	r.Refused("Bearer a", 401, "", CodexTurnPath)
	if told != 1 || after == nil {
		t.Fatalf("a refusal before the end: %d told", told)
	}
	r.End()
	after() // unanswered: the next meter's to tell
	r.Refused("Bearer b", 401, "", CodexTurnPath)
	if told != 1 {
		t.Errorf("a meter told to end told %d more", told-1)
	}
	(*CodexRenew)(nil).End()
}

// TestR10BindingsJoin: the bindings of a meter that has started take in
// what the one before it did since: a session it placed, a move, a rest;
// and nothing over what these know better, or a person's later word.
func TestR10BindingsJoin(t *testing.T) {
	now := time.Now()
	fresh := func() *Bindings {
		b := &Bindings{Names: func() []string { return []string{"a", "b"} }, Live: true, Wait: true, Now: func() time.Time { return now }, Log: quiet()}
		if b.Join(&BindingTable{At: now, Live: true}, nil) {
			t.Error("bindings that have not taken up what was kept joined another's")
		}
		b.Resume(&BindingTable{At: now.Add(-time.Minute), Live: true, Held: now.Add(-time.Hour), Bindings: []Bound{
			{Session: "s1", Account: "a", Agent: "desk", Model: "m", Placed: now.Add(-time.Hour), Last: now.Add(-time.Minute)}}}, nil, nil, nil)
		return b
	}
	at := func(b *Bindings, s string) string { x, _ := b.Bound(s); return x.Account }

	b := fresh()
	b.Table()
	until := now.Add(time.Hour).Unix()
	if !b.Join(&BindingTable{At: now, Live: true, Held: now.Add(-time.Hour), Bindings: []Bound{
		{Session: "s1", Account: "b", Last: now, Model: "m"}, {Session: "s2", Account: "b", Agent: "lead", Last: now, Model: "m"},
		{Session: "old", Account: "b", Last: now.Add(-48 * time.Hour), Model: "m"}}},
		[]Would{{Kind: "placed", Live: true, Session: "s3", Agent: "lead", Model: "m", To: "b", At: now}}) {
		t.Error("nothing new in another's sessions")
	}
	if at(b, "s1") != "a" || at(b, "s2") != "b" || at(b, "s3") != "b" || at(b, "old") != "" {
		t.Errorf("s1 on %q, s2 on %q, s3 on %q, old on %q", at(b, "s1"), at(b, "s2"), at(b, "s3"), at(b, "old"))
	}
	if !b.OfAnother("s2", "desk") {
		t.Error("the session taken in is not its agent's")
	}
	if _, changed := b.Table(); !changed {
		t.Error("the table is not kept again after another's was taken in")
	}
	moved := []Would{{Kind: "moved", Live: true, Session: "s1", From: "a", To: "b", Limit: "five_hour", Until: until, At: now}}
	if !b.Join(nil, moved) || at(b, "s1") != "b" {
		t.Errorf("a session the other moved off a is on %q", at(b, "s1"))
	}
	if limit, _ := b.resting("a", "m", now); limit != "five_hour" {
		t.Errorf("the rest the other met is %q", limit)
	}
	if b.Join(nil, moved) {
		t.Error("the same said again is new")
	}

	// A person's word on which account to hold, after the other's table and
	// placement: their sessions are on that account, as all are, and a rest
	// of that account's from before the word is over, as the word ended it.
	b = fresh()
	b.Gather("a", now.Add(-time.Second))
	if !b.Join(&BindingTable{At: now, Live: true, Held: now.Add(-time.Hour), Bindings: []Bound{{Session: "s2", Account: "b", Last: now, Model: "m"}},
		Rests: map[string]map[string]int64{"a": {"five_hour": until}, "b": {"seven_day": until}}},
		[]Would{{Kind: "placed", Live: true, Session: "s3", To: "b", Model: "m", At: now.Add(-time.Minute)},
			{Kind: "rested", Live: true, From: "a", Limit: "seven_day", Until: until, At: now.Add(-time.Minute)}}) || at(b, "s2") != "a" || at(b, "s3") != "a" {
		t.Errorf("sessions of before the word: s2 on %q, s3 on %q", at(b, "s2"), at(b, "s3"))
	}
	if b.Join(nil, []Would{{Kind: "moved", Live: true, Session: "s2", From: "a", To: "b", At: now.Add(-time.Minute)}}); at(b, "s2") != "a" {
		t.Errorf("a move from before the word took a session off the account held, to %q", at(b, "s2"))
	}
	if limit, _ := b.resting("a", "m", now); limit != "" {
		t.Errorf("the account held rests again for %q, from before the word", limit)
	}
	if limit, _ := b.resting("b", "m", now); limit != "seven_day" {
		t.Errorf("another account's rest is %q", limit)
	}
}
