// Command carman is the owner's way to the sessions of an installation.
//
//	carman go                 pick a session and go to it: those waiting on the owner first
//	carman go NAME            go to a session by name, AGENT/NAME, or the start of its id
//	carman go --list          print the sessions, as the picker shows them, and exit
//	carman go --list --names  only what each is gone to by, one to a line
//	carman go --print [NAME]  pick or resolve, print what it is gone to by, and go nowhere
//	carman go --keep ...      after a dropped connection or a pod's restart, attach again,
//	                          until it is left
//	carman go --new NAME      open a new session of that name in a standing agent's pod
//	                          (--in AGENT, --dir DIR, --model MODEL) and go to it
//
//	carman top                a live screen of all of it, read again every few seconds
//	carman status [TASK-ID]   the model's usage, what runs and ran, usage by agent
//	carman plan [--json]      which account to hold and why, and each one's standing
//	carman queue              the lifecycle's tasks as trees, what needs the owner first (where
//	                          an agent runs under it), then the owner's priorities and their items
//	carman queue add 'WHAT'   add to the list (--in PRIORITY, --hard, --model MODEL, --scope TAG, --first)
//	carman queue drop|first|again ID
//	carman inbox [--read]     what is unread for the owner; --read marks it all read
//	carman show ID            read a whole message
//	carman reply ID 'TEXT'    answer it as the owner
//	carman why NUMBER|TYPE|pod/NAME   the notice's record or recent records of its type
//	carman read ID...         mark messages read
//	carman asks               the asks for more that wait on the owner, newest first
//	carman give ASK [--yes]   show a task's ask and give what it asked (ASK: the ask's
//	                          message id, or the task's id for its latest)
//	carman no ASK ['WHY']     say no to it: WHY goes to the asking session
//
// It needs no checkout. Its configuration is the environment:
// CARMAN_CONTEXT (the kubectl context of the installation's cluster),
// CARMAN_NAMESPACE (carman unless set), CARMAN_DISPATCHER_URL and
// CARMAN_DISPATCHER_TOKEN (DISPATCHER_URL and DISPATCHER_TOKEN unless set:
// the dispatcher, with the owner's machine's token), CARMAN_KUBECTL (kubectl
// unless set), and CARMAN_CHECKOUT (optional: a checkout whose
// scripts/deploy.sh opens a job's kept conversation that is open in no
// pod, ADR 0040),
// CARMAN_OWNER_TOKEN_FILE (the file with the owner's token for the
// dispatcher: status, plan, the inbox and marking read are the owner's)
// and CARMAN_DISPATCHER (the dispatcher's client, which prints status, plan
// and queue; dispatcher on PATH unless set or built in).
package main

import (
	"fmt"
	"os"
)

