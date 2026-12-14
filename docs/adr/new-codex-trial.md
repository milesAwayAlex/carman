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

The owner decided the terms question for his own sign-in (2026-12-12): on
his own cluster, in a trial. The sign-in tried was under a team plan, by
his decision (2026-12-14); a work plan of that kind is the account a
standing fallback would use.

## Decision

A trial (`TRIAL_CODEX=1` with `TRIAL_PROXY=1`, `scripts/check-codex.sh
CONTEXT`) and nothing in an installation's proxy:

- **The release is pinned.** `deploy/codex-trial/release` names one tag of
  the Codex CLI (`rust-v0.177.4`) and the digests of its archives;
  `scripts/trial.sh` fetches them, refuses another digest, and lays the
  binary over the trial's agent image with two more archives of the
  release that Codex looks for beside itself: `codex-code-mode-host`,
  through which it runs the model's commands, and `bwrap`, for its
  sandbox. Nothing else is installed.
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
  refresh address at nothing in case it does. It names no account, so
  nothing in the pod names whose plan it is. The proxy's `egress.credentials`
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
  spelling of the counted path is counted. An upgrade of the connection (a
  WebSocket) at the counted path is refused and not counted: what would
  pass inside one would be neither counted nor read. Counted requests draw on a
  bucket of `atMost`, filled again over `every` seconds (Envoy's local rate
  limit, one bucket for the route); with it empty they are refused with
  429. That bounds a period of `every` to twice `atMost` at worst, and the
  bucket is full again when the proxy restarts: a bound for a trial, not a
  budget. Each counted request's line in the log names the answer's
  `headers` and the numbers named in `usage`, from the last `usage` object
  its stream carried (a Lua filter reads the stream as it passes, keeps
  nothing back, and is off for the other paths; counted requests are sent
  on without `accept-encoding` so that the answer is readable). The trial's values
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
  the proxy's log has the answered requests with the plan's standing and
  their use, which must add up to what Codex said its turns used. `renew`
  first makes the renewal renew.
  `scripts/check-codex-credential.sh` tries the renewal against a stand-in
  for the sign-in service, with no cluster (in `scripts/test.sh`).

## What was answered

Codex CLI 0.177.4, in the sandbox, 2026-12-13 and 2026-12-14. "Without a
sign-in" means the trial as built, the proxy putting a made-up token on the
requests; "with the sign-in", a person's sign-in under a team plan, held by
the trial's proxy. With the sign-in there were four runs of
`scripts/check-codex.sh`, two turns of `codex exec` each: eight turns and
31 answered requests to the model in all. The first failed (no command of
the model's ran, see 6) and showed two faults in how the proxy read an
answer's use; the second passed a check that did not yet hold the proxy's
numbers to Codex's; the third, with `renew`, and the fourth, plain, passed
with the numbers held to each other, the fourth with the check as it
stands.

1. **Interception.** The plan's backend answers through the proxy. Requests
   from the pod to `chatgpt.com` end at the proxy's listener and reach the
   backend with the proxy's headers. Without a sign-in the backend answered
   401 in its own words ("Could not parse your authentication token"), with
   no challenge page from the protection in front of it. With the sign-in
   it answered every request the watched host passes (200): the model list,
   the account's settings, and each turn's requests to the model, as a
   stream. Nothing asked for a signature or refused the client.
2. **The placeholder.** Codex takes the fabricated `auth.json` for a sign-in
   under a plan: it starts a turn, asks the backend and never tries to
   renew. Codex's file held the placeholder before and after each run. The
   placeholder must name no account. With an account id in it Codex asks
   the backend for the person's workspaces before a turn
   (`/backend-api/wham/accounts/check`) and ends the turn unless that id is
   one of them ("selected workspace missing from routing discovery"), so a
   made-up id fails as soon as the sign-in is real; with none Codex does
   not ask, sends no `ChatGPT-Account-ID`, and the proxy's header names
   the account. So the pod holds neither the token nor the account's name.
   What it could still learn by asking was not looked at: the open paths
   (the account's settings, the plan's standing) answer with the proxy's
   credential, and every answer's headers reach it (the plan's kind among
   them).
   With analytics and the update check off in `config.toml`, a run asked
   `chatgpt.com` and no other host: the model list
   (`/backend-api/codex/models`), the account's settings
   (`/backend-api/wham/settings/user`), and plugins and their MCP server
   (`/backend-api/ps/...`), which the watched host refuses and Codex does
   without.
