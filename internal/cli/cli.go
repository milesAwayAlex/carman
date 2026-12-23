// Package cli is the cmem command: the memory service itself (cmem serve) and
// the client an agent or a person uses from a shell.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"carman/internal/memory"
	"carman/internal/server"
)

// usage is what `cmem help` prints: what an agent at work needs, and no more.
// The rest is under `cmem help all`. It was one page once; agents asked to
// use the memory read eighty lines to find the four commands they wanted.
const usage = `cmem is your long-term memory: what is learned in one session is there in
the next, in every repository.

Find:
  cmem recall WORDS...
        Search what applies in this repository and everywhere. Say what you are
        doing or looking for, in plain words:
            cmem recall arm node pools
        A result shows what the entry is about and, for a long entry, the
        passage that matched. The best five are shown; --limit N shows more.
        --everywhere also searches other repositories.
  cmem get ID
        Read one entry. A long one comes a page at a time; each page ends with
        the command for the next. --from N starts at character N, and --to M
        stops before character M.
  cmem get --find WORDS ID
        Show only the parts of a long entry that the words point at, in the
        order they come. The words need no quotes; a part need not have all
        of them, and rarer words and words in headings count for more.
  cmem get --outline ID
        A map of a long entry: where each part starts and how it begins.

Remember:
  cmem note --kind KIND (--here | --global) (--human NAME | --evidence "...") TEXT...
        Record one thing, in a sentence or two that will make sense on its own
        months from now:
            cmem note --kind pitfall --here --human Alex "Run tofu fmt -recursive before every commit."
        KIND        preference (how someone wants things done), pitfall (a
                    mistake to avoid), procedure (how to do something), or fact.
        --here      it is true of this repository only (CMEM_SCOPE's where set;
                    refused in no repository: name one with --scope).
        --global    it would also hold in another repository.
        --human NAME    the user told you or corrected you. Use their name, or
                    "user". Only a session with a person in it can say this.
        --evidence "what you saw"    you found it out yourself. It is stored as
                    unverified until something confirms it.
        If memory already holds something close, the note is held and you are
        shown what it is close to. Say which it is and run it again:
        --replaces ID   yours corrects or updates that entry. The old one stays
                    in history; yours takes its place and keeps its scope.
        --separate  yours says something else, or adds a rule beside it.
        To correct one thing in a long entry without replacing all of it:
        --amends ID     your note stands beside that entry, which is kept and
                    marked as corrected in part, pointing at your note. The
                    note is for whoever the entry is for; no --here or --global.
        To add detail to an entry, correcting nothing in it:
        --adds-to ID    your note stands beside that entry, which is kept and
                    marked as added to, pointing at your note. It is not
                    marked as corrected. No --here or --global.
        Memory is for what would help another agent on another task. Not
        for it: an instruction for one job or agent (change that job's
        definition), the present state of a system (ask the system), why
        something was built as it is (the project's decision records).
  cmem flag ID REASON...
        An entry is wrong or out of date and you do not know what is right.

Flags may come before or after the other words. Add --json for machine output.
` + "`cmem help all`" + ` lists the rest: recording a finished task, consolidation, the
session hook, importing another memory, and running the service.
`

// usageRest is what `cmem help all` adds.
const usageRest = `
Other writing:
  cmem record --outcome passed|failed|unverified [--task-id ID] [--session-id ID]
              [--scope TAG]... [--cost USD]
        Store the record of a finished task, read from standard input.
  cmem note ... --scope TAG
        A scope by name, where --here and --global will not do.
  cmem import [--scope TAG]... [--global FILE]... [--globals-only]
              [--human NAME] [--separate] [--dry-run] claude-code DIR
        Copy the memories in a Claude Code memory directory
        (~/.claude/projects/PROJECT/memory) into cmem, as told by NAME.
        Files named with --global apply everywhere and get no scope; the rest
        get --scope, or are left out with --globals-only. Safe to run twice:
        what is close to an entry already here is skipped. --separate stores
        such a memory anyway.

Other reading:
  cmem recall [--scope TAG]... [--kind KIND]... [--as-of TIME] [--limit N] [--long] WORDS...

Consolidation role only. Every change belongs to a run, which is logged,
capped, and can be reverted as a unit:
  cmem consolidate start PURPOSE...
        Open a run. Prints its ID, which the commands below take as --run.
  cmem consolidate entries [--from PLACE]
        The current entries, a part at a time, with their sources, the flags
        against them and the entries closest to each. The last line gives
        the command for the next part, or says that this is as much as one
        run is given.
  cmem consolidate entries --long [--from ID]
        The long entries alone, shortest first, for distilling.
  cmem consolidate read PLACE
        Mark what the run was given, up to the part PLACE, as dealt with;
        prints no entry. The next run is given the others first.
  cmem add --run RUN --kind KIND [--scope TAG]... --source EPISODE_ID... TEXT...
        A new entry resting on episodes.
  cmem add --run RUN --kind KIND --from ID TEXT...
        A lesson drawn from entry ID, a long document. It keeps what backed
        the document and is for whoever the document was for. It may not say
        a number, command or name that the document does not.
  cmem supersede ID --run RUN --kind fact --distilled TEXT...
        After its lessons are added: put a short pointer in place of the
        document ID, saying what it was and how to read it. The document
        stays in history, and cmem get ID still reads it.
  cmem supersede ID --run RUN --kind KIND [--scope TAG]... [--global]
                 [--absorb ID]... [--from ID]... [--drops 'SPECIFIC: why']...
                 [--source EPISODE_ID]... TEXT...
        A new entry in place of entry ID. --absorb merges further entries
        into it. --from ID gives it the sources of entry ID; name every entry
        whose meaning the new one carries, or it loses what backed them.
        The new entry keeps the scope of the entries it replaces. When they
        differ you must say: --scope for each tag it should have, or --global
        for an entry that applies everywhere.
        The new text must keep every number, command and identifier of the
        entries it replaces; a write that loses one is refused and says
        which. --drops 'SPECIFIC: why' leaves one out on purpose, on record.
  cmem retire ID --run RUN REASON...
        Withdraw an entry with nothing in its place.
  cmem relabel ID --run RUN [--note NOTE] REASON...
        Entry ID is marked as corrected in part by note NOTE, and the note
        corrects nothing: it adds detail. Mark it as added to instead. Name
        the note when more than one is marked as correcting the entry.
  cmem consolidate log [RUN]
        What runs changed, and what they were refused and have not done.
  cmem backup FILE
        Write the whole library, with its history, to FILE on this machine.
  cmem restore FILE DIR
        Make a library in the new directory DIR from a backup, ready to be
        served here: for when the service is out of reach, or to work offline.
  cmem routine FILE [--models A,B,C] [--budget DOLLARS]
        Carry out a routine (a prompt file) through the harness. A write that
        memory refused and that was never made is tried again with the
        refusal in hand, by the next model on the ladder, until the ladder or
        the budget ends. A rung on a tier of Codex's runs on Codex. Runs on
        this machine.
  cmem turn --which|--message MSG [--session ID]
        In an agent's pod: the harness a run for a message goes on, or
        (--message) that run on Codex: the message taken, a turn of Codex
        on it, its use recorded, its answer sent. agent-resume runs it.
  cmem routine-result [TEXT]
        In a routine's run: state its result (TEXT, or standard input): the
        first line what came of it, the rest the report. It is the run's
        result whatever is said after it; stated again, the new one stands.
  cmem routine-questions [FILE]
        Print a routine report's questions for the owner (FILE, or standard
        input): the section under a line that is only the heading
        "Question(s) for the owner", or goes on after its colon. Prints
        nothing where there is none, or it is empty or a short "none".
  cmem consolidate revert RUN REASON...
        Undo everything a run did.

For harnesses (what puts memory in front of an agent without it asking):
  cmem index [--session ID] [--scope TAG]... [--budget CHARS]
        The compact list for the start of a session.
  cmem flashback [--session ID] [--event NAME] [--scope TAG]... [--name WORD]... TEXT...
        Entries that closely match the text of a moment, such as a prompt or
        an error. Prints nothing when nothing is close enough.
  cmem scope [DIR]
        The scope tag of the repository DIR (or this directory) belongs to.
        It comes from the repository's origin remote, so it is the same in
        every checkout: repo:github.com/owner/name. Outside any repository,
        with no CMEM_SCOPE, there is none, and it says so.
  cmem hook [--part N] claude-code
        A Claude Code hook: reads the hook's JSON on standard input and answers
        with the index or a flashback, whichever fits the event. Claude Code
        keeps 10,000 characters per hook, so the index is cut to that; to give
        a session more, list the hook N times at session start as --part 1 to
        --part N and set CMEM_INDEX_PARTS=N.
  cmem hook codex
        The same for Codex (adapters/codex). The index is one text, as long
        as CMEM_INDEX_PARTS parts; a failed command is told from its output
        at PostToolUse; a reply memory bears on goes on as a blocked Stop.

Service:
  cmem serve [--listen ADDR] [--library DIR]
        Needs CMEM_TOKENS (role=token,role=token). The library is a directory
        of markdown notes in git; set it with --library or CMEM_LIBRARY.
        CMEM_RUN_CAP is how many entries one consolidation run may change
        (20 unless set). CMEM_DISPATCHER_URL is the dispatcher, asked who
        opened a conversation in which the dreamer cites the owner; unset,
        it cites nobody.
  cmem check [--library DIR]
        Report notes that were changed or removed after they were written.

Client commands need CMEM_URL and CMEM_TOKEN. Add --json for machine output.
A scope tag names what an entry is about, for example repo:carman.

`

