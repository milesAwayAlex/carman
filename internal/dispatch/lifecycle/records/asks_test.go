package records

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"carman/internal/dispatch/message"
)

// TestR7AnAskIsGivenOrRefusedByItsMessage (ADR new-carman-give): a task
// keeps its latest ask by the id of the message that carried it; the
// owner gives what it asked (not what he types), or refuses it, and an ask
// answered either way, one its task has asked again since, and one whose
// task is finished are refused, saying which. Any grant answers the open
// ask; a no does not let the session ask again before its hour; a refusal
// whose words were not sent is taken back.
func TestR7AnAskIsGivenOrRefusedByItsMessage(t *testing.T) {
	s, m, c, _ := newService(t)
	ctx := context.Background()
	pa := agent("platform")
	root := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "root", Done: "d", Agent: "platform", Budget: 10_000}))
	rs := running(t, s, root, "vol-r")
	spend(t, s, rs.ID, 900)

	must[string](t)(s.Ask(ctx, pa, rs.ID, root.ID, More{Budget: 25_000, Children: 14}, "Done: the parser. Left: the tests."))
	tk, _, _ := m.Task(ctx, root.ID)
	first := tk.Ask.Message
	if first == "" || tk.Ask.To != message.Owner || tk.Ask.Session != rs.ID || tk.Ask.More.Budget != 25_000 || tk.Ask.Answer != "" {
		t.Fatalf("the ask on the task's record: %+v", tk.Ask)
	}
	// Its message carries it by that id.
	var carried *message.Ask
	s.TellFor = func(_ context.Context, to, body, as string, a *message.Ask) (string, error) {
		carried = a
		return "", nil
	}
	c.add(61 * time.Minute)
	must[string](t)(s.Ask(ctx, pa, rs.ID, root.ID, More{Budget: 25_000, Children: 14}, "again"))
	tk, _, _ = m.Task(ctx, root.ID)
	if carried == nil || carried.Message == "" || carried.Message != tk.Ask.Message || carried.Message == first {
		t.Fatalf("the message carries the ask as %+v; the task has %+v", carried, tk.Ask)
	}
	ask := tk.Ask.Message
	s.TellFor = nil

	// Listed, and shown with where the task stands.
	all := must[[]AskView](t)(s.Asks(ctx, owner))
	if len(all) != 1 || all[0].Message != ask || all[0].State != AskOpen || all[0].Flags != "--budget 25000 --children 14" ||
		!strings.Contains(all[0].Standing, "used 900 of its budget of 10000") || !strings.Contains(all[0].Standing, "children ever made") {
		t.Fatalf("the open asks: %+v", all)
	}
	if _, err := s.Asks(ctx, pa); !errors.Is(err, ErrForbidden) {
		t.Errorf("an agent lists the owner's asks: %v", err)
	}
	if v := must[AskView](t)(s.AskOf(ctx, owner, root.ID, first)); v.State != AskReplaced || v.Latest != ask {
		t.Errorf("the ask before the latest: %+v", v)
	}
	if _, err := s.Give(ctx, owner, "", root.ID, first); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "asked again since, by "+ask) {
		t.Errorf("a give of the ask before the latest: %v", err)
	}

	// Given: what it asked, by its message's id.
	got := must[Task](t)(s.Give(ctx, owner, "", root.ID, ask))
	if got.Budget != 25_000 || got.ChildLimit != 14 || got.Ask.Answer != AskGiven || got.Ask.AnsweredBy != "owner" || !got.Asked.IsZero() {
		t.Fatalf("given: %+v", got)
	}
	if _, err := s.Give(ctx, owner, "", root.ID, ask); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "answered already: given by owner") {
		t.Errorf("a second give: %v", err)
	}
	if _, err := s.Refuse(ctx, owner, "", root.ID, ask); !errors.Is(err, ErrInvalid) {
		t.Errorf("a no after a give: %v", err)
	}
	if all := must[[]AskView](t)(s.Asks(ctx, owner)); len(all) != 0 {
		t.Errorf("a given ask is listed: %+v", all)
	}

	// Refused: answered, a give of it refused; the session may not ask
	// again before its hour.
	must[string](t)(s.Ask(ctx, pa, rs.ID, root.ID, More{Deadline: c.now().Add(5 * time.Hour)}, "Left: one review."))
	tk, _, _ = m.Task(ctx, root.ID)
	no := tk.Ask.Message
	if _, err := s.Refuse(ctx, pa, rs.ID, root.ID, no); !errors.Is(err, ErrForbidden) {
		t.Errorf("the asking session refuses its own ask: %v", err)
	}
	a := must[TaskAsk](t)(s.Refuse(ctx, owner, "", root.ID, no))
	if a.Answer != AskRefused || a.Session != rs.ID {
		t.Fatalf("refused: %+v", a)
	}
	if events(m, TaskAskRefused, root.ID) != 1 {
		t.Error("the no is not on record")
	}
	if _, err := s.Give(ctx, owner, "", root.ID, ""); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "answered already: refused by owner") {
		t.Errorf("a give of a refused ask, by its task: %v", err)
	}
	if _, err := s.Ask(ctx, pa, rs.ID, root.ID, More{Budget: 30_000}, "please"); err == nil || !strings.Contains(err.Error(), "ask again after") {
		t.Errorf("a no let it ask again at once: %v", err)
	}
	if w := RefusalWords(root.ID, a, "  Not now: finish the review first. "); w != "No to your ask for more for task "+root.ID+" (a deadline of "+a.More.Deadline.Format(time.RFC3339)+"). Not now: finish the review first." {
		t.Errorf("the words of a no: %q", w)
	}
	// Taken back when its words could not be sent: open again.
	must[bool](t)(true, s.Unrefuse(ctx, root.ID, no))
	if v := must[AskView](t)(s.AskOf(ctx, owner, root.ID, "")); v.State != AskOpen || v.Message != no {
		t.Fatalf("a no taken back: %+v", v)
	}

	// A grant of something else leaves it open; one after which the task
	// has all it asked answers it, given as asked or not.
	must[Task](t)(s.Grant(ctx, owner, "", root.ID, More{Budget: 40_000}))
	if v := must[AskView](t)(s.AskOf(ctx, owner, root.ID, no)); v.State != AskOpen {
		t.Errorf("an ask after a grant of something else: %+v", v)
	}
	must[Task](t)(s.Grant(ctx, owner, "", root.ID, More{Deadline: c.now().Add(6 * time.Hour)}))
	if v := must[AskView](t)(s.AskOf(ctx, owner, root.ID, no)); v.State != AskGiven || v.AnsweredBy != "owner" {
		t.Errorf("an ask after a grant of more than it asked: %+v", v)
	}

	// A finished task's ask is refused as settled.
	must[string](t)(s.Ask(ctx, pa, rs.ID, root.ID, More{Children: 20}, "more children"))
	must[Task](t)(s.Finish(ctx, pa, rs.ID, root.ID, Done, Result{First: "done"}))
	if v := must[AskView](t)(s.AskOf(ctx, owner, root.ID, "")); v.State != AskSettled {
		t.Errorf("a finished task's ask: %+v", v)
	}
	// An answered ask of a finished task says how it was answered.
	if v := must[AskView](t)(s.AskOf(ctx, owner, root.ID, no)); v.State != AskReplaced {
		t.Errorf("an older ask of a finished task: %+v", v)
	}
	if _, err := s.Give(ctx, owner, "", root.ID, ""); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "is done") {
		t.Errorf("a give for a finished task: %v", err)
	}
	if _, err := s.Refuse(ctx, owner, "", root.ID, ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("a no for a finished task: %v", err)
	}

	// A task with no ask on record, and an ask that was never sent.
	other := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "other", Done: "d", Agent: "platform", Budget: 1000}))
	os := running(t, s, other, "vol-o")
	if _, err := s.Give(ctx, owner, "", other.ID, ""); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "no ask on record") {
		t.Errorf("a give where none was asked: %v", err)
	}
	if _, err := s.AskOf(ctx, owner, other.ID, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("an ask where none was asked: %v", err)
	}
	s.Tell = func(context.Context, string, string) error { return errors.New("the dispatcher is down") }
	if _, err := s.Ask(ctx, pa, os.ID, other.ID, More{Budget: 2000}, "x"); err == nil {
		t.Fatal("an ask not sent")
	}
	if tk, _, _ := m.Task(ctx, other.ID); tk.Ask.Message != "" {
		t.Errorf("an ask never sent is on record: %+v", tk.Ask)
	}
	// One not sent leaves the ask before it the latest, open as it was.
	s.Tell = func(context.Context, string, string) error { return nil }
	must[string](t)(s.Ask(ctx, pa, os.ID, other.ID, More{Budget: 2000}, "x"))
	sent, _, _ := m.Task(ctx, other.ID)
	c.add(61 * time.Minute)
	s.Tell = func(context.Context, string, string) error { return errors.New("the dispatcher is down") }
	if _, err := s.Ask(ctx, pa, os.ID, other.ID, More{Budget: 3000}, "y"); err == nil {
		t.Fatal("an ask not sent")
	}
	if v := must[AskView](t)(s.AskOf(ctx, owner, other.ID, "")); v.Message != sent.Ask.Message || v.State != AskOpen || v.Flags != "--budget 2000" {
		t.Errorf("the ask before one not sent: %+v", v)
	}
}

