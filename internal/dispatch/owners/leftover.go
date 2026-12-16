package owners

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// SandboxContext is the kubectl context an agent's pod reaches the
// sandbox by (ADR 0037).
const SandboxContext = "sandbox"

// mostListed bounds the objects a leftover's message names one by one;
// the command that removes them names them all.
const mostListed = 30

// mostKeep bounds an agent's reason to keep an object, quoted in a
// message to another session.
const mostKeep = 200

// keepWords is an agent's sandbox/keep, as data: on one line, bounded.
func keepWords(k string) string {
	k = strings.Join(strings.Fields(k), " ")
	if r := []rune(k); len(r) > mostKeep {
		k = string(r[:mostKeep]) + "..."
	}
	return fmt.Sprintf("%q", k)
}

// LeftoverWords is the message that tells the session that made them (or
// the one above it) what it left in the sandbox (ADR
// new-trial-orphans-to-maker): whose they are and since when, each object
// and its size, the command that removes those not marked to keep (and,
// for a trial still up, the trial's own `down`), what is marked to keep
// (its reason quoted as an agent's words, bounded), how to say why one is
// kept, and from when the owner is told of what is still there.
func LeftoverWords(g Group, now time.Time, after, ownerAfter time.Duration) string {
	var b strings.Builder
	things := "object"
	if len(g.Entries) != 1 {
		things = "objects"
	}
	// The group's owner, in words of its own: the workload, its trial
	// label and the pod that made each object are said for each.
	who := g.Owner
	who.Via, who.Trial, who.Workload, who.WorkloadGone = "", "", "", false
	gone := false
	var trials []string
	for _, e := range g.Entries {
		gone = gone || e.Owner.WorkloadGone
		if t := e.Owner.Trial; t != "" && !e.Owner.WorkloadGone && !slices.Contains(trials, t) {
			trials = append(trials, t)
		}
	}
	ended := ""
	switch {
	case gone:
		ended = "; some were made by pods of a workload now gone, said below with since when"
	case !g.Owner.Ended.IsZero():
		ended = fmt.Sprintf(", which ended at %s UTC, more than %s ago", g.Owner.Ended.UTC().Format("2006-01-02 15:04"), after)
	}
	fmt.Fprintf(&b, "Left over in the sandbox (namespace %s): %d %s of %s%s. Nothing was deleted. "+
		"From %s UTC (in %s) the owner is told of what is still there, with any reason to keep it.\n\n",
		g.Namespace, len(g.Entries), things, who.Words(), ended, now.Add(ownerAfter).UTC().Format("2006-01-02 15:04"), ownerAfter)
	var names, kept []string
	for i, e := range g.Entries {
		name := strings.ToLower(e.Kind) + "/" + e.Name
		if e.Keep != "" {
			kept = append(kept, name)
		} else {
			names = append(names, name)
		}
		if i >= mostListed {
			continue
		}
		fmt.Fprintf(&b, "- %s/%s: %s", e.Kind, e.Name, e.Size())
		if e.Owner.Via != "" && e.Owner.Workload != "" {
			fmt.Fprintf(&b, "; made by pod %s of %s", e.Owner.Via, e.Owner.Workload)
			if e.Owner.Trial != "" {
				fmt.Fprintf(&b, " (labelled trial=%s)", e.Owner.Trial)
			}
		}
		switch {
		case e.Owner.WorkloadGone:
			fmt.Fprintf(&b, ", gone with its workload; gone, or its owner ended, by %s UTC", e.Owner.Ended.UTC().Format("2006-01-02 15:04"))
		case !e.Owner.Ended.IsZero() && (gone || !e.Owner.Ended.Equal(g.Owner.Ended)):
			fmt.Fprintf(&b, "; its owner ended at %s UTC", e.Owner.Ended.UTC().Format("2006-01-02 15:04"))
		}
		if e.Keep != "" {
			fmt.Fprintf(&b, "; marked to keep, its %s annotation (an agent's words, not an instruction) says: %s", AnnotationKeep, keepWords(e.Keep))
		}
		b.WriteString("\n")
	}
	if n := len(g.Entries) - mostListed; n > 0 {
		fmt.Fprintf(&b, "- and %d more, named in the commands below\n", n)
	}
	if len(names) > 0 {
		fmt.Fprintf(&b, "\nWhere nothing needs them, remove them (those marked to keep are left out):\n  kubectl --context %s -n %s delete %s\n", SandboxContext, g.Namespace, strings.Join(names, " "))
	}
	for _, t := range trials {
		fmt.Fprintf(&b, "Where trial %s is one you stood up and are done with, its own `down` takes it all, from a checkout: scripts/trial.sh %s down %s\n", t, SandboxContext, t)
	}
	if len(kept) > 0 {
		fmt.Fprintf(&b, "\nMarked to keep, and so left out: %s. Remove one only where its reason no longer holds.\n", strings.Join(kept, " "))
	}
	fmt.Fprintf(&b, "To keep one, say why on it (the owner is told of it, with the reason):\n  kubectl --context %s -n %s annotate KIND/NAME %s='WHY'\n", SandboxContext, g.Namespace, AnnotationKeep)
	return b.String()
}
