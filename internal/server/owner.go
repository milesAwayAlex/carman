package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"carman/internal/memory"
)

// The owner's words, recorded by the dreamer (ADR
// new-dreamer-records-owners-words). The consolidation role has no person
// beside it in a scheduled run, so it cites nobody. In a conversation the
// owner opened or opened again (a resume of one of its conversations) he is
// at the keyboard, and what he says there is his word. Memory cannot tell
// one conversation from another by the role's token, which every dreamer
// pod shares; the dispatcher can: it knows each pod by a token the cluster
// makes for it, and records who opened each session (ADR 0091). So a note
// of the dreamer's that cites a person carries its pod's token for the
// dispatcher, and memory asks the dispatcher, with that token, who opened
// the present start of the conversation the note names.

// IdentityHeader carries the calling pod's own token for the dispatcher.
// Memory passes it to the dispatcher and keeps it nowhere.
const IdentityHeader = "X-Dispatcher-Identity"

// SessionHeader names the conversation a call is made from, where its body
// has no field for it.
const SessionHeader = "X-Cmem-Session"

// Start is who opened the present start of a session, as the dispatcher
// records it: what its whoami answers for ?session=ID.
type Start struct {
	Session string    `json:"session"`
	Agent   string    `json:"agent"`
	Name    string    `json:"name,omitempty"`
	Running bool      `json:"running"`
	By      string    `json:"by,omitempty"`
	How     string    `json:"how,omitempty"`
	At      time.Time `json:"at,omitzero"`
	Words   string    `json:"words"`
}

// Starts says who opened a session's present start, asked as the pod that
// holds identity.
type Starts interface {
	StartOf(ctx context.Context, identity, session string) (Start, error)
}

// Dispatcher asks the dispatcher at URL.
type Dispatcher struct {
	URL    string
	Client *http.Client
}

func (d Dispatcher) StartOf(ctx context.Context, identity, session string) (Start, error) {
	client := d.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimRight(d.URL, "/")+"/v1/whoami?session="+url.QueryEscape(session), nil)
	if err != nil {
		return Start{}, err
	}
	req.Header.Set("Authorization", "Bearer "+identity)
	resp, err := client.Do(req)
	if err != nil {
		return Start{}, fmt.Errorf("the dispatcher could not be asked: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	var answer struct {
		Error   string `json:"error"`
		Agent   string `json:"agent"`
		Session *Start `json:"session"`
	}
	_ = json.Unmarshal(body, &answer)
	if resp.StatusCode != http.StatusOK {
		return Start{}, fmt.Errorf("the dispatcher answered %s: %s", resp.Status, summary(answer.Error))
	}
	if answer.Session == nil {
		return Start{}, errors.New("the dispatcher said nothing of the session (an older dispatcher?)")
	}
	// The session is of the pod whose token this is, by the dispatcher's word.
	if answer.Session.Agent != answer.Agent {
		return Start{}, fmt.Errorf("the dispatcher's answer is of agent %q, asked as agent %q", answer.Session.Agent, answer.Agent)
	}
	return *answer.Session, nil
}

func summary(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

// dreamerAgent is the agent the consolidation role's pods are, to the dispatcher.
const dreamerAgent = "dreamer"

// ownersConversation is the start of the conversation a call of the
// consolidation role comes from, if the owner opened it and it runs now in
// the calling pod; otherwise why not, as a refusal.
func (s *Server) ownersConversation(r *http.Request, session string) (Start, error) {
	if s.Starts == nil {
		return Start{}, fmt.Errorf("%w: this memory service is not told who opened a conversation (CMEM_DISPATCHER_URL), "+
			"so the consolidation role cites nobody", errForbidden)
	}
	if session == "" {
		session = r.Header.Get(SessionHeader)
	}
	if session == "" {
		return Start{}, fmt.Errorf("%w: say which conversation the owner said it in (--session-id; the harness's "+
			"CLAUDE_CODE_SESSION_ID is taken where it is set)", errBadRequest)
	}
	identity := r.Header.Get(IdentityHeader)
	if identity == "" {
		return Start{}, fmt.Errorf("%w: the consolidation role cites the owner only with its pod's own token for the dispatcher, "+
			"and none came (no /var/run/secrets/dispatcher/token in this pod, or DISPATCHER_IDENTITY)", errForbidden)
	}
	start, err := s.Starts.StartOf(r.Context(), identity, session)
	switch {
	case err != nil:
		return Start{}, fmt.Errorf("%w: who opened conversation %s is not known: %v", errForbidden, session, err)
	case start.Agent != dreamerAgent:
		return Start{}, fmt.Errorf("%w: the consolidation role's token was used from a pod of agent %q, not the dreamer's", errForbidden, start.Agent)
	case !start.Running:
		return Start{}, fmt.Errorf("%w: conversation %s is not running in this pod, by the dispatcher's record", errForbidden, session)
	case start.By != "owner":
		return Start{}, fmt.Errorf("%w: the owner did not open conversation %s; the dispatcher records it as opened by %s. "+
			"A scheduled run, or one started for a message, has no owner at it: put what you would record in your report, "+
			"under Questions for the owner", errForbidden, session, start.Words)
	}
	return start, nil
}

// ownersNote makes a note of the consolidation role's into one that cites
// the owner: it must quote him, and its evidence says where he said it.
func (s *Server) ownersNote(r *http.Request, req *NoteRequest, entry *memory.NewEntry) error {
	if strings.TrimSpace(req.Evidence) == "" {
		return fmt.Errorf("%w: quote what the owner said, in --evidence", errBadRequest)
	}
	start, err := s.ownersConversation(r, req.SessionID)
	if err != nil {
		return err
	}
	req.SessionID = start.Session
	// Who and when, and how as said; not where from (a machine's name),
	// which the dispatcher's log keeps.
	how := ""
	if start.How != "" {
		how = start.How + ", "
	}
	req.Evidence = strings.TrimSpace(req.Evidence) + "\n\n" + fmt.Sprintf("Recorded by the dreamer in conversation %s, "+
		"which the owner opened (%s%s), as the dispatcher records it.", start.Session, how, start.At.UTC().Format("2006-01-02 15:04 UTC"))
	entry.CreatedBy = memory.AuthorDreamer
	entry.Sources = []memory.Source{{Human: req.Human}}
	return nil
}
