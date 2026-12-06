# 0091: A session's record says who opened it, who opened it again and who closed it, by the opener's word and not the session's

Status: Proposed (2026-12-04). The owner, of a session nobody could say
the origin of: "seriously how is it of unknown origin? sounds like a
massive gap in observability to me". Amended by ADR new-session-attach (a
change of kind in one pod is a start; an interactive start in a job's pod
takes only words that name that pod).

## Context

A session's record at the dispatcher said its agent, pod, name, id and
kind, and when its harness in that pod first reported. It did not say who
opened it. A session can be opened in many ways: the owner from his
machine (`carman go --new`), a session of an agent in its own pod
(`agent-open`), the dispatcher for a message or a job, the pod's own start
(every remembered session is opened again), the pod's watcher for a
message that waits, the owner going to a closed session, a resume in a pod
of its own (`deploy.sh agent resume`), a person with a shell in the pod.
On 2026-12-04 a session stood in a standing pod and nothing on record
said which of these had put it there; and when it was closed, on the
owner's word, nothing said who had closed it either.

What the dispatcher can know and what it can only be told differ. It
knows who calls it by the token: the owner, the owner's machine, or an
agent's pod (the cluster vouches for the pod and its agent). It does not
know which session of a pod is calling: every session of a pod has the
pod's token, and the session a caller names is its own word. And the
pod knows nothing of who is at the other end of a `kubectl exec`.

## Decision

