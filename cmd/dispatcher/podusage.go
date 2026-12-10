package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/disk"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/podusage"
)

// podUsageWatch is the record of what the node's pods use (ADR
// new-pod-usage): read every DISPATCHER_USAGE_EVERY (a minute) from the
// kubelets, as the disk watch reads them, with the pods of the
// installation's namespace and of DISPATCHER_USAGE_SANDBOX listed for
// their owners.
func podUsageWatch(getenv func(string) string, store podusage.Store, log podusage.Log, client *kube.Client, logger *slog.Logger) (*podusage.Watch, error) {
	if client == nil {
		return nil, errors.New("this dispatcher is not in a cluster")
	}
	w := &podusage.Watch{Kubelet: disk.Kubelet{Client: client}, Pods: kubePods{client}, Home: client.Namespace,
		Sandbox: getenv("DISPATCHER_USAGE_SANDBOX"), Store: store, Log: log, Logger: logger}
	if v := getenv("DISPATCHER_USAGE_EVERY"); v != "" {
		every, err := time.ParseDuration(v)
		if err != nil || every <= 0 {
			return nil, fmt.Errorf("DISPATCHER_USAGE_EVERY: %q is not a duration", v)
		}
		w.Every = every
	}
	return w, nil
}

// kubePods lists a namespace's pods that have not ended, the
// installation's own by its selector.
type kubePods struct{ c *kube.Client }

func (k kubePods) Pods(ctx context.Context, namespace string) ([]podusage.Pod, error) {
	q := url.Values{"fieldSelector": {"status.phase!=Succeeded,status.phase!=Failed"}}
	if namespace == k.c.Namespace && k.c.Selector != "" {
		q.Set("labelSelector", k.c.Selector)
	}
	return k.list(ctx, namespace, q)
}

// Named lists the pod of the name whatever its phase: by a list, which
// is the only right the sandbox gives.
func (k kubePods) Named(ctx context.Context, namespace, name string) ([]podusage.Pod, error) {
	return k.list(ctx, namespace, url.Values{"fieldSelector": {"metadata.name=" + name}})
}

func (k kubePods) list(ctx context.Context, namespace string, q url.Values) ([]podusage.Pod, error) {
	var list struct {
		Items []podusage.Pod `json:"items"`
	}
	err := k.c.Do(ctx, http.MethodGet, "/api/v1/namespaces/"+url.PathEscape(namespace)+"/pods?"+q.Encode(), nil, &list)
	return list.Items, err
}

const usageUsage = `dispatcher usage pods|pressure|waits [--window 24h | --since TIME [--until TIME]] [--by kind,agent] [--json]

  pods      each kind and agent's pods: memory working set and CPU, median,
            95th percentile and most (--by: kind, agent, namespace, task,
            session, trial, object, pod)
  pressure  each node by hour: CPU, memory and I/O pressure against the
            pods and sessions that ran, CPU and memory used and had
  waits     waits for a place in a pool, for room among an agent's
            sessions, to be scheduled, for a build slot

A window of a day or less is read from each minute's readings, of eight
days or less from five-minute means, and longer from hourly means.`

// usageCmd reads the pods' usage (ADR new-pod-usage).
func usageCmd(ctx context.Context, c *api.Client, pos []string, flags map[string][]string, out io.Writer) error {
	if len(pos) != 1 {
		return errors.New(usageUsage)
	}
	q := url.Values{}
	for _, f := range []string{"window", "since", "until", "by"} {
		if v := flags[f]; len(v) > 0 {
			q.Set(f, v[len(v)-1])
		}
	}
	_, asJSON := flags["json"]
	var v any
	switch pos[0] {
	case "pods":
		v = &podusage.PodsReport{}
	case "pressure":
		v = &podusage.PressureReport{}
	case "waits":
		v = &podusage.WaitsReport{}
	default:
		return errors.New(usageUsage)
	}
	if err := c.Do(ctx, http.MethodGet, "/v1/usage/"+pos[0], q, nil, v); err != nil {
		return err
	}
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	switch r := v.(type) {
	case *podusage.PodsReport:
		writePods(out, *r)
	case *podusage.PressureReport:
		writePressure(out, *r)
	case *podusage.WaitsReport:
		writeWaits(out, *r)
	}
	return nil
}

