package owners

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"carman/internal/dispatch"
)

// The events the watch records.
const (
	// TypeOwners: what runs and whose, when that changed. Recorded.
	TypeOwners = "sandbox.owners"
	// TypeOrphan: entries seen with no owner for NoneGrace, or whose owner
	// ended at least OrphanAfter ago, found in one pass, by owner and namespace. Told,
	// once per object: one notice for a pass.
	TypeOrphan = "sandbox.orphan"
	// TypeUnread: the watch could not list for UnreadAfter. Told.
	TypeUnread = "sandbox.unread"
	// TypeLeftover: orphans found in one pass whose owner is a session,
	// told first to that session, or past one that is gone to the first
	// session above it that is not (ADR 0138's path), by a message
	// from the dispatcher; recorded, not told to the owner, who is told of
	// what is still there OwnerAfter later (ADR new-trial-orphans-to-maker).
	TypeLeftover = "sandbox.leftover"

	Source   = "sandbox"
	MarkName = "sandbox-owners"
)

// typeSessionStarted is message.TypeSessionStarted: a session in a pod.
const typeSessionStarted = "session.started"

// Orphans is a sandbox.orphan's data: what one pass found newly
// orphaned, by owner and namespace.
type Orphans struct {
	Groups []Group   `json:"groups"`
	After  string    `json:"after"`
	At     time.Time `json:"at"`
}

// Group is one owner's orphans in one namespace.
type Group struct {
	Owner     Owner   `json:"owner"`
	Namespace string  `json:"namespace"`
	Sandbox   bool    `json:"sandbox,omitempty"`
	Entries   []Entry `json:"entries"`
}

// Key is the group's: its owner's and its namespace.
func (g Group) Key() string { return g.Owner.Key() + " in " + g.Namespace }

// Listed is a sandbox.owners's data.
type Listed struct {
	Entries []Entry   `json:"entries"`
	At      time.Time `json:"at"`
}

// Leftovers is a sandbox.leftover's data: what one pass told first to the
// sessions that made it, and when the owner is told of what is still
// there.
type Leftovers struct {
	Groups     []Leftover `json:"groups"`
	After      string     `json:"after"`
	OwnerAfter string     `json:"owner_after"`
	At         time.Time  `json:"at"`
}

// Leftover is one owner's orphans in one namespace, and the session they
// were told to: the owner's own, or one above it, with why each passed
// was.
type Leftover struct {
	Group
	To     string   `json:"to"`
	Passed []string `json:"passed,omitempty"`
}

// Unread is a sandbox.unread's data. Error stays in the log.
type Unread struct {
	Since time.Time `json:"since"`
	Error string    `json:"error"`
	At    time.Time `json:"at"`
}

// Log is what the watch needs of the dispatcher.
type Log interface {
	Emit(ctx context.Context, e dispatch.Event) error
	Mark(ctx context.Context, name string, v any) (bool, error)
	SetMark(ctx context.Context, name string, v any) error
	EventsOfTypes(ctx context.Context, after int64, types []string, limit int) ([]dispatch.Record, error)
}

// Lister reads the cluster.
type Lister interface {
	List(ctx context.Context) (Listing, error)
}

// Sessions says what the dispatcher knows of a session.
type Sessions interface {
	Session(ctx context.Context, id string) (SessionState, bool, error)
}

// Makers takes what a session left over to it first.
type Makers interface {
	// Taker is the session that takes what a session left: the session
	// itself, or, where it is gone (closed, forgotten, a run that ended),
	// the first session above its task that is not (ADR 0138); "" where
	// none can, with why each passed was.
	Taker(ctx context.Context, session string) (to string, passed []string, err error)
	// Send sends body to the session as a message from the dispatcher,
	// caused by the event named.
	Send(ctx context.Context, to, body, event string) error
}

