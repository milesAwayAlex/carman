package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/message"
)

// The harness's entries as it writes them into a conversation's record:
// the first is one a pod's harness wrote (2.1.330), its ids changed.
const (
	entryConsent  = `{"parentUuid":"0e84925a","isSidechain":false,"type":"system","subtype":"model_consent_fallback","content":"Switched to Small 5 for this session · Strong 5 requires usage credits · /model to change","level":"warning","choice":"cancelled","originalModel":"claude-strong-5","originalModelName":"Strong 5","fallbackModel":"claude-small-5","persistedAsDefault":false,"isMeta":false,"uuid":"67c9e5a0-c4c1-4e19-8203-d893577c71df","timestamp":"2026-12-01T07:30:44.147Z","userType":"external","entrypoint":"cli","sessionId":"s1","version":"2.1.330"}`
	entryFallback = `{"isSidechain":false,"type":"system","subtype":"model_fallback","content":"Switched to Small 5 because Strong 5 is overloaded","level":"warning","trigger":"overloaded","originalModel":"claude-strong-5","fallbackModel":"claude-small-5","isMeta":false,"uuid":"11111111-aaaa","timestamp":"2026-12-01T08:00:00.000Z"}`
	entryLocal    = `{"isSidechain":false,"type":"system","subtype":"model_refusal_fallback","direction":"retry","scope":"local","content":"one request","level":"warning","trigger":"refusal","originalModel":"claude-strong-5","fallbackModel":"claude-middle-5","uuid":"22222222-bbbb","timestamp":"2026-12-01T08:10:00.000Z"}`
	entrySide     = `{"isSidechain":true,"type":"system","subtype":"model_fallback","trigger":"overloaded","originalModel":"claude-strong-5","fallbackModel":"claude-small-5","uuid":"33333333-cccc","timestamp":"2026-12-01T08:20:00.000Z"}`
)

func answer(model string, side bool) string {
	b, _ := json.Marshal(map[string]any{"type": "assistant", "isSidechain": side, "message": map[string]any{"model": model, "content": []any{}}})
	return string(b)
}

