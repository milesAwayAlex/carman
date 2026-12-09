# ADR 0119: The platform's directing session is an attended conversation; its workers are its children

Status: Proposed (2026-12-09). Amends ADR 0118 in two ways: there may be
more than one attended agent, and an attended agent may hold `addsItems`.
Supersedes nothing. Checked against main 108fcb5 and slice/studio-s2 at
e5e8a2d.

## Context

The owner, 2026-12-09: "proceed to move the director session onto the
studio model". Today the platform's directing session runs in the
platform's standing pod (ADR 0034). Its workers (builders and reviewers)
run beside it there: sessions it opens with `agent-open`, in bypass mode
and with no budget. Once ADR 0118 is live, the directing session is to
run as the owner's conversations do:
- on a pod of its own;
- opened with `carman go --new NAME --in AGENT`;
- brought back with `carman go NAME`.

Its work is handed out as an owner's conversation hands out its own:
as child tasks of the conversation, run as the same agent (ADR 0118
section 4, "as itself").

It keeps the platform agent's reach and nothing more:
- this repository and the installation's definition;
- the platform's Kubernetes account and the proxy's keys;
- no company tools and no cloud identity.

It writes to:
- the platform's sessions;
- the owner's sessions;
- the assistant and the dreamer.

It adds queue items, hard ones included (`addsItems`, `addsHardItems`).
The owner's machine answers it.

What a pod of an attended agent has in place of what the directing session
uses today:

| Used today | In the standing pod | On an attended agent's pod |
|---|---|---|
| The work tree: checkouts, slice worktrees, briefs and reviews | `~/work`, on the home claim | Not there: the home is an `emptyDir` (`agents.yaml:360`). A session Job may mount only `session-*` claims and the cache (`dispatcher-admission.yaml:194`). |
| Its workers | `agent-open NAME DIR` in its own pod | Children of its conversation, each in a pod of its own, from the same template. |
| The definition | `agent-definition`, from the `installation` ConfigMap | The same, with `definition: true` (the mount is in the job template too, `agents.yaml:412`). |
| `child-harness` | The pod's mode, bypass | Under `permissionMode: auto` it refuses bypass and wider flags (ADR 0117). |
| `/share` | The platform's folder | Its own agent's folder (ADR 0098), which the Job policy admits. |
| Transcripts of earlier sessions | `~/.claude/projects` | Only its own conversation's and its children's (`/session/projects`). |
| Memory, citing the owner's word (`cmem note --human`) | The `laptop` role | `worker` by default (`agents.yaml:109`), which may not cite a person (`internal/server/server.go:352`). `memoryRole: laptop` keeps today's role. |
| Kubernetes account and the proxy's keys | `agent`; no key is held `for:` the platform alone | The same: an entry with no `google` runs as `agent`. |
| Being reached | `platform/NAME` | `AGENT/NAME`. A message by name is refused except from the owner and his machine (ADR 0118 section 4). |

What assumes one attended agent:

- Nothing in code names an agent. `records.Service.Attended`,
  `DISPATCHER_ATTENDED_AGENTS` and `message.Service.Attended` hold any
  number of attended agents.
- `carman go --new` without `--in` takes the one attended agent
  (`cmd/carman/conversation.go:53`). With two, it fails and asks for
  `--in`.
- The chart refuses `addsItems`, and so `addsHardItems` and `addsBudget`,
  on an attended entry (`dispatcher.yaml:314`). What protects the owner's
  conversations is a different rule: no grant makes a top-level task *of*
  an attended agent, and no agent's queue item names one
  (`records/service.go:744-752`, `dispatcher.yaml:224`). That rule stays.
- There is one `attended` pool for every attended agent (slice 2). An
  owner's attach to a full pool asks the oldest idle, unattended pod to
  end. A headless wake waits for a place.

## Decision

### 1. A second attended agent, for directing

The installation adds an attended agent with the following entry:
- `lifecycle: attended`, `tools: all`, `permissionMode: auto`;
- `definition: true`, `memoryRole: laptop`;
- no `google`, `mcp` or `plugins`.

