// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Command txacquirelint runs the pkg/lint/txacquire analyzer: it flags
// a pgxpool acquire (pool.Query/QueryRow/Exec/Begin/…) reachable while
// a pgx.Tx begun from a pool is still live — the issue #2535
// double-acquire deadlock class. Invoked by the Lint job in
// .github/workflows/ci.yml (`make txacquire-lint`).
//
// Usage:
//
//	txacquirelint ./...
package main

import (
	"golang.org/x/tools/go/analysis/singlechecker"

	"github.com/lenaxia/llmsafespaces/pkg/lint/txacquire"
)

func main() { singlechecker.Main(txacquire.Analyzer) }
