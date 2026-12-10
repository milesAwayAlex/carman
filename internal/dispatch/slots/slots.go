// Package slots keeps the node's build slots (ADR new-build-slots): a
// heavy command (a build, a type check, a test suite) takes one of a few
// slots for its node before it runs, waits while none is free, and gives
// it back when it ends. The dispatcher holds them as leases that its
// holder renews; a lease not renewed within its time lapses, so a pod
// that is killed frees its slot within that time. Every grant, give, lapse
// and wait given up is an event in the dispatcher's log (slot.*).
//
// In mode record the slots are counted and nothing waits: each command
// runs at once, and its end records how long it would have waited.
package slots

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"carman/internal/dispatch"
)

// The events. Each one's subject is the lease.
const (
	Prefix = "slot."
	// TypeTaken: a lease was given a slot. waited_ms is how long it had
	// waited from its asking; in mode record (mode "record") it waited
	// for nothing, and running is how many heavy commands ran on its node
	// with it.
	TypeTaken = "slot.taken"
	// TypeGiven: a holder gave its slot back as its command ended:
	// held_ms, exit, waited_ms, and in mode record would_wait_ms.
	TypeGiven = "slot.given"
	// TypeLeft: a waiter gave up before it had a slot (its command was
	// interrupted, and not run again while its place was kept).
	TypeLeft = "slot.left"
	// TypeLapsed: a lease was not renewed in time: its process or pod
	// went.
	TypeLapsed = "slot.lapsed"
	// TypeOverheld: a holder has held its slot past the longest hold. It
	// keeps it while it renews; this is said once.
	TypeOverheld = "slot.overheld"
	// TypeUnslotted: a heavy command ran without a slot because the
	// dispatcher did not answer; said by its wrapper afterwards, where it
	// could.
	TypeUnslotted = "slot.unslotted"
	// TypeMode: the owner set the slots' mode (or took his setting away:
	// the installation's own applies again).
	TypeMode = "slot.mode"
)

// Types are the events a summary is made of.
var Types = []string{TypeTaken, TypeGiven, TypeLeft, TypeLapsed, TypeOverheld, TypeUnslotted}

// The states of a lease.
const (
	Waiting = "waiting"
	Held    = "held"
)

// The modes: off, no slots (every command runs at once, nothing asked
// is kept); record, slots counted and waits recorded, nothing waits; on,
// a heavy command waits for its slot.
const (
	ModeOff    = "off"
	ModeRecord = "record"
	ModeOn     = "on"
)

// ValidMode says whether m is one of the modes.
func ValidMode(m string) bool { return m == ModeOff || m == ModeRecord || m == ModeOn }

var (
	ErrInvalid   = dispatch.ErrInvalid
	ErrForbidden = errors.New("not allowed")
	// ErrLost: no such lease: it was given back or lapsed.
	ErrLost = fmt.Errorf("%w: no such lease (given back, or lapsed)", dispatch.ErrNotFound)
	// ErrOff: the slots are off (mode off): a command runs at once.
	ErrOff = fmt.Errorf("%w: "+OffWords, dispatch.ErrNotFound)
)

// OffWords are in the refusal of a lease's renewal with the slots off,
// by which its wrapper tells it from a lease lost.
const OffWords = "the build slots are off here (mode off)"

