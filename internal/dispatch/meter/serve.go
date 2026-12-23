package meter

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"
)

// Listener is one of the meter's servers and where it listens. The first
// one given to Serve is the meter's own: if it fails, the meter ends.
type Listener struct {
	Server   *http.Server
	Listener net.Listener
}

// Serve runs the listeners and the sender until ctx ends (the pod is told
// to end). Then it goes on answering until nothing is under way (drain),
// so that no answer is cut and each is counted, and sends all the ledger
// holds, trying for up to final: a restart of the meter loses no tally.
// The tallies are sent while it still listens, since the dispatcher may be
// restarting too and take a while: a request that comes meanwhile is
// answered, and waited for as any other.
func Serve(ctx context.Context, s *Sender, drain *Drain, final time.Duration, ls ...Listener) error {
	after := context.WithoutCancel(ctx)
	sending, stop := context.WithCancel(after)
	defer stop()
	done := make(chan struct{})
	go func() { s.Run(sending); close(done) }()

	failed := make(chan error, 1)
	for i, l := range ls {
		l.Server.Handler = drain.Count(l.Server.Handler)
		go func() {
			err := l.Server.Serve(l.Listener)
			if errors.Is(err, http.ErrServerClosed) {
				return
			}
			if i == 0 {
				failed <- err
				return
			}
			s.log().Error("a listener of the meter's stopped", "listen", l.Listener.Addr().String(), "error", err)
		}()
	}
	send := func() {
		fctx, cancel := context.WithTimeout(after, final)
		defer cancel()
		s.Final(fctx)
	}
	var err error
	closing := lastMoment
	select {
	case <-ctx.Done():
		began := time.Now()
		drain.begin()
		drain.log().Info("the meter is told to end; it answers what is under way first", "under_way", drain.Active(), "at_most", drain.Most.String())
		for {
			idle := drain.wait(after, began)
			stop()
			<-done
			if !idle {
				drain.log().Error("answers were still under way at the end of the meter's time and are cut", "under_way", drain.Active(), "after", time.Since(began).Round(time.Second).String())
				break
			}
			send()
			if drain.Active() == 0 {
				drain.log().Info("nothing is under way: the meter ends", "after", time.Since(began).Round(time.Second).String())
				// A request that came this very moment has the time left.
				closing = max(closing, drain.Most-time.Since(began))
				break
			}
		}
	case err = <-failed:
	}
	// Closed to what is new; what is under way now is past its time, or
	// came as the listeners closed.
	sctx, cancel := context.WithTimeout(after, closing)
	for _, l := range ls {
		_ = l.Server.Shutdown(sctx)
	}
	cancel()
	if drain.Active() > 0 {
		// Cut here, not by the process's end: each is then counted for
		// what it had come to, before the last send.
		for _, l := range ls {
			_ = l.Server.Close()
		}
		for by := time.Now().Add(2 * time.Second); drain.Active() > 0 && time.Now().Before(by); {
			time.Sleep(10 * time.Millisecond)
		}
	}
	stop()
	<-done
	send()
	return err
}

// lastMoment is how long the listeners' close waits for what is under way,
// at least.
const lastMoment = 5 * time.Second
