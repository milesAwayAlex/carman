# Deploying the memory service

The service runs on Kubernetes as one StatefulSet with one volume, which holds
the library (a git repository of markdown notes).

    nix develop -c scripts/deploy.sh devvm          build, apply, wait until it serves
    scripts/deploy.sh devvm status                  what is running, and whether it answers
    scripts/deploy.sh devvm env                     write the laptop's settings

The first argument is the kubectl context and is always given. `devvm` is the
local cluster.

## What gets created

In the namespace `carman` (`CARMAN_NAMESPACE` names another):

- `statefulset/cmem`, one replica. It must stay one: the service keeps the
  library in memory and serializes writes.
- `pvc/data-cmem-0`, 1 GiB. The library is at `/data/library` inside it.
- `service/cmem`, so that anything in the cluster reaches the memory at
  `http://cmem.carman.svc:8377`.
- `secret/cmem-tokens`, made on the first deploy: one random token each for
  the laptop, worker and consolidation roles. Later deploys leave it alone.

- `cronjob/dreamer`, the nightly consolidation of the memory (see "The
  dreamer" below), switched off until it has a model credential.
- `deployment/dispatcher` and `statefulset/dispatcher-db`, the dispatcher
  and its own Postgres, with `pvc/data-dispatcher-db-0` (2 GiB),
  `secret/dispatcher-tokens` (the agent, backup and host roles' tokens, and
  the SHA-256 of the owner's, ADR 0051) and
  `secret/dispatcher-db` (the database's password), both made from random
  values on the first deploy (see "The dispatcher" below).

All of it is one Helm chart, `charts/carman` (ADR 0030), with no secret in
it. What differs between clusters is a values file: `deploy/values/local.yaml`
for the local cluster, and `CARMAN_VALUES=NAME` selects
`deploy/values/NAME.yaml`. The deploy script renders the chart and applies
it, and needs `kubectl` and `helm`. A cluster that deploys from charts by
itself can use the chart directly, with `memory.image` and `agent.image` set.

## Reaching it from the laptop

The local cluster is k3s in a Lima VM. The local values make the service a
LoadBalancer on port 8377. Lima forwards a LoadBalancer's port to the laptop,
so the laptop reaches the service at `http://127.0.0.1:8377`, on the loopback
address only. The forward appears a few seconds after the service does.

This relies on the VM's configuration as of 2026-11-18. Before that fix the
VM forwarded neither a LoadBalancer nor a NodePort, and the first deployment
here ran on the VM's own network instead.

`scripts/deploy.sh devvm env` writes three files, readable only by you:

- `.local/cmem.env`: `CMEM_URL` and the laptop role's `CMEM_TOKEN`. Source it
  in your shell profile, or copy the two values to wherever Claude Code gets
  its environment (see `adapters/claude-code/README.md`).
- `.local/cmem-dreamer.env`: the consolidation role's token, for
  `scripts/consolidate.sh`. Keep it out of ordinary sessions.

- `.local/dispatcher.env`: `DISPATCHER_URL` (`http://127.0.0.1:8379`: the
  local values make the dispatcher a LoadBalancer too), the dispatcher's
  host role's `DISPATCHER_TOKEN`, and `DISPATCHER_PLACE`, the name the
  laptop's sessions go by (ADR 0049). It is for the dispatcher's hooks in
  the laptop's own sessions; `adapters/claude-code/README.md`, "Messages to
  and from your own sessions", installs them. The deploy adds the host
  token to a token secret made before it, and restarts the dispatcher to
  read it. On a cluster whose namespace is isolated, the dispatcher's
  LoadBalancer needs `dispatcher.service.admitFrom`.

If the laptop cannot reach the service while `status` shows it running, look
at Lima's forwarding: something else on the laptop may hold port 8377 (Lima
then skips the forward and logs `failed to listen`), or the forward has gone
stale, as was seen on this machine for the API's own port. The VM's operating
manual covers both. The hook says at the start of a session when memory cannot
be reached, so this does not fail silently.

## When something goes wrong

[RECOVERY.md](RECOVERY.md) has the steps: starting it up after a restart, what
to check after an unexpected stop, backing up, restoring, and what to do when
the volume is gone.

## Looking at the library

    kubectl --context devvm -n carman exec cmem-0 -- git -C /data/library log --oneline
    kubectl --context devvm -n carman logs cmem-0

## What this does not do yet

- **Back up.** The library is one volume. On the local cluster it sits on the
  VM's state disk, so it survives a rebuild of the VM and deleting the
  instance, but not deleting the state disk. The storage class deletes a
  volume when its claim is deleted: removing the StatefulSet or the pod keeps
  the claim, removing the claim or the namespace loses the memory. Until a git
  remote exists to push to (DESIGN.md, question Q6), the backup is by hand:
  `scripts/deploy.sh devvm backup FILE`.
- **Keep its image.** The image exists only in the VM's image store. While the
  pod runs it is safe; under disk pressure the kubelet may remove an image no
  pod is using. Deploying again rebuilds it.
- **Rotate tokens.** Delete the secret and deploy again, then store the new
  tokens wherever the old ones were kept.

## Keeping the tokens in a password manager

`env` writes the tokens to files only you can read. To keep them off the disk
instead, pipe each to the program that stores it:

    scripts/deploy.sh devvm token laptop | your-password-manager ...

`token` refuses to write to a terminal. A shell function can then read the
token when `claude` starts and pass it as `CMEM_TOKEN`, with the hook settings
from the flake's `cmem-claude-code-settings` package given to `claude
--settings`.
- **A registry the cluster on your machine pulls from.** Set
  `CARMAN_REGISTRY` to its `HOST:PORT` (in `.local/bench.env`, which the
  script reads): what the script builds is pushed there and pods name it
  there. Without one the images exist only in the runtime they were built
  into, and a node that removes an image to make room cannot get it back
  for the next scheduled run.
- **Signing in to that registry.** `CARMAN_REGISTRY_AUTH` is a command that
  signs this machine in (for a registry that needs a token), run first and
  tried again, `CARMAN_REGISTRY_AUTH_TRIES` times (3) and
  `CARMAN_REGISTRY_AUTH_WAIT` seconds apart (10), so a passing network
  outage does not fail a deploy. A failed deploy says which step it was
  (registry auth, image build, push, render, apply, wait for rollout,
  record), the command's exit code, and whether its output was a DNS or
  connection error (ADR 0160, proposed).
- **Deploy to a cluster with a registry.** Set `CARMAN_IMAGE` and
  `CARMAN_AGENT_IMAGE` to pushed images, and add a values file that says how
  the service is reached. See "A shared, managed cluster" below.

## A shared, managed cluster

What the chart has for a cluster that is not yours alone (ADR 0033), each a
setting in the values:

- **Images.** `.github/workflows/images.yml` builds `cmem` and `cmem-agent`
  for amd64 and arm64 on every change to them and pushes both to the
  repository owner's registry; the run's summary prints the two references
  by digest, ready for `memory.image` and `agent.image`. The published
  agent image carries no copy of the harness, which is not this
  project's to hand out: an agent then installs it when it starts, with
  its vendor's installer and from its stable channel (`HARNESS_CHANNEL` in
  an agent's `env` names another; held at `agent.harness.minimumVersion`
  where the channel is behind it), unless the warm image (below) carries
  it, which every pod then runs (ADR 0173). The harness's own settings are told the channel
  only where it is one they take (stable, latest; else stable): a settings
  file with any other does not load, and the harness then runs with none
  of its hooks or permission rules, saying so nowhere in a headless run
  (2026-12-15). An image that carries a copy bounds the install
  (`AGENT_HARNESS_INSTALL_SECONDS`, 120 by default) and falls back on the
  copy; 0 is no install tried, the copy at once, for a line out too slow
  to install on, and so is a channel the installer refuses (it takes
  stable, latest or a version). The warm image's job stops only for a
  channel the installer refuses. Each start asks the harness's doctor whether its settings
  loaded and says each file that did not (`agent: the harness's settings
  did not load ...`), which a session's pod puts on its record with what
  set-up could not install.
- **The warm image in a cloud registry** (ADR 0041). The job pushes to a
  repository of the cloud's private artifact registry with the pod's own
  identity, through the proxy, and the nodes pull from it with theirs. For
  Artifact Registry:

      agent:
        warm:
          enabled: true
          repository: REGION-docker.pkg.dev/PROJECT/REPOSITORY/agent
          credential: gcloud
          google: true          # the installation's identity (cloud.google), or:
          serviceAccountAnnotations: {}   # e.g. iam.gke.io/gcp-service-account: SA@PROJECT.iam.gserviceaccount.com

  The identity needs `roles/artifactregistry.writer` on the repository and
  the nodes' account `roles/artifactregistry.reader`. Give the repository a
  cleanup policy that deletes `warm-*` tags older than a week; the job also
  deletes builds beyond the newest three. The repository must be private:
  the warm image carries the vendor's harness. The tag has to exist before
  the pods name it, and must follow `agent.image`: where the deploy script
  is not used, copy `agent.image` to `REPOSITORY:warm` once (`crane copy`),
  and after each change of `agent.image` point the tag at it and run the
  job.
- **Placement and labels.** `nodeSelector` and `tolerations` place every
  pod; `podLabels` go on every pod and on the library's volume.
- **Isolation.** `isolated: true`, the default, lets only pods of the
  namespace connect to its pods. Agent pods may ask names only of the
  cluster's name service; where the nodes answer for it themselves (a
  node-local cache), list its addresses under `egress.nameServers`. The
  proxy itself goes only to public addresses (`egress.closedTo` lists the
  ranges it may not reach), so an agent cannot use it as a way to the
  cluster's other workloads or its private network. The proxy refuses
  those ranges itself too, by the address a name resolves to, and always
  its own (the loopback, the unspecified address) and link-local ones (ADR
  0087;
  `scripts/check-proxy-reach.sh CONTEXT` tries it in a trial).
- **Secrets.** With `externalSecrets.enabled`, External Secrets Operator
  makes the role tokens: from the cluster's store, or in the cluster itself
  with `memoryTokens.generate`. Read the laptop's once:
  `kubectl --context CONTEXT -n NAMESPACE get secret cmem-tokens -o 'jsonpath={.data.laptop}' | base64 -d | your-password-manager ...`.
  The model credential comes from the store (`modelCredential`) or by a pipe:
  `PROGRAM-THAT-PRINTS-THE-TOKEN | CARMAN_NAMESPACE=NAMESPACE scripts/deploy.sh CONTEXT secret model-credential`.
- **Backup.** `backup.enabled` with `backup.repository` copies the
  installation's state every night to a store outside the cluster (ADR
  0038): the whole library, after proving the copy can be restored, the
  dispatcher's database, the installation's definition (below), the
  conversations jobs have kept (`conversations`, with
  `agent.sessionStorage`), each interactive agent's sessions
  (`sessions-NAME`, one for every entry with `interactive: true`, so an
  agent added later is copied without more settings), and whatever
  `backup.also` names. The repository is restic's, so the store
  can be a bucket that speaks S3 (`s3:https://HOST/BUCKET/PATH`), a cloud's
  own (`gs:BUCKET:/PATH`) or a directory. Before turning it on, put the
  repository's password in the cluster, and the store's keys if it wants
  keys:

      PROGRAM-THAT-PRINTS-IT | scripts/deploy.sh CONTEXT secret backup password
      PROGRAM-THAT-PRINTS-IT | scripts/deploy.sh CONTEXT secret backup access-key-id
      PROGRAM-THAT-PRINTS-IT | scripts/deploy.sh CONTEXT secret backup secret-access-key

  Keep the password outside the cluster as well; no copy can be read
  without it. A cloud's bucket takes the identity of the job's account
  instead of keys; on a managed cluster that is an annotation
  (`backup.serviceAccountAnnotations`). A store on the installation's own
  network, which the proxy does not go to, is named under `backup.store`.
  `scripts/deploy.sh CONTEXT copies` lists what is kept and
  `scripts/deploy.sh CONTEXT restore --from-store` puts the latest library
  back (`deploy/RECOVERY.md`).

  **Conversations in the backup** (`backup.conversations`, on by default).
  An agent's sessions are what of its home `backup.sessionPaths` names: the
  harness's transcripts (`~/.claude/projects`, with each conversation's
  subagents and saved tool output), the list `agent-open` reopens at start
  (`~/.config/agent/sessions`), the harness's state (`~/.claude.json`:
  trusted directories, first-start answers) and settings, the prompt
  history, to-dos and plans, and the user-level instructions, skills,
  subagents and commands. Left out: checkouts and everything else under
  `~/work`, caches, plugins (fetched again at start from the values), the
  harness's running-process files (`~/.claude/sessions`, shell snapshots),
  the edit history used to rewind (`~/.claude/file-history`, large, and not
  needed to open a conversation), lock files and any sign-in
  (`.credentials.json`). **Work in a checkout that is not committed and
  pushed is not in the backup.** A session reopened on a restored home
  finds its conversation but an empty directory: check out the repository
  again where `agent-open` lists it, and push work in progress to a branch
  before leaving it for long.

  How it is taken: the job's pod mounts the conversations' volume and each
  agent's home (`home-agent-NAME-0`) read-only and runs `backup-state tree`
  on them, which writes a tar on standard output with names in a stable
  order, so restic finds the earlier nights' pieces of a transcript and
  stores only what was added (`scripts/check-backup-copy.sh` measures it: a
  line added to an 8 MB transcript stores under 200 kB). A transcript is
  appended to a line at a time while it is read; the copy stops at its last
  whole line, so what comes back is a conversation as it was a moment
  before the copy: the state a pod stopped at that moment leaves, which the
  harness resumes as it does after any restart (ADR 0034). Files the
  harness rewrites whole (`~/.claude.json`) are read in one go.

  Where it works: the volumes are ReadWriteOnce, which lets a second pod
  read them on the node that has them. On a cluster of one node that is
  every pod. On a cluster of several nodes the job's pod can be placed only
  where all those volumes are, which in general is nowhere: there, set
  `backup.conversations: false`, and copy them another way (a copy job per
  volume placed beside its agent's pod, or the storage's own snapshots
  copied out). A network volume that one node attaches at a time keeps the
  job's pod waiting until its deadline, and the night fails.

  Who can read what: the job's pod can now read every conversation the
  agents have had, which holds whatever they saw (files, command output,
  what the owner typed). It has no credential beyond the store's and the
  roles it had already, and nothing else runs in it. The copies are
  encrypted with the repository's password before they leave the pod; the
  store's keys alone do not read them. Whoever has the password and the
  store reads all of it, as they read the library already.