**Whoever opens a session says so, before it starts; the session is not
asked.** An opener tells the dispatcher (`POST /v1/sessions/opening`,
`dispatcher opening`): which session (an agent and a name, or the
session's id), how, and where from. The dispatcher records the word
(`session.opening`) with who said it, as it knows the caller. When the
session's harness first reports, the dispatcher puts on the session's
record the word said of that agent and name (or id) within the last five
minutes. `session.started` carries it. The opened session's own report
has no field for an opener: it cannot name one.

**A word is of one start.** It counts only if it was said after the
session's own last start and after its closing; and a word that names the
session by agent and name only if it was said after the last word that
any session of that name took. So the owner's word for a session is not
put on the same session when the pod's watcher opens it again two minutes
later, nor on a second session of that name started by hand. Of the words
left, the latest is taken; a person's word, from outside the pod, goes
before it only where the two were said within ten seconds of each other
(`carman go --new` says so, and the pod's own script a moment after).
Which session of a pod spoke is that pod's word, so such a word is worth
what the pod's own is and no more.

**What is trusted, and what is only said.** On an opener's record:

| | |
|-|-|
| `by` | trusted: `owner`, `place/NAME` (the owner's machine), `agent/NAME` with the pod, `dispatcher`; by the token, and for a pod by the cluster |
| `by_session`, `by_name` | said: the session of that pod that says it opened this one. `known` says the dispatcher knows a session of that id running in that pod; that it was that one and not another process of the pod is not known |
| `how` | said: `carman go --new`, `agent-open`, the pod's start, for a message, a resume |
| `from` | said: the host and terminal of a person's machine |
| `for` | the dispatcher's own: the task it started the job for |

Every view shows the said parts as said: the line (`/v1/peers`) says "by
its own word", and the short form in the lists marks a session a pod
named as "AGENT/NAME (said)".

**Who says it.**

- `carman go --new`: carman, as the owner (his token on his machine, or
  as his machine where the token is not at hand), before it asks the pod;
  with the host's name and the terminal. It passes the same words into
  the pod for the pod's own entry.
- `agent-open` in a pod, whoever runs it: the pod's script tells the
  dispatcher before it opens the window, with the session that ran it
  (`DISPATCHER_SESSION`) where a session did. So a session opened by a
  session of the pod has that session's name; one opened by a shell in the
  pod (a person attached, a script) says "no session said"; one opened by
  `carman go --new` has both words, and the owner's is the one kept.
- The pod's start (`agent-open --all`), the pod's watcher opening a
  session again for a message, `carman go` to a closed session,
  `deploy.sh agent resume`: each says it opens the session again.
- A job the dispatcher started: nobody need say. The job's harness names
  its task (`TASK_ID`), and the dispatcher believes it only where the
  pod's name, which is the cluster's word, begins with the name of the Job
  it makes for that task. Then the opener is the dispatcher, for that
  task; a session that names a task its pod is no job of is not believed.
- A session on the owner's machine: started there (the place's token).
- Nobody said, and none of the above: the record says so, with the pod
  the harness reported from. That is what a harness started by hand in a
  pod looks like, and it is no longer "of unknown origin": it is known
  that no opener of the platform's opened it.

**The first opener stays.** A session that starts again (it had ended, or
its pod is a new one) keeps who opened it first, and when; who opened it
again last is recorded beside it (`reopened`). A session opened before
this was recorded has no first opener: it shows "not recorded (opened
before DATE)", the date being when the dispatcher began to record
openers, and keeps that through being opened again. A session not heard
from for as long as records are kept is forgotten, and its first opener
with it: when its harness then says it took up a conversation there was
(the hook's `source: resume`), the record says who opened it again and
that the first opener is "no longer on record", and does not make the
one a first opener.

**In the pod too.** The pod's remembered entry for a session keeps who
opened it there first and when, as said in the pod (`agent-open --who`),
through being opened again and the pod's restarts. It is the pod's own
note; the dispatcher's record is the one to trust.

**Who closed it.** `agent-open --forget NAME` (and leaving a session's
window, which forgets it) and the new `agent-open --close NAME` (forget it
and close its window: the harness ends, the conversation stays) tell the
dispatcher who does it (`POST /v1/sessions/closing`, `session.closed`), by
the same rule: the pod trusted, the session as said. It is on the
session's record until the session is opened again. It is put on the
record as that is then and changes nothing else of it: what the session's
harness last said stays, and the session is not thereby heard from (a
closing does not keep a forgotten session's record longer). A window
killed by hand in tmux says nothing; `--close` is the way that leaves a
record.

**Shown.** `dispatcher peers` ends a session's line with "opened by WHO"
(and who closed it); `carman go --list` and `carman top` the same.
`/v1/peers` carries the whole line: who, how, where from, when, who
opened it again, who closed it.

Not chosen: the opened session reporting its opener (what it says of
itself is what this is meant not to rest on); a token for each session
(the harness's commands share the pod, and a token in a session's
environment is every process's of that pod); recording the `kubectl exec`
client from the cluster's audit log (not every cluster keeps one that the
platform may read).

## Consequences

- A session opened by `kubectl exec ... agent-open` by hand, or by a
  harness started by hand, is recorded as opened from that pod by no
  session: who was at the other end is not known to the platform. The
  owner's own way in (`carman go`) says who.
- Any process in a pod can say that any session of that pod opens a
  session; the record says which pod said it, and that the rest is said.
  Another agent's pod cannot say it of this agent's sessions.
- An opening said more than five minutes before the session starts is
  not taken for it (a pod that takes longer to bring a harness up loses
  the word, and the record says nobody said).
- A word nobody's start took stays for its five minutes: an opening that
  was refused in the pod (`carman go --new` with a name taken there)
  leaves the owner's word, and a session of that name started by hand
  within the five minutes, nobody saying anything, would carry it. A
  later word of whoever does open it goes before it. Taking a word back
  is not built.
- The name and the id a word carries are a session's (letters, digits,
  ".", "_", "-", 128 at most); another is refused.
- Telling the dispatcher does not hold up an opening: where it cannot be
  told, the session opens, and its record says nobody said.
- Checked: `internal/dispatch/pgxdispatch/opening_test.go` (the owner's
  word before the pod's, a session's word and one nobody knows, another
  agent's pod refused, nobody's word, a late word, a job by its pod's
  name and a false claim of one, the owner's machine, the first opener
  kept through a pod's restart and for a session from before, who closed
  it and its opening again; and, `TestR2AWordOfOpeningIsUsedOnce`: a word
  not put on a later start nor on another session of the name, a
  person's word first only within a moment, a said word marked and no
  more than the pod's, a name that is none, a closing that leaves the
  record's state and time, a forgotten record opened again);
  `scripts/test.sh` (the pod's script against
  a stand-in for the dispatcher: told before the window is opened, the
  entry's first opener kept, `--who`, `--forget`, `--close`); carman's
  tests (what `carman go --new` says and passes).
- Not tried: on an installation; `carman go --new` from a real terminal.
