package meter

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/message"
)

// TestR10KeptCredentialOnlyForItsAgents: a credential kept for named
// agents (ADR 0085) is answered only to
// a request that asks for it by name, from a pod of an agent it is kept
// for, at the host it is for; every other request is refused and told
// why, and no answer or log line of a refusal holds the credential.
func TestR10KeptCredentialOnlyForItsAgents(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "chat-personal"), []byte("Bearer the-owners-own\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "front"), []byte("Basic the-front\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "empty"), nil, 0o600)
	kept, err := ParseKept(`[{"key":"chat-personal","host":"chat.example.com","for":["desk","assistant"]},
		{"key":"front","host":"chat.example.com","header":"Proxy-Authorization","for":["desk"]},
		{"key":"empty","host":"chat.example.com","for":["desk"]},
		{"key":"elsewhere","host":"other.example.com","for":["desk"]}]`)
	if err != nil || kept[0].Header != "Authorization" {
		t.Fatal(kept, err)
	}
	var logged strings.Builder
	pods := map[string]message.Caller{"10.0.0.1": {Agent: "desk", Pod: "desk-0"}, "10.0.0.2": {Agent: "builder", Pod: "builder-0"}}
	k := &Keeper{Kept: kept, Dir: dir, Log: slog.New(slog.NewTextHandler(&logged, nil)),
		Identify: func(_ context.Context, ip string) (message.Caller, bool) { c, ok := pods[ip]; return c, ok },
		Record:   func(context.Context, string, string, string, time.Time, any) error { return nil }}
	ask := func(host, from string, headers map[string]string) (int, http.Header, string) {
		r := httptest.NewRequest(http.MethodPost, "/kept/api/chat.postMessage", nil)
		r.Header.Set("x-egress-host", host)
		for _, line := range strings.Split(from, "\n") { // each a line of its own
			r.Header.Add("X-Forwarded-For", line)
		}
		for h, v := range headers {
			r.Header.Set(h, v)
		}
		w := httptest.NewRecorder()
		k.ServeHTTP(w, r)
		var body struct{ Error struct{ Message string } }
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, w.Header(), body.Error.Message
	}
	placeholder := map[string]string{"Authorization": "Bearer " + AskPrefix + "chat-personal"}
	// A pod of an agent it is kept for, asking by name, at its host.
	if code, h, _ := ask("chat.example.com", "10.0.0.1", placeholder); code != 200 || h.Get("Authorization") != "Bearer the-owners-own" {
		t.Fatalf("its own agent: %d, %q", code, h.Get("Authorization"))
	}
	// The address is the one the proxy appended, not one the request claimed before it.
	if code, _, why := ask("chat.example.com", "10.0.0.1, 10.0.0.2", placeholder); code != 403 || !strings.Contains(why, "not a credential kept for agent builder") {
		t.Errorf("a claimed address before the real one: %d, %q", code, why)
	}
	// And in a line of its own before the proxy's: the last line's last element counts.
	if code, _, why := ask("chat.example.com", "10.0.0.1\n10.0.0.2", placeholder); code != 403 || !strings.Contains(why, "agent builder") {
		t.Errorf("a claimed address in a line of its own: %d, %q", code, why)
	}
	if code, h, _ := ask("chat.example.com", "10.0.0.2\n10.0.0.9, 10.0.0.1", placeholder); code != 200 || h.Get("Authorization") != "Bearer the-owners-own" {
		t.Errorf("the proxy's own line last: %d", code)
	}
	// A credential in another header, asked for there.
	if code, h, _ := ask("chat.example.com", "10.0.0.1", map[string]string{"Proxy-Authorization": AskPrefix + "front"}); code != 200 || h.Get("Proxy-Authorization") != "Basic the-front" || h.Get("Authorization") != "" {
		t.Errorf("another header: %d, %v", code, h)
	}
	for name, c := range map[string]struct {
		host, from string
		headers    map[string]string
		why        string
	}{
		"another agent's pod": {"chat.example.com", "10.0.0.2", placeholder, "chat-personal is not a credential kept for agent builder at this host"},
		"no agent's pod":      {"chat.example.com", "10.0.0.9", placeholder, "the pod at 10.0.0.9 is not known to be an agent's pod"},
		"no address":          {"chat.example.com", "", placeholder, "is not known to be an agent's pod"},
		"not an address":      {"chat.example.com", "desk", placeholder, "is not known to be an agent's pod"},
		"another host's":      {"chat.example.com", "10.0.0.1", map[string]string{"Authorization": "Bearer " + AskPrefix + "elsewhere"}, "elsewhere is not a credential kept for agent desk at this host"},
		"at another host":     {"other.example.com", "10.0.0.1", placeholder, "chat-personal is not a credential kept for agent desk at this host"},
		"one nobody keeps":    {"chat.example.com", "10.0.0.1", map[string]string{"Authorization": "Bearer " + AskPrefix + "nothing"}, "nothing is not a credential kept for agent desk at this host"},
		"not asking":          {"chat.example.com", "10.0.0.1", map[string]string{"Authorization": "Bearer held-by-the-egress-proxy"}, "it asks for none by name"},
		"a real token sent":   {"chat.example.com", "10.0.0.1", map[string]string{"Authorization": "Bearer xoxp-something"}, "it asks for none by name"},
		"the wrong header":    {"chat.example.com", "10.0.0.1", map[string]string{"Authorization": "Bearer " + AskPrefix + "front"}, "front is not a credential kept for agent desk at this host"},
		"no host said":        {"", "10.0.0.1", placeholder, "did not say which host"},
		"a value not there":   {"chat.example.com", "10.0.0.1", map[string]string{"Authorization": "Bearer " + AskPrefix + "empty"}, "the proxy has no value for empty"},
		"a key of any length": {"chat.example.com", "10.0.0.2", map[string]string{"Authorization": "Bearer " + AskPrefix + strings.Repeat("a", 5000)}, "(not a key's name) is not a credential kept for agent builder"},
		"a key of any shape":  {"chat.example.com", "10.0.0.2", map[string]string{"Authorization": "Bearer " + AskPrefix + "x\" y"}, "(not a key's name) is not a credential kept"},
	} {
		code, h, why := ask(c.host, c.from, c.headers)
		if code != 403 || !strings.Contains(why, c.why) || !strings.HasPrefix(why, keptRefusal) {
			t.Errorf("%s: %d, %q", name, code, why)
		}
		if h.Get("Authorization") != "" || h.Get("Proxy-Authorization") != "" {
			t.Errorf("%s: a refusal carries a credential: %v", name, h)
		}
		if len(why) > 300 {
			t.Errorf("%s: a refusal of %d characters", name, len(why))
		}
	}
	// A pod it is not kept for is told the same of a key that is kept for
	// others as of one nobody keeps, and not for whom it is kept.
	_, _, kept1 := ask("chat.example.com", "10.0.0.2", placeholder)
	_, _, none := ask("chat.example.com", "10.0.0.2", map[string]string{"Authorization": "Bearer " + AskPrefix + "nothing"})
	if strings.Replace(kept1, "chat-personal", "nothing", 1) != none || strings.Contains(kept1, "desk") || strings.Contains(kept1, "assistant") {
		t.Errorf("a stranger learns which keys are kept, or for whom:\n%s\n%s", kept1, none)
	}
	if !strings.Contains(logged.String(), `why="kept for desk, assistant; this is a pod of agent builder"`) {
		t.Errorf("the log does not say why:\n%s", logged.String())
	}
	if strings.Contains(logged.String(), "the-owners-own") || strings.Contains(logged.String(), "the-front") {
		t.Errorf("the log holds a credential:\n%s", logged.String())
	}
	if !strings.Contains(logged.String(), `key=chat-personal host=chat.example.com agent=desk pod=desk-0 method=POST path=/api/chat.postMessage`) {
		t.Errorf("a credential given is not on record:\n%s", logged.String())
	}
	// The list: what it refuses.
	for _, bad := range []string{`[{"key":"A","host":"h","for":["a"]}]`, `[{"key":"a","for":["a"]}]`, `[{"key":"a","host":"h"}]`,
		`[{"key":"a","host":"h","for":["a"]},{"key":"a","host":"g","for":["a"]}]`, `{`} {
		if _, err := ParseKept(bad); err == nil {
			t.Errorf("taken: %s", bad)
		}
	}
	if l, err := ParseKept(" "); err != nil || l != nil {
		t.Errorf("none kept: %v, %v", l, err)
	}
}

