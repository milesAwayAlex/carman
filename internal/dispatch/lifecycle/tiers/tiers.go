// Package tiers moves a session's storage between the tiers of the session
// lifecycle (ADR 0099) once its pod has gone: it wakes a
// hot session only to compact before its prompt cache lapses, copies the
// volume of one nothing needs to the installation's restic repository and
// deletes it (cold), puts a cold copy back on a new volume when the session
// is woken, and reduces the copy of a finished task's session to its
// transcript, its record and any work not pushed (archive).
//
// The dispatcher's records are the source of truth: every step is a
// lifecycle.session.KIND event written with the record's change in one
// transaction, and a step in flight is kept on the record (Tiering), so a
// restart of the dispatcher carries it on. The Jobs that copy, restore and
// archive run session-tier (deploy/agent/session-tier), which is idempotent
// by the copy's name: a Job made again finds what an earlier one kept.
package tiers

import (
	"context"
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
)

// Tiers, task states and activities, as the records name them.
const (
	TierPod     = "pod"
	TierHeld    = "held"
	TierHot     = "hot"
	TierCold    = "cold"
	TierArchive = "archive"
	// TierForgotten: the archive was forgotten at its age; only the record
	// is left.
	TierForgotten = "forgotten"

	NoHarness = "none"
)

// Ops in flight (Tiering.Op). OpNone keeps a failure's count and time.
const (
	OpNone    = ""
	OpCompact = "compact"
	OpCopy    = "copy"
	OpDelete  = "delete" // the copy is kept; the old volume is still to go
	OpRestore = "restore"
	OpArchive = "archive"
	OpForget  = "forget" // an archive past its age is forgotten from the store
)

// Event kinds, appended as lifecycle.session.KIND.
const (
	KindCompactDue    = "compact.due"
	KindCompacted     = "compacted"
	KindCompactFailed = "compact.failed"
	KindCompactWake   = "compact.wake-failed" // the wake was refused; asked again at the next look
	KindCompactAgain  = "compact.again"       // its pod came and went with no request: another
	KindCopying       = "cold.copying"
	KindCold          = "cold"
	KindColdFailed    = "cold.failed"
	KindColdAbandoned = "cold.abandoned"
	KindVolumeDeleted = "volume.deleted"
	KindRestoring     = "restoring"
	KindRestored      = "restored"
	KindRestoreFailed = "restore.failed"
	KindArchiving     = "archiving"
	KindArchived      = "archived"
	KindArchiveFailed = "archive.failed"
	KindForgetting    = "archive.forgetting"
	KindForgotten     = "archive.forgotten"
	KindForgetFailed  = "archive.forget-failed"
	// KindFresh: a forgotten session woken on a new, empty volume.
	KindFresh = "fresh"
	// KindColdForgotten: the cold copy of a session whose volume went on at
	// a hand-over, forgotten with its successor's cold copy or archive.
	KindColdForgotten = "cold.forgotten"
	// KindDeleteRefused: a volume or Job the runner would not delete, as
	// it is not labelled a session's; it is left as it is.
	KindDeleteRefused = "delete.refused"
	// KindSwept: a session's volume or volume Job that no record named,
	// deleted by the sweep.
	KindSwept = "swept"
	// KindWaiting: a step on the store (copy, restore, archive, forget)
	// that is due waits its turn, as Params.TierJobs run already or a
	// restore goes first; said once, when it begins to wait. Not a
	// failure: no try is counted.
	KindWaiting = "waiting"
	// KindWaitEnded: a restore that waited its turn, let go of as its
	// session ended meanwhile (its task finished or was cancelled): it is
	// not run for no one.
	KindWaitEnded = "waiting.ended"
	// KindGivenUp: a copy, archive or forget in flight whose Job is not
	// there (deleted by hand, or lost) while the dispatcher has no store
	// (Params.Repository empty, as when copies are paused): its Job is not
	// made again, and the step is given up. The session keeps what it had:
	// hot on its volume for a copy, its cold copy for an archive, its
	// archive for a forget; nothing is forgotten.
	KindGivenUp = "given-up"
)

// Params are the lifecycle's times and sizes (the chart's sessions: block).
type Params struct {
	// CompactAfter: a hot session is compacted this long after its last
	// request, when its prompt is CompactAt tokens or more and its task
	// is open.
	CompactAfter time.Duration
	CompactAt    int64
	// CompactInput is what the session is given to compact.
	CompactInput string
	// BindingLapse is how long after its last request a session's account
	// binding and prompt cache live (the meter's binding lapse).
	BindingLapse time.Duration
	// ColdAfter: a session goes cold once its binding has lapsed and its
	// task is finished, or nothing woke it for this long.
	ColdAfter time.Duration
	// AttendedColdAfter is ColdAfter for an owner's conversation
	// (sessions.attended.coldAfter, ADR 0118): he comes back over days.
	AttendedColdAfter time.Duration
	// ArchiveAfter: a cold copy is archived this long after its task finished.
	ArchiveAfter time.Duration
	// ArchiveKeep: an archive is forgotten from the store this long after
	// it was made (sessions.archiveDays); zero keeps it for ever.
	ArchiveKeep time.Duration
	// Repository is the restic repository's address, for the records
	// (the Jobs have it from their template). Empty: no store, so nothing
	// goes cold or is archived; compaction still runs.
	Repository string
	// Every is how often Run looks; Poll how often Ensure looks at a restore.
	Every, Poll time.Duration
	// StepLimit bounds a copy, restore, archive or forget from its start:
	// a Job not ended by then is ended and the step failed, to be tried
	// again (review S5). Zero is DefaultStepLimit.
	StepLimit time.Duration
	// TierJobs is how many steps on the store (copy, restore, archive,
	// forget; each a restic, or an archive's Jobs one after another) run
	// at once (sessions.tierJobs). Past it a step waits its turn, a
	// restore (a wake waits for it) first. Zero is 1.
	TierJobs int
}

// DefaultStepLimit is StepLimit when none is given.
const DefaultStepLimit = 3 * time.Hour

// Defaults are the contract's numbers.
func Defaults() Params {
	return Params{
		CompactAfter: 50 * time.Minute, CompactAt: 200_000, CompactInput: "/compact",
		BindingLapse: 65 * time.Minute, ColdAfter: 24 * time.Hour, AttendedColdAfter: 7 * 24 * time.Hour, ArchiveAfter: 14 * 24 * time.Hour, ArchiveKeep: 180 * 24 * time.Hour,
		Every: 30 * time.Second, Poll: 2 * time.Second, TierJobs: 1,
	}
}

// FromEnv reads the parameters the chart gives the dispatcher
// (DISPATCHER_SESSION_*), the defaults for what is not set.
func FromEnv(getenv func(string) string) (Params, error) {
	p := Defaults()
	for name, d := range map[string]*time.Duration{
		"DISPATCHER_SESSION_COMPACT_AFTER": &p.CompactAfter, "DISPATCHER_SESSION_BINDING_LAPSE": &p.BindingLapse,
		"DISPATCHER_SESSION_COLD_AFTER": &p.ColdAfter, "DISPATCHER_SESSION_ARCHIVE_AFTER": &p.ArchiveAfter,
		"DISPATCHER_ATTENDED_COLD_AFTER": &p.AttendedColdAfter,
	} {
		if v := getenv(name); v != "" {
			x, err := time.ParseDuration(v)
			if err != nil {
				return p, fmt.Errorf("%s: %w", name, err)
			}
			*d = x
		}
	}
	if v := getenv("DISPATCHER_SESSION_COMPACT_AT"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return p, fmt.Errorf("DISPATCHER_SESSION_COMPACT_AT: %w", err)
		}
		p.CompactAt = n
	}
	if v := getenv("DISPATCHER_SESSION_ARCHIVE_DAYS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return p, fmt.Errorf("DISPATCHER_SESSION_ARCHIVE_DAYS: a number of days, 0 to keep archives for ever; got %q", v)
		}
		p.ArchiveKeep = time.Duration(n) * 24 * time.Hour
	}
	if v := getenv("DISPATCHER_SESSION_TIER_JOBS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return p, fmt.Errorf("DISPATCHER_SESSION_TIER_JOBS: how many steps on the store run at once, 1 or more; got %q", v)
		}
		p.TierJobs = n
	}
	if v := getenv("DISPATCHER_SESSION_COMPACT_INPUT"); v != "" {
		p.CompactInput = v
	}
	p.Repository = getenv("DISPATCHER_SESSION_REPOSITORY")
	return p, p.Check()
}

// Check says whether the parameters can be run.
func (p Params) Check() error {
	switch {
	case p.CompactAfter <= 0 || p.CompactAt <= 0 || p.BindingLapse <= 0 || p.ColdAfter <= 0 || p.ArchiveAfter <= 0 || p.AttendedColdAfter <= 0:
		return errors.New("sessions: compactAfter, compactAt, bindingLapse, coldAfter, attended.coldAfter and archiveAfter are positive")
	case p.ArchiveKeep < 0:
		return errors.New("sessions: archiveDays is 0 (for ever) or more")
	case p.CompactAfter >= p.BindingLapse:
		return fmt.Errorf("sessions: compactAfter (%s) is before the binding lapses (%s), or the cache is gone when it compacts", p.CompactAfter, p.BindingLapse)
	case strings.TrimSpace(p.CompactInput) == "":
		return errors.New("sessions: compactInput is empty")
	case p.TierJobs < 0:
		return errors.New("sessions: tierJobs is 0 or more (0 is 1)")
	}
	return nil
}

