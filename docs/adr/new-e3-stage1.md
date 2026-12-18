# new-e3-stage1: How stage 1 of the tiers' evaluation is run where ADRs 0148 and 0164 are silent

Status: Proposed (2026-12-18). Adds to ADR 0148 (E2, "What slice E2
settled") and ADR 0164 (option A, the owner's choice). Each point is
reversible: it changes how the runs are made and scored, not what a case
fixes.

## Context

The owner chose option A of ADR 0164: gpt-6.3-astra at high on the
draw's 8 work and 3 hard cases, two runs a case, against the reference
(the installation's Claude tiers) twice a case, the plan's five-hour
windows used and the week held to the agents' share. E2 left the judges
unwired, the place a build's check runs unmade, and a run over one
window impossible to finish; ADR 0164 recommended waiting out the limit
for those. Several things the runs need no document says.

## Decision

1. **The judges are each family's scoped tier, given no tool.** A judge
   is asked whether one finding is a real fault: one surface against a
   stated promise, the scoped kind of ADR 0106. `bench/tiers/judge.sh`
   asks the model by the pod's `child-harness` with no tool (the first
   harness `--tools ""`; Codex with its shell, unified exec, image view
   and sleep switched off, in an empty directory), and gives it, beside
   the question and the known faults, the lines the finding cites at the
   commit reviewed, forty either side, so that it reads the code and not
   the claim alone. A judge with no tool cannot act on what a run's words
   ask of it, which the fence alone does not ensure. The Codex judge's
   use is on the plan and is counted in stage 1's points.

2. **A build is scored in a pod of its own; the rest where the judges
   are.** `scripts/bench-tiers.sh score-checks` makes the place E2 left to
   E3: a pod in the trials' namespace, closed to the world, with no
   service account's token, holding the score part, the build cases'
   runs, the repository and the modules, and nothing of the evaluating
   session's. The judges need the model's credential, which that pod
   must not hold, so the reviews are scored in the evaluating session's
   pod (`tiers score --only faults,answer,decision`), which never runs a
   run's code.

3. **Controls first.** A build case's control (the reference passes its
   check; the starting commit with the reference's tests fails it) is run
   before any run of the case (`score-checks --controls`). A case whose
   control does not hold is not run: the plan's points would buy nothing.
   It is replaced from the draw's reserve, the smaller first (t1210-0426,
   0.75M of original use), as ADR 0164 says of a case that cannot run.

4. **Waiting out the limit (ADR 0164).** `run --wait-limit` is given to
   both arms' runs of a case over one window (the plugins slice), so that
   their tasks are the same: the task's deadline is the run's and ten
   hours more (two waits), which the trial's dispatcher then never
   reaches in a wait, and the runner holds the run to its own deadline by
   working time. A wait is from the session's limited idle report to its
   next wake; the first call after it is read from the conversation (its
   tokens, and on Codex the five-hour standing that answer and the next
   said) and reported apart.

5. **Pace.** A Codex run is started when the plan's five-hour window has
   room for it: its expected five-hour points (ADR 0164: 23 a million of
   original use at high) within the agents' part of the window, else it
   waits for the reset. The plugins slice starts at a fresh window and
   reaches the plan's limit, as ADR 0164's recommendation, which the owner
   took, implies: that window's last 15 points, the owner's, are used
   once. No run is started that the agents' share of the week (about 75
   points) or stage 1's 165 points in all cannot hold. One bench trial is
   up at a time (E2), so the reference's runs go between Codex's, while
   the first provider's seven-day windows are under the admission line;
   a Codex run that has room goes first.

## Consequences

- Judging costs a few thousand tokens a finding on each family, not a
  session's worth; what a judge with tools would have found that the
  cited lines do not show is not found.
- A case found unscorable before its runs costs nothing on the plan.
- The plugins slice's runs are comparable to the others' only with its
  first call after the wait taken out, which the record allows.
