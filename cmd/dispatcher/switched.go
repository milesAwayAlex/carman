package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"carman/internal/dispatch/message"
)

// A harness that changes a session's model by itself writes an entry of
// its own into the conversation's record (ADR 0092):
// a line of type system whose subtype is model_fallback,
// model_consent_fallback or model_refusal_fallback, with the model asked
// for and the model taken. The session's hook, at the end of each turn, a
// moment after it (the listener) and at the start of the next, reads what
// the record gained since it last looked, and tells the dispatcher what it
// found. It keeps its place for each session in a file of its own.
// Whatever goes wrong here costs only the telling: the hook goes on as if
// nothing had been found.

// mostLooked is the most of a record read in one look; of more, the end.
// mostLine is the longest line taken apart: a longer one is some tool's
// output, not an entry of the harness's own.
const (
	mostLooked = 16 << 20
	mostLine   = 1 << 20
	lookFor    = 2 * time.Second
)

// lateLook is how long after a turn's end the session's listener looks
// again: the harness writes the turn's last lines after its hooks ran.
var lateLook = 2 * time.Second

// How long the dispatcher is not asked again after it did not know the
// call (an older one), and after it said the session is not this pod's.
const (
	askAgainAfter = time.Hour
	askAgainSoon  = 10 * time.Minute
)

// lookedState is the hook's place in one session's record.
type lookedState struct {
	// Path and Offset: how far the record was read.
	Path   string `json:"path"`
	Offset int64  `json:"offset"`
	// Model is the model the dispatcher was last told answered the main
	// conversation: it is told again only when another does. Last is the
	// one that answered it last, as far as the record was read, after the
	// last switch.
	Model string `json:"model,omitempty"`
	Last  string `json:"last,omitempty"`
	// Owed are switches found and not yet told (the dispatcher did not
	// answer): told with the next look.
	Owed []message.ModelSwitch `json:"owed,omitempty"`
	// NotBefore: the dispatcher is not asked before then. The record is
	// read on meanwhile, and what is found is owed.
	NotBefore time.Time `json:"not_before,omitzero"`
	// Elsewhere is the model one request was run again on (a refusal's
	// re-run, for that request only) whose answer the record may still
	// bring: that model's answers are not what the session is on.
	Elsewhere string `json:"elsewhere,omitempty"`
}

func lookedDir() string { return harnessDir() + "-record" }

func lookedFile(session string) (string, bool) {
	if session == "" || strings.ContainsAny(session, "/.") {
		return "", false
	}
	return filepath.Join(lookedDir(), session), true
}

func readLooked(session string) (lookedState, bool) {
	var st lookedState
	f, ok := lookedFile(session)
	if !ok {
		return st, false
	}
	b, err := os.ReadFile(f)
	if err != nil || json.Unmarshal(b, &st) != nil {
		return lookedState{}, false
	}
	return st, true
}

func writeLooked(session string, st lookedState) {
	f, ok := lookedFile(session)
	if !ok || os.MkdirAll(lookedDir(), 0o700) != nil {
		return
	}
	b, _ := json.Marshal(st)
	// A name of this process's own: the turn's end, the listener's later
	// look and the next turn's start may write at once, and a reader must
	// never meet half a file.
	tmp := filepath.Join(lookedDir(), fmt.Sprintf(".%s.%d", session, os.Getpid()))
	if os.WriteFile(tmp, b, 0o600) != nil || os.Rename(tmp, f) != nil {
		os.Remove(tmp)
	}
}

// notBefore notes that the dispatcher is not to be asked of a session
// before a time.
func notBefore(session string, t time.Time) {
	if st, ok := readLooked(session); ok {
		st.NotBefore = t
		writeLooked(session, st)
	}
}

// lookFrom marks a session's record as read up to where it ends now: at a
// session's start, so that what an older conversation holds is not told
// as if it had just happened. A record the hook has a place in already
// (its harness was started again where it ran before) is read on from
// there: what the harness wrote last, before it ended, is still to be read.
func lookFrom(session, path string) {
	if path == "" {
		return
	}
	// The model told before is not kept: the first turn's is told again.
	st := lookedState{Path: path}
	if fi, err := os.Stat(path); err == nil {
		st.Offset = fi.Size()
	}
	if old, ok := readLooked(session); ok {
		st.Owed, st.NotBefore = old.Owed, old.NotBefore
		if old.Path == path && old.Offset <= st.Offset {
			st.Offset = old.Offset
		}
	}
	writeLooked(session, st)
}

// lookForSwitches reads what a session's record gained since the last
// look, and says what the dispatcher is to be told, if anything: the
// harness's switches of model, and the model that answered the main
// conversation last where that is another than was last told. A session
// whose record was never marked (its hook is newer than its start) is
// marked now and nothing of it told.
func lookForSwitches(session, path string) (message.ModelReport, bool) {
	r := message.ModelReport{Session: session}
	if path == "" {
		return r, false
	}
	st, ok := readLooked(session)
	if !ok || st.Path != path {
		lookFrom(session, path)
		return r, false
	}
	found, model, end, elsewhere := readRecord(path, st.Offset, time.Now().Add(lookFor), st.Elsewhere)
	st.Offset, st.Elsewhere = end, elsewhere
	st.Owed = append(st.Owed, found...)
	if len(st.Owed) > message.MostSwitches {
		st.Owed = st.Owed[len(st.Owed)-message.MostSwitches:]
	}
	for _, w := range found {
		if !w.Local {
			st.Last = "" // what answered before it is not what it is on now
		}
	}
	if model != "" {
		st.Last = model
	}
	// Kept before the telling: a dispatcher that does not answer leaves
	// what was found owed, and the record is not read twice.
	writeLooked(session, st)
	r.Switches = st.Owed
	if st.Last != "" && (st.Last != st.Model || len(r.Switches) > 0) {
		r.Model = st.Last
	}
	if time.Now().Before(st.NotBefore) {
		return r, false
	}
	return r, len(r.Switches) > 0 || r.Model != ""
}

