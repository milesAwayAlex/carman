package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// dribble answers with a page of prices sent slowly: each chunk a price,
// every step apart, n of them.
func dribble(n int, step time.Duration) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f := w.(http.Flusher)
		for i := 0; i < n; i++ {
			if _, err := w.Write([]byte(strings.Repeat(" ", 200) + "$0.01 / 1 hour\n")); err != nil {
				return
			}
			f.Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(step):
			}
		}
	}))
}

// A large page on a slow way out holds when the watch's timeout is sized
// to it, and where it is not, the failure says how much came and how
// fast, not only that a deadline passed (2026-12-14: a 17 MB page at
// ~100 KB/s was cut at the default 2m as "context deadline exceeded").
func TestR2_AWatchHoldsASlowPageAndSaysHowFarItGot(t *testing.T) {
	srv := dribble(20, 20*time.Millisecond) // ~400 ms in all
	defer srv.Close()
	w := watchSpec{Name: "prices", URL: srv.URL, Keep: `\$[0-9.]* / 1 hour`, AtLeast: 20}

	w.Timeout = "5s"
	ob, err := look(context.Background(), w)
	if err != nil || ob.Kept != 20 {
		t.Fatalf("a slow page within the timeout: kept %d, %v", ob.Kept, err)
	}

	w.Timeout = "150ms"
	_, err = look(context.Background(), w)
	if err == nil {
		t.Fatal("a page slower than the timeout was read")
	}
	for _, want := range []string{"the watch's timeout (150ms) ended its look after ", " of the answer, at ", " a second", "longer timeout"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure does not say %q: %v", want, err)
		}
	}
}

// A source that does not answer at all is told apart from a slow one.
func TestR2_AWatchSaysASourceThatDidNotAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	_, err := look(context.Background(), watchSpec{Name: "prices", URL: srv.URL, Timeout: "100ms"})
	if err == nil || !strings.Contains(err.Error(), "the watch's timeout (100ms) ended its look before the source answered") {
		t.Fatalf("a source that did not answer: %v", err)
	}
}

func TestR2_BytesSaid(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 999: "999 B", 46_500: "46 KB", 17_423_283: "17.4 MB"} {
		if got := bytesSaid(n); got != want {
			t.Errorf("bytesSaid(%d) = %q, want %q", n, got, want)
		}
	}
}
