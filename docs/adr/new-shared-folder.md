# new-shared-folder: A folder each agent shares with the owner's machine

Status: Proposed (2026-12-06). Adds to ADR 0036 (the owner's attention)
and to the chart's `hostPaths`; changes no decision of theirs.

## Context

An agent that wants the owner to read or edit a document (a draft to
review, a report too long for a notice) has two ways today: a link to
something outside the installation (a pull request, a page of another
service), or the words of a message. Neither suits a document the owner is
to edit as a file and hand back: a pull request is for code, a message is
not edited, and a service outside means the document leaves the owner's
own machines.

Where the cluster runs on the owner's own machine, a folder of that machine
can be seen by the node, and so by a pod through a directory of the node
(`hostPaths`). The owner approved (2026-12-06) a back-and-forth through
such a folder: the agent writes the document there and tells the owner; the
owner edits it in place and tells the agent; the agent reads the owner's
version back and goes on, keeping the history in its own repository.

`hostPaths` alone does not give this. It mounts a node directory at the
same path in the pod, the same directory for every agent that names it;
it needs the directory to be there; and the node makes nothing for the
agent's user.

What was measured on the reference machine (a virtual machine on the
owner's laptop, the node being that machine, a folder of the laptop shared
into it over virtiofs, writable): the guest sees the laptop's folder at a
path of its own; whatever an agent writes is owned on the laptop by the
owner's user; in the guest, ownership is shown as the guest set it, but
not stably (attribute caching); the mount is not `noexec`; and a
directory the node makes for a `hostPath` of type `DirectoryOrCreate` is
made by the kubelet as root, mode 0755, which the agents' user (10001)
cannot write.

## Decision

**One folder per agent, in one node directory the installation names.**
`agent.share.nodePath` is the node directory (a folder of the owner's
machine as the node sees it), `agent.share.ownerPath` the same directory
as the owner sees it (`~/...` is fine; unset, the node path). With a node
path, every agent's pods have their own folder of it, `NAME`, at `/share`:
the standing pod, a job, a dispatched job, and whatever is started from
an agent's job template (the session runner's Jobs). An entry with
`share: false` has none; the platform's own templates (`notify`,
`agent-usage`) have none. Off while the node path is empty.

**The pod sees its own folder alone.** The volume is the node directory
(`hostPath`, `DirectoryOrCreate`), and the agent's container mounts it
with `subPath: NAME`; no container that runs the agent mounts the
directory itself. The node path is one path for every agent, so a policy that admits
node directories by path (the dispatcher's admission policy, ADR
new-session-lifecycle) has one more path to admit, and no path per agent.

**The folder is made as the agent.** An init container, `share-folder`,
in the agent's image, as the agent's user with no added capability, makes
`NAME` in the node directory where it is missing. It mounts the whole
directory to do so; it runs that one command and nothing of the agent's.
It goes on where it cannot (the node directory not writable by 10001);
the kubelet then makes the folder as root, and the agent is told at its
start that it cannot write there. So the node directory should be
writable by the agents' user: made by the machine's owner once.