// TestR7AChildsAskIsGivenWithinItsParentsRules (ADR new-carman-give): a
// child's ask went to its parent's session; the owner may give it, and
// the parent's session gives it by its message as task extend would,
// within what the parent has left.
func TestR7AChildsAskIsGivenWithinItsParentsRules(t *testing.T) {
	s, m, c, _ := newService(t)
	ctx := context.Background()
	pa := agent("platform")
	root := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "root", Done: "d", Agent: "platform", Budget: 10_000}))
	rs := running(t, s, root, "vol-r")
	k := must[Task](t)(child(t, s, root, "k", NewTask{Budget: 1000}))
	ks := running(t, s, k, "vol-k")
	must[string](t)(s.Ask(ctx, pa, ks.ID, k.ID, More{Budget: 50_000}, "Left: much."))
	kt, _, _ := m.Task(ctx, k.ID)
	if kt.Ask.To != message.SessionAddress(rs.ID) {
		t.Fatalf("a child's ask went to %s", kt.Ask.To)
	}
	if all := must[[]AskView](t)(s.Asks(ctx, owner)); len(all) != 0 {
		t.Errorf("a child's ask to its parent is listed as the owner's: %+v", all)
	}
	if _, err := s.Give(ctx, pa, rs.ID, k.ID, kt.Ask.Message); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "left to give") {
		t.Errorf("the parent gives past what it has: %v", err)
	}
	if v := must[AskView](t)(s.AskOf(ctx, owner, k.ID, "")); v.State != AskOpen {
		t.Errorf("a refused give answered the ask: %+v", v)
	}
	got := must[Task](t)(s.Give(ctx, owner, "", k.ID, ""))
	if got.Budget != 50_000 || got.Ask.Answer != AskGiven {
		t.Errorf("the owner gives a child's ask: %+v", got)
	}
	// The parent's session refuses its child's next ask; a session that
	// is neither its parent's nor the owner may not.
	c.add(61 * time.Minute)
	must[string](t)(s.Ask(ctx, pa, ks.ID, k.ID, More{Children: 3}, "Left: three parts."))
	other := must[Task](t)(s.Create(ctx, owner, NewTask{Title: "other", Done: "d", Agent: "platform", Budget: 1000}))
	ostr := running(t, s, other, "vol-o")
	if _, err := s.Refuse(ctx, pa, ostr.ID, k.ID, ""); !errors.Is(err, ErrForbidden) {
		t.Errorf("another task's session refuses the ask: %v", err)
	}
	if a := must[TaskAsk](t)(s.Refuse(ctx, pa, rs.ID, k.ID, "")); a.Answer != AskRefused || a.AnsweredBy != "agent/platform" {
		t.Errorf("the parent's session refuses its child's ask: %+v", a)
	}
}
