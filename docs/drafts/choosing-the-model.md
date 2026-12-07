---
name: choosing-the-model
description: Which tier, and so which model and effort, does the work. Work is the default for all work; check, scoped and hard by kind. Use before starting a subagent, a child task or a queue item, before asking for a stronger model, when a task stalls, and before escalating a decision to the owner.
---

# Choosing the model

The installation names four tiers, each a model and an effort (ADR
new-agent-tiers). A tier's model can change; its name and what it is for
do not. In an agent's pod, `echo "$AGENT_TIERS"` shows what each is now.

| Tier | Now | For |
|---|---|---|
| check | Haiku, medium | Scripted probes, plumbing checks, yes-or-no lookups. Not reviews. |
| scoped | Sonnet, medium | Searches, reads, mechanical edits, monitors; a review of one surface against a stated promise. |
| work | Opus, high | All work, scheduled or not, unless its kind is one of the others: building, reviewing a slice, integrated reviews, routines, your own session. The default. |
| hard | Fable, high | A decision you could not make after gathering the data; a further independent review before a switch-on that is costly to get wrong. Never a long-lived session. |

The owner, 2026-12-07: "every work task (scheduled or not) gets
work-level model by default."

## Choosing

- Choose by the kind of work, from the table, not by how hard it looks.
  A guess at difficulty from a brief predicts size, not defects.
- A risky change (credentials, untrusted content reaching execution,
  limits and budgets, deletion rights, state across a restart or a
  hand-over) gets a broader review: scoped reviewers fanned out over its
  risk surfaces and one work review, independent of each other. It does
  not move the build to a higher tier.
- Work stays on your own session's model. Do not switch your session to
  another model with /model.
- Subagents: name the tier's model (haiku, sonnet, opus, fable). A
  subagent takes the harness's effort; say in its brief what it is for.
- A child task or a queue item: name the tier, `dispatcher task create
  ... --tier scoped`, `dispatcher priority add ... --tier work`. Its
  model and effort are the tier's, and its record says the tier asked
  and the tier that answered. Name a model directly only for a trial of
  a model.

## Escalating

- Go one tier up only on a verified failure: checks still failing after
  one retry on the same tier with the reason; a must-fix still there at
  the second review; you cannot finish, or the budget is spent short of
  the done criterion. Not because the work looks hard.
- The escalation is for that piece of work. The next task of the same
  kind starts on its tier again. A task changes tier only when its kind
  is judged differently, or when the tiers are rearranged, and you say so
  in your report. Move work down only where a check would catch its
  failure.
- A decision you cannot make even after gathering the data: before
  asking the owner, hand it to the hard tier with what you gathered and
  the options (`dispatcher task create 'DECIDE: ...' --decide --brief-file
  FILE`, or one Fable subagent with a narrow brief). It decides, or
  concludes that the owner must decide and says why; only then escalate,
  with its reasoning. The owner, 2026-12-07: "try a hard agent first, if
  it decides to escalate to human, escalate."
- The hard tier's weekly limit is use-or-lose: spend it on what the table
  gives it, not saved for later, and not on work the work tier does well.
- If the hard tier is refused (its limit is reached), do not wait for it:
  give the part to a second, independent attempt on the work tier, or
  carry on and say what is blocked.
- When you use the hard tier, say so in your report: what the part was
  and why the work tier could not do it.
