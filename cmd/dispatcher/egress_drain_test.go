package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/meter"
)

// logOfTwo is a dispatcher two meters keep their bindings with.
type logOfTwo struct {
	mu     sync.Mutex
	table  *meter.BindingTable
	since  []meter.Would
	tables []string // whose table was kept, in order
	asked  []string // what the accounts were asked with
}

func (l *logOfTwo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch r.URL.Path {
	case "/v1/meter/accounts":
		l.asked = append(l.asked, r.URL.RawQuery)
		json.NewEncoder(w).Encode(meter.Logged{Held: "a", HeldAt: time.Now().Add(-time.Hour)})
	case "/v1/meter/bindings":
		json.NewEncoder(w).Encode(api.KeptBindings{Table: l.table, Since: l.since})
	default:
		raw, _ := io.ReadAll(r.Body)
		var one struct {
			Type string          `json:"type"`
			Data json.RawMessage `json:"data"`
		}
		if json.Unmarshal(raw, &one) != nil {
			return
		}
		switch one.Type {
		case meter.TypeBindingTable:
			t := &meter.BindingTable{}
			json.Unmarshal(one.Data, t)
			l.table, l.since, l.tables = t, nil, append(l.tables, t.Meter)
		case meter.TypeBinding:
			var d meter.Would
			json.Unmarshal(one.Data, &d)
			l.since = append(l.since, d)
		}
	}
}

func (l *logOfTwo) kept() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.tables...)
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// TestR10TheEndingMeterHandsItsTableOver: a meter told to end keeps its
// table at once, while it still answers, and none after it, so that the
// table in the log is the next meter's; what it does until it ends is told
// as before.
func TestR10TheEndingMeterHandsItsTableOver(t *testing.T) {
	l := &logOfTwo{}
	srv := httptest.NewServer(l)
	defer srv.Close()
	dispatcher := func() (*api.Client, error) { return &api.Client{URL: srv.URL, Token: "m"}, nil }
	accounts := heldOfTwo(t, "a", nil)
	would := make(chan meter.Would, 16)
	b := &meter.Bindings{Names: accounts.Names, Live: true, Wait: true, Told: func(w meter.Would) { would <- w }}
	told, tell := context.WithCancel(context.Background())
	ctx, end := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		bindingsLoop(ctx, told, b, would, dispatcher, "first", time.Hour, accounts, func(context.Context) error { return nil }, quietLog())
	}()
	wait := func(what string, ok func() bool) {
		t.Helper()
		for by := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(by) {
				t.Fatalf("not within ten seconds: %s", what)
			}
		}
	}
	wait("the bindings taken up", b.Taken)
	b.Ask(meter.Asked{Session: "s1", Agent: "desk", Model: "m", Message: true, Actual: "a"})
	tell()
	wait("the table kept as it is told to end", func() bool { return len(l.kept()) == 1 })
	b.Ask(meter.Asked{Session: "s2", Agent: "desk", Model: "m", Message: true, Actual: "a"})
	end()
	<-done
	if k := l.kept(); len(k) != 1 || k[0] != "first" {
		t.Errorf("tables kept: %v, not the first's one", k)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.table.Bindings) != 1 || l.table.Bindings[0].Session != "s1" {
		t.Errorf("the table handed over: %+v", l.table.Bindings)
	}
}

// TestR10AMeterHearsTheOneBeforeIt: what the meter before did after this
// one took up what was kept is taken in, once each; what is this one's own,
// or says no meter, is not.
func TestR10AMeterHearsTheOneBeforeIt(t *testing.T) {
	now := time.Now()
	accounts := heldOfTwo(t, "a", nil)
	b := &meter.Bindings{Names: accounts.Names, Live: true, Wait: true}
	b.Resume(&meter.BindingTable{At: now.Add(-time.Minute), Live: true}, nil, nil, nil)
	j := &joining{host: "next", seq: 7}
	placed := func(m, s string, at time.Time) meter.Would {
		return meter.Would{Kind: "placed", Live: true, Meter: m, Session: s, Model: "m", To: "b", At: at}
	}
	later := now.Add(time.Second)
	kept := api.KeptBindings{Table: &meter.BindingTable{At: later, Live: true, Meter: "first", Bindings: []meter.Bound{{Session: "s1", Account: "b", Model: "m", Last: now}}},
		Seq: 12, Since: []meter.Would{placed("first", "s2", later), placed("next", "mine", later), placed("", "nobody's", later)}}
	if !j.hear(b, kept) {
		t.Fatal("what the first meter did is not taken in")
	}
	for s, want := range map[string]string{"s1": "b", "s2": "b", "mine": "", "nobody's": ""} {
		if at, _ := b.Bound(s); at.Account != want {
			t.Errorf("%s is bound to %q, not %q", s, at.Account, want)
		}
	}
	if j.seq != 12 {
		t.Errorf("it asks next for what came after event %d", j.seq)
	}
	if j.hear(b, kept) {
		t.Error("the same is news twice")
	}
	own := &joining{host: "next"}
	if own.hear(b, api.KeptBindings{Table: &meter.BindingTable{At: later, Live: true, Meter: "next", Bindings: []meter.Bound{{Session: "s9", Account: "b", Model: "m", Last: now}}}}) {
		t.Error("its own table is taken in as another's")
	}
}

// TestR10AnEndingMeterSaysNothingOfTheAccounts: the dispatcher shows which
// account is held by what the meters say; one told to end hears the log's
// word still and says nothing, so that the next one's word stands.
func TestR10AnEndingMeterSaysNothingOfTheAccounts(t *testing.T) {
	l := &logOfTwo{}
	srv := httptest.NewServer(l)
	defer srv.Close()
	dispatcher := func() (*api.Client, error) { return &api.Client{URL: srv.URL, Token: "m"}, nil }
	t.Setenv("METER_READING_AGENT", "usage")
	accounts := heldOfTwo(t, "a", nil)
	ask := func() string {
		t.Helper()
		if err := seedAccounts(context.Background(), accounts, dispatcher, "live", nil, nil); err != nil {
			t.Fatal(err)
		}
		return l.asked[len(l.asked)-1]
	}
	if q := ask(); !strings.Contains(q, "holding=a") || !strings.Contains(q, "binding=live") || !strings.Contains(q, "reading=usage") {
		t.Errorf("a meter that serves says %q", q)
	}
	accounts.End()
	if q := ask(); q != "" {
		t.Errorf("a meter told to end says %q", q)
	}
}

// TestR10TheProxyIsToldToDrain: the proxy beside the meter is told at its
// socket to close each connection as its answer ends, and asked again
// where it does not answer at first.
func TestR10TheProxyIsToldToDrain(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "admin.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.URL.Path)
		if len(asked) == 1 {
			http.Error(w, "not yet", http.StatusServiceUnavailable)
		}
	})}
	go srv.Serve(ln)
	defer srv.Close()
	if err := proxyDrains(context.Background(), socket, true); err != nil {
		t.Fatal(err)
	}
	if strings.Join(asked, ", ") != "POST /healthcheck/fail, POST /healthcheck/fail" {
		t.Errorf("the proxy was asked %v", asked)
	}
}

// TestR10ReadyIsAFile: the pod's probe is told by a file the meter makes.
func TestR10ReadyIsAFile(t *testing.T) {
	t.Setenv("METER_READY", filepath.Join(t.TempDir(), "ready"))
	if meterReady() == nil {
		t.Error("ready with no file")
	}
	t.Setenv("METER_READY", t.TempDir())
	if err := meterReady(); err != nil {
		t.Error(err)
	}
}
