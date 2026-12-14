// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// model_probe.go — the workspace model health probe's board seam
// (2026-12-13 provider-exhaustion incident). The incident's spawn
// surface was degraded for hours before anyone hand-probed it: worker
// sessions came back empty (the relay's 429s), and board_health — the
// one panel the orchestrator already reads — carried nothing about the
// generation path's health. The FLASH-READY/PROBE-READY probes the
// responders ran by hand are this line's manual version.
//
// The probe itself is a CONTROL-PLANE synthetic generation: a cheap
// one-token completion of the workspace default model, run by the API
// app (the service that serves board_health and already makes
// outbound provider calls — the imagefactory explainer precedent; the
// K8s controller binary has no board-store path and no completion
// credentials, so the controller-leg interpretation of "controller-
// side" is the control plane, NOT the worker pods or their harnesses).
// The board side owns only the SURFACE: a read seam the app
// implements, attached to every health snapshot when wired (nil = the
// line is absent — the EventChannel/PresenceChannel/AskOutbox posture
// for optional lines, never a fabricated verdict).
//
// Status vocabulary (closed): healthy (the probe generation completed),
// "429" (the provider refused capacity/free-limit — the incident's
// exact class), unresolvable (the probe could not run or the model
// could not be resolved). lastProbe is the probe's wall clock; an
// older probe that answered renders its OWN status — staleness is the
// caller's judgment, never silently rewritten here.

import (
	"context"
	"time"
)

// Model probe statuses (the closed vocabulary the AC pins).
const (
	ModelProbeHealthy      = "healthy"
	ModelProbe429          = "429"
	ModelProbeUnresolvable = "unresolvable"
)

// HealthDefaultModel is board_health's default-model probe line: the
// synthetic spawn-surface verdict.
type HealthDefaultModel struct {
	// ID is the probed model (the workspace default model — the model
	// the next spawned worker session gets).
	ID string `json:"id"`
	// Status is the probe verdict: healthy | 429 | unresolvable.
	Status string `json:"status"`
	// LastProbe is the probe's wall clock (zero when never probed —
	// the line renders unresolvable/never-probed, never a stale fake).
	LastProbe time.Time `json:"last_probe"`
	// Detail carries the probe's failure text verbatim (the provider's
	// own words) or the per-model breakdown when several defaults are
	// probed.
	Detail string `json:"detail,omitempty"`
}

// ModelProbeSource answers the health snapshot's spawn-surface
// question. Implementations MUST be cheap (a cached verdict — the
// probing loop lives in the app, never inside a health read) and MUST
// be honest (nil return = the line is absent; an unprobed surface
// renders unresolvable with its reason in Detail, never healthy).
type ModelProbeSource interface {
	DefaultModelProbe(ctx context.Context) *HealthDefaultModel
}

// WithModelProbeSource installs the probe seam. Nil (or absent) is the
// inert posture: board_health renders without the line — today's
// semantics byte-identical.
func WithModelProbeSource(src ModelProbeSource) Option {
	return func(s *Service) { s.modelProbe = src }
}

// healthDefaultModel attaches the probe line (nil source ⇒ absent).
func (s *Service) healthDefaultModel(ctx context.Context, h *Health) {
	if s.modelProbe == nil {
		return
	}
	h.DefaultModel = s.modelProbe.DefaultModelProbe(ctx)
}
