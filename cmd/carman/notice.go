package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"carman/internal/dispatch/api"
	"carman/internal/dispatch/message"
)

// showAsk names only read-only client commands. In particular, read marks
// messages read. It cannot show one, or get back one read earlier.
func showAsk(args []string) ([]string, error) {
	bad := errors.New("say: carman show MESSAGE-ID | task ID | maintenance ID | notices | improvements")
	if len(args) == 0 || len(args) > 2 {
		return nil, bad
	}
	id := args[len(args)-1]
	if id == "" || strings.HasPrefix(id, "-") {
		return nil, bad
	}
	if len(args) == 2 {
		if args[0] != "task" && args[0] != "maintenance" {
			return nil, bad
		}
		return []string{args[0], "show", id}, nil
	}
	switch id {
	case "notices":
		return []string{"notices"}, nil
	case "improvements":
		return []string{"improve", "list"}, nil
	}
	return []string{"message", id}, nil
}

var podLog = regexp.MustCompile(`^pod/[a-z0-9][a-z0-9.-]*$`)

// noticeCmd uses the same owner identity as inbox. Send the text verbatim,
// including anything that looks like a flag, with no session or addressee:
// the dispatcher resolves the original message's sender.
func noticeCmd(word string, args []string, out, errOut io.Writer) int {
	fail := func(code int, err error) int { fmt.Fprintln(errOut, "carman "+word+":", err); return code }
	if word == "reply" && (len(args) != 2 || args[0] == "" || strings.TrimSpace(args[1]) == "") {
		return fail(exitNoMatch, errors.New("say: carman reply MESSAGE-ID 'TEXT'"))
	}
	if word == "why" && (len(args) != 1 || args[0] == "") {
		return fail(exitNoMatch, errors.New("say: carman why RECORD-NUMBER or EVENT-TYPE"))
	}
	c := configFrom(os.Getenv)
	// A routine outside dispatcher messaging has no message or event
	// to fetch. Its pod's log is available with the usual cluster access.
	if word == "why" && strings.HasPrefix(args[0], "pod/") {
		if !podLog.MatchString(args[0]) {
			return fail(exitNoMatch, errors.New("say: carman why pod/NAME"))
		}
		if c.Context == "" {
			return fail(exitError, errors.New("CARMAN_CONTEXT is not set"))
		}
		cmd := exec.Command(c.Kubectl, "--context", c.Context, "--namespace", c.Namespace, "logs", args[0])
		cmd.Stdout, cmd.Stderr = out, errOut
		if err := cmd.Run(); err != nil {
			return fail(exitError, err)
		}
		return exitLeft
	}
	cl, err := asOwner(c)
	if err != nil {
		return fail(exitError, err)
	}
	ctx := context.Background()
	if word == "why" {
		if err := why(ctx, cl, args[0], out); err != nil {
			return fail(exitError, err)
		}
		return exitLeft
	}
	var res message.Result
	if err := cl.Do(ctx, http.MethodPost, "/v1/messages", nil, api.SendRequest{Answers: args[0], Body: args[1]}, &res); err != nil {
		return fail(exitError, err)
	}
	fmt.Fprintf(out, "%s %s: %s\n", res.ID, res.State, res.Detail)
	if res.State == "refused" {
		return 4
	}
	return exitLeft
}

// A notice names the exact record, even if newer Jobs have since ended.
// Some notices refer to a series instead (e.g. a renewal's attempts).
func why(ctx context.Context, cl *api.Client, ref string, out io.Writer) error {
	seq, err := strconv.ParseInt(ref, 10, 64)
	q := url.Values{"type": {ref}, "last": {"10"}}
	if err == nil {
		if seq < 1 {
			return errors.New("record numbers start at 1")
		}
		q = url.Values{"after": {strconv.FormatInt(seq-1, 10)}, "limit": {"1"}}
	}
	var records []api.Record
	if err := cl.Do(ctx, http.MethodGet, "/v1/events", q, nil, &records); err != nil {
		return err
	}
	if len(records) == 0 || (seq > 0 && records[0].Seq != seq) {
		return fmt.Errorf("no record for %s in the dispatcher's log", ref)
	}
	for _, r := range records {
		fmt.Fprintf(out, "%d  %s  %s  %s  %s\n", r.Seq, r.Time.UTC().Format(time.RFC3339), r.Type, r.Subject, r.Source)
		if len(r.Data) == 0 {
			continue
		}
		var body bytes.Buffer
		if err := json.Indent(&body, r.Data, "", "  "); err != nil {
			return err
		}
		fmt.Fprintln(out, body.String())
	}
	return nil
}
