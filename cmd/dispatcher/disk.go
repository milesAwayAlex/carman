package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"carman/internal/cachetrim"
	"carman/internal/dispatch"
	"carman/internal/dispatch/api"
	"carman/internal/dispatch/disk"
	"carman/internal/dispatch/kube"
)

// diskWatch is the watch of the nodes' free disk space (ADR
// 0124): lines as DISPATCHER_DISK_BELOW names them (25Gi,15Gi),
// read every DISPATCHER_DISK_EVERY (5m) from the kubelets, as the
// dispatcher's account; filesystems with lines of their own as
// DISPATCHER_DISK_FILESYSTEMS names them. A line that is not the last is
// told only after free space has stayed under it for DISPATCHER_DISK_AFTER
// (dispatcher.disk.after, 1h as the chart ships it; unset or 0s: at
// once). Its Log is the caller's to set.
//
// With DISPATCHER_DISK_ADMIT_BELOW (a size; the chart's
// dispatcher.disk.admitBelow, 28Gi as shipped) it also keeps the hold
// under which no new session starts (ADR 0141), on the
// filesystem DISPATCHER_DISK_ADMIT_ON names (dispatcher.disk.admitOn:
// node, image or container; required with it), and under
// DISPATCHER_DISK_ADMIT_INODES_BELOW percent of its inodes free
// (dispatcher.disk.admitInodesBelow, 20; none: the line taken as a
// share). Its gate (NewGate) holds until its first pass.
func diskWatch(getenv func(string) string, client *kube.Client, logger *slog.Logger) (*disk.Watch, error) {
	lines, err := disk.ParseLines(getenv("DISPATCHER_DISK_BELOW"), cachetrim.ParseSize)
	if err != nil {
		return nil, fmt.Errorf("DISPATCHER_DISK_BELOW: %w", err)
	}
	w := &disk.Watch{Below: lines, Logger: logger}
	if admitBelow := getenv("DISPATCHER_DISK_ADMIT_BELOW"); admitBelow != "" {
		n, err := cachetrim.ParseSize(admitBelow)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("DISPATCHER_DISK_ADMIT_BELOW: %q is not a size (28Gi)", admitBelow)
		}
		w.AdmitBelow = uint64(n)
		switch w.AdmitOn = getenv("DISPATCHER_DISK_ADMIT_ON"); w.AdmitOn {
		case "node", "image", "container":
		case "":
			return nil, fmt.Errorf("DISPATCHER_DISK_ADMIT_ON: the hold (DISPATCHER_DISK_ADMIT_BELOW) names no filesystem to read (node, image, container: where sessions' volumes are)")
		default:
			return nil, fmt.Errorf("DISPATCHER_DISK_ADMIT_ON: %q names no filesystem of the kubelet's (node, image, container)", w.AdmitOn)
		}
		if s := getenv("DISPATCHER_DISK_ADMIT_INODES_BELOW"); s != "" {
			p, err := strconv.ParseFloat(strings.TrimSuffix(s, "%"), 64)
			if err != nil || p <= 0 || p >= 100 {
				return nil, fmt.Errorf("DISPATCHER_DISK_ADMIT_INODES_BELOW: %q is not a share of inodes in percent (20)", s)
			}
			w.AdmitInodes = p
		}
	}
	if every := getenv("DISPATCHER_DISK_EVERY"); every != "" {
		if w.Every, err = time.ParseDuration(every); err != nil || w.Every <= 0 {
			return nil, fmt.Errorf("DISPATCHER_DISK_EVERY: %q is not a duration", every)
		}
	}
	if after := getenv("DISPATCHER_DISK_AFTER"); after != "" {
		if w.After, err = time.ParseDuration(after); err != nil || w.After < 0 {
			return nil, fmt.Errorf("DISPATCHER_DISK_AFTER: %q is not a duration (1h)", after)
		}
	}
	if w.Filesystems, err = diskFilesystems(getenv("DISPATCHER_DISK_FILESYSTEMS")); err != nil {
		return nil, err
	}
	if client == nil {
		// Out of a cluster there is nothing to read: told as unread.
		w.Reader = noNodes{}
	} else {
		w.Reader = disk.Kubelet{Client: client}
	}
	if w.AdmitBelow > 0 {
		w.Gate = disk.NewGate()
	}
	return w, nil
}

