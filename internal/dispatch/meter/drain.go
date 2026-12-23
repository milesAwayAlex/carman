package meter

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// Drain is how a meter told to end goes on until what passes through it is
// done (ADR 0178): the pod after it takes the new connections,
// and this one answers what it began, and what still comes to it on a
// connection made before.
type Drain struct {
	// Most is how long answers under way are waited for; what is still
	// under way then is cut.
	Most time.Duration
	// Least is how long the meter stays whatever is under way: the network
	// goes on sending it new connections for a moment, and the proxy
	// beside it carries more than the model's answers.
	Least time.Duration
	// Quiet is how long nothing may have been under way before it is over.
	Quiet time.Duration
	// Log is where its steps are said.
	Log *slog.Logger

	mu     sync.Mutex
	told   bool
	active int
	idle   time.Time // since when nothing is under way
}

// Count wraps a listener's handler: what it answers is under way until the
// handler returns, which for a stream is its end. Once the meter is told
// to end, each answer closes its connection, so that the next request is
// made on a new one, which goes to the pod after this.
func (d *Drain) Count(h http.Handler) http.Handler {
	if h == nil {
		h = http.DefaultServeMux
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.active++
		told := d.told
		d.mu.Unlock()
		defer func() {
			d.mu.Lock()
			if d.active--; d.active == 0 {
				d.idle = time.Now()
			}
			d.mu.Unlock()
		}()
		if told {
			w.Header().Set("Connection", "close")
		}
		h.ServeHTTP(w, r)
	})
}

// Active is how many answers are under way.
func (d *Drain) Active() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.active
}

func (d *Drain) begin() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.told = true
	if d.active == 0 {
		d.idle = time.Now()
	}
}

// over says nothing has been under way for Quiet.
func (d *Drain) over() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.active == 0 && time.Since(d.idle) >= d.Quiet
}

// wait returns once nothing is under way and Least has passed since began,
// or at Most, or where ctx ends; it says whether nothing was under way.
func (d *Drain) wait(ctx context.Context, began time.Time) bool {
	t := time.NewTicker(20 * time.Millisecond)
	defer t.Stop()
	for {
		if since := time.Since(began); since >= d.Most {
			return d.Active() == 0
		} else if since >= d.Least && d.over() {
			return true
		}
		select {
		case <-ctx.Done():
			return d.Active() == 0
		case <-t.C:
		}
	}
}

func (d *Drain) log() *slog.Logger {
	if d.Log != nil {
		return d.Log
	}
	return slog.Default()
}
