# new-desk-sessions: The owner's sessions run on pods of their own, in an attended lifecycle agent; the standing desk retires

Status: Proposed (2026-12-09). Amends ADR 0099 (an agent whose tasks
are the owner's conversations: no hand-over at compactions, no nudge
when quiet, its own ages, its own pool), ADR 0104 (a session opened at
his terminal with no first turn), ADR 0057 (`carman go --new` for such
an agent) and ADR 0047 (who wakes one of his sessions while he is away).
Uses ADR 0115 and ADR 0117 as they stand; ADR 0117's desk is replaced by
this agent where it hands the lead work. Supersedes nothing: the
interactive agent of ADR 0034 stays for the platform's own sessions.

## Context

The owner, 2026-12-09: "get rid of the desk sessions, and have
interactive sessions on ephemeral pods with the desk permissions, that i
can start and talk to". The model he confirmed:

- he starts a session with `carman go --new NAME`;
- it gets a pod of its own with the desk's whole reach: its cloud
  identity, his chat and document tools, commits as him, the node
  directories, plugins and MCP servers;
- he talks to it; when he leaves, or it goes idle, the pod goes away;
- `carman go NAME` later brings it back on a new pod, its conversation
  intact;
- there is no standing pod.

While he talks to a session it can hand work to the background, as
itself (with the same reach, under a budget) and to the lead (ADR 0117).

His answers on 2026-12-09, through the platform's directing session:
the existing desk sessions are not moved; they finish their work on the
standing pod, and new sessions go on the new pods, so for a while both
exist. The desk agent is not converted in place: an agent that is both
interactive and a lifecycle agent is what ADR 0117's review rejected
(its "Considered" section). His live sessions must not be capped at two.
And the rule for waking one of his sessions while he is away should be
simple.

What exists (checked against the code at a0632f4):

- A lifecycle session (ADR 0099) lives on its own volume, in a pod only
  while it works, and goes hot, cold and archived. `carman go` attaches
  him to one wherever it is (ADR 0104): a wake of kind `attach`
  (`runner/attach.go:142-187`, priority 200), the harness opened
  interactively in the pod's tmux (`supervisor/interactive.go:40-127`),
  the opening recorded as his, and the session suspended after he leaves.
  `scripts/check-session-attach.sh` proved it on 2026-12-08.
- A lifecycle agent's pods are its CronJob's job template, which takes
  the same pod template as an interactive StatefulSet
  (`agents.yaml:9-441`): node directories, groups, env, plugins, MCP
  servers, skills, `/share`, the cloud identity's account and mounts.
  The runner changes only the command (`dispatcher supervise`), the
  deadline, labels, the session's volume in place of the shared
  conversations volume, and the caches (`runner/job.go:182-269`). It
  keeps every other volume, node directories among them. The dispatcher's
  Job policy already lets a session's Job mount its lifecycle agent's own
  `hostPaths` and shared folder (`dispatcher-admission.yaml:28-41`).
- What such a pod does not have: a home that outlives it (the job
  template's home is an `emptyDir`, `agents.yaml:358-360`; plugins are
  installed again at each start, `agent-env:398-409`); a working
  directory other than `/session/work` (`runner/runner.go:295`,
  `supervisor.go:582`); a name (its messaging name is its task's id,
  `supervisor.go:97`, `supervisor/attach.go:199`); a first start with no
  headless turn on its brief (`supervisor.go:361-400`; only an attach
  wake runs none).
- `carman go --new` opens a session only in a standing agent's pod
  (`cmd/carman/new.go:40-105`: `Standing` is `Interactive`, a StatefulSet
  with no CronJob, `kube/identity.go:390-417`).

## Decision

### 1. An attended lifecycle agent

A new word on a lifecycle agent's entry: `lifecycle: attended`. It is
`lifecycle: sessions` with one difference of kind: the agent's top-level
tasks made by `carman go --new` are **the owner's conversations**. The
rules below apply to those tasks and their sessions only. Their
children, and any other task of the agent, are ordinary lifecycle tasks.

