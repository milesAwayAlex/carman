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

	"carman/internal/dispatch/message"
)

// TestR10KeptCredentialOnlyForItsAgents: a credential kept for named
// agents (ADR new-a-credential-kept-for-named-agents) is answered only to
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
		Identify: func(_ context.Context, ip string) (message.Caller, bool) { c, ok := pods[ip]; return c, ok }}
	ask := func(host, from string, headers map[string]string) (int, http.Header, string) {
		r := httptest.NewRequest(http.MethodPost, "/credential/api/chat.postMessage", nil)
		r.Header.Set("x-egress-host", host)
		r.Header.Set("X-Forwarded-For", from)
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
	if code, _, why := ask("chat.example.com", "10.0.0.1, 10.0.0.2", placeholder); code != 403 || !strings.Contains(why, "this is a pod of agent builder") {
		t.Errorf("a claimed address before the real one: %d, %q", code, why)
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
		"another agent's pod": {"chat.example.com", "10.0.0.2", placeholder, "chat-personal is kept for desk, assistant, and this is a pod of agent builder"},
		"no agent's pod":      {"chat.example.com", "10.0.0.9", placeholder, "the pod at 10.0.0.9 is not an agent's pod"},
		"no address":          {"chat.example.com", "", placeholder, "is not an agent's pod"},
		"not an address":      {"chat.example.com", "desk", placeholder, "is not an agent's pod"},
		"another host's":      {"chat.example.com", "10.0.0.1", map[string]string{"Authorization": "Bearer " + AskPrefix + "elsewhere"}, `no credential "elsewhere" is kept for chat.example.com`},
		"at another host":     {"other.example.com", "10.0.0.1", placeholder, `no credential "chat-personal" is kept for other.example.com`},
		"one nobody keeps":    {"chat.example.com", "10.0.0.1", map[string]string{"Authorization": "Bearer " + AskPrefix + "nothing"}, `no credential "nothing" is kept`},
		"not asking":          {"chat.example.com", "10.0.0.1", map[string]string{"Authorization": "Bearer held-by-the-egress-proxy"}, "it asks for none by name"},
		"a real token sent":   {"chat.example.com", "10.0.0.1", map[string]string{"Authorization": "Bearer xoxp-something"}, "it asks for none by name"},
		"the wrong header":    {"chat.example.com", "10.0.0.1", map[string]string{"Authorization": "Bearer " + AskPrefix + "front"}, `no credential "front" is kept`},
		"no host said":        {"", "10.0.0.1", placeholder, "did not say which host"},
		"a value not there":   {"chat.example.com", "10.0.0.1", map[string]string{"Authorization": "Bearer " + AskPrefix + "empty"}, "the proxy has no value for empty"},
	} {
		code, h, why := ask(c.host, c.from, c.headers)
		if code != 403 || !strings.Contains(why, c.why) || !strings.HasPrefix(why, keptRefusal) {
			t.Errorf("%s: %d, %q", name, code, why)
		}
		if h.Get("Authorization") != "" || h.Get("Proxy-Authorization") != "" {
			t.Errorf("%s: a refusal carries a credential: %v", name, h)
		}
	}
	if strings.Contains(logged.String(), "the-owners-own") || strings.Contains(logged.String(), "the-front") {
		t.Errorf("the log holds a credential:\n%s", logged.String())
	}
	if !strings.Contains(logged.String(), `key=chat-personal host=chat.example.com agent=desk pod=desk-0`) {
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
	ln, err := ListenKept(path)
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
	for _, bad := range []string{"127.0.0.1:3132", ":3132", "kept.sock"} {
		if l, err := ListenKept(bad); err == nil {
			l.Close()
			t.Errorf("listening on %q", bad)
		}
	}
}
