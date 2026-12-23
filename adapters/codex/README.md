# Using cmem from Codex

This wires the memory into OpenAI's Codex CLI so that it reaches the agent
without the agent asking, as `adapters/claude-code` does for Claude Code.
One command, `cmem hook codex`, handles five of Codex's hook events:

| Event | What it adds to the conversation |
|---|---|
| `SessionStart` | The index of current entries for this repository, and how to use `cmem` |
| `UserPromptSubmit` | Entries that closely match the prompt, if any |
| `PreToolUse` (shell commands) | Entries about a program the command is about to run, such as `kubectl` or `terraform`, if any |
| `PostToolUse` (shell commands) | Entries that closely match a command that failed and its error, if any |
| `Stop` | Entries that closely match the agent's reply. If there are any, the turn goes on once so the agent can revise before you read it |

Most moments add nothing. An entry is never shown twice in one session. If the
service cannot be reached the session is unaffected: the hook says so once, at
the start, so the agent can tell you, and is silent after that.

Where Codex differs from Claude Code, the hook does this:

- **The index is one text.** Codex keeps all of what a hook adds when its
  entry says `"additionalContextLimit": 0`, as `hooks.json` here does at
  `SessionStart`; without that it keeps a preview past some 10,000
  characters and puts the rest in a file. So there is no `--part`.
- **A failed command is told from its output.** Codex has no event for a
  failed tool call, and hands `PostToolUse` what the command printed with no
  exit code. A command counts as failed when its output says so in the words
  programs use for it (`error`, `fatal`, `not found`, `permission denied`,
  and so on), not counting entries `cmem` itself printed. One that fails
  and prints nothing is not caught, nor one whose words are not on the list.
- **The end of a turn is a blocked `Stop`.** Codex takes no added context at
  `Stop`; the hook answers `{"decision": "block", "reason": ...}`, which
  Codex makes the next prompt of the same turn, headless (`codex exec`)
  too. It does so once: never when Codex says the turn already went on for
  a `Stop` hook (`stop_hook_active`).

## Install

1. Put `cmem` on your PATH, and have the service running, as steps 1 and 2
   of `adapters/claude-code/README.md` say.
2. Copy `hooks.json` to `~/.codex/hooks.json` (or `$CODEX_HOME/hooks.json`),
   or merge its `hooks` into the one you have.
