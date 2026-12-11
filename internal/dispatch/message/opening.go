package message

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"carman/internal/dispatch"
)

// Who opened a session (ADR 0091). A session's record
// says who opened it, how and when first, who opened it again, and who
// closed it.
//
// The opened session is not asked: whoever opens one tells the dispatcher
// before it starts (an opening, by agent and name, or by the session's id
// where that is known), and the dispatcher puts the latest such word on
// the session when its harness first reports. What the dispatcher knows of
// that word is who said it, by the token it came with: the owner, the
// owner's machine, or an agent's pod. The rest is only said, and kept as
// said: which session of that pod, which host and terminal, how.
//
// Where nobody said, the dispatcher records what it can tell by itself: a
// session of the owner's machine was started there; a session in the pod
// of a job the dispatcher started for a task was opened by the dispatcher
// for that task (the pod's name is the cluster's word, and the job's name
// follows from the task's id); anything else is "nobody said".

const (
	// TypeSessionOpening is somebody's word that they open, or open again,
	// a session; subject AGENT/NAME or the session's id; data an
	// OpeningRecord.
	TypeSessionOpening = "session.opening"
	// TypeSessionClosed is somebody's word that they closed or forgot a
	// session; subject the session's id; data a Session.
	TypeSessionClosed = "session.closed"
)

// openersMark is since when openers are recorded: a session with none on
// its record was opened before.
const openersMark = "openers.since"

// openingLasts is how long an opening waits for its session to start.
const openingLasts = 5 * time.Minute

// openingInPodLasts is how long an opening for one pod waits: as long as a
// pod lives (sessions.podDeadline). It is taken there once; a person may
// wait for a turn to end before his start comes.
const openingInPodLasts = 12 * time.Hour

// Opening is who opened (or opened again, or closed) a session.
type Opening struct {
	// By is who said so, as the dispatcher knows the caller by its token:
	// owner, place/NAME (the owner's machine), agent/NAME (a pod of that
	// agent's), dispatcher (for a task of its own). Empty: nobody said.
	By string `json:"by,omitempty"`
	// Pod is the caller's pod, where it is one: the cluster's word.
	Pod string `json:"pod,omitempty"`
	// BySession and ByName are the opener's own session, as it said; Known
	// says the dispatcher knows a session of that id running in that pod.
	// A pod's token is the pod's, not a session's: which session of the
	// pod it was is its own word.
	BySession string `json:"by_session,omitempty"`
	ByName    string `json:"by_name,omitempty"`
	Known     bool   `json:"known,omitempty"`
	// How is the way it was done, as said: carman go --new, agent-open,
	// the pod's start, for a message, a resume. From is where from, as
	// said: the host and terminal of a person's machine.
	How  string `json:"how,omitempty"`
	From string `json:"from,omitempty"`
	// For is the task or message the dispatcher started it for.
	For string    `json:"for,omitempty"`
	At  time.Time `json:"at"`
	// Lost, of a first opener: the session's record was forgotten before
	// its conversation was opened again, and with it who first opened it.
	Lost bool `json:"lost,omitempty"`
}

// OpeningRecord is an opening as recorded: which session it is of.
type OpeningRecord struct {
	Agent   string `json:"agent"`
	Name    string `json:"name,omitempty"`
	Session string `json:"session,omitempty"`
	// InPod, where the opener said it: the session opens in a pod whose
	// name begins with this and a dash (a Job's pods), and the word is for
	// a start there only (ADR 0097).
	InPod string `json:"in_pod,omitempty"`
	Opening
}

// OpeningRequest is what an opener says.
type OpeningRequest struct {
	// Agent and Name, or Session, say which session; an agent's pod
	// speaks of its own agent's sessions only.
	Agent   string `json:"agent,omitempty"`
	Name    string `json:"name,omitempty"`
	Session string `json:"session,omitempty"`
	// The opener's own session, if it is one.
	BySession string `json:"by_session,omitempty"`
	How       string `json:"how,omitempty"`
	From      string `json:"from,omitempty"`
	// InPod: the pod it opens in, or the Job whose pod it is.
	InPod string `json:"in_pod,omitempty"`
}

