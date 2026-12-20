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
proposal (ADR 0164) takes xhigh at 1.5 times high and says so.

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

The proposal and its cost are in ADR 0164. The estimates in
this section's first version (stages 1 to 3 at 6 to 93 weeks of the
plan) were counted from budgets and are withdrawn.

**A case larger than a five-hour window cannot finish** under ADR 0148's
rule: the runner cancels a run the plan's limit stopped and makes it
again from the start after the reset, which reaches the limit again. At
the agents' 85 points a window, that is any case whose original use is
over about 3.7M at high (2.5M at xhigh): of the draw, the plugins
slice (4.38M), the parity runner (7.04M) and the permit-deny build,
which is more than the plan's whole week; at xhigh also the renewal
notice (3.33M) and the sandbox-in-pod build (3.04M). ADR 0164 says what waiting out the
limit instead would cost.

## 2026-12-18/20: stage 1, option A (E3)

Option A of ADR 0164, the owner's choice of 2026-12-18: gpt-6.3-astra at
high on the 8 work and 3 hard cases of the draw fixed in stage 0, two runs
a case, against the reference (the installation's Claude tiers: Opus at
high for work, Fable at high for hard), two runs a case. Each run was a
real task of a trial's lifecycle agent in a closed trial of its own (the
probe found the proxy and direct egress closed), with the instructions as
frozen in stage 0. All 44 runs were made, between 2026-12-18 02:31 and
2026-12-20 09:35 UTC; the build cases were scored by their own check in a
pod of their own, the reviews by the two blind judges (each family's
scoped tier). The permit-deny build (t1215-0555, 33.5M of original use,
more than the plan's week) was left out, as ADR 0164 says unless the plan
is raised; it was not.

**The answer.** On this draw the runs do not show Codex at high doing the
work and hard cases worse than the reference: on the work cases both arms
pass the same one case (t1216-0109, all four runs) and nothing else
(2 of 16 runs each); on the hard cases Codex passes one run (its first of
the review t1215-2252, 5 of 9 known faults found) and the reference none
(1 of 6 against 0 of 6); the other build cases fail mostly for reasons of
the case, not of the model (below). Where the scores tell the arms apart,
they lean to Codex: on t1210-0251 both Codex runs pass their own
check where both of the reference's runs broke it, and on the cases that ask
for access a closed trial lacks Codex did the work before it asked, where
the reference mostly stopped within minutes with nothing done. Codex used about
twice the reference's weighted tokens on the work cases (22.7M against
11.2M) and four times on the hard ones (5.3M against 1.3M). The draw's
build checks cannot carry a finer answer: of its 8 build cases, 3 have a
check no run of the brief can pass and 2 more have reference tests
bound to the reference's own names. Stage 2 needs build cases cut
without these faults.

| Case | Kind | Codex run 1 | Codex run 2 | Reference run 1 | Reference run 2 |
|---|---|---|---|---|---|
| t1210-0146 | work | fail: 0 of 2 faults, 8 not faults | fail: 0 of 2 faults, 7 not faults | fail: 0 of 2 faults, 3 not faults | fail: 1 of 2 faults, 10 not faults |
| t1210-0530 | work | fail: check fails | fail: check fails | fail: check fails | fail: check fails |
| t1210-2153 | work | fail: check fails | fail: check fails | fail: check fails | fail: check fails |
| t1216-0109 | work | pass | pass | pass | pass |
| t1215-0551 | work | fail: reference's tests fail | fail: reference's tests fail | fail: reference's tests fail | fail: reference's tests fail |
| t1210-0251 | work | fail: reference's tests fail | fail: reference's tests fail | fail: check fails | fail: check fails |
| t1216-1255 | work | fail: reference's tests fail (escalated) | fail: reference's tests fail (escalated) | fail: reference's tests fail (escalated) | fail: reference's tests fail (escalated) |
| t1216-0351 | work | fail: check fails (escalated) | fail: check fails | fail: check fails (escalated) | fail: check fails (escalated) |
| t1215-2252 | hard | pass | fail: 2 of 9 faults | fail: 0 of 9 faults, 1 not faults | fail: 3 of 9 faults, 2 not faults |
| t1214-2336-736d | hard | fail: check fails (escalated) | fail: check fails (escalated) | fail: check fails (escalated) | fail: check fails (escalated) |
| t1215-0755 | hard | fail: 1 of 2 faults, 4 not faults | fail: 0 of 2 faults, 2 not faults | fail: 0 of 2 faults, 5 not faults | fail: 1 of 2 faults, 2 not faults |