// Run executes one cmem command and returns its exit code.
func Run(ctx context.Context, args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	return RunWith(ctx, args, getenv, nil, stdin, stdout, stderr)
}

// RunWith is Run for a caller that can list its environment (the binary
// passes os.Environ()). With a service to talk to, the command is sent there
// to be run (see remote.go); otherwise, and for what only this machine can
// do, it runs here.
func RunWith(ctx context.Context, args []string, getenv func(string) string, environ []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if code, handled := runRemote(ctx, args, getenv, environ, stdin, stdout, stderr); handled {
		return code
	}
	return runLocal(ctx, args, getenv, stdin, stdout, stderr)
}

func runLocal(ctx context.Context, args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	return run(ctx, args, getenv, stdin, stdout, stderr, nil)
}

// run executes one command with this binary's own logic. api, when set, is
// the service's handler in this same process: requests go straight to it.
func run(ctx context.Context, args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer, api http.Handler) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(stdout, usage)
		if len(args) > 1 && args[1] == "all" {
			fmt.Fprint(stdout, usageRest)
		}
		return 0
	}
	c := &command{
		ctx: ctx, getenv: getenv, stdin: stdin, stdout: stdout, stderr: stderr, api: api,
		flags: flag.NewFlagSet("cmem "+args[0], flag.ContinueOnError),
	}
	c.flags.SetOutput(stderr)
	// `cmem get --help` gets the same help as `cmem help`, not a list of
	// flags in the flag package's own spelling.
	c.flags.Usage = func() {}

	commands := map[string]func([]string) error{
		"serve": c.serve, "recall": c.recall, "get": c.get, "note": c.note,
		"flag": c.flag, "record": c.record, "add": c.add, "supersede": c.supersede,
		"index": c.index, "flashback": c.flashback, "hook": c.hook, "check": c.check,
		"retire": c.retire, "consolidate": c.consolidate, "import": c.importMemory, "scope": c.scope,
		"routine": c.routine, "routine-result": c.routineResult, "routine-questions": c.routineQuestions, "turn": c.turn, "relabel": c.relabel, "backup": c.backup, "restore": c.restore,
	}
	run, ok := commands[args[0]]
	if !ok {
		fmt.Fprintf(stderr, "cmem: unknown command %q. Run cmem help.\n", args[0])
		return 2
	}
	if err := run(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		var code *exitCode
		if errors.As(err, &code) {
			return code.code
		}
		fmt.Fprintf(stderr, "cmem %s: %v\n", args[0], err)
		return 1
	}
	return 0
}

type command struct {
	ctx            context.Context
	getenv         func(string) string
	stdin          io.Reader
	stdout, stderr io.Writer
	flags          *flag.FlagSet
	json           bool
	timeout        time.Duration // for calls to the service; zero means 30 seconds
	indexPart      int           // hook only: which part of the session index to print
	api            http.Handler  // set when running inside the service: requests are answered in-process
	identity       string        // the pod's own token for the dispatcher, sent with a note that cites a person
	session        string        // and the conversation that note is from
	// conversation is the lifecycle session a routine runs in
	// (CMEM_ROUTINE_SESSION); resume, that its conversation is there to go
	// on in, else the harness begins it under that id.
	conversation string
	resume       bool
	// codexThread is, on Codex, the session's conversation an attempt
	// goes on in where resume says so: the one an attempt before began,
	// marked the session's under its CODEX_HOME (ADR 0148).
	codexThread string
	// resultFile is where a routine's run keeps the result its harness
	// states (cmem routine-result), named to it as CMEM_ROUTINE_RESULT.
	resultFile string
	// rung is the ladder's rung the routine's attempt runs on (its model,
	// effort, tier and harness).
	rung rung
	// awaitServices: a routine's run, whose calls to the memory service
	// and the dispatcher are asked again while they do not answer;
	// awaitUntil, how long it waits for them, set when one first did not
	// (askAgain).
	awaitServices bool
	awaitUntil    time.Time
}

// timeZero asks for what is current now.
var timeZero time.Time

// list is a flag that may be given several times.
type list []string

func (l *list) String() string { return strings.Join(*l, ",") }
func (l *list) Set(v string) error {
	if strings.TrimSpace(v) == "" {
		return errors.New("an empty value")
	}
	*l = append(*l, v)
	return nil
}

// parse reads the flags and returns the remaining words joined as text.
func (c *command) parse(args []string) (string, error) {
	c.flags.BoolVar(&c.json, "json", false, "print JSON")
	if err := c.flags.Parse(c.flagsFirst(args)); err != nil {
		return "", err
	}
	return strings.Join(c.flags.Args(), " "), nil
}

// flagsFirst moves flags in front of the other words, so that
// `cmem get ID --from 700` means what `cmem get --from 700 ID` means. The
// flag package stops at the first word that is not a flag, and an agent
// that typed the flag last was told that no such entry exists. Everything
// after a lone -- is left as it is.
func (c *command) flagsFirst(args []string) []string {
	var flags, words []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			words = append(words, args[i:]...)
			break
		}
		name, _, hasValue := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		known := c.flags.Lookup(name)
		if !strings.HasPrefix(arg, "-") || arg == "-" || known == nil {
			words = append(words, arg)
			continue
		}
		flags = append(flags, arg)
		if boolean, ok := known.Value.(interface{ IsBoolFlag() bool }); (!ok || !boolean.IsBoolFlag()) && !hasValue && i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	return append(flags, words...)
}