func usageWindow(since, until time.Time, step int) string {
	from := map[int]string{60: "each minute's readings", 300: "five-minute means", 3600: "hourly means"}[step]
	s := fmt.Sprintf("%s to %s UTC (%s)", since.UTC().Format("2006-01-02 15:04"), until.UTC().Format("2006-01-02 15:04"),
		strings.TrimSuffix(strings.TrimSuffix(until.Sub(since).Round(time.Minute).String(), "0s"), "0m"))
	if from != "" {
		s += ", from " + from
	}
	return s
}

func gib(b float64) string { return fmt.Sprintf("%.2f", b/(1<<30)) }

func writePods(out io.Writer, r podusage.PodsReport) {
	fmt.Fprintf(out, "Pods' memory (working set, GiB) and CPU (cores), %s.\n", usageWindow(r.Since, r.Until, r.Step))
	fmt.Fprintln(out, "p50 and p95 are of the samples (a pod's reading, or its mean over the step); max is the most read.")
	if len(r.Rows) == 0 {
		fmt.Fprintln(out, "Nothing recorded in the window.")
		return
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	var head []string
	for _, b := range r.By {
		head = append(head, strings.ToUpper(b))
	}
	samples := "SAMPLES" // a pod's readings; over a coarser step, its means
	if r.Step > podusage.StepMinute {
		samples = "MEANS"
	}
	fmt.Fprintln(tw, strings.Join(head, "\t")+"\tPODS\t"+samples+"\tMEM p50\tp95\tmax\tCPU p50\tp95\tmax\tOWNER NOT KNOWN")
	for _, row := range r.Rows {
		var cells []string
		for _, b := range r.By {
			v := row.Group[b]
			if v == "" {
				v = "-"
			}
			cells = append(cells, v)
		}
		fmt.Fprintf(tw, "%s\t%d\t%d\t%s\t%s\t%s\t%.2f\t%.2f\t%.2f\t%s\n", strings.Join(cells, "\t"), row.Pods, row.Samples,
			gib(row.MemP50), gib(row.MemP95), gib(row.MemMax), row.CPUP50, row.CPUP95, row.CPUMax, row.Unknown)
	}
	tw.Flush()
}

func writePressure(out io.Writer, r podusage.PressureReport) {
	fmt.Fprintf(out, "Each node by hour, %s.\n", usageWindow(r.Since, r.Until, r.Step))
	fmt.Fprintln(out, "Pressure is the share of the time some task (full: every task) waited for CPU, memory or I/O; means over the hour, the worst minute in brackets.")
	if len(r.Rows) == 0 {
		fmt.Fprintln(out, "Nothing recorded in the window.")
		return
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "HOUR (UTC)\tNODE\tPODS\tSESSIONS\tCPU USED/HAD (MOST)\tCPU SOME\tMEM GiB USED/HAD (MOST)\tLEAST FREE\tMEM SOME\tMEM FULL\tIO SOME\tIO FULL")
	for _, h := range r.Rows {
		fmt.Fprintf(tw, "%s\t%s\t%.1f\t%.1f\t%.1f/%.0f (%.1f)\t%s (%s)\t%s/%s (%s)\t%s\t%s\t%s (%s)\t%s\t%s\n",
			h.Hour.UTC().Format("01-02 15:00"), h.Node, h.Pods, h.Sessions, h.CPU, h.CPUCapacity, h.CPUMax,
			pct(h.CPUSome), pct(h.CPUSomeMax), gib(h.Memory), gib(h.MemoryCapacity), gib(h.MemoryMax), gib(h.MemoryAvailMin),
			pct(h.MemorySome), pct(h.MemoryFull), pct(h.MemoryFullMax), pct(h.IOSome), pct(h.IOFull))
	}
	tw.Flush()
}

// seconds writes a wait for a person.
func seconds(s float64) string {
	d := time.Duration(s * float64(time.Second)).Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
}

func writeWaits(out io.Writer, r podusage.WaitsReport) {
	fmt.Fprintf(out, "Waits, %s.\n\n", usageWindow(r.Since, r.Until, 0))
	fmt.Fprintln(out, "For a place: each start of a dispatcher's task, the time its pool was full; and the whole time it was pending.")
	if len(r.Place) == 0 {
		fmt.Fprintln(out, "  No start recorded its wait in the window.")
	} else {
		tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "  POOL\tSTARTS\tWAITED\tp50\tp95\tmax\tPENDING p50\tp95\tmax")
		for _, p := range r.Place {
			pool := p.Pool
			if pool == "" {
				pool = "(main)"
			}
			fmt.Fprintf(tw, "  %s\t%d\t%d\t%s\t%s\t%s\t%s\t%s\t%s\n", pool, p.N, p.Waited, seconds(p.P50), seconds(p.P95), seconds(p.Max),
				seconds(p.Pending.P50), seconds(p.Pending.P95), seconds(p.Pending.Max))
		}
		tw.Flush()
		if len(r.Longest) > 0 {
			fmt.Fprintln(out, "  The longest:")
			for _, l := range r.Longest {
				fmt.Fprintf(out, "    %s  %s for a place (%s pending), started %s UTC\n", l.Task, seconds(l.Place), seconds(l.Pending),
					l.Started.UTC().Format("01-02 15:04"))
			}
		}
	}
	fmt.Fprintln(out, "\nFor room among an agent's sessions with a pod (sessions.maxLive): each session's first start and each wake; WAITED, a second or more.")
	if len(r.Room) == 0 {
		fmt.Fprintln(out, "  No start or wake recorded its wait in the window.")
	} else {
		tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "  AGENT\tSTARTS\tWAITED\tp50\tp95\tmax")
		for _, a := range r.Room {
			fmt.Fprintf(tw, "  %s\t%d\t%d\t%s\t%s\t%s\n", a.Agent, a.N, a.Waited, seconds(a.P50), seconds(a.P95), seconds(a.Max))
		}
		tw.Flush()
	}
	fmt.Fprintln(out, "\nTo be scheduled: from a pod's making to its scheduling, by kind (to the second, as the API records them).")
	if len(r.Scheduling) == 0 {
		fmt.Fprintln(out, "  No pod recorded in the window.")
	} else {
		tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "  KIND\tPODS\tp50\tp95\tmax")
		for _, w := range r.Scheduling {
			fmt.Fprintf(tw, "  %s\t%d\t%s\t%s\t%s\n", w.Of, w.N, seconds(w.P50), seconds(w.P95), seconds(w.Max))
		}
		tw.Flush()
	}
	if r.NotYet > 0 {
		fmt.Fprintf(out, "  %d made in the window not scheduled when last read (some may be only seconds old).\n", r.NotYet)
	}
	if r.Gone > 0 {
		fmt.Fprintf(out, "  %d made in the window deleted or ended before they were scheduled.\n", r.Gone)
	}
	if len(r.Unscheduled) > 0 {
		fmt.Fprintln(out, "  Not scheduled a minute after they were made (pod.unscheduled), latest first:")
		for _, u := range r.Unscheduled {
			who := u.Owner.Kind
			for _, s := range []string{u.Owner.Agent, u.Owner.Task, u.Owner.Object} {
				if s != "" {
					who += " " + s
				}
			}
			after := "not scheduled since"
			switch {
			case !u.Scheduled.IsZero():
				after = "scheduled after " + seconds(u.Scheduled.Sub(u.Created).Seconds())
			case !u.Gone.IsZero():
				after = "deleted or ended unscheduled after " + seconds(u.Gone.Sub(u.Created).Seconds())
			}
			fmt.Fprintf(out, "    %s %s/%s (%s): %s: %s; %s\n", u.Created.UTC().Format("01-02 15:04"), u.Namespace, u.Pod, who,
				u.Reason, u.Message, after)
		}
	}
	fmt.Fprintln(out, "\nFor a build slot (slot.taken), by what it was for.")
	if r.SlotsTaken == 0 && r.SlotsLeft == 0 {
		fmt.Fprintln(out, "  None recorded in the window.")
		return
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "  WHAT\tSLOTS\tp50\tp95\tmax")
	for _, w := range r.Slots {
		fmt.Fprintf(tw, "  %s\t%d\t%s\t%s\t%s\n", w.Of, w.N, seconds(w.P50), seconds(w.P95), seconds(w.Max))
	}
	tw.Flush()
	if r.SlotsLeft > 0 {
		fmt.Fprintf(out, "  %d gave up waiting (slot.left).\n", r.SlotsLeft)
	}
}
