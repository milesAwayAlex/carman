package disk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
)

const gib = uint64(1) << 30

type fakeLog struct {
	events []dispatch.Event
	ids    map[string]bool
	mark   []byte
	fail   bool
}

func (f *fakeLog) Emit(_ context.Context, e dispatch.Event) error {
	if f.fail {
		return errors.New("the log is down")
	}
	if f.ids == nil {
		f.ids = map[string]bool{}
	}
	if !f.ids[e.ID] {
		f.ids[e.ID] = true
		f.events = append(f.events, e)
	}
	return nil
}
func (f *fakeLog) Mark(_ context.Context, _ string, v any) (bool, error) {
	if f.mark == nil {
		return false, nil
	}
	return true, json.Unmarshal(f.mark, v)
}
func (f *fakeLog) SetMark(_ context.Context, _ string, v any) error {
	if f.fail {
		return errors.New("the log is down")
	}
	f.mark, _ = json.Marshal(v)
	return nil
}

func (f *fakeLog) of(typ string) []dispatch.Event {
	var out []dispatch.Event
	for _, e := range f.events {
		if e.Type == typ {
			out = append(out, e)
		}
	}
	return out
}

type fakeReader struct {
	free map[string]uint64
	err  error
}

func (r *fakeReader) Read(context.Context) ([]Reading, error) {
	var out []Reading
	for n, f := range r.free {
		// The image filesystem holds the least: the lowest is told.
		out = append(out, Reading{Node: n, FS: []FS{{Name: "node", Available: f + 5*gib, Capacity: 200 * gib}, {Name: "image", Available: f, Capacity: 200 * gib}}})
	}
	return out, r.err
}

// TestR10_DiskWatchTellsEachCrossingOnce: free space falling under a line
// is recorded once as node.disk.low, the lowest filesystem's; it is told
// again only after it came back above the line by the margin (recorded as
// node.disk.recovered) and fell again; a fall past both lines at once is
// one event, for the lower.
func TestR10_DiskWatchTellsEachCrossingOnce(t *testing.T) {
	log := &fakeLog{}
	r := &fakeReader{free: map[string]uint64{}}
	w := &Watch{Log: log, Reader: r, Below: []uint64{25 * gib, 15 * gib}}
	type step struct {
		free uint64
		low  int // the line a new node.disk.low names, 0 for none
		rec  bool
	}
	for i, s := range []step{
		{40 * gib, 0, false}, {24 * gib, 1, false}, {23 * gib, 0, false}, {20 * gib, 0, false},
		{14 * gib, 2, false}, {16 * gib, 0, false}, // within the margin of 15Gi (1.5Gi): nothing
		{17 * gib, 0, true}, {14 * gib, 2, false}, // above 16.5Gi, then under 15Gi again
		{26 * gib, 0, true}, // above 15Gi by the margin, not yet 27.5Gi
		{30 * gib, 0, true}, {24 * gib, 1, false},
		{40 * gib, 0, true}, {10 * gib, 2, false}, // past both lines between two readings: one
	} {
		lows, recs := len(log.of(TypeLow)), len(log.of(TypeRecovered))
		r.free["n1"] = s.free
		if err := w.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		got := log.of(TypeLow)
		if s.low == 0 && len(got) != lows {
			t.Fatalf("step %d (%d GiB): told %d time(s), want none", i, s.free/gib, len(got)-lows)
		}
		if s.low != 0 {
			if len(got) != lows+1 {
				t.Fatalf("step %d (%d GiB): told %d time(s), want once", i, s.free/gib, len(got)-lows)
			}
			var d Low
			json.Unmarshal(got[len(got)-1].Data, &d)
			if d.Line != s.low || d.Filesystem != "image" || d.Free != s.free || d.Node != "n1" || d.Last != (s.low == 2) {
				t.Fatalf("step %d: %+v", i, d)
			}
		}
		if rec := len(log.of(TypeRecovered)) > recs; rec != s.rec {
			t.Fatalf("step %d (%d GiB): recovered %v, want %v", i, s.free/gib, rec, s.rec)
		}
	}
	if n := len(log.of(TypeWatched)); n != 1 {
		t.Errorf("node.disk.watched %d times, want once for the watch's first reading", n)
	}
}

