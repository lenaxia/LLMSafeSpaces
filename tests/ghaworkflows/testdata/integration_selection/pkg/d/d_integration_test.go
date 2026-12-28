//go:build integration

package d

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

// TestSkippedByItsOnlyLane: the only lane naming pkg/d skips it with
// -skip, so it never runs and the guard must report it.
func TestSkippedByItsOnlyLane(t *testing.T) {}

// TestRunsBesideTheSkip is in the same lane and not skipped.
func TestRunsBesideTheSkip(t *testing.T) {}

type SuiteD struct{ suite.Suite }

func TestSuiteD(t *testing.T) { suite.Run(t, new(SuiteD)) }

// TestKept runs: the lane's -skip names only its sibling method, so the
// runner still runs (a partial -skip match skips nothing at that level).
func (s *SuiteD) TestKept() {}

// TestDropped is skipped by the lane's two-level -skip.
func (s *SuiteD) TestDropped() {}