// Lease is a holder's place: waiting for a slot, or holding one.
type Lease struct {
	ID    string `json:"id"`
	State string `json:"state"`
	// Seq orders leases asked at the same time: the order they were asked.
	Seq int64 `json:"seq"`
	// Node is the node the holder's pod runs on: slots are counted per
	// node. Empty where the pod did not say.
	Node    string `json:"node,omitempty"`
	Agent   string `json:"agent"`
	Pod     string `json:"pod"`
	PodUID  string `json:"pod_uid,omitempty"`
	Session string `json:"session,omitempty"`
	// What is the command as its wrapper matched it ("pnpm run build",
	// "go test ./..."), not its whole line.
	What    string    `json:"what"`
	Asked   time.Time `json:"asked"`
	Taken   time.Time `json:"taken,omitzero"`
	Renewed time.Time `json:"renewed"`
	Expires time.Time `json:"expires"`
	// Left: its waiter was stopped while it waited. The place is kept
	// until Expires for the same command of the same session and pod,
	// and given no slot meanwhile.
	Left time.Time `json:"left,omitzero"`
	// Overheld: when it was first found holding past the longest hold.
	Overheld time.Time `json:"overheld,omitzero"`
	// Record: given in mode record, at once. Behind are the leases that
	// held its node's slots when it asked, of which Need had to end
	// before it would have had a slot; WouldWaitMS is how long that took
	// (0: it would not have waited).
	Record      bool     `json:"record,omitempty"`
	Behind      []string `json:"behind,omitempty"`
	Need        int      `json:"need,omitempty"`
	WouldWaitMS *int64   `json:"would_wait_ms,omitempty"`
}

// Config is how many slots, and how leases are kept.
type Config struct {
	// Slots is how many heavy commands may run at once on a node.
	Slots int
	// Lease is how long a lease lives without being renewed.
	Lease time.Duration
	// MaxHold is how long a hold is before it is recorded as too long
	// (slot.overheld) and shown; zero: never.
	MaxHold time.Duration
	// Mode is the mode where the owner has set none; empty: on.
	Mode string
	// Keep is how long a waiter stopped while it waits keeps its place
	// for the same command run again; zero: DefaultKeep.
	Keep time.Duration
}

// DefaultLease: a killed pod's slot is free within a minute and a half.
// A dispatcher's own outage does not count against it (Service.heard).
const DefaultLease = 90 * time.Second

// DefaultKeep is how long a stopped waiter's place is kept.
const DefaultKeep = time.Minute

func (c Config) lease() time.Duration {
	if c.Lease <= 0 {
		return DefaultLease
	}
	return c.Lease
}

func (c Config) keep() time.Duration {
	if c.Keep <= 0 {
		return DefaultKeep
	}
	return c.Keep
}

func (c Config) mode() string {
	if ValidMode(c.Mode) {
		return c.Mode
	}
	return ModeOn
}

// Poll is how often a waiter asks again.
const Poll = 3 * time.Second

// Fresh is how lately a waiter must have asked to be given a slot: one
// that has not asked for three polls is gone or stopped, and is passed
// over (it keeps its place until its lease lapses).
const Fresh = 3 * Poll

// Renew is how often a holder renews its lease: six times in its life.
func (c Config) Renew() time.Duration { return c.lease() / 6 }

// gap is how long the dispatcher may go without a call before it counts
// itself as not heard from: no lease lapses for a lease's life after.
func (c Config) gap() time.Duration { return 2 * c.Renew() }

// Holder is who asks: an agent's pod, as the dispatcher knows it by the
// pod's own token.
type Holder struct {
	Agent, Pod, PodUID string
	// Session is the lifecycle session the pod was made for, by its
	// labels; empty in a standing pod.
	Session string
}

// Ask is a request for a slot, or, with ID, a waiter asking again or a
// holder renewing its lease.
type Ask struct {
	ID   string `json:"id,omitempty"`
	What string `json:"what,omitempty"`
	// Session is the harness's session the command runs in, as the
	// wrapper's environment says; the pod's own label comes first.
	Session string `json:"session,omitempty"`
	Node    string `json:"node,omitempty"`
}

// Answer is where a lease stands.
type Answer struct {
	ID    string `json:"id"`
	State string `json:"state"`
	// Mode is the slots' mode: in record the lease holds at once.
	Mode string `json:"mode,omitempty"`
	// Ahead is how many wait before it, on its node.
	Ahead int `json:"ahead,omitempty"`
	Slots int `json:"slots"`
	// Holding are the leases that hold its node's slots.
	Holding []Lease `json:"holding,omitempty"`
	// Again is how long until it should ask again (a waiter) or renew
	// (a holder), in milliseconds.
	AgainMS int64 `json:"again_ms"`
	// LeaseMS is how long a lease lives unrenewed.
	LeaseMS int64 `json:"lease_ms"`
	// KeepMS is how long a waiter's place is kept after it is stopped.
	KeepMS int64 `json:"keep_ms,omitempty"`
	// Resumed: the place was one kept for this command (asked again).
	Resumed bool `json:"resumed,omitempty"`
	// Overheld: it has held past the longest hold (MaxHoldMS); it keeps
	// its slot while it renews.
	Overheld  bool  `json:"overheld,omitempty"`
	MaxHoldMS int64 `json:"max_hold_ms,omitempty"`
}

