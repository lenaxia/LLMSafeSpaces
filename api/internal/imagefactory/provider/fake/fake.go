// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package fake

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// maxCallbackBody caps a callback body (the log is at most a few KiB).
const maxCallbackBody = 1 << 20

// Provider is the fake ImageFactoryProvider.
type Provider struct {
	cfg    Config
	b      *Backend
	now    func() time.Time
	closed atomic.Bool
}

var _ provider.ImageFactoryProvider = (*Provider)(nil)

// New is the fake's provider.Factory: it decodes raw, reads the token from
// TokenEnv, and binds a fresh Backend. It does no I/O.
func New(deps provider.Deps, raw map[string]any) (provider.ImageFactoryProvider, error) {
	cfg, err := DecodeConfig(raw)
	if err != nil {
		return nil, provider.NewError(provider.ErrConfig, Name, "", err)
	}
	if deps.Getenv != nil {
		cfg.Token = deps.Getenv(TokenEnv)
	}
	now := deps.Now
	if now == nil {
		now = time.Now
	}
	return Open(cfg, NewBackend(cfg.Token), now)
}

// Open validates cfg and binds a provider to backend b.
func Open(cfg Config, b *Backend, now func() time.Time) (*Provider, error) {
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, provider.NewError(provider.ErrConfig, Name, "", err)
	}
	if b == nil || now == nil {
		return nil, provider.Errorf(provider.ErrConfig, Name, "", "backend and clock are required")
	}
	return &Provider{cfg: cfg, b: b, now: now}, nil
}

func (p *Provider) push() bool { return p.cfg.Completion == CompletionPush }

func (p *Provider) fail(kind error, op string, err error) error {
	return provider.NewError(kind, Name, op, err)
}

// Name implements provider.ImageFactoryProvider.
func (p *Provider) Name() string { return Name }

// Capabilities implements provider.ImageFactoryProvider.
func (p *Provider) Capabilities() provider.Capabilities {
	c := provider.Capabilities{
		MaxBuildDuration: p.cfg.MaxBuildDuration,
		DispatchRetries:  p.cfg.DispatchRetries,
		Architectures:    slices.Clone(provider.RequiredPlatforms),
	}
	if p.push() {
		c.Completion = provider.CompletionPush
	} else {
		c.Completion, c.PollInterval = provider.CompletionPoll, p.cfg.PollInterval
	}
	if p.cfg.Idempotency == IdempotencyOutcomeOnly {
		c.Idempotency = provider.IdempotencyOutcomeOnly
	}
	return c
}

// Dispatch implements provider.ImageFactoryProvider.
func (p *Provider) Dispatch(_ context.Context, req provider.DispatchRequest) (provider.DispatchResult, error) {
	const op = "Dispatch"
	if req.BuildID == "" {
		return provider.DispatchResult{}, p.fail(provider.ErrInvalidRequest, op, errors.New("empty BuildID"))
	}
	offered := p.Capabilities().Architectures
	for _, a := range req.Architectures {
		if !slices.Contains(offered, a) {
			return provider.DispatchResult{}, p.fail(provider.ErrInvalidRequest, op, fmt.Errorf("architecture %q not offered", a))
		}
	}
	if p.push() && req.Callback == nil {
		return provider.DispatchResult{}, p.fail(provider.ErrInvalidRequest, op, errors.New("push completion needs a callback"))
	}
	platforms := req.Architectures
	if len(p.cfg.BuildPlatforms) > 0 {
		platforms = p.cfg.BuildPlatforms
	}
	ref, err := p.b.dispatch(p.cfg.Token, req, platforms, p.cfg.Idempotency == IdempotencyStrict, p.push())
	if err != nil {
		kind := err
		if !provider.IsKind(kind) {
			kind = provider.ErrTransient
		}
		return provider.DispatchResult{}, p.fail(kind, op, fmt.Errorf("backend rejected build %s", req.BuildID))
	}
	return provider.DispatchResult{Ref: ref, LogsURL: "https://logs.fake.invalid/builds/" + req.BuildID}, nil
}

func (p *Provider) observation(phase provider.Phase, digest string, class provider.FailureClass, log, buildID string) provider.Observation {
	o := provider.Observation{Phase: phase, LogsURL: "https://logs.fake.invalid/builds/" + buildID, At: p.now()}
	switch phase {
	case provider.PhaseSucceeded:
		o.Digest = digest
	case provider.PhaseFailed, provider.PhaseCancelled, provider.PhaseTimedOut:
		o.Class = class
		if phase == provider.PhaseFailed {
			o.LogTail = provider.TruncateLogTail(log)
		}
	}
	return o
}

