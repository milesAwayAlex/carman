# new-library-in-parts: Consolidation reads the library in parts, over as many nights as it takes

Status: Proposed (2026-12-23). Follows ADR 0174, which found what had made
the dreamer fail; changes how the routines of ADR 0027 read.

## Context

The consolidation routine began by printing every current entry and reading
all of it; the distilling routine printed the same list to find the few
documents in it. Both work only while the list fits the window. ADR 0174
showed that this was not yet what failed, but it is near: 607 entries, each
cut at 600 characters, are some 500,000 characters with the entries close to
each, about half of a window of 400,000 tokens as we count it. A
library only grows. When it no longer fits, the harness compacts in the
middle of the reading, and what was read first is a summary by the time the
last entry is read: a duplicate whose halves lie far apart is then missed
with no word of it, or the run fails.

## Decision

1. **Parts by the order of a round, not by kind or scope.** A scope or a
   kind can itself outgrow a window (in one installation one repository
   holds four entries in ten), and the same lesson written for two
   repositories is one of the things the routine looks for. `cmem
   consolidate entries` prints one part and the command for the next. A
   part is at most what one command's output is shown whole (28,000
   characters), less in a small window.
2. **A night's share follows from the window.** A run is given entries for
   half of the window it has, counted at three characters a token; the
   other half is for its instructions, for looking things up and for the
   changes. The client tells the service the window (`CMEM_WINDOW`, from
   `CLAUDE_CODE_AUTO_COMPACT_WINDOW`); where none is said, 200,000 tokens.
   A larger window makes the share larger with nothing else to change. The
   whole share is read in one conversation that does not compact, so
   entries of different parts of one night are compared as before.
3. **What a night does not reach is the next night's.** What was written or
   flagged since the last mark comes first, oldest first; then the older
   entries from where the last run stopped, and round to the beginning.
   While the library fits the share, every night reads all of it, as
   before. When it does not, the run is told that its reading is done, how many are
   left, and to say so in its report.
4. **The run marks how far it read, when its changes are made**
   (`cmem consolidate read PLACE`). A run that fails or forgets marks
   nothing, and the next reads the same again: the error is towards reading
   twice. A place that was not given (an entry the library does not have, a
   time at which it was not written or flagged) is refused. The mark is a
   working file beside the library, as the refusals are. It is not in the
   backup: without it, the round begins at the oldest entry.
5. **Entries of other parts stand beside each entry.** Under each are the
   up to three current entries outside the part whose openings share most
   with its own, each stem weighing by how rare it is in the library. That
   is how a duplicate, or a disagreement, is found when its halves are not
   given to one run: from whichever half is read. The bar is low (0.15 of
   the weight of both), because a neighbour that is none costs a line and
   one left out is missed. On the 607 entries it shows some 300 lines, a
   fifth of the listing.
6. **Distilling lists only what it chooses from**: `cmem consolidate entries
   --long`, entries over 2,500 characters, shortest first, in parts of the
   same size. It keeps no mark: it looks from the shortest each night until
   it has the three documents a run may take.

What the dreamer may do, and the rules for merging, retiring, the cap and
reverting, stay as they are.

## Alternatives

- **An index of all entries, a line each, beside every part.** It finds
  every pair, but grows with the library as the list did.
- **A larger window.** It moves the day and costs more each night; and it is
  the owner's to set.
- **Several conversations a night, one a part, and one to join them.** The
  joining one needs the entries again, or trusts summaries of them.
- **Compacting between parts.** The run then compares entries with a summary
  of others, and cannot say what it lost.

## Consequences

- Two entries that say the same thing in quite other words, and are never
  given to one run, are not found. Both are in one run whenever the library
  fits a night's share, or both are new.
- New entries go first, so more new entries in a night than the share holds
  would put off the older ones; the report says how many are left.
- A person who runs `cmem consolidate entries` sees one part. `GET
  /v1/entries` still answers with all of them.
