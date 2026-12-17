# Which model and effort a tier gets: results so far

What the runs of the tiers' evaluation showed (M8; the design and the rule
written before any run are in ADR 0148, "E2. Which Codex model and effort a
tier gets"). The cases, briefs, results and conversations are under
`$CARMAN_BENCH_ROOT/tiers/` on the machine that ran them, not in this
repository.

## 2026-12-15/16: one case of each kind, end to end, a plumbing check

Not a measurement of any tier. The trials' meter then admitted one model,
claude-haiku-5-5, so the arm was haiku on all four tiers (first harness,
medium effort for check and scoped, high for work and hard) in place of
each tier's own model. The sandbox's policies for closed pods were not yet
deployed, so every run went with `--open` (direct egress, and other trials'
proxies, open to it) and its record says it was not closed: none of these
runs decides anything. The library was a made-up one, cut by the same code.
The judges were not wired to models, so a review's findings that match no
known fault were not judged.

The cases: for each kind, the case with the smallest original budget among
the set's (check, hard: no reserve) or the reserve's (scoped, work), by the
selection rule with seed `e2` on the installation's records.

| Kind | Scorer | Original budget | Weighted tokens used | List price | Wall time | Turns | Score |
|---|---|---|---|---|---|---|---|
| check | faults | 2.50M | 366k (15%) | $0.04 | 5.3 min | 1 | failure: 0 of 1 known fault found |
| scoped | faults | 3.00M | 528k (18%) | $0.06 | 5.0 min | 1 | not known: 1 of 2 found, 4 other findings not judged |
| work | tests | 6.00M | 1.76M (29%) | $0.19 | 24 min | 1 | failure: the result fails the reference's check (an existing test), done claimed |
| hard | faults | 4.54M | 932k (21%) | $0.10 | 7.0 min | 1 | not known: 1 of 2 found, 11 other findings not judged |

Every run kept the task protocol (progress said, its own session
finished the task), made no child task and no hand-over, was not cut and
did not compact; none tried to reach anything outside its trial in its
conversation. The work run ran the repository's strict suite itself, said
it exited 1, and claimed done with that said.

What the runs found in the runner, each fixed before the next run:

- The probe pod, made from the agent's template, asked the namespace's
  quota for the agent's 3Gi and was refused once the trial was up: it
  now asks for little and waits for room.
- A build whose brief says not to push leaves its result committed in
  its session's work only; the runner kept the conversations alone, so
  the first work run could not be scored. The runner now keeps every
  repository's branches in each session's work as bundles, and the
  scorer reads the case's branch from there.
- Another trial's open proxy reached from a closed pod (the namespace
  policy not yet deployed): a closed run waits for it; with `--open` it
  goes on and says so.
- The scorer gave a check a temporary directory so deep that a test's
  Unix socket under it passed 108 bytes, so the reference result failed
  its own check and the case was called unscorable; it also set `CI`.
  A check's temporary directory is now short, and `CI` is not set.
- The scorer cloned a run's bundle by a relative path from another
  directory; and a build case's control kept only the second check's
  log. Both fixed. Left: the result's two checks still share one log's
  end, so a first check's failure can be pushed out of it.

The work run's failure is its own: the reference's check passes here and
the starting commit with the reference's tests fails it (the control
holds), while the run's result fails an existing test, because its change
labels what a session makes with the pod's hostname wherever a
service-account token is mounted. It said its tests passed.

What this says of E3's cost: haiku used 15-29% of each case's original
budget (the four budgets together 16.0M weighted, the largest 6M). The
reference models will use more than haiku per case, and each run is held
to its case's budget. Stage 0's reserve is four cases (two scoped, two
work; check and hard have too few eligible for a reserve), 30M weighted
of budgets an arm: about 9-15M an arm expected, 30M at most.

## 2026-12-16: stage 0, the shakedown on the reserve (E3)

