# new-an-installation-withholds-tools: An installation may withhold a tool of the harness from all its agents

Status: Proposed (2026-12-01). Adds to ADR 0061; changes nothing of it.

## Context

What an agent may do is said per agent: `tools: memory`, `tools: all`, or
a map that names all it may do (ADR 0061), and a standing pod's
`permissionMode`. Nothing says the opposite for the installation as a
whole: this tool, no agent here, whatever else each is given. An agent
with every tool, and every standing session, has whatever the harness
brings, and a new version of the harness can bring a tool nobody chose,
for example one that publishes what a session made to a service outside
the installation.

The ways the harness offers to take a tool away were tried with the
harness itself (Claude Code 2.1.326 and 2.1.330), on its tool `Artifact`:

- A deny rule of the tool's bare name in the user's settings
  (`permissions.deny`) removes the tool from the list the model is given.
  It did so in `bypassPermissions`, in `dontAsk` with the tool named in
  `--allowedTools`, and in a standing session's `auto`. A session told to
  call it all the same was answered by the harness: no such tool, disabled
  for this session and for its subagents.
- `--disallowedTools` on the command line does the same for one start, and
  would have to be put on every command line that starts a harness: the
  routine's, a message's, a resumed conversation's, a session opened by
  hand in a standing pod, a child a session starts. The settings are read
  by all of them.
- A variable of the harness that switches one feature off exists for some
  tools and not for others, and is a different one for each.

## Decision

**`agent.deniedTools`** in the installation's values is a list of tools'
names, empty unless the installation says. The chart hands it to every pod
that starts a harness (every agent's job and standing pod, the jobs made
from them for a message or a resumed conversation, the notice and usage
jobs, the dreamer) as `AGENT_DENIED_TOOLS`, and `agent_setup` writes a
deny rule for each name into the harness's settings in the home, before
anything starts a harness there.

- **Names only.** An entry is a tool's name (`[A-Za-z][A-Za-z0-9_-]*`,
  which takes an MCP tool's `mcp__SERVER__TOOL`); the chart refuses
  anything else at the render. A rule with a pattern in brackets is a
  different thing, a tool kept and partly refused, and patterns are where
  such rules fail; what an agent may do of a tool it keeps is its own
  entry's business (ADR 0061).
- **Ours are replaced, the user's stay.** The names written are recorded
  beside the settings (`~/.claude/agent-denied-tools`). At each start the
  rules of that record are taken out and the names of the day put in, so a
  name the installation drops is given back at the next start, and a deny
  rule a person set in a standing pod's home is never touched. A name the
  person had denied already is not recorded as ours.
- **For all, not per agent.** There is no agent's own list. What one agent
  lacks is said by its `tools:`; this value is for what nobody is to have.

## What it does not do

- It is the harness that refuses, by its settings in the agent's own home.
  An agent with every tool can write that file. A restricted agent cannot,
  and every start puts the rules back, but an agent set on having the tool
  is stopped by what is around it (the proxy, which holds the credentials
  and names the hosts), not by this.
- A session that is running when the definition changes keeps what it
  started with until its pod starts again, which a deploy that changes the
  value brings about.
- It does not check that a name is a tool the harness has. A name it does
  not know is a rule that matches nothing.

## Checks

`scripts/test.sh`: the chart tells every pod that starts a harness, tells
none where nothing is named, and refuses a rule in brackets and a value
that is no list; `agent_harness_settings` writes the rules, keeps the
user's, and takes its own away again.

By hand, with a real harness and the cheapest model: the three modes
above, on both versions, with settings the function wrote.
