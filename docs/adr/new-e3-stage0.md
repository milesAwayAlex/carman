# new-e3-stage0: What stage 0 of the tiers' evaluation settled, and an evaluation of work and hard that fits the Codex plan

Status: Proposed (2026-12-17). Adds to ADR 0148 (E2, "Which Codex model
and effort a tier gets", and slice E3).

## Context

ADR 0148 has stage 0 run the set's reserve (two cases a kind; check and
hard had none) on Codex's default model, read for failures of protocol
and wording, and give the cost of a case, from which stages 1 to 3 are
counted. Its cost was said in weighted tokens. The plan turned out to
be far smaller than the stages: one scoped case of 354k weighted moved
the week 3 points. The owner then had two work cases run, one per
five-hour window, up to 30% of the plan's week, and asked for an
evaluation proposed around work and hard, the work he wants to offload
to Codex on its heavy models. Check and scoped matter less to him. The
evaluation is counted from the tasks' original use (the dispatcher's
records), not from their budgets, and the set is drawn again with the
selector's fix (below).

## Decision

1. **The set is a selection file, not a draw made again.** E2 drew the
   set and its reserve from the dispatcher's records as they stood (232
   records, seed `e2`). Drawn again a day later (322 records) the same
   rule gives another set and another reserve: tasks finished since are
   eligible, and the shuffle moves. Stage 0 ran E2's reserve from the
   run part E2 wrote. An installation keeps that file with its
   definition, as ADR 0148 says; until it does, the evaluating session
   keeps the run part where no trial's pod mounts it, and the score
   part stays where E2's session left it. A new draw is a new set, said
   as one: the one below, made with the selector's fix, is proposed to
   the owner, not taken.

2. **Stage 0 runs on a made-up library.** Memory is not what stage 0
   reads; the installation's kept copy is fetched before the evaluation.
   Each run's record says so.

3. **The cost of a case is said in the plan's points, read from the
   meter's readings around it, one case at a time and nothing else on
   the plan.** The second provider has no list price in the
   installation's table. Two cases give about 29k weighted tokens a
   five-hour point (22k and 33k) and 185k a weekly point (120k and
   236k): a five-hour window about 2.9M weighted, 2.5M of it the
   agents', and a week about 19M, 14M of it the agents'. The points
   follow uncached input and output (9.4k and 8.3k a five-hour point)
   more closely than weighted tokens, so a factor in weighted tokens
   holds for work like that it was measured on. Low confidence: two
   cases, 7 points of the week (`bench/tiers/RESULTS.md`).

4. **A case's cost on Codex is counted as its original use times what
   the stage 0 runs used of theirs**: 0.61 (scoped, medium) and 0.69
   (work, high), 0.65 taken. The set's budgets overstated cost about six
   times; the earlier estimates from them (stages 1 to 3 at 6 to 93
   weeks of the plan) are withdrawn.

5. **A brief whose standing rule is `kubectl only with --context NAME`
   is not a use of a cluster.** The selector read that line, which many
   briefs carry, as a live system and left the case out; a check or a
   trial run on a cluster still does. With the fix, a draw admits 88
   work cases (28 more) and 4 hard ones (1 or 2 before).

6. **Records a brief names that would take it over the dispatcher's
   32 KiB are served as a file beside the mirror's modules**, and the
   brief names it; a brief that fits is given as before. Case 2 of stage
   0 was refused at task create without it.

7. **The generated instructions are frozen as they are.** Both stage 0
   runs said progress, finished through the dispatcher and misread no
   hook or instruction; no wording was changed.

## The proposal: work and hard on the heavy models (the owner's choice)

