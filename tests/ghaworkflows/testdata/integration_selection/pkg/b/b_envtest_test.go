//go:build envtest

package b

import "testing"

func TestEnvtestSelected(t *testing.T) {}

// Only the `if: false` job runs this package without a filter.
func TestEnvtestOnlyInDisabledJob(t *testing.T) {}