// toldSwitches notes that the dispatcher has what a look found.
func toldSwitches(session string, r message.ModelReport) {
	st, ok := readLooked(session)
	if !ok {
		return
	}
	st.Owed = nil
	if r.Model != "" {
		st.Model = r.Model
	}
	writeLooked(session, st)
}

// recordEntry is a line of a conversation's record, as far as it is read.
type recordEntry struct {
	Type        string `json:"type"`
	Subtype     string `json:"subtype"`
	IsSidechain bool   `json:"isSidechain"`
	UUID        string `json:"uuid"`
	Timestamp   string `json:"timestamp"`
	Content     any    `json:"content"`
	// Of the harness's entries about a model.
	Trigger            string `json:"trigger"`
	Choice             string `json:"choice"`
	Scope              string `json:"scope"`
	OriginalModel      string `json:"originalModel"`
	FallbackModel      string `json:"fallbackModel"`
	PersistedAsDefault bool   `json:"persistedAsDefault"`
	// Of an answer.
	Message struct {
		Model string `json:"model"`
	} `json:"message"`
}

// readRecord reads a record from an offset to its end, or to the bound or
// the time it is given, and gives the harness's switches of model in it,
// the model that answered the main conversation last after the last of
// them, and how far it read (the end of the last whole line). A record
// shorter than the offset is another file: read from its start.
//
// A request run again on another model, for that request alone, is
// answered by that model while the session stays on its own: such answers
// are not counted as what answers the session, in this look or, where the
// record brings them later (the harness writes a turn's last lines after
// the turn's end), in the next. elsewhere is that model, from the look
// before and for the look after; the first answer by any other model ends
// it.
func readRecord(path string, offset int64, until time.Time, elsewhere string) (found []message.ModelSwitch, model string, end int64, after string) {
	end, after = offset, elsewhere
	f, err := os.Open(path)
	if err != nil {
		return nil, "", end, after
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, "", end, after
	}
	size := fi.Size()
	if size < offset {
		offset = 0
	}
	skip := false
	if size-offset > mostLooked {
		// More than is read in one look: its end, from the next whole line.
		offset, skip = size-mostLooked, true
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, "", end, after
	}
	end = offset
	rd := bufio.NewReaderSize(io.LimitReader(f, size-offset), 256<<10)
	for n := 0; ; n++ {
		if n%64 == 63 && time.Now().After(until) {
			break // the rest at the next look
		}
		line, long, err := readLine(rd)
		if err != nil {
			break // the end, or a line still being written: next time
		}
		end += int64(line.read)
		if skip {
			skip = false
			continue
		}
		if long {
			continue
		}
		// A first look that does not rest on how the line is spaced: the
		// words an entry of the harness's, or an answer, must hold.
		b := line.bytes
		if !bytes.Contains(b, []byte(`"model_`)) && !bytes.Contains(b, []byte(`"assistant"`)) {
			continue
		}
		var e recordEntry
		if json.Unmarshal(b, &e) != nil || e.IsSidechain {
			continue
		}
		switch {
		case e.Type == "assistant":
			m := e.Message.Model
			if m == "" || strings.HasPrefix(m, "<") {
				continue
			}
			if after != "" {
				if message.SameModel(m, after) {
					continue // the re-run's own answer
				}
				after = ""
			}
			model = m
		case e.Type == "system" && (e.Subtype == message.SwitchFallback || e.Subtype == message.SwitchConsent || e.Subtype == message.SwitchRefusal):
			if e.OriginalModel == "" || e.FallbackModel == "" {
				continue
			}
			w := message.ModelSwitch{Entry: e.UUID, Kind: e.Subtype, Why: e.Trigger, From: e.OriginalModel, To: e.FallbackModel,
				Default: e.PersistedAsDefault, Local: e.Subtype == message.SwitchRefusal && e.Scope == "local"}
			if e.Subtype == message.SwitchConsent {
				w.Why = e.Choice
			}
			if s, ok := e.Content.(string); ok {
				w.Words = cut(strings.Join(strings.Fields(s), " "), 200)
			}
			if t, err := time.Parse(time.RFC3339Nano, e.Timestamp); err == nil {
				w.At = t.UTC()
			}
			found = append(found, w)
			if w.Local {
				after = w.To
			} else {
				// What answered before it is not what the session is on now.
				model, after = "", ""
			}
		}
	}
	return found, model, end, after
}

func cut(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// aLine is one line read: its bytes without the newline, where it was
// short enough to keep, and how many bytes it took of the file.
type aLine struct {
	bytes []byte
	read  int
}

// readLine reads one whole line. A line longer than mostLine is read past
// and said to be long; one with no newline yet is an error, and none of
// it counts as read.
func readLine(rd *bufio.Reader) (l aLine, long bool, err error) {
	for {
		part, err := rd.ReadSlice('\n')
		l.read += len(part)
		if err == bufio.ErrBufferFull {
			if !long && len(l.bytes)+len(part) <= mostLine {
				l.bytes = append(l.bytes, part...)
			} else {
				long, l.bytes = true, nil
			}
			continue
		}
		if err != nil {
			return aLine{}, false, err
		}
		if !long && len(l.bytes)+len(part) <= mostLine {
			l.bytes = append(l.bytes, part...)
			l.bytes = bytes.TrimRight(l.bytes, "\r\n")
		} else {
			long, l.bytes = true, nil
		}
		return l, long, nil
	}
}