const usage = `carman go [--keep] [NAME | AGENT/NAME | ID-PREFIX]   go to a session; with no name, pick one
carman go --list [--names]                            print the sessions and exit
carman go --print [NAME]                              pick or resolve, and print what it is gone to by
carman go --new NAME [--in AGENT] [--dir DIR] [--model MODEL | --tier TIER] [--scope SCOPE] [--keep]
                                                      open a new conversation with an attended agent, or a new
                                                      session in a standing agent's pod, and go to it
carman go --close NAME                                close a conversation with an attended agent: its task is done
carman top [--once] [--every SECONDS]                 a live screen: sessions, what runs, the queue, accounts, spend, the cluster
carman status [TASK-ID]                               the model's usage, what runs and ran lately, usage by agent
carman plan [--json]                                  which account to hold and why; each account's standing
carman queue                                          the tasks as trees, escalated, failed and stalled first (where an
                                                      agent runs under the session lifecycle); then the priorities, and
                                                      what waits, runs and is done under each
carman queue add 'WHAT' [--in PRIORITY] [--hard] [--model MODEL] [--scope repo:HOST/OWNER/NAME] [--first]
                                                      add to the list, under the default priority unless --in names one
carman queue drop|first|again ID                      an item is not to be done; goes first; waits again after failing
carman inbox [--read]                                 what is unread for you; --read marks all of it read
carman show MESSAGE-ID                                show the whole message, even one already read
carman show task ID | maintenance ID | notices | improvements
                                                      show a task, a maintenance window, recent notices or improvements
carman reply MESSAGE-ID 'TEXT'                        answer the message as the owner
carman why NUMBER | EVENT-TYPE                        the record a notice names (including any log tail), or the latest ten of a type
carman why pod/NAME                                   read a direct routine's log while the cluster keeps it
carman read MESSAGE-ID...                             mark messages read
carman asks                                           the tasks' asks for more that wait on you, newest first
carman give ASK [--yes]                               show an ask and give what it asked, after y at the prompt
carman no ASK ['WHY']                                 say no to an ask: WHY goes to the session that asked

A new session: --in says which standing agent's pod (not needed when there is
one; asked for on a terminal when there are several). --dir is a directory in
the pod, the pod's ~/work when not given, and one that is not absolute is
under ~/work. --model is the session's model, the pod's own when not given.
The pod remembers the session and opens it again when it restarts. A name
that is taken there is refused, and nothing is opened: carman go NAME goes to
that one. The list shows the new session once its harness has started, a few
seconds after it is opened.

With an attended agent (lifecycle: attended), --new opens a conversation:
--in is not needed when there is one such agent, and with one, --new opens a
conversation with it rather than a session in a standing agent's pod. Its
session runs in a pod of its own, only while it works; --dir is a directory
within the agent's node directories, or one under the session's own
/session/work when not absolute; --tier or --model chooses its model, and
--scope the repository its memory is about. A name is taken while its
conversation is open. Writers the agent's writtenBy names, its timed
messages and its children's ends wake it while you are away; it is closed
only by you, with --close.

Ending a session for good: /exit in it, then exit in the shell it leaves.
That closes its window, and the pod no longer opens it again; its
conversation is kept. Closing your own window only leaves it, running.

carman top changes nothing. Its keys: q quits, tab or 1 to 6 change the pane,
j and k move, enter on a session goes to it and comes back on leaving.
--once prints every pane once. It reads as the owner (CARMAN_OWNER_TOKEN_FILE);
the cluster's pods are read with kubectl, and CARMAN_SANDBOX names the
sandbox's namespace to show beside the installation's.

The list says which sessions need you, and how many: one with unread
messages for you, and one that finished a turn since you last went to it
(idle, finished 07:25, not seen) where that is yours to see: you opened
it or went to it, it is your conversation, or who opened it is not known.
One another opened that you never went to (an agent's, a task's another
made) says not yours and is not counted, nor is a task's session open at
your terminal. Going to one records that you looked.
Unread: going to a session marks what it sent you as read, with the owner's
token; carman inbox shows everything unread, also from sessions that are gone.
status, plan and queue are the dispatcher's client's own words (dispatcher
status, plan, task list --items, priority add|drop|first|again); status, plan, the inbox and
marking read, show, reply and why need the owner's token, except that why pod/NAME
uses cluster access. Queue takes the machine's when there is no owner's. Priorities themselves are set from a checkout (dispatch priority set).

An ask (dispatcher task ask) is named by the id of the message that carried
it, as its notice says, or by its task's id for its latest. carman give shows
who asks, what (as the ask recorded it), its words and where the task stands,
asks y/N at a terminal (--yes skips it; elsewhere it is needed), and gives it as
dispatcher task extend does. It refuses an ask answered already (given, or
said no to with carman no), one its task has asked again since, and one whose
task is finished, saying which. carman no sends WHY to the asking session as
your message, answering the ask's, and marks the ask answered; it does not let
the session ask again before its hour. asks, give and no are the owner's
(CARMAN_OWNER_TOKEN_FILE).

Configuration, from the environment: CARMAN_CONTEXT, CARMAN_NAMESPACE (carman),
CARMAN_DISPATCHER_URL and CARMAN_DISPATCHER_TOKEN (or DISPATCHER_URL and
DISPATCHER_TOKEN), CARMAN_KUBECTL (kubectl), CARMAN_CHECKOUT (optional),
CARMAN_OWNER_TOKEN_FILE (the file with the owner's token; a checkout's
.local/dispatcher-owner.token), CARMAN_DISPATCHER (the dispatcher's client).`

func main() {
	if len(os.Args) < 2 || os.Args[1] == "help" || os.Args[1] == "-h" || os.Args[1] == "--help" {
		fmt.Println(usage)
		return
	}
	word, rest := os.Args[1], os.Args[2:]
	switch {
	case word == "go":
		os.Exit(goCmd(rest))
	case word == "top":
		os.Exit(topCmd(rest))
	case word == "inbox" || word == "read":
		os.Exit(inboxCmd(word, rest, os.Stdout))
	case word == "asks" || word == "give" || word == "no":
		os.Exit(asksCmd(word, rest, os.Stdin, os.Stdout, os.Stderr, isTerminal(os.Stdin)))
	case word == "reply" || word == "why":
		os.Exit(noticeCmd(word, rest, os.Stdout, os.Stderr))
	case word == "show" || views[word].Ask != nil:
		os.Exit(viewCmd(word, rest))
	}
	fmt.Fprintf(os.Stderr, "carman: unknown command %q\n%s\n", word, usage)
	os.Exit(2)
}