// View is every lease that lives, for whoever reads.
type View struct {
	Slots     int   `json:"slots"`
	LeaseMS   int64 `json:"lease_ms"`
	MaxHoldMS int64 `json:"max_hold_ms,omitempty"`
	// Mode is the mode now; ModeSet whether the owner set it (else it is
	// the installation's).
	Mode    string    `json:"mode,omitempty"`
	ModeSet bool      `json:"mode_set,omitempty"`
	Leases  []Lease   `json:"leases"`
	Now     time.Time `json:"now"`
}

// Count is how many leases hold a slot, and how many wait.
func (v View) Count() (held, waiting int) {
	for _, l := range v.Leases {
		if l.State == Held {
			held++
		} else {
			waiting++
		}
	}
	return held, waiting
}

// Store keeps the leases, each change written with its events in one
// transaction.
type Store interface {
	Update(ctx context.Context, fn func(Tx) error) error
	// Leases are every lease, oldest asked first.
	Leases(ctx context.Context) ([]Lease, time.Time, error)
	// Touch renews pod's lease id (renewed now, expires a lease from
	// now) by itself, outside the store's write lock, and returns every
	// lease after it, and the store's clock; touched is false where pod
	// has no such lease.
	Touch(ctx context.Context, id, pod string, lease time.Duration) (leases []Lease, now time.Time, touched bool, err error)
	// Mode is the mode the owner set: empty where none.
	Mode(ctx context.Context) (string, error)
	// Records are the events of Types since a time, oldest first.
	Records(ctx context.Context, since time.Time) ([]dispatch.Event, error)
}

// Tx is a transaction of the Store.
type Tx interface {
	// Leases are every lease, oldest asked first, locked.
	Leases() ([]Lease, error)
	Put(l Lease) error
	Delete(id string) error
	// SetMode sets the owner's mode; empty takes it away.
	SetMode(mode string) error
	// Append adds an event to the log unless its ID is there.
	Append(e dispatch.Event) error
	// Now is the transaction's clock.
	Now() time.Time
}

// Service keeps the slots.
type Service struct {
	Store  Store
	Config Config
	// Locked counts the calls that took the store's write lock; Light
	// those that renewed a lease without it.
	Locked, Light atomic.Int64

	mu sync.Mutex
	// last is the latest call's time, up when calls began again after a
	// gap (or the process started): the dispatcher was not heard from
	// before up, and no lease lapses for not being renewed then.
	last, up time.Time
	modeAt   time.Time
	modeVal  string
	modeSet  bool
}

// Record is the data of a slot.* event.
type Record struct {
	Lease    string `json:"lease,omitempty"`
	Node     string `json:"node,omitempty"`
	Agent    string `json:"agent,omitempty"`
	Pod      string `json:"pod,omitempty"`
	Session  string `json:"session,omitempty"`
	What     string `json:"what,omitempty"`
	State    string `json:"state,omitempty"`
	WaitedMS int64  `json:"waited_ms,omitempty"`
	HeldMS   int64  `json:"held_ms,omitempty"`
	Exit     *int   `json:"exit,omitempty"`
	Why      string `json:"why,omitempty"`
	RanMS    int64  `json:"ran_ms,omitempty"`
	// Mode is "record" for a lease given in mode record; Running how many
	// heavy commands ran on its node with it as it began; WouldWaitMS how
	// long it would have waited for a slot (AtLeast: its command ended
	// first, so at least that). Of slot.mode, the mode set.
	Mode        string `json:"mode,omitempty"`
	Running     int    `json:"running,omitempty"`
	WouldWaitMS *int64 `json:"would_wait_ms,omitempty"`
	AtLeast     bool   `json:"at_least,omitempty"`
	// By is who set the mode.
	By string `json:"by,omitempty"`
}

