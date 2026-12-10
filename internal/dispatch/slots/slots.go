// Package slots keeps the node's build slots (ADR new-build-slots): a
// heavy command (a build, a type check, a test suite) takes one of a few
// slots for its node before it runs, waits while none is free, and gives
// it back when it ends. The dispatcher holds them as leases that its
// holder renews; a lease not renewed within its time lapses, so a pod
// that is killed frees its slot within that time. Every grant, give, lapse
// and wait given up is an event in the dispatcher's log (slot.*).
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
	"time"
	"unicode"

	"carman/internal/dispatch"
)

// The events. Each one's subject is the lease.
const (
	Prefix = "slot."
	// TypeTaken: a lease was given a slot. waited_ms is how long it had
	// waited from its asking.
	TypeTaken = "slot.taken"
	// TypeGiven: a holder gave its slot back as its command ended.
	TypeGiven = "slot.given"
	// TypeLeft: a waiter gave up before it had a slot (its command was
	// interrupted).
	TypeLeft = "slot.left"
	// TypeLapsed: a lease was not renewed in time (its pod or process
	// went), or was held past the longest hold.
	TypeLapsed = "slot.lapsed"
	// TypeUnslotted: a heavy command ran without a slot because the
	// dispatcher did not answer; said by its wrapper afterwards, where it
	// could.
	TypeUnslotted = "slot.unslotted"
)

// The states of a lease.
const (
	Waiting = "waiting"
	Held    = "held"
)

var (
	ErrInvalid   = dispatch.ErrInvalid
	ErrForbidden = errors.New("not allowed")
	// ErrLost: no such lease: it was given back or lapsed.
	ErrLost = fmt.Errorf("%w: no such lease (given back, or lapsed)", dispatch.ErrNotFound)
)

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
}

// Config is how many slots, and how leases are kept.
type Config struct {
	// Slots is how many heavy commands may run at once on a node.
	Slots int
	// Lease is how long a lease lives without being renewed.
	Lease time.Duration
	// MaxHold is the longest a lease may hold a slot; zero: no bound.
	MaxHold time.Duration
}

// DefaultLease: a killed pod's slot is free within a minute.
const DefaultLease = 45 * time.Second

func (c Config) lease() time.Duration {
	if c.Lease <= 0 {
		return DefaultLease
	}
	return c.Lease
}

// Poll is how often a waiter asks again.
const Poll = 2 * time.Second

// Renew is how often a holder renews its lease: three times in its life.
func (c Config) Renew() time.Duration { return c.lease() / 3 }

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
}

// View is every lease that lives, for whoever reads.
type View struct {
	Slots     int       `json:"slots"`
	LeaseMS   int64     `json:"lease_ms"`
	MaxHoldMS int64     `json:"max_hold_ms,omitempty"`
	Leases    []Lease   `json:"leases"`
	Now       time.Time `json:"now"`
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
}

// Tx is a transaction of the Store.
type Tx interface {
	// Leases are every lease, oldest asked first, locked.
	Leases() ([]Lease, error)
	Put(l Lease) error
	Delete(id string) error
	// Append adds an event to the log unless its ID is there.
	Append(e dispatch.Event) error
	// Now is the transaction's clock.
	Now() time.Time
}

// Service keeps the slots.
type Service struct {
	Store  Store
	Config Config
}

// Record is the data of a slot.* event.
type Record struct {
	Lease    string `json:"lease,omitempty"`
	Node     string `json:"node,omitempty"`
	Agent    string `json:"agent"`
	Pod      string `json:"pod"`
	Session  string `json:"session,omitempty"`
	What     string `json:"what"`
	State    string `json:"state,omitempty"`
	WaitedMS int64  `json:"waited_ms,omitempty"`
	HeldMS   int64  `json:"held_ms,omitempty"`
	Exit     *int   `json:"exit,omitempty"`
	Why      string `json:"why,omitempty"`
	RanMS    int64  `json:"ran_ms,omitempty"`
}

