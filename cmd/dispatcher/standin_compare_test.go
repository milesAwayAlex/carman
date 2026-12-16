package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// M8, ADR 0148 and ADR new-parity-check-models: the comparison of the
// stand-in with the API asks the model it is told, and names none of its
// own. A name written here was refused by the meter for trials once the
// installation's list moved on (gpt-5.6-luna, 2026-12-16); the check
// takes the first model of the harness's provider the meter allows.
func TestM8_TheComparisonAsksOnlyAModelItIsTold(t *testing.T) {
	for _, harness := range []string{"claude", "codex"} {
		flags := map[string][]string{"api": {"http://127.0.0.1:9"}, "stand-in": {"http://127.0.0.1:9"}, "harness": {harness}}
		err := standInCompare(context.Background(), flags)
		if err == nil || !strings.Contains(err.Error(), "--model M") || !strings.Contains(err.Error(), "allowance") {
			t.Fatalf("%s: a comparison with no model said %v, not that it needs one the door allows", harness, err)
		}
	}
}

// M8, ADR 0148 (A4): the plan's backend sends a turn's stream with no
// Content-Type, which the meter reads as a stream by its first bytes; the
// comparison reads it so too, and sets it beside the stand-in's stream.
func TestM8_TheComparisonTellsAStreamWithNoContentType(t *testing.T) {
	stream := []byte("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\n")
	bare := &http.Response{StatusCode: 200, Header: http.Header{}}
	if !streamed(bare, stream) || streamed(bare, []byte(`{"id":"r"}`)) {
		t.Fatal("an answer with no Content-Type was not told by its first bytes")
	}
	said := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}}
	if streamed(said, stream) {
		t.Error("an answer whose Content-Type says JSON was taken for a stream")
	}
	if s := shapeOf(bare, stream); len(s.events) != 1 || s.events[0] != "response.created" {
		t.Errorf("the stream with no Content-Type has the shape %+v", s)
	}
}
