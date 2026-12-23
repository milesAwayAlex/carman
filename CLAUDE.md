# carman

An event-driven agent system with one shared long-term memory. The memory is
being built first; see "Proof of concept" in REQUIREMENTS.md.

## Read first

- `REQUIREMENTS.md`: what done means. Human-owned.
- `DESIGN.md`: the system as currently intended.
- `docs/adr/`: why each decision was made.

## Rules

- Never edit `REQUIREMENTS.md`. If a requirement looks wrong, missing or
  impossible to check, stop, say so, and propose wording for a human to apply.
- Accepted ADRs are not edited. To change a decision, add a new ADR that
  supersedes the old one, and change only the old one's status line.
- When work needs a decision that no document covers, write an ADR with status
  Proposed and ask. Do not choose silently.
- When a change alters the design, update `DESIGN.md` in the same change.
- An instruction about one agent's behaviour (what it does, how it reports,
  its model, its schedule) changes that agent's definition, and is not noted
  in memory (ADR 0044).
- Every test that checks a requirement names its ID (for example `M2`) so
  coverage of `REQUIREMENTS.md` can be listed.
- Work in thin slices, each ending with a check that can be run. Slice work
  happens on a `slice/NAME` branch and is merged when its checks pass. Choose
  no number: several sessions work at once. A new ADR is
  `docs/adr/new-SLUG.md`, called ADR new-SLUG, and whoever merges numbers it
  (`scripts/adr-number.sh`, which also moves a clashing number).
- This is a tool anyone can use. Keep what belongs to one person's setup out
  of code, tests and docs: organisation names, private repository or service
  names, incidents, home-directory paths. Settings for one machine go in the
  git-ignored `.local/`, and instructions for one machine in the git-ignored
  `CLAUDE.local.md`.
- Never act on a cluster through kubectl's default context. Name the context
  on every command (`kubectl --context NAME ...`); the deploy script takes it
  as its first argument for the same reason.

## How a change lands

Build on `slice/NAME`. On Codex as on Claude, have another session that
did not write the change review it. Give it a child task with
`dispatcher task create ... --tier work --fixed-tier`. A subagent in
the same session cannot do this review. If the subagent tool is refused,
the child task is still required. For changes to credentials, limits,
deletion or state, also have reviewers check each area affected.

Prepare `slice/merge-NAME` so that `origin/main` can fast-forward to it.
Number any new ADR there and run `scripts/test.sh --strict` to exit 0.
Give each commit a `Co-Authored-By` trailer. The session directing the
platform's work merges one change at a time and asks for the deploy.
Propose changes to an installation's definition separately.

## Build and test

Go and git come from the Nix flake; nothing needs installing.

- All checks: `nix develop -c scripts/test.sh`. It names at the end what it
  skipped (no Postgres, helm, restic, tmux or python3); before a merge, run
  it with `--strict` first, which fails on a skip.
- The checks reach nothing of the installation they are run beside (an
  agent's pod and the owner's machine name the real dispatcher, memory,
  cluster and proxy in the environment, with tokens): `scripts/test.sh`
  clears those variables for all it runs (`scripts/clean-env.sh`), and
  `scripts/harness.sh` for a check run alone (but one of an installation
  by design, which says `harness_installation`), every
  package's tests begin by clearing them too (`internal/testenv`; a new
  package's tests need the `TestMain` that calls `testenv.Clear()`), and
  the suite is run with them set to an address that records what reaches
  it, which nothing may. A test that needs one sets it itself.
- Where there is a C compiler (the tools bring gcc on Linux, and so into
  an agent's image; a Mac has its own), `scripts/test.sh` runs the
  packages that do things at once again under Go's race detector, and a
  data race fails the run. With a compiler on the path go builds with cgo
  unless told otherwise: whatever is built to go into an image says
  `CGO_ENABLED=0` itself, and the plain test run on Linux does too.
- One requirement's checks: `nix develop -c scripts/test.sh -run M2 -v`
- The retrieval benchmark: `nix develop -c scripts/bench-retrieval.sh`
- The transfer benchmark (calls a model; start with one case and read the
  transcripts): `scripts/bench-transfer.sh run --arms none,oracle --cases kubectl-context`;
  on Codex (ADR 0148, E1; the plan's use, from a trial's agent pod):
  `TRIAL_AGENT_BASE=IMAGE TRIAL_MODEL=URL scripts/bench-transfer.sh run --harness codex --context CONTEXT --arms none,cmem --cases kubectl-context`
  (the first harness the same way, from a trial's agent pod with no docker, with the same two variables: leave out `--harness codex`)
- The consolidation test (calls a model): `scripts/bench-transfer.sh consolidate`;
  on Codex (ADR 0148, C7; the plan's use, from a trial's agent pod, as `run`):
  `TRIAL_AGENT_BASE=IMAGE TRIAL_MODEL=URL scripts/bench-transfer.sh consolidate --harness codex --context CONTEXT --no-probes`
- Format: `nix develop -c gofmt -w .`
- The Nix package: `nix build .#cmem`. When `go.sum` changes, its
  `vendorHash` in `nix/packages/cmem.nix` has to change with it.
- Deploy the real service to the local cluster: `nix develop -c scripts/deploy.sh devvm`
  (`deploy/README.md`). It answers at `http://127.0.0.1:8377`. Its library is
  the owner's memory and is write-once: never write test notes to it. Use the
  development service below for trying things.
- Run a development service: `nix develop -c scripts/dev-service.sh`, then in
  another shell `export CMEM_URL=http://127.0.0.1:8378 CMEM_TOKEN=dev-laptop`
  and use `bin/cmem` (`bin/cmem help` lists the commands). The library is in
  `.local/library`; open it in any markdown editor.

Built so far:

- `internal/memory`: the library. Memory is markdown notes in a git repository,
  written once and never changed. Also search, flashback, the session index,
  secret rejection, replacement of an entry by a working agent, and
  consolidation runs (merge, retire, a cap, revert as a unit).
- `internal/server`: the HTTP API, with a bearer token per role.
- `internal/cli` and `cmd/cmem`: the `cmem` binary, both service and client,
  including the Claude Code hook (`cmem hook claude-code`), the Codex hook
  (`cmem hook codex`; ADR 0148, proposed), a message run on Codex
  (`cmem turn`) and the import of
  Claude Code's built-in memories (`cmem import`).
- `routines/consolidate.md`: the prompt a harness runs, with the consolidation
  credential, to tidy memory. `scripts/consolidate.sh [--harness claude|codex]`
  runs it in a session held as the dreamer is (`cmem routine --flags`; on
  Codex the dispatcher's managed hook given as the session's own hooks).
- `routines/import-claude-code.md`: the prompt for moving Claude Code's
  built-in memories into cmem, deciding per file what applies everywhere.
- `bench/retrieval`: the retrieval set, the first tier of the memory benchmark.
- `bench/transfer`: a small benchmark of whether a lesson learned in one
  session is used in another, in the same repository and in a different one.
  Its `consolidate` command tests the consolidation routine on a messy
  library; `--harness codex` runs its sessions on Codex in a trial's agent
  pod (ADR 0148, slice E1). Results are in `bench/transfer/RESULTS.md`.
- `bench/stream` and `scripts/stream.sh`: the task-stream benchmark (M7;
  ADR 0069, proposed): a world service with no model
  that keeps the score, and a runner that works one arm (none, builtin, notes,
  tidied) through a stream of tasks in a trial of its own. Its harness is
  piloted and the stream's forty tasks are fixed; the run that answers is
  not done.
- `bench/tiers` and `scripts/bench-tiers.sh`: which model and effort a
  tier gets (ADR 0148, E2): the cases drawn from the dispatcher's records
  by rule (`select`), an arm run in a trial closed to the world, each case
  on a mirror and a library cut at its time (`run`), scored by the case's
  own check and two blind judges (`score`), and the rule's report
  (`report`). Its four kinds tried end to end once on the first harness;
  the stages are E3's: stage 0 on the reserve, stage 1 on work and hard
  (ADR 0164), with the judges wired (`bench/tiers/judge.sh`), a build's
  check in a pod of its own (`score-checks`) and a case larger than a
  five-hour window held at the plan's limit (`run --wait-limit`).
- `bench/clbench`: arms for Continual Learning Bench. Its first pilot was
  inconclusive; `bench/transfer` is the benchmark to trust for now.
- `adapters/claude-code` and `adapters/codex`: how to install the hook.

- `charts/carman` and `deploy/`: the Helm chart for the memory service and
  the agents beside it, deployed with `scripts/deploy.sh CONTEXT`. It runs on
  the local cluster. A failed deploy names its step, the command's exit
  code and, for a network error, says so, and the registry sign-in
  (`CARMAN_REGISTRY_AUTH`) is tried again a few times (ADR
  0160, proposed). For a shared, managed cluster it has
  placement, labels, isolation and secrets made by External Secrets Operator (ADR 0033, not
  yet run on one). A nightly job copies the installation's state to a store
  the platform gives, as a restic repository (ADR 0038): the library, the
  dispatcher's database, the installation's definition, the conversations
  jobs have kept and each interactive agent's sessions (not its checkouts;
  `scripts/check-backup-copy.sh` checks the copy without a cluster). A
  task session's volume with nothing to keep is recorded cold and empty,
  with no copy, and woken on a new, empty volume; a copy's first failure
  a retry can fix (the store unreachable or refusing a moment) is told
  only if its next try fails too, and a success after a told failure is
  a line in the next notice (ADR 0163, proposed). Nothing
  it puts on a cluster carries the project's name, and
  `scripts/chart-export.sh NAME DIR` writes it out under another (ADR 0032). `.github/workflows/images.yml` publishes
  the two images.
- What memory is not for (ADR 0044): one job's instructions, the
  present state of a system, the reasons for a design. Sessions are told so;
  the dreamer reads the installation's definitions (`agents.yaml` and its
  routines, and the whole definition as last committed and deployed:
  `values.yaml`, routines, skills, tools, laid out read-only at
  `/etc/agent/installation`, as for any agent held to named tools with
  `definition: true`; ADR 0121, proposed) to retire a job's instruction its
  definition holds and check a claim about it, and may be
  given read-only MCP tools or command prefixes (ADR 0046) to check a
  claim. `cmem note --adds-to` adds to
  an entry without marking it corrected; `cmem relabel` turns a correction
  into an addition, in a run. A restricted routine is told its limits.