- **Sessions' copies** (ADR 0099, proposed). For an agent
  whose entry says `lifecycle: sessions`, a session's volume is copied to
  the same repository, with the same secret and account, once nothing needs
  it (`sessions.coldAfter`), without what the directories
  `sessions.coldExclude` names hold (`node_modules`, `.pnpm-store`: an
  install puts them back, and the woken session is told to run it),
  deleted, and put back on a new volume when the
  session is woken; 14 days after its task finished (`sessions.archiveAfter`)
  the copy is reduced to the transcript, the record and the work not
  pushed (files a repository ignores are not kept), and the archive is
  forgotten 180 days after it was made (`sessions.archiveDays`, 0 to keep
  archives for ever; ADR 0100). Without `backup.enabled` sessions stay on
  their volumes. The copies are snapshots under the host name `sessions`,
  tagged `session=ID`, `copy=NAME` and `tier=cold` or `tier=archive`, apart
  from the nightly copies (its forget touches only its own host's):

      restic -r REPOSITORY snapshots --host sessions --tag session=ID

  lists one session's, and `restic restore SNAPSHOT --target DIR` puts one
  back by hand. An archive holds `projects/` (the transcripts),
  `record.json`, and under each working directory's path `repo.bundle`
  (`git clone repo.bundle`), `changes.patch` (`git apply`) and
  `untracked.tar`, with `kept.tsv` saying why each was kept, files in no
  repository as they are, and `ignored.tsv` listing the ignored paths
  dropped, with their sizes. An entry marked `whole` in `kept.tsv`
  already has its checkout and git directory in place. This includes
  repositories with submodule work or an unborn HEAD and other refs.
  For a partial clone kept as a bundle the session first
  fetches the remotes in `promisors` with the listed filters, imports
  `repo.bundle` if present (`git bundle unbundle`), then restores
  `local-refs` with `git update-ref --stdin` and checks out the saved
  `head`. Where `kept.tsv` counts objects never fetched, the bundle
  leaves them out and git fetches one when it is asked for. If the local
  work could not be packed offline, `kept.tsv` identifies the checkout
  kept with its git directory, the step that refused and why. The Jobs come
  from the suspended CronJob `session-tier`, run by the dispatcher. An
  archive reads the session's own repositories in a Job of its own, from
  the suspended CronJob `session-reduce`: its account `session-reduce` has
  no cloud identity (give it no annotations) and no token, and the policy
  `session-reduce-reaches-nothing` denies it all traffic, which holds where
  the cluster enforces NetworkPolicy; git there runs nothing the
  repositories' configuration names. Its work passes on a scratch volume
  `session-ID-scratch-UNIX`, deleted after. Its commands and the nightly job's forget, prune
  and check wait for each other's lock (`BACKUP_RETRY_LOCK` in
  `backup.env`: 20m for the sessions', 10m for the night's; the night's
  `backup.deadlineSeconds` has to leave room for it); each first removes
  the locks restic takes as stale, those of a copy whose pod died (`restic
  unlock`). A hot session's
  volume is in no backup: it is copied only when it goes cold. Volumes and
  Jobs labelled as a session's that no record names are deleted an hour
  after they were made, as `lifecycle.session.swept` in the dispatcher's
  log.
- **The installation's own definition.** Which agents run, on what
  schedule and models, what each is told to do, and the installation's
  commands are not in this repository: they are the values, routines and
  tools the deploy script reads (`.local/`, or the directory
  `CARMAN_INSTALLATION` names). Keep that directory as a git repository of
  its own, so that a change to what an agent is told is a commit with a
  reason. When it is one, each deploy puts a bundle of it, history included,
  in the cluster and the nightly job copies it as `installation`:
  `scripts/deploy.sh CONTEXT copy installation > definition.bundle`, then
  `git clone definition.bundle`, gets it back. What is not committed is
  deployed and is not in the copy. No credential belongs in it: the bundle
  holds what is committed on its branches and tags, and a deploy that finds
  one of this script's own credential files in its history puts no bundle
  in the cluster and says so.
- **The definition from within** (ADR 0056). An agent with `definition:
  true` on its entry has that bundle read-only in its pod, and so reads
  what the installation says of every agent, its hosts and its accounts by
  name. In the pod:

  ```sh
  agent-definition clone                 # ~/work/installation, as deployed
  # change it and commit, then:
  agent-definition propose PLACE/NAME    # the commits, to a session on the owner's machine
  agent-definition update                # after a deploy: the clone at what is deployed now
  ```

  On the owner's machine, whoever got the message reads it, and then:

  ```sh
  scripts/deploy.sh devvm definition apply MESSAGE-ID   # the same commits, in the definition; deploys nothing
  git -C .local log -p -1                               # read what was applied
  scripts/deploy.sh devvm                               # deploy it, as a separate step
  ```

  `apply` refuses a proposal that does not apply as it is, that touches
  git's own files, an ignored file, a link, or one of this machine's
  files, or that adds a file outside `routines/`, `tools/` and `skills/`.
  It names what to look at closely: a command agents run, what an agent is
  told (a routine, a skill), and `model-accounts`, whose commands run on
  this machine. If your definition's `.gitignore` lists what it tracks,
  give it a line for `skills/` (`!/skills/`) before the first skill is
  proposed: a proposal cannot add it, and is refused, saying so.

Every pod meets the restricted pod security standard and has its own
service account.

A cluster that deploys charts from a repository of its own takes a copy:

    scripts/chart-export.sh NAME DIR

writes the chart to `DIR/NAME` under that name. Nothing in the copy names
this project (ADR 0032), and it needs nothing else from this repository.

## The dreamer

The consolidation routine (`routines/consolidate.md`) and then the distilling
routine (`routines/distill.md`) run in the cluster, as the CronJob `dreamer`: once a night, with the consolidation
role's token and the memory command as its only tool (ADR 0027). A deploy
creates it switched off.

It needs a credential for calling a model, in the secret `model-credential`.
Put it there from whatever holds it, by a pipe, so that it is never typed or
written down (ADR 0028):

    PROGRAM-THAT-PRINTS-THE-TOKEN | scripts/deploy.sh CONTEXT secret model-credential

Then:

    scripts/deploy.sh CONTEXT dreamer run    # once, now, and print its report
    scripts/deploy.sh CONTEXT dreamer on     # let the nightly schedule run
    scripts/deploy.sh CONTEXT dreamer log    # the latest run's report
    scripts/deploy.sh CONTEXT dreamer off

A write that memory refuses (a merge that lost a number or a command of the
entries it replaced) is put right by the agent on the spot. One that is
still undone when the session ends is tried again with the refusal in hand,
by the next model in `CMEM_ROUTINE_MODELS`, until that ladder or `CMEM_ROUTINE_BUDGET_USD`
ends (ADR 0029). Both are set on the CronJob. One that has no room left (its
run has made all the changes it may, or the budget is spent) is left for the
next night and named at the end of the report (`Left for the next run`; ADR
0175, proposed).

Beside memory, the dreamer reads the installation's definitions, so that an
entry that is one job's instruction can be told from what the job's own
definition says (ADR 0044): `agents.yaml`, each agent's routines, schedule,
models, tools and what it may reach (no environment, no credential), and the
installation's routines as `NAME.md`, in one read-only directory,
`/etc/agent/definitions`. `dreamer.definitions: false` leaves them out.

It can also be given MCP servers, as agents are, and the tools of theirs it
may call: read-only ones, for checking what an entry says about a ticket or
a document. It may call no other tool of theirs and no other server:

    dreamer:
      mcp: {tracker: "https://mcp.example.com/mcp"}
      mcpTools: {tracker: [get_issue, list_comments, list_issues]}

The proxy puts its credential on the dreamer's requests as on any agent's,
and that credential may be able to write: the list is what stops the
dreamer. Name only tools that read, by the names the server lists now: a
hosted server may rename its tools, and a name it no longer lists allows
nothing.

A server's other tools cost the dreamer their names and no more: it loads
a tool's definition when it wants it, with the harness's `ToolSearch`,
which lets it call nothing the list does not name (ADR 0174,
proposed; `scripts/check-routine-tools.sh`). A run's record
(`run.usage`) says how many tokens its first request held
(`first_prompt`) and the window it compacts at (`window`), where each is
known. It says too which of the names in `mcpTools` the server did not list
(`tools_unlisted`); the owner is told of each such name once.

Since 2026-11-25 it can also be given commands that only read, by prefix,
each run with any arguments (ADR 0046, proposed):

    dreamer:
      commands: [gh pr view, gh pr list, gh issue view]

A prefix is a program and one to three subcommands ending in a verb that
reads (`view`, `list`, `ls`, `show`, `get`, `status`, `diff`, `log`,
`describe`, `search`, `checks`); the deploy fails on any other, so that
`gh` alone or `gh pr edit` cannot slip in.

The dreamer is told its limits at its start: what it may run, read and
call, that a shell call holds memory commands only, and that a refused call
takes nothing else away.

Every run is in memory's own log and can be undone whole:
`cmem consolidate log`, then `cmem consolidate revert RUN REASON` with the
consolidation role's token (`.local/cmem-dreamer.env`).

A report may end with questions only you can answer. The routines can run
the memory command and nothing else, so what runs them tells you: where
there is a `notify-owner` command (below), a report with questions sends
one notice, and with `agent.sessionStorage` set it names the conversation.
Use `carman go ID` for a lifecycle session or `carman show MESSAGE-ID`
for a job's questions. Where a conversation was saved, use
`carman reply MESSAGE-ID 'TEXT'` to answer. Otherwise no reply is offered.
A direct notice outside dispatcher messaging has no message id. Read
its report with `carman why pod/NAME` while the cluster keeps the pod.
This form uses your cluster access and `CARMAN_CONTEXT`.
With short answers off, resume a kept job conversation from a checkout:

    scripts/deploy.sh CONTEXT agent resume ID

(see "Resuming an agent's conversation" below). The resumed dreamer has the
consolidation role and the memory command, as in its nightly run, and
nothing more. Opened instead from an interactive agent with `agent-resume
ID`, the conversation goes on with that agent's role, which may not do the
dreamer's work.

To try the image without the cluster, against a development service:

    docker run --rm -e CLAUDE_CODE_OAUTH_TOKEN -e CMEM_URL=http://HOST:8378 \
        -e CMEM_TOKEN=dev-dreamer "$(scripts/deploy.sh CONTEXT agent-image)" consolidate

## The egress proxy

Agent pods (those labelled `app.kubernetes.io/component: agent`) leave the cluster through
`service/egress`, an Envoy proxy in the same namespace (ADR 0031). A network
policy lets them reach the proxy, the memory service and the name service,
and nothing else. The proxy passes everything through and logs one line for
each connection:

    kubectl --context CONTEXT -n carman logs deploy/egress

Two things measured on the local cluster (k3s):

- The policy takes a few seconds to apply to a new pod. In a test, a
  connection made in a pod's first second got out directly; from five
  seconds on it was refused. Check this on each kind of cluster: one whose
  network does not enforce policies applies none, silently.
- A model call from an agent pod goes through the proxy and is logged as
  `CONNECT api.anthropic.com:443`.

For a host named under `egress.credentials` in the values, the proxy holds
the credential. It answers the agent in the host's name, with a certificate
from an authority the deploy script makes once and agent pods trust; it puts
the credential in the `Authorization` header, replacing whatever the agent
sent; and it calls the real host, over TLS 1.2 or 1.3 with the host's
certificate checked, offering the post-quantum key exchange
(X25519MLKEM768) first and X25519 and P-256 after it for a host that does
not take it (ADR 0094). Its answer to the agent offers the same, so
that leg is post-quantum too where the agent's client offers it, as the
agent image's do (ADR 0110). Each such request is logged
with its path.

