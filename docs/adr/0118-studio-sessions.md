# 0118: The owner's sessions run on pods of their own, in an attended lifecycle agent; the standing desk retires

Status: Proposed (2026-12-09). Amends ADR 0099 (an agent whose tasks
are the owner's conversations: no hand-over at compactions, no nudge
when quiet, its own ages, its own pool), ADR 0104 (a session opened at
his terminal with no first turn), ADR 0057 (`carman go --new` for such
an agent) and ADR 0117 section 4 (a message by name to such an agent
starts nothing). Revised the same day after a design review and the
owner's answers. Uses ADR 0115 and ADR 0117 as they stand; ADR 0117's desk is replaced by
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
His sessions are woken while he is away as the desk's are today, by
whoever may write to them, and their background turns have the same
reach as his attached ones.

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
until its sessions are done (section 11). The chart refuses
`lifecycle: attended` with `interactive: true`, as it refuses
`sessions` (`agents.yaml:634`), and with `addsItems` (section 4).

The chart and the dispatcher know only `sessions` today. The render
fails any other value (`dispatcher.yaml:313`); a `writtenBy` counts as
usable only for `sessions` (`dispatcher.yaml:224`), as does the dreamer's
check (`_helpers.tpl:242`); and `DISPATCHER_LIFECYCLE_AGENTS` carries
names with no kind (`cmd/dispatcher/lifecycle.go:22-30`). The render
and `DISPATCHER_LIFECYCLE_AGENTS` take `attended` as `sessions`. The
`writtenBy` check and the dreamer's do not: an attended agent takes no
top-level task by a grant (nor a queue item an agent added), so it makes
no `addsItems` usable, as a queue's agent or otherwise. The dispatcher is given which lifecycle agents
are attended in a variable of its own, `DISPATCHER_ATTENDED_AGENTS`,
each with the node directories a conversation's `--dir` may be in (as
built in slice 1; `DISPATCHER_LIFECYCLE_AGENTS` keeps its plain
names), and `records` and `runner` ask it where the rules below differ.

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
the pod. The Job policy checks a session's Job against what all
lifecycle agents' templates name together (`dispatcher-admission.yaml:26-41,
147-200`), not against its own agent's, so the shared account changes
nothing there. So messages, grants, `for:` keys, the meter's records and budgets stay
the new agent's own.

What it risks:

- Every pod running as `agent-desk` can take the cloud identity. That now
  includes the new agent's headless turns and its children (section 4),
  not only sessions the owner sits at. The cloud side may have approved
  the identity for sessions a person sits at. Children and headless turns
  are his sessions' own work, under his budget and the rules of section
  4. Whether that is within the approval is the owner's call.
- The two entries must not disagree: the render's check holds that.
  While both exist, the sandbox's binding would list `agent-desk` twice
  (`sandbox.yaml:64-69`), which is harmless; the render lists it once.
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
2. makes its first session's record and its volume, and submits no
   start. `Runner.Begin` does both today (`runner.go:246-276` the volume,
   `:277` the start) for every task `records` creates, so `open` keeps
   the starter from beginning this task and has the volume made alone;
3. answers with the session; `carman go` then attaches as for any
   lifecycle session. The attach wake starts the pod, and the supervisor
   opens the harness at his terminal with `--session-id` (no transcript
   yet, `supervisor/attach.go:198`). This is the path a forgotten
   session takes today (ADR 0104), so no turn of a brief runs. The
   attach's report fills the session's profile on its first pod
   (`runner/report.go:385-389`).

NAME is refused while an unfinished task of that agent has it and its
session has started. One whose session never started (an opening cut
off, or left before its pod came) is replaced: cancelled, and opened
anew with the directory, model and scope asked now, whether by the owner
or his machine. A name shaped as a task's id is refused: other tasks'
sessions are named by their ids. A finished one's name may be used again, and the newest wins, as for a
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
ran: he comes back to it after weeks. That widens the peers query's
`since` for those sessions (`view.go:325-336`), not only its filter.

**`--dir`.** The harness's working directory. Two choices:

- an absolute path within one of the agent's node directories
  (`hostPaths`, its own or `agent.hostPaths`), checked by the
  dispatcher against the list the chart gives it: a checkout the owner's
  machine sees too, as the desk's sessions use today;
- or none: `/session/work`, on the session's volume, copied cold and
  archived with it.

It is kept on the task (`Task.Dir`, new), and `freeze` writes it into
the session's profile as `Cwd` (`runner.go:295`). The supervisor takes
the profile's `Cwd` in the three places that give `/session/work` today:
a headless turn (`supervisor.go:582`), a compaction's turn (`:657`) and
the attach (`supervisor/attach.go:199`). A relative `--dir` is under
`/session/work`. The transcript is found by a glob over
`/session/projects/*` (`supervisor.go:270-276`), so a fixed directory
elsewhere costs nothing there.

A directory on a node directory is the owner's, and is not on the
session's volume. It is not copied cold nor archived. The archive's
record says which directory the session worked in. The transcripts are
always on the volume (`/session/projects`). The harness keeps them under
a name made of the working directory, which is fixed for the session.

**What a conversation is told.** A lifecycle session learns its task,
how to make children and that it must end its task from the first
headless turn's words (`lifeNote`, `supervisor.go:870-881`). A
conversation opened at his terminal has no such turn
(`supervisor.go:362-368`). So its words come from the dispatcher's
`SessionStart` hook, which already gives every session context
(`cmd/dispatcher/messages.go:377, 458`) and runs at every start, resume
and compaction. For a conversation they say:

- its task's id;
- how to make a child, as itself or for the lead, and that a child's end
  comes back to it;
- that the owner closes the conversation, and it never finishes or ends
  its own task.

Every headless turn of a conversation is given the same words, with
guard 2's (section 4), and not `lifeNote`'s "you must end your task".
The dispatcher refuses `task finish` on a conversation's task from
anyone but the owner and his machine (`task state` sets only open,
waiting or escalated, so it ends no task; `task cancel` is the owner's,
the parent's or the creator's, which a conversation's session is not).
Without
that, "wrap it up" could make the session finish its task, and the pod
would end under him at its next report (`supervisor.go:325-327`).

**Scope.** `--scope` as for a task (ADR 0111). Without it, a `--dir`
in a repository gives that repository's scope as the memory hook works
it out (`internal/cli/hook.go:425-438`), and `/session/work` gives none.

**Closing.** `carman go --close NAME` finishes the task (`done`, "closed
by the owner"). Its session then goes cold and is archived on the ages
of ADR 0099. A message to it after that is a follow-up (ADR 0101), and
so is `carman go NAME`. Children not settled are left for 10 minutes and
then cancelled, as for any task (ADR 0099).

### 4. While he is away: what may wake a session, and what it may do

**The wake rule: as for the desk today.** Whoever may write to the
agent's sessions (the owner, the agent's own sessions, answers, and the
agents its `writtenBy` lists; ADR 0047) may wake a conversation while
he is away, as a message wakes any lifecycle session (ADR 0099, 0100).
With `writtenBy: [platform]`, the platform's message to one of his
sessions starts a headless turn of it, as it reaches a desk session in
the standing pod today. The owner decided so on 2026-12-09, after a
design that held such messages for his return. That design is under
"Considered".

**By name.** A message by name to the agent (`agent/AGENT`) from anyone
but the owner is refused at the send: "its sessions are the owner's;
write to one of them". Under the lifecycle, such a message from an agent
with a grant would start a new top-level task (ADR 0117 section 4),
headless and acting as him, which a message by name to the desk never
does today: it waits for one of the desk's sessions (`message.go:956-963`).
The owner's own message by name makes a task (ADR 0099), an ordinary one
with a budget, not a conversation. ADR 0117's rule on an agent's own
sessions writing to it by name stands.

**Not woken to be asked.** The runner's nudge of a quiet open task
(`revive.go:220-290`: asked to finish after 30 minutes, then the owner
told) skips an owner's conversation. Without that, every time he left,
a headless turn would be started 30 minutes later. `carman go --list`
shows when he last went to each instead (`Session.Visited`).

**No hand-over at compactions.** The hand-over at the second compaction
(`records/handover.go:124`, `sessions.handover.compactions: 2`) does
not apply to a conversation. A hand-over gives the task a new session
id, and the session he comes back to would not be the one he left; a
long conversation compacts several times in its life. The
harness's own compaction (`agent.autoCompactWindow`) stays. A budget or
deadline hand-over cannot arise: a conversation has neither. Nor does
its session hand its task over by itself: `task handover` on a
conversation's task is refused (`records/handover.go`). Only a task's own
session hands a task over, so the owner and his machine never do by that
command either.

**Compaction before the cache lapses: off.** The platform's compaction
50 minutes after the last request (ADR 0099, step 5) does not run on a
conversation. His conversation is compacted only by the harness or by
him, as a desk session is today. What it costs is today's cost: a
session he comes back to after more than an hour writes its whole
prompt to the cache once (ADR 0099's measurement: a lapse of the hour
breaks the cache).

**What it may spend while he is away.** A conversation has no budget,
while he is attached or away, as any task of his has none: he is the
guard while he is attached, and what its session hands to the
background has a child's budget as ADR 0115 gives it.

- **The away budget: removed on his word.** A budget for a conversation
  and all it makes from his leaving to his next attach was designed and
  built in slice 2 (`sessions.attended.awayBudget`: children and raises
  reserved out of what is left, spent decided by use, the turn cut and
  the pod ended past it, messages waiting as `away-spent` with the
  sender told once, the count reset at his attach and the waiting
  messages routed again). The owner removed it on 2026-12-09, before
  any of it was deployed: his conversations have no budget while he is
  away, like any of his tasks. It is later work (see "Later" below), and its
  design is in this record's history at the commits of slice 2 and its
  two reviews. Without it, a writer's message wakes a headless turn of
  his conversation as it reaches a desk session today, and what that
  turn spends is bounded only by the account's windows.
- **Children: no cap, on his word.** A cap on what an agent's session
  gives a child under a task with no budget (the agent's `addsBudget`,
  else `sessions.messageBudget`, at creation and at extension through
  `parentMay`) was built in slice 2 and removed with the away budget
  (2026-12-09), before it was deployed: slice 2 adds no spending limit
  that main does not have. A child is given its budget as ADR 0115
  built it: one that names none gets `sessions.messageBudget`, a named
  one is kept, and a parent with no budget may raise it to any amount.
  It is later work (see "Later").

**Work in the background.** Both ways are children of the conversation's
task:

- **As itself**: `dispatcher task create ... --done ...` with no
  `--agent`. A child runs as the same agent with the same reach, in its
  own pod, headless, with its own budget (ADR 0115). There are at most
  `sessions.maxChildren` (10) per conversation, `hardChildren` on the
  strongest model, and a depth of three (ADR 0099). Its end wakes the
  conversation (the wake rule lets it).
- **To the lead**: `--agent lead`, allowed when the lead's `writtenBy`
  names this agent (`records/service.go:754-758`). It has the lead's
  reach, not his.

There are no top-level tasks by a grant: the chart refuses `addsItems`
on an attended agent, the records refuse an agent's top-level task for
one and a queue item an agent added for one, and the chart counts no
grant usable through an attended agent's `writtenBy`. The owner's own
queue item for it is an ordinary task. A child is settled with its parent, its end wakes the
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
3. **The budgets above.** Background turns have the same reach as
   attached ones, his document tool's writing among them: its key is at
   the proxy for every request either way (the owner, 2026-12-09).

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
(section 10), and `carman go NAME` goes to either. A name is per agent,
so a new conversation may take a desk session's name. Two latest
sessions of one name in two agents make `carman go NAME` ask which
(`sessions.go:332-372`), and `AGENT/NAME` says which.

Bringing a desk conversation over later, by copying its transcript onto
a new session's volume, is possible: ADR 0099 measured a resumed
conversation whose working directory changed as unbroken. It is not
built here.

### 7. Resources and places

**What `dispatcher.maxRunning` counts.** `dispatcher.maxRunning` and
`dispatcher.reserve` count dispatched work in no pool: scheduled runs,
the warm image, the backup, the usage reading. A lifecycle session's
pod is in the sessions' pool (`runner.go:65-68`, `cmd/dispatcher/main.go:880`,
`dispatch.go:173-196`). That pool's limit is `sessions.maxRunning`, 6 by
default. The reserve passes over any task of a pool
(`cmd/dispatcher/reserve.go:24-29`). So `dispatcher.maxRunning` never
held a lifecycle session. Today his attached session would wait only
behind a full sessions' pool of other lifecycle agents and their
children: the attach wake goes first in the pool (priority 200), but a
pool that is full has no place to give.

**Recommended: a pool of its own.** Every pod of an owner's
conversation is counted in a pool `attended`, limited by
`sessions.attended.maxRunning`: an attach's, and a headless wake's (a
timed message, a child's end) too. A pod's pool is fixed when its wake
is submitted (`runner.go:65-68` names one pool today), and he may attach
to a pod a headless wake started. These pods are not counted in the
sessions' pool, nor in the agent's `sessions.maxLive`. His sessions
never wait behind other agents' headless work, and that work never waits
behind his sessions. Children are ordinary sessions, in the sessions'
pool.

**An attach to a full pool.** He moves between conversations: several
sit in their grace (section 8) when he opens one more. When an attach
wake finds the `attended` pool full, the dispatcher suspends the oldest
pod of that pool that nobody is attached to, that is not in a turn and
that holds no registered command (`dispatcher run --detach`), as at the
end of its grace, which passes over such a pod too. The attach takes its place. Only when every
pod of the pool is attached or in a turn does the attach wait, and
`carman go` says so, naming them. As built: the dispatcher learns the
pool is full when the wake waits for a place (`ReasonLimit`), which
`carman go` asks every two seconds; "oldest" is the pod woken longest
ago (`LastWake`). The dispatcher does not end the pod itself: it asks
it (`Session.Yield`), and the pod's supervisor ends only if it is still
idle, nobody coming in and no command running, as at its grace's end,
where idleness is known (its wait for a wake is answered with the ask).
One pod is asked per attach wake, recorded on the wake (`Wake.Room`);
another is asked only when that one did not end (it was given a turn, a
command, a person). The ask holds only while his wake still waits for
its place, and for five minutes after he last asked
(`records.YieldFor`). Where the `attended` pool is not made (an agent
attended no longer), a conversation's pods are counted in the sessions'
pool.

**Sizes.** Per session, not per agent: a session pod holds one harness
and the tools of one session's turn. An idle harness holds 290-640 MiB
(ADR 0099). The node's memory, less what the standing pods and services
ask for, bounds `sessions.attended.maxRunning` times the request.
Limits may be over-committed; several heavy sessions at once can then
bring the kernel to end the largest. The installation's numbers are in
its own notes.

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
podDeadline and maxRunning. The hand-over at compactions,
the compaction before the lapse and the nudge are off for conversations,
with no setting.

### 9. Node directories, plugins, the home

- **Node directories** reach the pod as they reach the desk's
  (`agents.yaml:19, 271-276, 369-374`). The Job policy admits them for a
  lifecycle agent; as built, only for that agent's Jobs (slice 4;
  `dispatcher-admission.yaml`, the held maps and the node directories'
  rule). With one node, a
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
  installation may set none). What a plugin needs beyond a fresh home is
  not known here; slice 5 starts the installation's plugins in a
  conversation. A failed install is not fatal (`agent-env:398-409`,
  `supervisor/harness.go:40-47`): a wake whose marketplace cannot be
  reached opens without the plugin, saying so only in the pod's log. The
  supervisor reports it on the session's record, and the attach note
  shows it to him. The harness itself is installed at each start too,
  unless the warm image carries it (`agent-env:338-345`).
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
  to it. The desk's sessions are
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
- **Holding messages while he is away** (this record's first design). A
  session would be woken only by him, its own timers, its children's ends
  and the first answer to what it asked; anything else would wait, its
  words withheld even from the session's inbox, until he attached. The
  owner chose the desk's behaviour instead: whoever may write to his
  sessions wakes them.
- **Write switches held to his presence** (`attachedEnv`, exported only
  for the attached harness). A hint at most, since the proxy holds the
  key for every request; the owner chose the same reach for both.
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
- A message from the platform wakes one of his sessions headless, as it
  reaches a desk session today, with no budget of its own (the away
  budget was removed on his word).
- Work he hands to the background is a child: bounded, settled with the
  conversation, and its end wakes it.
- Two agents with the desk's reach exist until the desk retires.
- Tried in slice 5 (its "as built"): auto mode in a conversation's
  headless turn, the time to install plugins and to restore a cold
  conversation, and the installation's plugins in a fresh home.

## Later

- **The away budget** (removed on the owner's word, 2026-12-09): what a
  conversation and all it makes may spend from his leaving to his next
  attach, as slice 2 built it and its reviews settled it: a grant
  reserved out of what is left, spent decided by use (at most about
  twice the budget, as its own turns may use what its children hold),
  the turn cut and the pod ended past it (not a pod that came for him
  and that he has not been at), messages waiting as `away-spent` with
  the sender told once, and at his attach the count reset before what
  waited is routed again.
- **The child cap** (removed with the away budget, 2026-12-09): under
  a task with no budget, a child an agent's session makes or raises
  gets at most its agent's `addsBudget`, else `sessions.messageBudget`;
  the owner's are not capped.
- A daily count of the wakes writers start in his conversations, like
  `addsItems`.

## Implementation plan

Each slice on its own `slice/` branch, merged when `scripts/test.sh
--strict` passes, with tests naming their requirements. Costs are rough,
in weighted tokens, for the build on the work tier and its reviews,
scaled from ADR 0117's slices (its slice 3, about 1,100 lines, cost
about 20M).

1. **Conversations.**
   - `lifecycle: attended` in the chart: accepted where `sessions` is
     (`dispatcher.yaml:313`), not counted where a grant is checked for
     use (`:224`, `_helpers.tpl:242`), refused with
     `interactive` and `addsItems`; the kind given to the dispatcher
     (`DISPATCHER_ATTENDED_AGENTS`, with each one's node directories).
   - `Task.Name` and `Task.Dir`, checked against the agent's node
     directories; the supervisor taking the profile's `Cwd` in its three
     places (`supervisor.go:582, 657`, `supervisor/attach.go:199`).
   - `POST /v1/lifecycle/open`: the task, and its first session's volume
     with no start (`Begin` split).
   - The messaging name from the task's name; the peers query keeping an
     open conversation's latest session.
   - The conversation's words at `SessionStart`; `task finish` refused
     on a conversation's task but by the owner and his machine.
   - `carman go --new` and `--close` for an attended agent.

   Files: `records`, `runner`, `supervisor`, `api/lifecycle.go`,
   `message/view.go`, `cmd/dispatcher/lifecycle.go`, `messages.go`,
   `cmd/carman/new.go`, `sessions.go`, the chart. About 23M.
2. **Away.**
   - For conversations: no hand-over at compactions, `task handover`
     refused, no compaction before the lapse, no nudge.
   - `sessions.attended.*` (grace, coldAfter, podDeadline, maxRunning).
   - The pool `attended` for every pod of a conversation, not counted in
     `maxLive`; an attach to a full pool suspending the oldest pod nobody
     is attached to and not in a turn.
   - The away budget and the child cap under a task with no budget were
     built here and removed on the owner's word (2026-12-09), before
     they were deployed: later work.

   As built: the pool `attended` is made only where an attended agent
   is.

   Files: `records/handover.go`, `limits.go`, `service.go`,
   `followup.go`, `runner/revive.go`, `runner.go`, `attach.go`, `tiers`,
   `message/message.go`, `deliver.go`, `cmd/dispatcher/runner.go`, the
   chart. About 24M.
3. **What he sees, and the words.**
   - A by-name message refused.
   - The words of an unattended turn.
   - A failed plugin install on the record.
   - The list's "last visited", and `dispatcher peers`' tier and task.

   Files: `message/message.go`, `supervisor`, `cmd/carman`,
   `cmd/dispatcher/messages.go`. About 10M.
   As built: the refusal is `message/attended.go`, asked at the send
   (before the writers' lists, so a vouched brief is refused too) and
   when a timed message is asked for. "Anyone but the owner" means the
   owner and his machine, as elsewhere here: his machine's message by
   name is sent as the owner's. The words are `records.AwayWords` and
   `ChildAwayWords`; the pod learns the conversation from the runner
   (`PodReply.Conversation`, its task or an ancestor's name). A failed
   install is read from `agent-env`'s own lines on set-up's stderr,
   which still go to the pod's log; it is kept per pod
   (`Session.Missing`, cleared by a pod that installed all). "Last
   visited" is the latest `session.visited` of any of the
   conversation's sessions, filled by the API's peers for the owner and
   his machine; the visits themselves were already recorded by
   `carman go`.
4. **The account.** `account: AGENT` in the chart, the Job policy, the
   sandbox's binding, and the render's checks, `internal/chartcheck`.
   About 6M. The owner chose this (2026-12-09).
   As built: `_accounts.tpl` gives each entry its account and lists the
   accounts to make. An entry with `account:` needs `google.serviceAccount`
   itself (the same as the named entry's, or the render fails); the named
   entry, when present, must have an account of its own and take no
   other's. The sandbox's binding lists only accounts the chart makes, so
   an entry with `google.serviceAccount` and no audience is no longer
   listed under an account that does not exist. An entry's account may
   not be one the chart makes for itself (`agent-warm`), by `account:` or
   by its name.
   Then (review S1 of the installation's definition for studio): the Job
   policy no longer lists the account an entry's `account:` names, nor an
   entry's own node directories, for every Job of a kind. Each is held to
   the agents whose entries name it, by the Job's agent label: a session's
   Job, by its agent label; a template's, by that label, or by its `app`
   label (`agent-NAME`) where it has no agent label; a volume job, never.
   An attended entry's are never for a template's Job, because it is not
   run as one. So a Job that is not a session's, made from an attended
   entry's CronJob, is refused on purpose: the dispatcher makes none (an
   attended agent's top-level tasks are the owner's conversations), and
   the owner's own `kubectl create job --from` is not the dispatcher's
   account. A render with no such entry is the same as before.
   `scripts/check-dispatcher-admission.sh` tries both on a cluster. The
   label is the dispatcher's to set, as for `workFrom`: the rule stops a
   Job made from the wrong template, not a dispatcher that forges labels.
5. **A trial.** `scripts/check-attended.sh CONTEXT` in a sandbox trial
   with a real harness and the stand-in (no model), plus one
   cheapest-model run under auto. It checks:
   - `--new`, talk, leave, and the pod gone after the grace;
   - a timed message and a platform message, each waking it headless;
   - a child made while he is away, with ADR 0115's budget;
   - a child as itself and a child for the lead, each end waking it;
   - an attach while the pool is full of conversations in their grace;
   - a cold conversation restored at attach, timed;
   - the plugins' install time, and each of the installation's plugins
     started.

   About 21M; the least certain share, as trials have taken several
   runs.

   As built: `scripts/check-attended.sh CONTEXT [model]`. The plugin is
   the trial's own, from a marketplace served in the trial by smart HTTP
   (`scripts/git-http-stand-in.py`: the harness clones a marketplace
   shallow, which plain HTTP cannot serve); its SessionStart hook marks
   the pod, and a plugin the marketplace lacks is given too, to be found
   on the session's record. The installation's own plugins cannot be
   fetched in a trial (their marketplace is private, and a trial's proxy
   holds made-up keys); they were timed instead in a pod of the
   installation with a home of its own, through its proxy: the
   marketplace added and one plugin installed and updated in 3 to 5 s
   over three tries, its MCP servers connected with no sign-in (the
   proxy holds their keys). Under ten seconds: the plugins' directory
   stays in the home, and `agent-env` says how long the plugins took
   (`agent: plugins set up in Ns`). Measured on the stand-in, from his
   asking (2026-12-09, on the warm image, where the harness is linked,
   not installed: on an image without it, its download took 84 s of
   every start):
   - `--new` to the harness open at his terminal: 9 s (pod scheduled
     4 s, its set-up done 6 s, the plugins 1 s of it);
   - back to a conversation with the pool full: 13 s (the idle pod
     asked 3 s, the new pod made 7 s);
   - a cold conversation: restored from the store 10 s, at his
     terminal 15 s;
   - after he leaves, the pod ends at the attended grace counted from
     his terminal's closing (the pod notices it 15 to 20 s later).
   On the installation the pod's set-up also logs in the cloud identity
   and installs its plugins from their marketplace (3 to 5 s), and the
   harness starts its MCP servers. The model part is the conversation in
   auto, its acts judged by auto mode's classifier on the model
   (`TRIAL_FORWARD`): the classifier asks the cheapest model and
   `claude-sonnet-5`; with the cheapest answered and `claude-sonnet-5`
   refused by the meter for trials, an act he asked for at his terminal
   and one a writer's message asked for in a headless turn both ran.
   That shows what auto mode allows with the cheapest model deciding,
   not what it allows on the installation, where `claude-sonnet-5`
   answers too; the check's last line names the models that answered
   and those that were not. A run's cost at the meter for trials: two
   answered requests of the cheapest model, about 95,000 tokens of a
   cached prompt (written once, then read), about $0.01 at list price
   on the first run and $0.001 on the next. A conversation the trial
   restores from cold has a turn's mark on its volume, found again
   after the restore.

   What the trial does not try of slices 1 to 4 (the review of slice 5):
   - slice 1: node directories and `Task.Dir` (the sandbox refuses
     hostPath), the conversation's words at `SessionStart`, `task
     finish` refused on a conversation's task to anyone but the owner,
     and the peers query keeping a conversation's latest session (the
     name `AGENT/NAME` in messages is tried);
   - slice 2: no hand-over at compaction and no compaction before the
     lapse (nothing compacts in the trial), `task handover` refused, no
     nudge (the trial is shorter than the nudge's wait), `podDeadline`,
     the attended pool outside `maxLive`, and the choice of the oldest
     of several pods nobody is at (one is ever there);
   - slice 3: a message to the attended agent by name refused, sent or
     timed; the words of an unattended turn reaching it; "last
     visited" in `carman go --list` and `carman top`; the tier and task
     in `dispatcher peers` (a failed install on the record is tried);
   - slice 4: the account (the sandbox has no cloud identity; the
     render's tests cover it);
   - of slice 5's own list: the installation's plugins (timed by hand,
     above) and auto mode with every model of its classifier answering.
6. **Owner-side.** The new entry, `for:` lists, skills' `for:`, the
   lead's and the platform's `writtenBy`, `sessions.attended`; deploy; the desk retired
   later, on his word. Outside this repository.

About 84M in all for slices 1 to 5. The design review's findings added
about 10M (92M); the owner's answers took the hold and `attachedEnv`
out (about 12M less, 80M); the second review's, the away budget as a
tree budget and its wait, about 4M, since removed on his word.
Slices 1 to 3 change nothing for an agent that is not attended.
