package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/meter"
	"carman/internal/dispatch/notice"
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
	// A meter that hears another go on asks past what it has heard: it is
	// told what was said before another table as well as after it, once
	// (ADR 0178).
	seq := kept.Seq
	emit("m", meter.TypeBindingWould, meter.Would{Kind: "placed", Meter: "first", Session: "between", To: "b", At: now})
	emit("m", meter.TypeBindingTable, meter.BindingTable{At: now, Meter: "next"})
	emit("m", meter.TypeBindingWould, meter.Would{Kind: "placed", Meter: "first", Session: "after", To: "b", At: now})
	for range 2 {
		kept = KeptBindings{}
		code, body = call("m", "GET", fmt.Sprintf("/v1/meter/bindings?after=%d", seq), nil)
		if code != 200 || json.Unmarshal([]byte(body), &kept) != nil {
			t.Fatalf("past event %d: %d %s", seq, code, body)
		}
		if seq != 0 && kept.Table != nil && (len(kept.Since) != 2 || kept.Since[0].Session != "between" || kept.Table.Meter != "next") {
			t.Errorf("past event %d: %s", seq, body)
		}
		if kept.Seq < seq {
			t.Errorf("heard up to %d, then %d", seq, kept.Seq)
		}
		seq = kept.Seq
	}
	if kept.Table != nil || len(kept.Since) != 0 {
		t.Errorf("the same is told twice: %s", body)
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

// TestR10WhereBindingsDecide: a meter whose bindings decide says so; the
// dispatcher gives it the sessions at work by the records of use, for the
// moment bindings begin to decide; what it did is kept apart from what a
// shadow would have done and given back in the log's order; and holding
// the account that is held already is then taken, since it brings the
// sessions bound elsewhere to it.
func TestR10WhereBindingsDecide(t *testing.T) {
	store := &bindingStore{}
	now := time.Now()
	s := &Server{Store: store, Tokens: map[string]Role{"o": RoleOwner, "m": RoleMeter}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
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
	emit := func(typ string, v any) {
		data, _ := json.Marshal(v)
		if code, body := call("m", "POST", "/v1/events", EmitRequest{Type: typ, Subject: "s", Data: data}); code != 200 {
			t.Fatalf("%s: %d %s", typ, code, body)
		}
	}
	emit(meter.TypeModelUsage, meter.Record{Agent: "desk", Model: "claude-fable-5-2", Sessions: []string{"at-work", "also"}, To: now.Add(-10 * time.Minute), Tokens: map[string]int64{"cache_read_input_tokens": 90000}})
	emit(meter.TypeModelUsage, meter.Record{Agent: "desk", Model: "claude-haiku-5-5", Sessions: []string{"at-work"}, To: now.Add(-2 * time.Minute), Tokens: map[string]int64{"input_tokens": 300}})
	emit(meter.TypeModelUsage, meter.Record{Agent: "desk", Sessions: []string{"long-silent"}, To: now.Add(-3 * time.Hour)})
	emit(meter.TypeBindingTable, meter.BindingTable{At: now, Live: true})
	emit(meter.TypeBinding, meter.Would{Kind: "placed", Live: true, Session: "new", To: "a", At: now})
	emit(meter.TypeBindingWould, meter.Would{Kind: "placed", Session: "shadowed", To: "b", At: now})
	emit(meter.TypeBinding, meter.Would{Kind: "rested", Live: true, From: "a", Limit: "five_hour", Until: now.Add(time.Hour).Unix(), At: now})
	var kept KeptBindings
	code, body := call("m", "GET", "/v1/meter/bindings", nil)
	if code != 200 || json.Unmarshal([]byte(body), &kept) != nil || kept.Table == nil || !kept.Table.Live {
		t.Fatalf("%d %s", code, body)
	}
	if len(kept.Active) != 2 || now.Sub(kept.Active["at-work"].Last) > 3*time.Minute || kept.Active["also"].Last.IsZero() || kept.Active["at-work"].Agent != "desk" || kept.Active["at-work"].Model != "claude-fable-5-2" {
		t.Errorf("the sessions at work: %v", kept.Active)
	}
	if len(kept.Since) != 3 || kept.Since[0].Session != "new" || kept.Since[1].Session != "shadowed" || kept.Since[2].Kind != "rested" {
		t.Errorf("what was told since, in the log's order: %+v", kept.Since)
	}
	// A hold of the account held already: refused where bindings do not
	// decide, taken where they do.
	hold := AccountRequest{Account: "one", Why: "everybody on it", Now: true}
	call("m", "GET", "/v1/meter/accounts?have=one,two&holding=one", nil)
	if code, body := call("o", "POST", "/v1/model/account", hold); code != 200 {
		t.Fatalf("the first hold: %d %s", code, body)
	}
	if code, body := call("o", "POST", "/v1/model/account", hold); code != 400 || !strings.Contains(body, "already") {
		t.Errorf("held already, no bindings: %d %s", code, body)
	}
	call("m", "GET", "/v1/meter/accounts?have=one,two&holding=one&binding=live", nil)
	if code, body := call("o", "POST", "/v1/model/account", hold); code != 200 {
		t.Errorf("held already, bindings deciding: %d %s", code, body)
	}
	var held AccountHeld
	if _, body := call("o", "GET", "/v1/model/account", nil); json.Unmarshal([]byte(body), &held) != nil || held.Binding != "live" {
		t.Errorf("how the meter binds: %s", body)
	}
	// Where a new session is placed, as the meter says while its bindings
	// decide: what the queue and the admission rule judge.
	if account, ok := s.Placing(); ok {
		t.Errorf("placing, the meter having said none: %s", account)
	}
	call("m", "GET", "/v1/meter/accounts?have=one,two&holding=one&binding=live&placing=two", nil)
	if account, ok := s.Placing(); !ok || account != "two" {
		t.Errorf("placing: %q, %v", account, ok)
	}
	// And the models whose session goes elsewhere: one's own limit is
	// spent on the account the others are placed on.
	call("m", "GET", "/v1/meter/accounts?have=one,two&holding=one&binding=live&placing=two&placing_of=strong%3Done&placing_of=odd&placing_of=%3Dtwo", nil)
	if account, ok := s.PlacingOf("strong"); !ok || account != "one" {
		t.Errorf("placing a session of strong: %q, %v", account, ok)
	}
	if account, ok := s.PlacingOf("plain"); !ok || account != "two" {
		t.Errorf("placing a session of plain: %q, %v", account, ok)
	}
	if of := s.PlacingElsewhere(); len(of) != 1 || of["strong"] != "one" {
		t.Errorf("the models placed elsewhere: %v", of)
	}
	call("m", "GET", "/v1/meter/accounts?have=one,two&holding=one&binding=live&placing=two", nil)
	if account, _ := s.PlacingOf("strong"); account != "two" {
		t.Errorf("said no more, strong is still placed on %s", account)
	}
	// Nothing said (the meter has not taken up what was kept): the account held is judged.
	call("m", "GET", "/v1/meter/accounts?have=one,two&holding=one&binding=live&placing=", nil)
	if account, ok := s.Placing(); ok {
		t.Errorf("placing, the meter saying none yet: %s", account)
	}
	call("m", "GET", "/v1/meter/accounts?have=one,two&holding=one&binding=shadow&placing=two&placing_of=strong%3Done", nil)
	if _, ok := s.Placing(); ok {
		t.Error("a shadow's placing is taken for where work goes out")
	}
	if of := s.PlacingElsewhere(); of != nil {
		t.Errorf("a shadow's placing by model is taken for where work goes out: %v", of)
	}
}

// TestR10TheOwnerIsToldWhatARestIs: an account the API refused, and one
// it answers past its limit on extra usage, are told apart in the line
// the owner gets.
func TestR10TheOwnerIsToldWhatARestIs(t *testing.T) {
	until := time.Date(2026, 12, 3, 19, 0, 0, 0, time.UTC).Unix()
	refused := notice.RestLine(meter.Would{Kind: "rested", Live: true, From: "a", Limit: "five_hour", Until: until})
	if !strings.Contains(refused, "account a was refused by the API for five_hour") || strings.Contains(refused, "extra usage") {
		t.Errorf("refused: %s", refused)
	}
	over := notice.RestLine(meter.Would{Kind: "rested", Live: true, From: "a", Limit: "own/claude-fable-5-2", Until: until, Over: true, Extra: "avoid"})
	if !strings.Contains(over, "account a is past its limit for claude-fable-5-2 and the API answers it on extra usage, which is paid for apart from the plan") ||
		!strings.Contains(over, "until 2026-12-03 19:00 UTC") || strings.Contains(over, "was refused by the API") ||
		!strings.Contains(over, "No new session is placed on it: when every other account is refused, new work waits (extraUsage: avoid)") {
		t.Errorf("past its limit: %s", over)
	}
	compact := notice.RestLine(meter.Would{Kind: "rested", Live: true, From: "a", Limit: "five_hour", Until: until, Over: true, Extra: "compact, over 200k tokens, within 12 requests or 10m0s"})
	for _, want := range []string{"is asked to compact first, which those usage credits pay for", "one whose turn in flight ends within the bound", "a longer turn moves as it is",
		"(extraUsage: compact, over 200k tokens, within 12 requests or 10m0s)"} {
		if !strings.Contains(compact, want) {
			t.Errorf("past its limit, to be compacted: %q is not in: %s", want, compact)
		}
	}
	// At its line, not refused: the meter's own words, and a session
	// kept there to be compacted is asked in the words for the line.
	full := notice.RestLine(meter.Would{Kind: "full", Live: true, From: "a", Limit: "seven_day", Until: until, Line: true, Why: "a reading shows account a's week at 98%, its line 98%: ..."})
	if !strings.Contains(full, "account a is at its line, short of its limit: a reading shows account a's week at 98%") || strings.Contains(full, "refused by the API") || strings.Contains(full, "extra usage") {
		t.Errorf("at its line: %s", full)
	}
	if compactReason(meter.Would{Kind: "leaving", Line: true}) != message.CompactAtLine || compactReason(meter.Would{Kind: "leaving", Over: true}) != message.CompactAtLimit {
		t.Error("a session kept to be compacted at the line is asked for the limit's reason, or the other way round")
	}
	use := notice.RestLine(meter.Would{Kind: "rested", Live: true, From: "a", Limit: "five_hour", Until: until, Over: true, Extra: "use"})
	if !strings.Contains(use, "on it, on extra usage, when every account rests (extraUsage: use)") || strings.Contains(use, "avoid") {
		t.Errorf("past its limit, extra usage to be used: %s", use)
	}
}