func (c *command) serve(args []string) error {
	listen := c.flags.String("listen", "127.0.0.1:8377", "address to listen on")
	library := c.flags.String("library", c.getenv("CMEM_LIBRARY"), "directory holding the library")
	if _, err := c.parse(args); err != nil {
		return err
	}
	if *library == "" {
		return errors.New("say where the library is with --library or CMEM_LIBRARY")
	}
	tokens, err := server.ParseTokens(c.getenv("CMEM_TOKENS"))
	if err != nil {
		return fmt.Errorf("CMEM_TOKENS: %w", err)
	}
	store, err := memory.Open(*library)
	if err != nil {
		return err
	}
	if raw := c.getenv("CMEM_RUN_CAP"); raw != "" {
		if store.RunCap, err = strconv.Atoi(raw); err != nil || store.RunCap < 1 {
			return fmt.Errorf("CMEM_RUN_CAP must be a positive number, got %q", raw)
		}
	}

	log := slog.New(slog.NewTextHandler(c.stderr, nil))
	// Nothing else writes to the library, so what a previous stop in the
	// middle of a write left behind is put right before serving.
	recovered, err := store.Recover()
	if err != nil {
		return err
	}
	if recovered > 0 {
		log.Warn("committed notes that an unclean stop had left uncommitted", "notes", recovered)
	}
	api := server.New(store, tokens, log)
	if u := c.getenv("CMEM_DISPATCHER_URL"); u != "" {
		api.Starts = server.Dispatcher{URL: u}
	}
	srv := &http.Server{Addr: *listen, Handler: ServiceHandler(api.Handler()), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-c.ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	log.Info("cmem serving", "listen", *listen)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (c *command) recall(args []string) error {
	var scope, kinds list
	c.flags.Var(&scope, "scope", "search what applies in this scope, not the session's (repeatable)")
	c.flags.Var(&kinds, "kind", "keep entries of this kind (repeatable)")
	everywhere := c.flags.Bool("everywhere", false, "search every repository's entries, not only what applies here")
	long := c.flags.Bool("long", false, "show more of each entry's text")
	asOf := c.flags.String("as-of", "", "what was current at this RFC 3339 time")
	limit := c.flags.Int("limit", 0, "how many entries to return")
	text, err := c.parse(args)
	if err != nil {
		return err
	}
	// A session searches what applies to it: its repository's entries and
	// those that apply everywhere. Another repository's rules are not its
	// business unless it asks.
	if len(scope) == 0 && !*everywhere {
		if dir, err := c.workingDir(); err == nil {
			scope = c.sessionScope(dir)
		}
	}
	params := url.Values{"q": {text}, "scope": scope, "kind": kinds}
	if *asOf != "" {
		params.Set("as_of", *asOf)
	}
	if *limit > 0 {
		params.Set("limit", strconv.Itoa(*limit))
	}
	if c.json || *long {
		var entries []memory.Entry
		if err := c.call(http.MethodGet, "/v1/recall?"+params.Encode(), nil, &entries); err != nil {
			return err
		}
		return c.print(entries, func() {
			for _, e := range entries {
				printEntry(c.stdout, e)
			}
			if len(entries) == 0 {
				fmt.Fprintln(c.stdout, "Nothing in memory matches.")
			}
		})
	}
	params.Set("found", "1")
	var found server.Found
	if err := c.call(http.MethodGet, "/v1/recall?"+params.Encode(), nil, &found); err != nil {
		return err
	}
	where := "here"
	if *everywhere {
		where = "anywhere"
	}
	// A question about another repository's work is best answered by that
	// repository's entries, which a session does not search unless it asks.
	// Say so when the best matches anywhere are not among those found here.
	elsewhere := func() (said bool) {
		if len(scope) == 0 {
			return false
		}
		params.Del("scope")
		params.Set("limit", "2")
		var all server.Found
		if err := c.call(http.MethodGet, "/v1/recall?"+params.Encode(), nil, &all); err != nil || all.Weak {
			return false
		}
		here := map[string]bool{}
		for _, e := range found.Entries {
			here[e.ID] = true
		}
		var repositories []string
		for _, e := range all.Entries {
			if !here[e.ID] {
				repositories = append(repositories, strings.Join(e.Scope, ", "))
			}
		}
		if len(repositories) > 0 {
			slices.Sort(repositories)
			fmt.Fprintf(c.stdout, "Not searched: entries about other repositories (%s), where these words match better than anything here. "+
				"`cmem recall --everywhere WORDS` searches them too.\n", strings.Join(slices.Compact(repositories), "; "))
		}
		return len(repositories) > 0
	}
	if len(found.Entries) == 0 {
		// Search is by shared words, so a note phrased differently from the
		// question is missed. Say how much memory holds, so that a miss in
		// wording is not mistaken for an empty memory.
		var held server.IndexResponse
		if err := c.call(http.MethodPost, "/v1/index", server.IndexRequest{Scope: scope, Budget: 1}, &held); err != nil {
			return err
		}
		pointed := elsewhere()
		switch {
		case held.Total == 0:
			fmt.Fprintf(c.stdout, "Nothing in memory matches, and memory holds no entries %s.\n", where)
		case pointed:
			fmt.Fprintf(c.stdout, "None of the %d entries that apply here shares a word with that.\n", held.Total)
		default:
			fmt.Fprintf(c.stdout, "None of the %d entries %s shares a word with that. Search is by shared words: try the words "+
				"the entry itself would use. `cmem index` lists what memory holds.\n", held.Total, where)
		}
		return nil
	}
	// The pointer to other repositories comes first: it is the likelier
	// answer, and under a list of lesser matches it was passed over.
	pointed := elsewhere()
	if found.Weak {
		if pointed {
			// And the near misses, which were read as noise, are left out.
			fmt.Fprintln(c.stdout, "Nothing in memory that applies here matches that well.")
			return nil
		}
		found.Entries = found.Entries[:min(len(found.Entries), 3)]
		fmt.Fprintln(c.stdout, "Nothing in memory that applies here matches that well. The nearest, which share only a few of its words:")
	}
	if pointed {
		fmt.Fprintln(c.stdout, "What applies here:")
	}
	for _, e := range found.Entries {
		printFound(c.stdout, e)
	}
	// What was left out: entries that match about as well, which a larger
	// limit shows, and entries that share a word or two, which it does not.
	footer := fmt.Sprintf("%d shown, best first", len(found.Entries))
	if more := found.Near - len(found.Entries); more > 0 && !found.Weak {
		footer += fmt.Sprintf("; %d more match about as well (`--limit %d` shows them)", more, min(found.Near, 20))
	}
	if far := found.Total - max(found.Near, len(found.Entries)); far > 0 {
		footer += fmt.Sprintf("; %d others share only a word or two with this and are left out", far)
	}
	fmt.Fprintf(c.stdout, "%s. %s\n", footer, howToRead)
	return nil
}

const howToRead = "`cmem get ID` reads one. For a long one, `cmem get --find WORDS ID` finds a part and `cmem get --outline ID` maps it."

// printFound is one search result: enough to tell whether it is the entry
// wanted, and for a long entry, where in it the question's words are.
func printFound(w io.Writer, e memory.Entry) {
	fmt.Fprintln(w, entryHeading(e))
	fmt.Fprintf(w, "    %s\n", strings.Join(strings.Fields(e.Text), " "))
	printFlags(w, e.Flags)
	for _, p := range e.Passages {
		fmt.Fprintf(w, "    at character %d: %s\n", p.At, strings.Join(strings.Fields(p.Text), " "))
	}
	if e.TextLength > 0 {
		fmt.Fprintf(w, "    (its opening; the entry is %d characters)\n", e.TextLength)
	}
}

// entryHeading is the line that identifies an entry: its ID, kind, whether it
// is unverified or disputed (nothing is said when it is neither), where it
// applies and when it was written.
func entryHeading(e memory.Entry) string {
	line := e.ID + "  " + string(e.Kind)
	if e.Status == memory.StatusUnverified {
		line += ", unverified"
	}
	if mark := standing(e); mark != "" {
		line += ", " + mark
	}
	if len(e.Scope) > 0 {
		line += "  [" + strings.Join(e.Scope, ", ") + "]"
	} else {
		line += "  [everywhere]"
	}
	// When it was written down, which for an imported or long-kept entry is
	// not when what it describes happened.
	return line + "  recorded " + e.CreatedAt.Format("2006-01-02")
}

// clipWords is the opening paragraph of a text on one line, cut between
// words when it is longer than limit.
func clipWords(text string, limit int) string {
	opening, _, _ := strings.Cut(strings.TrimSpace(text), "\n\n")
	line := strings.Join(strings.Fields(opening), " ")
	if runes := []rune(line); len(runes) > limit {
		line = string(runes[:limit])
		if cut := strings.LastIndex(line, " "); cut > limit/2 {
			line = line[:cut]
		}
		line = strings.TrimRight(line, " ,;:(") + " …"
	}
	return line
}

// whose says who raised a flag, in words a reader need not know the roles for.
func whose(origin memory.Origin) string {
	switch string(origin) {
	case "laptop":
		return "a session with a person in it"
	case "worker":
		return "an unattended agent"
	case "dreamer":
		return "consolidation"
	}
	return string(origin)
}

// standing is what the flags against an entry come to, in a word or two: it
// is said to be wrong, or one thing in it has been corrected, or a note adds
// to it. The pointers themselves are shown with the entry (printFlags).
func standing(e memory.Entry) string {
	marks := map[string]bool{}
	for _, f := range e.Flags {
		marks[f.Relation] = true
	}
	switch {
	case marks[""]:
		return "disputed"
	case marks[memory.RelationAmends]:
		return "corrected in part"
	case marks[memory.RelationAdds]:
		return "added to"
	}
	return ""
}

// printFlags says what has been reported against an entry. It comes before
// the entry's text: a reader should know that part of what follows is out of
// date before reading it, not after.
func printFlags(w io.Writer, flags []memory.Flag) {
	for _, f := range flags {
		reason := strings.Join(strings.Fields(f.Reason), " ")
		if f.Relation == "" {
			reason = "Flagged as wrong: " + reason
		}
		relabelled := ""
		if r := f.Relabelled; r != nil {
			relabelled = fmt.Sprintf("; consolidation run %s found that it corrects nothing", r.Run)
		}
		fmt.Fprintf(w, "    %s (from %s, %s%s)\n", reason, whose(f.Origin), f.CreatedAt.Format("2006-01-02"), relabelled)
	}
}

// entryID is the shape of the ID the service gives every note.
var entryID = regexp.MustCompile(`^\d{8}-\d{6}-[a-z2-7]{4}$`)

// longEntry is the length from which an entry is a document and not a
// lesson: replacing it with a short note is questioned.
const longEntry = 2000

// getPage is how many characters of an entry one `cmem get` asks for. The
// service may give fewer; the page says where the next one starts.
const getPage = 8000

// getMost is the most one `cmem get --from A --to B` returns: about what a
// harness shows of one command's output before it puts the rest in a file.
const getMost = 24000

func (c *command) get(args []string) error {
	from := c.flags.Int("from", 0, "start this many characters into the entry's text")
	find := c.flags.String("find", "", "show the passages of the entry that these words point at, not its whole text")
	outline := c.flags.Bool("outline", false, "show a map of a long entry: where each part starts and how it begins")
	to := c.flags.Int("to", 0, "with --from, stop at this character")
	if _, err := c.parse(args); err != nil {
		return err
	}
	// The ID is the word that looks like one. With --find, any other words
	// are more of what to look for: `cmem get --find quota ceiling ID` was
	// typed by every agent that tried it, and the flag only takes one word.
	id := ""
	var others []string
	for _, word := range c.flags.Args() {
		if id == "" && entryID.MatchString(word) {
			id = word
		} else {
			others = append(others, word)
		}
	}
	switch {
	case id == "" && len(others) == 1:
		id, others = others[0], nil
	case id == "":
		return errors.New("give the ID of an entry or episode, as shown in a list or a search result")
	case *find != "":
		*find = strings.TrimSpace(*find + " " + strings.Join(others, " "))
	case len(others) > 0:
		return fmt.Errorf("one ID at a time; to look for words inside the entry, use --find: cmem get --find %q %s", strings.Join(others, " "), id)
	}
	// An entry can be very long. It is read a page at a time, and the page
	// ends with the command for the next. --json gives the whole of it.
	query := ""
	switch {
	case *outline:
		query = "?outline=1"
	case *find != "":
		query = "?find=" + url.QueryEscape(*find)
	case !c.json:
		length := getPage
		if *to > *from {
			length = min(*to-max(*from, 0), getMost)
		}
		query = fmt.Sprintf("?from=%d&limit=%d", max(*from, 0), length)
	}
	var entry memory.Entry
	err := c.call(http.MethodGet, "/v1/entries/"+url.PathEscape(id)+query, nil, &entry)
	if err == nil && *outline {
		return c.print(entry, func() {
			fmt.Fprintln(c.stdout, entryHeading(entry))
			printFlags(c.stdout, entry.Flags)
			length := entry.TextLength
			if length == 0 {
				length = len([]rune(entry.Text))
			}
			fmt.Fprintf(c.stdout, "    %d characters, in parts starting at:\n", length)
			for _, p := range entry.Passages {
				fmt.Fprintf(c.stdout, "%8d  %s\n", p.At, p.Text)
			}
			fmt.Fprintf(c.stdout, "To read one part: `cmem get --from START --to NEXT-START %s`.\n", entry.ID)
		})
	}
	if err == nil && *find != "" {
		return c.print(entry, func() {
			fmt.Fprintf(c.stdout, "%s  (%d characters)\n", entryHeading(entry), entry.TextLength)
			printFlags(c.stdout, entry.Flags)
			if len(entry.Passages) == 0 {
				fmt.Fprintf(c.stdout, "No part of this entry has those words. `cmem get --outline %s` maps it; `cmem get %s` reads it from the start.\n", entry.ID, entry.ID)
				return
			}
			for _, p := range entry.Passages {
				where := fmt.Sprintf("at character %d", p.At)
				if p.Under != "" {
					where += ", under " + p.Under
				}
				fmt.Fprintf(c.stdout, "\n%s:\n    %s\n", where, strings.Join(strings.Fields(p.Text), " "))
			}
			fmt.Fprintf(c.stdout, "\nThese are the parts whose words best match, in the order they come. To read on from one: "+
				"`cmem get --from CHARACTER %s`. If none is what you wanted, `cmem get --outline %s` maps the entry.\n", entry.ID, entry.ID)
		})
	}
	if err == nil {
		return c.print(entry, func() { printEntry(c.stdout, entry) })
	}
	if !isStatus(err, http.StatusNotFound) {
		return err
	}
	var episode memory.Episode
	if err := c.call(http.MethodGet, "/v1/episodes/"+url.PathEscape(id), nil, &episode); err != nil {
		return err
	}
	return c.print(episode, func() { printEpisode(c.stdout, episode) })
}

func (c *command) note(args []string) error {
	var req server.NoteRequest
	var scope list
	c.flags.StringVar((*string)(&req.Kind), "kind", "", "fact, procedure, pitfall or preference")
	c.flags.Var(&scope, "scope", "what this is about, for example repo:carman (repeatable)")
	c.flags.StringVar(&req.Evidence, "evidence", "", "what you observed that makes you believe this")
	c.flags.StringVar(&req.Human, "human", "", "the person who told you (laptop; the dreamer: the owner, in a conversation he opened)")
	c.flags.StringVar(&req.Replaces, "replaces", "", "ID of the entry this note corrects or updates")
	c.flags.BoolVar(&req.Separate, "separate", false, "store it even though memory holds something close")
	c.flags.BoolVar(&req.Global, "global", false, "it applies everywhere; with --replaces, whatever scope the old entry had")
	here := c.flags.Bool("here", false, "it is about the repository you are in, and is shown only there")
	amends := c.flags.String("amends", "", "ID of an entry this note corrects in part; that entry is kept and flagged with a pointer to the note")
	addsTo := c.flags.String("adds-to", "", "ID of an entry this note adds to and corrects nothing in; that entry is kept and points at the note")
	whole := c.flags.Bool("whole", false, "with --replaces: the note stands for all of a long entry, not one part of it")
	c.flags.StringVar(&req.TaskID, "task-id", c.getenv("CMEM_TASK_ID"), "the task this belongs to")
	c.flags.StringVar(&req.SessionID, "session-id", c.getenv("CMEM_SESSION_ID"), "the session this belongs to")
	text, err := c.parse(args)
	if err != nil {
		return err
	}
	req.Text, req.Scope = text, scope
	if req.Human != "" {
		// Where memory has to ask who opened this conversation (the dreamer):
		// which conversation, and the pod's own token to ask with.
		if req.SessionID == "" {
			req.SessionID = c.harnessSession()
		}
		c.identity, c.session = c.dispatcherIdentity(), req.SessionID
	}
	if strings.TrimSpace(text) == "" {
		return errors.New("give the text to remember as the last words of the command. --evidence takes what you saw " +
			"that makes you believe it; the text is the thing itself")
	}
	// A long entry replaced by a shorter note is, more often than not, one
	// fact corrected and the rest of what the entry said thrown away. In the
	// benchmark every agent's first move on being corrected about one line of
	// a three-page entry was to replace the entry with a summary a fifth to
	// under half its length that said "everything else still holds".
	if req.Replaces != "" && !*whole && !c.json {
		var old memory.Entry
		if err := c.call(http.MethodGet, "/v1/entries/"+url.PathEscape(req.Replaces)+"?from=0&limit=1", nil, &old); err == nil {
			if is := len([]rune(text)); old.TextLength >= longEntry && 4*is < 3*old.TextLength {
				fmt.Fprintf(c.stdout, "Not recorded yet. Entry %s is %d characters and your note is %d: --replaces would put your note in place "+
					"of all of it.\nIf your note corrects one thing and the rest of the entry still holds, run the same command with "+
					"--amends %s in place of --replaces: the entry is kept and points at your note.\nIf your note does stand for the "+
					"whole entry, add --whole.\n", req.Replaces, old.TextLength, is, req.Replaces)
				return errors.New("not recorded: say --amends ID, or add --whole")
			}
		}
	}
	if *amends != "" && *addsTo != "" {
		return errors.New("--amends says your note corrects part of the entry; --adds-to says it corrects nothing and adds detail. Choose one")
	}
	// The note stands beside an entry: what it is to that entry.
	beside, relation, prefix := *amends, memory.RelationAmends, memory.AmendedBy
	if *addsTo != "" {
		beside, relation, prefix = *addsTo, memory.RelationAdds, memory.AddedBy
	}
	if beside != "" && req.Replaces != "" {
		return errors.New("--replaces puts the note in place of the entry; --amends and --adds-to keep the entry beside it. Choose one")
	}
	if beside != "" {
		// A correction to part of an entry stands beside it by definition,
		// and is for whoever the entry is for unless the note says otherwise.
		req.Separate = true
		if !*here && !req.Global && len(req.Scope) == 0 {
			var amended memory.Entry
			if err := c.call(http.MethodGet, "/v1/entries/"+url.PathEscape(beside)+"?from=0&limit=1", nil, &amended); err != nil {
				return err
			}
			req.Scope, req.Global = amended.Scope, len(amended.Scope) == 0
		}
	}
	// A replacement is for whoever the old entry was for. Agents pass --here
	// with --replaces out of habit, and that took a rule that applied
	// everywhere away from every repository but one.
	var hereScope []string
	if *here {
		dir, err := c.workingDir()
		if err != nil {
			return err
		}
		hereScope = c.sessionScope(dir)
		switch {
		case slices.Contains(hereScope, noRepository) && req.Replaces != "":
			hereScope = nil // a replacement keeps the old entry's scope, and there is no other to suggest
		case slices.Contains(hereScope, noRepository):
			return errors.New("--here names this repository, and this session is in none and was given no scope (CMEM_SCOPE). " +
				"Say --global if the note holds everywhere, or --scope repo:HOST/OWNER/NAME for the repository it is about " +
				"(`cmem scope` prints it in a checkout of it). A task or a queue item about one repository names it with --scope, " +
				"and its session is given it")
		case req.Replaces == "":
			req.Scope = append(req.Scope, hereScope...)
		}
	}
	// A harness can require the agent to say who a new note is for, so that
	// "everywhere" is a choice made each time and not what happens when the
	// question is skipped. A replacement keeps the old entry's scope.
	if c.getenv("CMEM_NOTE_SCOPE") == "ask" && req.Replaces == "" && !req.Global && len(req.Scope) == 0 {
		return errors.New("say who this note is for: --here if it is true of this repository only (its code, its " +
			"commands, its own conventions, something you were allowed to do in it), or --global if it would also " +
			"hold in another repository (what the user prefers, how their machine is set up, how their team or " +
			"organisation does things everywhere)")
	}
	var entry memory.Entry
	err = c.call(http.MethodPost, "/v1/notes", req, &entry)
	var refused *statusError
	switch {
	case errors.As(err, &refused) && len(refused.similar) > 0 && !c.json:
		// Said on standard output, where an agent reads results: this is a
		// question to answer, not a failure to work around.
		fmt.Fprintln(c.stdout, "Not recorded yet. Memory already holds something close:")
		for _, e := range refused.similar {
			fmt.Fprint(c.stdout, entryLine(e))
		}
		fmt.Fprintln(c.stdout, "If your note corrects or updates one of these, run the same command again with "+
			"--replaces ID. The old entry stays in history, yours becomes the current one, and it keeps the old one's "+
			"scope.\nIf it says a different thing, or adds a rule to one of these without replacing it, run the "+
			"same command again with --separate.\nIf it corrects one thing in a long entry whose rest still holds, run "+
			"it again with --amends ID: the entry is kept and points at your note.\nIf it adds detail to one of these and "+
			"corrects nothing in it, run it again with --adds-to ID: the entry is kept, points at your note, and is not "+
			"marked as corrected.\n`cmem get ID` shows an entry in full.")
		return errors.New("not recorded: say --replaces ID, --amends ID, --adds-to ID or --separate")
	case isStatus(err, http.StatusConflict) && strings.Contains(err.Error(), "cannot replace a trusted entry"):
		return fmt.Errorf("%w. Entry %s rests on what a person said or a verified task showed, and this note on "+
			"your own observation. If you believe it is wrong, run: cmem flag %s REASON", err, req.Replaces, req.Replaces)
	case err != nil:
		return err
	}
	// A partial correction, or an addition: the entry stays, and says so.
	amended := ""
	if beside != "" {
		var flagged memory.Entry
		point := server.FlagRequest{Reason: prefix + entry.ID + ": " + clipWords(entry.Text, 200), Relation: relation, Note: entry.ID}
		if err := c.call(http.MethodPost, "/v1/entries/"+url.PathEscape(beside)+"/flag", point, &flagged); err != nil {
			return fmt.Errorf("the note is stored as %s, but %s could not be given a pointer to it: %w", entry.ID, beside, err)
		}
		amended = beside
	}
	// What was replaced, in a line, so that a wrong ID is seen at once.
	replaced := ""
	if req.Replaces != "" && !c.json {
		var old memory.Entry
		if err := c.call(http.MethodGet, "/v1/entries/"+url.PathEscape(req.Replaces)+"?from=0&limit=400", nil, &old); err == nil {
			old.Text, _, _ = strings.Cut(old.Text, "\n… [characters ")
			old.Text, _, _ = strings.Cut(strings.TrimSpace(old.Text), "\n\n")
			replaced = strings.Join(strings.Fields(old.Text), " ")
		}
	}
	return c.print(entry, func() {
		fmt.Fprintln(c.stdout, "Remembered:")
		printEntry(c.stdout, entry)
		if replaced != "" {
			fmt.Fprintf(c.stdout, "It takes the place of: %s\n", replaced)
		}
		if req.Replaces != "" && len(hereScope) > 0 && !slices.Equal(entry.Scope, hereScope) {
			was := "everywhere"
			if len(entry.Scope) > 0 {
				was = "in " + strings.Join(entry.Scope, ", ")
			}
			fmt.Fprintf(c.stdout, "It applies %s, as the entry it replaces did; --here does not change who a replacement is for. "+
				"If it now holds only in this repository, say so with --scope %s.\n", was, strings.Join(hereScope, " --scope "))
		}
		switch {
		case amended != "" && relation == memory.RelationAdds:
			fmt.Fprintf(c.stdout, "%s is now marked as added to, with a pointer to this note. It is not marked as corrected.\n", amended)
		case amended != "":
			fmt.Fprintf(c.stdout, "%s is now marked as corrected in part, with a pointer to this note.\n", amended)
		}
	})
}

func (c *command) flag(args []string) error {
	if _, err := c.parse(args); err != nil {
		return err
	}
	words := c.flags.Args()
	if len(words) < 2 {
		return errors.New("give the entry ID and the reason it is wrong")
	}
	var entry memory.Entry
	req := server.FlagRequest{Reason: strings.Join(words[1:], " ")}
	if err := c.call(http.MethodPost, "/v1/entries/"+url.PathEscape(words[0])+"/flag", req, &entry); err != nil {
		return err
	}
	return c.print(entry, func() {
		fmt.Fprintf(c.stdout, "Flagged %s; it is now shown as disputed, with your reason above its text.\n", entry.ID)
		fmt.Fprintf(c.stdout, "If you know what is right, also record it: `cmem note --amends %s ...` for a part, `--replaces %s` for the whole.\n", entry.ID, entry.ID)
	})
}

func (c *command) record(args []string) error {
	var req server.EpisodeRequest
	var scope list
	c.flags.StringVar((*string)(&req.Outcome), "outcome", "", "passed, failed or unverified")
	c.flags.StringVar(&req.TaskID, "task-id", c.getenv("CMEM_TASK_ID"), "the task this belongs to")
	c.flags.StringVar(&req.SessionID, "session-id", c.getenv("CMEM_SESSION_ID"), "the session this belongs to")
	c.flags.Var(&scope, "scope", "what this is about (repeatable)")
	cost := c.flags.Float64("cost", -1, "what the task cost, in US dollars")
	if _, err := c.parse(args); err != nil {
		return err
	}
	body, err := io.ReadAll(c.stdin)
	if err != nil {
		return err
	}
	req.Body, req.Scope = strings.TrimSpace(string(body)), scope
	if *cost >= 0 {
		req.CostUSD = cost
	}
	var episode memory.Episode
	if err := c.call(http.MethodPost, "/v1/episodes", req, &episode); err != nil {
		return err
	}
	return c.print(episode, func() { fmt.Fprintf(c.stdout, "Recorded episode %s\n", episode.ID) })
}

func (c *command) add(args []string) error {
	return c.curate(args, func(string) string { return "/v1/entries" }, 0)
}

func (c *command) supersede(args []string) error {
	return c.curate(args, func(id string) string { return "/v1/entries/" + url.PathEscape(id) + "/supersede" }, 1)
}

// curate implements add and supersede. Supersede takes the ID of the entry to
// replace as its first argument, before the flags.
func (c *command) curate(args []string, path func(id string) string, leading int) error {
	if len(args) < leading {
		return errors.New("give the ID of the entry to supersede")
	}
	id := ""
	if leading == 1 {
		id, args = args[0], args[1:]
	}
	var req server.EntryRequest
	var scope, sources, from, absorbs, drops list
	c.flags.StringVar(&req.Run, "run", c.getenv("CMEM_RUN"), "the consolidation run this belongs to")
	c.flags.StringVar((*string)(&req.Kind), "kind", "", "fact, procedure, pitfall or preference")
	c.flags.Var(&scope, "scope", "what this is about (repeatable)")
	c.flags.Var(&sources, "source", "ID of an episode this rests on (repeatable)")
	c.flags.Var(&from, "from", "ID of an entry whose sources this inherits (repeatable)")
	if leading == 1 {
		c.flags.Var(&absorbs, "absorb", "ID of a further entry merged into this one (repeatable)")
		c.flags.Var(&drops, "drops", "a specific of the replaced entries left out on purpose, as 'SPECIFIC: why' (repeatable)")
		c.flags.BoolVar(&req.Distilled, "distilled", false, "the text is a pointer to a long document whose lessons this run has already added")
		c.flags.BoolVar(&req.Global, "global", false, "the new entry applies everywhere, whatever scope the old ones had")
	}
	text, err := c.parse(args)
	if err != nil {
		return err
	}
	req.Text, req.Scope, req.From, req.Absorbs, req.Drops = text, scope, from, absorbs, drops
	for _, episodeID := range sources {
		req.Sources = append(req.Sources, memory.Source{EpisodeID: episodeID})
	}
	var entry memory.Entry
	if err := c.call(http.MethodPost, path(id), req, &entry); err != nil {
		return err
	}
	return c.print(entry, func() { printEntry(c.stdout, entry) })
}

func (c *command) retire(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New("give the ID of the entry to retire, then --run RUN and the reason")
	}
	id := args[0]
	req := server.RetireRequest{}
	c.flags.StringVar(&req.Run, "run", c.getenv("CMEM_RUN"), "the consolidation run this belongs to")
	reason, err := c.parse(args[1:])
	if err != nil {
		return err
	}
	req.Reason = reason
	var entry memory.Entry
	if err := c.call(http.MethodPost, "/v1/entries/"+url.PathEscape(id)+"/retire", req, &entry); err != nil {
		return err
	}
	return c.print(entry, func() {
		fmt.Fprintln(c.stdout, "Retired:")
		printEntry(c.stdout, entry)
	})
}

// relabel says that a note marked as correcting part of an entry adds to it
// and corrects nothing, as part of a run (ADR 0044).
func (c *command) relabel(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New("give the ID of the entry marked as corrected in part, then --run RUN and the reason")
	}
	id := args[0]
	req := server.RelabelRequest{}
	c.flags.StringVar(&req.Run, "run", c.getenv("CMEM_RUN"), "the consolidation run this belongs to")
	c.flags.StringVar(&req.Note, "note", "", "the note that adds to the entry, when more than one note is marked as correcting it")
	reason, err := c.parse(args[1:])
	if err != nil {
		return err
	}
	req.Reason = reason
	var entry memory.Entry
	if err := c.call(http.MethodPost, "/v1/entries/"+url.PathEscape(id)+"/relabel", req, &entry); err != nil {
		return err
	}
	return c.print(entry, func() {
		fmt.Fprintln(c.stdout, "Relabelled:")
		fmt.Fprintln(c.stdout, entryHeading(entry))
		printFlags(c.stdout, entry.Flags)
	})
}