The installation adds a new agent with this word and the desk's reach
(the owner-side notes give its entry). The standing desk stays as it is
until its sessions are done (section 10). The chart refuses
`lifecycle: attended` with `interactive: true`, as it refuses
`sessions` (`agents.yaml:634`), and with `addsItems` (section 4).

Not converting the desk in place keeps every rule that decides by an
agent's single kind as it is. It costs a second entry while both exist,
and the cloud identity (section 2).

### 2. Its cloud identity: the desk's account, by a chart word

The cloud side trusts the desk's pods by their Kubernetes account,
`agent-NAME` for an entry with `google.serviceAccount` and an audience
(`agents.yaml:14, 37`; the account is made at `agents.yaml:544-565`). A
new agent gets `agent-NEWNAME`, which the cloud side does not trust.

Recommended: a word on the new entry, `account: desk`. Its pods run as
`agent-desk`. The chart renders that account once, with the entry's
`google` settings, whichever of the two entries is present, and fails
the render when both give it different `google` settings. The Job
policy's session accounts (`dispatcher-admission.yaml:28, 38-41`) and
the sandbox's role binding (`sandbox.yaml:64`) follow the same word.

What it shares: everything the cloud side and the cluster grant by
account. That is the cloud identity, and the account's rights in the
sandbox, which are the same for every agent.

What it does not share: who the agent is to the platform. The
dispatcher knows a caller by the pod's `agent` label, not by its account
(`kube/identity.go:26-34, 315`). The egress proxy and meter know it by
the pod, and the Job policy checks a session's Job against its template.
So messages, grants, `for:` keys, the meter's records and budgets stay
the new agent's own.

What it risks:

- Every pod running as `agent-desk` can take the cloud identity. That now
  includes the new agent's headless turns and its children (section 4),
  not only sessions the owner sits at. The cloud side approved the
  identity "for his interactive sessions". Children and headless turns
  are his sessions' own work, under his budget and the rules of section
  4. Whether that is within the approval is the owner's call.
- The two entries must not disagree: the render's check holds that.
- When the desk retires, the account stays, rendered by the new entry.
  Removing the desk's entry must not remove the account (a chart check).

The alternative is a new account for the new agent and a binding the
owner asks the cloud side for. It is cleaner and costs a change on the
cloud side. The chart word costs about 6M and changes nothing there.

### 3. `carman go --new NAME` and `carman go NAME`

**Opening.** `carman go --new NAME [--in AGENT] [--dir DIR] [--model
MODEL|--tier TIER] [--scope repo:...]`, for an attended agent, asks
the dispatcher to open a conversation: `POST /v1/lifecycle/open`, by the
owner (or his machine, as attach is today). The dispatcher:

1. makes an owner's top-level task of the agent with a **name**
   (`Task.Name`, new): NAME, its title NAME, its done-criterion "the
   owner closes it", no budget and no deadline;
2. makes its first session's record and does not begin it with a turn:
   no `Start` is submitted (`runner.go:213-285` does so today for every
   task);
3. answers with the session; `carman go` then attaches as for any
   lifecycle session. The attach wake starts the pod, and the supervisor
   opens the harness at his terminal with `--session-id` (no transcript
   yet, `supervisor/attach.go:198`). This is the path a forgotten
   session takes today (ADR 0104), so no turn of a brief runs.

NAME is refused while an unfinished task of that agent has it. A
finished one's name may be used again, and the newest wins, as for a
standing agent's sessions. Without `--in`, `--new` takes the one
attended agent when there is exactly one. Otherwise it is as today:
`carman go --new` in a standing agent's pod is unchanged.