The authority and the certificate carry key identifiers (subject, and
authority on the certificate), which strict verification asks for: Python
3.13's default, which refuses a chain without them. The deploy script names
them rather than leaving them to the machine's openssl (OpenSSL 3 adds them,
LibreSSL on macOS does not). An authority made without one is signed again
on the next deploy, with its own key and name, and the certificate issued
again; what trusts the old authority accepts the new certificate, except a
strict Python client. A certificate that another authority issued or that
ends within 30 days is issued again too. The proxy's pods carry the
fingerprint of the certificate in an annotation, so that a deploy restarts
the proxy whenever the certificate differs, even if an earlier deploy
stopped first. An agent pod needs no restart: the configmap's file changes
in place, and the pod's bundle (`/tmp/ca-bundle.crt`) is made again from it each time `agent-env` is read,
at a session's start or reopening, an attach, a login shell, and a job's
start. `scripts/check-egress-certs.sh` checks it all without a cluster.
On a Mac, run it before a deploy as `nix develop -c
scripts/check-egress-certs.sh`: it then uses the Mac's own openssl, the one
the deploy uses (`EGRESS_OPENSSL` names another).
The credential is one key of the secret `egress-credentials`, holding the whole
header value, and gets there by a pipe:

    printf 'Bearer %s' "$(PROGRAM-THAT-PRINTS-THE-TOKEN)" | scripts/deploy.sh CONTEXT secret egress-credentials KEY

Each such pipe restarts the proxy, which reads its credentials as it
starts (no answer is cut: "When the proxy is replaced", below); it waits for the rollout before it and tries again where kubectl
refuses a second restart within the same second.

**A credential whose source is on this machine** (ADR 0167),
such as a token a command-line tool keeps and renews when you sign in
again, is better listed than piped: a file `egress-sources` in the
installation's definition (`.local/egress-sources` unless
`CARMAN_INSTALLATION` names another), a key and the command that prints
its whole header value, one to a line:

    # KEY      COMMAND (run on this machine at each deploy; prints the header value)
    code-host  t=$(EXAMPLE-CLI auth token) && [ -n "$t" ] && printf 'Bearer %s' "$t"
    code-git   t=$(EXAMPLE-CLI auth token) && [ -n "$t" ] && printf 'Basic %s' "$(printf 'x-access-token:%s' "$t" | base64)"

A command's exit code and its output are all the deploy knows of it:
write it so that it fails when the tool inside it does, as above (a bare
`printf 'Bearer %s' "$(TOOL)"` exits 0 with `Bearer ` when the tool
fails; a value that ends in a space is refused for that reason, and a
`Basic` one cannot be told).

Every deploy runs them before it checks that the values' keys are there,
and puts a value in the secret only where its digest differs from the
secret's, then restarts the proxy once for all that changed (none where
its own rollout already started new pods, or nothing changed). What the
proxy read is marked on its Deployment (`egress-credentials-read`), so a
restart that did not happen (a deploy that stopped, a restart refused)
is made by the next deploy or refresh. It says
for each key `unchanged`, `changed` or `failed` with the command's exit
code and why, and never the value. A command that fails leaves its key as
it is and does not stop the deploy. To do only that:

    scripts/deploy.sh CONTEXT egress-refresh [--restart]

which exits 1 when a source failed or the restart did not happen;
`--restart` restarts the proxy even where nothing changed.

The credential goes in the `Authorization` header unless its entry names
another (`header: NAME`). A host that wants two credentials, such as an
application behind a front that asks for its own in `Proxy-Authorization`,
has an entry for each under different keys; the proxy answers the host
once and adds both, replacing whatever the agent sent in either header.

A credential with `for: [AGENT, ...]` is kept for those agents (ADR
0085): the owner's own token for a
service, beside the bot's that every agent has for the same host. It goes
into the same secret by the same pipe, under its own key, and is put on a
request only when the request asks for it by name, sending `Authorization:
Bearer held-by-the-egress-proxy.KEY`, from a pod of one of those agents;
any other request that asks is refused with 403. The refusal says little;
the meter's log says who was given it, who was refused and why:

    kubectl --context CONTEXT -n NAMESPACE logs deploy/egress -c meter | grep 'kept credential'

A deploy refuses to go on while a named credential is missing. Tried from an
agent pod with no credential in its environment: the code host's API
answered as the token's owner, and the issue tracker's MCP endpoint accepted
an `initialize`. Without trust in the installation's authority the same call is
refused by the client, as it should be.

A credential that does not last (a token good for an hour, from a sign-in)
is renewed beside the proxy (ADR 0035). Under `egress.renewals`, give the
key and a command that prints the header value; it runs every `every`
seconds in a container of the proxy's pod, with a home that outlives the
pod, and the proxy reads the value again whenever it changes. Sign in once,
by hand, in that container:

    kubectl --context CONTEXT -n NAMESPACE exec -it deploy/egress -c renew-KEY -- YOUR-TOOL login

and watch it with `kubectl ... logs deploy/egress -c renew-KEY`.

**When the proxy is replaced** (a deploy that changes it, a restart), no
answer of a model is cut and no request refused (ADR 0178): the
new pod serves first, and the old one, shown as `Terminating`, goes on until
what is under way through it is done, `egress.model.drainMinutes` (15) at
most. Nothing need be held or waited for, and the deploy does not wait for
the old pod. If the new pod does not start (`kubectl ...
describe pod`; with several nodes, the renewals' volume held by the old
pod's node, which has no room for a second), the old one serves on and the
deploy fails at its wait: make room, or delete the old pod, which drains.
While both run `deploy/egress` may name either; to name the one that
serves, take from `kubectl ... get pods -l app=egress` the pod that is not
`Terminating`. The first deploy onto a proxy from before this
replaces it once more with a gap, and says so.

A service that signs people in by OAuth in a browser, as remote MCP servers
do, needs no tool of its own. Give the renewal the command the image has for
it, and the host its key:

    egress:
      credentials:
        - {host: mcp.example.com, key: example}
      renewals:
        - {key: example, command: [oauth-credential, token, example]}

then sign in once, from a machine with a browser:

    scripts/deploy.sh CONTEXT signin example https://mcp.example.com/mcp

It prints an address to open; the browser comes back to a port of your
machine that is forwarded to the renewal, and what the sign-in yields stays
there. The renewal says in its log when the service ends the sign-in; do
the same again then. An agent reaches the service as any other, for example
as an MCP server by its address.

### The model's credential, and what each agent used

**More than one account for the model** (ADR 0055). List each in the
installation's definition, in a file `model-accounts`: a name, then the
command that prints its credential on the machine that deploys, one line
each (lines starting with `#` are comments). `scripts/deploy.sh CONTEXT
model-account` says which the proxy holds; `model-account NAME` puts
another in the proxy's secret, waits until the meter has read it (the
cluster updates the mounted file within a minute or two, and the meter
logs `the model's credential changed` with a count; no restart, so no
answer in flight is cut), writes the choice to `model-account` in the
definition (commit it), records the change in the dispatcher's log as
`model.account`, and takes a usage reading of every model on it. If the
meter does not take it within three minutes (`CARMAN_METER_WAIT`) it says
so and records nothing; `--restart` restarts the proxy instead (refused
while an agent's job runs unless `--now` follows, for a proxy from before
ADR 0178 alone, whose restart cuts answers).
Readings from before the latest change are of another account: `dispatch
status` and the admission rule leave them out. A deploy says when the
proxy holds another account than the definition chooses, and changes
nothing. `deploy/RECOVERY.md` has the same by hand.

**The proxy switches the account itself** (ADR
0078). Put every listed account's
credential at the proxy, each from its command to the cluster and nowhere
else: `scripts/deploy.sh CONTEXT model-account --all` (again whenever a
credential changes; the meter takes it within a minute or two). Then, in
the installation's values:

```yaml
egress:
  model:
    accounts:
      enabled: true
      readModel: MODEL   # the smallest model, for reading the account not held
```

and deploy. The meter begins on the account the proxy held and from then
on holds the one whose week ends soonest while it has room, goes to
another at 85% of that one's five-hour window until its reset, never more
often than every 30 minutes. Each switch is `model.account` in the log
and one line to the owner; `scripts/deploy.sh CONTEXT dispatch plan`
lists them with their reasons. To hold one account by hand again, set
`enabled: false`, deploy, and use `model-account NAME`.
`scripts/check-switch.sh CONTEXT` tries it in a trial.

**The account changed from inside, by hand.** With

```yaml
egress:
  model:
    accounts:
      enabled: true
      mode: manual
      agents: [NAME]   # the agents that may change it, beside the owner and his machine
```

no rule runs. The meter holds the account the dispatcher's log names, and
`dispatcher account hold NAME 'WHY'` (in an agent's pod; the owner:
`scripts/deploy.sh CONTEXT dispatch account hold NAME 'WHY'`) changes it;
`dispatcher account` says which is held. The credentials are put at the
proxy once, as above (`model-account --all`). A change loses the prompt
cache of every live conversation: the command says so, names the
sessions in the middle of a turn, and needs `--now` then.

