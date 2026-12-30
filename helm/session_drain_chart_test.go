// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package chart_test

// tsk-atomic-lantern-rushes render pins: the session drain bounds reach
// the controller argv when set, and render nothing by default (the
// controller's built-in 5m / 60m stand).

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSessionDrainChart_DefaultWiresNothing(t *testing.T) {
	args := controllerArgs(t, controllerDeployment(t, helmTemplate(t, "")))
	for _, a := range args {
		assert.False(t, strings.HasPrefix(a, "--session-drain-"),
			"the empty defaults must render no --session-drain-* arg, got %q", a)
	}
}

func TestSessionDrainChart_OverridesReachArgv(t *testing.T) {
	args := controllerArgs(t, controllerDeployment(t, helmTemplate(t,
		"controller:\n  sessionDrainNoProgressWindow: 3m\n  sessionDrainMaxWait: 45m\n")))
	assert.Contains(t, args, "--session-drain-no-progress-window=3m")
	assert.Contains(t, args, "--session-drain-max-wait=45m")
}
