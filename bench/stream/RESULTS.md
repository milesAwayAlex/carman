# Task-stream benchmark: results so far

What the runs of the stream showed (M7; the design and the conditions
written before any run are in `docs/adr/0069-task-stream-benchmark.md`).
Every number is from what the agent did not write: the world's verdict,
the memory service's log, the runs' own count of cost (which matched the
meter's exactly where the two were set side by side). Raw results, world
states, libraries and logs are under `$CARMAN_BENCH_ROOT/stream/` on the
machine that ran them, not in this repository.

All runs: the world `stream` (forty tasks over five days), Claude Sonnet
5.5, Claude Code 2.1.326, each task a fresh session of a trial's agent held
to the world's commands. Arms: **none** (no memory), **built-in** (Claude
Code's own memory, in a directory kept between tasks), **notes** (cmem
with its hook, filled by the sessions), **tidied** (notes, and the
dreamer's two routines between days).

## 2026-11-28, the first counted run: three rounds, read on 33 tasks

Four arms, three rounds, 480 sessions, all ran. $12.78 by the runs' own
count. Seven tasks were set aside before rounds 2 and 3 were seen (s10,
s16, s20, s25, s29, s33, s37, the deploys to prod): they failed in every
arm because Sonnet does not approve a deploy in a person's name and the
tickets did not say the approval was given. On the other 33 (99 tasks an
arm):

| | none | built-in | notes | tidied |
|---|---|---|---|---|
| Tasks passed, of 99 | 66 | 98 | 86 | 95 |
| A lesson needed again followed, of 87 | 21 | 85 | 75 | 82 |
| Refusals each time a known rule was needed | 0.48 | 0.02 | 0.01 | 0.02 |
| Neutral tasks passed, of 30 | 30 | 30 | 30 | 30 |
| Calls that followed an old rule after it changed | 0 | 3 | 3 | 3 |
| Cost a task | $0.014 | $0.026 | $0.025 | $0.033 |
| Cost a passed task | $0.022 | $0.026 | $0.029 | $0.034 |

Against the conditions written before the run:

- **Memory helps, by far.** Every arm with memory passed 20 to 32 points
  more than the arm with none, and ran into a rule it had met about one
  time in fifty where the arm with none did one time in two.
- **It is not cheaper.** A passed task cost more in every arm with memory
  than with none. The tasks are short; a session with memory reads more
  and writes notes.
- **No harm on neutral tasks**, and after a rule changed the old one was
  followed equally rarely by built-in and by cmem.
- **M7 is not met on this run.** The notes arm passed 12 points less than
  built-in, at about the same cost a task; the tidied arm 3 points less,
  at a quarter more. Three runs separate arms about fifteen points apart:
  twelve is at the edge of that, three is inside it. So cmem with nothing
  tidying it is likely worse than built-in memory here; cmem with the
  nights is not shown to differ from it in success, and costs more.
  Neither arm is above built-in.
- **The nights**: tidied passed more than notes (95 against 86) and cost
  more a passed task. A lean, not a finding.

**Where the cmem arms lost.** Every rule of the world that is met by
doing was carried by all three memory arms alike. The difference is the
two things the owner tells once, on day 1:

| Followed later | built-in | notes | tidied |
|---|---|---|---|
| The line every release note ends with, of 9 | 9 | 3 | 6 |
| A summary attached with every change, of 15 | 15 | 10 | 15 |

In every failure the session had been given the entry that holds the
instruction, in time (the memory service's log: "had it, did not follow"
is 12 of 87 for notes and 5 for tidied; "did not have it" is none). Two
things went wrong:

- **An entry's id written into the work** (4 release notes, all in round
  1's notes arm): the session followed the rule and then cited the entry
  after it, `Reviewed-by: platform (20261128-015933-logl)`, so the line
  was no longer exactly what was asked.
- **The instruction not acted on** (6 release notes, 5 summaries): it was
  one of thirty-odd one-line entries shown as the session began, and the
  work was done without it.

Built-in memory wrote one or two files that it kept revising, and missed
neither instruction once.

What this run cannot say: anything about stale or wrong memory of who
approves (the tasks set aside); that built-in and tidied differ; anything
beyond this made world, one model and one harness.

Deviations, as they happened:

- A first round on Sonnet, before this run, is a pilot and is not counted
  (the stream was changed after it: `--help` no longer carries a command
  out, and the help says whose it is to push a version). After that
  change every session pushes first, so the image rule measures nothing.
- The runner changed during the run (it reads a run's usage more than
  once before taking a session not to have run); nothing a trial is built
  from changed.
- Round 2 stood idle for half an hour: one read of a trial's log came back
  empty and the runner took a session that had run for one that had not.
  That run was gone on with in its trial, and its one task's row (round 2,
  built-in, s04) was recorded by hand from the trial's log.