The grant to add items moves to it from the platform's entry. Only the
directing session has used it.

The owner opens the conversation once and comes back to it after that. It
runs under ADR 0118 as it stands:
- no hand-over at compactions;
- no nudge;
- only the owner closes it;
- `AwayWords` on each headless turn.

The owner-side notes give the entry.

### 2. The work tree is shared, at the same path

A new word on an attended entry, `workFrom: AGENT`, names an interactive
agent. The entry's pods mount that agent's home claim
(`home-agent-AGENT-0`) twice:

- subpath `work`, read-write, at `/home/agent/work`;
- subpath `.claude/projects`, read-only, at
  `/var/lib/agent/standing/projects`.

The tree is mounted at the same path, not linked: a worktree records
absolute paths, and git resolves links when it writes them. The agent's
directories for `--dir` (`DISPATCHER_ATTENDED_AGENTS`) gain
`/home/agent/work`.

The render fails when:
- `workFrom` names an agent that is not interactive;
- `workFrom` is on an entry that is not attended;
- no Job policy is rendered (neither `sessions.deletePolicy` nor
  `dispatcher.jobPolicy`): nothing else holds the sessions to the two
  mounts.

**The Job policy** admits the claim only under all of these conditions
(review S1):
- the Job is a session's (`lifecycle: session`);
- its pod's `agent` label is an entry whose `workFrom` names the claim's
  agent;
- every mount of the claim has subpath `work`, or has subpath
  `.claude/projects` with `readOnly: true`;
- no container takes the claim as a device (`volumeDevices`).

Any other session Job that mounts the claim is refused, as is any other
subpath or a `subPathExpr`. A Job of another kind may mount a standing
home only as the backup's account, and only read-only, as the backup's
template mounts it (review of the policy, S1 and round 2; before, any of
the dispatcher's Jobs could, whole and read-write, with backup on).

All of this is rendered only where an entry names `workFrom`. An
installation with none renders its policy as before, byte for byte, so
nothing of it reaches a cluster unchecked. Before any entry with
`workFrom` is deployed, `scripts/check-dispatcher-admission.sh CONTEXT`
must pass on the cluster. That script renders with a `workFrom` entry, so
the server type-checks the rule and estimates its cost. It also tries the
allowed and refused Jobs as server dry runs: the agent's own, another
agent's, the whole home, `.claude`, read-write transcripts,
`subPathExpr`, a second name, an init container, a device in a second
container, a session volume as a device (allowed), another kind's Job,
read-write and read-only, the agent's own template as a Job that is not
a session's, and the backup's, read-only and read-write. Each refusal
must come from the rule expected, by its message. (A subpath with `..`, and a volume
both mounted and taken as a device in one container, the API refuses
before any policy.)

The gate passed for the rules at 038652f (2026-12-09, on the owner's
machine against the local cluster, Kubernetes v1.36.6+k3s1): exit 0,
all 42 tries as wanted. The three policies type-checked with no warning.
w1, w12 and w13 were allowed; w2 to w11, w14 and w15 were refused, each
by the policy expected. w16 and the matching of each refusal to its
rule's words came later and have not yet run on a cluster. The script
must run again whenever these rules change.

What the policy holds is the dispatcher's own Jobs, against its own
mistakes. The `agent` label it reads is set by the dispatcher, from the
CronJob template. A dispatcher that set the label itself could pass the
rule, as it could pass the others (`kind`, `lifecycle`), and no agent can
make a Job. A claim named `session-*` that is bound in advance to the
home's volume would pass as well. It binds only to a volume that is free,
and a live home's volume is not free. That gap was there before, and it
is not closed here.

`ReadWriteOnce` lets every pod on one node mount the claim. On several
nodes, the volume's node pins these pods to the standing pod's node, as
ADR 0099 already lists for node directories.

**Children inherit it.** The conversation's children are tasks of the same
agent and run from the same template. Each child's pod mounts the tree
read-write, takes the `laptop` role and the agent's grant, and runs in
`auto`. That is what lets a child build and review in the worktrees as
today's workers do.

**Auto mode is no boundary here.** While workers in the standing pod
still run in bypass, they run what the director and its children write in
the tree. That includes:
- hooks and scripts, and test files;
- a checkout's `.git/hooks` and `.git/config` (`core.hooksPath`,
  `core.fsmonitor`, aliases);
