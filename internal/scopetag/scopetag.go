// Package scopetag reads the scope a task or an item of the owner's queue
// names for its sessions' memory: one repository's tag, as `cmem scope`
// prints it in a checkout of that repository (ADRs 0022 and new-task-scope).
package scopetag

import (
	"fmt"
	"regexp"
	"strings"
)

// A repository's tag is its remote's host and path, lower-cased: the host,
// then at least an owner and a name (a group's subgroups between them).
var repo = regexp.MustCompile(`^repo:[a-z0-9][a-z0-9.-]*(/[a-z0-9_~-][a-z0-9._~-]*){2,}$`)

// Repo gives a repository's tag in its canonical form (lower-cased), or an
// error that says the form.
func Repo(tag string) (string, error) {
	t := strings.ToLower(strings.TrimSpace(tag))
	if !repo.MatchString(t) || strings.HasSuffix(t, ".git") {
		return "", fmt.Errorf("a scope is one repository's tag, repo:HOST/OWNER/NAME, as `cmem scope` prints it in a checkout of it (for example repo:github.com/acme/billing); %q is not one", tag)
	}
	return t, nil
}