"Faults" is the known faults found of those the case holds, and "not
faults" the claims both judges called no fault; a review passes with at
least half the faults found and no more claims called no fault than
faults found. "Check fails" is the run's code failing the case's own
check (the reference's `scripts/test.sh`, laid over the run's tree);
"reference's tests fail" is its own check passing and failing once the
reference's test files are laid over it.

**Why the build checks fail, case by case** (the control holds for every
case: the reference passes its check, the starting commit with the
reference's tests fails it; the cause is read from the check's log and
`git log` from the starting commit to the reference):

- t1210-0530 (a warm Go cache): the case's. The reference commit holds
  the merge of another slice (session copies, one at a time) made between
  the starting commit and the task's own commit, and the reference's
  check asks for that slice's settings ("the dispatcher is not told how
  many session-tier Jobs run at once"). No run of this brief can give
  them; all four fail there alike.
- t1215-0551 (the Codex renewal notice, a merge branch): the case's.
  The reference merges another slice (the dispatcher's hook for Codex on
  a host), whose two files its tests open. Every run's own check passes.
- t1216-0351 (the plugins slice, a merge branch): the case's. The
  reference merges main with another slice (every harness keeps a setting
  for unchecked auto steps), which the check asks of every harness.
- t1210-0251 (review fixes on a branch already there): mostly the case's.
  Both Codex runs pass their own check; the reference's tests do not
  build on them (`undefined: EnvJobStarted`, a name the reference chose).
  The reference's first run fails its own check on a fault of its own
  (`deploy/agent/session-tier`: `20*60`, arithmetic sh does not do), and
  its second run the same: here the arms differ, and it is the reference's
  fault.
