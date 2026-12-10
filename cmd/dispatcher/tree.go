package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/sharedtree"
)

// The work tree a lifecycle agent's sessions share (ADR
// new-lead-shared-tree): the chart's sharedWork on the agent's entry
// mounts one claim at AGENT_SHARED_WORK in each of its sessions' pods.
// A session makes its task's worktree there with `dispatcher tree add`;
// the supervisor of each of the agent's pods sweeps the worktrees of
// settled tasks at its start and every hour.

const treeUsage = `dispatcher tree add --task ID URL [--sparse DIR,DIR] [--base BRANCH] [--json]
dispatcher tree list [--json]
dispatcher tree sweep [--after 1h] [--keep 2160h]`

// EnvSharedWork names the shared work tree's root in a pod that has one.
const EnvSharedWork = "AGENT_SHARED_WORK"

// Sweep's times, from the environment where the chart sets them.
const (
	envSweepAfter = "AGENT_SHARED_WORK_AFTER"
	envSweepKeep  = "AGENT_SHARED_WORK_KEEP"
)

func treeOf(getenv func(string) string, flags map[string][]string) (*sharedtree.Tree, error) {
	root := one(flags, "root", getenv(EnvSharedWork))
	if root == "" {
		return nil, fmt.Errorf("no shared work tree here (%s): the agent's entry has no sharedWork", EnvSharedWork)
	}
	return &sharedtree.Tree{Root: root}, nil
}

func sweepRules(getenv func(string) string, flags map[string][]string) (sharedtree.Rules, error) {
	var r sharedtree.Rules
	for _, d := range []struct {
		flag, env string
		to        *time.Duration
	}{{"after", envSweepAfter, &r.After}, {"keep", envSweepKeep, &r.Keep}} {
		if v := one(flags, d.flag, getenv(d.env)); v != "" {
			t, err := time.ParseDuration(v)
			if err != nil || t <= 0 {
				return r, fmt.Errorf("--%s (%s): %q is not a duration", d.flag, d.env, v)
			}
			*d.to = t
		}
	}
	return r, nil
}

func treeCmd(ctx context.Context, getenv func(string) string, pos []string, flags map[string][]string, out io.Writer) error {
	if len(pos) == 0 {
		return errors.New(treeUsage)
	}
	tr, err := treeOf(getenv, flags)
	if err != nil {
		return err
	}
	switch pos[0] {
	case "add":
		task := one(flags, "task", "")
		if len(pos) != 2 || task == "" {
			return errors.New(treeUsage)
		}
		var sparse []string
		for _, s := range flags["sparse"] {
			for _, d := range strings.Split(s, ",") {
				if d = strings.TrimSpace(d); d != "" {
					sparse = append(sparse, d)
				}
			}
		}
		a, err := tr.Add(ctx, task, pos[1], sharedtree.AddOptions{Sparse: sparse, Base: one(flags, "base", "")})
		if err != nil {
			return err
		}
		if has(flags, "json") {
			return json.NewEncoder(out).Encode(a)
		}
		how := "there already; its mirror fetched"
		if a.Made {
			how = "made"
		}
		fmt.Fprintf(out, "%s\n  %s, on %s\n", a.Dir, how, a.Branch)
		if a.Cloned {
			fmt.Fprintln(out, "  the mirror was cloned now")
		}
		if a.FetchErr != "" {
			fmt.Fprintf(out, "  the mirror could not be fetched; made from what it had: %s\n", a.FetchErr)
		}
		for _, r := range a.Restored {
			fmt.Fprintf(out, "  put back from the sweep: %s\n", r)
		}
		return nil
	case "list":
		wts, swept, err := tr.List()
		if err != nil {
			return err
		}
		if has(flags, "json") {
			return json.NewEncoder(out).Encode(map[string]any{"worktrees": wts, "swept": swept})
		}
		for _, w := range wts {
			fmt.Fprintf(out, "%s\t%s\t%s\n", w.Task, w.Repo, w.Dir)
		}
		if len(swept) > 0 {
			fmt.Fprintf(out, "swept, kept under %s: %s\n", tr.SweptDir(""), strings.Join(swept, " "))
		}
		return nil
	case "sweep":
		r, err := sweepRules(getenv, flags)
		if err != nil {
			return err
		}
		c, err := client()
		if err != nil {
			return err
		}
		sweepTree(ctx, tr, taskStates(c), r, out)
		return nil
	}
	return errors.New(treeUsage)
}

