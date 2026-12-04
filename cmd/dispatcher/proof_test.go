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
	"strings"
	"sync"
	"testing"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/meter"
)

// TestR10TheMeterTakesUpTheProofArmed: the meter arms the proof switch (ADR
// 0088) with what the dispatcher says at its asking and disarms it when
// the dispatcher says none; each answer it changes is told to the
// dispatcher as model.proof.act, with what the API had said.
func TestR10TheMeterTakesUpTheProofArmed(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, meter.AccountPrefix+"a"), []byte("cred-a\n"), 0o600)
	accounts := &meter.Accounts{Dir: dir, Manual: true}
	if err := accounts.Load(); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var armed *meter.Proof
	var acts []api.EmitRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/v1/meter/accounts":
			json.NewEncoder(w).Encode(meter.Logged{Held: "a", HeldAt: time.Now().Add(-time.Hour), Proof: armed})
		case "/v1/events":
			var e api.EmitRequest
			json.NewDecoder(r.Body).Decode(&e)
			acts = append(acts, e)
			w.Write([]byte("{}"))
		}
	}))
	defer srv.Close()
	dispatcher := func() (*api.Client, error) { return &api.Client{URL: srv.URL, Token: "m"}, nil }
	ctx := context.Background()
	proofs, arm := proofSwitch(ctx, dispatcher, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ask := func() {
		t.Helper()
		if err := seedAccounts(ctx, accounts, dispatcher, "", nil, nil, arm); err != nil {
			t.Fatal(err)
		}
	}
	answer := func() http.Header {
		h := http.Header{}
		h.Set(meter.StandingPrefix+"status", "allowed")
		h.Set(meter.StandingPrefix+"5h-utilization", "0.2")
		return h
	}
	ask()
	if _, on := proofs.Armed(); on {
		t.Fatal("armed with nothing said")
	}
	if h := answer(); proofs.Forge("throwaway", "platform", "main", "a", "claude-fable-5-2", 200, h) || h.Get(meter.StandingPrefix+"status") != "allowed" {
		t.Fatal("an answer changed with nothing armed")
	}
	mu.Lock()
	armed = &meter.Proof{Session: "throwaway", Phase: meter.ProofPast, Agents: []string{"platform"}, Armed: time.Now(), Until: time.Now().Add(time.Hour)}
	mu.Unlock()
	ask()
	if p, on := proofs.Armed(); !on || p.Session != "throwaway" {
		t.Fatalf("not armed by the dispatcher's word: %+v", p)
	}
	h := answer()
	if !proofs.Forge("throwaway", "platform", "main", "a", "claude-fable-5-2", 200, h) || h.Get(meter.StandingPrefix+"status") != "rejected" {
		t.Fatalf("the session's answer is not forged: %v", h)
	}
	for _, other := range [][2]string{{"another", "platform"}, {"throwaway", "desk"}} {
		if h := answer(); proofs.Forge(other[0], other[1], "main", "a", "claude-fable-5-2", 200, h) || h.Get(meter.StandingPrefix+"status") != "allowed" {
			t.Fatalf("forged for %v", other)
		}
	}
	// Recorded: the one answer changed, with what the API had said.
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := len(acts)
		mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	if len(acts) != 1 || acts[0].Type != meter.TypeModelProofAct || acts[0].Subject != "throwaway" ||
		!strings.Contains(string(acts[0].Data), `"was":{"5h-utilization":"0.2","status":"allowed"}`) || !strings.Contains(string(acts[0].Data), `"status":"rejected"`) {
		t.Fatalf("recorded: %+v", acts)
	}
	armed = nil
	mu.Unlock()
	// Undone: at the next asking nothing is forged.
	ask()
	if h := answer(); proofs.Forge("throwaway", "platform", "main", "a", "claude-fable-5-2", 200, h) || h.Get(meter.StandingPrefix+"status") != "allowed" {
		t.Fatal("forged after it was undone")
	}
}

// TestR10WhatTheProofSwitchSaysOfItself: armed, it says for whom, until
// when and how it is undone; off, that nothing is changed.
func TestR10WhatTheProofSwitchSaysOfItself(t *testing.T) {
	at := time.Date(2026, 12, 4, 22, 0, 0, 0, time.UTC)
	if l := proofLines(api.ProofNow{}, at); len(l) != 1 || !strings.Contains(l[0], "off") {
		t.Fatalf("off: %v", l)
	}
	l := strings.Join(proofLines(api.ProofNow{By: "agent/platform", Armed: &meter.Proof{Session: "throwaway", Phase: meter.ProofWithheld, Agents: []string{"platform"},
		Armed: at, Until: at.Add(time.Hour), Set: map[string]string{"7d_oi-utilization": "1.02"}}}, at.Add(10*time.Minute)), "\n")
	for _, want := range []string{"armed for throwaway, phase withheld, by agent/platform, until 23:00 UTC (in 50m0s)", "Only a session of platform", "dispatcher account proof off", "anthropic-ratelimit-unified-7d_oi-utilization: 1.02"} {
		if !strings.Contains(l, want) {
			t.Fatalf("missing %q in:\n%s", want, l)
		}
	}
}
