// Package harnessvet keeps the harness's versions as the installation
// takes them (ADR new-harness-vetting): the version promoted, which the
// warm tag holds and pods start from; a candidate the warm job built
// when the channel (or the minimum) named another; the vetting of that
// candidate by an agent's task, which runs the check matrix's rows of the
// harness's own behaviour in trials on its image; and its promotion or
// hold, by that verdict or by the owner's hand. It also keeps how long
// pods have been behind the channel, and tells the owner once of a gap
// older than BehindAfter with no candidate in vetting.
//
// Everything is events in the dispatcher's log (harness.*), which only
// the dispatcher writes: a report of the warm job's pod, a verdict of a
// pod of the vetting task's own session, the owner's promote or hold.
// The state is those events read in order.
package harnessvet

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"carman/internal/dispatch"
)

// The events.
const (
	// TypeReport is a warm run's report: the channel's version, what the
	// warm tag holds, and the candidate it built or found.
	TypeReport = "harness.report"
	// TypeCandidate is a candidate taken for vetting, with its task.
	TypeCandidate = "harness.candidate"
	// TypeVetted is a vetting run's verdict, as its session gave it.
	TypeVetted = "harness.vetted"
	// TypePromoted is a version promoted: the warm tag is moved to it.
	TypePromoted = "harness.promoted"
	// TypeHeld is a candidate held (by its verdict, by the dispatcher for
	// a vetting with no verdict, or a version by the owner). Told to the
	// owner once where the owner did not hold it himself.
	TypeHeld = "harness.held"
	// TypeEnded is a candidate's vetting ended before its verdict: a newer
	// candidate, or the channel no longer names it.
	TypeEnded = "harness.ended"
	// TypeBehind is a gap older than BehindAfter with no candidate in
	// vetting: told to the owner once for each gap.
	TypeBehind = "harness.behind"

	// Prefix is reserved: only the dispatcher writes these.
	Prefix = "harness."
	Source = "harness"
)

// Types are the types of the records this package keeps.
var Types = []string{TypeReport, TypeCandidate, TypeVetted, TypePromoted, TypeHeld, TypeEnded, TypeBehind}

// The states of a candidate.
const (
	Vetting  = "vetting"
	Promoted = "promoted"
	Held     = "held"
	Ended    = "ended"
	// SetAside is a promoted candidate the owner replaced by promoting
	// another version: it is not taken again on the same agent image.
	SetAside = "set-aside"
)

// Stale is what a report is answered of its candidate where a run that
// read the channel later has reported already: it is not taken.
const Stale = "stale"

// makeTries is how often a candidate's vetting task is tried to be made
// (at its report, then by Tick each minute) before the candidate is held,
// and overdueGrace how long past its deadline a vetting may be before it
// is held.
const (
	makeTries    = 5
	overdueGrace = 15 * time.Minute
)

// By says who decided: the vetting run's verdict, the dispatcher (a
// vetting that ended with none), or the owner.
const (
	ByVetting    = "vetting"
	ByDispatcher = "dispatcher"
	ByOwner      = "owner"
)

// The errors a caller is given.
var (
	ErrInvalid   = errors.New("invalid")
	ErrForbidden = errors.New("not allowed")
	ErrOff       = errors.New("the harness's vetting is off in this installation")
)

// SmokeRow is the row harness-vet runs itself, with no trial: the
// candidate's harness says its version and answers one turn. For a trial
// of this path, not for an installation.
const SmokeRow = "smoke"

// DefaultRows are the rows of scripts/check-parity.sh's matrix that
// exercise the harness's own behaviour and have caught version breaks.
var DefaultRows = []string{
	"check-lead-tasks.sh CONTEXT",
	"check-lead-tasks.sh CONTEXT model",
	"check-cut.sh CONTEXT",
	"check-unheard.sh CONTEXT",
	"check-model-switch.sh CONTEXT",
	"check-session-model.sh CONTEXT",
	"check-skills.sh CONTEXT",
	"check-trial-messages.sh CONTEXT",
	"check-attended.sh CONTEXT",
	"check-attended.sh CONTEXT model",
	"check-attended-director.sh CONTEXT model",
	"check-session-life.sh CONTEXT",
}

// Config is the installation's (agent.harness.vetting).
type Config struct {
	// Agent is the lifecycle agent whose session runs a vetting task.
	Agent string `json:"agent"`
	// Tier is the vetting task's tier (check).
	Tier string `json:"tier"`
	// Budget is the vetting task's, in weighted tokens.
	Budget int64 `json:"budget"`
	// Deadline is how long a vetting task has.
	Deadline string `json:"deadline"`
	// Rows are what is run on a candidate.
	Rows []string `json:"rows"`
	// Parallel is how many rows run at once.
	Parallel int `json:"parallel"`
	// BehindAfter is how long pods may be behind the channel, with no
	// candidate in vetting, before the owner is told.
	BehindAfter string `json:"behindAfter"`
	// Repository is the platform's repository, which the vetting
	// session checks out at the deployed commit for the rows.
	Repository string `json:"repository"`
	// TrialModel is the installation's meter for trials (TRIAL_MODEL).
	TrialModel string `json:"trialModel"`
	// Registry is the registry's host as a session's pod reaches it,
	// where that is not the image's (agent.warm.pushRegistry), and
	// Insecure that it speaks plain HTTP: for the row smoke.
	Registry string `json:"registry"`
	Insecure bool   `json:"insecure"`
	// WarmClass is the warm job's class, which the dispatcher starts on a
	// promotion.
	WarmClass string `json:"warmClass"`
}

