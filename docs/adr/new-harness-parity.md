# new-harness-parity: Two harnesses at parity: the harness is a property of a tier, and equal is a matrix of checks

Status: Proposed (2026-12-14). A design and a plan of slices; it builds
nothing. Builds on ADR 0147 (Codex tried in a trial). Adds to ADR 0106
(tiers), ADR 0029 (the ladder), ADRs 0031 and 0035 (the proxy's
credentials and their renewals), ADRs 0050, 0064 and 0105 (the meter, its
limits and its unit), ADR 0055 (accounts), ADRs 0045, 0053, 0075 and 0080
(messages and standing sessions), ADRs 0099, 0103, 0104 and 0118
(sessions of tasks, routines as sessions, going into one, the owner's
conversations), ADRs 0061, 0084, 0117 and 0126 (what an agent may do),
ADR 0089 (skills) and ADR 0068 (the stand-in). It supersedes none of
them: each keeps its decision for the first harness.

## Context

The platform runs one harness, Claude Code, against one model API. ADR
0147 tried OpenAI's Codex CLI as a second one, in a trial, with real
turns under a ChatGPT plan: the plan's backend answers through the
proxy's interception; the pod holds a placeholder that names no account;
one renewal renews the sign-in; Codex falls back from a WebSocket to
HTTP, which the proxy can count; Codex calls hooks on six events with
the fields today's hooks read; its sandbox does not start in an
unprivileged pod.

The owner, 2026-12-14: "ideally i want to see them functionally equal,
so we can run any task with either type. once that is achieved, we
should run evals and measure codex models to set the model-effort
levels." He also decided that agents on Codex run under his plan's
sign-in as a standing arrangement, not a trial's, and that what they
send there (their prompts, the platform's instructions, memory's text)
may go to that provider.

Where the code stands (read for this record, at the commit it branches
from):

- A tier is `{model, effort}` (`internal/modeltier`); nothing names a
  harness. A tier's name may not start with `claude-`; a model whose name
  contains one family's word is taken for the strongest
  (`budget.strong`); the default model is one vendor's.
- The supervisor has an interface for its harness (`supervisor.Harness`:
  `Setup`, `Turn`; `Interactive`: `Open`, `Alive`, `Close`) with one
  implementation, and assumes the first harness around it: the
  dispatcher's session id is given to the harness as its conversation's
  id; whether a turn resumes is whether a file exists at that harness's
  path; compaction is a typed `/compact`; the gate on background work
  knows that harness's shells by a path and its subagents by records of
  its conversation file; a usage limit is known by the words of its
  error.
- Everything else starts the harness by name with its own flags:
  `cmem routine` (jobs, and the flags every start is given),
  `agent-resume` (message runs), `agent-open` and `agent-session`
  (standing sessions), `child-harness`, `usage-reading`,
  `stand-in compare`, `bench/transfer`. The only seam is
  `CMEM_ROUTINE_HARNESS_CMD`.
- The agent's configuration is written at each start by `agent-env` into
  that harness's files (settings, first-start answers, skills, plugins,
  permission rules), and the chart checks an entry's rules as that
  harness's syntax.
- The meter fronts one host, parses one API's stream and headers, binds
  sessions by that harness's header, and refuses in shapes made for it;
  the stand-in imitates that API alone.
- About a dozen readers open the harness's conversation file (for the
  model that answered, a switch of model, a limit stop, the directory, a
  session's title, work still in flight).
- Forty-one `scripts/check-*.sh` try the platform; some twenty of them
  start a real harness, and none takes a harness as an argument
  (`check-codex.sh` tries Codex by a script and values of its own).

So "the same task on either harness" is not one change. It is a seam
through each of those places and a way to know when the seam is whole.

## Decision

### 1. The harness is a property of a tier

