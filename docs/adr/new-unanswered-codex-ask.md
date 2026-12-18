# new-unanswered-codex-ask: The meter tells the owner when its ask for a renewal goes unanswered; the renewals' image follows every script they run

Status: Proposed (2026-12-18). Adds to ADR 0155 (decision 3, its last
case) and to ADR 0035 (renewals beside the proxy, in the agent image);
tells the owner through ADR 0043's notices.

## Context

ADR 0155 has the meter ask Codex's renewal to renew at once a sign-in
the plan's host refuses, and leaves the owner to be told by two others:
the meter, if the renewed token is refused too; the renewal, if its
renewal fails (`renewal.failed`). It assumes the renewal reads the ask.

On 2026-12-18 it did not. The plan's host stopped taking the token days
before its own expiry; the meter recorded `model.codex.refresh` step
`asked` once a bound for hours, and nothing followed: no renewal, no
`renewal.failed`, no notice, and Codex's requests were refused all that
time. The renewal's container ran an agent image from before ADR 0155,
whose `codex-credential` has no `CODEX_METER_ASK`: it neither read the
ask nor had anything to tell, its token being good by its own clock.

It ran that image because of the deploy. Since the renewals run in the
agent image and every new image of theirs restarts the proxy's pod
(which every agent feels), `scripts/deploy.sh` keeps the image they run
unless what they run has changed, and told that by a hash of
`renew-credential` and `oauth-credential` alone. `codex-credential`,
which egress.codex's renewal runs, was not in it, so no change to it
ever reached the pod.

Two gaps, then: the hash did not cover what the renewals run, and no one
was told of an ask that went unread, which nothing but the meter can
see. A renewal that does not run at all (its container crashing) is the
same case: its alarm is its own and does not run either.

## Decision

1. **The hash is what the renewals run, read from the chart.** The
   deploy renders the egress template with a renewal image of its own
   naming and lists, with `scripts/renewal-files.sh`, each executable
   script of `deploy/agent` that a container running that image names in
   its command or args, and each script those name in turn. It hashes
   the list (names and contents) with the base and registry as before.
   So a renewal the chart adds (`codex-credential`) or the
   installation's values add (one that runs `oauth-credential`) counts
   with no list to keep, and a script no renewal runs does not restart
   the proxy. The dispatcher's binary, which `codex-credential` calls to
   tell of a failure (`dispatcher emit`), is not counted: it is built anew
   for most deploys, and its emit is a client of an API that keeps what
   it takes. `scripts/test.sh` holds the list to the chart's renewals:
   every `deploy/agent` script a container of the rendered pod names is
   listed.
2. **The meter looks for the ask's answer.** A while after each ask
   (`CodexUnansweredAfter`, ten minutes, ten of the renewal's rounds; no
   longer than the bound), the meter reads the token it holds. Another
   token (or none) is an answer, whatever came of it: refused too, it is
   ADR 0155's `model.codex.refused`. A request passing in the meantime
   ended the row, and is one too. The same token, in the same row, with
   no ask since, is not: the meter records `model.codex.unanswered` (the
   host's status and code, since when, when it asked, how long it
   waited, and whether the ask could not be written; nothing of the
   token or account), once in the row, and asks on as before.
3. **The owner is told, unless the renewal told first.** The dispatcher
   composes it as its own notice ("The Codex sign-in the plan's host
   refuses was not renewed at the meter's ask", urgency now, importance
   high): since when, what the host said, when the meter asked and how
   long it waited, that the renewal most likely did not read the ask
   (an image older than the ask, or a container not running) or holds a
   refresh token refused before, and the commands to renew now
   (`codex-credential refresh`) and to see its standing. Where the
   renewal recorded `renewal.failed` for `codex` at or after the ask,
   that is the answer the owner already has: the notice is withheld,
   with why. The meter asks the dispatcher again until it takes the
   event, as for `model.codex.refused`. `model.*` is the meter's to write.

## Consequences

- A renewal that never reads the ask is heard of ten minutes after the
  first refusal, not never.
- A renewal whose refresh token was refused earlier (its notice then)
  and that therefore declines the meter's asks gives this notice too,
  once in each of the meter's rows: the same cause told twice, a day or
  more apart. Left so: rare, and the notice says that cause.
- A meter that restarts forgets the row and may tell once more, as for
  ADR 0155's notice.
- The first deploy after this changes the hash's form and so restarts
  the proxy once, which here is wanted: it brings the renewals the
  scripts they should have had.
- Reversible: the wait (a constant), the withholding rule, and the
  hash's reading of the chart (a script).

Options weighed. *A fixed list of files in the hash, with a check*: the
list must be kept, and a renewal of the installation's values is not on
it. *The dispatcher tells, from the log* (an `asked` with no `passed`,
`refused` or `renewal.failed` within the wait): with no Codex request in
the wait there is no `passed`, and it would tell of a renewal that
worked; the meter alone knows whether the token changed. *The renewal
answers the ask in a file the meter reads*: precise about a declined
ask, but it is the renewal's own code that is missing in the case to
catch, so the meter must judge from the token anyway.
