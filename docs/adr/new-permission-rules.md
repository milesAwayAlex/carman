# new-permission-rules: An installation gives its agents' harnesses permission rules

Status: Proposed (2026-12-10). Adds to ADR 0084 and ADR 0117; changes
nothing of ADR 0061.

## Context

A job with every tool may run its harness in `auto` (ADR 0117), and a
standing pod's sessions run in the mode its entry names, `auto` unless
said. In `auto` the harness's classifier judges each act the session's
rules do not already allow, and refuses what it takes to be outside what
the person asked. Some acts an installation's owner lets their agents do
as a matter of course are refused there: on a pull request, adding a label,
a comment, editing its description, marking it ready, merging it by the
repository's own rules. The owner's policy allows them; the classifier,
which does not know the policy, may not.

The harness has a place for that: permission rules in its settings
(`permissions.allow`, `permissions.deny`), whole rules of its own shape, a
tool's name alone or with what it is held to in brackets (`Bash(gh pr edit
*)`). An act an allow rule matches is, by the harness's own account,
done without asking anyone, the classifier included; a deny rule refuses in every mode and wins over
any allow. The image already writes allow rules of its own into every
home's settings (parts of `cmem` and `dispatcher`), and ADR 0084 writes
deny rules for the tools an installation withholds, by name only. Nothing
let an installation say a rule of its own.

## Decision

**`agent.permissions: {allow: [], deny: []}`** in the values: lists of the
harness's rules, for every agent. An agent's entry may say the same
(`permissions: {allow: [...], deny: [...]}`), added to the installation's.
Both are empty unless said.

- **Into every pod that starts a harness.** The chart gives the rules as
  `AGENT_PERMISSIONS`, JSON of the two lists, to every pod it makes for an
  agent: a standing pod, a job and the jobs made from it for a message or
  a resumed conversation, a lifecycle agent's sessions, an attended
  agent's, the dreamer and the platform's own templates. `agent_setup`
  merges them into the harness's settings in the home at each start,
  before anything starts a harness there.
- **Allow never for a restricted routine.** A job whose tools are `memory`
  or named, the dreamer and the platform's own templates are held to what
  their tools name (ADR 0061); an allow rule in the home would widen that,
  as the image's own did before ADR 0061. They are given the deny rules
  only, by the chart and again by `agent_setup`, which gives a restricted
  job no allow rule of the installation's whatever its environment says,
  and takes away one an earlier start put there. An allow rule on a
  restricted job's own entry is refused at the render: it would say
  something that is not done.
- **The harness's shape, checked.** A rule is a tool's name
  (`[A-Za-z][A-Za-z0-9_-]*`, which takes an MCP tool's
  `mcp__SERVER__TOOL`, or `mcp__SERVER__*`), alone or followed by what it
  is held to in brackets, with no control character. The chart refuses
  anything else, a value that is not a map of `allow` and `deny`, and
  lists that are not lists. Whether the harness reads the rule as its
  author meant is the harness's; a rule that matches nothing does
  nothing.
- **Ours are replaced, the home's stay.** As for ADR 0084's names: what
  was put in is recorded beside the settings
  (`~/.claude/agent-permissions`), taken out at the next start and the
  rules of the day put in, so a rule the installation drops goes at the
  next start. A rule the home has already (the user's, or the image's) is
  not recorded as ours, and nothing of the home's is removed.
- **Deny wins, as the harness has it.** The chart does not reconcile a
  rule allowed and denied: the harness refuses it.
- **Nothing said, nothing changed.** With both lists empty, and no entry's
  own, the render is the same, byte for byte, as without this.

## What it does not do

- An allow rule is the owner's word that an act is fine for every agent
  given it, whatever text steered the agent there: the classifier no
  longer looks at it. A rule should be as narrow as the policy it stands
  for, and a deny rule can cut a form out of an allowed one
  (`Bash(gh pr merge --admin *)` beside `Bash(gh pr merge *)`). What holds
  a merge to the repository's rules is the repository (its branch
  protection and merge rules), not the rule.
- It is the harness that honours the rules, from the settings in the
  agent's own home. An agent with every tool can write that file; every
  start puts the installation's rules back.
- A session that is running when the definition changes keeps what its
  harness read until it starts again: a standing pod at its pod's next
  start, a lifecycle session at its next wake, a job at its next run.
- How the harness's `auto` mode treats a given allow rule (it may set
  aside a broad one that would let anything run) was not measured for
  this decision: a session in an `auto` pod cannot start a harness with a
  home of its choosing (`child-harness` refuses it, rightly).

## Checks

`internal/chartcheck` (`TestR9_Permission*`, `TestR9_NoPermission*`): the
rules reach every pod above, allow and deny or deny only; an entry's own
are added and reach no other agent; nothing is rendered where nothing is
said, for every values file here; rules not of the harness's shape, values
of the wrong kind and an allow rule on a restricted job's entry are
refused. `scripts/test.sh`: `agent_harness_settings` merges the rules
beside the home's, gives a restricted job the deny rules only and takes
away allow rules an earlier start gave it, drops a rule the installation
dropped, and leaves nothing of them when none is given.

By hand, with a real harness in `auto` and a stand-in `gh`: an act the
classifier refuses runs once an allow rule matches it, and a deny rule
refuses it again.
