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
  is held to in brackets, the brackets within it paired, with no control
  character. The chart refuses anything else, a value that is not a map
  of `allow` and `deny`, and lists that are not lists. Whether the
  harness reads the rule as its author meant is the harness's; a rule
  that matches nothing does nothing.
- **No allow rule allows every use of a tool.** An allow rule names one
  MCP tool (`mcp__SERVER__TOOL`) or is held to a use of a tool in
  brackets, and what it is held to (after WebFetch's `domain:`) begins
  with a literal word: not a wildcard, a space or a colon, and not only
  wildcards and path signs. The chart refuses `Bash`, `Edit`,
  `mcp__SERVER__*`, `Bash(*)`, `Bash(**)`, `Bash( *)`, `Bash(:*)`,
  `Bash(* --version)`, `Read(**)`, `Edit(/**)`, `Read(~/**)` and
  `WebFetch(domain:*)` in `allow`, and says why. A deny rule may be as
  broad as it likes: it only takes away.
- **Not overridden by an entry's environment.** The variables the chart
  sets from what an agent may do (`AGENT_PERMISSIONS`,
  `AGENT_DENIED_TOOLS`, `AGENT_INTERACTIVE`, `AGENT_PERMISSION_MODE`,
  `CMEM_ROUTINE_TOOLS`, `CMEM_ROUTINE_PERMISSION_MODE` and the named
  tools' `CMEM_ROUTINE_RUN`, `CMEM_ROUTINE_COMMANDS`,
  `CMEM_ROUTINE_MEMORY`) are refused in an entry's `env` and in
  `agent.env`: rendered after the chart's own, one would take its place
  unchecked. `AGENT_PERMISSIONS` that `agent_setup` cannot read (which
  the chart, rendering it with `toJson`, does not make) keeps the deny
  rules of the last start and gives no allow rule.
- **Ours are replaced, the home's stay.** As for ADR 0084's names: what
  was put in is recorded beside the settings
  (`~/.claude/agent-permissions`), taken out at the next start and the
  rules of the day put in, so a rule the installation drops goes at the
  next start. A rule the home has already (the user's, or the image's) is
  not recorded as ours, and nothing of the home's is removed. Until the
  settings are written, the record holds the last start's rules as well
  as this one's, and the settings are replaced whole, so a start stopped
  part way leaves no rule of ours unrecorded.
- **The record is the home's.** It lives in the home, as the settings
  do, so on a standing agent (whose home persists; a job's does not):
  a rule the values put in and the user later sets by hand is taken out
  when the values drop it; and a record deleted (by the user, or a
  session) makes the installation's rules of that day the home's own,
  kept when the values drop them, until taken out by hand.
- **Deny wins, as the harness has it.** The chart does not reconcile a
  rule allowed and denied: the harness refuses it.
- **Nothing said, nothing changed.** With both lists empty, and no entry's
  own, the render is the same, byte for byte, as without this.

## What it does not do

- An allow rule is the owner's word that an act is fine for every agent
  given it, whatever text steered the agent there: the classifier no
  longer looks at it. A rule should be as narrow as the policy it stands
  for, and a deny rule can cut a form out of an allowed one. Flags come
  in any order, so a deny rule matches the flag wherever it is:
  `Bash(gh pr merge *--admin*)` beside `Bash(gh pr merge *)`, not
  `Bash(gh pr merge --admin *)`, which `gh pr merge 12 --admin` passes.
  Measured on harness 2.1.332 in `auto`, with the rules given as
  `--disallowedTools` and a stand-in `gh`: `Bash(gh pr merge --admin *)`
  refused `gh pr merge --admin 12` and let `gh pr merge 12 --admin` and
  `gh pr merge 12 --squash --admin` run; `Bash(gh pr merge *--admin*)`
  refused all three and `gh pr merge --admin`, and let
  `gh pr merge 12 --squash` run; `Bash(gh pr edit *--add-reviewer*)`
  refused `gh pr edit 12 --add-reviewer someone` and let
  `gh pr edit 12 --add-label x` run. What holds
  a merge to the repository's rules is the repository (its branch
  protection and merge rules), not the rule.
- `Bash(gh pr edit *)` also allows `--add-reviewer` and
  `--add-assignee`, which bring people in, and the owner's policy leaves
  that to the owner; the example denies both
  (`Bash(gh pr edit *--add-reviewer*)`, `Bash(gh pr edit *--add-assignee*)`).
  `gh pr comment` can @-mention people in its text, and `-R` (on any of
  these) names any repository the credential reaches: no rule of this
  shape can tell those apart. What holds an agent to its repositories is
  the credential the egress proxy puts on its requests (ADR 0031, ADR
  0085).
- It is the harness that honours the rules, from the settings in the
  agent's own home. An agent with every tool can write that file; every
  start puts the installation's rules back.
- A session that is running when the definition changes keeps what its
  harness read until it starts again: a standing pod at its pod's next
  start, a lifecycle session at its next wake, a job at its next run.
- How the harness's `auto` mode treats a given allow rule (it may set
  aside a broad one that would let anything run) was not measured for
  this decision: a session in an `auto` pod cannot start a harness with a
  home, settings or allow rules of its choosing (`child-harness` refuses
  them, rightly), so only the deny rules above were measured. Before the
  owner sets the values and restarts the standing agents, the check by
  hand below is to be run where that is allowed.

## Checks

`internal/chartcheck` (`TestR9_Permission*`, `TestR9_NoPermission*`,
`TestR9_EnvSetsNoneOfWhatAnAgentMayDo`): the rules reach every pod above,
allow and deny or deny only (restricted jobs, the dispatcher's too, a
restricted lifecycle agent and the dreamer as sessions among them); an
entry's own are added and reach no other agent; nothing is rendered where
nothing is said, for every values file here; rules not of the harness's
shape, allow rules that would allow every use of a tool, values of the
wrong kind, an allow rule on a restricted job's entry and an `env` that
sets what the chart sets from what an agent may do are refused.
`scripts/test.sh`: `agent_harness_settings` merges the rules beside the
home's, gives a restricted job the deny rules only and takes away allow
rules an earlier start gave it, drops a rule the installation dropped,
keeps the last start's deny rules when `AGENT_PERMISSIONS` cannot be read,
leaves no rule of ours unrecorded when stopped before the settings are
written, and leaves nothing of them when none is given.

By hand, with a real harness in `auto` and a stand-in `gh`: an act the
classifier refuses runs once an allow rule matches it, and a deny rule
refuses it again.
