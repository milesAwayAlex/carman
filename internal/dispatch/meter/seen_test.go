package meter

import (
	"fmt"
	"testing"
	"time"
)

// What a record says by session, for the session lifecycle's records (ADR
// 0099): the main conversation's last request and its
// prompt, every answer's weight, ids of the harness's shape only, at most
// MaxSeen of them.
func TestR10ARecordSaysWhatItSawOfEachSession(t *testing.T) {
	const id = "0f8fad5b-d9cb-469f-a165-70867728950e"
	t0 := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	r := &Record{To: t0}
	r.see(id, map[string]int64{"input_tokens": 10, "cache_read_input_tokens": 200000, "output_tokens": 100}, true)
	r.To = t0.Add(time.Minute)
	r.see(id, map[string]int64{"input_tokens": 3000, "output_tokens": 50}, false)
	s := r.Seen[id]
	if s == nil || !s.Last.Equal(t0) || s.Prompt != 200010 || s.Weighted != 10+20000+500+3000+250 {
		t.Fatalf("seen: %+v", s)
	}
	r.see("s-1", map[string]int64{"input_tokens": 1}, true)
	r.see("../../x", map[string]int64{"input_tokens": 1}, true)
	for i := range MaxSeen + 3 {
		r.see(fmt.Sprintf("00000000-0000-4000-8000-%012d", i), map[string]int64{"input_tokens": 1}, true)
	}
	if len(r.Seen) != MaxSeen || r.SeenOver != 4 {
		t.Fatalf("seen %d, over %d", len(r.Seen), r.SeenOver)
	}
}

// TestR10M8RecordSaysEachConversationOfASession (ADR 0148, decision 8): an
// answer whose request named a conversation other than the session's own
// id (Codex's Session-Id) is said by conversation, its last time and
// prompt, for the session's record to tell its main one; its weight is
// the session's whatever the conversation; at most MaxConversations, the
// one that answered longest ago put out for a new one and counted over; one naming the session's own id, or none, is not.
func TestR10M8RecordSaysEachConversationOfASession(t *testing.T) {
	const id = "0f8fad5b-d9cb-469f-a165-70867728950e"
	const conv = "019b0000-0000-7000-8000-00000000000a"
	t0 := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	r := &Record{To: t0}
	turn := map[string]int64{"input_tokens": 100, "cache_read_input_tokens": 9000, "output_tokens": 10}
	r.see(id, turn, conv == id)
	r.seeIn(id, conv, turn)
	r.To = t0.Add(time.Minute)
	r.see(id, map[string]int64{"input_tokens": 5}, false)
	r.seeIn(id, "sub-agent-thread", map[string]int64{"input_tokens": 5})
	r.seeIn(id, id, map[string]int64{"input_tokens": 1})
	r.seeIn(id, "", map[string]int64{"input_tokens": 1})
	s := r.Seen[id]
	if s == nil || !s.Last.IsZero() || s.Weighted != 100+900+50+5 || len(s.Conversations) != 2 {
		t.Fatalf("seen: %+v", s)
	}
	if c := s.Conversations[conv]; c == nil || !c.Last.Equal(t0) || c.Prompt != 9100 {
		t.Fatalf("the conversation: %+v", c)
	}
	if c := s.Conversations["sub-agent-thread"]; c == nil || !c.Last.Equal(t0.Add(time.Minute)) || c.Prompt != 5 {
		t.Fatalf("the subagent's: %+v", c)
	}
	for i := range MaxConversations + 2 {
		r.seeIn(id, fmt.Sprintf("thread-%d", i), map[string]int64{"input_tokens": 1})
	}
	if len(s.Conversations) != MaxConversations || s.ConversationsOver != 4 {
		t.Fatalf("conversations %d, over %d", len(s.Conversations), s.ConversationsOver)
	}
	// Past the bound the conversation that answered longest ago is put
	// out, so a main conversation that answers again after starting more
	// subagents than the bound is kept, though it asked first.
	r.To = t0.Add(2 * time.Minute)
	r.seeIn(id, conv, turn)
	for i := range MaxConversations + 3 {
		r.To = t0.Add(3 * time.Minute)
		r.seeIn(id, fmt.Sprintf("fan-%d", i), map[string]int64{"input_tokens": 1})
		if i == MaxConversations-2 {
			r.To = t0.Add(4 * time.Minute)
			r.seeIn(id, conv, turn) // main answers between its subagents
		}
	}
	if c := s.Conversations[conv]; c == nil || !c.Last.Equal(t0.Add(4*time.Minute)) || len(s.Conversations) != MaxConversations {
		t.Fatalf("the main conversation put out by its subagents: %+v %d", c, len(s.Conversations))
	}
	// A session see did not take (not of the harness's shape) says none.
	r.seeIn("s-1", conv, turn)
	if r.Seen["s-1"] != nil {
		t.Fatal("a session not seen")
	}
}
