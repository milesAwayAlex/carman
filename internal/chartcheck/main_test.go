// Package chartcheck checks what the chart renders where a template alone
// cannot say it.
package chartcheck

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
