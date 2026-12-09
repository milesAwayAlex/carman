package main

import (
	"strings"
	"testing"

	"carman/internal/dispatch/message"
)

// TestR2PeersNamedAddress: a session's line starts with the address by
// name that reaches it, and keeps its id, shortened; one with no such name
// starts with the short id; what the caller may not write to says so; a
// session of a task says its tier and task (ADR 0118).
func TestR2PeersNamedAddress(t *testing.T) {
	for _, c := range []struct {
		p    message.Peer
		me   string
		want []string
	}{
		{message.Peer{Address: "session/836e501a-1111-2222", Kind: "session", Agent: "host", Name: "carman", Named: "host/carman", State: "busy", Where: "interactive on the owner's machine"},
			"836e501a-1111-2222", []string{"host/carman ", "session/836e501a: busy, interactive on the owner's machine", "(you)"}},
		{message.Peer{Address: "session/95a4d403-1111", Kind: "session", Agent: "builder", State: "not running (kept)", Where: "last in pod-1"},
			"", []string{"session/95a4d403 ", "builder: not running (kept), last in pod-1"}},
		{message.Peer{Address: "agent/trial", Kind: "agent", Agent: "trial", State: "a message starts", NotWritable: "not writable by you"},
			"", []string{"agent/trial ", "trial: not writable by you"}},
		// A session of a task says its tier and task; one of the owner's
		// conversations says which (ADR 0118).
		{message.Peer{Address: "session/7777aaaa-0000", Kind: "session", Agent: "news", Name: "t1206-0700-aa", Named: "news/t1206-0700-aa", State: "idle",
			Lifecycle: &message.LifecyclePeer{Task: "t1206-0700-aa", TaskState: "open", Tier: "hot"}},
			"", []string{"news/t1206-0700-aa ", "idle; tier hot, task t1206-0700-aa open"}},
		{message.Peer{Address: "session/8888bbbb-0000", Kind: "session", Agent: "aide", Name: "plan", Named: "aide/plan", State: "not running",
			Lifecycle: &message.LifecyclePeer{Task: "t1209-0400-bb", TaskState: "open", Tier: "cold", Conversation: "plan"}},
			"", []string{"aide/plan ", "not running; tier cold, the owner's conversation plan (task t1209-0400-bb open)"}},
	} {
		got := peerLine(c.p, c.me)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%q does not say %q", got, w)
			}
		}
	}
}
