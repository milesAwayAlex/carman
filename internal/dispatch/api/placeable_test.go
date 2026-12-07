package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

// TestR7EveryAccountASessionMayGoToIsHeard: the dispatcher takes from the
// meter every account a new session may be placed on, and by model where
// it differs (ADR new-queue-room); a meter that says only where a session
// goes gives that account alone, and a shadow's word is not taken.
func TestR7EveryAccountASessionMayGoToIsHeard(t *testing.T) {
	s := &Server{Store: &bindingStore{}, Tokens: map[string]Role{"m": RoleMeter}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	say := func(query string) {
		req, _ := http.NewRequest("GET", srv.URL+"/v1/meter/accounts?have=a,b,c&holding=c&"+query, nil)
		req.Header.Set("Authorization", "Bearer m")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	say("binding=live&placing=a&placeable=a,c,b&placeable_of=big%3Da,b&placeable_of=odd&placing_of=strong%3Db")
	if got, ok := s.PlaceableOf(""); !ok || !slices.Equal(got, []string{"a", "c", "b"}) {
		t.Errorf("any model: %v %v", got, ok)
	}
	if got, _ := s.PlaceableOf("big"); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("big: %v", got)
	}
	if got, _ := s.PlaceableOf("plain"); !slices.Equal(got, []string{"a", "c", "b"}) {
		t.Errorf("plain, of which nothing is said: %v", got)
	}
	// Said where strong goes and not where it may: there alone.
	if got, _ := s.PlaceableOf("strong"); !slices.Equal(got, []string{"b"}) {
		t.Errorf("strong: %v", got)
	}
	if of := s.PlaceableElsewhere(); len(of) != 1 || !slices.Equal(of["big"], []string{"a", "b"}) {
		t.Errorf("the models whose list differs: %v", of)
	}
	// A meter that names only where a session goes.
	say("binding=live&placing=a")
	if got, ok := s.PlaceableOf(""); !ok || !slices.Equal(got, []string{"a"}) {
		t.Errorf("only placing said: %v %v", got, ok)
	}
	say("binding=shadow&placing=a&placeable=a,c")
	if got, ok := s.PlaceableOf(""); ok || got != nil {
		t.Errorf("a shadow's word: %v %v", got, ok)
	}
}