3. **Renewal.** With the sign-in, asked to renew, the renewal made Codex's
   grant at the sign-in service once: a new access token and a new refresh
   token came back and were kept, the proxy took the new token within the
   minute, and the turns after it were answered. An access token lasts ten
   days, so a renewal that runs when ten minutes are left renews about
   every ten days, and the trial's did so only when asked. The renewal's
   logic (taking the sign-in once, a refusal that is final, a failure that
   is not) is tried against a stand-in (`scripts/check-codex-credential.sh`).
   Not seen: how long a refresh token that is not used stays good.
4. **WebSocket or HTTP.** Codex asks for a WebSocket first
   (`GET /backend-api/codex/responses` with `Upgrade`), seven times over
   about seven seconds at the start of each `codex exec`, and when all are
   refused falls back to HTTP for the rest of the session: a `POST` to the
   same path for each request to the model, answered as a stream of
   events. The proxy refuses the upgrades (403, not counted) and counts and
   reads the `POST`s, so through this proxy Codex runs over HTTP, at the
   price of those seconds a session. A provider of Codex's own configuration
   with `supports_websockets = false` goes to HTTP at once; that was tried
   against a stand-in only, not the plan's backend. Letting the WebSocket
   through was not tried: the proxy would count a connection and read
   nothing of what passes in it.
5. **The hooks.** With the sign-in, a turn in which the model ran three
   commands called both hooks on every event Codex has for it:
   `SessionStart`, `UserPromptSubmit`, `PreToolUse` and `PostToolUse` (once
   for each command, the tool named `Bash`), `Stop` and `SessionEnd`. Each
   call exited 0. The fields the hooks read are there under the same names:
   `session_id`, `cwd`, `hook_event_name` and `transcript_path` on every
   event; `model` and `permission_mode` on all but `SessionEnd`; `source`
   on `SessionStart`; `prompt` on `UserPromptSubmit`; `tool_name`,
   `tool_input.command` and `tool_use_id` on the tool events, with
   `tool_response` after; `last_assistant_message` and `stop_hook_active`
   on `Stop`; `reason` on `SessionEnd`; and a `turn_id` on the events of a
   turn. The `additionalContext` each hook prints at `SessionStart` is in
   the conversation Codex keeps, unchanged, and the model used it: in two
   of the three such turns it took the word from the memory's own words
   there without asking `cmem recall`.
   On the other events neither hook printed anything in these runs, so
   whether Codex takes what they print there (a message delivered at
   `PostToolUse`, a `Stop` that is blocked) is not answered. Codex loads the
   `hooks` of the agent's `settings.json` as they are: events it does not
   have (`PostToolUseFailure`, `PostToolBatch`, `StopFailure`) and fields it
   does not know (`asyncRewake`) are passed over without complaint, and the
   listener that waits for messages returns at once, so nothing wakes an
   idle Codex session. `SessionEnd` hooks are held to 3 s. Hooks not managed
   run only with `--dangerously-bypass-hook-trust`.
   Memory by `AGENTS.md` alone also works: told there how, the model asked
   `cmem recall`, wrote the word and recorded a note with `cmem note`.
