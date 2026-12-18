# new-egress-sources: The proxy's fixed credentials are brought up to date from the owner's machine at deploy

Status: Proposed (2026-12-18). The owner agreed to keeping the egress
proxy's credentials fresh from his machine. Adds to ADR 0031 (the proxy
holds the credentials) and ADR 0160 (the deploy's steps); follows the
shape of ADR 0055 (accounts for the model, each with the command that
prints its credential on the owner's machine).

## Context

A fixed credential of the egress proxy (ADR 0031) is one key of the
secret `egress-credentials`, the whole header value, piped in by hand
(`... | scripts/deploy.sh CONTEXT secret egress-credentials KEY`). Where
that value is a token a person's command-line tool holds, it changes when
the person signs in again, as an organisation's new sign-in rule can make
them do; the proxy's copy then goes stale, and every agent is refused at
that host until someone pipes it in again, key by key. A code host may
need the same token in several keys (a `Bearer` header for its API and
uploads, a `Basic` header for git).

The renewals beside the proxy (ADR 0035) cannot help: the source is a tool
on the owner's machine, not reachable from the cluster. The accounts for
the model (ADR 0055) already have the shape that can: the definition lists
each with the command that prints its credential on the machine that
deploys.

Piping three keys in a row restarted the proxy three times, and the third
restart was refused within a second. Reproduced in the sandbox with
kubectl 1.33: `kubectl rollout restart` sets the pod template's
`kubectl.kubernetes.io/restartedAt` annotation to the time in whole
seconds, so a second restart within the same second makes an empty patch,
which kubectl itself refuses ("failed to create patch ...: if restart has
already been triggered within the past second, please wait before
attempting to trigger another", exit 1). A restart while a rollout is
still under way is not refused. Nothing of the deploy script refused it.

## Decision

1. **Sources in the definition.** A file `egress-sources` in the
   installation's definition (`CARMAN_INSTALLATION`, `.local` unless set,
   so `.local/egress-sources` by default, beside `model-accounts`): lines
   `KEY COMMAND`, the command printing the key's whole header value on its
   standard output; `#` begins a comment. The commands run on the owner's
   machine; the value never leaves it but to the cluster's API.
2. **Each deploy brings them up to date** before it checks that every key
   the values name is in the secret: for each line it runs the command,
   compares the SHA-256 of what it printed (newlines and carriage returns
   taken out: a header value is one line) with that of the secret's key,
   and puts the value in the secret only when they differ, checking by
   digest that the secret then holds it. No value is printed, given on a
   command line or put in a child's environment: it is held in the
   script's own shell (its names unexported, should the caller's
   environment export one of them) and given to kubectl on a pipe.
3. **Said per key, never the value**: `unchanged`, `changed` (or `set`, the
   secret had none), or `failed` with why and the source's exit code. A
   source that fails, prints nothing, or prints what ends in a space (a
   scheme with no token after it, as `printf 'Bearer %s' "$(TOOL)"` prints
   when the tool fails) leaves its key as it is and fails nothing; a key
   listed again has that line left out, its first line used. A key left
   missing is then refused by the check that follows, as before.
4. **One restart for all that changed, none when nothing did.** In a
   deploy, where the deploy's own rollout of the proxy started new pods
   after the secret was written (its revision changed, or there was no
   proxy before), they read the new values and no restart is made;
   otherwise one restart, a step of its own (`restart the egress proxy`,
   ADR 0160); a revision that cannot be read counts as no new pods.
5. **What the proxy read is marked**, so that a restart that never came
   is made by the next run: an annotation of the proxy's Deployment (not
   of its pods' template, which would roll it), `egress-credentials-read`,
   holds a digest of the whole secret (keys and values) once the pods
   that read it are up, and `pending` from just before a restart until
   then. A refresh or deploy that finds the mark differing from the
   secret restarts the proxy though nothing changed in its own run: a
   deploy that stopped after it wrote the secret, or a restart refused,
   is mended by the next. With no mark yet and nothing changed, what is
   there is marked and nothing restarted. A mark or a secret that cannot
   be read is a reason to restart, never to mark.
6. **The restart waits and tries again.** Each try first waits for the
   rollout before it (`rollout status`, 180s), then restarts; a refused
   restart is tried again 2s later, five tries at most
   (`CARMAN_EGRESS_RESTART_TRIES`, `CARMAN_EGRESS_RESTART_WAIT`), and it
   waits for its own rollout. `secret egress-credentials KEY` restarts the
   same way, so keys piped in by hand in a row no longer fail.
7. **Alone**: `scripts/deploy.sh CONTEXT egress-refresh` does the same
   without deploying, and says it when there is no file (and still makes
   a restart the mark asks for). It exits 1 when a source failed or the
   restart did not happen, after doing the rest; `--restart` restarts the
   proxy even where nothing changed, with or without the file.

## Decided where no document said

All reversible (a file's place, a message, a default):

- The file is the definition's, as `model-accounts` is, not a file of the
  machine's own that `definition_never` keeps out of the bundle: it names
  commands, no credential. A proposal from an agent that changes it
  (`definition apply`) is flagged to look at closely, as commands that run
  on this machine, as one changing `model-accounts` is; one that adds it
  is refused, as any new file but a routine, a command or a skill.
- A failing source's why is the last three lines of its standard error,
  each cut to 200 characters, and only where it printed nothing on its
  standard output: a part of what it printed (the token without its
  scheme) could be in them, which no mask finds. Its standard error is
  not shown when it succeeds.
- A source for a key the values give no host is said at deploy and put in
  the secret all the same (a key kept for named agents, ADR 0085, is a
  host's key too, so this is a misspelt key, one left over, or a key
  renewed beside the proxy, which a source should not have).
- The restart does not refuse while agents' jobs run, as `model-account
  --restart` does without `--now`: a stale credential already fails them,
  and a deploy restarts the proxy for other reasons without asking.
- Only the secret `egress-credentials` (with a trial's prefix) and its
  proxy: renewals (ADR 0035) and the model's credential (ADR 0055) keep
  their own ways.

## Consequences

- A token the owner's tool renews reaches the proxy at the next deploy or
  `egress-refresh`, not by itself: nothing on the owner's machine runs it
  on a schedule yet. A machine that wants that can run `egress-refresh`
  from its own scheduler; it restarts the proxy only when a value changed.
- Every deploy runs the sources: a source that asks the person something
  (a password manager's unlock) asks at every deploy.
- A restart cuts the proxy's connections in flight, as before; now once
  for any number of keys.

## Checks

`scripts/test.sh` runs `deploy.sh none egress-refresh` against a stand-in
for kubectl: no file; a key unchanged (not written); a key changed and
one new to the secret (written, one restart); a failing source, one that
prints nothing, one that fails after printing (its standard error not
shown) and one that prints a bare scheme (left as they are, said with the
exit code and why); a restart kubectl refuses once (tried again, one
restart) and every time (said, exit 1, and made by the next run though
nothing changed, then no more); `--restart` with no file; three keys
piped in by hand in a row; and the stand-in values are found in none of
the output, kubectl's arguments or its environment, the names the script
holds a value in exported by the caller. It checks that the deploy
refreshes before it checks the keys; the deploy's choice between its own
new pods and a restart is not run without a cluster. No requirement of
`REQUIREMENTS.md` covers the deploy script.