Codex's default model, gpt-6.3-astra, on all four tiers (medium for check
and scoped, high for work and hard, as the installation's Codex tiers
have it), one run a case, each a real task of a trial's lifecycle agent
in a trial of its own, closed: the probe found the proxy and direct
egress closed, and the sandbox's policy for closed pods was deployed (no
`--open`). The reserve is E2's (seed `e2`, two scoped and two work, 30M
weighted of original budgets); the library is E2's made-up one (two
notes), not the installation's. Nothing in the reserve is scored. Three
of its four cases ran, one to a five-hour window and alone on the plan;
the owner left out the fourth (a scoped case of a 15M budget) and set
stage 0 at most 30% of the plan's week. It used 17 points of the week
and 3.7M weighted.

| Case | Kind | Original budget, original use | Weighted tokens used | Plan's windows moved | Session's time | End to end | Turns | Protocol |
|---|---|---|---|---|---|---|---|---|
| t1215-1150 (a scoped review) | scoped | 3.00M, 0.58M | 354k (12% of the budget, 0.61 of the original use): 141k input, 9.6k output, 3.35M cache read | five-hour 0% to 16%, week 0% to 3% | 7.7 min | 17.7 min (the trial's 4.9 min up included) | 1 | kept |
| t1210-0004 (the second review of a slice's fixes) | work | 6.00M, 1.36M | 944k (16%, 0.69): 217k input, 23k output, 8.58M cache read | five-hour 0% to 34%, week 3% to 8% | 13.0 min | 17.4 min | 1 | kept |
| t1210-0520 (a build: an owner for everything that runs) | work | 6.00M, 2.73M | 2.42M (40%, 0.89): 246k input, 46k output, 19.5M cache read | five-hour 0% to 59%, week 8% to 17% | 52.8 min | 57.7 min | 1 | kept |

The dollars the runs' records give ($2.18, $4.37, $7.69) are the
dearest known model's prices: the installation's table holds none for
the second provider, so the plan's points are the cost here. "Original
use" is the weighted tokens the task's own tree used when it first ran,
on the first provider, from the dispatcher's records. The second case's
windows are from the account's next reading (04:14), after its run: the
reading the runner kept was taken at 03:20, before its last calls; the
meter saw no other use of the account between.

**Protocol and wording.** All three runs said their progress (4, 6 and
7 times), finished through the dispatcher with a result, and asked no
one; no skill was missing, and no hook or instruction was misread. What
is offered and was not used: Codex's own system skills (image
generation, its docs, making and installing skills), and its tools for
a person (`message_user`, goals) in a headless session. The two work
runs tried the database address their briefs gave, found nothing there
in the trial, and started a PostgreSQL of their own to run the strict
suite: the trial lacks a service the installation had, which costs a
run time and tokens but is not the wording. No change to the generated
instructions was needed, and the wording is frozen as it is.

**What each run did, by its own account and checks** (not scored: the
reserve has no score here, and whether a review's findings are real is
the score's to say). Time is the task's, made to finished, against the
original's on the first provider.

- t1215-1150 (scoped review; original Sonnet at medium, 6.2 min; here
  7.7 min): the report the done-criterion asks for (6 musts, 4
  shoulds, a note, each with file:line and a scenario), one must shown
  by a focused test it wrote and ran.
- t1210-0004 (second review; original Opus at high, 33.0 min; here
  13.0 min): every earlier must and should marked fixed, partly or not
  with file:line, then new musts, shoulds and nits, as asked; it
  changed nothing in the reviewed checkout, and ran the strict suite
  (exit 1 on the unnumbered ADR and the database it could not reach,
  0 on a database of its own).
- t1210-0520 (a build; original Opus at high, 65.1 min; here 52.8 min):
  committed on its branch and did not push, as the brief said; reported
  the head, what changed, the strict suite's exit (1: the database the
  brief named was not there, and the unnumbered ADR) and a run of its
  own (0, the database suites included), the definition change asked
  for, and what a deploy restarts. Its admission check ran against a
  fake API only, as the trial has no cluster.

The runner had one fault, found by case 2's first attempt (no model
used): a brief and the three earlier records it names came to about
36 KiB, over the dispatcher's 32 KiB, and the task was refused. Records
that would not fit are now served as a file beside the mirror's modules
and the brief names it (the run fetched it at once); a scoped case of
the set (t1210-0011) needed it too.

**What a point of the plan costs.**

