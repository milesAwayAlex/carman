package testenv

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	Clear()
	os.Exit(m.Run())
}

// TestR10TestsBeginWithTheClientsVariablesCleared: what would lead a
// test to the installation it is run beside is taken out of the
// environment, and what steers the tests themselves is kept.
func TestR10TestsBeginWithTheClientsVariablesCleared(t *testing.T) {
	set := map[string]bool{
		"DISPATCHER_URL": true, "DISPATCHER_TOKEN": true, "DISPATCHER_SESSION": true, "DISPATCHER_IDENTITY": true,
		"CMEM_URL": true, "CMEM_TOKEN": true, "CMEM_SCOPE": true, "CARMAN_OWNER_TOKEN_FILE": true,
		"KUBECONFIG": true, "KUBERNETES_SERVICE_HOST": true, "AGENT_NAME": true, "AGENT_EFFORT": true, "TASK_TRIGGER_KIND": true,
		"METER_UPSTREAM": true, "USAGE_MODELS": true, "EGRESS_CA": true, "HTTPS_PROXY": true, "https_proxy": true, "NO_PROXY": true,
		"CODEX_HOME": true, "CODEX_THREAD_ID": true, "CODEX_TOOL_CALL_ID": true, "CODEX_CI": true,
		"CLAUDE_CODE_OAUTH_TOKEN": true, "CLAUDE_ENV_FILE": true, "CLAUDECODE": true, "ANTHROPIC_BASE_URL": true,
		"PGHOST": true, "PGUSER": true, "PGPASSWORD": true, "BACKUP_REPOSITORY": true, "GOOGLE_APPLICATION_CREDENTIALS": true,
		// Kept: what steers the tests, and what a program needs to run at all.
		"DISPATCH_TEST_DATABASE_URL": false, "DISPATCH_MEASURE_IDLE": false, "PATH": false, "HOME": false, "TMPDIR": false, "GOFLAGS": false,
	}
	for name := range set {
		t.Setenv(name, "set-by-the-test")
	}
	cleared := map[string]bool{}
	for _, name := range Clear() {
		cleared[name] = true
	}
	for name, want := range set {
		_, there := os.LookupEnv(name)
		if there == want || cleared[name] != want || Clears(name) != want {
			t.Errorf("%s: cleared %v, still set %v", name, cleared[name], there)
		}
	}
}
