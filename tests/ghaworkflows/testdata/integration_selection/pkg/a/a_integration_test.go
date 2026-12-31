//go:build integration

package a

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

func TestSelectedByRun(t *testing.T) {}

// TestOrphanNoSelector is the fixture orphan: no lane's -run matches it
// (the Makefile target that would is called by no workflow).
func TestOrphanNoSelector(t *testing.T) {}

type SuiteA struct{ suite.Suite }

func TestSuiteA(t *testing.T) { suite.Run(t, new(SuiteA)) }

func (s *SuiteA) TestInRun()    {}
func (s *SuiteA) TestNotInRun() {}
