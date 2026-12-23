package notice

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"carman/internal/dispatch"
	"carman/internal/dispatch/kube"
)

// A session's storage step (a copy to the store, a restore, an archive,
// a forget: the Jobs of the session tiers, ADR 0099) that keeps failing
// is tried again and again, each try a Job that fails the same way. Its
// failures are told once per session and kind of failure (ADR
// 0143):
//
//   - A session's first failure of a kind is told with why, in
//     session-tier's own last line; not at once, but in one notice with
//     the other sessions whose step fails the same way: StorageWindow
//     after the first of a kind, StorageBatch after the first of a kind
//     the owner was told of already.
//   - Its further failures the same way are recorded as notice.withheld
//     with why (told_once), not sent.
//   - When a session told of has failed for StorageAgain (six hours) and
//     fails again, a second notice names it and every other session told
//     of that kind that still fails and was not told twice: the owner
//     needs to act. Nothing more is told of them.
//   - A session's step that succeeds is forgotten: a later failure is
//     told again. So is one that has not failed for storageStale (woken,
//     its copy abandoned, or the copies paused).
//
// And (ADR 0163):
//
//   - A session's first failure of a step the tiers try again by
//     themselves (copy, archive, forget), of a kind a retry can fix (the
//     store unreachable, refusing or slow for a moment: retryable), is
//     held: recorded as notice.withheld, and told as above only if the
//     session's next try of the step fails too. A next try that succeeds
//     forgets it, never told.
//   - A session told of whose step then succeeds is noted, in a line, in
//     the next notice the dispatcher hands on (StorageRecoveredMark), not
//     in a notice of its own.
//
// What is told and what is not is kept in the mark StorageMark.
const (
	StorageMark   = "notices.storage"
	StorageWindow = 10 * time.Minute
	StorageBatch  = time.Hour
	StorageAgain  = 6 * time.Hour
	storageStale  = 12 * time.Hour
	// storageMost is how many groups the mark keeps, the oldest dropped.
	storageMost = 200
)

type storageState struct {
	// Applied is the place in the log of the latest event the state has
	// taken in: one read again after a restart is not counted twice.
	Applied int64           `json:"applied"`
	Groups  []*storageGroup `json:"groups,omitempty"`
}

// storageGroup is the sessions whose step fails one way.
type storageGroup struct {
	Step string `json:"step"`
	// Kind is the failure's words with what differs between sessions and
	// tries (numbers, identifiers) taken out; Reason the first failure's
	// words as told.
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
	// Told is when the owner was first told of this kind.
	Told *time.Time `json:"told,omitempty"`
	// Batch is the failure that began the sessions to be told next (the
	// notice's ID is made of it), and Due when they are told.
	Batch    *storageEvent     `json:"batch,omitempty"`
	Due      time.Time         `json:"due,omitzero"`
	Sessions []*storageSession `json:"sessions"`
}

type storageEvent struct {
	ID      string `json:"id"`
	Seq     int64  `json:"seq"`
	Subject string `json:"subject"`
}

func (e storageEvent) record() dispatch.Record {
	return dispatch.Record{Seq: e.Seq, Event: dispatch.Event{ID: e.ID, Type: kube.TypeJobEnded, Source: kube.SourceJobs, Subject: e.Subject}}
}

type storageSession struct {
	ID    string    `json:"id"`
	Job   string    `json:"job"`           // its latest failed Job
	Seq   int64     `json:"seq,omitempty"` // that Job’s end record
	Since time.Time `json:"since"`
	Last  time.Time `json:"last"`
	Tries int       `json:"tries"`
	// Reason is its latest failure's words.
	Reason string `json:"reason,omitempty"`
	// Told is when it was named in a notice; Again when in the second.
	Told  *time.Time `json:"told,omitempty"`
	Again *time.Time `json:"again,omitempty"`
	// Held: its first failure, of a kind a retry can fix, waits for its
	// next try: told (as a first failure) if that fails too.
	Held bool `json:"held,omitempty"`
	// Sent: its first notice went to the owner (notices on), not only
	// recorded withheld; a success after it is said in the next notice.
	Sent bool `json:"sent,omitempty"`
}

