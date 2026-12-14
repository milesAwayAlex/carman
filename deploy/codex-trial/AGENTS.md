# Memory

This machine has a long-term memory shared by every agent, reached with the
`cmem` command in the shell. Nothing is recalled for you: you ask.

- Before you start on a task, ask what memory holds on it:
  `cmem recall WORDS` (a few words of the task). `cmem get ID` reads one
  entry whole.
- When you learn something another agent on another task would want, record
  it: `cmem note --kind fact --global --evidence "WHAT YOU SAW" "TEXT"`
  (kinds: fact, procedure, pitfall).
