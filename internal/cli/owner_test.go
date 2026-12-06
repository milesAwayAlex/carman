package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"carman/internal/memory"
	"carman/internal/server"
)

// fakeStarts is the dispatcher's word on who opened a conversation: the
// owner opened "c0004b7b" in the pod whose token is "pod-token".
type fakeStarts struct {
	mu    sync.Mutex
	asked []string // identity/session
}

func (f *fakeStarts) StartOf(_ context.Context, identity, session string) (server.Start, error) {
	f.mu.Lock()
	f.asked = append(f.asked, identity+"/"+session)
	f.mu.Unlock()
	if identity != "pod-token" || session != "c0004b7b" {
		return server.Start{}, errors.New("no session is known in this pod")
	}
	return server.Start{Session: session, Agent: "dreamer", Running: true, By: "owner", Words: "the owner, scripts/deploy.sh agent resume"}, nil
}

// TestM3_TheDreamersNoteCarriesItsPodsTokenAndConversation: `cmem note
// --human` typed in the dreamer's pod sends the pod's own token for the
// dispatcher and the conversation it is typed in, through the relay and
// when run on the machine itself, and the pointer an --amends note leaves
// is sent the same way; no other command carries the token, and a caller
// cannot hand the service one as a setting (ADR
// new-dreamer-records-owners-words).
func TestM3_TheDreamersNoteCarriesItsPodsTokenAndConversation(t *testing.T) {
	store, err := memory.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tokens, _ := server.ParseTokens("laptop=l,worker=w,dreamer=d")
	api := server.New(store, tokens, slog.New(slog.NewTextHandler(io.Discard, nil)))
	starts := &fakeStarts{}
	api.Starts = starts
	var mu sync.Mutex
	var carried []string // the paths a request carried the pod's token to
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(server.IdentityHeader) != "" {
			mu.Lock()
			carried = append(carried, r.URL.Path)
			mu.Unlock()
		}
		ServiceHandler(api.Handler()).ServeHTTP(w, r)
	}))
	defer srv.Close()
	identity := filepath.Join(t.TempDir(), "token")
	os.WriteFile(identity, []byte("pod-token\n"), 0o600)
	pod := map[string]string{"CMEM_URL": srv.URL, "CMEM_TOKEN": "d", "AGENT_NAME": "dreamer", "DISPATCHER_IDENTITY": identity, "CLAUDE_CODE_SESSION_ID": "c0004b7b"}
	worker := shell{t, map[string]string{"CMEM_URL": srv.URL, "CMEM_TOKEN": "w"}}
	long := worker.ok("", "note", "--json", "--kind", "procedure", "--global", "--evidence", "Did it.", strings.Repeat("A step of the recovery protocol. ", 40))
	var longEntry memory.Entry
	if err := json.Unmarshal([]byte(long), &longEntry); err != nil || longEntry.ID == "" {
		t.Fatalf("the long entry: %v: %s", err, long)
	}
	longID := longEntry.ID

	for _, local := range []bool{false, true} {
		env := map[string]string{}
		for k, v := range pod {
			env[k] = v
		}
		if local {
			env["CMEM_LOCAL"] = "1"
		}
		dreamer := shell{t, env}
		carried, starts.asked = nil, nil
		out := dreamer.ok("", "note", "--kind", "fact", "--global", "--human", "alex", "--evidence", "\"it's back on\"",
			"--amends", longID, "While switching is on, the manual step is not needed (local "+map[bool]string{false: "no", true: "yes"}[local]+").")
		expectContains(t, out, "Remembered", "told by alex", "marked as corrected in part")
		if len(starts.asked) != 2 || starts.asked[0] != "pod-token/c0004b7b" || starts.asked[1] != "pod-token/c0004b7b" {
			t.Errorf("local %v: the dispatcher was asked %q, want the note and its pointer, as the pod, for its conversation", local, starts.asked)
		}
		// Other commands, and a note of what it saw, carry no token.
		carried = nil
		dreamer.ok("", "recall", "switching")
		if _, _, code := dreamer.run("", "note", "--kind", "fact", "--global", "--evidence", "saw it", "A thing it saw."); code == 0 {
			t.Errorf("local %v: the dreamer noting its own observation was not refused", local)
		}
		if len(carried) != 0 {
			t.Errorf("local %v: the pod's token went with %q", local, carried)
		}
	}

	// Another agent's pod, on the laptop's role, cites a person without
	// sending its token: memory does not use it there.
	for _, local := range []string{"", "1"} {
		carried = nil
		laptopPod := shell{t, map[string]string{"CMEM_URL": srv.URL, "CMEM_TOKEN": "l", "AGENT_NAME": "platform", "DISPATCHER_IDENTITY": identity, "CMEM_LOCAL": local}}
		laptopPod.ok("", "note", "--kind", "fact", "--global", "--human", "alex", "--separate", "A thing he said in a platform session "+local+".")
		if len(carried) != 0 {
			t.Errorf("local %q: a laptop-role pod's note sent its token for the dispatcher with %q", local, carried)
		}
	}

	// A setting cannot stand in for the header: a caller with no pod token
	// that names one as a setting is refused.
	forged := shell{t, map[string]string{"CMEM_URL": srv.URL, "CMEM_TOKEN": "d", "DISPATCHER_IDENTITY": "/nonexistent", "CMEM_SESSION_ID": "c0004b7b", relayedIdentity: "pod-token"}}
	if _, stderr, code := forged.run("", "note", "--kind", "fact", "--global", "--human", "alex", "--evidence", "x", "A forged word."); code == 0 || !strings.Contains(stderr, "pod's own token") {
		t.Errorf("a token handed over as a setting: exit %d, %q", code, stderr)
	}
}
