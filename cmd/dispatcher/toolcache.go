package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"carman/internal/toolcache"
)

// The tool cache's job (ADR new-tool-cache): one step of a run, as the
// container it is in may do it. TOOL_CACHE is the values' list, as JSON.
//
//	dispatcher tool-cache fetch --cache DIR --stage DIR
//	dispatcher tool-cache smoke --stage DIR --results DIR
//	dispatcher tool-cache place --cache DIR --stage DIR --results DIR
//
// A tool that fails in fetch or smoke is said and left out, and the step
// ends well so that the next places the others; place ends badly when
// any tool did not get where the values say.
func toolCacheCmd(ctx context.Context, pos []string, flags map[string][]string) error {
	if len(pos) != 1 {
		return errors.New("say: tool-cache fetch|smoke|place --cache DIR --stage DIR --results DIR")
	}
	c, err := toolcache.Parse(os.Getenv("TOOL_CACHE"))
	if err != nil {
		return err
	}
	dir := func(name string) (string, error) {
		d := one(flags, name, "")
		if d == "" {
			return "", fmt.Errorf("tool-cache %s: --%s DIR", pos[0], name)
		}
		return d, nil
	}
	logf := func(format string, args ...any) { fmt.Printf("tool-cache: "+format+"\n", args...) }
	var cache, stage, results string
	for _, need := range map[string][]string{"fetch": {"cache", "stage"}, "smoke": {"stage", "results"}, "place": {"cache", "stage", "results"}}[pos[0]] {
		d, err := dir(need)
		if err != nil {
			return err
		}
		switch need {
		case "cache":
			cache = d
		case "stage":
			stage = d
		case "results":
			results = d
		}
	}
	switch pos[0] {
	case "fetch":
		err = toolcache.Fetch(ctx, c, sourceClient(), cache, stage, time.Now(), logf)
	case "smoke":
		err = toolcache.Smoke(ctx, c, stage, results, time.Minute, logf)
	case "place":
		return toolcache.Place(c, cache, stage, results, time.Now(), logf)
	default:
		return errors.New("say: tool-cache fetch|smoke|place")
	}
	if errors.Is(err, toolcache.ErrTool) {
		logf("%v; the others go on", err)
		return nil
	}
	return err
}
