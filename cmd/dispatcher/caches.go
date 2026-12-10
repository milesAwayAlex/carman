package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"carman/internal/cachetrim"
)

// The regenerable caches of an agent's pod held to a size (ADR
// new-disk-guard): the chart's agent.caches as AGENT_CACHE_BOUND,
// AGENT_CACHE_KEEP and AGENT_CACHE_EVERY. A standing agent's pod runs
// `dispatcher caches trim --every` beside its sessions (agent-session); a
// lifecycle session's pod trims in its supervisor, on the caches its
// sessions share.

type cacheSettings struct {
	rules cachetrim.Rules
	every time.Duration
	// shared are the directories of caches the platform mounts for pods
	// to share, where a cache may be beside the home.
	shared []string
}

// cacheSettingsOf reads the settings from the environment, and flags over
// them; a bound of none (unset) is no trim at all.
func cacheSettingsOf(getenv func(string) string, flags map[string][]string) (cacheSettings, bool, error) {
	val := func(flag, env string) string {
		if v := flags[flag]; len(v) > 0 {
			return v[len(v)-1]
		}
		return getenv(env)
	}
	var s cacheSettings
	bound := val("bound", "AGENT_CACHE_BOUND")
	if bound == "" {
		return s, false, nil
	}
	b, err := cachetrim.ParseSize(bound)
	if err != nil || b <= 0 {
		return s, false, fmt.Errorf("the caches' bound: %q is not a size", bound)
	}
	s.rules.Bound = b
	s.rules.Keep, s.every = time.Hour, time.Hour
	for _, d := range []struct {
		flag, env string
		to        *time.Duration
	}{{"keep", "AGENT_CACHE_KEEP", &s.rules.Keep}, {"every", "AGENT_CACHE_EVERY", &s.every}} {
		if v := val(d.flag, d.env); v != "" {
			t, err := time.ParseDuration(v)
			if err != nil || t <= 0 {
				return s, false, fmt.Errorf("%s: %q is not a duration", d.env, v)
			}
			*d.to = t
		}
	}
	return s, true, nil
}

// cachesCmd: dispatcher caches trim [--bound SIZE] [--keep D] [--every D]
// [--loop]. Once, or with --loop every D until it is ended.
func cachesCmd(ctx context.Context, getenv func(string) string, pos []string, flags map[string][]string, out io.Writer) error {
	if len(pos) != 1 || pos[0] != "trim" {
		return fmt.Errorf("dispatcher caches trim [--bound SIZE] [--keep 1h] [--every 1h --loop]")
	}
	s, on, err := cacheSettingsOf(getenv, flags)
	if err != nil {
		return err
	}
	if !on {
		fmt.Fprintln(out, "caches: no bound (AGENT_CACHE_BOUND, or --bound): nothing to trim")
		return nil
	}
	if len(flags["loop"]) == 0 {
		trimCaches(getenv, s, out)
		return nil
	}
	trimCachesEvery(ctx, getenv, s, out)
	return nil
}

// trimCachesEvery trims at once and then every s.every, until ctx ends.
func trimCachesEvery(ctx context.Context, getenv func(string) string, s cacheSettings, out io.Writer) {
	for {
		trimCaches(getenv, s, out)
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.every):
		}
	}
}

// trimCaches trims each cache of the pod that is over the bound, and says
// what it did; a cache under it is not mentioned.
func trimCaches(getenv func(string) string, s cacheSettings, out io.Writer) {
	r := s.rules
	if r.Busy == nil {
		r.Busy = cachetrim.Running("/proc")
	}
	at := time.Now().UTC().Format("2006-01-02 15:04 UTC")
	for _, c := range cachetrim.Find(getenv, s.shared...) {
		res, err := cachetrim.Trim(c, r)
		if err != nil {
			fmt.Fprintf(out, "%s caches: %s %s: %v\n", at, c.Kind, c.Dir, err)
			continue
		}
		if res.Before <= r.Bound {
			continue
		}
		line := fmt.Sprintf("%s caches: %s %s: %s, over the bound of %s", at, c.Kind, c.Dir, cachetrim.Human(res.Before), cachetrim.Human(r.Bound))
		switch {
		case res.Skipped != "":
			line += "; not trimmed now: " + res.Skipped
		default:
			line += fmt.Sprintf("; removed %d (%s), now %s", res.Removed, cachetrim.Human(res.Freed), cachetrim.Human(res.After))
			if res.Pending > 0 {
				line += fmt.Sprintf(", and %s goes at a pass after %s", cachetrim.Human(res.Pending), r.Keep)
			}
			if res.Short {
				line += fmt.Sprintf("; still over it: the rest was used or written within %s", r.Keep)
			}
		}
		fmt.Fprintln(out, line)
	}
}
