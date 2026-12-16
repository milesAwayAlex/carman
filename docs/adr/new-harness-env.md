# new-harness-env: What every agent's harness is told, and the account kept from it

Status: Proposed (2026-12-16). Adds to ADR 0117 (lifecycle sessions in
auto mode), ADR 0088 (sessions bound to accounts at the meter) and ADR
0050 (the meter holds the model's credential).

## Context

A review of Claude Code 2.1.324 to 2.1.348 against carman found two
changes that touch agents running headless:

- 2.1.337: "Changed `claude -p` and SDK runs to end with `is_error: true`
  and exit 1 when auto mode could not check an action; set
  `CLAUDE_CODE_DISABLE_UNCHECKED_ACTIONS_ERROR=1` to opt out." Before, the
  action was refused and the turn went on. Lifecycle sessions run in auto
  (ADR 0117): a classifier call refused at an account's limit would have
  the runner record the turn failed, try it again and escalate the task.
  `scripts/check-lead-tasks.sh` (part 9) fails on 2.1.345 and 2.1.348 for
  this, and passes on 2.1.323, and on 2.1.348 with the variable.
- 2.1.339 added a prompt in the terminal before a conversation goes on
  under another account or organization than it began on, and
  `CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG=1` to turn it off; 2.1.341 has
  `claude -p` stop instead ("rolling out"); 2.1.347 adds the prompt to
  background sessions. The meter moves sessions between accounts (ADR
  0088). It cannot fire today: the meter's credentials are setup-tokens
  without the `user:profile` scope, and the API refuses the harness's
  profile and bootstrap calls with 403 `oauth_scope_insufficient`.

### What was tried on 2.1.348 (2026-12-16)

A pod from the trial base with the release's binary, the harness talking
to a fake of the API through a local TLS proxy (every call answered
there; the feature flags those the API gives the installation's token):

- Auto mode, `-p`, a scripted command whose check the fake answers with
  no verdict: exit 1 and `is_error: true`, the command listed in
  `permission_denials`; with `CLAUDE_CODE_DISABLE_UNCHECKED_ACTIONS_ERROR=1`,
  exit 0 and `is_error: false`, the same denial. The variable does what
  it says.
- The account: a `-p` turn, then the session resumed with the profile and
  bootstrap answering another account and organization; the same in the
  terminal; with the home's `oauthAccount` changed between them; and with
  one API key then another. No stop and no dialog in any case, every turn
  answered. With a token in `CLAUDE_CODE_OAUTH_TOKEN` (as every pod has)
  the harness never asked the profile, in `-p` or the terminal, and its
  sessions carry no account stamp; an API key's are stamped
  `ANTHROPIC_API_KEY` whatever the key. The binary holds the variable's
  name only in its table of known variables (its code is bytecode), so
  its use cannot be read either.

The API's answers to the installation's setup-token on the same day:
`/api/oauth/profile` 403 (needs `user:profile` or `user:office`),
`/api/claude_cli/bootstrap` 403 (`user:ccr_inference` or `user:profile`),
`/api/oauth/claude_cli/roles` 403 (`user:profile`),
`/api/oauth/account/settings` 403 (`user:profile` with `user:chat` or
`user:inference`).

## Decision

1. Every start of the harness the chart makes is given
   `CLAUDE_CODE_DISABLE_UNCHECKED_ACTIONS_ERROR=1` (`agent.harnessEnv`, in
   every agent's pod and the dreamer's; a child-harness has its pod's
   environment), whatever the installation's values say. There is no
   value to turn it off, and an `env` (`agent.env` or an entry's own)
   that sets it fails the render, as one that sets what the chart derives
   from an entry's tools does: no installation is better served by a
   turn that fails for a step that was only refused. Reversible by
   removing the line.
2. `CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG` is not set. Its effect could not
   be shown on the version that names it, and a variable set on the
   strength of a release note alone is one nobody can tell is still
   doing anything. Reversible: one line beside the first, if a later
   release gives a way to show it.
3. The meter answers the harness's calls for who the account is itself,
   and sends none of them to the API: `/api/oauth/profile`,
   `/api/claude_cli/bootstrap` and `/api/oauth/claude_cli/roles`, in any
   case and by any method, from an agent's pod. The answer is the API's
   own refusal of a setup-token, as it was on 2026-12-16 (403,
   `permission_error`, `oauth_scope_insufficient`, the same scopes and
   words, `cache-control: no-store` and `x-should-retry: false`, no
   request id), the same whatever account or credential the
   meter holds. It is counted as the API's refusal was, as a side request
   with an error. So the harness has no account to compare whatever the
   credential's scope, and goes on without one, as it has. The roles call
   is added to the two the review named: it needs the same scope and
   answers the organization's name. `/api/oauth/account/settings` and the
   usage call are passed on as before: they say how the account is set
   and stands, not which it is, and the usage reading needs the latter.
   Reversible: the table in `internal/dispatch/meter/identity.go`.

## Consequences

- The meter's answer changes nothing the harness sees today (the API gave
  the same 403, and with a token in the environment the harness does
  not ask the profile at all): it is a precaution for a credential of
  wider scope, resting on the release notes' account check, which was
  not reproduced on 2.1.348.

- A lifecycle turn in auto keeps going after a step the check could not
  judge; the step's refusal is in the run's denials, as before 2.1.337.
- A credential of wider scope (a full login's) at the meter would not
  show the harness the account, nor let it tell the accounts a session
  moves between apart. What the harness would gain from the profile with
  such a credential (the account's name in its banner, organization
  settings tied to the profile) it does not get; the installation never
  had them.
- If a later release reads the account from somewhere else (a header of
  the messages' answers, the token itself), this does not cover it; the
  release review saw a changed organization header and a changed token
  stop nothing on 2.1.345 and 2.1.348.
