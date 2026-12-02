package meter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"carman/internal/dispatch/message"
)

// A credential kept for named agents (ADR
// new-a-credential-kept-for-named-agents). The egress proxy puts a host's
// credential on every agent's request to that host. One that only some
// agents may use, the owner's own token for a service, say, is kept here
// and not by the proxy: the proxy asks the meter, for each request that
// asks for it, whether the pod the request came from is an agent the
// credential is kept for, and puts on the request what the meter answers.
//
// A request asks by sending, where the credential would be, a placeholder
// that names it: "Bearer held-by-the-egress-proxy.KEY". A request that
// does not ask is not shown to the meter and gets what every agent gets.

// AskPrefix starts the placeholder that asks for a kept credential; the
// credential's key follows.
const AskPrefix = "held-by-the-egress-proxy."

// Kept is one credential kept for named agents.
type Kept struct {
	// Key names it: in the placeholder, and its file in Dir.
	Key string `json:"key"`
	// Host is the one host it is for.
	Host string `json:"host"`
	// Header is the header it is put in; Authorization unless said.
	Header string `json:"header,omitempty"`
	// For are the agents whose pods may have it on a request.
	For []string `json:"for"`
}

var keptKey = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ParseKept reads the meter's list of kept credentials, a JSON array.
func ParseKept(raw string) ([]Kept, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var list []Kept
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for i, k := range list {
		switch {
		case !keptKey.MatchString(k.Key):
			return nil, fmt.Errorf("a kept credential's key is lowercase letters, digits and dashes; got %q", k.Key)
		case seen[k.Key]:
			return nil, fmt.Errorf("two kept credentials have the key %s", k.Key)
		case k.Host == "":
			return nil, fmt.Errorf("the kept credential %s names no host", k.Key)
		case len(k.For) == 0:
			return nil, fmt.Errorf("the kept credential %s is kept for nobody", k.Key)
		}
		seen[k.Key] = true
		if k.Header == "" {
			list[i].Header = "Authorization"
		}
	}
	return list, nil
}

// Keeper answers the proxy's question about a request that asks for a
// kept credential. It is asked over a socket only the proxy's container
// shares, in the shape of the proxy's own check (an HTTP request with the
// asking request's headers): what it answers with 200 carries the
// credential in the header the proxy is to set; anything else refuses,
// and its words go back to the caller.
type Keeper struct {
	Kept []Kept
	// Dir holds each credential's value in a file named for its key: the
	// whole header value, read at every question, so that a changed one
	// is taken up at once.
	Dir string
	// Identify says whose pod has an address now.
	Identify func(ctx context.Context, ip string) (message.Caller, bool)
	// HostHeader is where the proxy says which host the request is to
	// (x-egress-host): the listener's own, not what the request claims.
	HostHeader string
	Log        *slog.Logger
}

const keptRefusal = "the egress proxy refuses to put a credential on this request: "

// KeptWait is how long the meter takes at most to know whose pod asks: a
// pod that has just started is waited for. The proxy waits longer for the
// answer (the chart: ten seconds).
const KeptWait = 8 * time.Second

