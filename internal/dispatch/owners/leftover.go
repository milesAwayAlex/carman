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

// LeftoverWords is the message that tells the session that made them (or
// the one above it) what it left in the sandbox (ADR
// new-trial-orphans-to-maker): whose they are and since when, each object
// and its size, the command that removes them all (and, for a trial's,
// the trial's own `down`), how to say why one is kept, and when the owner
// is told of what is still there.
func LeftoverWords(g Group, now time.Time, after, ownerAfter time.Duration) string {
	var b strings.Builder
	things := "object"
	if len(g.Entries) != 1 {
		things = "objects"
	}
	// The group's owner, in words of its own: a trial and the pod that
	// made each object are said for each.
	who := g.Owner
	who.Via, who.Trial, who.TrialDown = "", "", false
	ended := ""
	if !g.Owner.Ended.IsZero() {
		ended = fmt.Sprintf(", which ended at %s UTC, more than %s ago", g.Owner.Ended.UTC().Format("2006-01-02 15:04"), after)
	}
	fmt.Fprintf(&b, "Left over in the sandbox (namespace %s): %d %s of %s%s. Nothing was deleted. "+
		"At %s UTC (in %s) the owner is told of what is still there, with any reason to keep it.\n",
		g.Namespace, len(g.Entries), things, who.Words(), ended, now.Add(ownerAfter).UTC().Format("2006-01-02 15:04"), ownerAfter)
	var up, down []string
	for _, e := range g.Entries {
		switch t := e.Owner.Trial; {
		case t == "":
		case e.Owner.TrialDown && !slices.Contains(down, t):
			down = append(down, t)
		case !e.Owner.TrialDown && !slices.Contains(up, t):
			up = append(up, t)
		}
	}
	for _, t := range up {
		fmt.Fprintf(&b, "Trial %s is up; what its own workload made (its dispatcher's Jobs and claims) is its maker's, and is left over because its maker ended.\n", t)
	}
	for _, t := range down {
		fmt.Fprintf(&b, "Trial %s is down; what its workload made below is what its `down` did not take.\n", t)
	}
	b.WriteString("\n")
	var names []string
	for i, e := range g.Entries {
		names = append(names, strings.ToLower(e.Kind)+"/"+e.Name)
		if i < mostListed {
			fmt.Fprintf(&b, "- %s/%s: %s", e.Kind, e.Name, e.Size())
			if e.Owner.Trial != "" && e.Owner.Via != "" {
				fmt.Fprintf(&b, "; made by trial %s's pod %s", e.Owner.Trial, e.Owner.Via)
			}
			if e.Keep != "" {
				fmt.Fprintf(&b, "; kept, its %s says: %q", AnnotationKeep, e.Keep)
			}
			b.WriteString("\n")
		}
	}
	if n := len(g.Entries) - mostListed; n > 0 {
		fmt.Fprintf(&b, "- and %d more, named in the command below\n", n)
	}
	fmt.Fprintf(&b, "\nWhere nothing needs them, remove them:\n  kubectl --context %s -n %s delete %s\n", SandboxContext, g.Namespace, strings.Join(names, " "))
	for _, t := range up {
		fmt.Fprintf(&b, "or, where trial %s is done with, take it down with them, from a checkout: scripts/trial.sh %s down %s\n", t, SandboxContext, t)
	}
	fmt.Fprintf(&b, "To keep one, say why on it (the owner is told of it, with the reason):\n  kubectl --context %s -n %s annotate KIND/NAME %s='WHY'\n", SandboxContext, g.Namespace, AnnotationKeep)
	return b.String()
}
