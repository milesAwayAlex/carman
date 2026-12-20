# new-e3-fair-builds: A build case is drawn only where a run from its start can pass its check

Status: Proposed (2026-12-20). Adds to ADR 0148 (E2, "The set") and ADR
0170 (decision 3, controls first).

## Context

Stage 1 of E3 (ADR 0170, `bench/tiers/RESULTS.md`) could not tell the
arms apart on its build cases. Of the draw's eight build cases, three
had a check no run of the brief can pass: the reference merged another
slice (or main, bringing others' slices) between the starting commit
and its result, and the reference's check and tests ask for what that
brought. Two more had reference tests bound to names the reference
chose (`undefined: EnvJobStarted`, `undefined: beginAccounts`). The
control (the reference passes; the start with the reference's tests
fails) held for all of them: it shows a check tells a result apart, not
that a run can pass it.

## Decision

1. **A build whose reference range holds a merge is left out**, not cut.
   `git rev-list --merges START..REFERENCE`, START being the starting
   commit or where the branch stood when the task was made. A cut (the
   reference taken at its last commit before the first merge) would
   score the whole brief against part of the work, whose tests may hold
   what the rest changed, and would need its own control to be trusted.

2. **A build whose own change does not lay on its start is left out.**
   The own change is a three-way merge of the reference onto the start,
   their merge base the base: the reference's tree where its branch goes
   on from the start, and only the branch's change where it began at an
   older main. `git merge-tree --write-tree`, its objects written to a
   directory of their own (the selector's clone is read, never written).

3. **A build whose tests name what only the reference made is left out**,
   not rewritten. Its tests and check, as laid over a run's tree, are
   read for identifiers (Go, `go/parser`: what a test file uses and does
   not declare, against what a Go file the reference changed declares
   and its package did not at the start: functions, types, values,
   fields, methods) and for paths (a file the reference added that a test
   names by its path, or in its own directory by its name). A name the
   brief or its done criterion says is told, and does not count. Reading
   by name and not by type can call a common name bound (a new method
   `String`); that leaves a case out, which costs coverage, not
   fairness.

   Rewriting (laying over only the test files that name nothing of the
   reference's) would keep more cases, but each rewritten check tests
   part of the brief and is known to tell a result apart only after its
   control has run (a strict suite, about 25 minutes, twice a case).
   Leaving out is decided by git alone, and what is left is checked
   whole: it is the simpler of the two that holds up.

4. **The control lays the reference's own change on the start** and runs
   the check there, with the reference's check and tests laid over as a
   run's result is checked; it must pass, beside the two parts it had.
   Where the own change is the reference's tree, the reference's check
   is the answer and nothing is run again, so a draw under 1 to 3 costs
   the controls nothing more.

## Consequences

- On the records of 2026-12-20 (358 tasks), seed `e2`: work admits 21
  cases (16 reviews, 5 builds) where it admitted 94 (16 reviews, 78
  builds): 45 builds left out for a merge, 28 for names. Hard admits
  its 2 reviews; its 2 builds (the sandbox in a pod, permit-deny) merge
  other work. The work set is 7 reviews and one build, its reserve a
  review and a build. On the records as they stood at stage 1's draw
  (322 tasks) the same rule draws the same cases.
- Of stage 1's draw (ADR 0164), only t1216-0109 (the slot loop, the one
  build case every run of both arms passed) is admitted among its seven
  work builds; t1210-0530, t1215-0551, t1216-1255 and t1216-0351 merge
  other work, t1210-2153 and t1210-0251 have bound tests.
- A stage that wants more build cases than this leaves has to take the
  rewrite (3) or briefs that name their interfaces, with a control run
  per case; that is a choice for that stage, said with its cost.
