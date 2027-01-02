// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// stubProvider is a minimal ImageFactoryProvider for registry tests.
type stubProvider struct {
	name   string
	caps   Capabilities
	closed *bool
}

func (s *stubProvider) Name() string               { return s.name }
func (s *stubProvider) Capabilities() Capabilities { return s.caps }
func (s *stubProvider) Dispatch(context.Context, DispatchRequest) (DispatchResult, error) {
	return DispatchResult{}, nil
}
func (s *stubProvider) Status(context.Context, BuildHandle) (Observation, error) {
	return Observation{}, nil
}
func (s *stubProvider) VerifyCallback(context.Context, BuildHandle, *http.Request) (Observation, error) {
	return Observation{}, nil
}
func (s *stubProvider) Cancel(context.Context, BuildHandle) error { return nil }
func (s *stubProvider) ImageTarget(k BuildKey) ImageTarget {
	return ImageTarget{Repository: "r.example/ws", Tag: DefaultTag(k)}
}
func (s *stubProvider) ResolveImage(context.Context, ImageTarget) (ResolvedImage, error) {
	return ResolvedImage{}, nil
}
func (s *stubProvider) PullRef(t ImageTarget, _ ResolvedImage) string { return t.String() }
func (s *stubProvider) Probe(context.Context) error                   { return nil }
func (s *stubProvider) Close() error {
	if s.closed != nil {
		*s.closed = true
	}
	return nil
}

func goodCaps() Capabilities {
	return Capabilities{Completion: CompletionPoll, PollInterval: time.Second, Architectures: []string{"linux/amd64", "linux/arm64"}}
}

func stubFactory(name string, caps Capabilities, closed *bool) Factory {
	return func(Deps, map[string]any) (ImageFactoryProvider, error) {
		return &stubProvider{name: name, caps: caps, closed: closed}, nil
	}
}

func mustPanic(t *testing.T, want string, f func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected a panic containing %q", want)
		}
		if msg := fmt.Sprint(r); !strings.Contains(msg, want) {
			t.Fatalf("panic %q does not contain %q", msg, want)
		}
	}()
	f()
}

func TestRegister_PanicsOnDuplicateName(t *testing.T) {
	r := newRegistry()
	r.register(Meta{Name: "dup"}, stubFactory("dup", goodCaps(), nil))
	mustPanic(t, `provider "dup" registered twice`, func() {
		r.register(Meta{Name: "dup"}, stubFactory("dup", goodCaps(), nil))
	})
}

func TestRegister_PanicsOnInvalidInput(t *testing.T) {
	for _, name := range []string{"", "Upper", "under_score", "-lead", "trail-", "dou--ble", "sp ace"} {
		t.Run("name "+name, func(t *testing.T) {
			mustPanic(t, "invalid provider name", func() { newRegistry().register(Meta{Name: name}, stubFactory(name, goodCaps(), nil)) })
		})
	}
	t.Run("nil factory", func(t *testing.T) {
		mustPanic(t, "nil factory", func() { newRegistry().register(Meta{Name: "x"}, nil) })
	})
	t.Run("empty SecretEnv entry", func(t *testing.T) {
		mustPanic(t, "empty SecretEnv", func() {
			newRegistry().register(Meta{Name: "x", SecretEnv: []string{"A", " "}}, stubFactory("x", goodCaps(), nil))
		})
	})
}

func TestRegister_AcceptsValidNames(t *testing.T) {
	r := newRegistry()
	for _, n := range []string{"github-runner", "codebuild-ecr", "fake", "a1-b2-c3"} {
		r.register(Meta{Name: n}, stubFactory(n, goodCaps(), nil))
	}
	if got := strings.Join(r.names(), ","); got != "a1-b2-c3,codebuild-ecr,fake,github-runner" {
		t.Fatalf("names() = %q, want sorted list", got)
	}
}

