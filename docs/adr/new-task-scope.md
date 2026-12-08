# new-task-scope: A task or a queue item names the repository its memory is about; no scope is made of a directory's name

Status: Proposed (2026-12-08). Amends ADR 0022 (a session outside any
repository) and adds to ADRs 0079 (the queue), 0099 (tasks) and 0106
(what an item and a task record).

## Context

Memory decides what a session is shown, and whom its `cmem note --here`
is for, by the session's scope: `CMEM_SCOPE` where the harness sets it
(an agent's `scope:` in the values), else the repository of the
session's directory (ADR 0022). Outside any repository ADR 0022 fell back
to the directory's own name, `repo:<directory>`.

Task sessions (ADRs 0099 to 0104) all run in `/session/work`, whatever the
task is about. An agent that runs the queue and other work too (a daily
newsletter, items about several repositories) has no one scope that fits
its entry, so it has none, and its sessions got `repo:work`: a scope no
other session ever has. Three entries were written there before the
dreamer moved them by hand; `repo:kr12`, from an old task directory, is
the same fault. The entries were lost to every session that could have
used them, and nothing said so when they were written.

A directory's name says nothing of what the work in it is about. A
repository's checkout does say it (its remote), and so does whoever gives
the work, when the work is about one repository.

## Decision

1. **A task or a queue item may name its scope.** `dispatcher task create
   --scope repo:HOST/OWNER/NAME` and `dispatcher priority add ... --scope
   repo:HOST/OWNER/NAME` (and `carman queue add --scope`). It is one
   repository's tag as `cmem scope` prints it in a checkout of it: `repo:`,
   a host, and at least an owner and a name, lower-cased (it is
   lower-cased when given). Anything else is refused with the form
   (`internal/scopetag`). An item's scope is named when it is added, not
   changed after.
2. **It is recorded and given to the work.** The item records it (`scope`),
   the queue sends it with the item's message, and the message's run is
   given it: a job's run as `TASK_SCOPE`, which `agent-resume` makes the
   run's `CMEM_SCOPE`; a task made of the message (a lifecycle agent)
   records it as the task's `scope`. A task's session freezes its scope in
   its profile (the task's, else the agent's `CMEM_SCOPE`), and its pods
   are given it as `CMEM_SCOPE`, over the agent's. `dispatcher task show`
   and `dispatcher priority list` say it.
3. **Children and follow-on tasks inherit it.** A child (a `--decide`
   child too) takes its parent's scope unless it names one; a task made
   with `--follows` takes the finished task's. The work is about what its
   parent's was.
4. **Outside any repository, with no scope given, a session has none.**
   No `repo:<directory>` is made up. Its scope is the tag `no-repository`,
   which no entry is written under: it is shown what applies everywhere and
   no repository's entries, and its searches say when another
   repository's entries match better, as in any repository. The index says
   so ("entries that apply everywhere (this session is in no repository
   and was given no scope)"). `cmem note --here` is refused there, saying
   to use `--global`, or `--scope repo:HOST/OWNER/NAME` for the repository
   the note is about, and that a task or item about one repository names
   it; `cmem scope` in such a directory fails with the same advice rather
   than print a tag. A session that changes into a checkout (its shell's
   directory, where `cmem` is run) gets that repository's scope for its
   commands, as before.
5. **A repository with no usable remote keeps its directory fallback**
   (ADR 0022's case): its main checkout's name is the same for all its
   worktrees, and that is all the name there is. A task's scope is a
   remote's tag, so such a repository cannot be named in `--scope`; its
   work runs where it is checked out.
6. **No queue-wide default** (`dispatcher.queue.scope`) is added. The queue
   sends every item to one agent, whose `scope:` already gives all of its
   work one scope where that is right. Where it is not (the case here), a
   default for all the queue's items is as wrong as the agent's would be,
   and wrong silently: notes go under a repository they are not about. No
   scope fails loudly at the one place it matters (`--here`), and the
   item's author can name the repository.
7. `cmem` refuses an empty value for a flag that may be repeated
   (`--scope ""`), which a failed `$(cmem scope DIR)` would otherwise give.

## Consequences

- No values change is needed. An installation may name `--scope` on items
  and tasks about one repository; an agent's `scope:` still applies to
  whatever names none.
- Entries already under a directory's name (`repo:work`, `repo:kr12`) stay
  where they are and are no longer shown to sessions in such a directory.
  The dreamer, or the owner, moves those worth keeping, as was done.
- A session on the owner's machine in a directory that is no repository
  (a notes folder, the home directory) is no longer shown entries scoped
  to that directory's name, and cannot note `--here` there. Such a scope
  can still be set with `CMEM_SCOPE`.
- A session told no scope is shown fewer entries than one in a repository:
  only those that apply everywhere. That is what it was shown in effect
  before, under a scope nobody wrote to, less any it wrote itself.
- A message sent to an agent by hand (`dispatcher send`) carries no scope;
  a task for one repository is made with `task create --scope`, or the
  message says which repository and the session changes into it.
