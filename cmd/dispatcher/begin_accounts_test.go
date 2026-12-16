package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/meter"
)

// TestR10TheMeterBeginsOnTheAccountItWasGiven: a meter that starts holds
// the account whose credential is the secret's token (ADR 0078), not the
// first by name, while the dispatcher's log names none: when the log does
// not answer, when it answers with nothing, and in both modes; it tells
// the log that it holds that one. The log's word is above the token's.
func TestR10TheMeterBeginsOnTheAccountItWasGiven(t *testing.T) {
	for _, c := range []struct {
		name    string
		manual  bool
		answers bool
		logged  meter.Logged
		want    string
	}{
		{"the log does not answer", false, false, meter.Logged{}, "second"},
		{"the log holds nothing", false, true, meter.Logged{}, "second"},
		{"the log holds nothing, told only", true, true, meter.Logged{}, "second"},
		{"the log does not answer, told only", true, false, meter.Logged{}, "second"},
		{"the log names the first", false, true, meter.Logged{Held: "first"}, "first"},
		{"the log names the first, told only", true, true, meter.Logged{Held: "first"}, "first"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for n, v := range map[string]string{meter.AccountPrefix + "first": "cred-first\n", meter.AccountPrefix + "second": "cred-second\n", "token": "cred-second\n"} {
				if err := os.WriteFile(filepath.Join(dir, n), []byte(v), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cred := &meter.CredentialFile{Path: filepath.Join(dir, "token")}
			if err := cred.Load(); err != nil {
				t.Fatal(err)
			}
			accounts := &meter.Accounts{Dir: dir, Manual: c.manual}
			if err := accounts.Load(); err != nil {
				t.Fatal(err)
			}
			var switches []meter.Switch
			accounts.Switched = func(sw meter.Switch) { switches = append(switches, sw) }
			var holding []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/meter/accounts" {
					http.NotFound(w, r)
					return
				}
				holding = append(holding, r.URL.Query().Get("holding"))
				if !c.answers {
					http.Error(w, "not yet", http.StatusServiceUnavailable)
					return
				}
				json.NewEncoder(w).Encode(c.logged)
			}))
			defer srv.Close()
			dispatcher := func() (*api.Client, error) { return &api.Client{URL: srv.URL, Token: "m"}, nil }
			beginAccounts(context.Background(), accounts, cred.Get, func() error {
				return seedAccounts(context.Background(), accounts, dispatcher, "off", nil, nil)
			}, 0, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if got := accounts.Held(); got != c.want {
				t.Errorf("the meter begins on %q, want %q", got, c.want)
			}
			if len(holding) == 0 || holding[0] != "second" {
				t.Errorf("the meter told the log it holds %q at its start, not the account it was given (second)", holding)
			}
			if len(switches) != 0 {
				t.Errorf("the meter switched at its start on nothing known: %+v", switches)
			}
		})
	}
	// Without a dispatcher at all it begins on the token's account too.
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, meter.AccountPrefix+"first"), []byte("cred-first\n"), 0o600)
	os.WriteFile(filepath.Join(dir, meter.AccountPrefix+"second"), []byte("cred-second\n"), 0o600)
	accounts := &meter.Accounts{Dir: dir}
	if err := accounts.Load(); err != nil {
		t.Fatal(err)
	}
	beginAccounts(context.Background(), accounts, func() (string, error) { return "Bearer cred-second", nil }, nil, 0, slog.Default())
	if got := accounts.Held(); got != "second" {
		t.Errorf("with no dispatcher the meter begins on %q, want second", got)
	}
}