To spend one account on chosen work without moving anybody else: `dispatcher
account hold NAME --for AGENT,AGENT 'WHY'` holds it for those agents only
(`trial` names every trial's agents), and `dispatcher account release --for
AGENT,AGENT` ends it. A request that account refuses is refused; none goes
to the other. `dispatch status` shows that account's standing apart.

Sessions bound to accounts (ADR 0088): each
session of a harness on one account for as long as its prompt cache lives,
placed by the accounts' last readings (accounts with a five-hour window
first) and moved only when the API refuses its account.
`egress.model.accounts.binding` is `off`, `shadow` or `live`; run shadow
first and read it.

- `shadow`: the meter works out where each session would be and records
  it, and every request still goes out on the account held. `dispatcher
  account` says the last day of it: where sessions would have been placed,
  what would have gone out on each account against what did, and the moves
  with the prompt cache each would have cost.
- `live` (with `mode: manual`): a session's requests go out on its account.
  Sessions at work when it begins stay on the account held, so going live
  costs no prompt cache; new ones are placed. A request the API refuses for
  a limit is sent again on the account its session moves to, and you are
  told in a line that the account rests. The account held is where requests
  with no session go, and `dispatcher account hold NAME 'WHY' --now` (the
  account held too) brings every session to NAME at once. `dispatcher
  account` says where things went.

An account the API refused rests for that limit until the reset the
refusal named, or until its own answer shows the limit allowed again; live,
an account that has rested an hour is asked once an hour, by a new
session's first message, which is sent again elsewhere if it is refused.
Live, the queue and the admission rule judge the account a new session is
placed on, not the one held.

An account that has extra usage is not refused past a limit: the API
answers, each answer saying rejected, and that is paid for apart from the
plan. Such an account rests as one refused, and the owner is told that it
is extra usage. Its sessions move where another account has room and stay
where none has. `egress.model.accounts.extraUsage` says what a new
session does when every account rests: `avoid` (the default: it goes to
an account the API refuses, and waits) or `use` (it goes to the one that
answers); or `compact`, which is `avoid` for new sessions and puts the
credits to a use: a standing agent's session whose prompt is over
`compactOver` tokens (200000) is kept on the account until its harness
has compacted, and moves small. The pod's watcher types `/compact` into
its window (never over a person's line; a person at the window is told
instead), a turn in flight is compacted at its end, and the session moves
as it is after `compactWithin` more requests (12) or `compactWait` (10m),
each of which is paid for. `dispatcher status` and `dispatcher plan` say
of each account whether it has extra usage and when it is in use, and
`dispatcher account` what became of each compaction.

`agent.autoCompactWindow` (tokens; unset by default) is the size at which
every agent's harness compacts a conversation by itself, given to it in
its pod's environment; an agent's own entry says otherwise for it. A
standing session has it from its pod's next start, and one over it then
compacts once at its first request.

A session that leaves an account past a limit is passed that account's
answers with the rejected standing made allowed (ADR 0088 says exactly
which headers): its harness would otherwise carry what one account said
of usage credits to the next. `scripts/check-compact.sh CONTEXT` tries
the whole of it in a trial with a real harness.

To show on the installation what a harness does with such a standing
there is the proof switch. Name the agent whose throwaway session may be
given a forged standing (none is named as shipped, and then nobody can
arm it):

```yaml
egress:
  model:
    accounts:
      proofAgents: [platform]
```

Then, as the owner or in a pod of that agent, with no deploy:

```
dispatcher account proof SESSION past       # the session's answers say: past the model's weekly limit, on credits
dispatcher account proof SESSION other      # ... say: room, and credits off
dispatcher account proof SESSION withheld   # ... the first, with the rejection withheld
dispatcher account proof                    # what is armed, for whom, until when
dispatcher account proof off                # undone at once
```

SESSION is the harness's own id of one session. The meter hears the word
at its next asking (15 s where a person holds the account), changes only
the standing's headers on that session's main requests from that agent's
pods, records each answer it changed (`dispatch log --type
model.proof.act`), and stops by itself an hour after the word. Start the
session with a harness home of its own (`CLAUDE_CONFIG_DIR`), so that
what it is told of credits is not read by the pod's other sessions.

`dispatcher account replay` puts the refusals the log holds through the
rule that tells a refusal, and ends each rest where the log's next answer
of that account shows the limit allowed. `scripts/check-binding.sh CONTEXT` tries both
modes in a trial.

The model's credential can be held at the proxy too (ADR 0050), by one
switch in the values:

    agent:
      modelCredential: proxy    # pod (as before), both, or proxy

- `pod`: every agent pod has the credential from `agent.modelSecret` in its
  environment, and calls to the model go through the proxy as a tunnel it
  cannot read. The chart renders exactly as before ADR 0050.
- `both`: a meter beside the proxy, in the dispatcher's image, puts the
  credential on every request to `egress.model.host`, and pods still hold
  it. For trying the proxy's way with nothing taken away.
- `proxy`: as `both`, and agent pods have a placeholder
  (`agent.modelPlaceholder`) in its place. The harness takes any value.

Going back is `pod` and a deploy; a pod made under `proxy` keeps the
placeholder until it is made again. The standing agent's pod is replaced
only by hand: it keeps whatever it had until `scripts/deploy.sh CONTEXT
agent restart NAME`.

The meter knows the caller by the pod's address, from the cluster (it may
read pods in the namespace, and reaches the cluster's API at
`agent.sandbox.api`, which the network policy needs where
`egress.closedTo` closes it). A request from an address that is no agent's
pod (no label `agent`, no `AGENT_NAME`) is refused with 403 and counted. A
header that claims another address is not believed, and nothing but the
proxy can ask the meter: it listens at a socket the two containers share,
on no address. What each agent's pod
used, by model and kind of token, is a line in the meter's log and a
`model.usage` event in the dispatcher's log, one for each pod and model when
the pod has been quiet for `egress.model.idle` (2m) or has been asking for
`egress.model.longest` (5m). Told to end (a deploy), the meter lets the
answers under way finish and sends everything it holds. To see it:

    kubectl --context CONTEXT -n NAMESPACE logs deploy/egress -c meter
    scripts/deploy.sh CONTEXT dispatch status      # by agent, and each run against it
    scripts/deploy.sh CONTEXT dispatch log --type model.usage --last 20

`dispatch status` sets each run's own `run.usage` against the proxy's
record of the pod it ran in, and shows both where they differ, with the
kind of difference it is. A run counts every call its harness's process
made (the count by model in the harness's last result: a subagent's calls
and those after an earlier result are in it) and says how it counted
(`basis`: `whole`; `results`, a harness with no count by model; `stream`,
a run cut short before a result, which counts what its stream had shown).
A difference that the way of counting explains is said as such (a run cut
short; a run recorded before 2026-11-27, which counted the last result's
own usage); `DISAGREES` is kept for one it does not: a run that counted
the whole and differs, or one that counted more than the proxy saw. The
proxy's record is the one to trust. Measured
2026-11-26: they agreed to the token, for a consolidation run and for each
trial request (the hourly reading reports a cost, not tokens). The model is reached only while the proxy and its meter are
up, and the proxy's pod restarts when the dispatcher's image changes.
`egress.model.shapes: true` logs the names of the headers, events and
fields of usage that pass, never their values: how the harness was looked
at when this was built.

Services you run on the cluster for your agents (a database, a cache) are
reached directly: name their namespaces under `agent.namespaces`, and every
agent pod may reach the pods there. Everything else still goes through the
proxy or does not go.

For what a task needs and you do not run, give agents a namespace of their
own (ADR 0037):

    agent:
      sandbox:
        namespace: sandbox
        api: {addresses: ["NODE-ADDRESS/32"], port: 6443}

`api.addresses` are the addresses behind the cluster's `kubernetes` service
(`kubectl get endpointslices -n default`). An agent then has a kubectl
context named `sandbox` and may run workloads and services there, within
`agent.sandbox.quota`; they are reached as `NAME.sandbox`. Pods there cannot
touch the node, and agents cannot change the namespace's own rules. They
reach the internet only with `agent.sandbox.internet: true`, and then
directly, without the proxy's credentials. Nothing cleans it up for you,
but everything made there names its maker (ADR 0130): the
label `made-by/pod-uid` and the annotations `made-by/user` and
`made-by/pod`, written by the API server from the credential that made it
(on a cluster that serves MutatingAdmissionPolicy v1, Kubernetes 1.36).
The dispatcher says whose each object is (`scripts/deploy.sh CONTEXT
dispatch log --type sandbox.owners`), and tells you once of what it has
seen with no owner for half an hour (`dispatcher.sandbox.unownedAfter`)
or was left by a task that finished over two hours ago
(`sandbox.orphan`), in one notice per pass with a line for each owner.
What a session left is told first to that session, or the session above
its task, with the command that removes it (`sandbox.leftover`), and to
you only where no session can take it, or an hour later
(`dispatcher.sandbox.ownerAfter`) if it is still there; what a trial's
dispatcher made stays the trial's maker's when its pod is replaced (ADR
0154). It deletes nothing. It watches the installation's own namespace too.

What you make by hand from your machine, there or in the sandbox (a
probe, a measurement), says so with the label `made-by/place`, naming
your machine's place (`dispatcher.host.place`, `host` unless you changed
it); it is then yours, and never told, for as long as the installation
has the place. A probe that is gone within the half hour is never told
either way. The check scripts label the pods they make so
(`DISPATCHER_PLACE`, else `host`); by hand:

    kubectl --context CONTEXT -n NAMESPACE run capacity-probe --restart=Never \
        --labels made-by/place=host --image IMAGE -- COMMAND

Only your own credentials may write the label: list their usernames, as
`kubectl auth whoami` gives them, in `dispatcher.host.users`
(`deploy/values/local.yaml` lists k3s's admin certificate,
`system:admin`). Anyone else's request (an agent's) that puts it on,
changes or drops it is refused in the installation's namespace, and in
the sandbox has it written empty, or as it was (ADR 0130 section 5).

A session finishing its task is
shown what its task left there; to keep something on purpose, annotate it
`sandbox/keep='WHY'`. After a deploy, `scripts/check-sandbox-makers.sh
sandbox` (from an agent's pod) checks the makers are written.

**A trial installation there** (ADR 0054): the session that builds the
platform can stand up a small copy of it in the sandbox from a checkout
(the dispatcher with its Postgres, the memory service on an empty library,
tokens of its own and no credential of the real installation's), try a
change against it, and take it down:

```sh
scripts/trial.sh sandbox up                  # build, make the secrets, apply; about half a minute
scripts/trial.sh sandbox check               # the services answer; a probe task runs through the dispatcher
scripts/trial.sh sandbox deploy dispatch status   # the deploy script against the trial
scripts/trial.sh sandbox list                # which trials are up, whose, since when, what of the quota each holds,
                                             # and the claims that belong to no trial that is up
scripts/trial.sh sandbox list --claims |     # the names of those nothing may still use, to remove
    xargs -r kubectl --context sandbox delete pvc
scripts/trial.sh sandbox down                # delete everything labelled with this session's trial; a few seconds
```

Several sessions' trials stand side by side in the one namespace. A trial
is named for the agent and session it is run from (or `TRIAL_NAME`;
`trial.sh sandbox name` says it), and its objects carry the name as a
prefix (`NAME-dispatcher`, `NAME-cmem-tokens`). `down` takes only the
session's own; `down NAME` takes another's. `up` refuses when the
namespace's quota has no room for the trial, and says what is up.

A trial's images go to the registry under one tag each
(`NAME-memory:trial`, `NAME-dispatcher:trial`, `NAME-agent:trial`), which
moves with every build; the trial runs them by digest. So the registry
holds one tagged image for each name, and every earlier build is untagged
there. Nothing in the sandbox may delete from a registry: whoever runs it
removes what is untagged, on a schedule of the machine's own. For the
reference registry that is `registry garbage-collect --delete-untagged
/etc/docker/registry/config.yml`, run while nothing pushes; the nodes let
go of images no container runs by themselves. A trial's name that is no
longer used leaves its last three images tagged: those are removed by
name (`NAME-*`), by hand or by the same job.

Trying a move from an older installation: `TRIAL_SOURCE=WORKTREE-OF-OLD
scripts/trial.sh sandbox up --old-secret`, then `scripts/trial.sh sandbox
up`. For the trial's dispatcher to start Jobs, set `agent.sandbox.trial:
true` (with `api.addresses`): it makes an account for it there with the
dispatcher's own rights, and lets it reach the cluster's API. Without it, a
trial dispatcher answers and starts nothing.

`egress.enabled: false` in the values takes the proxy and the policy out.

## Tools kept current on a volume

A command-line tool released as binaries on a code host, which an
installation would otherwise bake into its agent image, can be kept current
without a new image (ADR 0123). List it in the values:

    toolCache:
      tools:
        - name: TOOL
          repository: OWNER/NAME
          tag: "TOOL-v{version}"
          assets: {amd64: TOOL-linux-amd64, arm64: TOOL-linux-arm64}
          checksums: SHA256SUMS
          smoke: [--version]
          minAge: 1h

Where the repository is private, the egress proxy holds the code host's
API credential (`egress.credentials`, the API's host); the job holds none.
A job with no model takes each release within the hour, checks it against
the same release's checksum file and runs the smoke test before any agent
sees it; agents' pods mount the volume read-only and run the tool by its
name, the image's own copy until the first run.

    scripts/deploy.sh CONTEXT tools run    # run the job now (a deploy also runs it once)
    scripts/deploy.sh CONTEXT tools log    # what each kept run did, a line per tool

To go back to a version: set `pin: "VERSION"` on the tool and deploy. That
restarts nothing, and the run at the end of the deploy moves current back
(from the volume, without the code host, when it is one of the five kept).
Delete the pin to follow the newest again. A release with a wrong high
version stays current (current never goes down by itself): name it in
`skip: ["VERSION"]` and current goes down to the newest that is not
skipped. Changing a tool's repository or asset fetches a version already on
the volume again from the new source. A repository renamed or moved on the
code host fails the tool's run (its line in the log: "the asset's address
... is not under" the old repository's): the job takes assets only from
the repository it names, so set `repository` to the new name.

With a tool listed the dispatcher's Job policy (`dispatcher.jobPolicy`) is
on whatever that says: it holds every Job to mounting the volume
read-only, and the tool cache's own Job to exactly what its template makes
(its steps, its pod's labels, `podLabels` included, which may then not
name an `agent`, its seccomp profile and DNS).
Size the volume for `keep` versions of each tool, and `toolCache.stageMiB`
(2048) for one run's downloads together.

The first deploy that lists a tool restarts the dispatcher, whose
schedules gain the job, and nothing else; it changes the Job policy (or
makes it, where it was not on). Agents' templates gain the
volume: the next Jobs and sessions mount it, and a standing agent mounts it
when it is next restarted (`scripts/deploy.sh CONTEXT agent restart NAME`);
until then it runs the image's copy. A deploy that changes only a tool's
pin, skip, minAge or keep changes the job and the Job policy alone; one that adds a tool changes
agents' templates too (the names they are told), and restarts nothing.

## Build slots for the node

`agent.buildSlots` (ADR 0133): `count` heavy commands (2; 0
for none) run at once on each node, whichever agents' pods they are in.
The agent image's wrapper of `go`, `npm`, `npx`, `pnpm`, `pnpx`, `yarn`,
`turbo`, `tsc`, `jest` and `vitest` is first on PATH in every agent's pod
where it is set, and takes a slot from the dispatcher for a heavy one;
`scripts/test.sh` takes one for its whole run. `mode` (`record` as
shipped) is the mode where the owner has set none: `on`, a heavy command
waits for its slot; `record`, nothing waits and each command's end records
the wait it would have had; `off`, nothing is counted. The owner changes
it at run time, read at the next ask of every pod, with no deploy or
restart: `dispatcher slots mode on` (or `record`, `off`, `default` for the
values' again). `lease` (90s) is how soon a killed pod's slot is free (the
dispatcher's own outage does not count), `maxHold` (2h) how long a hold is
before it is recorded and shown as too long, `unreachable` (30s) how long
a first ask waits, in mode `on`, for a dispatcher that does not answer
before the command runs without a slot (in the other modes 2s; a refused
connection not at all), `outage` (10m) how long a command that has its place
waits through the dispatcher's outage before it runs without one (by its
place, a minute apart), and `nodeHeapMiB` (3072) Node's heap for a heavy
command whose environment sets none. See who holds and who waits, the
mode, and a line a day (runs, waits p50/p95/longest, runs without a slot,
the longest hold) with `dispatcher slots` in an agent's pod, or
`scripts/deploy.sh CONTEXT dispatch status`; the records are `slot.*` in
the log.

The first deploy with slots moves the dispatcher's database to schema 7
(a table of leases; an older dispatcher build will not start on it),
restarts the dispatcher, and changes every agent's template (five
variables): the next Jobs and sessions take slots (in mode record: are
counted). A standing agent takes
them once it is restarted with the new image (`scripts/deploy.sh CONTEXT
agent restart NAME`); until then its commands run as before.

## The warm image

An agent's job used to spend half a minute or more installing the harness,
because its home is new each time. With `agent.warm.enabled`, a job of the
installation's own makes a warm image instead: the agent image with the
harness added as one layer, outside the home, in the installation's own
registry (ADR 0041). Agents' jobs, the dreamer and resumed conversations
start from its tag, and link that copy where the installer would have put it
in well under a second. Every pod runs the image's copy (ADR
0173): the warm build's, else the agent image's own; a
standing agent's home that kept a copy of its own is pointed at the
image's at its next start, and a harness linked so does not update
itself. Only an image with no copy at all has it installed at the start.

    scripts/deploy.sh CONTEXT warm run     # make it now, if the channel or the agent image changed
    scripts/deploy.sh CONTEXT warm log     # one line from each kept run: when, the version, rebuilt or not, how long

The job runs every twelve hours (`agent.warm.schedule`) and at the end of a
deploy, which first points the tag at the agent image it built. A run
asks the channel for its version (`HARNESS_CHANNEL`, stable by default) and
rebuilds only when that or the agent image changed. With
`agent.harness.minimumVersion` set and the channel behind it, it builds the
minimum instead (the installer given that version), until the channel
passes it; its line then says `minimum=`, and `fallback=VERSION` where the
agent image's own copy is older than what it built. A failed install is
tried twice more, a while apart. With a channel the installer refuses
(agent-env's `agent_harness_channel_refused`; set in `agent.env`, since
this job does not see an agent's own `env`), it installs nothing and
succeeds: a warm build on the current agent image stays, and a tag on
another gives way to the agent image itself, whose copy pods then start
on. `AGENT_HARNESS_INSTALL_SECONDS` no longer stops it (ADR
0173): no pod's start waits on its download. It adds the layer with
`crane`, under the same pod security as every agent, and deletes builds
beyond the newest three where the registry lets it.

The registry is the one the agent image is in, unless
`agent.warm.repository` names another. Where the job reaches it otherwise
than the nodes do, `agent.warm.pushRegistry` is its host as the job sees it,
`registryCIDR` and `registryPort` open it in the job's network policy, and
`insecure` allows plain HTTP. A registry on a node's own loopback, as on the
local cluster, needs to answer on an address of the node's that pods reach
too; until it does, the job fails, says so, and agents start from the agent
image and install the harness.

A registry that takes writes to these images only with a key: set
`agent.warm.credential: basic`, and put the user and the key in the secret
`agent.warm.secret` names (`registry` unless set), from a pipe:

    printf %s USER | scripts/deploy.sh CONTEXT secret registry username
    PROGRAM-THAT-PRINTS-THE-KEY | scripts/deploy.sh CONTEXT secret registry password

The deploy's own pushes are made by the machine's container tool, which is
given the key by whatever the machine uses for that; the script holds none.
Agents are given no key: what they build goes to repositories of their own.

To vet a new harness version before pods get it (ADR 0176),
set `agent.harness.vetting.enabled: true`, `agent: NAME` (a lifecycle agent
whose sessions can run trials: a checkout, the sandbox's context) and
`repository:` (the platform's repository, which its session checks out at
the deployed commit); `egress.model.trials` must be on (the render
fails without it, unless the rows are only `smoke`), and the model parts
of the rows run on the trials' cheapest model. A new version then waits on
the candidate tag until its vetting passes, and a deploy no longer points
the warm tag at the new agent image first: pods keep the promoted version
until the warm job at the deploy's end builds it on the new image; what the dispatcher keeps of
it is read with `scripts/deploy.sh CONTEXT dispatch harness show`, and
promoted or held by hand with `dispatch harness promote|hold VERSION
'WHY'`. Standing agents start from the warm tag too, at their next
restart.

## The dispatcher

The dispatcher (ADR 0042) starts agents' runs as Jobs and records in its log
how every Job in the namespace ended, whoever started it: a CronJob, the
dispatcher, or a person. These run its client, built from this checkout,
on this machine, as the owner (ADR 0051): with the token in
`.local/dispatcher-owner.token`, which the deploy makes and which is the
only copy (the cluster holds its SHA-256). They reach the service at its
LoadBalancer where it answers here (the local cluster's port 8379), and
otherwise through a port forwarded for the length of the command:

```sh
scripts/deploy.sh devvm dispatch status            # running, pending and why, the last runs
scripts/deploy.sh devvm dispatch status TASK       # one task
scripts/deploy.sh devvm dispatch log               # the last 50 records of the log
scripts/deploy.sh devvm dispatch log --type job.ended --last 20
scripts/deploy.sh devvm dispatch log --after 120   # what came after record 120
scripts/deploy.sh devvm dispatch submit dreamer    # a run of the CronJob `dreamer`, now
scripts/deploy.sh devvm dispatch submit agent-NAME my-run-1 --priority 5 --timeout 2h \
    --env TASK_NOTE=value --arg --flag
```

A task's class is the name of a CronJob in the namespace; its Job is made
from that CronJob's job template, named for the attempt (`my-run-1-1`), with
`TASK_ID`, `TASK_ATTEMPT` and `TASK_CLASS` in its environment. `--env` adds
variables whose names start with `TASK_`, `--arg` arguments after the
template's own; nothing else about the Job can be changed. The dispatcher
runs `dispatcher.maxRunning` tasks at once (one), highest priority first;
`status` says why a task waits. A CronJob's own schedule is untouched: the
scheduled agents still run from their CronJobs, and their runs are in the
log as `job.ended` events with `started_by: cronjob`.

Its log keeps a finished task and its events for `dispatcher.retention`
(30 days), and events that belong to no task, such as every Job's end, for
`dispatcher.retentionUnowned` (180 days).

**Its database** is the dispatcher's alone; only its pod can reach it. Where
the installation has a managed Postgres, set `dispatcher.database.host` (and
`port`, `name`, `user`, `sslmode`) and put its password in the cluster:
`... | scripts/deploy.sh CONTEXT secret dispatcher-db password`. The chart
then runs none, and the nightly backup does not copy it: that database's
own backups do.

**Its backup.** Where the chart runs the database and `backup.enabled` is
set, the nightly job copies its dump as `dispatcher` beside the library;
`scripts/deploy.sh CONTEXT copy dispatcher > dispatcher.sql` fetches the
latest. By hand:

```sh
scripts/deploy.sh devvm dispatch dump > dispatcher.sql
scripts/deploy.sh devvm dispatch restore dispatcher.sql
```

`restore` stops the service, renames the database in place to
`dispatcher_replaced_TIME` (never dropped), loads the dump into a new one,
and starts the service on it. Drop the old one when the restored one has
been looked at: `kubectl --context CONTEXT -n carman exec dispatcher-db-0 --
psql -U dispatcher -d postgres -c 'DROP DATABASE "dispatcher_replaced_TIME"'`.

**The owner's token** (ADR 0051) is on this machine only, in
`.local/dispatcher-owner.token`; keep a copy where the owner keeps
credentials. A message sent with it is the owner's word to every session.
The first deploy makes it. A deploy of an installation whose secret still
holds the token in the clear (from before ADR 0051) makes a new one, writes
it there, replaces the secret with one holding its hash and the other tokens
as they were, and restarts the dispatcher; the old token stops working. A
deploy that finds no token here, or one the cluster does not know, says so.
To make a new one (whoever may deploy may do this):

```sh
scripts/deploy.sh devvm dispatch owner-token new
```

`dispatch owner-token back` puts it on the cluster again, for going back to
a commit from before ADR 0051 (`deploy/RECOVERY.md`).

**Schedules** (ADR 0043). The dispatcher starts on time what the values
list: `dispatcher.schedules` (name, class, a five-field cron expression,
`timeZone`, `startWithin`, `timeout`, `priority`), every agent with
`dispatched: true` (on its `schedule`, in UTC), and the hourly usage
reading. A class it schedules must be a suspended CronJob, used as a
template only; `dispatched: true` renders the agent's CronJob suspended
whatever else its entry says, and the dispatcher refuses to start one that
someone has unsuspended. A schedule taken out of the values is removed when
the service starts. The scheduled agents of this chart (dreamer, backup,
warm image, any agent without `dispatched`) stay on their CronJobs.

**What did not happen.** For every CronJob it does not start, the service
expects a Job at each tick, if the CronJob was not suspended when it last
looked, within the CronJob's own catch-up (`startingDeadlineSeconds`) and
`dispatcher.expect.grace` (an hour) beyond it; the annotation
`dispatcher/grace` on a CronJob gives its own. A tick with no Job for it,
or for a later tick within that time, is recorded once as `run.missed`.

**Notices.** A failed Job, a `run.missed`, a task that did not start in
time (`task.not-started`) or ran too long (`task.overran`), and a schedule
that skipped ticks (`schedule.missed`) each give one notice: a task of
class `notify` (the CronJob `notify`, which runs the installation's
`notify-owner` with the words from the task), saying what, when, and the
command to look with. **Rebuild the owner's client before deploying
these notices.** With `dispatcher.notices.shortAnswers: true` (the default)
the commands below work from any directory. Set it to false to keep the
checkout and cluster commands. Notices are off until `dispatcher.notices.enabled` is
set; until then each is recorded as `notice.withheld` with its words:

```sh
scripts/deploy.sh devvm dispatch log --type notice.withheld
```

A program that tells the owner of its own failure says so with the
annotation `dispatcher/notifies-owner: "true"` on its job template; its
failure is then told only if it was killed before it could tell. A notice
that fails is in the service's log, and is not itself told.

Every notice is in the log with who or what raised it and why (ADR
0096): one handed on as `notice.sent`, naming the
sender of a message to the owner or, for a message the dispatcher sent of
its own (an account that rests, a session cut again and again), the event
behind it; and every call of `notify-owner` an agent or a job made itself
as `notice.called`, with the caller as its token says, the task and the
command's exit code (the caller's word, past who it is). The owner lists
them all; agents in `dispatcher.readers` list them with who raised each
and why, and the words only of their own agent's notices and of the
dispatcher's about its own log. Readers the owner also names in
`dispatcher.noticeReaders` (empty as shipped; ADR 0134)
read every notice's words and the whole of each message sent to the
owner (`dispatcher log --type message.sent`): those can be any agent's
words to him, so name only an agent trusted with all of them:

```sh
scripts/deploy.sh devvm dispatch notices [--last 50]   # or, in a reader's pod: dispatcher notices
```

**Maintenance windows** (ADR 0135). Before a planned
stop (a deploy, the VM stopped to change it), the owner or his machine's
session opens a window, and closes it once it has seen the installation
come back:

```sh
scripts/deploy.sh devvm dispatch maintenance open 'the VM is given 8 CPUs' --expected 10m
# ... the stop, and the resumption, watched ...
scripts/deploy.sh devvm dispatch maintenance close 'every session pod is running again'
scripts/deploy.sh devvm dispatch maintenance show 1   # what it held, and what came back
```

(`dispatcher maintenance ...` in a session on his machine, by the host's
token; an agent in the cluster may only `show`.) While it is open, a
failure a stop explains (a Job or pod ended, a task's end not heard, a
reading not taken, a missed run) is recorded as always and its notice
held, as `notice.withheld` with the window; nothing else is held. At its
end, one notice says what failed, what came back as the dispatcher
checked, and what has not; what has not 15 minutes after the end is told
then as usual. One at a time, 30 minutes at most (it ends then whatever
happens, and is never extended), an hour between windows, three a day.
`carman top` shows an open one.

**Usage** (ADR 0043, 0052). `agent-usage`, every hour at :07, asks each
model due for one word and records the plan's windows as the harness
reports them (`usage.observed`, one for each model). The models are every
one the values name (each agent's ladder, the dreamer's, the reading's own
`usage.model`), with `usage.addModels` and less `usage.skipModels`; the
reading's own model is read every hour, the others every
`usage.everyHours` (6) or as `usage.everyHoursFor` says. A plan can limit
one model on its own, and a call refused for a limit is recorded as that
model's reading, with the limit, its reset and the harness's words. A
model's reading failing does not stop the others. At list price a
reading costs about $0.0015 on the cheapest model and $0.03 to $0.12 on
the others; with the dreamer's ladder of three, about $0.88 a day. Where
the proxy holds several accounts for the model
(`egress.model.accounts.enabled`), each is read: a model that is due is
asked once for each account, less those the proxy read on that account
within the period, so at most that cost for each account; the job names
the account in a header the meter follows for its pods alone (ADR 0088).
`dispatch status` shows each account's reading with its age. Every
routine run records its cost, models, attempts and tokens (`run.usage`).
`dispatch status` begins with them:

```text
usage, as read 12m ago (2026-11-27 07:00 UTC):
  the five-hour window     0%, resets 2026-11-27 10:00 UTC (in 2h48m)
  the seven-day window    70%, resets 2026-11-27 20:00 UTC (in 12h48m)
  models, most constrained first:
    claude-fable-5-2   REFUSED: seven_day_overage_included, until 2026-11-27 18:00 UTC (in 10h48m); "You've hit your limit …" (read 2h0m ago)
    claude-opus-5-5    allowed; its own limit: seven-day-opus 45%, resets 2026-11-27 20:00 UTC (read 3h0m ago)
    claude-haiku-5-5   allowed (read 12m ago)
    claude-sonnet-5-5  allowed (read 30h0m ago, OLD: it is read every 6h0m0s)
  runs, last five hours: $0.00: no runs
  runs, last seven days: $1.84: dreamer $1.84 (6 runs)
```

**Deferring what can wait** (`dispatcher.admission`, off): a task below
`below` in priority is held while a window is at `above` or more and has not
reset; `status` says why. A reading older than `maxAge` admits. A task
whose class's ladder starts with a model refused until a time to come is
held until then, whatever its priority; a refusal stands until its reset.

What it does not do yet: cancel or delete a Job, hold the agents still on
their CronJobs, or let the owner answer a notice where it arrives.

### Messages

Sessions, agents by name and the owner write to each other through the
dispatcher (ADR 0045). As the owner, from the laptop:

```
scripts/deploy.sh CONTEXT dispatch peers                  who can be written to, and whether each is busy, idle or not running
scripts/deploy.sh CONTEXT dispatch send AGENT/SESSION 'TEXT'   to a session by its name; AGENT alone starts a new conversation
scripts/deploy.sh CONTEXT dispatch inbox [--read]         what agents wrote to the owner (notices of them are withheld while notices are off)
scripts/deploy.sh CONTEXT dispatch reply ID 'TEXT'        answer one
scripts/deploy.sh CONTEXT dispatch send --at 15:40 TO 'TEXT'   sent at that time (UTC, or 90m from now); dispatch timed lists them, timed cancel ID cancels
scripts/deploy.sh CONTEXT dispatch message ID             what became of a message: delivered, how and where, read, answered
```

An agent does the same in its shell with `dispatcher ...`. Its pod has a
token the cluster makes for it for the dispatcher
(`/var/run/secrets/dispatcher/token`), which says which agent it is; the
shared agent token cannot message. The harness's hooks (in the agent
image's settings) carry a message into a running session: with the next
tool results, at the end of its turn, or by waking it when idle. A message
for a session that is not running, or for an agent by name, is a task
`message/ID` of that agent's CronJob; it waits for the running limit like
any task, and `dispatch message ID` says why. Since 2026-11-25 that
task may run as long as the agent's Job (`deadlineSeconds`) plus ten
minutes, thirty minutes where there is none, and records its cost
(`run.usage`, routine `message`). Messages are kept
`dispatcher.messages.retention` (30 days).

Who may write to an agent (ADR 0047): the owner, the agent's own sessions,
and a session answering a message it was sent; another agent only if the
agent's entry lists it:

```yaml
agents:
  - name: builder
    writtenBy: [desk]      # desk may write to builder and its sessions
```

**Since 2026-11-25 this is the default for every agent**: with no
`writtenBy`, one agent can no longer start a run of another or write to its
sessions; such a message is refused at sending, with who may write to that
agent, and recorded as `message.refused`. `dispatcher peers` marks what the
caller may not write to. A `writtenBy` that names no agent of the values
fails the render.

Going to a session from the owner's machine, from any directory (ADR
0057): the `carman` program (`nix build .#carman`), with `CARMAN_CONTEXT`
set to the cluster's kubectl context and the dispatcher's address and the
machine's token as the `dispatcher` client has them (`CARMAN_NAMESPACE`,
`CARMAN_KUBECTL` and `CARMAN_CHECKOUT` when they differ or are wanted):

