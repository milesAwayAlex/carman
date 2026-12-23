# 0148: Two harnesses at parity: the harness is a property of a tier, and equal is a matrix of checks

Status: Proposed (2026-12-14). A design and a plan of slices; it builds
nothing. Builds on ADR 0147 (Codex tried in a trial). Adds to ADR 0106
(tiers), ADR 0029 (the ladder), ADRs 0031 and 0035 (the proxy's
credentials and their renewals), ADRs 0050, 0064 and 0105 (the meter, its
limits and its unit), ADR 0055 (accounts), ADRs 0045, 0053, 0075 and 0080
(messages and standing sessions), ADRs 0099, 0103, 0104 and 0118
(sessions of tasks, routines as sessions, going into one, the owner's
conversations), ADRs 0061, 0084, 0117 and 0126 (what an agent may do),
ADR 0089 (skills) and ADR 0068 (the stand-in). It supersedes none of
them: each keeps its decision for the first harness. Added to by ADR
0182 (Codex's subagents of the second form).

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
  `Setup`, `Turn`; `Interactive`: `Open`, `Clients`, `Alive`, `Close`,
  `Own`) with one implementation, and assumes the first harness around it: the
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
- Forty-one `scripts/check-*.sh` try the platform; twenty-six of them
  take an agent's image with a real harness in it, and none takes a
  harness as an argument (`check-codex.sh` tries Codex by a script and
  values of its own).

So "the same task on either harness" is not one change. It is a seam
through each of those places and a way to know when the seam is whole.

## Decision

### 1. The harness is a property of a tier

`tiers.NAME` takes a third key, `harness`: `claude` (where unset) or
`codex`. Nothing else names a harness: no flag, no key on an agent's
entry, no variable a session may set (decision 9's release is keyed by
a tier). Every place that takes a tier's
name therefore takes Codex with no new surface: an agent's `model`, a
job's `models` (each rung of its ladder), the dreamer's `models` and
`modelsFor`, the queue's `model` and `strongest`, `dispatcher task
create --tier`, `dispatcher priority add --tier`, `carman go --new
--model`, and the models a trial may ask for. Two places that take only
a model's name today learn a tier's: `child-harness` (slice B1) and
`agent-open --model` (slice C2). `usage.model` stays a model of the
first provider: a Codex account is read from the plan's usage path,
with no model (decision 3).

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
  a run (`run.usage`), a task, an item and a session's profile. The
  profile's present `Harness` is the harness's version, and is read in
  several places as "this session has started": it stays that, and the
  kind is a new field (`harness_name`). A tier redefined later changes
  no work already made, as ADR 0106 has it.
- A session of a task has one harness from its first start to its end;
  its profile is fixed then (ADR 0099). It changes harness only by a
  hand-over or a move (decision 12). A job's ladder may cross harnesses
  freely: each attempt is a process of its own.
- "Hard" stops being a model's family name in the code: an item is hard
  when it is marked so or its model is the one the tier `queue.strongest`
  names, compared as `modeltier.SameModel` compares. `hardChildren` and
  `addsHardItems` bound that tier only; a Codex tier is held by its
  account's windows (decision 3). This is a change: the family's word
  also caught a hard item under an installation whose `strongest` named
  a model no longer served, and such an installation is now told at
  render that its `strongest` is no tier and no tier's model.
- While the slices are being built, a start on a Codex tier of a kind not
  yet built is refused at its making, with the reason (`harness codex:
  sessions of tasks, and queue items' tasks, are not built yet`), from one list in the seam that
  each slice shortens (the list is with the slices). Nothing falls back
  to the first harness silently.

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
- The account's name in the records is a label the installation's values
  give. It is never read from the sign-in.
- What a pod could learn by asking is closed in slice A3, which first
  looks at what the open paths answer under the real sign-in (ADR 0147
  did not look). The plan's standing is answered to the meter's own
  calls and to the reading job's pod, and to no other. The account's
  settings, which Codex asks for before a turn, pass to a pod only if
  they name no person, workspace or plan; otherwise the meter answers
  them itself with the least Codex takes. The header that says the
  plan's kind is taken off an answer before a pod gets it, if Codex
  runs without it. Until A3 has tried this it is among what this record
  does not settle.
  A3 looked (2026-12-14, through the trial's proxy, with the sign-in of
  ADR 0147): the plan's usage path answers the person's address of mail,
  their user id, the account's id and the plan's kind beside the windows;
  the account's settings answer the user's id (which carries the
  account's) beside preferences of the plan's own cloud features, none set;
  the model list names no account (its `available_in_plans` is the
  catalogue's). So in A3 the settings are answered by the proxy itself
  with `{}`, which Codex 0.177.4 takes and goes on to the model with (as
  it does with a refusal), the usage path is refused to every pod (the
  reading job's and the meter's own calls come with C6 and A5), the header
  that says the plan's kind (`x-codex-plan-type`) is taken off every
  answer, the passed paths pass by their one method and at a segment's
  end, and `codex-check` in an agent's pod is the scheduled alarm that
  each of these still holds (`egress.watched`'s `answered` and `strip`;
  since A5, the meter's own answers and stripping).
  Left to A5, whose meter answers the plan's host itself: the plan's
  standing (its windows' percent and resets) reaches a pod on every model
  answer's headers, the plan's kind is in the body of the plan's own 429
  (`error.plan_type`), and the other headers of a model answer were not
  inventoried. A5 settled them: the standing headers pass to the pod, as
  the first provider's do (they name no person, and Codex warns of its
  limits by them) and are the meter's readings; `plan_type` is taken out
  of the 429's body; of the other headers, the plan's kind, credits and
  offers (`x-codex-plan-type`, `x-codex-credits-*`, `x-codex-promo*`,
  `x-codex-plan-*`), the account's (`x-openai-*`, `openai-organization`,
  `openai-project`) and `set-cookie` are taken off every answer.
- The take-over is ADR 0147's four steps with one change, after A3's
  hard-tier review: the trial is not taken down at once but disarmed (its
  renewal's kept file moved aside, which it cannot renew without and does
  not take its seed again), and taken down only once the installation's
  renewal holds the sign-in and has renewed it once
  (`scripts/check-codex.sh CONTEXT renew`), so that a failed pipe loses
  nothing and two refreshers are never both armed. The renewal takes a
  sign-in from its secret only when it is newer than the one it keeps, and
  renews two days before the token runs out.
  The review also found what ADR 0147 called a convention: every agent's
  account may read secrets, exec into pods and read volumes in the
  sandbox namespace, so a trial that holds a real credential holds it
  where any agent session could copy it. That is a limit of trials with
  real credentials, not of the installation, where no agent's account may
  do any of it; a sign-in that has stood in a trial may be rotated by a
  new one made straight into the installation's secret.
- Added 2026-12-15: **a renewal that fails is told to the owner** before
  the token runs out, through what the platform has for notices (ADRs 0043
  and 0096), not a new way: the renewal's container (Codex's alone, where
  the dispatcher is on) has the dispatcher's address and the agent role's
  shared token (amended by ADR 0153: the proxy's pod's
  token for its renewals instead, from which alone the dispatcher takes
  `renewal.failed`), the one dispatched jobs and the dreamer carry to record
  their use; the proxy's pod may reach the dispatcher. That token adds
  events of any type the dispatcher does not keep to itself, and reaches
  the agent role's other routes, most of which act only for a pod's own
  token: a container that holds the sign-in now holds it too, which a
  review of either should know. The pod's own identity, which the meter's
  container has, was not taken: to the dispatcher it is the meter, whose
  role moves sessions among accounts. `codex-credential` keeps a row of
  failures in its state (since when, each kind, those told), ended by a
  renewal that gets through or a new sign-in, and records `renewal.failed`
  for each kind once: a refusal of the sign-in itself (`ended`: a 401 with
  a code, or a 400 with `invalid_grant` or `refresh_token_*`) at once, as
  gone for good and needing a person's new sign-in; a 401 that says no
  more (`denied`) at once, as most likely that, an edge or a proxy between
  answering so too, with the ask to try once more; a refusal of the
  renewal that is not of the token (`refused`, another 4xx), a service
  that did not answer (`unanswered`) and one not reached (`unreachable`)
  once that kind has kept on six hours in the row or half the margin is
  all that is left, so a busy service is not told. The event carries the
  kind, the service's status and its code where that is lowercase words,
  as OAuth's are, since when, and when the token runs out; nothing of the
  token or account. Its ID is the row's and the kind's, so a kind sent
  twice is one event; a dispatcher that does not take it is asked again
  after the renewal's wait, and that it was not is said in the renewal's
  log (`renew-credential` now logs the lines a command marks `log: `
  beside a value, and no other of its words while it works) and by
  `codex-credential status`. The dispatcher's notices compose it (the time
  left from the telling, the command for the renewal's standing, and for
  `ended` how to sign in again). Before, as for every renewal of ADR 0035,
  a failure was a line of the container's log. The event is the renewal's
  word: any holder of the agent role could record one, as it could call
  `notify-owner`. `check-codex-credential.sh`'s part `refusal` tries it
  against the stand-ins.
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
harness. For Codex, as far as ADR 0147 measured it and otherwise as Codex's
source has it (the table after decision 14 says which is which):

- **Host and paths.** `chatgpt.com`. Counted: `POST
  /backend-api/codex/responses`. Open to a pod: the model list, and the
  account's settings as decision 2 bounds them. The plan's standing
  (`/backend-api/wham/usage`): to the reading job's pod and the meter's
  own calls. Everything else is refused, so that the credential serves
  nothing else there, with paths made plain before they are matched;
  `egress.watched` of ADR 0147 goes when this is built.
