package pgxdispatch

import (
	"os"
	"testing"

	"carman/internal/testenv"
)

// TestMain: the tests begin with the variables of the platform's clients
// cleared, so that none reaches the installation they are run beside.
func TestMain(m *testing.M) {
	testenv.Clear()
	os.Exit(m.Run())
}
