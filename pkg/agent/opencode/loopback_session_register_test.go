// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// TestSeam_RegisterSessionShortIDTombstoned pins the register verdicts:
// the typed 410 {"reason":"tombstoned"} classifies as
// types.ErrSessionTombstoned; a bare 410 and a 500 do not.
func TestSeam_RegisterSessionShortIDTombstoned(t *testing.T) {
	t.Run("typed 410 is tombstoned", func(t *testing.T) {
		c, rec := newAutomationServer(t, 410, `{"code":"session_gone","reason":"tombstoned","error":"deleted"}`)
		_, err := c.RegisterSessionShortID(ctx(), "sa-token", "ws-1", "ses-1")
		require.Error(t, err)
		assert.Equal(t, "/internal/v1/session-register", rec.path)
		assert.True(t, errors.Is(err, types.ErrSessionTombstoned))
		var se *agent.HTTPStatusError
		require.True(t, errors.As(err, &se), "the status error stays reachable")
		assert.Equal(t, 410, se.Status)
	})

	t.Run("410 without the reason is not tombstoned", func(t *testing.T) {
		c, _ := newAutomationServer(t, 410, `{"error":"gone"}`)
		_, err := c.RegisterSessionShortID(ctx(), "sa-token", "ws-1", "ses-1")
		require.Error(t, err)
		assert.False(t, errors.Is(err, types.ErrSessionTombstoned))
	})

	t.Run("500 is not tombstoned", func(t *testing.T) {
		c, _ := newAutomationServer(t, 500, `{"error":"failed to register session"}`)
		_, err := c.RegisterSessionShortID(ctx(), "sa-token", "ws-1", "ses-1")
		require.Error(t, err)
		assert.False(t, errors.Is(err, types.ErrSessionTombstoned))
	})
}
