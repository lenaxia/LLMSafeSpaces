// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"io"

	sec "github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// syncAuthStoreFileAfterStage re-merges a runtime batch's staged
// providers into opencode's auth.json FILE on the 2.x arm.
//
// On opencode 2.x the live credential store is opencode's own database;
// the runtime StageCredentials PUT lands there and never touches
// auth.json. The file is written only at boot (boot_harness.go's
// materialize chain), so whatever the BOOT batch carried stays in it for
// the pod's lifetime. Under relay-only key delivery in migration mode
// (design 0061 §4) a boot that races controller staging delivers the
// pre-flip RAW key; the later token batch updated the live store and
// agent-config.json but left the raw key in rt/auth.json, readable by
// the sandbox uid (tsk-inky-finch-masks; nightly run 52423284408's
// rogue-agent sweep R1). The merge overwrites each staged slug's entry
// with the batch's value (the token once staging converges) and drops the
// entry of a staged slug with no key to write (IRSA-backed or keyless —
// the file-side mirror of PushCredentials' live-store delete), so the
// file never outlives a superseded key for a slug the batch carries.
//
// 1.x needs nothing here: its PUT /auth writes this same file. Called
// only from the opencode arm of newCredentialStager (pi has no opencode
// auth store).
func syncAuthStoreFileAfterStage(home string, staged []sec.LLMProviderData, serverV2 bool) error {
	if !serverV2 || len(staged) == 0 {
		return nil
	}
	return writeStagedProvidersToAuthStoreW(io.Discard, preBootAuthJSONPath(home), staged)
}