// Status implements provider.ImageFactoryProvider (poll shape only).
func (p *Provider) Status(_ context.Context, h provider.BuildHandle) (provider.Observation, error) {
	const op = "Status"
	if p.push() {
		return provider.Observation{}, p.fail(provider.ErrUnsupported, op, errors.New("push-only"))
	}
	r, ok := p.b.lookup(h.Ref)
	if !ok {
		return provider.Observation{}, p.fail(provider.ErrBuildNotFound, op, fmt.Errorf("ref %q", h.Ref))
	}
	return p.observation(r.phase, r.digest, r.class, r.log, h.BuildID), nil
}

// VerifyCallback implements provider.ImageFactoryProvider (push shape
// only): a constant-time bearer-token compare, then the JSON body.
func (p *Provider) VerifyCallback(_ context.Context, h provider.BuildHandle, r *http.Request) (provider.Observation, error) {
	const op = "VerifyCallback"
	if !p.push() {
		return provider.Observation{}, p.fail(provider.ErrUnsupported, op, errors.New("poll-only"))
	}
	got, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if h.Secret == "" || got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(h.Secret)) != 1 {
		return provider.Observation{}, p.fail(provider.ErrCallbackRejected, op, errors.New("missing or wrong callback token"))
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxCallbackBody))
	if err != nil {
		return provider.Observation{}, p.fail(provider.ErrInvalidRequest, op, errors.New("unreadable body"))
	}
	var body callbackBody
	if err := json.Unmarshal(raw, &body); err != nil {
		return provider.Observation{}, p.fail(provider.ErrInvalidRequest, op, errors.New("malformed body"))
	}
	if body.BuildID != h.BuildID {
		return provider.Observation{}, p.fail(provider.ErrCallbackRejected, op, errors.New("callback is for another build"))
	}
	switch body.Status {
	case provider.PhaseSucceeded, provider.PhaseFailed, provider.PhaseCancelled, provider.PhaseTimedOut, provider.PhaseRunning:
	default:
		return provider.Observation{}, p.fail(provider.ErrInvalidRequest, op, fmt.Errorf("unknown status %q", body.Status))
	}
	return p.observation(body.Status, body.Digest, body.Class, body.Log, h.BuildID), nil
}

// Cancel implements provider.ImageFactoryProvider. An empty Ref makes no
// backend call; unknown refs and terminal builds are nil.
func (p *Provider) Cancel(_ context.Context, h provider.BuildHandle) error {
	if h.Ref == "" {
		return nil
	}
	p.b.stop(h.Ref)
	return nil
}

// ImageTarget implements provider.ImageFactoryProvider.
func (p *Provider) ImageTarget(k provider.BuildKey) provider.ImageTarget {
	return provider.ImageTarget{Repository: p.cfg.Repository, Tag: provider.DefaultTag(k)}
}

// ResolveImage implements provider.ImageFactoryProvider.
func (p *Provider) ResolveImage(_ context.Context, t provider.ImageTarget) (provider.ResolvedImage, error) {
	const op = "ResolveImage"
	img, state, ok := p.b.resolve(t)
	switch state {
	case RegistryUnavailable5xx:
		return provider.ResolvedImage{}, p.fail(provider.ErrRegistryUnavailable, op, fmt.Errorf("%s: registry returned 503", t))
	case RegistryUnavailableAuth:
		return provider.ResolvedImage{}, p.fail(provider.ErrRegistryUnavailable, op, fmt.Errorf("%s: registry rejected the read credential (401)", t))
	case RegistryNotFound:
		ok = false
	}
	if !ok {
		return provider.ResolvedImage{}, p.fail(provider.ErrImageNotFound, op, fmt.Errorf("%s: tag not found", t))
	}
	out := provider.ResolvedImage{Digest: img.digest, MediaType: img.mediaType, Platforms: map[string]string{}}
	for _, e := range img.entries {
		if e.attestation || e.platform == provider.AttestationPlatform {
			continue
		}
		d := e.digest
		if e.childMissing {
			d = ""
		}
		out.Platforms[e.platform] = d
	}
	return out, nil
}

// PullRef implements provider.ImageFactoryProvider: the tag, pinned to
// the index digest.
func (p *Provider) PullRef(t provider.ImageTarget, img provider.ResolvedImage) string {
	if img.Digest == "" {
		return t.String()
	}
	return t.String() + "@" + img.Digest
}

// Probe implements provider.ImageFactoryProvider.
func (p *Provider) Probe(context.Context) error {
	if p.closed.Load() {
		return p.fail(provider.ErrUnsupported, "Probe", errors.New("closed"))
	}
	return nil
}

// Close implements provider.ImageFactoryProvider.
func (p *Provider) Close() error {
	p.closed.Store(true)
	return nil
}
