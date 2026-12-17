package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/lifecycle/records"
)

// standInAsks is a stand-in dispatcher for the asks: it answers
// /v1/lifecycle/asks as the dispatcher would, to the owner's token only,
// keeps what was given and refused, and records each answer it was sent.
type standInAsks struct {
	mu       sync.Mutex
	asks     map[string]records.AskView // by message id
	latest   map[string]string          // task -> its latest ask
	answers  []string                   // "give ID", "no ID: WORDS"
	refuseAs string                     // a refusal the next answer gets, as a race would
}

func newStandInAsks(t *testing.T, now time.Time) (*standInAsks, string) {
	t.Helper()
	st := &standInAsks{asks: map[string]records.AskView{}, latest: map[string]string{}}
	add := func(v records.AskView) {
		st.asks[v.Message] = v
		if old, ok := st.latest[v.Task]; !ok || st.asks[old].At.Before(v.At) {
			st.latest[v.Task] = v.Message
		}
	}
	add(records.AskView{Message: "1217-0053-aaaaaaaaaaaa", Task: "t1209-2201-760bd655", Title: "Build the parser", Agent: "platform",
		Session: "83734c95-1673-4ed2-8846-6f52fb9d7ad6", To: "owner", At: now.Add(-12 * time.Minute), What: "26 children", Flags: "--children 26",
		Words: "Done: the lexer.\nLeft: the parser's cases,\none child each.", State: records.AskOpen, TaskState: "open",
		Standing: "used 3500000 of its budget of 4000000 weighted tokens (its children's use counted); 10 of 10 children ever made, 0 of 1 on the strongest model"})
	add(records.AskView{Message: "1217-0110-bbbbbbbbbbbb", Task: "t1217-0001-0badcafe", Title: "Review the slice", Agent: "platform",
		Session: "99990000-1673-4ed2-8846-6f52fb9d7ad6", To: "owner", At: now.Add(-3 * time.Minute), What: "a budget of 9000000 weighted tokens", Flags: "--budget 9000000",
		State: records.AskOpen, TaskState: "open", Standing: "used 4900000 of its budget of 5000000 weighted tokens"})
	add(records.AskView{Message: "1216-2200-cccccccccccc", Task: "t1216-2100-00000001", Title: "Old", Agent: "platform", Session: "1", To: "owner",
		At: now.Add(-3 * time.Hour), What: "2 children", Flags: "--children 2", State: records.AskGiven, AnsweredBy: "owner", AnsweredAt: now.Add(-2 * time.Hour), TaskState: "open"})
	add(records.AskView{Message: "1216-2300-dddddddddddd", Task: "t1216-2300-00000002", Title: "Earlier", Agent: "platform", Session: "2", To: "owner",
		At: now.Add(-2 * time.Hour), What: "3 children", Flags: "--children 3", State: records.AskReplaced, Latest: "1217-0001-eeeeeeeeeeee", TaskState: "open"})
	add(records.AskView{Message: "1216-2350-ffffffffffff", Task: "t1216-2350-00000003", Title: "Finished", Agent: "platform", Session: "3", To: "owner",
		At: now.Add(-time.Hour), What: "4 children", Flags: "--children 4", State: records.AskSettled, TaskState: "done"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		refuse := func(code int, words string) {
			w.WriteHeader(code)
			json.NewEncoder(w).Encode(map[string]string{"error": words})
		}
		if r.Header.Get("Authorization") != "Bearer owner-secret" {
			refuse(http.StatusForbidden, "forbidden: the owner's asks are read by the owner and his machine")
			return
		}
		id, one := strings.CutPrefix(r.URL.Path, "/v1/lifecycle/asks/")
		switch {
		case r.URL.Path == "/v1/lifecycle/asks" && r.Method == http.MethodGet:
			out := []records.AskView{}
			for _, v := range st.asks {
				if v.State == records.AskOpen && v.To == "owner" {
					out = append(out, v)
				}
			}
			// Newest first, as the dispatcher gives them.
			for i := range out {
				for j := i + 1; j < len(out); j++ {
					if out[j].At.After(out[i].At) {
						out[i], out[j] = out[j], out[i]
					}
				}
			}
			json.NewEncoder(w).Encode(out)
		case one && r.Method == http.MethodGet:
			if m, ok := st.latest[id]; ok {
				id = m
			}
			v, ok := st.asks[id]
			if !ok {
				refuse(http.StatusNotFound, "not found: no message "+id)
				return
			}
			json.NewEncoder(w).Encode(v)
		case one && r.Method == http.MethodPost:
			var in api.AskAnswer
			json.NewDecoder(r.Body).Decode(&in)
			v, ok := st.asks[id]
			switch {
			case !ok:
				refuse(http.StatusNotFound, "not found: no message "+id)
				return
			case st.refuseAs != "":
				refuse(http.StatusBadRequest, st.refuseAs)
				st.refuseAs = ""
				return
			case v.State != records.AskOpen:
				refuse(http.StatusBadRequest, "invalid: answered already")
				return
			}
			switch in.Action {
			case "give":
				st.answers = append(st.answers, "give "+id)
				v.State = records.AskGiven
				st.asks[id] = v
				json.NewEncoder(w).Encode(api.AskGiven{Extended: api.Extended{Task: records.Task{ID: v.Task}}, Ask: v})
			case "no":
				st.answers = append(st.answers, "no "+id+": "+in.Words)
				v.State = records.AskRefused
				st.asks[id] = v
				json.NewEncoder(w).Encode(api.AskRefused{Ask: v})
			default:
				refuse(http.StatusBadRequest, "bad request: an answer to an ask is give or no")
			}
		default:
			refuse(http.StatusNotFound, "not found")
		}
	}))
	t.Cleanup(srv.Close)
	file := filepath.Join(t.TempDir(), "owner.token")
	os.WriteFile(file, []byte("owner-secret\n"), 0o600)
	t.Setenv("CARMAN_DISPATCHER_URL", srv.URL)
	t.Setenv("CARMAN_DISPATCHER_TOKEN", "machine-secret")
	t.Setenv("CARMAN_OWNER_TOKEN_FILE", file)
	return st, file
}

