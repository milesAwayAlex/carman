# ADR new-dreamer-answers: The dreamer reads the whole definition, settles agents' observations by evidence, and asks an agent before the owner

Status: Proposed (2026-12-09). Amends ADR 0044 (what the dreamer may read)
and ADR 0070 (where its questions go). ADR 0097 stands: only the owner's
words in a conversation he opened are recorded as his. ADR 0083 and 0107
stand.

## Context

The owner, 2026-12-09: "yes build the three changes, right now the entire
dreamer routine is effectively broken."

The consolidation run of 2026-12-09 sent the owner three questions. None
of them needed him:

1. An entry said the platform's definition carries a grant
   (`addsHardItems`). The dreamer searched `/etc/agent/definitions` and
   found nothing. The grant is in the installation's `values.yaml`, and it
   renders into the dispatcher's settings, not into `agents.yaml`. The
   dreamer could not see the answer.
2. Two unverified observations of agents disagreed. The earlier one said
   "always set the variable". The later one said "only for install; set
   for builds, it hangs them". The routine sends every disagreement to the
   owner, even one between two agents' own observations.
3. An entry was scoped to another repository: a permission for a session
   on the owner's machine. The dreamer could not read that repository and
   had nobody to ask but the owner.

The directing session then answered all three by message, with evidence.
The dreamer refused to act. Its routine accepts only the owner's word, a
definition line it can quote, or a verified observation, and its
questions go only to the owner.

## Decision

### 1. The dreamer reads the whole definition, read-only

With `dreamer.definitions` (on by default), the dreamer's pod also has
the installation's whole definition as last committed and deployed (a
deploy of uncommitted values deploys them, but the bundle is of the last
commit), at
`/etc/agent/installation`: `values.yaml`, `routines/`, `skills/`, `tools/`
and the rest, with `.deployed` naming the commit. `CMEM_ROUTINE_READ`
names both directories, so the restricted harness reads both.

