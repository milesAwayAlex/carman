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

## 2026-12-16: stage 0, the shakedown on the reserve (E3), in progress

Codex's default model, gpt-6.3-astra, on all four tiers (medium for check
and scoped, high for work and hard, as the installation's Codex tiers
have it), one run a case, each a real task of a trial's lifecycle agent
in a trial of its own, closed: the probe found the proxy and direct
egress closed, and the sandbox's policy for closed pods was deployed (no
`--open`). The reserve is E2's (seed `e2`, two scoped and two work, 30M
weighted of original budgets); the library is E2's made-up one (two
notes), not the installation's. Nothing in the reserve is scored.

| Case | Kind | Original budget | Weighted tokens used | Plan's windows moved | Session's time | End to end | Turns | Protocol |
|---|---|---|---|---|---|---|---|---|
| t1215-1150 (a scoped review) | scoped | 3.00M | 354k (12%): 141k input, 9.6k output, 3.35M cache read | five-hour 0% to 16%, week 0% to 3% | 7.7 min | 17.7 min (the trial's 4.9 min up included) | 1 | kept |

The dollars the run's record gives ($2.18) are the dearest known model's
prices: the installation's table holds none for the second provider, so
the plan's points are the cost here.

**What a point of the plan costs.** The account's readings (the meter
reads them from every answer) moved only while the case ran: 0% at
21:57, 11% of the five-hour window and 2% of the week at 22:02, 16% and
3% at 22:07; nothing else of the installation used the plan then (1k
tokens of another trial). That is about 22k weighted tokens a point of
the five-hour window and 120k a point of the week (100k to 140k, the
week being read in whole percents): a whole five-hour window about 2.2M
weighted, the plan's whole week about 12M. The confidence is low, as
ADR 0105 grades it (one case, under twenty points of the week), and the
plan's owner's own use of it outside the installation cannot be told
apart in the readings. A case's use of its budget was 12% here and
15-29% for haiku in E2.

**What it says of the stages** (counted from the set's budgets: check 2
cases 10.5M, scoped 12 cases 74.7M, work 8 cases 184M, hard 1 case
4.5M; 274M for one run of every case, 633M for the sweep's repeats; at
12% to 29% of a budget used, 120k weighted a weekly point; the
reference's runs are on the first provider's accounts and not counted
here):

| Stage | Codex runs, as ADR 0148 defines it | Weighted tokens on the plan | Weeks of the plan (100 points each) |
|---|---|---|---|
| 1, screen | the two Codex models the trials' meter admits (gpt-6.3-astra, gpt-6-luna), medium, one run a case | 65-159M | 5.5-13.5 |
| 2, sweep | six arms a kind (two models, three efforts), three runs a case for check and scoped, two for work and hard | 448M-1.1G (half with one model left) | 38-93 (19-47) |
| 3, confirm | the chosen arm a kind, as many runs as the sweep | 75-184M (twice that where an arm does not repeat) | 6-16 |

Of each week the plan keeps a share for its owner (75 points were left
for the agents at the start), and the trials' meter passes 20M weighted
a day, so stage 1 alone is also four to eight days of the meter.

**A case larger than a five-hour window cannot finish.** At 22k
weighted a point, a run that uses more than about 2.2M weighted reaches
the plan's five-hour limit, and the runner then cancels it and makes it
again from the start after the reset (ADR 0148: a stopped run counts
neither way), which reaches the limit again. That is every case over
about 18M of budget at 12% used, over about 8M at 29%: the four work
cases of 25M to 60M in any case, and at the higher rate the three
scoped cases of 15M, the one of 8.2M and the two work cases of 10M
too. See ADR new-e3-stage0.

Stages 1-3 as written do not fit the plan; ADR new-e3-stage0 gives the
ways it could. The two work cases and the 15M scoped case wait for the
owner's word, since the four together were about 35-70% of the plan's
week.
