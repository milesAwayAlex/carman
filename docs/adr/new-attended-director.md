# ADR new-attended-director: The platform's directing session is an attended conversation; its workers stay in the standing pod

Status: Proposed (2026-12-09). Amends ADR 0118 (more than one attended
agent; an attended agent may hold `addsItems`) and ADR 0053 (a standing
pod opens a session that a message asks it to open, not only a remembered
one). Supersedes nothing.

## Context

The owner, 2026-12-09: "proceed to move the director session onto the
studio model". The platform's directing session runs today in the
standing pod of the platform's interactive agent (ADR 0034), beside the
worker sessions it opens there with `agent-open`. Once ADR 0118 is live,
it is to run as the owner's conversations do: on a pod of its own,
opened with `carman go --new NAME --in AGENT` and brought back with
`carman go NAME`.

It must keep the platform agent's reach and nothing more: this repository,
the installation's definition, the platform's Kubernetes account and the
proxy's keys. It gets no company tools and no cloud identity. It writes to
the platform's worker sessions, the owner's sessions, the assistant and the
dreamer. It adds queue items, hard ones included (`addsItems`,
`addsHardItems`), and the owner's machine answers it. Its workers stay in
the standing pod for now.

What it uses today, and what a pod of an attended agent has instead,
checked against main 108fcb5 and slice/studio-s2 at dbee13a:

| Used today | In the standing pod | On an attended agent's pod |
|---|---|---|
| The work tree: checkouts, worktrees of each slice, briefs and reviews the workers read and write | `~/work`, on the home claim | Not there. The home is an `emptyDir`, and a session Job may mount only `session-*` claims and the cache (`dispatcher-admission.yaml:197-200`). |
| Opening a worker | `agent-open NAME DIR` in its own pod | Opens only in its own pod. `dispatcher attend` in the standing pod reopens only a remembered name (`attend.go:624`, exit 3). |
| The definition | `agent-definition`, from the `installation` ConfigMap | The same, with `definition: true`; the mount is in the job template too (`agents.yaml:411`). Its clone is kept in `~/work/installation`. |
| `child-harness` | Run as bypass, the pod's default | In the image. Under `permissionMode: auto` it refuses bypass and wider flags (ADR 0117). Its children are no wider than the pod. |
| `/share` | The platform's folder | Its own agent's folder (ADR 0098). The Job policy admits it. The owner sees it under the new agent's name. |
| Transcripts of earlier sessions, its own and its workers' | `~/.claude/projects` | Only its own conversation's (`/session/projects`). |
| Memory, and the owner's word cited as his (`cmem note --human`) | The `laptop` role, as an interactive entry | `worker` by default (`agents.yaml:109`). That role may not cite a person (`internal/server/server.go:350`). `memoryRole: laptop` on the entry keeps today's role. |
| Its Kubernetes account and the proxy's keys | `agent`. No key is held `for:` the platform alone. | The same: an entry with no `google` runs as `agent`. The Job policy admits `agent` for sessions. |
| Being reached | `platform/NAME`; workers write to it as one of the platform's sessions | `AGENT/NAME` only. By name it is refused but from the owner and his machine (ADR 0118 section 4). Writers need it in their `writtenBy`, and it needs to be in theirs. |

What assumes one attended agent, or a name:

- Nothing in code names a particular agent. `records.Service.Attended`,
  `DISPATCHER_ATTENDED_AGENTS` and `message.Service.Attended` hold any
  number of agents.
- `carman go --new NAME` without `--in` takes the one attended agent
  (`cmd/carman/conversation.go:52`). Once there are two, it fails and
  asks for `--in`, so every new conversation of the owner's would need
  `--in`.
- The chart refuses `addsItems`, `addsHardItems` and so `addsBudget` on
  an attended entry (`dispatcher.yaml:314`). The reason it gives ("work it
  hands on is a child of one") is about the owner's conversations. It
  does not fit a directing session, whose work is to add the owner's
  items. The rule that protects his conversations is a separate one: no
  grant makes a top-level task *of* an attended agent, and no agent's
  queue item names one (`records/service.go:744-752`, and the usability
  check at `dispatcher.yaml:224`). That rule stays.
- The pool `attended` (`sessions.attended.maxRunning`, slice 2) is one
  pool for every attended agent. A conversation that is idle and
  unattended can be asked to end to make room for his attach. A headless
  wake waits while the pool is full.

## Decision

### 1. A second attended agent, for directing

The installation adds an attended agent for the directing session
(`lifecycle: attended`, `tools: all`, `permissionMode: auto`,
`definition: true`, `memoryRole: laptop`, no `google`, no `mcp`, no
`plugins`). Its grant to add items moves to it from the platform's
entry: only the directing session has ever used it. The owner-side notes
give the entry. The directing conversation is opened by the owner once
(`carman go --new NAME --in AGENT --dir /home/agent/work/...`). It is
then brought back with `carman go NAME` and woken by messages while he
is away, under ADR 0118 unchanged: no hand-over at compactions, no
nudge, the owner alone closes it, and `AwayWords` on each headless turn.

### 2. The work tree is shared, at the same path

A new word on an attended entry, `workFrom: AGENT`, names an interactive
agent. The entry's pods then mount that agent's home claim
(`home-agent-AGENT-0`) twice:

- subpath `work`, read-write, at `/home/agent/work`;
- subpath `.claude/projects`, read-only, at
  `/var/lib/agent/standing/projects`.

The work tree is mounted at the same path, not linked: a worktree
records absolute paths, and git resolves links when it writes them. So
the director and its workers share checkouts, worktrees, briefs and
reviews exactly as they do today, and messages stay messages.

The render fails when:
- `workFrom` names an agent that is not interactive;
- it is set on an entry that is not attended.

The session Job policy admits the named claim for sessions. The
dispatcher's list of directories for that agent (`--dir`,
`DISPATCHER_ATTENDED_AGENTS`) gains `/home/agent/work`.

