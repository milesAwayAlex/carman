package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"carman/internal/dispatch"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/notice"
	"carman/internal/secret"
)

// NoticeCall is a call of the installation's notify-owner, as the image's
// wrapper of it reports it: the words, the session and task it ran for, and
// how the command ended.
type NoticeCall struct {
	Title      string `json:"title"`
	Text       string `json:"text"`
	Urgency    string `json:"urgency,omitempty"`
	Importance string `json:"importance,omitempty"`
	Link       string `json:"link,omitempty"`
	Session    string `json:"session,omitempty"`
	Task       string `json:"task,omitempty"`
	Exit       *int   `json:"exit,omitempty"`
	// Way and FirstFailed: which way the command says the notice went,
	// and why its first way failed (notice.Called).
	Way         string `json:"way,omitempty"`
	FirstFailed string `json:"first_failed,omitempty"`
}

// noticeCalled records a call of notify-owner as notice.called. Who called
// is the caller's token's; the session only where it is the caller's.
func (s *Server) noticeCalled(_ http.ResponseWriter, r *http.Request, role Role) (any, error) {
	var req NoticeCall
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if req.Title == "" && req.Text == "" {
		return nil, fmt.Errorf("%w: a notice has a title or a text", errBadRequest)
	}
	c := callerOf(r)
	rec := notice.Called{
		Title: clip(req.Title, 300), Text: clip(req.Text, 4000), Urgency: clip(req.Urgency, 20), Importance: clip(req.Importance, 20),
		Link: clip(req.Link, 500), By: string(role), Agent: c.Agent, Pod: c.Pod, Task: clip(req.Task, 200), Exit: req.Exit, At: s.now().UTC(),
		Way: clip(req.Way, 40), FirstFailed: clip(req.FirstFailed, 400),
	}
	if c.Agent != "" {
		rec.By += "/" + c.Agent
	}
	if req.Session != "" {
		rec.Claimed = clip(req.Session, 100)
		if s.Messages != nil && (c.Pod != "" || c.Host) {
			if known, found, err := s.Messages.Act(r.Context(), c, req.Session); err == nil && found && known.Agent == c.Agent {
				rec.Session, rec.Claimed = known.ID, ""
			}
		}
	}
	// The log keeps no credential, whatever the channel was given.
	for _, f := range []*string{&rec.Title, &rec.Text, &rec.Link, &rec.FirstFailed} {
		if kind, found := secret.Find(*f); found {
			*f = "[withheld from the log: it held what looks like " + kind + "]"
			rec.Withheld = "what looks like " + kind
		}
	}
	data, _ := json.Marshal(rec)
	subject := rec.Session
	if subject == "" {
		subject = rec.By
	}
	e := dispatch.Event{ID: notice.TypeCalled + "/" + randomID(), Type: notice.TypeCalled, Source: rec.By, Subject: subject, Data: data}
	if err := s.Store.Emit(r.Context(), e); err != nil {
		return nil, err
	}
	return map[string]string{"id": e.ID}, nil
}

// noticeToMaker is notify-owner asking, before the installation's
// command runs, whether a maker takes it (ADR 0138): from a
// pod made for a session of a task that another session made, the
// notice is sent to that session as a message, and the caller sends
// nothing; else state owner, and it goes to the owner as before. Which
// session asks is the pod's token's (its labels), never the caller's word.
func (s *Server) noticeToMaker(_ http.ResponseWriter, r *http.Request, _ Role) (any, error) {
	var req NoticeCall
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if req.Title == "" && req.Text == "" {
		return nil, fmt.Errorf("%w: a notice has a title or a text", errBadRequest)
	}
	c := callerOf(r)
	if s.Messages == nil || c.Owner || c.Host || c.Pod == "" || c.Session == "" {
		return message.Result{State: message.ForOwner, To: message.Owner, Detail: "for the owner"}, nil
	}
	res, err := s.Messages.NoticeToMaker(r.Context(), c, message.NoticeCall{
		Title: clip(req.Title, 300), Text: clip(req.Text, 4000), Link: clip(req.Link, 500),
		Urgency: clip(req.Urgency, 20), Importance: clip(req.Importance, 20)})
	return res, messageErr(err)
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// clip is a caller's words, at most so many runes.
func clip(s string, most int) string {
	if r := []rune(s); len(r) > most {
		return string(r[:most]) + "…"
	}
	return s
}
