package supervisor

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"carman/internal/dispatch/lifecycle/runner"
	"carman/internal/harness"
)

// Where a task's history is kept on its sessions' volume (ADR
// 0101), beside the harness's transcripts under projects/: each
// session's last turn's stream, and each hand-over of the task. Both are
// files in no repository, which the cold copy and the archive keep.
const (
	TurnsDir     = "turns"
	HandoversDir = "handovers"
)

// turnStream is where a session's last turn's stream is written: one file
// per session, so that a successor on the same volume does not overwrite
// its predecessor's.
func turnStream(dir, session string) string {
	return filepath.Join(dir, TurnsDir, session+".jsonl")
}

// handoverFile is where the task's i-th hand-over (from 0) is kept.
func handoverFile(dir string, i int, from string) string {
	return filepath.Join(dir, HandoversDir, fmt.Sprintf("%d-%s.md", i+1, from))
}

// writeHandovers writes each of the task's hand-overs not on the volume
// yet to a file of its own, as the records have it; one there is left.
func writeHandovers(dir string, t runner.Task) error {
	if len(t.Handovers) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Join(dir, HandoversDir), 0o750); err != nil {
		return err
	}
	for i, h := range t.Handovers {
		p := handoverFile(dir, i, h.From)
		if exists(p) {
			continue
		}
		to := h.To
		if to == "" {
			to = "none yet"
		}
		body := fmt.Sprintf("# Hand-over %d of task %s\n\nFrom session: %s\nTo session: %s\nAt: %s\nWhy: %s\nBy: %s\n\n%s\n",
			i+1, t.ID, h.From, to, h.At.UTC().Format(time.RFC3339), h.Why, h.By, strings.TrimSpace(h.Text))
		if err := os.WriteFile(p, []byte(body), 0o640); err != nil {
			return err
		}
	}
	return nil
}

// codexDir is the Codex home on a session's volume (the runner's Job gives
// CODEX_HOME there, ADR 0148, decision 5).
const codexDir = "codex"

// transcriptOf is a session's conversation on the volume, relative to dir,
// or "" when it is not there: the first harness's transcript under
// projects/, named by the session's id; else, for a session on Codex, the
// file of the conversation its mark on the volume names (a volume that
// passed from a Codex session holds it), in Codex's conversations or the
// ones it moved aside.
func transcriptOf(dir, session string) string {
	found, _ := filepath.Glob(filepath.Join(dir, "projects", "*", session+".jsonl"))
	if len(found) == 0 {
		found = codexTranscript(filepath.Join(dir, codexDir), session)
	}
	if len(found) == 0 {
		return ""
	}
	rel, err := filepath.Rel(dir, found[0])
	if err != nil {
		return ""
	}
	return rel
}

// codexTranscript is the file of the conversation a session's mark under
// home names, if the mark and the file are there: the newest of its files,
// plain or compressed, as Codex itself takes the newest.
func codexTranscript(home, session string) []string {
	id := harness.CodexMarks(home)[session]
	if !codexID.MatchString(id) {
		return nil
	}
	var found []string
	for _, sub := range []string{"sessions", "archived_sessions"} {
		for _, ext := range []string{".jsonl", ".jsonl.zst"} {
			f, _ := filepath.Glob(filepath.Join(home, sub, "*", "*", "*", "rollout-*-"+id+ext))
			found = append(found, f...)
		}
		if len(found) > 0 {
			sort.Strings(found)
			return []string{found[len(found)-1]}
		}
	}
	return nil
}

// codexID is a conversation's id as Codex makes it (a UUID): nothing a
// glob would read otherwise.
var codexID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// historyWords says where the task's sessions' transcripts, last turns
// and hand-overs are on this volume, and how to search them: a session
// that took a task over, or is resumed for a follow-up, is not to work
// blind of what the sessions before it did.
func historyWords(dir string, t runner.Task, self string) string {
	var lines []string
	for i, id := range t.Sessions {
		who := fmt.Sprintf("session %d (%s)", i+1, id)
		if id == self {
			who = fmt.Sprintf("session %d (%s, this one)", i+1, id)
		}
		var have []string
		if p := transcriptOf(dir, id); p != "" {
			have = append(have, "conversation /session/"+filepath.ToSlash(p))
		}
		if exists(turnStream(dir, id)) {
			have = append(have, "last turn's stream /session/"+TurnsDir+"/"+id+".jsonl")
		}
		if len(have) == 0 {
			have = append(have, "nothing of it on this volume")
		}
		lines = append(lines, "- "+who+": "+strings.Join(have, "; "))
	}
	for i, h := range t.Handovers {
		if p := handoverFile(dir, i, h.From); exists(p) {
			lines = append(lines, fmt.Sprintf("- hand-over %d, from session %s: /session/%s/%s", i+1, h.From, HandoversDir, filepath.Base(p)))
		}
	}
	if exists(filepath.Join(dir, "last-turn.jsonl")) {
		lines = append(lines, "- /session/last-turn.jsonl: the last turn's stream of whichever session ran last before each kept its own")
	}
	if len(lines) == 0 {
		return ""
	}
	// Codex's conversations, beside the first harness's, where the volume
	// holds them.
	where := []string{"/session/projects/*/*.jsonl"}
	for _, sub := range []string{"sessions", "archived_sessions"} {
		if exists(filepath.Join(dir, codexDir, sub)) {
			where = append(where, "/session/"+codexDir+"/"+sub+"/*/*/*/*.jsonl")
		}
	}
	search := "`grep -l 'WORDS' " + strings.Join(where, " ") + "`"
	return fmt.Sprintf("The history of task %s on this volume:\n%s\n"+
		"Search it before you answer from memory: %s finds the conversations that mention something, "+
		"and `grep -n 'WORDS' FILE | cut -c1-400` shows where (each line is one JSON record of the conversation); the hand-overs are plain text. "+
		"`dispatcher task show %s` gives the task's record, with every hand-over and follow-up.\n", t.ID, strings.Join(lines, "\n"), search, t.ID)
}
