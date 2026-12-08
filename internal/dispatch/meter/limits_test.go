package meter

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"carman/internal/dispatch/message"
)

// The meter's limits hold on every way a caller might spend (ADR
// new-meter-attribution).

const (
	podSession   = "0f8fad5b-d9cb-469f-a165-70867728950e"
	childSession = "1a2b3c4d-0000-4000-8000-000000000001"
)

// limitsMeter is a meter in front of api, whose callers are a lifecycle
// session's pod (10.0.0.1) and a standing agent's (10.0.0.2), both news's.
func limitsMeter(t *testing.T, api http.Handler, ledger *Ledger) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	up, _ := url.Parse(srv.URL)
	p := &Proxy{Upstream: up, Credential: func() (string, error) { return "Bearer the-real-one", nil },
		Identify: func(_ context.Context, ip string) (message.Caller, bool) {
			switch ip {
			case "10.0.0.1":
				return message.Caller{Agent: "news", Pod: "lifecycle-start-1", PodUID: "u1", Session: podSession}, true
			case "10.0.0.2":
				return message.Caller{Agent: "news", Pod: "agent-news-0", PodUID: "u2"}, true
			}
			return message.Caller{}, false
		},
		CallerHeader: "X-Egress-Caller", Ledger: ledger}
	front := httptest.NewServer(p)
	t.Cleanup(front.Close)
	return front
}

// waitFor is the ledger's records once done says they are all there, or
// after two seconds: an answer is counted when its body is closed, which
// may come after the caller has it.
func waitFor(t *testing.T, ledger *Ledger, done func([]Record) bool) []Record {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		time.Sleep(20 * time.Millisecond)
		ledger.mu.Lock()
		var rs []Record
		for _, r := range ledger.open {
			rs = append(rs, *r)
		}
		ledger.mu.Unlock()
		if done(rs) || time.Now().After(deadline) {
			return ledger.Due(true)
		}
	}
}

func call(t *testing.T, front *httptest.Server, method, path, from, session string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, front.URL, strings.NewReader(`{"model":"claude-haiku-5-5","stream":true}`))
	// The path as sent, unchanged: a client of its own spells it as it likes.
	u, err := url.Parse("http://x" + path)
	if err != nil {
		t.Fatal(err)
	}
	req.URL.Path, req.URL.RawPath, req.URL.RawQuery = u.Path, u.RawPath, u.RawQuery
	req.Header.Set("X-Egress-Caller", from)
	if session != "" {
		req.Header.Set("X-Claude-Code-Session-Id", session)
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

// TestR10MeterChargesThePodsSession: a lifecycle session's pod is charged
// with all it used, a child harness's requests (another session id) too,
// and only the session's own requests say its last request and prompt; a
// request naming that session from another pod charges it nothing.
func TestR10MeterChargesThePodsSession(t *testing.T) {
	ledger := &Ledger{Idle: time.Minute, Longest: time.Hour}
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"claude-haiku-5-5","usage":{"input_tokens":100,"output_tokens":10}}`)
	})
	front := limitsMeter(t, api, ledger)
	call(t, front, http.MethodPost, "/v1/messages", "10.0.0.1", podSession)
	call(t, front, http.MethodPost, "/v1/messages", "10.0.0.1", childSession)
	call(t, front, http.MethodPost, "/v1/messages", "10.0.0.1", "")
	call(t, front, http.MethodPost, "/v1/messages", "10.0.0.2", podSession)
	byPod := map[string]Record{}
	for _, r := range waitFor(t, ledger, func(rs []Record) bool {
		var n int64
		for _, r := range rs {
			n += r.Requests
		}
		return n == 4
	}) {
		byPod[r.Pod] = r
	}
	life := byPod["lifecycle-start-1"]
	s := life.Seen[podSession]
	if len(life.Seen) != 1 || s == nil || s.Weighted != 3*150 || s.Prompt != 100 || s.Last.IsZero() {
		t.Errorf("the session's pod: seen %+v (%+v)", life.Seen, s)
	}
	if other := byPod["agent-news-0"]; len(other.Seen) != 0 || other.Requests != 1 {
		t.Errorf("another pod naming the session: %+v", other)
	}
}

// TestR10MeterRefusesWhatItDoesNotCount: a request that may spend and that
// the meter would not count never reaches the API: batches, another
// endpoint, a message's path in another case or spelling. Counting tokens,
// the harness's own requests and reads pass.
func TestR10MeterRefusesWhatItDoesNotCount(t *testing.T) {
	ledger := &Ledger{Idle: time.Minute, Longest: time.Hour}
	var reached atomic.Int64
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{}`)
	})
	front := limitsMeter(t, api, ledger)
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/v1/messages/batches"},
		{http.MethodPost, "/v1/messages/batches/"},
		{http.MethodGet, "/v1/messages/batches/b1/results"},
		{http.MethodPost, "/V1/Messages"},
		{http.MethodPost, "//v1/messages"},
		{http.MethodPost, "/v1/./messages"},
		{http.MethodPost, "/api/../v1/messages"},
		{http.MethodPost, "/api/x%2F..%2F..%2Fv1%2Fmessages"},
		{http.MethodPut, "/v1/messages"},
		{http.MethodPost, "/v1/complete"},
		{http.MethodPost, "/v1/files"},
		{http.MethodPost, "/v1/code/sessions"},
		{http.MethodPost, "/v1/design/x"},
		{http.MethodPost, "/v1/privacy-consents"},
	} {
		resp, body := call(t, front, c.method, c.path, "10.0.0.2", "")
		if resp.StatusCode != http.StatusPaymentRequired || !strings.Contains(body, refusalPrefix) {
			t.Errorf("%s %s: %d %s", c.method, c.path, resp.StatusCode, body)
		}
	}
	if n := reached.Load(); n != 0 {
		t.Errorf("the API was reached %d times", n)
	}
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/v1/messages/count_tokens"},
		{http.MethodPost, "/api/event_logging/batch"},
		{http.MethodGet, "/api/claude_code/settings"},
		{http.MethodHead, "/api/hello"},
		{http.MethodGet, "/v1/models"},
		{http.MethodGet, "/api/oauth/files/x%3Ay%40z%2Bw%2Fv"},
		// Counted as messages: a path is taken as it decodes, and the
		// harness's keepalive of a prompt cache is counted as one.
		{http.MethodPost, "/v1/messages/?beta=true"},
		{http.MethodPost, "/v1/%6Dessages"},
		{http.MethodPost, "/v1%2Fmessages"},
		{http.MethodPost, "/v1/messages/cache_touch"},
	} {
		if resp, body := call(t, front, c.method, c.path, "10.0.0.2", ""); resp.StatusCode != 200 {
			t.Errorf("%s %s: %d %s", c.method, c.path, resp.StatusCode, body)
		}
	}
	if n := reached.Load(); n != 10 {
		t.Errorf("the API was reached %d times, want 10", n)
	}
	var unpassed, counted int64
	for _, r := range waitFor(t, ledger, func(rs []Record) bool {
		var n int64
		for _, r := range rs {
			n += r.Requests
		}
		return n == 14+10
	}) {
		unpassed += r.Unpassed
		if r.Model == "unknown" {
			// Answered with no usage: counted as the model's, unread.
			counted += r.Requests
		}
	}
	if unpassed != 14 || counted != 4 {
		t.Errorf("unpassed: %d, counted as messages: %d", unpassed, counted)
	}
}