func record(l Lease) Record {
	r := Record{Lease: l.ID, Node: l.Node, Agent: l.Agent, Pod: l.Pod, Session: l.Session, What: l.What}
	if l.Record {
		r.Mode = ModeRecord
	}
	return r
}

// ended is a lease's record as it ends at now, held or waiting.
func ended(l Lease, now time.Time) Record {
	r := record(l)
	r.State = l.State
	if l.State != Held {
		r.WaitedMS = now.Sub(l.Asked).Milliseconds()
		return r
	}
	r.HeldMS, r.WaitedMS = now.Sub(l.Taken).Milliseconds(), l.Taken.Sub(l.Asked).Milliseconds()
	if l.Record {
		switch {
		case l.WouldWaitMS != nil:
			r.WouldWaitMS = l.WouldWaitMS
		case l.Need > 0:
			ms := now.Sub(l.Asked).Milliseconds()
			r.WouldWaitMS, r.AtLeast = &ms, true
		default:
			var zero int64
			r.WouldWaitMS = &zero
		}
	}
	return r
}

func event(typ, subject string, r Record) dispatch.Event {
	b, _ := json.Marshal(r)
	return dispatch.Event{ID: typ + "/" + subject + "/" + newID(), Type: typ, Source: "dispatcher/slots", Subject: subject, Data: b}
}

func newID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// cleanWords holds what a caller says of itself to a short line of
// printable text.
func cleanWords(s string, max int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return ' '
	}, s))
	if len(s) > max {
		s = strings.ToValidUTF8(s[:max], "")
	}
	return s
}

func (h Holder) check() error {
	if h.Agent == "" || h.Pod == "" {
		return fmt.Errorf("%w: a build slot is taken by an agent's pod, by its own token", ErrForbidden)
	}
	return nil
}

// heard notes a call at now, and returns since when the dispatcher has
// been heard from without a gap: a gap longer than two renewals (no
// call reached it: it was down, restarting, or out of reach) starts
// again, and the first call of a process starts it.
func (s *Service) heard(now time.Time) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last.IsZero() || now.Sub(s.last) > s.Config.gap() {
		s.up = now
	}
	if now.After(s.last) {
		s.last = now
	}
	return s.up
}

// expired: not renewed for its lease's life while the dispatcher was
// heard from. A lease is not lost to the dispatcher's own outage: its
// holder renewed into nothing.
func (s *Service) expired(l Lease, now, up time.Time) bool {
	return !now.Before(l.Expires) && now.Sub(up) >= s.Config.lease()
}

// fresh: a waiter that asked lately, and was not stopped.
func fresh(l Lease, now time.Time) bool {
	return l.Left.IsZero() && now.Sub(l.Renewed) <= Fresh
}

func (s *Service) overheld(l Lease, now time.Time) bool {
	return l.State == Held && s.Config.MaxHold > 0 && now.Sub(l.Taken) >= s.Config.MaxHold
}

// modeKept is how long a mode read is used before it is read again.
const modeKept = 3 * time.Second

// mode is the mode now, the owner's or else the installation's, and
// whether it is the owner's. It is read at each ask, kept a few seconds.
func (s *Service) mode(ctx context.Context) (string, bool, error) {
	s.mu.Lock()
	if !s.modeAt.IsZero() && time.Since(s.modeAt) < modeKept {
		m, set := s.modeVal, s.modeSet
		s.mu.Unlock()
		return m, set, nil
	}
	s.mu.Unlock()
	m, err := s.Store.Mode(ctx)
	if err != nil {
		return "", false, err
	}
	set := ValidMode(m)
	if !set {
		m = s.Config.mode()
	}
	s.mu.Lock()
	s.modeAt, s.modeVal, s.modeSet = time.Now(), m, set
	s.mu.Unlock()
	return m, set, nil
}