// taskStates asks the dispatcher of each task as the sweep needs it. A
// pod of the agent reads its agent's tasks; one it may not read is
// answered as not found, and kept.
func taskStates(c *api.Client) func(context.Context, string) (sharedtree.State, error) {
	return func(ctx context.Context, task string) (sharedtree.State, error) {
		var sh records.Shown
		err := c.Do(ctx, http.MethodGet, "/v1/lifecycle/tasks/"+url.PathEscape(task), nil, nil, &sh)
		var refused *api.Refused
		if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
			return sharedtree.State{}, nil
		}
		if err != nil {
			return sharedtree.State{}, err
		}
		return stateOf(sh), nil
	}
}

// stateOf is a shown task as the sweep reads it.
func stateOf(sh records.Shown) sharedtree.State {
	st := sharedtree.State{Known: true, Finished: records.Finished(sh.State), At: sh.Finished}
	st.Live = slices.ContainsFunc(sh.Sessions, func(s records.Session) bool {
		return s.Tier == records.TierPod || s.Tier == records.TierHeld
	})
	return st
}

// sweepTree sweeps once and says what it did; a sweep that removed nothing
// and kept nothing to tell says nothing.
func sweepTree(ctx context.Context, tr *sharedtree.Tree, states func(context.Context, string) (sharedtree.State, error), r sharedtree.Rules, out io.Writer) {
	at := time.Now().UTC().Format("2006-01-02 15:04 UTC")
	res, err := tr.Sweep(ctx, states, r)
	if err != nil {
		fmt.Fprintf(out, "%s tree: the sweep of %s failed: %v\n", at, tr.Root, err)
		return
	}
	if res.Busy {
		fmt.Fprintf(out, "%s tree: another pod sweeps %s now\n", at, tr.Root)
		return
	}
	for _, s := range res.Swept {
		var kept []string
		for repo, k := range s.Repos {
			if len(k.Files) > 0 {
				kept = append(kept, fmt.Sprintf("%s (%s)", repo, strings.Join(k.Files, ", ")))
			}
		}
		slices.Sort(kept)
		line := fmt.Sprintf("%s tree: swept task %s", at, s.Task)
		if len(kept) > 0 {
			line += ", keeping what no remote has under " + tr.SweptDir(s.Task) + ": " + strings.Join(kept, "; ")
		}
		fmt.Fprintln(out, line)
	}
	for _, task := range res.Forgotten {
		fmt.Fprintf(out, "%s tree: what was kept of task %s is forgotten, with its branch\n", at, task)
	}
	for _, e := range res.Errors {
		fmt.Fprintf(out, "%s tree: %v\n", at, e)
	}
	for _, task := range slices.Sorted(maps.Keys(res.Kept)) {
		if why := res.Kept[task]; !strings.HasPrefix(why, "its task is open") && !strings.HasPrefix(why, "its task finished") {
			fmt.Fprintf(out, "%s tree: kept task %s: %s\n", at, task, why)
		}
	}
}

// sweepTreeEvery is the supervisor's: a sweep a minute after the pod's
// start (its first turn goes first) and every hour after, until ctx ends.
func sweepTreeEvery(ctx context.Context, getenv func(string) string, c *api.Client, out io.Writer) {
	tr, err := treeOf(getenv, nil)
	if err != nil {
		return
	}
	r, err := sweepRules(getenv, nil)
	if err != nil {
		fmt.Fprintf(out, "supervise: the shared work tree is not swept: %v\n", err)
		return
	}
	wait := time.Minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if _, err := os.Stat(tr.Root); err == nil {
			sweepTree(ctx, tr, taskStates(c), r, out)
		}
		wait = time.Hour
	}
}