// Watch lists every so often.
type Watch struct {
	Log      Log
	Lister   Lister
	Sessions Sessions
	// OrphanAfter is how long after its owner ended an entry is told;
	// two hours when zero.
	OrphanAfter time.Duration
	// NoneGrace is how long an entry is seen with no owner before it is
	// told; NoneGrace (thirty minutes) when zero.
	NoneGrace time.Duration
	// Places are the host places the installation has (DISPATCHER_PLACE,
	// where the host role has a token): what carries made-by/place naming
	// one is its, alive.
	Places []string
	// HostUsers are the Kubernetes usernames of the owner's own
	// credentials (DISPATCHER_HOST_USERS, dispatcher.host.users): an
	// object of the sandbox carrying made-by/place is the place's only
	// where one of them made it.
	HostUsers []string
	// Every is how often it lists; five minutes when zero.
	Every time.Duration
	// UnreadAfter is how long it fails to list before it tells; an hour
	// when zero.
	UnreadAfter time.Duration
	// KeepPods is how long a pod a session ran in is remembered; thirty
	// days when zero.
	KeepPods time.Duration
	// Makers, where set, is told first of what a session left over (ADR
	// new-trial-orphans-to-maker); the owner is told of it only where no
	// session can take it, or it is still there OwnerAfter later. Nil:
	// the owner at once, as before.
	Makers Makers
	// OwnerAfter is how long after its maker was told a leftover still
	// there is told to the owner; an hour when zero.
	OwnerAfter time.Duration
	Logger     *slog.Logger
	Now        func() time.Time
}

type state struct {
	// Pos is how far the log's session.started were read, and Pods the
	// pods they named, by UID.
	Pos  int64              `json:"pos"`
	Pods map[string]PodSeen `json:"pods,omitempty"`
	// Gone is when a pod or a session was first found gone, by its UID or
	// session/ID.
	Gone map[string]time.Time `json:"gone,omitempty"`
	// Unowned is when each entry was first seen with no owner, by UID, for
	// as long as it has none.
	Unowned map[string]time.Time `json:"unowned,omitempty"`
	// Told are the entries told as orphans, by UID, with whose they were.
	Told    map[string]string `json:"told,omitempty"`
	Orphans int               `json:"orphans"`
	// Asked are the entries told first to the session that made them (or
	// one above it), by UID, for as long as they are there; Leftovers how
	// many sandbox.leftover were recorded.
	Asked     map[string]Asked `json:"asked,omitempty"`
	Leftovers int              `json:"leftovers,omitempty"`
	// Makers are the pods of the sandbox that made what is listed, as
	// last seen, by UID: whose their workload was, for when they go.
	Makers map[string]PodMaker `json:"makers,omitempty"`
	// Wrote is when each session was last sent what was left, by its ID,
	// and each group last told, by "group/" and its key: at most one
	// message to a session, and one telling of a group, in OwnerAfter.
	Wrote map[string]time.Time `json:"wrote,omitempty"`
	// Digest is of the listing last recorded, and Listings how many were.
	Digest   string `json:"digest,omitempty"`
	Listings int    `json:"listings"`

	FailingSince *time.Time `json:"failing_since,omitempty"`
	UnreadTold   bool       `json:"unread_told,omitempty"`
	Unread       int        `json:"unread,omitempty"`
}

// Asked is when a leftover was told to a session, which, and whose the
// leftover was then (its owner's key).
type Asked struct {
	At      time.Time `json:"at"`
	Session string    `json:"session"`
	Key     string    `json:"key,omitempty"`
}

func (w *Watch) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

func (w *Watch) every() time.Duration {
	if w.Every > 0 {
		return w.Every
	}
	return 5 * time.Minute
}

func (w *Watch) after() time.Duration {
	if w.OrphanAfter > 0 {
		return w.OrphanAfter
	}
	return 2 * time.Hour
}

func (w *Watch) ownerAfter() time.Duration {
	if w.OwnerAfter > 0 {
		return w.OwnerAfter
	}
	return time.Hour
}

func (w *Watch) grace() time.Duration {
	if w.NoneGrace > 0 {
		return w.NoneGrace
	}
	return NoneGrace
}

// listTimeout bounds a pass's listing.
const listTimeout = 30 * time.Second

