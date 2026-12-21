package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/budget"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/owners"
)

const taskUsage = `dispatcher task create 'TITLE' --done 'HOW IT IS KNOWN DONE' [--brief 'TEXT'|-] [--brief-file FILE] [--agent A] [--tier T|--model M] [--fixed-tier]
                     [--effort LEVEL] [--budget TOKENS] [--deadline 2h|TIME] [--parent ID] [--top]
                     [--scope repo:HOST/OWNER/NAME]   (the repository its memory is about; a child takes its parent's)
                     [--follows ID]   (new work on a finished task: a new task that follows it)
                     (--agent: an agent's task is for itself, or an agent whose writtenBy names it;
                      no --budget: anyone's but the owner's gets sessions.messageBudget, or within its parent's)
dispatcher task create 'DECIDE: QUESTION' --decide --brief-file FILE   (a child on the strongest model, given what you gathered)
dispatcher task list [--since 72h] [--json]
dispatcher task show ID [--json]
dispatcher task cancel ID ['WHY']
dispatcher task settle ID collect|cancel|hand ['NOTE']
dispatcher task finish ID done|failed 'FIRST LINE' [--report FILE|-] [--link URL]...
dispatcher task progress ID 'LINE'
dispatcher task state ID open|waiting|escalated ['WHAT']
dispatcher task handover ID --file FILE|- [--tier T]   (or the hand-over as words; --tier: the next session
                     starts on that tier, and its harness, with what a hand-over carries)
dispatcher task move ID --tier T 'WHY'   (the owner, a parent's session or the session that made it: its session,
                     which cannot hand over, ends; the next starts on T with a hand-over the platform makes)
dispatcher task extend ID [--budget TOKENS] [--deadline 2h|TIME] [--children N] [--strongest N]
                     (the owner; a parent's session for its child, from its own remainder;
                      the agent that made a top-level task, a budget within its addsBudget or a deadline)
dispatcher task ask ID [--budget TOKENS] [--deadline 2h|TIME] [--children N] [--strongest N] 'WHAT IS DONE, WHAT IS LEFT, WHY'
                     (its own session: to its parent's session, or the owner)
A finished task is not reopened: a message to its session is a follow-up,
answered with the task left finished (dispatch send session/ID 'QUESTION').`

