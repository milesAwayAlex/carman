// Package testenv keeps a package's tests away from the installation they
// are run beside. Tests are run every day in an agent's pod and on the
// owner's machine, where the environment names the real dispatcher, the
// real memory service (the owner's memory, which is written once and
// holds no test's notes), the cluster, the egress proxy and the tokens
// for them. A test that read a client's settings from the environment
// would reach them. So every package's tests begin with those variables
// cleared (TestMain calls Clear), and a test that needs one sets it, to
// an address of its own.
package testenv

import (
	"os"
	"strings"
)

// prefixes are the variables the platform's clients and commands read, by
// how their names begin; names are others read whole.
var (
	prefixes = []string{
		"DISPATCHER_", "CMEM_", "CARMAN_", // the dispatcher's client, the memory's, the owner's command
		"AGENT_", "TASK_", "METER_", "USAGE_", "WATCH_", "WORLD_", "STAND_IN_", "EGRESS_", "BACKUP_", "RESTIC_", // what a pod or a job is started with
		"CLAUDE_", "CODEX_", "ANTHROPIC_", // the harness, and the model's API
		"KUBERNETES_", // the cluster, as a pod finds it
		"PG",          // Postgres, as its clients find it where an address names no host
	}
	names = []string{"KUBECONFIG", "CLAUDECODE", "GOOGLE_APPLICATION_CREDENTIALS", "TOOL_CACHE",
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy"}
)

// Clears says whether a variable of that name is cleared. What the tests
// themselves are steered by is kept: DISPATCH_TEST_DATABASE_URL and the
// like begin otherwise.
func Clears(name string) bool {
	for _, n := range names {
		if name == n {
			return true
		}
	}
	for _, p := range prefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// Clear takes those variables out of the environment, and says which were
// there.
func Clear() []string {
	var cleared []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if Clears(name) {
			os.Unsetenv(name)
			cleared = append(cleared, name)
		}
	}
	return cleared
}