// Run lists until ctx ends.
func (w *Watch) Run(ctx context.Context) {
	for {
		if err := w.Pass(ctx); err != nil && ctx.Err() == nil && w.Logger != nil {
			w.Logger.Warn("the sandbox owners watch", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(w.every()):
		}
	}
}

// pods reads the session.started the log has since pos, into the pods.
func (w *Watch) pods(ctx context.Context, st *state, now time.Time) error {
	if st.Pods == nil {
		st.Pods = map[string]PodSeen{}
	}
	for {
		recs, err := w.Log.EventsOfTypes(ctx, st.Pos, []string{typeSessionStarted}, 500)
		if err != nil {
			return err
		}
		for _, r := range recs {
			st.Pos = r.Seq
			var s struct {
				ID     string `json:"id"`
				Agent  string `json:"agent"`
				PodUID string `json:"pod_uid"`
			}
			if json.Unmarshal(r.Data, &s) != nil || s.PodUID == "" || s.ID == "" {
				continue
			}
			at := r.Time
			if at.IsZero() {
				at = now
			}
			st.Pods[s.PodUID] = PodSeen{Session: s.ID, Agent: s.Agent, At: at}
		}
		if len(recs) < 500 {
			break
		}
	}
	keep := w.KeepPods
	if keep <= 0 {
		keep = 30 * 24 * time.Hour
	}
	for uid, p := range st.Pods {
		if now.Sub(p.At) > keep {
			delete(st.Pods, uid)
		}
	}
	return nil
}

// resolve lists and says whose each entry is.
func (w *Watch) resolve(ctx context.Context, st *state, now time.Time) ([]Entry, error) {
	lctx, cancel := context.WithTimeout(ctx, listTimeout)
	l, err := w.Lister.List(lctx)
	cancel()
	if err != nil {
		return nil, err
	}
	if st.Gone == nil {
		st.Gone = map[string]time.Time{}
	}
	var serr error
	r := newResolver(l, st.Pods, st.Gone, now, func(id string) (SessionState, bool) {
		if w.Sessions == nil {
			return SessionState{}, false
		}
		s, ok, err := w.Sessions.Session(ctx, id)
		if err != nil && serr == nil {
			serr = err
		}
		return s, ok
	}, w.Places...)
	for _, u := range w.HostUsers {
		if u != "" {
			r.hostUsers[u] = true
		}
	}
	if st.Makers != nil {
		r.makers = st.Makers
	}
	entries := r.entries()
	if serr != nil {
		// A session's state not read is no owner ended.
		return nil, fmt.Errorf("reading a session: %w", serr)
	}
	for k := range st.Gone {
		if !r.touched[k] {
			delete(st.Gone, k)
		}
	}
	// A maker pod is kept while what it made is listed.
	st.Makers = map[string]PodMaker{}
	for uid := range r.makersUsed {
		if m, ok := r.makers[uid]; ok {
			st.Makers[uid] = m
		}
	}
	return entries, nil
}

// Pass lists once, records what changed and tells what is newly orphaned.
// Its error is the log's or a session's; a listing that fails is the
// watch's own business, told once it has failed for UnreadAfter.
func (w *Watch) Pass(ctx context.Context) error {
	now := w.now().UTC()
	var st state
	if _, err := w.Log.Mark(ctx, MarkName, &st); err != nil {
		return err
	}
	emit := func(id, typ, subject string, data any) error {
		b, _ := json.Marshal(data)
		return w.Log.Emit(ctx, dispatch.Event{ID: id, Type: typ, Source: Source, Subject: subject, Time: now, Data: b})
	}
	if err := w.pods(ctx, &st, now); err != nil {
		return err
	}
	entries, lerr := w.resolve(ctx, &st, now)
	if lerr != nil {
		if st.FailingSince == nil {
			st.FailingSince = &now
		}
		unreadAfter := w.UnreadAfter
		if unreadAfter <= 0 {
			unreadAfter = time.Hour
		}
		if !st.UnreadTold && now.Sub(*st.FailingSince) >= unreadAfter {
			if err := emit(fmt.Sprintf("%s/%d", TypeUnread, st.Unread+1), TypeUnread, "", Unread{Since: *st.FailingSince, Error: lerr.Error(), At: now}); err != nil {
				return err
			}
			st.Unread++
			st.UnreadTold = true
		}
		if w.Logger != nil {
			w.Logger.Warn("the sandbox owners watch could not list", "error", lerr)
		}
		return w.Log.SetMark(ctx, MarkName, st)
	}
	st.FailingSince, st.UnreadTold = nil, false

	// Since when each entry with no owner has been seen so.
	unowned := map[string]time.Time{}
	for i, e := range entries {
		if e.Owner.Kind != KindNone {
			continue
		}
		since, ok := st.Unowned[e.UID]
		if !ok {
			since = now
			if _, told := st.Told[e.UID]; told {
				// Told already, with no record of since when (a mark
				// kept from before the records were): it has been so
				// at least the grace, and is not told again.
				since = now.Add(-w.grace())
			}
		}
		unowned[e.UID], entries[i].Unowned = since, since
	}
	st.Unowned = unowned

	if d := digest(entries, now, w.after(), w.grace()); d != st.Digest {
		if err := emit(fmt.Sprintf("%s/%d", TypeOwners, st.Listings+1), TypeOwners, "", Listed{Entries: entries, At: now}); err != nil {
			return err
		}
		st.Listings++
		st.Digest = d
	}

	// What is newly orphaned, by owner and namespace, in a fixed order, in
	// one event: a pass that stops before its mark emits the same event
	// again, which the log keeps once.
	if st.Told == nil {
		st.Told = map[string]string{}
	}
	if st.Asked == nil {
		st.Asked = map[string]Asked{}
	}
	groups := map[string]*Group{}
	toMakers := map[string]*Group{}
	add := func(to map[string]*Group, e Entry) {
		g := Group{Owner: e.Owner, Namespace: e.Namespace, Sandbox: e.Sandbox}
		k := g.Key()
		if to[k] == nil {
			to[k] = &g
		}
		to[k].Entries = append(to[k].Entries, e)
	}
	present := map[string]bool{}
	for _, e := range entries {
		present[e.UID] = true
		if !Orphan(e, now, w.after(), w.grace()) {
			// An owner that came back (a follow-up resumed its session)
			// makes it an orphan anew when it ends again. Its maker was
			// told already: the owner is told then.
			delete(st.Told, e.UID)
			continue
		}
		if _, told := st.Told[e.UID]; told {
			continue
		}
		if a, ok := st.Asked[e.UID]; ok && a.Key != "" && a.Key != e.Owner.Key() {
			// Whose it is changed since its maker was told (a trial stood
			// up again by another session): its new maker is told.
			delete(st.Asked, e.UID)
		}
		if a, ok := st.Asked[e.UID]; ok {
			// Told to its maker: to the owner once OwnerAfter has
			// passed and it is still there.
			if now.Sub(a.At) < w.ownerAfter() {
				continue
			}
			e.Maker, e.MakerAt = a.Session, a.At
			add(groups, e)
			continue
		}
		if w.Makers != nil && e.Sandbox && e.Owner.Session != "" {
			add(toMakers, e)
			continue
		}
		add(groups, e)
	}
	if err := w.tellMakers(ctx, &st, toMakers, groups, now, emit); err != nil {
		return err
	}
	if len(groups) > 0 {
		// The sandbox's first, then by owner.
		keys := sortedKeys(groups)
		d := Orphans{After: w.after().String(), At: now}
		for _, k := range keys {
			d.Groups = append(d.Groups, *groups[k])
		}
		if err := emit(fmt.Sprintf("%s/%d", TypeOrphan, st.Orphans+1), TypeOrphan, "", d); err != nil {
			return err
		}
		st.Orphans++
		for _, k := range keys {
			for _, e := range groups[k].Entries {
				st.Told[e.UID] = k
			}
		}
	}
	for uid := range st.Told {
		if !present[uid] {
			delete(st.Told, uid)
		}
	}
	for uid := range st.Asked {
		if !present[uid] {
			delete(st.Asked, uid)
		}
	}
	return w.Log.SetMark(ctx, MarkName, st)
}

// sortedKeys are a set of groups' keys, the sandbox's first, then by owner.
func sortedKeys(groups map[string]*Group) []string {
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int {
		if x, y := groups[a].Sandbox, groups[b].Sandbox; x != y {
			if x {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	return keys
}

// tellMakers tells each group of leftovers to the session that takes it:
// the session that made it, or the first above it that can (ADR
// new-trial-orphans-to-maker), each session one message for all the
// groups it takes, at most one in OwnerAfter (what waits goes in the
// next); records what was told in one event and marks it, before the
// owner's notice. A group no session can take, or whose sessions cannot
// be read, or whose message is not sent, goes to the owner's groups. A
// pass that stops after a message and before the mark sends it again at
// the next.
func (w *Watch) tellMakers(ctx context.Context, st *state, toMakers, groups map[string]*Group, now time.Time, emit func(id, typ, subject string, data any) error) error {
	for s, t := range st.Wrote {
		if now.Sub(t) >= w.ownerAfter() {
			delete(st.Wrote, s)
		}
	}
	if len(toMakers) == 0 {
		return nil
	}
	if st.Wrote == nil {
		st.Wrote = map[string]time.Time{}
	}
	toOwner := func(k string, g Group) {
		if groups[k] == nil {
			groups[k] = &Group{Owner: g.Owner, Namespace: g.Namespace, Sandbox: g.Sandbox}
		}
		groups[k].Entries = append(groups[k].Entries, g.Entries...)
	}
	recent := func(key string) bool {
		t, ok := st.Wrote[key]
		return ok && now.Sub(t) < w.ownerAfter()
	}
	type taken struct {
		key    string
		g      Group
		passed []string
	}
	byTo := map[string][]taken{}
	var tos []string
	for _, k := range sortedKeys(toMakers) {
		g := *toMakers[k]
		if recent("group/" + k) {
			continue // told within the hour: what it has since waits
		}
		to, passed, err := w.Makers.Taker(ctx, g.Owner.Session)
		if err != nil && w.Logger != nil {
			// Not known: to the owner rather than to nobody (ADR 0138).
			w.Logger.Warn("the session that takes what a session left in the sandbox could not be read; the owner is told", "session", g.Owner.Session, "error", err)
		}
		if err != nil || to == "" {
			toOwner(k, g)
			continue
		}
		if recent(to) {
			continue // that session was told within the hour: it waits
		}
		if byTo[to] == nil {
			tos = append(tos, to)
		}
		byTo[to] = append(byTo[to], taken{k, g, passed})
	}
	id := fmt.Sprintf("%s/%d", TypeLeftover, st.Leftovers+1)
	d := Leftovers{After: w.after().String(), OwnerAfter: w.ownerAfter().String(), At: now}
	for _, to := range tos {
		var parts []string
		for _, t := range byTo[to] {
			words := LeftoverWords(t.g, now, w.after(), w.ownerAfter())
			if len(t.passed) > 0 {
				words += fmt.Sprintf("(This came to you since the session that made them cannot take it (%s): a session's task goes up to the session that made it, or its parent's (ADR 0138). "+
					"Act on it, or ask the owner yourself where it needs him.)\n", strings.Join(t.passed, "; "))
			}
			parts = append(parts, words)
		}
		if err := w.Makers.Send(ctx, to, strings.Join(parts, "\n---\n\n"), id); err != nil {
			if w.Logger != nil {
				w.Logger.Warn("what was left in the sandbox could not be sent to the session that takes it; the owner is told", "session", to, "error", err)
			}
			for _, t := range byTo[to] {
				toOwner(t.key, t.g)
			}
			continue
		}
		st.Wrote[to] = now
		for _, t := range byTo[to] {
			st.Wrote["group/"+t.key] = now
			for _, e := range t.g.Entries {
				st.Asked[e.UID] = Asked{At: now, Session: to, Key: e.Owner.Key()}
			}
			d.Groups = append(d.Groups, Leftover{Group: t.g, To: to, Passed: t.passed})
		}
	}
	if len(d.Groups) == 0 {
		return nil
	}
	if err := emit(id, TypeLeftover, "", d); err != nil {
		return err
	}
	st.Leftovers++
	return w.Log.SetMark(ctx, MarkName, *st)
}

// digest is of what a listing says: each entry, its owner, whether the
// owner is alive or the entry an orphan, and how many pods run of it.
func digest(entries []Entry, now time.Time, after, grace time.Duration) string {
	h := sha256.New()
	for _, e := range entries {
		fmt.Fprintf(h, "%s\x00%s\x00%s\x00%t\x00%t\x00%d\x00%s\n", e.UID, e.Owner.Key(), e.Owner.Kind, e.Owner.Alive(), Orphan(e, now, after, grace), e.Pods, e.Keep)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// MadeFor lists now and gives the sandbox's entries whose owner is the
// task: what its sessions made and the sandbox still has. It changes
// nothing of the watch's.
func (w *Watch) MadeFor(ctx context.Context, task string) ([]Entry, error) {
	now := w.now().UTC()
	var st state
	if _, err := w.Log.Mark(ctx, MarkName, &st); err != nil {
		return nil, err
	}
	// The pods sessions said they ran in since the watch last read.
	if err := w.pods(ctx, &st, now); err != nil {
		return nil, err
	}
	entries, err := w.resolve(ctx, &st, now)
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, e := range entries {
		if e.Sandbox && e.Owner.Kind == KindSession && e.Owner.Task == task {
			out = append(out, e)
		}
	}
	return out, nil
}
