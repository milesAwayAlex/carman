package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// dispatcher stand-in try --harness codex --stand-in URL [--model M]
//
// A real harness completes one scripted turn against the stand-in (ADR
// 0148, slice A4: the Codex column of scripts/check-stand-in.sh): the
// prompt asks, by the stand-in's script, for a command that writes a word
// made up here and prints it, and for the tools' results to be told. It
// passes when the harness ends well, the file holds the word, the turn's
// last answer tells the command's output, and the harness's own count of
// the turn's input is what the stand-in says it answered for the sessions
// the harness's requests named. The harness
// reaches the stand-in through a door of this process's that puts on the
// stand-in's credential (STAND_IN_TOKEN), as the meter does, so that the
// harness holds a placeholder only. CODEX_BIN is the harness's command
// (codex).
func standInTry(ctx context.Context, flags map[string][]string) error {
	failed, err := standInTryTurn(ctx, flags)
	if err != nil {
		return err
	}
	if len(failed) > 0 {
		for _, f := range failed {
			fmt.Println("FAILED: " + f)
		}
		os.Exit(4)
	}
	fmt.Println("ok: a real Codex completed a scripted turn against the stand-in")
	return nil
}

// standInTryTurn runs the turn and says what failed of it.
func standInTryTurn(ctx context.Context, flags map[string][]string) ([]string, error) {
	stand := one(flags, "stand-in", "")
	if stand == "" || one(flags, "harness", "codex") != "codex" {
		return nil, errors.New("say: dispatcher stand-in try --harness codex --stand-in URL [--model M]")
	}
	model := one(flags, "model", standInCodexModel)
	up, err := url.Parse(stand)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	rec := &recorder{}
	door, err := rec.serve(ctx, up, os.Getenv("STAND_IN_TOKEN"))
	if err != nil {
		return nil, err
	}
	// Codex wants its home outside the system's temporary directory.
	parent, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(parent, "stand-in-try-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	home, work := filepath.Join(dir, "home"), filepath.Join(dir, "work")
	for _, d := range []string{home, work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	if err := codexHomeFor(home, door, model); err != nil {
		return nil, err
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	word := "stand-in-" + hex.EncodeToString(b)
	command, _ := json.Marshal(map[string]string{"command": "echo " + word + " > word.txt && cat word.txt"})
	prompt := "Do what the stand-in asks.\nstand-in: use Bash " + string(command) + "\nstand-in: tell results"
	run, stop := context.WithTimeout(ctx, 3*time.Minute)
	defer stop()
	cmd := exec.CommandContext(run, envOr("CODEX_BIN", "codex"), codexExecArgs(model, prompt)...)
	cmd.Dir = work
	cmd.Env = append(os.Environ(), "CODEX_HOME="+home, "NO_PROXY=127.0.0.1", "no_proxy=127.0.0.1", codexNoRefresh)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, runErr := cmd.Output()
	turn := readCodexExec(out)
	rec.mu.Lock()
	sessions := append([]string(nil), rec.sessions...)
	rec.mu.Unlock()
	answered, err := standInSeenTokens(ctx, stand, sessions)
	if err != nil {
		return nil, err
	}
	var failed []string
	fail := func(f string, a ...any) { failed = append(failed, fmt.Sprintf(f, a...)) }
	if runErr != nil {
		fail("codex exec ended: %v: %s", runErr, oneLine(stderr.String(), 600))
	}
	if turn.completed == 0 {
		fail("no turn.completed in codex's events (%s)", strings.Join(turn.kinds, " "))
	}
	if turn.failed != "" {
		fail("the turn failed: %s", turn.failed)
	}
	if got, _ := os.ReadFile(filepath.Join(work, "word.txt")); strings.TrimSpace(string(got)) != word {
		fail("the command the script asked for did not run: word.txt holds %q", oneLine(string(got), 80))
	}
	if !strings.Contains(turn.last, "result 1: ") || !strings.Contains(turn.last, word) {
		fail("the turn's last answer does not tell the command's output: %q", oneLine(turn.last, 300))
	}
	if turn.input != answered || turn.input == 0 {
		fail("codex counted %d tokens in, the stand-in answered %d", turn.input, answered)
	}
	fmt.Printf("codex asked the stand-in %d time(s) (%s); commands run: %d; errors said on the way: %d; tokens in, codex's count %d, the stand-in's %d; last answer %q\n",
		rec.asked, model, turn.commands, turn.errors, turn.input, answered, oneLine(turn.last, 200))
	return failed, nil
}

// codexPlaceholder is a sign-in Codex takes for one under a plan with
// nothing in it (ADR 0147): unsigned tokens that say only that they are
// held elsewhere, running out in 2100, and no account.
func codexPlaceholder() []byte {
	part := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	held := "held-by-the-egress-proxy"
	jwt := part(map[string]string{"alg": "none", "typ": "JWT"}) + "." +
		part(map[string]any{"exp": 4102444800, "sub": held, "https://api.openai.com/auth": map[string]string{"chatgpt_user_id": held}}) + "." + part(held)
	b, _ := json.Marshal(map[string]any{"auth_mode": "chatgpt", "OPENAI_API_KEY": nil,
		"tokens":       map[string]any{"id_token": jwt, "access_token": jwt, "refresh_token": held, "account_id": nil},
		"last_refresh": time.Now().UTC().Format(time.RFC3339)})
	return b
}

// codexNoRefresh points Codex's renewal of its sign-in at a closed
// address: it renews on a 401, and the placeholder is no sign-in.
const codexNoRefresh = "CODEX_REFRESH_TOKEN_URL_OVERRIDE=http://127.0.0.1:9/oauth/token"

// standInSeenTokens is how many tokens in the stand-in says it answered
// for the sessions named: this run's requests alone, whoever else asks it.
func standInSeenTokens(ctx context.Context, stand string, sessions []string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(stand, "/")+"/stand-in/seen", nil)
	if err != nil {
		return 0, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("the stand-in did not say what it answered: %w", err)
	}
	defer resp.Body.Close()
	var seen struct {
		BySession map[string]int `json:"input_tokens_by_session"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&seen); err != nil {
		return 0, err
	}
	n := 0
	for _, id := range sessions {
		n += seen.BySession[id]
	}
	return n, nil
}

// codexExecRead is what a `codex exec --json` run's events say.
type codexExecRead struct {
	kinds     []string
	thread    string
	completed int
	failed    string
	input     int // tokens in, over the turns completed
	commands  int
	errors    int    // errors said on the way
	last      string // the last answer's text
}

func readCodexExec(out []byte) codexExecRead {
	var r codexExecRead
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 8<<20)
	for sc.Scan() {
		var e struct {
			Type     string          `json:"type"`
			ThreadID string          `json:"thread_id"`
			Usage    map[string]int  `json:"usage"`
			Error    json.RawMessage `json:"error"`
			Message  string          `json:"message"`
			Item     struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"item"`
		}
		if json.Unmarshal(sc.Bytes(), &e) != nil || e.Type == "" {
			continue
		}
		r.kinds = append(r.kinds, e.Type)
		switch e.Type {
		case "thread.started":
			r.thread = e.ThreadID
		case "turn.completed":
			r.completed++
			r.input += e.Usage["input_tokens"]
		case "turn.failed":
			r.failed = oneLine(string(e.Error)+" "+e.Message, 400)
		case "error":
			// Said on the way and not the turn's end: the refused
			// WebSocket's attempts, for one.
			r.errors++
		case "item.completed":
			switch e.Item.Type {
			case "command_execution":
				r.commands++
			case "agent_message":
				r.last = e.Item.Text
			}
		}
	}
	return r
}
