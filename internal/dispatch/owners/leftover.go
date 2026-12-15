package owners

import (
	"fmt"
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
	ended := ""
	if !g.Owner.Ended.IsZero() {
		ended = fmt.Sprintf(", which ended at %s UTC, more than %s ago", g.Owner.Ended.UTC().Format("2006-01-02 15:04"), after)
	}
	if g.Owner.TrialDown {
		ended += "; the trial is down, and these are what its `down` did not take"
	}
	fmt.Fprintf(&b, "Left over in the sandbox (namespace %s): %d %s made by %s%s. Nothing was deleted. "+
		"At %s UTC (in %s) the owner is told of what is still there, with any reason to keep it.\n\n",
		g.Namespace, len(g.Entries), things, g.Owner.Words(), ended, now.Add(ownerAfter).UTC().Format("2006-01-02 15:04"), ownerAfter)
	var names []string
	for i, e := range g.Entries {
		names = append(names, strings.ToLower(e.Kind)+"/"+e.Name)
		if i < mostListed {
			fmt.Fprintf(&b, "- %s/%s: %s", e.Kind, e.Name, e.Size())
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
	if g.Owner.Trial != "" && !g.Owner.TrialDown {
		fmt.Fprintf(&b, "or, where the trial is done with, take it down with them, from a checkout: scripts/trial.sh %s down %s\n", SandboxContext, g.Owner.Trial)
	}
	fmt.Fprintf(&b, "To keep one, say why on it (the owner is told of it, with the reason):\n  kubectl --context %s -n %s annotate KIND/NAME %s='WHY'\n", SandboxContext, g.Namespace, AnnotationKeep)
	return b.String()
}
