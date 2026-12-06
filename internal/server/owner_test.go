package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/message"
	"carman/internal/memory"
)

// standInDispatcher answers whoami?session=ID as the dispatcher does: for a
// pod's token, the pod's agent, and who opened the present start of that
// session of the pod's (ADR new-dreamer-records-owners-words).
type standInDispatcher struct {
	pods  map[string]string           // token: agent
	opens map[string]map[string]Start // token: session: start
	asked []string                    // the tokens it was asked with
}

func (d *standInDispatcher) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	d.asked = append(d.asked, token)
	agent, ok := d.pods[token]
	if !ok || r.URL.Path != "/v1/whoami" {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]string{"error": "missing or unknown token"})
		return
	}
	start, ok := d.opens[token][r.URL.Query().Get("session")]
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "no session is known in this pod"})
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"role": "agent", "agent": agent, "pod": "p", "session": start})
}

func ownerTestServer(t *testing.T, d *standInDispatcher) (*httptest.Server, *memory.Store) {
	t.Helper()
	store, err := memory.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := ParseTokens("laptop=" + laptopToken + ",worker=" + workerToken + ",dreamer=" + dreamerToken)
	if err != nil {
		t.Fatal(err)
	}
	s := New(store, tokens, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if d != nil {
		disp := httptest.NewServer(d)
		t.Cleanup(disp.Close)
		s.Starts = Dispatcher{URL: disp.URL}
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv, store
}

// callAs is call with the headers a pod's cmem sends with a note that cites a person.
func callAs(t *testing.T, srv *httptest.Server, token, identity, session, method, path string, in, out any) (int, string) {
	t.Helper()
	encoded, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(method, srv.URL+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if identity != "" {
		req.Header.Set(IdentityHeader, identity)
	}
	if session != "" {
		req.Header.Set(SessionHeader, session)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(body, out); err != nil {
			t.Fatalf("%s %s: decode: %v", method, path, err)
		}
	}
	return resp.StatusCode, string(body)
}

// TestM3_TheDreamerCitesTheOwnerOnlyInAConversationHeOpened: the
// consolidation role records the owner's words, citing him, in a
// conversation of its own that the dispatcher records the owner as having
// opened again, running in the asking pod; with his words quoted and the
// conversation named in the evidence. In a scheduled run, a run for a
// message, a conversation that is not running, without the pod's token,
// from another agent's pod or where memory cannot ask, it is refused.
// Its only notes are such notes, and its only flags the pointers they leave.
func TestM3_TheDreamerCitesTheOwnerOnlyInAConversationHeOpened(t *testing.T) {
	at := time.Date(2026, 12, 5, 22, 47, 0, 0, time.UTC)
	d := &standInDispatcher{
		pods: map[string]string{"resume-pod": "dreamer", "nightly-pod": "dreamer", "desk-pod": "desk"},
		opens: map[string]map[string]Start{
			"resume-pod": {
				"c0004b7b": {Session: "c0004b7b", Agent: "dreamer", Name: "resumed", Running: true, By: "owner", How: "scripts/deploy.sh agent resume, in a pod of its own", At: at,
					Words: "the owner, scripts/deploy.sh agent resume, in a pod of its own, from host owners-laptop (as said), 2026-12-05 22:47 UTC"},
				"ended": {Session: "ended", Agent: "dreamer", Running: false, By: "owner", Words: "the owner"},
			},
			"nightly-pod": {
				"nightly": {Session: "nightly", Agent: "dreamer", Running: true, By: "dispatcher", Words: "the dispatcher, for task dreamer@2026-12-05T10:17:00Z, a job started for it"},
				"for-msg": {Session: "for-msg", Agent: "dreamer", Running: true, By: "dispatcher", Words: "the dispatcher, for task message/1205-0101-aaaa"},
				"by-hand": {Session: "by-hand", Agent: "dreamer", Running: true, Words: "nobody said"},
			},
			"desk-pod": {"desk-s": {Session: "desk-s", Agent: "desk", Running: true, By: "owner", Words: "the owner"}},
		},
	}
	srv, store := ownerTestServer(t, d)
	old := mustNote(t, srv, workerToken, NoteRequest{Kind: memory.KindFact, Text: "The proxy switches model accounts by itself; it was turned off on 2026-11-28.", Evidence: "Saw it off."})

	word := NoteRequest{Kind: memory.KindFact, Text: "The egress proxy switches model accounts by itself again, after a rework.",
		Human: "alex", Evidence: "\"now it's back on. the accounts are switched automatically now.\"", Replaces: old.ID, SessionID: "c0004b7b"}

	// In the conversation the owner opened again: recorded, as his word.
	var entry memory.Entry
	status, body := callAs(t, srv, dreamerToken, "resume-pod", "", "POST", "/v1/notes", word, &entry)
	if status != http.StatusCreated {
		t.Fatalf("the owner's word in a conversation he opened again: status %d: %s", status, body)
	}
	if entry.Status != memory.StatusActive || entry.CreatedBy != memory.AuthorDreamer || len(entry.Sources) != 2 {
		t.Fatalf("the owner's word as recorded: %+v", entry)
	}
	var human, episode string
	for _, src := range entry.Sources {
		human, episode = human+src.Human, episode+src.EpisodeID
	}
	if human != "alex" || episode == "" {
		t.Errorf("sources: %+v", entry.Sources)
	}
	var ep memory.Episode
	call(t, srv, laptopToken, "GET", "/v1/episodes/"+episode, nil, &ep)
	if ep.SessionID != "c0004b7b" || !strings.Contains(ep.Body, "back on") ||
		!strings.Contains(ep.Body, "conversation c0004b7b, which the owner opened (scripts/deploy.sh agent resume, in a pod of its own, 2026-12-05 22:47 UTC)") ||
		strings.Contains(ep.Body, "owners-laptop") {
		t.Errorf("the evidence does not quote him and name the conversation and when, or names his machine: session %q, %q", ep.SessionID, ep.Body)
	}
	if got, _ := store.Entry(old.ID); got.ValidTo == nil {
		t.Errorf("the entry his word corrects is still current: %+v", got)
	}
	// The pod's token went to the dispatcher and is kept nowhere.
	if len(d.asked) == 0 || d.asked[len(d.asked)-1] != "resume-pod" {
		t.Errorf("the dispatcher was asked with %q", d.asked)
	}
	exported, err := store.Export()
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(exported); strings.Contains(string(raw), "resume-pod") {
		t.Error("the pod's token for the dispatcher is in the library")
	}

	// The pointer a note of his word leaves on an entry it corrects in part,
	// from his conversation; nothing else is flagged by the role.
	long := mustNote(t, srv, workerToken, NoteRequest{Kind: memory.KindProcedure, Text: "A long procedure for recovering the proxy.", Evidence: "Did it."})
	side := word
	side.Replaces, side.Separate, side.Text = "", true, "While switching is on, the recovery protocol's manual step is not needed."
	var sideEntry memory.Entry
	if status, body := callAs(t, srv, dreamerToken, "resume-pod", "", "POST", "/v1/notes", side, &sideEntry); status != http.StatusCreated {
		t.Fatalf("a separate note of his word: %d: %s", status, body)
	}
	point := FlagRequest{Reason: "Amended by " + sideEntry.ID, Relation: memory.RelationAmends, Note: sideEntry.ID}
	if status, body := callAs(t, srv, dreamerToken, "resume-pod", "c0004b7b", "POST", "/v1/entries/"+long.ID+"/flag", point, nil); status != http.StatusCreated {
		t.Errorf("the pointer from his word, in his conversation: %d: %s", status, body)
	}
	if status, _ := callAs(t, srv, dreamerToken, "nightly-pod", "nightly", "POST", "/v1/entries/"+long.ID+"/flag", point, nil); status != http.StatusForbidden {
		t.Errorf("a pointer from a scheduled run: status %d, want 403", status)
	}
	if status, _ := callAs(t, srv, dreamerToken, "resume-pod", "c0004b7b", "POST", "/v1/entries/"+long.ID+"/flag", FlagRequest{Reason: "wrong"}, nil); status != http.StatusForbidden {
		t.Errorf("a plain flag by the consolidation role: status %d, want 403", status)
	}

	// Refused, each for its reason.
	fresh := word
	fresh.Replaces, fresh.Separate = "", true
	for _, c := range []struct {
		what, identity, session, want string
		status                        int
		req                           func(NoteRequest) NoteRequest
	}{
		{"a scheduled run", "nightly-pod", "nightly", "has no owner at it", http.StatusForbidden, nil},
		{"a run for a message", "nightly-pod", "for-msg", "the dispatcher, for task message/", http.StatusForbidden, nil},
		{"a harness started by hand", "nightly-pod", "by-hand", "nobody said", http.StatusForbidden, nil},
		{"his conversation, ended", "resume-pod", "ended", "not running", http.StatusForbidden, nil},
		{"his conversation, named from another pod", "nightly-pod", "c0004b7b", "not known", http.StatusForbidden, nil},
		{"another agent's pod with the dreamer's token", "desk-pod", "desk-s", "not the dreamer's", http.StatusForbidden, nil},
		{"no pod token", "", "c0004b7b", "pod's own token", http.StatusForbidden, nil},
		{"a token the dispatcher does not know", "forged", "c0004b7b", "not known", http.StatusForbidden, nil},
		{"no conversation named", "resume-pod", "", "which conversation", http.StatusBadRequest, nil},
		{"his words not quoted", "resume-pod", "c0004b7b", "quote what the owner said", http.StatusBadRequest,
			func(r NoteRequest) NoteRequest { r.Evidence = ""; return r }},
		{"a note of its own observation", "resume-pod", "c0004b7b", "its one note is the owner's word", http.StatusForbidden,
			func(r NoteRequest) NoteRequest { r.Human = ""; return r }},
	} {
		req := fresh
		req.SessionID = c.session
		if c.req != nil {
			req = c.req(req)
		}
		if status, body := callAs(t, srv, dreamerToken, c.identity, "", "POST", "/v1/notes", req, nil); status != c.status || !strings.Contains(body, c.want) {
			t.Errorf("%s: status %d, %s; want %d and %q", c.what, status, body, c.status, c.want)
		}
	}
	// A worker still cites nobody, whatever it sends.
	if status, _ := callAs(t, srv, workerToken, "resume-pod", "c0004b7b", "POST", "/v1/notes", fresh, nil); status != http.StatusForbidden {
		t.Errorf("a worker citing a human with a pod's token: status %d, want 403", status)
	}

	// A memory service not told where the dispatcher is cites nobody for the role.
	alone, _ := ownerTestServer(t, nil)
	if status, body := callAs(t, alone, dreamerToken, "resume-pod", "c0004b7b", "POST", "/v1/notes", fresh, nil); status != http.StatusForbidden || !strings.Contains(body, "CMEM_DISPATCHER_URL") {
		t.Errorf("no dispatcher to ask: status %d, %s", status, body)
	}
}

// TestTheDispatchersStartReadsAsMemorysStart: what the dispatcher answers
// of a session's start reads the same in memory, field by field.
func TestTheDispatchersStartReadsAsMemorysStart(t *testing.T) {
	at := time.Date(2026, 12, 5, 22, 47, 0, 0, time.UTC)
	sent := message.ThisStart{Session: "c0004b7b", Agent: "dreamer", Name: "resumed", Running: true, By: "owner", How: "a resume", At: at, Words: "the owner, a resume"}
	raw, _ := json.Marshal(sent)
	var read Start
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatal(err)
	}
	if read != (Start{Session: sent.Session, Agent: sent.Agent, Name: sent.Name, Running: sent.Running, By: sent.By, How: sent.How, At: sent.At, Words: sent.Words}) {
		t.Errorf("the dispatcher's %s reads in memory as %+v", raw, read)
	}
	var fields map[string]any
	json.Unmarshal(raw, &fields)
	if len(fields) != 8 {
		t.Errorf("the dispatcher says %d fields of a start, memory reads 8: %s", len(fields), raw)
	}
}
