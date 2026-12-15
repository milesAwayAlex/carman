package main

import (
	"os"
	"testing"

	"carman/internal/testenv"
)

// TestMain begins the tests with the variables of the platform's clients
// cleared, so that none reaches the installation they are run beside, and
// keeps the tests' records of harnesses out of the machine's own: a hook
// run by a test as a session of the owner's machine would otherwise write
// under the home of whoever runs the tests, where a watcher reads.
func TestMain(m *testing.M) {
	// The build slots' wrapper, run in a test, runs its command under a
	// guard of its own program: this one.
	if os.Getenv(guardPath) != "" {
		os.Exit(slotGuard())
	}
	if os.Getenv(watchEnv) != "" {
		os.Exit(slotHelperMain())
	}
	// A test that needs this program as a command of its own (the build
	// slots' wrapper inside a command it runs) runs the test binary so.
	// A made-up Codex (standin_responses_test.go).
	if os.Getenv("DISPATCHER_TEST_AS_CODEX") == "1" {
		os.Exit(fakeCodex())
	}
	if os.Getenv("DISPATCHER_TEST_AS_MAIN") == "1" {
		os.Unsetenv("DISPATCHER_TEST_AS_MAIN")
		main()
		os.Exit(0)
	}
	testenv.Clear()
	dir, err := os.MkdirTemp("", "harness")
	if err != nil {
		panic(err)
	}
	os.Setenv("DISPATCHER_HARNESS_DIR", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