// taskCmd is `dispatcher task ...`: the session lifecycle's tasks (ADR
// 0099).
func taskCmd(ctx context.Context, c *api.Client, pos []string, flags map[string][]string, out io.Writer) error {
	cmd := "list"
	if len(pos) > 0 {
		cmd, pos = pos[0], pos[1:]
	}
	need := func(n int) error {
		if len(pos) < n {
			return errors.New("say:\n" + taskUsage)
		}
		return nil
	}
	_, asJSON := flags["json"]
	change := func(id string, ch api.TaskChange) error {
		ch.Session = session(flags)
		// A finish is answered with what the task's sessions left in the
		// sandbox, beside the task (ADR 0130).
		var t api.Finished
		if err := c.Do(ctx, http.MethodPost, "/v1/lifecycle/tasks/"+url.PathEscape(id), nil, ch, &t); err != nil {
			return err
		}
		fmt.Fprintln(out, taskLine(t.Task, time.Now()))
		printLeft(out, t.Sandbox)
		return nil
	}
	switch cmd {
	case "list":
		q := url.Values{"since": {one(flags, "since", "72h")}}
		var trees []records.Node
		err := c.Do(ctx, http.MethodGet, "/v1/lifecycle/tasks", q, nil, &trees)
		if has(flags, "items") {
			// The owner's view (carman queue): the tasks, where there are
			// any, and the owner's list.
			// A dispatcher that keeps none, or one from before them (no
			// such route), shows the list alone.
			if err != nil && !strings.Contains(err.Error(), "no lifecycle tasks") && !strings.Contains(err.Error(), "404") {
				return err
			}
			if err == nil {
				printTrees(out, trees, time.Now())
				fmt.Fprintln(out)
			}
			var v budget.View
			if err := c.Do(ctx, http.MethodGet, "/v1/budget/priorities", nil, nil, &v); err != nil {
				return err
			}
			printPriorities(v)
			return nil
		}
		if err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(out).Encode(trees)
		}
		printTrees(out, trees, time.Now())
		return nil
	case "show":
		if err := need(1); err != nil {
			return err
		}
		var sh records.Shown
		if err := c.Do(ctx, http.MethodGet, "/v1/lifecycle/tasks/"+url.PathEscape(pos[0]), nil, nil, &sh); err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(out).Encode(sh)
		}
		printShown(out, sh, time.Now())
		return nil
	case "create":
		if err := need(1); err != nil {
			return err
		}
		in := records.NewTask{Title: strings.Join(pos, " "), Done: one(flags, "done", ""), Agent: one(flags, "agent", ""),
			Model: one(flags, "model", ""), Effort: one(flags, "effort", ""), Tier: one(flags, "tier", ""), Parent: one(flags, "parent", ""),
			FixedTier: has(flags, "fixed-tier"), Top: has(flags, "top"), Decide: has(flags, "decide"), Session: session(flags), Follows: one(flags, "follows", ""), Scope: one(flags, "scope", "")}
		if b := one(flags, "brief", ""); b != "" {
			var err error
			if in.Brief, err = text([]string{b}); err != nil {
				return err
			}
		}
		if f := one(flags, "brief-file", ""); f != "" {
			b, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			in.Brief = string(b)
		}
		if b := one(flags, "budget", ""); b != "" {
			n, err := parseTokens(b)
			if err != nil {
				return err
			}
			in.Budget = n
		}
		if d := one(flags, "deadline", ""); d != "" {
			t, err := parseWhen(d, time.Now())
			if err != nil {
				return err
			}
			in.Deadline = t
		}
		var t records.Task
		if err := c.Do(ctx, http.MethodPost, "/v1/lifecycle/tasks", nil, in, &t); err != nil {
			return err
		}
		fmt.Fprintln(out, taskLine(t, time.Now()))
		return nil
	case "cancel":
		if err := need(1); err != nil {
			return err
		}
		return change(pos[0], api.TaskChange{Action: "cancel", Words: strings.Join(pos[1:], " ")})
	case "settle":
		if err := need(2); err != nil {
			return err
		}
		return change(pos[0], api.TaskChange{Action: "settle", How: pos[1], Words: strings.Join(pos[2:], " ")})
	case "finish":
		if err := need(3); err != nil {
			return err
		}
		r := records.Result{First: strings.Join(pos[2:], " "), Links: flags["link"]}
		if f := one(flags, "report", ""); f != "" {
			var b []byte
			var err error
			if f == "-" {
				b, err = io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
			} else {
				b, err = os.ReadFile(f)
			}
			if err != nil {
				return err
			}
			r.Report = string(b)
		}
		return change(pos[0], api.TaskChange{Action: "finish", State: pos[1], Result: &r})
	case "progress":
		if err := need(2); err != nil {
			return err
		}
		return change(pos[0], api.TaskChange{Action: "progress", Words: strings.Join(pos[1:], " ")})
	case "state":
		if err := need(2); err != nil {
			return err
		}
		return change(pos[0], api.TaskChange{Action: "state", State: pos[1], Words: strings.Join(pos[2:], " ")})
	case "handover":
		if err := need(1); err != nil {
			return err
		}
		words := strings.Join(pos[1:], " ")
		if f := one(flags, "file", ""); f != "" {
			var b []byte
			var err error
			if f == "-" {
				b, err = io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
			} else {
				b, err = os.ReadFile(f)
			}
			if err != nil {
				return err
			}
			words = string(b)
		}
		if err := change(pos[0], api.TaskChange{Action: "handover", Words: words, Tier: one(flags, "tier", "")}); err != nil {
			return err
		}
		// The pod's supervisor ends the pod after this turn, not after its
		// grace: the session has ended, and the next waits for its volume.
		supervisorEnded(session(flags))
		fmt.Fprintln(out, "This session has ended: end your turn now; the next session starts on its volume once this pod has gone.")
		return nil
	case "move":
		if err := need(2); err != nil {
			return err
		}
		tier := one(flags, "tier", "")
		if tier == "" {
			return errors.New("say the tier the task is moved to: dispatcher task move ID --tier T 'WHY'")
		}
		return change(pos[0], api.TaskChange{Action: "move", Tier: tier, Words: strings.Join(pos[1:], " ")})
	case "reopen":
		return errors.New("a finished task is not reopened: a message to its session is a follow-up, answered with the task left finished (dispatcher send session/ID 'QUESTION'); new work is a new task that follows it (dispatcher task create 'TITLE' --follows ID ...)")
	case "extend", "ask":
		if err := need(1); err != nil {
			return err
		}
		ch := api.TaskChange{Action: cmd}
		if cmd == "ask" {
			ch.Words = strings.Join(pos[1:], " ")
		}
		for name, n := range map[string]*int{"children": &ch.Children, "strongest": &ch.Hard} {
			if v := one(flags, name, ""); v != "" {
				x, err := strconv.Atoi(v)
				if err != nil || x < 1 {
					return fmt.Errorf("--%s is a whole number from 1", name)
				}
				*n = x
			}
		}
		if b := one(flags, "budget", ""); b != "" {
			n, err := parseTokens(b)
			if err != nil {
				return err
			}
			ch.Budget = n
		}
		if d := one(flags, "deadline", ""); d != "" {
			t, err := parseWhen(d, time.Now())
			if err != nil {
				return err
			}
			ch.Deadline = t
		}
		if cmd == "ask" {
			ch.Session = session(flags)
			var a api.Asked
			if err := c.Do(ctx, http.MethodPost, "/v1/lifecycle/tasks/"+url.PathEscape(pos[0]), nil, ch, &a); err != nil {
				return err
			}
			if a.Held != "" {
				fmt.Fprintf(out, "Asked %s, but the message is held, and %s is not told until it is lifted: %s\nGo on with what you can meanwhile; if it cannot wait, tell the owner.\n", a.To, a.To, a.Held)
				return nil
			}
			fmt.Fprintf(out, "Asked %s. Go on with what you can meanwhile; the answer comes as a message (a grant also as the task's new limits).\n", a.To)
			return nil
		}
		ch.Session = session(flags)
		var e api.Extended
		if err := c.Do(ctx, http.MethodPost, "/v1/lifecycle/tasks/"+url.PathEscape(pos[0]), nil, ch, &e); err != nil {
			return err
		}
		fmt.Fprintln(out, taskLine(e.Task, time.Now()))
		if e.Held != "" {
			fmt.Fprintf(out, "Given, but the message that tells its session is held, and it is not told until that is lifted: %s\n", e.Held)
		}
		return nil
	}
	return errors.New("say:\n" + taskUsage)
}