func (k *Keeper) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	log := k.Log
	if log == nil {
		log = slog.Default()
	}
	hostHeader := k.HostHeader
	if hostHeader == "" {
		hostHeader = "x-egress-host"
	}
	host := r.Header.Get(hostHeader)
	// The proxy appends the address the tunnel came from; whatever the
	// request itself claimed is before it: the last element of the last
	// line, should there be more than one.
	from := ""
	if lines := r.Header.Values("X-Forwarded-For"); len(lines) > 0 {
		from = lines[len(lines)-1]
		if i := strings.LastIndex(from, ","); i >= 0 {
			from = from[i+1:]
		}
		from = strings.TrimSpace(from)
	}
	// A refusal tells the caller little: not which keys are kept, nor for
	// whom. The meter's log has the whole of it.
	deny := func(key, said, why string) {
		log.Warn("a kept credential was refused", "key", key, "host", host, "from", from, "why", why)
		refuse(w, http.StatusForbidden, "permission_error", keptRefusal+said)
	}
	// Which one is asked for: the placeholder, in any header a kept
	// credential of this host goes in.
	var kept *Kept
	asked := ""
	for i := range k.Kept {
		if k.Kept[i].Host != host {
			continue
		}
		v := strings.TrimSpace(r.Header.Get(k.Kept[i].Header))
		if rest, ok := strings.CutPrefix(v, "Bearer "); ok {
			v = strings.TrimSpace(rest)
		}
		key, ok := strings.CutPrefix(v, AskPrefix)
		if !ok {
			continue
		}
		asked = key
		if key == k.Kept[i].Key {
			kept = &k.Kept[i]
			break
		}
	}
	// What was asked for, as it is said back and logged: a key's shape, or not at all.
	name := asked
	if !keptKey.MatchString(name) {
		name = "(not a key's name)"
	}
	switch {
	case host == "":
		deny(name, "the proxy did not say which host it is for", "no host")
		return
	case asked == "":
		deny("", "it asks for none by name (a placeholder "+AskPrefix+"KEY where the credential goes)", "no key asked for")
		return
	}
	// The same words whether no such key is kept or it is kept for others.
	notYours := func(agent string) string {
		return fmt.Sprintf("%s is not a credential kept for agent %s at this host", name, agent)
	}
	who, ok := message.Caller{}, false
	if net.ParseIP(from) != nil && k.Identify != nil {
		// Less than the proxy waits for this answer.
		ctx, cancel := context.WithTimeout(r.Context(), KeptWait)
		who, ok = k.Identify(ctx, from)
		cancel()
	}
	if !ok || who.Agent == "" {
		deny(name, "the pod at "+orUnknown(from)+" is not known to be an agent's pod", "not an agent's pod, or not surely")
		return
	}
	if kept == nil {
		deny(name, notYours(who.Agent), "no such key is kept for "+host)
		return
	}
	if !slices.Contains(kept.For, who.Agent) {
		deny(name, notYours(who.Agent), fmt.Sprintf("kept for %s; this is a pod of agent %s", strings.Join(kept.For, ", "), who.Agent))
		return
	}
	value, err := os.ReadFile(filepath.Join(k.Dir, kept.Key))
	held := strings.TrimSpace(string(value))
	if err != nil || held == "" || strings.ContainsAny(held, "\r\n") {
		if err == nil {
			err = errors.New("its file is empty, or more than one line")
		}
		log.Error("a kept credential could not be read", "key", kept.Key, "error", err)
		refuse(w, http.StatusForbidden, "permission_error", keptRefusal+"the proxy has no value for "+kept.Key+" (the installation's secret lacks it)")
		return
	}
	log.Info("a kept credential was put on a request", "key", kept.Key, "host", host, "agent", who.Agent, "pod", who.Pod)
	w.Header().Set(kept.Header, held)
	w.WriteHeader(http.StatusOK)
}

// ListenKept listens on the socket the proxy asks at, replacing one a
// meter before this left behind, and makes it again if its file is taken
// away while it listens. Only a socket: an address on the network would
// hand the credentials to whoever could reach it.
func ListenKept(path string) (net.Listener, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("the socket for kept credentials is a path, not an address: %q", path)
	}
	l := &keptListener{path: path, done: make(chan struct{})}
	if err := l.bind(); err != nil {
		return nil, err
	}
	go l.watch()
	return l, nil
}

// keptLook is how often the socket's file is looked at.
var keptLook = 2 * time.Second

type keptListener struct {
	path string
	done chan struct{}

	mu     sync.Mutex
	ln     *net.UnixListener
	info   os.FileInfo
	gone   bool // its file went and it is not made again yet
	closed bool
}

// bind makes the socket; the caller holds mu, or nobody else has l yet.
func (l *keptListener) bind() error {
	if err := os.Remove(l.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: l.path, Net: "unix"})
	if err != nil {
		return err
	}
	// The proxy's container runs as the same user and nobody else is given the directory.
	_ = os.Chmod(l.path, 0o600)
	info, err := os.Stat(l.path)
	if err != nil {
		ln.Close()
		return err
	}
	l.ln, l.info, l.gone = ln, info, false
	return nil
}

func (l *keptListener) watch() {
	t := time.NewTicker(keptLook)
	defer t.Stop()
	for {
		select {
		case <-l.done:
			return
		case <-t.C:
		}
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			return
		}
		if info, err := os.Stat(l.path); l.gone || err != nil || !os.SameFile(info, l.info) {
			// Not ours any more: the old one is closed without taking
			// the path's file with it, and a new one is made there.
			l.gone = true
			l.ln.SetUnlinkOnClose(false)
			l.ln.Close()
			_ = l.bind()
		}
		l.mu.Unlock()
	}
}

func (l *keptListener) Accept() (net.Conn, error) {
	for {
		l.mu.Lock()
		ln, closed := l.ln, l.closed
		l.mu.Unlock()
		if closed {
			return nil, net.ErrClosed
		}
		c, err := ln.Accept()
		if err == nil {
			return c, nil
		}
		l.mu.Lock()
		closed, again, gone := l.closed, ln != l.ln, l.gone
		l.mu.Unlock()
		switch {
		case closed:
			return nil, net.ErrClosed
		case again:
			// Made again meanwhile: go on with the new one.
		case gone:
			// Not made again yet: the next look tries.
			select {
			case <-l.done:
				return nil, net.ErrClosed
			case <-time.After(keptLook / 4):
			}
		default:
			return nil, err
		}
	}
}

func (l *keptListener) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	close(l.done)
	return l.ln.Close()
}

func (l *keptListener) Addr() net.Addr {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ln.Addr()
}