// ParseConfig reads DISPATCHER_HARNESS_VETTING.
func ParseConfig(raw string) (Config, error) {
	var c Config
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return c, fmt.Errorf("the harness's vetting (DISPATCHER_HARNESS_VETTING) is not JSON: %w", err)
	}
	if c.Agent == "" {
		return c, errors.New("the harness's vetting names no agent to run it (agent.harness.vetting.agent)")
	}
	if c.WarmClass == "" {
		return c, errors.New("the harness's vetting needs the warm job (agent.warm.enabled)")
	}
	if c.Tier == "" {
		c.Tier = "check"
	}
	if c.Budget <= 0 {
		c.Budget = 3_000_000
	}
	if len(c.Rows) == 0 {
		c.Rows = DefaultRows
	}
	if c.Parallel < 1 {
		c.Parallel = 2
	}
	if c.Deadline == "" {
		c.Deadline = "6h"
	}
	if c.BehindAfter == "" {
		c.BehindAfter = "168h"
	}
	for _, d := range []string{c.Deadline, c.BehindAfter} {
		if v, err := time.ParseDuration(d); err != nil || v <= 0 {
			return c, fmt.Errorf("the harness's vetting: %q is not a duration (6h)", d)
		}
	}
	for _, r := range c.Rows {
		if !rowShape.MatchString(r) {
			return c, fmt.Errorf("the harness's vetting: row %q is neither %s nor a check of the matrix (check-NAME.sh CONTEXT [WORD])", r, SmokeRow)
		}
	}
	return c, nil
}

var rowShape = regexp.MustCompile(`^(smoke|check-[a-z0-9-]+\.sh CONTEXT( [a-z0-9-]+)?)$`)

func (c Config) deadline() time.Duration    { d, _ := time.ParseDuration(c.Deadline); return d }
func (c Config) behindAfter() time.Duration { d, _ := time.ParseDuration(c.BehindAfter); return d }

// Build is a harness built into an agent image: its version, the image
// by digest as the nodes pull it, and the agent image's digest under it.
type Build struct {
	Version string `json:"version,omitempty"`
	Image   string `json:"image,omitempty"`
	Base    string `json:"base,omitempty"`
}

// Key names a candidate: its version on its agent image. A new agent
// image makes a new candidate of the same version.
func (b Build) Key() string { return b.Version + "@" + b.Base }

// Report is a warm run's (harness.report).
type Report struct {
	Channel string `json:"channel"`
	// ChannelVersion is what the channel said; empty where it was not
	// read (a channel named as a version is its own).
	ChannelVersion string `json:"channel_version,omitempty"`
	Minimum        string `json:"minimum,omitempty"`
	// Target is what the warm job would build: the channel's, or the
	// minimum where the channel is behind it.
	Target string `json:"target,omitempty"`
	// Base is the agent image's digest.
	Base string `json:"base,omitempty"`
	// Warm is what the warm tag holds after the run: what pods start
	// from (the agent image's own copy where the tag holds no build).
	Warm Build `json:"warm"`
	// Candidate is the candidate it built or found on the candidate tag.
	Candidate *Build `json:"candidate,omitempty"`
	// Line is the run's last line.
	Line string `json:"line,omitempty"`
	// At is when the run read the channel, as the run says it; the
	// report's arrival where it says none (or one that is yet to come).
	At time.Time `json:"at"`
}

// withdraws says whether the report no longer names a version in vetting:
// the warm job would build another (the version promoted, or one it could
// not build). One that did not read the channel, or that failed to build
// the same version again, withdraws nothing.
func (r *Report) withdraws(version string) bool {
	return r != nil && versionShape.MatchString(r.Target) && r.Target != version &&
		(r.Candidate == nil || r.Candidate.Version != version)
}

// Candidate is a candidate taken for vetting (harness.candidate).
type Candidate struct {
	Build
	Key     string    `json:"key"`
	Channel string    `json:"channel,omitempty"`
	Minimum string    `json:"minimum,omitempty"`
	Task    string    `json:"task"`
	Rows    []string  `json:"rows"`
	Commit  string    `json:"commit,omitempty"`
	At      time.Time `json:"at"`
	// Event is its harness.candidate's ID, which names its verdict and
	// its end.
	Event string `json:"event"`
}

// Row is one row's outcome: pass, fail, inconclusive, skipped, part,
// not yet; and the end of its output where it did not pass.
type Row struct {
	Row    string `json:"row"`
	Result string `json:"result"`
	Tail   string `json:"tail,omitempty"`
}

// Verdict is what harness-vet gives (harness.vetted, with who gave it).
type Verdict struct {
	Candidate string    `json:"candidate"` // the candidate's key
	Rows      []Row     `json:"rows"`
	Pass      bool      `json:"pass"`
	Session   string    `json:"session,omitempty"`
	Task      string    `json:"task,omitempty"`
	Event     string    `json:"event,omitempty"` // the candidate's event
	Current   bool      `json:"current"`
	At        time.Time `json:"at"`
}

// Decision is a promotion or a hold (harness.promoted, harness.held).
type Decision struct {
	Build
	// Key is the candidate's, where one is decided; a hold by the owner
	// has none and holds the version on every agent image.
	Key   string `json:"key,omitempty"`
	Event string `json:"event,omitempty"` // the candidate's event
	By    string `json:"by"`
	Why   string `json:"why"`
	// Failed are the rows that did not pass, with their output's end.
	Failed []Row     `json:"failed,omitempty"`
	Task   string    `json:"task,omitempty"`
	At     time.Time `json:"at"`
}

// End is a candidate's vetting ended before its verdict (harness.ended).
type End struct {
	Key   string    `json:"key"`
	Event string    `json:"event"`
	Task  string    `json:"task"`
	Why   string    `json:"why"`
	At    time.Time `json:"at"`
}

// Aside is a version the owner replaced by promoting another by hand: it
// is not taken for vetting again on the agent images it was on, until the
// owner promotes it.
type Aside struct {
	Version string   `json:"version"`
	Bases   []string `json:"bases,omitempty"`
	// For is the version promoted over it.
	For string    `json:"for"`
	Why string    `json:"why"`
	At  time.Time `json:"at"`
}

// Behind is a gap told (harness.behind).
type Behind struct {
	Promoted string    `json:"promoted"`
	Channel  string    `json:"channel"`
	Version  string    `json:"version"` // the channel's
	Since    time.Time `json:"since"`
	After    string    `json:"after"`
	// Held is the version held, by its vetting or the owner; Aside the
	// channel's version where the owner set it aside; Unmoved the version
	// promoted where the warm tag does not hold it yet. At most one is said.
	Held    string    `json:"held,omitempty"`
	Aside   string    `json:"aside,omitempty"`
	Unmoved string    `json:"unmoved,omitempty"`
	At      time.Time `json:"at"`
}

