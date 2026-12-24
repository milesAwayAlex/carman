// Command dispatcher is the dispatcher as a service, and its client.
//
//	dispatcher serve                      the service (settings from the environment, below)
//	dispatcher submit CLASS [ID] [--priority N] [--timeout 1h] [--start-within D] [--after CLASS [--after-within 1h]]
//	                  [--env TASK_NAME=VALUE]... [--arg ARG]...
//	dispatcher emit TYPE [--subject S] [--id ID] [--source S] [--data JSON]
//	dispatcher status [ID]                what runs, what waits and why, the last runs
//	dispatcher log [--after N] [--type T] [--limit N] [--last N]
//	dispatcher notices [--last N] [--json]   the notices to the owner: who raised each and why
//	dispatcher notice [--urgency U] [--importance I] [--link URL] [--exit N] [--way W] [--first-failed WHY] TITLE TEXT   record a call of notify-owner
//	dispatcher dump > FILE                the database, as SQL that psql restores
//	HARNESS | dispatcher reading [--model M] [--every HOURS]   record a model's standing from a harness's stream-json
//	dispatcher reading --due              the models of USAGE_MODELS (MODEL=HOURS,...) to read this hour
//	dispatcher reading --codex            ask Codex's plan its standing through the egress proxy, which the meter records
//	dispatcher account [hold NAME 'WHY' [--now]]   which account the proxy holds; tell it to hold another
//	dispatcher maintenance [show [ID]|open 'REASON' --expected 10m|close ['SAID']]   a planned stop's window: notices it explains held, one at its end
//	dispatcher plan [--json]              the plan of the model's budget: which account the proxy should hold
//	dispatcher meter                      the egress proxy's meter of model use (ADR 0050; settings in meter.go)
//
// The client reads DISPATCHER_URL and DISPATCHER_TOKEN. The service reads
// DISPATCHER_TOKENS (role=token,..., every role but the owner),
// DISPATCHER_OWNER_SHA256 (the hex SHA-256 of the owner's token, ADR 0051),
// DISPATCHER_LISTEN (:8379), the
// database from DISPATCHER_DATABASE_URL or else libpq's PG* variables,
// DISPATCHER_MAX_RUNNING (1), DISPATCHER_KEEP_FINISHED (seconds: how long
// the cluster keeps a finished Job the dispatcher makes, at most; unset or
// 0, as its template says), DISPATCHER_RETENTION (720h, task history),
// DISPATCHER_RETENTION_UNOWNED (4320h, events that belong to no task),
// DISPATCHER_MESSAGE_WAIT_NOTICE (10m: a message undelivered that long
// tells its sender why, once; off for never),
// DISPATCHER_NAMESPACE (the pod's own), DISPATCHER_BUILD,
// DISPATCHER_SCHEDULES (a JSON list: name, class, cron, timeZone,
// startWithin, timeout, priority), DISPATCHER_WRITERS (a JSON object: each
// agent to the agents that may write to it, ADR 0047), DISPATCHER_PLACE (the
// name of the owner's machine, whose sessions hold the host role's token,
// ADR 0049; none when empty), DISPATCHER_HOST_TOKEN (that token), DISPATCHER_EXPECT_GRACE (1h, beyond a
// CronJob's own catch-up), DISPATCHER_NOTICES (on to send them; withheld
// otherwise), DISPATCHER_NOTICE_CLASS (notify), DISPATCHER_CONTEXT_NAME (the
// kubectl context a notice names) and, for the admission rule,
// DISPATCHER_ADMISSION (on), DISPATCHER_ADMISSION_BELOW (priority, 50),
// DISPATCHER_ADMISSION_ABOVE (utilization, 0.9) and
// DISPATCHER_ADMISSION_MAX_AGE (2h); for pacing (ADR 0060),
// DISPATCHER_ADMISSION_MODE (threshold, or curve), DISPATCHER_PACE_TARGET
// (0.95, also read by dispatch status), DISPATCHER_PACE_SOON (1h),
// DISPATCHER_PACE_ROOM (on to record usage.room) and
// DISPATCHER_PACE_ROOM_MIN (0.1); DISPATCHER_RESERVE_PLACES (0) of
// DISPATCHER_MAX_RUNNING kept for work of priority DISPATCHER_RESERVE_FROM
// (60) or more (ADR 0059); and DISPATCHER_IMPROVEMENT (a JSON object: the
// improvement loop's settings, ADR 0058; everything off when empty).
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/api"
	"carman/internal/dispatch/budget"
	"carman/internal/dispatch/disk"
	"carman/internal/dispatch/harnessvet"
	"carman/internal/dispatch/improve"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/dispatch/maintenance"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/meter"
	"carman/internal/dispatch/notice"
	"carman/internal/dispatch/owners"
	"carman/internal/dispatch/pgxdispatch"
	"carman/internal/dispatch/slots"
	"carman/internal/dispatch/trigger"
	"carman/internal/harness"
	"carman/internal/modeltier"
)

func main() {
	// Codex's managed hook first, before anything of the environment is
	// read: the environment is the session's (ADR 0148, decision 9).
	if rules, ok := permitArgs(os.Args[1:]); ok {
		os.Exit(hookCodexPermit(os.Stdin, os.Stdout, os.Stderr, rules))
	}
	if os.Getenv(guardPath) != "" {
		// The guard of a heavy command a build slot's wrapper runs.
		os.Exit(slotGuard())
	}
	if os.Getenv(watchEnv) != "" {
		// The helper of a build slot's wrapper, which makes its calls at
		// and after its command's end.
		os.Exit(slotHelperMain())
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "dispatcher:", err)
		if e, ok := errors.AsType[*exitError](err); ok {
			os.Exit(e.code)
		}
		os.Exit(1)
	}
}