func TestNew_UnknownProviderListsNames(t *testing.T) {
	r := newRegistry()
	r.register(Meta{Name: "github-runner"}, stubFactory("github-runner", goodCaps(), nil))
	r.register(Meta{Name: "codebuild-ecr"}, stubFactory("codebuild-ecr", goodCaps(), nil))

	_, err := r.new("codebuld-ecr", Deps{}, nil)
	if !errors.Is(err, ErrUnknownProvider) {
		t.Fatalf("err = %v, want ErrUnknownProvider", err)
	}
	want := `imageFactory.provider "codebuld-ecr" is not a registered provider (registered: codebuild-ecr, github-runner)`
	if err.Error() != want {
		t.Fatalf("message:\n got %q\nwant %q", err.Error(), want)
	}
	if errors.Is(err, ErrConfig) {
		t.Fatalf("unknown provider must not masquerade as ErrConfig")
	}
}

func TestNew_UnknownProviderWithEmptyRegistry(t *testing.T) {
	_, err := newRegistry().new("nope", Deps{}, nil)
	if !errors.Is(err, ErrUnknownProvider) || !strings.Contains(err.Error(), "(registered: none)") {
		t.Fatalf("err = %v", err)
	}
}

// The package-level New/Names use the default registry.
func TestNew_PackageLevelUnknownProvider(t *testing.T) {
	_, err := New("nope", Deps{}, nil)
	if !errors.Is(err, ErrUnknownProvider) {
		t.Fatalf("err = %v, want ErrUnknownProvider", err)
	}
	if !strings.Contains(err.Error(), "(registered: ") {
		t.Fatalf("message %q does not list registered names", err)
	}
	for _, n := range Names() {
		if !strings.Contains(err.Error(), n) {
			t.Fatalf("message %q omits registered %q", err, n)
		}
	}
}

var packageLevelRuns atomic.Int32

func TestRegisterAndNew_PackageLevel(t *testing.T) {
	// The default registry is process-global: a fresh name per run keeps
	// -count>1 from tripping the duplicate panic.
	name := fmt.Sprintf("registry-test-only-%d", packageLevelRuns.Add(1))
	Register(Meta{Name: name}, stubFactory(name, goodCaps(), nil))
	p, err := New(name, Deps{}, nil)
	if err != nil || p.Name() != name {
		t.Fatalf("New = %v, %v", p, err)
	}
	found := false
	for _, n := range Names() {
		found = found || n == name
	}
	if !found {
		t.Fatalf("Names() = %v lacks %q", Names(), name)
	}
	mustPanic(t, "registered twice", func() { Register(Meta{Name: name}, stubFactory(name, goodCaps(), nil)) })
}

func TestNew_FactoryErrors(t *testing.T) {
	t.Run("ErrConfig passes through unchanged", func(t *testing.T) {
		r := newRegistry()
		cfgErr := Errorf(ErrConfig, "x", "", "projectName is required")
		r.register(Meta{Name: "x"}, func(Deps, map[string]any) (ImageFactoryProvider, error) { return nil, cfgErr })
		_, err := r.new("x", Deps{}, nil)
		if err != cfgErr { //nolint:errorlint // identity: passed through unchanged
			t.Fatalf("err = %v, want the factory's error", err)
		}
		if err.Error() != "x: invalid config: projectName is required" {
			t.Fatalf("message = %q", err.Error())
		}
	})
	t.Run("other errors become ErrConfig naming the provider", func(t *testing.T) {
		r := newRegistry()
		cause := errors.New("boom")
		r.register(Meta{Name: "x"}, func(Deps, map[string]any) (ImageFactoryProvider, error) { return nil, cause })
		_, err := r.new("x", Deps{}, nil)
		if !errors.Is(err, ErrConfig) || !errors.Is(err, cause) || !strings.HasPrefix(err.Error(), "x: ") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a provider returned with an error is closed", func(t *testing.T) {
		r := newRegistry()
		closed := false
		r.register(Meta{Name: "x"}, func(Deps, map[string]any) (ImageFactoryProvider, error) {
			return &stubProvider{name: "x", caps: goodCaps(), closed: &closed}, errors.New("half-built")
		})
		if _, err := r.new("x", Deps{}, nil); err == nil || !closed {
			t.Fatalf("err = %v, closed = %v", err, closed)
		}
	})
	t.Run("nil provider without error", func(t *testing.T) {
		r := newRegistry()
		r.register(Meta{Name: "x"}, func(Deps, map[string]any) (ImageFactoryProvider, error) { return nil, nil })
		if _, err := r.new("x", Deps{}, nil); !errors.Is(err, ErrConfig) {
			t.Fatalf("err = %v, want ErrConfig", err)
		}
	})
	t.Run("raw nil reaches the factory as an empty map", func(t *testing.T) {
		r := newRegistry()
		r.register(Meta{Name: "x"}, func(_ Deps, raw map[string]any) (ImageFactoryProvider, error) {
			if raw == nil {
				return nil, errors.New("raw is nil")
			}
			return &stubProvider{name: "x", caps: goodCaps()}, nil
		})
		if _, err := r.new("x", Deps{}, nil); err != nil {
			t.Fatal(err)
		}
	})
}