- a project's `.claude/settings.json`, `.mcp.json` and `CLAUDE.md`;
- a flake's shell hook;
- symlinks. A relative link such as `repo/x -> ../../.claude/settings.json`
  dangles in the director's pod and resolves in the standing pod, so a
  write there through it lands in the standing home.

That is no worse than today, where the director runs in that pod. The ADR
counts the review and the owner's merge, not auto mode, as the guard over
the tree.

**A symlink at `~/work` itself.** The kubelet resolves the subpath as it
finds it. If something in the standing pod replaced `~/work` with a link
(`work -> .`), the director's pods would mount what the link names inside
the volume, up to the whole home. The kubelet refuses a link that leaves
the volume. Only the standing pod can make that link, and it holds the
whole home already. The mount is the standing pod's own tree, as that pod
keeps it.

**A missing directory.** The kubelet makes a missing subpath directory.
This ADR first guessed it would be root's and closed to the standing
agent. The trial found otherwise (2026-12-09, k3s, the pod's `fsGroup`
10001): both were made `root:10001`, mode `2777`. That is setgid and
writable by all, so the standing agent writes them, though it cannot
change their mode. The standing pod's
start now makes both itself (`agent-session`), so the kubelet makes
neither unless the director's pod starts first. The trial removes both
before the conversation's first pod and checks that the standing agent
can write them after.

### 3. Several attended agents

`sessions.attended.default` names the agent `carman go --new` takes
without `--in`. The dispatcher marks it in the peers
(`attended_default`). `carman go --new` names it in its error when there are
several attended agents and none is the default, and `carman go --list`
marks it. There is still one pool, and the installation raises its size.

### 4. If children cannot work headless: the fallback

The trial measures, on the cheapest model, whether auto mode lets a
headless child do a builder's round and the director do a merge turn
(slice 2). If it does not, workers stay in the standing pod, opened by
message:
- `dispatcher send --open DIR platform/NAME 'BRIEF'`;
- `dispatcher attend` there runs `agent-open NAME DIR` for a name it does
  not remember;
- only agents in the standing entry's `openedBy` may ask;
- there is a daily count, as for `addsItems`;
- DIR must be within `~/work`.

That costs about 500 lines and is built only on that result.

### 5. A conversation counts the children it has now