const usage = `dispatcher serve
dispatcher submit CLASS [ID] [--priority N] [--timeout 1h] [--start-within D] [--after CLASS [--after-within 1h]] [--env TASK_NAME=VALUE]... [--arg ARG]...
dispatcher emit TYPE [--subject S] [--id ID] [--source S] [--data JSON]
dispatcher status [ID]
dispatcher log [--after N] [--type T] [--limit N] [--last N]
dispatcher notices [--last N] [--json]    the notices to the owner, the latest last: those the dispatcher sent or
                                          withheld, with who or what raised each and why, and the calls of the
                                          installation's notify-owner that agents and jobs made themselves
dispatcher notice [--urgency U] [--importance I] [--link URL] [--exit N] [--way W] [--first-failed WHY] TITLE TEXT
                                          record a call of notify-owner (the image's wrapper of it does, after it ran),
                                          with the way it says it sent it and why its first way failed
dispatcher notice --routine-questions ID   print how to answer a routine's questions, for a direct notice (local only)
dispatcher notice --maker [--urgency U] [--importance I] [--link URL] TITLE TEXT
                                          before notify-owner runs (its wrapper asks): from a session of a task
                                          another session made, send it to that session instead and say so
                                          (exit 0); exit 3 where it is the owner's to be sent as before
dispatcher dump > FILE
dispatcher deployed   what commit of the platform is deployed, since when, and what it brought
git log --oneline PREVIOUS..COMMIT | dispatcher deployed COMMIT [--previous PREVIOUS]   what a deploy deployed (the owner's)
HARNESS --output-format stream-json --verbose | dispatcher reading [--model M] [--every HOURS]
dispatcher reading --due                  the models of USAGE_MODELS (MODEL=HOURS,...) to read this hour, but
                                          for one whose standing was read lately (by the proxy, from answers)
dispatcher reading --codex                ask Codex's plan its standing at its usage path, through the egress
                                          proxy (the reading job's pod alone is answered); the meter records it
dispatcher limit [AGENT [--day N] [--pod N] | AGENT off | AGENT definition]
                                          the owner's: agents' limits at the proxy, in weighted tokens, and
                                          their standing; set, lift, or go back to the definition's
dispatcher account                        which of the model's accounts the proxy holds, since when, and who said so
dispatcher account hold NAME --for AGENT,AGENT 'WHY' [--now]   the same may: hold an account for named agents only
                                          (trial: every trial's agents); everybody else stays on the account held
dispatcher account release --for AGENT,AGENT   stop holding an account for them
dispatcher account proof [SESSION past|other|withheld [--set NAME=VALUE] | off]
                                          the owner's and the agents' the installation names for it: for one
                                          session of such an agent, for an hour at most, the meter forges the
                                          standing on its answers (ADR 0088); off undoes it at once
dispatcher account hold NAME 'WHY' [--now]   the owner's, his machine's and the agents' the installation names: tell the
                                          proxy to hold another account. Every live conversation loses its prompt
                                          cache; --now: though sessions are in the middle of a turn
` + maintenanceUsage + `
dispatcher plan [--json]                  the owner's: the plan of the model's budget: each account's windows, which
                                          account the proxy should hold now and over the days ahead, what a reset loses
dispatcher limits [--pace] [--json]       each account's price of a point of each window, in list-price dollars, as
                                          measured from what was spent while its readings moved; resets made outside
                                          the installation; --pace: what the strongest model's pace would allow (shadow);
                                          prices and target as this client's DISPATCHER_LIMITS_PRICES and _TARGET say
dispatcher usage pods|pressure|waits [--window 24h|--since T [--until T]] [--by kind,agent] [--json]
                                          the owner's and the readers': what the node's pods used (memory working set
                                          and CPU, median, 95th percentile and most, by kind and agent), each node's
                                          pressure by hour against the pods that ran, and the waits for a place in a
                                          pool, to be scheduled and for a build slot (ADR 0132)

The session lifecycle's tasks (ADR 0099; only where an agent's entry says lifecycle: sessions):
dispatcher tiers split-report [--since 168h]
dispatcher task create 'TITLE' --done 'CRITERION' [--brief 'TEXT'|-] [--agent A] [--tier T|--model M] [--fixed-tier] [--effort LEVEL]
        [--budget TOKENS] [--deadline 2h|TIME] [--parent ID] [--top] [--scope repo:HOST/OWNER/NAME]
                                          the owner's, his machine's, an agent's whose entry says addsItems (on the
                                          owner's behalf, so many a day); in a task's session: a child of its task, at
                                          most three deep, on its parent's budget and deadline (--top: a top-level one);
                                          --tier: a tier of the installation's (check, scoped, work, hard), its model
                                          and effort; a tier's name given as --model is the same; --scope: the
                                          repository its sessions' memory is about (CMEM_SCOPE), over the agent's;
                                          a child or a task --follows takes its parent's, or that task's
dispatcher task create 'DECIDE: QUESTION' --decide --brief-file FILE
                                          in a task's session: a child on the strongest model to make a decision the
                                          session could not after gathering data (one per task unless given more); it
                                          decides, or escalates to the owner, who is told
dispatcher task [list] [--since 72h] [--json] [--items]
                                          the tasks as trees, escalated, failed and stalled first; --items: and the
                                          owner's list (carman queue)
dispatcher task show ID [--json]          one task: its brief, result, children, sessions and interventions
dispatcher task cancel ID ['WHY']         the owner's, the parent's session's, its creator's; its children are cancelled
                                          after a grace unless settled
dispatcher task settle ID collect|cancel|hand ['NOTE']
                                          a child, by its parent's session or the owner: take its result, cancel it, or
                                          hand it to the owner. A task does not finish while a child is not settled
dispatcher task finish ID done|failed 'FIRST LINE' [--report FILE|-] [--link URL]...
dispatcher task progress ID 'LINE'        its own session's: where it is, for the owner's view
dispatcher task state ID open|waiting|escalated ['WHAT']   its own session's or the owner's
dispatcher task ask ID [--budget TOKENS] [--deadline 2h|TIME] [--children N] [--strongest N] 'WHY'
                                          its own session's: ask for more, with what is done and left, of its parent's
                                          session (or the owner, for a top-level task or --strongest)
dispatcher task extend ID [--budget TOKENS] [--deadline 2h|TIME] [--children N] [--strongest N]
                                          the owner's; a parent's session for its child, from its own remainder (not
                                          --strongest). A task held after a hand-over goes on in a new session

What the model's usage is for: the owner's priorities, each a share of the usage and what is to be done under it:
dispatcher priority [list]                    the priorities, their parts of the usage, and what waits under each, in order
dispatcher priority set NAME --share N [--default] [--note 'WORDS']
                                              the owner's or his machine's: make or change one; a part is a share of the sum
dispatcher priority remove NAME               the same: remove one with nothing waiting under it
dispatcher priority add NAME 'WHAT' [--hard] [--tier T|--model M] [--fixed-tier] [--effort LEVEL] [--kind LABEL] [--scope repo:HOST/OWNER/NAME] [--agent A] [--budget TOKENS] [--first]
                                              the same: something to be done under it; --hard: for the strongest model;
                                              --scope: the repository its run's memory is about, over the agent's;
                                              --agent: one of the queue's agents (queue.agents), else its default;
                                              --budget: its task's budget, in weighted tokens (5M, 800k).
                                              An agent whose entry says addsItems: N may too, N a day, on the owner's
                                              behalf: recorded and sent as its, with its session (not --first);
                                              for the strongest model, only within its addsHardItems
dispatcher priority start|done ID ['NOTE']    an item is begun or finished (an agent may say this of its own work)
dispatcher priority drop|first ID             the owner's: not to be done; or before the others of its priority (an
                                              agent may drop an item it added, while it waits)
dispatcher priority again ID                  the owner's: an item that failed waits again (the queue takes nothing twice by itself)

dispatcher supervise                      the first process of a lifecycle session's pod (the runner's Job gives it
                                          what it needs): runs the harness a turn at a time, ends the pod after the grace
dispatcher run --detach --timeout D -- COMMAND [ARG...]   in such a pod: a command registered
                                          with the supervisor, run beside the session; its exit wakes the session
dispatcher run --list                     the registered commands that run
dispatcher attach SESSION                 in such a pod: open the session at this terminal (what agent-view runs there
                                          for carman go), waiting while a turn of it runs
dispatcher meter                          the egress proxy's meter of model use (ADR 0050)
dispatcher harness child NAME             for child-harness: the harness, model and effort a child on NAME (a tier, or a
                                          model on the first harness) runs with, one a line; exit 2 and why where this
                                          pod may not start it (ADR 0148, decision 9)
dispatcher harness codex-home [--home DIR] [--model M] [--effort E] [--mcp FILE] [--plugins 'P@M ...']
                                          lay a start on Codex's config.toml (MCP servers from the first harness's
                                          JSON), placeholder sign-in and instructions in its CODEX_HOME (decision 5),
                                          and of the plugins (AGENT_PLUGINS) their skills and MCP servers (decision 10)
dispatcher harness show [--json]          the harness's versions (ADR 0176): the one promoted, the
                                          channel's, the candidate and its state, since when pods are behind the channel
dispatcher harness promote|hold VERSION 'WHY'
                                          the owner's: promote a version (the warm tag is moved to it at once) or hold
                                          it on every agent image
dispatcher harness promotion|report FILE|vetted FILE
                                          the warm job's and harness-vet's: the version promoted; a warm run's report;
                                          a vetting's verdict (from a pod of its task's own session)
dispatcher stand-in                     a stand-in for the model's API, for a trial's proxy and meter: the API's shapes,
                                          no model; "stand-in ask [--model M] [--stream] [--session ID] [--hour] [--max-tokens N] [--account NAME] [--standing]" sends it one message through the proxy
dispatcher ready [--for 20s] [-- COMMAND ARG...]   first in a pod: wait until the dispatcher, the memory and the proxy
                                          answer (a pod just made is not known to the network at once), then run COMMAND
dispatcher caches trim [--bound SIZE] [--keep 1h] [--every 1h --loop]
                                          in an agent's pod: bring each regenerable cache (Go's build cache, npm's,
                                          pnpm's store, pip's) over the bound (AGENT_CACHE_BOUND) down to three
                                          quarters of it, oldest first, never what was used or written within --keep
                                          (ADR 0124); --loop: again every --every until ended
dispatcher tree add --task ID URL [--sparse DIR,DIR] [--base BRANCH] [--json]
                                          in a pod of an agent with sharedWork: the task's worktree of the repository
                                          in the work tree its sessions share (AGENT_SHARED_WORK), on the branch
                                          task/ID, made or found (its mirror cloned or fetched under a lock), and what a
                                          sweep kept of it put back (ADR 0142)
dispatcher tree list [--json]             the tasks' worktrees there, and the swept tasks whose keeping is there
dispatcher tree sweep [--after 1h] [--keep 2160h]
                                          remove the worktrees of tasks finished --after ago with no session in a pod,
                                          keeping first what no remote has (the supervisor does it hourly)
dispatcher source [--print]               a watch's job (ADR 0063): ask the source WATCH describes and tell the dispatcher
                                          a digest of what was kept; --print only prints it
dispatcher tool-cache fetch|smoke|place --cache DIR --stage DIR --results DIR
                                          a step of the tool cache's job (ADR 0123), for the tools TOOL_CACHE lists

Messages (ADR 0045), as this session (DISPATCHER_SESSION) or as the owner;
on the owner's machine (ADR 0049) with DISPATCHER_URL, DISPATCHER_TOKEN (the
host role's) and DISPATCHER_PLACE:
dispatcher peers [--since 168h] [--all]   who is worth writing to: running sessions, and of the rest the latest of each
                                          AGENT/NAME or one a message was exchanged with; --all: every session seen
dispatcher send TO 'TEXT' [--answers ID] [--again-after-limit] [--kind LABEL]
                                          TO: owner, an agent's name, AGENT/SESSION-NAME or session/ID; TEXT - reads stdin;
                                          --again-after-limit: if its run stops at the plan's usage limit, sent again once after the reset
dispatcher send --at TIME TO 'TEXT'       the same, sent at TIME: a clock time in UTC (15:40), a date and time
                                          (2026-01-02T15:04Z), or how long from now (90m). TO may be the sender itself
dispatcher timed                          the messages of yours that wait for their time (the owner: everyone's)
dispatcher timed cancel ID                cancel one
dispatcher reply ID 'TEXT'                answer a message, to whoever sent it
dispatcher inbox [--read]                 what is unread for me; --read marks it read
dispatcher read ID...                     mark messages read
dispatcher message ID [--body | --from]   what became of a message, and its answers; or only its text, or its sender
dispatcher watch SESSION                  be told, by a message, when it next goes idle
dispatcher lift SENDER                    the owner: lift the limit on runs a sender's messages start
dispatcher whoami                         what the dispatcher makes of this caller
dispatcher opening [NAME] [--agent AGENT] [--of SESSION-ID] [--in POD-OR-JOB] [--how WORDS] [--from WORDS]
                                          say that this caller opens, or opens again, a session, before it does: the
                                          dispatcher knows who speaks by the token, and puts the word on the session's
                                          record when it starts (peers ends its line with "opened by ..."); an agent's
                                          pod speaks of its own agent's sessions. agent-open and carman go say it.
                                          --in: for a start in that pod, or a pod of that Job, only (agent resume)
dispatcher closing [NAME] [--agent AGENT] [--of SESSION-ID] [--how WORDS]
                                          the same of closing or forgetting one (agent-open --forget and --close say it)
dispatcher attend [--every 10s] [--once]  in a standing agent's pod: say when a session's harness has gone, open again
                                          a remembered session a message waits for (ADR 0053), and type a line into the
                                          window of an idle one with no listener that a message waits for
dispatcher reopen [--at-once 3] [--settle 90s] [--wait 2m] [--list FILE] [--open 'CMD'] [--started TIME|none]
                                          at a standing agent's pod's start (agent-open --start): open again, a few at
                                          a time, the sessions the dispatcher says were open when the last pod went
                                          (or this pod's container, before it started at TIME: read from /proc if not
                                          given) and those the pod remembers; say which were not, and why (ADR
                                          0129)
dispatcher reopen --note CONVERSATION [--ran FILE] [--started TIME|none]
                                          what a session resumed from CONVERSATION is told first if it was last
                                          written before this container started (TIME): that the pod restarted, and
                                          what of the session's ended with it (ADR 0136); nothing if not,
                                          nor if FILE (touched as its harness starts) was written since
dispatcher hook claude-code [--wait D]    the harness's hook that carries messages into a running session
dispatcher hook codex                     the same on Codex, from its managed hooks (ADR 0148)
dispatcher attend [--notify 'CMD']        on the owner's machine (DISPATCHER_PLACE and the place's token): say when a
                                          session's harness has gone; opens nothing. CMD, or DISPATCHER_ATTEND_NOTIFY,
                                          is run as CMD NAME COUNT (DISPATCHER_NOTIFY_FIRST: the first one's first line)
                                          for messages that wait for a session of that name that is not running there

The node's build slots (ADR 0133):
` + slotUsage + `

The list of improvements to the platform (ADR 0058):
` + improveUsage

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("say what to do:\n" + usage)
	}
	if args[0] == "serve" {
		return serve(ctx)
	}
	if args[0] == "supervise" {
		return supervise(ctx)
	}
	if args[0] == "run" {
		return runCmd(args[1:])
	}
	if args[0] == "attach" {
		return attachCmd(args[1:])
	}
	if args[0] == "meter" {
		if len(args) > 1 {
			if len(args) == 2 && args[1] == "ready" {
				return meterReady()
			}
			return errors.New("say: dispatcher meter, or dispatcher meter ready")
		}
		return meterCmd(ctx)
	}
	if args[0] == "reading" && slices.Contains(args[1:], "--codex") {
		// The plan's standing of Codex, which the meter records as it
		// passes: no harness, no model, no token of the dispatcher's.
		return readCodex(ctx, sourceClient(), "", os.Stdout)
	}
	if args[0] == "reading" && slices.Contains(args[1:], "--due") {
		due, err := dueModels(os.Getenv("USAGE_MODELS"), time.Now().UTC().Hour())
		if err == nil {
			// --accounts: where the proxy's meter reads an account by its
			// name, each model for each account (MODEL=HOURS@ACCOUNT).
			due = notFresh(ctx, due, time.Now(), os.Stderr, slices.Contains(args[1:], "--accounts"), os.Getenv("USAGE_ALL") != "")
		}
		for _, m := range due {
			fmt.Println(m)
		}
		return err
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Println(usage)
		return nil
	}
	if args[0] == "reopen" {
		_, flags, err := parse(args[1:])
		if err != nil {
			return err
		}
		return reopenCmd(ctx, flags, os.Stdout)
	}
	if args[0] == "attend" {
		_, flags, err := parse(args[1:])
		if err != nil {
			return err
		}
		return attendCmd(ctx, flags)
	}
	switch args[0] {
	case "hook", "peers", "send", "reply", "inbox", "read", "message", "watch", "whoami", "take", "answer", "session", "lift", "timed", "opening", "closing":
		// Decision 9's managed hook (hook codex --permit [--rules FILE]):
		// it asks nobody, reads nothing of the environment, and ends the
		// process itself, 2 for whatever it is not sure of.
		if rules, ok := permitArgs(args); ok {
			os.Exit(hookCodexPermit(os.Stdin, os.Stdout, os.Stderr, rules))
		}
		pos, flags, err := parse(args[1:])
		if err != nil {
			return err
		}
		if args[0] == "hook" {
			// Codex's (ADR 0148, decision 7); any other word is the first
			// harness's, as its settings name it (claude-code).
			if len(pos) > 0 && pos[0] == string(harness.Codex) {
				return hookCodex(ctx, os.Stdin, os.Stdout)
			}
			return hook(ctx, flags)
		}
		mc, err := client()
		if err != nil {
			return err
		}
		return messages(ctx, mc, args[0], pos, flags)
	}
	if args[0] == "stand-in" {
		return standInCmd(ctx, args[1:])
	}
	if args[0] == "harness" && len(args) > 1 && slices.Contains([]string{"show", "promote", "hold", "promotion", "report", "vetted"}, args[1]) {
		// The harness's vetting (ADR 0176): what the
		// dispatcher keeps, by the caller's own token.
		pos, flags, err := parse(args[2:])
		if err != nil {
			return err
		}
		mc, err := client()
		if err != nil {
			return err
		}
		return harnessVetCmd(ctx, mc, args[1], pos, flags, os.Stdout)
	}
	if args[0] == "harness" {
		return harnessCmd(args[1:], os.Getenv, os.Stdin, os.Stdout, os.Stderr)
	}
	if args[0] == "slot" {
		return slotCmd(ctx, args[1:])
	}
	if args[0] == "slots" {
		pos, flags, err := parse(args[1:])
		if err != nil {
			return err
		}
		mc, err := client()
		if err != nil {
			return err
		}
		return slotsCmd(ctx, mc, pos, flags, os.Stdout)
	}
	if args[0] == "tree" {
		pos, flags, err := parse(args[1:])
		if err != nil {
			return err
		}
		return treeCmd(ctx, os.Getenv, pos, flags, os.Stdout)
	}
	if args[0] == "caches" {
		pos, flags, err := parse(args[1:])
		if err != nil {
			return err
		}
		return cachesCmd(ctx, os.Getenv, pos, flags, os.Stdout)
	}
	if args[0] == "ready" {
		return readyCmd(ctx, args[1:])
	}
	if args[0] == "tool-cache" {
		pos, flags, err := parse(args[1:])
		if err != nil {
			return err
		}
		return toolCacheCmd(ctx, pos, flags)
	}
	if args[0] == "source" {
		_, flags, err := parse(args[1:])
		if err != nil {
			return err
		}
		return sourceCmd(ctx, flags)
	}
	if args[0] == "improve" {
		if slices.Contains(args[1:], "--help") || slices.Contains(args[1:], "-h") || slices.Contains(args[1:], "help") {
			fmt.Println(improveUsage)
			return nil
		}
		pos, flags, err := parse(args[1:])
		if err != nil {
			return err
		}
		mc, err := client()
		if err != nil {
			return err
		}
		return improveCmd(ctx, mc, pos, flags)
	}
	if args[0] == "notice" {
		if len(args) == 3 && args[1] == "--routine-questions" {
			pod, _ := os.Hostname()
			fmt.Print(routineNotice(args[2], os.Getenv("CMEM_ROUTINE_SESSION"), os.Getenv("DISPATCHER_SESSION_NAME"), pod, os.Getenv("DISPATCHER_NOTICE_SHORT_ANSWERS") == "off"))
			return nil
		}
		pos, flags, err := parse(args[1:])
		if err != nil {
			return err
		}
		mc, err := client()
		if err != nil {
			return err
		}
		return noticeCmd(ctx, mc, pos, flags)
	}
	if args[0] == "maintenance" {
		pos, flags, err := parse(args[1:])
		if err != nil {
			return err
		}
		mc, err := client()
		if err != nil {
			return err
		}
		return maintenanceCmd(ctx, mc, pos, flags, os.Stdout)
	}
	if args[0] == "account" {
		pos, flags, err := parse(args[1:])
		if err != nil {
			return err
		}
		mc, err := client()
		if err != nil {
			return err
		}
		return accountCmd(ctx, mc, pos, flags)
	}
	if args[0] == "task" {
		pos, flags, err := parse(args[1:])
		if err != nil {
			return err
		}
		mc, err := client()
		if err != nil {
			return err
		}
		return taskCmd(ctx, mc, pos, flags, os.Stdout)
	}
	if args[0] == "priority" {
		pos, flags, err := parse(args[1:])
		if err != nil {
			return err
		}
		mc, err := client()
		if err != nil {
			return err
		}
		return priorityCmd(ctx, mc, pos, flags)
	}
	// What is deployed is read by whoever may write messages: an agent's pod
	// shows the token the cluster gave it, as for a message. (Recording a
	// deploy is the owner's, below.)
	if args[0] == "deployed" && len(args) == 1 {
		mc, err := client()
		if err != nil {
			return err
		}
		return deployed(ctx, mc, nil, nil, os.Stdin)
	}
	c := &api.Client{URL: os.Getenv("DISPATCHER_URL"), Token: os.Getenv("DISPATCHER_TOKEN")}
	if args[0] == "tiers" || args[0] == "status" || args[0] == "log" || args[0] == "plan" || args[0] == "limits" || args[0] == "notices" || args[0] == "usage" {
		// What is read, an agent the installation names as a reader reads
		// too, by its pod's own token (dispatcher.readers): that token
		// wherever the pod has one, also beside DISPATCHER_TOKEN. A job's
		// pod, and so each pod of the session lifecycle (a start, an
		// attach: ADR 0099), which is made from the job's template, has
		// both, and DISPATCHER_TOKEN there is the token all agents share,
		// which names no agent and reads none of this. No pod is given the
		// owner's token; a command run as the owner where a pod's token is
		// at hand says DISPATCHER_IDENTITY=/dev/null.
		mc, err := client()
		if err != nil {
			return err
		}
		c = mc
	}
	if args[0] == "reading" {
		// A reading is taken only from the reading job's pod, by its own
		// token (ADR 0116).
		if mc, err := client(); err == nil {
			c = mc
		}
	}
	if c.URL == "" || c.Token == "" {
		return errors.New("set DISPATCHER_URL and DISPATCHER_TOKEN")
	}
	pos, flags, err := parse(args[1:])
	if err != nil {
		return err
	}
	switch args[0] {
	case "submit":
		return submit(ctx, c, pos, flags)
	case "emit":
		return emit(ctx, c, pos, flags)
	case "tiers":
		if len(pos) != 1 || pos[0] != "split-report" {
			return errors.New("say: dispatcher tiers split-report [--since 168h]")
		}
		return splitReport(ctx, c, one(flags, "since", "168h"), os.Stdout)
	case "status":
		return status(ctx, c, pos)
	case "log":
		return logCmd(ctx, c, flags)
	case "notices":
		return noticesCmd(ctx, c, flags, os.Stdout)
	case "reading":
		return observe(ctx, c, flags)
	case "limit":
		return limitCmd(ctx, c, pos, flags)
	case "plan":
		return planCmd(ctx, c, flags)
	case "limits":
		return limitsCmd(ctx, c, flags)
	case "usage":
		return usageCmd(ctx, c, pos, flags, os.Stdout)
	case "deployed":
		return deployed(ctx, c, pos, flags, os.Stdin)
	case "dump":
		resp, err := c.Raw(ctx, http.MethodGet, "/v1/dump", nil, nil)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, err = io.Copy(os.Stdout, resp.Body)
		return err
	}
	return fmt.Errorf("unknown command %q:\n%s", args[0], usage)
}

