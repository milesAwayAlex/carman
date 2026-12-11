package supervisor

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// LeftOutFile is where, at the root of a session's volume, a restore from
// a cold copy names the directories the copy left out (sessions.coldExclude:
// installed dependencies), one path a line relative to that root, its
// comments starting "#" (deploy/agent/session-tier writes it, at a restore
// and into an archive). The next turn the session runs is told to install
// them again, once: the file is marked told when that turn has run, and a
// later restore writes it anew.
const LeftOutFile = "cold-copy-left-out.txt"

// leftOutTold is the line that marks LeftOutFile told.
const leftOutTold = "# told to the session"

// leftOutWords is what a session restored without its dependency
// directories is told, or "" when nothing was left out or it was told.
func leftOutWords(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, LeftOutFile))
	if err != nil {
		return ""
	}
	var paths []string
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, leftOutTold) {
			return ""
		}
		if l != "" && !strings.HasPrefix(l, "#") {
			paths = append(paths, filepath.Join(dir, l))
		}
	}
	if len(paths) == 0 {
		return ""
	}
	shown, more := paths, ""
	if len(shown) > 8 {
		shown, more = shown[:8], fmt.Sprintf(", and %d more", len(paths)-8)
	}
	return fmt.Sprintf("Your volume was restored from a cold copy (or from an archive made of one) that left out its installed dependencies (%d directories: %s%s; all in %s). "+
		"Run the install again (pnpm install, npm ci, or the project's own) where they are needed before you build, test or run anything there.",
		len(paths), strings.Join(shown, ", "), more, filepath.Join(dir, LeftOutFile))
}

// markLeftOutTold marks LeftOutFile told, so that the session is told once.
func markLeftOutTold(dir string, logf func(string, ...any)) {
	f, err := os.OpenFile(filepath.Join(dir, LeftOutFile), os.O_APPEND|os.O_WRONLY, 0)
	if err == nil {
		_, err = fmt.Fprintf(f, "%s at %s\n", leftOutTold, time.Now().UTC().Format(time.RFC3339))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		logf("%s was not marked told, and will be told again: %v", LeftOutFile, err)
	}
}
