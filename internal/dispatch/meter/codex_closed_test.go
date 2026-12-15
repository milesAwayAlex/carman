package meter

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// The turn of check-codex.sh after A5's deploy (2026-12-15 11:41Z): one
// POST of Codex 0.177.4 answered 200, which Codex closed itself right
// after the stream's response.completed (the proxy's flags=DC). Codex said
// its use was input 15281, of it 11392 cached, output 5; the meter
// recorded unread=1 cut=1 input 19518 output 2551, its estimate.
// testdata/codex-turn-closed.sse is that answer's stream: the events, in
// the kinds and order of the Responses API over HTTP (codex-api
// sse/responses.rs), with the turn's figures. The shapes log gives the
// answer's headers and that it had no Content-Type; it does not keep
// bytes, so the events' JSON is written as the API's, compact.
const (
	closedInput  = 15281
	closedCached = 11392
	closedOutput = 5
	// recordedContentType is the answer's Content-Type as the meter's
	// shapes log showed it (egress.model.shapes on devvm, 2026-12-15
	// 12:12Z, the same turn again): none at all, so the meter held the
	// stream as one JSON (stream=false, no events).
	recordedContentType = ""
)

// closedPlan is the plan's backend answering a turn with the recorded
// stream under the Content-Type given, and never ending it: as the
// backend does, it leaves the closing to Codex.
func closedPlan(t *testing.T, contentType, stream string) *httptest.Server {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		} else {
			w.Header()["Content-Type"] = nil // no type, not one sniffed
		}
		w.WriteHeader(http.StatusOK)
		for _, ev := range strings.SplitAfter(stream, "\n\n") {
			_, _ = io.WriteString(w, ev)
			w.(http.Flusher).Flush()
		}
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	return srv
}

// readUntilCompleted reads a stream as Codex does (codex-api
// sse/responses.rs), up to the end of the event whose type is
// response.completed, and closes it there.
func readUntilCompleted(t *testing.T, front *httptest.Server, path string) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, front.URL+path, strings.NewReader(codexTurnJSON))
	req.Header.Set("X-Egress-Caller", "10.0.0.1")
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("the turn: %d", resp.StatusCode)
	}
	var got strings.Builder
	br := bufio.NewReader(resp.Body)
	completed := false
	for {
		l, err := br.ReadString('\n')
		got.WriteString(l)
		if strings.HasPrefix(l, "data:") && strings.Contains(l, `"type":"response.completed"`) {
			completed = true
		}
		if completed && strings.TrimRight(l, "\r\n") == "" {
			return got.String() // Codex returns here, and drops the stream
		}
		if err != nil {
			t.Fatalf("the stream ended before response.completed: %v", err)
		}
	}
}

