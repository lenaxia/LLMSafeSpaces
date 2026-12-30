// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package fake_test

import (
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider/fake"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider/providertest"
)

const testToken = "fake-backend-credential-7f3a9c"

// backend adapts *fake.Backend to providertest.FakeBackend (only the
// RegistryState type differs).
type backend struct{ *fake.Backend }

func (b backend) SetRegistry(s providertest.RegistryState) {
	b.Backend.SetRegistry(map[providertest.RegistryState]fake.RegistryState{
		providertest.RegistryOK:              fake.RegistryOK,
		providertest.RegistryNotFound:        fake.RegistryNotFound,
		providertest.RegistryUnavailable5xx:  fake.RegistryUnavailable5xx,
		providertest.RegistryUnavailableAuth: fake.RegistryUnavailableAuth,
	}[s])
}

func (b backend) Callback(buildID, token string) *http.Request {
	return b.Backend.Callback(buildID, token)
}

var _ providertest.FakeBackend = backend{}

// harness wires the fake to the suite: raw is its config subtree; mutate
// lets a meta-test variant lie.
func harness(raw map[string]any, mutate func(*fake.Config)) providertest.Harness {
	return providertest.Harness{
		NewBackend: func(*testing.T) providertest.FakeBackend { return backend{fake.NewBackend(testToken)} },
		New: func(t *testing.T, b providertest.FakeBackend, now func() time.Time) provider.ImageFactoryProvider {
			t.Helper()
			cfg, err := fake.DecodeConfig(raw)
			if err != nil {
				t.Fatalf("fake.DecodeConfig: %v", err)
			}
			cfg.Token = testToken
			if mutate != nil {
				mutate(&cfg)
			}
			bound, err := fake.Open(cfg, b.(backend).Backend, now)
			if err != nil {
				t.Fatalf("fake.Open: %v", err)
			}
			return bound
		},
		Meta:           fake.Meta,
		Factory:        fake.New,
		Config:         raw,
		RequiredConfig: []string{"repository"},
		Env:            map[string]string{fake.TokenEnv: testToken},
	}
}

var (
	// pollStrict is the codebuild-ecr shape.
	pollStrict = map[string]any{
		"repository":       "123456789012.dkr.ecr.us-west-2.amazonaws.com/llmsafespaces/ws",
		"completion":       "poll",
		"idempotency":      "strict",
		"pollInterval":     "20s",
		"maxBuildDuration": "150m",
		"dispatchRetries":  2,
	}
	// pushOutcomeOnly is the github-runner shape after S3b (45m deadline).
	pushOutcomeOnly = map[string]any{
		"repository":       "ghcr.io/lenaxia/llmsafespaces-images/ws",
		"completion":       "push",
		"idempotency":      "outcome-only",
		"maxBuildDuration": "45m",
	}
	// pushNoDeadline is github-runner as it is today (S3): no deadline.
	pushNoDeadline = map[string]any{
		"repository":  "ghcr.io/lenaxia/llmsafespaces-images/ws",
		"completion":  "push",
		"idempotency": "outcome-only",
	}
	// pollNoDeadline exercises the poll path without a core deadline.
	pollNoDeadline = map[string]any{
		"repository": "registry.fake.invalid:5000/llmsafespaces/ws",
	}
)

func TestConformance_PollStrict(t *testing.T) { providertest.Run(t, harness(pollStrict, nil)) }
func TestConformance_PushOutcomeOnly(t *testing.T) {
	providertest.Run(t, harness(pushOutcomeOnly, nil))
}
func TestConformance_PushNoDeadline(t *testing.T) { providertest.Run(t, harness(pushNoDeadline, nil)) }
func TestConformance_PollNoDeadline(t *testing.T) { providertest.Run(t, harness(pollNoDeadline, nil)) }

// ── meta-tests: the suite must FAIL a provider that pushes one arch ────

const metaEnv = "PROVIDERTEST_META_VARIANT"

// metaVariants are lying fakes: they claim both platforms in
// Capabilities, but their builds produce only BuildPlatforms.
var metaVariants = map[string]struct {
	raw       map[string]any
	platforms []string
}{
	"poll-amd64-only": {pollStrict, []string{"linux/amd64"}},
	"push-amd64-only": {pushOutcomeOnly, []string{"linux/amd64"}},
	"poll-arm64-only": {pollStrict, []string{"linux/arm64"}},
	"honest":          {pollStrict, nil}, // control: no lie
}

var lyingVariants = []string{"poll-amd64-only", "push-amd64-only", "poll-arm64-only"}

// TestMetaInner runs the suite against a lying variant. It only runs as
// the child process of TestMeta_OneArchProviderFailsSuite.
func TestMetaInner(t *testing.T) {
	name := os.Getenv(metaEnv)
	if name == "" {
		t.Skip("meta-test child; run via TestMeta_OneArchProviderFailsSuite")
	}
	v, ok := metaVariants[name]
	if !ok {
		t.Fatalf("unknown meta variant %q", name)
	}
	providertest.Run(t, harness(v.raw, func(c *fake.Config) { c.BuildPlatforms = v.platforms }))
}

// TestMeta_OneArchProviderFailsSuite proves the multi-arch case has
// teeth: a fake that pushes only one arch (while claiming both) FAILS
// TestTrace_OneArchSuccessRejected, and the failure is precisely the
// multi-arch contract, not collateral damage elsewhere in the suite.
func TestMeta_OneArchProviderFailsSuite(t *testing.T) {
	if os.Getenv(metaEnv) != "" {
		t.Skip("already the child")
	}
	for _, name := range lyingVariants {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestMetaInner$", "-test.v", "-test.count=1", "-test.timeout=120s")
			cmd.Env = append(os.Environ(), metaEnv+"="+name)
			out, err := cmd.CombinedOutput()
			log := string(out)
			if err == nil {
				t.Fatalf("the suite PASSED a provider that pushes only one arch:\n%s", log)
			}
			if _, isExit := err.(*exec.ExitError); !isExit {
				t.Fatalf("child did not run: %v\n%s", err, log)
			}
			mustContain := []string{
				"--- FAIL: TestMetaInner/TestTrace_OneArchSuccessRejected/provider_build_is_multi-arch",
				"the provider's own successful build lacks",
			}
			for _, s := range mustContain {
				if !strings.Contains(log, s) {
					t.Fatalf("child output lacks %q:\n%s", s, log)
				}
			}
			// The lie does not bleed into unrelated cases.
			mustPass := []string{
				"--- PASS: TestMetaInner/TestTrace_BackendFails",
				"--- PASS: TestMetaInner/TestTrace_CancelThenLateSuccess",
				"--- PASS: TestMetaInner/TestTrace_HangThenDeadline",
				"--- PASS: TestMetaInner/TestTrace_DispatchErrorAbandons",
				"--- PASS: TestMetaInner/TestConfig",
				"--- PASS: TestMetaInner/TestMultiArch_Capability",
			}
			for _, s := range mustPass {
				if !strings.Contains(log, s) {
					t.Fatalf("child output lacks %q (the one-arch lie broke an unrelated case):\n%s", s, log)
				}
			}
		})
	}
}

// The honest fake must not trip the meta harness: the same child with no
// lie passes, so the failures above are caused by the lie alone.
func TestMeta_HonestChildPasses(t *testing.T) {
	if os.Getenv(metaEnv) != "" {
		t.Skip("already the child")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestMetaInner$", "-test.count=1", "-test.timeout=120s")
	cmd.Env = append(os.Environ(), metaEnv+"=honest")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("honest child failed: %v\n%s", err, out)
	}
}
