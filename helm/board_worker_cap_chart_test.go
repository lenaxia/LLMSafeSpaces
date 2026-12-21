// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package chart_test

// #2265 M2 (design 0076 §4) render pins — the workspace fleet cap's
// deploy knob must actually REACH the api env. The r0 review's finding
// #1: values.board.workerCap was added with no template rendering
// LLMSAFESPACES_BOARD_WORKERCAP — an operator dialing the fleet down
// got a silent no-op (the code default always won), the
// silent-assumption-drift class. The killswitch file's discipline: the
// chart's own default renders when the section is untouched (dig falls
// back only on a MISSING key), and explicit overrides thread chart →
// env.

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The chart default: the design's 8 (design 0076 §4 — the workspace
// fleet cap's default, the UserClaimCap twin).
func TestBoardWorkerCap_ChartDefaultRenders(t *testing.T) {
	env := apiEnv(t, apiDeployment(t, helmTemplate(t, "")))
	assert.Equal(t, "25", env["LLMSAFESPACES_BOARD_WORKERCAP"],
		"values.board.workerCap's default is 25 (the owner's 2026-12-21 quota ruling) — the deploy surface matches the code default")
}

// The operator's dial threads chart → env — the knob is live, never a
// silent no-op.
func TestBoardWorkerCap_OverridesThread(t *testing.T) {
	docs := helmTemplate(t, "board:\n  workerCap: 3\n")
	env := apiEnv(t, apiDeployment(t, docs))
	assert.Equal(t, "3", env["LLMSAFESPACES_BOARD_WORKERCAP"],
		"board.workerCap=3 must render LLMSAFESPACES_BOARD_WORKERCAP=3 — a knob that never reaches the env is a silent no-op (r0 finding #1)")
}

// TestSessionQuota_ChartDefaultsRender — the quota knobs' deploy
// surface (the owner's 2026-12-21 ruling: the limits surfaced AND
// admin-configurable — the chart's quota keys thread to the api env;
// the #2265 silent-no-op class's pin: the values knob with no template
// rendering = the operator's dial is a silent no-op).
func TestSessionQuota_ChartDefaultsRender(t *testing.T) {
	env := apiEnv(t, apiDeployment(t, helmTemplate(t, "")))
	assert.Equal(t, "75", env["LLMSAFESPACES_API_QUOTAMAXTOPLEVELSESSIONS"],
		"values.board.quotaMaxTopLevelSessions' default is 75 (the owner's ruling) — the deploy surface matches")
	assert.Equal(t, "25", env["LLMSAFESPACES_API_QUOTAMAXWORKERSESSIONS"],
		"values.board.quotaMaxWorkerSessions' default is 25 (the owner's ruling) — the deploy surface matches")
}
