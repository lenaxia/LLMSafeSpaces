// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package settings

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"

	pkginterfaces "github.com/lenaxia/llmsafespaces/pkg/interfaces"
)

// SeedStore is the database interface needed by the seed job.
type SeedStore interface {
	GetAllInstanceSettings(ctx context.Context) (map[string]json.RawMessage, error)
	InsertInstanceSettingIfMissing(ctx context.Context, key string, value json.RawMessage) (inserted bool, err error)
	// UpgradeUntouchedInstanceSetting replaces the row for key with to
	// ONLY when it still holds from AND has never been written since it
	// was inserted (the seed row an operator never edited — on Postgres,
	// updated_at = created_at; every admin PUT is an UPDATE that bumps
	// updated_at through trg_instance_settings_updated_at). Returns true
	// when the row was upgraded.
	UpgradeUntouchedInstanceSetting(ctx context.Context, key string, from, to json.RawMessage) (upgraded bool, err error)
}

// SupersededDefaults lists, per key, PREVIOUS schema defaults. Seed
// upgrades a row that still holds one of them, untouched since it was
// seeded, to the current default. Rationale: Seed materializes every
// default as a stored row at boot, so on an existing instance the
// old default is indistinguishable from an operator's value by
// content alone — but an operator's write always bumps updated_at.
// An explicitly stored value (any admin PUT, including one that wrote
// the old default back) is never rewritten.
//
// harness.enabled: ["opencode"] → ["opencode","pi"] (owner directive
// 2026-12-28, tsk-crimson-tanker-endures). Rollback note: an older API
// binary keeps the upgraded row; it may lack the buildability filter,
// so on a non-sidecar controller withdraw pi explicitly
// (harness_enabled_set ["opencode"]) before rolling back.
var SupersededDefaults = map[string][]any{
	"harness.enabled": {[]string{"opencode"}},
}

// SeedResult contains the outcome of a seed operation.
type SeedResult struct {
	Inserted int
	Skipped  int
	// Upgraded counts untouched seed rows moved from a superseded
	// default to the current one (SupersededDefaults).
	Upgraded int
	Orphaned []string
}

// Seed inserts schema defaults for any missing instance settings keys and
// detects orphaned keys (in DB but not in current schema).
func Seed(ctx context.Context, store SeedStore, logger pkginterfaces.LoggerInterface) (*SeedResult, error) {
	result := &SeedResult{}

	// Get current DB state
	existing, err := store.GetAllInstanceSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("seed: failed to read existing settings: %w", err)
	}

	// Build index of current schema keys
	schemaKeys := make(map[string]bool)
	for _, def := range InstanceSettings() {
		schemaKeys[def.Key] = true
		// A statically ReadOnly key is a Helm projection with no DB value
		// (email.*); seeding a row for it would only store an inert copy.
		if def.ReadOnly {
			continue
		}

		raw, err := json.Marshal(def.Default)
		if err != nil {
			return nil, fmt.Errorf("seed: failed to marshal default for %q: %w", def.Key, err)
		}

		inserted, err := store.InsertInstanceSettingIfMissing(ctx, def.Key, raw)
		if err != nil {
			return nil, fmt.Errorf("seed: failed to insert %q: %w", def.Key, err)
		}

		if inserted {
			result.Inserted++
		} else if up, err := upgradeSupersededDefault(ctx, store, def.Key, existing[def.Key], raw); err != nil {
			return nil, err
		} else if up {
			result.Upgraded++
			if logger != nil {
				logger.Info("instance_setting_seed_default_upgraded",
					"key", def.Key,
					"from", string(existing[def.Key]),
					"to", string(raw),
				)
			}
		} else {
			result.Skipped++
			if logger != nil {
				logger.Info("instance_setting_seed_skipped",
					"key", def.Key,
					"schema_default", string(raw),
				)
			}
		}
	}

	// Detect orphaned keys
	for key := range existing {
		if !schemaKeys[key] {
			result.Orphaned = append(result.Orphaned, key)
			if logger != nil {
				logger.Warn("instance_setting_orphaned",
					"key", key,
					"hint", fmt.Sprintf("removed in schema v%d, consider DELETE", SchemaVersion),
				)
			}
		}
	}

	return result, nil
}

// upgradeSupersededDefault applies SupersededDefaults to one existing
// row: when the stored value equals a superseded default it asks the
// store to swap in the current default, guarded store-side on the row
// being untouched since its insert.
func upgradeSupersededDefault(ctx context.Context, store SeedStore, key string, stored, current json.RawMessage) (bool, error) {
	olds := SupersededDefaults[key]
	if len(olds) == 0 || stored == nil {
		return false, nil
	}
	var storedVal any
	if err := json.Unmarshal(stored, &storedVal); err != nil {
		return false, nil //nolint:nilerr // an unparsable row is not a superseded default; leave it
	}
	for _, old := range olds {
		oldRaw, err := json.Marshal(old)
		if err != nil {
			return false, fmt.Errorf("seed: failed to marshal superseded default for %q: %w", key, err)
		}
		var oldVal any
		_ = json.Unmarshal(oldRaw, &oldVal)
		if !reflect.DeepEqual(storedVal, oldVal) {
			continue
		}
		up, err := store.UpgradeUntouchedInstanceSetting(ctx, key, oldRaw, current)
		if err != nil {
			return false, fmt.Errorf("seed: failed to upgrade superseded default for %q: %w", key, err)
		}
		return up, nil
	}
	return false, nil
}

// SeedThenLoad runs Seed and then reloads svc's cache from the store, in
// that order, on every boot. Seed can rewrite a stored row
// (SupersededDefaults). Loading first would cache the pre-upgrade value
// for the 60s TTL, so on the upgrade boot EnabledHarnesses would serve
// the stale opencode-only offer, and harness binds are permanent (review
// of #2647). Start always reads the store, so it also replaces anything
// a lazy read cached before Seed. A load failure is logged and is not
// fatal (reads fall back to schema defaults, as before). The Seed
// result and error are returned for the caller to log.
func SeedThenLoad(ctx context.Context, store SeedStore, svc *InstanceService, logger pkginterfaces.LoggerInterface) (*SeedResult, error) {
	result, seedErr := Seed(ctx, store, logger)
	if err := svc.Start(); err != nil && logger != nil { //nolint:contextcheck // Start bounds its own load (5s), as the old boot call did
		logger.Warn("Instance settings failed to start (will use defaults)", "error", err.Error())
	}
	return result, seedErr
}