3. Codex has no settings of its own for the hooks' environment: export
   `CMEM_URL` (the service's address), `CMEM_TOKEN` and, as the Claude Code
   example does, `CMEM_NOTE_SCOPE=ask` in the shell Codex starts from.
4. Start Codex. It asks you to review hooks it has not run before; trust
   these. `/hooks` lists them later. (`codex exec` runs only hooks already
   trusted, or managed ones.)
5. In the new session, the first thing in the conversation should be a
   line beginning "Long-term memory (cmem)".

The agent's own `cmem` commands (`cmem recall`, `cmem note`) reach the
service over the network. Codex's sandbox shuts the network off for the
model's commands unless told otherwise: allow it
(`[sandbox_workspace_write] network_access = true` in `config.toml`) or
approve those commands when Codex asks.

The optional settings of the Claude Code hook (`CMEM_INDEX_BUDGET`,
`CMEM_BRIEF_CMD`, `CMEM_HOOK=off`, `CMEM_UNREACHABLE_HINT`) mean the same here.
`CMEM_INDEX_PARTS` makes the one text as long as that many parts of the Claude
Code hook would be together.

# Messages to and from your own sessions

The same way, a Codex session on your own machine can be written to by the
installation's agents and sessions, and write to them (ADR 0049, ADR 0148):
`dispatcher hook codex` registers it, says how messages reach it, and hands it
what waits: after each tool call, and at the end of a turn as a blocked
`Stop`, which Codex makes the next prompt. It is the hook an agent's pod runs,
in `dispatcher.hooks.json` here. What it is to everyone else is the same as
for Claude Code (`adapters/claude-code/README.md`, "Messages to and from your
own sessions"): a session of the place your machine is called, named for the
directory it runs in (`host/billing`), that works for you and is not you.

What differs on Codex:

- **No listener wakes an idle session.** Codex has no hook that waits and
  rewakes, as Claude Code's `asyncRewake` does. A message for a session at an
  idle prompt waits for your next prompt (handed then) or, if the session is
  busy, for its next tool call or the end of its turn. `dispatcher attend`
  (step 5 of the Claude Code README) still says when a session's harness has
  gone and runs your notice command for a message that waits for a session
  that is not running. (In a pod of the platform's the watcher starts the
  turn, by `codex queue`: ADR 0180. Nothing does on your machine.)
- **Whether it is at a terminal is told, not found.** Start Codex with
  `DISPATCHER_SESSION_KIND=interactive` in its environment (an alias or a
  wrapper for `codex`) and the session is registered at its first prompt
  (Codex runs its hooks only once a turn begins), with what waits handed
  then. Without it the hook takes the session for a
  headless one (`codex exec`): busy from its start, handed what waits at once.
  Leave it unset for `codex exec`.
- **Its name is Codex's.** The session is Codex's conversation id, which
  `dispatcher` commands in it find in `CODEX_THREAD_ID`, unless the shell
  Codex was started from has `DISPATCHER_SESSION` or
  `CLAUDE_CODE_SESSION_ID` set (a Codex started from inside a Claude Code
  session): those win, and its commands would act as that session. Start
  Codex from a shell with neither, and without `DISPATCHER_HOOK_SESSION`
  (a pod's start sets it; the hook would take it for the session).
  `DISPATCHER_SESSION_NAME` names it otherwise.
- **The model's commands may not see the token.** Codex's
  `shell_environment_policy` can leave variables with `TOKEN` in their name
  out of what the model's commands run with; the hook has the whole
  environment either way. If `dispatcher whoami` fails when the model runs
  it, set `[shell_environment_policy] include_only` or
  `ignore_default_excludes = true` in `config.toml` (or have Codex ask).
- **Its own words promise a wake.** What the session is told says a timed
  message "wakes" it and `dispatcher watch` says when another session goes
  idle: on Codex at an idle prompt neither wakes anything; the message waits
  for the next prompt.
- **No allow list.** Codex's own approvals decide whether the model may run
  `dispatcher send` and the rest; and its sandbox shuts the network off for
  the model's commands unless told otherwise, as for `cmem` above.
- **Not built, for either harness:** opening a session again there.

## Install the dispatcher's hook

1. Put `dispatcher` on your PATH, and have it reachable from your machine, as
   steps 1 and 2 of the Claude Code README's messages section say
   (`scripts/deploy.sh CONTEXT env` writes `.local/dispatcher.env`).
2. Merge the `hooks` of `dispatcher.hooks.json` into `~/.codex/hooks.json`
   (or `$CODEX_HOME/hooks.json`), beside the memory's. With Nix,
   `packages.<system>.dispatcher-codex-hooks` is the same file with the hook
   called by its store path:
   `nix build .#dispatcher-codex-hooks` and merge or copy `result`.
3. Codex has no settings for a hook's environment: export `DISPATCHER_URL`,
   `DISPATCHER_TOKEN` and `DISPATCHER_PLACE` (what `.local/dispatcher.env`
   says) in the shell you start Codex from, your profile sourcing that file
   for one. Check it from there: `dispatcher whoami` says `role host`.
4. Start Codex and trust the new hooks when it asks (`/hooks` lists them; it
   asks again when a hook's command changes, as a store path does after an
   update). The first thing in the conversation should say "You can be
   written to" and name the session `host/DIRECTORY`.

`CMEM_HOOK=off` or `DISPATCHER_HOOK=off` in a session's environment switches
the dispatcher's hook off for that session. Each hook gives up in four seconds
(two at the end of a session), and does nothing when the dispatcher does not
answer.

## Taking it out

Remove the `dispatcher hook codex` entries from `hooks.json`. Sessions that
were registered show as not running until the message retention forgets them.

## On the platform

An agent's pod lays these hooks out as managed hooks, which Codex runs with
no review (ADR 0148, slice B1). `deploy/codex-trial`'s `cmem-hook` run tries
this file with a real Codex turn (`scripts/check-codex-hook.sh`).