```sh
carman go                    # pick one: those waiting on you first
carman go --list             # the same list, printed
carman go desk/paris-vpn     # by name; or a name alone, or the start of an id
carman go --keep NAME        # attach again after a dropped connection or a pod's restart, until it is left
carman go --new NAME --in desk --dir project --model MODEL   # open a new session there and go to it
```

A job's kept conversation that is open in a pod (`agent resume` below
made one) is gone to there, with that pod's own tmux and its prefix, and
no other pod is made; one that is open nowhere is opened by the
checkout's script, which needs `CARMAN_CHECKOUT`. With `--keep`, a pod
that has restarted is gone to again for five minutes, until it has the
session's window again. When going to a session fails, the reason stays
on the screen until a key is pressed, so that a window made for the
command does not close on it.

`--new` opens the session with `agent-open` in the standing agent's pod, so
the pod remembers it and opens it again when it restarts. `--in` is not
needed with one standing agent; `--dir` is a directory in the pod (`~/work`
unless given; one that is not absolute is under `~/work`); `--model` is the
session's model, the pod's own unless given. A name that is taken in that
pod is refused: `carman go NAME` goes to that one. To end a session for
good, `/exit` in it and then `exit` in the shell it leaves: its window
closes and the pod no longer opens it again (its conversation is kept).

