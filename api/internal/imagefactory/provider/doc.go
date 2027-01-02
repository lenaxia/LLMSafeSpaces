// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package provider is the image factory's provider seam: the
// ImageFactoryProvider interface, its types and error taxonomy, the
// registry, and the multi-arch contract (RequiredPlatforms,
// VerifyMultiArch).
//
// Everything specific to a build backend or registry (GitHub Actions +
// ghcr, CodeBuild + ECR, …) lives in exactly one sub-package that
// implements ImageFactoryProvider. The core (buildsvc), the handlers, the
// workspace service and the controller know only this package (README-LLM
// Rule 12: containment behind one seam).
//
// # Layout
//
//	provider/               interface, types, errors, registry, multi-arch contract
//	provider/providertest/  shared conformance suite (Run), every provider must pass it
//	provider/fake/          reference in-memory provider (passes the suite)
//	provider/<name>/        one package per provider, registered from init()
//	provider/all/           one blank import per provider; only app.go imports it
//
// # Dependency rule
//
// Packages under provider/ may import the imagefactory domain package, the
// standard library and SDKs. They never import handlers, database, server
// or app, and a provider never imports another provider. dependency_test.go
// enforces this with `go list -deps`.
//
// # Adding a provider
//
//  1. Create provider/<name>/ implementing ImageFactoryProvider with a
//     private config struct and Validate().
//  2. In register.go: func init() { provider.Register(provider.Meta{Name:
//     "<name>", SecretEnv: …}, New) }. New must do no network I/O.
//  3. Add <name>_conformance_test.go calling providertest.Run with a fake
//     backend, and make it pass. The multi-arch cases are not skippable.
//  4. Add one blank import to provider/all/all.go.
//  5. Document imageFactory.providers.<name> in the package README.
//
// You do not edit the core, handlers, config.go, chart templates, the
// controller or migrations. If you need to, the interface is missing
// something: extend it (and the suite) in its own change first.
//
// # The multi-arch contract
//
// Every factory image is an index containing linux/amd64 and linux/arm64.
// New rejects a provider whose Capabilities().Architectures lacks a
// RequiredPlatforms entry, and the core calls VerifyMultiArch on every
// success path: a provider's self-reported success is necessary but never
// sufficient.
package provider
