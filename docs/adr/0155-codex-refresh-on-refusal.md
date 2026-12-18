# 0155: The meter asks Codex's renewal to renew at once a sign-in the plan's host refuses

Status: Proposed (2026-12-16). Adds to ADR 0148 (slices A3 and A5: the
renewal `codex-credential` and the meter's second provider) and to ADR
0035 (renewals beside the proxy); tells the owner through ADR 0043's
notices. Builds on ADR 0153: who raises `renewal.failed` is unchanged.
Added to by ADR new-unanswered-codex-ask (an ask after which the token
stays the one refused is told by the meter).

## Context

On 2026-12-15 the Codex sign-in the egress proxy holds was renewed at
05:43Z with a token good for ten days, yet from some time between 15:20Z
(`codex-check`'s last turn that passed) and 22:27Z (a trial's first
refused) the plan's host refused it. Every Codex request through the
meter failed: `model.usage` records with `side_errors` and `errors` and
no use; the usage reading's job got 403 at 23:07Z and 00:07Z; `codex-check`
said "the plan's host refused the proxy's credential (401)". The renewal
saw nothing, since it renews only inside its margin (two days before the
token runs out), and nobody was told for hours. `codex-credential
refresh` at 00:36Z cured it at once: the refresh token still stood.

Codex itself does what was missing: on a 401 its auth manager reloads the
sign-in and renews it once (`refresh_reason: unauthorized_recovery`), and
on no other status. In the installation Codex's pods hold a placeholder
and cannot; the meter, which puts the sign-in on, sees the host's answers,
and the renewal, the one refresher (ADR 0147), holds the refresh token.

### What the host's refusals looked like, and how they are told apart

The records do not keep the host's own status: `model.usage` counts
errors, and the meter turns the host's 401 into its own final 403
(`inference_hook_denied`, "the plan's backend refused the egress proxy's
sign-in", so that a pod's Codex does not try to renew a sign-in it does
not hold). That message is how the incident's answers read: the reading
job's 403s are that rewrite of a 401 (the meter cleans an error before it
passes the usage path), and `codex-check` says "(401)" exactly when it
sees that message. So every refusal in the incident was a 401 at the
host; no 403 of the host's own was seen.

For a 403 the rule is taken from Codex's source (0.177.4: codex-api's
`api_bridge.rs` and `error.rs`, response-debug-context, backend-client)
and the stand-in:

