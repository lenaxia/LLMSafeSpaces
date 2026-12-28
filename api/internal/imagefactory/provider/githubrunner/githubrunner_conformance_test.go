// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package githubrunner

import (
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider/providertest"
)

// testAppID is the fixture App id (a secret for the suite's leak checks).
const testAppID = "424242-fixture-app"

func testEnv() map[string]string {
	return map[string]string{AppIDEnv: testAppID, PrivateKeyEnv: testRSAKey}
}

func harness() providertest.Harness {
	env := testEnv()
	return providertest.Harness{
		NewBackend: func(t *testing.T) providertest.FakeBackend { return newFakeGitHub(t) },
		New: func(t *testing.T, b providertest.FakeBackend, now func() time.Time) provider.ImageFactoryProvider {
			t.Helper()
			f := b.(*fakeGitHub)
			// Through the registry, as app.go builds it (provider.New
			// also runs the startup capability checks).
			p, err := provider.New(Name, provider.Deps{
				HTTPClient: f.srv.Client(),
				Getenv:     func(k string) string { return env[k] },
				Now:        now,
			}, f.config())
			if err != nil {
				t.Fatalf("provider.New(%q): %v", Name, err)
			}
			return p
		},
		Meta:    Meta,
		Factory: New,
		Config: map[string]any{
			"owner":      fakeOwner,
			"repo":       fakeRepo,
			"workflowId": fakeWorkflow,
			"ref":        "main",
			"imageRepo":  DefaultImageRepo,
		},
		RequiredConfig: []string{"owner", "repo", "workflowId"},
		Env:            env,
	}
}

// TestConformance runs the shared §3.9 matrix against github-runner as it
// is after story S3b: Push completion, OutcomeOnly idempotency, and the
// 45m core deadline (so the deadline cases — HangThenDeadline, lost
// completion, registry down until the deadline — run instead of
// documenting NEG_PushNoDeadline).
func TestConformance(t *testing.T) {
	providertest.Run(t, harness())
}

// The harness really is the S3b shape.
func TestConformance_Shape(t *testing.T) {
	f := newFakeGitHub(t)
	p := harness().New(t, f, time.Now)
	c := p.Capabilities()
	if c.Completion != provider.CompletionPush || c.Idempotency != provider.IdempotencyOutcomeOnly || c.MaxBuildDuration != 45*time.Minute {
		t.Fatalf("capabilities %+v: want Push, OutcomeOnly, 45m deadline", c)
	}
}
