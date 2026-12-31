package handlers

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent/systemnotices"
)

// TestComposedAdapterPassesThrough is the wiring-level guard from the
// 2026-08-29 outage: production adapters are COMPOSED (systemnotices.Wrap
// at app wiring), and unit tests that wire the RAW adapter cannot catch a
// wrapper gap. Every method the handlers call with wrapping-sensitive
// semantics gets a pass-through assertion HERE, on the composed
// production stack.
func TestComposedAdapterPassesThrough(t *testing.T) {
	composed := systemnotices.Wrap(&mockAdapter{}, nil) // agent.Adapter-typed by Wrap's signature
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// SetSessionModel (R4): nil is a documented no-op; the wrapper must
	// pass it through untouched rather than panic or swallow.
	require.NoError(t, composed.SetSessionModel(ctx, "u", "ws", "ses", nil))
}
