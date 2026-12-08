// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package delivery

// files.go — the file-class pull+apply chain (design 0057 R2b, #1165):
// the one-pass core both harness supervisors share, moved from
// cmd/workspace-agentd's pullAndApplySpawnFiles.

import (
	"context"
	"errors"
)

// FilesOutcome is one pull+apply pass over the file-class manifest.
// Err != nil is the typed degrade (pull or apply refused — the
// last-good delivered set is kept); on success Rev is the anchored
// terminal revision over what THIS process applied and Anchor the
// served rev's anchored prefix (I4: the served content hash is never
// trusted).
type FilesOutcome struct {
	Rev    string
	Anchor string
	Reason string
	Err    error
	// ApplyFailed distinguishes the two degrade sources for the
	// caller's transition log: a pull failure never saw the manifest;
	// an apply failure had it in hand and refused it (path/mode
	// outside contract). Same loud posture, different operator signal.
	ApplyFailed bool
}

// PullAndApplyFiles is the one-pass core both supervisors share: pull
// the staged manifest, apply it through the uid-owned applier (the SAME
// applier seam — ownership by construction), report the terminal state.
// Callers own the last-good state, the transition logging, and the
// locking discipline; ctx must be a real context (the supervisors'
// lifetime contexts).
func PullAndApplyFiles(puller FilesPuller, applier Applier, ctx context.Context) FilesOutcome {
	files, reason, err := puller.PullFilesBounded(ctx)
	if err != nil {
		return FilesOutcome{Reason: reason, Err: err}
	}
	rev, applyErr := applier.Apply(files.Files)
	if applyErr != nil {
		out := FilesOutcome{Reason: ReasonFilesUnavailable, Err: applyErr, ApplyFailed: true}
		if errors.Is(applyErr, ErrBadDeliveryPath) {
			out.Reason = ReasonFilesBadPath
		}
		return out
	}
	anchor := AnchoredPrefix(files.Rev)
	return FilesOutcome{Rev: AnchoredSpawnRev(anchor, rev), Anchor: anchor}
}