func record(l Lease) Record {
	return Record{Lease: l.ID, Node: l.Node, Agent: l.Agent, Pod: l.Pod, Session: l.Session, What: l.What}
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

// sweep lets go of every lease that was not renewed in time, or has held
// its slot past the longest hold, recording each, and returns the rest.
func (s *Service) sweep(tx Tx, leases []Lease, now time.Time) ([]Lease, error) {
	var live []Lease
	for _, l := range leases {
		why := ""
		switch {
		case !now.Before(l.Expires):
			why = "not renewed for " + s.Config.lease().String() + ": its process or pod went"
		case l.State == Held && s.Config.MaxHold > 0 && now.Sub(l.Taken) >= s.Config.MaxHold:
			why = "held for " + s.Config.MaxHold.String() + ", the longest hold"
		}
		if why == "" {
			live = append(live, l)
			continue
		}
		if err := tx.Delete(l.ID); err != nil {
			return nil, err
		}
		r := record(l)
		r.State, r.Why = l.State, why
		if l.State == Held {
			r.HeldMS = now.Sub(l.Taken).Milliseconds()
		} else {
			r.WaitedMS = now.Sub(l.Asked).Milliseconds()
		}
		if err := tx.Append(event(TypeLapsed, l.ID, r)); err != nil {
			return nil, err
		}
	}
	return live, nil
}

// grant gives free slots to the oldest waiters, node by node.
func (s *Service) grant(tx Tx, leases []Lease, now time.Time) error {
	held := map[string]int{}
	for _, l := range leases {
		if l.State == Held {
			held[l.Node]++
		}
	}
	for i := range leases {
		l := &leases[i]
		if l.State != Waiting || held[l.Node] >= s.Config.Slots {
			continue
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
// lease that holds one (its ID). A lease that is no more is ErrLost.
func (s *Service) Take(ctx context.Context, h Holder, a Ask) (Answer, error) {
	if err := h.check(); err != nil {
		return Answer{}, err
	}
	if s.Config.Slots < 1 {
		return Answer{}, fmt.Errorf("%w: no build slots are kept here", dispatch.ErrNotFound)
	}
	what := cleanWords(a.What, 120)
	if a.ID == "" && what == "" {
		return Answer{}, fmt.Errorf("%w: say what the slot is for", ErrInvalid)
	}
	var ans Answer
	lost := false
	err := s.Store.Update(ctx, func(tx Tx) error {
		now := tx.Now()
		all, err := tx.Leases()
		if err != nil {
			return err
		}
		leases, err := s.sweep(tx, all, now)
		if err != nil {
			return err
		}
		ordered(leases)
		i := slices.IndexFunc(leases, func(l Lease) bool { return l.ID == a.ID })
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
			var seq int64
			for _, l := range all {
				seq = max(seq, l.Seq)
			}
			leases = append(leases, Lease{ID: "slot-" + newID(), Seq: seq + 1, State: Waiting, Node: cleanWords(a.Node, 80),
				Agent: h.Agent, Pod: h.Pod, PodUID: h.PodUID, Session: session, What: what,
				Asked: now, Renewed: now, Expires: now.Add(s.Config.lease())})
			i = len(leases) - 1
		}
		if err := tx.Put(leases[i]); err != nil {
			return err
		}
		if err := s.grant(tx, leases, now); err != nil {
			return err
		}
		ans = s.answer(leases, i)
		return nil
	})
	if err == nil && lost {
		err = ErrLost
	}
	return ans, err
}

func (s *Service) answer(leases []Lease, i int) Answer {
	l := leases[i]
	ans := Answer{ID: l.ID, State: l.State, Slots: s.Config.Slots, LeaseMS: s.Config.lease().Milliseconds(), AgainMS: Poll.Milliseconds()}
	if l.State == Held {
		ans.AgainMS = s.Config.Renew().Milliseconds()
	}
	for j, o := range leases {
		if o.Node != l.Node {
			continue
		}
		if o.State == Held {
			o.PodUID = ""
			ans.Holding = append(ans.Holding, o)
		} else if l.State == Waiting && j < i {
			ans.Ahead++
		}
	}
	return ans
}

// Give gives a lease back as its command ends: its slot to the next
// waiter, or its place in the line. A lease that is no more is not an
// error: it was given or lapsed already.
func (s *Service) Give(ctx context.Context, h Holder, id string, exit *int) error {
	if err := h.check(); err != nil {
		return err
	}
	return s.Store.Update(ctx, func(tx Tx) error {
		now := tx.Now()
		all, err := tx.Leases()
		if err != nil {
			return err
		}
		leases, err := s.sweep(tx, all, now)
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
		if err := tx.Delete(id); err != nil {
			return err
		}
		r := record(l)
		typ := TypeGiven
		if l.State == Held {
			r.HeldMS, r.Exit = now.Sub(l.Taken).Milliseconds(), exit
		} else {
			typ, r.WaitedMS = TypeLeft, now.Sub(l.Asked).Milliseconds()
		}
		if err := tx.Append(event(typ, id, r)); err != nil {
			return err
		}
		return s.grant(tx, slices.Delete(leases, i, i+1), now)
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

// View is every lease that lives now, oldest asked first.
func (s *Service) View(ctx context.Context) (View, error) {
	if s.Config.Slots < 1 {
		return View{}, fmt.Errorf("%w: no build slots are kept here", dispatch.ErrNotFound)
	}
	leases, now, err := s.Store.Leases(ctx)
	if err != nil {
		return View{}, err
	}
	v := View{Slots: s.Config.Slots, LeaseMS: s.Config.lease().Milliseconds(), MaxHoldMS: s.Config.MaxHold.Milliseconds(), Leases: []Lease{}, Now: now}
	ordered(leases)
	for _, l := range leases {
		if !now.Before(l.Expires) || (l.State == Held && s.Config.MaxHold > 0 && now.Sub(l.Taken) >= s.Config.MaxHold) {
			continue
		}
		l.PodUID = ""
		v.Leases = append(v.Leases, l)
	}
	return v, nil
}
