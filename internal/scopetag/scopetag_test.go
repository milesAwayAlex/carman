package scopetag

import (
	"os"
	"testing"

	"carman/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.Clear()
	os.Exit(m.Run())
}

// R4: a task's scope is a repository's tag as every checkout of it names
// it, so that what its session notes is seen by the repository's sessions.
func TestR4AScopeIsARepositorysTag(t *testing.T) {
	for in, want := range map[string]string{
		"repo:github.com/acme/billing":       "repo:github.com/acme/billing",
		" repo:GitHub.com/Acme/Billing ":     "repo:github.com/acme/billing",
		"repo:gitlab.com/group/sub/tool":     "repo:gitlab.com/group/sub/tool",
		"repo:git.example.org/platform/a.b":  "repo:git.example.org/platform/a.b",
		"repo:github-work/acme/billing_tool": "repo:github-work/acme/billing_tool",
		"repo:github.com/acme/.github":       "repo:github.com/acme/.github",
		"repo:git_host.internal/acme/tools":  "repo:git_host.internal/acme/tools",
		"repo:git.example.org/tools":         "repo:git.example.org/tools",
		"repo:git.example.org/acme/a%20b":    "repo:git.example.org/acme/a%20b",
	} {
		if got, err := Repo(in); err != nil || got != want {
			t.Errorf("Repo(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "repo:work", "repo:", "github.com/acme/billing", "repo:github.com/acme/billing.git",
		"repo:github.com/acme/billing/", "repo:github.com//billing", "repo:github.com/acme/billing,repo:x/y/z", "repo:github.com/acme/../billing",
		"repo:github.com/./billing", "repo: github.com/acme/billing", "team:github.com/acme/billing", "repo:https://github.com/acme/billing",
		"repo:github.com:22/acme/billing", "repo:/acme/billing", "repo:github.com/acme/bil ling", NoRepository, "repo:" + NoRepository} {
		if got, err := Repo(bad); err == nil {
			t.Errorf("Repo(%q) = %q, want it refused", bad, got)
		}
	}
}