// CandidateState is a candidate and where it is.
type CandidateState struct {
	Candidate
	State    string    `json:"state"`
	Decision *Decision `json:"decision,omitempty"`
	Verdict  *Verdict  `json:"verdict,omitempty"`
	Ended    *End      `json:"ended,omitempty"`
}

// State is the log's harness.* read in order.
type State struct {
	// Promoted is the latest promotion; nil where none is recorded, and
	// what the warm tag held at the first report is taken (Adopted).
	Promoted *Decision `json:"promoted,omitempty"`
	Adopted  string    `json:"adopted,omitempty"`
	// Report is the latest warm run's.
	Report *Report `json:"report,omitempty"`
	// Candidate is the latest candidate taken.
	Candidate *CandidateState `json:"candidate,omitempty"`
	// Holds in force: by the owner on a version (no key), or of a
	// candidate (its key). A promotion of a version lifts its holds.
	Holds []Decision `json:"holds,omitempty"`
	// Asides are the versions the owner replaced by hand. A promotion of
	// one lifts it.
	Asides []Aside `json:"set_aside,omitempty"`
	// BehindSince is since when every report has had the channel ahead
	// of what pods start from; zero where the latest has not.
	BehindSince time.Time `json:"behind_since,omitzero"`
	// Told is the latest gap told.
	Told *Behind `json:"told,omitempty"`
	// Candidates counts the candidates taken of each key, for their IDs.
	Candidates map[string]int `json:"-"`
	seq        int64
}

// PromotedVersion is the version pods are to start from.
func (s State) PromotedVersion() string {
	if s.Promoted != nil {
		return s.Promoted.Version
	}
	return s.Adopted
}

// Vetting is the candidate in vetting, if one is.
func (s State) Vetting() *CandidateState {
	if s.Candidate != nil && s.Candidate.State == Vetting {
		return s.Candidate
	}
	return nil
}

// HeldFor is the hold in force on a build, if one is.
func (s State) HeldFor(b Build) *Decision {
	for i := len(s.Holds) - 1; i >= 0; i-- {
		h := s.Holds[i]
		if h.Version == b.Version && (h.Key == "" || h.Key == b.Key()) {
			return &s.Holds[i]
		}
	}
	return nil
}

// AsideFor is what set a build aside, if anything did.
func (s State) AsideFor(b Build) *Aside {
	for i := range s.Asides {
		if a := &s.Asides[i]; a.Version == b.Version && slices.Contains(a.Bases, b.Base) {
			return a
		}
	}
	return nil
}

// actable says whether a verdict may still decide the latest candidate:
// it is in vetting, or the dispatcher held it for want of a verdict and
// nothing has been said of it since (the owner's word, a channel that no
// longer names it).
func (s State) actable() bool {
	c := s.Candidate
	if c == nil || s.Report.withdraws(c.Version) {
		return false
	}
	if c.State == Vetting {
		return true
	}
	if c.State != Held || c.Decision == nil || c.Decision.By != ByDispatcher {
		return false
	}
	if s.Promoted != nil && s.Promoted.At.After(c.Decision.At) {
		return false
	}
	return !slices.ContainsFunc(s.Holds, func(h Decision) bool { return h.Key == "" && h.Version == c.Version })
}

// apply reads one record into the state.
func (s *State) apply(r dispatch.Record) {
	s.seq = r.Seq
	switch r.Type {
	case TypeReport:
		var rep Report
		if json.Unmarshal(r.Data, &rep) != nil {
			return
		}
		if s.staleReport(rep) {
			// A run that read the channel before the latest one did, and
			// reported after it: recorded, and nothing is read from it.
			return
		}
		if s.Promoted == nil && s.Adopted == "" {
			s.Adopted = rep.Warm.Version
		}
		if Below(rep.Warm.Version, rep.ChannelVersion) {
			if s.BehindSince.IsZero() {
				s.BehindSince = rep.At
			}
		} else if rep.ChannelVersion != "" {
			s.BehindSince = time.Time{}
		}
		s.Report = &rep
	case TypeCandidate:
		var c Candidate
		if json.Unmarshal(r.Data, &c) != nil {
			return
		}
		if s.Candidates == nil {
			s.Candidates = map[string]int{}
		}
		s.Candidates[c.Key]++
		s.Candidate = &CandidateState{Candidate: c, State: Vetting}
	case TypeVetted:
		var v Verdict
		if json.Unmarshal(r.Data, &v) != nil {
			return
		}
		if c := s.Candidate; c != nil && c.Event == v.Event {
			c.Verdict = &v
		}
	case TypePromoted:
		var d Decision
		if json.Unmarshal(r.Data, &d) != nil {
			return
		}
		was, base := s.PromotedVersion(), ""
		if s.Promoted != nil {
			base = s.Promoted.Base
		}
		s.Promoted = &d
		s.Asides = slices.DeleteFunc(s.Asides, func(a Aside) bool { return a.Version == d.Version })
		s.Holds = slices.DeleteFunc(s.Holds, func(h Decision) bool { return h.Version == d.Version })
		if c := s.Candidate; c != nil && (c.Event == d.Event && d.Event != "" || c.State == Vetting && c.Version == d.Version) {
			c.State, c.Decision = Promoted, &d
		}
		if d.By != ByOwner || was == "" || was == d.Version {
			return
		}
		// The owner's word over the version promoted sets that one aside,
		// on the agent images it was on: his promotion is not undone by
		// vetting the same build once more.
		a := Aside{Version: was, For: d.Version, Why: d.Why, At: d.At}
		add := func(b string) {
			if b != "" && !slices.Contains(a.Bases, b) {
				a.Bases = append(a.Bases, b)
			}
		}
		add(base)
		if s.Report != nil {
			add(s.Report.Base)
		}
		if c := s.Candidate; c != nil && c.Version == was && c.State == Promoted {
			add(c.Base)
			c.State, c.Decision = SetAside, &d
		}
		s.Asides = append(s.Asides, a)
	case TypeHeld:
		var d Decision
		if json.Unmarshal(r.Data, &d) != nil {
			return
		}
		s.Holds = append(s.Holds, d)
		if c := s.Candidate; c != nil && (c.Event == d.Event && d.Event != "" || d.Key == "" && c.State == Vetting && c.Version == d.Version) {
			c.State, c.Decision = Held, &d
		}
	case TypeEnded:
		var e End
		if json.Unmarshal(r.Data, &e) != nil {
			return
		}
		if c := s.Candidate; c != nil && c.Event == e.Event && c.State == Vetting {
			c.State, c.Ended = Ended, &e
		}
	case TypeBehind:
		var b Behind
		if json.Unmarshal(r.Data, &b) == nil {
			s.Told = &b
		}
	}
}