// TestR2TheRecordIsReadForTheHarnessSwitches (ADR
// 0092): what the hook finds in what a conversation's
// record gained. Only the harness's own entries of a change of model, of
// the main conversation; the model that answered last after the last of
// them; each line once, across looks; and nothing that goes wrong (no
// file, a line still being written, a line too long, a file that is
// another) is more than nothing found.
func TestR2TheRecordIsReadForTheHarnessSwitches(t *testing.T) {
	t.Setenv("DISPATCHER_HARNESS_DIR", filepath.Join(t.TempDir(), "harness"))
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	add := func(lines ...string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		for _, l := range lines {
			f.WriteString(l)
		}
	}
	// A conversation of before: one that was moved long ago. A session
	// that starts on it says nothing of that.
	add(answer("claude-strong-5", false)+"\n", entryConsent+"\n", answer("claude-small-5", false)+"\n")
	lookFrom("s1", path)
	if r, tell := lookForSwitches("s1", path); tell {
		t.Fatalf("at a session's start, of what its record held before: %+v", r)
	}
	// A turn on its model: the model is told once, and not again.
	add(answer("claude-strong-5", false) + "\n")
	r, tell := lookForSwitches("s1", path)
	if !tell || r.Model != "claude-strong-5" || len(r.Switches) != 0 {
		t.Fatalf("a first turn: %v %+v", tell, r)
	}
	toldSwitches("s1", r)
	add(answer("claude-strong-5", false)+"\n", `{"type":"user","message":{"content":"model_consent_fallback is a word a person may write"}}`+"\n")
	if r, tell := lookForSwitches("s1", path); tell {
		t.Fatalf("a turn on the same model: %+v", r)
	}
	// The harness moves the session: the entry is found, with what
	// answered after it; a subagent's entry and answers, the harness's
	// own words and a request run again elsewhere move nothing.
	add(entryConsent+"\n", answer("<synthetic>", false)+"\n", answer("claude-other-5", true)+"\n", entrySide+"\n", answer("claude-small-5", false)+"\n", entryLocal+"\n")
	r, tell = lookForSwitches("s1", path)
	if !tell || len(r.Switches) != 2 || r.Model != "claude-small-5" {
		t.Fatalf("after the harness moved it: %v %+v", tell, r)
	}
	w := r.Switches[0]
	if w.Kind != message.SwitchConsent || w.Why != "cancelled" || w.From != "claude-strong-5" || w.To != "claude-small-5" || w.Default || w.Local ||
		w.Entry != "67c9e5a0-c4c1-4e19-8203-d893577c71df" || !w.At.Equal(time.Date(2026, 12, 1, 7, 30, 44, 147000000, time.UTC)) || !strings.HasPrefix(w.Words, "Switched to Small 5 for this session") {
		t.Errorf("the entry as read: %+v", w)
	}
	if l := r.Switches[1]; l.Kind != message.SwitchRefusal || !l.Local || l.Why != "refusal" {
		t.Errorf("a request run again elsewhere: %+v", l)
	}
	// The dispatcher did not answer: the switches are owed, and told with
	// the next look; the record is not read twice.
	add(answer("claude-small-5", false) + "\n")
	r, tell = lookForSwitches("s1", path)
	if !tell || len(r.Switches) != 2 || r.Model != "claude-small-5" {
		t.Fatalf("owed from the look before: %v %+v", tell, r)
	}
	toldSwitches("s1", r)
	if r, tell := lookForSwitches("s1", path); tell {
		t.Fatalf("after it was told: %+v", r)
	}
	// For a turn only: the entry, and at the next turn its model again.
	add(entryFallback+"\n", answer("claude-small-5", false)+"\n")
	r, tell = lookForSwitches("s1", path)
	if !tell || len(r.Switches) != 1 || r.Switches[0].Kind != message.SwitchFallback || r.Switches[0].Why != "overloaded" || r.Model != "claude-small-5" {
		t.Fatalf("a switch for the turn: %v %+v", tell, r)
	}
	toldSwitches("s1", r)
	add(answer("claude-strong-5", false) + "\n")
	r, tell = lookForSwitches("s1", path)
	if !tell || len(r.Switches) != 0 || r.Model != "claude-strong-5" {
		t.Fatalf("back on its model: %v %+v", tell, r)
	}
	toldSwitches("s1", r)

	// A line still being written is read when it is whole.
	half := entryFallback[:len(entryFallback)/2]
	add(strings.Replace(half, "11111111-aaaa", "44444444-dddd", 1))
	if r, tell := lookForSwitches("s1", path); tell {
		t.Fatalf("half a line: %+v", r)
	}
	add(entryFallback[len(entryFallback)/2:] + "\n")
	if r, tell := lookForSwitches("s1", path); !tell || len(r.Switches) != 1 {
		t.Fatalf("the line, whole: %v %+v", tell, r)
	} else {
		toldSwitches("s1", r)
	}
	// A line too long to be an entry of the harness's is read past, and
	// what follows it is found.
	add(`{"type":"user","message":{"content":"`+strings.Repeat("x", mostLine+10)+`"}}`+"\n", strings.Replace(entryFallback, "11111111-aaaa", "55555555-eeee", 1)+"\n")
	if r, tell := lookForSwitches("s1", path); !tell || len(r.Switches) != 1 || r.Switches[0].Entry != "55555555-eeee" {
		t.Fatalf("after a long line: %v %+v", tell, r)
	} else {
		toldSwitches("s1", r)
	}
	// A record shorter than where the hook was: another file, read from
	// its start.
	os.WriteFile(path, []byte(strings.Replace(entryFallback, "11111111-aaaa", "66666666-ffff", 1)+"\n"), 0o600)
	if r, tell := lookForSwitches("s1", path); !tell || len(r.Switches) != 1 || r.Switches[0].Entry != "66666666-ffff" {
		t.Fatalf("a record that is another file: %v %+v", tell, r)
	}
	// No record, no path, a session never marked, a name that is no
	// session's: nothing, and no failure.
	for _, c := range [][2]string{{"s1", filepath.Join(t.TempDir(), "none.jsonl")}, {"s1", ""}, {"never", path}, {"../x", path}, {"", path}} {
		if r, tell := lookForSwitches(c[0], c[1]); tell {
			t.Errorf("session %q, record %q: %+v", c[0], c[1], r)
		}
	}
	// Its harness started again where it ran before: the record is read
	// on from the hook's place, so what the harness wrote last before it
	// ended is found, and what was read is not read again.
	os.WriteFile(path, []byte(answer("claude-strong-5", false)+"\n"), 0o600)
	lookFrom("again", path)
	add(strings.Replace(entryFallback, "11111111-aaaa", "aaaaaaaa-last", 1) + "\n")
	lookFrom("again", path)
	if r, tell := lookForSwitches("again", path); !tell || len(r.Switches) != 1 || r.Switches[0].Entry != "aaaaaaaa-last" {
		t.Fatalf("what its harness wrote last before it was started again: %v %+v", tell, r)
	} else {
		toldSwitches("again", r)
	}
	lookFrom("again", path)
	if r, tell := lookForSwitches("again", path); tell {
		t.Fatalf("read again after a start: %+v", r)
	}
	// An entry written with other spacing than the harness's is found too,
	// and the hook's place is never left half written beside it.
	spaced := strings.NewReplacer(`":`, `" : `, `,"`, `, "`).Replace(strings.Replace(entryFallback, "11111111-aaaa", "dddddddd-spaced", 1))
	add(spaced + "\n")
	if r, tell := lookForSwitches("again", path); !tell || len(r.Switches) != 1 || r.Switches[0].Entry != "dddddddd-spaced" {
		t.Fatalf("an entry spaced otherwise: %v %+v", tell, r)
	} else {
		toldSwitches("again", r)
	}
	if left, _ := filepath.Glob(filepath.Join(lookedDir(), ".*")); len(left) != 0 {
		t.Errorf("temporary files left beside the hook's places: %v", left)
	}
	// A request run again on another model, for that request alone: its
	// answer is not what the session is on, in the look that finds the
	// entry or, where the record brings the answer after the turn's end,
	// in the next; the session's own model answering ends it.
	lone := filepath.Join(t.TempDir(), "lone.jsonl")
	os.WriteFile(lone, []byte(answer("claude-strong-5", false)+"\n"), 0o600)
	lookFrom("lone", lone)
	write := func(lines ...string) {
		f, _ := os.OpenFile(lone, os.O_APPEND|os.O_WRONLY, 0o600)
		defer f.Close()
		for _, l := range lines {
			f.WriteString(l + "\n")
		}
	}
	write(answer("claude-strong-5", false))
	if r, tell := lookForSwitches("lone", lone); !tell || r.Model != "claude-strong-5" {
		t.Fatalf("a first turn: %v %+v", tell, r)
	} else {
		toldSwitches("lone", r)
	}
	write(entryLocal, answer("claude-middle-5", false), answer("claude-middle-5", false))
	if r, tell := lookForSwitches("lone", lone); !tell || len(r.Switches) != 1 || !r.Switches[0].Local || r.Model != "claude-strong-5" {
		t.Fatalf("a request run again elsewhere, its answer in the same look: %v %+v", tell, r)
	} else {
		toldSwitches("lone", r)
	}
	write(strings.Replace(entryLocal, "22222222-bbbb", "22222222-cccc", 1))
	if r, tell := lookForSwitches("lone", lone); !tell || len(r.Switches) != 1 || r.Model != "claude-strong-5" {
		t.Fatalf("the entry at the turn's end: %v %+v", tell, r)
	} else {
		toldSwitches("lone", r)
	}
	write(answer("claude-middle-5", false))
	if r, tell := lookForSwitches("lone", lone); tell {
		t.Fatalf("the re-run's answer, which the record brought after the turn's end, is told as what answers the session: %+v", r)
	}
	write(answer("claude-strong-5", false), answer("claude-middle-5", false))
	if r, tell := lookForSwitches("lone", lone); !tell || r.Model != "claude-middle-5" || len(r.Switches) != 0 {
		t.Fatalf("after its own model answered, another that answers is what it is on: %v %+v", tell, r)
	}
	// More than a look reads: its end only, from a whole line.
	big := filepath.Join(t.TempDir(), "big.jsonl")
	lookFrom("big", big)
	pad := `{"type":"user","message":{"content":"` + strings.Repeat("y", 1000) + `"}}` + "\n"
	f, _ := os.Create(big)
	f.WriteString(strings.Replace(entryFallback, "11111111-aaaa", "77777777-old", 1) + "\n")
	for i := 0; i < mostLooked/len(pad)+10; i++ {
		f.WriteString(pad)
	}
	f.WriteString(strings.Replace(entryFallback, "11111111-aaaa", "88888888-new", 1) + "\n")
	f.Close()
	if r, tell := lookForSwitches("big", big); !tell || len(r.Switches) != 1 || r.Switches[0].Entry != "88888888-new" {
		t.Fatalf("a record grown by more than a look reads: %v %+v", tell, r)
	}
}

