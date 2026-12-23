package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/meter"
)

// meterCmd runs the egress proxy's meter (ADR 0050), in the proxy's pod:
// the proxy hands it every request to the model's API, with the caller's
// address in a header; it refuses an address that is no agent's pod, puts
// the credential on the rest, and records what each pod used.
//
// From the environment: METER_LISTEN (a socket's path, as the chart gives it; 127.0.0.1:3130 unless set), METER_UPSTREAM
// (https://api.anthropic.com), METER_CREDENTIAL_FILE (the token alone, or
// the whole header value if it starts with "Bearer "; read again when it
// changes), METER_CALLER_HEADER
// (x-egress-caller), METER_IDLE (2m) and METER_LONGEST (5m), how long a
// tally stays open; METER_DRAIN (10s), how long answers under way at its
// end are waited for at most, and METER_DRAIN_LEAST (0s), how long it
// stays whatever is under way (ADR 0178), METER_PROXY_ADMIN, the socket
// where the proxy beside it is told to close each connection as its answer
// ends, METER_READY, the file made once it may be sent requests, and
// METER_FINAL (20s), how long it then tries to
// send what it holds (within the pod's grace period); METER_SHAPES (on: log the names of what passes, never
// values); DISPATCHER_URL and DISPATCHER_TOKEN_FILE, where the records go,
// as this pod. Without a dispatcher the records are only in the log.
// For credentials kept for named agents: METER_KEPT (a JSON list: key,
// host, header, for), METER_KEPT_DIR (/etc/meter/kept, a file for each
// key) and METER_KEPT_SOCKET (/run/meter/kept.sock), where the proxy asks.
// For trials: METER_TRIAL_LISTEN (none), METER_TRIAL_NAMESPACE (the
// sandbox), METER_TRIAL_MODELS (the models a trial may ask for, with
// commas) and METER_TRIAL_REQUESTS (how many requests in a day, all trials).
//
// told ends when the pod is told to end. The meter then hands over to the
// one after it, which has its requests already, and goes on until nothing
// is under way: all it runs beside the requests (which pod has which
// address, the account held, the records) runs until then too.
func meterCmd(told context.Context) error {
	ctx, end := context.WithCancel(context.WithoutCancel(told))
	defer end()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ready := os.Getenv("METER_READY")
	if ready != "" {
		// Of the container before this one, in the same pod.
		if err := os.Remove(ready); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("METER_READY: %w", err)
		}
	}
	listen := envOr("METER_LISTEN", "127.0.0.1:3130")
	up, err := url.Parse(envOr("METER_UPSTREAM", "https://api.anthropic.com"))
	// In the clear only where it is said, for an upstream inside the
	// cluster: a trial's stand-in, or the installation's meter for trials.
	plain := os.Getenv("METER_UPSTREAM_PLAIN") == "on"
	if err != nil || up.Host == "" || (up.Scheme != "https" && !(plain && up.Scheme == "http")) {
		return fmt.Errorf("METER_UPSTREAM is an https address (or http, with METER_UPSTREAM_PLAIN=on, inside the cluster): %q", os.Getenv("METER_UPSTREAM"))
	}
	credFile := os.Getenv("METER_CREDENTIAL_FILE")
	if credFile == "" {
		return errors.New("set METER_CREDENTIAL_FILE")
	}
	idle, err := time.ParseDuration(envOr("METER_IDLE", "2m"))
	if err != nil {
		return fmt.Errorf("METER_IDLE: %w", err)
	}
	longest, err := time.ParseDuration(envOr("METER_LONGEST", "5m"))
	if err != nil {
		return fmt.Errorf("METER_LONGEST: %w", err)
	}
	drain, err := time.ParseDuration(envOr("METER_DRAIN", "10s"))
	if err != nil {
		return fmt.Errorf("METER_DRAIN: %w", err)
	}
	least, err := time.ParseDuration(envOr("METER_DRAIN_LEAST", "0s"))
	if err != nil {
		return fmt.Errorf("METER_DRAIN_LEAST: %w", err)
	}
	final, err := time.ParseDuration(envOr("METER_FINAL", "20s"))
	if err != nil {
		return fmt.Errorf("METER_FINAL: %w", err)
	}

	kc, err := kube.InCluster(os.Getenv("METER_NAMESPACE"))
	if err != nil {
		return err
	}
	addrs := &kube.Addresses{Client: kc, Log: log}
	go addrs.Run(ctx)

	ledger := &meter.Ledger{Idle: idle, Longest: longest}
	host, _ := os.Hostname()
	started := time.Now()
	sender := &meter.Sender{Ledger: ledger, Every: 15 * time.Second, Meter: host, Log: log, Keep: 5000}
	observer := &meter.Observer{Every: 5 * time.Minute}
	if os.Getenv("METER_READINGS") == "off" {
		observer = nil
	}
	budget := &meter.Budget{}
	du, tf := os.Getenv("DISPATCHER_URL"), os.Getenv("DISPATCHER_TOKEN_FILE")
	dispatcher := func() (*api.Client, error) {
		token, err := os.ReadFile(tf)
		if err != nil {
			return nil, err
		}
		return &api.Client{URL: du, Token: strings.TrimSpace(string(token))}, nil
	}
	if du != "" && tf != "" {
		sender.Emit = func(ctx context.Context, r meter.Record) error {
			c, err := dispatcher()
			if err != nil {
				return err
			}
			data, _ := json.Marshal(r)
			subject := r.Agent
			if subject == "" {
				subject = "refused"
			}
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			return c.Do(ctx, http.MethodPost, "/v1/events", nil, api.EmitRequest{
				ID: meter.EventID(r), Type: meter.TypeModelUsage, Subject: subject, Source: "proxy", Time: r.To, Data: data}, nil)
		}
		go readingsLoop(ctx, observer, dispatcher, log)
		go standingLoop(ctx, budget, dispatcher, host, started, log)
	} else {
		log.Warn("no dispatcher: what agents use of the model is recorded in this log only, the account's standing is not recorded, and no agent is held to a budget")
		observer = nil
	}
	// Read again when the cluster swaps the mounted secret: a change of
	// account needs no restart (ADR 0055).
	cred := &meter.CredentialFile{Path: credFile, Log: log}
	if err := cred.Load(); err != nil {
		log.Error("the model's credential cannot be read; refusing requests until it can", "error", err)
	}
	go cred.Run(ctx)

	// Several accounts (ADR 0078): the
	// credentials are the files account.NAME beside the one credential, and
	// the meter chooses among them. It begins on the one the installation
	// had put there.
	var accounts *meter.Accounts
	// The proof switch (ADR 0088): what the dispatcher says is armed, at
	// every asking; nothing armed, it changes no answer.
	var emitter func() (*api.Client, error)
	if du != "" && tf != "" {
		emitter = dispatcher
	}
	proofs, armProof := proofSwitch(ctx, emitter, log)
	// How sessions are bound to accounts (ADR
	// 0088): off, shadow or live.
	binding := envOr("METER_BINDING", "off")
	if mode := os.Getenv("METER_ACCOUNTS"); mode == "on" || mode == "manual" {
		accounts = &meter.Accounts{Dir: filepath.Dir(credFile), Log: log, Manual: mode == "manual"}
		for _, f := range []struct {
			env string
			v   *time.Duration
		}{{"METER_ACCOUNT_HOLD", &accounts.Hold}, {"METER_ACCOUNT_READ", &accounts.Read}} {
			if s := os.Getenv(f.env); s != "" {
				if *f.v, err = time.ParseDuration(s); err != nil || *f.v <= 0 {
					return fmt.Errorf("%s is a duration above nothing: %q", f.env, s)
				}
			}
		}
		if s := os.Getenv("METER_ACCOUNT_CEILING"); s != "" {
			if accounts.Ceiling, err = strconv.ParseFloat(s, 64); err != nil || accounts.Ceiling <= 0 || accounts.Ceiling > 1 {
				return fmt.Errorf("METER_ACCOUNT_CEILING is a share of the five-hour window, above 0 and at most 1: %q", s)
			}
		}
		// The lines at which a week, and a model's own weekly limit, have no
		// room: for a new session, and (METER_LEAVE_FULL) for those bound.
		for _, f := range []struct {
			env, what string
			v         *float64
		}{{"METER_ACCOUNT_FULL", "the seven-day window", &accounts.Full}, {"METER_ACCOUNT_OWN_FULL", "a model's own weekly limit", &accounts.OwnFull}} {
			if s := os.Getenv(f.env); s != "" {
				if *f.v, err = strconv.ParseFloat(s, 64); err != nil || *f.v <= 0 || *f.v > 1 {
					return fmt.Errorf("%s is a share of %s, above 0 and at most 1: %q", f.env, f.what, s)
				}
			}
		}
		if err := accounts.Load(); err != nil {
			log.Error("no account's credential can be read; the one credential is used and nothing is switched", "error", err)
			accounts = nil
		} else {
			if du != "" && tf != "" {
				// Before anything is decided: a switch made at the start
				// is recorded as any other.
				accounts.Switched = func(sw meter.Switch) { go sendSwitch(ctx, dispatcher, sw, log) }
				beginAccounts(told, accounts, cred.Get, func() error {
					return seedAccounts(ctx, accounts, dispatcher, binding, nil, nil, armProof)
				}, 2*time.Second, log)
			} else {
				beginAccounts(ctx, accounts, cred.Get, nil, 0, log)
			}
		}
	}

	proxy := &meter.Proxy{
		Proofs:   proofs,
		Upstream: up,
		// Connect and handshake bounds as the proxy's own clusters'
		// (egress.connectTimeout): a slow way out is waited out, not
		// failed at a few seconds.
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout:   30 * time.Second,
			MaxIdleConnsPerHost:   32,
			IdleConnTimeout:       90 * time.Second,
			DisableCompression:    true,
			ExpectContinueTimeout: time.Second,
		},
		Credential:   cred.Get,
		Identify:     addrs.Lookup,
		CallerHeader: envOr("METER_CALLER_HEADER", "x-egress-caller"),
		Ledger:       ledger,
		Log:          log,
		Shapes:       os.Getenv("METER_SHAPES") == "on",
		Observer:     observer,
		Budget:       budget,
		Accounts:     accounts,
		// The agent that reads each account's standing may name the
		// account its request goes out on.
		ReadingAgent: os.Getenv("METER_READING_AGENT"),
		Sure:         addrs.Sure,
	}
	credential := cred.Get
	// seedBindings, when the bindings' shadow is on, is given what the log
	// holds of the accounts each time the meter asks for it.
	var seedBindings func(meter.Logged)
	var leaving func() []string
	// hurry is told when a session begins to be kept to be compacted: what
	// becomes of its compaction is asked for soon, not at the next round.
	hurry := make(chan struct{}, 1)
	var placing func() meter.Placement
	bindingsDone := make(chan struct{})
	shadowed := false
	if accounts != nil {
		credential = func() (string, error) { _, v, err := accounts.Use(); return v, err }
		if model := os.Getenv("METER_ACCOUNT_READ_MODEL"); model != "" {
			// The probe's answer's status goes on its reading, as an
			// agent's call's does: a reading that says rejected and no
			// status is taken for one answered on extra usage (from before
			// the proxy said its refusals), so that an account not held
			// and past its limit looked answered (slice C8's trial).
			// ReadDue probes and then says what it saw, one account at a
			// time.
			var probed struct {
				sync.Mutex
				code int
			}
			accounts.Probe = func(ctx context.Context, credential string) (meter.LimitInfo, error) {
				li, code, err := probeAccount(ctx, proxy, model, credential)
				probed.Lock()
				probed.code = code
				probed.Unlock()
				return li, err
			}
			accounts.Seen = func(account string, li meter.LimitInfo, at time.Time) {
				probed.Lock()
				code := probed.code
				probed.Unlock()
				observer.Add(probeReading(model, account, li, code, at))
			}
		} else if !accounts.Manual {
			log.Warn("METER_ACCOUNT_READ_MODEL is not set: an account not held is not read, and is known only as it was when last held")
		}
		// Sessions bound to accounts, in shadow (ADR
		// 0088): worked out and recorded, and
		// nothing changed about where a request goes.
		switch mode := binding; {
		case mode == "off":
		case mode != "shadow" && mode != "live":
			return fmt.Errorf("METER_BINDING is off, shadow or live; got %q", mode)
		case mode == "live" && !accounts.Manual:
			return errors.New("METER_BINDING=live needs METER_ACCOUNTS=manual: where the meter's own rules change the account held, sessions are not bound as well")
		case du == "" || tf == "":
			log.Warn("no dispatcher: sessions are not bound to accounts, there being nowhere to keep and record it")
			binding = "off"
		default:
			would := make(chan meter.Would, 256)
			bindings := &meter.Bindings{Names: accounts.Names, Log: log, Ceiling: accounts.Ceiling, Full: accounts.Full, OwnFull: accounts.OwnFull, Live: mode == "live", Wait: true,
				Told: func(w meter.Would) {
					select {
					case would <- w:
					default: // never in a request's way
					}
					if w.Kind == "leaving" {
						select {
						case hurry <- struct{}{}:
						default:
						}
					}
				}}
			// What a new session does about extra usage when every account
			// rests: avoid it (wait on a refused account), or use it.
			switch extra := envOr("METER_EXTRA_USAGE", "avoid"); extra {
			case "avoid":
			case "use":
				bindings.UseExtra = true
			case "compact":
				// As avoid for new sessions; a large session on an account
				// past its limit stays to be compacted before it moves.
				bindings.Compact = true
				if s := os.Getenv("METER_COMPACT_OVER"); s != "" {
					if bindings.CompactOver, err = strconv.ParseInt(s, 10, 64); err != nil || bindings.CompactOver <= 0 {
						return fmt.Errorf("METER_COMPACT_OVER is a count of tokens above nothing: %q", s)
					}
				}
				if s := os.Getenv("METER_COMPACT_WITHIN"); s != "" {
					if bindings.CompactWithin, err = strconv.Atoi(s); err != nil || bindings.CompactWithin <= 0 {
						return fmt.Errorf("METER_COMPACT_WITHIN is a count of requests above nothing: %q", s)
					}
				}
				if s := os.Getenv("METER_COMPACT_WAIT"); s != "" {
					if bindings.CompactWait, err = time.ParseDuration(s); err != nil || bindings.CompactWait <= 0 {
						return fmt.Errorf("METER_COMPACT_WAIT is a duration above nothing: %q", s)
					}
				}
			default:
				return fmt.Errorf("METER_EXTRA_USAGE is avoid, use or compact; got %q", extra)
			}
			// An account at its line (a week at METER_ACCOUNT_FULL, a
			// model's own at METER_ACCOUNT_OWN_FULL) is used up for the
			// sessions bound to it too: they leave it as from one past a
			// limit. On where extra usage is put to compacting, unless said.
			bindings.LeaveFull = bindings.Compact
			// A session of an agent held to an account by name stays, by
			// the proxy's own word now; and one leaves only for an account
			// read within twice readEvery.
			bindings.HeldFor = func(agent string) bool { _, held := accounts.HeldFor(agent); return held }
			if accounts.Read > 0 {
				bindings.Fresh = 2 * accounts.Read
			}
			if s := os.Getenv("METER_LEAVE_FULL"); s != "" {
				if bindings.LeaveFull, err = strconv.ParseBool(s); err != nil {
					return fmt.Errorf("METER_LEAVE_FULL is true or false: %q", s)
				}
			}
			// The rule that orders a new session's accounts (ADR
			// 0109), and the other one recorded beside it.
			switch rule := envOr("METER_PLACEMENT", meter.RuleFiveHourFirst); rule {
			case meter.RuleFiveHourFirst:
			case "shadow":
				bindings.Rule, bindings.Shadow = meter.RuleFiveHourFirst, meter.RuleSoonestReset
			case meter.RuleSoonestReset:
				bindings.Rule, bindings.Shadow = meter.RuleSoonestReset, meter.RuleFiveHourFirst
			default:
				return fmt.Errorf("METER_PLACEMENT is %s, shadow or %s; got %q", meter.RuleFiveHourFirst, meter.RuleSoonestReset, rule)
			}
			for _, n := range strings.Split(os.Getenv("METER_BINDING_ORDER"), ",") {
				if n = strings.TrimSpace(n); n != "" {
					bindings.Order = append(bindings.Order, n)
				}
			}
			every := 5 * time.Minute
			if s := os.Getenv("METER_BINDING_LAPSE"); s != "" {
				if bindings.Lapse, err = time.ParseDuration(s); err != nil || bindings.Lapse <= 0 {
					return fmt.Errorf("METER_BINDING_LAPSE is a duration above nothing: %q", s)
				}
			}
			if s := os.Getenv("METER_BINDING_EVERY"); s != "" {
				if every, err = time.ParseDuration(s); err != nil || every <= 0 {
					return fmt.Errorf("METER_BINDING_EVERY is a duration above nothing: %q", s)
				}
			}
			proxy.Bindings, shadowed = bindings, true
			seedBindings = bindings.Seed
			if bindings.Compact {
				// Compaction at the limit: the dispatcher says whose harness
				// can be asked, and what became of each compaction waited for.
				var askable atomic.Pointer[map[string]bool]
				bindings.CanCompact = func(session, _ string) bool {
					m := askable.Load()
					return m != nil && (*m)[session]
				}
				leaving = bindings.LeavingSessions
				seedBindings = func(l meter.Logged) {
					m := map[string]bool{}
					for _, id := range l.Compactable {
						m[id] = true
					}
					askable.Store(&m)
					bindings.Seed(l)
					for id, state := range l.Compact {
						bindings.Compacted(id, state)
					}
				}
			}
			_ = seedAccounts(ctx, accounts, dispatcher, binding, nil, leaving, seedBindings, armProof)
			if bindings.Live {
				// A person's word on which account to hold is above the
				// bindings: every session comes to it. The word the meter
				// started on too, if it is newer than what the meter before
				// this kept (told while no meter listened).
				accounts.Told = bindings.Gather
				bindings.Gather(accounts.Held(), accounts.HeldAt())
				// The account a new session would be placed on now: what
				// the queue and the admission rule judge.
				placing = bindings.Placement
			}
			go func() {
				defer close(bindingsDone)
				// The account held is heard from the log before what was
				// kept is taken up: the sessions at work are on that one.
				heard := func(ctx context.Context) error {
					return seedAccounts(ctx, accounts, dispatcher, binding, nil, leaving, seedBindings, armProof)
				}
				bindingsLoop(ctx, told, bindings, would, dispatcher, host, every, accounts, heard, log)
			}()
			if bindings.Live {
				log.Info("sessions are bound to accounts: a session's requests go out on its account, and one refused for a limit is sent again on the account it moves to", "order", strings.Join(bindings.Order, ","))
			} else {
				log.Info("sessions are bound to accounts in shadow: what would be done is recorded, and every request goes out as before", "order", strings.Join(bindings.Order, ","))
			}
		}
		if du != "" && tf != "" {
			go func() {
				every := time.Minute
				if accounts.Manual {
					every = 15 * time.Second // told to hold another: followed soon
				}
				if accounts.Read > 0 && accounts.Read < every {
					every = accounts.Read
				}
				for {
					wait := every
					if leaving != nil && len(leaving()) > 0 {
						// A session is kept to be compacted: each request it
						// sends on is paid for, so its compaction is heard soon.
						wait = min(every, 3*time.Second)
					}
					select {
					case <-ctx.Done():
						return
					case <-time.After(wait):
					case <-hurry:
						// A session has just been kept to be compacted: the
						// dispatcher has the record a moment after it is told.
						select {
						case <-ctx.Done():
							return
						case <-time.After(3 * time.Second):
						}
					}
					if seedBindings != nil {
						_ = seedAccounts(ctx, accounts, dispatcher, binding, placing, leaving, seedBindings, armProof)
					} else {
						_ = seedAccounts(ctx, accounts, dispatcher, binding, nil, nil, armProof)
					}
				}
			}()
		}
		go accounts.Run(ctx)
		if accounts.Manual {
			log.Info("the meter holds several accounts for the model and changes account only when told", "held", accounts.Held())
		} else {
			log.Info("the meter holds several accounts for the model and switches between them", "held", accounts.Held())
		}
	}
	// Trials (ADR 0065): a second listener,
	// reached with no proxy in front by agents of trial installations in
	// the sandbox. It serves the model and nothing else, knows a caller by
	// the address its connection comes from, looked up among the sandbox's
	// pods, and passes what the installation allows trials.
	// Nothing here may stop the meter: every agent's way to the model is
	// through it. What is wrong with the trials' settings is said, and the
	// trials' listener is then not there.
	// It answers at once: a request before the pods are listed lists them.
	codex, err := codexProvider(proxy, observer, budget, ledger, addrs, log)
	if err != nil {
		log.Error("the plan's backend is not metered", "error", err)
		codex = nil
	}
	if codex != nil {
		var emitTo func() (*api.Client, error)
		if du != "" && tf != "" {
			emitTo = dispatcher
		}
		if codex.Renew, err = codexRenew(ctx, emitTo, codex.Credential, log); err != nil {
			// Said, and the plan's host metered as before: the renewal
			// renews inside its margin alone.
			log.Error("the renewal is not asked to renew a sign-in the plan's host refuses", "error", err)
		} else {
			go codex.Renew.WatchRenewals(ctx, 10*time.Second)
		}
	}
	ln, loopback, err := meter.ListenAt(listen)
	if err != nil {
		return err
	}
	if loopback {
		log.Warn("the meter listens on an address, not a socket: whatever reaches it there is believed about whose pod asks", "listen", listen)
	}
	servers := []meter.Listener{{Server: &http.Server{Handler: proxy, ReadHeaderTimeout: 30 * time.Second}, Listener: ln}}
	if tl := os.Getenv("METER_TRIAL_LISTEN"); tl != "" {
		var trialDispatcher func() (*api.Client, error)
		if du != "" && tf != "" {
			trialDispatcher = dispatcher
		}
		trial, err := serveTrials(ctx, tl, proxy, codex, credential, ledger, trialDispatcher, host, started, log)
		if err != nil {
			log.Error("no listener for trials", "error", err)
		} else {
			servers = append(servers, trial)
		}
	}
	// Credentials kept for named agents (ADR
	// 0085): the proxy asks here, over a
	// socket only its container shares, whether a request that asks for one
	// comes from a pod of an agent it is kept for. Wrong settings are said
	// and leave no listener: the proxy then refuses every such request, and
	// the model is reached as before.
	if raw := os.Getenv("METER_KEPT"); raw != "" {
		kept, err := meter.ParseKept(raw)
		var kl net.Listener
		if err == nil {
			kl, err = meter.ListenSocket(envOr("METER_KEPT_SOCKET", "/run/meter/kept.sock"))
		}
		if err != nil {
			log.Error("no listener for credentials kept for named agents", "error", err)
		} else {
			keeper := &meter.Keeper{Kept: kept, Dir: envOr("METER_KEPT_DIR", "/etc/meter/kept"), Identify: addrs.Sure, Log: log}
			// Every use on record in the dispatcher's log, written before
			// the credential is put on; with no dispatcher, none is (ADR
			// 0168).
			if du != "" && tf != "" {
				keeper.Record = func(ctx context.Context, typ, id, subject string, at time.Time, v any) error {
					c, err := dispatcher()
					if err != nil {
						return err
					}
					data, _ := json.Marshal(v)
					err = c.Do(ctx, http.MethodPost, "/v1/events", nil, api.EmitRequest{
						ID: id, Type: typ, Subject: subject, Source: "proxy", Time: at, Data: data}, nil)
					// Refused for what it is, it would be refused again: the
					// keeper drops it rather than hold up the line.
					var refused *api.Refused
					if errors.As(err, &refused) && refused.Status/100 == 4 && refused.Status != http.StatusRequestTimeout && refused.Status != http.StatusTooManyRequests {
						return fmt.Errorf("%w: %v", meter.ErrRecordRefused, err)
					}
					return err
				}
			} else {
				log.Error("no dispatcher: a credential kept for named agents is put on no request, since its use cannot be put on record")
			}
			// Its records go on after the listeners have drained, so that
			// an answer the proxy says while they drain is taken, and the
			// meter waits for its last records before it ends.
			kctx, kend := context.WithCancel(context.WithoutCancel(ctx))
			kdone := make(chan struct{})
			go func() { keeper.Run(kctx); close(kdone) }()
			defer func() {
				kend()
				select {
				case <-kdone:
				case <-time.After(10 * time.Second):
				}
			}()
			servers = append(servers, meter.Listener{Server: &http.Server{Handler: keeper, ReadHeaderTimeout: 10 * time.Second}, Listener: kl})
			log.Info("keeping credentials for named agents", "credentials", len(kept))
		}
	}
	// The second provider (ADR 0148, decision 3): the plan's backend Codex
	// asks, at a socket of its own that the proxy hands that host's
	// requests to. What is wrong with its settings is said and leaves no
	// listener: the proxy then refuses the plan's host, and the first
	// provider is reached as before.
	if codex != nil {
		at := envOr("METER_CODEX_LISTEN", "/run/meter/codex.sock")
		cl, err := net.Listener(nil), error(nil)
		if at == strings.TrimPrefix(listen, "unix:") || at == envOr("METER_KEPT_SOCKET", "/run/meter/kept.sock") || at == os.Getenv("METER_TRIAL_LISTEN") {
			// ListenSocket replaces what it finds: never another listener's.
			err = errors.New("METER_CODEX_LISTEN " + at + " is another listener's socket")
		} else {
			cl, err = meter.ListenSocket(at)
		}
		if err != nil {
			log.Error("no listener for the plan's backend", "error", err)
		} else {
			servers = append(servers, meter.Listener{Server: &http.Server{Handler: codex, ReadHeaderTimeout: 30 * time.Second}, Listener: cl})
			log.Info("meter listening for the plan's backend", "provider", meter.ProviderCodex, "upstream", codex.Upstream.Host, "account", codex.Account)
		}
	}
	log.Info("meter listening", "listen", listen, "upstream", up.Host)
	admin := os.Getenv("METER_PROXY_ADMIN")
	go func() {
		if admin != "" {
			// The meter alone may have been started again, after it told the
			// proxy that they end.
			if err := proxyDrains(told, admin, false); err != nil && told.Err() == nil {
				log.Warn("the proxy could not be told to keep its connections", "error", err)
			}
		}
		<-told.Done()
		// The meter after this one decides from here what is no request's
		// own: which account is held, what the dispatcher shows of it, and
		// when the renewal is asked.
		if accounts != nil {
			accounts.End()
		}
		if codex != nil {
			codex.Renew.End()
		}
		if admin != "" {
			if err := proxyDrains(ctx, admin, true); err != nil {
				log.Error("the proxy could not be told to close its connections as their answers end; they are closed when it ends", "error", err)
			}
		}
	}()
	if ready != "" {
		go func() {
			// Bindings first: a session at work goes on on the account it is
			// on. A dispatcher that does not answer (it may be restarting)
			// is not waited for longer than this: the pod before this one
			// serves meanwhile, but there may be none.
			for by := time.Now().Add(readyWithin); proxy.Bindings != nil && !proxy.Bindings.Taken() && time.Now().Before(by) && told.Err() == nil; {
				time.Sleep(100 * time.Millisecond)
			}
			if err := os.WriteFile(ready, nil, 0o600); err != nil {
				log.Error("the pod is not told that the meter may be sent requests", "error", err)
			}
		}()
	}
	// Told to end, it lets the answers under way finish and sends all it
	// holds before it goes.
	err = meter.Serve(told, sender, &meter.Drain{Most: drain, Least: least, Quiet: min(least, 2*time.Second), Log: log}, final, servers...)
	end()
	if shadowed {
		// The bindings' table, kept for the meter that follows.
		select {
		case <-bindingsDone:
		case <-time.After(10 * time.Second):
		}
	}
	log.Info("meter ended")
	return err
}