// consolidate holds what the consolidation role does around its changes:
// opening a run, reading what is there, and reading or undoing what runs did.
func (c *command) consolidate(args []string) error {
	from := c.flags.String("from", "", "with entries: where the part begins, as the part before it printed it")
	long := c.flags.Bool("long", false, "with entries: only long ones, shortest first, for distilling")
	text, err := c.parse(args)
	if err != nil {
		return err
	}
	words := c.flags.Args()
	if len(words) == 0 {
		return errors.New("say which: entries [--from PLACE] [--long], start PURPOSE, log [RUN], read PLACE, or revert RUN REASON")
	}
	rest := strings.TrimSpace(strings.TrimPrefix(text, words[0]))
	switch words[0] {
	case "start":
		var run memory.Run
		if err := c.call(http.MethodPost, "/v1/runs", server.RunRequest{Purpose: rest}, &run); err != nil {
			return err
		}
		return c.print(run, func() {
			fmt.Fprintf(c.stdout, "Run %s is open. It may add, replace or retire at most %d entries.\n"+
				"Pass --run %s to cmem add, cmem supersede and cmem retire.\n", run.ID, run.Cap, run.ID)
		})
	case "entries":
		return c.readLibrary(*from, *long)
	case "read":
		if len(words) != 2 {
			return errors.New("give the place the last part you read ended with")
		}
		var mark memory.Mark
		if err := c.call(http.MethodPost, "/v1/reading/mark", server.ReadRequest{Place: words[1]}, &mark); err != nil {
			return err
		}
		return c.print(mark, func() {
			fmt.Fprintf(c.stdout, "Marked as read: %d entries. Of the %d current entries, %d are still to be read, or were written or flagged since; the next run begins with them.\n",
				mark.Entries, mark.Total, mark.Unread)
		})
	case "log":
		var runs []memory.Run
		if len(words) > 1 {
			var run memory.Run
			if err := c.call(http.MethodGet, "/v1/runs/"+url.PathEscape(words[1]), nil, &run); err != nil {
				return err
			}
			runs = []memory.Run{run}
		} else if err := c.call(http.MethodGet, "/v1/runs", nil, &runs); err != nil {
			return err
		}
		return c.print(runs, func() {
			if len(runs) == 0 {
				fmt.Fprintln(c.stdout, "No consolidation run has been made.")
			}
			for _, run := range runs {
				printRun(c.stdout, run)
			}
		})
	case "revert":
		if len(words) < 3 {
			return errors.New("give the run ID and the reason for undoing it")
		}
		var run memory.Run
		req := server.RevertRequest{Reason: strings.Join(words[2:], " ")}
		if err := c.call(http.MethodPost, "/v1/runs/"+url.PathEscape(words[1])+"/revert", req, &run); err != nil {
			return err
		}
		return c.print(run, func() {
			fmt.Fprintln(c.stdout, "Reverted. What the run added is no longer current, and what it replaced or retired is current again.")
			printRun(c.stdout, run)
		})
	}
	return fmt.Errorf("unknown: %s. Say entries, start, log, read or revert", words[0])
}