// parseWhen reads a duration from now (2h) or a time (RFC 3339).
func parseWhen(s string, now time.Time) (time.Time, error) {
	if d, err := time.ParseDuration(s); err == nil {
		return now.Add(d), nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("a deadline is a duration from now (2h) or a time (2026-12-06T09:00:00Z)")
	}
	return t, nil
}

// age says a duration short: 40s, 12m, 3h, 2d.
func ageShort(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// taskLine is a task in one line, as a command that changed it says.
func taskLine(t records.Task, now time.Time) string {
	s := fmt.Sprintf("%s %s: %s (agent %s", t.ID, t.State, t.Title, t.Agent)
	if t.Parent != "" {
		s += ", child of " + t.Parent
	}
	if t.Settled != "" {
		s += ", " + t.Settled
	}
	s += ")"
	if t.Waits != "" {
		s += " waits: " + t.Waits
	}
	if t.Result != nil {
		s += " result: " + t.Result.First
	}
	if len(t.Sessions) > 0 {
		s += " session " + t.Sessions[len(t.Sessions)-1]
	}
	return s
}

// waitsOn says what a task waits on, or where it is.
func waitsOn(n records.Node, now time.Time) string {
	switch {
	case records.Finished(n.State):
		if n.Result != nil {
			return n.Result.First
		}
		return ""
	case n.Waits != "":
		return "waits: " + n.Waits
	case n.Latest != nil && !n.Latest.DiskSince.IsZero() && n.Latest.Ended.IsZero():
		// Its session's start, held for disk (ADR 0141).
		return "waits " + runner.DiskWaitWords(n.Latest.DiskSince)
	case n.Stalled:
		return "stalled: nothing for " + ageShort(now.Sub(lastHappened(n)))
	case n.ChildrenTotal > n.ChildrenDone:
		return fmt.Sprintf("children: %d running", n.ChildrenTotal-n.ChildrenDone)
	case n.Latest != nil && n.Latest.Activity == records.Turn:
		return "a turn runs"
	case n.Latest != nil:
		return "idle, " + n.Latest.Tier
	}
	return "no session"
}

func lastHappened(n records.Node) time.Time {
	last := n.Changed
	if n.Latest != nil && n.Latest.LastRequest.After(last) {
		last = n.Latest.LastRequest
	}
	return last
}

// printTrees is the owner's view of the tasks: each tree, the most urgent
// first, one line a task and its progress under it.
func printTrees(w io.Writer, trees []records.Node, now time.Time) {
	if len(trees) == 0 {
		fmt.Fprintln(w, "No tasks.")
		return
	}
	var walk func(n records.Node, indent string)
	walk = func(n records.Node, indent string) {
		state := strings.ToUpper(n.State)
		if n.Stalled {
			state = "STALLED"
		}
		parts := []string{n.Agent, ageShort(now.Sub(n.Created)) + " old"}
		if n.Latest != nil {
			tier := n.Latest.Tier
			if n.Latest.Activity == records.Turn {
				tier += ", a turn"
			}
			if v := volumeOnNode(*n.Latest); v != "" {
				tier += ", " + v
			}
			if n.Latest.Seq > 1 {
				tier = fmt.Sprintf("session %d, %s", n.Latest.Seq, tier)
			}
			parts = append(parts, tier)
		}
		if n.ChildrenTotal > 0 {
			parts = append(parts, fmt.Sprintf("children %d/%d", n.ChildrenDone, n.ChildrenTotal))
		}
		parts = append(parts, tokenCount(n.TreeUsage)+" tokens")
		fmt.Fprintf(w, "%s%-9s %s %s\n", indent, state, n.ID, n.Title)
		fmt.Fprintf(w, "%s          %s; %s\n", indent, strings.Join(parts, ", "), waitsOn(n, now))
		if n.Progress != "" && !records.Finished(n.State) {
			fmt.Fprintf(w, "%s          progress: %s\n", indent, n.Progress)
		}
		for _, k := range n.Children {
			walk(k, indent+"  ")
		}
	}
	for _, n := range trees {
		walk(n, "")
	}
}

func printShown(w io.Writer, sh records.Shown, now time.Time) {
	t := sh.Task
	fmt.Fprintf(w, "%s %s: %s\n", t.ID, t.State, t.Title)
	fmt.Fprintf(w, "  agent %s", t.Agent)
	if t.Model != "" {
		fmt.Fprintf(w, ", model %s", t.Model)
	}
	if t.Effort != "" {
		fmt.Fprintf(w, ", effort %s", t.Effort)
	}
	if t.Split != nil {
		fmt.Fprintf(w, ", %s", t.Split)
	} else if t.TierAsked != "" {
		fmt.Fprintf(w, ", tier %s", t.TierAsked)
	}
	if t.HarnessName != "" && t.HarnessName != "claude" {
		// The first harness is not said (ADR 0148).
		fmt.Fprintf(w, ", harness %s", t.HarnessName)
	}
	if t.Scope != "" {
		fmt.Fprintf(w, ", scope %s", t.Scope)
	}
	fmt.Fprintf(w, "; made by %s", t.Creator)
	if t.CreatorSession != "" {
		fmt.Fprintf(w, " (session %s)", t.CreatorSession)
	}
	if t.OnBehalf != "" && t.OnBehalf != t.Creator {
		fmt.Fprintf(w, " on behalf of %s", t.OnBehalf)
	}
	if t.AddedBy != "" {
		// An item an agent added: its request, not the owner's word (ADR 0117).
		fmt.Fprintf(w, "; an item added by %s", t.AddedBy)
		if t.AddedSession != "" {
			fmt.Fprintf(w, " (session %s)", t.AddedSession)
		}
	}
	fmt.Fprintf(w, ", %s ago\n", ageShort(now.Sub(t.Created)))
	// Whose words it traces to (ADR 0127).
	if t.Request != nil {
		fmt.Fprintf(w, "  request from %s\n", t.Request.Words(now))
	} else {
		fmt.Fprintf(w, "  request from unknown (made before requests were recorded)\n")
	}
	if t.Parent != "" {
		fmt.Fprintf(w, "  child of %s (depth %d)", t.Parent, t.Depth)
		if t.Settled != "" {
			fmt.Fprintf(w, ", %s", t.Settled)
		}
		fmt.Fprintln(w)
	}
	if t.Follows != "" {
		fmt.Fprintf(w, "  follows %s\n", t.Follows)
	}
	fmt.Fprintf(w, "  used %s tokens (%s with its children)", tokenCount(t.Usage), tokenCount(sh.TreeUsage))
	if t.Budget > 0 {
		fmt.Fprintf(w, " of a budget of %s", tokenCount(t.Budget))
	}
	if !t.Deadline.IsZero() {
		fmt.Fprintf(w, "; deadline %s", t.Deadline.Format(time.RFC3339))
	} else if t.RunFor > 0 {
		// A schedule's routine not begun: its time runs from its start.
		fmt.Fprintf(w, "; %s from its session's start", t.RunFor)
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "  done when: %s\n", t.Done)
	if w2 := waitsOn(sh.Node, now); w2 != "" {
		fmt.Fprintf(w, "  now: %s\n", w2)
	}
	if t.Progress != "" {
		fmt.Fprintf(w, "  progress: %s\n", t.Progress)
	}
	if t.Brief != "" {
		fmt.Fprintf(w, "  brief:\n    %s\n", strings.ReplaceAll(strings.TrimSpace(t.Brief), "\n", "\n    "))
	}
	if r := t.Result; r != nil {
		fmt.Fprintf(w, "  result: %s\n", r.First)
		for _, l := range r.Links {
			fmt.Fprintf(w, "    %s\n", l)
		}
		if r.Report != "" {
			fmt.Fprintf(w, "  report:\n    %s\n", strings.ReplaceAll(strings.TrimSpace(r.Report), "\n", "\n    "))
		}
	}
	for _, k := range sh.Children {
		fmt.Fprintf(w, "  child %s %s: %s", k.ID, k.State, k.Title)
		if k.Settled != "" {
			fmt.Fprintf(w, " (%s)", k.Settled)
		}
		fmt.Fprintln(w)
	}
	for _, s := range sh.Sessions {
		fmt.Fprintf(w, "  session %d %s: %s, %s", s.Seq, s.ID, s.Tier, s.Activity)
		if !s.LastRequest.IsZero() {
			fmt.Fprintf(w, ", last asked %s ago with a prompt of %s", ageShort(now.Sub(s.LastRequest)), tokenCount(s.PromptTokens))
		}
		if s.Profile.Model != "" {
			fmt.Fprintf(w, ", on %s", s.Profile.Model)
		}
		if p := s.Profile; p.TierAnswered != "" {
			fmt.Fprintf(w, " (tier %s, asked %s)", p.TierAnswered, p.TierAsked)
		}
		if h := s.Profile.HarnessName; h != "" && h != "claude" {
			fmt.Fprintf(w, ", harness %s", h)
		}
		if s.Compactions > 0 {
			fmt.Fprintf(w, ", compacted %d times", s.Compactions)
		}
		if v := volumeOnNode(s); v != "" {
			fmt.Fprintf(w, ", %s (as its pod ended %s ago)", v, ageShort(now.Sub(s.VolumeMeasured)))
		}
		if !s.DiskSince.IsZero() && s.Ended.IsZero() {
			fmt.Fprintf(w, ", its start waits for disk since %s", s.DiskSince.UTC().Format("15:04 UTC"))
		}
		if !s.Ended.IsZero() {
			fmt.Fprintf(w, ", ended: %s", s.EndReason)
		}
		if s.PassedTo != "" {
			fmt.Fprintf(w, ", its volume passed to %s", s.PassedTo)
		}
		if f := s.FollowUp; f != nil {
			fmt.Fprintf(w, ", answering a follow-up by %s since %s (%s of %s tokens%s)", f.By, f.At.Format("01-02 15:04"), tokenCount(f.Usage), tokenCount(f.Budget), prefixedWith(", charged to task ", f.Charged))
		}
		fmt.Fprintln(w)
	}
	for _, f := range t.FollowUps {
		fmt.Fprintf(w, "  follow-up %s by %s, session %s from %s: %s, %s tokens%s", f.At.Format("01-02 15:04"), f.By, f.Session, f.From, f.Outcome, tokenCount(f.Usage),
			prefixedWith(", charged to task ", f.Charged))
		if f.Failed != "" || f.Cut != "" {
			fmt.Fprintf(w, " (%s)", strings.TrimPrefix(f.Failed+"; "+f.Cut, "; "))
		}
		fmt.Fprintln(w)
	}
	for _, h := range t.Handovers {
		to := "the task waits for the owner"
		if h.To != "" {
			to = "to " + h.To
		}
		fmt.Fprintf(w, "  hand-over %s from %s (%s, by %s), %s:\n    %s\n", h.At.Format("01-02 15:04"), h.From, h.Why, h.By, to,
			strings.ReplaceAll(strings.TrimSpace(h.Text), "\n", "\n    "))
	}
	for _, i := range t.Interventions {
		fmt.Fprintf(w, "  %s %s: %s\n", i.At.Format("01-02 15:04"), i.Who, i.What)
	}
}

// volumeOnNode is a session's volume's size where it is on the node and
// was measured as its pod ended (ADR 0141): what the
// tasks' list names, so that the largest are seen; "" otherwise.
func volumeOnNode(s records.Session) string {
	if s.VolumeBytes <= 0 || s.Volume == "" {
		return ""
	}
	switch s.Tier {
	case records.TierHot, records.TierPod, records.TierHeld:
		return fmt.Sprintf("%.1f GiB on the node", float64(s.VolumeBytes)/(1<<30))
	}
	return ""
}

// prefixedWith is p and s, or "" when s is.
func prefixedWith(p, s string) string {
	if s == "" {
		return ""
	}
	return p + s
}

// printLeft tells a session that finished its task what its task's
// sessions made in the sandbox and it still has: to remove it, or to say
// why it stays, before its owner is told of it.
func printLeft(out io.Writer, left []owners.Entry) {
	if len(left) == 0 {
		return
	}
	ns := left[0].Namespace
	fmt.Fprintf(out, "\nThe sandbox still has what this task's sessions made (%d):\n", len(left))
	var names []string
	for _, e := range left {
		fmt.Fprintf(out, "  %s %s: %s\n", e.Kind, e.Name, e.Size())
		names = append(names, strings.ToLower(e.Kind)+"/"+e.Name)
	}
	fmt.Fprintf(out, "Remove what is no longer needed:\n  kubectl --context sandbox -n %s delete %s\n", ns, strings.Join(names, " "))
	fmt.Fprintf(out, "or, to keep one, say why on it (the owner is told of it, with the reason):\n  kubectl --context sandbox -n %s annotate KIND/NAME %s='WHY'\n", ns, owners.AnnotationKeep)
	fmt.Fprintln(out, "Whatever a finished task leaves is told to the owner a while after it finished.")
}

func splitReport(ctx context.Context, c *api.Client, since string, out io.Writer) error {
	var rows []records.SplitRow
	if err := c.Do(ctx, http.MethodGet, "/v1/lifecycle/split-report", url.Values{"since": {since}}, nil, &rows); err != nil {
		return err
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "tier\tside\tselection\ttasks\tdone\tfailed\tcancelled\tescalations\tweighted tokens\tmedian minutes")
	for _, r := range rows {
		median := "-"
		if r.Median != nil {
			median = fmt.Sprintf("%.2f", *r.Median)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\t%s\n", r.Tier, r.Side, r.Selection, r.Tasks, r.Done, r.Failed, r.Cancelled, r.Escalations, r.Tokens, median)
	}
	return w.Flush()
}
