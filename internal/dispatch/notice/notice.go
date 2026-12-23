// Package notice tells the owner of what went wrong, from the dispatcher's
// log: a Job that failed, a CronJob's run that did not start, a task that
// did not start in time or ran too long, a schedule that skipped ticks.
//
// A notice is a task like any other, of a class whose template sends it
// (the installation's notify-owner, in the agent image): the dispatcher's
// own image has no way to reach a person. Each event gives at most one
// notice, whose task ID is derived from the event's, so that reading the
// log again after a restart sends nothing twice. Switched off, each is
// recorded as notice.withheld, with the words it would have sent.
//
// Before a notice is handed on, its words are checked (ADR 0048: the channel
// carries no credentials, personal data or internal identifiers): one that
// looks like a credential, or matches a shape the installation names, is
// replaced by one that says a notice was held back and where to read it.
// This catches only what has a shape: a name, a description of a person or
// a system in plain words, or an identifier the installation did not list,
// goes through.
package notice

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"carman/internal/dispatch"
	"carman/internal/dispatch/disk"
	"carman/internal/dispatch/harnessvet"
	"carman/internal/dispatch/kube"
	"carman/internal/dispatch/lifecycle/records"
	"carman/internal/dispatch/lifecycle/tiers"
	"carman/internal/dispatch/maintenance"
	"carman/internal/dispatch/message"
	"carman/internal/dispatch/meter"
	"carman/internal/dispatch/owners"
	"carman/internal/secret"
)

const (
	TypeWithheld = "notice.withheld"
	Source       = "notices"
	// MarkName is where the reader keeps its place in the log.
	MarkName = "notices"
)

// Watched are the event types that may give a notice.
var Watched = []string{kube.TypeJobEnded, kube.TypeRunMissed, dispatch.TypeNotStarted, dispatch.TypeOverran, dispatch.TypeFailed, dispatch.TypeMissed, TypeMessage,
	TypeModelSwitched, TypeRunUsage, TypeTaskFinished, disk.TypeLow, disk.TypeUnread, owners.TypeOrphan, owners.TypeUnread,
	maintenance.TypeOpened, maintenance.TypeClosed,
	disk.TypeHeld, disk.TypeHeldAfter, TypeColdFailed, TypeRenewalFailed, meter.TypeBinding, dispatch.TypeDone, TypeCodexRefused, TypeRoutineNotRun,
	meter.TypeKeptEnded, TypeCodexUnanswered, harnessvet.TypeHeld, harnessvet.TypeBehind}

// TypeRoutineNotRun is a schedule's routine whose session the platform
// held from starting until its time to start was over (ADR
// 0159): told once, as a run that did not run and why, not
// as one that failed.
const TypeRoutineNotRun = records.RoutineNotRun

// TypeCodexRefused is the plan's host refusing the Codex sign-in a renewal
// gave at the meter's ask, the host having refused the one before (the
// meter's word, ADR 0155; meter.TypeCodexRefused):
// told once in a row of refusals, since a renewal does not cure it. A
// renewal the service refused is the renewal's own renewal.failed.
const TypeCodexRefused = "model.codex.refused"

// CodexRefused is what a model.codex.refused says: the host's status and
// its code, the path refused, since when the host refuses the sign-in, and
// when the renewal was asked. Nothing of the token or the account.
type CodexRefused struct {
	Status int       `json:"status"`
	Code   string    `json:"code"`
	Path   string    `json:"path"`
	Since  time.Time `json:"since"`
	Asked  time.Time `json:"asked"`
}

// TypeCodexUnanswered is the meter's ask for a renewal of the Codex
// sign-in the plan's host refuses, after which the proxy still held the
// token refused (the meter's word, ADR 0169;
// meter.TypeCodexUnanswered): told once in a row of refusals, unless the
// renewal told of its own failure since the ask (renewal.failed), which
// is then the answer the owner has.
const TypeCodexUnanswered = "model.codex.unanswered"

// CodexUnanswered is what a model.codex.unanswered says: as
// model.codex.refused, with how long the meter waited for another token
// and whether the ask could not be written. Nothing of the token or the
// account.
type CodexUnanswered struct {
	Status  int       `json:"status"`
	Code    string    `json:"code"`
	Path    string    `json:"path"`
	Since   time.Time `json:"since"`
	Asked   time.Time `json:"asked"`
	Waited  string    `json:"waited"`
	Unasked string    `json:"unasked"`
}

// codexCode and codexPath are the shapes a model.codex.refused may carry
// into a notice: a plain code, and the plan's path.
var (
	codexCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)
	codexPath = regexp.MustCompile(`^/backend-api/[a-z/_-]{1,60}$`)
)

// TypeRenewalFailed is a credential renewed beside the egress proxy (ADR
// 0035) whose renewal failed, as the renewal says itself
// (deploy/agent/codex-credential, by the proxy's pod's token for its
// renewals; the dispatcher takes it from nobody else but the owner, ADR
// 0153): one for each kind of failure in a row of them, the refusal
// that ends the sign-in at once and the others once they have kept on.
// The renewal counts and names them; the notice is its word.
const TypeRenewalFailed = "renewal.failed"

// RenewalFailed is what a renewal.failed says: which credential (the
// proxy's key), the kind of failure, what the service answered (a status
// and a plain code, nothing of the token), since when it fails, and when
// the token it has runs out. Nothing of the account.
type RenewalFailed struct {
	Key     string    `json:"key"`
	Kind    string    `json:"kind"` // ended, denied, refused, unanswered, unreachable
	Said    string    `json:"said"`
	Since   time.Time `json:"since"`
	Expires time.Time `json:"expires"`
}

// renewalKey and renewalSaid are the shapes of what a renewal.failed
// may carry into a notice: a key of the proxy's, and a status with a code.
var (
	renewalKey  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	renewalSaid = regexp.MustCompile(`^(status [0-9]{3}( [a-z][a-z_]{0,47})?|[A-Za-z]{1,40})$`)
)

// TypeColdFailed is a session's copy to the store that failed (ADR
// 0099): the one that makes tiers.ColdToldAt in a row is told, as a
// volume that cannot leave the node (ADR 0141).
const TypeColdFailed = records.SessionPrefix + tiers.KindColdFailed

// TypeTaskFinished is a lifecycle task's end (ADR 0099): one of a
// scheduled routine that failed is told as a failed Job is (ADR
// 0103), since no Job of it fails.
const TypeTaskFinished = "lifecycle.task.finished"

// A harness that changed a model by itself (ADR
// 0092): a session's, as its conversation's record
// said it, and a run's, as the run's own record of use says it.
const (
	TypeModelSwitched = "session.model.switched"
	TypeRunUsage      = "run.usage"
)

// TypeMessage is a message (ADR 0045): one for the owner is a notice.
const TypeMessage = "message.sent"

// Notice is what would be sent: the payload's variables for the template.
type Notice struct {
	Title      string `json:"title"`
	Text       string `json:"text"`
	Urgency    string `json:"urgency"`    // now, today, whenever
	Importance string `json:"importance"` // high, normal, low
	Event      string `json:"event"`      // the event it is about
}

// TypeSent records a notice handed on to be sent, and TypeCalled a call of
// the installation's notify-owner that an agent or a job made itself: with
// TypeWithheld and TypeReplaced, every notice to the owner is in the log,
// with who or what raised it and why, for whoever reads the log.
const (
	TypeSent   = "notice.sent"
	TypeCalled = "notice.called"
)

// Types are the types of the records of notices.
var Types = []string{TypeSent, TypeWithheld, TypeReplaced, TypeCalled, TypeFailed}

// Given is a notice of the dispatcher's as the log keeps it (notice.sent,
// notice.withheld): its words as they went, and who or what raised it and
// why.
type Given struct {
	Notice
	// About is the type of the event it is about (Notice.Event).
	About string `json:"about"`
	// RaisedBy is who raised it: the sender of a message to the owner, or
	// the dispatcher for what it saw in its log.
	RaisedBy string `json:"raised_by"`
	// From and Agent are the sender of the message it is about, and its
	// agent: whose words it carries, for a reader of the log.
	From  string `json:"from,omitempty"`
	Agent string `json:"agent,omitempty"`
	// Because is the event that made it: the one it is about, or, for a
	// message the dispatcher sent of its own, what made it send that.
	Because *message.Cause `json:"because,omitempty"`
	// Replaced says its words were replaced before they went (notice.replaced).
	Replaced bool `json:"replaced,omitempty"`
	// Task is the notice task that sends it.
	Task string `json:"task,omitempty"`
	// Carries are the tasks of earlier notices that did not go out, which
	// it names in a line of its own (ADR 0152).
	Carries []string `json:"carries_unsent,omitempty"`
	// CarriesRecovered are the sessions told failing whose storage step
	// succeeded since, which it names in a line of its own (ADR
	// 0163).
	CarriesRecovered []string `json:"carries_recovered,omitempty"`
	// Damped, on one withheld while notices are on, says why: the first
	// failure in a row of a scheduled Job that runs often.
	Damped string `json:"damped,omitempty"`
	// Window is the maintenance window that held it (notice.withheld),
	// or after whose grace it was told, not having come back; EventSeq
	// is the place in the log of the event it is about.
	Window   string `json:"window,omitempty"`
	EventSeq int64  `json:"event_seq,omitempty"`
	// After says it was told after the window's grace, not held.
	After bool `json:"after_window,omitempty"`
	// EndedBy, on one withheld, says the Job it is about did not fail of
	// itself: the dispatcher ended it on purpose, for this cause (its
	// job.ended's ended_by_dispatcher).
	EndedBy string `json:"ended_by_dispatcher,omitempty"`
	// Once, on one withheld, says why: a session's storage step that
	// failed the same way was told already, or is told with others in
	// one notice (ADR 0143). Sessions are those a notice of storage steps
	// names.
	Once     string   `json:"told_once,omitempty"`
	Sessions []string `json:"sessions,omitempty"`
	// PodDeadline, on one withheld, says the Job it is about ran a
	// lifecycle session's pod that its deadline ended: an ordinary end of
	// the pod, not a failure; the runner puts it on the session's record
	// and tells the owner only of cut work nothing takes up (ADR
	// 0146).
	PodDeadline string `json:"pod_deadline,omitempty"`
	// Rest, on one withheld, says why a rest or a line of an account was
	// not told: an account still has room, or the owner was told that none
	// has (ADR 0150).
	Rest string `json:"rest,omitempty"`
	// CameBack, on one withheld, says why: the node's disk came back
	// above a line that is not the last (or the hold ended) within
	// dispatcher.disk.after, and is not told (ADR 0124).
	CameBack string `json:"came_back,omitempty"`
}

// Called is a call of the installation's notify-owner as the log keeps it
// (notice.called): what was asked to be sent, who asked, and how the
// command ended.
type Called struct {
	Title      string `json:"title"`
	Text       string `json:"text"`
	Urgency    string `json:"urgency,omitempty"`
	Importance string `json:"importance,omitempty"`
	Link       string `json:"link,omitempty"`
	// By is the caller as the dispatcher knows it by its token: its role,
	// and its agent where it is an agent's pod.
	By    string `json:"by"`
	Agent string `json:"agent,omitempty"`
	Pod   string `json:"pod,omitempty"`
	// Session is the session it ran in, where the dispatcher knows it as
	// the caller's; Claimed one it was told and does not.
	Session string `json:"session,omitempty"`
	Claimed string `json:"claimed_session,omitempty"`
	// Task is the dispatcher's task the caller ran for, as it said.
	Task string `json:"task,omitempty"`
	// Exit is the command's exit code; nil where it was not said.
	Exit *int `json:"exit,omitempty"`
	// Way is the way the installation's command says it sent the notice
	// (its first, or the one it fell back to; none where neither did),
	// and FirstFailed why its first way did not, where it said so: a
	// fallback is seen in the log, not only in a Job's output.
	Way         string `json:"way,omitempty"`
	FirstFailed string `json:"first_failed,omitempty"`
	// Withheld says what of its words the log does not keep, if anything.
	Withheld string    `json:"withheld,omitempty"`
	At       time.Time `json:"at"`
}

// sender is the sender of the message an event is, and its agent.
func sender(r dispatch.Record) (from, agent string) {
	var m message.Message
	if r.Type != TypeMessage || json.Unmarshal(r.Data, &m) != nil {
		return "", ""
	}
	return m.From, m.Agent
}

