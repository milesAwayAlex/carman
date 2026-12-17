# new-carman-give: The owner answers a task's ask for more with carman give and carman no

Status: Proposed (2026-12-17). Adds to ADR 0057 (`carman`), ADR 0102
and 0115 (a task's limits and `task ask`), ADR 0120 (who a wake counts
against) and ADR 0043 (the notices); changes no accepted decision.

## Context

A task's session that needs more (a budget, a deadline, children, children
on the strongest model) asks with `dispatcher task ask`; for a top-level
task the ask goes to the owner, as a message the dispatcher sends and a
notice of its own shape. The notice told him how to act on it as:

    To give it: scripts/deploy.sh devvm dispatch task extend t1209-2201-760bd655 --children 26

He reads it in a chat on his phone or laptop. That line needs a checkout,
the context's name, and its flags copied by hand from the notice. He asked
for it in the shape of `carman ...`, his own command from any directory.

Nothing recorded which message an ask was, nor whether it had been
answered: the task kept only when it last asked (`asked`, cleared by any
grant), for its one ask an hour.

## Decision

1. **The task keeps its latest ask** (`ask` on its record): the id of the
   message that carried it, when, the asking session, to whom it went
   (the owner, or its parent's session), what it asked (the same `More` an
   extend takes), and how it was answered: `given` or `refused`, by whom
   and when. The ask chooses its message's id before it is sent, so that
   the message and the task name it alike; an ask whose message could not
   be sent leaves the ask before it the latest, as it was. `lifecycle.task.asked` says the
   message.
2. **A grant after which the task has all its ask asked answers it**,
   given as asked or not (a budget at least the one asked, a deadline no
   earlier, as many children and children on the strongest model): an
   extend by hand answers it as `carman give` does. A grant of part of
   it leaves it open: a parent's budget for a child that asked the owner
   for children on the strongest model as well does not take the ask off
   his list. Today's grant still clears `asked` either way ("answered: it
   may ask again"). Letting a held task go on with nothing given is not
   an answer.
3. **A no is recorded** (`lifecycle.task.ask.refused`) and does not clear
   `asked`: the session may ask again after its hour, as before. A no is
   not more; a session that could ask again at once after each no would
   be a loop the hour was there to stop.
4. **The dispatcher answers asks by id** at `/v1/lifecycle/asks`, for the
   owner and his machine only (the roles that already read his inbox
   and give any task more): the open asks that went to the owner, newest
   first; one ask by its message's id, or by its task's id for the
   latest, with the asker's words from its message and where the task
   stands (the line its ask carried, read now); and an answer, `give`
   or `no`. A give is `task extend` with what the ask recorded, under
   Grant's rules, in the same transaction that checks the ask is open. A
   no marks the ask refused, then sends the owner's words to the asking
   session as his own message answering the ask's (`dispatch send
   session/ID 'WHY'`, with `answers`), and takes the mark back if that
   message could not be sent. Both refuse, saying which: an ask answered
   already, one its task has asked again since (only the latest is
   answered: its flags may differ), one whose task is finished, and one
   asked before asks were kept (given with `task extend` as before).
5. **carman** gains three words: `carman asks` (the open asks, one line
   each, newest first, each with the command that gives it), `carman give
   ASK [--yes]` (who asks, what as the ask recorded it, its words in one
   line, where the task stands; y/N at a terminal, `--yes` to skip it,
   which away from a terminal is needed) and `carman no ASK ['WHY']`. ASK
   is the message's id or the task's. They use the owner's token from
   `CARMAN_OWNER_TOKEN_FILE`, as `carman inbox` does.
6. **The notice names carman.** With `dispatcher.notices.shortAnswers` (true as
   shipped) it says `carman give ID` and `carman no ID 'WHY'`, the
   message's id being short (`MMDD-HHMM-` and twelve hex digits), and no
   longer the context or the flags. Set false, where the owner has no
   carman, it says the `scripts/deploy.sh` lines as before. Its words stay
   within notify-owner's 900 characters and the asker's words stay one
   line.

## Reversible, and why chosen

- Asks listed are those that went to the owner. A child's ask goes to its
  parent's session, whose work it is to answer (ADR 0115); the owner can
  still give or refuse it by its id, and `carman give` says it was not
  asked of him.
- Only the owner and his machine reach the endpoint. A parent's session
  answers its child with `task extend` and `dispatcher send`, as before;
  the records allow it to give or refuse by id, should a client want it.
- The no's words are prefixed with which ask they answer ("No to your
  ask for more for task T (WHAT).") so a session woken by them knows what
  they are about; with no WHY it is told to go on within what it has.
- The value (`shortAnswers`) says what the notice does, not the
  program's name: what the chart deploys does not name the project (ADR
  0032), and it reads true for the shipped case. The dispatcher's own
  words name carman, as its other notices already do (`carman go`).

## Consequences

- An ask that was open when this is deployed has no record on its task:
  `carman give` refuses it, saying to use `task extend`; the next ask is
  recorded. Asks are at most one an hour per task, so few are affected.
- The ask's message body is unchanged: it still names `dispatcher task
  extend`, which is right for a parent's session and for any client.
- `dispatch send` and `dispatch reply` to a session do not mark its ask
  refused; only `carman no` (the endpoint's `no`) does.
- An ask to a parent's session that the run limit held (ADR 0120) stays
  the task's open ask; an ask to the owner is never held, as a message to
  him starts no run.
- The ask's message is sent under its id only where the lifecycle tells
  through messaging (`TellFor`, as the dispatcher always wires it); with
  `Tell` alone, as some tests do, the id the task keeps names no message.
- Where the task stands is read outside a transaction for a view (an
  update would hold what it read and wake the pool loop for a GET).
- Tests: `TestR7AnAskIsGivenOrRefusedByItsMessage`,
  `TestR7AChildsAskIsGivenWithinItsParentsRules`
  (`internal/dispatch/lifecycle/records`),
  `TestR7AnAskIsAnsweredByItsMessageOnPostgres`
  (`internal/dispatch/pgxdispatch`), `TestR2CarmanAsksListsTheOpenAsks`,
  `TestR2CarmanGiveShowsTheAskAndGivesIt`, `TestR2CarmanGiveAndNoRefuse`,
  `TestR2CarmanNoAnswersTheAskingSession` (`cmd/carman`, a stand-in
  dispatcher), `TestR10AnAskNoticeNamesCarman` and
  `TestR10AnAskForMoreSaysWhatItNeeds` (`internal/dispatch/notice`).