`sessions.maxChildren` counts every child a task ever had, cancelled ones
too (ADR 0099's review S4, ADR 0102), so that a loop that makes and
cancels children stays bounded. A conversation never finishes. Under that
count it would stop after its tenth child until the owner raised it, and
the owner wants agents to work without him (2026-12-09: "make sure the
caps are high enough").

So an owner's conversation counts only its children that have not
ended. A child handed to the owner and still running counts: handing it
frees no place (review round 2, R2-S1). Any other task keeps the count of every child, which
bounds a tree that ends. This holds for every attended agent, studio's
conversations as well.

What it gives up: for a conversation, a make-and-cancel loop is bounded
only at any one time (its open children, the agent's `maxLive`, the
sessions' pool), not over the conversation's life. Each child still has
its own budget, and every child is on record with who made it.

Nor is a count over time added in its place (review round 2, R2-S2). A
session that makes a child, lets it fail and makes it again, all day, is
bounded only per child and by the account's windows. The owner removed
the away budget on the same question (ADR 0118, "remove the limits for
now"), so his conversations have no bound over time while he is away. A
count over time is listed under "Later".

## What children need to work without the owner

These are values for this installation (owner-side), sized for a
director with two builders, two reviewers and one helper at a time.

| Value | Default | Recommended | Why |
|---|---|---|---|
| `sessions.maxLive` | 5 | 6 | It counts one agent's sessions that hold a pod, children included. The conversation is in the attended pool and not counted. Five children and one decide child is six. The value applies to every agent. |
| `sessions.maxRunning` | 6 | 7, then 8 once the desk retires | The pool of every lifecycle agent's session pods. The dreamer's and the assistant's runs share it with the director's children, and must not wait behind them at night. |
| `sessions.attended.maxRunning` | 6 | 7 | Studio's six, plus the director. |
| The entry's `resources` | | requests `{cpu: 250m, memory: 768Mi}`, limit `{memory: 6Gi}` | The children use it too. Eight pods at 768Mi, seven conversations at 1Gi, and the standing pods and services must fit the node's 19.5 GiB of requests. A strict run with the race detector fits in 6Gi. |
| `sessions.cache.storage` | none | `20Gi` | Each child's pod starts with an empty Go cache, so every wake rebuilds everything. The cache is shared, `ReadWriteOnce` on one node. The trial times a cold and a warm `scripts/test.sh -run`. |
| `sessions.maxChildren`, for a conversation | 10 | 10, counted as the children it has now (section 5) | Five live children plus the ones waiting for room. No owner step. |
| Child budgets | `sessions.messageBudget`, 20M, when none is named | The director names one: about 25M for a builder of a slice the size of ADR 0117's slice 3 (about 1,100 lines cost about 20M), and 8M for a review round. | Slice 2 removed the cap under a task with no budget, so the director extends with `task extend`. |
| The nudge | 30 minutes, fixed (`revive.go:230`) | No value. A child finishes its task at the end of each round, and the next round is a follow-up message (ADR 0101). | An open task with no turn is asked to finish after 30 minutes, and the owner is told after 60. `task state waiting` does not stop that. A finished task's follow-up is never nudged. |
| `sessions.followUpBudget` | 5M | 10M | One review or fix round as a follow-up. |

`/share/limits-audit.md` was not there when this was written. Its numbers
replace these where they differ.

## The hand-over

1. Slice 1 is merged, ADR 0118 is deployed, and the entry and values are
   deployed.
2. The standing director stops starting work. It writes a hand-over note
   to `~/work/` with:
   - the open slices, and each worker's session and what it waits on;
   - pending owner decisions.

   It also carries over, or settles, what does not carry over by itself
   (review S4):
   - **Queue items and top-level tasks it added.** Their end is told to
     its session by a message that never waits, so after the close
     nobody hears it. The note lists each item's ID, and the new director
     watches them in `dispatcher priority list`.
   - **Timed messages** (`dispatcher timed`). The old director cancels
     each one, and the note lists them for the new director to ask for
     again.
   - **The day's `addsItems` count.** The count is per agent, so moving
     the grant starts it again at zero. The note says how many items the
     old director added in the last 24 hours (and how many hard ones). The
     new director adds no more than the rest of the day's grant.
   - **Questions waiting for an answer.** The old director tells each
     addressee to answer `director/NAME`.
3. The owner opens the conversation, `carman go --new NAME --in AGENT --dir
   /home/agent/work/carman`, and tells it to read the note.
4. The new director tells each running worker its address. The old one
   is closed with `agent-open --close`, so a late message to it waits and
   its sender is told after ten minutes (ADR 0075). It is not reopened
   beside the new one. Its transcript stays readable under
   `/var/lib/agent/standing/projects`.
5. The workers that are running finish in the standing pod. New work goes
   to children. Once no standing worker is left, the standing pod holds
   only the tree. Moving the tree off it, and retiring the pod, are a
   later step.

## Smaller points

- `carman go --new --in X`: X an attended agent opens a conversation. X a
  standing agent opens a session in its pod and says it is no
  conversation. Any other X is refused, naming the attended agents.

- `~/work/installation` is one clone for both pods. Only the director
  proposes changes to the definition; the standing pod's sessions do not.
- The `laptop` role lets a headless turn, or a child woken by an agent's
  message, record a note as the owner's word. Today's standing director
  can do that too. The dreamer's rule (ADR 0097) checks who opened the
  conversation; the `laptop` role checks nothing.

## Slices

Each slice is on its own `slice/` branch and merged when `scripts/test.sh
--strict` passes.

1. **Chart and default.**
   - `workFrom`, with its mounts, its directories and the narrowed Job
     policy;
   - `addsItems`, `addsHardItems` and `addsBudget` allowed on an attended
     entry;
   - a second attended entry;
   - `sessions.attended.default` through to the peers and `carman go`.

   Check: `internal/chartcheck` tests. They render the mounts, the
   directories and the policy; refuse a bad `workFrom`; and show the
   grant usable only through an agent that is not attended, while the
   records still refuse a top-level task of an attended agent. Dispatcher
   and `cmd/carman` tests cover the default. About 300 lines.

   As built:
   - The render takes `workFrom` (a job's word) only on an attended entry
     naming an interactive agent. It refuses `sessions.attended.default`
     unless it names an attended agent.
   - The Job policy holds `variables.workFrom` (each claim, with the
     agents that may mount it) and reads the Job's agent from its pod
     template's `agent` label. It refuses a session Job's mount of such a
     claim unless the mount has subpath `work`, or `.claude/projects`
     with `readOnly`. A `subPathExpr` is refused, and so is the claim as
     a device (`volumeDevices`). A Job of another kind may mount a
     `home-agent-*` claim only as the backup's account, every mount of it
     read-only.
   - These parts of the policy are rendered only where an entry names
     `workFrom`; otherwise the policy is as before, byte for byte (the
     repository's values and an installation's, compared with main).
     `workFrom` with no Job policy (`sessions.deletePolicy: false` and no
     `dispatcher.jobPolicy`) fails the render.
   - `carman go --new NAME --in AGENT` refuses an AGENT that is neither
     attended nor standing, and says, where attended agents exist, that a
     standing one opens in its pod as before.
   - The checks in `scripts/test.sh` are textual (`internal/chartcheck`).
     `scripts/check-dispatcher-admission.sh CONTEXT` renders an entry with
     `workFrom` and tries the policy as server dry runs: the director's
     Job, a session volume as a device and the backup's read-only Job
     admitted; another agent's, no label, the whole home, `.claude`,
     `projects` read-write, `subPathExpr`, the claim under a second name,
     an init container, a device, another kind's Job (read-write, and
     read-only as an agent's account), the director's template as a Job
     that is not a session's, and the backup's read-write Job refused,
     each by the rule expected. It runs on the owner's machine and must pass
     before any deploy with `workFrom`. It passed at 038652f (w1 to w15;
     section 2).
   - `scripts/test.sh` renders an attended agent with a grant usable
     through the queue's agent. It refuses one whose grant only another
     attended agent's `writtenBy` names.
   - The records test makes a grant's task for the lead from an attended
     agent, and refuses one for itself or another attended agent.
1b. **A conversation's children** (section 5): counted while not
   ended. Check: the records test
   `TestR7AConversationCountsTheChildrenItHasNow`. At the limit a child
   is refused; once one ends, the next is made; a child handed to the
   owner that still runs is counted; the standing line says "children not
   yet finished" (an ordinary task's, "children ever made"); an ordinary
   task still counts every child.
2. **A trial.** `scripts/check-attended-director.sh CONTEXT`: a sandbox
   trial with a standing agent and an attended agent with `workFrom`.
   - **On the stand-in, no model:**
     - the conversation opened in `/home/agent/work`;
     - a file and a worktree made in either pod are usable in the other;
     - a child's pod mounts the tree;
     - a queue item added from the conversation;
     - a message each way with a standing session;
     - the pod ended after its grace and woken by a message;
     - the server dry runs of the policy are
       `check-dispatcher-admission.sh`'s (section 2), not the trial's: a
       sandbox cannot make a cluster-scoped policy, and `trial.sh` drops it.
   - **With `--model` (M1), run by the directing session, not the
     builder:** on the cheapest model the trial's meter allows, under
     `permissionMode: auto`, headless:
     - a child's builder round: a worktree on a slice branch, an edit,
       `go test` of one package, a commit, and a `kubectl --context
       sandbox` check;
     - then the conversation, woken by the child's end, merges the branch
       with `--no-ff` and runs the same test.

     It records any denial (`denials` on the session's record) and the
     meter's counts. ADR 0117's run made 9 requests for about 0.003 USD.
     A builder round reads a repository and runs tests, so expect about
     40 to 100 requests and under 1 USD at list price.

   As built (`scripts/check-attended-director.sh`, about 470 lines):
   - The stand-in part first removes the standing home's `work` and
     `.claude/projects`, so the conversation's first pod has the kubelet
     make them. It checks that the standing agent can write both (they
     came `root:10001`, mode `2777`), then restarts the standing pod,
     whose processes ran in the removed `~/work`.
   - The owner opens the conversation with `carman go --new main --in
     director --dir /home/agent/work`, types a turn, and leaves. The pod
     mounts the claim only as the two subpaths, and is gone a grace later.
   - A message from a standing session wakes it headless. In that turn it
     reads the standing pod's files and worktree, makes a worktree of its
     own, finds the transcripts read-only, adds a queue item for `w`,
     makes a child, and writes to that standing session.
   - The child's pod mounts the tree, and the child commits in the
     director's worktree. Its end wakes the conversation, which merges
     with `--no-ff`.
   - The standing pod uses the director's worktree and owns every file in
     the tree. The item runs as `w`'s task, added by the conversation's
     session, and the pod is gone again after the last turn.
   - `trial.sh` now names a claim a StatefulSet makes as
     `TEMPLATE-PREFIXSET-N`, so `workFrom` mounts the standing home in a
     trial.
   - The stand-in part first checks that the standing pod's start made
     both subpaths as its own user (`agent-session` makes
     `.claude/projects` beside `work`). The child's Job is checked for the
     same two mounts as the conversation's pod.
   - The model part is M1 as above: the owner's brief by message. Its
     verdict comes from the merge on main (both parents, `slice/m1`
     second, that commit the child's) and `go test` there, run by the
     check itself, and `slice/m1` must be the commit the child's result
     names. A wrong result fails. It is inconclusive (exit 3) only when it
     stopped short (no child, the child not done, or no merge) and the
     transcripts show acts auto mode's classifier could not judge, or the
     meter (since the brief) or the model's API answered with errors
     (`model.usage` errors, `session.cut`). It says which.
   - The first M1 run (2026-12-09) ended at the script's own error, a
     `grep` with nothing to match under `pipefail`, with no verdict. Since
     then:
     - a failure of the script says its line;
     - every part keeps the log, the tasks and the standing tree before
       the trial goes;
     - `model-dry` runs every line of the model part on the stand-in,
       scripted to do what the model is asked, and passes;
     - `model-dry-auto` does the same in auto, where the stand-in's
       classifier answers nothing, and ends inconclusive;
     - `--verdict` reads a kept result alone, and `scripts/test.sh` tries
       each pass, fail and inconclusive way.
   - **The second M1 run, measured** (2026-12-09, 09:03 to 09:09 UTC, at
     f37630b; harness 2.1.332, `claude-haiku-5-5`, auto, effort medium).
     It passed. Evidence: the kept log, tasks, transcripts and result.
     - **The classifier.** The conversation and the child made ten acts.
       Every one was accepted: nine by the classifier and one by its
       parts' results. Each decision carries a server classifier request
       id. No act made a request of its own: the turn with two acts made
       three requests, all the main loop's (by the transcript's request
       ids, and its tokens match the meter's exactly). So the verdicts
       came from the server, with the answers of the session's own model,
       as ADR 0117 found. The local classifier (`claude-sonnet-5`) was
       never asked, so the trial meter refused nothing for it. Which model
       the server judges with is visible to neither the harness nor the
       meter. Requests for `claude-sonnet-5` mean the harness is
       classifying locally, which it does only when an answer carries no
       verdict (the stand-in's carry none).
     - **The requests with no model** are the meter's side requests: the
       harness's calls to the API's host that are not for the model. There
       were 14: 8 at the start of the harness the owner was at (09:04:14
       to 09:04:33, 5 answered with an error) and 6 at the start of the
       headless harness a message woke (09:06:23 to 09:06:41, 3 with an
       error), each before that turn's first model request. The standing
       pod made 2 more. The meter does not record which address each was.
     - **The refused request to `claude-haiku-4-5-20251001`** was made by
       the attached harness when it opened at the terminal (09:04:33), 43
       seconds before the brief. It went to a model of the harness's own
       choosing, and the meter for trials passes only `claude-haiku-5-5`.
       Nothing in the transcript waited on it. Meter errors now count only
       from the brief on.
     - **Tokens and cost.** 14 model requests, all `claude-haiku-5-5`:
       | | requests | input | cache written (1h) | cache read | output | list price |
       |---|---|---|---|---|---|---|
       | the conversation's brief turn, with the harness's title of it | 3 | 1,177 | 6,278 | 74,646 | 476 | 0.0024 USD |
       | its turn making the child | 3 | 6 | 2,421 | 125,343 | 1,158 | 0.0023 USD |
       | the child's round | 5 | 10 | 10,034 | 94,855 | 1,568 | 0.0037 USD |
       | the merge turn | 3 | 6 | 1,588 | 131,174 | 820 | 0.0020 USD |
       | all | 14 | 1,199 | 20,321 | 426,018 | 4,022 | 0.0105 USD |

       Prices are from `internal/dispatch/limits/price.go`. The harness's
       own budget line for the child agrees (0.0037 USD). The meter
       recorded only the first two turns (6 requests, 0.0047 USD). It
       closes a tally two minutes after its pod's last request, and the
       trial went down 80 seconds after the child's last request and 22
       seconds after the merge turn's. The other two rows are from the
       transcripts. The check now sets the trial meter's
       `egress.model.idle` to 15s, waits for the records before keeping
       them, and writes the tokens into the result. The estimate of 40 to
       100 requests above was for a builder round of real size; this one
       added one function.
     - **What the pass shows.** Each of these happened on a real model,
       headless, in auto, with nobody at the conversation:
       - a message woke the conversation in the shared tree;
       - it made a child with a brief;
       - the child, in a pod with the tree, made a worktree, edited, ran
         the tests, committed and finished with the commit's name;
       - the child's end woke the conversation;
       - the conversation merged with `--no-ff` and ran the tests on
         main.

       The server's verdicts let all ten acts through, and the Job policy
       admitted the pods.
     - **What it does not show.**
       - The installation's classifier with its own models. The meter for
         trials passes only `claude-haiku-5-5`. The verdicts here were
         the server's on that model's answers. The run says nothing of
         verdicts on the installation's model, or of the local fallback
         on `claude-sonnet-5`, which nothing asked.
       - A builder round of real size: reading a large repository, long
         tests, several commits, compaction, several children, a budget
         that binds.
       - That auto stops anything. No act was steered or dangerous, so
         nothing was refused.
       - The child's `kubectl --context sandbox` check: the trial's pods
         have no `sandbox` context, and the child reported that it does
         not exist.
       - Anything beyond one run, on one model, at medium effort.

   About 400 lines.
3. **Owner-side.** The entry, the lists and the values above; the
   hand-over. Outside this repository.

About 700 lines, roughly 20M weighted tokens with reviews. The fallback
(section 4) adds about 500 lines, only if M1 fails.

## Later

- **A count over time of a conversation's children** (review round 2,
  R2-S2), beside ADR 0118's away budget, which the owner removed on the
  same question: how many children a conversation may make in a day,
  like `addsItems`, so that a make-and-fail loop is bounded over the
  conversation's life and not only at any one time.

## Considered

- **Standing workers, opened by message.** This is section 4, kept as the
  fallback. It needs a new path from a headless wake to an unbudgeted
  bypass session, which then needs its own count (review S2).
- **A clone in `/session/work` and messages only.** Workers' commits are
  not pushed, so the director could neither review nor merge them.
- **A node directory for the tree.** It means moving `~/work` and every
  worktree's recorded path.
- **`kubectl exec` into the standing pod.** It needs `pods/exec` for the
  agents' account: new access, to every pod.
- **Keeping the grant on both entries.** It doubles the daily count the
  owner set.

## Open points for the owner

None need new access or a credential. The values in "What children need"
are his to set at the deploy.