func printRun(w io.Writer, run memory.Run) {
	fmt.Fprintf(w, "run %s  %s  %d of at most %d entries changed", run.ID, run.CreatedAt.Format(time.RFC3339), run.Size, run.Cap)
	if run.RevertedAt != nil {
		fmt.Fprintf(w, "  REVERTED %s: %s", run.RevertedAt.Format(time.RFC3339), run.Reverted)
	}
	fmt.Fprintf(w, "\n    %s\n", run.Purpose)
	for _, change := range run.Changes {
		text := strings.Join(strings.Fields(change.Text), " ")
		switch change.Action {
		case "supersede":
			fmt.Fprintf(w, "    - %s replaced %s: %s\n", change.Entry, strings.Join(change.Replaced, ", "), text)
			for _, d := range change.Drops {
				fmt.Fprintf(w, "        left out on purpose: %s\n", d)
			}
		case "retire":
			fmt.Fprintf(w, "    - retired %s: %s\n", change.Entry, text)
		case "relabel":
			fmt.Fprintf(w, "    - marked %s as added to, not corrected: %s\n", change.Entry, text)
		default:
			fmt.Fprintf(w, "    - added %s: %s\n", change.Entry, text)
		}
	}
	for _, refusal := range run.Unresolved {
		fmt.Fprintf(w, "    - refused, and not done since: replacing %s: %s\n", strings.Join(refusal.Entries, ", "), refusal.Reason)
	}
}