// staleReport says whether a report's run read the channel before the
// latest report's did.
func (s *State) staleReport(rep Report) bool { return s.Report != nil && rep.At.Before(s.Report.At) }

// Log is what the vetting needs of the dispatcher's log.
type Log interface {
	Emit(ctx context.Context, e dispatch.Event) error
	EventsOfTypes(ctx context.Context, after int64, types []string, limit int) ([]dispatch.Record, error)
}

// Tasks is what the vetting needs of the lifecycle's tasks.
type Tasks interface {
	// Make makes the vetting task once (by its ID), on the owner's
	// behalf, and starts its session.
	Make(ctx context.Context, t Task) error
	// State is a task's state, with its result's first line where it has
	// finished or what it waits on where it has not.
	State(ctx context.Context, id string) (state, first string, ok bool, err error)
	// End cancels a task that has not finished, saying why.
	End(ctx context.Context, id, why string) error
	// TaskOf is the task of a session.
	TaskOf(ctx context.Context, session string) (string, bool, error)
}

// Task is a vetting task to make.
type Task struct {
	ID, Title, Brief, Done, Agent, Tier string
	Budget                              int64
	Deadline                            time.Time
}

// Service keeps the vetting.
type Service struct {
	Log    Log
	Tasks  Tasks
	Config Config
	// StartWarm starts a run of the warm job (the dispatcher's task of
	// its class, ID given), so that a promotion reaches the tag at once.
	StartWarm func(ctx context.Context, id string) error
	// Commit is the platform's deployed commit, for the brief; "" where
	// none is recorded.
	Commit func(ctx context.Context) string
	Logger *slog.Logger
	// Now is the clock; nil is time.Now.
	Now func() time.Time

	mu    sync.Mutex
	state State
	// tries counts, by candidate, the failures to make its vetting task.
	tries map[string]int
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) log() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

// read brings the state up to the log; s.mu is held.
func (s *Service) read(ctx context.Context) error {
	for {
		rs, err := s.Log.EventsOfTypes(ctx, s.state.seq, Types, 500)
		if err != nil {
			return err
		}
		for _, r := range rs {
			s.state.apply(r)
		}
		if len(rs) < 500 {
			return nil
		}
	}
}

// emit writes a record and reads it into the state; s.mu is held.
func (s *Service) emit(ctx context.Context, id, typ, subject string, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if err := s.Log.Emit(ctx, dispatch.Event{ID: id, Type: typ, Source: Source, Subject: subject, Time: s.now(), Data: b}); err != nil {
		return err
	}
	return s.read(ctx)
}

// State is the state as the log has it now.
func (s *Service) State(ctx context.Context) (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.read(ctx); err != nil {
		return State{}, err
	}
	return s.copyState(), nil
}

func (s *Service) copyState() State {
	st := s.state
	st.Holds = slices.Clone(st.Holds)
	st.Asides = slices.Clone(st.Asides)
	if st.Candidate != nil {
		c := *st.Candidate
		st.Candidate = &c
	}
	return st
}

// Answer is what the warm job is told after its report.
type Answer struct {
	// Promoted is the version the warm tag is to hold, and the build of
	// it where one is at hand; empty where none is recorded (the warm job
	// keeps what the tag holds).
	Promoted Build `json:"promoted"`
	// Candidate is the state of the candidate it reported, if it did.
	Candidate string `json:"candidate,omitempty"`
	Why       string `json:"why,omitempty"`
}

// Promotion is what the warm job asks before it builds: the version
// promoted, with its build where the promotion names one.
func (s *Service) Promotion(ctx context.Context) (Build, error) {
	st, err := s.State(ctx)
	if err != nil {
		return Build{}, err
	}
	if st.Promoted != nil {
		return st.Promoted.Build, nil
	}
	return Build{Version: st.Adopted}, nil
}

var versionShape = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
var digestShape = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
var imageShape = regexp.MustCompile(`^[A-Za-z0-9.:/_-]+@sha256:[0-9a-f]{64}$`)

// Reported takes a warm run's report: recorded, and a candidate in it
// that is new (not promoted, held, set aside or in vetting) is taken for
// vetting. One that no longer names the version in vetting ends that
// vetting. A run that read the channel before the latest one that
// reported (one that took long) is recorded and changes nothing.
func (s *Service) Reported(ctx context.Context, rep Report) (Answer, error) {
	if rep.Warm.Version != "" && !versionShape.MatchString(rep.Warm.Version) || rep.ChannelVersion != "" && !versionShape.MatchString(rep.ChannelVersion) {
		return Answer{}, fmt.Errorf("%w: a report's versions are versions (2.1.356)", ErrInvalid)
	}
	if c := rep.Candidate; c != nil {
		if !versionShape.MatchString(c.Version) || !imageShape.MatchString(c.Image) || !digestShape.MatchString(c.Base) {
			return Answer{}, fmt.Errorf("%w: a candidate is a version, an image by digest and its agent image's digest", ErrInvalid)
		}
	}
	now := s.now()
	if rep.At = rep.At.UTC(); rep.At.IsZero() || rep.At.After(now) {
		rep.At = now
	}
	rep.Line = tail(rep.Line, 600)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.read(ctx); err != nil {
		return Answer{}, err
	}
	stale := s.state.staleReport(rep)
	if err := s.emit(ctx, TypeReport+"/"+now.Format(time.RFC3339Nano)+"/"+nonce(), TypeReport, rep.Target, rep); err != nil {
		return Answer{}, err
	}
	a := Answer{}
	switch c := rep.Candidate; {
	case stale && c != nil:
		a.Candidate, a.Why = Stale, "a run that read the channel later has reported already"
	case stale:
	default:
		if c != nil {
			a.Candidate, a.Why = s.take(ctx, rep, *c)
		}
		if err := s.withdrawn(ctx); err != nil {
			// Tick ends it.
			s.log().Error("a withdrawn candidate's vetting was not ended", "error", err)
		}
	}
	if s.state.Promoted != nil {
		a.Promoted = s.state.Promoted.Build
	} else {
		a.Promoted = Build{Version: s.state.Adopted}
	}
	return a, nil
}