A session closed that way stays in the list as `closed, opens again when
gone to`, and `carman go NAME` opens it again in its pod, on the same
conversation and in the directory it was held in, and shows it; the pod
remembers it again. It comes back on the pod's model, whatever `--model`
it was first opened with. If the pod cannot open it (its conversation or
its directory is no longer there), it says why and how to do it by hand,
and `--keep` does not try again.

`carman top` is a live screen of the installation: the sessions (those
that need you marked), what runs, the queue, the accounts and their
windows, the spend by agent, and the pods with their CPU and memory
against their limits. It changes nothing. `q` quits, tab or `1` to `6`
change the pane, `j` and `k` move, and enter on a session goes to it and
comes back when you leave it. `carman top --once` prints every pane once.
It reads as the owner (`CARMAN_OWNER_TOKEN_FILE`); set `CARMAN_SANDBOX` to
the sandbox's namespace to see its pods beside the installation's, and
without a metrics API in the cluster the pane says so.

The same program has the views you would otherwise read from the checkout,
and your inbox:

```sh
carman status                # the model's usage, what runs and ran, usage by agent (dispatch status)
carman plan                  # which account to hold and why (dispatch plan)
carman queue                 # the lifecycle's tasks as trees, if any agent runs under it; then the priorities
                             # and what waits, runs and is done (dispatch task list --items)
carman queue add 'WHAT'      # add to it, under the default priority (--in NAME for another; --hard, --model M, --first)
carman queue drop ID         # not to be done; `first ID` puts it first, `again ID` lets a failed one wait again
carman inbox                 # what is unread for you, with each message's first lines
carman inbox --read          # the same, and mark all of it read
carman read MESSAGE-ID       # mark one read
carman show MESSAGE-ID       # read it in full, even if already marked read
carman reply MESSAGE-ID 'TEXT'
carman why NUMBER            # exact log record from a notice, including any saved log tail
carman why EVENT-TYPE        # ten latest records of this type
carman why pod/NAME          # a direct routine notice, while the pod is kept
carman show task ID          # lifecycle task and sessions
carman show maintenance ID   # window and what came back
carman show notices
carman show improvements
```

Where an agent's entry says `lifecycle: sessions` (ADR
0099, proposed; off as shipped), its work is tasks, and
`carman queue` begins with them: each tree with its state, what it waits
on, its age, its latest session's tier, children finished of all, tokens
and progress, an escalated, failed or stalled one first. You give one from
a checkout with `scripts/deploy.sh CONTEXT dispatch task create 'TITLE'
--done 'HOW IT IS KNOWN DONE' --agent NAME [--brief -] [--budget 2M]
[--deadline 6h] [--scope repo:github.com/acme/billing]` (the repository
its sessions' memory is about, over the agent's `scope:`; its children
take it), read one with `dispatch task show ID`, and cancel one
with `dispatch task cancel ID 'WHY'`. A child a session made is yours to
take with `dispatch task settle ID hand`, or to cancel with `settle ID
cancel`; a child left when its parent finished is cancelled ten minutes
later. An agent whose entry says `addsItems: N` may give top-level tasks
too, N a day, on your behalf, and each says so.

What sessions may make is bounded, for you and them alike: a task has at
most `sessions.maxChildren` children (10; every child it ever had counts,
cancelled ones too; past it a child is refused with how to go on, and you,
or the parent's session up to its own, raise one task's with `dispatch
task extend ID --children N`),
and an agent at most `sessions.maxLive` sessions with a pod at once (5,
running or held; a suspended session holds none, and a child's counts for
its agent; `maxLive` on an agent's entry gives that agent its own, sized
as in docs/capacity.md). Past that a new task is recorded and waits (`waiting for room:
...` in `carman queue`), and starts, oldest first, within a minute of a
place freeing; a wake for one of its sessions waits to start in the
dispatcher (`dispatch status` shows why). Neither is refused, a message
to the agent neither, and the session is told at its start how long it
waited (for room, or for one of the `sessions.maxRunning` places). A task made of a message to the agent
has a budget of `sessions.messageBudget` weighted tokens (20M) unless the
message gives one. A message for a session whose task finished is a
follow-up (ADR 0101): the session is resumed to answer and the
task stays finished, each follow-up spending at most
`sessions.followUpBudget` weighted tokens (5M) before the dispatcher
stops it, charged to the asking session's task when a session of an open
task asks, and to no open tree otherwise; another agent's answer does not
start one. `dispatch task show
ID` lists a task's follow-ups with who asked and what each used. Nothing
reopens a task: new work on a finished one is a new task that follows it
(`dispatch task create 'TITLE' --agent A --follows ID --done '...'`). Each task may start
`sessions.hardChildren` children on the strongest model (1; none for a
task on it already) to make a decision its session could not after
gathering data (`dispatcher task create 'DECIDE: ...' --decide
--brief-file FILE`): that child decides, or escalates to you, and you are
told, with how to answer it. More come from `hardChildren: N` on the
agent's entry (N in any 24 hours beyond each task's own; yours are not
counted) or from you (`dispatch task extend ID --strongest N`); past
them, naming the strongest model is refused, and a child that names no
model takes the agent's own rather than its parent's, its record saying
so (`model_not_inherited`). A pod of such an agent acts, in messages and
on tasks, only as the session it was made for.

What happens when work reaches a budget or a deadline (ADR
0102): at `sessions.warnAt` (80%) the session is told what
is left and to plan to finish or ask; at the limit it gets one wrap-up
turn (commit, push, and a hand-over with its status and what more it
needs), cut only if still in a turn `sessions.handover.cutAfter` (10
minutes) after it began. A child's limit goes to its parent's session,
which gives more from its own remainder (`dispatcher task extend`); you
are told only of a top-level task's, once, with that status, and give
more with `dispatch task extend ID --budget N` (or `--deadline`). A
session asks for more itself with `dispatcher task ask ID --budget N
'WHY'`, which reaches its parent's session, or you for a top-level task.

Each such task's session runs in pods of its own, one at a time, on a
volume of its own (`session-ID`), from the agent's CronJob, which the chart
then suspends: such an agent has no schedule and is not interactive. Its
pod ends `sessions.grace` (90 s) after a turn with nothing for it and
comes back for a message, a timer, a child's end or a registered command's
exit (`dispatcher run --detach --timeout T -- CMD` in the session). A pod
takes `sessions.resources` (400 MB asked, the harness and a little; 3 GB
at most, for the tools a turn runs) unless the agent's entry gives its
own, and `sessions.cache.storage` gives every session's pod a shared
volume of build caches (`ReadWriteOnce` as shipped, which holds the
sessions' pods to one node; `sessions.cache.accessMode: ReadWriteMany`
with a class that gives it, on more than one). The sessions' pods are
counted apart from `dispatcher.maxRunning`: `sessions.maxRunning` (6) of
them run or start at once, so a pod that lives for hours (held by a
registered command, or waiting for its volume) takes no place of the
other work; a wake to compact goes ahead of the others among them, and
the reserve of `dispatcher.reserve` leaves them alone.

The dispatcher keeps a task going by itself: a task left with no session
(it stopped between recording the task and starting it) is begun after
five minutes; a first pod that never came is started again once its start
has ended; a session whose turn failed (an error of the model's API, or
its pod ended in the turn) is sent a message saying so, which wakes it,
after 2, 8 and 32 minutes; 32 minutes after the third the task is
escalated to you (`dispatch task state ID open` gives it three tries
more); one stopped at the plan's usage limit is woken after the reset.
Cancelling a task, or finishing one yourself, ends its sessions' pods at
once (the pods are deleted; their Jobs then end of themselves); a session that finishes its own
task ends its pod when that turn is over. A message to such an agent is
made a task once, by its id, however often it is routed. What goes on
record of a command line (a registered command's, a process the gate saw)
is 200 characters at most; a registered command's exit tells the session
the last 20 lines of its output.

**A new right**: with any
such agent the dispatcher's Role in its namespace gains
`persistentvolumeclaims` get, list, create and delete, and delete on Jobs
and pods (the ended ones on a volume it removes); the sandbox's
`trial-dispatcher` Role gains the same. Deploying with such an agent
grants it. It reaches every PVC, pod and Job of the namespace (the
library's volume and the dispatcher's database volume too): Kubernetes'
roles cannot name objects made later, and only the dispatcher's code keeps
it to the sessions' own: it reads each object before deleting it, refuses
one not labelled as a session's (`lifecycle=session` or `volume-job`), on
record, and deletes only the object it read (by its uid). `sessions.volume.madeElsewhere` is for a trial whose dispatcher
has not been given it yet (the check makes the volume); leave it off in an
installation.

These are asked as the owner: set `CARMAN_OWNER_TOKEN_FILE` to the file
that holds the owner's token (`.local/dispatcher-owner.token` of the
checkout that deployed). Only `queue` works without it, with the machine's
token. `status`, `plan`, `show` and `queue` run the dispatcher's client: the Nix
package has its own built in; otherwise `dispatcher` has to be on PATH, or
`CARMAN_DISPATCHER` name it. Going to a session with `carman go` marks what
that session sent you as read, so the list's "unread for you" clears when
you have looked; without the owner's token it says that it could not.