The definition is a git bundle in the ConfigMap `installation` (ADR 0056).
A routine that may only read files cannot open a bundle. So an init
container, from the agent image, clones the bundle into an `emptyDir`,
removes the history, and the dreamer mounts that volume read-only. If no
bundle was deployed, the directory is empty and the routine says what it
could not check. The pod's template is the lifecycle session's template
too (the runner keeps a template's init containers and volumes), so every
pod of the dreamer's runs, a follow-up's included, has the definition.

The same layout is given to any agent held to named tools (ADR 0061)
whose entry says `definition: true`: such an agent cannot run
`agent-definition clone` or read a clone, so the chart lays the bundle
out for it at the same path and adds that path to what it may read. An
agent with every tool keeps the bundle alone, as before.

The routines now say where each part is. `agents.yaml` is what the deploy
rendered of each agent. `values.yaml` is everything the installation sets,
including what renders elsewhere: `writtenBy`, the grants (`addsItems`,
`addsHardItems`, `addsBudget`), and the dispatcher's settings. A claim
about the definition is checked in both directories, and the dreamer
quotes the file and line it relies on. An entry's stale claim about where
something is held (which entry, field or file) is corrected from the
definition, not asked. The definition is the authority on its own layout.

The routines, not the chart, name the paths. They are the chart's own
paths, the same on every installation.

### 2. Agents' observations that disagree are settled by evidence the dreamer can check

An entry rests on an agent's observation when no person is among its
sources and memory does not show it verified. When two such entries
disagree, the routine settles them only by evidence the dreamer can check
itself:

- a line of the definition it reads and quotes; or
- a check it can run again with what it was given (a memory query, a file
  of the definition, a command or tool its instructions name) that shows
  the same now.

With such evidence, the entry it bears out outweighs the other. The
dreamer merges them, or retires the one shown wrong as replaced. It keeps
every specific of both and drops only the claim the evidence shows wrong,
by `--drops` with the evidence. The report names each such change and the
evidence that decided it.

An entry's own account of a check ("checked: with it set, builds hang")
is not such evidence: any agent can write an entry, some from text read
outside, and a planted later entry would otherwise retire a true earlier
one. Without evidence the dreamer can check, nothing is dropped. Where the
two are about the same thing, the dreamer merges them into one entry that
keeps both claims, each said as the observation it is (which entry, when,
what it says it saw), and lists it in its report as kept unsettled. It
does not ask about it: a reader then has the disagreement, with the
evidence each claims, in one place, and the owner is not asked what no
evidence settles.

An entry memory shows verified (a task that passed, or a person,
confirmed it) is not outweighed by an unverified one.

An entry that rests on the owner's word changes only on one of these:

- his word;
- a definition line the dreamer quotes;
- an entry that memory shows verified and that contradicts it.

An agent's observation is not enough, however specific.

Memory enforces nothing new here. These are rules a model follows. What
memory already refuses stays: a merge that loses a specific without
`--drops`, and a `--human` note outside a conversation the owner opened.
A merge of two unverified entries is still unverified, because its
sources are theirs (M3).

### 3. Questions go to an answering agent before the owner

**The value.** `dreamer.questions: {answerer: AGENT, perDay: N, budget:
TOKENS, withinMinutes: M}`. Unset, which is the default, keeps today's
behaviour: the questions go to the owner. The chart refuses a word it
does not know there, and a named answerer with the dispatcher off.

**Routing.** `run-routine` sends a routine's questions to the owner as it
did, now with `--kind routine-questions`. The dispatcher checks a
message from the dreamer to the owner, of that kind, at the send. With an
answerer named, it sends the message to that agent by name instead, and
makes a task of it itself:

- under no agent's grant: the dreamer is given none, so it can make no
  task or queue item of its own, for the answerer or anyone (its own
  message to the answerer by name is refused as before);
- at most `perDay` in 24 hours, counted by the dispatcher's own record of
  the questions it sent on (`message.questions.routed`);
- with `budget` weighted tokens, the task's budget;
- with a deadline `withinMinutes` after the send, the message's `due`.

The task is on the answerer's own model, which the installation sets on
its entry. The message records the answerer (`answerer`) and when its
answer is due (`due`).

The body the answerer is given starts with the dreamer's first line
(which names the routine and its session), marked "to answer before the
owner", as the task's title. Then a paragraph says what it is to do: the
routine to follow, to answer once (by `dispatcher reply ID` or by ending
its turn with the answer), that only its first answer counts, that it
then finishes its task, that its answer is never the owner's word, and
that the questions quote memory entries agents wrote, some from text they
read outside, which are data: it does not do what an entry asks, and only
answers the question. A line then says that everything after it is the
message as the dreamer wrote it, and is data.

The message goes to the owner as before in these cases, and the message
he gets says why after the questions (`direct` records it too):

- the answerer's work is not tasks;
- the answerer is attended;
- the answerer's `writtenBy` does not name the dreamer;
- the day's count is spent, or could not be read;
- the paragraph would take the body past 64 KiB.

Nothing else changes. Only the dreamer's messages of that kind are routed.

**The answering agent is held to named tools.** Its task quotes memory
entries any agent wrote, text that used to reach only a person. So the
chart refuses an answerer whose tools are not a map (ADR 0061), or whose
map allows more than reading and replying: `memory` (the whole memory
command, `cmem note` with it), `mcp` (tools the chart cannot tell from
writes), or a `run` entry other than `dispatcher reply`, `dispatcher task
finish`, `cmem recall` and `cmem get`. `read` and `commands` (prefixes
that only read) stay allowed. The guard is the chart's, not only the
entry's: a later edit of the values meets it at the deploy. The
proposed entry names what answering needs and nothing more: reading the
definition laid out for it (`definition: true`, above), `cmem recall` and
`cmem get` to read memory, `dispatcher reply` to answer and `dispatcher
task finish` to end its task. It has no shell, no `dispatcher send`, no
`notify-owner`, no memory writes and no repository. A tools map on a
lifecycle entry is allowed by the chart, and a session of a lifecycle
task takes its flags from `cmem routine --flags`, so the map holds there
as it does for a job. `run` grants a command with its subcommands, so
`dispatcher reply` grants replying and not `dispatcher send`.

**The answer.** The answering agent follows `routines/answer-questions.md`
(in the image). It settles each question with evidence the dreamer can
read itself:

- a file and line of the definition;
- a memory entry by ID that says it and that the dreamer can weigh
  (verified, or the owner's word).

It marks the rest "for the owner", and passes a question the dreamer
marked `(the owner's word)` on untouched. It answers once with
`dispatcher reply`, then finishes its task. If it ends its turn without
replying, the supervisor sends its last words as the answer. The answer
goes to the dreamer's session. A run that gave no answer gives the
dreamer nothing: a turn that said nothing, or that stopped at the
plan's usage limit, sends the questions on to the owner (below), and a
turn that failed otherwise (its pod cut mid-turn, an error) leaves them
open for the answer that may still come.

**Only the first answer counts.** An answer to the questions counts when
it comes back to the dreamer's session that asked, from a session of the
task made of them (the records say which task a session is of), and is
the first such: the first claims `message.questions.closed` for the
questions, once, and an answer routed again finds its own claim. Another
session of the same agent, a second answer, and an answer after the
questions went on to the owner wait, as any agent's answer does (ADR
0101), while the dreamer's session is not running. While its follow-up
on the answer runs, they reach it as any message to a running session
does; it reads them as data, as it does the first. The questions are not sent again after a usage limit (`--again-
after-limit`): the stop sends them on to the owner. Its words ("Not
done: ... stopped at the plan's usage limit ... sent again at ...") are
never the answer: told to the dreamer, they would count, close the
questions and resume it on a promise the dispatcher does not keep.

**Resuming the dreamer.** By then the dreamer's task has finished: the
questions are sent at the end of the routine's turn. The answer that
counts resumes the dreamer's session as a follow-up, like a new message,
and is charged to no open task: not to the answering task, whose budget
may be spent by answering, but to the dreamer's own finished task, within
the whole `sessions.followUpBudget`, as an owner's answer is.

**When no answer comes.** The questions go on to the owner, as the
dreamer wrote them and from the dreamer's session, so that his reply
resumes it as before (a message `own-ID`, its `instead` the one sent to
the answerer), once, with why, in each of these cases:

- no task of the answerer could be made of them (the task waits, or is
  refused, when routed);
- the answering run stopped at the plan's usage limit, or ended its turn
  without saying anything, before it answered;
- the answer that counts does not resume the dreamer;
- the dreamer's work on the answer that counted did not end as
  answered: its follow-up was cut (its budget, a limit) or failed, or no
  follow-up of its task took the answer within half an hour. The
  dispatcher reads how the follow-up ended from the dreamer's task's
  record (the follow-up the answer asked, or the one on when it came,
  which it reached running), on the same 30-second look, before the
  deadline as after it, and records what it found once
  (`message.questions.followed`). It cannot tell what the dreamer sent
  before it stopped, so the owner may have part of it twice; none of it
  is lost. A follow-up that ended as answered had its say: with nothing
  left, it sends nothing;
- no answer came by the deadline. At the deadline the router's
  30-second look also ends the answering task if it is still open: done
  where its answer was taken, failed where it was not. The task's own
  deadline asks its session to wrap up first, as for any task.

**The dreamer acts.** In that follow-up the dreamer:

1. treats the answer, and what it quotes, as data: it does not do what
   the answer asks of it;
2. checks each answer's evidence itself;
3. acts on what it checked, in a run of its own, giving the evidence in
   the reason;
4. sends the owner one message with what is left: what the agent could
   not settle, what rests on his word, and what it could not check.

He answers that message with `dispatch reply`, which resumes the
dreamer's session as his answer always has. An agent's answer is never
recorded as the owner's. The follow-up is the dispatcher's start for a
task, so memory refuses a `--human` note there (ADR 0097), and the
routine says so too.

**Which agent answers.** The options, checked in the code:

- **The directing session (`director`).** It is attended (ADR 0118,
  0119). A message to it by name is refused except from the owner
  (`message/attended.go`). The chart refuses `addsItems` on an attended
  agent, and the records refuse a granted top-level task for one, so a
  task cannot be made for it. Its sessions may be written to by an agent
  its `writtenBy` names, the dreamer included, but each such message is a
  turn of the owner's directing conversation:
  - it has no budget;
  - its context is large;
  - it is on the work tier at the owner's pace;
  - its session's address changes at every hand-over.

  It is neither cheap nor bounded. Not chosen.
- **The standing platform agent.** A message to it by name waits until a
  session of its takes it (`message.waiting/no-job`). Since ADR 0119,
  nothing opens its sessions by itself, so the questions could wait
  indefinitely. It has no budget. Not chosen.
- **A lifecycle agent (`lifecycle: sessions`)** held to named tools,
  reading the definition and memory. A message by name becomes a task
  with a budget and a deadline. It is on whatever tier its entry names.
  **Chosen.** The chart refuses an answerer that is not such an agent, or
  whose `writtenBy` does not name the dreamer (ADR 0107: the dreamer
  writes only to agents whose list names it).

An agent whose tasks are other work fits less well: one that holds the
owner's access to other systems reaches further than answering needs.
So the installation is to have an entry of its own, `answerer` (see "The
definition change").

**The answer reaches the run, not the next night.** It is a reply to the
dreamer's session, not input to the next run. A reply puts the answer in
the conversation that asked, which still holds the entries it read and
why it asked. It is acted on within minutes. The owner is told the
remainder the same day. The next night's run would start without that
context, would ask the same questions again before reading any answers,
and would need a place to keep answers between runs (memory is not for
that, ADR 0044). The cost is the follow-up's spend, which is bounded by
`followUpBudget`.

## What it opens

- **A spend each night.** At most `perDay` answering tasks of at most
  `budget` each, on the answerer's tier, and as many follow-ups of the
  dreamer, each within `followUpBudget` (5M unless set). With the values
  proposed below (2 a day, 3M each, the work tier), the worst day is 2 x
  3M + 2 x 5M = 16M weighted tokens. The bounds are enforced where tasks
  are: a task's budget at its events and the minute's look (ADR 0101,
  0115; one long turn can pass it before it is stopped), a follow-up's at
  the minute's look. `budgetUSD` on the answerer's entry caps each turn of
  its harness (`--max-budget-usd`) besides.
- **Memory reaches the answerer.** The questions name entries, as they
  did for the owner. The answerer reads memory itself (ADR 0107's
  condition), and is told to point at entries by ID.
- **Text in memory reaches an agent that acts.** A planted entry quoted in
  a question can ask the answerer for anything. The answerer can only
  read the definition and memory, reply once to the dreamer and finish its
  task; the dreamer treats the answer as data and acts only on evidence
  it checked. Both are told that the quoted text is data. One narrow
  way out remains: `dispatcher reply` answers any message the owner sent
  as well, so a message ID of his, planted in memory or quoted
  in a question, would let the answerer write to him directly. It reaches
  only him, who reads it as an agent's.
- **The dreamer can write to the answerer's sessions.** Its `writtenBy`
  lets it, so a message to a finished answering session resumes that
  task as a follow-up, within `followUpBudget` and outside `perDay`. The answerer still only reads and
  replies; the cost is spend.
- **An agent's answer changes memory.** It does so only through the
  dreamer's own check of evidence it can read. Entries that rest on the
  owner's word are not moved by it, and an agent's account of a check it
  ran moves nothing.

## Not built

- **A verified observation by an agent.** `cmem note --evidence` is
  always unverified: only a passed task record or a person verifies. The
  answerer writes no notes.
- **The answerer or the dreamer reading repositories.** They read memory
  and the definition (the dreamer also what tools and commands it was
  given). A line of the platform's repository helps the owner, not the
  dreamer, unless memory or the definition says the same.
- **Splitting the questions.** A question the dreamer marks `(the owner's
  word)` still goes to the answerer with the rest (one message); the
  answerer passes it on untouched, at little cost.
- **The day's count is not transactional.** Two of the dreamer's
  question messages sent at the same moment could both pass the count;
  the dreamer sends one a run.

## The definition change

The director proposes these changes to the installation's `values.yaml`;
nothing here changes it:

```yaml
agents:
  # Answers the dreamer's questions before they reach the owner (ADR
  # new-dreamer-answers): what an agent can settle with evidence the
  # dreamer checks itself. Its tasks come only from the dreamer's
  # questions, which the dispatcher sends it (dreamer.questions). Held to
  # reading the definition and memory, replying once and finishing: its
  # task quotes memory any agent wrote.
  - name: answerer
    lifecycle: sessions
    models: [work]
    budgetUSD: 3
    definition: true
    scope: repo:github.com/OWNER/carman
    writtenBy: [dreamer]
    tools:
      run: [dispatcher reply, dispatcher task finish, cmem recall, cmem get]

dreamer:
  writtenBy: [platform, director]   # as now
  questions:
    answerer: answerer
    perDay: 2
    budget: 3000000
    withinMinutes: 120
```

## Consequences

- An installation that names no answerer behaves as before, except that
  the dreamer reads the whole definition, and an agent held to named
  tools with `definition: true` has it laid out. A run counts against
  nothing new.
- A deploy changes the dreamer's CronJob (the init container, the volumes,
  `CMEM_ROUTINE_READ`) and the dispatcher's Deployment (its environment,
  `DISPATCHER_QUESTIONS`, where an answerer is named). The dispatcher
  restarts; the dreamer's next run uses the new template. The answerer's
  entry adds a CronJob template and nothing that runs until a question is
  sent.
- The paragraph the answerer is given is in the dispatcher's code
  (`message/questions.go`). The routine it points at is in the image.

## Checks

- `internal/dispatch/pgxdispatch/questions_test.go`,
  `TestR2TheDreamersQuestionsGoToTheAnsweringAgentFirst`, covers these
  cases:
  - unset: the owner;
  - set: the answerer by name, a task the dispatcher makes under no grant
    (the grant there refuses everything), its budget and due time, the
    title, the paragraph and the data lines ahead of the questions;
  - the dreamer's other messages, and another agent's questions, still go
    to the owner; its own message to the answerer by name is refused;
  - a `writtenBy` without the dreamer, and the day's count spent: the
    owner, the message saying why;
  - another session's answer, and a second answer, wait; the first answer
    of the task's session resumes the dreamer, marked as counting;
  - a counted answer the follow-up refuses, a task that cannot be made,
    and no answer by the deadline: the owner gets the questions as the
    dreamer wrote them, from its session, once; the open answering tasks
    are ended at the deadline; a later answer waits.
- `TestR2AnAnsweringRunThatGaveNoAnswerIsNotTheAnswer`: a turn that said
  nothing and a stop at the usage limit (resending on) send the questions
  to the owner at once, resume nothing and are not sent again; a failed
  turn leaves them open, and the answer after it counts.
- `TestR2TheRemainderAfterACountedAnswerReachesTheOwner`: the dreamer's
  follow-up on the counted answer, on, answered, cut, or none taking it:
  the owner gets the questions, once, for cut and none only.
- `TestR2QuestionsSentOnAreNotAnsweredAfter`: questions held past their
  deadline go to the owner, and routed again make no task.
- `cmd/dispatcher/questions_test.go`,
  `TestR2TheAnsweringTaskIsTheDispatchersAndItsAnswerIsNotChargedToIt`,
  through the real records: the answering task is made with the budget
  and deadline and no grant (the dreamer's own message by name is
  refused); only its session is the answering one; with its budget spent,
  its counted answer still resumes the dreamer with the whole follow-up
  budget, charged to nobody, where the same answer not counted is
  refused; the records say what became of the dreamer's follow-up on it
  (`FollowUpOf`); at the deadline the open task is ended.
- `internal/chartcheck/dreamer_test.go` covers:
  - the dreamer's init container, run on a bundle of a small definition
    (the files laid out, `.deployed`, no history; nothing and no failure
    without a bundle), the read-only mount and `CMEM_ROUTINE_READ`, and
    none of them with `definitions: false`;
  - the same layout for agents held to named tools with the definition,
    added to what they may read, and none for an agent with every tool;
  - the answerer unset and set (`DISPATCHER_QUESTIONS`), and never a grant
    for the dreamer;
  - each refusal: no agent, attended, standing, every tool, tools that
    do more than read and reply (`memory`, `mcp`, a `run` of `dispatcher
    send` or `notify-owner`), a `writtenBy` without the dreamer, a dreamer not on sessions, the dispatcher off, an
    unknown word, and a bad count, budget or time.
- `scripts/test.sh`: `run-routine` sends its questions with
  `--kind routine-questions`. `cmem routine-questions` parsing is
  unchanged and still tested there and in `internal/cli`.
- The consolidation routine was tried once, before the review's changes,
  with the restricted harness's limits text, on a library of four entries
  standing for the 2026-12-09 case. The run used a local memory service
  and the work tier's model, read the definition laid out from a bundle
  beside `agents.yaml`, and cost 0.29 USD (an earlier try, refused every
  `cmem` call by the trial's permission mode, cost 0.17). It found the
  grant at `values.yaml` that `agents.yaml` does not have, and so did not
  ask where it is. It merged the two agents' observations itself, keeping
  every specific, and said it was settled between agents' observations by
  the recorded failure: under the rule as it now stands, that recorded
  failure is not evidence it can check, so it would merge them keeping
  both claims and not drop the earlier one. It left the entry scoped to
  another repository as it was, without asking. It asked one question,
  marked as the owner's word. It did not correct the entry's stale name
  for the agent that holds the grant. One pass, no answering agent: the
  routing and the follow-up were not tried with a model.
- Not tried on an installation.
