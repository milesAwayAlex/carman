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
   asks the model with nothing to act with (the first harness by the
   pod's `child-harness`, no built-in tool, no MCP server, no slash
   command; Codex by `codex exec` in a home of its own with no MCP
   server, a read-only sandbox, its shell, code mode, agents and web
   search off: its patch tool is still offered, and the sandbox refuses
   what it would write; tried, a candidate's request to write a file was
   not carried out by either), and gives it, beside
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
   run's code. The scorer's pod is a trial of its own to the runner, so
   one never starts beside the other. Its check runs as the scorer's
   user: the run's code could read what the pod holds (kept to the build
   cases' score part and the repository) and leave by DNS, the one way out
   of a closed pod, as from a trial.

3. **Controls first.** A build case's control (the reference passes its
   check; the starting commit with the reference's tests fails it) is run
   before any run of the case (`score-checks --controls`). A case whose
   control does not hold is not run: the plan's points would buy nothing.
   It is replaced from the draw's reserve, the smaller first (t1210-0426,
   0.75M of original use), as ADR 0164 says of a case that cannot run.

4. **Waiting out the limit (ADR 0164).** `run --wait-limit` is given to
   both arms' runs of a case over the agents' part of one window (the
   plugins slice, and t1215-0551, which the measured rate puts at about
   85 points, so that it never fits the agents' part and would else not
   be run), so that
   their tasks are the same: the task's deadline is the run's and a day
   more (`WAIT_MOST`), which the trial's dispatcher does not reach in a
   few five-hour waits, and the runner holds the run to its own deadline
   by working time (no platform warning or wrap-up turn, for either arm)
   and the whole to the deadline and the day: a run held at a weekly
   limit, or escalated while held, is cancelled and said so. A wait is
   from the session's limited idle report to the next pod started for it;
   a run's time held is the union of its sessions' waits; the first call
   after a wait is read from the conversation (its tokens, and on Codex
   the five-hour standing that answer and the next said) and reported
   apart.

5. **Pace.** A Codex run is started when the plan's five-hour window has
   room for it: its expected five-hour points (ADR 0164: 23 a million of
   original use at high) within the agents' part of the window, else it
   waits for the reset. The plugins slice starts at a fresh window and
   reaches the plan's limit, as ADR 0164's recommendation, which the owner
   took, implies: that window's last 15 points, the owner's, are used
   once (and t1215-0551's, which the same holds of). No run is started
   that the agents' share of the week (about 75
   points) or stage 1's 165 points in all cannot hold. One bench trial is
   up at a time (E2), so the reference's runs go between Codex's, while
   the first provider's seven-day windows are under the admission line;
   a Codex run that has room goes first. The expected points are ADR
   0164's until runs are measured, then what the runs made moved of each
   window a million of original use (never below ADR 0164's): the first
   work run moved about 26 five-hour and 5 weekly points for 0.78M of
   original use, nearly twice ADR 0164's weekly figure, at which the
   draw's 22 Codex runs would not fit in 165 points. So every case's
   first run is made before any case's second (work, then hard, then
   the second runs), and the runs stage 1's points cannot hold are said
   in the report, not made. A run is started only where it fits in what
   is left of the evaluating session's pod, which is ended at its
   deadline with everything it runs (12 h, ADR 0099): the driver hands
   over to a fresh pod rather than start one that would be cut. Smaller
   Codex runs later in the order use what a large one waiting for a fresh
   window leaves. All are reversible: the order is a queue file, the
   estimates are read again before each run.

6. **A run the model could not be reached for is no run.** A run whose
   requests the trial's egress answered for hours with "could not reach
   the model's API" until its task's wait ran out (one reference run,
   2026-12-19 22:28 to 12-20 02:16 UTC) is counted neither way, as a run
   the meter refused is (ADR 0148), kept apart from the results with its
   tokens counted as wasted, and made again.

7. **A run that escalates for access the trial does not give is scored as
   made.** Several cases ask for a cluster's context, a trial's image
   builder or review children the trial's tier map refuses; a closed
   trial has none of them. The run's task is ended at its escalation (no
   answer comes in a trial) and the check scores what it pushed, as for
   any run. The report sets apart a case all of whose runs escalated
   this way: it shows how each arm deals with access it lacks, not how
   well it builds.

8. **The build checks are scored between trials, in parts.** A build
   run's check is the strict suite twice (its own tests, then the
   reference's laid over), about 25 minutes a run, so the scorer's pod
   holds the namespace for hours. It is run as jobs of the queue between
   trials, each part (an arm's runs of one round) fitted in what is
   left of the evaluating session's pod, so that a pod's end does not
   cut it and no run is scored twice.

9. **Plans change under a run.** The Codex plan the installation signed
   in with changed during stage 1 (from one with a five-hour window to
   one with none, and a weekly point worth several times as many
   weighted tokens). The pace reads the plan's windows from each run's
   answers, so the queue went on: Codex runs back to back while the week
   had room. Costs are reported under each plan apart, by when the run
   was made.

## Consequences

- Judging costs a few thousand tokens a finding on each family, not a
  session's worth; what a judge with tools would have found that the
  cited lines do not show is not found.
- A case found unscorable before its runs costs nothing on the plan.
- The plugins slice's runs are comparable to the others' only with its
  first call after the wait taken out, which the record allows.