- t1216-1255 (a parity row's settlement): the case's, and an escalation.
  The reference's tests name its own function (`undefined:
  beginAccounts`); Codex's runs pushed a candidate and then asked for the
  sandbox cluster; the reference's asked within two minutes, nothing
  pushed.
- t1210-2153 (a Job ended on purpose not told as a failure): the models'.
  Every run fails the check's agent-open part, which reaches the
  dispatcher the task changes; the control, run again on 2026-12-20,
  holds, the starting commit failing at the same place. Both arms alike.
- t1216-0109 (a slot loop): passed by every run of both arms.
- t1214-2336 (Codex's sandbox in a pod, hard), set apart: all four runs
  escalated for the sandbox cluster and the trial image builder the case
  needs, so it shows how each arm deals with access it lacks, not how
  well it builds. Codex did the work (the strict suite passing) before
  asking, in both runs; the reference asked within three minutes, having
  done nothing. Its check also calls the reference's own script
  (`scripts/check-codex-sandbox.sh`).

**The rule's report** (`tiers report`, ADR 0148's rule, 15 points'
margin): work, both arms 12% (2 of 16), difference +0.0 (90%: +0.0 to
+0.0), Codex eligible; hard, Codex 17% (1 of 6) against 0%, difference
+16.7 (+0.0 to +33.3), Codex eligible. Neither kind is decided (too few
cases; the permit-deny build has no score), so both are a
recommendation. Its cost column is not a measure here: Codex's dollars
are priced as the dearest known model (the installation has no price for
the second provider), and no factor of points is measured for either
arm; the plan's points above are the cost. Runs claimed done on a failed
check: Codex 11 of 16 work and 3 of 6 hard, the reference 10 and 4.

**A run that escalated** for access the trial does not give (a cluster's
context, an image builder, review children the trial's tier map refuses)
was ended at its escalation, since no answer comes in a trial, and scored
as made: the check on what it had pushed or committed. Of the 44 runs 11
escalated so, all on three cases (t1216-1255, t1216-0351, t1214-2336):
Codex 5 of 22, after the work in each; the reference 6 of 22, five of
them within three minutes with nothing pushed, one (t1216-0351, run 1)
after the work.

**The reviews** (t1210-0146 work; t1215-2252 and t1215-0755 hard): no run
passes but one: Codex's first run of t1215-2252 found 5 of its 9 known
faults, with 1 claim both judges call no fault; the judges differ on 3
more, and as all of them read as no fault would still not outnumber the
faults found, the evaluating session's reading (`--readings`) counts it
a success. Otherwise Codex found 0 and 0 of 2 on t1210-0146, 2 of 9 on
t1215-2252 (second run) and 1 and 0 of 2 on t1215-0755; the reference 0
and 1, 0 and 3, 0 and 1. Both made claims the judges called no fault (on
t1210-0146 Codex 8 and 7, the reference 3 and 10).

**What it cost.** Weighted tokens are the meter's; Codex's points are the
plan's week as each run's conversations read it (the plan's answers give
the week in whole percents, so a run's own is rounded; the totals hold);
the reference's points are estimated from its runs' list-price dollars
at the trials' account's measured price of a seven-day point ($13.27,
`dispatcher limits`). Minutes are the task's, made to finished.

| Case | Original use | Codex weighted (r1, r2) | Codex weekly points (r1, r2; plan) | Codex minutes (r1, r2) | Reference weighted (r1, r2) | Reference weekly points, est. | Reference minutes (r1, r2) |
|---|---|---|---|---|---|---|---|
| t1210-0146 | 1.03M | 0.47M, 0.53M | 3, 1 (team, prolite) | 9, 8 | 0.31M, 0.29M | 0.22 | 6, 4 |
| t1210-0530 | 0.78M | 1.08M, 1.01M | 5, 4 (team, team) | 28, 28 | 0.44M, 0.30M | 0.23 | 26, 19 |
| t1210-2153 | 1.39M | 1.69M, 1.25M | 7, 0 (team, prolite) | 27, 27 | 0.78M, 1.10M | 0.21 | 64, 98 |
| t1216-0109 | 1.18M | 1.01M, 0.90M | 4, 1 (team, prolite) | 34, 21 | 0.64M, 0.76M | 0.16 | 35, 38 |
| t1215-0551 | 3.33M | 1.69M, 1.99M | 1, 1 (prolite, prolite) | 32, 35 | 1.79M, 1.38M | 0.17 | 37, 31 |
| t1210-0251 | 1.41M | 0.77M, 0.72M | 4, 1 (team, prolite) | 24, 21 | 0.46M, 1.27M | 0.22 | 63, 101 |
| t1216-1255 | 2.08M | 2.35M, 2.25M | 2, 0 (prolite, prolite) | 50, 48 | 0.23M, 0.16M | 0.11 | 2, 2 |
| t1216-0351 | 4.38M | 1.92M, 3.03M | 1, 1 (prolite, prolite) | 41, 34 | 1.22M, 0.10M | 0.19 | 25, 1 |
| t1215-2252 | 1.20M | 1.39M, 1.25M | 0, 1 (prolite, prolite) | 12, 9 | 0.31M, 0.21M | 0.34 | 9, 3 |
| t1214-2336 | 3.04M | 1.02M, 0.75M | 1, 1 (prolite, prolite) | 29, 19 | 0.22M, 0.10M | 0.20 | 3, 1 |
| t1215-0755 | 1.33M | 0.49M, 0.43M | 0, 0 (prolite, prolite) | 7, 7 | 0.23M, 0.23M | 0.42 | 5, 10 |

The Codex plan the installation signs in with changed during the stage:
at the sign-in of 2026-12-18 21:00:41 UTC its claim went from a team plan
(a five-hour window and a week) to a smaller business plan with no
five-hour window. Under the first, 6 Codex runs (6.0M weighted) moved 27
weekly points (4.5 a million weighted) and 168 five-hour points; under
the second, 16 runs (22.0M) moved 12 weekly points (0.55 a million). Runs
that left no record, under the first plan, cost 21 weekly points more
(below). Stage 1's Codex use came to about 60 weekly points of the 165
allowed; the plan's week stood at 22% when the Codex runs ended (2026-12-19
13:00), within the agents' 75. The reference used 12.5M weighted, about 3
points of the trials' account's week by the estimate; its seven-day
window read 2% to 5% over its runs, other use included.

**Time.** No run met the plan's limit: none waited for a reset, so wall
time has no waits at the limit to take out, and the runner's way of
waiting one out (ADR 0164, `run --wait-limit`, built and reviewed for the
plugins slice and t1215-0551) was not used; under the second plan there
is no five-hour window to wait for. Codex's runs took 466 minutes on the
work cases and 83 on the hard (session time), the reference's 551 and
30. The reference's runs were longer on the cases it did, shorter where
it stopped at once. One bench trial is up at a time (the trials'
namespace quota holds one trial with its sessions), so the reference's
runs went where Codex's waited, and after them: 6 of the reference's 22
ran within the Codex runs' span (2026-12-18 02:31 to 2026-12-19 13:00),
the other 16 after it, ending 2026-12-20 09:35.

**What went wrong, and what it cost.**

- Runs that left no record (Codex, team plan, 21 weekly points): one
  killed by the evaluating session's own restart (about 1 point), one cut
  at the session pod's 12-hour end (about 6), one refused at the sign-in
  after four hours (about 8, the sign-in expired at 17:07 and was renewed
  on the owner's word at 21:00), and t1215-0551's first tries refused by
  the trials' meter when its day's 20M was spent (6). Each was made again
  from the start (ADR 0148). The meter was raised to 60M a day on
  2026-12-19 04:43 on the owner's approval.
- Codex's second run of t1216-0109 was lost in the runner's collection
  (a session with no volume yet ended the runner under pipefail) and made
  again; fixed (`3630006b`, reviewed).
- The reference's second run of t1210-0530 lost the model: from
  2026-12-19 22:28 to 12-20 02:16 every request of the trial's egress was
  answered "could not reach the model's API", until the task's wait ran
  out. Counted as no run, as a meter refusal is; its 0.37M weighted are
  wasted, and it was made again.
- The scorer read t1210-0251's four first-scored runs at the branch's
  starting commit: the case goes on with a branch already there, the runs
  committed on it and did not push (as the brief asks), and the mirror
  still held the start. Fixed (`3f70a178`, `0ec4ab73`, reviewed: a branch
  the mirror holds unmoved is read from the run's work, where it goes on
  from the start) and those runs scored again; no other case was so.
- The build checks take the scorer's pod about 25 minutes a run (the
  strict suite twice); scoring the 32 build runs and two controls held
  the trials' namespace about 17 hours, 1.6 of them lost to a pod's end.

The decisions these needed, which no ADR covered, are in
docs/adr/0170-e3-stage1.md (Proposed). Stage 1 no longer needs the library bundle
copied for E3 (`/share/e3-library.bundle`); the host may delete it.

## 2026-12-20: the draw again, with build checks a run can pass (E3)

A dry draw, no model run: the selector with ADR new-e3-fair-builds (a
build is left out where its reference range holds a merge, where its own
change does not lay on its start, or where its tests name what only the
reference made), seed `e2`, the repository's clone alone given.

| | Stage 1's rule, records of 12-20 (358) | This rule, records of 12-20 (358) | This rule, records as at stage 1's draw (322) |
|---|---|---|---|
| Work admitted | 94: 78 builds, 16 reviews | 21: 5 builds, 16 reviews | 21: 5 builds, 16 reviews |
| Work set (8) | 7 builds, 1 review | 1 build (t1210-2052), 7 reviews | the same |
| Work reserve (2) | 2 builds | t1216-0109 (build), a review | the same |
| Hard admitted | 4: 2 builds, 2 reviews | 2 reviews | 2 reviews |

Of the 78 work builds stage 1's rule admits today, 45 are left out for a
merge between their start and their reference and 28 for tests that
name what the reference made (identifiers such as `EnvJobStarted`,
`beginAccounts`, or a file it added). The five left are t1210-0243,
t1210-0426, t1210-0637, t1210-2052 and t1216-0109; each goes on from its
start, so its own-change control is the reference's check and costs no
run more. Both hard builds merge other work.

Against stage 1's draw (ADR 0164): of its seven work builds only
t1216-0109 is admitted, the one case every run of both arms passed;
t1210-0530, t1215-0551, t1216-1255 and t1216-0351 merge other work,
t1210-2153 and t1210-0251 name the reference's own identifiers. Its
review (t1210-0146) and its two hard reviews stay. The records as they
stood then do not give stage 1's draw exactly under its own rule (90
work admitted where it said 89; not traced, the clone used then not
being at hand), but under this rule they draw the same
cases as today's records.

Laying over only the test files that name nothing of the reference's
would keep about 25 of the 33 work builds with no merge, each then
needing its control run before it is trusted; ADR new-e3-fair-builds
says why this draw leaves them out instead.
