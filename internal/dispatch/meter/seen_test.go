package meter

import (
	"fmt"
	"testing"
	"time"
)

// What a record says by session, for the session lifecycle's records (ADR
// new-session-lifecycle): the main conversation's last request and its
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