func TestNew_ValidatesTheBuiltProvider(t *testing.T) {
	mod := func(f func(*Capabilities)) Capabilities { c := goodCaps(); f(&c); return c }
	cases := []struct {
		name     string
		provName string
		caps     Capabilities
		wantErr  string
	}{
		{"name mismatch", "other", goodCaps(), `factory built provider "other"`},
		{"one-arch provider cannot boot", "x", mod(func(c *Capabilities) { c.Architectures = []string{"linux/amd64"} }), "multi-arch contract: provider does not offer linux/arm64"},
		{"no architectures", "x", mod(func(c *Capabilities) { c.Architectures = nil }), "does not offer linux/amd64, linux/arm64"},
		{"no completion mode", "x", mod(func(c *Capabilities) { c.Completion = 0 }), "no completion mode"},
		{"poll without interval", "x", mod(func(c *Capabilities) { c.PollInterval = 0 }), "positive PollInterval"},
		{"retries under OutcomeOnly", "x", mod(func(c *Capabilities) { c.Idempotency = IdempotencyOutcomeOnly; c.DispatchRetries = 1 }), "DispatchRetries must be 0"},
		{"negative retries", "x", mod(func(c *Capabilities) { c.DispatchRetries = -1 }), "DispatchRetries must be 0"},
		{"negative duration", "x", mod(func(c *Capabilities) { c.MaxBuildDuration = -time.Second }), "must not be negative"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRegistry()
			closed := false
			r.register(Meta{Name: "x"}, stubFactory(tc.provName, tc.caps, &closed))
			p, err := r.new("x", Deps{}, nil)
			if !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want ErrConfig containing %q", err, tc.wantErr)
			}
			if p != nil || !closed {
				t.Fatalf("rejected provider must be closed and not returned (p=%v closed=%v)", p, closed)
			}
		})
	}
	t.Run("push-only with retries 0 and extra architectures is valid", func(t *testing.T) {
		r := newRegistry()
		caps := Capabilities{Completion: CompletionPush, Idempotency: IdempotencyOutcomeOnly, Architectures: []string{"linux/arm64", "linux/riscv64", "linux/amd64"}}
		r.register(Meta{Name: "x"}, stubFactory("x", caps, nil))
		if _, err := r.new("x", Deps{}, nil); err != nil {
			t.Fatal(err)
		}
	})
}

