package harness

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// codexQueueWithin is how long `codex queue` may take (it took 0.1 s on
// 0.177.4).
const codexQueueWithin = 15 * time.Second

// CodexQueue puts a line into the queue Codex keeps for a conversation (ADR
// 0181): `codex queue`, which writes it to a database in home, the
// CODEX_HOME of the Codex the conversation is open in, and asks nothing of
// a model. That Codex looks there every ten seconds and, once the
// conversation is idle, starts a turn with the line by itself, its hooks run
// as for one typed; what a person has half typed at its prompt, or a menu
// they have open, stays as it is. It starts none where the last turn was
// interrupted (CodexInterrupted). A line queued for a conversation open
// nowhere is run when it next is, by `codex exec resume` too.
func CodexQueue(ctx context.Context, home, conversation, line string) error {
	if !codexThreadID.MatchString(conversation) {
		return fmt.Errorf("%q is not a conversation's id of Codex's", conversation)
	}
	ctx, cancel := context.WithTimeout(ctx, codexQueueWithin)
	defer cancel()
	c := exec.CommandContext(ctx, "codex", "queue", "--thread", conversation, "--message="+line)
	c.Dir = home // no project's settings read
	c.Env = append(CodexEnviron(os.Environ()), "CODEX_HOME="+home)
	c.WaitDelay = time.Second
	out, err := c.CombinedOutput()
	if err != nil {
		said := strings.Join(strings.Fields(string(out)), " ")
		if len(said) > 300 {
			said = said[:300]
		}
		return fmt.Errorf("codex queue: %w: %s", err, said)
	}
	return nil
}
