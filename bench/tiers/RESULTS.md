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