// SetMode sets the slots' mode for the installation, until set again;
// empty takes the owner's setting away. It is the owner's.
func (s *Service) SetMode(ctx context.Context, mode, by string) error {
	if mode != "" && !ValidMode(mode) {
		return fmt.Errorf("%w: the mode is off, record or on: %q", ErrInvalid, mode)
	}
	if s.Config.Slots < 1 {
		return fmt.Errorf("%w: no build slots are kept here", dispatch.ErrNotFound)
	}
	err := s.Store.Update(ctx, func(tx Tx) error {
		if err := tx.SetMode(mode); err != nil {
			return err
		}
		r := Record{Mode: mode, By: cleanWords(by, 80), Why: "set by the owner"}
		if mode == "" {
			r.Mode, r.Why = s.Config.mode(), "the owner's setting taken away: the installation's applies"
		}
		return tx.Append(event(TypeMode, "mode", r))
	})
	s.mu.Lock()
	s.modeAt = time.Time{}
	s.mu.Unlock()
	return err
}

// sweep lets go of every lease that was not renewed in time (recording
// each, and what it meant to the leases given in mode record), records a
// hold past the longest hold once, and returns the rest.
func (s *Service) sweep(tx Tx, leases []Lease, now, up time.Time) ([]Lease, error) {
	var live []Lease
	var gone []string
	for _, l := range leases {
		if !s.expired(l, now, up) {
			if s.overheld(l, now) && l.Overheld.IsZero() {
				l.Overheld = now
				if err := tx.Put(l); err != nil {
					return nil, err
				}
				r := ended(l, now)
				r.Why = "held past the longest hold (" + s.Config.MaxHold.String() + "); it keeps its slot while its command runs"
				if err := tx.Append(event(TypeOverheld, l.ID, r)); err != nil {
					return nil, err
				}
			}
			live = append(live, l)
			continue
		}
		if err := tx.Delete(l.ID); err != nil {
			return nil, err
		}
		gone = append(gone, l.ID)
		r := ended(l, now)
		typ := TypeLapsed
		r.Why = "not renewed for " + s.Config.lease().String() + ": its process or pod went"
		if !l.Left.IsZero() {
			typ, r.Why = TypeLeft, "stopped while it waited, and not run again within "+s.Config.keep().String()
		}
		if err := tx.Append(event(typ, l.ID, r)); err != nil {
			return nil, err
		}
	}
	return live, s.after(tx, live, gone, now)
}

// after counts, for the leases given in mode record, the holders that
// ended: one whose last holder ahead of it ended would have had its slot
// now.
func (s *Service) after(tx Tx, leases []Lease, gone []string, now time.Time) error {
	if len(gone) == 0 {
		return nil
	}
	for i := range leases {
		l := &leases[i]
		if !l.Record || l.Need <= 0 {
			continue
		}
		n := 0
		for _, id := range gone {
			if slices.Contains(l.Behind, id) {
				n++
			}
		}
		if n == 0 {
			continue
		}
		l.Need = max(l.Need-n, 0)
		if l.Need == 0 {
			ms := now.Sub(l.Asked).Milliseconds()
			l.WouldWaitMS = &ms
		}
		if err := tx.Put(*l); err != nil {
			return err
		}
	}
	return nil
}