// NotHis says why what a session finishes is not the owner's to see, for
// a session he has never gone to (ADR 0057): another opened it, as the
// dispatcher knows the opener by its token (an agent's pod, or the
// dispatcher for a task), and he has not opened it again since. Empty
// where he opened it or opened it again, with his token or from his
// machine, and where who opened it is not known (opened before openers
// were recorded, no longer on record, nobody said): a session of his is
// not hidden for want of a record. A conversation of his is his whoever
// opened its session; the lifecycle, which knows it, says so.
func (x Session) NotHis() string {
	o := x.Opened
	if o == nil || o.Lost || o.By == "" || o.owners() || x.Reopened.owners() {
		return ""
	}
	return "opened by " + o.Who()
}

// owners says the owner said the opening: with his token, or from his
// machine.
func (o *Opening) owners() bool {
	if o == nil {
		return false
	}
	kind, _ := Split(o.By)
	return o.By == Owner || kind == "place"
}

// Who is the opener in a few words: for a list. Which session of a pod
// it was is that pod's own word, and is marked as said.
func (o *Opening) Who() string { return o.who(" (said)") }

func (o *Opening) who(mark string) string {
	if o == nil {
		return "not recorded"
	}
	if o.Lost {
		return "no longer on record"
	}
	switch kind, rest := Split(o.By); {
	case o.By == "":
		return "nobody said"
	case o.By == Owner:
		return "the owner"
	case o.By == "dispatcher":
		if o.For != "" {
			return "the dispatcher, for " + o.For
		}
		return "the dispatcher"
	case kind == "place":
		return "the owner's machine (" + rest + ")"
	case kind == "agent" && o.ByName != "":
		return rest + "/" + o.ByName + mark
	case kind == "agent" && o.BySession != "":
		return rest + "'s session " + short(o.BySession) + mark
	case kind == "agent":
		return "pod " + or(o.Pod, rest) + ", no session said"
	}
	return o.By
}

// Words is the opener in a line: who, how, where from and when, with what
// is only said marked as said.
func (o *Opening) Words() string {
	if o == nil {
		return "not recorded"
	}
	if o.Lost {
		return "no longer on record (the dispatcher had no record of this session when its conversation was taken up again: forgotten after it was long not heard from, or from before it reported here)"
	}
	out := o.who("")
	if kind, _ := Split(o.By); kind == "agent" && (o.BySession != "" || o.ByName != "") {
		if o.Known {
			out += " (a session of pod " + o.Pod + ", by its own word)"
		} else {
			out += " (by its own word, from pod " + o.Pod + "; the dispatcher knew no such session there)"
		}
	}
	if o.How != "" {
		out += ", " + o.How
	}
	if o.From != "" {
		out += ", from " + o.From + " (as said)"
	}
	if !o.At.IsZero() {
		out += ", " + o.At.UTC().Format("2006-01-02 15:04 UTC")
	}
	return out
}

// said keeps a word somebody said to a line of modest length.
func said(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}

// sessionWord says a word may be a session's name or id: empty, or 128
// at most of letters, digits, ".", "_" and "-".
func sessionWord(w string) bool {
	if len(w) > 128 {
		return false
	}
	for _, r := range w {
		if !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9') && r != '.' && r != '_' && r != '-' {
			return false
		}
	}
	return true
}

// opener is an opening by this caller, as the dispatcher knows it.
func (s *Service) opener(ctx context.Context, c Caller, bySession, how, from string) Opening {
	o := Opening{How: said(how), From: said(from), At: s.now().UTC()}
	switch {
	case c.Owner:
		o.By = Owner
	case c.Host:
		o.By = "place/" + c.Agent
	default:
		o.By, o.Pod = AgentAddress(c.Agent), c.Pod
	}
	if bySession != "" && !c.Owner {
		o.BySession = said(bySession)
		if x, ok, err := s.Store.GetSession(ctx, bySession); err == nil && ok && x.Agent == c.Agent && (c.Host || x.PodUID == c.PodUID) {
			o.ByName, o.Known = x.Name, x.State != Ended
		}
	}
	return o
}

