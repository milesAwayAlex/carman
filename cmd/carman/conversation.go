package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/message"
)

// An attended agent's top-level tasks are the owner's conversations (ADR
// 0118): `carman go --new NAME` asks the dispatcher to open one, and goes
// to its first session as to any session of a task; `carman go --close
// NAME` finishes it.

// ownerOrMachine is a client of the dispatcher as the owner where his
// token is at hand, else as this machine.
func ownerOrMachine(c config) (*api.Client, error) {
	cl, err := asOwner(c)
	if err != nil {
		if c.URL == "" || c.Token == "" {
			return nil, err
		}
		cl = &api.Client{URL: c.URL, Token: c.Token, HTTP: &http.Client{Timeout: 15 * time.Second}}
	}
	return cl, nil
}

// attended are the agents the dispatcher says are attended, by name.
func attended(peers []message.Peer) []string {
	var out []string
	for _, p := range peers {
		if p.Kind == "agent" && p.Attended && !slices.Contains(out, p.Agent) {
			out = append(out, p.Agent)
		}
	}
	sort.Strings(out)
	return out
}

// attendedDefault is the attended agent the dispatcher says --new takes
// without --in (sessions.attended.default), or "".
func attendedDefault(peers []message.Peer) string {
	for _, p := range peers {
		if p.Kind == "agent" && p.Attended && p.AttendedDefault {
			return p.Agent
		}
	}
	return ""
}

// opensWith says, where there are several attended agents, which one
// carman go --new takes without --in, and which need it; "" otherwise.
func opensWith(peers []message.Peer) string {
	agents := attended(peers)
	if len(agents) < 2 {
		return ""
	}
	def := attendedDefault(peers)
	var others []string
	for _, a := range agents {
		if a != def {
			others = append(others, a)
		}
	}
	if def == "" {
		return fmt.Sprintf("carman go --new NAME --in AGENT opens a conversation with one of %s (none is the default)", strings.Join(agents, ", "))
	}
	return fmt.Sprintf("carman go --new NAME opens a conversation with %s, the default; with --in AGENT, with %s", def, strings.Join(others, ", "))
}

// standingNote says, where --in names a standing agent while there are
// attended ones, that the session opens in its pod and is no conversation;
// "" otherwise.
func standingNote(peers []message.Peer, in string) string {
	agents := attended(peers)
	if in == "" || len(agents) == 0 || slices.Contains(agents, in) {
		return ""
	}
	return fmt.Sprintf("%s is a standing agent, not an attended one: the session opens in its pod, not as a conversation (those are with %s)", in, strings.Join(agents, ", "))
}

// conversationAgent is the attended agent a new session is a conversation
// with, or "" when it is opened in a standing agent's pod as before: the
// agent --in names, if it is attended; without --in, the one attended
// agent when there is one, else the default (sessions.attended.default),
// and an error that lists them when there are several and no default.
func conversationAgent(peers []message.Peer, in string) (string, error) {
	agents := attended(peers)
	if in != "" {
		if slices.Contains(agents, in) {
			return in, nil
		}
		if len(agents) > 0 && !slices.ContainsFunc(standing(peers), func(a standingAgent) bool { return a.Name == in }) {
			return "", fmt.Errorf("%s is no attended agent (conversations are with %s), nor a standing one", in, strings.Join(agents, ", "))
		}
		return "", nil
	}
	switch len(agents) {
	case 0:
		return "", nil
	case 1:
		return agents[0], nil
	}
	if def := attendedDefault(peers); def != "" {
		return def, nil
	}
	return "", fmt.Errorf("say which agent with --in AGENT: conversations can be opened with %s, and the installation names none of them the default (sessions.attended.default)", strings.Join(agents, ", "))
}

// openConversation asks the dispatcher to open the owner's conversation
// NAME with an attended agent, and gives its first session to go to.
func openConversation(ctx context.Context, cl *api.Client, agent string, o opening) (session, error) {
	var out api.Opened
	in := records.NewConversation{Agent: agent, Name: o.Name, Dir: o.Dir, Model: o.Model, Tier: o.Tier, Scope: o.Scope}
	if err := cl.Do(ctx, http.MethodPost, "/v1/lifecycle/open", nil, in, &out); err != nil {
		return session{}, fmt.Errorf("opening %s/%s: %w", agent, o.Name, err)
	}
	return session{ID: out.Session, Agent: agent, Name: o.Name, Mode: "interactive", State: "not running", Latest: true,
		Lifecycle: &message.LifecyclePeer{Task: out.Task.ID, TaskState: out.Task.State, Tier: out.Tier, Conversation: o.Name}}, nil
}

// closing finds the owner's open conversation a word names, among the
// dispatcher's open tasks (one whose session never started is not among
// the sessions): by its name, AGENT/NAME, or its task's id.
func closing(open []records.Node, word string) (records.Task, error) {
	var found []records.Task
	var names []string
	for _, n := range open {
		t := n.Task
		if !t.Conversation() || records.Finished(t.State) {
			continue
		}
		names = append(names, t.Agent+"/"+t.Name)
		if word == t.Name || word == t.Agent+"/"+t.Name || word == t.ID {
			found = append(found, t)
		}
	}
	sort.Strings(names)
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		if len(names) == 0 {
			return records.Task{}, fmt.Errorf("%s is none of your open conversations: you have none", word)
		}
		return records.Task{}, fmt.Errorf("%s is none of your open conversations: %s", word, strings.Join(names, ", "))
	}
	var which []string
	for _, t := range found {
		which = append(which, t.Agent+"/"+t.Name)
	}
	sort.Strings(which)
	return records.Task{}, fmt.Errorf("%s is a conversation with more than one agent; say which: %s", word, strings.Join(which, ", "))
}

// openTasks are the dispatcher's tasks that have not finished.
func openTasks(ctx context.Context, cl *api.Client) ([]records.Node, error) {
	var trees []records.Node
	if err := cl.Do(ctx, http.MethodGet, "/v1/lifecycle/tasks", nil, nil, &trees); err != nil {
		return nil, fmt.Errorf("the dispatcher's tasks: %w", err)
	}
	return trees, nil
}

// closeConversation finishes the conversation's task, as the owner (ADR
// 0118): its session goes cold and is archived on the lifecycle's ages,
// a message to it after that is a follow-up, and children not settled are
// cancelled after the grace.
func closeConversation(ctx context.Context, cl *api.Client, t records.Task) error {
	ch := api.TaskChange{Action: "finish", State: records.Done, Result: &records.Result{First: "closed by the owner"}}
	if err := cl.Do(ctx, http.MethodPost, "/v1/lifecycle/tasks/"+t.ID, nil, ch, nil); err != nil {
		return fmt.Errorf("closing %s/%s: %w", t.Agent, t.Name, err)
	}
	return nil
}

// goClose is `carman go --close NAME`.
func goClose(ctx context.Context, c config, word string) int {
	cl, err := ownerOrMachine(c)
	if err != nil {
		return failed(err)
	}
	open, err := openTasks(ctx, cl)
	if err != nil {
		return failed(err)
	}
	t, err := closing(open, word)
	if err != nil {
		return failedWith(exitNoMatch, err)
	}
	if err := closeConversation(ctx, cl, t); err != nil {
		return failed(err)
	}
	fmt.Printf("closed %s/%s (task %s)\n", t.Agent, t.Name, t.ID)
	return exitLeft
}

func failed(err error) int { return failedWith(exitError, err) }

func failedWith(code int, err error) int {
	fmt.Fprintln(os.Stderr, "carman go:", err)
	return code
}