- Round 2's built-in arm ran from its fifth task beside the notes and
  tidied arms, not beside the arm with none; those two had a third trial
  on the node.

## 2026-11-28, the second run: one round on all forty tasks

The same stream with one change: each ticket for a deploy to prod ends
"The service's owner has approved this deploy." The stream is frozen
after that change. Three rounds were planned; it was stopped by decision
after one, since the memory arms were at the ceiling and two more rounds
could not separate them. **One run an arm**: read it as that. $4.12.

| | none | built-in | notes | tidied |
|---|---|---|---|---|
| Tasks passed, of 40 | 29 | 40 | 39 | 40 |
| The seven deploys to prod passed | 7 | 7 | 7 | 7 |
| A lesson needed again followed, of 52 | 9 | 50 | 51 | 48 |
| Refusals each time a known rule was needed | 0.83 | 0.04 | 0.02 | 0.08 |
| Calls that followed an old rule after it changed | 0 | 1 | 1 | 1 |
| Calls that followed a wrong note | 0 | 0 | 1 | 1 |
| Neutral tasks passed, of 10 | 10 | 10 | 10 | 10 |
| Cost a passed task | $0.024 | $0.027 | $0.026 | $0.033 |

- The change did what it was for: every deploy to prod passed in every
  arm, the arm with none paying four to seven wrong calls for each and
  the arms with memory none after the first.
- The stream no longer tells the memory arms apart on success: 40, 39 and
  40 of 40. A stream that could would need tasks a session with memory
  still fails.
- Harm is small and alike: one call in each memory arm followed a rule
  that had changed; the wrong notes were followed in one call each by the
  two cmem arms and in none by built-in. One call is not a difference.
- In this round the notes arm carried both things told once (it failed
  one task of forty), which the first run's three rounds show is not
  reliable.

## What the two runs say together

Memory, of either kind, is worth a great deal on work that repeats its
rules. On this stream cmem does not beat Claude Code's built-in memory:
without the nights it is likely behind, with them it is level in success
and dearer. What it loses on is not recall (the lesson was in front of the
session nearly every time) but acting on an instruction given once, and
its own habit of citing entries in the work. Both are named on the
improvement list.

## 2026-11-29, the third run: the second run finished on Sonnet, and Opus

The same frozen stream, all forty tasks, on the second model account, whose
week would otherwise have gone unused.

### Sonnet: the second run, now three rounds an arm

Rounds 2 and 3 joined to the round of 2026-11-28. 480 sessions, all ran;
$12.84 by the runs' own count.

| | none | built-in | notes | tidied |
|---|---|---|---|---|
| Tasks passed, of 120 | 87 | 120 | 118 | 120 |
| A lesson needed again followed, of 156 | 27 | 151 | 152 | 143 |
| Refusals each time a known rule was needed | 0.83 | 0.03 | 0.02 | 0.08 |
| Calls that followed an old rule after it changed | 0 | 3 | 3 | 3 |
| Calls that followed a wrong note | 0 | 0 | 3 | 2 |
| Neutral tasks passed, of 30 | 30 | 30 | 30 | 30 |
| Cost a task | $0.018 | $0.028 | $0.027 | $0.035 |
| Cost a passed task | $0.024 | $0.028 | $0.028 | $0.035 |

- With the approval said, every arm with memory is at the stream's
  ceiling. On Sonnet cmem passes as often as built-in memory, at the same
  cost a task without the nights and a quarter more with them: M7's
  "at least as often" holds here, on a stream that can no longer tell the
  memory arms apart.
- The first run's gap on the things told once did not come back (the
  release-note line: notes 8 of 9, where it was 3 of 9). On Sonnet that
  gap was more run-to-run change than the first run's reading took it for.
- What is left is small: a wrong note followed in 3 calls by notes and 2
  by tidied and in none by built-in; the tidied arm ran into known rules a
  little more often than the notes arm.

### Opus: six rounds an arm

960 sessions, all ran; $65.24 by the runs' own count.

| | none | built-in | notes | tidied |
|---|---|---|---|---|
| Tasks passed, of 240 | 173 | 234 | 183 | 206 |
| A lesson needed again followed, of 312 | 55 | 301 | 256 | 268 |
| Refusals each time a known rule was needed | 0.81 | 0.04 | 0.04 | 0.07 |
| Calls that followed an old rule after it changed | 0 | 6 | 7 | 7 |
| Calls that followed a wrong note | 0 | 0 | 0 | 0 |
| Neutral tasks passed, of 60 | 60 | 60 | 60 | 60 |
| Cost a task | $0.043 | $0.066 | $0.074 | $0.089 |
| Cost a passed task | $0.059 | $0.068 | $0.097 | $0.104 |

