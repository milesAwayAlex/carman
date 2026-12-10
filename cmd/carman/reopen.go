package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

// cannotOpen is how the pod says a closed session cannot be opened again
// there, and that waiting will not change it.
const cannotOpen = 6

// closed says the session is one of a standing agent's that is not
// running and has a conversation to open again: its harness was left, and
// perhaps the shell after it, which makes the pod forget its name and
// closes its window.
func (s session) closed() bool {
	return s.Standing && !s.Running && s.Name != "" && s.Pod != "" && conversationID.MatchString(s.ID)
}

// reopenInPod is what runs in a standing agent's pod before a view of a
// session the dispatcher says is not running, with the conversation's id
// and the session's name as its arguments. A session whose window is there
// (its harness left, a shell in it) or whose harness runs after all is left
// as it is: the view shows it, and opens the harness again in a window
// that only a shell is left in. One with neither is opened again with
// agent-open, on its conversation, in the directory the conversation was
// held in, and so with the model, effort and permissions a session of that
// pod gets; the pod remembers it again.
//
// The directory is read from the conversation: each of its records says
// the directory it was written in (cwd), and the one the conversation's
// folder is named for is where the harness finds it again. The folder's
// name alone does not give it back: every character that is no letter or
// digit is a dash there.
//
// Never a second harness on one conversation: a window of the name, the
// record of the session's harness, and a harness started on that
// conversation are looked for first; the pod's own opening of its
// remembered sessions at its start is waited for (agent-open --all, or
// --start and each --start-one, for half a minute at most, then by turns
// at the lock); and two terminals that
// go to one closed session at once take turns (a lock), so that the second
// finds the window the first made. Ends with 3 while the pod is still
// starting, and with 6 when the session cannot be opened again here.
const reopenInPod = `id="$1" name="$2"
tmux="${AGENT_TMUX:-$(cat /tmp/agent-tmux 2>/dev/null || echo tmux)}"
t() { "$tmux" -S "${AGENT_TMUX_SOCKET:-/tmp/tmux-$(id -u)/default}" "$@"; }
[ -f "${AGENT_READY_FILE:-/tmp/agent-session-ready}" ] && t has-session -t main 2>/dev/null ||
    { echo "this pod is still starting: it has no tmux session yet" >&2; exit 3; }
waited=0
while pgrep -f 'agent-open --(al[l]|star[t])' >/dev/null 2>&1 && [ "$waited" -lt 30 ]; do sleep 1; waited=$((waited + 1)); done
marks="${AGENT_ATTACH_DIR:-/tmp/agent-attach}"
mkdir -p "$marks" && exec 9>"$marks/reopen.lock"
! command -v flock >/dev/null 2>&1 || flock -w 30 9 || true
if t list-windows -t main -F '#{window_name}' 2>/dev/null | grep -qxF -- "$name"; then echo window; exit 0; fi
record="${AGENT_HARNESS_DIR:-/tmp/agent-harness}/$id"
if [ -r "$record" ]; then
    read -r pid start < "$record" || true
    if [ "${pid:-0}" -gt 1 ] 2>/dev/null && kill -0 "$pid" 2>/dev/null; then
        now="$(sed 's/.*) //' "/proc/$pid/stat" 2>/dev/null | cut -d' ' -f20)"
        [ -n "$now" ] && [ "$now" != "$start" ] || { echo harness; exit 0; }
    fi
fi
other="$(pgrep -f -- "(^|[ /])claude([^ /]*|/versions/[^ /]+) (.* )?(--resume|--session-id) [^ ]*$id" 2>/dev/null | head -1)"
[ -z "$other" ] || { echo "a harness in this pod has conversation $id open (process $other), in no window called $name: leave it there first" >&2; exit 6; }
file="$(ls "$HOME"/.claude/projects/*/"$id".jsonl 2>/dev/null | head -1)"
[ -n "$file" ] || { echo "this pod's home has no conversation $id: $name cannot be opened again here" >&2; exit 6; }
folder="$(basename "$(dirname "$file")")"
dir="$(grep -o '"cwd":"[^"]*"' "$file" | awk '!seen[$0]++' | cut -d'"' -f4 | while IFS= read -r d; do
    if [ "$(printf %s "$d" | sed 's/[^A-Za-z0-9]/-/g')" = "$folder" ]; then printf '%s\n' "$d"; break; fi
done)"
[ -n "$dir" ] || { echo "conversation $id does not say which directory it was held in (no cwd in it is the one its folder, $folder, is named for). By hand, in the pod: agent-open $name DIR $id" >&2; exit 6; }
[ -d "$dir" ] || { echo "$name was held in $dir, which is no longer in this pod. Make it again, or in the pod: agent-open $name DIR $id" >&2; exit 6; }
said="$(agent-open "$name" "$dir" "$id" 9>&- 2>&1)" || { echo "$said" >&2; exit 6; }
t list-windows -t main -F '#{window_name}' 2>/dev/null | grep -qxF -- "$name" || { echo "$said" >&2; echo "agent-open made no window called $name" >&2; exit 6; }
echo "opened $dir"`

// reopenCommand is what is run for it: no terminal, the id and the name
// as arguments of the pod's script, never in its text.
func reopenCommand(c config, s session) []string {
	return []string{c.Kubectl, "--context", c.Context, "--namespace", c.Namespace, "exec", s.Pod, "--",
		"sh", "-c", reopenInPod, "agent-open", s.ID, s.Name}
}

// reopenWait is how long the pod is given to open a session again.
var reopenWait = 90 * time.Second

// reopen has a closed session opened again in its pod, if it is closed
// there too, and says so in one line. Its status is 0 when there is
// something for a view to show, viewRefused while the pod is still
// starting, cannotOpen when it cannot be opened again there, and anything
// else when the pod could not be asked (as a dropped connection is).
func reopen(ctx context.Context, c config, s session, out io.Writer) int {
	fmt.Fprintf(out, "carman go: %s is closed; opening its conversation %s again in %s: ", s.By(), short(s.ID), s.Pod)
	ctx, cancel := context.WithTimeout(ctx, reopenWait)
	defer cancel()
	// Who opens it again is said first (ADR 0091).
	sayOpening(ctx, c, s.Agent, s.Name, s.ID, "carman go (a closed session opened again)", io.Discard)
	argv := reopenCommand(c, s)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var said, why bytes.Buffer
	cmd.Stdout, cmd.Stderr = &said, &why
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(out, "not opened\n%s", why.String())
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() > 0 {
			return ee.ExitCode()
		}
		fmt.Fprintln(out, "carman go:", err)
		return 255
	}
	switch what := strings.TrimSpace(said.String()); {
	case strings.HasPrefix(what, "opened "):
		fmt.Fprintf(out, "opened in %s\n", strings.TrimPrefix(what, "opened "))
	case what == "harness":
		fmt.Fprintln(out, "its harness runs there after all")
	default:
		fmt.Fprintln(out, "its window is still there")
	}
	return 0
}
