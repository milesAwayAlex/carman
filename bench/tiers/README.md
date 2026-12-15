# Which model and effort a tier gets

ADR 0148's evaluation E2: for each kind of work of ADR 0106 (check,
scoped, work, hard), which Codex model at which effort does the work as
well as the tier's Claude model, at the least cost. The design is the
ADR's section "E2. Which Codex model and effort a tier gets"; this is its
format, selector, runner, scorers and report. The stages (E3) are run
from here, each with its cost said first.

- `records.go`, `select.go`, `case.go`: the selector and the case format
  (`tiers select`).
- `cut.go`: the mirror cut at a case's commit and the library cut at its
  time (`tiers cut-mirror`, `tiers cut-library`).
- `collect.go`: the frame of a run's words and its record from the trial
  (`tiers prompt`, `tiers collect`).
- `score.go`: the scorers and the judges' seam (`tiers score`).
- `report.go`: the report and the rule (`tiers report`).
- `scripts/bench-tiers.sh`: `select`, `run CONTEXT` (one arm in a trial of
  its own), `score`, `report`. Its head says what a run reaches.

## The set

Drawn from the dispatcher's records (`dispatcher task list --json`, which
a reader may run, or a file of it), by rule; the same records, clones and
seed give the same set. A task is a case when it is finished `done` and
collected, has a brief, a done criterion, a budget, a kind (the tier
asked), a repository (its scope, else the one repository its brief
names) whose clone is given, and none of:

- a live system's state (a cluster asked with kubectl or a context, a
  script run against one, a deploy, the installation's dispatcher's or
  node's state, production);
- a credential the trial does not hold (the code host's API, a message to
  a person, the model's from its own pod);
- what came after it: a later task, a commit made after it, an ADR
  number not yet given. An earlier task it names is given to the run as
  it stood then (its result only where it had finished).

Its starting commit is the default branch as it stood when the task was
made (the last commit before its time); a branch it names is served as
it stood then, where it had commits of its own; a commit it names that
no served branch holds is served too. Then by what the task was, each
admitted only where the records settle the result beyond the original's
own claim:

| Scorer | A task that | Its score part |
|---|---|---|
| `faults` | is a review (its title says so) of one branch served | the must-fix and should-fix findings of its report, each citing a file and line, that a later commit of that branch (before it ended) changed the lines of (give or take three) |
| `tests` | made a branch (its result or its brief names it) that had commits of its own when it finished | that commit, the test files it changed, and the repository's check (`scripts/test.sh`, else `make test`) |
| `decision` | was a decision (`--decide`) that a later task's brief names | its decision and what those later tasks were and said |
| `answer` | is none of these, a later task's brief naming it | its first line's parts in backticks, its numbers and paths |

By kind, at most 12 check, 12 scoped, 8 work and 6 hard (forty at most),
drawn by a seeded shuffle; the next two of each kind are the reserve,
kept apart for stage 0. `tiers select` writes the run part (the brief,
the done criterion, the commit, the budget, the kind and tier, the
records named) and the score part (and why each task is in or out,
`verdicts.json`) to the two directories it is given, which must be
apart. Neither is this repository's: the set is an installation's.

**Where an installation keeps them.** The run part with the
installation's definition (it holds nothing that scores). The score part
where no agent's pod mounts it and no agent's copy of the definition
holds it: on the owner's machine, or a store only the evaluating
session's pod reads. `scripts/bench-tiers.sh run` is never told where it
is, refuses a cases directory that holds any of it, and
`scripts/test.sh` holds it to that.

## A run

`scripts/bench-tiers.sh run CONTEXT --cases RUN-PART --case ID,... --arm
NAME --tier KIND=MODEL:EFFORT[@codex] --library LIBRARY --repo
HOST/OWNER/NAME=CLONE` brings up a trial (`TRIAL_PROXY`, `TRIAL_MODEL`,
`TRIAL_CLOSED`, `TRIAL_PROXY_CLOSED`, `TRIAL_HARNESS`), makes the tiers
of the arm its values' `tiers:`, and gives each case, one after another,
to its lifecycle agent as a real task: the case's brief framed the same
for every arm, its done criterion and its budget, on the tier of its
kind. `--bound` holds the trial at its meter to so many weighted tokens
a day. `--dry-run` makes what each case is given and stops.

**The library.** A git repository: the installation's library. Getting a
kept copy is the caller's: on the owner's machine,
`scripts/deploy.sh CONTEXT copy library > library.bundle` (the nightly
copy, ADR 0038) and `git clone library.bundle library`. Each case's copy
is the library at its last commit before the task was made, with any
note whose own time is later taken out.

**The Go modules.** Where the repository has a `go.mod`, its modules at
the case's commit are fetched here and served beside the mirror
(`GOPROXY`), since the trial reaches no module proxy. Other ecosystems'
packages are not served.

Each run's record (`run.json`) has its result, the trial's task state,
weighted tokens, tokens and list-price dollars by model and kind, wall
time (a stop at the plan's limit is run again from the start and counts
in nothing), turns, cut turns, compactions, hand-overs, progress lines,
who finished the task, and how closed the trial was as a probe from it
saw. Beside it: the mirror after the run (`mirror.bundle`; what the run
pushed is its result), its sessions' conversations, and what it was
given.

## Scores and the report

`tiers score` reads the score part and the runs: the answer matched;
the known faults found (at least half of them, a claim matching a fault
when it names its file and a line within ten), what else was claimed
judged; the repository's check on the run's branch, then again with the
reference's test files laid over it; the budget kept. Success needs the
budget kept. Decisions, and claims that match no known fault, go to two
judges (`--judge FAMILY=COMMAND`, two families), with the arm's name,
harness and model and every harness and family word taken out; a verdict
counts only where both say it, and where they differ the run is listed
for the evaluating session, whose reading (`--readings`, with its
reasons) settles it. **The judges are a seam**: a command that reads a
question as JSON and prints `{"verdict": "yes"|"no", "reason": ...}`.
Nothing here wires one to a model yet; the tests use made-up judges.

`tiers report` sets each arm against its kind's reference: success rate,
the paired difference (each case's mean over its runs) with a 90%
interval from resampling the cases, list-price dollars for a successful
task with its interval, points of the windows only where a factor of
medium or high confidence is given (`--factors`; else "not known"),
median wall time. The rule, as the ADR writes it: eligible where the
interval's lower end is above minus the margin (`--margin`, 15 points
unless said) and done was claimed on a failed check in no more runs than
the reference's plus one; among the eligible the least cost, arms whose
cost intervals overlap tied, the tie to the lower effort and then the
smaller model (`size` in the arms file). Check and scoped are decided;
work and hard get the same numbers as a recommendation.
