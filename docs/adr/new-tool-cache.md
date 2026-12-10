# new-tool-cache: A job keeps release-downloaded tools current on a volume agents mount read-only

Status: Proposed (2026-12-09). The owner decided it is built. Adds to ADR
0059 (scheduled jobs the dispatcher starts), ADR 0099 (the dispatcher's
Job policy) and ADR 0041 (a job of the installation's own that keeps
something current).

## Context

An installation can bake a command-line tool into its agent image: a
binary released on a code host, downloaded on the owner's machine, checked
against the release's checksum file and copied into the base image. Some
such tools release several times a day, their server refuses clients below
a minimum version, and they cannot update themselves. A baked binary falls
behind within days. In one installation the binary baked on 2026-11-21 was
0.37.0, the tool's release on 2026-12-09 was 0.71.6, and a command agents
were asked to use arrived in 0.38.0. Rebuilding the image for each release
means a build on the owner's machine and a restart of every standing
agent.

What the image's copy gave, and a replacement must not weaken:

- the binary comes from the tool's own release on the code host, fetched
  with the owner's token;
- it is checked against the checksum file of the same release;
- nothing in an agent's pod can change what other agents run.

## Decision

1. **Values.** `toolCache.tools` lists tools. Each names the command
   (`name`), the code host's repository (`repository`, OWNER/NAME), the
   release tag with `{version}` in it (`tag`), the binary's asset for each
   architecture (`assets`), the release's checksum file (`checksums`,
   sha256sum's format), the smoke test (`smoke`, the arguments the new
   binary is run with), and optionally `minAge` (a release younger than
   this is not taken yet), `pin` (a version to hold), `skip` (versions
   never taken) and `keep` (versions kept, 5 unless said). The chart
   refuses what the job would: a word it does not know, a name that is no
   command's or is one of the platform's own commands (`cmem`,
   `dispatcher`, `sh`, `claude`, `agent-...`: a wrapper first on PATH
   would put a downloaded binary in their place), a repository with a `.`
   or `..` part, and a pin or skip that is not a version (or that YAML
   reads as a number). `toolCache.stageMiB` (2048) is the room a run's
   downloads have together. With no tool listed nothing is rendered: the
   render is byte for byte what it was.

