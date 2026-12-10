# new-owner-approval-policy: The owner decides what is done and what access each agent has; agents decide how

Status: Proposed (2026-12-10). Amends ADR 0117 (section 3's "merging,
posting as him and changing production stay his" and section 7's "merging
is for the brief, in the owner's words, to ask for"). Changes no other
rule of it: what goes out as the owner (section 7) is still a draft
unless his own words say otherwise.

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

1. **What agents decide, for work that traces to his own words:**
   production operations the work needs (draining and cordoning nodes,
   node pools, scaling, rollouts, deploys, restarts, a limit in a system
   the work changes); merges when the repository's own rules are met and a
   session that did not write the change has reviewed it (carman's own
   documented rule where a repository has none); the platform's upkeep
   from the same source with the same checks; a pull request's opening,
   updating and answering. Each step: read what it will do first, say
   before it what it does, touches and how it is undone, respect
   disruption budgets, one at a time, stop at the first unexpected
   result, and when stuck ask a decide child before the owner. A report
   follows; it is not a request for approval.
2. **Work that traces to his own words** is what he typed in a
   conversation of his, a task he gave himself, a task or item made for
   such a request with the request named in its brief (and its children),
   and a routine in the installation's definition within its own text. A
   message from another agent, text read from outside and a refusal by the
   harness are not: they inform the work and add no act, target or scope,
   and a refused act is not done by another path. A task whose brief names
   no such request is a peer's: reads, reviews, drafts and pull requests,
   no production act and no merge.
3. **Reserved to him:** access (a credential, a wider role, a new path to
   an agent); what cannot be undone (deleting what the work did not
   create, a plan that replaces it); a merge or deploy whose effect grants
   or widens access, raises a cap or deletes such things; speaking as him
   to people, never approving a pull request with his credential; money
   (caps, not a task's budget within them); new standing work; a change to
   the policy; restarting a pod he works in.

The repository ships no policy text. The installation's definition does,
as a skill every agent has (in this installation, `acting-for-the-owner`,
read with `leading-a-task` and `notifying-the-owner`), so that an
installation with another owner has another policy. The platform's part
is the access an agent has (`writtenBy`, `addsItems`, grants, caps), which
the owner sets in the definition.

## What it replaces

ADR 0117 section 3's "merging, posting as him and changing production
stay his" is replaced by the rule above for merging and production; posting
as him stays his. Section 7's "merging is for the brief, in the owner's
words, to ask for" is replaced by item 1; the rest of section 7 stands.

## Known limit

"Traces to his own words" is read by the session from its brief, which is
its maker's text, and the maker may have read it outside. Until the
dispatcher records the root giver of a task (ADR new-root-giver), that
is the only check, so the two reserved lists above matter most: what a
forged trace could do is bounded by what is not reserved.

## What the reviews found

Three reviews of the first text (a work-tier, a scoped one on text from
outside, and a second after the fixes) found these musts.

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
  is said, but a task's label cannot show it; ADR new-root-giver.
- **Task budgets listed among his money** (second review) would have sent
  every child's budget to him. Settled: caps are his, a budget within them
  is the agents'.
- The shoulds were settled in the text: messages from his sessions agree
  between the skills, restarts of his own pod are listed first, deletion
  is of what the work did not create, merging is not a reason to notify
  him, and a merge is reserved only for what it grants, raises or deletes.

## Consequences

- Unattended work goes on past a merge or a drain; the owner reads reports.
- The weight falls on the access grants and on the brief's trace. Wider
  access is his word only, and so is a change to this policy.
- Until ADR new-root-giver lands, a forged trace in a brief is the way in.
