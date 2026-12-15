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

## On the platform

An agent's pod lays these hooks out as managed hooks, which Codex runs with
no review (ADR 0148, slice B1). `deploy/codex-trial`'s `cmem-hook` run tries
this file with a real Codex turn (`scripts/check-codex-hook.sh`).
