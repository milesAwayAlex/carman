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
// it differs (ADR 0108); a meter that says only where a session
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
	// All of it in one look.
	if p, ok := s.Placement(); !ok || p.To != "a" || p.Of["strong"] != "b" || !slices.Equal(p.May, []string{"a", "c", "b"}) || len(p.MayOf) != 1 || !slices.Equal(p.MayOf["big"], []string{"a", "b"}) || p.NoRoom != nil {
		t.Errorf("in one look: %+v %v", p, ok)
	}
	// No account has room by the bindings' rule, for any model or for one.
	say("binding=live&placing=a&placeable=a&placeable_none=*&placeable_none=big")
	if p, _ := s.Placement(); !slices.Equal(p.NoRoom, []string{"", "big"}) {
		t.Errorf("no room: %+v", p)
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
