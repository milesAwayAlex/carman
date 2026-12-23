package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"carman/internal/memory"
)

// How much of the library one night reads, and in what parts (ADR
// new-library-in-parts). Both follow from the window the run has: a window
// given to a model that has a larger one makes the night's share larger, and
// a library that outgrows the share takes more nights, not a larger share.
const (
	compactWindow = "CLAUDE_CODE_AUTO_COMPACT_WINDOW" // the size the harness compacts at, in tokens
	callersWindow = "CMEM_WINDOW"                     // the same, as the caller's machine tells the service
	// unsaidWindow is taken where the run does not say its window: the
	// smallest a harness here works in.
	unsaidWindow = 200_000
	// charsPerToken is on the low side for entries, which are dense with
	// names and numbers.
	charsPerToken = 3
	// oneOutput is the most characters one command's output is shown whole:
	// over 30,000 the harness keeps it in a file and shows its beginning.
	oneOutput = 28_000
	// distilOver is what makes an entry a document to distil.
	distilOver = 2500
)

// share is how many characters of the library one run reads, half of its
// window (the rest is for its instructions, for looking things up and for
// the changes), and part how many of them at a time.
func (c *command) share() (share, part int) {
	window := unsaidWindow
	for _, key := range []string{callersWindow, compactWindow} {
		if n, err := strconv.Atoi(c.getenv(key)); err == nil && n > 0 {
			window = n
			break
		}
	}
	share = window / 2 * charsPerToken
	return share, min(share/8, oneOutput)
}

// readLibrary prints one part of the library, and what to do next: read the
// next part, or stop and mark what was read.
func (c *command) readLibrary(from string, long bool) error {
	share, size := c.share()
	query := url.Values{"from": {from}, "size": {strconv.Itoa(size)}}
	if long {
		query.Set("over", strconv.Itoa(distilOver))
	}
	var part memory.LibraryPart
	if err := c.call(http.MethodGet, "/v1/reading?"+query.Encode(), nil, &part); err != nil {
		return err
	}
	return c.print(part, func() {
		w := c.stdout
		if long {
			fmt.Fprintf(w, "%d current entries are longer than %d characters; %d of them here, shortest first.\n", part.Total, distilOver, len(part.Entries))
		} else {
			if from == "" {
				if part.Since == nil {
					fmt.Fprintf(w, "The library has %d current entries. No run has marked any as read yet: this one begins with the oldest.\n", part.Total)
				} else {
					fmt.Fprintf(w, "The library has %d current entries. It was last marked as read on %s: this run reads what is new since, then the older ones from where that run stopped.\n",
						part.Total, part.Since.At.Format("2006-01-02 15:04 MST"))
				}
			}
			fmt.Fprintf(w, "%d entries in this part, %d of them new since the last mark.\n", len(part.Entries), part.New)
		}
		for _, e := range part.Entries {
			printEntry(w, e)
			for _, n := range part.Near[e.ID] {
				fmt.Fprintf(w, "    close to it, not in this part: %s: %s\n", entryHeading(n), clipWords(n.Text, 200))
			}
		}
		fmt.Fprintln(w)
		switch {
		case long && part.Left > 0:
			fmt.Fprintf(w, "%d more, longer than these: cmem consolidate entries --long --from %s\n", part.Left, part.Place)
		case long:
			fmt.Fprintln(w, "That was the last of them.")
		case part.Left == 0:
			fmt.Fprintf(w, "THIS RUN'S READING IS DONE: it was given the whole library. Now decide and make the changes, then mark how far it read: cmem consolidate read %s\n", part.Place)
		case part.Read >= share:
			fmt.Fprintf(w, "THIS RUN'S READING IS DONE: this is as much as one run reads. The %d entries left are the next run's, not this one's. "+
				"Now decide and make the changes for what was read, then mark how far it read: cmem consolidate read %s\n"+
				"Say in the report that %d of %d entries were not read this time.\n", part.Left, part.Place, part.Left, part.Total)
		default:
			fmt.Fprintf(w, "This run's reading is not done. Read the next part now, before you decide anything: cmem consolidate entries --from %s\n", part.Place)
		}
	})
}
