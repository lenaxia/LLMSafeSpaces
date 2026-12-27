// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package provider

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	pkginterfaces "github.com/lenaxia/llmsafespaces/pkg/interfaces"
)

// Factory builds a provider from its own config subtree
// (imageFactory.providers.<name>). It MUST NOT perform network I/O:
// networked readiness belongs in Probe. Invalid config returns an *Error
// of kind ErrConfig; unknown keys are invalid config.
type Factory func(deps Deps, raw map[string]any) (ImageFactoryProvider, error)

// Meta describes a registered provider.
type Meta struct {
	Name string // lowercase-hyphenated, e.g. "github-runner"
	// SecretEnv lists the environment variable names this provider may
	// read through Deps.Getenv. Every other name resolves to "".
	SecretEnv []string
}

// Deps are the process services handed to a Factory.
type Deps struct {
	Logger     pkginterfaces.LoggerInterface
	HTTPClient *http.Client
	// Getenv is filtered by New: only Meta.SecretEnv names resolve.
	Getenv func(string) string
	Now    func() time.Time
}

// namePattern is the provider-name rule: lowercase-hyphenated (Viper
// lower-cases config keys, so names must already be lowercase).
var namePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

type entry struct {
	meta    Meta
	factory Factory
}

// registry is a provider registry. The package-level functions use
// defaultRegistry; tests use fresh instances.
type registry struct {
	mu      sync.RWMutex
	entries map[string]entry
}

func newRegistry() *registry { return &registry{entries: map[string]entry{}} }

var defaultRegistry = newRegistry()

// Register adds a provider. It is called from the provider package's
// init(). It panics on a duplicate or invalid name, a nil factory, or an
// empty SecretEnv entry: these are programming errors caught at process
// start.
func Register(m Meta, f Factory) { defaultRegistry.register(m, f) }

// New builds the named provider. An unregistered name returns
// ErrUnknownProvider whose message lists Names(). Every other failure is
// an *Error of kind ErrConfig: the factory's own, a factory that returns
// a provider with a different Name, an incoherent Capabilities, or a
// provider that does not offer every RequiredPlatforms entry (the
// multi-arch contract: a one-arch provider cannot boot).
func New(name string, deps Deps, raw map[string]any) (ImageFactoryProvider, error) {
	return defaultRegistry.new(name, deps, raw)
}

// Names lists the registered provider names, sorted.
func Names() []string { return defaultRegistry.names() }

func (r *registry) register(m Meta, f Factory) {
	if !namePattern.MatchString(m.Name) {
		panic(fmt.Sprintf("imagefactory/provider: invalid provider name %q (want lowercase-hyphenated)", m.Name))
	}
	if f == nil {
		panic(fmt.Sprintf("imagefactory/provider: nil factory for provider %q", m.Name))
	}
	for _, env := range m.SecretEnv {
		if strings.TrimSpace(env) == "" {
			panic(fmt.Sprintf("imagefactory/provider: provider %q declares an empty SecretEnv name", m.Name))
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.entries[m.Name]; dup {
		panic(fmt.Sprintf("imagefactory/provider: provider %q registered twice", m.Name))
	}
	m.SecretEnv = slices.Clone(m.SecretEnv)
	r.entries[m.Name] = entry{meta: m, factory: f}
}

func (r *registry) names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.entries))
	for n := range r.entries {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func (r *registry) new(name string, deps Deps, raw map[string]any) (ImageFactoryProvider, error) {
	r.mu.RLock()
	e, ok := r.entries[name]
	r.mu.RUnlock()
	if !ok {
		return nil, &unknownProviderError{name: name, registered: r.names()}
	}
	if raw == nil {
		raw = map[string]any{}
	}
	p, err := e.factory(filterDeps(e.meta, deps), raw)
	if err != nil {
		if p != nil {
			_ = p.Close()
		}
		if errors.Is(err, ErrConfig) {
			return nil, err
		}
		return nil, NewError(ErrConfig, name, "", err)
	}
	if p == nil {
		return nil, Errorf(ErrConfig, name, "", "factory returned no provider")
	}
	if err := validateProvider(name, p); err != nil {
		_ = p.Close()
		return nil, err
	}
	return p, nil
}

// validateProvider is New's startup check of a freshly built provider.
func validateProvider(name string, p ImageFactoryProvider) error {
	if got := p.Name(); got != name {
		return Errorf(ErrConfig, name, "", "factory built provider %q", got)
	}
	c := p.Capabilities()
	if c.Completion&(CompletionPush|CompletionPoll) == 0 {
		return Errorf(ErrConfig, name, "", "capabilities declare no completion mode")
	}
	if c.Completion.Has(CompletionPoll) && c.PollInterval <= 0 {
		return Errorf(ErrConfig, name, "", "poll completion requires a positive PollInterval")
	}
	if c.DispatchRetries < 0 || (c.DispatchRetries > 0 && c.Idempotency != IdempotencyStrict) {
		return Errorf(ErrConfig, name, "", "DispatchRetries must be 0 unless Idempotency is Strict")
	}
	if c.MaxBuildDuration < 0 || c.MaxContextBytes < 0 {
		return Errorf(ErrConfig, name, "", "MaxBuildDuration and MaxContextBytes must not be negative")
	}
	if missing := missingRequired(c.Architectures); len(missing) > 0 {
		return Errorf(ErrConfig, name, "", "multi-arch contract: provider does not offer %s", strings.Join(missing, ", "))
	}
	return nil
}

// filterDeps fills defaults and restricts Getenv to the provider's
// declared SecretEnv names, so a provider cannot read another provider's
// or the platform's secrets through the factory seam.
func filterDeps(m Meta, d Deps) Deps {
	base := d.Getenv
	if base == nil {
		base = os.Getenv
	}
	allowed := make(map[string]bool, len(m.SecretEnv))
	for _, n := range m.SecretEnv {
		allowed[n] = true
	}
	d.Getenv = func(key string) string {
		if !allowed[key] {
			return ""
		}
		return base(key)
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.HTTPClient == nil {
		d.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}
	if d.Logger == nil {
		d.Logger = nopLogger{}
	}
	return d
}

type unknownProviderError struct {
	name       string
	registered []string
}

func (e *unknownProviderError) Error() string {
	reg := "none"
	if len(e.registered) > 0 {
		reg = strings.Join(e.registered, ", ")
	}
	return fmt.Sprintf("imageFactory.provider %q is not a registered provider (registered: %s)", e.name, reg)
}

func (e *unknownProviderError) Is(target error) bool { return target == ErrUnknownProvider }

// nopLogger is the default Deps.Logger.
type nopLogger struct{}

func (nopLogger) Debug(string, ...interface{})                        {}
func (nopLogger) Info(string, ...interface{})                         {}
func (nopLogger) Warn(string, ...interface{})                         {}
func (nopLogger) Error(string, error, ...interface{})                 {}
func (nopLogger) Fatal(string, error, ...interface{})                 {}
func (l nopLogger) With(...interface{}) pkginterfaces.LoggerInterface { return l }
func (nopLogger) Sync() error                                         { return nil }