// TestR2TheHookTellsTheHarnessSwitch: at the end of a turn the hook tells
// the dispatcher what the harness wrote of changing the model, once; a
// dispatcher that does not know the call (an older one) changes nothing
// of what the hook does besides.
func TestR2TheHookTellsTheHarnessSwitch(t *testing.T) {
	var mu sync.Mutex
	var reports []message.ModelReport
	var presences, asked int
	refuse := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/v1/inbox/take":
			if r.URL.Query().Get("x") == "" && strings.Contains(r.Header.Get("Content-Type"), "json") {
				var q struct{ Wait string }
				json.NewDecoder(r.Body).Decode(&q)
				if q.Wait != "" {
					// A listener's asking.
					mu.Unlock()
					time.Sleep(300 * time.Millisecond)
					mu.Lock()
					w.Write([]byte(`{"busy":true}`))
					return
				}
			}
		case "/v1/sessions":
			presences++
		case "/v1/sessions/model":
			asked++
			if refuse != 0 {
				http.Error(w, `{"error":"no"}`, refuse)
				return
			}
			var m message.ModelReport
			json.NewDecoder(r.Body).Decode(&m)
			reports = append(reports, m)
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	token := filepath.Join(t.TempDir(), "token")
	os.WriteFile(token, []byte("t"), 0o600)
	t.Setenv("DISPATCHER_URL", srv.URL)
	t.Setenv("DISPATCHER_IDENTITY", token)
	t.Setenv("DISPATCHER_HARNESS_DIR", filepath.Join(t.TempDir(), "harness"))
	t.Setenv("CMEM_HOOK", "")
	t.Setenv("DISPATCHER_HOOK", "")
	t.Setenv("DISPATCHER_SESSION_KIND", "headless")
	path := filepath.Join(t.TempDir(), "s9.jsonl")
	os.WriteFile(path, []byte(answer("claude-strong-5", false)+"\n"), 0o600)
	source := "startup"
	run := func(event string) {
		t.Helper()
		in, _ := json.Marshal(map[string]string{"session_id": "s9", "hook_event_name": event, "cwd": "/work", "transcript_path": path, "source": source})
		r, w, _ := os.Pipe()
		w.Write(in)
		w.Close()
		old, out := os.Stdin, os.Stdout
		os.Stdin = r
		os.Stdout, _ = os.Open(os.DevNull)
		defer func() { os.Stdin, os.Stdout = old, out }()
		if err := hook(context.Background(), map[string][]string{}); err != nil {
			t.Fatal(err)
		}
	}
	add := func(lines ...string) {
		f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		defer f.Close()
		for _, l := range lines {
			f.WriteString(l + "\n")
		}
	}
	count := func() (int, int) { mu.Lock(); defer mu.Unlock(); return len(reports), presences }
	run("SessionStart")
	add(entryConsent, answer("claude-small-5", false))
	// An older dispatcher: the turn's end is said as ever, the switch stays
	// owed, and the dispatcher is not asked again for a while (no session
	// posts at every look to one that does not know the call).
	refuse = http.StatusNotFound
	_, before := count()
	run("Stop")
	run("Stop")
	run("UserPromptSubmit")
	if n, p := count(); n != 0 || p != before+3 || asked != 1 {
		t.Fatalf("with a dispatcher that does not know the call: %d reports, %d words of the session, asked %d times", n, p-before, asked)
	}
	// The while is over, and the dispatcher is a newer one.
	notBefore("s9", time.Time{})
	refuse = 0
	run("Stop")
	if n, _ := count(); n != 1 || len(reports[0].Switches) != 1 || reports[0].Switches[0].From != "claude-strong-5" || reports[0].Model != "claude-small-5" || reports[0].Session != "s9" {
		t.Fatalf("told at the end of a turn: %+v", reports)
	}
	// Nothing new: nothing told. A turn cut by an error looks too.
	run("Stop")
	add(answer("claude-strong-5", false))
	run("StopFailure")
	if n, _ := count(); n != 2 || len(reports[1].Switches) != 0 || reports[1].Model != "claude-strong-5" {
		t.Fatalf("after a turn with nothing new and one that put it back: %+v", reports)
	}
	// The harness writes a turn's last lines after its Stop hooks ran: the
	// session's listener looks again a moment later, and so does the next
	// turn's start. A headless run has no listener.
	lateLook = 10 * time.Millisecond
	defer func() { lateLook = 2 * time.Second }()
	listen := func() {
		t.Helper()
		in, _ := json.Marshal(map[string]string{"session_id": "s9", "hook_event_name": "Stop", "cwd": "/work", "transcript_path": path})
		r, w, _ := os.Pipe()
		w.Write(in)
		w.Close()
		old := os.Stdin
		os.Stdin = r
		defer func() { os.Stdin = old }()
		// It listens (the dispatcher holds its asking a moment, then says
		// the session is busy, and it ends), and looks beside that.
		if err := hook(context.Background(), map[string][]string{"wait": {"1m"}}); err != nil {
			t.Fatal(err)
		}
	}
	run("Stop")
	add(strings.Replace(entryFallback, "11111111-aaaa", "99999999-late", 1), answer("claude-small-5", false))
	listen()
	if n, _ := count(); n != 2 {
		t.Fatalf("a headless run's listener looked: %+v", reports)
	}
	t.Setenv("DISPATCHER_SESSION_KIND", "interactive")
	listen()
	if n, _ := count(); n != 3 || len(reports[2].Switches) != 1 || reports[2].Switches[0].Entry != "99999999-late" || reports[2].Model != "claude-small-5" {
		t.Fatalf("what was written after the turn's end, at the listener's look: %+v", reports)
	}
	add(answer("claude-strong-5", false))
	run("UserPromptSubmit")
	if n, _ := count(); n != 4 || reports[3].Model != "claude-strong-5" {
		t.Fatalf("at the next turn's start: %+v", reports)
	}
	// What the dispatcher says it will never take is dropped, not kept to
	// be sent at every look; and where it says the session is not this
	// pod's, it is asked again later, with what was found meanwhile.
	t.Setenv("DISPATCHER_SESSION_KIND", "headless")
	base, _ := count()
	add(strings.Replace(entryFallback, "11111111-aaaa", "bbbbbbbb-bad", 1), answer("claude-small-5", false))
	refuse, asked = http.StatusBadRequest, 0
	run("Stop")
	refuse = 0
	run("Stop")
	if n, _ := count(); n != base || asked != 1 {
		t.Fatalf("after a report the dispatcher refused as no report: %d more reports, asked %d times: %+v", n-base, asked, reports)
	}
	add(strings.Replace(entryFallback, "11111111-aaaa", "cccccccc-held", 1))
	refuse, asked = http.StatusForbidden, 0
	run("Stop")
	run("Stop")
	refuse = 0
	if asked != 1 {
		t.Fatalf("a session the dispatcher says is not this pod's: asked %d times", asked)
	}
	notBefore("s9", time.Time{})
	run("Stop")
	if n, _ := count(); n != base+1 || len(reports[base].Switches) != 1 || reports[base].Switches[0].Entry != "cccccccc-held" {
		t.Fatalf("what was found while it was not asked: %+v", reports)
	}
	// Opened again in the same pod on its conversation (--resume): the
	// hook's place is still there, with the model it told last. The
	// dispatcher forgets that model at the start, and a resumed harness
	// says none: the first turn's model is told again, the same or not.
	add(answer("claude-strong-5", false))
	run("Stop")
	told, _ := count()
	if reports[told-1].Model != "claude-strong-5" {
		t.Fatalf("before it was opened again: %+v", reports)
	}
	source = "resume"
	run("SessionStart")
	add(answer("claude-strong-5", false))
	run("Stop")
	if n, _ := count(); n != told+1 || reports[told].Model != "claude-strong-5" || len(reports[told].Switches) != 0 {
		t.Fatalf("its first turn on the same model after it was opened again: %d more reports: %+v", n-told, reports)
	}
}