// parse splits arguments into positional ones and --name value flags; a
// flag may be repeated.
func parse(args []string) ([]string, map[string][]string, error) {
	var pos []string
	flags := map[string][]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, ok := strings.CutPrefix(a, "--")
		if !ok {
			pos = append(pos, a)
			continue
		}
		if n, v, ok := strings.Cut(name, "="); ok {
			flags[n] = append(flags[n], v)
			continue
		}
		if name == "read" || name == "all" || name == "once" || name == "body" || name == "from" || name == "print" || name == "stream" || name == "hour" || name == "again-after-limit" || name == "failed" || name == "json" || name == "default" || name == "hard" || name == "first" || name == "now" || name == "standing" || name == "fixed-tier" || name == "top" || name == "items" || name == "decide" || name == "pace" || name == "loop" || name == "maker" { // a switch, not a flag with a value
			flags[name] = append(flags[name], "yes")
			continue
		}
		if i+1 >= len(args) {
			return nil, nil, fmt.Errorf("--%s needs a value", name)
		}
		flags[name] = append(flags[name], args[i+1])
		i++
	}
	return pos, flags, nil
}

func one(flags map[string][]string, name, def string) string {
	if v := flags[name]; len(v) > 0 {
		return v[len(v)-1]
	}
	return def
}

