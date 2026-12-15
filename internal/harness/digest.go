package harness

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"
)

// The digest (ADR 0148, decision 12): what a session that cannot write a
// hand-over said last, read from its conversation's file with no model,
// for the session the platform moves its task to. Either harness's file
// is read here, whichever the session before ran: a move crosses them.

// Said is one text the assistant of a conversation wrote, in its order.
type Said struct {
	// Text is what it said, cut to the bound the reader was given.
	Text string
	// Cut: the text was longer, and its middle was left out.
	Cut bool
}

// ErrCompressed: the conversation's file is one its harness compressed
// (Codex's .jsonl.zst), which this reader does not open.
var ErrCompressed = errors.New("the conversation's file is compressed, and is not read here")

// LastSaid reads a conversation's file, of either harness, and gives the
// last n texts its main conversation's assistant wrote (oldest first),
// each cut to at most max bytes (its start and its end kept). What a
// subagent of the first harness said (isSidechain) is not the session's
// own, nor what the harness wrote in its place of an error of the API or
// a limit (model <synthetic>); Codex's subagents keep files of their own. Tool calls, their
// results, reasoning and the user's messages are not texts it wrote.
func LastSaid(file string, n, max int) ([]Said, error) {
	if strings.HasSuffix(file, ".zst") {
		return nil, ErrCompressed
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if n <= 0 {
		n = 5
	}
	var ring []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		for _, t := range saidIn(sc.Bytes()) {
			if ring = append(ring, t); len(ring) > n {
				ring = ring[1:]
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	out := make([]Said, 0, len(ring))
	for _, t := range ring {
		s := Said{Text: t}
		if max > 0 && len(t) > max {
			s.Text, s.Cut = cutMiddle(t, max), true
		}
		out = append(out, s)
	}
	return out, nil
}

// saidIn are the assistant's texts one line of a conversation's file
// holds: the first harness's assistant record ({"type": "assistant",
// "message": {"content": [{"type": "text", "text": ...}]}}, not a
// subagent's), or Codex's response item of an assistant's message
// ({"type": "response_item", "payload": {"type": "message", "role":
// "assistant", "content": [{"type": "output_text", "text": ...}]}}).
// Codex's event_msg agent_message says the same text again, and is not
// read.
func saidIn(line []byte) []string {
	if !bytes.Contains(line, []byte(`"assistant"`)) {
		return nil
	}
	var rec struct {
		Type      string          `json:"type"`
		Sidechain bool            `json:"isSidechain"`
		APIError  bool            `json:"isApiErrorMessage"`
		Error     json.RawMessage `json:"error"`
		Message   struct {
			Role    string          `json:"role"`
			Model   string          `json:"model"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Payload struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &rec) != nil {
		return nil
	}
	var content json.RawMessage
	switch {
	case rec.Type == "assistant" && !rec.Sidechain && !rec.APIError && len(rec.Error) == 0 && rec.Message.Model != "<synthetic>":
		// The harness's own words of an error (a model that did not answer,
		// a limit) are not the session's: a move is made for those.
		content = rec.Message.Content
	case rec.Type == "response_item" && rec.Payload.Type == "message" && rec.Payload.Role == "assistant":
		content = rec.Payload.Content
	default:
		return nil
	}
	var whole string
	if json.Unmarshal(content, &whole) == nil {
		if whole = strings.TrimSpace(whole); whole != "" {
			return []string{whole}
		}
		return nil
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(content, &blocks)
	var texts []string
	for _, b := range blocks {
		if (b.Type == "text" || b.Type == "output_text") && strings.TrimSpace(b.Text) != "" {
			texts = append(texts, strings.TrimSpace(b.Text))
		}
	}
	if len(texts) == 0 {
		return nil
	}
	return []string{strings.Join(texts, "\n")}
}

// LastAsked reads a conversation's file, of either harness, and gives the
// last prompt its main conversation was given (cut to max bytes as
// LastSaid cuts): for a session whose turns failed, what it was asked and
// did not do. A tool's result is not a prompt, nor what the harness puts
// in the user's place (the first harness's meta records, Codex's
// environment context and instructions, which begin with a tag); a
// subagent's prompt is not the session's. Found nothing: an empty Said.
func LastAsked(file string, max int) (Said, error) {
	if strings.HasSuffix(file, ".zst") {
		return Said{}, ErrCompressed
	}
	f, err := os.Open(file)
	if err != nil {
		return Said{}, err
	}
	defer f.Close()
	var last string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		if t := askedIn(sc.Bytes()); t != "" {
			last = t
		}
	}
	if err := sc.Err(); err != nil {
		return Said{}, fmt.Errorf("%s: %w", file, err)
	}
	out := Said{Text: last}
	if max > 0 && len(last) > max {
		out.Text, out.Cut = cutMiddle(last, max), true
	}
	return out, nil
}

// askedIn is the prompt one line of a conversation's file holds, if it
// holds one: the first harness's {"type": "user", "message": {"content":
// "..." or [{"type": "text", ...}]}} (not a tool's result, a meta record
// or a subagent's), or Codex's {"type": "response_item", "payload":
// {"type": "message", "role": "user", "content": [{"type": "input_text",
// ...}]}}.
func askedIn(line []byte) string {
	if !bytes.Contains(line, []byte(`"user"`)) {
		return ""
	}
	var rec struct {
		Type      string `json:"type"`
		Sidechain bool   `json:"isSidechain"`
		Meta      bool   `json:"isMeta"`
		Message   struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Payload struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &rec) != nil {
		return ""
	}
	var content json.RawMessage
	switch {
	case rec.Type == "user" && rec.Message.Role == "user" && !rec.Sidechain && !rec.Meta:
		content = rec.Message.Content
	case rec.Type == "response_item" && rec.Payload.Type == "message" && rec.Payload.Role == "user":
		content = rec.Payload.Content
	default:
		return ""
	}
	var texts []string
	var whole string
	if json.Unmarshal(content, &whole) == nil {
		texts = []string{whole}
	} else {
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		_ = json.Unmarshal(content, &blocks)
		for _, b := range blocks {
			if b.Type == "text" || b.Type == "input_text" {
				texts = append(texts, b.Text)
			}
		}
	}
	var kept []string
	for _, t := range texts {
		if t = strings.TrimSpace(t); t != "" && !strings.HasPrefix(t, "<") {
			kept = append(kept, t)
		}
	}
	return strings.Join(kept, "\n")
}

// cutMiddle keeps a text's start and end within max bytes, whole runes,
// and says what it left out.
func cutMiddle(t string, max int) string {
	const gap = "\n[... cut here ...]\n"
	if max <= len(gap)+2 {
		return validPrefix(t, max)
	}
	half := (max - len(gap)) / 2
	head := validPrefix(t, half)
	tail := t[len(t)-half:]
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	return head + gap + tail
}

func validPrefix(t string, n int) string {
	if n >= len(t) {
		return t
	}
	for n > 0 && !utf8.RuneStart(t[n]) {
		n--
	}
	return t[:n]
}