**The pod is told where it is.** `AGENT_SHARE` (`/share`),
`AGENT_SHARE_OWNER_PATH` (`OWNERPATH/NAME`) and `AGENT_SHARE_WARN_MB`.
`agent-share`, a command of the image, prints how to give the owner a file
and read the edits back, with the owner's path, after what is wrong with
the folder; `agent-share check` says only what is wrong: the folder cannot
be written; it holds more than `agent.share.warnMB` (1024 MiB unless set);
it holds something that is not a plain file or folder (a link, a FIFO);
or it is on another file system than `agent.share.fsType` names (empty:
not checked). The check runs at each pod's
start (`agent_setup`) and before each `notify-owner`, and holds nothing
back. A job with every tool has the guide after its routine, beside
`attention.md`; `notify-owner --help` ends with where a document for the
owner goes, so a standing session that reads it before a notice (the
installation's skill tells it to) learns it there.

**The back-and-forth.** The agent keeps the document in its own repository
and commits it; copies it into `/share`; names it in the notice as the
owner sees it, `OWNERPATH/NAME`, and whether the owner is to read or edit;
when the owner says they are done, reads their version from `/share`,
diffs it against the committed copy, commits it as their edit and goes on.
A new version is a new name, so that nothing is written over a file the
owner may be editing.

**Not run from.** Nothing in `/share` is run, sourced, installed or taken
as a tool's configuration. A `hostPath` volume carries no mount options:
`noexec` can only come from the node, a bind mount of the shared folder
with `noexec` that the node path points at, which a bind mount into the
pod keeps. The reference machine's mount is not `noexec`, so there the
rule rests with the agent's instructions; `agent-share` says which holds.

**Tolerant, not refused.** The volume is `DirectoryOrCreate`, so a node
path that is not the owner's folder when a pod starts (the node's
kubelet up before the share is mounted, or the share gone) is made on the
node's own disk, and that pod keeps it until it starts again. A pod that
will not start for want of a shared folder is worse than one that starts
and says so: with `agent.share.fsType` (`virtiofs` for a virtual
machine's shared folder) the check says the folder is not the owner's,
and the agent is not to tell the owner of a file there.

**Size.** A node directory has no size the cluster can cap. The warning
above is what there is; the owner's machine's disk is the limit.

## Risk

**Pods can write into one folder on the owner's machine.** Every agent
with a share writes into a folder of the laptop, owned there by the
owner's user. What an agent puts there, the owner's machine has: a file
named to look like something else, a large file, or many. What runs on
the owner's machine and reads that folder (an editor's plugins, a
previewer, an indexer, a sync client if the folder is synced) reads what
an agent wrote.

**Links.** A symbolic link an agent makes in its folder is made on the
owner's machine (virtiofs), and resolved there, to whatever it names on
that machine: `draft.md` can name a file of the owner's own. A previewer
or indexer follows it; an editor that saves by writing a new file and
renaming it over the old replaces the link with a plain file holding the
target's content as edited, which the agent then reads back as the
owner's edit. In the pod a link resolves in the pod, so nothing escapes
there; the risk is on the owner's machine. A FIFO there hangs whatever
reads it. `agent-share check` names anything in the folder that is not a
plain file or folder, which catches an accident and not a hostile agent;
the owner opens only plain files there, and checks one that names a
document of theirs before editing it. In the other direction, anything on the owner's machine
that can write the folder can put words before an agent, which the agent
may take for the owner's; the agent is told to read a file there as the
owner's edit only when the owner said so.

What limits it: one folder, not the machine (the node directory is a
subfolder of the share, and each pod sees only its own subfolder; the
shared folder above the node directory, if wider, is not mounted by the
chart); no agent sees another's folder (except an agent whose own
`hostPaths` name a directory above the node path, which the installation
chooses); the agents' user only, with no added capability; off unless
the installation names a node path; for a cluster on the owner's own
machine only, never a shared one. The owner should keep the folder out of
anything that syncs it elsewhere or runs what is in it, and not open an
agent's file there with a program that runs its content.

## Consequences

- The installation that turns it on names the node path and the owner's
  path in its values; the machine's owner makes the node directory once,
  writable by uid 10001, and may give the node a `noexec` bind mount of it;
  the values name its file system (`agent.share.fsType`).
- The dispatcher's admission policy (on its own branch, not yet merged)
  admits node directories by path: it has to admit `agent.share.nodePath`
  beside the `hostPaths`, for jobs and for session Jobs, where a share is
  on, trimmed of a trailing `/` as `agent.shareNodePath` trims it; its
  check that the policy keeps step with the templates should render with
  a share on.
- Whether the guest sees the owner's edits at once, given the guest's
  attribute caching, is for the machine to show: an edit on the laptop,
  saved in place and saved by renaming a new file over the old, read in a
  pod.
- Not done: a folder for the dreamer (it has no documents for the owner),
  and a share on a cluster that is not on the owner's machine.
