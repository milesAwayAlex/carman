# 0172: A tier can give another tier a share of new work

Status: Proposed (2026-12-21). Adds to ADRs 0106, 0079, 0108 and 0148
(decisions 9 and 12).

## Context

An `else` can move a task when its provider refuses. To use both
providers while both have room, the owner needs a way to place new work
and compare how it went. Moving a live conversation would lose its cache
and require a hand-over.

## Decision

The owner may set `tiers.work.split: {tier: work-codex, share: 0.4}`.
There is no default split. The chart and the dispatcher require a
different tier in the same installation and a share strictly between
zero and one. Only the first rule is followed, even if the other tier
has a split of its own.

Choose once, when making a task or adding a queue item. This includes
the entry's default tier for a new task, the queue's default tier for
an item and the hard tier for `--decide`, `--hard` and requests for the
strongest model itself. A decision child remains a decision child.
Charge the grant on the request before assignment. An entry or queue
default costs no hard grant even when its tier is hard. Children taking
their parent's assignment inherit its grant classification. An explicit
hard request counts on either side. Other models named directly stay
on that model because a model name alone does not identify a tier.
A split gives an agent no new grant to request the strongest model.
A queue item's message carries the choice into its task. Putting an item
back on the list keeps its choice. An explicit edit of the item's
model replaces the assignment. Its original draw still counts in the
creation window, as does the draw of a cancelled task.

`--fixed-tier` on `task create` or `priority add` skips the split.
So do the owner's conversations, standing sessions, restricted entries,
routine ladders and children inheriting their parent's model and harness.
A child asking for its own tier gets its own choice. Wakes, retries and
hand-overs never draw again. An explicit move or hand-over naming a
tier and the existing `else` rule still apply to the assigned tier.

Read the last 99 draws of this pair in this direction from the task
and item creation events in sequence order. Only choices made with
both sides available count. A forced choice would otherwise change
the share for other entries and cause a run of compensating choices
after recovery. A choice carried from an item counts once. Let N be
the number found and B the number sent to the other tier. Its shortfall
at the next total is `share * (N + 1) - B`. The two shortfalls sum to
one, so give it the work above 0.5 and keep ties on the requested tier.
The resulting 100 places give percentage-point precision. A change of
share uses the same history. The dispatcher serializes choices through
commit and rebuilds counts from the log after a restart.

Check each tier's model on its provider for a refusal or the five-hour
ceiling, even where the queue is off. Weekly pacing still applies
when the queue dispatches an item. Both at assignment and again at
dispatch, a refused Codex sign-in, an unanswered ask or a failed
renewal holds that provider. The first ask alone does not hold it.
ADR 0169 gives the renewal ten minutes to answer before the meter
records `model.codex.unanswered`.

The meter checks for a changed sign-in every ten seconds, even with
no turns running or with `refreshOnRefusal` off. A replacement after
the first read records `model.codex.refresh` with step `renewed`,
lifting the hold without waiting for a request.
A restart alone proves no renewal. A passed refresh or a later successful
turn also lifts the hold. Use event times to handle late delivery.
Only a passing request ends the meter's row of refusals for notices
(ADR 0155).

Check the entry's mode and releases from its
job template, the harness's list of built starts and any explicit effort.
If the job template cannot be read, log the skipped split and leave
ordinary start checks in charge. Without a verified entry there is no
draw to count. An auto entry without a release for the Codex tier stays
on Claude. A release authorizes bypass for all starts on that tier,
including assignments by split. The same release check runs at start.
One side available gets the work. With neither available keep the
requested tier under its usual holds and start checks. Admission still
judges the actual start. The selected tier supplies model, effort and
harness, with an explicit effort taking precedence. Freeze both sides
at creation so an entry edit cannot change the comparison before
start. This includes the hard tier's effort for a decision child.

## Record and check

`tier_asked` keeps the request and `tier_answered` names the assigned
tier. The `split` record keeps the original pair, share, counts before
the choice, side and reason, even after a move. The task view, status,
top and priority list show the choice.

`dispatcher tiers split-report --since 168h` (one week by default)
groups visible lifecycle tasks created in the interval by request and
initial side, separately for drawn and forced assignments. Each row counts tasks, done, failed, cancelled, transitions
to escalated, and the weighted tokens of their own sessions. Median
minutes run from creation to finish for finished tasks, including waits.
An item is represented by its task. Items still waiting and jobs without
lifecycle tasks have no task outcome to report.

The window uses the existing event log and filters on the split JSON.
An index specific to this query would force a forward-only schema
upgrade even where splits are off, preventing rollback to the preceding
build. Defer that migration until measurements of creation latency
justify it. The read runs under the router lock.

R7 and M8 cover the rule and its exceptions. The trial checks both
sides, a named strongest model, a fixed tier and a provider refusal.
Go tests cover inherited children, decisions, queue items, replay of
committed draws and fallback so each can control the exact history. Run
`HARNESS=codex scripts/check-tier-split.sh CONTEXT` with
`TRIAL_AGENT_BASE` set to try both harnesses against the stand-in.
