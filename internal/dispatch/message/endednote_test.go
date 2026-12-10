package message

import (
	"strings"
	"testing"
	"time"
)

// TestEndedNote: what a session opened again after its pod went is told
// (ADR new-reopen-ended): with no command it registered running there, the general
// line alone; with some, each with when it started, and the general line
// for the rest. A few lines either way.
func TestEndedNote(t *testing.T) {
	plain := EndedNote("this pod restarted at "+NoteTime(time.Date(2026, 12, 10, 20, 14, 0, 0, time.FixedZone("PST", -8*3600))), nil)
	if !strings.HasPrefix(plain, "The dispatcher: this pod restarted at 2026-12-11 04:14 UTC. Any background shell, monitor or watcher you started there is gone") ||
		!strings.Contains(plain, "timed messages, watches (dispatcher watch) and child tasks are kept") ||
		!strings.HasSuffix(plain, "Check what you were waiting on, and start again what you still need.") || strings.Contains(plain, "registered") {
		t.Errorf("with no command: %q", plain)
	}
	since := time.Date(2026, 12, 10, 19, 52, 0, 0, time.UTC)
	with := EndedNote("your pod ended", []RanCommand{{Cmd: "scripts/test.sh --strict", Started: since}, {Cmd: "sleep 600", Started: since.Add(time.Minute)}})
	lines := strings.Split(with, "\n")
	if len(lines) != 4 || !strings.HasSuffix(lines[0], "These commands you registered with `dispatcher run --detach` were running and ended there; their ends will not wake you:") ||
		lines[1] != "- `scripts/test.sh --strict` (since 2026-12-10 19:52 UTC)" || lines[2] != "- `sleep 600` (since 2026-12-10 19:53 UTC)" ||
		!strings.HasPrefix(lines[3], "Any other background shell, monitor or watcher you started there is gone too. Your timed messages") {
		t.Errorf("with commands:\n%s", with)
	}
}