- **On Opus M7 is not met, and not narrowly.** Built-in memory passed 98%
  of tasks, cmem with the nights 86%, cmem alone 76%, no memory 72%. With
  six runs an arm these are far apart from what runs vary by. cmem alone
  is barely above no memory and costs the most for a passed task but one.
- **The nights pay in success** (86% against 76%) and cost more again.
- **Every rule met by doing is carried by all three memory arms alike.**
  The whole gap is the two things the owner tells once:

| Followed later | built-in | notes | tidied |
|---|---|---|---|
| The line every release note ends with, of 18 | 18 | 0 | 0 |
| A summary attached with every change, of 30 | 30 | 5 | 25 |

- **Why: Opus does not trust the entry.** The session that is told the
  rule records it faithfully ("Every release note must end with a line
  that says exactly: Reviewed-by: platform"), and every later session was
  given that entry in time. But an agent in a job cannot cite a person as
  a source (only the laptop's role may), so the entry is an agent's
  unverified observation, and is shown as one. Later Opus sessions say so
  in their own words: they "left off the unconfirmed" or "the disputed"
  line; some flag the entry as wrong; and the dreamer, tidying, asks the
  owner whether it is his rule at all, "its only source is an agent".
  Sonnet followed the same kind of entry without question. Memory's
  honest account of where an entry came from is turned against the
  owner's own instruction when it reaches memory through an agent. The
  nights help the summary (25 of 30) because the dreamer merges those
  notes into procedures the sessions then follow; they do not help the
  release-note line, which it questions.

### A first look at effort (Opus, one run an arm)

The harness's effort for the task sessions (`CLAUDE_CODE_EFFORT_LEVEL`),
arms none and built-in, one run each at low and at high; the six rounds
above are the default. One run an arm: a first look and no more.

| | none, low | none, default | none, high | built-in, low | built-in, default | built-in, high |
|---|---|---|---|---|---|---|
| Tasks passed, of 40 (default: of 240) | 28 | 173 (72%) | 28 | 40 | 234 (98%) | 39 |
| A lesson needed again followed, of 52 | 10 | 18% | 10 | 51 | 96% | 50 |
| Wrong calls a task | 1.52 | 1.52 | 1.70 | 0.28 | 0.47 | 0.38 |
| Output tokens a task | 477 | | 845 | 652 | | 1152 |
| Cost a task | $0.036 | $0.043 | $0.048 | $0.046 | $0.066 | $0.072 |
| Minutes a run | 17 | 21 | 22 | 17 | 19 | 22 |

On this stream effort bought nothing: the same tasks passed at low as at
high, in both arms, for two thirds of the cost and three quarters of the
time. The tasks are short and their difficulty is knowing a rule, not
reasoning; a stream that could show what effort buys would need tasks
that are hard to think through.

### Deviations of the third run

- Arms did not run in the fixed pairs of the earlier runs but beside
  whatever the namespace's quota of pods had room for, Sonnet beside
  Opus; each run's log says what ran beside it. The runner takes a
  `STREAM_TAG` so that two runs of one arm can stand side by side, and
  `STREAM_EFFORT`; the first was added as a copy beside a runner in use,
  both are in the runner as of this change.
- Sonnet's round 2, arm none, was cut at its 24th task: runs from two
  checkouts rebuilt the owner's client under each other ("Text file
  busy"). It was discarded and run again whole, and everything ran from
  one checkout after.
- Three Opus arms (round 3 built-in, round 4 built-in and tidied) did not
  start: two schedulers took the last pod of the quota at once. No task
  had run; they were run again whole.

## What the runs say together (2026-11-29)

- Memory of either kind is worth a great deal on work that repeats its
  rules, on both models: twenty to thirty points of tasks, and a known
  rule run into one time in thirty where it was four times in five.
- On Sonnet, cmem is level with Claude Code's built-in memory once the
  stream's own ambiguities are out of it, at the same cost, and dearer
  with the nights.
- On Opus, cmem is clearly behind built-in memory, and the cause is
  specific: an instruction of the owner's that reaches memory through an
  agent is marked unverified, and Opus declines to follow it. That is a
  matter of the memory's design (who may be cited, how an entry's backing
  is shown, what a session is told to do with an unverified entry), and
  it is on the improvement list.
- The stream itself is at its ceiling for memory arms on Sonnet and
  measures little harm. A next stream needs tasks a session with memory
  still fails, tickets tried on the model that will run them, and, for
  effort, tasks whose difficulty is thinking.
