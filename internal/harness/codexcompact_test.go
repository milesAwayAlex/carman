package harness

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// recordedAppServer is the exchange of a compaction with Codex 0.177.4's
// app-server (recorded against the stand-in): what the client sent, each
// with what the server said after it and before the client's next.
func recordedAppServer(t *testing.T) (thread string, steps [][]string) {
	t.Helper()
	raw, err := os.ReadFile("testdata/codex-compact/app-server.log")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		switch {
		case strings.HasPrefix(line, ">> "):
			steps = append(steps, []string{line[3:]})
			var m struct {
				Method string `json:"method"`
				Params struct {
					Thread string `json:"threadId"`
				} `json:"params"`
			}
			json.Unmarshal([]byte(line[3:]), &m)
			if m.Method == "thread/compact/start" {
				thread = m.Params.Thread
			}
		case strings.HasPrefix(line, "<< "):
			steps[len(steps)-1] = append(steps[len(steps)-1], line[3:])
		}
	}
	return thread, steps
}

// appServer answers each line the client sends with the next step's
// answers, and keeps what it was sent.
type appServer struct {
	mu   sync.Mutex
	sent []string
}

func (a *appServer) serve(t *testing.T, steps [][]string) (io.Writer, io.Reader) {
	cr, cw := io.Pipe()
	sr, sw := io.Pipe()
	go func() {
		defer sw.Close()
		sc := bufio.NewScanner(cr)
		sc.Buffer(nil, 1<<20)
		k := 0
		for sc.Scan() {
			a.mu.Lock()
			a.sent = append(a.sent, sc.Text())
			a.mu.Unlock()
			if k < len(steps) {
				for _, l := range steps[k][1:] {
					if _, err := io.WriteString(sw, l+"\n"); err != nil {
						return
					}
				}
			}
			k++
		}
	}()
	t.Cleanup(func() { cw.Close(); sr.Close() })
	return cw, sr
}

func (a *appServer) methods() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, l := range a.sent {
		var m struct{ Method string }
		json.Unmarshal([]byte(l), &m)
		out = append(out, m.Method)
	}
	return out
}

// M8: a compaction through `codex app-server`, on the exchange Codex
// 0.177.4 had with a client (recorded): initialize, initialized,
// thread/resume and thread/compact/start for the conversation, done once
// the contextCompaction item has completed and the compaction's turn with
// it (PostCompact runs between the two).
func TestM8ACompactionThroughTheAppServer(t *testing.T) {
	thread, steps := recordedAppServer(t)
	if thread == "" || len(steps) != 4 {
		t.Fatalf("the recording: thread %q, %d steps", thread, len(steps))
	}
	a := &appServer{}
	w, r := a.serve(t, steps)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := CodexCompact(ctx, w, r, thread, "carman", "0"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(a.methods(), " "); got != "initialize initialized thread/resume thread/compact/start" {
		t.Errorf("sent %s", got)
	}
	for _, l := range a.sent[2:] {
		if !strings.Contains(l, `"threadId":"`+thread+`"`) {
			t.Errorf("%s does not name the conversation", l)
		}
	}
}

// M8: a compaction that Codex refuses, ends with no compaction, or does
// not answer in time is said as failed; a conversation's id that is not
// one is not sent.
func TestM8ACompactionThatFailsIsSaid(t *testing.T) {
	thread, steps := recordedAppServer(t)
	run := func(steps [][]string, within time.Duration) error {
		a := &appServer{}
		w, r := a.serve(t, steps)
		ctx, cancel := context.WithTimeout(context.Background(), within)
		defer cancel()
		return CodexCompact(ctx, w, r, thread, "carman", "0")
	}
	refused := append([][]string(nil), steps...)
	refused[3] = []string{steps[3][0], `{"id":3,"error":{"code":-32600,"message":"thread not found"}}`}
	if err := run(refused, 10*time.Second); err == nil || !strings.Contains(err.Error(), "thread not found") {
		t.Errorf("refused: %v", err)
	}
	none := append([][]string(nil), steps...)
	none[3] = nil
	for _, l := range steps[3] {
		if !strings.Contains(l, `"contextCompaction"`) || len(none[3]) == 0 {
			none[3] = append(none[3], l)
		}
	}
	if err := run(none, 10*time.Second); err == nil || !strings.Contains(err.Error(), "no compaction") {
		t.Errorf("no compaction item: %v", err)
	}
	silent := append([][]string(nil), steps[:3]...)
	silent = append(silent, steps[3][:1])
	start := time.Now()
	if err := run(silent, 300*time.Millisecond); err == nil || !strings.Contains(err.Error(), "in time") || time.Since(start) > 5*time.Second {
		t.Errorf("no answer: %v after %s", err, time.Since(start))
	}
	if err := CodexCompact(context.Background(), io.Discard, strings.NewReader(""), "-x", "carman", "0"); err == nil {
		t.Error("a conversation's id that is not one taken")
	}
}
