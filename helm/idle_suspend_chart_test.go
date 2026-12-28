// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package chart_test

// Settings audit S3 render pins: controller.idleSuspendMaxDeferral must
// reach the controller argv when set, and render nothing by default (the
// controller's built-in 24h ceiling stands).

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIdleSuspendMaxDeferralChart_DefaultWiresNothing(t *testing.T) {
	args := controllerArgs(t, controllerDeployment(t, helmTemplate(t, "")))
	for _, a := range args {
		assert.False(t, strings.HasPrefix(a, "--idle-suspend-max-deferral="),
			"the empty default must render no --idle-suspend-max-deferral arg")
	}
}

func TestIdleSuspendMaxDeferralChart_OverrideReachesArgv(t *testing.T) {
	args := controllerArgs(t, controllerDeployment(t, helmTemplate(t, "controller:\n  idleSuspendMaxDeferral: 6h\n")))
	assert.Contains(t, args, "--idle-suspend-max-deferral=6h")
}