// grant gives free slots to the oldest waiters that asked lately, node by
// node; in mode record, every waiter. Just after the dispatcher was not
// heard from, a waiter that has not asked again since holds up those
// behind it for a few polls, so that the first to ask is not the first
// given.
func (s *Service) grant(tx Tx, leases []Lease, now, up time.Time, mode string) error {
	held := map[string]int{}
	for _, l := range leases {
		if l.State == Held {
			held[l.Node]++
		}
	}
	blocked := map[string]bool{}
	for i := range leases {
		l := &leases[i]
		if l.State != Waiting || !l.Left.IsZero() {
			continue
		}
		if mode != ModeRecord {
			if blocked[l.Node] || held[l.Node] >= s.Config.Slots {
				continue
			}
			if !fresh(*l, now) {
				if now.Sub(up) < Fresh && l.Renewed.Before(up) {
					blocked[l.Node] = true
				}
				continue
			}
		}
		held[l.Node]++
		l.State, l.Taken, l.Renewed, l.Expires = Held, now, now, now.Add(s.Config.lease())
		if err := tx.Put(*l); err != nil {
			return err
		}
		r := record(*l)
		r.WaitedMS = now.Sub(l.Asked).Milliseconds()
		if err := tx.Append(event(TypeTaken, l.ID, r)); err != nil {
			return err
		}
	}
	return nil
}

// needsLock: a renewal at now (lease i) leaves something to do that only
// a write under the lock does: a lease to let go of, a hold past the
// longest to record, a waiter to give its node's free slot to.
func (s *Service) needsLock(leases []Lease, i int, now, up time.Time, mode string) bool {
	node := leases[i].Node
	held, waiter := 0, false
	for _, l := range leases {
		if s.expired(l, now, up) || (s.overheld(l, now) && l.Overheld.IsZero()) {
			return true
		}
		if l.State == Waiting && l.Left.IsZero() && mode == ModeRecord {
			return true
		}
		if l.Node != node {
			continue
		}
		if l.State == Held {
			held++
		} else if l.Left.IsZero() && (fresh(l, now) || now.Sub(up) < Fresh) {
			waiter = true
		}
	}
	return waiter && held < s.Config.Slots
}