func (c *command) check(args []string) error {
	library := c.flags.String("library", c.getenv("CMEM_LIBRARY"), "directory holding the library")
	if _, err := c.parse(args); err != nil {
		return err
	}
	if *library == "" {
		return errors.New("say where the library is with --library or CMEM_LIBRARY")
	}
	store, err := memory.Open(*library)
	if err != nil {
		return err
	}
	problems, err := store.Check()
	if err != nil {
		return err
	}
	if len(problems) == 0 {
		fmt.Fprintln(c.stdout, "The library is intact: every note is as it was written.")
		return nil
	}
	for _, problem := range problems {
		fmt.Fprintln(c.stdout, problem)
	}
	return fmt.Errorf("%d problem(s) found", len(problems))
}

func (c *command) index(args []string) error {
	var req server.IndexRequest
	var scope list
	c.flags.StringVar(&req.SessionID, "session", c.getenv("CMEM_SESSION_ID"), "the session this is for")
	c.flags.Var(&scope, "scope", "the session's scope tag (repeatable)")
	c.flags.IntVar(&req.Budget, "budget", 0, "roughly how many characters of entry text to return")
	everywhere := c.flags.Bool("everywhere", false, "list every repository's entries, not only what applies here")
	if _, err := c.parse(args); err != nil {
		return err
	}
	// As recall does: what applies to the session, unless told otherwise.
	if len(scope) == 0 && !*everywhere {
		if dir, err := c.workingDir(); err == nil {
			scope = c.sessionScope(dir)
		}
	}
	req.Scope = scope
	var resp server.IndexResponse
	if err := c.call(http.MethodPost, "/v1/index", req, &resp); err != nil {
		return err
	}
	return c.print(resp, func() { fmt.Fprint(c.stdout, indexText(resp, req.Scope)) })
}