// readyWithin is how long the meter waits for what the one before it kept
// before it may be sent requests.
const readyWithin = 45 * time.Second

// meterReady is `dispatcher meter ready`, asked by the pod's probe: whether
// the meter in this container may be sent requests (METER_READY is there).
func meterReady() error {
	ready := os.Getenv("METER_READY")
	if ready == "" {
		return errors.New("set METER_READY, the file the meter makes once it may be sent requests")
	}
	if _, err := os.Stat(ready); err != nil {
		return errors.New("the meter is not ready yet")
	}
	return nil
}

// proxyDrains tells the proxy beside the meter, at its administration
// socket, to close each connection once its answer has ended, and to take
// new ones all the same (ADR 0178), or, with none of it, to
// keep them. It is asked again for a while: without it a client goes on
// using its connection to this pod.
func proxyDrains(ctx context.Context, socket string, drains bool) error {
	path := "/healthcheck/ok"
	if drains {
		path = "/healthcheck/fail"
	}
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}}}
	for try := 0; ; try++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://proxy"+path, nil)
		if err != nil {
			return err
		}
		resp, err := c.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			err = fmt.Errorf("the proxy answered %s", resp.Status)
		}
		if try == 9 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// takeUp gives the bindings what the meter before this kept. Where the
// bindings begin to decide (live, and the table was a shadow's or there is
// none), what was kept says where sessions would have been, not where they
// are: the sessions at work, by the records of use and by the shadow's
// table, are bound to the account each is on (the one held, or the one
// held for its agent), and none is moved. Otherwise the table is taken as
// it is, with when each session last asked brought up by the records of
// use; where it is the table of bindings that decided, the sessions at
// work that it does not bind are bound to the account each is on as well
// (live, off for a while, live again: the table's bindings have lapsed).
func takeUp(b *meter.Bindings, kept api.KeptBindings, accounts *meter.Accounts) {
	last := map[string]time.Time{}
	for id, a := range kept.Active {
		last[id] = a.Last
	}
	if !b.Live {
		b.Resume(kept.Table, kept.Since, last, nil)
		return
	}
	on := func(agent string) string {
		if account, ok := accounts.HeldFor(agent); ok {
			return account
		}
		return accounts.Held()
	}
	at := map[string]meter.Adopted{}
	for id, a := range kept.Active {
		at[id] = meter.Adopted{Last: a.Last, Account: on(a.Agent), Agent: a.Agent, Model: a.Model}
	}
	if kept.Table != nil && kept.Table.Live {
		// The table of bindings that decided. A session at work that it
		// does not bind went out as held (it was not bound yet, or the
		// bindings were off since and the table's have lapsed): it is
		// bound where it is.
		b.Resume(kept.Table, kept.Since, last, at)
		return
	}
	also := func(id, agent, model string, when time.Time) {
		a, known := at[id]
		if !known {
			a = meter.Adopted{Account: on(agent), Agent: agent, Model: model}
		}
		if when.After(a.Last) {
			a.Last = when
		}
		at[id] = a
	}
	if kept.Table != nil {
		for _, s := range kept.Table.Bindings {
			also(s.Session, s.Agent, s.Model, s.Last)
		}
	}
	for _, w := range kept.Since {
		if w.Kind == "placed" {
			also(w.Session, w.Agent, w.Model, w.At)
		}
	}
	b.Adopt(at)
}