func ordered(leases []Lease) {
	slices.SortStableFunc(leases, func(a, b Lease) int {
		if c := a.Asked.Compare(b.Asked); c != 0 {
			return c
		}
		if a.Seq != b.Seq {
			return cmp.Compare(a.Seq, b.Seq)
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// Take asks for a slot (no ID), asks again while waiting, or renews a
// lease that holds one (its ID). A lease that is no more is ErrLost; with
// the slots off, ErrOff. A waiter's asking again and a holder's renewal
// are a write of the lease alone, outside the store's write lock, unless
// something else is to be done.
func (s *Service) Take(ctx context.Context, h Holder, a Ask) (Answer, error) {
	if err := h.check(); err != nil {
		return Answer{}, err
	}
	if s.Config.Slots < 1 {
		return Answer{}, fmt.Errorf("%w: no build slots are kept here", dispatch.ErrNotFound)
	}
	mode, _, err := s.mode(ctx)
	if err != nil {
		return Answer{}, err
	}
	if mode == ModeOff {
		return Answer{}, ErrOff
	}
	what := cleanWords(a.What, 120)
	if a.ID == "" && what == "" {
		return Answer{}, fmt.Errorf("%w: say what the slot is for", ErrInvalid)
	}
	if a.ID != "" {
		ls, now, touched, err := s.Store.Touch(ctx, a.ID, h.Pod, s.Config.lease())
		if err != nil {
			return Answer{}, err
		}
		if touched {
			up := s.heard(now)
			ordered(ls)
			if i := slices.IndexFunc(ls, func(l Lease) bool { return l.ID == a.ID }); i >= 0 && !s.needsLock(ls, i, now, up, mode) {
				s.Light.Add(1)
				return s.answer(ls, i, mode), nil
			}
		}
	}
	s.Locked.Add(1)
	var ans Answer
	lost := false
	err = s.Store.Update(ctx, func(tx Tx) error {
		now := tx.Now()
		up := s.heard(now)
		all, err := tx.Leases()
		if err != nil {
			return err
		}
		leases, err := s.sweep(tx, all, now, up)
		if err != nil {
			return err
		}
		ordered(leases)
		i := slices.IndexFunc(leases, func(l Lease) bool { return l.ID == a.ID })
		resumed, given := false, false
		switch {
		case a.ID != "" && i < 0:
			// What the sweep let go of is kept: the lease is lost all the same.
			lost = true
			return nil
		case a.ID != "" && leases[i].Pod != h.Pod:
			return fmt.Errorf("%w: lease %s is pod %s's", ErrForbidden, a.ID, leases[i].Pod)
		case a.ID != "":
			leases[i].Renewed, leases[i].Expires = now, now.Add(s.Config.lease())
		default:
			session := h.Session
			if session == "" {
				session = cleanWords(a.Session, 80)
			}
			node := cleanWords(a.Node, 80)
			// The same command of the same session, stopped while it
			// waited (a harness's call that timed out) and run again:
			// its place, not the end of the line. Only a place its
			// wrapper gave up (Left): one that has not asked lately may
			// still be another wrapper's, which asks again once the
			// dispatcher answers it.
			i = slices.IndexFunc(leases, func(l Lease) bool {
				return l.State == Waiting && !l.Left.IsZero() && session != "" && l.Pod == h.Pod && l.Session == session &&
					l.What == what && l.Node == node
			})
			if i >= 0 {
				resumed = true
				leases[i].Left, leases[i].Renewed, leases[i].Expires = time.Time{}, now, now.Add(s.Config.lease())
				break
			}
			var seq int64
			for _, l := range all {
				seq = max(seq, l.Seq)
			}
			l := Lease{ID: "slot-" + newID(), Seq: seq + 1, State: Waiting, Node: node,
				Agent: h.Agent, Pod: h.Pod, PodUID: h.PodUID, Session: session, What: what,
				Asked: now, Renewed: now, Expires: now.Add(s.Config.lease())}
			if mode == ModeRecord {
				given = true
				l.State, l.Taken, l.Record = Held, now, true
				for _, o := range leases {
					if o.Node == node && o.State == Held {
						l.Behind = append(l.Behind, o.ID)
					}
				}
				l.Need = max(len(l.Behind)-s.Config.Slots+1, 0)
				if l.Need == 0 {
					l.Behind = nil
					var zero int64
					l.WouldWaitMS = &zero
				}
			}
			leases = append(leases, l)
			i = len(leases) - 1
		}
		if err := tx.Put(leases[i]); err != nil {
			return err
		}
		if given {
			r := record(leases[i])
			for _, o := range leases {
				if o.Node == leases[i].Node && o.State == Held {
					r.Running++
				}
			}
			if err := tx.Append(event(TypeTaken, leases[i].ID, r)); err != nil {
				return err
			}
		}
		if err := s.grant(tx, leases, now, up, mode); err != nil {
			return err
		}
		ans = s.answer(leases, i, mode)
		ans.Resumed = resumed
		return nil
	})
	if err == nil && lost {
		err = ErrLost
	}
	return ans, err
}

func (s *Service) answer(leases []Lease, i int, mode string) Answer {
	l := leases[i]
	ans := Answer{ID: l.ID, State: l.State, Mode: mode, Slots: s.Config.Slots, LeaseMS: s.Config.lease().Milliseconds(),
		AgainMS: Poll.Milliseconds(), KeepMS: s.Config.keep().Milliseconds(), MaxHoldMS: s.Config.MaxHold.Milliseconds(),
		Overheld: !l.Overheld.IsZero()}
	if l.State == Held {
		ans.AgainMS = s.Config.Renew().Milliseconds()
	}
	for j, o := range leases {
		if o.Node != l.Node {
			continue
		}
		if o.State == Held {
			o.PodUID, o.Behind = "", nil
			ans.Holding = append(ans.Holding, o)
		} else if l.State == Waiting && j < i && o.Left.IsZero() {
			ans.Ahead++
		}
	}
	return ans
}

// Giving is how a lease is given back: its command's exit code if it
// ran; Keep, a waiter stopped while it waits, whose place is kept for
// the same command run again; Why, a holder's wrapper that was killed,
// given back by what watched it.
type Giving struct {
	Exit *int   `json:"exit,omitempty"`
	Keep bool   `json:"keep,omitempty"`
	Why  string `json:"why,omitempty"`
}

// Give gives a lease back as its command ends: its slot to the next
// waiter, or its place in the line (kept a while, with Keep). A lease
// that is no more is not an error: it was given or lapsed already.
func (s *Service) Give(ctx context.Context, h Holder, id string, g Giving) error {
	if err := h.check(); err != nil {
		return err
	}
	if s.Config.Slots < 1 {
		return nil
	}
	mode, _, err := s.mode(ctx)
	if err != nil {
		return err
	}
	s.Locked.Add(1)
	return s.Store.Update(ctx, func(tx Tx) error {
		now := tx.Now()
		up := s.heard(now)
		all, err := tx.Leases()
		if err != nil {
			return err
		}
		leases, err := s.sweep(tx, all, now, up)
		if err != nil {
			return err
		}
		ordered(leases)
		i := slices.IndexFunc(leases, func(l Lease) bool { return l.ID == id })
		if i < 0 {
			return nil
		}
		l := leases[i]
		if l.Pod != h.Pod {
			return fmt.Errorf("%w: lease %s is pod %s's", ErrForbidden, id, l.Pod)
		}
		if g.Keep && l.State == Waiting {
			l.Left, l.Expires = now, now.Add(s.Config.keep())
			return tx.Put(l)
		}
		if err := tx.Delete(id); err != nil {
			return err
		}
		r := ended(l, now)
		typ := TypeGiven
		if l.State == Held {
			r.Exit, r.Why = g.Exit, cleanWords(g.Why, 200)
		} else {
			typ = TypeLeft
		}
		if err := tx.Append(event(typ, id, r)); err != nil {
			return err
		}
		rest := slices.Delete(leases, i, i+1)
		if err := s.after(tx, rest, []string{id}, now); err != nil {
			return err
		}
		return s.grant(tx, rest, now, up, mode)
	})
}

// Unslotted records a heavy command that ran without a slot, as its
// wrapper says afterwards.
type Unslotted struct {
	What    string `json:"what"`
	Why     string `json:"why"`
	RanMS   int64  `json:"ran_ms"`
	Session string `json:"session,omitempty"`
	Node    string `json:"node,omitempty"`
}

func (s *Service) Unslotted(ctx context.Context, h Holder, u Unslotted) error {
	if err := h.check(); err != nil {
		return err
	}
	session := h.Session
	if session == "" {
		session = cleanWords(u.Session, 80)
	}
	r := Record{Node: cleanWords(u.Node, 80), Agent: h.Agent, Pod: h.Pod, Session: session,
		What: cleanWords(u.What, 120), Why: cleanWords(u.Why, 200), RanMS: max(u.RanMS, 0)}
	if r.What == "" {
		return fmt.Errorf("%w: say what ran", ErrInvalid)
	}
	return s.Store.Update(ctx, func(tx Tx) error { return tx.Append(event(TypeUnslotted, h.Pod, r)) })
}

// View is every lease that lives now, oldest asked first, and the mode.
func (s *Service) View(ctx context.Context) (View, error) {
	if s.Config.Slots < 1 {
		return View{}, fmt.Errorf("%w: no build slots are kept here", dispatch.ErrNotFound)
	}
	mode, set, err := s.mode(ctx)
	if err != nil {
		return View{}, err
	}
	leases, now, err := s.Store.Leases(ctx)
	if err != nil {
		return View{}, err
	}
	s.mu.Lock()
	up := s.up
	if up.IsZero() {
		up = now
	}
	s.mu.Unlock()
	v := View{Slots: s.Config.Slots, LeaseMS: s.Config.lease().Milliseconds(), MaxHoldMS: s.Config.MaxHold.Milliseconds(),
		Mode: mode, ModeSet: set, Leases: []Lease{}, Now: now}
	ordered(leases)
	for _, l := range leases {
		if s.expired(l, now, up) {
			continue
		}
		if s.overheld(l, now) && l.Overheld.IsZero() {
			l.Overheld = now
		}
		l.PodUID, l.Behind = "", nil
		v.Leases = append(v.Leases, l)
	}
	return v, nil
}