This works because the claim is `ReadWriteOnce` on a cluster of one
node: every pod on a node may mount it. On several nodes, the volume's
node pins the director's pods to the standing pod's node, which ADR 0099
already lists as unproven.

### 3. A worker is opened in the standing pod by message

`dispatcher send --open DIR [--model MODEL] AGENT/NAME 'BRIEF'` sends to a
session of a standing agent that does not exist yet, and asks its pod to
open it. The message waits as for a remembered session (`open`, ADR
0053). `dispatcher attend` in that pod runs `agent-open [--model MODEL]
NAME DIR` in place of `--reopen`, for a name that is not remembered, and
the new session takes the brief as it starts. The opener's word
(`AGENT_OPEN_HOW`, ADR 0091) names the sender's session.

Allowed:
- only to agents named in the standing entry's new `openedBy` list
  (none by default);
- with DIR within the pod's home;
- a name already open or remembered is not opened again (the message
  goes to it as now).

Without this, the conversation could not start a worker. The owner
could, from his machine (`carman go --new NAME --in platform`), or the
director could ask a running worker to run `agent-open`. Both are
stop-gaps.

### 4. Several attended agents

`sessions.attended.default` names the agent `carman go --new` takes
without `--in`. The dispatcher marks it in the peers' `attended` flag. The
pool stays one pool: the installation raises `maxRunning` by one for the
directing conversation.

### What changes for whom

The standing platform pod stays, for the workers. Its entry loses
`addsItems` and `addsHardItems` and gains `openedBy` and the new agent
in `writtenBy`. The new agent is added where the platform is named
today:
- the `writtenBy` of the owner's agents, the assistant and the dreamer;
- the host's `writtenBy`;
- `dispatcher.readers`;
- `improvement.agents` and `messagesOf`;
- the account holders' `agents`.

`proofAgents` stays as it is. No credential, key or cloud binding is
added.

## The hand-over

1. Slices 1 to 3 merged; ADR 0118 deployed; the entry deployed.
2. The standing director writes a hand-over note to
   `~/work/` and stops starting work:
   - the open slices, each worker's session and what it waits on;
   - pending owner decisions;
   - the queue items it added.
3. The owner opens the conversation, `carman go --new NAME --in AGENT
   --dir /home/agent/work/carman`, and tells it to read the note.
4. The new director tells each running worker its address. The old one
   is closed in the standing pod (`agent-open --close`). Its window ends
   and it is not remembered, so a late message to it waits, its sender
   told after ten minutes (ADR 0075), and does not reopen it beside the
   new one. Its transcript stays readable at
   `/var/lib/agent/standing/projects`.
5. The workers finish in the standing pod.

Later, the director's own children (ADR 0118 section 4), which mount the
same work tree, could replace standing workers. That is not decided here.

## Slices

Each slice is on its own `slice/` branch and merged when `scripts/test.sh
--strict` passes.

1. **Chart.**
   - `workFrom`: the mounts, the Job policy, and `/home/agent/work` among
     the agent's directories;
   - `addsItems`, `addsHardItems` and `addsBudget` allowed on an attended
     entry;
   - `sessions.attended.default`.

   Check: `internal/chartcheck` tests. They render the two mounts, the
   policy's claim and the directories; they refuse a bad `workFrom`; and
   they show an attended agent's grant usable only through an agent that
   is not attended, while the records still refuse a top-level task of an
   attended agent. About 200 lines.
2. **Opening by message.**
   - `send --open`, its wait, and `openedBy`;
   - `attend` running `agent-open NAME DIR`, the opener recorded;
   - `carman go --new` taking the default.

   Check: the `message` and `cmd/dispatcher` attend tests with a fake
   `agent-open`, refused, opened and already-open, and `cmd/carman`
   tests. About 500 lines.
3. **A trial.** `scripts/check-attended-director.sh CONTEXT`: a sandbox
   trial with a standing agent and an attended one with `workFrom`, on
   the stand-in (no model). It checks:
   - the conversation opened in `/home/agent/work`;
   - a file and a worktree made in either pod, usable in the other;
   - a queue item added from the conversation;
   - a message each way with a standing session;
   - a worker opened with `--open`, taking its brief;
   - the pod ended after its grace and woken by a worker's message.

   About 300 lines.
4. **Owner-side.** The entry, the lists, `openedBy`, the pool's size;
   the hand-over. Outside this repository.

About 1,000 lines, roughly 30M weighted tokens with reviews (scaled
from ADR 0118's slices).

## Considered

- **A clone in `/session/work` and messages only.** Briefs fit a message
  (64 kB), but the workers' commits are not pushed. The director could
  then neither review nor merge their branches.
- **A node directory for the work tree.** It means moving `~/work` and
  every worktree's recorded path. The claim is already where the tree is.
- **`kubectl exec` into the standing pod to run `agent-open`.** It needs
  `pods/exec` on the installation's namespace for the agents' account:
  new access, and to every pod.
- **Keeping the grant on both entries.** It doubles the daily count the
  owner set.

## Open points for the owner

None need new access or a credential.
