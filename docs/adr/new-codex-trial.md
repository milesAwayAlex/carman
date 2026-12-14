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
headless `exec`, `HTTPS_PROXY` and a custom authority honored, the plan's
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
  trial's namespace by standard input. The secret is mounted into one
  container, the renewal beside the trial's proxy, and into no agent's pod.
  `up` labels it as one trial's (`codex-trial=NAME`, a label `list` does not
  read by), mounts only one it has labelled, and refuses one that is
  another trial's, since a second trial on it would be a second refresher;
  `down` deletes it. That no session reads
  it is a convention and not a control: whoever may read secrets or run
  commands in the pods of the trial's namespace, as the sessions that run
  trials may, could read the sign-in.
- **One refresher.** `deploy/codex-trial/codex-credential` is that renewal's
  command (ADR 0035's `renewals`, one replica, `Recreate`). It takes the
  sign-in from the secret once, into the renewal's volume; prints the access
  token for the header; hands the proxy the account's id for a second
  header (`also`); and renews with the grant Codex itself makes (the same
  endpoint, client id and body) when ten minutes are left or when asked,
  keeping what comes back before anything else. A refresh token the service
  refused as a token (401, or 400 with `invalid_grant` or a `refresh_token_`
  code, which is where Codex itself gives a sign-in up) is not offered again; any other failure is tried again at the next
  round. It prints no token except to the renewal, says of a failure only
  the status and a code that is plainly a code, and its `status` says
  times, the plan and counts only. The secret keeps the sign-in as it was
  put there, its first refresh token spent after the first renewal, until
  `down`.
- **The pod holds a placeholder.** `codex-trial` writes Codex an `auth.json`
  whose tokens are unsigned and say only `held-by-the-egress-proxy`, with an
  expiry in 2100 so that Codex never tries to renew, and points Codex's
  refresh address at nothing in case it does. It names no account, so the
  pod knows nothing of whose plan it is. The proxy's `egress.credentials`
  for `chatgpt.com` put `Authorization` and `ChatGPT-Account-ID` on every
  request.
- **The proxy holds and records the use: `egress.watched`.** The meter knows
  one API (ADR 0050); until it knows a second, the proxy itself does the
  least that lets a plan be tried with a bound. A watched host (one the
  proxy has a credential for) is closed but for the paths named: requests
  whose path starts with `path` are counted, those that start with one of
  `open` pass uncounted, and anything else is refused with 403, so the
  credential serves nothing else at the host. Paths are made plain before
  they are matched (dot segments and doubled slashes taken out, percent
  escapes of plain characters undone, an escaped slash refused), so a
  spelling of the counted path is counted. Counted requests draw on a
  bucket of `atMost`, filled again over `every` seconds (Envoy's local rate
  limit, one bucket for the route); with it empty they are refused with
  429. That bounds a period of `every` to twice `atMost` at worst, and the
  bucket is full again when the proxy restarts: a bound for a trial, not a
  budget. Each counted request's line in the log names the answer's
  `headers` and the last value of each number in `usage` that its stream
  carried (a Lua filter reads the stream as it passes, keeps nothing back,
  and is off for the other paths; counted requests are sent on without
  `accept-encoding` so that the answer is readable). The trial's values
  give Codex a bucket of 60 requests to the model over 30 days, and open
  only what Codex reads before a turn (the model list and the account's
  settings) and the plan's standing (`/backend-api/wham/usage`): nothing
  that spends or changes anything.
- **The runs.** A job of the trial's agent `codex` runs `codex-trial agents
  hooks sandbox` in an agent's pod: a turn of `codex exec` with memory by
  `AGENTS.md` (a word the run put in memory, and not in Codex's
  environment, is to be found with `cmem recall`, written to a file, and
  noted); the same turn with today's two
  hooks (`cmem hook claude-code`, `dispatcher hook claude-code`) on Codex's
  events, each call recorded by `codex-hook-record` with what it printed
  and whether that text is in the conversation Codex kept; and `codex
  sandbox` with no model. `hooks-as-is` gives Codex the `hooks` of the
  agent's `settings.json` unchanged.
- **The check.** `scripts/check-codex.sh CONTEXT` ends well, saying it was
  skipped, where the secret is not there. With it: the proxy holds the
  sign-in; the pod mounts and names no credential and Codex's file there is
  the placeholder before and after; the `AGENTS.md` turn completed, asked
  memory in the shell and wrote the word; the hooks turn completed, and each hook's calls are listed; and
  the proxy's log has the answered requests with their use and the plan's
  standing. `renew` first makes the renewal renew.
  `scripts/check-codex-credential.sh` tries the renewal against a stand-in
  for the sign-in service, with no cluster (in `scripts/test.sh`).

## What was answered

Codex CLI 0.177.4, in the sandbox, 2026-12-13. "Without a sign-in" means
the trial as built, the proxy putting a made-up token on the requests.

1. **Interception.** Without a sign-in: the plan's backend answers through
   the proxy. Requests from the pod to `chatgpt.com` end at the proxy's
   listener and reach the backend with the proxy's headers; the backend
   answered 401 in its own words ("Could not parse your authentication
   token"), with no challenge page from the protection in front of it. With
   the sign-in: PENDING.
2. **The placeholder.** Codex takes the fabricated `auth.json` for a sign-in
   under a plan: it starts a turn, asks the backend and never tries to
   renew. Codex's file held the placeholder before and after each run. With
   analytics and the update check off in `config.toml`, a run asked
   `chatgpt.com` and no other host: the model list
   (`/backend-api/codex/models`), the account's state
   (`/backend-api/wham/accounts/check`, without which a turn fails;
   `/backend-api/wham/settings/user`), and plugins and their MCP server
   (`/backend-api/ps/...`), which the watched host refuses and Codex does
   without.
3. **Renewal.** The renewal's logic is tried against a stand-in
   (`scripts/check-codex-credential.sh`). Against the sign-in service
   itself, and the token's lifetime: PENDING.
4. **WebSocket or HTTP.** PENDING.
5. **The hooks.** Without a sign-in (the events before the model's first
   answer): `SessionStart` runs both hooks, and the `additionalContext` each
   prints is in the conversation Codex keeps, unchanged; `UserPromptSubmit`
   runs both (neither printed anything here); `SessionEnd` runs both, with
   Codex holding its timeout to 3 s. The fields the hooks read are there
   under the same names (`session_id`, `cwd`, `hook_event_name`, `source`,
   `prompt`, `transcript_path`, `model`, `permission_mode`). Codex loads the
   `hooks` of the agent's `settings.json` as they are: events it does not
   have (`PostToolUseFailure`, `PostToolBatch`, `StopFailure`) and fields it
   does not know (`asyncRewake`) are passed over without complaint, and the
   listener that waits for messages returns at once, so nothing wakes an
   idle Codex session. Hooks not managed run only with
   `--dangerously-bypass-hook-trust`. `PreToolUse`, `PostToolUse` and `Stop`
   with a model's turn: PENDING.
6. **The sandbox.** It does not start in an unprivileged pod. Codex's Linux
   sandbox is bubblewrap, which needs a user namespace; a pod with no
   capabilities, no new privileges and the runtime's default seccomp
   profile may not make one ("No permissions to create a new namespace").
   The older Landlock mode is no way round it: this release refuses
   filesystem restriction without bubblewrap. So Codex runs in a pod with
   `--dangerously-bypass-approvals-and-sandbox`, the pod being the boundary
   as it is today, and its automatic review of commands
   (`--approve-for-me`), which needs the sandbox, is not available there.
7. **The costs.** PENDING.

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
