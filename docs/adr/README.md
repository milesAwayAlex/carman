# Architecture decision records

One decision per file. Each record has a status line, the context, the
decision, and its consequences.

- **Proposed**: written down, not yet agreed by the owner.
- **Accepted**: agreed. The file is not edited again.
- **Superseded by NNNN**: replaced. Only the status line changes.

To change a decision, add a new record and mark the old one superseded.
A new record is written as `new-SLUG.md` and numbered when it is merged
(`scripts/adr-number.sh`).

| # | Decision | Status |
|---|---|---|
| [0001](0001-agent-sdk-on-own-infrastructure.md) | Build on the Claude Agent SDK on our own infrastructure | Accepted |
| [0002](0002-bill-to-subscription.md) | Bill inference to the owner's Claude subscription | Accepted |
| [0003](0003-kubernetes-on-gcp.md) | Run on Kubernetes on GCP with workload identity | Accepted |
| [0004](0004-memory-as-network-service.md) | Memory is a standalone network service | Superseded by 0012 |
| [0005](0005-build-the-memory-service.md) | Build the memory service rather than adopt one | Accepted |
| [0006](0006-no-model-calls-in-memory.md) | The memory service makes no model calls | Accepted |
| [0007](0007-go-and-postgres.md) | Go and Postgres | Accepted; Postgres half superseded by 0015 |
| [0008](0008-rows-with-supersession.md) | Rows with supersession, not a graph database | Superseded by 0015 |
| [0009](0009-human-owned-requirements.md) | Requirements are human-owned | Accepted |
| [0010](0010-development-conventions.md) | Development conventions for the memory service | Accepted |
| [0011](0011-one-timeline-for-entries.md) | Entries have one timeline: when the memory held them as current | Accepted |
| [0012](0012-http-api-and-cli.md) | The memory interface is an HTTP API with a CLI | Accepted |
| [0013](0013-benchmark-approach.md) | Benchmark with a retrieval set and a task stream | Accepted |
| [0014](0014-notes-carry-evidence.md) | A note carries its evidence; humans are cited only from the laptop | Accepted |
| [0015](0015-markdown-library-in-git.md) | Memory is stored as markdown notes in a git repository | Accepted |
| [0016](0016-index-and-flashback.md) | An index at session start and flashback at key moments | Accepted |
| [0017](0017-growth-replacement-and-near-duplicates.md) | As memory grows: a larger index, replacement by working agents, a question before a near-duplicate | Accepted |
| [0018](0018-consolidation-runs.md) | Consolidation works in runs that are logged, capped and reverted by a note | Accepted |
| [0019](0019-memory-service-on-kubernetes.md) | The memory service runs on Kubernetes from the start, on the local cluster first | Accepted |
| [0020](0020-hook-output-limit-and-brief.md) | In Claude Code the index fits the hook's limit, in parts; a small model can read the rest | Accepted |
| [0021](0021-scope-is-kept-on-replacement.md) | A replacement keeps the scope of what it replaces; applying everywhere is said out loud | Accepted |
| [0022](0022-repository-identity.md) | A repository is named by its origin remote, not by its directory | Accepted |
| [0023](0023-a-note-says-who-it-is-for.md) | A new note says who it is for | Accepted |
| [0024](0024-the-service-runs-the-command-line.md) | The service runs the command line; the installed binary relays | Accepted |
| [0025](0025-a-note-can-correct-part-of-an-entry.md) | A note can correct part of an entry, which is kept and points at the correction | Accepted |
| [0026](0026-here-does-not-narrow-a-replacement.md) | `--here` does not change who a replacement is for | Accepted |
| [0027](0027-the-dreamer-is-the-first-agent.md) | The dreamer is the first agent, and it runs on the cluster beside the memory | Accepted |
| [0028](0028-carman-holds-its-own-credentials.md) | carman holds its own credentials, as secrets in its cluster | Accepted |
| [0029](0029-consolidation-is-checked-as-it-writes.md) | Consolidation is checked as it writes; what fails is retried with the reason, then escalated | Accepted |
| [0030](0030-carman-is-packaged-as-a-chart.md) | carman is packaged as a Helm chart | Accepted |
| [0031](0031-agents-reach-the-outside-through-a-proxy.md) | Agents reach the outside through a proxy that holds their credentials | Accepted |
| [0032](0032-what-runs-on-a-cluster-does-not-carry-the-project-name.md) | What runs on a cluster does not carry the project's name | Accepted |
| [0033](0033-on-a-shared-cluster.md) | On a shared, managed cluster: published images, secrets made in the cluster, a nightly copy to a bucket | Accepted; the nightly copy superseded by 0038; the install at each job's start, in part, by 0041 |
| [0034](0034-an-interactive-agent.md) | An agent can be interactive: a standing pod a person attaches to | Accepted |
| [0035](0035-credentials-that-do-not-last.md) | A credential that does not last is renewed beside the proxy | Accepted |
| [0036](0036-the-owners-attention.md) | An agent asks for the owner's attention with one command, and the owner can pick its conversation up | Accepted; resuming from an interactive agent superseded by 0040; the dreamer's questions as a message: 0070 |
| [0037](0037-services-and-a-namespace-of-their-own.md) | Agents reach the installation's services on the cluster, and have a namespace to run their own | Accepted |
| [0038](0038-state-is-copied-to-a-store-the-platform-gives.md) | The installation's state is copied to a store the platform gives, by a job of the chart | Accepted |
| [0039](0039-the-dispatcher-keeps-its-state-in-tables-of-its-own.md) | The dispatcher keeps its state in tables of its own, in a Postgres database it owns | Accepted |
| [0040](0040-a-conversation-is-resumed-as-its-agent.md) | A kept conversation is resumed as the agent that had it, in a pod of its own | Accepted |
| [0041](0041-a-job-starts-from-a-warm-image-made-in-the-cluster.md) | An agent's job starts from a warm image, made in the cluster and kept in the installation's registry | Accepted |
| [0042](0042-the-dispatcher-runs-as-a-service-that-starts-jobs-and-watches-every-job.md) | The dispatcher runs as a service that starts Jobs from CronJob templates and records how every Job ended | Accepted |
| [0043](0043-the-dispatcher-keeps-time-says-what-did-not-happen-and-reads-usage.md) | The dispatcher starts work on time, says what did not happen, and reads the account's usage | Accepted |
| [0044](0044-what-memory-is-not-for-what-adds-to-an-entry-and-what-the-dreamer-may-read.md) | What memory is not for; a note that adds to an entry; what the dreamer may read and check | Accepted |
| [0045](0045-messages-between-sessions-agents-and-the-owner.md) | Messages between sessions, agents and the owner are events in the dispatcher's log | Accepted |
| [0046](0046-a-restricted-routine-may-run-named-commands-that-only-read.md) | A restricted routine may run named commands that only read | Accepted |
| [0047](0047-who-may-write-to-an-agent.md) | Who may write to an agent: the owner, its own sessions, an answer, and the agents it lists | Accepted |
| [0048](0048-the-notice-channel-is-open.md) | The channel that carries notices to the owner is mostly trusted, not private: a notice says roughly what happened and how urgent, with no personal data, internal identifiers or keys | Accepted |
| [0049](0049-sessions-on-the-owners-machine-are-a-place-with-a-token-of-its-own.md) | Sessions on the owner's own machine are a place with a token of its own: they write as the owner may, are written to as ADR 0047 allows, and a message for one that is not running waits for the next of its name | Accepted |
| [0050](0050-the-model-credential-is-held-at-the-proxy-which-records-what-each-agent-used.md) | The model's credential is held at the egress proxy, which knows each caller by its pod's address and records what each agent used | Accepted |
| [0051](0051-the-owners-token-stays-on-the-owners-machine-and-the-dispatcher-knows-its-hash.md) | The owner's token stays on the owner's machine, and the dispatcher knows only its SHA-256; the owner's client runs there | Proposed |
| [0052](0052-the-usage-reading-reads-every-model-the-installation-uses.md) | The usage reading reads every model the installation uses, the cheapest hourly and the others less often; a refusal for a limit is a reading; a task whose ladder starts with a refused model waits | Proposed |
| [0053](0053-a-standing-agents-pod-attends-to-its-own-sessions.md) | A standing agent's pod attends to its own sessions: it says when a harness has gone, and opens a remembered session a message waits for | Proposed |
| [0054](0054-a-trial-installation-runs-in-an-agents-sandbox.md) | A trial installation runs in an agent's sandbox: the chart from a checkout, with the trial's own tokens, several side by side, each one's objects named and labelled for it and taken down by its label; a trial dispatcher starts Jobs with an account the installation makes for it | Proposed |
| [0055](0055-an-installation-may-have-several-accounts-for-the-model-and-the-proxy-holds-one.md) | An installation may have several accounts for the model: their credentials stay on the owner's machine, the proxy holds one, the choice is in the installation's definition, and usage readings count since the latest change | Proposed |
| [0056](0056-an-agent-may-read-the-installations-definition-and-propose-a-change-to-it.md) | An agent the installation chooses reads its definition in its pod, and proposes a change as commits in a message that an action on the owner's machine applies, deploying nothing | Proposed |
| [0057](0057-carman-go-puts-the-owner-in-a-session-wherever-it-runs.md) | `carman go` lists the sessions, those waiting on the owner first, and puts him in one wherever it runs: in a pod, a view of its own for each client, with no status line and no prefix | Proposed |
| [0058](0058-the-platform-keeps-a-list-of-its-own-improvements.md) | The platform keeps a list of what should be improved in itself, as events in the dispatcher's log; a scheduled surveyor reads the evidence the log holds and adds to it; the dispatcher decides by rule what may start by itself, and withholds it until switched on | Proposed |
| [0059](0059-every-scheduled-job-may-be-started-by-the-dispatcher.md) | Every scheduled job of the chart (the dreamer, the backup, the warm job, agents) may be started by the dispatcher, each by a value, its CronJob a suspended template; places of the dispatcher's limit are kept for scheduled work | Proposed |
| [0060](0060-pacing-is-a-line-to-each-windows-reset.md) | Pacing is a line to each window's reset, with the rate it is used at; work below a priority waits while a window is ahead of its line, and room that will be lost is said | Proposed |
| [0061](0061-any-agent-may-be-held-to-named-tools-and-commands.md) | Any agent may be held to named tools and commands, as the dreamer is: its entry's `tools:` names the memory command, commands with their subcommands, read-only prefixes, MCP tools and directories; the surveyor runs only `dispatcher improve` | Proposed |
| [0062](0062-a-task-may-start-after-another-and-admission-reads-the-ladder-a-job-starts-with.md) | A task may start after the tasks of a class submitted before it have ended, however they ended, waiting at most a time and then running anyway (the backup after the dreamer); admission judges a task by the ladder of the first routine its job runs | Proposed |
| [0063](0063-work-starts-when-something-happens.md) | Work starts when something happens: a rule starts a task of a class for an event in the log, once, at most so often, and never for a rule's own run; a watch and a signed hook record what happens outside; a run is handed tokens, not text | Proposed |
| [0064](0064-usage-and-budget-at-the-proxy.md) | The meter reads the account's standing from the headers of the answers it passes and writes it as the job's readings, and the job reads only a model nobody called; an agent may be held at the proxy to weighted tokens a day or a pod, refused with a 402, the owner changing it without a deploy | Proposed |
| [0067](0067-a-limit-is-an-outcome.md) | A run for a message that stops at the plan's usage limit is an outcome: the sender is told the work was not done and when it resets, and the message is sent again once after, if asked; a standing session stopped at the limit is told to whoever waits on it by its pod's watcher | Proposed |
| [0070](0070-the-dreamer-is-a-party.md) | The dreamer is a party to messages: written to by name, it answers in a run resumed as the dreamer, writes only to the owner and in answer, and sends its questions for the owner as a message | Proposed; to whom it writes amended by 0107 |
| [new](0072-the-meter-keeps-its-count-across-a-restart.md) | The meter, told to end, lets its answers finish and sends all it holds, trying for twenty seconds; a long session's use is written in parts of five minutes; the trials' count of requests a day is taken back from the log | Proposed |
| [0124](0124-disk-guard.md) | Agents' regenerable caches (Go's build cache, npm's, pnpm's, pip's) are held to a size, oldest first and never what a build used within an hour; the dispatcher reads each node's free disk space from its kubelet and tells the owner once per line crossed, well before eviction | Proposed |
| [0132](0132-pod-usage.md) | Each minute the dispatcher keeps what each pod uses (memory working set, CPU) and for whom, as derived and never guessed, each node's CPU, memory and I/O pressure, each start's wait for a place and each pod's wait to be scheduled; a day of minutes, eight days of five minutes, 92 of hours; read by kind and agent as percentiles | Proposed |
| [0125](0125-retries.md) | A task may ask to be tried again after a failed attempt, a bounded number of times and a wait apart (an overrun never); a notice asks for three, two minutes apart, so that it outlasts the egress proxy's restart | Proposed |
| [0128](0128-go-cache.md) | An attended agent that shares a standing agent's work tree keeps Go's build and module caches there, by two variables of its entry, so that its children build warm; ADR 0124's trim holds the build cache to its bound | Proposed |
| [0133](0133-build-slots.md) | Heavy commands take one of a few build slots of their node, held by the dispatcher as leases; shipped recording only, switched on at run time | Proposed |
| [0134](0134-notice-readers.md) | Agents the owner names (`dispatcher.noticeReaders`, empty as shipped) read the words of every notice to the owner and of each message to the owner; a reader reads from each of its pods, lifecycle pods among them | Proposed |
| [0135](0135-maintenance-windows.md) | A planned stop tells the owner once: a maintenance window, opened by the owner or his machine for 30 minutes at most, holds the notices a stop explains and records each; at its end one notice of what failed and what came back, and what has not within 15 minutes is told as usual; never extended, an hour between windows | Proposed |
| [0136](0136-reopen-ended.md) | A session opened again after its pod went is told first what of its ended there: a standing pod's, by its first prompt; a lifecycle session whose pod went without saying so, by a message naming its registered commands that ended | Proposed |
| [0137](0137-maker-extends.md) | The agent that made a top-level task on the owner's behalf, from any of its sessions, may give it a later budget within its addsBudget (the refusal naming the room left) or a later deadline; children, a child, the owner's and an attended agent's tasks stay as they were | Proposed |
| [0138](0138-ask-the-maker.md) | A session of a task another session made asks that session, not the owner: its message to the owner and its notify-owner go to the session that made its task (a child's: its parent's), past one closed or forgotten to the one above, at the top the owner; the owner's notice names the session that acts on his answer; his own sessions, conversations and tasks are as they were | Proposed |
| [0139](0139-cold-exclude.md) | A cold copy leaves out what the directories `sessions.coldExclude` names hold (`node_modules`, `.pnpm-store`); restored, the volume names them and the woken session is told to install them again | Proposed |
| [0140](0140-oom-told.md) | A session woken after its pod was killed for memory is told so: the reconciler takes the cause from the Job's end (memory with its limit, an eviction, a deadline) with the heavy commands the pod held build slots for, and the wake says it, with the count in the task and what to do instead; the third kill in a task escalates it; no further try while a revived session is in a turn; the owner's notice says the session is woken again | Proposed |
| [0141](0141-disk-admission.md) | The disk is a place: while the disk where sessions' volumes are (`dispatcher.disk.admitOn`, and no other) has under `dispatcher.disk.admitBelow` free (28Gi) or under `admitInodesBelow` of its inodes (20%), no new lifecycle session starts (a task's start, a wake of a session whose volume left the node); they wait for disk and start in order above the line and its margin, copies going first; a copy that failed goes after those not tried, and its third failure is told once with the volume's size | Proposed |
| [0144](0144-timed-sent.md) | A message at a time is sent as the session that asked for it, without asking again whether a pod may act as it (the session may be in another pod or none); one whose sending fails holds no other back, is tried at each pass, and after an hour of failing is refused and its sender told; one sent late says it could not be sent at its time | Proposed |
| [0145](0145-room-order.md) | An agent's waits for room (`sessions.maxLive`) are one order, by when each began: a task's first session from its making, a wake from its first refusal; a start or wake takes a place only where the waits before it leave one, the waiting tasks then started at once, and a held wake not tried for two minutes keeps no place | Proposed |
| [0146](0146-deadline-not-failure.md) | A lifecycle session's pod ended by its Job's deadline is an ordinary end of the pod: its notice withheld (`pod_deadline`), the end on the session's record with whether a turn was cut, the commands that ran and what wakes it, and the owner told only of a cut turn nothing takes up; one wake per session (the message's wake under the session's lock in the database), and a wake's pod that finds its session taken ends well with a note | Proposed |
| [0147](0147-codex-trial.md) | Codex under a ChatGPT plan is tried in a trial and switched on nowhere else: one pinned release laid over the trial's agent image (`TRIAL_CODEX`), a person's sign-in held and renewed by the trial's proxy alone (`codex-credential`), a placeholder that names no account in the pod, and `egress.watched`, by which the proxy closes a credential's host but for named paths, caps the counted one and logs each answer's standing and use; `scripts/check-codex.sh` passed against real turns, and the record says what they answered (interception, renewal, WebSocket then HTTP, the hooks, no sandbox in an unprivileged pod, the costs) | Proposed |
| [0148](0148-harness-parity.md) | Two harnesses at parity, as a design and a plan of slices: the harness is a property of a tier (`harness`, `claude` where unset), so every place that takes a tier takes Codex; what differs is behind one package; the installation's proxy holds and renews the sign-in and the meter gets a second provider; what an agent may do is carried, held by a managed hook, or refused, never bypass silently; a task crosses harnesses by a hand-over or a move; equal is `scripts/check-parity.sh` passing a matrix of the checks for both; evaluations after parity set each tier's Codex model and effort | Proposed |
