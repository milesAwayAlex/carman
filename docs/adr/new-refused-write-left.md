# new-refused-write-left: A refused write with no room to make it again is left for the next run

Status: Proposed (2026-12-23). Changes ADR 0029, decision "what fails is
retried with the reason, then escalated".

## Context

Memory refuses a rewrite that loses a specific, and `cmem routine` ends an
attempt that left one unmade as not finished: the next attempt is given the
refusal and the next model (ADR 0029). One night a consolidation made the 20
changes a run may make, and had one rewrite refused. Its first attempt had
cost more than the night's budget, so there was no second. The run was
failed, and told to the owner as a failure, with all its work done and one
entry as it had been. Its error said three attempts were made: it counted
the ladder.

## Decision

1. An attempt that ended well, and whose refused and unmade writes have all
   no room left, ends the routine done. No room is: the write's run could not
   take it under the cap (`Size` and the entries it would replace, over
   `Cap`), or the night's budget is spent.
2. Those writes are named at the end of the report, under `Left for the next
   run`, with why each was refused and why it was not made again, and in
   `run.usage` (`left`: the run, the entries' ids and why it was not made
   again, none of the entries' words).
3. The rest stays. A refused write that can still be made is a further
   attempt's, and where the ladder ends first the routine is not finished. An
   attempt that failed in itself is a failure, whatever the budget. The cap,
   the budget and what memory refuses do not change.
4. The words say how many attempts were made, not how many the ladder has.

## Alternatives

- **A further attempt with a run of its own for the write a full run could
  not take.** It would pass the cap by opening runs, and the cap is there so
  that a night's changes can be read.

## Consequences

- The next run is not handed the refused write: it reads the entries again,
  as they stand, and decides afresh.
- An owner who watches only for failures no longer hears of such a write by
  a notice; the report has it.
