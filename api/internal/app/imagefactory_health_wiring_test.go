// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"errors"
	"testing"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	"github.com/lenaxia/llmsafespaces/api/internal/logger"
)

// probeOnlyProvider answers Name and Probe; any build-side call panics
// through the nil embedded interface.
type probeOnlyProvider struct {
	provider.ImageFactoryProvider
	err error
}

func (p probeOnlyProvider) Name() string                { return "codebuild-ecr" }
func (p probeOnlyProvider) Probe(context.Context) error { return p.err }

// The regression guard for the member-side health wiring (the
// TestImageFactoryHandler_LoggerWired pattern). app.go builds the probe
// cache through wireImageFactoryHealth; this runs the same sequence —
// select → wire → the real boot probe feeding sel.Health.RecordProbe —
// and asserts the member gate sees the failure. Dropping the member
// SetHealth from the helper, or building a second cache for the boot
// probe, leaves builds "enabled" here and fails.
func TestWireImageFactoryHealth_MemberGateSharesProbeCache(t *testing.T) {
	probeErr := provider.Errorf(provider.ErrUnauthorized, "codebuild-ecr", "Probe",
		"AccessDenied: arn:aws:iam::123456789012:role/image-builder")
	sel := imageFactorySelection{Provider: probeOnlyProvider{err: probeErr}, Explicit: true}
	member := handlers.NewImageFactoryHandler(nil, nil)
	member.SetProvider(sel.Provider)

	if enabled, _ := member.BuildsStatus(); !enabled {
		t.Fatal("before wiring, a provider with no health cache must report enabled")
	}

	health := wireImageFactoryHealth(&sel, member)
	if health == nil || sel.Health != health {
		t.Fatal("wireImageFactoryHealth must record the cache on the selection and return it for the admin view")
	}
	if enabled, _ := member.BuildsStatus(); !enabled {
		t.Fatal("a never-probed provider must report enabled")
	}

	log, _ := logger.NewObserved()
	probeImageFactoryProvider(context.Background(), sel.Provider, log, sel.Health.RecordProbe)

	enabled, reason := member.BuildsStatus()
	if enabled {
		t.Fatal("the boot probe's failure must reach the member gate: the member handler is not wired to the shared probe cache")
	}
	if want := "the provider probe failed: unauthorized"; reason != want {
		t.Fatalf("reason = %q, want %q", reason, want)
	}
}

func TestWireImageFactoryHealth_NoProvider(t *testing.T) {
	sel := imageFactorySelection{Disabled: errors.New("github-runner: appId is required")}
	member := handlers.NewImageFactoryHandler(nil, nil)
	wireImageFactoryHealth(&sel, member)

	enabled, reason := member.BuildsStatus()
	if enabled || reason != "no image-build provider configured" {
		t.Fatalf("BuildsStatus() = %v, %q; want disabled with the no-provider reason", enabled, reason)
	}
}