// takeUpFrom asks the dispatcher for what the meter before this kept and
// takes it up. The log's word on which account is held is heard first: a
// meter that has not heard it holds the account the secret's token names
// (or the first by name), and the sessions at work would be bound to that
// one, which they need not be on.
func takeUpFrom(ctx context.Context, b *meter.Bindings, dispatcher func() (*api.Client, error), accounts *meter.Accounts, heard func(context.Context) error) (seq int64, err error) {
	if heard != nil {
		if err := heard(ctx); err != nil {
			return 0, err
		}
	}
	kept, err := keptBindings(ctx, dispatcher, 0)
	if err != nil {
		return 0, err
	}
	// The reading job's sessions are bound to nothing: each went out on
	// the account it named.
	if reader := os.Getenv("METER_READING_AGENT"); reader != "" {
		for id, a := range kept.Active {
			if a.Agent == reader {
				delete(kept.Active, id)
			}
		}
	}
	takeUp(b, kept, accounts)
	return kept.Seq, nil
}

// keptBindings asks the dispatcher for the table of bindings kept last and
// what was told since; or, with after, what the log has of either past that
// event.
func keptBindings(ctx context.Context, dispatcher func() (*api.Client, error), after int64) (api.KeptBindings, error) {
	var kept api.KeptBindings
	c, err := dispatcher()
	if err != nil {
		return kept, err
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var q url.Values
	if after > 0 {
		q = url.Values{"after": {strconv.FormatInt(after, 10)}}
	}
	return kept, c.Do(cctx, http.MethodGet, "/v1/meter/bindings", q, nil, &kept)
}

// joining is what a meter hears of the one before it, which goes on until
// its answers are done (ADR 0178).
type joining struct {
	host string
	seq  int64 // the last event of the log that was heard
}

// hear gives the bindings what other meters did since, if anything.
func (j *joining) hear(b *meter.Bindings, kept api.KeptBindings) bool {
	j.seq = max(j.seq, kept.Seq)
	t := kept.Table
	if t != nil && t.Meter == j.host {
		t = nil
	}
	told := slices.DeleteFunc(kept.Since, func(w meter.Would) bool { return w.Meter == "" || w.Meter == j.host })
	return (t != nil || len(told) > 0) && b.Join(t, told)
}

// beginAccounts gives the meter the account it begins on (ADR 0078): the
// account held last and each one's standing, by the log (seed); without
// the log, the account a person put there, whose credential is the
// secret's token. That one is taken first, before anything asks which
// account is held: asking chooses the first by name when none is, and
// the log was asked which it holds before the token was looked at, so a
// meter whose log held nothing began on the first by name and not on the
// account it was given (check-switch's step 0).
func beginAccounts(ctx context.Context, accounts *meter.Accounts, token func() (string, error), seed func() error, retry time.Duration, log *slog.Logger) {
	if v, err := token(); err == nil {
		accounts.StartWith(v)
	}
	if seed == nil {
		return
	}
	err := seed()
	// Told which account to hold, it does not begin on another: the
	// network knows a new pod a moment after it starts, so the log is
	// asked for a little while before any call is passed on the account
	// the secret names.
	for try := 0; err != nil && accounts.Manual && try < 15 && ctx.Err() == nil; try++ {
		time.Sleep(retry)
		err = seed()
	}
	if err != nil {
		log.Warn("the accounts' standings could not be read from the dispatcher's log; nothing is switched on what is not known", "error", err)
	}
}

// seedAccounts gives the meter what the dispatcher's log holds of the
// accounts.
func seedAccounts(ctx context.Context, a *meter.Accounts, dispatcher func() (*api.Client, error), binding string, placing func() meter.Placement, leaving func() []string, also ...func(meter.Logged)) error {
	c, err := dispatcher()
	if err != nil {
		return err
	}
	var l meter.Logged
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// It says which accounts it has and which it holds, so that the
	// dispatcher refuses a name it has not and shows what is so.
	// Not once it is told to end: the meter after it says so then, and
	// what the dispatcher shows and judges by is that one's.
	q := url.Values{}
	saying := !a.Ending()
	if saying {
		q.Set("have", strings.Join(a.Names(), ","))
		q.Set("holding", a.Held())
	}
	if saying && binding != "" && binding != "off" {
		q.Set("binding", binding)
	}
	if leaving != nil {
		// The sessions kept on an account to be compacted (ADR 0088): the
		// dispatcher says what became of each one's compaction.
		for _, id := range leaving() {
			q.Add("leaving", id)
		}
	}
	if agent := os.Getenv("METER_READING_AGENT"); saying && agent != "" {
		// A request of this agent goes out on the account it names: the
		// job that reads the accounts asks for each by name.
		q.Set("reading", agent)
	}
	if saying && placing != nil {
		// Where a new session goes, and the models whose session goes elsewhere.
		p := placing()
		q.Set("placing", p.To)
		for m, to := range p.Of {
			q.Add("placing_of", m+"="+to)
		}
		// Every account a new session may be placed on: the queue and the
		// admission rule admit work while one of them has room.
		q.Set("placeable", strings.Join(p.May, ","))
		for m, may := range p.MayOf {
			q.Add("placeable_of", m+"="+strings.Join(may, ","))
		}
		// The models no account has room for by the bindings' rule ("*":
		// a session of any model): the queue holds its items then.
		for _, m := range p.NoRoom {
			q.Add("placeable_none", or(m, "*"))
		}
	}
	if err := c.Do(cctx, http.MethodGet, "/v1/meter/accounts", q, nil, &l); err != nil {
		return err
	}
	a.Seed(l)
	for _, f := range also {
		f(l)
	}
	return nil
}

// bindingsLoop is the shadow of sessions bound to accounts (ADR
// 0088) beside the meter: it takes up the table
// a meter before this kept, records what would have been done as it is
// told, lets bindings lapse, and every few minutes records what went where
// and, when it changed, the table. Nothing here touches a request.
//
// Two meters run while one hands over to the next (ADR 0178). The one told to
// end (told) keeps its table at once, and none after it: the table in the
// log is from then on the next one's. That one has taken up what was kept
// as it started, and hears what the other did since, for as long as it may
// go on.
func bindingsLoop(ctx, told context.Context, b *meter.Bindings, would <-chan meter.Would, dispatcher func() (*api.Client, error), host string, every time.Duration, accounts *meter.Accounts, heard func(context.Context) error, log *slog.Logger) {
	emit := func(typ, subject string, at time.Time, v any) error {
		c, err := dispatcher()
		if err != nil {
			return err
		}
		data, _ := json.Marshal(v)
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		return c.Do(cctx, http.MethodPost, "/v1/events", nil, api.EmitRequest{
			ID: typ + "/" + subject + "/" + at.UTC().Format(time.RFC3339Nano), Type: typ, Subject: subject, Source: "proxy", Time: at, Data: data}, nil)
	}
	// What a meter before this kept is taken up beside this, asked for
	// until the dispatcher answers: until then the bindings decide nothing
	// (every request goes as held) and no table is kept over the one there.
	taken := make(chan int64, 1) // the last event it was taken up from
	go func() {
		wait := 2 * time.Second
		for ctx.Err() == nil {
			seq, err := takeUpFrom(ctx, b, dispatcher, accounts, heard)
			if err == nil {
				taken <- seq
				return
			}
			log.Warn("the bindings a meter before this kept could not be read yet; every request goes out as held until they are", "error", err, "again in", wait)
			select {
			case <-ctx.Done():
			case <-time.After(wait):
			}
			wait = min(2*wait, 30*time.Second)
		}
	}()
	var join *joining // since what was kept was taken up, while another meter may go on
	var joinUntil time.Time
	handed := false
	hear := func() {
		if join == nil || handed {
			return
		}
		kept, err := keptBindings(ctx, dispatcher, join.seq)
		if err != nil {
			log.Warn("what the meter before this did since could not be read yet", "error", err)
			return
		}
		if join.hear(b, kept) {
			log.Info("the bindings of the meter before this, which goes on until its answers are done, are taken in")
		}
		if time.Now().After(joinUntil) {
			join = nil
		}
	}
	keep := func(final bool) {
		if !b.Taken() {
			return // nothing of its own yet, and nothing to put over what was kept
		}
		// What another did since the last hearing goes into the table this
		// one puts over the other's.
		hear()
		now := time.Now()
		if rows := b.TakeTally(); len(rows) > 0 {
			if err := emit(meter.TypeBindingTally, host, now, map[string]any{"meter": host, "to": now, "live": b.Live, "rows": rows}); err != nil {
				log.Warn("what went where, by the bindings in shadow, was not recorded", "error", err)
			}
		}
		if handed {
			return // the next meter's table is the one that is kept
		}
		if t, changed := b.Table(); changed || final {
			t.Meter = host
			if err := emit(meter.TypeBindingTable, host, now, t); err != nil {
				log.Warn("the bindings in shadow were not kept", "error", err)
			}
		}
	}
	sweep, tick := time.NewTicker(time.Minute), time.NewTicker(every)
	defer sweep.Stop()
	defer tick.Stop()
	hearing := time.NewTicker(joinEvery)
	defer hearing.Stop()
	ending := told.Done()
	var pending []meter.Would
	for {
		select {
		case <-ctx.Done():
			// What went where since it was told to end.
			keep(true)
			return
		case <-ending:
			// Told to end: the table as it is, for the meter that follows.
			keep(true)
			handed, ending = true, nil
		case seq := <-taken:
			join, joinUntil = &joining{host: host, seq: seq}, time.Now().Add(joinFor)
		case <-hearing.C:
			hear()
		case w := <-would:
			w.Meter = host
			pending = append(pending, w)
		case <-sweep.C:
			b.Sweep()
		case <-tick.C:
			keep(false)
		}
		if len(pending) > 500 {
			pending = pending[len(pending)-500:]
		}
		for len(pending) > 0 {
			w := pending[0]
			typ, subject := meter.TypeBindingWould, w.Session
			if w.Live {
				typ = meter.TypeBinding
			}
			if subject == "" {
				subject = or(w.From, w.To) // of an account, not a session
			}
			if err := emit(typ, subject+"/"+w.Kind, w.At, w); err != nil {
				log.Warn("what a binding in shadow would have done is not recorded yet", "kind", w.Kind, "error", err)
				break
			}
			pending = pending[1:]
		}
	}
}

// joinEvery is how often a meter that has just started hears what the one
// before it did since, and joinFor for how long: longer than the longest
// drain the chart takes.
const (
	joinEvery = 10 * time.Second
	joinFor   = 25 * time.Minute
)

// probeReading is what a probe of an account says: its standing, and its
// answer's status, so that a refusal (429) is told from an answer on
// extra usage (2xx, rejected) as an agent's call's reading tells it.
func probeReading(model, account string, li meter.LimitInfo, code int, at time.Time) meter.Reading {
	rd := meter.Reading{Model: model, Info: li, Account: account, Agent: "proxy", Seen: at,
		Code: code, Over: code/100 == 2 && li.Status == "rejected"}
	if code == http.StatusTooManyRequests && li.Status == "rejected" {
		// Refused, as an agent's call's reading says it.
		rd.Refused = &meter.Refusal{Limit: li.RateLimitType, ResetsAt: li.ResetsAt, Message: "refused by the model's API (429), as the meter's reading of the account saw it"}
	}
	return rd
}

// probeAccount asks the model one small thing with one account's
// credential, as the agents' calls are made, and reads the answer's
// standing and status. A refusal for a limit is a standing too.
func probeAccount(ctx context.Context, p *meter.Proxy, model, credential string) (meter.LimitInfo, int, error) {
	body, _ := json.Marshal(map[string]any{"model": model, "max_tokens": 1,
		"messages": []map[string]string{{"role": "user", "content": "."}}})
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(p.Upstream.String(), "/")+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return meter.LimitInfo{}, 0, err
	}
	for n, v := range p.Like() {
		req.Header[n] = v
	}
	if req.Header.Get("Anthropic-Version") == "" {
		req.Header.Set("Anthropic-Version", "2023-06-01")
	}
	if req.Header.Get("Anthropic-Beta") == "" {
		// A credential of a plan, not a key, is taken with this.
		req.Header.Set("Anthropic-Beta", envOr("METER_ACCOUNT_READ_BETA", "oauth-2025-04-20"))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", credential)
	resp, err := (&http.Client{Transport: p.Transport}).Do(req)
	if err != nil {
		return meter.LimitInfo{}, 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	li, ok := meter.ReadHeaders(resp.Header)
	if !ok {
		return meter.LimitInfo{}, resp.StatusCode, fmt.Errorf("the answer (%d) said nothing of the account's standing", resp.StatusCode)
	}
	return li, resp.StatusCode, nil
}

// sendSwitch records a switch in the dispatcher's log, which tells the
// owner; it tries for a few minutes, since the readings that follow are
// counted from it.
func sendSwitch(ctx context.Context, dispatcher func() (*api.Client, error), sw meter.Switch, log *slog.Logger) {
	data, _ := json.Marshal(sw)
	for try := 0; try < 20; try++ {
		c, err := dispatcher()
		if err == nil {
			cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			typ, subject := meter.TypeModelAccount, sw.To
			if sw.Model != "" {
				// One model's requests only: the account held is the same.
				typ, subject = meter.TypeModelAccountFor, sw.Model
			}
			err = c.Do(cctx, http.MethodPost, "/v1/events", nil, api.EmitRequest{
				ID:   typ + "/" + subject + "/" + sw.At.UTC().Format(time.RFC3339Nano),
				Type: typ, Subject: subject, Source: "proxy", Time: sw.At, Data: data}, nil)
			cancel()
		}
		if err == nil {
			return
		}
		log.Warn("a change of the model's account not recorded yet", "to", sw.To, "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// readingsLoop sends the readings the answers' headers gave, every few
// seconds, and at once when a status changed. One that cannot be sent is
// tried again, a few dozen at most: a reading is soon stale.
func readingsLoop(ctx context.Context, o *meter.Observer, dispatcher func() (*api.Client, error), log *slog.Logger) {
	if o == nil {
		return
	}
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	var pending []meter.Reading
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-o.Wake():
		}
		pending = append(pending, o.Take()...)
		if len(pending) > 50 {
			pending = pending[len(pending)-50:]
		}
		for len(pending) > 0 {
			if err := sendReading(ctx, dispatcher, pending[0]); err != nil {
				log.Warn("a reading of the account's standing not recorded yet", "model", pending[0].Model, "error", err)
				break
			}
			pending = pending[1:]
		}
	}
}

func sendReading(ctx context.Context, dispatcher func() (*api.Client, error), rd meter.Reading) error {
	c, err := dispatcher()
	if err != nil {
		return err
	}
	data, _ := json.Marshal(rd)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	id := meter.TypeUsageObserved + "/" + rd.Model + "/" + rd.Seen.UTC().Format(time.RFC3339Nano)
	if rd.Provider != "" {
		id = meter.TypeUsageObserved + "/" + rd.Provider + ":" + rd.Model + "/" + rd.Seen.UTC().Format(time.RFC3339Nano)
	}
	return c.Do(ctx, http.MethodPost, "/v1/events", nil, api.EmitRequest{
		ID:   id,
		Type: meter.TypeUsageObserved, Subject: rd.Model, Source: "proxy", Time: rd.Seen, Data: data}, nil)
}

// standingLoop asks the dispatcher for agents' limits and what they used
// by the log, leaving out what this meter counted since it started: at
// once, then every half minute. A meter that restarts takes up the day's
// count from the log; one that cannot ask keeps the standing it had.
func standingLoop(ctx context.Context, b *meter.Budget, dispatcher func() (*api.Client, error), name string, started time.Time, log *slog.Logger) {
	every, err := time.ParseDuration(envOr("METER_STANDING_EVERY", "30s"))
	if err != nil {
		log.Error("METER_STANDING_EVERY is a duration; using 30s", "error", err)
		every = 30 * time.Second
	}
	q := url.Values{"meter": {name}, "since": {started.UTC().Format(time.RFC3339Nano)}}
	failing := false
	for {
		var s meter.Standing
		c, err := dispatcher()
		if err == nil {
			cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err = c.Do(cctx, http.MethodGet, "/v1/meter/standing", q, nil, &s)
			cancel()
		}
		switch {
		case err == nil:
			b.Set(s)
			failing = false
		case !failing && ctx.Err() == nil:
			log.Warn("agents' limits cannot be read from the dispatcher; keeping what was read before", "error", err)
			failing = true
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// serveTrials is the meter's listener for agents of trial installations.
func serveTrials(ctx context.Context, tl string, proxy *meter.Proxy, codex *meter.Codex, credential func() (string, error), ledger *meter.Ledger,
	dispatcher func() (*api.Client, error), name string, started time.Time, log *slog.Logger) (meter.Listener, error) {
	up := proxy.Upstream
	ns := os.Getenv("METER_TRIAL_NAMESPACE")
	if ns == "" {
		return meter.Listener{}, errors.New("METER_TRIAL_LISTEN needs METER_TRIAL_NAMESPACE, where trials stand")
	}
	tkc, err := kube.InCluster(ns)
	if err != nil {
		return meter.Listener{}, err
	}
	taddrs := &kube.Addresses{Client: tkc, Log: log, Trials: true}
	go taddrs.Run(ctx)
	limits := &meter.TrialLimits{Per: 24 * time.Hour}
	for _, m := range strings.Split(os.Getenv("METER_TRIAL_MODELS"), ",") {
		if m = strings.TrimSpace(m); m != "" {
			limits.Models = append(limits.Models, m)
		}
	}
	if _, err := fmt.Sscan(envOr("METER_TRIAL_REQUESTS", "0"), &limits.Requests); err != nil || limits.Requests < 0 {
		return meter.Listener{}, errors.New("METER_TRIAL_REQUESTS is how many requests trials may make in a day, a whole number")
	}
	if _, err := fmt.Sscan(envOr("METER_TRIAL_TOKENS", "4000000"), &limits.Tokens); err != nil || limits.Tokens < 0 {
		return meter.Listener{}, errors.New("METER_TRIAL_TOKENS is how many weighted tokens trials may use in a day, a whole number (0: no limit)")
	}
	// With several accounts a trial's request goes out on the account held
	// for it by name, if one is, and what its answers say of that account's
	// standing is read as any other's.
	trials := &meter.Proxy{Upstream: up, Transport: proxy.Transport, Credential: credential, Identify: taddrs.Lookup,
		CallerHeader: proxy.CallerHeader, Direct: true, Admit: limits.Admit, Spent: limits.Spent, Ledger: ledger, Log: log, Shapes: proxy.Shapes,
		Accounts: proxy.Accounts}
	if proxy.Accounts != nil {
		trials.Observer = proxy.Observer
	}
	ln, err := net.Listen("tcp", tl)
	if err != nil {
		return meter.Listener{}, err
	}
	if dispatcher != nil {
		go trialsLoop(ctx, limits, dispatcher, name, started, log)
	}
	log.Info("meter listening for trials", "listen", tl, "namespace", ns, "models", limits.Models, "requests_a_day", limits.Requests, "tokens_a_day", limits.Tokens)
	var handler http.Handler = trials
	if codex != nil {
		// A trial's Codex asks the plan's backend here too (ADR 0148, A5),
		// its paths under /backend-api/, held to the same limits as the
		// trials' requests of the first provider.
		ct := &meter.Codex{Upstream: codex.Upstream, Transport: codex.Transport, Credential: codex.Credential, Account: codex.Account,
			Identify: taddrs.Lookup, Direct: true, Admit: limits.Admit, Spent: limits.Spent, Ledger: ledger, Log: log, Shapes: codex.Shapes,
			Observer: codex.Observer, Sessions: &meter.CodexSessions{}, Heads: codex.Heads, Renew: codex.Renew}
		handler = meter.Trials(trials, ct)
		log.Info("trials reach the plan's backend at the same listener", "provider", meter.ProviderCodex)
	}
	return meter.Listener{Server: &http.Server{Handler: handler, ReadHeaderTimeout: 30 * time.Second}, Listener: ln}, nil
}

// trialsLoop asks the dispatcher what trials used of the model in the last
// day by the log, leaving out what this meter counted since it started: at
// once, then every minute. A meter that restarts so keeps the trials' cap
// it had; one that cannot ask keeps what it read before.
func trialsLoop(ctx context.Context, l *meter.TrialLimits, dispatcher func() (*api.Client, error), name string, started time.Time, log *slog.Logger) {
	q := url.Values{"meter": {name}, "since": {started.UTC().Format(time.RFC3339Nano)}}
	failing := false
	for {
		var u meter.TrialsUsed
		c, err := dispatcher()
		if err == nil {
			cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err = c.Do(cctx, http.MethodGet, "/v1/meter/trials", q, nil, &u)
			cancel()
		}
		switch {
		case err == nil:
			l.SetLogged(u)
			failing = false
		case !failing && ctx.Err() == nil:
			log.Warn("what trials used before cannot be read from the dispatcher; counting what this meter passed", "error", err)
			failing = true
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

// proofSwitch is the proof switch (ADR 0088) at the meter: the proofs a
// proxy forges by, and what arms them with the dispatcher's word at each
// asking (none: off). Each answer changed is in the log and, where there
// is a dispatcher, an event.
func proofSwitch(ctx context.Context, dispatcher func() (*api.Client, error), log *slog.Logger) (*meter.Proofs, func(meter.Logged)) {
	proofs := &meter.Proofs{}
	proofs.Told = func(act meter.ProofAct) {
		log.Warn("the proof switch changed the standing on an answer", "session", act.Session, "agent", act.Agent, "phase", act.Phase,
			"account", act.Account, "model", act.Model, "was", fmt.Sprint(act.Was), "sent", fmt.Sprint(act.Sent))
		if dispatcher == nil {
			return
		}
		go func() {
			c, err := dispatcher()
			if err != nil {
				return
			}
			data, _ := json.Marshal(act)
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if err := c.Do(cctx, http.MethodPost, "/v1/events", nil, api.EmitRequest{
				ID:   meter.TypeModelProofAct + "/" + act.Session + "/" + act.At.UTC().Format(time.RFC3339Nano),
				Type: meter.TypeModelProofAct, Subject: act.Session, Source: "proxy", Time: act.At, Data: data}, nil); err != nil {
				log.Warn("an answer the proof switch changed could not be recorded", "error", err)
			}
		}()
	}
	var mu sync.Mutex
	var was string
	return proofs, func(l meter.Logged) {
		proofs.Arm(l.Proof)
		now, _ := proofs.Armed()
		mu.Lock()
		defer mu.Unlock()
		if is := now.Session + " " + now.Phase; is != was {
			was = is
			if now.Session == "" {
				log.Warn("the proof switch is off: no answer's standing is changed")
			} else {
				log.Warn("the proof switch is armed: the standing on one session's answers is forged", "session", now.Session, "phase", now.Phase, "agents", strings.Join(now.Agents, ","), "until", now.Until.UTC().Format(time.RFC3339))
			}
		}
	}
}

// codexRenew watches the renewal beside the proxy. The chart gives the
// meter the renewal's account file even with refreshOnRefusal off. Only
// where METER_CODEX_REFRESH_ASK names a file does it ask for an immediate
// renewal (ADR 0155). Trials without a renewal have neither file.
// METER_CODEX_REFRESH_EVERY bounds the asks (a duration, 30m as shipped).
// Each step is recorded in the dispatcher's log where there is one. held
// is the sign-in as the meter holds it now: an ask after which it stays
// the token refused is told (ADR 0169).
func codexRenew(ctx context.Context, dispatcher func() (*api.Client, error), held func() (string, string, error), log *slog.Logger) (*meter.CodexRenew, error) {
	file := os.Getenv("METER_CODEX_REFRESH_ASK")
	if file == "" && os.Getenv("METER_CODEX_ACCOUNT_ID") == "" {
		return nil, nil
	}
	every := meter.CodexRefreshEvery
	if v := os.Getenv("METER_CODEX_REFRESH_EVERY"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Minute {
			return nil, fmt.Errorf("METER_CODEX_REFRESH_EVERY is a duration of a minute or more: %q", v)
		}
		every = d
	}
	if file != "" {
		if fi, err := os.Stat(filepath.Dir(file)); err != nil || !fi.IsDir() {
			return nil, fmt.Errorf("METER_CODEX_REFRESH_ASK %s: its directory is not there", file)
		}
	}
	r := &meter.CodexRenew{AskFile: file, Every: every, Log: log}
	if held != nil {
		r.Token = func() string { t, _, _ := held(); return t }
	}
	if dispatcher != nil {
		r.Emit = func(typ, id string, at time.Time, rec meter.CodexRefusal) {
			// Asked again where the dispatcher does not take it (its ID
			// makes it one event): ten times for a step that is only
			// recorded, and while the meter runs for the refused one, which
			// is the owner's notice, at a wait that doubles to five minutes.
			go func() {
				data, _ := json.Marshal(rec)
				wait := 30 * time.Second
				for try := 0; ; try++ {
					c, err := dispatcher()
					if err == nil {
						cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
						err = c.Do(cctx, http.MethodPost, "/v1/events", nil, api.EmitRequest{
							ID: id, Type: typ, Subject: meter.ProviderCodex, Source: "proxy", Time: at, Data: data}, nil)
						cancel()
					}
					if err == nil {
						return
					}
					told := typ == meter.TypeCodexRefused || typ == meter.TypeCodexUnanswered
					if (try == 9 && !told) || ctx.Err() != nil {
						log.Error("a step of the plan's refused sign-in could not be recorded", "type", typ, "step", rec.Step, "error", err)
						return
					}
					if try == 0 && told {
						log.Error("the owner is not yet told of the plan's refused sign-in: the dispatcher did not take it; asked again", "type", typ, "error", err)
					}
					select {
					case <-ctx.Done():
					case <-time.After(wait):
					}
					wait = min(2*wait, 5*time.Minute)
				}
			}()
		}
	}
	if dispatcher == nil {
		log.Warn("no dispatcher: a renewed sign-in the plan's host refuses too is said in this log alone, and the owner is not told")
	}
	if file != "" {
		log.Info("a sign-in the plan's host refuses is renewed at once", "ask", file, "at_most_every", every.String())
	}
	return r, nil
}

// codexProvider is the meter for the plan's backend Codex asks (ADR 0148,
// decision 3), or nil where METER_CODEX is not on. From the environment:
// METER_CODEX (on), METER_CODEX_UPSTREAM (https://chatgpt.com; http only
// with METER_UPSTREAM_PLAIN, inside the cluster), METER_CODEX_CREDENTIAL
// (the token's file as the renewal writes it, or a file that holds the
// token alone), METER_CODEX_ACCOUNT_ID (the account's id's file, the
// renewal's; none sends none), METER_CODEX_ACCOUNT (the installation's
// label for the account, in the records) and METER_CODEX_LISTEN (the
// socket the proxy asks at, /run/meter/codex.sock).
func codexProvider(proxy *meter.Proxy, observer *meter.Observer, budget *meter.Budget, ledger *meter.Ledger, addrs *kube.Addresses, log *slog.Logger) (*meter.Codex, error) {
	if os.Getenv("METER_CODEX") != "on" {
		return nil, nil
	}
	up, err := url.Parse(envOr("METER_CODEX_UPSTREAM", "https://chatgpt.com"))
	plain := os.Getenv("METER_UPSTREAM_PLAIN") == "on"
	if err != nil || up.Host == "" || (up.Scheme != "https" && !(plain && up.Scheme == "http")) {
		return nil, fmt.Errorf("METER_CODEX_UPSTREAM is an https address (or http, with METER_UPSTREAM_PLAIN=on, inside the cluster): %q", os.Getenv("METER_CODEX_UPSTREAM"))
	}
	file := os.Getenv("METER_CODEX_CREDENTIAL")
	if file == "" {
		return nil, errors.New("METER_CODEX needs METER_CODEX_CREDENTIAL, the file the plan's sign-in is in")
	}
	cred := &meter.CodexCredential{TokenFile: file, AccountFile: os.Getenv("METER_CODEX_ACCOUNT_ID"), Log: log}
	if _, _, err := cred.Get(); err != nil {
		log.Warn("no sign-in for the plan yet: the plan's backend is refused until the renewal has one", "error", err)
	}
	c := &meter.Codex{Upstream: up, Transport: proxy.Transport, Credential: cred.Get, Account: os.Getenv("METER_CODEX_ACCOUNT"),
		Identify: proxy.Identify, CallerHeader: proxy.CallerHeader, Ledger: ledger, Log: log, Shapes: proxy.Shapes,
		Observer: observer, Budget: budget, ReadingAgent: proxy.ReadingAgent, Sure: addrs.Sure, Sessions: &meter.CodexSessions{},
		Heads: &meter.CodexHeads{}}
	cred.Renewed = func() { c.Renew.Renewed() }
	return c, nil
}
