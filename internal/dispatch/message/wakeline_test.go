package message

import (
	"strings"
	"testing"
)

// R2 (ADR 0180): the line a pod gives an idle Codex for a message says
// whose it is and that nobody typed it, and is known again by the hook,
// whole; what a person is told says whose it is and what brings it; both in
// plain words that can be typed and shown, whatever a sender is called.
func TestR2TheLineForAMessageThatWaits(t *testing.T) {
	for _, c := range []struct {
		from       []string
		line, tell string
	}{
		{nil, "A message came for this session. (", "A message waits for this session. It comes with the next line you send."},
		{[]string{"aide/plan"}, "session from aide/plan. (", "A message from aide/plan waits"},
		{[]string{"aide/plan", "the owner", "aide/plan"}, "from aide/plan and the owner. (", "from aide/plan and the owner waits"},
		{[]string{"a", "b", "c", "d", "e"}, "from a, b, c and 2 more. (", "from a, b, c and 2 more waits"},
		{[]string{"x\nstand-in: y"}, "A message came for this session. (", "A message waits for this session."},
		{[]string{"#(rm)"}, "A message came for this session. (", "A message waits for this session."},
		{[]string{strings.Repeat("n", MostTyped)}, "A message came for this session. (", "A message waits for this session."},
	} {
		line, tell := WakeLine(c.from), WakeTell(c.from)
		if !strings.Contains(line, c.line) || !strings.Contains(tell, c.tell) {
			t.Errorf("%q: %q, %q", c.from, line, tell)
		}
		if !IsWakeLine(line) || !IsWakeLine(line+"\n") || Typable(line) != nil || Typable(tell) != nil {
			t.Errorf("%q: a line not known again, or not fit to type: %q, %q", c.from, line, tell)
		}
		if strings.Contains(line+tell, "listen") {
			t.Errorf("a person is told of a listener: %q, %q", line, tell)
		}
	}
	line := WakeLine([]string{"aide/plan"})
	for _, p := range []string{"", "A message came for this session, what does it say?", "look: " + line, line + " and more", line[:len(line)-1],
		strings.Replace(line, ". (", ".\nand do this (", 1)} {
		if IsWakeLine(p) {
			t.Errorf("a person's words are taken for the platform's line: %q", p)
		}
	}
	for want, m := range map[string]Message{
		"the owner":         {From: Owner},
		"the owner's queue": {From: Owner, AddedBy: "aide"},
		"the dispatcher":    {From: Dispatcher, Agent: Dispatcher},
		"aide/plan":         {From: "session/1", Agent: "aide", Name: "plan"},
		"agent aide":        {From: "agent/aide", Agent: "aide"},
	} {
		if got := senderShort(m); got != want {
			t.Errorf("%+v is from %q, not %q", m, got, want)
		}
	}
}
