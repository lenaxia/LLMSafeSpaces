// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package contracttest holds the image factory's cross-layer contract
// tests: the real build core (buildsvc) wired to a REAL registered
// provider talking HTTP to a scripted backend, so an owner-mandated
// contract is proven end to end rather than per layer (story S3b: the
// multi-arch contract of design §3.11 through github-runner and ghcr).
//
// It has no production code. It is the one place a test may join buildsvc
// and a concrete provider: buildsvc's own tests use only provider/fake,
// and provider packages may not import the core's store layer (design
// §3.1), so neither can host these tests.
package contracttest
