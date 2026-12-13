# new-codex-trial: Codex under a ChatGPT plan, through a trial's proxy

Status: Proposed (2026-12-13). A trial only: nothing here is switched on in
an installation. Builds on ADR 0031 and ADR 0035 (the egress proxy's
credentials and their renewals), ADR 0054 and ADR 0068 (a trial, and a
trial's own proxy).

## Context

The platform runs one harness against one model API. A second harness
would keep unattended work going when the first provider is unavailable,
and is the comparison M8 asks for. A study of OpenAI's Codex CLI as that
harness (from its source and documentation, nothing run) found the shapes
close to today's: lifecycle hooks with the same configuration and fields, a
headless `exec`, `HTTPS_PROXY` and a custom authority honoured, the plan's
standing in response headers. It left open what only a run can answer:

1. Does the plan's backend answer through the proxy's interception, or does
   the protection in front of it refuse a client that is not Codex's own?
2. Which placeholder does Codex accept in the pod in place of a sign-in?
3. How is the sign-in renewed by one refresher, the token used once?
4. Does Codex use WebSocket or HTTP through the proxy?
5. Which of today's two hooks' calls and outputs does Codex take as they are?
6. Does Codex's own sandbox start in an unprivileged pod?
7. What does a short turn cost?

The owner decided the terms question for his own account (2026-12-12): a
personal plan, his own sign-in, on his own cluster, in a trial.

## Decision

A trial (`TRIAL_CODEX=1` with `TRIAL_PROXY=1`, `scripts/check-codex.sh
CONTEXT`) and nothing in an installation's proxy:

- **The release is pinned.** `deploy/codex-trial/release` names one tag of
  the Codex CLI (`rust-v0.177.4`) and the digests of its archives;
  `scripts/trial.sh` fetches them, refuses another digest, and lays the
  binary (and the release's `bwrap`, which Codex's sandbox looks for beside
  it) over the trial's agent image. Nothing else is installed.
- **The sign-in is the owner's act.** He runs `codex login` on his machine
  with a `CODEX_HOME` of its own (so that it is a sign-in apart from the one
  his Codex there uses) and puts its `auth.json` into a secret of the
  trial's namespace by standard input. No agent's session reads it: the
  secret is mounted into one container, the renewal beside the trial's
  proxy, and `up` labels it the trial's, so `down` deletes it.
- **One refresher.** `deploy/codex-trial/codex-credential` is that renewal's
  command (ADR 0035's `renewals`, one replica, `Recreate`). It takes the
  sign-in from the secret once, into the renewal's volume; prints the access
  token for the header; hands the proxy the account's id for a second
  header (`also`); and renews with the grant Codex itself makes (the same
  endpoint, client id and body) when ten minutes are left or when asked,
  keeping what comes back before anything else. A refresh token that was
  refused is not offered again. It prints no token except to the renewal,
  and its `status` says times, the plan and counts only.
- **The pod holds a placeholder.** `codex-trial` writes Codex an `auth.json`
  whose tokens are unsigned and say only `held-by-the-egress-proxy`, with an
  expiry in 2100 so that Codex never tries to renew, and points Codex's
  refresh address at nothing in case it does. The proxy's
  `egress.credentials` for `chatgpt.com` replace `Authorization` and
  `ChatGPT-Account-ID` on every request.
- **The proxy holds and records the use: `egress.watched`.** The meter knows
  one API (ADR 0050); until it knows a second, the proxy itself does the
  least that lets a plan be tried safely. For a host it has a credential
  for, of the requests whose path starts with `path`: at most `atMost` pass
  in `every` seconds, the rest are refused with 429 (Envoy's local rate
  limit, one bucket for the route; forgotten when the proxy restarts); each
  one's line in the log names the answer's `headers` and the last value of
  each number in `usage` that its stream carried (a Lua filter reads the
  stream as it passes, keeps nothing back, and is off for the host's other
  paths; counted requests are sent on without `accept-encoding` so that the
  answer is readable). The trial's values hold Codex to 60 requests to the
  model in 30 days.
- **The runs.** A job of the trial's agent `codex` runs `codex-trial agents
  hooks sandbox` in an agent's pod: a turn of `codex exec` with memory by
  `AGENTS.md` (a word the run put in memory is to be found with `cmem
  recall`, written to a file, and noted); the same turn with today's two
  hooks (`cmem hook claude-code`, `dispatcher hook claude-code`) on Codex's
  events, each call recorded by `codex-hook-record` with what it printed
  and whether that text is in the conversation Codex kept; and `codex
  sandbox` with no model. `hooks-as-is` gives Codex the `hooks` of the
  agent's `settings.json` unchanged.
- **The check.** `scripts/check-codex.sh CONTEXT` ends well, saying it was
  skipped, where the secret is not there. With it: the proxy holds the
  sign-in; the pod mounts and names no credential and Codex's file there is
  the placeholder before and after; the `AGENTS.md` turn completed and wrote
  the word; the hooks turn completed, and each hook's calls are listed; and
  the proxy's log has the answered requests with their use and the plan's
  standing. `renew` first makes the renewal renew.
  `scripts/check-codex-credential.sh` tries the renewal against a stand-in
  for the sign-in service, with no cluster (in `scripts/test.sh`).

## What was answered

Codex CLI 0.177.4, in the sandbox, 2026-12-13.

RESULTS

## What this does not settle

- The meter. Codex's use is not attributed to a pod's agent, not in the
  dispatcher's log, not budgeted and not paced: `egress.watched` is a cap
  and a line of the proxy's log. The meter's second provider is the next
  slice, and `egress.watched` can go when it is built.
- Codex as a session's harness: the supervisor, resume, the hook adapters
  for the outputs listed above as refused.
- The terms for anything but one owner's own account in a trial.
- Whether the backend keeps answering a client that is not Codex's own; a
  signing identity for requests (`use_agent_identity`, off in this release)
  would end header injection if it became required. The check is the alarm.

## Alternatives considered

- **A relay beside the proxy that holds the credential, counts and caps**
  (a small reverse proxy for `chatgpt.com`, where the meter stands for the
  first API). It is the meter's second provider in miniature and would be
  thrown away by the next slice; the proxy's own filters answer the trial's
  questions with a few lines of configuration.
- **Patching the rendered proxy configuration in `scripts/trial.sh`**
  instead of a values key, to keep the chart untouched. The configuration is
  text inside a ConfigMap; a patch of it would break silently when the
  template changes. A key that is off unless set is the smaller risk.
- **`CODEX_ACCESS_TOKEN` as the placeholder.** Codex then asks an
  authentication endpoint who the token is, which the platform would have to
  answer; the fabricated `auth.json` needs nothing answered.
- **Renewal by running Codex** in the renewal's container, as the vendor's
  guide for automation describes. No command of Codex's was found that
  renews and does nothing else; the grant is three fields, and one process
  that makes it under a lock is easier to hold to "used once".
- **An API key.** No doubt about terms, no renewal, and paid per token; it
  does not try what the plan would give.