func submit(ctx context.Context, c *api.Client, pos []string, flags map[string][]string) error {
	if len(pos) < 1 || len(pos) > 2 {
		return errors.New("say: submit CLASS [ID]")
	}
	req := api.SubmitRequest{Class: pos[0], AttemptTimeout: one(flags, "timeout", "1h")}
	req.ID = pos[0] + "-" + time.Now().UTC().Format("20060102-150405")
	if len(pos) == 2 {
		req.ID = pos[1]
	}
	if p := one(flags, "priority", ""); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil {
			return fmt.Errorf("--priority is a whole number: %w", err)
		}
		req.Priority = n
	}
	if d := one(flags, "start-within", ""); d != "" {
		within, err := time.ParseDuration(d)
		if err != nil {
			return err
		}
		req.StartBy = time.Now().Add(within)
	}
	if a := one(flags, "after", ""); a != "" {
		req.After, req.AfterWithin = a, one(flags, "after-within", "1h")
	}
	var payload kube.Payload
	for _, kv := range flags["env"] {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return fmt.Errorf("--env is NAME=VALUE, got %q", kv)
		}
		if payload.Env == nil {
			payload.Env = map[string]string{}
		}
		payload.Env[k] = v
	}
	payload.Args = flags["arg"]
	if payload.Env != nil || payload.Args != nil {
		req.Payload, _ = json.Marshal(payload)
	}
	var t api.Task
	if err := c.Do(ctx, http.MethodPost, "/v1/tasks", nil, req, &t); err != nil {
		return err
	}
	fmt.Printf("submitted %s (%s): %s\n", t.ID, t.Class, describe(t))
	return nil
}

func emit(ctx context.Context, c *api.Client, pos []string, flags map[string][]string) error {
	if len(pos) != 1 {
		return errors.New("say: emit TYPE [--subject S] [--id ID] [--source S] [--data JSON]")
	}
	req := api.EmitRequest{Type: pos[0], Subject: one(flags, "subject", ""), ID: one(flags, "id", ""), Source: one(flags, "source", "")}
	if d := one(flags, "data", ""); d != "" {
		if !json.Valid([]byte(d)) {
			return errors.New("--data is JSON")
		}
		req.Data = json.RawMessage(d)
	}
	var out struct{ ID string }
	if err := c.Do(ctx, http.MethodPost, "/v1/events", nil, req, &out); err != nil {
		return err
	}
	fmt.Println("emitted", out.ID)
	return nil
}

// describe says where a task is, and why it is not running.
func describe(t api.Task) string {
	s := string(t.State)
	if t.Split != "" {
		s += ", " + t.Split
	}
	if t.Attempt > 0 {
		s += fmt.Sprintf(", attempt %d", t.Attempt)
	}
	switch {
	case t.Reason == string(dispatch.ReasonLimit):
		s += ": the running limit is reached"
	case t.Reason == string(dispatch.ReasonAfter):
		s += fmt.Sprintf(": after %s, which has not ended (waits at most %s from its submission)", t.Detail, t.AfterWithin)
	case t.Wait != nil:
		s += fmt.Sprintf(": waiting for %s %s until %s", t.Wait.Type, t.Wait.Subject, t.Wait.Deadline.Format(time.RFC3339))
	case t.Reason == string(dispatch.ReasonAdmission) && disk.WaitsForDisk(t.Detail):
		// A session's start held for disk, as for a place (ADR
		// 0141).
		s += ": waiting " + t.Detail
	case t.Reason != "":
		s += ": " + t.Reason
		if t.Detail != "" {
			s += ": " + t.Detail
		}
	}
	return s
}

func status(ctx context.Context, c *api.Client, pos []string) error {
	if len(pos) == 1 {
		var t api.Task
		if err := c.Do(ctx, http.MethodGet, "/v1/tasks/"+url.PathEscape(pos[0]), nil, nil, &t); err != nil {
			return err
		}
		fmt.Printf("%s (%s, priority %d): %s\n", t.ID, t.Class, t.Priority, describe(t))
		return nil
	}
	if err := standing(ctx, c); err != nil {
		return err
	}
	if err := refusedClients(ctx, c, os.Stdout); err != nil {
		return err
	}
	slotsStatus(ctx, c, os.Stdout)
	diskStatus(ctx, c, os.Stdout)
	harnessStatus(ctx, c, os.Stdout)
	for _, state := range []dispatch.State{dispatch.Running, dispatch.Pending, dispatch.Waiting} {
		var ts []api.Task
		if err := c.Do(ctx, http.MethodGet, "/v1/tasks", url.Values{"state": {string(state)}}, nil, &ts); err != nil {
			return err
		}
		fmt.Printf("%s: %d\n", state, len(ts))
		for _, t := range ts {
			fmt.Printf("  %s (%s, priority %d): %s\n", t.ID, t.Class, t.Priority, describe(t))
		}
	}
	var runs []api.Record
	if err := c.Do(ctx, http.MethodGet, "/v1/events", url.Values{"type": {kube.TypeJobEnded}, "last": {"15"}}, nil, &runs); err != nil {
		return err
	}
	fmt.Println("last runs:")
	ended := make([]kube.JobEnded, len(runs))
	for i, r := range runs {
		_ = json.Unmarshal(r.Data, &ended[i])
	}
	// The log has them in the order they were seen, which for Jobs found
	// when the service started is not the order they ended in.
	slices.SortStableFunc(ended, func(a, b kube.JobEnded) int { return a.Ended.Compare(b.Ended) })
	for _, j := range ended {
		took := ""
		if j.Started != nil {
			took = j.Ended.Sub(*j.Started).Round(time.Second).String()
		}
		code := ""
		if j.ExitCode != nil {
			code = fmt.Sprintf(" exit %d", *j.ExitCode)
		}
		reason := ""
		if j.Reason != "" {
			reason = " (" + j.Reason + ")"
		}
		if j.Why != nil && j.Why.Killed != "" {
			reason += " killed for its " + j.Why.Killed
		}
		outcome := j.Outcome
		if j.Outcome != "succeeded" && j.EndedBy != "" {
			// Not a failure of its own: the dispatcher ended it on purpose.
			outcome, reason = "ended", " by the dispatcher: "+j.EndedBy
		} else if j.Outcome != "succeeded" && j.Session != "" && j.Why != nil && j.Why.Killed == "deadline" {
			// A session's pod at its deadline: an ordinary end of the pod.
			outcome, reason = "ended", " at its deadline, a session's pod (the session goes on in the next)"
		}
		fmt.Printf("  %s  %-22s %-9s%s%s  %s  %s, by %s\n", j.Ended.UTC().Format("2006-01-02 15:04"), j.Template, outcome, reason, code, took, j.Job, j.By)
	}
	return nil
}

// refusedClients says which pods' clients the dispatcher is refusing again
// and again, as its log records it (client.refused with no
// client.refused.ended): their sessions hear no message while idle.
func refusedClients(ctx context.Context, c *api.Client, out io.Writer) error {
	var began, ended []api.Record
	if err := c.Do(ctx, http.MethodGet, "/v1/events", url.Values{"type": {message.TypeClientRefused}, "last": {"100"}}, nil, &began); err != nil {
		return err
	}
	if len(began) == 0 {
		return nil
	}
	if err := c.Do(ctx, http.MethodGet, "/v1/events", url.Values{"type": {message.TypeClientRefusedEnded}, "last": {"200"}}, nil, &ended); err != nil {
		return err
	}
	done := map[string]bool{}
	for _, e := range ended {
		done[strings.TrimPrefix(e.ID, message.TypeClientRefusedEnded+"/")] = true
	}
	var lines []string
	for _, b := range began {
		var r message.Refusal
		if done[strings.TrimPrefix(b.ID, message.TypeClientRefused+"/")] || json.Unmarshal(b.Data, &r) != nil {
			continue
		}
		who := ""
		if r.Agent != "" {
			who = fmt.Sprintf(" (agent %s, %d session(s))", r.Agent, len(r.Sessions))
		}
		lines = append(lines, fmt.Sprintf("  pod %s%s, since %s: %s", r.Pod, who, r.Since.UTC().Format("2006-01-02 15:04 UTC"), r.Why))
	}
	if len(lines) == 0 {
		return nil
	}
	fmt.Fprintf(out, "refused again and again: %d pod(s) with a client the dispatcher refuses; a listener or the watcher there may hear nothing (peers says which sessions do not listen)\n%s\n", len(lines), strings.Join(lines, "\n"))
	return nil
}

