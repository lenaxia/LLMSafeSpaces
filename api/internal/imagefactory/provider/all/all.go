// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package all registers every image factory provider. It is the ONLY file
// touched to add a provider (one blank import each), and app.go is the
// only importer.
package all

// One blank import per provider, e.g.
//
//	_ "github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider/codebuildecr"
//
// The list is empty until the first provider lands (design §8, S3/S4).
