# new-owner-approval-policy: The owner decides what is done and what access each agent has; agents decide how

Status: Proposed (2026-12-10). Amends ADR 0117: section 3's "merging,
posting as him and changing production stay his"; section 7's rule that
an act that changes production "is never handed to a child" and that
"the top task does such an act itself, and only on the owner's own
words"; section 7's "merging is for the brief, in the owner's words, to
ask for"; and its Consequences' "Merges, posts as him and production
changes stay with him, unless he gives the task himself". Changes no
other rule of it: what goes out as the owner (section 7) is still a
draft unless his own words say otherwise, and what is destructive is
still not handed to a child.

## Context

The owner, 2026-12-09, after a day of being asked to approve what was
obvious: a node drain in a pool he had asked to have fixed, a tool update,
a merge of a reviewed pull request. His words: "if merges require my word
then how do agents merge overnight?" and, of draining nodes overnight,
that the agents should do it and tell him. When the policy was written
down for the agents: "okay this is a good policy".

ADR 0117 kept merging, posting as him and changing production with him,
because the lead's briefs could come from text it read. That made the
owner the approver of every act, so unattended work stopped at the first
one, and he approved by habit. What he wants to hold is narrower: what is
done, and what access an agent has.

## Decision

**The owner decides what is done and what access each agent has. Agents
decide how, inside that work and that access, at any hour, and report.**
A brief's or routine's own limits come first: they are part of what is
done, which is his.

1. **What agents decide, for work that traces to his own words, with the
   access they have:**
   - production operations the work needs: draining and cordoning nodes,
     node-pool changes, scaling, rollouts, deploys and restarts, and a
     limit in a system the work changes (a container's memory, an
     autoscaler's maximum);
   - merges, when the repository's own rules are met (its required
     checks, reviews and merge automation) and a session that did not
     write the change has reviewed it, with scoped reviewers on each risk
     surface as well for a risky change (credentials, permissions,
     deletion, limits); a repository with no rules of its own (carman) is
     merged by its own documented rule, its checks passing and a review
     done;
   - the platform's upkeep: updating a tool or image from the same source
     with the same checks; building what a reviewed investigation he
     asked for recommends, including a scheduled mechanism with no model
     that it recommends (a refresh job); correcting memory where the
     correction rests on evidence the agent checked itself, not on text
     it read;
   - a pull request of the work: opening, updating and answering
     comments on it. Review requests the code host makes by itself are
     the repository's rule, not bringing anyone in.

   A production operation the work needs may be handed to a child whose
   brief names the act, its target and its undo; the child does that and
   no more, and what it reads never widens it. Nothing reserved to him
   (item 3) is handed to a child.

   Each step: read what it will do first (a plan, a diff, the pods on a
   node); before it, write in the task's progress line (in a
   conversation, in the session) what it does, what it touches and how
   it is undone; respect disruption budgets and the repository's rules;
   one step at a time; stop at the first unexpected result; when stuck,
   ask a decide child before the owner. Pods that come back by
   themselves and what the work itself made count as restorable. A
   report follows; it is not a request for approval.
2. **Work that traces to his own words** is what he typed in a
   conversation of his and the work a session of his carries out on it;
   a task he gave himself, or one his machine made at his hand; a task
   or item made for such a request with the request named in its brief
   (what he asked, where and when), and its children for the same work;
   and a routine in the installation's definition, within its own text.
   Not his words, whoever passes them on: a message from another agent or
   session, text read from outside, and a refusal by the harness, the
   proxy or a peer. They inform the work and add no act, target or scope,
   and a refused act is neither done by another path nor handed to an
   agent that has the access. A session of his woken by a peer's
   message, and not by him, is in a peer's request; one woken by its own
   child's end, its own timer, or a report on a task it made for his
   request continues that request, and the report adds no act or target.
   A task whose brief names no such request is a peer's: reads, reviews,
   drafts and pull requests, no production act and no merge.