- The host says a credential's error in its identity headers,
  `x-openai-authorization-error` and `x-error-json` (base64 JSON whose
  `error.code` is the token's: `token_expired` and the like), beside a
  body such as `{"detail":"Unauthorized"}`; Codex reads them on a 401
  and a 403 alike. The stand-in refuses a credential it does not know
  with a 401 whose `error.code` is `token_invalid`.
- The host's 403s for a policy carry a code Codex names and handles:
  `inference_hook_denied` (also the meter's own, passed on by a meter for
  trials), `request_authorization_denied`, `codex_workspace_access_denied`,
  `invalid_workspace_selected`, `access_program_not_enabled`,
  `misalignment_policy_violation`, `model_not_found`; Cloudflare's block is
  an HTML page. A renewal changes none of them.

So: a 401 is always the sign-in's. A 403 is the sign-in's when its code
(the body's `error.code` or `detail.code`, else `x-error-json`'s) is a
token's (`token_*`, `invalid_token`) or it carries
`x-openai-authorization-error`, and its code is not one of the policy
codes above; any other 403, one that says nothing included, is a
policy's. A 403 found to be the sign-in's reaches the pod as a 401 does
(the meter's final refusal); a policy's passes as before. This is a
reading of the source, not of a refusal seen: the meter now logs the
host's status and code for each refusal of the sign-in, so the next one
says which it was, and the rule is a table to change.

## Decision

1. **The meter asks; the renewal renews.** On the host's refusal of the
   sign-in (as above, on any path it passes: a turn, the model list, the
   plan's standing), the meter writes an ask to a file the renewal reads:
   `/run/codex-ask/refresh`, in a volume in memory (`codex-ask`, 1 MiB)
   that the meter's container mounts and the renewal's container `renew-codex`
   mounts read-only, and no other. The ask is JSON: when, and what the
   host said (`status 401 token_invalid`); no token. The meter holds no
   token beyond what it did (the one it puts on); to tell a renewed token
   from the refused one it keeps a digest of the refused one in memory for
   the row. The renewal's next round (`egress.codex.every`, a minute)
   renews once for a new ask, whatever time is left, with Codex's own
   `refresh_reason: unauthorized_recovery`.
2. **Bounded at both ends.** The meter asks at most once in
   `egress.codex.refreshOnRefusal` minutes (30 as shipped; 5 or more, 0
   for none of it); the renewal takes a meter's ask at most once in the
   same time (`CODEX_METER_ASK_EVERY`), and each ask once (by its bytes'
   digest), spent by the try whatever came of it. Unlike a person's ask
   (`codex-credential refresh`), it is not taken after a refused renewal:
   a refused refresh token is offered again only at a person's ask, as
   before. So a failing refresh is never tried in a loop: one try per ask,
   one ask per bound, none after a refusal.
3. **What follows, and who is told.** A row of refusals runs from the
   host's first refusal to the next request it passes on a turn or on a
   path refused in the row (the model list passing says nothing of a
   refused turn). The renewal's bound counts from the asks' own times,
   not from when a round took one, so a round late in taking an ask does
   not make the renewal drop the next.
   - The renewal's new token passes: nothing is told; the meter records
     `model.codex.refresh` (step `asked`, then `passed` with `renewed`).
     A row with no ask in it (within the bound of the last) ends with
     nothing recorded, so the records are at most two a bound.
   - The renewal is refused: the renewal's existing alarm tells the owner
     at once (`renewal.failed`, `ended` or `denied`, ADR 0148), since a
     person must sign in again. The meter tells nothing: its token did
     not change.
   - The renewal gets through and the host refuses the new token too: the
     meter records `model.codex.refused` and the owner is told, once in
     the row, as a new kind of notice ("The plan's host refuses the Codex
     sign-in even after a renewal": since when, the host's status and
     code, when the renewal was asked, that a person looks at the account
     and signs in again, the renewal's standing). The meter asks no more
     in that row. It tells on a refusal of the other token at least 30
     seconds after that token's first (a request made at the moment of
     the swap tells nothing), and only within twice the bound of the ask:
     a token refused later is no answer to it, and asks anew. The meter
     knows only that the token changed, not who changed it (the renewal,
     a person's `refresh`, a new sign-in), and the notice says no more.
     Where the dispatcher does not take the event, the meter asks it again
     while it runs, at a wait that doubles to five minutes.
   - The renewal does not get through (no answer, not reached): the token
     stays, the meter asks again past the bound, and the renewal's alarm
     tells as before (after six hours, or half the margin left).
   `model.*` is the meter's and the owner's alone to write (the
   dispatcher's reserved prefixes), so no agent can raise the new notice.
4. **Where no renewal keeps the credential** (a trial's stand-in, the
   meter for trials as upstream: `egress.codex.upstream` not the plan's
   host) nothing of this is rendered and the meter asks nothing. The
   meter for trials, which puts the installation's sign-in on the trials'
   requests to the plan, shares the one asker with the agents' listener.

## Consequences

- A token the host stops taking is renewed within about a minute of the
  first refusal, as Codex would do itself, and the owner hears of it only
  when a person is needed.
- The meter can make the renewal renew at most once in the bound; a
  renewal spends a refresh token and rotates it, which is what Codex does
  on every 401 it gets.
- A meter that restarts forgets the row: it may ask once more, and tell
  once more if the renewed token is refused again.
- After a refused renewal the meter still asks once a bound while the
  host refuses; the renewal does not take those asks (it says so in its
  log), and each is a record. Left so: bounded, and it shows the refusals
  go on.
- What is reversible: the bound (a value), the 403 rule (a table, logged
  with each refusal), and the step after a told refusal (asking no more).
  The channel (a shared volume) is the chart's and the two programs'; the
  meter's socket to the proxy was not used, as the renewal is no server.

Options weighed. *The meter renews itself*: it would hold the refresh
token, which ADR 0147 keeps to the one refresher. *The renewal probes the
host*: it would need the plan's paths and the meter's view of which
answers are the credential's. *The renewal tells the fresh token's refusal*
(as a `renewal.failed` kind, from the meter's word in the shared file):
one more hop for a fact only the meter sees; the meter already writes its
own events.
