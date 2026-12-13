// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// model.go — the #2307 board model hierarchy's STORAGE slice (design
// 0077 §2.3): the board-local ModelRef currency and the creator
// snapshot's ONE read seam.
//
// This is deliberately NOT the resolution machinery. The chain walk
// (story → epic → project → creator-snapshot), parse/qualify, the
// catalog source, the TTL cache, and the write-time validation belt
// against the workspace's model catalog are the RESOLUTION lane's
// (design 0077 §3/§4); the claim/spawn application is the APPLICATION
// lane's (§5). This file carries only what the storage layer needs to
// store and render model refs:
//
//   - ModelRef: the harness-agnostic ref shape (the ABI ModelRef's JSON
//     shape — {id, provider}); the board layer never touches
//     harness-specific config.
//   - SessionModelReader: the ONE read seam the creator snapshot's
//     single writer (CreateProject) consults — nil-inert (the
//     WithRoleDirectory pattern): a nil seam answers nothing and every
//     non-sessioned/cold shape stores NULL, byte-identically to
//     today's REST-era posture.

import (
	"context"
	"fmt"
	"strings"
)

// ModelRef is one model reference in the harness-agnostic currency the
// board layer stores and renders. It mirrors the ABI ModelRef's JSON
// shape ({id, provider}): ID is the model id, Provider the owning
// provider (empty for a BARE flat id whose provider was never
// qualified — the catalog may be unreachable at capture; qualification
// then happens at resolution time, never at storage).
type ModelRef struct {
	ID       string `json:"id"`
	Provider string `json:"provider,omitempty"`
}

// String renders the persisted-selection form: "provider/model" when a
// provider rides the ref, the bare flat id when it does not. The split
// convention is always on the FIRST "/" (the models_handler convention:
// "a/b/c" = provider a, model b/c) — one encoding everywhere, the
// workspace CRD's defaultModel shape.
func (m ModelRef) String() string {
	if m.Provider == "" {
		return m.ID
	}
	return m.Provider + "/" + m.ID
}

// ModelRefMax bounds one stored model ref (the PersonaRoleIDMax
// discipline: a cap on the stored text field — the config key value,
// the story's model_ref, the epic's model_ref, and the creator
// snapshot all carry the same text shape and ride the same cap). A
// qualified ref is short and opaque — a provider slug, a slash, and a
// model id, never a prompt.
const ModelRefMax = 256

// SessionModelReader resolves one live session's current model — the
// authority the creator snapshot's single writer consults ONCE at
// project create (design 0077 §2.3, R1: snapshot, not live-follow).
// A nil answer (nil seam, empty session, an unreadable session, a
// cold pod) is the honest-absence posture: the snapshot column stores
// NULL, never a fabricated ref. Installed through
// WithSessionModelReader; nil (or absent) is the inert contract —
// today's semantics, every REST-created project stores NULL.
type SessionModelReader func(ctx context.Context, workspaceID, sessionID string) *ModelRef

// WithSessionModelReader installs the creator snapshot's read seam
// (the Service-option pattern; nil-inert). The app wires the concrete
// adapter read (the harness-agnostic dedicated MODEL read — design
// 0077 §2.3); the storage layer only defines the seam.
func WithSessionModelReader(r SessionModelReader) Option {
	return func(s *Service) { s.sessionModelReader = r }
}

// validateModelRefText is the stored-text guard for the row columns
// (TaskInput.Model / EpicInput.Model): a ref must be non-empty (when
// PRESENT — nil and "" are the tri-state's legal values), trim-aware,
// and ≤ ModelRefMax. Both the qualified and the bare flat form are
// admitted at the schema level — qualification against the workspace's
// model catalog is the resolution lane's service belt (design 0077
// §4), not the storage guard's.
func validateModelRefText(field, v string) error {
	if strings.TrimSpace(v) == "" {
		return &GuardError{Code: GuardInput, Detail: fmt.Sprintf("%s requires a non-empty model reference (a bare flat id or a qualified provider/model ref); the empty string clears the override", field)}
	}
	if v != strings.TrimSpace(v) {
		return &GuardError{Code: GuardInput, Detail: fmt.Sprintf("%s must not carry leading/trailing whitespace (got %q)", field, v)}
	}
	if len(v) > ModelRefMax {
		return &GuardError{Code: GuardInput, Detail: fmt.Sprintf("%s model reference exceeds %d characters", field, ModelRefMax)}
	}
	return nil
}
