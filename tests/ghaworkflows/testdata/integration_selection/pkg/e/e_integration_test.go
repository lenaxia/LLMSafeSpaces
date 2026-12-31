//go:build integration

package e

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

// Two runners over one suite type, like pkg/board's TestBoardSuite and
// TestBoardSuiteConstrainedPool. Each method is one test: the guard counts
// it once, and it is selected if any runner instance is.
type SuiteE struct{ suite.Suite }

func newSuiteE() *SuiteE { return new(SuiteE) }

func TestSuiteE(t *testing.T) { suite.Run(t, newSuiteE()) }

func TestSuiteEConstrained(t *testing.T) { suite.Run(t, newSuiteE()) }

// TestShared runs through the second runner only (the lane's -run names
// TestSuiteEConstrained).
func (s *SuiteE) TestShared() {}

// SuiteF's two runners are both unselected: its method is reported once.
type SuiteF struct{ suite.Suite }

func TestSuiteF(t *testing.T) { suite.Run(t, new(SuiteF)) }

func TestSuiteFAlt(t *testing.T) { suite.Run(t, new(SuiteF)) }

func (s *SuiteF) TestOrphanedTwice() {}