func (st *standInAsks) answered() string {
	st.mu.Lock()
	defer st.mu.Unlock()
	return strings.Join(st.answers, " | ")
}

// TestR2CarmanAsksListsTheOpenAsks (ADR new-carman-give): carman asks is
// the open asks for the owner, one line each, newest first, each with the
// command that gives it; none, it says so.
func TestR2CarmanAsksListsTheOpenAsks(t *testing.T) {
	st, _ := newStandInAsks(t, time.Now())
	var out, errOut bytes.Buffer
	if got := asksCmd("asks", nil, nil, &out, &errOut, false); got != exitLeft {
		t.Fatalf("carman asks: status %d, %s", got, errOut.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	want := []string{
		"1217-0110-bbbbbbbbbbbb  task t1217-0001-0badcafe (Review the slice) asks for a budget of 9000000 weighted tokens, 3m ago   carman give 1217-0110-bbbbbbbbbbbb",
		"1217-0053-aaaaaaaaaaaa  task t1209-2201-760bd655 (Build the parser) asks for 26 children, 12m ago   carman give 1217-0053-aaaaaaaaaaaa",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("carman asks:\n%s\nwant:\n%s", out.String(), strings.Join(want, "\n"))
	}
	st.mu.Lock()
	st.asks = map[string]records.AskView{}
	st.mu.Unlock()
	out.Reset()
	if got := asksCmd("asks", nil, nil, &out, &errOut, false); got != exitLeft || strings.TrimSpace(out.String()) != "no ask waits on you" {
		t.Errorf("no asks: status %d, %q", got, out.String())
	}
	if got := asksCmd("asks", []string{"extra"}, nil, &out, &errOut, false); got != exitNoMatch {
		t.Errorf("carman asks extra: status %d", got)
	}
	// The owner's: with no owner's token, nothing is asked.
	t.Setenv("CARMAN_OWNER_TOKEN_FILE", "")
	errOut.Reset()
	if got := asksCmd("asks", nil, nil, &out, &errOut, false); got != exitError || !strings.Contains(errOut.String(), "CARMAN_OWNER_TOKEN_FILE") {
		t.Errorf("with no owner's token: status %d, %s", got, errOut.String())
	}
}

// TestR2CarmanGiveShowsTheAskAndGivesIt (ADR new-carman-give): carman
// give shows who asks, what as the ask recorded it, its words in one
// line and where the task stands, asks y/N at a terminal, and gives it
// only on y; --yes skips the question, and away from a terminal it is
// needed. The task's id names its latest ask.
func TestR2CarmanGiveShowsTheAskAndGivesIt(t *testing.T) {
	st, _ := newStandInAsks(t, time.Now())
	var out, errOut bytes.Buffer
	// No: nothing is given.
	if got := asksCmd("give", []string{"1217-0053-aaaaaaaaaaaa"}, strings.NewReader("n\n"), &out, &errOut, true); got != exitCancelled || st.answered() != "" {
		t.Fatalf("answered n: status %d, answered %q, %s", got, st.answered(), errOut.String())
	}
	for _, want := range []string{
		"Task t1209-2201-760bd655 (Build the parser) asks for 26 children.\n",
		"Asked by agent platform's session 83734c95, 12m ago.\n",
		"In its words: Done: the lexer. Left: the parser's cases, one child each.\n",
		"Where it stands: used 3500000 of its budget of 4000000 weighted tokens (its children's use counted); 10 of 10 children ever made, 0 of 1 on the strongest model.\n",
		"It is given as dispatcher task extend t1209-2201-760bd655 --children 26.\n",
		"Give it? [y/N] ",
		"not given. To say no to it: carman no 1217-0053-aaaaaaaaaaaa 'WHY'",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("carman give lacks %q:\n%s", want, out.String())
		}
	}
	// Away from a terminal, not asked and not given without --yes.
	errOut.Reset()
	if got := asksCmd("give", []string{"1217-0053-aaaaaaaaaaaa"}, strings.NewReader("y\n"), &out, &errOut, false); got != exitNoMatch || st.answered() != "" ||
		!strings.Contains(errOut.String(), "carman give 1217-0053-aaaaaaaaaaaa --yes") {
		t.Fatalf("not at a terminal: status %d, answered %q, %s", got, st.answered(), errOut.String())
	}
	// y: given, by the ask's id.
	out.Reset()
	if got := asksCmd("give", []string{"1217-0053-aaaaaaaaaaaa"}, strings.NewReader("y\n"), &out, &errOut, true); got != exitLeft || st.answered() != "give 1217-0053-aaaaaaaaaaaa" ||
		!strings.Contains(out.String(), "given: task t1209-2201-760bd655 has 26 children") {
		t.Fatalf("answered y: status %d, answered %q:\n%s", got, st.answered(), out.String())
	}
	// By its task's id, with --yes: its latest ask; a budget says it is
	// the whole new budget.
	out.Reset()
	if got := asksCmd("give", []string{"t1217-0001-0badcafe", "--yes"}, nil, &out, &errOut, false); got != exitLeft ||
		st.answered() != "give 1217-0053-aaaaaaaaaaaa | give 1217-0110-bbbbbbbbbbbb" || strings.Contains(out.String(), "Give it?") ||
		!strings.Contains(out.String(), "--budget 9000000 (a budget is its whole new budget).") {
		t.Fatalf("by its task, --yes: status %d, answered %q:\n%s", got, st.answered(), out.String())
	}
	for _, bad := range [][]string{{}, {"--yes"}, {"a", "b"}, {"a", "--all"}} {
		if got := asksCmd("give", bad, nil, &out, &errOut, true); got != exitNoMatch {
			t.Errorf("carman give %v: status %d", bad, got)
		}
	}
}

// TestR2CarmanGiveAndNoRefuse (ADR new-carman-give): an ask answered
// already, one its task has asked again since, and one whose task is
// finished are refused, saying which and giving nothing; a refusal of
// the dispatcher's own (a race) is said in its words, without the request.
func TestR2CarmanGiveAndNoRefuse(t *testing.T) {
	st, _ := newStandInAsks(t, time.Now())
	var out, errOut bytes.Buffer
	for _, c := range []struct{ id, want string }{
		{"1216-2200-cccccccccccc", "refused: ask 1216-2200-cccccccccccc of task t1216-2100-00000001 was answered already: given by owner"},
		{"1216-2300-dddddddddddd", "refused: ask 1216-2300-dddddddddddd is not task t1216-2300-00000002's latest: it asked again since; carman give 1217-0001-eeeeeeeeeeee"},
		{"1216-2350-ffffffffffff", "refused: task t1216-2350-00000003 is done, so nothing waits on its ask 1216-2350-ffffffffffff"},
		{"1299-0000-000000000000", "not found: no message 1299-0000-000000000000"},
	} {
		for _, word := range []string{"give", "no"} {
			errOut.Reset()
			if got := asksCmd(word, []string{c.id, "--yes"}[:map[string]int{"give": 2, "no": 1}[word]], strings.NewReader("y\n"), &out, &errOut, true); got != exitError ||
				!strings.Contains(errOut.String(), c.want) {
				t.Errorf("carman %s %s: status %d, %q", word, c.id, got, errOut.String())
			}
		}
	}
	if st.answered() != "" {
		t.Errorf("a refused ask was answered: %q", st.answered())
	}
	st.mu.Lock()
	st.refuseAs = "invalid: ask 1217-0053-aaaaaaaaaaaa of task t1209-2201-760bd655 was answered already: given by agent/platform at 2026-12-17T01:00:00Z"
	st.mu.Unlock()
	errOut.Reset()
	if got := asksCmd("give", []string{"1217-0053-aaaaaaaaaaaa", "--yes"}, nil, &out, &errOut, false); got != exitError ||
		strings.TrimSpace(errOut.String()) != "carman give: invalid: ask 1217-0053-aaaaaaaaaaaa of task t1209-2201-760bd655 was answered already: given by agent/platform at 2026-12-17T01:00:00Z" {
		t.Errorf("a refusal of the dispatcher's: status %d, %q", got, errOut.String())
	}
}

// TestR2CarmanNoAnswersTheAskingSession (ADR new-carman-give): carman no
// sends WHY, as the owner's answer, and the ask is answered: a later give
// of it is refused. WHY may be left out.
func TestR2CarmanNoAnswersTheAskingSession(t *testing.T) {
	st, _ := newStandInAsks(t, time.Now())
	var out, errOut bytes.Buffer
	if got := asksCmd("no", []string{"1217-0053-aaaaaaaaaaaa", "Not now: collect the ten you have first."}, nil, &out, &errOut, false); got != exitLeft ||
		st.answered() != "no 1217-0053-aaaaaaaaaaaa: Not now: collect the ten you have first." {
		t.Fatalf("carman no: status %d, answered %q, %s", got, st.answered(), errOut.String())
	}
	if !strings.Contains(out.String(), "said no to ask 1217-0053-aaaaaaaaaaaa of task t1209-2201-760bd655: told session/83734c95-1673-4ed2-8846-6f52fb9d7ad6") ||
		!strings.Contains(out.String(), "a give of it is refused from now on") {
		t.Errorf("carman no says %q", out.String())
	}
	errOut.Reset()
	if got := asksCmd("give", []string{"1217-0053-aaaaaaaaaaaa", "--yes"}, nil, &out, &errOut, false); got != exitError || !strings.Contains(errOut.String(), "answered already: refused") {
		t.Errorf("a give after a no: status %d, %q", got, errOut.String())
	}
	if got := asksCmd("no", []string{"t1217-0001-0badcafe"}, nil, &out, &errOut, false); got != exitLeft ||
		!strings.HasSuffix(st.answered(), "no 1217-0110-bbbbbbbbbbbb: ") {
		t.Errorf("carman no with no words, by its task: status %d, answered %q", got, st.answered())
	}
	for _, bad := range [][]string{{}, {"a", "b", "c"}, {"--yes", "a"}, {"a", "--yes"}} {
		if got := asksCmd("no", bad, nil, &out, &errOut, true); got != exitNoMatch {
			t.Errorf("carman no %v: status %d", bad, got)
		}
	}
}
