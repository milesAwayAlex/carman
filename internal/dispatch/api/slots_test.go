package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"carman/internal/dispatch/message"
	"carman/internal/dispatch/slots"
)

// TestR6_BuildSlotsThroughTheAPI: an agent's pod, by its own token, takes
// a slot, waits for one, renews and gives it back; the shared agent
// token, the owner and his machine take none; whoever may write messages
// sees the slots; nobody writes slot.* through the log's door; a
// dispatcher with no slots says so.
func TestR6_BuildSlotsThroughTheAPI(t *testing.T) {
	store := &accountStore{}
	mem := slots.NewMemory()
	s := &Server{
		Store:  store,
		Tokens: map[string]Role{"o": RoleOwner, "a": RoleAgent},
		Verify: func(_ context.Context, tok string) (message.Caller, error) {
			switch tok {
			case "lead.pod.token":
				return message.Caller{Agent: "lead", Pod: "lifecycle-start-1", Session: "s-1"}, nil
			case "desk.pod.token":
				return message.Caller{Agent: "desk", Pod: "agent-desk-0"}, nil
			}
			return message.Caller{}, errors.New("no")
		},
		Slots: &slots.Service{Store: mem, Config: slots.Config{Slots: 1}},
		Log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	call := func(token, method, path, body string) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	answer := func(body string) slots.Answer {
		var a slots.Answer
		if err := json.Unmarshal([]byte(body), &a); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		return a
	}
	code, body := call("lead.pod.token", "POST", "/v1/slots", `{"what":"pnpm run build","node":"n1"}`)
	held := answer(body)
	if code != 200 || held.State != slots.Held || held.Slots != 1 {
		t.Fatalf("the lead's pod: %d %s", code, body)
	}
	code, body = call("desk.pod.token", "POST", "/v1/slots", `{"what":"tsc","node":"n1","session":"from-the-shell"}`)
	waiting := answer(body)
	if code != 200 || waiting.State != slots.Waiting || len(waiting.Holding) != 1 || waiting.Holding[0].Session != "s-1" {
		t.Fatalf("the desk's pod: %d %s", code, body)
	}
	for _, tok := range []string{"a", "o"} {
		if code, body := call(tok, "POST", "/v1/slots", `{"what":"tsc"}`); code != http.StatusForbidden {
			t.Fatalf("%s took a slot: %d %s", tok, code, body)
		}
	}
	if code, body := call("desk.pod.token", "POST", "/v1/slots/"+held.ID+"/give", `{}`); code != http.StatusForbidden {
		t.Fatalf("another pod gave the lead's slot: %d %s", code, body)
	}
	if code, body := call("lead.pod.token", "POST", "/v1/slots/"+held.ID+"/give", `{"exit":0}`); code != 200 {
		t.Fatalf("give: %d %s", code, body)
	}
	if code, body := call("desk.pod.token", "POST", "/v1/slots", `{"id":"`+waiting.ID+`"}`); code != 200 || answer(body).State != slots.Held {
		t.Fatalf("the waiter after the give: %d %s", code, body)
	}
	if code, body := call("lead.pod.token", "POST", "/v1/slots", `{"id":"`+held.ID+`"}`); code != http.StatusNotFound {
		t.Fatalf("a lease given back renewed: %d %s", code, body)
	}
	for _, tok := range []string{"o", "a", "lead.pod.token"} {
		code, body := call(tok, "GET", "/v1/slots", "")
		var v slots.View
		if json.Unmarshal([]byte(body), &v); code != 200 || len(v.Leases) != 1 || v.Leases[0].Session != "from-the-shell" || v.Leases[0].Agent != "desk" {
			t.Fatalf("%s reads the slots: %d %s", tok, code, body)
		}
	}
	if code, body := call("lead.pod.token", "POST", "/v1/slots/unslotted", `{"what":"tsc","why":"the dispatcher did not answer","ran_ms":10}`); code != 200 {
		t.Fatalf("unslotted: %d %s", code, body)
	}
	if code, body := call("lead.pod.token", "POST", "/v1/events", `{"type":"slot.taken","data":{}}`); code != http.StatusForbidden {
		t.Fatalf("an agent wrote slot.*: %d %s", code, body)
	}
	var kinds []string
	for _, e := range mem.Events() {
		kinds = append(kinds, e.Type)
	}
	if strings.Join(kinds, " ") != "slot.taken slot.given slot.taken slot.unslotted" {
		t.Fatalf("recorded: %v", kinds)
	}
	// (the desk's pod holds the slot from here on)
	// A waiter stopped keeps its place; the summary is read by those who
	// read the slots; only the owner sets the mode, read at the next ask.
	code, body = call("lead.pod.token", "POST", "/v1/slots", `{"what":"go test ./...","node":"n1"}`)
	kept := answer(body)
	if code, body := call("lead.pod.token", "POST", "/v1/slots/"+kept.ID+"/give", `{"keep":true}`); code != 200 {
		t.Fatalf("give, keeping the place: %d %s", code, body)
	}
	if code, body := call("lead.pod.token", "POST", "/v1/slots", `{"what":"go test ./...","node":"n1"}`); code != 200 || answer(body).ID != kept.ID || !answer(body).Resumed {
		t.Fatalf("its place, asked again: %d %s", code, body)
	}
	for _, tok := range []string{"o", "lead.pod.token"} {
		if code, body := call(tok, "GET", "/v1/slots/summary?days=3", ""); code != 200 || !strings.Contains(body, `"runs":1`) {
			t.Fatalf("%s reads the summary: %d %s", tok, code, body)
		}
	}
	for _, tok := range []string{"a", "lead.pod.token"} {
		if code, body := call(tok, "POST", "/v1/slots/mode", `{"mode":"off"}`); code != http.StatusForbidden {
			t.Fatalf("%s set the mode: %d %s", tok, code, body)
		}
	}
	if code, body := call("o", "POST", "/v1/slots/mode", `{"mode":"sometimes"}`); code != http.StatusBadRequest {
		t.Fatalf("a mode that is none: %d %s", code, body)
	}
	if code, body := call("o", "POST", "/v1/slots/mode", `{"mode":"off"}`); code != 200 || !strings.Contains(body, `"mode":"off"`) || !strings.Contains(body, `"mode_set":true`) {
		t.Fatalf("the owner sets the mode: %d %s", code, body)
	}
	if code, body := call("desk.pod.token", "POST", "/v1/slots", `{"what":"tsc"}`); code != http.StatusNotFound || !strings.Contains(body, "off") {
		t.Fatalf("an ask with the slots off: %d %s", code, body)
	}
	s.Slots = nil
	if code, body := call("lead.pod.token", "POST", "/v1/slots", `{"what":"tsc"}`); code != http.StatusNotFound {
		t.Fatalf("no slots kept: %d %s", code, body)
	}
}