// Opening records that the caller opens, or opens again, a session: of an
// agent by name, or by its id. An agent's pod says so of its own agent's
// sessions; the owner and the owner's machine of any.
func (s *Service) Opening(ctx context.Context, c Caller, r OpeningRequest) error {
	if c.Meter {
		return fmt.Errorf("%w: the meter opens no session", ErrForbidden)
	}
	if !c.Owner && !c.Host {
		if r.Agent != "" && r.Agent != c.Agent {
			return fmt.Errorf("%w: a pod of agent %s opens no session of agent %s", ErrForbidden, c.Agent, r.Agent)
		}
		r.Agent = c.Agent
	}
	if r.Session != "" && r.Agent == "" {
		if x, ok, err := s.Store.GetSession(ctx, r.Session); err == nil && ok {
			r.Agent, r.Name = x.Agent, or(r.Name, x.Name)
		}
	}
	if r.Agent == "" || (r.Name == "" && r.Session == "") {
		return fmt.Errorf("%w: say which session is opened: its agent and name, or its id", ErrInvalid)
	}
	// They go into the event's id and subject: a name or an id as sessions
	// have them, and nothing else.
	for _, word := range []string{r.Name, r.Session, r.InPod} {
		if !sessionWord(word) {
			return fmt.Errorf("%w: %q is no session's name or id (letters, digits, \".\", \"_\" and \"-\", 128 at most)", ErrInvalid, said(word))
		}
	}
	s.openersSince(ctx)
	rec := OpeningRecord{Agent: r.Agent, Name: r.Name, Session: r.Session, InPod: r.InPod, Opening: s.opener(ctx, c, r.BySession, r.How, r.From)}
	data, _ := json.Marshal(rec)
	// Two openers may speak of one session in one moment: each word is its own.
	return s.Store.Emit(ctx, dispatch.Event{ID: TypeSessionOpening + "/" + r.Agent + "/" + or(r.Name, r.Session) + "/" + rec.By + "/" + rec.Pod + "/" + rec.At.Format(time.RFC3339Nano),
		Type: TypeSessionOpening, Source: Source, Subject: r.Agent + "/" + or(r.Name, r.Session), Data: data})
}

// openingNear is how far apart the words of one opening are said: a
// person's `carman go --new` and, a moment later, the pod's own script
// that does it. Only between words so close does a person's go first.
const openingNear = 10 * time.Second

// rank orders the words of one opening: a person's, from outside the
// pod, before a pod's. Which session of a pod spoke is the pod's own
// word, so a word that names one is no more than the pod's.
func (o Opening) rank() int {
	if kind, _ := Split(o.By); o.By == Owner || kind == "place" {
		return 2
	}
	return 1
}

// used is the latest word a session's record already carries: the one
// its last start took.
func used(x *Session) time.Time {
	var at time.Time
	if x == nil {
		return at
	}
	for _, o := range []*Opening{x.Opened, x.Reopened} {
		if o != nil && o.At.After(at) {
			at = o.At
		}
	}
	return at
}

// openingOf is the word, if any, of whoever opened the session that now
// starts. A word is of this start only if it was said within a little
// while and after the session's own last start and its closing, and, for
// a word that names the session by its agent and name, after the last
// word any session of that name took: a word is used once. Of those, the
// latest; a person's said within a moment of it goes first.
func (s *Service) openingOf(ctx context.Context, x Session, before *Session, inPodOnly bool) *Opening {
	recs, err := s.Store.Last(ctx, TypeSessionOpening, 200)
	if err != nil {
		return nil
	}
	own := used(before)
	if before != nil {
		if before.Started.After(own) {
			own = before.Started
		}
		if before.Closed != nil && before.Closed.At.After(own) {
			own = before.Closed.At
		}
	}
	named := own
	if x.Name != "" {
		// Another session of the name may have taken the word.
		all, err := s.Store.Sessions(ctx, x.Agent, s.now().Add(-s.keep()))
		if err != nil {
			return nil
		}
		for _, y := range all {
			if at := used(&y); y.ID != x.ID && y.Name == x.Name && at.After(named) {
				named = at
			}
		}
	}
	var found []Opening
	for _, r := range recs {
		var o OpeningRecord
		if json.Unmarshal(r.Data, &o) != nil || o.Agent != x.Agent {
			continue
		}
		lasts := openingLasts
		if o.InPod != "" {
			lasts = openingInPodLasts
		}
		if s.now().Sub(o.At) > lasts {
			continue
		}
		switch {
		case o.InPod != "":
			// A word for a start in one pod: taken there, once, whatever
			// started elsewhere since it was said.
			// The pod is named by itself or by its Job's name.
			again := before != nil && before.PodUID == x.PodUID && (!before.Started.Before(o.At) || !used(before).Before(o.At))
			in := x.Pod != "" && (x.Pod == o.InPod || strings.HasPrefix(x.Pod, o.InPod+"-"))
			if in && !again && ((o.Session != "" && o.Session == x.ID) || (o.Session == "" && o.Name != "" && o.Name == x.Name)) {
				found = append(found, o.Opening)
			}
		case inPodOnly:
			// A word that names no pod is not for this start.
		case o.Session != "" && o.Session == x.ID && o.At.After(own):
			found = append(found, o.Opening)
		case o.Session == "" && o.Name != "" && o.Name == x.Name && o.At.After(named):
			found = append(found, o.Opening)
		}
	}
	if len(found) == 0 {
		return nil
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].At.After(found[j].At) })
	best := found[0]
	for _, o := range found[1:] {
		if found[0].At.Sub(o.At) <= openingNear && o.rank() > best.rank() {
			best = o
		}
	}
	return &best
}