// take decides of a reported candidate; s.mu is held.
func (s *Service) take(ctx context.Context, rep Report, b Build) (string, string) {
	st := &s.state
	if b.Version == st.PromotedVersion() {
		return Promoted, "it is the version promoted"
	}
	if h := st.HeldFor(b); h != nil {
		return Held, "held by " + h.By + ": " + h.Why
	}
	if a := st.AsideFor(b); a != nil {
		return SetAside, "set aside by the owner, who promoted " + a.For + " over it: " + a.Why
	}
	if c := st.Candidate; c != nil && c.Key == b.Key() && (c.State == Vetting || c.State == Promoted) {
		return c.State, "taken already, as task " + c.Task
	}
	// A newer candidate ends the older one's vetting.
	if c := st.Vetting(); c != nil {
		why := fmt.Sprintf("a newer candidate, %s on agent image %s, was built", b.Version, short(b.Base))
		if err := s.endVetting(ctx, c, why); err != nil {
			s.log().Error("a candidate's vetting was not ended for a newer one", "candidate", c.Key, "error", err)
		}
	}
	n := st.Candidates[b.Key()] + 1
	c := Candidate{Build: b, Key: b.Key(), Channel: rep.Channel, Minimum: rep.Minimum, Rows: s.Config.Rows, At: s.now()}
	c.Event = fmt.Sprintf("%s/%s/%d", TypeCandidate, b.Key(), n)
	c.Task = TaskID(b, n)
	if s.Commit != nil {
		c.Commit = s.Commit(ctx)
	}
	if err := s.emit(ctx, c.Event, TypeCandidate, c.Key, c); err != nil {
		s.log().Error("a candidate was not recorded", "candidate", c.Key, "error", err)
		return "", "not recorded: " + err.Error()
	}
	if err := s.Tasks.Make(ctx, s.task(c)); err != nil {
		s.failedToMake(c, err)
		return Vetting, "taken for vetting; its task " + c.Task + " could not be made yet, and is tried again: " + err.Error()
	}
	return Vetting, "taken for vetting, as task " + c.Task
}

// failedToMake counts a failure to make a candidate's vetting task.
func (s *Service) failedToMake(c Candidate, err error) int {
	if s.tries == nil {
		s.tries = map[string]int{}
	}
	s.tries[c.Event]++
	s.log().Error("a candidate's vetting task was not made", "candidate", c.Key, "task", c.Task, "try", s.tries[c.Event], "of", makeTries, "error", err)
	return s.tries[c.Event]
}

// withdrawn ends the vetting of a candidate the latest report no longer
// names, so that its pass does not promote a release the channel took
// back; s.mu is held.
func (s *Service) withdrawn(ctx context.Context) error {
	c, rep := s.state.Vetting(), s.state.Report
	if c == nil || !rep.withdraws(c.Version) {
		return nil
	}
	what := "another version"
	if rep.Target == s.state.PromotedVersion() {
		what = "the version promoted"
	}
	return s.endVetting(ctx, c, fmt.Sprintf("the %s channel no longer names it: the warm job is to build %s, %s", rep.Channel, rep.Target, what))
}

// Candidate gives the decision's view of a candidate.
func (c Candidate) Candidate() Decision {
	return Decision{Build: c.Build, Key: c.Key, Event: c.Event, Task: c.Task}
}

// TaskID is the vetting task's ID for the nth candidate of a build.
func TaskID(b Build, n int) string {
	return "th-" + strings.Trim(notInID.ReplaceAllString(b.Version, "-"), "-") + "-" + short(b.Base) + "-" + strconv.Itoa(n)
}

var notInID = regexp.MustCompile(`[^a-z0-9]+`)

func short(digest string) string {
	d := strings.TrimPrefix(digest, "sha256:")
	if len(d) > 12 {
		d = d[:12]
	}
	return d
}

