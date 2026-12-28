//go:build integration && !extra

package c

import "testing"

// The only lane for pkg/c sets -tags integration,extra, so this file
// never builds there.
func TestWrongTagSet(t *testing.T) {}
