package chart_test

// The quiet-threshold wake's cadence render pins — the review's
// docs-truth finding: every sibling board knob is chart-wired
// (values.yaml → env) while quietWakeSeconds had neither a values
// entry nor an env line, so the knob documented under "Wired via
// chart values → env" was untunable through the chart at all (the
// #2265-M2 silent-no-op-knob class the #2402 r1 review recorded for
// resumeReconcileGraceSeconds). The board_resume_reconcile_grace
// file's discipline: the chart's own default renders when the section
// is untouched (dig falls back only on a MISSING key), and explicit
// overrides thread chart → env. DOC-TRUTH (the same finding's comment
// leg): the env override REJECTS <=0 (the R6 invalid-ignored contract,
// pinned by TestBoardEnvOverrides_R6_InvalidIgnored), so the DISABLE
// posture is config-yaml-only — this dial tunes positive values and
// must never be documented as the disable lever.

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The chart default: the loader's armed literal (900 — the 15m
// quiet-threshold cadence).
func TestBoardQuietWake_ChartDefaultRenders(t *testing.T) {
	env := apiEnv(t, apiDeployment(t, helmTemplate(t, "")))
	assert.Equal(t, "900", env["LLMSAFESPACES_BOARD_QUIETWAKESECONDS"],
		"values.board.quietWakeSeconds's default is 900 (the loader's armed literal) — the deploy surface matches the loader default")
}

// The operator's dial threads chart → env — the knob is live, never a
// silent no-op (the review's docs-truth finding).
func TestBoardQuietWake_OverridesThread(t *testing.T) {
	docs := helmTemplate(t, "board:\n  quietWakeSeconds: 1800\n")
	env := apiEnv(t, apiDeployment(t, docs))
	assert.Equal(t, "1800", env["LLMSAFESPACES_BOARD_QUIETWAKESECONDS"],
		"board.quietWakeSeconds=1800 must render LLMSAFESPACES_BOARD_QUIETWAKESECONDS=1800 — the documented chart surface must actually reach the env (the finding)")
}
