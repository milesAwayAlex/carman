package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/meter"
)

// bindingStore is an accountStore that also gives the events of a type
// after a place in the log.
type bindingStore struct{ accountStore }

func (b *bindingStore) EventsOf(_ context.Context, after int64, typ string, limit int) ([]dispatch.Record, error) {
	var out []dispatch.Record
	for _, r := range b.recs {
		if r.Type == typ && r.Seq > after && len(out) < limit {
			out = append(out, r)
		}
	}
	return out, nil
}

// TestR10AMeterTakesUpTheBindingsTheLogKeeps: the meter records the
// bindings' shadow in the dispatcher's log as the meter, and a meter that
// starts is given the table as last kept and what was told after it, in
// order; an agent is given neither, and may record none of it.
func TestR10AMeterTakesUpTheBindingsTheLogKeeps(t *testing.T) {
	store := &bindingStore{}
	s := &Server{Store: store, Tokens: map[string]Role{"o": RoleOwner, "a": RoleAgent, "m": RoleMeter}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	call := func(token, method, path string, body any) (int, string) {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(string(b)))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(out)
	}
	now := time.Now()
	emit := func(token, typ string, v any) int {
		data, _ := json.Marshal(v)
		code, _ := call(token, "POST", "/v1/events", EmitRequest{Type: typ, Subject: "s", Data: data})
		return code
	}
	// Before any table: what was told says it, less well.
	if code := emit("m", meter.TypeBindingWould, meter.Would{Kind: "placed", Session: "early", To: "a", At: now}); code != 200 {
		t.Fatalf("the meter records what it would do: %d", code)
	}
	var kept KeptBindings
	code, body := call("m", "GET", "/v1/meter/bindings", nil)
	if code != 200 || json.Unmarshal([]byte(body), &kept) != nil || kept.Table != nil || len(kept.Since) != 1 || kept.Since[0].Session != "early" {
		t.Fatalf("before a table: %d %s", code, body)
	}
	emit("m", meter.TypeBindingTable, meter.BindingTable{At: now, Bindings: []meter.Bound{{Session: "early", Account: "a", Last: now}},
		Rests: map[string]map[string]int64{"a": {"five_hour": now.Add(time.Hour).Unix()}}})
	emit("m", meter.TypeBindingWould, meter.Would{Kind: "moved", Session: "early", From: "a", To: "b", Limit: "five_hour", Until: now.Add(time.Hour).Unix(), At: now})
	emit("m", meter.TypeBindingWould, meter.Would{Kind: "placed", Session: "late", To: "b", At: now})
	emit("m", meter.TypeBindingTally, map[string]any{"rows": []meter.BoundTally{{Would: "a", Actual: "b", Requests: 1}}})
	kept = KeptBindings{}
	code, body = call("m", "GET", "/v1/meter/bindings", nil)
	if code != 200 || json.Unmarshal([]byte(body), &kept) != nil || kept.Table == nil || len(kept.Table.Bindings) != 1 || kept.Table.Rests["a"]["five_hour"] == 0 ||
		len(kept.Since) != 2 || kept.Since[0].Kind != "moved" || kept.Since[1].Session != "late" {
		t.Fatalf("the table and what was told since: %d %s", code, body)
	}
	if code, _ := call("o", "GET", "/v1/meter/bindings", nil); code != 200 {
		t.Errorf("the owner: %d", code)
	}
	if code, _ := call("a", "GET", "/v1/meter/bindings", nil); code != 403 {
		t.Errorf("an agent is given the bindings: %d", code)
	}
	if code := emit("a", meter.TypeBindingWould, meter.Would{Kind: "placed", Session: "x", To: "a"}); code != 403 {
		t.Errorf("an agent records a binding: %d", code)
	}
}
