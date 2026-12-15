package harness

// A headless compaction on Codex (ADR 0148, decision 8, "Compaction";
// slice B3b). `codex exec` cannot compact on demand (a /compact is sent as
// text), but `codex app-server` can: over its standard input and output
// (JSON-RPC, one message a line, no "jsonrpc" member) a client
// initializes, resumes the conversation (thread/resume) and asks for a
// compaction (thread/compact/start), whose answer is empty; the
// compaction's completion is told by an item/completed notification
// whose item is a contextCompaction, and the compaction's turn ends with
// turn/completed. Codex runs PreCompact and PostCompact (trigger manual)
// as for any compaction, and writes it to the conversation's file, which a
// later `codex exec resume` goes on from. Seen on Codex 0.177.4 against
// the stand-in (testdata/codex-compact/app-server.log, recorded): under
// the plan's provider the compaction is remote (a responses request whose
// input ends with a compaction_trigger, answered with a compaction item).

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// CodexAppServerArgs are the arguments of `codex` for the app-server over
// standard input and output.
func CodexAppServerArgs() []string { return []string{"app-server"} }

// CodexCompactWithin is how long a compaction is given at most, the
// app-server's start in it: a compaction is one request of the model's
// (which Codex tries again on a cut stream).
const CodexCompactWithin = 10 * time.Minute

// codexRPC is a message of the app-server's protocol, as far as a
// compaction reads it.
type codexRPC struct {
	ID     *int64          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// CodexCompact compacts the conversation thread through an app-server whose
// standard input is w and standard output r, until it is done, it fails,
// or ctx ends: initialize (the client named client, at version), resume
// the conversation, ask for the compaction, and wait for its item to
// complete. The caller starts the app-server (in the session's CODEX_HOME,
// its directory and environment, so that its hooks count the compaction
// for the session) and ends it after, closing w first.
func CodexCompact(ctx context.Context, w io.Writer, r io.Reader, thread, client, version string) error {
	if !codexThreadID.MatchString(thread) {
		return fmt.Errorf("codex app-server: %q is not a conversation's id", thread)
	}
	lines := make(chan []byte)
	readErr := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		for sc.Scan() {
			select {
			case lines <- append([]byte(nil), sc.Bytes()...):
			case <-ctx.Done():
				return
			}
		}
		err := sc.Err()
		if err == nil {
			err = io.EOF
		}
		readErr <- err
	}()
	var next int64
	send := func(method string, params any) (int64, error) {
		next++
		m := map[string]any{"id": next, "method": method}
		if params != nil {
			m["params"] = params
		}
		b, _ := json.Marshal(m)
		_, err := w.Write(append(b, '\n'))
		return next, err
	}
	// until reads messages until one is done; a request's error ends it.
	until := func(what string, done func(codexRPC) (bool, error)) error {
		for {
			select {
			case <-ctx.Done():
				return fmt.Errorf("codex app-server: no answer to %s in time: %w", what, ctx.Err())
			case err := <-readErr:
				return fmt.Errorf("codex app-server ended before %s: %w", what, err)
			case line := <-lines:
				var m codexRPC
				if json.Unmarshal(line, &m) != nil {
					continue
				}
				if ok, err := done(m); ok || err != nil {
					return err
				}
			}
		}
	}
	answer := func(id int64, what string) func(codexRPC) (bool, error) {
		return func(m codexRPC) (bool, error) {
			if m.ID == nil || *m.ID != id || m.Method != "" {
				return false, nil
			}
			if m.Error != nil {
				return true, fmt.Errorf("codex app-server refused %s: %s (%d)", what, m.Error.Message, m.Error.Code)
			}
			return true, nil
		}
	}
	id, err := send("initialize", map[string]any{"clientInfo": map[string]any{"name": client, "title": nil, "version": version}})
	if err != nil {
		return fmt.Errorf("codex app-server: %w", err)
	}
	if err := until("initialize", answer(id, "initialize")); err != nil {
		return err
	}
	if _, err := io.WriteString(w, `{"method":"initialized"}`+"\n"); err != nil {
		return fmt.Errorf("codex app-server: %w", err)
	}
	if id, err = send("thread/resume", map[string]any{"threadId": thread}); err != nil {
		return fmt.Errorf("codex app-server: %w", err)
	}
	if err := until("thread/resume", answer(id, "the conversation's resume")); err != nil {
		return err
	}
	if id, err = send("thread/compact/start", map[string]any{"threadId": thread}); err != nil {
		return fmt.Errorf("codex app-server: %w", err)
	}
	asked := answer(id, "the compaction")
	compacted := false
	return until("the compaction's end", func(m codexRPC) (bool, error) {
		if m.Method == "" {
			_, err := asked(m)
			return false, err
		}
		var p struct {
			Thread string `json:"threadId"`
			Item   struct {
				Type string `json:"type"`
			} `json:"item"`
			Turn struct {
				Status string `json:"status"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			} `json:"turn"`
		}
		if json.Unmarshal(m.Params, &p) != nil || (p.Thread != "" && p.Thread != thread) {
			return false, nil
		}
		switch m.Method {
		case "item/completed":
			compacted = compacted || p.Item.Type == "contextCompaction"
		case "thread/compacted": // the deprecated notice of the same
			compacted = true
		case "turn/completed":
			if compacted && p.Turn.Status == "completed" {
				return true, nil
			}
			why := p.Turn.Status
			if p.Turn.Error != nil && p.Turn.Error.Message != "" {
				why += ": " + p.Turn.Error.Message
			}
			if compacted {
				return true, fmt.Errorf("codex app-server: the compaction's turn ended %s", strings.TrimSpace(why))
			}
			return true, errors.New("codex app-server: the compaction's turn ended with no compaction (" + strings.TrimSpace(why) + ")")
		}
		return false, nil
	})
}
