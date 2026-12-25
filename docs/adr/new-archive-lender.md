# ADR new-archive-lender: An archive can read the work tree its session shared

Status: Proposed (2026-12-25). Amends the volume and Job rules of
ADRs 0099, 0119 and 0142.

## Context

A session can clone with `--reference` or `--shared` from its agent's
work tree. The cold copy keeps the checkout and the path to the borrowed
objects. Even reading HEAD can require that path. The archive reduce
had only scratch and could neither read the checkout nor make a complete
copy of it. The lender can contain commits no server has.

## Decision

The dispatcher looks up the current job template of the agent on the
session record. Only for the bare reduce, it adds that entry's
`sharedWork` claim or the `work` subpath of the home named by `workFrom`,
at the same path as in the session. Both claim source and mount are
read-only. No path in the cold copy chooses a claim. A missing claim
leaves the pod without that mount, so it can still archive independent
repositories and name a missing lender.

The Job policy admits this exception only for a volume Job running
`session-tier archive-reduce` as `session-reduce`. The pod's
`archive-agent` label must match the claim by the same mapping as for
sessions. It gets one work mount, no other part of a standing home,
no device, no agent label, token, secret or network access. Neither
store Job gets the mount. The session and backup rules are unchanged.
Run `scripts/check-dispatcher-admission.sh CONTEXT` before deployment.

The reduce repacks in scratch after sanitizing the git configurations.
A bundle alone would miss repositories kept whole, including those with
both staged and unstaged edits. Repacking costs scratch space and may
retain history also on a server. The borrower must pass a connectivity
check after removal of its alternates file. Failure leaves the cold copy
and follows the existing archive failure and notice rules. This cannot
recover objects already pruned from the lender.