// recordOf waits for the meter's record of the worker's turn: it is made
// when the proxy closes the answer, after the client went.
func recordOf(t *testing.T, ledger *Ledger) Record {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, r := range ledger.Due(true) {
			if r.Agent == "worker" && r.Requests > 0 {
				return r
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no record of the turn")
	return Record{}
}

// TestR10M8CodexClosedAfterCompleted: the recorded turn, closed by the
// client right after response.completed and never ended by the backend,
// is counted from its response.completed, whatever its Content-Type says:
// read, not cut, Codex's own figures.
func TestR10M8CodexClosedAfterCompleted(t *testing.T) {
	recorded, err := os.ReadFile("testdata/codex-turn-closed.sse")
	if err != nil {
		t.Fatal(err)
	}
	stream := string(recorded)
	for _, ct := range []string{recordedContentType, "text/event-stream; charset=utf-8", "application/json"} {
		t.Run("content-type "+ct, func(t *testing.T) {
			ledger := &Ledger{Idle: time.Minute, Longest: time.Hour}
			front := codexFor(t, closedPlan(t, ct, stream), ledger, nil)
			if got := readUntilCompleted(t, front, CodexTurnPath); got != stream {
				t.Fatalf("the pod's stream differs from the backend's:\n%q\n%q", got, stream)
			}
			r := recordOf(t, ledger)
			if r.Unread != 0 || r.Cut != 0 || r.Errors != 0 || r.Requests != 1 || r.Model != "gpt-6.2-sol" ||
				r.Tokens["input_tokens"] != closedInput-closedCached || r.Tokens["cache_read_input_tokens"] != closedCached ||
				r.Tokens["output_tokens"] != closedOutput {
				t.Errorf("the record: %+v", r)
			}
		})
	}
}

// TestR10M8CodexStreamOrWhole: an answer is taken as a stream or as one
// JSON by its first bytes, whatever its Content-Type says, which decides
// only what they do not; a stream's last line is read though no newline
// ends it; an answer not read as a stream never counts its bytes as
// output.
func TestR10M8CodexStreamOrWhole(t *testing.T) {
	for _, c := range []struct {
		in                 string
		said, stream, sure bool
	}{
		{"", true, false, false}, {"\n\r\n ", false, false, false}, {"da", false, false, false}, {"data:", false, true, true},
		{"\xef\xbb\xbfevent: x", false, true, true}, {"\n\nevent", false, false, false}, {": ping\n", false, true, true},
		{"id: 1", false, true, true}, {`{"id":"r"}`, false, false, true}, {`{"id":"r"}`, true, false, true},
		{" [1]", true, false, true}, {"<html>", false, false, true}, {"<html>", true, true, true}, {"d{", false, false, true},
	} {
		if stream, sure := streamStart([]byte(c.in), c.said); stream != c.stream || sure != c.sure {
			t.Errorf("streamStart(%q, %v) = %v %v", c.in, c.said, stream, sure)
		}
	}
	for in, want := range map[string]string{
		`{"type":"response.completed"}`:                                             "response.completed",
		`{ "type" : "response.completed", "response": {}}`:                          "response.completed",
		`{"item":{"type":"message"},"type":"response.output_item.done"}`:            "response.output_item.done",
		`{"response":{"type":"x"},"sequence_number":4,"type":"response.completed"}`: "response.completed",
		`{"a":"\"type\":\"no\"","type":"yes"}`:                                      "yes",
		`{"pad":"` + strings.Repeat("x", 300) + `","type":"late"}`:                  "late",
		`{"type":"a\"b"}`: `a"b`,
		`{"type":7}`:      "",
		`not json`:        "",
	} {
		if got := eventKind([]byte(in)); got != want {
			t.Errorf("eventKind(%s) = %q, want %q", in, got, want)
		}
	}
	var got answer
	// A stream under no stream's Content-Type, its last line unended.
	completed := `data: {"type": "response.completed", "response": {"model": "gpt-6.2-sol", "usage": {"input_tokens": 10, "input_tokens_details": {"cached_tokens": 4}, "output_tokens": 2}}}`
	r := &responsesReading{body: io.NopCloser(strings.NewReader("event: response.created\ndata: {\"type\": \"response.created\"}\n\n" + completed)), done: func(u answer) { got = u }}
	_, _ = io.ReadAll(r)
	if !got.read || got.cut || got.model != "gpt-6.2-sol" || got.tokens["input_tokens"] != 6 || got.tokens["cache_read_input_tokens"] != 4 || got.tokens["output_tokens"] != 2 {
		t.Errorf("sniffed stream: %+v", got)
	}
	// One JSON under a stream's Content-Type is read whole.
	r = &responsesReading{body: io.NopCloser(strings.NewReader(`{"id":"r","model":"gpt-5.5","usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}`)), said: true, done: func(u answer) { got = u }}
	_, _ = io.ReadAll(r)
	if !got.read || got.cut || got.tokens["input_tokens"] != 10 || got.tokens["output_tokens"] != 2 {
		t.Errorf("a whole answer said to be a stream: %+v", got)
	}
	// Blank first bytes are held up to mostUnsure; past it, the
	// Content-Type decides.
	r = &responsesReading{body: io.NopCloser(strings.NewReader(strings.Repeat("\n", mostUnsure) + completed + "\n")), said: true, done: func(u answer) { got = u }}
	_, _ = io.ReadAll(r)
	if !got.read || !r.sse || got.tokens["output_tokens"] != 2 {
		t.Errorf("a stream after blank lines: %+v", got)
	}
	// One JSON the client cut: its input estimated, none of its bytes
	// counted as output.
	rq := &codexRequest{body: &codexBody{}}
	rq.body.sent.Store(400)
	r = &responsesReading{body: io.NopCloser(strings.NewReader(`{"id":"r","model":"gpt-5.5","output":[{"type":"message","content":"` + strings.Repeat("x", 3000))), cutInput: rq.cutInput, done: func(u answer) { got = u }}
	b := make([]byte, 1000)
	_, _ = r.Read(b)
	_ = r.Close()
	if !got.cut || got.read || got.tokens["output_tokens"] != 0 || got.tokens["input_tokens"] != 100 {
		t.Errorf("a whole answer cut: %+v", got)
	}
}
