# 0177: Consolidation reads the library in parts, over as many nights as it takes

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

1. **Parts of what is unread, not by kind or scope.** A scope or a kind can
   itself outgrow a window (in one installation one repository holds four
   entries in ten), and the same lesson written for two repositories is one
   of the things the routine looks for. `cmem consolidate entries` prints
   one part and the command for the next. A part is at most what one
   command's output is shown whole (28,000 bytes, counted as it is
   printed, for the harness counts bytes), less in a small window. Of an
   entry's flags, which are never taken away, it shows the newest.
2. **A run's share follows from its window.** A run is given entries for
   half of the room its window has, counted at three bytes a token; the
   other half is for looking things up and for the changes. The room is the
   window less 50,000 tokens: the first harness compacts 33,000 tokens
   before the window's end, whatever the window (measured on 2.1.356 at
   100,000, 200,000 and 400,000), and the routine's instructions and tools
   take some 17,000. The client tells the service the window
   (`CMEM_WINDOW`, from `CLAUDE_CODE_AUTO_COMPACT_WINDOW`); where none is
   said, 200,000 tokens, and never less than 100,000, the least the harness
   takes. A larger window makes the share larger with nothing else to
   change, as long as the model has it: the harness takes no more than the
   model's own. Three is a guess on the large side for text of names and
   numbers: made-up entries came to 2.3 to 2.7 bytes a token. Half of the
   whole window was built first: at the smallest window the harness takes
   (100,000) a run compacted as it read its last part, began its reading
   again as it is told to, and would have gone on so. The routine now begins
   again once at most, and then says that it did not finish; and `cmem
   routine` counts a routine that states so as failed, whatever routine it
   is, where it counted it done if memory had refused nothing. The
   share is read in one conversation, so entries of different parts of one
   run are compared as before.
3. **What was given is kept, entry by entry, and a mark says it was dealt
   with.** Each run's reading has a name, and memory keeps what each part of
   it held, each entry as it was then (written, or last flagged). `cmem
   consolidate read PLACE`, made when the run's changes are, marks all up to
   that part as read. The next run is given first what no marked reading was
   given as it is now (never read, or written or flagged since), oldest
   first, and then the rest, the longest unread first. While the library
   fits the share, every run is given all of it, as before.
   So what is left is a count: the current entries this run was not given.
   It holds whatever is written, flagged, retired or restored between two
   parts, and whoever else reads. A part asked for twice is the same part,
   and a mark can name only what was given. When the share is used the run
   is told that its reading is done, how many are left, and to say so.
   A run that fails, or forgets, marks nothing, and the next is given the
   same again: the error is towards reading twice.
   The record is a working file beside the library, as the refusals are,
   and not in the backup: without it, everything is read again.
4. **Entries of other parts stand beside each entry.** Under each are the
   up to three current entries outside the part whose openings are closest
   to its own: they share 15 per cent of what both say, each stem weighing
   by how rare it is in the library, or 60 per cent of what the shorter
   says (a rule, and the same rule with its reasons). That is how a
   duplicate, or a disagreement, is found when its halves are not given to
   one run: from whichever half is read. The bar is low, because a
   neighbour that is none costs a line and one left out is missed. On the
   607 entries it shows some 300 lines, a fifth of the listing. The run
   reads whole only those whose beginning leaves the question open.
5. **Distilling lists only what it chooses from**: `cmem consolidate entries
   --long`, entries over 2,500 characters, shortest first, in parts of the
   same size and within the same share. It keeps no mark: it looks from the
   shortest each night until it has the three documents a run may take.
6. **Runs that fail one after the other are told as such.** A scheduled
   routine's failure is a notice already (ADR 0103), in the same words each
   night. From the second in a row the notice says how many, since which
   run, and which last finished, and is of high importance.

In a trial (2026-12-23) a library of 205 made-up entries, larger than its
window of 100,000 tokens, was read in five runs on the scoped tier's model,
for $1.12: the first four were given 203 entries, none twice, and the fifth
the last six and then the longest unread. No run compacted. All five planted
duplicates were merged, whose halves lay in one part, in two parts of one
run, and in one run and beyond what it was given; two entries told by a
person that disagreed were left, and the owner asked. An earlier one, of 426
entries on the work tier's model, had shown the same.

What the dreamer may do, and the rules for merging, retiring, the cap and
reverting, stay as they are.

## Alternatives

- **An index of all entries, a line each, beside every part.** It finds
  every pair, but grows with the library as the list did.
- **A larger window.** It moves the day and costs more each night; and it is
  the owner's to set.
- **Several conversations a night, one a part, and one to join them.** The
  joining one needs the entries again, or trusts summaries of them.
- **A cursor in a fixed order, in place of the record.** Built first. What
  it said was left depended on where the last mark stood and on what had
  changed since: with an entry flagged, or another run's mark, between two
  parts, a run was told it had read all of a library when it had not.
- **Compacting between parts.** The run then compares entries with a summary
  of others, and cannot say what it lost.

## Consequences

- Two entries that say the same thing in quite other words, and are never
  given to one run, are not found. Both are in one run whenever the library
  fits a night's share, or both are new.
- Reading writes: a person who lists the entries opens a reading. It is
  never marked, and the latest twenty are kept, apart from the runs' own.
- More long documents in progress than a run's share lists would hide the
  longer finished ones; the report says how many were not looked at.
- New entries go first, so more new entries in a night than the share holds
  would put off the older ones; the report says how many are left.
- Where the cap leaves cases undone the reading is marked all the same, and
  they come round with their entries, as does a refused write left for the
  next run (ADR 0175). Not marking would give a library with
  more to do each night than the cap allows the same share for ever.
- The bound on a part is what the first harness shows of a command's output.
  What Codex shows was not measured: before the dreamer reads on it, it is.
- A person who runs `cmem consolidate entries` sees one part. `GET
  /v1/entries` still answers with all of them.