// raised says who raised the notice an event gives, and why.
func raised(r dispatch.Record) (string, *message.Cause) {
	self := message.CauseOf(r.Event)
	if r.Type != TypeMessage {
		return "dispatcher", &self
	}
	var m message.Message
	if json.Unmarshal(r.Data, &m) != nil {
		return "dispatcher", &self
	}
	if m.From == "dispatcher" {
		if m.Because != nil {
			return "dispatcher", m.Because
		}
		return "dispatcher", &self
	}
	who := m.From
	if m.Agent != "" && m.From != message.AgentAddress(m.Agent) {
		who += " (agent " + m.Agent
		if m.Name != "" {
			who += ", session " + m.Name
		}
		who += ")"
	}
	return who, &self
}

// Log is what the reader needs of the dispatcher.
type Log interface {
	EventsOfTypes(ctx context.Context, after int64, types []string, limit int) ([]dispatch.Record, error)
	Explain(ctx context.Context, taskID string) (dispatch.TaskStatus, error)
	Submit(ctx context.Context, t dispatch.TaskSpec) error
	Emit(ctx context.Context, e dispatch.Event) error
	Mark(ctx context.Context, name string, v any) (bool, error)
	SetMark(ctx context.Context, name string, v any) error
	Last(ctx context.Context, typ string, n int) ([]dispatch.Record, error)
	// Before lists up to n events of a type about a subject before seq
	// before, the latest first.
	Before(ctx context.Context, typ, subject string, before int64, n int) ([]dispatch.Record, error)
	// Event is the event of an ID, if there is one.
	Event(ctx context.Context, id string) (dispatch.Record, bool, error)
}

