package runner

import (
	"os"
	"testing"

	seam "carman/internal/harness"
	"carman/internal/testenv"
)

// TestMain: the tests begin with the variables of the platform's clients
// cleared, so that none reaches the installation they are run beside.
func TestMain(m *testing.M) {
	testenv.Clear()
	// The pod's own rules for Codex are not the tests'.
	seam.NoPermitFileInTests()
	os.Exit(m.Run())
}