An agent may add to the list too where its entry says so: `addsItems: 10`
on an agent in `agents` lets it run `dispatcher priority add NAME 'WHAT'`
in its pod ten times in any 24 hours, under a priority you set, after
your own items (it cannot put one first). No agent may unless its entry
says so. An item for the strongest model (`--hard`, or `--model` naming
the queue's strongest) needs `addsHardItems: N` as well, a part of
`addsItems`, and counts against both; unset, the agent adds none. The list shows such an item as `added by agent NAME (session
ID), on the owner's behalf`, and the queue sends it saying who added it,
so the session that takes it reads it as that agent's request, not as
your word. The agent may drop an item it added while it waits; moving,
putting back and dropping the rest stay yours.

The list begins with how many sessions need you. One needs you when it
has unread messages for you, or when it finished a turn since you last
went to it: `idle, finished 07:25, not seen`, against `idle, seen`. Going
to a session records that you looked; that needs the owner's token, like
marking read.

In the pod each attach is a view of its own of that one session's window,
with no status line and no prefix key, so it sits in a window of your own
tmux as if it ran there; two windows can show two sessions of one pod. It
is left by closing your window, or by ending the session. `agent attach
NAME` still attaches to the pod's whole tmux.

A standing agent's sessions (ADR 0053): `agent-session` starts
`dispatcher attend` in the pod (its log is `/tmp/agent-attend.log`). A
session whose harness process has gone (killed, out of memory, its window
closed) is shown as not running within about twenty seconds, and a message
to a session `agent-open` remembers opens it again in its window, on its
conversation, so that a person who attaches sees it. A session that was
forgotten is not opened: the message waits, and `dispatch message ID` says
why. The watcher knows a harness by the record its `SessionStart` hook
writes in `/tmp/agent-harness/`; a harness started before that hook gets
no verdict until it starts again. A message that a wake handed a harness
as it died is delivered a second time, to the session opened again, which
is told so; `dispatch message ID` shows `message.undelivered` between the
two deliveries.

To try it in a standing pod (after a deploy of the dispatcher and the
agent image with it, and the pod restarted):

```
pgrep -af 'dispatcher attend'                    # the watcher runs
agent-open trial-attend ~/work                   # a named session in a window of its own
ls /tmp/agent-harness/                           # its record, named by its session id
dispatcher peers | grep trial-attend             # idle
kill -9 "$(cut -d' ' -f1 /tmp/agent-harness/ID)" # its harness dies; the window keeps a shell
tail -f /tmp/agent-attend.log                    # within ~20 s: "its harness has gone"
dispatcher send AGENT/trial-attend 'say hello'   # "not open; the agent's pod opens it again"
dispatcher message MESSAGE-ID                    # within ~10 s: delivered (start)
agent-open --forget trial-attend                 # then /exit in its window, and send again:
dispatcher message MESSAGE-ID                    # waits: "not remembered in pod ..."
tmux kill-window -t main:=trial-attend
```

### A harness an agent starts itself

An agent that starts a harness of its own, to try something, gets the
image's hooks in it too: they are in the harness's user settings
(`~/.claude/settings.json`, written by `agent-env`). The memory hook would
read and write the installation's memory, or call a stand-in `cmem` on the
trial's `PATH`; the dispatcher's would register the child as a session of
the agent. Start it with the hooks off:

```
CMEM_HOOK=off claude -p 'PROMPT'                       # every hook the image installs: memory and messages
DISPATCHER_HOOK=off claude -p 'PROMPT'                 # only the dispatcher's
claude --setting-sources project,local -p 'PROMPT'     # none of the user settings: no hooks, no permissions, no env
```

`child-harness MODEL 'PROMPT' [ARGS...]` (in the image) does all of this:
`claude -p` on MODEL (`default`: the pod's) with every hook off, none of
its parent's session variables, and the placeholder below where the proxy
holds the credential; `-` for the prompt reads it from standard input.
Sessions in a pod are told of it when they start.

Such a harness has **no model credential** of its own: the harness removes
`CLAUDE_CODE_OAUTH_TOKEN`, with the other model credentials it knows, from
the environment of every command it runs. Where the proxy holds the
model's credential (`agent.modelCredential: proxy`, ADR 0050) a child
harness needs only a placeholder, any value, and is counted as its pod's
agent:

```
CLAUDE_CODE_OAUTH_TOKEN=held-by-the-egress-proxy CMEM_HOOK=off claude -p 'PROMPT'
```

Under `pod` the pod's credential is in its first process's environment
and a trial that needs a model does not run from inside a run.

 (`scripts/deploy.sh CONTEXT agent restart NAME`); the dreamer
has none yet.

## Agents beyond the dreamer

An agent is a routine run in the agent image with what it needs to work
outside memory. Each is an entry under `agents` in the values and becomes a
CronJob `agent-NAME`; one with no schedule runs only when asked. Which
agents an installation has, the hosts its proxy holds credentials for, and
the cloud identity its agents take are the installation's own business:
they go in `.local/values.yaml`, which is git-ignored and which the deploy
script adds to the values when it is there.

    scripts/deploy.sh CONTEXT agent run NAME                    # run it once and show its report
    scripts/deploy.sh CONTEXT agent log NAME

An installation's own routines are `.local/routines/NAME.md` and its own
commands for agents the files of `.local/tools/` (ADR
0086). **A deploy
publishes them**: after it, the cluster's routines and commands are the
ones in those two directories as they are on your machine, committed or
not (as the values are; where the definition is a git repository, what it
ignores is not published). It prints a line for each file it put there or
took away and nothing when none differs:

    the cluster holds routine review (changed, not committed)
    agents have the command lookup (new)
    agents no longer have the command old-one: the definition has none

A routine or command in the cluster that the directory no longer has is
taken away; a routine of the image's own name is then the image's again.
So a file in `tools/` is on every agent's PATH: keep what is for your own
machine elsewhere. A deploy stops before it builds or changes anything
when an agent's entry names a routine that neither `.local/routines` nor
the agent image has. Where the installation has no `routines` or `tools`
directory, the cluster's are left as they are, and it says so.

No pod is restarted for this. A job that starts after the deploy has the
new files; a pod that is running has them when the cluster next brings its
mounted files up to date, a minute or two later (86 seconds when
measured), so a standing agent's session may run the old command once
more in that time.

    scripts/deploy.sh CONTEXT definition publish                # only that, without deploying
    scripts/deploy.sh CONTEXT routine .local/routines/NAME.md   # one routine by itself
    scripts/deploy.sh CONTEXT tool .local/tools/NAME            # one command by itself

### Skills

What a session should know at the moment it is about to do something (how
to use one of your commands, and the rule that goes with it) is a skill
(ADR 0089): a folder of `.local/skills/` with a
`SKILL.md` in the harness's format, a name, a description and the
instructions, and any files beside it:

    .local/skills/posting-as-the-owner/SKILL.md

    ---
    name: posting-as-the-owner
    description: How to post in the owner's name, and when it is allowed. Use before posting anything as the owner.
    ---

    Draft the text, show it to the owner, and post only after his review ...

Every session of an agent is shown each skill's name and description when
it starts, which costs some forty tokens a skill in every request, and
loads the instructions when it uses the skill: write the description for
a session that is about to do the thing, and keep it short. Codex cuts
a description at 1,024 characters, and all of them evenly where its list
of skills passes 2% of the model's window. A deploy
publishes the skills with the routines and commands, a line for each:

    agents have the skill notifying-the-owner (new)
    agents assistant and desk have the skill posting-as-the-owner (changed, not committed)
    agents no longer have the skill old-one: the definition has none

A skill is for every agent unless the values keep it for some, and then
no other agent's pod has its files:

    skills:
      posting-as-the-owner:
        for: [desk, assistant]

A folder's name is small letters, digits and dashes, and its files are
text; a deploy stops before it changes anything at a folder with no
`SKILL.md` or at an entry in the values for a skill that is not there.
Where the installation has no `skills` directory the cluster's are left as
they are: to take the last skill away, keep the directory.

No pod is restarted. A session opened after the deploy has the change; a
session that is running sees a skill added or taken away when another
session is next opened in its pod, and reads a skill's changed
instructions the next time it loads them after that. The first deploy
that brings skills to an installation is the exception: a standing agent
gets them at its next restart (`agent restart NAME`). In a standing
agent's home, `~/.claude/skills` stays yours: a skill you put there by
the name of one of the installation's is the one its sessions use, and
the pod's log says so. A skill instructs and does not guard: what must
never happen is refused elsewhere (a credential kept for named agents, a
denied tool), and the skill says why.

### Project instructions on Codex

Each start writes `project_doc_max_bytes = 131072` in
`$CODEX_HOME/config.toml`. Codex reads one file per directory, preferring
`AGENTS.override.md`, then `AGENTS.md`, then `CLAUDE.md`. All of them
from the nearest `.git` to the starting directory share the 128 KiB.
Outside a repository only the starting directory counts. The home's
`~/.claude/CLAUDE.md` linked as `$CODEX_HOME/AGENTS.md` is separate.

If the project files exceed this limit the session still starts. Its
supervisor logs the cut or an unreadable file and lists it on the
session's record with the plugins it could not install. A standing
session or a child started by `child-harness` gets a warning on standard
error. The check uses the physical starting directory and the generated
settings. A terminal opened through a symlink can have different
ancestors, and a trusted repository's `.codex/config.toml` can override the limit.
Keep essential rules first. Codex does
not expand `@` imports or add `CLAUDE.local.md`. When you clone or
enter a repository later, read its instructions in full before working
there, on either harness.

### The model a run was answered by

A run's record says when its main conversation was answered by another
model than the one it asked for (ADR 0090): the
harness can put a session on another model by itself, where a model's
allowance is spent or the model is not to be had. The job's log says it as
the attempt ends, and `dispatch status` lists such runs:

    runs whose model the harness changed by itself, or would have, last seven days:
      12-04 20:00 price-review review: asked for claude-opus-5-5, answered by claude-sonnet-5-5

A session at a terminal prints no such record, so its harness's own
word is read (ADR 0092): when a harness changes a
session's model by itself it writes an entry into the conversation's
record, the session's hook finds it at the end of the turn, and the
dispatcher records it (`session.model.switched`). You are told through
the notices when a session is put off its model (not again for each
switch that follows while it is off; three times a day for a session at
most): which session, what it asked for, what answers it now, the line
its harness showed, and what puts it back. For
one that stays (the model needs usage credits the account has not), once
the account has room: `/exit` in the session and `carman go NAME`, which
opens it again on its conversation, on the model it is started with
there, or `/model`
there. One that is for a turn ends by itself. Until it is back on its
model, another model is chosen for it, or you have been to it (going to
it says you have seen it), `carman go --list` and `carman top` count it
among the sessions that need you:

    desk/upgrade   busy, its model was changed   ...; its harness changed its model: asked for claude-opus-5-5, on claude-sonnet-5-5 since 2026-12-04 04:12 UTC (the model needs usage credits on this account)

A run answered by another model is told the same way, as a notice that
asks nothing of you. Nothing puts a session back by itself.

To have the harness not do it at all:

    agent:
      noModelFallback: true

Every agent's harness is then started with `CLAUDE_CODE_NO_MODEL_FALLBACK`
(a variable of the harness's that its documentation does not list). Where
it would have changed the model, a job's attempt ends and the routine's
ladder takes its next model, which the log and the record say; a standing
session's turn ends on the error and the session stays on its model, and
after five such turns in a row the owner is told that it waits. Off
unless set.

Know what else the variable does before setting it (the ADR lists it,
from the harness's own text): a request the model's safeguards refuse is
no longer run again on another model; a session already past its
allowance and answered on usage credits cannot be compacted; a hook run
by a model that needs another model is blocked; and "would have" above
is the swap at usage credits only: for a model that is unavailable the
attempt fails as it always did. The record of which model answered needs
no value set.

### An interactive agent

An entry with `interactive: true` is not a job but a pod that stays, with a
home that outlives it (ADR 0034). The harness is not started for you: the
pod keeps a tmux session, and you work in it as on your own machine.

    scripts/deploy.sh CONTEXT agent attach NAME

attaches your terminal; detach with tmux's prefix and `d`, and whatever runs
goes on. Start the harness with `claude` in `~/work`, and after a restart of
the pod or the machine pick the conversation up with `claude --continue`.
Or let the pod do it: `agent-open NAME [DIR]` starts the harness as a named
session in a tmux window of its own and remembers it, and when the pod
starts again every remembered session is opened again on its conversation
(`agent-open` lists them, `agent-open --forget NAME` drops one, and so does
leaving a session's window with `exit` once the harness has ended). Named
sessions in one pod can find and message each other. A conversation brought
from another machine is opened once with its id, `agent-open NAME DIR ID`,
after its transcript has been copied into the home. `agent-open --model
MODEL NAME [DIR]` opens one on a model other than the pod's default (for a
cheap trial); the model is remembered with the session, so a restart of the
pod and a message that opens it again use it too, and `--model default`
gives it the pod's again. The pod's default is the model the agent's entry
says its sessions start on (`model:` on an interactive agent, ADR
0093), given to the harness at every start of a session
that was not opened with one of its own; so what the harness has saved as
its default in the home (a `/model` in some session, or the harness's own
doing when it changed a model) does not reach such a session at its
start. Where the entry says none, the harness takes its own. A `/model`
typed in a session holds until that harness ends. `agent-open --close
NAME` forgets a session and closes its window (its harness ends, its
conversation stays).

An agent's entry says only the words the chart knows: a word it does not
(a misspelling, a word of another kind of entry) fails the deploy before
anything is changed, with the agent's name and the word, and so does one
on the dreamer.

Who opened a session is on its record (ADR 0091):
whoever opens one says so to the dispatcher before it starts, and
`dispatcher peers`, `carman go --list` and `carman top` end a session's
line with it: `opened by the owner` (from `carman go --new`),
`opened by platform/director (said)` (a session of the pod ran
`agent-open`: the pod is known to the dispatcher, which of its sessions it
was is that pod's word, and marked so), `opened by the dispatcher, for
task ...` (a job), `opened by nobody said` (a harness started by hand in
the pod), `not recorded (opened before DATE)` for a session older than the
record, and `no longer on record` for one whose record was forgotten
before it was opened again. The first opener stays when the pod's start,
a message or `carman go` opens the session again, and who forgot or
closed it (`--forget`, `--close`) is recorded too. A word of opening is
of one start: the owner's word for a session is not put on it when the
pod opens it again later, nor on another session of that name.
`agent-open --who` says what the pod itself noted. A session `agent-open`
starts goes straight to the harness's prompt: the pod's set-up marks the
harness's first-start screens as seen, and `agent-open` marks the directory
it was asked to open as trusted, and no other. A `claude` started by hand in
another directory asks whether to trust it, as anywhere.
The set-up removes what the harnesses of the pod before left in the home:
the harness keeps a record of each running session in `~/.claude/sessions`,
a home that outlives its pod keeps the records of harnesses that died with
it, and the harness takes such a record for the session being open
elsewhere and then never compacts that session while it is idle. Every
start removes the records whose process does not run in the pod and says
how many (`agent: N record(s) of harnesses that no longer run removed`).
The set-up also answers what the harness would ask once, later, of a session
nobody is at: in auto mode, at the first read outside the working
directories, whether to allow such reads (allowed; a user who blocked them
in the home's settings, `permissions.blockReadsOutsideWorkingDirectories`,
keeps the block), and, where an agent's `permissionMode` is not `auto`,
whether to make auto mode the default (not offered). A question that is
already open in a session stays open until it is answered there.
A deploy does not restart it, so what you have running goes on; it takes a
new image when you restart it (`scripts/deploy.sh CONTEXT agent restart
NAME`). It has the memory hook, the laptop's role in memory, and whatever
the entry gives it of the list below. `storage` sets the size of its home and
`permissionMode` how the harness treats what it is about to do (`auto`
unless said).

The shell in it is plain unless you bring your own: build an image on
`node:22-trixie-slim` with your shell, tmux configuration and tools, name it in
`CARMAN_AGENT_BASE`, and the agent image is built on it. A home that is a
volume hides what an image puts there, so have the base leave an executable
in `/usr/local/lib/agent-start.d` that links your configuration into the
home; it runs at every start. Debian 13 (trixie) is what makes its
OpenSSL, curl and Python offer the post-quantum key exchange; a base on
Debian 12 leaves them classical (ADR 0110).
A node removes images nothing runs when its disk fills, and the
base is one: name the command that builds it in `CARMAN_AGENT_BASE_BUILD`,
and a deploy that finds it gone makes it again.

### Telling the owner, and picking a job up

Put a command named `notify-owner` among your tools (`.local/tools/`,
which a deploy publishes) that sends you a message however you like to be reached,
with the recipient fixed inside it (ADR 0036). It is called as

    notify-owner --urgency now|today|whenever --importance high|normal|low [--link URL] TITLE TEXT

and every routine that runs with all tools is told to use it when something
needs you. The dispatcher checks the notices it hands to it
(`dispatcher.notices.withhold`), but an agent calls `notify-owner` itself,
and nothing of the platform's stands between them: make the command run
the same check before it sends (refuse words that look like a credential
or match your shapes, and say so to the agent), since the channel carries
no personal data, internal identifiers or keys (ADR 0048). In the agent
image your command is run through a wrapper of the platform's
(`deploy/agent/notify-owner`, first on the PATH where yours is in
`/etc/agent/bin`), which runs it and then records the call in the
dispatcher's log as `notice.called`; a dispatcher it cannot reach
holds back no notice, and your command's exit code is what the caller
gets. The backup job records its call by the backup role's token. With `agent.sessionStorage` set, a job's conversation is kept
after its pod is gone, and a notice can give you its id to carry on.
A notice from a cluster session leads with
`carman go ID` using the start of the session's id
(above, "Going to a session from the owner's machine"; a job's kept conversation that is
open in no pod needs `CARMAN_CHECKOUT`, or the `agent resume` that `carman go` then names). A
`notify-owner` of your own can say the same from `DISPATCHER_SESSION`.

### Resuming an agent's conversation

    scripts/deploy.sh CONTEXT agent resume        # the kept conversations, and where each is open
    scripts/deploy.sh CONTEXT agent resume ID     # go on with one as its agent (the start of the id is enough)

With an id, the command finds whose conversation it is, makes a pod from
that agent's own definition (its image, environment, credentials, mounts
and account), opens the harness on the conversation there inside tmux, in
the directory the conversation was held in, and attaches your terminal
(ADR 0040). The agent goes on with its job's rights: an agent with every
tool runs without asking, as its job did; the dreamer may run the memory
command and nothing else, and what else it tries is refused rather than put
to you. The model is the one that last answered in the conversation. A
resumed dreamer reads and calls what its job could, and is told so, with
the same flags (`cmem routine --flags`).

Detach with tmux's prefix and `d`; the pod stays, and the same command
attaches to it again. Leave the harness (`/exit`) and then the shell, and
the pod ends and is removed. A conversation is open in one place at a
time: if it is open somewhere else, in another pod or in an interactive
agent, the command says where and makes nothing.

Nothing ends a pod nobody is attached to yet. To list them and remove one:

    kubectl --context CONTEXT -n NAMESPACE get pods -l conversation -L agent,conversation
    kubectl --context CONTEXT -n NAMESPACE delete job -l conversation=FULL-ID

The pod's label `conversation` has the whole id, and its annotation
`started` the time it was made. The conversation stays on the volume.

In an interactive agent, `agent-resume` lists the same conversations and
`agent-resume ID` opens one there, with that pod's rights, not the agent's:
fine for reading it, or for carrying it on as yourself. It says so and asks
before it opens another agent's conversation.

What no agent is given: `agent.deniedTools` lists tools of the harness by
name that the installation withholds from all its agents, whatever each
one's `tools:` or `permissionMode` says. Every pod that starts a harness
writes a deny rule for each into the harness's settings, which takes the
tool out of what the model is offered in every permission mode, in
subagents too, and over anything that allows it. Names only (an MCP tool's
is `mcp__SERVER__TOOL`); a deny rule a person set in a standing pod's home
stays, and a name taken off the list is given back at the pod's next start.
An agent with every tool can write its own settings, so this keeps a tool
out of use, and is no wall against an agent set on it: the proxy is.

What every agent may or may not do without asking: `agent.permissions`
gives rules of the harness's own (`allow` and `deny`, each a list of
rules such as `Bash(gh pr edit *)`), and an agent's entry may add its own
under `permissions`. Every pod that starts a harness merges them into the
harness's settings at each start, beside the rules the home has, which
stay; a rule taken off the list goes at the next start. What an allow rule
matches is done without asking, in `auto` without the classifier; a deny rule
refuses in every mode and wins over any allow. A restricted job (tools
`memory` or named) and the dreamer are given the deny rules only: an
allow rule would widen what they may do, and one in such an entry is
refused at the render. An allow rule never allows every use of a tool:
a name alone only for one MCP tool (`mcp__SERVER__TOOL`), and what it is
held to in brackets begins with a literal word, so the chart refuses
`Bash`, `Bash(*)`, `Read(**)` and the like in `allow`; a deny rule may be
broad. Flags come in any order, so a deny rule matches a flag wherever it
is (`*--admin*`). For example, routine work on pull requests, without
merging past the repository's rules or bringing people in:

```yaml
agent:
  permissions:
    allow: ["Bash(gh pr edit *)", "Bash(gh pr comment *)", "Bash(gh pr ready *)", "Bash(gh pr merge *)"]
    deny: ["Bash(gh pr merge *--admin*)", "Bash(gh pr edit *--add-reviewer*)", "Bash(gh pr edit *--add-assignee*)"]
```

On a Codex tier (ADR 0148, decision 9) the deny rules, `agent.deniedTools`
too, are held by the platform's hook before each of Codex's tool calls
(the rules are in `/etc/codex/permit.json` in the pod, root's): a rule on
a command on every simple command of a line, a rule on an MCP tool by its
name, a rule on files on the patch tool and the common programs'
arguments (a free shell reads what the pod can read, on either harness),
a rule on fetching by switching Codex's hosted search off. The tools a
rule may name there are those `permit.rules` lists in
`charts/carman/files/harness.json`; a deny rule about another tool fails
the render of an entry that names a Codex tier. The allow rules mean
nothing to a Codex in bypass, as to the first harness in bypass. An
entry with every tool that is under a deny rule gets Codex's
requirements of its own in its pods (a read-only file, whether or not
the installation has a Codex tier): the shell Codex types into is off
there, so each command is one call, and only the platform's hooks run,
not a project's or a home's own. A line the hook cannot hold to the
rules is refused with its reason, which the model reads: one bash would
read otherwise than the hook, a command whose name is a variable, a
variable before a wrapper's command that is not in double quotes
(`timeout $OPTS 60 make`), a `#` where a word begins inside `[[ ]]`.
What the hold does not reach is in ADR 0148, decision 9.

What the chart sets from what an agent may do (`AGENT_PERMISSIONS`,
`CMEM_ROUTINE_TOOLS` and the like) is refused in an entry's `env` and in
`agent.env`.

What an agent can be given, each by a line in its entry:

- `tools: all`. Every tool of the harness, where the default is the memory
  command alone. The limits are then around the agent and not inside it: its
  pod reaches only the egress proxy and the memory service, and holds no
  credential but the model's. Its harness runs in `bypassPermissions`
  unless `permissionMode` names another mode (`auto`: the harness's
  classifier refuses what text from outside steers it to; ADR 0117). A
  job whose tools are `memory` or named may not say one: it runs in
  `dontAsk`, held to them. A job may say `auto`, `acceptEdits`, `dontAsk` or
  `bypassPermissions` (`plan` and `default` do nothing useful with nobody
  to answer); an interactive agent any of the harness's modes. In a job
  whose mode is not bypass, no harness runs in bypass, a nested one
  included: the home's settings and the harness's managed settings
  (`/etc/claude-code`, mounted read-only) say
  `disableBypassPermissionsMode`. The managed file is not read where the
  account's organisation sends settings of its own; the home's still
  are. That closes bypass only: what stops a session from starting a
  harness without the classifier any other way (`claude -p` in a cloned
  repository whose settings allow everything) is the classifier of the
  call that starts it, and so are subagents a child is given with
  `--agents`. `child-harness` there starts the child with the settings of
  the pod's own home only (`--setting-sources user`, whatever `HOME` or
  `CLAUDE_CONFIG_DIR` its caller gives) and refuses the flags that would
  answer its prompts for it (another mode, allow rules, settings, setting
  sources, a prompt tool, MCP servers, plugins). A change of mode reaches a run or a session
  in its next pod: a session's record keeps the flags it began with, and
  its turns take the agent's current ones.
- `mcp`. MCP servers by name. One given an address is a remote server, and
  the credential for it is the proxy's to add. One given as a map
  (`{command: NAME}`) is run as a command, from the image or from the
  installation's own tools; whatever it calls outside goes through the proxy
  like everything else.
- `plugins`. Plugins of the harness (skills, subagents and MCP servers in
  one package), as `NAME@MARKETPLACE`, from the marketplaces listed under
  `agent.marketplaces`. They are installed when the pod starts, so a run
  has each plugin as it is that day. A plugin's own MCP servers need no
  entry under `mcp`: the proxy adds the credential for their hosts all the
  same.
- `env`. Extra environment variables, for a tool that insists on finding
  one; the value is a placeholder, never a credential.
- `hostPaths` and `groups`. Directories of the node, mounted at the same
  path, and groups of the node to put the agent in. For a cluster on your
  own machine only: a shared folder, or the socket of a build service the
  machine runs for its agents, which admits by group. What is behind a
  directory of the node is as safe as the node makes it.
- `google: true`. A cloud identity with no stored key: the pod's own token,
  signed by this cluster, is exchanged for a short-lived token of the service
  account named under `cloud.google`. The cloud side has to trust this
  cluster's token issuer first (workload identity federation, with the
  cluster's public keys uploaded). On a managed cluster of the same provider,
  its workload identity does this and `cloud.google` stays empty.
  `google: {serviceAccount: EMAIL}` gives one agent a service account of
  its own in place of the shared one. Its pods then run under an account of
  their own, `agent-NAME`, and that is the subject the service account has
  to trust: the cloud can then grant something to this agent and to no other.

What every agent should have goes under `agent.env`, `agent.hostPaths` and
`agent.groups` once, in place of a line in each entry.

A folder shared with the owner's machine (ADR 0098), for a
cluster on that machine only: `agent.share.nodePath` is a directory of the
node that is a folder of the owner's machine (on a virtual machine, a
subfolder of a folder the machine shares into it), and
`agent.share.ownerPath` the same directory as the owner sees it, for
notices. Every agent then has its own folder in it, named for the agent,
at `/share` in its pods, and sees no other agent's; `share: false` on an
entry leaves it out. Make the node directory once, writable by the agents'
user (uid 10001), or the folders are made by the node as root and the
agents cannot write them; for `noexec`, point the node path at a bind
mount of it with that option, which a `hostPath` cannot carry itself.
`agent-share` in a pod says where the folder is on both sides and what is
wrong with it. Pods can write into that folder of the owner's machine:
keep it out of anything that syncs it elsewhere or runs what is in it,
and open only plain files there (an agent's link is followed on the
owner's machine, to whatever it names). `agent.share.fsType` (for a
virtual machine's shared folder, `virtiofs`) warns an agent whose folder
is on the node's own disk, the share not mounted when its pod started.

A schedule is kept by the cluster, so it is only as punctual as the cluster
is awake. On a laptop that sleeps, a run whose time passed is started when
the cluster is back, if that is within the agent's `catchUpSeconds` (a day
unless said; twelve hours for the dreamer); after that it waits for its next
time. Keeping the machine awake is the machine's business.

The agent image has `git`, `gh`, `kubectl`, `gcloud`, `tofu`, `curl` and `jq`. It
works in `/work`, which is empty at the start of a run and gone at the end.