6. **The sandbox.** It does not start in an unprivileged pod. Codex's Linux
   sandbox is bubblewrap, which needs a user namespace; a pod with no
   capabilities, no new privileges and the runtime's default seccomp
   profile may not make one ("No permissions to create a new namespace").
   The older Landlock mode is no way round it: this release refuses
   filesystem restriction without bubblewrap. So Codex runs in a pod with
   `--dangerously-bypass-approvals-and-sandbox`, the pod being the boundary
   as it is today, and its automatic review of commands
   (`--approve-for-me`), which needs the sandbox, is not available there.
   Apart from the sandbox, Codex runs the model's commands through a second
   program of the release (`codex-code-mode-host`); without it beside the
   binary a turn completes but no command runs.
7. **The costs.** A short turn (find a word in memory, write a file, record
   a note: three or four commands) was three to five requests to the model
   and took about half a minute. Each request carried about 13 000 tokens
   in (Codex's own instructions and tools; the hooks' text at the start
   adds some 800), nine tenths of them read from the cache after the
   first, and some 40 to 70 tokens out, with reasoning effort low. The eight
   turns together, by Codex's own count: 31 requests, 413 000 tokens in
   (375 000 of them cached), 1 900 out. The plan's standing, which every
   answer carries (`x-codex-primary-used-percent` and its fellows), went
   from 0% to 2% of the five-hour window and stayed at 0% of the week's.
   In the last two runs (four turns, 17 requests) the proxy's sums of the
   four numbers equalled what Codex said its turns used; in the two before,
   the proxy read none and then zeros, which is what those runs corrected.
   The numbers are the stream's word: the proxy reads the last `usage`
   object an answer carries and does not know another from the real one.

## The sign-in after the trial

A sign-in is a person's act, and once the renewal has renewed, its volume
holds the only live one: the refresh token in the secret is spent. A trial
that is to hand its sign-in on is kept up with only its proxy's pod running
(the rest scaled to nothing by hand, which `up` or the check undoes; the
renewal renews about every ten days by itself), and is taken down by
nobody who has not been told.

An installation's proxy can take the sign-in over without a new one,
because what the renewal keeps (`auth.json` in its home, `~/codex`) has
the shape of what it takes from a secret:

1. See that no renewal is near: `codex-credential status` in the trial's
   renewal, `seconds_left` far above ten minutes.
2. Put the kept file into a secret of the installation's namespace, by a
   pipe that prints nothing: `kubectl -n TRIAL-NAMESPACE exec
   deployment/NAME-egress -c renew-codex -- sh -c 'cat ~/codex/auth.json' |
   kubectl -n NAMESPACE create secret generic SECRET
   --from-file=auth.json=/dev/stdin`. It is the act of someone who may read
   the trial's pods and make that secret: the tokens pass through their
   pipe.
3. Take the trial down at once (`scripts/trial.sh CONTEXT down NAME`), so
   that its renewal, now a second holder, is gone long before either would
   renew.
4. The installation's renewal takes the secret once, as the trial's did.

Not tried here: an installation has no such renewal until the next slice
gives its proxy one.

## What this does not settle

- The meter. Codex's use is not attributed to a pod's agent, not in the
  dispatcher's log, not budgeted and not paced: `egress.watched` is a cap
  and a line of the proxy's log. The meter's second provider is the next
  slice, and `egress.watched` can go when it is built.
- Codex as a session's harness: the supervisor, resume, and what Codex
  does with a hook's output on the events after `SessionStart`, which
  today's hooks did not print on here.
- WebSocket through the proxy, or Codex told to do without it: each
  session spends some seven seconds asking first.
- The terms for anything but one owner's own sign-in in a trial.
- A plan of another kind. For a business, enterprise or education plan
  Codex fetches the organisation's managed configuration
  (`/backend-api/wham/config/bundle`), deciding by the plan its own file
  claims; the placeholder claims none and the watched host would refuse
  the path, so such a plan's rules would not reach the pod's Codex. Under
  the team plan tried Codex does not ask.
- What reaches the provider. A turn sends the model the prompt, the
  instructions, the hooks' text and what the commands print; under a plan
  that is another organisation's to see, a standing use needs a rule for
  what may be in them.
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