func logCmd(ctx context.Context, c *api.Client, flags map[string][]string) error {
	q := url.Values{}
	for _, name := range []string{"after", "type", "limit", "last"} {
		if v := one(flags, name, ""); v != "" {
			q.Set(name, v)
		}
	}
	if !q.Has("after") && !q.Has("last") {
		q.Set("last", "50")
	}
	var recs []api.Record
	if err := c.Do(ctx, http.MethodGet, "/v1/events", q, nil, &recs); err != nil {
		return err
	}
	for _, r := range recs {
		fmt.Printf("%d  %s  %-18s %-28s %s  %s\n", r.Seq, r.Time.UTC().Format(time.RFC3339), r.Type, r.Subject, r.Source, r.Data)
	}
	return nil
}

func duration(name string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(name)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}
	return d, nil
}

// noCluster is the starter outside a cluster: every start fails, and says why.
type noCluster struct{ err error }

func (n noCluster) Start(context.Context, dispatch.Attempt) error { return n.err }

func serve(ctx context.Context) error {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	tokens, err := api.ParseTokens(os.Getenv("DISPATCHER_TOKENS"))
	if err != nil {
		return fmt.Errorf("DISPATCHER_TOKENS: %w", err)
	}
	// The host role's token is apart, so that a build from before it reads
	// DISPATCHER_TOKENS as it was (the way back of deploy/RECOVERY.md).
	if t := os.Getenv("DISPATCHER_HOST_TOKEN"); t != "" {
		tokens[t] = api.RoleHost
	}
	ownerSHA256, err := ownerHash(tokens, os.Getenv("DISPATCHER_OWNER_SHA256"))
	if err != nil {
		return err
	}
	maxRunning := 1
	if v := os.Getenv("DISPATCHER_MAX_RUNNING"); v != "" {
		if maxRunning, err = strconv.Atoi(v); err != nil || maxRunning < 1 {
			return errors.New("DISPATCHER_MAX_RUNNING is a positive whole number")
		}
	}
	// How long the cluster keeps a finished Job the dispatcher makes, at
	// most (agent.keepFinishedSeconds; ADR 0158).
	var keepFinished int64
	if v := os.Getenv("DISPATCHER_KEEP_FINISHED"); v != "" {
		if keepFinished, err = strconv.ParseInt(v, 10, 64); err != nil || keepFinished < 0 {
			return errors.New("DISPATCHER_KEEP_FINISHED is a whole number of seconds")
		}
	}
	var opts pgxdispatch.Options
	if opts.Retention, err = duration("DISPATCHER_RETENTION", 30*24*time.Hour); err != nil {
		return err
	}
	if opts.RetentionUnowned, err = duration("DISPATCHER_RETENTION_UNOWNED", 180*24*time.Hour); err != nil {
		return err
	}
	// Messages and the sessions' own words about themselves (ADR 0045):
	// kept for a period of their own, from the values.
	messagesKept, err := duration("DISPATCHER_RETENTION_MESSAGES", 30*24*time.Hour)
	if err != nil {
		return err
	}
	// The limit on runs one sender's messages start.
	runsPerSender, _ := strconv.Atoi(os.Getenv("DISPATCHER_MESSAGE_RUNS"))
	runsPeriod, err := duration("DISPATCHER_MESSAGE_RUNS_PERIOD", message.DefaultRunsPeriod)
	if err != nil {
		return err
	}
	// How long a message may wait undelivered before its sender is told.
	waitNotice := time.Duration(-1)
	if v := os.Getenv("DISPATCHER_MESSAGE_WAIT_NOTICE"); v != "off" {
		if waitNotice, err = duration("DISPATCHER_MESSAGE_WAIT_NOTICE", message.DefaultWaitNotice); err != nil || waitNotice <= 0 {
			return errors.New("DISPATCHER_MESSAGE_WAIT_NOTICE is a duration, such as 10m, or off")
		}
	}
	opts.RetentionByType = retentionByType(messagesKept)
	improving, err := improve.ParseConfig(os.Getenv("DISPATCHER_IMPROVEMENT"))
	if err != nil {
		return fmt.Errorf("DISPATCHER_IMPROVEMENT: %w", err)
	}
	roomAge, err := parseDuration(improving.Usage.MaxAge, 2*time.Hour)
	if err != nil {
		return fmt.Errorf("DISPATCHER_IMPROVEMENT: usage.maxAge: %w", err)
	}
	build := os.Getenv("DISPATCHER_BUILD")
	if build == "" {
		build = "unnamed"
	}
	writers, err := message.ParseWriters(os.Getenv("DISPATCHER_WRITERS"))
	if err != nil {
		return fmt.Errorf("DISPATCHER_WRITERS: %w", err)
	}
	schedules, err := parseSchedules(os.Getenv("DISPATCHER_SCHEDULES"))
	if err != nil {
		return err
	}
	grace, err := duration("DISPATCHER_EXPECT_GRACE", time.Hour)
	if err != nil {
		return err
	}
	scheduled := map[string]bool{}
	for _, s := range schedules {
		scheduled[s.Template.Class] = true
	}

	var starter dispatch.Starter
	var check func(context.Context, dispatch.TaskSpec) error
	var checkSuspended func(context.Context, string) error
	var watcher *kube.Watcher
	var cluster messageCluster
	var verify func(context.Context, string) (message.Caller, error)
	var expect *kube.Expect
	var kubeStarter *kube.Starter
	var agentsOf *kube.Agents
	// The sessions of agents whose entry says lifecycle: sessions (ADR
	// 0099): known now, so that no Job of one is started
	// another way; the runner itself is made once the records are there.
	sessions, err := sessionRunningOf(os.Getenv)
	if err != nil {
		return err
	}
	namespace := os.Getenv("DISPATCHER_NAMESPACE")
	if err := kube.CheckSelector(os.Getenv("DISPATCHER_SELECTOR")); err != nil {
		return fmt.Errorf("DISPATCHER_SELECTOR: %w", err)
	}
	var kubeClient *kube.Client
	if client, err := kube.InCluster(namespace); err != nil {
		logger.Warn("starting no jobs and watching none", "reason", err)
		starter = noCluster{fmt.Errorf("this dispatcher is not in a cluster: %w", err)}
	} else {
		client.Selector = os.Getenv("DISPATCHER_SELECTOR")
		kubeClient = client
		s := &kube.Starter{Client: client, Scheduled: scheduled, KeepFinished: keepFinished}
		if sessions != nil {
			s.Amend = sessions.Amend
		}
		kubeStarter = s
		starter, check, checkSuspended = s, s.Check, s.CheckSuspended
		if sessions != nil {
			// A schedule's tick for a lifecycle agent runs its routines as
			// lifecycle tasks (ADR 0103).
			starter = routineStarter{next: s, sessions: sessions, schedules: schedules}
		}
		watcher = &kube.Watcher{Client: client, Log: logger}
		expect = &kube.Expect{Client: client, Log: logger, Grace: grace}
		namespace = client.Namespace
		agentsOf = &kube.Agents{Client: client}
		cluster = messageCluster{Client: client, agents: agentsOf}
		verify = (&kube.Verifier{Client: client}).Verify
	}

	// The admission rule reads the latest usage readings, from the database
	// opened below, and a class's ladder from its CronJob.
	var readings func(context.Context) ([]dispatch.Record, error)
	var readingsOf, readingsOn func(context.Context, string) ([]dispatch.Record, error)
	var judgedOf func(context.Context, string) ([]accountReadings, error)
	// The second provider's readings, of its one account (ADR 0148, slice
	// C6): what holds work on its tiers, and nothing else.
	var secondReadings func(context.Context) ([]dispatch.Record, error)
	var admission dispatch.Admission
	pacing, err := paceSettings()
	if err != nil {
		return err
	}
	if os.Getenv("DISPATCHER_ADMISSION") == "on" {
		rule := budgetRule{Below: 50, Above: 0.9, MaxAge: 2 * time.Hour,
			Readings:   func(ctx context.Context) ([]dispatch.Record, error) { return readings(ctx) },
			ReadingsOf: func(ctx context.Context, model string) ([]dispatch.Record, error) { return readingsOf(ctx, model) },
			Judged:     func(ctx context.Context, model string) ([]accountReadings, error) { return judgedOf(ctx, model) }}
		if kubeStarter != nil {
			rule.Models = kubeStarter.Models
		}
		if v := os.Getenv("DISPATCHER_ADMISSION_BELOW"); v != "" {
			if rule.Below, err = strconv.Atoi(v); err != nil {
				return fmt.Errorf("DISPATCHER_ADMISSION_BELOW: %w", err)
			}
		}
		if v := os.Getenv("DISPATCHER_ADMISSION_ABOVE"); v != "" {
			if rule.Above, err = strconv.ParseFloat(v, 64); err != nil || rule.Above <= 0 || rule.Above > 1 {
				return errors.New("DISPATCHER_ADMISSION_ABOVE is a utilization between 0 and 1")
			}
		}
		if rule.MaxAge, err = duration("DISPATCHER_ADMISSION_MAX_AGE", rule.MaxAge); err != nil {
			return err
		}
		switch rule.Mode = os.Getenv("DISPATCHER_ADMISSION_MODE"); rule.Mode {
		case "", "threshold":
			logger.Info("holding work below a priority while a usage window is high", "below", rule.Below, "above", rule.Above, "max_age", rule.MaxAge.String())
		case "curve":
			logger.Info("holding work below a priority while a usage window is ahead of its line", "below", rule.Below, "target", pacing.target, "soon", pacing.soon.String(), "max_age", rule.MaxAge.String())
		default:
			return errors.New("DISPATCHER_ADMISSION_MODE is threshold or curve")
		}
		rule.Target, rule.Soon = pacing.target, pacing.soon
		// Work on a tier of the second harness is held on its provider's
		// windows alone, and other work on none of them (ADR 0148, slice C6).
		second := budgetRule{Below: rule.Below, Above: rule.Above, Mode: rule.Mode, Target: rule.Target, Soon: rule.Soon, MaxAge: rule.MaxAge,
			Readings: func(ctx context.Context) ([]dispatch.Record, error) { return secondReadings(ctx) }, Models: rule.Models, PlanWide: true}
		byProvider := providerRule{first: rule, second: second}
		if set, err := modeltier.Parse(os.Getenv("DISPATCHER_TIERS")); err == nil && kubeStarter != nil {
			byProvider.Provider = func(ctx context.Context, task dispatch.TaskSpec) string {
				// A session's start and its wakes are on the session's own
				// tier, which the fallback by rule may have made another
				// than its class's (ADR 0148, slice C8, review S1).
				if tier := sessionTier(ctx, sessions, task); tier != "" {
					return providerOfTier(set, tier)
				}
				tier, err := kubeStarter.Tier(ctx, task)
				if err != nil {
					return ""
				}
				return providerOfTier(set, tier)
			}
		}
		if byProvider.Provider == nil {
			logger.Warn("the admission rule judges every task on the first provider's readings: the tiers cannot be read or no class's template can be, so no task is known to be on Codex")
		}
		admission = byProvider.admit
	}

	reserve := reserveRule{From: 60, MaxRunning: maxRunning}
	if v := os.Getenv("DISPATCHER_RESERVE_PLACES"); v != "" {
		if reserve.Places, err = strconv.Atoi(v); err != nil {
			return fmt.Errorf("DISPATCHER_RESERVE_PLACES: %w", err)
		}
	}
	if v := os.Getenv("DISPATCHER_RESERVE_FROM"); v != "" {
		if reserve.From, err = strconv.Atoi(v); err != nil {
			return fmt.Errorf("DISPATCHER_RESERVE_FROM: %w", err)
		}
	}
	if err := reserve.check(); err != nil {
		return err
	}
	if reserve.Places > 0 {
		admission = admitAll(reserve.admit, admission)
		logger.Info("keeping places for scheduled work", "places", reserve.Places, "from", reserve.From, "of", maxRunning)
	}
	// The nodes' free disk space (ADR 0124), where the values name lines
	// for it; started once the log is open. A setting it cannot read
	// leaves the watch off, said in the log, and not the dispatcher
	// stopped: the chart refuses such values.
	var diskWatcher *disk.Watch
	if os.Getenv("DISPATCHER_DISK_BELOW") != "" {
		if diskWatcher, err = diskWatch(os.Getenv, kubeClient, logger); err != nil {
			logger.Error("the node disk watch is off", "error", err)
			diskWatcher = nil
		}
	}
	// The disk as a place (ADR 0141): under the disk
	// watch's line, no new session starts; the watch keeps the gate, which
	// holds until its first pass. No gate where the watch is off: a gate
	// no watch keeps would hold for ever.
	var diskGate *disk.Gate
	if diskWatcher != nil && diskWatcher.Gate != nil {
		diskGate = diskWatcher.Gate
		admission = admitAll(admission, sessions.admitDisk(diskGate))
	}

	dbURL := os.Getenv("DISPATCHER_DATABASE_URL")
	// The database may be starting beside it: it is tried for two minutes.
	var d *pgxdispatch.Dispatcher
	for tries := 0; ; tries++ {
		d, err = pgxdispatch.OpenWith(ctx, dbURL, dispatch.Config{Starter: starter, Admission: admission, MaxRunning: maxRunning, Pools: sessions.pools()}, build, opts)
		if err == nil {
			break
		}
		if tries >= 40 || errors.Is(err, pgxdispatch.ErrSchemaNewer) || ctx.Err() != nil {
			return fmt.Errorf("opening the database: %w", err)
		}
		logger.Warn("opening the database; trying again", "error", err)
		select {
		case <-ctx.Done():
		case <-time.After(3 * time.Second):
		}
	}
	defer d.Kill() // nothing is flushed: the dispatcher is safe to stop at any moment
	// The account work that is admitted now goes out on: the one held, or,
	// where the meter binds sessions to accounts and that decides, the one
	// it says a new session is placed on (ADR
	// 0088). The admission rule and the queue's holds judge that account.
	var serving atomic.Pointer[api.Server] // the meter tells the server; it is made further down
	placing := func(model string) (string, bool) {
		if s := serving.Load(); s != nil {
			return s.PlacingOf(model)
		}
		return "", false
	}
	// Every account a session of a model may be placed on, where the meter
	// binds sessions and that decides (ADR 0108): the queue and
	// the admission rule admit work while one of them has room.
	placeable := func(model string) ([]string, bool) {
		if s := serving.Load(); s != nil {
			return s.PlaceableOf(model)
		}
		return nil, false
	}
	// The readings of an account: the one held, since it was, where none
	// is named or it is the one held; otherwise those that say they are
	// of it.
	readingsOn = func(ctx context.Context, account string) ([]dispatch.Record, error) {
		rs, err := lastOfFirst(ctx, d.Last, TypeUsageObserved, readingsKept)
		if err != nil {
			return nil, err
		}
		changed, err := d.Last(ctx, TypeModelAccount, 1)
		if err != nil {
			return nil, err
		}
		if account != "" && (len(changed) == 0 || changed[len(changed)-1].Subject != account) {
			return ofAccount(rs, account), nil
		}
		return sinceAccount(rs, changed), nil
	}
	// The readings of the account a session of a model goes out on (of
	// any model, where none is named).
	readingsOf = func(ctx context.Context, model string) ([]dispatch.Record, error) {
		account, live := placing(model)
		if !live {
			account = ""
		}
		return readingsOn(ctx, account)
	}
	readings = func(ctx context.Context) ([]dispatch.Record, error) { return readingsOf(ctx, "") }
	// Read once in a while, not for each item of each queue pass and each
	// task: the second provider's readings are few among the log's.
	secondCached := &cachedRecords{Every: 10 * time.Second, Read: func(ctx context.Context) ([]dispatch.Record, error) {
		return lastOf(ctx, d.Last, TypeUsageObserved, meter.ProviderCodex, secondKept)
	}}
	secondReadings = func(ctx context.Context) ([]dispatch.Record, error) {
		rs, err := secondCached.Get(ctx)
		if err != nil {
			return nil, err
		}
		_, mine := secondAccount(rs)
		return mine, nil
	}
	judgedOf = func(ctx context.Context, model string) ([]accountReadings, error) {
		names, live := placeable(model)
		if !live || len(names) < 2 {
			return nil, nil // one account: the readings of the one a session goes to
		}
		out := make([]accountReadings, 0, len(names))
		for _, n := range names {
			rs, err := readingsOn(ctx, n)
			if err != nil {
				return nil, err
			}
			out = append(out, accountReadings{Account: n, Readings: rs})
		}
		return out, nil
	}

	// The schedules are the ones the installation lists, and no others.
	if err := declareSchedules(ctx, d, schedules, checkSuspended, logger); err != nil {
		logger.Error("some schedules were not declared", "error", err)
	}

	work, cancel := context.WithCancel(ctx)
	defer cancel()
	if pacing.room {
		go watchRoom(work, readings, d.Emit, pacing.target, pacing.roomMin, logger)
		logger.Info("recording usage.room for a window expected to leave room unused", "target", pacing.target, "min", pacing.roomMin)
	}
	if os.Getenv("DISPATCHER_PLAN") == "on" {
		cfg, err := planSettings()
		if err != nil {
			return err
		}
		go watchPlan(work, func(ctx context.Context) ([]dispatch.Record, error) {
			return lastOfFirst(ctx, d.Last, TypeUsageObserved, planReadings)
		},
			func(ctx context.Context) ([]dispatch.Record, error) { return d.Last(ctx, TypeModelAccount, 200) },
			d.Emit, cfg, time.Now, time.Minute, logger)
		logger.Info("recording budget.plan when the account the plan would hold changes; nothing is switched", "reserve", cfg.Reserve, "ceiling", cfg.Ceiling)
	}
	if os.Getenv("DISPATCHER_LIMITS") == "on" {
		lc, err := limitsSettings()
		if err != nil {
			return err
		}
		go watchLimits(work, loadLimits(d.Last), d.Emit, lc, time.Now, 5*time.Minute, logger)
		logger.Info("recording each account's price of a point (limits.rate, limits.reset); the strongest model's pace in shadow only", "pace", lc.pace, "target", lc.cfg.Target)
	}
	if watcher != nil {
		// A Job the dispatcher ended on purpose (job.ending) is told so.
		watcher.Emit, watcher.Before = d.Emit, d.Before
		go watcher.Run(work)
	}
	if expect != nil {
		expect.Emit, expect.Marks, expect.Ended = d.Emit, d, d.JobsEnded
		go expect.Run(work)
	}
	contextName := os.Getenv("DISPATCHER_CONTEXT_NAME")
	if contextName == "" {
		contextName = "CONTEXT"
	}
	notices := &notice.Notifier{Log: d, Enabled: os.Getenv("DISPATCHER_NOTICES") == "on", Class: os.Getenv("DISPATCHER_NOTICE_CLASS"),
		Context: contextName, Namespace: namespace, Place: os.Getenv("DISPATCHER_PLACE"), Logger: logger,
		NoCarman: os.Getenv("DISPATCHER_NOTICE_SHORT_ANSWERS") == "off"}
	if notices.Class == "" {
		notices.Class = "notify"
	}
	// A session's pod at its deadline is withheld only where the runner
	// that puts it on record, and tells of cut work, runs.
	notices.SessionDeadlines = func() bool { return sessions != nil && sessions.run.Load() != nil }
	shapes, err := notice.Shapes(os.Getenv("DISPATCHER_NOTICE_WITHHOLD"))
	if err != nil {
		logger.Error("dispatcher.notices.withhold", "error", err)
	}
	notices.Withhold = shapes
	// The maintenance windows (ADR 0135): the
	// notices a planned stop explains are held while one is open. The
	// usage reading's Jobs (the chart's CronJob agent-usage) come back
	// with the next reading.
	windows := &maintenance.Service{Log: d, Namespace: namespace, Readings: []string{"agent-usage"}}
	notices.Maintenance = windows
	// The messages are made below, after the notifier runs: it reads them
	// through windowMessages when a window ends.
	var messages *message.Service
	var windowMessages atomic.Pointer[message.Service]
	if sessions != nil {
		// A lifecycle session idle when its pod went is not needed back
		// (ADR 0165).
		windows.Sessions = windowSessions{sessions: sessions, messages: windowMessages.Load}
	}
	notices.CanGo = func(ctx context.Context, id string) bool {
		if sessions != nil {
			if rec := sessions.records.Load(); rec != nil {
				if s, ok, err := rec.Session(ctx, id); err == nil && ok {
					return s.PassedTo == "" && s.Tier != records.TierForgotten
				}
			}
		}
		s, ok, err := d.GetSession(ctx, id)
		return err == nil && ok && s.Kind == "interactive" && (s.State != message.Ended || s.Name != "")
	}
	go notices.Run(work)
	// Where the dreamer's questions go before the owner (dreamer.questions,
	// ADR 0121): none named, to the owner.
	var questions message.Questions
	if raw := strings.TrimSpace(os.Getenv("DISPATCHER_QUESTIONS")); raw != "" {
		if err := json.Unmarshal([]byte(raw), &questions); err != nil || questions.Answerer == "" || questions.PerDay < 1 || questions.Budget < 1 {
			return fmt.Errorf("DISPATCHER_QUESTIONS is the answering agent, perDay and budget (ADR 0121): %q (%v)", raw, err)
		}
	}
	if w := diskWatcher; w != nil {
		w.Log = d
		go w.Run(work)
		if w.AdmitBelow > 0 {
			logger.Info("holding new sessions while the disk where their volumes are is under the line", "admit_below", w.AdmitBelow,
				"admit_on", w.AdmitOn, "admit_inodes_below", w.AdmitInodes)
		}
	}
	// The node's build slots (ADR 0133), where the values
	// keep them.
	// A setting it cannot read leaves them off, said in the log, and not
	// the dispatcher stopped: the chart refuses such values.
	buildSlots, err := slotConfig(os.Getenv)
	if err != nil {
		logger.Error("the build slots are off", "error", err)
	}
	var slotService *slots.Service
	if err == nil && buildSlots.Slots > 0 {
		slotService = &slots.Service{Store: d.Slots(), Config: buildSlots}
	}
	// What the node's pods use, the nodes' pressure and how long pods
	// waited to be scheduled (ADR 0132).
	if os.Getenv("DISPATCHER_USAGE") == "on" {
		if w, err := podUsageWatch(os.Getenv, d, d, kubeClient, logger); err != nil {
			logger.Error("the pods' usage is not recorded", "error", err)
		} else {
			go w.Run(work)
			logger.Info("recording each pod's memory and CPU and each node's pressure every minute", "sandbox", w.Sandbox)
		}
	}
	if cluster.Client != nil {
		messages = &message.Service{Store: d, Cluster: cluster, Context: contextName, Namespace: namespace, JobName: kube.JobName,
			Priority: 50, Timeout: 30 * time.Minute, Retention: messagesKept, Writers: writers, Place: os.Getenv("DISPATCHER_PLACE"), Log: logger,
			RunsPerSender: runsPerSender, RunsPeriod: runsPeriod, AgainAfterLimit: os.Getenv("DISPATCHER_MESSAGE_AGAIN_AFTER_LIMIT") == "true",
			WaitNotice: waitNotice,
			Questions:  questions}
		if sessions != nil {
			messages.Lifecycle = sessions
		}
		windowMessages.Store(messages)
	}

	// Triggers (ADR 0063): rules from the log to tasks, and the way in for
	// what watches saw and hooks were told. None unless the installation
	// writes some.
	rules, err := trigger.ParseRules(os.Getenv("DISPATCHER_RULES"))
	if err != nil {
		return fmt.Errorf("DISPATCHER_RULES: %w", err)
	}
	hooks, err := trigger.ParseHooks(os.Getenv("DISPATCHER_HOOKS"), func(name string) string {
		return os.Getenv("DISPATCHER_HOOK_SECRET_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_")))
	})
	if err != nil {
		return fmt.Errorf("DISPATCHER_HOOKS: %w", err)
	}
	var watches []string
	if v := os.Getenv("DISPATCHER_WATCHES"); v != "" {
		watches = strings.Split(v, ",")
	}
	outside := &trigger.Outside{Store: d, Watches: watches, Hooks: hooks}
	go (&trigger.Rules{Log: d, Rules: rules, Check: check, Logger: logger}).Run(work)
	if len(rules)+len(watches)+len(hooks) > 0 {
		logger.Info("triggers", "rules", len(rules), "watches", len(watches), "hooks", len(hooks))
	}
	list := &improve.Service{Store: d, Config: improving, Context: contextName, NoCarman: notices.NoCarman}
	if messages != nil {
		list.Sender = messages
	}
	switch {
	case improving.Usage.Rule == "room":
		list.Room = paceRoom(readings, func(ctx context.Context) ([]dispatch.Record, error) { return d.Last(ctx, TypeUsageRoom, 50) }, roomAge, time.Now)
	case improving.Usage.Below > 0:
		list.Room = usageRoom(readings, improving.Usage.Below, roomAge, time.Now)
	}
	proxyLimits, err := parseProxyLimits(os.Getenv("DISPATCHER_PROXY_LIMITS"))
	if err != nil {
		return err
	}
	// What the log holds of the model's accounts, as the plan reads it.
	modelAccounts := func(ctx context.Context) (meter.Logged, error) {
		rs, err := lastOfFirst(ctx, d.Last, TypeUsageObserved, planReadings)
		if err != nil {
			return meter.Logged{}, err
		}
		changes, err := d.Last(ctx, TypeModelAccount, 200)
		if err != nil {
			return meter.Logged{}, err
		}
		l := loggedAccounts(planOf(rs, changes, time.Now(), defaultPlan()))
		withPlacement(serving.Load(), &l)
		// When the proxy was last told which account to hold: told again,
		// the same one or another, the meter hears of it.
		if len(changes) > 0 {
			l.HeldAt = changes[len(changes)-1].Time
		}
		return l, nil
	}
	// The owner's list of what is to be done (ADR 0077), and, where the
	// installation says, the queue that works through it by itself (ADR
	// 0079). Off unless DISPATCHER_QUEUE names an agent.
	// An agent adds an item for an agent that it may write to (ADR 0115).
	priorities := &budget.Service{Store: d, Writers: writers}
	// Agents the installation lets add items on the owner's behalf, each
	// with how many a day (ADR 0095).
	if raw := strings.TrimSpace(os.Getenv("DISPATCHER_ITEM_ADDERS")); raw != "" {
		if err := json.Unmarshal([]byte(raw), &priorities.Adders); err != nil {
			return fmt.Errorf("DISPATCHER_ITEM_ADDERS: %w", err)
		}
		logger.Info("agents may add to the owner's list on his behalf", "adders", priorities.Adders)
	}
	if messages != nil {
		// Whose words an item traces to, as it is added (ADR 0127).
		priorities.RootOf = messages.RequestOf
		priorities.Session = func(ctx context.Context, c message.Caller, session string) error {
			_, ok, err := messages.Act(ctx, c, session)
			if err == nil && !ok {
				err = fmt.Errorf("no session %s is known to the dispatcher", session)
			}
			return err
		}
	}
	planCeiling := defaultPlan().Ceiling
	if cfg, err := planSettings(); err == nil {
		planCeiling = cfg.Ceiling
	}
	// The tiers (ADR 0106): a tier's name given for an item, a
	// task or the queue's model stands for its model and effort.
	tiers, err := modeltier.Parse(os.Getenv("DISPATCHER_TIERS"))
	if err != nil {
		return err
	}
	priorities.Tiers = tiers
	if messages != nil {
		messages.Tiers = tiers
	}
	// A trial trying a kind of start the harness seam's list refuses
	// (harness.trying, ADR 0148): said, since such a start is not built.
	if tried := os.Getenv(harness.TryingEnv); tried != "" {
		fmt.Fprintf(os.Stderr, "dispatcher: harness.trying: starting what the list refuses as not built: %s\n", tried)
	}
	qc, on, err := parseQueue(os.Getenv("DISPATCHER_QUEUE"), tiers)
	if err != nil {
		return err
	}
	// An agent's item that names the strongest model is a hard one: the
	// model of the tier the chart names strongest (queue.strongest, else
	// the tier hard; ADR 0148, decision 1), whether or not the queue runs.
	priorities.Strongest = strongestOf(os.Getenv("DISPATCHER_STRONGEST"), tiers, qc)
	holds := func(pace paceConfig) *queueRunner {
		return providerHolds(tiers, readingsOn, modelAccounts, secondReadings, d.CodexSignInRefused, pace, planCeiling, time.Now)
	}
	if kubeStarter != nil && slices.ContainsFunc(tiers.Names(), func(n string) bool { return tiers[n].Routed() }) {
		priorities.DefaultTier, priorities.HardTier = qc.modelTier, tiers.SplitForModel(priorities.Strongest)
		room := holds(paceConfig{}) // no weekly pacing at assignment
		priorities.Router = &modeltier.Router{Tiers: tiers, Counts: d.SplitCounts,
			Held: room.splitHeld,
			Entry: func(ctx context.Context, agent string) (env map[string]string, err error) {
				defer func() {
					if err != nil {
						logger.Warn("skipping tier split: cannot read job template", "agent", agent, "error", err)
					}
				}()
				all, err := agentsOf.Agents(ctx)
				if err != nil {
					return nil, err
				}
				if all[agent].Class == "" {
					return nil, fmt.Errorf("agent %s has no job template", agent)
				}
				return runner.TemplateEnv(ctx, kubeStarter, all[agent].Class)
			},
		}
	}
	if on && messages == nil {
		logger.Warn("the queue is not run: this dispatcher is not in a cluster, so no message starts a run")
	} else if on {
		room := holds(pacing)
		q := &queueRunner{cfg: qc, list: priorities, store: d, now: time.Now, log: logger, hold: room.hold, holdSecond: room.holdSecond,
			send: func(ctx context.Context, id, to, body string, o message.SendOptions) error {
				res, err := messages.SendQueued(ctx, id, to, body, o)
				if err == nil && res.State == "refused" {
					err = errors.New(res.Detail)
				}
				return err
			},
			status: func(ctx context.Context, id string) (message.Status, error) {
				return messages.Status(ctx, queueOwner, id)
			}}
		// An item sent to an agent under the session lifecycle is its task,
		// which its budget bounds; nothing else has one.
		priorities.Tasks = func(string) bool { return false }
		if sessions != nil {
			q.task, q.cancel, q.lifecycle = sessions.taskOfMessage, sessions.cancelTask, sessions.cfg.Runs
			priorities.Tasks = sessions.cfg.Runs
		}
		priorities.Held, priorities.Stopping, priorities.QueueAgent, priorities.QueueAgents = q.Held, q.Stopping, qc.Agent, qc.Agents
		logger.Info("working through the owner's queue", "agent", qc.Agent, "agents", qc.Agents, "running", qc.Running, "model", qc.Model, "strongest", qc.Strongest)
		go q.Run(work)
	}
	var accountAgents []string
	for _, a := range strings.Split(os.Getenv("DISPATCHER_ACCOUNT_AGENTS"), ",") {
		if a = strings.TrimSpace(a); a != "" {
			accountAgents = append(accountAgents, a)
		}
	}
	var proofAgents []string
	for _, a := range strings.Split(os.Getenv("DISPATCHER_PROOF_AGENTS"), ",") {
		if a = strings.TrimSpace(a); a != "" {
			proofAgents = append(proofAgents, a)
		}
	}
	// The usage reading's job, which alone beside the meter writes readings.
	readingAgent := strings.TrimSpace(os.Getenv("DISPATCHER_READING_AGENT"))
	var readers, noticeReaders []string
	for _, a := range strings.Split(os.Getenv("DISPATCHER_READERS"), ",") {
		if a = strings.TrimSpace(a); a != "" {
			readers = append(readers, a)
		}
	}
	// Readers that also read the words of what the owner was told (ADR
	// 0134); one that is no reader reads nothing by it.
	for _, a := range strings.Split(os.Getenv("DISPATCHER_NOTICE_READERS"), ",") {
		if a = strings.TrimSpace(a); a != "" {
			if !slices.Contains(readers, a) {
				logger.Warn("a reader of the notices' words is no reader of the log (dispatcher.readers), and reads nothing by it", "agent", a)
			}
			noticeReaders = append(noticeReaders, a)
		}
	}
	// The session lifecycle's records (ADR 0099): off
	// unless an agent's entry says lifecycle: sessions.
	lifecycle, err := lifecycleOf(work, d, messages, priorities.Strongest, logger)
	if err != nil {
		return err
	}
	if lifecycle != nil {
		lifecycle.Tiers = tiers
		lifecycle.Router = priorities.Router
		if messages != nil {
			startRule(messages, lifecycle)
		}
	}
	// Whose everything is in the sandbox and here (ADR 0130),
	// where the installation has a sandbox.
	var sandbox *owners.Watch
	if ns := os.Getenv("DISPATCHER_SANDBOX"); ns != "" && kubeClient != nil {
		// The host place is the installation's while the host role has a
		// token (ADR 0049).
		place := os.Getenv("DISPATCHER_PLACE")
		if os.Getenv("DISPATCHER_HOST_TOKEN") == "" {
			place = ""
		}
		if w, err := sandboxWatch(ns, os.Getenv("DISPATCHER_SANDBOX_EVERY"), os.Getenv("DISPATCHER_SANDBOX_ORPHAN_AFTER"), os.Getenv("DISPATCHER_SANDBOX_UNOWNED_AFTER"), os.Getenv("DISPATCHER_SANDBOX_OWNER_AFTER"), place, os.Getenv("DISPATCHER_HOST_USERS"), d, kubeClient,
			sessionStates{lifecycle: lifecycle, messages: d}, logger); err != nil {
			logger.Error("the sandbox owners watch is off", "error", err)
		} else {
			sandbox = w
			if messages != nil {
				w.Makers = sandboxMakers{lifecycle: lifecycle, messages: messages}
			}
			go w.Run(work)
		}
	}
	// The fallback by rule (ADR 0148, decision 12, slice C8), where a tier
	// names an else: what refuses is read as the queue's holds read it.
	if sessions != nil && slices.ContainsFunc(tiers.Names(), func(n string) bool { return tiers.Else(n) != "" }) {
		// Each account by every reading that names it, whenever taken:
		// a refusal read before the meter moved its hold to that account
		// still stands (the trial of slice C8).
		ruleReadingsOn := func(ctx context.Context, account string) ([]dispatch.Record, error) {
			rs, err := lastOfFirst(ctx, d.Last, TypeUsageObserved, readingsKept)
			if err != nil {
				return nil, err
			}
			changed, err := d.Last(ctx, TypeModelAccount, 1)
			if err != nil {
				return nil, err
			}
			return ruleReadings(rs, changed, account), nil
		}
		sessions.refuses = tierRefusal(tiers, firstRefusal(modelAccounts, ruleReadingsOn, time.Now), secondRefusal(secondReadings, time.Now))
		logger.Info("moving work to a tier's else while its provider refuses (ADR 0148, decision 12)")
	}
	// Its sessions, each in a pod of its own on a volume of its own.
	lifeRunner := sessions.wire(work, lifecycle, kubeStarter, d, agentsOf, logger)
	// Messages are routed once the session runner is there: a message for
	// a lifecycle agent is not taken before it can be made a task.
	if messages != nil {
		go (&message.Router{Service: messages, Logger: logger}).Run(work)
	}
	// And their storage down the tiers when nothing needs it.
	if _, err := tiersOf(work, lifecycle, lifeRunner, diskGate, logger); err != nil {
		return err
	}
	// The harness's versions and their vetting (ADR 0176).
	harnessVet := harnessVetting(work, d, lifecycle, logger)
	srv := &api.Server{Slots: slotService, Lifecycle: lifecycle, Runner: lifeRunner, Sandbox: sandboxMade(sandbox), Readers: readers, NoticeReaders: noticeReaders, ReadingAgent: readingAgent, AccountAgents: accountAgents, ProofAgents: proofAgents, ModelAccounts: modelAccounts, Store: d, Tokens: tokens, OwnerSHA256: ownerSHA256, Check: check, Log: logger, Messages: messages, Verify: verify, Improve: list, Budget: priorities, Outside: outside, ProxyLimits: proxyLimits, PodUsage: d, Maintenance: windows, Harness: harnessVet,
		Dump: func(ctx context.Context, f *os.File) error {
			args := []string{"--no-owner", "--no-privileges", "--format=plain"}
			if dbURL != "" {
				args = append(args, "--dbname="+dbURL)
			}
			cmd := exec.CommandContext(ctx, "pg_dump", args...)
			var stderr strings.Builder
			cmd.Stdout, cmd.Stderr = f, &stderr
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("pg_dump: %w: %s", err, strings.TrimSpace(stderr.String()))
			}
			return nil
		}}
	serving.Store(srv)
	listen := os.Getenv("DISPATCHER_LISTEN")
	if listen == "" {
		listen = ":8379"
	}
	hs := &http.Server{Addr: listen, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	failed := make(chan error, 1)
	go func() { failed <- hs.ListenAndServe() }()
	logger.Info("serving", "listen", listen, "max_running", maxRunning, "build", build, "notices", notices.Enabled, "notice_class", notices.Class,
		"retention", opts.Retention.String(), "retention_unowned", opts.RetentionUnowned.String())

	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			shut, done := context.WithTimeout(context.Background(), 5*time.Second)
			defer done()
			_ = hs.Shutdown(shut)
			return nil
		case err := <-failed:
			return err
		case <-tick.C:
			// A newer build migrated the schema: this one stops, and its
			// pod's restart brings whichever build the cluster now runs.
			if err := d.Err(); err != nil {
				return err
			}
		}
	}
}

