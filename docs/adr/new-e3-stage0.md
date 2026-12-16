# new-e3-stage0: What stage 0 of the tiers' evaluation settled, and why stages 1-3 do not fit the Codex plan as written

Status: Proposed (2026-12-16). Adds to ADR 0148 (E2, "Which Codex model
and effort a tier gets", and slice E3).

## Context

ADR 0148 has stage 0 run the set's reserve (two cases a kind; check and
hard had none) on Codex's default model, read for failures of protocol
and wording, and give the cost of a case, from which stages 1 to 3 are
counted. Its cost was said in weighted tokens: the reserve's budgets
were 30M, and E2's runs on the first harness used 15-29% of a budget.
Doing it met four things no document settles.

## Decision

1. **The set is the selection file, not a draw made again.** E2 drew
   the set and its reserve from the dispatcher's records as they stood
   (232 records, seed `e2`). Drawn again a day later (322 records) the
   same rule gives another set and another reserve: tasks finished since
   are eligible, and the shuffle moves. So the set is the run part E2
   wrote (`selection.json` and the cases), kept as written, and stage 0
   ran E2's reserve. An installation keeps that file with its
   definition, as ADR 0148 says; until it does, the evaluating session
   keeps the run part where no trial's pod mounts it, and the score part
   stays where E2's session left it. Reversible: a new draw before stage
   1 is a new set, said as one.

2. **Stage 0 runs on a made-up library.** Memory is not what stage 0
   reads; the installation's kept copy is fetched before stage 1. Each
   run's record says so.

3. **The cost of a case is said in the plan's points, read from the
   meter's readings around it.** The second provider has no list price
   in the installation's table, so dollars are not known; the plan's
   standing is read before and after each case, one case at a time and
   nothing else on the plan, and a case's weighted tokens are set
   against the points its windows moved. One scoped case used 354k
   weighted tokens and moved the five-hour window 16 points and the
   week 3: about 22k weighted a five-hour point, 120k a weekly point
   (low confidence: one case, whole percents, and the plan's owner's
   own use outside the installation is not seen). The plan's whole week
   is then about 12M weighted, against 30M of budgets for stage 0 alone.

4. **Stages 1 to 3 as ADR 0148 writes them do not fit this plan, and
   are not started.** Counted from the set's budgets (274M for one run
   of each case, 633M for the sweep's repeats) at 12-29% used: stage 1
   is 5.5 to 13.5 weeks of the whole plan, stage 2 38 to 93, stage 3 6
   to 16 (`bench/tiers/RESULTS.md`). And a case whose run uses more than
   one five-hour window (about 2.2M weighted: every case over about 8M
   to 18M of budget) cannot finish: the runner cancels a run the plan's
   limit stopped and makes it again from the start after the reset,
   which reaches the limit again.

## What would make it fit (the owner's choice; none is made here)

- **A smaller evaluation on this plan.** The set held to cases whose
  expected use fits one five-hour window (budgets up to about 6M: 1
  check, 8 scoped, 2 work and 1 hard case of the present set, 37.5M of
  budgets), one Codex model (the default), two efforts, two runs a
  case: some 18-44M weighted, 1.5 to 4 weeks of the whole plan, more at
  the room it leaves the agents. Check and hard then have one case each
  and decide nothing; scoped is still below the twelve the rule was
  sized for. Recommended over the alternatives, with that said.
- **A run that waits out the limit instead of starting again.** The
  session is held at the plan's limit and goes on after the reset, its
  wait not in its time. It lets large cases finish, but a run then
  spans windows and other work's use, and its cost in points is read
  less cleanly; it changes ADR 0148's rule that a stopped run counts
  neither way.
- **More room**: a plan or seats with more of it, held for the
  evaluation's weeks.

## Consequences

- Stage 0 reads the protocol and the wording on whichever reserve cases
  the owner lets run; the wording is frozen after them.
- The factor of point to weighted token gets firmer with each case run
  alone; the report says points only as finely as it allows.