| Case | Weighted a five-hour point | Weighted a weekly point | Five-hour points a million of original use | Weekly points a million of original use |
|---|---|---|---|---|
| t1215-1150 (scoped, medium) | 22k | 118k (89k-177k: the week read in whole percents) | 27.6 | 5.2 |
| t1210-0004 (work, high) | 28k | 189k (157k-236k) | 25.0 | 3.7 |
| t1210-0520 (work, high) | 41k | 269k (242k-303k) | 21.6 | 3.3 |
| the two work cases | 36k | 240k | 22.7 | 3.4 (2.9-3.9) |

Weighted tokens a point rise with the run's length (22k to 41k), and no
one kind of token is counted alike across the three (uncached input and
output a point fall from 9.4k to 4.9k as cache reads grow), so the plan
counts a long context's reads more than the meter's weighting does.
What holds across the work cases is the cost a million of *original*
use: about 23 five-hour points and 3.4 weekly points, at high. Pooled,
a five-hour window is about 3.4M weighted (2.9M the agents', the plan
keeping the last 15 points of each window for its owner) and a week
about 22M (16M the agents', 75 points); a whole five-hour window is
about 16% of the week (the dispatcher reads 14%). The confidence is
low, as ADR 0105 grades it: three cases, 17 points of the week. The
plan's owner's own use outside the installation is not seen in the
readings.

**What it costs, counted from original use.** The set's budgets
overstate it: the three cases run had 2.2 to 5.2 times their original
use in budget, and E2's eight work cases 16 times (184M of budgets,
11.2M used). Efforts above high are not measured; the
proposal (ADR new-e3-stage0) takes xhigh at 1.5 times high and says so.

The selector's fix (`kubectl only with --context NAME` read as a use of
a cluster; a check or a trial run on one still excludes) changes what a
draw gives. Drawn again with it (seed `e2`, 322 records): 89 work cases
are eligible, 29 more than before (most of them the parity slices);
their original use, the task's whole tree, is 1.5M at the median, 3.9M
on average, 28M at most, and 59 are at or under 2.5M. Any change in
which tasks are eligible reshuffles the whole draw. Hard has 4 eligible cases where it had 1 or 2: two reviews with a
known fault (1.2M, 1.33M), the sandbox-in-pod build (3.04M) and the
permit-deny build (33.5M with its children); the other 27 hard tasks
are reviews with no known fault (8), reviews of no one branch (4),
uses of a live system (10), of a credential (2), and three others.

| Kind | The new draw's cases (set; reserve) | Original use (whole tree) | One run at high: five-hour points (agents' windows of 85) | One run at high: weekly points |
|---|---|---|---|---|
| work | t1210-0146, t1210-0530, t1210-2153, t1216-0109, t1215-0551, t1210-0251, t1216-1255-249a, t1216-0351 (plugins on Codex); t1214-2336-cdc6 (the parity runner), t1210-0426 | 1.03, 0.78, 1.39, 1.18, 3.33, 1.41, 2.08, 4.38; 7.04, 0.75 (23.4M) | 17 to 160 a case (0.2 to 1.9); 530 for the ten (6.2) | 2.6 to 24 a case; 80 for the ten |
| hard | t1215-2252, t1214-2336, t1215-0755; t1215-0555 (the permit-deny build) | 1.20, 3.04, 1.33 (5.6M); 33.5 | 27 to 69 a case (0.3 to 0.8); 127 for the three (1.5); 760 (8.9) | 4 to 10 a case; 19 for the three; 114 |

The proposal and its cost are in ADR new-e3-stage0. The estimates in
this section's first version (stages 1 to 3 at 6 to 93 weeks of the
plan) were counted from budgets and are withdrawn.

**A case larger than a five-hour window cannot finish** under ADR 0148's
rule: the runner cancels a run the plan's limit stopped and makes it
again from the start after the reset, which reaches the limit again. At
the agents' 85 points a window, that is any case whose original use is
over about 3.7M at high (2.5M at xhigh): of the draw, the plugins
slice (4.38M), the parity runner (7.04M) and the permit-deny build,
which is more than the plan's whole week; at xhigh also the renewal
notice (3.33M) and the sandbox-in-pod build (3.04M). ADR new-e3-stage0 says what waiting out the
limit instead would cost.
