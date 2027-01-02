// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package fake_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider/fake"
)

func newFake(t *testing.T, raw map[string]any) (provider.ImageFactoryProvider, error) {
	t.Helper()
	return fake.New(provider.Deps{Getenv: func(k string) string {
		if k == fake.TokenEnv {
			return testToken
		}
		return ""
	}}, raw)
}

func TestFactory_RejectsInvalidConfig(t *testing.T) {
	base := func(kv ...any) map[string]any {
		m := map[string]any{"repository": "registry.fake.invalid/ws"}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	}
	cases := []struct {
		name string
		raw  map[string]any
		want string
	}{
		{"no repository", map[string]any{}, "repository is required"},
		{"repository without path", base("repository", "registry"), "must be <host>/<path>"},
		{"repository with scheme", base("repository", "https://r.example/ws"), "must be <host>/<path>"},
		{"repository with tag", base("repository", "r.example/ws:latest"), "must be <host>/<path>"},
		{"repository with digest", base("repository", "r.example/ws@sha256:abc"), "must be <host>/<path>"},
		{"bad completion", base("completion", "webhook"), "completion \"webhook\""},
		{"bad idempotency", base("idempotency", "maybe"), "idempotency \"maybe\""},
		{"bad duration", base("maxBuildDuration", "soon"), "maxBuildDuration"},
		{"duration of wrong type", base("pollInterval", 20), "want a duration string"},
		{"negative duration", base("maxBuildDuration", "-1m"), "must not be negative"},
		{"negative poll interval", base("pollInterval", "-5s", "completion", "poll"), "pollInterval must be positive"},
		{"retries under outcome-only", base("idempotency", "outcome-only", "dispatchRetries", 1), "dispatchRetries must be 0"},
		{"fractional retries", base("dispatchRetries", 1.5), "want an integer"},
		{"string for string field of wrong type", base("completion", 3), "want a string"},
		{"unknown key", base("projectName", "x"), "unknown key \"projectName\""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := newFake(t, tc.raw)
			if !errors.Is(err, provider.ErrConfig) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want ErrConfig containing %q", err, tc.want)
			}
			if strings.Contains(err.Error(), testToken) {
				t.Fatal("config error leaks the token")
			}
		})
	}
}

func TestFactory_AcceptsViperLowercasedKeysAndNumericForms(t *testing.T) {
	p, err := newFake(t, map[string]any{
		"repository": "r.example:5000/ws", "maxbuildduration": "2h", "dispatchretries": float64(2), "pollinterval": 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	c := p.Capabilities()
	if c.MaxBuildDuration != 2*time.Hour || c.DispatchRetries != 2 || c.PollInterval != 5*time.Second || c.Completion != provider.CompletionPoll {
		t.Fatalf("capabilities %+v", c)
	}
}

var registerOnce sync.Once

func TestFactory_RegistersThroughProviderNew(t *testing.T) {
	registerOnce.Do(func() { provider.Register(fake.Meta, fake.New) }) // -count>1 safe
	t.Setenv(fake.TokenEnv, testToken)
	t.Setenv("SOME_OTHER_SECRET", "nope")
	p, err := provider.New(fake.Name, provider.Deps{}, map[string]any{"repository": "r.example/ws"})
	if err != nil {
		t.Fatalf("provider.New: %v", err)
	}
	if p.Name() != fake.Name {
		t.Fatalf("Name %q", p.Name())
	}
	if err := p.Probe(context.Background()); err != nil {
		t.Fatalf("Probe: %v", err)
	}
	_ = p.Close()
	if err := p.Probe(context.Background()); err == nil {
		t.Fatal("Probe after Close succeeded")
	}
}

func TestVerifyCallback_RejectsMalformedAndMisaddressed(t *testing.T) {
	b := fake.NewBackend(testToken)
	cfg, err := fake.DecodeConfig(pushOutcomeOnly)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Token = testToken
	p, err := fake.Open(cfg, b, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	req := provider.DispatchRequest{
		BuildID: "b1", Key: provider.BuildKey{Hash: "s-1", BaseVersion: "1"}, Architectures: provider.RequiredPlatforms,
		Callback: &provider.CallbackSpec{URL: "https://x.invalid/cb", Token: "tok-b1"},
	}
	req.Target = p.ImageTarget(req.Key)
	if _, err := p.Dispatch(ctx, req); err != nil {
		t.Fatal(err)
	}
	b.Complete("b1", "sha256:1")
	h := provider.BuildHandle{BuildID: "b1", Secret: "tok-b1", Target: req.Target}

	newReq := func(body string) *http.Request {
		r, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://x.invalid/cb", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer tok-b1")
		return r
	}
	if _, err := p.VerifyCallback(ctx, h, newReq("{not json")); !errors.Is(err, provider.ErrInvalidRequest) {
		t.Fatalf("malformed body: %v", err)
	}
	if _, err := p.VerifyCallback(ctx, h, newReq(`{"buildId":"b2","status":"succeeded"}`)); !errors.Is(err, provider.ErrCallbackRejected) {
		t.Fatalf("misaddressed callback: %v", err)
	}
	if _, err := p.VerifyCallback(ctx, h, newReq(`{"buildId":"b1","status":"exploded"}`)); !errors.Is(err, provider.ErrInvalidRequest) {
		t.Fatalf("unknown status: %v", err)
	}
	noSecret := h
	noSecret.Secret = ""
	if _, err := p.VerifyCallback(ctx, noSecret, b.Callback("b1", "")); !errors.Is(err, provider.ErrCallbackRejected) {
		t.Fatalf("empty stored secret must reject even an empty token: %v", err)
	}
	obs, err := p.VerifyCallback(ctx, h, b.Callback("b1", "tok-b1"))
	if err != nil || obs.Phase != provider.PhaseSucceeded || obs.Digest != "sha256:1" {
		t.Fatalf("good callback: %+v, %v", obs, err)
	}
}

func TestDispatch_RejectsInvalidRequests(t *testing.T) {
	p, err := newFake(t, map[string]any{"repository": "r.example/ws"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := p.Dispatch(ctx, provider.DispatchRequest{}); !errors.Is(err, provider.ErrInvalidRequest) {
		t.Fatalf("empty BuildID: %v", err)
	}
	if _, err := p.Dispatch(ctx, provider.DispatchRequest{BuildID: "x", Architectures: []string{"linux/s390x"}}); !errors.Is(err, provider.ErrInvalidRequest) {
		t.Fatalf("unoffered arch: %v", err)
	}
	push, err := newFake(t, pushOutcomeOnly)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := push.Dispatch(ctx, provider.DispatchRequest{BuildID: "x"}); !errors.Is(err, provider.ErrInvalidRequest) {
		t.Fatalf("push without callback: %v", err)
	}
}

func TestDispatch_WrongCredentialIsUnauthorized(t *testing.T) {
	cfg, err := fake.DecodeConfig(pollStrict)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Token = "rotated-away-credential"
	p, err := fake.Open(cfg, fake.NewBackend(testToken), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Dispatch(context.Background(), provider.DispatchRequest{BuildID: "x", Architectures: provider.RequiredPlatforms})
	if !errors.Is(err, provider.ErrUnauthorized) || strings.Contains(err.Error(), "rotated-away-credential") {
		t.Fatalf("err = %v", err)
	}
}
