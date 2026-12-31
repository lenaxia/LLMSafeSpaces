// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Command promptoriginlint runs the pkg/lint/promptorigin analyzer: it
// enumerates every prompt writer (a call posting user-role text into an
// agent session) and fails the ones whose text carries no structured
// origin envelope (tsk-outland-yoke-covers). Invoked by the Lint job in
// .github/workflows/ci.yml (`make promptorigin-lint`).
//
// Usage:
//
//	promptoriginlint ./...
package main

import (
	"golang.org/x/tools/go/analysis/singlechecker"

	"github.com/lenaxia/llmsafespaces/pkg/lint/promptorigin"
)

func main() { singlechecker.Main(promptorigin.Analyzer) }