**The name in messages and lists.** A session of a named task takes the
task's name as its messaging name (`supervisor.go:582, 657`,
`supervisor/attach.go:199` give `Task.ID` today; they give `Task.Name`
when set). So it is `AGENT/NAME` in the peers, and `carman go NAME` and
`carman go AGENT/NAME` find it by the rules `carman go` has already
(`cmd/carman/sessions.go:332-372`). The peers list keeps a session it
has not seen for seven days only if it is the latest of its name or
exchanged a message (`api/messages.go:282`, `view.go:335`). The latest
session of an open conversation is always listed, however long ago it
ran: he comes back to it after weeks.

**`--dir`.** The harness's working directory. Two choices:

- an absolute path within one of the agent's node directories
  (`hostPaths`, its own or `agent.hostPaths`), checked by the
  dispatcher against the list the chart gives it: a checkout the owner's
  machine sees too, as the desk's sessions use today;
- or none: `/session/work`, on the session's volume, copied cold and
  archived with it.

It is kept on the task (`Task.Dir`, new), and on the session's profile,
which every start takes (`runner.go:295`). A relative `--dir` is under
`/session/work`.

A directory on a node directory is the owner's, and is not on the
session's volume. It is not copied cold nor archived. The archive's
record says which directory the session worked in. The transcripts are
always on the volume (`/session/projects`). The harness keeps them under
a name made of the working directory, which is fixed for the session.

**Scope.** `--scope` as for a task (ADR 0111). Without it, a `--dir`
in a repository gives that repository's scope as the memory hook works
it out (`internal/cli/hook.go:425-438`), and `/session/work` gives none.