// TestR10_DiskWatchTellsNothingTwiceAcrossARestart: a new watch on the
// same log (the dispatcher restarted) tells nothing that was told, and a
// pass that stopped between the event and the mark emits the same event,
// which the log keeps once.
func TestR10_DiskWatchTellsNothingTwiceAcrossARestart(t *testing.T) {
	log := &fakeLog{}
	r := &fakeReader{free: map[string]uint64{"n1": 20 * gib, "n2": 50 * gib}}
	lines := []uint64{25 * gib, 15 * gib}
	if err := (&Watch{Log: log, Reader: r, Below: lines}).Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	again := &Watch{Log: log, Reader: r, Below: lines}
	if err := again.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(log.of(TypeLow)); n != 1 {
		t.Fatalf("told %d times across a restart", n)
	}
	// The event went in and the mark did not.
	mark := log.mark
	r.free["n1"] = 10 * gib
	if err := again.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	log.mark = mark
	if err := again.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(log.of(TypeLow)); n != 2 {
		t.Fatalf("after a pass that stopped before its mark: %d events, want 2", n)
	}
	// A log that is down: the pass fails, nothing is marked as told.
	log.fail = true
	r.free["n2"] = 1 * gib
	if err := again.Pass(context.Background()); err == nil {
		t.Fatal("a pass whose event could not be recorded says nothing")
	}
	log.fail = false
	if err := again.Pass(context.Background()); err != nil || len(log.of(TypeLow)) != 3 {
		t.Fatalf("the crossing of n2 once the log is back: %v, %d", err, len(log.of(TypeLow)))
	}
}

// TestR10_DiskWatchThatCannotReadIsTold: a watch that fails to read for
// UnreadAfter records node.disk.unread once, and not again until it has
// read and failed again; what it read of the nodes it could still counts.
func TestR10_DiskWatchThatCannotReadIsTold(t *testing.T) {
	log := &fakeLog{}
	r := &fakeReader{free: map[string]uint64{}, err: &kube.APIError{Code: 403, Message: "forbidden"}}
	clock := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	w := &Watch{Log: log, Reader: r, Below: []uint64{25 * gib}, UnreadAfter: 15 * time.Minute, Now: func() time.Time { return clock }}
	pass := func(n int) {
		for i := 0; i < n; i++ {
			if err := w.Pass(context.Background()); err != nil {
				t.Fatal(err)
			}
			clock = clock.Add(5 * time.Minute)
		}
	}
	pass(3)
	if n := len(log.of(TypeUnread)); n != 0 {
		t.Fatalf("told after %v", 10*time.Minute)
	}
	pass(5)
	u := log.of(TypeUnread)
	if len(u) != 1 {
		t.Fatalf("unread told %d times while it fails, want once", len(u))
	}
	var d Unread
	json.Unmarshal(u[0].Data, &d)
	if !strings.Contains(d.Why, "refused") || !strings.Contains(d.Error, "forbidden") {
		t.Errorf("why: %+v", d)
	}
	r.err = nil
	r.free["n1"] = 50 * gib
	pass(1)
	r.err, r.free = errors.New("dial tcp: connection refused"), map[string]uint64{"n1": 10 * gib}
	pass(4)
	if n := len(log.of(TypeUnread)); n != 2 {
		t.Fatalf("after reading again and failing again: unread told %d times, want 2", n)
	}
	if n := len(log.of(TypeLow)); n != 1 {
		t.Errorf("the node read beside the failure: %d low events, want 1", n)
	}
}