- The dreamer: the first agent. `routines/consolidate.md` and
  `routines/distill.md` run nightly as a CronJob in the agent image
  (`deploy/agent`), through `cmem routine`, which retries what the memory
  refused up a ladder of models (ADRs 0027 to 0029). A routine states
  its result with `cmem routine-result`, which a later wake of its run
  does not replace (ADR 0114, proposed). A restricted routine with MCP
  servers loads their tools' definitions with `ToolSearch` as it needs
  them, and one that fails having begun with its window three quarters
  full says so (ADR 0174, proposed;
  `scripts/check-routine-tools.sh`). Its end-of-attempt check of
  memory and its records at the dispatcher outlast their restart (asked
  again, fifteen minutes at most), so a deploy as a routine ends does not
  fail it. It reads the library in parts, a share that follows from its
  window each night (`cmem consolidate entries [--from PLACE]`, marked
  with `cmem consolidate read PLACE`), and the next night goes on from
  there (ADR 0177, proposed).
  `scripts/deploy.sh CONTEXT dreamer run|on|off|log`.
- `flake.nix` and `nix/packages/`: the Nix packages. carman is meant to grow
  beyond memory, so each component is its own file under `nix/packages` and
  its own attribute; `cmem` is the first.

- Agents beyond the dreamer: entries under `agents` in the values, each a
  job on a schedule or on request (`scripts/deploy.sh CONTEXT agent run
  NAME`) or, with `interactive: true`, a standing pod with a persistent home
  and a tmux session to attach to (`agent attach NAME`, ADR 0034). They
  leave the cluster only through the egress proxy, which holds their
  credentials (ADR 0031; a host may have more than one, each on the
  header its entry names; one with `for: [AGENT]` is kept for those
  agents, put on a request only when it asks by name with the placeholder
  `held-by-the-egress-proxy.KEY` and comes from a pod of theirs, the proxy
  asking the meter: ADR 0085, proposed; limited to named requests
  (`allow`) and a time (`until`, its end told to the owner once), on
  several hosts (`hosts: {HOST: KEY}`), each use recorded before it is
  put on and with the host's status (`kept.used`, `kept.refused`,
  `kept.ended`; the meter's alone): ADR 0168, proposed;
  `scripts/check-kept-credential.sh CONTEXT`) and renews the ones that do not last (ADR 0035);
  a fixed one whose source is on the owner's machine is listed with its
  command in the definition's `egress-sources` and brought up to date by
  each deploy, or `deploy.sh CONTEXT egress-refresh`, one restart of the
  proxy for all that changed (ADR 0167, proposed),
  and can be given plugins, MCP servers, a cloud
  identity (or, with `account: AGENT`, run as that agent's account and
  share its identity: ADR 0118, proposed) and commands of the
  installation's own; a deploy publishes the
  installation's routines and commands (`routines/`, `tools/` of its
  definition) and takes away what the definition no longer has (ADR
  0086, proposed;
  `deploy.sh CONTEXT definition publish` does only that), and its skills
  (`skills/NAME/SKILL.md` and the files beside it, in the harness's own
  format): each for every agent or, with `skills.NAME.for` in the values,
  for the agents named and in no other agent's pod, laid out at each start
  outside the home and linked into `~/.claude/skills`, where a skill of
  the user's own by that name stays (ADR 0089,
  proposed; `scripts/check-skills.sh CONTEXT` tries it in a trial with a
  real harness and the cheapest model). An entry's `tools:`
  is `all`, `memory`, or a map naming all it may do, as the dreamer is
  held (ADR 0061, proposed); with `all`, a job's `permissionMode` (as
  `auto`) is its harness's mode in place of `bypassPermissions` (ADR
  0117, proposed; `scripts/check-lead-tasks.sh CONTEXT [model]` tries a
  lead agent's tasks in a trial on the stand-in, and in `model` a
  scripted session whose local auto-mode classifier, the harness's
  fallback for a server's verdict, alone is a model). `agent.deniedTools` names tools of the
  harness no agent of the installation is given, as deny rules in every
  agent's harness settings (ADR 0084,
  proposed). `agent.permissions` (`allow`, `deny`; an entry's
  own added) are rules of the harness's own shape merged into every
  agent's harness settings beside the home's, deny rules only for a
  restricted routine (ADR 0126, proposed). Tiers (ADR 0106, proposed): `tiers:` in the
  values names `check`, `scoped`, `work` and `hard`, each a model and an
  effort, and a tier's name stands wherever a model is named (an entry's
  model or ladder, the dreamer's, the queue's, `dispatcher task create
  --tier`, `priority add --tier`); runs, tasks, sessions and items record
  the tier asked and the tier that answered (`tier_asked`,
  `tier_answered`). Every agent's harness is started with
  `CLAUDE_CODE_DISABLE_UNCHECKED_ACTIONS_ERROR=1` (ADR 0156,
  proposed; an `env` that sets it fails the render):
  from Claude Code 2.1.337 a headless turn in auto mode fails where an
  action got no verdict from auto mode's check; with it the action is
  refused and the turn goes on. `agent.noModelFallback` (off unless set) tells every
  agent's harness not to change a session's model by itself: a job's
  attempt then ends and its ladder takes the next model openly; and a
  run's record says, with or without it, when its main conversation was
  answered by another model than the one asked for (`run.usage`:
  `switched`, `switch_refused`; ADR 0090,
  proposed). A standing session's too: its hook reads, at the end of
  each turn, what its harness wrote into the conversation's record about
  changing the model by itself, the dispatcher records it
  (`session.model.switched`, `session.model.back`), the owner is told
  through the notices when a session is put off its model (not for each
  switch that follows, and a bounded number a day; a run's `switched`
  as well), and `carman go --list` and `carman top` mark the session as
  needing him until it is back on its model, another is chosen for it,
  or he has been to it (ADR
  0092, proposed; nothing puts it back by itself;
  `scripts/check-model-switch.sh CONTEXT` tries it in a trial with a
  real harness and no model).
  An interactive agent's `model:` is the model its sessions
  start on unless a session was opened with one of its own, given to the
  harness at every start, above what the harness saved as its default in
  the home; and a word the chart does not know on an agent's entry or
  the dreamer's fails the render, named with its entry (ADR
  0093, proposed; `scripts/check-session-model.sh
  CONTEXT`). `dispatcher peers`, `carman go --list` and `carman top`
  say which model a session started on and which last answered it.
  An agent's `effort:` (low to max; `agent.effort`
  for all) is the effort its harness is started with, in every start the
  platform makes; the queue's hard items take `queue.strongestEffort`, and
  an item may name its own; each run's record (`run.usage`) says its
  effort and a kind (its routine, or the label a message or a queue item
  carried with `--kind`), `unknown` where nothing said it (ADR 0082,
  proposed).