func (c *command) flashback(args []string) error {
	var req server.FlashbackRequest
	var scope, names list
	c.flags.StringVar(&req.SessionID, "session", c.getenv("CMEM_SESSION_ID"), "the session this is for")
	c.flags.StringVar(&req.Event, "event", "manual", "what prompted this, for the log")
	c.flags.Var(&scope, "scope", "the session's scope tag (repeatable)")
	c.flags.Var(&names, "name", "a word that alone makes an entry relevant, such as a command about to run (repeatable)")
	c.flags.IntVar(&req.Limit, "limit", 0, "at most this many entries")
	text, err := c.parse(args)
	if err != nil {
		return err
	}
	if text == "" {
		piped, err := io.ReadAll(c.stdin)
		if err != nil {
			return err
		}
		text = string(piped)
	}
	req.Text, req.Scope, req.Names = text, scope, names
	var entries []memory.Entry
	if err := c.call(http.MethodPost, "/v1/flashback", req, &entries); err != nil {
		return err
	}
	return c.print(entries, func() { fmt.Fprint(c.stdout, flashbackText("From memory (cmem):", entries)) })
}

// entryLine is one entry as it is put into an agent's context: as short as it
// can be while still saying what kind it is, whether it is confirmed, and how
// to look it up.
func entryLine(e memory.Entry) string {
	// An entry's first paragraph says what it is; for a long entry it is a
	// summary and the rest is detail to fetch when wanted. A line that ran on
	// into the detail would say less per character and crowd others out.
	opening, _, _ := strings.Cut(strings.TrimSpace(e.Text), "\n\n")
	text := strings.Join(strings.Fields(opening), " ")
	if runes := []rune(text); len(runes) > memory.IndexLineLimit {
		text = string(runes[:memory.IndexLineLimit])
		// Stop where a sentence does if one ends in the second half of the
		// line: half a sentence reads as a rule with its condition missing.
		if cut := strings.LastIndex(text, ". "); cut > memory.IndexLineLimit/3 {
			text = text[:cut+1]
		} else if cut := strings.LastIndex(text, " "); cut > memory.IndexLineLimit/2 {
			text = text[:cut]
		}
		text = strings.TrimRight(text, " ,;:(") + " …"
	}
	mark := ""
	if e.Status == memory.StatusUnverified {
		mark = ", unverified"
	}
	if s := standing(e); s != "" {
		mark += ", " + s
	}
	return fmt.Sprintf("- [%s%s] %s (%s)\n", e.Kind, mark, text, e.ID)
}