// diskFilesystems reads DISPATCHER_DISK_FILESYSTEMS, the filesystems with
// lines of their own (the chart's dispatcher.disk.filesystems): entries
// apart by spaces, each NAME:LINES, NAME as the kubelet names it (node,
// image, container), LINES as DISPATCHER_DISK_BELOW writes them. Which
// the hold reads is DISPATCHER_DISK_ADMIT_ON's to say.
func diskFilesystems(spec string) (map[string]disk.Lines, error) {
	out := map[string]disk.Lines{}
	for _, e := range strings.Fields(spec) {
		parts := strings.Split(e, ":")
		if len(parts) != 2 || parts[0] == "" {
			return nil, fmt.Errorf("DISPATCHER_DISK_FILESYSTEMS: %q is not NAME:LINES", e)
		}
		switch parts[0] {
		case "node", "image", "container":
		default:
			return nil, fmt.Errorf("DISPATCHER_DISK_FILESYSTEMS: %q names no filesystem of the kubelet's (node, image, container)", e)
		}
		lines, err := disk.ParseLines(parts[1], cachetrim.ParseSize)
		if err != nil {
			return nil, fmt.Errorf("DISPATCHER_DISK_FILESYSTEMS: %s: %w", parts[0], err)
		}
		out[parts[0]] = disk.Lines{Below: lines}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

type noNodes struct{}

func (noNodes) Read(context.Context) ([]disk.Reading, error) {
	return nil, errors.New("this dispatcher is not in a cluster")
}

// admitDisk is the dispatcher's admission of sessions' pods against the
// disk watch's hold (ADR 0141): the runner's rule, once the
// runner is there; before it, and for what is not a session's, admitted.
func (w *sessionRunning) admitDisk(gate *disk.Gate) dispatch.Admission {
	if w == nil || gate == nil {
		return nil
	}
	return func(ctx context.Context, task dispatch.TaskSpec, _ []dispatch.TaskSpec) (bool, string) {
		r := w.run.Load()
		if r == nil {
			return true, ""
		}
		return r.AdmitDisk(ctx, task, gate)
	}
}

// diskStatus is the hold on new sessions, where one is in force (ADR
// 0141), for dispatcher status: since when, why, and how
// many starts wait for disk. Nothing when none is.
func diskStatus(ctx context.Context, c *api.Client, out io.Writer) {
	line, err := diskHoldLine(ctx, func(typ string, n int) ([]api.Record, error) {
		var rs []api.Record
		err := c.Do(ctx, http.MethodGet, "/v1/events", url.Values{"type": {typ}, "last": {strconv.Itoa(n)}}, nil, &rs)
		return rs, err
	}, func() ([]api.Task, error) {
		var ts []api.Task
		err := c.Do(ctx, http.MethodGet, "/v1/tasks", url.Values{"state": {string(dispatch.Pending)}}, nil, &ts)
		return ts, err
	})
	switch {
	case err != nil:
		fmt.Fprintf(out, "disk: not shown: %v\n", err)
	case line != "":
		fmt.Fprintln(out, line)
	}
}

// diskHoldLine is the hold's line from the log's last disk.held and
// disk.released and the pending tasks; "" when no hold is in force.
func diskHoldLine(_ context.Context, events func(typ string, n int) ([]api.Record, error), pending func() ([]api.Task, error)) (string, error) {
	held, err := events(disk.TypeHeld, 1)
	if err != nil || len(held) == 0 {
		return "", err
	}
	released, err := events(disk.TypeReleased, 1)
	if err != nil {
		return "", err
	}
	h, ok := disk.LastHold(logRecords(held), logRecords(released))
	if !ok {
		return "", nil
	}
	ts, err := pending()
	if err != nil {
		return "", err
	}
	waiting := 0
	for _, t := range ts {
		if t.Reason == string(dispatch.ReasonAdmission) && disk.WaitsForDisk(t.Detail) {
			waiting++
		}
	}
	return disk.HoldLine(h, waiting), nil
}

func logRecords(rs []api.Record) []dispatch.Record {
	out := make([]dispatch.Record, len(rs))
	for i, r := range rs {
		out[i] = dispatch.Record{Seq: r.Seq, Event: r.Event}
	}
	return out
}