// told is what the dispatcher can tell by itself of a session nobody said
// they opened.
func (s *Service) told(c Caller, p Presence) *Opening {
	o := &Opening{At: s.now().UTC()}
	switch {
	case c.Host:
		o.By, o.How = "place/"+c.Agent, "started there"
	case p.Task != "" && p.Kind != "interactive" && s.jobOf(c.Pod, p.Task, p.Attempt):
		o.By, o.Pod, o.For, o.How = "dispatcher", c.Pod, "task "+said(p.Task), "a job started for it"
	default:
		o.Pod, o.How = c.Pod, "its harness reported from pod "+c.Pod+" and nobody had told the dispatcher of opening it (started by hand there, or by something that does not say)"
	}
	return o
}

// jobOf says the pod is one of the Job the dispatcher starts for an attempt
// of that task: the pod's name is the cluster's word, and the Job's name
// follows from the task's.
func (s *Service) jobOf(pod, task, attempt string) bool {
	if s.JobName == nil || pod == "" {
		return false
	}
	numbers := []int{1, 2, 3, 4, 5, 6, 7, 8, 9}
	if i := strings.LastIndexByte(attempt, '#'); i >= 0 {
		if n, err := strconv.Atoi(attempt[i+1:]); err == nil && n > 0 {
			numbers = []int{n}
		}
	}
	for _, n := range numbers {
		// A Job's pod is named JOB- and five letters, JOB- cut to 58.
		prefix := s.JobName(task, n) + "-"
		if len(prefix) > 58 {
			prefix = prefix[:58]
		}
		if strings.HasPrefix(pod, prefix) {
			return true
		}
	}
	return false
}

// opened puts on a session that starts who opened it: on one never seen,
// as its first opener; on one seen before (it ended, or its pod is
// another), as who opened it again, its first opener staying as it was,
// also where that was never recorded.
func (s *Service) opened(ctx context.Context, c Caller, p Presence, x *Session, before *Session) {
	s.openersSince(ctx)
	// A start in the pod of a Job the dispatcher started for a task is
	// the dispatcher's, whatever word waits: a run for a message that
	// takes up a conversation is not whoever said they open it. Unless it
	// is the harness started at a person's terminal there (a lifecycle
	// session he goes into): that start is his whose word names that pod,
	// and nobody else's (ADR 0104).
	var o *Opening
	switch job := p.Task != "" && s.jobOf(c.Pod, p.Task, p.Attempt); {
	case !job:
		o = s.openingOf(ctx, *x, before, false)
	case p.Kind == "interactive":
		o = s.openingOf(ctx, *x, before, true)
	}
	if o == nil {
		o = s.told(c, p)
	}
	x.Closed = nil
	switch {
	case before == nil && p.Resumed:
		// A conversation there was, of a session no longer on record (it
		// was not heard from for so long that it was forgotten): this is
		// who opened it again, and its first opener is not known.
		x.Opened, x.Reopened = &Opening{Lost: true, At: o.At}, o
	case before == nil:
		x.Opened, x.Reopened = o, nil
	default:
		x.Reopened = o
	}
}

// openersSince is since when openers are recorded, kept at the first use.
func (s *Service) openersSince(ctx context.Context) time.Time {
	var since time.Time
	if ok, err := s.Store.Mark(ctx, openersMark, &since); err == nil && !ok {
		since = s.now().UTC()
		_ = s.Store.SetMark(ctx, openersMark, since)
	}
	return since
}

