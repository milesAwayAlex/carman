package meter

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
)

// ListenAt is where the meter hears the proxy beside it (ADR
// new-the-proxy-takes-nobody-to-itself). The meter believes what it is
// told there of the caller (the header the proxy sets), so only the proxy
// may be able to tell it:
//
//   - a path is a socket, in a directory the proxy's container shares; one
//     a meter before this left behind is replaced, and only the user both
//     run as may connect;
//   - an address is taken only on the loopback, for a meter run by hand
//     beside something that stands for the proxy. Whatever can reach it
//     there is believed too, which the caller is told (loopback is true).
//
// Any other address is refused: it would let whoever reaches it say whose
// pod it is.
func ListenAt(where string) (ln net.Listener, loopback bool, err error) {
	if filepath.IsAbs(where) {
		if err := os.Remove(where); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, false, err
		}
		ln, err := net.Listen("unix", where)
		if err != nil {
			return nil, false, err
		}
		if err := os.Chmod(where, 0o600); err != nil {
			ln.Close()
			return nil, false, err
		}
		return ln, false, nil
	}
	host, _, err := net.SplitHostPort(where)
	if err != nil {
		return nil, false, fmt.Errorf("the meter listens at a socket's path, or on the loopback (127.0.0.1:PORT): %q", where)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return nil, false, fmt.Errorf("the meter does not listen on %s: whoever reached it there could say whose pod it is. A socket's path, or the loopback", where)
	}
	ln, err = net.Listen("tcp", where)
	return ln, true, err
}
