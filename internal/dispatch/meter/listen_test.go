package meter

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// TestR10MeterListensWhereOnlyTheProxyAsks: the meter believes what it is
// told of the caller, so it listens where only the proxy beside it can
// tell it (ADR new-the-proxy-takes-nobody-to-itself): at a socket only its
// own user connects to, which replaces one left behind; or, run by hand, on
// the loopback, which the caller is told; never on an address others reach.
func TestR10MeterListensWhereOnlyTheProxyAsks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model.sock")
	os.WriteFile(path, []byte("left behind"), 0o644)
	ln, loopback, err := ListenAt(path)
	if err != nil || loopback {
		t.Fatalf("a socket: %v, loopback %v", err, loopback)
	}
	defer ln.Close()
	if ln.Addr().Network() != "unix" {
		t.Errorf("listening on %s %s", ln.Addr().Network(), ln.Addr())
	}
	if st, err := os.Stat(path); err != nil || st.Mode()&os.ModeSocket == 0 || st.Mode().Perm() != 0o600 {
		t.Errorf("the socket: %v, %v", st.Mode(), err)
	}
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "here") }))
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}}
	resp, err := c.Get("http://meter/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "here" {
		t.Errorf("answered %q", b)
	}
	// By hand, on the loopback: taken, and said.
	for _, where := range []string{"127.0.0.1:0", "[::1]:0"} {
		l, loopback, err := ListenAt(where)
		if err != nil {
			if where == "[::1]:0" {
				continue // a machine with no IPv6
			}
			t.Fatalf("%s: %v", where, err)
		}
		l.Close()
		if !loopback {
			t.Errorf("%s is not said to be an address", where)
		}
	}
	// Anywhere others reach: refused, and nothing listens.
	for _, where := range []string{":3130", "0.0.0.0:3130", "[::]:3130", "10.0.0.1:3130", "localhost:3130", "model.sock", "3130", ""} {
		if l, _, err := ListenAt(where); err == nil {
			l.Close()
			t.Errorf("listening at %q", where)
		}
	}
}