// ClosingRequest is what whoever closes or forgets a session says.
type ClosingRequest struct {
	Agent     string `json:"agent,omitempty"`
	Name      string `json:"name,omitempty"`
	Session   string `json:"session,omitempty"`
	BySession string `json:"by_session,omitempty"`
	How       string `json:"how,omitempty"`
	From      string `json:"from,omitempty"`
}

// Closing records who closed or forgot a session: on its record, and in
// the log. It ends nothing: the session's harness says when it has ended.
func (s *Service) Closing(ctx context.Context, c Caller, r ClosingRequest) error {
	if c.Meter {
		return fmt.Errorf("%w: the meter closes no session", ErrForbidden)
	}
	if !c.Owner && !c.Host {
		if r.Agent != "" && r.Agent != c.Agent {
			return fmt.Errorf("%w: a pod of agent %s closes no session of agent %s", ErrForbidden, c.Agent, r.Agent)
		}
		r.Agent = c.Agent
	}
	var x Session
	found := false
	if r.Session != "" {
		got, ok, err := s.Store.GetSession(ctx, r.Session)
		if err != nil {
			return err
		}
		x, found = got, ok && (r.Agent == "" || got.Agent == r.Agent)
	} else if r.Agent != "" && r.Name != "" {
		all, err := s.Store.Sessions(ctx, r.Agent, s.now().Add(-s.keep()))
		if err != nil {
			return err
		}
		for _, y := range all { // the latest first
			if y.Name == r.Name {
				x, found = y, true
				break
			}
		}
	} else {
		return fmt.Errorf("%w: say which session is closed: its agent and name, or its id", ErrInvalid)
	}
	if !found {
		return fmt.Errorf("%w: no such session is known", ErrUnknown)
	}
	// On the record as it is now: a report of its harness written since
	// it was read above stays, and it is not thereby heard from.
	o := s.opener(ctx, c, r.BySession, r.How, r.From)
	x, found, err := s.Store.AmendSession(ctx, x.ID, func(y *Session) { y.Closed = &o })
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: no such session is known", ErrUnknown)
	}
	data, _ := json.Marshal(x)
	return s.Store.Emit(ctx, dispatch.Event{ID: TypeSessionClosed + "/" + x.ID + "/" + o.At.Format(time.RFC3339Nano),
		Type: TypeSessionClosed, Source: Source, Subject: x.ID, Data: data})
}

// ThisStart is who opened the present start of a session, for that
// session's own pod to show another service (ADR
// 0097): memory takes the owner's words from
// the dreamer only in a conversation the owner opened or opened again.
type ThisStart struct {
	Session string `json:"session"`
	Agent   string `json:"agent"`
	Name    string `json:"name,omitempty"`
	// Running says the session runs now, in the asking pod: not ended,
	// not closed, and its record names that pod.
	Running bool `json:"running"`
	// By is who opened this start, as the dispatcher knows the caller by
	// its token (Opening.By); empty where nobody said or it was not
	// recorded. How and At are as recorded; Words is the whole line.
	By    string    `json:"by,omitempty"`
	How   string    `json:"how,omitempty"`
	At    time.Time `json:"at,omitzero"`
	Words string    `json:"words"`
}

// StartOf says who opened the present start of a session of the calling
// pod: who opened it again last, else who first opened it. A pod asks of
// its own sessions only, and the owner of any; another's is not known.
func (s *Service) StartOf(ctx context.Context, c Caller, id string) (ThisStart, error) {
	if c.Meter || c.Host || (!c.Owner && c.Pod == "") {
		return ThisStart{}, fmt.Errorf("%w: only a session's own pod asks who opened it", ErrForbidden)
	}
	if id == "" || !sessionWord(id) {
		return ThisStart{}, fmt.Errorf("%w: say which session, by its id", ErrInvalid)
	}
	x, ok, err := s.Store.GetSession(ctx, id)
	if err != nil {
		return ThisStart{}, err
	}
	if !ok || (!c.Owner && (x.Agent != c.Agent || x.PodUID != c.PodUID)) {
		return ThisStart{}, fmt.Errorf("%w: no session %s is known in this pod", ErrUnknown, said(id))
	}
	o := x.Reopened
	if o == nil {
		o = x.Opened
	}
	out := ThisStart{Session: x.ID, Agent: x.Agent, Name: x.Name, Running: x.State != Ended && x.Closed == nil, Words: o.Words()}
	if o != nil && !o.Lost {
		out.By, out.How, out.At = o.By, o.How, o.At
	}
	return out, nil
}
