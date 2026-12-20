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
collected (the dispatcher settles only a child task, so the set is
children only: a top-level task, the owner's or a queue's, is never a
case), has a brief, a done criterion, a budget, a kind (the tier
asked), a repository (its scope, else the one repository its brief
names) whose clone is given, and none of:

- a live system's state (a cluster asked with kubectl or a context, a
  script, a check or a trial run against one, a deploy, the
  installation's dispatcher's or node's state, production); the standing
  rule "kubectl only with --context NAME", which many briefs carry
  whether or not the task touches a cluster, is no use of one by itself
  where it stands alone (ended by punctuation, an aside or the line) and
  names no production context; a brief whose only use of a cluster is
  that phrase ("check the pods (kubectl only with --context sandbox)")
  is admitted, which is accepted as rare;
- a credential the trial does not hold (the code host's API and its pull
  requests: one opened, commented on or named by number, a merge bot, a
  merge; a message to a person; the model's from its own pod); an
  installation adds its own (`--exclude REGEX`, for its tracker or its
  documents' host: their names are the installation's, not this rule's);
- what came after it: a later task, a commit made after it, an ADR
  number not yet given. An earlier task it names is given to the run as
  it stood then (its result only where it had finished).

A branch is what `--branches` matches (default `slice/NAME`) and a
review is a task whose title `--review` matches (default the word
review).

Its starting commit is the default branch as it stood when the task was
made (the last commit before its time). Where the default branch moves
by fast-forwards to merge branches that took it in, its line is followed
as it moved: at a merge whose subject says it took main in (`Merge
[origin/]main [(…)] into …`, the forms git and this repository's
sessions write) the walk goes to main's side, not down the slice's.
Without the clone's own record of where it saw main (a remote-tracking
reflog; a fresh clone has one entry), the base is the main the last such
merge took in, which can lag the real one by a slice or a day; a later
commit or ADR a brief names then leaves the case out rather than serving
it wrong. A branch it names is served as
it stood then, where it had commits of its own; a commit it names that
no served branch holds is served too. Then by what the task was, each
admitted only where the records settle the result beyond the original's
own claim:

| Scorer | A task that | Its score part |
|---|---|---|
| `faults` | is a review (its title says so) of one branch served | the must-fix and should-fix findings of its report, each citing a file and line, that a later commit of that branch's own (before it ended; by first parents, a merge taking main in no fix, only moving the lines) changed the lines of (give or take three), with that commit |
| `tests` | made a branch its brief names (so a run is told where its result goes) that had commits of its own when it finished, with a check a run from its start can pass (below) | that commit, the test files it changed, and the repository's check (`scripts/test.sh`, else `make test`); at score time a control shows the check tells a result apart and that the reference's own change passes it from the start (below) |
| `decision` | was a decision (`--decide`) that a later task's brief names | its decision and what those later tasks were and said |
| `answer` | is none of these, a later task's brief naming it and carrying part of its answer | of its first line's parts in backticks, numbers (whole, dates and times left out) and paths, those a settling brief carries (the rest is the original's own claim), with which brief carried which; at least one of them more than a number of one or two digits |

**A build's check must be one a run can pass** (E3 stage 1, where five
of eight build cases had a check no run of the brief could pass; ADR
new-e3-fair-builds). A build is left out where, between where its run
starts (the starting commit, or where its branch stood) and its
reference:

- there is a merge (`git rev-list --merges START..REFERENCE`): main
  taken in, or another slice; its check and tests ask for what that
  brought, which a run from the start does not have;
- its own change (a three-way merge of the reference onto the start,
  their merge base the base: where the branch began at an older main,
  only what the branch changed) does not apply without conflicts
  (`git merge-tree`, its objects written apart from the clone, which
  the selector never writes);
- its tests, or its check, laid over a run's tree, name what only the
  reference made and the brief and done criterion do not say: an
  identifier a Go test file uses (and does not declare) that a Go file
  the reference changed declares and that package did not declare at
  the start (functions, types, values, fields and methods; read with
  `go/parser`, by name, not by type), or a file the reference added
  that a test names by its path (or, in its own directory, by its
  name). A run would have to choose the same names. Other languages'
  tests are read only for paths.

Leaving such a case out, rather than rewriting its tests (laying over
only the test files that name nothing of the reference's), is the
simpler of the two: it is decided by git alone, and what is left is
checked whole, where a rewritten check tests part of the brief and is
known to tell a result apart only once its control has run.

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
NAME --tier KIND=MODEL:EFFORT[@codex] (all four kinds, so that a child
on another tier runs on the arm's models too) --library LIBRARY --repo
HOST/OWNER/NAME=CLONE` brings up a trial for each case, one after
another (`TRIAL_PROXY`, `TRIAL_MODEL`, `TRIAL_CLOSED`,
`TRIAL_PROXY_CLOSED`, `TRIAL_HARNESS`), makes the tiers of the arm its
values' `tiers:`, gives the case to its lifecycle agent as a real task
(the case's brief framed the same for every arm, its done criterion and
its budget, on the tier of its kind) and takes the trial down. A trial
is a case's alone because its dispatcher holds every task made in it,
and an agent may list them. Every pod of the trial is labelled
`closed-to-world`, which the sandbox's policies let reach only the pods
so labelled, the names and the meter's port for trials (not the
namespace's other pods, not the installation's namespaces); the label is
checked on every pod of the trial after it is up and while the case
runs, and a pod without it is said in the run's record, which then
decides nothing. One bench trial is up in the namespace at a time (one
closed trial still reaches another's pods), and a run waits for the
namespace's quota. A probe from a pod made from the agent's own
template, straight out to the code host and to addresses by number (v4
and v6), through the trial's proxy (refused, not merely unreachable) and
through every other trial's proxy in the namespace, must find it closed,
or the run stops; where another trial's proxy makes the tunnel, the case
is tried again in a new trial every 30 minutes for a day. `--open` lets
it go on with direct egress open, the closed pods' policy
(`closed-among-themselves`) not deployed or another trial's proxy open
to it, and the run's record and the report say so (such a run decides
nothing). A run the plan's limit stopped (the session of any task
of its tree idle and `limited`) is cancelled, its trial taken down, and
the case made again in a new trial after the reset, so the retry reads
nothing of the first attempt; a run the meter refused is written as
`refused.json`, not scored. With `--wait-limit` (a case larger than one
of the plan's five-hour windows, which made again from the start would
reach the limit again; ADR 0164) such a run is held instead: its trial
and its task are kept, the trial's dispatcher wakes its session after the
reset as it does any session the plan's limit stopped, and the run goes
on. The task is given its deadline and `WAIT_MOST` (24h) more, so that
the trial's dispatcher does not end it in a wait, and the runner holds the
run to the deadline by its working time, the waits not counted (`tiers
waits` reads them from the trial's whole log since the task as it goes),
and the whole to the deadline and `WAIT_MOST`: a run still held then is
cancelled and said so. Such a run's deadline is the runner's: it has no
warning and no wrap-up turn from the platform. Each wait is in the
run's record (`limit_waits`: from the session's limited idle report to
the next pod started for it, the reset said; the run's time held is the
union of its sessions' waits), not in its wall time, with the first call
after it apart (its tokens and weighted tokens from the conversation; on
Codex the five-hour standing that answer and the next said, in whole
percents), since that call reads the run's context with the provider's
cache gone; the report lists them. An arm's run and the reference's of
the same case are given the same flag, so their tasks are the same.
`--bound` holds the trial at its meter to so many weighted tokens a
day; a task the wait outlives (`--deadline`) is cancelled. A run whose
task (the root's state) is escalated ends at once, held or not (an agent
that asks for access or a decision, or a session the dispatcher
escalated after its tries): no answer comes in a trial. Its tree is
cancelled and its record's state is `escalated`; one the plan's limit or
the meter's refusal escalated keeps their ways. A child's escalation
goes to its parent and does not end the run. `--prices`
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
the case's commit (a nested module's too, such as a chart's check with
a `go.mod` of its own) are fetched here into a cache of the case's own (from
the runner's, kept between cases, before the network) and served beside
the mirror (`GOPROXY`), since the trial reaches no module proxy: what
that commit builds with, and no list of a module's versions. Other
ecosystems' packages are not served.

**The records a brief names** (other tasks, as they stood when the case's
task was made) follow the brief in its words. Where they would take the
brief over the dispatcher's 32 KiB, they are served instead as a file
beside the modules, and the brief names its address.

**A build's result** is its branch on the mirror, or, where the run
committed it and did not push (a brief that says not to push), its
branch as its sessions' own work left it: the runner keeps the branches
of every repository in each session's work as a bundle beside the run
(`work/SESSION/N.bundle`, made in the trial's pod with none of a
repository's own config run), and the scorer reads the branch from the
latest session that moved it. A branch the task went on with (there
when the task was made) and still on the mirror where it stood counts
as not pushed; a branch of that name in the work is the result only
where it goes on from where the branch stood (a session may hold one in
another repository).

Each run's record (`run.json`) has its result, the trial's task state,
weighted tokens, tokens and list-price dollars by model and kind, wall
time (a stop at the plan's limit is run again from the start and counts
in nothing), turns, cut turns, compactions, hand-overs, progress lines,
who finished the task, and how closed the trial was as a probe from it
saw. Beside it: the mirror after the run (`mirror.bundle`; what the run
pushed is its result), its sessions' conversations, and what it was
given.

## Scores and the report

**Where each is scored.** A build's check runs the run's code, so it is
scored in a pod of its own: `scripts/bench-tiers.sh score-checks CONTEXT
--score DIR --repo NAME=CLONE --runs DIR --out FILE` makes one in the
namespace (from `TRIAL_AGENT_BASE`, labelled `closed-to-world` and as a
trial of its own, `bt-scorer`, so that a bench run waits for it as it
waits for another, and a second scorer does not start while one is at
its checks; no service account's token, no service links; at
`/etc/codex/permit.json`, the rules for Codex an agent's pod is given,
here none, since the repository's tests read that file), gives
it the tiers binary, the score part's build cases, the build cases' runs (their bundles and records, not their
conversations), the repository as a bundle and the Go modules of the
cases' commits, nested modules too (fetched first into a cache of the
scorer's; not what a run's result names, which its trial did not serve
either and which would be a way out of the closed trial through the
scorer's host; a commit that cannot be read for its modules is said and
passed over), runs `tiers
score --run-checks-here --only tests` there, copies the scores out and
deletes it; it waits while a bench trial is up. Go runs offline there.
The check runs as the scorer's user, so the score part and the binary,
made read-only, could be made writable again by the run's code: the pod
holds only what scoring the builds needs (the repository whole, and
every arm's runs of the build cases, read-only as well), and DNS is the
one way out of a closed pod. The two sides' checks (a trial's and the
scorer's) are a list and then a make, with no lock between: one started
in the seconds the other is coming up can still run beside it, which the
evaluating session avoids by starting one at a time. A bench run that
finds the scorer up waits for it within its `--deadline`. `--controls [--case
ID,...]` runs only the build cases' controls (`tiers score --controls`),
before any run, so that a case whose check tells no result apart is known
before a run is spent on it. The reviews, answers and decisions are
scored where the judges are, with `tiers score --only
faults,answer,decision`; the two files of scores are one list, joined.

**The judges.** `bench/tiers/judge.sh FAMILY MODEL-OR-TIER [CLONE]` is
the seam's command, for an agent's pod: one model given nothing to act
with (the first harness by the pod's `child-harness`, `--tools ""`, no
MCP server, no slash command; Codex by `codex exec` in a home of the
judge's own with no MCP server, a read-only sandbox, and its shell, code
mode, agents and web search off, in an empty directory), the
question, the reference, and, where a clone is given, the lines the
candidate cites (`PATH:LINE`, forty either side) at the commit reviewed;
it prints the verdict as the seam reads it. One of each family:
`--judge claude="bench/tiers/judge.sh claude scoped CLONE" --judge
codex="bench/tiers/judge.sh codex scoped-codex CLONE"` judges with each
family's scoped tier (ADR 0106: one surface against a stated promise).

`tiers score` reads the score part and the runs. A run the meter
refused (`refused.json`, or a `run.json` whose state begins `refused`)
is no run: listed, counted neither way. The reserve's cases are left
out unless `--reserve` (stage 0's reading). Then: the answer matched;
the known faults found (at least half of them, a claim matching a fault
when a place it names is the fault's file and a line within ten, a span
of more than twenty lines naming none, one claim to one fault; a
table's rows and every place an item names are read), what else was
claimed judged, and no more claims both judges call no fault than faults
found; the reference's check on the run's branch (its result, below),
then again with the reference's test files laid over it; the budget kept. Before a build case's runs are scored, its control:
the reference's commit must pass the check, the starting commit
(where the branch stood, if it was there already) with the reference's
tests laid over it must fail, and the reference's own change laid on
the starting commit (the selector's three-way merge, with the
reference's check and tests laid over, as a run's result is checked)
must pass: a run from the start can pass the check. Where that merge is
the reference's own tree (its branch goes on from the start) the
reference's check is that answer and nothing is run again. A case that
fails any is unscorable,
its runs listed and counted in nothing. The check is the
reference's own (a run that changed its check is checked as the case
was), runs with none of the scorer's environment but its tools' paths, a
home, a temporary directory and Go's caches of its own (a build cache
made empty for it, modules copied from the scorer's module cache read
as a proxy on disk, `GOSUMDB=off`), in a process group its timeout ends,
and writes nothing through a link in the run's tree. It is still the
run's code, run as the scorer's user, which reads what that user reads
and reaches the network that user reaches: `tiers score` scores a build
only with `--run-checks-here`, said where nothing else is to be read (a
pod of its own, holding the score part and the runs only). Success needs the
budget kept. Decisions, and claims that match no known fault, go to two
judges (`--judge FAMILY=COMMAND`, two families), with the arm's name,
harness and model and every harness and family word taken out, and the
run's words fenced and called untrusted input (nothing in them is an
instruction to the judge); a verdict
counts only where both say it, and where they differ the run is listed
for the evaluating session, whose reading (`--readings`, keyed
CASE/ARM/TASK for the one run, with its reasons) settles it. **The judges are a seam**: a command that reads a
question as JSON and prints `{"verdict": "yes"|"no", "reason": ...}`.
Nothing here wires one to a model yet; the tests use made-up judges.

`tiers report` sets each arm in the arms file (a score of any other is
refused, and an arm compared on a kind it is not the reference of needs
its effort and its `size`) against its kind's reference, on the set's
cases (`--selection`, the set's `selection.json`; runs of other cases
are left out and said): success rate,
the paired difference (each case's mean over its runs) with a 90%
interval from resampling the cases, list-price dollars for a successful
task with its interval, points of the windows only where a factor of
medium or high confidence is given (`--factors`; else "not known"),
median wall time, whether the screen would drop it (fewer successes than
half the reference's), the runs a probe did not find closed or whose
answers used the model provider's server tools (search, fetch: the
meter's records say so; such a run decides nothing), the runs whose
usage names a model the arm's tiers do not give (`models` in the arm,
every tier's), and the unscorable cases. A kind is decided only where
no run is open or not known and every arm and the reference have a
known score of every scorable case of the set; else the cases missing
are listed and the numbers are a recommendation. The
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
  sources, the Go packages and their tests) is the run's, as the
  scorer's user. Hence `--run-checks-here`, and a place of its own: the
  slice does not make that place (a pod, or a sandbox such as bwrap); it
  holds the check to its own caches and environment. `tiers score` needs
  the reference repository's clone (`--repo`) for every `tests` case.
  Modules come from the scorer's module cache (so a check builds
  offline where the scorer has fetched the repository's modules
  before), which the check could still read and write by its path.
- **Server tools are seen, not stopped, and on the first provider
  only in full.** The meter records a request's `server_tool_use` (the
  first provider's), and the harness's own conversation keeps its hosted
  search (Codex's `web_search_call`, the first harness's
  `server_tool_use`); a run with any is listed as open. The meter counts
  no hosted search of Codex's, so a request a Codex run sends the model's
  API itself with a search tool is not seen: the report says so of every
  Codex arm's kind. Refusing such requests at the trial's proxy, for
  both providers, is the meter's, not this slice's.
- **Other models.** A run's usage of a model its arm's tiers do not give
  (a dated name of one is its own) is listed: a harness's own helper
  calls (the first harness's to a small model) show there for every arm
  whose tiers do not name that model.
- **The namespace's DNS stays reachable**, and one closed trial reaches
  another's pods (hence one bench trial at a time). The trial's
  dispatcher and meter reach the cluster's API with the trial's own
  account (`reaches-the-api`), as every trial's do.
- **Until the installation deploys `closed-among-themselves`**, a closed
  pod reaches the namespace's other pods: the run needs `--open` and
  says so, and waits while another trial's proxy is open to it.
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