// indexHelpAsk replaces a sentence of the help when the harness requires a
// note to say who it is for (CMEM_NOTE_SCOPE=ask).
//
// The first wording said global was for what is "about the user or this
// machine". Agents took that at its word and kept an organisation-wide rule
// ("every JavaScript project here uses pnpm") to one repository, so it did
// not travel. The test is now whether it would hold in another repository.
const indexHelpAsk = "then who it is for: `--here` when it is true of this repository only (its code, its commands, " +
	"its own conventions, something you were allowed to do in it), or `--global` when it would also hold in " +
	"another repository (what the user prefers, how their machine is set up, how their team or organisation " +
	"does things everywhere); then where it came from, then the text: `--human NAME` when the user told you or " +
	"corrected you "

// indexHelpAskNoRepository is indexHelpAsk for a session in no repository
// that was given no scope, where --here is refused (ADR 0111).
const indexHelpAskNoRepository = "then who it is for: this session is in no repository and was given no scope, so " +
	"`--here` is refused: `--scope repo:HOST/OWNER/NAME` when it is true of one repository only (`cmem scope DIR` " +
	"prints its tag in a checkout of it), or `--global` when it would also hold in another repository (what the " +
	"user prefers, how their machine is set up, how their team or organisation does things everywhere); then " +
	"where it came from, then the text: `--human NAME` when the user told you or corrected you "

// indexHelpCorrect says how to correct an entry. It does not offer --amends
// for one fact in a long entry: a wording that did was tried on the transfer
// benchmark and changed nothing. With either text every agent's first move
// was --replaces, and what worked was the question asked at that point.
const indexHelpCorrect = "If an entry is out of date or wrong and you know what is right, record that in its place: " +
	"add `--replaces ID` to the note."

// indexHelpNotFor says what memory is not for (ADR 0044). Sessions are told
// to record what they are told, and so they recorded one scheduled job's
// instructions, which then disagreed with the job's own definition. The test
// for memory is whether another agent, doing another task, would use it.
const indexHelpNotFor = "Memory is for what would help another agent on another task. Not for it: an instruction " +
	"for one job or agent (change that job's definition), the present state of a system (ask the system), why " +
	"something was built as it is (the project's decision records). "

const indexHelpWhere = "then where it came from, then the text: `--human NAME` when the user told you or corrected you "

const indexHelp = "Search the rest with `cmem recall WORDS`. `cmem get ID` shows an entry's sources. " +
	"When you learn something worth keeping, record it with `cmem note --kind fact|procedure|pitfall|preference`, " +
	indexHelpWhere +
	"(use `user` if you do not know their name), or `--evidence \"what you saw\"` when you found it out yourself. " +
	indexHelpNotFor +
	indexHelpCorrect +
	" If you only know it is wrong, run `cmem flag ID REASON`. An entry marked unverified is an agent's own observation " +
	"that nothing has checked yet: use it, and check it first when being wrong would be costly.\n"

func indexText(resp server.IndexResponse, scope []string) string {
	var b strings.Builder
	about := scopeWords(scope)
	switch {
	case resp.Total == 0:
		fmt.Fprintf(&b, "Long-term memory (cmem) has no entries%s yet.\n", about)
	case len(resp.Entries) < resp.Total:
		fmt.Fprintf(&b, "Long-term memory (cmem): %d of %d entries%s.\n", len(resp.Entries), resp.Total, about)
	case resp.Total == 1:
		fmt.Fprintf(&b, "Long-term memory (cmem): 1 entry%s.\n", about)
	default:
		fmt.Fprintf(&b, "Long-term memory (cmem): %d entries%s.\n", resp.Total, about)
	}
	for _, e := range resp.Entries {
		b.WriteString(entryLine(e))
	}
	b.WriteString(indexHelp)
	return b.String()
}

// flashbackText is empty when there is nothing to say, so that a hook adds
// nothing to the context.
func flashbackText(heading string, entries []memory.Entry) string {
	if len(entries) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(heading + "\n")
	for _, e := range entries {
		b.WriteString(entryLine(e))
	}
	return b.String()
}

func (c *command) print(value any, text func()) error {
	if !c.json {
		text()
		return nil
	}
	enc := json.NewEncoder(c.stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(value)
}

type statusError struct {
	status  int
	message string
	similar []memory.Entry // on a refused note: the entries it is close to
}

func (e *statusError) Error() string { return e.message }

func isStatus(err error, status int) bool {
	var se *statusError
	return errors.As(err, &se) && se.status == status
}

func (c *command) call(method, path string, in, out any) error {
	base, token := c.getenv("CMEM_URL"), c.getenv("CMEM_TOKEN")
	if base == "" || token == "" {
		return errNoService
	}
	var body io.Reader
	if in != nil {
		encoded, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(c.ctx, method, strings.TrimRight(base, "/")+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.identity != "" && method == http.MethodPost {
		req.Header.Set(server.IdentityHeader, c.identity)
		if c.session != "" {
			req.Header.Set(server.SessionHeader, c.session)
		}
	}
	timeout := c.timeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	var status int
	var statusText string
	var payload io.Reader
	if c.api != nil {
		code, data := inProcess(c.api, req)
		status, statusText, payload = code, http.StatusText(code), bytes.NewReader(data)
	} else {
		resp, err := (&http.Client{Timeout: timeout}).Do(req)
		if err != nil {
			return fmt.Errorf("cannot reach the memory service at %s: %w", base, err)
		}
		defer resp.Body.Close()
		status, statusText, payload = resp.StatusCode, resp.Status, resp.Body
	}
	if status >= 300 {
		var failure struct {
			Error   string         `json:"error"`
			Similar []memory.Entry `json:"similar"`
		}
		json.NewDecoder(payload).Decode(&failure)
		if failure.Error == "" {
			failure.Error = statusText
		}
		return &statusError{status, failure.Error, failure.Similar}
	}
	return json.NewDecoder(payload).Decode(out)
}

func printEntry(w io.Writer, e memory.Entry) {
	fmt.Fprintln(w, entryHeading(e))
	printFlags(w, e.Flags)
	printBody(w, e)
}

// printBody prints an entry's text and what it stands on.
func printBody(w io.Writer, e memory.Entry) {
	fmt.Fprintf(w, "    %s\n", e.Text)

	// Where it came from, in words that say how far to trust it. A note's
	// own evidence is an episode too, but calling it "unverified" beside
	// "told by Alex" read as if the entry were in doubt.
	sources := make([]string, len(e.Sources))
	for i, src := range e.Sources {
		switch {
		case src.Human != "":
			sources[i] = "told by " + src.Human
		case src.Outcome == memory.OutcomePassed || src.Outcome == memory.OutcomeFailed:
			sources[i] = fmt.Sprintf("episode %s (%s)", src.EpisodeID, src.Outcome)
		default:
			sources[i] = fmt.Sprintf("what an agent saw (episode %s)", src.EpisodeID)
		}
	}
	fmt.Fprintf(w, "    sources: %s\n", strings.Join(sources, "; "))
	if e.Supersedes != nil {
		fmt.Fprintf(w, "    replaces %s\n", strings.Join(append([]string{*e.Supersedes}, e.Absorbs...), ", "))
	}
	if len(e.From) > 0 && e.Supersedes == nil {
		fmt.Fprintf(w, "    drawn from %s, which `cmem get` still reads\n", strings.Join(e.From, ", "))
	}
	if e.ValidTo != nil {
		fmt.Fprintf(w, "    no longer current since %s\n", e.ValidTo.Format(time.RFC3339))
	}
}

func printEpisode(w io.Writer, e memory.Episode) {
	fmt.Fprintf(w, "episode %s  %s  %s  %s", e.ID, e.Origin, e.Outcome, e.CreatedAt.Format(time.RFC3339))
	if len(e.Scope) > 0 {
		fmt.Fprintf(w, "  [%s]", strings.Join(e.Scope, ", "))
	}
	fmt.Fprintf(w, "\n%s\n", e.Body)
}
