// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// configwriter_landed_test.go — the opencode arm of the
// landed-where-read invariant (#2164 scope 3, Am. 3b): the config
// surface is ONE atomically-renamed file, so landed reduces to
// "present and parseable at the read location".

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

func TestConfigLandedWhereRead(t *testing.T) {
	t.Run("rendered file is landed", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "agent-config.json")
		w := NewConfigWriter(path)
		_, err := w.Apply(agent.AgentConfigInput{})
		require.NoError(t, err)

		state := w.ConfigLandedWhereRead()
		assert.True(t, state.Landed)
		assert.Empty(t, state.Torn)
		assert.Equal(t, path, state.Location)
	})

	t.Run("absent file is not landed", func(t *testing.T) {
		w := NewConfigWriter(filepath.Join(t.TempDir(), "agent-config.json"))
		state := w.ConfigLandedWhereRead()
		assert.False(t, state.Landed)
		assert.NotEmpty(t, state.Reason)
	})

	t.Run("unparseable file is not landed", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "agent-config.json")
		require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o640))
		w := NewConfigWriter(path)
		state := w.ConfigLandedWhereRead()
		assert.False(t, state.Landed)
		assert.Contains(t, state.Reason, "unparseable")
	})
}
