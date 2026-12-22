# new-unified-tiers: One tier with a configuration and weight per harness

Status: Proposed (2026-12-22). Replaces the configuration and selection
rule of ADR 0172. Its scope, holds and grant rules still apply.

## Decision

A tier can name one entry per harness. For example,

```yaml
tiers:
  work:
    claude: {config: {model: claude-example, effort: high}, weight: 60}
    codex:  {config: {model: gpt-example, effort: high}, weight: 40}
```

Only the harness key identifies how to start the model. The harness
gets the model and optional effort. The dispatcher uses the relative
weights. A new harness needs an adapter, start checks and provider
readings before it can be used. The map deliberately cannot express
two models behind the same harness in a single tier.

A weight is a positive integer. The sum per tier is at most 10000 to
bound the history read under the router lock. Remove an entry to stop
using it, after checking for references to its qualified name. A
single entry runs directly. Helm applies the single-model defaults
only to flat tiers, so a map replaces the entire definition.

Fixed starts, including probes, routine ladders and conversations,
use Claude where present, otherwise the alphabetically first harness.
This is stable across weight edits. Other entries have derived names
such as `work-codex` for fixed requests, permissionModeFor, saved
assignments and reports. A collision fails the render. Only the dispatcher receives the weights. Agent pods receive the flat
set of resolved names for older readers and benchmark judges. No implicit
release, permission change or fallback comes with a weight. A fixed
request for a qualified name selects that exact entry.

## Assignment

Apply the existing start, grant and provider checks to every choice.
When none are available the ordinary checks for the fixed start still
apply. A single available choice wins without advancing the window.
If several are available, each set of available names has its own
history, so an outage never creates a debt after recovery.

Let N be the previous draws in the window and W the sum of available
weights. Choose the largest `weight * (N + 1) - previousCount * W`.
Ties favor the fixed choice and then name order. Count the new draw
in the shortest window of at least 100 places containing a whole
number of weight cycles (sum divided by greatest common divisor).
A ratio of 999 to 1 therefore gets 1000 places. Only committed
creation events count. The lock spans the read through commit.

## Migration and rollback

Deploy the reader first. Flat tiers including `split` and `else`
remain valid. For a pair using the conventional names, replace both
entries together, preserving the fixed choice, models, efforts and
ratio. Keep existing releases and pins. A pair retains its original
event format and history. Larger sets record weights, counts, available
names and exclusions on the same events. No database migration is
needed. Restore the previous definition before rolling back the reader.

R7 and M8 are checked by the modeltier, lifecycle, budget, Postgres
and chart tests. The two-harness trial is `scripts/check-tier-split.sh`.