// TestR10KeptCredentialsAreAskedForOnASocket: the meter answers for kept
// credentials on a socket in a directory, never on an address of the
// network, and takes the place of a socket a meter before it left.
func TestR10KeptCredentialsAreAskedForOnASocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kept.sock")
	os.WriteFile(path, []byte("left behind"), 0o600)
	ln, err := ListenSocket(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "here") }))
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}}
	resp, err := c.Get("http://kept/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "here" {
		t.Errorf("answered %q", b)
	}
	// Its file taken away while it listens: it is made again, and answers.
	ln2, err := listenSocket(filepath.Join(t.TempDir(), "again.sock"), 40*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer ln2.Close()
	path2 := ln2.Addr().String()
	go http.Serve(ln2, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "again") }))
	os.Remove(path2)
	answered := ""
	for i := 0; i < 50 && answered == ""; i++ {
		time.Sleep(40 * time.Millisecond)
		c2 := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path2)
		}}}
		if resp, err := c2.Get("http://kept/"); err == nil {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			answered = string(b)
		}
	}
	if answered != "again" {
		t.Errorf("the socket was not made again after its file went: %q", answered)
	}
	for _, bad := range []string{"127.0.0.1:3132", ":3132", "kept.sock"} {
		if l, err := ListenSocket(bad); err == nil {
			l.Close()
			t.Errorf("listening on %q", bad)
		}
	}
}
