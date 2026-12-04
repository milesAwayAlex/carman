package meter

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// ListenAt is where the meter hears the proxy beside it for the model (ADR
// 0087). The meter believes what it is
// told there of the caller (the header the proxy sets), so only the proxy
// may be able to tell it:
//
//   - a path is a socket (ListenSocket), in a directory the proxy's
//     container shares;
//   - an address is taken only on the loopback, for a meter run by hand
//     beside something that stands for the proxy. Whatever can reach it
//     there is believed too, which the caller is told (loopback is true).
//
// Any other address is refused: it would let whoever reaches it say whose
// pod it is.
func ListenAt(where string) (ln net.Listener, loopback bool, err error) {
	if filepath.IsAbs(where) {
		ln, err := ListenSocket(where)
		return ln, false, err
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

// ListenSocket listens at a socket the proxy beside the meter asks at: the
// model's, and the one for credentials kept for named agents (ADR 0085).
// One convention for both: a path, never an address (an address would let
// whoever reached it ask); a socket a meter before this left behind is
// replaced; only the user the meter and the proxy both run as may connect;
// and it is made again if its file is taken away while it listens.
func ListenSocket(path string) (net.Listener, error) {
	return listenSocket(path, socketLook)
}

// listenSocket is ListenSocket with how often the socket's file is looked
// at. Each listener is given it when it is made: its watcher reads it in
// a goroutine of its own, so it is no value that anything else may change.
func listenSocket(path string, look time.Duration) (net.Listener, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("the meter is asked at a socket, which is a path, not an address: %q", path)
	}
	l := &socketListener{path: path, look: look, done: make(chan struct{})}
	if err := l.bind(); err != nil {
		return nil, err
	}
	go l.watch()
	return l, nil
}

// socketLook is how often a socket's file is looked at.
const socketLook = 2 * time.Second

type socketListener struct {
	path string
	look time.Duration // how often its file is looked at; set once, when it is made
	done chan struct{}

	mu     sync.Mutex
	ln     *net.UnixListener
	info   os.FileInfo
	gone   bool // its file went and it is not made again yet
	closed bool
}

// bind makes the socket; the caller holds mu, or nobody else has l yet.
func (l *socketListener) bind() error {
	if err := os.Remove(l.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: l.path, Net: "unix"})
	if err != nil {
		return err
	}
	// The proxy's container runs as the same user and nobody else is given
	// the directory; a socket that cannot be kept to that user is not
	// listened at.
	if err := os.Chmod(l.path, 0o600); err != nil {
		ln.Close()
		return err
	}
	info, err := os.Stat(l.path)
	if err != nil {
		ln.Close()
		return err
	}
	l.ln, l.info, l.gone = ln, info, false
	return nil
}

func (l *socketListener) watch() {
	t := time.NewTicker(l.look)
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

func (l *socketListener) Accept() (net.Conn, error) {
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
			case <-time.After(l.look / 4):
			}
		default:
			return nil, err
		}
	}
}

func (l *socketListener) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	close(l.done)
	return l.ln.Close()
}

func (l *socketListener) Addr() net.Addr {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ln.Addr()
}
