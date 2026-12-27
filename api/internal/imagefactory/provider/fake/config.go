// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package fake is the reference in-memory ImageFactoryProvider. It passes
// the full providertest matrix in both completion shapes:
//
//   - completion "poll" (default): Strict idempotency, a BuildRef per
//     build, Status-driven — the codebuild-ecr shape;
//   - completion "push": OutcomeOnly, an EMPTY BuildRef, callback-driven
//     with a per-build bearer token — the github-runner shape.
//
// Its backend (Backend) is a scripted world: a build service plus a
// registry. The package is test-only infrastructure; it is not registered
// and provider/all does not import it.
package fake

import (
	"fmt"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// Name is the provider name.
const Name = "fake"

// TokenEnv is the one secret the fake reads: the credential its backend
// requires on Dispatch (it stands in for a GitHub App key or AWS creds).
const TokenEnv = "LLMSAFESPACES_IMAGE_FACTORY_FAKE_TOKEN"

// Meta is what the fake would register.
var Meta = provider.Meta{Name: Name, SecretEnv: []string{TokenEnv}}

// Completion shapes.
const (
	CompletionPoll = "poll"
	CompletionPush = "push"
)

// Idempotency regimes.
const (
	IdempotencyStrict      = "strict"
	IdempotencyOutcomeOnly = "outcome-only"
)

// Config is the fake's imageFactory.providers.fake subtree.
type Config struct {
	Repository       string        // required: "<host>/<path>", no tag
	Completion       string        // "poll" (default) | "push"
	Idempotency      string        // "strict" (default) | "outcome-only"
	PollInterval     time.Duration // default 20s (poll only)
	MaxBuildDuration time.Duration // 0 = no core deadline
	DispatchRetries  int           // Strict only

	// Token is the backend credential (from TokenEnv, never from config).
	Token string `json:"-"`

	// BuildPlatforms, when non-empty, replaces the platforms the fake
	// actually builds (normally exactly DispatchRequest.Architectures).
	// It exists for the suite's meta-test — a provider that lies about
	// being multi-arch — and cannot be set from raw config.
	BuildPlatforms []string `json:"-"`
}

const defaultPollInterval = 20 * time.Second

// configKeys maps lower-cased raw keys (Viper lower-cases) to setters.
var configKeys = map[string]func(c *Config, v any) error{
	"repository":       func(c *Config, v any) error { return asString(v, &c.Repository) },
	"completion":       func(c *Config, v any) error { return asString(v, &c.Completion) },
	"idempotency":      func(c *Config, v any) error { return asString(v, &c.Idempotency) },
	"pollinterval":     func(c *Config, v any) error { return asDuration(v, &c.PollInterval) },
	"maxbuildduration": func(c *Config, v any) error { return asDuration(v, &c.MaxBuildDuration) },
	"dispatchretries":  func(c *Config, v any) error { return asInt(v, &c.DispatchRetries) },
}

// DecodeConfig decodes a raw config subtree strictly (keys are matched
// case-insensitively; unknown keys are rejected). It does not read the
// token and does not validate.
func DecodeConfig(raw map[string]any) (Config, error) {
	var c Config
	for k, v := range raw {
		set, ok := configKeys[strings.ToLower(k)]
		if !ok {
			return Config{}, fmt.Errorf("unknown key %q", k)
		}
		if err := set(&c, v); err != nil {
			return Config{}, fmt.Errorf("%s: %w", k, err)
		}
	}
	return c, nil
}

func (c *Config) applyDefaults() {
	if c.Completion == "" {
		c.Completion = CompletionPoll
	}
	if c.Idempotency == "" {
		c.Idempotency = IdempotencyStrict
	}
	if c.PollInterval == 0 && c.Completion == CompletionPoll {
		c.PollInterval = defaultPollInterval
	}
}

// Validate checks a defaulted config.
func (c Config) Validate() error {
	switch {
	case c.Repository == "":
		return fmt.Errorf("repository is required")
	case !strings.Contains(c.Repository, "/") || strings.Contains(c.Repository, "://") ||
		strings.ContainsAny(c.Repository, "@ ") || strings.Contains(c.Repository[strings.LastIndex(c.Repository, "/"):], ":"):
		return fmt.Errorf("repository %q must be <host>/<path> without scheme, tag or digest", c.Repository)
	case c.Completion != CompletionPoll && c.Completion != CompletionPush:
		return fmt.Errorf("completion %q must be %q or %q", c.Completion, CompletionPoll, CompletionPush)
	case c.Idempotency != IdempotencyStrict && c.Idempotency != IdempotencyOutcomeOnly:
		return fmt.Errorf("idempotency %q must be %q or %q", c.Idempotency, IdempotencyStrict, IdempotencyOutcomeOnly)
	case c.Completion == CompletionPoll && c.PollInterval <= 0:
		return fmt.Errorf("pollInterval must be positive")
	case c.MaxBuildDuration < 0:
		return fmt.Errorf("maxBuildDuration must not be negative")
	case c.DispatchRetries < 0 || (c.DispatchRetries > 0 && c.Idempotency != IdempotencyStrict):
		return fmt.Errorf("dispatchRetries must be 0 unless idempotency is %q", IdempotencyStrict)
	case c.Token == "":
		return fmt.Errorf("%s is not set", TokenEnv)
	}
	return nil
}

func asString(v any, dst *string) error {
	s, ok := v.(string)
	if !ok {
		return fmt.Errorf("want a string, got %T", v)
	}
	*dst = strings.TrimSpace(s)
	return nil
}

func asDuration(v any, dst *time.Duration) error {
	switch x := v.(type) {
	case time.Duration:
		*dst = x
	case string:
		d, err := time.ParseDuration(strings.TrimSpace(x))
		if err != nil {
			return err
		}
		*dst = d
	default:
		return fmt.Errorf("want a duration string, got %T", v)
	}
	return nil
}

func asInt(v any, dst *int) error {
	switch x := v.(type) {
	case int:
		*dst = x
	case int64:
		*dst = int(x)
	case float64:
		if x != float64(int(x)) {
			return fmt.Errorf("want an integer, got %v", x)
		}
		*dst = int(x)
	default:
		return fmt.Errorf("want an integer, got %T", v)
	}
	return nil
}