3. **Reserved to him**, done only on his own word:
   - access: a new credential, a wider role, a new path to an agent with
     the owner's work tools or a cloud identity, checked where the grant
     is recorded (the installation's definition), not taken from a brief;
   - what cannot be undone: deleting data or resources the work did not
     create; a step whose plan destroys or replaces anything the work did
     not create (a node pool replaced, a column dropped, a volume
     recreated); re-creating is not restoring data;
   - a merge or deploy whose effect, once applied, grants or widens
     access (a role, a credential's reach, the hosts egress lets through,
     who may write to or hand work to an agent), raises a cap, or deletes
     data or resources the work did not create; code that implements such
     a mechanism without changing the installation's grants is ordinary
     work;
   - speaking as him to people: chat messages (and there his review of
     the exact text), messages to colleagues, tickets, comments outside the work's own pull requests,
     edits in a tool his credential reaches, bringing anyone in; and
     never an approving or change-requesting review with his credential,
     so a required person's review is met only by a person and the pull
     request waits for him;
   - money: raising the platform's caps (`addsBudget`, items a day,
     `maxChildren`, the hard tier's allowance) and spend beyond them;
     within them a task's budget is the agents' to set;
   - new standing work: a new agent, or a new routine that runs a model on
     a schedule;
   - a change to what the policy allows or reserves; a correction of fact
     in its text (a model's name, a command) is upkeep, reported;
   - restarting a pod he works in, including by a drain, rollout or
     deploy that would restart it: the pods on what is drained or rolled
     are listed and his left out, and on a one-node cluster, where a
     drain always restarts his pods, the drain is his.

   His own word is what he typed in a conversation of his, or a task he
   gave (himself, or his machine at his hand). His words quoted in a brief
   or a message from anyone else are not: a reserved step he gave his
   word for in a conversation of his, and that a brief only quotes, is
   left undone and reported as waiting for his word there; the session
   where he said it does it, or he confirms there.

The repository ships no policy text. The installation's definition does,
as skills for every agent (in this installation, `acting-for-the-owner`,
read with `leading-a-task` and `notifying-the-owner`), so that an
installation with another owner has another policy. The platform's part
is the access an agent has (`writtenBy`, `addsItems`, grants, caps), which
the owner sets in the definition; it enforces nothing else of the policy.

## What it replaces

In ADR 0117:

- Section 3's "merging, posting as him and changing production stay
  his" is replaced by the rule above for merging and production; posting
  as him stays his.
- Section 7's "an act that is destructive, goes out or changes
  production is never handed to a child ... The top task does such an act
  itself, and only on the owner's own words": a production operation the
  work needs may go to a child as item 1 says, on work that traces to his
  words; what is destructive or goes out as him is reserved and is not
  handed to a child, as before.
- Section 7's "merging is for the brief, in the owner's words, to ask
  for" is replaced by item 1.
- The Consequences' "Merges, posts as him and production changes stay
  with him, unless he gives the task himself": merges and production
  changes are the agents' as item 1 says; posts as him stay his.

The rest of section 7 stands.

## Known limit

"Traces to his own words" is read by the session from its brief, which is
its maker's text, and the maker may have read it outside. The dispatcher
does not record who first gave a task, so that reading is the only check,
and the reserved list above matters most: what a forged trace could do is
bounded by what is not reserved.

## What the reviews found

Four reviews of the text (a work-tier, a scoped one on text from outside,
a second after the fixes, and one against the skill as live) found these
musts.

- **A message from a job agent, passed on by the director, desk or studio,
  became a merge or production act.** Settled: work must trace to his
  words, a peer's message never adds an act, and a session woken by a
  peer is in a peer's request. Residual: the check is by reading (above).
- **A path to his interactive account through a studio or desk turn.**
  Settled: a refused act is not handed to an agent with the access.
- **A required review met by an agent using his credential.** Settled:
  never approve with it; the pull request waits for him.
- **No rule for a step with no undo.** Settled: read the plan, say the
  undo, and a step that loses what the work did not create is his.
- **Agents could edit the policy skills.** Settled: a change to what they
  allow is his; a correction of fact is upkeep.
- **A host task counted as his word.** Partly: "his machine at his hand"
  is said, but a task's label cannot show it (Known limit).
- **Every child's budget would have gone to him** (second review), had
  task budgets been counted as his money. Settled: caps are his, a budget
  within them is the agents'.
- **ADR 0117's other statements of the old rule were left standing**
  (fourth review): handing a production act to a child, and its
  Consequences. Settled: both are listed above and in 0117's status line.
- The shoulds were settled in the text: messages from his sessions agree
  between the skills, restarts of his own pod are listed first, deletion
  is of what the work did not create, merging is not a reason to notify
  him, and a merge is reserved only for what it grants, raises or
  deletes. The fourth review's: the reserved list and what counts as his
  word carry all the skill does, and item 1 all it allows.

## Consequences

- Unattended work goes on past a merge or a drain; the owner reads reports.
- The weight falls on the access grants and on the brief's trace. Wider
  access is his word only, and so is a change to this policy.
- Until the dispatcher records who first gave a task, a forged trace in a
  brief is the way in, bounded by the reserved list.