func (g *storageGroup) session(id string) *storageSession {
	for _, s := range g.Sessions {
		if s.ID == id {
			return s
		}
	}
	return nil
}

// storageStep is the step a Job of the session tiers ran, and whether it
// is the step's last Job (an archive's fetch and reduce are not): its
// name is the step, the session and when it started (copy-SESSION-EPOCH).
func storageStep(j kube.JobEnded) (step string, last bool, ok bool) {
	if j.StepOf == "" {
		return "", false, false
	}
	k := strings.Index(j.Job, "-"+j.StepOf)
	if k <= 0 {
		return "", false, false
	}
	step = j.Job[:k]
	rest := j.Job[k+1+len(j.StepOf):]
	return step, !strings.HasSuffix(rest, "-fetch") && !strings.HasSuffix(rest, "-reduce"), true
}

// retriedSteps are the steps the tiers try again by themselves, at a
// backoff from 15 minutes: a restore is tried again only at the next wake.
var retriedSteps = map[string]bool{"copy": true, "archive": true, "forget": true}

// passing is what restic, or session-tier, says of a store that is
// unreachable, refusing or slow for a moment: a connection refused, reset
// or timed out, a name not resolved, the store's 5xx words or its slow-down, a
// refusal (403: on a request with no body, as a Stat, restic's S3 client
// says "Access Denied" whatever the store's reason, a clock off by more
// than the store allows among them), or a command ended at the Job's time
// or a lock not got.
var passing = regexp.MustCompile(`(?i)access denied|forbidden|too many requests|service unavailable|bad gateway|gateway timeout|slow ?down|internal ?(server )?error|` +
	`connection (refused|reset)|broken pipe|no such host|server misbehaving|temporary failure|network is unreachable|no route to host|` +
	`i/o timeout|deadline exceeded|tls handshake timeout|unexpected eof|requesttimetooskewed|request ?timeout|` +
	`was ended at nine tenths of the job's|no time was left for restic|and the repository is still locked`)

// retryable says a step's Job failed of a kind its next try may well not:
// session-tier's own line, with what restic said, speaks of the store as
// passing. Not a Job the cluster ended: that is told by the cluster's
// words, as before. Taking a lasting failure for one is a notice one try
// late; the next try fails it too.
func retryable(j kube.JobEnded) bool {
	w := j.Why
	if w == nil || w.Killed != "" || w.NeverRan || w.PodReason == "Evicted" || j.ExitCode == nil || *j.ExitCode != 1 {
		return false
	}
	said := strings.TrimSpace(w.TerminationMessage)
	if said == "" && len(w.LogTail) > 0 {
		said = strings.TrimSpace(w.LogTail[len(w.LogTail)-1])
	}
	return strings.HasPrefix(said[strings.LastIndexByte(said, '\n')+1:], "session-tier: ") && passing.MatchString(said)
}

// held is the session's entry held for its next try of step, and its group.
func (st *storageState) held(step, session string) (*storageGroup, *storageSession) {
	for _, g := range st.Groups {
		if s := g.session(session); g.Step == step && s != nil && s.Held {
			return g, s
		}
	}
	return nil, nil
}

// failing says the session's step failed before and is on record in a
// group (held, waiting to be told, or told).
func (st *storageState) failing(step, session string) bool {
	for _, g := range st.Groups {
		if g.Step == step && g.session(session) != nil {
			return true
		}
	}
	return false
}

// stepWords is a step as the owner reads it.
func stepWords(step string) string {
	switch step {
	case "copy":
		return "copy to the store"
	case "restore":
		return "restore from the store"
	case "archive":
		return "archive"
	case "forget":
		return "forget of the archive"
	}
	return line(step, 20) + " step"
}

