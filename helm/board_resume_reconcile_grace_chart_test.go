package chart_test

// #2402 render pins — the resume-time lease reconcile's evidence grace
// must actually REACH the api env. The r1 review's finding: the
// values.yaml knob documented the disable lever while no template
// rendered LLMSAFESPACES_BOARD_RESUMERECONCILEGRACESECONDS — an
// operator dialing the arm off got a silent no-op (the loader default
// 300 stood), the documented emergency-off lever dead in the
// platform's own deployment path (the #2265-M2 silent-no-op-knob
// class). The killswitch file's discipline: the chart's own default
// renders when the section is untouched (dig falls back only on a
// MISSING key), and explicit overrides thread chart → env.

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The chart default: the loader's armed literal (300 — the 5m
// phantom-reap bound).
func TestBoardResumeReconcileGrace_ChartDefaultRenders(t *testing.T) {
	env := apiEnv(t, apiDeployment(t, helmTemplate(t, "")))
	assert.Equal(t, "300", env["LLMSAFESPACES_BOARD_RESUMERECONCILEGRACESECONDS"],
		"values.board.resumeReconcileGraceSeconds's default is 300 (the loader's armed literal) — the deploy surface matches the loader default")
}

// The operator's dial threads chart → env — the knob is live, never a
// silent no-op; the 0 override is the born-red disable lever RENDERED
// (the emergency-off lever must actually reach the pod).
func TestBoardResumeReconcileGrace_OverridesThread(t *testing.T) {
	docs := helmTemplate(t, "board:\n  resumeReconcileGraceSeconds: 0\n")
	env := apiEnv(t, apiDeployment(t, docs))
	assert.Equal(t, "0", env["LLMSAFESPACES_BOARD_RESUMERECONCILEGRACESECONDS"],
		"board.resumeReconcileGraceSeconds=0 must render LLMSAFESPACES_BOARD_RESUMERECONCILEGRACESECONDS=0 — the documented disable lever is dead if the value never reaches the env (r1 finding)")
}