// Session is what the tiers read of a session's record, and change.
type Session struct {
	ID, Agent, Task string
	Tier, Activity  string
	Volume          string
	LastRequest     time.Time
	PromptTokens    int64
	// HarnessCompacted: when its harness last said it compacted (PostCompact).
	HarnessCompacted time.Time
	LastWake         time.Time
	Cold, Archive    *Copy
	// From are the sessions whose volume it holds, passed on at hand-overs:
	// their copies are forgotten with its own cold copy and its archive.
	From    []string
	Tiering *Tiering
	Created time.Time
	// Ended: the session will not be woken again (its task finished, or
	// went on in a new session).
	Ended bool
	// Conversation: its task is an owner's conversation (ADR 0118): it
	// is not compacted by the platform, and goes cold after
	// AttendedColdAfter.
	Conversation bool
	// Of its task: its state, whether that is final, and when it finished
	// (or, for a session that answered a follow-up since, when that ended).
	TaskState    string
	TaskFinished bool
	TaskEnded    time.Time
	// HeldOver: its task is held after this session handed it over (at a
	// limit, or then for room): its volume is kept for the next session.
	HeldOver bool
	// VolumeBytes is its volume's size as its last pod left it (du), zero
	// when not known: the notice of a copy that cannot leave names it.
	VolumeBytes int64
	// RestoredFrom is written by a restore, for the session's next pod:
	// archive (RestoredCopy is the archive) or forgotten (a new volume).
	RestoredFrom string
	RestoredCopy *Copy
	// HarnessConversation is its harness's id for its conversation (the
	// record's conversation), empty where none is on record. The tiers
	// change it only to clear it, with LastRequest and PromptTokens, when
	// a forgotten session is given a new volume (fresh).
	HarnessConversation string
	// Record is the session's record and its task's, as the archive keeps it.
	Record any
}

// Copy is a session's volume in the repository.
type Copy struct {
	Repository string
	Snapshot   string
	Bytes      int64
	At         time.Time
	Kept       string
	// Session is the session whose copy it is, when not this one's (one
	// that took a task over is restored from the one before's copy).
	Session string
	// Forgotten is when an archive was forgotten from the store.
	Forgotten time.Time
	// Empty: the volume held nothing a cold copy keeps (empty, or only
	// what sessions.coldExclude leaves out), so nothing is in the store
	// (no Snapshot); a wake gives the session a new, empty volume.
	Empty bool
}

// of is the session whose copy c is, for a record of session id.
func (c *Copy) of(id string) string {
	if c != nil && c.Session != "" {
		return c.Session
	}
	return id
}

// Tiering is a change of tier in flight.
type Tiering struct {
	Op           string
	Ref          string
	Started      time.Time
	Tries        int
	LastError    string
	CompactedFor time.Time
	CompactAsked time.Time
	// Archive: the name an archive is kept under, kept across its tries
	// (and a restore's between them): a try whose result was lost after
	// the store kept it and forgot the cold copy finds it (review H2).
	Archive string
	// Copy: the name a cold copy is kept under, kept across its tries
	// while the session is not woken: a try that kept it and could not
	// read it back leaves it to the next, which reads it back only.
	Copy string
	// Wait is a step on the store that waits its turn (nothing in
	// flight), since Waiting, its place in the queue.
	Wait    string
	Waiting time.Time
}

// coldCopyOf is the name an earlier try of a cold copy kept it under, or "".
func coldCopyOf(t *Tiering) string {
	if t == nil {
		return ""
	}
	return t.Copy
}

// archiveOf is the name an earlier try of an archive kept it under, or "".
func archiveOf(t *Tiering) string {
	if t == nil {
		return ""
	}
	return t.Archive
}

// Store is the records: sessions of a tier, or all for "" (ended ones too), one session,
// and a change written with its event in one transaction. A change that
// returns an error writes nothing.
type Store interface {
	Sessions(ctx context.Context, tier string) ([]Session, error)
	Session(ctx context.Context, id string) (Session, error)
	Change(ctx context.Context, id, kind string, detail any, change func(*Session) error) (Session, error)
	// Note is an event of a session, its record there or not, and no change.
	Note(ctx context.Context, id, kind string, detail any) error
}

// Job is one run of session-tier, with the session's volume at /session
// ("" for none) and at /scratch an empty directory or the claim Scratch
// names. A Bare one is made from the template that hands it nothing: no
// credential, account token, network or label the proxy admits.
type Job struct {
	WorkAgent string // only the reduce may read this agent's shared work tree
	Name      string
	Session   string
	Volume    string
	ReadOnly  bool
	Env       map[string]string
	Command   []string
	Scratch   string
	Bare      bool
}

// JobResult is what a Job came to. Exists is false when there is no Job by
// that name (never made, or removed after it ended).
type JobResult struct {
	Exists bool
	Done   bool
	Code   int
	Last   string
}

// Runner makes the session's pods, volumes and Jobs (life-runner's).
type Runner interface {
	// Wake starts a pod for the session only to compact (kind compact),
	// as the wake named key: asked again with the same key, it starts
	// nothing more.
	Wake(ctx context.Context, session, kind, input, key string) error
	// WakeState is where the wake of that key is: "" when there is none
	// (refused, or lost to a restart), else the dispatcher's state of its
	// task (pending, running, done, failed).
	WakeState(ctx context.Context, session, key string) (string, error)
	RunOnVolume(ctx context.Context, j Job) error
	VolumeJobResult(ctx context.Context, name string) (JobResult, error)
	NewVolume(ctx context.Context, session string) (string, error)
	// NewScratch makes a volume of the session's of that name (one there
	// already is taken), for the archive's Jobs to pass their work on.
	NewScratch(ctx context.Context, session, name string) error
	DeleteVolume(ctx context.Context, name string) error
	PodOnVolume(ctx context.Context, volume string) (string, error)
	// DeleteJob ends a Job that runs, and its pod, or removes one that
	// ended; one that is not there is not an error.
	DeleteJob(ctx context.Context, name string) error
	// Objects are the session volumes and volume Jobs there are, by label.
	Objects(ctx context.Context) ([]Object, error)
}

// Object is a session's volume or volume Job, as the cluster lists it.
type Object struct {
	Kind    string // ObjectVolume or ObjectJob
	Name    string
	Session string // its session label
	Created time.Time
}

// The kinds of Object.
const (
	ObjectVolume = "volume"
	ObjectJob    = "job"
)

// Reconciler runs the transitions.
type Reconciler struct {
	Store  Store
	Runner Runner
	Params Params
	Now    func() time.Time
	Log    *slog.Logger

	mu    sync.Mutex
	locks map[string]*sync.Mutex
	// slots is held while a step on the store is let start, from the
	// count of those in flight to its record: Tick and a wake's Ensure
	// never both take the last place. Taken after a session's lock, never
	// before it (a session's lock is only tried under it).
	slots sync.Mutex
	woken map[string]time.Time
	swept time.Time
	// Pressed says whether the disk watch holds new sessions (a node's
	// free space under dispatcher.disk.admitBelow, ADR
	// 0141): copies, which free the node, then go before
	// archives and forgets. A restore a wake waits for still goes first:
	// under the hold only wakes not held (a person's, the owner's
	// conversations) or asked before it reach the store. Nil: never.
	Pressed func() bool
}

// ColdToldAt is the failed copy of a session at which the owner is told
// that its volume cannot leave the node (ADR 0141): once, at
// the third in a row; it is tried again after the others.
const ColdToldAt = 3

func (r *Reconciler) pressed() bool {
	return r.Pressed != nil && r.Pressed()
}

// wokenWindow: a session Ensure gave its volume to is not copied for this
// long, while its runner makes its pod.
const wokenWindow = 5 * time.Minute

func (r *Reconciler) markWoken(id string, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.woken == nil {
		r.woken = map[string]time.Time{}
	}
	for k, at := range r.woken {
		if now.Sub(at) > wokenWindow {
			delete(r.woken, k)
		}
	}
	r.woken[id] = now
}

func (r *Reconciler) wokenLately(id string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	at, ok := r.woken[id]
	return ok && now.Sub(at) < wokenWindow
}

// errStale: the record changed since it was read; the step is not taken.
var errStale = errors.New("the session's record changed since it was read")

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Reconciler) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}

// lock is one session's: Ensure and the step that deletes a volume take
// it, so a volume is never deleted under a wake that is reusing it.
func (r *Reconciler) lock(id string) *sync.Mutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.locks == nil {
		r.locks = map[string]*sync.Mutex{}
	}
	l := r.locks[id]
	if l == nil {
		l = &sync.Mutex{}
		r.locks[id] = l
	}
	return l
}