var (
	// storeAddress is the shape of a repository's or an endpoint's
	// address (s3:https://..., rest:http://..., gs:bucket:/x): the store's
	// name is not carried (ADR 0048).
	storeAddress = regexp.MustCompile(`\b[a-z][a-z0-9+.-]*:(//)?[^\s,;)]+`)
	longHex      = regexp.MustCompile(`\b[0-9a-f]{12,}\b`)
	hexWord      = regexp.MustCompile(`\b[0-9a-f]{6,}\b`)
	uuidShape    = regexp.MustCompile(`\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	numbers      = regexp.MustCompile(`[0-9]+(\.[0-9]+)?`)
)

// stepReason is why a step's Job failed: the line session-tier's fail()
// wrote (its termination message, a line of its own), as far as it is
// session-tier's own words (what restic said, after "; restic said:",
// stays in the log: ADR 0048), the store's address taken out and
// identifiers cut to their start; and the kind of failure: those words
// with numbers and identifiers taken out. A Job the cluster ended (killed,
// evicted, at its deadline, never run) or one that did not end through
// fail() (its exit code not session-tier's 1 or 2) is told by the
// cluster's words, which are its kind too.
func stepReason(j kube.JobEnded) (reason, kind string) {
	cluster := "the Job " + clusterWords(j)
	w := j.Why
	if w == nil || w.Killed != "" || w.NeverRan || w.PodReason == "Evicted" || j.Reason == "DeadlineExceeded" ||
		j.ExitCode == nil || *j.ExitCode != 1 && *j.ExitCode != 2 {
		return cluster, cluster
	}
	said := strings.TrimSpace(w.TerminationMessage)
	if said == "" && len(w.LogTail) > 0 {
		said = strings.TrimSpace(w.LogTail[len(w.LogTail)-1])
	}
	if k := strings.LastIndexByte(said, '\n'); k >= 0 {
		said = strings.TrimSpace(said[k+1:])
	}
	l, ok := strings.CutPrefix(said, "session-tier: ")
	if k := strings.Index(l, "; restic said:"); k >= 0 {
		l = l[:k]
	}
	if !ok || strings.TrimSpace(l) == "" {
		return cluster, cluster
	}
	l = storeAddress.ReplaceAllString(l, "(the store)")
	// The kind: identifiers (hex of six or more with a letter) and
	// numbers taken out, before the words are cut.
	kind = hexWord.ReplaceAllStringFunc(uuidShape.ReplaceAllString(l, "ID"), func(s string) string {
		if !strings.ContainsAny(s, "abcdef") {
			return s
		}
		return "ID"
	})
	kind = numbers.ReplaceAllString(line(kind, 300), "N")
	l = uuidShape.ReplaceAllStringFunc(l, func(s string) string { return s[:8] })
	l = longHex.ReplaceAllStringFunc(l, func(s string) string {
		if !strings.ContainsAny(s, "abcdef") {
			return s // a number
		}
		return s[:8] + "…"
	})
	return line(l, 300), kind
}

// clusterWords is how the cluster says a Job ended: its reason, exit
// code, the pod's and container's words, a kill.
func clusterWords(j kube.JobEnded) string {
	how := j.Reason
	if j.ExitCode != nil {
		how += fmt.Sprintf(", exit code %d", *j.ExitCode)
	}
	if w := j.Why; w != nil {
		for _, r := range []string{w.PodReason, w.Termination} {
			if r != "" && r != j.Reason && kubeWord.MatchString(r) {
				how += ", " + r
			}
		}
		if w.Killed != "" {
			how += ", killed for its " + w.Killed
		}
		if w.NeverRan {
			how += ", its container never started"
		}
	}
	return strings.TrimPrefix(how, ", ")
}

func (n *Notifier) storage(ctx context.Context) (*storageState, error) {
	var st storageState
	if _, err := n.Log.Mark(ctx, StorageMark, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

// storageEnded takes in a step's Job's end: a success forgets the
// session's failures of that step; a failure is told (its second), held
// for the next notice of its kind, or withheld. It says whether r was
// such a Job's end. A failure the dispatcher caused (it ended the Job) is
// not one. After, the maintenance window that held it, is for a failure
// taken in at the window's settling, past the place the state has reached
// (ADR 0135): its records' IDs are the window's.
func (n *Notifier) storageEnded(ctx context.Context, r dispatch.Record, no Notice, after string) (bool, error) {
	if r.Type != kube.TypeJobEnded {
		return false, nil
	}
	var j kube.JobEnded
	if json.Unmarshal(r.Data, &j) != nil {
		return false, nil
	}
	step, last, ok := storageStep(j)
	if !ok || j.Outcome == "failed" && j.EndedBy != "" {
		return false, nil
	}
	st, err := n.storage(ctx)
	if err != nil {
		return true, err
	}
	suffix := ""
	if after == "" {
		if r.Seq <= st.Applied {
			return true, nil // taken in, and its record made, before a restart
		}
		st.Applied = r.Seq
	} else {
		suffix = "/after/" + after
	}
	now := n.now()
	st.prune(now)
	if j.Outcome != "failed" {
		if last {
			if told := st.succeeded(step, j.StepOf); told != nil && n.Enabled {
				// Told failing: the next notice says it is well again.
				if err := n.recovered(ctx, storageRecovered{Step: step, Session: j.StepOf, Told: *told, At: j.Ended}); err != nil {
					return true, err
				}
			}
		}
		return true, n.Log.SetMark(ctx, StorageMark, st)
	}
	reason, kind := stepReason(j)
	// Its first failure held for this try: this one fails too, and the
	// session is told as from its first failure.
	var since time.Time
	tries := 0
	if hg, hs := st.held(step, j.StepOf); hs != nil {
		if hs.Job == j.Job {
			return true, nil // the held failure itself, taken in again: not a next try
		}
		since, tries = hs.Since, hs.Tries
		// Its group is dropped only once the next is chosen: it may be the
		// same, and keep when the kind was told.
		hg.Sessions = slices.DeleteFunc(hg.Sessions, func(x *storageSession) bool { return x == hs })
	} else if retriedSteps[step] && retryable(j) && !st.failing(step, j.StepOf) {
		// Its first failure, of a kind a retry can fix: held for its next try.
		g := st.group(step, kind, reason)
		g.Sessions = append(g.Sessions, &storageSession{ID: j.StepOf, Job: j.Job, Since: j.Ended, Last: j.Ended, Tries: 1, Reason: reason, Held: true})
		why := fmt.Sprintf("the %s of session %s failed once, of a kind a retry can fix (the store unreachable or refusing for a moment); "+
			"it is told only if the session's next try fails too", stepWords(step), short(j.StepOf))
		if err := n.give(ctx, r, no, giving{once: why, suffix: suffix}); err != nil {
			return true, err
		}
		return true, n.Log.SetMark(ctx, StorageMark, st)
	}
	g := st.group(step, kind, reason)
	s := g.session(j.StepOf)
	if s == nil {
		s = &storageSession{ID: j.StepOf, Since: j.Ended, Tries: tries}
		if !since.IsZero() {
			s.Since = since
		}
		g.Sessions = append(g.Sessions, s)
	}
	st.drop()
	s.Job, s.Seq, s.Last, s.Tries, s.Reason = j.Job, r.Seq, j.Ended, s.Tries+1, reason
	var why string
	switch {
	case s.Told == nil && g.Batch == nil:
		// The first to be told next: its notice, at the batch's end, is
		// this event's.
		g.Batch = &storageEvent{ID: r.ID + suffix, Seq: r.Seq, Subject: r.Subject}
		g.Due = now.Add(StorageWindow)
		if g.Told != nil {
			g.Due = now.Add(StorageBatch)
		}
		return true, n.Log.SetMark(ctx, StorageMark, st)
	case s.Told == nil:
		why = fmt.Sprintf("the %s of session %s failed; it is told at %s, in one notice with the other sessions whose %s fails the same way until then (notice %s)",
			stepWords(step), short(s.ID), at(g.Due), stepWords(step), TaskID(g.Batch.ID))
	case s.Again == nil && !j.Ended.Before(s.Since.Add(StorageAgain)):
		// Six hours of it: the owner needs to act.
		if err := n.storageTell(ctx, g, storageEvent{ID: r.ID + suffix, Seq: r.Seq, Subject: r.Subject}, true, now); err != nil {
			return true, err
		}
		return true, n.Log.SetMark(ctx, StorageMark, st)
	case s.Again == nil:
		why = fmt.Sprintf("the %s of session %s failed the same way before and was told at %s; it is told again if it still fails at %s, or once it succeeds and fails anew",
			stepWords(step), short(s.ID), at(*s.Told), at(s.Since.Add(StorageAgain)))
	default:
		why = fmt.Sprintf("the %s of session %s failed the same way before, told at %s and again at %s, after six hours; nothing more is told until it succeeds and fails anew",
			stepWords(step), short(s.ID), at(*s.Told), at(*s.Again))
	}
	// The record first: read again after a restart, the same record.
	if err := n.give(ctx, r, no, giving{once: why, suffix: suffix}); err != nil {
		return true, err
	}
	return true, n.Log.SetMark(ctx, StorageMark, st)
}

// group is the group of a step's failures of a kind, made if there is none.
func (st *storageState) group(step, kind, reason string) *storageGroup {
	for _, g := range st.Groups {
		if g.Step == step && g.Kind == kind {
			return g
		}
	}
	g := &storageGroup{Step: step, Kind: kind, Reason: reason}
	st.Groups = append(st.Groups, g)
	return g
}

// succeeded forgets a session's failures of a step; it says when the
// owner was told of them, if a notice of them went to him.
func (st *storageState) succeeded(step, session string) *time.Time {
	var told *time.Time
	for _, g := range st.Groups {
		if g.Step == step {
			g.Sessions = slices.DeleteFunc(g.Sessions, func(s *storageSession) bool {
				if s.ID == session && s.Told != nil && s.Sent && (told == nil || s.Told.Before(*told)) {
					told = s.Told
				}
				return s.ID == session
			})
		}
	}
	st.drop()
	return told
}

// prune forgets a session told of, or held, that has not failed for
// storageStale.
func (st *storageState) prune(now time.Time) {
	for _, g := range st.Groups {
		g.Sessions = slices.DeleteFunc(g.Sessions, func(s *storageSession) bool {
			return (s.Told != nil || s.Held) && now.Sub(s.Last) > storageStale
		})
	}
	st.drop()
	if len(st.Groups) > storageMost {
		st.Groups = st.Groups[len(st.Groups)-storageMost:]
	}
}

// drop forgets a group with no session left.
func (st *storageState) drop() {
	st.Groups = slices.DeleteFunc(st.Groups, func(g *storageGroup) bool { return len(g.Sessions) == 0 })
}

// storageDue tells the sessions whose batch has ended.
func (n *Notifier) storageDue(ctx context.Context) error {
	st, err := n.storage(ctx)
	if err != nil {
		return err
	}
	now := n.now()
	changed := false
	for _, g := range st.Groups {
		if g.Batch == nil || now.Before(g.Due) {
			continue
		}
		if err := n.storageTell(ctx, g, *g.Batch, false, now); err != nil {
			return err
		}
		changed = true
	}
	if !changed {
		return nil
	}
	return n.Log.SetMark(ctx, StorageMark, st)
}

// storageTell sends a notice of a group's sessions: the sessions not
// told yet, or (again) those told once that still fail.
func (n *Notifier) storageTell(ctx context.Context, g *storageGroup, e storageEvent, again bool, now time.Time) error {
	var named []*storageSession
	for _, s := range g.Sessions {
		switch {
		case !again && s.Told == nil && !s.Held:
		case again && s.Told != nil && s.Again == nil && now.Sub(s.Last) <= StorageAgain+dampSlack && !s.Last.Before(s.Since.Add(StorageAgain)):
		default:
			continue
		}
		named = append(named, s)
	}
	if !again {
		g.Batch, g.Due = nil, time.Time{}
	}
	if len(named) == 0 {
		return nil // each succeeded before its notice was due
	}
	no := n.storageNotice(g, named, again)
	ids := make([]string, 0, len(named))
	for _, s := range named {
		ids = append(ids, s.ID)
	}
	how := giving{sessions: ids}
	if again {
		how.suffix = "/again"
	}
	if err := n.give(ctx, e.record(), no, how); err != nil {
		return err
	}
	t := now
	for _, s := range named {
		if again {
			s.Again = &t
		} else {
			s.Told, s.Sent = &t, n.Enabled
		}
	}
	if g.Told == nil {
		g.Told = &t
	}
	return nil
}

// storageNotice is the notice of a group's sessions: what failed and
// why, which sessions, and what is told after; within Most, the list of
// sessions cut first.
func (n *Notifier) storageNotice(g *storageGroup, named []*storageSession, again bool) Notice {
	no := Notice{Urgency: "today", Importance: "normal"}
	what := stepWords(g.Step)
	first := named[0]
	for _, s := range named {
		if s.Since.Before(first.Since) {
			first = s
		}
	}
	// In the words of the first it names, which are its own.
	reason := cmp.Or(first.Reason, g.Reason)
	before := ""
	if g.Told != nil && !again {
		before = fmt.Sprintf(", as told at %s for others", at(*g.Told))
	}
	var head, title string
	switch {
	case len(named) == 1 && !again:
		title = fmt.Sprintf("The %s of session %s failed", what, short(first.ID))
		head = fmt.Sprintf("The %s of session %s failed at %s (the Job %s)%s: %s.", what, short(first.ID), at(first.Since), line(first.Job, 80), before, reason)
	case !again:
		title = fmt.Sprintf("The %s of %d sessions failed the same way", what, len(named))
		head = fmt.Sprintf("The %s of %d sessions failed the same way from %s%s: %s.", what, len(named), at(first.Since), before, reason)
	case len(named) == 1:
		title = fmt.Sprintf("The %s of session %s still fails after six hours", what, short(first.ID))
		head = fmt.Sprintf("The %s of session %s has failed since %s (%d tries, the latest the Job %s), as told at %s: %s.",
			what, short(first.ID), at(first.Since), first.Tries, line(first.Job, 80), at(*first.Told), reason)
	default:
		title = fmt.Sprintf("The %s of %d sessions still fails after six hours", what, len(named))
		head = fmt.Sprintf("The %s of %d sessions has failed since %s or later, as told before: %s.", what, len(named), at(first.Since), reason)
	}
	then := ""
	switch g.Step {
	case "copy":
		then = " Each volume stays on the node, and its copy is tried again at a wait that doubles to six hours."
		if len(named) == 1 {
			then = " Its volume stays on the node, and the copy is tried again at a wait that doubles to six hours."
		}
	case "restore":
		then = " A wake that waited for it is refused, saying why; the next wake tries again."
	}
	after := " Further failures the same way are recorded, not told; told once more if still failing six hours on, afresh after a success."
	if again {
		after = " That needs you: what it says, or the store. Nothing more is told of these failures until a session's step succeeds and fails anew."
	}
	where := fmt.Sprintf(" Recent runs, with any log tails: %s.", n.log(kube.TypeJobEnded))
	if !n.NoCarman && first.Seq > 0 {
		where = fmt.Sprintf(" The end record for %s, with any log tail: carman why %d.", line(first.Job, 80), first.Seq)
	}
	if n.NoCarman && len(named) == 1 {
		where = fmt.Sprintf(" Its log, while the cluster keeps the Job: %s.", n.kubectl("logs job/"+line(first.Job, 80)))
	}
	list := func(k int) string {
		if len(named) == 1 {
			return ""
		}
		var ws []string
		for _, s := range named[:k] {
			w := short(s.ID)
			if again {
				w += fmt.Sprintf(" (since %s, %d tries)", at(s.Since), s.Tries)
			}
			ws = append(ws, w)
		}
		if k < len(named) {
			ws = append(ws, fmt.Sprintf("and %d more", len(named)-k))
		}
		return " Sessions: " + strings.Join(ws, ", ") + "."
	}
	k := len(named)
	text := func() string { return head + list(k) + then + after + where }
	for k > 1 && utf8.RuneCountInString(text()) > Most {
		k--
	}
	no.Title, no.Text = title, text()
	if again {
		no.Importance = "high"
	}
	return n.fit(no, dispatch.Record{Event: dispatch.Event{Type: kube.TypeJobEnded}})
}

// storageCold gives the notice of a session's third failed copy in a
// row (cold.failed, ADR 0141): withheld when its copy's failures are told
// from its Jobs' ends (storageEnded), told otherwise. One the state has
// passed (read again after a restart) was given already. It says whether
// r was a cold.failed.
func (n *Notifier) storageCold(ctx context.Context, r dispatch.Record, no Notice) (bool, error) {
	if r.Type != TypeColdFailed {
		return false, nil
	}
	st, err := n.storage(ctx)
	if err != nil {
		return true, err
	}
	if r.Seq <= st.Applied {
		return true, nil
	}
	st.Applied = r.Seq
	why := ""
	for _, g := range st.Groups {
		s := g.session(r.Subject)
		if g.Step != "copy" || s == nil {
			continue
		}
		switch {
		case s.Held:
			why = fmt.Sprintf("the copy of session %s failed once, of a kind a retry can fix; told from its Job's end only if its next try fails too", short(r.Subject))
		case s.Told == nil:
			why = fmt.Sprintf("the copy of session %s failed, and is told from its Job's end at %s", short(r.Subject), at(g.Due))
		default:
			why = fmt.Sprintf("the copy of session %s failed, and was told from its Job's end at %s", short(r.Subject), at(*s.Told))
		}
		break
	}
	if err := n.give(ctx, r, no, giving{once: why}); err != nil {
		return true, err
	}
	return true, n.Log.SetMark(ctx, StorageMark, st)
}

// StorageRecoveredMark keeps the sessions told failing whose step then
// succeeded, not yet noted in a notice that went (ADR 0163).
const StorageRecoveredMark = "notices.storage-recovered"

// storageRecoveredMost bounds what the mark keeps, the oldest dropped and
// counted; a line names at most storageRecoveredNamed.
const (
	storageRecoveredMost  = 20
	storageRecoveredNamed = 3
)

type storageRecovered struct {
	Step    string    `json:"step"`
	Session string    `json:"session"`
	Told    time.Time `json:"told"` // when its failure was first told
	At      time.Time `json:"at"`   // when its step succeeded
}

type storageRecoveredState struct {
	Recovered []storageRecovered `json:"recovered,omitempty"`
	Dropped   int                `json:"dropped,omitempty"`
}

// recovered keeps a session told failing whose step succeeded, for the
// next notice to say; one taken in already (the log read again after a
// restart) is kept once.
func (n *Notifier) recovered(ctx context.Context, x storageRecovered) error {
	var st storageRecoveredState
	if _, err := n.Log.Mark(ctx, StorageRecoveredMark, &st); err != nil {
		return err
	}
	if slices.Contains(st.Recovered, x) {
		return nil
	}
	st.Recovered = append(st.Recovered, x)
	if over := len(st.Recovered) - storageRecoveredMost; over > 0 {
		st.Recovered, st.Dropped = st.Recovered[over:], st.Dropped+over
	}
	return n.Log.SetMark(ctx, StorageRecoveredMark, st)
}

// recoveredLine is the line that names, in the next notice handed on,
// the sessions told failing whose step has succeeded since ("" for none),
// and what it names, for carriedRecovered to forget.
func (n *Notifier) recoveredLine(ctx context.Context) (string, storageRecoveredState, error) {
	var st storageRecoveredState
	if _, err := n.Log.Mark(ctx, StorageRecoveredMark, &st); err != nil {
		return "", st, err
	}
	if len(st.Recovered) == 0 && st.Dropped == 0 {
		return "", st, nil
	}
	var items []string
	for _, x := range st.Recovered {
		if len(items) < storageRecoveredNamed {
			items = append(items, fmt.Sprintf("the %s of session %s at %s (told failing at %s)", stepWords(x.Step), short(x.Session), at(x.At), at(x.Told)))
		}
	}
	if more := len(st.Recovered) - len(items) + st.Dropped; more > 0 {
		items = append(items, fmt.Sprintf("%d more", more))
	}
	return fmt.Sprintf("Since told failing, these succeeded: %s.", strings.Join(items, ", ")), st, nil
}

// carriedRecovered forgets what a notice handed on named, and only that:
// a success taken in meanwhile is kept for the next.
func (n *Notifier) carriedRecovered(ctx context.Context, named storageRecoveredState) error {
	var st storageRecoveredState
	if _, err := n.Log.Mark(ctx, StorageRecoveredMark, &st); err != nil {
		return err
	}
	st.Recovered = slices.DeleteFunc(st.Recovered, func(x storageRecovered) bool { return slices.Contains(named.Recovered, x) })
	st.Dropped = max(st.Dropped-named.Dropped, 0)
	return n.Log.SetMark(ctx, StorageRecoveredMark, st)
}
