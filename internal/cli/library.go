package cli

import (
	"fmt"
	"net/http"
	"strconv"

	"carman/internal/memory"
	"carman/internal/server"
)

// How much of the library one night reads, and in what parts (ADR
// 0177). Both follow from the window the run has: a window
// given to a model that has a larger one makes the night's share larger, and
// a library that outgrows the share takes more nights, not a larger share.
const (
	compactWindow = "CLAUDE_CODE_AUTO_COMPACT_WINDOW" // the size the harness compacts at, in tokens
	callersWindow = "CMEM_WINDOW"                     // the same, as the caller's machine tells the service
	// unsaidWindow is taken where the run does not say its window.
	unsaidWindow = 200_000
	// leastWindow is the smallest the first harness takes.
	leastWindow = 100_000
	// notForReading is what of a window is never room for a run: the
	// harness compacts 33,000 tokens before the window's end, whatever the
	// window (2.1.356, measured), and the run's instructions and tools take
	// some 17,000.
	notForReading = 50_000
	// bytesPerToken is on the high side for entries, which are dense with
	// names and numbers.
	bytesPerToken = 3
	// oneOutput is the most bytes one command's output is shown whole:
	// over 30,000 the harness keeps it in a file and shows its beginning.
	oneOutput = 28_000
	// aroundPart is what a part's first and last lines take.
	aroundPart = 1000
	// distilOver is what makes an entry a document to distil.
	distilOver = 2500
)

// share is how many bytes of the library one run reads, half of the room
// its window has (the rest is for looking things up and for the changes),
// and part how many of them at a time.
func (c *command) share() (share, part int) {
	window := unsaidWindow
	for _, key := range []string{callersWindow, compactWindow} {
		if n, err := strconv.Atoi(c.getenv(key)); err == nil && n > 0 {
			window = n
			break
		}
	}
	share = (max(window, leastWindow) - notForReading) / 2 * bytesPerToken
	return share, min(share/8, oneOutput)
}

// readLibrary prints one part of the library, and what to do next: read the
// next part, or stop and mark what was read.
func (c *command) readLibrary(from string, long bool) error {
	share, size := c.share()
	req := server.ReadRequest{Place: from, Share: share, Size: size - aroundPart}
	if long {
		req.Over = distilOver
	}
	var part memory.LibraryPart
	if err := c.call(http.MethodPost, "/v1/reading", req, &part); err != nil {
		return err
	}
	return c.print(part, func() {
		w := c.stdout
		if long {
			fmt.Fprintf(w, "%d current entries are longer than %d characters; %d of them here, shortest first.\n", part.Total, distilOver, len(part.Entries))
		} else {
			if from == "" && part.Since == nil {
				fmt.Fprintln(w, "No run has marked any entry as read yet.")
			} else if from == "" {
				fmt.Fprintf(w, "The last run that marked what it read did on %s. This one is given what is unread or changed since first, then the rest, the longest unread first.\n",
					part.Since.At.Format("2006-01-02 15:04 MST"))
			}
			fmt.Fprintf(w, "%d of %d current entries in this part, %d of them not read before as they are now.\n", len(part.Entries), part.Total, part.New)
		}
		for _, e := range part.Entries {
			fmt.Fprintln(w, entryHeading(e))
			flags, earlier := memory.ListedFlags(e.Flags)
			if earlier > 0 {
				fmt.Fprintf(w, "    (%d earlier flags: cmem get %s)\n", earlier, e.ID)
			}
			printFlags(w, flags)
			printBody(w, e)
			for _, n := range part.Near[e.ID] {
				fmt.Fprintf(w, "    close to it, not in this part: %s: %s\n", entryHeading(n), clipWords(n.Text, 200))
			}
		}
		fmt.Fprintln(w)
		switch {
		case long && part.Done && part.Left > 0:
			fmt.Fprintf(w, "THIS RUN'S LIST ENDS HERE: this is as much as one run is given. Say in the report that %d longer entries were not looked at.\n", part.Left)
		case long && part.Left > 0:
			fmt.Fprintf(w, "%d more, longer than these: cmem consolidate entries --long --from %s\n", part.Left, part.Next)
		case long:
			fmt.Fprintln(w, "That was the last of them.")
		case !part.Done:
			fmt.Fprintf(w, "This run's reading is not done. Read the next part now, before you decide anything: cmem consolidate entries --from %s\n", part.Next)
		case part.Left == 0:
			fmt.Fprintf(w, "THIS RUN'S READING IS DONE: it was given every current entry. Now decide and make the changes, then mark what it read: cmem consolidate read %s\n", part.Place)
		default:
			fmt.Fprintf(w, "THIS RUN'S READING IS DONE: this is as much as one run is given. The %d entries left are the next run's, not this one's. "+
				"Now decide and make the changes for what was read, then mark what it read: cmem consolidate read %s\n"+
				"Say in the report that %d of %d entries were not read this time.\n", part.Left, part.Place, part.Left, part.Total)
		}
	})
}
