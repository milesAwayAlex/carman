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

## 2026-12-16: stage 0, the shakedown on the reserve (E3), in progress (two of the reserve's four cases run)

Codex's default model, gpt-6.3-astra, on all four tiers (medium for check
and scoped, high for work and hard, as the installation's Codex tiers
have it), one run a case, each a real task of a trial's lifecycle agent
in a trial of its own, closed: the probe found the proxy and direct
egress closed, and the sandbox's policy for closed pods was deployed (no
`--open`). The reserve is E2's (seed `e2`, two scoped and two work, 30M
weighted of original budgets); the library is E2's made-up one (two
notes), not the installation's. Nothing in the reserve is scored.

| Case | Kind | Original budget, original use | Weighted tokens used | Plan's windows moved | Session's time | End to end | Turns | Protocol |
|---|---|---|---|---|---|---|---|---|
| t1215-1150 (a scoped review) | scoped | 3.00M, 0.58M | 354k (12% of the budget, 0.61 of the original use): 141k input, 9.6k output, 3.35M cache read | five-hour 0% to 16%, week 0% to 3% | 7.7 min | 17.7 min (the trial's 4.9 min up included) | 1 | kept |
| t1210-0004 (a work review: the second review of a slice's fixes) | work | 6.00M, 1.36M | 944k (16%, 0.69): 217k input, 23k output, 8.58M cache read | five-hour 0% to 29%, week 3% to 7% | 13.0 min | 17.4 min | 1 | kept |

The dollars the runs' records give ($2.18, $4.37) are the dearest known
model's prices: the installation's table holds none for the second
provider, so the plan's points are the cost here. "Original use" is the
weighted tokens the task's own tree used when it first ran, on the
first provider, from the dispatcher's records.

**Protocol and wording.** Both runs said their progress (4 and 6 times),
finished through the dispatcher with a result, and asked no one; no
skill was missing, and no hook or instruction was misread. What is
offered and was not used: Codex's own system skills (image generation,
its docs, making and installing skills), and its tools for a person
(`message_user`, goals) in a headless session. The case 2 run tried the
original brief's database address, found it unreachable in the trial,
and started a PostgreSQL of its own to run the strict suite: the trial,
not the wording. No change to the generated instructions was needed.

The runner had one fault, found by case 2's first attempt (no model
used): a brief and the three earlier records it names came to about
36 KiB, over the dispatcher's 32 KiB, and the task was refused. Records
that would not fit are now served as a file beside the mirror's modules
and the brief names it (the run fetched it at once); a scoped case of
the set (t1210-0011) needed it too.

**What a point of the plan costs.** The account's readings moved only
while each case ran, and nothing else used the plan then.

| Case | Weighted a five-hour point | Weighted a weekly point | Input and output (uncached) a five-hour point |
|---|---|---|---|
| t1215-1150 (scoped, medium) | 22k | 120k (89k-177k: the week read in whole percents) | 9.4k |
| t1210-0004 (work, high) | 33k | 236k (189k-315k) | 8.3k |
| both | 29k | 185k | 8.7k |

The plan's points follow input not read from the cache, and output,
more closely than weighted tokens: the two cases differ by half in
weighted tokens a point and by a seventh in uncached tokens, the second
case having read more of its context from the cache. So the factor in
weighted tokens holds only for work like that it was measured on. The
dispatcher's own reading over these windows is that a whole five-hour
window costs 14% of the week. Taken together: a five-hour window is
about 2.9M weighted (2.2M-3.3M), 2.5M of it the agents' (the plan keeps
the last 15 points of each window for its owner), and a week about 19M
weighted (14M-26M), 14M of it the agents' (75 points). The confidence is
low, as ADR 0105 grades it: two cases, 7 points of the week. The plan's
owner's own use outside the installation is not seen in the readings.

**What it costs, counted from original use.** The set's budgets
overstate it several times over (E2's eight work cases had 184M of
budgets and used 11.2M), so a case's cost on Codex is counted as its
original use times what the two runs used of theirs: 0.61 and 0.69 at
medium and high, about 0.65. Efforts above high are not measured; the
proposal (ADR new-e3-stage0) takes xhigh at 1.5 times high and says so.

The selector's fix (`kubectl only with --context NAME` read as a use of
a cluster) changes what a draw gives. Drawn again with it (seed `e2`,
322 records): 88 work cases are eligible, 28 more than before (most of
them the parity slices); their original use, the task's whole tree, is
1.5M at the median, 4.0M on average, 28M at most, and 58 are at or under
2.5M. Hard has 4 eligible cases where it had 1 or 2: two reviews with a
known fault (1.2M, 1.33M), the sandbox-in-pod build (3.04M) and the
permit-deny build (33.5M with its children); the other 27 hard tasks
are reviews with no known fault (8), reviews of no one branch (4),
uses of a live system (10), of a credential (2), and three others.

| Kind | The new draw's cases (set, then reserve) | Original use (whole tree) | On Codex at high (x0.65) | Five-hour windows a run (agents' 2.5M) | Weeks of the plan a run (agents' 14M) |
|---|---|---|---|---|---|
| work | t1215-0440, t1215-1129, t1210-2137, t1210-0251, t1210-0914, t1210-0720, t1216-0359, t1210-2130; t1216-1255, t1210-0243 | 1.11, 5.69, 0.40, 1.41, 1.61, 0.90, 1.36, 0.22; 1.62, 0.88 (15.2M) | 9.9M | 0.06-1.5 a case, 4.0 for the ten | 0.7 for the ten |
| hard | t1215-2252, t1214-2336, t1215-0755; t1215-0555 (the permit-deny build) | 1.20, 3.04, 1.33 (5.6M); 33.5 | 3.6M; 21.7M | 0.3-0.8 a case, 1.5 for the three; 8.7 | 0.26; 1.6 |

A run is one case once on one arm. The proposal and its cost are in ADR
new-e3-stage0. The estimates in this section's first version (stages 1
to 3 at 6 to 93 weeks of the plan) were counted from budgets and
overstated by some six times; they are replaced by the table above and
the ADR.

**A case larger than a five-hour window cannot finish** under ADR 0148's
rule: the runner cancels a run the plan's limit stopped and makes it
again from the start after the reset, which reaches the limit again. At
the agents' 2.5M a window, that is any case whose original use is over
about 3.8M at high (2.6M at xhigh): of the draw, the bench-transfer
slice (5.69M) and the permit-deny build. ADR new-e3-stage0 says what
waiting out the limit instead would cost.