- Several accounts for the model (ADR 0055, proposed): the installation's
  definition lists them by name with the command that prints each one's
  credential on the owner's machine; `scripts/deploy.sh CONTEXT
  model-account [NAME]` says or changes which one the proxy holds, and
  usage readings count since the latest change.
  With `egress.model.accounts.enabled` (ADR
  0078, proposed) the meter holds
  every account's credential (`model-account --all`) and switches by
  itself: the account whose week ends soonest while it has room, another
  at 85% of that one's five-hour window until its reset, at most every
  half hour; a model whose own weekly limit is spent on the account
  held goes out on another that has room for it, the rest staying; it
  reads the account not held once an hour, records each
  switch as `model.account` and the owner is told in a line
  (`scripts/check-switch.sh CONTEXT`).
  With `mode: manual` there no rule runs: the meter holds the account
  the log names, and `dispatcher account hold NAME 'WHY'` changes it,
  for the owner, his machine and the agents listed in
  `egress.model.accounts.agents`; it says that every conversation loses
  its prompt cache and needs `--now` while a session is in a turn
  (`scripts/check-account.sh CONTEXT`). There too an account can be held
  for named agents only (`account hold NAME --for AGENT,AGENT 'WHY'`,
  `account release --for ...`; ADR 0081,
  proposed): their requests go out on it with no falling back, everybody
  else's on the account held, and readings say which account they are of.
  Sessions bound to accounts (ADR 0088,
  proposed; `egress.model.accounts.binding`: off, shadow, live): one
  account for a session while its prompt cache lives, placed by readings
  (five-hour accounts first; or, with `placement: soonest-reset`, the
  room that expires soonest, recorded beside each placement in shadow as
  shipped: ADR 0109, proposed), moved only by the API's refusal, or off an
  account the API answers past its limit on extra usage. Shadow
  records where each session would be and what that would have cost, and
  every request goes out as held; live sends a session's requests out on
  its account, keeps the sessions at work where they are, sends a refused
  request again on the account the session moves to, and a hold still
  brings everybody to one account. An account's rest, or its line, is
  told to the owner only when no account has room for a new session of
  its model, once until one has, saying when the first has room again;
  else it is `notice.withheld` with why (a rest on extra usage told as
  before; ADR 0150, proposed). `dispatcher account` shows it,
  `dispatcher account replay` checks the rule on the log's refusals
  (`scripts/check-binding.sh CONTEXT`). `extraUsage` says what is done
  about an account answered past a limit on paid extra usage: `avoid`
  (no new session there), `use`, or `compact`: a session with a large
  prompt is kept there until its harness has compacted (the pod's
  watcher types /compact; bounded in requests and time) and moves small
  (`scripts/check-compact.sh CONTEXT`); a session that leaves such an
  account is passed its answers with the rejected standing made allowed.
  With `leaveFull` (on with `compact` unless set) an account a reading
  shows at its weekly line (`weekFull` 0.98, a model's own `ownFull`
  0.97) is left the same way by its sessions, for an account with room
  (ADR 0131, proposed).
  The proof switch: `dispatcher account proof SESSION past|other|withheld`
  (`off`), by the owner or an agent in `proofAgents` (none as shipped),
  forges the standing on one session's answers for an hour at most, each
  act recorded as `model.proof.act` (`scripts/check-proof.sh CONTEXT`).
  Every account is read: the usage
  reading's job asks each account by name (a header the meter follows
  for that job's pods alone and takes off every request), which binds
  nothing and reads a resting account too
  (`scripts/check-reading.sh CONTEXT`).
  `dispatcher plan` (ADR 0077, proposed)
  says which account the proxy should hold now and over the next seven
  days, by arithmetic on the readings (each account's five-hour, seven-day
  and model's own weekly window, what a full five-hour window costs of the
  weekly ones, a share kept for the owner), and what an account loses at
  its reset if the proxy is elsewhere; with `dispatcher.plan.enabled` the
  advice is recorded as `budget.plan`. It switches nothing. What the
  usage is for is the owner's priorities (`dispatcher priority`,
  `internal/dispatch/budget`): each a share and a list of what is to be
  done under it, set by the owner or his machine, and the plan divides
  each account's room by them. Not built: work carrying its priority to
  the meter, and what a priority spent.
  What a point of each account's windows costs is measured in list-price
  dollars, from the meter's records (which say their account) set
  against the readings (`dispatcher limits`, `limits.rate`,
  `limits.reset`; ADR 0105, proposed), and with
  `dispatcher.limits.pace: shadow` the strongest model's pace to 99% of
  its own week is recorded (`limits.pace`), allowing nothing yet.

- The queue (ADR 0079, proposed): with
  `dispatcher.queue.enabled` the dispatcher works through the owner's list
  (`dispatcher priority add`) by itself: the next item that waits is sent
  to the agent it names (`--agent`, one of `queue.agents`; ADR 0117,
  proposed) or else the one the installation names, with the budget it
  names (`--budget`) for a lifecycle agent's task, on a model that is not the
  strongest unless the item is hard, while the weekly windows of the account held are at or under their line
  (ADR 0060), its five-hour window under the plan's ceiling, and the
  item's model not refused (where sessions are bound to accounts: on at
  least one account a new session may be placed on, the held reason
  naming each; ADR 0108, proposed, which the admission rule
  follows too); it is done with the
  first line of the run's answer (a lifecycle agent's: of its task's
  finish), or failed (`priority again ID` puts it
  back). `dispatch priority list` shows what runs, waits (and why), failed
  and was done. `scripts/check-queue.sh CONTEXT` tries it in a trial.
  An item or a task may name the repository its memory is about
  (`--scope repo:HOST/OWNER/NAME`), given to its session as `CMEM_SCOPE`
  over the agent's, a child taking its parent's; a session in no
  repository with none given has no scope made of its directory's name
  (ADR 0111, proposed). An agent makes tasks (children, or top-level by
  its grant), and adds items, only for itself or one whose `writtenBy` names it, and only the owner's task may
  have no budget: anyone else's naming none gets
  `sessions.messageBudget`, or its share of its parent's (ADR
  0115, proposed). Its top-level tasks, items and messages' tasks are
  within `addsBudget` on its entry, and given it where they name none
  (ADR 0120, proposed); another agent's message to a
  lifecycle agent by name is a task under the sender's `addsItems`,
  refused without one, and a lifecycle session's to its own agent is
  refused (a child, or its own session for a reminder); a vouched brief
  is not counted. A queue item's task says the agent that added it, and
  a top-level task tells the session that made it, or added its item,
  when it ends, by a message that never waits. A standing agent's pod
  names its session to make a task (ADR 0117, proposed).
- The model's credential at the proxy (ADR 0050): with
  `agent.modelCredential: proxy` agent pods hold a placeholder, and a meter
  beside the proxy puts the credential on each request to the model. It
  knows the caller by its pod's address (told only by the proxy, at a socket;
  the proxy takes nobody to its own or to closed addresses: ADR
  0087, proposed), refuses a pod that is no agent's,
  and records what each agent's pod used, by model and kind of token, as
  `model.usage` in the dispatcher's log; `dispatch status` sets each run's
  own report against it and says what kind a difference is (a run counts
  every call its process made, and says how it counted;
  `scripts/check-run-report.sh CONTEXT` tries it in a trial with a real
  harness and no model). It reads the account's standing from the
  answers' headers as `usage.observed`, so the reading job asks only a
  model nobody called, and holds an agent to its `proxyLimit` in weighted
  tokens (`dispatcher limit`; ADR 0064). It answers the harness's calls
  for who the account is (profile, bootstrap, roles) itself, with the
  API's 403 for a token without the profile's scope, and sends none on,
  so a session moved between accounts is never seen to move (ADR
  0156, proposed). `pod` puts the credential back in the pods.
  A roll of the proxy cuts no turn and needs no hold (ADR
  0178, proposed): the new pod serves first, and the old one's
  meter goes on until nothing is under way (`egress.model.drainMinutes`,
  15), the renewals of the two taking turns by a lock
  (`scripts/check-egress-roll.sh CONTEXT`, `HARNESS=codex` for both
  harnesses' turns; a check that changes its trial's proxy waits with
  `proxy_rolled`).

- The owner's attention (ADR 0036): an agent tells the owner with the
  installation's `notify-owner` command, and a job's conversation is kept
  so that the owner can resume it as the agent that had it, in a pod of
  its own (`scripts/deploy.sh CONTEXT agent resume ID`, ADR 0040). The dreamer's too: a report of its with questions for the
  owner (under the heading alone, and not a short "none": `cmem routine-questions`) sends one notice, or, where the dispatcher is on, a message he
  answers with `dispatch reply`; the dreamer is written to by name and
  writes to the owner and in answer (ADR 0070); agents named in
  `dreamer.writtenBy` may write to it too (ADR
  0083, proposed), and it to agents whose `writtenBy` names it (ADR
  0107, proposed). With `dreamer.questions.answerer` its questions go
  first to that agent, held to named tools: a task the dispatcher makes,
  under no grant, a few a day, with a budget and a deadline past which
  they go on to the owner; only the first answer of that task's session
  counts, and resumes the dreamer's run as its own follow-up; the
  dreamer acts on the evidence it checked and sends the owner what is
  left, in one message; and it settles agents' own observations that
  disagree by evidence it can check itself (ADR 0121,
  proposed). Every notice is recorded with who or what raised it
  and why: the dispatcher's as `notice.sent` (or `notice.withheld`), with
  the event behind a message it sent of its own, and each call of
  `notify-owner` as `notice.called`, by the image's wrapper of that
  command, failing open, the caller's claim, with the way the command
  says it went and why its first way failed (`NOTIFY_OWNER_RESULT`),
  the dispatcher's own notice task's call too; readers list them with
  `dispatcher notices`, without the words of others' notices (ADR
  0096, proposed), unless the owner names them in
  `dispatcher.noticeReaders` (empty as shipped): those read the words of
  every notice to him and of every message sent to him (ADR
  0134, proposed; not Slack itself). A notice task's attempt is bounded
  within its Job's deadline and tried again for about an hour, its wait
  doubling; one that still fails is `notice.failed` (`failed` in the
  list) and named in the next notice that goes, or one of its own after
  15 minutes, and never sent again (ADR 0152, proposed). In a conversation of its that the owner resumed, the
  dreamer records his answers as his word (`cmem note --human`), memory
  asking the dispatcher, with the pod's own token, who opened that
  conversation; refused in a scheduled run or a run for a message (ADR
  0097). A document for him to read or edit goes in a folder shared with
  his machine, where the cluster runs there (`agent.share`; ADR
  0098, proposed): each agent's own, at `/share` in its
  pods and no other agent's, named in the notice as he sees it, his
  edits read back from there; `agent-share` says how.

- The warm image (ADR 0041): agents' jobs start from the agent
  image with the harness already in it, made in the cluster by a job
  (`agent.warm`, `deploy/agent/warm-harness`, `scripts/deploy.sh CONTEXT
  warm run|log`) and kept in the installation's registry. On the local
  cluster it waits on the node's registry being reachable from a pod.
  Agents' harness version (ADR 0173, proposed): the
  vendor's channel (`HARNESS_CHANNEL`, stable), held at
  `agent.harness.minimumVersion` while the channel is behind it (the warm
  job builds the higher, and every pod's settings say `minimumVersion`);
  every pod runs the image's copy, the warm build's or the Dockerfile's
  pin (2.1.356), linked into its home, and installs nothing at its start
  where the image has one; a harness so linked does not update itself.
  A new version vetted first (ADR 0176, proposed;
  `agent.harness.vetting`, off by default): the warm job keeps warm on
  the version the dispatcher says is promoted and builds another onto the
  candidate tag (`harness.report`); the dispatcher gives it to a task of
  the named lifecycle agent on the check tier, whose session runs
  `harness-vet` (the rows of the matrix that exercise the harness, each a
  `check-parity.sh` run in a trial of its own, side by side, verdict
  given by `dispatcher harness vetted` from that session alone); all
  passed promotes it and starts the warm job, anything else holds it
  and tells the owner once. `dispatcher harness show|promote|hold`,
  `dispatcher status` and `carman top` say the versions and the gap to
  the channel; behind it past `behindAfter` (7 days) with nothing in
  vetting is told once. With it on, standing agents start from warm.
  `agent.harness.smallModel` names the harness's background model
  (`ANTHROPIC_DEFAULT_HAIKU_MODEL`). The whole path is tried on the
  stand-in by `scripts/check-harness-vetting.sh CONTEXT`.

- Services on the cluster (ADR 0037): agents reach the namespaces the
  installation names (`agent.namespaces`), and have a namespace of their
  own to run what a task needs (`agent.sandbox`, kubectl context `sandbox`),
  whose pods mount only restricted's volume types, none the node mounts
  itself, and whose claims ask for a class, never a volume by name or
  selector (ADR 0112, proposed;
  `scripts/check-sandbox-volumes.sh CONTEXT`: server dry runs, and one
  real claim and pod, removed after).
  A trial installation runs there (ADR 0054, proposed): `scripts/trial.sh
  CONTEXT up|check|deploy|list|down`, with `agent.sandbox.trial` for its
  dispatcher to start Jobs; each session's beside the others', its
  objects' names prefixed with its name. What its dispatcher makes stays
  the trial's maker's when its pod is replaced; what a session
  leaves in the sandbox is told to that session first (or the one above
  it, ADR 0138's path), and to the owner only where none can take it or
  an hour later (`dispatcher.sandbox.ownerAfter`; ADR
  0154, proposed).

- The dispatcher (ADR 0039, 0042): `cmd/dispatcher`, a service
  on the cluster with its own Postgres. It starts a task as a Job made from
  the job template of the CronJob its class names, and records in its log
  the end of every Job in the namespace, whoever started it. Every Job it
  makes, as every template's, is kept no longer than
  `agent.keepFinishedSeconds` after it ends (a watch's an hour at most):
  a finished pod keeps its image on the node (ADR 0158,
  proposed). A session's pod whose Job the cluster still runs past its
  deadline (the cluster can apply it hours late) has its attempt
  held by the runner (`task.overdue`), so that the Job's own end is the
  one told, not "ran too long" before it (ADR 0166,
  proposed). Its dump is in the nightly backup. `scripts/deploy.sh CONTEXT dispatch
  status|log|submit|dump|restore`.
- Schedules, notices and usage (ADR 0043): the dispatcher starts
  work on cron schedules from the values (`dispatcher.schedules`, or
  `dispatched: true` on an agent, whose CronJob is then a suspended
  template), records `run.missed` for a CronJob's tick with no Job, tells
  the owner of failures and of what did not happen through a `notify` task
  (withheld as `notice.withheld` until `dispatcher.notices.enabled`), and
  keeps the account's usage: hourly readings (`agent-usage`,
  `usage.observed`) of every model the definitions name, the cheapest
  every hour and the others every six hours, a refusal for a limit
  recorded as a reading (ADR 0052, proposed), taken only from the meter
  and the reading job's pods by their own token (ADR 0116,
  proposed), and each routine run's cost
  (`run.usage`), shown first by `dispatch status`, each model's standing
  most constrained first. The dreamer, the backup and the warm job are
  moved onto it each by a value (`dispatched`), and places of its limit
  can be kept for scheduled work (`dispatcher.reserve`, ADR 0059,
  proposed). An admission rule that holds low-priority work
  while a usage window is high, and a task whose ladder starts with a
  refused model, is built and off; with `mode: curve` it holds it while a
  window is ahead of a line to its reset (ADR 0060, proposed), and
  `usage.room` says what a window will leave unused. A schedule, an agent or a
  submitted task may start `after` another (ADR 0062, proposed).
  A scheduled run's time runs from its start (ADR 0159,
  proposed): a lifecycle agent's routine has its deadline set as its
  session's pod is started, waits for that until its `start_by` or the
  schedule's next run, and one never started by then did not run
  (`lifecycle.routine.not-run`, told once with the hold and since when,
  not as a failure); a Job's tick is timed from its `task.started`, and
  past its `start_by` is told not started and starts late (ADR 0059).

- Messages (ADR 0045): sessions, agents by name and the owner
  write to each other with `dispatcher peers|send|reply|inbox|message`
  (the owner: `scripts/deploy.sh CONTEXT dispatch send TO 'TEXT'`). A
  message is an event in the dispatcher's log; an agent's pod proves which
  agent it is with a token the cluster makes for the dispatcher; the
  harness's hooks carry a message into a running session (between tool
  calls, at the end of a turn, or waking an idle one), and a message for a
  session that is not running starts it again as its agent. Who may write
  to an agent (ADR 0047): the owner, its own sessions, an
  answer, and the agents its `writtenBy` lists. `scripts/check-trial-messages.sh
  CONTEXT` tries it between a trial's agents with a real harness and no
  model. A message for a conversation that was not kept is read in a new
  one, told so. A message can be asked
  for at a time (`dispatcher send --at TIME TO 'TEXT'`, `dispatcher
  timed`; ADR 0074, proposed): kept as an event and
  sent then as an ordinary message, which is how a session keeps a
  promise to do something at a time. A message the dispatcher sends of
  its own needs no answer, says so as it is handed over, and an answer
  to it is refused in those words (ADR 0165, proposed).
- Sessions on the owner's own machine (ADR 0049): a place
  (`dispatcher.host.place`) with the dispatcher's `host` token, its
  sessions `PLACE/NAME` named for their directory. They write as the owner
  may but are not the owner; a message for one that is not running waits
  for the next session of its name there. The same hooks, installed from
  `adapters/claude-code` (or on Codex, `adapters/codex`'s
  `dispatcher.hooks.json`, with `DISPATCHER_SESSION_KIND=interactive` for
  one at a terminal; an idle Codex is not woken, ADR 0148) with
  `.local/dispatcher.env` (`scripts/deploy.sh CONTEXT env`); the dispatcher a LoadBalancer on the
  local cluster's port 8379. `dispatcher attend` run there says
  when a session's harness has gone and runs the machine's notice command
  for a message that waits; it opens nothing (ADR
  0076, proposed).
- A standing agent's sessions (ADR 0053, proposed): `dispatcher attend`
  in its pod says when a session's harness process has gone (recorded by
  its `SessionStart` hook), and opens again with `agent-open --reopen` a
  remembered session a message waits for, with a backoff, telling the
  sender why when it does not. At its start the pod opens again, a few
  at a time (`agent.reopen.atOnce`, 3; `agent.reopen.atStart: false` for
  none), the sessions the dispatcher says were busy or idle when the last
  pod went and nobody closed, and those it remembers, each on its
  conversation, directory and model, said to be the pod's start; one whose
  directory is gone is listed in the pod's log with why (`dispatcher
  reopen`, `agent-open --start`; ADR 0129, proposed). A session at work
  when the pod went (in a turn, or idle with a command or subagent its
  hook said it left running, or an open child task) is sent by the
  dispatcher, once it is open again, a note as a message, which it takes
  in a turn with nobody at it: the pod restarted at that time, what it was
  doing, its background shells, monitors and watchers there are gone, its
  timed messages, watches and child tasks are kept, and to check what it
  waited on; one idle with nothing is left idle; a note not taken in
  `waitNotice` is told to the owner once, by name (ADR 0161,
  proposed; `scripts/check-unheard.sh` part 5). Opened without the
  dispatcher's word (`agent-open --all`), or by the watcher for a
  message, one on a conversation from before the container is given that
  note as its first prompt (ADR 0136); a lifecycle session whose pod went
  without saying so is told by a message which of its registered
  commands ended with it (`dispatcher reopen --note`; ADR
  0136, proposed). A session stopped at the plan's usage
  limit, and a run for a message that did, are told to whoever waits on
  them, the message sent again once after the reset if asked
  (`--again-after-limit`; ADR 0067). A pod's client refused again and
  again is recorded once and shown, a session idle with no listener is
  given a turn by a line the watcher types into its window when nobody
  is at it (`agent-wake`; on Codex queued in Codex itself, a person there
  or not: ADR 0181, proposed), and a message that has waited ten minutes is
  told to its sender (ADR 0075,
  proposed; `scripts/check-unheard.sh CONTEXT`). A turn that ends on an
  error of the model's API runs the harness's `StopFailure` hook, not
  `Stop`: the session is then idle and listening, `session.cut` is
  recorded, and the dispatcher tells it to go on after a minute, with a
  wait that doubles, five times at most (ADR
  0080, proposed;
  `scripts/check-cut.sh CONTEXT`).
- The node's disk (ADR 0124, proposed): with
  `agent.caches.bound`, agents' pods hold Go's build cache, npm's, pnpm's
  and pip's to it (`dispatcher caches trim`: oldest first, never what a
  build used within `agent.caches.keep`; npm's content only after its
  index; at a standing pod's start and hourly, and in session pods on the
  shared caches), and with `dispatcher.disk.enabled` the dispatcher reads
  each node's free space from its kubelet (`nodes/stats`) and tells the
  owner once per line crossed (`node.disk.low`, 25Gi and 15Gi; every line
  but the last only after an hour under it, `dispatcher.disk.after`, and
  recorded withheld if it came back sooner), and when it cannot read
  (`node.disk.unread`).
- A work tree a lifecycle agent's sessions share (ADR 0142,
  proposed): `sharedWork: SIZE` on its entry, one claim at `~/work` in its
  sessions' pods with a mirror per repository, a worktree per task
  (`dispatcher tree add --task ID URL`) and pnpm's store, whose files the
  worktrees link to; each pod's supervisor sweeps the worktrees of settled
  tasks hourly, keeping first what no remote has, and `tree add` puts it
  back for a woken session.
- Maintenance windows (ADR 0135, proposed): the
  owner or his machine (never an agent in the cluster) opens one for a
  planned stop, `dispatcher maintenance open 'REASON' --expected 10m`
  (`scripts/deploy.sh CONTEXT dispatch maintenance ...`), and its opener
  closes it (`close ['WHAT I SAW']`; `show [N]`). One at a time, 30
  minutes at most, ended at the cap whatever happens, never extended,
  an hour between windows (and none before the last is settled) and
  three in 24 hours. While it is open the
  notices a stop explains (a Job, pod or session ended, a reading not
  taken, a missed run) are held and recorded (`notice.withheld` with the
  window); messages, `notify-owner` calls and other notices are not. At
  its end one notice says what failed, what came back as the dispatcher
  checked for itself, and what has not; what is not back 15 minutes
  after is told as usual. A lifecycle session idle when its pod went,
  with nothing that wakes it (no turn, registered command, wake, open
  child or timed message), its pod made on demand, is not needed back
  and never told (ADR 0165, proposed). `carman top`
  shows an open window.
- The node's build slots (ADR 0133, proposed): with
  `agent.buildSlots.count` (2; 0 none), a heavy command in any agent's
  pod (go test, build, vet or install; tsc, jest, vitest, turbo's
  tasks; a build, test, typecheck or lint script through npm, pnpm or
  yarn; `scripts/test.sh`) takes one of the node's slots first, through
  the image's wrapper first on PATH (`build-slot`, `dispatcher slot
  run`), waits while none is free and gives it back as it ends; one run
  inside it is part of it. The dispatcher holds them as leases renewed by
  the holder (a renewal is one row's write, outside the write lock; a
  killed pod's freed within `lease`, 90s, not counting the dispatcher's
  own outage; a hold past `maxHold` recorded, not taken back; a slot only
  to a waiter heard from lately; a stopped waiter's place kept a minute),
  records grants with their waits, gives, lapses and runs without a slot
  (`slot.*`). In mode `on` alone the wrapper stands between a command
  and its caller: it applies the bounds (Node's heap where unset, one
  workspace at a time), runs its command under a guard that ends it if
  the wrapper is killed, ends as the command does (its code, or killed by
  its signal; the give left to a helper nothing waits for), waits through
  the dispatcher's outage once it has its place, and runs unslotted,
  said, when a first ask has no answer for `unreachable` (a refused
  connection: at once). Mode `record` (as shipped; the owner's
  `dispatcher slots mode on|record|off|default`, read at each ask): one
  ask of 2s at most, then the command replaces the wrapper (`exec`),
  unbounded, a helper beside it renewing and giving the lease; each end
  records the wait it would have had. Off, no slots, no answer: `exec`.
  A heavy command run without a slot, on any path, is marked so
  (`BUILD_SLOT=none`): `scripts/test.sh` asks once. `dispatcher slots`
  (with a line a day), `dispatcher status` and `carman top` show them.
- What the pods use (ADR 0132, proposed): with
  `dispatcher.usage.enabled` the dispatcher keeps each pod's memory
  working set and CPU each minute from the kubelets' summaries, with whom
  it is for (derived from labels, controllers and its records of sessions;
  why not, where not), each node's CPU, memory and I/O pressure, each
  pod's wait to be scheduled (`pod.unscheduled` after a minute, with the
  scheduler's reason); a day of minutes, eight days of five minutes, 92 of
  hours; read with `dispatcher usage pods|pressure|waits`. Whatever the
  flag says, each start's wait for a place in its pool (`task.started`'s
  `queued`) and each session's start or wake's wait for room
  (`lifecycle.session.starting`'s `room_ms`) are recorded, and the schema
  moves on deploy.
- `carman go` (ADR 0057, proposed): `cmd/carman`, the owner's way to a
  session from any directory. It lists the dispatcher's sessions, those
  waiting on him first (a turn finished counts only where it is his to
  see: one another opened that he never went to is `not yours`), and
  goes to one: `kubectl exec` into a standing
  agent's pod, at a view of its own (`agent-view`: a tmux session that
  holds that one window, with no status line and no prefix; ADR
  0071), attached again after a
  dropped connection or a pod's restart with `--keep`; a job's kept
  conversation that is open in its own pod is attached to there, and no
  other pod made; a standing agent's session the owner closed is opened
  again in its pod, on its conversation, when he goes to it. A session of
  a task (ADR 0099) is listed with its tier and task, and going to it
  wakes it for him (restored first if it is in the store), opens it at his
  terminal in its pod, recorded as his opening, and suspends it a grace
  after he leaves (ADR 0104, proposed;
  `scripts/check-session-attach.sh CONTEXT`). `carman go --new NAME [--in AGENT]
  [--dir DIR] [--model MODEL]` opens a session in a standing agent's pod
  (`agent-open` there, so the pod remembers it) and goes to it; a name
  taken there is refused.
  With an agent whose entry says `lifecycle: attended` (ADR 0118,
  proposed), `--new NAME` opens the owner's conversation with it
  instead: a named top-level task of the agent whose session is woken
  for him at his terminal (`POST /v1/lifecycle/open`), in `--dir` on a
  node directory of the agent's or on its volume, closed only by him
  (`carman go --close NAME`). A message to it by name is refused but
  from the owner and his machine; each headless turn of a conversation, and a child's
  first turn under one, is told he is not there; a plugin its pod could
  not install is on the session's record and said at attach; the list
  says when he last went to each. Its conversations have a pool of their
  own (`sessions.attended`: maxRunning, grace, podDeadline, coldAfter),
  are never handed over or nudged, and have no budget, while he is there
  or away; their children's budgets are as ADR 0115 gives them (an away
  budget and a child cap are later work). There may be several attended
  agents, `sessions.attended.default` the one `--new` takes without
  `--in`; one may hold `addsItems` for agents that are not attended, and
  with `workFrom: AGENT` its pods and its children's share that standing
  agent's `~/work` at the same path, the Job policy admitting the claim
  to that agent's sessions alone: how the platform's directing session
  becomes a conversation (ADR 0119, proposed).
  `scripts/check-attended.sh CONTEXT [model]` tries the conversations in
  a trial with a real harness: the stand-in, a plugin from a marketplace
  served there, the full pool and a cold restore, timed; and, with
  `model`, auto mode's classifier on the model, at his terminal and in a
  headless turn.
  A session's record says who opened it, by the opener's word given
  before it starts and not by the session's own (ADR
  0091, proposed): the owner from his machine, a
  session of the pod (`agent-open`), the dispatcher for a task, the pod's
  start; who opened it again, and who closed or forgot it (`agent-open
  --close NAME`); shown by `dispatcher peers`, `carman go --list` and
  `carman top`.
  A task records whose words it traces to (ADR 0127,
  proposed): from the caller's token and what began the turn of the
  session that made it (typed at a terminal he asked to go to, whose
  `carman go` said the key that submitted it, a
  message and from whom, a queue item, a routine), the latest cause
  that is not the owner's winning; a wake that is not his (a child's
  end, the dispatcher's word, the session's own reminder or command)
  is its own cause, never his, and `unknown` is said where not known;
  said in its first turn (`Request from:`), `dispatcher task show`,
  `carman go --list` and `carman top`.
  A session of a task another session made asks that session, not the
  owner (ADR 0138, proposed): its message to the owner,
  and its `notify-owner` (whose wrapper asks `dispatcher notice --maker`
  first, by the pod's token), go to the session that made its task (a
  child's: its parent's), or past one closed or forgotten the one above,
  noted as written to the owner, the sender told; the owner's notice of
  a message names the session a reply would reach. With
  `dispatcher.notices.shortAnswers` on, a lifecycle or interactive cluster session leads with
  `carman go PREFIX`, other messages with `carman show ID`. A routine
  without a conversation and the dispatcher's own messages offer no
  reply. `carman reply ID 'TEXT'` answers as the owner. `carman why NUMBER`
  shows the exact record, including any log tail, and `carman why TYPE`
  the latest ten of its kind. `carman show` also takes `task ID`,
  `maintenance ID`, `notices` or `improvements`. Install the new client
  before deploying the notices (ADR 0180, proposed).
  `carman top` is a live screen of it all (sessions, what runs, the
  queue, accounts, spend, the cluster's pods), read-only, `--once` as text.
  `carman status|plan|queue` print the dispatcher's client's `status`,
  `plan` and `task list --items` (`carman queue add|drop|first|again` its
  `priority add|drop|first|again`), and `carman inbox [--read]` and `carman read
  ID` show and mark what is unread for the owner, as the owner (the token
  in the file `CARMAN_OWNER_TOKEN_FILE` names). `carman asks`, `carman
  give ASK [--yes]` and `carman no ASK ['WHY']` answer a task's ask for
  more by its message's id (or the task's): the task keeps its latest
  ask, give shows it and where the task stands and gives what it asked
  after y/N, no sends WHY to the asking session as the owner's answer,
  and an ask answered, asked again since or of a finished task is
  refused; the ask's notice names them, or `scripts/deploy.sh` where
  `dispatcher.notices.shortAnswers` is false (ADR 0162, proposed;
  `/v1/lifecycle/asks`). Going to a session marks
  read what it sent him and records the visit, and the list says which
  sessions need him: those with unread messages, and those that finished
  a turn since he last went to them (`idle, finished 07:25, not seen`).
- The definition from within (ADR 0056, proposed): an agent with
  `definition: true` reads the installation's definition in its pod
  (`agent-definition clone|update|propose`), and its proposal, a message
  holding a patch, is applied on the owner's machine by `scripts/deploy.sh
  CONTEXT definition apply MESSAGE-ID`, which deploys nothing.
- The owner's token off the cluster (ADR 0051, proposed): the dispatcher
  knows only its SHA-256; the token is in `.local/dispatcher-owner.token`,
  and `scripts/deploy.sh CONTEXT dispatch ...` runs the client on the
  owner's machine with it (`dispatch owner-token new|back`). Agents
  listed in `dispatcher.readers` read `dispatcher status|plan|log` in
  their pods too (each of them: the client shows the pod's own token
  also where a job's template set the shared `DISPATCHER_TOKEN`, as in a
  lifecycle pod), reading only, with the words of messages that are not
  theirs withheld.

- A trial's agents reach the model (ADR 0065,
  proposed): with `egress.model.trials.enabled` the meter listens on a port
  of its own for trials, which serves the model and nothing else, knows a
  caller by its pod in the sandbox (labels `trial` and `agent`), records
  its use as `trial/TRIAL/AGENT`, and passes only the models and the counts
  of requests and weighted tokens a day the installation allows (a pod
  there names its trial itself; ADR 0113, proposed). `scripts/trial.sh` with
  `TRIAL_MODEL` and `TRIAL_AGENT_BASE` gives a trial's agents that address,
  a placeholder, and an image with the harness and the checkout's code.

- Who comes in (ADR 0066,
  proposed): the proxy admits only the pods that leave through it, isolated
  or not; an isolated namespace names who a load balancer's traffic comes
  from (`memory.service.admitFrom`, `dispatcher.service.admitFrom`: a CIDR
  or another namespace's pods by label), and the local cluster's values are
  isolated. `scripts/check-ingress.sh CONTEXT NAMESPACE` tries every way in
  from where each caller is. The network knows a new pod a moment after it
  starts: `dispatcher ready` waits once, first, in every agent pod
  (`agent_setup`) and a watch's job.
- A trial's own proxy and meter (ADR 0068,
  proposed): `TRIAL_PROXY=1 scripts/trial.sh CONTEXT up` gives a trial the
  chart's egress proxy and meter from the checkout, in front of
  `dispatcher stand-in` (the model API's shapes and ADR 0064's headers, no
  model; a conversation may script the tools it asks for, or the check
  give it a script) or, with `TRIAL_MODEL`, chained to the installation's meter for
  trials; with `TRIAL_FORWARD` as well, the stand-in answers the sessions
  and sends on only requests shaped as the harness's local auto-mode
  classifier's, the meter for trials their bound (ADR 0117), on the
  model the trial names it (`CLAUDE_CODE_AUTO_MODE_MODEL`). A check that
  calls the model there names none of its own: `scripts/trial.sh CONTEXT
  allowance [claude|codex]` says which the installation lets trials use,
  the first of a provider its cheapest (ADR 0157). `scripts/check-trial-proxy.sh CONTEXT` tries metering, the
  standing read from headers, a limit at the proxy and a credential's
  reload there. `scripts/check-stand-in.sh CONTEXT` sets the stand-in's
  answers beside the API's, a real harness asking both, and fails where
  the stand-in says what the API does not. The stand-in also answers as
  the plan's backend Codex asks (ADR 0148, slice A4: the Responses API's
  stream, use, standing headers, model list and refusals, the script's
  tools turned into Codex's, one of a namespace as `NAMESPACE__TOOL`;
  the model list is the pinned release's own); with `HARNESS=codex` the check has a real
  Codex complete a scripted turn against it (`dispatcher stand-in try`),
  and its comparison with the backend goes through the installation's
  meter for trials (A5).

- Codex under a ChatGPT plan, in a trial (ADR 0147,
  proposed): `TRIAL_HARNESS=codex` lays one pinned release of
  the Codex CLI (`deploy/agent/codex-release`, held to its digests: the
  binary, its host for the model's commands and its `bwrap`) over the
  trial's agent image; with `TRIAL_CODEX_SIGNIN=1` and `TRIAL_PROXY=1`
  the trial's proxy holds a person's sign-in (a secret that person made,
  read and mounted only under that switch, by the renewal
  `codex-credential`, the one refresher) and the pod a placeholder that names no account;
  the trial's meter puts the sign-in on, as an installation's does (A5); a job of
  the trial (`deploy/codex-trial`) runs a `codex exec` turn with memory by
  `AGENTS.md` and one with today's two hooks, and one with `cmem hook
  codex` that `scripts/check-codex-hook.sh CONTEXT` runs alone (recall
  before a command and after a failed one, and a blocked `Stop`, each in
  the conversation Codex kept; ADR 0148, slice A6).
  In an installation (ADR 0148, slice A3): `egress.codex` gives its proxy
  that renewal (the sign-in's secret in its container alone, a renewal's
  `seed`), and the plan's host closed to what names the person; a pod holds the image's
  placeholder and fetches the pinned release (`codex-fetch`); `codex-check`
  on a schedule is the alarm, and `scripts/check-codex.sh CONTEXT` runs it
  against the installation, setting the turn's `model.usage` records
  (provider codex) against what Codex said the turn used, and the proxy's
  log of the plan's host (`x-codex-plan-type=-`) against the plan's kind;
  a renewal that fails is told to the owner by the renewal itself, through
  the dispatcher's log (`renewal.failed`, by the proxy's pod's token for
  its renewals, mounted in the renewal's container alone; the dispatcher
  takes it from nobody else but the owner, and records a refusal as
  `renewal.refused`, ADR 0153; the notice composed
  there): once for each kind in a row of failures, a refusal of
  the sign-in at once as one that needs a new sign-in, the others once
  they have kept on six hours or half the margin is left, each with the
  time the token has left and nothing of the token or account; a token
  the plan's host refuses (a 401, or a 403 that is the sign-in's) the
  meter asks the renewal to renew at once, by a file in a volume the two
  alone share, at most once in `egress.codex.refreshOnRefusal` minutes,
  and tells the owner once if the renewed token is refused too
  (`model.codex.refused`; ADR 0155), or if ten minutes after an ask it
  still holds the token refused and the renewal told of no failure
  (`model.codex.unanswered`; ADR 0169); a deploy
  gives the renewals a new image (and so restarts the proxy) only when a
  script of `deploy/agent` they run, as the chart renders them, changed
  (`scripts/renewal-files.sh`);
  `scripts/check-codex-credential.sh` and `scripts/check-codex-pod.sh` try
  the renewal and the alarm against stand-ins, with no cluster.
  The agent image carries the release and Codex's managed configuration
  in `/etc/codex` (the memory's hook, run with no trust asked; its own
  memory, analytics, update check and plugins off), and each start lays
  out `CODEX_HOME` from the entry (`dispatcher harness codex-home`:
  `config.toml` with the MCP servers and `CLAUDE.md` as a fallback name,
  the placeholder, the home's instructions as `AGENTS.md`, the skills;
  after the plugins are installed, of each the entry names its skills
  linked as `PLUGIN:SKILL` and its MCP servers as `plugin_PLUGIN_SERVER`,
  what else it has, hooks, commands and agents, on the session's record:
  slice C5, `internal/harness/plugins.go`, `check-attended.sh` with
  `HARNESS=codex`);
  `child-harness TIER` starts a Codex tier's `codex exec` in bypass, only
  from a pod whose entry's effective mode is bypass (or auto with the tier
  released), and the pods of an entry with a free
  shell not in bypass refuse every Codex session
  by a root-owned
  `/etc/codex/requirements.toml` (slice B1;
  `scripts/check-codex-config.sh CONTEXT`, a turn against the stand-in).
  An entry's deny rules (`agent.deniedTools`, `agent.permissions`, its
  own) are held on a Codex in bypass by the managed hook (slice B5):
  `dispatcher hook codex --permit` before every tool, reading the pod's
  rules from root's `/etc/codex/permit.json`, a rule on a command held
  on each simple command of a line as the shell reads it
  (`internal/harness/shell.go`, `permit.go`), what passes no hook
  switched off by root's requirements, and the tools the pinned release
  offers each kind of model held to the seam's table by
  `scripts/test.sh` (at a change of the pin, write anew
  `cmd/dispatcher/codex-release-models.json` with `dispatcher harness
  codex-models` and `internal/harness/testdata/codex-release-tools`; ADR
  0182, proposed); the hold is of
  the honest path (ADR 0148, decision 9, says what a session can do
  about it; `scripts/check-codex-permit.sh CONTEXT` tries the five
  conditions). A restricted entry (`tools: memory` or a map) is held
  the same way to an allowance beside the rules (slice C4,
  `internal/harness/restricted.go`): what its tools name and nothing
  else, the reading programs on paths inside its directories, its
  limits told at `SessionStart`; a change that lets the hook allow more
  (a reading program, a flag, a message command) is a change to what
  such an entry can do, and its refused tables in `restricted_test.go`
  grow with it. Its routines (the dreamer's too, whose allowance the
  chart lays as `_dreamer.json`) run on a Codex rung under that hold
  (slice C7), and the first harness gives a restricted routine the same
  memory commands (`harness.MemoryCommands`), not `cmem *`.
  Beside the memory's, the managed hooks run `dispatcher hook codex`
  (slice B2): a headless session on Codex is registered, busy and idle,
  and handed its messages after each tool call and, at its turn's end, as
  a blocked `Stop`; a start names the session in
  `DISPATCHER_HOOK_SESSION`, which Codex's commands are not given
  (`scripts/check-trial-messages.sh CONTEXT` with `HARNESS=codex`).
  Jobs (slice B4): a routine's rung on a Codex tier is a `codex exec`
  attempt (`cmem routine`, its ladder as written in
  `CMEM_ROUTINE_LADDER`; every rung asked of the seam first), a run for a
  message on Codex is `cmem turn`'s (`agent-resume` asks `cmem turn
  --which`), its conversation kept in `codex/` of the job's kept
  conversations; a run's use is its conversation's growth by Codex's
  files, the plan's limit known by Codex's words; a queue item on a Codex
  tier runs where its agent's runs are not tasks
  (`check-run-report.sh`, `check-queue.sh` with `HARNESS=codex`).
  The meter's second provider (ADR 0148, slice A5; `egress.codex` needs
  the meter): the proxy hands the plan's host to the meter at a socket of
  its own (`internal/dispatch/meter`, `Codex`, beside the first
  provider's `Proxy`, unchanged), which puts on the sign-in the renewal
  writes, counts a turn and reads its use from the stream (in the first
  provider's names, so a budget is the same number on either harness),
  passes the model list, answers the account's settings itself, gives
  the plan's standing to the reading job alone, refuses the rest with a
  403 Codex takes as final (`inference_hook_denied`; a 503 for what
  passes in a moment, which Codex asks again) and a WebSocket with
  426, holds no turn's body (scanned as it passes), takes the plan's kind off, and records `model.usage` and
  `usage.observed` with `provider: codex`; the meter for trials takes
  `/backend-api/` too. Planning per provider (slice C6): the usage
  reading's job asks Codex's plan its standing each run with no model
  (`dispatcher reading --codex`, `USAGE_CODEX`), which the meter answers
  to it alone and records; the queue's hold and the admission rule judge
  work on a Codex tier on Codex's account alone and other work on none of
  it, Codex's refusals the plan's; `dispatcher plan` and `limits` add
  Codex's account, reckoned on its own readings and use
  (`check-reading.sh`, `check-queue.sh` with `HARNESS=codex`). The proxy refuses a WebSocket at the plan's host
  itself (426 in Codex's shape) before the meter; `egress.codex.upstream`
  (default the plan's host) is where the meter sends the plan's requests,
  and another (a trial's stand-in or meter for trials) takes the model's
  credential, with no renewal. `egress.watched`, `egress.codex.atMost` and
  `atMostEvery` are gone and fail the render. A trial with
  `TRIAL_HARNESS=codex` and `TRIAL_PROXY` has `egress.codex` on, its meter
  sending the plan's host to the stand-in or, chained, to `TRIAL_MODEL`;
  `TRIAL_CODEX_SIGNIN` keeps the real host and the renewal
  (`scripts/check-trial-proxy.sh` and `scripts/check-proxy-reach.sh`
  with `HARNESS=codex` and `TRIAL_AGENT_BASE`).
  A task's session on Codex (slice B3a): the supervisor runs each turn as
  `codex exec [resume ID]` (the seam's headless turn, shared with B4), in bypass where decision 9 lets
  it, with `CODEX_HOME` on the session's volume; the id Codex chose is kept
  on the session's record as Codex names it (`conversation`), found again
  from the conversation file by a pod that ended before keeping it, and
  resumed by every later pod; a failed turn says by Codex's code whether
  the plan's limit refused it (held until its reset) or it was cut
  (`scripts/check-session-runner.sh CONTEXT` with `HARNESS=codex`).
  Slice B3b: the list starts such a session; the hook counts Codex's
  compactions (`PostCompact`) and asks the gate at `Stop` (a command
  Codex left running, known by `CODEX_TOOL_CALL_ID`, refused once and
  ended at the second; a subagent still working, of either form, by its
  own conversation's file: `internal/harness/codexgate.go`); a pod only to compact runs `codex app-server`;
  the meter tells a Codex answer by `Thread-Id` (`Session-Id` is the root
  thread's, shared by its subagents) and the lifecycle takes the
  session's own conversation as main; the cold copy keeps `CODEX_HOME`
  whole and the archive its conversations and marks alone; a follow-up
  from `forgotten` begins another conversation; a routine as the
  session's first turn is its one conversation (`harness.WriteCodexMark`,
  `CMEM_ROUTINE_SESSION_HARNESS`). `scripts/check-session-life.sh`,
  `check-session-tier.sh`, `check-session-tier-trial.sh` and
  `check-session-schedule.sh` with `HARNESS=codex`.
  A standing agent's session runs on a Codex tier (slice C2): `agent-open
  --model` takes a tier, and the seam says which harness, model and
  conversation a start gets (`dispatcher harness session`); on Codex it is
  Codex's TUI in bypass in the window, every open a turn (Codex runs its
  hooks only once one begins). Its hook at a terminal writes the pod's
  record of the process (a third field, the harness) and which
  conversation the named session is (`~/.config/agent/codex-sessions/NAME`).
  It never listens: the line the watcher queues in Codex (`codex queue`,
  `harness.CodexQueue`; ADR 0181, proposed) is its only wake, and starts a
  turn of the message's, not of who is at the window, whose half-typed
  line stays; where Codex starts none (after a turn a person stopped) the
  line is typed where nobody is there, the empty prompt asked of the seam
  (`dispatcher harness empty-prompt`), and a person there is told once a
  message; the supervisor does the same in a session's pod. A turn
  cut by an error, which Codex tells no hook, the watcher reads from the
  conversation and says, once. `dispatcher harness conversation ID` reads
  either harness's conversation (`scripts/check-unheard.sh`,
  `check-timed.sh`, `check-cut.sh`, `check-session-model.sh` and the
  standing parts of `check-skills.sh` and `check-lead-tasks.sh`, with
  `HARNESS=codex`).
  Across harnesses (slice C1): `dispatcher task handover ID --tier T`
  starts the next session on another tier and its harness, the task with
  it; `dispatcher task move ID --tier T 'WHY'` (the owner, a parent's
  session or the task's maker) ends a session that cannot hand over and
  starts the next with a hand-over the platform makes from the records,
  to which the next pod adds the working tree's state no commit holds and
  a digest of the last texts of the old conversation, either harness's
  (`harness.LastSaid`); the list's `across` row is gone
  (`check-session-life.sh` with `HARNESS=codex`, its part `across`).
  A person at a task's session and the owner's conversations on a Codex
  tier (slice C3): the session's supervisor opens Codex's TUI on the
  conversation on record in bypass (`harness.CodexTUI`; an attended
  entry needs its tier released), the hook tells it busy, idle and the
  conversation Codex chose, and the supervisor reads a cut turn from the
  conversation, says an idle Codex idle where no hook does, and starts
  its turn for a message that waits (ADR 0181) (`check-session-attach.sh`, `check-attended.sh`,
  `check-attended-director.sh` with `HARNESS=codex`).
  A tier can give each harness a config and a relative weight for new
  tasks and queue items, chosen once at creation (ADR 0179).
  Legacy splits (ADR 0172) still work.
  `--fixed-tier` skips it. `dispatcher tiers split-report [--since 168h]`
  compares outcomes. `scripts/check-tier-split.sh CONTEXT` tries both
  harnesses with the stand-in under `HARNESS=codex`.
  The fallback by rule (slice C8): a tier's `else` (`tiers.work.else:
  work-codex`, a tier on the other harness, the owner's word) has the
  dispatcher move a task of it whose turn failed while every account of
  its provider refuses (or whose turns were cut as often as it is woken
  again), and start new work of it there while that lasts, each recorded
  and told to the owner in a line (`scripts/check-fallback.sh CONTEXT`).
- Codex's sandbox in a pod (ADR 0149, proposed): an
  experiment with a written answer, and no setting of the chart.
  `scripts/check-codex-sandbox.sh CONTEXT` makes a trial's agent pod again
  with each security setting tried (a user namespace of its own, `/proc`
  unmasked, no seccomp profile) and runs `codex sandbox` in each, with no
  model and no sign-in; where a pod has no profile,
  `deploy/codex-trial/codex-seccomp` lays the runtime's default profile by
  hand with a few calls more, to say which the sandbox needs. It fails
  where the answer no longer holds (the sandbox starts in a pod as the
  platform makes it); `--no-cluster` is its part in `scripts/test.sh`.
- The check matrix of ADR 0148 (proposed): `scripts/check-parity.sh
  CONTEXT [claude|codex|both]` runs every row (a check, or a benchmark with
  `--bench`) for each harness and prints the table (`pass`, `fail`, `not
  yet`, `part`, `inconclusive`, `n/a` with the record's reason,
  `skipped`); both harnesses are equal when it ends well for `both`. Each
  row's script sources `scripts/harness.sh`, takes `HARNESS` (claude
  unless set) and says first which harnesses its side is built for (as
  yet the first harness's, but for the checks of Codex alone); a new `scripts/check-*.sh` needs a row
  and that line, which `scripts/test.sh` holds it to. Sourced,
  `scripts/harness.sh` clears what names the installation the check is
  run beside (`scripts/clean-env.sh`), so a check run by hand in a pod
  reaches none of it; a check of an installation by design names
  `CONTEXT` and says `harness_installation 'WHY'` next, to have the
  environment back (ADR 0153).

- Triggers (ADR 0063, proposed): `dispatcher.rules` start a task of a
  class when an event of a kind is in the log (`internal/dispatch/trigger`):
  once per event, at most so often (`rule.held` otherwise), never for a
  rule's own run, the run told what triggered it in `TASK_TRIGGER_*`.
  `dispatcher.watches` are jobs with no model that ask a source on a
  schedule (`dispatcher source`) and tell the dispatcher a digest, which
  records `watch.changed`; `dispatcher.hooks` are doors at
  `/v1/hooks/NAME` for calls signed with the hook's secret. Only tokens,
  not text, are kept from outside and handed to a run.
  `scripts/check-triggers.sh CONTEXT` tries it all in a trial.

- The improvement loop (ADR 0058, proposed): the list of what should be
  improved in the platform is events in the dispatcher's log
  (`dispatcher improve`, the owner: `scripts/deploy.sh CONTEXT dispatch
  improve`); only the owner agrees or declines. A surveyor, an agent with
  the routine `routines/improve.md`, reads the evidence the log holds
  (`improve evidence`: a message's words only from senders the
  installation lists), adds to the list, and asks for a brief, which the
  dispatcher lets through by rule (agreed, a budget for the day, room in
  usage, a named addressee) and records without sending until
  `dispatcher.improvement.send`. `docs/improvements/seed.json` is what was
  known at the start; `scripts/check-improve.sh CONTEXT` tries it all in a
  trial. A deploy records what it deployed (`installation.deployed`: the
  commit and the subjects of the commits since), which is how the surveyor
  knows what is merged; an agent reads it with `dispatcher deployed`, and
  its own image in `AGENT_IMAGE`.

Not built yet: the way in from a laptop to a service on a shared cluster,
more than one machine of the owner's (one place per installation),
opening a session again on the owner's machine,
the task-stream benchmark (M7), a second harness (M8; tried in a trial,
and its plan of slices to parity is ADR 0148, proposed: a tier names its
harness, `tiers.NAME.harness: codex`, and every kind of start on one is
refused at the render and at its making, with its reason, from the list
in `internal/harness` that each slice shortens (a trial's release alone may
try a row with `harness.trying`, the chart refusing it unless `trial: true`,
which only `scripts/trial.sh` sets);
`scripts/check-tier-harness.sh CONTEXT`), and
for agents that
do work outside memory: rules that chain or keep events for later (ADR
0063), and a way for the
owner to answer an agent's message where it arrives (today: `dispatch reply`
from the laptop). The scheduled jobs
are not yet moved onto the dispatcher on a real installation, and
nothing yet acts on the room a window will leave unused. The build
order is in DESIGN.md, section 11.