// Run looks every Params.Every until ctx ends.
func (r *Reconciler) Run(ctx context.Context) {
	every := r.Params.Every
	if every <= 0 {
		every = 30 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := r.Tick(ctx); err != nil && ctx.Err() == nil {
			r.log().Warn("session tiers", "error", err)
		}
		if now := r.now(); now.Sub(r.swept) >= sweepEvery {
			r.swept = now
			if err := r.Sweep(ctx); err != nil && ctx.Err() == nil {
				r.log().Warn("session tiers: sweep", "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick takes each session with no pod one step, where one is due: first
// those with a step in flight, which may end and free a place on the
// store, then those due for one, in their turn (the steps on the store:
// a restore first, then the longest waiting).
func (r *Reconciler) Tick(ctx context.Context) error {
	var errs []error
	keep := func(s Session, err error) {
		// A step given up with no store is on record, and logged.
		if err != nil && !errors.Is(err, errStale) && !errors.Is(err, ErrNoStore) {
			errs = append(errs, fmt.Errorf("session %s: %w", s.ID, err))
		}
	}
	ss, err := r.sessions(ctx)
	if err != nil {
		errs = append(errs, err)
	}
	for _, s := range ss {
		if s.Tiering != nil && s.Tiering.Op != OpNone {
			keep(s, r.watch(ctx, s))
		}
	}
	r.slots.Lock()
	defer r.slots.Unlock()
	// Read again: what the watches ended is a place free.
	ss, err = r.sessions(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	q := newTurns(ss, r.limit())
	q.pressed = r.pressed()
	now := r.now()
	var due []Session
	for _, s := range ss {
		if s.Tiering == nil || s.Tiering.Op == OpNone {
			due = append(due, s)
		}
	}
	slices.SortStableFunc(due, func(a, b Session) int { return queueOrder(a, b, now, r.Params, q.pressed) })
	for _, s := range due {
		keep(s, r.start(ctx, s, q))
	}
	return errors.Join(errs...)
}

// sessions are those of the tiers with no pod.
func (r *Reconciler) sessions(ctx context.Context) ([]Session, error) {
	var all []Session
	var errs []error
	for _, tier := range []string{TierHot, TierCold, TierArchive} {
		ss, err := r.Store.Sessions(ctx, tier)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		all = append(all, ss...)
	}
	return all, errors.Join(errs...)
}

func (r *Reconciler) limit() int {
	return max(r.Params.TierJobs, 1)
}

// --- turns on the store ---

// storeOp says whether a step's Job reaches the store: a restic of its own.
func storeOp(op string) bool {
	return op == OpCopy || op == OpRestore || op == OpArchive || op == OpForget
}

// waitingSince is when s began to wait its turn for op, or zero. A copy's
// wait ends with a wake: due again after it, it waits from then.
func waitingSince(s Session, op string) time.Time {
	t := s.Tiering
	if t == nil || t.Op != OpNone || t.Wait != op || t.Waiting.IsZero() {
		return time.Time{}
	}
	if op != OpRestore && !t.Waiting.After(s.LastWake) {
		return time.Time{}
	}
	return t.Waiting
}

// restoreWanted: a wake asked for the session's restore, which waits its
// turn on the store. Not once the session has ended (its task finished, or
// went on in a new session): no wake waits for it, and it holds no place.
// A follow-up resumes it, and its wake asks again.
func restoreWanted(s Session) bool {
	return (s.Tier == TierCold || s.Tier == TierArchive) && !s.Ended && !waitingSince(s, OpRestore).IsZero()
}

// orphanRestore: a restore waited its turn for a session that has ended
// since; it is let go of (letGoOrphan).
func orphanRestore(s Session) bool {
	return s.Ended && s.Tiering != nil && s.Tiering.Op == OpNone && s.Tiering.Wait == OpRestore
}

// letGoOrphan clears, on record, the wait of a restore whose session ended
// while it waited: it is not run, ahead of the store's other steps, for no
// one.
func (r *Reconciler) letGoOrphan(ctx context.Context, s Session) error {
	_, err := r.Store.Change(ctx, s.ID, KindWaitEnded, map[string]any{"op": OpRestore, "why": "the session ended: no wake waits for it"},
		func(c *Session) error {
			if !orphanRestore(*c) {
				return errStale
			}
			c.Tiering.Wait, c.Tiering.Waiting = "", time.Time{}
			return nil
		})
	return err
}

// queueOrder is the order steps are let start in: a restore wanted first
// (while the disk is pressed, then the copies, which free the node), then
// those not tried yet before those that failed (a copy that cannot leave
// does not hold the place from the rest: ADR 0141), then by
// how long each has waited, those not waiting yet last.
func queueOrder(a, b Session, now time.Time, p Params, pressed bool) int {
	first := func(x, y bool) int {
		switch {
		case x == y:
			return 0
		case x:
			return -1
		}
		return 1
	}
	if c := first(restoreWanted(a), restoreWanted(b)); c != 0 {
		return c
	}
	if pressed {
		if c := first(Due(a, now, p) == OpCopy, Due(b, now, p) == OpCopy); c != 0 {
			return c
		}
	}
	if c := first(tries(a) == 0, tries(b) == 0); c != 0 {
		return c
	}
	wa, wb := since(a, now), since(b, now)
	return wa.Compare(wb)
}

// since is when s began to wait for whatever step it waits for, or now.
func since(s Session, now time.Time) time.Time {
	if s.Tiering == nil || s.Tiering.Wait == "" {
		return now
	}
	if t := waitingSince(s, s.Tiering.Wait); !t.IsZero() {
		return t
	}
	return now
}

// turns are the places on the store, as the records read under
// Reconciler.slots say: how many steps run, and the restores that wait.
type turns struct {
	limit, running int
	restores       map[string]time.Time // session: waiting since
	// pressed: the disk watch holds new sessions; copies go before
	// archives and forgets.
	pressed bool
}

func newTurns(ss []Session, limit int) *turns {
	t := &turns{limit: limit, restores: map[string]time.Time{}}
	for _, s := range ss {
		switch {
		case s.Tiering != nil && storeOp(s.Tiering.Op):
			t.running++
		case restoreWanted(s):
			t.restores[s.ID] = waitingSince(s, OpRestore)
		}
	}
	return t
}

// may says whether s's step op may start now, or why it waits: the places
// are taken, or a restore goes first (the one asked first, for restores).
func (t *turns) may(s Session, op string, now time.Time) (bool, string) {
	if t.running >= t.limit {
		return false, fmt.Sprintf("%d of the %d steps on the store that may run at once run", t.running, t.limit)
	}
	mine := waitingSince(s, op)
	if mine.IsZero() {
		mine = now
	}
	for id, at := range t.restores {
		if id == s.ID {
			continue
		}
		if op != OpRestore {
			return false, "a restore a wake waits for goes first"
		}
		if at.Before(mine) || at.Equal(mine) && id < s.ID {
			return false, "a restore asked for before it goes first"
		}
	}
	return true, ""
}

// took counts a step let start.
func (t *turns) took(s Session) {
	t.running++
	delete(t.restores, s.ID)
}

// wait records, once, that s's step op waits its turn: on its record, its
// place in the queue, kept across a restart of the dispatcher.
func (r *Reconciler) wait(ctx context.Context, s Session, op, why string, q *turns, now time.Time) error {
	if !waitingSince(s, op).IsZero() {
		return nil
	}
	_, err := r.Store.Change(ctx, s.ID, KindWaiting, map[string]any{"op": op, "why": why, "running": q.running, "at_once": q.limit},
		func(c *Session) error {
			if c.Tiering != nil && c.Tiering.Op != OpNone || c.Tier != s.Tier {
				return errStale
			}
			if op != OpRestore && Due(*c, now, r.Params) != op {
				return errStale
			}
			if c.Tiering == nil {
				c.Tiering = &Tiering{}
			}
			c.Tiering.Wait, c.Tiering.Waiting = op, now
			return nil
		})
	if err == nil && op == OpRestore {
		q.restores[s.ID] = now
	}
	return err
}

// watch takes a step in flight on.
func (r *Reconciler) watch(ctx context.Context, s Session) error {
	now := r.now()
	switch s.Tiering.Op {
	case OpCompact:
		return r.compactWatch(ctx, s, now)
	case OpCopy:
		return r.copyWatch(ctx, s, now)
	case OpDelete:
		return r.deleteOld(ctx, s)
	case OpRestore:
		_, _, err := r.restoreWatch(ctx, s)
		return err
	case OpArchive:
		return r.archiveWatch(ctx, s, now)
	case OpForget:
		return r.forgetWatch(ctx, s, now)
	}
	return nil
}

// overdue ends the Job of a step begun more than StepLimit ago, and says
// so; the step is then failed as if the Job had. err is the Job's end
// refused, the step left in flight.
func (r *Reconciler) overdue(ctx context.Context, s Session, now time.Time, job string) (late, err error) {
	limit := r.Params.StepLimit
	if limit <= 0 {
		limit = DefaultStepLimit
	}
	if now.Sub(s.Tiering.Started) < limit {
		return nil, nil
	}
	if err := r.Runner.DeleteJob(ctx, job); err != nil {
		r.noteRefused(ctx, s.ID, "job", job, err)
		return nil, err
	}
	return fmt.Errorf("its Job %s had not ended %s after the step began; ended", job, limit), nil
}

// opName is a step's Job's name, and a copy's: the op, the session and the
// second the step began, kept on the record (Tiering.Started), so it is
// unique for the session's whole life and the same when made again. A Job
// of an earlier round, kept after it ended, never answers for a later one.
func opName(op, session string, started time.Time) string {
	return fmt.Sprintf("%s-%s-%d", op, session, started.Unix())
}

func tries(s Session) int {
	if s.Tiering == nil {
		return 0
	}
	return s.Tiering.Tries
}

// start begins the step a session with nothing in flight is due for; one
// on the store only in its turn (q, under Reconciler.slots).
func (r *Reconciler) start(ctx context.Context, s Session, q *turns) error {
	now := r.now()
	if orphanRestore(s) {
		return r.letGoOrphan(ctx, s)
	}
	switch Due(s, now, r.Params) {
	case OpCompact:
		return r.compact(ctx, s, now)
	case OpCopy:
		return r.copyStart(ctx, s, now, q)
	case OpArchive:
		return r.archiveStart(ctx, s, now, q)
	case OpForget:
		return r.forgetStart(ctx, s, now, q)
	case OpRestore:
		// Its wake's Ensure gave up waiting, or the dispatcher restarted:
		// the restore is still wanted, and starts here in its turn.
		l := r.lock(s.ID)
		if !l.TryLock() {
			return nil // Ensure has it
		}
		defer l.Unlock()
		s, err := r.Store.Session(ctx, s.ID)
		if err != nil || !restoreWanted(s) {
			return err
		}
		return r.restoreTurn(ctx, s, now, q)
	}
	return nil
}

// Due is the step a session with nothing in flight is due for, or OpNone.
func Due(s Session, now time.Time, p Params) string {
	if s.Tiering != nil && s.Tiering.Op != OpNone {
		return OpNone
	}
	// A restore a wake asked for, waiting its turn: before any backoff of
	// another step's (a wake's restore is tried at once).
	if restoreWanted(s) {
		return OpRestore
	}
	if s.Tiering != nil && s.Tiering.Tries > 0 && now.Before(s.Tiering.Started.Add(backoff(s.Tiering.Tries))) {
		return OpNone
	}
	last := latest(s.LastRequest, s.Created)
	switch s.Tier {
	case TierHot:
		if s.Activity != "" && s.Activity != NoHarness {
			return OpNone
		}
		lapsed := !now.Before(last.Add(p.BindingLapse))
		if !lapsed && compactDue(s, now, p) {
			return OpCompact
		}
		// Not while its task is held after its hand-over: the next
		// session takes this volume, however long the owner takes.
		coldAfter := p.ColdAfter
		if s.Conversation {
			coldAfter = p.AttendedColdAfter
		}
		if lapsed && p.Repository != "" && !s.HeldOver && (s.TaskFinished || s.Ended || !now.Before(latest(s.LastWake, last).Add(coldAfter))) {
			return OpCopy
		}
	case TierCold:
		// A copy of the session before's (restored from when its pod
		// starts) is that session's to archive.
		// An empty one has nothing in the store to reduce: it stays cold.
		if p.Repository != "" && s.TaskFinished && !s.TaskEnded.IsZero() && s.Cold != nil && s.Cold.of(s.ID) == s.ID && !s.Cold.Empty &&
			!now.Before(s.TaskEnded.Add(p.ArchiveAfter)) {
			return OpArchive
		}
	case TierArchive:
		if p.Repository != "" && p.ArchiveKeep > 0 && s.TaskFinished && s.Archive != nil && s.Archive.Snapshot != "" &&
			!now.Before(s.Archive.At.Add(p.ArchiveKeep)) {
			return OpForget
		}
	}
	return OpNone
}

// compactDue: a hot session that has not ended, with an open task and a
// large prompt, past the compaction point and inside its cache's life,
// compacted at most once between two wakes for work.
func compactDue(s Session, now time.Time, p Params) bool {
	// He compacts his conversation, or its harness does (ADR 0118).
	if s.Conversation {
		return false
	}
	if s.TaskFinished || s.Ended || s.LastRequest.IsZero() || s.PromptTokens < p.CompactAt || now.Before(s.LastRequest.Add(p.CompactAfter)) {
		return false
	}
	// Asked since the last wake for work: by when it was asked, as the
	// request it was asked for may be one the meter showed late.
	if s.Tiering != nil && !s.Tiering.CompactedFor.IsZero() && !s.LastWake.After(latest(s.Tiering.CompactedFor, s.Tiering.CompactAsked)) {
		return false
	}
	return true
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// backoff is how long after its nth failure a step is tried again.
func backoff(n int) time.Duration {
	d := 15 * time.Minute
	for i := 1; i < n && d < 6*time.Hour; i++ {
		d *= 2
	}
	return min(d, 6*time.Hour)
}

// keepCompacted is the Tiering a session keeps once a compaction is over:
// when it was asked for, and nothing in flight.
func keepCompacted(t *Tiering) *Tiering {
	if t == nil || t.CompactedFor.IsZero() {
		return nil
	}
	return &Tiering{CompactedFor: t.CompactedFor, CompactAsked: t.CompactAsked}
}

// failed is the Tiering after a failed step: nothing in flight, the tries
// so far (the step in flight counted itself) and when, for the backoff.
func failed(t *Tiering, now time.Time, why string) *Tiering {
	n := &Tiering{Started: now, Tries: 1, LastError: clipReason(why)}
	if t != nil {
		n.Tries = max(t.Tries, 1)
		n.CompactedFor = t.CompactedFor
		n.Archive = t.Archive
		n.Copy = t.Copy
	}
	return n
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 300 {
		return s[:300] + "..."
	}
	return s
}

// reasonBytes bounds a failed step's reason on its record: room for
// session-tier's own line (at most 1500 bytes), which names what failed
// and the last of what restic said.
const reasonBytes = 1600

// clipReason is clip, to reasonBytes, for a failed step's reason.
func clipReason(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > reasonBytes {
		return strings.ToValidUTF8(s[:reasonBytes], "") + "..."
	}
	return s
}

var (
	// userinfo is the user and password of an address.
	userinfo = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^/@\s]*@`)
	// query is an address's query, where a signed or shared address
	// carries its token (sig=, X-Amz-Signature=, access_token=).
	query = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://[^?#\s]*)\?[^#\s]*`)
	// secretParam is the value of a parameter named for a credential, in
	// an address or not.
	secretParam = regexp.MustCompile(`(?i)([\w.-]*(?:sig|signature|token|secret|passw|credential|key|sas|auth)[\w.-]*=)[^\s&;,]+`)
)

// scrub takes out of a Job's words what could be a credential: an
// address's user and password and its query, and a parameter's value
// named for one.
func scrub(s string) string {
	s = userinfo.ReplaceAllString(s, "${1}***@")
	s = query.ReplaceAllString(s, "${1}?***")
	return secretParam.ReplaceAllString(s, "${1}***")
}

// failure is what a session-tier Job that failed ended with, for its
// record: its last lines (session-tier's reason, or the end of its log
// where it crashed before it said one) on one line, scrubbed (restic
// hides a password it prints, and session-tier takes out its credentials'
// values; the end of a log that is not restic's is not so careful) before
// it is cut, bounded.
func failure(last string) string {
	var lines []string
	for _, l := range strings.Split(scrub(last), "\n") {
		if l = strings.Join(strings.Fields(l), " "); l != "" {
			lines = append(lines, l)
		}
	}
	return clipReason(strings.Join(lines, " | "))
}

// expect is a change that is taken only while the step it continues is
// still the one in flight.
func expect(op, ref string, then func(*Session) error) func(*Session) error {
	return func(s *Session) error {
		if s.Tiering == nil || s.Tiering.Op != op || s.Tiering.Ref != ref {
			return errStale
		}
		return then(s)
	}
}

// --- compaction before the lapse ---

// CompactTries is how many pods are asked for, one after another, to
// compact a session in one window: a pod that comes and goes with no
// request (it found the volume held, its harness failed) is followed by
// another while the cache lives.
const CompactTries = 3

func (r *Reconciler) compact(ctx context.Context, s Session, now time.Time) error {
	for_ := s.LastRequest
	ref := opName(OpCompact, s.ID, now)
	_, err := r.Store.Change(ctx, s.ID, KindCompactDue,
		map[string]any{"last_request": for_, "prompt_tokens": s.PromptTokens, "lapses": s.LastRequest.Add(r.Params.BindingLapse), "ref": ref},
		func(c *Session) error {
			if c.Tier != TierHot || Due(*c, now, r.Params) != OpCompact {
				return errStale
			}
			c.Tiering = &Tiering{Op: OpCompact, CompactAsked: now, Ref: ref, Started: now, Tries: 1, CompactedFor: for_}
			return nil
		})
	if err != nil {
		return err
	}
	return r.compactWake(ctx, s.ID, ref)
}

// compactWake asks for the compaction's pod. A refusal is on record (once
// for each error) and asked again at the next look, until the cache lapses.
func (r *Reconciler) compactWake(ctx context.Context, id, ref string) error {
	err := r.Runner.Wake(ctx, id, OpCompact, r.Params.CompactInput, ref)
	if err == nil {
		return nil
	}
	why := clip(err.Error())
	_, cerr := r.Store.Change(ctx, id, KindCompactWake, map[string]any{"error": why, "ref": ref},
		expect(OpCompact, ref, func(c *Session) error {
			if c.Tiering.LastError == why {
				return errStale // said already
			}
			c.Tiering.LastError = why
			return nil
		}))
	return errors.Join(fmt.Errorf("waking to compact: %w", err), ignoreStale(cerr))
}

// compactWatch: the compaction is over once the session has asked the
// model again (the compaction is a request) or its harness has said it
// compacted since the request it was asked for, which the meter's records,
// minutes late, may not show yet; failed if its cache lapsed with neither.
// Meanwhile a wake that is not there is asked for again (refused, or lost
// to a restart), and a pod that came and went with neither is followed by
// another, CompactTries in all.
func (r *Reconciler) compactWatch(ctx context.Context, s Session, now time.Time) error {
	asked, ref := s.Tiering.CompactedFor, s.Tiering.Ref
	done := func(kind string, detail map[string]any) error {
		_, err := r.Store.Change(ctx, s.ID, kind, detail,
			expect(OpCompact, ref, func(c *Session) error {
				c.Tiering = keepCompacted(c.Tiering)
				return nil
			}))
		return err
	}
	switch {
	case s.LastRequest.After(asked) || s.HarnessCompacted.After(asked):
		detail := map[string]any{"prompt_tokens": s.PromptTokens, "last_request": s.LastRequest}
		if s.HarnessCompacted.After(asked) {
			detail["harness"] = s.HarnessCompacted
		}
		if s.LastWake.After(s.Tiering.Started) {
			// A wake for work came first, and its turn made the request.
			detail["overtaken"] = "a wake for work came first"
		}
		return done(KindCompacted, detail)
	case !now.Before(asked.Add(r.Params.BindingLapse)):
		return done(KindCompactFailed, map[string]any{"error": "no request was seen before the cache lapsed", "tries": s.Tiering.Tries})
	}
	state, err := r.Runner.WakeState(ctx, s.ID, ref)
	if err != nil {
		return err
	}
	switch state {
	case "":
		return r.compactWake(ctx, s.ID, ref)
	case "done", "failed":
		if s.Tiering.Tries >= CompactTries {
			return done(KindCompactFailed, map[string]any{"error": fmt.Sprintf("%d pods came and went with no request", s.Tiering.Tries), "tries": s.Tiering.Tries})
		}
		next, n := opName(OpCompact, s.ID, now), s.Tiering.Tries+1
		if next == ref {
			return nil // within the same second: at the next look
		}
		_, err := r.Store.Change(ctx, s.ID, KindCompactAgain, map[string]any{"after": ref, "state": state, "ref": next, "try": n},
			expect(OpCompact, ref, func(c *Session) error {
				c.Tiering.Ref, c.Tiering.Started, c.Tiering.Tries, c.Tiering.LastError = next, now, n, ""
				return nil
			}))
		if err != nil {
			return err
		}
		return r.compactWake(ctx, s.ID, next)
	}
	return nil
}

// --- cold ---

func (r *Reconciler) copyStart(ctx context.Context, s Session, now time.Time, q *turns) error {
	if s.Volume == "" {
		return nil
	}
	if pod, err := r.Runner.PodOnVolume(ctx, s.Volume); err != nil || pod != "" {
		return err // a pod has the volume: not now
	}
	l := r.lock(s.ID)
	if !l.TryLock() {
		return nil // Ensure has it
	}
	defer l.Unlock()
	if r.wokenLately(s.ID, now) {
		return nil
	}
	if ok, why := q.may(s, OpCopy, now); !ok {
		return r.wait(ctx, s, OpCopy, why, q, now)
	}
	n := tries(s) + 1
	name := opName(OpCopy, s.ID, now)
	// The name a try before kept the copy under, if one did: this try
	// reads that back rather than copy again.
	cp := coldCopyOf(s.Tiering)
	if cp == "" {
		cp = name
	}
	s, err := r.Store.Change(ctx, s.ID, KindCopying, map[string]any{"volume": s.Volume, "copy": cp, "job": name},
		func(c *Session) error {
			if c.Tier != TierHot || c.Volume != s.Volume || tries(*c)+1 != n || Due(*c, now, r.Params) != OpCopy ||
				coldCopyOf(c.Tiering) != coldCopyOf(s.Tiering) {
				return errStale
			}
			c.Tiering = &Tiering{Op: OpCopy, Ref: name, Started: now, Tries: n, Copy: cp}
			return nil
		})
	if err != nil {
		return err
	}
	q.took(s)
	return r.Runner.RunOnVolume(ctx, r.copyJob(s, name))
}

// copyJob is the Job of the copy in flight named name. Where the record
// names no copy of the session in the store, nor sessions it holds the
// volume of, session-tier is told so (SESSION_FIRST_COPY): an empty
// volume is then recorded with no restic run at all.
func (r *Reconciler) copyJob(s Session, name string) Job {
	var env map[string]string
	if (s.Cold == nil || s.Cold.Empty) && len(s.From) == 0 {
		env = map[string]string{"SESSION_FIRST_COPY": "1"}
	}
	return Job{Name: name, Session: s.ID, Volume: s.Volume, ReadOnly: true, Env: fromEnv(s, env),
		Command: []string{"session-tier", "copy", s.ID, copyName(s, name), "/session"}}
}

// copyName is the name the copy in flight, its Job named job, is kept
// under: the one its first try chose (Tiering.Copy), or the Job's own for
// a step begun before that was kept on the record.
func copyName(s Session, job string) string {
	if cp := coldCopyOf(s.Tiering); cp != "" {
		return cp
	}
	return job
}

// fromEnv adds to a Job's environment the sessions whose copies go with
// the session's own (review N7).
func fromEnv(s Session, env map[string]string) map[string]string {
	if len(s.From) == 0 {
		return env
	}
	if env == nil {
		env = map[string]string{}
	}
	env["SESSION_FROM"] = strings.Join(s.From, " ")
	return env
}

// forgetFrom clears the cold copy on record of each session s holds the
// volume of, where session-tier said it forgot it. A list cut to fit its
// line (",...") names only some: session-tier forgot every copy of those
// sessions in the store before it said it, so their own copies in this
// store are gone (not one of another session's they were restored from).
// A failure is logged: the copy is gone either way.
func (r *Reconciler) forgetFrom(ctx context.Context, s Session, forgot string) {
	gone := map[string]bool{}
	cut := strings.HasSuffix(forgot, ",...")
	for _, id := range strings.Split(strings.TrimSuffix(forgot, ",..."), ",") {
		gone[id] = id != ""
	}
	forgotten := func(id string, c *Copy) bool {
		return c != nil && (gone[c.Snapshot] || cut && c.Repository == r.Params.Repository && c.of(id) == id)
	}
	for _, id := range s.From {
		p, err := r.Store.Session(ctx, id)
		if err == nil && !forgotten(id, p.Cold) {
			continue
		}
		if err == nil {
			_, err = r.Store.Change(ctx, id, KindColdForgotten, map[string]any{"snapshot": p.Cold.Snapshot, "with": s.ID},
				func(c *Session) error {
					if !forgotten(id, c.Cold) {
						return errStale
					}
					c.Cold = nil
					return nil
				})
		}
		if err != nil && !errors.Is(err, errStale) {
			r.log().Warn("clearing the cold copy of a session whose volume went on", "session", id, "with", s.ID, "error", err)
		}
	}
}

// said is session-tier's last line. Empty, from a copy only: the volume
// held nothing to keep, and no snapshot was made.
type said struct {
	Copy     string `json:"copy"`
	Snapshot string `json:"snapshot"`
	Empty    bool   `json:"empty"`
	Files    int64  `json:"files"`
	Bytes    int64  `json:"bytes"`
	Forgot   string `json:"forgot"`
	Kept     string `json:"kept"`
}

func parseSaid(last string) (said, error) {
	last = strings.TrimSpace(last)
	if i := strings.LastIndex(last, "\n"); i >= 0 {
		last = last[i+1:]
	}
	var out said
	if err := json.Unmarshal([]byte(last), &out); err != nil || out.Snapshot == "" && !out.Empty || out.Snapshot != "" && out.Empty {
		return said{}, fmt.Errorf("session-tier's last line is not its result: %q", clip(last))
	}
	return out, nil
}

// result reads a Job's end, making it again when it is not there (made
// again, session-tier finds what an earlier try kept).
func (r *Reconciler) result(ctx context.Context, j Job) (JobResult, error) {
	res, err := r.Runner.VolumeJobResult(ctx, j.Name)
	if err != nil {
		return res, err
	}
	if !res.Exists {
		return res, r.Runner.RunOnVolume(ctx, j)
	}
	return res, nil
}

func (r *Reconciler) copyWatch(ctx context.Context, s Session, now time.Time) error {
	l := r.lock(s.ID)
	if !l.TryLock() {
		return nil // Ensure has it
	}
	defer l.Unlock()
	// Read again under the lock: a wake may have abandoned the copy and
	// deleted its Job since the tick read the record, and the Job is not
	// to be made again (review S9).
	s, err := r.Store.Session(ctx, s.ID)
	if err != nil {
		return err
	}
	if s.Tiering == nil || s.Tiering.Op != OpCopy || s.Tier != TierHot {
		return nil
	}
	name := s.Tiering.Ref
	res, gone, err := r.storeResult(ctx, r.copyJob(s, name))
	if err != nil {
		return err
	}
	if gone {
		return r.giveUp(ctx, s, OpCopy, name, name)
	}
	var got said
	switch {
	case !res.Done:
		late, oerr := r.overdue(ctx, s, now, name)
		if late == nil {
			return oerr
		}
		err = late
	case res.Code == 0:
		got, err = parseSaid(res.Last)
	default:
		err = fmt.Errorf("session-tier copy ended with code %d: %s", res.Code, failure(res.Last))
	}
	if err != nil {
		// The tries in a row, the one in flight counted; at ColdToldAt
		// the owner is told, from this event, that the volume cannot
		// leave the node.
		detail := map[string]any{"copy": name, "error": clipReason(err.Error()), "tries": tries(s), "agent": s.Agent, "task": s.Task}
		if s.VolumeBytes > 0 {
			detail["volume_bytes"] = s.VolumeBytes
		}
		_, cerr := r.Store.Change(ctx, s.ID, KindColdFailed, detail,
			expect(OpCopy, name, func(c *Session) error {
				c.Tiering = failed(c.Tiering, now, err.Error())
				return nil
			}))
		return ignoreStale(cerr)
	}
	cp := &Copy{Repository: r.Params.Repository, Snapshot: got.Snapshot, Bytes: got.Bytes, At: now, Empty: got.Empty}
	detail := map[string]any{"copy": copyName(s, name), "snapshot": got.Snapshot, "bytes": got.Bytes, "files": got.Files, "volume": s.Volume, "forgot": got.Forgot}
	if got.Empty {
		// Nothing to keep: nothing in the store, and the volume goes as
		// after a copy that read back.
		detail["empty"] = true
	}
	_, err = r.Store.Change(ctx, s.ID, KindCold, detail,
		expect(OpCopy, name, func(c *Session) error {
			if c.Tier != TierHot || c.Volume != s.Volume {
				return errStale
			}
			c.Tier, c.Cold = TierCold, cp
			c.Tiering = &Tiering{Op: OpDelete, Ref: c.Volume, Started: now}
			c.Volume = ""
			return nil
		}))
	if err != nil {
		return err
	}
	r.forgetFrom(ctx, s, got.Forgot)
	s, err = r.Store.Session(ctx, s.ID)
	if err != nil {
		return err
	}
	return r.deleteOldLocked(ctx, s)
}

// deleteOld deletes the volume a cold copy replaced, unless a pod has it.
func (r *Reconciler) deleteOld(ctx context.Context, s Session) error {
	l := r.lock(s.ID)
	if !l.TryLock() {
		return nil // Ensure has it
	}
	defer l.Unlock()
	s, err := r.Store.Session(ctx, s.ID)
	if err != nil {
		return err
	}
	return r.deleteOldLocked(ctx, s)
}

func (r *Reconciler) deleteOldLocked(ctx context.Context, s Session) error {
	if s.Tiering == nil || s.Tiering.Op != OpDelete || s.Tier != TierCold {
		return nil
	}
	vol := s.Tiering.Ref
	if pod, err := r.Runner.PodOnVolume(ctx, vol); err != nil || pod != "" {
		return err
	}
	detail := map[string]any{"volume": vol}
	if err := r.Runner.DeleteVolume(ctx, vol); errors.Is(err, ErrRefused) {
		// Not labelled a session's: left, the step dropped, on record (review S10).
		_, cerr := r.Store.Change(ctx, s.ID, KindDeleteRefused, map[string]any{"volume": vol, "error": clip(err.Error())},
			expect(OpDelete, vol, func(c *Session) error {
				c.Tiering = nil
				return nil
			}))
		return ignoreStale(cerr)
	} else if errors.Is(err, ErrLeftElsewhere) {
		// A trial's: whoever makes its volumes deletes them.
		detail["left"] = err.Error()
	} else if err != nil {
		return fmt.Errorf("deleting the volume %s: %w", vol, err)
	}
	_, err := r.Store.Change(ctx, s.ID, KindVolumeDeleted, detail,
		expect(OpDelete, vol, func(c *Session) error {
			c.Tiering = nil
			return nil
		}))
	return ignoreStale(err)
}

// ErrNoStore: the dispatcher has no store (Params.Repository empty), and a
// step on it in flight whose Job is not there is given up rather than made
// again (KindGivenUp). A wake that waited for that step fails with it.
var ErrNoStore = errors.New("the dispatcher has no store (DISPATCHER_SESSION_REPOSITORY is not set)")

// storeResult is result for a copy's or a forget's Job, which, with no
// store, is not made again: gone says it is not there, to be given up.
func (r *Reconciler) storeResult(ctx context.Context, j Job) (res JobResult, gone bool, err error) {
	if r.Params.Repository != "" {
		res, err = r.result(ctx, j)
		return res, false, err
	}
	res, err = r.Runner.VolumeJobResult(ctx, j.Name)
	return res, err == nil && !res.Exists, err
}

// giveUp records that s's step op in flight (Tiering.Ref ref), its Job job
// not there, is given up as the dispatcher has no store: the session keeps
// what it had, with nothing in flight. It says so as an error wrapping
// ErrNoStore, for a wake that waited for the step; nil when the step had
// ended meanwhile.
func (r *Reconciler) giveUp(ctx context.Context, s Session, op, ref, job string) error {
	tier, kept := TierHot, "the session stays hot on its volume"
	switch op {
	case OpArchive:
		tier, kept = TierCold, "its cold copy is kept"
	case OpForget:
		tier, kept = TierArchive, "its archive is kept"
	}
	_, err := r.Store.Change(ctx, s.ID, KindGivenUp, map[string]any{"op": op, "job": job, "kept": kept,
		"why": "the dispatcher has no store (DISPATCHER_SESSION_REPOSITORY is not set): the step's Job, not there, is not made again"},
		expect(op, ref, func(c *Session) error {
			if c.Tier != tier {
				return errStale
			}
			t := keepCompacted(c.Tiering)
			if a := archiveOf(c.Tiering); a != "" {
				// The name a try before may have kept it under, for the
				// archive's next try once there is a store (review H2).
				if t == nil {
					t = &Tiering{}
				}
				t.Archive = a
			}
			c.Tiering = t
			return nil
		}))
	if err != nil {
		return ignoreStale(err)
	}
	if op == OpArchive {
		r.dropScratch(ctx, s.ID, namesOf(s).scratch)
	}
	r.log().Info("session tiers: a step whose Job was not there given up, with no store", "session", s.ID, "op", op, "job", job)
	return fmt.Errorf("its %s in flight was given up, not made again, as %w: %s", op, ErrNoStore, kept)
}

// ErrLeftElsewhere: the cluster lets the dispatcher delete no volumes, and
// the installation says its volumes are made, and deleted, elsewhere (a
// trial's check: sessions.volume.madeElsewhere).
var ErrLeftElsewhere = errors.New("left for whoever made it: the cluster lets this dispatcher delete no volumes")

// --- wake of a cold or archived session ---

// restoreFailed begins the LastError of a failed restore.
const restoreFailed = "restore failed: "

// ErrNoCopy: a cold or archived session whose record has no copy.
var ErrNoCopy = errors.New("the session is cold or archived and its record has no copy")

// ErrTurn: a wake's restore waits its turn on the store, on record
// (Params.TierJobs steps run, or a restore asked before it goes first).
// Ensure says so at once, rather than wait for it: the dispatcher starts
// one task at a time. Run starts the restore in its turn; the wake asks
// again.
var ErrTurn = errors.New("its restore waits its turn on the store")

// turnErr is ErrTurn for s, with since when it waits.
func turnErr(s Session) error {
	return fmt.Errorf("%w, since %s", ErrTurn, waitingSince(s, OpRestore).UTC().Format(time.RFC3339))
}

// inFlight says a step that takes away what a wake restores from is
// running: an archive (the cold copy) or a forget (the archive).
func inFlight(s Session) bool {
	return s.Tiering != nil && (s.Tiering.Op == OpArchive && s.Tier == TierCold || s.Tiering.Op == OpForget && s.Tier == TierArchive)
}

// Ensure gives the volume a session is to be woken on: at once for one
// that has its volume, after restoring its copy to a new volume for one
// that is cold or archived. It waits for the restore until ctx ends; the
// restore goes on without it, and Run finishes it. A restore that waits
// its turn on the store is not waited for: Ensure returns ErrTurn at once,
// and Run starts it in its turn. A copy being made of a session that is
// woken is abandoned, and its volume kept.
func (r *Reconciler) Ensure(ctx context.Context, id string) (string, error) {
	l := r.lock(id)
	l.Lock()
	s, err := r.Store.Session(ctx, id)
	if err != nil {
		l.Unlock()
		return "", err
	}
	now := r.now()
	r.markWoken(id, now)
	// An archive in flight forgets the cold copy once it is kept, and a
	// forget in flight the archive: wait for it, and restore from what it
	// leaves (or wake a forgotten session on a new volume).
	for inFlight(s) {
		l.Unlock()
		watch := r.archiveWatch
		if s.Tiering.Op == OpForget {
			watch = r.forgetWatch
		}
		if err := watch(ctx, s, now); err != nil {
			return "", err
		}
		if s, err = r.Store.Session(ctx, id); err != nil {
			return "", err
		}
		if inFlight(s) {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(r.poll()):
			}
		}
		l.Lock()
		if s, err = r.Store.Session(ctx, id); err != nil {
			l.Unlock()
			return "", err
		}
		now = r.now()
	}
	switch {
	case s.Tiering != nil && s.Tiering.Op == OpCopy:
		_, err := r.Store.Change(ctx, id, KindColdAbandoned, map[string]any{"copy": s.Tiering.Ref, "why": "woken"},
			expect(OpCopy, s.Tiering.Ref, func(c *Session) error {
				c.Tiering = keepCompacted(c.Tiering)
				return nil
			}))
		l.Unlock()
		if err != nil {
			return "", err
		}
		// Its Job goes: on a cluster of several nodes, a volume it has
		// attached keeps the woken session's pod from starting elsewhere.
		if err := r.Runner.DeleteJob(ctx, s.Tiering.Ref); err != nil {
			r.log().Warn("ending an abandoned copy's Job", "job", s.Tiering.Ref, "error", err)
			r.noteRefused(ctx, id, "job", s.Tiering.Ref, err)
		}
		return s.Volume, nil
	case s.Tier == TierForgotten:
		// Nothing of it is kept: woken on a new volume, a new conversation
		// under its id, told so.
		vol, err := r.fresh(ctx, s)
		l.Unlock()
		return vol, err
	case s.Tier == TierHot && coldCopyOf(s.Tiering) != "":
		// A try before kept a copy it could not read back: woken, the
		// volume changes, and the next copy is made anew.
		cp := coldCopyOf(s.Tiering)
		_, err := r.Store.Change(ctx, id, KindColdAbandoned, map[string]any{"copy": cp, "why": "woken after a try that kept it"},
			func(c *Session) error {
				if c.Tier != TierHot || coldCopyOf(c.Tiering) != cp {
					return errStale
				}
				c.Tiering.Copy = ""
				return nil
			})
		l.Unlock()
		if err != nil && !errors.Is(err, errStale) {
			return "", err
		}
		return s.Volume, nil
	case s.Tier != TierCold && s.Tier != TierArchive:
		l.Unlock()
		return s.Volume, nil
	case s.Tiering != nil && s.Tiering.Op == OpDelete:
		// Copied, and its volume not yet deleted: woken on that volume.
		vol := s.Tiering.Ref
		_, err := r.Store.Change(ctx, id, KindRestored, map[string]any{"volume": vol, "from": "the volume the copy was made of, not yet deleted"},
			expect(OpDelete, vol, func(c *Session) error {
				c.Tier, c.Volume, c.Tiering = TierHot, vol, nil
				return nil
			}))
		l.Unlock()
		if err != nil {
			return "", err
		}
		return vol, nil
	case s.Tiering != nil && s.Tiering.Op == OpNone && strings.HasPrefix(s.Tiering.LastError, restoreFailed) &&
		now.Before(s.Tiering.Started.Add(backoff(s.Tiering.Tries))):
		// A restore that failed is not tried again at every wake: each
		// try makes a volume.
		l.Unlock()
		return "", fmt.Errorf("the %s, and is tried again from %s", s.Tiering.LastError,
			s.Tiering.Started.Add(backoff(s.Tiering.Tries)).UTC().Format(time.RFC3339))
	case restoreWanted(s):
		// Asked for at an earlier wake, it waits its turn, on record: Run
		// starts it. Said at once, with no other session's record read.
		l.Unlock()
		return "", turnErr(s)
	case s.Tiering == nil || s.Tiering.Op != OpRestore:
		// In its turn on the store, a restore before any other step; past
		// the places, it waits, on record, and Run starts it in its turn.
		if err := r.restoreAsked(ctx, s, now); err != nil {
			l.Unlock()
			return "", err
		}
	}
	l.Unlock()
	for {
		s, err := r.Store.Session(ctx, id)
		if err != nil {
			return "", err
		}
		if s.Tier != TierCold && s.Tier != TierArchive {
			return s.Volume, nil
		}
		switch {
		case s.Tiering != nil && s.Tiering.Op == OpRestore:
			if vol, done, err := r.restoreWatch(ctx, s); err != nil || done {
				return vol, err
			}
		case restoreWanted(s):
			return "", turnErr(s)
		default:
			why := "the restore failed"
			if s.Tiering != nil && s.Tiering.LastError != "" {
				why = s.Tiering.LastError
			}
			return "", errors.New(why)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(r.poll()):
		}
	}
}

func (r *Reconciler) poll() time.Duration {
	if r.Params.Poll > 0 {
		return r.Params.Poll
	}
	return 2 * time.Second
}

// restoreFrom is the copy a cold or archived session comes back from.
func restoreFrom(s Session) *Copy {
	if s.Tier == TierArchive {
		return s.Archive
	}
	return s.Cold
}

// restoreAsked starts a wake's restore in its turn, or records that it
// waits; the caller holds the session's lock.
func (r *Reconciler) restoreAsked(ctx context.Context, s Session, now time.Time) error {
	from := restoreFrom(s)
	if from == nil || from.Snapshot == "" && !from.Empty {
		return ErrNoCopy
	}
	if from.Empty {
		// Nothing in the store: a new, empty volume, with no turn on it.
		return r.restoreStart(ctx, s, now)
	}
	r.slots.Lock()
	defer r.slots.Unlock()
	ss, err := r.sessions(ctx)
	if err != nil {
		return err
	}
	return r.restoreTurn(ctx, s, now, newTurns(ss, r.limit()))
}

// restoreTurn starts s's restore if q lets it, else records that it waits.
// The caller holds the session's lock and Reconciler.slots.
func (r *Reconciler) restoreTurn(ctx context.Context, s Session, now time.Time, q *turns) error {
	if ok, why := q.may(s, OpRestore, now); !ok {
		return r.wait(ctx, s, OpRestore, why, q, now)
	}
	if err := r.restoreStart(ctx, s, now); err != nil {
		return err
	}
	q.took(s)
	return nil
}

func (r *Reconciler) restoreStart(ctx context.Context, s Session, now time.Time) error {
	from := restoreFrom(s)
	if from == nil || from.Snapshot == "" && !from.Empty {
		return ErrNoCopy
	}
	vol, err := r.Runner.NewVolume(ctx, s.ID)
	if err != nil {
		// A restore that waited its turn is let go of: a volume that cannot
		// be made is not to hold the store's other steps. The next wake asks
		// again.
		if restoreWanted(s) {
			_, cerr := r.Store.Change(ctx, s.ID, KindRestoreFailed, map[string]any{"error": clip("a new volume: " + err.Error())},
				func(c *Session) error {
					if !restoreWanted(*c) {
						return errStale
					}
					c.Tiering.Wait, c.Tiering.Waiting = "", time.Time{}
					return nil
				})
			err = errors.Join(err, ignoreStale(cerr))
		}
		return fmt.Errorf("a new volume: %w", err)
	}
	if from.Empty {
		return r.restoredEmpty(ctx, s, vol)
	}
	_, err = r.Store.Change(ctx, s.ID, KindRestoring, map[string]any{"volume": vol, "snapshot": from.Snapshot, "tier": s.Tier},
		func(c *Session) error {
			if c.Tier != s.Tier || (c.Tiering != nil && c.Tiering.Op != OpNone) {
				return errStale
			}
			c.Tiering = &Tiering{Op: OpRestore, Ref: vol, Started: now, Tries: tries(*c) + 1, Archive: archiveOf(c.Tiering)}
			return nil
		})
	if err != nil {
		if derr := r.Runner.DeleteVolume(ctx, vol); derr != nil {
			r.noteRefused(ctx, s.ID, "volume", vol, derr)
		}
		return err
	}
	return r.Runner.RunOnVolume(ctx, r.restoreJob(s, vol, now))
}

// restoredEmpty puts a session whose cold copy is empty on the new volume
// vol, as restored: nothing of it is in the store, and no Job runs.
func (r *Reconciler) restoredEmpty(ctx context.Context, s Session, vol string) error {
	_, err := r.Store.Change(ctx, s.ID, KindRestored, map[string]any{"volume": vol, "empty": true, "tier": s.Tier,
		"from": "its cold copy was empty: a new, empty volume"},
		func(c *Session) error {
			if c.Tier != s.Tier || c.Tier != TierCold || c.Cold == nil || !c.Cold.Empty || (c.Tiering != nil && c.Tiering.Op != OpNone) {
				return errStale
			}
			c.Tier, c.Volume, c.Tiering = TierHot, vol, keepCompacted(c.Tiering)
			return nil
		})
	if err != nil {
		if derr := r.Runner.DeleteVolume(ctx, vol); derr != nil {
			r.noteRefused(ctx, s.ID, "volume", vol, derr)
		}
	}
	return err
}

func (r *Reconciler) restoreJob(s Session, vol string, started time.Time) Job {
	snap := ""
	if from := restoreFrom(s); from != nil {
		snap = from.Snapshot
	}
	// A copy of another session's (the session before, whose volume
	// went cold) is selected by that session's tag.
	return Job{Name: opName(OpRestore, s.ID, started), Session: s.ID, Volume: vol,
		Command: []string{"session-tier", "restore", restoreFrom(s).of(s.ID), snap, "/session"}}
}

// restoreWatch finishes a restore that has ended: the session hot on its
// new volume, or the volume deleted and the failure kept.
func (r *Reconciler) restoreWatch(ctx context.Context, s Session) (string, bool, error) {
	vol := s.Tiering.Ref
	job := r.restoreJob(s, vol, s.Tiering.Started)
	res, err := r.result(ctx, job)
	if err != nil {
		return "", false, err
	}
	now := r.now()
	switch {
	case !res.Done:
		late, oerr := r.overdue(ctx, s, now, job.Name)
		if late == nil {
			return "", false, oerr
		}
		err = late
	case res.Code == 0:
		got, perr := parseSaid(res.Last)
		if perr == nil {
			_, err := r.Store.Change(ctx, s.ID, KindRestored, map[string]any{"volume": vol, "snapshot": got.Snapshot, "bytes": got.Bytes, "files": got.Files, "tier": s.Tier},
				expect(OpRestore, vol, func(c *Session) error {
					if c.Tier == TierArchive {
						// What the archive kept is put back by its next pod,
						// which tells the session what it dropped.
						c.RestoredFrom, c.RestoredCopy = TierArchive, c.Archive
					}
					c.Tier, c.Volume, c.Tiering = TierHot, vol, nil
					return nil
				}))
			if err != nil {
				return "", false, err
			}
			return vol, true, nil
		}
		err = perr
	default:
		err = fmt.Errorf("session-tier restore ended with code %d: %s", res.Code, failure(res.Last))
	}
	if derr := r.Runner.DeleteVolume(ctx, vol); derr != nil {
		r.log().Warn("deleting a volume a restore failed on", "volume", vol, "error", derr)
		r.noteRefused(ctx, s.ID, "volume", vol, derr)
	}
	_, cerr := r.Store.Change(ctx, s.ID, KindRestoreFailed, map[string]any{"volume": vol, "error": clipReason(err.Error())},
		expect(OpRestore, vol, func(c *Session) error {
			c.Tiering = failed(c.Tiering, now, restoreFailed+err.Error())
			return nil
		}))
	return "", true, errors.Join(err, ignoreStale(cerr))
}

// --- archive ---

// The archive is three Jobs, one after the other, on a scratch volume of
// its own (review M1): the fetch restores the cold copy there and the keep
// keeps what was reduced, both with the store's credentials; between them
// the reduce reads the session's own repositories in a pod of its own,
// made from a bare template: no credential, no account token, no network
// (a policy denies it all), no label the proxy or the store's identity
// admits. The scratch volume goes when the archive is kept or fails.
//
// The Jobs are named for the try (Ref); the archive is kept under the name
// of the first try (Tiering.Archive), so a try after one whose result was
// lost finds the archive kept, the cold copy forgotten (review H2).
type archiveNames struct{ fetch, reduce, keep, scratch, copy string }

func namesOf(s Session) archiveNames {
	keep := s.Tiering.Ref
	cp := s.Tiering.Archive
	if cp == "" {
		cp = keep
	}
	return archiveNames{fetch: keep + "-fetch", reduce: keep + "-reduce", keep: keep, copy: cp,
		scratch: fmt.Sprintf("session-%s-scratch-%d", s.ID, s.Tiering.Started.Unix())}
}

func (r *Reconciler) archiveJobs(s Session) (fetch, reduce, keep Job) {
	n := namesOf(s)
	env := map[string]string{}
	if s.Record != nil {
		b, err := json.Marshal(s.Record)
		if err == nil && len(b) > 64<<10 {
			// Too large for a variable: who it was, and where the rest is.
			b, err = json.Marshal(map[string]any{"session": map[string]string{"id": s.ID, "agent": s.Agent, "task": s.Task},
				"note": fmt.Sprintf("the record was %d bytes, too many to pass to the archive's Job; the dispatcher's log holds it", len(b))})
		}
		if err == nil {
			env["SESSION_RECORD"] = string(b)
		}
	}
	snap := ""
	if s.Cold != nil {
		snap = s.Cold.Snapshot
	}
	fetch = Job{Name: n.fetch, Session: s.ID, Scratch: n.scratch, Command: []string{"session-tier", "archive-fetch", s.ID, snap, n.copy}}
	reduce = Job{Name: n.reduce, Session: s.ID, WorkAgent: s.Agent, Scratch: n.scratch, Bare: true, Command: []string{"session-tier", "archive-reduce"}}
	keep = Job{Name: n.keep, Session: s.ID, Scratch: n.scratch, Env: fromEnv(s, env), Command: []string{"session-tier", "archive", s.ID, snap, n.copy}}
	return fetch, reduce, keep
}

func (r *Reconciler) archiveStart(ctx context.Context, s Session, now time.Time, q *turns) error {
	if ok, why := q.may(s, OpArchive, now); !ok {
		return r.wait(ctx, s, OpArchive, why, q, now)
	}
	name := opName(OpArchive, s.ID, now)
	cp := archiveOf(s.Tiering)
	if cp == "" {
		cp = name
	}
	s, err := r.Store.Change(ctx, s.ID, KindArchiving, map[string]any{"from": s.Cold.Snapshot, "copy": cp, "job": name},
		func(c *Session) error {
			if c.Tier != TierCold || Due(*c, now, r.Params) != OpArchive || archiveOf(c.Tiering) != archiveOf(s.Tiering) {
				return errStale
			}
			c.Tiering = &Tiering{Op: OpArchive, Ref: name, Started: now, Tries: tries(*c) + 1, Archive: cp}
			return nil
		})
	if err != nil {
		return err
	}
	q.took(s)
	return r.archiveWatch(ctx, s, now)
}

// archiveWatch takes an archive in flight one step: the next Job made once
// the one before it succeeded, the end recorded once the keep has ended.
func (r *Reconciler) archiveWatch(ctx context.Context, s Session, now time.Time) error {
	if s.Tier != TierCold || s.Tiering == nil || s.Tiering.Op != OpArchive {
		return nil
	}
	name := s.Tiering.Ref
	fetch, reduce, keep := r.archiveJobs(s)
	next := func(j Job) error {
		if r.Params.Repository == "" {
			// With no store, no Job of the archive is made (again).
			return r.giveUp(ctx, s, OpArchive, name, j.Name)
		}
		if err := r.Runner.NewScratch(ctx, s.ID, j.Scratch); err != nil {
			return fmt.Errorf("the archive's scratch volume: %w", err)
		}
		return r.Runner.RunOnVolume(ctx, j)
	}
	// Whichever Job runs past the bound is ended, and the archive failed.
	running := func(j Job) error {
		late, err := r.overdue(ctx, s, now, j.Name)
		if late == nil {
			return err
		}
		return r.archiveFailed(ctx, s, now, late)
	}
	res, err := r.Runner.VolumeJobResult(ctx, keep.Name)
	if err != nil {
		return err
	}
	if !res.Exists {
		// The keep is not made yet: which step is next.
		rr, err := r.Runner.VolumeJobResult(ctx, reduce.Name)
		if err != nil {
			return err
		}
		if !rr.Exists {
			fr, err := r.Runner.VolumeJobResult(ctx, fetch.Name)
			switch {
			case err != nil:
				return err
			case !fr.Exists:
				return next(fetch)
			case !fr.Done:
				return running(fetch)
			case fr.Code != 0:
				return r.archiveFailed(ctx, s, now, fmt.Errorf("session-tier archive-fetch ended with code %d: %s", fr.Code, failure(fr.Last)))
			}
			return next(reduce)
		}
		switch {
		case !rr.Done:
			return running(reduce)
		case rr.Code != 0:
			return r.archiveFailed(ctx, s, now, fmt.Errorf("session-tier archive-reduce ended with code %d: %s", rr.Code, failure(rr.Last)))
		}
		return next(keep)
	}
	if !res.Done {
		return running(keep)
	}
	var got said
	if res.Code == 0 {
		got, err = parseSaid(res.Last)
	} else {
		err = fmt.Errorf("session-tier archive ended with code %d: %s", res.Code, failure(res.Last))
	}
	if err != nil {
		return r.archiveFailed(ctx, s, now, err)
	}
	cp := &Copy{Repository: r.Params.Repository, Snapshot: got.Snapshot, Bytes: got.Bytes, At: now, Kept: got.Kept}
	_, err = r.Store.Change(ctx, s.ID, KindArchived, map[string]any{"copy": namesOf(s).copy, "snapshot": got.Snapshot, "bytes": got.Bytes, "kept": got.Kept, "forgot": got.Forgot},
		expect(OpArchive, name, func(c *Session) error {
			if c.Tier != TierCold {
				return errStale
			}
			c.Tier, c.Archive, c.Cold, c.Tiering = TierArchive, cp, nil, nil
			return nil
		}))
	if err != nil {
		return err
	}
	r.forgetFrom(ctx, s, got.Forgot)
	r.dropScratch(ctx, s.ID, keep.Scratch)
	return nil
}

func (r *Reconciler) archiveFailed(ctx context.Context, s Session, now time.Time, err error) error {
	name := s.Tiering.Ref
	_, cerr := r.Store.Change(ctx, s.ID, KindArchiveFailed, map[string]any{"copy": name, "error": clipReason(err.Error())},
		expect(OpArchive, name, func(c *Session) error {
			c.Tiering = failed(c.Tiering, now, err.Error())
			return nil
		}))
	if cerr == nil {
		r.dropScratch(ctx, s.ID, namesOf(s).scratch)
	}
	return ignoreStale(cerr)
}

// dropScratch deletes an archive's scratch volume, and with it the ended
// Jobs on it; what is left the sweep finds.
func (r *Reconciler) dropScratch(ctx context.Context, id, vol string) {
	if err := r.Runner.DeleteVolume(ctx, vol); err != nil {
		r.log().Warn("deleting an archive's scratch volume", "volume", vol, "error", err)
		r.noteRefused(ctx, id, "volume", vol, err)
	}
}

func ignoreStale(err error) error {
	if errors.Is(err, errStale) {
		return nil
	}
	return err
}

// noteRefused puts on record a delete the runner refused, as the object is
// not labelled a session's (review S10); other errors are only logged.
func (r *Reconciler) noteRefused(ctx context.Context, id, what, name string, err error) {
	if !errors.Is(err, ErrRefused) {
		return
	}
	if nerr := r.Store.Note(ctx, id, KindDeleteRefused, map[string]any{what: name, "error": clip(err.Error())}); nerr != nil {
		r.log().Warn("recording a refused delete", what, name, "error", nerr)
	}
}

// --- leftovers ---

const (
	// sweepEvery is how often Run looks for leftovers.
	sweepEvery = 10 * time.Minute
	// LeftoverAge is how old a volume or Job no record names must be to be
	// swept: older than any step takes from making one to naming it.
	LeftoverAge = time.Hour
)

// Sweep deletes the session volumes and volume Jobs that no session's
// record names and that are older than LeftoverAge, each on record (review
// S9): a volume made by a step that stopped before its record named it (a
// first start's, a restore's), a Job made again for a step a wake had
// abandoned. The objects are listed before the records are read, so one a
// record names by then is kept; the runner deletes only what is labelled
// a session's, and no volume a pod mounts.
func (r *Reconciler) Sweep(ctx context.Context) error {
	objs, err := r.Runner.Objects(ctx)
	if err != nil || len(objs) == 0 {
		return err
	}
	named := map[string]bool{}
	// One read of every session (no tier): one that moves between tiers
	// while it is read is still named.
	ss, err := r.Store.Sessions(ctx, "")
	if err != nil {
		return fmt.Errorf("sweep: %w", err)
	}
	for _, s := range ss {
		named[ObjectVolume+"/"+s.Volume] = true
		if t := s.Tiering; t != nil {
			switch t.Op {
			case OpDelete, OpRestore:
				named[ObjectVolume+"/"+t.Ref] = true
			}
			switch t.Op {
			case OpArchive:
				n := namesOf(s)
				for _, j := range []string{n.fetch, n.reduce, n.keep} {
					named[ObjectJob+"/"+j] = true
				}
				named[ObjectVolume+"/"+n.scratch] = true
			case OpCopy:
				named[ObjectJob+"/"+t.Ref] = true
			case OpRestore:
				named[ObjectJob+"/"+opName(OpRestore, s.ID, t.Started)] = true
			case OpForget:
				named[ObjectJob+"/"+t.Ref] = true
			}
		}
	}
	now := r.now()
	var errs []error
	for _, o := range objs {
		if o.Name == "" || named[o.Kind+"/"+o.Name] || now.Sub(o.Created) < LeftoverAge {
			continue
		}
		switch o.Kind {
		case ObjectVolume:
			if pod, err := r.Runner.PodOnVolume(ctx, o.Name); err != nil || pod != "" {
				errs = append(errs, err)
				continue
			}
			err = r.Runner.DeleteVolume(ctx, o.Name)
		case ObjectJob:
			err = r.Runner.DeleteJob(ctx, o.Name)
		default:
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("sweeping the %s %s: %w", o.Kind, o.Name, err))
			r.noteRefused(ctx, o.Session, o.Kind, o.Name, err)
			continue
		}
		if err := r.Store.Note(ctx, o.Session, KindSwept, map[string]any{o.Kind: o.Name, "created": o.Created,
			"why": "no record names it, and it is older than " + LeftoverAge.String()}); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// --- forgetting ---

// forgetStart forgets an archive past its age (sessions.archiveDays) from
// the store: session-tier forget, which forgets only the snapshot the
// record names when it is this session's archive (host sessions, tags
// session, copy and tier=archive), refusing anything else.
func (r *Reconciler) forgetStart(ctx context.Context, s Session, now time.Time, q *turns) error {
	if ok, why := q.may(s, OpForget, now); !ok {
		return r.wait(ctx, s, OpForget, why, q, now)
	}
	name := opName(OpForget, s.ID, now)
	s, err := r.Store.Change(ctx, s.ID, KindForgetting, map[string]any{"snapshot": s.Archive.Snapshot, "job": name, "made": s.Archive.At},
		func(c *Session) error {
			if c.Tier != TierArchive || Due(*c, now, r.Params) != OpForget {
				return errStale
			}
			c.Tiering = &Tiering{Op: OpForget, Ref: name, Started: now, Tries: tries(*c) + 1}
			return nil
		})
	if err != nil {
		return err
	}
	q.took(s)
	return r.Runner.RunOnVolume(ctx, r.forgetJob(s))
}

func (r *Reconciler) forgetJob(s Session) Job {
	return Job{Name: s.Tiering.Ref, Session: s.ID, Command: []string{"session-tier", "forget", s.ID, s.Archive.Snapshot}}
}

// forgetWatch records a forget that has ended: the session forgotten,
// its record kept, or the failure kept and tried again later.
func (r *Reconciler) forgetWatch(ctx context.Context, s Session, now time.Time) error {
	if s.Tier != TierArchive || s.Tiering == nil || s.Tiering.Op != OpForget || s.Archive == nil {
		return nil
	}
	name := s.Tiering.Ref
	res, gone, err := r.storeResult(ctx, r.forgetJob(s))
	if err != nil {
		return err
	}
	if gone {
		return r.giveUp(ctx, s, OpForget, name, name)
	}
	switch {
	case !res.Done:
		late, oerr := r.overdue(ctx, s, now, name)
		if late == nil {
			return oerr
		}
		err = late
	case res.Code == 0:
		var got said
		if got, err = parseSaid(res.Last); err == nil {
			if got.Forgot == "" {
				// Forgotten by a try before, or never in the store as named.
				r.log().Warn("the archive to forget was not in the store", "session", s.ID, "snapshot", s.Archive.Snapshot, "job", name)
			}
			_, err = r.Store.Change(ctx, s.ID, KindForgotten, map[string]any{"snapshot": got.Snapshot, "forgot": got.Forgot, "job": name},
				expect(OpForget, name, func(c *Session) error {
					if c.Tier != TierArchive || c.Archive == nil {
						return errStale
					}
					a := *c.Archive
					a.Forgotten = now
					c.Tier, c.Archive, c.Tiering = TierForgotten, &a, nil
					return nil
				}))
			return ignoreStale(err)
		}
	default:
		err = fmt.Errorf("session-tier forget ended with code %d: %s", res.Code, failure(res.Last))
	}
	_, cerr := r.Store.Change(ctx, s.ID, KindForgetFailed, map[string]any{"job": name, "error": clipReason(err.Error())},
		expect(OpForget, name, func(c *Session) error {
			c.Tiering = failed(c.Tiering, now, err.Error())
			return nil
		}))
	return ignoreStale(cerr)
}

// fresh gives a forgotten session a new, empty volume to be woken on.
func (r *Reconciler) fresh(ctx context.Context, s Session) (string, error) {
	vol, err := r.Runner.NewVolume(ctx, s.ID)
	if err != nil {
		return "", fmt.Errorf("a new volume: %w", err)
	}
	// Nothing of the volume was kept: the conversation its harness chose
	// (Codex's, under the volume's home) is not on the new one, and the
	// session's next first turn begins another, the one case where a
	// session has a second conversation (ADR 0148, decision 8). It is
	// cleared here, where that is so, whichever came first, the
	// follow-up that wakes it or the forget (a follow-up recorded while
	// the forget was in flight found the archive). The last request and
	// prompt were the lost conversation's: cleared with it, so that no
	// compaction is asked for a conversation that has not begun.
	detail := map[string]any{"volume": vol, "why": "its archive was forgotten; nothing of it is kept"}
	_, err = r.Store.Change(ctx, s.ID, KindFresh, detail,
		func(c *Session) error {
			if c.Tier != TierForgotten {
				return errStale
			}
			c.Tier, c.Volume, c.Tiering = TierHot, vol, nil
			c.RestoredFrom, c.RestoredCopy = TierForgotten, c.Archive
			delete(detail, "conversation_cleared")
			if c.HarnessConversation != "" {
				detail["conversation_cleared"] = c.HarnessConversation
				c.HarnessConversation, c.LastRequest, c.PromptTokens = "", time.Time{}, 0
			}
			return nil
		})
	if err != nil {
		if derr := r.Runner.DeleteVolume(ctx, vol); derr != nil {
			r.noteRefused(ctx, s.ID, "volume", vol, derr)
		}
		return "", err
	}
	return vol, nil
}