**Closing.** `carman go --close NAME` finishes the task (`done`, "closed
by the owner"). Its session then goes cold and is archived on the ages
of ADR 0099. A message to it after that is a follow-up (ADR 0101), and
so is `carman go NAME`. Children not settled are left for 10 minutes and
then cancelled, as for any task (ADR 0099).

### 4. While he is away: what may wake a session, and what it may do

**The wake rule.** While no person is attached to it, a session of an
owner's conversation is given only:

- the owner's messages;
- its own (a timed message it asked for, a registered command's exit);
- the dispatcher's about its own task: a child's end, a failed turn
  tried again, a plan's limit reset;
- answers to messages it sent.

Anything else waits on record, `waiting for the owner` (a new wait
kind), and is handed to the session when he is next attached. Its
sender is told once, as a message that waited is told today (ADR 0075).
This applies in two places:

- routing, which would otherwise wake the session (`message.go:899-930`);
- the supervisor's listener, which between headless turns would take
  it. The listener takes only through `take`, which today reads every
  message for the session (`deliver.go:113-139`); it skips the held kind
  while the session is not attached.

His machine's sessions are not him (ADR 0049): their messages wait too.

A message by name to the agent (`agent/AGENT`) from anyone but the owner
is refused at the send: "its sessions are the owner's; write to one of
them, and it is read when he is there". So `writtenBy` on this agent
lets the platform write to his sessions, held as above, and start
nothing. The owner's own message by name still makes a task (ADR 0099),
an ordinary one with a budget, not a conversation. ADR 0117's rule on
an agent's own sessions writing to it by name stands.

What it costs: the platform's word to one of his sessions waits until he
is there, which may be days. The platform is told it waits. What
needs doing sooner goes to the owner (a notice) or to the lead. Code:
about 120 lines in messaging and its tests.

**Not woken to be asked.** The runner's nudge of a quiet open task
(`revive.go:220-290`: asked to finish after 30 minutes, then the owner
told) skips an owner's conversation. Without that, every time he left,
a headless turn would be started 30 minutes later. `carman go --list`
shows when he last went to each instead (`Session.Visited`).

**No hand-over at compactions.** The hand-over at the second compaction
(`records/handover.go:124`, `sessions.handover.compactions: 2`) does
not apply to a conversation. A hand-over gives the task a new session
id, and the session he comes back to would not be the one he left. The
desk's sessions compact four to eight times in their lives. The
harness's own compaction (`agent.autoCompactWindow`) stays. A budget or
deadline hand-over cannot arise: a conversation has neither.

**Compaction before the cache lapses: off.** The platform's compaction
50 minutes after the last request (ADR 0099, step 5) does not run on a
conversation. His conversation is compacted only by the harness or by
him, as a desk session is today. What it costs is today's cost: a
session he comes back to after more than an hour writes its whole
prompt to the cache once (ADR 0099's measurement: a lapse of the hour
breaks the cache).

**What it may spend while he is away.** A conversation has no budget:
he is the guard while he is attached. Two limits hold the rest:

- **Headless turns.** A conversation's headless turns since he last left
  spend at most `sessions.attended.awayBudget` (5M weighted tokens, the
  size of a follow-up's). Past it, a turn is cut as at a follow-up's
  budget (ADR 0101), and the wakes of the rule above wait for him. His
  next attach starts the count again.
- **Children.** A child of a task with no budget may today ask any
  budget (`records/service.go:883-899` reserves only under a parent with
  one; `limits.go:217` says "you may give it what the work needs"). Under
  a task with no budget, a child made by an agent's session gets at most
  the agent's `addsBudget` ceiling (ADR 0117), or
  `sessions.messageBudget` (20M) where the entry gives none. That holds
  for every lifecycle agent, not only this one. The owner's own children
  are not capped.

**Work in the background.** Both ways are children of the conversation's
task:

- **As itself**: `dispatcher task create ... --done ...` with no
  `--agent`. A child runs as the same agent with the same reach, in its
  own pod, headless, within the child cap. There are at most
  `sessions.maxChildren` (10) per conversation, `hardChildren` on the
  strongest model, and a depth of three (ADR 0099). Its end wakes the
  conversation (the wake rule lets it).
- **To the lead**: `--agent lead`, allowed when the lead's `writtenBy`
  names this agent (`records/service.go:754-758`). It has the lead's
  reach, not his.

There are no top-level tasks: the chart refuses `addsItems` on an
attended agent. A child is settled with its parent, its end wakes the
session that made it, and its budget is bounded. A top-level task has
none of these here. The queue (ADR 0079) remains how the owner hands
over work no conversation waits for.

**What acting as him unattended means, and its guards.** A headless turn
of a conversation, or a child of one, runs with his commits, his chat
and document tools, and his cloud identity, with no person reading. The
guards, in order:

1. **Auto mode** (`permissionMode: auto` with `tools: all`, as the lead,
   ADR 0117 section 1). The classifier refuses what text from outside
   steers the session to, in a headless turn as at his terminal. This
   is measured for the lead; slice 5 tries it here.
2. **The words of each headless turn.** The supervisor's prompt for a
   headless turn of a conversation and for a child's first turn says
   that the owner is not there. It may speak as him only where he asked
   for that act in this conversation, in words the brief carries. Today
   the skill on posting as the owner already says to send only on his
   ask in that session.
3. **Write switches held to his presence.** `attachedEnv:` on the entry:
   variables the supervisor exports only for the interactive harness
   (`supervisor/interactive.go:94` exports the session's own there today).
   A tool that writes as him only when told to (the document tool's write
   switch is one) is told only when he is there. Keys at the egress proxy
   cannot be held so: the proxy does not know who is at a terminal.
4. **The budgets above.**

### 5. Permission mode, attached and headless

One mode for both, from the entry. `permissionMode` on a job entry
(`agents.yaml:28, 194-198`, ADR 0117 slice 1) becomes `--permission-mode`
in the flags `cmem routine --flags` gives (`internal/cli/routine.go:317-324`).
The supervisor passes those flags to every headless turn
(`supervisor/harness.go:88-106`). It also passes them to the interactive
harness it opens on attach (`supervisor/interactive.go:40-54`), which
reads the mode back out of them to answer the harness's first-start
questions, the auto-mode notice among them (`interactive.go:87,
217-284`). The desk's mode today is `auto`, as its settings' default
(`agent-env:124-126`). The new agent's entry says `permissionMode: auto`.
He may change the mode inside the harness while attached. The change
lasts for that harness, and the next headless turn is in the entry's
mode again. No code.

### 6. No migration

The desk's sessions are not moved (the owner, 2026-12-09). They go on in
the standing pod, `desk/NAME` as today, until he is done with them. New
work starts with `carman go --new NAME`. Both kinds are listed together
(section 8), and `carman go NAME` goes to either. A name is per agent,
so a new conversation may take a desk session's name. Two latest
sessions of one name in two agents make `carman go NAME` ask which
(`sessions.go:332-372`), and `AGENT/NAME` says which.

Bringing a desk conversation over later, by copying its transcript onto
a new session's volume, is possible: ADR 0099 measured a resumed
conversation whose working directory changed as unbroken. It is not
built here.

### 7. Resources and places

**What the cap of three counts.** `dispatcher.maxRunning` (3 here) and
`dispatcher.reserve` count dispatched work in no pool: scheduled runs,
the warm image, the backup, the usage reading. A lifecycle session's
pod is in the sessions' pool (`runner.go:65-68`, `cmd/dispatcher/main.go:880`,
`dispatch.go:173-196`). That pool's limit is `sessions.maxRunning`, 6 by
default and not set in the installation. The reserve passes over any
task of a pool (`cmd/dispatcher/reserve.go:24-29`). So the three places
never held a lifecycle session. Today his attached session would wait
only behind six session pods of the dreamer, the assistant and their
children: the attach wake goes first in the pool (priority 200), but a
pool that is full has no place to give.

**Recommended: a pool of its own.** The pods of owner's conversations
(attached or in their grace) are counted in a pool `attended`, limited by
`sessions.attended.maxRunning`. They are not counted in the sessions'
pool, nor in the agent's `sessions.maxLive`. His sessions then never wait
behind headless work, and headless work never waits behind his sessions.
Children are ordinary sessions, in the sessions' pool.

**Sizes.** The node has about 19.5 GiB of memory and 6 CPUs, read in a
pod on 2026-12-09. Its tenants are the desk's standing pod (request 1Gi,
limit 14Gi), the platform's (1Gi, 8Gi), the memory service, the
dispatcher, the proxy and meter, Postgres, and the session pods. An idle
harness holds 290-640 MiB (ADR 0099). The desk's 14Gi is the limit of
one pod that holds all its sessions and their tools. Per session:

- `resources` on the entry: requests `{cpu: 250m, memory: 1Gi}`, limit
  `{memory: 6Gi}`: a build or a cloud tool in one session, not eight;
- `sessions.attended.maxRunning: 6`. That is 6Gi requested at most, with
  room for the standing pods while both exist. Limits are over-committed,
  as they are today inside the desk's pod. Several heavy sessions at once
  can bring the kernel to end the largest. After the desk retires, its
  14Gi limit and 1Gi request are free, and the cap can go to 8.

**A pod's deadline.** A session's pod ends at `sessions.podDeadline` (12
h, a Job's `activeDeadlineSeconds`, `runner/job.go:189`). For a
conversation, `sessions.attended.podDeadline: 24h`. Where it ends a pod
he is in, going to it again (`carman go NAME`) wakes the session on a
new pod. A turn running at that moment is lost.

### 8. Life while he is away: grace, hot, cold, archive

For conversations, under `sessions.attended`:

| Setting | Lifecycle default | Conversation | Why |
|---|---|---|---|
| grace after he leaves | 90 s (`sessions.grace`) | 10 minutes | A short absence does not cost a new pod (about 45 s, ADR 0104). The pod holds a place and some 0.3-0.6 GiB, and spends no tokens. |
| hot to cold | 24 h with no wake (`coldAfter`) | 7 days | He comes back over days. Hot costs only node disk: transcripts and `/session/work`, small when he works in a node directory. |
| archive | 14 days after the task finished (`archiveAfter`) | the same | A conversation finishes when he closes it. One he never closes stays cold, which costs only space in the store. |
| archive forgotten | 180 days (`archiveDays`) | the same | |

Coming back to a cold session restores its volume first (ADR 0099). The
time that takes for a conversation's volume is not measured; slice 5
measures it. A session suspended for more than an hour has lost its
cache, as above.

`sessions.attended.*` are new settings of the chart: grace, coldAfter,
podDeadline, maxRunning and awayBudget. The hand-over at compactions,
the compaction before the lapse and the nudge are off for conversations,
with no setting.

### 9. Node directories, plugins, the home

- **Node directories** reach the pod as they reach the desk's
  (`agents.yaml:19, 271-276, 369-374`). The Job policy admits them for a
  lifecycle agent (`dispatcher-admission.yaml:38-41`). With one node, a
  node directory is the same wherever the pod runs. On several nodes it
  would not be (ADR 0099 already lists one node as unproven).
- **Plugins** are installed at each pod start: the home is new each time
  (`agent-env:340-341, 398-409`). The supervisor runs `agent_setup`
  first (`supervisor/harness.go:40-47`, `supervisor.go:312`). That adds
  to every wake the time to add the marketplace and install each plugin,
  not measured. If slice 5 finds it more than about ten seconds, the
  plugins' directory moves to the sessions' shared cache volume
  (`/var/cache/agent`, mounted for a lifecycle agent with `tools: all`
  where `sessions.cache.storage` is set, `dispatcher.yaml:410`; the
  installation sets none today). The observability plugin is one of them. Its
  needs beyond a fresh home are not known here; slice 5 starts it in a
  conversation.
- **MCP servers** reach both the headless turns and the interactive
  harness by `--mcp-config` in the agent's flags
  (`internal/cli/routine.go:405-411`). With `tools: all` there is no
  `--strict-mcp-config`.
- **The home is not kept.** Whatever a session installs by hand, or
  configures in the home (a cloud CLI's configuration, a checkout in
  `~/work`), is gone when its pod goes. Work belongs in `--dir` or
  `/session/work`. The supervisor's first words already say the home and
  `/tmp` are never kept (`supervisor/resume.go:140`). The owner should
  know it before his first conversation.

### 10. What he sees

- `carman go --list`, the picker and `carman top` show a conversation as
  `AGENT/NAME`, with its state as for any lifecycle session
  (`sessions.go:279-297`): "open at a terminal", busy or idle, or
  "suspended (hot)", "in the store (cold)". They add when he last went
  to it, and how many messages wait for him ("2 wait for you"), which
  marks it as needing him (`!` in `carman top`). The desk's sessions are
  listed beside them as today.
- `dispatcher peers` prints, for a lifecycle session, its tier and task
  (today it prints none of `Peer.Lifecycle`, `cmd/dispatcher/messages.go:712-747`).
- `carman queue` shows a conversation's children under it, as any task's.

### 11. What retires, and when

When the owner says the desk's sessions are done, the desk's entry goes
from the installation. With it go:

- the StatefulSet `agent-desk` and its home claim `home-agent-desk-0`,
  in the nightly backup until then (`dispatcher-admission.yaml:33`). The
  remembered sessions (`~/.config/agent/sessions`, read by
  `agent-open --all` at the pod's start) and the desk's transcripts are
  in that home. The owner decides whether the last backup of it is kept.
- `agent-open` and `dispatcher attend` in the desk's pod. Both stay in
  the image for the platform's standing pod.
- the desk's names in `for:` lists, skills' `for:` and `writtenBy`.

The account `agent-desk` stays, rendered by the new entry (section 2).

## Considered

- **Converting the desk in place.** Rejected by the owner after ADR
  0117's review: a mixed kind of agent.
- **A conversation as an ordinary task with a brief.** Its first start
  would be a headless turn on a brief he has not written. Its session
  would be handed over at the second compaction, nudged when quiet, and
  compacted when he left.
- **No wake at all while he is away.** Background work would then never
  report back until he came. Its own timers, its children and answers to
  what it asked are what he left it doing.
- **Waking a session for anything its `writtenBy` allows**, as today's
  lifecycle agents do. The platform's message would start a headless
  turn acting as him.
- **Top-level tasks for background work** (`addsItems`, ADR 0117 slice
  3). They are not settled with the conversation, and they report to it
  only by an if-running word.
- **A persistent home per agent** for plugins and tools. Several pods
  would share one volume, and a home the pods write to outlives every
  session's archive. The shared cache, if slice 5 needs it, holds only
  what can be rebuilt.
- **A new account and a cloud-side binding.** Cleaner, and the
  owner's alternative (section 2).

## Consequences

- He starts, leaves and comes back to sessions with the desk's reach,
  and no pod stands between them.
- A message from the platform to one of his sessions waits until he is
  there.
- Work he hands to the background is a child: bounded, settled with the
  conversation, and its end wakes it.
- Two agents with the desk's reach exist until the desk retires.
- Not proven until slice 5: auto mode in a conversation's headless turn,
  the time to install plugins and to restore a cold conversation, and
  the observability plugin in a fresh home.

## Implementation plan

Each slice on its own `slice/` branch, merged when `scripts/test.sh
--strict` passes, with tests naming their requirements. Costs are rough,
in weighted tokens, for the build on the work tier and its reviews,
scaled from ADR 0117's slices (its slice 3, about 1,100 lines, cost
about 20M).

1. **Conversations.** `lifecycle: attended` in the chart (refused with
   `interactive`, `addsItems`). `Task.Name` and `Task.Dir`, checked
   against the agent's node directories. `POST /v1/lifecycle/open`,
   which makes the task and a session that starts with no turn. The
   messaging name from the task's name. The peers list keeps an open
   conversation's latest session. `carman go --new` and `--close` for an
   attended agent. Files: `records`, `runner`, `supervisor`,
   `api/lifecycle.go`, `message/view.go`, `cmd/carman/new.go`,
   `sessions.go`, the chart. About 20M.
2. **Away.** For conversations: no hand-over at compactions, no
   compaction before the lapse, no nudge. `sessions.attended.*` (grace,
   coldAfter, podDeadline, awayBudget). The pool `attended`, not counted
   in `maxLive`. The child cap under a task with no budget (every
   lifecycle agent). Files: `records/handover.go`, `limits.go`,
   `service.go`, `runner/revive.go`, `tiers`, `cmd/dispatcher/runner.go`,
   the chart. About 18M.
3. **The wake rule and what he sees.** The held kind in routing and in
   `take`, given at attach. A by-name message refused. The sender told.
   `attachedEnv`. The words of an unattended turn. The list's "last
   visited" and "wait for you", and `dispatcher peers`' tier and task.
   Files: `message/message.go`, `deliver.go`, `view.go`, `supervisor`,
   `cmd/carman`, `cmd/dispatcher/messages.go`. About 18M.
4. **The account.** `account: AGENT` in the chart, the Job policy, the
   sandbox's binding, and the render's checks, `internal/chartcheck`.
   About 6M. Not needed if the owner takes the cloud-side binding.
5. **A trial.** `scripts/check-attended.sh CONTEXT` in a sandbox trial
   with a real harness and the stand-in (no model), plus one
   cheapest-model run under auto. It checks:
   - `--new`, talk, leave, and the pod gone after the grace;
   - a timed message waking it headless, and a platform message held and
     given at the next attach;
   - a child as itself and a child for the lead, each end waking it;
   - a cold conversation restored at attach, timed;
   - the plugins' install time, and the observability plugin started.

   About 20M; the least certain share, as trials have taken several
   runs.
6. **Owner-side.** The new entry, `for:` lists, skills' `for:`, the
   lead's `writtenBy`, `sessions.attended`; deploy; the desk retired
   later, on his word. Outside this repository.

About 82M in all for slices 1 to 5, or 76M with the cloud-side binding.
Slices 1 to 3 change nothing for an agent that is not attended, except
the child cap of slice 2: a child that an agent's session makes under
the owner's task with no budget is held to the ceiling, where today it
may ask any budget.