// Notifier reads the log and gives the notices.
type Notifier struct {
	Log Log
	// Enabled sends notices; off, they are withheld.
	Enabled bool
	// Class is the notice tasks' class: the CronJob whose template sends one.
	Class string
	// Context and Namespace are named in the commands a notice suggests.
	Context, Namespace string
	// NoCarman keeps the checkout commands for installations where the
	// owner has no carman (dispatcher.notices.shortAnswers: false).
	NoCarman bool
	// SessionDeadlines says that the session runner runs here, which puts
	// a session's pod its Job's deadline ended on record and tells the
	// owner of a turn it cut that nothing takes up (ADR
	// 0146): only then is that Job's notice withheld;
	// nil or false, it is told as before.
	SessionDeadlines func() bool
	// Place is what the owner's own machine is called (ADR 0049): a session
	// there is in a terminal of the owner's, not somewhere to be taken to.
	Place string
	// CanGo reports whether the owner can open this session without a
	// checkout. A saved job conversation can take a reply but needs a
	// checkout to open in a new pod.
	CanGo  func(context.Context, string) bool
	Logger *slog.Logger
	// Every is how often it reads; five seconds when zero.
	Every time.Duration
	// Withhold are the shapes the installation names that no notice may
	// carry (its account ids, hostnames, e-mail addresses), beside the
	// credentials secret.Find knows.
	Withhold []*regexp.Regexp
	// Maintenance keeps the maintenance windows (ADR
	// 0135); nil holds nothing.
	Maintenance *maintenance.Service
	// windows are the latest, as the pass last read them.
	windows []maintenance.Window
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

func (n *Notifier) now() time.Time {
	if n.Now != nil {
		return n.Now().UTC()
	}
	return time.Now().UTC()
}

// Shapes reads the installation's shapes, one regular expression a line,
// matched without regard to case. A line that is not one is matched as
// plain text, and said in the error.
func Shapes(spec string) ([]*regexp.Regexp, error) {
	var out []*regexp.Regexp
	var bad []string
	for _, l := range strings.Split(spec, "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		re, err := regexp.Compile("(?i)" + l)
		if err != nil {
			bad = append(bad, fmt.Sprintf("line %d", len(out)+1))
			re = regexp.MustCompile("(?i)" + regexp.QuoteMeta(l))
		}
		out = append(out, re)
	}
	if len(bad) > 0 {
		return out, fmt.Errorf("not regular expressions, matched as plain text: %s", strings.Join(bad, ", "))
	}
	return out, nil
}

// unsafe says what in a notice's words may not go over the channel, if
// anything: a kind of credential, or the number of a shape of the
// installation's (not the shape itself, which may be an identifier).
func (n *Notifier) unsafe(no Notice) (string, bool) {
	words := no.Title + "\n" + no.Text
	if kind, found := secret.Find(words); found {
		return "what looks like " + kind, true
	}
	for i, re := range n.Withhold {
		if re.MatchString(words) {
			return fmt.Sprintf("a shape the installation names (number %d of dispatcher.notices.withhold)", i+1), true
		}
	}
	return "", false
}

// A quoted message, task title or error can mention commands that only
// work in a checkout. Keep the surrounding words and the owner's actions.
// The original text stays in the log and is screened by checked first.
var quotedCommands = strings.NewReplacer("scripts/deploy.sh", "[checkout]", "kubectl", "[tool]")

func (n *Notifier) quoted(no Notice) Notice {
	if !n.NoCarman {
		no.Title = quotedCommands.Replace(no.Title)
		no.Text = quotedCommands.Replace(no.Text)
	}
	return no
}

// TypeReplaced records a notice that was replaced for what its words held.
const TypeReplaced = "notice.replaced"

// checked is the notice, or the one that stands for it when its words may
// not go over the channel; the event it is about keeps what it said.
func (n *Notifier) checked(ctx context.Context, r dispatch.Record, no Notice) (Notice, error) {
	why, found := n.unsafe(no)
	if !found {
		return no, nil
	}
	where := n.record(r)
	if n.NoCarman {
		where = n.log(TypeReplaced)
	}
	var m struct{ ID string }
	if r.Type == TypeMessage && json.Unmarshal(r.Data, &m) == nil && m.ID != "" {
		where = n.command("show "+m.ID, "message "+m.ID)
	}
	data, _ := json.Marshal(map[string]string{"event": r.ID, "type": r.Type, "why": why})
	if err := n.Log.Emit(ctx, dispatch.Event{ID: TypeReplaced + "/" + r.ID, Type: TypeReplaced, Source: Source, Subject: r.Subject, Data: data}); err != nil {
		return no, err
	}
	out := Notice{Urgency: no.Urgency, Importance: no.Importance, Event: r.ID, Title: "A notice was withheld",
		Text: fmt.Sprintf("A notice was not sent as written: its words held %s, which this channel may not carry. Read it where it is kept: %s.", why, where)}
	if _, still := n.unsafe(out); still {
		out.Text = "A notice was not sent as written: its words held what this channel may not carry. Read it in the dispatcher's log, as " + TypeReplaced + "."
		if !n.NoCarman {
			out.Text = "A notice was withheld. See: carman show notices."
		}
	}
	return n.fit(out, dispatch.Record{Event: dispatch.Event{Type: TypeReplaced}}), nil
}

// Most is how long a notice's text may be, in characters: the
// installation's notify-owner refuses a text of more than 900 ("keep it to
// a few sentences (under 900 characters); put the detail behind the
// link"), counting the text alone, not the title. A refused notice is not
// sent at all, and not tried again (ADR 0125).
const Most = 900

// fit is the notice, its text cut where it is longer than Most: what fits
// before a word, and where the rest is, the event's record in the log.
// Each notice is written to fit, its lists counted and its others' words
// held to a line; this is the last resort, that every notice the
// dispatcher composes passes through, so that none is refused for its
// length.
func (n *Notifier) fit(no Notice, r dispatch.Record) Notice { return n.fitTo(no, r, Most) }

// fitTo cuts a notice's text to most characters, as fit does.
func (n *Notifier) fitTo(no Notice, r dispatch.Record, most int) Notice {
	if utf8.RuneCountInString(no.Text) <= most {
		return no
	}
	tail := fmt.Sprintf(" … (Cut to fit; all of it: %s.)", n.record(r))
	if utf8.RuneCountInString(tail) > most/3 {
		tail = " … (Cut to fit; all of it is in the dispatcher's log.)"
	}
	// Messages and asks put the actions after the final paragraph break.
	// Preserve them when an unsent or recovery line needs room.
	if !n.NoCarman && r.Type == TypeMessage {
		if i := strings.LastIndex(no.Text, "\n\n"); i >= 0 && utf8.RuneCountInString(no.Text[i:])+3 < most {
			tail = " …" + no.Text[i:]
		}
	}
	cut := string([]rune(no.Text)[:max(most-utf8.RuneCountInString(tail), 0)])
	if k := strings.LastIndexAny(cut, " \n"); k > len(cut)/2 {
		cut = cut[:k]
	}
	no.Text = strings.TrimRight(cut, " \n,;:") + tail
	return no
}

type place struct {
	Seq int64 `json:"seq"`
}

// TaskID is the ID of the notice task for an event.
func TaskID(eventID string) string { return "notice/" + eventID }

// Run reads until ctx ends. On its first start it begins at the end of the
// log: what happened before notices existed is not told.
func (n *Notifier) Run(ctx context.Context) {
	every := n.Every
	if every <= 0 {
		every = 5 * time.Second
	}
	for {
		if err := n.Pass(ctx); err != nil && ctx.Err() == nil {
			n.Logger.Warn("reading the log for notices", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// Pass reads what the log has gained since the last pass.
func (n *Notifier) Pass(ctx context.Context) error {
	var p place
	found, err := n.Log.Mark(ctx, MarkName, &p)
	if err != nil {
		return err
	}
	if !found {
		last, err := n.Log.Last(ctx, "", 1)
		if err != nil {
			return err
		}
		if len(last) > 0 {
			p.Seq = last[0].Seq
		}
		return n.Log.SetMark(ctx, MarkName, p)
	}
	if n.Maintenance != nil {
		// A window ends at its cap whatever happens: closed here, before
		// what follows it is read, if nobody closed it.
		if _, err := n.Maintenance.CloseAtCap(ctx); err != nil {
			return err
		}
		if err := n.readWindows(ctx); err != nil {
			return err
		}
	}
	for {
		recs, err := n.Log.EventsOfTypes(ctx, p.Seq, Watched, 200)
		if err != nil {
			return err
		}
		for _, r := range recs {
			if err := n.handle(ctx, r); err != nil {
				return err
			}
			p.Seq = r.Seq
		}
		if len(recs) > 0 {
			if err := n.Log.SetMark(ctx, MarkName, p); err != nil {
				return err
			}
		}
		if len(recs) < 200 {
			break
		}
	}
	if err := n.storageDue(ctx); err != nil {
		return err
	}
	if err := n.unsentDue(ctx); err != nil {
		return err
	}
	return n.settle(ctx)
}

func (n *Notifier) readWindows(ctx context.Context) error {
	ws, err := n.Maintenance.Windows(ctx, 3)
	n.windows = ws
	return err
}

func (n *Notifier) handle(ctx context.Context, r dispatch.Record) error {
	if r.Type == meter.TypeBinding {
		return n.rest(ctx, r)
	}
	// A notice's own task's end: what did not go out is recorded and kept
	// to be told, what went is forgotten (ADR 0152).
	if (r.Type == dispatch.TypeDone || r.Type == dispatch.TypeFailed) && n.isNotice(r.Subject) {
		return n.noticeEnded(ctx, r)
	}
	if r.Type == dispatch.TypeDone {
		return nil
	}
	if r.Type == maintenance.TypeOpened || r.Type == maintenance.TypeClosed {
		if n.Maintenance == nil {
			return nil
		}
		if err := n.readWindows(ctx); err != nil {
			return err
		}
		if r.Type == maintenance.TypeOpened {
			return nil
		}
		no, err := n.summary(ctx, r)
		if err != nil {
			return err
		}
		return n.give(ctx, r, no, giving{})
	}
	if err := n.unlisted(ctx, r); err != nil {
		return err
	}
	no, ok := n.Compose(ctx, r)
	if err := n.inARow(ctx, r, &no); err != nil {
		return err
	}
	if !ok {
		// A step's success is taken in, for its failures to be told again.
		_, err := n.storageEnded(ctx, r, no, "")
		return err
	}
	// An ask the renewal answered with a failure of its own is told by
	// that failure's notice: withheld, with why.
	if r.Type == TypeCodexUnanswered {
		why, err := n.renewalTold(ctx, r)
		if err != nil {
			return err
		}
		if why != "" {
			return n.give(ctx, r, no, giving{once: why})
		}
	}
	// A node's disk that came back above a line within
	// dispatcher.disk.after is recorded, not told.
	if why := cameBack(r); why != "" {
		return n.give(ctx, r, no, giving{cameBack: why})
	}
	// A Job the dispatcher ended on purpose is not told as a failure: its
	// notice is withheld, with the cause, unless the dispatcher asked that
	// it be told (an overrun cut at its limit): then it is told as ended by
	// the dispatcher.
	if cause, tell := endedBy(r); cause != "" && !tell {
		return n.give(ctx, r, no, giving{endedBy: cause})
	}
	// A session's pod its Job's deadline ended is an ordinary end of the
	// pod: withheld, with why; the runner tells of cut work not taken up.
	if why := podDeadline(r); why != "" && n.SessionDeadlines != nil && n.SessionDeadlines() {
		return n.give(ctx, r, no, giving{podDeadline: why})
	}
	// What a maintenance window explains is held while it is open, and
	// recorded with it.
	if n.Maintenance != nil {
		if w, held := n.Maintenance.Holding(n.windows, r); held {
			return n.give(ctx, r, no, giving{window: w.ID, held: true})
		}
	}
	// A session's storage step that failed is told once (ADR 0143).
	if done, err := n.storageEnded(ctx, r, no, ""); done || err != nil {
		return err
	}
	if done, err := n.storageCold(ctx, r, no); done || err != nil {
		return err
	}
	return n.give(ctx, r, no, giving{})
}

// failing is what the notices keep of a scheduled routine whose runs fail,
// one after the other, by agent and routine (mark routine/AGENT/ROUTINE).
type failing struct {
	Runs  int    `json:"runs"`           // failed in a row; 0 once one finished
	Run   string `json:"run"`            // the last run counted
	First string `json:"first"`          // the first of them
	Done  string `json:"done,omitempty"` // the last run that finished done
}

// inARow counts a scheduled routine's failed runs in a row, and makes the
// notice of the second and of each after it say so, above what the first
// is told as: each night's failure told in the same words does not say
// that nothing has been done for days. A run that finished ends the row;
// one that did not run, or was cancelled, neither ends it nor counts.
func (n *Notifier) inARow(ctx context.Context, r dispatch.Record, no *Notice) error {
	var f struct{ State, Routine, Agent, Scheduled string }
	if r.Type != TypeTaskFinished || json.Unmarshal(r.Data, &f) != nil || f.Routine == "" || f.Scheduled == "" ||
		f.State != "failed" && f.State != "done" {
		return nil
	}
	// By its tick's time, after the last @: a task of the routine's that was
	// asked for by hand has none, and neither counts nor ends the row.
	tick := func(run string) string { return run[strings.LastIndexByte(run, '@')+1:] }
	if !strings.Contains(f.Scheduled, "@") {
		return nil
	}
	name := "routine/" + f.Agent + "/" + f.Routine
	var st failing
	if _, err := n.Log.Mark(ctx, name, &st); err != nil {
		return err
	}
	switch {
	// One not after the last counted was taken in before.
	case tick(f.Scheduled) <= tick(st.Run):
	case f.State == "done":
		st = failing{Run: f.Scheduled, Done: f.Scheduled}
	default:
		if st.Runs == 0 {
			st.First = f.Scheduled
		}
		st.Runs, st.Run = st.Runs+1, f.Scheduled
	}
	if f.State == "failed" && st.Runs > 1 {
		no.Importance = "high"
		no.Title = fmt.Sprintf("The routine %s of %s has failed %d runs in a row", line(f.Routine, 60), line(f.Agent, 60), st.Runs)
		done := ""
		if st.Done != "" {
			done = fmt.Sprintf("; the last that finished was %s", line(st.Done, 80))
		}
		no.Text = fmt.Sprintf("Its last %d runs failed, the first %s%s: what it does has not been done since. ", st.Runs, line(st.First, 80), done) + no.Text
		// What Compose gave fitted without this.
		*no = n.fit(*no, r)
	}
	return n.Log.SetMark(ctx, name, st)
}

// unlisted tells of a tool a routine may call by its definition and its
// server does not list, once for each name: the server renamed or dropped
// it, and the routine goes without it, with no error. A name the server
// lists again is forgotten, and told if it goes again. What was told is
// kept by agent and routine (mark tools/AGENT/ROUTINE).
func (n *Notifier) unlisted(ctx context.Context, r dispatch.Record) error {
	var u struct {
		Agent, Routine string
		Listed         []string `json:"tools_listed"`
		Unlisted       []string `json:"tools_unlisted"`
	}
	if r.Type != TypeRunUsage || json.Unmarshal(r.Data, &u) != nil || len(u.Listed)+len(u.Unlisted) == 0 {
		return nil
	}
	name := "tools/" + u.Agent + "/" + u.Routine
	var told []string
	if _, err := n.Log.Mark(ctx, name, &told); err != nil {
		return err
	}
	now := slices.DeleteFunc(slices.Clone(told), func(t string) bool { return slices.Contains(u.Listed, t) })
	var fresh []string
	for _, t := range u.Unlisted {
		if !slices.Contains(now, t) {
			fresh, now = append(fresh, t), append(now, t)
		}
	}
	if len(fresh) > 0 {
		who := "The routine " + line(u.Routine, 60)
		if u.Agent != "" {
			who += " of " + line(u.Agent, 60)
		}
		// As many as leave room for what to do about them; the rest counted.
		names, named := fresh[0], 1
		for ; named < len(fresh) && len(names)+len(fresh[named]) < 300; named++ {
			names += ", " + fresh[named]
		}
		if named < len(fresh) {
			names += fmt.Sprintf(" and %d more (tools_unlisted in the run's run.usage)", len(fresh)-named)
		}
		no := Notice{Urgency: "today", Importance: "normal", Event: r.ID,
			Title: who + " may call tools its server does not list",
			Text: fmt.Sprintf("%s is allowed %s, and the server lists no tool of that name: most likely it was renamed or dropped there. The routine runs without it, and says so only if it wanted it. "+
				"Put the name the server lists now in its mcpTools, in the installation's definition, or take it out. Each name is told once.",
				who, line(names, 400))}
		if !n.NoCarman {
			no.Text += " The run: " + n.record(r) + "."
		}
		if err := n.give(ctx, r, n.fit(no, r), giving{suffix: "/tools"}); err != nil {
			return err
		}
	}
	if slices.Equal(told, now) {
		return nil
	}
	return n.Log.SetMark(ctx, name, now)
}

// giving is how a notice is given: held by a window, or told after one;
// or withheld, its Job ended by the dispatcher for endedBy.
type giving struct {
	window  string
	held    bool
	endedBy string
	// podDeadline withholds it as the ordinary end of a session's pod.
	podDeadline string
	// once withholds it as told already, saying so (a session's storage
	// step); sessions are those a notice of storage steps names, and
	// suffix ends its ID, beside the event's (its second notice).
	once     string
	sessions []string
	suffix   string
	// rest withholds a rest or a line of an account, saying why.
	rest string
	// cameBack withholds it: the node's disk came back within
	// dispatcher.disk.after.
	cameBack string
}

// rest records a rest or a line of an account that the owner is not told
// of (Rest) as withheld, with why. One told is the dispatcher's message to
// the owner, given as a message.
func (n *Notifier) rest(ctx context.Context, r dispatch.Record) error {
	if !bytes.Contains(r.Data, []byte(`"rested"`)) && !bytes.Contains(r.Data, []byte(`"full"`)) {
		return nil
	}
	var w meter.Would
	if json.Unmarshal(r.Data, &w) != nil {
		return nil
	}
	line, tell, why := Rest(w)
	if line == "" || tell {
		return nil
	}
	no := Notice{Urgency: "today", Importance: "normal", Event: r.ID, Title: RestTitle(w), Text: line + "."}
	return n.give(ctx, r, n.fit(no, r), giving{rest: why})
}

// cameBack is why a node.disk.low or a disk.held.after is withheld: the
// disk came back above the line, or the hold ended, within
// dispatcher.disk.after; "" for any other event.
func cameBack(r dispatch.Record) string {
	switch r.Type {
	case disk.TypeLow:
		var d disk.Low
		if json.Unmarshal(r.Data, &d) == nil {
			return d.Withheld
		}
	case disk.TypeHeldAfter:
		var d disk.Held
		if json.Unmarshal(r.Data, &d) == nil {
			return d.Withheld
		}
	}
	return ""
}

// endedBy is the cause for which the dispatcher ended the Job a job.ended
// is of, on purpose, and whether it asked that the end be told all the
// same; "" for any other event.
func endedBy(r dispatch.Record) (string, bool) {
	if r.Type != kube.TypeJobEnded {
		return "", false
	}
	var j kube.JobEnded
	if json.Unmarshal(r.Data, &j) != nil || j.Outcome == "succeeded" {
		return "", false
	}
	return j.EndedBy, j.EndedTold
}

// podDeadline is why a job.ended is not a failure to tell: its Job ran a
// lifecycle session's pod (start, wake, attach, message) and its deadline
// ended it, not the dispatcher (job.ending) nor the pod of itself; "" for
// any other event. A scheduled routine's run among them too: its run cut
// is failed, which is told as the routine's failure.
func podDeadline(r dispatch.Record) string {
	if r.Type != kube.TypeJobEnded {
		return ""
	}
	var j kube.JobEnded
	if json.Unmarshal(r.Data, &j) != nil || !isPodDeadline(j) {
		return ""
	}
	return fmt.Sprintf("the pod of session %s reached its Job's deadline: an ordinary end of a session's pod, which goes on in the next; "+
		"the dispatcher puts it on the session's record and tells of a cut turn nothing takes up", j.Session)
}

func isPodDeadline(j kube.JobEnded) bool {
	return j.Outcome == "failed" && j.EndedBy == "" && sessionLabel.MatchString(j.Session) && j.Why != nil && j.Why.Killed == "deadline"
}

// give hands a notice on to be sent, or records it withheld: while
// notices are off, or held by a maintenance window.
func (n *Notifier) give(ctx context.Context, r dispatch.Record, no Notice, how giving) error {
	sent, err := n.checked(ctx, r, no)
	if err != nil {
		return err
	}
	replaced := sent != no
	sent = n.quoted(sent)
	given := Given{Notice: sent, About: r.Type, Replaced: replaced}
	given.RaisedBy, given.Because = raised(r)
	given.From, given.Agent = sender(r)
	if how.window != "" {
		given.Window, given.EventSeq, given.After = how.window, r.Seq, !how.held
	}
	// A notice told after a window's grace has an ID of its own beside
	// the hold's.
	id := r.ID
	if how.window != "" && !how.held {
		id += "/after/" + how.window
	}
	id += how.suffix
	given.EndedBy, given.PodDeadline = how.endedBy, how.podDeadline
	given.Once, given.Sessions = how.once, how.sessions
	given.Rest = how.rest
	given.CameBack = how.cameBack
	// A notice a window holds, or tells after its grace, is not damped,
	// nor one withheld as its Job was ended by the dispatcher.
	if how.window == "" && how.endedBy == "" && how.podDeadline == "" && how.once == "" && how.sessions == nil && how.rest == "" && how.cameBack == "" {
		if given.Damped, err = n.damped(ctx, r); err != nil {
			return err
		}
	}
	if !n.Enabled || how.held || given.Damped != "" || given.EndedBy != "" || given.PodDeadline != "" || given.Once != "" || given.Rest != "" || given.CameBack != "" {
		data, _ := json.Marshal(given)
		return n.Log.Emit(ctx, dispatch.Event{ID: TypeWithheld + "/" + id, Type: TypeWithheld, Source: Source, Subject: r.Subject, Data: data})
	}
	// The notices that did not go out, not yet told, are named at its end,
	// then the sessions told failing whose step has succeeded since; the
	// body alone is cut to leave room for both lines.
	recovered, noted, err := n.recoveredLine(ctx)
	if err != nil {
		return err
	}
	room := 0
	if recovered != "" {
		room = utf8.RuneCountInString(recovered) + 1
	}
	var carrying *unsentState
	if no, given.Carries, carrying, err = n.carry(ctx, sent, r, TaskID(id), room); err != nil {
		return err
	}
	if recovered != "" {
		if no.Text == "" {
			no.Text = recovered
		} else {
			no = n.fitTo(no, r, Most-room)
			no.Text += "\n" + recovered
		}
		for _, x := range noted.Recovered {
			given.CarriesRecovered = append(given.CarriesRecovered, x.Session)
		}
	}
	given.Notice = no
	payload, _ := json.Marshal(kube.Payload{Env: map[string]string{
		"TASK_TITLE": no.Title, "TASK_TEXT": no.Text, "TASK_URGENCY": no.Urgency, "TASK_IMPORTANCE": no.Importance,
	}})
	if err := n.Log.Submit(ctx, dispatch.TaskSpec{
		ID: TaskID(id), Class: n.Class, Priority: 1000, Payload: payload,
		AttemptTimeout: 10 * time.Minute,
		// A notice outlasts what fails it for a while: the egress proxy's
		// restart (connection refused), the node's pressure, an outage of
		// the cluster's DNS or of the messaging service (ADR
		// 0152).
		Retries: Retries, RetryAfter: RetryAfter, RetryDoubles: true,
	}); err != nil {
		return err
	}
	// After the task: a pass that stops between the two submits again,
	// which does nothing, and records it then.
	given.Task = TaskID(id)
	data, _ := json.Marshal(given)
	if err := n.Log.Emit(ctx, dispatch.Event{ID: TypeSent + "/" + id, Type: TypeSent, Source: Source, Subject: r.Subject, Data: data}); err != nil {
		return err
	}
	if recovered != "" {
		if err := n.carriedRecovered(ctx, noted); err != nil {
			return err
		}
	}
	return n.carried(ctx, carrying, r)
}

// Damp is how often a schedule or CronJob runs, at least, for a failure
// of one of its Jobs to be told only when its run before failed too: one
// failure of a job that runs often is mostly an outage upstream, gone by
// its next run. One that runs less often, a nightly backup, is told at
// its first. dampSlack allows for a run that started late.
const (
	Damp      = 6 * time.Hour
	dampSlack = 15 * time.Minute
	// lookBack is how many earlier ends of the same template are read for
	// the run before.
	lookBack = 50
)

// scheduled is the schedule or CronJob a Job's run is of, if it is one:
// the CronJob that made it, or the schedule of the dispatcher's task it
// ran (ScheduledTaskID). A Job started by hand, or a task that is not a
// schedule's, is none.
func scheduled(j kube.JobEnded) (string, bool) {
	switch j.By {
	case "cronjob":
		return "the CronJob " + j.Template, j.Template != ""
	case "dispatcher":
		k := strings.LastIndexByte(j.Task, '@')
		if k <= 0 {
			return "", false
		}
		if _, err := time.Parse(time.RFC3339, j.Task[k+1:]); err != nil {
			return "", false
		}
		return "the schedule " + j.Task[:k], true
	}
	return "", false
}

func startOf(j kube.JobEnded) time.Time {
	if j.Started != nil {
		return *j.Started
	}
	return j.Ended
}

// damped says why the notice of a Job's failure is withheld, or "" when
// it is told: a scheduled Job's failure is told when the same schedule's
// or CronJob's run before failed too, or when that run was more than Damp
// before (it runs less often, or nothing says how often); a Job of no
// schedule is told at once. The attempts of one scheduled task are one
// run: the run before is an earlier tick's, and not one the dispatcher
// ended on purpose.
func (n *Notifier) damped(ctx context.Context, r dispatch.Record) (string, error) {
	if r.Type != kube.TypeJobEnded {
		return "", nil
	}
	var j kube.JobEnded
	if json.Unmarshal(r.Data, &j) != nil {
		return "", nil
	}
	of, ok := scheduled(j)
	if !ok {
		return "", nil
	}
	recs, err := n.Log.Before(ctx, kube.TypeJobEnded, r.Subject, r.Seq, lookBack)
	if err != nil {
		return "", err
	}
	for _, p := range recs {
		var prev kube.JobEnded
		if json.Unmarshal(p.Data, &prev) != nil || prev.Job == j.Job || (j.Task != "" && prev.Task == j.Task) {
			continue
		}
		if o, ok := scheduled(prev); !ok || o != of {
			continue
		}
		// A run the dispatcher ended on purpose says nothing of how the
		// schedule goes: the run before it is looked at.
		if prev.Outcome != "succeeded" && prev.EndedBy != "" {
			continue
		}
		if prev.Outcome != "succeeded" || startOf(j).Sub(startOf(prev)) > Damp+dampSlack {
			return "", nil
		}
		return fmt.Sprintf("the first failure in a row of %s, which runs at least every %g hours: its run before (the Job %s, ended %s) succeeded. "+
			"It is told if the next run fails too.", of, Damp.Hours(), prev.Job, at(prev.Ended)), nil
	}
	return "", nil
}

// A notice's task is tried again Retries times when an attempt fails,
// RetryAfter after the first and twice the wait before at each next: 2,
// 4, 8, 16 and 32 minutes, about an hour in all with the attempts (ADR
// 0152).
const (
	Retries    = 5
	RetryAfter = 2 * time.Minute
)

func (n *Notifier) isNotice(taskID string) bool { return strings.HasPrefix(taskID, "notice/") }

func at(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

func (n *Notifier) kubectl(args string) string {
	return fmt.Sprintf("kubectl --context %s -n %s %s", n.Context, n.Namespace, args)
}

// command selects one way to see the detail, or to answer.
func (n *Notifier) command(short, checkout string) string {
	if n.NoCarman {
		return n.deploy("dispatch " + checkout)
	}
	return "carman " + short
}

func (n *Notifier) log(typ string) string {
	return n.command("why "+typ, "log --type "+typ)
}

// record names exactly this event, even after the Job and pod are gone.
// A synthetic record without a sequence number can only name the series.
func (n *Notifier) record(r dispatch.Record) string {
	if !n.NoCarman && r.Seq > 0 {
		return fmt.Sprintf("carman why %d", r.Seq)
	}
	return n.log(r.Type)
}

func (n *Notifier) deploy(args string) string {
	return fmt.Sprintf("scripts/deploy.sh %s %s", n.Context, args)
}

// kubeWord is the shape of the cluster's reasons (OOMKilled, Evicted).
var kubeWord = regexp.MustCompile(`^[A-Z][A-Za-z]{1,40}$`)

// kubeQuantity is the shape of a memory limit (8Gi, 512Mi, 2G).
var kubeQuantity = regexp.MustCompile(`^[0-9]{1,6}(\.[0-9]{1,3})?([KMGT]i?)?$`)

// sessionLabel is the shape of a session's label: its id.
var sessionLabel = regexp.MustCompile(`^[0-9a-f-]{8,63}$`)

// sessionWords say, of a failed Job that ran a lifecycle session's pod,
// what becomes of the session (ADR 0140): woken again and told
// why its pod ended, or, for a scheduled routine's run, not.
func sessionWords(j kube.JobEnded) string {
	if !sessionLabel.MatchString(j.Session) {
		return ""
	}
	if _, ok := scheduled(j); ok {
		return fmt.Sprintf(" It ran a pod of session %s, a scheduled run, which is not woken again: the run is failed, and the next one starts afresh.", j.Session)
	}
	memory := ""
	if j.Why != nil && j.Why.Killed == "memory" {
		memory = " and not to run the same command again as it was; at its task's third memory kill the task is escalated to you instead, with the facts"
	}
	return fmt.Sprintf(" It ran a pod of session %s. If the session was in a turn or had commands running, the dispatcher wakes it again in a new pod "+
		"on its conversation (a few minutes after the pod is found gone, later on a later try) and tells it why its pod ended%s.", j.Session, memory)
}

// Compose gives the notice an event calls for, if any.
func (n *Notifier) Compose(ctx context.Context, r dispatch.Record) (Notice, bool) {
	no := Notice{Urgency: "today", Importance: "normal", Event: r.ID}
	switch r.Type {
	case kube.TypeJobEnded:
		var j kube.JobEnded
		if json.Unmarshal(r.Data, &j) != nil || j.Outcome != "failed" {
			return no, false
		}
		if j.Template == n.Class || n.isNotice(j.Task) {
			// Its task may be tried again; one that ends failed is logged
			// from its task.failed. One whose words notify-owner refused
			// (its exit code dispatch.ExitRefused) is not tried again.
			args := []any{"job", j.Job, "task", j.Task, "attempt", j.Attempt, "reason", j.Reason}
			if j.ExitCode != nil {
				args = append(args, "exit_code", *j.ExitCode, "refused", *j.ExitCode == dispatch.ExitRefused)
			}
			n.Logger.Warn("a notice's attempt failed", args...)
			return no, false
		}
		// The dispatcher ended it on purpose: what it would say, recorded
		// withheld (handle), or told when the dispatcher asked (an overrun).
		if j.EndedBy != "" {
			no.Title = fmt.Sprintf("%s was ended by the dispatcher", j.Template)
			no.Text = fmt.Sprintf("The Job %s (%s, started by %s) was ended by the dispatcher on purpose at %s, not of itself: %s. The cluster says %s.",
				j.Job, j.Template, j.By, at(j.Ended), line(j.EndedBy, 300), j.Reason)
			if !n.NoCarman {
				no.Text += " The end record: " + n.record(r) + "."
			}
			if !j.EndedTold {
				no.Urgency, no.Importance = "whenever", "low"
			}
			break
		}
		// A session's pod its deadline ended: what it would say, recorded
		// withheld (handle).
		if isPodDeadline(j) {
			no.Title = fmt.Sprintf("%s: a session's pod reached its deadline", j.Template)
			ran := ""
			if j.Started != nil {
				ran = fmt.Sprintf(" after %s", j.Ended.Sub(*j.Started).Round(time.Minute))
			}
			no.Text = fmt.Sprintf("The Job %s (%s) ran a pod of session %s and reached its deadline at %s%s: an ordinary end of the pod, not a failure. "+
				"The session goes on in the next pod: a turn it cut is woken again, its registered commands' ends wake it, and otherwise the next message does. "+
				"What it cut and what wakes it: %s.",
				j.Job, j.Template, j.Session, at(j.Ended), ran, n.log("lifecycle.session.pod.deadline"))
			no.Urgency, no.Importance = "whenever", "low"
			break
		}
		// A program that reports its own failure did, if it ended on its
		// own (it has an exit code); killed, it could not.
		if j.NotifiesOwner && j.ExitCode != nil && j.Reason != "DeadlineExceeded" {
			return no, false
		}
		how := j.Reason
		if j.ExitCode != nil {
			how += fmt.Sprintf(", exit code %d", *j.ExitCode)
		}
		// Only the cluster's own words for why: its messages and the log's
		// lines stay in the dispatcher's log (ADR 0048).
		more := ""
		if w := j.Why; w != nil {
			for _, r := range []string{w.PodReason, w.Termination} {
				if r != "" && r != j.Reason && kubeWord.MatchString(r) {
					how += ", " + r
				}
			}
			if w.Killed != "" {
				how += ", killed for its " + w.Killed
				if w.Killed == "memory" && kubeQuantity.MatchString(w.MemoryLimit) {
					how += " at its limit of " + w.MemoryLimit
				}
			}
			if w.PodReason == "Evicted" {
				how += ", evicted from its node (the node ran short, not the pod's own limit)"
			}
			more = fmt.Sprintf(" Why, with its log's last lines if kept: %s.", n.record(r))
		}
		no.Title = fmt.Sprintf("%s failed", j.Template)
		if n.NoCarman {
			more += fmt.Sprintf(" Its log, while the cluster keeps the Job: %s. What ran lately: %s.", n.kubectl("logs job/"+j.Job), n.deploy("dispatch status"))
		} else if more == "" {
			more = " The end record: " + n.record(r) + "."
		}
		no.Text = fmt.Sprintf("The Job %s (%s, started by %s) failed at %s: %s.%s%s",
			j.Job, j.Template, j.By, at(j.Ended), strings.TrimPrefix(how, ", "), sessionWords(j), more)
	case TypeTaskFinished:
		var f struct{ State, First, Routine, Agent, Scheduled, By string }
		if json.Unmarshal(r.Data, &f) != nil || f.Routine == "" || f.State != "failed" {
			return no, false
		}
		no.Title = fmt.Sprintf("The routine %s of %s failed", line(f.Routine, 60), line(f.Agent, 60))
		no.Text = fmt.Sprintf("The scheduled run %s ran the routine %s of agent %s as a session's task (%s), which ended failed: %s. "+
			"Its task, with the session that holds the run's conversation: %s.",
			line(f.Scheduled, 80), line(f.Routine, 60), line(f.Agent, 60), r.Subject, line(f.First, 300),
			n.command("show task "+r.Subject, "task show "+r.Subject))
		if n.NoCarman {
			no.Text += " What ran lately: " + n.deploy("dispatch status") + "."
		}
	case TypeRoutineNotRun:
		var nr records.NotRun
		if json.Unmarshal(r.Data, &nr) != nil || nr.Routine == "" {
			return no, false
		}
		since, rest, next := "", "", ""
		if !nr.Since.IsZero() {
			since = " (since " + at(nr.Since) + ")"
		}
		if len(nr.Rest) > 0 {
			rest = fmt.Sprintf(" Nor do the routines after it in this run (%s).", line(strings.Join(nr.Rest, ", "), 120))
		}
		if !nr.Next.IsZero() {
			next = " The schedule's next run is at " + at(nr.Next) + "."
		}
		no.Title = fmt.Sprintf("The routine %s of %s did not run", line(nr.Routine, 60), line(nr.Agent, 60))
		no.Text = fmt.Sprintf("The scheduled run %s did not run the routine %s of agent %s: its session never started: %s%s. "+
			"It waited to start until %s (%s), and was then let go: nothing of it ran, and it did not fail.%s%s Its task: %s.",
			line(nr.Scheduled, 80), line(nr.Routine, 60), line(nr.Agent, 60), line(nr.Why, 300), since,
			at(nr.Until), line(nr.By, 20), rest, next, n.command("show task "+r.Subject, "task show "+r.Subject))
	case kube.TypeRunMissed:
		var m kube.RunMissed
		if json.Unmarshal(r.Data, &m) != nil {
			return no, false
		}
		no.Title = fmt.Sprintf("%s did not run", m.CronJob)
		look := "The missed tick: " + n.record(r)
		if n.NoCarman {
			look = "Look: " + n.kubectl("get cronjob "+m.CronJob) + ", and " + n.kubectl("get events --field-selector involvedObject.name="+m.CronJob)
		}
		no.Text = fmt.Sprintf("The CronJob %s (%q, %s) was due to run at %s, and no Job of it started within %s. It may be suspended, or the cluster was down past its catch-up. %s.",
			m.CronJob, m.Schedule, zoneOr(m.TimeZone), at(m.Tick), m.Grace, look)
	case dispatch.TypeFailed:
		// A failed task is told by its Job's end, or its overrun; a
		// notice's own is taken in by handle (noticeEnded).
		return no, false
	case dispatch.TypeNotStarted, dispatch.TypeOverran:
		if n.isNotice(r.Subject) {
			n.Logger.Error("a notice did not go out", "task", r.Subject, "event", r.Type)
			return no, false
		}
		var tr dispatch.Transition
		_ = json.Unmarshal(r.Data, &tr)
		class, why := "", ""
		if st, err := n.Log.Explain(ctx, r.Subject); err == nil {
			class = " (" + st.Spec.Class + ")"
			if st.Reason.Kind != dispatch.ReasonNone {
				why = fmt.Sprintf(" It is held by %s", st.Reason.Kind)
				if st.Reason.Detail != "" {
					why += ": " + line(st.Reason.Detail, 200)
				}
				why += "."
			}
		}
		if r.Type == dispatch.TypeNotStarted {
			by := ""
			if tr.StartBy != nil {
				by = " by " + at(*tr.StartBy)
			}
			no.Title = fmt.Sprintf("%s has not started", r.Subject)
			// A schedule's task has waited since its tick, which its ID
			// names; it starts late rather than not at all (ADR 0059),
			// its time running from its start.
			waiting := ""
			if i := strings.LastIndex(r.Subject, "@"); i > 0 {
				if tick, err := time.Parse(time.RFC3339, r.Subject[i+1:]); err == nil {
					waiting = " It has waited since its tick at " + at(tick) + ", and its time to run counts from when it starts."
				}
			}
			no.Text = fmt.Sprintf("The task %s%s was to start%s and has not; it is still waiting to.%s%s See: %s.",
				r.Subject, class, by, why, waiting, n.command("status "+r.Subject, "status "+r.Subject))
		} else {
			look := "carman status " + r.Subject
			if n.NoCarman {
				job := kube.JobName(r.Subject, attemptNumber(tr.Attempt))
				look = n.kubectl("get job "+job) + ", and its log: " + n.kubectl("logs job/"+job)
			}
			no.Title = fmt.Sprintf("%s ran too long", r.Subject)
			no.Text = fmt.Sprintf("The task %s%s, attempt %s, ran past its time limit and is counted failed; the dispatcher never heard that its Job ended. The Job may still be running. Check: %s.", r.Subject, class, tr.Attempt, look)
		}
	case dispatch.TypeMissed:
		var tr dispatch.Transition
		if json.Unmarshal(r.Data, &tr) != nil || tr.Tick == nil {
			return no, false
		}
		no.Urgency, no.Importance = "whenever", "low"
		no.Title = fmt.Sprintf("The schedule %s skipped %d run(s)", r.Subject, tr.Skipped)
		no.Text = fmt.Sprintf("The dispatcher was down across %d tick(s) of the schedule %s; on its return it ran only the latest, %s. Its log: %s.",
			tr.Skipped, r.Subject, at(*tr.Tick), n.record(r))
	case TypeMessage:
		var m message.Message
		if json.Unmarshal(r.Data, &m) != nil || m.To != "owner" {
			return no, false
		}
		// A task's ask for more, which the dispatcher carries: what the
		// owner needs to act on it is in the notice itself.
		if m.From == message.Dispatcher && m.Asks != nil && m.Asks.Task != "" && m.Asks.Flags != "" {
			return n.askNotice(no, m.ID, *m.Asks), true
		}
		who := m.From
		if m.Agent != "" {
			who = "agent " + m.Agent
			if m.Name != "" {
				who += ", session " + m.Name
			}
		}
		// The notice goes over a chat channel that is mostly trusted and not
		// private (ADR 0048): it carries the message's first line, which the
		// sender writes to say roughly what this is about, and how to read
		// the rest. The body stays in the log.
		about := strings.TrimSpace(m.Body)
		if k := strings.IndexByte(about, '\n'); k >= 0 {
			about = strings.TrimSpace(about[:k])
		}
		if r := []rune(about); len(r) > 240 {
			about = string(r[:240]) + "…"
		}
		// The title names the session by the start of its id and says what
		// the message is about, so that two notices from one night (two
		// runs of one agent) are told apart in a list of titles.
		no.Title = "A message from " + who
		if id, ok := strings.CutPrefix(m.From, "session/"); ok && id != "" {
			no.Title += " (" + id[:min(len(id), 8)] + ")"
		}
		if about != "" {
			short := about
			if r := []rune(short); len(r) > 100 {
				short = string(r[:100]) + "…"
			}
			no.Title += ": " + short
		}
		// A routine without a session has no conversation to take an
		// answer. This also holds when the answering agent timed out and
		// the dispatcher forwarded the original questions (ADR 0121).
		id, session := strings.CutPrefix(m.From, "session/")
		local := m.Host || (n.Place != "" && m.Agent == n.Place)
		read := n.command("show "+m.ID, "message "+m.ID)
		no.Text = about + "\n\n"
		switch {
		case m.From == message.Dispatcher:
			no.Text += "All of it: " + read + ". It is the dispatcher's own and needs no answer."
		case m.Kind == message.KindQuestions && (!session || id == ""):
			no.Text += "All of it: " + read + ". No resumable conversation was found for this run."
		case m.Vouched:
			// SendVouched to the owner is the survey's one line. It names the list.
			no.Text = about
		default:
			if !n.NoCarman && session && !local && id != "" && (n.CanGo == nil || n.CanGo(ctx, id)) {
				no.Text += "Go to its session: carman go " + short(id) + "."
			} else {
				no.Text += "All of it: " + read + "."
			}
			to := answerer(m.From, m.Agent, m.Name)
			if local {
				to = "your session on your machine"
				if m.Name != "" {
					to = "your session " + line(m.Name, 80) + " on your machine"
				}
			}
			no.Text += fmt.Sprintf(" To answer %s: %s 'YOUR ANSWER'.", to, n.command("reply "+m.ID, "reply "+m.ID))
		}
		if len(m.Passed) > 0 {
			no.Text += fmt.Sprintf(" It came to you, not to the session that made its task, as that session is gone: %s.", line(strings.Join(m.Passed, "; "), 200))
		}
	case TypeModelSwitched:
		var w struct {
			Session, Name, Agent, Mode, Kind, Why, From, To, Words string
			Default, Local, Tell                                   bool
			At                                                     time.Time
		}
		// Only the one the dispatcher marked to be told: the first that
		// put a session off its model, within the day's bound. Those
		// that follow while it is off, a request run again elsewhere and
		// a job's session (its run says the same in its own record of
		// use, which is told below) are recorded and not told.
		if json.Unmarshal(r.Data, &w) != nil || !w.Tell || w.Local || w.Mode == "headless" || w.From == "" || w.To == "" {
			return no, false
		}
		who := "session " + line(w.Name, 80)
		if w.Name == "" {
			who = "a session"
		}
		if w.Agent != "" {
			who += " of agent " + line(w.Agent, 80)
		}
		id := w.Session
		if len(id) > 8 {
			id = id[:8]
		}
		no.Title = fmt.Sprintf("The harness changed the model of %s", who)
		no.Text = fmt.Sprintf("The harness of %s changed its model by itself at %s: it asked for %s and is now answered by %s.", who, at(w.At), line(w.From, 80), line(w.To, 80))
		if w.Words != "" {
			no.Text += fmt.Sprintf(" The harness said: %s.", strings.TrimRight(line(w.Words, 200), "."))
		}
		switch {
		case w.Kind == "model_fallback":
			no.Text += " That is for the turn: the harness asks for its model again at the next one."
		case w.Default:
			no.Text += " It made " + line(w.To, 80) + " its default too."
		default:
			no.Text += " It stays there until somebody changes it."
		}
		if n.NoCarman || (n.Place != "" && w.Agent == n.Place) || (n.CanGo != nil && !n.CanGo(ctx, w.Session)) {
			no.Text += " The record: " + n.record(r) + "."
		} else {
			no.Text += " Go to it: carman go " + id + "."
		}
		if w.Kind != "model_fallback" {
			no.Text += " Use /model in the session to change it back."
		}
	case TypeRunUsage:
		var u struct {
			Agent, Routine, Task, Message string
			Switched                      []string
		}
		if json.Unmarshal(r.Data, &u) != nil || len(u.Switched) == 0 {
			return no, false
		}
		what := "A run of " + line(u.Routine, 80)
		if u.Routine == "" {
			what = "A run"
		}
		if u.Agent != "" {
			what += " (agent " + line(u.Agent, 80) + ")"
		}
		said := make([]string, 0, 3)
		for _, s := range u.Switched[:min(len(u.Switched), 2)] {
			said = append(said, line(s, 150))
		}
		if len(u.Switched) > 2 {
			said = append(said, fmt.Sprintf("and %d more", len(u.Switched)-2))
		}
		no.Urgency, no.Importance = "whenever", "low"
		no.Title = what + " was answered by another model than it asked for"
		no.Text = fmt.Sprintf("%s was answered by another model than it asked for: %s. Its harness changed the model by itself; the run went on and its work stands as done by that model. Nothing is to be put back: its next run asks for its own model again. Which runs this happened in: %s.",
			what, strings.Join(said, "; "), n.command("status", "status"))
	case disk.TypeLow:
		var d disk.Low
		if json.Unmarshal(r.Data, &d) != nil || d.Node == "" {
			return no, false
		}
		// Told at once: a disk can fill within hours, and at the kubelet's
		// own threshold it evicts what runs on the node (ADR 0124).
		no.Urgency, no.Importance = "now", "normal"
		if d.Last {
			no.Importance = "high"
		}
		fsName := disk.FSWords(d.Filesystem)
		if d.Volumes {
			fsName = disk.VolumesWords(d.Filesystem)
		}
		setting := d.Setting
		if setting == "" {
			setting = "dispatcher.disk.below"
		}
		// Not the node's name, which is often its host's (ADR 0048): the
		// log has it. The filesystem's, which is the kubelet's.
		no.Title = fmt.Sprintf("A node of the cluster has %s of disk free", gib(d.Free))
		if d.Filesystem != "" {
			no.Title += " on its " + d.Filesystem + " filesystem"
		}
		no.Text = fmt.Sprintf("At %s a node of the cluster had %s free of %s on %s, under the line of %s ("+setting+"). "+
			"The kubelet evicts the node's pods when free space reaches its own threshold, well under this.",
			at(d.At), gib(d.Free), gib(d.Capacity), fsName, gib(d.Below))
		if !d.Since.IsZero() && d.Withheld == "" {
			// Told once it had stayed under the line a while: not churn
			// that the kubelet's image collection brings back.
			no.Text = fmt.Sprintf("Since %s a node of the cluster has had less free than the line of %s ("+setting+") on %s, "+
				"for longer than %s (dispatcher.disk.after): at %s it had %s free of %s. "+
				"The kubelet evicts the node's pods when free space reaches its own threshold, well under this.",
				at(d.Since), gib(d.Below), fsName, waited(d.After), at(d.At), gib(d.Free), gib(d.Capacity))
		}
		if i := d.Inodes; i != nil {
			// Its inodes, at the line taken as a share of its size.
			no.Title = fmt.Sprintf("A node of the cluster has %.1f%% of its inodes free", i.Share)
			no.Text = fmt.Sprintf("At %s a node of the cluster had %.1f%% of its inodes free (%s of %s) on %s, under %.1f%%: the line of %s "+
				"as a share of its %s ("+setting+"). With no inode free no file can be made, whatever the free space; the kubelet evicts on inodes too.",
				at(d.At), i.Share, count(i.Free), count(i.Total), fsName, i.Line, gib(d.Below), gib(d.Capacity))
			if !d.Since.IsZero() && d.Withheld == "" {
				no.Text += fmt.Sprintf(" It has been under that line since %s, longer than %s (dispatcher.disk.after).", at(d.Since), waited(d.After))
			}
		}
		if d.Holds {
			no.Text += " " + holdsWords(d.HoldAbove)
		}
		// What fills it. Not with a hold, whose words come first within
		// the bound: the readings name the pods.
		switch {
		case d.Holds:
		case d.Volumes:
			no.Text += " What fills it: sessions' volumes (the task list names each one's size on the node), standing agents' homes, kept trials."
		default:
			if len(d.Holders) > 0 {
				var hs []string
				for _, h := range d.Holders[:min(len(d.Holders), 3)] {
					hs = append(hs, fmt.Sprintf("%s/%s %s", line(h.Namespace, 40), line(h.Name, 60), gib(h.Bytes)))
				}
				no.Text += " The pods holding most of their own storage (writable layer, logs, emptyDir; not their volumes): " + strings.Join(hs, ", ") + "."
			}
			no.Text += " What else fills a node: the volumes of standing agents' homes and of sessions, the container store's images, kept trials."
		}
		no.Text += fmt.Sprintf(" The readings, with the node's name: %s.", n.record(r))
	case disk.TypeUnread:
		var d disk.Unread
		if json.Unmarshal(r.Data, &d) != nil {
			return no, false
		}
		// Told at once, as a crossing is: a watch that goes blind may do so
		// as the disk fills (the kubelet itself can lose the disk's
		// figures), and of high importance when its last reading was
		// already under a line.
		no.Urgency, no.Importance = "now", "normal"
		no.Title = "The node disk watch cannot read the nodes' free space"
		no.Text = fmt.Sprintf("Since %s the dispatcher has not read the nodes' free disk space: %s. ", at(d.Since), line(d.Why, 140))
		if d.Held == nil {
			no.Text += "Until it can, a disk that fills is not told. "
		}
		// With a hold in force, the hold's words in place of the last
		// reading, within the bound.
		if l := d.Last; l != nil && d.Held == nil {
			no.Text += fmt.Sprintf("Its last reading, at %s (%s before this), was %s free", at(l.At), ago(d.At.Sub(l.At)), gib(l.Free))
			if l.Under > 0 {
				no.Importance = "high"
				no.Title = fmt.Sprintf("The node disk watch cannot read the nodes' free space, last seen at %s", gib(l.Free))
				no.Text += fmt.Sprintf(", already under the line of %s", gib(l.Under))
			}
			no.Text += ". "
		}
		no.Text += "It needs nodes: list and nodes/stats: get for its account (dispatcher.disk) and the kubelets' port reachable from its pod. "
		switch h := d.Held; {
		case h != nil:
			// A hold that cannot read does not end: what the owner can do.
			no.Importance = "high"
			no.Title = "New sessions stay held: the node disk watch cannot read " + h.FSWords()
			no.Text += fmt.Sprintf("New sessions, held since %s as %s, stay held until it reads %s again on every node; "+
				"to let them start sooner, set dispatcher.disk.admitBelow to null and deploy. ",
				at(h.Since), h.UnderWords(), h.AboveWords())
		case d.HoldBlind:
			no.Text += "Nor can the hold on new sessions read its disk (dispatcher.disk.admitOn): they start whatever it has free. "
		}
		no.Text += fmt.Sprintf("What it was told: %s.", n.record(r))
		if len(d.Read) > 0 {
			no.Text += fmt.Sprintf(" It still reads %d node(s).", len(d.Read))
		}
	case harnessvet.TypeHeld:
		// A candidate held by its vetting, or by the dispatcher for a
		// vetting that ended with no verdict; the owner's own hold is not
		// told back to him (ADR 0176).
		var d harnessvet.Decision
		if json.Unmarshal(r.Data, &d) != nil || d.By == harnessvet.ByOwner {
			return no, false
		}
		no.Urgency, no.Importance = "today", "normal"
		no.Title = fmt.Sprintf("The harness %s is held: pods stay on the version promoted", d.Version)
		no.Text = fmt.Sprintf("The candidate %s (on agent image %s) was held at %s by %s: %s. It is not vetted again until another version or another agent image is built.",
			d.Version, shortDigest(d.Base), at(d.At), d.By, d.Why)
		verdict := n.record(r)
		if n.NoCarman {
			no.Text += fmt.Sprintf(" To take it anyway: dispatcher harness promote %s 'WHY'.", d.Version)
			verdict = n.log(harnessvet.TypeVetted)
		}
		no.Text += " The verdict: " + verdict + "."
		no.Text += failedRows(d.Failed, Most-utf8.RuneCountInString(no.Text))
	case harnessvet.TypeBehind:
		var b harnessvet.Behind
		if json.Unmarshal(r.Data, &b) != nil {
			return no, false
		}
		no.Urgency, no.Importance = "today", "normal"
		no.Title = fmt.Sprintf("Pods have been behind the harness's %s channel for %s", b.Channel, waited(b.At.Sub(b.Since).Round(time.Hour).String()))
		no.Text = fmt.Sprintf("Since %s the %s channel has been at a version above the one pods start from (now %s against %s), with no candidate in vetting, for longer than %s.",
			at(b.Since), b.Channel, b.Version, b.Promoted, waited(b.After))
		switch {
		case !n.NoCarman && b.Held != "":
			no.Text += fmt.Sprintf(" The version %s is held. The verdicts: %s.", b.Held, n.log(harnessvet.TypeVetted))
		case !n.NoCarman && b.Aside != "":
			no.Text += fmt.Sprintf(" The version %s was set aside when you promoted another over it. The record: %s.", b.Aside, n.record(r))
		case b.Held != "":
			no.Text += fmt.Sprintf(" The version %s is held: dispatcher harness show says why.", b.Held)
		case b.Aside != "":
			no.Text += fmt.Sprintf(" The version %s was set aside when you promoted another over it, and is not vetted again on this agent image; to take it: dispatcher harness promote %s 'WHY'.", b.Aside, b.Aside)
		case b.Unmoved != "":
			no.Text += fmt.Sprintf(" The version %s is promoted, but the warm job has not put it on the warm tag: its runs say why (%s).", b.Unmoved, n.log(harnessvet.TypeReport))
		default:
			no.Text += " No candidate was built: the warm job's runs say why (" + n.log(harnessvet.TypeReport) + ")."
		}
	case disk.TypeHeld, disk.TypeHeldAfter:
		var d disk.Held
		// Told with the crossing of the same reading, where there was one;
		// one whose notice waits is told by its disk.held.after.
		if json.Unmarshal(r.Data, &d) != nil || d.Low != "" || d.Waiting {
			return no, false
		}
		no.Urgency, no.Importance = "now", "normal"
		fsName := d.FSWords()
		no.Title = fmt.Sprintf("New sessions are held: a node of the cluster has %s of disk free", gib(d.Free))
		no.Text = fmt.Sprintf("At %s a node of the cluster had %s free of %s on %s, under %s, under which no new session starts (dispatcher.disk.admitBelow).",
			at(d.Since), gib(d.Free), gib(d.Capacity), fsName, gib(d.Below))
		if i := d.Inodes; i != nil {
			no.Title = fmt.Sprintf("New sessions are held: a node of the cluster has %.1f%% of its inodes free", i.Share)
			if d.InodeLine {
				no.Text = fmt.Sprintf("At %s a node of the cluster had %.1f%% of its inodes free (%s of %s) on %s, under %.1f%%, under which no new session starts (dispatcher.disk.admitInodesBelow).",
					at(d.Since), i.Share, count(i.Free), count(i.Total), fsName, i.Line)
			} else {
				no.Text = fmt.Sprintf("At %s a node of the cluster had %.1f%% of its inodes free on %s, under %.1f%%, the line of %s under which no new session starts (dispatcher.disk.admitBelow) as a share of its %s.",
					at(d.Since), i.Share, fsName, i.Line, gib(d.Below), gib(d.Capacity))
			}
		}
		if r.Type == disk.TypeHeldAfter {
			no.Title = fmt.Sprintf("New sessions have been held for %s: a node of the cluster has %s of disk free", waited(d.After), gib(cmp.Or(d.Now, d.Free)))
			if d.Inodes != nil {
				no.Title = fmt.Sprintf("New sessions have been held for %s: a node of the cluster has %.1f%% of its inodes free", waited(d.After), d.Inodes.Share)
			}
			now := ""
			if d.Now > 0 && d.Inodes == nil {
				now = fmt.Sprintf(", with %s free", gib(d.Now))
			}
			no.Text += fmt.Sprintf(" It still held at %s%s, after %s (dispatcher.disk.after).", at(d.At), now, waited(d.After))
		}
		no.Text += " " + holdsWords(d.AboveWords()) + fmt.Sprintf(" The readings: %s.", n.record(r))
	case TypeColdFailed:
		var e struct {
			Detail struct {
				Tries       int    `json:"tries"`
				Agent       string `json:"agent"`
				Task        string `json:"task"`
				VolumeBytes int64  `json:"volume_bytes"`
			} `json:"detail"`
		}
		if json.Unmarshal(r.Data, &e) != nil || e.Detail.Tries != tiers.ColdToldAt {
			return no, false
		}
		d := e.Detail
		size := ""
		if d.VolumeBytes > 0 {
			size = fmt.Sprintf(", %s when its last pod ended,", gib(uint64(d.VolumeBytes)))
			no.Title = fmt.Sprintf("A session's volume of %s cannot leave the node", gib(uint64(d.VolumeBytes)))
		} else {
			no.Title = "A session's volume cannot leave the node"
		}
		// Today: it holds the node's disk, which the disk watch tells
		// apart when it runs low.
		no.Urgency, no.Importance = "today", "normal"
		no.Text = fmt.Sprintf("The copy to the store of session %s (agent %s, task %s) failed %d times in a row, so its volume%s stays on the node. "+
			"It is tried again, after the copies not yet tried, at a wait that doubles to six hours. Recent failures: %s.",
			line(short(r.Subject), 40), line(d.Agent, 60), line(d.Task, 60), d.Tries, size,
			n.log(TypeColdFailed))
		if n.NoCarman {
			no.Text += " Its task: " + n.deploy("dispatch task show "+line(d.Task, 60)) + "."
		}
	case TypeRenewalFailed:
		var d RenewalFailed
		if json.Unmarshal(r.Data, &d) != nil || !renewalKey.MatchString(d.Key) || d.Since.IsZero() || d.Expires.IsZero() {
			return no, false
		}
		no.Title, no.Text = n.renewal(r, d)
		if no.Title == "" {
			return no, false
		}
		if d.Kind == "ended" || d.Kind == "denied" {
			no.Importance = "high"
		}
	case meter.TypeKeptEnded:
		var d meter.KeptEnded
		if json.Unmarshal(r.Data, &d) != nil || !keptKey.MatchString(d.Key) || d.Until.IsZero() {
			return no, false
		}
		no.Title, no.Text = n.keptEnded(d)
	case TypeCodexRefused:
		var d CodexRefused
		if json.Unmarshal(r.Data, &d) != nil || d.Since.IsZero() || d.Asked.IsZero() || d.Status < 400 || d.Status > 499 {
			return no, false
		}
		no.Title, no.Text = n.codexRefused(d)
		no.Urgency, no.Importance = "now", "high"
	case TypeCodexUnanswered:
		var d CodexUnanswered
		if json.Unmarshal(r.Data, &d) != nil || d.Since.IsZero() || d.Asked.IsZero() || d.Status < 400 || d.Status > 499 {
			return no, false
		}
		no.Title, no.Text = n.codexUnanswered(d)
		no.Urgency, no.Importance = "now", "high"
	case owners.TypeOrphan:
		var d owners.Orphans
		if json.Unmarshal(r.Data, &d) != nil || len(d.Groups) == 0 {
			return no, false
		}
		// Told today: it holds the node's memory and CPU, not yet its
		// life (ADR 0130). Nothing was deleted.
		no.Title, no.Text = n.orphans(r, d)
	case owners.TypeUnread:
		var d owners.Unread
		if json.Unmarshal(r.Data, &d) != nil {
			return no, false
		}
		no.Title = "The dispatcher cannot list the sandbox to say whose everything is"
		no.Text = fmt.Sprintf("Since %s the dispatcher has not listed the sandbox and its own namespace, so what runs there with no owner is not told. "+
			"It needs its Role in the sandbox (dispatcher-reads-the-sandbox) and get and list of Deployments, StatefulSets and ReplicaSets in its own namespace. What it was told: %s.",
			at(d.Since), n.record(r))
	default:
		return no, false
	}
	return n.fit(no, r), true
}

// renewal is the notice of a renewal that failed (ADR 0148): what failed
// and since when, the time the token it has is left, and what a person
// does; for a refusal of the sign-in itself, that a person signs in
// again. "" for a kind it does not know.
func (n *Notifier) renewal(r dispatch.Record, d RenewalFailed) (string, string) {
	what, container := "the egress proxy's credential "+d.Key, "renew-"+d.Key
	signIn := "Its renewal's command says how to sign in again."
	standing := n.record(r)
	if n.NoCarman {
		standing = n.kubectl("logs deploy/egress -c " + container)
	}
	if d.Key == "codex" {
		what = "the Codex sign-in the egress proxy holds"
		signIn = "A person must sign in again: codex login on their own machine, under a CODEX_HOME of its own, and its auth.json put in the secret egress.codex.secret names; the renewal takes it within a few minutes."
		if n.NoCarman {
			standing = n.kubectl("exec deploy/egress -c "+container+" -- codex-credential status") + "; its log: " + standing
		}
	}
	// The renewal's word, held to the shapes it is said in: a status with a
	// plain code, or the name of the error that kept it from the service.
	said := ""
	if renewalSaid.MatchString(d.Said) {
		said = " (" + d.Said + ")"
	}
	when := r.Time
	if when.IsZero() {
		when = n.now()
	}
	runs, ran := "", !d.Expires.After(when)
	if !ran {
		runs = fmt.Sprintf("The token it has runs out at %s, %s from now", at(d.Expires), span(d.Expires.Sub(when)))
	}
	var title, text string
	switch d.Kind {
	case "ended":
		title = "The Codex sign-in has ended: a person must sign in again"
		if d.Key != "codex" {
			title = "The credential " + d.Key + " has ended: a person must sign in again"
		}
		then := runs + ", and the agents' requests that need it are refused from then on."
		if ran {
			then = "The token it has ran out at " + at(d.Expires) + ": the agents' requests that need it are refused."
		}
		text = fmt.Sprintf("At %s the service refused to renew %s%s: it no longer takes the sign-in's refresh token, so the sign-in is gone for good and is not tried again. "+
			"%s %s Its standing: %s.", at(d.Since), what, said, then, signIn, standing)
	case "denied":
		// A 401 with no code: most likely the sign-in, but an edge or a
		// proxy between answers so too.
		title = "The renewal of " + what + " was refused: most likely a person must sign in again"
		then := runs + ", and the agents' requests that need it are refused from then on."
		if ran {
			then = "The token it has ran out at " + at(d.Expires) + ": the agents' requests that need it are refused."
		}
		ask := ""
		if n.NoCarman && d.Key == "codex" {
			ask = " To try once more first: " + n.kubectl("exec deploy/egress -c "+container+" -- codex-credential refresh") + "."
		}
		text = fmt.Sprintf("At %s the service refused to renew %s%s, saying no more: most likely the sign-in has ended, though an edge or a proxy between may have answered. "+
			"It is not tried again unless a person asks. %s%s %s Its standing: %s.", at(d.Since), what, said, then, ask, signIn, standing)
	case "refused", "unanswered", "unreachable":
		how := map[string]string{
			"refused":     "the service refused the renewal" + said + ", though not the sign-in itself",
			"unanswered":  "the service did not answer it" + said,
			"unreachable": "it did not reach the service" + said,
		}[d.Kind]
		then := runs + "; if no renewal gets through by then, the agents' requests that need it are refused until one does."
		if ran {
			then = "The token it has ran out at " + at(d.Expires) + ": the agents' requests that need it are refused until a renewal gets through."
		}
		title = "The renewal of " + what + " keeps failing"
		text = fmt.Sprintf("The renewal of %s has failed since %s: %s. It is tried again after a wait; this is told once. %s Its standing: %s.",
			what, at(d.Since), how, then, standing)
	}
	return title, text
}

// codexRefused is the notice of the plan's host refusing the sign-in the
// renewal gave at the meter's ask: a renewal does not cure it, so a person
// looks at the account and the sign-in.
func (n *Notifier) codexRefused(d CodexRefused) (string, string) {
	said := fmt.Sprintf("status %d", d.Status)
	if codexCode.MatchString(d.Code) {
		said += " " + d.Code
	}
	where := ""
	if codexPath.MatchString(d.Path) {
		where = " at " + d.Path
	}
	detail := " The steps: " + n.log(meter.TypeCodexRefresh) + "."
	if n.NoCarman {
		detail = " The renewal's standing: " + n.kubectl("exec deploy/egress -c renew-codex -- codex-credential status") + "." + detail
	}
	title := "The plan's host refuses the Codex sign-in even after a renewal"
	text := fmt.Sprintf("Since %s the plan's host has refused the Codex sign-in the egress proxy holds (%s%s). At %s the meter asked its renewal to renew it at once; "+
		"the token the proxy has held since is refused too, so a renewal does not cure it: the agents' Codex requests are refused. "+
		"A person looks at the account (its plan, its workspace, its access to Codex) and, if that stands, signs in again: codex login on their own machine, "+
		"under a CODEX_HOME of its own, and its auth.json put in the secret egress.codex.secret names. "+
		"This is told once until a request passes.%s", at(d.Since), said, where, at(d.Asked), detail)
	return title, text
}

// codexUnanswered is the notice of the meter's ask for a renewal that the
// renewal did not answer with another token: nothing else tells of it (a
// renewal that does not read the ask, or is not running, says nothing).
func (n *Notifier) codexUnanswered(d CodexUnanswered) (string, string) {
	said := fmt.Sprintf("status %d", d.Status)
	if codexCode.MatchString(d.Code) {
		said += " " + d.Code
	}
	where := ""
	if codexPath.MatchString(d.Path) {
		where = " at " + d.Path
	}
	waited := "a while"
	if w, err := time.ParseDuration(d.Waited); err == nil && w > 0 {
		waited = span(w)
	}
	asked := "the meter asked its renewal to renew it"
	why := "Most likely the renewal did not read the ask: it runs an image older than the ask (a deploy keeps the renewals' image unless a script they run changed), " +
		"or is not running; or it cannot reach the service, or its refresh token was refused before, told then."
	if d.Unasked != "" {
		asked = "the meter could not write its ask for a renewal (its log says why)"
		why = "The ask did not reach the renewal."
	}
	detail := "The steps: " + n.log(meter.TypeCodexRefresh) + "."
	if n.NoCarman {
		detail = fmt.Sprintf("To renew now: %s. Its standing: %s.", n.kubectl("exec deploy/egress -c renew-codex -- codex-credential refresh"), n.kubectl("exec deploy/egress -c renew-codex -- codex-credential status"))
	}
	title := "The Codex sign-in the plan's host refuses was not renewed at the meter's ask"
	text := fmt.Sprintf("Since %s the plan's host has refused the Codex sign-in the egress proxy holds (%s%s). At %s %s; %s on, the proxy holds the same token "+
		"and the renewal told of no failure: the agents' Codex requests are refused. %s %s Told once until a request passes.", at(d.Since), said, where, at(d.Asked), asked, waited, why, detail)
	return title, text
}

// renewalTold is why a model.codex.unanswered is not told: the renewal
// told of its own failure (renewal.failed) at or after the ask, which is
// the answer the owner already has; "" where it did not.
func (n *Notifier) renewalTold(ctx context.Context, r dispatch.Record) (string, error) {
	var d CodexUnanswered
	if json.Unmarshal(r.Data, &d) != nil || d.Asked.IsZero() {
		return "", nil
	}
	recs, err := n.Log.Before(ctx, TypeRenewalFailed, meter.ProviderCodex, r.Seq, 5)
	if err != nil {
		return "", err
	}
	for _, p := range recs {
		var f RenewalFailed
		if json.Unmarshal(p.Data, &f) != nil || f.Key != "codex" || p.Time.Before(d.Asked) {
			continue
		}
		return fmt.Sprintf("the renewal told of its own failure (%s, at %s) after the meter's ask at %s", line(f.Kind, 20), at(p.Time), at(d.Asked)), nil
	}
	return "", nil
}

// keptKey and keptHost are the shapes of a kept credential's key and of a
// host a kept.ended may carry into a notice.
var (
	keptKey  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	keptHost = regexp.MustCompile(`^[A-Za-z0-9.-]{1,120}$`)
)

// keptEnded is the one notice of a credential kept for named agents whose
// until has passed (ADR 0168): the meter puts it on nothing,
// and its secret can be removed.
func (n *Notifier) keptEnded(d meter.KeptEnded) (string, string) {
	var hosts, agents []string
	for _, h := range d.Hosts {
		if keptHost.MatchString(h) {
			hosts = append(hosts, h)
		}
	}
	for _, a := range d.For {
		if keptKey.MatchString(a) {
			agents = append(agents, a)
		}
	}
	where := ""
	if len(hosts) > 0 {
		where = " for " + strings.Join(hosts, ", ")
	}
	whom := ""
	if len(agents) > 0 {
		whom = ", kept for " + strings.Join(agents, ", ") + ","
	}
	patch := ""
	if n.NoCarman {
		patch = ": " + n.kubectl(`patch secret egress-credentials --type json -p '[{"op":"remove","path":"/data/`+d.Key+`"}]'`)
	}
	title := fmt.Sprintf("The kept credential %s has ended", d.Key)
	text := fmt.Sprintf("The credential %s%s%s ended at %s (its until): the egress proxy puts it on no request now, and refuses each that asks for it. "+
		"Its secret can be removed: take its entry out of egress.credentials in the values (a deploy refuses an until in the past), deploy, "+
		"and remove the key from the secret egress.credentialsSecret names (egress-credentials as shipped)%s; and revoke it where it was issued, if it is still valid there. "+
		"Recent uses: %s. This is told once.",
		d.Key, whom, where, at(d.Until), patch, n.log(meter.TypeKeptUsed))
	return title, text
}

// span is a time ahead for a person: days and hours, or hours and
// minutes under a day.
func span(d time.Duration) string {
	if d < 24*time.Hour {
		return ago(d)
	}
	days, hours := int(d/(24*time.Hour)), int(d%(24*time.Hour)/time.Hour)
	s := fmt.Sprintf("%d days", days)
	if days == 1 {
		s = "1 day"
	}
	if hours > 0 {
		s += fmt.Sprintf(" %d h", hours)
	}
	return s
}

// orphans is the notice of a pass's orphans (ADR 0130), a few sentences
// however many there are: how many objects, of how many owners, and what
// they ask for together; the reasons to keep one, quoted as the agents'
// words; the command that removes the sandbox's; the two largest and
// whose they are; and where each object is named, with its owner, its
// size and its reason: the pass's record in the log. Where the whole does
// not fit within Most, the first two reasons are quoted, then one, the
// command is given in its shape (KIND/NAME), and the largest are one,
// then none: the record has them all.
func (n *Notifier) orphans(r dispatch.Record, d owners.Orphans) (string, string) {
	type orphan struct {
		owners.Entry
		group owners.Group
	}
	var all []orphan
	var total owners.Entry
	claims, unknown, asked := 0, 0, 0
	var first time.Time
	whose := map[string]bool{}
	sandboxes := map[string]bool{}
	atHome := false
	for _, g := range d.Groups {
		if g.Sandbox {
			sandboxes[g.Namespace] = true
		} else {
			atHome = true
		}
		if g.Owner.Kind == owners.KindNone {
			unknown += len(g.Entries)
		} else {
			whose[g.Owner.Key()] = true
		}
		for _, e := range g.Entries {
			if e.Maker != "" {
				// Told first to the session that made it (ADR
				// 0154), and still there.
				asked++
				if first.IsZero() || e.MakerAt.Before(first) {
					first = e.MakerAt
				}
			}
			all = append(all, orphan{e, g})
			total.Pods, total.CPU, total.Memory, total.Storage = total.Pods+e.Pods, total.CPU+e.CPU, total.Memory+e.Memory, total.Storage+e.Storage
			if e.Storage > 0 {
				claims++
			}
		}
	}
	inSandbox := len(sandboxes) > 0
	where := "the agents' sandbox"
	switch {
	case inSandbox && atHome:
		where = "the agents' sandbox and the installation's namespace"
	case atHome:
		where = "the installation's namespace"
	}
	things, have := "object", "has"
	if len(all) != 1 {
		things, have = "objects", "have"
	}
	var of []string
	switch len(whose) {
	case 0:
	case 1:
		of = append(of, "1 owner")
	default:
		of = append(of, fmt.Sprintf("%d owners", len(whose)))
	}
	if unknown > 0 {
		of = append(of, fmt.Sprintf("%d of none known", unknown))
	}
	size := total.Size()
	if claims > 1 {
		size = strings.Replace(size, "a claim of", fmt.Sprintf("%d claims of", claims), 1)
	}
	title := fmt.Sprintf("%d %s in %s with no owner alive", len(all), things, where)
	head := fmt.Sprintf("In %s, %d %s %s no owner the dispatcher can find, or one that ended more than %s ago (%s; together %s). Nothing was deleted.",
		where, len(all), things, have, line(d.After, 20), strings.Join(of, ", "), size)
	switch {
	case asked == 0:
	case len(all) == 1:
		head += fmt.Sprintf(" It was told first, at %s, to the session that made it or one above it, and is still there.", at(first))
	case asked == 1:
		head += fmt.Sprintf(" One was told first, at %s, to the session that made it or one above it, and is still there.", at(first))
	default:
		head += fmt.Sprintf(" %d of them were told first, from %s, to the sessions that made them or ones above them, and are still there.", asked, at(first))
	}
	end := fmt.Sprintf(" Each object, its owner and size, and any reason to keep it: %s, the record of %s.",
		n.record(r), at(d.At))

	// The largest by the memory and storage they ask for, then the CPU.
	held := func(e owners.Entry) int64 { return e.Memory + e.Storage }
	slices.SortStableFunc(all, func(a, b orphan) int {
		if c := cmp.Compare(held(b.Entry), held(a.Entry)); c != 0 {
			return c
		}
		return cmp.Compare(b.CPU, a.CPU)
	})
	var largest []string
	for _, o := range all[:min(len(all), 2)] {
		if o.Pods == 0 && o.Storage == 0 {
			break
		}
		w := fmt.Sprintf("%s %s (%s), ", line(o.Kind, 30), line(o.Name, 60), o.Size())
		if o.group.Owner.Kind == owners.KindNone {
			w += fmt.Sprintf("of none known (%s)", line(o.group.Owner.Why, 80))
		} else {
			own := o.Owner
			if own.Kind == "" {
				own = o.group.Owner
			}
			ended := "which ended at"
			if own.WorkloadGone {
				// The workload its pod ran in went, or its owner ended,
				// whichever came first (ADR 0154).
				ended = "gone or ended by"
			}
			w += fmt.Sprintf("left by %s, %s %s", line(own.Words(), 120), ended, at(own.Ended))
		}
		if inSandbox && atHome && !o.group.Sandbox {
			w += ", in the installation's namespace"
		}
		largest = append(largest, w)
	}
	theLargest := func(k int) string {
		if k == 0 {
			return ""
		}
		if len(all) == 1 {
			return " It is " + largest[0] + "."
		}
		return " The largest: " + strings.Join(largest[:k], "; ") + "."
	}
	var reasons []string
	for _, o := range all {
		if o.Keep != "" {
			// An agent's words, not the dispatcher's: quoted.
			reasons = append(reasons, fmt.Sprintf("%s %q", line(o.Name, 60), line(o.Keep, 120)))
		}
	}
	kept := func(k int) string {
		if len(reasons) == 0 {
			return ""
		}
		lead := fmt.Sprintf(" %d of them carry a reason to keep them", len(reasons))
		if len(reasons) == 1 {
			lead = " One carries a reason to keep it"
		}
		if k == 0 {
			return lead + ", in the record."
		}
		more := ""
		if len(reasons) > k {
			more = fmt.Sprintf("; and %d more", len(reasons)-k)
		}
		return lead + ", as the agent wrote it (sandbox/keep): " + strings.Join(reasons[:k], "; ") + more + "."
	}
	// The sandbox's only: the installation's namespace is the deploy's
	// and the dispatcher's, not a command's to remove from.
	ns := "NAMESPACE"
	if len(sandboxes) == 1 {
		for s := range sandboxes {
			ns = line(s, 63)
		}
	}
	var del []string
	for _, o := range all {
		if o.group.Sandbox {
			del = append(del, strings.ToLower(line(o.Kind, 30))+"/"+line(o.Name, 80))
		}
	}
	remove := func(whole bool) string {
		if !n.NoCarman {
			return ""
		}
		s := ""
		switch {
		case inSandbox && whole && len(sandboxes) == 1:
			s = fmt.Sprintf(" To remove the sandbox's: kubectl --context %s -n %s delete %s.", n.Context, ns, strings.Join(del, " "))
		case inSandbox:
			s = fmt.Sprintf(" To remove one of the sandbox's: kubectl --context %s -n %s delete KIND/NAME.", n.Context, ns)
		}
		if atHome {
			s += " None is given for the installation's namespace."
		}
		return s
	}

	k, whole, big := 0, false, 0
	text := func() string { return head + theLargest(big) + kept(k) + remove(whole) + end }
	try := func(set func()) {
		k0, big0, whole0 := k, big, whole
		set()
		if utf8.RuneCountInString(text()) > Most {
			k, big, whole = k0, big0, whole0
		}
	}
	try(func() { k = min(len(reasons), 1) })
	try(func() { k = min(len(reasons), 2) })
	try(func() { whole = true })
	try(func() { big = min(len(largest), 1) })
	try(func() { big = len(largest) })
	return title, text()
}

// ago is a duration for a person, to the minute.
func ago(d time.Duration) string {
	d = d.Round(time.Minute)
	if d < time.Hour {
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh%02d", int(d.Hours()), int(d.Minutes())%60)
}

// waited is a wait as the disk watch records it (dispatcher.disk.after),
// for a person.
func waited(s string) string {
	if d, err := time.ParseDuration(s); err == nil {
		return span(d)
	}
	return line(s, 20)
}

// gib is a size of a disk for a person.
func gib(n uint64) string {
	return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
}

// holdsWords say what the disk's hold does (ADR 0141),
// and when it ends.
func holdsWords(above string) string {
	return "New sessions are held: a task's start and a wake of a session whose volume left the node wait for disk, " +
		"and start in order once a node has " + above + " again; what runs goes on, and copies of finished sessions to the store are put ahead."
}

// count is a number of things, in millions past a million.
func count(n uint64) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1f million", float64(n)/1e6)
	}
	return fmt.Sprintf("%d", n)
}

// MaxText is the most a notice's text carries, in characters: the
// installation's notify-owner takes no more.
const MaxText = 900

// answerer names who an answer to a message goes to: its sender, a
// session by its agent, name and the start of its id.
func answerer(from, agent, name string) string {
	id, ok := strings.CutPrefix(from, "session/")
	if !ok || id == "" {
		if agent != "" {
			return "agent " + line(agent, 60)
		}
		return line(from, 80)
	}
	id = id[:min(len(id), 8)]
	switch {
	case agent != "" && name != "":
		return fmt.Sprintf("agent %s's session %s (%s)", line(agent, 60), line(name, 80), id)
	case agent != "":
		return fmt.Sprintf("agent %s's session %s", line(agent, 60), id)
	}
	return "session " + id
}

// askNotice is the notice of a task's ask for more (dispatcher task ask):
// what it asks, in the asker's words, cut short to fit, the owner's
// command that gives it, and how to say no: carman give|no by the
// message's id, or, where the owner has no carman, scripts/deploy.sh. The message keeps all of it,
// with where the task stands. The asker's words are made one line, so
// that they cannot start a line of their own in the shape of the
// owner's commands. When what is around the words passes MaxText alone,
// what is asked and then the task's title are cut, and the text last.
func (n *Notifier) askNotice(no Notice, id string, a message.Ask) Notice {
	sess := message.SessionAddress(a.Session)
	no.Title = fmt.Sprintf("Task %s asks for more: %s", a.Task, line(a.What, 100))
	// carman's: it reads the ask by its message's id, shows where the
	// task stands and asks before it gives what was asked.
	tail := fmt.Sprintf("\n\nTo give it: carman give %s\nTo say no, or what instead: carman no %s 'WHY'",
		id, id)
	if n.NoCarman {
		give := n.deploy("dispatch task extend " + a.Task + " " + a.Flags)
		if strings.Contains(a.Flags, "--budget") {
			give += "\n(A budget is its whole new budget.)"
		}
		tail = fmt.Sprintf("\n\nTo give it: %s\nTo say no, or what instead: %s\nAll of it, with where the task stands: %s",
			give, n.deploy("dispatch send "+sess+" 'WHY'"), n.deploy("dispatch message "+id))
	}
	var head string
	room := 0
	for _, most := range [][2]int{{80, 200}, {80, 60}, {40, 30}, {20, 20}} {
		head = fmt.Sprintf("Session %s of task %s (%s) asks for %s.\n\nIn its words: ", short(a.Session), a.Task, line(a.Title, most[0]), line(a.What, most[1]))
		if room = MaxText - len([]rune(head)) - len([]rune(tail)); room >= 40 {
			break
		}
	}
	words := ""
	if room > 0 {
		words = line(a.Words, room-1)
	}
	no.Text = head + words + tail
	if r := []rune(no.Text); len(r) > MaxText {
		no.Text = string(r[:MaxText-1]) + "…"
	}
	return no
}

// short is the start of a session's id, by which the owner's commands
// take it.
func short(id string) string { return id[:min(len(id), 8)] }

// line is a word somebody else wrote, as one line of modest length.
func line(s string, most int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > most {
		s = string(r[:most]) + "…"
	}
	return s
}

func zoneOr(z string) string {
	if z == "" {
		return "UTC"
	}
	return z
}

func attemptNumber(name string) int {
	i := strings.LastIndex(name, "#")
	n := 0
	if i >= 0 {
		fmt.Sscanf(name[i+1:], "%d", &n)
	}
	if n == 0 {
		n = 1
	}
	return n
}

func shortDigest(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		return d[:12]
	}
	return d
}

// lastWords is the end of an output on one line, at most most characters:
// what says why a check failed.
func lastWords(s string, most int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > most {
		s = "…" + string(r[len(r)-most:])
	}
	return s
}

// failedRows are a held candidate's rows that did not pass, in at most
// room characters: as many of the first four as have room for a line of
// their output's end, and how many more there are, whose output is in the
// verdict alone.
func failedRows(rows []harnessvet.Row, room int) string {
	const least, most = 80, 300 // of a row's output, in characters
	line := func(f harnessvet.Row, n int) string {
		words := lastWords(f.Tail, n)
		if words == "" {
			return fmt.Sprintf(" %s, %s, with no output.", f.Row, f.Result)
		}
		return fmt.Sprintf(" %s, %s; its output ends: %s", f.Row, f.Result, words)
	}
	for n := min(len(rows), 4); n >= 0; n-- {
		more := ""
		switch left := len(rows) - n; {
		case left > 0 && n == 0:
			more = fmt.Sprintf(" What the %d that did not pass said is in the verdict.", left)
		case left > 0:
			more = fmt.Sprintf(" And %d more did not pass, whose output is in the verdict.", left)
		}
		// The longest ends, the same for each row, that fit.
		for words := most; words >= least; words -= 10 {
			out := ""
			for _, f := range rows[:n] {
				out += line(f, words)
			}
			if out += more; utf8.RuneCountInString(out) <= room || n == 0 {
				return out
			}
		}
	}
	return ""
}
