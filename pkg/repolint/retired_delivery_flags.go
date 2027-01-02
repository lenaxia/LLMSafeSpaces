// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package repolint

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// RetiredDeliveryFlagsReport lists references to the retired delivery
// switches (tsk-obscure-recital-prosper).
type RetiredDeliveryFlagsReport struct {
	Violations []string
}

func (r RetiredDeliveryFlagsReport) OK() bool { return len(r.Violations) == 0 }

func (r RetiredDeliveryFlagsReport) String() string {
	if r.OK() {
		return "ok: no references to the retired delivery flags"
	}
	var b strings.Builder
	b.WriteString("references to the retired delivery flags present (the agentd delivery ledger and opencode 2.x delivery are unconditional; there is no switch to set):\n")
	for _, v := range r.Violations {
		fmt.Fprintf(&b, "  - %s\n", v)
	}
	b.WriteString("CHANGELOG.md and the historical worklogs/, design/ and reports/ trees are exempt.\n")
	return b.String()
}

// retiredDeliveryFlags are the env names and helm values of the two
// removed switches. The names are split so this file does not match
// itself.
var retiredDeliveryFlags = []string{
	"OPENCODE_V2_" + "DELIVERY",
	"AGENTD_STATE_" + "AUTHORITY",
	"opencodeV2" + "Delivery",
	"agentdState" + "Authority",
}

// retiredDeliveryFlagsExemptDirs are historical-record trees.
var retiredDeliveryFlagsExemptDirs = []string{
	"worklogs",
	"design",
	"reports",
}

// retiredDeliveryFlagsExemptFiles are root-relative files that record
// the removal itself.
var retiredDeliveryFlagsExemptFiles = []string{
	"CHANGELOG.md",
}

// RetiredDeliveryFlagsCheck fails when any non-historical text file
// names a retired delivery flag: code, charts, scripts, workflows and
// live docs alike, so neither the switch nor a doc telling an operator
// to set it can come back.
func RetiredDeliveryFlagsCheck(root string) (RetiredDeliveryFlagsReport, error) {
	var violations []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" || name == "node_modules" || name == "dist" {
				return filepath.SkipDir
			}
			if path != root {
				for _, ex := range retiredDeliveryFlagsExemptDirs {
					if name == ex {
						return filepath.SkipDir
					}
				}
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, rErr := filepath.Rel(root, path)
		if rErr != nil {
			return rErr
		}
		rel = filepath.ToSlash(rel)
		for _, ex := range retiredDeliveryFlagsExemptFiles {
			if rel == ex {
				return nil
			}
		}
		data, rErr := os.ReadFile(path) //nolint:gosec // G122: repo-rooted lint scan (same trust domain as deleted_symbols.go's read)
		if rErr != nil {
			return rErr
		}
		if bytes.IndexByte(data, 0) >= 0 {
			return nil // binary
		}
		for _, flag := range retiredDeliveryFlags {
			if bytes.Contains(data, []byte(flag)) {
				violations = append(violations, fmt.Sprintf("%s: %s", rel, flag))
			}
		}
		return nil
	})
	if err != nil {
		return RetiredDeliveryFlagsReport{}, fmt.Errorf("walk %s: %w", root, err)
	}
	return RetiredDeliveryFlagsReport{Violations: violations}, nil
}
