// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package codebuildecr

import (
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider/providertest"
)

// mustConfig parses raw as the factory does.
func mustConfig(t *testing.T, raw map[string]any) config {
	t.Helper()
	cfg, err := parseConfig(raw)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	return cfg
}

// newTestProvider is the provider bound to the fake AWS world: the same
// code path as New, with the SDK clients swapped for the fakes.
func newTestProvider(t *testing.T, f *fakeAWS, now func() time.Time) *Provider {
	t.Helper()
	return newProvider(mustConfig(t, testConfig()), f.clients(), provider.Deps{Now: now})
}

func harness() providertest.Harness {
	return providertest.Harness{
		NewBackend: func(t *testing.T) providertest.FakeBackend { return newFakeAWS(t) },
		New: func(t *testing.T, b providertest.FakeBackend, now func() time.Time) provider.ImageFactoryProvider {
			t.Helper()
			return newTestProvider(t, b.(*fakeAWS), now)
		},
		Meta:           Meta,
		Factory:        New,
		Config:         testConfig(),
		RequiredConfig: []string{"region", "projectName", "repository", "contextBucket"},
		Env:            map[string]string{},
	}
}

// TestConformance runs the shared §3.9 matrix against codebuild-ecr with
// fake AWS clients: Poll completion, Strict idempotency (one
// StartBuildBatch per BuildID; a changed re-dispatch is ErrConflict), the
// 150m deadline whose Cancel is StopBuildBatch, ECR not-found vs
// unavailable, and every multi-arch case.
func TestConformance(t *testing.T) {
	providertest.Run(t, harness())
}

// The harness really is the design §5.6 shape, and it passes the
// registry's startup checks (provider.New's capability validation).
func TestConformance_Shape(t *testing.T) {
	p := newTestProvider(t, newFakeAWS(t), time.Now)
	c := p.Capabilities()
	if c.Completion != provider.CompletionPoll || c.PollInterval != 20*time.Second || c.Idempotency != provider.IdempotencyStrict ||
		c.DispatchRetries != 2 || !c.AdoptExisting || c.MaxContextBytes != 1<<20 || c.MaxBuildDuration != 150*time.Minute {
		t.Fatalf("capabilities %+v: want Poll/20s, Strict, 2 retries, AdoptExisting, 1 MiB, 150m", c)
	}
	got, err := provider.New(Name, provider.Deps{}, testConfig())
	if err != nil {
		t.Fatalf("provider.New(%q): %v", Name, err)
	}
	if got.Name() != Name {
		t.Fatalf("provider.New built %q", got.Name())
	}
	_ = got.Close()
}