- **WebSocket.** An upgrade at the counted path is refused, uncounted,
  and Codex asks over HTTP. Codex is told not to try where a setting of
  its own does that under a plan's sign-in (to try in slice A5; it was
  tried against a stand-in only), since each session otherwise spends
  some seven seconds asking. Reading frames inside a WebSocket is not
  built: it buys nothing HTTP does not give.
  A5 read Codex 0.177.4's source for it: there is no such setting on the
  plan's built-in provider (its `supports_websockets` is fixed, the
  features that once switched it are removed, and a provider of one's own
  loses the plan's backend), but a refusal with 426 makes Codex use HTTP
  at once and for the rest of its session (a 403 it asks again, five
  times). So the upgrade is refused with 426, by the proxy and by the meter.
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
  header, as the first harness's header is read today; a pod that names
  another pod's session is refused, as it is there. (A5: the header is
  `session-id`; for a session Codex makes of its own, a review or a
  compaction's helper, its value is a key made of its parent's. The meter
  keeps each session to the agent that named it first, a day after it was
  last named, since a session of a task resumes in a new pod of the same
  agent.) The model that
  answered a request is recorded from the answer, which is how a run or
  a session on Codex is known to have been served by another model than
  the one asked for (ADR 0090's `switched`).
- **Refusals.** A pod that is no agent's, a budget spent and a model not
  allowed are refused in the shape Codex shows its user as final and
  does not retry; a refusal of the plan's own (`usage_limit_reached`)
  passes as it is and is recorded as a reading (ADR 0052).
  As A5 read the source: a 403 whose `error.code` is
  `inference_hook_denied`, which Codex shows with the meter's message and
  does not ask again (a 402, another 403 and a 5xx it asks again, a 401
  sends it to renew the sign-in it does not hold, and a 400 it shows as
  the body's raw text). The plan's own refusal passes without
  `error.plan_type` (Codex reads it as optional), the plan's kind being
  among what a pod is not to learn.
- **Planning.** `dispatcher plan`, `limits`, the queue's admission and
  the admission rule reckon per provider: an item or a task on a Codex
  tier is held on the Codex account's windows and not on the first
  provider's, and the reverse. That is what lets the queue go on with
  Codex work while the first provider's week is spent. Until slice C6
  builds this, what plans for the first provider reads none of the second
  provider's readings and use (A5), so that a Codex week spent holds
  nothing of the first's.
  Slice C6 built it (2026-12-15). What it settled on the way, each
  reversible:
  - **The reading of the plan's usage path** is the meter's record, not
    the job's: the job (`USAGE_CODEX`, given where `egress.codex` is on)
    asks the path through the proxy each run with no harness and no model
    (`dispatcher reading --codex`), and the meter, which answers it to that
    job's pods alone, records the windows as `usage.observed` with the
    provider and the account's label, of no model. So the reading needs no
    token of the dispatcher's and names the account the job does not know.
    `limit_reached` is a refusal of the plan's until the fullest window's
    reset (of windows equally full, the later; a reset said only in
    seconds from now taken so), with no HTTP status, so that it is not taken for an answer past
    a limit. The meter is given the reading agent (`METER_READING_AGENT`)
    wherever the usage reading and Codex are both on; before, only with
    several accounts of the first provider, so that the path was refused
    to every pod of an installation with one.
  - **Whose windows hold work**: its first attempt's tier's harness's. An
    item's tier; a task's payload's `TASK_TIER`, none for its `TASK_MODEL`,
    else a routine's own ladder's tier, else its class's ladder as written
    (`CMEM_ROUTINE_LADDER`), else its entry's tier (`AGENT_TIER`). A model
    named with no tier is the first provider's, as decision 1 runs it.
  - **The same rules on the other provider's readings**: the week against
    its line, the five-hour window at the plan's ceiling, a refusal; the
    admission rule's threshold or curve. Codex's refusals are its plan's,
    of every model: the latest reading of the account, of any model or
    none, says whether work on Codex waits, since the plan's windows are
    all that the headers and the usage path name.
  - **One account**: the second provider's account is that of its latest
    reading (its label may change; a label it had before is not read),
    named `codex` where the installation gives none, and is always the one
    held: nothing is chosen, switched or lost by being elsewhere.
    `dispatcher plan` says it after the first provider's (its standing,
    room, the days ahead, what its resets leave), the priorities' shares
    divide its room too, and `budget.plan` stays the first provider's
    advice. `dispatcher limits` prices a point of its windows on its own
    readings and use (`limits.rate` and `limits.reset` with `provider`);
    the strongest model's pace is the first provider's.
  - **Not per provider**, as they choose among the first provider's
    accounts or are not planning: the bindings and the account rules,
    `usage.room` and what reads it (the improvement loop's room), the
    standing `dispatch status` prints.
  - **Known limits** (the scoped review's): a message that goes on with a
    conversation kept on the other harness (`cmem turn` keeps a kept
    thread's harness where the message names no tier) is held on the
    windows of its entry's tier, not its conversation's; a refusal of one
    Codex model (a model with a limit of its own) holds every Codex tier
    until its reset or the next answer that is not refused; and a refusal
    is judged from the last 200 readings of Codex's among up to 1,600 of
    the log's, so that one with no later reading can fall out of sight
    before its reset (the reading job reads the plan each hour). The
    second provider's readings are read at most every ten seconds for the
    queue's hold and the admission rule.
  - **The stand-in** keeps the second API's standing apart once one is
    set for it (`"provider": "codex"` at `/stand-in/standing`), so that a
    trial can hold each provider's work alone; until then it answers with
    the first's, as before.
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
and it does not reach the conversation file, the hooks or the terminal,
each of which would need a translation of its own anyway. *Codex driven
through its app server's protocol* (`turn/start`, `turn/steer`, a queue),
with a supervisor of the platform's for every kind of session: the
sturdier way to wake and steer, and it rests on methods marked
experimental and gives the owner no terminal; the seam does not rule it
out later. *Each vendor's SDK*: a second supervisor.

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
  | Instructions | No file is written for either harness: a routine's prompt, and memory's text by the hook at the start. What the first harness is told by a flag Codex lacks (a restricted run's limits) the managed hook tells the session at its start (slice C4, which found no file to need); a repository's `CLAUDE.md` is read through Codex's fallback file names, and a home's own instruction file is given beside |
  | Skills (ADR 0089) | The same tree linked into `$CODEX_HOME/skills`, a user's own by that name staying; each listed with its description (`omit_skill_descriptions = false` in the managed settings: the release leaves them out by default) |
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
the index at `SessionStart` (whole, if Codex's own cut of long context
can be turned off for a hook; in parts as today if not); recall at
`UserPromptSubmit` and before a command (`PreToolUse`, the tool Codex
names `Bash`); after a command that failed, told from `PostToolUse`'s
`tool_response`, since Codex has no event for a failure; and the prompt
at the end of a turn as `{"decision": "block","reason":TEXT}`, which by
Codex's source becomes a new prompt, guarded by `stop_hook_active`.
`adapters/codex` says how a person installs it on their own machine. To
try in its slice, because the trial's hooks printed nothing after
`SessionStart`: that Codex takes `additionalContext` on the three later
events, that a blocked `Stop` goes on with the reason as a prompt, and
what that does to a headless turn.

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
| Waking an idle session | No hook can. Headless: the supervisor starts a turn, as today. At a terminal: the watcher types the line (`agent-wake`, ADR 0075), which becomes the only wake there and not the fallback; since ADR 0181 the line is queued in Codex first, a person at the window or not |
| A model changed | Not from the conversation: the meter's record (decision 3) |
| A wake the session armed itself | The tools' names and the prompts' marks are the first harness's; for Codex the seam says which exist, and none is assumed |

Of this table the trial showed that the six events are called with
these fields and that `SessionStart`'s context is taken. Delivery at
`PostToolUse`, the blocked `Stop`, `PostCompact` and the report of a
failed request are from Codex's source and are tried first in slice B2
(C2 for a terminal). The hook knows the dispatcher's session from the
environment its start gives it, not from Codex's id; decision 8 adds
the learned id to the record.

Slice B2 built the headless rows (register, busy, the two deliveries,
idle, the end; busy at `PostToolUse` once, at the first tool call after
a `Stop` that said idle, which another hook's blocked `Stop` made go on;
a turn that goes on so with no tool call stays idle until its next
`Stop`, which B3a's waking of idle sessions is to know) and tried them on Codex 0.177.4 against the stand-in
(`check-trial-messages.sh`, Codex column): a message handed at
`PostToolUse` is in the conversation as a developer message, and one
handed by a blocked `Stop` as a user message of the same turn (Codex
escapes its markup there: the model reads `&lt;message ...&gt;`); `Stop`
is called again after it with `stop_hook_active`; `SessionEnd` runs at
the end of `codex exec`. What it settled on the way:

- **The session's name.** The start names it in
  `DISPATCHER_HOOK_SESSION` (beside `DISPATCHER_SESSION`, which its
  commands read). Codex hands a hook its own environment whole, and the
  image's managed settings keep that name out of the commands Codex runs
  (`shell_environment_policy`); a Codex started by one of them, which has
  its parent's `CODEX_THREAD_ID` and not its own, is registered under its
  own id. So a nested Codex's hook never takes its parent's messages, as a
  nested first harness's never did. A start that names none is a session under
  Codex's own id, as the first harness's own id is, and its commands find
  it in `CODEX_THREAD_ID`. Reversible: the variable is the hook's and the
  starts' (B3a, B4) alone. Those starts give it to Codex's process only,
  never to the pod or a shell: a Codex started by hand where it is set
  would take that session's messages. Only the hook is a nested Codex's
  own: its commands inherit the parent's `DISPATCHER_SESSION` and act as
  the parent (`dispatcher inbox --read` marks the parent's messages),
  where a nested first harness's hook gives its commands its own id
  (`CLAUDE_ENV_FILE`, which Codex has no counterpart of); the learned id
  (B3a) is where that can be told apart, its commands then naming
  themselves by `CODEX_THREAD_ID`. A nested Codex does not claim its parent's task.
- **A subagent** (Codex's own agents share the session's id and come to
  `UserPromptSubmit` and `PostToolUse` with an `agent_id`) is handed
  nothing and makes the session neither busy nor idle: its conversation
  is not the session's.
- **Long messages.** What the hook adds at `SessionStart`,
  `UserPromptSubmit` and `PostToolUse` is not cut
  (`additionalContextLimit: 0`). A blocked `Stop`'s reason has no such
  setting: past about 2,500 tokens Codex gives the model its head and tail
  and the path of a file with the whole, under the pod's temporary
  directory; such a reason ends saying that `dispatcher message ID --body`
  gives each message whole.
- **Time.** The whole hook is held under the time Codex gives it (4 of the
  image's 5 seconds, 2 of 3 at `SessionEnd`), so that Codex does not kill a
  hook that has taken. A take whose answer does not come in that time is
  marked delivered and handed to nobody, as on the first harness: a
  take that can be asked again is not built for either.
- **Not yet, each its slice's:** the gate on background work at `Stop`
  and compaction counted (B3b), the rest of the
  table at a terminal (C2). The hook takes a session for headless unless
  its start says otherwise (`DISPATCHER_SESSION_KIND`): it does not infer
  a terminal or a person's machine as the first harness's does, so a Codex
  at a terminal (C2) registers busy and is handed messages at an idle
  prompt until that slice says so. On a person's machine (C9,
  `adapters/codex/dispatcher.hooks.json`, and the Nix package that lays it)
  the same hook runs as a session of the place, and the person says that
  Codex is at a terminal by `DISPATCHER_SESSION_KIND=interactive`: it
  registers at its first prompt (busy since C2, below). Nothing wakes it there, as no Codex hook waits and
  rewakes: what waits is handed at the next prompt, tool call or Stop.
  Reversible: C2 may make the hook infer it.

Slice C2 built the rows at a terminal for a standing agent's sessions,
on Codex 0.177.4's TUI (the table after decision 14 says what was seen),
and took `standing` off the list. What it settled on the way:

- **Every start is a turn.** Codex runs `SessionStart` inside the first
  turn, just before `UserPromptSubmit` (on a resume too), and writes the
  conversation's file then: a TUI with no prompt is not registered,
  recorded or wakeable. `agent-open` gives every start on Codex a first
  prompt, the reopening note (ADR 0136) or a line saying the platform
  opened it and that a word in answer is enough: one small turn an open.
  `SessionStart` at a terminal says busy (on a person's machine too), not
  idle, as it runs inside that turn.
- **Attended** is a session of kind `interactive` whose hook's process is
  Codex's TUI (not `codex exec`): the counterpart of the first harness's
  `cli` entrypoint. Whether a person is in fact at it is C3's.
- **The window's other Codexes.** A `codex exec` typed in the window is
  headless, and takes the window's name only where its start names the
  session (`DISPATCHER_HOOK_SESSION`, as B2's and B3a's starts do); a
  nested Codex is headless with no name. Neither writes the pod's record
  of the harness or the record of which conversation the name is in
  (`~/.config/agent/codex-sessions/NAME`, which the hook of the named
  session writes, since Codex has no name for a conversation).
- **The name's conversation.** A conversation is one name's: when the
  hook keeps a name for it, any other name kept for the same one (a
  session opened on another's id, or a `/resume` in the TUI) is no longer
  kept, the newest name winning, so that a pod's start does not open two
  windows on one conversation. A start with no id goes on with the name's
  conversation only where its `session_meta` says it was held in the
  start's directory (else a new one; a compressed one, whose directory is
  not read, is gone on with by its id only); `agent-open --forget` and
  `--close` remove the name's record; an id given that no home holds is
  refused on Codex (`dispatcher harness session` exits 2 with the
  reason), not replaced by the name's conversation.
- **A cut turn** is told by the pod's watcher alone (`dispatcher attend`,
  each pass, for a live Codex session; the hook has no event for it): a
  turn whose end in the conversation carries an error is said as the
  session's cut, idle with the error's words (and its `codex_error_info`),
  once a turn (the turn told is kept in the home,
  `~/.config/agent/codex-sessions/.cut/ID`, so a watcher started again, in
  the next pod on the conversation resumed too, does not tell it twice),
  and ADR 0080's rule tells it to go on. A last line that does not read
  whole (being written) may be a turn's start: no cut is said until it
  does. A turn ended at the plan's limit (`usage_limit_exceeded` in the
  conversation) is not a cut; the limit at a terminal is B3b's.
- **The model and effort a start gets.** A tier's word gives the tier's
  model and effort; the entry's own tier, a model named directly or the
  plain model a reopening passes give the entry's effort, on Codex only
  where the entry's tier is Codex's. Where the conversation's harness and
  the word's differ, the conversation wins: a Codex conversation goes on
  on Codex with the word as its model (or the entry's Codex tier's), one
  of the first harness's on the first harness with its default model.
- **The first-start screens.** A repository's directory is trusted by
  `-c projects=...` on the command line, not in `config.toml`, which is
  written whole at each start and is the pod's for every session; the
  directory is given (`-C`), since a resume from another asks which to
  use. The model-migration notice Codex's catalogue may name for a tier's
  model is not answered beforehand.
- **Codex's title thread** (found in the trials): at the first prompt the
  TUI runs a turn on a thread of its own to make the session's title,
  which keeps no conversation and asks for no hooks; the image's managed
  settings keep hooks on, so they ran there, registered a second session
  of the window's name and took its record of the name. A hook whose
  Codex is a TUI and whose input has no `transcript_path` now does
  nothing: that thread is no session, and is handed no message.
- **Codex's other threads**, from its source (0.177.4). Every hook's
  `session_id` is the root thread's, shared by the threads under it. A
  sub-agent spawned by the multi-agent tool runs `SubagentStart` and
  `SubagentStop`, not `SessionStart` or `Stop`, and its prompts and tool
  calls carry an `agent_id` (which the hook already skipped). A `/review`
  is a sub-agent's thread (`source: {"subagent": "review"}`) with a
  conversation of its own: it runs no `SessionStart`, `Stop` or
  `SessionEnd`, but runs `UserPromptSubmit` and `PostToolUse` with the
  session's id, no `agent_id` and its own `transcript_path`, so it took the
  session's messages into the review. Codex's memory thread is ephemeral
  (no `transcript_path`) and the title's and a temporary side chat too;
  a side chat kept beside the conversation (`attached_thread: true` in its
  `session_meta`) is a root thread of its own, whose `SessionStart`
  (`source: fork`) took the window's name and record. The hook at a
  terminal now reads the `session_meta` of the conversation it is handed
  and does nothing for a thread whose source is a sub-agent's
  (`{"subagent": ...}`) or Codex's own (`{"internal": ...}`), or that is
  attached; a `/fork`, which the TUI goes on in, is the session's.
- **The watcher's wake.** No `deafAfter` wait for a Codex session: it
  never has a listener, so the line is typed at the first pass that finds
  a message waiting for it idle. `agent-wake`'s timing is unchanged (a
  line sent whole, Enter after 0.3 seconds, is submitted, not taken for
  a paste). The limit's reader (`limit()`) reads the first harness's
  files only.
- **A message that never waits** (ADR 0117: a task's end, told to the
  session that made it), found in the trials: the watcher was not asked
  to type for it, as a listener takes it, so a Codex session was told
  only at its next turn. The dispatcher's look for the pod lists it apart,
  in a list of its own (`ifRunning`, beside `unheard`, which has a session
  only for messages that wait), and the watcher types for it where the
  session is on Codex; on the first harness nothing changes, and a watcher
  from before (the image a pod started on) reads the answer as it did.
- **A compressed conversation** (`.jsonl.zst`, after a week) is found and
  resumed by its id, but not read (no reader of zstd in the module's
  dependencies): the pod's start opens it in the directory remembered
  for the name, else the one last reported, and `dispatcher harness
  conversation` says it is compressed.

The gate's knowledge of what still runs (the harness's shells by a path
of its home, its subagents by records of its conversation) is the
seam's, written for Codex from what its release does; where Codex has no
background work of a kind, the gate has nothing to ask about it.

### 8. The supervisor: start, resume, the stream, the learned id, cut turns

The trial ran `codex exec --json` with a prompt as its argument and
read the thread's id and each turn's use from its stream. The other
forms below are from Codex's source; slice B3a tries each before it
builds on it.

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

Slice B3a built the headless rows (start, resume, the stream, the learned
id and its recovery, limits by their code, cut turns) and tried them on
Codex 0.177.4 against the stand-in (recorded in
`internal/harness/testdata`; `check-session-runner.sh`, Codex column).
What it found and settled on the way:

- **The forms.** A turn is the seam's headless turn, shared with B4
  (`harness.CodexExec`, `ReadCodexExec`): `codex exec --json ... [resume
  ID] -`, the prompt on standard input, Codex in UTC so that its words of
  a reset read; the resumed turn names the same thread in its first
  event, and the process's directory is the session's. The session reads
  the id from that event as it comes (`harness.CodexThreadStarted`), and
  B4's reading of the whole stream at the turn's end.
- **The conversation's file** is `CODEX_HOME/sessions/YYYY/MM/DD/
  rollout-TIME-ID.jsonl` (the date the local clock's), its first line a
  `session_meta` naming the id. `CODEX_HOME` of a task's session is on
  its volume (`/session/codex`, given by the runner's Job; B3b carries it
  through an archive and a hand-over). A Codex the session's commands
  start keeps its conversations there too, and a volume that passed to
  the session that took a task over holds the conversation of the
  session before it. Codex names the id (`thread.started`) before it
  writes the file, which it does at the turn's first record, after the
  hooks: an id with no file is no conversation a turn can go on in. So
  the id, once Codex has named it and its file is there, is first marked
  on the volume (`CODEX_HOME/carman-session-SESSION`, written at once) and
  then reported, queued ahead of the turn's end; a pod whose record keeps
  none reads its session's mark (where its file is there), and failing
  that takes the conversation
  that began first, by its first line, of those `codex exec` began (not a
  subagent's), that no other session's mark names and that began after
  the hand-over this session took its task with. A conversation kept on
  record and gone from the volume (a volume lost) is not gone on in: the
  turn fails at once and says so, and the task escalates after its tries
  (a session has one conversation; a person decides). A resumed turn
  whose stream names another conversation is stopped and fails, saying
  so. A session's turn is given the task's brief while its conversation
  has not begun, in any pod.
- **How a turn failed is not in the stream.** `turn.failed` carries the
  error's words only; Codex's code is in the conversation's file, in the
  turn's `task_complete` (`codex_error_info`): `usage_limit_exceeded` for
  the plan's `usage_limit_reached`, `other` for a stream cut, and so on,
  beside the standing Codex read last (`token_count`'s `rate_limits`),
  whose window at 100% gives a reset. The supervisor reads both there;
  where the file says no code it reads Codex's words (B4's
  `CodexLimit`). The reset is the words' (the backend's for this
  refusal, said in UTC since Codex is started so), else the standing's;
  no wake is held more than eight days (`LimitHeldAtMost`). A failed
  turn's reason on record is Codex's words and code, before any answer.
  Codex's `usage_limit_exceeded` also stands for a quota spent and a plan
  with no usage, which name no window: a turn refused by that code with
  no reset said waits an hour before each wake (`LimitUnsaid`), not the
  retries' minutes. Codex tries a cut stream five times itself before the
  turn fails.
- **A cut turn's rule** (reversible). A task's session is woken again
  after a failed turn by ADR 0140's tries (2, 8 and 32 minutes, then its
  task escalated), as the first harness's failed turns there are; ADR
  0080's minute that doubles, five times, is the standing session's
  (C2). The cut is on record (`"cut": true` on the turn's
  `lifecycle.session.idle`); a refusal for the plan's limit is on the
  session's record (`turn_limited`, `turn_resets`), which every other
  failure clears, and holds the wake until the reset. A session's mode
  (decision 9) is reckoned at its making too, from its entry's job
  template, so that one its entry's pods may not run is refused with
  the reason before any pod (the pod holds it again); the flag Codex is
  started with is on the pod's report. That bypass came by the release
  of the session's tier is not on record yet. An answer such a turn
  gives a message is its words, which the message layer reads as a limit
  with no reset it can parse (ADR 0067's hour).
- **The list.** A task's session stays on decision 1's list until B3b,
  which gives what a session needs across a suspension. B3a's check tries
  it before then with `harness.trying: [task-session]` in its
  `TRIAL_VALUES`, a trial's release only (after the list's table).
- **Left to B3b** (found in B3a's review): a follow-up to a session whose
  archive was forgotten resumes it on an empty volume, and the
  conversation on record is not there; the dispatcher, which knows when
  it resumes a session from `forgotten`, should clear `conversation` in
  that change of the record (the one case where a second conversation is
  designed). Until then such a follow-up fails at once, saying so. And
  the meter of slice A5 tells a session's main conversation by Codex's
  `Session-Id` equal to the dispatcher's session, which on Codex it never
  is, so a Codex session's `last_request` and prompt size do not move:
  the conversation on the session's record is what the meter should
  compare (whichever of A5 and B3b comes last).
- **Not built here:** a nested Codex's commands still speak as the
  parent (decision 7): the learned id is now on the session's record,
  which is where they could be told apart, and nothing tells them apart
  yet. A routine's run as a session's first turn goes through `cmem
  routine` (B4's), and its Codex conversation is not the session's: not
  tried here (B3b, with the list's row); a pod only
  to compact, for a Codex session, ends with nothing done (B3b); a
  person's terminal at the session is C3's (built: below). The supervisor wakes a
  session by its own listening between turns, not by the hook's idle, so
  a turn that goes on after a `Stop` that said idle (decision 7) misses
  nothing.

Slice B3b built the rest of a task's session on Codex across its life
and took `task-session` off decision 1's list: an installation now starts
a task's session, a queue item's task and a decision child on a Codex
tier. It tried them on Codex 0.177.4 against the stand-in (recorded in
`internal/harness/testdata/codex-gate` and `codex-compact`; the Codex
columns of `check-session-life.sh`, `check-session-runner.sh`,
`check-session-schedule.sh`, `check-session-tier.sh` and
`check-session-tier-trial.sh`). What it found and settled on the way:

- **Compaction counted.** The image's managed hooks run `dispatcher hook
  codex` at `PostCompact`, which Codex calls after a compaction that
  succeeded, automatic or asked (`trigger`); the hook says it for the
  session its start named, whose record counts it, and the hand-over
  comes at the second as on the first harness. The `SessionStart` Codex
  runs after a compaction where the turn goes on is not counted.
- **A headless compaction.** `codex exec` cannot compact on demand;
  `codex app-server` can (`initialize`, `thread/resume`,
  `thread/compact/start`, done at the `contextCompaction` item and its
  turn's end, `PostCompact` between them). Under the plan's provider the
  compaction is one responses request whose input ends with a
  `compaction_trigger`, answered with a `compaction` item, which the
  stand-in answers (its summary carries the script's progress, since
  Codex keeps the user's messages across a compaction). A pod only to
  compact a Codex session runs it in the session's `CODEX_HOME`,
  directory and environment, bounded in time; a compaction that fails
  fails the pod, and the tiers' watch tries again (reversible).
- **The meter's main conversation.** Codex names two ids on each
  request: `Session-Id`, the session tree's (the root thread's id, which
  its subagents' requests name too), and `Thread-Id`, each thread's own
  (from the source; not yet seen in a recorded request). A meter record
  says, for the pod's session, each thread's last answer and prompt
  (`conversations`, at most eight a session a record, the rest counted
  over), and the session's record takes as main the one that is its
  `conversation`; a subagent's, a nested Codex's or a helper's never is.
  Use is the session's whatever the thread, and a follow-up's use is told
  by when any of its answers came. A record that arrives before the
  conversation is on record moves no `last_request`: the next does (a
  compaction is late by one record at most; the lapse reads the pod's
  wake too). So a compaction pod is due on Codex as on the first harness.
- **The gate.** A command Codex leaves running at a turn's end (an
  `exec_command` that yielded) is a child of the codex process whose
  environment has `CODEX_TOOL_CALL_ID`; its hooks and code-mode host are
  not. Its subagents (multi_agent v1) run inside the process; the
  conversation's file says one began (spawn_agent's
  `CollabAgentToolCall`) and ended (`<subagent_notification>`); only
  those of the last turn a `codex exec` began (its `task_started`,
  trigger `exec`) are read, since one in flight when an earlier process
  ended is told ended nowhere. The image pins `multi_agent_v2` off. The Stop
  hook asks the session's supervisor as on the first harness, bounded by
  the hook's own time: refused once (a blocked `Stop`), ended at the
  second; the subagents end with `codex exec`, which kills every
  process group it started as it exits. Not seen: multi_agent v2's
  subagents (off by default); a command that left its group is a stray,
  as on the first harness.
- **Through the storage tiers.** The cold copy keeps the volume whole,
  Codex's home with it, and `sessions.coldExclude` refuses the names that
  hold a harness's conversations (`projects`, `.claude`, `codex`,
  `.codex`, `sessions`, `archived_sessions`). The archive keeps, of a
  Codex home (`codex/` at the volume's top, a home's `.codex`), its
  conversations (`sessions/`, `archived_sessions/`) and the sessions'
  marks, and not its placeholder sign-in, the configuration a start lays
  out again, its state databases, logs or caches; before, it kept the
  home whole as files in no repository. Codex resumes a conversation from
  that alone (seen: the same thread and request, its databases made
  again; it finds a thread by its file when its database has none, and
  its database holds absolute paths, which a home moved elsewhere would
  follow). A session given a new volume after its archive was forgotten
  has its `conversation` (and its last request and prompt) cleared in the
  change that gives it the volume (`conversation_cleared` in
  `lifecycle.session.fresh`), whether its follow-up came after the forget
  or while it was in flight; its first turn begins and keeps another.
  From any other tier the conversation comes back with the volume. An
  archive made before B3b kept the home whole, so nothing is cleared for
  one. A restored archive's Codex home is put back as it was (no
  repository), and the session told so; a project's own `.codex` (no
  conversations, marks or sign-in) is kept as files.
- **A conversation found again** (B3a's recovery) is only one a pod of
  the session began: a session's first pod looks for none, so a volume
  passed at a hand-over, which holds the session before's conversations
  and those its commands began after the hand-over, gives it none; a
  later pod takes none begun before the session's first pod started
  (`first_pod` on its record). Found in the hard review.
- **The policies' paths.** An attended agent's session with `workFrom`
  reads the standing agent's Codex conversations at
  `/var/lib/agent/standing/codex-sessions` (`.codex/sessions`,
  read-only); the Job policy admits nothing else of `.codex`. Nothing
  else in the chart's policies names a harness's paths on a session's
  volume. `check-dispatcher-admission.sh` has the Codex paths in its
  parts and waits for a run with cluster-scoped rights.
- **The history.** A session told its task's history finds an earlier
  Codex session's conversation by its mark, and the search names Codex's
  conversations.
- **A routine as a session's first turn** is the session's one
  conversation, as on the first harness (not one per attempt;
  reversible): `cmem routine` marks the conversation its first attempt
  begins as the session's (`harness.WriteCodexMark`) as soon as Codex has
  written it, a later attempt goes on in it on its own model, the
  routine's Codex names the session to the hook, and the supervisor
  learns the conversation after the run, as a pod's recovery does; the
  supervisor says the session's harness to the run
  (`CMEM_ROUTINE_SESSION_HARNESS`), and a rung on another is refused; an
  entry with `lifecycle: sessions` whose ladder is on two harnesses
  fails the render, named.
- **A take-over on another harness.** Until C1, a session that would take
  a task over on another harness than the one before's (its tier changed
  harness while the task was open) is refused at its making by the
  list's `across` row, in either direction; a hand-over's next session
  keeps the one before's harness.
- **The release on record.** A session on Codex whose bypass came by its
  entry's release of its tier (`permissionModeFor`) says so:
  `released_tier` on its record and in its pod's event, beside the flag.
- **Seen whole:** `check-session-life.sh`'s Codex column passed in one
  trial (2026-12-15, on the slice's branch): suspend, the timed wake resuming
  the conversation on record, a child on Codex, a compaction in a pod
  woken only for it, cold and restore resuming the same conversation,
  the second compaction, the hand-over, and the next Codex session
  beginning its own conversation on the volume and finishing the task.
  The check exits 3 for its C1 part alone. A session pod the shared pod
  quota holds back shows in the check only as no pod within its wait.
- **Left:** a task moved across harnesses (C1, the check's part); the
  lead agent's parts of `check-lead-tasks.sh` on Codex; the
  dreamer's part of `check-session-schedule.sh` (C7); the standing home's
  Codex conversations in the nightly backup (C2); a nested Codex's
  commands still speak as the parent (decision 7).

Slice C3 built a person's terminal at a task's session on Codex and the
owner's conversations (ADR 0104, 0118) on a Codex tier, and took
`attended` off decision 1's list. What it settled on the way:

- **The start.** Going to the session opens Codex's TUI in the pod's tmux
  (`harness.CodexTUI`): bypass, the session's mode (decision 9; an
  attended agent's entry is `auto` unless it says otherwise, so its tier
  needs the owner's release); `-C` and the directory trusted by `-c
  projects=...`, as C2's starts; the session's model and effort; `resume
  ID` on the conversation on record, refused with the reason where its
  file is not under the session's `CODEX_HOME` (decision 8: a person
  decides). The session is named to the hook (`DISPATCHER_HOOK_SESSION`,
  `DISPATCHER_SESSION_KIND=interactive`) as B3a's turns name it, and what
  the hooks' shell reads first is taken out (decision 9). No line is
  typed for him, unlike C2's starts: Codex registers the session at the
  first line he types, and the record of who opened it (ADR 0091) is
  written then. Reversible.
- **A conversation begun at the terminal** (an attended conversation's
  first line; a forgotten session's follow-up): Codex chooses its id
  then. The hook says it to the pod's supervisor with each turn's busy
  and idle (`Request.Conversation`), and the supervisor keeps it as a
  headless turn's (the mark on the volume, then on record) once its file
  is under `CODEX_HOME`; one no hook said (a turn cut before its end) is
  found again as a pod's start finds it, after the harness is closed (or
  while its first turn runs, where its file came after the hook). A
  `/new` or `/resume` typed in the TUI is not followed: the session keeps
  its one conversation, the other's turns neither hold the pod nor end
  the session's turn, and the supervisor's log says so.
- **Whether a person is at it** (decision 7's question for C3): as on the
  first harness. The hook says Codex's TUI is attended, as the first
  harness's `cli` entrypoint is; who typed a line is the lifecycle's to
  know in a session's pod (his attach, ADR 0127's typist), and the
  watcher's look at the window in a standing pod (C2).
- **The supervisor is the watcher** in a session's pod: a turn that ends
  with no `Stop` hook is read from the conversation's end
  (`CodexTurnEnd`): one an error cut (`CodexCut`) makes the session idle
  and is told once (`session.cut`, ADR 0080), and one the person
  interrupted (`turn_aborted`, Esc) makes it idle, an end already there
  when it was opened or when the turn began not being this turn's; a line
  typed for a message is typed again at most once a minute; an idle Codex that
  messages wait for (`/v1/attend`, which lists it once its hook has
  registered it at a terminal) is given a turn by `agent-wake`'s line
  where nobody is at its window, and a person who is there is told on its
  status line, at most once a minute. A message that comes before his
  first line waits for it or for his leaving, after which the supervisor
  takes it headless, as any. Reversible. (Changed by ADR 0181: the line is
  queued in Codex first, which starts the turn with a person there too, and
  they are told only where it starts none, once for each message.)
- **Not here:** the plugins at his terminal (C5); a restricted routine's
  session he goes to (the dreamer's, C7); auto mode (A7). The modes that
  ask a person: decision 9, "What slice C3 found".

### 9. What an agent may do

Codex's sandbox does not start in an unprivileged pod (ADR 0147), so a
Codex session there has one mode of its own: approvals and sandbox
bypassed, the pod its boundary. Each mode and control of the first
harness is carried, held another way, or refused; none becomes bypass
silently.

**Modes.** The mode that counts is the effective one: an entry that
names none has the chart's default (`auto` for a standing or attended
agent, bypass for a job with `tools: all`, `dontAsk` for a restricted
job).

| Effective mode | On a Codex tier |
|---|---|
| `bypassPermissions` | Bypass. Equal |
| `dontAsk` (a restricted job, with `tools: memory` or a map) | Bypass in Codex, held by the managed hook below, which denies what the rules do not allow (slice C4, below) |
| `auto` | Codex's automatic review, where the sandbox starts (slice A7). Otherwise refused, unless released for that tier (below) |
| `acceptEdits`, `default`, `manual`, `plan`, and `dontAsk` anywhere else | Refused. Slice C3 tried Codex's own asking at a terminal with no sandbox (below, "What slice C3 found"): the first four have no counterpart in the pinned release, and `dontAsk` would be the restricted job's hold; until a record builds one, none is started |
| Any other | Refused |

Slice A1 has a test for each row.

**What slice C3 found** of Codex's own asking with no sandbox, against
the stand-in in a trial's agent pods (Codex 0.177.4, as the image pins
it), with the image's managed hooks and a variant of root's
requirements:

- *It barely asks.* With `-s danger-full-access`, `on-request` asks a
  person only for a command the release counts as dangerous (a forced
  `rm`) and for one a `prompt` rule of the execpolicy names; every other
  command and every patch runs. `never` runs everything and refuses a
  forced `rm`. `untrusted`, which asked before every command, is retired:
  the CLI refuses `-a untrusted`, and `approval_policy = "untrusted"`
  makes Codex refuse to start (a project marked untrusted reaches it,
  asking for every call headless and for none at the TUI: nothing to
  build on). A rule needs a first word, so none can say "ask for every
  command". Even in bypass the release refuses a forced `rm` (`rm -f style
  commands are not permitted`): no Codex session the platform runs can
  `rm -rf` today.
- *Where it asks, the asking works.* The TUI shows the person a prompt,
  which waits for him with no timeout: yes runs it; "don't ask again"
  writes an allow rule into the home's `rules/default.rules`, which
  outlives the session and loosens every later one in that home, headless
  too; Esc declines and ends the turn, the model told at the next turn
  (`aborted by user`, `<turn_aborted>`).
- *Headless nothing hangs*: `codex exec` rejects every approval request at
  once (`approval request failed`), told to the model as the tool's
  output, the turn going on. A managed `PermissionRequest` hook, which
  runs after `PreToolUse` and before the person, can allow or deny it, at
  the TUI and headless alike (its allow does not stand for a
  `prompt-user` rule).
- *The managed hooks hold first*: `PreToolUse` (decision 9's permit hook)
  runs before the approval, so a denied call never reaches the person.
- *Root's requirements can pin it*: `allowed_approval_policies =
  ["on-request"]` with `allowed_sandbox_modes = ["read-only",
  "danger-full-access"]` turns a session's `-a never`, `-c
  approval_policy`, the bypass flag and another sandbox into the pinned
  values (said in a warning), and greys `/permissions`' other presets out.
  `read-only` cannot be left out (Codex refuses to start), and a session
  that moves itself there only loses its shell. The execpolicy takes the
  most severe rule that matches, so a home's allow cannot loosen root's
  `prompt` or `forbidden`.
- *Plan mode holds nothing*: `/plan` (the TUI only) is instructions; a
  write and a patch ran in it, the hooks see `permission_mode: default`,
  and nothing starts Codex in it or pins it.

So, for the modes that ask a person:

| First harness's mode | On Codex with no sandbox |
|---|---|
| `default`, `manual` | No counterpart: nothing asks before every command or edit |
| `acceptEdits` | No counterpart: `on-request` lets commands through as well as edits |
| `plan` | No counterpart as a hold: Codex's Plan mode is instructions only |
| `dontAsk` outside a restricted entry | Asks nobody on either harness: it would be the restricted job's hold (bypass and the permit hook, slice C4) |

All stay refused (decision 1's `asks-person` row, now "until a later
record"). A later record may build `dontAsk` everywhere as C4's hold, and
an attended "ask" of the platform's own, each part of which was seen
working: root's requirements pinning `on-request` and full access, root's
`[rules]` marking the commands a person must approve `prompt-user`, and a
managed `PermissionRequest` hook answering when nobody is at the terminal;
it would have to keep a person's "don't ask again" out of the home or off
later sessions.

**The release for auto.** `permissionModeFor: {TIER: bypassPermissions}`
on an agent's entry says that its sessions on that tier run in bypass
although the entry's mode is `auto`. It is keyed by a tier's name, so it
names no harness (decision 1) and releases one tier, not every Codex
tier; its only value is `bypassPermissions`; a tier it names that is not
defined fails the render; it does nothing where the
effective mode is not `auto`, or where the tier's harness can give auto;
and nothing at run time sets it: not a task's `--tier`, not a session.
It is the owner's to set in his installation's definition. Those
sessions are then where every agent was before ADR 0117: inside the
pod's and the proxy's bounds, with no reviewer between text from outside
and a command. The platform ships with none set, and the mode a session
ran in is on its record.

**The managed hook** (slices B5 and C4) holds `agent.deniedTools`,
`agent.permissions`, a `tools:` map and `tools: memory`: `dispatcher
hook codex --permit` on `PreToolUse` reads the same rules the first
harness is given, translated by the seam, and answers deny for what
they do not allow. The hook's configuration and the rules it reads are
laid by the image and the render, owned by root, read-only to the
agent's user and on no volume of the session, so that a session with a
free shell cannot edit or remove them. Five conditions make it a control
and not a hint. None was seen in the trial, where every hook exited 0
and none denied. B5 tries each against the pinned release before any
entry under such a rule starts on Codex; if one fails, every entry
under a deny rule or held to a map stays on the first harness, and the
list of what stays there gains them.

1. *A deny is honoured* when Codex runs with approvals and sandbox
   bypassed, which is the only way it runs here.
2. *Every tool passes it.* The tools Codex can call are a table in the
   seam, each either running `PreToolUse` (with the fields the hook
   reads for it; the trial saw a command's only) or switched off in the
   managed configuration. The test asks the pinned release for its tools
   and fails on one the table does not name, so that a release that adds
   a tool fails `scripts/test.sh` at the change of the pin.
3. *A command is read as the shell reads it.* A rule that allows a
   prefix is not satisfied by a line that starts with it: the evaluator
   parses the command (lists, pipes, substitutions, redirections), holds
   every simple command in it to the rules, and refuses what it cannot
   parse.
4. *It fails closed.* The hook denies on every path it controls: an
   error of its own, a rule it cannot read, an evaluator that does not
   start. What Codex does when a hook crashes or runs out of time, and
   whether its managed configuration can forbid running without the
   hook, are to try.
5. *A nested Codex is held alike*: one started with another home, or
   with settings on its command line, still passes the managed layer.

The hook comes in two slices, because an installation's deny rules
(`agent.deniedTools`, `agent.permissions`) are every agent's, a job in
bypass included. B5 builds the hook, tries the conditions and holds the
deny rules for an entry whose shell is free; it is part of the fallback.
C4 adds the entries held to what a map allows. (Before B5 an entry
under any deny rule did not start on Codex, and `child-harness` on a
Codex tier was refused in its pod.)

**What slice B5 saw**, against the pinned release (0.177.4), in pods as
the chart makes them (`scripts/check-codex-permit.sh`, turns of `codex
exec` in bypass against the stand-in):

1. *Honoured.* A deny at `PreToolUse` refuses the call with approvals
   and sandbox bypassed, and the model is told the hook's reason.
2. *Not every tool passes it, and what does not is switched off or has
   no act of its own.* Every tool Codex runs itself passes the hook
   under a name: the shell as `Bash` with its line, the patch tool as
   `apply_patch` with the patch, an MCP tool as `mcp__SERVER__TOOL`
   with every character of either name that is not a letter, a digit or
   `_` made `_`, and a mark of twelve hex digits where two names
   collide or one is too long (read from the release's source; no check
   calls an MCP tool, so this one is not seen: the hook holds a rule on
   any name Codex could have made of it), the rest by their own names. Five do not: `exec` (code mode's script, an
   isolate with no file system and no network, whose every call of a
   tool passes the hook as that tool: seen); `wait` (it waits for such a
   script); `tool_search` (it loads tools' descriptions); `write_stdin`,
   which types into a command already running, so that no hook sees the
   line; and the hosted `web_search`, which runs at the provider. The
   last two are switched off by root's requirements in the pods of an
   entry under a deny rule (`[features] unified_exec = false`: each
   command is then a call; `allowed_web_search_modes = ["disabled"]`
   where a rule denies fetching or searching), and a home or a command
   line that asks for them back does not get them (seen). The table is
   `permit.codexTools` in the seam's file, whose column `off` names the
   requirement that switches a tool off; `scripts/test.sh` asks the
   release for its tools and fails on one the table does not name. The
   record `internal/harness/testdata/codex-release-tools` is what the
   pinned release offers where root's requirements switch nothing off;
   in every pod the table is held to the whole record, and the record
   to the release wherever it can ask, less the tools the requirements
   it runs under switch off by that column (`dispatcher harness
   codex-off`): the set varies by them, and a home or a command line
   asking `unified_exec = false` does not take `write_stdin` away (seen
   against 0.177.4), so only root's can. Run in a pod whose requirements
   let Codex start no session, it holds the table to the record alone,
   and
   the hook refuses a tool it does not know in a pod under rules.
3. *Read as the shell reads it*: `internal/harness/shell.go`, with the
   table of lines in its tests. A line that cannot be parsed, and a
   command whose name the shell works out, is refused where a rule is
   on commands; a pod under no rule on commands or files is not parsed.
   Beside the commands of the line, the hold is on what a wrapper runs
   (`env`, `timeout`, `xargs`, `flock`, `sudo` and the like), a shell's
   `-c`, a shell that reads its script from the line's here document,
   `eval`, `trap` and `find -exec`. Where a wrapper's command begins is
   read from the wrapper's own flags and words, each of which the table
   in `permit.go` knows or does not. Where it knows them all, the
   command is that one. Where it does not (a flag not in the table, a
   shortened long flag, a flag the shell works out), every plain word of
   the wrapper's is held as a place the command could begin, and a word
   the shell works out anywhere among them is refused. A word before
   the command that may come out as several words or as none (`timeout
   $OPTS 60 ...`, `xargs -P $(nproc) ...`) could carry the command
   itself and is refused: in double quotes it is one word and passes.
   Where one quoted word the shell works out could be taken two ways by
   the wrapper, the line is read each way: a wrapper's own word (a
   duration, a lock's file) also as a flag of the table's, alone, or
   taking the word after it where that word is one such a flag would
   take (a signal, a number); a short flag with its value glued on
   (`"-s$SIG"`) also with that value empty, the flag taking the next
   word; an own word also as `--`, the word after it then the program's
   own whatever it looks like (`flock "$LOCK" -n git push`). An own word
   written plainly, in printing characters, that the program does not
   go on with (`timeout git push`: no duration) is held as a place the
   command could begin, with the plain words after it, and one `--`
   after the own words is passed over. `env -S` is refused however it is spelt,
   and so is the string `flock` gives a shell where the shell works it
   out. A shell's script is found by its flags as bash reads them (a
   long flag behind one dash only before the first short one) and,
   where the line has such a word, again as a shell that reads it as a
   cluster; `c` and `s` count behind a `+` too. A word the shell works
   out where the flags stand is refused, but for one word in double
   quotes with only plain words after it (`bash "$script"`), which is
   read both as a flag and as the script's file: standard input is then
   taken for a script, and each word after it as well. With a word the
   shell works out after it (`bash "$script" "$arg"`) the line is
   refused, as `bash -c "$cmd"` is: were the first `-c`, the second
   would be the script. Every other plain word of the shell's is read
   as a script it might be. For `sh`, `dash` and `ash`, and for a
   string a wrapper hands to a shell, the script is read as bash reads
   it and as a shell that knows no `[[ ]]` and no `(( ))` reads it
   (`/bin/sh` is dash in the image), and the commands of both readings
   are held; a script only one of the two can read is refused, since
   the other shell runs what stands before its fault. A shell whose
   script's file is anything under `/dev` or `/proc` is taken to read
   the line's here documents. What `xargs` reads, and what `find -exec` puts for `{}`,
   stands for any word where it is put into the command, and for
   `xargs` for words added at its end; a replaced text the shell works
   out is refused. A here document whose body would begin inside a
   substitution or a group that runs over the line's end is refused.
   `let` given a quoted substitution is refused, and the word of
   `mapfile -C` is read as a script. For the call's own shell it is
   bash's reading: Codex lets the model name `sh` or `zsh` for a call,
   and runs a login shell, whose profile is the home's. Not held, as on
   the first harness: a script in a file, down a pipe or in a process
   substitution (`. <(...)`, `bash < <(...)`), text a pipe gives
   `xargs` to put into a script, what a program runs itself, a shell
   under a name the table does not have (`/proc/self/exe -c`, a copy of
   bash), a descriptor of the shell's named from a directory a `cd`
   went to or wholly by a variable, a string a builtin evaluates other
   than those named (an array's index in `read`, `printf -v` or
   `declare`), where dash reads
   a line otherwise than bash beyond the two forms above, and a command
   the rule's own words do not match (`git -C DIR push` under `Bash(git
   push *)`). Five independent reviews each ran several hundred
   thousand lines made by rule through the hook and through bash with a
   `git` that records a push. What the first found
   (a cluster of a shell's flags before `-c`, a wrapper's long flags, a
   carriage return, the old `$[ ]`, a shell fed by a here document,
   text after an array's bracket) and the second (a `#` inside a
   `[[ ]]` test's pattern hiding the lines after it, a word the shell
   works out among a shell's or a wrapper's flags, the places of a
   wrapper, a line carried on after a `$`, arithmetic whose brackets
   bash does not pair) is in the tables now, and so is what the third
   found, four of them opened by the fixes to the second (`=~` inside a
   `[[ ]]` test where it is no operator, bash's long flags after a
   short one, a glued flag's value that comes out empty, `--` after a
   wrapper's own word) and the rest older (a here document pending
   across a substitution, `env -S` in a cluster, find's `{}`, a path
   after `=` that begins with `$HOME`, an MCP listing's key in another
   case), and what the fourth found, three of them opened by the fixes
   to the third (`=~` after a first word made of a substitution, a
   flag-like word or a line carried on; a vertical tab before a
   duration; a lock's file that comes out as `--`), and the fifth's one,
   as old as the reader (the bracket of a group of the test's glued to
   the word after `=~`, which bash ends there). A `[[ ]]` test is
   read by a reader of its own, word by word through the places of a
   term as bash's reader of a test goes through them: `=~` is the
   operator where it stands after a term's first word, and there only;
   the word after it ends, outside its own brackets, where a word ends
   to the shell, but at `(` and `|`; a pattern's group (`@(a|b)`) is
   its word's. What that reader is not
   sure bash reads the same is refused: a `#` where a word begins, `=~`
   after a word that may be an operator on one word (`-n`, and any `-x`),
   a bracket where no group may begin, a blank inside a pattern's
   group, a line carried on next to a word. The author's own random
   runs against bash (450,000 tests made of the pieces bash's reader
   tells apart, and 200,000 of `=~` against the test's own groups)
   find none that hides a command, where they found 915 in 150,000 and
   1,150 in 200,000 on the readers before, and a sixth review, of the
   last of these fixes alone, found nothing more; that is what was
   tried, not a proof.
4. *It fails closed where Codex lets it.* Codex's default is to let a
   call through when a hook fails; with `onFailure: block` on the hook
   (the image's hooks file) a hook that ends badly, is killed or runs
   past its time blocks the call (seen, each). A hook that ends well and
   says nothing allows, so the hook's own doubts end 2 with a reason.
   `features.hooks = false` in a home, a project or on a command line
   would switch every hook off; root's requirements pin it on (seen:
   another home that says so, `-c`, `--disable hooks`,
   `--ignore-user-config --ignore-rules`). The hook is named by its
   whole path, since Codex runs a hook with the session's `PATH`.
5. *A nested Codex is held alike* with another home and with settings
   on its command line (seen), and when `child-harness` starts it:
   `/etc/codex` is compiled into the release and no flag or variable
   moves it.

**The limit, seen.** Codex runs a hook through the user's shell with
the session's environment, not a clean one. A session with a free shell
that starts a Codex of its own with `BASH_ENV` set (or anything else
that shell or its loader takes from the environment: `ENV`,
`LD_PRELOAD`, `LD_AUDIT`) runs its own words
before the hook, and can end the hook's shell well and silent: every
hook is then silenced, this one too (seen, with `BASH_ENV`). Nothing in
the managed layer closes that. Of the same kind, and closed: the hook's
own program reads its command line before anything of the environment
(two variables turn the dispatcher's program into another one), and
takes the home from the system's list of users, not from `HOME`; and
since Codex takes a hook's rewriting of a call with no second look by
the other hooks, the pods of an entry under a deny rule run the managed
hooks only (`allow_managed_hooks_only`: a hook in a home of the
session's choosing, trusted by its flag, does not run there: seen). The platform's own start of a Codex
passes none of these on, whatever its caller's environment holds
(`child-harness`, and a job's and a session's own start, slices B4
and B3a, through `harness.CodexEnviron`),
and nothing of the platform's sets them, which `scripts/test.sh` holds:
the hold is not undone by the platform itself. The hook therefore holds the honest
path and a model that does not set out to defeat it, which is what the
first harness's deny rules hold for an entry with a free shell: they
are in the home's settings, which that shell can edit before it starts
a harness of its own. For such an entry the two are equal, and slice B5
takes the entry under a deny rule off the list. For an entry whose
shell is not free (slice C4) the same way in has to be closed by what
its commands are held to: C4 found that it is (below).

**The layer under the hook** is Codex's own command rules, tried as
this decision said: a forbidden prefix in root's requirements (`[rules]
prefix_rules`) is held with approvals bypassed, and with the hook
silenced, on a denied command alone and in a list (`cd x && git push`),
by Codex's own parser; a line that parser does not read (one with a
redirection) passes it (seen). The chart writes one for each deny of a
command by its first words (`Bash(git push *)`, `Bash(git push:*)`). It
narrows the limit above for those rules and is not relied on.

**What is not held, and what it costs.** A rule on files is held on
paths as they are written (from the call's directory and each a `cd` of
the line names, with `~`, `~name`, `~+`, `$HOME` and `$PWD` at a path's
beginning however quoted, also after the `=` of `of=PATH` or
`--file=PATH` (`~+` and `~name` there too), links followed in the path and in the rule, a
directory a rule names the files of; a line with more directories than
are held is refused; Codex's patch program named on a line of the
shell, `apply_patch`, is held to the rules on writing by the files its
patch names, and refused where they cannot be told): not a path that
begins with anything else the shell works out (another variable, a
pattern, the home said otherwise: `${HOME:-/x}`, `${HOME%/}`), not a
directory above, not what a program other than the common ones reads. A hooks file that does not read is a warning to Codex, and
the session then runs with no hook: the file is the image's, root's,
and `scripts/test.sh` reads it. A shell call that names additional
permissions with a path that is not whole is not shown to any hook; in
bypass Codex rejects it, with a line no rule is about as well (seen). And an entry under a deny rule has a
poorer shell on Codex: with the shell that is typed into off, each
command is one call with no terminal, and a call that says no time of
its own is given ten seconds (read from the release's source).

**What B5 lays.** The image: the hook first on `PreToolUse` for every
tool, and requirements that keep the hooks on. The chart, for every
agent's pod: its deny rules as the hook reads them
(`/etc/codex/permit.json`, from a ConfigMap, root's and read-only in the
pod, on no volume of the session; empty where it has none; the hook
refuses every call where the file is missing or holds a rule it cannot
translate); and for an entry with a free shell under a deny rule,
requirements of its own over the image's (the shell that is typed
into off, the hosted search off where a rule denies fetching, the
managed hooks alone, the denied commands' first words as Codex's own
rules). A rule's translation is the
seam's (`permit.rules`): a tool it does not name fails the render of an
entry that names a Codex tier, and in any other pod `child-harness`
refuses a Codex child with that reason. The session's record is told
how far a rule on files or fetching is held (`child-harness` says it at
a child's start; a job's own start and a session's say it in the run's
log: `harness.Permit.Notes`).

**What slice C4 holds.** A restricted entry (`tools: memory`, or a map)
on a Codex tier runs in bypass under the same hook, which reads an
allowance beside the rules (`restricted` in `/etc/codex/permit.json`,
laid by the chart from the entry's `tools:`, with the requirements of
an entry under a deny rule: the typed shell, the hosted search and the
session's own hooks off) and refuses every call it does not name,
saying why and what the entry may do; the session is told the same at
its start by the hook (`SessionStart`), in place of the first harness's
flag. What it names:

- *Commands*: the memory's that read and write entries through its
  service (`recall`, `get`, `note`, `flag`, `record`, and the
  consolidation's `consolidate`, `add`, `supersede`, `retire`, `relabel`;
  not those that read a file or directory they are named, run a harness
  or are a hook's; the first harness's `cmem *` was wider, and C7
  narrowed it to these), `cmem routine-result` always,
  a map's `run` and `commands` by their first words, and for messages
  `dispatcher peers`, `send`, `reply`, `inbox` and `message` (not the
  whole client, whose `run` and `slot run` start other commands; the
  first harness, which allowed `dispatcher *` as ADR 0061 has it, is
  narrowed to the same five here, in `cmem routine`'s allowed tools). A line is read
  both as bash and as dash (the model may name either as the shell), and
  every simple command in it must be named; a line with anything the
  shell works out (a variable but the home at a path's beginning, a
  substitution, a pattern, braces, a here document whose body expands),
  an assignment, a loop, a function, a `case`, a `[[ ]]` test or an
  arithmetic command, or a command named by a path is refused: a loop's
  name, a case's word and a test's arithmetic set a variable (`PWD`,
  `CDPATH`, `PATH`, `HOME`) with no `NAME=value`, and a loop or a function
  runs a `cd` more often than it is written (its first hard review).
  In the dash reading `&>` is `&` and then `>`, a command in the
  background and a new one; a descriptor after `>&` or `<&` is digits
  (`1-2` is a file; `-1`, which bash reads as a closing and then a
  word, or a comment in `>&-#`, is refused since the fixes' hard review); a word with `=~` or `:~`, which bash may take for the home, is
  worked out, a line carried on inside it too (its second and third
  reviews). Its second hard review found lines the shells read
  otherwise than the hold did; for each the hold takes the safer rule,
  refusing what it cannot read exactly as bash, bash as sh and dash all
  read it, rather than modelling each shell: a line carried on right
  next to an operator with no blank on its other side (the shells take
  it out before they read the operator: `<<\` and `-E` on the next line
  is `<<-E`, `(\` and `(` is bash's `((`, and a number then `\` and `>`
  makes the number a descriptor); a number of more than one digit right
  before a redirection (a descriptor to bash where an int holds it, a
  word to dash); a quoted word after `>&` or `<&` (to bash a quoted `-`
  names a file and a quoted number is a descriptor; dash refuses both).
  The hard review of these fixes found four more of the same kind, refused
  alike: a word right after `>&-` or `<&-` (bash closes the descriptor
  and reads `#...` there as a comment, hiding the next line's command;
  dash refuses it), a here document's end word holding a new line (bash
  takes the lines for one word, dash ends the body at the first), and a
  line carried on in the body of a here document whose end word is not
  quoted (bash joins it before it looks for the end word, dash after),
  and under `<<-` an end word that begins with a tab or is empty (bash
  matches the line as written, dash with its tabs taken off).
  These seven are the reader's, so a deny rule's hold refuses them too
  (`>& "file"` with a quoted name among them: say `> "file" 2>&1`).
  The restricted hold alone refuses `time` wherever it stands (a
  program to dash, to bash after a pipe, and one that runs others), an
  unquoted `$PWD` (split at blanks and matched as a pattern; `"$PWD"`
  is not), an unquoted `$HOME` where the home's name holds a blank or a
  pattern's character, and a `printf` format with a conversion other
  than those that print (`%s %b %c %d %i %o %u %x %X %e %E %f %F %g %G
  %a %A %q`, with their flags): bash's `%n` stores a count in the
  variable its argument names (`PATH`, `HOME`, `CDPATH`, or one the
  memory's commands read, as `CMEM_ROUTINE_RESULT`), and an escape that
  makes a `%` (`\045`) makes no conversion. A login shell (`bash -lc`,
  Codex's own call) reads the home's profiles: a directory for writing
  that held the home would let the patch tool write one, and the chart
  gives an entry none today. Codex finds `sh` by the session's PATH: where that is bash
  under the name sh (bash in its POSIX mode, as a home's nix profile
  gives it), it reads a line as bash does but for fewer expansions and
  aliases, which only the image's and the home's profiles could define,
  and a restricted line cannot write either. A deny rule's hold (B5) reads a line as
  bash alone, but for a script a shell is given: `echo &>/dev/null git
  push`, run by sh, is a contrivance that hold does not see, within the
  honest path it is said to hold.
- *Reading*: the known reading programs (`cat`, `head`, `tail`, `wc`,
  `nl`, `ls`, `grep`, `rg`, `sort`, `uniq`, `cut`, `tr`, `stat`, `find`
  without its acting tests, `sed` only as `sed -n 'A,Bp'`), each flag
  known (an unknown one refuses the line), every path inside a `read:`
  directory, a directory for writing, the installation's definition, or
  the skills (`/etc/agent/skills`, `/tmp/agent-skills`, which Codex's
  home links to). A path is followed as the kernel follows it: links
  where they stand, `..` after them, nothing through `/proc` (whose
  `self` is the hook's). A relative path must be inside from the call's
  directory and from every directory a `cd` of the line names, since
  the hook cannot tell which the shell is in; a `cd` is followed both by
  the words (bash's `-L`: `..` after a link goes back where the link
  stands) and by the links. `ls` and `stat` take `-` as a name.
- *Writing*: only with the patch tool, inside the directories for
  writing (held both as Codex joins it, its `..` taken by the words
  before any link, and as the kernel follows it; a path that begins with
  `~`, which Codex does not take for the home, or one given the patch
  tool or the viewer with a control
  character, which Codex takes out before it joins the path, or a blank
  after the patch line's colon, which it keeps, is refused; so it is
  under B5's rules on files) (none for `tools: memory`; the chart gives a map none today),
  and redirections into them; to `/dev/null` anywhere.
- *Other tools*: an MCP tool the map names, by Codex's name for it; the
  viewer on a readable path; the plan and the goals. The rest (image
  generation, agents, fetching, MCP resources) is refused.

The way past the hook B5 wrote down, a session that sets the
environment of a Codex it starts (`BASH_ENV`, `ENV`, `SHELL`, `HOME`),
is not within such an entry's commands: no assignment, `env` or
`export` is named, no command it names starts a Codex, the platform's
own start passes none of these on, and a file such a variable could
name is written only through the patch tool or a redirection inside
the directories for writing. `child-harness` from such a pod starts a
Codex held alike (above). Tried against the pinned release in a trial
(`check-codex-permit.sh`, its restricted job, against the stand-in): the
limits told; the memory, a named command, reading (with a `cd` and a
pipe) and a skill through Codex's home run; a file outside, `ls ../..`,
a read outside after one inside, a search outside, a substitution,
`/proc`, `..` after a `cd`, a nested shell and a patch refused, the
model told why, the next call running; a Codex with another home and
the hooks switched off held alike; `child-harness` refusing `-c` and
its child held. `check-improve.sh`'s Codex column asks the hook of the surveyor's
allowance as a trial's chart lays it. The restricted part of
`check-skills.sh` runs on the real model with that column's other
parts, and `check-trial-agents.sh`'s first part, a routine, is C7's
(decision 11).

**How each kind of rule is translated.** Codex has a shell and a patch
tool where the first harness has tools of its own for reading,
searching, editing and fetching. A rule about a tool Codex lacks is
therefore not met by the tool's absence:

- A rule on a command (`Bash(...)`, a map's commands and prefixes): the
  same rule, on each simple command of the line.
- A rule on an MCP tool: the same, by Codex's name for the tool.
- File access in an entry whose shell is not free (a map's `read:` and
  its directories for writing, `tools: memory`): the shell is allowed a
  short list of reading programs whose arguments the evaluator knows,
  and only with every path argument and redirection inside the
  directories, links and `..` resolved; a glob or a substitution in a
  path is refused; the patch tool is held to the directories for
  writing. Everything else of the shell is denied as a command not
  allowed.
- A deny on file access or on fetching in an entry whose shell is free
  (`tools: all` with a `Read(...)`, `Edit(...)` or `WebFetch` deny): held
  on the patch tool's paths, on the known reading programs' arguments
  and on the fetching tool Codex has, and said on the session's record
  to be held no further. A free shell reads what the pod can read, on
  either harness; an entry for which such a rule is the only hold does
  not belong on a harness without a sandbox, and A7's sandbox is the
  hold it waits for.
- A rule in a shape the seam cannot translate fails the render for an
  entry that can start on Codex.

**`child-harness` on a Codex tier.** From a pod whose effective mode is
bypass: a Codex in bypass, under the hook with the pod's deny rules
where it has any (B5). From any other pod, whichever harness its
session is on: from a restricted pod (C4), a Codex under the managed
hook with the pod's allowance, given nothing beyond its prompt but
`--json`, `--ephemeral`, `--skip-git-repo-check` and `--color` (no
`-c`, profile, image or output file: what the seam says of the tier,
`dispatcher harness child`, carries `restricted` for it); and from
a pod in `auto`, refused unless the sandbox starts or the entry releases
that tier. The pod's effective mode is read as this decision defines it
(the chart's default where the entry names none), not from the variable
`child-harness` reads today, which is unset, and so taken for bypass,
in a standing agent's pod and in a restricted one. (Slice B1: the chart gives every agent pod its entry's effective mode
and the tiers it releases, `AGENT_EFFECTIVE_MODE` and
`AGENT_MODE_RELEASED`. A session can set those in its own shell, as it
can the first harness's variable, so they refuse the honest path with
the reason. The hold is root's: the pods of an entry with a free shell
(not restricted) whose effective mode is not bypass and that releases
no tier get `/etc/codex/requirements.toml` with `allow_local = false`,
under which Codex starts no session at all, as
`disableBypassPermissionsMode` holds the first harness in a job not in
bypass. (B1 refused an entry under a deny rule the same way; from B5
the managed hook holds the rule, and such an entry's pods get
requirements of their own instead, below.) The release is the entry's, not a session's: an
entry in auto releasing one tier has no hold, and a session of its on
another tier can run Codex in bypass from its shell; a standing pod
cannot differ by session, and a session's Job could be held by its tier
later. The hold is Codex's own check, on the client: it assumes the
workspace's cloud requirements, which are read above this file, set no
`allow_local`, and it does not stop another client, or a Codex built
without the check, speaking to the backend through the proxy.)
`check-lead-tasks.sh` part 8 gets the case of a lead on the first
harness starting a Codex child.

**`noModelFallback`** has nothing to forbid on Codex, which is not
known to change a session's model by itself; the meter's record of the
model that answered (decision 3) is the check on that belief.

Options weighed for restricted agents. *Keep them on the first harness
for good*: simple, and then not every task runs on either. *Codex's own
command rules* (`execpolicy`): its own parser of commands, and it rules
on commands alone, and whether it holds with approvals bypassed is not
known; slice B5 tries it as a second layer, not the first. *A shell and
a path that hold only the allowed programs*: a second image per entry.
*A sandbox that only reads*, for the rules on files: the better hold,
and it waits on A7. For auto mode, *a reviewer of the platform's own
behind the hook*: a model asked on every command by a component the
platform would have to write and tune; not before the sandbox has been
tried.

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

Slice C5 built it (`internal/harness/plugins.go`, through `dispatcher
harness codex-home`) and tried it on Codex 0.177.4 against the stand-in
(`check-attended.sh`, its plugin part, Codex column). What it settled on
the way, each reversible:

- **Which plugins.** Those the entry names (`AGENT_PLUGINS`), as the
  first harness's `installed_plugins.json` records them; not others a
  home has installed by hand. One the entry names that is not installed
  is already said by set-up. Codex's home is laid out after the plugins
  are installed (`agent_setup`), at every start that lays it out (a
  pod's, a standing session's, `child-harness`).
- **The names.** The names given on Codex are made of the entry's name
  for the plugin (before `@`), never its manifest's, each word held to
  letters, digits, `.`, `_` and `-`. A skill (`skills/NAME/SKILL.md`,
  and the paths the manifest's `skills` adds) is linked into
  `$CODEX_HOME/skills` as `PLUGIN:NAME`. Codex, following the link, finds the plugin's manifest
  beside the skill and names it `PLUGIN:SKILL` itself, as the first
  harness does (tried: a copy of the same skill is named `SKILL` alone).
  An MCP server (`.mcp.json`, and the manifest's `mcpServers`: a file,
  files or the servers) is written as `plugin_PLUGIN_SERVER`, so that its
  tools are `mcp__plugin_PLUGIN_SERVER__TOOL` on either harness and a
  deny rule on one by name is held on both. `${CLAUDE_PLUGIN_ROOT}` is
  put in, and given in a server's environment; any other `${VAR}` is
  left as written, as in an entry's own servers, and said in the pod's
  log (the first harness fills it from its environment). An entry's own
  server keeps a name a plugin's would take, and of two servers or skills
  that are one name on Codex the first is given. A path, a skill or a
  file of servers that is outside the plugin, links followed, is not
  read, and a plugin installed outside the plugins' directory is not
  given.
- **Whose links.** Ours are the links into the plugins' directory
  (`~/.claude/plugins`), taken away when the entry no longer names their
  plugin and moved to a new version's directory; a skill of the home's
  own (or the installation's) by that name keeps it, the plugin's said.
- **What is said.** Of a plugin with hooks, commands, agents, output
  styles or LSP servers, `codex-home` says which it goes without; a task
  session's supervisor on Codex puts that on the session's record beside
  the plugins that could not be installed (`PLUGIN's hooks (not on
  Codex)`), and `dispatcher attach` says it; so too a server or a skill
  of the plugin's that Codex is not given (another has its name, or
  Codex has no such transport: `MCP server NAME`, `skill NAME`). What a
  plugin's files say is said on one line each, so that no line of them
  is taken for one of set-up's own. A record of installed plugins that
  does not read leaves the links of the last start as they were. A standing session or a
  child on Codex is given the same parts and has it said in its pod's
  log only, as a plugin that could not be installed is today.
- **The check's evidence.** The stand-in counts the skills Codex's
  requests list for the model (`/stand-in/seen`, `skills`, read from
  Codex's skills' instructions); the plugin's server
  (`scripts/mcp-stand-in.py`) notes in the pod when it is started and
  each call of its tool, which the stand-in's script asks Codex for by
  the tool's name.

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

Slice B4 built it for unrestricted jobs and tried it on Codex 0.177.4
against the stand-in (`check-trial-messages.sh`, `check-run-report.sh`,
`check-queue.sh`, Codex columns). What it settled on the way, each
reversible:

- **The start.** `internal/harness` has the one start of a headless
  turn (`CodexExec`): `codex exec --json --skip-git-repo-check
  --dangerously-bypass-approvals-and-sandbox`, the tier's model and
  effort, `resume ID` to go on, the prompt on standard input; `TZ=UTC`
  in its environment (below). B3a's supervisor takes the same start.
- **The ladder as written.** The chart gives `cmem routine` the rungs'
  tier names (`CMEM_ROUTINE_LADDER`) beside their models, only when a
  rung is a Codex tier, so a rung knows its harness and effort. Every
  rung is asked of decision 1's list and decision 9's modes before the
  first attempt: a ladder with a rung refused does not start, said with
  the rung's name. The run's record names the harness and effort of its
  last attempt.
- **Message runs.** `agent-resume` asks `cmem turn --which`; on Codex
  (or refused there) it hands the run to `cmem turn --message`, which
  takes the message, runs the turn and answers it, failed with the
  reason where refused. A job pod keeps its Codex conversations under
  the conversations volume (`codex/`: the thread's id by the dispatcher's
  session, a lock, the scope), so a run goes on in its conversation
  after a restart. A conversation kept by the other harness is not
  continued: a new one is started and the model told so (decision 12).
- **The use.** `turn.completed`'s `usage` is the conversation's whole
  total, not the turn's: a run's use is that total less the
  conversation's before the run (from Codex's file of it), with its
  subagents' files added, in the kinds the records read for either
  harness (input not cached apart from cached; output with reasoning).
  A turn cut short has no `turn.completed`: its use is what the file
  holds, said as from the stream. Dollars are none; the meter bounds it.
- **The limit.** The exec stream has no code for the plan's limit
  (decision 8 expected `usage_limit_reached`): `turn.failed` says
  "You've hit your usage limit ... try again at 7:04 AM", or another
  day's date, in the process's zone. So Codex starts in UTC, and the
  limit and its reset are read from those words, by `cmem routine` and
  by the dispatcher's reading of a limit (ADR 0067).
- **A queue item** on a Codex tier runs, for an agent whose runs are
  jobs (B4) or tasks (B3b).

Slice C7 took the restricted routine off decision 1's list: a restricted
routine's rung on a Codex tier (the dreamer's, a surveyor's, any entry's
held to named tools) is a `codex exec` attempt in bypass under the
managed hook, held to its allowance as a restricted agent is (C4), and
refused where the pod's rules say nothing of one. What it settled, each
reversible:

- **The dreamer's pods.** The dreamer is no entry of `agents`, so the
  chart lays its allowance under a key of its own: `_dreamer.json` of the
  rules' ConfigMap (the installation's deny rules, and what `cmem
  routine` gives its first harness from the dreamer's pod: the memory's
  commands, messages where it is a party to them, `dreamer.commands`,
  `dreamer.mcpTools`, the definitions where `dreamer.definitions`, the
  skills), and `_dreamer.toml` of the requirements' (as a restricted
  entry's: the typed shell, the hosted search and the session's own hooks
  off), both mounted root's in its pods, a session's pods too (its
  template is the dreamer's CronJob). Its pods say its effective mode
  (`dontAsk`), and its ladders as written where a rung is a Codex tier
  (`CMEM_ROUTINE_LADDER`, and `CMEM_ROUTINE_LADDER_NAME` for a routine's
  own, which `run-routine` hands on); its effort is checked in the words
  of its first tier's harness. A dreamer with `lifecycle: sessions` whose
  ladders (`models`, `modelsFor`) are on two harnesses fails the render,
  named, as an entry's does (decision 8), and a routine with a ladder of
  its own runs its session on that ladder's tier's harness, not the
  entry's first tier's.
- **The first harness's memory rule** is narrowed with it: `cmem
  routine` gives a restricted routine `Bash(cmem SUB)` and `Bash(cmem SUB
  *)` for the memory's commands the hook allows on Codex
  (`harness.MemoryCommands`: `recall`, `get`, `note`, `flag`, `record`,
  `consolidate`, `add`, `supersede`, `retire`, `relabel`), and `cmem
  routine-result` in a routine's run, in place of `Bash(cmem *)`, and
  tells it so; the commands that read a file or directory they are
  named, run a harness or are a hook's are refused on both. A test holds
  the first harness's rules to what the hook lets through.
- **Its directory.** A restricted attempt on Codex begins in an empty
  directory of its own, as on the first harness, so that it reads no
  project's instructions and a relative path is outside what it may read;
  a session's attempt in the session's directory, which its later turns
  resume in.
- **Where no pod holds Codex** (C7's `consolidate.sh` and the transfer
  benchmark's `consolidate`): a person's machine and the benchmark's
  trial pod, whose entry has every tool, have no managed hold. `cmem
  routine --flags --harness codex --rules FILE` holds a `codex exec` in
  bypass as the dreamer is held in its pod: it writes the allowance to
  FILE from the same environment and the same reckoning as the first
  harness's flags (`restrictedLimits`; M8's test holds that what one
  allows the other does), and prints the flags that give the session
  `dispatcher hook codex --permit --rules FILE`, by its whole path, as
  its own `SessionStart` and `PreToolUse` hooks (`-c hooks.*`, blocking
  where it fails), with `--dangerously-bypass-hook-trust` (Codex 0.177.4
  runs a hook given on its command line no other way), and what passes
  no hook off: `web_search="disabled"`, and
  `features.unified_exec_tty=false` in place of `unified_exec=false`,
  which 0.177.4 turns back on in any layer but managed requirements
  (seen: `write_stdin` still offered); with no terminal, `write_stdin`
  is refused all but an interrupt (seen: `exec_command` offered without
  `tty`). What it does not have of a held pod:
  `allow_managed_hooks_only`, a requirement, so a home's own hooks run
  beside the hold, and on a person's machine they are that person's.
  `consolidate.sh` on the first harness gives the restricted flags (the
  memory's commands alone, where it gave `Bash(cmem *)`), in an empty
  directory and with only the project's settings (`--setting-sources
  project`), so that the user's own allow rules do not widen them. The
  benchmark's probes on Codex are sessions of the arm `cmem_hook` on the
  same harness; the row is run with `--no-probes`, since it is about the
  consolidating session, and the probes are about retrieval. Tried
  against the pinned release in a trial's pod, against the stand-in
  (`consolidate.sh --harness codex`): told its limits at its start;
  `cmem consolidate entries` and a definition read; `/etc/passwd`, `sh
  -c`, `cmem import` and a redirection outside refused by the hook. The
  benchmark's real-model run (gpt-6-luna, `--no-probes`) started held
  (told its limits) but its one request was refused by the
  installation's meter for trials (4.0M of 4.0M weighted tokens in 24h):
  the row's real-model result is still to run.
- **What the reviews found, settled:** where root's requirements run the
  managed hooks alone (`allow_managed_hooks_only`, any held pod's), Codex
  drops a hook given by `-c` with no word, so `cmem routine --flags
  --harness codex` refuses there rather than give flags that hold
  nothing; `consolidate.sh` asks the hook about a line it must refuse
  before Codex starts, so a `dispatcher` with no permit hook is found
  out. A dreamer on a Codex tier under an installation's deny rule the
  seam cannot translate fails the render, as an entry does. A job's
  questions for the owner go from this run's conversation of the first
  harness, and from none where the run ended on Codex (a job's run on
  Codex keeps no conversation to resume), which the message says.
  `agent-resume`'s rule for an older `cmem` is the memory's commands, not
  `Bash(cmem *)`.
- **Tried:** `check-session-schedule.sh`'s dreamer part, Codex column,
  against the stand-in: the dreamer on a Codex tier of the trial runs
  consolidate and then distill as sessions, its runs on Codex, and a
  follow-up to its session, scripted, is refused a line that reads a file
  outside what it may read and runs the memory's command and a message
  after it; the same follow-up is the part's on the first harness too.
  `check-trial-agents.sh`'s first part, the surveyor held to one command
  started by a rule, on the real model on Codex, is still to run: the
  installation's meter for trials was spent when C7 was built.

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
- **By rule, later** (slice C8): a tier may name the tier that takes its
  work when its provider refuses (`tiers.work.else: work-codex`). The
  rule moves a task when every account of its provider is refused past
  the task's next wake, or its turn was cut the five times of ADR 0080,
  and starts new work of that tier on the other while that lasts; each
  act is recorded and the owner told in a line. An `else` is written in
  the installation's definition and is the owner's word for that tier:
  nothing else makes the rule send work anywhere, and the evaluation's
  report says where an `else` names a tier it did not find eligible.
  Until the rule is built the move is made by hand.
- **The owner's conversations** are not moved. He may open a new one on
  a Codex tier.

Slice C1 built it and took the list's `across` row off. It tried it on
Codex 0.177.4 and the first harness against the stand-in (the part
`across` of `check-session-life.sh`, Codex column; the digest's reader
on a conversation recorded from each harness, in
`internal/harness/testdata`). What it settled on the way (each
reversible):

- **The tier is resolved as it is named.** The hand-over keeps the
  tier's model, effort and harness as they are when named, and the
  harness of the session before (`tier`, `model`, `effort`,
  `harness_name`, `before` on the hand-over and its event, `across`
  where they differ):
  a task held at a limit goes on on that tier when it is given more, as
  ADR 0106 has a tier redefined later change no work already made. The
  task's own model, effort, tier and harness become the tier's, so that
  a child that inherits, and a session started again from the record,
  take them. A task that ran on the strongest model and goes on below it
  keeps `ran_strong`, which the counts of work made on the strongest
  model (a task's children, the grants' daily counts) read with its
  model: a move down does not give a maker its place back.
- **Refused before the session ends**, so that nothing is left between
  two sessions: a tier the installation has not; a kind of start not
  built on its harness (decision 1's list, `task-session` and, for an
  attended agent, `attended`); a tier the agent's pods would not run
  (decision 9's modes, asked of the runner from the entry's job
  template, `records.Admitter`, on the harness the dispatcher's tiers
  give); and the strongest model's tier, named by
  anyone but the owner or his machine for a task not on it already: a
  session does not raise its own task there, as a child would need a
  grant to be, and its way to the strongest is a decision child. A
  routine's task is refused a tier: its session's first turn runs the
  routine on the entry's own ladder of models, whose rungs cross
  providers by themselves. Two checks stay the pod's, where the
  dispatcher cannot know: whether its file of the entry's deny rules
  reads (B5), which the render already holds to a rule the seam can
  translate, and a job template whose tiers differ from the
  dispatcher's; where either refuses, the next session fails at its
  start, its task is escalated, and it is moved back.
- **Who moves.** The owner, his machine, the session of the task's
  parent (the session that made a child) and the session that made an
  agent's top-level task, as for a cancel; the task's own session is
  told to hand over instead. A decision child is moved by the owner
  alone. A move says why, in one line, which the next session and the
  record are given.
- **What a move does with the task.** Its live session ends (its pod
  stopped, which ends a turn that runs), and the next starts on the volume
  as a hand-over's does. The task goes on open: an escalation after its
  turns failed, or a wait for a limit's reset, was that session's. A task
  its budget or deadline holds is held, as a hand-over at the limit is,
  the tier kept for when it is given more (`held_at` on the hand-over
  says which limit, so that an ancestor's extension lets it go on as it
  does a hand-over at that limit, whose `why` is the limit). A move of a
  session in no pod (its turns failed and its pod ended, or it is
  suspended) is not one pod swapped for another: with no room for the
  agent, the next waits for room, the hand-over open, in its agent's
  order (ADR 0145). A move by a session counts with the hand-overs
  toward their cap and is held at it, as they are; the owner's is not
  held, and his word starts the count again, as his extension does. A
  task with no live session (its first not started, or its last handed
  over and the next not started) is refused. The next pod takes the
  volume once the old pod is stopped, as after a turn cut at a limit.
- **What the platform's hand-over carries.** Its records: the task's
  latest progress lines (the record now keeps twenty, `progress_lines`;
  only the last was kept before), the state and wait the task had (it
  goes on open, so what it waited on is said), the last hand-over (cut
  at 16 KiB: moves one after another nest), and how the session's last
  turn failed; 32 KiB at most; the brief is given beside it, as to every
  session of the task. What the volume holds is read by the next
  session's pod, which has the volume, the session before having left
  it: so git is not let run anything that volume names. A repository
  whose own configuration (local and worktree files, with what they
  include) has a key under which git may run a program (filters, gpg,
  drivers, includes, submodules, any program, command, helper, editor or
  pager) is named and not read; in the others, three levels down at
  most, six at most, git's status, its stashes and the commits on its
  branches no remote has, git run with hooks, fsmonitor, signatures and
  attributes files set off on its command line, no user's or system's
  configuration and an environment of its own (not the pod's tokens),
  each command killed with its process group after ten seconds and the
  whole read after thirty; the entries in no repository; each line cut
  at 200 bytes and the whole at 16 KiB. And the digest, the last five
  texts the session before wrote in its main conversation (two
  kilobytes each at most, cut in the middle), read from its file by
  `harness.LastSaid`, which reads either harness's (not a subagent's,
  nor the harness's own words of an API error or a limit, which fill a
  conversation whose model does not answer; a compressed Codex file is
  named, not read), and the prompt it was given last (for a session
  whose turns failed, the message or the child's end that no turn acted
  on); where the session moved from said nothing (moved again before
  its provider answered), the last session before it that did is read
  too. The children of the task, as the dispatcher has them, follow it
  in the first prompt, as a session's own hand-over lists them. It is
  written once beside the hand-over
  (`/session/handovers/N-FROM.made.md`), so that a first turn tried
  again is given the same; the session before could have written one
  there, which is the trust its hand-over has.
- **The next session is told** it was moved and on which harness it runs,
  the tier the hand-over named, and that the session before ran on the
  other harness, whose conversation it does not continue; the history
  (ADR 0101) names that conversation's file.
- **The check's part runs in the Codex column only**: it needs both
  harnesses in one trial, which `TRIAL_HARNESS=codex` gives, and it is
  the same part for both; the first harness's column is as it was.
  `LIFE_PARTS=across` runs it alone. The first provider's refusal is the
  stand-in's own weekly limit of the model (`7d_haiku`), Codex's the
  plan's five-hour window: each refuses one harness alone.
- **Not built here:** the rule that moves a task by itself (C8); naming
  another tier for a task with no live session (one held after a
  hand-over, or whose first session has not started), which C8 will
  want; a session in an owner's terminal (C3) is moved as any other, its
  person left at a pod that has ended. The check moves idle sessions
  only: a move in a turn, at a limit, of a suspended session or during a
  storage step are tried by the records' and the runner's tests.

Slice C8 built the rule (2026-12-15) and tried it in a trial with both
harnesses, two made-up accounts of the first provider and the stand-in
(`scripts/check-fallback.sh`, a row of Codex alone: it needs both
harnesses in one trial). What it settled on the way, each reversible:

- **The else** is `tiers.NAME.else`, another tier of the installation's
  on the other harness: one the render and `modeltier.Parse` know, not
  itself, not on the same harness (a tier of the same provider would meet
  the same refusal). Both ways may be written; the rule follows one step,
  never an else's else.
- **"Past the task's next wake"** is read as the wake its session waits
  for now: a session whose last turn failed (whatever the failure) and
  that is not in a turn again is moved when every account of its
  provider refuses the tier's model until after the wake Revive would
  make for that failed turn were no limit holding it (two minutes after
  the first failure, longer after each try). A refusal that says no
  reset moves nothing, as it holds nothing in the admission rule. A
  session idle on a child, an answer or a timed message is not moved
  ahead of its wake: when that wake's turn is refused, it is. So a
  refusal that ends within the retries' wait moves nothing, and one
  that lasts moves the task at once rather than at its reset.
- **"Cut the five times of ADR 0080"**: ADR 0080's count is a standing
  session's; a task's session whose turn fails is woken again by Revive
  (`Retries`, three) and then escalated. The rule moves such a task where
  Revive would escalate it, when each failure was a cut (`turn_cuts` on
  the session counts them in a row; any other failure, and a good turn,
  make it none): an error of the model's API, not a limit (Codex's code,
  the first harness's result beginning `API Error`), of the provider's
  not answering: a server's error, overload, a connection or stream cut
  (`API Error: 5xx`, `408`; Codex's connection, stream and server codes).
  Not the task's own (a prompt too long, a bad request, a refused
  credential: a 4xx), not a rate refused (429: the refusal reading and the
  switches are for those), not the platform's own refusal (the egress
  proxy's words, its 402, Codex's `inference_hook_denied`); those escalate
  as before. Its provider need not refuse; the else's must not.
- **Every account** of the first provider is every account the log knows,
  the one held and those the bindings may place a session of the model on,
  where that is two or more (the meter's switch and bindings send work to
  any of them), else the one held; each refuses by its latest reading of
  the model (a dated name the same; every reading that names the account
  counts, one taken before the meter moved its hold to it too, and one
  that names none counts for the account held since a recorded change of
  hold, and for no account where none is recorded; the
  meter's probe of an account it does not hold says its answer's status,
  as an agent's call's reading does, so that its refusal is not taken for
  an answer on extra usage), or a refusal of a window every model
  shares with no answer of the account after it, until a time to come and
  not answered on extra usage, as the admission rule has it (a model
  answered on extra usage is held by the admission rule and not moved by
  this one: that usage is the owner's money to spend or not). An account
  with no reading of the model answers: nothing moves while one may. In
  the manual mode an account the owner does not hold is counted too, so
  the rule waits for his switch there. Codex's account refuses by its
  plan's latest reading (slice C6).
- **The move** is the move of slice C1, made by `dispatcher`
  (`records.MoveByRule`): the owner's word, so it may name the strongest
  model's tier. Not a decision child: it was put on the strongest model to
  decide, and the else's model deciding in its place is not the tier's
  work done elsewhere; it waits for the reset (only the owner moves it).
  Its moves count toward the hand-overs' cap as a session's do, and at the
  cap, or where a budget or deadline would hold the next session, the
  rule's move is refused before anything ends: the session lives and
  waits for the reset, so work sent back and forth by refusals that
  alternate stops where it is. Its hand-over and event say `rule`, and its
  reason the refusal's. A task the owner moved by hand to a tier with an
  else is moved again when that tier's provider refuses: the else is his
  word for the tier, not for the task. The owner's line says what came of
  the move: a session on the else, one waiting for room, or none (its
  start failed and the task was escalated). The records check, in the move's own transaction, that the
  session is still of the tier whose else is named and its turn still
  failed, not in a turn, nobody at its terminal and no follow-up on.
- **New work** is a task whose first session is to be made: its tier (the
  one asked, else its agent's, where it names no model) is changed to the
  else before that session is made (`records.StartOnElse`,
  `lifecycle.task.fallback`; the task's model, effort, tier and harness,
  as a hand-over to a tier changes them). The admission rule judges a
  session's start and wakes on the session's own tier (its profile's),
  not its class's, so a session on the else is judged on the else's
  provider. A task whose first
  session was made before the refusal (one waiting for its start's place)
  is not moved: it starts when its own provider admits it. A queue item
  for an agent whose runs are not tasks, a job's ladder and a routine's
  task are not the rule's: the ladders cross providers by themselves.
- **Where the records refuse** (the agent's pods would not run the
  else's harness, a kind of start not built there, the cap) the work stays
  where it was, and `fallback.held` is recorded once for the task and the
  else. The owner is told each act in a line from the dispatcher; a
  refusal that keeps on is told once per task, by its act.
- **Known limits**, from the hard review of the slice, left for a later
  slice: the owner's queue judges an item on its own tier's provider, so
  its items wait out a refusal rather than start on the else (only tasks
  made directly, children and a message's tasks start there); a new task
  is put on the else before it is known to have room, and keeps that tier
  when room comes after the refusal has ended; nothing stops the rule
  sending work to an else that is itself broken but not refusing; any
  refusal past the next wake moves, however near its reset; the first
  provider's refusal is read from the latest readings the log keeps per
  account; a session's start judged on the first provider is judged on
  its class's ladder's model; Revive's tries count wakes for lost
  messages too, so a session so woken may be escalated before its fourth
  cut; and a move to an else with no room ends the live session for a
  hand-over that waits for room there (the owner is told so).
- **Back** is by hand, as decision 12 says: when the refusal ends, a moved
  task stays on the else and new work goes to its own tier again.

### 13. Equal is a matrix of checks

Parity is the matrix below passing for both harnesses, by one command,
and nothing else. A check that tries a real harness takes the harness
from its environment; what applies to one harness only is listed here
with its reason.

### 14. Evaluations come after, and set the Codex tiers

Until the evaluation is run, an installation's Codex tiers name the
model Codex's catalogue gives by default, at the effort of the tier of
the same kind in Codex's own words (its highest where the first
harness's word has none), and are for the fallback and for the checks.
The evaluation below then proposes each one; a tier it proposes nothing
for stays as the installation had it.

### What the trial showed, and what is still to try

The decisions above write Codex's shapes as they are expected. Only the
first row was seen in ADR 0147's turns; the rest is from Codex's source
and documentation as the study before the trial read them, and the
slice named tries each before it builds on it. A shape that turns out
otherwise changes the slice, and this record if a decision rested on it.

| What | Standing | Tried in |
|---|---|---|
| Interception by the proxy; the placeholder that names no account; the renewal's grant; a WebSocket refused, then HTTP; the six hook events and their fields; `SessionStart`'s context taken; memory by `AGENTS.md` and the CLI; no sandbox in an unprivileged pod; `codex exec --json` with a prompt as its argument, its thread's id and each turn's use; the use in the stream's last `usage`; the standing headers on every answer | Seen (ADR 0147) | |
| What the open paths answer under a real sign-in (the account's settings, the plan's standing) | Seen (A3): both name the person; closed as decision 2 says | A3 |
| The standing headers' window minutes and resets; whether output counts reasoning; the `session-id` header; the shape of a refusal Codex takes as final; `usage_limit_reached` as the plan's refusal; a setting that skips the WebSocket under a plan's sign-in | Source, read again in A5 (Codex 0.177.4): `x-codex-{primary,secondary}-{used-percent,window-minutes,reset-at}`, a percent of 100 and Unix seconds; `output_tokens` holds the reasoning; `session-id`; 403 `inference_hook_denied` final; 429 `usage_limit_reached` with `resets_at` and `limit_window_minutes`, `plan_type` optional; no setting skips the WebSocket, and 426 makes HTTP at once. Tried against the stand-in in a trial (`check-trial-proxy.sh`, `check-proxy-reach.sh`), against the backend by `check-codex.sh` once A5 is deployed | A5 |
| `additionalContext` taken on the events after `SessionStart`; a blocked `Stop` made a new prompt, headless too; Codex's cut of long context turned off for a hook | Source | A6 |
| Managed hooks run with no trust asked (from `/etc/codex/hooks.json`, the system layer's; `managed_config.toml` above `-c` and a home's settings); skills read from `$CODEX_HOME/skills`; `[mcp_servers]`; a repository's `CLAUDE.md` by the fallback file names; `allow_local = false` in `/etc/codex/requirements.toml` refusing every session, bypass included | Seen (B1: `scripts/check-codex-config.sh`, against the stand-in) | |
| A message delivered at `PostToolUse`, and at a blocked `Stop` headless; `SessionEnd` at the end of `codex exec`; a hook given Codex's environment, and `shell_environment_policy` keeping a variable from its commands | Seen (B2: `check-trial-messages.sh`, Codex column, against the stand-in) | |
| `codex exec resume ID -` with the prompt on standard input; `turn.failed` for an error of the API and for the plan's limit, in words with no code; `turn.completed`'s use the conversation's whole; the conversation's file under `sessions/` by its id, with its directory, model and totals; a subagent's use in its own file | Seen (B4: the three checks above, Codex columns, against the stand-in) | |
| `PostCompact`, and `SessionStart` with `source: compact`; a failed request reported to a hook headless | Source | B3b |
| `codex exec resume ID -` with the prompt on standard input; the id recoverable from the conversation file; `turn.failed` for an error of the API, its code and the limit's reset in the conversation's file and not the stream | Seen (B3a: `check-session-runner.sh`, Codex column, against the stand-in) | |
| Codex's TUI in bypass as a standing session: `SessionStart` inside the first turn and not before; the hooks at a terminal; the empty prompt (`›` and a dim placeholder); a cut turn calling no hook, its end in the conversation carrying the error; the title thread's hooks with no `transcript_path`; a typed line (`agent-wake`) submitted as a prompt; `-m` and `-c model_reasoning_effort` above a home's saved default; skills listed and read at a typed prompt | Seen (C2: `check-session-model.sh`, `check-timed.sh`, `check-cut.sh`, `check-unheard.sh` at 72ea8a43, `check-skills.sh`'s standing part at 4d883642, `check-timed.sh`, `check-unheard.sh` and `check-lead-tasks.sh` (parts 5 and 6) again at 2939a277, Codex columns, against the stand-in; the first harness's columns pass at 72ea8a43, `check-unheard.sh` and `check-lead-tasks.sh` again at 2939a277) | |
| `codex resume ID PROMPT` at a terminal (the reopening at a pod's start) | Source; no check starts a standing pod again | C2 |
| A way to compact headless | Source | B3b |
| Codex's own asking at a terminal with no sandbox: `on-request` with full access asks only for a forced `rm` and `prompt` rules; `untrusted` retired; headless rejects at once; `PreToolUse` before the person, `PermissionRequest` between; root's requirements pin the policy; Plan mode holds nothing; a forced `rm` refused even in bypass | Seen (C3, against the stand-in; decision 9, "What slice C3 found") | |
| The five conditions of decision 9's hook: a deny honoured in bypass; the tools that pass `PreToolUse` and the five that do not; `onFailure: block` for a hook that fails; the hooks pinned on by requirements; a nested Codex under the managed layer. A hook run through the user's shell with the session's environment, which a session can use to silence it. `execpolicy` (requirements' `[rules]`) held with approvals bypassed on a command alone and in a list, not on a line with a redirection | Seen (B5: `scripts/check-codex-permit.sh`, against the stand-in; decision 9 has the answer) | |
| The sandbox in a pod with a user namespace of its own: it does not start there either; what it lacks is five calls the runtime's default seccomp profile refuses | Seen (ADR 0149) | |

## What stays with the first harness, and why

- **Choosing among several accounts, and sessions bound to accounts**
  (ADRs 0078, 0081, 0088, 0131): there is one Codex account. The records
  carry the provider; the rules are owed a Codex side when a second
  account is added.
- **A harness that changes its model by itself** (ADRs 0090, 0092):
  Codex is not known to. The meter's record stands in.
- **Auto mode**, until the sandbox starts in a pod, and **the other modes
  decision 9 refuses**, until a record says what each becomes.
- Restricted jobs, agents and routines (the dreamer, a surveyor, an
  answerer) start on Codex from slices C4 and C7: what decision 9's hook
  cannot hold (a session that sets the environment of a Codex it starts)
  is not within what their commands allow. Entries with a free shell under deny rules start on
  Codex from slice B5, held as far as the first harness holds them.
- **A plugin's hooks, commands and agents** (decision 10).
- **The import of the first harness's own memories** (`cmem import`),
  which is about that harness's files.
- **One conversation continued natively in the other harness**: not
  possible in either direction.
- **Sessions on the owner's own machine** (ADR 0049): the hooks install
  there from `adapters/codex` (slice C9); opening a session again there
  is not built for either harness.

## The check matrix

`scripts/check-parity.sh CONTEXT [claude|codex|both]` runs the rows below
and prints the table: for each check and harness `pass`, `fail`, `not
yet` (the check's Codex side is not built: exit 3 from the check), `part`
(the check has named parts, printed each with its own state, and some are
not `pass`) or `n/a` with the reason this record gives. It ends well only
when no cell and no part is `fail` or `not yet`. It is given what the
checks are given (`TRIAL_AGENT_BASE`, `TRIAL_MODEL`) in its environment
and passes them on. **Functionally equal means that command ends well for
`both`.** A row leaves the matrix, or becomes one harness's only, by a
change to this table in a record, not by a judgement at the time.

How a check takes its harness: `HARNESS=claude|codex` in its environment
(`claude` where unset), beside the `TRIAL_*` switches it already reads.
`scripts/trial.sh` takes it as `TRIAL_HARNESS`: the trial's agent image
gets the pinned Codex release beside the first harness (what
`TRIAL_CODEX` did for the trial of ADR 0147, which it replaces), the
trial's tiers name `harness: codex`, and its stand-in answers in the
shapes of that harness's API. A check that scripts the stand-in
(`stand-in: use Bash {...}`) keeps its script: the stand-in turns it into
a tool call of the shape the asking harness takes. Where a check reads
something of one harness's own (a prompt's glyph, a file under the
harness's home, a hook's name in the settings, a line of the stream), it
asks the harness seam (`dispatcher harness ...`, decision 4) and names no
harness itself. A check that needs a model (**M** below) reaches it on
Codex through the trial's own proxy, chained to the installation's meter
for trials, since a pod of a trial holds no sign-in.

"Tries" says what the check starts: **SI**, a real harness against the
stand-in, no model; **M**, a real harness against a model (the cheapest
unless said); **P**, the proxy or meter with `dispatcher stand-in ask`
and no harness; **none**, no harness and no provider.

### Checks with a Codex column

| Check | Tries | What the Codex column needs beyond the trial switch | Slice |
|---|---|---|---|
| `check-stand-in.sh` | M and SI | The stand-in's second shape; `stand-in compare` starts Codex against both and fails where the stand-in says what the backend does not | A4 |
| `check-trial-proxy.sh` | P | The meter's second provider: the credential put on, a pod that is no agent's refused, the standing from Codex's headers, a limit held, the renewed credential taken up, the model that answered recorded, a pod that names another pod's session refused; Codex's requests are asked with python3 from a pod of the agent's image (`TRIAL_AGENT_BASE`) | A5 |
| `check-proxy-reach.sh` | P | Its raw request in the second API's shape at the second route | A5 |
| `check-skills.sh` | M | Skills linked into Codex's home and loaded; the first-prompt wait asked of the seam. Parts: the files and a headless job (B1); a prompt typed into a standing session (C2); a restricted job (C4) | B1, C2, C4 |
| `check-trial-messages.sh` | SI | Message runs on Codex (`agent-resume`), `dispatcher hook codex` delivering between tool calls and at the end of a turn; a job with every tool under a deny rule of its entry's own refused the command in a line with another, and running a line no rule is about | B2, B4, B5 |
| `check-session-runner.sh` | SI | The supervisor's start, resume in a new pod, the id learned and kept, a registered command; a background process at the end of a turn refused, in the form Codex has one (that part with the gate, B3b) | B3a, B3b |
| `check-session-life.sh` | SI | Suspend, timed wake, a child, compaction counted, cold and restore with Codex's home on the volume, a hand-over; and a new part: a task moved across harnesses, both ways | B3b, C1 |
| `check-session-schedule.sh` | SI | A scheduled routine as a session; the dreamer's part when restricted routines hold | B3a, B4, C7 |
| `check-lead-tasks.sh` | SI, M | A lead agent's tasks, budgets, children and notices (parts 1 to 4 and 7); parts 5 and 6, which need the standing session (C2); part 8, no nested harness outside the entry's mode, with a Codex child of a lead on the first harness as well (B5 built that; for a lead on Codex it runs with the check's other parts: B3a, B4); part 9 and `model`, auto mode, only where the sandbox starts (A7) | B3a, B3b, B4, B5, C2, A7 |
| `check-queue.sh` | SI | An item on a Codex tier runs and ends (B4); an item is held on its own provider's windows, each way: a Codex item while the first provider answers, and the reverse (C6) | B4, C6 |
| `check-run-report.sh` | SI | A run's own report from `exec --json` set against the meter's record: plain, with a subagent, left running, cut short, each in the form Codex has it | B4 |
| `check-trial-agents.sh` | M | Two agents writing to each other, the meter for trials refusing strays and models not allowed, for the second provider (A5, B4); its first part, a routine of an agent held to one command, started by a rule (a restricted routine: C7, as C4 found); a new part on both harnesses, a job with every tool refused a command its installation denies (B5 built it; on Codex it runs with the check's other jobs once the installation's meter for trials knows Codex: A5, deployed; against the stand-in the same is tried on both harnesses in `check-trial-messages.sh`, and the hold itself in `check-codex-permit.sh`) | A5, B4, B5, C7 |
| `check-cut.sh` | SI | A standing session's cut turn inferred from Codex's events, recorded as `session.cut` and told to go on | C2 |
| `check-unheard.sh` | SI | A standing Codex session woken by the typed line (its only wake), not while a person is at it or a line is half typed | C2 |
| `check-timed.sh` | SI | A timed message waking an idle standing session | C2 |
| `check-session-model.sh` | SI | The tier a standing agent's sessions start on, above what Codex saved in its home; the model read from Codex's conversation file through the seam | C2 |
| `check-session-attach.sh` | SI | `carman go` to a task's session on Codex at the owner's terminal, a message in mid-turn, the grace; the dreamer's part (its scheduled note citing the owner refused, his note typed in its session taken) | C3, C7 |
| `check-attended.sh` | SI, M | The owner's conversations on a Codex tier; the plugin part with a plugin's skills and MCP servers; `model` (auto mode) only where the sandbox starts | C3, C5, A7 |
| `check-attended-director.sh` | SI, M | The directing conversation on a Codex tier; its auto-mode parts only where the sandbox starts | C3, A7 |
| `check-reading.sh` | P | A new part, for Codex alone: the reading job's pod takes the reading from the plan's usage path through the meter, with no harness and no model, and another pod is refused it. The script's own steps (the reading's harness against two made-up accounts) are the first harness's | C6 |
| `check-improve.sh` | none | What a restricted routine's start is given on Codex (the managed rules made from its `tools:`: the surveyor's allowance as the trial's chart lays it, asked of the hook), beside the flags it asserts today | C4 |
| `check-backup-copy.sh` | none | A made-up Codex home: its conversations copied and restored, its placeholder sign-in and caches not | C2 |
| `check-session-tier.sh`, `check-session-tier-trial.sh` | none | The session volume's layout with Codex's home beside the first harness's | B3b |
| `check-dispatcher-admission.sh` | none | The policies' paths for Codex's home on a session's volume | B3b |
| `scripts/bench-transfer.sh` | M | `--harness codex`, run from an agent's pod (E1); `consolidate` on Codex when restricted routines hold | E1, C7 |
| `scripts/stream.sh` | M | An arm on a Codex tier of its trial: nothing beyond B4, run after the first harness's pass | B4 |
| `scripts/consolidate.sh` | M | A harness argument | C7 |

### Codex only

| Check | Why |
|---|---|
| `check-codex.sh` | The alarm against the real backend, now against the installation's proxy: interception, the placeholder, the renewal, the use held to what Codex said. Run on a schedule and after every change of the pinned release (A3) |
| `check-codex-config.sh` | The image's configuration of Codex in a trial's agent pods, against the stand-in, no sign-in: the managed hooks and settings above a home's and a command line's, the home written from the entry, a turn by `child-harness` on a Codex tier, and Codex refused where decision 9 refuses it, by `child-harness` and by root's `requirements.toml` (B1) |
| `check-codex-permit.sh` | Decision 9's managed hook in a trial's agent pods, against the stand-in, no sign-in: its five conditions tried against the pinned release under an entry's deny rules (a deny honoured in bypass, the tools offered all in the seam's table with what passes no hook switched off, a line read as the shell reads it, a hook that does not answer blocking, a nested Codex held alike), and the same line running under no rule | B5 |
| `check-codex-credential.sh` | The renewal against a stand-in for the sign-in service, no cluster (A3) |
| `check-codex-sandbox.sh` | Codex's sandbox in a trial's agent pod made again with each security setting tried, no model and no sign-in: it fails where the sandbox starts in a pod as the platform makes it, which is when auto mode on Codex is to be decided again (A7, ADR 0149) |
| `check-fallback.sh` | The fallback by rule (decision 12, C8) in a trial with both harnesses, two accounts of the first provider and the stand-in: while one account answers a task of a tier with an else starts and runs on its own tier and nothing moves; when every account refuses, its failed turn has the dispatcher move it to the else, where its Codex session finishes it, and a new task of the tier starts on the else; each act on record and told to the owner. It needs both harnesses in one trial, as the part `across` of `check-session-life.sh` does |

### The first harness only, and why

| Check | Why it has no Codex column |
|---|---|
| `check-account.sh`, `check-switch.sh`, and the present steps of `check-reading.sh` | They try the choice between several accounts of one provider. An installation has one Codex account at first; the records carry the provider (decision 3), and the column is owed when a second Codex account is added |
| `check-binding.sh`, `check-proof.sh`, `check-compact.sh` | Sessions bound to accounts rest on several accounts and on the first API's prompt cache and extra usage; `check-compact.sh` tries the typed `/compact` that moves a session between accounts. Compaction as such is counted in `check-session-life.sh`, and the one case of `check-proof.sh` that is not about accounts, a pod naming another pod's session, is tried for Codex in `check-trial-proxy.sh` |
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
agent's work (not calendar days), and weighted tokens for the build
with its reviews and fixes. A slice is built on the work tier unless it
says otherwise; a slice on a risk surface (ADR 0106: credentials, limits
and budgets, state across a restart or a hand-over, what an agent may
do) gets a scoped review of that surface, and a further hard-tier review
where said. Every slice comes after A1 and A2, which the "After" columns
do not repeat. Each adds its own file to `internal/harness`, writes the
Codex side of the checks in its row, and takes its kinds of start off
the list decision 1 refuses by (the table after group C). A reader of
the conversation file is written by the slice that first needs it, with
a test on a recorded file: work in flight and a limit stop (B3b), the
model that answered, the directory and the title (C2), the digest (C1).

**F** marks the slices that together give the fallback switched by hand
for headless work: a task made with `--tier work-codex`, a queue item,
a ladder's rung.

A slice merges on its own tests and on the parts of the matrix it can
fill then. Parts that try the stand-in need A4; parts that need a model
in a trial need A5 (the meter for trials knowing the provider). A real
Codex turn before that is made in one of two places. Until A3's
take-over, in the trial of ADR 0147, which holds the sign-in. After it,
by a Job of an agent of the installation whose command fetches the
pinned release into its pod (the trial's fetch, held to the digests,
which A3 moves to `deploy/agent`) and runs it with a `CODEX_HOME` of its
own through the installation's proxy, under ADR 0147's `egress.watched`
bucket until A5: bounded, not attributed, for the builders' few turns.
B1 then puts the release in the image. What needs no model (`codex
sandbox`, a made-up `codex`, recorded inputs) needs none of this.

### Group A: started at once, in parallel

| | Slice | What | Check | Size | |
|---|---|---|---|---|---|
| A1 | `tier-harness` | `harness` on a tier in the chart and `internal/modeltier`; the names' rule; `harness_name` on the records; "hard" by the strongest tier, not a family's word; the seam's package with the kind and the not-built list; the modes' table of decision 9 and `permissionModeFor` | `scripts/test.sh` (parse, render, each row of the modes' table, each refusal of the list); in a trial, a task on a Codex tier is refused with its reason and one on the first harness runs as before | 1 to 2 days, 8M | F |
| A2 | `parity-runner` | `scripts/check-parity.sh`, given what the checks are given (`TRIAL_AGENT_BASE`, `TRIAL_MODEL`) in its environment; one helper every check sources for `HARNESS` (exit 3, `not yet`, with its parts named); `TRIAL_HARNESS` in `scripts/trial.sh`, replacing `TRIAL_CODEX` | `check-parity.sh CONTEXT claude` ends as the checks do today; `codex` prints the table, every cell `not yet` or `n/a` | 2 days, 8M | |
| A3 | `codex-credential` | `egress.codex`: the renewal in the installation's egress pod, the placeholder as the image's file, the release's fetch, `check-codex.sh` on a schedule; what the open paths answer under the real sign-in, and their closing (decision 2); **the take-over of the trial's live sign-in** (ADR 0147's steps, done once, the trial taken down); the plan's host under `egress.watched` until A5 | `check-codex-credential.sh`; `check-codex.sh CONTEXT` against the installation: the renewal holds the sign-in, a pod holds none and learns no account from the open paths, and a Job's turn is answered. Hard-tier review of the credential's path | 1 to 2 days, 8M | F |
| A4 | `stand-in-responses` | The stand-in's second API (stream, use, standing headers, model list, refusals, the script's tool calls in that shape); `stand-in compare` for Codex | `check-stand-in.sh`, Codex column: a real Codex completes a scripted turn against the stand-in; its comparison with the backend joins when A5 is in | 2 to 3 days, 15M | F |
| A5 | `meter-provider` | Decision 3 but for planning: a second upstream in the meter with its provider (paths, use, weights, prices, standing, the session's header, refusals, the renewed credential, the model that answered), `provider` on the records, the meter for trials, the proxy's route; `egress.watched` removed | `check-trial-proxy.sh` and `check-proxy-reach.sh`, Codex columns; `check-codex.sh` against the installation with its sums equal to the meter's records; `check-stand-in.sh` comparing. Hard-tier review before it is on in an installation. Merges after A3 and A4 | 4 to 5 days, 25M | F |
| A6 | `cmem-hook-codex` | Decision 6; `adapters/codex` | `scripts/test.sh` on inputs recorded from real turns; a real turn in which recall before a command, the note after a failed one and the blocked `Stop` are each in the conversation Codex kept | 1 day, 5M | F |
| A7 | `sandbox-in-pod` | An experiment with a written answer: a pod with its own user namespace and the least bubblewrap needs; if it starts, auto mode on Codex as its automatic review | `codex sandbox`, which calls no model, in such a pod of a trial; then, after A4, a turn against the stand-in under automatic review that refuses a scripted act. If it does not start, the record says why and decision 9's refusal stands. Hard-tier review if a pod's security settings change | 1 to 2 days, 8M | |

### Group B: the headless path

| | Slice | What | Check | After | Size | |
|---|---|---|---|---|---|---|
| B1 | `codex-image-config` | Decision 5: Codex pinned in the agent image and the warm job; the configuration written from the entry (`config.toml`, managed hooks, instructions, skills, MCP servers, the placeholder); `child-harness` taking a tier, and on a Codex tier refused from a pod whose effective mode is not bypass or that is under a deny rule (decision 9) | `scripts/test.sh` (what is written, from made-up entries; the refusal, tried from a standing pod in `auto` and from a restricted pod); a turn from a pod: the hooks run with no trust asked, a skill is used, an MCP server listed. `check-skills.sh`, Codex column, its parts for the files and a headless job, once A5 is in | | 3 days, 15M | F |
| B2 | `dispatcher-hook-codex` | Decision 7 for headless sessions: register (the session known from the environment its start gives), busy, delivery between tool calls and at the end of a turn, idle, the end | `scripts/test.sh` on recorded inputs; a turn against the stand-in in which a message sent during it and one waiting at its end are both in the conversation | B1, A4 | 2 to 3 days, 12M | F |
| B3a | `supervisor-codex` | Decision 8: start, resume, the stream, the learned id and its recovery, limits by their code, cut turns | `check-session-runner.sh`, Codex column, but for its part on a background process; a turn the stand-in fails is recorded as cut. Hard-tier review (state across a pod's end) | B2 | 3 to 4 days, 20M | F |
| B3b | `session-life-codex` | Compaction counted (the hook's part and the record's), a headless way to compact if Codex has one, the gate on background work, `CODEX_HOME` through suspension, cold and restore, the policies' paths, a hand-over from Codex to Codex | `check-session-life.sh`, `check-session-tier.sh`, `check-session-tier-trial.sh`, `check-dispatcher-admission.sh`, Codex columns; the background-process part of `check-session-runner.sh` | B3a | 3 days, 15M | F |
| B4 | `jobs-codex` | Decision 11 for unrestricted jobs: `cmem routine`, `agent-resume`, `run-routine` through the seam; a ladder across harnesses; a run's report | `check-trial-messages.sh`, `check-run-report.sh`, `check-queue.sh` (an item runs), `check-session-schedule.sh`, and the unrestricted parts of `check-trial-agents.sh` and `check-lead-tasks.sh` (parts 1 to 4 and 7, with B3a and B3b), Codex columns | B2; B3a and B3b for the cells of a task's session | 3 to 4 days, 18M | F |
| B5 | `permit-deny` | Decision 9's managed hook: its five conditions tried first, with a written answer; the rules' home; the command's parsing; the table of tools; the deny rules (`deniedTools`, `permissions`, an entry's own) for an entry whose shell is free; `child-harness` under them. **Hard tier**, and an independent hard-tier review: a miss here is silent | `scripts/test.sh` with a table of lines that must be refused (compound, substituted, redirected, unparsable) and the release asked for its tools; a new part of `check-trial-agents.sh`, both columns: a job with every tool is refused a command its installation denies; `check-lead-tasks.sh` part 8 | B2, A4 | 3 days, 18M | F |

With A1, A3 to A6 and group B merged and deployed, headless work runs
on Codex when someone names a Codex tier. B3b is part of it: a task's
session that waits on a child or a timed message is suspended and goes
cold, and without B3b its Codex conversation would not come back. For
an agent whose effective mode is `auto` it also needs A7's answer or
the owner's release of the tier (decision 9). B5 is part of it because
an installation's deny rules are every agent's: without it only an
installation with none could send its jobs to Codex.

### Group C: the rest of parity, in parallel as their predecessors land

| | Slice | What | Check | After | Size |
|---|---|---|---|---|---|
| C1 | `across-harnesses` | Decision 12 by hand: `handover --tier`, `task move`, the hand-over the platform makes, the digest | `check-session-life.sh`, its new part, both ways, the first provider's stand-in refusing. Hard-tier review. It completes the fallback for a task already running | B3a, B3b | 2 to 3 days, 12M |
| C2 | `standing-codex` | Standing sessions: `agent-open` (its `--model` taking a tier), `agent-session`, the watcher's knowledge of the process and the prompt, the typed wake, a cut turn at a terminal, the reopening at a pod's start, the backup | `check-unheard.sh`, `check-timed.sh`, `check-cut.sh`, `check-session-model.sh`, `check-backup-copy.sh`, Codex columns; the standing parts of `check-skills.sh` and `check-lead-tasks.sh` (5 and 6) | B2 | 3 to 4 days, 18M |
| C3 | `attended-codex` | `carman go` to a task's session and the owner's conversations on a Codex tier; Codex's own asking at a terminal with no sandbox, tried, with a written answer for decision 9's modes that ask a person | `check-session-attach.sh`, `check-attended.sh`, `check-attended-director.sh`, Codex columns but for auto mode | C2, B3a, B3b | 2 to 3 days, 12M |
| C4 | `permit-restricted` | The hook for entries held to what they are allowed: `tools:` maps and `tools: memory`, file access where the shell is not free (the known reading programs, the patch tool's paths), `child-harness` from such a pod. **Hard tier** | `scripts/test.sh` with the lines that must be refused under a map (`cat` of a path outside, `ls ../..`, an allowed command followed by a read outside, a search outside; those of its reviews, the second hard review's: a here document's operator or `((` parted by a line carried on, a descriptor the shells read otherwise, a quoted word after `>&`, `printf`'s `%n`); `check-improve.sh` and the restricted parts of `check-skills.sh` and `check-trial-agents.sh`, Codex columns | B5, B4 | 2 to 3 days, 12M |
| C5 | `plugins-codex` | Decision 10 | `check-attended.sh`, its plugin part, Codex column | B1, C3 | 1 to 2 days, 8M |
| C6 | `plan-codex` | Decision 3's planning: readings from the plan's usage path, `plan`, `limits`, the admission rule and the queue's hold per provider | `check-reading.sh` (its first step) and `check-queue.sh` (an item held, each way), Codex columns; `scripts/test.sh` for the arithmetic | A5 | 3 days, 15M |
| C7 | `restricted-routines-codex` | The dreamer and other restricted routines on a Codex rung; `scripts/consolidate.sh` with a harness | `check-session-schedule.sh` (the dreamer's part), Codex column; `bench-transfer.sh consolidate` on Codex | C4 | 1 to 2 days, 8M |
| C8 | `fallback-by-rule` | Decision 12's rule: `else` on a tier, the move made by the platform, the owner told. Hard-tier review | A trial in which the first provider's stand-in refuses every account: a running task is moved, a new one starts on the other tier, each recorded; and nothing moves while one account answers | C1, C6 | 2 to 3 days, 12M |
| C9 | `adapters-codex-host` | The hooks on a person's own machine, as a place (ADR 0049). Scoped tier | `scripts/test.sh` for the installer's file; by hand on one machine | A6, B2 | half a day, 3M |

`scripts/check-parity.sh CONTEXT both` ends well when A, B and C are in
(C9 is not a row of it, and C8's check is a row of Codex alone; A7 decides whether the auto-mode parts
are rows or `n/a`, and B5's first step whether the parts under rules
are).

What decision 1's list refuses, and the slice that takes each off it:

| A start on a Codex tier of | Until |
|---|---|
| A task's session, a queue item's task | B3a and B3b |
| A job's run, a message run, a ladder's rung | B4 |
| `child-harness` from a pod in bypass under no deny rule | B1 |
| An entry under a deny rule (`agent.deniedTools`, `agent.permissions`, its own), whatever its mode; `child-harness` from its pod | B5 (done: held by the managed hook; a rule the seam cannot translate fails the render) |
| A restricted agent, and `child-harness` from its pod | C4 |
| A restricted routine on a ladder's rung; the dreamer | C7 (done: held by the managed hook to its allowance, the dreamer's laid by the chart) |
| A hand-over or a move that names another harness | C1 (done: the row is gone) |
| A standing agent's session | C2 |
| A task's session at the owner's terminal; an attended conversation | C3 (done: held by its mode, as a task's session) |
| An entry with plugins | C5 (done: their skills and MCP servers given, the rest said on the session's record) |
| An entry whose effective mode is `auto` | A7, or the entry's release |
| A mode that asks a person | A later record (C3's answer: decision 9) |

A trial of a slice may try a kind of start the list still refuses
because a later slice finishes it (B3a's task session before B3b's
compaction and background processes): `harness.trying: [START, ...]` in
the check's `TRIAL_VALUES` skips those rows at the render and in the
dispatcher (`DISPATCHER_HARNESS_TRYING`, said in its log at its start),
and only in a trial's release. The chart refuses it unless `trial: true`,
which `scripts/trial.sh` sets on its command line and `scripts/deploy.sh`
sets false over any values, so no installation starts what is not built.
This is reversible: the switch goes once the list is empty.

### Group E: the evaluations

| | Slice | What | Check | After | Size |
|---|---|---|---|---|---|
| E1 | `bench-transfer-codex` | `--harness` in `bench/transfer`, the Codex arms, run from an agent's pod; use from the meter | One case, arms `none` and `cmem`, on Codex, its transcripts read; then the run (its cost said first) | B1, A6, A5 | 2 days, 8M, and the run |
| E2 | `bench-tiers` | The selector and its reserve, the case format, the runner (a trial per arm, the mirror cut at a commit, the closed proxy, memory cut at a time), the scorers, the report | `scripts/test.sh` for the selector and the scorers; one case a kind run end to end on the first harness | B3a | 3 to 4 days, 18M |
| E3 | the runs | Stage 0 once the headless rows pass; stages 1 to 3 when the matrix passes for both | The report, and the commit that sets the tiers | parity | measured by stage 0 and said before each stage |

### Order and size

- **At once:** A1, A2, A3, A4, A6, A7, and A5 beside them (it merges
  after A3 and A4). A1 and A2 are small and are merged first, since
  every later slice builds on what they make.
- **Then, as each predecessor lands:** B1; B2; then B3a, B4 and B5
  together; B3b after B3a, and C1 after it. C6 needs only A5 and is
  started beside group B; E1 and E2 likewise when theirs are in.
- **Last:** C2 then C3 then C5; C4 (after B5 and B4) then C7; C8; C9.
- **The chain to the fallback:** A1, B1, B2, B3a, B3b: 12 to 15 days of
  work one after another. A4 then A5 (6 to 8 days) and B5 (3 days, after
  B2) run beside it, and the hard-tier reviews of A3, A5, B3a and B5 are
  on top.
- **The chains to the whole matrix:** that chain, then C3 and C5: 15 to
  20 days. A1, B1, B2, B4, C4, C7: 12 to 17.
- **In all:** about 300M weighted tokens (group A 77M, B 98M, C 100M, E
  26M and its runs) and 50 to 67 days of agent work. These are days of
  work, not of the calendar: sessions work at any hour and wait on
  reviews and merges. With five or six sessions at once, a fair guess
  is two to three weeks to the fallback and three to four to the
  matrix.

## The evaluations (designed here, run after parity)

Two measurements, in this order. Neither is run by this record, and each
states its expected cost before it is started (the pilot gives it).

### E1. M8: the transfer benchmark with a Codex arm

`bench/transfer` gets a harness switch (`--harness claude|codex`; slice
E1). On Codex the arms keep their names and are configured through
Codex's own files:

| Arm | On Codex |
|---|---|
| `none` | No memory: no `AGENTS.md` paragraph, no hooks, Codex's own memories off |
| `oracle` | The lesson written into the task's `AGENTS.md` |
| `cmem` | The instruction paragraph in `$CODEX_HOME/AGENTS.md`, no hooks: a shell and the CLI only. This is M8's arm |
| `cmem_hook` | `cmem hook codex` on Codex's events |
| `builtin` | Codex's own memories (`features.memories`), per repository; reported, not part of M8 |

Same cases, same wording frame for every arm, same grading (a regular
expression on the file the agent writes). The runs are made from an
agent's pod, where the proxy holds the sign-in, not in a container on a
person's machine. Use is read from the meter and from `exec --json`
(tokens; dollars from the price table), since Codex reports no dollars.
M8's letter names the task stream: when M7's run on the stream is done
for the first harness, the `notes` arm is run on a Codex tier of the
trial the same way, which needs nothing more than parity. Until then
the transfer benchmark stands for it, as DESIGN section 7 has it for M7.

Decided before the run: M8 is met when the `cmem` arm on Codex succeeds
within the owner's margin of the `cmem` arm on the first harness, over
the same cases, three runs a case. REQUIREMENTS words M7's margin on
the cost of a task and M8's on the score; this record reads M8 as
success within the margin, reports each harness's cost a task beside it
in its own list-price dollars, and asks the owner to say which he means
when he sets the margin. One condition is this record's and not
REQUIREMENTS': the arm must also be above Codex's own `none` arm by
more than the spread between its runs, so that a pass is memory's
doing.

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
  left out, as are tasks that could only be done with a credential, and
  tasks whose brief names what came after it (a branch, a number given
  at a merge, a later task) unless the brief can be cut back to what
  was known then.
- A **reserve** of two more cases a kind is drawn by the same rule and
  kept apart: stage 0 uses it, and nothing in it is scored.
- The repository names no installation, so the format, the selector and
  the runner are in the repository (`bench/tiers`). The set itself is an
  installation's and is kept in two places: what a run is given (the
  brief, the commit, the budget) with the installation's definition,
  and what scores it (known faults, results, reference answers) where
  no pod mounts it and no agent's copy of the definition holds it; the
  scorer reads the second, a run never.

**What a case fixes.** The brief as given; the done criterion; the
task's budget in weighted tokens as the original had it. A run is a
real task of a trial's lifecycle agent on a tier made for the arm, so
that what is measured is the platform's task on that harness (hooks,
instructions, the task protocol), not the bare model. So that the
answer cannot be looked up:

- the tree is served from a mirror cut at the task's starting commit,
  and the trial's pods reach no other code host;
- the trial's proxy passes the model, the mirror and the trial's own
  services, and nothing else: no web, and the search tool of either
  harness is off;
- the trial has its own dispatcher and memory, so the installation's
  log and history are not there to ask;
- memory is a kept copy of the library with every entry written,
  replaced or added to after the task's start taken out, the same for
  every arm.

**Arms.** The reference: the tier's Claude model and effort as the
installation has them, run again through the same path (the original
run is not the reference: it was one run in another context). Codex:
models of the plan's catalogue that are offered for coding, at the
efforts Codex takes for them. One wording of the generated instructions
is used for every arm, the reference included, fixed after stage 0.

**Stages**, so that the grid is not run whole:

0. *Shakedown*, on the reserve. Two cases a kind on Codex's default
   model, read for failures of protocol and wording (no progress said,
   a task not finished through the dispatcher, a skill not found).
   Those are fixed in the generated instructions for both harnesses,
   and the wording is then frozen. The instructions were tuned on one
   family of models; an evaluation of the model should not be an
   evaluation of that. Stage 0 also gives the cost of a case, from
   which the later stages are counted.
1. *Screen.* Every Codex model at medium effort and the reference, one
   run a case, each arm alone on its account for its block (see cost).
   A model is dropped for a kind when it succeeds on fewer than half
   the cases the reference succeeded on.
2. *Sweep.* At most two models a kind, at three efforts at most (six
   arms a kind), with the reference: three runs a case for check and
   scoped, two for work and hard. Each arm again runs alone on the
   account for its block, so that what a point costs is tested across
   efforts before anything is ranked.
3. *Confirm.* For each kind, the arm the rule would choose (for work and
   hard, where the rule only recommends, the arm the owner picks, or the
   recommended one if he has said nothing) and the reference, on all the
   kind's cases, fresh runs, as many again as the sweep. The decision is
   made on these runs alone, so that an arm chosen for a lucky sweep has
   to repeat it. If it does not, the next arm by the rule is confirmed
   once the same way; after that the kind has no result.

A run stopped by a plan's limit is neither a success nor a failure: it
is run again after the reset, and its wait is not in its time.

**Scores.** Per run, by the case's own check and by no model where there
is one: the answer matched; the known fault found (and what else was
claimed that is not a fault); the slice's check and the reference
result's tests pass; the budget not passed. Decisions, and the findings
of a review that match no known fault, are judged blind (the arm's name
and harness removed) by two judges, one of each family, and count only
where both agree; where they differ, the session that runs the
evaluation reads them and records its reading with its reasons, and
the report lists each such case. Beside the score, each run records:
weighted tokens and list-price dollars by kind of token (the meter),
wall time, turns, cut turns, compactions, hand-overs, whether the task
protocol was followed, and whether it claimed done while its check
failed.

**Cost.** The unit an arm is ranked by is list-price dollars for a
successful task: the meter's records for its runs, priced by the table
(which gets the Codex models' prices), divided by its successes, so
that a cheap arm that fails is not cheap. What the owner asked for is
the cost to the plan, in points of its windows, and a plan reports
those in whole percent, too coarse for one task. So points are derived,
as ADR 0105 derives them for the first provider, and with its cautions:

- That a point of a Codex window costs the same list-price dollars
  whatever the model and effort is an assumption. ADR 0105 measured it
  for the first provider's models and nothing has for Codex's. Stages 0
  and 1 test it: each arm runs alone on the account for its block, and
  the windows' movement over the block is set against the block's
  dollars. A model whose dollars a point differ from the others' by more
  than the measurement's spread gets a factor of its own, and the
  ranking is then by points.
- A factor is reported with its confidence as ADR 0105 grades it (low
  under twenty points moved), windows are taken in pieces between
  resets, and a cost in points is reported only as finely as its factor
  allows. Where the factor is low, the report says dollars and says that
  points are not known.
- Cost is not compared across providers. The reference's cost is
  reported in its own account's dollars and points, for the owner's
  reading; no rule here divides one plan's points by the other's.

Reported per kind and arm: the success rate and the interval of its
difference from the reference, dollars for a successful task with its
interval, points of the five-hour window and of the week where they
are known, and the median wall time.

**The rule, written before any run.**

- The difference between an arm and the reference is taken over cases,
  paired (each case's mean over its runs), with a 90% interval by
  resampling the cases. An arm is *eligible* for a kind when the
  interval's lower end is above minus the margin, and it claimed done
  on a failed check in no more runs than the reference did, plus one.
- The margin is the owner's, as for M7. It cannot usefully be smaller
  than what the cases resolve: twelve cases at three runs tell arms
  some fifteen to twenty points apart, so 15 points is proposed for
  check and scoped. At that margin an arm about equal to the reference
  may still come out not eligible: that is the expected result for a
  close arm on this many cases, and the report says so.
- Work (8 cases) and hard (6) cannot be decided by such a rule: one
  case is twelve to seventeen points. For them the evaluation reports
  the same numbers and a recommendation, and the owner decides on the
  whole result; or more cases are found first.
- Among eligible arms the tier gets the one with the least cost for a
  successful task. Two arms whose cost intervals overlap are tied, and
  the tie goes to the lower effort, then to the smaller model.
- Where no arm is eligible, the evaluation proposes none. The tier the
  installation had before (decision 14) stays as it was, for the checks
  and for work someone sends there by name, and the report says how far
  short the best arm was. Decision 12's rule sends work only where an
  `else` in the definition names, which is the owner's word; the report
  says where one names a tier found not eligible.

**What it sets.** The installation's `tiers:` entries for Codex, in a
commit of its definition with the results beside it; the chart's shipped
Codex tiers follow only if the result is not peculiar to one
installation's tasks. It is run again when a tier's model changes on
either side.

**Its size and its bound.** A sweep's arm is about a hundred runs
(12 x 3, 12 x 3, 8 x 2, 6 x 2), each a real task with the budget its
original had. Six arms a kind are not six hundred runs a kind, since an
arm runs only its kind's cases, but the sweep and the confirmation
together are some hundreds of tasks on the Codex account and a hundred
or two on the first provider's. That is days to weeks of the plan's
windows, during which the Codex account is the evaluation's alone and
is not there as a fallback; it is run in a week when the first provider
is not near its limits. The stages after the shakedown are counted from
its measured cost a case and said before they start, and the
evaluation's trial is held by the meter for trials to that many
requests and weighted tokens a day.

**What slice E2 settled where this was silent** (each reversible;
`bench/tiers/README.md` has the whole rule):

- The set is drawn from finished, collected tasks; only a child task is
  ever collected, so the set is children only. A case's starting commit
  is the repository's default branch as it stood when the task was made
  (its last commit before then, along the line the default branch moved
  by, so a branch fast-forwarded onto it after a merge that took it in
  is not taken for it): the records hold no starting commit of their
  own. A branch the brief names
  is served as it stood then, where it had commits of its own; a commit
  it names that no served branch holds is served beside them. Its repository is the task's scope
  (its session's, where the task names none), else the one repository
  the brief names; a task with neither is left out.
- A check's reference answer, a decision's outcome and a review's known
  faults are admitted only where a later record settles them: a later
  task's brief that names the task (for an answer, and carries what it
  answered: the answer's parts are only those a settling brief carries,
  at least one more than a number of one or two digits), or (for faults)
  a later commit of the branch reviewed, its own and not a merge that
  took the default branch in, that changed the lines a must-fix or
  should-fix cited. A build is scored only where its brief names the
  branch and its result changed a test, and where a control holds: the
  reference passes the check, and the starting commit with the
  reference's tests laid over it fails; else the case is unscorable,
  listed and left out. Earlier tasks a
  brief names are given to the run as they stood then; a later one, a
  commit made after, or an ADR not yet numbered leaves the case out. No
  brief is cut back yet.
- Memory cut at a time is the library (a git repository) at its last
  commit before the task's start, with any note whose own time is later
  taken out, given as one commit with no history. A kept copy of the library is the caller's to fetch.
- Each case runs in a trial of its own (a trial's dispatcher holds every
  task made in it, and a run may list them); a run the plan's limit
  stopped (the session of any task of its tree) is made again in a new
  trial after the reset, so the retry reads nothing of it. One bench
  trial in the namespace at a time (one closed trial still reaches
  another's pods). The trial is closed by every pod of it labelled
  `closed-to-world` (checked after it is up and while a case runs),
  which the sandbox's policies let reach only the pods so labelled, the
  names and the meter's port for trials: `to-the-world` (the only way out
  to addresses) and `among-themselves` (the namespace's other pods, which
  may be another trial's open proxy or a helper serving a repository, and
  the installation's namespaces) leave it out, and
  `closed-among-themselves` is its own; and by its proxy closed to every
  address. A probe from a pod made from the agent's own template (direct
  to the code host and to addresses by number, v4 and v6; through its
  proxy; through every other trial's proxy in the namespace) must find it
  so, or the run stops (`--open` runs it with direct egress open or the
  closed pods' policy not deployed, and the record and report say so,
  and such a run decides nothing); the first harness's search and fetch
  tools are denied, Codex's web search is off. An arm names all four
  tiers, so that a child on another tier runs on the arm's models too.
  What is left: the model's own API takes a request an agent sends
  itself, with a server-side search or fetch tool; the trial's meter does
  not refuse it yet (a change to the shared meter, not this slice). A
  run whose meter records (the first provider's) or whose harness's
  conversation (either harness's hosted search) show one is listed and
  decides nothing; the meter counts no hosted search of Codex's, so a
  Codex run's own request with one is not seen, and the report says so
  of every Codex arm. A Go
  repository's modules at the case's commit are served beside the mirror,
  since the trial reaches no module proxy. The score part is kept outside
  every pod's mounts and the definition's copy; the runner is never told
  where.
- A review succeeds where it finds at least half its known faults (a
  claim naming the fault's file and a line within ten of it, one claim
  to one fault) and no more claims both judges call no fault than faults
  found; a build, where the reference's check passes on the run's
  branch (pushed to the mirror, or as its sessions' work left it where
  the brief said not to push), alone and with the reference's test files laid over it, run
  with none of the scorer's environment. Every success needs the budget
  kept. The rank is by dollars, by points where every eligible arm has a
  factor of medium or high confidence; the screen's drop rule is
  reported beside each arm. A kind is decided only where every arm and
  the reference have a known score of every scorable case of the set (a
  run the judges differ on, or one not judged, is not known until the
  evaluating session's reading); else the numbers are a recommendation.
  The reserve is not scored unless asked (stage 0's reading). The judges
  are a seam (a command each, one of each family, the run's words given
  them fenced as untrusted); wiring them to models is E3's. A build's
  check runs the run's code as the scorer's user: the scorer gives it
  caches of its own and none of its environment, and refuses to run it
  unless told it runs where it may (a pod of its own, with no score
  part, no runs and no credential in reach); making that place is E3's.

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
- **Pacing.** The planning arithmetic knows the Codex account's windows
  (slice C6), but what a full five-hour window costs of its week is taken
  as the first provider's until enough of its readings measure it, and
  what a point of them buys is measured only by the evaluation's run.
- **Whether the instructions carry.** The platform's instructions,
  skills and task protocol were written for one family of models. The
  matrix proves the mechanics on the stand-in; the evaluation's first
  stage is where wording is found wanting.
- **What a pod can learn of the account** from a model answer until A5:
  the plan's standing in its headers, the plan's kind in the body of the
  plan's own refusal, and headers not inventoried (decision 2).
- **A renewal refused or unanswered** was seen by `codex-check` only when
  the token had run out (the renewal tries for two days first). Added
  2026-12-15: the renewal tells the owner itself, as below (decision 2's
  addition); what is not settled is whether six hours is the right wait
  for a failure that is not a refusal of the sign-in.
- **A sign-in that lapses.** ADR 0147 did not see how long a refresh
  token that is not used stays good, and its renewal renewed only when
  asked. The installation's renewal renews by itself about every ten
  days; if the service refuses the token, the renewal stops, the
  scheduled `check-codex.sh` fails and the owner is told through the
  notices, and only a person's new sign-in brings Codex back. That may
  be the day the fallback is wanted.
- **One account.** A refused or lapsed Codex sign-in leaves no second
  one, and the evaluation takes the account for its own while it runs.

## Alternatives considered

- **Parity by a list of features, judged.** Each slice would end with a
  claim. The checks exist, most already try a real harness, and a matrix
  gives the same answer whoever reads it.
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