// TestR10MeterCountsACutAnswer: an answer the caller cuts before the event
// that says its output is counted with the output it was sent.
func TestR10MeterCountsACutAnswer(t *testing.T) {
	ledger := &Ledger{Idle: time.Minute, Longest: time.Hour}
	text := strings.Repeat("abc", 100) // 300 bytes: 100 tokens
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("whole") == "1" {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"model":"claude-haiku-5-5","content":[{"type":"text","text":"`+text+`"}]`)
			w.(http.Flusher).Flush()
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
			io.WriteString(w, `,"usage":{"input_tokens":7,"output_tokens":100}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, stream)
		io.WriteString(w, "event: content_block_delta\n"+
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"`+text+`"}}`+"\n\n"+
			"event: content_block_stop\n"+`data: {"type":"content_block_stop","index":0}`+"\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-hold:
		case <-r.Context().Done():
		}
	})
	front := limitsMeter(t, api, ledger)
	for _, path := range []string{"/v1/messages", "/v1/messages?whole=1"} {
		req, _ := http.NewRequest(http.MethodPost, front.URL+path, strings.NewReader(`{"model":"claude-haiku-5-5","stream":true}`))
		req.Header.Set("X-Egress-Caller", "10.0.0.2")
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 4096)
		var got strings.Builder
		for !strings.Contains(got.String(), text) {
			n, err := resp.Body.Read(buf)
			got.Write(buf[:n])
			if err != nil {
				break
			}
		}
		resp.Body.Close()
	}
	deadline := time.Now().Add(2 * time.Second)
	var recs []Record
	for time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		recs = append(recs, ledger.Due(true)...)
		var cut int64
		for _, r := range recs {
			cut += r.Cut
		}
		if cut == 2 {
			break
		}
	}
	var out, cut, in int64
	for _, r := range recs {
		out += r.Tokens["output_tokens"]
		in += r.Tokens["input_tokens"]
		cut += r.Cut
	}
	// The stream: 12 input from message_start, 100 output for its 300
	// bytes; the whole answer: about 300 bytes of what came, as output.
	if cut != 2 || in != 12 || out < 100+100 {
		t.Errorf("cut answers: cut %d, input %d, output %d (%+v)", cut, in, out, recs)
	}
}

// TestR10TrialsHeldToTheirTokens: trials together are held to a count of
// weighted tokens in the day, as they are to a count of requests, and a
// restarted meter takes up what the log says they used.
func TestR10TrialsHeldToTheirTokens(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	trial := message.Caller{Agent: "trial/t1/caller"}
	l := &TrialLimits{Models: []string{"claude-haiku-5-5"}, Requests: 100, Tokens: 1000, Now: func() time.Time { return now }}
	must(t, l.Admit(trial, "claude-haiku-5-5", true))
	l.Spent(trial, map[string]int64{"input_tokens": 500, "output_tokens": 100})
	err := l.Admit(trial, "claude-haiku-5-5", true)
	if err == nil || !strings.Contains(err.Error(), "egress.model.trials.tokens") {
		t.Errorf("past the trials' tokens: %v", err)
	}
	now = now.Add(24*time.Hour + time.Second)
	must(t, l.Admit(trial, "claude-haiku-5-5", true))

	again := &TrialLimits{Models: []string{"claude-haiku-5-5"}, Requests: 100, Tokens: 1000, Now: func() time.Time { return now }}
	again.SetLogged(TrialsTally([]Record{
		{Agent: "trial/t1/caller", Model: "claude-haiku-5-5", Requests: 2, To: now.Add(-time.Hour), Tokens: map[string]int64{"output_tokens": 200}},
	}, now, 24*time.Hour, func(Record) bool { return false }))
	if err := again.Admit(trial, "claude-haiku-5-5", true); err == nil {
		t.Error("a restarted meter gave trials their tokens again")
	}
}