`tiers.NAME` takes a third key, `harness`: `claude` (where unset) or
`codex`. Nothing else names a harness: no flag, no key on an agent's
entry, no variable a session may set. Every place that takes a tier's
name therefore takes Codex with no new surface: an agent's `model`, a
job's `models` (each rung of its ladder), the dreamer's `models` and
`modelsFor`, the queue's `model` and `strongest`, `dispatcher task
create --tier`, `dispatcher priority add --tier`, `carman go --new
--model`, `child-harness TIER`, and the models a trial may ask for.

- A model named directly, with no tier, runs on the first harness, as
  today. To run on Codex, name a tier.
- The chart ships the four tiers of ADR 0106 as they are. An installation
  with a Codex account adds tiers for it under names of its own; this
  record, the skill `choosing-the-model` and the evaluations call them
  `check-codex`, `scoped-codex`, `work-codex` and `hard-codex`, the kind
  first. They are ordinary tiers: the kind of work chooses among four
  kinds as before, and the harness is a second choice made by whoever
  makes the work (the owner, the director, a ladder's next rung).
- A tier's name may start with no vendor's model prefix (`claude-`,
  `gpt-`, `codex-`). A tier's `effort` is checked against the words its
  harness takes. A tier with `harness: codex` in an installation that has
  no Codex account (decision 2) fails the render, named.
- What is recorded: `harness` beside `tier_asked` and `tier_answered` on
  a run (`run.usage`), a task, an item and a session's profile, which
  today holds only the harness's version. A tier redefined later changes
  no work already made, as ADR 0106 has it.
- A session of a task has one harness from its first start to its end;
  its profile is fixed then (ADR 0099). It changes harness only by a
  hand-over or a move (decision 12). A job's ladder may cross harnesses
  freely: each attempt is a process of its own.
- "Hard" stops being a model's family name in the code: an item is hard
  when it is marked so or its model is the one the tier `queue.strongest`
  names. `hardChildren` and `addsHardItems` bound that tier only; a Codex
  tier is held by its account's windows (decision 3).
- While the slices are being built, a start on a Codex tier of a kind
  not yet built is refused at its making, with the reason (`harness
  codex: standing sessions are not built yet`), from one list in the
  seam that each slice shortens. Nothing falls back to the first harness
  silently.

Moving a whole kind of work to Codex by hand is then one line of the
installation's definition (the tier's own entry, or an agent's `model`),
and moving one task is `--tier`.

Options weighed. *A key on the agent's entry* (`harness: codex`): a
second place to say it, and a task, an item and a rung could not choose.
*Inferred from the model's name*: no new key, but a guess, and a model
both vendors' harnesses could serve would have no answer. *A nested
tier* (`tiers.work.codex: {...}`, asked for as `work@codex`, with a
default harness for the installation): it keeps four names and makes
"work of this kind, on that harness" explicit, at the price of a second
syntax wherever a tier is read, and an installation-wide default that
would move every session at once. The flat map is the plan the owner
agreed to and needs no new parser; the naming convention carries the
kind.

### 2. The sign-in is held and renewed in the installation's proxy

- `egress.codex` in the values: `enabled`, the secret that holds a
  sign-in (`auth.json`, made by a person from a sign-in on their own
  machine with a `CODEX_HOME` of its own), and the account's name for the
  records. With it the egress pod gets the renewal of ADR 0147
  (`codex-credential`, moved from `deploy/codex-trial` to `deploy/agent`):
  one replica, the only refresher, the refresh token used once and kept
  on the renewals volume.
- The meter, not the proxy's own filters, puts the token and the
  account's id on requests (decision 3), as it does for the first API.
  It reads the renewed value where the renewal writes it; a pod of an
  agent holds the placeholder of ADR 0147, which names no account, and
  no environment variable of Codex's that names a key.
- The trial's live sign-in is taken over without a new one, by ADR
  0147's four steps (the kept file piped into the installation's secret,
  the trial taken down at once, the installation's renewal taking it
  once). It is the act of someone who may read the trial's pods and make
  the installation's secret; it is done once, with slice A3, and
  `check-codex.sh` against the installation is its check.
- One Codex account at first. Accounts gain a `provider` in the records
  (`model.account`, `model.usage`, `usage.observed`), so that a second
  Codex account is a second renewal and an entry, not a redesign; the
  rules that choose among accounts (ADRs 0078, 0081, 0088, 0131) consider
  only accounts of the request's provider, and with one account have
  nothing to choose.

Options weighed. *Credentials entries on the plan's host, as the trial
had them, with the meter only counting*: two places would know the host,
and a refusal for a budget would be made by one and the credential by
the other. *An API key*: no renewal and no doubt about terms, and paid
per token; the owner chose the plan. *A static access token of a
business plan*: not offered for the plan in use.

### 3. The meter knows a second provider

The meter fronts one upstream today. It gets a second, as it already
has a second listener for trials: the proxy ends TLS for the plan's host
as it does for the model's and hands its requests to the meter with the
caller's address, and each upstream has a `provider`. What a provider
says: its host, the paths that are counted, the paths that are open
uncounted, how a stream's use is read, which headers carry the standing,
which header names the session, and how a refusal is shaped for its
harness. For Codex, as ADR 0147 measured:

- **Host and paths.** `chatgpt.com`. Counted: `POST
  /backend-api/codex/responses`. Open: the model list, the account's
  settings, the plan's standing (`/backend-api/wham/usage`). Everything
  else is refused, so that the credential serves nothing else there,
  with paths made plain before they are matched; `egress.watched` of ADR
  0147 goes when this is built.
- **WebSocket.** An upgrade at the counted path is refused, uncounted,
  and Codex asks over HTTP. Codex is told not to try where a setting of
  its own does that under a plan's sign-in (to try in slice A5; it was
  tried against a stand-in only), since each session otherwise spends
  some seven seconds asking. Reading frames inside a WebSocket is not
  built: it buys nothing HTTP does not give.
- **Use.** From the last `usage` object of the answer's stream. In
  weighted tokens: input that was not cached 1, cached input 0.1, output
  (reasoning included) 5; this API reports no cache write. In list-price
  dollars: the price table (`dispatcher.limits.prices`) gets the Codex
  models, an unknown one priced as the dearest known of its provider.
  Task budgets, `proxyLimit` and the meter for trials count Codex use in
  the same weighted tokens as before, so that a budget means the same
  number on either harness; that the number buys different work is what
  the evaluations measure.
- **Standing.** From `x-codex-primary-*` and `x-codex-secondary-*` on
  every answer, written as `usage.observed` with the provider and the
  account: a window is named by its length (300 minutes is the five-hour
  window, 10 080 the week), and a window of another length is recorded
  under its minutes and used by no rule until one names it. The reading
  job asks the plan's usage path through the meter, which calls no model.
- **Sessions.** Bound to the caller's session by Codex's `session-id`
  header, as the first harness's header is read today. The model that
  answered a request is recorded from the answer, which is how a run or
  a session on Codex is known to have been served by another model than
  the one asked for (ADR 0090's `switched`).
- **Refusals.** A pod that is no agent's, a budget spent and a model not
  allowed are refused in the shape Codex shows its user as final and
  does not retry; a refusal of the plan's own (`usage_limit_reached`)
  passes as it is and is recorded as a reading (ADR 0052).
- **Planning.** `dispatcher plan`, `limits`, the queue's admission and
  the admission rule reckon per provider: an item or a task on a Codex
  tier is held on the Codex account's windows and not on the first
  provider's, and the reverse. That is what lets the queue go on with
  Codex work while the first provider's week is spent.
- **The stand-in** speaks the second API as well (the stream's events
  with a `usage`, the standing headers, the model list, a refusal of each
  kind, scripted tool calls in that API's shape), and `stand-in compare`
  sets it beside the real backend with a real Codex asking both.
  Without it the checks of decision 13 would each need a model.

### 4. One seam, in one package

Everything that differs between the harnesses is behind one Go package,
`internal/harness`, with an implementation for each, used by both
binaries. Shell that needs an answer asks `dispatcher harness ...` and
names no harness itself. What the seam answers:

| Concern | For example |
|---|---|
| The start | The command and arguments of a headless turn and of a session at a terminal; how the prompt is given; the environment; the version |
| The stream | A turn's result, whether it failed and why, what was denied, use by kind of token, the models that answered, a limit's refusal and its reset, the conversation's id |
| The conversation | Where its file is; the readers the platform has of it (the model that last answered, its directory, its title, work still in flight, a limit stop, a digest of its last words) |
| The hooks | The events' names, the fields of the input, the shape each event's output must have |
| The terminal | Which process is the harness, what an empty prompt looks like, how compaction is asked for |
| The configuration | Decision 5 |
| What is not built | The list decision 1 refuses by |

`supervisor.Harness` and `Interactive` stay as they are and get a second
implementation; `cmem routine`, `agent-resume`, `agent-open`,
`child-harness` and the readers go through the package.

Options weighed. *A `claude` that is a wrapper around Codex* (translate
the flags and the stream, leave the callers alone): the cheapest start,
and the pretence ends at the conversation file, the hooks and the
terminal, each of which would need its own lie. *Codex driven through
its app server's protocol* (`turn/start`, `turn/steer`, a queue), with a
supervisor of the platform's for every kind of session: the sturdier
way to wake and steer, and it rests on methods marked experimental and
gives the owner no terminal; the seam does not rule it out later.
*Each vendor's SDK*: a second supervisor.

### 5. One image, and the configuration made from the same entries

- **The image.** The agent image carries both harnesses. Codex is one
  pinned release named with its digests (`deploy/agent/codex-release`,
  as ADR 0147's file), with the two programs of the release it runs
  beside itself, laid in by the image's build and the warm job; it does
  not update itself, and a new release is a commit, after which
  `check-codex.sh` is run. One image, because a ladder, a move and a
  standing pod's sessions cross harnesses inside one pod.
- **The configuration** is written at each start, for the harness the
  start is on, from the same entry:

  | From the entry | For Codex |
  |---|---|
  | Model and effort (the tier's) | `model`, `model_reasoning_effort` in `config.toml` |
  | The platform's hooks | Managed hooks (`/etc/codex`, laid by the image, so that no trust is asked), calling `cmem hook codex` and `dispatcher hook codex` |
  | Instructions | No file is written for either harness: a routine's prompt, and memory's text by the hook at the start. What the first harness is told by a flag Codex lacks (a restricted run's limits) goes into `$CODEX_HOME/AGENTS.md`; a repository's `CLAUDE.md` is read through Codex's fallback file names, and a home's own instruction file is given beside |
  | Skills (ADR 0089) | The same tree linked into `$CODEX_HOME/skills`, a user's own by that name staying |
  | MCP servers | `[mcp_servers]` in `config.toml`, from the same JSON |
  | Plugins | Decision 10 |
  | `tools`, `deniedTools`, `permissions`, `permissionMode` | Decision 9 |
  | The harness's own memory off, no analytics, no update check | `config.toml` |
  | The sign-in | The placeholder file |

- `CODEX_HOME` is on the volume that holds the first harness's
  conversations today (a session's volume, a standing agent's home), so
  that suspension, the storage tiers, the backup and a kept conversation
  carry Codex's conversations by the same rules; the admission policies
  and `session-tier` learn its paths.
- An entry stays written once, in the first harness's words where it has
  words of a harness (a tool's name, a permission rule): the seam
  translates, and a word it cannot translate fails the render for an
  entry that can start on Codex, named (decision 9).

### 6. `cmem hook codex`

The present hook with Codex's events and shapes, from the seam's table:
the index at `SessionStart` (whole: Codex's own cut of long context is
turned off for it); recall at `UserPromptSubmit` and before a command
(`PreToolUse`, the tool Codex names `Bash`); after a command that
failed, told from `PostToolUse`'s `tool_response`, since Codex has no
event for a failure; and the prompt at the end of a turn as `{"decision":
"block","reason":TEXT}`, which Codex makes a new prompt, guarded by
`stop_hook_active`. `adapters/codex` says how a person installs it on
their own machine. To try in its slice, because the trial's hooks
printed nothing after `SessionStart`: that Codex takes
`additionalContext` on the three later events, and what a blocked `Stop`
does to a headless turn.

M8's arm does not use it: memory through `AGENTS.md` and the CLI alone
worked in the trial and is what M8 asks for.

### 7. `dispatcher hook codex`

| Need | On Codex |
|---|---|
| Register, and the session's id | `SessionStart`; the id is Codex's, learned (decision 8) |
| Busy | `UserPromptSubmit`, `PostToolUse` |
| A message between tool calls | `PostToolUse` with `additionalContext` (each call, not each batch) |
| A message at the end of a turn | `Stop` blocked, the message as the reason |
| Idle; the gate on background work | `Stop`; the gate's answer is already a blocked `Stop` |
| A cut turn | Headless: the stream's `turn.failed`, read by the supervisor. At a terminal: inferred by the hook from the failed request Codex reports with no `Stop` after it, recorded as `session.cut` |
| Compaction counted | `PostCompact`, and `SessionStart` with `source: compact` |
| The end | `SessionEnd`, inside the three seconds Codex gives it |
| Waking an idle session | No hook can. Headless: the supervisor starts a turn, as today. At a terminal: the watcher types the line (`agent-wake`, ADR 0075), which becomes the only wake there and not the fallback |
| A model changed | Not from the conversation: the meter's record (decision 3) |
| A wake the session armed itself | The tools' names and the prompts' marks are the first harness's; for Codex the seam says which exist, and none is assumed |

The gate's knowledge of what still runs (the harness's shells by a path
of its home, its subagents by records of its conversation) is the
seam's, written for Codex from what its release does; where Codex has no
background work of a kind, the gate has nothing to ask about it.

### 8. The supervisor: start, resume, the stream, the learned id, cut turns

- **Start and resume.** `codex exec --json` for a first turn and `codex
  exec resume ID -` after, the prompt on standard input, with the
  approvals and sandbox bypassed where the entry's mode is bypass
  (decision 9). Whether a turn resumes is whether the session's record
  has a conversation id, not whether a file exists.
- **The learned id.** Codex chooses its conversation's id and says it in
  the stream's first event and to every hook. The session's record gets
  a `conversation` beside the dispatcher's own id, written when first
  seen and before the turn goes on; a pod that died between the start
  and that write finds the id again from the one conversation file under
  the session's `CODEX_HOME`. For the first harness the two ids stay
  equal.
- **The stream.** The turn's last message, `turn.completed` with its
  use, `turn.failed` with its error; the file kept under
  `/session/turns` as today.
- **Cut turns and limits.** `turn.failed` for an error of the API is a
  cut turn: recorded, and told to go on by ADR 0080's rule. A refusal
  for the plan's limit is known by its code (`usage_limit_reached`), not
  by words, and holds the wake until the reset the standing names (ADR
  0067).
- **Compaction.** Counted by the hook. A pod made only to compact
  (`compactAfter`) asks the seam how; if Codex has no headless way, no
  such pod is made for it and the session relies on Codex's own
  compaction, the hand-over at the second compaction standing either
  way.
- **A turn's budget.** Codex has no bound in dollars for a turn; the
  task's budget at the meter is the bound, as it already is.
- **At a terminal** (ADR 0104, 0118): `codex resume ID` in the session's
  tmux window, the first-start questions answered beforehand through
  the seam, busy and idle from the hooks as today.
- **A routine as a session** (ADR 0103) and **registered commands** are
  the supervisor's own and need nothing.

### 9. What an agent may do

Codex's sandbox does not start in an unprivileged pod, so a Codex
session there runs with approvals and sandbox bypassed and the pod as
its boundary, as a `tools: all` agent in bypass mode runs today. Each
control the first harness gives is carried as follows.

- **`tools: all`, mode bypass.** Equal as it is.
- **`agent.deniedTools`, `agent.permissions` (deny), a `tools:` map,
  `tools: memory`.** Held by a managed `PreToolUse` hook that the image
  lays and the session cannot edit: `dispatcher hook codex --permit`
  reads the same rules the first harness is given, translated by the
  seam, and answers deny for what they do not allow. Three conditions
  make it a control and not a hint, and the slice (C4) proves each
  before any restricted agent is started on Codex:
  1. *Every tool passes it.* From the pinned release's source and by
     trial, each tool Codex can call either runs `PreToolUse` or is
     switched off in the managed configuration. A release that adds a
     tool fails the check until the table names it.
  2. *A command is read as the shell reads it.* A rule that allows a
     prefix is not satisfied by a line that starts with it: the
     evaluator parses the command (lists, pipes, substitutions,
     redirections), holds every simple command in it to the rules, and
     refuses what it cannot parse.
  3. *It fails closed.* A hook that errors, times out or is absent
     denies; the managed configuration forbids running without it, and a
     nested Codex (`child-harness`) gets the same.
  A deny rule on a tool Codex does not have is satisfied by its absence.
  A rule in a shape the seam cannot translate fails the render for an
  entry that can start on Codex.
- **Auto mode** (ADR 0117). Codex's automatic review of commands needs
  its sandbox. Two things are done, in this order:
  1. *Make the sandbox start* (slice A7): a pod with a user namespace of
     its own (`hostUsers: false`) and the least that bubblewrap then
     needs, tried on the cluster in use, with `codex sandbox` as the
     check. If it holds, `permissionMode: auto` on Codex is Codex's
     automatic review, and a read-only sandbox becomes a second hold on
     restricted agents.
  2. *Until it does, refuse.* An entry whose mode is `auto` does not
     start on a Codex tier, with that reason, unless the entry itself
     says what its Codex sessions run as (`permissionModeFor: {codex:
     bypassPermissions}`). That key is the owner's to set in his
     installation's definition: it puts those sessions back where every
     agent was before ADR 0117, inside the pod's and the proxy's bounds
     and with no reviewer between text from outside and a command. The
     platform ships refusing; the mode a session ran in is on its
     record.
- **`noModelFallback`** has nothing to forbid on Codex, which is not
  known to change a session's model by itself; the meter's record of the
  model that answered (decision 3) is the check on that belief.

Options weighed for restricted agents. *Keep them on the first harness
for good*: simple, and then not every task runs on either. *Codex's own
command rules* (`execpolicy`): its own parser of commands, and it rules
on commands alone, and whether it holds with approvals bypassed is not
known; slice C4 tries it as a second layer, not the first. *A shell and
a path that hold only the allowed programs*: a second image per entry.
For auto mode, *a reviewer of the platform's own behind the hook*: a
model asked on every command by a component the platform would have to
write and tune; not before the sandbox has been tried.

### 10. Plugins

A plugin (ADR 0118's attended agents, an entry's `plugins`) is in the
first harness's format and installed by it. For a start on Codex the
seam lays out, from the plugin as installed, the parts that have a place
in Codex: its skills (into `$CODEX_HOME/skills`) and its MCP servers
(into `config.toml`). Its hooks, commands and agents are not carried at
first; an entry's record says which parts of which plugin a Codex
session did not get, as a plugin that could not be installed is said
today. Codex's own plugins and their marketplace stay closed at the
proxy (ADR 0147).

### 11. Jobs, routines and the dreamer

`cmem routine` starts its attempt through the seam, so a ladder's rung
on a Codex tier is an attempt on Codex: use and cost from `exec --json`
(tokens; dollars from the price table, since Codex says none), a limit
by its code, the result by `cmem routine-result` as today.
`agent-resume` (message runs, queue items) and `run-routine` the same.
A restricted routine (the dreamer, a surveyor, an answerer) starts on
Codex only once decision 9's hook holds; until then such an entry's
Codex rung is refused at render. `CMEM_ROUTINE_HARNESS_CMD` stays for
trying a third harness by hand.

### 12. Across harnesses: the hand-over, and a move the platform makes

A conversation is not continued in the other harness: the files differ,
and so do the caches. What crosses is what already crosses a hand-over.

- **A hand-over** names the next session's tier (`dispatcher task
  handover ID --tier T`, the present tier where unset). The next
  session's profile is made afresh on that tier's harness; it is given
  the hand-over's text, the volume with the working tree, and the path
  of the old conversation's file to read with shell tools.
- **A move** is for a session that cannot write a hand-over, because its
  model does not answer: `dispatcher task move ID --tier T 'WHY'`, by
  the owner, his machine or the session that made the task. The platform
  ends the session's turn if one runs, and starts the next session on
  the tier named with a hand-over it makes itself and says it made: the
  brief, the task's progress lines, the last hand-over if there was one,
  what the working tree holds that no commit does, and a digest of the
  old conversation's last assistant texts, made by the seam's reader
  with no model. What was only in the old session's context is lost, and
  the next session is told so.
- **Back** is an ordinary hand-over, or a move.
- **By rule, later** (slice C9): a tier may name the tier that takes its
  work when its provider refuses (`tiers.work.else: work-codex`). The
  rule moves a task when every account of its provider is refused past
  the task's next wake, or its turn was cut the five times of ADR 0080,
  and starts new work of that tier on the other while that lasts; each
  act is recorded and the owner told in a line. Until it is built the
  move is made by hand.
- **The owner's conversations** are not moved. He may open a new one on
  a Codex tier.

### 13. Equal is a matrix of checks

Parity is the matrix below passing for both harnesses, by one command,
and nothing else. A check that tries a real harness takes the harness
from its environment; what applies to one harness only is listed here
with its reason.

### 14. Evaluations come after, and set the Codex tiers

Until the evaluation is run, an installation's Codex tiers name the
model Codex's catalogue gives by default, at the effort of the tier of
the same kind, and are for the fallback and for the checks. The
evaluation below then sets each one.

## What stays with the first harness, and why

- **Choosing among several accounts, and sessions bound to accounts**
  (ADRs 0078, 0081, 0088, 0131): there is one Codex account. The records
  carry the provider; the rules are owed a Codex side when a second
  account is added.
- **A harness that changes its model by itself** (ADRs 0090, 0092):
  Codex is not known to. The meter's record stands in.
- **Auto mode**, until the sandbox starts in a pod (decision 9).
- **A plugin's hooks, commands and agents** (decision 10).
- **The import of the first harness's own memories** (`cmem import`),
  which is about that harness's files.
- **One conversation continued natively in the other harness**: not
  possible in either direction.
- **Sessions on the owner's own machine** (ADR 0049): the hooks install
  there from `adapters/codex` (slice C10); opening a session again there
  is not built for either harness.

## The check matrix

`scripts/check-parity.sh CONTEXT [claude|codex|both]` runs the rows below
and prints the table: for each check and harness `pass`, `fail`, `not
yet` (the check's Codex side is not built: exit 3 from the check) or
`n/a` with the reason this record gives. It ends well only when no cell
is `fail` or `not yet`. **Functionally equal means that command ends
well for `both`.** A row leaves the matrix, or becomes one harness's
only, by a change to this table in a record, not by a judgement at the
time.

How a check takes its harness: `HARNESS=claude|codex` in its environment
(`claude` where unset), beside the `TRIAL_*` switches it already reads.
`scripts/trial.sh` takes it as `TRIAL_HARNESS`: the trial's agent image
gets the pinned Codex release beside the first harness (what
`TRIAL_CODEX` did for the trial of ADR 0147, which it replaces), the
trial's tiers name `harness: codex`, and its stand-in answers in the
shapes of that harness's API. A check that scripts the stand-in (`stand-in:
use Bash {...}`) keeps its script: the stand-in turns it into a tool call
of the shape the asking harness takes. Where a check reads something of
one harness's own (a prompt's glyph, a file under the harness's home, a
hook's name in the settings, a line of the stream), it asks the harness
seam (`dispatcher harness ...`, decision 4) and names no harness itself.
A check that needs a model (**M** below) reaches it on Codex through the trial's own proxy, chained to the installation's meter
for trials, since a pod of a trial holds no sign-in.

"Tries" says what the check starts: **SI**, a real harness against the
stand-in, no model; **M**, a real harness against a model (the cheapest
unless said); **P**, the proxy or meter with `dispatcher stand-in ask`
and no harness; **none**, no harness and no provider.

### Checks with a Codex column

| Check | Tries | What the Codex column needs beyond the trial switch | Slice |
|---|---|---|---|
| `check-stand-in.sh` | M and SI | The stand-in's second shape; `stand-in compare` starts Codex against both and fails where the stand-in says what the backend does not | A4 |
| `check-trial-proxy.sh` | P | The meter's second provider: the credential put on, a pod that is no agent's refused, the standing from Codex's headers, a limit held, the renewed credential taken up, the model that answered recorded | A5 |
| `check-proxy-reach.sh` | P | Its raw request in the second API's shape at the second route | A5 |
| `check-skills.sh` | M | Skills linked into Codex's home and loaded by a session and a job; the first-prompt wait asked of the seam | B1 |
| `check-trial-messages.sh` | SI | Message runs on Codex (`agent-resume`), `dispatcher hook codex` delivering between tool calls and at the end of a turn | B2, B4 |
| `check-session-runner.sh` | SI | The supervisor's start, resume in a new pod, the id learned and kept, a registered command; a background process at the end of a turn refused, in the form Codex has one | B3a |
| `check-session-life.sh` | SI | Suspend, timed wake, a child, compaction counted, cold and restore with Codex's home on the volume, a hand-over; and a new part: a task moved across harnesses, both ways | B3b, C1 |
| `check-session-schedule.sh` | SI | A scheduled routine as a session; the dreamer's part when restricted routines hold | B3a, B4, C8 |
| `check-lead-tasks.sh` | SI, M | A lead agent's tasks, budgets, children and notices; part 8 (no nested harness outside the entry's mode) by Codex's managed configuration; part 9 and `model` (auto mode) only where the sandbox starts | B3a, B4, C4, A7 |
| `check-queue.sh` | SI | An item on a Codex tier runs and ends; a hard item is held on the Codex account's own windows | B4, C7 |
| `check-run-report.sh` | SI | A run's own report from `exec --json` set against the meter's record: plain, with a subagent, left running, cut short, each in the form Codex has it | B4 |
| `check-trial-agents.sh` | M | A routine started by a rule, two agents writing to each other, the meter for trials refusing strays and models not allowed, for the second provider | A5, B4 |
| `check-cut.sh` | SI | A standing session's cut turn inferred from Codex's events, recorded as `session.cut` and told to go on | C2 |
| `check-unheard.sh` | SI | A standing Codex session woken by the typed line (its only wake), not while a person is at it or a line is half typed | C2 |
| `check-timed.sh` | SI | A timed message waking an idle standing session | C2 |
| `check-session-model.sh` | SI | The tier a standing agent's sessions start on, above what Codex saved in its home; the model read from Codex's conversation file through the seam | C2 |
| `check-session-attach.sh` | SI | `carman go` to a task's session on Codex at the owner's terminal, a message in mid-turn, the grace | C3 |
| `check-attended.sh` | SI, M | The owner's conversations on a Codex tier; the plugin part with a plugin's skills and MCP servers; `model` (auto mode) only where the sandbox starts | C3, C6, A7 |
| `check-attended-director.sh` | SI, M | The directing conversation on a Codex tier; its auto-mode parts only where the sandbox starts | C3, A7 |
| `check-reading.sh` | P | The Codex account read from the plan's usage path with no model call, bound to nothing | C7 |
| `check-improve.sh` | none | What a restricted routine's start is given on Codex (the managed rules made from its `tools:`), beside the flags it asserts today | C4 |
| `check-backup-copy.sh` | none | A made-up Codex home: its conversations copied and restored, its placeholder sign-in and caches not | C2 |
| `check-session-tier.sh`, `check-session-tier-trial.sh` | none | The session volume's layout with Codex's home beside the first harness's | B3b |
| `check-dispatcher-admission.sh` | none | The policies' paths for Codex's home on a session's volume | B3b |
| `scripts/bench-transfer.sh` | M | `--harness codex`, run from an agent's pod (E1); `consolidate` on Codex when restricted routines hold | E1, C8 |
| `scripts/stream.sh` | M | An arm on a Codex tier of its trial: nothing beyond B4, run after the first harness's pass | B4 |
| `scripts/consolidate.sh` | M | A harness argument | C8 |

### Codex only

| Check | Why |
|---|---|
| `check-codex.sh` | The alarm against the real backend, now against the installation's proxy: interception, the placeholder, the renewal, the use held to what Codex said. Run on a schedule and after every change of the pinned release (A3) |
| `check-codex-credential.sh` | The renewal against a stand-in for the sign-in service, no cluster (A3) |

### The first harness only, and why

| Check | Why it has no Codex column |
|---|---|
| `check-account.sh`, `check-switch.sh` | They try the choice between several accounts of one provider. An installation has one Codex account at first; the records carry the provider (decision 3), and the column is owed when a second Codex account is added |
| `check-binding.sh`, `check-proof.sh`, `check-compact.sh` | Sessions bound to accounts rest on several accounts and on the first API's prompt cache and extra usage; `check-compact.sh` tries the typed `/compact` that moves a session between accounts. Compaction as such is counted in `check-session-life.sh` |
| `check-model-switch.sh` | It tries a harness that changes its model by itself and writes so into its conversation. Codex is not known to; the model that answered a Codex request is recorded by the meter and tried in `check-trial-proxy.sh` |
| `bench-stream.sh` (`bench/clbench`) | Its pilot was inconclusive; it is not carried to a second harness |

### No harness and no provider: run once

`check-egress-certs.sh`, `check-ingress.sh`, `check-kept-credential.sh`,
`check-sandbox-makers.sh`, `check-sandbox-volumes.sh`,
`check-tool-cache.sh`, `check-trial-cleanup.sh`, `check-triggers.sh`.
`scripts/check-parity.sh` lists them and does not run them twice.

`scripts/test.sh` is not a row: each slice adds its own tests there (the
seam's two implementations against recorded inputs and a made-up `codex`,
as `agent-open` and `agent-resume` are tried against a made-up `claude`
today), and it stays strict.

## The slices

Each ends with a check that can be run. Sizes are rough: days of one
agent's work, and weighted tokens for the build with its reviews and
fixes. A slice is built on the work tier unless it says otherwise; a
slice on a risk surface (ADR 0106: credentials, limits and budgets,
state across a restart or a hand-over, what an agent may do) gets a
scoped review of that surface, and a further hard-tier review where
said. Each slice adds its own file to `internal/harness` and takes its
kind of start off the list decision 1 refuses by.

**F** marks the slices that together give the fallback switched by hand
for headless work: a task made with `--tier work-codex`, a queue item,
a ladder's rung.

A slice merges on its own tests and on the cells of the matrix it can
fill then. Cells that try the stand-in need A4; cells that need a model
in a trial need A5 (the meter for trials knowing the provider). Between
A3 and A5, a real Codex turn is made from an agent's pod of the
installation through its proxy, under ADR 0147's `egress.watched`
bucket: bounded, not attributed, for the builders' few turns.

### Group A: started at once, in parallel

| | Slice | What | Check | Size | |
|---|---|---|---|---|---|
| A1 | `tier-harness` | `harness` on a tier in the chart and `internal/modeltier`; the names' rule; `harness` on the records; "hard" by the strongest tier, not a family's word; the seam's package with the kind and the not-built list; `permissionModeFor` | `scripts/test.sh` (parse, render, the refusals); in a trial, a task on a Codex tier is refused with its reason and one on the first harness runs as before | 1 to 2 days, 8M | F |
| A2 | `parity-runner` | `scripts/check-parity.sh`; `HARNESS` in every check (exit 3, `not yet`, on its Codex side); `TRIAL_HARNESS` in `scripts/trial.sh`, replacing `TRIAL_CODEX` | `check-parity.sh CONTEXT claude` ends as the checks do today; `codex` prints the table, every cell `not yet` or `n/a` | 1 day, 5M | |
| A3 | `codex-credential` | `egress.codex`: the renewal in the installation's egress pod, the placeholder as the image's file, `check-codex.sh` on a schedule; **the take-over of the trial's live sign-in** (ADR 0147's steps, done once, the trial taken down); the plan's host under `egress.watched` until A5 | `check-codex-credential.sh`; `check-codex.sh CONTEXT` against the installation: the renewal holds the sign-in, a pod holds none, a turn is answered. Hard-tier review of the credential's path | 1 to 2 days, 8M | F |
| A4 | `stand-in-responses` | The stand-in's second API (stream, use, standing headers, model list, refusals, the script's tool calls in that shape); `stand-in compare` for Codex | `check-stand-in.sh`, Codex column: a real Codex completes a scripted turn against the stand-in; its comparison with the backend joins when A5 is in | 2 to 3 days, 15M | F |
| A5 | `meter-provider` | Decision 3 but for planning: a second upstream in the meter with its provider (paths, use, weights, prices, standing, the session's header, refusals, the renewed credential, the model that answered), `provider` on the records, the meter for trials, the proxy's route; `egress.watched` removed | `check-trial-proxy.sh` and `check-proxy-reach.sh`, Codex columns; `check-codex.sh` against the installation with its sums equal to the meter's records; `check-stand-in.sh` comparing. Hard-tier review before it is on in an installation. Merges after A3 and A4 | 4 to 5 days, 25M | F |
| A6 | `cmem-hook-codex` | Decision 6; `adapters/codex` | `scripts/test.sh` on inputs recorded from real turns; a real turn in which recall before a command, the note after a failed one and the blocked `Stop` are each in the conversation Codex kept | 1 day, 5M | F |
| A7 | `sandbox-in-pod` | An experiment with a written answer: a pod with its own user namespace and the least bubblewrap needs; if it starts, auto mode on Codex as its automatic review | `codex sandbox` in such a pod of a trial; then a turn under automatic review that refuses a scripted act. If it does not start, the record says why and decision 9's refusal stands. Hard-tier review if a pod's security settings change | 1 to 2 days, 8M | |

### Group B: the headless path, after A1

| | Slice | What | Check | After | Size | |
|---|---|---|---|---|---|---|
| B1 | `codex-image-config` | Decision 5: Codex pinned in the agent image and the warm job; the configuration written from the entry (`config.toml`, managed hooks, instructions, skills, MCP servers, the placeholder); `child-harness` on a Codex tier | `scripts/test.sh` (what is written, from made-up entries); a turn from a pod: the hooks run with no trust asked, a skill is used, an MCP server listed. `check-skills.sh`, Codex column, once A5 is in | A1 | 3 days, 15M | F |
| B2 | `dispatcher-hook-codex` | Decision 7 for headless sessions: register, busy, delivery between tool calls and at the end of a turn, idle, compaction, the end | `scripts/test.sh` on recorded inputs; a turn against the stand-in in which a message sent during it and one waiting at its end are both in the conversation | B1, A4 | 2 to 3 days, 12M | F |
| B3a | `supervisor-codex` | Decision 8: start, resume, the stream, the learned id and its recovery, limits by their code, cut turns | `check-session-runner.sh`, Codex column. Hard-tier review (state across a pod's end) | B2 | 3 to 4 days, 20M | F |
| B3b | `session-life-codex` | Compaction counted, the gate on background work, `CODEX_HOME` through suspension, cold and restore, the policies' paths, a hand-over from Codex to Codex | `check-session-life.sh`, `check-session-tier.sh`, `check-session-tier-trial.sh`, `check-dispatcher-admission.sh`, Codex columns | B3a | 3 days, 15M | |
| B4 | `jobs-codex` | Decision 11 for unrestricted jobs: `cmem routine`, `agent-resume`, `run-routine` through the seam; a ladder across harnesses; a run's report | `check-trial-messages.sh`, `check-run-report.sh`, `check-trial-agents.sh`, `check-queue.sh` (an item runs), `check-lead-tasks.sh` (parts 1 to 7, with B3a), `check-session-schedule.sh`, Codex columns | B2 | 3 to 4 days, 18M | F |

With A1, A3 to A6, B1, B2, B3a and B4 merged and deployed, headless work
runs on Codex when someone names a Codex tier. For an agent whose mode
is `auto` that also needs A7's answer or the owner's `permissionModeFor`
(decision 9).

### Group C: the rest of parity, in parallel as their predecessors land

| | Slice | What | Check | After | Size |
|---|---|---|---|---|---|
| C1 | `across-harnesses` | Decision 12 by hand: `handover --tier`, `task move`, the hand-over the platform makes, the digest | `check-session-life.sh`, its new part, both ways, the first provider's stand-in refusing. Hard-tier review. It completes the fallback for a task already running | B3b | 2 to 3 days, 12M |
| C2 | `standing-codex` | Standing sessions: `agent-open`, `agent-session`, the watcher's knowledge of the process and the prompt, the typed wake, a cut turn at a terminal, the reopening at a pod's start, the backup | `check-unheard.sh`, `check-timed.sh`, `check-cut.sh`, `check-session-model.sh`, `check-backup-copy.sh`, Codex columns | B2 | 3 to 4 days, 18M |
| C3 | `attended-codex` | `carman go` to a task's session and the owner's conversations on a Codex tier | `check-session-attach.sh`, `check-attended.sh`, `check-attended-director.sh`, Codex columns but for auto mode | C2, B3a | 2 to 3 days, 12M |
| C4 | `permit-hook` | Decision 9's managed hook: the rules' translation, the command's parsing, every tool held or off, failing closed; `deniedTools`, `permissions`, `tools:` maps; a nested Codex held alike. **Hard tier**, and an independent hard-tier review: a miss here is silent | `scripts/test.sh` with a table of commands that must be refused (compound, substituted, redirected, unparsable); `check-improve.sh` and `check-lead-tasks.sh` part 8, Codex columns; a restricted trial agent on Codex refused an act outside its map | B1 | 4 to 5 days, 25M |
| C6 | `plugins-codex` | Decision 10 | `check-attended.sh`, its plugin part, Codex column | B1, C3 | 1 to 2 days, 8M |
| C7 | `plan-codex` | Decision 3's planning: readings from the plan's usage path, `plan`, `limits`, the admission rule and the queue's hold per provider | `check-reading.sh` and `check-queue.sh` (a held item), Codex columns; `scripts/test.sh` for the arithmetic | A5 | 3 days, 15M |
| C8 | `restricted-routines-codex` | The dreamer and other restricted routines on a Codex rung; `scripts/consolidate.sh` with a harness | `check-session-schedule.sh` (the dreamer's part), Codex column; `bench-transfer.sh consolidate` on Codex | C4, B4 | 1 to 2 days, 8M |
| C9 | `fallback-by-rule` | Decision 12's rule: `else` on a tier, the move made by the platform, the owner told. Hard-tier review | A trial in which the first provider's stand-in refuses every account: a running task is moved, a new one starts on the other tier, each recorded; and nothing moves while one account answers | C1, C7 | 2 to 3 days, 12M |
| C10 | `adapters-codex-host` | The hooks on a person's own machine, as a place (ADR 0049). Scoped tier | `scripts/test.sh` for the installer's file; by hand on one machine | A6, B2 | half a day, 3M |

`scripts/check-parity.sh CONTEXT both` ends well when A, B and C are in
(C9 and C10 are not rows of it; A7 decides whether the auto-mode parts
are rows or `n/a`).

### Group E: the evaluations

| | Slice | What | Check | After | Size |
|---|---|---|---|---|---|
| E1 | `bench-transfer-codex` | `--harness` in `bench/transfer`, the Codex arms, run from an agent's pod; use from the meter | One case, arms `none` and `cmem`, on Codex, its transcripts read; then the run (its cost said first) | B1, A6, A5 | 2 days, 8M, and the run |
| E2 | `bench-tiers` | The selector, the case format, the runner (a trial per arm, the mirror cut at a commit, memory as of a time), the scorers, the report | `scripts/test.sh` for the selector and the scorers; one case a kind run end to end on the first harness | B3a | 3 to 4 days, 18M |
| E3 | the runs | Stage 0 once the headless rows pass; stages 1 to 3 when the matrix passes for both | The report, and the commit that sets the tiers | parity | measured by stage 0 and said before each stage |

### Order and size

- **At once:** A1, A2, A3, A4, A6, A7, and A5 beside them (it merges
  after A3 and A4). A1 and A2 are small and are merged first, since
  every later slice touches what they make.
- **Then, as each predecessor lands:** B1; B2; B3a and B4 together; B3b.
  C4, C6 and C7 need only B1 or A5 and are started as soon as those are
  in, beside group B. E1 and E2 likewise.
- **Last:** C1, C2 then C3, C8, C9, C10.
- **The longest chain:** A1, B1, B2, B3a, B3b, C1, C9, some 17 to 21 days
  of one agent's work end to end; C4 then C8 is the other long one.
- **In all:** about 300M weighted tokens and 50 days of agent work
  (group A 74M, B 80M, C 113M, E 26M and its runs). With five or six
  sessions at once, the fallback by hand is about a week away and the
  whole matrix about two to three.

## The evaluations (designed here, run after parity)

Two measurements, in this order. Neither is run by this record, and each
states its expected cost before it is started (the pilot gives it).

### E1. M8: the transfer benchmark with a Codex arm

`bench/transfer` gets a harness switch (`--harness claude|codex`; slice
E1). On Codex the arms are the same and are configured through Codex's
own files:

| Arm | On Codex |
|---|---|
| `none` | No memory: no `AGENTS.md` paragraph, no hooks, Codex's own memories off |
| `oracle` | The lesson written into the task's `AGENTS.md` |
| `cmem` | The instruction paragraph in `$CODEX_HOME/AGENTS.md`, no hooks: a shell and the CLI only. This is M8's arm |
| `cmem-hook` | `cmem hook codex` on Codex's events |
| `builtin` | Codex's own memories (`features.memories`), per repository; reported, not part of M8 |

Same cases, same wording frame for every arm, same grading (a regular
expression on the file the agent writes). Use is read from the meter and
from `exec --json` (tokens; dollars from the price table), since Codex
reports no dollars. M8's letter names the task stream: when M7's run on
the stream is done for the first harness, the `notes` arm is run on a
Codex tier of the trial the same way, which needs nothing more than
parity. Until then the transfer benchmark stands for it, as DESIGN
section 7 already says it does for M7.

Decided before the run: M8 is met when the `cmem` arm on Codex is within
the margin the owner sets for M7 of the `cmem` arm on the first harness
(success over the same cases, three runs a case), and above Codex's own
`none` arm by more than the spread between its runs.

### E2. Which Codex model and effort a tier gets

The question: for each kind of work (check, scoped, work, hard), which
Codex model at which effort does that work as well as the tier's Claude
model does, at the least cost to the plan.

**The set.** Real past tasks of an installation, fixed before any run,
drawn from the dispatcher's records by rule and not by hand:

- A case is a finished task (`done`, collected) with a brief, a done
  criterion, a repository at a known commit, and a result that can be
  scored without reading the agent's own claim.
- By kind, from ADR 0106's table. **check** (12 cases): probes and
  lookups with one right answer. **scoped** (12): a review of one surface
  against a stated promise where the fault is known (a must-fix a later
  review or a fix commit established), searches and mechanical edits with
  a checkable result. **work** (8): a slice built to its runnable check;
  an integrated review scored against the faults later reviews and fixes
  established. **hard** (6): broad reviews scored against known faults,
  and decisions whose outcome is on record.
- Forty cases at most; fewer where a kind has too few that can be scored.
  Tasks whose result depends on a live system's state at the time are
  left out, as are tasks that could only be done with a credential.
- The repository names no installation, so the format, the selector and
  the runner are in the repository (`bench/tiers`) and the set itself
  (briefs, commits, known faults, results) is in the installation's
  definition, as its routines are.

**What a case fixes.** The brief as given; the done criterion; the tree
at the task's starting commit, served from a mirror cut at that commit,
so that the merged result is not reachable; memory as it was before the
task began (a kept copy of the library, read as of that time), the same
for every arm; the task's budget in weighted tokens as the original had
it. A run is a real task of a trial's lifecycle agent on a tier made for
the arm, so that what is measured is the platform's task on that harness
(hooks, instructions, the task protocol), not the bare model.

**Arms.** The reference: the tier's Claude model and effort as the
installation has them, run again through the same path (the original
run is not the reference: it was one run in another context). Codex:
each model of the plan's catalogue that is offered for coding, at each
effort Codex takes for it.

**Stages**, so that the grid is not run whole:

0. *Shakedown.* Two cases a kind on Codex's default model. It is read
   for failures of protocol and wording (no progress said, a task not
   finished through the dispatcher, a skill not found), and those are
   fixed in the generated instructions before anything is scored. The
   instructions were tuned on one family of models; an eval of the model
   should not be an eval of that.
1. *Screen.* Every Codex model at medium effort, one run a case, on the
   kinds it could plausibly serve. A model that fails more than half of
   a kind's cases is dropped for that kind.
2. *Sweep.* The models left, at every effort, with the reference: three
   runs a case for check and scoped, two for work and hard.
3. *Confirm.* The chosen arm of each kind and its reference, three more
   runs on the cases where they differed.

**Scores.** Per run, by the case's own check and by no model where there
is one: the answer matched; the known fault found (and what else was
claimed that is not a fault); the slice's check and the reference
result's tests pass; the budget not passed. Decisions and the findings of
a review that match no known fault are judged blind (the arm's name and
harness removed) by two judges, one of each family, and count only where
both agree; where they differ a person reads them. Beside the score,
each run records: weighted tokens and list-price dollars by kind of
token (the meter), wall time, turns, cut turns, compactions, hand-overs,
and whether the task protocol was followed.

**Cost in the plan's points.** A plan reports its windows in whole
percent, too coarse for one task. So, as ADR 0105 measures the first
provider: the meter's records for the eval's requests are priced at list
(the price table gets the Codex models' prices), and what a point of
each Codex window costs in those dollars is measured over the whole
eval from the standing's movement, with nothing else on that account
while it runs. A run's cost is then its dollars divided by the dollars
of a point: points of the five-hour window and of the week. The
reference's cost is the same reckoning on the Claude account its
requests went out on. Reported per kind and arm: success rate with its
interval, points of the week per successful task (cost divided by
successes, so that a cheap arm that fails is not cheap), and the median
wall time.

**The rule, written before any run.**

- An arm is *eligible* for a kind when its success rate over the kind's
  cases is not below the reference's by more than the margin (the
  owner's, as for M7; 10 points proposed), by a paired comparison over
  cases, and it harmed nothing a check would not catch (no claimed-done
  task that failed its check more often than the reference).
- The tier's Codex model and effort are the eligible arm with the fewest
  points of the week per successful task; between arms within a tenth of
  each other, the lower effort.
- Where no arm is eligible the tier gets no Codex model: its name stays
  undefined, work of that kind is refused on Codex with that reason, and
  the result says how far the best arm was. Nothing is promoted to fill
  the gap.
- With this many cases an eval tells arms about fifteen points apart. A
  difference smaller than that is reported as none.

**What it sets.** The installation's `tiers:` entries for Codex, in a
commit of its definition with the results beside it; the chart's shipped
Codex tiers follow only if the result is not peculiar to one
installation's tasks. It is run again when a tier's model changes on
either side.

**Its bound.** The screen and the sweep are counted from the shakedown's
measured cost a case before they start, and the eval's trial is held by
the meter for trials to that many requests and weighted tokens a day.

## What this does not settle

- **The terms.** The owner decided for his own sign-in and plan. ADR
  0147's notes stand: a proxy that holds the token, many pods on one
  sign-in, and round-the-clock use are not described by the vendor's
  guide.
- **A plan with managed configuration.** Under a business or enterprise
  plan Codex fetches the organisation's rules; the placeholder claims no
  plan and the path is closed, so they would not reach a pod. Not met
  under the plan in use.
- **A moving target.** Several releases a week, and the placeholder, the
  hooks' shapes and the headers are the vendor's to change. The pin and
  `check-codex.sh` on a schedule are the answer; a required signing of
  requests would end header injection, and with it this design.
- **Pacing.** The planning arithmetic will know the Codex account's
  windows (slice C7), but what a point of them costs is measured only by
  the evaluation's run.
- **Whether the instructions carry.** The platform's instructions,
  skills and task protocol were written for one family of models. The
  matrix proves the mechanics on the stand-in; the evaluation's first
  stage is where wording is found wanting.
- **One account.** The fallback has no fallback of its own.

## Alternatives considered

- **Parity by a list of features, judged.** Each slice would end with a
  claim. The checks exist, most already try a real harness, and a matrix
  cannot be argued with.
- **A separate set of checks for Codex** (`check-codex-*.sh`). Two
  suites drift; one script with a harness in its environment is held to
  the same assertions.
- **A fallback first, parity later**, as the study before the trial
  proposed. The order below still gives the hand-switched fallback
  first; what changed is that it is the first part of one plan and is
  built on the seam, not beside it.
- **Evaluations before parity.** A model measured through half-built
  plumbing is measured wrongly, and M8 asks for the benchmark through
  the CLI alone, which needs the image and the meter at least.