// task is a candidate's vetting task.
func (s *Service) task(c Candidate) Task {
	cfg := s.Config
	rows := strings.Join(c.Rows, ";")
	checkRows := slices.ContainsFunc(c.Rows, func(r string) bool { return r != SmokeRow })
	cmd := fmt.Sprintf("harness-vet --candidate %s --image %s --parallel %d --rows '%s'", c.Key, c.Image, cfg.Parallel, rows)
	var b strings.Builder
	fmt.Fprintf(&b, "Vet the harness candidate %s (%s) before pods get it (ADR new-harness-vetting). The warm job built it on the installation's agent image as %s; pods keep starting from the promoted version, %s, until it passes.\n\n",
		c.Version, c.Key, c.Image, or(s.state.PromotedVersion(), "the image's own"))
	step := 1
	if checkRows {
		at := or(c.Commit, "its default branch (no deploy is recorded)")
		fmt.Fprintf(&b, "%d. Check out the platform's repository, %s, at %s, in /session/work/platform (a checkout there already, brought to that commit, will do).\n", step, or(cfg.Repository, "the one this installation is built from"), at)
		step++
		cmd += " --checkout /session/work/platform"
		if cfg.TrialModel != "" {
			cmd += " --trial-model " + cfg.TrialModel
		}
	}
	if slices.Contains(c.Rows, SmokeRow) && cfg.Registry != "" {
		cmd += " --registry " + cfg.Registry
		if cfg.Insecure {
			cmd += " --insecure"
		}
	}
	fmt.Fprintf(&b, "%d. Run, registered so that its end wakes you:\n\n    dispatcher run --detach --timeout %s -- %s\n\n", step, cfg.Deadline, cmd)
	fmt.Fprintf(&b, "   It runs each row (%s) in a trial of its own on the candidate image, %d at once, and gives the dispatcher the verdict itself; its last line says what it gave.\n", strings.Join(c.Rows, ", "), cfg.Parallel)
	step++
	fmt.Fprintf(&b, "%d. When it has exited, finish this task: done, with its last line as the result's first, or failed with why where it gave no verdict.\n\n", step)
	b.WriteString("Run no row yourself, change nothing of what is run, and give no verdict any other way: the verdict is harness-vet's. A task that ends with none holds the candidate, and the owner is told.")
	return Task{ID: c.Task, Title: "Vet the harness candidate " + c.Version, Brief: b.String(),
		Done:  "harness-vet has given the dispatcher its verdict on " + c.Key + " (dispatcher harness show says it passed or is held), and the task is finished with its last line.",
		Agent: cfg.Agent, Tier: cfg.Tier, Budget: cfg.Budget, Deadline: c.At.Add(cfg.deadline())}
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Given is a verdict as harness-vet sends it.
type Given struct {
	Candidate string `json:"candidate"`
	Rows      []Row  `json:"rows"`
}

// Vetted takes a verdict from a pod of a session: only the session of the
// candidate's own vetting task gives one, once, with every row asked. A
// verdict on the candidate in vetting promotes it where every row passed
// and holds it otherwise. A session that finished its task before its
// verdict landed is ordinary: a pass then still promotes, though the
// dispatcher held the candidate for want of it. One on a candidate no
// longer current, or from a task cancelled or failed, is recorded and not
// acted on. One given again where the first was recorded and not decided
// on (the dispatcher stopped between the two) decides from the first.
func (s *Service) Vetted(ctx context.Context, session string, g Given) (Verdict, error) {
	if session == "" {
		return Verdict{}, fmt.Errorf("%w: a verdict is given by a pod of the vetting task's own session", ErrForbidden)
	}
	task, ok, err := s.Tasks.TaskOf(ctx, session)
	if err != nil {
		return Verdict{}, err
	}
	if !ok {
		return Verdict{}, fmt.Errorf("%w: session %s is no task's", ErrForbidden, session)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.read(ctx); err != nil {
		return Verdict{}, err
	}
	c := s.state.Candidate
	current := c != nil && c.Task == task && c.Key == g.Candidate
	var cand Candidate
	if current {
		cand = c.Candidate
	} else {
		// A verdict on a candidate no longer current: its own task's.
		found, err := s.candidateOfTask(ctx, task)
		if err != nil {
			return Verdict{}, err
		}
		if found == nil || found.Key != g.Candidate {
			return Verdict{}, fmt.Errorf("%w: session %s is not of the vetting task of candidate %s", ErrForbidden, session, g.Candidate)
		}
		cand = *found
	}
	rows, pass, err := judge(cand.Rows, g.Rows)
	if err != nil {
		return Verdict{}, err
	}
	state, _, ok, err := s.Tasks.State(ctx, task)
	if err != nil {
		return Verdict{}, err
	}
	live := ok && state != "cancelled" && state != "failed"
	v := Verdict{Candidate: cand.Key, Rows: rows, Pass: pass, Session: session, Task: task, Event: cand.Event,
		Current: current && live && s.state.actable() && (pass || c.State == Vetting), At: s.now()}
	id := TypeVetted + "/" + cand.Event
	had, err := s.has(ctx, TypeVetted, id)
	if err != nil {
		return Verdict{}, err
	}
	if had {
		if current && s.undecided() {
			v = *c.Verdict
			return v, s.decide(ctx, cand, v)
		}
		return Verdict{}, fmt.Errorf("%w: candidate %s has its verdict already", ErrInvalid, cand.Key)
	}
	if err := s.emit(ctx, id, TypeVetted, cand.Key, v); err != nil {
		return Verdict{}, err
	}
	if !v.Current {
		return v, nil
	}
	return v, s.decide(ctx, cand, v)
}

// undecided says whether the latest candidate has a verdict to act on
// with no promotion or hold from it.
func (s *Service) undecided() bool {
	c := s.state.Candidate
	return c != nil && c.Verdict != nil && c.Verdict.Current && s.state.actable()
}

// decide promotes or holds a candidate by its verdict; s.mu is held. The
// records' IDs are the candidate's, so that deciding again records nothing
// twice.
func (s *Service) decide(ctx context.Context, cand Candidate, v Verdict) error {
	if v.Pass {
		d := cand.Candidate()
		d.By, d.Why, d.At = ByVetting, fmt.Sprintf("every row passed: %s", strings.Join(cand.Rows, ", ")), s.now()
		if s.state.Candidate.State == Held {
			d.Why += " (its verdict came after its task had ended, and it had been held for want of one)"
		}
		if err := s.emit(ctx, TypePromoted+"/"+cand.Event, TypePromoted, cand.Key, d); err != nil {
			return err
		}
		s.startWarm(ctx, cand.Event)
		return nil
	}
	var failed []Row
	var names []string
	for _, r := range v.Rows {
		if r.Result != "pass" {
			failed = append(failed, r)
			names = append(names, r.Row+" ("+r.Result+")")
		}
	}
	return s.hold(ctx, cand.Candidate(), ByVetting, "not every row passed: "+strings.Join(names, ", "), failed)
}

// judge holds a verdict's rows to the rows asked: each once, a result
// for each, nothing else. Pass is every one passed.
func judge(asked []string, given []Row) ([]Row, bool, error) {
	byRow := map[string]Row{}
	for _, r := range given {
		if !slices.Contains(asked, r.Row) {
			return nil, false, fmt.Errorf("%w: row %q was not asked", ErrInvalid, r.Row)
		}
		if _, ok := byRow[r.Row]; ok {
			return nil, false, fmt.Errorf("%w: row %q is given twice", ErrInvalid, r.Row)
		}
		if r.Result == "" {
			return nil, false, fmt.Errorf("%w: row %q has no result", ErrInvalid, r.Row)
		}
		r.Tail = tail(r.Tail, 2000)
		byRow[r.Row] = r
	}
	out := make([]Row, 0, len(asked))
	pass := true
	for _, a := range asked {
		r, ok := byRow[a]
		if !ok {
			return nil, false, fmt.Errorf("%w: row %q has no result: a verdict names every row asked", ErrInvalid, a)
		}
		pass = pass && r.Result == "pass"
		out = append(out, r)
	}
	return out, pass, nil
}

// candidateOfTask finds the candidate whose vetting task this is; s.mu
// is held.
func (s *Service) candidateOfTask(ctx context.Context, task string) (*Candidate, error) {
	var found *Candidate
	err := s.scan(ctx, []string{TypeCandidate}, func(r dispatch.Record) {
		var c Candidate
		if json.Unmarshal(r.Data, &c) == nil && c.Task == task {
			found = &c
		}
	})
	return found, err
}

func (s *Service) has(ctx context.Context, typ, id string) (bool, error) {
	had := false
	err := s.scan(ctx, []string{typ}, func(r dispatch.Record) { had = had || r.ID == id })
	return had, err
}

func (s *Service) scan(ctx context.Context, types []string, each func(dispatch.Record)) error {
	var after int64
	for {
		rs, err := s.Log.EventsOfTypes(ctx, after, types, 500)
		if err != nil {
			return err
		}
		for _, r := range rs {
			each(r)
			after = r.Seq
		}
		if len(rs) < 500 {
			return nil
		}
	}
}

// hold records a hold; s.mu is held.
func (s *Service) hold(ctx context.Context, d Decision, by, why string, failed []Row) error {
	d.By, d.Why, d.Failed, d.At = by, clip(why, 600), failed, s.now()
	id := TypeHeld + "/" + d.Event
	if d.Event == "" {
		id = TypeHeld + "/" + d.Version + "/" + d.At.Format(time.RFC3339Nano) + "/" + nonce()
	}
	return s.emit(ctx, id, TypeHeld, or(d.Key, d.Version), d)
}

// endVetting ends a candidate's vetting before its verdict; s.mu is held.
func (s *Service) endVetting(ctx context.Context, c *CandidateState, why string) error {
	if err := s.Tasks.End(ctx, c.Task, "the candidate's vetting ended: "+why); err != nil {
		s.log().Warn("a vetting task was not ended", "task", c.Task, "error", err)
	}
	return s.emit(ctx, TypeEnded+"/"+c.Event, TypeEnded, c.Key, End{Key: c.Key, Event: c.Event, Task: c.Task, Why: clip(why, 300), At: s.now()})
}

func (s *Service) startWarm(ctx context.Context, event string) {
	if s.StartWarm == nil {
		return
	}
	id := "agent-warm-promote-" + strings.Trim(notInID.ReplaceAllString(strings.ToLower(event), "-"), "-")
	if len(id) > 120 {
		id = id[:120]
	}
	if err := s.StartWarm(ctx, id); err != nil {
		// The warm job's next run on its schedule takes the promotion.
		s.log().Error("the warm job was not started for a promotion; its next run takes it", "error", err)
	}
}

// Promote is the owner's: the version promoted by his word. A candidate
// of it in vetting is ended; the warm job moves the tag to the
// candidate's build where one is at hand, and builds it otherwise.
func (s *Service) Promote(ctx context.Context, version, why string) (Decision, error) {
	if !versionShape.MatchString(version) {
		return Decision{}, fmt.Errorf("%w: %q is not a version of the harness (2.1.356)", ErrInvalid, version)
	}
	if strings.TrimSpace(why) == "" {
		return Decision{}, fmt.Errorf("%w: say why", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.read(ctx); err != nil {
		return Decision{}, err
	}
	if version == s.state.PromotedVersion() {
		return Decision{}, fmt.Errorf("%w: %s is promoted already", ErrInvalid, version)
	}
	d := Decision{Build: Build{Version: version}, By: ByOwner, Why: clip(why, 600), At: s.now()}
	if c := s.state.Candidate; c != nil && c.Version == version {
		d.Build, d.Key, d.Event, d.Task = c.Build, c.Key, c.Event, c.Task
		if c.State == Vetting {
			if err := s.Tasks.End(ctx, c.Task, "the owner promoted "+version+" by hand"); err != nil {
				s.log().Warn("a vetting task was not ended", "task", c.Task, "error", err)
			}
		}
	}
	id := TypePromoted + "/" + version + "/" + d.At.Format(time.RFC3339Nano) + "/" + nonce()
	if err := s.emit(ctx, id, TypePromoted, version, d); err != nil {
		return Decision{}, err
	}
	s.startWarm(ctx, id)
	return d, nil
}

// Hold is the owner's: the version held on every agent image, its
// vetting ended. The promoted version is not held: promote the one to go
// back to.
func (s *Service) Hold(ctx context.Context, version, why string) (Decision, error) {
	if !versionShape.MatchString(version) {
		return Decision{}, fmt.Errorf("%w: %q is not a version of the harness (2.1.356)", ErrInvalid, version)
	}
	if strings.TrimSpace(why) == "" {
		return Decision{}, fmt.Errorf("%w: say why", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.read(ctx); err != nil {
		return Decision{}, err
	}
	if version == s.state.PromotedVersion() {
		return Decision{}, fmt.Errorf("%w: %s is the version promoted, which pods start from; promote the one to go back to (dispatcher harness promote VERSION 'WHY')", ErrInvalid, version)
	}
	if c := s.state.Vetting(); c != nil && c.Version == version {
		if err := s.Tasks.End(ctx, c.Task, "the owner held "+version+" by hand"); err != nil {
			s.log().Warn("a vetting task was not ended", "task", c.Task, "error", err)
		}
	}
	d := Decision{Build: Build{Version: version}}
	if err := s.hold(ctx, d, ByOwner, why, nil); err != nil {
		return Decision{}, err
	}
	return s.state.Holds[len(s.state.Holds)-1], nil
}

// Tick keeps the candidate in vetting (keep), and tells the owner of a
// gap older than BehindAfter with no candidate in vetting, once for each
// gap.
func (s *Service) Tick(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.read(ctx); err != nil {
		return err
	}
	if err := s.keep(ctx); err != nil {
		return err
	}
	st := s.state
	if st.BehindSince.IsZero() || st.Vetting() != nil || st.Report == nil {
		return nil
	}
	if st.Told != nil && st.Told.Since.Equal(st.BehindSince) {
		return nil
	}
	after := s.Config.behindAfter()
	if s.now().Sub(st.BehindSince) < after {
		return nil
	}
	return s.emit(ctx, fmt.Sprintf("%s/%d", TypeBehind, st.BehindSince.Unix()), TypeBehind, st.Report.ChannelVersion, st.behind(after, s.now()))
}

// behind is the gap to tell, with what stands in the way where that is
// known: a hold, the owner's having set the version aside, or a promotion
// the warm job has not carried out.
func (s State) behind(after time.Duration, now time.Time) Behind {
	r := s.Report
	b := Behind{Promoted: r.Warm.Version, Channel: r.Channel, Version: r.ChannelVersion, Since: s.BehindSince, After: after.String(), At: now}
	names := []Build{{Version: r.ChannelVersion, Base: r.Base}}
	if r.Target != "" && r.Target != r.ChannelVersion {
		names = append(names, Build{Version: r.Target, Base: r.Base})
	}
	for _, n := range names {
		switch {
		case s.HeldFor(n) != nil:
			b.Held = n.Version
			return b
		case s.AsideFor(n) != nil:
			b.Aside = n.Version
			return b
		case n.Version == s.PromotedVersion():
			b.Unmoved = n.Version
			return b
		}
	}
	if c := s.Candidate; c != nil && c.State == Held {
		b.Held = c.Version
	}
	return b
}

// keep carries the latest candidate on where nothing else will: it
// decides from a verdict recorded with no decision; ends the vetting of a
// version the channel no longer names; makes the vetting task again where
// there is none; and holds a candidate whose task ended with no verdict,
// waits for the owner (escalated), or ran past its deadline. s.mu is held.
func (s *Service) keep(ctx context.Context) error {
	if s.undecided() {
		c := s.state.Candidate
		return s.decide(ctx, c.Candidate, *c.Verdict)
	}
	if err := s.withdrawn(ctx); err != nil {
		return err
	}
	c := s.state.Vetting()
	if c == nil {
		return nil
	}
	state, words, ok, err := s.Tasks.State(ctx, c.Task)
	if err != nil {
		return err
	}
	if !ok {
		return s.makeAgain(ctx, c)
	}
	var why string
	switch {
	case finished(state) && c.Verdict != nil:
		why = fmt.Sprintf("its vetting task %s ended %s, and the verdict that came after is recorded only", c.Task, state)
	case finished(state):
		why = fmt.Sprintf("its vetting task %s ended %s with no verdict", c.Task, state)
	case state == "escalated":
		why = fmt.Sprintf("its vetting task %s was escalated with no verdict", c.Task)
	case s.now().After(c.At.Add(s.Config.deadline() + overdueGrace)):
		why = fmt.Sprintf("its vetting task %s ran past its deadline (%s) with no verdict", c.Task, s.Config.Deadline)
	default:
		return nil
	}
	if words != "" {
		why += ": " + words
	}
	if !finished(state) {
		if err := s.Tasks.End(ctx, c.Task, "the candidate is held: "+why); err != nil {
			s.log().Warn("a vetting task was not ended", "task", c.Task, "error", err)
		}
	}
	return s.hold(ctx, c.Candidate.Candidate(), ByDispatcher, why, nil)
}

// makeAgain makes the task of a candidate that has none (the dispatcher
// stopped before it was made, or making it failed), a few times before the
// candidate is held. Where much of its time went by meanwhile (the
// dispatcher was away), its vetting is ended instead, and the warm job's
// next report takes it anew: nothing was found wrong with it.
func (s *Service) makeAgain(ctx context.Context, c *CandidateState) error {
	if s.now().After(c.At.Add(s.Config.deadline() / 2)) {
		return s.endVetting(ctx, c, "its vetting task was not made in time; the warm job's next report takes it again")
	}
	err := s.Tasks.Make(ctx, s.task(c.Candidate))
	if err == nil {
		delete(s.tries, c.Event)
		return nil
	}
	if n := s.failedToMake(c.Candidate, err); n < makeTries {
		return nil
	}
	return s.hold(ctx, c.Candidate.Candidate(), ByDispatcher, fmt.Sprintf("its vetting task could not be made in %d tries: %v", makeTries, err), nil)
}

func finished(state string) bool { return state == "done" || state == "failed" || state == "cancelled" }

// Run ticks every minute until ctx ends.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		if err := s.Tick(ctx); err != nil && ctx.Err() == nil {
			s.log().Error("the harness's vetting could not be kept", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Below says whether version a is below b (both x.y.z; anything else is
// below nothing and nothing is below it).
func Below(a, b string) bool {
	pa, oka := parts(a)
	pb, okb := parts(b)
	if !oka || !okb {
		return false
	}
	for i := range pa {
		if pa[i] != pb[i] {
			return pa[i] < pb[i]
		}
	}
	return false
}

func parts(v string) ([3]int, bool) {
	var out [3]int
	if !versionShape.MatchString(v) {
		return out, false
	}
	for i, p := range strings.Split(v, ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// clip keeps the first n bytes of s, on a character's edge.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n] + "…"
}

// tail keeps the last n bytes of s, on a character's edge: the end of an
// output is what says why it failed.
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := s[len(s)-n:]
	for i := 0; i < len(cut) && i < 4; i++ {
		if cut[i]&0xC0 != 0x80 {
			return "…" + cut[i:]
		}
	}
	return "…" + cut
}

func nonce() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