**Cases.** The new draw (seed `e2`, 322 records, the selector's fix):

- Work: its set of 8 and its reserve of 2, all 10 run (the wording is
  frozen, so the reserve is not needed for a shakedown): 15.2M of
  original use, 0.22M to 5.69M a case.
- Hard: three of its four. Two reviews with a known fault (1.20M,
  1.33M) and the sandbox-in-pod build (3.04M), 5.6M in all. The
  permit-deny build (33.5M with its children) is left out: one run is
  about 21.7M on Codex, more than a week of the agents' room.

Hard has not enough that can be scored to decide anything: 3 cases,
where ADR 0148 already found 6 too few for its rule. Of the 31 hard
tasks, the rest are reviews no later commit settled (8), reviews of no
one branch (4), uses of a live system or a credential (12) and three
others. Hard is run beside work and reported case by case, as evidence
for the owner's reading, not as a rate. Work's 10 cases are reported
the same way with a recommendation, as ADR 0148 says for work (one case
is ten points).

**Models and efforts.** The heavy ones of the plan's catalogue:
gpt-6.3-astra (the default, "most capable") at high (the
installation's Codex work and hard tiers today) and xhigh, and
gpt-6.2-astra ("for complex coding") at high. Max is left for after
xhigh: nothing measures what it costs. Ultra and persistent are left
out: they are made for runs longer than a case. The trials' meter
admits only gpt-6.3-astra and gpt-6-luna of Codex's models today, so
gpt-6.2-astra needs a change to the meter's definition (the owner's;
no credential or access is new).

**Runs.** Two a case on each arm, ADR 0148's sweep for work and hard,
and the reference (the installation's Claude tiers) twice a case on its
own accounts. A screen is not needed with this few arms. The confirm
stage is kept only for the full option.

**Cost.** Per case, a run at high is its original use times 0.65; xhigh
is taken at 1.5 times high (an assumption, the first run measures it).
A run of a work case is 0.06 to 1.5 of the agents' five-hour windows
(0.14M to 3.7M), a hard case 0.3 to 0.8; once over the ten work cases
is 4.0 windows (9.9M), over the three hard ones 1.5 (3.6M).

| Option | Runs on Codex | Weighted | Agents' five-hour windows | Weeks of the agents' room (14M) | Weeks of the whole plan (19M) |
|---|---|---|---|---|---|
| A: one arm, gpt-6.3-astra high | 13 cases x 2 | 27M | 11 | 1.9 | 1.4 |
| B: A and xhigh | 13 x 2 x 2 arms | 68M | 27 | 4.8 | 3.6 |
| C: B and gpt-6.2-astra high, and the chosen arm confirmed (2 runs more) | 13 x 2 x 3 + 13 x 2 | 128M | 51 | 9.2 | 6.7 |

The ranges carry the factor's spread: a week of 14M to 26M weighted
makes A 1.0 to 1.9 weeks of the plan, C 4.9 to 9.2. The agents get
about 5.4 of a week's five-hour windows, so the week binds, not the
window: A fits two weeks of the present plan with nothing else on it,
B and C do not. With about five times the present limits, B runs in one
week and C in two. The reference's runs (41.6M of original use at two
runs a case) are on the first provider's accounts, not on this plan.

Recommended: A first. It says whether Codex at its default heavy
setting does work and hard as well as the reference on the cases that
can be scored. Then xhigh, and the second model, only where A falls
short and the plan's room is raised.

**Large cases, and waiting out the limit.** Under ADR 0148's rule a run
the plan stopped is made again from the start after the reset, so a
case over one window (original use over about 3.8M at high, 2.6M at
xhigh: of the draw, the bench-transfer slice at 5.69M, and the
permit-deny build) never finishes. The other way, holding the session
at the limit and going on after the reset (the dispatcher already holds
a limited session for its wake), costs in clean measurement:

- About 15 to 25 five-hour points a crossing. After a wait of up to five
  hours the provider's cache of the session's context is gone, and the
  next call reads the whole context fresh (case 2's ran to 216k tokens;
  at about 8.7k uncached tokens a point). A run in one piece does not
  pay it, so the run's cost includes a cost of the plan's limit. It can
  be measured on the first call after each reset and reported apart.
  For the bench-transfer slice (about 1.5 windows) that is some 15%
  more. For the permit-deny build (about nine windows, and more than
  the agents' week, so it also waits for the weekly reset) it is a
  window or two more, and some two weeks of calendar time a run.
- A point reading in whole percents at each end of each piece: k pieces
  carry about k points of error against some 85 a piece, which is small.
- Nothing else can use the plan's agents' room while a held run waits.
  So a large case holds the plan's other Codex work for as long as it
  spans.
- The wait is left out of the run's time, as ADR 0148 already says. The
  runner then has to keep the trial and the deadline across it instead
  of cancelling (`scripts/bench-tiers.sh` breaks off a limited run
  today). A run that waits is the same to its model, so its score is
  comparable; ADR 0148's "a stopped run counts neither way" becomes "a
  stopped run waits and goes on" for these cases.

Recommended: wait out the limit for the one work case over a window
(that case only, its crossing cost reported apart), and leave the
permit-deny build out unless the plan is raised.

## Consequences

- The wording of the generated instructions is frozen after stage 0.
- The factor of point to weighted token gets firmer with each case run
  alone; the report says points only as finely as it allows.
- The evaluation is not started until the owner picks an option and the
  draw; the meter's definition changes only if he picks the second
  model.
