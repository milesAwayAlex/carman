# 0145: An agent's waits for room are served in the order they began, wakes and new tasks alike

Status: Proposed (2026-12-11). Amends ADR 0099 ("Limits on what sessions
make": tasks waiting for room started oldest first each minute) and ADR
0102 (`sessions.maxLive`: a wake past it refused and tried again) in the
order in which they get a place.

## Context

ADR 0099 and 0102 say that a task past its agent's `sessions.maxLive`
waits for room and is "started oldest first as room frees". Between
2026-12-11 00:00 and 02:30 UTC an agent with `maxLive` 5 had up to six
tasks waiting for room at once, and the log shows they were not served
in that order. A task waiting since 00:07 started at 01:32 (85 minutes);
meanwhile seven tasks made later started within 100 ms of being made
(`room_ms` 19 to 71), and two wakes of existing sessions started with no
wait at all, each while a task waited. A task made at 01:15 was still
waiting when one made at 01:20:40 started at once.

Each place was taken by whoever asked first after it freed, whatever had
waited. A place frees when a session ends or leaves its pod; most often
it was a child task's session ending, which at once wakes its parent's
session, whose next act is often to make another child. Three paths ask
for a place, and each counted only the sessions with a pod:

- a new task's first session, in the request that makes the task
  (`StartSession`): one place free, it took it;
- a wake of a suspended session, which the pool tries again each second
  while it is refused (`Room`, from the runner's start of the pod);
- the tasks waiting for room, which `StartHeld` started oldest first,
  but only once a minute.

A place that freed was therefore almost always taken by a new task or a
wake within seconds, before the minute's pass came to the tasks that had
waited. Among themselves the waiting tasks were started in order; they
were overtaken by everything else.

## Decision

1. **One order an agent.** The waits for room of one agent are one
   order, by when each began: a task's first session from the task's
   making (its start is asked as it is made); the session that takes a
   task over after a hand-over, held at a limit or for its storage's
   step, from when it was held for room once it could go on (given more,
   set open, or its step done: the task's `room_since`), a task set open
   while it waits for room keeping its place; a wake from its first
   refusal (the session's `room_since`). A task held for its storage's
   step waits for the step, not for room, and takes no place meanwhile.
   Ties go by task id. There is no priority between wakes
   of existing sessions and new tasks: a parent's wake waits behind a
   task made before it was held, and a task made after a wake was held
   waits behind the wake. The owner asked for the order the waits began;
   a stated priority (wakes first) would let a busy tree of tasks keep a
   task from another tree out indefinitely.

2. **A place is taken only in order.** A start or wake takes a place only
   when the agent's sessions with a pod, of other tasks, and the waits
   before it leave one (`n + ahead < maxLive`). A task made, or a wake
   tried again, as a place frees waits behind those before it; its
   reason says so ("4 sessions with a pod and 1 wait for room that began
   before this one, which go first"). The count of sessions with a pod
   stays the transaction's own; the waiting tasks are read just before
   it, so a race may misorder two waits. For a task's session the count
   and its place on the tier pod share one transaction, so the limit
   holds. A wake is counted only once its pod is about to start, after its
   volume is ready (a restore from a cold copy can take minutes), so two
   wakes, or a wake and a new task, can still pass the limit by one in
   that window, as before this record.

3. **Served at once.** When a start or wake is held although there is a
   place, because tasks waiting before it are to have it, the dispatcher
   starts the waiting tasks at once (`StartHeld`, asked through a kick to
   the lifecycle loop, which runs it in the same goroutine as the
   minute's pass) rather than at the minute. A held wake first in the
   order starts at its pool's next try, within a second.

4. **A held wake keeps its place while it is tried.** The pool tries
   it each second. Each try decides on what it reads, and writes only
   the first refusal and a try every 30 seconds (`room_tried`): a write
   wakes the pool, which would try it again at once. One not tried for
   two minutes (its start gone, or waiting for a place in the pool)
   keeps no place from later waits, and tried again it waits from then,
   as a new wait. A held wake cannot stop its agent once it is no longer
   tried. One held for disk (ADR 0141) waits for disk and takes no
   place. One that found room but does not start yet for another reason
   (its restore waiting its turn or backing off) is still tried each
   second, each try that finds room written every 30 seconds too, and
   keeps its place and its wait.

5. **What is not held, as before.** A hand-over's next session keeps its
   task's place (it is not held behind other waits); a compaction, a
   wrap-up turn at a limit, a person's wake (attach) and an owner's
   conversation's sessions are neither held nor counted.

## Consequences

- A place may stay empty for up to a second (a held wake's next try) or
  for the time `StartHeld` takes; it no longer goes to whoever asks
  first.
- A parent that wakes as its child ends may now wait for a place behind
  tasks of other trees that waited first, where before it took its
  child's place at once. Its session is told how long it waited, as any
  wait for room.
- The minute's `StartHeld` stays, for places that free when nobody asks.