func TestNew_FiltersGetenvToSecretEnv(t *testing.T) {
	r := newRegistry()
	var seen map[string]string
	r.register(Meta{Name: "x", SecretEnv: []string{"X_TOKEN"}}, func(d Deps, _ map[string]any) (ImageFactoryProvider, error) {
		seen = map[string]string{
			"X_TOKEN": d.Getenv("X_TOKEN"),
			"OTHER":   d.Getenv("OTHER"),
			"DB_PASS": d.Getenv("DB_PASS"),
			"x_token": d.Getenv("x_token"),
			"":        d.Getenv(""),
		}
		return &stubProvider{name: "x", caps: goodCaps()}, nil
	})
	env := map[string]string{"X_TOKEN": "t0k", "OTHER": "o", "DB_PASS": "secret", "x_token": "lower"}
	var asked []string
	getenv := func(k string) string { asked = append(asked, k); return env[k] }
	if _, err := r.new("x", Deps{Getenv: getenv}, nil); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"X_TOKEN": "t0k", "OTHER": "", "DB_PASS": "", "x_token": "", "": ""}
	for k, v := range want {
		if seen[k] != v {
			t.Errorf("Getenv(%q) = %q, want %q", k, seen[k], v)
		}
	}
	if strings.Join(asked, ",") != "X_TOKEN" {
		t.Errorf("the underlying Getenv was consulted for %v; only declared names may reach it", asked)
	}
}

func TestNew_FiltersOSEnvWhenGetenvNil(t *testing.T) {
	t.Setenv("IF_TEST_DECLARED", "yes")
	t.Setenv("IF_TEST_UNDECLARED", "no")
	r := newRegistry()
	var declared, undeclared string
	r.register(Meta{Name: "x", SecretEnv: []string{"IF_TEST_DECLARED"}}, func(d Deps, _ map[string]any) (ImageFactoryProvider, error) {
		declared, undeclared = d.Getenv("IF_TEST_DECLARED"), d.Getenv("IF_TEST_UNDECLARED")
		return &stubProvider{name: "x", caps: goodCaps()}, nil
	})
	if _, err := r.new("x", Deps{}, nil); err != nil {
		t.Fatal(err)
	}
	if declared != "yes" || undeclared != "" {
		t.Fatalf("declared=%q undeclared=%q", declared, undeclared)
	}
}

func TestNew_DefaultsDeps(t *testing.T) {
	r := newRegistry()
	var got Deps
	r.register(Meta{Name: "x"}, func(d Deps, _ map[string]any) (ImageFactoryProvider, error) {
		got = d
		return &stubProvider{name: "x", caps: goodCaps()}, nil
	})
	if _, err := r.new("x", Deps{}, nil); err != nil {
		t.Fatal(err)
	}
	if got.Now == nil || got.HTTPClient == nil || got.Logger == nil || got.Getenv == nil {
		t.Fatalf("defaults not filled: %+v", got)
	}
	got.Logger.With("k", "v").Info("no panic")
	fixed := time.Unix(42, 0)
	r2 := newRegistry()
	r2.register(Meta{Name: "y"}, func(d Deps, _ map[string]any) (ImageFactoryProvider, error) {
		got = d
		return &stubProvider{name: "y", caps: goodCaps()}, nil
	})
	hc := &http.Client{}
	if _, err := r2.new("y", Deps{Now: func() time.Time { return fixed }, HTTPClient: hc}, nil); err != nil {
		t.Fatal(err)
	}
	if !got.Now().Equal(fixed) || got.HTTPClient != hc {
		t.Fatalf("caller-supplied deps were replaced")
	}
}

// Register must copy SecretEnv so a caller mutating its slice later cannot
// widen the filter.
func TestRegister_CopiesSecretEnv(t *testing.T) {
	r := newRegistry()
	names := []string{"A"}
	var got string
	r.register(Meta{Name: "x", SecretEnv: names}, func(d Deps, _ map[string]any) (ImageFactoryProvider, error) {
		got = d.Getenv("B")
		return &stubProvider{name: "x", caps: goodCaps()}, nil
	})
	names[0] = "B"
	if _, err := r.new("x", Deps{Getenv: func(string) string { return "leak" }}, nil); err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Fatalf("mutating the registered SecretEnv slice widened the filter")
	}
}
