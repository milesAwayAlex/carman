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
	// request itself claimed is before it.
	from := r.Header.Get("X-Forwarded-For")
	if i := strings.LastIndex(from, ","); i >= 0 {
		from = from[i+1:]
	}
	from = strings.TrimSpace(from)
	deny := func(key, why string) {
		log.Warn("a kept credential was refused", "key", key, "host", host, "from", from, "why", why)
		refuse(w, http.StatusForbidden, "permission_error", keptRefusal+why)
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
	switch {
	case host == "":
		deny(asked, "the proxy did not say which host it is for")
		return
	case kept == nil && asked != "":
		deny(asked, fmt.Sprintf("no credential %q is kept for %s", asked, host))
		return
	case kept == nil:
		deny("", "it asks for none by name (a placeholder "+AskPrefix+"KEY where the credential goes)")
		return
	}
	who, ok := message.Caller{}, false
	if net.ParseIP(from) != nil && k.Identify != nil {
		who, ok = k.Identify(r.Context(), from)
	}
	if !ok || who.Agent == "" {
		deny(kept.Key, "the pod at "+orUnknown(from)+" is not an agent's pod")
		return
	}
	if !slices.Contains(kept.For, who.Agent) {
		deny(kept.Key, fmt.Sprintf("%s is kept for %s, and this is a pod of agent %s", kept.Key, strings.Join(kept.For, ", "), who.Agent))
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
// meter before this left behind. Only a socket: an address on the network
// would hand the credentials to whoever could reach it.
func ListenKept(path string) (net.Listener, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("the socket for kept credentials is a path, not an address: %q", path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	// The proxy's container runs as the same user and nobody else is given the directory.
	_ = os.Chmod(path, 0o600)
	return ln, nil
}
