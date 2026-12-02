# new-a-deploy-publishes-the-definitions-routines-and-commands: A deploy publishes the definition's routines and commands

Status: Proposed (2026-12-02).

## Context

An installation's own routines and its own commands for agents are files
of its definition (`routines/NAME.md`, `tools/NAME`), held in the cluster
in two config maps that agents' pods mount. A deploy applied the values
and did not touch those config maps: each file went there by a command of
its own (`deploy.sh CONTEXT routine FILE`, `tool FILE`), and nothing said
when the cluster's copy was not the definition's. Twice that cost a run:
a routine committed in the definition and named in an agent's entry was
never published, and its first scheduled run ended in five seconds with
"no routine named"; a changed notice command was deployed, and the first
notice went out by the old one.

## Decision

**After a deploy, the cluster's routines and commands are the
definition's.** A full deploy puts each routine and command of the
definition that the cluster lacks, or has otherwise, into its config map,
and takes away each one the cluster has that the definition does not. It
prints one line for each file changed and nothing when none differs. It
does so before the chart is applied, so that no job of that deploy starts
without what it is to run.

**"The definition's" is what is on the machine that deploys, now**: the
files of the installation's `routines/` (those ending `.md`) and `tools/`
directories, committed or not. That is the rule the values already
follow, and the deploy already says when the definition has changes that
are not committed; a file published that is not committed says so in its
line. Where the definition is a git repository, a file its own rules
ignore is not the definition's and is not published; nor is a link, or a
file in a directory below.

**What the definition no longer has is taken away**, not reported: a
command taken out of the definition should not stay on every agent's
PATH because nobody ran a second command. A routine of the agent image's
own (`routines/` of the platform's checkout) is not in the config map and
is not touched; a routine of the definition's that has the name of one of
the image's stands in front of it, and when the definition drops it the
image's is run again, which the line says.

**Where the installation has no such directory, nothing is published and
nothing is taken away** from that config map: a deploy from a checkout
that does not hold the definition must not empty the cluster. It says so,
when the cluster holds any.

**A routine nobody has stops the deploy before anything is changed.** The
chart says which routines the values name (each agent's, and the
dreamer's); each has to be the definition's or the agent image's. A
deploy that finds one that is neither stops before it builds or applies
anything, naming it. A file whose name a config map cannot hold stops it
the same way.

`deploy.sh CONTEXT definition publish` does the same without deploying;
the commands for one file stay. No pod is restarted.

Not chosen: publishing only what is committed (the values are not held to
that, and one deploy would then follow two rules); reporting a file the
definition no longer has and leaving it (it leaves a removed command in
use); a restart of pods to bring the files at once (a running session's
loss for a minute's gain).

## Consequences

- Everything in the definition's `tools/` is on every agent's PATH after
  the next deploy. A script kept there for the owner's own machine is
  published too: such a file belongs in another directory.
- A routine or command put in the cluster by hand from outside the
  definition's directories is taken away by the next deploy from a
  machine whose installation has that directory. Each is named as it
  goes.
- A running pod sees a change when the cluster next brings its mounted
  files up to date: 86 seconds in a trial; a pod started after the deploy
  has the new files from its start. A standing agent's session may run an
  old command once more within that time.
- A file that is not text (not UTF-8) is held by the cluster another way
  and would be published again at every deploy; none is expected among
  routines and commands.
- Checked in `scripts/test.sh` with the deploy script itself against a
  stand-in for the cluster (new, changed, taken away, nothing to do, a
  routine nobody has, a repository's ignored and uncommitted files, no
  directory, the one-file commands), and tried in a trial installation
  with a stand-in definition (`TRIAL_DEFINITION`, whose `up` now
  publishes too): published at `up`, a change and a removal each said in
  a line and seen in a running pod and in a new one, a second run silent.
- Not tried: a full deploy of an installation with this (a trial applies
  the chart its own way), so the step's place in the deploy, before the
  chart, is by reading.
