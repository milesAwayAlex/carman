# 0174: A restricted routine loads its MCP servers' definitions as it asks for them

Status: Proposed (2026-12-22). Adds to ADR 0044 (the MCP tools a routine
may call) and ADR 0061 (any agent held to named tools); adds a row to the
check matrix of ADR 0148.

## Context

In one installation both of the dreamer's routines came to fail night
after night, each with the harness's words
"Autocompact is thrashing: the context refilled to the limit within 3
turns of the previous compact, 3 times in a row". The first reading was
that the library had outgrown the window (`agent.autoCompactWindow`, 400,000
tokens). The records say otherwise:

- Each failed consolidation made eight requests, and by the meter
  (`model.usage`) they wrote about 474,000 tokens to the prompt cache
  once and read about 437,000 seven times: the first request already held
  about 437,000 tokens, before a command had run.
- The distilling run after it, another conversation, wrote 66,000 and
  read the rest of prompts as large from the cache the consolidation had
  filled. The two share only what comes before the routine's text.
- The library, printed whole, is some 500,000 characters: a third of the
  window or so.

What comes before the routine's text is the tools' definitions. A
restricted routine is started with `--tools`, a list of the harness's own
tools, and `--allowedTools`, what may run. The second does not take an MCP
tool out of what the model is shown, and the harness puts definitions off
until they are asked for only where its `ToolSearch` tool is there, which
the list left out. So every definition of every tool of every server went
in front of each request, whatever `mcpTools` allows. Two hosted servers
listed 183 and 166 tools, 1.02 million characters of definitions, of which
the routine may call a handful. A server lists what its vendor likes, and by
the size of the runs' prompts the lists grew overnight.

Measured on Claude Code 2.1.356 with those flags and servers and a
recorder in place of the model's API: the first request is 1,018,857
characters, and 48,980 with `ToolSearch` in the list.

Compacting makes the conversation smaller and the definitions not, so a
run that starts over its window cannot get under it, and the harness's
words about it name files and outputs, not this.

## Decision

1. **A restricted routine that is given MCP servers is given
   `ToolSearch`.** `cmem routine --flags` adds it to `--tools` where
   `CMEM_ROUTINE_MCP_CONFIG` is set, so that every restricted agent has
   it (the dreamer, an agent whose entry names its tools), in a job, a
   lifecycle session and a conversation opened again. The routine is told
   to load the definitions of the tools it may call, by name.
2. **What it may do is unchanged.** `ToolSearch` loads definitions and
   runs nothing. A call is allowed by `--allowedTools`, in `dontAsk`, as
   before: a tool of the same server that the entry does not name is
   refused, its definition loaded or not, and the harness's own tools that
   `--tools` leaves out do not come back through it.
   `scripts/check-routine-tools.sh` holds the harness to all three, with
   no model: the real harness, a stand-in for the API that asks for each
   call, and a server that records what reaches it. `scripts/test.sh` runs
   it, so a harness release that does otherwise fails there.
   In a trial (2026-12-22) restricted jobs on two real models, the
   cheapest and the work tier's, loaded and called the tool they were
   allowed from a server of 200, with prompts of some 13,000 tokens; the
   second then asked for one it was not allowed, and was refused.
3. **A run says how much of its window it began with.** `run.usage` holds
   `first_prompt`, the tokens of the first request of the run's (last new)
   conversation, and `window`, the size its harness compacts at, where
   each is known. A run that fails having begun at three quarters of its
   window or more says so first in its report and in its error, before
   the harness's own words; the notice of a lifecycle session's failure
   quotes that line. A run for a message, and one on Codex, record
   neither.

## Not chosen

- **Deny rules for the tools not named.** They would have to name every
  tool of every server, and a tool the vendor adds would be in again.
- **A relay between the harness and the server that lists only the tools
  named.** It would hold on any harness; it is a program in the path of
  every call, for what one word in a flag does.
- **A larger window.** It moves the line and pays for the definitions on
  every request.
- **Not starting the ladder's next model** when the first request fills
  the window. The next rung may be on a harness that is not in the same
  position; the run's budget bounds the loss.

## Consequences

- The routine spends a turn on `ToolSearch` when it wants an MCP tool.
- The names of all the servers' tools are still in the prompt (about
  12,000 characters for the 349 here).
- On Codex a restricted routine's servers are in its `config.toml` with no
  list of tools, and what their definitions cost there is not measured.
- How the library is read as it grows past the window is another record's:
  it did not cause these failures, and it will be reached.