2. **The job.** A CronJob `tool-cache`, hourly by default, started by the
   dispatcher where it is on (its CronJob a suspended template, ADR 0059)
   and by its own schedule otherwise. It uses no model. A run is three
   containers in one pod, one after another:
   - `fetch` mounts the volume read-only, asks the code host's releases
     API through the egress proxy which version each tool should be at,
     downloads the binary and the checksum file of that release to an
     emptyDir, and checks the one against the other. It writes a plan.
     The fetch of all tools has half the job's deadline, shared among
     them (at most five minutes each), so that a stalled answer holds up
     only that tool and leaves the smoke tests and the placing their
     time; the downloads of a run together stay within `stageMiB`
     (the emptyDir's size, past which the pod would be evicted), and a
     tool that would pass it is not taken that run.
   - `smoke` runs each downloaded binary with its smoke test, in a
     process group of its own that is ended when the test ends or its
     minute is up. It is the subreaper of what it runs, so that a process
     that leaves the group (`setsid`) is still handed to it, and is not
     dumpable, so that a binary under test (the same user) cannot attach
     to it and add to what passed; after
     each test it ends every process left under it (and, as the
     container's first process, every other one in the container). It
     mounts the staging directory read-only and no volume, and can write
     only its scratch directory and the results; these are emptied and
     written anew after the last test and everything it started has
     ended, so that one binary cannot mark another as passed. It is not
     given the proxy's address, but shares the pod's network (containers
     of a pod cannot be parted), so a binary that looks for the proxy
     finds it and is given what the proxy gives any agent's pod for the
     code host. That is no more than the same binary has in every agent's
     pod once placed; the meter refuses the job's pod the model, as it
     is no agent's.
   - `place` is the only container that mounts the volume to write, and
     runs only this project's code. It copies what passed to
     `TOOL/.incoming-*`, checks its sha256 against what `fetch` checked,
     renames the directory to `TOOL/VERSION` (the binary `TOOL/VERSION/TOOL`,
     mode 0555, with `release.json` saying where it came from), then
     points `TOOL/current` at it by renaming a new link over the old one.
     It makes room for a version that passed, just before it places it
     (the newest `keep` less one stay),
     and keeps the newest `keep` versions, and current and the pin
     whatever their age. It moves current to a lower version only for a
     pin or away from a skipped version or one from another source,
     checked again under its lock,
     so that a plan made before another run moved current does not take
     it back. A version on the volume whose `release.json` names another
     repository, tag or asset than the values now do (a fork changed for
     the upstream, a `-musl` asset for the plain one) is fetched again,
     and the new directory takes the old one's place by an exchange
     (`renameat2`), so that a current naming it never dangles.

   The version is the pin when there is one; otherwise the highest
   version among the releases that match the tag, are not drafts or
   pre-releases or skipped, are older than `minAge` and already have both
   the asset and the checksum file (a release's assets are uploaded after
   it is published). Releases are read a hundred at a time, up to ten
   pages, until a page has one that may be taken. It is never lower than
   current without a pin, unless current is skipped or came from another
   repository, tag or asset than the values now name: then it goes to the
   new source's newest, and where that source has none the tool fails and
   says so. A pin that is on the
   volume, from where the values say, needs nothing of the code host. A tool that fails at any step is said in the
   log and keeps its current; the other tools go on; the run fails. Each
   run says, a line per tool, what it did (`scripts/deploy.sh CONTEXT
   tools log`).

3. **Trust.** The binary and the checksum file come from the same release,
   through the API's asset addresses on the API's own host and under the
   tool's own repository's assets (`API/repos/OWNER/NAME/releases/assets/`,
   the repository without case, nothing that climbs out of it), so that a
   listing cannot point both at another repository's; the host's
   redirect to its storage is followed, never from https to http. They
   are fetched with the credential the egress
   proxy already holds for that host (`egress.credentials`). The job holds
   no credential, no token of its account, and no token for the dispatcher
   or memory. That is the same trust as the owner's download with the same
   token. As today, the checksum file protects against a damaged or
   partial download and an asset that does not match its release. It does
   not protect against someone who can publish releases of the tool, who
   could replace both.

4. **Agents.** Every agent's pod (a job, a lifecycle agent's template and
   so every session Job made from it, a standing pod) mounts the claim
   read-only, the claim (`persistentVolumeClaim.readOnly`) and the mount,
   at `toolCache.mountPath` (`/opt/agent-tools`), and is told the tools'
   names (`AGENT_TOOLS`). An entry with `toolCache: false`, the platform's
   own templates (notify, the usage reading) and the dreamer have none of
   it. The agent image carries one wrapper, `/usr/local/lib/agent-tool`;
   `agent-env` links each listed name to it in `/tmp/agent-tools`, on
   PATH before the image's binaries. The wrapper runs
   `TOOL/current/TOOL` when it is executable, else the next command of
   that name on PATH: the binary baked in the image. No tool's name is in
   the image.

5. **The Job policy.** Where tools are listed (and the dispatcher is on)
   the dispatcher's Job policy (ADR 0099) is rendered whatever
   `dispatcher.jobPolicy` says, as it is with a lifecycle agent and
   `sessions.deletePolicy`: what agents run rests on it. It admits the
   claim in a session's Job and in a template's, and the account
   `tool-cache` for a template's Job only. Two rules are added: every Job
   but one as `tool-cache` mounts the claim read-only, the claim and
   every mount, and takes it as no device; and a Job as `tool-cache` is
   exactly what its template makes. The template's pod is one value
   (`toolCache.pod`), which `tool-cache.yaml` renders and the policy
   compares with: the containers by name and order (`fetch`, `smoke`,
   then `place`), each with its command, from the job's image, its
   variables (`TOOL_CACHE`, which names the repositories, the host, the
   architecture and the room, and the proxy's) and its mounts with their
   read-only; the volumes by name and kind, the configuration by its
   ConfigMap's name. Nothing more: no argument, no variable from
   elsewhere, no lifecycle hook, probe or sidecar (which would run beside
   `place` with the volume writable), no token of its account, and no
   process namespace shared between the steps (through which a binary
   under test could reach `place`'s mounts); the template's user, group
   and file group and its containers' locked-down security context; no
   working directory or termination message file of its own (the runtime
   would make them on the volume, as root); one pod at a time. The pod
   is also what the binary under test in `smoke` runs as: its labels are
   the template's (`app: tool-cache`, the proxy's component and
   `podLabels`, which may not name an agent), and nothing more but the
   dispatcher's and the Job controller's, so never an `agent` label, by
   which the dispatcher's identity of a pod would take it for that
   agent's; the runtime's seccomp profile for the pod, and no step with
   a seccomp, AppArmor or SELinux setting or a `/proc` of its own, nor
   one by annotation; the cluster's DNS, with no host aliases, DNS
   configuration or policy of its own; no runtime class, no user
   namespace setting. The dispatcher's own plain `TASK_` variables are
   let through on `place`, its first container, where it adds them, and
   on no other step; nothing of the job reads them. A
   dispatcher that went wrong could otherwise run a command of its
   choice with the claim writable, or the job's own commands steered to
   another repository or host, or the download's smoke test with the
   volume writable, and so put code in every agent's pod. A session may
   mount nothing more than before but this volume, read-only.

6. **The volume.** One claim, `tool-cache`, `ReadWriteOnce` unless
   `toolCache.volume.accessMode` says otherwise, 2Gi: it holds `keep`
   versions of each tool (and current and the pin where they are older),
   so at least `keep` times the largest binary, for each tool. As with the
   sessions' caches (ADR 0099) and a shared work tree (ADR 0119),
   `ReadWriteOnce` lets every pod on one node mount it: on a cluster of
   several nodes every agent's pod is held to the volume's node, and an
   installation there names a class that gives `ReadWriteMany`. The
   binaries are of one architecture, the job's node's.

7. **Going back.** `pin` holds a version. A deploy that changes only the
   pin restarts nothing; the deploy then runs the job once
   (`scripts/deploy.sh CONTEXT tools run`, which can be run alone), and
   current moves back within a minute without the code host when the
   version is among those kept. Removing the pin follows the newest again.
   Because current never goes down by itself, a release with a mistaken
   or hostile high version (99.0.0) would stay current after the pin is
   removed; `skip` names it, and current then goes down to the newest
   version that is not skipped, with or without a pin.

## Consequences

- A release is in every agent's pod within the hour (plus `minAge`),
  without an image build or a restart. A standing pod's processes see the
  new current at their next run of the tool; a running process keeps the
  binary it started with, even if a later run prunes it.
- A release that passes its smoke test and is broken anyway reaches every
  agent. `minAge` gives others time to find it first; `pin` takes it
  back.
- The image's baked copy stays as the fallback: a pod that starts before
  the first run, or where the volume is empty, runs it. Where current
  names a binary that does not run on the node (another architecture),
  there is no fallback; the smoke test, run on the job's node, catches
  that on a cluster of one architecture.
- The job's pod carries `app.kubernetes.io/component: agent` so that it
  reaches the proxy as agents do; the egress proxy puts its credential for
  the code host on its requests as it does on any agent's.
- That agents cannot write the volume rests on the read-only claim and
  mounts, which the chart renders and the policy holds: the job's
  `fsGroup` leaves the files writable by the agents' group, who are the
  same user.
- On a volume shared between nodes (ReadWriteMany over NFS) a process on
  another node that runs a version just pruned may fail; a local volume
  keeps a file that is open. `keep` is how long a version stays.
- A volume too small for `keep` versions stops taking new ones (the run
  fails and says so; current stays). Two gibibytes hold five versions of
  a binary of a few hundred megabytes. Room is made before a version is
  placed: if placing it then fails, one version fewer is kept until the
  next run. A tool taken out of the values is left on the volume, unused.
- The pods that mount the claim wait for it where it cannot be attached
  (a claim of another node). On the local cluster of one node nothing
  waits.
- Not covered: the egress proxy's renewal containers, which may run the
  same tool to keep a sign-in (they run in the proxy's pod, beside the
  credentials, and should not run what a job fetches by itself), and the
  dreamer's pods. Both keep the image's copy.
- The policy's rules are checked by `internal/chartcheck` (rendered only
  with a tool listed; what they hold the job to is compared with the
  rendered CronJob), with server dry runs by
  `scripts/check-dispatcher-admission.sh` (the job as its template makes
  it, and twenty-one changes of it), and the job end to end by
  `scripts/check-tool-cache.sh` (`--local` on the machine, in
  `scripts/test.sh`; `CONTEXT` in the sandbox).

## Considered

- **Rebuild the image when the tool releases** (on the owner's machine, or
  as a layer like the warm image, ADR 0041). Every release would restart
  standing agents to take it, and the owner's machine or a registry would
  be in the path several times a day.
- **Download at each pod's start** (an init container or `agent-env`).
  Every pod would fetch and check a binary of tens of megabytes, a pod
  would fail or wait when the code host is slow, and the binary would sit
  in a directory the agent itself can write.
- **Let the tool update itself.** It cannot, and it would then write into
  what agents run from inside an agent's pod.
- **One container that fetches, tests and places.** Simpler, but the
  downloaded binary would run with the volume writable, and could change
  the versions kept for going back.
