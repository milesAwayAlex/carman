// Package scopetag reads the scope a task or an item of the owner's queue
// names for its sessions' memory: one repository's tag, as `cmem scope`
// prints it in a checkout of that repository (ADRs 0022 and new-task-scope).
package scopetag

import (
	"fmt"
	"strings"
	"unicode"
)

// NoRepository is the scope of a session in no repository that was given
// none. It is reserved: memory stores no entry under it, so such a session
// is shown what applies everywhere and nothing of any repository's.
const NoRepository = "no-repository"

// Repo gives a repository's tag in its canonical form (lower-cased), or an
// error that says the form. It takes what `cmem scope` makes of a real
// remote: `repo:`, a host, and a path of one or more parts, with no `.git`
// at its end and no part that is empty, `.` or `..`. Nothing in it may be
// a space or a comma, which separate tags where a scope is passed on.
func Repo(tag string) (string, error) {
	t := strings.ToLower(strings.TrimSpace(tag))
	bad := fmt.Errorf("a scope is one repository's tag, repo:HOST/OWNER/NAME, as `cmem scope` prints it in a checkout of it (for example repo:github.com/acme/billing); %q is not one", tag)
	rest, ok := strings.CutPrefix(t, "repo:")
	if !ok || strings.HasSuffix(rest, ".git") || strings.ContainsFunc(rest, func(r rune) bool { return r == ',' || unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "", bad
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 2 || !host(parts[0]) {
		return "", bad
	}
	for _, p := range parts[1:] {
		if p == "" || p == "." || p == ".." {
			return "", bad
		}
	}
	return t, nil
}

// host is a host's name as a remote gives it: letters, digits, dots,
// dashes and underscores (an ssh alias may have them); no port.
func host(h string) bool {
	if h == "" || h[0] == '.' || h[0] == '-' {
		return false
	}
	for _, r := range h {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}
