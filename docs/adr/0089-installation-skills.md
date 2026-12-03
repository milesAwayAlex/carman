# 0089: An installation's definition carries skills, published by a deploy and given to agents' sessions, each to every agent or to the agents the values name

Status: Proposed (2026-12-03). The owner: "go for the skills".

## Context

An installation gives its agents commands of its own (`tools/`), and each
command has a rule that goes with it: who may use it, and what may be done
with it without asking the owner. Nothing told a session of either. On
2026-12-03 a session of the desk's concluded that it had no access to the
owner's Slack, because nothing told it of the command that gives it; and
the rule for posting in the owner's name was known only to sessions that
had read the long-term memory's entry on it.

The harness has a place for exactly this. A skill is a folder with a
`SKILL.md` (a name, a description, and instructions) and any files beside
it. Every session is shown each skill's name and description at its start,
and the instructions are loaded when the session uses the skill: so what
a session is to know of a command reaches it at the moment it is about to
do the thing, at the cost of a line in every session's listing. A skill
can say how to use a command of the installation's and how to use tools
that come from elsewhere (an MCP server's), alike.

What the harness does was read in its documentation and tried with the
harness itself (Claude Code 2.1.332, the cheapest model, 2026-12-03):

- It reads a user's skills from `~/.claude/skills/NAME/SKILL.md`, and a
  `NAME` there may be a link to a directory elsewhere. (A machine-wide
  place exists, beside the machine-wide settings; those settings are not
  read when the account's organisation sends its own, so it is not used
  here.) It watches that directory: a skill added or taken away shows in
  a running session.
- A headless run (`-p`) is shown the skills as an interactive one is, and
  loads one with the Skill tool: with no permission flags, under `dontAsk`
  with other tools allowed, and under `bypassPermissions`, with no rule for
  the skill itself.
- A run started with a list of tools (`--tools`, as a restricted job is)
  has no Skill tool unless the list names it, and can then load nothing.
  With `Skill` in the list it loads a skill under `dontAsk` with no rule.
- A skill whose front matter grants tools (`allowed-tools`) is refused
  under `dontAsk` unless a rule allows that skill: a skill cannot widen
  what a restricted job may do.
- A file beside `SKILL.md` is read with the Read tool, which under
  `dontAsk`, and in the default mode with nobody to ask, is refused
  outside the working directories unless a rule allows it; where the
  skill is reached through a link, both the link's path and the place it
  points to have to be allowed.
- An interactive session is given the listing with the first prompt
  typed into it. One whose first turn is a message through the dispatcher
  (a hook's wake of an idle session) has no listing in that turn: asked
  then for what a skill holds, one session went looking and found the
  skill, another said that it had none; after one typed prompt the same
  session, woken by a message, used the skill. A headless run started
  for a message has the listing from its start.
- The listing costs about a quarter of a token for each character of a
  skill's description, and some ten tokens more for each skill: 37 tokens
  for one skill with a description of 110 characters, 67 for two, in every
  request (cached after the first).

## Decision

**The definition has a `skills/` directory; each folder in it is a skill**,
in the harness's own format: `skills/NAME/SKILL.md` and any files beside
it, in folders of their own if it likes. `NAME` is small letters, digits
and dashes; the files are text. A file directly in `skills/`, a link, and
anything whose name begins with a dot are not the definition's; where the
definition is a git repository, neither is what its own rules ignore.

**A deploy publishes them as it publishes routines and commands** (ADR
0086): after a deploy the cluster's skills are the definition's as it is
on the machine that deploys, committed or not. One line for each skill
that is new, changed, kept for other agents than before, or taken away;
nothing when nothing differs; no pod restarted. `deploy.sh CONTEXT
definition publish` does it without deploying. What is refused, before
anything is changed: a folder with no `SKILL.md`, a name the cluster does
not take, a file that is not text, skills of more than 900 kB together,
and an entry in the values for a skill the definition does not have.
Where the installation has no `skills/` directory nothing is published or
taken away, as with routines and commands; to take the last skill away,
keep the directory.

**A skill is for every agent unless the values keep it for named ones**:

```yaml
skills:
  posting-as-the-owner:
    for: [desk, assistant]
```

The list is in the values, not in the skill's front matter: the front
matter is the harness's, and who an installation's agents are is the
values' business, as with a credential kept for named agents (ADR 0085).
The chart refuses an entry that names no agent of the installation (the
dreamer is `dreamer`), or that has another word than `for`.

**An agent a skill is not for does not have its files.** The cluster
holds the skills for every agent in one config map (`skills`) and, for
each agent a skill is kept for, that agent's in one of its own
(`skills-for-AGENT`); a file of a skill is a key, `NAME__PATH__TO__FILE`.
Every agent's pod (a standing pod, a job, a pod for a message or for a
resumed conversation, the dreamer's) mounts the first and its own, and no
other agent's.

**In the pod the skills are laid out for the harness outside the home and
linked into it.** At every start of a pod, and of a session in a standing
pod, the agent's set-up (`agent_skills`) writes each skill as a directory
under `/tmp/agent-skills` and makes `~/.claude/skills/NAME` a link to it.
The home's skills are the user's, kept and backed up: a name that is
taken there (a skill of the user's own) is left as it is, and said in the
pod's log, and the installation's skill of that name is not given in that
home. Only links that point into `/tmp/agent-skills` are ever changed or
removed, and one whose skill the definition has dropped, or no longer
gives this agent, is removed. Nothing of the installation's is written
into `~/.claude/skills` but those links, so nothing of it is in the
home's backup either.

**A restricted agent has them too.** What runs a restricted job (`cmem
routine`, ADR 0061) adds the Skill tool to its tools, and rules to read
the files under the two places a skill is, when its pod was given any
skill; it is told so with its other limits. A skill gives it no tool: its
commands stay what its entry names, and a skill that grants tools is
refused by the harness there. A session that is not restricted is allowed
the same reading in its settings.

**A running session sees a change at its harness's next start**, or
sooner: the pod's mounted files change within about a minute of the
deploy, and they are laid out again when a pod starts and when a session
is opened in a standing pod, at which the harness of every session in
that pod sees a skill added or taken away, since it watches the home's
skills. No deploy needs a restart for a skill. The one exception is the
deploy that first brings this to an installation: a standing pod gets the
two mounts when it is next restarted, as with any change to its pod.

**An agent may propose a skill** (ADR 0056): `definition apply` takes
new and changed files under `skills/` as it does routines and commands,
and names them among what to read closely, as what an agent is told. It
does not take a change to the definition's `.gitignore`: where those
rules list what the definition takes in, whoever keeps it adds a line for
`skills/` once, and the refusal says so.

Not chosen: the skills as a plugin given with a flag at each start (every
way an agent's harness is started would have to pass it, and its skills
would be named `plugin:NAME`); the machine-wide place (not read under an
organisation's own settings, by what is known of the settings beside it);
copying the skills into `~/.claude/skills` (the installation's files in
the user's directory and its backup, and no way to tell whose a skill
is); a `for:` in the front matter (see above); a skill's files as one
packed key (what the cluster holds could not be read or compared file by
file).

## Consequences

- Every skill for every agent costs each of its sessions a line of
  listing in every request: some forty tokens for a description of a
  hundred characters. Descriptions are written short, and for the moment
  a session is about to do the thing.
- A session opened in a standing pod and never typed into, whose first
  turn is a message, does not yet know of the skills (see Context): the
  harness's listing comes with a typed prompt. Sessions a person opens
  and works in, and every job, have it. If that gap matters, a line of
  the session's start that names the installation's skills would close
  it; not built here.
- A skill is instructions, not a guard: a session can act without loading
  it. A rule that must hold every time belongs in what refuses (a kept
  credential, a denied tool, a hook), with the skill saying why.
- The dreamer and other restricted agents are shown the skills for every
  agent, also those about commands they cannot run. A skill that should
  not reach them is kept for the agents it is for.
- A skill of the user's own in a standing agent's home, by the name of
  one of the installation's, wins there, silently but for a line in the
  pod's log.
- A file beside `SKILL.md` that is not text cannot be published.
- Checked in `scripts/test.sh`: the deploy's step against a stand-in for
  the cluster (new, changed, kept for others, a file taken away, what is
  refused, no directory, the last skill); the laying out in a pod against
  a home with a skill of the user's own (linked, changed, taken away,
  nothing of the user's touched); the chart's mounts and what it refuses;
  and, in `internal/cli`, a restricted routine's tools with and without
  skills. `scripts/check-skills.sh CONTEXT` tries it in a trial with a
  real harness and the cheapest model: a session in a standing pod at a
  typed prompt, a job with every tool, a restricted job, and a change and
  a drop with no restart.
- Not tried: a full deploy of an installation with this; the dreamer's
  own routines with skills in its pod; a skill with files that are not
  text; many skills against the listing's budget (one percent of the
  model's context, after which the harness drops descriptions).
