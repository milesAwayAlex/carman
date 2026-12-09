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

// conversationAgent is the attended agent a new session is a conversation
// with, or "" when it is opened in a standing agent's pod as before: the
// agent --in names, if it is attended; without --in, the one attended
// agent when there is one, and an error that lists them when there are
// several.
func conversationAgent(peers []message.Peer, in string) (string, error) {
	agents := attended(peers)
	if in != "" {
		if slices.Contains(agents, in) {
			return in, nil
		}
		return "", nil
	}
	switch len(agents) {
	case 0:
		return "", nil
	case 1:
		return agents[0], nil
	}
	return "", fmt.Errorf("say which agent with --in AGENT: conversations can be opened with %s", strings.Join(agents, ", "))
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
// sessions the dispatcher lists: by its name, AGENT/NAME, or a session's
// id as for going to it.
func closing(all []session, word string) (session, error) {
	var open []session
	for _, s := range all {
		if s.Lifecycle != nil && s.Lifecycle.Conversation != "" && s.Latest {
			open = append(open, s)
		}
	}
	s, err := resolve(open, word)
	if err != nil {
		return session{}, fmt.Errorf("%s is none of your open conversations (carman go --list shows them as AGENT/NAME): %w", word, err)
	}
	return s, nil
}

// closeConversation finishes the conversation's task, as the owner (ADR
// 0118): its session goes cold and is archived on the lifecycle's ages,
// and a message to it after that is a follow-up.
func closeConversation(ctx context.Context, cl *api.Client, s session) error {
	ch := api.TaskChange{Action: "finish", State: records.Done, Result: &records.Result{First: "closed by the owner"}}
	var t records.Task
	if err := cl.Do(ctx, http.MethodPost, "/v1/lifecycle/tasks/"+s.Lifecycle.Task, nil, ch, &t); err != nil {
		return fmt.Errorf("closing %s: %w", s.By(), err)
	}
	return nil
}

// goClose is `carman go --close NAME`.
func goClose(ctx context.Context, c config, word string) int {
	all, err := fetch(ctx, c)
	if err != nil {
		return failed(err)
	}
	s, err := closing(all, word)
	if err != nil {
		return failedWith(exitNoMatch, err)
	}
	cl, err := ownerOrMachine(c)
	if err != nil {
		return failed(err)
	}
	if err := closeConversation(ctx, cl, s); err != nil {
		return failed(err)
	}
	fmt.Printf("closed %s (task %s)\n", s.By(), s.Lifecycle.Task)
	return exitLeft
}

func failed(err error) int { return failedWith(exitError, err) }

func failedWith(code int, err error) int {
	fmt.Fprintln(os.Stderr, "carman go:", err)
	return code
}
