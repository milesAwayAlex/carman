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
| `faults` | is a review (its title says so) of one branch served | the must-fix and should-fix findings of its report, each citing a file and line, that a later commit of that branch (before it ended) changed the lines of (give or take three), with that commit |
| `tests` | made a branch its brief names (so a run is told where its result goes) that had commits of its own when it finished | that commit, the test files it changed, and the repository's check (`scripts/test.sh`, else `make test`) |
| `decision` | was a decision (`--decide`) that a later task's brief names | its decision and what those later tasks were and said |
| `answer` | is none of these, a later task's brief naming it and carrying part of its answer | its first line's parts in backticks, its numbers (whole, dates and times left out) and paths |

By kind, at most 12 check, 12 scoped, 8 work and 6 hard (forty at most),
drawn by a seeded shuffle; the next two of each kind are the reserve,
kept apart for stage 0 (`select` says where a kind has too few for it). `tiers select` writes the run part (the brief,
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
HOST/OWNER/NAME=CLONE` brings up a trial for each case, one after
another (`TRIAL_PROXY`, `TRIAL_MODEL`, `TRIAL_CLOSED`,
`TRIAL_PROXY_CLOSED`, `TRIAL_HARNESS`), makes the tiers of the arm its
values' `tiers:`, gives the case to its lifecycle agent as a real task
(the case's brief framed the same for every arm, its done criterion and
its budget, on the tier of its kind) and takes the trial down. A trial
is a case's alone because its dispatcher holds every task made in it,
and an agent may list them. One bench trial is up in the namespace at a
time, and a run waits for the namespace's quota: a pod closed to the
world still reaches the namespace's other pods (another trial's mirror,
which takes pushes, and its memory). A probe from the trial, straight
out to the code host and to an address by number and through the proxy,
must find it closed, or the run stops; `--open` lets it go on with
direct egress open (where the installation has not deployed the
sandbox's `to-the-world` yet), and the run's record and the report say
so. `--bound` holds the trial at its meter to so many weighted tokens a
day; a task the wait outlives (`--deadline`) is cancelled. `--prices`
gives list prices for models the table does not hold (the second
provider's). `--dry-run` makes what each case is given and stops.

What a run can still reach: the trial's proxy passes the model's API,
and the harness's own search is off by its configuration, not by the
proxy, so an agent that calls the model's API itself with a search tool
is not stopped; and the namespace's DNS.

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
when a place it names is the fault's file and a line within ten, a span
of more than twenty lines naming none, one claim to one fault; a
table's rows and every place an item names are read), what else was
claimed judged, and no more claims both judges call no fault than faults
found; the reference's check on the run's branch, then again with the
reference's test files laid over it; the budget kept. The check is the
reference's own (a run that changed its check is checked as the case
was), runs with none of the scorer's environment but its tools' paths
and Go's caches, in a process group its timeout ends, and writes nothing
through a link in the run's tree. It is still the run's code, run where
the scorer runs: run `tiers score` where nothing else is to be read (a
pod of its own, with the score part and the runs only). Success needs the
budget kept. Decisions, and claims that match no known fault, go to two
judges (`--judge FAMILY=COMMAND`, two families), with the arm's name,
harness and model and every harness and family word taken out; a verdict
counts only where both say it, and where they differ the run is listed
for the evaluating session, whose reading (`--readings`, keyed
CASE/ARM/TASK for the one run, with its reasons) settles it. **The judges are a seam**: a command that reads a
question as JSON and prints `{"verdict": "yes"|"no", "reason": ...}`.
Nothing here wires one to a model yet; the tests use made-up judges.

`tiers report` sets each arm in the arms file (a score of any other is
refused) against its kind's reference: success rate,
the paired difference (each case's mean over its runs) with a 90%
interval from resampling the cases, list-price dollars for a successful
task with its interval, points of the windows only where a factor of
medium or high confidence is given (`--factors`; else "not known"),
median wall time, whether the screen would drop it (fewer successes than
half the reference's), and the runs a probe did not find closed. The
rule, as the ADR writes it: eligible where the
interval's lower end is above minus the margin (`--margin`, 15 points
unless said) and done was claimed on a failed check in no more runs than
the reference's plus one; among the eligible the least cost (in dollars; in points where every
eligible arm has a factor of medium or high confidence), arms whose
cost intervals overlap tied, the tie to the lower effort and then the
smaller model (`size` in the arms file). Check and scoped are decided;
work and hard get the same numbers as a recommendation.

## Left as they are, and why

- **The check is still the run's code.** Its entry (`scripts/test.sh`
  or the `Makefile`) is the reference's, but what that runs (a script it
  sources, the Go packages and their tests) is the run's. Hence: run
  `tiers score` in a place of its own. `tiers score` needs the
  reference repository's clone (`--repo`) for every `tests` case. Go's
  caches are the scorer's (`go env`), so a check builds offline where
  the scorer has built the repository before.
- **The probe runs from the trial's mirror pod**, which carries the same
  label as the session pods (`closed-to-world`, from `TRIAL_CLOSED`); it
  tries the code host and one address by number over IPv4. The
  namespace's DNS stays reachable.
- **The Go module cache is the runner's**, kept between cases, so a
  case's module proxy may serve versions another case's commit needed:
  dependencies' released versions, not anything of the case's own
  repository.
- **Pushes**: the mirror's stand-in reads a request by its length, so the
  agents' git is given `http.postBuffer` of 500 MiB, which keeps a push
  from being sent in chunks.
- **What a run leaves** (its conversations, its mirror) is copied
  without a bound on size.
- **A case's kind is the tier asked**, as ADR 0106 sorts the work: a
  check-tier build is a check case.
- **A judge is a command line split at spaces**: give a script where it
  needs quoted arguments.
- **The report decides on the scores it is given**: give it the
  confirmation stage's runs alone when deciding.