// messageCluster is what messaging asks of the cluster.
type messageCluster struct {
	*kube.Client
	agents *kube.Agents
}

func (m messageCluster) Agents(ctx context.Context) (map[string]message.AgentInfo, error) {
	return m.agents.Agents(ctx)
}

// ownerHash reads the owner's token's SHA-256 (ADR 0051), and refuses the
// owner's token in the clear among the others.
func ownerHash(tokens map[string]api.Role, hexSum string) ([]byte, error) {
	for _, role := range tokens {
		if role == api.RoleOwner {
			return nil, errors.New("DISPATCHER_TOKENS holds an owner token; the service takes only its hash, in DISPATCHER_OWNER_SHA256 (ADR 0051)")
		}
	}
	if hexSum == "" {
		return nil, nil
	}
	sum, err := hex.DecodeString(strings.TrimSpace(hexSum))
	if err != nil || len(sum) != sha256.Size {
		return nil, errors.New("DISPATCHER_OWNER_SHA256 is a SHA-256 in hex, 64 characters")
	}
	return sum, nil
}

// withPlacement adds to what the log holds of the accounts where a new
// session goes and every account it may go to, as the meter last told the
// server, where its bindings decide: what the queue judges, from the same
// word the admission rule has (ADR 0108).
func withPlacement(s *api.Server, l *meter.Logged) {
	if s == nil {
		return
	}
	// One look: the account placed on and the lists from the same word.
	if p, live := s.Placement(); live {
		l.Placing, l.PlacingOf, l.Placeable, l.PlaceableOf, l.PlaceableNone = p.To, p.Of, p.May, p.MayOf, p.NoRoom
	}
}

// retentionByType is how long the log keeps the types with a period of
// their own: messages, their value's; the records a state is read from,
// as long as the log is (0): the list of improvements (ADR 0058), and the
// harness's versions (ADR 0176), whose promotion, holds and
// candidates' numbers would otherwise be lost with their records.
func retentionByType(messagesKept time.Duration) map[string]time.Duration {
	by := map[string]time.Duration{"message.task": messagesKept}
	for _, t := range message.Types {
		by[t] = messagesKept
	}
	for _, t := range slices.Concat(improve.Types, harnessvet.Types) {
		by[t] = 0
	}
	return by
}