func TestR10_DiskLinesAsTheValuesWriteThem(t *testing.T) {
	parse := func(s string) (int64, error) {
		n, err := strconv.ParseInt(strings.TrimSuffix(s, "Gi"), 10, 64)
		return n << 30, err
	}
	got, err := ParseLines("15Gi, 25Gi", parse)
	if err != nil || fmt.Sprint(got) != fmt.Sprint([]uint64{25 * gib, 15 * gib}) {
		t.Errorf("%v %v", got, err)
	}
	for _, bad := range []string{"", "lots", "0Gi"} {
		if _, err := ParseLines(bad, parse); err == nil {
			t.Errorf("%q taken", bad)
		}
	}
}

// TestR10_TheKubeletIsReadAsTheDispatchersAccount: the nodes are listed
// from the API server and each kubelet asked for its summary at the node's
// address and port, with the account's token and the cluster's CA; its
// filesystems and the pods holding most are read; a kubelet that refuses
// is said to have refused, and one whose certificate the CA did not sign
// is said so too.
func TestR10_TheKubeletIsReadAsTheDispatchersAccount(t *testing.T) {
	var host, addr string
	var port int
	var tokens []string
	refuse := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokens = append(tokens, r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/api/v1/nodes":
			fmt.Fprintf(w, `{"items":[{"metadata":{"name":"node-a"},"status":{"addresses":[{"type":"Hostname","address":"node-a"},{"type":"InternalIP","address":%q}],"daemonEndpoints":{"kubeletEndpoint":{"Port":%d}}}}]}`, addr, port)
		case "/stats/summary":
			if refuse {
				http.Error(w, "Forbidden (user=system:serviceaccount:ns:dispatcher, verb=get, resource=nodes, subresource(s)=[stats])", http.StatusForbidden)
				return
			}
			fmt.Fprint(w, `{"node":{"nodeName":"node-a","fs":{"availableBytes":90000000000,"capacityBytes":200000000000},
				"runtime":{"imageFs":{"availableBytes":80000000000,"capacityBytes":200000000000,"usedBytes":1}}},
				"pods":[{"podRef":{"name":"small","namespace":"x"},"ephemeral-storage":{"usedBytes":10}},
				        {"podRef":{"name":"big","namespace":"x"},"ephemeral-storage":{"usedBytes":5000}},
				        {"podRef":{"name":"none","namespace":"x"}},
				        {"podRef":{"name":"mid","namespace":"y"},"ephemeral-storage":{"usedBytes":300}},
				        {"podRef":{"name":"less","namespace":"y"},"ephemeral-storage":{"usedBytes":100}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	host = u.Hostname()
	addr = host
	port, _ = strconv.Atoi(u.Port())
	c := &kube.Client{Base: srv.URL, HTTP: srv.Client(), Token: func() (string, error) { return "the-token", nil }}
	k := Kubelet{Client: c}
	got, err := k.Read(context.Background())
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %v", got, err)
	}
	r := got[0]
	if r.Node != "node-a" || len(r.FS) != 2 || r.Lowest().Name != "image" || r.Lowest().Available != 80000000000 {
		t.Errorf("reading: %+v", r)
	}
	if fmt.Sprint(r.Holders) != "[{x big 5000} {y mid 300} {y less 100}]" {
		t.Errorf("holders: %v", r.Holders)
	}
	for _, tok := range tokens {
		if tok != "Bearer the-token" {
			t.Errorf("a request without the account's token: %q", tok)
		}
	}
	refuse = true
	_, err = k.Read(context.Background())
	if err == nil || !strings.Contains(Why(err), "refused") {
		t.Errorf("refused: %v, %q", err, Why(err))
	}
	refuse = false
	// A kubelet whose certificate does not name the address it is reached at.
	addr = "localhost"
	_, err = k.Read(context.Background())
	if err == nil || !strings.Contains(Why(err), "certificate") {
		t.Errorf("a certificate for another address: %v, %q", err, Why(err))
	}
	// An API server the client does not trust: no node is listed.
	addr = host
	c.HTTP = &http.Client{}
	_, err = k.Read(context.Background())
	if err == nil || !strings.Contains(Why(err), "could not list the nodes") {
		t.Errorf("an untrusted API server: %v, %q", err, Why(err))
	}
}

// TestR10_DiskWatchSurvivesChangedLinesAndLostMarks: the lines told are
// kept as lines, so that values changed between two passes (a line taken
// away, one added above) neither break the watch nor tell a crossing
// again; a crossing of a deeper line after a pass whose mark was lost is
// told under an ID of its own; and a failure after the dispatcher was down
// long is counted from then, not from before.
func TestR10_DiskWatchSurvivesChangedLinesAndLostMarks(t *testing.T) {
	log := &fakeLog{}
	r := &fakeReader{free: map[string]uint64{"n1": 10 * gib}}
	w := &Watch{Log: log, Reader: r, Below: []uint64{25 * gib, 15 * gib}}
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	w = &Watch{Log: log, Reader: r, Below: []uint64{25 * gib}}
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	w = &Watch{Log: log, Reader: r, Below: []uint64{50 * gib, 25 * gib}}
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	var d Low
	if lows := log.of(TypeLow); len(lows) != 2 || json.Unmarshal(lows[1].Data, &d) != nil || d.Below != 50*gib {
		t.Fatalf("after the lines changed: %d events (%+v), want the first and one for the new line", len(log.of(TypeLow)), d)
	}

	log = &fakeLog{}
	r.free["n1"] = 20 * gib
	w = &Watch{Log: log, Reader: r, Below: []uint64{25 * gib, 15 * gib}}
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	log.mark = nil // the pass stopped before its mark
	r.free["n1"] = 10 * gib
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if lows := log.of(TypeLow); len(lows) != 2 || json.Unmarshal(lows[1].Data, &d) != nil || !d.Last {
		t.Fatalf("the deeper crossing after a lost mark: %d events (%+v)", len(lows), d)
	}

	log = &fakeLog{}
	clock := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	r.err = errors.New("down")
	w = &Watch{Log: log, Reader: r, Below: []uint64{25 * gib}, Now: func() time.Time { return clock }}
	w.Pass(context.Background())
	clock = clock.Add(5 * time.Hour) // the dispatcher was down
	w.Pass(context.Background())
	if n := len(log.of(TypeUnread)); n != 0 {
		t.Errorf("one failure after a long gap is told as unread")
	}
}

// TestR10_DiskWatchReadLessOftenThanUnreadAfterStillTells: a watch whose
// interval (dispatcher.disk.every) is as long as UnreadAfter or longer
// tells a failure to read once, as a watch read every five minutes does;
// a gap of hours between two passes is still the dispatcher having been
// down, counted from then.
func TestR10_DiskWatchReadLessOftenThanUnreadAfterStillTells(t *testing.T) {
	for _, every := range []time.Duration{5 * time.Minute, 15 * time.Minute, 20 * time.Minute, time.Hour} {
		log := &fakeLog{}
		r := &fakeReader{err: &kube.APIError{Code: 403, Message: "forbidden"}}
		clock := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
		w := &Watch{Log: log, Reader: r, Below: []uint64{25 * gib}, Every: every, UnreadAfter: 15 * time.Minute, Now: func() time.Time { return clock }}
		for i := 0; i < 24; i++ {
			if err := w.Pass(context.Background()); err != nil {
				t.Fatal(err)
			}
			clock = clock.Add(every + 3*time.Second) // Run waits every after a pass, which itself takes a while
		}
		if n := len(log.of(TypeUnread)); n != 1 {
			t.Errorf("every %v: unread told %d times in 24 failing passes, want once", every, n)
		}

		log = &fakeLog{}
		w = &Watch{Log: log, Reader: r, Below: []uint64{25 * gib}, Every: every, UnreadAfter: 15 * time.Minute, Now: func() time.Time { return clock }}
		w.Pass(context.Background())
		clock = clock.Add(2*every + 5*time.Hour) // the dispatcher was down
		w.Pass(context.Background())
		if n := len(log.of(TypeUnread)); n != 0 {
			t.Errorf("every %v: one failure after a long gap is told as unread", every)
		}
	}
}

// TestR10_UnreadSaysTheLastReading: the unread event carries the lowest
// last reading of the nodes it no longer reads, with the line it was then
// under, for the notice to say how near the disk was.
func TestR10_UnreadSaysTheLastReading(t *testing.T) {
	log := &fakeLog{}
	r := &fakeReader{free: map[string]uint64{"n1": 14 * gib}}
	clock := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	w := &Watch{Log: log, Reader: r, Below: []uint64{25 * gib, 15 * gib}, Now: func() time.Time { return clock }}
	w.Pass(context.Background())
	read := clock
	r.free, r.err = nil, errors.New("the kubelet: an answer of 500")
	for range 5 {
		clock = clock.Add(5 * time.Minute)
		if err := w.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	u := log.of(TypeUnread)
	if len(u) != 1 {
		t.Fatalf("unread told %d times", len(u))
	}
	var d Unread
	json.Unmarshal(u[0].Data, &d)
	if d.Last == nil || d.Last.Free != 14*gib || !d.Last.At.Equal(read) || d.Last.Under != 15*gib || d.Last.Node != "n1" {
		t.Errorf("the last reading: %+v", d.Last)
	}
}

// TestR10_APartialSummaryIsNotARead: a kubelet's summary that names a
// filesystem without its free space or size (the node's own missing, a
// runtime's filesystem with only its use, a capacity of nought) counts as
// a node not read, told as unread after UnreadAfter in words that say
// which; what the summary does give still counts for the lines.
func TestR10_APartialSummaryIsNotARead(t *testing.T) {
	var body string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/nodes":
			u, _ := url.Parse("https://" + r.Host)
			fmt.Fprintf(w, `{"items":[{"metadata":{"name":"node-a"},"status":{"addresses":[{"type":"InternalIP","address":%q}],"daemonEndpoints":{"kubeletEndpoint":{"Port":%s}}}}]}`, u.Hostname(), u.Port())
		case "/stats/summary":
			fmt.Fprint(w, body)
		}
	}))
	defer srv.Close()
	k := Kubelet{Client: &kube.Client{Base: srv.URL, HTTP: srv.Client()}}
	const good = `{"availableBytes":10000000000,"capacityBytes":200000000000}`
	for _, c := range []struct {
		name, body, why string
		fs              int
	}{
		{"the node's without its figures", `{"node":{"fs":{"usedBytes":5},"runtime":{"imageFs":` + good + `}}}`, "the kubelet's filesystem", 1},
		{"no node filesystem", `{"node":{"runtime":{"imageFs":` + good + `}}}`, "the kubelet's filesystem", 1},
		{"the image filesystem with its use only", `{"node":{"fs":` + good + `,"runtime":{"imageFs":{"usedBytes":7}}}}`, "the container images' filesystem", 1},
		{"a capacity of nought", `{"node":{"fs":` + good + `,"runtime":{"containerFs":{"availableBytes":0,"capacityBytes":0}}}}`, "the containers' filesystem", 1},
		{"nothing at all", `{"node":{}}`, "the kubelet's filesystem", 0},
	} {
		body = c.body
		got, err := k.Read(context.Background())
		if err == nil {
			t.Errorf("%s: read as whole", c.name)
		} else if !strings.Contains(Why(err), c.why) {
			t.Errorf("%s: %v, %q", c.name, err, Why(err))
		}
		if len(got) != min(c.fs, 1) || (c.fs > 0 && (len(got[0].FS) != c.fs || len(got[0].Missing) != 1)) {
			t.Errorf("%s: readings %+v", c.name, got)
		}
	}
	body = `{"node":{"fs":` + good + `,"runtime":{"imageFs":` + good + `}}}`
	if got, err := k.Read(context.Background()); err != nil || len(got) != 1 || len(got[0].Missing) != 0 {
		t.Errorf("a whole summary: %+v %v", got, err)
	}

	// Through the watch: the node's filesystem gone from the summary while
	// the image filesystem is under a line.
	body = `{"node":{"fs":{"usedBytes":5},"runtime":{"imageFs":` + good + `}}}`
	log := &fakeLog{}
	clock := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	w := &Watch{Log: log, Reader: k, Below: []uint64{25 * gib}, Now: func() time.Time { return clock }}
	for range 4 {
		if err := w.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(5 * time.Minute)
	}
	if n := len(log.of(TypeLow)); n != 1 {
		t.Errorf("the filesystem it could read: %d low events, want 1", n)
	}
	u := log.of(TypeUnread)
	if len(u) != 1 {
		t.Fatalf("a partial summary for 15 minutes: unread told %d times, want once", len(u))
	}
	var d Unread
	json.Unmarshal(u[0].Data, &d)
	if len(d.Read) != 0 || !strings.Contains(d.Why, "the kubelet's filesystem") {
		t.Errorf("the unread event: %+v", d)
	}
}

// scriptReader gives the readings it is handed, the error a partial
// summary gives with them.
type scriptReader struct{ r []Reading }

func (s *scriptReader) Read(context.Context) ([]Reading, error) {
	for _, r := range s.r {
		if len(r.Missing) > 0 {
			return s.r, missingError{r.Missing}
		}
	}
	return s.r, nil
}

// TestR10_APartialReadingIsNoRecovery: a node already under a line whose
// summary then lacks the node's filesystem, while its image filesystem has
// room, is not told as recovered and keeps its last whole reading for the
// unread notice; a crossing the partial reading does show is still told,
// and the first whole reading with room is the recovery.
func TestR10_APartialReadingIsNoRecovery(t *testing.T) {
	log := &fakeLog{}
	whole := func(free uint64) []Reading {
		return []Reading{{Node: "n1", FS: []FS{{Name: "node", Available: free, Capacity: 200 * gib}, {Name: "image", Available: free, Capacity: 200 * gib}}}}
	}
	partial := func(image uint64) []Reading {
		return []Reading{{Node: "n1", FS: []FS{{Name: "image", Available: image, Capacity: 200 * gib}}, Missing: []string{"node"}}}
	}
	r := &scriptReader{r: whole(20 * gib)}
	clock := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	w := &Watch{Log: log, Reader: r, Below: []uint64{25 * gib, 15 * gib}, Now: func() time.Time { return clock }}
	pass := func(rs []Reading) {
		t.Helper()
		r.r = rs
		if err := w.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(5 * time.Minute)
	}
	read := clock
	pass(whole(20 * gib))
	for range 3 {
		pass(partial(100 * gib))
	}
	if n := len(log.of(TypeRecovered)); n != 0 {
		t.Errorf("partial readings with room: %d recovered events, want none", n)
	}
	// Fifteen minutes of partial readings, the last one under the lower
	// line: the crossing and the unread notice both.
	pass(partial(12 * gib))
	lows := log.of(TypeLow)
	if len(lows) != 2 {
		t.Fatalf("low events: %d, want 2", len(lows))
	}
	var low Low
	json.Unmarshal(lows[1].Data, &low)
	if low.Below != 15*gib || low.Free != 12*gib {
		t.Errorf("the crossing the partial reading shows: %+v", low)
	}
	u := log.of(TypeUnread)
	if len(u) != 1 {
		t.Fatalf("unread told %d times, want once", len(u))
	}
	var d Unread
	json.Unmarshal(u[0].Data, &d)
	if d.Last == nil || d.Last.Free != 20*gib || !d.Last.At.Equal(read) || d.Last.Under != 25*gib {
		t.Errorf("the last reading is the last whole one: %+v", d.Last)
	}
	if n := len(log.of(TypeRecovered)); n != 0 {
		t.Errorf("%d recovered events before a whole reading, want none", n)
	}
	pass(whole(100 * gib))
	rec := log.of(TypeRecovered)
	if len(rec) != 1 {
		t.Fatalf("a whole reading with room: %d recovered events, want 1", len(rec))
	}
	var back Recovered
	json.Unmarshal(rec[0].Data, &back)
	if back.Free != 100*gib || back.Above != 15*gib {
		t.Errorf("the recovery: %+v", back)
	}
}
